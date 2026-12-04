package acceptance

import (
	"encoding/csv"
	"encoding/json"
	"io"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"time"

	"github.com/AQLD/cairn/client"
	"github.com/AQLD/cairn/internal/engine"
)

// G5.8: every API action is recorded with the key that made it.

// auditOf returns the audit's events, optionally for one key.
func auditOf(e *Env, key string) []client.Event {
	e.T.Helper()
	evs, err := e.C.Audit(e.Ctx, key, client.EventQuery{Limit: 1000})
	e.Must(err)
	return evs
}

// keyed reports whether events hold one of kind in ws by key.
func keyed(evs []client.Event, kind, ws, key string) bool {
	for _, ev := range evs {
		if ev.Kind == kind && ev.WorkspaceID == ws && ev.Key == key {
			return true
		}
	}
	return false
}

func init() {
	register("G5.8.1", func(e *Env) {
		withAuth(e)
		a, ka := keyClient(e, "agent-a", "write")
		b, kb := keyClient(e, "agent-b", "write")
		wa, err := a.CreateWorkspace(e.Ctx, client.CreateWorkspace{Name: "a"})
		e.Must(err)
		_, err = a.Run(e.Ctx, wa.ID, "echo", "from-a")
		e.Must(err)
		wb, err := b.CreateWorkspace(e.Ctx, client.CreateWorkspace{Name: "b"})
		e.Must(err)
		e.Must(b.WriteFile(e.Ctx, wb.ID, "f.txt", []byte("x")))
		_, err = b.Save(e.Ctx, wb.ID, client.QuickSave)
		e.Must(err)
		e.Sh(wa.ID, "echo by-operator") // the operator's own token
		e.Must(b.DeleteWorkspace(e.Ctx, wb.ID))

		evs := auditOf(e, "")
		for _, want := range []struct{ kind, ws, key string }{
			{"create", wa.ID, ka.ID}, {"exec", wa.ID, ka.ID},
			{"create", wb.ID, kb.ID}, {"file_write", wb.ID, kb.ID}, {"save", wb.ID, kb.ID}, {"delete", wb.ID, kb.ID},
			{"exec", wa.ID, engine.OperatorKey},
		} {
			if !keyed(evs, want.kind, want.ws, want.key) {
				e.T.Fatalf("no %s in %s by %s in the audit: %+v", want.kind, want.ws, want.key, evs)
			}
		}
		// and the workspace's own log says who too
		wevs, err := e.C.Events(e.Ctx, wa.ID, client.EventQuery{})
		e.Must(err)
		if !keyed(wevs, "exec", wa.ID, ka.ID) {
			e.T.Fatalf("the workspace's log does not name the key: %+v", wevs)
		}
	})

	register("G5.8.2", func(e *Env) {
		sk := secretsKey(e)
		e.configure = func(c *engine.Config) { c.SecretsKey = sk }
		defer func() { e.configure = nil }()
		withAuth(e)
		a, ka := keyClient(e, "agent-a", "write")
		_, kb := keyClient(e, "agent-b", "write")
		admin, kadm := keyClient(e, "ops", "admin")
		for _, name := range []string{"one", "two"} {
			ws, err := a.CreateWorkspace(e.Ctx, client.CreateWorkspace{Name: name})
			e.Must(err)
			_, err = a.Run(e.Ctx, ws.ID, "true")
			e.Must(err)
		}
		// one key's actions across its workspaces, and nobody else's
		mine := auditOf(e, ka.ID)
		if len(mine) < 4 {
			e.T.Fatalf("agent-a's audit: %+v", mine)
		}
		for _, ev := range mine {
			if ev.Key != ka.ID {
				e.T.Fatalf("filtered audit holds %s's action: %+v", ev.Key, ev)
			}
		}
		// engine actions by who made them
		_, err := admin.SetSecret(e.Ctx, "X", "v", []string{"example.com"})
		e.Must(err)
		e.Must(admin.RevokeKey(e.Ctx, kb.ID))
		all := auditOf(e, "")
		if !keyed(all, "key_create", "", engine.OperatorKey) {
			e.T.Fatalf("key creation by the operator is not in the audit: %+v", all)
		}
		if !keyed(all, "secret_set", "", kadm.ID) {
			e.T.Fatalf("the secret set by the admin key is not in the audit: %+v", all)
		}
		if !keyed(all, "key_revoke", "", kadm.ID) {
			e.T.Fatalf("the revocation by the admin key is not in the audit: %+v", all)
		}
		// only admins read it
		_, err = a.Audit(e.Ctx, "", client.EventQuery{})
		e.ErrCode(err, "forbidden")
		reader, _ := keyClient(e, "dashboard", "read")
		_, err = reader.Audit(e.Ctx, "", client.EventQuery{})
		e.ErrCode(err, "forbidden")
		if _, err := admin.Audit(e.Ctx, "", client.EventQuery{}); err != nil {
			e.T.Fatalf("an admin key reading the audit: %v", err)
		}
	})

	register("G5.8.3", func(e *Env) {
		withAuth(e)
		a, ka := keyClient(e, "agent-a", "write")
		ws, err := a.CreateWorkspace(e.Ctx, client.CreateWorkspace{Name: "short-lived"})
		e.Must(err)
		_, err = a.Run(e.Ctx, ws.ID, "echo", "kept")
		e.Must(err)
		e.Must(a.DeleteWorkspace(e.Ctx, ws.ID))
		e.Restart()
		evs := auditOf(e, ka.ID)
		for _, kind := range []string{"create", "exec", "delete"} {
			if !keyed(evs, kind, ws.ID, ka.ID) {
				e.T.Fatalf("after a restart and the workspace's deletion, %s by %s is gone: %+v", kind, ka.ID, evs)
			}
		}
	})

	register("G15.4", func(e *Env) {
		withAuth(e)
		nightly, kn := keyClient(e, "nightly-report", "write")
		adhoc, kh := keyClient(e, "ad-hoc-run", "write")
		ws, err := nightly.CreateWorkspace(e.Ctx, client.CreateWorkspace{Name: "shared-workflow"})
		e.Must(err)
		_, err = nightly.Run(e.Ctx, ws.ID, "sh", "-c", "echo nightly > report.txt")
		e.Must(err)
		_, err = adhoc.Run(e.Ctx, ws.ID, "sh", "-c", "rm report.txt")
		e.Must(err)
		// the ad-hoc run's key goes; its history stays
		e.Must(e.C.RevokeKey(e.Ctx, kh.ID))
		evs := auditOf(e, "")
		who := map[string]string{}
		for _, ev := range evs {
			if ev.Kind == "exec" && ev.WorkspaceID == ws.ID {
				switch {
				case strings.Contains(ev.Summary, "echo nightly"):
					who["write"] = ev.Key
				case strings.Contains(ev.Summary, "rm report.txt"):
					who["delete"] = ev.Key
				}
			}
		}
		Equal(e, "who wrote the report", who["write"], kn.ID)
		Equal(e, "who removed it", who["delete"], kh.ID)
	})
}

