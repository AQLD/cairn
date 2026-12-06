// The Cairn client for JavaScript and TypeScript: one method per API
// operation, no dependencies. Node 18+, Bun, Deno, or anything with fetch.

import {
  CairnError, CommandFailed, ConnectionFailed, TooManyRequests, fromResponse,
} from "./errors.js";

export * from "./errors.js";

export const VERSION = "0.0.0-dev";

const env = (name) => globalThis.process?.env?.[name] ?? "";
const q = (s) => encodeURIComponent(s);
const SAFE = new Set(["GET", "HEAD", "PUT", "DELETE"]);
const utf8 = new TextDecoder();

/**
 * Where `cairn up` writes how to reach the local engine (the file the CLI
 * reads), or "" outside Node.
 */
export function configPath() {
  if (env("CAIRN_CONFIG")) return env("CAIRN_CONFIG");
  const home = env("HOME") || env("USERPROFILE");
  const base = env("XDG_CONFIG_HOME") || (home ? `${home}/.config` : "");
  return base ? `${base}/cairn/config.json` : "";
}

async function readConfig() {
  const path = configPath();
  if (!path) return {};
  try {
    const { readFile } = await import("node:fs/promises");
    const cfg = JSON.parse(await readFile(path, "utf8"));
    return cfg && typeof cfg === "object" ? cfg : {};
  } catch {
    return {};
  }
}

/**
 * A client for one Cairn engine.
 *
 *   const cairn = new Client();                  // the engine `cairn up` started, or CAIRN_ENDPOINT
 *   const ws = await cairn.createWorkspace({ name: "demo" });
 *   console.log(await cairn.run(ws.id, "echo", "hello"));
 *
 * Requests that are safe to repeat are retried on a dropped connection or a
 * busy engine (429), with backoff. createWorkspace, save and copy send an
 * idempotency key (one per call, reused by its retries), so a retry after a
 * lost reply returns the original workspace or save instead of a second one.
 */
export class Client {
  /**
   * @param {object} [o]
   * @param {string} [o.endpoint] engine URL (CAIRN_ENDPOINT, then `cairn up`'s config, then http://127.0.0.1:7420)
   * @param {string} [o.token] API token (CAIRN_TOKEN)
   * @param {number} [o.timeoutMs] per request, for requests that are not commands (default 60 s)
   * @param {number} [o.retries] retries of a safe request (default 4)
   * @param {typeof fetch} [o.fetch] a fetch to use instead of the global one
   */
  constructor({ endpoint, token, timeoutMs = 60_000, retries = 4, fetch: f } = {}) {
    this.timeoutMs = timeoutMs;
    this.retries = retries;
    this._fetch = f ?? globalThis.fetch.bind(globalThis);
    this._given = { endpoint: endpoint || env("CAIRN_ENDPOINT"), token };
    this._resolved = null;
  }

  /** The engine's URL and token, once resolved (the config file is read on first use). */
  async connection() {
    if (this._resolved) return this._resolved;
    let { endpoint, token } = this._given;
    const envToken = env("CAIRN_TOKEN");
    if (!endpoint) {
      // the config `cairn up` writes; its token goes only to its endpoint
      const cfg = await readConfig();
      const fileEndpoint = typeof cfg.endpoint === "string" ? cfg.endpoint : "";
      endpoint = fileEndpoint || "http://127.0.0.1:7420";
      if (token === undefined && !envToken && fileEndpoint && typeof cfg.token === "string") token = cfg.token;
    }
    this._resolved = { endpoint: endpoint.replace(/\/+$/, ""), token: token ?? envToken };
    return this._resolved;
  }

  // -- engine --------------------------------------------------------------

  /** Throws unless the engine is up. */
  async health() {
    await this._request("GET", "/healthz");
  }

  /** The engine's runtime and what it can guarantee. */
  async info() {
    const d = await this._json("GET", "/v1/info");
    return {
      runtime: d.runtime ?? "",
      runtimeVersion: d.runtime_version ?? "",
      capabilities: camel(d.capabilities ?? {}),
      saveFormat: d.save_format ?? 0,
    };
  }

