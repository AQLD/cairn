# Compatibility

Cairn workspaces run on [gVisor](https://gvisor.dev), which implements the Linux system-call interface in its own kernel instead of passing calls to the host. Almost everything an agent runs works unchanged. This page lists the differences we know of, what Cairn does about each, and what your code should do.

Tested on gVisor release 20261005 (the minimum Cairn supports), systrap platform, Ubuntu 24.04 hosts.

## Known differences

### Renaming out of `/tmp` fails with `EXDEV`

`/tmp` in a workspace is its own mount: Cairn binds the workspace's own `/tmp` folder there so that its files are kept by saves (runsc would otherwise mount an empty tmpfs). Because it is a separate mount, `rename()` from `/tmp` to anywhere else fails with `EXDEV` ("Invalid cross-device link"), as it would between two disks.

Tools that write a temporary file in `/tmp` and then rename it into place elsewhere hit this. Most libraries fall back to copy-and-delete on `EXDEV` (`shutil.move`, `mv`); `os.rename` and `os.replace` in Python, and `fs.rename` in Node, do not.

**What to do:** create temporary files next to their destination (`tempfile.NamedTemporaryFile(dir=dest_dir)`), or use a move that handles `EXDEV`.

### The workspace's own hostname does not resolve

`localhost` resolves in every workspace: images exported from Docker carry no `/etc/hosts`, so Cairn writes one listing `localhost` when the workspace has none (a hosts file the workspace wrote is left alone). The workspace's own hostname (`hostname`, the workspace ID) is not listed: the file is part of the workspace's files, and a copy, which has its own hostname, must restore exactly the files of its save.

A few tools look up their own hostname at start (some Java and Hadoop setups, `hostname -f`) and fail with "Name or service not known".

**What to do:** point them at `localhost`, or add the name yourself (`echo "127.0.1.1 $(hostname)" >> /etc/hosts`); once the workspace has written the file, Cairn leaves it alone.

### Refused connections by address are not recorded

The audit records each name a workspace looked up and was refused by its allow-list, and each request its proxy turned away (`egress_refused`, with the workspace's user and owning key). A connection straight to an IP address, with no name looked up, is dropped by the firewall without a record.

### A full save resumes only on a CPU with the same features

A full save holds running processes, and a process may already be using its
CPU's instructions (AVX, AVX-512, and so on). gVisor therefore refuses to
restore a full save on a server whose CPU lacks a feature the saving CPU had
(`incompatible FeatureSet: missing features: …`): moving from a newer or
larger CPU to an older one fails, the other way round works. Quick saves hold
files only and resume anywhere.

**What to do:** give servers that move or copy workspaces between them the
same CPU model or family (one machine type in a cloud), or move with a quick
save and start the programs again.

### Connections to the outside do not survive a move

A full save keeps processes and their connections inside the workspace (loopback TCP, Unix sockets). Connections to hosts outside the workspace are not: they can fail when a full save is resumed, and always do when it resumes on another server or is copied (a copy has a new IP address, and the remote side has moved on).

A program in the middle of a download or holding a database connection sees the connection fail after resume, and has to reconnect. It does see it fail: after a resume or a wake, the engine checks each outside connection with its peer, so one the peer dropped during the pause is reset at once instead of leaving the program waiting forever on it (G1.8.3). Connections the peer still has carry on.

**What to do:** retry network operations, as you would for any flaky network. pip, for one, already does: in our tests it retried a download interrupted by a move and finished it.

### Full saves restore only with the gVisor release that made them

gVisor's checkpoint format is internal to each release, so a full save (memory and processes) made with one release does not restore with another. Quick saves (files only) are not affected.

Cairn records the release in every full save and restores with that same release. Releases are installed side by side under `/opt/gvisor/<release>/`, and `RUNSC_KEEP` in [deploy/versions.env](../deploy/versions.env) lists the older releases a host keeps. When upgrading gVisor, move the previous `RUNSC_RELEASE` into `RUNSC_KEEP`; removing a release strands the full saves made with it (and paused workspaces, which are full saves).

Releases 20260914, 20260921 and 20260928 restore checkpoints but leave sleeping processes frozen. 20261005 is the minimum.

### Copies keep their processes' random generators, not the OS's randomness

A full save holds processes' memory, and a random generator seeded inside a process (Python's `random`, NumPy, a game engine's RNG) is part of it. So the source and every copy of the save continue the same sequence. That's what an experiment needs when it replays identical branches.

The operating system's randomness (`/dev/urandom`, `getrandom`, so new keys, UUIDs and TLS) is fresh in every copy, so copies never share it.

To make copies independent, reseed after the copy: `random.seed(os.urandom(16))`. (Scenarios G2.6, G2.8, G17.4.)

### Lock-heavy multithreaded Python is slower

Programs whose threads contend on locks many thousands of times a second (CPython threads sharing the GIL are the common case) run about 4x slower than under runc, because each contended wait is a system call that gVisor handles itself. Single-threaded code, multiprocessing, I/O-bound threads and short commands are not affected; short commands start faster than in a Docker container.

**What to do:** prefer `multiprocessing` or `concurrent.futures.ProcessPoolExecutor` for CPU-bound parallel Python.

### A full host volume can go unreported to fsync on some hosts

Workspace disks are sparse images on the server's data volume. If that volume itself runs out of space, a program's `fsync` inside a workspace can return success even though its data never reached the disk, while the same write made outside gVisor fails as it should. On GitHub's x86 runners (Linux 7.0, gVisor 20261005) this happens every time, for every workspace, whether it shares its template or not; on the arm64 dev hosts (Linux 6.8) the program is told. A workspace's own disk limit is a different case: a workspace that fills its own disk gets "no space left" as usual.

**What to do:** keep the full-volume guard on (the default, `cairnd --disk-reserve-mb`). Below the reserve, workspace writes wait until there is room instead of failing, so a program's data is never lost to a full volume. Alert on free space well above the reserve.

## Docker inside a workspace

An agent can build and run Docker images in its workspace (G1.16), with two things done differently from a laptop:

1. **Create the workspace with Docker on:** `cairn create --docker` (API: `"docker": true`), from a template that has a Docker engine, for example one made from the official `docker:27-dind` image. Docker on gives the workspace every capability and the cgroup filesystems a Docker daemon needs; under gVisor they belong to the sandbox's own kernel, so neither the host nor other workspaces can be reached through them. Workspaces without it keep Docker's default capabilities. The `host` runtime refuses Docker on (`unsupported_by_runtime`): it has no sandbox to keep those powers in.
2. **Start dockerd without its bridge network:** gVisor has no nftables and no iptables `addrtype` match, which Docker's bridge network needs. Start the daemon directly (not through the image's entrypoint, which probes iptables first):

   ```sh
   cairn exec $WS -- sh -c 'nohup dockerd --iptables=false --ip6tables=false --bridge=none > /var/log/dockerd.log 2>&1 &'
   ```

   Containers and builds then use the workspace's own network: `docker run --network host …`, `docker build --network host …`. They share its ports, and the workspace's allow-list applies to them as to everything else in it. A Compose file needs `network_mode: host` on each service.

Images build and run, and a running container survives a full save and resume with the same process. Containers cannot get their own network namespace with a bridge, and published ports (`-p`) have no effect: services listen on the workspace's ports directly.

## What works

Tested under gVisor through Cairn: git, pip and venv, npm, gcc, Go, `make -j`, SQLite in WAL mode, Python multiprocessing and shared memory, Node worker threads, `/proc`, Unix sockets, HTTPS, archives, ripgrep, ssh-keygen, `fs.watch` and inotify, IPv6, large fsync-heavy writes, signals and threads. Headless Chromium, a Node dev server, a Python process with open files and a package install in progress all resume from a full save with the same processes.

Found something that behaves differently in a workspace? Open an issue with the command and what you expected.

## Object stores

Saves can live in any S3-compatible bucket (`--save-store`). Moving a
workspace between servers (`cairn resume --adopt`) also needs the store's
conditional writes (`If-None-Match: *`, `If-Match`): they are what keeps a
workspace from ever running on two servers at once.
[`devenv/s3-compat.sh`](../devenv/s3-compat.sh) tests each store with
Cairn's client (signatures, multipart uploads, listing, deletes, conditional
writes) and with the engine (G6.5.3: a save and its base uploaded, the local
copy lost, a copy restored from the bucket).

| Store (tested 2026-12-02) | Saves | Conditional writes (leases, adopt) |
| --- | --- | --- |
| SeaweedFS (`chrislusf/seaweedfs:latest`, 4.x) | yes | yes |
| RustFS (`rustfs/rustfs:latest`) | yes | yes |
| VersityGW (`versity/versitygw:latest`, posix) | yes | yes |
| Garage v1.1.0 and v2.1.0 (`dxflrs/garage`) | yes | **no**: an object is overwritten despite `If-None-Match: *` |
| MinIO | not tested: its images need a login to pull | |
| AWS S3 | not tested here | AWS documents both (`If-None-Match` and `If-Match` on PUT) since 2024 |
