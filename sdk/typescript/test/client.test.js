// Tests for the JavaScript client against a real engine.
//
//   node --test sdk/typescript/test/
//
// Uses the engine at CAIRN_ENDPOINT (and CAIRN_TOKEN) when set; otherwise
// builds cairnd from this repository and starts it on the host runtime (no
// isolation: the tests run only trusted commands).

import { after, before, describe, test } from "node:test";
import assert from "node:assert/strict";
import { spawn, execFileSync } from "node:child_process";
import { mkdtempSync, rmSync, writeFileSync, chmodSync, openSync, readFileSync } from "node:fs";
import { createServer } from "node:net";
import { tmpdir } from "node:os";
import { join, dirname } from "node:path";
import { fileURLToPath } from "node:url";
import { randomBytes } from "node:crypto";

import * as cairn from "../src/index.js";

const REPO = join(dirname(fileURLToPath(import.meta.url)), "..", "..", "..");

let endpoint = process.env.CAIRN_ENDPOINT ?? "";
let token = process.env.CAIRN_TOKEN ?? "";
let proc = null;
let dir = null;

function freePort() {
  return new Promise((resolve) => {
    const s = createServer();
    s.listen(0, "127.0.0.1", () => {
      const { port } = s.address();
      s.close(() => resolve(port));
    });
  });
}

before(async () => {
  if (endpoint) return;
  dir = mkdtempSync(join(tmpdir(), "cairn-js-"));
  const bin = join(dir, "cairnd");
  execFileSync("go", ["build", "-o", bin, "./cmd/cairnd"], { cwd: REPO, env: { ...process.env, CGO_ENABLED: "0" }, stdio: "inherit" });
  const key = join(dir, "secrets.key"); // outside the data folder, as cairnd requires
  writeFileSync(key, randomBytes(32).toString("hex"));
  chmodSync(key, 0o600);
  const port = await freePort();
  token = "js-test-token";
  const log = openSync(join(dir, "cairnd.log"), "w");
  proc = spawn(bin, ["--runtime", "host", "--data", join(dir, "data"), "--listen", `127.0.0.1:${port}`, "--token", token, "--secrets-key", key],
    { stdio: ["ignore", "ignore", log] });
  endpoint = `http://127.0.0.1:${port}`;
  for (let i = 0; i < 300; i++) {
    try {
      if ((await fetch(endpoint + "/healthz")).ok) return;
    } catch { /* starting */ }
    await new Promise((r) => setTimeout(r, 100));
  }
  throw new Error("cairnd did not start: " + readFileSync(join(dir, "cairnd.log"), "utf8"));
});

after(() => {
  proc?.kill();
  if (dir) rmSync(dir, { recursive: true, force: true });
});

const client = () => new cairn.Client({ endpoint, token });
const made = [];
async function workspace(name, opts = {}) {
  const ws = await client().createWorkspace({ name: `js-${name}`, ...opts });
  made.push(ws.id);
  return ws;
}
after(async () => {
  for (const id of made) await client().deleteWorkspace(id).catch(() => {});
});

describe("engine", () => {
  test("info says what the runtime guarantees", async () => {
    const info = await client().info();
    assert.ok(info.runtime);
    assert.equal(typeof info.capabilities.fullSave, "boolean");
    assert.ok(info.saveFormat >= 1);
    await client().health();
    assert.match(await client().metrics(), /cairn_/);
  });

  test("an unreachable engine is a ConnectionFailed after the retries", async () => {
    const port = await freePort();
    const c = new cairn.Client({ endpoint: `http://127.0.0.1:${port}`, retries: 1 });
    await assert.rejects(c.workspaces(), cairn.ConnectionFailed);
  });

  test("a wrong token is Unauthorized, with the engine's code and request ID", async (t) => {
    if (!token) return t.skip("the engine has no token");
    const err = await new cairn.Client({ endpoint, token: "wrong" }).workspaces().catch((e) => e);
    assert.ok(err instanceof cairn.Unauthorized, String(err));
    assert.equal(err.code, "unauthorized");
    assert.equal(err.status, 401);
    assert.ok(err.requestId);
  });
});

