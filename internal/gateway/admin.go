package gateway

import (
	"cmp"
	"crypto/subtle"
	"encoding/json"
	"errors"
	"net"
	"net/http"
	"net/http/pprof"
	"strconv"
	"strings"
	"time"

	"github.com/prometheus/client_golang/prometheus/promhttp"

	"github.com/ashiknesin/tiny-ai-gateway/internal/store"
)

// adminHandler is the admin side's route table, served under /backstage/
// (ADR-0026, ADR-0052). Handler strips the /backstage prefix before it gets here.
func (s *Server) adminHandler() http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("GET /health", s.handleHealth)
	mux.HandleFunc("GET /api/keys", s.adminListKeys)
	mux.HandleFunc("POST /api/keys", s.adminCreateKey)
	mux.HandleFunc("DELETE /api/keys/{id}", s.adminRevokeKey)
	mux.HandleFunc("PATCH /api/keys/{id}", s.adminUpdateKey)
	mux.HandleFunc("PUT /api/keys/{id}", s.adminEditKey)
	mux.HandleFunc("GET /api/usage", s.adminUsage)
	mux.HandleFunc("GET /api/requests", s.adminRequests)
	mux.HandleFunc("GET /api/requests/{id}/body", s.adminRequestBody)
	mux.HandleFunc("GET /api/config", s.adminConfig)
	mux.HandleFunc("POST /api/reload", s.adminReload)
	mux.HandleFunc("GET /api/tailnet", s.adminTailnet)
	mux.HandleFunc("PUT /api/tailnet", s.adminPutTailnet)
	s.adminConfigRoutes(mux)
	s.workerRoutes(mux)
	mux.Handle("GET /metrics", promhttp.HandlerFor(s.m.reg, promhttp.HandlerOpts{}))
	mux.HandleFunc("GET /debug/pprof/", pprof.Index)
	mux.HandleFunc("GET /debug/pprof/cmdline", pprof.Cmdline)
	mux.HandleFunc("GET /debug/pprof/profile", pprof.Profile)
	mux.HandleFunc("GET /debug/pprof/symbol", pprof.Symbol)
	mux.HandleFunc("GET /debug/pprof/trace", pprof.Trace)
	// Everything else is the admin UI (ADR-0024).
	mux.Handle("/", spaHandler(s.ui))
	return s.adminAuth(mux)
}

// adminAuth requires the admin token. With no token configured, only
// requests from this machine itself are allowed, so a gateway on the
// internet without a token is not an open door. Only the API, /metrics and
// /debug/ are guarded: the UI's
// files and /health hold nothing secret, and the UI asks for the token and
// sends it with every API call.
//
// Two more checks stop a web page in the operator's own browser from using
// the API (learn/12-security.md):
//
//   - A change (any method but GET) must be sent as JSON. A page on
//     another site can post a form to 127.0.0.1, but cannot set this
//     Content-Type without the browser first asking permission (a CORS
//     preflight), which this server never grants.
//   - Without a token, the Host header must name this machine. That stops
//     DNS rebinding: a hostile domain that re-points itself at 127.0.0.1
//     still sends its own name as the Host.
//   - Without a token, a request that a reverse proxy forwarded is refused,
//     even though it arrives from loopback: it came from someone else.
func (s *Server) adminAuth(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if !guarded(r.URL.Path) {
			next.ServeHTTP(w, r)
			return
		}
		if r.Method != http.MethodGet && r.Method != http.MethodHead &&
			!strings.HasPrefix(r.Header.Get("Content-Type"), "application/json") {
			writeJSON(w, http.StatusUnsupportedMediaType, map[string]string{"error": "send changes as application/json"})
			return
		}
		if s.token == "" {
			host, _, _ := net.SplitHostPort(r.RemoteAddr)
			if ip := net.ParseIP(host); ip == nil || !ip.IsLoopback() {
				writeJSON(w, http.StatusForbidden, map[string]string{"error": "the admin page answers only on the gateway's own machine: open it via localhost there, " +
					"or set TINY_AIGW_ADMIN_TOKEN on the gateway to sign in from anywhere"})
				return
			}
			if !loopbackHost(r.Host) || forwarded(r) {
				_, port, _ := net.SplitHostPort(r.Host)
				writeJSON(w, http.StatusForbidden, map[string]string{"error": "without TINY_AIGW_ADMIN_TOKEN the admin page answers only on localhost: " +
					"open it via http://localhost:" + cmp.Or(port, "PORT") + "/backstage/, or set TINY_AIGW_ADMIN_TOKEN on the gateway to sign in from anywhere"})
				return
			}
			next.ServeHTTP(w, r)
			return
		}
		got, _ := strings.CutPrefix(r.Header.Get("Authorization"), "Bearer ")
		if subtle.ConstantTimeCompare([]byte(got), []byte(s.token)) != 1 {
			writeJSON(w, http.StatusUnauthorized, map[string]string{"error": "admin token required"})
			return
		}
		next.ServeHTTP(w, r)
	})
}