  /** The engine's Prometheus metrics, as text. */
  async metrics() {
    return utf8.decode(await this._request("GET", "/metrics"));
  }

  // -- workspaces ----------------------------------------------------------

  /**
   * A new workspace, from a template (the engine's default when empty).
   * Network is off unless asked for; egress limits it to these names
   * ("pypi.org", "*.github.com") and IPv4 ranges, and switches it on.
   */
  async createWorkspace(o = {}) {
    const body = {
      name: o.name ?? "",
      template: o.template ?? "",
      network: o.network ?? false,
      limits: limitsJSON(o.limits),
    };
    if (o.egress?.length) body.egress = [...o.egress];
    if (o.secrets?.length) body.secrets = [...o.secrets];
    if (o.docker) body.docker = true;
    if (o.user) body.user = o.user;
    if (o.labels && Object.keys(o.labels).length) body.labels = { ...o.labels };
    if (o.mcp?.length) body.mcp = o.mcp.map((m) => ({ name: m.name, url: m.url, tools: m.tools ?? [], ...(m.secret ? { secret: m.secret } : {}) }));
    if (o.quotaRunSeconds) body.quota = { run_seconds: o.quotaRunSeconds };
    return workspace(await this._json("POST", "/v1/workspaces", body, { key: o.idempotencyKey ?? newKey() }));
  }

  /** Workspaces, optionally only one user's and only those with all these labels. */
  async workspaces({ user, labels } = {}) {
    const p = new URLSearchParams();
    if (user) p.set("user", user);
    for (const [k, v] of Object.entries(labels ?? {})) p.append("label", `${k}=${v}`);
    const d = await this._json("GET", "/v1/workspaces" + qs(p));
    return (d.workspaces ?? []).map(workspace);
  }

  async workspace(id) {
    return workspace(await this._json("GET", `/v1/workspaces/${q(id)}`));
  }

  /** Frees the workspace's memory now; the next command or write wakes it with its processes. */
  async pause(id) {
    return workspace(await this._json("POST", `/v1/workspaces/${q(id)}/pause`, undefined, { safe: true }));
  }

  /** Deletes the workspace (its saves are kept) and stops its commands. */
  async deleteWorkspace(id) {
    await this._request("DELETE", `/v1/workspaces/${q(id)}`);
  }

  /** Sets how long the workspace may run in all (0: no limit). */
  async setQuota(id, runSeconds) {
    return workspace(await this._json("PUT", `/v1/workspaces/${q(id)}/quota`, { run_seconds: runSeconds }));
  }

  /**
   * A link that opens port inside the workspace in a browser (a dev server,
   * an app the agent built), with no API key, valid for ttlSeconds (default
   * 8 hours, at most 7 days). Whoever holds the URL can open that port until
   * it expires.
   */
  async createPreview(id, port, { ttlSeconds } = {}) {
    const body = { port };
    if (ttlSeconds) body.ttl_seconds = Math.floor(ttlSeconds);
    const d = await this._json("POST", `/v1/workspaces/${q(id)}/previews`, body);
    return { workspace: d.workspace, port: d.port, url: d.url, expires: date(d.expires) };
  }

  // -- commands ------------------------------------------------------------

