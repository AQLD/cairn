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

## Reproduce

See [bench/two-servers/README.md](../bench/two-servers/README.md): two
servers with `install.sh --server` and a shared bucket, then

```sh
bench/two-servers/run.sh --lose-a user@server-a user@server-b
```