func init() {
	register("G5.8.4", func(e *Env) {
		withAuth(e)
		a, ka := keyClient(e, "agent-a", "write")
		b, _ := keyClient(e, "agent-b", "write")
		wa, err := a.CreateWorkspace(e.Ctx, client.CreateWorkspace{Name: "a-work"})
		e.Must(err)
		wb, err := b.CreateWorkspace(e.Ctx, client.CreateWorkspace{Name: "b-work"})
		e.Must(err)
		_, err = a.Run(e.Ctx, wa.ID, "echo", "yesterday")
		e.Must(err)

		// a day later
		e.Clock.Advance(24 * time.Hour)
		since := e.Clock.Now()
		_, err = a.Run(e.Ctx, wa.ID, "echo", "today")
		e.Must(err)
		_, err = b.Run(e.Ctx, wb.ID, "echo", "b today")
		e.Must(err)

		// by time, workspace and key together
		evs, err := e.C.Audit(e.Ctx, ka.ID, client.EventQuery{Since: since, Workspace: wa.ID, Limit: 1000})
		e.Must(err)
		var cmds []string
		for _, ev := range evs {
			if ev.WorkspaceID != wa.ID || ev.Key != ka.ID || ev.Time.Before(since) {
				e.T.Fatalf("audit since %v of %s by %s holds %+v", since, wa.ID, ka.ID, ev)
			}
			if ev.Kind == "exec" {
				cmds = append(cmds, ev.Summary)
			}
		}
		if len(cmds) != 1 || !strings.Contains(cmds[0], "today") {
			e.T.Fatalf("commands in the window: %q, want only today's", cmds)
		}
		// until cuts off the rest
		evs, err = e.C.Audit(e.Ctx, "", client.EventQuery{Until: since, Limit: 1000})
		e.Must(err)
		for _, ev := range evs {
			if !ev.Time.Before(since) {
				e.T.Fatalf("audit until %v holds %+v", since, ev)
			}
		}
		// the CLI: CSV and JSON lines for a SIEM, a table for people
		url, token := e.endpoint()
		cli := func(args ...string) string {
			e.T.Helper()
			cmd := exec.CommandContext(e.Ctx, cairnCLI(e), append([]string{"audit"}, args...)...)
			cmd.Env = append(os.Environ(), "CAIRN_ENDPOINT="+url, "CAIRN_TOKEN="+token, "CAIRN_CONFIG="+filepath.Join(e.T.TempDir(), "none.json"))
			out, err := cmd.Output()
			if err != nil {
				e.T.Fatalf("cairn audit %v: %v", args, err)
			}
			return string(out)
		}
		window := []string{"--since", since.UTC().Format(time.RFC3339Nano), "--kind", "exec"}
		rows, err := csv.NewReader(strings.NewReader(cli(append(window, "--format", "csv")...))).ReadAll()
		e.Must(err)
		if len(rows) != 3 || rows[0][0] != "time" {
			e.T.Fatalf("CSV of today's commands: %q, want a header and two rows", rows)
		}
		for _, r := range rows[1:] {
			if !strings.Contains(r[4], "today") {
				e.T.Fatalf("CSV row from outside the window: %q", r)
			}
		}
		lines := strings.Split(strings.TrimSpace(cli(append(window, "--workspace", wb.ID, "--format", "jsonl")...)), "\n")
		if len(lines) != 1 {
			e.T.Fatalf("JSON lines for b's workspace: %q, want one", lines)
		}
		var ev client.Event
		e.Must(json.Unmarshal([]byte(lines[0]), &ev))
		Equal(e, "the JSON line's workspace", ev.WorkspaceID, wb.ID)
		table := cli(window...)
		if !strings.HasPrefix(table, "TIME") || strings.Count(table, "\n") != 3 {
			e.T.Fatalf("table of today's commands:\n%s", table)
		}
	})
}

