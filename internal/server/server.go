// Package server is the gateway's HTTP layer: the data routes (unified API
// and passthrough) and, under /admin/, the admin API, UI, metrics and
// profiler, all on one port (ADR-0026). Handlers are methods on Server,
// dependencies injected via Options.
// See docs/DESIGN.md sections 4-6 and learn/01-http-and-proxies.md.
package server

import (
	"encoding/json"
	"fmt"
	"io"
	"io/fs"
	"net/http"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/ashiknesin/tiny-ai-gateway/db"
	"github.com/ashiknesin/tiny-ai-gateway/internal/edge"
	"github.com/ashiknesin/tiny-ai-gateway/internal/limits"
	"github.com/ashiknesin/tiny-ai-gateway/internal/pricing"
	"github.com/ashiknesin/tiny-ai-gateway/internal/reliability"
	"github.com/ashiknesin/tiny-ai-gateway/internal/tailnet"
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
	// Tailnet asks tailscaled who sent a keyless request (ADR-0043). Nil
	// = keyless access stays off whatever the settings say.
	Tailnet *tailnet.Client
	Version string
	UI      fs.FS // the built admin UI; nil = the one embedded from web/dist
	Now     func() time.Time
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
	tailnet *tailnet.Client
	version string
	ui      fs.FS
	now     func() time.Time

	inflightBody atomic.Int64 // bytes of request bodies held in memory
	models       modelCache   // providers' model lists, for /v1/models
	lastErr      sync.Map     // provider name -> its last error, for the "paused" message
}

// New builds a Server.
func New(o Options) *Server {
	s := &Server{st: o.State, db: o.DB, lim: o.Limits, health: o.Health, rec: o.Recorder, prices: o.Prices,
		budget: reliability.NewBudget(), token: o.AdminToken, tailnet: o.Tailnet, version: o.Version, ui: o.UI, now: o.Now}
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
	mux.HandleFunc("POST /v1/messages/count_tokens", s.handleCountTokens)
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
	mux.HandleFunc("/{name}", s.handleNotFound) // one segment: never a provider's API
	return mux
}

// missingV1 are first path segments that mean a client left /v1 out of
// its base URL: POST /chat/completions instead of /v1/chat/completions.
var missingV1 = map[string]bool{"chat": true, "completions": true, "messages": true,
	"embeddings": true, "models": true, "responses": true}

// didYouMeanV1 answers a request whose path lacks /v1, if that is what
// happened, and reports whether it did.
func didYouMeanV1(w http.ResponseWriter, r *http.Request) bool {
	first, _, _ := strings.Cut(strings.TrimPrefix(r.URL.Path, "/"), "/")
	if !missingV1[first] {
		return false
	}
	msg := fmt.Sprintf("no route %s; did you mean /v1%s? Set your SDK's base URL to http://%s/v1 (OpenAI SDKs) "+
		"or http://%s (Anthropic SDKs)", r.URL.Path, r.URL.Path, r.Host, r.Host)
	if first == "messages" {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusNotFound)
		w.Write(edge.MessagesErrorBody(http.StatusNotFound, "not_found_error", msg, ""))
		return true
	}
	writeOpenAIError(w, http.StatusNotFound, "not_found_error", msg)
	return true
}

// handleNotFound answers a one-segment path such as /models.
func (s *Server) handleNotFound(w http.ResponseWriter, r *http.Request) {
	if !didYouMeanV1(w, r) {
		writeOpenAIError(w, http.StatusNotFound, "not_found_error", "no route "+r.URL.Path+
			"; the unified API is under /v1/, a provider's own API under /{provider}/")
	}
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
	if doubledV1(w, r, path) {
		return
	}
	if strings.HasPrefix(path, "messages/") {
		// Anthropic's other Messages endpoints (batches, ...): answered in
		// Anthropic's shape, since an Anthropic SDK sent it.
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusNotFound)
		w.Write(edge.MessagesErrorBody(http.StatusNotFound, "not_found_error", fmt.Sprintf(
			"the gateway has no /v1/%s; for Anthropic's own API use the passthrough prefix: /anthropic/v1/%s", path, path), ""))
		return
	}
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

// doubledV1 answers /v1/v1/...: an SDK that adds /v1 itself (Anthropic's,
// Claude Code) was given a base URL that already ends in /v1. It reports
// whether it answered.
func doubledV1(w http.ResponseWriter, r *http.Request, rest string) bool {
	if !strings.HasPrefix(rest, "v1/") {
		return false
	}
	msg := fmt.Sprintf("no route %s: the path has /v1 twice; remove /v1 from the end of your base URL "+
		"(Anthropic SDKs and Claude Code add it themselves)", r.URL.Path)
	if strings.HasPrefix(rest, "v1/messages") {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusNotFound)
		w.Write(edge.MessagesErrorBody(http.StatusNotFound, "not_found_error", msg, ""))
		return true
	}
	writeOpenAIError(w, http.StatusNotFound, "not_found_error", msg)
	return true
}

func writeJSON(w http.ResponseWriter, status int, v any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	json.NewEncoder(w).Encode(v)
}
