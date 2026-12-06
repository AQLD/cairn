# Policy: the platform team grants access, in a file kept in git

Status: G5.14.1–9 built.

## The problem

A workspace's reach is set when it is made: its allow-list (`egress`, G5.4), its MCP servers and their tools (G5.11), the secrets and credentials it may use (G5.9, G5.13), whether it may run Docker, and its limits. Until now any write key could set all of them. An employee's agent holding its own key could make a workspace with `"network": true` and no allow-list (the whole internet, and every internal host the server reaches), declare any MCP server with `"tools": ["*"]`, name any credential, or ask for `--docker`. The agent decided, not the platform team.

## The design

The platform team keeps **one policy file in git** and applies it. It says, for each key and each company user, what their workspaces may be given. **The applied file is the only way to grant access.** A request, a CLI flag or an SDK call can ask for less than it allows, never more.

```yaml
# agents.yaml
version: 1

default:                       # every key with no entry of its own
  hosts: [pypi.org, files.pythonhosted.org]
  limits: {cpus: 2, memory_mb: 4096, disk_mb: 10240, run_hours: 8}

users:                         # every key acting for this user (with the key's own entry, if it has one); in place of the default
  alice@corp.example:
    hosts: [github.com, "*.githubusercontent.com"]
    mcp:
      - url: https://tickets.corp.example/mcp
        tools: [search_tickets, get_ticket]
    credentials: [GITHUB_TOKEN, TICKETS_TOKEN]
    limits: {cpus: 4, memory_mb: 8192}

keys:                          # by the key's name or ID
  ci-runner:
    hosts: ["*"]
    docker: true
```

| Field | A workspace may | `"*"` means |
| --- | --- | --- |
| `hosts` | put on its allow-list only entries these cover: the same name, a name under a `*.` wildcard, an address or range inside a range | any entry, and a network with no allow-list (the open network needs `"*"`) |
| `mcp` | declare a server only at a listed `url`, and only tools on that grant's list | as a url: any server; as a tool: any tool, including declaring `"tools": ["*"]` |
| `credentials` | use these secrets and users' credentials, by name (an MCP server's `secret` included) | any |
| `docker` | ask for Docker inside the workspace | — |
| `limits` | have at most `cpus`, `memory_mb`, `disk_mb` and `run_hours` (run-time quota); a request naming none gets these | — |

A missing or empty list allows none of it. With MCP servers and no allow-list, a workspace reaches only those servers and needs no host.

### Which entries apply

For a request made with a key, the entries that hold are:

- the key's entry (by ID, else by name), if it has one;
- the entry of the user the workspace is for, if they have one, whichever key names the user: their own key, the company app making a workspace for them, a copy of their save;
- with neither, `default`; without a default, the built-in rule (below).

