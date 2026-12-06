package acceptance

import (
	"bufio"
	"context"
	"crypto/rand"
	"encoding/binary"
	"encoding/json"
	"fmt"
	"io"
	"math/big"
	"net"
	"net/http"
	"net/http/cookiejar"
	neturl "net/url"
	"strconv"
	"strings"
	"time"

	"github.com/AQLD/cairn/client"
)

// G19.4: preview links. A person opens a port inside a workspace from a
// link, with no API key.

// previewApp is a small web app (Python's standard library only): it
// answers with what it was sent, sets a cookie of its own, and echoes
// WebSocket messages, like a dev server's live reload.
const previewApp = `import base64, hashlib, http.server, json, os, socket, socketserver, sys
PORT, HOST = int(sys.argv[1]), sys.argv[2]
class H(http.server.BaseHTTPRequestHandler):
    protocol_version = 'HTTP/1.1'
    def reply(self, body, extra=()):
        b = body.encode()
        self.send_response(200)
        self.send_header('Content-Type', 'application/json')
        self.send_header('Content-Length', str(len(b)))
        for k, v in extra:
            self.send_header(k, v)
        self.end_headers()
        self.wfile.write(b)
    def info(self, body=''):
        return json.dumps({'method': self.command, 'path': self.path, 'host': self.headers.get('Host'),
            'cookie': self.headers.get('Cookie', ''), 'auth': self.headers.get('Authorization', ''),
            'body': body, 'pid': os.getpid()})
    def do_GET(self):
        if self.headers.get('Upgrade', '').lower() == 'websocket':
            return self.ws()
        if self.path == '/setcookie':
            return self.reply('{}', [('Set-Cookie', 'app=1; Path=/')])
        self.reply(self.info())
    def do_POST(self):
        n = int(self.headers.get('Content-Length', 0))
        self.reply(self.info(self.rfile.read(n).decode()))
    def ws(self):
        key = self.headers['Sec-WebSocket-Key'] + '258EAFA5-E914-47DA-95CA-C5AB0DC85B11'
        self.send_response(101)
        self.send_header('Upgrade', 'websocket')
        self.send_header('Connection', 'Upgrade')
        self.send_header('Sec-WebSocket-Accept', base64.b64encode(hashlib.sha1(key.encode()).digest()).decode())
        self.end_headers()
        self.wfile.flush()
        while True:
            h = self.rfile.read(2)
            if len(h) < 2:
                return
            op, n = h[0] & 15, h[1] & 127
            mask = self.rfile.read(4) if h[1] & 128 else bytes(4)
            data = bytes(b ^ mask[i % 4] for i, b in enumerate(self.rfile.read(n)))
            if op == 8:
                return
            out = b'echo:' + data
            self.wfile.write(bytes([0x80 | op, len(out)]) + out)
            self.wfile.flush()
    def log_message(self, *a):
        pass
class S(socketserver.ThreadingMixIn, http.server.HTTPServer):
    daemon_threads = True
    allow_reuse_address = True
    address_family = socket.AF_INET6 if ':' in HOST else socket.AF_INET
S((HOST, PORT), H).serve_forever()
`

// previewPort picks a port for a test app: host-runtime workspaces share the
// host's ports, so scenarios running at once must not pick the same one.
func previewPort() int {
	n, _ := rand.Int(rand.Reader, big.NewInt(20000))
	return 20000 + int(n.Int64())
}

// startApp starts previewApp in a workspace on host:port and waits until it
// listens.
func startApp(e *Env, ws string, port int, host string) {
	e.T.Helper()
	e.Write(ws, "preview_app.py", previewApp)
	e.Sh(ws, fmt.Sprintf("nohup python3 preview_app.py %d %s >preview_app.log 2>&1 &", port, host))
	family := "socket.AF_INET"
	if strings.Contains(host, ":") {
		family = "socket.AF_INET6"
	}
	out := e.Sh(ws, fmt.Sprintf(`for i in $(seq 50); do python3 -c "import socket; socket.socket(%s).connect(('%s', %d))" 2>/dev/null && echo up && exit 0; sleep 0.2; done; cat preview_app.log`, family, host, port))
	if !strings.Contains(out, "up") {
		e.T.Fatalf("the test app never listened on %s:%d: %s", host, port, out)
	}
}