  /**
   * Runs a command and returns how it ended. command is an argv array, or a
   * string run with sh -c. timeoutMs stops it and marks it timed out. With
   * onOutput(stream, bytes), output is streamed in order as it is written.
   * Commands are never retried: running one twice is not safe in general.
   */
  async exec(id, command, { env: cmdEnv, cwd, stdin, timeoutMs, onOutput, signal } = {}) {
    const argv = typeof command === "string" ? ["sh", "-c", command] : [...command];
    const body = { command: argv };
    if (cmdEnv && Object.keys(cmdEnv).length) body.env = cmdEnv;
    if (cwd) body.dir = cwd;
    if (stdin !== undefined && stdin !== "") body.stdin = typeof stdin === "string" ? stdin : utf8.decode(stdin);
    if (timeoutMs) body.timeout_ms = Math.floor(timeoutMs);
    const path = `/v1/workspaces/${q(id)}/exec`;
    // the request lives as long as the command
    const httpTimeout = timeoutMs ? timeoutMs + 30_000 : 0;
    if (!onOutput) {
      const d = await this._json("POST", path, body, { retry: false, timeoutMs: httpTimeout, signal });
      return execResult(d);
    }
    body.stream = true;
    const resp = await this._open("POST", path, { json: body, retry: false, timeoutMs: httpTimeout, signal });
    for await (const line of lines(resp.body)) {
      if (!line.trim()) continue;
      const ev = JSON.parse(line);
      if (ev.type === "stdout" || ev.type === "stderr") {
        onOutput(ev.type, b64decode(ev.data ?? ""));
      } else if (ev.type === "exit") {
        return finishResult({
          exitCode: ev.exit_code ?? 0, timedOut: ev.timed_out ?? false, durationMs: ev.duration_ms ?? 0,
          stdoutBytes: new Uint8Array(), stderrBytes: new Uint8Array(), stdoutTruncated: false, stderrTruncated: false,
        });
      } else if (ev.type === "error") {
        const e = ev.error ?? {};
        throw fromResponse(resp.status, e.code ?? "internal", e.message ?? "", resp.headers.get("X-Request-Id") ?? "");
      }
    }
    throw new ConnectionFailed("the output stream ended before the command did");
  }

  /**
   * Runs argv (or one shell string) and returns stdout as text; throws
   * CommandFailed on a non-zero exit or a timeout.
   */
  async run(id, ...argv) {
    let opts = {};
    if (argv.length && typeof argv[argv.length - 1] === "object" && !Array.isArray(argv[argv.length - 1])) opts = argv.pop();
    const command = argv.length === 1 ? argv[0] : argv;
    const r = await this.exec(id, command, opts);
    if (!r.ok) {
      const shown = typeof command === "string" ? command : command.join(" ");
      const why = r.timedOut ? "timed out" : `exited ${r.exitCode}`;
      throw new CommandFailed(`${JSON.stringify(shown)} ${why}: ${r.stderr.trim()}`, r);
    }
    return r.stdout;
  }

  // -- sessions ------------------------------------------------------------

  /** Starts a "python" or "shell" session: an interpreter that keeps its state between runs. */
  async createSession(id, language = "python") {
    return session(await this._json("POST", `/v1/workspaces/${q(id)}/sessions`, { language }));
  }

  async sessions(id) {
    const d = await this._json("GET", `/v1/workspaces/${q(id)}/sessions`);
    return (d.sessions ?? []).map(session);
  }

  /** Runs code in a session; one at a time per session (Conflict otherwise). Never retried. */
  async runCell(id, sessionId, code, { timeoutMs } = {}) {
    const body = { code };
    if (timeoutMs) body.timeout_ms = Math.floor(timeoutMs);
    const d = await this._json("POST", `/v1/workspaces/${q(id)}/sessions/${q(sessionId)}/run`, body,
      { retry: false, timeoutMs: timeoutMs ? timeoutMs + 60_000 : 0 });
    return { ...execResult(d), ended: d.ended ?? false };
  }

  /** Stops a session and everything it started. */
  async deleteSession(id, sessionId) {
    await this._request("DELETE", `/v1/workspaces/${q(id)}/sessions/${q(sessionId)}`);
  }

  // -- files ---------------------------------------------------------------

  /** Writes a file (text or bytes), creating folders as needed. */
  async writeFile(id, path, content) {
    const body = typeof content === "string" ? new TextEncoder().encode(content) : content;
    await this._request("PUT", filePath(id, path), { body });
  }

  /** A file's bytes. */
  async readFile(id, path) {
    return this._request("GET", filePath(id, path));
  }

  /** A file as text (UTF-8). */
  async readText(id, path) {
    return utf8.decode(await this.readFile(id, path));
  }

  // -- saves ---------------------------------------------------------------

  /**
   * Saves the workspace. "quick" keeps files; "full" keeps memory and
   * running processes too, and stops the workspace until it is resumed,
   * unless keepRunning: then it carries on at once, its processes running.
   */
  async save(id, { kind = "quick", keepRunning = false, idempotencyKey } = {}) {
    const body = { kind };
    if (keepRunning) body.keep_running = true;
    return save(await this._json("POST", `/v1/workspaces/${q(id)}/saves`, body, { key: idempotencyKey ?? newKey() }));
  }

