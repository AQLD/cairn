package acceptance

import (
	"database/sql"
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"time"

	"github.com/AQLD/cairn/client"
	"github.com/AQLD/cairn/internal/engine"
)

// G5.14: what the workspaces of each key and user may be given is the
// platform team's call, in one file they apply (docs/design/policy.md).

// apply makes doc the policy in force, as the operator.
func apply(e *Env, doc client.PolicyDocument) *client.ApplyResult {
	e.T.Helper()
	res, err := e.C.ApplyPolicy(e.Ctx, doc, "")
	e.Must(err)
	return res
}

// refusedBy checks a policy refusal: forbidden, naming what and whose entry.
func refusedBy(e *Env, err error, what, policy string) {
	e.T.Helper()
	e.ErrCode(err, "forbidden")
	if msg := err.Error(); !strings.Contains(msg, what) || !strings.Contains(msg, policy) {
		e.T.Fatalf("refusal %q: want it to name %q and %q", msg, what, policy)
	}
}

func policyAudit(e *Env, key, kind string) []client.Event {
	e.T.Helper()
	evs, err := e.C.Audit(e.Ctx, key, client.EventQuery{Kind: kind, Limit: 1000})
	e.Must(err)
	return evs
}

func workspaceCount(e *Env) int {
	e.T.Helper()
	list, err := e.C.ListWorkspaces(e.Ctx)
	e.Must(err)
	return len(list)
}

// cliAs runs the cairn CLI with a token.
func cliAs(e *Env, token string, args ...string) (string, error) {
	e.T.Helper()
	url, _ := e.endpoint()
	cmd := exec.CommandContext(e.Ctx, cairnCLI(e), args...)
	cmd.Env = append(os.Environ(), "CAIRN_ENDPOINT="+url, "CAIRN_TOKEN="+token, "CAIRN_WORKSPACE=", "CAIRN_CONFIG="+e.T.TempDir()+"/none.json")
	cmd.Stdin = strings.NewReader("") // no terminal: apply needs --yes
	out, err := cmd.CombinedOutput()
	return strings.TrimSpace(string(out)), err
}

