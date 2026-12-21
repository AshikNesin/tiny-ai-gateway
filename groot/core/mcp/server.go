package mcp

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"sync"

	"github.com/ashiknesin/tiny-ai-gateway/groot/core/api"
	"github.com/ashiknesin/tiny-ai-gateway/groot/core/auth"
)

// The MCP server itself: what groot's McpServer (@modelcontextprotocol/server
// 2.4.0, src/server/mcp.ts and src/server/server.ts) answers for each
// method, and how each era encodes it (core-internal/src/wire/rev2025-11-25
// and rev2026-07-28). The HTTP side is transport.go.

// ProtocolVersion is the 2026-07-28 revision: no initialize, no sessions,
// server/discover, the version in each request's _meta envelope.
const ProtocolVersion = "2026-07-28"

// LegacyProtocolVersions are the 2025-era revisions served statelessly
// unless Options.RejectLegacyClients, newest first: what initialize
// negotiates (the client's version when listed, else the first) and what
// a 2025-era MCP-Protocol-Version header must name (the SDK's
// SUPPORTED_PROTOCOL_VERSIONS less the modern ones).
var LegacyProtocolVersions = []string{"2025-11-25", "2025-06-18", "2025-03-26", "2024-11-05", "2024-10-07"}

// JSON-RPC error codes.
const (
	CodeParseError     = -32700
	CodeInvalidRequest = -32600
	CodeMethodNotFound = -32601
	CodeInvalidParams  = -32602
	CodeInternalError  = -32603
	// CodeUnsupportedProtocolVersion is the 2026-07-28 revision's
	// UnsupportedProtocolVersion error.
	CodeUnsupportedProtocolVersion = -32022
)

// Caller is who is calling the MCP endpoint.
type Caller struct {
	User     auth.User // read from its row on every request
	Scopes   []string  // the scopes the credential carries (mcp)
	Via      string    // "oauth" or "api_key"
	ClientID string    // the OAuth client id, or "api_key:<id>"
}

// ToolHandler runs a tool for caller with its arguments (a JSON object,
// already checked against the tool's input schema). It returns a
// *ToolResult, a string (one text block), or any other value, sent as
// JSON text and, when it is an object, as structuredContent too. A
// returned error becomes a tool error the model can read: an *api.Error
// under 500 or ToolError by its message, anything else as "Internal
// server error" (logged).
type ToolHandler func(ctx context.Context, caller Caller, args json.RawMessage) (any, error)

// Tool is one tool the server offers.
type Tool struct {
	Name        string
	Title       string
	Description string
	// InputSchema is a JSON Schema object, listed as given (nil: listed as
	// {"type":"object","properties":{}}, arguments not checked). The
	// server checks arguments against: type, properties, required,
	// additionalProperties, enum, const, items, minimum, maximum,
	// exclusiveMinimum, exclusiveMaximum, multipleOf, minLength,
	// maxLength, pattern, minItems, maxItems, anyOf, oneOf — with the
	// messages zod gives, as groot's zod schemas do.
	InputSchema json.RawMessage
	// OutputSchema, when set, is listed and checked against each
	// successful result's structuredContent.
	OutputSchema json.RawMessage
	Annotations  *ToolAnnotations
	// Visible, when set, hides the tool from callers it returns false
	// for (an admin-only tool, say): it is neither listed nor callable.
	Visible func(Caller) bool
	Handler ToolHandler

	input, output, listedInput obj
}

// ToolAnnotations are hints about a tool's behaviour.
type ToolAnnotations struct {
	Title           string `json:"title,omitempty"`
	ReadOnlyHint    *bool  `json:"readOnlyHint,omitempty"`
	DestructiveHint *bool  `json:"destructiveHint,omitempty"`
	IdempotentHint  *bool  `json:"idempotentHint,omitempty"`
	OpenWorldHint   *bool  `json:"openWorldHint,omitempty"`
}

// Content is one block of a tool result.
type Content struct {
	Type     string `json:"type"` // text | image | audio
	Text     string `json:"text,omitempty"`
	Data     string `json:"data,omitempty"` // base64, for image and audio
	MimeType string `json:"mimeType,omitempty"`
}

// MarshalJSON keeps "text" on a text block even when it is empty, as the
// SDK sends it.
func (c Content) MarshalJSON() ([]byte, error) { return encode(c.wire()), nil }

func (c Content) wire() obj {
	o := obj{{"type", c.Type}}
	if c.Type == "text" || c.Text != "" {
		o = append(o, member{"text", c.Text})
	}
	if c.Data != "" {
		o = append(o, member{"data", c.Data})
	}
	if c.MimeType != "" {
		o = append(o, member{"mimeType", c.MimeType})
	}
	return o
}

