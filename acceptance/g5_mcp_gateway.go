package acceptance

import (
	"os"
	"strings"
	"time"

	"github.com/AQLD/cairn/client"
)

// G5.11: the MCP servers a workspace may use, and the tools it may call on
// each, enforced by the engine's proxy and on record. The test world serves
// the same MCP server (search_tickets, get_ticket, delete_project) on the
// allowed address and on another one, which no workspace declares.

const mcpArgValue = "quarterly-plan-do-not-log"

// mcpWorkspace: alice's agent, allowed search_tickets and get_ticket on the
// server at the allowed address, carrying her own MCP_TOKEN (G5.13).
func mcpWorkspace(e *Env) (w *secretWorld, ws *client.Workspace, token string) {
	e.T.Helper()
	w, ws, token, _ = mcpWorkspaceApp(e)
	return w, ws, token
}

// mcpWorkspaceApp is mcpWorkspace, also returning the company app's client
// that made the workspace.
func mcpWorkspaceApp(e *Env) (w *secretWorld, ws *client.Workspace, token string, app *client.Client) {
	e.T.Helper()
	w, kube := userCredentials(e, time.Minute)
	w.startMCP(e)
	token = secretValue()
	kube.set("agents", "alice-tickets", "token", token)
	_, err := e.C.SetCredential(e.Ctx, "alice@corp.example", "MCP_TOKEN", "k8s://agents/alice-tickets/token", []string{w.allowedIP})
	e.Must(err)
	app, _ = keyClient(e, "company-app", "write")
	ws, err = app.CreateWorkspace(e.Ctx, client.CreateWorkspace{Name: "alice", User: "alice@corp.example",
		MCP: []client.MCPServer{ticketsServer(w, "search_tickets", "get_ticket")}})
	e.Must(err)
	return w, ws, token, app
}

// ticketsServer is the test MCP server at the allowed address with these
// tools, carrying alice's MCP_TOKEN.
func ticketsServer(w *secretWorld, tools ...string) client.MCPServer {
	return client.MCPServer{Name: "tickets", URL: "https://" + w.allowedIP + ":9443/mcp", Tools: tools, Secret: "MCP_TOKEN"}
}

// callTool calls a tool from inside the workspace: true if the server
// answered it, false if the proxy refused it (anything else fails).
func callTool(e *Env, w *secretWorld, ws, tool string) bool {
	e.T.Helper()
	out, _ := rpc(e, ws, "https://"+w.allowedIP+":9443/mcp", `{"jsonrpc":"2.0","id":9,"method":"tools/call","params":{"name":"`+tool+`","arguments":{}}}`, "application/json")
	switch {
	case strings.Contains(out, "called "+tool):
		return true
	case strings.Contains(out, "-32001"):
		return false
	}
	e.T.Fatalf("calling %s: %s", tool, out)
	return false
}

// rpc posts a JSON-RPC body from inside the workspace, as an MCP client
// would (through the proxy), and returns the answer, or the error.
func rpc(e *Env, ws, url, body, accept string) (string, bool) {
	e.T.Helper()
	res, err := e.C.Exec(e.Ctx, ws, client.Exec{Command: []string{"python3", "-c", `
import os, sys, urllib.request
req = urllib.request.Request(sys.argv[1], data=sys.argv[2].encode(), method="POST", headers={
    "Content-Type": "application/json", "Accept": sys.argv[3],
    "Authorization": "Bearer " + os.environ.get("MCP_TOKEN", "none")})
try:
    print(urllib.request.urlopen(req, timeout=10).read().decode())
except Exception as e:
    print("ERROR", e)
    sys.exit(1)
`, url, body, accept}, TimeoutMS: 30_000})
	e.Must(err)
	return strings.TrimSpace(res.Stdout + res.Stderr), res.ExitCode == 0
}

func mcpLog(e *Env, w *secretWorld, ip string) string {
	e.T.Helper()
	b, err := os.ReadFile(w.mcpLogs[ip])
	e.Must(err)
	return string(b)
}

func mcpEvents(e *Env) []client.Event {
	e.T.Helper()
	evs, err := e.C.Audit(e.Ctx, "", client.EventQuery{Kind: "mcp_call", Limit: 1000})
	e.Must(err)
	return evs
}

