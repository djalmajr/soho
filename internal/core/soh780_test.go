package core

import (
	"path/filepath"
	"strings"
	"testing"

	"github.com/djalmajr/soho/internal/jsonjs"
	"github.com/djalmajr/soho/internal/platform"
)

// SOH-780 stage b: roles --json gains the additive top-level field
// config_overrides, listing the project-layer keys of the override families
// (lanes, lane.*, role.*.model|kind|effort, effort.*, panes) that hide a
// user-layer value, each with the key, both values and the project file.
// The roles field, its values and the text table stay byte-identical.

// TestSoh780ProjectHidesUserFamilies pins the family matcher and the
// project-versus-user comparison on a hand-built config: only the five card
// families compare, only when the user layer also sets the key, in project
// file order.
func TestSoh780ProjectHidesUserFamilies(t *testing.T) {
	user := ConfigLayer{Source: "user", File: "/home/user/config", Entries: map[string]ConfigEntry{
		"lanes":                    {Value: "on", Source: "user"},
		"lane_build_model":         {Value: "user-model", Source: "user"},
		"role_scout_kind":          {Value: "codex", Source: "user"},
		"effort_grok":              {Value: "high", Source: "user"},
		"panes":                    {Value: "4", Source: "user"},
		"max_workers":              {Value: "8", Source: "user"},
		"config_override_warnings": {Value: "on", Source: "user"},
	}}
	project := ConfigLayer{Source: "project", File: "/repo/.agents/soho.conf", Entries: map[string]ConfigEntry{
		"lanes":                    {Value: "off", Source: "project"},
		"lane_build_model":         {Value: "proj-model", Source: "project"},
		"role_scout_kind":          {Value: "claude", Source: "project"},
		"effort_grok":              {Value: "low", Source: "project"},
		"panes":                    {Value: "2", Source: "project"},
		"max_workers":              {Value: "2", Source: "project"},
		"config_override_warnings": {Value: "off", Source: "project"},
		"lane_docs_roles":          {Value: "custom", Source: "project"},
		"role_scout_approvals":     {Value: "full", Source: "project"},
		"role_scout_models":        {Value: "m1", Source: "project"},
	}, OriginalKeys: []string{
		"lanes", "lane.build.model", "role.scout.kind", "effort.grok", "panes",
		"max_workers", "config_override_warnings", "lane.docs.roles",
		"role.scout.approvals", "role.scout.models",
	}}
	ctx := Config{Layers: []ConfigLayer{user, project}}

	got := ProjectHidesUser(&ctx)
	want := []ConfigOverride{
		{Key: "lanes", Project: "off", User: "on", File: "/repo/.agents/soho.conf"},
		{Key: "lane_build_model", Project: "proj-model", User: "user-model", File: "/repo/.agents/soho.conf"},
		{Key: "role_scout_kind", Project: "claude", User: "codex", File: "/repo/.agents/soho.conf"},
		{Key: "effort_grok", Project: "low", User: "high", File: "/repo/.agents/soho.conf"},
		{Key: "panes", Project: "2", User: "4", File: "/repo/.agents/soho.conf"},
	}
	if len(got) != len(want) {
		t.Fatalf("ProjectHidesUser returned %d overrides, want %d: %+v", len(got), len(want), got)
	}
	for i := range want {
		if got[i] != want[i] {
			t.Fatalf("override %d = %+v, want %+v", i, got[i], want[i])
		}
	}

	// Out-of-family keys never hide, even when both layers set them:
	// max_workers and the quiet-switch config_override_warnings are absent
	// from the result above; lane.docs.roles and role.scout.approvals/models
	// are absent because no user value hides (the family match alone is not
	// enough, and the plural role attribute is not the card's).
	for _, override := range got {
		switch override.Key {
		case "max_workers", "config_override_warnings", "lane_docs_roles", "role_scout_approvals", "role_scout_models":
			t.Fatalf("out-of-family or unhidden key %q listed", override.Key)
		}
	}

	// A config without layers hides nothing, and nil is safe.
	bare := Config{Entries: map[string]ConfigEntry{"lanes": {Value: "off", Source: "project"}}}
	if got := ProjectHidesUser(&bare); len(got) != 0 {
		t.Fatalf("a config without layers hides %d overrides, want 0", len(got))
	}
	if got := ProjectHidesUser(nil); len(got) != 0 {
		t.Fatalf("nil hides %d overrides, want 0", len(got))
	}
}

