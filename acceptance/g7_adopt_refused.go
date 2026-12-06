package acceptance

import (
	"errors"
	"strings"

	"github.com/AQLD/cairn/client"
	"github.com/AQLD/cairn/internal/failpoint"
	"github.com/AQLD/cairn/internal/runtime"
)

// gVisor's own refusal of a save made on a Ryzen 9600X, restored on a
// Celeron J4125 (2026-12-05): one machine cannot have two CPUs, so the
// scenarios inject it where restores fail.
var cpuRefusal = runtime.RestoreRefusal(errors.New(`runsc restore: exit status 128: starting container: restoring container "cairn-ws": failed to load kernel: incompatible FeatureSet: missing features: map[fma:{} avx:{} f16c:{} bmi1:{} avx2:{}]`))

func workspaceIDs(e *Env) []string {
	e.T.Helper()
	list, err := e.C.ListWorkspaces(e.Ctx)
	e.Must(err)
	var ids []string
	for _, w := range list {
		ids = append(ids, w.ID)
	}
	return ids
}

func init() {
	register("G7.17.5", func(e *Env) {
		ws, sv, _ := lostServer(e)
		e.Failpoints.Enable(failpoint.CopyBeforeRunning, cpuRefusal)
		_, err := e.C.ResumeWith(e.Ctx, sv.ID, client.ResumeOptions{Adopt: true})
		e.ErrCode(err, "unsupported_by_runtime")
		if msg := err.Error(); !strings.Contains(msg, "CPU") || !strings.Contains(msg, "avx2") || !strings.Contains(msg, "quick save") {
			e.T.Fatalf("refusal %q: want it to name the CPU, its missing features and the quick save", msg)
		}
		if ids := workspaceIDs(e); len(ids) != 0 {
			e.T.Fatalf("a refused adopt left workspaces behind: %v", ids)
		}
		// nothing blocks a later adopt (here, once the server can restore it)
		e.Failpoints.Disable(failpoint.CopyBeforeRunning)
		got, err := e.C.ResumeWith(e.Ctx, sv.ID, client.ResumeOptions{Adopt: true})
		e.Must(err)
		Equal(e, "adopted on the second try, under its own ID", got.ID, ws.ID)
		Equal(e, "files", e.Read(ws.ID, "work.txt"), "made on the first server")
	})

	register("G2.9", func(e *Env) {
		ws := e.Workspace("copy-source")
		e.Write(ws.ID, "a.txt", "copy me")
		sv := e.Save(ws.ID)
		e.Failpoints.Enable(failpoint.CopyBeforeRunning, cpuRefusal)
		_, err := e.C.Copy(e.Ctx, sv.ID, 2)
		e.ErrCode(err, "unsupported_by_runtime")
		if ids := workspaceIDs(e); len(ids) != 1 || ids[0] != ws.ID {
			e.T.Fatalf("workspaces after failed copies: %v, want only the source %s", ids, ws.ID)
		}
		e.Failpoints.Disable(failpoint.CopyBeforeRunning)
		copies, err := e.C.Copy(e.Ctx, sv.ID, 2)
		e.Must(err)
		Equal(e, "copies made once the restore works", len(copies), 2)
		Equal(e, "a copy's files", e.Read(copies[0].ID, "a.txt"), "copy me")
	})
}
