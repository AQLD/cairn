<p align="center">
  <picture>
    <source media="(prefers-color-scheme: dark)" srcset=".github/assets/cairn-logo-dark.svg">
    <img src=".github/assets/cairn-logo-light.svg" alt="Cairn" width="96">
  </picture>
</p>

<h1 align="center">Cairn</h1>

<p align="center">
  Every AI agent gets its own computer that never forgets.
</p>

<p align="center">
  <a href="LICENSE">Apache-2.0</a> · <a href="https://aqld.com">aqld.com</a>
</p>

---

**Run AI agents on your own servers. Nothing leaves your network.**

Cairn is an open-source engine that gives every agent, for example each of your employees' agents, a private Linux computer inside your own infrastructure. It reaches only the hosts and internal MCP tools you allow, acts with its employee's own credentials without ever holding them, and leaves a record of everything it did. The agent can save its computer at any moment, resume it days later on another server, or copy it to try several ideas at once.

> **Status: early development.** [The latest release](https://github.com/AQLD/cairn/releases/latest) installs on your Kubernetes cluster with one Helm command ([quickstart below](#five-minute-quickstart-on-kubernetes)), on a Linux server (`install.sh --server`) or on your laptop. Workspaces move between servers through object storage; a scheduler that spreads them over servers by itself is on the [roadmap](ROADMAP.md). Expect breaking changes before 1.0. Workspaces run on gVisor: see [docs/compatibility.md](docs/compatibility.md) for the known differences from a regular Linux machine. What is proven, scenario by scenario, is in [docs/test-plan.md](docs/test-plan.md).

## Five-minute quickstart on Kubernetes

The platform team decides what employees' agents may reach, in one file kept in git. An agent can ask for less than that file allows, never more.

Needs a cluster where you can run a privileged pod (gVisor comes inside the engine image; nodes need nothing installed), `kubectl`, `helm`, and the `cairn` CLI (`curl -fsSL https://raw.githubusercontent.com/AQLD/cairn/main/install.sh | sh`).

**As the platform team:**

```sh
# 1. the policy: what each employee's agent may reach (keep it in git, review changes like code)
cat > agents.yaml <<'POLICY'
version: 1
default:                                   # everyone without an entry of their own
  hosts: [pypi.org, files.pythonhosted.org]
  limits: {cpus: 2, memory_mb: 4096, run_hours: 8}
users:
  alice@corp.example:                      # alice's agent may also reach GitHub, with her own token
    hosts: [pypi.org, files.pythonhosted.org, api.github.com]
    credentials: [GITHUB_TOKEN]
    limits: {cpus: 2, memory_mb: 4096, run_hours: 8}
POLICY

# 2. install with the policy: the chart makes an API token and a ConfigMap the engine enforces
helm install cairn deploy/helm/cairn -n cairn --create-namespace --set-file policy=agents.yaml --wait   # from a checkout
#   or, from a release: helm install cairn oci://ghcr.io/aqld/charts/cairn --version <X.Y.Z> -n cairn --create-namespace --set-file policy=agents.yaml --wait
kubectl -n cairn port-forward svc/cairn 7420:7420 &
export CAIRN_ENDPOINT=http://127.0.0.1:7420
export CAIRN_TOKEN=$(kubectl -n cairn get secret cairn-token -o jsonpath='{.data.token}' | base64 -d)
cairn policy                                         # what is in force, and who applied it

# 3. alice's agent gets its own key: it sees only its own workspaces, and acts as alice
cairn key create alice --scope write --own --user alice@corp.example   # prints alice's token once

# 4. alice's GitHub token stays in a Kubernetes Secret; Cairn records only where it is
kubectl -n cairn create secret generic alice-github --from-literal=token=<alice's GitHub token>
cairn credential set GITHUB_TOKEN --user alice@corp.example --ref k8s://cairn/alice-github/token --host api.github.com
```

**As alice's agent**, with only its own key:

```sh
export CAIRN_TOKEN=<alice's Cairn token>
ws=$(cairn create --allow pypi.org --allow files.pythonhosted.org --allow api.github.com --secret GITHUB_TOKEN)
cairn exec $ws -- pip install requests              # works
cairn exec $ws -- python3 -c "import urllib.request as u; u.urlopen('https://example.com', timeout=5)"   # refused: not on its list
cairn exec $ws -- sh -c 'echo $GITHUB_TOKEN'        # a placeholder; requests to api.github.com carry alice's token
cairn create --network                               # forbidden: the policy allows no open network
cairn create --cpus 8 --docker                       # forbidden: past the policy's limits, and no Docker
```

**Changing what agents may do** is a change to `agents.yaml`, reviewed in git, then `helm upgrade cairn … --set-file policy=agents.yaml`: the engine applies it within about a minute, without a restart, and records the apply in the audit. While the chart sets the policy, no API call or key can grant anything else. Without Kubernetes, `cairn apply -f agents.yaml` shows the diff and applies it ([docs/design/policy.md](docs/design/policy.md)).

```sh
# as the platform team: who did what, and what was refused
export CAIRN_TOKEN=$(kubectl -n cairn get secret cairn-token -o jsonpath='{.data.token}' | base64 -d)
cairn audit --since 1h                               # or open http://127.0.0.1:7420/audit
```

## A company trial

The quickstart above, end to end with five employees, on a small k3s cluster of two mini PCs (Celeron J4125, 8 GB), engine built from main ([details](docs/benchmarks.md#a-company-on-a-kubernetes-cluster-policy-file-included); a rerun on cloud VMs is coming):

| Step | Result |
| --- | --- |
| `helm install` with the policy file | engine ready in 22 s |
| A computer for each employee's agent | 0.3 s each, with the policy's limits when it asks for none |
| Agent installs a package from an allowed site; a site off the list | 7 s; refused |
| `--network`, a host, more CPUs or memory, or `--docker` past the policy | `forbidden`, naming the rule; on record |
| An employee's key, or the admin through the API, applies a policy | refused: the chart's file is the only way |
| One employee lists or runs a command in another's computer | sees only their own; refused |
| Idle computers paused; the employee's next command | process still running where it was |
| Engine pod restarted (upgrade, node drain) | back in 18.5 s; files, running processes and the policy kept |
| The file changed in git, `helm upgrade` | the new grant in force in about a minute, no restart |
| Security team reads the audit | every action with the employee's key, every refusal, every policy apply with its diff; also at `/audit` |

Each employee's own credentials and internal MCP tools, on the same kind of cluster (GitHub and the internal MCP servers stood in for by test servers):

| Step | Result |
| --- | --- |
| Alice's and Bob's GitHub tokens in Kubernetes Secrets; each one's agent calls GitHub | each sends only their own token; the workspaces hold placeholders |
| Bob's key asks for a workspace as Alice | refused |
| Any token in Cairn's database, saves or logs | none: Cairn stores where it is, never what it is |
| Alice's agent calls an allowed tool on the internal tickets MCP server | answered, with her own token |
| It calls `delete_project`, not on its list; it asks the hr MCP server, not given to it | refused, never reaches tickets; hr unreachable |
| Security team reads the audit | every credential use and tool call, with whose and which tool, never argument values |

## What works today

Each line is proven by the scenarios named, run on gVisor on every change.

- **Walled off.** Every workspace is a gVisor sandbox with its own kernel, CPU, memory and disk limits; one cannot see or reach another (G3, G8).
- **The platform team grants access, in a file.** One policy file kept in git says what each key's and employee's agents may be given: hosts, MCP servers and tools, credentials, Docker, limits. It is applied with `helm --set-file policy=` or `cairn apply` (diff first, recorded in the audit); requests and CLI flags can only ask for less, and every refusal is on record (G5.14, [docs/design/policy.md](docs/design/policy.md)).
- **Reaches only what you allow.** Network is off by default; switched on, a workspace reaches only an allow-list of names and address ranges, never cloud metadata, and what it tried to reach and was refused is in the audit (G5.4, G15.2).
- **Uses credentials it never holds.** Secrets are added to outgoing HTTPS requests by the engine; they never land in the workspace, its memory or its saves, and work only for the hosts they are bound to (G5.9, G15.1, [docs/design/secrets.md](docs/design/secrets.md)).
- **Acts as its employee.** Each workspace belongs to one of your users; their own credentials stay where you keep secrets (Kubernetes Secrets, HashiCorp Vault, AWS Secrets Manager, or files that Vault Agent or a CSI driver writes), Cairn keeps only a reference, and a workspace uses its own user's credentials, never anyone else's (G5.12, G5.13).
- **Calls only the MCP tools you allow.** A workspace reaches only the internal MCP servers declared for it, and on each only the tools on its list; other tools are refused and hidden, every call is recorded, and the list can change without a restart (G5.11, [docs/design/mcp-gateway.md](docs/design/mcp-gateway.md)).
- **Every action on record.** Each caller has its own scoped, revocable API key; every action is recorded with the key that made it, `cairn audit` and a read-only page at `/audit` show it by time, workspace and key, and `cairnd --audit-log` copies it to a file or syslog for your SIEM (G5.7, G5.8).
- **Shows people what the agent built.** `cairn preview WORKSPACE 3000` gives a link that opens the app or dev server inside the workspace in a browser, with no API key, even with the workspace's network off and the app listening only on localhost; each link opens one port of one workspace until it expires (G19.4, [docs/previews.md](docs/previews.md)).
- **Never loses work.** Save files, memory and running programs; resume, rewind or copy, on the same server or another after the first is lost (G1, G2, G7.17, G18). Hitting a quota or running out of memory costs processes, not the workspace (G3.2, G3.3).

Not yet: database credentials the agent never holds (today only HTTP(S)), and a scheduler spreading workspaces over many servers.

## How it works

1. **Start:** the agent gets its own private Linux computer, walled off from everything else.
2. **Save:** at any moment, everything is saved, including programs that are still running.
3. **Resume or copy:** pick up exactly where it stopped, even days later, or make copies to try several ideas at once.

See it: [move a running agent to another server](examples/move-between-servers/). A full save goes to object storage, the first server is wiped, and the second brings back the same process with its memory intact, in under 2 seconds.

How the pieces fit together, on one page: [docs/architecture.md](docs/architecture.md).

What a move, a rewind and copies cost on two small real servers, against starting over (and how to measure it on yours): [docs/benchmarks.md](docs/benchmarks.md).

## Use cases

- **Your coding agent picks up where it left off.** Files, installed tools and the running app are saved when the agent stops. Tomorrow it continues instead of starting over.
- **Try several fixes at once.** Save before a risky step, make copies, let each try a different fix, and keep the winner.
- **Every one of your users gets their own computer.** Each user's agent runs walled off from everyone else, with a usage limit you set. Hitting the limit saves the work instead of losing it.
- **Your assistant waits for your answer.** When an agent needs an approval or a password, its computer is saved and switched off until you reply.
- **Agents that stay inside your walls.** Install it on your own servers, ordinary virtual machines or your Kubernetes cluster; an agent reaches your internal APIs with credentials it never sees, and nothing leaves your network that you did not allow.

## Run it on your laptop

Needs Docker (Docker Desktop, OrbStack or colima on macOS; Docker Engine on Linux).

```sh
curl -fsSL https://raw.githubusercontent.com/AQLD/cairn/main/install.sh | sh   # or: go install github.com/AQLD/cairn/cmd/cairn@latest
cairn up                      # engine in Docker with real gVisor workspaces (under a minute the first time)
```

From a checkout of this repository, `go run ./cmd/cairn up --build` builds the engine image locally instead of pulling it.

On Linux with gVisor's `runsc` installed, `sudo cairn up` runs the engine straight on the host instead of in Docker: a background `cairnd` from next to the CLI, with its workspaces, saves, log and pid file in `/var/lib/cairn-up/cairn`. `sudo cairn down` and `sudo cairn down --purge` work the same way, and the client config goes to your own `~/.config/cairn`. `--docker` keeps the engine in Docker; an engine already running in Docker stays there.

`cairn up` writes `~/.config/cairn/config.json`, so the CLI and the Python SDK find the engine with nothing to set. Then:

```sh
ws=$(cairn create)                                   # python:3.12-slim by default
cairn exec $ws -- sh -c 'nohup python3 -m http.server 8000 >/dev/null 2>&1 &'
cairn exec $ws -- sh -c 'echo hello > note.txt'
save=$(cairn save $ws --full)                        # files, memory and the running server; it keeps running
cairn exec $ws -- sh -c 'echo broken > note.txt'
cairn resume $save                                   # rewind: note.txt says hello, the same server still runs
cairn copy $save --count 3                           # three independent copies to try three ideas
```

`cairn down` stops the engine and pauses every workspace (their processes come back on `cairn up`); `cairn down --purge` deletes everything. The engine container is privileged because gVisor builds each sandbox's namespaces and cgroups. Workspaces run on gVisor's own kernel, so agent code never reaches your machine's kernel directly; a flaw that let code escape gVisor would land in that privileged container, which is root on Docker's VM (macOS) or on the machine itself (Docker Engine on Linux).

### Connect your coding agent

```sh
cd ~/code/my-project
cairn setup --project
```

`cairn setup` finds the coding agents on your machine (Claude Code, Codex, pi and Cursor) and connects each one: it installs the Cairn skill where the agent loads [Agent Skills](https://agentskills.io) and registers `cairn mcp` where the agent speaks MCP (pi uses the skill and the CLI). With `--project` it also gives the repository its own workspace with the code pushed in, and adds a short Cairn section to `AGENTS.md` (Claude Code's `CLAUDE.md` imports it) telling the agent to run builds, tests and servers there, save before risky steps, and rewind instead of repairing by hand. Run it again any time; it only changes what is out of date.

Inside the project, `.` names its workspace and `cairn run` copies your edits in before running:

```sh
cairn run -- pytest -q                 # local edits, run in the workspace
cairn save . --full                    # what an agent does before a risky step
cairn log . -f                         # watch everything the agent runs
cairn doctor                           # what is wrong, and the command that fixes it
```

See [docs/agents.md](docs/agents.md) for each agent, the MCP tools and other MCP clients.

For working on Cairn itself there is also a `host` runtime (`make run`) that runs commands directly on your machine with **no isolation** and no full saves; use it only with code you trust.

## Run it on a Linux server

One command on a Linux server with systemd and cgroup v2 (tested on Ubuntu 24.04; x86_64 or arm64) installs gVisor, the engine as a service and the CLI, then checks it by running a command in a workspace:

```sh
curl -fsSL https://raw.githubusercontent.com/AQLD/cairn/main/install.sh | sudo sh -s -- --server
```

Every download is checked: Cairn's against the release's SHA256SUMS (and its signature, when `cosign` is installed), gVisor's against its published SHA-512. The engine listens on `127.0.0.1:7420`; its token and flags are in `/etc/cairn/cairnd.env`, its data in `/var/lib/cairn`, its log in `journalctl -u cairnd`. The user who ran `sudo` can use `cairn` straight away.

- **Upgrade:** run the same command again. Settings, the token, workspaces and their running processes are kept (the engine pauses them while it restarts).
- **Options:** `--version v0.3.1`, `--listen 0.0.0.0:7420` (then put TLS in front, or set `--tls-cert`/`--tls-key` in `cairnd.env`), `--data DIR`, `--save-store s3://…`, `--template NAME=IMAGE` or `NAME=/path/rootfs.tar` for servers without registry access, `--dry-run` to see every step first.
- **Remove:** `sudo cairn-uninstall.sh` keeps workspaces and saves for a reinstall; `--purge` deletes them too.

## What it does

- Workspaces with CPU, memory and disk limits, started from templates or registry images
- Run commands (including background servers), read and write files and folders, network on or off
- Quick save (files) and full save (memory and running processes), with saves in a local folder or S3-compatible storage; saves of templated workspaces hold only what changed
- Resume, rewind and copy from any save; list the files a step changed (`cairn diff`)
- Old saves pruned by policy (the newest 20 and anything under 7 days kept), pinned saves kept for good (`cairn pin`)
- A warm pool for instant creates (`cairnd --warm N`), and workspaces that share their template read-only where the host allows it (on by default; `cairnd --shared-templates=false` gives each its own copy)
- A volume that fills never loses a workspace's write: below a reserve, writes wait until there is room
- Outbound allow-lists per workspace (`cairn create --allow pypi.org --allow '*.github.com'`): only those names and ranges are reachable
- Secrets a workspace uses but never holds (`cairn secret set GITHUB_TOKEN --host github.com`, then `secrets` on create): it gets a placeholder, swapped for the value only on requests to the secret's hosts, so no disk, save or copy carries it
- Credentials owned by each of your users, kept in Kubernetes Secrets, Vault, AWS Secrets Manager or files, and used only by that user's workspaces (`cairn credential set GITHUB_TOKEN --user alice@corp --ref vault://secret/agents/alice#github_token --host github.com`)
- Preview links to a port inside a workspace (`cairn preview WORKSPACE PORT`), WebSockets included, for people to open what an agent built
- An MCP gateway: the internal MCP servers and tools a workspace may call, enforced by the engine and audited (`cairn create --mcp tickets=URL --mcp-tools tickets:search_tickets`), changed later without a restart (`cairn set-mcp`)
- A policy file the platform team applies (`cairn apply -f agents.yaml`, or the Helm chart's `policy`): the only way to grant hosts, MCP tools, credentials, Docker and limits
- The API over HTTPS (`cairnd --tls-cert --tls-key`, renewed certificates picked up without a restart; clients trust a private CA with `CAIRN_CA_CERT`)
- REST API, CLI, MCP server, Python SDK and JavaScript/TypeScript SDK ([sdk/typescript](sdk/typescript), no dependencies, Node 18+, Bun, Deno); `cairn setup` connects Claude Code, Codex, pi and Cursor
- Signed releases with a bill of materials ([docs/verify.md](docs/verify.md))
- Runs on a laptop with Docker (`cairn up`), on a Linux server, or on Kubernetes ([deploy/helm](deploy/helm))

Not yet: a scheduler spreading workspaces over many servers. [ROADMAP.md](ROADMAP.md) has the order.

## Security

What Cairn protects, from whom, and where it stops: [docs/threat-model.md](docs/threat-model.md). Report vulnerabilities privately: [SECURITY.md](SECURITY.md).

## How it is tested

Everything Cairn must handle is written down as a tree of end-goal scenarios in [`spec/catalog.go`](spec/catalog.go), from "a coding agent picks up where it left off" down to "a flipped byte in a save is caught". `make test` runs them; [docs/test-plan.md](docs/test-plan.md) shows which pass, and [ROADMAP.md](ROADMAP.md) ties each milestone to the scenarios that gate it.

## Contributing

Cairn is built in the open, and contributions will be welcome once the first release is out. Start with [CONTRIBUTING.md](CONTRIBUTING.md), which explains the layout, the scenario-first workflow and the rules the engine must never break. We use the [Developer Certificate of Origin](https://developercertificate.org/) instead of a contributor license agreement: sign off your commits with `git commit -s`.

## License

Cairn is licensed under the [Apache License 2.0](LICENSE).

Cairn is built by [aqld](https://aqld.com).
