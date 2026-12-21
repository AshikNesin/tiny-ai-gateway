package mcp

import (
	"context"
	"io"
	"net/http"
	"regexp"
	"strings"
	"sync"
	"time"

	"github.com/ashiknesin/tiny-ai-gateway/groot/core/auth"
)

// The endpoint's HTTP side, ported from @modelcontextprotocol/server
// 2.4.0's createMcpHandler (src/server/createMcpHandler.ts) as groot
// configures it: legacy "stateless" (the WebStandardStreamableHTTPServerTransport
// of src/server/streamableHttp.ts, one per request) or "reject"
// (Options.RejectLegacyClients). Modern exchanges follow
// src/server/perRequestTransport.ts, subscriptions/listen
// src/server/listenRouter.ts.

const (
	// maxBodyBytes is DEFAULT_MAX_REQUEST_BODY_SIZE (src/server/requestBody.ts).
	maxBodyBytes = 4 << 20
	// maxBatch is MAX_BATCH_SIZE.
	maxBatch = 100
	// maxSubscriptions is DEFAULT_MAX_SUBSCRIPTIONS (listenRouter.ts).
	maxSubscriptions = 1024
)

// keepAliveInterval is DEFAULT_SSE_KEEP_ALIVE_MS (src/server/sseKeepAlive.ts):
// how often an open SSE stream gets a ": keepalive" comment frame.
var keepAliveInterval = 15 * time.Second

// headerValue is Headers#get: every value of the header joined with ", ",
// and whether it was sent at all.
func headerValue(h http.Header, name string) (string, bool) {
	vals, ok := h[http.CanonicalHeaderKey(name)]
	if !ok {
		return "", false
	}
	return strings.Join(vals, ", "), true
}

// writeJSONBody is Response.json: the body as is (no newline), Content-Type
// application/json.
func writeJSONBody(w http.ResponseWriter, status int, body obj) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_, _ = w.Write(encode(body))
}

// writeError is jsonRpcErrorResponse (and the transport's
// createJsonErrorResponse, which differs only in never echoing an id):
// {jsonrpc, error, id}, and Allow: POST on a 405.
func writeError(w http.ResponseWriter, status int, e *rpcError, id any) {
	if status == http.StatusMethodNotAllowed {
		w.Header().Set("Allow", "POST")
	}
	writeJSONBody(w, status, obj{{"jsonrpc", "2.0"}, {"error", e.wire()}, {"id", id}})
}

func fail(w http.ResponseWriter, status, code int, msg string) {
	writeError(w, status, &rpcError{Code: code, Message: msg}, nil)
}

// serveMCP is createMcpHandler's handle(): one authenticated request.
func (s *Service) serveMCP(w http.ResponseWriter, r *http.Request, caller Caller) {
	method := strings.ToUpper(r.Method)
	if method == http.MethodPost {
		if ct, _ := headerValue(r.Header, "Content-Type"); !isJSONContentType(ct) {
			fail(w, http.StatusUnsupportedMediaType, -32000, "Unsupported Media Type: Content-Type must be application/json")
			return
		}
	}

	// classifyEntryRequest: read and parse a POST body.
	var body any
	if method == http.MethodPost {
		if r.ContentLength > maxBodyBytes {
			fail(w, http.StatusRequestEntityTooLarge, -32000, "Payload Too Large: Request body must not exceed 4194304 bytes")
			return
		}
		raw, err := io.ReadAll(io.LimitReader(r.Body, maxBodyBytes+1))
		if err != nil {
			fail(w, http.StatusBadRequest, CodeParseError, "Parse error: the request body could not be read")
			return
		}
		if len(raw) > maxBodyBytes {
			fail(w, http.StatusRequestEntityTooLarge, -32000, "Payload Too Large: Request body must not exceed 4194304 bytes")
			return
		}
		raw = trimBOM(raw) // TextDecoder drops a leading byte order mark
		if len(raw) > 0 {
			body, err = decodeJSON(raw)
		}
		if len(raw) == 0 || err != nil {
			if s.opt.RejectLegacyClients {
				fail(w, http.StatusBadRequest, CodeParseError, "Parse error: the request body is not valid JSON")
				return
			}
			// The stateless leg's own checks: Accept, then the parse.
			if !acceptsBoth(r) {
				notAcceptable(w)
				return
			}
			fail(w, http.StatusBadRequest, CodeParseError, "Parse error: Invalid JSON")
			return
		}
	}

	in := inbound{httpMethod: method, body: body}
	in.version, in.hasVersion = headerValue(r.Header, "MCP-Protocol-Version")
	in.method, in.hasMethod = headerValue(r.Header, "Mcp-Method")
	in.name, in.hasName = headerValue(r.Header, "Mcp-Name")

	rt := classify(in)
	switch {
	case rt.reject != nil:
		writeError(w, rt.reject.status, rt.reject.err, echoID(body))
	case rt.modern:
		s.serveModern(w, r, caller, in, rt)
	case s.opt.RejectLegacyClients:
		strict := strictRejection(rt)
		if strict == nil {
			w.WriteHeader(http.StatusAccepted)
			return
		}
		writeError(w, strict.status, strict.err, echoID(body))
	case rt.reason == "http-method":
		fail(w, http.StatusMethodNotAllowed, -32000, "Method not allowed.")
	default:
		s.serveLegacy(w, r, caller, body)
	}
}

