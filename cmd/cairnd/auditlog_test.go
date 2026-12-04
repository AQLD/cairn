package main

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestAuditLogFileIsPrivateAndAppended(t *testing.T) {
	p := filepath.Join(t.TempDir(), "audit.jsonl")
	if err := os.WriteFile(p, []byte("earlier\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	w, closeIt, err := openAuditLog(p)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := w.Write([]byte(`{"id":1}` + "\n")); err != nil {
		t.Fatal(err)
	}
	closeIt()
	b, _ := os.ReadFile(p)
	if string(b) != "earlier\n{\"id\":1}\n" {
		t.Fatalf("file holds %q: want the new line appended", b)
	}
	fresh := filepath.Join(t.TempDir(), "new.jsonl")
	_, closeIt, err = openAuditLog(fresh)
	if err != nil {
		t.Fatal(err)
	}
	closeIt()
	if fi, err := os.Stat(fresh); err != nil || fi.Mode().Perm() != 0o600 {
		t.Fatalf("a new audit log's mode: %v %v, want 0600", fi.Mode().Perm(), err)
	}
}

type recorder struct{ msgs []string }

func (r *recorder) Write(p []byte) (int, error) {
	r.msgs = append(r.msgs, string(p))
	return len(p), nil
}

func TestLineWriterSendsOneMessagePerLine(t *testing.T) {
	r := &recorder{}
	n, err := lineWriter{r}.Write([]byte("{\"id\":1}\n{\"id\":2}\n"))
	if err != nil || n != 18 {
		t.Fatalf("wrote %d, %v", n, err)
	}
	if strings.Join(r.msgs, "|") != `{"id":1}|{"id":2}` {
		t.Fatalf("messages %q", r.msgs)
	}
}
