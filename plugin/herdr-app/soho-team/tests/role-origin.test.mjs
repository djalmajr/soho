// SOH-497 item 7: a role row shows "herda" when it inherits the group's
// assistant/model, otherwise its own kind/model plus the layer label that
// decided the role value. The decision is the pure roleOrigin() in model.js.
import assert from "node:assert/strict";
import test from "node:test";
import { register } from "node:module";
import * as M from "../model.js";
import * as H from "./stubs/herdr.mjs";
import { fakeCx } from "./stubs/context.mjs";
register("./stubs/loader.mjs", import.meta.url);
const V = await import("../views.js");

const T = {
  background: "#000001", raised: "#000002", foreground: "#000003", muted: "#000004",
  border: "#000005", input: "#000006", canvas: "#000007", surface: "#000008",
  dim: "#000009", accent: "#00000a", popover: "#00000b", solid: "#00000c",
  solid_foreground: "#00000d", hover: "#00000e", working: "#00000f",
  blocked: "#000010", unknown: "#000011", done: "#000012", ansi1: "#000013",
  ansi3: "#000014",
};

test("E2 roleOrigin: both from group inherits, with no layer of its own", () => {
  assert.deepEqual(
    M.roleOrigin({ kind_from: "group", model_from: "group", kind_layer: "project", model_layer: "project" }),
    { inherits: true, layer: "" });
});

test("E2 roleOrigin: a role origin with layer session is its own, layer session", () => {
  assert.deepEqual(
    M.roleOrigin({ kind_from: "role", model_from: "group", kind_layer: "session", model_layer: "project" }),
    { inherits: false, layer: "session" });
  assert.deepEqual(
    M.roleOrigin({ kind_from: "group", model_from: "role", kind_layer: "project", model_layer: "session" }),
    { inherits: false, layer: "session" });
});

test("E2 roleOrigin: the deciding layer is the role's, never the group's", () => {
  // Kind decided by the role at user; the model still comes from the group
  // at project. The shown layer must be user, not the group's project.
  assert.equal(
    M.roleOrigin({ kind_from: "role", model_from: "group", kind_layer: "user", model_layer: "project" }).layer,
    "user");
  // A role kind with no layer (an older CLI) shows none, not the group's.
  assert.equal(
    M.roleOrigin({ kind_from: "role", model_from: "group", kind_layer: "", model_layer: "project" }).layer,
    "");
});

test("F1.1 roleOrigin: group kind with fallback defaults model carries no layer", () => {
  assert.deepEqual(
    M.roleOrigin({ kind_from: "group", model_from: "model.grok.worker (defaults)", kind_layer: "project", model_layer: "defaults" }),
    { inherits: false, layer: "" });
});

test("F1.2 roleOrigin: role file kind with fallback defaults model carries no layer", () => {
  assert.deepEqual(
    M.roleOrigin({ kind_from: "role file", model_from: "model.grok.worker (defaults)", kind_layer: "", model_layer: "defaults" }),
    { inherits: false, layer: "" });
});

test("F1.3 roleOrigin: default kind with group model carries no layer", () => {
  assert.deepEqual(
    M.roleOrigin({ kind_from: "default", model_from: "group", kind_layer: "", model_layer: "project" }),
    { inherits: false, layer: "" });
});

test("F1.4 roleOrigin: role user model with fallback defaults kind keeps user layer", () => {
  assert.deepEqual(
    M.roleOrigin({ kind_from: "default", model_from: "role", kind_layer: "", model_layer: "user" }),
    { inherits: false, layer: "user" });
  assert.equal(M.roleLayerLabel(M.roleOrigin({ kind_from: "default", model_from: "role", kind_layer: "", model_layer: "user" }).layer), "usuário");
});

test("F1.5 roleOrigin: both group inherits with no layer", () => {
  assert.deepEqual(
    M.roleOrigin({ kind_from: "group", model_from: "group", kind_layer: "project", model_layer: "project" }),
    { inherits: true, layer: "" });
});

test("E2 roleOrigin: defaults and role file carry no layer", () => {
  assert.deepEqual(M.roleOrigin({ kind_from: "default", model_from: "default" }),
    { inherits: false, layer: "" });
  assert.deepEqual(M.roleOrigin({ kind_from: "role file", model_from: "role file", kind_layer: "", model_layer: "" }),
    { inherits: false, layer: "" });
  assert.deepEqual(M.roleOrigin(null), { inherits: false, layer: "" });
  assert.deepEqual(M.roleOrigin(undefined), { inherits: false, layer: "" });
});

test("E2 roleLayerLabel: project/user/session/env translate, other layers stay raw", () => {
  assert.equal(M.roleLayerLabel("project"), "projeto");
  assert.equal(M.roleLayerLabel("user"), "usuário");
  assert.equal(M.roleLayerLabel("session"), "sessão");
  assert.equal(M.roleLayerLabel("env"), "ambiente");
  assert.equal(M.roleLayerLabel("other"), "other");
  assert.equal(M.roleLayerLabel(""), "");
  assert.equal(M.roleLayerLabel(undefined), "");
});

function findRecord(root, id) {
  let found = null;
  const walk = (node) => {
    if (found || node == null) return;
    if (typeof node !== "object" && typeof node !== "function") return;
    const record = node.record;
    if (!record) return;
    if (record.ids.includes(id)) { found = record; return; }
    for (const child of record.children) walk(child);
  };
  walk(root);
  return found;
}

