package main

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestExamplePolicyParses(t *testing.T) {
	doc, err := readPolicyFile("../../examples/policy/agents.yaml")
	if err != nil {
		t.Fatal(err)
	}
	a := doc.Users["alice@corp.example"]
	if doc.Version != 1 || doc.Default == nil || len(a.MCP) != 1 || a.Limits == nil || a.Limits.MemoryMB != 8192 {
		t.Fatalf("example parsed as %+v", doc)
	}
}

// A misspelt grant is an error, never a grant that silently does nothing.
func TestPolicyFileRefusesUnknownFields(t *testing.T) {
	p := filepath.Join(t.TempDir(), "p.yaml")
	if err := os.WriteFile(p, []byte("version: 1\nkeys:\n  ci:\n    dockr: true\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := readPolicyFile(p); err == nil || !strings.Contains(err.Error(), "dockr") {
		t.Fatalf("want the misspelt field refused, got %v", err)
	}
}
