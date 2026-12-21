package mcp

import (
	"encoding/base64"
	"encoding/json"
	"fmt"
	"regexp"
	"strings"
	"unicode/utf8"
)

// The entry's era classification and validation ladder, ported from the
// SDK's core-internal/src/shared/inboundClassification.ts
// (classifyInboundRequest, validateStandardRequestHeaders,
// modernOnlyStrictRejection) and its JSON-RPC guards
// (core-internal/src/types/guards.ts over src/schemas.ts).

// Reserved _meta keys (src/constants.ts).
const (
	metaProtocolVersion    = "io.modelcontextprotocol/protocolVersion"
	metaClientInfo         = "io.modelcontextprotocol/clientInfo"
	metaClientCapabilities = "io.modelcontextprotocol/clientCapabilities"
	metaLogLevel           = "io.modelcontextprotocol/logLevel"
	metaServerInfo         = "io.modelcontextprotocol/serverInfo"
	metaSubscriptionID     = "io.modelcontextprotocol/subscriptionId"
	metaRelatedTask        = "io.modelcontextprotocol/related-task"
)

// codeHeaderMismatch is SEP-2243's HeaderMismatch (HEADER_MISMATCH_ERROR_CODE).
const codeHeaderMismatch = -32020

// message is one parsed JSON-RPC message.
type message struct {
	id     any // string or json.Number; nil for a notification
	method string
	params any // obj, or nil when absent
	raw    obj
}

func isPlainObject(v any) bool { _, ok := v.(obj); return ok }

// onlyKeys is zod's .strict(): no member outside keys.
func onlyKeys(o obj, keys ...string) bool {
	for _, m := range o {
		ok := false
		for _, k := range keys {
			if m.k == k {
				ok = true
			}
		}
		if !ok {
			return false
		}
	}
	return true
}

// isRequestID is RequestIdSchema: a string or an integer.
func isRequestID(v any) bool {
	if _, ok := v.(string); ok {
		return true
	}
	return isInteger(v)
}

// validParams is RequestSchema's / NotificationSchema's params: absent,
// or an object whose _meta (RequestMetaSchema) is an object with a
// string-or-integer progressToken and a {taskId} related-task, if any.
func validParams(o obj) bool {
	p, ok := o.get("params")
	if !ok {
		return true
	}
	po, ok := p.(obj)
	if !ok {
		return false
	}
	m, ok := po.get("_meta")
	if !ok {
		return true
	}
	mo, ok := m.(obj)
	if !ok {
		return false
	}
	if t, ok := mo.get("progressToken"); ok && !isRequestID(t) {
		return false
	}
	if rt, ok := mo.get(metaRelatedTask); ok {
		rto, ok := rt.(obj)
		if !ok {
			return false
		}
		if id, ok := rto.get("taskId"); !ok || !isString(id) {
			return false
		}
	}
	return true
}

func isString(v any) bool { _, ok := v.(string); return ok }

// isJSONRPCRequest is JSONRPCRequestSchema (strict).
func isJSONRPCRequest(v any) bool {
	o, ok := v.(obj)
	if !ok || !onlyKeys(o, "jsonrpc", "id", "method", "params") {
		return false
	}
	j, _ := o.get("jsonrpc")
	id, hasID := o.get("id")
	m, _ := o.get("method")
	return j == "2.0" && hasID && isRequestID(id) && isString(m) && validParams(o)
}

// isJSONRPCNotification is JSONRPCNotificationSchema (strict).
func isJSONRPCNotification(v any) bool {
	o, ok := v.(obj)
	if !ok || !onlyKeys(o, "jsonrpc", "method", "params") {
		return false
	}
	j, _ := o.get("jsonrpc")
	m, _ := o.get("method")
	return j == "2.0" && isString(m) && validParams(o)
}

// isJSONRPCResultResponse is JSONRPCResultResponseSchema (strict).
func isJSONRPCResultResponse(v any) bool {
	o, ok := v.(obj)
	if !ok || !onlyKeys(o, "jsonrpc", "id", "result") {
		return false
	}
	j, _ := o.get("jsonrpc")
	id, hasID := o.get("id")
	r, _ := o.get("result")
	ro, ok := r.(obj)
	if !ok || j != "2.0" || !hasID || !isRequestID(id) {
		return false
	}
	if m, ok := ro.get("_meta"); ok && !isPlainObject(m) {
		return false
	}
	return true
}

