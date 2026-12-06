# Policies: what a key may give the workspaces it makes

Status: G5.14.1–5 built. G5.14.6 (changing a workspace's MCP servers) follows with `PUT /v1/workspaces/{id}/mcp` (G5.11.7).

## The problem

A workspace's reach is set by whoever creates it: its allow-list (`egress`, G5.4), its MCP servers and their tools (G5.11), the secrets and credentials it may use (G5.9, G5.13), and whether it may run Docker. Until now any write key could set all of them. An employee's agent holding its own key could make a workspace with `"network": true` and no allow-list (the whole internet, and every internal host the server can reach), declare any MCP server with `"tools": ["*"]`, name any secret, or ask for `--docker`. The platform team decided nothing: the agent did.

## The design

An **admin** attaches a **policy** to a key, to a company user, or to the engine as its default. A policy is an allow-list of what workspaces may be given:

```json
{
  "hosts":   ["pypi.org", "*.corp.example", "10.20.0.0/16"],
  "mcp":     [{"url": "https://tickets.corp.example/mcp", "tools": ["search_tickets", "get_ticket"]}],
  "secrets": ["GITHUB_TOKEN"],
  "docker":  false
}
```

| Field | A workspace may | `"*"` means |
| --- | --- | --- |
| `hosts` | put on its allow-list only entries these cover: the same name, a name under a `*.` wildcard, an address or range inside a range | any entry, and a network with no allow-list at all (the open network needs `"*"`) |
| `mcp` | declare a server only at a listed `url`, and only tools on that grant's list | as a url: any server; as a tool: any tool, including declaring `"tools": ["*"]` |
| `secrets` | use these secrets and credentials (an MCP server's `secret` included) | any |
| `docker` | ask for Docker inside the workspace | — |

A missing or empty list allows none of it. A workspace with network on and no allow-list, MCP servers or secrets reaches the open network, so it needs `"hosts": ["*"]`; with MCP servers and no allow-list it reaches only those servers and needs no host.

### Which policy applies

For a request made with a key:

1. the key's own policy if it has one, else the engine's default policy if one is set, else the built-in rule (below);
2. **and**, when the workspace is for a user who has a policy (`user` on the workspace, whichever key names it), that user's policy too.

Both must allow everything the workspace is given. A user's policy follows the employee: their own key, the company app making a workspace for them, and a copy of their save are all held to it.

The operator's token and admin keys are not checked: they are the ones who set policies.

### Built-in rule, and what changes for existing installs

- Keys created by this release or later, with no policy of their own and no default set: no Docker and no `"*"` tools. Everything else is as before.
- Keys that existed before the upgrade keep working exactly as before until an admin gives them (or the engine) a policy. The upgrade marks them so (state migration 15); `cairn policy ls` shows them.
- To lock an install down, set a default policy (`cairn policy set --default …`): from then on every key without its own policy is held to it, older keys included.

### What is checked

| Operation | Checked against the caller's policy |
| --- | --- |
| create | the request: allow-list, open network, MCP servers and tools, secrets, Docker |
| copy | the source workspace's settings, which every copy gets: a key cannot copy its way into a workspace it could not have made |
| resume with adopt | the adopted workspace's settings from its save |
| changing a workspace's MCP servers | the new list (G5.14.6, with G5.11.7) |
| resume (rewind) of a workspace this engine knows | not checked: it changes no setting, and declarations belong to the workspace, not its saves |

A refusal is `403 forbidden` and names what was refused and which policy refused it (`key key_…`, `user alice@corp`, `default`, `built-in`). It is recorded in the audit as `policy_refused`, with the key, the operation and what was asked; the workspace is never made.

### A key cannot widen its own policy

Policies are set only through `/v1/policies`, which needs admin, like keys, secrets and credentials. A write or read key gets `forbidden` there, for its own policy as for any other. Copy and adopt are checked so that a key cannot get, through someone else's save, settings it could not ask for.

## API and CLI

```
PUT    /v1/policies          {"for": "key:key_…" | "user:alice@corp" | "default", "policy": {…}}
GET    /v1/policies          every policy, and the keys still on the pre-upgrade rule
DELETE /v1/policies?for=…    the subject falls back to the next rule
```

```sh
cairn policy set --key key_… --host pypi.org --host '*.corp.example' \
    --mcp https://tickets.corp.example/mcp=search_tickets,get_ticket --secret GITHUB_TOKEN
cairn policy set --user alice@corp …     # follows alice whichever key acts for her
cairn policy set --default …             # every key without its own
cairn policy ls
cairn policy rm --key key_…
```

## What this does not cover

- **What a host does once reached.** A policy bounds where workspaces may connect; what an internal service lets that connection do is the service's own authorization (and the MCP gateway's tool list for MCP).
- **Limits and quotas.** CPU, memory, disk and run time stay per request and per key quota.
- **Templates.** Any template the engine has may be used; templates are added by admins only.
- **Running workspaces when a policy narrows.** A policy is checked when a workspace is given its settings. Narrowing a policy does not change workspaces already made; delete or re-create them (listing workspaces by user or key finds them).

## Scenarios (G5.14)

| ID | Proves |
| --- | --- |
| G5.14.1 | A key's workspaces get only the hosts, MCP servers, tools, secrets and Docker its policy grants; anything else is refused with `forbidden`, naming what and which policy, and is in the audit. |
| G5.14.2 | A user's policy holds for every key acting for that user, together with the key's own. |
| G5.14.3 | Copy and adopt are checked: a key cannot copy or adopt a workspace whose settings its policy does not grant. |
| G5.14.4 | New keys without a policy get no Docker and no `"*"` tools; a default policy holds every key without its own. |
| G5.14.5 | A key cannot change any policy, its own included; only admins can. |
| G5.14.6 | Changing a workspace's MCP servers is checked against the policy (with G5.11.7). |
