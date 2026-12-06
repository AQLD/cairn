package engine

import (
	"context"
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"errors"
	"fmt"
	"net"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/AQLD/cairn/internal/runtime"
)

// Preview links: a person opens what an agent built (a dev server, an app)
// from a link, without an API key. The engine reaches the port inside the
// workspace itself (runtime.Connector), so the app needs neither the
// workspace's network nor a port on the host, and one listening only on
// localhost works.
//
// A link carries a token the engine signed: the workspace, the port and
// when it expires. Anyone holding the link can open that one port until
// then; deleting the workspace ends it, and so does replacing the engine's
// preview key (preview.key in the data folder).

// ErrNotListening: nothing in the workspace listens on the port.
var ErrNotListening = runtime.ErrNotListening

const (
	// DefaultPreviewTTL is how long a preview link works when the caller
	// does not say.
	DefaultPreviewTTL = 8 * time.Hour
	// MaxPreviewTTL is the longest a preview link may work.
	MaxPreviewTTL = 7 * 24 * time.Hour
)

// Preview is a signed grant to open one port of one workspace.
type Preview struct {
	Workspace string    `json:"workspace"`
	Port      int       `json:"port"`
	Expires   time.Time `json:"expires"`
	Token     string    `json:"token"`
}

// CreatePreview signs a link to a port of a workspace, valid for ttl
// (DefaultPreviewTTL if 0). Nothing needs to listen on the port yet: the
// agent may hand out the link before its server is up.
func (e *Engine) CreatePreview(ctx context.Context, id string, port int, ttl time.Duration) (Preview, error) {
	if port < 1 || port > 65535 {
		return Preview{}, fmt.Errorf("%w: port must be 1-65535", ErrInvalid)
	}
	if ttl == 0 {
		ttl = DefaultPreviewTTL
	}
	if ttl < time.Minute || ttl > MaxPreviewTTL {
		return Preview{}, fmt.Errorf("%w: a preview link lasts from a minute to %s", ErrInvalid, MaxPreviewTTL)
	}
	if _, ok := e.cfg.Runtime.(runtime.Connector); !ok {
		return Preview{}, fmt.Errorf("%w: runtime %s cannot reach a workspace's ports", ErrUnsupported, e.cfg.Runtime.Name())
	}
	if _, err := e.liveWorkspace(ctx, id); err != nil {
		return Preview{}, err
	}
	key, err := e.previewKey()
	if err != nil {
		return Preview{}, err
	}
	exp := e.cfg.Now().Add(ttl).Truncate(time.Second)
	p := Preview{Workspace: id, Port: port, Expires: exp}
	payload := id + "|" + strconv.Itoa(port) + "|" + strconv.FormatInt(exp.Unix(), 10)
	p.Token = b64(payload) + "." + b64(string(sign(key, payload)))
	e.note(ctx, id, "preview_link", fmt.Sprintf("preview link to port %d, until %s", port, exp.UTC().Format(time.RFC3339)), nil,
		map[string]any{"port": port, "expires": exp.UTC().Format(time.RFC3339)})
	return p, nil
}

// CheckPreview returns the grant a token carries if the engine signed it and
// it has not expired.
func (e *Engine) CheckPreview(token string) (Preview, error) {
	bad := fmt.Errorf("%w: not a valid preview link", ErrUnauthorized)
	enc, mac, ok := strings.Cut(token, ".")
	if !ok {
		return Preview{}, bad
	}
	payload, err1 := unb64(enc)
	got, err2 := unb64(mac)
	if err1 != nil || err2 != nil {
		return Preview{}, bad
	}
	key, err := e.previewKey()
	if err != nil {
		return Preview{}, err
	}
	if !hmac.Equal([]byte(got), sign(key, payload)) {
		return Preview{}, bad
	}
	parts := strings.Split(payload, "|")
	if len(parts) != 3 {
		return Preview{}, bad
	}
	port, err1 := strconv.Atoi(parts[1])
	unix, err2 := strconv.ParseInt(parts[2], 10, 64)
	if err1 != nil || err2 != nil {
		return Preview{}, bad
	}
	p := Preview{Workspace: parts[0], Port: port, Expires: time.Unix(unix, 0), Token: token}
	if !e.cfg.Now().Before(p.Expires) {
		return Preview{}, fmt.Errorf("%w: this preview link expired at %s", ErrUnauthorized, p.Expires.UTC().Format(time.RFC3339))
	}
	return p, nil
}

// ErrUnauthorized: a credential (here, a preview link) is missing, wrong or
// expired.
var ErrUnauthorized = errors.New("unauthorized")

