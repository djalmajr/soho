package cli

import (
	"bytes"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/djalmajr/soho/internal/dispatch"
	"github.com/djalmajr/soho/internal/platform"
	waitpkg "github.com/djalmajr/soho/internal/wait"
)

// guardWorkflow is the committed workflow whose always() guard the fixtures
// remove: the `if:` line is old-side line 5.
const guardWorkflow = "name: e2e\non: push\njobs:\n  e2e:\n    if: ${{ always() }}\n    runs-on: ubuntu-latest\n    steps:\n      - run: echo ok\n"

const guardWorkflowPath = ".github/workflows/e2e.yaml"

// guardTests is the committed test file: the fixtures skip the test of line 1
// and remove the test of line 2.
const guardTests = "test('login', run);\ntest('logout', run);\nrun();\n"

const guardTestsWeakened = "test.skip('login', run);\nrun();\n"

const guardTestsPath = "e2e/login.test.ts"

const guardCombinedReport = "findings: 0 (P0 0, P1 0, P2 0, P3 0) | verdict: pass\n\n" +
	"## Mutations\n\n- Mutation reference: `" + guardWorkflowPath + ":1`\n"

// guardWaitFixture is one dispatchArrivalFixture over a real Git worktree with
// a committed workflow guard and the sidecar origin a real --no-wait dispatch
// captured for the report under test.
type guardWaitFixture struct {
	*dispatchArrivalFixture
	composed string
	sidecar  string
	report   string
	marker   string
	workflow string
	tests    string
}

func newGuardWaitFixture(t *testing.T) *guardWaitFixture {
	t.Helper()
	return dispatchGuardRepo(t, newGuardRepo(t))
}

// dispatchGuardRepo runs the real --no-wait dispatch over a prepared repository.
func dispatchGuardRepo(t *testing.T, g *guardWaitFixture) *guardWaitFixture {
	t.Helper()
	composed, report := firstDispatch(t, g.dispatchArrivalFixture)
	g.composed = composed
	g.sidecar = dispatch.DispatchSidecar(composed)
	g.report = report
	assertDispatchOrigin(t, g.root, g.sidecar)
	body, err := os.ReadFile(filepath.Join(g.root, ".git", snapshotOriginMarker))
	if err != nil {
		t.Fatal(err)
	}
	g.marker = strings.TrimSpace(string(body))
	return g
}

