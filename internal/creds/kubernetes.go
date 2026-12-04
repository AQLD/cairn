package creds

import (
	"context"
	"crypto/tls"
	"crypto/x509"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"net/http"
	"net/url"
	"os"
	"strings"
	"time"
)

// Kubernetes reads keys of Kubernetes Secrets through the API server, as the
// engine's service account (it needs get on secrets in the namespaces its
// references name; the Helm chart grants that in one namespace). No client
// library: one GET per secret.
type Kubernetes struct {
	API       string // https://host:port
	TokenFile string // re-read on each fetch: projected tokens rotate
	Client    *http.Client
}

const serviceAccountDir = "/var/run/secrets/kubernetes.io/serviceaccount"

// InCluster is the source for the cluster the engine runs in, or an error
// when it does not run in one.
func InCluster() (*Kubernetes, error) {
	host, port := os.Getenv("KUBERNETES_SERVICE_HOST"), os.Getenv("KUBERNETES_SERVICE_PORT")
	if host == "" || port == "" {
		return nil, fmt.Errorf("not running in Kubernetes")
	}
	ca, err := os.ReadFile(serviceAccountDir + "/ca.crt")
	if err != nil {
		return nil, err
	}
	pool := x509.NewCertPool()
	if !pool.AppendCertsFromPEM(ca) {
		return nil, fmt.Errorf("the service account's ca.crt holds no certificate")
	}
	if strings.Contains(host, ":") {
		host = "[" + host + "]"
	}
	return &Kubernetes{
		API:       "https://" + host + ":" + port,
		TokenFile: serviceAccountDir + "/token",
		Client: &http.Client{Timeout: 10 * time.Second, Transport: &http.Transport{
			TLSClientConfig: &tls.Config{RootCAs: pool, MinVersion: tls.VersionTLS12},
		}},
	}, nil
}

// Check: NAMESPACE/SECRET/KEY, each part a Kubernetes name.
func (k *Kubernetes) Check(path string) error {
	_, _, _, err := splitK8s(path)
	return err
}

func splitK8s(path string) (ns, name, key string, err error) {
	parts := strings.Split(path, "/")
	if len(parts) != 3 || parts[0] == "" || parts[1] == "" || parts[2] == "" {
		return "", "", "", fmt.Errorf("k8s reference %q: want NAMESPACE/SECRET/KEY", path)
	}
	for _, p := range parts {
		if len(p) > 253 || strings.Trim(p, "abcdefghijklmnopqrstuvwxyzABCDEFGHIJKLMNOPQRSTUVWXYZ0123456789-._") != "" {
			return "", "", "", fmt.Errorf("k8s reference %q: %q is not a Kubernetes name", path, p)
		}
	}
	return parts[0], parts[1], parts[2], nil
}

// Fetch reads one key of one Secret.
func (k *Kubernetes) Fetch(ctx context.Context, path string) ([]byte, error) {
	ns, name, key, err := splitK8s(path)
	if err != nil {
		return nil, err
	}
	token, err := os.ReadFile(k.TokenFile)
	if err != nil {
		return nil, fmt.Errorf("service account token: %w", err)
	}
	u := k.API + "/api/v1/namespaces/" + url.PathEscape(ns) + "/secrets/" + url.PathEscape(name)
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, u, nil)
	if err != nil {
		return nil, err
	}
	req.Header.Set("Authorization", "Bearer "+strings.TrimSpace(string(token)))
	req.Header.Set("Accept", "application/json")
	res, err := k.Client.Do(req)
	if err != nil {
		return nil, fmt.Errorf("kubernetes: %w", err)
	}
	defer res.Body.Close()
	switch res.StatusCode {
	case http.StatusOK:
	case http.StatusNotFound:
		return nil, fmt.Errorf("%w: secret %s/%s", ErrNotFound, ns, name)
	default:
		return nil, fmt.Errorf("kubernetes: reading secret %s/%s: %s", ns, name, res.Status)
	}
	var sec struct {
		Data map[string]string `json:"data"`
	}
	if err := json.NewDecoder(res.Body).Decode(&sec); err != nil {
		return nil, fmt.Errorf("kubernetes: secret %s/%s: %w", ns, name, err)
	}
	enc, ok := sec.Data[key]
	if !ok {
		return nil, fmt.Errorf("%w: key %s in secret %s/%s", ErrNotFound, key, ns, name)
	}
	v, err := base64.StdEncoding.DecodeString(enc)
	if err != nil {
		return nil, fmt.Errorf("kubernetes: secret %s/%s key %s: %w", ns, name, key, err)
	}
	return v, nil
}