func sign(key []byte, payload string) []byte {
	m := hmac.New(sha256.New, key)
	m.Write([]byte("cairn-preview\x00" + payload))
	return m.Sum(nil)
}

func b64(s string) string { return base64.RawURLEncoding.EncodeToString([]byte(s)) }
func unb64(s string) (string, error) {
	b, err := base64.RawURLEncoding.DecodeString(s)
	return string(b), err
}

// previewKey is the engine's key for signing preview links, made on first
// use and kept in the data folder, so links survive a restart.
func (e *Engine) previewKey() ([]byte, error) {
	e.previewMu.Lock()
	defer e.previewMu.Unlock()
	if e.previewK != nil {
		return e.previewK, nil
	}
	path := filepath.Join(e.cfg.DataDir, "preview.key")
	if b, err := os.ReadFile(path); err == nil && len(b) == 32 {
		e.previewK = b
		return b, nil
	}
	key := make([]byte, 32)
	if _, err := rand.Read(key); err != nil {
		return nil, err
	}
	tmp := path + ".tmp"
	f, err := os.OpenFile(tmp, os.O_CREATE|os.O_TRUNC|os.O_WRONLY, 0o600)
	if err != nil {
		return nil, err
	}
	_, err = f.Write(key)
	if err == nil {
		err = fsync(f)
	}
	if cerr := f.Close(); err == nil {
		err = cerr
	}
	if err == nil {
		err = os.Rename(tmp, path)
	}
	if err != nil {
		os.Remove(tmp)
		return nil, err
	}
	e.previewK = key
	return key, nil
}

// DialPort opens a connection to a port inside a workspace, as a program in
// it would reach localhost:port. A paused workspace wakes. The connection
// counts as use (no idle pause while it carries traffic), and anything that
// needs the workspace alone (a full save, a pause, a resume, a delete)
// closes it rather than waiting for it.
func (e *Engine) DialPort(ctx context.Context, id string, port int) (net.Conn, error) {
	if port < 1 || port > 65535 {
		return nil, fmt.Errorf("%w: port must be 1-65535", ErrInvalid)
	}
	conn, ok := e.cfg.Runtime.(runtime.Connector)
	if !ok {
		return nil, fmt.Errorf("%w: runtime %s cannot reach a workspace's ports", ErrUnsupported, e.cfg.Runtime.Name())
	}
	l, w, err := e.useRunning(ctx, id)
	if err != nil {
		return nil, err
	}
	rc := &relayConn{e: e, id: id, l: l}
	unregister, err := l.relay(func() { rc.Close() }, e.cfg.MaxCommands)
	if err != nil {
		l.RUnlock()
		return nil, err
	}
	rc.unregister = unregister
	spec, err := e.runtimeSpec(w)
	if err == nil {
		rc.Conn, err = conn.Connect(ctx, spec, port)
	}
	if err != nil {
		rc.Close()
		return nil, err
	}
	return rc, nil
}

// relayConn is a connection into a workspace. Until closed it holds the
// workspace's lock shared, as a running command does.
type relayConn struct {
	net.Conn
	e          *Engine
	id         string
	l          *wsLock
	unregister func()
	once       sync.Once
	touched    time.Time
	mu         sync.Mutex
}

func (c *relayConn) use() {
	c.mu.Lock()
	defer c.mu.Unlock()
	if now := time.Now(); now.Sub(c.touched) > 5*time.Second {
		c.touched = now
		c.e.touch(c.id)
	}
}

func (c *relayConn) Read(p []byte) (int, error) {
	n, err := c.Conn.Read(p)
	if n > 0 {
		c.use()
	}
	return n, err
}

func (c *relayConn) Write(p []byte) (int, error) {
	c.use()
	return c.Conn.Write(p)
}

// CloseWrite passes a half-close on where the connection supports it.
func (c *relayConn) CloseWrite() error {
	if cw, ok := c.Conn.(interface{ CloseWrite() error }); ok {
		return cw.CloseWrite()
	}
	return nil
}

func (c *relayConn) Close() error {
	c.once.Do(func() {
		go func() {
			// the relay ends before the lock is let go: nothing may take the
			// workspace alone (a full save) while it still runs inside
			if c.Conn != nil {
				if s, ok := c.Conn.(interface{ Stop() }); ok {
					s.Stop()
				} else {
					c.Conn.Close()
				}
			}
			if c.unregister != nil {
				c.unregister()
			}
			c.e.touch(c.id)
			c.l.RUnlock()
		}()
	})
	return nil
}
