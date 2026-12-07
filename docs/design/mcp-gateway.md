# MCP gateway: the tools a workspace may call, enforced and on record

Status: G5.11.1–4 built (declarations on create, the proxy's checks, `tools/list` filtering, the owner's credentials, the audit) and G5.11.7 (declarations kept, copied and changed live). G5.11.5, G5.11.6, G5.11.8 and G5.11.9 follow.

## The problem

Agents reach a company's systems more and more through MCP servers: a ticketing server, a database server, an internal search. Today a Cairn workspace can already call a remote MCP server: put its host on the workspace's allow-list (G5.4) and bind its token as a secret (G5.9), and the agent talks to it over HTTPS without ever holding the token.

That is access to a whole server, though. An MCP server usually offers many tools (`search_tickets`, `close_ticket`, `delete_project`), and a security lead wants to say "this agent may search tickets, nothing else", and later read which tools it called, with what, and whether they succeeded. Neither the allow-list nor the secret can say that: they see hosts and headers, not tools.

## The design: the proxy reads MCP, per declared server

A workspace declares the MCP servers it may use, and for each the tools it may call. The engine's per-workspace proxy, which already terminates TLS for hosts with secrets (G5.9), reads the MCP messages to a declared server, refuses tools off the list, hides them from the agent, and records every call.

```
workspace (gVisor)                         engine (host)                                tickets.internal
  agent → POST /mcp tools/call close_ticket  →  proxy for this workspace                →  (never sent)
                                              - server "tickets" declared? URL matches?
                                              - tool "close_ticket" allowed? no
                                              ← JSON-RPC error: tool not allowed, logged
  agent → POST /mcp tools/call search        →  allowed: swap the token in, forward    →  Authorization: real token
                                              ← result passes through; call logged
```

### Declaring servers

On create, and changed later with `PUT /v1/workspaces/{id}/mcp` (`cairn set-mcp WS --mcp …`, the Go client's `SetMCP`; G5.11.7):

```json
"mcp": [
  {"name": "tickets", "url": "https://tickets.internal/mcp", "secret": "TICKETS_TOKEN",
   "tools": ["search_tickets", "get_ticket"]}
]
```

- `url` is the server's endpoint (MCP's streamable HTTP transport). Declaring any server switches the workspace's network on and limits it: to its own allow-list if it has one, otherwise to nothing, plus the declared servers, which it reaches only through the proxy (the firewall drops direct connections, G5.11.4). On a declared host, only the declared endpoint is reachable unless the allow-list names the host itself.
- `secret` names a credential (G5.13) or secret (G5.9) for that host: the agent sees a placeholder, the server receives the token, and with a credential it is the workspace owner's own.
- Which servers and tools a key may declare at all is the applied policy's call (G5.14, [policy.md](policy.md)): new keys may not declare `"*"` without an entry granting it.
- `tools` lists the tools the workspace may call. `"tools": ["*"]` allows every tool and still logs each call; an empty list allows none (the server can still be initialized and listed).
- CLI: `cairn create --user alice@corp --mcp tickets=https://tickets.internal/mcp --mcp-tools tickets:search_tickets,get_ticket --mcp-secret tickets:TICKETS_TOKEN`; the Go client's `CreateWorkspace.MCP`. The Python SDK and Cairn's own MCP `workspace_create` tool follow.

### What the proxy does with a request to a declared server

Only requests whose host and path match a declared `url` are read as MCP; everything else is handled as today.

0. **Only a POST carries a message.** GET and DELETE are forwarded without a body; any other method is refused. A key that differs only by case from one the gateway reads is refused, and the request forwarded is rewritten from what was checked.
1. **Read the request.** A POST body is JSON-RPC: one object or a batch array. A body that isn't valid JSON-RPC, or is over 4 MiB, is refused (fail closed): the gateway never forwards what it couldn't check.
2. **Check each message.**
   - `tools/call`: `params.name` must be on the server's `tools` list. If not, the proxy answers that message itself with a JSON-RPC error (`-32001`, "tool not allowed in this workspace") and does not forward it. A batch with a refused message is answered whole by the proxy and nothing in it is forwarded (the others get `-32002`, "not sent"): simpler to reason about than splitting a batch, and agents rarely batch.
   - `initialize`, `ping`, `notifications/*`, `tools/list`: forwarded.
   - `resources/*` and `prompts/*`: refused. They read data; opting in per server (`"resources": true`) is G5.11.8.
   - Anything else: refused and logged, so a new method of a later MCP version is never let through unexamined.
3. **Filter the answer.** The response to `tools/list` has the tools not on the list removed, so the agent never learns of tools it can't call. Responses can be plain JSON or a server-sent event stream (`text/event-stream`); the proxy filters each event's JSON the same way and passes everything else through. Responses to `tools/call` pass unchanged, except that a secret's value echoed back is replaced by its placeholder (as G5.9 does).
4. **Server-initiated messages.** A server may send requests over the event stream (`sampling/createMessage`, `elicitation/create`). They pass to the agent and are logged by method; the agent's answers are checked like any request.

