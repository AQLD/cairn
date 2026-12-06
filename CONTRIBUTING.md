# Contributing to Cairn

Cairn is an open-source engine (Go, Apache-2.0) that gives every AI agent a private Linux workspace it can **save** (quick: files; full: memory and processes), **resume** (even days later, on another server) and **copy** (one save → many independent workspaces). Production isolation is gVisor (`runsc`), driven directly, not through Docker.

Start with [ROADMAP.md](ROADMAP.md) (milestones E0–E5 and their gates) and [docs/test-plan.md](docs/test-plan.md) (every end-goal scenario and its status).

## Layout

| Path | What |
| --- | --- |
| `spec/` | **The end-goal catalog.** Every scenario the platform must handle, as a tree (G1–G10 → children). Source of truth for tests, benchmarks, the test plan and milestone gates. |
| `acceptance/` | Implementations of catalog scenarios, run through the public client. One file per goal (`g1_agent.go`…). |
| `bench/` | Benchmarks for performance scenarios (G9). |
| `internal/engine/` | Lifecycle, files, saves, resume, copy, crash recovery. |
| `internal/save/` | On-disk save format (folder + versioned manifest + checksums), tar in/out. |
| `internal/store/` | SQLite state (workspaces, saves). |
| `internal/runtime/` | `Runtime` interface; `host` (development, NO isolation) and `runsc` (gVisor). |
| `internal/api/` | REST API (`net/http`, Go 1.22+ routing). |
| `internal/objstore/` | S3-compatible object storage client (SigV4, multipart, retries) and an in-memory S3 for tests (`s3test`). |
| `internal/failpoint/` | Named crash points for recovery tests. |
| `client/` | Public Go client. The CLI and the acceptance suite use it, so tests exercise the real API. |
| `sdk/python/` | Python client (standard library only). Its tests run against a real engine, and inside the acceptance suite as G10.10. |
| `sdk/typescript/` | JavaScript and TypeScript client (no dependencies; plain ES modules with hand-written types, Node 18+). Its tests run against a real engine, and inside the acceptance suite as G10.19. |
| `cmd/cairnd`, `cmd/cairn` | Engine daemon and CLI. The CLI talks to the engine only through the API. |
| `cmd/cairn-init` | Process 1 inside every gVisor workspace: starts commands, reaps orphans, enforces the memory limit. Installed next to `cairnd`. |
| `internal/tools/testplan` | Generates `docs/test-plan.md` from the catalog. |
| `deploy/` | Host setup and pinned versions shared by every Linux host; DigitalOcean create/destroy; container image (`deploy/docker`) and Helm chart (`deploy/helm`). |
| `examples/` | Runnable walkthroughs, each tested against real engines (e.g. `move-between-servers/`: a running agent moves to another server through object storage). |
| `devenv/` | Local Linux VMs (Lima) and the `dev.sh` entry point, including the DigitalOcean session. |
| `spike/` | E0 spike: drives `runsc` directly to save/restore real workloads. Throwaway. |

## Commands

```sh
make test        # gofmt + vet, then unit + acceptance (host runtime, -short)
make accept      # full acceptance run, verbose summary
make bench       # benchmarks
make chaos       # real kill -9 rounds against a cairnd process (ROUNDS=200 make chaos)
make plan        # regenerate docs/test-plan.md (commit the result)
make sdk-test    # Python and JavaScript SDK tests against a fresh cairnd
make run         # cairnd on ./data with the host runtime, localhost only
go run ./cmd/cairn up --build   # this checkout's engine in Docker with gVisor (macOS or Linux, no VM)
CAIRN_TEST_DOCKER_IMAGE=cairnd:local go test ./acceptance -run 'TestEndGoals/G10_/G10.11_'   # cairn up scenarios
go test ./acceptance -run 'TestEndGoals/G6' -v                 # one goal
CAIRN_CYCLES=10000 go test ./acceptance -run G6.2 -timeout 0   # E1 loop gate
```

Go ≥ 1.25 (uses `os.Root`). macOS works for everything except `runsc`, which needs Linux: use the local dev VMs (`devenv/dev.sh up`, then `dev.sh test` / `dev.sh spike`). Hosts are set up only by `deploy/host-setup.sh`; versions are pinned only in `deploy/versions.env`. Real-hardware runs on DigitalOcean go through `devenv/dev.sh do-session`; see [devenv/README.md](devenv/README.md).

## How work is done (scenario-first)

1. **Pick a scenario** from docs/test-plan.md (⏳ pending, current milestone first) or **add one** to `spec/catalog.go` as a child of the goal it serves. IDs are permanent; a child's ID extends its parent's (`G6.1` → `G6.1.6`). Never renumber.
2. **Write the scenario** in `acceptance/gN_*.go` with `register("G6.1.6", func(e *Env) {...})`, using only the public client plus `Env` helpers. Declare environment needs in the catalog (`Needs`), not with `if` checks, so unmet needs skip with a reason.
3. **Make it pass** in the engine. Prove the test is real: break the code it guards and watch it fail.
4. **`make plan`**, commit. One scenario (or one small family) per pull request.

