package wait

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/djalmajr/soho/internal/core"
	"github.com/djalmajr/soho/internal/jsonjs"
)

// rewriteOnceScript rewrites the report named by its first argument once, to
// a new body, and exits 0; a second run leaves the report alone. Every run
// appends one line to the counter file beside it.
func rewriteOnceScript(t *testing.T, dir string) string {
	t.Helper()
	script := filepath.Join(dir, "rewrite-once.sh")
	counter := filepath.Join(dir, "rewrite-runs")
	body := "#!/bin/sh\n" +
		"printf 'run\\n' >> " + counter + "\n" +
		"if grep -q 'rewritten while the line ran' \"$1\"; then exit 0; fi\n" +
		"printf 'rewritten while the line ran\\n' > \"$1\"\n"
	if err := os.WriteFile(script, []byte(body), 0o700); err != nil {
		t.Fatal(err)
	}
	return script
}

func scriptRuns(t *testing.T, dir string) int {
	t.Helper()
	raw, err := os.ReadFile(filepath.Join(dir, "rewrite-runs"))
	if err != nil {
		t.Fatal(err)
	}
	return len(strings.Fields(string(raw)))
}

func TestHardVerifyReportChangedWhileLineRuns(t *testing.T) {
	verifyPOSIXOnly(t)
	dir := t.TempDir()
	f := hardFixture(t, metricsImplementerRoster, hardCleanReport, verifyBrief(dir, ""))
	script := rewriteOnceScript(t, dir)
	// Write the brief with the script, so the line rewrites the report
	// while it runs.
	if err := os.WriteFile(filepath.Join(filepath.Dir(f.report), "worker.brief.md"),
		[]byte(verifyBrief(dir, "Hard verify: "+script+" "+f.report+" → ok\n")), 0o600); err != nil {
		t.Fatal(err)
	}
	out, errText, _, code := f.run(t)
	if code != 16 {
		t.Fatalf("exit = %d, want 16: %s", code, out)
	}
	if !strings.Contains(errText, "read the new report and run 'soho wait worker' again") || strings.Contains(errText, "send a correction") {
		t.Fatalf("stderr = %q, want the changed-report next without a correction", errText)
	}
	items := hardFailed(t, out)
	if len(items) != 1 || items[0]["status"] != "not-run" || !strings.Contains(fmt.Sprint(items[0]["reason"]), hardVerifyChanged) {
		t.Fatalf("hard_failed = %v, want one not-run item with %q", items, hardVerifyChanged)
	}
	if n := scriptRuns(t, dir); n != 1 {
		t.Fatalf("the line ran %d times, want 1", n)
	}
	// The next wait runs the lines for the new text: the script leaves it
	// alone now, so the check passes.
	if out, _, _, code = f.run(t); code != 0 || hardFailed(t, out) != nil {
		t.Fatalf("next wait exit = %d, want 0: %s", code, out)
	}
	if n := scriptRuns(t, dir); n != 2 {
		t.Fatalf("the line ran %d times, want 2 (once per text)", n)
	}
}

