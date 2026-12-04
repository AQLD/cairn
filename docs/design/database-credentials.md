# Database credentials a workspace never holds: two ways

Status: options, for a choice before any code (G5.9 follow-up). [secrets.md](secrets.md) keeps credentials out of workspaces for HTTPS and leaves "database passwords on raw TCP" for later, naming two ways. This page compares them for Postgres, the first database partners ask for.

The goal is the same as for HTTPS secrets: an agent runs `psql` (or a driver) against an internal database, and the password never enters the workspace, its memory or its saves; using it towards any other host is refused and recorded; rotating it takes effect without restarting the workspace.

## Option A: a Postgres proxy that logs in for the workspace

The workspace connects to the database through the engine, with a placeholder as its password. The engine's per-workspace proxy speaks the Postgres wire protocol: it answers the workspace's login itself (checking the placeholder), opens its own connection to the real database with the real password, and then passes messages through.

```
workspace                engine (host)                        db.internal:5432
psql password=cairn-…  → proxy: check placeholder, refuse     → login as agent_ro with the real password
                          other hosts; log in upstream;       → then relay queries and results
                          relay, record the connection
```

- **Login.** The proxy terminates the client's login (SCRAM-SHA-256 or cleartext over TLS to the proxy) and starts a fresh SCRAM login upstream. The workspace never sees the password or anything derived from it.
- **TLS.** Workspace to proxy: TLS with the workspace's own CA (as for HTTPS secrets), or plain TCP on the host-side address. Proxy to database: TLS, verified, as the database requires.
- **Reach.** The database's host and port are reachable only through the proxy (firewall, as for HTTPS).
- **What it can record.** Connections (database, role, duration, bytes); each query's statement type and size if wanted. Statement text and results are never recorded by default.
- **Rotation.** The next connection uses the new password; open connections stay until they close.

## Option B: short-lived credentials made per workspace

The engine holds an administrative credential for the database and, for each workspace (or each connection), creates a short-lived role, hands the workspace that role's name and password, and drops the role when it expires or the workspace stops.

- **Login.** The workspace logs in directly with a real, temporary password: valid for minutes, for one role, from one address.
- **What enters the workspace.** A real credential: it lands in the workspace's environment and memory, so in full saves and copies, but expires quickly. A copy or a restored save carries a dead password and gets a new one.
- **What it needs.** An administrative login the engine can use to create roles (`CREATEROLE`), on every database, and a clean way to grant the temporary role the right privileges (a group role the operator sets up). HashiCorp Vault's database engine does this; Cairn would either integrate with Vault or implement the role management itself.
- **What it can record.** That a credential was issued and to which workspace; not what was done with it (the database's own logs show the temporary role).

## Side by side

| | A: Postgres proxy | B: short-lived credentials |
| --- | --- | --- |
| Password in the workspace, its memory, saves, copies | Never | A temporary one; dead after minutes |
| Using it towards another host | Refused at the proxy, recorded | Possible until it expires (the firewall still limits where it can go) |
| What the database operator sets up | One login for the agent, as for any app | An admin login for Cairn with CREATEROLE, a group role to grant |
| What Cairn must build | Postgres wire protocol: startup, SCRAM both ways, TLS, relay (a few hundred lines and many edge cases: cancel requests, COPY, replication refused) | Role create/grant/drop per workspace, expiry, cleanup after crashes; or a Vault integration |
| Works with `psql`, drivers, ORMs, BI tools | Yes, unchanged (a host and a password) | Yes, unchanged |
| Audit | Connections (and statement types if wanted) by workspace and key | Issuance only |
| Each new database kind (MySQL, SQL Server…) | A new protocol proxy | New role management for that database |
| Fits the rest of Cairn | The same model as HTTPS secrets: placeholders, swap on the way out | A second model, with real credentials inside workspaces |
| Main risk | Protocol corner cases; a proxy bug breaks some clients | A leaked temporary password works until it expires; admin credential is powerful |

## Recommendation

**Option A for Postgres first.** It keeps the single promise Cairn makes for every credential, that the workspace never holds it, so full saves and copies stay clean without relying on expiry; it needs nothing unusual from the database operator; and it gives the audit something to show. Its cost is the protocol work, which is bounded for one database and testable against a real Postgres in the acceptance suite. Option B stays useful later for databases where a protocol proxy is impractical, or for teams already running Vault.

## Scenarios (for the chosen option; written for A)

| ID | Proves |
| --- | --- |
| G5.9.10 | `psql` in a workspace connects to an allowed Postgres with a placeholder password and runs a query; the real password is absent from disk, full saves and copies (byte scan, as G5.9.2). |
| G5.9.11 | The placeholder towards any other host, or the database reached directly, is refused and recorded by secret name. |
| G5.9.12 | Rotating the password applies to the next connection without restarting the workspace. |
| G5.9.13 | Common clients work: `psql`, Python (psycopg), Node (pg), including TLS to the proxy, prepared statements, COPY and query cancel. |
