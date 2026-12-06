# Benchmarks

What it costs to save an agent's work and carry on, measured on real machines
against the alternative: setting the work up again from scratch. Every number
here comes from [`bench/two-servers/run.sh`](../bench/two-servers/README.md)
and can be reproduced with it; the per-operation benchmarks of the engine are
in [`bench/`](../bench/bench_test.go) (`make bench`).

## The session

An agent works in a workspace on server A: it installs pandas and flask
(about 190 MB of files), builds a CSV from 200,000 rows and starts a web app.
That is the **setup**, the work an agent would have to redo if the workspace
were gone. Then:

| Step | What happens |
| --- | --- |
| **Save** | Full save on A: files, memory and the running app. |
| **Upload** | Until the save is in the bucket (in the background; the workspace keeps running). |
| **Move** | Server A is lost (engine and sandboxes killed, data folder gone). Server B, already running with the same bucket, brings the workspace back under its own ID with `cairn resume --adopt`: the same app process answers. |
| **Rewind** | On B the agent deletes everything in `/root`; `cairn resume` puts the workspace back to the save, app running. |
| **3 copies** | `cairn copy --count 3`: three independent workspaces from the save, each with its own copy of the running app. |
| **Start over** | The baseline: a new workspace and the same setup, once (for move and rewind) and three at once (for copies). |

## Results

Two Celeron mini PCs (details below). Medians, range in brackets; two
series of runs on the same day:

| | Morning: 4 runs | Evening: 6 runs, after faster saves (#119) | Starting over |
| --- | --- | --- | --- |
| **Full save** of the running workspace | 7.2 s (6.5–7.8) | **4.0 s** (3.8–4.5) | – |
| **Move** to another server after losing the first | **8.0 s** (7.1–9.3) | 10.1 s (6.9–12.3) | 34.8 s / 34.0 s |
| **Rewind** after a destructive command | **5.7 s** (5.6–5.8) | 7.3 s (5.7–9.6) | same as above |
| **3 copies** of the running workspace | **12.2 s** (12.0–13.8) | 12.9 s (12.1–14.3) | 50.6 s / 44.2 s, three in parallel |

The save reached the bucket 5.5 s after it was taken (5.2–5.5) while the
workspace kept running; creating the workspace took 0.7 s and the agent's
setup 34–35 s.

The restore code is the same in both series (#119 changed only how saves
are written). The evening's slower moves and rewinds come from the disk: a
restore ends by flushing the workspace's new filesystem image to the SATA
SSD, and that step alone took from 0.8 s to 7.7 s per restore across the
evening's runs, while the CPU-bound steps stayed within 0.1 s of the
morning's. Restores on these servers are bound by that SSD's small-write
speed (about 60 MB/s at 4 KiB); see the caveats below.

In each case the agent gets back the exact state it left, including the web
app still running with its data in memory; starting over gets it a fresh
install and has to start the app again.

### Cairn v0.6.0 (2026-12-05)

The same two mini PCs and session, both servers upgraded to v0.6.0 with
`install.sh --server` (settings, token and bucket kept). Four runs; medians,
range in brackets:

| | v0.6.0 | Starting over |
| --- | --- | --- |
| **Full save** | 4.1 s (4.0–5.8) | – |
| **Move** to another server after losing the first | 12.4 s (8.8–32.9) | 34.3 s |
| **Rewind** after a destructive command | 7.0 s (4.7–9.6) | same |
| **3 copies** | 14.4 s (12.6–17.3) | 49.2 s, three in parallel |

The save reached the bucket 5.4 s after it was taken; creating the
workspace took 0.7 s and the setup 33.6 s. Saves and copies match v0.4.0's;
moves and rewinds spread as the caveats below describe. The 32.9 s move was
the first restore after the upgrade restarted server B: with its caches cold,
extracting the save took 14.8 s and starting the sandbox 10.8 s, against
5.4 s and 0.3 s in the next run. Without it the move's median is 12.0 s.

## A company on a Kubernetes cluster, policy file included

What a platform team does for its employees, on a small k3s cluster
(v1.34.5+k3s1) of the mini PCs described below, already running other
workloads. Cairn was installed into its own namespace with the Helm chart
from main (cab98d4) and the policy file from the
[README quickstart](../README.md#five-minute-quickstart-on-kubernetes)
(`--set-file policy=agents.yaml`); the engine ran on one node, a Celeron
J4125 with 8 GB. Five employees, each with an own key acting for them. The
script: [bench/company-trial](../bench/company-trial).

| Step | Result |
| --- | --- |
| `helm install` with the policy file, to a ready engine | 22.4 s |
| A computer for each of five employees' agents | 0.3 s each |
| A workspace asking for no limits | gets the policy's: 2 CPUs, 4096 MB, 8 h of run time |
| An agent installs a package from an allowed site; a site off the list | 7.1 s; refused |
| `cairn create --network`, `--allow api.github.com`, `--cpus 4`, `--memory 8192`, `--docker` past the policy | each `forbidden`, naming the rule that refused it |
| Alice's entry grants `api.github.com`, which the default does not | her agent gets it |
| An employee's key applies a policy; the admin applies one through the API | refused; refused (the chart's file is the only way) |
| One employee lists or runs a command in another's computer | sees only their own; refused |
| Four idle computers paused; the employee's next command | 81 MiB freed; the agent's process still counting |
| Engine pod restarted | back in 18.5 s; files, running processes and the policy kept |
| The file changed in git, `helm upgrade` | the new grant in force 70 s later (the kubelet's ConfigMap refresh), no restart |
| The audit | 74 actions by 5 keys, 21 refusals by policy, 2 policy applies with their source and diff |

Credentials were recorded as Kubernetes Secret references and workspaces
held placeholders; no request was made to a real GitHub here (the
[kind trial below](#a-company-on-one-machine-preview) covers each user's
token reaching a test service). A rerun of the trial and the two-server
benchmark on cloud VMs of one instance type is still to come.

## A company on one machine (preview)

What a platform team does for its employees, on a Kubernetes test cluster
(kind) on one desktop PC: an AMD Ryzen 5 9600X (6 cores), 32 GB, NVMe SSD,
Ubuntu 24.04, kernel 7.0. Everything from the v0.6.0 release: the CLI, the
Helm chart (`oci://ghcr.io/aqld/charts/cairn`, nothing set) and the engine
image. A rerun on cloud VMs, with their type and cost, is coming.

| Step | Result |
| --- | --- |
| `helm install` to a ready engine | 25.6 s |
| A computer for each of five employees' agents | 0.2–0.3 s each |
| An agent installs a package from an allowed site; a site off the list | 2.1 s; refused |
| One employee lists or runs a command in another's computer | sees only their own; refused |
| Four idle computers paused; the employee's next command | 107 MiB freed; the agent's process still counting |
| Engine pod restarted (upgrade, node drain) | back in 11.7 s; files and running processes kept |
| Alice's and Bob's tokens in Kubernetes Secrets; each one's agent calls a test service | each sends only their own; workspaces hold placeholders; no token in Cairn's data |
| Bob's key asks for a workspace as Alice | refused |
| An agent calls an allowed tool, a tool off its list, and an MCP server not given to it | answered with its owner's token; refused, never reaching the server; unreachable |
| The audit | 44 actions by 5 keys; every credential use and tool call with the key and user it belongs to |

## Hardware and software

- Two mini PCs, each an Intel Celeron J4125 (4 cores, 2.0 GHz, no AVX),
  8 GB of memory, a SATA SSD (about 380 MB/s sequential writes), gigabit
  Ethernet on the same local network.
- Ubuntu 24.04, kernel 6.8. Cairn installed with `install.sh --server`
  (gVisor `release-20261005.0`, shared templates on), `--lease-ttl 10s`.
- The bucket: SeaweedFS 4.56 (S3 API) running on server B.
- Template: `python:3.12-slim` (124 MB). The full save is 219 MB: 26 MB of
  memory and 191 MB of filesystem changes since the template (5,911 files).

## Method and caveats

- Runs one after another on otherwise idle servers; the table shows the
  median and the range of each series. Each run deletes every workspace it made and puts
  server A's data folder back.
- **Single runs vary a lot on this hardware.** A restore ends by writing the
  workspace's files to disk and flushing them; alone that takes about 0.75 s
  for these 191 MB, but with three restores at once (copies) the same flush
  took anywhere from 1.6 to 10 s on this SSD, whatever the filesystem
  settings. Server-class disks have not been measured yet.
- **Hashing is slow on CPUs without AVX.** Go's SHA-256 uses the CPU's SHA
  instructions only when AVX is also present, so on this Celeron every save
  is hashed at about 95 MB/s (`sha256sum`: 515 MB/s). Restores verify every
  byte of a save before it is used; Cairn overlaps that with downloading and
  extracting instead of skipping it.
- **The move includes the bucket.** Server B downloads the save (about 3.5 s
  here, the bucket being on B itself), verifies and extracts it, then restores
  the memory. A bucket elsewhere on the network adds its transfer time.
- **Start over is optimistic.** It assumes the agent knows exactly what to
  redo and that PyPI is reachable and quick (no package cache in between).
  A real agent re-deriving its steps takes longer and costs model tokens.
- The time spent waiting for server A's claim to run out (`--lease-ttl`) is not
  part of the move: it is how long the server is given to come back.
- **A full save moves only to a CPU with at least the same features.** A save
  taken on the Ryzen above did not restore on the Celerons: gVisor refused it
  (`incompatible FeatureSet: missing features: avx, avx2, fma, …`), since the
  running programs may already use those instructions. Servers that trade
  full saves need the same CPU features (docs/compatibility.md); quick saves
  (files) move anywhere.

## Reproduce

See [bench/two-servers/README.md](../bench/two-servers/README.md): two
servers with `install.sh --server` and a shared bucket, then

```sh
bench/two-servers/run.sh --lose-a user@server-a user@server-b
```
