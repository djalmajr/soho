package spawn

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/djalmajr/soho/internal/core"
	"github.com/djalmajr/soho/internal/platform"
	"github.com/djalmajr/soho/internal/testutil/fakecli"
)

// laneKindFixture is the DJA-397 scenario: the lane "build" holds the role
// "scouter" and has lane.build.kind=pi. The roster carries one lane worker
// that Herdr no longer lists, so the lane decision would drop it with a
// RosterRemove: a refusal that runs first leaves the roster file untouched.
func laneKindFixture(t *testing.T, laneKind string) spawnFixture {
	t.Helper()
	// Herdr answers agent_not_found for the ghost, so the lane decision lists
	// it as gone and would drop it from the roster.
	rules := freshSpawnRules(
		fakecli.Rule{Argv: []string{"agent", "get", "ghost"}, Code: 1, Stderr: `{"error":{"code":"agent_not_found","message":"gone"}}`},
		piHerdrIdentityRule("scouter", "p2", "/sessions/scouter.jsonl"),
	)
	f := newSpawnFixture(t, rules)
	configureSpawnFixture(t, &f)
	f.env["HERDR_PANE_ID"] = "p1"
	f.env["SOHO_LANES"] = "on"
	f.ctx.Entries["lane_build_roles"] = core.ConfigEntry{Value: "scouter", Source: "project"}
	f.ctx.Entries["lane_build_panes"] = core.ConfigEntry{Value: "2", Source: "project"}
	f.ctx.Order = []string{"lane_build_roles", "lane_build_panes"}
	if laneKind != "" {
		f.ctx.Entries["lane_build_kind"] = core.ConfigEntry{Value: laneKind, Source: "project"}
		f.ctx.Order = append(f.ctx.Order, "lane_build_kind")
	}
	f.roster(t, strings.Join([]string{"ghost", "p-ghost", "pi", "scouter", "alibaba", "1", "/tmp/work", "now", "", "ask", "scouter", "build", "", "", ""}, "\t"))
	return f
}

func rosterBytes(t *testing.T, f spawnFixture) string {
	t.Helper()
	body, err := os.ReadFile(filepath.Join(f.state, "ws", "agents.tsv"))
	if err != nil {
		t.Fatal(err)
	}
	return string(body)
}

// herdrActs lists the calls that open, close or start a pane or an agent.
func herdrActs(calls []fakecli.Call) []string {
	acts := []string{}
	for _, c := range calls {
		if len(c.Argv) < 2 {
			continue
		}
		switch c.Argv[0] + " " + c.Argv[1] {
		case "pane split", "pane close", "tab create", "agent start":
			acts = append(acts, strings.Join(c.Argv, " "))
		}
	}
	return acts
}

func frictionLog(t *testing.T, f spawnFixture) string {
	t.Helper()
	body, _ := os.ReadFile(filepath.Join(f.state, "ws", "friction.log"))
	return string(body)
}

func TestSpawnAcceptsAKindFlagThatDiffersFromTheGroupKind(t *testing.T) {
	for _, tc := range []struct {
		args []string
		kind string
	}{
		{[]string{"scouter", "--kind", "codex"}, "codex"},
		{[]string{"scouter"}, "pi"},
		{[]string{"scouter", "--kind", "pi"}, "pi"},
	} {
		f := laneKindFixture(t, "pi")
		code, stdout, stderr, calls := runCmdSpawn(t, f, tc.args)
		if code != 0 || !spawnJSONHasField(t, stdout, `"kind": "`+tc.kind+`"`) || !spawnJSONHasField(t, stdout, `"created_pane": true`) {
			t.Fatalf("%v: exit=%d stdout=%q stderr=%q", tc.args, code, stdout, stderr)
		}
		rows := core.RosterRows(filepath.Join(f.state, "ws"))
		if len(herdrActs(calls)) == 0 || len(rows) != 1 || fieldAt(strings.Split(rows[0], "\t"), 11) != "build" {
			t.Fatalf("%v: no new worker recorded in build: roster=%v calls=%v", tc.args, rows, calls)
		}
	}
}

