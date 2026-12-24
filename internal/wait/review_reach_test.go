package wait

// SOH-837: the P2 normal-path advisory of settled review reports. Every
// test runs the production wait path (metricsFixture.run calls WaitFor, the
// same entry the CLI settles through; internal/wait/wait.go:1701 calls
// checkFindingMarks, which calls checkReviewReach after its existing work).
// The oracle is the rule the owner settled: a P2 opens only with its
// `Normal path:` line naming the ordinary use that reaches it, P0/P1/P3 do
// not carry the requirement, and review_reach=off silences the advisory
// without changing status, exit or counts.

import (
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"

	"github.com/djalmajr/soho/internal/jsonjs"
	"github.com/djalmajr/soho/internal/platform"
)

const soh837WarnNeedle = "P2 finding(s) without a 'Normal path:' line"

// soh837IsolateHome points the environment the config read uses at its own
// fixture (HOME and XDG_CONFIG_HOME), neutralises the SOHO_REVIEW_REACH
// override of the surrounding shell and returns the home root.
//
// The review_reach read uses the wait's own env (SOH-878), so the same keys
// also go into the env every soh837MetricsFixture of this test passes to
// WaitFor; soh837SetReach sets the override in both places.
func soh837IsolateHome(t *testing.T) {
	t.Helper()
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("XDG_CONFIG_HOME", filepath.Join(home, ".config"))
	t.Setenv("SOHO_REVIEW_REACH", "")
	soh837Envs.Store(t, platform.Env{"HOME": home, "XDG_CONFIG_HOME": filepath.Join(home, ".config"), "SOHO_SKILL_DIR": t.TempDir()})
	t.Cleanup(func() { soh837Envs.Delete(t) })
}

// soh837Envs holds each test's review_reach env, keyed by its *testing.T.
var soh837Envs sync.Map

// soh837SetReach sets the SOHO_REVIEW_REACH override for this test's waits.
func soh837SetReach(t *testing.T, value string) {
	t.Helper()
	t.Setenv("SOHO_REVIEW_REACH", value)
	env, ok := soh837Envs.Load(t)
	if !ok {
		t.Fatal("soh837SetReach before soh837IsolateHome")
	}
	env.(platform.Env)["SOHO_REVIEW_REACH"] = value
}

// soh837MetricsFixture is newMetricsFixture whose WaitFor env carries the
// test's review_reach env.
func soh837MetricsFixture(t *testing.T, metricsValue, roster, reportBody, brief, sidecar string) *metricsFixture {
	t.Helper()
	f := newMetricsFixture(t, metricsValue, roster, reportBody, brief, sidecar)
	if env, ok := soh837Envs.Load(t); ok {
		for k, v := range env.(platform.Env) {
			f.env[k] = v
		}
	}
	return f
}

// soh837Report wraps a findings body in the review header the wait reads.
func soh837Report(header, body string) string {
	return header + "\n\n## Findings\n\n" + body
}

const soh837HeaderFail = "findings: 2 (P0 0, P1 0, P2 2, P3 0) | verdict: fail"

// twoP2s is the base report: two counted P2 findings, no Normal path lines.
const twoP2s = "- [F1] [origin: brief] [class: doc-drift] P2 — a wrong result the user sees\n" +
	"- [F2] [origin: impl] [class: missing-bound] P2 — a process left alive\n"

