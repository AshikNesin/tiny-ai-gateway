package gateway

import (
	"errors"
	"fmt"
	"io"
	"maps"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"time"
	"unicode"

	"github.com/ashiknesin/tiny-ai-gateway/internal/llm"
	"github.com/ashiknesin/tiny-ai-gateway/internal/store"
)

// call is one client request on its way through the gateway. It collects
// everything that ends up in the request log, and undoes its reservations
// when it finishes.
type call struct {
	s     *Server
	snap  *Snapshot
	start time.Time
	row   store.RequestRow
	key   *Caller // who is calling: a gateway key or the Tailnet caller
	// format is the client's wire format on the unified API; it decides
	// the shape of error bodies. Empty means OpenAI.
	format string
	ks     *meter

	reserved   int64 // tokens reserved against TPM
	concurrent bool  // holds a concurrency slot
	bodyBytes  int64 // counted in Server.inflightBody

	usage     llm.Usage
	usageSeen bool
	model     *Model // the configured model, for its price; may be nil
	outEst    int    // estimated output tokens, used only if the provider reports none
	estInput  int    // input tokens estimated from the body size
	firstByte time.Time

	// For a key that stores bodies (ADR-0028): the request as the client
	// sent it, and a copy of what was written back.
	capture *bodyCapture
	reqBody []byte
}

func (s *Server) newCall(r *http.Request, mode string) *call {
	c := &call{s: s, snap: s.st.Load(), start: s.now()}
	c.row = store.RequestRow{ID: llm.NewID(), TS: c.start.UTC().Format(store.TimeFormat), Mode: mode, Path: r.URL.Path}
	s.m.inflight.Inc()
	return c
}

// setRequestID puts the call's id in the response headers, under the
// names SDKs read and show in their errors: x-request-id (OpenAI) and
// request-id (Anthropic), besides the gateway's own.
func (c *call) setRequestID(w http.ResponseWriter) {
	h := w.Header()
	h.Set("X-Gateway-Request-Id", c.row.ID)
	h.Set("X-Request-Id", c.row.ID)
	h.Set("Request-Id", c.row.ID)
}

// usd formats dollars with cents, or in full below a cent ($0.001), so
// a tiny test budget does not read as $0.00.
func usd(v float64) string {
	if v > 0 && v < 0.01 {
		return strconv.FormatFloat(v, 'f', -1, 64)
	}
	return strconv.FormatFloat(v, 'f', 2, 64)
}

// rejection is a refusal before any upstream call.
type rejection struct {
	status     int
	typ        string
	message    string
	retryAfter time.Duration
	// final means trying again cannot help (a spent budget, a revoked key,
	// a model the key may not use): the client is told not to retry.
	final bool
}

func (e *rejection) Error() string { return e.message }

func reject(status int, typ, message string) *rejection {
	return &rejection{status: status, typ: typ, message: message}
}

// setHeaders sets the response headers a refusal carries. OpenAI's and
// Anthropic's SDKs both obey x-should-retry, which overrides their own
// rule of retrying every 429.
func (rj *rejection) setHeaders(w http.ResponseWriter) {
	setRetryAfter(w, rj.retryAfter)
	if rj.final {
		w.Header().Set("X-Should-Retry", "false")
	}
}

