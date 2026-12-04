package api

import (
	"embed"
	"net/http"
)

// The audit page: a read-only view of GET /v1/audit for people. The page and
// its script hold no data and are served without a token; the page asks for
// an admin token and reads the audit with it, so who may see what is still
// decided by /v1/audit.
//
//go:embed auditpage/audit.html auditpage/audit.js
var auditPage embed.FS

// auditPagePaths are served without authentication: static files, no data.
var auditPagePaths = map[string]string{
	"/audit":    "auditpage/audit.html",
	"/audit.js": "auditpage/audit.js",
}

func (s *Server) servePage(w http.ResponseWriter, r *http.Request) {
	name, ok := auditPagePaths[r.URL.Path]
	if !ok {
		http.NotFound(w, r)
		return
	}
	b, err := auditPage.ReadFile(name)
	if err != nil {
		http.NotFound(w, r)
		return
	}
	h := w.Header()
	// Only this engine's own script and API; never framed by another site.
	h.Set("Content-Security-Policy", "default-src 'none'; script-src 'self'; style-src 'unsafe-inline'; connect-src 'self'; frame-ancestors 'none'; base-uri 'none'; form-action 'none'")
	h.Set("X-Content-Type-Options", "nosniff")
	h.Set("Referrer-Policy", "no-referrer")
	h.Set("Cache-Control", "no-cache")
	if r.URL.Path == "/audit.js" {
		h.Set("Content-Type", "text/javascript; charset=utf-8")
	} else {
		h.Set("Content-Type", "text/html; charset=utf-8")
	}
	_, _ = w.Write(b)
}
