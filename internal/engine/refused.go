package engine

import (
	"context"
	"errors"
	"fmt"
	"sync"
	"time"
)

// Refused connections are on record: a security team wants to see what an
// agent tried to reach, not only what it reached. The allow-list's DNS
// forwarder reports names it refused (every protocol asks for a name first),
// and the proxy reports hosts it turned away. A connection straight to an
// address no allowed name led to is dropped by the firewall without a
// record (docs/compatibility.md).

// refusedEvery is how often the same workspace's refusal of the same host is
// recorded: resolvers retry and ask for IPv4 and IPv6 separately.
const refusedEvery = time.Minute

type refusals struct {
	mu   sync.Mutex
	last map[string]time.Time // workspace + host -> last recorded
}

// noteRefused records that a workspace was refused host (via "dns" or
// "proxy"), at most once per refusedEvery for the same host.
func (e *Engine) noteRefused(ws, user, host, via string) {
	key := ws + " " + host
	now := e.cfg.Now()
	e.refused.mu.Lock()
	if e.refused.last == nil {
		e.refused.last = map[string]time.Time{}
	}
	if t, ok := e.refused.last[key]; ok && now.Sub(t) < refusedEvery {
		e.refused.mu.Unlock()
		return
	}
	e.refused.last[key] = now
	for k, t := range e.refused.last { // keep the map small
		if now.Sub(t) > refusedEvery {
			delete(e.refused.last, k)
		}
	}
	e.refused.mu.Unlock()
	data := map[string]any{"host": host, "via": via}
	if user != "" {
		data["user"] = user
	}
	e.note(e.asOwner(context.Background(), ws), ws, "egress_refused", fmt.Sprintf("%s refused: not on the allow-list", host), errors.New("not on the allow-list"), data)
}
