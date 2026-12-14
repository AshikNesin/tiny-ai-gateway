package server

import (
	"bytes"
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"io"
	"mime"
	"net/http"
	"net/url"
	"strings"
	"time"

	"github.com/ashiknesin/tiny-ai-gateway/internal/config"
	"github.com/ashiknesin/tiny-ai-gateway/internal/edge"
	"github.com/ashiknesin/tiny-ai-gateway/internal/provider"
	"github.com/ashiknesin/tiny-ai-gateway/internal/reliability"
	"github.com/ashiknesin/tiny-ai-gateway/internal/schema"
	"github.com/ashiknesin/tiny-ai-gateway/internal/sse"
	"github.com/ashiknesin/tiny-ai-gateway/internal/upstream"
)

// Request headers forwarded to the provider. Everything else, including
// the client's own credentials and Accept-Encoding, is dropped: the
// gateway sets the credential and wants uncompressed bytes so it can read
// usage as they pass.
var forwardHeaders = []string{"Content-Type", "Accept", "Anthropic-Version", "Anthropic-Beta", "Openai-Beta",
	"Openai-Organization", "Openai-Project", "User-Agent", "Idempotency-Key"}

// Response headers never copied back.
var dropResponseHeaders = map[string]bool{"Connection": true, "Keep-Alive": true, "Transfer-Encoding": true,
	"Set-Cookie": true, "Alt-Svc": true, "Proxy-Authenticate": true, "Upgrade": true, "Trailer": true}

const captureBytes = 8 << 20 // non-stream bodies are parsed for usage up to this size

// handlePassthrough forwards a request to a provider's native API. The
// provider is the first path segment: a passthrough alias from the config
// (passthrough: {openai: my-azure}) or a provider name.
func (s *Server) handlePassthrough(w http.ResponseWriter, r *http.Request) {
	c := s.newCall(r, "passthrough")
	c.setRequestID(w)
	name := r.PathValue("provider")
	p := c.snap.Passthrough[name]
	if p == nil {
		p = c.snap.Provider(name) // may be a built-in one that is off: its Problem is the answer
	}
	kind := map[string]string{"anthropic": config.KindAnthropic, "gemini": config.KindGemini}[name]
	if p != nil {
		kind = p.Kind
	}
	refuse := func(rj *rejection) {
		rj.setHeaders(w)
		c.fail(rj.typ, rj.message)
		writeNativeError(w, kind, rj.status, rj.typ, rj.message, c.row.ID)
		c.finish(rj.status)
	}
	if strings.HasPrefix(r.PathValue("path"), "v1/v1/") && doubledV1(w, r, strings.TrimPrefix(r.PathValue("path"), "v1/")) {
		c.finish(http.StatusNotFound)
		return
	}
	if p == nil && didYouMeanV1(w, r) {
		c.finish(http.StatusNotFound)
		return
	}
	if p == nil {
		refuse(reject(http.StatusNotFound, "not_found_error", "no provider named "+name+
			" (set its API key variable, or add it on the admin page under Settings, Providers)"))
		return
	}
	c.row.Provider = p.Name
	w.Header().Set("X-Gateway-Provider", p.Name)
	if rj := c.authenticate(r, kind == config.KindGemini); rj != nil {
		refuse(rj)
		return
	}
	w = c.captureBodies(w)
	body, rj := c.readBody(r)
	if rj != nil {
		refuse(rj)
		return
	}
	path := r.PathValue("path")
	model, stream, maxTokens := peek(kind, path, body)
	c.row.Route, c.row.UpstreamModel, c.row.Stream = model, model, stream
	cm := c.snap.ModelForUpstream(p.Name, model)
	c.model = cm
	if c.key.Models != nil && !c.key.Models["*"] && (model == "" || !c.allows(p.Name+"/"+model)) {
		// A request that names no model cannot be checked, so a key
		// limited to some models may not send it.
		refuse(c.notAllowed(cmp.Or(model, "a request that names no model")))
		return
	}
	if rj := c.admit(len(body), maxTokens); rj != nil {
		refuse(rj)
		return
	}
	if kind == config.KindOpenAI && stream && strings.HasSuffix(path, "chat/completions") && !p.NoStreamOptions {
		body = injectIncludeUsage(body)
	}
	target := joinURL(p.BaseURL, path, r.URL.Query(), kind == config.KindGemini)
	timeouts := p.Timeouts
	if cm != nil {
		timeouts = cm.Timeouts
	}
	ad := provider.For(kind)

	var lastResp *http.Response // the provider's error, forwarded as-is if retries run out
	var lastBody []byte
	try := func(ctx context.Context, d *config.Deployment, h *reliability.Health) (bool, *schema.UpstreamError) {
		lastResp, lastBody = nil, nil
		up, err := http.NewRequestWithContext(ctx, r.Method, target, bytes.NewReader(body))
		if err != nil {
			h.Release()
			return false, &schema.UpstreamError{Status: 400, Class: schema.ClassBadRequest, Message: err.Error()}
		}
		for _, name := range forwardHeaders {
			if v := r.Header.Values(name); len(v) > 0 {
				up.Header[name] = v
			}
		}
		for name, v := range r.Header {
			if strings.HasPrefix(name, "X-Stainless-") {
				up.Header[name] = v
			}
		}
		ad.Authorize(up.Header, d.Key.Secret)
		resp, errBody, ue := s.send(ctx, p.Client, up, timeouts, ad, h)
		if ue != nil {
			lastResp, lastBody = resp, errBody // nil after a transport error
			return false, ue
		}
		defer resp.Body.Close()
		h.Success()
		s.copyResponse(ctx, w, c, kind, resp)
		return true, nil
	}
	uerr := s.run(r.Context(), c, []*config.Route{p.Pass}, nil, try)
	c.row.Route = model
	switch {
	case uerr == nil && c.row.ClientCancelled:
		c.finish(499)
	case uerr == nil:
		c.finish(http.StatusOK)
	case uerr.Class == schema.ClassCanceled:
		c.fail(uerr.Class.String(), uerr.Message)
		c.row.ClientCancelled = true
		c.finish(499)
	case lastResp != nil:
		c.fail(uerr.Class.String(), uerr.Message)
		copyHeaders(w.Header(), lastResp.Header)
		w.Header().Del("Content-Length")
		w.WriteHeader(lastResp.StatusCode)
		w.Write(lastBody)
		c.finish(lastResp.StatusCode)
	default:
		c.fail(uerr.Class.String(), uerr.Message)
		status := max(uerr.Status, 400)
		setRetryAfter(w, uerr.RetryAfter)
		if uerr.Final {
			w.Header().Set("X-Should-Retry", "false")
		}
		writeNativeError(w, kind, status, uerr.Class.String(), uerr.Message, c.row.ID)
		c.finish(status)
	}
}