func trimBOM(b []byte) []byte {
	if len(b) >= 3 && b[0] == 0xEF && b[1] == 0xBB && b[2] == 0xBF {
		return b[3:]
	}
	return b
}

// ── Content-Type (core-internal/src/shared/mediaType.ts) ─────────────

const token = "[!#$%&'*+.^_`|~0-9A-Za-z-]+"

var (
	mediaTypeRe = regexp.MustCompile(`^` + token + `/` + token + `$`)
	paramRe     = regexp.MustCompile(`^; *(` + token + `) *= *("(?:[\x{0b}\x{20}\x{21}\x{23}-\x{5b}\x{5d}-\x{7e}\x{80}-\x{ff}]|\\[\x{0b}\x{20}-\x{ff}])*"|` + token + `) *`)
)

// mediaTypeEssence is the SDK's: the content-type package's parse, else
// the lowercased text before the first ";" when no "," follows it.
func mediaTypeEssence(header string) string {
	if header == "" {
		return ""
	}
	if t, ok := parseContentType(header); ok {
		return t
	}
	essence, _, _ := strings.Cut(header, ";")
	essence = strings.ToLower(strings.TrimSpace(essence))
	if essence == "" || strings.Contains(header[min(len(essence), len(header)):], ",") {
		return ""
	}
	return essence
}

// parseContentType is content-type's parse(), for its type.
func parseContentType(header string) (string, bool) {
	typ, rest, hasParams := strings.Cut(header, ";")
	typ = strings.TrimSpace(typ)
	if !mediaTypeRe.MatchString(typ) {
		return "", false
	}
	if hasParams {
		rest = ";" + rest
		for rest != "" {
			m := paramRe.FindString(rest)
			if m == "" {
				return "", false
			}
			rest = rest[len(m):]
		}
	}
	return strings.ToLower(typ), true
}

// isJSONContentType is the SDK's.
func isJSONContentType(header string) bool {
	return header == "application/json" || mediaTypeEssence(header) == "application/json"
}

// acceptsBoth is the legacy transport's Accept check (substrings).
func acceptsBoth(r *http.Request) bool {
	a, _ := headerValue(r.Header, "Accept")
	return strings.Contains(a, "application/json") && strings.Contains(a, "text/event-stream")
}

func notAcceptable(w http.ResponseWriter) {
	fail(w, http.StatusNotAcceptable, -32000, "Not Acceptable: Client must accept both application/json and text/event-stream")
}

// ── SSE ──────────────────────────────────────────────────────────────

// sseStream is an open text/event-stream answer.
type sseStream struct {
	mu     sync.Mutex
	w      http.ResponseWriter
	rc     *http.ResponseController
	closed bool
	stop   chan struct{}
}

