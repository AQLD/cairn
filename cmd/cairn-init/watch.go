package main

import "time"

// memWatcher decides when to kill for memory (watchMemory in main.go wires
// it to /proc and the clock). Kept free of the system so a test can play a
// sandbox whose count of used memory lags behind a kill.
type memWatcher struct {
	limit    int64
	used     func() (int64, bool)     // memory in use in the sandbox
	biggest  func() (int, int64)      // the process holding the most, and how much
	released func(pid int) bool       // whether a killed process holds no memory any more
	kill     func(pid int, rss int64) // kill it (and say so)
	sleep    func(time.Duration)
	now      func() time.Time
}

// step measures once; over the limit, it kills the biggest process and waits
// until that memory is back. It returns how long to wait before measuring
// again: checking costs the sandbox some CPU, so often only near the limit.
func (w *memWatcher) step() time.Duration {
	used, ok := w.used()
	wait := 50 * time.Millisecond
	if ok && used > w.limit/4*3 {
		wait = 20 * time.Millisecond
	}
	if !ok || used <= w.limit {
		return wait
	}
	// Never kill a process that cannot be the problem; memory not held by
	// processes is the host limit's business.
	pid, rss := w.biggest()
	if pid <= 0 || rss < 4<<20 {
		return wait
	}
	w.kill(pid, rss)
	// Wait until the memory is really back before measuring again. The
	// process gives its pages up first and the sandbox's count follows a
	// little later: measuring in between finds the workspace still over its
	// limit and kills a bystander (G12.5 lost its session that way). Bounded,
	// so memory that never comes back (a tmpfs) cannot stop the watcher.
	for deadline := w.now().Add(200 * time.Millisecond); w.now().Before(deadline); w.sleep(5 * time.Millisecond) {
		if !w.released(pid) {
			continue
		}
		if now, ok := w.used(); ok && (now <= w.limit || used-now >= rss/2) {
			break
		}
	}
	return wait
}
