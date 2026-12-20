package mcp

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"strings"

	"github.com/ashiknesin/tiny-ai-gateway/kit/api"
	"github.com/ashiknesin/tiny-ai-gateway/kit/auth"
)

// Protocol revisions the endpoint speaks.
const (
	// ProtocolVersion is the 2026-07-28 revision: no initialize, no
	// sessions, server/discover, the version in each request's _meta.
	ProtocolVersion = "2026-07-28"
	// metaProtocolVersion is the _meta key carrying a request's version.
	metaProtocolVersion = "io.modelcontextprotocol/protocolVersion"
	metaServerInfo      = "io.modelcontextprotocol/serverInfo"
)

// LegacyProtocolVersions are the 2025-era revisions served (statelessly)
// unless Options.RejectLegacyClients; the first is offered by default.
var LegacyProtocolVersions = []string{"2025-11-25", "2025-06-18", "2025-03-26", "2024-11-05"}

// JSON-RPC error codes.
const (
	CodeParseError     = -32700
	CodeInvalidRequest = -32600
	CodeMethodNotFound = -32601
	CodeInvalidParams  = -32602
	CodeInternalError  = -32603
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
	// InputSchema is a JSON Schema object (nil: {"type":"object"}). The
	// server checks arguments against: type, properties, required,
	// additionalProperties (false), enum, const, items, minimum, maximum,
	// exclusiveMinimum, exclusiveMaximum, minLength, maxLength, minItems,
	// maxItems.
	InputSchema  json.RawMessage
	OutputSchema json.RawMessage
	Annotations  *ToolAnnotations
	// Visible, when set, hides the tool from callers it returns false
	// for (an admin-only tool, say): it is neither listed nor callable.
	Visible func(Caller) bool
	Handler ToolHandler

	schema map[string]any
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
	if len(t.InputSchema) == 0 {
		t.InputSchema = json.RawMessage(`{"type":"object"}`)
	}
	if err := json.Unmarshal(t.InputSchema, &t.schema); err != nil || t.schema == nil {
		panic(fmt.Sprintf("mcp: tool %s: input schema is not a JSON object: %v", t.Name, err))
	}
	s.tools = append(s.tools, t)
}

// Whoami is a tool reporting the account the connection acts as and how
// it signed in, like groot's app server registers. Register it with
// s.AddTool(mcp.Whoami).
var Whoami = Tool{
	Name:         "whoami",
	Title:        "Who am I",
	Description:  "The account this MCP connection acts as, and how it signed in.",
	InputSchema:  json.RawMessage(`{"type":"object","properties":{}}`),
	OutputSchema: json.RawMessage(`{"type":"object","properties":{"email":{"type":"string"},"via":{"type":"string","enum":["oauth","api_key"]}},"required":["email","via"]}`),
	Annotations:  &ToolAnnotations{ReadOnlyHint: ptrBool(true)},
	Handler: func(_ context.Context, c Caller, _ json.RawMessage) (any, error) {
		return map[string]string{"email": c.User.Email, "via": c.Via}, nil
	},
}

func ptrBool(b bool) *bool { return &b }

// ── JSON-RPC ─────────────────────────────────────────────────────────

type rpcError struct {
	Code    int    `json:"code"`
	Message string `json:"message"`
	Data    any    `json:"data,omitempty"`
}

type rpcResponse struct {
	JSONRPC string          `json:"jsonrpc"`
	ID      json.RawMessage `json:"id"`
	Result  any             `json:"result,omitempty"`
	Error   *rpcError       `json:"error,omitempty"`
}

type rpcMessage struct {
	JSONRPC string          `json:"jsonrpc"`
	ID      json.RawMessage `json:"id"`
	Method  *string         `json:"method"`
	Params  json.RawMessage `json:"params"`
}

func writeRPC(w http.ResponseWriter, status int, v any) {
	w.Header().Set("Content-Type", "application/json")
	w.Header().Set("Cache-Control", "no-store")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(v)
}

func rpcFail(w http.ResponseWriter, status, code int, msg string) {
	writeRPC(w, status, rpcResponse{JSONRPC: "2.0", ID: json.RawMessage("null"), Error: &rpcError{Code: code, Message: msg}})
}

func (s *Service) versionSupported(v string) bool {
	if v == ProtocolVersion {
		return true
	}
	if s.opt.RejectLegacyClients {
		return false
	}
	for _, l := range LegacyProtocolVersions {
		if l == v {
			return true
		}
	}
	return false
}

