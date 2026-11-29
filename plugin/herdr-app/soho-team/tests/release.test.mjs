// The Release tab: capability-gated, after Health; the read is skipped
// without release_json and a failure shows in the view instead of
// hiding the tab or crashing the panel.
import assert from "node:assert/strict";
import test from "node:test";
import { register } from "node:module";
import * as M from "../model.js";
import * as H from "./stubs/herdr.mjs";
import { fakeCx, flush } from "./stubs/context.mjs";
register("./stubs/loader.mjs", import.meta.url);
const { default: SohoPanel } = await import("../main.js");

globalThis.localStorage = {
  store: new Map(),
  getItem(key) { return this.store.has(key) ? this.store.get(key) : null; },
  setItem(key, value) { this.store.set(key, String(value)); },
  clear() { this.store.clear(); },
};

const SPACE = { id: "space-a", machine: "m1", folder: "/w/a", active: true };

const RELEASE_FACTS = {
  schema: 1,
  release: "0.4.0",
  branch: "release/0.4.0",
  last_tag: "v0.3.1",
  release_pr: { number: 42, state: "open", draft: true, url: "https://github.com/example/example/pull/42" },
  features: [
    { key: "SOH-524", title: "the release notes", checked: false, state: "merged", pr: 43 },
    { key: "SOH-525", title: "the widget", checked: true, state: "open", pr: 45 },
    { key: "#123", title: "a bare number", checked: false, state: "pending" },
  ],
  extra: [{ key: "#45", title: "plain title", pr: 45 }],
};

const ok = (payload) => ({
  code: 0,
  stdout: typeof payload === "string" ? payload : JSON.stringify(payload ?? {}),
  stderr: "",
});

function reader(overrides = {}) {
  return async (_name, args) => {
    const key = args.join(" ");
    if (key === "capabilities --json") {
      return ok(overrides.capabilities ?? { schema: 1, team_json: true, roster_workers: true, release_json: true });
    }
    if (key === "roles --json") return ok(overrides.roles ?? { roles: [] });
    if (key === "roster --json") return ok(overrides.roster ?? { agents: [] });
    if (key === "release-status --json") {
      return overrides.releaseFailure
        ? { code: 1, stdout: "", stderr: overrides.releaseFailure }
        : ok(overrides.release ?? RELEASE_FACTS);
    }
    return ok({});
  };
}

function useFolder(space, folder) {
  H.state.spaces = [space];
  H.state.focused = { space: space.id, cwd: folder };
}

async function boot(cx, options = {}) {
  H.reset();
  if (localStorage.store) localStorage.clear();
  useFolder(options.space ?? SPACE, options.folder ?? "/w/a");
  H.state.exec = options.exec ?? reader(options.reads ?? {});
  const panel = new SohoPanel();
  panel.init({}, cx);
  await flush(cx);
  panel.firstReadDone = true;
  return panel;
}

function releaseCalls() {
  return H.state.calls.filter((call) => call.name === "soho" && call.args?.[0] === "release-status");
}

function textOf(node) {
  const strings = [];
  const walk = (value) => {
    if (value == null || typeof value === "boolean") return;
    if (typeof value === "string" || typeof value === "number") { strings.push(String(value)); return; }
    const record = value.record;
    if (!record) return;
    for (const child of record.children) walk(child);
  };
  walk(node);
  return strings.join(" | ");
}

test("the Release tab is in the tab bar after Health and renders the CLI facts", async () => {
  const cx = fakeCx();
  const panel = await boot(cx, {
    reads: {
      capabilities: { schema: 1, team_json: true, health_json: true, release_json: true },
    },
  });
  const tabs = M.tabsFor(panel.caps).map((tab) => tab.id);
  assert.deepEqual(tabs, ["team", "now", "assistants", "health", "release"]);
  panel.setTab("release", cx);
  await flush(cx);
  const text = textOf(panel.render(cx));
  assert.ok(text.includes("0.4.0"), `release version missing: ${text}`);
  assert.ok(text.includes("release/0.4.0"), `branch missing: ${text}`);
  assert.ok(text.includes("#42 (open, draft)"), `release PR state missing: ${text}`);
  assert.ok(text.includes("v0.3.1"), `last tag missing: ${text}`);
  assert.ok(text.includes("SOH-524"), `feature missing: ${text}`);
  assert.ok(text.includes("merged (#43)"), `merged feature missing: ${text}`);
  assert.ok(text.includes("#45"), `extra missing: ${text}`);
  assert.equal(releaseCalls().length, 1, "release-status read runs once");
  assert.deepEqual(releaseCalls()[0].args, ["release-status", "--json"]);
});

test("without release_json no Release tab and no release read run at all", async () => {
  const cx = fakeCx();
  const panel = await boot(cx, {
    reads: {
      capabilities: { schema: 1, team_json: true, health_json: true },
    },
  });
  const tabs = M.tabsFor(panel.caps).map((tab) => tab.id);
  assert.ok(!tabs.includes("release"), `tabs include release: ${tabs}`);
  assert.equal(releaseCalls().length, 0, "the release read ran without release_json");
  panel.setTab("release", cx);
  panel.refresh(cx);
  await flush(cx);
  // A selected tab that lost its capability falls back to Team before the
  // next render
  assert.equal(panel.tab, "team");
});

test("a release read failure shows the error and keeps the tab", async () => {
  const cx = fakeCx();
  const panel = await boot(cx, {
    reads: {
      capabilities: { schema: 1, team_json: true, release_json: true },
      releaseFailure: "gh not found",
    },
  });
  panel.setTab("release", cx);
  await flush(cx);
  const text = textOf(panel.render(cx));
  assert.ok(text.includes("gh not found"), `error not shown: ${text}`);
});

test("unknown forge facts render as unknown, never as a guess", async () => {
  const cx = fakeCx();
  const panel = await boot(cx, {
    reads: {
      capabilities: { schema: 1, team_json: true, release_json: true },
      release: {
        schema: 1,
        release: "0.4.0",
        branch: "release/0.4.0",
        last_tag: "v0.3.1",
        release_pr: null,
        features: null,
        extra: null,
        features_unknown: "gh not found",
      },
    },
  });
  panel.setTab("release", cx);
  await flush(cx);
  const text = textOf(panel.render(cx));
  assert.ok(text.includes("unknown (gh not found)"), `unknown pr not shown: ${text}`);
  assert.ok(text.includes("features: unknown"), `unknown features not shown: ${text}`);
});