func TestSpawnKindFlagControlsDoNotChange(t *testing.T) {
	t.Run("a lane without lane.<name>.kind accepts any --kind", func(t *testing.T) {
		f := laneKindFixture(t, "")
		code, stdout, stderr, calls := runCmdSpawn(t, f, []string{"scouter", "--kind", "codex"})
		if code != 0 || !spawnJSONHasField(t, stdout, `"kind": "codex"`) || !spawnJSONHasField(t, stdout, `"created_pane": true`) {
			t.Fatalf("exit=%d stdout=%q stderr=%q", code, stdout, stderr)
		}
		if len(herdrActs(calls)) == 0 || strings.Contains(stderr, "whose kind is") {
			t.Fatalf("the spawn did not take the normal path: stderr=%q calls=%#v", stderr, calls)
		}
	})

	t.Run("a given --pane skips the lane decision", func(t *testing.T) {
		f := laneKindFixture(t, "pi")
		code, stdout, stderr, calls := runCmdSpawn(t, f, []string{"scouter", "--kind", "codex", "--pane", "p-given"})
		if code != 0 || strings.Contains(stdout, "kind-mismatch") || strings.Contains(stderr, "whose kind is") {
			t.Fatalf("exit=%d stdout=%q stderr=%q", code, stdout, stderr)
		}
		started := false
		for _, c := range calls {
			if len(c.Argv) >= 2 && c.Argv[0] == "agent" && c.Argv[1] == "start" && containsArgPair(c.Argv, "--kind", "codex") && containsArgPair(c.Argv, "--pane", "p-given") {
				started = true
			}
		}
		if !started {
			t.Fatalf("no codex agent started in the given pane: %#v", calls)
		}
	})

	t.Run("lanes switched off for the invocation do not refuse", func(t *testing.T) {
		f := laneKindFixture(t, "pi")
		f.env["SOHO_LANES"] = "off"
		code, stdout, stderr, _ := runCmdSpawn(t, f, []string{"scouter", "--kind", "codex"})
		if code != 0 || !spawnJSONHasField(t, stdout, `"kind": "codex"`) || strings.Contains(stderr, "whose kind is") {
			t.Fatalf("exit=%d stdout=%q stderr=%q", code, stdout, stderr)
		}
	})

	t.Run("a role outside the lane keeps its --kind", func(t *testing.T) {
		f := laneKindFixture(t, "pi")
		f.ctx.Entries["lane_review_roles"] = core.ConfigEntry{Value: "reviewer", Source: "project"}
		f.ctx.Order = append(f.ctx.Order, "lane_review_roles")
		code, stdout, stderr, _ := runCmdSpawn(t, f, []string{"reviewer", "--kind", "codex"})
		if code != 0 || !spawnJSONHasField(t, stdout, `"kind": "codex"`) || strings.Contains(stderr, "whose kind is") {
			t.Fatalf("exit=%d stdout=%q stderr=%q", code, stdout, stderr)
		}
	})
}

// lanelessSpawnFixture is a custom-lane configuration (custom lanes replace
// the preset membership) whose only lane holds implementer, so the fixture's
// known custom role "worker" belongs to no effective lane.
func lanelessSpawnFixture(t *testing.T) spawnFixture {
	t.Helper()
	f := laneKindFixture(t, "")
	f.ctx.Entries["lane_build_roles"] = core.ConfigEntry{Value: "implementer", Source: "project"}
	return f
}

const lanelessRefusalMessage = "spawn: role 'worker' is not in any lane (panes=4). Add it with lane.<name>.roles, or set lanes=off."

// SOH-559: a known role without a lane is refused before any fallback read.
// args.grok carries a value the native-argument refusal rejects with exit 2
// (it reads the codex-style config assignment), so the ordering control
// fails if the lane check moves after the native-argument or role-settings
// resolution: the spawn would then report the args error instead. The
// refusal must also leave the roster and the terminals untouched.
func TestSpawnRefusesRoleWithoutALaneBeforeFallbackResolution(t *testing.T) {
	f := lanelessSpawnFixture(t)
	f.env["SOHO_ARGS_GROK"] = "--config model=x"
	before := rosterBytes(t, f)
	code, message, calls := runCmdSpawnExpectError(t, f, []string{"worker"})
	if code != 3 || message != lanelessRefusalMessage {
		t.Fatalf("exit=%d message=%q", code, message)
	}
	if strings.Contains(message, "codex config") {
		t.Fatalf("the spawn resolved the fallback args before refusing the lane: %q", message)
	}
	if len(calls) != 0 {
		t.Fatalf("refusal touched herdr: %v", calls)
	}
	if rosterBytes(t, f) != before {
		t.Fatal("refusal changed the roster")
	}
}

