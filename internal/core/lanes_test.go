package core

import (
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/djalmajr/soho/internal/platform"
	"github.com/djalmajr/soho/internal/testutil"
	"github.com/djalmajr/soho/internal/testutil/fakecli"
)

func TestLanePresetsCapacityAndNames(t *testing.T) {
	// Explicit roles replace the built-in groups, including for environment-supplied groups.
	env, repo := fixture(t)
	ctx := LoadConfig(env, repo)
	write(t, filepath.Join(repo, ".agents", "soho.conf"), "lane.ops.roles=implementer tasker\nlane.ops.panes=3\n")
	ctx = LoadConfig(env, repo)
	if LaneOfRole(&ctx, "tasker", env) != "ops" || LaneOfRole(&ctx, "scouter", env) != "" || LaneCapacity(&ctx, "ops", env) != 3 {
		t.Fatal("custom lane did not replace preset or apply capacity")
	}
	env["SOHO_LANE_B_ROLES"] = "scouter"
	ctx = LoadConfig(env, repo)
	if got := LaneNames(&ctx, env); len(got) != 2 || got[0] != "b" || got[1] != "ops" {
		t.Fatalf("file/env custom lane sort = %#v", got)
	}
}

func TestPresetTwoLaneCapacity(t *testing.T) {
	// SOH-559: the preset has no on-demand lane: the planner is the calling
	// orchestrator. Always-open capacity equals max_workers at panes=4.
	env, repo := fixture(t)
	ctx := LoadConfig(env, repo)
	if names := strings.Join(LaneNames(&ctx, env), ","); names != "build,review" {
		t.Errorf("preset lanes = %s, want build,review", names)
	}
	if got := AlwaysOpenLaneCapacitySum(&ctx, env); got != 4 {
		t.Errorf("always-open capacity = %d, want 4", got)
	}
	if got := MaxWorkers(&ctx, env); got != "4" {
		t.Errorf("max_workers = %s, want 4", got)
	}
}

func TestLaneNamesRequireNonOverlappingRoleSuffix(t *testing.T) {
	// Mutation captured: prefix/suffix matching without a middle lane name suppresses preset lanes.
	env, repo := fixture(t)
	write(t, filepath.Join(repo, ".agents", "soho.conf"), "lane.roles=x\n")
	ctx := LoadConfig(env, repo)
	if got := LaneNames(&ctx, env); strings.Join(got, ",") != "build,review" {
		t.Fatalf("overlapping file key lanes=%v", got)
	}
	env["SOHO_LANE_ROLES"] = "x"
	ctx = LoadConfig(env, repo)
	if got := LaneNames(&ctx, env); strings.Join(got, ",") != "build,review" {
		t.Fatalf("overlapping env key lanes=%v", got)
	}
	write(t, filepath.Join(repo, ".agents", "soho.conf"), "lane.build.roles=x\n")
	delete(env, "SOHO_LANE_ROLES")
	ctx = LoadConfig(env, repo)
	if got := LaneNames(&ctx, env); strings.Join(got, ",") != "build" {
		t.Fatalf("valid file lane=%v", got)
	}
	env["SOHO_LANE_BUILD_ROLES"] = "x"
	ctx = LoadConfig(env, repo)
	if got := LaneNames(&ctx, env); strings.Join(got, ",") != "build" {
		t.Fatalf("valid env lane=%v", got)
	}
}

func TestLaneLayerRulesAndSpecs(t *testing.T) {
	// Migration can pass a layer cutoff explicitly. Plain lane reads use the configured value.
	// JS: "setupLaneSpec: valid specs and every rejection (code 2)"

	env, repo := fixture(t)
	write(t, filepath.Join(repo, ".agents", "soho.conf"), "lane.ops.roles=implementer\nlane.ops.kind=pi\nlane.ops.model=project-model\n")
	ctx := LoadConfig(env, repo)
	rank := SpawnKindLayer(&ctx, "implementer", "ops", false, env)
	if rank != 2 || LaneAttr(&ctx, "ops", "model", nil, env) != "project-model" {
		t.Fatalf("lane layer = %d model=%q", rank, LaneAttr(&ctx, "ops", "model", nil, env))
	}
	user := platform.UserConfigPath(platform.Current(), env)
	write(t, user, "lane.ops.model=user-model\n")
	write(t, filepath.Join(repo, ".agents", "soho.conf"), "lane.ops.roles=implementer\nlane.ops.kind=pi\n")
	ctx = LoadConfig(env, repo)
	if LaneAttr(&ctx, "ops", "model", nil, env) != "user-model" || LaneAttr(&ctx, "ops", "model", &rank, env) != "" {
		t.Fatal("the configured model and ranked migration read disagree with their contracts")
	}
	rank = SpawnKindLayer(&ctx, "implementer", "ops", true, env)
	if rank != 5 || LaneAttr(&ctx, "ops", "model", &rank, env) != "" {
		t.Fatal("legacy rank calculation or ranked read changed")
	}
	for _, spec := range []string{"review=claude:model:high", "docs=pi::xhigh", "ops=grok:model::"} {
		got, err := SetupLaneSpec(spec)
		if err != nil || got.Name == "" || got.Kind == "" {
			t.Fatalf("SetupLaneSpec(%q) = %#v, %v", spec, got, err)
		}
	}
	for _, spec := range []string{"build", "Build=codex", "build=", "build=nope", "build=codex:m:huge", "build=codex:g#x", "build=codex:m:f:extra"} {
		if _, err := SetupLaneSpec(spec); err == nil {
			t.Errorf("SetupLaneSpec(%q) accepted invalid value", spec)
		}
	}
}

