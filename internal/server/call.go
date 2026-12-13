package server

import (
	"errors"
	"io"
	"net/http"
	"strconv"
	"time"

	"github.com/ashiknesin/tiny-ai-gateway/db"
	"github.com/ashiknesin/tiny-ai-gateway/internal/auth"
	"github.com/ashiknesin/tiny-ai-gateway/internal/config"
	"github.com/ashiknesin/tiny-ai-gateway/internal/edge"
	"github.com/ashiknesin/tiny-ai-gateway/internal/limits"
	"github.com/ashiknesin/tiny-ai-gateway/internal/schema"
	"github.com/ashiknesin/tiny-ai-gateway/internal/usage"
)

// call is one client request on its way through the gateway. It collects
// everything that ends up in the request log, and undoes its reservations
// when it finishes.
type call struct {
	s     *Server
	snap  *config.Snapshot
	start time.Time
	row   db.RequestRow
	key   *config.Key
	// format is the client's wire format on the unified API; it decides
	// the shape of error bodies. Empty means OpenAI.
	format string
	ks     *limits.KeyState

	reserved   int64 // tokens reserved against TPM
	concurrent bool  // holds a concurrency slot
	bodyBytes  int64 // counted in Server.inflightBody

	usage     schema.Usage
	usageSeen bool
	model     *config.Model // the configured model, for its price; may be nil
	outEst    int           // estimated output tokens, used only if the provider reports none
	estInput  int           // input tokens estimated from the body size
	firstByte time.Time

	// For a key that stores bodies (ADR-0028): the request as the client
	// sent it, and a copy of what was written back.
	capture *bodyCapture
	reqBody []byte
}

func (s *Server) newCall(r *http.Request, mode string) *call {
	c := &call{s: s, snap: s.st.Load(), start: s.now()}
	c.row = db.RequestRow{ID: edge.NewID(), TS: c.start.UTC().Format(db.TimeFormat), Mode: mode, Path: r.URL.Path}
	s.m.inflight.Inc()
	return c
}

// rejection is a refusal before any upstream call.
type rejection struct {
	status     int
	typ        string
	message    string
	retryAfter time.Duration
}

func (e *rejection) Error() string { return e.message }

func reject(status int, typ, message string) *rejection {
	return &rejection{status: status, typ: typ, message: message}
}

// authenticate finds and checks the virtual key.
func (c *call) authenticate(r *http.Request, allowQuery bool) *rejection {
	k, err := auth.Check(c.snap, auth.FromRequest(r, allowQuery), c.start)
	if err != nil {
		c.s.m.rejected.WithLabelValues("auth").Inc()
		return reject(auth.Status(err), "authentication_error", err.Error())
	}
	c.useKey(k)
	return nil
}

// useKey makes k the call's identity: its limits apply and its id goes in
// the request log.
func (c *call) useKey(k *config.Key) {
	c.key, c.row.KeyID = k, k.ID
	c.ks = c.s.lim.Get(k.ID)
}

// readBody reads the request body under the key's size limit and the
// gateway-wide limit on body bytes held in memory.
func (c *call) readBody(r *http.Request) ([]byte, *rejection) {
	limit := c.key.Limits.MaxBodyBytes
	if r.ContentLength > limit {
		c.s.m.rejected.WithLabelValues("body_size").Inc()
		return nil, reject(http.StatusRequestEntityTooLarge, "invalid_request_error", errBodyTooLarge.Error())
	}
	b, err := io.ReadAll(http.MaxBytesReader(nil, r.Body, limit))
	if err != nil {
		var mbe *http.MaxBytesError
		if errors.As(err, &mbe) {
			c.s.m.rejected.WithLabelValues("body_size").Inc()
			return nil, reject(http.StatusRequestEntityTooLarge, "invalid_request_error", errBodyTooLarge.Error())
		}
		return nil, reject(http.StatusBadRequest, "invalid_request_error", "could not read request body")
	}
	n := int64(len(b))
	if c.s.inflightBody.Add(n) > c.snap.Defaults.MaxInflightBodyBytes {
		c.s.inflightBody.Add(-n)
		c.s.m.rejected.WithLabelValues("memory").Inc()
		return nil, reject(http.StatusServiceUnavailable, "overloaded", "gateway is busy, retry shortly")
	}
	c.bodyBytes = n
	c.estInput = max(len(b)/4, 1)
	if c.capture != nil {
		c.reqBody = b
	}
	return b, nil
}

// admit applies the key's limits, cheapest and side-effect free first. A
// later refusal undoes what earlier steps took.
func (c *call) admit(bodyLen int, maxTokens *int) *rejection {
	k, ks, now := c.key, c.ks, c.start
	if k.BudgetUSD > 0 && limits.NanoToUSD(ks.Spend.Load()) >= k.BudgetUSD {
		c.s.m.rejected.WithLabelValues("budget").Inc()
		return reject(http.StatusTooManyRequests, "insufficient_quota", "monthly budget for this key is used up")
	}
	if lim := k.Limits.Concurrency; lim > 0 {
		if ks.Inflight.Add(1) > lim {
			ks.Inflight.Add(-1)
			c.s.m.rejected.WithLabelValues("concurrency").Inc()
			return reject(http.StatusTooManyRequests, "rate_limit_exceeded", "too many concurrent requests for this key")
		}
		c.concurrent = true
	}
	if wait := ks.Requests.Allow(now, 1, k.Limits.RPM, time.Minute); wait > 0 {
		c.release()
		c.s.m.rejected.WithLabelValues("rpm").Inc()
		rj := reject(http.StatusTooManyRequests, "rate_limit_exceeded", "requests per minute limit reached")
		rj.retryAfter = wait
		return rj
	}
	if k.Limits.TPM > 0 {
		mt := 0
		if maxTokens != nil {
			mt = *maxTokens
		}
		est := limits.EstimateTokens(bodyLen, mt)
		if wait := ks.Tokens.Allow(now, est, k.Limits.TPM, time.Minute); wait > 0 {
			ks.Requests.Adjust(-1, k.Limits.RPM, time.Minute)
			c.release()
			c.s.m.rejected.WithLabelValues("tpm").Inc()
			rj := reject(http.StatusTooManyRequests, "rate_limit_exceeded", "tokens per minute limit reached")
			rj.retryAfter = wait
			return rj
		}
		c.reserved = est
	}
	return nil
}

