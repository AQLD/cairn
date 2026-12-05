package creds

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// AWS's published SigV4 test vector "get-vanilla".
func TestSignV4MatchesAWSTestSuite(t *testing.T) {
	req, _ := http.NewRequest(http.MethodGet, "https://example.amazonaws.com/", nil)
	at, _ := time.Parse("20060102T150405Z", "20150830T123600Z")
	signV4(req, nil, "service", "us-east-1", "AKIDEXAMPLE", "wJalrXUtnFEMI/K7MDENG+bPxRfiCYEXAMPLEKEY", "", at)
	want := "AWS4-HMAC-SHA256 Credential=AKIDEXAMPLE/20150830/us-east-1/service/aws4_request, SignedHeaders=host;x-amz-date, Signature=5fa00fa31553b73ebf1942676e86291e8372ff2a2260956d9b8aae1d763fbf31"
	if got := req.Header.Get("Authorization"); got != want {
		t.Fatalf("signature\n got %s\nwant %s", got, want)
	}
}

func TestFiles(t *testing.T) {
	dir := t.TempDir()
	if err := os.MkdirAll(filepath.Join(dir, "alice"), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "alice", "github"), []byte("ghp_alice\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	outside := filepath.Join(t.TempDir(), "host-secret")
	_ = os.WriteFile(outside, []byte("not yours"), 0o600)
	_ = os.Symlink(outside, filepath.Join(dir, "alice", "escape"))
	f := &Files{Dir: dir}
	v, err := f.Fetch(context.Background(), "alice/github")
	if err != nil || string(v) != "ghp_alice" {
		t.Fatalf("got %q, %v", v, err)
	}
	for _, bad := range []string{"../etc/passwd", "/etc/passwd", "alice/../../x", ""} {
		if f.Check(bad) == nil {
			t.Fatalf("%q accepted", bad)
		}
	}
	if v, err := f.Fetch(context.Background(), "alice/escape"); err == nil {
		t.Fatalf("a link out of the folder was followed: %q", v)
	}
	if _, err := f.Fetch(context.Background(), "alice/missing"); !errors.Is(err, ErrNotFound) {
		t.Fatalf("missing file: %v", err)
	}
}

func TestVault(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("X-Vault-Token") != "s.engine" {
			http.Error(w, "permission denied", http.StatusForbidden)
			return
		}
		if r.URL.Path != "/v1/secret/data/agents/alice" {
			http.NotFound(w, r)
			return
		}
		_ = json.NewEncoder(w).Encode(map[string]any{"data": map[string]any{"data": map[string]any{"github_token": "ghp_from_vault"}, "metadata": map[string]any{"version": 3}}})
	}))
	defer srv.Close()
	tokenFile := filepath.Join(t.TempDir(), "token")
	_ = os.WriteFile(tokenFile, []byte("s.engine\n"), 0o600)
	v := &Vault{Addr: srv.URL, TokenFile: tokenFile}
	got, err := v.Fetch(context.Background(), "secret/agents/alice#github_token")
	if err != nil || string(got) != "ghp_from_vault" {
		t.Fatalf("got %q, %v", got, err)
	}
	if _, err := v.Fetch(context.Background(), "secret/agents/bob#github_token"); !errors.Is(err, ErrNotFound) {
		t.Fatalf("missing secret: %v", err)
	}
	if _, err := v.Fetch(context.Background(), "secret/agents/alice#nope"); !errors.Is(err, ErrNotFound) {
		t.Fatalf("missing key: %v", err)
	}
	for _, bad := range []string{"secret/agents/alice", "secret#k", "secret/../x#k"} {
		if v.Check(bad) == nil {
			t.Fatalf("%q accepted", bad)
		}
	}
}

func TestAWSSecrets(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		auth := r.Header.Get("Authorization")
		if r.Header.Get("X-Amz-Target") != "secretsmanager.GetSecretValue" || !strings.Contains(auth, "/eu-west-1/secretsmanager/aws4_request") || !strings.HasPrefix(auth, "AWS4-HMAC-SHA256 Credential=AKIATEST/") {
			http.Error(w, `{"__type":"UnrecognizedClientException"}`, http.StatusBadRequest)
			return
		}
		var in struct{ SecretId string }
		_ = json.NewDecoder(r.Body).Decode(&in)
		switch in.SecretId {
		case "agents/alice":
			_ = json.NewEncoder(w).Encode(map[string]string{"SecretString": `{"github_token":"ghp_from_aws"}`})
		case "plain":
			_ = json.NewEncoder(w).Encode(map[string]string{"SecretString": "just-a-token"})
		default:
			w.WriteHeader(http.StatusBadRequest)
			_, _ = w.Write([]byte(`{"__type":"com.amazonaws.secretsmanager#ResourceNotFoundException"}`))
		}
	}))
	defer srv.Close()
	a := &AWSSecrets{AccessKey: "AKIATEST", SecretKey: "secret", Endpoint: srv.URL}
	if got, err := a.Fetch(context.Background(), "eu-west-1/agents/alice#github_token"); err != nil || string(got) != "ghp_from_aws" {
		t.Fatalf("json key: %q, %v", got, err)
	}
	if got, err := a.Fetch(context.Background(), "eu-west-1/plain"); err != nil || string(got) != "just-a-token" {
		t.Fatalf("plain: %q, %v", got, err)
	}
	if _, err := a.Fetch(context.Background(), "eu-west-1/agents/nobody"); !errors.Is(err, ErrNotFound) {
		t.Fatalf("missing: %v", err)
	}
	if a.Check("EU_WEST/x") == nil || a.Check("eu-west-1") == nil {
		t.Fatal("bad references accepted")
	}
}
