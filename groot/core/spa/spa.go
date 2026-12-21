// Package spa serves a built single-page app (Vite's dist/ folder, usually
// embedded with go:embed) for every path the route table does not claim:
// real files as they are, any other path index.html, so the browser's own
// routes (/todos, /settings/theme) survive a reload.
package spa

import (
	"html"
	"io/fs"
	"net/http"
	"path"
	"strings"
)

// Options configure Handler. The zero value works.
type Options struct {
	// Name is the app's name, shown on the "UI not built" page.
	Name string
	// NotBuiltHTML replaces the default page shown when dist has no
	// index.html (a `go build` without building the UI first).
	NotBuiltHTML string
	// CSP, when set, is sent as the Content-Security-Policy of every
	// response. DefaultCSP suits a Vite build of the groot UI kit.
	CSP string
}

// DefaultCSP lets the page load only its own files. Inline styles are
// allowed: the UI kit's components set positions with style attributes.
// It does not suit the groot jobs dashboard: console-feed bundles
// regenerator-runtime, which calls Function() at load and stops the app
// under this policy. groot itself sends no CSP; neither does the template.
const DefaultCSP = "default-src 'self'; style-src 'self' 'unsafe-inline'; img-src 'self' data:; frame-ancestors 'none'"

// Handler serves dist as a single-page app.
func Handler(dist fs.FS, o Options) http.Handler {
	index, indexErr := fs.ReadFile(dist, "index.html")
	notBuilt := o.NotBuiltHTML
	if notBuilt == "" {
		notBuilt = defaultNotBuilt(o.Name)
	}
	files := http.FileServerFS(dist)
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodGet && r.Method != http.MethodHead {
			w.Header().Set("Allow", "GET, HEAD")
			http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
			return
		}
		if o.CSP != "" {
			w.Header().Set("Content-Security-Policy", o.CSP)
		}
		w.Header().Set("X-Content-Type-Options", "nosniff")
		name := strings.TrimPrefix(path.Clean(r.URL.Path), "/")
		if name != "" && name != "." && name != "index.html" {
			if st, err := fs.Stat(dist, name); err == nil && !st.IsDir() {
				if strings.HasPrefix(name, "assets/") {
					// Vite names every file under assets/ by its content
					// hash, so a cached copy can never be stale.
					w.Header().Set("Cache-Control", "public, max-age=31536000, immutable")
				} else {
					w.Header().Set("Cache-Control", "no-cache")
				}
				files.ServeHTTP(w, r)
				return
			}
			if strings.HasPrefix(name, "assets/") {
				// A tab still running an old build asks for a chunk that no
				// longer exists: 404, not the HTML page.
				http.NotFound(w, r)
				return
			}
		}
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		w.Header().Set("Cache-Control", "no-cache")
		if indexErr != nil {
			_, _ = w.Write([]byte(notBuilt))
			return
		}
		_, _ = w.Write(index)
	})
}

func defaultNotBuilt(name string) string {
	if name == "" {
		name = "app"
	}
	n := html.EscapeString(name)
	return `<!doctype html><meta charset="utf-8"><title>` + n + `</title>
<body style="font:14px system-ui;margin:4rem auto;max-width:36rem;line-height:1.5">
<h1 style="font-size:18px">The UI is not built into this binary</h1>
<p>Run <code>make build</code> (it builds <code>web/</code>, then the Go binary), or
<code>make dev</code> for the live-reloading UI. The API works regardless.</p>`
}
