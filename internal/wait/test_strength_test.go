package wait

// SOH-835 stage 2: the test-strength sections of settled reports of the
// three roles stage 1 gives the test-strength prompt rules. Every test runs
// the production wait path (metricsFixture.run calls WaitFor, the same
// entry the CLI settles through; internal/wait/wait.go's done case calls
// checkTestStrength beside checkFindingMarks). The oracle is the rule the
// owner settled: a settled implementer, critical-implementer or tester
// report warns — once per report and per kind — when ## Obligation mutants
// is missing, empty or wrong-form only, when an item's result is not
// killed, or when a correction brief (Review: outside fenced code) is
// answered without ## Sweep; every other role, test_strength=off and a
// report the verify check skips stay silent; status, exit, verdict and the
// settled line's fields never change.

import (
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"

	"github.com/djalmajr/soho/internal/core"
)

const (
	soh835bMissingNeedle  = "has no killed obligation mutant under '## Obligation mutants'"
	soh835bNotKilledNeedl = "obligation mutant(s) not killed under '## Obligation mutants'"
	soh984NoLogNeedle     = "killed obligation mutant(s) without a log path under '## Obligation mutants'"
	soh835bSweepNeedle    = "answers a correction brief without '## Sweep'"
)

// soh835bIsolate points the environment at its own fixture and
// neutralises the SOHO_TEST_STRENGTH override of the surrounding shell, so
// a warning reads only the fixture's config and env.
func soh835bIsolate(t *testing.T) {
	t.Helper()
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("XDG_CONFIG_HOME", filepath.Join(home, ".config"))
	t.Setenv("SOHO_TEST_STRENGTH", "")
}

// soh835bKilled is one item of the documented form.
const soh835bKilled = "- config guard never reads the file: disable the config read → killed by `TestStrengthGuard` (.tmp/guard.log)"

// soh835bReport wraps the sections in an implementer report body; the
// mutants and sweep bodies are inserted verbatim ("" omits the section).
func soh835bReport(mutants, sweep string) string {
	body := "# Report\n"
	if mutants != "" {
		body += "\n## Obligation mutants\n\n" + mutants + "\n"
	}
	if sweep != "" {
		body += "\n## Sweep\n\n" + sweep + "\n"
	}
	body += "\n## Items\n\n| item | state |\n| --- | --- |\n| slice | [done] |\n"
	return body
}

// soh835bFixture is the implementer fixture with the isolated environment.
func soh835bFixture(t *testing.T, reportBody, brief string) *metricsFixture {
	t.Helper()
	soh835bIsolate(t)
	return newMetricsFixture(t, "off", metricsImplementerRoster, reportBody, brief, "")
}

// soh835bHasAnyTestStrengthWarning reports whether stderr carries any of
// the warnings of the check.
func soh835bHasAnyTestStrengthWarning(errText string) bool {
	return strings.Contains(errText, soh835bMissingNeedle) ||
		strings.Contains(errText, soh835bNotKilledNeedl) ||
		strings.Contains(errText, soh984NoLogNeedle) ||
		strings.Contains(errText, soh835bSweepNeedle)
}

// soh835bReviewFixture writes a one-finding review and returns the brief
// naming it with an absolute Review: line outside fenced code.
func soh835bReviewFixture(t *testing.T) (string, string) {
	t.Helper()
	dir := t.TempDir()
	reviewPath := filepath.Join(dir, "review.md")
	writeReviewFile(t, reviewPath, markedReview(1))
	return reviewBrief(reviewPath), reviewPath
}

// TestStrengthObligationMutantsMissing covers E1 and F1.1–F1.3: the
// missing-section warning fires for an absent section, an empty one and
// wrong-form items only, once per report, with the settled result unchanged
// and no new line field.
func TestStrengthObligationMutantsMissing(t *testing.T) {
	t.Run("E1: a report without the section warns once and settles unchanged", func(t *testing.T) {
		f := soh835bFixture(t, soh835bReport("", ""), metricsBriefBackend)
		out, errText, rc := f.run(t)
		if rc != 0 {
			t.Fatalf("rc=%d err=%q", rc, errText)
		}
		if !strings.Contains(out, `"status":"done"`) {
			t.Fatalf("the settled result changed: %q", out)
		}
		if strings.Contains(out, "test_strength") {
			t.Fatalf("the settled line gained a field: %q", out)
		}
		want := "report of 'worker' has no killed obligation mutant under '## Obligation mutants': list each behavior's suppression mutant and the test that killed it"
		if !strings.Contains(errText, want) {
			t.Fatalf("the missing-section warning is missing or wrong: %q", errText)
		}
		if !strings.HasPrefix(errText, "soho: warning: "+want) {
			t.Fatalf("the warning is not one soho warning line: %q", errText)
		}
		marker := filepath.Join(f.sd, "wait", "worker.test-strength-warned")
		data, err := os.ReadFile(marker)
		if err != nil || strings.Fields(string(data))[0] != strconv.Quote(f.report) {
			t.Fatalf("the once-per-report marker is missing or wrong: %q %v", data, err)
		}
		if !strings.Contains(string(data), WarningTestStrengthMutants) {
			t.Fatalf("the marker does not name the kind: %q", data)
		}
		_, errText2, rc2 := f.run(t)
		if rc2 != 0 || strings.Contains(errText2, soh835bMissingNeedle) {
			t.Fatalf("the second poll warned again: rc=%d err=%q", rc2, errText2)
		}
	})
	t.Run("F1.2: a present but empty section warns the same", func(t *testing.T) {
		f := soh835bFixture(t, "# Report\n\n## Obligation mutants\n\n\n## Items\n\n| item | state |\n| --- | --- |\n| slice | [done] |\n", metricsBriefBackend)
		_, errText, rc := f.run(t)
		if rc != 0 || !strings.Contains(errText, soh835bMissingNeedle) {
			t.Fatalf("rc=%d err=%q", rc, errText)
		}
	})
	t.Run("F1.3: items in a wrong form only warn the same", func(t *testing.T) {
		mutants := "- config guard never reads the file (killed by TestStrengthGuard, log beside it)\n" +
			"the config guard is never read, the mutation never happened\n" +
			"- config guard never reads the file: disable the config read\n"
		f := soh835bFixture(t, soh835bReport(mutants, ""), metricsBriefBackend)
		_, errText, rc := f.run(t)
		if rc != 0 || !strings.Contains(errText, soh835bMissingNeedle) {
			t.Fatalf("rc=%d err=%q", rc, errText)
		}
		if strings.Contains(errText, soh835bNotKilledNeedl) {
			t.Fatalf("wrong-form lines read as items with a result: %q", errText)
		}
	})
	t.Run("boundary: a level-3 heading is not the section", func(t *testing.T) {
		f := soh835bFixture(t, "# Report\n\n### Obligation mutants\n\n"+soh835bKilled+"\n\n## Items\n\n| item | state |\n| --- | --- |\n| slice | [done] |\n", metricsBriefBackend)
		_, errText, rc := f.run(t)
		if rc != 0 || !strings.Contains(errText, soh835bMissingNeedle) {
			t.Fatalf("rc=%d err=%q", rc, errText)
		}
	})
	t.Run("boundary: a fenced or commented item does not count", func(t *testing.T) {
		mutants := "```text\n" + soh835bKilled + "\n```\n\n<!-- " + soh835bKilled + " -->\n"
		f := soh835bFixture(t, soh835bReport(mutants, ""), metricsBriefBackend)
		_, errText, rc := f.run(t)
		if rc != 0 || !strings.Contains(errText, soh835bMissingNeedle) {
			t.Fatalf("a hidden item silenced the check: rc=%d err=%q", rc, errText)
		}
	})
	t.Run("boundary: CRLF lines and a trailing space on the heading count", func(t *testing.T) {
		body := "# Report\r\n\r\n## Obligation mutants   \r\n\r\n" + soh835bKilled + " \r\n\r\n## Items\r\n\r\n| item | state |\r\n| --- | --- |\r\n| slice | [done] |\r\n"
		f := soh835bFixture(t, body, metricsBriefBackend)
		_, errText, rc := f.run(t)
		if rc != 0 {
			t.Fatalf("rc=%d err=%q", rc, errText)
		}
		if soh835bHasAnyTestStrengthWarning(errText) {
			t.Fatalf("a CRLF or trailing-space report warned: %q", errText)
		}
	})
}

