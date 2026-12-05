package acceptance

import (
	"os"
	"os/exec"
	"strings"

	"github.com/AQLD/cairn/client"
)

// G10.18: commands take a workspace's name as well as its ID.

func cli(e *Env, args ...string) (string, error) {
	e.T.Helper()
	url, token := e.endpoint()
	cmd := exec.CommandContext(e.Ctx, cairnCLI(e), args...)
	cmd.Env = append(os.Environ(), "CAIRN_ENDPOINT="+url, "CAIRN_TOKEN="+token, "CAIRN_WORKSPACE=", "CAIRN_CONFIG="+e.T.TempDir()+"/none.json")
	out, err := cmd.CombinedOutput()
	return strings.TrimSpace(string(out)), err
}

func init() {
	register("G10.18.1", func(e *Env) {
		ws, err := e.C.CreateWorkspace(e.Ctx, client.CreateWorkspace{Name: "demo"})
		e.Must(err)
		if out, err := cli(e, "exec", "demo", "--", "sh", "-c", "echo hello > note.txt && cat note.txt"); err != nil || out != "hello" {
			e.T.Fatalf("cairn exec demo: %q, %v", out, err)
		}
		if out, err := cli(e, "save", "demo"); err != nil || !strings.Contains(out, "sv_") {
			e.T.Fatalf("cairn save demo: %q, %v", out, err)
		}
		saves, err := e.C.ListSaves(e.Ctx, ws.ID)
		e.Must(err)
		if len(saves) != 1 {
			e.T.Fatalf("the save by name went to %d saves of the workspace, want 1", len(saves))
		}
		if out, err := cli(e, "exec", ws.ID, "--", "cat", "note.txt"); err != nil || out != "hello" {
			e.T.Fatalf("by ID: %q, %v", out, err)
		}
	})

	register("G10.18.2", func(e *Env) {
		a, err := e.C.CreateWorkspace(e.Ctx, client.CreateWorkspace{Name: "twin"})
		e.Must(err)
		b, err := e.C.CreateWorkspace(e.Ctx, client.CreateWorkspace{Name: "twin"})
		e.Must(err)
		out, err := cli(e, "exec", "twin", "--", "true")
		if err == nil || !strings.Contains(out, a.ID) || !strings.Contains(out, b.ID) {
			e.T.Fatalf("an ambiguous name: %q, %v; want a refusal listing both IDs", out, err)
		}
	})
}
