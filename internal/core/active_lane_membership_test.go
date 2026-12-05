package core

// SOH-559: active lane membership in lane-capacity accounting. A roster row
// for a role admitted by no effective lane is neither shown nor charged
// against a lane, even when its recorded lane column names an admitted
// lane. A row's lane follows its role's effective membership: a recorded
// column that is stale, missing or in a former spelling neither assigns the
// row to a lane nor keeps it out of its role's lane, and a historic alias
// resolves to its canonical lane without rewriting the roster. The effective
// membership is read through the project and session layers.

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
	if rows := LaneWorkers(state, "build", &ctx, env, repo); strings.Join(laneMemberNames(rows), " ") != "impl" {
		t.Fatalf("build lane = %v, want only impl", laneMemberNames(rows))
	}
	if rows := LaneWorkers(state, "review", &ctx, env, repo); len(rows) != 0 {
		t.Fatalf("review lane = %v, want none (reviewer sits in qa)", laneMemberNames(rows))
	}
	if rows := LaneWorkers(state, "qa", &ctx, env, repo); strings.Join(laneMemberNames(rows), " ") != "rev" {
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
	if rows := LaneWorkers(state, "build", &ctx, off, repo); strings.Join(laneMemberNames(rows), " ") != "impl omit" {
		t.Fatalf("lanes=off build lane = %v, want the recorded rows", laneMemberNames(rows))
	}
	if !RoleAdmitted(&ctx, "inspector", off) {
		t.Fatal("lanes=off must admit every role")
	}
}

func TestLaneWorkersPresetKeepsLegacyLaneSpelling(t *testing.T) {
	// With lanes on, role membership governs historical rows. With lanes
	// off, the preset still maps the stored legacy lane names.
	env, repo := fixture(t)
	bin := t.TempDir()
	if _, err := fakecli.Install(t, bin, "herdr", nil); err != nil {
		t.Fatal(err)
	}
	testutil.MergeEnv(env, fakecli.Env(testutil.CleanEnv(t), bin))
	env["PATH"] = bin + string(os.PathListSeparator) + env["PATH"]
	ctx := LoadConfig(env, repo)
	state := StateDir(&ctx, env, repo)
	RosterAppend(state, []string{"old-build", "pane-1", "pi", "implementer", "pi", "pane-1", repo, "now", "m", "task", "implementer", "builders"})
	RosterAppend(state, []string{"old-review", "pane-2", "codex", "reviewer", "openai", "pane-2", repo, "now", "m", "task", "reviewer", "reviewers"})
	// A custom role the presets never list, recorded with the current
	// (post-migration) lane name: admitted by no lane, so charged to none.
	RosterAppend(state, []string{"custom", "pane-3", "pi", "myworker", "pi", "pane-3", repo, "now", "m", "task", "myworker", "build"})
	// A row without the lane column still sits in its role's effective lane:
	// the missing column cannot keep it out (SOH-559).
	RosterAppend(state, []string{"nocol", "pane-4", "pi", "implementer", "pi", "pane-4", repo, "now", "m", "task", "implementer"})
	if rows := LaneWorkers(state, "build", &ctx, env, repo); strings.Join(laneMemberNames(rows), " ") != "old-build nocol" {
		t.Fatalf("build lane = %v, want the legacy-spelled impl row and the role's no-column row", laneMemberNames(rows))
	}
	if rows := LaneWorkers(state, "review", &ctx, env, repo); strings.Join(laneMemberNames(rows), " ") != "old-review" {
		t.Fatalf("review lane = %v, want the legacy-spelled reviewer row", laneMemberNames(rows))
	}
	if !RoleAdmitted(&ctx, "implementer", env) || RoleAdmitted(&ctx, "myworker", env) || RoleAdmitted(&ctx, "", env) {
		t.Fatal("RoleAdmitted disagrees with the preset membership")
	}
	off := env.Clone()
	off["SOHO_LANES"] = "off"
	if rows := LaneWorkers(state, "build", &ctx, off, repo); strings.Join(laneMemberNames(rows), " ") != "old-build custom" {
		t.Fatalf("lanes=off build lane = %v, want the two recorded rows", laneMemberNames(rows))
	}
	if rows := LaneWorkers(state, "review", &ctx, off, repo); strings.Join(laneMemberNames(rows), " ") != "old-review" {
		t.Fatalf("lanes=off review lane = %v, want the legacy-spelled reviewer row", laneMemberNames(rows))
	}
}

