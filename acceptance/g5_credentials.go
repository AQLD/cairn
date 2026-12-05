package acceptance

import (
	"encoding/base64"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"github.com/AQLD/cairn/client"
	"github.com/AQLD/cairn/internal/creds"
	"github.com/AQLD/cairn/internal/engine"
)

// G5.13: each user's own credentials, kept where the company keeps secrets
// (here a fake Kubernetes API standing in for the cluster's), used by that
// user's workspaces only. Cairn stores references, never values.

// fakeKube serves Secrets the way the Kubernetes API does, to the engine's
// service account token only.
type fakeKube struct {
	mu      sync.Mutex
	secrets map[string]map[string]string // "ns/name" -> key -> value
	reads   int
}

func (k *fakeKube) set(ns, name, key, value string) {
	k.mu.Lock()
	defer k.mu.Unlock()
	if k.secrets[ns+"/"+name] == nil {
		k.secrets[ns+"/"+name] = map[string]string{}
	}
	k.secrets[ns+"/"+name][key] = value
}

// userCredentials sets up a secret world (G5.9's test servers) whose engine
// reads users' credentials from a fake Kubernetes API, with authentication
// on. The credentials cache for ttl.
func userCredentials(e *Env, ttl time.Duration) (*secretWorld, *fakeKube) {
	e.T.Helper()
	kube := &fakeKube{secrets: map[string]map[string]string{}}
	srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "Bearer engine-sa-token" {
			http.Error(w, "forbidden", http.StatusForbidden)
			return
		}
		parts := strings.Split(strings.TrimPrefix(r.URL.Path, "/api/v1/namespaces/"), "/")
		if len(parts) != 3 || parts[1] != "secrets" {
			http.NotFound(w, r)
			return
		}
		kube.mu.Lock()
		kube.reads++
		data, ok := kube.secrets[parts[0]+"/"+parts[2]]
		enc := map[string]string{}
		for k, v := range data {
			enc[k] = base64.StdEncoding.EncodeToString([]byte(v))
		}
		kube.mu.Unlock()
		if !ok {
			http.NotFound(w, r)
			return
		}
		_ = json.NewEncoder(w).Encode(map[string]any{"data": enc})
	}))
	e.T.Cleanup(srv.Close)
	tokenFile := filepath.Join(e.T.TempDir(), "token")
	e.Must(os.WriteFile(tokenFile, []byte("engine-sa-token\n"), 0o600))
	sources := creds.NewSources(ttl)
	sources.Add("k8s", &creds.Kubernetes{API: srv.URL, TokenFile: tokenFile, Client: srv.Client()})

	w := newSecretWorld(e)
	world := e.configure
	e.configure = func(c *engine.Config) {
		world(c)
		c.Credentials = sources
	}
	withAuth(e)
	return w, kube
}

// twoUsers gives alice and bob their own GITHUB_TOKEN, each in its own
// Kubernetes Secret, and a workspace each made by the company's app.
func twoUsers(e *Env, w *secretWorld, kube *fakeKube) (app *client.Client, alice, bob *client.Workspace, aliceValue, bobValue string) {
	e.T.Helper()
	aliceValue, bobValue = secretValue(), secretValue()
	kube.set("agents", "alice-github", "token", aliceValue)
	kube.set("agents", "bob-github", "token", bobValue)
	_, err := e.C.SetCredential(e.Ctx, "alice@corp.example", "GITHUB_TOKEN", "k8s://agents/alice-github/token", []string{w.allowedIP})
	e.Must(err)
	_, err = e.C.SetCredential(e.Ctx, "bob@corp.example", "GITHUB_TOKEN", "k8s://agents/bob-github/token", []string{w.allowedIP})
	e.Must(err)
	app, _ = keyClient(e, "company-app", "write")
	alice, err = app.CreateWorkspace(e.Ctx, client.CreateWorkspace{Name: "alice", User: "alice@corp.example", Secrets: []string{"GITHUB_TOKEN"}})
	e.Must(err)
	bob, err = app.CreateWorkspace(e.Ctx, client.CreateWorkspace{Name: "bob", User: "bob@corp.example", Secrets: []string{"GITHUB_TOKEN"}})
	e.Must(err)
	return app, alice, bob, aliceValue, bobValue
}

