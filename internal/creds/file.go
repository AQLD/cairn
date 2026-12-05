package creds

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path"
	"strings"
)

// Files reads credentials from files under one folder on the engine's
// server: file://alice/github is DIR/alice/github. It works on any install
// (a VM, a laptop) and with anything that keeps secrets as files: Vault
// Agent, the AWS, Azure and GCP secrets-store CSI drivers, systemd
// credentials, or a file an operator wrote. A file is read on each fetch
// (after the cache), so a rotation applies within the cache's TTL.
type Files struct {
	Dir string
}

// Check: a relative path of plain names, no "..", no leading "/".
func (f *Files) Check(p string) error {
	if p == "" || strings.HasPrefix(p, "/") || path.Clean(p) != p || p == "." || strings.HasPrefix(p, "../") || p == ".." {
		return fmt.Errorf("file reference %q: want a path under the credentials folder, e.g. file://alice/github", p)
	}
	return nil
}

// Fetch reads the file through os.Root, so a link inside the folder cannot
// lead out of it. One trailing newline is dropped: files written by hand or
// by tools usually end with one, and a token never does.
func (f *Files) Fetch(_ context.Context, p string) ([]byte, error) {
	if err := f.Check(p); err != nil {
		return nil, err
	}
	root, err := os.OpenRoot(f.Dir)
	if err != nil {
		return nil, fmt.Errorf("credentials folder: %w", err)
	}
	defer root.Close()
	data, err := root.ReadFile(p)
	if errors.Is(err, fs.ErrNotExist) {
		return nil, fmt.Errorf("%w: file %s", ErrNotFound, p)
	}
	if err != nil {
		return nil, fmt.Errorf("credential file %s: %w", p, err)
	}
	data = []byte(strings.TrimSuffix(strings.TrimSuffix(string(data), "\n"), "\r"))
	return data, nil
}
