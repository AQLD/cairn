package acceptance

import (
	"archive/tar"
	"compress/gzip"
	"crypto/rand"
	"encoding/hex"
	"fmt"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"runtime"
	"strconv"
	"strings"
	"time"

	"github.com/AQLD/cairn/client"
)

// G10.17: install.sh --server, run for real as root under systemd, side by
// side with anything already on the machine: its own service name, a unit in
// /run (gone at reboot), and every folder under the test's own temp dirs.

// serverInstall is one installed engine and the releases it installs from.
type serverInstall struct {
	e                                  *Env
	releases                           string // served over HTTP
	url                                string
	bin, etc, data, gvisor, config     string
	service, unitDir, listen, template string
}

func newServerInstall(e *Env) *serverInstall {
	e.T.Helper()
	root := e.T.TempDir()
	srv := httptest.NewServer(http.FileServer(http.Dir(root)))
	e.T.Cleanup(srv.Close)
	var b [4]byte
	_, _ = rand.Read(b[:])
	l, err := net.Listen("tcp", "127.0.0.1:0")
	e.Must(err)
	port := strconv.Itoa(l.Addr().(*net.TCPAddr).Port)
	l.Close()
	dir := e.T.TempDir()
	s := &serverInstall{e: e, releases: root, url: srv.URL,
		bin: filepath.Join(dir, "bin"), etc: filepath.Join(dir, "etc"), data: filepath.Join(dir, "data"),
		gvisor: filepath.Join(dir, "gvisor"), config: filepath.Join(dir, "config.json"),
		service: "cairnd-accept-" + hex.EncodeToString(b[:]), unitDir: "/run/systemd/system",
		listen: "127.0.0.1:" + port, template: "base=" + os.Getenv("CAIRN_TEST_TEMPLATE")}
	// the gVisor release the host has, as if installed: no 120 MB download
	release := runscRelease(e)
	e.Must(os.MkdirAll(filepath.Join(s.gvisor, release), 0o755))
	runsc, err := exec.LookPath("runsc")
	e.Must(err)
	real, err := filepath.EvalSymlinks(runsc)
	e.Must(err)
	e.Must(os.Symlink(real, filepath.Join(s.gvisor, release, "runsc")))
	// as if this installer had put it there (G10.17.5 is the case where
	// it was there before)
	e.Must(os.WriteFile(filepath.Join(s.gvisor, ".installed-by-cairn"), []byte(release+"\n"), 0o644))
	e.T.Cleanup(func() {
		_ = exec.Command("systemctl", "disable", "--now", s.service).Run()
		_ = os.Remove(filepath.Join(s.unitDir, s.service+".service"))
		_ = exec.Command("systemctl", "daemon-reload").Run()
		unmountAll(s.data)
	})
	return s
}

// runscRelease is the release of the runsc on PATH ("runsc version
// release-20261005.0" → 20261005).
func runscRelease(e *Env) string {
	e.T.Helper()
	out, err := exec.Command("runsc", "--version").Output()
	e.Must(err)
	m := regexp.MustCompile(`release-(\d+)`).FindSubmatch(out)
	if m == nil {
		e.T.Fatalf("no release in runsc --version: %s", out)
	}
	return string(m[1])
}