// isJSONRPCErrorResponse is JSONRPCErrorResponseSchema (strict).
func isJSONRPCErrorResponse(v any) bool {
	o, ok := v.(obj)
	if !ok || !onlyKeys(o, "jsonrpc", "id", "error") {
		return false
	}
	j, _ := o.get("jsonrpc")
	if j != "2.0" {
		return false
	}
	if id, ok := o.get("id"); ok && !isRequestID(id) {
		return false
	}
	e, _ := o.get("error")
	eo, ok := e.(obj)
	if !ok {
		return false
	}
	code, _ := eo.get("code")
	msg, _ := eo.get("message")
	return isInteger(code) && isString(msg)
}

func asMessage(v any) message {
	o := v.(obj)
	m := message{raw: o}
	m.id, _ = o.get("id")
	meth, _ := o.get("method")
	m.method, _ = meth.(string)
	m.params, _ = o.get("params")
	return m
}

// metaOf is requestMetaOf: params._meta when both are objects.
func metaOf(params any) obj {
	p, ok := params.(obj)
	if !ok {
		return nil
	}
	m, _ := p.get("_meta")
	mo, _ := m.(obj)
	return mo
}

// hasEnvelopeClaim: the reserved protocol-version key is in params._meta.
func hasEnvelopeClaim(params any) bool {
	m := metaOf(params)
	return m != nil && m.has(metaProtocolVersion)
}

// claimVersion is envelopeClaimVersion: the claim's value when a string.
func claimVersion(params any) (string, bool) {
	v, _ := metaOf(params).get(metaProtocolVersion)
	s, ok := v.(string)
	return s, ok
}

// isModernVersion is isModernProtocolVersion (protocolEras.ts).
func isModernVersion(v string) bool { return v >= ProtocolVersion }

// envelopeIssue is one problem with a _meta envelope (EnvelopeIssue).
type envelopeIssue struct{ key, problem string }

var logLevels = []string{"debug", "info", "notice", "warning", "error", "critical", "alert", "emergency"}

// validateEnvelope is the 2026 codec's validateEnvelopeMeta
// (wire/rev2026-07-28/codec.ts): missing required keys first, then
// RequestMetaEnvelopeSchema's issues in shape order.
func validateEnvelope(meta obj) []envelopeIssue {
	var out []envelopeIssue
	for _, k := range []string{metaProtocolVersion, metaClientCapabilities} {
		if !meta.has(k) {
			out = append(out, envelopeIssue{k, "missing"})
		}
	}
	str := func(key string, v any, present bool) {
		if present && !isString(v) {
			out = append(out, envelopeIssue{key, invalidType("string", v, true).message})
		}
	}
	if v, ok := meta.get(metaProtocolVersion); ok {
		str(metaProtocolVersion, v, true)
	}
	if v, ok := meta.get(metaClientInfo); ok {
		if o, isObj := v.(obj); !isObj {
			out = append(out, envelopeIssue{metaClientInfo, invalidType("object", v, true).message})
		} else {
			// ImplementationSchema: name, title?, icons?, version, websiteUrl?, description?
			for _, f := range []struct {
				name     string
				required bool
			}{{"name", true}, {"title", false}, {"icons", false}, {"version", true}, {"websiteUrl", false}, {"description", false}} {
				fv, present := o.get(f.name)
				key := metaClientInfo + "." + f.name
				switch {
				case f.name == "icons":
					if present {
						if _, ok := fv.([]any); !ok {
							out = append(out, envelopeIssue{key, invalidType("array", fv, true).message})
						}
					}
				case !present && f.required:
					out = append(out, envelopeIssue{key, invalidType("string", nil, false).message})
				default:
					str(key, fv, present)
				}
			}
		}
	}
	if v, ok := meta.get(metaClientCapabilities); ok {
		if o, isObj := v.(obj); !isObj {
			out = append(out, envelopeIssue{metaClientCapabilities, invalidType("object", v, true).message})
		} else {
			for _, k := range []string{"experimental", "sampling", "elicitation", "roots", "extensions"} {
				if cv, ok := o.get(k); ok && !isPlainObject(cv) {
					out = append(out, envelopeIssue{metaClientCapabilities + "." + k, invalidType("object", cv, true).message})
				}
			}
		}
	}
	if v, ok := meta.get(metaLogLevel); ok {
		s, _ := v.(string)
		valid := false
		for _, l := range logLevels {
			if s == l && isString(v) {
				valid = true
			}
		}
		if !valid {
			out = append(out, envelopeIssue{metaLogLevel, enumMessage(logLevels)})
		}
	}
	return out
}