func TestLaneFileMigrationAndSignatures(t *testing.T) {
	// JS: "applyLaneFile: a preset file drops the roles, the old lanes and the derived keys"
	// JS: "applyLaneFile: lane.read.<attr> moves to lane.review.<attr>, an existing one wins"
	// JS: "applyLaneFile: a custom file keeps its lanes and aligns max_workers to the capacities"
	// JS: "applyLaneFile: any other lane outside the preset is removed, comments stay"
	// JS: "applyLaneFile: the old presets are treated as preset files (not custom)"
	// Mutation captured: a preset reconfiguration must stop freezing lane roles, while custom lanes retain roles and capacity.
	env, repo := fixture(t)
	file := filepath.Join(repo, ".agents", "soho.conf")
	write(t, file, "# keep\npanes=4\nlane.build.roles=implementer,designer,tasker,scouter,researcher,documenter,tester\nlane.critical.roles=critical-implementer\nlane.review.roles=reviewer,security-reviewer,ui-reviewer,inspector,validator\nlane.read.kind=codex\nlane.explore.model=gpt\nmax_workers=8\nsplit_max_panes=9\n")
	lines := ApplyLaneFile(file, "3", env, repo)
	raw, _ := os.ReadFile(file)
	text := string(raw)
	if FileLaneCount(file) != 0 || FileLaneSignature(file) != "" || !containsString(lines, "set panes=3") || containsText(text, "lane.build.roles=") || !containsText(text, "lane.review.kind=codex") || containsText(text, "max_workers=") || !containsText(text, "# keep") {
		t.Fatalf("preset migration failed: lines=%v file=%s", lines, text)
	}
	write(t, file, "lane.ops.roles=implementer,tasker\nlane.ops.panes=2\n")
	// A custom lane of two workers: the caller's tab holds the caller plus the team (1 + 2).
	lines = ApplyLaneFile(file, "4", env, repo)
	raw, _ = os.ReadFile(file)
	text = string(raw)
	if FileLaneCount(file) != 1 || !containsText(text, "lane.ops.roles=implementer,tasker") || !containsText(text, "max_workers=2") || !containsText(text, "split_max_panes=3") || !containsString(lines, "set max_workers=2") || !containsString(lines, "set split_max_panes=3") {
		t.Fatalf("custom migration failed: lines=%v file=%s", lines, text)
	}
}