// previewHTTP is a browser stand-in: it keeps cookies per host and reaches
// every preview host at the engine's address (*.localhost needs no DNS in
// a browser, but Go's resolver may not know it).
func previewHTTP(e *Env, follow bool) *http.Client {
	jar, _ := cookiejar.New(nil)
	c := &http.Client{Jar: jar, Timeout: 30 * time.Second, Transport: &http.Transport{DialContext: previewDialer(e)}}
	if !follow {
		c.CheckRedirect = func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }
	}
	return c
}

func previewDialer(e *Env) func(ctx context.Context, network, _ string) (net.Conn, error) {
	ep, _ := e.endpoint()
	u, err := neturl.Parse(ep)
	e.Must(err)
	return func(ctx context.Context, network, _ string) (net.Conn, error) {
		var d net.Dialer
		return d.DialContext(ctx, network, u.Host)
	}
}

// appSaw is what the test app reports about a request.
type appSaw struct {
	Method, Path, Host, Cookie, Auth, Body string
	PID                                    int
}

func readApp(e *Env) func(*http.Response, error) appSaw {
	return func(resp *http.Response, err error) appSaw { e.T.Helper(); return readAppResp(e, resp, err) }
}

func readAppResp(e *Env, resp *http.Response, err error) appSaw {
	e.T.Helper()
	e.Must(err)
	defer resp.Body.Close()
	b, _ := io.ReadAll(resp.Body)
	if resp.StatusCode != http.StatusOK {
		e.T.Fatalf("preview answered %d: %s", resp.StatusCode, b)
	}
	var s appSaw
	if err := json.Unmarshal(b, &s); err != nil {
		e.T.Fatalf("the app's answer: %v: %s", err, b)
	}
	return s
}

func status(e *Env) func(*http.Response, error) (int, string) {
	return func(resp *http.Response, err error) (int, string) { e.T.Helper(); return statusResp(e, resp, err) }
}

func statusResp(e *Env, resp *http.Response, err error) (int, string) {
	e.T.Helper()
	e.Must(err)
	defer resp.Body.Close()
	b, _ := io.ReadAll(resp.Body)
	return resp.StatusCode, string(b)
}

// at is the link's preview host with another path.
func at(link, path string) string {
	u, _ := neturl.Parse(link)
	u.RawQuery = ""
	ref, _ := neturl.Parse(path)
	return u.ResolveReference(ref).String()
}

// tokenOf is the token a link carries.
func tokenOf(link string) string {
	u, _ := neturl.Parse(link)
	return u.Query().Get("cairn_preview")
}

// withHost is link with its preview host's first label swapped for label's.
func withLabel(link, label string) string {
	u, _ := neturl.Parse(link)
	_, rest, _ := strings.Cut(u.Host, ".")
	u.Host = label + "." + rest
	return u.String()
}

func labelOf(link string) string {
	u, _ := neturl.Parse(link)
	l, _, _ := strings.Cut(u.Host, ".")
	return l
}

// previewWS opens a WebSocket through a preview (with its cookie, as a
// page loaded from it would), with a bare client: the frames are the test.
type previewWS struct {
	c net.Conn
	r *bufio.Reader
}

func openPreviewWS(e *Env, link string) *previewWS {
	e.T.Helper()
	u, _ := neturl.Parse(link)
	c, err := previewDialer(e)(e.Ctx, "tcp", "")
	e.Must(err)
	e.T.Cleanup(func() { c.Close() })
	fmt.Fprintf(c, "GET /live HTTP/1.1\r\nHost: %s\r\nUpgrade: websocket\r\nConnection: Upgrade\r\nSec-WebSocket-Key: dGhlIHNhbXBsZSBub25jZQ==\r\nSec-WebSocket-Version: 13\r\nCookie: cairn_preview=%s\r\n\r\n", u.Host, tokenOf(link))
	r := bufio.NewReader(c)
	resp, err := http.ReadResponse(r, nil)
	e.Must(err)
	if resp.StatusCode != http.StatusSwitchingProtocols {
		b, _ := io.ReadAll(resp.Body)
		e.T.Fatalf("WebSocket through the preview: %d %s", resp.StatusCode, b)
	}
	return &previewWS{c: c, r: r}
}

