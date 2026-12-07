package server

import (
	"crypto/subtle"
	_ "embed"
	"encoding/json"
	"errors"
	"net"
	"net/http"
	"net/http/pprof"
	"strconv"
	"strings"
	"time"

	"github.com/prometheus/client_golang/prometheus/promhttp"

	"github.com/ashiknesin/tiny-ai-gateway/db"
	"github.com/ashiknesin/tiny-ai-gateway/internal/auth"
	"github.com/ashiknesin/tiny-ai-gateway/internal/limits"
	"github.com/ashiknesin/tiny-ai-gateway/internal/usage"
)

//go:embed admin.html
var adminHTML []byte

// AdminHandler is the private admin port's route table (ADR-0014).
func (s *Server) AdminHandler() http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("GET /health", s.handleHealth)
	mux.HandleFunc("GET /{$}", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		w.Header().Set("Content-Security-Policy", "default-src 'self'; script-src 'unsafe-inline'; style-src 'unsafe-inline'")
		w.Write(adminHTML)
	})
	mux.HandleFunc("GET /api/keys", s.adminListKeys)
	mux.HandleFunc("POST /api/keys", s.adminCreateKey)
	mux.HandleFunc("DELETE /api/keys/{id}", s.adminRevokeKey)
	mux.HandleFunc("GET /api/usage", s.adminUsage)
	mux.HandleFunc("GET /api/requests", s.adminRequests)
	mux.HandleFunc("GET /api/config", s.adminConfig)
	mux.HandleFunc("POST /api/reload", s.adminReload)
	s.adminConfigRoutes(mux)
	mux.Handle("GET /metrics", promhttp.HandlerFor(s.m.reg, promhttp.HandlerOpts{}))
	mux.HandleFunc("GET /debug/pprof/", pprof.Index)
	mux.HandleFunc("GET /debug/pprof/cmdline", pprof.Cmdline)
	mux.HandleFunc("GET /debug/pprof/profile", pprof.Profile)
	mux.HandleFunc("GET /debug/pprof/symbol", pprof.Symbol)
	mux.HandleFunc("GET /debug/pprof/trace", pprof.Trace)
	return s.adminAuth(mux)
}

// adminAuth requires the admin token. With no token configured, only
// loopback clients are allowed, so a mistakenly public admin port is not
// an open door. The page itself and /health need no token: the page asks
// for it and sends it with every API call.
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
func (s *Server) adminAuth(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/" || r.URL.Path == "/health" {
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
				writeJSON(w, http.StatusForbidden, map[string]string{"error": "set TINY_AIGW_ADMIN_TOKEN to use the admin API remotely"})
				return
			}
			if !loopbackHost(r.Host) {
				writeJSON(w, http.StatusForbidden, map[string]string{"error": "without TINY_AIGW_ADMIN_TOKEN the admin API answers only to localhost"})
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

type keyView struct {
	db.KeyRecord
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
		ks := s.lim.Get(k.ID)
		out = append(out, keyView{KeyRecord: k, SpendUSD: limits.NanoToUSD(ks.Spend.Load()), Inflight: ks.Inflight.Load()})
	}
	writeJSON(w, http.StatusOK, out)
}

// CreateKeyRequest is the body of POST /api/keys.
type CreateKeyRequest struct {
	Name           string   `json:"name"`
	Models         []string `json:"models"`
	RPM            *int64   `json:"rpm"`
	TPM            *int64   `json:"tpm"`
	MaxConcurrency *int64   `json:"max_concurrency"`
	MaxBodyBytes   *int64   `json:"max_body_bytes"`
	BudgetUSDMonth *float64 `json:"budget_usd_month"`
	ExpiresInDays  int      `json:"expires_in_days"`
}

// CreateKey makes a key and stores its hash. The full key is returned
// once and never again. Used by the admin API and the CLI.
func CreateKey(d *db.DB, in CreateKeyRequest) (string, db.KeyRecord, error) {
	if strings.TrimSpace(in.Name) == "" {
		return "", db.KeyRecord{}, errors.New("name is required")
	}
	full, id, hash := auth.Generate()
	rec := db.KeyRecord{ID: id, SecretHash: hash[:], Name: in.Name, Models: in.Models, RPM: in.RPM, TPM: in.TPM,
		MaxConcurrency: in.MaxConcurrency, MaxBodyBytes: in.MaxBodyBytes, BudgetUSDMonth: in.BudgetUSDMonth, CreatedAt: time.Now().UTC()}
	if in.ExpiresInDays > 0 {
		t := time.Now().UTC().AddDate(0, 0, in.ExpiresInDays)
		rec.ExpiresAt = &t
	}
	if err := d.CreateKey(rec); err != nil {
		return "", db.KeyRecord{}, err
	}
	return full, rec, nil
}

func (s *Server) adminCreateKey(w http.ResponseWriter, r *http.Request) {
	var in CreateKeyRequest
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 64<<10)).Decode(&in); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "invalid JSON"})
		return
	}
	full, rec, err := CreateKey(s.db, in)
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
	if errors.Is(err, db.ErrNotFound) {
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
	rows, err := s.db.RecentRequests(n, r.URL.Query().Get("key"))
	if err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]string{"error": err.Error()})
		return
	}
	writeJSON(w, http.StatusOK, rows)
}

// adminConfig shows the running config. Provider keys appear only as a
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
		ps = append(ps, prov{p.Name, p.Kind, p.BaseURL, len(p.Keys), p.AllowPrivate})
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
		"health": s.health.All(), "spend_month": usage.Month(s.now()),
		"usage_queue": map[string]int64{"queued": int64(s.rec.QueueLen()), "dropped": s.rec.Dropped(), "written": s.rec.Written()},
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