// TestSoh780RolesJSONListsHiddenOverrides is the E1 fixture: a project key
// hiding a user key is listed with both values and the project file, in
// project file order; keys outside the families and keys without a user
// value stay out.
func TestSoh780RolesJSONListsHiddenOverrides(t *testing.T) {
	env, repo := fixture(t)
	userFile := platform.UserConfigPath(platform.Current(), env)
	write(t, userFile, "lanes=on\nlane.build.model=user-model\neffort.grok=high\nrole.scout.kind=codex\npanes=4\nmax_workers=8\n")
	conf := filepath.Join(repo, ".agents", "soho.conf")
	write(t, conf, "lanes=off\nlane.build.model=proj-model\neffort.grok=low\nrole.scout.kind=claude\nmax_workers=2\nlane.docs.roles=custom\n")

	out, errOut := capture(t, func() { CmdRolesJSON(env, repo) })
	if errOut != "" {
		t.Fatalf("roles JSON stderr = %q", errOut)
	}
	parsed, err := jsonjs.Parse([]byte(out))
	if err != nil {
		t.Fatalf("roles JSON does not parse: %v\n%s", err, out)
	}
	root, ok := parsed.(*jsonjs.Object)
	if !ok {
		t.Fatalf("roles JSON root is %T, want object", parsed)
	}
	if keys := root.Keys(); len(keys) != 2 || keys[0] != "roles" || keys[1] != "config_overrides" {
		t.Fatalf("roles JSON top-level keys = %v, want [roles config_overrides]", keys)
	}
	raw, ok := root.Get("config_overrides")
	if !ok {
		t.Fatalf("roles JSON has no config_overrides key: %s", out)
	}
	arr, ok := raw.([]any)
	if !ok {
		t.Fatalf("config_overrides is %T, want array", raw)
	}
	want := []string{
		`{"key":"lanes","project":"off","user":"on","file":` + jsonjs.Stringify(conf) + `}`,
		`{"key":"lane_build_model","project":"proj-model","user":"user-model","file":` + jsonjs.Stringify(conf) + `}`,
		`{"key":"effort_grok","project":"low","user":"high","file":` + jsonjs.Stringify(conf) + `}`,
		`{"key":"role_scout_kind","project":"claude","user":"codex","file":` + jsonjs.Stringify(conf) + `}`,
	}
	if len(arr) != len(want) {
		t.Fatalf("config_overrides has %d entries, want %d:\n%s", len(arr), len(want), out)
	}
	for i, entry := range arr {
		obj, ok := entry.(*jsonjs.Object)
		if !ok {
			t.Fatalf("config_overrides[%d] is %T, want object", i, entry)
		}
		if got := jsonjs.Stringify(obj); got != want[i] {
			t.Fatalf("config_overrides[%d] = %s, want %s", i, got, want[i])
		}
	}
	// max_workers hides a user value but is outside the families; panes has
	// a user value the project does not set; lane.docs.roles hides nothing.
	for _, key := range []string{"max_workers", "panes", "lane_docs_roles"} {
		for _, entry := range arr {
			if obj, ok := entry.(*jsonjs.Object); ok {
				if v, _ := obj.Get("key"); v == key {
					t.Fatalf("key %q listed although it must stay out", key)
				}
			}
		}
	}
}