// TestStrengthObligationMutantsNotKilled covers E2 and F1.4–F1.6: the count
// warning names the count and the behaviors of the items whose result is
// not killed, including a killed item that names no test.
func TestStrengthObligationMutantsNotKilled(t *testing.T) {
	t.Run("F1.4: a survived item warns with its count and behavior", func(t *testing.T) {
		mutants := "- config guard never reads the file: disable the config read → survived the mutation, no test failed"
		f := soh835bFixture(t, soh835bReport(mutants, ""), metricsBriefBackend)
		out, errText, rc := f.run(t)
		if rc != 0 || !strings.Contains(out, `"status":"done"`) {
			t.Fatalf("rc=%d out=%q err=%q", rc, out, errText)
		}
		want := "report of 'worker' has 1 obligation mutant(s) not killed under '## Obligation mutants' (config guard never reads the file)"
		if !strings.Contains(errText, want) {
			t.Fatalf("the count warning is missing or wrong: %q", errText)
		}
		if strings.Contains(errText, soh835bMissingNeedle) {
			t.Fatalf("the section has an item, so the missing warning must not fire: %q", errText)
		}
	})
	t.Run("F1.5: a not-run item warns the same", func(t *testing.T) {
		mutants := "- parse cache never consulted: disable the cache read → not run, the suite was not executed"
		f := soh835bFixture(t, soh835bReport(mutants, ""), metricsBriefBackend)
		_, errText, rc := f.run(t)
		if rc != 0 || !strings.Contains(errText, "1 obligation mutant(s) not killed") || !strings.Contains(errText, "parse cache never consulted") {
			t.Fatalf("rc=%d err=%q", rc, errText)
		}
	})
	t.Run("F1.6: a mixed section counts only the not-killed items", func(t *testing.T) {
		mutants := soh835bKilled + "\n- config guard never reads the file: disable the config read → survived\n" +
			"- parse cache never consulted: disable the cache read → not run"
		f := soh835bFixture(t, soh835bReport(mutants, ""), metricsBriefBackend)
		_, errText, rc := f.run(t)
		if rc != 0 || !strings.Contains(errText, "2 obligation mutant(s) not killed") {
			t.Fatalf("rc=%d err=%q", rc, errText)
		}
		if !strings.Contains(errText, "config guard never reads the file") || !strings.Contains(errText, "parse cache never consulted") {
			t.Fatalf("the behaviors are not named: %q", errText)
		}
	})
	t.Run("a killed item that names no test proves nothing", func(t *testing.T) {
		mutants := "- config guard never reads the file: disable the config read → killed"
		f := soh835bFixture(t, soh835bReport(mutants, ""), metricsBriefBackend)
		_, errText, rc := f.run(t)
		if rc != 0 || !strings.Contains(errText, "1 obligation mutant(s) not killed") {
			t.Fatalf("rc=%d err=%q", rc, errText)
		}
	})
	t.Run("the result word is compared without case", func(t *testing.T) {
		mutants := "- config guard never reads the file: disable the config read → Killed by `TestStrengthGuard` (.tmp/guard.log)"
		f := soh835bFixture(t, soh835bReport(mutants, ""), metricsBriefBackend)
		_, errText, rc := f.run(t)
		if rc != 0 || soh835bHasAnyTestStrengthWarning(errText) {
			t.Fatalf("rc=%d err=%q", rc, errText)
		}
	})
	t.Run("boundary: more than three behaviors are previewed with an ellipsis", func(t *testing.T) {
		mutants := ""
		for i := 1; i <= 4; i++ {
			mutants += "- behavior number " + strings.Repeat("x", 130) + " variant " + string(rune('a'+i)) + ": disable it → survived\n"
		}
		f := soh835bFixture(t, soh835bReport(mutants, ""), metricsBriefBackend)
		_, errText, rc := f.run(t)
		if rc != 0 || !strings.Contains(errText, "4 obligation mutant(s) not killed") {
			t.Fatalf("rc=%d err=%q", rc, errText)
		}
		if !strings.Contains(errText, "…") || strings.Contains(errText, "variant d") {
			t.Fatalf("the preview is not bounded to three: %q", errText)
		}
	})
}

// TestStrengthSweep covers E3, F1.7 and F1.8: the correction-brief warning
// fires for a brief with a Review: line outside fenced code and a report
// without an empty-or-missing ## Sweep section, and never for a Review:
// line inside a fence.
func TestStrengthSweep(t *testing.T) {
	t.Run("F1.7: a correction brief without the section warns", func(t *testing.T) {
		brief, _ := soh835bReviewFixture(t)
		f := soh835bFixture(t, soh835bReport(soh835bKilled, ""), brief)
		out, errText, rc := f.run(t)
		if rc != 0 || !strings.Contains(out, `"status":"done"`) {
			t.Fatalf("rc=%d out=%q err=%q", rc, out, errText)
		}
		want := "report of 'worker' answers a correction brief without '## Sweep'"
		if !strings.Contains(errText, want) {
			t.Fatalf("the sweep warning is missing or wrong: %q", errText)
		}
	})
	t.Run("F1.7: the section present and non-empty stays silent, empty warns", func(t *testing.T) {
		brief, _ := soh835bReviewFixture(t)
		f := soh835bFixture(t, soh835bReport(soh835bKilled, "- the finding class covered in the neighboring callers"), brief)
		_, errText, rc := f.run(t)
		if rc != 0 || strings.Contains(errText, soh835bSweepNeedle) {
			t.Fatalf("a filled sweep section warned: rc=%d err=%q", rc, errText)
		}
		f = soh835bFixture(t, soh835bReport(soh835bKilled, "   \n"), brief)
		_, errText, rc = f.run(t)
		if rc != 0 || !strings.Contains(errText, soh835bSweepNeedle) {
			t.Fatalf("an empty sweep section did not warn: rc=%d err=%q", rc, errText)
		}
	})
	t.Run("F1.8: a Review: line inside a fence is not a correction brief", func(t *testing.T) {
		dir := t.TempDir()
		reviewPath := filepath.Join(dir, "review.md")
		writeReviewFile(t, reviewPath, markedReview(1))
		brief := metricsBriefBackend + "\n```text\nReview: " + reviewPath + "\n```\n"
		f := soh835bFixture(t, soh835bReport(soh835bKilled, ""), brief)
		_, errText, rc := f.run(t)
		if rc != 0 {
			t.Fatalf("rc=%d err=%q", rc, errText)
		}
		if soh835bHasAnyTestStrengthWarning(errText) {
			t.Fatalf("a fenced Review: line demanded a sweep: %q", errText)
		}
	})
	t.Run("a plain brief never demands the section", func(t *testing.T) {
		f := soh835bFixture(t, soh835bReport(soh835bKilled, ""), metricsBriefBackend)
		_, errText, rc := f.run(t)
		if rc != 0 || strings.Contains(errText, soh835bSweepNeedle) {
			t.Fatalf("rc=%d err=%q", rc, errText)
		}
	})
	t.Run("the missing-section and the sweep warnings both go out and are recorded", func(t *testing.T) {
		brief, _ := soh835bReviewFixture(t)
		f := soh835bFixture(t, soh835bReport("", ""), brief)
		_, errText, rc := f.run(t)
		if rc != 0 || !strings.Contains(errText, soh835bMissingNeedle) || !strings.Contains(errText, soh835bSweepNeedle) {
			t.Fatalf("rc=%d err=%q", rc, errText)
		}
		data, err := os.ReadFile(filepath.Join(f.sd, "wait", "worker.test-strength-warned"))
		if err != nil {
			t.Fatal(err)
		}
		body := string(data)
		if !strings.Contains(body, WarningTestStrengthMutants) || !strings.Contains(body, WarningTestStrengthSweep) {
			t.Fatalf("the marker does not record both kinds: %q", body)
		}
		_, errText2, rc2 := f.run(t)
		if rc2 != 0 || soh835bHasAnyTestStrengthWarning(errText2) {
			t.Fatalf("the second poll warned again: rc=%d err=%q", rc2, errText2)
		}
	})
}

