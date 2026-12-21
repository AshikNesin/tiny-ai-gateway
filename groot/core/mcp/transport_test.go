package mcp

import (
	"bufio"
	"context"
	"encoding/json"
	"io"
	"net/http"
	"strings"
	"testing"
	"time"
)

// Wire tests: every expected status, header and body below is what
// groot's endpoint (createMcpHandler from @modelcontextprotocol/server
// 2.4.0, with groot's options) answers to the same request — read off
// the SDK source named in each comment and checked by running the SDK
// itself on the same requests.

const (
	accept      = "application/json, text/event-stream"
	envelope    = `"_meta":{"io.modelcontextprotocol/protocolVersion":"2026-07-28","io.modelcontextprotocol/clientCapabilities":{}}`
	stampedMeta = `"_meta":{"io.modelcontextprotocol/serverInfo":{"name":"groot","version":"1.0.0"}}`
	whoamiTool  = `{"name":"whoami","title":"Who am I","description":"The account this MCP connection acts as, and how it signed in.","inputSchema":{"type":"object","$schema":"https://json-schema.org/draft/2020-12/schema","properties":{}},"annotations":{"readOnlyHint":true},"outputSchema":{"$schema":"https://json-schema.org/draft/2020-12/schema","type":"object","properties":{"email":{"type":"string"},"via":{"type":"string","enum":["oauth","api_key"]}},"required":["email","via"],"additionalProperties":false}}`
	addTool     = `{"name":"add","description":"Add two numbers.","inputSchema":{"type":"object","properties":{"a":{"type":"integer","maximum":100},"b":{"type":"integer"}},"required":["a","b"],"additionalProperties":false}}`
	findTool    = `{"name":"find_post","inputSchema":{"type":"object","properties":{}}}`
)

// The headers of every SSE answer (perRequestTransport.ts upgradeToSse,
// streamableHttp.ts handlePostRequest, listenRouter.ts serve).
var sseHeaders = map[string]string{"Content-Type": "text/event-stream", "Cache-Control": "no-cache, no-transform",
	"Connection": "keep-alive", "X-Accel-Buffering": "no"}

var jsonHeaders = map[string]string{"Content-Type": "application/json", "Cache-Control": ""}

// post sends body to /mcp with key and exactly the headers given.
func (e *env) post(key string, hdr map[string]string, body string) response {
	e.t.Helper()
	h := map[string]string{"Authorization": "Bearer " + key}
	for k, v := range hdr {
		h[k] = v
	}
	return e.do("POST", "/mcp", strings.NewReader(body), h)
}

// modern are a 2026-07-28 request's headers (SEP-2243 standard headers).
func modern(method, name string) map[string]string {
	h := map[string]string{"Content-Type": "application/json", "Accept": accept, "MCP-Protocol-Version": "2026-07-28", "Mcp-Method": method}
	if name != "" {
		h["Mcp-Name"] = name
	}
	return h
}

func legacy() map[string]string {
	return map[string]string{"Content-Type": "application/json", "Accept": accept}
}

// expect checks a response's status, the headers named (""; absent) and
// its body, byte for byte.
func expect(t *testing.T, name string, r response, status int, hdr map[string]string, body string) {
	t.Helper()
	if r.status != status {
		t.Errorf("%s: status = %d, want %d (%s)", name, r.status, status, r.body)
	}
	for k, v := range hdr {
		if got := r.header.Get(k); got != v {
			t.Errorf("%s: %s = %q, want %q", name, k, got, v)
		}
	}
	if string(r.body) != body {
		t.Errorf("%s: body =\n%s\nwant\n%s", name, r.body, body)
	}
}

func sse(frames ...string) string {
	var b strings.Builder
	for _, f := range frames {
		b.WriteString("event: message\ndata: " + f + "\n\n")
	}
	return b.String()
}

