package core

import (
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	"github.com/djalmajr/soho/internal/jsonjs"
	"github.com/djalmajr/soho/internal/platform"
)

func TestRoleFilesAndFrontmatter(t *testing.T) {
	// JS: "roleDirs: project dir first, $SOHO_ROLES, then the skill roles"
	// JS: "resolveRole: project role shadows the skill role"
	// JS: "fmGet: scalar, list, quoted, missing key, no frontmatter"
	// JS: "fmGet: frontmatter with CRLF lines parses like LF (decision 7)"
	// JS: "roleBody: after the closing ---, whole file without frontmatter, empty when unclosed"
	env, repo := fixture(t)
	projectRoles := filepath.Join(repo, ".agents", "soho-roles")
	write(t, filepath.Join(projectRoles, "implementer.md"), "---\r\nname: local\r\nalternatives: [one, two]\r\nmode: edit\r\n---\r\nbody\r\n")
	projectRoles, _ = filepath.EvalSymlinks(projectRoles)
	if got := RoleFile("implementer", env, repo); got != filepath.Join(projectRoles, "implementer.md") {
		t.Fatalf("project role file = %q", got)
	}
	if got := FmGet(RoleFile("implementer", env, repo), "alternatives"); got != "one two" {
		t.Fatalf("alternatives = %q", got)
	}
	frontmatterTabs := filepath.Join(t.TempDir(), "tabs.md")
	write(t, frontmatterTabs, "---\nvalue: left\t\tright\n---\n")
	if got := FmGet(frontmatterTabs, "value"); got != "left\t\tright" {
		t.Fatalf("frontmatter collapsed non-space whitespace: %q", got)
	}
	if got := RoleBody(RoleFile("implementer", env, repo)); got != "body\n" {
		t.Fatalf("role body = %q", got)
	}
	if !RoleIsEdit("implementer", env, repo) || !HistoryHasEdit("scouter, implementer", env, repo) {
		t.Fatal("edit role was not detected")
	}
	if got := RoleBody(filepath.Join(t.TempDir(), "absent")); got != "" {
		t.Fatalf("absent body = %q", got)
	}
	plain := filepath.Join(t.TempDir(), "plain.md")
	write(t, plain, "plain\nbody\n")
	if got := RoleBody(plain); got != "plain\nbody\n" {
		t.Fatalf("plain body = %q", got)
	}
	unclosed := filepath.Join(t.TempDir(), "unclosed.md")
	write(t, unclosed, "---\nname: x\nbody\n")
	if got := RoleBody(unclosed); got != "" {
		t.Fatalf("unclosed body = %q", got)
	}
	if FmGet(plain, "name") != "" {
		t.Fatal("frontmatter parsed from plain file")
	}
	if !IsReviewRole("inspector") || IsReviewRole("documenter") {
		t.Fatal("review role set differs")
	}
	if got := ResolveRole("scouter", env, repo); got == "" {
		t.Fatal("skill role did not resolve")
	}
}

func TestResolveRoleSettingsLayers(t *testing.T) {
	// JS: "roles: role.<r>.* in a config layer beats the frontmatter"
	// Lane defaults apply only where the role has no configured override.
	// A lane member keeps its configured role model across layers.
	// A different kind drops the frontmatter model.
	// JS: "roles: effort.<kind> and empty values (dashes, default sources)"
	env, repo := fixture(t)
	write(t, filepath.Join(repo, ".agents", "soho.conf"), "lane.build.roles=implementer,designer,tasker,scouter,researcher,documenter\nlane.build.kind=pi\nlane.build.model=lane-model\nlane.build.effort=medium\nrole.implementer.model=role-model\n")
	ctx := LoadConfig(env, repo)
	r := ResolveRoleSettings("implementer", &ctx, env, repo, RoleFlags{})
	if r.Lane != "build" || r.Kind != "pi" || r.KindFrom != "lane build (project)" || r.ModelSpec != "role-model" || r.Effort != "medium" || r.Approvals != "auto" {
		t.Fatalf("settings = %#v", r)
	}
	// The role model is configured at the same source rank as the lane kind;
	// it applies after the lane has no model value.
	write(t, filepath.Join(repo, ".agents", "soho.conf"), "lane.build.roles=implementer\nlane.build.kind=pi\nrole.implementer.model=role-model\n")
	ctx = LoadConfig(env, repo)
	r = ResolveRoleSettings("implementer", &ctx, env, repo, RoleFlags{})
	if r.ModelSpec != "role-model" || r.ModelFrom != "role config (project)" {
		t.Fatalf("same-layer model = %#v", r)
	}
	write(t, platform.UserConfigPath(platform.Current(), env), "role.implementer.model=lower-model\n")
	customRoles := filepath.Join(t.TempDir(), "roles")
	write(t, filepath.Join(customRoles, "implementer.md"), "---\nkind: grok\nmodel: front-model\n---\n")
	env["SOHO_ROLES"] = customRoles
	write(t, filepath.Join(repo, ".agents", "soho.conf"), "role.implementer.kind=pi\n")
	ctx = LoadConfig(env, repo)
	r = ResolveRoleSettings("implementer", &ctx, env, repo, RoleFlags{})
	if r.Kind != "pi" || r.ModelSpec != "lower-model" {
		t.Fatalf("cross-layer role model = %#v", r)
	}
	// An explicit model accompanies the explicit kind.
	r = ResolveRoleSettings("implementer", &ctx, env, repo, RoleFlags{Kind: "grok", Model: "flag-model", Effort: "high", Approvals: "full"})
	if r.Kind != "grok" || r.KindFrom != "flag" || r.ModelSpec != "flag-model" || r.Effort != "high" || r.Approvals != "full" {
		t.Fatalf("flag settings = %#v", r)
	}
}

