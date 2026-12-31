package gateway

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"slices"
	"strings"
	"time"

	"github.com/ashiknesin/tiny-ai-gateway/internal/llm"
)

const (
	maxResponseBytes = 32 << 20 // a complete (non-stream) answer
	maxErrorBytes    = 64 << 10
	writeTimeout     = 30 * time.Second // per write to the client
)

// writeOpenAIError sends the OpenAI error envelope.
func writeOpenAIError(w http.ResponseWriter, status int, typ, msg string) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	w.Write(llm.ErrorBody(status, typ, msg))
}

// writeError sends an error body in the client's format.
func (c *call) writeError(w http.ResponseWriter, status int, typ, msg string) {
	if c.format == llm.FormatAnthropic {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(status)
		w.Write(llm.MessagesErrorBody(status, typ, msg, c.row.ID))
		return
	}
	writeOpenAIError(w, status, typ, msg)
}

// clientError is what a client of a unified route is told about a failed
// upstream call. A provider refusing the gateway's own key is the operator's
// problem, not the client's: answering 401 would make the client's SDK
// report that its gateway key is wrong. So it becomes a 502 that names the
// provider (ADR-0023).
func (c *call) clientError(status int, uerr *llm.UpstreamError) (int, string) {
	if uerr.Class != llm.ClassAuth {
		return status, uerr.Message
	}
	return http.StatusBadGateway, fmt.Sprintf("provider %q refused the gateway's API key (%d: %s); "+
		"check that provider's key on the admin page", c.row.Provider, uerr.Status, uerr.Message)
}

// unknownModel explains a model name that matched nothing, with the names
// that would have worked, so the fix is in the error message.
func unknownModel(s *Snapshot, name string) string {
	if len(s.Providers) == 0 {
		return fmt.Sprintf("unknown model %q: no providers are configured yet; set a provider key "+
			"(ANTHROPIC_API_KEY, OPENAI_API_KEY, GEMINI_API_KEY, OPENROUTER_API_KEY) or add a provider on the admin page", name)
	}
	provs := make([]string, 0, len(s.Providers))
	for p := range s.Providers {
		provs = append(provs, p)
	}
	slices.Sort(provs)
	names := append(slices.Clone(s.RouteNames), s.ModelNames...)
	if len(names) > 10 {
		names = append(names[:10], "...")
	}
	msg := fmt.Sprintf("unknown model %q: use provider/model (providers: %s)", name, strings.Join(provs, ", "))
	if len(names) > 0 {
		msg += " or one of: " + strings.Join(names, ", ")
	}
	return msg
}

func (c *call) writeRejection(w http.ResponseWriter, rj *rejection) {
	rj.setHeaders(w)
	c.fail(rj.typ, rj.message)
	c.writeError(w, rj.status, rj.typ, rj.message)
	c.finish(rj.status)
}

// handleChat is POST /v1/chat/completions: OpenAI format in and out.
func (s *Server) handleChat(w http.ResponseWriter, r *http.Request) {
	s.unifiedChat(w, r, llm.FormatOpenAI)
}

// handleMessages is POST /v1/messages: Anthropic format in and out
// (ADR-0019), with any provider behind it.
func (s *Server) handleMessages(w http.ResponseWriter, r *http.Request) {
	s.unifiedChat(w, r, llm.FormatAnthropic)
}

