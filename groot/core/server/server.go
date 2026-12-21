// Package server is groot's createApp in Go: the one http.Handler every
// groot-go app serves, built in this order:
//
//	Wrap (request logging from groot/core/logger, …)
//	CORS: the app's own origin and CORS_ALLOWED_ORIGINS, with credentials;
//	      OpenCORSPaths answer any origin without credentials
//	body limit on /api/* (BodyLimitBytes, default 1 MiB), except
//	      LargeBodyPaths, whose routes set their own
//	GET /health  {status, timestamp}       200, or 503 not_ready / shutting_down
//	GET /ready   {ready: true}             200, or 503 {ready: false, reason}
//	Routes: the app's and groot's routes, on an api.Router at /api/v1
//	/api/*  no route: 404 NOT_FOUND "Cannot GET /api/…"
//	Fallback (the SPA) for everything else
package server

import (
	"net/http"
	"slices"
	"strings"
	"sync/atomic"
	"time"

	"github.com/ashiknesin/tiny-ai-gateway/groot/core/api"
	"github.com/ashiknesin/tiny-ai-gateway/groot/core/config"
)

// Options build the app.
type Options struct {
	Env config.Env
	// Routes mounts the app's routes on rt (prefix /api/v1) and, for
	// routes outside it (/mcp, /.well-known), on rt.Mux().
	Routes func(rt *api.Router)
	// Readiness returns a reason while the app is not ready, "" once it is.
	Readiness func() string
	// BodyLimitBytes caps /api/* request bodies (default 1 MiB).
	BodyLimitBytes int64
	// LargeBodyPaths skip the body limit: exact paths, or a prefix ending
	// in "*". Uploads declare their own limit.
	LargeBodyPaths []string
	// OpenCORSPaths answer Access-Control-Allow-Origin: * without
	// credentials: exact paths, or a prefix ending in "*".
	OpenCORSPaths []string
	// Fallback serves every path no route matched outside /api/ (the SPA).
	Fallback http.Handler
	// Wrap wraps the whole handler, outermost first (request logging).
	Wrap []func(http.Handler) http.Handler
	// Now is the clock for /health's timestamp.
	Now func() time.Time
}

// App is the built handler plus its shutdown switch.
type App struct {
	http.Handler
	shuttingDown atomic.Bool
}

// MarkShuttingDown flips /health and /ready to 503 so load balancers
// drain traffic before the process exits.
func (a *App) MarkShuttingDown() { a.shuttingDown.Store(true) }

// New builds the app.
func New(o Options) *App {
	if o.Now == nil {
		o.Now = time.Now
	}
	if o.BodyLimitBytes == 0 {
		o.BodyLimitBytes = api.MaxBodyBytes
	}
	a := &App{}
	mux := http.NewServeMux()

	probe := func() (int, string, string) {
		if a.shuttingDown.Load() {
			return http.StatusServiceUnavailable, "shutting_down", ""
		}
		if o.Readiness != nil {
			if reason := o.Readiness(); reason != "" {
				return http.StatusServiceUnavailable, "not_ready", reason
			}
		}
		return http.StatusOK, "ok", ""
	}
	mux.HandleFunc("GET /health", func(w http.ResponseWriter, r *http.Request) {
		status, s, reason := probe()
		body := map[string]any{"status": s, "timestamp": o.Now().UTC().Format("2006-01-02T15:04:05.000Z")}
		if reason != "" {
			body["reason"] = reason
		}
		writeJSON(w, status, body)
	})
	mux.HandleFunc("GET /ready", func(w http.ResponseWriter, r *http.Request) {
		status, s, reason := probe()
		if status == http.StatusOK {
			writeJSON(w, status, map[string]any{"ready": true})
			return
		}
		if reason == "" {
			reason = s
		}
		writeJSON(w, status, map[string]any{"ready": false, "reason": reason})
	})

	if o.Routes != nil {
		o.Routes(api.NewRouter(mux).Group("/api/v1"))
	}
	mux.Handle("/api/", api.Handle(func(w http.ResponseWriter, r *http.Request) error {
		return api.NotFound("Cannot " + r.Method + " " + r.URL.Path)
	}))
	if o.Fallback != nil {
		mux.Handle("/", o.Fallback)
	} else {
		mux.Handle("/", http.NotFoundHandler())
	}

	var h http.Handler = mux
	h = bodyLimit(h, o.BodyLimitBytes, o.LargeBodyPaths)
	h = cors(h, o.Env, o.OpenCORSPaths)
	h = api.Recoverer(h)
	for i := len(o.Wrap) - 1; i >= 0; i-- {
		h = o.Wrap[i](h)
	}
	a.Handler = h
	return a
}

func writeJSON(w http.ResponseWriter, status int, v any) {
	// The probes answer bare JSON, as groot's do: load balancers read them.
	api.Raw(w, status, v)
}

// MatchPath reports whether path is one of paths (exact, or "prefix*").
func MatchPath(paths []string, path string) bool {
	return slices.ContainsFunc(paths, func(p string) bool {
		if strings.HasSuffix(p, "*") {
			return strings.HasPrefix(path, strings.TrimSuffix(p, "*"))
		}
		return p == path
	})
}

func bodyLimit(next http.Handler, limit int64, skip []string) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if strings.HasPrefix(r.URL.Path, "/api/") && !MatchPath(skip, r.URL.Path) {
			if r.ContentLength > limit {
				api.WriteError(w, r, api.NewError(http.StatusRequestEntityTooLarge, api.CodePayloadTooLarge, "Request body too large"))
				return
			}
			r.Body = http.MaxBytesReader(w, r.Body, limit)
		}
		next.ServeHTTP(w, r)
	})
}

// cors allows the app's own origin and CORS_ALLOWED_ORIGINS with
// credentials. With no allow-list only the app's own origin is allowed:
// reflecting whichever origin asked would let any site make credentialed
// requests.
func cors(next http.Handler, env config.Env, open []string) http.Handler {
	allowed := func(origin string) bool {
		return origin != "" && (origin == strings.TrimSuffix(env.Origin, "/") || slices.Contains(env.CORSOrigins, origin))
	}
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		origin := r.Header.Get("Origin")
		h := w.Header()
		preflight := r.Method == http.MethodOptions && r.Header.Get("Access-Control-Request-Method") != ""
		switch {
		case MatchPath(open, r.URL.Path):
			h.Set("Access-Control-Allow-Origin", "*")
		case allowed(origin):
			h.Set("Access-Control-Allow-Origin", origin)
			h.Set("Access-Control-Allow-Credentials", "true")
			h.Add("Vary", "Origin")
		default:
			if origin != "" {
				h.Add("Vary", "Origin")
			}
			if preflight {
				w.WriteHeader(http.StatusNoContent)
				return
			}
			next.ServeHTTP(w, r)
			return
		}
		if preflight {
			h.Set("Access-Control-Allow-Methods", "GET,HEAD,PUT,POST,DELETE,PATCH")
			if req := r.Header.Get("Access-Control-Request-Headers"); req != "" {
				h.Set("Access-Control-Allow-Headers", req)
				h.Add("Vary", "Access-Control-Request-Headers")
			}
			w.WriteHeader(http.StatusNoContent)
			return
		}
		next.ServeHTTP(w, r)
	})
}