// TestSoh780RolesJSONEmptyOverridesList covers the E1 none case: with no
// user value to hide, the field is an empty list, not null and not absent.
func TestSoh780RolesJSONEmptyOverridesList(t *testing.T) {
	env, repo := fixture(t)
	assertEmpty := func(phase string) {
		t.Helper()
		out, errOut := capture(t, func() { CmdRolesJSON(env, repo) })
		if errOut != "" {
			t.Fatalf("%s: roles JSON stderr = %q", phase, errOut)
		}
		if !strings.Contains(out, `"config_overrides":[]`) {
			t.Fatalf("%s: config_overrides is not an empty list: %s", phase, out)
		}
	}

	// No user and no project configuration at all.
	assertEmpty("no config")
	// A user layer sets family keys, but the project hides nothing.
	write(t, platform.UserConfigPath(platform.Current(), env), "lanes=off\npanes=2\neffort.grok=low\n")
	assertEmpty("user only")
	// The project sets family keys the user layer never sets.
	write(t, filepath.Join(repo, ".agents", "soho.conf"), "role.scout.kind=pi\nlane.docs.roles=custom\n")
	assertEmpty("project only")
}

// TestSoh780RolesJSONKeepsRolesAndTextIdentical is the E2 proof: with the
// new field present, the roles array keeps the oracle's values, key order
// and first-role literal, the text table is untouched by the JSON run, and
// the whole output is one object with roles first and config_overrides
// second. It mirrors TestCmdRolesJSONMatchesTheTextTable through the same
// entry points and values; only the top-level key pin differs, because that
// pin predates the additive field.
func TestSoh780RolesJSONKeepsRolesAndTextIdentical(t *testing.T) {
	env, repo := fixture(t)
	conf := filepath.Join(repo, ".agents", "soho.conf")
	write(t, conf, "lane.build.roles=designer,tasker\nlane.build.kind=pi\nlane.build.model=lane-model\nlane.build.effort=xhigh\nrole.designer.model=role-model\nlane.docs.roles=custom\n")
	customFile := filepath.Join(repo, ".agents", "soho-roles", "custom.md")
	write(t, customFile, "---\nmode: edit\n---\n")

	textOut, textErr := capture(t, func() { CmdRoles(env, repo) })
	if textErr != "" {
		t.Fatalf("roles text stderr = %q", textErr)
	}
	jsonOut, jsonErr := capture(t, func() { CmdRolesJSON(env, repo) })
	if jsonErr != "" {
		t.Fatalf("roles JSON stderr = %q", jsonErr)
	}

	lines := strings.Split(strings.TrimSuffix(textOut, "\n"), "\n")
	if len(lines) < 2 || lines[0] == "" || !strings.Contains(lines[0], "ROLE") {
		t.Fatalf("roles text table incomplete: %q", textOut)
	}
	textRows := lines[1:]

	parsed, err := jsonjs.Parse([]byte(jsonOut))
	if err != nil {
		t.Fatalf("roles JSON does not parse: %v\n%s", err, jsonOut)
	}
	root, ok := parsed.(*jsonjs.Object)
	if !ok {
		t.Fatalf("roles JSON root is %T, want object", parsed)
	}
	if keys := root.Keys(); len(keys) != 2 || keys[0] != "roles" || keys[1] != "config_overrides" {
		t.Fatalf("roles JSON top-level keys = %v, want [roles config_overrides]", keys)
	}
	// The output is exactly the roles object followed by the empty override
	// list: nothing else rides along.
	skeleton := `{"roles":` + jsonjs.Stringify(mustGet(t, root, "roles")) +
		`,"config_overrides":[]}` + "\n"
	if jsonOut != skeleton {
		t.Fatalf("roles JSON output diverges from the pinned skeleton:\ngot  %s\nwant %s", jsonOut, skeleton)
	}
	roles, ok := root.Get("roles")
	if !ok {
		t.Fatalf("roles JSON has no roles key: %s", jsonOut)
	}
	arr, ok := roles.([]any)
	if !ok {
		t.Fatalf("roles JSON roles is %T, want array", roles)
	}
	if len(arr) != len(textRows) {
		t.Fatalf("roles JSON has %d roles, text table has %d rows:\n%s", len(arr), len(textRows), jsonOut)
	}

	// The oracle's first-role literal: the key order and the empty values
	// as "" of one full role object, byte for byte.
	wantFirst := `{"role":"custom","kind":"","model":"","effort":"","mode":"edit","lane":"docs","kind_from":"default","model_from":"default","effort_from":"default","file":` + jsonjs.Stringify(customFile) + `,"source":"project","approvals":"auto","approvals_from":"approvals (defaults)","kind_layer":"","model_layer":"","effort_layer":""}`
	if !strings.Contains(jsonOut, wantFirst) {
		t.Fatalf("first JSON role does not pin the key order and the empty values as \"\":\ngot  %s\nwant it to contain %s", jsonOut, wantFirst)
	}

	for i, entry := range arr {
		role, ok := entry.(*jsonjs.Object)
		if !ok {
			t.Fatalf("roles[%d] is %T, want object", i, entry)
		}
		if keys := role.Keys(); strings.Join(keys, ",") != "role,kind,model,effort,mode,lane,kind_from,model_from,effort_from,file,source,approvals,approvals_from,kind_layer,model_layer,effort_layer" {
			t.Fatalf("roles[%d] key order = %v", i, keys)
		}
		name, kind, model, effort, mode, from := rolesTextRow(t, textRows[i])
		fromFields := rolesFromRE.FindStringSubmatch(from)
		if fromFields == nil {
			t.Fatalf("roles row %d does not carry the from column: %q", i, textRows[i])
		}
		uncell := func(v string) string {
			if v == "-" {
				return ""
			}
			return v
		}
		got := func(key string) string {
			v, _ := role.Get(key)
			s, _ := v.(string)
			return s
		}
		if got("role") != name || got("kind") != uncell(kind) || got("model") != uncell(model) || got("effort") != uncell(effort) || got("mode") != uncell(mode) {
			t.Fatalf("roles[%d] diverges from the text row:\ngot   role=%q kind=%q model=%q effort=%q mode=%q\nwant role=%q kind=%q model=%q effort=%q mode=%q",
				i, got("role"), got("kind"), got("model"), got("effort"), got("mode"), name, uncell(kind), uncell(model), uncell(effort), uncell(mode))
		}
		if got("source") != fromFields[1] {
			t.Fatalf("roles[%d] source = %q, want %q", i, got("source"), fromFields[1])
		}
	}

	// The text table is untouched by the JSON mode: run it again and
	// compare byte for byte with the first capture.
	again, againErr := capture(t, func() { CmdRoles(env, repo) })
	if againErr != "" || again != textOut {
		t.Fatalf("roles text changed after the JSON run: %q vs %q", again, textOut)
	}
}

