package acceptance

import (
	"strings"

	"github.com/AQLD/cairn/client"
)

// G5.11.7: a workspace's MCP declarations are its own settings: kept across
// restarts, given to copies, left alone by rewinds, and changed from the
// next request on.

func toolsOf(e *Env, ws string) string {
	e.T.Helper()
	w, err := e.C.GetWorkspace(e.Ctx, ws)
	e.Must(err)
	var out []string
	for _, s := range w.MCP {
		out = append(out, s.Name+":"+strings.Join(s.Tools, ","))
	}
	return strings.Join(out, " ")
}

func init() {
	register("G5.11.7.1", func(e *Env) {
		w, ws, _ := mcpWorkspace(e)
		e.Restart()
		Equal(e, "declarations after a restart", toolsOf(e, ws.ID), "tickets:search_tickets,get_ticket")
		if !callTool(e, w, ws.ID, "search_tickets") {
			e.T.Fatal("an allowed tool refused after a restart")
		}
		if callTool(e, w, ws.ID, "delete_project") {
			e.T.Fatal("a tool off the list answered after a restart")
		}
	})

	register("G5.11.7.2", func(e *Env) {
		w, ws, token := mcpWorkspace(e)
		_, err := e.C.SetMCP(e.Ctx, ws.ID, []client.MCPServer{ticketsServer(w, "get_ticket")})
		e.Must(err)
		sv := e.Save(ws.ID)
		copies, err := e.C.Copy(e.Ctx, sv.ID, 1)
		e.Must(err)
		cp := copies[0].ID
		Equal(e, "a copy's declarations: the source's when copied", toolsOf(e, cp), "tickets:get_ticket")
		if !callTool(e, w, cp, "get_ticket") {
			e.T.Fatal("the copy's allowed tool was refused")
		}
		if !strings.Contains(mcpLog(e, w, w.allowedIP), "get_ticket "+sha("Bearer "+token)) {
			e.T.Fatal("the copy's call did not carry its owner's credential")
		}
		if callTool(e, w, cp, "search_tickets") {
			e.T.Fatal("the copy called a tool its source no longer had")
		}
	})

	register("G5.11.7.3", func(e *Env) {
		w, ws, _ := mcpWorkspace(e)
		sv := e.Save(ws.ID) // made while get_ticket was allowed
		_, err := e.C.SetMCP(e.Ctx, ws.ID, []client.MCPServer{ticketsServer(w, "search_tickets")})
		e.Must(err)
		e.Resume(sv.ID)
		Equal(e, "declarations after a rewind", toolsOf(e, ws.ID), "tickets:search_tickets")
		if callTool(e, w, ws.ID, "get_ticket") {
			e.T.Fatal("a rewind gave back a tool taken away since the save")
		}
		if !callTool(e, w, ws.ID, "search_tickets") {
			e.T.Fatal("the allowed tool refused after a rewind")
		}
	})

	register("G5.11.7.4", func(e *Env) {
		w, ws, _ := mcpWorkspace(e)
		background(e, ws.ID, counterProgram)
		pid := running(e, ws.ID).PID
		if !callTool(e, w, ws.ID, "get_ticket") {
			e.T.Fatal("get_ticket refused before any change")
		}

		// narrowed: the next call is refused, and tools/list hides it
		_, err := e.C.SetMCP(e.Ctx, ws.ID, []client.MCPServer{ticketsServer(w, "search_tickets")})
		e.Must(err)
		if callTool(e, w, ws.ID, "get_ticket") {
			e.T.Fatal("a tool taken away still answered on the next request")
		}
		out, _ := rpc(e, ws.ID, "https://"+w.allowedIP+":9443/mcp", `{"jsonrpc":"2.0","id":3,"method":"tools/list"}`, "application/json")
		if strings.Contains(out, "get_ticket") || !strings.Contains(out, "search_tickets") {
			e.T.Fatalf("tools/list after narrowing: %s", out)
		}
		// widened: a new tool is callable
		_, err = e.C.SetMCP(e.Ctx, ws.ID, []client.MCPServer{ticketsServer(w, "search_tickets", "delete_project")})
		e.Must(err)
		if !callTool(e, w, ws.ID, "delete_project") {
			e.T.Fatal("a tool given since was refused")
		}
		Equal(e, "the workspace's process, never restarted", running(e, ws.ID).PID, pid)

		// emptied: its network stays limited, the server unreachable
		_, err = e.C.SetMCP(e.Ctx, ws.ID, nil)
		e.Must(err)
		if out, ok := rpc(e, ws.ID, "https://"+w.allowedIP+":9443/mcp", `{"jsonrpc":"2.0","id":1,"method":"tools/list"}`, "application/json"); ok {
			e.T.Fatalf("with no servers declared, the server answered: %s", out)
		}
		if out, ok := fetch(e, ws.ID, "http://"+w.otherIP+":8080/"); ok {
			e.T.Fatalf("with no servers declared, the network opened: %s", out)
		}
		e.Restart() // its firewall is set again from what is recorded
		if out, ok := fetch(e, ws.ID, "http://"+w.otherIP+":8080/"); ok {
			e.T.Fatalf("with no servers declared, after a restart, the network opened: %s", out)
		}

		// what cannot change
		plain, err := e.C.CreateWorkspace(e.Ctx, client.CreateWorkspace{Name: "plain"})
		e.Must(err)
		_, err = e.C.SetMCP(e.Ctx, plain.ID, []client.MCPServer{ticketsServer(w, "search_tickets")})
		e.ErrCode(err, "conflict")
		other := ticketsServer(w, "search_tickets")
		other.Secret = "SOMEONE_ELSES"
		_, err = e.C.SetMCP(e.Ctx, ws.ID, []client.MCPServer{other})
		e.ErrCode(err, "invalid_argument")

		evs, err := e.C.Audit(e.Ctx, "", client.EventQuery{Kind: "mcp_change", Workspace: ws.ID, Limit: 100})
		e.Must(err)
		Equal(e, "changes on record", len(evs), 3)
	})

	register("G5.14.6", func(e *Env) {
		w, ws, _, app := mcpWorkspaceApp(e) // made by the company app's key
		apply(e, client.PolicyDocument{Version: 1, Keys: map[string]client.Policy{"company-app": {
			MCP:         []client.MCPGrant{{URL: "https://" + w.allowedIP + ":9443/mcp", Tools: []string{"search_tickets", "get_ticket"}}},
			Credentials: []string{"MCP_TOKEN"},
		}}})
		keys, err := e.C.ListKeys(e.Ctx)
		e.Must(err)
		var appID string
		for _, k := range keys {
			if k.Name == "company-app" {
				appID = k.ID
			}
		}
		_, err = app.SetMCP(e.Ctx, ws.ID, []client.MCPServer{ticketsServer(w, "search_tickets", "delete_project")})
		refusedBy(e, err, "tool delete_project", "key company-app")
		wider := ticketsServer(w, "search_tickets")
		wider.URL = "https://" + w.otherIP + ":9443/mcp"
		_, err = app.SetMCP(e.Ctx, ws.ID, []client.MCPServer{wider})
		refusedBy(e, err, "MCP server tickets at "+wider.URL, "key company-app")
		Equal(e, "the list after refused changes", toolsOf(e, ws.ID), "tickets:search_tickets,get_ticket")
		evs := policyAudit(e, appID, "policy_refused")
		if len(evs) != 2 || evs[0].Data["operation"] != "mcp_change" || evs[0].WorkspaceID != ws.ID {
			e.T.Fatalf("refused changes recorded as %+v", evs)
		}
		_, err = app.SetMCP(e.Ctx, ws.ID, []client.MCPServer{ticketsServer(w, "search_tickets")})
		e.Must(err)
		if callTool(e, w, ws.ID, "get_ticket") {
			e.T.Fatal("a narrowed tool still answered")
		}
	})
}