// sentWith calls the allowed test server from a workspace with
// "Authorization: Bearer $GITHUB_TOKEN" and returns what the server saw.
func sentWith(e *Env, w *secretWorld, ws string) string {
	e.T.Helper()
	out, ok := call(e, ws, "https://"+w.allowedIP+":8443/", map[string]string{"Authorization": "Bearer $GITHUB_TOKEN"})
	if !ok {
		e.T.Fatalf("request from %s through the proxy failed: %s", ws, out)
	}
	return out
}

func init() {
	register("G5.13.1", func(e *Env) {
		w, kube := userCredentials(e, time.Minute)
		_, alice, bob, aliceValue, bobValue := twoUsers(e, w, kube)
		for _, c := range []struct {
			ws          *client.Workspace
			mine, other string
		}{{alice, aliceValue, bobValue}, {bob, bobValue, aliceValue}} {
			ph := strings.TrimSpace(e.Sh(c.ws.ID, `printf %s "$GITHUB_TOKEN"`))
			if !strings.HasPrefix(ph, "cairn-secret-") {
				e.T.Fatalf("%s's GITHUB_TOKEN is %q, want a placeholder", c.ws.Name, ph)
			}
			got := sentWith(e, w, c.ws.ID)
			if !strings.Contains(got, sha("Bearer "+c.mine)) {
				e.T.Fatalf("%s's request did not carry %s's own token (server saw %s)", c.ws.Name, c.ws.Name, got)
			}
			if strings.Contains(got, sha("Bearer "+c.other)) {
				e.T.Fatalf("%s's request carried the other user's token", c.ws.Name)
			}
		}
	})

	register("G5.13.2", func(e *Env) {
		w, kube := userCredentials(e, time.Minute)
		app, _, bob, aliceValue, bobValue := twoUsers(e, w, kube)
		// bob's agent only ever sends bob's token, whatever it does
		got := sentWith(e, w, bob.ID)
		if strings.Contains(got, sha("Bearer "+aliceValue)) || !strings.Contains(got, sha("Bearer "+bobValue)) {
			e.T.Fatalf("bob's agent sent %s, want bob's token only", got)
		}
		// a user with no credential of that name, and no shared one, gets none
		_, err := app.CreateWorkspace(e.Ctx, client.CreateWorkspace{Name: "carol", User: "carol@corp.example", Secrets: []string{"GITHUB_TOKEN"}})
		e.ErrCode(err, "invalid_argument")
		// and a workspace with no user uses nobody's
		_, err = app.CreateWorkspace(e.Ctx, client.CreateWorkspace{Name: "nobody", Secrets: []string{"GITHUB_TOKEN"}})
		e.ErrCode(err, "invalid_argument")
		// bob's own key cannot make a workspace for alice, so cannot reach her token
		k, err := e.C.CreateUserKey(e.Ctx, "bob-agent", "write", "bob@corp.example")
		e.Must(err)
		url, _ := e.endpoint()
		bobKey := client.New(url, k.Token)
		_, err = bobKey.CreateWorkspace(e.Ctx, client.CreateWorkspace{Name: "as-alice", User: "alice@corp.example", Secrets: []string{"GITHUB_TOKEN"}})
		e.ErrCode(err, "invalid_argument")
	})

	register("G5.13.3", func(e *Env) {
		w, kube := userCredentials(e, time.Minute)
		app, alice, _, aliceValue, bobValue := twoUsers(e, w, kube)
		sentWith(e, w, alice.ID)
		_, err := app.Save(e.Ctx, alice.ID, client.QuickSave)
		e.Must(err)
		if e.Info.Capabilities.FullSave {
			_, err = app.Save(e.Ctx, alice.ID, client.FullSave)
			e.Must(err)
		}
		// nothing Cairn writes holds a value: state, workspaces, saves, logs
		var needles []string
		for _, v := range []string{aliceValue, bobValue} {
			needles = append(needles, v, base64.StdEncoding.EncodeToString([]byte(v)))
		}
		if f := scanFor(e, e.DataDir, needles...); f != "" {
			e.T.Fatalf("a credential's value is in %s", f)
		}
		list, err := e.C.ListCredentials(e.Ctx, "alice@corp.example")
		e.Must(err)
		if len(list) != 1 || list[0].Ref != "k8s://agents/alice-github/token" {
			e.T.Fatalf("alice's credentials: %+v, want the one reference", list)
		}
	})

	register("G5.13.4", func(e *Env) {
		w, kube := userCredentials(e, 500*time.Millisecond)
		_, alice, _, aliceValue, _ := twoUsers(e, w, kube)
		if got := sentWith(e, w, alice.ID); !strings.Contains(got, sha("Bearer "+aliceValue)) {
			e.T.Fatalf("before rotation: %s", got)
		}
		rotated := secretValue()
		kube.set("agents", "alice-github", "token", rotated)
		time.Sleep(time.Second)
		if got := sentWith(e, w, alice.ID); !strings.Contains(got, sha("Bearer "+rotated)) {
			e.T.Fatalf("after the Secret changed, alice's agent still sent the old token (server saw %s)", got)
		}
	})

	register("G5.13.5", func(e *Env) {
		w, kube := userCredentials(e, time.Minute)
		_, alice, bob, _, _ := twoUsers(e, w, kube)
		sentWith(e, w, alice.ID)
		sentWith(e, w, bob.ID)
		evs, err := e.C.Audit(e.Ctx, "", client.EventQuery{Kind: "secret_call", Limit: 1000})
		e.Must(err)
		seen := map[string]bool{}
		for _, ev := range evs {
			user, _ := ev.Data["user"].(string)
			if ev.Data["host"] != w.allowedIP {
				continue
			}
			creds, _ := ev.Data["credentials"].([]any)
			for _, c := range creds {
				m, _ := c.(map[string]any)
				if m["name"] == "GITHUB_TOKEN" && m["kind"] == "user" && m["user"] == user && strings.HasPrefix(m["ref"].(string), "k8s://agents/") {
					seen[user+" "+ev.WorkspaceID] = true
				}
			}
			if !strings.Contains(ev.Summary, "GITHUB_TOKEN of "+user) {
				e.T.Fatalf("the audit line does not say whose credential: %q", ev.Summary)
			}
		}
		if !seen["alice@corp.example "+alice.ID] || !seen["bob@corp.example "+bob.ID] {
			e.T.Fatalf("the audit does not record each user's credential use by workspace and host: %v (%d events)", seen, len(evs))
		}
	})
}