func TestRoleTimeoutAndRolesTable(t *testing.T) {
	// JS: "roleTimeoutMs: the frontmatter timeout scaled by the effective effort, the dispatch_timeout fallback"
	env, repo := fixture(t)
	ctx := LoadConfig(env, repo)
	if got := RoleTimeoutMs("reviewer", &ctx, env, repo); got <= 0 {
		t.Fatalf("review timeout = %d", got)
	}
	var output string
	out, errOut := capture(t, func() { CmdRoles(env, repo) })
	output = out
	if errOut != "" {
		t.Fatalf("roles stderr = %q", errOut)
	}
	if !strings.Contains(output, "ROLE") || !strings.Contains(output, "scouter") || !strings.Contains(output, "file: ") {
		t.Fatalf("roles output incomplete: %s", output)
	}
	// Protects the xhigh multiplier and report-time fallback from being dropped.
	custom := filepath.Join(t.TempDir(), "roles")
	if err := os.MkdirAll(custom, 0o700); err != nil {
		t.Fatal(err)
	}
	write(t, filepath.Join(custom, "tasker.md"), "---\nkind: grok\neffort: xhigh\ntimeout: 2000\n---\n")
	env["SOHO_ROLES"] = custom
	ctx = LoadConfig(env, repo)
	if got := RoleTimeoutMs("tasker", &ctx, env, repo); got != 3000 {
		t.Fatalf("scaled timeout = %d", got)
	}
}

func TestCmdRolesUsesUTF16FilenameOrder(t *testing.T) {
	// Mutation captured: byte sorting lists the U+E000 role before the emoji role.
	env, repo := fixture(t)
	roles := filepath.Join(t.TempDir(), "roles")
	if err := os.MkdirAll(roles, 0o700); err != nil {
		t.Fatal(err)
	}
	write(t, filepath.Join(roles, "\uE000.md"), "---\n---\n")
	write(t, filepath.Join(roles, "😀.md"), "---\n---\n")
	env["SOHO_ROLES"] = roles
	// The two fixture roles belong to no lane, and with lanes enabled the
	// listing would omit them (SOH-559): the order pin runs on the flat
	// listing the legacy lanes=off mode keeps.
	env["SOHO_LANES"] = "off"
	out, errOut := capture(t, func() { CmdRoles(env, repo) })
	if errOut != "" {
		t.Fatalf("roles stderr = %q", errOut)
	}
	if strings.Index(out, "😀") < 0 || strings.Index(out, "\uE000") < 0 || strings.Index(out, "😀") > strings.Index(out, "\uE000") {
		t.Fatalf("roles output has wrong UTF-16 order: %q", out)
	}
}

