package engine

import (
	"context"
	"fmt"
	goruntime "runtime"
	"sync"
	"time"
)

// DefaultExclusiveWait is how long a full save or a resume waits for running
// commands to finish before answering conflict.
const DefaultExclusiveWait = 10 * time.Second

// wsLock orders operations on one workspace. Commands, file access and quick
// saves share it; full saves, resumes and deletes need it alone. It also knows
// the running commands, so a delete can stop them instead of waiting.
type wsLock struct {
	sync.RWMutex

	mu       sync.Mutex
	next     int
	commands map[int]context.CancelFunc
	// relays are open preview connections (preview.go). Each holds the
	// lock shared, like a command, but anything needing the workspace alone
	// closes them rather than waiting: a browser reconnects.
	relays map[int]func()
}

// relay registers an open preview connection; drop closes it. The returned
// function unregisters it.
func (l *wsLock) relay(drop func(), max int) (func(), error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	if len(l.relays) >= max {
		return nil, fmt.Errorf("%w: %d preview connections are already open to this workspace", ErrBusy, max)
	}
	if l.relays == nil {
		l.relays = map[int]func(){}
	}
	l.next++
	n := l.next
	l.relays[n] = drop
	return func() {
		l.mu.Lock()
		defer l.mu.Unlock()
		delete(l.relays, n)
	}, nil
}

// dropRelays closes every open preview connection.
func (l *wsLock) dropRelays() {
	l.mu.Lock()
	drops := make([]func(), 0, len(l.relays))
	for _, d := range l.relays {
		drops = append(drops, d)
	}
	l.mu.Unlock()
	for _, d := range drops {
		d()
	}
}

// command registers a running command; the returned function unregisters it.
// A workspace runs at most max commands at once: each costs a runsc process on
// the host, so an unbounded burst would hurt the host, not just the workspace.
func (l *wsLock) command(cancel context.CancelFunc, max int) (func(), error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	if len(l.commands) >= max {
		return nil, fmt.Errorf("%w: %d commands are already running in this workspace", ErrBusy, max)
	}
	if l.commands == nil {
		l.commands = map[int]context.CancelFunc{}
	}
	l.next++
	n := l.next
	l.commands[n] = cancel
	return func() {
		l.mu.Lock()
		defer l.mu.Unlock()
		delete(l.commands, n)
	}, nil
}

func (l *wsLock) cancelCommands() {
	l.dropRelays()
	l.mu.Lock()
	defer l.mu.Unlock()
	for _, cancel := range l.commands {
		cancel()
	}
}

// lockNow ends whatever runs in the workspace and takes the lock alone,
// however long the commands take to go. Commands or preview connections
// that start meanwhile are ended too, so none can hold it off for good.
func (l *wsLock) lockNow() {
	for {
		l.cancelCommands()
		if l.TryLock() {
			return
		}
		time.Sleep(10 * time.Millisecond)
	}
}

// lockAlone takes the lock exclusively, waiting at most wait for running
// commands. It never queues as a pending writer, which would stall every new
// command behind a long-running one.
func (l *wsLock) lockAlone(ctx context.Context, wait time.Duration, what string) error {
	deadline := time.Now().Add(wait)
	for {
		l.dropRelays() // new ones may have opened since the last look
		if l.TryLock() {
			break
		}
		if time.Now().After(deadline) {
			return fmt.Errorf("%w: commands are still running in the workspace; %s needs it idle (wait for them or cancel them)", ErrConflict, what)
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(10 * time.Millisecond):
		}
	}
	return nil
}

func (e *Engine) lock(id string) *wsLock {
	e.mu.Lock()
	defer e.mu.Unlock()
	l, ok := e.locks[id]
	if !ok {
		l = &wsLock{}
		e.locks[id] = l
	}
	return l
}

// DefaultMaxCommands is how many commands one workspace may run at once.
const DefaultMaxCommands = 64

// DefaultMaxOps is how many heavy operations (create, save, resume, copy,
// template import) run at once; more wait their turn. They are disk- and
// CPU-bound, so running dozens at once makes every one of them slower.
func DefaultMaxOps() int { return max(4, 2*goruntime.NumCPU()) }

// heavy waits for a slot for a heavy operation (or for ctx to end) and returns
// the function that frees it.
func (e *Engine) heavy(ctx context.Context) (func(), error) {
	select {
	case e.ops <- struct{}{}:
		return func() { <-e.ops }, nil
	case <-ctx.Done():
		return nil, ctx.Err()
	}
}