// forwarded reports whether a reverse proxy passed the request on. A proxy
// on the same machine connects from loopback, so the address alone would
// let the whole internet through it.
func forwarded(r *http.Request) bool {
	for _, h := range []string{"Forwarded", "X-Forwarded-For", "X-Forwarded-Host", "X-Real-Ip"} {
		if r.Header.Get(h) != "" {
			return true
		}
	}
	return false
}

// guarded reports whether an admin path (after /backstage) needs the admin token.
func guarded(p string) bool {
	if strings.HasPrefix(p, "/workers/") {
		return false // worker tokens guard these routes themselves (ADR-0054)
	}
	return strings.HasPrefix(p, "/api/") || p == "/metrics" || strings.HasPrefix(p, "/debug/")
}

type keyView struct {
	store.KeyRecord
	SpendUSD float64 `json:"spend_usd_month"`
	Inflight int64   `json:"inflight"`
}

func (s *Server) adminListKeys(w http.ResponseWriter, r *http.Request) {
	keys, err := s.db.ListKeys()
	if err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]string{"error": err.Error()})
		return
	}
	out := make([]keyView, 0, len(keys))
	for _, k := range keys {
		ks := s.meters.Get(k.ID)
		out = append(out, keyView{KeyRecord: k, SpendUSD: nanoToUSD(ks.Spend.Load()), Inflight: ks.Inflight.Load()})
	}
	writeJSON(w, http.StatusOK, out)
}

func (s *Server) adminCreateKey(w http.ResponseWriter, r *http.Request) {
	var in KeyCreate
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 64<<10)).Decode(&in); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "invalid JSON"})
		return
	}
	full, rec, err := CreateKey(s.db, s.st.Load(), in)
	if err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": err.Error()})
		return
	}
	s.st.ReloadKeys() // usable immediately, not after the next poll
	writeJSON(w, http.StatusCreated, map[string]any{"key": full, "record": rec,
		"note": "store this key now: it cannot be shown again"})
}

func (s *Server) adminRevokeKey(w http.ResponseWriter, r *http.Request) {
	err := s.db.RevokeKey(r.PathValue("id"))
	if errors.Is(err, store.ErrAlreadyRevoked) {
		writeJSON(w, http.StatusOK, map[string]string{"status": "already revoked"})
		return
	}
	if errors.Is(err, store.ErrNotFound) {
		writeJSON(w, http.StatusNotFound, map[string]string{"error": "no such key"})
		return
	}
	if err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]string{"error": err.Error()})
		return
	}
	s.st.ReloadKeys()
	writeJSON(w, http.StatusOK, map[string]string{"status": "revoked"})
}

// adminEditKey is PUT /api/keys/{id}: a new name, allowlist, rate limits
// or budget for an existing key, keeping its secret, so a mistake in any
// of them does not mean handing every app a new key.
func (s *Server) adminEditKey(w http.ResponseWriter, r *http.Request) {
	var in KeyUpdate
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 64<<10)).Decode(&in); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "invalid JSON"})
		return
	}
	err := UpdateKey(s.db, s.st.Load(), r.PathValue("id"), in)
	if errors.Is(err, store.ErrNotFound) {
		writeJSON(w, http.StatusNotFound, map[string]string{"error": "no such key"})
		return
	}
	if err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": err.Error()})
		return
	}
	s.st.ReloadKeys()
	writeJSON(w, http.StatusOK, map[string]string{"status": "saved"})
}

// adminUpdateKey turns body storage on or off (ADR-0028).
func (s *Server) adminUpdateKey(w http.ResponseWriter, r *http.Request) {
	var in struct {
		LogBodies *bool `json:"log_bodies"`
	}
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 64<<10)).Decode(&in); err != nil || in.LogBodies == nil {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": `send {"log_bodies": true} or false`})
		return
	}
	err := s.db.SetLogBodies(r.PathValue("id"), *in.LogBodies)
	if errors.Is(err, store.ErrNotFound) {
		writeJSON(w, http.StatusNotFound, map[string]string{"error": "no such key"})
		return
	}
	if err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]string{"error": err.Error()})
		return
	}
	s.st.ReloadKeys() // takes effect on the next request, not after the next poll
	writeJSON(w, http.StatusOK, map[string]bool{"log_bodies": *in.LogBodies})
}

// parseSince accepts "24h", "7d" or "30m".
func parseSince(v string) (time.Duration, error) {
	if v == "" {
		return 24 * time.Hour, nil
	}
	if d, ok := strings.CutSuffix(v, "d"); ok {
		n, err := strconv.Atoi(d)
		return time.Duration(n) * 24 * time.Hour, err
	}
	return time.ParseDuration(v)
}