func TestLegacyPresetSignaturesMigrate(t *testing.T) {
	// DJA-686 round 2: a file that carries exactly one of the preset shapes an
	// earlier soho version wrote is a preset file, not a custom one: setup
	// drops its lane roles (keeping the lane kind/model lines), writes panes,
	// and the current preset gives critical-implementer a slot. A file with
	// genuinely different roles stays custom with the warning.
	for _, tc := range []struct {
		name, panes, file string
		keep              []string
	}{
		{name: "a: strict old roles", panes: "3", file: "pane_mode=strict\npanes=3\nlane.build.roles=implementer,designer,tasker,scouter,researcher,documenter\nlane.review.roles=reviewer,security-reviewer,ui-reviewer,inspector\nlane.build.kind=grok\nlane.review.kind=codex\n", keep: []string{"lane.build.kind=grok", "lane.review.kind=codex"}},
		{name: "a: strict old roles, panes 4", panes: "4", file: "pane_mode=strict\npanes=4\nlane.build.roles=implementer,designer,tasker,scouter,researcher,documenter\nlane.review.roles=reviewer,security-reviewer,ui-reviewer,inspector\n"},
		{name: "b: strict two-panel shape", panes: "3", file: "pane_mode=strict\npanes=2\nlane.build.roles=implementer,designer,tasker,scouter,researcher,documenter\nlane.build.kind=grok\n", keep: []string{"lane.build.kind=grok"}},
		{name: "c: flex old roles", panes: "3", file: "pane_mode=flex\npanes=3\nlane.build.roles=implementer,designer,tasker,scouter,researcher\nlane.review.roles=reviewer,security-reviewer,ui-reviewer,inspector\nlane.docs.roles=documenter\nlane.build.kind=grok\nlane.review.kind=codex\n", keep: []string{"lane.build.kind=grok", "lane.review.kind=codex"}},
		{name: "d: the pre-critical preset (old fixture)", panes: "3", file: "panes=4\nlane.build.roles=implementer,designer,tasker,scouter,researcher,documenter,tester\nlane.review.roles=reviewer,security-reviewer,ui-reviewer,inspector,validator\nlane.read.kind=codex\n", keep: []string{"lane.review.kind=codex"}},
		{name: "e: flex pre-critical roles", panes: "3", file: "pane_mode=flex\npanes=4\nlane.build.roles=implementer,designer,tasker,scouter,researcher,tester\nlane.review.roles=reviewer,security-reviewer,ui-reviewer,inspector,validator\nlane.docs.roles=documenter\nlane.build.kind=grok\nlane.review.kind=codex\n", keep: []string{"lane.build.kind=grok", "lane.review.kind=codex"}},
		{name: "a: strict old roles with a lane capacity", panes: "3", file: "pane_mode=strict\npanes=3\nlane.build.roles=implementer,designer,tasker,scouter,researcher,documenter\nlane.review.roles=reviewer,security-reviewer,ui-reviewer,inspector\nlane.build.panes=2\n", keep: []string{"lane.build.panes=2"}},
		{name: "predecessor: full three-lane preset", panes: "3", file: "pane_mode=strict\npanes=4\nlane.builders.roles=implementer,critical-implementer,designer,tasker,tester,scouter,researcher,documenter\nlane.reviewers.roles=reviewer,security-reviewer,ui-reviewer,inspector,validator\nlane.planners.roles=planner,sub-orchestrator,job-orchestrator\nlane.reviewers.kind=codex\nlane.planners.kind=claude\n", keep: []string{"lane.review.kind=codex"}},
		{name: "predecessor: panes=2 strict without reviewers", panes: "4", file: "pane_mode=strict\npanes=2\nlane.builders.roles=implementer,critical-implementer,designer,tasker,tester,scouter,researcher,documenter\nlane.planners.roles=planner,sub-orchestrator,job-orchestrator\nlane.builders.kind=grok\n", keep: []string{"lane.build.kind=grok"}},
		{name: "predecessor: flex three-lane preset", panes: "4", file: "pane_mode=flex\npanes=4\nlane.builders.roles=implementer,critical-implementer,designer,tasker,tester,scouter,researcher,documenter\nlane.reviewers.roles=reviewer,security-reviewer,ui-reviewer,inspector,validator\nlane.planners.roles=planner,sub-orchestrator,job-orchestrator\n", keep: []string{}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			env, repo := fixture(t)
			file := filepath.Join(repo, ".agents", "soho.conf")
			write(t, file, tc.file)
			oldErr := platform.Stderr
			var buf strings.Builder
			platform.Stderr = &buf
			lines := ApplyLaneFile(file, tc.panes, env, repo)
			platform.Stderr = oldErr
			if strings.Contains(buf.String(), "custom") {
				t.Fatalf("legacy preset was treated as custom: %q", buf.String())
			}
			raw, err := os.ReadFile(file)
			if err != nil {
				t.Fatal(err)
			}
			text := string(raw)
			if FileLaneSignature(file) != "" || FileLaneCount(file) != 0 {
				t.Fatalf("lane roles were not dropped: file=%s", text)
			}
			for _, k := range tc.keep {
				if !containsText(text, k) {
					t.Fatalf("%s was not kept: file=%s", k, text)
				}
			}
			if !containsString(lines, "set panes="+tc.panes) {
				t.Fatalf("panes was not written: lines=%v", lines)
			}
			ctx := LoadConfig(env, repo)
			if got := LaneCapacity(&ctx, "build", env); got == 0 {
				t.Fatalf("critical-implementer has no slot after the migration: capacity=%d file=%s", got, text)
			}
		})
	}
	t.Run("genuinely different roles stay custom with the warning", func(t *testing.T) {
		env, repo := fixture(t)
		file := filepath.Join(repo, ".agents", "soho.conf")
		write(t, file, "pane_mode=strict\npanes=3\nlane.build.roles=implementer,designer,tasker,scouter,researcher,documenter\nlane.review.roles=reviewer,security-reviewer,ui-reviewer,inspector,qa\n")
		oldErr := platform.Stderr
		var buf strings.Builder
		platform.Stderr = &buf
		lines := ApplyLaneFile(file, "3", env, repo)
		platform.Stderr = oldErr
		if !strings.Contains(buf.String(), "custom") {
			t.Fatalf("the custom warning is missing: %q lines=%v", buf.String(), lines)
		}
		raw, _ := os.ReadFile(file)
		if !containsText(string(raw), "lane.review.roles=reviewer,security-reviewer,ui-reviewer,inspector,qa") {
			t.Fatalf("the custom roles were not kept: %s", raw)
		}
	})
	t.Run("a partly customized predecessor stays custom with the warning", func(t *testing.T) {
		// One extra reviewer role on top of the predecessor shape is a
		// customization: the repair must not treat it as stock.
		env, repo := fixture(t)
		file := filepath.Join(repo, ".agents", "soho.conf")
		write(t, file, "pane_mode=strict\npanes=4\nlane.builders.roles=implementer,critical-implementer,designer,tasker,tester,scouter,researcher,documenter\nlane.reviewers.roles=reviewer,security-reviewer,ui-reviewer,inspector,validator,sentry\nlane.planners.roles=planner,sub-orchestrator,job-orchestrator\n")
		oldErr := platform.Stderr
		var buf strings.Builder
		platform.Stderr = &buf
		lines := ApplyLaneFile(file, "4", env, repo)
		platform.Stderr = oldErr
		if !strings.Contains(buf.String(), "custom") {
			t.Fatalf("the custom warning is missing: %q lines=%v", buf.String(), lines)
		}
		raw, _ := os.ReadFile(file)
		if !containsText(string(raw), "lane.reviewers.roles=reviewer,security-reviewer,ui-reviewer,inspector,validator,sentry") {
			t.Fatalf("the customized reviewer roles were not kept: %s", raw)
		}
	})
}

