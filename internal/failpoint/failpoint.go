// Package failpoint lets tests make the engine fail at a named point, to prove
// it recovers. Production code calls Check at each point; with no Set, or no
// failpoint enabled, Check is free.
package failpoint

import (
	"errors"
	"sync"
	"time"
)

// ErrCrash simulates the process dying at this point: the engine skips all
// cleanup, exactly as if it had been killed, and the test reopens it.
var ErrCrash = errors.New("failpoint: simulated crash")

// Names of the points the engine checks. Each is covered by a kill test.
const (
	SaveBeforeCommit  = "save/before-commit"  // save files written, not yet published
	SaveAfterCommit   = "save/after-commit"   // save published, state not yet updated
	ResumeBeforeSwap  = "resume/before-swap"  // new filesystem extracted, not yet swapped in
	ResumeAfterSwap   = "resume/after-swap"   // filesystem swapped, workspace not yet running
	CopyBeforeRunning = "copy/before-running" // copy's filesystem extracted, not yet running
	CreateBeforeReady = "create/before-ready" // workspace recorded, not yet running
	PurgeAfterRemove  = "purge/after-remove"  // save folder removed, record not yet deleted
	SaveWrite         = "save/write"          // writing the save's files fails (e.g. disk full)
	PauseAfterCommit  = "pause/after-commit"  // pause save committed, not yet recorded as paused
	WakeBeforeRestore = "wake/before-restore" // waking: state is resuming, memory not restored yet

	SaveBeforeThaw = "save/before-thaw" // a full save that keeps running is ready; the sandbox is still frozen
	SaveAfterThaw  = "save/after-thaw"  // thawed, the workspace still recorded as saving

	RestoreBeforeBaseRecord = "restore/before-base-record" // a save's filesystem is in place; which base it came from is not yet recorded

	RootBeforeRename  = "root/before-rename"  // a base's shared root extracted and synced, not yet renamed in
	LayerBeforeCommit = "layer/before-commit" // a layered filesystem built, not yet renamed into the workspace

	DeleteAfterThaw = "delete/after-thaw" // deleting: the workspace's disk thawed, its sandbox not yet stopped

	TerminalCloseLost = "terminal/close-lost" // closing a terminal: its input stays open, as if the close got lost on the way

	RunscKillHang  = "runsc/kill-hang"  // killing a command in a sandbox never returns, as with a sentry wedged by the host's OOM killer
	RunscNoAnswer  = "runsc/no-answer"  // a sandbox checked after a host OOM kill does not answer, as a wedged sentry would not
	RunscHostOOM   = "runsc/host-oom"   // the host's OOM killer is seen to take one of a sandbox's processes
	RunscStateHang = "runsc/state-hang" // asking runsc for a sandbox's state never returns, as with a sentry that no longer answers
)

type Set struct {
	mu sync.Mutex
	m  map[string]error
}

func New() *Set { return &Set{m: map[string]error{}} }

// Enable makes Check(name) return err until Disable.
func (s *Set) Enable(name string, err error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.m[name] = err
}

func (s *Set) Disable(name string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	delete(s.m, name)
}

// Delay is enabled like an error but makes Check wait that long and then
// return nil: it widens a window between two steps a race needs.
type Delay time.Duration

func (d Delay) Error() string { return "delay " + time.Duration(d).String() }

// Check returns the error enabled for name, if any (after waiting, for a
// Delay). Safe on a nil Set.
func (s *Set) Check(name string) error {
	if s == nil {
		return nil
	}
	s.mu.Lock()
	err := s.m[name]
	s.mu.Unlock()
	if d, ok := err.(Delay); ok {
		time.Sleep(time.Duration(d))
		return nil
	}
	return err
}

// Crashed reports whether err is a simulated crash, in which case callers must
// skip cleanup.
func Crashed(err error) bool { return errors.Is(err, ErrCrash) }