// unifiedChat serves both chat formats. Only parsing, error bodies and
// response encoding differ; routing, limits and retries are shared.
func (s *Server) unifiedChat(w http.ResponseWriter, r *http.Request, format string) {
	c := s.newCall(r, "unified")
	c.setRequestID(w)
	c.format = format
	if rj := c.authenticate(r, false); rj != nil {
		c.writeRejection(w, rj)
		return
	}
	w = c.captureBodies(w)
	body, rj := c.readBody(r)
	if rj != nil {
		c.writeRejection(w, rj)
		return
	}
	var req *llm.ChatRequest
	var err error
	if format == llm.FormatAnthropic {
		req, err = llm.ParseMessagesRequest(body)
	} else {
		req, err = llm.ParseChatRequest(body)
	}
	if err != nil {
		c.writeRejection(w, reject(http.StatusBadRequest, "invalid_request_error", err.Error()))
		return
	}
	req.Beta = r.Header.Get("anthropic-beta")
	name, routes := c.resolve(req.Model)
	c.row.Route, c.row.Stream = name, req.Stream
	if routes == nil {
		c.writeRejection(w, reject(http.StatusNotFound, "model_not_found", unknownModel(c.snap, name)))
		return
	}
	if !c.allows(name) {
		c.writeRejection(w, c.notAllowed(name))
		return
	}
	if rj := c.admit(len(body), req.MaxTokens); rj != nil {
		c.writeRejection(w, rj)
		return
	}

	// A deployment must support what the request uses.
	ok := func(d *Deployment) bool {
		caps := d.Model.Caps
		return !caps.Embedding && (!req.HasImages || caps.Vision) && (len(req.Tools) == 0 || caps.Tools)
	}
	try := func(ctx context.Context, d *Deployment, h *attemptHealth) (bool, *llm.UpstreamError) {
		return s.tryChat(ctx, w, c, req, d, h)
	}
	c.settle(w, s.run(r.Context(), c, routes, ok, try))
}

// resolve finds the routes for a model name. A bare name on the Anthropic
// route that is not configured is an Anthropic model, so Claude Code's own
// model names work without any setting.
func (c *call) resolve(name string) (string, []*Route) {
	routes := c.snap.Chain(name)
	if routes == nil && c.format == llm.FormatAnthropic && !strings.Contains(name, "/") {
		if rs := c.snap.Chain("anthropic/" + name); rs != nil {
			return "anthropic/" + name, rs
		}
	}
	return name, routes
}

// settle ends a unified request once the retry loop is done: it logs the
// outcome and, if nothing reached the client yet, writes the error in the
// client's format. After the first byte the status is already 200 and the
// error went in-band (ADR-0009), so only the log records it.
func (c *call) settle(w http.ResponseWriter, uerr *llm.UpstreamError) {
	if uerr == nil {
		c.finish(http.StatusOK)
		return
	}
	_, msg := c.clientError(0, uerr)
	c.fail(uerr.Class.String(), msg)
	if uerr.Class == llm.ClassCanceled {
		c.row.ClientCancelled = true
		c.finish(499)
		return
	}
	if c.firstByte.IsZero() && !c.row.StreamTruncated { // nothing sent yet: a clean error response
		status := uerr.Status
		if status < 400 {
			status = http.StatusBadGateway
		}
		setRetryAfter(w, uerr.RetryAfter)
		if uerr.Final {
			w.Header().Set("X-Should-Retry", "false")
		}
		if c.row.Provider != "" {
			w.Header().Set("X-Gateway-Provider", c.row.Provider)
		}
		status, msg := c.clientError(status, uerr)
		c.writeError(w, status, uerr.Class.String(), msg)
		c.finish(status)
		return
	}
	c.finish(http.StatusOK) // the stream started with 200; the error went in-band
}