func TestApplyLaneFileCreatesConfigWithDefaultFileMode(t *testing.T) {
	// Mutation captured: creating a missing lane config with 0600 diverges from Node's append-created file mode.
	env, repo := fixture(t)
	dest := filepath.Join(repo, "dest", "herdr-soho.conf")
	ApplyLaneFile(dest, "4", env, repo)
	got, err := os.Stat(dest)
	if err != nil {
		t.Fatal(err)
	}
	control := filepath.Join(repo, "dest", "append-mode-control")
	f, err := os.OpenFile(control, os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0o666)
	if err != nil {
		t.Fatal(err)
	}
	if err := f.Close(); err != nil {
		t.Fatal(err)
	}
	want, err := os.Stat(control)
	if err != nil || got.Mode().Perm() != want.Mode().Perm() {
		t.Fatalf("config mode=%o, append-created control mode=%o, err=%v", got.Mode().Perm(), want.Mode().Perm(), err)
	}
}

// TestApplyLaneFileGolden used these seeds and checked for leftover temp files
// independently of the historical output/file comparison.
func TestApplyLaneFileRetirementTempContract(t *testing.T) {
	seeds := []struct{ name, panes, file string }{
		{"empty", "4", ""},
		{"preset3-to-4", "4", "lane.build.roles=implementer,designer,tasker\nlane.read.roles=scouter,researcher,reviewer,security-reviewer,ui-reviewer,inspector\n"},
		{"preset4-to-3", "3", "lane.build.roles=implementer,designer,tasker\nlane.explore.roles=scouter,researcher\nlane.review.roles=reviewer,security-reviewer,ui-reviewer,inspector\n"},
		{"custom", "4", "lane.ops.roles=implementer,tasker\n"},
		{"unanimous-kind", "4", "role.implementer.kind=grok\nrole.designer.kind=grok\nrole.tasker.kind=grok\n"},
		{"divergent-kind", "4", "role.implementer.kind=grok\nrole.designer.kind=agy\n"},
		{"planner-keys", "4", "role.planner.kind=codex\nrole.planner.model=gpt-5\nrole.implementer.kind=grok\nrole.designer.kind=grok\nrole.tasker.kind=grok\n"},
		{"existing-lane-kind", "4", "lane.build.kind=codex\nrole.implementer.kind=grok\nrole.designer.kind=grok\nrole.tasker.kind=grok\n"},
		{"unanimous-model", "4", "lane.build.kind=agy\nrole.implementer.model=m1\nrole.designer.model=m1\nrole.tasker.model=m1\n"},
		{"custom-space-roles", "4", "lane.x.roles=implementer designer\nrole.implementer.kind=grok\nrole.designer.kind=grok\n"},
	}
	for _, sc := range seeds {
		t.Run(sc.name, func(t *testing.T) {
			env, repo := fixture(t)
			env["USERPROFILE"] = env.Get("HOME")
			env["TMPDIR"] = t.TempDir()
			dest := filepath.Join(filepath.Dir(repo), "dest", "herdr-soho.conf")
			if sc.file != "" {
				write(t, dest, sc.file)
			} else if err := os.MkdirAll(filepath.Dir(dest), 0o700); err != nil {
				t.Fatal(err)
			}
			ApplyLaneFile(dest, sc.panes, env, repo)
			for _, dir := range []string{filepath.Dir(dest), env.Get("TMPDIR")} {
				entries, err := os.ReadDir(dir)
				if err != nil {
					t.Fatal(err)
				}
				for _, entry := range entries {
					if strings.HasPrefix(entry.Name(), "soho-conf.") || (strings.HasPrefix(entry.Name(), ".soho.conf.") && strings.HasSuffix(entry.Name(), ".tmp")) {
						t.Fatalf("temporary file remains: %s", filepath.Join(dir, entry.Name()))
					}
				}
			}
		})
	}
}

func TestReviewLaneLocksAnEditor(t *testing.T) {
	// JS: "laneDecide: full lane (busy, --fresh candidate, locked), pending-report, reuse by name"
	// Mutation captured: removing the edit-history lock would incorrectly allow a reviewer to reuse a worker that wrote code.
	env, repo := fixture(t)
	// Hostile real user config (never the real file): the process HOME points
	// at a temp dir whose .config/soho/config disagrees with the fixture; the
	// fixture's own keys must win over anything the merge would inherit.
	hostile := t.TempDir()
	write(t, filepath.Join(hostile, ".config", "soho", "config"), "lane.review.panes=3\nlane.build.roles=implementer,critical-implementer\n")
	t.Setenv("HOME", hostile)
	t.Setenv("XDG_CONFIG_HOME", filepath.Join(hostile, ".config"))
	// SOH-559: the implementer row sits in the review lane because the review
	// lane itself lists the implementer role; its recorded column decides
	// nothing on its own.
	write(t, filepath.Join(repo, ".agents", "soho.conf"), "lane.review.roles=reviewer,implementer\n")
	bin := t.TempDir()
	_, err := fakecli.Install(t, bin, "herdr", []fakecli.Rule{{Argv: []string{"agent", "get", "worker"}, Stdout: `{"result":{"agent":{"agent_status":"idle"}}}`}})
	if err != nil {
		t.Fatal(err)
	}
	// The fixture's own keys win (HOME, XDG_CONFIG_HOME, SOHO_DIR,
	// SOHO_SKILL_DIR, HERDR_WORKSPACE_ID, PATH). PATH is handled explicitly
	// after the merge: the fixture's git-only PATH must stay, and the fake
	// binary directory goes in front so the fake herdr resolves.
	testutil.MergeEnv(env, fakecli.Env(testutil.CleanEnv(t), bin))
	env["PATH"] = bin + string(os.PathListSeparator) + env["PATH"]
	ctx := LoadConfig(env, repo)
	state := StateDir(&ctx, env, repo)
	RosterAppend(state, []string{"worker", "pane-1", "grok", "implementer", "xai", "pane-1", repo, "now", "grok-4.7", "task", "implementer", "review"})
	decision := LaneDecide(&ctx, "review", "reviewer", env, repo, true)
	if decision.Decision != "locked" || decision.Name != "worker" || decision.N != 1 || len(decision.Occupants) != 1 || decision.Occupants[0] != "worker" {
		t.Fatalf("review reuse decision = %#v", decision)
	}
}