func init() {
	register("G5.14.1", func(e *Env) {
		withAuth(e)
		key := secretsKey(e)
		e.RestartWith(func(c *engine.Config) { c.SecretsKey = key })
		_, err := e.C.SetSecret(e.Ctx, "TICKETS_TOKEN", "t0ken-value", []string{"10.9.9.9"})
		e.Must(err)
		_, err = e.C.SetSecret(e.Ctx, "OTHER_TOKEN", "other-value", []string{"other.test"})
		e.Must(err)
		agent, k := keyClient(e, "alice-agent", "write")
		const mcpURL = "http://10.9.9.9/mcp"
		apply(e, client.PolicyDocument{Version: 1, Keys: map[string]client.Policy{"alice-agent": {
			Hosts:       []string{"allowed.test"},
			MCP:         []client.MCPGrant{{URL: mcpURL, Tools: []string{"search_tickets"}}},
			Credentials: []string{"TICKETS_TOKEN"},
		}}})

		ws, err := agent.CreateWorkspace(e.Ctx, client.CreateWorkspace{Name: "within",
			Egress: []string{"allowed.test"},
			MCP:    []client.MCPServer{{Name: "tickets", URL: mcpURL, Tools: []string{"search_tickets"}, Secret: "TICKETS_TOKEN"}}})
		e.Must(err)
		Equal(e, "a workspace within the policy", ws.State, "running")
		before := workspaceCount(e)

		tickets := func(tools ...string) []client.MCPServer {
			return []client.MCPServer{{Name: "tickets", URL: mcpURL, Tools: tools}}
		}
		policy := "key alice-agent (" + k.ID + ")"
		for _, c := range []struct {
			what string
			req  client.CreateWorkspace
		}{
			{"host other.test", client.CreateWorkspace{Egress: []string{"allowed.test", "other.test"}}},
			{"host *.allowed.test", client.CreateWorkspace{Egress: []string{"*.allowed.test"}}},
			{"no allow-list", client.CreateWorkspace{Network: true}},
			{"MCP server wiki", client.CreateWorkspace{MCP: []client.MCPServer{{Name: "wiki", URL: "http://10.9.9.10/mcp", Tools: []string{"search"}}}}},
			{"tool close_ticket", client.CreateWorkspace{MCP: tickets("search_tickets", "close_ticket")}},
			{`every tool ("*")`, client.CreateWorkspace{MCP: tickets("*")}},
			{"credential OTHER_TOKEN", client.CreateWorkspace{Egress: []string{"allowed.test"}, Secrets: []string{"OTHER_TOKEN"}}},
			{"Docker", client.CreateWorkspace{Docker: true}},
		} {
			_, err := agent.CreateWorkspace(e.Ctx, c.req)
			refusedBy(e, err, c.what, policy)
		}
		Equal(e, "workspaces after the refusals", workspaceCount(e), before)
		evs := policyAudit(e, k.ID, "policy_refused")
		Equal(e, "refusals in the audit", len(evs), 8)
		for _, ev := range evs {
			if ev.Key != k.ID || ev.Error == "" || ev.Data["operation"] != "create" || ev.Data["policy"] != "keys[alice-agent]" {
				e.T.Fatalf("refusal recorded as %+v", ev)
			}
		}
	})

	register("G5.14.2", func(e *Env) {
		withAuth(e)
		app, appKey := keyClient(e, "company-app", "write")
		k, err := e.C.CreateUserKey(e.Ctx, "alice-agent", "write", "alice@corp.example")
		e.Must(err)
		url, _ := e.endpoint()
		alice := client.New(url, k.Token)
		doc := client.PolicyDocument{Version: 1,
			Default: &client.Policy{Hosts: []string{"pypi.org"}},
			Users:   map[string]client.Policy{"alice@corp.example": {Hosts: []string{"*"}}}}
		apply(e, doc)

		// alice's entry grants what the default does not (the open network),
		// to her own key and to the app acting for her
		_, err = alice.CreateWorkspace(e.Ctx, client.CreateWorkspace{Name: "hers", Network: true})
		e.Must(err)
		_, err = app.CreateWorkspace(e.Ctx, client.CreateWorkspace{Name: "for-alice", Network: true, User: "alice@corp.example"})
		e.Must(err)
		// and refuses, whichever key, what it does not grant
		_, err = alice.CreateWorkspace(e.Ctx, client.CreateWorkspace{Docker: true})
		refusedBy(e, err, "Docker", "user alice@corp.example")
		_, err = app.CreateWorkspace(e.Ctx, client.CreateWorkspace{Docker: true, User: "alice@corp.example"})
		refusedBy(e, err, "Docker", "user alice@corp.example")
		// bob has no entry: the default
		_, err = app.CreateWorkspace(e.Ctx, client.CreateWorkspace{Network: true, User: "bob@corp.example"})
		refusedBy(e, err, "no allow-list", "the default policy")
		Equal(e, "workspaces after the refusals", workspaceCount(e), 2)
		Equal(e, "the app key's refusals on record", len(policyAudit(e, appKey.ID, "policy_refused")), 2)

		// an entry for the app's key bounds what it gives anyone, alice too
		doc.Keys = map[string]client.Policy{"company-app": {Hosts: []string{"pypi.org"}}}
		apply(e, doc)
		_, err = app.CreateWorkspace(e.Ctx, client.CreateWorkspace{Network: true, User: "alice@corp.example"})
		refusedBy(e, err, "no allow-list", "key company-app")
		_, err = alice.CreateWorkspace(e.Ctx, client.CreateWorkspace{Name: "hers-2", Network: true})
		e.Must(err)
	})

	register("G5.14.3", func(e *Env) {
		withAuth(e)
		withObjectStore(e)
		ws, err := e.C.CreateWorkspace(e.Ctx, client.CreateWorkspace{Name: "open-net", Network: true})
		e.Must(err)
		e.Write(ws.ID, "work.txt", "x")
		sv := e.Save(ws.ID)
		keys := func() (narrow, wide *client.Client, narrowID string) {
			narrow, k := keyClient(e, "narrow", "write")
			wide, _ = keyClient(e, "wide", "write")
			apply(e, client.PolicyDocument{Version: 1, Keys: map[string]client.Policy{
				"narrow": {Hosts: []string{"pypi.org"}},
				"wide":   {Hosts: []string{"*"}},
			}})
			return narrow, wide, k.ID
		}
		narrow, wide, narrowID := keys()

		_, err = narrow.Copy(e.Ctx, sv.ID, 2)
		refusedBy(e, err, "no allow-list", "key narrow")
		Equal(e, "workspaces after a refused copy", workspaceCount(e), 1)
		evs := policyAudit(e, narrowID, "policy_refused")
		if len(evs) != 1 || evs[0].Data["operation"] != "copy" || evs[0].WorkspaceID != ws.ID {
			e.T.Fatalf("refused copy recorded as %+v", evs)
		}
		copies, err := wide.Copy(e.Ctx, sv.ID, 1)
		e.Must(err)
		Equal(e, "a copy by a key allowed the open network", copies[0].Network, true)

		// the server is lost; a new one adopts the workspace from the bucket
		e.Must(e.Engine.SyncRemote(e.Ctx))
		_ = e.Engine.StopAll(e.Ctx)
		e.stop()
		lost := e.DataDir
		e.T.Cleanup(func() { unmountAll(lost) })
		e.DataDir = e.T.TempDir()
		e.start()
		e.Clock.Advance(engine.DefaultLeaseTTL + time.Second)
		narrow, wide, narrowID = keys() // keys and the policy lived on the lost server
		_, err = narrow.ResumeWith(e.Ctx, sv.ID, client.ResumeOptions{Adopt: true})
		refusedBy(e, err, "no allow-list", "key narrow")
		Equal(e, "workspaces after a refused adopt", workspaceCount(e), 0)
		evs = policyAudit(e, narrowID, "policy_refused")
		if len(evs) != 1 || evs[0].Data["operation"] != "adopt" {
			e.T.Fatalf("refused adopt recorded as %+v", evs)
		}
		got, err := wide.ResumeWith(e.Ctx, sv.ID, client.ResumeOptions{Adopt: true})
		e.Must(err)
		Equal(e, "adopted under its own ID", got.ID, ws.ID)
	})

	register("G5.14.4", func(e *Env) {
		withAuth(e)
		fresh, k := keyClient(e, "new-key", "write")
		_, err := fresh.CreateWorkspace(e.Ctx, client.CreateWorkspace{Docker: true})
		refusedBy(e, err, "Docker", "built-in")
		_, err = fresh.CreateWorkspace(e.Ctx, client.CreateWorkspace{MCP: []client.MCPServer{{Name: "tickets", URL: "http://10.9.9.9/mcp", Tools: []string{"*"}}}})
		refusedBy(e, err, `every tool ("*")`, "built-in")
		_, err = fresh.CreateWorkspace(e.Ctx, client.CreateWorkspace{Network: true}) // everything else as before
		e.Must(err)

		// a key from before policies existed, as the upgrade marks it
		_, old := keyClient(e, "old-key", "write")
		e.stop()
		db, err := sql.Open("sqlite", filepath.Join(e.DataDir, "state.db"))
		e.Must(err)
		_, err = db.Exec(`UPDATE api_keys SET legacy = 1 WHERE id = ?`, old.ID)
		e.Must(err)
		e.Must(db.Close())
		e.start()
		url, _ := e.endpoint()
		oldC := client.New(url, old.Token)
		fresh = client.New(url, k.Token)
		_, err = oldC.CreateWorkspace(e.Ctx, client.CreateWorkspace{Docker: true})
		if client.IsCode(err, "forbidden") {
			e.T.Fatalf("a key from before policies was refused Docker: %v", err)
		}
		p, err := e.C.Policy(e.Ctx)
		e.Must(err)
		Equal(e, "keys not yet limited", strings.Join(p.LegacyKeys, ","), old.ID)

		// a default holds every key without its own entry, the old one included
		apply(e, client.PolicyDocument{Version: 1, Default: &client.Policy{Hosts: []string{"*"}}})
		_, err = oldC.CreateWorkspace(e.Ctx, client.CreateWorkspace{Docker: true})
		refusedBy(e, err, "Docker", "the default policy")
		_, err = fresh.CreateWorkspace(e.Ctx, client.CreateWorkspace{Network: true})
		e.Must(err)
		p, err = e.C.Policy(e.Ctx)
		e.Must(err)
		Equal(e, "keys not limited once a default is set", len(p.LegacyKeys), 0)
	})

	register("G5.14.5", func(e *Env) {
		withAuth(e)
		writer, wk := keyClient(e, "writer", "write")
		reader, _ := keyClient(e, "reader", "read")
		ok, err := e.C.CreateOwnKey(e.Ctx, "own", "write")
		e.Must(err)
		url, _ := e.endpoint()
		own := client.New(url, ok.Token)
		narrow := client.PolicyDocument{Version: 1, Keys: map[string]client.Policy{"writer": {Hosts: []string{"pypi.org"}}}}
		first := apply(e, narrow)
		wide := client.PolicyDocument{Version: 1, Default: &client.Policy{Hosts: []string{"*"}, Docker: true},
			Keys: map[string]client.Policy{"writer": {Hosts: []string{"*"}, MCP: []client.MCPGrant{{URL: "*", Tools: []string{"*"}}}, Credentials: []string{"*"}, Docker: true}}}
		for _, c := range []*client.Client{writer, reader, own} {
			_, err := c.ApplyPolicy(e.Ctx, wide, "")
			e.ErrCode(err, "forbidden")
			_, err = c.DiffPolicy(e.Ctx, wide)
			e.ErrCode(err, "forbidden")
			_, err = c.Policy(e.Ctx)
			e.ErrCode(err, "forbidden")
		}
		p, err := e.C.Policy(e.Ctx)
		e.Must(err)
		Equal(e, "the policy after keys tried to change it", p.SHA256, first.SHA256)
		_, err = writer.CreateWorkspace(e.Ctx, client.CreateWorkspace{Network: true})
		refusedBy(e, err, "no allow-list", "key writer ("+wk.ID+")")

		// admin keys apply policies and are not held to them
		admin, _ := keyClient(e, "platform-team", "admin")
		narrow.Keys["platform-team"] = client.Policy{}
		_, err = admin.ApplyPolicy(e.Ctx, narrow, "")
		e.Must(err)
		_, err = admin.CreateWorkspace(e.Ctx, client.CreateWorkspace{Network: true})
		e.Must(err)
	})

	register("G5.14.7", func(e *Env) {
		withAuth(e)
		agent, k := keyClient(e, "agent", "write")
		apply(e, client.PolicyDocument{Version: 1, Keys: map[string]client.Policy{"agent": {
			Hosts:  []string{"pypi.org"},
			Limits: &client.PolicyLimits{CPUs: 2, MemoryMB: 1024, DiskMB: 2048, RunHours: 8},
		}}})
		ws, err := agent.CreateWorkspace(e.Ctx, client.CreateWorkspace{Name: "defaults"})
		e.Must(err)
		Equal(e, "CPUs from the policy", ws.Limits.CPUs, 2.0)
		Equal(e, "memory from the policy", ws.Limits.MemoryMB, int64(1024))
		Equal(e, "disk from the policy", ws.Limits.DiskMB, int64(2048))
		if ws.Quota == nil || ws.Quota.RunSeconds != 8*3600 {
			e.T.Fatalf("run-time quota %+v, want 8h from the policy", ws.Quota)
		}
		less, err := agent.CreateWorkspace(e.Ctx, client.CreateWorkspace{Name: "less", Limits: client.Limits{CPUs: 1, MemoryMB: 512}})
		e.Must(err)
		Equal(e, "asking for less is kept", less.Limits.MemoryMB, int64(512))

		// the CLI's flags cannot raise what the policy allows
		before := workspaceCount(e)
		for _, c := range []struct{ flags []string }{
			{[]string{"--cpus", "4"}}, {[]string{"--memory", "4096"}}, {[]string{"--disk", "8192"}}, {[]string{"--network"}},
		} {
			out, err := cliAs(e, k.Token, append([]string{"create", "--name", "wider"}, c.flags...)...)
			if err == nil || !strings.Contains(out, "forbidden") {
				e.T.Fatalf("cairn create %s past the policy: %v %q, want forbidden", strings.Join(c.flags, " "), err, out)
			}
		}
		_, err = agent.CreateWorkspace(e.Ctx, client.CreateWorkspace{Quota: &client.Quota{RunSeconds: 9 * 3600}})
		refusedBy(e, err, "9h of run time", "key agent")
		Equal(e, "workspaces after the refusals", workspaceCount(e), before)
	})

	register("G5.14.8", func(e *Env) {
		withAuth(e)
		admin, ak := keyClient(e, "platform-team", "admin")
		dir := e.T.TempDir()
		file := filepath.Join(dir, "agents.yaml")
		write := func(s string) { e.Must(os.WriteFile(file, []byte(s), 0o600)) }
		write(`version: 1
users:
  alice@corp.example:
    hosts: [github.com, pypi.org]
    credentials: [GITHUB_TOKEN]
`)
		out, err := cliAs(e, ak.Token, "apply", "-f", file, "--yes")
		if err != nil || !strings.Contains(out, "+ users[alice@corp.example].hosts: github.com") || !strings.Contains(out, "applied") {
			e.T.Fatalf("first apply: %v\n%s", err, out)
		}
		first, err := admin.Policy(e.Ctx)
		e.Must(err)

		// the same grants, reordered: nothing changes, nothing is recorded
		write(`version: 1
users:
  alice@corp.example:
    credentials: [GITHUB_TOKEN]
    hosts: [pypi.org, github.com]
`)
		out, err = cliAs(e, ak.Token, "apply", "-f", file, "--yes")
		if err != nil || !strings.Contains(out, "no changes") {
			e.T.Fatalf("re-apply: %v\n%s", err, out)
		}
		again, err := admin.Policy(e.Ctx)
		e.Must(err)
		if again.SHA256 != first.SHA256 || !again.AppliedAt.Equal(*first.AppliedAt) {
			e.T.Fatalf("re-applying the same file changed the policy: %+v → %+v", first, again)
		}

		// a change: the diff first, nothing applied without --yes
		write(`version: 1
users:
  alice@corp.example:
    hosts: [pypi.org]
    credentials: [GITHUB_TOKEN]
    docker: true
`)
		out, err = cliAs(e, ak.Token, "apply", "-f", file, "--diff")
		if err != nil || !strings.Contains(out, "- users[alice@corp.example].hosts: github.com") || !strings.Contains(out, "+ users[alice@corp.example].docker: true") {
			e.T.Fatalf("diff: %v\n%s", err, out)
		}
		if _, err := cliAs(e, ak.Token, "apply", "-f", file); err == nil {
			e.T.Fatal("apply with no terminal and no --yes applied")
		}
		now, err := admin.Policy(e.Ctx)
		e.Must(err)
		Equal(e, "policy after a diff and an unconfirmed apply", now.SHA256, first.SHA256)
		_, err = cliAs(e, ak.Token, "apply", "-f", file, "--yes")
		e.Must(err)

		evs := policyAudit(e, ak.ID, "policy_apply")
		if len(evs) != 2 {
			e.T.Fatalf("applies on record: %d, want 2 (the no-op recorded nothing): %+v", len(evs), evs)
		}
		last := evs[1]
		diff, _ := json.Marshal(last.Data["diff"])
		if last.Data["sha256"] == "" || last.Data["previous"] != first.SHA256 || !strings.Contains(string(diff), "docker: true") {
			e.T.Fatalf("apply recorded as %+v", last)
		}

		// an apply against a policy that changed since its diff is a conflict
		_, err = admin.ApplyPolicy(e.Ctx, client.PolicyDocument{Version: 1}, first.SHA256)
		e.ErrCode(err, "conflict")
	})

	register("G5.14.9", func(e *Env) {
		withAuth(e)
		file := filepath.Join(e.T.TempDir(), "policy.json")
		write := func(doc string) {
			e.Must(os.WriteFile(file, []byte(doc), 0o600))
			future := time.Now().Add(time.Duration(len(doc)) * time.Second) // a new mtime even within one second
			e.Must(os.Chtimes(file, future, future))
		}
		write(`{"version":1,"keys":{"agent":{"hosts":["pypi.org"]}}}`)
		e.RestartWith(func(c *engine.Config) { c.PolicyFile, c.PolicyPoll = file, 50*time.Millisecond })
		agent, k := keyClient(e, "agent", "write")
		_, err := agent.CreateWorkspace(e.Ctx, client.CreateWorkspace{Network: true})
		refusedBy(e, err, "no allow-list", "key agent")

		// the API cannot grant past the file
		_, err = e.C.ApplyPolicy(e.Ctx, client.PolicyDocument{Version: 1, Keys: map[string]client.Policy{"agent": {Hosts: []string{"*"}}}}, "")
		e.ErrCode(err, "conflict")

		// the file changes: applied, and on record as the file's
		write(`{"version":1,"keys":{"agent":{"hosts":["*"]}}}`)
		var p *client.AppliedPolicy
		for deadline := time.Now().Add(10 * time.Second); ; time.Sleep(50 * time.Millisecond) {
			p, err = e.C.Policy(e.Ctx)
			e.Must(err)
			if p.Document != nil && len(p.Document.Keys["agent"].Hosts) == 1 && p.Document.Keys["agent"].Hosts[0] == "*" {
				break
			}
			if time.Now().After(deadline) {
				e.T.Fatalf("the changed file was not applied: %+v", p.Document)
			}
		}
		Equal(e, "applied by", p.AppliedBy, "file:"+file)
		_, err = agent.CreateWorkspace(e.Ctx, client.CreateWorkspace{Network: true})
		e.Must(err)
		recorded := false
		for _, ev := range policyAudit(e, "", "policy_apply") {
			recorded = recorded || (ev.Data["source"] == "file:"+file && ev.Data["sha256"] == p.SHA256)
		}
		if !recorded {
			e.T.Fatal("the file's apply is not in the audit")
		}

		// an invalid file: the policy in force stays
		write(`{"version":1,"keys":{"agent":{"hosts":["*"],"dockr":true}}}`)
		time.Sleep(500 * time.Millisecond)
		still, err := e.C.Policy(e.Ctx)
		e.Must(err)
		Equal(e, "policy after an invalid file", still.SHA256, p.SHA256)
		_ = k
	})
}