func (s *Service) supportedVersions() []string {
	if s.opt.RejectLegacyClients {
		return []string{ProtocolVersion}
	}
	return append([]string{ProtocolVersion}, LegacyProtocolVersions...)
}

// serveRPC answers one authenticated POST to the endpoint.
func (s *Service) serveRPC(w http.ResponseWriter, r *http.Request, caller Caller) {
	if ct := r.Header.Get("Content-Type"); !strings.Contains(strings.ToLower(ct), "application/json") {
		rpcFail(w, http.StatusUnsupportedMediaType, -32000, "Unsupported Media Type: Content-Type must be application/json")
		return
	}
	if v := r.Header.Get("MCP-Protocol-Version"); v != "" && !s.versionSupported(v) {
		rpcFail(w, http.StatusBadRequest, -32000, "Bad Request: Unsupported protocol version: "+v)
		return
	}
	raw, err := io.ReadAll(io.LimitReader(r.Body, api.MaxBodyBytes+1))
	if err != nil {
		rpcFail(w, http.StatusBadRequest, CodeParseError, "Parse error")
		return
	}
	if len(raw) > api.MaxBodyBytes {
		rpcFail(w, http.StatusRequestEntityTooLarge, CodeInvalidRequest, "Request body is larger than 1 MB")
		return
	}
	raw = bytes.TrimSpace(raw)
	if !json.Valid(raw) {
		rpcFail(w, http.StatusBadRequest, CodeParseError, "Parse error")
		return
	}
	ctx := auth.WithUser(r.Context(), caller.User)
	if len(raw) > 0 && raw[0] == '[' {
		var batch []json.RawMessage
		_ = json.Unmarshal(raw, &batch)
		if len(batch) == 0 {
			rpcFail(w, http.StatusBadRequest, CodeInvalidRequest, "Invalid Request")
			return
		}
		out := []rpcResponse{}
		for _, m := range batch {
			if res, ok := s.handleMessage(ctx, m, caller); ok {
				out = append(out, res)
			}
		}
		if len(out) == 0 {
			w.WriteHeader(http.StatusAccepted)
			return
		}
		writeRPC(w, http.StatusOK, out)
		return
	}
	res, ok := s.handleMessage(ctx, raw, caller)
	if !ok {
		w.WriteHeader(http.StatusAccepted) // a notification or a response
		return
	}
	status := http.StatusOK
	if res.Error != nil && res.Error.Code == CodeInvalidRequest && string(res.ID) == "null" {
		status = http.StatusBadRequest
	}
	writeRPC(w, status, res)
}

// handleMessage answers one JSON-RPC message; ok is false when it needs
// no answer (a notification, or a response from the client).
func (s *Service) handleMessage(ctx context.Context, raw json.RawMessage, caller Caller) (rpcResponse, bool) {
	var m rpcMessage
	if err := json.Unmarshal(raw, &m); err != nil || m.JSONRPC != "2.0" {
		return rpcResponse{JSONRPC: "2.0", ID: json.RawMessage("null"), Error: &rpcError{Code: CodeInvalidRequest, Message: "Invalid Request"}}, true
	}
	if m.Method == nil {
		return rpcResponse{}, false // a response to a server request; nothing to do
	}
	if len(m.ID) == 0 || string(m.ID) == "null" {
		return rpcResponse{}, false // notifications/initialized, notifications/cancelled, …
	}
	res := rpcResponse{JSONRPC: "2.0", ID: m.ID}
	result, rerr := s.dispatch(ctx, *m.Method, m.Params, caller)
	if rerr != nil {
		res.Error = rerr
	} else {
		res.Result = result
	}
	return res, true
}

type requestParams struct {
	Meta            map[string]json.RawMessage `json:"_meta"`
	ProtocolVersion string                     `json:"protocolVersion"` // initialize
	Name            string                     `json:"name"`            // tools/call
	Arguments       json.RawMessage            `json:"arguments"`       // tools/call
}

func (s *Service) capabilities() map[string]any {
	return map[string]any{"tools": map[string]bool{"listChanged": false}}
}

func (s *Service) serverInfo() map[string]string {
	return map[string]string{"name": s.opt.ServerName, "version": s.opt.ServerVersion}
}