// TestStrengthGating covers E4, F1.9, F1.10 and F1.11: only the three
// resolved roles warn, test_strength=off (config entry or environment,
// only the exact value) silences every warning, and a report the verify
// check skips (a block with no edits, or Files changed only None without a
// block) warns nothing.
func TestStrengthGating(t *testing.T) {
	rosterFor := func(role string) string {
		return strings.Replace(metricsImplementerRoster, "\timplementer\t", "\t"+role+"\t", 1)
	}
	t.Run("E4/F1.9: every other role stays silent, the three roles warn", func(t *testing.T) {
		for _, role := range []string{"reviewer", "scouter", "planner", "security-reviewer", "validator"} {
			soh835bIsolate(t)
			f := newMetricsFixture(t, "off", rosterFor(role), soh835bReport("", ""), metricsBriefBackend, "")
			_, errText, rc := f.run(t)
			if rc != 0 {
				t.Fatalf("%s: rc=%d err=%q", role, rc, errText)
			}
			if soh835bHasAnyTestStrengthWarning(errText) {
				t.Fatalf("%s: a non-test-strength role warned: %q", role, errText)
			}
			if _, err := os.Stat(filepath.Join(f.sd, "wait", "worker.test-strength-warned")); !os.IsNotExist(err) {
				t.Fatalf("%s: the marker was written: %v", role, err)
			}
		}
		for _, role := range []string{"implementer", "critical-implementer", "tester"} {
			soh835bIsolate(t)
			f := newMetricsFixture(t, "off", rosterFor(role), soh835bReport("", ""), metricsBriefBackend, "")
			_, errText, rc := f.run(t)
			if rc != 0 || !strings.Contains(errText, soh835bMissingNeedle) {
				t.Fatalf("%s: rc=%d err=%q", role, rc, errText)
			}
		}
	})
	t.Run("F1.10: test_strength=off silences every warning", func(t *testing.T) {
		brief, _ := soh835bReviewFixture(t)
		for name, disable := range map[string]func(*metricsFixture){
			"config entry off": func(f *metricsFixture) { f.ctx.Entries["test_strength"] = core.ConfigEntry{Value: "off"} },
			"environment off":  func(f *metricsFixture) { f.env["SOHO_TEST_STRENGTH"] = "off" },
		} {
			soh835bIsolate(t)
			f := soh835bFixture(t, soh835bReport("", ""), brief)
			disable(f)
			_, errText, rc := f.run(t)
			if rc != 0 || soh835bHasAnyTestStrengthWarning(errText) {
				t.Fatalf("%s: rc=%d err=%q", name, rc, errText)
			}
		}
	})
	t.Run("F1.10: only the exact value off silences", func(t *testing.T) {
		for _, value := range []string{"OFF", "no", "0", "off "} {
			soh835bIsolate(t)
			f := soh835bFixture(t, soh835bReport("", ""), metricsBriefBackend)
			f.ctx.Entries["test_strength"] = core.ConfigEntry{Value: value}
			_, errText, rc := f.run(t)
			if rc != 0 || !strings.Contains(errText, soh835bMissingNeedle) {
				t.Fatalf("test_strength=%q silenced the check: rc=%d err=%q", value, rc, errText)
			}
		}
	})
	t.Run("F1.11: blocked-by-scope and Files changed None reports stay silent", func(t *testing.T) {
		blocked := "# Report\n\n## Obligation mutants\n\n(brief refused the work)\n\nblocked-by-scope: internal/wait/elsewhere.go:10 — smallest change\n"
		soh835bIsolate(t)
		f := soh835bFixture(t, blocked, metricsBriefBackend)
		out, errText, rc := f.run(t)
		if rc != 0 || !strings.Contains(out, "blocked_by_scope") {
			t.Fatalf("rc=%d out=%q err=%q", rc, out, errText)
		}
		if soh835bHasAnyTestStrengthWarning(errText) {
			t.Fatalf("a blocked report warned: %q", errText)
		}
		none := "# Report\n\n## Files changed\n\n- None\n\n## Obligation mutants\n\n(nothing changed, nothing to prove)\n"
		soh835bIsolate(t)
		f = soh835bFixture(t, none, metricsBriefBackend)
		_, errText, rc = f.run(t)
		if rc != 0 {
			t.Fatalf("rc=%d err=%q", rc, errText)
		}
		if soh835bHasAnyTestStrengthWarning(errText) {
			t.Fatalf("a Files changed None report warned: %q", errText)
		}
	})
}

// TestStrengthBlockedWithChangesWarns covers F1: a blocked report with real
// edits still goes through the test-strength check. The mutation restores
// the marker-only skip and must make this test fail.
func TestStrengthBlockedWithChangesWarns(t *testing.T) {
	report := "# Report\n\nblocked-by-scope: internal/other/file.go:10 — smallest change\n\n## Files changed\n- `internal/wait/verify.go` — touched\n"
	f := soh835bFixture(t, report, metricsBriefBackend)
	out, errText, rc := f.run(t)
	if rc != 0 || !strings.Contains(out, `"status":"done"`) {
		t.Fatalf("rc=%d out=%q err=%q", rc, out, errText)
	}
	if !strings.Contains(errText, soh835bMissingNeedle) {
		t.Fatalf("a mixed blocked report did not get its test-strength warning: %q", errText)
	}
}