  async saves(id) {
    const d = await this._json("GET", `/v1/workspaces/${q(id)}/saves`);
    return (d.saves ?? []).map(save);
  }

  async getSave(saveId) {
    return save(await this._json("GET", `/v1/saves/${q(saveId)}`));
  }

  /**
   * Puts the save's own workspace back to exactly the saved state. With
   * adopt, a workspace this engine knows only from object storage comes back
   * under its own ID; ask for it only when its server is gone.
   */
  async resume(saveId, { adopt = false } = {}) {
    return workspace(await this._json("POST", `/v1/saves/${q(saveId)}/resume`, adopt ? { adopt: true } : undefined));
  }

  /** New, independent workspaces that each start from the save. */
  async copy(saveId, count = 1, { idempotencyKey } = {}) {
    const d = await this._json("POST", `/v1/saves/${q(saveId)}/copies`, { count }, { key: idempotencyKey ?? newKey() });
    return (d.workspaces ?? []).map(workspace);
  }

  /** Hides the save; undeleteSave brings it back until its purge time. */
  async deleteSave(saveId) {
    await this._request("DELETE", `/v1/saves/${q(saveId)}`);
  }

  async undeleteSave(saveId) {
    return save(await this._json("POST", `/v1/saves/${q(saveId)}/undelete`, undefined, { safe: true }));
  }

  /**
   * Files added, modified and removed from fromSave (default: the save
   * saveId came from) to saveId, read from the saves without restoring.
   */
  async diffSaves(saveId, { fromSave, limit } = {}) {
    const p = new URLSearchParams();
    if (fromSave) p.set("from", fromSave);
    if (limit > 0) p.set("limit", String(limit));
    const d = await this._json("GET", `/v1/saves/${q(saveId)}/diff` + qs(p));
    return {
      from: d.from, to: d.to, added: d.added ?? 0, modified: d.modified ?? 0, removed: d.removed ?? 0,
      truncated: d.truncated ?? false, changes: (d.changes ?? []).map((c) => ({ path: c.path, change: c.change, type: c.type, size: c.size ?? 0 })),
    };
  }

  /** Keeps a save from pruning; deleting it is refused until unpinned. */
  async pinSave(saveId) {
    return save(await this._json("POST", `/v1/saves/${q(saveId)}/pin`, undefined, { safe: true }));
  }

  async unpinSave(saveId) {
    return save(await this._json("DELETE", `/v1/saves/${q(saveId)}/pin`, undefined, { safe: true }));
  }

  /** Re-checks the save's checksums now: state "ready", or "corrupt" / "missing". */
  async verifySave(saveId) {
    return save(await this._json("POST", `/v1/saves/${q(saveId)}/verify`, undefined, { safe: true }));
  }

  // -- activity ------------------------------------------------------------

  /**
   * A workspace's activity log, oldest first: commands with exit codes and
   * output tails, files, saves, resumes, copies, pauses, session cells.
   */
  async events(id, { after, limit, last, kind } = {}) {
    const d = await this._json("GET", eventsPath(id, { after, limit, last, kind }));
    return (d.events ?? []).map(event);
  }

  /**
   * The events selected (as events() would), then each new one as it
   * happens, until the loop is left, signal aborts, or the engine shuts down.
   */
  async *followEvents(id, { after, last, kind, signal } = {}) {
    const resp = await this._open("GET", eventsPath(id, { after, last, kind, follow: true }), { timeoutMs: 0, signal });
    for await (const line of lines(resp.body)) {
      if (line.trim()) yield event(JSON.parse(line));
    }
    throw new ConnectionFailed("the engine ended the event stream");
  }

  /** What was done across every workspace and the engine itself (admin). */
  async audit({ key, after, limit, last, kind, since, until } = {}) {
    const p = new URLSearchParams();
    if (key) p.set("key", key);
    if (after) p.set("after", String(after));
    if (last) p.set("last", String(last));
    else if (limit) p.set("limit", String(limit));
    if (kind) p.set("kind", kind);
    if (since) p.set("since", new Date(since).toISOString());
    if (until) p.set("until", new Date(until).toISOString());
    const d = await this._json("GET", "/v1/audit" + qs(p));
    return (d.events ?? []).map(event);
  }

