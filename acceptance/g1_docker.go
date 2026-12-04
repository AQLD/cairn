package acceptance

import (
	"os"
	"strconv"
	"strings"
	"time"

	"github.com/AQLD/cairn/client"
)

// G1.16: a coding agent builds and runs Docker images inside its workspace.
// The workspace comes from the docker-tools template (the official
// Docker-in-Docker image) and is created with Docker on; the agent starts
// dockerd the way docs/compatibility.md says. Nothing is pulled from a
// registry: the base image is imported from the workspace's own files.

// dockerdCommand is how docs/compatibility.md says to start Docker in a
// workspace: gVisor has no nftables and no iptables addrtype match, so
// Docker's bridge network is off and containers share the workspace's.
const dockerdCommand = "exec dockerd --iptables=false --ip6tables=false --bridge=none > /var/log/dockerd.log 2>&1"

func dockerTemplate(e *Env) {
	e.T.Helper()
	f, err := os.Open(os.Getenv("CAIRN_TEST_DOCKER_TOOLS"))
	e.Must(err)
	defer f.Close()
	_, err = e.C.ImportTemplate(e.Ctx, "docker-tools", f)
	e.Must(err)
}

// dockerWorkspace makes a workspace with Docker on, starts dockerd in it and
// gives it a base image to build from.
func dockerWorkspace(e *Env, name string) *client.Workspace {
	e.T.Helper()
	dockerTemplate(e)
	ws, err := e.C.CreateWorkspace(e.Ctx, client.CreateWorkspace{Name: name, Template: "docker-tools", Docker: true})
	e.Must(err)
	if !ws.Docker {
		e.T.Fatalf("the workspace does not report Docker on: %+v", ws)
	}
	background(e, ws.ID, dockerdCommand)
	waitFor(e, "dockerd to answer", 60*time.Second, func() bool {
		res, err := e.C.Exec(e.Ctx, ws.ID, client.Exec{Command: []string{"docker", "info"}, TimeoutMS: 10_000})
		return err == nil && res.ExitCode == 0
	})
	e.Sh(ws.ID, "tar -C / -c bin lib sbin etc usr/bin usr/lib 2>/dev/null | docker import - local/base >/dev/null")
	return ws
}

func init() {
	register("G1.16.1", func(e *Env) {
		ws := dockerWorkspace(e, "docker-build")
		e.Sh(ws.ID, `mkdir -p /root/app && printf 'FROM local/base\nRUN echo built > /made\nCMD cat /made\n' > /root/app/Dockerfile`)
		e.Sh(ws.ID, "docker build -q --network host -t app /root/app >/dev/null")
		Equal(e, "the built image runs", e.Sh(ws.ID, "docker run --rm --network host app"), "built\n")
		if out := e.Sh(ws.ID, "docker images --format '{{.Repository}}'"); !strings.Contains(out, "app") {
			e.T.Fatalf("the image is not listed: %q", out)
		}
	})

	register("G1.16.2", func(e *Env) {
		ws := dockerWorkspace(e, "docker-save")
		e.Sh(ws.ID, `docker run -d --network host --name counter local/base sh -c 'n=0; while :; do n=$((n+1)); echo $n > /n; sleep 0.2; done' >/dev/null`)
		counter := func() string {
			res, err := e.C.Exec(e.Ctx, ws.ID, client.Exec{Command: []string{"docker", "exec", "counter", "cat", "/n"}, TimeoutMS: 10_000})
			if err != nil || res.ExitCode != 0 {
				return ""
			}
			return strings.TrimSpace(res.Stdout)
		}
		deadline := time.Now().Add(15 * time.Second)
		for counter() == "" {
			if time.Now().After(deadline) {
				e.T.Fatalf("the container never counted:\n%s\n%s", e.Sh(ws.ID, "docker ps -a"), e.Sh(ws.ID, "docker logs counter 2>&1 | tail -5"))
			}
			time.Sleep(300 * time.Millisecond)
		}
		pid := strings.TrimSpace(e.Sh(ws.ID, "docker inspect -f '{{.State.Pid}}' counter"))
		before := counter()
		sv, err := e.C.Save(e.Ctx, ws.ID, client.FullSave)
		e.Must(err)
		e.Resume(sv.ID)
		time.Sleep(time.Second)
		Equal(e, "the container's process after resume", strings.TrimSpace(e.Sh(ws.ID, "docker inspect -f '{{.State.Pid}}' counter")), pid)
		after := counter()
		if len(after) < len(before) || (len(after) == len(before) && after <= before) {
			e.T.Fatalf("the container's counter went from %s to %s: it is not running on", before, after)
		}
	})

	register("G1.16.3", func(e *Env) {
		dockerTemplate(e)
		ws, err := e.C.CreateWorkspace(e.Ctx, client.CreateWorkspace{Name: "no-docker", Template: "docker-tools"})
		e.Must(err)
		background(e, ws.ID, dockerdCommand)
		time.Sleep(5 * time.Second)
		res, err := e.C.Exec(e.Ctx, ws.ID, client.Exec{Command: []string{"docker", "info"}, TimeoutMS: 10_000})
		e.Must(err)
		if res.ExitCode == 0 {
			e.T.Fatal("a Docker daemon runs in a workspace created without Docker")
		}
		// and it keeps Docker's default capabilities: no CAP_SYS_ADMIN (bit 21)
		capEff := strings.Fields(e.Sh(ws.ID, "grep CapEff /proc/self/status"))
		if len(capEff) != 2 {
			e.T.Fatalf("CapEff: %q", capEff)
		}
		caps, err := strconv.ParseUint(capEff[1], 16, 64)
		e.Must(err)
		if caps&(1<<21) != 0 {
			e.T.Fatalf("a workspace without Docker has CAP_SYS_ADMIN (CapEff %s)", capEff[1])
		}
	})

	register("G1.16.4", func(e *Env) {
		if e.Info.Capabilities.Docker {
			e.T.Skip("this runtime can run Docker inside a workspace; G1.16.1-3 check it")
		}
		_, err := e.C.CreateWorkspace(e.Ctx, client.CreateWorkspace{Name: "docker-here", Docker: true})
		e.ErrCode(err, "unsupported_by_runtime")
	})
}