// enumMessage is zod's message for a value outside z.enum(values).
func enumMessage(values []string) string {
	if len(values) == 1 {
		return "Invalid input: expected " + string(encode(values[0]))
	}
	quoted := make([]string, len(values))
	for i, v := range values {
		quoted[i] = string(encode(v))
	}
	return "Invalid option: expected one of " + strings.Join(quoted, "|")
}

// carriesValidModernClaim is carriesValidModernEnvelopeClaim.
func carriesValidModernClaim(params any) bool {
	if !hasEnvelopeClaim(params) {
		return false
	}
	v, ok := claimVersion(params)
	if !ok || !isModernVersion(v) {
		return false
	}
	return len(validateEnvelope(metaOf(params))) == 0
}

// inbound is what the classifier reads off an HTTP request.
type inbound struct {
	httpMethod            string
	version, method, name string
	hasVersion, hasMethod bool
	hasName               bool
	body                  any
}

// rejection is an InboundLadderRejection: the JSON-RPC error to answer
// and the HTTP status to answer it with.
type rejection struct {
	status int
	err    *rpcError
}

func reject(status, code int, msg string, data any) *rejection {
	return &rejection{status: status, err: &rpcError{Code: code, Message: msg, Data: data}}
}

// route is a classification outcome: legacy, modern, or a rejection.
type route struct {
	legacy   bool
	reason   string // legacy: http-method, initialize, no-claim, notification, batch, response
	reqVer   string // legacy: the version the request named
	hasReqV  bool
	modern   bool
	msg      message
	isNotif  bool
	revision string // modern: the claimed (or header-named) revision
	hasRev   bool
	reject   *rejection
}

func crossCheckMismatch(header, body string) *rejection {
	return reject(400, codeHeaderMismatch, "Bad Request: the request headers and body disagree: "+body,
		obj{{"mismatch", obj{{"header", header}, {"body", body}}}})
}

// classify is classifyInboundRequest.
func classify(in inbound) route {
	if in.httpMethod != "POST" {
		return route{legacy: true, reason: "http-method"}
	}
	switch {
	case isArray(in.body):
		return classifyBatch(in.body.([]any))
	case isJSONRPCResultResponse(in.body) || isJSONRPCErrorResponse(in.body):
		return route{legacy: true, reason: "response"}
	case isJSONRPCRequest(in.body):
		return classifyRequest(in, asMessage(in.body))
	case isJSONRPCNotification(in.body):
		return classifyNotification(in, asMessage(in.body))
	}
	return route{reject: reject(400, CodeInvalidRequest, "Bad Request: the request body is not a valid JSON-RPC message", nil)}
}

func isArray(v any) bool { _, ok := v.([]any); return ok }

func classifyBatch(body []any) route {
	if len(body) == 0 {
		return route{reject: reject(400, CodeInvalidRequest, "Bad Request: empty JSON-RPC batch", nil)}
	}
	for _, el := range body {
		var params any
		if o, ok := el.(obj); ok {
			params, _ = o.get("params")
		}
		if hasEnvelopeClaim(params) {
			return route{reject: reject(400, CodeInvalidRequest,
				"Bad Request: JSON-RPC batches may not contain requests for protocol revision 2026-07-28 or later", nil)}
		}
		if !isJSONRPCRequest(el) && !isJSONRPCNotification(el) && !isJSONRPCResultResponse(el) && !isJSONRPCErrorResponse(el) {
			return route{reject: reject(400, CodeInvalidRequest, "Bad Request: JSON-RPC batch contains an invalid message", nil)}
		}
	}
	return route{legacy: true, reason: "batch"}
}