func (s *Server) adminUsage(w http.ResponseWriter, r *http.Request) {
	since, err := parseSince(r.URL.Query().Get("since"))
	if err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "since must look like 24h or 7d"})
		return
	}
	group := r.URL.Query().Get("group")
	if group == "" {
		group = "model"
	}
	rows, err := s.db.UsageSummary(s.now().Add(-since), group)
	if err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": err.Error()})
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"since": since.String(), "group": group, "rows": rows})
}

func (s *Server) adminRequests(w http.ResponseWriter, r *http.Request) {
	n, _ := strconv.Atoi(r.URL.Query().Get("limit"))
	if n <= 0 || n > 1000 {
		n = 100
	}
	// since is optional here: without it, the newest n of all time.
	var from time.Time
	if v := r.URL.Query().Get("since"); v != "" {
		d, err := parseSince(v)
		if err != nil || d <= 0 {
			writeJSON(w, http.StatusBadRequest, map[string]string{"error": "since must look like 15m, 24h or 7d"})
			return
		}
		from = s.now().Add(-d)
	}
	q := r.URL.Query()
	rows, err := s.db.RecentRequests(n, store.RequestFilter{Key: q.Get("key"), App: q.Get("app"), Client: q.Get("client"), Since: from})
	if err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]string{"error": err.Error()})
		return
	}
	writeJSON(w, http.StatusOK, rows)
}

// adminRequestBody returns the stored bodies of one request, for a key
// that stores them (ADR-0028).
func (s *Server) adminRequestBody(w http.ResponseWriter, r *http.Request) {
	b, err := s.db.RequestBody(r.PathValue("id"))
	if errors.Is(err, store.ErrNotFound) {
		writeJSON(w, http.StatusNotFound, map[string]string{"error": "no body stored for this request: its key does not store bodies, or they were pruned"})
		return
	}
	if err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]string{"error": err.Error()})
		return
	}
	writeJSON(w, http.StatusOK, b)
}

// adminConfig shows the running configuration. Provider keys appear only as a
// count; secrets never leave the process.
func (s *Server) adminConfig(w http.ResponseWriter, r *http.Request) {
	snap := s.st.Load()
	type prov struct {
		Name, Kind, BaseURL string
		Keys                int
		AllowPrivate        bool
	}
	type model struct {
		Name, Provider, Upstream string
		Tools, Vision, Reasoning bool
		InputPerMTok             float64
		OutputPerMTok            float64
	}
	type route struct {
		Name        string
		Targets     map[string]int
		Fallback    []string
		MaxAttempts int
	}
	var ps []prov
	for _, p := range snap.Providers {
		// A provider with no key (a local server) runs on one empty key;
		// count only real ones, as the Providers page does.
		n := 0
		for _, k := range p.Keys {
			if !k.Secret.IsZero() {
				n++
			}
		}
		ps = append(ps, prov{p.Name, p.Kind, p.BaseURL, n, p.AllowPrivate})
	}
	var ms []model
	for _, n := range snap.ModelNames {
		m := snap.Models[n]
		ms = append(ms, model{m.Name, m.Provider.Name, m.Upstream, m.Caps.Tools, m.Caps.Vision, m.Caps.Reasoning, m.Price.Input, m.Price.Output})
	}
	var rs []route
	for _, n := range snap.RouteNames {
		rt := snap.Routes[n]
		t := map[string]int{}
		for _, d := range rt.Targets {
			t[d.ID] = d.Weight
		}
		rs = append(rs, route{rt.Name, t, rt.Fallback, rt.MaxAttempts})
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"version": s.version, "loaded_at": snap.BuiltAt, "providers": ps, "models": ms, "routes": rs,
		"health": s.health.all(s.now()), "spend_month": month(s.now()),
		"usage_queue": map[string]int64{"queued": int64(s.rec.QueueLen()), "dropped": s.rec.Dropped(), "written": s.rec.Written(),
			"bodies_dropped": s.rec.BodyDropped()},
	})
}

func (s *Server) adminReload(w http.ResponseWriter, r *http.Request) {
	if err := s.st.Reload(); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": err.Error()})
		return
	}
	writeJSON(w, http.StatusOK, map[string]string{"status": "reloaded"})
}

// loopbackHost reports whether a Host header names this machine:
// localhost or a loopback address, with or without a port.
func loopbackHost(h string) bool {
	if host, _, err := net.SplitHostPort(h); err == nil {
		h = host
	}
	h = strings.Trim(h, "[]")
	if strings.EqualFold(h, "localhost") {
		return true
	}
	ip := net.ParseIP(h)
	return ip != nil && ip.IsLoopback()
}