// authenticate finds out who is calling. A valid gateway key always runs as
// that key. On the tailnet listener with keyless access enabled, a missing,
// blank, or unrecognized key falls through to the Tailnet caller (ADR-0051)
// so SDKs and tools that require a placeholder API key work out of the box.
// The public listener always requires a valid key.
func (c *call) authenticate(r *http.Request, allowQuery bool) *rejection {
	c.row.App = appName(r.Header.Get("X-App-Name"))
	secret := keyFromRequest(r, allowQuery)
	if secret != "" {
		k, err := checkKey(c.snap, secret, c.start)
		if err == nil {
			c.useCaller(k)
			return nil
		}
		if !viaTailnet(r) || !c.snap.Tailnet.Keyless {
			c.s.m.rejected.WithLabelValues("auth").Inc()
			rj := reject(keyErrStatus(err), "authentication_error", err.Error())
			rj.final = true
			return rj
		}
	}
	if viaTailnet(r) {
		caller, client, err := c.s.tailnetCaller(r.Context(), c.snap, r.RemoteAddr)
		if err != nil {
			c.s.m.rejected.WithLabelValues("auth").Inc()
			status := http.StatusForbidden
			if errors.Is(err, errKeylessOff) {
				status = http.StatusUnauthorized
			}
			rj := reject(status, "authentication_error", err.Error())
			rj.final = true
			return rj
		}
		c.useCaller(caller)
		c.row.Client = client
		return nil
	}
	k, err := checkKey(c.snap, secret, c.start)
	if err != nil {
		c.s.m.rejected.WithLabelValues("auth").Inc()
		rj := reject(keyErrStatus(err), "authentication_error", err.Error())
		rj.final = true
		return rj
	}
	c.useCaller(k)
	return nil
}

// useCaller makes k the call's identity: its limits apply and its id goes
// in the request log.
func (c *call) useCaller(k *Caller) {
	c.key, c.row.KeyID = k, k.ID
	c.ks = c.s.meters.Get(k.ID)
}

// appName cleans the X-App-Name header for the request log: control
// characters out, spaces trimmed, at most 100 characters.
func appName(v string) string {
	v = strings.Map(func(r rune) rune {
		if unicode.IsControl(r) {
			return -1
		}
		return r
	}, v)
	v = strings.TrimSpace(v)
	if r := []rune(v); len(r) > 100 {
		v = strings.TrimSpace(string(r[:100]))
	}
	return v
}

// allows reports whether the key may use a model. A configured model and
// its provider/upstream name are the same model, and so is the bare
// upstream name a passthrough request carries: an allowlist may name any
// of them and it holds on every route.
func (c *call) allows(name string) bool {
	k := c.key
	if k.Models == nil {
		return true
	}
	for _, n := range sameModel(c.snap, name) {
		if k.Allows(n) {
			return true
		}
	}
	return false
}

// sameModel lists the names that refer to the same model as name.
func sameModel(s *Snapshot, name string) []string {
	names := []string{name}
	if m := s.Models[name]; m != nil {
		names = append(names, m.Provider.Name+"/"+m.Upstream, m.Upstream)
	}
	if p, up, ok := strings.Cut(name, "/"); ok && s.Providers[p] != nil && up != "" {
		names = append(names, up)
		if m := s.ModelForUpstream(p, up); m != nil {
			names = append(names, m.Name)
		}
	}
	return names
}

// notAllowed is the refusal for a model outside the key's allowlist. It
// lists what the key may use, so the fix is in the message.
func (c *call) notAllowed(name string) *rejection {
	allowed := slices.Sorted(maps.Keys(c.key.Models))
	msg := fmt.Sprintf("this key may not use %s; it may use: %s", name, strings.Join(allowed, ", "))
	if len(allowed) == 0 {
		msg = fmt.Sprintf("this key may not use %s; its allowlist is empty", name)
	}
	rj := reject(http.StatusForbidden, "permission_error", msg)
	rj.final = true
	return rj
}

// tooLarge is the refusal for a body over the key's limit.
func tooLarge(limit int64) *rejection {
	return reject(http.StatusRequestEntityTooLarge, "request_too_large",
		fmt.Sprintf("request body too large: the limit for this key is %s", humanBytes(limit)))
}

func humanBytes(n int64) string {
	switch {
	case n >= 1<<20 && n%(1<<20) == 0:
		return fmt.Sprintf("%d MiB", n>>20)
	case n >= 1<<20:
		return fmt.Sprintf("%.1f MiB", float64(n)/(1<<20))
	case n >= 1<<10:
		return fmt.Sprintf("%d KiB", n>>10)
	}
	return fmt.Sprintf("%d bytes", n)
}