### What is recorded

Each `tools/call` becomes an activity event, kind `mcp_call`, in the audit (`cairn audit`, `/audit`, `--audit-log`):

| Field | Value |
| --- | --- |
| summary | `tickets.search_tickets → ok in 120ms` |
| data | server, tool, argument names with their types and sizes (never values), status (`ok`, `error`, `refused`), JSON-RPC error code, duration, secret names used |
| key | the API key that owns the workspace's request, like every action |

Argument values are not recorded: they are what the agent sent, and may be what it read from private systems. A refused call is recorded with the reason. A rewind lists the `mcp_call`s since the save as calls it did not undo, like `secret_call` today (G18.8).

### Saves, rewinds and copies

- **The declarations belong to the workspace, not to its saves.** A rewind (resume of an older save) keeps the workspace's current declarations: rewinding must never widen access that an operator has since narrowed, nor narrow it behind their back.
- **Copies** get the source workspace's declarations at the time of the copy, and its secrets by name, only if the caller's key may use them (as G5.9.8).
- **Saves** record the declared server names, for the audit only.
- Changing the declarations takes effect on the next request, without restarting the workspace: the new list is recorded first, then handed to the workspace's running proxy.
- Only a workspace made with MCP servers runs behind the gateway, so only it can change them; emptying the list leaves its network limited to its allow-list (none, if it had none).
- A server's `secret` must be one the workspace was made with: its placeholder is in the workspace's environment from its start.
- Every change is in the audit (`mcp_change`, before and after), and is checked against the key's policy like create (G5.14.6).

## What this does not cover

- **MCP servers inside the workspace** (stdio servers the agent starts itself). They are the agent's own code; the sandbox, the allow-list and the secrets proxy already bound what they can reach.
- **The old HTTP+SSE transport** (MCP before 2025-03-26) is read the same way where its messages are JSON-RPC over POST; servers that only speak it are tested before being promised.
- **OAuth flows** to an MCP server. A token issued ahead of time and stored as a secret works; the engine running the OAuth dance per workspace is a later design.
- **What a tool does.** The gateway decides which tools are called and records them; whether `close_ticket` should close that ticket is the MCP server's own authorization.
- **The host runtime.** No sandbox and no network control: it refuses MCP declarations (`unsupported_by_runtime`), like allow-lists and secrets.

## Why not the alternatives

| Alternative | Why not |
| --- | --- |
| Host allow-list only (today) | Allows every tool of the server and records only that a host was reached. |
| A gateway the customer runs in front of each MCP server | Each server needs its own, policy lives far from the workspace it is about, and the audit is split from Cairn's. Cairn already terminates TLS per workspace. |
| Policy in the agent's prompt or MCP client | The agent is the thing being contained; a prompt-injected agent ignores it. |
| Filtering `tools/list` only | Hiding a tool doesn't stop an agent that guesses its name; `tools/call` must be checked. |

## Scenarios (G5.11)

| ID | Proves |
| --- | --- |
| G5.11.1 | An allowed tool call reaches the declared server with the secret swapped in, its result comes back, and it is recorded (`mcp_call`: server, tool, status; no argument values). |
| G5.11.2 | A tool off the list is refused with a JSON-RPC error, never reaches the server, and is recorded as refused. |
| G5.11.3 | `tools/list` shows only the allowed tools, over a plain JSON response and over an event stream. |
| G5.11.4 | A server that isn't declared is unreachable; a request to a declared host on another path is not read as that server's MCP. |
| G5.11.5 | The workspace and its saves never hold the server's token (the byte scan of G5.9.2). |
| G5.11.6 | Batches: allowed and refused calls in one batch get the right answers; malformed or oversized bodies are refused. |
| G5.11.7 | Declarations survive an engine restart (.1); a copy gets them (.2); a rewind keeps the current ones (.3); changing them applies to the next request, without a restart (.4). |
| G5.11.8 | `resources/*` and `prompts/*` are refused unless declared, and unknown methods are refused. |
| G5.11.9 | After a rewind, the tool calls made since the save are listed as not undone. |

A journey step follows once it works: a workflow agent calls an internal ticketing MCP server with one tool allowed and the call shows in the audit (G15).

## Build order

1. Declarations: API, store, CLI, SDK, Cairn's MCP tool; host added to the allow-list; refusal on the host runtime (G5.11.4, G5.11.7).
2. The proxy: read JSON-RPC to declared URLs, refuse and answer off-list calls, record `mcp_call` (G5.11.1, G5.11.2, G5.11.6, G5.11.8).
3. Filtering `tools/list`, plain and streamed (G5.11.3).
4. Secrets and saves: token scan, rewind listing (G5.11.5, G5.11.9), then the journey step.
