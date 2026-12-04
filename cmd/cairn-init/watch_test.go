package main

import (
	"testing"
	"time"
)

// sandbox plays the processes in a workspace and gVisor's count of used
// memory, which catches up with a kill only lag after it.
type sandbox struct {
	t       time.Time
	procs   map[int]int64 // pid -> resident memory
	other   int64         // memory not held by processes
	lag     time.Duration
	pending []pending // kills whose memory the count still includes
	killed  []int
}

type pending struct {
	at  time.Time
	rss int64
}

func (s *sandbox) used() (int64, bool) {
	n := s.other
	for _, r := range s.procs {
		n += r
	}
	for _, p := range s.pending {
		if s.t.Sub(p.at) < s.lag {
			n += p.rss
		}
	}
	return n, true
}

func (s *sandbox) biggest() (int, int64) {
	pid, rss := 0, int64(0)
	for p, r := range s.procs {
		if r > rss {
			pid, rss = p, r
		}
	}
	return pid, rss
}

func (s *sandbox) watcher(limit int64) *memWatcher {
	return &memWatcher{
		limit: limit, used: s.used, biggest: s.biggest,
		released: func(pid int) bool { _, alive := s.procs[pid]; return !alive },
		kill: func(pid int, rss int64) {
			s.killed = append(s.killed, pid)
			delete(s.procs, pid) // gone at once, but still counted for lag
			s.pending = append(s.pending, pending{s.t, rss})
		},
		sleep: func(d time.Duration) { s.t = s.t.Add(d) },
		now:   func() time.Time { return s.t },
	}
}

func (s *sandbox) run(w *memWatcher, d time.Duration) {
	for end := s.t.Add(d); s.t.Before(end); {
		s.t = s.t.Add(w.step())
	}
}

const mib = 1 << 20

// G12.5 on GitHub's runners: a query runs away next to a long-lived session;
// only the query may die, though the count lags the kill by 30 ms.
func TestWatcherKillsOnlyTheRunaway(t *testing.T) {
	s := &sandbox{t: time.Unix(0, 0), lag: 30 * time.Millisecond, other: 20 * mib,
		procs: map[int]int64{10: 40 * mib /* session */, 20: 260 * mib /* query */}}
	s.run(s.watcher(256*mib), time.Second)
	if len(s.killed) != 1 || s.killed[0] != 20 {
		t.Fatalf("killed %v, want only the query (20): the session was killed while the count still held the query's memory", s.killed)
	}
}

// Memory that no kill gives back (a full tmpfs) must not stop the watcher:
// it waits at most 200 ms per kill, then goes on.
func TestWatcherWaitIsBounded(t *testing.T) {
	s := &sandbox{t: time.Unix(0, 0), lag: time.Hour, other: 300 * mib,
		procs: map[int]int64{10: 40 * mib, 20: 30 * mib}}
	start := s.t
	w := s.watcher(256 * mib)
	w.step()
	if waited := s.t.Sub(start); waited > 250*time.Millisecond {
		t.Fatalf("waited %v after a kill, want at most about 200 ms", waited)
	}
	s.run(w, time.Second)
	if len(s.killed) != 2 {
		t.Fatalf("killed %v: the watcher stopped after memory did not come back", s.killed)
	}
}