// TestStrengthComplete covers E5: a complete report — every obligation
// mutant killed in the documented form — warns nothing.
func TestStrengthComplete(t *testing.T) {
	t.Run("E5: the complete report warns nothing", func(t *testing.T) {
		soh835bIsolate(t)
		f := soh835bFixture(t, soh835bReport(soh835bKilled, ""), metricsBriefBackend)
		out, errText, rc := f.run(t)
		if rc != 0 {
			t.Fatalf("rc=%d err=%q", rc, errText)
		}
		if !strings.Contains(out, `"status":"done"`) {
			t.Fatalf("the settled result changed: %q", out)
		}
		if soh835bHasAnyTestStrengthWarning(errText) {
			t.Fatalf("a complete report warned: %q", errText)
		}
		if _, err := os.Stat(filepath.Join(f.sd, "wait", "worker.test-strength-warned")); !os.IsNotExist(err) {
			t.Fatalf("the marker was written: %v", err)
		}
	})
	t.Run("E5: the complete correction report warns nothing", func(t *testing.T) {
		brief, _ := soh835bReviewFixture(t)
		soh835bIsolate(t)
		f := soh835bFixture(t, "# Report\n\n## Obligation mutants\n\n"+soh835bKilled+"\n\n## Review responses\n\n- F1: declined: outside this slice\n\n## Sweep\n\n- F1: the class swept in the neighboring callers\n\n## Items\n\n| item | state |\n| --- | --- |\n| slice | [done] |\n", brief)
		_, errText, rc := f.run(t)
		if rc != 0 {
			t.Fatalf("rc=%d err=%q", rc, errText)
		}
		if soh835bHasAnyTestStrengthWarning(errText) {
			t.Fatalf("a complete correction report warned: %q", errText)
		}
	})
}

// TestStrengthMarkerOncePerReport covers the dedupe: a marker that names
// another report warns again, and a marker that cannot persist lets the
// warning repeat without aborting the settlement.
func TestStrengthMarkerOncePerReport(t *testing.T) {
	t.Run("a marker that names another report warns again", func(t *testing.T) {
		soh835bIsolate(t)
		f := soh835bFixture(t, soh835bReport("", ""), metricsBriefBackend)
		if err := os.WriteFile(filepath.Join(f.sd, "wait", "worker.test-strength-warned"), []byte("\"/another/report.md\"\n"+WarningTestStrengthMutants+"\n"), 0o600); err != nil {
			t.Fatal(err)
		}
		_, errText, rc := f.run(t)
		if rc != 0 || !strings.Contains(errText, soh835bMissingNeedle) {
			t.Fatalf("rc=%d err=%q", rc, errText)
		}
	})
	t.Run("an unwritable marker lets the warning repeat and never aborts", func(t *testing.T) {
		soh835bIsolate(t)
		f := soh835bFixture(t, soh835bReport("", ""), metricsBriefBackend)
		if err := os.Mkdir(filepath.Join(f.sd, "wait", "worker.test-strength-warned"), 0o700); err != nil {
			t.Fatal(err)
		}
		for round := 1; round <= 2; round++ {
			out, errText, rc := f.run(t)
			if rc != 0 || !strings.Contains(out, `"status":"done"`) || !strings.Contains(errText, soh835bMissingNeedle) {
				t.Fatalf("round %d: rc=%d out=%q err=%q", round, rc, out, errText)
			}
		}
	})
}

// TestStrengthPromptItemForms covers F1.1–F1.4 and the CRLF boundary of the
// review's prompt-item-form class: every item form the stage 1 prompt line
// (internal/dispatch's testStrengthObligation, internal/dispatch/dispatch.go)
// lets a worker write parses as killed when it says `killed by` a test, so
// none gives a false warning. Every case runs the production wait path.
func TestStrengthPromptItemForms(t *testing.T) {
	// promptExample is the prompt's own item example verbatim, outer
	// backticks included.
	const promptExample = "`- <behavior>: <mutation> → killed by `<test>` (<log>)`"
	silent := func(t *testing.T, f *metricsFixture) {
		t.Helper()
		out, errText, rc := f.run(t)
		if rc != 0 {
			t.Fatalf("rc=%d err=%q", rc, errText)
		}
		if !strings.Contains(out, `"status":"done"`) {
			t.Fatalf("the settled result changed: %q", out)
		}
		if soh835bHasAnyTestStrengthWarning(errText) {
			t.Fatalf("a prompt item form warned: %q", errText)
		}
	}
	t.Run("F1.1: the prompt example verbatim warns nothing", func(t *testing.T) {
		silent(t, soh835bFixture(t, soh835bReport(promptExample, ""), metricsBriefBackend))
	})
	t.Run("F1.2: a filled item wrapped in outer backticks warns nothing", func(t *testing.T) {
		silent(t, soh835bFixture(t, soh835bReport("`"+soh835bKilled+"`", ""), metricsBriefBackend))
	})
	t.Run("F1.3: a trailing HTML comment with a space warns nothing", func(t *testing.T) {
		silent(t, soh835bFixture(t, soh835bReport(soh835bKilled+" <!-- note -->", ""), metricsBriefBackend))
	})
	t.Run("F1.4: a trailing comment without a space warns nothing", func(t *testing.T) {
		silent(t, soh835bFixture(t, soh835bReport(soh835bKilled+"<!-- note -->", ""), metricsBriefBackend))
	})
	t.Run("F1.3: the prompt example with a trailing comment warns nothing", func(t *testing.T) {
		silent(t, soh835bFixture(t, soh835bReport(promptExample+" <!-- note -->", ""), metricsBriefBackend))
	})
	t.Run("boundary: CRLF lines with a trailing comment warn nothing", func(t *testing.T) {
		body := "# Report\r\n\r\n## Obligation mutants\r\n\r\n" + soh835bKilled + " <!-- note -->\r\n\r\n## Items\r\n\r\n| item | state |\r\n| --- | --- |\r\n| slice | [done] |\r\n"
		silent(t, soh835bFixture(t, body, metricsBriefBackend))
	})
}

// TestStrengthPromptItemFormSweep is the prompt-item-form class sweep: for
// every item shape the stage 1 prompt text allows a worker to write, the
// parse result is listed in the report's ## Sweep table, and no form gives a
// false warning. Every case runs the production wait path.
func TestStrengthPromptItemFormSweep(t *testing.T) {
	const promptItem = "- <behavior>: <mutation> → killed by `<test>` (<log>)"
	cases := []struct {
		name string
		item string
		body string
		crlf bool
	}{
		{name: "verbatim prompt example with outer backticks", item: "`" + promptItem + "`"},
		{name: "prompt example without the outer backticks", item: promptItem},
		{name: "prompt example with a spaced trailing comment", item: "`" + promptItem + "` <!-- note -->"},
		{name: "prompt example with an unspaced trailing comment", item: "`" + promptItem + "`<!-- note -->"},
		{name: "filled item in the documented form", item: soh835bKilled},
		{name: "filled item with trailing spaces", item: soh835bKilled + "   "},
		{name: "filled item wrapped in outer backticks", item: "`" + soh835bKilled + "`"},
		{name: "filled item with a trailing comment", item: soh835bKilled + " <!-- note -->"},
		{name: "filled item on CRLF with a trailing comment", body: "# Report\r\n\r\n## Obligation mutants\r\n\r\n" + soh835bKilled + " <!-- note -->\r\n\r\n## Items\r\n\r\n| item | state |\r\n| --- | --- |\r\n| slice | [done] |\r\n", crlf: true},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			report := soh835bReport(tc.item, "")
			if tc.body != "" {
				report = tc.body
			}
			f := soh835bFixture(t, report, metricsBriefBackend)
			out, errText, rc := f.run(t)
			if rc != 0 || !strings.Contains(out, `"status":"done"`) {
				t.Fatalf("rc=%d out=%q err=%q", rc, out, errText)
			}
			if soh835bHasAnyTestStrengthWarning(errText) {
				t.Fatalf("the shape %q gave a false warning: %q", tc.name, errText)
			}
		})
	}
}

