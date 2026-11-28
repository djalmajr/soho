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
import { O_WRONLY, O_CREAT, O_APPEND, O_NOFOLLOW, O_NONBLOCK } from "node:constants";
import { openSync, writeSync, fstatSync, closeSync } from "node:fs";

const DECISIONS = "__SOHO_DECISION_FILE__";
const GENERATION = "__SOHO_GENERATION__";
const TERMINAL = __SOHO_TERMINAL_EXPR__;
const MAX_FILE = 65536;
const MAX_RECORD = 512;
// One maximum record of headroom. The Go reader applies the same boundary.
const DATA_LIMIT = MAX_FILE - MAX_RECORD;

const TOOLS = ["read", "write", "edit", "bash", "grep", "glob", "web", "other"];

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
}
`
