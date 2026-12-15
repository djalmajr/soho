package job

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/djalmajr/soho/internal/core"
	"github.com/djalmajr/soho/internal/platform"
	"github.com/djalmajr/soho/internal/testutil/fakecli"
)

func soh21Request(role string) StartRequest {
	req := startRequest("main", briefA)
	req.Team.Pairs = []TeamPair{{Key: "panes", Value: "3"}, {Key: "lane.build.roles", Value: role}}
	return req
}

func soh21ExitCode(t *testing.T, err error) int {
	t.Helper()
	var exit *ExitError
	if !errors.As(err, &exit) {
		t.Fatalf("error %v (%T), want ExitError", err, err)
	}
	return exit.Code
}

func TestSoh21MissingRoleRefusesBeforeAnythingWritten(t *testing.T) {
	f := newPrepareFixture(t, []fakecli.Rule{{Argv: []string{"auth", "status"}}})
	fake := startFake()
	stateRoot := t.TempDir()
	var friction []string
	s := startStarter(t, f, fake, stateRoot, &friction)

	_, store, err := s.Start(soh21Request("missing-role-soh21"))
	if err == nil {
		t.Fatal("Start accepted a team role the skill does not have")
	}
	if code := soh21ExitCode(t, err); code != ExitPrepare {
		t.Fatalf("exit=%d, want preparation failure %d (err=%v)", code, ExitPrepare, err)
	}
	msg := err.Error()
	for _, want := range []string{"missing-role-soh21", f.env["SOHO_SKILL_DIR"], "SOHO_SKILL_DIR"} {
		if !strings.Contains(msg, want) {
			t.Fatalf("refusal %q does not name %q", msg, want)
		}
	}
	if store != nil {
		t.Fatalf("store=%v, want nil (nothing recorded)", store)
	}
	if fake.ListCalls != 0 || len(fake.CreateCalls) != 0 || len(fake.RunCalls) != 0 {
		t.Fatalf("herdr called before refusal: list=%d create=%v run=%v", fake.ListCalls, fake.CreateCalls, fake.RunCalls)
	}
	if _, err := os.Stat(f.checkout()); !os.IsNotExist(err) {
		t.Fatalf("checkout created on refusal (err=%v)", err)
	}
	if _, err := os.Stat(filepath.Join(stateRoot, "jobs", "job-1")); !os.IsNotExist(err) {
		t.Fatalf("job directory created on refusal (err=%v)", err)
	}
}

func TestSoh21MissingJobOrchestratorRefuses(t *testing.T) {
	f := newPrepareFixture(t, []fakecli.Rule{{Argv: []string{"auth", "status"}}})
	// A skill holding implementer but not job-orchestrator (the old
	// installed skill of SOH-21): the team role resolves, the role the
	// supervisor spawns does not.
	skill := t.TempDir()
	if err := os.WriteFile(filepath.Join(skill, "SKILL.md"), []byte("# soho\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Join(skill, "roles"), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(skill, "roles", "implementer.md"), []byte("---\nkind: claude\n---\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	f.env["SOHO_SKILL_DIR"] = skill

	fake := startFake()
	stateRoot := t.TempDir()
	var friction []string
	s := startStarter(t, f, fake, stateRoot, &friction)

	_, store, err := s.Start(soh21Request("implementer"))
	if err == nil {
		t.Fatal("Start accepted a skill without job-orchestrator")
	}
	if code := soh21ExitCode(t, err); code != ExitPrepare {
		t.Fatalf("exit=%d, want %d (err=%v)", code, ExitPrepare, err)
	}
	if !strings.Contains(err.Error(), "job-orchestrator") || !strings.Contains(err.Error(), skill) {
		t.Fatalf("refusal %q does not name the role and the skill directory", err.Error())
	}
	if store != nil || len(fake.CreateCalls) != 0 || len(fake.RunCalls) != 0 {
		t.Fatalf("refusal wrote or started something: store=%v create=%v run=%v", store, fake.CreateCalls, fake.RunCalls)
	}
}

func TestSoh21AllRolesPresentStartsAsBefore(t *testing.T) {
	f := newPrepareFixture(t, []fakecli.Rule{{Argv: []string{"auth", "status"}}})
	fake := startFake()
	stateRoot := t.TempDir()
	var friction []string
	s := startStarter(t, f, fake, stateRoot, &friction)

	st, _, err := s.Start(soh21Request("implementer"))
	if err != nil {
		t.Fatalf("Start with every role present: %v", err)
	}
	if st.Status != StatusRunning {
		t.Fatalf("status=%q, want running", st.Status)
	}
	if len(fake.RunCalls) != 1 {
		t.Fatalf("RunCalls=%d, want the supervisor launch", len(fake.RunCalls))
	}
}

func TestSoh21RoleResolutionOrder(t *testing.T) {
	skill := t.TempDir()
	if err := os.WriteFile(filepath.Join(skill, "SKILL.md"), []byte("# soho\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Join(skill, "roles"), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(skill, "roles", "implementer.md"), []byte("---\nkind: claude\n---\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	project := t.TempDir() // not a git repo: ProjectRoot falls back to cwd
	projRoles := filepath.Join(project, ".agents", "soho-roles")
	if err := os.MkdirAll(projRoles, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(projRoles, "custom-role.md"), []byte("---\nkind: pi\n---\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	rolesDir := t.TempDir()
	if err := os.WriteFile(filepath.Join(rolesDir, "env-role.md"), []byte("---\nkind: pi\n---\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	env := platform.Env{
		"HOME": t.TempDir(), "USERPROFILE": t.TempDir(),
		"SOHO_SKILL_DIR": skill, "SOHO_ROLES": rolesDir, "PATH": "",
	}
	for _, tc := range []struct {
		role    string
		missing bool
	}{
		{"implementer", false},
		{"custom-role", false},
		{"env-role", false},
		{"absent-role", true},
	} {
		err := checkJobRoles(env, project, []string{tc.role})
		if tc.missing && err == nil {
			t.Errorf("role %s: accepted, want refusal", tc.role)
		}
		if !tc.missing && err != nil {
			t.Errorf("role %s: refused (%v), want resolution", tc.role, err)
		}
		if tc.missing && err != nil {
			if code := soh21ExitCode(t, err); code != ExitPrepare {
				t.Errorf("role %s: exit=%d, want %d", tc.role, code, ExitPrepare)
			}
			if !strings.Contains(err.Error(), tc.role) || !strings.Contains(err.Error(), skill) {
				t.Errorf("role %s: refusal %q lacks role or skill directory", tc.role, err.Error())
			}
		}
	}
	// The needed-role list: team lanes in order, job lane excluded, the
	// supervisor's own role appended once.
	pairs := []core.ConfigPair{
		{Key: "lane_build_roles", Original: "lane.build.roles", Value: "implementer,scouter"},
		{Key: "lane_job_roles", Original: "lane.job.roles", Value: "job-orchestrator"},
		{Key: "lane_review_roles", Original: "lane.review.roles", Value: "reviewer,implementer"},
	}
	got := neededJobRoles(pairs)
	want := []string{"implementer", "scouter", "reviewer", "job-orchestrator"}
	if strings.Join(got, ",") != strings.Join(want, ",") {
		t.Fatalf("neededJobRoles=%v, want %v", got, want)
	}
}
