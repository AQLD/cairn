package save

import (
	"crypto/sha256"
	"encoding/hex"
	"hash"
)

// asyncHash is a SHA-256 that hashes on its own goroutine: writing a save's
// file and hashing it overlap instead of taking turns. On CPUs where Go
// hashes without SHA instructions (no AVX, as Atom-class servers) hashing is
// slower than writing, and a save's largest file is most of its time.
type asyncHash struct {
	chunks chan []byte
	done   chan struct{}
	h      hash.Hash
}

func newAsyncHash() *asyncHash {
	a := &asyncHash{chunks: make(chan []byte, 64), done: make(chan struct{}), h: sha256.New()}
	go func() {
		defer close(a.done)
		for b := range a.chunks {
			a.h.Write(b)
		}
	}()
	return a
}

// Write queues a copy of p (the caller reuses it) for hashing.
func (a *asyncHash) Write(p []byte) (int, error) {
	if len(p) > 0 {
		a.chunks <- append([]byte(nil), p...)
	}
	return len(p), nil
}

// Sum waits for everything written to be hashed and returns the hex digest.
// Call it once, after the last Write.
func (a *asyncHash) Sum() string {
	close(a.chunks)
	<-a.done
	return hex.EncodeToString(a.h.Sum(nil))
}