// TestStrengthEmptyMutationNotKilled covers F2.1 and the spaces-only
// boundary of the empty-mutation class: an item whose mutation text between
// the colon and the → is empty proves nothing, so it counts as not killed.
func TestStrengthEmptyMutationNotKilled(t *testing.T) {
	warns := func(t *testing.T, item string) {
		t.Helper()
		f := soh835bFixture(t, soh835bReport(item, ""), metricsBriefBackend)
		_, errText, rc := f.run(t)
		if rc != 0 {
			t.Fatalf("rc=%d err=%q", rc, errText)
		}
		if !strings.Contains(errText, "1 obligation mutant(s) not killed") || !strings.Contains(errText, "behavior") {
			t.Fatalf("the empty mutation did not warn: %q", errText)
		}
		if strings.Contains(errText, soh835bMissingNeedle) {
			t.Fatalf("the section has an item, so the missing warning must not fire: %q", errText)
		}
	}
	t.Run("F2.1: an empty mutation is not killed", func(t *testing.T) {
		warns(t, "- behavior: → killed by `TestProbe` (.tmp/probe.log)")
	})
	t.Run("boundary: a spaces-only mutation is empty", func(t *testing.T) {
		warns(t, "- behavior:   \t → killed by `TestProbe` (.tmp/probe.log)")
	})
	t.Run("control: an empty mutation without a tail also warns", func(t *testing.T) {
		warns(t, "- behavior: → killed")
	})
	t.Run("round-2 F1: a comment-only mutation is empty", func(t *testing.T) {
		warns(t, "- behavior: <!-- note --> → killed by `TestProbe` (.tmp/probe.log)")
	})
	t.Run("round-2 F1: an unspaced comment-only mutation is empty", func(t *testing.T) {
		warns(t, "- behavior:<!--x-->→ killed by `TestProbe` (.tmp/probe.log)")
	})
}

// TestStrengthNotKilledCountsItems covers F3.1 of the duplicate-count class:
// the not-killed count counts items, not unique behavior names, while the
// preview may list each behavior once.
func TestStrengthNotKilledCountsItems(t *testing.T) {
	t.Run("F3.1: two surviving items for one behavior count 2", func(t *testing.T) {
		mutants := "- shared behavior: first mutation → survived\n- shared behavior: second mutation → survived"
		f := soh835bFixture(t, soh835bReport(mutants, ""), metricsBriefBackend)
		_, errText, rc := f.run(t)
		if rc != 0 || !strings.Contains(errText, "2 obligation mutant(s) not killed") {
			t.Fatalf("rc=%d err=%q", rc, errText)
		}
		if got := strings.Count(errText, "shared behavior"); got != 1 {
			t.Fatalf("the preview does not name the behavior once: %d in %q", got, errText)
		}
	})
	t.Run("a killed and a surviving item for one behavior count 1", func(t *testing.T) {
		mutants := "- shared behavior: first mutation → killed by `TestProbe` (.tmp/probe.log)\n- shared behavior: second mutation → survived"
		f := soh835bFixture(t, soh835bReport(mutants, ""), metricsBriefBackend)
		_, errText, rc := f.run(t)
		if rc != 0 || !strings.Contains(errText, "1 obligation mutant(s) not killed") {
			t.Fatalf("rc=%d err=%q", rc, errText)
		}
	})
	t.Run("control: two surviving behaviors count 2 and both are named", func(t *testing.T) {
		mutants := "- behavior one: first mutation → survived\n- behavior two: second mutation → survived"
		f := soh835bFixture(t, soh835bReport(mutants, ""), metricsBriefBackend)
		_, errText, rc := f.run(t)
		if rc != 0 || !strings.Contains(errText, "2 obligation mutant(s) not killed") {
			t.Fatalf("rc=%d err=%q", rc, errText)
		}
		if !strings.Contains(errText, "behavior one") || !strings.Contains(errText, "behavior two") {
			t.Fatalf("the behaviors are not named: %q", errText)
		}
	})
}

// TestStrengthBehaviorEscapes covers F4.1–F4.3 of the control-injection
// class: U+2028, U+0085 and a bidi control in a behavior name are escaped in
// the production warning, never emitted raw.
func TestStrengthBehaviorEscapes(t *testing.T) {
	escaped := func(t *testing.T, name, needle, raw string) {
		t.Helper()
		f := soh835bFixture(t, soh835bReport("- "+name+": mutation → survived", ""), metricsBriefBackend)
		_, errText, rc := f.run(t)
		if rc != 0 {
			t.Fatalf("rc=%d err=%q", rc, errText)
		}
		if !strings.Contains(errText, "1 obligation mutant(s) not killed") {
			t.Fatalf("the surviving item did not warn: %q", errText)
		}
		if !strings.Contains(errText, needle) {
			t.Fatalf("the control is not escaped as %q: %q", needle, errText)
		}
		if strings.Contains(errText, raw) {
			t.Fatalf("the control reached stderr raw: %q", errText)
		}
	}
	t.Run("F4.1: U+2028 is escaped", func(t *testing.T) {
		escaped(t, "bad\u2028behavior", `\u2028`, "\u2028")
	})
	t.Run("F4.2: U+0085 is escaped", func(t *testing.T) {
		escaped(t, "bad\u0085behavior", `\u0085`, "\u0085")
	})
	t.Run("F4.3: a bidi control is escaped", func(t *testing.T) {
		escaped(t, "bad\u202ebehavior", `\u202e`, "\u202e")
	})
}

// TestStrengthBehaviorBoundTextEscapes is the table test of the behavior
// preview escape: every control and separator class becomes its \u escape,
// spaces still collapse and ordinary text stays verbatim. The oracle is the
// settled class list of the review (C0, DEL, C1 including U+0085, U+2028,
// U+2029, the bidi controls), not the implementation.
func TestStrengthBehaviorBoundTextEscapes(t *testing.T) {
	cases := []struct{ in, want string }{
		{"a\x00b", `a\u0000b`},
		{"a\tb", `a\u0009b`},
		{"a\x1fb", `a\u001fb`},
		{"a\x7fb", `a\u007fb`},
		{"a\u0085b", `a\u0085b`},
		{"a\u009fb", `a\u009fb`},
		{"a\u2028b", `a\u2028b`},
		{"a\u2029b", `a\u2029b`},
		{"a\u202eb", `a\u202eb`},
		{"a\u2066b", `a\u2066b`},
		{"a\u061cb", `a\u061cb`},
		{"a\u200eb", `a\u200eb`},
		{"a  b", "a b"},
		{"ação", "ação"},
	}
	for _, tc := range cases {
		if got := testStrengthBehaviorBoundText(tc.in); got != tc.want {
			t.Errorf("testStrengthBehaviorBoundText(%q) = %q, want %q", tc.in, got, tc.want)
		}
	}
}