// mustGet reads one key of a parsed JSON object or fails the test.
func mustGet(t *testing.T, obj *jsonjs.Object, key string) any {
	t.Helper()
	v, ok := obj.Get(key)
	if !ok {
		t.Fatalf("roles JSON has no %s key", key)
	}
	return v
}

// Review F1 controls: the shipped defaults (panes, lanes) are never a user
// value, and a key repeated in the project file is listed once.
func TestSoh780DefaultsAndRepeatedProjectKeys(t *testing.T) {
	t.Run("defaults are not user values", func(t *testing.T) {
		env, repo := fixture(t)
		write(t, filepath.Join(repo, ".agents", "soho.conf"), "panes=2\nlanes=off\n")
		out, errOut := capture(t, func() { CmdRolesJSON(env, repo) })
		if errOut != "" || !strings.Contains(out, `"config_overrides":[]`) {
			t.Fatalf("defaults counted as user values: stderr=%q out=%s", errOut, out)
		}
	})
	t.Run("repeated project key listed once", func(t *testing.T) {
		env, repo := fixture(t)
		write(t, platform.UserConfigPath(platform.Current(), env), "panes=6\n")
		write(t, filepath.Join(repo, ".agents", "soho.conf"), "panes=2\npanes=3\n")
		out, errOut := capture(t, func() { CmdRolesJSON(env, repo) })
		if errOut != "" {
			t.Fatalf("stderr = %q", errOut)
		}
		if n := strings.Count(out, `"key":"panes"`); n != 1 {
			t.Fatalf("panes listed %d times, want 1: %s", n, out)
		}
	})
}