func init() {
	register("G5.8.5", func(e *Env) {
		stream := &SyncBuffer{}
		e.configure = func(c *engine.Config) { c.AuditStream = stream }
		defer func() { e.configure = nil }()
		withAuth(e)
		a, ka := keyClient(e, "agent-a", "write")
		ws, err := a.CreateWorkspace(e.Ctx, client.CreateWorkspace{Name: "streamed"})
		e.Must(err)
		_, err = a.Run(e.Ctx, ws.ID, "echo", "hello")
		e.Must(err)
		e.Must(a.WriteFile(e.Ctx, ws.ID, "note.txt", []byte("x")))

		// every action in the audit is in the stream, the same, in order
		want := auditOf(e, "")
		var got []client.Event
		waitFor(e, "the stream to catch up", 10*time.Second, func() bool {
			got = got[:0]
			for _, line := range strings.Split(strings.TrimSpace(stream.String()), "\n") {
				if line == "" {
					continue
				}
				var ev client.Event
				e.Must(json.Unmarshal([]byte(line), &ev))
				got = append(got, ev)
			}
			return len(got) >= len(want)
		})
		if len(want) < 3 {
			e.T.Fatalf("audit holds only %d events: nothing to compare", len(want))
		}
		for i, w := range want {
			g := got[i]
			if g.ID != w.ID || g.Kind != w.Kind || g.Key != w.Key || g.WorkspaceID != w.WorkspaceID || g.Summary != w.Summary {
				e.T.Fatalf("stream event %d = %+v, audit has %+v", i, g, w)
			}
		}
		if !keyed(got, "exec", ws.ID, ka.ID) {
			e.T.Fatalf("the stream does not name agent-a's command by its key: %+v", got)
		}
	})
}

