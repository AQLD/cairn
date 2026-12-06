package runtime

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"time"
)

// Connector is a runtime that can open a TCP connection to a port inside a
// workspace, reaching what a program there reaches at localhost (preview
// links). The connection needs neither the workspace's network nor a port
// on the host.
type Connector interface {
	Connect(ctx context.Context, spec Spec, port int) (net.Conn, error)
}

// ErrNotListening is returned by Connect when nothing in the workspace
// listens on the port.
var ErrNotListening = errors.New("nothing is listening on that port in the workspace")

// Connect dials the port on the host's loopback: host workspaces share the
// host's network.
func (*Host) Connect(ctx context.Context, _ Spec, port int) (net.Conn, error) {
	var d net.Dialer
	var err error
	for _, host := range []string{"127.0.0.1", "::1"} {
		var c net.Conn
		if c, err = d.DialContext(ctx, "tcp", net.JoinHostPort(host, strconv.Itoa(port))); err == nil {
			return c, nil
		}
	}
	return nil, fmt.Errorf("%w (port %d): %v", ErrNotListening, port, err)
}

// Connect runs `cairn-init connect PORT` in the sandbox, a relay from its
// stdio to the port on the sandbox's own loopback, and returns its stdio as
// the connection.
func (r *Runsc) Connect(ctx context.Context, spec Spec, port int) (net.Conn, error) {
	if st := r.status(ctx, spec); st != "running" {
		if err := r.heal(ctx, spec, "sandbox "+st); err != nil {
			return nil, err
		}
	}
	inR, inW, err := os.Pipe()
	if err != nil {
		return nil, err
	}
	outR, outW, err := os.Pipe()
	if err != nil {
		inR.Close()
		inW.Close()
		return nil, err
	}
	pidFile := filepath.Join(runDir(), fmt.Sprintf("connect-%s-%d.pid", spec.ID, time.Now().UnixNano()))
	args := []string{"exec", "--cwd", "/", "--internal-pid-file", pidFile, containerID(spec), initInSandbox, "connect", strconv.Itoa(port)}
	c := exec.Command(r.binaryFor(spec), append(r.flags(spec), args...)...)
	var stderr bytes.Buffer
	c.Stdin, c.Stdout, c.Stderr = inR, outW, &limitedWriter{w: &stderr, n: 4096}
	c.WaitDelay = 2 * time.Second
	if err := c.Start(); err != nil {
		inR.Close()
		inW.Close()
		outR.Close()
		outW.Close()
		os.Remove(pidFile)
		return nil, err
	}
	inR.Close() // the child holds its own copies
	outW.Close()
	pc := &pipeConn{r: outR, w: inW, port: port}
	pc.stop = func() {
		// the relay inside the sandbox first (it holds the program's side of
		// the connection), then the runsc client
		if data, err := os.ReadFile(pidFile); err == nil {
			if pid, err := strconv.Atoi(strings.TrimSpace(string(data))); err == nil {
				_ = r.killInSandbox(spec, pid)
			}
		}
		_ = c.Process.Kill()
		_ = c.Wait()
		os.Remove(pidFile)
	}

	// the relay's first byte says it reached the port
	ready := make(chan error, 1)
	go func() {
		var b [1]byte
		_, err := io.ReadFull(outR, b[:])
		ready <- err
	}()
	select {
	case err = <-ready:
	case <-ctx.Done():
		err = ctx.Err()
	}
	if err != nil {
		pc.Stop() // waits for the relay, so its stderr is complete
		msg := strings.TrimSpace(stderr.String())
		switch {
		case strings.Contains(msg, "nothing is listening"):
			return nil, fmt.Errorf("%w (port %d)", ErrNotListening, port)
		case strings.Contains(msg, "address already in use"):
			// a cairn-init from before preview links took "connect" for a
			// second process 1
			return nil, fmt.Errorf("%w: this workspace's init predates preview links (make a new workspace, or copy a save into one)", ErrUnsupported)
		}
		return nil, fmt.Errorf("connect to port %d: %v %s", port, err, msg)
	}
	return pc, nil
}

// pipeConn is a connection carried by a relay's stdin and stdout.
type pipeConn struct {
	r        *os.File // the relay's stdout
	w        *os.File // the relay's stdin
	port     int
	stop     func()
	stopOnce sync.Once
}

func (c *pipeConn) Read(p []byte) (int, error)  { return c.r.Read(p) }
func (c *pipeConn) Write(p []byte) (int, error) { return c.w.Write(p) }

// CloseWrite tells the program nothing more is coming (as a TCP half-close).
func (c *pipeConn) CloseWrite() error { return c.w.Close() }

// Close closes the connection; the relay is ended in the background
// (killing in the sandbox can take a while, and an HTTP client never waits).
func (c *pipeConn) Close() error {
	c.w.Close()
	c.r.Close()
	go c.Stop()
	return nil
}

// Stop closes the connection and returns once the relay has ended, inside
// the sandbox too.
func (c *pipeConn) Stop() {
	c.w.Close()
	c.r.Close()
	c.stopOnce.Do(func() {
		if c.stop != nil {
			c.stop()
		}
	})
}

func (c *pipeConn) LocalAddr() net.Addr  { return pipeAddr("cairn") }
func (c *pipeConn) RemoteAddr() net.Addr { return pipeAddr("workspace:" + strconv.Itoa(c.port)) }
func (c *pipeConn) SetDeadline(t time.Time) error {
	return errors.Join(c.r.SetReadDeadline(t), c.w.SetWriteDeadline(t))
}
func (c *pipeConn) SetReadDeadline(t time.Time) error  { return c.r.SetReadDeadline(t) }
func (c *pipeConn) SetWriteDeadline(t time.Time) error { return c.w.SetWriteDeadline(t) }

type pipeAddr string

func (a pipeAddr) Network() string { return "pipe" }
func (a pipeAddr) String() string  { return string(a) }

// limitedWriter keeps the first n bytes written to it and drops the rest.
type limitedWriter struct {
	mu sync.Mutex
	w  *bytes.Buffer
	n  int
}

func (l *limitedWriter) Write(p []byte) (int, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	if room := l.n - l.w.Len(); room > 0 {
		l.w.Write(p[:min(len(p), room)])
	}
	return len(p), nil
}