func TestHardVerifyLockLoserAnswersGone(t *testing.T) {
	verifyPOSIXOnly(t)
	dir := t.TempDir()
	f := hardFixture(t, metricsImplementerRoster, hardCleanReport, verifyBrief(dir, "Hard verify: "+hardCounted(dir)+" → ok"))
	unlock, err := core.TryLockPath(hardVerifyFile(f.sd, "worker", f.report) + ".lock")
	if err != nil {
		t.Fatal(err)
	}
	type result struct {
		out  string
		code int
	}
	done := make(chan result, 1)
	go func() {
		out, _, _, code := f.run(t)
		done <- result{out, code}
	}()
	// Give the wait time to reach the lock, then take the worker out of
	// the roster as an accept's release does, and only then free the
	// lock: the loser must answer gone without running a line.
	time.Sleep(300 * time.Millisecond)
	if err := os.WriteFile(filepath.Join(f.sd, "agents.tsv"), []byte("# header\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	unlock()
	got := <-done
	if got.code != 6 || !strings.Contains(got.out, `"status":"gone"`) || strings.Contains(got.out, `"hard_failed"`) {
		t.Fatalf("exit = %d, want 6 gone without hard_failed: %s", got.code, got.out)
	}
	if n := hardRuns(t, dir); n != 0 {
		t.Fatalf("the lock loser ran the line %d times, want 0", n)
	}
	files, _ := filepath.Glob(filepath.Join(f.sd, "wait", "worker.hard-verify-*"))
	for _, file := range files {
		if !strings.HasSuffix(file, ".lock") && !strings.HasSuffix(file, "-warned") {
			t.Fatalf("the lock loser wrote a kept result: %s", file)
		}
	}
}

// A worker of the same name whose present task is another report is
// another task: the hard check answers gone, not a run for this one.
func TestHardVerifyOtherPresentTaskAnswersGone(t *testing.T) {
	verifyPOSIXOnly(t)
	dir := t.TempDir()
	f := hardFixture(t, metricsImplementerRoster, hardCleanReport, verifyBrief(dir, "Hard verify: "+hardCounted(dir)+" → ok"))
	other := filepath.Join(f.sd, "reports", "worker-other.md")
	if err := os.WriteFile(other, []byte(hardCleanReport), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(core.LastReportPath(f.sd, "worker"), []byte(other+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	outcome := checkHardVerify(f.sd, "worker", f.report, "implementer", jsonjs.O(), f.ctx, f.env, "")
	if !outcome.Gone || len(outcome.Failed) != 0 {
		t.Fatalf("outcome = %+v, want Gone with no failed items", outcome)
	}
	if n := hardRuns(t, dir); n != 0 {
		t.Fatalf("the line ran %d times, want 0", n)
	}
}

// An accept that closed the worker also removed the kept lines or the kept
// result. A wait beside it reads them as lost, and answers gone instead of a
// failed check; with the worker still there the same loss is a failure.
func TestHardVerifyLossAfterReleaseAnswersGone(t *testing.T) {
	verifyPOSIXOnly(t)
	for _, released := range []bool{true, false} {
		for _, lost := range []string{"lines", "result"} {
			t.Run(fmt.Sprintf("released=%v/%s", released, lost), func(t *testing.T) {
				dir := t.TempDir()
				f := hardFixture(t, metricsImplementerRoster, hardCleanReport, verifyBrief(dir, "Hard verify: "+hardCounted(dir)+" → ok"))
				file := hardVerifyLinesFile(f.sd, "worker", f.report)
				if lost == "result" {
					file = hardVerifyFile(f.sd, "worker", f.report)
				}
				if err := os.MkdirAll(filepath.Dir(file), 0o700); err != nil {
					t.Fatal(err)
				}
				if err := os.WriteFile(file, []byte("not a record\n"), 0o600); err != nil {
					t.Fatal(err)
				}
				if released {
					if err := os.WriteFile(filepath.Join(f.sd, "agents.tsv"), []byte("# header\n"), 0o600); err != nil {
						t.Fatal(err)
					}
				}
				outcome := checkHardVerify(f.sd, "worker", f.report, "implementer", jsonjs.O(), f.ctx, f.env, "")
				if outcome.Gone != released || (len(outcome.Failed) == 0) != released {
					t.Fatalf("outcome = %+v with released=%v", outcome, released)
				}
				if n := hardRuns(t, dir); n != 0 {
					t.Fatalf("the line ran %d times, want 0", n)
				}
			})
		}
	}
}

// An accept that closed the worker leaves nothing for the wait beside it to
// run: the ordinary Verify: lines stop there too, with no claim made.
func TestVerifyLinesStopWhenTheWorkerWasClosed(t *testing.T) {
	for _, kind := range []string{"Verify", "Hard verify"} {
		t.Run(kind, func(t *testing.T) {
			dir := t.TempDir()
			f := hardFixture(t, "# header\n", hardCleanReport, verifyBrief(dir, kind+": "+hardCounted(dir)+" → ok"))
			// The task that the pointer names is another one, as after a
			// close; it still tells the role.
			writeTaskPointer(t, f, filepath.Join(f.sd, "reports", "worker-other.md"))
			out, _, _, code := f.run(t)
			if code != 6 || !strings.Contains(out, `"status":"gone"`) || strings.Contains(out, `"verify"`) {
				t.Fatalf("exit = %d, want 6 gone without a result: %s", code, out)
			}
			if n := hardRuns(t, dir); n != 0 {
				t.Fatalf("the line ran %d times, want 0", n)
			}
			if claims, _ := filepath.Glob(filepath.Join(f.sd, "wait", "worker."+verifyClaimPrefix+"*")); len(claims) != 0 {
				t.Fatalf("claims = %v, want none", claims)
			}
		})
	}
}

// A roster row can be missing with the task still open, and a wait settles that
// report (SOH-942): its lines run as before.
func TestVerifyLinesRunForAnOpenTaskWithoutRosterRow(t *testing.T) {
	for _, kind := range []string{"Verify", "Hard verify"} {
		t.Run(kind, func(t *testing.T) {
			dir := t.TempDir()
			f := hardFixture(t, "# header\n", completeImplementerReport, verifyBrief(dir, kind+": "+hardCounted(dir)+" → ok"))
			writeTaskPointer(t, f, f.report)
			out, _, _, code := f.run(t)
			if code != 0 || !strings.Contains(out, `"status":"done"`) {
				t.Fatalf("exit = %d, want 0 done: %s", code, out)
			}
			if n := hardRuns(t, dir); n != 1 {
				t.Fatalf("the line ran %d times, want 1", n)
			}
		})
	}
}

func writeTaskPointer(t *testing.T, f *verifyFixture, current string) {
	t.Helper()
	pointer, err := json.Marshal(map[string]any{
		"version": 1, "task_report": current, "current": current, "history": []string{}, "role": "implementer",
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(f.sd, "task-report-worker.json"), pointer, 0o600); err != nil {
		t.Fatal(err)
	}
}