func TestLaneOfRoleForPresetRoles(t *testing.T) {
	// SOH-559: the four worker roles sit in the two shipped lanes of every
	// preset (strict and flex, panes 2/3/4); the smallest preset still admits a
	// reviewer. The old variant and orchestrator roles belong to no preset lane.
	env, repo := fixture(t)
	for _, tc := range []struct {
		panes, mode, role, want string
	}{
		{"4", "strict", "implementer", "build"},
		{"4", "strict", "scouter", "build"},
		{"4", "strict", "reviewer", "review"},
		{"4", "strict", "inspector", "review"},
		{"4", "strict", "tester", ""},
		{"4", "strict", "validator", ""},
		{"4", "strict", "critical-implementer", ""},
		{"4", "strict", "documenter", ""},
		{"4", "strict", "researcher", ""},
		{"4", "strict", "security-reviewer", ""},
		{"4", "strict", "ui-reviewer", ""},
		{"4", "strict", "planner", ""},
		{"4", "strict", "sub-orchestrator", ""},
		{"4", "strict", "job-orchestrator", ""},
		{"3", "strict", "implementer", "build"},
		{"3", "strict", "reviewer", "review"},
		{"2", "strict", "implementer", "build"},
		{"2", "strict", "reviewer", "review"},
		{"2", "flex", "implementer", "build"},
		{"2", "flex", "reviewer", "review"},
		{"4", "flex", "inspector", "review"},
		{"3", "flex", "scouter", "build"},
	} {
		t.Run(tc.panes+"/"+tc.mode+"/"+tc.role, func(t *testing.T) {
			conf := "panes=" + tc.panes
			if tc.mode == "flex" {
				conf += "\npane_mode=flex"
			}
			write(t, filepath.Join(repo, ".agents", "soho.conf"), conf)
			ctx := LoadConfig(env, repo)
			if got := LaneOfRole(&ctx, tc.role, env); got != tc.want {
				t.Fatalf("LaneOfRole(%s) panes=%s mode=%s = %q want %q", tc.role, tc.panes, tc.mode, got, tc.want)
			}
		})
	}
}

func TestReviewLaneLocksAnEditorForTheValidator(t *testing.T) {
	// DJA-695: the validator is a review role (ReviewRolesAll), so the
	// edit-history lock refuses it on a worker that already wrote code, and a
	// worker without an edit history is a valid candidate (control).
	env, repo := fixture(t)
	// SOH-559: the review lane itself lists implementer, so its row occupies
	// that lane; the recorded column decides nothing on its own.
	write(t, filepath.Join(repo, ".agents", "soho.conf"), "lane.review.roles=reviewer,validator,implementer\n")
	bin := t.TempDir()
	_, err := fakecli.Install(t, bin, "herdr", []fakecli.Rule{
		{Argv: []string{"agent", "get", "worker"}, Stdout: `{"result":{"agent":{"agent_status":"idle"}}}`},
		{Argv: []string{"agent", "get", "fresh"}, Stdout: `{"result":{"agent":{"agent_status":"idle"}}}`},
	})
	if err != nil {
		t.Fatal(err)
	}
	// The fixture's own keys win (HOME, XDG_CONFIG_HOME, SOHO_DIR,
	// SOHO_SKILL_DIR, HERDR_WORKSPACE_ID, PATH). PATH is handled explicitly
	// after the merge: the fixture's git-only PATH must stay, and the fake
	// binary directory goes in front so the fake herdr resolves.
	testutil.MergeEnv(env, fakecli.Env(testutil.CleanEnv(t), bin))
	env["PATH"] = bin + string(os.PathListSeparator) + env["PATH"]
	ctx := LoadConfig(env, repo)
	state := StateDir(&ctx, env, repo)
	RosterAppend(state, []string{"worker", "pane-1", "grok", "implementer", "xai", "pane-1", repo, "now", "grok-4.7", "task", "implementer", "review"})
	decision := LaneDecide(&ctx, "review", "validator", env, repo, true)
	if decision.Decision != "locked" || decision.Name != "worker" || decision.N != 1 || len(decision.Occupants) != 1 || decision.Occupants[0] != "worker" {
		t.Fatalf("validator reuse decision = %#v", decision)
	}
	RosterAppend(state, []string{"fresh", "pane-2", "codex", "reviewer", "openai", "pane-2", repo, "now", "gpt-5", "task", "reviewer", "review"})
	decision = LaneDecide(&ctx, "review", "validator", env, repo, true)
	if decision.Decision != "reuse" || decision.Name != "fresh" || decision.Candidate != "fresh" {
		t.Fatalf("validator control decision = %#v", decision)
	}
}

