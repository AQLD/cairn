//go:build !linux

package acceptance

// Sandboxes run only on Linux: nothing can leak elsewhere.
func leakedSandboxes(dir string) map[int]string { return nil }

func sandboxesUnder(dir string) map[int]string { return nil }

func reapSandboxes(dir string) {}

func waitExited(pid int) {}