// TestSoh837ReviewReachWarns covers E2: the warning fires for every counted
// P2 without the line, names the F-numbers, and stays away from the lines
// the rule does not reach (the label present, P0/P1/P3, unmarked lines, a
// lowercase label, a headerless report).
func TestSoh837ReviewReachWarns(t *testing.T) {
	t.Run("warns once naming every P2 without the line", func(t *testing.T) {
		soh837IsolateHome(t)
		f := soh837MetricsFixture(t, "off", metricsReviewerRoster, soh837Report(soh837HeaderFail, twoP2s), metricsBriefBackend, "")
		out, errText, rc := f.run(t)
		if rc != 0 {
			t.Fatalf("rc=%d err=%q", rc, errText)
		}
		if !strings.Contains(out, `"status":"done"`) || !strings.Contains(out, `"verdict":"fail"`) {
			t.Fatalf("the settled result changed: %q", out)
		}
		want := "report of 'worker' has 2 P2 finding(s) without a 'Normal path:' line (F1, F2): name the ordinary use that reaches each one, or grade it P3"
		if !strings.Contains(errText, want) {
			t.Fatalf("the review-reach warning is missing or wrong: %q", errText)
		}
		if !strings.HasPrefix(errText, "soho: warning: "+want) {
			t.Fatalf("the warning is not one soho warning line: %q", errText)
		}
		if data, err := os.ReadFile(filepath.Join(f.sd, "wait", "worker.review-reach-warned")); err != nil || strings.TrimSpace(string(data)) != f.report {
			t.Fatalf("the once-per-report marker is missing or wrong: %q %v", data, err)
		}
	})
	t.Run("the Normal path line of the next finding does not cover this one", func(t *testing.T) {
		soh837IsolateHome(t)
		body := "- [F1] [origin: brief] [class: doc-drift] P2 — a wrong result the user sees\n" +
			"- [F2] [origin: impl] [class: missing-bound] P2 — a process left alive\n" +
			"  Normal path: the user submits the empty form\n"
		f := soh837MetricsFixture(t, "off", metricsReviewerRoster, soh837Report(soh837HeaderFail, body), metricsBriefBackend, "")
		_, errText, rc := f.run(t)
		if rc != 0 {
			t.Fatalf("rc=%d", rc)
		}
		if !strings.Contains(errText, "has 1 P2 finding(s) without a 'Normal path:' line (F1)") {
			t.Fatalf("the label of the next finding leaked into this one: %q", errText)
		}
	})
	t.Run("a following label line covers the finding, bare and as a list item", func(t *testing.T) {
		soh837IsolateHome(t)
		body := "- [F1] [origin: brief] [class: doc-drift] P2 — a wrong result the user sees\n" +
			"  Normal path: the user submits the empty form\n" +
			"- [F2] [origin: impl] [class: missing-bound] P2 — a process left alive\n" +
			"  - Normal path: the orchestrator waits on the worker\n"
		f := soh837MetricsFixture(t, "off", metricsReviewerRoster, soh837Report(soh837HeaderFail, body), metricsBriefBackend, "")
		_, errText, rc := f.run(t)
		if rc != 0 {
			t.Fatalf("rc=%d", rc)
		}
		if strings.Contains(errText, soh837WarnNeedle) {
			t.Fatalf("covered P2 findings warned: %q", errText)
		}
	})
	t.Run("the label is its own line: one inline on the finding's line does not cover", func(t *testing.T) {
		soh837IsolateHome(t)
		body := "- [F1] [origin: brief] [class: doc-drift] P2 — a wrong result the user sees Normal path: the user submits the empty form\n"
		f := soh837MetricsFixture(t, "off", metricsReviewerRoster, soh837Report(soh837HeaderFail, body), metricsBriefBackend, "")
		_, errText, rc := f.run(t)
		if rc != 0 {
			t.Fatalf("rc=%d", rc)
		}
		if !strings.Contains(errText, soh837WarnNeedle) {
			t.Fatalf("an inline label silenced the check: %q", errText)
		}
	})
	t.Run("the label at the start of the finding's line does not cover it, bare and as a list item", func(t *testing.T) {
		soh837IsolateHome(t)
		body := "Normal path: [F1] [origin: brief] [class: doc-drift] P2 — a wrong result the user sees\n" +
			"- Normal path: [F2] [origin: impl] [class: missing-bound] P2 — a process left alive\n"
		f := soh837MetricsFixture(t, "off", metricsReviewerRoster, soh837Report(soh837HeaderFail, body), metricsBriefBackend, "")
		_, errText, rc := f.run(t)
		if rc != 0 {
			t.Fatalf("rc=%d", rc)
		}
		if !strings.Contains(errText, "has 2 P2 finding(s) without a 'Normal path:' line (F1, F2)") {
			t.Fatalf("the label on the finding's own line covered it: %q", errText)
		}
	})
	t.Run("P0, P1 and P3 never need the line", func(t *testing.T) {
		soh837IsolateHome(t)
		header := "findings: 3 (P0 1, P1 1, P2 0, P3 1) | verdict: fail"
		body := "- [F1] [origin: impl] [class: error-swallowed] P0 — every input fails\n" +
			"- [F2] [origin: impl] [class: missing-bound] P1 — the main path fails\n" +
			"- [F3] [origin: brief] [class: doc-drift] P3 — a trigger no caller produces\n"
		f := soh837MetricsFixture(t, "off", metricsReviewerRoster, soh837Report(header, body), metricsBriefBackend, "")
		_, errText, rc := f.run(t)
		if rc != 0 {
			t.Fatalf("rc=%d", rc)
		}
		if strings.Contains(errText, soh837WarnNeedle) {
			t.Fatalf("a level below P2 (or P0/P1) warned: %q", errText)
		}
	})
	t.Run("a P2 line without marks is not a counted finding", func(t *testing.T) {
		soh837IsolateHome(t)
		header := "findings: 1 (P0 0, P1 0, P2 1, P3 0) | verdict: fail"
		body := "- [F9] P2 — a quoted line without origin and class marks\n"
		f := soh837MetricsFixture(t, "off", metricsReviewerRoster, soh837Report(header, body), metricsBriefBackend, "")
		_, errText, rc := f.run(t)
		if rc != 0 {
			t.Fatalf("rc=%d", rc)
		}
		if strings.Contains(errText, soh837WarnNeedle) {
			t.Fatalf("an uncounted line warned: %q", errText)
		}
	})
	t.Run("the label is case-sensitive", func(t *testing.T) {
		soh837IsolateHome(t)
		body := "- [F1] [origin: brief] [class: doc-drift] P2 — a wrong result the user sees\n" +
			"  normal path: the user submits the empty form\n"
		f := soh837MetricsFixture(t, "off", metricsReviewerRoster, soh837Report(soh837HeaderFail, body), metricsBriefBackend, "")
		_, errText, rc := f.run(t)
		if rc != 0 {
			t.Fatalf("rc=%d", rc)
		}
		if !strings.Contains(errText, soh837WarnNeedle) {
			t.Fatalf("a lowercase label silenced the check: %q", errText)
		}
	})
	t.Run("a report without a review header is not a review", func(t *testing.T) {
		soh837IsolateHome(t)
		body := "verdict: pattern\n\n## Findings\n\n" + twoP2s
		f := soh837MetricsFixture(t, "off", metricsReviewerRoster, body, metricsBriefBackend, "")
		_, errText, rc := f.run(t)
		if rc != 0 {
			t.Fatalf("rc=%d", rc)
		}
		if strings.Contains(errText, soh837WarnNeedle) {
			t.Fatalf("a headerless report warned: %q", errText)
		}
	})
}