func TestPresetGroupsMatrix(t *testing.T) {
	env, repo := fixture(t)
	for _, tc := range []struct {
		panes, mode, workers string
		builders, reviewers  int
		names                []string
	}{
		{"4", "strict", "4", 3, 1, []string{"build", "review"}},
		{"3", "strict", "3", 2, 1, []string{"build", "review"}},
		{"2", "strict", "2", 1, 1, []string{"build", "review"}},
		{"4", "flex", "5", 3, 1, []string{"build", "review"}},
		{"3", "flex", "4", 2, 1, []string{"build", "review"}},
		{"2", "flex", "3", 1, 1, []string{"build", "review"}},
	} {
		t.Run(tc.panes+"/"+tc.mode, func(t *testing.T) {
			write(t, filepath.Join(repo, ".agents", "soho.conf"), "panes="+tc.panes+"\npane_mode="+tc.mode+"\n")
			ctx := LoadConfig(env, repo)
			if got := LaneNames(&ctx, env); !slices.Equal(got, tc.names) {
				t.Fatalf("groups=%v want %v", got, tc.names)
			}
			for _, group := range []struct {
				name, roles string
				capacity    int
			}{
				{"build", "implementer,scouter", tc.builders},
				{"review", "reviewer,inspector", tc.reviewers},
				{"planners", "", 0},
				{"critical", "", 0},
				{"docs", "", 0},
			} {
				if roles, capacity := LaneRolesCSV(&ctx, group.name, env), LaneCapacity(&ctx, group.name, env); roles != group.roles || capacity != group.capacity {
					t.Errorf("%s has roles=%q capacity=%d want %q/%d", group.name, roles, capacity, group.roles, group.capacity)
				}
				for _, role := range SplitRoles(group.roles) {
					if got := LaneOfRole(&ctx, role, env); got != group.name {
						t.Errorf("role %s in %q, want %q", role, got, group.name)
					}
				}
			}
			if got := AlwaysOpenLaneCapacitySum(&ctx, env); got != tc.builders+tc.reviewers {
				t.Errorf("always-open capacity=%d want %d", got, tc.builders+tc.reviewers)
			}
			if got := MaxWorkers(&ctx, env); got != tc.workers {
				t.Errorf("MaxWorkers=%q want %q", got, tc.workers)
			}
		})
	}
}

func TestCriticalLaneFileMigrationAndKindResolution(t *testing.T) {
	// A clean preset does not create a risky-code override. Repair keeps an explicit old choice as a role setting.
	env, repo := fixture(t)
	file := filepath.Join(repo, ".agents", "soho.conf")
	clean := ApplyLaneFile(file, "4", env, repo)
	raw, err := os.ReadFile(file)
	if err != nil {
		t.Fatal(err)
	}
	if containsText(string(raw), "lane.critical") {
		t.Fatalf("clean project fix wrote the critical lane: file=%s lines=%v", raw, clean)
	}
	if !containsText(string(raw), "panes=4") || !containsText(string(raw), "reuse_workers=on") {
		t.Fatalf("fix output missing the base keys: file=%s", raw)
	}
	write(t, file, "lane.critical.kind=claude\n")
	lines := ApplyLaneFile(file, "4", env, repo)
	raw, err = os.ReadFile(file)
	if err != nil {
		t.Fatal(err)
	}
	if !containsText(string(raw), "role.critical-implementer.kind=claude") || containsText(string(raw), "lane.critical.kind") {
		t.Fatalf("user-set lane.critical.kind removed: file=%s lines=%v", raw, lines)
	}
	for _, line := range lines {
		if containsText(line, "removed lane.critical") {
			t.Fatalf("user-set lane.critical.kind reported removed: %v", lines)
		}
	}
	ctx := LoadConfig(env, repo)
	res := ResolveRoleSettings("critical-implementer", &ctx, env, repo, RoleFlags{})
	// SOH-559: the old variant keeps its role settings through the
	// compatibility window but belongs to no preset lane, so it resolves
	// without one while the explicit role pin still wins for the kind.
	if res.Lane != "" || res.Kind != "claude" || !strings.HasPrefix(res.KindFrom, "role config (") {
		t.Fatalf("resolved settings=%+v", res)
	}
}