func TestModernExchange(t *testing.T) {
	e := newEnv(t, setup{})
	key := e.svc.mustKey(t, e.adaID)

	// Server._ondiscover, stamped by rev2026-07-28/encodeContract.ts
	// (resultType, fillCacheFields' ttlMs/cacheScope defaults from
	// resultCacheHints.ts, stampServerInfoMeta); Protocol's response
	// order {result, jsonrpc, id}; perRequestTransport.ts send() answers
	// one JSON body with Content-Type application/json.
	r := e.post(key, modern("server/discover", ""), `{"jsonrpc":"2.0","id":1,"method":"server/discover","params":{`+envelope+`}}`)
	expect(t, "discover", r, 200, jsonHeaders,
		`{"result":{"supportedVersions":["2026-07-28"],"capabilities":{"tools":{"listChanged":true}},"resultType":"complete","ttlMs":0,"cacheScope":"private",`+stampedMeta+`},"jsonrpc":"2.0","id":1}`)

	// McpServer.setToolRequestHandlers' tools/list: name, title,
	// description, inputSchema (EMPTY_OBJECT_JSON_SCHEMA when none),
	// annotations, outputSchema, in registration order; hidden tools are
	// not registered. The modern path never checks Accept
	// (createMcpHandler serveModern).
	hdr := modern("tools/list", "")
	delete(hdr, "Accept")
	r = e.post(key, hdr, `{"jsonrpc":"2.0","id":1,"method":"tools/list","params":{`+envelope+`}}`)
	expect(t, "tools/list", r, 200, jsonHeaders,
		`{"result":{"tools":[`+whoamiTool+`,`+addTool+`,`+findTool+`],"resultType":"complete","ttlMs":0,"cacheScope":"private",`+stampedMeta+`},"jsonrpc":"2.0","id":1}`)

	call := func(name, args string) response {
		p := `{"jsonrpc":"2.0","id":1,"method":"tools/call","params":{` + envelope + `,"name":"` + name + `"`
		if args != "" {
			p += `,"arguments":` + args
		}
		return e.post(key, modern("tools/call", name), p+`}}`)
	}
	// tools/call results carry resultType and serverInfo but no cache
	// fields (tools/call is not in CACHEABLE_RESULT_METHODS).
	expect(t, "whoami", call("whoami", "{}"), 200, jsonHeaders,
		`{"result":{"content":[{"type":"text","text":"{\"email\":\"ada@example.com\",\"via\":\"api_key\"}"}],"structuredContent":{"email":"ada@example.com","via":"api_key"},"resultType":"complete",`+stampedMeta+`},"jsonrpc":"2.0","id":1}`)
	expect(t, "add", call("add", `{"a":2,"b":40}`), 200, jsonHeaders,
		`{"result":{"content":[{"type":"text","text":"{\"sum\":42}"}],"structuredContent":{"sum":42},"resultType":"complete",`+stampedMeta+`},"jsonrpc":"2.0","id":1}`)
	// McpServer.validateToolInput: "Input validation error: …" with
	// validateStandardSchema's "path: message, …" (zod's messages and
	// order: shape keys, then unrecognized keys), as a tool error
	// (createToolError).
	expect(t, "add invalid", call("add", `{"a":101,"b":"x","c":1}`), 200, jsonHeaders,
		`{"result":{"content":[{"type":"text","text":"Input validation error: Invalid arguments for tool add: a: Too big: expected number to be <=100, b: Invalid input: expected number, received string, Unrecognized key: \"c\""}],"isError":true,"resultType":"complete",`+stampedMeta+`},"jsonrpc":"2.0","id":1}`)
	expect(t, "add not ints", call("add", `{"a":1.5,"b":1e300}`), 200, jsonHeaders,
		`{"result":{"content":[{"type":"text","text":"Input validation error: Invalid arguments for tool add: a: Invalid input: expected int, received number, b: Too big: expected int to be <=9007199254740991"}],"isError":true,"resultType":"complete",`+stampedMeta+`},"jsonrpc":"2.0","id":1}`)
	// A thrown error is a tool error with its message (tools/call's catch).
	expect(t, "find_post", call("find_post", "{}"), 200, jsonHeaders,
		`{"result":{"content":[{"type":"text","text":"Post not found"}],"isError":true,"resultType":"complete",`+stampedMeta+`},"jsonrpc":"2.0","id":1}`)
	// An unknown (here: hidden) tool is a protocol error, in-band (200):
	// it is raised by the handler, after the dispatch window.
	expect(t, "hidden tool", call("admin_only", ""), 200, jsonHeaders,
		`{"jsonrpc":"2.0","id":1,"error":{"code":-32602,"message":"Tool admin_only not found"}}`)
	// The params schema check: String(zodError), the issues as indented JSON.
	r = e.post(key, modern("tools/call", ""), `{"jsonrpc":"2.0","id":1,"method":"tools/call","params":{`+envelope+`,"arguments":[1]}}`)
	expect(t, "no name", r, 200, jsonHeaders,
		`{"jsonrpc":"2.0","id":1,"error":{"code":-32602,"message":"Invalid tools/call request: [\n  {\n    \"expected\": \"string\",\n    \"code\": \"invalid_type\",\n    \"path\": [\n      \"params\",\n      \"name\"\n    ],\n    \"message\": \"Invalid input: expected string, received undefined\"\n  },\n  {\n    \"expected\": \"record\",\n    \"code\": \"invalid_type\",\n    \"path\": [\n      \"params\",\n      \"arguments\"\n    ],\n    \"message\": \"Invalid input: expected record, received array\"\n  }\n]"}}`)
	r = e.post(key, modern("tools/list", ""), `{"jsonrpc":"2.0","id":1,"method":"tools/list","params":{`+envelope+`,"cursor":5}}`)
	expect(t, "bad cursor", r, 200, jsonHeaders,
		`{"jsonrpc":"2.0","id":1,"error":{"code":-32603,"message":"[\n  {\n    \"expected\": \"string\",\n    \"code\": \"invalid_type\",\n    \"path\": [\n      \"params\",\n      \"cursor\"\n    ],\n    \"message\": \"Invalid input: expected string, received number\"\n  }\n]"}}`)

	// No handler: Protocol answers Method not found at once, inside the
	// per-request transport's dispatch window, so send() maps it through
	// LADDER_ERROR_HTTP_STATUS to 404. 2025-era methods are not served on
	// the modern path (installModernOnlyHandlers).
	for _, method := range []string{"ping", "initialize", "prompts/list", "resources/list", "logging/setLevel", "x/custom"} {
		r = e.post(key, modern(method, ""), `{"jsonrpc":"2.0","id":1,"method":"`+method+`","params":{`+envelope+`}}`)
		expect(t, method, r, 404, jsonHeaders, `{"jsonrpc":"2.0","id":1,"error":{"code":-32601,"message":"Method not found"}}`)
	}

	// A notification is handed to the server and acknowledged
	// (PerRequestHTTPServerTransport.handleMessage).
	r = e.post(key, modern("notifications/initialized", ""), `{"jsonrpc":"2.0","method":"notifications/initialized","params":{`+envelope+`}}`)
	expect(t, "notification", r, 202, map[string]string{"Content-Type": ""}, "")
}