func (w *previewWS) send(msg string) error {
	frame := []byte{0x81, 0x80 | byte(len(msg)), 1, 2, 3, 4}
	for i := range len(msg) {
		frame = append(frame, msg[i]^frame[2+i%4])
	}
	_, err := w.c.Write(frame)
	return err
}

func (w *previewWS) recv(limit time.Duration) (string, error) {
	_ = w.c.SetReadDeadline(time.Now().Add(limit))
	var h [2]byte
	if _, err := io.ReadFull(w.r, h[:]); err != nil {
		return "", err
	}
	n := int(h[1] & 127)
	if n == 126 {
		var l [2]byte
		if _, err := io.ReadFull(w.r, l[:]); err != nil {
			return "", err
		}
		n = int(binary.BigEndian.Uint16(l[:]))
	}
	b := make([]byte, n)
	_, err := io.ReadFull(w.r, b)
	return string(b), err
}

func init() {
	register("G19.4.1", func(e *Env) {
		ws := e.Workspace("preview-app")
		port := previewPort()
		startApp(e, ws.ID, port, "127.0.0.1")
		p, err := e.C.CreatePreview(e.Ctx, ws.ID, port, 0)
		e.Must(err)
		u, _ := neturl.Parse(p.URL)
		if !strings.HasSuffix(u.Hostname(), ".localhost") || tokenOf(p.URL) == "" {
			e.T.Fatalf("a preview link is its own *.localhost host with a token: %s", p.URL)
		}
		if p.Port != port || p.Workspace != ws.ID || time.Until(p.Expires) < 7*time.Hour {
			e.T.Fatalf("link for %s port %d lasting the default 8h: %+v", ws.ID, port, p)
		}

		// the first visit trades the token for a cookie and drops it from the address
		first := at(p.URL, "/items/7?q=a+b") + "&cairn_preview=" + neturl.QueryEscape(tokenOf(p.URL))
		resp, err := previewHTTP(e, false).Get(first)
		e.Must(err)
		resp.Body.Close()
		Equal(e, "first visit", resp.StatusCode, http.StatusSeeOther)
		Equal(e, "where it sends the browser", resp.Header.Get("Location"), "/items/7?q=a+b")
		ck := resp.Header.Get("Set-Cookie")
		if !strings.HasPrefix(ck, "cairn_preview=") || !strings.Contains(ck, "HttpOnly") || !strings.Contains(ck, "SameSite=Lax") || strings.Contains(strings.ToLower(ck), "domain=") {
			e.T.Fatalf("the preview's cookie must be HttpOnly, SameSite=Lax and for its host only: %s", ck)
		}

		browser := previewHTTP(e, true)
		saw := readApp(e)(browser.Get(first))
		Equal(e, "path and query the app sees", saw.Path, "/items/7?q=a+b")
		Equal(e, "Host the app sees", saw.Host, "localhost:"+strconv.Itoa(port))
		if strings.Contains(saw.Cookie, "cairn_preview") || strings.Contains(saw.Path, "cairn_preview") {
			e.T.Fatalf("the preview's token reached the app: %+v", saw)
		}

		// request bodies, and the app's own cookies both ways
		saw = readApp(e)(browser.Post(at(p.URL, "/submit"), "application/x-www-form-urlencoded", strings.NewReader("hello=world")))
		Equal(e, "POST body", saw.Body, "hello=world")
		Equal(e, "method", saw.Method, "POST")
		readApp(e)(browser.Get(at(p.URL, "/setcookie")))
		saw = readApp(e)(browser.Get(at(p.URL, "/")))
		if !strings.Contains(saw.Cookie, "app=1") || strings.Contains(saw.Cookie, "cairn_preview") {
			e.T.Fatalf("the app's own cookie comes back; the preview's never reaches it: %q", saw.Cookie)
		}
		req, _ := http.NewRequest(http.MethodGet, at(p.URL, "/"), nil)
		req.Header.Set("Authorization", "Bearer someone-elses-key")
		saw = readApp(e)(browser.Do(req))
		Equal(e, "Authorization header the app sees", saw.Auth, "")

		// Node dev servers resolve localhost to ::1
		port6 := previewPort()
		startApp(e, ws.ID, port6, "::1")
		p6, err := e.C.CreatePreview(e.Ctx, ws.ID, port6, time.Hour)
		e.Must(err)
		saw = readApp(e)(previewHTTP(e, true).Get(p6.URL))
		Equal(e, "an app on ::1", saw.Host, "localhost:"+strconv.Itoa(port6))
	})

	register("G19.4.2", func(e *Env) {
		ws := e.Workspace("preview-only")
		other := e.Workspace("preview-other")
		port := previewPort()
		startApp(e, ws.ID, port, "127.0.0.1")
		p, err := e.C.CreatePreview(e.Ctx, ws.ID, port, time.Hour)
		e.Must(err)
		readApp(e)(previewHTTP(e, true).Get(p.URL)) // the link itself works

		refused := func(what, link string) {
			e.T.Helper()
			code, body := status(e)(previewHTTP(e, true).Get(link))
			if code != http.StatusUnauthorized {
				e.T.Fatalf("%s: want 401, got %d: %s", what, code, body)
			}
		}
		refused("no link", at(p.URL, "/"))
		tok := tokenOf(p.URL)
		forged := tok[:len(tok)-2] + map[bool]string{true: "AA", false: "BB"}[!strings.HasSuffix(tok, "AA")]
		refused("a forged token", at(p.URL, "/")+"?cairn_preview="+forged)
		otherPort := labelOf(p.URL)[:strings.LastIndex(labelOf(p.URL), "-")] + "-" + strconv.Itoa(port+1)
		refused("the link on another port's host", withLabel(p.URL, otherPort))
		otherWS := strings.Replace(other.ID, "_", "-", 1) + "-" + strconv.Itoa(port)
		refused("the link on another workspace's host", withLabel(p.URL, otherWS))

		// a cookie already handed out stops working when the link expires
		browser := previewHTTP(e, true)
		readApp(e)(browser.Get(p.URL))
		e.Clock.Advance(61 * time.Minute)
		code, body := status(e)(browser.Get(at(p.URL, "/")))
		Equal(e, "an expired link's cookie", code, http.StatusUnauthorized)
		if !strings.Contains(body, "expired") {
			e.T.Fatalf("an expired link says so: %s", body)
		}
		refused("an expired link", p.URL)

		// deleting the workspace ends its links
		p2, err := e.C.CreatePreview(e.Ctx, ws.ID, port, time.Hour)
		e.Must(err)
		e.Must(e.C.DeleteWorkspace(e.Ctx, ws.ID))
		code, _ = status(e)(previewHTTP(e, true).Get(p2.URL))
		Equal(e, "a deleted workspace's link", code, http.StatusNotFound)
	})

	register("G19.4.3", func(e *Env) {
		ws := e.Workspace("preview-ws")
		port := previewPort()
		startApp(e, ws.ID, port, "127.0.0.1")
		p, err := e.C.CreatePreview(e.Ctx, ws.ID, port, 0)
		e.Must(err)
		w := openPreviewWS(e, p.URL)
		for _, msg := range []string{"reload", "again"} {
			e.Must(w.send(msg))
			got, err := w.recv(10 * time.Second)
			e.Must(err)
			Equal(e, "WebSocket echo", got, "echo:"+msg)
		}
	})

	register("G19.4.4", func(e *Env) {
		ws, err := e.C.CreateWorkspace(e.Ctx, client.CreateWorkspace{Name: "preview-offline"}) // network off
		e.Must(err)
		port := previewPort()
		p, err := e.C.CreatePreview(e.Ctx, ws.ID, port, 0) // handed out before the app runs
		e.Must(err)
		browser := previewHTTP(e, true)
		code, body := status(e)(browser.Get(p.URL))
		Equal(e, "before the app listens", code, http.StatusBadGateway)
		if !strings.Contains(body, "Nothing is listening") || !strings.Contains(body, "port "+strconv.Itoa(port)) {
			e.T.Fatalf("the page names the port nothing listens on: %s", body)
		}
		startApp(e, ws.ID, port, "127.0.0.1")
		readApp(e)(browser.Get(at(p.URL, "/")))
		if got := e.Sh(ws.ID, `python3 -c "import socket; socket.create_connection(('1.1.1.1', 80), 3)" 2>&1 && echo reached || echo offline`); !strings.Contains(got, "offline") && e.Info.Capabilities.NetworkControl {
			e.T.Fatalf("the workspace's network should be off: %s", got)
		}
	})

	register("G19.4.5", func(e *Env) {
		ws := e.Workspace("preview-saves")
		port := previewPort()
		startApp(e, ws.ID, port, "127.0.0.1")
		p, err := e.C.CreatePreview(e.Ctx, ws.ID, port, 0)
		e.Must(err)
		browser := previewHTTP(e, true)
		pid := readApp(e)(browser.Get(p.URL)).PID

		held := func(what string, op func() error) {
			e.T.Helper()
			w := openPreviewWS(e, p.URL)
			e.Must(w.send("hi"))
			_, err := w.recv(10 * time.Second)
			e.Must(err)
			start := time.Now()
			if err := op(); err != nil {
				e.T.Fatalf("%s with a preview open: %v", what, err)
			}
			if d := time.Since(start); d > 8*time.Second {
				e.T.Fatalf("%s waited %s for an open preview", what, d.Round(time.Millisecond))
			}
			if _, err := w.recv(5 * time.Second); err == nil {
				e.T.Fatalf("%s: the preview's WebSocket should have been closed", what)
			}
		}
		held("a full save", func() error {
			_, err := e.C.SaveWith(e.Ctx, ws.ID, client.SaveOptions{Kind: client.FullSave, KeepRunning: true})
			return err
		})
		Equal(e, "the app after a full save", readApp(e)(browser.Get(at(p.URL, "/"))).PID, pid)
		held("a pause", func() error {
			_, err := e.C.PauseWorkspace(e.Ctx, ws.ID)
			return err
		})
		// the next preview request wakes it, and the same process answers
		Equal(e, "the app after a pause", readApp(e)(browser.Get(at(p.URL, "/"))).PID, pid)
	})

	register("G19.4.6", func(e *Env) {
		withAuth(e)
		url, _ := e.endpoint()
		reader, _ := keyClient(e, "dashboard", "read")
		ownA, err := e.C.CreateOwnKey(e.Ctx, "agent-a", "write")
		e.Must(err)
		a := client.New(url, ownA.Token)
		ownB, err := e.C.CreateOwnKey(e.Ctx, "agent-b", "write")
		e.Must(err)
		b := client.New(url, ownB.Token)
		wa, err := a.CreateWorkspace(e.Ctx, client.CreateWorkspace{Name: "a"})
		e.Must(err)
		_, err = reader.CreatePreview(e.Ctx, wa.ID, 3000, 0)
		e.ErrCode(err, "forbidden")
		_, err = b.CreatePreview(e.Ctx, wa.ID, 3000, 0)
		e.ErrCode(err, "not_found")
		p, err := a.CreatePreview(e.Ctx, wa.ID, 3000, 2*time.Hour)
		e.Must(err)

		evs, err := e.C.Events(e.Ctx, wa.ID, client.EventQuery{Kind: "preview_link"})
		e.Must(err)
		if len(evs) != 1 || evs[0].Key != ownA.ID || fmt.Sprint(evs[0].Data["port"]) != "3000" || evs[0].Data["expires"] == nil {
			e.T.Fatalf("one preview_link event by agent-a's key, with port and expiry: %+v", evs)
		}
		all, _ := json.Marshal(evs)
		if strings.Contains(string(all), tokenOf(p.URL)) {
			e.T.Fatal("the activity log holds the link's token")
		}
	})
}
