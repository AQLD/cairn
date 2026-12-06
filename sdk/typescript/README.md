# Cairn JavaScript and TypeScript SDK

A client for [Cairn](https://github.com/AQLD/cairn). Cairn gives each AI agent a private Linux workspace it can save, resume and copy. The client has no dependencies and ships its own types; it runs on Node 18 or newer, Bun and Deno.

```sh
npm install ./sdk/typescript        # from a checkout of the repository
```

```ts
import { Client, CommandFailed } from "@aqld/cairn";

const cairn = new Client(); // the engine `cairn up` started; or { endpoint, token }, CAIRN_ENDPOINT / CAIRN_TOKEN

const ws = await cairn.createWorkspace({ name: "demo", limits: { memoryMB: 1024 } });
await cairn.writeFile(ws.id, "app.py", "print('hello')");
console.log(await cairn.run(ws.id, "python3", "app.py")); // "hello\n"; throws CommandFailed on a non-zero exit

const save = await cairn.save(ws.id);                 // quick save: files
await cairn.run(ws.id, "rm app.py");
await cairn.resume(save.id);                          // app.py is back

const copies = await cairn.copy(save.id, 3);          // three independent workspaces from one save
```

## Commands

`exec` returns how a command ended, with its output as text and as the exact bytes:

```ts
const r = await cairn.exec(ws.id, ["pytest", "-q"], { cwd: "repo", env: { CI: "1" }, timeoutMs: 600_000 });
r.exitCode, r.timedOut, r.ok, r.stdout, r.stderr, r.stdoutBytes
```

A string runs with `sh -c`. Pass `onOutput` to stream output while the command runs:

```ts
await cairn.exec(ws.id, "make build", { onOutput: (stream, data) => process.stdout.write(data) });
```

Processes keep running between commands: start servers with `nohup … &`, and give a person a link to one with `createPreview(ws.id, port)`.

## Saves

```ts
await cairn.save(ws.id, { kind: "full", keepRunning: true }); // memory and running processes too; it keeps running
await cairn.diffSaves(save.id);                                // files added, modified and removed by that step
await cairn.resume(save.id);                                   // rewind
```

## Sessions

An interpreter that keeps its state between runs:

```ts
const s = await cairn.createSession(ws.id, "python");
await cairn.runCell(ws.id, s.id, "import pandas as pd; df = pd.read_csv('data.csv')");
(await cairn.runCell(ws.id, s.id, "df.describe()")).stdout;
```

## Activity

```ts
await cairn.events(ws.id, { kind: "exec", last: 20 });
for await (const ev of cairn.followEvents(ws.id)) console.log(ev.summary);
```

## Errors and retries

Every engine error is a `CairnError` with the engine's stable `code`, and a class per code: `NotFound`, `InvalidArgument`, `Conflict`, `SaveCorrupt`, `InsufficientStorage`, `TooManyRequests`, `UnsupportedByRuntime`, `Unauthorized`, `Forbidden`, `QuotaExceeded`, `InternalError`; plus `ConnectionFailed` and `CommandFailed` (from `run`). `requestId` matches the engine's log line.

Requests that are safe to repeat are retried on a dropped connection or a busy engine (429), with backoff. `createWorkspace`, `save` and `copy` send an idempotency key, reused by their retries, so a retry after a lost reply returns the original instead of a second one. Commands and session cells are never retried.

An engine on HTTPS with a private CA: start Node with `NODE_EXTRA_CA_CERTS=ca.pem`.

## Tests

```sh
node --test sdk/typescript/test/client.test.js   # builds cairnd and starts it on the host runtime, or uses CAIRN_ENDPOINT
```

The acceptance suite runs them against every runtime (scenario G10.19).