func TestModernNotifyUpgradesToSSE(t *testing.T) {
	e := newEnv(t, setup{})
	e.svc.AddTool(Tool{Name: "progress", Description: "notifies first", Handler: func(ctx context.Context, _ Caller, _ json.RawMessage) (any, error) {
		if err := Notify(ctx, "notifications/progress", json.RawMessage(`{"progressToken":7,"progress":1,"total":2}`)); err != nil {
			return nil, err
		}
		return "done", nil
	}})
	key := e.svc.mustKey(t, e.adaID)

	// perRequestTransport.ts send(): a related notification before the
	// result upgrades the answer to SSE (upgradeToSse), the result is the
	// last frame (writeMessageFrame, finalizeStream).
	r := e.post(key, modern("tools/call", "progress"), `{"jsonrpc":"2.0","id":"p","method":"tools/call","params":{`+envelope+`,"name":"progress"}}`)
	expect(t, "modern progress", r, 200, sseHeaders, sse(
		`{"jsonrpc":"2.0","method":"notifications/progress","params":{"progressToken":7,"progress":1,"total":2}}`,
		`{"result":{"content":[{"type":"text","text":"done"}],"resultType":"complete",`+stampedMeta+`},"jsonrpc":"2.0","id":"p"}`))

	// The same on the 2025 leg: its answer is SSE from the start
	// (streamableHttp.ts handlePostRequest, writeSSEEvent).
	r = e.post(key, legacy(), `{"jsonrpc":"2.0","id":3,"method":"tools/call","params":{"name":"progress"}}`)
	expect(t, "legacy progress", r, 200, sseHeaders, sse(
		`{"jsonrpc":"2.0","method":"notifications/progress","params":{"progressToken":7,"progress":1,"total":2}}`,
		`{"result":{"content":[{"type":"text","text":"done"}]},"jsonrpc":"2.0","id":3}`))

	if err := Notify(context.Background(), "notifications/progress", nil); err == nil {
		t.Fatal("Notify outside a request = nil error")
	}
}

func TestModernHeaderLadder(t *testing.T) {
	e := newEnv(t, setup{})
	key := e.svc.mustKey(t, e.adaID)
	list := `{"jsonrpc":"2.0","id":1,"method":"tools/list","params":{` + envelope + `}}`
	call := `{"jsonrpc":"2.0","id":1,"method":"tools/call","params":{` + envelope + `,"name":"whoami"}}`
	mismatch := func(header, body string) string {
		return `{"jsonrpc":"2.0","error":{"code":-32020,"message":"Bad Request: the request headers and body disagree: ` + body +
			`","data":{"mismatch":{"header":"` + header + `","body":"` + body + `"}}},"id":1}`
	}
	without := func(h map[string]string, k string) map[string]string { delete(h, k); return h }
	with := func(h map[string]string, k, v string) map[string]string { h[k] = v; return h }

	cases := []struct {
		name   string
		hdr    map[string]string
		body   string
		status int
		want   string
	}{
		// inboundClassification.ts validateStandardRequestHeaders.
		{"no version header", without(modern("tools/list", ""), "MCP-Protocol-Version"), list, 400,
			mismatch("(missing)", "the body envelope names protocol version 2026-07-28 but the required MCP-Protocol-Version header is absent")},
		{"no method header", without(modern("tools/list", ""), "Mcp-Method"), list, 400,
			mismatch("(missing)", "the body names method tools/list but the required Mcp-Method header is absent")},
		{"no name header", modern("tools/call", ""), call, 400,
			mismatch("(missing)", `the body carries params.name=\"whoami\" but the required Mcp-Name header is absent`)},
		{"name mismatch", modern("tools/call", "add"), call, 400,
			mismatch("add", `the body carries params.name=\"whoami\" but the Mcp-Name header names \"add\"`)},
		{"bad base64 name", modern("tools/call", "=?base64?***?="), call, 400,
			mismatch("=?base64?***?=", "the Mcp-Name header carries an invalid Base64 sentinel value")},
		// decodeMcpParamValue: a Base64 sentinel names the same tool.
		{"base64 name", modern("tools/call", "=?base64?d2hvYW1p?="), call, 200,
			`{"result":{"content":[{"type":"text","text":"{\"email\":\"ada@example.com\",\"via\":\"api_key\"}"}],"structuredContent":{"email":"ada@example.com","via":"api_key"},"resultType":"complete",` + stampedMeta + `},"jsonrpc":"2.0","id":1}`},
		// classifyInboundRequest's cross-checks.
		{"method mismatch", modern("tools/call", ""), list, 400,
			mismatch("tools/call", "the body names method tools/list but the Mcp-Method header names tools/call")},
		{"version mismatch", with(modern("tools/list", ""), "MCP-Protocol-Version", "2025-11-25"), list, 400,
			mismatch("2025-11-25", "the body envelope names protocol version 2026-07-28 but the MCP-Protocol-Version header names 2025-11-25")},
		// createMcpHandler serveModern: UnsupportedProtocolVersionError.
		{"unknown version", with(modern("tools/list", ""), "MCP-Protocol-Version", "2027-01-01"),
			`{"jsonrpc":"2.0","id":"s","method":"tools/list","params":{"_meta":{"io.modelcontextprotocol/protocolVersion":"2027-01-01","io.modelcontextprotocol/clientCapabilities":{}}}}`, 400,
			`{"jsonrpc":"2.0","error":{"code":-32022,"message":"Unsupported protocol version: 2027-01-01","data":{"supported":["2026-07-28"],"requested":"2027-01-01"}},"id":"s"}`},
		// The 2026 codec's validateEnvelopeMeta, first issue.
		{"envelope without capabilities", modern("tools/list", ""),
			`{"jsonrpc":"2.0","id":1,"method":"tools/list","params":{"_meta":{"io.modelcontextprotocol/protocolVersion":"2026-07-28"}}}`, 400,
			`{"jsonrpc":"2.0","error":{"code":-32602,"message":"Invalid _meta envelope for protocol revision 2026-07-28: io.modelcontextprotocol/clientCapabilities: missing","data":{"envelope":{"key":"io.modelcontextprotocol/clientCapabilities","problem":"missing"}}},"id":1}`},
		{"bad log level", modern("tools/list", ""),
			`{"jsonrpc":"2.0","id":1,"method":"tools/list","params":{"_meta":{"io.modelcontextprotocol/protocolVersion":"2026-07-28","io.modelcontextprotocol/clientCapabilities":{},"io.modelcontextprotocol/logLevel":"loud"}}}`, 400,
			`{"jsonrpc":"2.0","error":{"code":-32602,"message":"Invalid _meta envelope for protocol revision 2026-07-28: io.modelcontextprotocol/logLevel: Invalid option: expected one of \"debug\"|\"info\"|\"notice\"|\"warning\"|\"error\"|\"critical\"|\"alert\"|\"emergency\"","data":{"envelope":{"key":"io.modelcontextprotocol/logLevel","problem":"Invalid option: expected one of \"debug\"|\"info\"|\"notice\"|\"warning\"|\"error\"|\"critical\"|\"alert\"|\"emergency\""}}},"id":1}`},
		// A modern header without the envelope.
		{"header without envelope", modern("tools/list", ""), `{"jsonrpc":"2.0","id":1,"method":"tools/list"}`, 400,
			`{"jsonrpc":"2.0","error":{"code":-32602,"message":"Invalid params: the MCP-Protocol-Version header names protocol revision 2026-07-28, but the request is missing the required per-request envelope key(s): _meta","data":{"envelope":{"missing":["_meta"]}}},"id":1}`},
		// A notification: no Mcp-Method required, but checked when sent.
		{"notification", without(modern("", ""), "Mcp-Method"), `{"jsonrpc":"2.0","method":"notifications/initialized"}`, 202, ``},
		{"notification method mismatch", modern("notifications/cancelled", ""), `{"jsonrpc":"2.0","method":"notifications/initialized"}`, 400,
			`{"jsonrpc":"2.0","error":{"code":-32020,"message":"Bad Request: the request headers and body disagree: the notification body names method notifications/initialized but the Mcp-Method header names notifications/cancelled","data":{"mismatch":{"header":"notifications/cancelled","body":"the notification body names method notifications/initialized but the Mcp-Method header names notifications/cancelled"}}},"id":null}`},
	}
	for _, c := range cases {
		r := e.post(key, c.hdr, c.body)
		expect(t, c.name, r, c.status, nil, c.want)
	}
}

