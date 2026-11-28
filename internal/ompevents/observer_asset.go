package ompevents

// ObserverBytes is the exact byte content of the bundled observer template.
// A test verifies this constant against skills/soho/templates/omp-event-observer-v1.ts.
const ObserverBytes = "// Soho native OMP event observer v1.\n// Loaded explicitly with `-e` on managed legacy Herdr launches. It publishes\n// only bounded evidence: event name, pid, session, terminal, a SHA-256 of input\n// text, timestamps and compaction IDs. No prompt, model response, provider\n// error, secret, personal metadata or user configuration is ever written.\n// Soho materializes a per-launch copy by replacing the __SOHO_*__ tokens; the\n// bundled template itself carries only placeholders. Legacy launches receive\n// a quoted terminal literal; native Core launches render the terminal from\n// their own HC_TERMINAL_ID and refuse to emit when it is missing or invalid.\nimport { createHash } from \"node:crypto\";\nimport { appendFileSync } from \"node:fs\";\n\nconst EVENT_FILE = \"__SOHO_EVENT_FILE__\";\nconst GENERATION = \"__SOHO_GENERATION__\";\nconst TERMINAL = __SOHO_TERMINAL_EXPR__;\n\nfunction digest(text: unknown): string {\n  if (typeof text !== \"string\") return \"\";\n  return createHash(\"sha256\").update(text, \"utf8\").digest(\"hex\");\n}\n\nexport default function sohoOMPEventObserver(api: any): void {\n  let lastSession = \"\";\n  const emit = (type: string, ctx: any, extra: Record<string, unknown> = {}) => {\n    try {\n      // The real session comes from the hook context, not from the event\n      // object. A hook without a verified nonempty session proves nothing.\n      const session = ctx?.sessionManager?.getSessionId();\n      if (typeof session !== \"string\" || !session) return;\n      __SOHO_TERMINAL_GUARD__\n      const pid = process.pid;\n      const prev = type === \"session_switch\" && lastSession ? lastSession : undefined;\n      lastSession = session;\n      const record = {\n        v: 1,\n        type,\n        pid,\n        session,\n        terminal: TERMINAL,\n        generation: GENERATION,\n        prev,\n        ts: Date.now(),\n        ...extra,\n      };\n      // Bounded by construction: no raw text, at most a few short fields.\n      appendFileSync(EVENT_FILE, JSON.stringify(record) + \"\\n\");\n    } catch {\n      // The observer must never send input or change the worker's behavior.\n    }\n  };\n\n  const on = (name: string, extra: (event: any) => Record<string, unknown>) => {\n    try {\n      api.on(name, (event: any, ctx: any) => emit(name, ctx, extra(event)));\n    } catch {\n      // An API that does not expose this event simply yields no receipt.\n    }\n  };\n\n  on(\"session_start\", () => ({}));\n  on(\"input\", (e) => ({ source: e && e.source, sha256: digest(e && e.text) }));\n  on(\"turn_start\", () => ({}));\n  on(\"turn_end\", () => ({}));\n  on(\"agent_end\", () => ({}));\n  on(\"session_switch\", () => ({}));\n  on(\"session_before_compact\", () => ({}));\n  on(\"session_compact\", (e) => ({\n    compaction_id: e && e.compactionEntry && e.compactionEntry.id,\n    from_extension: Boolean(e && e.fromExtension),\n  }));\n}\n"

