package core

// SOH-559: active lane membership in lane-capacity accounting. A roster row
// for a role admitted by no effective lane is neither shown nor charged
// against a lane, even when its recorded lane column names an admitted
// lane; a still-admitted role keeps the existing interpretation of its
// recorded (legacy) lane spelling, and the effective membership is read
// through the project and session layers.

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/djalmajr/soho/internal/testutil"
	"github.com/djalmajr/soho/internal/testutil/fakecli"
)

func laneMemberNames(rows []string) []string {
	out := []string{}
	for _, line := range rows {
		out = append(out, strings.Split(line, "\t")[0])
	}
	return out
}

func TestLaneWorkersSkipRolesOutsideEveryLane(t *testing.T) {
	// Mutation captured: deciding lane membership from the recorded lane
	// column alone (the pre-SOH-559 rule) counts the omitted inspector row
	// against the build lane, so the mixed roster below shows two members.
	env, repo := fixture(t)
	write(t, filepath.Join(repo, ".agents", "soho.conf"), "lane.build.roles=implementer\nlane.review.roles=reviewer\n")
	// A session/env-layer lane joins the project lanes: reviewer is admitted
	// only through this override, the same membership read status must use.
	env["SOHO_LANE_QA_ROLES"] = "reviewer"
	bin := t.TempDir()
	rules := []fakecli.Rule{}
	for _, name := range []string{"impl", "omit", "rev"} {
		rules = append(rules, fakecli.Rule{Argv: []string{"agent", "get", name}, Stdout: `{"result":{"agent":{"agent_status":"idle"}}}`})
	}
	if _, err := fakecli.Install(t, bin, "herdr", rules); err != nil {
		t.Fatal(err)
	}
	testutil.MergeEnv(env, fakecli.Env(testutil.CleanEnv(t), bin))
	env["PATH"] = bin + string(os.PathListSeparator) + env["PATH"]
	ctx := LoadConfig(env, repo)
	state := StateDir(&ctx, env, repo)
	RosterAppend(state, []string{"impl", "pane-1", "pi", "implementer", "pi", "pane-1", repo, "now", "m", "task", "implementer", "build"})
	// The omitted row carries the admitted lane's recorded name: only the
	// effective membership can exclude it.
	RosterAppend(state, []string{"omit", "pane-2", "agy", "inspector", "agy", "pane-2", repo, "now", "m", "task", "inspector", "build"})
	RosterAppend(state, []string{"rev", "pane-3", "codex", "reviewer", "openai", "pane-3", repo, "now", "m", "task", "reviewer", "qa"})
	if got := LaneNames(&ctx, env); strings.Join(got, " ") != "build qa review" {
		t.Fatalf("lane names = %v", got)
	}
	if rows := LaneWorkers(state, "build", &ctx, env); strings.Join(laneMemberNames(rows), " ") != "impl" {
		t.Fatalf("build lane = %v, want only impl", laneMemberNames(rows))
	}
	if rows := LaneWorkers(state, "review", &ctx, env); len(rows) != 0 {
		t.Fatalf("review lane = %v, want none (reviewer sits in qa)", laneMemberNames(rows))
	}
	if rows := LaneWorkers(state, "qa", &ctx, env); strings.Join(laneMemberNames(rows), " ") != "rev" {
		t.Fatalf("env-lane membership = %v, want rev", laneMemberNames(rows))
	}
	// Lane-capacity accounting: the omitted row may not occupy the lane. The
	// idle impl is the reuse candidate and N stays 1; with the stale column
	// charged, N would be 2 and the busy/locked paths could fire.
	decision := LaneDecide(&ctx, "build", "implementer", env, repo, true)
	if decision.Decision != "reuse" || decision.Name != "impl" || decision.N != 1 || len(decision.Occupants) != 1 {
		t.Fatalf("build decision = %#v, want reuse of impl with N=1", decision)
	}
	// The roster keeps every row for deliberate cleanup and migration.
	if rows := RosterRows(state); len(rows) != 3 {
		t.Fatalf("roster rows = %d, want the omitted row kept for cleanup", len(rows))
	}
	// lanes=off keeps the installed behavior: the recorded column decides and
	// nothing is skipped.
	off := env.Clone()
	off["SOHO_LANES"] = "off"
	if rows := LaneWorkers(state, "build", &ctx, off); strings.Join(laneMemberNames(rows), " ") != "impl omit" {
		t.Fatalf("lanes=off build lane = %v, want the recorded rows", laneMemberNames(rows))
	}
	if !RoleAdmitted(&ctx, "inspector", off) {
		t.Fatal("lanes=off must admit every role")
	}
}

func TestLaneWorkersPresetKeepsLegacyLaneSpelling(t *testing.T) {
	// Mutation captured: dropping RosterLaneName loses the legacy spelling
	// for admitted roles (the rows below stop counting); skipping the
	// admission check counts the unknown custom role recorded as builders.
	env, repo := fixture(t)
	bin := t.TempDir()
	if _, err := fakecli.Install(t, bin, "herdr", nil); err != nil {
		t.Fatal(err)
	}
	testutil.MergeEnv(env, fakecli.Env(testutil.CleanEnv(t), bin))
	env["PATH"] = bin + string(os.PathListSeparator) + env["PATH"]
	ctx := LoadConfig(env, repo)
	state := StateDir(&ctx, env, repo)
	RosterAppend(state, []string{"old-build", "pane-1", "pi", "implementer", "pi", "pane-1", repo, "now", "m", "task", "implementer", "build"})
	RosterAppend(state, []string{"old-review", "pane-2", "codex", "reviewer", "openai", "pane-2", repo, "now", "m", "task", "reviewer", "review"})
	// A custom role the presets never list, recorded with the current
	// (post-migration) lane name: admitted by no lane, so charged to none.
	RosterAppend(state, []string{"custom", "pane-3", "pi", "myworker", "pi", "pane-3", repo, "now", "m", "task", "myworker", "builders"})
	RosterAppend(state, []string{"nocol", "pane-4", "pi", "implementer", "pi", "pane-4", repo, "now", "m", "task", "implementer"})
	if rows := LaneWorkers(state, "builders", &ctx, env); strings.Join(laneMemberNames(rows), " ") != "old-build" {
		t.Fatalf("builders lane = %v, want the legacy-spelled impl row only (no-column and custom rows unassigned)", laneMemberNames(rows))
	}
	if rows := LaneWorkers(state, "reviewers", &ctx, env); strings.Join(laneMemberNames(rows), " ") != "old-review" {
		t.Fatalf("reviewers lane = %v, want the legacy-spelled reviewer row", laneMemberNames(rows))
	}
	if !RoleAdmitted(&ctx, "implementer", env) || RoleAdmitted(&ctx, "myworker", env) || RoleAdmitted(&ctx, "", env) {
		t.Fatal("RoleAdmitted disagrees with the preset membership")
	}
}