func TestCmdRoleAlternativesSplitOnSpacesOnly(t *testing.T) { // Mutation captured: strings.Fields treats tabs as separators and changes JS alternatives output.
	env, repo := fixture(t)
	custom := filepath.Join(t.TempDir(), "roles")
	if err := os.MkdirAll(custom, 0o700); err != nil {
		t.Fatal(err)
	}
	write(t, filepath.Join(custom, "implementer.md"), "---\nalternatives: [one,\ttwo]\n---\n")
	env["SOHO_ROLES"] = custom
	out, stderr := capture(t, func() { CmdRole([]string{"implementer"}, env, repo) })
	if stderr != "" {
		t.Fatalf("role stderr = %q", stderr)
	}
	want := `"alternatives": [
    "one",
    "\ttwo"
  ]`
	if !strings.Contains(out, want) {
		t.Fatalf("alternatives did not match space-only parsing: %s", out)
	}
}

func TestResolveGroupRoleOverrides(t *testing.T) {
	env, repo := fixture(t)
	write(t, ConfigFileFor("user", env, repo), "role.implementer.kind=pi\nrole.implementer.effort=low\nrole.implementer.approvals=ask\nrole.designer.model=own-model\n")
	write(t, filepath.Join(repo, ".agents", "soho.conf"), "lanes=on\nlane.build.roles=implementer,designer,tester\nlane.build.kind=grok\nlane.build.model=group-model\nlane.build.effort=high\nlane.build.approvals=full\nmodel.pi.worker=pi-worker\n")
	ctx := LoadConfig(env, repo)
	for _, tc := range []struct {
		role, kind, model, effort, approvals string
	}{
		{"implementer", "pi", "pi-worker", "low", "ask"},
		{"designer", "grok", "own-model", "high", "full"},
		{"tester", "grok", "group-model", "high", "full"},
	} {
		t.Run(tc.role, func(t *testing.T) {
			got := ResolveRoleSettings(tc.role, &ctx, env, repo, RoleFlags{})
			if got.Kind != tc.kind || got.ModelSpec != tc.model || got.Effort != tc.effort || got.Approvals != tc.approvals {
				t.Fatalf("resolved %#v, want kind=%s model=%s effort=%s approvals=%s", got, tc.kind, tc.model, tc.effort, tc.approvals)
			}
		})
	}
}

func TestResolveGroupModelPairsWithEffectiveKind(t *testing.T) {
	env, repo := fixture(t)
	roles := filepath.Join(t.TempDir(), "roles")
	env["SOHO_ROLES"] = roles
	write(t, filepath.Join(roles, "implementer.md"), "---\nkind: grok\nmodel: front-model\n---\n")
	write(t, ConfigFileFor("user", env, repo), "lane.build.model=group-model\n")
	for _, tc := range []struct {
		name, groupKind, roleModel, want string
		flags                            RoleFlags
	}{
		{name: "other-kind", groupKind: "codex", want: "pi-worker"},
		{name: "same-kind", groupKind: "pi", want: "group-model"},
		{name: "empty-group-kind", want: "pi-worker"},
		{name: "role-model-with-other-kind", groupKind: "codex", roleModel: "role-model", want: "role-model"},
		{name: "kind-flag-without-model", groupKind: "pi", roleModel: "role-model", flags: RoleFlags{Kind: "pi"}, want: "pi-worker"},
		{name: "frontmatter-kind-matches", groupKind: "pi", want: "front-model"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			write(t, filepath.Join(repo, ".agents", "soho.conf"), "lanes=on\nlane.build.roles=implementer\nlane.build.kind="+tc.groupKind+"\nrole.implementer.kind=pi\nrole.implementer.model="+tc.roleModel+"\nmodel.pi.worker=pi-worker\n")
			ctx := LoadConfig(env, repo)
			caseEnv := env.Clone()
			if tc.name == "frontmatter-kind-matches" {
				caseEnv["SOHO_ROLE_IMPLEMENTER_KIND"] = "grok"
			}
			got := ResolveRoleSettings("implementer", &ctx, caseEnv, repo, tc.flags)
			if got.ModelSpec != tc.want {
				t.Fatalf("model=%q from %q, want %q (kind=%q)", got.ModelSpec, got.ModelFrom, tc.want, got.Kind)
			}
		})
	}
}

// rolesTextNames lists the ROLE column of every row of the text table (the
// column is fixed at 20 columns; the first line is the header).
func rolesTextNames(out string) []string {
	names := []string{}
	for _, line := range strings.Split(strings.TrimSuffix(out, "\n"), "\n")[1:] {
		if len(line) >= 20 {
			names = append(names, strings.TrimRight(line[:20], " "))
		}
	}
	return names
}

