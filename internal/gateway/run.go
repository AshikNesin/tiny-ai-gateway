package gateway

import (
	"context"
	"fmt"
	"net/http"
	"slices"
	"strings"
	"time"

	"github.com/ashiknesin/tiny-ai-gateway/internal/llm"
)

// tryFunc makes one upstream attempt against d. It must report the result
// to d's health. committed means bytes reached the client, after which the
// gateway can no longer retry.
type tryFunc func(ctx context.Context, d *Deployment, h *keyHealth) (committed bool, err *llm.UpstreamError)

// run is the retry and fallback loop (learn/07-reliability.md).
//
// It walks the chain of routes: the requested one, then its fallbacks.
// Inside a route it retries retryable failures on another deployment (or
// the same one if it is the only healthy one) with jittered backoff. It
// moves to the next route only for error classes the route lists in
// fallback_on. Nothing is retried after the first byte went to the client.
func (s *Server) run(ctx context.Context, c *call, chain []*Route, ok func(*Deployment) bool, try tryFunc) *llm.UpstreamError {
	tried := map[string]bool{}
	var last *llm.UpstreamError
	for ri, rt := range chain {
		if ri > 0 && (last == nil || !chain[0].FallbackOn[last.Class.String()]) {
			break
		}
		for n := 0; n < rt.MaxAttempts; n++ {
			if n > 0 && c.row.Attempts > 0 {
				t := time.NewTimer(backoff(n, rt.BackoffBase, rt.BackoffMax, last.RetryAfter))
				select {
				case <-ctx.Done():
					t.Stop()
					return canceled
				case <-t.C:
				}
			}
			now := s.now()
			d := s.health.pick(rt.Targets, tried, ok, now)
			if d == nil && n > 0 {
				d = s.health.pick(rt.Targets, nil, ok, now) // the only healthy one may be one already tried
			}
			if d == nil && len(rt.Targets) == 0 && rt.Problem != "" {
				// A disabled provider (its key cannot be read): say why. It
				// cannot work until the config changes, so it is final.
				name := strings.TrimPrefix(rt.Name, "passthrough:")
				msg := name + " is not available: " + rt.Problem
				if strings.HasPrefix(rt.Problem, name+" ") { // "openai is turned off ...": already says it
					msg = rt.Problem
				}
				last = &llm.UpstreamError{Status: http.StatusServiceUnavailable, Class: llm.ClassUnavailable,
					Message: msg, Final: true}
				if c.row.Provider == "" {
					c.row.Provider = strings.Join(rt.ProblemProviders, ",")
				}
				break
			}
			if d == nil && ok != nil && !anySupports(rt.Targets, ok) {
				// Not an outage: no deployment of this route can do what
				// was asked (images to a text-only model, for example).
				return &llm.UpstreamError{Status: http.StatusBadRequest, Class: llm.ClassBadRequest,
					Message: "no model behind " + rt.Name + " supports this request (images, tools or embeddings)"}
			}
			if d == nil {
				if last == nil || n == 0 {
					last = s.paused(rt, ok)
					if c.row.Provider == "" && len(rt.Targets) > 0 {
						c.row.Provider = rt.Targets[0].Model.Provider.Name
					}
				}
				break
			}
			tried[d.ID] = true
			c.row.Attempts++
			if c.row.Route == "" || ri > 0 {
				c.row.Route = rt.Name
			}
			committed, err := try(ctx, d, s.health.of(d.KeyID))
			outcome := "ok"
			if err != nil {
				outcome = err.Class.String()
			}
			s.m.attempts.WithLabelValues(c.row.Provider, outcome).Inc()
			if err == nil {
				return nil
			}
			if err.Class != llm.ClassBadRequest && err.Class != llm.ClassCanceled {
				s.lastErr.Store(d.Model.Provider.Name, err.Message)
			}
			last = err
			if committed || err.Class == llm.ClassCanceled || ctx.Err() != nil {
				return err
			}
			if !err.Class.Retryable() {
				break
			}
		}
	}
	return last
}

// paused is the error for a route whose every deployment is on a paused
// provider key (ADR-0043). It names the providers, the error that paused
// them, and when the first one is tried again, also as Retry-After.
func (s *Server) paused(rt *Route, ok func(*Deployment) bool) *llm.UpstreamError {
	now := s.now()
	wait := time.Duration(-1)
	var provs, errs []string
	for _, d := range rt.Targets {
		if ok != nil && !ok(d) {
			continue
		}
		st := s.health.of(d.KeyID).status(now)
		until := st.OpenUntil
		if st.CooldownUntil.After(until) {
			until = st.CooldownUntil
		}
		if w := until.Sub(now); wait < 0 || w < wait {
			wait = w
		}
		p := d.Model.Provider.Name
		if !slices.Contains(provs, p) {
			provs = append(provs, p)
			if v, ok := s.lastErr.Load(p); ok {
				errs = append(errs, p+": "+v.(string))
			}
		}
	}
	wait = max(wait, time.Second).Round(time.Second)
	msg := fmt.Sprintf("%s (provider %s) is paused after recent failures; it is tried again in %s",
		rt.Name, strings.Join(provs, ", "), wait)
	if len(errs) > 0 {
		msg += "; last error from " + strings.Join(errs, "; ")
	}
	return &llm.UpstreamError{Status: http.StatusServiceUnavailable, Class: llm.ClassUnavailable,
		Message: msg, RetryAfter: wait}
}

var canceled = &llm.UpstreamError{Status: 499, Class: llm.ClassCanceled, Message: "client closed request"}

func anySupports(targets []*Deployment, ok func(*Deployment) bool) bool {
	for _, d := range targets {
		if ok(d) {
			return true
		}
	}
	return false
}