// readFrame reads one SSE frame (up to its blank line).
func readFrame(t *testing.T, br *bufio.Reader) string {
	t.Helper()
	var b strings.Builder
	for {
		line, err := br.ReadString('\n')
		b.WriteString(line)
		if err != nil {
			if b.Len() == 0 && err == io.EOF {
				return "<EOF>"
			}
			t.Fatalf("read frame: %v (%q)", err, b.String())
		}
		if line == "\n" {
			return b.String()
		}
	}
}

func TestListen(t *testing.T) {
	e := newEnv(t, setup{})
	key := e.svc.mustKey(t, e.adaID)
	old := keepAliveInterval
	keepAliveInterval = 50 * time.Millisecond
	t.Cleanup(func() { keepAliveInterval = old })

	listen := func(id, filter string) *http.Response {
		req, _ := http.NewRequest("POST", e.srv.URL+"/mcp", strings.NewReader(
			`{"jsonrpc":"2.0","id":`+id+`,"method":"subscriptions/listen","params":{`+envelope+`,"notifications":`+filter+`}}`))
		for k, v := range modern("subscriptions/listen", "") {
			req.Header.Set(k, v)
		}
		req.Header.Set("Authorization", "Bearer "+key)
		res, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { res.Body.Close() })
		return res
	}

	// listenRouter.ts serve(): the ack names the honored subset
	// (honoredSubset: toolsListChanged, which the tools capability
	// advertises), stamped with the subscription id (the request id); the
	// stream then carries keepalives and change notifications.
	res := listen("1", `{"toolsListChanged":true,"promptsListChanged":true}`)
	for k, v := range sseHeaders {
		if got := res.Header.Get(k); got != v {
			t.Errorf("listen %s = %q, want %q", k, got, v)
		}
	}
	br := bufio.NewReader(res.Body)
	if got := readFrame(t, br); got != sse(`{"jsonrpc":"2.0","method":"notifications/subscriptions/acknowledged","params":{"notifications":{"toolsListChanged":true},"_meta":{"io.modelcontextprotocol/subscriptionId":1}}}`) {
		t.Fatalf("ack = %q", got)
	}
	if got := readFrame(t, br); got != ": keepalive\n\n" {
		t.Fatalf("keepalive = %q", got)
	}
	e.svc.NotifyToolsChanged()
	got := readFrame(t, br)
	for got == ": keepalive\n\n" {
		got = readFrame(t, br)
	}
	if got != sse(`{"jsonrpc":"2.0","method":"notifications/tools/list_changed","params":{"_meta":{"io.modelcontextprotocol/subscriptionId":1}}}`) {
		t.Fatalf("list_changed = %q", got)
	}
	// handler.close() → closeAll: the graceful-close result, then EOF.
	e.svc.Close()
	got = readFrame(t, br)
	for got == ": keepalive\n\n" {
		got = readFrame(t, br)
	}
	if got != sse(`{"jsonrpc":"2.0","id":1,"result":{"resultType":"complete","_meta":{"io.modelcontextprotocol/subscriptionId":1,"io.modelcontextprotocol/serverInfo":{"name":"groot","version":"1.0.0"}}}}`) {
		t.Fatalf("close = %q", got)
	}
	if got = readFrame(t, br); got != "<EOF>" {
		t.Fatalf("after close = %q", got)
	}

	// Nothing honored: the ack, then the graceful close at once.
	res = listen(`"L"`, `{}`)
	body, _ := io.ReadAll(res.Body)
	if string(body) != sse(
		`{"jsonrpc":"2.0","method":"notifications/subscriptions/acknowledged","params":{"notifications":{},"_meta":{"io.modelcontextprotocol/subscriptionId":"L"}}}`,
		`{"jsonrpc":"2.0","id":"L","result":{"resultType":"complete","_meta":{"io.modelcontextprotocol/subscriptionId":"L","io.modelcontextprotocol/serverInfo":{"name":"groot","version":"1.0.0"}}}}`) {
		t.Fatalf("empty listen = %q", body)
	}

	// An invalid filter is answered in-band with 200 (jsonRpcError).
	r := e.post(key, modern("subscriptions/listen", ""), `{"jsonrpc":"2.0","id":"L","method":"subscriptions/listen","params":{`+envelope+`,"notifications":{"toolsListChanged":"yes"}}}`)
	expect(t, "bad filter", r, 200, jsonHeaders,
		`{"jsonrpc":"2.0","error":{"code":-32602,"message":"Invalid params: 'notifications' is required and must be a valid SubscriptionFilter"},"id":"L"}`)

	// maxSubscriptions (DEFAULT_MAX_SUBSCRIPTIONS, 1024) open streams.
	for range maxSubscriptions {
		e.svc.bus.add()
	}
	r = e.post(key, modern("subscriptions/listen", ""), `{"jsonrpc":"2.0","id":2,"method":"subscriptions/listen","params":{`+envelope+`,"notifications":{"toolsListChanged":true}}}`)
	expect(t, "limit", r, 200, jsonHeaders, `{"jsonrpc":"2.0","error":{"code":-32603,"message":"Subscription limit reached"},"id":2}`)
}

