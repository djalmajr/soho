package cli

import (
	"encoding/json"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	"github.com/djalmajr/soho/internal/core"
	"github.com/djalmajr/soho/internal/testutil/fakecli"
)

const predecessorReview = "lane.reviewers.roles=reviewer,security-reviewer,ui-reviewer,inspector,validator\n"
const predecessorCritical = "lane.critical.roles=critical-implementer\n"
const predecessorPlanners = "lane.planners.roles=planner,sub-orchestrator,job-orchestrator\n"
const predecessorStrictTwo = "lane.builders.roles=implementer,critical-implementer,designer,tasker,tester,scouter,researcher,documenter\n"
const predecessorStrict = predecessorStrictTwo + predecessorReview + predecessorPlanners
const predecessorNoReview = predecessorStrictTwo + predecessorPlanners
const predecessorSingularBuild = "lane.build.roles=implementer,designer,tasker,scouter,researcher,documenter,tester\n"
const predecessorSingularReview = "lane.review.roles=reviewer,security-reviewer,ui-reviewer,inspector,validator\n"
const predecessorFlex = "lane.build.roles=implementer,designer,tasker,scouter,researcher,tester\n" + predecessorCritical + "lane.review.roles=reviewer,security-reviewer,ui-reviewer,inspector,validator\nlane.docs.roles=documenter\n"
const predecessorOlderStrict = "lane.build.roles=implementer,designer,tasker,scouter,researcher,documenter\n"
const predecessorOlderFlex = "lane.build.roles=implementer,designer,tasker,scouter,researcher\nlane.review.roles=reviewer,security-reviewer,ui-reviewer,inspector\nlane.docs.roles=documenter\n"

func TestDoctorRepairPredecessorAcrossModes(t *testing.T) {
	for _, source := range []struct{ name, roles, acceptedModes string }{
		{"three-lane", predecessorStrict, "strict flex"},
		{"no-review", predecessorNoReview, "strict flex"},
		{"singular-no-review", predecessorSingularBuild, "strict flex"},
		{"singular-with-critical", predecessorSingularBuild + predecessorCritical + predecessorSingularReview, "strict flex"},
		{"flex-with-critical", predecessorFlex, "strict flex"},
		{"older-strict", predecessorOlderStrict, "strict"},
		{"older-flex", predecessorOlderFlex, "flex"},
		{"custom-build-only", strings.Replace(predecessorStrict, "scouter,researcher", "researcher,scouter", 1), ""},
		{"custom-with-critical", strings.Replace(predecessorFlex, "scouter,researcher", "researcher,scouter", 1), ""},
	} {
		for _, mode := range []string{"strict", "flex"} {
			for _, panes := range []string{"2", "3", "4"} {
				t.Run(source.name+"-to-"+mode+"-"+panes, func(t *testing.T) {
					env, cwd := tm6CLIEnv(t)
					conf := filepath.Join(cwd, ".agents", "soho.conf")
					savedPanes := "2"
					if strings.Contains(source.roles, predecessorReview) {
						savedPanes = "4"
					}
					input := "panes=" + savedPanes + "\npane_mode=" + mode + "\nlane.builders.kind=pi\nlane.build.panes=3\n" + source.roles
					wantCapacity := 3
					if strings.Contains(source.roles, predecessorCritical) {
						input += "lane.critical.panes=1\n"
						wantCapacity++
					}
					tm6Write(t, conf, input)
					code, out, stderr := runIn(t, []string{"doctor", "--fix", "--panes", panes}, env, cwd)
					got := mustRead(t, conf)
					if code != 0 {
						t.Fatalf("code=%d out=%q stderr=%q", code, out, stderr)
					}
					if !strings.Contains(source.acceptedModes, mode) {
						if got != input || !strings.Contains(stderr, "left the file unchanged") {
							t.Fatalf("custom repair: conf=%q stderr=%q", got, stderr)
						}
						return
					}
					ctx := core.LoadConfig(env, cwd)
					if strings.Contains(got, "lane.builders.") || strings.Contains(got, "lane.reviewers.") ||
						strings.Contains(got, "lane.planners.") || strings.Contains(got, "lane.critical.") ||
						strings.Contains(got, "lane.docs.") || strings.Contains(got, "lane.build.roles") ||
						strings.Contains(got, "lane.review.roles") ||
						core.FileLaneSignature(conf) != "" || core.FileKeyValue(conf, "lane.build.kind") != "pi" ||
						core.LaneCapacity(&ctx, "build", env) != wantCapacity || core.PanesValue(&ctx, env) != panes || core.PaneMode(&ctx, env) != mode {
						t.Fatalf("predecessor did not migrate: conf=%q stderr=%q", got, stderr)
					}
					// SOH-559: the repaired destination is the shipped two-lane
					// preset at every pane count and mode.
					want := []string{"build", "review"}
					if lanes := core.LaneNames(&ctx, env); !reflect.DeepEqual(lanes, want) {
						t.Errorf("destination groups=%v want=%v", lanes, want)
					}
				})
			}
		}
	}
}

