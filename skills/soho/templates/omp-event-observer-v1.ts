// Soho native OMP event observer v1.
// Loaded explicitly with `-e` on managed legacy Herdr launches. It publishes
// only bounded evidence: event name, pid, session, terminal, a SHA-256 of input
// text, timestamps and compaction IDs. No prompt, model response, provider
// error, secret, personal metadata or user configuration is ever written.
// Soho materializes a per-launch copy by replacing the __SOHO_*__ tokens; the
// bundled template itself carries only placeholders. Legacy launches receive
// a quoted terminal literal; native Core launches render the terminal from
// their own HC_TERMINAL_ID and refuse to emit when it is missing or invalid.
import { createHash } from "node:crypto";
import { appendFileSync } from "node:fs";

const EVENT_FILE = "__SOHO_EVENT_FILE__";
const GENERATION = "__SOHO_GENERATION__";
const TERMINAL = __SOHO_TERMINAL_EXPR__;

function digest(text: unknown): string {
  if (typeof text !== "string") return "";
  return createHash("sha256").update(text, "utf8").digest("hex");
}

export default function sohoOMPEventObserver(api: any): void {
  let lastSession = "";
  const emit = (type: string, ctx: any, extra: Record<string, unknown> = {}) => {
    try {
      // The real session comes from the hook context, not from the event
      // object. A hook without a verified nonempty session proves nothing.
      const session = ctx?.sessionManager?.getSessionId();
      if (typeof session !== "string" || !session) return;
      __SOHO_TERMINAL_GUARD__
      const pid = process.pid;
      const prev = type === "session_switch" && lastSession ? lastSession : undefined;
      lastSession = session;
      const record = {
        v: 1,
        type,
        pid,
        session,
        terminal: TERMINAL,
        generation: GENERATION,
        prev,
        ts: Date.now(),
        ...extra,
      };
      // Bounded by construction: no raw text, at most a few short fields.
      appendFileSync(EVENT_FILE, JSON.stringify(record) + "\n");
    } catch {
      // The observer must never send input or change the worker's behavior.
    }
  };

  const on = (name: string, extra: (event: any) => Record<string, unknown>) => {
    try {
      api.on(name, (event: any, ctx: any) => emit(name, ctx, extra(event)));
    } catch {
      // An API that does not expose this event simply yields no receipt.
    }
  };

  on("session_start", () => ({}));
  on("input", (e) => ({ source: e && e.source, sha256: digest(e && e.text) }));
  on("turn_start", () => ({}));
  on("turn_end", () => ({}));
  on("agent_end", () => ({}));
  on("session_switch", () => ({}));
  on("session_before_compact", () => ({}));
  on("session_compact", (e) => ({
    compaction_id: e && e.compactionEntry && e.compactionEntry.id,
    from_extension: Boolean(e && e.fromExtension),
  }));
}
