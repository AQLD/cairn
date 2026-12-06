// Types for the Cairn client (src/index.js).

export const VERSION: string;

/** Where `cairn up` writes how to reach the local engine, or "" outside Node. */
export function configPath(): string;

export interface ClientOptions {
  /** Engine URL. Default: CAIRN_ENDPOINT, then the config `cairn up` writes, then http://127.0.0.1:7420. */
  endpoint?: string;
  /** API token. Default: CAIRN_TOKEN (or the config's, for its own endpoint). */
  token?: string;
  /** Deadline for an answer to a request that is not a command. Default 60 000. */
  timeoutMs?: number;
  /** Retries of a request that is safe to repeat. Default 4. */
  retries?: number;
  /** A fetch to use instead of the global one. */
  fetch?: typeof fetch;
}

export interface Capabilities {
  isolation: boolean;
  fullSave: boolean;
  resourceLimits: boolean;
  diskLimits: boolean;
  networkControl: boolean;
  persistentProcesses: boolean;
  sharedTemplates: boolean;
  terminal: boolean;
  /** Preview links reach a workspace's ports (createPreview). */
  preview?: boolean;
  docker: boolean;
}

export interface Info {
  runtime: string;
  runtimeVersion: string;
  capabilities: Capabilities;
  saveFormat: number;
}

export interface Limits {
  cpus?: number;
  memoryMB?: number;
  diskMB?: number;
}

export interface MCPServer {
  name: string;
  url: string;
  /** Tools it may call; ["*"] for all. */
  tools: string[];
  /** A secret or credential its requests carry. */
  secret?: string;
}

export interface CreateWorkspaceOptions {
  name?: string;
  /** Template to start from; the engine's default when empty. */
  template?: string;
  /** Outbound network. Default off. */
  network?: boolean;
  /** Reach only these names ("pypi.org", "*.github.com") and IPv4 ranges; switches the network on. */
  egress?: string[];
  /** Secrets or the user's credentials it uses, by name; it holds placeholders, never values. */
  secrets?: string[];
  limits?: Limits;
  /** Give it what a Docker daemon needs inside it. */
  docker?: boolean;
  /** The company's user it belongs to. */
  user?: string;
  /** Your own tags, to find it again (workspaces({ labels })). */
  labels?: Record<string, string>;
  /** MCP servers it may use, and their tools. */
  mcp?: MCPServer[];
  /** How long it may run in all; at the limit it pauses with its work saved. */
  quotaRunSeconds?: number;
  idempotencyKey?: string;
}

export interface Workspace {
  id: string;
  name: string;
  /** running, stopped (full-saved), paused (woken on next use), moved, … */
  state: string;
  limits: Required<Limits>;
  network: boolean;
  egress: string[];
  secrets: string[];
  docker: boolean;
  user: string;
  labels: Record<string, string>;
  mcp: MCPServer[];
  /** The API key that made it, if any. */
  owner: string;
  quota: { runSeconds: number } | null;
  /** How long its sandbox has run. */
  runSeconds: number;
  template: string;
  sourceSave: string;
  /** The save its state comes from: last saved, resumed or copied. */
  baseSave: string;
  createdAt: Date | null;
  updatedAt: Date | null;
}

export interface Preview {
  workspace: string;
  port: number;
  /** Opens the port in a browser; whoever holds it can, until it expires. */
  url: string;
  expires: Date | null;
}

export interface ExecOptions {
  env?: Record<string, string>;
  /** Working folder inside the workspace. */
  cwd?: string;
  /** Text (or UTF-8 bytes) for the command's stdin. */
  stdin?: string | Uint8Array;
  /** Stop the command after this long; it is then marked timed out. */
  timeoutMs?: number;
  /** Stream output as the command writes it, in order. */
  onOutput?: (stream: "stdout" | "stderr", data: Uint8Array) => void;
  signal?: AbortSignal;
}

export interface ExecResult {
  exitCode: number;
  timedOut: boolean;
  /** exitCode 0 and not timed out. */
  ok: boolean;
  /** Output as text (UTF-8); with onOutput, empty (it went to the callback). */
  stdout: string;
  stderr: string;
  /** The exact bytes. */
  stdoutBytes: Uint8Array;
  stderrBytes: Uint8Array;
  stdoutTruncated: boolean;
  stderrTruncated: boolean;
  durationMs: number;
}

export interface RunResult extends ExecResult {
  /** The session ended (its process exited). */
  ended: boolean;
}

export interface Session {
  id: string;
  language: "python" | "shell" | string;
  pid: number;
  cells: number;
}

export type SaveKind = "quick" | "full";

export interface Save {
  id: string;
  workspaceId: string;
  kind: SaveKind;
  /** ready, missing, corrupt, deleted */
  state: string;
  size: number;
  createdAt: Date | null;
  deletedAt: Date | null;
  /** A deleted save can be undeleted until then. */
  purgeAfter: Date | null;
  /** Made by the engine to pause the workspace. */
  auto: boolean;
  /** A copy is in object storage. */
  uploaded: boolean;
  /** The save it came from. */
  parent: string;
  pinned: boolean;
}

export interface Change {
  path: string;
  /** added, modified or removed */
  change: string;
  /** file, dir or symlink */
  type: string;
  size: number;
}

export interface SaveDiff {
  from: string;
  to: string;
  added: number;
  modified: number;
  removed: number;
  changes: Change[];
  truncated: boolean;
}

export interface Event {
  /** Increasing: pass the last one seen as after. */
  id: number;
  workspaceId: string;
  time: Date | null;
  /** exec, file_write, save, resume, copy, pause, wake, session_*, preview_link, … */
  kind: string;
  requestId: string;
  /** Who acted: an API key's ID, or "operator". */
  key: string;
  summary: string;
  error: string;
  data: Record<string, unknown>;
}

