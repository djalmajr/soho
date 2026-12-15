package job

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/djalmajr/soho/internal/testutil/fakecli"
)

// SOH-751 (E1): a retried start of an existing job id returns the
// duplicate even when a team role has disappeared since the first
// start. The duplicate is decided by job id only; the role check
// must not run ahead of it.
func TestSoh751DuplicateBeforeRoleCheck(t *testing.T) {
	f := newPrepareFixture(t, []fakecli.Rule{{Argv: []string{"auth", "status"}}})
	skill := soh21SkillDir(t, "implementer", "job-orchestrator")
	f.env["SOHO_SKILL_DIR"] = skill
	fake := startFake()
	stateRoot := t.TempDir()
	var friction []string
	s := startStarter(t, f, fake, stateRoot, &friction)

	req := soh21Request("implementer")
	first, _, err := s.Start(req)
	if err != nil {
		t.Fatalf("first Start: %v", err)
	}
	if first.Status != StatusRunning || first.DuplicateOf != "" {
		t.Fatalf("first Start = %+v, want a running fresh job", first)
	}
	if len(fake.CreateCalls) != 1 || len(fake.RunCalls) != 1 {
		t.Fatalf("first Start launched create=%d run=%d, want 1 and 1", len(fake.CreateCalls), len(fake.RunCalls))
	}

	// The role disappears after the job exists.
	if err := os.Remove(filepath.Join(skill, "roles", "implementer.md")); err != nil {
		t.Fatal(err)
	}
	if err := checkJobRoles(f.env, startWorktree(f), []string{"implementer"}); err == nil {
		t.Fatal("premise broken: implementer still resolves after removal")
	}

	second, store, err := s.Start(req)
	if err != nil {
		t.Fatalf("retry of an existing id must return the duplicate, got err=%v (status=%q)", err, second.Status)
	}
	if store == nil {
		t.Fatal("retry returned no store, want the existing job's store")
	}
	if second.DuplicateOf != "job-1" || second.ID != "job-1" {
		t.Fatalf("retry = %+v, want DuplicateOf job-1", second)
	}
	if second.Status != StatusRunning || second.BriefSHA256 != first.BriefSHA256 {
		t.Fatalf("retry = %+v, want the first job unchanged (running, same brief hash)", second)
	}
	if len(fake.CreateCalls) != 1 || len(fake.RunCalls) != 1 {
		t.Fatalf("retry launched again: create=%d run=%d, want still 1 and 1", len(fake.CreateCalls), len(fake.RunCalls))
	}
}

// SOH-751 (E2): a new job id with a missing role still refuses
// before anything is written — no job directory, no record, no
// events, no worker or workspace — so the id stays free for a retry
// once the role is added (the SOH-255 guarantee).
func TestSoh751NewJobMissingRoleRefusesWritesNothing(t *testing.T) {
	f := newPrepareFixture(t, []fakecli.Rule{{Argv: []string{"auth", "status"}}})
	skill := soh21SkillDir(t, "job-orchestrator")
	f.env["SOHO_SKILL_DIR"] = skill
	f.cloneCheckout()
	fake := startFake()
	stateRoot := t.TempDir()
	var friction []string
	s := startStarter(t, f, fake, stateRoot, &friction)

	_, store, err := s.Start(soh21Request("implementer"))
	if err == nil {
		t.Fatal("Start accepted a new job whose role is missing")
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
	if _, err := os.ReadFile(filepath.Join(stateRoot, "jobs", "job-1", "state.json")); !os.IsNotExist(err) {
		t.Fatalf("state written on refusal (err=%v)", err)
	}
	if _, err := os.ReadFile(filepath.Join(stateRoot, "jobs", "job-1", "events.jsonl")); !os.IsNotExist(err) {
		t.Fatalf("events written on refusal (err=%v)", err)
	}
}
