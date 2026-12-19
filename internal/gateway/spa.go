package gateway

// The admin UI is a single-page app (ADR-0024): one index.html and a folder
// of JavaScript and CSS, built from web/ and embedded into the binary. This
// handler serves it for every admin path the route table does not claim:
// real files as they are, any other path index.html, so the browser's own
// routes (/keys, /settings/limits) survive a reload.

import (
	"io/fs"
	"net/http"
	"path"
	"strings"
)

const uiNotBuilt = `<!doctype html><meta charset="utf-8"><title>tiny-ai-gateway</title>
<body style="font:14px system-ui;margin:4rem auto;max-width:36rem;line-height:1.5">
<h1 style="font-size:18px">The admin page is not built into this binary</h1>
<p>Run <code>make build</code> (it builds <code>web/</code>, then the Go binary), or
<code>make web-dev</code> for the live-reloading UI. The gateway and the admin API work regardless.</p>`

// uiCSP lets the page load only its own files. Inline styles are allowed:
// the UI's components set positions with style attributes.
const uiCSP = "default-src 'self'; style-src 'self' 'unsafe-inline'; img-src 'self' data:; frame-ancestors 'none'"

func spaHandler(dist fs.FS) http.Handler {
	index, indexErr := fs.ReadFile(dist, "index.html")
	files := http.FileServerFS(dist)
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodGet && r.Method != http.MethodHead {
			http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
			return
		}
		w.Header().Set("Content-Security-Policy", uiCSP)
		w.Header().Set("X-Content-Type-Options", "nosniff")
		name := strings.TrimPrefix(path.Clean(r.URL.Path), "/")
		if name != "" && name != "index.html" {
			if st, err := fs.Stat(dist, name); err == nil && !st.IsDir() {
				if strings.HasPrefix(name, "assets/") {
					// Vite names every file under assets/ by its content hash,
					// so a cached copy can never be stale.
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
			w.Write([]byte(uiNotBuilt))
			return
		}
		w.Write(index)
	})
}