func classifyRequest(in inbound, m message) route {
	headerModern := in.hasVersion && isModernVersion(in.version)
	if m.method == "initialize" && !carriesValidModernClaim(m.params) {
		if headerModern {
			return route{reject: crossCheckMismatch(in.version,
				"an initialize request (legacy handshake) was sent with a modern MCP-Protocol-Version header")}
		}
		r := route{legacy: true, reason: "initialize"}
		if p, ok := m.params.(obj); ok {
			if v, ok := p.get("protocolVersion"); ok {
				r.reqVer, r.hasReqV = v.(string)
			}
		}
		return r
	}
	if hasEnvelopeClaim(m.params) {
		if issues := validateEnvelope(metaOf(m.params)); len(issues) > 0 {
			first := issues[0]
			return route{reject: reject(400, CodeInvalidParams,
				"Invalid _meta envelope for protocol revision 2026-07-28: "+first.key+": "+first.problem,
				obj{{"envelope", obj{{"key", first.key}, {"problem", first.problem}}}})}
		}
		claimed, _ := claimVersion(m.params)
		if in.hasVersion && in.version != claimed {
			return route{reject: crossCheckMismatch(in.version, fmt.Sprintf(
				"the body envelope names protocol version %s but the MCP-Protocol-Version header names %s", claimed, in.version))}
		}
		if in.hasMethod && in.method != m.method {
			return route{reject: crossCheckMismatch(in.method, fmt.Sprintf(
				"the body names method %s but the Mcp-Method header names %s", m.method, in.method))}
		}
		return route{modern: true, msg: m, revision: claimed, hasRev: true}
	}
	if headerModern {
		meta := metaOf(m.params)
		var missing []string
		if meta == nil {
			missing = []string{"_meta"}
		} else {
			for _, is := range validateEnvelope(meta) {
				if is.problem == "missing" {
					missing = append(missing, is.key)
				}
			}
			if len(missing) == 0 {
				missing = []string{metaProtocolVersion}
			}
		}
		list := make([]any, len(missing))
		for i, k := range missing {
			list[i] = k
		}
		return route{reject: reject(400, CodeInvalidParams, fmt.Sprintf(
			"Invalid params: the MCP-Protocol-Version header names protocol revision %s, but the request is missing the required per-request envelope key(s): %s",
			in.version, strings.Join(missing, ", ")), obj{{"envelope", obj{{"missing", list}}}})}
	}
	return route{legacy: true, reason: "no-claim", reqVer: in.version, hasReqV: in.hasVersion}
}

func classifyNotification(in inbound, m message) route {
	headerModern := in.hasVersion && isModernVersion(in.version)
	if hasEnvelopeClaim(m.params) {
		claimed, ok := claimVersion(m.params)
		if !ok {
			problem := "expected a protocol version string"
			for _, is := range validateEnvelope(metaOf(m.params)) {
				if is.key == metaProtocolVersion {
					problem = is.problem
					break
				}
			}
			return route{reject: reject(400, CodeInvalidParams,
				"Invalid _meta envelope for protocol revision 2026-07-28: "+metaProtocolVersion+": "+problem,
				obj{{"envelope", obj{{"key", metaProtocolVersion}, {"problem", problem}}}})}
		}
		if in.hasVersion && in.version != claimed {
			return route{reject: crossCheckMismatch(in.version, fmt.Sprintf(
				"the notification envelope names protocol version %s but the MCP-Protocol-Version header names %s", claimed, in.version))}
		}
		if isModernVersion(claimed) && in.hasMethod && in.method != m.method {
			return route{reject: crossCheckMismatch(in.method, fmt.Sprintf(
				"the notification body names method %s but the Mcp-Method header names %s", m.method, in.method))}
		}
		return route{modern: true, isNotif: true, msg: m, revision: claimed, hasRev: true}
	}
	if headerModern {
		if in.hasMethod && in.method != m.method {
			return route{reject: crossCheckMismatch(in.method, fmt.Sprintf(
				"the notification body names method %s but the Mcp-Method header names %s", m.method, in.method))}
		}
		return route{modern: true, isNotif: true, msg: m, revision: in.version, hasRev: true}
	}
	return route{legacy: true, reason: "notification", reqVer: in.version, hasReqV: in.hasVersion}
}

