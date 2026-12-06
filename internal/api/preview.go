package api

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"html"
	"net"
	"net/http"
	"net/http/httputil"
	"net/url"
	"strconv"
	"strings"
	"time"

	"github.com/AQLD/cairn/internal/engine"
)

// Preview links (engine/preview.go). Each preview is its own origin, a host
// named after the workspace and port (ws-0123abcd-3000.localhost), so one
// app's pages cannot read another's cookies or storage, or the API's. The
// engine answers those hosts itself and forwards to the port inside the
// workspace.
//
//	POST /v1/workspaces/{id}/previews   {"port": 3000, "ttl_seconds": 3600} → {"url", "expires", …}
//
// The link carries a signed token (?cairn_preview=…); the first visit trades
// it for a cookie on that host only and drops it from the address bar.

const (
	previewParam  = "cairn_preview"
	previewCookie = "cairn_preview"
)

// SetPreviewURL sets where preview links point: a URL whose host starts
// with "*.", the * standing for each preview's own name, such as
// https://*.preview.example.com (a wildcard DNS name and certificate that
// reach this engine). Empty: http://*.localhost on the port the API was
// called on, which browsers resolve to this machine with no DNS.
func (s *Server) SetPreviewURL(pattern string) error {
	if pattern == "" {
		s.previewBase = nil
		return nil
	}
	u, err := url.Parse(pattern)
	if err != nil || (u.Scheme != "http" && u.Scheme != "https") || !strings.HasPrefix(u.Host, "*.") || len(u.Host) < 3 {
		return fmt.Errorf("preview URL %q: want http(s)://*.DOMAIN[:PORT]", pattern)
	}
	s.previewBase = u
	return nil
}

// previewDomain is the domain preview hosts end in.
func (s *Server) previewDomain() string {
	if s.previewBase == nil {
		return "localhost"
	}
	return strings.TrimPrefix(s.previewBase.Hostname(), "*.")
}

// previewLabel names a preview's host: the workspace's ID ("_" is not
// allowed in host names) and the port.
func previewLabel(ws string, port int) string {
	return strings.ToLower(strings.Replace(ws, "_", "-", 1)) + "-" + strconv.Itoa(port)
}

// parsePreviewHost finds the workspace and port a request's host names, if
// it is a preview host.
func (s *Server) parsePreviewHost(host string) (ws string, port int, ok bool) {
	if h, _, err := net.SplitHostPort(host); err == nil {
		host = h
	}
	label, ok := strings.CutSuffix(strings.ToLower(host), "."+s.previewDomain())
	if !ok || strings.Contains(label, ".") {
		return "", 0, false
	}
	i := strings.LastIndex(label, "-")
	if i <= 0 {
		return "", 0, false
	}
	port, err := strconv.Atoi(label[i+1:])
	if err != nil || port < 1 || port > 65535 {
		return "", 0, false
	}
	prefix, rest, ok := strings.Cut(label[:i], "-")
	if !ok || prefix == "" || rest == "" {
		return "", 0, false
	}
	return prefix + "_" + rest, port, true
}

// previewURL is the link a person opens.
func (s *Server) previewURL(r *http.Request, p engine.Preview) string {
	u := url.URL{Path: "/", RawQuery: previewParam + "=" + url.QueryEscape(p.Token)}
	label := previewLabel(p.Workspace, p.Port)
	if s.previewBase != nil {
		u.Scheme = s.previewBase.Scheme
		u.Host = label + "." + s.previewDomain()
		if port := s.previewBase.Port(); port != "" {
			u.Host += ":" + port
		}
		return u.String()
	}
	u.Scheme = "http"
	if r.TLS != nil {
		u.Scheme = "https"
	}
	u.Host = label + ".localhost"
	if _, port, err := net.SplitHostPort(r.Host); err == nil {
		u.Host += ":" + port
	}
	return u.String()
}

func (s *Server) createPreview(w http.ResponseWriter, r *http.Request) {
	var req struct {
		Port       int `json:"port"`
		TTLSeconds int `json:"ttl_seconds"`
	}
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, maxJSONBody)).Decode(&req); err != nil {
		writeError(w, http.StatusBadRequest, "invalid_argument", "body must be JSON: "+err.Error())
		return
	}
	p, err := s.eng.CreatePreview(r.Context(), r.PathValue("id"), req.Port, time.Duration(req.TTLSeconds)*time.Second)
	if err != nil {
		s.fail(w, err)
		return
	}
	writeJSON(w, http.StatusCreated, map[string]any{
		"workspace": p.Workspace,
		"port":      p.Port,
		"expires":   p.Expires.UTC(),
		"url":       s.previewURL(r, p),
	})
}