export interface EventQuery {
  after?: number;
  limit?: number;
  last?: number;
  /** Only this kind; "session_*" for a prefix. */
  kind?: string;
}

export interface Template {
  name: string;
  size: number;
  sha256: string;
  createdAt: Date | null;
  image: string;
  imageDigest: string;
  warmup: string[];
}

export interface Secret {
  name: string;
  hosts: string[];
  createdAt: Date | null;
  updatedAt: Date | null;
}

export interface Credential {
  user: string;
  name: string;
  /** Where it is kept: k8s://, file://, vault://, aws-sm:// */
  ref: string;
  hosts: string[];
  createdAt: Date | null;
  updatedAt: Date | null;
}

export interface Key {
  id: string;
  name: string;
  scope: "read" | "write" | "admin" | string;
  own: boolean;
  user: string;
  createdAt: Date | null;
  revokedAt: Date | null;
  /** Only in the answer to createKey. */
  token: string;
  quota: { runSeconds: number } | null;
  runSeconds: number;
}

export class Client {
  constructor(options?: ClientOptions);
  timeoutMs: number;
  retries: number;
  connection(): Promise<{ endpoint: string; token: string }>;

  health(): Promise<void>;
  info(): Promise<Info>;
  metrics(): Promise<string>;

  createWorkspace(options?: CreateWorkspaceOptions): Promise<Workspace>;
  workspaces(filter?: { user?: string; labels?: Record<string, string> }): Promise<Workspace[]>;
  workspace(id: string): Promise<Workspace>;
  pause(id: string): Promise<Workspace>;
  deleteWorkspace(id: string): Promise<void>;
  setQuota(id: string, runSeconds: number): Promise<Workspace>;
  createPreview(id: string, port: number, options?: { ttlSeconds?: number }): Promise<Preview>;

  exec(id: string, command: string | string[], options?: ExecOptions): Promise<ExecResult>;
  /** stdout as text; throws CommandFailed on a non-zero exit or a timeout. */
  run(id: string, ...argv: [...string[], ExecOptions] | string[]): Promise<string>;

  createSession(id: string, language?: "python" | "shell"): Promise<Session>;
  sessions(id: string): Promise<Session[]>;
  runCell(id: string, sessionId: string, code: string, options?: { timeoutMs?: number }): Promise<RunResult>;
  deleteSession(id: string, sessionId: string): Promise<void>;

  writeFile(id: string, path: string, content: string | Uint8Array): Promise<void>;
  readFile(id: string, path: string): Promise<Uint8Array>;
  readText(id: string, path: string): Promise<string>;

  save(id: string, options?: { kind?: SaveKind; keepRunning?: boolean; idempotencyKey?: string }): Promise<Save>;
  saves(id: string): Promise<Save[]>;
  getSave(saveId: string): Promise<Save>;
  resume(saveId: string, options?: { adopt?: boolean }): Promise<Workspace>;
  copy(saveId: string, count?: number, options?: { idempotencyKey?: string }): Promise<Workspace[]>;
  deleteSave(saveId: string): Promise<void>;
  undeleteSave(saveId: string): Promise<Save>;
  diffSaves(saveId: string, options?: { fromSave?: string; limit?: number }): Promise<SaveDiff>;
  pinSave(saveId: string): Promise<Save>;
  unpinSave(saveId: string): Promise<Save>;
  verifySave(saveId: string): Promise<Save>;

  events(id: string, query?: EventQuery): Promise<Event[]>;
  followEvents(id: string, query?: Omit<EventQuery, "limit"> & { signal?: AbortSignal }): AsyncGenerator<Event, never>;
  audit(query?: EventQuery & { key?: string; since?: Date | string; until?: Date | string }): Promise<Event[]>;

  templates(): Promise<Template[]>;
  template(name: string): Promise<Template>;
  importTemplate(name: string, rootfsTar: Uint8Array): Promise<Template>;
  pullTemplate(name: string, image: string, options?: { username?: string; password?: string; insecure?: boolean }): Promise<Template>;
  deleteTemplate(name: string): Promise<void>;

  setSecret(name: string, value: string, hosts: string[]): Promise<Secret>;
  secrets(): Promise<Secret[]>;
  deleteSecret(name: string): Promise<void>;
  setCredential(user: string, name: string, ref: string, hosts: string[]): Promise<Credential>;
  credentials(user?: string): Promise<Credential[]>;
  deleteCredential(user: string, name: string): Promise<void>;
  createKey(name: string, options?: { scope?: "read" | "write" | "admin"; own?: boolean; user?: string }): Promise<Key>;
  keys(): Promise<Key[]>;
  revokeKey(id: string): Promise<void>;
}

export class CairnError extends Error {
  constructor(message: string, options?: { status?: number; code?: string; requestId?: string });
  /** The engine's stable error code. */
  code: string;
  /** The HTTP status, 0 if none. */
  status: number;
  /** Matches the engine's log line for this request. */
  requestId: string;
  static code: string;
}
export class NotFound extends CairnError {}
export class InvalidArgument extends CairnError {}
export class Conflict extends CairnError {}
export class SaveCorrupt extends CairnError {}
export class InsufficientStorage extends CairnError {}
export class TooManyRequests extends CairnError {}
export class UnsupportedByRuntime extends CairnError {}
export class Unauthorized extends CairnError {}
export class Forbidden extends CairnError {}
export class QuotaExceeded extends CairnError {}
export class InternalError extends CairnError {}
export class ConnectionFailed extends CairnError {}
export class CommandFailed extends CairnError {
  constructor(message: string, result: ExecResult);
  result: ExecResult;
}
export function fromResponse(status: number, code: string, message: string, requestId: string): CairnError;
