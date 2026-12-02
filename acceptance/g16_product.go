package acceptance

import (
	"strings"
	"time"

	"github.com/AQLD/cairn/client"
)

// G16: a product gives each of its users an agent computer that is always
// there. The product holds the engine's token; each user acts through an own
// key the product made for them.

// userKey makes an own write key for one of the product's users.
func userKey(e *Env, name string) *client.Client {
	e.T.Helper()
	k, err := e.C.CreateOwnKey(e.Ctx, name, "write")
	e.Must(err)
	url, _ := e.endpoint()
	return client.New(url, k.Token)
}

func init() {
	register("G16.1", func(e *Env) {
		withAuth(e)
		alice, bob := userKey(e, "user-alice"), userKey(e, "user-bob")
		wa, err := alice.CreateWorkspace(e.Ctx, client.CreateWorkspace{Name: "alice"})
		e.Must(err)
		e.Must(alice.WriteFile(e.Ctx, wa.ID, "notes.txt", []byte("alice's notes")))
		if _, err := alice.Exec(e.Ctx, wa.ID, client.Exec{Command: []string{"sh", "-c", "nohup sleep 100001 >/dev/null 2>&1 &"}}); err != nil {
			e.T.Fatal(err)
		}
		wb, err := bob.CreateWorkspace(e.Ctx, client.CreateWorkspace{Name: "bob"})
		e.Must(err)

		// through the API, bob's key does not see alice's computer at all
		list, err := bob.ListWorkspaces(e.Ctx)
		e.Must(err)
		if len(list) != 1 || list[0].ID != wb.ID {
			e.T.Fatalf("bob's workspaces: %+v, want only his own", list)
		}
		_, err = bob.GetWorkspace(e.Ctx, wa.ID)
		e.ErrCode(err, "not_found")
		_, err = bob.ReadFile(e.Ctx, wa.ID, "notes.txt")
		e.ErrCode(err, "not_found")
		_, err = bob.Exec(e.Ctx, wa.ID, client.Exec{Command: []string{"true"}})
		e.ErrCode(err, "not_found")

		// inside his computer, nothing of alice's: no files, no processes
		if out := e.Sh(wb.ID, "cat /root/notes.txt 2>&1 || true"); strings.Contains(out, "alice's notes") {
			e.T.Fatal("bob's workspace reads alice's file")
		}
		if n := runningCount(e, wb.ID, "sleep 100001"); n != 0 {
			e.T.Fatalf("bob's workspace sees %d of alice's processes", n)
		}
		if n := runningCount(e, wa.ID, "sleep 100001"); n != 1 {
			e.T.Fatalf("alice's own process: %d running, want 1 (nothing to check otherwise)", n)
		}
	})

	register("G16.2", func(e *Env) {
		withQuotaAuth(e, nil)
		user := userKey(e, "user-carol")
		ws, err := user.CreateWorkspace(e.Ctx, client.CreateWorkspace{Name: "carol"})
		e.Must(err)
		e.Must(user.WriteFile(e.Ctx, ws.ID, "work.txt", []byte("half done")))
		background(e, ws.ID, counterProgram)
		before := running(e, ws.ID)

		// the product gives this user a little run time; the user uses it up
		_, err = e.C.SetQuota(e.Ctx, ws.ID, client.Quota{RunSeconds: 2})
		e.Must(err)
		waitOverQuota(e, ws.ID)
		_, err = user.Exec(e.Ctx, ws.ID, client.Exec{Command: []string{"true"}})
		e.ErrCode(err, "quota_exceeded")
		got, err := user.ReadFile(e.Ctx, ws.ID, "work.txt")
		e.Must(err)
		Equal(e, "the user's work at the quota", string(got), "half done")

		// the user upgrades: the same computer carries on, process included
		_, err = e.C.SetQuota(e.Ctx, ws.ID, client.Quota{RunSeconds: 3600})
		e.Must(err)
		_, err = user.Exec(e.Ctx, ws.ID, client.Exec{Command: []string{"true"}})
		e.Must(err)
		after := running(e, ws.ID)
		Equal(e, "the same process after the upgrade", after.PID, before.PID)
	})

	register("G16.3", func(e *Env) {
		withAuth(e)
		user := userKey(e, "user-dan")
		ws, err := user.CreateWorkspace(e.Ctx, client.CreateWorkspace{Name: "dan"})
		e.Must(err)
		e.Must(user.WriteFile(e.Ctx, ws.ID, "work.txt", []byte("kept")))
		background(e, ws.ID, counterProgram)
		before := running(e, ws.ID)
		if sandboxProcs(ws.ID) == 0 {
			e.T.Fatal("no sandbox processes before the pause: nothing to check")
		}

		// the user goes away; once idle, the computer costs only its storage
		e.Clock.Advance(2 * time.Hour)
		n, err := e.Engine.PauseIdle(e.Ctx, time.Hour)
		e.Must(err)
		Equal(e, "paused when idle", n, 1)
		Equal(e, "sandbox processes while paused", sandboxProcs(ws.ID), 0)
		Equal(e, "cgroup while paused", hasCgroup(ws.ID), false)
		// reading the user's files does not wake it
		got, err := user.ReadFile(e.Ctx, ws.ID, "work.txt")
		e.Must(err)
		Equal(e, "files while paused", string(got), "kept")
		wsState(e, ws.ID, "paused")

		// the user's next request wakes it as it was
		res, err := user.Exec(e.Ctx, ws.ID, client.Exec{Command: []string{"echo", "back"}})
		e.Must(err)
		Equal(e, "first command after the pause", strings.TrimSpace(res.Stdout), "back")
		Equal(e, "the same process after waking", running(e, ws.ID).PID, before.PID)
	})
}
