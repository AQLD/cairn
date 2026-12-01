//go:build unix

package save

import (
	"os"
	"path/filepath"
	"testing"
	"time"
)

// Lchtimes sets a link's own time, and never reaches outside root through a
// parent folder that is a link.
func TestLchtimes(t *testing.T) {
	dir, outside := t.TempDir(), t.TempDir()
	must(t, os.WriteFile(filepath.Join(outside, "victim"), []byte("x"), 0o644))
	must(t, os.Symlink("target-nowhere", filepath.Join(dir, "link")))
	must(t, os.Symlink(outside, filepath.Join(dir, "escape"))) // a planted parent link
	root, err := os.OpenRoot(dir)
	must(t, err)
	defer root.Close()

	when := time.Date(2001, 2, 3, 4, 5, 6, 0, time.UTC)
	must(t, Lchtimes(root, "link", when))
	fi, err := os.Lstat(filepath.Join(dir, "link"))
	must(t, err)
	if !fi.ModTime().Equal(when) {
		t.Fatalf("link time %v, want %v", fi.ModTime(), when)
	}

	before, err := os.Stat(filepath.Join(outside, "victim"))
	must(t, err)
	if err := Lchtimes(root, "escape/victim", when); err == nil {
		t.Fatal("Lchtimes through a link out of root succeeded")
	}
	after, err := os.Stat(filepath.Join(outside, "victim"))
	must(t, err)
	if !after.ModTime().Equal(before.ModTime()) {
		t.Fatal("a file outside root had its time changed")
	}
}