// newGuardRepo prepares the real Git worktree, the committed workflow guard
// and the brief, without dispatching.
func newGuardRepo(t *testing.T) *guardWaitFixture {
	t.Helper()
	f := newDispatchArrivalFixture(t, "idle", 1, 2, "", "0")
	clearDispatchGitEnv(f.env)
	f.env["PATH"] += string(os.PathListSeparator) + guardFixtureGitDir(t)
	f.env["SOHO_PROMPT_CHECK_SECONDS"] = "0"
	f.env["SOHO_WAIT_POLL_MS"] = "1"
	f.env["SOHO_SETTLED_GRACE"] = "0"
	f.env["SOHO_PRESSURE_REFUSE"], f.env["SOHO_PRESSURE_WARN"] = "off", "off"
	f.env["SOHO_METRICS"] = "off"
	headInit(t, f.env, f.root)
	workflow := filepath.Join(f.root, filepath.FromSlash(guardWorkflowPath))
	if err := os.MkdirAll(filepath.Dir(workflow), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(workflow, []byte(guardWorkflow), 0o600); err != nil {
		t.Fatal(err)
	}
	tests := filepath.Join(f.root, filepath.FromSlash(guardTestsPath))
	if err := os.MkdirAll(filepath.Dir(tests), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(tests, []byte(guardTests), 0o600); err != nil {
		t.Fatal(err)
	}
	headGit(t, f.env, f.root, "add", guardWorkflowPath, guardTestsPath)
	headGit(t, f.env, f.root, "commit", "-m", "ci workflow")
	// The workflow is Owned so the independent diff audit stays quiet and the
	// only warning under test is the behavior guard advisory.
	brief := "# Goal\n\nGuard the workflow.\n\n# Owned files\n\n- `" + guardWorkflowPath + "`\n- `" + guardTestsPath + "`\n\n# Report\n\ndone\n"
	if err := os.WriteFile(f.brief, []byte(brief), 0o600); err != nil {
		t.Fatal(err)
	}
	return &guardWaitFixture{dispatchArrivalFixture: f, workflow: workflow, tests: tests}
}

// weakenTests skips one committed test and removes the other.
func (g *guardWaitFixture) weakenTests(t *testing.T) {
	t.Helper()
	if err := os.WriteFile(g.tests, []byte(guardTestsWeakened), 0o600); err != nil {
		t.Fatal(err)
	}
}

// assertWeakenedTests proves the exact JSON of the two entries, field order
// included, after the given guard entries, and the one warning.
func assertWeakenedTests(t *testing.T, out, stderr, guards, warning string) {
	t.Helper()
	want := `"behavior_changes_omitted":[` + guards +
		`{"path":"` + guardTestsPath + `","old_line":2,"category":"test removed"},` +
		`{"path":"` + guardTestsPath + `","new_line":1,"category":"test skipped"}]`
	if !strings.Contains(out, want) {
		t.Fatalf("settlement = %s, want %s", out, want)
	}
	line := "soho: warning: report of 'worker' omits " + warning + " from ## Behavior changes"
	if warningLines(stderr, line) != 1 || strings.Count(stderr, "## Behavior changes") != 1 {
		t.Fatalf("stderr = %s, want only %q", stderr, line)
	}
	for _, forbidden := range []string{guardTestsPath, "login", "logout"} {
		if strings.Contains(stderr, forbidden) {
			t.Fatalf("stderr leaks %q:\n%s", forbidden, stderr)
		}
	}
}

// removeGuard deletes the always() condition from the committed workflow in
// the worktree, so the dispatch baseline still holds it.
func (g *guardWaitFixture) removeGuard(t *testing.T) {
	t.Helper()
	body := strings.Replace(guardWorkflow, "    if: ${{ always() }}\n", "", 1)
	if body == guardWorkflow {
		t.Fatal("the fixture guard was not removed")
	}
	if err := os.WriteFile(g.workflow, []byte(body), 0o600); err != nil {
		t.Fatal(err)
	}
}

func (g *guardWaitFixture) writeReport(t *testing.T, text string) {
	t.Helper()
	if err := os.WriteFile(g.report, []byte(text), 0o600); err != nil {
		t.Fatal(err)
	}
}

func (g *guardWaitFixture) runWait(t *testing.T, extra ...string) (int, string, string) {
	t.Helper()
	args := append([]string{"wait", "worker", "--timeout", "10s"}, extra...)
	return reopenDispatchRun(t, g.env, args...)
}

type guardOmission struct {
	Path     string `json:"path"`
	OldLine  int    `json:"old_line"`
	Category string `json:"category"`
}

type guardWaitLine struct {
	Agent   string          `json:"agent"`
	Status  string          `json:"status"`
	Observe bool            `json:"observe"`
	Omitted []guardOmission `json:"behavior_changes_omitted"`
}

type guardDispatchLine struct {
	WaitStatus  string          `json:"wait_status"`
	DuplicateOf string          `json:"duplicate_of"`
	Omitted     []guardOmission `json:"behavior_changes_omitted"`
}

func parseGuardWaitLine(t *testing.T, out string) guardWaitLine {
	t.Helper()
	var line guardWaitLine
	if err := json.Unmarshal([]byte(strings.TrimSpace(out)), &line); err != nil {
		t.Fatalf("wait JSON %q: %v", out, err)
	}
	return line
}

func parseGuardDispatchLine(t *testing.T, out string) guardDispatchLine {
	t.Helper()
	var line guardDispatchLine
	if err := json.Unmarshal([]byte(strings.TrimSpace(out)), &line); err != nil {
		t.Fatalf("dispatch JSON %q: %v", out, err)
	}
	return line
}

// assertGuardOmissionEntry proves the forwarded field is exactly the removed
// workflow guard, in that order.
func assertGuardOmissionEntry(t *testing.T, omitted []guardOmission) {
	t.Helper()
	if len(omitted) != 1 || omitted[0].Path != guardWorkflowPath || omitted[0].OldLine != 5 || omitted[0].Category != "always()" {
		t.Fatalf("behavior_changes_omitted = %+v, want one %s:5 always()", omitted, guardWorkflowPath)
	}
}

// assertGuardWarning proves the one summary warning is present exactly once.
func assertGuardWarning(t *testing.T, stderr string) {
	t.Helper()
	want := "soho: warning: report of 'worker' omits 1 removed behavior guard from ## Behavior changes"
	if got := warningLines(stderr, want); got != 1 {
		t.Fatalf("summary warning lines = %d, want exactly one %q in stderr:\n%s", got, want, stderr)
	}
}

// assertGuardOmission proves the done line carries exactly the expected removed
// guard and that the summary warning is present once.
func assertGuardOmission(t *testing.T, out, stderr string) {
	t.Helper()
	line := parseGuardWaitLine(t, out)
	if line.Agent != "worker" || line.Status != "done" {
		t.Fatalf("wait line = %+v, want agent worker status done", line)
	}
	assertGuardOmissionEntry(t, line.Omitted)
	assertGuardWarning(t, stderr)
}

// Assert the other audit and the verdict from the very same settlement. A
// dropped forwarding key or an audit that replaces the other field fails here.
func assertGuardEvidence(t *testing.T, out string) {
	t.Helper()
	type referenceCheck struct {
		ReportLine int    `json:"report_line"`
		Kind       string `json:"kind"`
		Path       string `json:"path"`
		Line       int    `json:"line"`
		Result     string `json:"result"`
	}
	var line struct {
		Verdict          string `json:"verdict"`
		EffectiveVerdict string `json:"verdict_effective"`
		Evidence         struct {
			Checks         []referenceCheck `json:"checks"`
			MalformedLines []int            `json:"malformed_lines"`
			Truncated      bool             `json:"truncated"`
		} `json:"evidence_references"`
	}
	if err := json.Unmarshal([]byte(out), &line); err != nil {
		t.Fatalf("settlement JSON %q: %v", out, err)
	}
	if line.Verdict != "pass" || line.EffectiveVerdict != "pass" {
		t.Fatalf("verdict = %q effective = %q, want pass for both: %s", line.Verdict, line.EffectiveVerdict, out)
	}
	want := referenceCheck{ReportLine: 5, Kind: "mutation", Path: guardWorkflowPath, Line: 1, Result: "verified"}
	evidence := line.Evidence
	if len(evidence.Checks) != 1 || evidence.Checks[0] != want || len(evidence.MalformedLines) != 0 || evidence.Truncated {
		t.Fatalf("evidence_references = %+v, want the one verified check %+v", evidence, want)
	}
}

// assertNoGuardOmission proves neither the field nor the warning appears.
func assertNoGuardOmission(t *testing.T, out, stderr string) {
	t.Helper()
	if strings.Contains(out, "behavior_changes_omitted") {
		t.Fatalf("unexpected behavior_changes_omitted in %q", out)
	}
	if strings.Contains(stderr, "removed behavior guard") {
		t.Fatalf("unexpected behavior guard warning in stderr:\n%s", stderr)
	}
}

func warningLines(stderr, want string) int {
	count := 0
	for _, line := range strings.Split(stderr, "\n") {
		if line == want {
			count++
		}
	}
	return count
}

// assertNoGuardLeak proves the warning channel never carries the patch text,
// the origin marker or the path: only the agent and the count are disclosed.
func assertNoGuardLeak(t *testing.T, g *guardWaitFixture, stderr string) {
	t.Helper()
	for _, forbidden := range []string{guardWorkflowPath, "if: ${{ always() }}", g.marker} {
		if strings.Contains(stderr, forbidden) {
			t.Fatalf("stderr leaks %q:\n%s", forbidden, stderr)
		}
	}
}

// TestWaitBehaviorGuard drives the real CLI entry points: a real Git worktree
// with a committed workflow guard, a dispatch-captured sidecar origin and the
// existing fake transport only to drive settlement.
func TestWaitBehaviorGuard(t *testing.T) {
	t.Run("an omitted guard warns once alongside verified evidence", func(t *testing.T) {
		g := newGuardWaitFixture(t)
		g.removeGuard(t)
		g.writeReport(t, guardCombinedReport)
		code, out, stderr := g.runWait(t)
		if code != 0 {
			t.Fatalf("wait = %d, want 0; out=%s stderr=%s", code, out, stderr)
		}
		assertGuardOmission(t, out, stderr)
		assertGuardEvidence(t, out)
		assertNoGuardLeak(t, g, stderr)
		// No permanent warning marker: a new invocation audits the same
		// then-current evidence again and warns again.
		code, out, stderr = g.runWait(t)
		if code != 0 {
			t.Fatalf("second wait = %d, want 0; out=%s stderr=%s", code, out, stderr)
		}
		assertGuardOmission(t, out, stderr)
		assertGuardEvidence(t, out)
	})

	t.Run("a literal correct citation is silent", func(t *testing.T) {
		g := newGuardWaitFixture(t)
		g.removeGuard(t)
		g.writeReport(t, "# Report\n\n## Behavior changes\n\n- `"+guardWorkflowPath+":5`: removed the always() condition\n")
		code, out, stderr := g.runWait(t)
		if code != 0 {
			t.Fatalf("wait = %d, want 0; out=%s stderr=%s", code, out, stderr)
		}
		assertNoGuardOmission(t, out, stderr)
	})

	t.Run("undisclosed weakened tests warn", func(t *testing.T) {
		g := newGuardWaitFixture(t)
		g.weakenTests(t)
		g.writeReport(t, guardCombinedReport)
		code, out, stderr := g.runWait(t)
		if code != 0 {
			t.Fatalf("wait = %d, want 0; out=%s stderr=%s", code, out, stderr)
		}
		assertWeakenedTests(t, out, stderr, "", "2 disabled or removed tests")
		assertGuardEvidence(t, out)
	})

	t.Run("a guard and tests are counted apart", func(t *testing.T) {
		g := newGuardWaitFixture(t)
		g.removeGuard(t)
		g.weakenTests(t)
		g.writeReport(t, guardCombinedReport)
		code, out, stderr := g.runWait(t)
		if code != 0 {
			t.Fatalf("wait = %d, want 0; out=%s stderr=%s", code, out, stderr)
		}
		assertWeakenedTests(t, out, stderr, `{"path":"`+guardWorkflowPath+`","old_line":5,"category":"always()"},`, "1 removed behavior guard and 2 disabled or removed tests")
	})

	t.Run("tests without a guard check say so", func(t *testing.T) {
		g := newGuardRepo(t)
		// 129 removed conditions pass the cap of the guard batch.
		many := filepath.Join(g.root, "many.go")
		if err := os.WriteFile(many, []byte("package a\n"+strings.Repeat("if x {\n}\n", 129)), 0o600); err != nil {
			t.Fatal(err)
		}
		headGit(t, g.env, g.root, "add", "many.go")
		headGit(t, g.env, g.root, "commit", "-m", "many guards")
		dispatchGuardRepo(t, g)
		if err := os.Remove(many); err != nil {
			t.Fatal(err)
		}
		g.weakenTests(t)
		g.writeReport(t, guardCombinedReport)
		code, out, stderr := g.runWait(t)
		if code != 0 {
			t.Fatalf("wait = %d, want 0; out=%s stderr=%s", code, out, stderr)
		}
		if want := "soho: warning: report of 'worker' omits 2 disabled or removed tests from ## Behavior changes; the removed behavior guards were not checked"; warningLines(stderr, want) != 1 {
			t.Fatalf("stderr = %s, want %q; out=%s", stderr, want, out)
		}
	})

	t.Run("guards without a test check say so", func(t *testing.T) {
		g := newGuardRepo(t)
		// A test file past the byte cap of the audit stops its test part.
		big := filepath.Join(g.root, "big.test.ts")
		body := "// " + strings.Repeat("x", 1<<20) + "\n"
		if err := os.WriteFile(big, []byte(body), 0o600); err != nil {
			t.Fatal(err)
		}
		headGit(t, g.env, g.root, "add", "big.test.ts")
		headGit(t, g.env, g.root, "commit", "-m", "big test file")
		dispatchGuardRepo(t, g)
		if err := os.WriteFile(big, []byte(body+"run();\n"), 0o600); err != nil {
			t.Fatal(err)
		}
		g.writeReport(t, guardCombinedReport)
		code, out, stderr := g.runWait(t)
		if code != 0 || strings.Contains(stderr, "not checked") || strings.Contains(out, "behavior_changes_omitted") {
			t.Fatalf("wait = %d, want a silent 0 without an entry; out=%s stderr=%s", code, out, stderr)
		}
		g.removeGuard(t)
		code, out, stderr = g.runWait(t)
		if code != 0 {
			t.Fatalf("wait = %d, want 0; out=%s stderr=%s", code, out, stderr)
		}
		assertGuardOmissionEntry(t, parseGuardWaitLine(t, out).Omitted)
		if want := "soho: warning: report of 'worker' omits 1 removed behavior guard from ## Behavior changes; the tests were not checked"; warningLines(stderr, want) != 1 {
			t.Fatalf("stderr = %s, want %q; out=%s", stderr, want, out)
		}
	})

	t.Run("disclosed tests are silent and one omission is singular", func(t *testing.T) {
		g := newGuardWaitFixture(t)
		g.weakenTests(t)
		disclosed := "# Report\n\n## Behavior changes\n\n- `" + guardTestsPath + ":2`: removed, the page is gone\n"
		g.writeReport(t, disclosed)
		_, out, stderr := g.runWait(t)
		if want := "soho: warning: report of 'worker' omits 1 disabled or removed test from ## Behavior changes"; warningLines(stderr, want) != 1 {
			t.Fatalf("stderr = %s, want %q; out=%s", stderr, want, out)
		}
		g.writeReport(t, disclosed+"- `"+guardTestsPath+":1`: skipped, the login server is down\n")
		code, out, stderr := g.runWait(t)
		if code != 0 || strings.Contains(out, "behavior_changes_omitted") || strings.Contains(stderr, "## Behavior changes") {
			t.Fatalf("wait = %d, want a silent 0; out=%s stderr=%s", code, out, stderr)
		}
	})

	t.Run("the blocking dispatch reports weakened tests", func(t *testing.T) {
		g := newGuardRepo(t)
		result := runBlockingGuardDispatch(t, g, func(t *testing.T, report string) {
			g.weakenTests(t)
			if err := os.WriteFile(report, []byte(guardCombinedReport), 0o600); err != nil {
				t.Fatal(err)
			}
		})
		if result.code != 0 || dispatchOutputStatus(t, result.out) != "done" {
			t.Fatalf("blocking dispatch = %d, want 0 done; out=%s stderr=%s", result.code, result.out, result.stderr)
		}
		assertWeakenedTests(t, result.out, result.stderr, "", "2 disabled or removed tests")
	})

	t.Run("observe neither audits nor settles", func(t *testing.T) {
		g := newGuardWaitFixture(t)
		g.removeGuard(t)
		g.writeReport(t, "# Report\n\nNo behavior changes.\n")
		code, out, stderr := g.runWait(t, "--observe")
		if code != 0 {
			t.Fatalf("observe = %d, want 0; out=%s stderr=%s", code, out, stderr)
		}
		line := parseGuardWaitLine(t, out)
		if line.Status != "done" || !line.Observe {
			t.Fatalf("observe line = %+v, want status done observe true", line)
		}
		assertNoGuardOmission(t, out, stderr)
		// The report is still unsettled: the regular caller settles it and
		// publishes the advisory.
		code, out, stderr = g.runWait(t)
		if code != 0 {
			t.Fatalf("regular wait = %d, want 0; out=%s stderr=%s", code, out, stderr)
		}
		assertGuardOmission(t, out, stderr)
	})

	t.Run("a legacy sidecar without an origin is silent", func(t *testing.T) {
		g := newGuardWaitFixture(t)
		g.removeGuard(t)
		raw, err := os.ReadFile(g.sidecar)
		if err != nil {
			t.Fatal(err)
		}
		var side map[string]any
		if err := json.Unmarshal(raw, &side); err != nil {
			t.Fatal(err)
		}
		delete(side, "git_worktree_origin")
		data, err := json.Marshal(side)
		if err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(g.sidecar, data, 0o600); err != nil {
			t.Fatal(err)
		}
		g.writeReport(t, "# Report\n\nNo behavior changes.\n")
		code, out, stderr := g.runWait(t)
		if code != 0 {
			t.Fatalf("wait = %d, want 0; out=%s stderr=%s", code, out, stderr)
		}
		assertNoGuardOmission(t, out, stderr)
	})

	for _, tc := range []struct {
		name string
		act  func(t *testing.T, marker string)
	}{
		{"a missing origin marker is silent", func(t *testing.T, marker string) {
			if err := os.Remove(marker); err != nil {
				t.Fatal(err)
			}
		}},
		{"a changed origin marker is silent", func(t *testing.T, marker string) {
			if err := os.WriteFile(marker, []byte(strings.Repeat("e", 64)+"\n"), 0o600); err != nil {
				t.Fatal(err)
			}
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			g := newGuardWaitFixture(t)
			g.removeGuard(t)
			tc.act(t, filepath.Join(g.root, ".git", snapshotOriginMarker))
			g.writeReport(t, "# Report\n\nNo behavior changes.\n")
			code, out, stderr := g.runWait(t)
			if code != 0 {
				t.Fatalf("wait = %d, want 0; out=%s stderr=%s", code, out, stderr)
			}
			assertNoGuardOmission(t, out, stderr)
		})
	}

	t.Run("truncated citations are silent", func(t *testing.T) {
		g := newGuardWaitFixture(t)
		g.removeGuard(t)
		var report strings.Builder
		report.WriteString("# Report\n\n## Behavior changes\n\n")
		for i := 0; i < 129; i++ {
			report.WriteString("- `src/many.go:1`: entry\n")
		}
		g.writeReport(t, report.String())
		code, out, stderr := g.runWait(t)
		if code != 0 {
			t.Fatalf("wait = %d, want 0; out=%s stderr=%s", code, out, stderr)
		}
		assertNoGuardOmission(t, out, stderr)
	})

	t.Run("the default blocking dispatch route audits", func(t *testing.T) {
		g := newGuardRepo(t)
		result := runBlockingGuardDispatch(t, g, func(t *testing.T, report string) {
			g.removeGuard(t)
			if err := os.WriteFile(report, []byte(guardCombinedReport), 0o600); err != nil {
				t.Fatal(err)
			}
		})
		if result.code != 0 || dispatchOutputStatus(t, result.out) != "done" {
			t.Fatalf("blocking dispatch = %d, want 0 done; out=%s stderr=%s", result.code, result.out, result.stderr)
		}
		line := parseGuardDispatchLine(t, result.out)
		if line.WaitStatus != "done" {
			t.Fatalf("blocking dispatch wait_status = %q, want done: %s", line.WaitStatus, result.out)
		}
		assertGuardOmissionEntry(t, line.Omitted)
		assertGuardWarning(t, result.stderr)
		assertGuardEvidence(t, result.out)
	})

	t.Run("the duplicate dispatch result forwards both fields", func(t *testing.T) {
		g := newGuardWaitFixture(t)
		result := runDuplicateGuardDispatch(t, g, func(t *testing.T) {
			g.removeGuard(t)
			g.writeReport(t, guardCombinedReport)
		})
		if result.code != 0 || dispatchOutputStatus(t, result.out) != "done" {
			t.Fatalf("duplicate dispatch = %d, want 0 done; out=%s stderr=%s", result.code, result.out, result.stderr)
		}
		line := parseGuardDispatchLine(t, result.out)
		if line.DuplicateOf != g.composed {
			t.Fatalf("duplicate_of = %q, want %q: %s", line.DuplicateOf, g.composed, result.out)
		}
		assertGuardOmissionEntry(t, line.Omitted)
		assertGuardWarning(t, result.stderr)
		assertGuardEvidence(t, result.out)
	})

	t.Run("a read-only helper settlement does not audit", func(t *testing.T) {
		g := newGuardWaitFixture(t)
		g.removeGuard(t)
		g.writeReport(t, "# Report\n\nNo behavior changes.\n")
		g.env["SOHO_NOWRITE"] = "1"
		// The read-only gate refuses `wait` before it runs, so the Nowrite
		// bypass is checked at the shared wait entry the CLI calls.
		sd := filepath.Dir(filepath.Dir(g.sidecar))
		oldOut, oldErr := platform.Stdout, platform.Stderr
		var out, stderr bytes.Buffer
		platform.Stdout, platform.Stderr = &out, &stderr
		code := waitpkg.WaitForWithGuardOrigin([]string{"worker"}, sd, g.config, g.env, 10000, false, g.root, snapshotOriginMatchesContext)
		platform.Stdout, platform.Stderr = oldOut, oldErr
		if code != 0 {
			t.Fatalf("read-only wait = %d, want 0; out=%s stderr=%s", code, out.String(), stderr.String())
		}
		if line := parseGuardWaitLine(t, out.String()); line.Status != "done" {
			t.Fatalf("read-only wait line = %+v, want status done", line)
		}
		assertNoGuardOmission(t, out.String(), stderr.String())
	})
}

type blockingGuardResult struct {
	code   int
	out    string
	stderr string
}

// runBlockingGuardDispatch runs a real blocking `dispatch` in the background
// and calls prepare once the sidecar exists and the report path is recorded,
// so the wait inside the dispatch settles the prepared report.
func runBlockingGuardDispatch(t *testing.T, g *guardWaitFixture, prepare func(t *testing.T, report string)) blockingGuardResult {
	t.Helper()
	done := make(chan blockingGuardResult, 1)
	go func() {
		var out, errOut bytes.Buffer
		oldOut, oldErr := platform.Stdout, platform.Stderr
		platform.Stdout, platform.Stderr = &out, &errOut
		code := Run([]string{"dispatch", "worker", g.brief, "--timeout", "30s"}, g.env)
		platform.Stdout, platform.Stderr = oldOut, oldErr
		done <- blockingGuardResult{code: code, out: out.String(), stderr: errOut.String()}
	}()
	pattern := filepath.Join(g.state, "ws", "briefs", "worker-*.dispatch.json")
	deadline := time.Now().Add(30 * time.Second)
	sidecar := ""
	for {
		names, err := filepath.Glob(pattern)
		if err == nil && len(names) > 0 {
			sidecar = names[0]
			// The origin is preserved only after the baseline snapshot, so
			// its presence proves the preparation below is not captured as
			// pre-existing dirt.
			if raw, err := os.ReadFile(sidecar); err == nil {
				var side map[string]any
				if json.Unmarshal(raw, &side) == nil && side["git_worktree_origin"] != nil {
					break
				}
			}
		}
		if time.Now().After(deadline) {
			t.Fatal("the blocking dispatch sidecar never carried its origin")
		}
		time.Sleep(5 * time.Millisecond)
	}
	report := ""
	for report == "" {
		raw, err := os.ReadFile(filepath.Join(g.state, "ws", "last-report-worker"))
		if err == nil {
			report = strings.TrimSpace(string(raw))
		}
		if report == "" && time.Now().After(deadline) {
			t.Fatal("the blocking dispatch never recorded its report path")
		}
		if report == "" {
			time.Sleep(5 * time.Millisecond)
		}
	}
	prepare(t, report)
	select {
	case result := <-done:
		return result
	case <-time.After(60 * time.Second):
		t.Fatal("the blocking dispatch did not settle")
		return blockingGuardResult{}
	}
}

// runDuplicateGuardDispatch runs a real blocking duplicate dispatch (the same
// brief is still open) in the background and calls prepare once the duplicate
// line shows that its wait on the existing report has started.
func runDuplicateGuardDispatch(t *testing.T, g *guardWaitFixture, prepare func(t *testing.T)) blockingGuardResult {
	t.Helper()
	errPath := filepath.Join(t.TempDir(), "duplicate-stderr")
	errOut, err := os.OpenFile(errPath, os.O_CREATE|os.O_WRONLY, 0o600)
	if err != nil {
		t.Fatal(err)
	}
	done := make(chan blockingGuardResult, 1)
	go func() {
		var out bytes.Buffer
		oldOut, oldErr := platform.Stdout, platform.Stderr
		platform.Stdout, platform.Stderr = &out, errOut
		code := Run([]string{"dispatch", "worker", g.brief, "--timeout", "30s"}, g.env)
		platform.Stdout, platform.Stderr = oldOut, oldErr
		done <- blockingGuardResult{code: code, out: out.String()}
	}()
	deadline := time.Now().Add(30 * time.Second)
	for {
		raw, _ := os.ReadFile(errPath)
		if strings.Contains(string(raw), "already has this brief open") {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("the duplicate dispatch never reached its wait")
		}
		time.Sleep(5 * time.Millisecond)
	}
	prepare(t)
	var result blockingGuardResult
	select {
	case result = <-done:
	case <-time.After(60 * time.Second):
		t.Fatal("the duplicate dispatch did not settle")
	}
	raw, err := os.ReadFile(errPath)
	if err != nil {
		t.Fatal(err)
	}
	result.stderr = string(raw)
	if err := errOut.Close(); err != nil {
		t.Fatal(err)
	}
	return result
}
