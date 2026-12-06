// cairnd is the Cairn engine: it runs workspaces and serves the REST API.
//
//	cairnd --data /var/lib/cairn                     # gVisor runtime (Linux)
//	cairnd --data ./data --runtime host              # development only: no isolation
package main

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"flag"
	"fmt"
	"io"
	"log/slog"
	"net"
	"net/http"
	"os"
	"os/exec"
	"os/signal"
	"path/filepath"
	"strings"
	"syscall"
	"time"

	"github.com/AQLD/cairn/internal/api"
	"github.com/AQLD/cairn/internal/creds"
	"github.com/AQLD/cairn/internal/engine"
	"github.com/AQLD/cairn/internal/objstore"
	"github.com/AQLD/cairn/internal/runtime"
	"github.com/AQLD/cairn/internal/secrets"
)

func main() {
	if err := run(); err != nil {
		fmt.Fprintln(os.Stderr, "cairnd:", err)
		os.Exit(1)
	}
}

func run() error {
	listen := flag.String("listen", "127.0.0.1:7420", "address for the REST API")
	data := flag.String("data", "/var/lib/cairn", "data folder: state, workspaces and saves")
	rt := flag.String("runtime", "runsc", "workspace runtime: runsc (gVisor) or host (development only, no isolation)")
	runscPath := flag.String("runsc", "runsc", "path to the runsc binary")
	initPath := flag.String("init", "", "path to cairn-init, process 1 of every runsc workspace (default: next to cairnd, then PATH)")
	token := flag.String("token", os.Getenv("CAIRN_TOKEN"), "API token required on every request (env CAIRN_TOKEN)")
	tlsCert := flag.String("tls-cert", os.Getenv("CAIRN_TLS_CERT"), "serve the API over HTTPS with this certificate (PEM, chain included; reloaded when it changes; env CAIRN_TLS_CERT)")
	secretsKey := flag.String("secrets-key", os.Getenv("CAIRN_SECRETS_KEY_FILE"), "file holding the 32-byte key that seals secrets (openssl rand -hex 32); keep it outside --data; without it secrets are refused (env CAIRN_SECRETS_KEY_FILE)")
	tlsKey := flag.String("tls-key", os.Getenv("CAIRN_TLS_KEY"), "private key for --tls-cert (PEM; env CAIRN_TLS_KEY)")
	policyFile := flag.String("policy-file", os.Getenv("CAIRN_POLICY_FILE"), "the policy document (JSON) this engine enforces: what each key's and user's workspaces may be given; read at start and whenever it changes, and the API then cannot apply one (the Helm chart mounts it from its ConfigMap; elsewhere use cairn apply; env CAIRN_POLICY_FILE)")
	previewURL := flag.String("preview-url", os.Getenv("CAIRN_PREVIEW_URL"), "where preview links point: http(s)://*.DOMAIN[:PORT], a wildcard DNS name (and certificate) reaching this engine, * standing for each preview (default http://*.localhost on the API's port, which works on this machine only; env CAIRN_PREVIEW_URL)")
	retention := flag.Duration("retention", engine.DefaultRetention, "how long deleted saves can be undeleted before they are purged")
	credTTL := flag.Duration("credentials-ttl", 30*time.Second, "how long a user's credential fetched from its backend is reused; a rotation applies within this")
	credentialsDir := flag.String("credentials-dir", "", "a folder of users' credentials as files, for file:// references (default "+defaultCredentialsDir+" if it exists); anything that keeps secrets as files works: Vault Agent, secrets-store CSI drivers, systemd credentials")
	auditLog := flag.String("audit-log", os.Getenv("CAIRN_AUDIT_LOG"), `also write every recorded action, one JSON line each, to this file (appended; rotate with copytruncate) or to "syslog", for a SIEM (env CAIRN_AUDIT_LOG)`)
	keepSaves := flag.Int("keep-saves", engine.DefaultKeepSaves, "pruning keeps each workspace's newest N saves (0: no count limit)")
	keepSavesFor := flag.Duration("keep-saves-for", engine.DefaultKeepSavesFor, "pruning keeps saves younger than this (0: no age limit); with both 0, nothing is pruned")
	scrubEvery := flag.Duration("scrub-interval", 6*time.Hour, "how often to re-verify every save's checksums (0 disables)")
	defaultTemplate := flag.String("default-template", "", "template for workspaces created without one")
	idlePause := flag.Duration("idle-pause", 0, "pause workspaces unused this long: full save, memory freed, woken on next use (0 disables; needs runsc)")
	pauseOnShutdown := flag.Bool("pause-on-shutdown", true, "pause every running workspace on SIGTERM so its processes survive a restart or a moved pod (needs runsc)")
	shutdownTimeout := flag.Duration("shutdown-timeout", 2*time.Minute, "how long shutdown may take (pausing workspaces included)")
	diskMB := flag.Int64("disk-mb", engine.DefaultDiskMB, "disk size of workspaces created without one, in MB (images are sparse: they use host space only for what is stored)")
	maxCommands := flag.Int("max-commands", engine.DefaultMaxCommands, "commands one workspace may run at once; more are refused with too_many_requests")
	maxOps := flag.Int("max-operations", engine.DefaultMaxOps(), "heavy operations (create, save, resume, copy, template import) run at once; more wait their turn")
	saveStore := flag.String("save-store", "", "keep a copy of every save in S3-compatible object storage: s3://bucket/prefix?endpoint=https://host&region=r (credentials from AWS_ACCESS_KEY_ID, AWS_SECRET_ACCESS_KEY)")
	restoreState := flag.Bool("restore-state", false, "rebuild a lost or damaged state database from its last backup and the data folder, then run as usual")
	backupEvery := flag.Duration("state-backup-interval", time.Hour, "how often to back up the state database (state.db.backup; 0 disables)")
	sharedTemplates := flag.Bool("shared-templates", true, "workspaces share one read-only copy of their template and store only their changes, where the host allows it (Linux, root, overlayfs that renames folders and reports a failed write to fsync; checked at start, else each workspace gets its own copy); false: always their own copy")
	leaseTTL := flag.Duration("lease-ttl", engine.DefaultLeaseTTL, "with --save-store: how long this server's claim on a workspace lasts without renewal; another server adopts the workspace only after it runs out (servers' clocks must agree well within it)")
	runQuota := flag.Duration("run-quota", 0, "run-time quota of workspaces created without one: at it they pause, work saved, until it is raised (0: none)")
	warm := flag.Int("warm", 0, "keep N workspaces of the default template created and started ahead of demand, so creates return at once (0: off)")
	diskReserveMB := flag.Int64("disk-reserve-mb", engine.DefaultDiskReserve>>20, "below this much free space on the data volume, workspace filesystems are frozen until there is room: programs' writes wait, API writes are refused (insufficient_storage), nothing is lost; 0 turns this off (a full volume can then lose writes a program was told were saved)")
	diskImages := flag.Bool("disk-images", true, "enforce workspace disk sizes with an ext4 image per workspace (needs root, mkfs.ext4 and loop devices)")
	var imports templateImports
	flag.Var(&imports, "import-template", "NAME=ROOTFS.tar to import at startup if missing or changed (repeatable)")
	var pulls templateImports
	flag.Var(&pulls, "pull-template", "NAME=IMAGE to pull from a registry in the background if the engine has no template NAME yet (repeatable; later starts never touch the network)")
	flag.Parse()

	log := slog.New(slog.NewJSONHandler(os.Stderr, nil))

	var r runtime.Runtime
	switch *rt {
	case "runsc":
		ip, err := findInit(*initPath)
		if err != nil {
			return err
		}
		rs := runtime.NewRunsc(*runscPath, filepath.Join(*data, "runsc"), ip)
		rs.Log = log
		r = rs
	case "host":
		log.Warn("using the host runtime: commands run directly on this machine with NO isolation; development only")
		r = runtime.NewHost()
	default:
		return fmt.Errorf("unknown runtime %q (want runsc or host)", *rt)
	}

	host, _, err := net.SplitHostPort(*listen)
	if err != nil {
		return fmt.Errorf("--listen: %w", err)
	}
	if ip := net.ParseIP(host); (ip == nil || !ip.IsLoopback()) && host != "localhost" && *token == "" {
		return errors.New("refusing to listen beyond localhost without --token: the API runs commands")
	}

	if *leaseTTL < 3*time.Second {
		// renewed every third of it: shorter would spend the bucket's requests on renewals
		return errors.New("--lease-ttl must be at least 3s")
	}

	var certs *certFiles
	if (*tlsCert == "") != (*tlsKey == "") {
		return errors.New("--tls-cert and --tls-key go together")
	}
	if *tlsCert != "" {
		if certs, err = newCertFiles(*tlsCert, *tlsKey); err != nil {
			return err
		}
	}

	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()

	var objects objstore.Store
	if *saveStore != "" {
		if objects, err = objstore.Open(*saveStore); err != nil {
			return err
		}
	}
	var sealKey []byte
	if *secretsKey != "" {
		if sealKey, err = secrets.LoadKey(*secretsKey); err != nil {
			return fmt.Errorf("--secrets-key: %w", err)
		}
		if abs, _ := filepath.Abs(*secretsKey); strings.HasPrefix(abs+"/", mustAbs(*data)+"/") {
			return errors.New("--secrets-key must be outside --data: saves and backups of the data folder would carry it")
		}
	}
	stream, closeStream, err := openAuditLog(*auditLog)
	if err != nil {
		return err
	}
	defer closeStream()
	// users' credentials: Cairn keeps references; each backend the engine can
	// reach adds a scheme
	credSources := creds.NewSources(*credTTL)
	var backends []string
	if k8s, err := creds.InCluster(); err == nil {
		credSources.Add("k8s", k8s) // the chart grants the service account read on one namespace
		backends = append(backends, "k8s")
	}
	credDir := *credentialsDir
	if credDir == "" {
		if fi, err := os.Stat(defaultCredentialsDir); err == nil && fi.IsDir() {
			credDir = defaultCredentialsDir
		}
	}
	if credDir != "" {
		credSources.Add("file", &creds.Files{Dir: credDir})
		backends = append(backends, "file ("+credDir+")")
	}
	if v, err := creds.VaultFromEnv(); err != nil {
		return err
	} else if v != nil {
		credSources.Add("vault", v)
		backends = append(backends, "vault ("+v.Addr+")")
	}
	if a := creds.AWSSecretsFromEnv(); a != nil {
		credSources.Add("aws-sm", a)
		backends = append(backends, "aws-sm")
	}
	if len(backends) == 0 {
		credSources = nil
	} else {
		log.Info("users' credentials", "backends", strings.Join(backends, ", "))
	}
	eng, err := engine.Open(ctx, engine.Config{Credentials: credSources, AuditStream: stream, SecretsKey: sealKey, DataDir: *data, Runtime: r, Logger: log, Retention: *retention, KeepSaves: offIfZero(*keepSaves), KeepSavesFor: time.Duration(offIfZero(int(*keepSavesFor))), DefaultTemplate: *defaultTemplate, DiskMB: *diskMB, NoDiskImages: !*diskImages, DiskReserve: reserveBytes(*diskReserveMB), Warm: warmPool(*warm), SharedTemplates: *sharedTemplates, MaxCommands: *maxCommands, MaxOps: *maxOps, RestoreState: *restoreState, Objects: objects, DefaultRunQuota: *runQuota, LeaseTTL: *leaseTTL, PolicyFile: *policyFile})
	if err != nil {
		return err
	}
	defer eng.Close()

	for _, imp := range imports {
		if err := importTemplate(ctx, eng, imp.name, imp.path); err != nil {
			return fmt.Errorf("--import-template %s: %w", imp.name, err)
		}
		log.Info("template ready", "template", imp.name)
	}

	// Back up the state database now and regularly, so a damaged one can be
	// rebuilt (--restore-state) with little to reconcile.
	if *backupEvery > 0 {
		if err := eng.BackupState(ctx); err != nil {
			log.Error("state backup failed", "err", err)
		}
		go func() {
			t := time.NewTicker(*backupEvery)
			defer t.Stop()
			for {
				select {
				case <-ctx.Done():
					return
				case <-t.C:
					if err := eng.BackupState(ctx); err != nil {
						log.Error("state backup failed", "err", err)
					}
				}
			}
		}()
	}

	// Re-verify saves in the background, so damage is found before a restore needs them.
	if *scrubEvery > 0 {
		go func() {
			t := time.NewTicker(*scrubEvery)
			defer t.Stop()
			for {
				select {
				case <-ctx.Done():
					return
				case <-t.C:
					checked, bad, err := eng.Scrub(ctx)
					if err != nil {
						log.Error("scrub failed", "err", err)
					} else {
						log.Info("scrub done", "checked", checked, "not_ready", bad)
					}
				}
			}
		}()
	}

	// Prune old saves by policy, then purge deleted saves whose retention
	// window has ended (also done at startup).
	go func() {
		t := time.NewTicker(time.Hour)
		defer t.Stop()
		for {
			select {
			case <-ctx.Done():
				return
			case <-t.C:
				if _, err := eng.Prune(ctx); err != nil {
					log.Error("pruning saves failed", "err", err)
				}
				if _, err := eng.PurgeExpired(ctx); err != nil {
					log.Error("purge failed", "err", err)
				}
				// object storage last, and bounded: a slow bucket never holds
				// up the rest
				gcCtx, cancel := context.WithTimeout(ctx, 2*time.Minute)
				if _, err := eng.CollectRemoteBases(gcCtx); err != nil {
					log.Error("removing unused bases from object storage failed", "err", err)
				}
				cancel()
			}
		}
	}()

	// Pause workspaces nobody is using, freeing their memory.
	if *idlePause > 0 {
		go func() {
			t := time.NewTicker(min(*idlePause/4, time.Minute))
			defer t.Stop()
			for {
				select {
				case <-ctx.Done():
					return
				case <-t.C:
					if n, err := eng.PauseIdle(ctx, *idlePause); err != nil {
						log.Error("pausing idle workspaces failed", "err", err)
					} else if n > 0 {
						log.Info("paused idle workspaces", "count", n)
					}
				}
			}
		}()
	}

	handler := api.New(eng, log, *token)
	if err := handler.SetPreviewURL(*previewURL); err != nil {
		return err
	}
	srv := &http.Server{
		Addr:              *listen,
		Handler:           handler,
		ReadHeaderTimeout: 10 * time.Second,
		// close idle keep-alive connections; no read or write timeout: uploads
		// and streamed command output legitimately take long
		IdleTimeout: 2 * time.Minute,
	}
	srv.RegisterOnShutdown(handler.StopStreams) // followed activity logs end with the server
	errc := make(chan error, 1)
	scheme := "http"
	if certs != nil {
		srv.TLSConfig, scheme = certs.config(), "https"
		go func() { errc <- srv.ListenAndServeTLS("", "") }()
	} else {
		go func() { errc <- srv.ListenAndServe() }()
	}
	// pulled after the API is up: a first pull can take a while, and clients
	// (cairn up) watch for the template to appear
	for _, p := range pulls {
		go pullTemplate(ctx, eng, log, p.name, p.path)
	}
	log.Info("cairnd listening", "addr", *listen, "scheme", scheme, "runtime", r.Name(), "data", *data)

	select {
	case err := <-errc:
		return err
	case <-ctx.Done():
	}
	// Stop taking requests and, at the same time, pause the workspaces (which
	// ends running commands, so their requests finish too).
	log.Info("shutting down")
	shutdown, cancel := context.WithTimeout(context.Background(), *shutdownTimeout)
	defer cancel()
	srvDone := make(chan error, 1)
	go func() { srvDone <- srv.Shutdown(shutdown) }()
	if *pauseOnShutdown {
		start := time.Now()
		paused, failed := eng.PauseAll(shutdown)
		log.Info("paused workspaces for shutdown", "paused", paused, "failed", failed, "took", time.Since(start).Round(time.Millisecond))
	}
	return <-srvDone
}