// copyResponse streams the provider's answer to the client unchanged while
// a usage tap reads the same bytes.
func (s *Server) copyResponse(ctx context.Context, w http.ResponseWriter, c *call, kind string, resp *http.Response) {
	copyHeaders(w.Header(), resp.Header)
	mt, _, _ := mime.ParseMediaType(resp.Header.Get("Content-Type"))
	isSSE := mt == "text/event-stream"
	if isSSE {
		w.Header().Del("Content-Length")
		w.Header().Set("X-Accel-Buffering", "no")
	}
	w.WriteHeader(resp.StatusCode)
	fw := &flushWriter{w: w, rc: http.NewResponseController(w), c: c, now: s.now}
	tap := provider.NewUsageTap(kind)

	if isSSE {
		// The SSE reader pulls bytes through the tee, which writes each
		// read to the client before the reader parses it.
		sr := sse.NewReader(io.TeeReader(resp.Body, fw), sse.DefaultMaxLine)
		for {
			ev, err := sr.Next()
			if err == nil {
				c.outEst++ // about one token per event
				tap.Feed(ev.Data)
				continue
			}
			if errors.Is(err, sse.ErrLineTooLong) && fw.err == nil {
				_, err = io.Copy(fw, resp.Body) // keep forwarding, stop parsing
			}
			if err != nil && err != io.EOF {
				s.noteCopyError(ctx, c, fw, err)
			}
			break
		}
	} else {
		cw := &captureWriter{w: fw}
		if _, err := io.Copy(cw, resp.Body); err != nil {
			s.noteCopyError(ctx, c, fw, err)
		}
		c.outEst = cw.n / 4
		if !cw.overflow {
			tap.Feed(cw.head)
		}
		if _, ok := tap.Usage(); !ok {
			tap.FeedTail(cw.tail()) // e.g. Gemini's JSON-array stream
		}
	}
	if u, ok := tap.Usage(); ok {
		c.setUsage(u)
	}
	if c.row.UpstreamModel == "" {
		c.row.UpstreamModel = tap.Model()
	}
}

func (s *Server) noteCopyError(ctx context.Context, c *call, fw *flushWriter, err error) {
	if fw.err != nil || ctx.Err() != nil {
		c.row.ClientCancelled = true
		c.fail("client_canceled", "client stopped reading")
		return
	}
	c.row.StreamTruncated = true
	msg := err.Error()
	if errors.Is(err, io.ErrUnexpectedEOF) {
		msg = midStream
	}
	c.fail(upstream.Classify(err).String(), msg)
}

