//go:build !windows

package main

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// fakeDocker puts a docker on PATH that runs script (sh) with the arguments.
func fakeDocker(t *testing.T, script string) {
	t.Helper()
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "docker"), []byte("#!/bin/sh\n"+script+"\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", dir+string(os.PathListSeparator)+os.Getenv("PATH"))
}

func TestDockerReady(t *testing.T) {
	t.Run("a daemon slow to describe itself is still ready", func(t *testing.T) {
		// `docker info` is the slow question (storage, plugins); readiness
		// must not depend on it
		fakeDocker(t, `case "$1" in version) echo linux;; *) sleep 60;; esac`)
		old := dockerAnswerWithin
		dockerAnswerWithin = 2 * time.Second
		defer func() { dockerAnswerWithin = old }()
		if err := dockerReady(context.Background()); err != nil {
			t.Fatalf("dockerReady: %v", err)
		}
	})
	t.Run("a daemon that never answers is called hung, within the bound", func(t *testing.T) {
		// (not exec: a child holding docker's output must not stretch the bound)
		fakeDocker(t, `sleep 60`)
		old := dockerAnswerWithin
		dockerAnswerWithin = 500 * time.Millisecond
		defer func() { dockerAnswerWithin = old }()
		start := time.Now()
		err := dockerReady(context.Background())
		if err == nil || !strings.Contains(err.Error(), "does not answer") {
			t.Fatalf("dockerReady = %v, want a hung daemon", err)
		}
		if d := time.Since(start); d > 5*time.Second {
			t.Fatalf("dockerReady took %s", d)
		}
	})
	t.Run("a stopped daemon is not running", func(t *testing.T) {
		fakeDocker(t, `echo "Cannot connect to the Docker daemon"; exit 1`)
		err := dockerReady(context.Background())
		if err == nil || !strings.Contains(err.Error(), "not running") {
			t.Fatalf("dockerReady = %v, want not running", err)
		}
	})
}