// ShutdownBytes is the exact byte content of the bundled cooperative shutdown
// extension. A test verifies this constant against
// skills/soho/templates/omp-shutdown-v1.ts. The observer bytes above are not
// touched by this versioned companion asset.
const ShutdownBytes = `// Soho native OMP cooperative shutdown v1.
// Loaded explicitly with a second -e flag on managed native Core launches. It
// installs a short-lived polling callback on session_start and session_switch,
// so a fresh idle worker or one that changed session sees its own private
// request without any new input. It reads only the bounded, no-follow request
// this launch wrote in its own generation directory, acknowledges exactly that
// request, and invokes the OMP context shutdown directly. It never types
// input, sends an Enter, clears a composer, signals a process or submits a
// visible draft. No prompt, model response, provider error, secret, personal
// metadata or user configuration is read or written. Soho materializes a
// per-launch copy by replacing the __SOHO_*__ tokens; the bundled template
// holds placeholders only.
import { O_NOFOLLOW, O_RDONLY, O_WRONLY, O_CREAT, O_EXCL } from "node:constants";
import { openSync, readSync, fstatSync, closeSync, writeSync, renameSync, unlinkSync } from "node:fs";

const GENERATION = "__SOHO_GENERATION__";
const REQUEST = "__SOHO_REQUEST_FILE__";
const RECEIPT = "__SOHO_RECEIPT_FILE__";
const TERMINAL = __SOHO_TERMINAL_EXPR__;
const POLL_MS = 30;
const MAX_BYTES = 4096;

let active: { dead: boolean; handle: any } | null = null;
let answeredID: string | null = null;

function publish(receipt: Record<string, unknown>, requestId: string): boolean {
  let fd = -1;
  let ownTemp = false;
  const tmp = RECEIPT + ".tmp-" + requestId;
  try {
    const line = JSON.stringify(receipt) + "\n";
    if (line.length > MAX_BYTES) return false;
    fd = openSync(tmp, O_WRONLY | O_CREAT | O_EXCL, 0o600);
    ownTemp = true;
    let offset = 0;
    while (offset < line.length) {
      offset += writeSync(fd, line, offset, line.length - offset, offset);
    }
    closeSync(fd);
    fd = -1;
    renameSync(tmp, RECEIPT);
    ownTemp = false;
    return true;
  } catch {
    if (fd >= 0) {
      try { closeSync(fd); } catch {}
    }
    // Only remove a temp file this publish created. An unowned temp is left
    // untouched for its owner and can never be clobbered by this launch.
    if (ownTemp) {
      try { unlinkSync(tmp); } catch {}
    }
    return false;
  }
}

function refuse(request: any, reason: string): boolean {
  return publish({ v: 1, generation: request.generation, terminal: request.terminal,
    session: request.session, pid: request.pid, request_id: request.request_id,
    state: "refused", reason }, request.request_id);
}

// readRequest uses a no-follow descriptor and a bounded read from that
// descriptor. A symlink, a directory, a file over the limit or a replacement
// between the stat and the read is refused before any content is interpreted.
function readRequest(): any {
  let fd = -1;
  try {
    fd = openSync(REQUEST, O_RDONLY | O_NOFOLLOW);
    const info = fstatSync(fd);
    if (!info.isFile() || info.size < 2 || info.size > MAX_BYTES) return null;
    const buffer = Buffer.alloc(MAX_BYTES + 1);
    const count = readSync(fd, buffer, 0, MAX_BYTES + 1, 0);
    if (count < 2 || count > MAX_BYTES) return null;
    const raw = buffer.toString("utf8", 0, count);
    if (raw[count - 1] !== "\n") return null;
    return JSON.parse(raw);
  } catch {
    return null;
  } finally {
    if (fd >= 0) {
      try { closeSync(fd); } catch {}
    }
  }
}

function check(ctx: any, token: { dead: boolean; handle: any }): void {
  if (active !== token || token.dead) return;
  __SOHO_TERMINAL_GUARD__
  const request = readRequest();
  if (!request || request.v !== 1 || request.generation !== GENERATION ||
      request.terminal !== TERMINAL || request.pid !== process.pid ||
      typeof request.session !== "string" || !request.session ||
      typeof request.request_id !== "string" || !request.request_id ||
      typeof request.deadline_ms !== "number") {
    return;
  }
  // One request produces exactly one published decision. Expired and busy
  // refusals are remembered but do not retire the poll, so a later distinct
  // request in the same session can still be answered.
  if (answeredID === request.request_id) return;
  const session = ctx && ctx.sessionManager && ctx.sessionManager.getSessionId();
  if (session !== request.session) {
    if (refuse(request, "identity")) answeredID = request.request_id;
    retire(ctx);
    return;
  }
  if (request.deadline_ms <= Date.now()) {
    if (refuse(request, "expired")) answeredID = request.request_id;
    return;
  }
  if (typeof ctx.isIdle !== "function" || typeof ctx.hasPendingMessages !== "function" ||
      ctx.isIdle() !== true || ctx.hasPendingMessages() !== false) {
    if (refuse(request, "busy")) answeredID = request.request_id;
    return;
  }
  if (!publish({ v: 1, generation: request.generation, terminal: request.terminal,
    session: request.session, pid: request.pid, request_id: request.request_id,
    state: "accepted", reason: "" }, request.request_id)) {
    return;
  }
  answeredID = request.request_id;
  retire(ctx);
  // ctx.shutdown is the explicit operator release. Upstream OMP's
  // cancellable human quit uses a different path; this never types a command
  // or installs a before-shutdown veto.
  try {
    ctx.shutdown();
  } catch {
    // The decision was already published; this request is not answered twice.
  }
}

function retire(ctx: any): void {
  if (active === null) return;
  const old = active;
  active = null;
  // A locally bound dead flag makes a callback from a replaced session inert
  // even if the managed timer cannot be cancelled for any reason.
  old.dead = true;
  try {
    if (typeof ctx.clearTimer === "function") ctx.clearTimer(old.handle);
  } catch {
    // The dead flag above is the deterministic retirement.
  }
}

function install(ctx: any): void {
  if (typeof ctx.setInterval !== "function") return;
  retire(ctx);
  const token = { dead: false, handle: null as any };
  active = token;
  token.handle = ctx.setInterval(() => check(ctx, token), POLL_MS);
  if (token.dead) {
    try { if (typeof ctx.clearTimer === "function") ctx.clearTimer(token.handle); } catch {}
  }
}

export default function sohoOMPShutdown(api: any): void {
  for (const name of ["session_start", "session_switch"]) {
    try {
      api.on(name, (_event: any, ctx: any) => install(ctx));
    } catch {
      // An API that does not expose that lifecycle event cannot arm a poll.
    }
  }
  try {
    api.on("session_shutdown", (_event: any, ctx: any) => retire(ctx));
  } catch {
    // Shutdown already started; the timer is not needed for the exit proof.
  }
}
`