// readBody reads the request body under the key's size limit and the
// gateway-wide limit on body bytes held in memory.
func (c *call) readBody(r *http.Request) ([]byte, *rejection) {
	limit := c.key.Limits.MaxBodyBytes
	if r.ContentLength > limit {
		c.s.m.rejected.WithLabelValues("body_size").Inc()
		return nil, tooLarge(limit)
	}
	b, err := io.ReadAll(http.MaxBytesReader(nil, r.Body, limit))
	if err != nil {
		var mbe *http.MaxBytesError
		if errors.As(err, &mbe) {
			c.s.m.rejected.WithLabelValues("body_size").Inc()
			return nil, tooLarge(limit)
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
	if k.BudgetUSD > 0 && nanoToUSD(ks.Spend.Load()) >= k.BudgetUSD {
		c.s.m.rejected.WithLabelValues("budget").Inc()
		y, m, _ := now.UTC().Date()
		reset := time.Date(y, m+1, 1, 0, 0, 0, 0, time.UTC)
		rj := reject(http.StatusTooManyRequests, "insufficient_quota", fmt.Sprintf(
			"monthly budget $%s used up; resets %s", usd(k.BudgetUSD), reset.Format("2006-01-02")))
		rj.final = true
		return rj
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
		est := estimateTokens(bodyLen, mt)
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
func (c *call) setUsage(u llm.Usage) { c.usage, c.usageSeen = u, true }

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
		s.m.ttft.WithLabelValues(c.metricRoute()).Observe(c.firstByte.Sub(c.start).Seconds())
	}
	u := c.usage
	if !c.usageSeen && (status == http.StatusOK || c.outEst > 0) {
		// Content was produced but the provider sent no counts (a cut
		// stream, or a server that does not report usage): estimate from
		// bytes, and mark the row as estimated.
		u = llm.Usage{Input: c.estInput, Output: c.outEst, Estimated: true}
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
			c.ks.Spend.Add(usdToNano(c.row.CostUSD))
		}
	}
	route := c.metricRoute()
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

// metricRoute is the route label for metrics. Labels must come from a small
// set, but c.row.Route can be any string a client sent: a configured name
// is kept, anything else becomes its provider's name, or "other".
func (c *call) metricRoute() string {
	r := c.row.Route
	switch {
	case c.snap.Routes[r] != nil:
		return r
	case c.model != nil && c.snap.Models[c.model.Name] == c.model:
		return c.model.Name
	case c.snap.Providers[c.row.Provider] != nil:
		return c.row.Provider
	}
	return "other"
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
	PricePlan      = "plan"       // a worker subscription plan: recorded as $0 (ADR-0054)
)

// cost prices one request. The sources are tried in order (ADR-0027):
// a cost the provider reported is what was actually billed, so it is the
// source of truth; a configured price is the owner's choice; a models.dev
// list price is the fallback.
func (s *Server) cost(provider, upstream string, m *Model, u llm.Usage) (float64, string) {
	if u.CostUSD > 0 {
		return u.CostUSD, PriceProvider
	}
	if m != nil && m.Provider != nil && m.Provider.Kind == llm.KindWorker {
		// An agent worker runs on a subscription plan (for example Google
		// AI Pro), not per-token API pricing. Tokens are still recorded.
		return 0, PricePlan
	}
	if m != nil && m.Price.IsSet() {
		// Cache prices the config left out come from the catalog.
		return usageCost(u, m.Price.Fill(s.prices.Lookup(provider, upstream))), PriceConfig
	}
	if p, ok := s.prices.Lookup(provider, upstream); ok {
		return usageCost(u, p), PriceModelsDev
	}
	return 0, PriceNone
}

// hasPrice reports whether a model would be priced without the provider's
// help: by the configuration or by the pricing catalog.
func (s *Server) hasPrice(provider, upstream string, m *Model) bool {
	if m != nil && m.Provider != nil && m.Provider.Kind == llm.KindWorker {
		return true // plan-priced, not unpriced by mistake
	}
	if m != nil && m.Price.IsSet() {
		return true
	}
	_, ok := s.prices.Lookup(provider, upstream)
	return ok
}