func (s *Service) dispatch(ctx context.Context, method string, rawParams json.RawMessage, caller Caller) (any, *rpcError) {
	var p requestParams
	if len(rawParams) > 0 && string(rawParams) != "null" {
		if err := json.Unmarshal(rawParams, &p); err != nil {
			return nil, &rpcError{Code: CodeInvalidParams, Message: "Invalid params"}
		}
	}
	if v, ok := p.Meta[metaProtocolVersion]; ok {
		var version string
		_ = json.Unmarshal(v, &version)
		if !s.versionSupported(version) {
			return nil, &rpcError{Code: CodeInvalidParams, Message: "Unsupported protocol version: " + version,
				Data: map[string]any{"supported": s.supportedVersions(), "requested": version}}
		}
	}
	switch method {
	case "initialize":
		if s.opt.RejectLegacyClients {
			return nil, &rpcError{Code: CodeInvalidParams, Message: "Unsupported protocol version: " + p.ProtocolVersion,
				Data: map[string]any{"supported": s.supportedVersions(), "requested": p.ProtocolVersion}}
		}
		version := LegacyProtocolVersions[0]
		for _, l := range LegacyProtocolVersions {
			if l == p.ProtocolVersion {
				version = l
			}
		}
		out := map[string]any{"protocolVersion": version, "capabilities": s.capabilities(), "serverInfo": s.serverInfo()}
		if s.opt.Instructions != "" {
			out["instructions"] = s.opt.Instructions
		}
		return out, nil
	case "server/discover":
		out := map[string]any{"supportedVersions": s.supportedVersions(), "capabilities": s.capabilities(),
			"_meta": map[string]any{metaServerInfo: s.serverInfo()}}
		if s.opt.Instructions != "" {
			out["instructions"] = s.opt.Instructions
		}
		return out, nil
	case "ping":
		return map[string]any{}, nil
	case "tools/list":
		tools := []map[string]any{}
		for _, t := range s.tools {
			if t.Visible != nil && !t.Visible(caller) {
				continue
			}
			d := map[string]any{"name": t.Name, "inputSchema": t.InputSchema}
			if t.Title != "" {
				d["title"] = t.Title
			}
			if t.Description != "" {
				d["description"] = t.Description
			}
			if len(t.OutputSchema) > 0 {
				d["outputSchema"] = t.OutputSchema
			}
			if t.Annotations != nil {
				d["annotations"] = t.Annotations
			}
			tools = append(tools, d)
		}
		return map[string]any{"tools": tools}, nil
	case "tools/call":
		return s.callTool(ctx, p, caller)
	}
	return nil, &rpcError{Code: CodeMethodNotFound, Message: "Method not found: " + method}
}

func (s *Service) callTool(ctx context.Context, p requestParams, caller Caller) (any, *rpcError) {
	var tool *Tool
	for i := range s.tools {
		if s.tools[i].Name == p.Name && (s.tools[i].Visible == nil || s.tools[i].Visible(caller)) {
			tool = &s.tools[i]
		}
	}
	if tool == nil {
		return nil, &rpcError{Code: CodeInvalidParams, Message: "Tool " + p.Name + " not found"}
	}
	args := p.Arguments
	if len(args) == 0 || string(args) == "null" {
		args = json.RawMessage("{}")
	}
	var value any
	_ = json.Unmarshal(args, &value)
	if problems := validateSchema(value, tool.schema, ""); len(problems) > 0 {
		return TextResultError("Input validation error: Invalid arguments for tool " + tool.Name + ": " +
			strings.Join(problems, "; ")), nil
	}
	out, err := tool.Handler(ctx, caller, args)
	if err != nil {
		var te toolError
		var ae *api.Error
		switch {
		case errors.As(err, &te):
			return TextResultError(te.msg), nil
		case errors.As(err, &ae) && ae.Status < 500:
			return TextResultError(ae.Message), nil
		}
		slog.ErrorContext(ctx, "MCP tool failed", "tool", tool.Name, "err", err)
		return TextResultError("Internal server error"), nil
	}
	switch v := out.(type) {
	case *ToolResult:
		if v.Content == nil {
			v.Content = []Content{}
		}
		return v, nil
	case ToolResult:
		if v.Content == nil {
			v.Content = []Content{}
		}
		return v, nil
	case string:
		return TextResult(v), nil
	}
	text, err := json.Marshal(out)
	if err != nil {
		slog.ErrorContext(ctx, "MCP tool result is not JSON", "tool", tool.Name, "err", err)
		return TextResultError("Internal server error"), nil
	}
	res := TextResult(string(text))
	if t := bytes.TrimSpace(text); len(t) > 0 && t[0] == '{' {
		res.StructuredContent = json.RawMessage(text)
	}
	return res, nil
}

// TextResultError is an error result of one text block.
func TextResultError(text string) *ToolResult {
	r := TextResult(text)
	r.IsError = true
	return r
}
