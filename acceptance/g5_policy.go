package acceptance

import (
	"database/sql"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"github.com/AQLD/cairn/client"
	"github.com/AQLD/cairn/internal/engine"
)

// G5.14: what the workspaces a key makes may be given is the platform
// team's call (docs/design/policy.md).

// refusedBy checks a policy refusal: forbidden, naming what and whose policy.
func refusedBy(e *Env, err error, what, policy string) {
	e.T.Helper()
	e.ErrCode(err, "forbidden")
	if msg := err.Error(); !strings.Contains(msg, what) || !strings.Contains(msg, policy) {
		e.T.Fatalf("refusal %q: want it to name %q and %q", msg, what, policy)
	}
}

func policyRefusals(e *Env, key string) []client.Event {
	e.T.Helper()
	evs, err := e.C.Audit(e.Ctx, key, client.EventQuery{Kind: "policy_refused", Limit: 1000})
	e.Must(err)
	return evs
}

func workspaceCount(e *Env) int {
	e.T.Helper()
	list, err := e.C.ListWorkspaces(e.Ctx)
	e.Must(err)
	return len(list)
}

func init() {
	register("G5.14.1", func(e *Env) {
		withAuth(e)
		_, err := e.C.SetSecret(e.Ctx, "TICKETS_TOKEN", "t0ken-value", []string{"10.9.9.9"})
		e.Must(err)
		_, err = e.C.SetSecret(e.Ctx, "OTHER_TOKEN", "other-value", []string{"other.test"})
		e.Must(err)
		agent, k := keyClient(e, "alice-agent", "write")
		const mcpURL = "http://10.9.9.9/mcp"
		_, err = e.C.SetPolicy(e.Ctx, client.KeyPolicy(k.ID), client.Policy{
			Hosts:   []string{"allowed.test"},
			MCP:     []client.MCPGrant{{URL: mcpURL, Tools: []string{"search_tickets"}}},
			Secrets: []string{"TICKETS_TOKEN"},
		})
		e.Must(err)

		ws, err := agent.CreateWorkspace(e.Ctx, client.CreateWorkspace{Name: "within",
			Egress: []string{"allowed.test"},
			MCP:    []client.MCPServer{{Name: "tickets", URL: mcpURL, Tools: []string{"search_tickets"}, Secret: "TICKETS_TOKEN"}}})
		e.Must(err)
		Equal(e, "a workspace within the policy", ws.State, "running")
		before := workspaceCount(e)

		tickets := func(tools ...string) []client.MCPServer {
			return []client.MCPServer{{Name: "tickets", URL: mcpURL, Tools: tools}}
		}
		policy := "key " + k.ID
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
			{"secret OTHER_TOKEN", client.CreateWorkspace{Egress: []string{"allowed.test"}, Secrets: []string{"OTHER_TOKEN"}}},
			{"Docker", client.CreateWorkspace{Docker: true}},
		} {
			_, err := agent.CreateWorkspace(e.Ctx, c.req)
			refusedBy(e, err, c.what, policy)
		}
		Equal(e, "workspaces after the refusals", workspaceCount(e), before)
		evs := policyRefusals(e, k.ID)
		Equal(e, "refusals in the audit", len(evs), 8)
		for _, ev := range evs {
			if ev.Key != k.ID || ev.Error == "" || ev.Data["operation"] != "create" || ev.Data["policy"] != client.KeyPolicy(k.ID) {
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
		_, err = e.C.SetPolicy(e.Ctx, client.UserPolicy("alice@corp.example"), client.Policy{Hosts: []string{"pypi.org"}})
		e.Must(err)

		_, err = alice.CreateWorkspace(e.Ctx, client.CreateWorkspace{Network: true})
		refusedBy(e, err, "no allow-list", "user alice@corp.example")
		_, err = app.CreateWorkspace(e.Ctx, client.CreateWorkspace{Network: true, User: "alice@corp.example"})
		refusedBy(e, err, "no allow-list", "user alice@corp.example")
		Equal(e, "workspaces after the refusals", workspaceCount(e), 0)
		Equal(e, "the app key's refusal on record", len(policyRefusals(e, appKey.ID)), 1)

		// what alice may have, and what the app may give bob
		_, err = alice.CreateWorkspace(e.Ctx, client.CreateWorkspace{Name: "plain"})
		e.Must(err)
		bobs, err := app.CreateWorkspace(e.Ctx, client.CreateWorkspace{Network: true, User: "bob@corp.example"})
		e.Must(err)
		Equal(e, "bob's workspace has the network", bobs.Network, true)
	})

	register("G5.14.3", func(e *Env) {
		withAuth(e)
		withObjectStore(e)
		open := func() *client.Workspace {
			ws, err := e.C.CreateWorkspace(e.Ctx, client.CreateWorkspace{Name: "open-net", Network: true})
			e.Must(err)
			return ws
		}
		ws := open()
		e.Write(ws.ID, "work.txt", "x")
		sv := e.Save(ws.ID)
		keys := func() (narrow, wide *client.Client, narrowID string) {
			narrow, k := keyClient(e, "narrow", "write")
			must2(e)(e.C.SetPolicy(e.Ctx, client.KeyPolicy(k.ID), client.Policy{Hosts: []string{"pypi.org"}}))
			wide, w := keyClient(e, "wide", "write")
			must2(e)(e.C.SetPolicy(e.Ctx, client.KeyPolicy(w.ID), client.Policy{Hosts: []string{"*"}}))
			return narrow, wide, k.ID
		}
		narrow, wide, narrowID := keys()

		_, err := narrow.Copy(e.Ctx, sv.ID, 2)
		refusedBy(e, err, "no allow-list", "key "+narrowID)
		Equal(e, "workspaces after a refused copy", workspaceCount(e), 1)
		evs := policyRefusals(e, narrowID)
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
		narrow, wide, narrowID = keys() // keys lived on the lost server
		_, err = narrow.ResumeWith(e.Ctx, sv.ID, client.ResumeOptions{Adopt: true})
		refusedBy(e, err, "no allow-list", "key "+narrowID)
		Equal(e, "workspaces after a refused adopt", workspaceCount(e), 0)
		evs = policyRefusals(e, narrowID)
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
		list, err := e.C.ListPolicies(e.Ctx)
		e.Must(err)
		Equal(e, "keys not yet limited", strings.Join(list.LegacyKeys, ","), old.ID)

		// a default holds every key without its own, the old one included
		must2(e)(e.C.SetPolicy(e.Ctx, client.DefaultPolicy, client.Policy{Hosts: []string{"*"}}))
		_, err = oldC.CreateWorkspace(e.Ctx, client.CreateWorkspace{Docker: true})
		refusedBy(e, err, "Docker", "the default policy")
		_, err = fresh.CreateWorkspace(e.Ctx, client.CreateWorkspace{Network: true})
		e.Must(err)
		list, err = e.C.ListPolicies(e.Ctx)
		e.Must(err)
		Equal(e, "keys not limited once a default is set", len(list.LegacyKeys), 0)
	})

	register("G5.14.5", func(e *Env) {
		withAuth(e)
		writer, wk := keyClient(e, "writer", "write")
		reader, rk := keyClient(e, "reader", "read")
		ok, err := e.C.CreateOwnKey(e.Ctx, "own", "write")
		e.Must(err)
		url, _ := e.endpoint()
		own := client.New(url, ok.Token)
		narrow := client.Policy{Hosts: []string{"pypi.org"}}
		must2(e)(e.C.SetPolicy(e.Ctx, client.KeyPolicy(wk.ID), narrow))
		wide := client.Policy{Hosts: []string{"*"}, MCP: []client.MCPGrant{{URL: "*", Tools: []string{"*"}}}, Secrets: []string{"*"}, Docker: true}
		for _, c := range []struct {
			c  *client.Client
			id string
		}{{writer, wk.ID}, {reader, rk.ID}, {own, ok.ID}} {
			_, err := c.c.SetPolicy(e.Ctx, client.KeyPolicy(c.id), wide)
			e.ErrCode(err, "forbidden")
			_, err = c.c.SetPolicy(e.Ctx, client.DefaultPolicy, wide)
			e.ErrCode(err, "forbidden")
			e.ErrCode(c.c.DeletePolicy(e.Ctx, client.KeyPolicy(c.id)), "forbidden")
			_, err = c.c.ListPolicies(e.Ctx)
			e.ErrCode(err, "forbidden")
		}
		list, err := e.C.ListPolicies(e.Ctx)
		e.Must(err)
		if len(list.Policies) != 1 || list.Policies[0].For != client.KeyPolicy(wk.ID) || !slices.Equal(list.Policies[0].Policy.Hosts, narrow.Hosts) || list.Policies[0].Policy.Docker {
			e.T.Fatalf("policies after keys tried to change them: %+v", list.Policies)
		}
		_, err = writer.CreateWorkspace(e.Ctx, client.CreateWorkspace{Network: true})
		refusedBy(e, err, "no allow-list", "key "+wk.ID)

		// admin keys set policies, and are not held to one
		admin, ak := keyClient(e, "platform-team", "admin")
		must2(e)(admin.SetPolicy(e.Ctx, client.KeyPolicy(rk.ID), narrow))
		_, err = admin.SetPolicy(e.Ctx, client.KeyPolicy(ak.ID), narrow)
		e.ErrCode(err, "invalid_argument")
	})
}

// must2 fails the scenario on the error of a call that also returns a value.
func must2(e *Env) func(any, error) {
	return func(_ any, err error) {
		e.T.Helper()
		e.Must(err)
	}
}
