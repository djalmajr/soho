// Private launch-owned OpenCode TUI plugin for the Soho worker-exit adapter.
// One exact request file with the launch nonce and terminal triggers the
// semantic app.exit action. No text is typed, submitted or cleared and no
// configuration or transcript content is read or written.
import { Plugin } from "@opencode/plugin/tui";
import { readFileSync, renameSync, writeFileSync } from "node:fs";

export default Plugin.define({
  id: "soho.workerexit.tui",
  setup(context) {
    const readyPath = process.env.SOHO_OC_TUI_READY;
    if (readyPath) {
      const temporary = readyPath + ".tmp-" + process.pid;
      writeFileSync(temporary, JSON.stringify({
        version: 1,
        terminal: process.env.SOHO_OC_TERMINAL || "",
        nonce: process.env.SOHO_OC_NONCE || "",
        pid: process.pid,
      }) + "\n", { mode: 0o600 });
      renameSync(temporary, readyPath);
    }
    let requested = false;
    const timer = setInterval(() => {
      try {
        if (requested) return;
        const path = process.env.SOHO_OC_REQUEST;
        const expected = process.env.SOHO_OC_NONCE;
        if (!path || !expected) return;
        const value = readFileSync(path, "utf8").trim();
        if (value !== expected) return;
        requested = true;
        Promise.resolve(context.keymap.dispatch("app.exit")).catch(() => undefined);
      } catch {
        // A missing or transient request file is not a request.
      }
    }, 60);
    return () => { clearInterval(timer); };
  },
});