// ToolResult is a tools/call result.
type ToolResult struct {
	Content           []Content `json:"content"`
	StructuredContent any       `json:"structuredContent,omitempty"`
	IsError           bool      `json:"isError,omitempty"`
}

// TextResult is a result of one text block.
func TextResult(text string) *ToolResult {
	return &ToolResult{Content: []Content{{Type: "text", Text: text}}}
}

// TextResultError is an error result of one text block.
func TextResultError(text string) *ToolResult {
	r := TextResult(text)
	r.IsError = true
	return r
}

type toolError struct{ msg string }

func (e toolError) Error() string { return e.msg }

// ToolError is an error whose message the model sees as the tool's
// error result.
func ToolError(msg string) error { return toolError{msg} }

// AddTool registers a tool. Call it at startup, before serving; it
// panics on a duplicate name, a missing handler or an invalid schema.
func (s *Service) AddTool(t Tool) {
	if t.Name == "" || t.Handler == nil {
		panic("mcp: a tool needs a name and a handler")
	}
	for _, have := range s.tools {
		if have.Name == t.Name {
			panic("mcp: tool " + t.Name + " is registered twice")
		}
	}
	t.listedInput = obj{{"type", "object"}, {"properties", obj{}}} // EMPTY_OBJECT_JSON_SCHEMA
	if len(t.InputSchema) > 0 {
		t.input = mustSchema(t.Name, "input", t.InputSchema)
		t.listedInput = t.input
	}
	if len(t.OutputSchema) > 0 {
		t.output = mustSchema(t.Name, "output", t.OutputSchema)
	}
	s.tools = append(s.tools, t)
}

func mustSchema(tool, which string, raw json.RawMessage) obj {
	v, err := decodeJSON(raw)
	o, ok := v.(obj)
	if err != nil || !ok {
		panic(fmt.Sprintf("mcp: tool %s: %s schema is not a JSON object: %v", tool, which, err))
	}
	return o
}

// Whoami is a tool reporting the account the connection acts as and how
// it signed in, as groot's app server registers it (its schemas are the
// ones groot's zod schemas list). Register it with s.AddTool(mcp.Whoami).
var Whoami = Tool{
	Name:         "whoami",
	Title:        "Who am I",
	Description:  "The account this MCP connection acts as, and how it signed in.",
	InputSchema:  json.RawMessage(`{"type":"object","$schema":"https://json-schema.org/draft/2020-12/schema","properties":{}}`),
	OutputSchema: json.RawMessage(`{"$schema":"https://json-schema.org/draft/2020-12/schema","type":"object","properties":{"email":{"type":"string"},"via":{"type":"string","enum":["oauth","api_key"]}},"required":["email","via"],"additionalProperties":false}`),
	Annotations:  &ToolAnnotations{ReadOnlyHint: ptrBool(true)},
	Handler: func(_ context.Context, c Caller, _ json.RawMessage) (any, error) {
		identity := obj{{"email", c.User.Email}, {"via", c.Via}}
		return &ToolResult{Content: []Content{{Type: "text", Text: string(encode(identity))}}, StructuredContent: identity}, nil
	},
}

func ptrBool(b bool) *bool { return &b }

// ── Notifications ────────────────────────────────────────────────────

type exchangeKey struct{}

// exchange is one request being answered: where its related messages go.
type exchange struct {
	mu   sync.Mutex
	send func(msg obj) // nil once the request is answered
}

// Notify sends a notification related to the request ctx is answering
// (notifications/progress, say), as a tool's ctx.mcpReq.notify does: a
// 2026-07-28 answer turns into an SSE stream carrying it before the
// result; a 2025-era one already is. It returns an error outside a
// request, or once the request has been answered.
func Notify(ctx context.Context, method string, params any) error {
	ex, _ := ctx.Value(exchangeKey{}).(*exchange)
	if ex == nil {
		return errors.New("mcp: Notify needs the context of an MCP request")
	}
	msg := obj{{"jsonrpc", "2.0"}, {"method", method}}
	if params != nil {
		msg = append(msg, member{"params", toWire(params)})
	}
	ex.mu.Lock()
	defer ex.mu.Unlock()
	if ex.send == nil {
		return errors.New("mcp: the request has been answered")
	}
	ex.send(msg)
	return nil
}

// toWire is v as the decoded JSON value it encodes to.
func toWire(v any) any {
	switch v.(type) {
	case nil, bool, string, json.Number, obj, []any:
		return v
	}
	d, err := decodeJSON(encode(v))
	if err != nil {
		return nil
	}
	return d
}

