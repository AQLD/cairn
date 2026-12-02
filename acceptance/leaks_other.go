//go:build !linux

package acceptance

// Sandboxes run only on Linux: nothing can leak elsewhere.
func leakedSandboxes(dir string) map[int]string { return nil }