// TestStrengthHeadingClosingHashes covers F5.1 and F5.2 of the
// heading-normalization class: only the CommonMark spaced closing "#"
// sequence is stripped, so "## Obligation mutants###" is not the documented
// section and "## Obligation mutants ##" is.
func TestStrengthHeadingClosingHashes(t *testing.T) {
	t.Run("F5.1: adjacent closing hashes are heading text", func(t *testing.T) {
		f := soh835bFixture(t, "# Report\n\n## Obligation mutants###\n\n"+soh835bKilled+"\n\n## Items\n\n| item | state |\n| --- | --- |\n| slice | [done] |\n", metricsBriefBackend)
		_, errText, rc := f.run(t)
		if rc != 0 || !strings.Contains(errText, soh835bMissingNeedle) {
			t.Fatalf("a malformed heading silenced the check: rc=%d err=%q", rc, errText)
		}
	})
	t.Run("F5.2: a spaced closing sequence closes the heading", func(t *testing.T) {
		f := soh835bFixture(t, "# Report\n\n## Obligation mutants ##\n\n"+soh835bKilled+"\n\n## Items\n\n| item | state |\n| --- | --- |\n| slice | [done] |\n", metricsBriefBackend)
		_, errText, rc := f.run(t)
		if rc != 0 || soh835bHasAnyTestStrengthWarning(errText) {
			t.Fatalf("the spaced closing sequence did not match: rc=%d err=%q", rc, errText)
		}
	})
	t.Run("F5.2: a spaced triple closing sequence closes the heading", func(t *testing.T) {
		f := soh835bFixture(t, "# Report\n\n## Obligation mutants   ###\n\n"+soh835bKilled+"\n\n## Items\n\n| item | state |\n| --- | --- |\n| slice | [done] |\n", metricsBriefBackend)
		_, errText, rc := f.run(t)
		if rc != 0 || soh835bHasAnyTestStrengthWarning(errText) {
			t.Fatalf("the spaced triple closing sequence did not match: rc=%d err=%q", rc, errText)
		}
	})
	t.Run("round-2 F2: a trailing comment is not heading text", func(t *testing.T) {
		for _, heading := range []string{"## Obligation mutants <!-- note -->", "## Obligation mutants<!--x-->"} {
			f := soh835bFixture(t, "# Report\n\n"+heading+"\n\n"+soh835bKilled+"\n\n## Items\n\n| item | state |\n| --- | --- |\n| slice | [done] |\n", metricsBriefBackend)
			_, errText, rc := f.run(t)
			if rc != 0 || soh835bHasAnyTestStrengthWarning(errText) {
				t.Fatalf("%q: the commented heading did not match: rc=%d err=%q", heading, rc, errText)
			}
		}
	})
	t.Run("control: the lowercase heading still matches", func(t *testing.T) {
		f := soh835bFixture(t, "# Report\n\n## obligation mutants\n\n"+soh835bKilled+"\n\n## Items\n\n| item | state |\n| --- | --- |\n| slice | [done] |\n", metricsBriefBackend)
		_, errText, rc := f.run(t)
		if rc != 0 || soh835bHasAnyTestStrengthWarning(errText) {
			t.Fatalf("the lowercase heading did not match: rc=%d err=%q", rc, errText)
		}
	})
	t.Run("the same rule holds for the Sweep heading", func(t *testing.T) {
		brief, _ := soh835bReviewFixture(t)
		f := soh835bFixture(t, "# Report\n\n## Obligation mutants\n\n"+soh835bKilled+"\n\n## Sweep ###\n\n- covered\n", brief)
		_, errText, rc := f.run(t)
		if rc != 0 || strings.Contains(errText, soh835bSweepNeedle) {
			t.Fatalf("the spaced closing Sweep heading warned: rc=%d err=%q", rc, errText)
		}
		f = soh835bFixture(t, "# Report\n\n## Obligation mutants\n\n"+soh835bKilled+"\n\n## Sweep###\n\n- covered\n", brief)
		_, errText, rc = f.run(t)
		if rc != 0 || !strings.Contains(errText, soh835bSweepNeedle) {
			t.Fatalf("the adjacent-hash Sweep heading silenced the warning: rc=%d err=%q", rc, errText)
		}
	})
}

// soh984Run settles a report with the mutants section and returns stderr.
func soh984Run(t *testing.T, mutants string) string {
	t.Helper()
	f := soh835bFixture(t, soh835bReport(mutants, ""), metricsBriefBackend)
	out, errText, rc := f.run(t)
	if rc != 0 || !strings.Contains(out, `"status":"done"`) {
		t.Fatalf("rc=%d out=%q err=%q", rc, out, errText)
	}
	return errText
}

const soh984Form = "expected '- <behavior>: <mutation> → killed by `<test>` (<log path>)'"