func (c *call) release() {
	if c.concurrent {
		c.ks.Inflight.Add(-1)
		c.concurrent = false
	}
	if c.bodyBytes > 0 {
		c.s.inflightBody.Add(-c.bodyBytes)
		c.bodyBytes = 0
	}
}

// setUsage records the usage reported by the provider.
func (c *call) setUsage(u schema.Usage) { c.usage, c.usageSeen = u, true }

// finish settles reservations, charges the key and hands the row to the
// usage recorder. It runs exactly once per request, after the response.
func (c *call) finish(status int) {
	s := c.s
	c.release()
	s.m.inflight.Dec()
	c.row.Status = status
	end := s.now()
	c.row.TotalMs = end.Sub(c.start).Milliseconds()
	if !c.firstByte.IsZero() {
		ms := c.firstByte.Sub(c.start).Milliseconds()
		c.row.TTFTms = &ms
		s.m.ttft.WithLabelValues(c.row.Route).Observe(c.firstByte.Sub(c.start).Seconds())
	}
	u := c.usage
	if !c.usageSeen && (status == http.StatusOK || c.outEst > 0) {
		// Content was produced but the provider sent no counts (a cut
		// stream, or a server that does not report usage): estimate from
		// bytes, and mark the row as estimated.
		u = schema.Usage{Input: c.estInput, Output: c.outEst, Estimated: true}
	}
	c.row.InputTokens, c.row.OutputTokens = u.Input, u.Output
	c.row.CachedTokens, c.row.CacheWriteTokens, c.row.ReasoningTokens = u.CachedInput, u.CacheWrite, u.Reasoning
	c.row.UsageEstimated = u.Estimated
	if u.Input > 0 || u.Output > 0 {
		c.row.CostUSD, c.row.PriceSource = s.cost(c.row.Provider, c.row.UpstreamModel, c.model, u)
	}
	if c.key != nil {
		if c.reserved > 0 {
			actual := int64(u.Input + u.Output)
			c.ks.Tokens.Adjust(actual-c.reserved, c.key.Limits.TPM, time.Minute)
		}
		if c.row.CostUSD > 0 {
			c.ks.Spend.Add(limits.USDToNano(c.row.CostUSD))
		}
	}
	route := c.row.Route
	s.m.requests.WithLabelValues(c.row.Mode, route, c.row.Provider, strconv.Itoa(status)).Inc()
	s.m.duration.WithLabelValues(c.row.Mode, route).Observe(end.Sub(c.start).Seconds())
	if u.Input > 0 || u.Output > 0 {
		s.m.tokens.WithLabelValues(route, "input").Add(float64(u.Input))
		s.m.tokens.WithLabelValues(route, "output").Add(float64(u.Output))
		s.m.tokens.WithLabelValues(route, "cached").Add(float64(u.CachedInput))
		s.m.cost.WithLabelValues(route).Add(c.row.CostUSD)
	}
	if s.rec != nil && c.key != nil {
		s.rec.Submit(c.row, c.bodyRow())
	}
}

// fail records an error class and message on the row. Messages are the
// gateway's or the provider's error text, never prompt content.
func (c *call) fail(typ, msg string) {
	c.row.ErrorType = typ
	if len(msg) > 300 {
		msg = msg[:300]
	}
	c.row.ErrorMessage = msg
}

func setRetryAfter(w http.ResponseWriter, d time.Duration) {
	if d > 0 {
		w.Header().Set("Retry-After", strconv.Itoa(int((d+time.Second-1)/time.Second)))
	}
}

// Where a request's cost came from, stored in requests.price_source.
const (
	PriceProvider  = "provider"   // the cost the provider reported
	PriceConfig    = "config"     // a price in the configuration
	PriceModelsDev = "models.dev" // the list price from the pricing catalog
	PriceNone      = "none"       // no price anywhere: recorded as $0
)

// cost prices one request. The sources are tried in order (ADR-0027):
// a cost the provider reported is what was actually billed, so it is the
// source of truth; a configured price is the owner's choice; a models.dev
// list price is the fallback.
func (s *Server) cost(provider, upstream string, m *config.Model, u schema.Usage) (float64, string) {
	if u.CostUSD > 0 {
		return u.CostUSD, PriceProvider
	}
	if m != nil && m.Price.IsSet() {
		// Cache prices the config left out come from the catalog.
		return usage.Cost(u, m.Price.Fill(s.prices.Lookup(provider, upstream))), PriceConfig
	}
	if p, ok := s.prices.Lookup(provider, upstream); ok {
		return usage.Cost(u, p), PriceModelsDev
	}
	return 0, PriceNone
}

// hasPrice reports whether a model would be priced without the provider's
// help: by the configuration or by the pricing catalog.
func (s *Server) hasPrice(provider, upstream string, m *config.Model) bool {
	if m != nil && m.Price.IsSet() {
		return true
	}
	_, ok := s.prices.Lookup(provider, upstream)
	return ok
}
