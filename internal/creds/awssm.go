package creds

import (
	"bytes"
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"os"
	"sort"
	"strings"
	"time"
)

// AWSSecrets reads AWS Secrets Manager secrets:
// aws-sm://REGION/SECRET_ID reads the secret's string, and
// aws-sm://REGION/SECRET_ID#KEY reads KEY of a JSON secret
// (aws-sm://eu-west-1/agents/alice#github_token). The engine signs with the
// standard environment's keys (AWS_ACCESS_KEY_ID, AWS_SECRET_ACCESS_KEY,
// AWS_SESSION_TOKEN); AWS_ENDPOINT_URL_SECRETS_MANAGER points it at another
// endpoint (a VPC endpoint, or a test server).
type AWSSecrets struct {
	AccessKey, SecretKey, SessionToken string
	// Endpoint overrides https://secretsmanager.REGION.amazonaws.com.
	Endpoint string
	Client   *http.Client
	Now      func() time.Time
}

// AWSSecretsFromEnv is the source the environment configures, or nil when
// it has no AWS keys. Keys of its own (CAIRN_CREDENTIALS_AWS_ACCESS_KEY_ID,
// _SECRET_ACCESS_KEY, _SESSION_TOKEN) come first: the standard AWS_* ones
// may be an S3 save store's, for a store that is not AWS.
func AWSSecretsFromEnv() *AWSSecrets {
	prefix := "CAIRN_CREDENTIALS_"
	if os.Getenv(prefix+"AWS_ACCESS_KEY_ID") == "" {
		prefix = ""
	}
	ak, sk := os.Getenv(prefix+"AWS_ACCESS_KEY_ID"), os.Getenv(prefix+"AWS_SECRET_ACCESS_KEY")
	if ak == "" || sk == "" {
		return nil
	}
	return &AWSSecrets{AccessKey: ak, SecretKey: sk, SessionToken: os.Getenv(prefix + "AWS_SESSION_TOKEN"),
		Endpoint: os.Getenv("AWS_ENDPOINT_URL_SECRETS_MANAGER"), Client: &http.Client{Timeout: 10 * time.Second}}
}

func splitAWS(p string) (region, id, key string, err error) {
	where, key, _ := strings.Cut(p, "#")
	region, id, ok := strings.Cut(where, "/")
	if !ok || region == "" || id == "" || strings.Trim(region, "abcdefghijklmnopqrstuvwxyz0123456789-") != "" {
		return "", "", "", fmt.Errorf("aws-sm reference %q: want REGION/SECRET_ID or REGION/SECRET_ID#KEY, e.g. aws-sm://eu-west-1/agents/alice#github_token", p)
	}
	return region, id, key, nil
}

// Check: REGION/SECRET_ID[#KEY].
func (a *AWSSecrets) Check(p string) error {
	_, _, _, err := splitAWS(p)
	return err
}

// Fetch calls GetSecretValue for the secret's current version.
func (a *AWSSecrets) Fetch(ctx context.Context, p string) ([]byte, error) {
	region, id, key, err := splitAWS(p)
	if err != nil {
		return nil, err
	}
	endpoint := a.Endpoint
	if endpoint == "" {
		endpoint = "https://secretsmanager." + region + ".amazonaws.com"
	}
	body, _ := json.Marshal(map[string]string{"SecretId": id})
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, strings.TrimSuffix(endpoint, "/")+"/", bytes.NewReader(body))
	if err != nil {
		return nil, err
	}
	req.Header.Set("Content-Type", "application/x-amz-json-1.1")
	req.Header.Set("X-Amz-Target", "secretsmanager.GetSecretValue")
	now := time.Now
	if a.Now != nil {
		now = a.Now
	}
	signV4(req, body, "secretsmanager", region, a.AccessKey, a.SecretKey, a.SessionToken, now())
	client := a.Client
	if client == nil {
		client = http.DefaultClient
	}
	res, err := client.Do(req)
	if err != nil {
		return nil, fmt.Errorf("aws secrets manager: %w", err)
	}
	defer res.Body.Close()
	data, _ := io.ReadAll(io.LimitReader(res.Body, 1<<20))
	if res.StatusCode != http.StatusOK {
		var e struct {
			Type string `json:"__type"`
		}
		_ = json.Unmarshal(data, &e)
		if strings.HasSuffix(e.Type, "ResourceNotFoundException") {
			return nil, fmt.Errorf("%w: aws secret %s", ErrNotFound, id)
		}
		return nil, fmt.Errorf("aws secrets manager: reading %s: %s %s", id, res.Status, e.Type)
	}
	var out struct {
		SecretString *string `json:"SecretString"`
	}
	if err := json.Unmarshal(data, &out); err != nil || out.SecretString == nil {
		return nil, fmt.Errorf("aws secrets manager: %s has no string value", id)
	}
	if key == "" {
		return []byte(*out.SecretString), nil
	}
	var fields map[string]any
	if err := json.Unmarshal([]byte(*out.SecretString), &fields); err != nil {
		return nil, fmt.Errorf("aws secrets manager: %s is not JSON, so #%s cannot be read from it", id, key)
	}
	v, ok := fields[key].(string)
	if !ok {
		return nil, fmt.Errorf("%w: key %s in aws secret %s", ErrNotFound, key, id)
	}
	return []byte(v), nil
}

// signV4 signs req with AWS Signature Version 4 (host, x-amz-date and, with
// a session token, x-amz-security-token; the payload's hash).
func signV4(req *http.Request, body []byte, service, region, ak, sk, token string, t time.Time) {
	t = t.UTC()
	amzDate := t.Format("20060102T150405Z")
	day := t.Format("20060102")
	req.Header.Set("X-Amz-Date", amzDate)
	if token != "" {
		req.Header.Set("X-Amz-Security-Token", token)
	}
	names := []string{"host", "x-amz-date"}
	if token != "" {
		names = append(names, "x-amz-security-token")
	}
	sort.Strings(names)
	var ch strings.Builder
	for _, h := range names {
		v := req.Header.Get(h)
		if h == "host" {
			v = req.URL.Host
		}
		ch.WriteString(h + ":" + strings.TrimSpace(v) + "\n")
	}
	signed := strings.Join(names, ";")
	path := req.URL.EscapedPath()
	if path == "" {
		path = "/"
	}
	payload := sha256.Sum256(body)
	canonical := strings.Join([]string{req.Method, path, req.URL.RawQuery, ch.String(), signed, hex.EncodeToString(payload[:])}, "\n")
	scope := day + "/" + region + "/" + service + "/aws4_request"
	sum := sha256.Sum256([]byte(canonical))
	toSign := "AWS4-HMAC-SHA256\n" + amzDate + "\n" + scope + "\n" + hex.EncodeToString(sum[:])
	k := hmacSum([]byte("AWS4"+sk), day)
	k = hmacSum(k, region)
	k = hmacSum(k, service)
	k = hmacSum(k, "aws4_request")
	req.Header.Set("Authorization", fmt.Sprintf("AWS4-HMAC-SHA256 Credential=%s/%s, SignedHeaders=%s, Signature=%s", ak, scope, signed, hex.EncodeToString(hmacSum(k, toSign))))
}

func hmacSum(key []byte, data string) []byte {
	h := hmac.New(sha256.New, key)
	h.Write([]byte(data))
	return h.Sum(nil)
}
