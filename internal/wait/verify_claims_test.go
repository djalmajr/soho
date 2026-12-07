package wait

// SOH-541: the wait forwards the diff audit's uncited_changed field, keeps the
// status and exit code, and never runs a command written in the report: only
// the brief's authorized Verify: check runs, once. The same settlement checks
// the explicit test and mutation references of the report against the accepted
// dispatch's worktree, as an additive field and nonfatal warnings.

import (
	"bytes"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"runtime"
	"strings"
	"testing"
	"time"

	"github.com/djalmajr/soho/internal/core"
	"github.com/djalmajr/soho/internal/gittree"
	"github.com/djalmajr/soho/internal/jsonjs"
	"github.com/djalmajr/soho/internal/platform"
	"github.com/djalmajr/soho/internal/reportscan"
	"github.com/djalmajr/soho/internal/taskreport"
	"github.com/djalmajr/soho/internal/testutil"
)

func TestWaitFilesChangedClaims(t *testing.T) {
	if _, err := exec.LookPath("go"); err != nil {
		t.Skip("the go command is not on PATH")
	}
	gitPath, err := exec.LookPath("git")
	if err != nil {
		t.Skip("git is not installed")
	}
	resetVerifyConfigWarned(t)
	f := newVerifyFixture(t, metricsImplementerRoster, "# Report\n\nplaceholder\n", "")
	sentinel := filepath.Join(t.TempDir(), "report-command-ran")
	home := filepath.Join(f.base, "home")
	repo := filepath.Join(f.base, "repo")
	for _, dir := range []string{home, repo} {
		if err := os.MkdirAll(dir, 0o700); err != nil {
			t.Fatal(err)
		}
	}
	observeGit(t, home, repo, "init", "-q", "-b", "main")
	observeGit(t, home, repo, "commit", "-q", "--allow-empty", "-m", "base")
	head := observeGit(t, home, repo, "rev-parse", "HEAD")
	// The audit's own Git commands run with the fixture env.
	f.env["PATH"] = f.env["PATH"] + string(os.PathListSeparator) + filepath.Dir(gitPath)
	f.env["HOME"], f.env["USERPROFILE"], f.env["XDG_CONFIG_HOME"] = home, home, home
	f.env["GIT_CONFIG_NOSYSTEM"] = "1"
	if runtime.GOOS == "windows" {
		f.env["SystemRoot"] = testutil.HostSystemRoot()
	}
	sidecar := filepath.Join(f.sd, "briefs", "worker.dispatch.json")
	if err := os.MkdirAll(filepath.Dir(sidecar), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(sidecar, []byte(fmt.Sprintf(`{"git_tree":%q,"git_head":%q,"git_branch":"main","role":"implementer"}`+"\n", repo, head)), 0o600); err != nil {
		t.Fatal(err)
	}
	brief := filepath.Join(f.sd, "briefs", "worker.md")
	body := "# Brief\n\nType: backend\n\nWorktree: " + repo + "\n\nVerify: go version → go version\n\n# Owned files\n- `owned.txt`\n\n# Report contract\nDone.\n"
	if err := os.WriteFile(brief, []byte(body), 0o600); err != nil {
		t.Fatal(err)
	}
	past := time.Now().Add(-time.Hour)
	if err := os.Chtimes(brief, past, past); err != nil {
		t.Fatal(err)
	}
	// The changes precede the report, as in a real dispatch.
	for _, name := range []string{"owned.txt", "outside.txt"} {
		if err := os.WriteFile(filepath.Join(repo, name), []byte(name+"\n"), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	report := "# Report\n\n## Files changed\n- `owned.txt`\n- `owned.txt; touch " + sentinel + "`\n- `$(touch " + sentinel + ")`\n"
	if err := os.WriteFile(f.report, []byte(report), 0o600); err != nil {
		t.Fatal(err)
	}

	out, stderr, _, code := f.run(t)
	if code != 0 {
		t.Fatalf("wait exit=%d out=%s stderr=%s", code, out, stderr)
	}
	value := verifyDoneLine(t, out)
	if value["status"] != "done" {
		t.Fatalf("status changed: %v", value)
	}
	if !reflect.DeepEqual(value["uncited_changed"], []any{"outside.txt"}) {
		t.Fatalf("uncited_changed=%v, want [outside.txt]", value["uncited_changed"])
	}
	if !reflect.DeepEqual(value["outside_owned"], []any{"outside.txt"}) {
		t.Fatalf("outside_owned=%v, want [outside.txt]", value["outside_owned"])
	}
	if !strings.Contains(stderr, "omits worktree changes it did not cite: outside.txt") {
		t.Fatalf("missing uncited warning: %q", stderr)
	}
	items := verifyItems(t, value)
	if len(items) != 1 {
		t.Fatalf("verify items=%v, want the one authorized check", items)
	}
	assertVerified(t, items[0], 7, "go version")
	if _, err := os.Lstat(sentinel); !os.IsNotExist(err) {
		t.Fatalf("report content ran a command: sentinel err=%v", err)
	}

	// The claim and the audit's once marker keep the second settle from
	// running either again.
	out2, _, _, code2 := f.run(t)
	if code2 != 0 {
		t.Fatalf("second wait exit=%d", code2)
	}
	value2 := verifyDoneLine(t, out2)
	if _, ok := value2["verify"]; ok {
		t.Fatalf("the authorized check ran twice: %v", value2)
	}
	if value2["uncited_changed"] != nil {
		t.Fatalf("the file claims ran twice: %v", value2)
	}
}

// evidenceSource is the recorded worktree file the references point into:
// line 3 defines TestAlpha and line 6 defines TestBeta.
const evidenceSource = "package alpha\n\nfunc TestAlpha(t *testing.T) {\n}\n\nfunc TestBeta(t *testing.T) {\n}\n"

// evidenceReport is the report of the accepted-dispatch case: two entries that
// verify, three contradictions (mismatch, missing line, missing file), one
// malformed entry and one mutation reference.
var evidenceReport = "# Report\n\n" +
	"## Files changed\n" +
	"- `alpha_test.go; touch SENTINEL`\n" +
	"- `$(touch SENTINEL)`\n\n" +
	"## Tests and checks\n\n" +
	"- Test reference: `alpha_test.go:3` → `TestAlpha`\n" +
	"- Test reference: `alpha_test.go:3` → `TestBeta`\n" +
	"- Test reference: `alpha_test.go:99` → `TestAny`\n" +
	"- Test reference: `missing.go:1` → `TestMissing`\n" +
	"- Test reference: `broken`\n\n" +
	"## Mutations\n\n" +
	"- Mutation reference: `alpha_test.go:6`\n"

// evidenceOneReference is the report of the identity cases: one reference that
// verifies only under the accepted dispatch identity.
const evidenceOneReference = "# Report\n\n## Tests and checks\n\n- Test reference: `alpha_test.go:3` → `TestAlpha`\n"

// evidenceWaitFixture is a settled implementer task with a real Git worktree,
// a dispatch-shaped sidecar and a task-report pointer. Its metadata defaults
// to an accepted dispatch whose stable task report the sidecar records.
type evidenceWaitFixture struct {
	*verifyFixture
	t       *testing.T
	home    string
	repo    string
	head    string
	sidecar string
	stable  string
}

func newEvidenceWaitFixture(t *testing.T) *evidenceWaitFixture {
	t.Helper()
	if _, err := exec.LookPath("go"); err != nil {
		t.Skip("the go command is not on PATH")
	}
	gitPath, err := exec.LookPath("git")
	if err != nil {
		t.Skip("git is not installed")
	}
	resetVerifyConfigWarned(t)
	f := newVerifyFixture(t, metricsImplementerRoster, "# Report\n\nNo references here.\n", "")
	ev := &evidenceWaitFixture{
		verifyFixture: f,
		t:             t,
		home:          filepath.Join(f.base, "home"),
		repo:          filepath.Join(f.base, "repo"),
		sidecar:       filepath.Join(f.sd, "briefs", "worker.dispatch.json"),
		stable:        filepath.Join(f.sd, "reports", "worker.task.md"),
	}
	for _, dir := range []string{ev.home, ev.repo, filepath.Dir(ev.sidecar)} {
		if err := os.MkdirAll(dir, 0o700); err != nil {
			t.Fatal(err)
		}
	}
	observeGit(t, ev.home, ev.repo, "init", "-q", "-b", "main")
	if err := os.WriteFile(filepath.Join(ev.repo, "alpha_test.go"), []byte(evidenceSource), 0o600); err != nil {
		t.Fatal(err)
	}
	observeGit(t, ev.home, ev.repo, "add", "-A")
	observeGit(t, ev.home, ev.repo, "commit", "-q", "-m", "fixture")
	ev.head = observeGit(t, ev.home, ev.repo, "rev-parse", "HEAD")
	// The audit's own Git commands run with the fixture env.
	f.env["PATH"] = f.env["PATH"] + string(os.PathListSeparator) + filepath.Dir(gitPath)
	f.env["HOME"], f.env["USERPROFILE"], f.env["XDG_CONFIG_HOME"] = ev.home, ev.home, ev.home
	f.env["GIT_CONFIG_NOSYSTEM"] = "1"
	if runtime.GOOS == "windows" {
		f.env["SystemRoot"] = testutil.HostSystemRoot()
	}
	ev.writeSidecar()
	ev.writePointer(f.report, ev.stable)
	return ev
}

// writeSidecar writes the dispatch sidecar, later overrides replacing the
// defaults (a repeated jsonjs key keeps its first position and takes the new
// value).
func (f *evidenceWaitFixture) writeSidecar(overrides ...any) {
	f.t.Helper()
	pairs := []any{
		"version", 1, "kind", "claude",
		"submission", "accepted", "arrival", "queued",
		"task_report", f.stable, "role", "implementer",
		"git_tree", f.repo, "git_head", f.head, "git_branch", "main",
	}
	if err := os.WriteFile(f.sidecar, []byte(jsonjs.Stringify(jsonjs.O(append(pairs, overrides...)...))+"\n"), 0o600); err != nil {
		f.t.Fatal(err)
	}
}

// writePointer writes the current task-report pointer the way dispatch does.
func (f *evidenceWaitFixture) writePointer(current, stable string, overrides ...any) {
	f.t.Helper()
	pairs := []any{"version", 1, "task_report", stable, "current", current, "history", []any{}, "role", "implementer"}
	if err := taskreport.WriteTaskReportPointer(f.sd, "worker", jsonjs.O(append(pairs, overrides...)...)); err != nil {
		f.t.Fatal(err)
	}
}

// writeBrief writes the composed brief with the Verify: lines under test.
func (f *evidenceWaitFixture) writeBrief(verifyLines string) {
	f.t.Helper()
	if err := os.WriteFile(filepath.Join(f.sd, "briefs", "worker.md"), []byte(verifyBrief(f.repo, verifyLines)), 0o600); err != nil {
		f.t.Fatal(err)
	}
}

func (f *evidenceWaitFixture) writeReport(body string) {
	f.t.Helper()
	if err := os.WriteFile(f.report, []byte(body), 0o600); err != nil {
		f.t.Fatal(err)
	}
}

// evidenceField returns the evidence_references object of a done line.
func evidenceField(t *testing.T, value map[string]any) map[string]any {
	t.Helper()
	field, ok := value["evidence_references"].(map[string]any)
	if !ok {
		t.Fatalf("wait line has no evidence_references object: %v", value)
	}
	return field
}

// evidenceResults returns the fixed result words of the checks in order.
func evidenceResults(t *testing.T, field map[string]any) []string {
	t.Helper()
	raw, ok := field["checks"].([]any)
	if !ok {
		t.Fatalf("checks is not an array: %v", field)
	}
	out := make([]string, 0, len(raw))
	for _, entry := range raw {
		check, ok := entry.(map[string]any)
		if !ok {
			t.Fatalf("check is not an object: %v", entry)
		}
		result, _ := check["result"].(string)
		out = append(out, result)
	}
	return out
}

// countEvidenceAudits wraps the audit seam with a counter, restored at the end
// of the test: a check that must not run proves it by never reaching the seam.
func countEvidenceAudits(t *testing.T) *int {
	t.Helper()
	calls := 0
	original := auditSettledEvidence
	t.Cleanup(func() { auditSettledEvidence = original })
	auditSettledEvidence = func(sd string, refs reportscan.EvidenceReferenceSet, identity gittree.EvidenceIdentity, env platform.Env) gittree.EvidenceAudit {
		calls++
		return original(sd, refs, identity, env)
	}
	return &calls
}

// runObserve drives the --observe probe of waitFor and returns its stdout,
// stderr and exit code.
func (f *evidenceWaitFixture) runObserve() (string, string, int) {
	f.t.Helper()
	var stdout, stderr bytes.Buffer
	oldOut, oldErr := platform.Stdout, platform.Stderr
	platform.Stdout, platform.Stderr = &stdout, &stderr
	code := waitFor([]string{"worker"}, f.sd, f.ctx, f.env, 5000, false, true, "")
	platform.Stdout, platform.Stderr = oldOut, oldErr
	return stdout.String(), stderr.String(), code
}

func TestWaitEvidenceReferences(t *testing.T) {
	t.Run("accepted dispatch checks references and keeps Verify once", func(t *testing.T) {
		f := newEvidenceWaitFixture(t)
		f.writeBrief("Verify: go version → go version")
		sentinel := filepath.Join(t.TempDir(), "report-command-ran")
		f.writeReport(strings.ReplaceAll(evidenceReport, "SENTINEL", sentinel))

		out, stderr, _, code := f.run(t)
		if code != 0 {
			t.Fatalf("wait exit=%d out=%s stderr=%s", code, out, stderr)
		}
		value := verifyDoneLine(t, out)
		if value["status"] != "done" {
			t.Fatalf("status changed: %v", value)
		}
		want := map[string]any{
			"checks": []any{
				map[string]any{"report_line": float64(9), "kind": "test", "path": "alpha_test.go", "line": float64(3), "result": "verified"},
				map[string]any{"report_line": float64(10), "kind": "test", "path": "alpha_test.go", "line": float64(3), "result": "test-name-mismatch"},
				map[string]any{"report_line": float64(11), "kind": "test", "path": "alpha_test.go", "line": float64(99), "result": "line-not-found"},
				map[string]any{"report_line": float64(12), "kind": "test", "path": "missing.go", "line": float64(1), "result": "file-not-found"},
				map[string]any{"report_line": float64(17), "kind": "mutation", "path": "alpha_test.go", "line": float64(6), "result": "verified"},
			},
			"malformed_lines": []any{float64(13)},
			"truncated":       false,
		}
		if got := evidenceField(t, value); !reflect.DeepEqual(got, want) {
			t.Fatalf("evidence_references = %v\nwant %v", got, want)
		}
		for _, part := range []string{
			"line 10: test-name-mismatch",
			"line 11: line-not-found",
			"line 12: file-not-found",
			"malformed evidence reference line(s) (line 13)",
		} {
			if !strings.Contains(stderr, part) {
				t.Fatalf("stderr %q lacks %q", stderr, part)
			}
		}
		if strings.Contains(stderr, "package alpha") {
			t.Fatalf("a warning quoted the source: %q", stderr)
		}
		items := verifyItems(t, value)
		if len(items) != 1 {
			t.Fatalf("verify items=%v, want the one authorized check", items)
		}
		assertVerified(t, items[0], 7, "go version")
		if _, err := os.Lstat(sentinel); !os.IsNotExist(err) {
			t.Fatalf("report content ran a command: sentinel err=%v", err)
		}
	})

	t.Run("truncated entries stay nonfatal", func(t *testing.T) {
		f := newEvidenceWaitFixture(t)
		var body strings.Builder
		body.WriteString("# Report\n\n## Mutations\n\n")
		for i := 0; i < 65; i++ {
			body.WriteString("- Mutation reference: `alpha_test.go:3`\n")
		}
		f.writeReport(body.String())

		out, stderr, _, code := f.run(t)
		if code != 0 {
			t.Fatalf("wait exit=%d out=%s stderr=%s", code, out, stderr)
		}
		value := verifyDoneLine(t, out)
		if value["status"] != "done" {
			t.Fatalf("status changed: %v", value)
		}
		field := evidenceField(t, value)
		if results := evidenceResults(t, field); len(results) != 64 {
			t.Fatalf("checks = %d, want the 64 processed entries", len(results))
		}
		if field["truncated"] != true {
			t.Fatalf("truncated = %v, want true", field["truncated"])
		}
		if !strings.Contains(stderr, "more evidence reference entries") {
			t.Fatalf("stderr %q lacks the truncation warning", stderr)
		}
	})

	t.Run("legacy report is silent", func(t *testing.T) {
		calls := countEvidenceAudits(t)
		f := newEvidenceWaitFixture(t)
		f.writeReport("# Report\n\nJust prose, no references.\n")

		out, stderr, _, code := f.run(t)
		if code != 0 {
			t.Fatalf("wait exit=%d stderr=%s", code, stderr)
		}
		value := verifyDoneLine(t, out)
		if _, has := value["evidence_references"]; has {
			t.Fatalf("a legacy report gained the field: %v", value)
		}
		if *calls != 0 {
			t.Fatalf("a legacy report ran %d evidence audits", *calls)
		}
		if strings.Contains(stderr, "evidence reference") {
			t.Fatalf("a legacy report warned: %q", stderr)
		}
	})

	t.Run("observe mode is silent", func(t *testing.T) {
		calls := countEvidenceAudits(t)
		f := newEvidenceWaitFixture(t)
		f.writeReport(evidenceOneReference)

		out, stderr, code := f.runObserve()
		if code != 0 {
			t.Fatalf("observe exit=%d stderr=%s", code, stderr)
		}
		if !strings.Contains(out, `"observe":true`) {
			t.Fatalf("observe line %q, want the observe marker", out)
		}
		if strings.Contains(out, "evidence_references") {
			t.Fatalf("observe line carries the field: %q", out)
		}
		if *calls != 0 {
			t.Fatalf("observe ran %d evidence audits", *calls)
		}
	})

	t.Run("identity refusals abstain", func(t *testing.T) {
		f := newEvidenceWaitFixture(t)
		f.writeReport(evidenceOneReference)
		other := filepath.Join(f.sd, "reports", "other.md")
		otherTask := filepath.Join(f.sd, "reports", "other.task.md")
		cases := []struct {
			name   string
			mutate func()
		}{
			{"pointer names another report", func() { f.writePointer(other, f.stable) }},
			{"pointer stable report differs", func() { f.writePointer(f.report, otherTask) }},
			{"pointer has no role", func() { f.writePointer(f.report, f.stable, "role", "") }},
			{"sidecar task report differs", func() { f.writeSidecar("task_report", otherTask) }},
			// Another edit role, so only the identity comparison refuses it.
			{"sidecar role differs", func() { f.writeSidecar("role", "critical-implementer") }},
			{"sidecar submission not accepted", func() { f.writeSidecar("submission", "attempted") }},
			{"sidecar arrival not received", func() { f.writeSidecar("arrival", "not-received") }},
			{"sidecar is gone", func() {
				if err := os.Remove(f.sidecar); err != nil {
					t.Fatal(err)
				}
			}},
			{"sidecar is malformed", func() {
				if err := os.WriteFile(f.sidecar, []byte("{"), 0o600); err != nil {
					t.Fatal(err)
				}
			}},
		}
		for _, tc := range cases {
			t.Run(tc.name, func(t *testing.T) {
				f.writeSidecar()
				f.writePointer(f.report, f.stable)
				tc.mutate()
				out, stderr, _, code := f.run(t)
				if code != 0 {
					t.Fatalf("wait exit=%d out=%s stderr=%s", code, out, stderr)
				}
				value := verifyDoneLine(t, out)
				if value["status"] != "done" {
					t.Fatalf("status changed: %v", value)
				}
				if got := evidenceResults(t, evidenceField(t, value)); !reflect.DeepEqual(got, []string{"not-checked"}) {
					t.Fatalf("results = %v, want one not-checked", got)
				}
				if strings.Contains(stderr, "did not check out") {
					t.Fatalf("an abstention warned: %q", stderr)
				}
			})
		}
	})

	t.Run("scratch metadata", func(t *testing.T) {
		f := newEvidenceWaitFixture(t)
		f.env["TMPDIR"] = filepath.Join(f.base, "tmp")
		if err := os.MkdirAll(f.env["TMPDIR"], 0o700); err != nil {
			t.Fatal(err)
		}
		scratch, err := core.PrivateScratchReports(f.env, "ws", core.ScratchCreate)
		if err != nil {
			t.Fatal(err)
		}
		stem := "worker-20261207T160000"
		scratchReport := filepath.Join(scratch, stem+".md")
		scratchSidecar := filepath.Join(scratch, stem+".dispatch.json")
		foreignSidecar := filepath.Join(f.sd, "briefs", stem+".dispatch.json")
		if err := os.WriteFile(scratchReport, []byte(evidenceOneReference), 0o600); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(scratch, stem+".brief.md"), []byte(verifyBrief(f.repo, "")), 0o600); err != nil {
			t.Fatal(err)
		}
		writeScratchSidecar := func(path string, overrides ...any) {
			t.Helper()
			pairs := []any{
				"version", 1, "kind", "claude",
				"submission", "accepted", "arrival", "queued",
				"task_report", f.stable, "role", "implementer",
				"git_tree", f.repo, "git_head", f.head, "git_branch", "main",
			}
			if err := os.WriteFile(path, []byte(jsonjs.Stringify(jsonjs.O(append(pairs, overrides...)...))+"\n"), 0o600); err != nil {
				t.Fatal(err)
			}
		}
		writeScratchSidecar(scratchSidecar)
		// The settled report and its pointer are the scratch ones now.
		f.report = scratchReport
		if err := os.WriteFile(core.LastReportPath(f.sd, "worker"), []byte(scratchReport+"\n"), 0o600); err != nil {
			t.Fatal(err)
		}
		f.writePointer(scratchReport, f.stable)

		out, stderr, _, code := f.run(t)
		if code != 0 {
			t.Fatalf("wait exit=%d out=%s stderr=%s", code, out, stderr)
		}
		if got := evidenceResults(t, evidenceField(t, verifyDoneLine(t, out))); !reflect.DeepEqual(got, []string{"verified"}) {
			t.Fatalf("scratch metadata results = %v, want verified", got)
		}

		// A first-candidate sidecar of another dispatch refuses the identity:
		// the matching scratch one is never a fallback.
		writeScratchSidecar(foreignSidecar, "task_report", filepath.Join(f.sd, "reports", "foreign.task.md"))
		out, stderr, _, code = f.run(t)
		if code != 0 {
			t.Fatalf("wait exit=%d out=%s stderr=%s", code, out, stderr)
		}
		if got := evidenceResults(t, evidenceField(t, verifyDoneLine(t, out))); !reflect.DeepEqual(got, []string{"not-checked"}) {
			t.Fatalf("foreign metadata results = %v, want not-checked", got)
		}
	})
}