// flushWriter sends every write to the client immediately.
type flushWriter struct {
	w   http.ResponseWriter
	rc  *http.ResponseController
	c   *call
	now func() time.Time
	err error // first client write error
}

func (f *flushWriter) Write(p []byte) (int, error) {
	if f.err != nil {
		return 0, f.err
	}
	if f.c.firstByte.IsZero() {
		f.c.firstByte = f.now()
	}
	if err := writeChunk(f.rc, f.w, p); err != nil {
		f.err = err
		return 0, err
	}
	return len(p), nil
}

// captureWriter forwards everything and keeps the first captureBytes and
// the last 64 KiB for usage parsing.
type captureWriter struct {
	w        io.Writer
	n        int // bytes written
	head     []byte
	overflow bool
	ring     []byte
}

const tailBytes = 64 << 10

func (c *captureWriter) Write(p []byte) (int, error) {
	c.n += len(p)
	if !c.overflow {
		if len(c.head)+len(p) <= captureBytes {
			c.head = append(c.head, p...)
		} else {
			c.overflow = true
			c.head = nil
		}
	}
	c.ring = append(c.ring, p...)
	if len(c.ring) > 2*tailBytes {
		c.ring = append(c.ring[:0], c.ring[len(c.ring)-tailBytes:]...)
	}
	return c.w.Write(p)
}

func (c *captureWriter) tail() []byte {
	if len(c.ring) > tailBytes {
		return c.ring[len(c.ring)-tailBytes:]
	}
	return c.ring
}

func copyHeaders(dst, src http.Header) {
	for k, v := range src {
		if !dropResponseHeaders[k] {
			dst[k] = v
		}
	}
}

// peek reads the model, stream flag and max tokens without fully decoding
// the request. Gemini puts the model and streaming in the path.
func peek(kind, path string, body []byte) (model string, stream bool, maxTokens *int) {
	var b struct {
		Model           string `json:"model"`
		Stream          bool   `json:"stream"`
		MaxTokens       *int   `json:"max_tokens"`
		MaxOutputTokens *int   `json:"max_output_tokens"`
	}
	if len(body) > 0 && body[0] == '{' {
		json.Unmarshal(body, &b)
	}
	model, stream, maxTokens = b.Model, b.Stream, b.MaxTokens
	if maxTokens == nil {
		maxTokens = b.MaxOutputTokens
	}
	if kind == config.KindGemini {
		if _, rest, ok := strings.Cut(path, "models/"); ok {
			m, action, _ := strings.Cut(rest, ":")
			model, stream = m, action == "streamGenerateContent"
		}
	}
	return
}

// joinURL appends the client's path to the provider's base URL. When the
// base already ends with the path's first segment (base ".../v1", path
// "v1/chat/completions") the duplicate is dropped, so clients can use the
// provider's usual base path. Gemini's ?key= is removed: the gateway sets
// its own credential.
func joinURL(base, path string, q url.Values, gemini bool) string {
	first, _, _ := strings.Cut(path, "/")
	if first != "" && strings.HasSuffix(base, "/"+first) {
		base = strings.TrimSuffix(base, "/"+first)
	}
	u := base + "/" + path
	if gemini {
		q.Del("key")
	}
	if len(q) > 0 {
		u += "?" + q.Encode()
	}
	return u
}

// injectIncludeUsage turns on stream_options.include_usage so the gateway
// learns the token count of an OpenAI chat stream. The client then also
// receives the final usage chunk, which OpenAI SDKs accept.
func injectIncludeUsage(body []byte) []byte {
	var m map[string]json.RawMessage
	if json.Unmarshal(body, &m) != nil {
		return body
	}
	so := map[string]any{}
	json.Unmarshal(m["stream_options"], &so)
	if so["include_usage"] == true {
		return body
	}
	so["include_usage"] = true
	m["stream_options"], _ = json.Marshal(so)
	out, err := json.Marshal(m)
	if err != nil {
		return body
	}
	return out
}

// writeNativeError writes a gateway error in the provider's own shape, so
// the client SDK can parse it.
func writeNativeError(w http.ResponseWriter, kind string, status int, typ, msg, requestID string) {
	var b []byte
	switch kind {
	case config.KindAnthropic:
		b = edge.MessagesErrorBody(status, typ, msg, requestID)
	case config.KindGemini:
		b = edge.GeminiErrorBody(status, msg)
	default:
		b = edge.ErrorBody(status, typ, msg)
	}
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	w.Write(b)
}