type templateImport struct{ name, path string }

// templateImports collects repeated --import-template NAME=PATH flags.
type templateImports []templateImport

func (t *templateImports) String() string { return fmt.Sprint(*t) }

func (t *templateImports) Set(v string) error {
	name, path, ok := strings.Cut(v, "=")
	if !ok || name == "" || path == "" {
		return errors.New("want NAME=VALUE")
	}
	*t = append(*t, templateImport{name, path})
	return nil
}

// importTemplate imports a rootfs tar unless the engine already has a template
// with that name and the same content, so restarts are cheap.
func importTemplate(ctx context.Context, eng *engine.Engine, name, path string) error {
	f, err := os.Open(path)
	if err != nil {
		return err
	}
	defer f.Close()
	h := sha256.New()
	if _, err := io.Copy(h, f); err != nil {
		return err
	}
	if t, err := eng.GetTemplate(ctx, name); err == nil && t.SHA256 == hex.EncodeToString(h.Sum(nil)) {
		return nil
	}
	if _, err := f.Seek(0, io.SeekStart); err != nil {
		return err
	}
	_, err = eng.ImportTemplate(ctx, name, f)
	return err
}

// pullTemplate pulls image as template name unless the engine already has a
// template by that name. A failure (offline laptop, registry down) is logged,
// not fatal: the engine still serves every other template.
func pullTemplate(ctx context.Context, eng *engine.Engine, log *slog.Logger, name, image string) {
	if _, err := eng.GetTemplate(ctx, name); err == nil {
		return
	}
	log.Info("pulling template", "template", name, "image", image)
	start := time.Now()
	if _, err := eng.PullTemplate(ctx, name, engine.PullTemplate{Image: image}); err != nil {
		log.Error("template pull failed", "template", name, "image", image, "err", err)
		return
	}
	log.Info("template ready", "template", name, "image", image, "took_ms", time.Since(start).Milliseconds())
}