// TestSoh837ReviewReachBounds covers the boundary markers: a label hidden
// in fenced code, an HTML comment or ## Ruled out does not count, the next
// level-2 heading closes a finding's text, and a finding at the end of the
// report runs to the end of the text.
func TestSoh837ReviewReachBounds(t *testing.T) {
	run := func(t *testing.T, body string) string {
		t.Helper()
		soh837IsolateHome(t)
		f := soh837MetricsFixture(t, "off", metricsReviewerRoster, soh837Report(soh837HeaderFail, body), metricsBriefBackend, "")
		_, errText, rc := f.run(t)
		if rc != 0 {
			t.Fatalf("rc=%d err=%q", rc, errText)
		}
		return errText
	}
	t.Run("a label inside fenced code does not count", func(t *testing.T) {
		body := twoP2s + "\n```text\nNormal path: the user submits the empty form\n```\n"
		if errText := run(t, body); !strings.Contains(errText, "(F1, F2)") {
			t.Fatalf("a fenced label counted: %q", errText)
		}
	})
	t.Run("a label inside an HTML comment does not count", func(t *testing.T) {
		body := twoP2s + "\n<!-- Normal path: the user submits the empty form -->\n"
		if errText := run(t, body); !strings.Contains(errText, "(F1, F2)") {
			t.Fatalf("a commented label counted: %q", errText)
		}
	})
	t.Run("a label inside ## Ruled out does not count", func(t *testing.T) {
		body := twoP2s + "\n## Ruled out\n\n- Normal path: the user submits the empty form\n"
		if errText := run(t, body); !strings.Contains(errText, "(F1, F2)") {
			t.Fatalf("a Ruled out label counted: %q", errText)
		}
	})
	t.Run("the next level-2 heading closes the finding's text", func(t *testing.T) {
		body := "- [F1] [origin: brief] [class: doc-drift] P2 — a wrong result the user sees\n" +
			"- [F2] [origin: impl] [class: missing-bound] P2 — a process left alive\n" +
			"\n## Follow-ups\n\n- Normal path: the user submits the empty form\n"
		if errText := run(t, body); !strings.Contains(errText, "(F1, F2)") {
			t.Fatalf("a label after the heading counted: %q", errText)
		}
	})
	t.Run("a finding at the end of the report runs to the end of the text", func(t *testing.T) {
		body := "- [F1] [origin: brief] [class: doc-drift] P2 — a wrong result the user sees\n" +
			"  Normal path: the user submits the empty form\n" +
			"- [F2] [origin: impl] [class: missing-bound] P2 — a process left alive\n" +
			"  Normal path: the orchestrator waits on the worker\n"
		if errText := run(t, body); strings.Contains(errText, soh837WarnNeedle) {
			t.Fatalf("the last finding's label did not count: %q", errText)
		}
	})
}

