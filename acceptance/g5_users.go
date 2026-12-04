package acceptance

import (
	"sort"
	"strings"

	"github.com/AQLD/cairn/client"
)

// G5.12: each employee's agent acts as that employee. A workspace belongs to
// one of the company's users, named by the company's own ID for them, and
// carries the app's labels; a key bound to a user can make workspaces for
// that user only.

func ids(ws []client.Workspace) string {
	var out []string
	for _, w := range ws {
		out = append(out, w.ID)
	}
	sort.Strings(out)
	return strings.Join(out, ",")
}

func init() {
	register("G5.12.1", func(e *Env) {
		withAuth(e)
		// the company's app: one key, acting for every employee
		app, _ := keyClient(e, "company-app", "write")
		mk := func(name, user string, labels map[string]string) *client.Workspace {
			e.T.Helper()
			ws, err := app.CreateWorkspace(e.Ctx, client.CreateWorkspace{Name: name, User: user, Labels: labels})
			e.Must(err)
			return ws
		}
		a1 := mk("alice-research", "alice@corp.example", map[string]string{"team": "data", "app": "assistant"})
		a2 := mk("alice-coding", "alice@corp.example", map[string]string{"team": "data", "app": "coder"})
		b1 := mk("bob-research", "bob@corp.example", map[string]string{"team": "sales", "app": "assistant"})
		got, err := app.GetWorkspace(e.Ctx, a1.ID)
		e.Must(err)
		Equal(e, "the workspace's user", got.User, "alice@corp.example")
		Equal(e, "its labels", got.Labels["team"]+"/"+got.Labels["app"], "data/assistant")

		find := func(user string, labels map[string]string) string {
			e.T.Helper()
			ws, err := app.FindWorkspaces(e.Ctx, user, labels)
			e.Must(err)
			return ids(ws)
		}
		Equal(e, "alice's workspaces", find("alice@corp.example", nil), ids([]client.Workspace{*a1, *a2}))
		Equal(e, "bob's", find("bob@corp.example", nil), b1.ID)
		Equal(e, "the assistant app's", find("", map[string]string{"app": "assistant"}), ids([]client.Workspace{*a1, *b1}))
		Equal(e, "alice's in the coder app", find("alice@corp.example", map[string]string{"app": "coder"}), a2.ID)
		Equal(e, "nobody's", find("carol@corp.example", nil), "")

		_, err = app.CreateWorkspace(e.Ctx, client.CreateWorkspace{Name: "bad", Labels: map[string]string{"no spaces": "x"}})
		e.ErrCode(err, "invalid_argument")
	})

	register("G5.12.2", func(e *Env) {
		withAuth(e)
		k, err := e.C.CreateUserKey(e.Ctx, "bob-agent", "write", "bob@corp.example")
		e.Must(err)
		Equal(e, "the key's user", k.User, "bob@corp.example")
		url, _ := e.endpoint()
		bob := client.New(url, k.Token)

		// its workspaces are bob's, whether it says so or not
		ws, err := bob.CreateWorkspace(e.Ctx, client.CreateWorkspace{Name: "bobs"})
		e.Must(err)
		Equal(e, "a workspace made by bob's key", ws.User, "bob@corp.example")
		_, err = bob.CreateWorkspace(e.Ctx, client.CreateWorkspace{Name: "as-alice", User: "alice@corp.example"})
		e.ErrCode(err, "invalid_argument")

		// an own key bound to no user cannot name one; a key for everyone cannot be bound
		own, _ := e.C.CreateOwnKey(e.Ctx, "unbound", "write")
		unbound := client.New(url, own.Token)
		_, err = unbound.CreateWorkspace(e.Ctx, client.CreateWorkspace{Name: "claims", User: "alice@corp.example"})
		e.ErrCode(err, "invalid_argument")
		_, err = e.C.CreateKey(e.Ctx, "x", "write") // fine: a key for everyone, no user
		e.Must(err)
		_, err = e.C.CreateUserKey(e.Ctx, "admin-for-bob", "admin", "bob@corp.example")
		e.ErrCode(err, "invalid_argument")
	})

	register("G5.12.3", func(e *Env) {
		withAuth(e)
		app, _ := keyClient(e, "company-app", "write")
		ws, err := app.CreateWorkspace(e.Ctx, client.CreateWorkspace{Name: "alice", User: "alice@corp.example", Labels: map[string]string{"app": "assistant"}})
		e.Must(err)
		e.Must(app.WriteFile(e.Ctx, ws.ID, "notes.txt", []byte("hers")))
		sv, err := app.Save(e.Ctx, ws.ID, client.QuickSave)
		e.Must(err)
		copies, err := app.Copy(e.Ctx, sv.ID, 1)
		e.Must(err)
		Equal(e, "a copy's user", copies[0].User, "alice@corp.example")
		Equal(e, "a copy's labels", copies[0].Labels["app"], "assistant")
		_, err = app.Resume(e.Ctx, sv.ID)
		e.Must(err)
		e.Restart()
		got, err := e.C.GetWorkspace(e.Ctx, ws.ID)
		e.Must(err)
		Equal(e, "after a resume and an engine restart: user", got.User, "alice@corp.example")
		Equal(e, "and labels", got.Labels["app"], "assistant")
		mine, err := e.C.FindWorkspaces(e.Ctx, "alice@corp.example", nil)
		e.Must(err)
		Equal(e, "alice's workspaces after a restart", len(mine), 2)
	})
}