// ── Answering one request ────────────────────────────────────────────

type rpcError struct {
	Code    int
	Message string
	Data    any // omitted when nil
}

func (e *rpcError) wire() obj {
	o := obj{{"code", e.Code}, {"message", e.Message}}
	if e.Data != nil {
		o = append(o, member{"data", e.Data})
	}
	return o
}

// reply is the answer to one request: a result or a protocol error.
// early marks an error raised before any handler ran (no handler for the
// method), which the SDK sends synchronously, inside the per-request
// transport's dispatch window.
type reply struct {
	result obj
	err    *rpcError
	early  bool
}

// wire is the JSON-RPC response for id, in the SDK's key order
// (Protocol: {result, jsonrpc, id} and {jsonrpc, id, error}).
func (r reply) wire(id any) obj {
	if r.err != nil {
		return obj{{"jsonrpc", "2.0"}, {"id", id}, {"error", r.err.wire()}}
	}
	return obj{{"result", r.result}, {"jsonrpc", "2.0"}, {"id", id}}
}

func (s *Service) visibleTools(c Caller) []*Tool {
	var out []*Tool
	for i := range s.tools {
		if t := &s.tools[i]; t.Visible == nil || t.Visible(c) {
			out = append(out, t)
		}
	}
	return out
}

// capabilities is McpServer's: tools (listChanged) once a tool is
// registered — here, once the caller can see one.
func (s *Service) capabilities(c Caller) obj {
	if len(s.visibleTools(c)) == 0 {
		return obj{}
	}
	return obj{{"tools", obj{{"listChanged", true}}}}
}

func (s *Service) serverInfo() obj {
	return obj{{"name", s.opt.ServerName}, {"version", s.opt.ServerVersion}}
}

var methodNotFound = reply{err: &rpcError{Code: CodeMethodNotFound, Message: "Method not found"}, early: true}

// answer runs one request in its era.
func (s *Service) answer(ctx context.Context, caller Caller, m message, modern bool) reply {
	hasTools := len(s.visibleTools(caller)) > 0
	var r reply
	switch {
	case m.method == "initialize" && !modern:
		r = s.initialize(caller, m.params)
	case m.method == "ping" && !modern:
		r = reply{result: obj{}}
	case m.method == "server/discover" && modern:
		r = reply{result: s.discover(caller)}
	case m.method == "tools/list" && hasTools:
		r = s.listTools(caller, m.params, modern)
	case m.method == "tools/call" && hasTools:
		r = s.callTool(ctx, caller, m.params, modern)
	default:
		return methodNotFound
	}
	if r.err == nil && modern {
		r.result = s.stamp(m.method, r.result)
	}
	return r
}

// stamp is the 2026 codec's encode contract (rev2026-07-28/encodeContract.ts):
// resultType, the cache fields on cacheable results (fillCacheFields, with
// resultCacheHints.ts's defaults), then serverInfo in _meta
// (stampServerInfoMeta).
func (s *Service) stamp(method string, r obj) obj {
	if !r.has("resultType") {
		r = r.set("resultType", "complete")
	}
	switch method {
	case "tools/list", "prompts/list", "resources/list", "resources/templates/list", "resources/read", "server/discover":
		r = r.set("ttlMs", 0).set("cacheScope", "private")
	}
	meta, ok := r.get("_meta")
	switch m := meta.(type) {
	case nil:
		if !ok {
			r = append(r, member{"_meta", obj{{metaServerInfo, s.serverInfo()}}})
		}
	case obj:
		if !m.has(metaServerInfo) {
			r = r.set("_meta", append(append(obj{}, m...), member{metaServerInfo, s.serverInfo()}))
		}
	}
	return r
}

// initialize is Server._oninitialize, after the 2025 schema's params check.
func (s *Service) initialize(caller Caller, params any) reply {
	if issues := initializeIssues(params); len(issues) > 0 {
		return reply{err: &rpcError{Code: CodeInternalError, Message: formatIssues(issues)}}
	}
	requested, _ := params.(obj).get("protocolVersion")
	version := LegacyProtocolVersions[0]
	for _, v := range LegacyProtocolVersions {
		if v == requested {
			version = v
		}
	}
	out := obj{{"protocolVersion", version}, {"capabilities", s.capabilities(caller)}, {"serverInfo", s.serverInfo()}}
	if s.opt.Instructions != "" {
		out = append(out, member{"instructions", s.opt.Instructions})
	}
	return reply{result: out}
}