// TestSoh837ReviewReachOncePerReport covers the wait-file marker: the same
// report warns once, a marker naming another report warns again, and the
// settled result never changes.
func TestSoh837ReviewReachOncePerReport(t *testing.T) {
	t.Run("a second poll of the same report warns only once", func(t *testing.T) {
		soh837IsolateHome(t)
		f := soh837MetricsFixture(t, "off", metricsReviewerRoster, soh837Report(soh837HeaderFail, twoP2s), metricsBriefBackend, "")
		_, err1, rc1 := f.run(t)
		_, err2, rc2 := f.run(t)
		if rc1 != 0 || rc2 != 0 {
			t.Fatalf("rc1=%d rc2=%d", rc1, rc2)
		}
		if !strings.Contains(err1, soh837WarnNeedle) {
			t.Fatalf("the first poll did not warn: %q", err1)
		}
		if strings.Contains(err2, soh837WarnNeedle) {
			t.Fatalf("the second poll warned again: %q", err2)
		}
	})
	t.Run("a marker that names another report warns again", func(t *testing.T) {
		soh837IsolateHome(t)
		f := soh837MetricsFixture(t, "off", metricsReviewerRoster, soh837Report(soh837HeaderFail, twoP2s), metricsBriefBackend, "")
		if err := os.WriteFile(filepath.Join(f.sd, "wait", "worker.review-reach-warned"), []byte("/another/report.md\n"), 0o600); err != nil {
			t.Fatal(err)
		}
		_, errText, rc := f.run(t)
		if rc != 0 || !strings.Contains(errText, soh837WarnNeedle) {
			t.Fatalf("rc=%d err=%q", rc, errText)
		}
	})
	t.Run("an unwritable marker lets the warning repeat and never aborts", func(t *testing.T) {
		soh837IsolateHome(t)
		f := soh837MetricsFixture(t, "off", metricsReviewerRoster, soh837Report(soh837HeaderFail, twoP2s), metricsBriefBackend, "")
		if err := os.Mkdir(filepath.Join(f.sd, "wait", "worker.review-reach-warned"), 0o700); err != nil {
			t.Fatal(err)
		}
		out1, err1, rc1 := f.run(t)
		if rc1 != 0 || !strings.Contains(out1, `"status":"done"`) || !strings.Contains(err1, soh837WarnNeedle) {
			t.Fatalf("rc=%d out=%q err=%q", rc1, out1, err1)
		}
		_, err2, rc2 := f.run(t)
		if rc2 != 0 || !strings.Contains(err2, soh837WarnNeedle) {
			t.Fatalf("the warning should repeat while the marker cannot persist: rc=%d err=%q", rc2, err2)
		}
	})
}

