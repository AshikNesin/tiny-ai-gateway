package server

import (
	"context"
	"io"
	"net/http"
	"time"

	"github.com/ashiknesin/tiny-ai-gateway/internal/config"
	"github.com/ashiknesin/tiny-ai-gateway/internal/provider"
	"github.com/ashiknesin/tiny-ai-gateway/internal/reliability"
	"github.com/ashiknesin/tiny-ai-gateway/internal/schema"
	"github.com/ashiknesin/tiny-ai-gateway/internal/upstream"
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
func (s *Server) send(ctx context.Context, client *http.Client, req *http.Request, t config.Timeouts,
	ad provider.Adapter, h *reliability.Health) (resp *http.Response, errBody []byte, ue *schema.UpstreamError) {
	resp, err := upstream.Do(ctx, client, req, t)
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
		ue.Class = schema.ClassBadRequest
	}
	h.Failure(s.now(), ue.Class, ue.RetryAfter)
	return resp, b, ue
}

// transportError classifies a failure to get a response.
func transportError(ctx context.Context, err error, h *reliability.Health, now time.Time) *schema.UpstreamError {
	if ctx.Err() != nil && upstream.Classify(err) != schema.ClassTimeout {
		h.Release()
		return canceled
	}
	class := upstream.Classify(err)
	h.Failure(now, class, 0)
	status := http.StatusBadGateway
	if class == schema.ClassTimeout {
		status = http.StatusGatewayTimeout
	}
	return &schema.UpstreamError{Status: status, Class: class, Message: err.Error()}
}