func TestEntryErrors(t *testing.T) {
	e := newEnv(t, setup{})
	key := e.svc.mustKey(t, e.adaID)
	ping := `{"jsonrpc":"2.0","id":5,"method":"ping"}`
	pong := sse(`{"result":{},"jsonrpc":"2.0","id":5}`)
	unsupported := `{"jsonrpc":"2.0","error":{"code":-32000,"message":"Unsupported Media Type: Content-Type must be application/json"},"id":null}`

	cases := []struct {
		name   string
		hdr    map[string]string
		body   string
		status int
		want   string
	}{
		// createMcpHandler handle(): isJsonContentType (mediaType.ts).
		{"no content type", map[string]string{"Accept": accept}, ping, 415, unsupported},
		{"text/plain", map[string]string{"Content-Type": "text/plain; a=application/json", "Accept": accept}, ping, 415, unsupported},
		{"list of types", map[string]string{"Content-Type": "application/json; charset=utf-8, text/html", "Accept": accept}, ping, 415, unsupported},
		{"charset", map[string]string{"Content-Type": "Application/JSON; charset=utf-8", "Accept": accept}, ping, 200, pong},
		// readRequestBody's TextDecoder drops a byte order mark.
		{"bom", legacy(), "\ufeff" + ping, 200, pong},
		// No JSON body: the stateless leg's checks (Accept, then the parse).
		{"bad json", legacy(), `{nope`, 400, `{"jsonrpc":"2.0","error":{"code":-32700,"message":"Parse error: Invalid JSON"},"id":null}`},
		{"empty body", legacy(), ``, 400, `{"jsonrpc":"2.0","error":{"code":-32700,"message":"Parse error: Invalid JSON"},"id":null}`},
		{"bad json, no accept", map[string]string{"Content-Type": "application/json"}, `{nope`, 406,
			`{"jsonrpc":"2.0","error":{"code":-32000,"message":"Not Acceptable: Client must accept both application/json and text/event-stream"},"id":null}`},
		// classifyInboundRequest's rejections; echoableRequestId.
		{"not json-rpc", legacy(), `{"id":1}`, 400, `{"jsonrpc":"2.0","error":{"code":-32600,"message":"Bad Request: the request body is not a valid JSON-RPC message"},"id":null}`},
		{"fractional id", legacy(), `{"jsonrpc":"2.0","id":1.5,"method":"ping"}`, 400, `{"jsonrpc":"2.0","error":{"code":-32600,"message":"Bad Request: the request body is not a valid JSON-RPC message"},"id":1.5}`},
		{"params array", legacy(), `{"jsonrpc":"2.0","id":1,"method":"ping","params":[]}`, 400, `{"jsonrpc":"2.0","error":{"code":-32600,"message":"Bad Request: the request body is not a valid JSON-RPC message"},"id":1}`},
		{"empty batch", legacy(), `[]`, 400, `{"jsonrpc":"2.0","error":{"code":-32600,"message":"Bad Request: empty JSON-RPC batch"},"id":null}`},
		{"invalid in batch", legacy(), `[` + ping + `,{}]`, 400, `{"jsonrpc":"2.0","error":{"code":-32600,"message":"Bad Request: JSON-RPC batch contains an invalid message"},"id":null}`},
		{"modern in batch", legacy(), `[{"jsonrpc":"2.0","id":1,"method":"tools/list","params":{` + envelope + `}}]`, 400,
			`{"jsonrpc":"2.0","error":{"code":-32600,"message":"Bad Request: JSON-RPC batches may not contain requests for protocol revision 2026-07-28 or later"},"id":null}`},
	}
	for _, c := range cases {
		expect(t, c.name, e.post(key, c.hdr, c.body), c.status, nil, c.want)
	}

	// readRequestBody: over DEFAULT_MAX_REQUEST_BODY_SIZE is 413.
	r := e.post(key, legacy(), `{"jsonrpc":"2.0","id":5,"method":"ping","params":{"x":"`+strings.Repeat("a", 4<<20)+`"}}`)
	expect(t, "too large", r, 413, jsonHeaders, `{"jsonrpc":"2.0","error":{"code":-32000,"message":"Payload Too Large: Request body must not exceed 4194304 bytes"},"id":null}`)

	// createLegacyStatelessFallback: only POST, 405 with Allow: POST
	// (jsonRpcErrorResponse).
	for _, method := range []string{"GET", "DELETE", "PUT"} {
		r = e.do(method, "/mcp", nil, map[string]string{"Authorization": "Bearer " + key})
		expect(t, method, r, 405, map[string]string{"Allow": "POST", "Content-Type": "application/json"},
			`{"jsonrpc":"2.0","error":{"code":-32000,"message":"Method not allowed."},"id":null}`)
	}

	// groot's auth layer, unchanged: Origin check, exposed headers.
	r = e.post(key, map[string]string{"Content-Type": "application/json", "Origin": "https://evil.example.com"}, `{}`)
	if r.status != 403 || string(r.body) != `{"error":"forbidden","error_description":"Origin not allowed"}`+"\n" {
		t.Fatalf("bad origin = %d %q", r.status, r.body)
	}
	r = e.post(key, map[string]string{"Content-Type": "application/json", "Accept": accept, "Origin": origin}, ping)
	expect(t, "own origin", r, 200, map[string]string{"Access-Control-Expose-Headers": "WWW-Authenticate, MCP-Protocol-Version"}, pong)
}