// openSSE sends the headers every SSE answer of the SDK carries.
func openSSE(w http.ResponseWriter) *sseStream {
	h := w.Header()
	h.Set("Content-Type", "text/event-stream")
	h.Set("Cache-Control", "no-cache, no-transform")
	h.Set("Connection", "keep-alive")
	h.Set("X-Accel-Buffering", "no")
	w.WriteHeader(http.StatusOK)
	st := &sseStream{w: w, rc: http.NewResponseController(w), stop: make(chan struct{})}
	_ = st.rc.Flush()
	return st
}

func (st *sseStream) write(frame string) {
	st.mu.Lock()
	defer st.mu.Unlock()
	if st.closed {
		return
	}
	_, _ = io.WriteString(st.w, frame)
	_ = st.rc.Flush()
}

// message writes one "event: message" frame.
func (st *sseStream) message(msg obj) {
	st.write("event: message\ndata: " + string(encode(msg)) + "\n\n")
}

// keepAlive is armSseKeepAlive: a comment frame every keepAliveInterval
// until the stream closes.
func (st *sseStream) keepAlive() {
	if keepAliveInterval <= 0 {
		return
	}
	go func() {
		t := time.NewTicker(keepAliveInterval)
		defer t.Stop()
		for {
			select {
			case <-st.stop:
				return
			case <-t.C:
				st.write(": keepalive\n\n")
			}
		}
	}()
}

func (st *sseStream) close() {
	st.mu.Lock()
	defer st.mu.Unlock()
	if !st.closed {
		st.closed = true
		close(st.stop)
	}
}

// ── 2026-07-28 ───────────────────────────────────────────────────────

// serveModern is createMcpHandler's serveModern.
func (s *Service) serveModern(w http.ResponseWriter, r *http.Request, caller Caller, in inbound, rt route) {
	id := echoID(rt.msg.raw)
	if !rt.hasRev || rt.revision != ProtocolVersion {
		requested := rt.revision
		if !rt.hasRev {
			requested = "unknown"
		}
		writeError(w, http.StatusBadRequest, &rpcError{Code: CodeUnsupportedProtocolVersion, Message: "Unsupported protocol version: " + requested,
			Data: obj{{"supported", []any{ProtocolVersion}}, {"requested", requested}}}, id)
		return
	}
	if rej := validateStandardHeaders(in, rt); rej != nil {
		writeError(w, rej.status, rej.err, id)
		return
	}
	if rt.isNotif {
		// PerRequestHTTPServerTransport.handleMessage: a notification is
		// handed to the server and acknowledged.
		w.WriteHeader(http.StatusAccepted)
		return
	}
	if rt.msg.method == "subscriptions/listen" {
		s.serveListen(w, r, caller, rt.msg)
		return
	}

	// One exchange (perRequestTransport.ts, responseMode "auto"): a JSON
	// body, unless a notification goes out before the result, which turns
	// the answer into an SSE stream.
	var st *sseStream
	ex := &exchange{}
	ex.send = func(msg obj) {
		if st == nil {
			st = openSSE(w)
			st.keepAlive()
		}
		st.message(msg)
	}
	ctx := context.WithValue(auth.WithUser(r.Context(), caller.User), exchangeKey{}, ex)
	rep := s.answer(ctx, caller, rt.msg, true)

	ex.mu.Lock()
	defer ex.mu.Unlock()
	ex.send = nil
	if st != nil {
		st.message(rep.wire(rt.msg.id))
		st.close()
		return
	}
	status := http.StatusOK
	if rep.early {
		status = http.StatusNotFound // LADDER_ERROR_HTTP_STATUS[-32601], in the dispatch window
	}
	writeJSONBody(w, status, rep.wire(rt.msg.id))
}

// ── subscriptions/listen (src/server/listenRouter.ts) ────────────────

// listenBus is the handler's InMemoryServerEventBus: the open
// subscription streams that honored a change notification.
type listenBus struct {
	mu   sync.Mutex
	subs map[*subscription]struct{}
}

type subscription struct {
	events chan obj      // notifications to send
	done   chan struct{} // closed by Close: end gracefully
}