// servePreview answers a request to a preview host.
func (s *Server) servePreview(w http.ResponseWriter, r *http.Request, ws string, port int) {
	token, fromQuery := r.URL.Query().Get(previewParam), true
	if token == "" {
		fromQuery = false
		if c, err := r.Cookie(previewCookie); err == nil {
			token = c.Value
		}
	}
	if token == "" {
		previewPage(w, http.StatusUnauthorized, "This preview needs its link", "Open the full preview link you were given (it carries a token). Links are made with <code>cairn preview</code>.")
		return
	}
	p, err := s.eng.CheckPreview(token)
	if err == nil && (p.Workspace != ws || p.Port != port) {
		err = errors.New("this link is for another preview")
	}
	if err != nil {
		previewPage(w, http.StatusUnauthorized, "This preview link does not work", html.EscapeString(err.Error())+". Ask for a new link.")
		return
	}
	if fromQuery {
		http.SetCookie(w, &http.Cookie{
			Name: previewCookie, Value: token, Path: "/", HttpOnly: true, Secure: r.TLS != nil || r.Header.Get("X-Forwarded-Proto") == "https",
			SameSite: http.SameSiteLaxMode, Expires: p.Expires, MaxAge: int(time.Until(p.Expires).Seconds()),
		})
		if r.Method == http.MethodGet || r.Method == http.MethodHead {
			// keep the token out of the address bar, history and Referer
			q := r.URL.Query()
			q.Del(previewParam)
			u := *r.URL
			u.RawQuery = q.Encode()
			http.Redirect(w, r, u.RequestURI(), http.StatusSeeOther)
			return
		}
	}
	s.previewProxy.ServeHTTP(w, r)
}

// newPreviewProxy forwards a preview host's requests to the port inside its
// workspace, through the engine (no network or host port needed).
func (s *Server) newPreviewProxy() *httputil.ReverseProxy {
	transport := &http.Transport{
		// the URL's host is the preview's label: connections are pooled per
		// workspace and port
		DialContext: func(ctx context.Context, _, addr string) (net.Conn, error) {
			host, _, _ := net.SplitHostPort(addr)
			ws, port, ok := s.parsePreviewHost(host + "." + s.previewDomain())
			if !ok {
				return nil, fmt.Errorf("bad preview address %q", addr)
			}
			return s.eng.DialPort(ctx, ws, port)
		},
		MaxIdleConnsPerHost: 8,
		IdleConnTimeout:     30 * time.Second,
		DisableCompression:  true, // pass the app's own encoding through
	}
	return &httputil.ReverseProxy{
		Transport: transport,
		Rewrite: func(pr *httputil.ProxyRequest) {
			ws, port, _ := s.parsePreviewHost(pr.In.Host)
			pr.SetXForwarded()
			pr.Out.URL.Scheme = "http"
			pr.Out.URL.Host = previewLabel(ws, port) + ":80"
			// as the app's own developer would open it: dev servers that
			// check the Host header (Vite) accept localhost
			pr.Out.Host = "localhost:" + strconv.Itoa(port)
			pr.Out.Header.Del("Authorization")
			stripCookie(pr.Out, previewCookie)
		},
		ErrorHandler: func(w http.ResponseWriter, r *http.Request, err error) {
			// r is the outgoing request: its URL's host is the preview's label
			label, _, _ := net.SplitHostPort(r.URL.Host)
			_, port, _ := s.parsePreviewHost(label + "." + s.previewDomain())
			switch {
			case errors.Is(err, engine.ErrNotListening):
				previewPage(w, http.StatusBadGateway, "Nothing is listening yet",
					fmt.Sprintf("Nothing in the workspace listens on port %d. Start the app (on localhost or any address) and reload.", port))
			case errors.Is(err, engine.ErrNotFound):
				previewPage(w, http.StatusNotFound, "This workspace is gone", "The workspace behind this preview was deleted.")
			case errors.Is(err, engine.ErrUnsupported):
				previewPage(w, http.StatusNotImplemented, "Previews are not available here", html.EscapeString(err.Error()))
			case errors.Is(err, engine.ErrBusy):
				w.Header().Set("Retry-After", "1")
				previewPage(w, http.StatusTooManyRequests, "Too many connections", html.EscapeString(err.Error()))
			case errors.Is(err, context.Canceled):
				// the browser went away
			default:
				s.log.Error("preview failed", "port", port, "err", err)
				previewPage(w, http.StatusBadGateway, "The preview could not be reached", html.EscapeString(err.Error()))
			}
		},
	}
}

// stripCookie removes one cookie from a request: the preview's token never
// reaches the app.
func stripCookie(r *http.Request, name string) {
	cookies := r.Cookies()
	r.Header.Del("Cookie")
	for _, c := range cookies {
		if c.Name != name {
			r.AddCookie(c)
		}
	}
}

func previewPage(w http.ResponseWriter, status int, title, body string) {
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	w.Header().Set("Cache-Control", "no-store")
	w.WriteHeader(status)
	fmt.Fprintf(w, `<!doctype html><meta charset="utf-8"><meta name="viewport" content="width=device-width"><title>%s</title>
<body style="font:16px/1.5 system-ui,sans-serif;max-width:36rem;margin:15vh auto;padding:0 1rem;color:#222"><h1 style="font-size:1.3rem">%s</h1><p>%s</p><p style="color:#888;font-size:.85rem">Cairn preview</p></body>`,
		html.EscapeString(title), html.EscapeString(title), body)
}