describe("workspaces", () => {
  test("are created, listed by user and label, fetched and deleted", async () => {
    const ws = await workspace("life", { labels: { app: "js-test", run: "1" }, limits: { memoryMB: 512 } });
    assert.match(ws.id, /^ws_/);
    assert.equal(ws.state, "running");
    assert.deepEqual(ws.labels, { app: "js-test", run: "1" });
    assert.ok(ws.createdAt instanceof Date);
    const found = await client().workspaces({ labels: { app: "js-test" } });
    assert.deepEqual(found.map((w) => w.id), [ws.id]);
    assert.equal((await client().workspace(ws.id)).name, "js-life");
    await client().deleteWorkspace(ws.id);
    await assert.rejects(client().workspace(ws.id), cairn.NotFound);
  });

  test("a retried create with the same idempotency key returns the same workspace", async () => {
    const key = randomBytes(8).toString("hex");
    const a = await workspace("idem", { idempotencyKey: key });
    const b = await client().createWorkspace({ name: "js-idem", idempotencyKey: key });
    assert.equal(b.id, a.id);
  });

  test("invalid arguments are InvalidArgument", async () => {
    await assert.rejects(client().createWorkspace({ limits: { memoryMB: -5 } }), cairn.InvalidArgument);
  });
});

describe("commands", () => {
  test("exec returns exit code, stdout and stderr; strings run with sh -c", async () => {
    const ws = await workspace("exec");
    const r = await client().exec(ws.id, "echo out; echo err >&2; exit 3");
    assert.equal(r.exitCode, 3);
    assert.equal(r.ok, false);
    assert.equal(r.stdout, "out\n");
    assert.equal(r.stderr, "err\n");
    const argv = await client().exec(ws.id, ["printf", "%s|", "a b", "c"]);
    assert.equal(argv.stdout, "a b|c|");
  });

  test("env, working folder and stdin reach the command", async () => {
    const ws = await workspace("env");
    await client().exec(ws.id, "mkdir -p sub");
    const r = await client().exec(ws.id, "echo $GREETING; basename $(pwd); cat", { env: { GREETING: "hi" }, cwd: "sub", stdin: "from stdin" });
    assert.equal(r.stdout, "hi\nsub\nfrom stdin");
  });

  test("output that is not UTF-8 comes back byte for byte", async () => {
    const ws = await workspace("bytes");
    const r = await client().exec(ws.id, "printf '\\377\\000\\001'");
    assert.deepEqual([...r.stdoutBytes], [255, 0, 1]);
  });

  test("a command past its timeout is stopped and marked", async () => {
    const ws = await workspace("timeout");
    const r = await client().exec(ws.id, "sleep 30", { timeoutMs: 500 });
    assert.equal(r.timedOut, true);
    assert.equal(r.ok, false);
  });

  test("onOutput streams output in order as it is written", async () => {
    const ws = await workspace("stream");
    const got = [];
    const r = await client().exec(ws.id, "echo one; sleep 0.2; echo two >&2; sleep 0.2; echo three; exit 4",
      { onOutput: (stream, data) => got.push([stream, new TextDecoder().decode(data)]) });
    assert.equal(r.exitCode, 4);
    assert.deepEqual(got.map(([s, d]) => s + ":" + d.trim()).filter((x) => !x.endsWith(":")), ["stdout:one", "stderr:two", "stdout:three"]);
  });

  test("run returns stdout and throws CommandFailed with the result", async () => {
    const ws = await workspace("run");
    assert.equal(await client().run(ws.id, "echo", "hello"), "hello\n");
    const err = await client().run(ws.id, "echo nope >&2; exit 2").catch((e) => e);
    assert.ok(err instanceof cairn.CommandFailed);
    assert.equal(err.result.exitCode, 2);
    assert.match(err.message, /nope/);
  });
});

describe("files", () => {
  test("text and bytes go in and come out exactly", async () => {
    const ws = await workspace("files");
    await client().writeFile(ws.id, "dir/a.txt", "héllo\n");
    assert.equal(await client().readText(ws.id, "dir/a.txt"), "héllo\n");
    const bytes = new Uint8Array(70_000).map((_, i) => i % 256);
    await client().writeFile(ws.id, "bin.dat", bytes);
    assert.deepEqual(await client().readFile(ws.id, "bin.dat"), bytes);
    assert.equal(await client().run(ws.id, "cat dir/a.txt"), "héllo\n");
    await assert.rejects(client().readFile(ws.id, "missing.txt"), cairn.NotFound);
  });
});

