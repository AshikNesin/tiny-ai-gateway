// Package gateway is everything between a client and a provider: the
// configuration (stored in SQLite, compiled into an immutable Snapshot),
// who is calling (a gateway key, or the built-in Tailnet caller), limits
// and budgets, routing with retries and fallbacks, provider key health,
// the request log, and the HTTP handlers: the unified API, passthrough,
// and the admin API and UI under /backstage/, all on one port (ADR-0026, ADR-0052).
// Wire formats live in package llm, SQL in package store.
// See docs/DESIGN.md and learn/01-http-and-proxies.md.
package gateway

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"io/fs"
	"log/slog"
	"net/http"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/ashiknesin/tiny-ai-gateway/internal/llm"
	"github.com/ashiknesin/tiny-ai-gateway/internal/pricing"
	"github.com/ashiknesin/tiny-ai-gateway/internal/store"
	"github.com/ashiknesin/tiny-ai-gateway/web"
)

// Options are the server's dependencies.
type Options struct {
	DB *store.DB
	// ConfigFile is a YAML file imported into an empty database on first
	// start, then never read again. "" or a missing file: nothing imported.
	ConfigFile string
	// Log gets one JSON line per request (the request log row); nil, none.
	Log io.Writer
	// Prices are list prices for models with no configured price; nil
	// means the table built into the binary.
	Prices     *pricing.Catalog
	AdminToken string // empty: the admin API answers only on localhost
	Version    string
	UI         fs.FS // the built admin UI; nil, the one embedded from web/dist
	// Tailnet is the embedded tailnet node (ADR-0044), or nil when the
	// gateway runs without one.
	Tailnet Tailnet
	// TailnetForced: the node was turned on by flag or environment, so the
	// Settings toggle cannot turn it off.
	TailnetForced bool
	// TailnetExitNodeForced overrides settings.tailnet.exit_node when
	// non-empty (set via TINY_AIGW_TAILSCALE_EXIT_NODE or -tailscale-exit-node).
	TailnetExitNodeForced string
	Now                   func() time.Time

	flushEvery time.Duration // tests: how often the request log is written
}

// Server is the whole gateway behind its one route table: the live
// configuration, per-caller meters, provider key health and the usage
// recorder. Handlers are its methods.
type Server struct {
	st      *State
	db      *store.DB
	meters  *meters
	health  health
	rec     *Recorder
	prices  *pricing.Catalog
	m       *metrics
	token   string
	version string
	ui      fs.FS
	now     func() time.Time

	tailnet               Tailnet
	tailnetForced         bool
	tailnetExitNodeForced string
	pool                  *clientPool
	outbound              *outboundRouter
	workers               *workerRegistry
	whois                 whoisCache

	inflightBody atomic.Int64 // bytes of request bodies held in memory
	models       modelCache   // providers' model lists, for /v1/models
	lastErr      sync.Map     // provider name -> its last error, for the "paused" message
}

// New loads the configuration and this month's spend from the database
// (importing o.ConfigFile into an empty one) and builds the server. It
// fails on a stored configuration that does not build.
func New(o Options) (*Server, error) {
	s := &Server{
		db: o.DB, prices: o.Prices, token: o.AdminToken, version: o.Version, ui: o.UI, now: o.Now,
		tailnet: o.Tailnet, tailnetForced: o.TailnetForced,
		tailnetExitNodeForced: strings.TrimSpace(o.TailnetExitNodeForced),
		meters:                newMeters(),
	}
	if s.ui == nil {
		s.ui = web.Dist()
	}
	if s.now == nil {
		s.now = time.Now
	}
	s.meters.Now = s.now
	if s.prices == nil {
		s.prices = pricing.NewCatalog()
	}
	s.outbound = newOutboundRouter(s)
	s.workers = newWorkerRegistry(s.now)
	s.pool = newClientPoolWith(s.outbound.WrapDialer)
	s.pool.worker = &workerTransport{reg: s.workers}
	if hook, ok := s.tailnet.(routeChangeHook); ok {
		hook.SetOnRouteChange(func() {
			s.outbound.onTailnetRouteChange()
			s.pool.CloseIdleConnections()
		})
	}
	st, err := newState(o.ConfigFile, o.DB, s.pool)
	if err != nil {
		return nil, err
	}
	s.st = st
	s.rec = NewRecorder(RecorderOptions{DB: o.DB, Meters: s.meters, Log: o.Log, Interval: o.flushEvery})
	if err := s.rec.LoadSpend(month(s.now())); err != nil {
		return nil, err
	}
	s.m = newMetrics(s)
	return s, nil
}

// Run does the background work until ctx is done: the tailnet node (if
// on), the request log writer, noticing config and key changes made by the
// CLI, pruning old rows. It
// returns once the queued request log rows are written, so cancel ctx only
// after the HTTP server has stopped taking requests.
func (s *Server) Run(ctx context.Context) {
	s.applyTailnet() // after New, so the node's handler is ready by now
	go s.watch(ctx)
	go s.workers.run(ctx)
	go s.prune(ctx)
	s.rec.Run(ctx)
}

// Snapshot is the configuration requests use now.
func (s *Server) Snapshot() *Snapshot { return s.st.Load() }

// Config is the stored configuration (what config export prints).
func (s *Server) Config() *File { return s.st.File() }

// Reload rereads the configuration and keys from the database.
func (s *Server) Reload() error {
	err := s.st.Reload()
	s.applyTailnet()
	return err
}

// watch polls the database every second, so a key revoked or a model
// changed by the CLI takes effect within about a second.
func (s *Server) watch(ctx context.Context) {
	t := time.NewTicker(time.Second)
	defer t.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-t.C:
		}
		if s.st.poll() {
			s.applyTailnet()
		}
	}
}

// prune deletes request rows and stored bodies older than their retention
// periods, hourly, so a short body retention (a day) holds to the hour.
func (s *Server) prune(ctx context.Context) {
	t := time.NewTicker(time.Hour)
	defer t.Stop()
	for {
		def := s.st.Load().Defaults
		if rows, bodies, err := s.db.Prune(s.now(), def.RetentionDays, def.BodyRetentionDays); err != nil {
			slog.Error("prune old requests", "err", err)
		} else if rows+bodies > 0 {
			slog.Info("pruned old requests", "rows", rows, "bodies", bodies)
		}
		select {
		case <-ctx.Done():
			return
		case <-t.C:
		}
	}
}

// Handler is the gateway's one route table (ADR-0026, ADR-0052). Everything
// under /backstage/ is the admin side: it is handed to adminHandler with the
// prefix cut off, so its routes read /api/keys, /metrics, /debug/pprof/.
func (s *Server) Handler() http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("GET /health", s.handleHealth)

	// The admin API, UI, metrics and profiler. "backstage" is a reserved
	// provider name, so the passthrough pattern below never sees it.
	mux.Handle("/backstage/", http.StripPrefix("/backstage", s.adminHandler()))
	mux.Handle("GET /backstage", http.RedirectHandler("/backstage/", http.StatusMovedPermanently))
	mux.Handle("GET /{$}", http.RedirectHandler("/backstage/", http.StatusFound))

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
		w.Write(llm.MessagesErrorBody(http.StatusNotFound, "not_found_error", msg, ""))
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
		w.Write(llm.MessagesErrorBody(http.StatusNotFound, "not_found_error", fmt.Sprintf(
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
		w.Write(llm.MessagesErrorBody(http.StatusNotFound, "not_found_error", msg, ""))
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
