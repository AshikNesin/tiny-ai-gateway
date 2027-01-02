package gateway

// The admin UI is a single-page app (ADR-0024): one index.html and a folder
// of JavaScript and CSS, built from web/ and embedded into the binary. The
// handler that serves it comes from groot-go (groot/core/spa, ADR-0049): real
// files as they are, any other path index.html, so the browser's own routes
// (/keys, /settings/limits) survive a reload. This file keeps what is the
// gateway's own: the page shown when the UI is not built, and the CSP.

import (
	"io/fs"
	"net/http"

	"github.com/ashiknesin/tiny-ai-gateway/groot/core/spa"
)

const uiNotBuilt = `<!doctype html><meta charset="utf-8"><title>tiny-ai-gateway</title>
<body style="font:14px system-ui;margin:4rem auto;max-width:36rem;line-height:1.5">
<h1 style="font-size:18px">The admin page is not built into this binary</h1>
<p>Run <code>make build</code> (it builds <code>web/</code>, then the Go binary), or
<code>make web-dev</code> for the live-reloading UI. The gateway and the admin API work regardless.</p>`

// uiCSP lets the page load its own files and, by the owner's decision
// (ADR-0058), the Quickfix feedback widget from rocket.ashiknesin.com. Inline
// styles are allowed: the UI's components set positions with style attributes.
// blob: lets the widget preview images picked in the browser.
const uiCSP = "default-src 'self'; script-src 'self' https://rocket.ashiknesin.com; style-src 'self' 'unsafe-inline'; img-src 'self' data: blob:; connect-src 'self' https://rocket.ashiknesin.com; frame-ancestors 'none'"

func spaHandler(dist fs.FS) http.Handler {
	return spa.Handler(dist, spa.Options{NotBuiltHTML: uiNotBuilt, CSP: uiCSP})
}