describe("saves", () => {
  test("a quick save resumes, copies and lists what changed", async () => {
    const c = client();
    const ws = await workspace("saves");
    await c.writeFile(ws.id, "keep.txt", "one");
    const first = await c.save(ws.id);
    assert.equal(first.kind, "quick");
    assert.equal(first.state, "ready");
    await c.writeFile(ws.id, "keep.txt", "two");
    await c.writeFile(ws.id, "new.txt", "x");
    const second = await c.save(ws.id);
    assert.equal(second.parent, first.id);
    const diff = await c.diffSaves(second.id);
    assert.equal(diff.from, first.id);
    assert.deepEqual(diff.changes.map((ch) => `${ch.change}:${ch.path}`).sort(), ["added:/new.txt", "modified:/keep.txt"]);

    await c.resume(first.id);
    assert.equal(await c.readText(ws.id, "keep.txt"), "one");
    const copies = await c.copy(second.id, 2);
    made.push(...copies.map((w) => w.id));
    assert.equal(copies.length, 2);
    for (const cp of copies) assert.equal(await c.readText(cp.id, "keep.txt"), "two");

    assert.ok((await c.saves(ws.id)).some((s) => s.id === first.id));
    assert.equal((await c.getSave(first.id)).id, first.id);
    assert.equal((await c.pinSave(first.id)).pinned, true);
    assert.equal((await c.unpinSave(first.id)).pinned, false);
    assert.equal((await c.verifySave(first.id)).state, "ready");
    await c.deleteSave(first.id);
    assert.equal((await c.undeleteSave(first.id)).state, "ready");
  });

  test("a full save keeps running processes, or says the runtime cannot", async () => {
    const c = client();
    const ws = await workspace("full");
    if (!(await c.info()).capabilities.fullSave) {
      await assert.rejects(c.save(ws.id, { kind: "full" }), cairn.UnsupportedByRuntime);
      return;
    }
    await c.exec(ws.id, "nohup sleep 300 >/dev/null 2>&1 & echo $! > pid");
    const pid = (await c.readText(ws.id, "pid")).trim();
    const sv = await c.save(ws.id, { kind: "full", keepRunning: true });
    assert.equal(sv.kind, "full");
    await c.exec(ws.id, `kill ${pid}`);
    await c.resume(sv.id);
    assert.equal((await c.exec(ws.id, `kill -0 ${pid}`)).exitCode, 0);
  });
});

describe("activity", () => {
  test("events list what was done; followEvents sees new ones", async () => {
    const c = client();
    const ws = await workspace("events");
    await c.exec(ws.id, "echo logged");
    const evs = await c.events(ws.id, { kind: "exec" });
    assert.equal(evs.length, 1);
    assert.equal(evs[0].data.exit_code, 0);
    assert.ok(evs[0].time instanceof Date);

    const ctl = new AbortController();
    const seen = [];
    const following = (async () => {
      try {
        for await (const ev of c.followEvents(ws.id, { kind: "exec", signal: ctl.signal })) {
          seen.push(ev.summary);
          if (seen.length === 2) ctl.abort();
        }
      } catch (e) {
        if (!ctl.signal.aborted) throw e;
      }
    })();
    await new Promise((r) => setTimeout(r, 300));
    await c.exec(ws.id, "echo second");
    await following;
    assert.equal(seen.length, 2);
  });
});

describe("sessions", () => {
  test("a Python session keeps its state, or the runtime says it cannot", async () => {
    const c = client();
    const ws = await workspace("session");
    if (!(await c.info()).capabilities.persistentProcesses) {
      await assert.rejects(c.createSession(ws.id, "python"), cairn.UnsupportedByRuntime);
      return;
    }
    const s = await c.createSession(ws.id, "python");
    await c.runCell(ws.id, s.id, "x = 40");
    const r = await c.runCell(ws.id, s.id, "x + 2");
    assert.equal(r.stdout.trim(), "42");
    assert.equal((await c.sessions(ws.id)).length, 1);
    await c.deleteSession(ws.id, s.id);
  });
});

describe("previews", () => {
  test("a link opens a port inside the workspace, or the runtime says it cannot", async (t) => {
    const c = client();
    if (!(await c.info()).capabilities.preview) return t.skip("this engine has no preview links");
    const ws = await workspace("preview");
    const port = await freePort();
    await c.writeFile(ws.id, "index.html", "hello from the workspace");
    await c.exec(ws.id, `nohup python3 -m http.server ${port} --bind 127.0.0.1 >/dev/null 2>&1 &`);
    const p = await c.createPreview(ws.id, port, { ttlSeconds: 3600 });
    assert.equal(p.port, port);
    const link = new URL(p.url);
    assert.ok(link.hostname.endsWith(".localhost"), p.url);
    // a browser resolves *.localhost itself; here, ask the engine for that host
    const http = await import("node:http");
    const engine = new URL(endpoint);
    const get = () => new Promise((resolve, reject) => {
      http.get({ host: engine.hostname, port: engine.port, path: "/index.html",
        headers: { Host: link.host, Cookie: `cairn_preview=${link.searchParams.get("cairn_preview")}` } }, (res) => {
        let body = "";
        res.on("data", (d) => { body += d; });
        res.on("end", () => resolve([res.statusCode, body]));
      }).on("error", reject);
    });
    let got;
    for (let i = 0; i < 50; i++) {
      got = await get();
      if (got[0] !== 502) break; // the server may still be starting
      await new Promise((r) => setTimeout(r, 200));
    }
    assert.deepEqual(got, [200, "hello from the workspace"]);
  });
});