func TestLegacyStateless(t *testing.T) {
	e := newEnv(t, setup{})
	key := e.svc.mustKey(t, e.adaID)

	// Server._oninitialize: the client's version when supported, else the
	// newest; capabilities as McpServer registers them. Every request is
	// answered over SSE, the stream ending with the last answer
	// (streamableHttp.ts handlePostRequest and send()).
	r := e.post(key, legacy(), `{"jsonrpc":"2.0","id":0,"method":"initialize","params":{"protocolVersion":"2025-06-18","capabilities":{},"clientInfo":{"name":"t","version":"1"}}}`)
	expect(t, "initialize", r, 200, sseHeaders,
		sse(`{"result":{"protocolVersion":"2025-06-18","capabilities":{"tools":{"listChanged":true}},"serverInfo":{"name":"groot","version":"1.0.0"}},"jsonrpc":"2.0","id":0}`))
	r = e.post(key, legacy(), `{"jsonrpc":"2.0","id":0,"method":"initialize","params":{"protocolVersion":"2026-07-28","capabilities":{},"clientInfo":{"name":"t","version":"1"}}}`)
	expect(t, "initialize unknown", r, 200, sseHeaders,
		sse(`{"result":{"protocolVersion":"2025-11-25","capabilities":{"tools":{"listChanged":true}},"serverInfo":{"name":"groot","version":"1.0.0"}},"jsonrpc":"2.0","id":0}`))
	// The 2025 schema's params check, raised in the handler: -32603 with
	// String(zodError).
	r = e.post(key, legacy(), `{"jsonrpc":"2.0","id":0,"method":"initialize","params":{"protocolVersion":"2025-06-18","capabilities":{},"clientInfo":{}}}`)
	expect(t, "initialize bad params", r, 200, sseHeaders,
		sse(`{"jsonrpc":"2.0","id":0,"error":{"code":-32603,"message":"[\n  {\n    \"expected\": \"string\",\n    \"code\": \"invalid_type\",\n    \"path\": [\n      \"params\",\n      \"clientInfo\",\n      \"name\"\n    ],\n    \"message\": \"Invalid input: expected string, received undefined\"\n  },\n  {\n    \"expected\": \"string\",\n    \"code\": \"invalid_type\",\n    \"path\": [\n      \"params\",\n      \"clientInfo\",\n      \"version\"\n    ],\n    \"message\": \"Invalid input: expected string, received undefined\"\n  }\n]"}}`))
	// classifyInboundRequest: initialize under a modern header.
	h := legacy()
	h["MCP-Protocol-Version"] = "2026-07-28"
	r = e.post(key, h, `{"jsonrpc":"2.0","id":0,"method":"initialize","params":{"protocolVersion":"2025-06-18","capabilities":{},"clientInfo":{"name":"t","version":"1"}}}`)
	expect(t, "initialize modern header", r, 400, jsonHeaders,
		`{"jsonrpc":"2.0","error":{"code":-32020,"message":"Bad Request: the request headers and body disagree: an initialize request (legacy handshake) was sent with a modern MCP-Protocol-Version header","data":{"mismatch":{"header":"2026-07-28","body":"an initialize request (legacy handshake) was sent with a modern MCP-Protocol-Version header"}}},"id":0}`)

	// Notifications (and posted responses) alone: 202, no body.
	expect(t, "notification", e.post(key, legacy(), `{"jsonrpc":"2.0","method":"notifications/initialized"}`), 202, map[string]string{"Content-Type": ""}, "")
	expect(t, "response", e.post(key, legacy(), `{"jsonrpc":"2.0","id":1,"result":{}}`), 202, nil, "")

	// No 2026 stamps toward a 2025-era client.
	r = e.post(key, legacy(), `{"jsonrpc":"2.0","id":2,"method":"tools/list"}`)
	expect(t, "tools/list", r, 200, sseHeaders, sse(`{"result":{"tools":[`+whoamiTool+`,`+addTool+`,`+findTool+`]},"jsonrpc":"2.0","id":2}`))
	r = e.post(key, legacy(), `{"jsonrpc":"2.0","id":3,"method":"tools/call","params":{"name":"whoami","arguments":{}}}`)
	expect(t, "whoami", r, 200, sseHeaders,
		sse(`{"result":{"content":[{"type":"text","text":"{\"email\":\"ada@example.com\",\"via\":\"api_key\"}"}],"structuredContent":{"email":"ada@example.com","via":"api_key"}},"jsonrpc":"2.0","id":3}`))
	r = e.post(key, legacy(), `{"jsonrpc":"2.0","id":5,"method":"tools/call","params":{"name":"add","arguments":{"a":101,"b":"x","c":1}}}`)
	expect(t, "add invalid", r, 200, sseHeaders,
		sse(`{"result":{"content":[{"type":"text","text":"Input validation error: Invalid arguments for tool add: a: Too big: expected number to be <=100, b: Invalid input: expected number, received string, Unrecognized key: \"c\""}],"isError":true},"jsonrpc":"2.0","id":5}`))
	r = e.post(key, legacy(), `{"jsonrpc":"2.0","id":5,"method":"tools/call","params":{"name":"find_post","task":{"ttl":"x"}}}`)
	expect(t, "bad task", r, 200, sseHeaders,
		sse(`{"jsonrpc":"2.0","id":5,"error":{"code":-32602,"message":"Invalid tools/call request: [\n  {\n    \"expected\": \"number\",\n    \"code\": \"invalid_type\",\n    \"path\": [\n      \"params\",\n      \"task\",\n      \"ttl\"\n    ],\n    \"message\": \"Invalid input: expected number, received string\"\n  }\n]"}}`))
	// Methods the 2025-era server has no handler for, in-band.
	for _, method := range []string{"server/discover", "prompts/list", "logging/setLevel", "subscriptions/listen"} {
		r = e.post(key, legacy(), `{"jsonrpc":"2.0","id":4,"method":"`+method+`"}`)
		expect(t, method, r, 200, sseHeaders, sse(`{"jsonrpc":"2.0","id":4,"error":{"code":-32601,"message":"Method not found"}}`))
	}

	// A batch: one frame per request, Method not found (answered while
	// dispatching) first, then the handlers' answers.
	r = e.post(key, legacy(), `[{"jsonrpc":"2.0","id":1,"method":"ping"},{"jsonrpc":"2.0","id":2,"method":"resources/list"},{"jsonrpc":"2.0","method":"notifications/initialized"},{"jsonrpc":"2.0","id":3,"method":"tools/call","params":{"name":"find_post"}}]`)
	expect(t, "batch", r, 200, sseHeaders, sse(
		`{"jsonrpc":"2.0","id":2,"error":{"code":-32601,"message":"Method not found"}}`,
		`{"result":{},"jsonrpc":"2.0","id":1}`,
		`{"result":{"content":[{"type":"text","text":"Post not found"}],"isError":true},"jsonrpc":"2.0","id":3}`))
	r = e.post(key, legacy(), `[{"jsonrpc":"2.0","id":0,"method":"initialize","params":{"protocolVersion":"2025-06-18","capabilities":{},"clientInfo":{"name":"t","version":"1"}}},{"jsonrpc":"2.0","id":1,"method":"ping"}]`)
	expect(t, "batch with initialize", r, 400, jsonHeaders, `{"jsonrpc":"2.0","error":{"code":-32600,"message":"Invalid Request: Only one initialization request is allowed"},"id":null}`)
	r = e.post(key, legacy(), `[`+strings.Repeat(`{"jsonrpc":"2.0","method":"notifications/initialized"},`, 100)+`{"jsonrpc":"2.0","method":"notifications/initialized"}]`)
	expect(t, "batch of 101", r, 400, jsonHeaders, `{"jsonrpc":"2.0","error":{"code":-32600,"message":"Invalid Request: Batch must not exceed 100 messages"},"id":null}`)

	// validateProtocolVersion: a 2025-era header must be a supported one.
	h = legacy()
	h["MCP-Protocol-Version"] = "2025-01-01"
	r = e.post(key, h, `{"jsonrpc":"2.0","id":2,"method":"tools/list"}`)
	expect(t, "bad version header", r, 400, jsonHeaders,
		`{"jsonrpc":"2.0","error":{"code":-32000,"message":"Bad Request: Unsupported protocol version: 2025-01-01 (supported versions: 2025-11-25, 2025-06-18, 2025-03-26, 2024-11-05, 2024-10-07)"},"id":null}`)
	// The Accept check comes first, for notifications too.
	r = e.post(key, map[string]string{"Content-Type": "application/json", "Accept": "*/*"}, `{"jsonrpc":"2.0","method":"notifications/initialized"}`)
	expect(t, "accept", r, 406, jsonHeaders, `{"jsonrpc":"2.0","error":{"code":-32000,"message":"Not Acceptable: Client must accept both application/json and text/event-stream"},"id":null}`)
}

