//go:build linux

package acceptance

import (
	"bytes"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"time"
)

// sandboxesUnder lists the processes (pid and command line) whose command
// line names dir: every sandbox process a scenario's runtime started carries
// its runsc --root (or a bundle) inside the scenario's folder.
func sandboxesUnder(dir string) map[int]string {
	out := map[int]string{}
	self := os.Getpid()
	entries, _ := os.ReadDir("/proc")
	for _, ent := range entries {
		pid, err := strconv.Atoi(ent.Name())
		if err != nil || pid == self {
			continue
		}
		b, err := os.ReadFile(filepath.Join("/proc", ent.Name(), "cmdline"))
		if err != nil || !bytes.Contains(b, []byte(dir+"/")) {
			continue
		}
		out[pid] = strings.TrimSpace(string(bytes.ReplaceAll(b, []byte{0}, []byte{' '})))
	}
	return out
}

// leakedSandboxes waits a little for sandboxes the engine just stopped to
// exit, then kills and returns whatever still runs under dir.
func leakedSandboxes(dir string) map[int]string {
	deadline := time.Now().Add(5 * time.Second)
	left := sandboxesUnder(dir)
	for len(left) > 0 && time.Now().Before(deadline) {
		time.Sleep(100 * time.Millisecond)
		left = sandboxesUnder(dir)
	}
	for pid := range left {
		_ = syscall.Kill(pid, syscall.SIGKILL)
	}
	return left
}

// reapSandboxes kills every sandbox still running under dir, for a scenario
// that ran cairnd as a process of its own: such an engine stops without
// stopping its sandboxes (they outlive engines by design), so the scenario
// that started it must end them.
func reapSandboxes(dir string) {
	for pid := range sandboxesUnder(dir) {
		_ = syscall.Kill(pid, syscall.SIGKILL)
	}
}

// waitExited waits up to 10 s until pid has exited (gone, or a zombie its
// parent has not reaped yet).
func waitExited(pid int) {
	for range 100 {
		if syscall.Kill(pid, 0) != nil {
			return
		}
		if b, err := os.ReadFile(filepath.Join("/proc", strconv.Itoa(pid), "stat")); err != nil {
			return
		} else if i := bytes.LastIndexByte(b, ')'); i > 0 && i+2 < len(b) && (b[i+2] == 'Z' || b[i+2] == 'X') {
			return
		}
		time.Sleep(100 * time.Millisecond)
	}
}