// TestSoh837ReviewReachOffKey covers E3: review_reach=off silences the
// advisory through the recorded root's config entry or the SOHO_REVIEW_REACH
// override, any other value keeps it on, and the override wins.
func TestSoh837ReviewReachOffKey(t *testing.T) {
	rootFixture := func(t *testing.T, conf string) (string, string) {
		t.Helper()
		soh837IsolateHome(t)
		root := t.TempDir()
		if err := os.MkdirAll(filepath.Join(root, ".agents"), 0o700); err != nil {
			t.Fatal(err)
		}
		if conf != "" {
			if err := os.WriteFile(filepath.Join(root, ".agents", "soho.conf"), []byte(conf), 0o600); err != nil {
				t.Fatal(err)
			}
		}
		sidecar := jsonjs.Stringify(jsonjs.O("git_head", strings.Repeat("a", 40), "git_branch", "main", "git_tree", root))
		return sidecar, root
	}
	settled := func(t *testing.T, sidecar string) (string, int) {
		t.Helper()
		f := soh837MetricsFixture(t, "off", metricsReviewerRoster, soh837Report(soh837HeaderFail, twoP2s), metricsBriefBackend, sidecar)
		out, errText, rc := f.run(t)
		if rc != 0 || !strings.Contains(out, `"status":"done"`) {
			t.Fatalf("rc=%d out=%q err=%q", rc, out, errText)
		}
		return errText, rc
	}
	t.Run("review_reach=off in the recorded root silences it", func(t *testing.T) {
		sidecar, _ := rootFixture(t, "review_reach=off\n")
		errText, _ := settled(t, sidecar)
		if strings.Contains(errText, soh837WarnNeedle) {
			t.Fatalf("review_reach=off did not silence the check: %q", errText)
		}
	})
	t.Run("any other value keeps it on", func(t *testing.T) {
		for _, value := range []string{"on", "warn", "0", ""} {
			sidecar, _ := rootFixture(t, "review_reach="+value+"\n")
			errText, _ := settled(t, sidecar)
			if !strings.Contains(errText, soh837WarnNeedle) {
				t.Fatalf("review_reach=%q silenced the check: %q", value, errText)
			}
		}
	})
	t.Run("SOHO_REVIEW_REACH=off silences it without any config", func(t *testing.T) {
		sidecar, _ := rootFixture(t, "")
		soh837SetReach(t, "off")
		errText, _ := settled(t, sidecar)
		if strings.Contains(errText, soh837WarnNeedle) {
			t.Fatalf("the override did not silence the check: %q", errText)
		}
	})
	t.Run("the override wins over the config entry", func(t *testing.T) {
		sidecar, _ := rootFixture(t, "review_reach=off\n")
		soh837SetReach(t, "on")
		errText, _ := settled(t, sidecar)
		if !strings.Contains(errText, soh837WarnNeedle) {
			t.Fatalf("the config entry silenced the check over the override: %q", errText)
		}
	})
	t.Run("no sidecar root reads the config from the wait working directory", func(t *testing.T) {
		soh837IsolateHome(t)
		root := t.TempDir()
		if err := os.MkdirAll(filepath.Join(root, ".agents"), 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(root, ".agents", "soho.conf"), []byte("review_reach=off\n"), 0o600); err != nil {
			t.Fatal(err)
		}
		t.Chdir(root)
		_, errText, rc := soh837MetricsFixture(t, "off", metricsReviewerRoster, soh837Report(soh837HeaderFail, twoP2s), metricsBriefBackend, "").run(t)
		if rc != 0 {
			t.Fatalf("rc=%d", rc)
		}
		if strings.Contains(errText, soh837WarnNeedle) {
			t.Fatalf("review_reach=off in the wait's working directory did not silence the check: %q", errText)
		}
	})
	t.Run("no sidecar root and no config entry keeps the advisory on", func(t *testing.T) {
		soh837IsolateHome(t)
		t.Chdir(t.TempDir())
		_, errText, rc := soh837MetricsFixture(t, "off", metricsReviewerRoster, soh837Report(soh837HeaderFail, twoP2s), metricsBriefBackend, "").run(t)
		if rc != 0 {
			t.Fatalf("rc=%d", rc)
		}
		if !strings.Contains(errText, soh837WarnNeedle) {
			t.Fatalf("the default did not warn without a recorded root: %q", errText)
		}
	})
}

// TestSoh845ReviewReachNoSidecarReadsTheWaitCwd: without a recorded root the
// review_reach key loads from the cwd passed to WaitFor, not from the process
// cwd (SOH-845). Each direction runs with the two directories disagreeing.
func TestSoh845ReviewReachNoSidecarReadsTheWaitCwd(t *testing.T) {
	confDir := func(t *testing.T, conf string) string {
		t.Helper()
		dir := t.TempDir()
		if err := os.MkdirAll(filepath.Join(dir, ".agents"), 0o700); err != nil {
			t.Fatal(err)
		}
		if conf != "" {
			if err := os.WriteFile(filepath.Join(dir, ".agents", "soho.conf"), []byte(conf), 0o600); err != nil {
				t.Fatal(err)
			}
		}
		return dir
	}
	settle := func(t *testing.T, waitCwd string) string {
		t.Helper()
		f := soh837MetricsFixture(t, "off", metricsReviewerRoster, soh837Report(soh837HeaderFail, twoP2s), metricsBriefBackend, "")
		f.cwd = waitCwd
		out, errText, rc := f.run(t)
		if rc != 0 || !strings.Contains(out, `"status":"done"`) {
			t.Fatalf("rc=%d out=%q err=%q", rc, out, errText)
		}
		return errText
	}
	t.Run("off in the wait cwd silences it while the process cwd has no entry", func(t *testing.T) {
		soh837IsolateHome(t)
		t.Chdir(confDir(t, ""))
		if errText := settle(t, confDir(t, "review_reach=off\n")); strings.Contains(errText, soh837WarnNeedle) {
			t.Fatalf("review_reach=off in the wait cwd did not silence the check: %q", errText)
		}
	})
	t.Run("off in the process cwd does not silence it when the wait cwd has no entry", func(t *testing.T) {
		soh837IsolateHome(t)
		t.Chdir(confDir(t, "review_reach=off\n"))
		if errText := settle(t, confDir(t, "")); !strings.Contains(errText, soh837WarnNeedle) {
			t.Fatalf("the process cwd's review_reach=off silenced the check: %q", errText)
		}
	})
}