A scenario that cannot run in the current environment must **skip with the reason**, never pass vacuously. Split a scenario into children whenever describing it needs more than one "and".

## Invariants

- **State before action.** Record a state change in the store before acting on it; every multi-step operation must be finishable or roll-back-able by `engine.recover` after a crash at any point. New crash points get a `failpoint` and a G7 scenario.
- **Saves are atomic.** Built in `saves/.tmp-*`, synced, renamed into place; recorded `pending` first, `ready` after commit. Nothing restores without `save.Verify` passing.
- **The save format is a contract.** Changing it means bumping `save.FormatVersion` and keeping a reader for every older version, with a scenario proving old saves still restore.
- **A save with a base depends on it.** Saves of templated workspaces hold a delta against the template's tar, kept by content in `bases/<sha256>.tar`. A base is never changed, is verified with the save before any restore, is uploaded before the first save that needs it, and is removed only when no template, workspace or save (deleted ones within retention included) refers to it. Which base a workspace's files came from (`rootfs.base`) is recorded only after those files are in place, with the time the base (never the delta) finished extracting. A save trusts a file without reading it only when its size, mode, owner, mtime and change time say it is untouched since then, which needs a host filesystem that moves a file's change time on every write, metadata change **and rename** (ext4, xfs, btrfs, APFS do; check before supporting another). A base's index is used only if it matches its own checksum. With shared templates switched on (`cairnd --shared-templates`) and where overlays work, a base is also extracted once into `bases/<sha256>.root/`, from its tar verified as it is read, in a temporary folder renamed into place; a root is never changed, is only ever an overlay's read-only lower layer, and goes with its base.
- **No path escapes.** Every workspace file access goes through `os.Root`; tar extraction rejects paths outside the target.
- **Capabilities are honest.** A runtime reports only what it enforces; unsupported operations return `ErrUnsupported` (`unsupported_by_runtime`), never a fake success.
- **Commands are children of the workspace's init.** gVisor restores only processes descended from the sandbox's init, so `runsc` workspaces never run commands with a bare `runsc exec`; they go through `cairn-init exec` (see `spike/experiments/exec-restore-variants.sh`). Full saves carry their own copy of `cairn-init`.
- **A full volume never loses a workspace write.** Workspace disks are sparse images that can add up to more than the volume; below `cairnd --disk-reserve-mb` free, every workspace filesystem is frozen (written out while there is room, then writes wait), new commands and writes are refused with `insufficient_storage`, and they are thawed once there is room. A disk whose freeze failed (the volume filled faster than the guard checks) is repaired on next use.
- **Running out of memory costs processes, never files.** The limit is enforced inside the sandbox (cairn-init kills the biggest process); the host limit is a backstop, and a sandbox that dies anyway is restarted from its filesystem on next use.
- **A workspace's disk is an image, renamed into place.** With a disk limit, each filesystem is `rootfs*.img` loop-mounted at `rootfs*`; it is built under its own name and committed by renaming the image file, never while mounted. A filesystem built on a base can be layered instead: an overlay mounted at `rootfs*` of the base's root and the filesystem's own layer, `rootfs*.layer` (a folder, or `rootfs*.layer.img` mounted there with a disk limit), which is what is built and renamed; the disk limit then applies to the workspace's own changes. Code that moves or deletes workspace files goes through `volume` (`internal/engine/volume.go`), never `os.Rename`/`os.RemoveAll` on a mount point.
- **In object storage, the manifest is uploaded last and deleted first.** Its presence means a save is complete; a save is downloaded into a temp folder and verified before it is renamed into place, never used straight from the store.
- **Pausing is invisible to callers.** A paused workspace (idle, or paused for an engine shutdown) wakes on the next command, write or save; reads never wake it. Waking restores memory only, so nothing may change a paused workspace's files; its pause save is removed once it is awake. New code paths that need a running sandbox call `e.wake` first.
- **The `host` runtime is not a sandbox.** Never make it the default or recommend it for untrusted code; `cairnd` refuses non-localhost without `--token`.
- **Stable error codes** (`not_found`, `invalid_argument`, `conflict`, `save_corrupt`, `insufficient_storage`, `too_many_requests`, `quota_exceeded`, `unsupported_by_runtime`, `unauthorized`, `forbidden`, `internal`). Adding one is an API change.

## Conventions

- Comments explain *why*; match the surrounding density. Errors wrap with `%w` and map to API codes in `internal/api`.
- No new dependencies without a reason in the pull request (the engine ships as one static binary; SQLite is pure Go).
- Commits: `type(scope): summary` (`feat(engine)`, `test(acceptance)`, `docs(roadmap)`), signed off under the [Developer Certificate of Origin](https://developercertificate.org/) (`git commit -s`).
