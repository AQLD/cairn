package acceptance

import (
	"encoding/json"
	"strings"
	"time"

	"github.com/AQLD/cairn/client"
)

// G6.13: restores load memory in the background (the workspace runs once
// gVisor's kernel state is back; pages follow, the ones touched first), and
// checkpoints leave out committed pages that are all zeros. Neither may cost a
// byte: the program checks its memory itself, again and again.

const memoryChecker = `python3 -c "
import os, time, json, hashlib
data = bytearray(os.urandom(192 << 20))
want = hashlib.sha256(data).hexdigest()
zeros = bytearray(64 << 20)
for i in range(0, len(zeros), 4096): zeros[i] = 0
zeros[(32 << 20) + 7] = 42
n = 0
while True:
    n += 1
    ok = hashlib.sha256(data).hexdigest() == want and zeros.count(0) == len(zeros) - 1 and zeros[(32 << 20) + 7] == 42
    json.dump({\"pid\": os.getpid(), \"n\": n, \"ok\": ok}, open(\"/tmp/m.tmp\", \"w\")); os.replace(\"/tmp/m.tmp\", \"/tmp/memory.json\")
    time.sleep(0.1)
"`

type memoryState struct {
	PID int  `json:"pid"`
	N   int  `json:"n"`
	OK  bool `json:"ok"`
}

// memoryChecked waits for a check the program made after now.
func memoryChecked(e *Env, ws string, after int) memoryState {
	e.T.Helper()
	deadline := time.Now().Add(60 * time.Second)
	for {
		var st memoryState
		if out, err := e.C.Run(e.Ctx, ws, "cat", "/tmp/memory.json"); err == nil && json.Unmarshal([]byte(strings.TrimSpace(out)), &st) == nil && st.N > after {
			return st
		}
		if time.Now().After(deadline) {
			e.T.Fatalf("the memory checker made no check after #%d", after)
		}
		time.Sleep(200 * time.Millisecond)
	}
}

func init() {
	register("G6.13", func(e *Env) {
		ws, err := e.C.CreateWorkspace(e.Ctx, client.CreateWorkspace{Name: "memory", Limits: client.Limits{MemoryMB: 1024}})
		e.Must(err)
		background(e, ws.ID, memoryChecker)
		first := memoryChecked(e, ws.ID, 0)
		if !first.OK {
			e.T.Fatal("the checker failed before any save")
		}
		same := func(what string, st memoryState) {
			e.T.Helper()
			if st.PID != first.PID {
				e.T.Fatalf("%s: process %d, want %d", what, st.PID, first.PID)
			}
			if !st.OK {
				e.T.Fatalf("%s: memory changed (check #%d)", what, st.N)
			}
		}

		sv, err := e.C.Save(e.Ctx, ws.ID, client.FullSave)
		e.Must(err)
		e.Resume(sv.ID)
		// straight away, while pages may still be loading behind the program
		again, err := e.C.SaveWith(e.Ctx, ws.ID, client.SaveOptions{Kind: client.FullSave, KeepRunning: true})
		e.Must(err)
		st := memoryChecked(e, ws.ID, first.N)
		same("after a resume and a save straight after it", st)

		e.Resume(again.ID)
		st = memoryChecked(e, ws.ID, st.N)
		same("after resuming the save taken mid-load", st)

		if _, err := e.C.PauseWorkspace(e.Ctx, ws.ID); err == nil {
			st = memoryChecked(e, ws.ID, st.N) // the read wakes it
			same("after a pause and wake", st)
		} else {
			e.ErrCode(err, "unsupported_by_runtime")
		}
	})
}