func init() {
	register("G5.8.6", func(e *Env) {
		withAuth(e)
		a, _ := keyClient(e, "agent-a", "write")
		ws, err := a.CreateWorkspace(e.Ctx, client.CreateWorkspace{Name: "audited"})
		e.Must(err)
		_, err = a.Run(e.Ctx, ws.ID, "echo", "secret-looking-output")
		e.Must(err)
		url, _ := e.endpoint()
		get := func(path, token string) (*http.Response, string) {
			e.T.Helper()
			req, err := http.NewRequestWithContext(e.Ctx, http.MethodGet, url+path, nil)
			e.Must(err)
			if token != "" {
				req.Header.Set("Authorization", "Bearer "+token)
			}
			res, err := http.DefaultClient.Do(req)
			e.Must(err)
			defer res.Body.Close()
			b, _ := io.ReadAll(res.Body)
			return res, string(b)
		}

		// the page and its script load without a token and hold no data
		page, html := get("/audit", "")
		Equal(e, "the page's status", page.StatusCode, http.StatusOK)
		if !strings.HasPrefix(page.Header.Get("Content-Type"), "text/html") || !strings.Contains(html, "audit.js") {
			e.T.Fatalf("/audit is not the audit page: %s %q", page.Header.Get("Content-Type"), html[:min(len(html), 200)])
		}
		js, script := get("/audit.js", "")
		Equal(e, "the script's status", js.StatusCode, http.StatusOK)
		for _, body := range []string{html, script} {
			if strings.Contains(body, ws.ID) || strings.Contains(body, "secret-looking-output") {
				e.T.Fatal("the audit page carries audit data without a token")
			}
		}
		// values are shown as text, never as markup, and only this engine's script runs
		if strings.Contains(script, "innerHTML") || strings.Contains(script, "insertAdjacentHTML") || !strings.Contains(script, "textContent") {
			e.T.Fatal("the audit script writes values as HTML")
		}
		csp := page.Header.Get("Content-Security-Policy")
		for _, want := range []string{"script-src 'self'", "frame-ancestors 'none'", "connect-src 'self'"} {
			if !strings.Contains(csp, want) {
				e.T.Fatalf("the page's Content-Security-Policy %q lacks %s", csp, want)
			}
		}
		Equal(e, "nosniff", page.Header.Get("X-Content-Type-Options"), "nosniff")

		// the data behind it still needs an admin
		res, _ := get("/v1/audit", "")
		Equal(e, "the audit without a token", res.StatusCode, http.StatusUnauthorized)
		_, k := keyClient(e, "reader", "write")
		res, _ = get("/v1/audit", k.Token)
		Equal(e, "the audit with a write key", res.StatusCode, http.StatusForbidden)
		_, adm := keyClient(e, "ops", "admin")
		res, body := get("/v1/audit?since=1h&workspace="+ws.ID, adm.Token)
		Equal(e, "the audit with an admin key", res.StatusCode, http.StatusOK)
		if !strings.Contains(body, "secret-looking-output") {
			e.T.Fatalf("the admin's audit lacks the command: %s", body)
		}
		// nothing else opened up without a token
		res, _ = get("/v1/workspaces", "")
		Equal(e, "workspaces without a token", res.StatusCode, http.StatusUnauthorized)
	})
}
