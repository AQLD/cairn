// Package creds fetches credential values from where a company keeps them.
// Cairn stores only references; a value is fetched when a workspace's request
// needs it, swapped in by the engine's proxy, and never written anywhere.
//
// A reference names a backend by its scheme:
//
//	k8s://NAMESPACE/SECRET/KEY      a key of a Kubernetes Secret (the engine's
//	                                service account reads it; External Secrets
//	                                Operator fills it from Vault, AWS, Azure or GCP)
//	file://PATH                     a file under the engine's credentials folder
//	                                (any install; Vault Agent, CSI drivers and
//	                                systemd credentials write such files)
//	vault://MOUNT/PATH#KEY          a key of a HashiCorp Vault KV v2 secret
//	aws-sm://REGION/SECRET_ID[#KEY] an AWS Secrets Manager secret, or a key of
//	                                a JSON one
//
// Each engine offers the schemes it can reach (cmd/cairnd); more plug in as
// Sources.
package creds

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"sync"
	"time"
)

// Ref is a parsed reference: the backend's scheme and its own path.
type Ref struct {
	Scheme string
	Path   string
}

func (r Ref) String() string { return r.Scheme + "://" + r.Path }

// ErrNotFound: the backend has no value at that reference.
var ErrNotFound = errors.New("credential not found")

// Source fetches values for one scheme.
type Source interface {
	// Check reports whether path is well formed for this source.
	Check(path string) error
	Fetch(ctx context.Context, path string) ([]byte, error)
}

// ParseRef reads "scheme://path".
func ParseRef(s string) (Ref, error) {
	scheme, path, ok := strings.Cut(s, "://")
	if !ok || scheme == "" || path == "" {
		return Ref{}, fmt.Errorf("credential reference %q: want scheme://path, e.g. k8s://namespace/secret/key", s)
	}
	return Ref{Scheme: scheme, Path: path}, nil
}

// Sources fetches through the source for each reference's scheme, keeping a
// value for TTL so a burst of requests does not hit the backend each time,
// and a rotation applies within TTL.
type Sources struct {
	TTL time.Duration
	Now func() time.Time

	mu      sync.Mutex
	sources map[string]Source
	cache   map[string]cached
}

type cached struct {
	value []byte
	at    time.Time
}

// NewSources returns an empty set; Add the backends this engine can reach.
func NewSources(ttl time.Duration) *Sources {
	return &Sources{TTL: ttl, Now: time.Now, sources: map[string]Source{}, cache: map[string]cached{}}
}

// Add makes a backend available for its scheme.
func (s *Sources) Add(scheme string, src Source) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.sources[scheme] = src
}

// Check reports whether a reference can be fetched by this engine.
func (s *Sources) Check(ref Ref) error {
	s.mu.Lock()
	src, ok := s.sources[ref.Scheme]
	s.mu.Unlock()
	if !ok {
		return fmt.Errorf("credential reference %s: this engine has no %q backend", ref, ref.Scheme)
	}
	return src.Check(ref.Path)
}

// Fetch returns the value at ref.
func (s *Sources) Fetch(ctx context.Context, ref Ref) ([]byte, error) {
	key := ref.String()
	s.mu.Lock()
	src, ok := s.sources[ref.Scheme]
	if c, hit := s.cache[key]; hit && s.Now().Sub(c.at) < s.TTL {
		s.mu.Unlock()
		return c.value, nil
	}
	s.mu.Unlock()
	if !ok {
		return nil, fmt.Errorf("credential reference %s: this engine has no %q backend", ref, ref.Scheme)
	}
	v, err := src.Fetch(ctx, ref.Path)
	if err != nil {
		return nil, err
	}
	s.mu.Lock()
	s.cache[key] = cached{value: v, at: s.Now()}
	s.mu.Unlock()
	return v, nil
}