  // -- templates -----------------------------------------------------------

  async templates() {
    const d = await this._json("GET", "/v1/templates");
    return (d.templates ?? []).map(template);
  }

  async template(name) {
    return template(await this._json("GET", `/v1/templates/${q(name)}`));
  }

  /** Imports a root filesystem tar (bytes) as a template, e.g. `docker export` output. */
  async importTemplate(name, rootfsTar) {
    return template(JSON.parse(utf8.decode(await this._request("PUT", `/v1/templates/${q(name)}`, { body: rootfsTar }))));
  }

  /**
   * Builds a template from a container image in a registry. The login is
   * used for this pull only; the engine never stores it.
   */
  async pullTemplate(name, image, { username, password, insecure = false } = {}) {
    const body = { image, insecure };
    if (username) Object.assign(body, { username, password });
    return template(await this._json("POST", `/v1/templates/${q(name)}/pull`, body, { timeoutMs: 0 }));
  }

  async deleteTemplate(name) {
    await this._request("DELETE", `/v1/templates/${q(name)}`);
  }

  // -- secrets, credentials and keys (admin) ------------------------------

  /**
   * Creates or replaces a secret: its value and the hosts it may be sent to.
   * Workspaces made with secrets: [name] hold a placeholder; the engine
   * never returns the value.
   */
  async setSecret(name, value, hosts) {
    return secret(await this._json("PUT", `/v1/secrets/${q(name)}`, { value, hosts: [...hosts] }));
  }

  /** Secrets by name and hosts, never values. */
  async secrets() {
    return ((await this._json("GET", "/v1/secrets")).secrets ?? []).map(secret);
  }

  async deleteSecret(name) {
    await this._request("DELETE", `/v1/secrets/${q(name)}`);
  }

  /**
   * Records where one of a user's credentials is kept (k8s://, file://,
   * vault://, aws-sm://), never its value.
   */
  async setCredential(user, name, ref, hosts) {
    return credential(await this._json("PUT", `/v1/credentials/${q(name)}`, { user, ref, hosts: [...hosts] }));
  }

  async credentials(user = "") {
    const d = await this._json("GET", "/v1/credentials" + (user ? `?user=${q(user)}` : ""));
    return (d.credentials ?? []).map(credential);
  }

  async deleteCredential(user, name) {
    await this._request("DELETE", `/v1/credentials/${q(name)}?user=${q(user)}`);
  }

  /**
   * An API key for one caller. The answer's token is the only time it is
   * shown. own: it sees and uses only the workspaces it makes; user: it acts
   * for one of the company's users (implies own).
   */
  async createKey(name, { scope = "write", own = false, user } = {}) {
    const body = { name, scope };
    if (own || user) body.own = true;
    if (user) body.user = user;
    return key(await this._json("POST", "/v1/keys", body));
  }

  /** API keys, revoked ones included, never tokens. */
  async keys() {
    return ((await this._json("GET", "/v1/keys")).keys ?? []).map(key);
  }

  /** Stops a key working, at once. */
  async revokeKey(id) {
    await this._request("DELETE", `/v1/keys/${q(id)}`);
  }

  // -- transport -----------------------------------------------------------

  async _json(method, path, json, opts = {}) {
    const raw = await this._request(method, path, { ...opts, json });
    return raw.length ? JSON.parse(utf8.decode(raw)) : {};
  }

  async _request(method, path, opts = {}) {
    const resp = await this._open(method, path, opts);
    return new Uint8Array(await resp.arrayBuffer());
  }