// initializeIssues checks InitializeRequestParamsSchema (2025 era):
// _meta, protocolVersion, capabilities, clientInfo (ImplementationSchema).
func initializeIssues(params any) []issue {
	p, ok := params.(obj)
	if !ok {
		return []issue{invalidType("object", params, params != nil, "params")}
	}
	var out []issue
	if v, ok := p.get("protocolVersion"); !ok || !isString(v) {
		out = append(out, invalidType("string", v, ok, "params", "protocolVersion"))
	}
	caps, ok := p.get("capabilities")
	if co, isObj := caps.(obj); !isObj {
		out = append(out, invalidType("object", caps, ok, "params", "capabilities"))
	} else {
		for _, k := range []string{"experimental", "roots", "sampling", "elicitation", "tasks", "extensions"} {
			if v, ok := co.get(k); ok && !isPlainObject(v) {
				out = append(out, invalidType("object", v, true, "params", "capabilities", k))
			}
		}
	}
	info, ok := p.get("clientInfo")
	if io, isObj := info.(obj); !isObj {
		out = append(out, invalidType("object", info, ok, "params", "clientInfo"))
	} else {
		for _, f := range []string{"name", "title", "version", "websiteUrl", "description"} {
			v, ok := io.get(f)
			required := f == "name" || f == "version"
			if (ok || required) && !isString(v) {
				out = append(out, invalidType("string", v, ok, "params", "clientInfo", f))
			}
		}
	}
	return out
}

// discover is Server._ondiscover.
func (s *Service) discover(caller Caller) obj {
	out := obj{{"supportedVersions", []any{ProtocolVersion}}, {"capabilities", s.capabilities(caller)}}
	if s.opt.Instructions != "" {
		out = append(out, member{"instructions", s.opt.Instructions})
	}
	return out
}

// listTools is McpServer's tools/list handler, after the paginated
// params check; toward a 2025-era client a non-object outputSchema root
// is wrapped as the 2025 codec's encodeResult('tools/list') does.
func (s *Service) listTools(caller Caller, params any, modern bool) reply {
	if p, ok := params.(obj); ok {
		if c, ok := p.get("cursor"); ok && !isString(c) {
			return reply{err: &rpcError{Code: CodeInternalError, Message: formatIssues([]issue{invalidType("string", c, true, "params", "cursor")})}}
		}
	}
	tools := []any{}
	for _, t := range s.visibleTools(caller) {
		d := obj{{"name", t.Name}}
		if t.Title != "" {
			d = append(d, member{"title", t.Title})
		}
		if t.Description != "" {
			d = append(d, member{"description", t.Description})
		}
		d = append(d, member{"inputSchema", t.listedInput})
		if t.Annotations != nil {
			d = append(d, member{"annotations", toWire(t.Annotations)})
		}
		if t.output != nil {
			out := t.output
			if !modern && nonObjectRoot(out) {
				out = wrapOutputSchema(out)
			}
			d = append(d, member{"outputSchema", out})
		}
		tools = append(tools, d)
	}
	return reply{result: obj{{"tools", tools}}}
}

// nonObjectRoot is legacyWrap.ts's isNonObjectJsonSchemaRoot.
func nonObjectRoot(schema obj) bool {
	t, _ := schema.get("type")
	return t != "object"
}

// wrapOutputSchema is legacyWrap.ts's wrapOutputSchemaForLegacy, without
// its $ref rewriting.
func wrapOutputSchema(natural obj) obj {
	out := obj{}
	if v, ok := natural.get("$schema"); ok && isString(v) {
		out = append(out, member{"$schema", v})
	}
	return append(out, member{"type", "object"}, member{"properties", obj{{"result", natural}}}, member{"required", []any{"result"}})
}

// callToolIssues checks the tools/call params schema: 2025's
// CallToolRequestParamsSchema (task, name, arguments) or 2026's
// callToolParamsShape (name, arguments, requestState).
func callToolIssues(params any, modern bool) []issue {
	p, ok := params.(obj)
	if !ok {
		return []issue{invalidType("object", params, params != nil, "params")}
	}
	var out []issue
	if !modern {
		if t, ok := p.get("task"); ok {
			if to, isObj := t.(obj); !isObj {
				out = append(out, invalidType("object", t, true, "params", "task"))
			} else if ttl, ok := to.get("ttl"); ok {
				if _, isNum := ttl.(json.Number); !isNum {
					out = append(out, invalidType("number", ttl, true, "params", "task", "ttl"))
				}
			}
		}
	}
	if n, ok := p.get("name"); !ok || !isString(n) {
		out = append(out, invalidType("string", n, ok, "params", "name"))
	}
	if a, ok := p.get("arguments"); ok && !isPlainObject(a) {
		out = append(out, invalidType("record", a, true, "params", "arguments"))
	}
	if modern {
		if rs, ok := p.get("requestState"); ok && !isString(rs) {
			out = append(out, invalidType("string", rs, true, "params", "requestState"))
		}
	}
	return out
}