func TestReviewLaneLocksACriticalImplementer(t *testing.T) {
	// DJA-686: a worker that edited as critical-implementer never takes a
	// review role. The skill role dir is emptied so the EditRoles word list,
	// not the role file's mode: edit, is the mechanism under test; a worker
	// without an edit history stays a valid candidate (control).
	env, repo := fixture(t)
	env["SOHO_SKILL_DIR"] = t.TempDir()
	// SOH-559: the review lane itself lists critical-implementer (a lane entry
	// keeps the retired name functional), so its row occupies that lane; the
	// recorded column decides nothing on its own.
	write(t, filepath.Join(repo, ".agents", "soho.conf"), "lane.review.roles=reviewer,critical-implementer\n")
	bin := t.TempDir()
	_, err := fakecli.Install(t, bin, "herdr", []fakecli.Rule{
		{Argv: []string{"agent", "get", "worker"}, Stdout: `{"result":{"agent":{"agent_status":"idle"}}}`},
		{Argv: []string{"agent", "get", "fresh"}, Stdout: `{"result":{"agent":{"agent_status":"idle"}}}`},
	})
	if err != nil {
		t.Fatal(err)
	}
	// The fixture's own keys win (HOME, XDG_CONFIG_HOME, SOHO_DIR,
	// SOHO_SKILL_DIR, HERDR_WORKSPACE_ID, PATH). PATH is handled explicitly
	// after the merge: the fixture's git-only PATH must stay, and the fake
	// binary directory goes in front so the fake herdr resolves.
	testutil.MergeEnv(env, fakecli.Env(testutil.CleanEnv(t), bin))
	env["PATH"] = bin + string(os.PathListSeparator) + env["PATH"]
	ctx := LoadConfig(env, repo)
	state := StateDir(&ctx, env, repo)
	RosterAppend(state, []string{"worker", "pane-1", "codex", "critical-implementer", "openai", "pane-1", repo, "now", "gpt-5", "task", "critical-implementer", "review"})
	decision := LaneDecide(&ctx, "review", "reviewer", env, repo, true)
	if decision.Decision != "locked" || decision.Name != "worker" || decision.N != 1 || len(decision.Occupants) != 1 || decision.Occupants[0] != "worker" {
		t.Fatalf("critical-implementer reuse decision = %#v", decision)
	}
	RosterAppend(state, []string{"fresh", "pane-2", "codex", "reviewer", "openai", "pane-2", repo, "now", "gpt-5", "task", "reviewer", "review"})
	decision = LaneDecide(&ctx, "review", "reviewer", env, repo, true)
	if decision.Decision != "reuse" || decision.Name != "fresh" || decision.Candidate != "fresh" {
		t.Fatalf("control decision = %#v", decision)
	}
}

func TestCustomCriticalLaneLeftInPlace(t *testing.T) {
	// DJA-686: a project with its own critical lane (lane.critical.roles, the
	// Kashes shape) stays custom: the preset never applies, the fix keeps
	// every lane.critical.* key, and the derived limits follow the file's
	// capacities, exactly as before the lane shipped in the preset.
	env, repo := fixture(t)
	file := filepath.Join(repo, ".agents", "soho.conf")
	write(t, file, "panes=4\nlane.build.roles=implementer,designer,tasker\nlane.critical.roles=critical-implementer\nlane.critical.panes=2\nlane.critical.kind=codex\nlane.critical.model=gpt-6.1-sol\nlane.critical.effort=medium\nlane.review.roles=reviewer,security-reviewer\nmax_workers=9\nsplit_max_panes=10\n")
	lines := ApplyLaneFile(file, "4", env, repo)
	raw, err := os.ReadFile(file)
	if err != nil {
		t.Fatal(err)
	}
	for _, key := range []string{"lane.critical.roles=critical-implementer", "lane.critical.panes=2", "lane.critical.kind=codex", "lane.critical.model=gpt-6.1-sol", "lane.critical.effort=medium", "max_workers=4", "split_max_panes=5"} {
		if !containsText(string(raw), key) {
			t.Fatalf("custom critical file lost %q: file=%s lines=%v", key, raw, lines)
		}
	}
	ctx := LoadConfig(env, repo)
	if got := LaneNames(&ctx, env); strings.Join(got, ",") != "build,critical,review" {
		t.Fatalf("custom lanes=%v", got)
	}
	if got := LaneOfRole(&ctx, "critical-implementer", env); got != "critical" {
		t.Fatalf("LaneOfRole(critical-implementer)=%q", got)
	}
	if got := LaneCapacity(&ctx, "critical", env); got != 2 {
		t.Fatalf("critical capacity=%d want 2", got)
	}
}

func TestProjectCriticalRoleWinsOverSkill(t *testing.T) {
	// DJA-686: a project .agents/soho-roles/critical-implementer.md wins over
	// the shipped skill role, and the project append still attaches.
	env, repo := fixture(t)
	rolesDir := filepath.Join(repo, ".agents", "soho-roles")
	project := filepath.Join(rolesDir, "critical-implementer.md")
	write(t, project, "---\nname: critical-implementer\nkind: grok\nmode: edit\n---\nProject body wins.\n")
	if got := RoleFile("critical-implementer", env, repo); got != project {
		t.Fatalf("RoleFile=%q want %q", got, project)
	}
	if got := RoleBodyFor("critical-implementer", env, repo); got != "Project body wins.\n" {
		t.Fatalf("body=%q", got)
	}
	write(t, filepath.Join(rolesDir, "critical-implementer.append.md"), "---\n---\nAppend block.\n")
	if got := RoleBodyFor("critical-implementer", env, repo); got != "Project body wins.\n\nAppend block.\n" {
		t.Fatalf("appended body=%q", got)
	}
}