  /**
   * Sends a request and returns the response, retrying what is safe to
   * retry. A busy engine (429) did no work, so that is always retried;
   * retry: false only stops retries after a dropped connection, where the
   * request may have been carried out.
   */
  async _open(method, path, { json, body, key, safe = false, retry = true, timeoutMs, signal } = {}) {
    const { endpoint, token } = await this.connection();
    const repeatable = retry && (safe || key !== undefined || SAFE.has(method));
    const headers = { "User-Agent": `cairn-js/${VERSION}` };
    if (token) headers.Authorization = `Bearer ${token}`;
    if (key) headers["Idempotency-Key"] = key;
    let payload = body;
    if (json !== undefined) {
      payload = JSON.stringify(json);
      headers["Content-Type"] = "application/json";
    } else if (body !== undefined) {
      headers["Content-Type"] = "application/octet-stream";
    }
    const limit = timeoutMs ?? this.timeoutMs;
    for (let attempt = 1; ; attempt++) {
      const ctl = new AbortController();
      const timer = limit > 0 ? setTimeout(() => ctl.abort(new Error(`no answer in ${limit} ms`)), limit) : null;
      const onAbort = () => ctl.abort(signal.reason);
      signal?.addEventListener("abort", onAbort, { once: true });
      let resp;
      try {
        resp = await this._fetch(endpoint + path, { method, headers, body: payload, signal: ctl.signal });
      } catch (e) {
        clearTimeout(timer);
        signal?.removeEventListener("abort", onAbort);
        if (signal?.aborted) throw signal.reason ?? e;
        if (repeatable && attempt <= this.retries) {
          await sleep(attempt, null);
          continue;
        }
        throw new ConnectionFailed(`${method} ${path}: ${e?.cause?.message ?? e?.message ?? e}`);
      }
      // the timer covers the answer's headers; a stream's body has no deadline
      clearTimeout(timer);
      if (resp.ok) return resp;
      signal?.removeEventListener("abort", onAbort);
      const err = await httpError(resp);
      if (err instanceof TooManyRequests && attempt <= this.retries) {
        await sleep(attempt, resp.headers.get("Retry-After"));
        continue;
      }
      throw err;
    }
  }
}

// -- shapes --------------------------------------------------------------

function camel(o) {
  return Object.fromEntries(Object.entries(o).map(([k, v]) => [k.replace(/_([a-z])/g, (_, c) => c.toUpperCase()), v]));
}

function date(v) {
  return v ? new Date(v) : null;
}

function limitsJSON(l = {}) {
  const out = {};
  if (l.cpus) out.cpus = l.cpus;
  if (l.memoryMB) out.memory_mb = l.memoryMB;
  if (l.diskMB) out.disk_mb = l.diskMB;
  return out;
}

function workspace(d) {
  return {
    id: d.id, name: d.name ?? "", state: d.state ?? "",
    limits: { cpus: d.limits?.cpus ?? 0, memoryMB: d.limits?.memory_mb ?? 0, diskMB: d.limits?.disk_mb ?? 0 },
    network: d.network ?? false, egress: d.egress ?? [], secrets: d.secrets ?? [], docker: d.docker ?? false,
    user: d.user ?? "", labels: d.labels ?? {}, mcp: d.mcp ?? [], owner: d.owner ?? "",
    quota: d.quota ? { runSeconds: d.quota.run_seconds ?? 0 } : null, runSeconds: d.run_seconds ?? 0,
    template: d.template ?? "", sourceSave: d.source_save ?? "", baseSave: d.base_save ?? "",
    createdAt: date(d.created_at), updatedAt: date(d.updated_at),
  };
}

function save(d) {
  return {
    id: d.id, workspaceId: d.workspace_id, kind: d.kind, state: d.state, size: d.size ?? 0,
    createdAt: date(d.created_at), deletedAt: date(d.deleted_at), purgeAfter: date(d.purge_after),
    auto: d.auto ?? false, uploaded: d.uploaded ?? false, parent: d.parent ?? "", pinned: d.pinned ?? false,
  };
}

function template(d) {
  return {
    name: d.name, size: d.size ?? 0, sha256: d.sha256 ?? "", createdAt: date(d.created_at),
    image: d.image ?? "", imageDigest: d.image_digest ?? "", warmup: d.warmup ?? [],
  };
}

function session(d) {
  return { id: d.id, language: d.language, pid: d.pid ?? 0, cells: d.cells ?? 0 };
}

