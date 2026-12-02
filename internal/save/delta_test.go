package save

import (
	"archive/tar"
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"io/fs"
	"math/rand/v2"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"testing"
	"time"
)

// treeListing describes everything a save must keep about a tree: type, mode,
// size, content, link target and (for files and folders) the modification
// time to the nearest second (tar headers round it, in every save format).
func treeListing(t *testing.T, dir string) string {
	t.Helper()
	var lines []string
	err := filepath.WalkDir(dir, func(p string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		rel, _ := filepath.Rel(dir, p)
		if rel == "." {
			return nil
		}
		info, err := d.Info()
		if err != nil {
			return err
		}
		line := fmt.Sprintf("%s %v", filepath.ToSlash(rel), info.Mode()&(modeBits|fs.ModeDir|fs.ModeSymlink))
		switch {
		case info.Mode()&fs.ModeSymlink != 0:
			l, _ := os.Readlink(p)
			line += " -> " + l
		case info.Mode().IsRegular():
			data, _ := os.ReadFile(p)
			h := sha256.Sum256(data)
			line += fmt.Sprintf(" %d %s %d", len(data), hex.EncodeToString(h[:8]), info.ModTime().Round(time.Second).Unix())
		case info.IsDir():
			line += fmt.Sprintf(" %d", info.ModTime().Round(time.Second).Unix())
		}
		lines = append(lines, line)
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	sort.Strings(lines)
	return strings.Join(lines, "\n")
}

func write(t *testing.T, path, content string, mode os.FileMode) {
	t.Helper()
	must(t, os.MkdirAll(filepath.Dir(path), 0o755))
	must(t, os.WriteFile(path, []byte(content), mode))
}

func TestDeltaRoundTrip(t *testing.T) {
	// the template
	tmpl := t.TempDir()
	old := time.Date(2025, 1, 2, 3, 4, 5, 0, time.UTC)
	for name, content := range map[string]string{
		"keep.txt":           "unchanged",
		"same-size.txt":      "aaaa",
		"edit.txt":           "before",
		"gone.txt":           "bye",
		"chmod.sh":           "#!/bin/sh",
		"lib/a.py":           "a",
		"lib/sub/b.py":       "b",
		"tree/x/y/z.txt":     "deep",
		"becomes-file/f.txt": "f",
		"becomes-link/f.txt": "f",
		"file-to-dir":        "f",
		"big/untouched.bin":  strings.Repeat("x", 100_000),
	} {
		write(t, filepath.Join(tmpl, name), content, 0o644)
	}
	must(t, os.Symlink("keep.txt", filepath.Join(tmpl, "link")))
	_ = filepath.WalkDir(tmpl, func(p string, d fs.DirEntry, err error) error {
		if d.Type()&fs.ModeSymlink == 0 {
			_ = os.Chtimes(p, old, old)
		}
		return nil
	})
	var baseTar bytes.Buffer
	must(t, TarDir(tmpl, &baseTar))
	idx, err := BuildIndex(bytes.NewReader(baseTar.Bytes()))
	must(t, err)

	// a workspace made from it
	ws := t.TempDir()
	must(t, UntarDir(bytes.NewReader(baseTar.Bytes()), ws, int64(baseTar.Len())))
	extracted := time.Now()
	time.Sleep(20 * time.Millisecond)

	// what an agent does
	samePath := filepath.Join(ws, "same-size.txt")
	must(t, os.WriteFile(samePath, []byte("bbbb"), 0o644))
	must(t, os.Chtimes(samePath, old, old)) // same size, same mtime: only ctime tells
	write(t, filepath.Join(ws, "edit.txt"), "after, longer", 0o644)
	must(t, os.Remove(filepath.Join(ws, "gone.txt")))
	must(t, os.Chmod(filepath.Join(ws, "chmod.sh"), 0o755))
	write(t, filepath.Join(ws, "lib/sub/new.py"), "new", 0o644)
	write(t, filepath.Join(ws, "added/deep/n.txt"), "n", 0o600)
	must(t, os.RemoveAll(filepath.Join(ws, "tree")))
	must(t, os.Remove(filepath.Join(ws, "link")))
	must(t, os.Symlink("edit.txt", filepath.Join(ws, "link")))
	must(t, os.RemoveAll(filepath.Join(ws, "becomes-file")))
	write(t, filepath.Join(ws, "becomes-file"), "now a file", 0o644)
	must(t, os.RemoveAll(filepath.Join(ws, "becomes-link")))
	must(t, os.Symlink("/etc", filepath.Join(ws, "becomes-link"))) // points outside: must never be followed
	must(t, os.Remove(filepath.Join(ws, "file-to-dir")))
	write(t, filepath.Join(ws, "file-to-dir/inside.txt"), "i", 0o644)
	want := treeListing(t, ws)

	for _, tc := range []struct {
		name      string
		untouched time.Time
	}{{"ctime", extracted}, {"no extraction time", time.Time{}}} {
		t.Run(tc.name, func(t *testing.T) {
			var delta bytes.Buffer
			st, err := WriteDelta(ws, idx, tc.untouched, false, &delta)
			must(t, err)
			if st.Bytes >= 100_000 {
				t.Fatalf("delta carries %d bytes: the untouched big file went in", st.Bytes)
			}
			if tc.name == "ctime" && st.Hashed > 2 {
				t.Fatalf("hashed %d files; only those changed since extraction should be", st.Hashed)
			}
			got := t.TempDir()
			must(t, UntarDir(bytes.NewReader(baseTar.Bytes()), got, int64(baseTar.Len())))
			must(t, ApplyDelta(bytes.NewReader(delta.Bytes()), got, int64(delta.Len())))
			if g := treeListing(t, got); g != want {
				t.Fatalf("restored tree differs\n--- want\n%s\n--- got\n%s", want, g)
			}
		})
	}
}

func TestApplyDeltaRefusesEscapes(t *testing.T) {
	base := t.TempDir()
	must(t, os.Symlink("/etc", filepath.Join(base, "out")))
	var delta bytes.Buffer
	tw := newTestTar(&delta)
	tw.file("out/passwd", "pwned")
	tw.close()
	if err := ApplyDelta(bytes.NewReader(delta.Bytes()), base, int64(delta.Len())); err == nil {
		t.Fatal("a delta wrote through a symlink out of the workspace")
	}
	if _, err := os.Stat(filepath.Join(base, "out", "passwd")); err == nil {
		data, _ := os.ReadFile("/etc/passwd")
		if string(data) == "pwned" {
			t.Fatal("wrote outside the workspace")
		}
	}
}

type testTar struct {
	tw *tar.Writer
}

func newTestTar(w *bytes.Buffer) *testTar { return &testTar{tw: tar.NewWriter(w)} }

func (t *testTar) file(name, content string) {
	_ = t.tw.WriteHeader(&tar.Header{Name: name, Typeflag: tar.TypeReg, Mode: 0o644, Size: int64(len(content))})
	_, _ = t.tw.Write([]byte(content))
}

func (t *testTar) close() { _ = t.tw.Close() }

// stallingReader pauses once when reading reaches offset.
type stallingReader struct {
	r      *bytes.Reader
	offset int64
	pause  time.Duration
	done   bool
}

func (s *stallingReader) Read(p []byte) (int, error) {
	pos := s.r.Size() - int64(s.r.Len())
	if !s.done && pos+int64(len(p)) > s.offset {
		if pos < s.offset {
			p = p[:s.offset-pos]
		} else {
			time.Sleep(s.pause)
			s.done = true
		}
	}
	return s.r.Read(p)
}

// A file the delta wrote early in a long restore is not base content: the
// next save must still read it, even if it matches the base's size and time.
func TestExtractWithBaseTrustsOnlyTheBase(t *testing.T) {
	tmpl := t.TempDir()
	old := time.Date(2025, 1, 2, 3, 4, 5, 0, time.UTC)
	write(t, filepath.Join(tmpl, "same.txt"), "AAAA", 0o644)
	must(t, os.Chtimes(filepath.Join(tmpl, "same.txt"), old, old))
	var baseTar bytes.Buffer
	must(t, TarDir(tmpl, &baseTar))
	idx, err := BuildIndex(bytes.NewReader(baseTar.Bytes()))
	must(t, err)

	// the save: same.txt rewritten at the same size and time, then more
	ws := t.TempDir()
	must(t, UntarDir(bytes.NewReader(baseTar.Bytes()), ws, int64(baseTar.Len())))
	write(t, filepath.Join(ws, "same.txt"), "BBBB", 0o644)
	must(t, os.Chtimes(filepath.Join(ws, "same.txt"), old, old))
	write(t, filepath.Join(ws, "zz.bin"), "tail", 0o644)
	var delta bytes.Buffer
	_, err = WriteDelta(ws, idx, time.Time{}, false, &delta)
	must(t, err)
	tail := int64(bytes.Index(delta.Bytes(), []byte("zz.bin")))
	if tail < 0 {
		t.Fatal("delta has no zz.bin")
	}

	// restore it, the rest of the delta arriving well after same.txt
	got := t.TempDir()
	slow := &stallingReader{r: bytes.NewReader(delta.Bytes()), offset: tail - 100, pause: 400 * time.Millisecond}
	extracted, err := ExtractWithBase(bytes.NewReader(baseTar.Bytes()), int64(baseTar.Len()), slow, int64(delta.Len()), got)
	must(t, err)

	// the next save of the restored filesystem, nothing changed since
	var next bytes.Buffer
	_, err = WriteDelta(got, idx, extracted.Add(-100*time.Millisecond), false, &next)
	must(t, err)
	again := t.TempDir()
	must(t, UntarDir(bytes.NewReader(baseTar.Bytes()), again, int64(baseTar.Len())))
	must(t, ApplyDelta(bytes.NewReader(next.Bytes()), again, int64(next.Len())))
	data, err := os.ReadFile(filepath.Join(again, "same.txt"))
	must(t, err)
	if string(data) != "BBBB" {
		t.Fatalf("same.txt after a save of the restore: %q, want BBBB (the next save trusted a file the delta wrote)", data)
	}
}

// Deltas are applied with the small-file writers running in the background
// and only drained where a removal or a repeated path needs it. Randomized
// workspaces (edits of base files next to new ones, new folders full of
// files, removed folders, files and folders swapping types) must restore
// exactly, run after run.
func TestApplyDeltaManySmallFiles(t *testing.T) {
	old := time.Date(2025, 1, 2, 3, 4, 5, 0, time.UTC)
	for seed := range int64(12) {
		t.Run(fmt.Sprint(seed), func(t *testing.T) {
			rnd := rand.New(rand.NewPCG(uint64(seed), 7))
			tmpl := t.TempDir()
			for d := range 12 {
				for f := range 25 {
					write(t, filepath.Join(tmpl, fmt.Sprintf("pkg%d/sub%d/f%d.py", d, f%3, f)), strings.Repeat("b", rnd.IntN(5000)), 0o644)
				}
			}
			_ = filepath.WalkDir(tmpl, func(p string, d fs.DirEntry, err error) error {
				_ = os.Chtimes(p, old, old)
				return nil
			})
			var baseTar bytes.Buffer
			must(t, TarDir(tmpl, &baseTar))
			idx, err := BuildIndex(bytes.NewReader(baseTar.Bytes()))
			must(t, err)
			ws := t.TempDir()
			must(t, UntarDir(bytes.NewReader(baseTar.Bytes()), ws, int64(baseTar.Len())))

			for d := range 12 {
				pkg := filepath.Join(ws, fmt.Sprintf("pkg%d", d))
				switch rnd.IntN(5) {
				case 0: // edit some files in place, add some next to them
					for f := range 25 {
						p := filepath.Join(pkg, fmt.Sprintf("sub%d/f%d.py", f%3, f))
						if rnd.IntN(2) == 0 {
							write(t, p, strings.Repeat("e", rnd.IntN(5000)), 0o644)
						}
						write(t, filepath.Join(pkg, fmt.Sprintf("sub%d/new%d.py", f%3, f)), "new", 0o600)
					}
				case 1: // removed, then made again with other files
					must(t, os.RemoveAll(pkg))
					for f := range 30 {
						write(t, filepath.Join(pkg, fmt.Sprintf("re%d/g%d.txt", f%4, f)), strings.Repeat("r", rnd.IntN(3000)), 0o644)
					}
				case 2: // a folder becomes a file, a file becomes a folder
					must(t, os.RemoveAll(filepath.Join(pkg, "sub0")))
					write(t, filepath.Join(pkg, "sub0"), "was a folder", 0o644)
					must(t, os.Remove(filepath.Join(pkg, "sub1/f1.py")))
					write(t, filepath.Join(pkg, "sub1/f1.py/inside.txt"), "was a file", 0o644)
				case 3: // removed for good
					must(t, os.RemoveAll(pkg))
				}
			}
			for n := range 200 { // a brand-new package tree, as pip writes one
				write(t, filepath.Join(ws, fmt.Sprintf("site/newpkg/m%d/x%d.py", n%17, n)), strings.Repeat("n", rnd.IntN(4000)), 0o644)
			}
			want := treeListing(t, ws)

			var delta bytes.Buffer
			_, err = WriteDelta(ws, idx, time.Time{}, false, &delta)
			must(t, err)
			got := t.TempDir()
			must(t, UntarDir(bytes.NewReader(baseTar.Bytes()), got, int64(baseTar.Len())))
			must(t, ApplyDelta(bytes.NewReader(delta.Bytes()), got, int64(delta.Len())))
			if g := treeListing(t, got); g != want {
				t.Fatalf("restored tree differs\n--- want\n%s\n--- got\n%s", want, g)
			}
		})
	}
}

// A delta may remove or replace a path after writing files under it (WriteDelta
// never does; another writer, or a future one, may): the files queued for the
// background writers must be on disk first, or they would land in a folder
// that is gone, or replace what replaced them.
func TestApplyDeltaRemovalAfterQueuedFiles(t *testing.T) {
	for range 10 {
		base := t.TempDir()
		var delta bytes.Buffer
		tw := tar.NewWriter(&delta)
		put := func(h *tar.Header, content string) {
			h.Size = int64(len(content))
			must(t, tw.WriteHeader(h))
			_, err := tw.Write([]byte(content))
			must(t, err)
		}
		for i := range 20 {
			put(&tar.Header{Name: fmt.Sprintf("gone/f%d", i), Typeflag: tar.TypeReg, Mode: 0o644}, "x")
		}
		for i := range 40 { // big enough that the writers are still busy with them
			put(&tar.Header{Name: fmt.Sprintf("swap/f%d", i), Typeflag: tar.TypeReg, Mode: 0o644}, strings.Repeat("x", 900<<10))
		}
		put(&tar.Header{Name: "gone", Typeflag: tar.TypeReg, Mode: 0o644, PAXRecords: map[string]string{whiteoutKey: "1"}}, "")
		put(&tar.Header{Name: "swap", Typeflag: tar.TypeReg, Mode: 0o644}, "now a file")
		put(&tar.Header{Name: "twice", Typeflag: tar.TypeReg, Mode: 0o644}, "first")
		put(&tar.Header{Name: "twice", Typeflag: tar.TypeReg, Mode: 0o644}, "second")
		must(t, tw.Close())
		if err := ApplyDelta(bytes.NewReader(delta.Bytes()), base, int64(delta.Len())); err != nil {
			t.Fatalf("apply: %v", err)
		}
		if _, err := os.Lstat(filepath.Join(base, "gone")); err == nil {
			t.Fatal("a removed folder is back: files queued under it were written after the removal")
		}
		for name, want := range map[string]string{"swap": "now a file", "twice": "second"} {
			data, err := os.ReadFile(filepath.Join(base, name))
			if err != nil || string(data) != want {
				t.Fatalf("%s = %q, %v; want %q", name, data, err, want)
			}
		}
	}
}

// A delta of thousands of small files on top of a base, as a package install
// writes: the shape that used to be written one file at a time.
func BenchmarkApplyDeltaSmallFiles(b *testing.B) {
	tmpl := b.TempDir()
	for i := range 500 {
		p := filepath.Join(tmpl, fmt.Sprintf("usr/lib/m%d/f%d", i%20, i))
		_ = os.MkdirAll(filepath.Dir(p), 0o755)
		_ = os.WriteFile(p, bytes.Repeat([]byte("b"), 2000), 0o644)
	}
	var baseTar bytes.Buffer
	if err := TarDir(tmpl, &baseTar); err != nil {
		b.Fatal(err)
	}
	idx, err := BuildIndex(bytes.NewReader(baseTar.Bytes()))
	if err != nil {
		b.Fatal(err)
	}
	ws := b.TempDir()
	if err := UntarDir(bytes.NewReader(baseTar.Bytes()), ws, int64(baseTar.Len())); err != nil {
		b.Fatal(err)
	}
	for i := range 3000 {
		p := filepath.Join(ws, fmt.Sprintf("site/pkg%d/mod%d/x%d.py", i%40, i%7, i))
		_ = os.MkdirAll(filepath.Dir(p), 0o755)
		_ = os.WriteFile(p, bytes.Repeat([]byte("n"), 3000), 0o644)
	}
	var delta bytes.Buffer
	if _, err := WriteDelta(ws, idx, time.Time{}, false, &delta); err != nil {
		b.Fatal(err)
	}
	b.ResetTimer()
	for range b.N {
		b.StopTimer()
		dir := b.TempDir()
		if err := UntarDir(bytes.NewReader(baseTar.Bytes()), dir, int64(baseTar.Len())); err != nil {
			b.Fatal(err)
		}
		b.StartTimer()
		if err := ApplyDelta(bytes.NewReader(delta.Bytes()), dir, int64(delta.Len())); err != nil {
			b.Fatal(err)
		}
	}
}
