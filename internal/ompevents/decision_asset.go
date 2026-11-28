package ompevents

// DecisionAsset is the separately versioned, byte-verified approval observer.
// It is never loaded by legacy or unmanaged launches and never changes the
// event observer or shutdown extension bytes.
const DecisionAsset = "omp-decision-observer-v1.ts"

// DecisionBytes is the exact byte content of the bundled approval observer.
// decisions_test.go verifies this constant against the versioned template.
const DecisionBytes = `// Soho native OMP approval decision observer v1.
// A separately versioned extension for managed native Core launches. It emits
// only bounded approval facts into its own private decisions.jsonl in the same
// generation as the existing observer. No provider text, tool arguments, raw
// tool call id, custom/MCP tool name, callback reason or source event is ever
// written. Soho materializes a per-launch copy by replacing the __SOHO_*
// tokens; the bundled template holds placeholders only.
import { createHash } from "node:crypto";
import { O_WRONLY, O_CREAT, O_APPEND, O_NOFOLLOW, O_NONBLOCK, O_RDONLY, O_EXCL } from "node:constants";
import { openSync, writeSync, readSync, fstatSync, closeSync, renameSync, unlinkSync } from "node:fs";

const DECISIONS = "__SOHO_DECISION_FILE__";
const MODEL_REQUEST = "__SOHO_MODEL_REQUEST_FILE__";
const MODEL_RECEIPT = "__SOHO_MODEL_RECEIPT_FILE__";
const GENERATION = "__SOHO_GENERATION__";
const TERMINAL = __SOHO_TERMINAL_EXPR__;
const MAX_FILE = 65536;
const MAX_RECORD = 512;
// One maximum record of headroom. The Go reader applies the same boundary.
const DATA_LIMIT = MAX_FILE - MAX_RECORD;

const TOOLS = ["read", "write", "edit", "bash", "grep", "glob", "web", "other"];
const EFFORTS = ["off", "minimal", "low", "medium", "high", "xhigh", "max"];
const MODEL_SELECTOR = /^[A-Za-z0-9._:-]{1,64}\/[A-Za-z0-9._:\/-]{1,128}$/;

function category(name: any): string {
  if (typeof name !== "string" || !/^[a-z][a-z0-9_]{0,31}$/.test(name)) return "";
  return TOOLS.indexOf(name) >= 0 ? name : "other";
}

function callDigest(id: any): string {
  if (typeof id !== "string" || id.length === 0 || id.length > 256) return "";
  return createHash("sha256").update(GENERATION + "\u0000" + id, "utf8").digest("hex").slice(0, 32);
}

function append(record: Record<string, unknown>): void {
  // Check the encoded byte length, not the JavaScript string length.
  const buffer = Buffer.from(JSON.stringify(record) + "\n", "utf8");
  if (!buffer.length || buffer.length > MAX_RECORD) return;
  let fd = -1;
  try {
    // O_NONBLOCK prevents a FIFO replacement from hanging the open. The
    // regular-file check below happens before any byte is written.
    fd = openSync(DECISIONS, O_WRONLY | O_CREAT | O_APPEND | O_NOFOLLOW | O_NONBLOCK, 0o600);
    const info = fstatSync(fd);
    if (!info.isFile() || info.size < 0 || info.size + buffer.length > DATA_LIMIT) return;
    // Null position keeps the append true on Darwin. One bounded write, no
    // retry loop that could stall on a zero-length write.
    const written = writeSync(fd, buffer, 0, buffer.length, null);
    if (written !== buffer.length) return;
  } catch {
    // Evidence-only: a failed append never changes worker behavior.
  } finally {
    if (fd >= 0) {
      try { closeSync(fd); } catch {}
    }
  }
}

function base(type: string, event: any, ctx: any): Record<string, unknown> | null {
  // The native callback name is tool_approval_*; the emitted fact type is
  // approval_*. Keep those namespaces distinct and compare native names.
  if (!event || "tool_" + type !== event.type) return null;
  const session = ctx && ctx.sessionManager && ctx.sessionManager.getSessionId();
  if (typeof session !== "string" || !session || session !== event.sessionId) return null;
  __SOHO_TERMINAL_GUARD__
  const tool = category(event.toolName);
  const call = callDigest(event.toolCallId);
  if (!tool || !call) return null;
  return { v: 1, type, pid: process.pid, session, terminal: TERMINAL,
    generation: GENERATION, ts: Date.now(), tool, call };
}

let modelTimer: any = null;
let modelAnswered = "";

function publishReceipt(record: Record<string, unknown>, requestId: string): boolean {
  // The nonce names a temporary file; bound it before deriving that path.
  if (typeof requestId !== "string" || !/^[0-9a-f]{32}$/.test(requestId)) return false;
  const buffer = Buffer.from(JSON.stringify(record) + "\n", "utf8");
  if (!buffer.length || buffer.length > 1024) return false;
  const tmp = MODEL_RECEIPT + ".tmp-" + requestId;
  let fd = -1;
  let created = false;
  let published = false;
  try {
    fd = openSync(tmp, O_WRONLY | O_CREAT | O_EXCL | O_NOFOLLOW, 0o600);
    created = true;
    const written = writeSync(fd, buffer, 0, buffer.length, null);
    if (written !== buffer.length) return false;
    closeSync(fd);
    fd = -1;
    renameSync(tmp, MODEL_RECEIPT);
    published = true;
    return true;
  } catch {
    return false;
  } finally {
    if (fd >= 0) { try { closeSync(fd); } catch {} }
    // Only clean our own failed temporary file; an exclusive-open collision
    // belongs to whoever created that file.
    if (created && !published) { try { unlinkSync(tmp); } catch {} }
  }
}

function readModelRequest(): any {
  let fd = -1;
  try {
    fd = openSync(MODEL_REQUEST, O_RDONLY | O_NOFOLLOW | O_NONBLOCK);
    const info = fstatSync(fd);
    if (!info.isFile() || info.size < 2 || info.size > 1024) return null;
    const buffer = Buffer.alloc(1025);
    const count = readSync(fd, buffer, 0, 1025, 0);
    if (count < 2 || count > 1024) return null;
    const raw = buffer.toString("utf8", 0, count);
    if (raw[count - 1] !== "\n") return null;
    return JSON.parse(raw);
  } catch {
    return null;
  } finally {
    if (fd >= 0) { try { closeSync(fd); } catch {} }
  }
}

function answerModel(ctx: any, api: any, token: any): void {
  if (modelTimer !== token || token.dead) return;
  __SOHO_TERMINAL_GUARD__
  const req = readModelRequest();
  if (!req || req.v !== 1 || req.generation !== GENERATION || req.terminal !== TERMINAL ||
      req.pid !== process.pid || typeof req.session !== "string" || !req.session ||
      typeof req.request_id !== "string" || !req.request_id ||
      typeof req.deadline_ms !== "number" || req.deadline_ms <= Date.now()) return;
  const session = ctx && ctx.sessionManager && ctx.sessionManager.getSessionId();
  if (session !== req.session || modelAnswered === req.request_id) return;
  let selected = "";
  try {
    const branch = ctx && ctx.sessionManager && ctx.sessionManager.getBranch && ctx.sessionManager.getBranch();
    if (Array.isArray(branch)) {
      for (let i = branch.length - 1; i >= 0; i--) {
        const row = branch[i];
        if (row && row.type === "model_change" && typeof row.model === "string" && MODEL_SELECTOR.test(row.model)) {
          selected = row.model;
          break;
        }
      }
    }
  } catch { selected = ""; }
  const base = { v: 1, generation: req.generation, terminal: req.terminal,
    session: req.session, pid: req.pid, request_id: req.request_id };
  // No valid selection is not a positive sample: leave the request for a
  // later answer instead of publishing a misleading unsupported receipt.
  if (!selected) return;
  const split = selected.indexOf("/");
  const provider = selected.slice(0, split);
  const id = selected.slice(split + 1);
  // A missing registry, a throwing or unknown find, or a malformed positive
  // ladder are all unknown: no receipt is published and reuse cannot be
  // admitted by a falsely positive unsupported sample.
  let entry: any = null;
  try {
    const registry = ctx.modelRegistry || api.modelRegistry;
    if (registry && typeof registry.find === "function") entry = registry.find(provider, id);
  } catch { return; }
  if (!entry) return;
  const thinking = entry.thinking;
  const levels: string[] = [];
  if (thinking && thinking.efforts !== undefined && thinking.efforts !== null) {
    if (!Array.isArray(thinking.efforts) || thinking.efforts.length > 7) return;
    for (const level of thinking.efforts) {
      if (typeof level !== "string" || EFFORTS.indexOf(level) < 0 || levels.indexOf(level) >= 0) return;
      levels.push(level);
    }
  }
  // Only a resolved model with no supported ladder is honestly unsupported.
  if (!levels.length) {
    if (entry.reasoning === true) return;
    if (publishReceipt({ ...base, model: selected, thinking: "unsupported", effective: null }, req.request_id)) modelAnswered = req.request_id;
    return;
  }
  let effective = "";
  try {
    const level = api.getThinkingLevel ? api.getThinkingLevel() : ctx.getThinkingLevel && ctx.getThinkingLevel();
    if (typeof level === "string" && EFFORTS.indexOf(level) >= 0 &&
        (level === "off" || levels.indexOf(level) >= 0)) effective = level;
  } catch { effective = ""; }
  // A recognized ladder without a qualified effective value stays unknown;
  // never publish reported with a null effective level.
  if (!effective) return;
  if (publishReceipt({ ...base, model: selected, thinking: "reported", effective, levels }, req.request_id)) modelAnswered = req.request_id;
}

function installModel(ctx: any, api: any): void {
  retireModel(ctx);
  if (typeof ctx.setInterval !== "function") return;
  const token = { dead: false, handle: null as any };
  modelTimer = token;
  token.handle = ctx.setInterval(() => answerModel(ctx, api, token), 30);
  if (token.dead) { try { if (typeof ctx.clearTimer === "function") ctx.clearTimer(token.handle); } catch {} }
}

function retireModel(ctx: any): void {
  if (modelTimer === null) return;
  const old = modelTimer;
  modelTimer = null;
  old.dead = true;
  try { if (ctx && typeof ctx.clearTimer === "function") ctx.clearTimer(old.handle); } catch {}
}

export default function sohoOMPDecisionObserver(api: any): void {
  const on = (name: string, type: string, extra: (event: any, record: Record<string, unknown>) => boolean) => {
    try {
      api.on(name, (event: any, ctx: any) => {
        try {
          const record = base(type, event, ctx);
          if (record && extra(event, record)) append(record);
        } catch {
          // Never publish a partial or inferred approval fact.
        }
      });
    } catch {
      // An API without this event simply yields no decision evidence.
    }
  };
  on("tool_approval_requested", "approval_requested", (event, record) => {
    const mode = event.approvalMode;
    if (mode !== "always-ask" && mode !== "write" && mode !== "yolo") return false;
    record.mode = mode;
    return true;
  });
  on("tool_approval_resolved", "approval_resolved", (event, record) => {
    if (typeof event.approved !== "boolean") return false;
    record.approved = event.approved;
    return true;
  });
  for (const name of ["session_start", "session_switch"]) {
    try {
      api.on(name, (_event: any, ctx: any) => installModel(ctx, api));
    } catch {}
  }
  try {
    api.on("session_shutdown", (_event: any, ctx: any) => { retireModel(ctx); });
  } catch {}
}
`