func (b *listenBus) add() (*subscription, bool) {
	b.mu.Lock()
	defer b.mu.Unlock()
	if len(b.subs) >= maxSubscriptions {
		return nil, false
	}
	if b.subs == nil {
		b.subs = map[*subscription]struct{}{}
	}
	sub := &subscription{events: make(chan obj, 64), done: make(chan struct{})}
	b.subs[sub] = struct{}{}
	return sub, true
}

func (b *listenBus) full() bool {
	b.mu.Lock()
	defer b.mu.Unlock()
	return len(b.subs) >= maxSubscriptions
}

func (b *listenBus) remove(sub *subscription) {
	b.mu.Lock()
	defer b.mu.Unlock()
	delete(b.subs, sub)
}

// NotifyToolsChanged tells every open subscriptions/listen stream that
// opted in to toolsListChanged that the tool list changed (the handler's
// notify.toolsListChanged()). It is a no-op with none open.
func (s *Service) NotifyToolsChanged() {
	s.bus.mu.Lock()
	defer s.bus.mu.Unlock()
	for sub := range s.bus.subs {
		select {
		case sub.events <- obj{{"method", "notifications/tools/list_changed"}}:
		default: // a stream too slow to take it misses this one
		}
	}
}

// Close ends every open subscriptions/listen stream gracefully, with its
// final result, as the SDK handler's close() does. Call it on shutdown.
func (s *Service) Close() {
	s.bus.mu.Lock()
	defer s.bus.mu.Unlock()
	for sub := range s.bus.subs {
		close(sub.done)
		delete(s.bus.subs, sub)
	}
}

// listenFilter is parseListenFilter: params.notifications as a
// SubscriptionFilter, or false.
func listenFilter(params any) (obj, bool) {
	p, _ := params.(obj)
	n, _ := p.get("notifications")
	f, ok := n.(obj)
	if !ok {
		return nil, false
	}
	for _, k := range []string{"toolsListChanged", "promptsListChanged", "resourcesListChanged"} {
		if v, ok := f.get(k); ok {
			if _, isBool := v.(bool); !isBool {
				return nil, false
			}
		}
	}
	if v, ok := f.get("resourceSubscriptions"); ok {
		list, isArr := v.([]any)
		if !isArr {
			return nil, false
		}
		for _, u := range list {
			if !isString(u) {
				return nil, false
			}
		}
	}
	return f, true
}

func (s *Service) serveListen(w http.ResponseWriter, r *http.Request, caller Caller, m message) {
	if s.bus.full() {
		writeJSONBody(w, http.StatusOK, obj{{"jsonrpc", "2.0"}, {"error", obj{{"code", CodeInternalError}, {"message", "Subscription limit reached"}}}, {"id", m.id}})
		return
	}
	filter, ok := listenFilter(m.params)
	if !ok {
		writeJSONBody(w, http.StatusOK, obj{{"jsonrpc", "2.0"}, {"error", obj{{"code", CodeInvalidParams},
			{"message", "Invalid params: 'notifications' is required and must be a valid SubscriptionFilter"}}}, {"id", m.id}})
		return
	}
	// honoredSubset: only what the server's capabilities advertise. This
	// server advertises tools.listChanged (when the caller has tools) and
	// no prompts or resources.
	honored := obj{}
	if v, _ := filter.get("toolsListChanged"); v == true && len(s.visibleTools(caller)) > 0 {
		honored = append(honored, member{"toolsListChanged", true})
	}
	stamp := func(method string, params obj) obj {
		meta, _ := params.get("_meta")
		mo, _ := meta.(obj)
		params = params.set("_meta", append(append(obj{}, mo...), member{metaSubscriptionID, m.id}))
		return obj{{"jsonrpc", "2.0"}, {"method", method}, {"params", params}}
	}
	closing := obj{{"jsonrpc", "2.0"}, {"id", m.id}, {"result", obj{{"resultType", "complete"},
		{"_meta", obj{{metaSubscriptionID, m.id}, {metaServerInfo, s.serverInfo()}}}}}}

	var sub *subscription
	if len(honored) > 0 {
		if sub, ok = s.bus.add(); !ok {
			writeJSONBody(w, http.StatusOK, obj{{"jsonrpc", "2.0"}, {"error", obj{{"code", CodeInternalError}, {"message", "Subscription limit reached"}}}, {"id", m.id}})
			return
		}
		defer s.bus.remove(sub)
	}
	st := openSSE(w)
	defer st.close()
	st.message(stamp("notifications/subscriptions/acknowledged", obj{{"notifications", honored}}))
	if sub == nil {
		st.message(closing) // nothing to deliver: end at once, gracefully
		return
	}
	st.keepAlive()
	for {
		select {
		case <-r.Context().Done():
			return
		case <-sub.done:
			st.message(closing)
			return
		case ev := <-sub.events:
			method, _ := ev.get("method")
			params, _ := ev.get("params")
			po, _ := params.(obj)
			st.message(stamp(method.(string), po))
		}
	}
}

