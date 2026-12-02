package acceptance

import (
	"fmt"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/AQLD/cairn/client"
	"github.com/AQLD/cairn/internal/engine"
	"github.com/AQLD/cairn/internal/objstore"
	"github.com/AQLD/cairn/internal/objstore/s3test"
)

// G6.5 and G7.7: saves in object storage. The engine runs against an
// in-memory S3 (internal/objstore/s3test) that can drop connections; the S3
// client itself is also tested against a real S3-compatible server.

// withObjectStore restarts the engine with saves copied to a fresh store.
func withObjectStore(e *Env) *s3test.Server {
	e.T.Helper()
	srv := s3test.New()
	e.T.Cleanup(srv.Close)
	ep, _ := url.Parse(srv.URL)
	s3 := &objstore.S3{Endpoint: ep, Region: "us-east-1", Bucket: "saves", AccessKey: "k", SecretKey: "s", Attempts: 4}
	store := objstore.WithPrefix(s3, "cluster")
	e.RestartWith(func(c *engine.Config) { c.Objects = store })
	return srv
}

func manifestKey(id string) string { return "saves/cluster/saves/" + id + "/manifest.json" }

func init() {
	register("G6.5.1", func(e *Env) {
		srv := withObjectStore(e)
		ws := e.Workspace("uploads")
		e.Write(ws.ID, "work.txt", "keep me")

		// a flaky connection: the first try of every request is cut off, so
		// each upload step needs its retry. Counted per request, not overall:
		// the engine's other requests (owner records, listings) must not be
		// able to line up the drops so that one upload's tries all fail.
		var mu sync.Mutex
		seen := map[string]bool{}
		srv.SetFail(func(r *http.Request) bool {
			mu.Lock()
			defer mu.Unlock()
			k := r.Method + " " + r.URL.String()
			if seen[k] {
				return false
			}
			seen[k] = true
			return true
		})
		sv := e.Save(ws.ID)
		e.Must(e.Engine.SyncRemote(e.Ctx))
		got, err := e.C.GetSave(e.Ctx, sv.ID)
		e.Must(err)
		Equal(e, "uploaded despite dropped connections", got.Uploaded, true)

		// the store is down: saving still works here, nothing half-uploaded
		// ever looks complete, and the upload happens once it is back
		srv.SetFail(func(*http.Request) bool { return true })
		later := e.Save(ws.ID)
		if err := e.Engine.SyncRemote(e.Ctx); err == nil {
			e.T.Fatal("syncing to a store that is down reported success")
		}
		if _, ok := srv.Object(manifestKey(later.ID)); ok {
			e.T.Fatal("a save that failed to upload has a manifest in the store")
		}
		got, err = e.C.GetSave(e.Ctx, later.ID)
		e.Must(err)
		Equal(e, "save is ready here", string(got.State), "ready")
		Equal(e, "not marked uploaded", got.Uploaded, false)
		srv.SetFail(nil)
		e.Must(e.Engine.SyncRemote(e.Ctx))
		got, err = e.C.GetSave(e.Ctx, later.ID)
		e.Must(err)
		Equal(e, "uploaded once the store is back", got.Uploaded, true)
	})

	register("G6.5.2", func(e *Env) {
		srv := withObjectStore(e)
		ws := e.Workspace("verified")
		e.Write(ws.ID, "work.txt", "the real content")
		sv := e.Save(ws.ID)
		e.Must(e.Engine.SyncRemote(e.Ctx))
		fsName := fsFile(e, sv.ID)
		key := "saves/cluster/saves/" + sv.ID + "/" + fsName
		good, ok := srv.Object(key)
		if !ok {
			e.T.Fatalf("no %s in the store: %v", key, srv.Keys())
		}

		// the local copy is gone and the stored one is damaged: never used
		e.Must(os.RemoveAll(e.Engine.SaveDir(sv.ID)))
		bad := append([]byte{}, good...)
		bad[len(bad)/2] ^= 0xff
		srv.SetObject(key, bad)
		e.Write(ws.ID, "work.txt", "changed since")
		_, err := e.C.Resume(e.Ctx, sv.ID)
		e.ErrCode(err, "save_corrupt")
		if _, err := os.Stat(e.Engine.SaveDir(sv.ID)); err == nil {
			e.T.Fatal("a download that failed verification was put in place")
		}
		Equal(e, "workspace untouched", e.Read(ws.ID, "work.txt"), "changed since")

		// repaired in the store: the download verifies and the resume works
		srv.SetObject(key, good)
		e.Resume(sv.ID)
		Equal(e, "content after resume", e.Read(ws.ID, "work.txt"), "the real content")

		// damaged here, intact in the store: fetched again
		damageFile(e, filepath.Join(e.Engine.SaveDir(sv.ID), fsName))
		e.Write(ws.ID, "work.txt", "changed again")
		e.Resume(sv.ID)
		Equal(e, "content after self-repair", e.Read(ws.ID, "work.txt"), "the real content")
	})

	register("G6.5.3", func(e *Env) {
		// a fresh prefix in the store under test, so runs never meet
		raw := os.Getenv("CAIRN_TEST_S3")
		store, err := objstore.Open(raw)
		e.Must(err)
		store = objstore.WithPrefix(store, fmt.Sprintf("cairn-test-%d", time.Now().UnixNano()))
		e.RestartWith(func(c *engine.Config) { c.Objects = store })
		ws := e.Workspace("real-store")
		e.Write(ws.ID, "work.txt", "made here")
		e.Write(ws.ID, "big.bin", strings.Repeat("cairn", 2<<20)) // 10 MB: more than one part
		sv := e.Save(ws.ID)
		e.Must(e.Engine.SyncRemote(e.Ctx))
		got, err := e.C.GetSave(e.Ctx, sv.ID)
		e.Must(err)
		Equal(e, "uploaded", got.Uploaded, true)

		// this server loses its copy: a copy comes back from the store, verified
		e.Must(os.RemoveAll(e.Engine.SaveDir(sv.ID)))
		copies, err := e.C.Copy(e.Ctx, sv.ID, 1)
		e.Must(err)
		Equal(e, "file from the store", e.Read(copies[0].ID, "work.txt"), "made here")
		Equal(e, "big file from the store", len(e.Read(copies[0].ID, "big.bin")), 10<<20)
		// leave the store as found
		keys, err := store.List(e.Ctx, "")
		e.Must(err)
		for _, k := range keys {
			_ = store.Delete(e.Ctx, k)
		}
	})

	register("G6.5.4", func(e *Env) {
		withObjectStore(e)
		ws := e.Workspace("read-once")
		e.Write(ws.ID, "big.bin", strings.Repeat("0123456789abcdef", 1<<16)) // 1 MiB
		sv := e.Save(ws.ID)
		e.Must(e.Engine.SyncRemote(e.Ctx))

		// a save that is here is verified before every restore: one pass
		before := verifiedBytes(e)
		e.Resume(sv.ID)
		local := verifiedBytes(e) - before
		if local <= 0 {
			e.T.Fatalf("restoring a save that is here verified %d bytes, want every byte of it", local)
		}

		// only in object storage: downloaded, verified as it is put in place,
		// and restored from that copy without a second pass
		e.Must(os.RemoveAll(e.Engine.SaveDir(sv.ID)))
		before = verifiedBytes(e)
		e.Resume(sv.ID)
		Equal(e, "bytes verified restoring a downloaded save", verifiedBytes(e)-before, local)
		Equal(e, "content after the restore", len(e.Read(ws.ID, "big.bin")), 1<<20)
	})

	register("G7.7", func(e *Env) {
		withObjectStore(e)
		ws := e.Workspace("on-the-lost-server")
		e.Write(ws.ID, "work.txt", "made on the first server")
		quick := e.Save(ws.ID)
		var full *client.Save
		var pid int
		if e.Info.Capabilities.FullSave {
			background(e, ws.ID, counterProgram)
			pid = running(e, ws.ID).PID
			sv, err := e.C.Save(e.Ctx, ws.ID, client.FullSave)
			e.Must(err)
			full = sv
		}
		e.Must(e.Engine.SyncRemote(e.Ctx))

		// the server is lost: its disk with it. A new one, same bucket.
		_ = e.Engine.StopAll(e.Ctx)
		e.stop()
		lost := e.DataDir
		e.T.Cleanup(func() { unmountAll(lost) })
		e.DataDir = e.T.TempDir()
		e.start()

		saves, err := e.C.ListSaves(e.Ctx, ws.ID)
		e.Must(err)
		if len(saves) < 1 {
			e.T.Fatal("the new server does not know the lost server's saves")
		}
		copies, err := e.C.Copy(e.Ctx, quick.ID, 1)
		e.Must(err)
		Equal(e, "files carried over", e.Read(copies[0].ID, "work.txt"), "made on the first server")
		if full != nil {
			copies, err := e.C.Copy(e.Ctx, full.ID, 1)
			e.Must(err)
			Equal(e, "the process carries on elsewhere", running(e, copies[0].ID).PID, pid)
		}
	})
}

// verifiedBytes is how many bytes of saves the engine has read to verify them.
func verifiedBytes(e *Env) int64 {
	e.T.Helper()
	text, err := e.C.Metrics(e.Ctx)
	e.Must(err)
	for _, line := range strings.Split(text, "\n") {
		if v, ok := strings.CutPrefix(line, "cairn_save_verified_bytes_total "); ok {
			n, err := strconv.ParseFloat(v, 64)
			e.Must(err)
			return int64(n)
		}
	}
	e.T.Fatalf("no cairn_save_verified_bytes_total in the metrics:\n%s", text)
	return 0
}
