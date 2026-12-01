//go:build !unix

package save

import (
	"os"
	"time"
)

// Lchtimes is a no-op where links' own times cannot be set.
func Lchtimes(root *os.Root, name string, t time.Time) error { return nil }
