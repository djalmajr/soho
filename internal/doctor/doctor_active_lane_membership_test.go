package doctor

// SOH-559: a role the operator omitted from every lane creates no
// baseline-presence warning; the diagnostics for actually invalid lane
// entries stay, and the capacity note that explains the scope whose
// semantics are independent of lane membership keeps firing. Doctor never
// rewrites the roster, which stays available for cleanup and migration.

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestDoctorOmittedRoleCreatesNoBaselineWarning(t *testing.T) {
	// Mutation captured: restoring the baseline-presence loop warns about
	// every shipped role the custom lanes leave out (tester, documenter,
	// job-orchestrator, …) on this valid custom config.
	env, root := tm6DoctorEnv(t)
	ctx := tm6DoctorConfig(map[string]string{
		"panes": "4", "lane_build_roles": "implementer", "lane_review_roles": "reviewer",
	}, "project")
	var out strings.Builder
	doctorLaneWarnings(ctx, env, root, &Say{Out: &out})
	if strings.Contains(out.String(), "outside every group") || strings.Contains(out.String(), "is outside") {
		t.Fatalf("omitted roles warned on a valid custom config: %s", out.String())
	}
	for _, want := range []string{"lanes: every role is known", "lanes: no role is in two lanes", "lanes: edit and review roles are separated"} {
		if !strings.Contains(out.String(), want) {
			t.Errorf("missing %q in %s", want, out.String())
		}
	}
}

func TestDoctorKeepsInvalidLaneEntryDiagnosticsWithOmittedRoles(t *testing.T) {
	env, root := tm6DoctorEnv(t)
	ctx := tm6DoctorConfig(map[string]string{
		"panes":             "4",
		"lane_build_roles":  "implementer,nosuch,designer",
		"lane_review_roles": "reviewer,implementer", // the dup sits in an edit+review mix too
	}, "project")
	var out strings.Builder
	doctorLaneWarnings(ctx, env, root, &Say{Out: &out})
	for _, want := range []string{"lanes: unknown roles: build:nosuch", "roles in more than one lane: implementer", "mix an edit role with a review role"} {
		if !strings.Contains(out.String(), want) {
			t.Errorf("missing %q in %s", want, out.String())
		}
	}
	if strings.Contains(out.String(), "outside every group") {
		t.Errorf("omitted roles warned anyway: %s", out.String())
	}
}

func TestDoctorExplainsOnDemandCapacityScope(t *testing.T) {
	// The on-demand lane scope is independent of lane membership: with an
	// explicit max_workers below the full team size, the note still explains
	// it even though lanes omit most shipped roles.
	env, root := tm6DoctorEnv(t)
	ctx := tm6DoctorConfig(map[string]string{
		"panes": "4", "max_workers": "1",
		"lane_build_roles": "implementer", "lane_build_panes": "1",
		"lane_ops_roles": "sub-orchestrator", "lane_ops_kind": "claude",
	}, "project")
	var out strings.Builder
	doctorLaneWarnings(ctx, env, root, &Say{Out: &out})
	if !strings.Contains(out.String(), "allows creating a new worker in an on-demand lane only when a slot is free") {
		t.Fatalf("on-demand capacity scope not explained: %s", out.String())
	}
}

func TestDoctorLeavesOmittedWorkerRosterBytesUnchanged(t *testing.T) {
	env, root := tm6DoctorEnv(t)
	env["HERDR_WORKSPACE_ID"] = "ws"
	state := filepath.Join(env.Get("SOHO_DIR"), "ws")
	if err := os.MkdirAll(state, 0o700); err != nil {
		t.Fatal(err)
	}
	roster := "# name\tpane\tkind\trole\tfamily\tcreated_pane\tcwd\tstarted\tmodel\tapprovals\troles\tlane\n" +
		"omit\tp2\tagy\tinspector\tagy\t\t\t\tmodel-y\t\t\tbuild\n"
	file := filepath.Join(state, "agents.tsv")
	if err := os.WriteFile(file, []byte(roster), 0o600); err != nil {
		t.Fatal(err)
	}
	ctx := tm6DoctorConfig(map[string]string{
		"panes": "4", "lane_build_roles": "implementer",
	}, "project")
	out := tm6DoctorOutput(t, ctx, env, root)
	if strings.Contains(out, "outside every group") {
		t.Fatalf("baseline warning returned: %s", out)
	}
	after, err := os.ReadFile(file)
	if err != nil || string(after) != roster {
		t.Fatalf("doctor rewrote the roster: %q err=%v", after, err)
	}
}
