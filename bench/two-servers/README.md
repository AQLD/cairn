# Two-server benchmark

Times what Cairn is for, on real machines: an agent's workspace saved mid-task
on one server and carried on by another after the first is lost, a rewind
after a destructive command, and three copies, each against the time it takes
to start over. Results and method: [docs/benchmarks.md](../../docs/benchmarks.md).

```sh
bench/two-servers/run.sh --lose-a user@server-a user@server-b [OUT]
```

It writes `OUT.log` (the session, as an agent would see it) and `OUT.json`
(timings in milliseconds). It runs from any machine with ssh access to both
servers.

## What it does

1. **Server A**: create a workspace; the agent installs pandas and flask,
   builds a CSV from 200,000 rows and starts a web app on port 8000 (the
   "setup"). Full save (files, memory, running processes); wait until the save
   is in the bucket.
2. **Server A is lost**: `lose-server.sh lose` kills its engine and sandboxes
   and moves `/var/lib/cairn` aside.
3. **Server B**, already running with the same bucket: once A's claim on the
   workspace runs out (`--lease-ttl`), `cairn resume --adopt` brings the
   workspace back under its own ID; the same app answers.
4. On B: delete everything in `/root`, then `cairn resume` the save (rewind);
   then `cairn copy --count 3`.
5. Baselines on B: the same setup in a new workspace, then three at once.

At the end every workspace the run made is deleted on both servers and A's
data folder is put back (`lose-server.sh restore`), so A is as it was.

## Prerequisites

- Two Linux servers with `cairnd` installed by `install.sh --server`, both with
  the same `--save-store` (an S3-compatible bucket both can reach). A short
  `--lease-ttl` (for example `10s`) keeps step 3's wait short; the default is
  two minutes.
- Passwordless `sudo` for the ssh user on both, and about 8 GiB free under
  `/var/lib/cairn` on each.
- Network access from the workspaces to PyPI.

Server A's engine is stopped and its workspaces are unavailable while the run
lasts (a few minutes): use servers with nothing else on Cairn.