// callTool is McpServer's tools/call handler.
func (s *Service) callTool(ctx context.Context, caller Caller, params any, modern bool) reply {
	if issues := callToolIssues(params, modern); len(issues) > 0 {
		return reply{err: &rpcError{Code: CodeInvalidParams, Message: "Invalid tools/call request: " + formatIssues(issues)}}
	}
	p := params.(obj)
	n, _ := p.get("name")
	name := n.(string)
	var tool *Tool
	for _, t := range s.visibleTools(caller) {
		if t.Name == name {
			tool = t
		}
	}
	if tool == nil {
		return reply{err: &rpcError{Code: CodeInvalidParams, Message: "Tool " + name + " not found"}}
	}
	res := s.runTool(ctx, caller, tool, p)
	return reply{result: projectToolResult(res, tool, modern)}
}

// runTool validates the arguments, runs the handler and validates its
// output; a failure at any step is a tool error result (createToolError).
func (s *Service) runTool(ctx context.Context, caller Caller, tool *Tool, p obj) toolResult {
	args, ok := p.get("arguments")
	if !ok || args == nil {
		args = obj{}
	}
	if tool.input != nil {
		if issues := validateSchema(args, tool.input); len(issues) > 0 {
			return errorResult("Input validation error: Invalid arguments for tool " + tool.Name + ": " + joinIssues(issues))
		}
	}
	out, err := tool.Handler(ctx, caller, json.RawMessage(encode(args)))
	if err != nil {
		var te toolError
		var ae *api.Error
		switch {
		case errors.As(err, &te):
			return errorResult(te.msg)
		case errors.As(err, &ae) && ae.Status < 500:
			return errorResult(ae.Message)
		}
		slog.ErrorContext(ctx, "MCP tool failed", "tool", tool.Name, "err", err)
		return errorResult("Internal server error")
	}
	res := asToolResult(out)
	if tool.output != nil && !res.isError {
		if !res.hasSC {
			return errorResult("Output validation error: Tool " + tool.Name + " has an output schema but no structured content was provided")
		}
		if issues := validateSchema(res.sc, tool.output); len(issues) > 0 {
			return errorResult("Output validation error: Invalid structured content for tool " + tool.Name + ": " + joinIssues(issues))
		}
	}
	return res
}

// toolResult is a CallToolResult in wire values.
type toolResult struct {
	content []any
	sc      any
	hasSC   bool
	isError bool
}

func errorResult(text string) toolResult {
	return toolResult{content: []any{Content{Type: "text", Text: text}.wire()}, isError: true}
}

// asToolResult turns a handler's return value into a result.
func asToolResult(out any) toolResult {
	var r *ToolResult
	switch v := out.(type) {
	case *ToolResult:
		r = v
	case ToolResult:
		r = &v
	case string:
		r = TextResult(v)
	default:
		w := toWire(out)
		r = TextResult(string(encode(w)))
		if isPlainObject(w) {
			r.StructuredContent = w
		}
	}
	res := toolResult{content: []any{}, isError: r.IsError}
	for _, c := range r.Content {
		res.content = append(res.content, c.wire())
	}
	if r.StructuredContent != nil {
		res.sc, res.hasSC = toWire(r.StructuredContent), true
	}
	return res
}

// projectToolResult is the codecs' projectCallToolResult: the text
// fallback for a non-object structuredContent (textFallback.ts), then,
// toward a 2025-era client, the {result: …} wrap (rev2025-11-25/codec.ts).
func projectToolResult(r toolResult, tool *Tool, modern bool) obj {
	if r.hasSC && !isPlainObject(r.sc) {
		hasText := false
		for _, c := range r.content {
			if t, _ := c.(obj).get("type"); t == "text" {
				hasText = true
			}
		}
		if !hasText {
			r.content = append(r.content, obj{{"type", "text"}, {"text", string(encode(r.sc))}})
		}
	}
	if r.hasSC && !modern && (!isPlainObject(r.sc) || (tool.output != nil && nonObjectRoot(tool.output))) {
		r.sc = obj{{"result", r.sc}}
	}
	out := obj{{"content", r.content}}
	if r.hasSC {
		out = append(out, member{"structuredContent", r.sc})
	}
	if r.isError {
		out = append(out, member{"isError", true})
	}
	return out
}
