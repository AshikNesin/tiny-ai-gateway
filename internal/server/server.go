// Package server is the gateway's HTTP layer: the data routes (unified API
// and passthrough) and, under /admin/, the admin API, UI, metrics and
// profiler, all on one port (ADR-0026). Handlers are methods on Server,
// dependencies injected via Options.
// See docs/DESIGN.md sections 4-6 and learn/01-http-and-proxies.md.
package server

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"net/http"
	"sync/atomic"
	"time"

	"github.com/ashiknesin/tiny-ai-gateway/db"
	"github.com/ashiknesin/tiny-ai-gateway/internal/limits"
	"github.com/ashiknesin/tiny-ai-gateway/internal/pricing"
	"github.com/ashiknesin/tiny-ai-gateway/internal/reliability"
	"github.com/ashiknesin/tiny-ai-gateway/internal/usage"
	"github.com/ashiknesin/tiny-ai-gateway/web"
)

// Options are the server's dependencies.
type Options struct {
	State      *State
	DB         *db.DB
	Limits     *limits.Registry
	Health     *reliability.Registry
	Recorder   *usage.Recorder
	Prices     *pricing.Catalog // list prices for unconfigured models; nil = the built-in table
	AdminToken string           // empty = admin API only from loopback
	Version    string
	UI         fs.FS // the built admin UI; nil = the one embedded from web/dist
	Now        func() time.Time
}

// Server handles every route.
type Server struct {
	st      *State
	db      *db.DB
	lim     *limits.Registry
	health  *reliability.Registry
	rec     *usage.Recorder
	prices  *pricing.Catalog
	budget  *reliability.Budget
	m       *metrics
	token   string
	version string
	ui      fs.FS
	now     func() time.Time

	inflightBody atomic.Int64 // bytes of request bodies held in memory
}

// New builds a Server.
func New(o Options) *Server {
	s := &Server{st: o.State, db: o.DB, lim: o.Limits, health: o.Health, rec: o.Recorder, prices: o.Prices,
		budget: reliability.NewBudget(), token: o.AdminToken, version: o.Version, ui: o.UI, now: o.Now}
	if s.ui == nil {
		s.ui = web.Dist()
	}
	if s.now == nil {
		s.now = time.Now
	}
	if s.health == nil {
		s.health = &reliability.Registry{}
	}
	if s.prices == nil {
		s.prices = pricing.NewCatalog()
	}
	s.m = newMetrics(s)
	return s
}

// Handler is the gateway's one route table (ADR-0026). Everything under
// /admin/ is the admin side: it is handed to adminHandler with the prefix
// cut off, so its routes read /api/keys, /metrics, /debug/pprof/.
func (s *Server) Handler() http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("GET /health", s.handleHealth)

	// The admin API, UI, metrics and profiler. "admin" is a reserved
	// provider name, so the passthrough pattern below never sees it.
	mux.Handle("/admin/", http.StripPrefix("/admin", s.adminHandler()))
	mux.Handle("GET /admin", http.RedirectHandler("/admin/", http.StatusMovedPermanently))
	mux.Handle("GET /{$}", http.RedirectHandler("/admin/", http.StatusFound))

	// Unified API: any provider behind it, in OpenAI's format or in
	// Anthropic's (ADR-0019).
	mux.HandleFunc("POST /v1/chat/completions", s.handleChat)
	mux.HandleFunc("POST /v1/messages", s.handleMessages)
	mux.HandleFunc("POST /v1/embeddings", s.handleEmbeddings)
	mux.HandleFunc("GET /v1/models", s.handleModels)
	// Anything else under /v1/ (a GET to /v1/messages, /v1/responses) would
	// otherwise reach the passthrough pattern as a provider named "v1".
	mux.HandleFunc("/v1/{path...}", s.handleUnknownUnified)

	// Passthrough: the provider's own API, with the key swapped. The first
	// path segment names the provider: /anthropic/v1/messages,
	// /openai/v1/chat/completions, /openrouter/api/v1/..., /groq/... The
	// /v1/ patterns above are more specific, so /v1/... never lands here.
	mux.HandleFunc("/{provider}/{path...}", s.handlePassthrough)
	return mux
}

func (s *Server) handleHealth(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Content-Type", "application/json")
	io.WriteString(w, `{"status":"ok"}`)
}

// unifiedRoutes is what the unified API serves, for the error that names it.
var unifiedRoutes = map[string]string{
	"chat/completions": http.MethodPost, "messages": http.MethodPost,
	"embeddings": http.MethodPost, "models": http.MethodGet,
}

// handleUnknownUnified answers a request under /v1/ that no unified route
// takes: the right path with the wrong method gets 405, anything else 404
// with the list of routes and the passthrough that may serve it.
func (s *Server) handleUnknownUnified(w http.ResponseWriter, r *http.Request) {
	path := r.PathValue("path")
	if method, ok := unifiedRoutes[path]; ok {
		w.Header().Set("Allow", method)
		writeOpenAIError(w, http.StatusMethodNotAllowed, "invalid_request_error",
			fmt.Sprintf("%s /v1/%s is not supported; use %s", r.Method, path, method))
		return
	}
	writeOpenAIError(w, http.StatusNotFound, "not_found_error", fmt.Sprintf(
		"the gateway has no /v1/%s; its unified routes are POST /v1/chat/completions, POST /v1/messages, "+
			"POST /v1/embeddings and GET /v1/models. For another endpoint of a provider's API, use its "+
			"passthrough prefix, e.g. /openai/v1/%s", path, path))
}

func writeJSON(w http.ResponseWriter, status int, v any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	json.NewEncoder(w).Encode(v)
}

var errBodyTooLarge = errors.New("request body too large")