func TestDoctorPresetRepairAdviceUsesDefiningLayer(t *testing.T) {
	for _, tc := range []struct{ name, layer, roles, form, status, command string }{
		{"active project", "project", predecessorStrict, "panes=4\n", "still applies", "soho doctor --fix"},
		{"ignored user", "user", "", "panes=4\n", "no longer applies", "soho doctor --fix --user"},
		{"active session", "session", predecessorStrict, "panes=4\npane_mode=flex\n", "still applies", "soho doctor --fix --session"},
		{"ignored user without panes", "user", "", "", "no longer applies", "soho doctor --fix --user --panes 4"},
		{"higher preset beside custom user", "user", "lane.tools.roles=tasker\n", "panes=4\n", "", ""},
		{"custom project", "project", "lane.tools.roles=tasker\n", "panes=4\n", "", ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			env, cwd := tm6CLIEnv(t)
			project := filepath.Join(cwd, ".agents", "soho.conf")
			path := project
			switch tc.layer {
			case "user":
				path = filepath.Join(env.Get("XDG_CONFIG_HOME"), "soho", "config")
			case "session":
				path = filepath.Join(env.Get("SOHO_DIR"), "ws", "session.conf")
			}
			input := tc.form + tc.roles + "lane.builders.kind=pi\nlane.unknown.models=model\n"
			tm6Write(t, path, input)
			if tc.name == "higher preset beside custom user" {
				tm6Write(t, project, "panes=4\nlane.tools.roles=\n")
			}
			code, out, stderr := runIn(t, []string{"doctor"}, env, cwd)
			if code != 0 {
				t.Fatalf("code=%d stderr=%q", code, stderr)
			}
			var groupAdvice, orphanAdvice string
			for _, line := range strings.Split(out, "\n") {
				if strings.Contains(line, "lane.builders.kind") && strings.HasPrefix(line, "warn") {
					groupAdvice = line
				}
				if strings.Contains(line, "lane.unknown.models") {
					orphanAdvice = line
				}
			}
			if tc.command != "" {
				if !strings.Contains(groupAdvice, tc.status) || !strings.Contains(groupAdvice, "'"+tc.command+"'") {
					t.Errorf("group advice=%q want status %q and command %q", groupAdvice, tc.status, tc.command)
				}
				if !strings.Contains(orphanAdvice, "'"+tc.command+"'") {
					t.Errorf("orphan advice=%q want command %q", orphanAdvice, tc.command)
				}
				code, out, stderr = runIn(t, strings.Fields(tc.command)[1:], env, cwd)
				if got := mustRead(t, path); code != 0 || !strings.Contains(got, "lane.build.kind=pi") ||
					strings.Contains(got, "lane.builders.kind=") || strings.Contains(got, "lane.unknown.models=") {
					t.Fatalf("advertised repair: code=%d out=%q stderr=%q conf=%q", code, out, stderr, got)
				}
			} else if orphanAdvice == "" || strings.Contains(groupAdvice+orphanAdvice, "doctor --fix") {
				t.Errorf("custom advice: group=%q orphan=%q", groupAdvice, orphanAdvice)
			}
		})
	}
}

