package save

import (
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"io"
)

// CheckingReader passes a save file's bytes to a reader (an extraction) while
// hashing them on another goroutine, so checking a file costs no time on top
// of reading it on a CPU with a spare core. Nothing read through it may be
// used until Check returns nil: the bytes are unverified until then.
type CheckingReader struct {
	r      io.Reader
	f      File
	chunks chan []byte
	done   chan struct{}
	sum    string
	n      int64
}

// NewCheckingReader reads r, the content of the manifest entry f.
func NewCheckingReader(r io.Reader, f File) *CheckingReader {
	c := &CheckingReader{r: r, f: f, chunks: make(chan []byte, 64), done: make(chan struct{})}
	go func() {
		defer close(c.done)
		h := sha256.New()
		for b := range c.chunks {
			h.Write(b)
			c.n += int64(len(b))
		}
		c.sum = hex.EncodeToString(h.Sum(nil))
	}()
	return c
}

func (c *CheckingReader) Read(p []byte) (int, error) {
	n, err := c.r.Read(p)
	if n > 0 {
		c.chunks <- append([]byte(nil), p[:n]...) // the caller reuses p
	}
	return n, err
}

// Check reads whatever the extraction left unread (a tar's padding, or the
// rest after a failure), then compares size and checksum with the manifest.
// It is ErrCorrupt on a mismatch. Call it once, after the last Read.
func (c *CheckingReader) Check() error {
	_, rerr := io.CopyBuffer(io.Discard, c, make([]byte, 1<<20))
	close(c.chunks)
	<-c.done
	if rerr != nil {
		return fmt.Errorf("%w: %s: %v", ErrCorrupt, c.f.Name, rerr)
	}
	if c.n != c.f.Size || c.sum != c.f.SHA256 {
		return fmt.Errorf("%w: %s does not match its checksum", ErrCorrupt, c.f.Name)
	}
	return nil
}

// FilesystemFile is the manifest entry of the save's filesystem: its delta
// against the base, or the whole root filesystem; nil if it has neither.
func (m *Manifest) FilesystemFile() *File {
	for i := range m.Files {
		if m.Files[i].Name == DeltaFile || m.Files[i].Name == RootfsFile {
			return &m.Files[i]
		}
	}
	return nil
}
