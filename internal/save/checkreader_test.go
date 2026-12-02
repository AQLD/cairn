package save

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"io"
	"testing"
)

func TestCheckingReader(t *testing.T) {
	data := bytes.Repeat([]byte("0123456789abcdef"), 1<<16) // 1 MiB
	sum := sha256.Sum256(data)
	f := File{Name: DeltaFile, Size: int64(len(data)), SHA256: hex.EncodeToString(sum[:])}

	// read only part of it, as an extractor stopping at the tar trailer
	c := NewCheckingReader(bytes.NewReader(data), f)
	if _, err := io.CopyN(io.Discard, c, 1000); err != nil {
		t.Fatal(err)
	}
	if err := c.Check(); err != nil {
		t.Fatalf("intact file, partly read: %v", err)
	}

	bad := append([]byte(nil), data...)
	bad[len(bad)-1] ^= 0xff // past what the reader consumed: Check must still see it
	c = NewCheckingReader(bytes.NewReader(bad), f)
	_, _ = io.CopyN(io.Discard, c, 1000)
	if err := c.Check(); !errors.Is(err, ErrCorrupt) {
		t.Fatalf("damaged after the part read: got %v, want ErrCorrupt", err)
	}

	c = NewCheckingReader(bytes.NewReader(data[:len(data)-1]), f)
	if err := c.Check(); !errors.Is(err, ErrCorrupt) {
		t.Fatalf("truncated: got %v, want ErrCorrupt", err)
	}
}