// TestStrengthKilledForms covers SOH-984 E1 and its class variants: an item
// that says `killed by` a test in backticks is killed, whatever arrows the
// mutation holds and whatever text follows. noLog tells whether the item is
// expected to earn the softer warning.
func TestStrengthKilledForms(t *testing.T) {
	for _, tc := range []struct {
		name  string
		item  string
		noLog bool
	}{
		{"card: no log", "- hard cap: `no_hard_cap` → killed by `defer_ends_a_recovered_lease_at_the_hard_cap`", true},
		{"card: two tests, one by suffix", "- claim order: `order_old` → killed by `teste_a` and both `..._sufixo` tests", true},
		{"card: an arrow in the mutation", "- Outage treated as terminal: `Some(retry_at)` → `None` → killed by `teste` (`log`).", false},
		{"card: prose after the log", "- retry_at equal to the pause: `x = y` → killed by `teste` (`log`). The first version survived; the test was strengthened.", false},
		{"arrow inside backticks", "- transition: accept `open → closed` → killed by `T` (a.log)", false},
		{"ASCII arrows in the mutation", "- return: `fn a() -> bool` -> `fn a() -> u8` → killed by `T` (a.log)", false},
		{"ASCII result arrow", "- return: always true -> killed by `T` (a.log)", false},
		{"a result word quoted in the mutation", "- state: drop `running → survived` → killed by `T` (a.log)", false},
		{"an arrow and a result word in the test name", "- state: drop the check → killed by `T/running → survived` (a.log)", false},
		{"both", "- cap: drop it → killed by both `A` and `B` (a.log)", false},
		{"words before the name", "- cap: drop it → killed by the two hard-cap tests: `A`, `B` (a.log)", false},
		{"F1: checks in two tests", "- cap: drop it → killed by the byte-identical marker + prompt-count checks in `TestDispatchQueuePendingRefusesSecondQueue` and `TestDispatchQueuePendingLegacyRefusesBeforeTyping` (`x.mutant-m3.log`)", false},
		{"F1: Portuguese words", "- cap: drop it → killed by subtestes de `T` (a.log)", false},
		{"F1: words before by", "- cap: drop it → killed in both directions by `T` (a.log)", false},
		{"F1: assertion in", "- cap: drop it → killed by assertion in `T` (a.log)", false},
		{"F1: a link", "- cap: drop it → killed by [`T`](x_test.go) (a.log)", false},
		{"F1: names in parentheses", "- cap: drop it → killed by 2 tests (`A`, `B`) (a.log)", false},
		{"F1: new test", "- cap: drop it → killed by new test `T` (a.log)", false},
		{"F1: test and a colon", "- cap: drop it → killed by test: `T` (a.log)", false},
		{"F1: subtest of", "- cap: drop it → killed by subtest `a` of `T` (a.log)", false},
		{"a name after a command", "- cap: drop it → killed by `go test ./x` in `T` (a.log)", false},
		{"a name after a denied one", "- cap: drop it → killed not by `A` but by `B` (a.log)", false},
		{"a name after a denied cause", "- cap: drop it → killed not by hand but by `B` (a.log)", false},
		{"a name before a denied one", "- cap: drop it → killed by `A`, not by `B` (a.log)", false},
		{"not only", "- cap: drop it → killed not only by `A` (a.log)", false},
		{"a test title with spaces", "- cap: drop it → killed by `closes the pane when it is idle` (a.log)", false},
		{"a test title that starts like a program", "- cap: drop it → killed by `make sure it closes` (a.log)", false},
		{"a subtest that names a log", "- cap: drop it → killed by `TestRead/skips a.log` (a.log)", false},
		{"subtests of a test", "- cap: drop it → killed by two subtests of `A` (a.log)", false},
		{"after a line that describes the columns", "Each row: behavior → mutation → killed by → log.\n- cap: drop it → killed by `A` (a.log)", false},
		{"log without parentheses", "- cap: drop it → killed by `A`, log `mut/a.log`", false},
		{"emphasis", "- cap: drop it → **killed** by **`A`** (a.log)", false},
		{"subtest with spaces and accents", "- limite: não aplica o limite → killed by `TestLimite/não passa do máximo` (a.log)", false},
		{"numbered", "1. cap: drop it → killed by `A` (a.log)", false},
		{"star", "* cap: drop it → killed by `A` (a.log)", false},
		{"plus after mixed tab and spaces", " \t+\tcap: drop it → killed by `A` (a.log)", false},
		{"table row", "| cap: drop it → killed by `A` (a.log) |", false},
		{"CRLF", "- cap: drop it → killed by `A` (a.log)\r\n- cap: skip it → killed by `B` (b.log)\r", false},
		{"wrapped before the arrow", "- cap: a long mutation\n  → killed by `A` (a.log)", false},
		{"wrapped after the arrow", "- cap: a long mutation →\n  killed by `A` (a.log)", false},
		{"wrapped before the name", "- cap: a long mutation → killed by\n  `A` (a.log)", false},
		{"wrapped at the log", "- cap: a long mutation → killed by `A`\n  (`log`)", false},
		{"wrapped inside a Rust mutation", "- cap: `Some(a)` →\n  `None::<T>` → killed by `A` (a.log)", false},
		{"wrapped without indentation", "- cap: a long\nmutation → killed by `A` (a.log)", false},
		{"wrapped before the name without indentation", "- cap: a long mutation → killed by\n`A` (a.log)", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			errText := soh984Run(t, tc.item)
			if strings.Contains(errText, soh835bMissingNeedle) || strings.Contains(errText, soh835bNotKilledNeedl) {
				t.Fatalf("a killed item reads as not killed: %q", errText)
			}
			if got := strings.Contains(errText, "report of 'worker' has 1 "+soh984NoLogNeedle); got != tc.noLog {
				t.Fatalf("no-log warning=%v want %v: %q", got, tc.noLog, errText)
			}
			if !tc.noLog && soh835bHasAnyTestStrengthWarning(errText) {
				t.Fatalf("a complete item warned: %q", errText)
			}
		})
	}
}

// TestStrengthNotKilledForms covers SOH-984 E1 and E2: another result, an
// empty mutation and a missing test name are not killed; only the last one
// earns the missing-name clause.
func TestStrengthNotKilledForms(t *testing.T) {
	const nameClause = "the test name is missing in 1 of them"
	for _, tc := range []struct {
		name    string
		item    string
		unnamed bool
	}{
		{"card: tests without a name", "- cap: drop it → killed by both hard-cap tests", true},
		{"only a log in backticks", "- cap: drop it → killed by both hard-cap tests (`a.log`)", true},
		{"a log in the place of the name", "- cap: drop it → killed by `a.log`", true},
		{"a flag of the suite", "- cap: drop it → killed by the suite with `-race` (a.log)", true},
		{"backticks in the next sentence", "- cap: drop it → killed by the suite. The `cap` flag stays (a.log)", true},
		{"killed alone", "- cap: drop it → killed (a.log)", true},
		{"a list item with an arrow after by", "- cap: drop it → killed by → the suite (a.log)", true},
		{"F2: denied after another cause", "- cap: drop it → killed by hand, not by the `T` test (a.log)", true},
		{"F2: a tool command", "- cap: drop it → killed by the compiler and `go vet` (a.log)", true},
		{"F2: none of", "- cap: drop it → killed by none of `T` (a.log)", true},
		{"F2: not a test", "- cap: drop it → killed by a timeout, not a test `T` (a.log)", true},
		{"F2: a command in the middle", "- cap: drop it → killed by the `go build` error (a.log)", true},
		{"denied with more words", "- cap: drop it → killed by hand, not by the regression test `T` (a.log)", true},
		{"no test named", "- cap: drop it → killed by the build, no test named `T` ran (a.log)", true},
		{"a denied list", "- cap: drop it → killed by neither `A` nor `B`, `C` (a.log)", true},
		{"denied in brackets", "- cap: drop it → killed by hand (not [`T`](x_test.go), a.log)", true},
		{"denied in Portuguese", "- cap: drop it → killed by timeout, não pelo teste `T` (a.log)", true},
		{"other commands", "- cap: drop it → killed by `npm run lint`, `cargo check`, `CGO_ENABLED=0 go test ./x`, `make test`, `node x.mjs` and `-race` (a.log)", true},
		{"logs of other kinds", "- cap: drop it → killed by the suite (`run/a.txt`, `b.out`, `.soho/ws/reports/run.d/a`, `log`)", true},
		{"no by", "- cap: drop it → killed, see `T` (a.log)", true},
		{"an empty name", "- cap: drop it → killed by ` ` (a.log)", true},
		{"survived", "- cap: drop it → survived", false},
		{"survived after an arrow in the mutation", "- cap: `Some(x)` → `None` → survived, killed by `T` only on Linux (a.log)", false},
		{"killed quoted in the mutation", "- cap: drop `x → killed by `T`` → survived", false},
		{"not run", "- cap: drop it → not run (a.log)", false},
		{"not killed", "- cap: drop it → not killed by `T` (a.log)", false},
		{"unknown result", "- cap: `Some(x)` → `None`", false},
		{"the word killed in the mutation", "- cap: a killed worker → stays, by `T` (a.log)", false},
		{"empty mutation without a log", "- cap: → killed by `T`", false},
		{"empty mutation in a table row", "| cap: | → killed by `T` (a.log) |", false},
		{"wrapped", "- cap: a long mutation\n  → survived", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			errText := soh984Run(t, tc.item)
			if !strings.Contains(errText, "report of 'worker' has 1 "+soh835bNotKilledNeedl+" (cap)") || !strings.Contains(errText, soh984Form) {
				t.Fatalf("the item did not warn as not killed with the form: %q", errText)
			}
			if got := strings.Contains(errText, nameClause); got != tc.unnamed {
				t.Fatalf("missing-name clause=%v want %v: %q", got, tc.unnamed, errText)
			}
			if strings.Contains(errText, soh984NoLogNeedle) {
				t.Fatalf("a not-killed item was counted without a log: %q", errText)
			}
		})
	}
	t.Run("a missing arrow leaves the section without a killed mutant", func(t *testing.T) {
		if errText := soh984Run(t, "- cap: drop it, killed by `T` (a.log)"); !strings.Contains(errText, soh835bMissingNeedle) {
			t.Fatalf("err=%q", errText)
		}
	})
	t.Run("an indented item without a marker keeps its own result", func(t *testing.T) {
		errText := soh984Run(t, "- cap: drop it → survived\n  order: swap it → killed by `T` (a.log)")
		if !strings.Contains(errText, "has 1 "+soh835bNotKilledNeedl+" (cap)") {
			t.Fatalf("a wrapped item hid the survivor: %q", errText)
		}
	})
}