// The two-panel canonical review slot and the unknown-role and planner
// refusals hold at the earlier refusal point: at panes=2 the preset review
// lane admits the canonical reviewer, planner keeps its exit 12 even when
// custom lanes hold no planner, and an unknown role keeps the unknown-role
// error instead of a lane message.
func TestSpawnRefusesUnknownRoleAndPlannerAsBefore(t *testing.T) {
	t.Run("panes=2 spawns the canonical reviewer slot", func(t *testing.T) {
		// SOH-559: the default two-panel preset has a reviewer slot, so a
		// retired review name resolves to the canonical reviewer and takes
		// that slot; the old "orchestrator reviews" advice no longer fires
		// because no preset review role rides without a lane.
		f := lanelessSpawnFixture(t)
		f.ctx.Entries = map[string]core.ConfigEntry{"panes": {Value: "2", Source: "project"}}
		f.ctx.Order = []string{"panes"}
		code, stdout, stderr, calls := runCmdSpawn(t, f, []string{"security-reviewer"})
		if code != 0 || !spawnJSONHasField(t, stdout, `"role": "reviewer"`) || !spawnJSONHasField(t, stdout, `"created_pane": true`) {
			t.Fatalf("exit=%d stdout=%q stderr=%q", code, stdout, stderr)
		}
		if !strings.Contains(stderr, "role alias 'security-reviewer' resolved to role 'reviewer'") {
			t.Fatalf("the alias resolution was not shown: stderr=%q", stderr)
		}
		if strings.Contains(stderr, "orchestrator reviews") {
			t.Fatalf("the retired panes=2 advice still fired: stderr=%q", stderr)
		}
		if len(herdrActs(calls)) == 0 {
			t.Fatalf("no worker started in the review slot: %#v", calls)
		}
		rows := core.RosterRows(filepath.Join(f.state, "ws"))
		recorded := false
		for _, row := range rows {
			fields := strings.Split(row, "\t")
			if fieldAt(fields, 0) == "reviewer" {
				recorded = fieldAt(fields, 11) == "review"
			}
		}
		if !recorded {
			t.Fatalf("the reviewer was not recorded in the review lane: roster=%v", rows)
		}
	})
	t.Run("planner keeps its own refusal", func(t *testing.T) {
		f := lanelessSpawnFixture(t)
		code, message, calls := runCmdSpawnExpectError(t, f, []string{"planner"})
		want := "spawn planner: the orchestrator is the planner and does not open a pane. Plan in this session."
		if code != 12 || message != want || len(calls) != 0 {
			t.Fatalf("exit=%d message=%q calls=%v", code, message, calls)
		}
	})
	t.Run("an unknown role keeps the unknown-role refusal", func(t *testing.T) {
		f := lanelessSpawnFixture(t)
		f.env["SOHO_ARGS_GROK"] = "--config model=x"
		code, message, calls := runCmdSpawnExpectError(t, f, []string{"nosuchrole"})
		// The unknown-role refusal keeps its original point after the
		// caller gate, so the gate's own read may appear; no pane or agent
		// call may.
		if code != 3 || message != "unknown role 'nosuchrole' (run: soho roles)" || len(herdrActs(calls)) != 0 {
			t.Fatalf("exit=%d message=%q acts=%v", code, message, herdrActs(calls))
		}
	})
}

// The admission preflight shares the spawn preparation, so a reopen refuses
// the lane-orphan role before it retires the worker: exit 3 without friction
// bookkeeping, no state effects, no herdr call, roster intact — and it
// refuses ahead of the fallback args too.
func TestPreflightSpawnAndReopenRefuseRoleWithoutALane(t *testing.T) {
	for _, tc := range []struct {
		name string
		run  func(f spawnFixture)
	}{
		{"spawn", func(f spawnFixture) { PreflightFreshSpawn([]string{"worker"}, f.ctx, f.env, f.cwd) }},
		{"reopen", func(f spawnFixture) { PreflightFreshSpawnReopen([]string{"worker"}, f.ctx, f.env, f.cwd) }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := lanelessSpawnFixture(t)
			f.env["SOHO_ARGS_GROK"] = "--config model=x"
			before := rosterBytes(t, f)
			value := preflightPanic(func() { tc.run(f) })
			exit, ok := value.(*platform.ExitError)
			if !ok || exit == nil || exit.Code != 3 || exit.Msg != lanelessRefusalMessage || exit.Friction {
				t.Fatalf("preflight metadata=%#v", value)
			}
			if rosterBytes(t, f) != before {
				t.Fatal("preflight changed the roster")
			}
			calls, err := fakecli.ReadCalls(filepath.Join(f.bin, "herdr.calls.jsonl"))
			if (err != nil && !os.IsNotExist(err)) || len(calls) != 0 {
				t.Fatalf("preflight effects=%v err=%v", calls, err)
			}
		})
	}
}

// Positive and legacy controls: a worker whose role the lane holds spawns
// normally, and lanes=off for the invocation keeps the lane-less spawn on
// the legacy path.
func TestSpawnLanelessGuardKeepsAssignedAndLegacyPaths(t *testing.T) {
	t.Run("assigned role spawns", func(t *testing.T) {
		f := laneKindFixture(t, "")
		f.ctx.Entries["lane_build_roles"] = core.ConfigEntry{Value: "worker", Source: "project"}
		code, stdout, stderr, calls := runCmdSpawn(t, f, []string{"worker"})
		if code != 0 || !strings.Contains(stdout, `"created_pane":true`) || strings.Contains(stderr, "not in any lane") {
			t.Fatalf("exit=%d stdout=%q stderr=%q calls=%v", code, stdout, stderr, calls)
		}
	})
	t.Run("lanes off spawns the lane-less role", func(t *testing.T) {
		f := lanelessSpawnFixture(t)
		f.env["SOHO_LANES"] = "off"
		code, stdout, stderr, calls := runCmdSpawn(t, f, []string{"worker"})
		if code != 0 || !strings.Contains(stdout, `"created_pane":true`) || strings.Contains(stderr, "not in any lane") {
			t.Fatalf("exit=%d stdout=%q stderr=%q calls=%v", code, stdout, stderr, calls)
		}
	})
}