// mcpNameSource is MCP_NAME_HEADER_SOURCE: the body field Mcp-Name mirrors.
var mcpNameSource = map[string]string{
	"tools/call": "name", "prompts/get": "name", "resources/read": "uri",
	"tasks/get": "taskId", "tasks/update": "taskId", "tasks/cancel": "taskId",
}

var base64Canonical = regexp.MustCompile(`^(?:[A-Za-z0-9+/]{4})*(?:[A-Za-z0-9+/]{2}==|[A-Za-z0-9+/]{3}=)?$`)

// decodeParamValue is decodeMcpParamValue (shared/mcpParamHeaders.ts).
func decodeParamValue(v string) (string, bool) {
	const prefix, suffix = "=?base64?", "?="
	if !strings.HasPrefix(v, prefix) || !strings.HasSuffix(v, suffix) || len(v) < len(prefix)+len(suffix) {
		return v, true
	}
	b64 := v[len(prefix) : len(v)-len(suffix)]
	if !base64Canonical.MatchString(b64) {
		return "", false
	}
	b, err := base64.StdEncoding.DecodeString(b64)
	if err != nil || !utf8.Valid(b) {
		return "", false
	}
	return string(b), true
}

// validateStandardHeaders is validateStandardRequestHeaders.
func validateStandardHeaders(in inbound, r route) *rejection {
	if r.isNotif {
		return nil
	}
	if !in.hasVersion {
		return crossCheckMismatch("(missing)", "the body envelope names protocol version "+r.revision+
			" but the required MCP-Protocol-Version header is absent")
	}
	if !in.hasMethod {
		return crossCheckMismatch("(missing)", "the body names method "+r.msg.method+" but the required Mcp-Method header is absent")
	}
	field, ok := mcpNameSource[r.msg.method]
	if !ok {
		return nil
	}
	var bodyValue string
	hasBody := false
	if p, ok := r.msg.params.(obj); ok {
		v, _ := p.get(field)
		bodyValue, hasBody = v.(string)
	}
	if !in.hasName {
		if !hasBody {
			return nil
		}
		return crossCheckMismatch("(missing)", fmt.Sprintf("the body carries params.%s=\"%s\" but the required Mcp-Name header is absent", field, bodyValue))
	}
	decoded, ok := decodeParamValue(in.name)
	if !ok {
		return crossCheckMismatch(in.name, "the Mcp-Name header carries an invalid Base64 sentinel value")
	}
	if hasBody && decoded != bodyValue {
		return crossCheckMismatch(in.name, fmt.Sprintf("the body carries params.%s=\"%s\" but the Mcp-Name header names \"%s\"", field, bodyValue, decoded))
	}
	return nil
}

// strictRejection is modernOnlyStrictRejection: how a modern-only
// endpoint answers a legacy-classified request (nil: a notification,
// acknowledged with 202 and dropped).
func strictRejection(r route) *rejection {
	switch r.reason {
	case "http-method":
		return reject(405, -32000, "Method not allowed.", nil)
	case "batch":
		return reject(400, CodeInvalidRequest, "Bad Request: JSON-RPC batches are not supported by this endpoint", nil)
	case "response":
		return reject(400, CodeInvalidRequest, "Bad Request: JSON-RPC responses cannot be posted to this endpoint", nil)
	case "notification":
		return nil
	}
	supported := []any{ProtocolVersion}
	if !r.hasReqV {
		return reject(400, CodeUnsupportedProtocolVersion, "Unsupported protocol version: the request did not name a protocol version",
			obj{{"supported", supported}})
	}
	return reject(400, CodeUnsupportedProtocolVersion, "Unsupported protocol version: "+r.reqVer,
		obj{{"supported", supported}, {"requested", r.reqVer}})
}

// echoID is echoableRequestId: the body's id when the body is one
// JSON-RPC request-shaped object whose id is a string or number.
func echoID(body any) any {
	o, ok := body.(obj)
	if !ok {
		return nil
	}
	if m, _ := o.get("method"); !isString(m) {
		return nil
	}
	id, _ := o.get("id")
	switch id.(type) {
	case string, json.Number:
		return id
	}
	return nil
}