func TestLaneWorkersHistoricAliasAndMovedLane(t *testing.T) {
	// Mutation captured: deciding the lane from the recorded column (the
	// pre-SOH-559 rule) files the alias row nowhere (its column names no
	// lane), charges the moved worker's row to the retired "dev" spelling,
	// and LaneDecide loses the reuse identity of the alias row.
	env, repo := fixture(t)
	write(t, filepath.Join(repo, ".agents", "soho.conf"), "lane.dev.roles=implementer\nlane.ops.roles=tester\n")
	bin := t.TempDir()
	rules := []fakecli.Rule{}
	for _, name := range []string{"alias", "moved"} {
		rules = append(rules, fakecli.Rule{Argv: []string{"agent", "get", name}, Stdout: `{"result":{"agent":{"agent_status":"idle"}}}`})
	}
	if _, err := fakecli.Install(t, bin, "herdr", rules); err != nil {
		t.Fatal(err)
	}
	testutil.MergeEnv(env, fakecli.Env(testutil.CleanEnv(t), bin))
	env["PATH"] = bin + string(os.PathListSeparator) + env["PATH"]
	ctx := LoadConfig(env, repo)
	state := StateDir(&ctx, env, repo)
	// The historic alias carries a lane column that names no lane at all.
	RosterAppend(state, []string{"alias", "pane-1", "pi", "tasker", "pi", "pane-1", repo, "now", "m", "task", "tasker", "ghost"})
	// The tester sat in dev when the row was written; the config moved the
	// role to ops without touching the roster.
	RosterAppend(state, []string{"moved", "pane-2", "pi", "tester", "pi", "pane-2", repo, "now", "m", "task", "tester", "dev"})
	if RoleAdmitted(&ctx, "tasker", env) {
		t.Fatal("the retired name sits in no lane by itself")
	}
	if !RosterRoleAdmitted(&ctx, env, repo, "tasker") {
		t.Fatal("the historic alias must reach its canonical lane without rewriting the roster")
	}
	if rows := LaneWorkers(state, "dev", &ctx, env, repo); strings.Join(laneMemberNames(rows), " ") != "alias" {
		t.Fatalf("dev lane = %v, want the alias row counted through implementer", laneMemberNames(rows))
	}
	if rows := LaneWorkers(state, "ops", &ctx, env, repo); strings.Join(laneMemberNames(rows), " ") != "moved" {
		t.Fatalf("ops lane = %v, want the moved worker despite its stale column", laneMemberNames(rows))
	}
	if rows := LaneWorkers(state, "ghost", &ctx, env, repo); len(rows) != 0 {
		t.Fatalf("ghost lane = %v, want no group restored by a recorded column", laneMemberNames(rows))
	}
	// Reuse identity: an implementer dispatch reuses the alias row in dev.
	decision := LaneDecide(&ctx, "dev", "implementer", env, repo, true)
	if decision.Decision != "reuse" || decision.Name != "alias" || decision.N != 1 {
		t.Fatalf("dev decision = %#v, want reuse of alias with N=1", decision)
	}
	// The roster keeps the recorded bytes for release and repair.
	rows := RosterRows(state)
	if len(rows) != 2 || !strings.Contains(rows[0], "\ttasker\t") || !strings.Contains(rows[0], "ghost") {
		t.Fatalf("roster rows changed: %v", rows)
	}
}

func TestRosterRoleAdmittedAliasPrecedence(t *testing.T) {
	// A retired name pinned by a role.<name>.* setting or kept authoritative
	// by a user role file follows the launch precedence: the pin keeps the
	// row outside every lane (its settings must not silently drive the
	// canonical role), the user file keeps the recorded name, which a lane
	// must still list for the row to count.
	env, repo := fixture(t)
	write(t, filepath.Join(repo, ".agents", "soho.conf"), "lane.dev.roles=implementer\nrole.tasker.kind=pi\n")
	ctx := LoadConfig(env, repo)
	if RosterRoleAdmitted(&ctx, env, repo, "tasker") {
		t.Fatal("a pinned retired name must stay admitted by no lane")
	}
	// A project role file keeps the name authoritative over the alias: it
	// still sits in no lane unless a lane lists it; the lane entry admits it.
	write(t, filepath.Join(repo, ".agents", "soho-roles", "tasker.md"), "---\nkind: pi\n---\n")
	if RosterRoleAdmitted(&ctx, env, repo, "tasker") {
		t.Fatal("a custom role file outside every lane stays outside")
	}
	write(t, filepath.Join(repo, ".agents", "soho.conf"), "lane.dev.roles=implementer,tasker\nrole.tasker.kind=pi\n")
	ctx = LoadConfig(env, repo)
	if !RosterRoleAdmitted(&ctx, env, repo, "tasker") || RosterRoleLane(&ctx, env, repo, "tasker") != "dev" {
		t.Fatal("a lane that names the retired role must admit it in that lane")
	}
	// With lanes off every role is admitted, pinned or not.
	off := env.Clone()
	off["SOHO_LANES"] = "off"
	if !RosterRoleAdmitted(&ctx, off, repo, "tasker") || !RosterRoleAdmitted(&ctx, off, repo, "myworker") {
		t.Fatal("lanes=off admits every recorded role")
	}
}