// backends: the engine reads users' credentials from a folder of files, a
// HashiCorp Vault (KV v2) and AWS Secrets Manager, each a fake here, as well
// as Kubernetes (userCredentials).
type backends struct {
	dir   string
	vault map[string]map[string]string // "agents/alice" -> key -> value
	aws   map[string]string            // secret ID -> SecretString
	mu    sync.Mutex
}

func credentialBackends(e *Env) (*secretWorld, *backends) {
	e.T.Helper()
	b := &backends{dir: e.T.TempDir(), vault: map[string]map[string]string{}, aws: map[string]string{}}
	vault := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("X-Vault-Token") != "s.engine" {
			http.Error(w, "permission denied", http.StatusForbidden)
			return
		}
		b.mu.Lock()
		data, ok := b.vault[strings.TrimPrefix(r.URL.Path, "/v1/secret/data/")]
		b.mu.Unlock()
		if !ok {
			http.NotFound(w, r)
			return
		}
		_ = json.NewEncoder(w).Encode(map[string]any{"data": map[string]any{"data": data}})
	}))
	e.T.Cleanup(vault.Close)
	aws := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("X-Amz-Target") != "secretsmanager.GetSecretValue" || !strings.HasPrefix(r.Header.Get("Authorization"), "AWS4-HMAC-SHA256 Credential=AKIAENGINE/") {
			http.Error(w, `{"__type":"UnrecognizedClientException"}`, http.StatusBadRequest)
			return
		}
		var in struct{ SecretId string }
		_ = json.NewDecoder(r.Body).Decode(&in)
		b.mu.Lock()
		v, ok := b.aws[in.SecretId]
		b.mu.Unlock()
		if !ok {
			w.WriteHeader(http.StatusBadRequest)
			_, _ = w.Write([]byte(`{"__type":"com.amazonaws.secretsmanager#ResourceNotFoundException"}`))
			return
		}
		_ = json.NewEncoder(w).Encode(map[string]string{"SecretString": v})
	}))
	e.T.Cleanup(aws.Close)
	sources := creds.NewSources(time.Minute)
	sources.Add("file", &creds.Files{Dir: b.dir})
	sources.Add("vault", &creds.Vault{Addr: vault.URL, Token: "s.engine", Client: vault.Client()})
	sources.Add("aws-sm", &creds.AWSSecrets{AccessKey: "AKIAENGINE", SecretKey: "engine-secret", Endpoint: aws.URL, Client: aws.Client()})
	w := newSecretWorld(e)
	world := e.configure
	e.configure = func(c *engine.Config) {
		world(c)
		c.Credentials = sources
	}
	withAuth(e)
	return w, b
}

