package acceptance

import (
	"strings"

	"github.com/AQLD/cairn/client"
)

// G5.4.5-6: what a workspace tried to reach and was refused is on record.

func refusedEvents(e *Env, ws string) []client.Event {
	e.T.Helper()
	evs, err := e.C.Audit(e.Ctx, "", client.EventQuery{Kind: "egress_refused", Workspace: ws, Limit: 100})
	e.Must(err)
	return evs
}

func init() {
	register("G5.4.5", func(e *Env) {
		newEgressNet(e)
		ws := egressWorkspace(e, "refused-name", "allowed.test")
		for i := 0; i < 3; i++ { // a resolver retries; one record a minute
			if resolves(e, ws.ID, "other.test") {
				e.T.Fatal("a name off the list resolved")
			}
		}
		resolves(e, ws.ID, "allowed.test")
		var hosts []string
		for _, ev := range refusedEvents(e, ws.ID) {
			hosts = append(hosts, ev.Data["host"].(string))
			if ev.Data["via"] != "dns" || ev.Error == "" {
				e.T.Fatalf("refusal recorded as %+v", ev)
			}
		}
		Equal(e, "refused hosts on record", strings.Join(hosts, ","), "other.test")
	})

	register("G5.4.6", func(e *Env) {
		w, ws, _ := mcpWorkspace(e) // alice's, reaching only its MCP server, through the proxy
		if _, ok := fetch(e, ws.ID, "http://"+w.otherIP+":8080/"); ok {
			e.T.Fatal("a host off the allow-list was reached")
		}
		evs := refusedEvents(e, ws.ID)
		if len(evs) != 1 || evs[0].Data["host"] != w.otherIP || evs[0].Data["via"] != "proxy" || evs[0].Data["user"] != "alice@corp.example" {
			e.T.Fatalf("refused request on record as %+v, want one, for %s, via the proxy, naming alice", evs, w.otherIP)
		}
	})
}

func init() {
	register("G5.8.7", func(e *Env) {
		// alice's workspace, made by the company's app key: a credential use,
		// an MCP call and a refused request, all done by the workspace itself
		w, ws, _ := mcpWorkspace(e)
		if ws.Owner == "" {
			e.T.Fatal("the workspace reports no owner key")
		}
		rpc(e, ws.ID, "https://"+w.allowedIP+":9443/mcp", `{"jsonrpc":"2.0","id":1,"method":"tools/call","params":{"name":"search_tickets","arguments":{}}}`, "application/json")
		fetch(e, ws.ID, "http://"+w.otherIP+":8080/")
		seen := map[string]bool{}
		evs, err := e.C.Audit(e.Ctx, "", client.EventQuery{Workspace: ws.ID, Limit: 1000})
		e.Must(err)
		for _, ev := range evs {
			switch ev.Kind {
			case "secret_call", "mcp_call", "egress_refused":
				if ev.Key != ws.Owner {
					e.T.Fatalf("%s on record under key %q, want the workspace's owner %q: %s", ev.Kind, ev.Key, ws.Owner, ev.Summary)
				}
				seen[ev.Kind] = true
			}
		}
		for _, k := range []string{"secret_call", "mcp_call", "egress_refused"} {
			if !seen[k] {
				e.T.Fatalf("no %s in the workspace's audit", k)
			}
		}
	})
}
