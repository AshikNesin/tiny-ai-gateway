package gateway

import (
	"context"
	"io"
	"net/http"
	"time"

	"github.com/ashiknesin/tiny-ai-gateway/internal/llm"
)

// send makes one upstream request: the step every attempt shares
// (passthrough, chat, embeddings, the admin page's model test). Failures
// are classified and reported to the deployment's health h here, once, so
// the breaker and cooldown rules (ADR-0009) cannot differ between callers.
//
// It returns either a 2xx response, whose body the caller reads and closes
// and then reports with h.Success or h.Failure, or an error with h already
// told. For a non-2xx answer the provider's response (body closed) and up
// to maxErrorBytes of its body come back as well, so passthrough can
// forward them as they were. A redirect is never followed or retried.
func (s *Server) send(ctx context.Context, client *http.Client, req *http.Request, t Timeouts,
	ad llm.Adapter, h *keyHealth) (resp *http.Response, errBody []byte, ue *llm.UpstreamError) {
	resp, err := llm.Do(ctx, client, req, t)
	if err != nil {
		return nil, nil, transportError(ctx, err, h, s.now())
	}
	if resp.StatusCode < 300 {
		return resp, nil, nil
	}
	defer resp.Body.Close()
	b, _ := io.ReadAll(io.LimitReader(resp.Body, maxErrorBytes))
	ue = ad.ParseError(resp.StatusCode, resp.Header, b)
	if resp.StatusCode < 400 {
		ue.Class = llm.ClassBadRequest
	}
	h.failure(s.now(), ue.Class, ue.RetryAfter)
	return resp, b, ue
}

// transportError classifies a failure to get a response.
func transportError(ctx context.Context, err error, h *keyHealth, now time.Time) *llm.UpstreamError {
	if ctx.Err() != nil && llm.Classify(err) != llm.ClassTimeout {
		return canceled
	}
	class := llm.Classify(err)
	h.failure(now, class, 0)
	status := http.StatusBadGateway
	if class == llm.ClassTimeout {
		status = http.StatusGatewayTimeout
	}
	return &llm.UpstreamError{Status: status, Class: class, Message: err.Error()}
}