// tryChat makes one attempt. Until the first event arrives nothing is
// written to the client, so a failure here can still be retried.
func (s *Server) tryChat(ctx context.Context, w http.ResponseWriter, c *call, req *llm.ChatRequest, d *Deployment, h *attemptHealth) (bool, *llm.UpstreamError) {
	m := d.Model
	c.row.Provider, c.row.UpstreamModel, c.model = m.Provider.Name, m.Upstream, m
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	ad, upReq, dropped, err := m.chat(ctx, d.Key.Secret.Reveal(), req)
	if err != nil {
		if errors.Is(err, llm.ErrUnsupported) {
			return false, &llm.UpstreamError{Status: 400, Class: llm.ClassBadRequest, Message: err.Error()}
		}
		return false, &llm.UpstreamError{Status: 500, Class: llm.ClassUnknown, Message: "build upstream request: " + err.Error()}
	}
	hdr := w.Header()
	hdr.Set("X-Gateway-Provider", m.Provider.Name) // on errors too: it says who failed
	hdr.Set("X-Gateway-Model", m.Upstream)
	resp, _, ue := s.send(ctx, m.Provider.Client, upReq, m.Timeouts, ad, h)
	if ue != nil {
		return false, ue
	}
	defer resp.Body.Close()
	if len(dropped) > 0 {
		hdr.Set("X-Gateway-Dropped-Params", strings.Join(dropped, ","))
	}

	if !req.Stream {
		b, err := io.ReadAll(io.LimitReader(resp.Body, maxResponseBytes+1))
		if err != nil {
			return false, transportError(ctx, err, h, s.now())
		}
		if len(b) > maxResponseBytes {
			return false, &llm.UpstreamError{Status: 502, Class: llm.ClassBadRequest, Message: "upstream response too large"}
		}
		out, err := ad.ParseChat(b)
		if err != nil {
			h.failure(s.now(), llm.ClassUnavailable, 0)
			return false, &llm.UpstreamError{Status: 502, Class: llm.ClassUnavailable, Message: "unreadable upstream response"}
		}
		h.success()
		c.setUsage(out.Usage)
		var body []byte
		switch {
		case out.Raw != nil && llm.Format(m.kind()) == req.Format:
			body = llm.WithModel(out.Raw, req.Model) // the provider already speaks the client's format
		case req.Format == llm.FormatAnthropic:
			body = llm.EncodeMessagesResponse(out, req.Model)
		default:
			body = llm.EncodeChatResponse(out, req.Model, req.IncludeReasoning)
		}
		hdr.Set("Content-Type", "application/json")
		c.firstByte = s.now()
		w.WriteHeader(http.StatusOK)
		w.Write(body)
		return true, nil
	}

	dec := ad.Stream(resp.Body, req)
	first, err := dec.Next()
	if err != nil || first.Kind == llm.EvError {
		ue := streamError(ctx, err, first)
		h.failure(s.now(), ue.Class, ue.RetryAfter)
		return false, ue
	}

	// Commit: from here on the client has seen a 200 and events.
	hdr.Set("Content-Type", "text/event-stream")
	hdr.Set("Cache-Control", "no-cache")
	hdr.Set("X-Accel-Buffering", "no") // tell nginx not to buffer
	w.WriteHeader(http.StatusOK)
	rc := http.NewResponseController(w)
	var enc streamEncoder = llm.NewStreamEncoder(req.Model, req.IncludeUsage, req.IncludeReasoning)
	if req.Format == llm.FormatAnthropic {
		me := llm.NewMessagesStreamEncoder(req.Model, c.estInput)
		me.RequestID = c.row.ID
		enc = me
	}
	buf := make([]byte, 0, 4096)
	ev := first
	for {
		switch ev.Kind {
		case llm.EvUsage:
			c.setUsage(ev.Usage)
		case llm.EvRaw:
			c.outEst++ // OpenAI-style servers send about one token per chunk
		case llm.EvText, llm.EvReasoning, llm.EvToolArgs:
			c.outEst += max(len(ev.Data)/4, 1) // about four bytes per token
		}
		if c.firstByte.IsZero() && ev.Kind != llm.EvUsage {
			c.firstByte = s.now()
		}
		buf = enc.Encode(buf[:0], ev)
		if ev.Kind == llm.EvError {
			c.row.StreamTruncated = true
			h.failure(s.now(), ev.Err.Class, 0)
			writeChunk(rc, w, buf)
			return true, ev.Err
		}
		if len(buf) > 0 {
			if err := writeChunk(rc, w, buf); err != nil {
				// The client went away. Returning cancels the upstream
				// request, so the provider stops generating (and billing).
				h.success()
				return true, canceled
			}
		}
		ev, err = dec.Next()
		if err == io.EOF {
			break
		}
		if err != nil {
			ue := streamError(ctx, err, ev)
			if ue.Class == llm.ClassCanceled {
				return true, ue
			}
			c.row.StreamTruncated = true
			h.failure(s.now(), ue.Class, 0)
			buf = enc.Encode(buf[:0], llm.StreamEvent{Kind: llm.EvError, Err: ue})
			writeChunk(rc, w, buf)
			return true, ue
		}
	}
	h.success()
	writeChunk(rc, w, enc.End(buf[:0]))
	return true, nil
}