func TestDoctorRepairPreservesBuilderAssistantSettings(t *testing.T) {
	for _, tc := range []struct {
		name, input, user, wantKind, wantModel string
	}{
		{"designer only", "role.designer.kind=grok\nrole.documenter.kind=grok\n", "", "", ""},
		{"critical model only", "role.designer.kind=grok\nrole.critical-implementer.model=sol\nrole.documenter.kind=grok\n", "", "", ""},
		{"explicit critical kind", "role.designer.kind=grok\nrole.critical-implementer.kind=codex\nrole.critical-implementer.model=sol\nrole.documenter.kind=grok\n", "", "", ""},
		{"inheriting documenter", "role.designer.kind=grok\nrole.critical-implementer.kind=grok\n", "", "", ""},
		{"model alone would spread", "lane.build.kind=codex\nrole.designer.model=chosen\n", "", "codex", ""},
		{"removing a pin would enable rotation", "lane.build.kind=codex\nlane.build.models=sol|gpt-5,second\nrole.designer.model=sol|gpt-5\n", "", "codex", ""},
		{"removing a pin would expose lower kind", "role.designer.kind=grok\nrole.critical-implementer.kind=codex\nrole.documenter.kind=codex\n", "role.designer.kind=codex\n", "", ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			env, cwd := tm6CLIEnv(t)
			conf := filepath.Join(cwd, ".agents", "soho.conf")
			tm6Write(t, conf, "panes=4\n"+tc.input)
			if tc.user != "" {
				tm6Write(t, filepath.Join(env.Get("XDG_CONFIG_HOME"), "soho", "config"), tc.user)
			}
			type settings struct{ kind, model, effort, rotation string }
			snapshot := func() map[string]settings {
				ctx := core.LoadConfig(env, cwd)
				values := map[string]settings{}
				for _, role := range []string{"implementer", "critical-implementer", "designer", "tasker", "tester", "scouter", "researcher", "documenter"} {
					rs := core.ResolveRoleSettings(role, &ctx, env, cwd, core.RoleFlags{})
					values[role] = settings{rs.Kind, rs.ModelSpec, rs.Effort, strings.Join(rs.LaneModels, ",")}
				}
				return values
			}
			before := snapshot()
			code, out, stderr := runIn(t, []string{"doctor", "--fix"}, env, cwd)
			if code != 0 {
				t.Fatalf("code=%d out=%q stderr=%q", code, out, stderr)
			}
			for role, got := range snapshot() {
				if got != before[role] {
					t.Errorf("%s assistant settings changed: before=%+v after=%+v", role, before[role], got)
				}
			}
			if kind, model := core.FileKeyValue(conf, "lane.build.kind"), core.FileKeyValue(conf, "lane.build.model"); kind != tc.wantKind || model != tc.wantModel {
				t.Errorf("builder defaults after repair: kind=%q model=%q; want kind=%q model=%q; conf=%q", kind, model, tc.wantKind, tc.wantModel, mustRead(t, conf))
			}
		})
	}
}

func TestDoctorRepairPromotesExplicitBuilderKinds(t *testing.T) {
	// Mutation captured: refusing every kind promotion leaves the two explicit role pins in place.
	env, cwd := tm6CLIEnv(t)
	conf := filepath.Join(cwd, ".agents", "soho.conf")
	tm6Write(t, conf, "panes=4\nrole.implementer.kind=grok\nrole.scouter.kind=grok\n")
	code, out, stderr := runIn(t, []string{"doctor", "--fix"}, env, cwd)
	if code != 0 || !strings.Contains(out, "set lane.build.kind=grok\n") {
		t.Fatalf("code=%d out=%q stderr=%q", code, out, stderr)
	}
	if core.FileKeyValue(conf, "lane.build.kind") != "grok" ||
		core.FileKeyValue(conf, "role.implementer.kind") != "" ||
		core.FileKeyValue(conf, "role.scouter.kind") != "" {
		t.Fatalf("repair did not replace the explicit role pins with the lane choice: %q", mustRead(t, conf))
	}
}