function stringsOf(record) {
  const out = [];
  const walk = (node) => {
    if (node == null || typeof node === "boolean") return;
    if (typeof node === "string" || typeof node === "number") { out.push(String(node)); return; }
    const rec = node.record ?? (Array.isArray(node.children) ? node : null);
    if (!rec) return;
    for (const child of rec.children) walk(child);
  };
  walk(record);
  return out;
}

function appFor(rolesList, band = "wide") {
  return {
    band, view: "grouped", tab: "team",
    sort: { column: "role", dir: "asc" },
    busy: new Set(), errors: {}, notes: {}, menuOpen: "", menuFocus: {},
    caps: M.capabilities({}),
    data: { team: { roles: rolesList }, roster: { agents: [] } },
    groups: () => M.groupRoles({ roles: rolesList }, {}),
    roleByName: (name) => rolesList.find((r) => r.role === name) ?? null,
    openEdit: () => {}, setEffort: () => {}, openMenu: () => {}, setSort: () => {},
  };
}

const inheriting = {
  role: "designer", lane: "build", kind: "pi", model: "lane-model", effort: "high", mode: "edit",
  kind_from: "group", model_from: "group", kind_layer: "project", model_layer: "project",
};
const overriding = {
  role: "implementer", lane: "build", kind: "codex", model: "sol", effort: "low", mode: "edit",
  kind_from: "role", model_from: "role", kind_layer: "session", model_layer: "session",
};

test("E3 row: an inheriting role shows herda instead of kind and model", () => {
  const app = appFor([inheriting]);
  for (const root of [V.renderGrouped(app, T, fakeCx()), V.renderList(app, T, fakeCx())]) {
    const row = findRecord(root, "role-designer");
    assert.ok(row, "the designer row rendered");
    const text = stringsOf(row).join(" | ");
    assert.match(text, /(^|\| )herda( \||$)/, `row shows herda: ${text}`);
    assert.ok(!stringsOf(row).some((s) => s.includes("lane-model")), "the group's model is not repeated");
  }
});

test("E3 row: an overriding role shows kind, model and the deciding layer label", () => {
  const app = appFor([overriding]);
  for (const root of [V.renderGrouped(app, T, fakeCx()), V.renderList(app, T, fakeCx())]) {
    const row = findRecord(root, "role-implementer");
    assert.ok(row, "the implementer row rendered");
    const text = stringsOf(row).join(" | ");
    assert.ok(text.includes("codex · sol"), `row shows its kind and model: ${text}`);
    assert.ok(text.includes("sessão"), `row shows the session layer label: ${text}`);
    assert.ok(!text.includes("projeto"), "the group's layer is not shown");
  }
});

test("E3 row: usuário and ambiente layers render, defaults render no label", () => {
  const userRole = { ...overriding, role: "tasker", kind_from: "role", kind_layer: "user", model_from: "group", model_layer: "project" };
  const envRole = { ...overriding, role: "custom", lane: "docs", kind_from: "role", kind_layer: "env", model_from: "group", model_layer: "" };
  const plainRole = { ...overriding, role: "planner", lane: "docs", kind_from: "default", kind_layer: "", model_from: "default", model_layer: "" };
  const app = appFor([userRole, envRole, plainRole]);
  const textOf = (id) => stringsOf(findRecord(V.renderList(app, T, fakeCx()), id)).join(" | ");
  assert.ok(textOf("role-tasker").includes("usuário"));
  assert.ok(textOf("role-custom").includes("ambiente"));
  const plain = textOf("role-planner");
  assert.ok(plain.includes("codex · sol"));
  assert.ok(!/projeto|usuário|sessão/.test(plain), `defaults show no layer label: ${plain}`);
});

test("E3 row: fallback model origins F1.1-F1.3 show kind and model with no layer label", () => {
  const groupFallback = { ...overriding, role: "fallbackg", kind_from: "group", model_from: "model.grok.worker (defaults)", kind_layer: "project", model_layer: "defaults" };
  const roleFileFallback = { ...overriding, role: "fallbackr", kind_from: "role file", model_from: "model.grok.worker (defaults)", kind_layer: "", model_layer: "defaults" };
  const defaultKindGroupModel = { ...overriding, role: "fallbackd", kind_from: "default", model_from: "group", kind_layer: "", model_layer: "project" };
  const app = appFor([groupFallback, roleFileFallback, defaultKindGroupModel]);
  const textOf = (id) => stringsOf(findRecord(V.renderList(app, T, fakeCx()), id)).join(" | ");
  for (const [id, label] of [["role-fallbackg", "F1.1"], ["role-fallbackr", "F1.2"], ["role-fallbackd", "F1.3"]]) {
    const text = textOf(id);
    assert.ok(text.includes("codex · sol"), `${label} row shows its kind and model: ${text}`);
    assert.ok(!/projeto|usuário|sessão|defaults/.test(text), `${label} row shows no layer label: ${text}`);
  }
});

test("E3 row: narrow grouped and narrow list keep herda and the layer label", () => {
  const app = appFor([inheriting, overriding], "narrow");
  const grouped = findRecord(V.renderGrouped(app, T, fakeCx()), "role-designer");
  assert.ok(grouped && stringsOf(grouped).join(" | ").includes("herda"));
  const listed = findRecord(V.renderList(app, T, fakeCx()), "role-implementer");
  assert.ok(listed && stringsOf(listed).join(" | ").includes("sessão"));
});
