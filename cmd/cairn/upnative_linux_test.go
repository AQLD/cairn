package main

import (
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"testing"
	"time"
)

// cairn down returns only once the engine's process is gone. An engine that
// is exiting loses its command line (the kernel frees it early) while it
// still runs; here a stand-in engine replaces its command line when asked to
// stop and keeps running for a second, which a wait that keeps checking the
// command line would take for gone.
func TestStopNativeWaitsForTheProcess(t *testing.T) {
	dir := t.TempDir()
	cmd := exec.Command("sh", "-c", `trap 'exec sleep 1' TERM; while :; do sleep 0.05; done`, "cairnd", filepath.Join(dir, "engine"))
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	reaped := make(chan struct{})
	go func() { _ = cmd.Wait(); close(reaped) }() // as init reaps a detached engine
	pid := cmd.Process.Pid
	if err := os.WriteFile(filepath.Join(dir, "cairnd.pid"), []byte(strconv.Itoa(pid)+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	for nativePID(dir) != pid { // until sh has set its trap and shows its arguments
		time.Sleep(10 * time.Millisecond)
	}
	time.Sleep(100 * time.Millisecond)
	start := time.Now()
	if err := stopNative(dir, pid); err != nil {
		t.Fatal(err)
	}
	if !processGone(pid) {
		t.Fatalf("stopNative returned after %v with the engine (pid %d) still running", time.Since(start), pid)
	}
	select {
	case <-reaped:
	case <-time.After(5 * time.Second):
		t.Fatal("the stand-in engine never exited")
	}
}