func TestDoctorMissingPaneAdviceUsesProjectTarget(t *testing.T) {
	custom := strings.Replace(predecessorStrictTwo, "tasker,tester", "tester,tasker", 1)
	for _, tc := range []struct {
		name, project, overlay string
		eligible               bool
	}{
		{"custom project masked by session preset", custom, predecessorStrict, false},
		{"blank project roles masked by session preset", "lane.build.roles=\n", predecessorStrict, false},
		{"custom project visible", custom, "", false},
		{"preset project under session preset", predecessorNoReview, predecessorStrict, true},
		{"preset project under custom session", predecessorNoReview, custom, true},
		{"no project file", "", predecessorStrict, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			env, cwd := tm6CLIEnv(t)
			project := filepath.Join(cwd, ".agents", "soho.conf")
			session := filepath.Join(env.Get("SOHO_DIR"), "ws", "session.conf")
			if tc.project != "" {
				tm6Write(t, project, tc.project)
			}
			for _, line := range strings.Split(strings.TrimSpace(tc.overlay), "\n") {
				if key, value, ok := strings.Cut(line, "="); ok {
					if code, out, stderr := runIn(t, []string{"session", "set", key, value}, env, cwd); code != 0 {
						t.Fatalf("session set: exit=%d stdout=%q stderr=%q", code, out, stderr)
					}
				}
			}
			code, out, stderr := runIn(t, []string{"doctor"}, env, cwd)
			if code != 0 || !strings.Contains(out, "panes is not set in the project or user file (default 4)") {
				t.Fatalf("missing informational line: exit=%d stdout=%q stderr=%q", code, out, stderr)
			}
			for _, line := range strings.Split(out, "\n") {
				if strings.Contains(line, "panes is not set in the project or user file") {
					if got := strings.Contains(line, "doctor --fix --panes <n>"); got != tc.eligible {
						t.Errorf("project repair advice=%t want=%t line=%q", got, tc.eligible, line)
					}
					t.Log(line)
				}
			}
			if tc.overlay != "" && mustRead(t, session) != tc.overlay {
				t.Fatalf("session set bytes: %q want %q", mustRead(t, session), tc.overlay)
			}
			code, out, stderr = runIn(t, []string{"doctor", "--fix", "--panes", "4"}, env, cwd)
			got := mustRead(t, project)
			if code != 0 || (tc.eligible && (core.FileKeyValue(project, "panes") != "4" || core.FileLaneSignature(project) != "")) ||
				(!tc.eligible && (got != tc.project || !strings.Contains(stderr, "left the file unchanged"))) {
				t.Fatalf("project repair: exit=%d stdout=%q stderr=%q conf=%q", code, out, stderr, got)
			}
			if tc.overlay != "" && mustRead(t, session) != tc.overlay {
				t.Fatal("project repair changed the session file")
			}
		})
	}
}

