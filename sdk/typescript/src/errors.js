// Errors thrown by the Cairn client. Every error the engine returns carries
// one of its stable codes; each code has its own class, so callers can catch
// exactly what they handle:
//
//   try { await cairn.resume(saveId) } catch (e) { if (e instanceof SaveCorrupt) … }

export class CairnError extends Error {
  /** @param {string} message @param {{status?: number, code?: string, requestId?: string}} [o] */
  constructor(message, { status = 0, code, requestId = "" } = {}) {
    super(message);
    this.name = new.target.name;
    this.message = message;
    this.status = status;
    this.code = code ?? new.target.code;
    // matches the engine's log line for this request
    this.requestId = requestId;
  }

  toString() {
    let s = `cairn: ${this.code}`;
    if (this.status) s += ` (${this.status})`;
    s += `: ${this.message}`;
    if (this.requestId) s += ` [request ${this.requestId}]`;
    return s;
  }
}
CairnError.code = "internal";

export class NotFound extends CairnError {}
NotFound.code = "not_found";
export class InvalidArgument extends CairnError {}
InvalidArgument.code = "invalid_argument";
/** The workspace or save is in a state that doesn't allow this right now. */
export class Conflict extends CairnError {}
Conflict.code = "conflict";
export class SaveCorrupt extends CairnError {}
SaveCorrupt.code = "save_corrupt";
export class InsufficientStorage extends CairnError {}
InsufficientStorage.code = "insufficient_storage";
export class TooManyRequests extends CairnError {}
TooManyRequests.code = "too_many_requests";
/** The engine's runtime can't do this (a full save on the host runtime). Never a silent partial success. */
export class UnsupportedByRuntime extends CairnError {}
UnsupportedByRuntime.code = "unsupported_by_runtime";
export class Unauthorized extends CairnError {}
Unauthorized.code = "unauthorized";
/** The API key is valid but its scope does not allow this. */
export class Forbidden extends CairnError {}
Forbidden.code = "forbidden";
/** The workspace (or the key that made it) has used its run-time quota; its work is saved. */
export class QuotaExceeded extends CairnError {}
QuotaExceeded.code = "quota_exceeded";
export class InternalError extends CairnError {}
InternalError.code = "internal";

/**
 * The engine could not be reached, or the connection dropped before an
 * answer. The request may or may not have been carried out.
 */
export class ConnectionFailed extends CairnError {}
ConnectionFailed.code = "connection_failed";

/** Thrown by run() when a command exits non-zero or times out. */
export class CommandFailed extends CairnError {
  constructor(message, result) {
    super(message);
    this.result = result;
  }
}
CommandFailed.code = "command_failed";

const byCode = Object.fromEntries(
  [NotFound, InvalidArgument, Conflict, SaveCorrupt, InsufficientStorage, TooManyRequests,
    UnsupportedByRuntime, Unauthorized, Forbidden, QuotaExceeded, InternalError].map((c) => [c.code, c]),
);

export function fromResponse(status, code, message, requestId) {
  const C = byCode[code] ?? CairnError;
  return new C(message, { status, code, requestId });
}