// findInit locates cairn-init: the flag, then next to this binary, then PATH.
func findInit(flagValue string) (string, error) {
	if flagValue != "" {
		return flagValue, nil
	}
	if self, err := os.Executable(); err == nil {
		p := filepath.Join(filepath.Dir(self), "cairn-init")
		if _, err := os.Stat(p); err == nil {
			return p, nil
		}
	}
	if p, err := exec.LookPath("cairn-init"); err == nil {
		return p, nil
	}
	return "", errors.New("cairn-init not found: install it next to cairnd or pass --init (build it with `go build ./cmd/cairn-init`)")
}

// offIfZero maps a flag's 0 ("no limit") to the engine's "off" (negative):
// the engine reads 0 as "use the default".
func offIfZero(v int) int {
	if v == 0 {
		return -1
	}
	return v
}

// warmPool is the engine's warm pool for --warm: the default template's, or none.
func warmPool(n int) map[string]int {
	if n <= 0 {
		return nil
	}
	return map[string]int{"": n}
}

// reserveBytes maps --disk-reserve-mb to the engine's DiskReserve (0: off).
func reserveBytes(mb int64) int64 {
	if mb <= 0 {
		return -1
	}
	return mb << 20
}

func mustAbs(p string) string {
	abs, err := filepath.Abs(p)
	if err != nil {
		return p
	}
	return abs
}

// defaultCredentialsDir holds users' credentials as files on a server
// install (install.sh --server keeps its settings in /etc/cairn).
const defaultCredentialsDir = "/etc/cairn/credentials"