// release builds what release.yml publishes for this machine's server
// install: cairn, cairnd, cairn-init and versions.env in a tar.gz, and
// SHA256SUMS.
func (s *serverInstall) release(version string) {
	e := s.e
	e.T.Helper()
	dir := filepath.Join(s.releases, version)
	name := fmt.Sprintf("cairn_%s_linux_%s", version, runtime.GOARCH)
	build := e.T.TempDir()
	for _, p := range []string{"cairn", "cairnd"} {
		cmd := exec.CommandContext(e.Ctx, "go", "build", "-ldflags", "-X main.buildVersion="+version, "-o", filepath.Join(build, p), "../cmd/"+p)
		cmd.Env = append(os.Environ(), "CGO_ENABLED=0")
		if out, err := cmd.CombinedOutput(); err != nil {
			e.T.Fatalf("building %s: %v\n%s", p, err, out)
		}
	}
	copyFile(e, testInit(e.T), filepath.Join(build, "cairn-init"), 0o755)
	e.Must(os.WriteFile(filepath.Join(build, "versions.env"), []byte("RUNSC_RELEASE="+runscRelease(e)+"\n"), 0o644))

	e.Must(os.MkdirAll(dir, 0o755))
	f, err := os.Create(filepath.Join(dir, name+".tar.gz"))
	e.Must(err)
	gz := gzip.NewWriter(f)
	tw := tar.NewWriter(gz)
	e.Must(tw.WriteHeader(&tar.Header{Name: name + "/", Typeflag: tar.TypeDir, Mode: 0o755}))
	for _, p := range []string{"cairn", "cairnd", "cairn-init", "versions.env"} {
		data, err := os.ReadFile(filepath.Join(build, p))
		e.Must(err)
		e.Must(tw.WriteHeader(&tar.Header{Name: name + "/" + p, Mode: 0o755, Size: int64(len(data))}))
		_, err = tw.Write(data)
		e.Must(err)
	}
	e.Must(tw.Close())
	e.Must(gz.Close())
	e.Must(f.Close())
	sum := sha256File(e, filepath.Join(dir, name+".tar.gz"))
	e.Must(os.WriteFile(filepath.Join(dir, "SHA256SUMS"), []byte(sum+"  "+name+".tar.gz\n"), 0o644))
}

// install runs install.sh --server as a user would (piped into sh) for version.
func (s *serverInstall) install(version string, args ...string) (string, error) {
	cmd := exec.CommandContext(s.e.Ctx, "sh", append([]string{"-s", "--", "--server"}, args...)...)
	script, err := os.Open("../install.sh")
	s.e.Must(err)
	defer script.Close()
	cmd.Stdin = script
	// test releases are unsigned (G10.8.2 covers signatures)
	cmd.Env = append(envWithPath(withoutCommand("cosign")),
		"CAIRN_VERSION="+version, "CAIRN_DOWNLOAD_BASE="+s.url+"/"+version,
		"CAIRN_INSTALL="+s.bin, "CAIRN_SERVER_ETC="+s.etc, "CAIRN_DATA="+s.data, "CAIRN_SERVER_GVISOR="+s.gvisor,
		"CAIRN_SERVER_SERVICE="+s.service, "CAIRN_SERVER_UNIT_DIR="+s.unitDir, "CAIRN_SERVER_CONFIG="+s.config,
		"CAIRN_LISTEN="+s.listen, "CAIRN_TEMPLATE="+s.template, "SUDO_USER=")
	out, err := cmd.CombinedOutput()
	return string(out), err
}

func (s *serverInstall) mustInstall(version string) string {
	s.e.T.Helper()
	out, err := s.install(version)
	if err != nil {
		s.e.T.Fatalf("install %s: %v\n%s", version, err, out)
	}
	return out
}

// cli runs the installed CLI with the config the installer wrote.
func (s *serverInstall) cli(args ...string) (string, error) {
	cmd := exec.CommandContext(s.e.Ctx, filepath.Join(s.bin, "cairn"), args...)
	cmd.Env = append(os.Environ(), "CAIRN_CONFIG="+s.config, "CAIRN_ENDPOINT=", "CAIRN_TOKEN=")
	out, err := cmd.CombinedOutput()
	return strings.TrimSpace(string(out)), err
}

func (s *serverInstall) mustCLI(args ...string) string {
	s.e.T.Helper()
	out, err := s.cli(args...)
	if err != nil {
		s.e.T.Fatalf("cairn %s: %v\n%s", strings.Join(args, " "), err, out)
	}
	return out
}

func (s *serverInstall) systemctl(verb string) string {
	out, _ := exec.Command("systemctl", verb, s.service).CombinedOutput()
	return strings.TrimSpace(string(out))
}

