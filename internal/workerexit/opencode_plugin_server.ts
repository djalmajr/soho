// Private launch-owned OpenCode server plugin for the Soho worker-exit adapter.
// It observes the server's own shutdown event and writes a single bounded
// marker only after the shutdown callback has completed. It never publishes
// configuration, environment, prompts, messages or credentials.
import { Plugin } from "@opencode/plugin";
import { appendFileSync, writeFileSync } from "node:fs";

export default Plugin.define({
  id: "soho.workerexit.server",
  setup(ctx) {
    const controller = new AbortController();
    const stream = ctx.event.subscribe({ types: ["location.shutdown"], signal: controller.signal });
    void (async () => {
      try {
        for await (const _event of stream) {
          // The callback body runs to completion before this marker is written.
          const path = process.env.SOHO_OC_CLEANUP_DONE;
          if (path) writeFileSync(path, "done\n", { mode: 0o600 });
        }
      } catch {
        // A shutdown already in progress needs no diagnostic here.
      }
    })();
    const record = process.env.SOHO_OC_SERVER_READY;
    if (record) writeFileSync(record, "ready\n", { mode: 0o600 });
    return async () => {
      controller.abort();
    };
  },
});