// streamEncoder writes canonical events in one client format.
type streamEncoder interface {
	Encode(dst []byte, ev llm.StreamEvent) []byte
	End(dst []byte) []byte // what closes a stream that ended well
}

// writeChunk writes and flushes with a deadline, so a client that stops
// reading cannot hold the goroutine and upstream connection forever.
func writeChunk(rc *http.ResponseController, w http.ResponseWriter, b []byte) error {
	rc.SetWriteDeadline(time.Now().Add(writeTimeout))
	if _, err := w.Write(b); err != nil {
		return err
	}
	return rc.Flush()
}

// midStream is what a client is told when the provider's stream stopped
// without its proper end: clearer than Go's "unexpected EOF".
const midStream = "provider closed the connection mid-stream"

// streamError turns a decoder error or in-band error event into an
// UpstreamError.
func streamError(ctx context.Context, err error, ev llm.StreamEvent) *llm.UpstreamError {
	var ue *llm.UpstreamError
	switch {
	case err == nil && ev.Err != nil:
		return ev.Err
	case errors.Is(err, llm.ErrTruncated), errors.Is(err, io.ErrUnexpectedEOF) && ctx.Err() == nil:
		return &llm.UpstreamError{Status: http.StatusBadGateway, Class: llm.ClassTruncated, Message: midStream}
	case errors.As(err, &ue):
		return ue
	case ctx.Err() != nil && llm.Classify(err) != llm.ClassTimeout:
		return canceled
	}
	class := llm.Classify(err)
	status := http.StatusBadGateway
	switch class {
	case llm.ClassUnavailable, llm.ClassUnknown:
		class = llm.ClassTruncated
	case llm.ClassTimeout:
		status = http.StatusGatewayTimeout
	}
	return &llm.UpstreamError{Status: status, Class: class, Message: err.Error()}
}

func (s *Server) handleEmbeddings(w http.ResponseWriter, r *http.Request) {
	c := s.newCall(r, "unified")
	c.setRequestID(w)
	if rj := c.authenticate(r, false); rj != nil {
		c.writeRejection(w, rj)
		return
	}
	w = c.captureBodies(w)
	body, rj := c.readBody(r)
	if rj != nil {
		c.writeRejection(w, rj)
		return
	}
	in := struct {
		Model string `json:"model"`
	}{}
	if err := json.Unmarshal(body, &in); err != nil || in.Model == "" {
		c.writeRejection(w, reject(http.StatusBadRequest, "invalid_request_error", "body must be JSON with a model"))
		return
	}
	name := in.Model
	c.row.Route = name
	routes := c.snap.Chain(name)
	if routes == nil {
		c.writeRejection(w, reject(http.StatusNotFound, "model_not_found", unknownModel(c.snap, name)))
		return
	}
	if !c.allows(name) {
		c.writeRejection(w, c.notAllowed(name))
		return
	}
	if rj := c.admit(len(body), nil); rj != nil {
		c.writeRejection(w, rj)
		return
	}
	try := func(ctx context.Context, d *Deployment, h *attemptHealth) (bool, *llm.UpstreamError) {
		m := d.Model
		c.row.Provider, c.row.UpstreamModel, c.model = m.Provider.Name, m.Upstream, m
		ad := llm.For(m.Provider.Kind)
		w.Header().Set("X-Gateway-Provider", m.Provider.Name)
		upReq, err := ad.Embeddings(ctx, m.target(), d.Key.Secret.Reveal(), body)
		if err != nil {
			return false, &llm.UpstreamError{Status: 400, Class: llm.ClassBadRequest, Message: err.Error()}
		}
		resp, _, ue := s.send(ctx, m.Provider.Client, upReq, m.Timeouts, ad, h)
		if ue != nil {
			return false, ue
		}
		defer resp.Body.Close()
		b, err := io.ReadAll(io.LimitReader(resp.Body, maxResponseBytes))
		if err != nil {
			return false, transportError(ctx, err, h, s.now())
		}
		out, u, err := ad.ParseEmbeddings(b, name, len(body))
		if err != nil {
			h.failure(s.now(), llm.ClassUnavailable, 0)
			return false, &llm.UpstreamError{Status: 502, Class: llm.ClassUnavailable, Message: "unreadable upstream response"}
		}
		h.success()
		c.setUsage(u)
		c.firstByte = s.now()
		w.Header().Set("Content-Type", "application/json")
		w.Write(out)
		return true, nil
	}
	c.settle(w, s.run(r.Context(), c, routes, nil, try))
}