// aliceSends gives alice GITHUB_TOKEN at ref, makes her a workspace and
// returns what the test server received from it.
func aliceSends(e *Env, w *secretWorld, ref, value string) string {
	e.T.Helper()
	_, err := e.C.SetCredential(e.Ctx, "alice@corp.example", "GITHUB_TOKEN", ref, []string{w.allowedIP})
	e.Must(err)
	app, _ := keyClient(e, "company-app", "write")
	ws, err := app.CreateWorkspace(e.Ctx, client.CreateWorkspace{Name: "alice", User: "alice@corp.example", Secrets: []string{"GITHUB_TOKEN"}})
	e.Must(err)
	if strings.Contains(e.Sh(ws.ID, `printf %s "$GITHUB_TOKEN"`), value) {
		e.T.Fatal("the workspace holds the token")
	}
	return sentWith(e, w, ws.ID)
}

func init() {
	register("G5.13.6", func(e *Env) {
		w, b := credentialBackends(e)
		value := secretValue()
		e.Must(os.MkdirAll(filepath.Join(b.dir, "alice"), 0o700))
		e.Must(os.WriteFile(filepath.Join(b.dir, "alice", "github"), []byte(value+"\n"), 0o600))
		if got := aliceSends(e, w, "file://alice/github", value); !strings.Contains(got, sha("Bearer "+value)) {
			e.T.Fatalf("the file's token was not sent: %s", got)
		}
		// a reference out of the folder is refused when it is set
		for _, bad := range []string{"file://../../etc/shadow", "file:///etc/shadow"} {
			if _, err := e.C.SetCredential(e.Ctx, "bob@corp.example", "X", bad, []string{w.allowedIP}); err == nil {
				e.T.Fatalf("%s accepted", bad)
			}
		}
	})

	register("G5.13.7", func(e *Env) {
		w, b := credentialBackends(e)
		value := secretValue()
		b.mu.Lock()
		b.vault["agents/alice"] = map[string]string{"github_token": value}
		b.mu.Unlock()
		if got := aliceSends(e, w, "vault://secret/agents/alice#github_token", value); !strings.Contains(got, sha("Bearer "+value)) {
			e.T.Fatalf("Vault's token was not sent: %s", got)
		}
	})

	register("G5.13.8", func(e *Env) {
		w, b := credentialBackends(e)
		value := secretValue()
		b.mu.Lock()
		b.aws["agents/alice"] = `{"github_token":"` + value + `"}`
		b.mu.Unlock()
		if got := aliceSends(e, w, "aws-sm://eu-west-1/agents/alice#github_token", value); !strings.Contains(got, sha("Bearer "+value)) {
			e.T.Fatalf("AWS Secrets Manager's token was not sent: %s", got)
		}
	})
}