// TestSoh878ReviewReachReadsTheWaitEnv: the SOHO_REVIEW_REACH override reads
// the env passed to WaitFor, not the process environment (SOH-878); the
// config layers still load with the process environment. Each direction runs
// with the two disagreeing.
func TestSoh878ReviewReachReadsTheWaitEnv(t *testing.T) {
	settle := func(t *testing.T, f *metricsFixture) string {
		t.Helper()
		out, errText, rc := f.run(t)
		if rc != 0 || !strings.Contains(out, `"status":"done"`) {
			t.Fatalf("rc=%d out=%q err=%q", rc, out, errText)
		}
		return errText
	}
	t.Run("off in the wait env silences it while the process env has none", func(t *testing.T) {
		soh837IsolateHome(t)
		f := soh837MetricsFixture(t, "off", metricsReviewerRoster, soh837Report(soh837HeaderFail, twoP2s), metricsBriefBackend, "")
		f.env["SOHO_REVIEW_REACH"] = "off"
		if errText := settle(t, f); strings.Contains(errText, soh837WarnNeedle) {
			t.Fatalf("SOHO_REVIEW_REACH=off in the wait env did not silence the check: %q", errText)
		}
	})
	t.Run("off in the process env does not silence it when the wait env has none", func(t *testing.T) {
		soh837IsolateHome(t)
		t.Setenv("SOHO_REVIEW_REACH", "off")
		f := soh837MetricsFixture(t, "off", metricsReviewerRoster, soh837Report(soh837HeaderFail, twoP2s), metricsBriefBackend, "")
		if errText := settle(t, f); !strings.Contains(errText, soh837WarnNeedle) {
			t.Fatalf("the process env's SOHO_REVIEW_REACH=off silenced the check: %q", errText)
		}
	})
}

// TestReviewReachCommentRule holds the shared comment rule in the P2 check
// (SOH-834 F1, F3): neither a real comment with an empty line and a fence nor
// an opening that is only text hides the "Normal path:" line, and a line
// inside a comment still covers nothing.
func TestReviewReachCommentRule(t *testing.T) {
	const header = "findings: 1 (P0 0, P1 0, P2 1, P3 0) | verdict: fail\n"
	const finding = "\n- [F1] P2 [origin: impl] [class: x] title\n"
	const path = "  Normal path: the user runs it\n"
	for _, tt := range []struct {
		name, text string
		warns      bool
	}{
		{"F3.1 comment with an empty line and a fence", header + "<!-- template\n\n```\nexample\n-->\n" + finding + path, false},
		{"F1.1 quoted opening before the finding", header + "The reader takes `<!--` as an opening.\n" + finding + path, false},
		{"F1.1 opening in the finding text", header + finding + "  It takes <!-- as an opening.\n\n" + path, false},
		{"path line inside a comment", header + finding + "<!--\n\n" + path + "-->\n", true},
		{"no path line", header + "`<!--`\n" + finding, true},
	} {
		for end, eol := range map[string]string{"LF": "\n", "F1.5 CRLF": "\r\n"} {
			t.Run(tt.name+"/"+end, func(t *testing.T) {
				soh837IsolateHome(t)
				text := strings.ReplaceAll(tt.text+"\n<!-- soho:report-complete -->\n", "\n", eol)
				f := soh837MetricsFixture(t, "off", metricsReviewerRoster, text, metricsBriefBackend, "")
				out, errText, rc := f.run(t)
				if rc != 0 || !strings.Contains(out, `"verdict":"fail"`) {
					t.Fatalf("rc=%d out=%q err=%q", rc, out, errText)
				}
				if got := strings.Contains(errText, soh837WarnNeedle); got != tt.warns {
					t.Errorf("warned = %v, want %v: %q", got, tt.warns, errText)
				}
				if strings.Contains(errText, "origin") {
					t.Errorf("the finding was not read with its marks: %q", errText)
				}
			})
		}
	}
}