func (s *serverInstall) token() string {
	s.e.T.Helper()
	b, err := os.ReadFile(filepath.Join(s.etc, "cairnd.env"))
	s.e.Must(err)
	m := regexp.MustCompile(`(?m)^CAIRN_TOKEN=(\S+)$`).FindSubmatch(b)
	if m == nil {
		s.e.T.Fatal("no CAIRN_TOKEN in cairnd.env")
	}
	return string(m[1])
}

// counter starts a background process in a new workspace that writes its
// pid and a count every 200 ms, and returns the workspace.
// counter starts a process counting in /root/counter; each count is written
// beside it and renamed into place, so a read never finds the file emptied
// between truncate and write (G10.17.2 read "" once on GitHub's runners).
func (s *serverInstall) counter() string {
	s.e.T.Helper()
	ws := s.mustCLI("create")
	s.mustCLI("exec", ws, "--", "sh", "-c", `nohup sh -c 'i=0; while :; do i=$((i+1)); echo "$$ $i" > /root/counter.new; mv /root/counter.new /root/counter; sleep 0.2; done' >/dev/null 2>&1 &`)
	time.Sleep(time.Second)
	return ws
}

// pidCount is the counter process's pid and count.
func (s *serverInstall) pidCount(ws string) (string, int) {
	s.e.T.Helper()
	f := strings.Fields(s.mustCLI("exec", ws, "--", "cat", "/root/counter"))
	if len(f) != 2 {
		s.e.T.Fatalf("counter file: %q", f)
	}
	n, err := strconv.Atoi(f[1])
	s.e.Must(err)
	return f[0], n
}

// stillCounting fails unless ws's counter is the same process, still going.
func (s *serverInstall) stillCounting(what, ws, pid string, before int) {
	s.e.T.Helper()
	time.Sleep(time.Second)
	p, n := s.pidCount(ws)
	Equal(s.e, what+": counter process", p, pid)
	if n <= before {
		s.e.T.Fatalf("%s: counter stuck at %d (was %d)", what, n, before)
	}
}

func mode(e *Env, path string) os.FileMode {
	e.T.Helper()
	fi, err := os.Stat(path)
	e.Must(err)
	return fi.Mode().Perm()
}

