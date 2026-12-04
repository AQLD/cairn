package acceptance

import (
	"strings"

	"github.com/AQLD/cairn/client"
)

// G1.17: programs inside a workspace reach their own servers at localhost.
// Images exported from Docker carry no /etc/hosts (Docker adds one when a
// container starts), so the engine writes one unless the workspace has its
// own.

// resolveAddr prints the address a name resolveAddr to inside a workspace.
const resolveAddr = `import socket, sys; print(socket.getaddrinfo(sys.argv[1], 80, socket.AF_INET)[0][4][0])`

func init() {
	register("G1.17.1", func(e *Env) {
		for _, network := range []bool{false, true} {
			ws, err := e.C.CreateWorkspace(e.Ctx, client.CreateWorkspace{Name: "localhost", Network: network})
			e.Must(err)
			got, err := e.C.Run(e.Ctx, ws.ID, "python3", "-c", resolveAddr, "localhost")
			if err != nil {
				e.T.Fatalf("network %v: localhost does not resolve: %v", network, err)
			}
			Equal(e, "localhost (network "+map[bool]string{false: "off", true: "on"}[network]+")", strings.TrimSpace(got), "127.0.0.1")
			// what a dev server and its test suite actually do
			e.Sh(ws.ID, `nohup python3 -m http.server 8765 --bind 127.0.0.1 >/dev/null 2>&1 &`)
			out := e.Sh(ws.ID, `for i in 1 2 3 4 5 6 7 8 9 10; do python3 -c "import urllib.request; print(urllib.request.urlopen('http://localhost:8765/').status)" 2>/dev/null && exit 0; sleep 0.3; done; exit 1`)
			Equal(e, "a server reached at localhost", strings.TrimSpace(out), "200")
		}
	})

	register("G1.17.2", func(e *Env) {
		// a copy resolves localhost too, and its files are exactly its save's:
		// the hosts file is the same in every workspace
		ws := e.Workspace("hosts-copy")
		before := e.Sh(ws.ID, "cat /etc/hosts")
		sv, err := e.C.Save(e.Ctx, ws.ID, client.FullSave)
		e.Must(err)
		copies, err := e.C.Copy(e.Ctx, sv.ID, 1)
		e.Must(err)
		got, err := e.C.Run(e.Ctx, copies[0].ID, "python3", "-c", resolveAddr, "localhost")
		if err != nil {
			e.T.Fatalf("localhost does not resolve in a copy: %v", err)
		}
		Equal(e, "localhost in a copy", strings.TrimSpace(got), "127.0.0.1")
		Equal(e, "the copy's /etc/hosts", e.Sh(copies[0].ID, "cat /etc/hosts"), before)
	})

	register("G1.17.3", func(e *Env) {
		ws := e.Workspace("own-hosts")
		e.Sh(ws.ID, `printf '127.0.0.1 localhost\n10.9.8.7 db.internal\n' > /etc/hosts`)
		// a restart (quick save, then resume) writes the engine's files again;
		// the workspace's own hosts file must survive it untouched
		sv := e.Save(ws.ID)
		e.Resume(sv.ID)
		Equal(e, "the workspace's own /etc/hosts", e.Sh(ws.ID, "cat /etc/hosts"), "127.0.0.1 localhost\n10.9.8.7 db.internal\n")

		// lines added to the engine's file stay too (docs/compatibility.md
		// suggests adding the workspace's own name that way)
		ws2 := e.Workspace("added-hosts")
		e.Sh(ws2.ID, `echo "127.0.1.1 $(hostname)" >> /etc/hosts`)
		want := e.Sh(ws2.ID, "cat /etc/hosts")
		e.Resume(e.Save(ws2.ID).ID)
		Equal(e, "a line added to the engine's /etc/hosts", e.Sh(ws2.ID, "cat /etc/hosts"), want)
		name := strings.TrimSpace(e.Sh(ws2.ID, "hostname"))
		if _, err := e.C.Run(e.Ctx, ws2.ID, "python3", "-c", resolveAddr, name); err != nil {
			e.T.Fatalf("the name added to /etc/hosts does not resolve: %v", err)
		}
	})
}