// ── 2025 era, stateless (src/server/streamableHttp.ts) ───────────────

// serveLegacy is WebStandardStreamableHTTPServerTransport.handlePostRequest
// with no session: every request-bearing POST is answered over SSE.
func (s *Service) serveLegacy(w http.ResponseWriter, r *http.Request, caller Caller, body any) {
	if !acceptsBoth(r) {
		notAcceptable(w)
		return
	}
	msgs, isBatch := body.([]any)
	if !isBatch {
		msgs = []any{body}
	}
	if len(msgs) > maxBatch {
		fail(w, http.StatusBadRequest, CodeInvalidRequest, "Invalid Request: Batch must not exceed 100 messages")
		return
	}
	initialize := false
	for _, el := range msgs {
		// isInitializeRequest: InitializeRequestSchema.safeParse.
		if o, ok := el.(obj); ok {
			if meth, _ := o.get("method"); meth == "initialize" {
				params, _ := o.get("params")
				initialize = initialize || len(initializeIssues(params)) == 0
			}
		}
	}
	if initialize && len(msgs) > 1 {
		fail(w, http.StatusBadRequest, CodeInvalidRequest, "Invalid Request: Only one initialization request is allowed")
		return
	}
	if !initialize {
		if v, ok := headerValue(r.Header, "MCP-Protocol-Version"); ok && !isLegacyVersion(v) {
			fail(w, http.StatusBadRequest, -32000, "Bad Request: Unsupported protocol version: "+v+
				" (supported versions: "+strings.Join(LegacyProtocolVersions, ", ")+")")
			return
		}
	}
	var requests []message
	for _, el := range msgs {
		if isJSONRPCRequest(el) {
			requests = append(requests, asMessage(el))
		}
	}
	if len(requests) == 0 {
		w.WriteHeader(http.StatusAccepted) // notifications and responses only
		return
	}

	st := openSSE(w)
	defer st.close()
	ctx := auth.WithUser(r.Context(), caller.User)
	// Protocol answers a method it has no handler for at once, while the
	// transport is still dispatching; handlers answer after. Run those in
	// order.
	var handled []message
	for _, m := range requests {
		if !s.hasHandler(caller, m.method) {
			st.message(methodNotFound.wire(m.id))
			continue
		}
		handled = append(handled, m)
	}
	st.keepAlive()
	for _, m := range handled {
		ex := &exchange{send: st.message}
		rep := s.answer(context.WithValue(ctx, exchangeKey{}, ex), caller, m, false)
		ex.mu.Lock()
		ex.send = nil
		ex.mu.Unlock()
		st.message(rep.wire(m.id))
	}
}

// hasHandler reports whether the 2025-era server handles method.
func (s *Service) hasHandler(caller Caller, method string) bool {
	switch method {
	case "initialize", "ping":
		return true
	case "tools/list", "tools/call":
		return len(s.visibleTools(caller)) > 0
	}
	return false
}

func isLegacyVersion(v string) bool {
	for _, l := range LegacyProtocolVersions {
		if l == v {
			return true
		}
	}
	return false
}