function event(d) {
  return {
    id: d.id, workspaceId: d.workspace_id ?? "", time: date(d.time), kind: d.kind, requestId: d.request_id ?? "",
    key: d.key ?? "", summary: d.summary ?? "", error: d.error ?? "", data: d.data ?? {},
  };
}

function secret(d) {
  return { name: d.name, hosts: d.hosts ?? [], createdAt: date(d.created_at), updatedAt: date(d.updated_at) };
}

function credential(d) {
  return { user: d.user, name: d.name, ref: d.ref, hosts: d.hosts ?? [], createdAt: date(d.created_at), updatedAt: date(d.updated_at) };
}

function key(d) {
  return {
    id: d.id, name: d.name, scope: d.scope, own: d.own ?? false, user: d.user ?? "", createdAt: date(d.created_at),
    revokedAt: date(d.revoked_at), token: d.token ?? "", quota: d.quota ? { runSeconds: d.quota.run_seconds ?? 0 } : null,
    runSeconds: d.run_seconds ?? 0,
  };
}

function output(d, name) {
  const v = d[name] ?? "";
  return d[`${name}_encoding`] === "base64" ? b64decode(v) : new TextEncoder().encode(v);
}

function execResult(d) {
  return finishResult({
    exitCode: d.exit_code ?? 0, timedOut: d.timed_out ?? false, durationMs: d.duration_ms ?? 0,
    stdoutBytes: output(d, "stdout"), stderrBytes: output(d, "stderr"),
    stdoutTruncated: d.stdout_truncated ?? false, stderrTruncated: d.stderr_truncated ?? false,
  });
}

function finishResult(r) {
  return {
    ...r,
    ok: r.exitCode === 0 && !r.timedOut,
    stdout: utf8.decode(r.stdoutBytes),
    stderr: utf8.decode(r.stderrBytes),
  };
}

function filePath(id, path) {
  return `/v1/workspaces/${q(id)}/files?` + new URLSearchParams({ path });
}

function eventsPath(id, { after, limit, last, kind, follow } = {}) {
  const p = new URLSearchParams();
  if (after) p.set("after", String(after));
  if (last) p.set("last", String(last));
  else if (limit) p.set("limit", String(limit));
  if (kind) p.set("kind", kind);
  if (follow) p.set("follow", "1");
  return `/v1/workspaces/${q(id)}/events` + qs(p);
}

// -- helpers -------------------------------------------------------------

async function httpError(resp) {
  const raw = await resp.text().catch(() => "");
  const rid = resp.headers.get("X-Request-Id") ?? "";
  try {
    const e = JSON.parse(raw).error;
    if (e && typeof e.code === "string") return fromResponse(resp.status, e.code, e.message ?? "", rid);
  } catch { /* not the engine's JSON */ }
  return new CairnError(raw.trim() || resp.statusText, { status: resp.status, code: "http_error", requestId: rid });
}

async function* lines(body) {
  const dec = new TextDecoder();
  let buf = "";
  for await (const chunk of body) {
    buf += dec.decode(chunk, { stream: true });
    let i;
    while ((i = buf.indexOf("\n")) >= 0) {
      yield buf.slice(0, i);
      buf = buf.slice(i + 1);
    }
  }
  if (buf) yield buf;
}

function b64decode(s) {
  const bin = atob(s);
  const out = new Uint8Array(bin.length);
  for (let i = 0; i < bin.length; i++) out[i] = bin.charCodeAt(i);
  return out;
}

function sleep(attempt, retryAfter) {
  const wait = Number(retryAfter) || 0;
  const backoff = Math.min(0.25 * 2 ** (attempt - 1), 4);
  const s = Math.max(wait, backoff) * (0.8 + 0.4 * Math.random());
  return new Promise((r) => setTimeout(r, s * 1000));
}

// Node 18 has no global crypto without a flag
const randomUUID = globalThis.crypto?.randomUUID
  ? () => globalThis.crypto.randomUUID()
  : (await import("node:crypto")).randomUUID;

function newKey() {
  return randomUUID().replaceAll("-", "");
}

function qs(p) {
  const s = p.toString();
  return s ? `?${s}` : "";
}