describe("keys and secrets", () => {
  test("an own key sees only its own workspaces; a read key changes nothing", async (t) => {
    if (!token) return t.skip("API keys need an engine started with --token");
    const c = client();
    const ownA = await c.createKey("js-agent-a", { own: true }).catch((e) => e);
    if (ownA instanceof cairn.Forbidden || ownA instanceof cairn.Unauthorized) return t.skip("needs the operator's token");
    if (ownA instanceof Error) throw ownA;
    assert.ok(ownA.token);
    const a = new cairn.Client({ endpoint, token: ownA.token });
    const ownB = await c.createKey("js-agent-b", { own: true });
    const b = new cairn.Client({ endpoint, token: ownB.token });
    const reader = new cairn.Client({ endpoint, token: (await c.createKey("js-reader", { scope: "read" })).token });

    const wa = await a.createWorkspace({ name: "js-mine" });
    made.push(wa.id);
    assert.equal(wa.owner, ownA.id);
    await assert.rejects(b.workspace(wa.id), cairn.NotFound);
    await assert.rejects(reader.exec(wa.id, "true"), cairn.Forbidden);
    assert.ok((await c.keys()).some((k) => k.id === ownA.id && !k.token));
    await c.revokeKey(ownA.id);
    await assert.rejects(a.workspaces(), cairn.Unauthorized);
  });

  test("secrets are listed by name and hosts, never values", async (t) => {
    const c = client();
    const set = await c.setSecret("JS_TEST_TOKEN", "s3cr3t-value", ["api.example.com"]).catch((e) => e);
    if (set instanceof cairn.Forbidden || set instanceof cairn.UnsupportedByRuntime || set instanceof cairn.InvalidArgument) return t.skip(String(set));
    if (set instanceof Error) throw set;
    const listed = await c.secrets();
    assert.ok(listed.some((s) => s.name === "JS_TEST_TOKEN" && s.hosts[0] === "api.example.com"));
    assert.ok(!JSON.stringify(listed).includes("s3cr3t-value"));
    await c.deleteSecret("JS_TEST_TOKEN");
  });
});

describe("retries", () => {
  // a fetch standing in for the engine: answers are scripted
  function scripted(answers) {
    const calls = [];
    const f = async (url, init) => {
      calls.push({ url, ...init });
      const a = answers.shift();
      if (a instanceof Error) throw a;
      return new Response(a.body ?? "{}", { status: a.status ?? 200, headers: a.headers ?? {} });
    };
    return { f, calls };
  }

  test("a busy engine (429) is retried, honouring Retry-After", async () => {
    const busy = { status: 429, body: JSON.stringify({ error: { code: "too_many_requests", message: "busy" } }), headers: { "Retry-After": "0" } };
    const { f, calls } = scripted([busy, busy, { body: JSON.stringify({ workspaces: [] }) }]);
    const c = new cairn.Client({ endpoint: "http://engine", fetch: f });
    assert.deepEqual(await c.workspaces(), []);
    assert.equal(calls.length, 3);
  });

  test("a create keeps its idempotency key across retries", async () => {
    const { f, calls } = scripted([new TypeError("fetch failed"), { body: JSON.stringify({ id: "ws_1", name: "x", state: "running" }) }]);
    const c = new cairn.Client({ endpoint: "http://engine", fetch: f });
    assert.equal((await c.createWorkspace({ name: "x" })).id, "ws_1");
    assert.equal(calls.length, 2);
    assert.ok(calls[0].headers["Idempotency-Key"]);
    assert.equal(calls[1].headers["Idempotency-Key"], calls[0].headers["Idempotency-Key"]);
  });

  test("a command is never retried after a dropped connection", async () => {
    const { f, calls } = scripted([new TypeError("fetch failed"), { body: "{}" }]);
    const c = new cairn.Client({ endpoint: "http://engine", fetch: f });
    await assert.rejects(c.exec("ws_1", "true"), cairn.ConnectionFailed);
    assert.equal(calls.length, 1);
  });

  test("errors carry the engine's code as their class", async () => {
    const { f } = scripted([{ status: 409, body: JSON.stringify({ error: { code: "conflict", message: "busy" } }), headers: { "X-Request-Id": "r1" } }]);
    const err = await new cairn.Client({ endpoint: "http://engine", fetch: f }).resume("sv_1").catch((e) => e);
    assert.ok(err instanceof cairn.Conflict);
    assert.equal(err.requestId, "r1");
    assert.equal(String(err), "cairn: conflict (409): busy [request r1]");
  });
});