func TestRejectLegacyClients(t *testing.T) {
	e := newEnv(t, setup{options: func(o *Options) { o.RejectLegacyClients = true }})
	key := e.svc.mustKey(t, e.adaID)

	// modernOnlyStrictRejection (inboundClassification.ts), answered by
	// createMcpHandler serveLegacyRoute with echoableRequestId.
	h := legacy()
	h["MCP-Protocol-Version"] = "2025-06-18"
	cases := []struct {
		name   string
		hdr    map[string]string
		body   string
		status int
		want   string
	}{
		{"initialize", legacy(), `{"jsonrpc":"2.0","id":0,"method":"initialize","params":{"protocolVersion":"2025-06-18","capabilities":{},"clientInfo":{"name":"t","version":"1"}}}`, 400,
			`{"jsonrpc":"2.0","error":{"code":-32022,"message":"Unsupported protocol version: 2025-06-18","data":{"supported":["2026-07-28"],"requested":"2025-06-18"}},"id":0}`},
		{"initialize without version", legacy(), `{"jsonrpc":"2.0","id":0,"method":"initialize"}`, 400,
			`{"jsonrpc":"2.0","error":{"code":-32022,"message":"Unsupported protocol version: the request did not name a protocol version","data":{"supported":["2026-07-28"]}},"id":0}`},
		{"versioned request", h, `{"jsonrpc":"2.0","id":2,"method":"tools/list"}`, 400,
			`{"jsonrpc":"2.0","error":{"code":-32022,"message":"Unsupported protocol version: 2025-06-18","data":{"supported":["2026-07-28"],"requested":"2025-06-18"}},"id":2}`},
		{"unversioned request", legacy(), `{"jsonrpc":"2.0","id":"p","method":"ping"}`, 400,
			`{"jsonrpc":"2.0","error":{"code":-32022,"message":"Unsupported protocol version: the request did not name a protocol version","data":{"supported":["2026-07-28"]}},"id":"p"}`},
		{"batch", legacy(), `[{"jsonrpc":"2.0","id":1,"method":"ping"}]`, 400,
			`{"jsonrpc":"2.0","error":{"code":-32600,"message":"Bad Request: JSON-RPC batches are not supported by this endpoint"},"id":null}`},
		{"response", legacy(), `{"jsonrpc":"2.0","id":1,"result":{}}`, 400,
			`{"jsonrpc":"2.0","error":{"code":-32600,"message":"Bad Request: JSON-RPC responses cannot be posted to this endpoint"},"id":null}`},
		{"notification", legacy(), `{"jsonrpc":"2.0","method":"notifications/initialized"}`, 202, ``},
		// handle(): no 2025 leg to hand an unparseable body to.
		{"bad json", legacy(), `{nope`, 400, `{"jsonrpc":"2.0","error":{"code":-32700,"message":"Parse error: the request body is not valid JSON"},"id":null}`},
		// The modern path is served as before.
		{"discover", modern("server/discover", ""), `{"jsonrpc":"2.0","id":1,"method":"server/discover","params":{` + envelope + `}}`, 200,
			`{"result":{"supportedVersions":["2026-07-28"],"capabilities":{"tools":{"listChanged":true}},"resultType":"complete","ttlMs":0,"cacheScope":"private",` + stampedMeta + `},"jsonrpc":"2.0","id":1}`},
	}
	for _, c := range cases {
		expect(t, c.name, e.post(key, c.hdr, c.body), c.status, nil, c.want)
	}
	r := e.do("GET", "/mcp", nil, map[string]string{"Authorization": "Bearer " + key})
	expect(t, "GET", r, 405, map[string]string{"Allow": "POST"}, `{"jsonrpc":"2.0","error":{"code":-32000,"message":"Method not allowed."},"id":null}`)
}