func TestRolesListingsOmitUnassignedRolesWhenLanesAreOn(t *testing.T) {
	// SOH-559 display slice: with lanes enabled, the human table and the JSON
	// projection list only roles whose resolution carries an effective lane.
	// The project custom role is the arbitrary unassigned role; scouter and
	// planner are unclaimed shipped roles (a custom lane replaces the
	// presets). With an explicit lanes=off the flat listing stays as it is:
	// that operating mode itself belongs to the migration slice.
	env, repo := fixture(t)
	conf := filepath.Join(repo, ".agents", "soho.conf")
	write(t, filepath.Join(repo, ".agents", "soho-roles", "custom.md"), "---\nmode: edit\n---\n")
	write(t, conf, "lanes=on\nlane.build.roles=implementer,reviewer\nlane.build.kind=pi\nlane.build.model=lane-model\n")

	textOut, textErr := capture(t, func() { CmdRoles(env, repo) })
	if textErr != "" {
		t.Fatalf("roles text stderr = %q", textErr)
	}
	if got := rolesTextNames(textOut); !reflect.DeepEqual(got, []string{"implementer", "reviewer"}) {
		t.Fatalf("lane-enabled text table lists %v, want [implementer reviewer] (custom, scouter and planner must not be listed)", got)
	}

	jsonOut, jsonErr := capture(t, func() { CmdRolesJSON(env, repo) })
	if jsonErr != "" {
		t.Fatalf("roles JSON stderr = %q", jsonErr)
	}
	parsed, err := jsonjs.Parse([]byte(jsonOut))
	if err != nil {
		t.Fatalf("roles JSON does not parse: %v\n%s", err, jsonOut)
	}
	root, ok := parsed.(*jsonjs.Object)
	if !ok {
		t.Fatalf("roles JSON root is %T, want object", parsed)
	}
	rolesValue, _ := root.Get("roles")
	entries, ok := rolesValue.([]any)
	if !ok {
		t.Fatalf("roles JSON roles is %T, want array", rolesValue)
	}
	got := make([]string, 0, len(entries))
	for _, entry := range entries {
		role, ok := entry.(*jsonjs.Object)
		if !ok {
			t.Fatalf("roles entry is %T, want object", entry)
		}
		lane, _ := role.Get("lane")
		name, _ := role.Get("role")
		if lane == "" || lane == nil {
			t.Fatalf("lane-enabled JSON lists an unassigned role: %v", name)
		}
		got = append(got, name.(string))
	}
	if !reflect.DeepEqual(got, []string{"implementer", "reviewer"}) {
		t.Fatalf("lane-enabled JSON lists %v, want [implementer reviewer]", got)
	}
	if strings.Contains(jsonOut, `"role":"custom"`) {
		t.Fatalf("arbitrary unassigned role reappeared in the JSON: %s", jsonOut)
	}

	// Control: the same fixture with lanes=off keeps the flat listing — the
	// project role leads (project dir wins), every lane is empty, and the
	// shipped roles are back.
	write(t, conf, "lanes=off\nlane.build.roles=implementer,reviewer\n")
	textOff, textOffErr := capture(t, func() { CmdRoles(env, repo) })
	if textOffErr != "" {
		t.Fatalf("lanes-off roles text stderr = %q", textOffErr)
	}
	namesOff := rolesTextNames(textOff)
	if len(namesOff) == 0 || namesOff[0] != "custom" {
		t.Fatalf("lanes-off flat listing must lead with the project role: %v", namesOff)
	}
	for _, want := range []string{"scouter", "planner", "implementer", "reviewer"} {
		if !contains(namesOff, want) {
			t.Fatalf("lanes-off flat listing lost %s: %v", want, namesOff)
		}
	}
	jsonOff, _ := capture(t, func() { CmdRolesJSON(env, repo) })
	parsedOff, err := jsonjs.Parse([]byte(jsonOff))
	if err != nil {
		t.Fatalf("lanes-off roles JSON does not parse: %v", err)
	}
	rootOff, _ := parsedOff.(*jsonjs.Object)
	rolesOffValue, _ := rootOff.Get("roles")
	entriesOff, _ := rolesOffValue.([]any)
	if len(entriesOff) != len(namesOff) {
		t.Fatalf("lanes-off JSON has %d roles, text table has %d rows", len(entriesOff), len(namesOff))
	}
	for _, entry := range entriesOff {
		role, _ := entry.(*jsonjs.Object)
		lane, _ := role.Get("lane")
		if lane != "" {
			name, _ := role.Get("role")
			t.Fatalf("lanes-off JSON must carry empty lanes: %v has %v", name, lane)
		}
	}
}
