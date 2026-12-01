# Architecture

![Callers talk to cairnd's REST API. cairnd drives gVisor sandboxes, one per workspace, keeps its state in SQLite and its templates, workspaces and saves in a data folder, and copies every save to object storage, from which another server can resume a workspace.](architecture.svg)

**One process per server.** `cairnd` is a single static Go binary. The CLI, `cairn mcp` (for coding agents), the Python SDK and your own code all go through its REST API; nothing reaches a workspace another way.

**A workspace is a gVisor sandbox.** `cairnd` drives gVisor's `runsc` directly, not through Docker. Each sandbox has its own kernel (gVisor's), network, and CPU, memory and disk limits. Its process 1 is `cairn-init`, which starts every command, so that a checkpoint captures all of the agent's processes and a restore brings them all back. A workspace with an allow-list or secrets sends its outbound traffic through the engine's proxy, which lets through only the allowed names and swaps each secret in only on requests to that secret's hosts.

**A save is a folder.** A quick save holds the workspace's files; a full save adds its memory and processes. A workspace made from a template stores only its changes over that template, which is kept once by content (`bases/<sha256>.tar`) and shared read-only. Every save lists a SHA-256 for each of its files and is verified before anything restores from it. It is built in a temporary folder and renamed into place, and the engine records each step in SQLite before taking it, so a crash at any point leaves something it can finish or roll back.

**Saves go to object storage.** With `--save-store`, every save is also uploaded to an S3-compatible bucket: its template first (once), the manifest last, so a manifest in the bucket means a complete save. While a server runs a workspace it renews a lease on it (`workspaces/<id>/owner.json`). If the server is lost, another server, once the lease has run out, resumes the workspace from the bucket with `cairn resume --adopt`: same ID, same processes, memory intact. See it in [examples/move-between-servers](../examples/move-between-servers/).

**Resume, copy, pause.** Resume brings a workspace back to one of its saves. Copy makes new workspaces from a save, each with its own ID, hostname, IP and kernel randomness. An idle workspace can pause (a full save that frees its memory) and wakes on its next command.

The rules the engine keeps (state before action, atomic saves, no path escapes, and others) are in [CONTRIBUTING.md](../CONTRIBUTING.md#invariants); what it protects against, and where that stops, is in [threat-model.md](threat-model.md).