// TestToolArgumentMessages: what zod v4 (the version groot locks)
// reports for the zod schema each JSON Schema stands for, joined as
// validateStandardSchema joins them.
func TestToolArgumentMessages(t *testing.T) {
	cases := []struct{ schema, value, want string }{
		{`{"type":"string"}`, `5`, `Invalid input: expected string, received number`},
		{`{"type":"string"}`, `null`, `Invalid input: expected string, received null`},
		{`{"type":"boolean"}`, `1`, `Invalid input: expected boolean, received number`},
		{`{"type":"object"}`, `[]`, `Invalid input: expected object, received array`},
		{`{"type":"array","items":{"type":"string"}}`, `{}`, `Invalid input: expected array, received object`},
		{`{"type":"integer"}`, `1.5`, `Invalid input: expected int, received number`},
		{`{"type":"integer"}`, `"x"`, `Invalid input: expected number, received string`},
		{`{"type":"integer","exclusiveMinimum":0}`, `0`, `Too small: expected number to be >0`},
		{`{"type":"integer","exclusiveMinimum":0}`, `-1.5`, `Invalid input: expected int, received number`},
		{`{"type":"string","minLength":1}`, `""`, `Too small: expected string to have >=1 characters`},
		{`{"type":"string","maxLength":3}`, `"abcd"`, `Too big: expected string to have <=3 characters`},
		{`{"type":"string","minLength":5,"maxLength":1}`, `"abc"`, `Too small: expected string to have >=5 characters, Too big: expected string to have <=1 characters`},
		{`{"type":"number","minimum":1}`, `0`, `Too small: expected number to be >=1`},
		{`{"type":"number","maximum":3}`, `4`, `Too big: expected number to be <=3`},
		{`{"type":"number","exclusiveMaximum":3}`, `3`, `Too big: expected number to be <3`},
		{`{"type":"array","items":{"type":"number"},"minItems":1}`, `[]`, `Too small: expected array to have >=1 items`},
		{`{"type":"array","items":{"type":"number"},"maxItems":1}`, `[1,2]`, `Too big: expected array to have <=1 items`},
		{`{"type":"array","items":{"type":"string"},"minItems":3}`, `[1,"a"]`, `0: Invalid input: expected string, received number, Too small: expected array to have >=3 items`},
		{`{"type":"string","enum":["a","b"]}`, `"c"`, `Invalid option: expected one of "a"|"b"`},
		{`{"type":"string","enum":["a"]}`, `5`, `Invalid input: expected "a"`},
		{`{"const":3}`, `4`, `Invalid input: expected 3`},
		{`{"type":["string","null"]}`, `5`, `Invalid input: expected string, received number`},
		{`{"type":["string","null"]}`, `null`, ``},
		{`{"anyOf":[{"type":"string"},{"type":"number"}]}`, `true`, `Invalid input`},
		{`{"type":"object","properties":{"b":{"type":"string"},"a":{"type":"number"}},"required":["b","a"]}`, `{}`,
			`b: Invalid input: expected string, received undefined, a: Invalid input: expected number, received undefined`},
		{`{"type":"object","properties":{"v":{"type":"string","enum":["a","b"]}},"required":["v"]}`, `{}`, `v: Invalid option: expected one of "a"|"b"`},
		{`{"type":"object","properties":{"a":{"type":"string"}},"required":["a"],"additionalProperties":false}`, `{"a":"x","b":1}`, `Unrecognized key: "b"`},
		{`{"type":"object","properties":{"a":{"type":"string"},"c":{"type":"number"}},"required":["a","c"],"additionalProperties":false}`, `{"z":1,"a":5,"b":2}`,
			`a: Invalid input: expected string, received number, c: Invalid input: expected number, received undefined, Unrecognized keys: "z", "b"`},
		{`{"type":"object","properties":{"x":{"type":"array","items":{"type":"object","properties":{"y":{"type":"number"}},"required":["y"]}}},"required":["x"]}`, `{"x":[{"y":"s"}]}`,
			`x.0.y: Invalid input: expected number, received string`},
		{`{"type":"object","properties":{"a":{"type":"string"}}}`, `{}`, ``},
	}
	for _, c := range cases {
		schema, _ := decodeJSON([]byte(c.schema))
		value, _ := decodeJSON([]byte(c.value))
		if got := joinIssues(validateSchema(value, schema.(obj))); got != c.want {
			t.Errorf("%s ← %s = %q, want %q", c.schema, c.value, got, c.want)
		}
	}
}