func init() {
	register("G5.11.1", func(e *Env) {
		w, ws, token := mcpWorkspace(e)
		url := "https://" + w.allowedIP + ":9443/mcp"
		out, ok := rpc(e, ws.ID, url, `{"jsonrpc":"2.0","id":1,"method":"tools/call","params":{"name":"search_tickets","arguments":{"query":"`+mcpArgValue+`"}}}`, "application/json")
		if !ok || !strings.Contains(out, "called search_tickets") {
			e.T.Fatalf("an allowed tool call: %s", out)
		}
		if log := mcpLog(e, w, w.allowedIP); !strings.Contains(log, "search_tickets "+sha("Bearer "+token)) {
			e.T.Fatalf("the server did not get the call with alice's own token: %q", log)
		}
		evs := mcpEvents(e)
		found := false
		for _, ev := range evs {
			if ev.Data["tool"] == "search_tickets" && ev.Data["status"] == "ok" && ev.Data["user"] == "alice@corp.example" && ev.WorkspaceID == ws.ID {
				found = true
			}
			if strings.Contains(ev.Summary, mcpArgValue) || strings.Contains(strings.Join(strings.Fields(fmtEvent(ev)), " "), mcpArgValue) {
				e.T.Fatalf("the audit records an argument's value: %+v", ev)
			}
		}
		if !found {
			e.T.Fatalf("the call is not in the audit with its tool, user and status: %+v", evs)
		}
		if strings.Contains(e.Sh(ws.ID, `printf %s "$MCP_TOKEN"`), token) {
			e.T.Fatal("the workspace holds the token")
		}
	})

	register("G5.11.2", func(e *Env) {
		w, ws, _ := mcpWorkspace(e)
		url := "https://" + w.allowedIP + ":9443/mcp"
		out, _ := rpc(e, ws.ID, url, `{"jsonrpc":"2.0","id":2,"method":"tools/call","params":{"name":"delete_project","arguments":{"id":"7"}}}`, "application/json")
		if !strings.Contains(out, "-32001") || !strings.Contains(out, "delete_project is not allowed") {
			e.T.Fatalf("a tool off the list: %s, want a JSON-RPC error", out)
		}
		if strings.Contains(mcpLog(e, w, w.allowedIP), "delete_project") {
			e.T.Fatal("the refused call reached the server")
		}
		refused := false
		for _, ev := range mcpEvents(e) {
			if ev.Data["tool"] == "delete_project" && ev.Data["status"] == "refused" {
				refused = true
			}
		}
		if !refused {
			e.T.Fatal("the refused call is not in the audit")
		}
	})

	register("G5.11.3", func(e *Env) {
		w, ws, _ := mcpWorkspace(e)
		url := "https://" + w.allowedIP + ":9443/mcp"
		for _, accept := range []string{"application/json", "text/event-stream"} {
			out, ok := rpc(e, ws.ID, url, `{"jsonrpc":"2.0","id":3,"method":"tools/list"}`, accept)
			if !ok || !strings.Contains(out, "search_tickets") || !strings.Contains(out, "get_ticket") {
				e.T.Fatalf("tools/list (%s): %s", accept, out)
			}
			if strings.Contains(out, "delete_project") {
				e.T.Fatalf("tools/list (%s) shows a tool the workspace may not call: %s", accept, out)
			}
		}
	})

	register("G5.11.4", func(e *Env) {
		w, ws, _ := mcpWorkspace(e)
		// another MCP server, not declared: unreachable
		if out, ok := rpc(e, ws.ID, "https://"+w.otherIP+":9443/mcp", `{"jsonrpc":"2.0","id":1,"method":"tools/call","params":{"name":"search_tickets"}}`, "application/json"); ok {
			e.T.Fatalf("an undeclared MCP server answered: %s", out)
		}
		if strings.Contains(mcpLog(e, w, w.otherIP), "search_tickets") {
			e.T.Fatal("a call reached the undeclared server")
		}
		// the declared one, around the proxy: unreachable too
		res, err := e.C.Exec(e.Ctx, ws.ID, client.Exec{Command: []string{"python3", "-c",
			"import socket; socket.create_connection(('" + w.allowedIP + "', 9443), 5)"}, TimeoutMS: 20_000})
		e.Must(err)
		if res.ExitCode == 0 {
			e.T.Fatal("a direct connection to the MCP server bypassed the proxy")
		}
		// and the rest of the network, which the workspace did not allow
		if _, ok := fetch(e, ws.ID, "http://"+w.otherIP+":8080/"); ok {
			e.T.Fatal("a workspace with MCP servers reached a host off its allow-list")
		}
	})
}
