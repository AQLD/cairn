package creds

import (
	"context"
	"crypto/tls"
	"crypto/x509"
	"encoding/json"
	"fmt"
	"net/http"
	"net/url"
	"os"
	"strings"
	"time"
)

// Vault reads keys of HashiCorp Vault KV version 2 secrets:
// vault://MOUNT/PATH#KEY reads KEY of the secret PATH in the KV engine
// mounted at MOUNT (vault://secret/agents/alice#github_token). The engine
// authenticates with a token: VAULT_TOKEN, or a file re-read on each fetch
// (VAULT_TOKEN_FILE, e.g. written by Vault Agent), so a renewed token is
// picked up without a restart.
type Vault struct {
	Addr      string // https://vault.internal:8200
	Token     string
	TokenFile string
	Namespace string // Vault Enterprise namespace, if any
	Client    *http.Client
}

// VaultFromEnv is the Vault the standard environment names (VAULT_ADDR,
// VAULT_TOKEN or VAULT_TOKEN_FILE, VAULT_NAMESPACE, VAULT_CACERT), or nil
// when VAULT_ADDR is not set.
func VaultFromEnv() (*Vault, error) {
	addr := os.Getenv("VAULT_ADDR")
	if addr == "" {
		return nil, nil
	}
	v := &Vault{Addr: strings.TrimSuffix(addr, "/"), Token: os.Getenv("VAULT_TOKEN"), TokenFile: os.Getenv("VAULT_TOKEN_FILE"), Namespace: os.Getenv("VAULT_NAMESPACE")}
	if v.Token == "" && v.TokenFile == "" {
		return nil, fmt.Errorf("VAULT_ADDR is set but neither VAULT_TOKEN nor VAULT_TOKEN_FILE")
	}
	tr := &http.Transport{TLSClientConfig: &tls.Config{MinVersion: tls.VersionTLS12}}
	if ca := os.Getenv("VAULT_CACERT"); ca != "" {
		pem, err := os.ReadFile(ca)
		if err != nil {
			return nil, fmt.Errorf("VAULT_CACERT: %w", err)
		}
		pool := x509.NewCertPool()
		if !pool.AppendCertsFromPEM(pem) {
			return nil, fmt.Errorf("VAULT_CACERT %s holds no certificate", ca)
		}
		tr.TLSClientConfig.RootCAs = pool
	}
	v.Client = &http.Client{Timeout: 10 * time.Second, Transport: tr}
	return v, nil
}

func splitVault(p string) (mount, secret, key string, err error) {
	where, key, ok := strings.Cut(p, "#")
	mount, secret, ok2 := strings.Cut(where, "/")
	if !ok || !ok2 || mount == "" || secret == "" || key == "" || strings.Contains(where, "..") {
		return "", "", "", fmt.Errorf("vault reference %q: want MOUNT/PATH#KEY, e.g. vault://secret/agents/alice#github_token", p)
	}
	return mount, secret, key, nil
}

// Check: MOUNT/PATH#KEY.
func (v *Vault) Check(p string) error {
	_, _, _, err := splitVault(p)
	return err
}

// Fetch reads one key of one KV v2 secret (its current version).
func (v *Vault) Fetch(ctx context.Context, p string) ([]byte, error) {
	mount, secret, key, err := splitVault(p)
	if err != nil {
		return nil, err
	}
	token := v.Token
	if v.TokenFile != "" {
		b, err := os.ReadFile(v.TokenFile)
		if err != nil {
			return nil, fmt.Errorf("vault token: %w", err)
		}
		token = strings.TrimSpace(string(b))
	}
	segs := strings.Split(secret, "/")
	for i, s := range segs {
		segs[i] = url.PathEscape(s)
	}
	u := v.Addr + "/v1/" + url.PathEscape(mount) + "/data/" + strings.Join(segs, "/")
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, u, nil)
	if err != nil {
		return nil, err
	}
	req.Header.Set("X-Vault-Token", token)
	if v.Namespace != "" {
		req.Header.Set("X-Vault-Namespace", v.Namespace)
	}
	client := v.Client
	if client == nil {
		client = http.DefaultClient
	}
	res, err := client.Do(req)
	if err != nil {
		return nil, fmt.Errorf("vault: %w", err)
	}
	defer res.Body.Close()
	switch res.StatusCode {
	case http.StatusOK:
	case http.StatusNotFound:
		return nil, fmt.Errorf("%w: vault secret %s/%s", ErrNotFound, mount, secret)
	default:
		return nil, fmt.Errorf("vault: reading %s/%s: %s", mount, secret, res.Status)
	}
	var body struct {
		Data struct {
			Data map[string]any `json:"data"`
		} `json:"data"`
	}
	if err := json.NewDecoder(res.Body).Decode(&body); err != nil {
		return nil, fmt.Errorf("vault: %s/%s: %w", mount, secret, err)
	}
	val, ok := body.Data.Data[key]
	if !ok {
		return nil, fmt.Errorf("%w: key %s in vault secret %s/%s", ErrNotFound, key, mount, secret)
	}
	s, ok := val.(string)
	if !ok {
		return nil, fmt.Errorf("vault: key %s in %s/%s is not a string", key, mount, secret)
	}
	return []byte(s), nil
}