Every entry that holds must allow everything the workspace is given. So a user's entry grants an employee more than the default, and a key's entry still bounds what that key may give anyone (the company app's key can give alice only what both its entry and hers allow). Limits a request leaves out are filled with the smallest the entries allow.

The operator's token and admin keys are not held to the policy: they are the ones who apply it.

### Applying

```sh
cairn apply -f agents.yaml          # shows the diff, asks, applies
cairn apply -f agents.yaml --diff   # the diff only
cairn apply -f agents.yaml --yes    # in CI, after review in git
cairn policy                        # what is in force, as YAML, and who applied it
```

- **A diff before every change**, one line per grant: `+ users[alice@corp.example].hosts: github.com`, `- keys[ci-runner].docker: true`. Without a terminal, `cairn apply` changes nothing unless given `--yes`.
- **Re-applying the same file changes nothing**: the document is compared in a canonical form (lists sorted, duplicates dropped), so the same grants in another order are the same policy. Nothing is written and nothing is recorded.
- **Every apply is in the audit** as `policy_apply`: who applied it (the key, `operator`, or `file:PATH`), from where (`api` or the file), the document's SHA-256, the previous one, and the diff.
- **No lost updates.** `cairn apply` sends the SHA-256 its diff was made against; if someone applied in between, the apply is a `conflict` and shows the new diff when run again.
- **A misspelt field is an error**, not a grant that silently does nothing (`dockr: true` is refused).
- Only admins reach `/v1/policy`. A write, read or own key gets `forbidden`, for reading as for applying.

### On Kubernetes: a ConfigMap the chart installs

```sh
helm upgrade --install cairn oci://ghcr.io/aqld/charts/cairn --set-file policy=agents.yaml
```

The chart turns the file into a ConfigMap (`<release>-cairn-policy`, as JSON), mounts it into the engine and starts it with `--policy-file`. The engine applies the file at start, and again within seconds of the mount changing (about a minute after `helm upgrade`, as the kubelet updates it), recording each apply as `file:/etc/cairn/policy/policy.json`. While it reads a file, **the API refuses to apply** (`conflict`): the file in git, through the chart, is the only way. A file that is invalid at start stops the engine (keys must not run unlimited by accident); one that becomes invalid later is logged and audited, and the policy in force stays.

`cairnd --policy-file` works the same way outside Kubernetes, with a JSON file.

### Built-in rule, and what changes for existing installs

- Keys made by this release or later, with no entry and no `default`: no Docker and no `"*"` tools; everything else as before.
- Keys that existed before the upgrade keep working exactly as before until the policy names them or sets a `default` (state migration 15 marks them; `cairn policy` lists them).
- Applying a policy with a `default` holds every key without its own entry, old ones included.

### What is checked

| Operation | Checked |
| --- | --- |
| create | the request: allow-list, open network, MCP servers and tools, credentials, Docker, limits |
| copy | the source workspace's settings, which every copy gets: no key copies its way into a workspace it could not have made |
| resume with adopt | the adopted workspace's settings from its save |
| changing a workspace's MCP servers (`PUT /v1/workspaces/{id}/mcp`) | the new list (G5.14.6) |
| resume (rewind) of a workspace this engine knows | not checked: it changes no setting |

A refusal is `403 forbidden`, naming what was refused and which entry refused it, and is in the audit as `policy_refused` with the key and the operation. Nothing is made.

## What this does not cover

- **What a host does once reached.** The policy bounds where workspaces connect; what an internal service lets that connection do is its own authorization (and the MCP gateway's tool list for MCP).
- **Workspaces made before a policy narrows.** The policy is checked when a workspace gets its settings. Narrowing it does not change workspaces already made: list them by user or key and re-create them.
- **Templates.** Any template the engine has may be used; templates are added by admins only.
- **Which people may apply.** Admin keys can. Who holds an admin key, and the review the file gets in git before CI applies it, are the company's process.

## Scenarios (G5.14)

| ID | Proves |
| --- | --- |
| G5.14.1 | A key's workspaces get only the hosts, MCP servers, tools, credentials and Docker its entry grants; anything else is `forbidden`, named, and audited. |
| G5.14.2 | A user's entry holds for every key acting for that user, and grants more than the default. |
| G5.14.3 | Copy and adopt are checked like create. |
| G5.14.4 | New keys without an entry get no Docker and no `"*"` tools; older keys are listed and unchanged until a `default` holds them. |
| G5.14.5 | No key can apply or read the policy; admin keys can, and are not held to it. |
| G5.14.6 | Changing a workspace's MCP servers is checked (with G5.11.7). |
| G5.14.7 | Limits come from the policy; `cairn create --cpus/--memory/--disk/--network` cannot go past it. |
| G5.14.8 | `cairn apply` shows the diff, records who applied what, and the same file (even reordered) changes nothing; a stale apply is a conflict. |
| G5.14.9 | With a policy file, the API cannot apply; a changed file is applied and recorded as the file's; an invalid one leaves the policy in force. |