func containsString(values []string, needle string) bool {
	for _, v := range values {
		if v == needle {
			return true
		}
	}
	return false
}
func containsText(value, needle string) bool { return strings.Contains(value, needle) }

func TestRosterRenameChangesOnlyTheNameColumn(t *testing.T) {
	// A4.1: the roster half of the spawn rename keeps every column after the name.
	env, repo := fixture(t)
	ctx := LoadConfig(env, repo)
	state := StateDir(&ctx, env, repo)
	row := "review-2\tw0test:p0a\tcodex\treviewer\topenai\t1\t/tmp/work\tnow\t\task\treviewer\treview\t\t"
	RosterAppend(state, strings.Split(row, "\t"))
	RosterRename(state, "review-2", "review")
	got := RosterLine(state, "review")
	if got == "" || strings.Split(got, "\t")[0] != "review" {
		t.Fatalf("renamed line missing: %q", got)
	}
	if want := "review\tw0test:p0a\tcodex\treviewer\topenai\t1\t/tmp/work\tnow\t\task\treviewer\treview\t\t"; got != want {
		t.Fatalf("roster line=%q want %q", got, want)
	}
	if RosterLine(state, "review-2") != "" {
		t.Fatalf("old name still in roster: %q", RosterLine(state, "review-2"))
	}
}

func TestMigrateLaneModelUsesLastKindAlias(t *testing.T) {
	for _, tc := range []struct {
		name, last string
		wantModel  bool
	}{
		{"overridden", "codex", false},
		{"control", "agy", true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			isolateConfigAliasTestEnv(t)
			env, cwd := fixture(t)
			file := filepath.Join(cwd, ".agents", "soho.conf")
			write(t, file, "lane.review.kind=agy\nlane_review_kind="+tc.last+"\n")
			write(t, filepath.Join(cwd, ".agents", "soho-roles", "reviewer.md"), "---\nkind: agy\nmodel: sonnet\n---\n")
			acc := &laneMigration{}
			MigrateLaneAttr(file, "review", "reviewer", "model", acc, env, cwd, "project", false, false, false)
			data, err := os.ReadFile(file)
			if err != nil {
				t.Fatal(err)
			}
			if got := strings.Contains(string(data), "lane.review.model=sonnet"); got != tc.wantModel {
				t.Fatalf("model present = %v, want %v: %s", got, tc.wantModel, data)
			}
		})
	}
}

func TestFileKeyPresentNormalizesAndParses(t *testing.T) {
	isolateConfigAliasTestEnv(t)
	_, cwd := fixture(t)
	file := filepath.Join(cwd, "config")
	write(t, file, "# lane.review.model=ignored\nlane_review_model=\n")
	if !fileKeyPresent(file, "lane.review.model") || fileKeyPresent(file, "lane.review.kind") {
		t.Fatal("presence did not follow normalized parsed keys")
	}
	write(t, file, "lane.review.model#ignored=value\n")
	if fileKeyPresent(file, "lane.review.model") {
		t.Fatal("commented assignment counted as a key")
	}
}

// R549: lane.read.<attr> moves to lane.review.<attr> as written, so the
// reload decodes the value once (quotes) and an attached comment survives.
func TestReadLaneMoveKeepsTheWinningAssignment(t *testing.T) {
	for _, tc := range []struct {
		name, file, wantLine, wantValue string
	}{
		{"quoted value", "lane.read.args=\"\"--example value\"\"\n", "lane.review.args=\"\"--example value\"\"", "\"--example value\""},
		{"attached comment", "lane.read.args=--example# preserve this comment\n", "lane.review.args=--example# preserve this comment", "--example"},
		{"last assignment wins", "lane.read.args=--old\nlane.read.args=--new # note\n", "lane.review.args=--new # note", "--new"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			isolateConfigAliasTestEnv(t)
			_, cwd := fixture(t)
			file := filepath.Join(cwd, "soho.conf")
			write(t, file, tc.file)
			lines := []string{}
			dropPresetFileExtras(file, "4", &lines, "", false)
			data, err := os.ReadFile(file)
			if err != nil {
				t.Fatal(err)
			}
			if string(data) != tc.wantLine+"\n" {
				t.Fatalf("file = %q, want %q", data, tc.wantLine+"\n")
			}
			if got := FileKeyValue(file, "lane.review.args"); got != tc.wantValue {
				t.Fatalf("reloaded value = %q, want %q", got, tc.wantValue)
			}
		})
	}
}

func TestSetupOMPLaneConfiguration(t *testing.T) {
	env, repo := fixture(t)
	for _, key := range []string{"lane.ops.kind", "role.implementer.kind"} {
		if !ConfigValueOk(key, "omp", env, repo) || ConfigValueOk(key, "omp.exe", env, repo) {
			t.Errorf("%s did not validate the canonical OMP kind", key)
		}
	}
	const model = "openai/gpt-5"
	cfg, err := SetupLaneSpec("ops=omp:" + model + ":max")
	if err != nil || cfg.Name != "ops" || cfg.Kind != "omp" || cfg.Model != model || cfg.Effort != "max" {
		t.Fatalf("OMP lane = %+v, %v", cfg, err)
	}
	if ConfigValueOk("fallback_edit", "omp "+model+" high", env, repo) {
		t.Fatal("configuration accepted OMP as an automatic fallback")
	}
}