// handleCountTokens is POST /v1/messages/count_tokens, which Claude Code
// and the Anthropic SDKs call to size a prompt. For a model called in
// Anthropic's format it asks the provider; for any other model, or if the
// provider has no such endpoint, it answers with an estimate, about
// four bytes per token, which is all those providers offer. It costs
// nothing, so it is not logged and no limits but the key's apply.
func (s *Server) handleCountTokens(w http.ResponseWriter, r *http.Request) {
	c := &call{s: s, snap: s.st.Load(), start: s.now(), format: llm.FormatAnthropic}
	c.row.ID = llm.NewID()
	c.setRequestID(w)
	defer c.release()
	refuse := func(rj *rejection) {
		rj.setHeaders(w)
		c.writeError(w, rj.status, rj.typ, rj.message)
	}
	if rj := c.authenticate(r, false); rj != nil {
		refuse(rj)
		return
	}
	body, rj := c.readBody(r)
	if rj != nil {
		refuse(rj)
		return
	}
	var in struct {
		Model string `json:"model"`
	}
	if err := json.Unmarshal(body, &in); err != nil || in.Model == "" {
		refuse(reject(http.StatusBadRequest, "invalid_request_error", "body must be JSON with a model"))
		return
	}
	name, routes := c.resolve(in.Model)
	if routes == nil {
		refuse(reject(http.StatusNotFound, "model_not_found", unknownModel(c.snap, name)))
		return
	}
	if !c.allows(name) {
		refuse(c.notAllowed(name))
		return
	}
	if ts := routes[0].Targets; len(ts) > 0 && ts[0].Model.kind() == llm.KindAnthropic {
		w.Header().Set("X-Gateway-Provider", ts[0].Model.Provider.Name)
		if s.forwardCountTokens(w, r, ts[0], body) {
			return
		}
	}
	writeJSON(w, http.StatusOK, map[string]int{"input_tokens": c.estInput})
}

// forwardCountTokens asks the provider to count, with the model name
// swapped for the upstream one. It returns false if the provider could not
// be reached, and the caller then estimates.
func (s *Server) forwardCountTokens(w http.ResponseWriter, r *http.Request, d *Deployment, body []byte) bool {
	var m map[string]json.RawMessage
	if json.Unmarshal(body, &m) != nil {
		return false
	}
	m["model"], _ = json.Marshal(d.Model.Upstream)
	b, _ := json.Marshal(m)
	ctx, cancel := context.WithTimeout(r.Context(), 30*time.Second)
	defer cancel()
	p := d.Model.Provider
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, d.Model.target().BaseURL+"/v1/messages/count_tokens", bytes.NewReader(b))
	if err != nil {
		return false
	}
	req.Header.Set("Content-Type", "application/json")
	for _, h := range []string{"Anthropic-Version", "Anthropic-Beta"} {
		if v := r.Header.Get(h); v != "" {
			req.Header.Set(h, v)
		}
	}
	llm.For(p.Kind).Authorize(req.Header, d.Key.Secret.Reveal())
	resp, err := p.Client.Do(req)
	if err != nil {
		return false
	}
	defer resp.Body.Close()
	if resp.StatusCode == http.StatusNotFound && d.Model.kind() != p.Kind {
		// An OpenAI-compatible provider that serves this model in
		// Anthropic's format (ADR-0055) need not have this endpoint too.
		return false
	}
	out, err := io.ReadAll(io.LimitReader(resp.Body, maxErrorBytes))
	if err != nil {
		return false
	}
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(resp.StatusCode)
	w.Write(out)
	return true
}
