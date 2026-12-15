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

func TestSoh21MissingRoleRefusesBeforeWorkerStarts(t *testing.T) {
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
	// The reachability probe (step 1) may run; no workspace is created
	// and no pane runs before the refusal.
	if len(fake.CreateCalls) != 0 || len(fake.RunCalls) != 0 {
		t.Fatalf("herdr started something before refusal: create=%v run=%v", fake.CreateCalls, fake.RunCalls)
	}
	// SOH-255 correction (F1): the preflight now runs after the clone
	// in step 2, so the checkout itself may exist — it is the one
	// preparation write a refusal may leave. Nothing the job started
	// (directory, record, worker) survives the refusal.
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

// soh21PushRole commits .agents/soho-roles/<role>.md on branch in the
// fixture's bare remote, creating the branch from the seed commit when
// create is set.
func soh21PushRole(t *testing.T, f *prepareFixture, branch, role string, create bool) {
	t.Helper()
	seed := filepath.Join(t.TempDir(), "seed")
	if out, err := f.git(f.root, "clone", "-q", f.bare, seed); err != nil {
		t.Fatalf("seed clone: %s: %v", out, err)
	}
	if create {
		if out, err := f.git(seed, "checkout", "-q", "-b", branch); err != nil {
			t.Fatalf("seed branch: %s: %v", out, err)
		}
	} else if out, err := f.git(seed, "checkout", "-q", branch); err != nil {
		t.Fatalf("seed checkout: %s: %v", out, err)
	}
	roleFile := filepath.Join(seed, ".agents", "soho-roles", role+".md")
	if err := os.MkdirAll(filepath.Dir(roleFile), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(roleFile, []byte("---\nkind: pi\n---\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	for _, args := range [][]string{
		{"add", ".agents/soho-roles/" + role + ".md"},
		{"commit", "-q", "-m", "add role " + role},
		{"push", "-q", "origin", branch},
	} {
		if out, err := f.git(seed, args...); err != nil {
			t.Fatalf("seed %v: %s: %v", args, out, err)
		}
	}
}

// F1 variant: no local checkout yet, and the custom role exists only
// in the repository being cloned. The post-clone preflight (from the
// prepared worktree) must find it and the job starts.
func TestSoh21ProjectRoleInClonedRepoStarts(t *testing.T) {
	f := newPrepareFixture(t, []fakecli.Rule{{Argv: []string{"auth", "status"}}})
	soh21PushRole(t, f, "main", "probe-role", false)
	fake := startFake()
	stateRoot := t.TempDir()
	var friction []string
	s := startStarter(t, f, fake, stateRoot, &friction)

	st, _, err := s.Start(soh21Request("probe-role"))
	if err != nil {
		t.Fatalf("Start with the project role in the cloned repo: %v", err)
	}
	if st.Status != StatusRunning {
		t.Fatalf("status=%q, want running", st.Status)
	}
	if len(fake.RunCalls) != 1 {
		t.Fatalf("RunCalls=%d, want the supervisor launch", len(fake.RunCalls))
	}
}

// F1 variant: the checkout exists but sits on a branch without the
// role; only the job's base branch carries it. The preflight from the
// prepared worktree (based on main) must find it.
func TestSoh21ProjectRoleOnlyOnBaseBranchStarts(t *testing.T) {
	f := newPrepareFixture(t, []fakecli.Rule{{Argv: []string{"auth", "status"}}})
	// `other` branches off the seed commit before the role lands on main.
	seed := filepath.Join(t.TempDir(), "seed")
	if out, err := f.git(f.root, "clone", "-q", f.bare, seed); err != nil {
		t.Fatalf("seed clone: %s: %v", out, err)
	}
	for _, args := range [][]string{
		{"checkout", "-q", "-b", "other"},
		{"push", "-q", "origin", "other"},
	} {
		if out, err := f.git(seed, args...); err != nil {
			t.Fatalf("seed %v: %s: %v", args, out, err)
		}
	}
	soh21PushRole(t, f, "main", "probe-role", false)
	checkout := f.cloneCheckout()
	if out, err := f.git(checkout, "checkout", "-q", "other"); err != nil {
		t.Fatalf("checkout other: %s: %v", out, err)
	}
	fake := startFake()
	stateRoot := t.TempDir()
	var friction []string
	s := startStarter(t, f, fake, stateRoot, &friction)

	st, _, err := s.Start(soh21Request("probe-role"))
	if err != nil {
		t.Fatalf("Start with the project role only on the base branch: %v", err)
	}
	if st.Status != StatusRunning {
		t.Fatalf("status=%q, want running", st.Status)
	}
	if len(fake.RunCalls) != 1 {
		t.Fatalf("RunCalls=%d, want the supervisor launch", len(fake.RunCalls))
	}
}

// soh21SkillDir writes a minimal skill carrying the given roles, so a
// test can add a role later and retry the same job id.
func soh21SkillDir(t *testing.T, roles ...string) string {
	t.Helper()
	skill := t.TempDir()
	if err := os.WriteFile(filepath.Join(skill, "SKILL.md"), []byte("# soho\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Join(skill, "roles"), 0o700); err != nil {
		t.Fatal(err)
	}
	for _, role := range roles {
		soh21AddSkillRole(t, skill, role)
	}
	return skill
}

func soh21AddSkillRole(t *testing.T, skill, role string) {
	t.Helper()
	if err := os.WriteFile(filepath.Join(skill, "roles", role+".md"), []byte("---\nkind: claude\n---\n"), 0o600); err != nil {
		t.Fatal(err)
	}
}

// F1 variant: checkout already present and the role missing
// everywhere. The preflight runs before the job record, so the
// refusal writes nothing: no store, no job directory, no events —
// and no worker or workspace.
func TestSoh21MissingRoleExistingCheckoutRefusesBeforeWorker(t *testing.T) {
	f := newPrepareFixture(t, []fakecli.Rule{{Argv: []string{"auth", "status"}}})
	f.cloneCheckout()
	fake := startFake()
	stateRoot := t.TempDir()
	var friction []string
	s := startStarter(t, f, fake, stateRoot, &friction)

	_, store, err := s.Start(soh21Request("missing-role-soh21"))
	if err == nil {
		t.Fatal("Start accepted a role missing everywhere")
	}
	if code := soh21ExitCode(t, err); code != ExitPrepare {
		t.Fatalf("exit=%d, want %d (err=%v)", code, ExitPrepare, err)
	}
	if !strings.Contains(err.Error(), "missing-role-soh21") {
		t.Fatalf("refusal %q does not name the role", err.Error())
	}
	if len(fake.CreateCalls) != 0 || len(fake.RunCalls) != 0 {
		t.Fatalf("herdr started something before refusal: create=%v run=%v", fake.CreateCalls, fake.RunCalls)
	}
	if store != nil {
		t.Fatalf("store=%v, want nil (nothing recorded)", store)
	}
	if _, err := os.Stat(filepath.Join(stateRoot, "jobs", "job-1")); !os.IsNotExist(err) {
		t.Fatalf("job directory created on refusal (err=%v)", err)
	}
	if _, err := os.ReadFile(filepath.Join(stateRoot, "jobs", "job-1", "events.jsonl")); !os.IsNotExist(err) {
		t.Fatalf("events written on refusal (err=%v)", err)
	}
}

// F1 retry variant (the reviewer's probe, ported): existing checkout,
// role missing everywhere, then the role is added to the skill and
// the same job id and brief start. The refusal must not have burned
// the id by recording a failed job.
func TestSoh21MissingRoleExistingCheckoutRetryAfterFixStarts(t *testing.T) {
	f := newPrepareFixture(t, []fakecli.Rule{{Argv: []string{"auth", "status"}}})
	skill := soh21SkillDir(t, "implementer", "job-orchestrator")
	f.env["SOHO_SKILL_DIR"] = skill
	f.cloneCheckout()
	fake := startFake()
	stateRoot := t.TempDir()
	var friction []string
	s := startStarter(t, f, fake, stateRoot, &friction)

	_, store1, err := s.Start(soh21Request("missing-role-soh21"))
	if err == nil {
		t.Fatal("first Start accepted a missing role")
	}
	if store1 != nil {
		t.Fatalf("first refusal returned a store (%v), want nil (nothing recorded)", store1)
	}
	if _, err := os.Stat(filepath.Join(stateRoot, "jobs", "job-1")); !os.IsNotExist(err) {
		t.Fatalf("job directory created on refusal (err=%v)", err)
	}

	soh21AddSkillRole(t, skill, "missing-role-soh21")
	st, _, err := s.Start(soh21Request("missing-role-soh21"))
	if err != nil {
		t.Fatalf("retry after fixing the role: err=%v status=%q duplicate=%q run=%d", err, st.Status, st.DuplicateOf, len(fake.RunCalls))
	}
	if st.Status != StatusRunning {
		t.Fatalf("retry after fixing the role: status=%q duplicate=%q run=%d create=%d, want running", st.Status, st.DuplicateOf, len(fake.RunCalls), len(fake.CreateCalls))
	}
	if len(fake.RunCalls) != 1 || len(fake.CreateCalls) != 1 {
		t.Fatalf("retry launched run=%d create=%d, want 1 and 1", len(fake.RunCalls), len(fake.CreateCalls))
	}
}

// F1 variant, cloned path: the checkout is cloned by the first
// attempt, the role is missing, and the same id starts once the role
// is added (the path the earlier tests asserted only no-record for).
func TestSoh21MissingRoleClonedCheckoutRetryAfterFixStarts(t *testing.T) {
	f := newPrepareFixture(t, []fakecli.Rule{{Argv: []string{"auth", "status"}}})
	skill := soh21SkillDir(t, "implementer", "job-orchestrator")
	f.env["SOHO_SKILL_DIR"] = skill
	fake := startFake()
	stateRoot := t.TempDir()
	var friction []string
	s := startStarter(t, f, fake, stateRoot, &friction)

	_, store1, err := s.Start(soh21Request("missing-role-soh21"))
	if err == nil {
		t.Fatal("first Start accepted a missing role")
	}
	if store1 != nil {
		t.Fatalf("first refusal returned a store (%v), want nil (nothing recorded)", store1)
	}
	if _, err := os.Stat(filepath.Join(stateRoot, "jobs", "job-1")); !os.IsNotExist(err) {
		t.Fatalf("job directory created on refusal (err=%v)", err)
	}

	soh21AddSkillRole(t, skill, "missing-role-soh21")
	st, _, err := s.Start(soh21Request("missing-role-soh21"))
	if err != nil {
		t.Fatalf("retry after fixing the role: err=%v status=%q duplicate=%q run=%d", err, st.Status, st.DuplicateOf, len(fake.RunCalls))
	}
	if st.Status != StatusRunning {
		t.Fatalf("retry after fixing the role: status=%q duplicate=%q run=%d create=%d, want running", st.Status, st.DuplicateOf, len(fake.RunCalls), len(fake.CreateCalls))
	}
}

// F1 variant, workspace mode: the prepared dir is the existing
// checkout itself, and a role missing everywhere still refuses
// before any record, directory or event.
func TestSoh21MissingRoleWorkspaceCheckoutRefusesBeforeWorker(t *testing.T) {
	f := newPrepareFixture(t, []fakecli.Rule{{Argv: []string{"auth", "status"}}})
	f.cloneCheckout()
	fake := startFake()
	stateRoot := t.TempDir()
	var friction []string
	s := startStarter(t, f, fake, stateRoot, &friction)
	req := soh21Request("missing-role-soh21")
	req.Mode = "workspace"

	_, store, err := s.Start(req)
	if err == nil {
		t.Fatal("Start accepted a role missing everywhere in workspace mode")
	}
	if code := soh21ExitCode(t, err); code != ExitPrepare {
		t.Fatalf("exit=%d, want %d (err=%v)", code, ExitPrepare, err)
	}
	if store != nil {
		t.Fatalf("store=%v, want nil (nothing recorded)", store)
	}
	if len(fake.CreateCalls) != 0 || len(fake.RunCalls) != 0 {
		t.Fatalf("herdr started something before refusal: create=%v run=%v", fake.CreateCalls, fake.RunCalls)
	}
	if _, err := os.Stat(filepath.Join(stateRoot, "jobs", "job-1")); !os.IsNotExist(err) {
		t.Fatalf("job directory created on refusal (err=%v)", err)
	}
}