func init() {
	register("G10.17.1", func(e *Env) {
		s := newServerInstall(e)
		s.release("v0.0.1-test")
		out := s.mustInstall("v0.0.1-test")
		if !strings.Contains(out, "a workspace ran a command: ok from Linux") {
			e.T.Fatalf("the installer did not report its workspace check:\n%s", out)
		}
		Equal(e, "service", s.systemctl("is-active"), "active")
		Equal(e, "service at boot", s.systemctl("is-enabled"), "enabled")
		Equal(e, "client config mode", mode(e, s.config), os.FileMode(0o600))
		Equal(e, "settings mode", mode(e, filepath.Join(s.etc, "cairnd.env")), os.FileMode(0o600))
		Equal(e, "version", s.mustCLI("version"), "v0.0.1-test")
		ws := s.mustCLI("create")
		Equal(e, "a command", s.mustCLI("exec", ws, "--", "echo", "hi"), "hi")

		anon := client.New("http://"+s.listen, "")
		_, err := anon.ListWorkspaces(e.Ctx)
		e.ErrCode(err, "unauthorized")
		_, err = client.New("http://"+s.listen, s.token()).ListWorkspaces(e.Ctx)
		e.Must(err)
	})

	register("G10.17.2", func(e *Env) {
		s := newServerInstall(e)
		s.release("v0.0.1-test")
		s.mustInstall("v0.0.1-test")
		token := s.token()
		ws := s.counter()
		pid, n := s.pidCount(ws)

		s.release("v0.0.2-test")
		out := s.mustInstall("v0.0.2-test")
		if !strings.Contains(out, "keeping") {
			e.T.Fatalf("the upgrade did not keep the settings:\n%s", out)
		}
		Equal(e, "version after the upgrade", s.mustCLI("version"), "v0.0.2-test")
		Equal(e, "token after the upgrade", s.token(), token)
		s.stillCounting("after the upgrade", ws, pid, n)
	})

	register("G10.17.3", func(e *Env) {
		s := newServerInstall(e)
		s.release("v0.0.1-test")
		s.mustInstall("v0.0.1-test")
		ws := s.counter()
		pid, n := s.pidCount(ws)
		uninstall := filepath.Join(s.bin, "cairn-uninstall.sh")

		if out, err := exec.CommandContext(e.Ctx, uninstall).CombinedOutput(); err != nil {
			e.T.Fatalf("uninstall: %v\n%s", err, out)
		}
		Equal(e, "service after uninstall", s.systemctl("is-active"), "inactive")
		for _, b := range []string{"cairn", "cairnd", "cairn-init"} {
			if _, err := os.Stat(filepath.Join(s.bin, b)); err == nil {
				e.T.Fatalf("%s left after uninstall", b)
			}
		}
		if _, err := os.Stat(filepath.Join(s.data, "state.db")); err != nil {
			e.T.Fatalf("data gone after a plain uninstall: %v", err)
		}

		s.mustInstall("v0.0.1-test")
		s.stillCounting("after uninstall and reinstall", ws, pid, n)

		if out, err := exec.CommandContext(e.Ctx, uninstall, "--purge").CombinedOutput(); err != nil {
			e.T.Fatalf("uninstall --purge: %v\n%s", err, out)
		}
		for _, p := range []string{s.data, s.etc, s.gvisor, uninstall, filepath.Join(s.unitDir, s.service+".service")} {
			if _, err := os.Stat(p); err == nil {
				e.T.Fatalf("%s left after --purge", p)
			}
		}
		mounts, err := os.ReadFile("/proc/mounts")
		e.Must(err)
		if strings.Contains(string(mounts), s.data) {
			e.T.Fatalf("mounts under %s left after --purge", s.data)
		}
	})

	register("G10.17.5", func(e *Env) {
		s := newServerInstall(e)
		// gVisor was on this host before Cairn (installed by hand, or for
		// something else): it stays when Cairn is purged
		e.Must(os.Remove(filepath.Join(s.gvisor, ".installed-by-cairn")))
		s.release("v0.0.1-test")
		s.mustInstall("v0.0.1-test")
		release := runscRelease(e)
		uninstall := filepath.Join(s.bin, "cairn-uninstall.sh")
		if out, err := exec.CommandContext(e.Ctx, uninstall, "--purge").CombinedOutput(); err != nil {
			e.T.Fatalf("uninstall --purge: %v\n%s", err, out)
		}
		for _, p := range []string{filepath.Join(s.gvisor, release, "runsc"), filepath.Join(s.bin, "runsc")} {
			if _, err := os.Stat(p); err != nil {
				e.T.Fatalf("%s removed by --purge, though Cairn did not install it: %v", p, err)
			}
		}
		for _, p := range []string{s.data, s.etc, filepath.Join(s.bin, "cairnd")} {
			if _, err := os.Stat(p); err == nil {
				e.T.Fatalf("%s left after --purge", p)
			}
		}
	})

	register("G10.17.4", func(e *Env) {
		s := newServerInstall(e)
		s.release("v0.0.1-test")
		out, err := s.install("v0.0.1-test", "--dry-run")
		if err != nil {
			e.T.Fatalf("dry run: %v\n%s", err, out)
		}
		if !strings.Contains(out, "would") {
			e.T.Fatalf("the dry run did not say what it would do:\n%s", out)
		}
		for _, p := range []string{s.bin, s.etc, s.data, s.config, filepath.Join(s.unitDir, s.service+".service")} {
			if _, err := os.Stat(p); err == nil {
				e.T.Fatalf("the dry run made %s", p)
			}
		}
		Equal(e, "service after a dry run", s.systemctl("is-active"), "inactive")
	})
}