// TestStrengthNoLog covers SOH-984 E3: killed items without a log give one
// softer warning with their number, silenced by a log named for the section.
func TestStrengthNoLog(t *testing.T) {
	items := "- cap: drop it → killed by `A`\n- order: swap it → killed by `B`\n"
	t.Run("counts only the killed items without a log, once", func(t *testing.T) {
		f := soh835bFixture(t, soh835bReport(items+soh835bKilled, ""), metricsBriefBackend)
		_, errText, rc := f.run(t)
		if rc != 0 || !strings.Contains(errText, "report of 'worker' has 2 "+soh984NoLogNeedle) || strings.Count(errText, soh984Form) != 1 {
			t.Fatalf("rc=%d err=%q", rc, errText)
		}
		if strings.Contains(errText, soh835bNotKilledNeedl) || strings.Contains(errText, soh835bMissingNeedle) {
			t.Fatalf("a missing log reads as not killed: %q", errText)
		}
		if _, again, _ := f.run(t); soh835bHasAnyTestStrengthWarning(again) {
			t.Fatalf("the second poll warned again: %q", again)
		}
	})
	t.Run("goes out beside the not-killed warning", func(t *testing.T) {
		errText := soh984Run(t, items+"- lock: skip it → survived")
		if !strings.Contains(errText, "has 1 "+soh835bNotKilledNeedl+" (lock)") || !strings.Contains(errText, "has 2 "+soh984NoLogNeedle) {
			t.Fatalf("err=%q", errText)
		}
	})
	for name, section := range map[string]string{
		"before the items":            "Logs: `.tmp/mut/a.log`\n\n" + items,
		"without the word log":        "Every run is in .tmp/mut/a.log.\n\n" + items,
		"a folder of logs":            "The logs are in `.tmp/mut/`.\n\n" + items,
		"after the items":             items + "\nLog of all: a.log",
		"a text log":                  "Output: `mut/run.txt`\n\n" + items,
		"a log with another ending":   "Log of the runs: `mut/run.json`\n\n" + items,
		"a folder without backticks":  "Logs: ./mut/\n\n" + items,
		"a path in the report folder": "See `.soho/ws/reports/slice.d/mutants`.\n\n" + items,
		"a list line that is no item": "- log: `a.log`\n" + items,
		"a subheading":                "### Round 1 (`a.log`)\n\n" + items,
	} {
		t.Run("section log "+name, func(t *testing.T) {
			if errText := soh984Run(t, section); soh835bHasAnyTestStrengthWarning(errText) {
				t.Fatalf("a section log did not silence the warning: %q", errText)
			}
		})
	}
	for name, section := range map[string]string{
		"no log kept":           "No log was kept in `mut/`.\n\n" + items,
		"a word only":           "The logs follow.\n\n" + items,
		"a call":                "The mutants edit `console.log(x)`.\n\n" + items,
		"F4: a source folder":   "The `internal/log/x.go` file changed.\n\n" + items,
		"a bare source folder":  "The internal/log/x.go file changed.\n\n" + items,
		"a source log package":  "The log package `internal/log/` changed.\n\n" + items,
		"a source after a log":  "The log reader is in `internal/x.go`.\n\n" + items,
		"a folder with a log":   "Edited `a.log/x.go`.\n\n" + items,
		"a source as the note":  "- cap: drop it → killed by [`A`](internal/log/x_test.go)\n- order: swap it → killed by `B` in (`internal/log/x.go`)",
		"a log in a fence":      "```text\na.log\n```\n\n" + items,
		"a log in a comment":    "<!-- a.log -->\n\n" + items,
		"a log of one item":     items + soh835bKilled,
		"a note in place of it": "- cap: drop it → killed by `A` (both hosts)\n- order: swap it → killed by `B` (strengthened)",
	} {
		t.Run("no section log "+name, func(t *testing.T) {
			if errText := soh984Run(t, section); !strings.Contains(errText, "has 2 "+soh984NoLogNeedle) {
				t.Fatalf("err=%q", errText)
			}
		})
	}
}

// TestStrengthHostileArrowRun keeps the parse of hostile text bounded: a long
// run of arrows and wrapped lines settles, and the behavior stays escaped.
func TestStrengthHostileArrowRun(t *testing.T) {
	section := "- cap\u202e: " + strings.Repeat("->", 50000) + strings.Repeat("\n  → `", 5000) + "\n  → survived"
	errText := soh984Run(t, section)
	if !strings.Contains(errText, "has 1 "+soh835bNotKilledNeedl+` (cap\u202e)`) {
		t.Fatalf("err=%.400q", errText)
	}
}

// TestStrengthReportWithLayerEvidence settles the SOH-962 shape through wait:
// the counts of the done line are the two layers, and nothing warns.
func TestStrengthReportWithLayerEvidence(t *testing.T) {
	layers := "\n## Test layers\n\n- unit: PASS — the owned packages\n  - command: go test ./internal/x\n  - log: a.log\n  - 12 tests\n- mutation: PASS — both killed\n  - `m1` killed\n  - `m2` killed\n  - log: b.log\n"
	f := soh835bFixture(t, soh835bReport(soh835bKilled, "")+layers, metricsBriefBackend)
	out, errText, rc := f.run(t)
	if rc != 0 || !strings.Contains(out, `"test_layers":{"pass":2,"fail":0,"not_run":0,"blocked":0,"na":0,"unmarked":0,"ci_only":0}`) {
		t.Fatalf("rc=%d out=%q", rc, out)
	}
	if strings.Contains(errText, "Test layers") {
		t.Fatalf("nested evidence warned: %q", errText)
	}
}

// TestStrengthCommentRule holds the shared comment rule in the section reader
// (SOH-834 F1, F3): what comes before the section does not hide it, and a
// section inside a comment does not count.
func TestStrengthCommentRule(t *testing.T) {
	for name, tt := range map[string]struct {
		before, mutants string
		missing         bool
	}{
		"comment with an empty line and a fence": {"<!-- note\n\n```\n-->\n", soh835bKilled, false},
		"quoted opening":                         {"The reader takes `<!--` as an opening.\n", soh835bKilled, false},
		"opening never closed":                   {"<!-- never closed\n\n", soh835bKilled, false},
		"items inside a comment":                 {"", "<!--\n\n" + soh835bKilled + "\n-->", true},
	} {
		t.Run(name, func(t *testing.T) {
			f := soh835bFixture(t, tt.before+soh835bReport(tt.mutants, "")+"\n<!-- soho:report-complete -->\n", metricsBriefBackend)
			_, errText, rc := f.run(t)
			if rc != 0 || strings.Contains(errText, soh835bMissingNeedle) != tt.missing {
				t.Errorf("rc=%d, want a missing section %v: %q", rc, tt.missing, errText)
			}
		})
	}
}