func TestDoctorRepairKeepsBuilderNativeArgv(t *testing.T) {
	const groupArgs = "lane.build.args=--reasoning-effort low\n"
	const roleArgs = "role.implementer.args=--reasoning-effort high\n"
	const explicitKind = "lane.build.kind=grok\n"
	const modelList = "grok-4.7,grok-4.7-build-fast"
	for _, tc := range []struct {
		name, target, user, project, session, wantNative string
		envKey, envValue, sessionKey, sessionValue       string
		wantModel, wantModelChoice, wantStoredModel      string
		wantLegacyDesignerModel                          string
		wantGroupKind                                    bool
	}{
		{name: "dormant in project", target: "project", project: groupArgs},
		{name: "migrated predecessor args", target: "project", project: "lane.build.args=--reasoning-effort low\n"},
		{name: "dormant in user", target: "project", user: groupArgs},
		{name: "dormant in higher project", target: "user", project: groupArgs},
		{name: "dormant in higher session", target: "project", session: groupArgs},
		{name: "dormant in session target", target: "session", session: groupArgs},
		{name: "dormant environment args", target: "project", envKey: "SOHO_LANE_BUILD_ARGS", envValue: "--reasoning-effort low"},
		{name: "blank session override", target: "session", project: groupArgs, session: "lane.build.args=\n", wantGroupKind: true},
		{name: "scoped role args", target: "project", project: groupArgs, session: roleArgs, wantNative: "high"},
		{name: "explicit group kind", target: "project", project: groupArgs + explicitKind, wantNative: "low", wantGroupKind: true},
		{name: "no group args", target: "project", wantGroupKind: true},
		{name: "dormant session scalar model", target: "project", sessionKey: "lane.build.model", sessionValue: "grok-4.7"},
		{name: "dormant session model rotation", target: "project", sessionKey: "lane.build.models", sessionValue: modelList},
		{name: "dormant project rotation during user repair", target: "user", project: "lane.build.models=" + modelList + "\n"},
		{name: "dormant environment model rotation", target: "project", envKey: "SOHO_LANE_BUILD_MODELS", envValue: modelList},
		{name: "dormant environment scalar model", target: "project", envKey: "SOHO_LANE_BUILD_MODEL", envValue: "grok-4.7"},
		{name: "active session rotation with explicit kind", target: "project", project: explicitKind, sessionKey: "lane.build.models", sessionValue: modelList,
			wantModel: "grok-4.7", wantModelChoice: "list", wantGroupKind: true},
		{name: "blank session model rotation", target: "project", session: "lane.build.models=\n", wantGroupKind: true},
		{name: "environment scalar during explicit kind repair", target: "project", project: explicitKind + "role.scouter.model=grok\n",
			envKey: "SOHO_LANE_BUILD_MODEL", envValue: "grok-4.7", wantModel: "grok-4.7", wantModelChoice: "lane", wantStoredModel: "grok", wantGroupKind: true},
		{name: "retired role model stays scoped", target: "project", project: explicitKind + "role.designer.model=designer-model\n",
			wantLegacyDesignerModel: "designer-model", wantGroupKind: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			env, cwd := tm6CLIEnv(t)
			bin := t.TempDir()
			env["PATH"], env["SOHO_FAKECLI_CONFIG"] = bin, bin
			// Re-executed fake CLIs do not need the detector's exit delay.
			env["GORACE"] = fakecli.RaceOptions(env.List())
			env["HERDR_ENV"], env["HERDR_PANE_ID"] = "1", "p1"
			env["SOHO_CALLER_CHECK"], env["SOHO_TRUST_CWD"] = "off", "off"
			env["SOHO_NO_UPDATE_CHECK"], env["SOHO_WAIT_POLL_MS"] = "1", "1"
			if tc.envKey != "" {
				env[tc.envKey] = tc.envValue
			}
			rules := []fakecli.Rule{
				{Argv: []string{"agent", "list"}, ArgvPrefix: true, Stdout: `{"result":{"agents":[]}}`},
				{Argv: []string{"agent", "start"}, ArgvPrefix: true, Stdout: `{"result":{"started":true}}`},
				{Argv: []string{"agent", "get"}, ArgvPrefix: true, Stdout: `{"result":{"agent":{"agent_status":"working"}}}`},
				{Argv: []string{"agent", "read"}, ArgvPrefix: true, Stdout: "working\n"},
				{Argv: []string{"pane", "get"}, ArgvPrefix: true, Stdout: `{"result":{"pane":{"workspace_id":"ws","pane_id":"p1"}}}`},
				{Argv: []string{"pane", "list"}, ArgvPrefix: true, Stdout: `{"result":{"panes":[]}}`},
				{AnyArgs: true},
			}
			if _, err := fakecli.Install(t, bin, "herdr", rules); err != nil {
				t.Fatal(err)
			}
			if _, err := fakecli.Install(t, bin, "grok", nil); err != nil {
				t.Fatal(err)
			}
			paths := map[string]string{
				"user":    filepath.Join(env.Get("XDG_CONFIG_HOME"), "soho", "config"),
				"project": filepath.Join(cwd, ".agents", "soho.conf"),
				"session": filepath.Join(env.Get("SOHO_DIR"), "ws", "session.conf"),
			}
			input := map[string]string{"user": tc.user, "project": tc.project, "session": tc.session}
			input[tc.target] += "panes=4\nrole.designer.kind=grok\nrole.implementer.kind=grok\nrole.documenter.kind=codex\n"
			for source, body := range input {
				if body != "" {
					tm6Write(t, paths[source], body)
				}
			}
			if tc.sessionKey != "" {
				code, out, stderr := runIn(t, []string{"session", "set", tc.sessionKey, tc.sessionValue}, env, cwd)
				if code != 0 {
					t.Fatalf("session set: exit=%d stdout=%q stderr=%q", code, out, stderr)
				}
				input["session"] = mustRead(t, paths["session"])
			}
			wantModel, wantModelChoice := tc.wantModel, tc.wantModelChoice
			if wantModel == "" {
				wantModel, wantModelChoice = "grok", "default"
			}
			launch := func(wantStarts int) []string {
				t.Helper()
				code, out, stderr := runIn(t, []string{"spawn", "implementer", "--pane", "p1", "--fresh"}, env, cwd)
				var response struct {
					Kind, Model string
					ModelChoice string `json:"model_choice"`
				}
				if code != 0 || json.Unmarshal([]byte(out), &response) != nil || response.Kind != "grok" {
					t.Fatalf("spawn: exit=%d stdout=%q stderr=%q", code, out, stderr)
				}
				calls, err := fakecli.ReadCallsForConfig(filepath.Join(bin, "herdr.json"))
				if err != nil {
					t.Fatal(err)
				}
				var starts [][]string
				for _, call := range calls {
					if len(call.Argv) >= 2 && call.Argv[0] == "agent" && call.Argv[1] == "start" {
						starts = append(starts, call.Argv)
					}
				}
				if len(starts) != wantStarts {
					t.Fatalf("transport starts=%q want %d", starts, wantStarts)
				}
				for i, arg := range starts[wantStarts-1] {
					if arg == "--" {
						argv := starts[wantStarts-1][i+1:]
						var model string
						for j, token := range argv {
							if token == "--model" && j+1 < len(argv) {
								model = argv[j+1]
							}
						}
						if model != wantModel {
							t.Errorf("launch %d transport --model=%q want=%q argv=%q", wantStarts, model, wantModel, argv)
						}
						if response.Model != wantModel || response.ModelChoice != wantModelChoice {
							t.Errorf("launch %d response model=%q choice=%q want model=%q choice=%q", wantStarts, response.Model, response.ModelChoice, wantModel, wantModelChoice)
						}
						return argv
					}
				}
				t.Fatalf("missing native argv: %q", starts[wantStarts-1])
				return nil
			}
			before := launch(1)
			fix := []string{"doctor", "--fix"}
			if tc.target != "project" {
				fix = append(fix, "--"+tc.target)
			}
			if code, out, stderr := runIn(t, fix, env, cwd); code != 0 {
				t.Fatalf("repair: exit=%d stdout=%q stderr=%q", code, out, stderr)
			}
			after := launch(2)
			t.Logf("native argv before=%q after=%q", before, after)
			if !reflect.DeepEqual(before, after) {
				t.Errorf("repair changed native argv: before=%q after=%q", before, after)
			}
			if tc.wantNative != "" && !strings.Contains(" "+strings.Join(before, " ")+" ", " --reasoning-effort "+tc.wantNative+" ") {
				t.Errorf("expected live %s native argument before repair: %q", tc.wantNative, before)
			}
			file := paths[tc.target]
			if tc.envKey != "" && strings.Contains(mustRead(t, file), tc.envValue) {
				t.Errorf("repair copied an environment value: %q", mustRead(t, file))
			}
			if tc.wantStoredModel != "" && core.FileKeyValue(file, "lane.build.model") != tc.wantStoredModel {
				t.Errorf("repair missed local model fold: %q", mustRead(t, file))
			}
			if tc.wantLegacyDesignerModel != "" {
				designerModel := core.FileKeyValue(file, "role.designer.model")
				laneModel := core.FileKeyValue(file, "lane.build.model")
				if designerModel != tc.wantLegacyDesignerModel || laneModel != "" {
					t.Errorf("repair moved or removed a retired role model: %q", mustRead(t, file))
				}
			}
			if kind := core.FileKeyValue(file, "lane.build.kind"); (kind == "grok") != tc.wantGroupKind {
				t.Errorf("unexpected group kind %q for %s repair: %q", kind, tc.target, mustRead(t, file))
			}
			if !tc.wantGroupKind && core.FileKeyValue(file, "role.designer.kind") != "grok" {
				t.Errorf("repair discarded explicit role kind: %q", mustRead(t, file))
			}
			for source, body := range input {
				if source != tc.target && body != "" && mustRead(t, paths[source]) != body {
					t.Errorf("repair changed %s layer", source)
				}
			}
		})
	}
}
