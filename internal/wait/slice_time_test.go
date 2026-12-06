package wait

// SOH-585 stage b1: the settle-time slice warning. The fixtures pin the two
// mtimes reportDurationS reads — the last-report marker (the dispatch's clock
// start) and the report (its end) — so every duration the tests assert is the
// fixture's, not the wall clock's: the marker stands minutesAgo + 2s before
// the report, and the floored minute count is exactly minutesAgo.

import (
	"bytes"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/djalmajr/soho/internal/core"
	"github.com/djalmajr/soho/internal/jsonjs"
	"github.com/djalmajr/soho/internal/platform"
)

// sliceWarningText is the decision-4 warning without the "soho: warning: "
// prefix core.Warn adds: the agent, the floored minutes and the limit.
const sliceWarningText = "slice of '%s' took %d minutes, over slice_max_minutes %d; split the next slice into stages, each with a few files and its own proof and review"

type sliceTimeFixture struct {
	sd     string
	ctx    *core.Config
	env    platform.Env
	base   string
	report string
}

func newSliceTimeFixture(t *testing.T, roster, reportBody string, minutesAgo int) *sliceTimeFixture {
	t.Helper()
	f := newQueuedProbeFixture(t, "idle", "5", "done screen\n", nil)
	if err := os.WriteFile(filepath.Join(f.sd, "agents.tsv"), []byte(roster), 0o600); err != nil {
		t.Fatal(err)
	}
	report := filepath.Join(f.sd, "reports", "worker.md")
	if err := os.MkdirAll(filepath.Dir(report), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(report, []byte(reportBody), 0o600); err != nil {
		t.Fatal(err)
	}
	marker := core.LastReportPath(f.sd, "worker")
	if err := os.WriteFile(marker, []byte(report+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	info, err := os.Stat(report)
	if err != nil {
		t.Fatal(err)
	}
	markerAt := info.ModTime().Add(-time.Duration(minutesAgo)*time.Minute - 2*time.Second)
	if err := os.Chtimes(marker, markerAt, markerAt); err != nil {
		t.Fatal(err)
	}
	f.env["HERDR_WORKSPACE_ID"] = "ws"
	return &sliceTimeFixture{sd: f.sd, ctx: f.ctx, env: f.env, base: filepath.Dir(filepath.Dir(f.sd)), report: report}
}

func (f *sliceTimeFixture) set(key, value string) {
	f.ctx.Entries[key] = core.ConfigEntry{Value: value}
}

// run drives WaitFor once with the friction log captured beside the state
// dir; it returns stdout, stderr, the friction log and the exit code.
func (f *sliceTimeFixture) run(t *testing.T) (string, string, string, int) {
	t.Helper()
	friction := filepath.Join(f.base, "friction.log")
	oldFriction := frictionLogFile
	SetFrictionLogFile(friction)
	var stdout, stderr bytes.Buffer
	oldOut, oldErr := platform.Stdout, platform.Stderr
	platform.Stdout, platform.Stderr = &stdout, &stderr
	code := WaitFor([]string{"worker"}, f.sd, f.ctx, f.env, 5000, false, "")
	platform.Stdout, platform.Stderr = oldOut, oldErr
	SetFrictionLogFile(oldFriction)
	flog, _ := os.ReadFile(friction)
	return stdout.String(), stderr.String(), string(flog), code
}

// resetSliceConfigWarned gives each test its own once-per-run warning state:
// the map is process-wide, and one `soho wait` process is one run.
func resetSliceConfigWarned(t *testing.T) {
	t.Helper()
	old := sliceConfigWarned
	sliceConfigWarned = map[string]bool{}
	t.Cleanup(func() { sliceConfigWarned = old })
}

func TestSliceTimeOverLimit(t *testing.T) { // mutation: the warning fires for a duration at or under the limit
	t.Run("wait: an implementer report over the limit warns once with the exact text and slice_minutes, metrics off", func(t *testing.T) {
		resetSliceConfigWarned(t)
		f := newSliceTimeFixture(t, metricsImplementerRoster, metricsImplementerReport, 150)
		out, errText, flog, code := f.run(t)
		if code != 0 || !strings.Contains(out, `"status":"done"`) {
			t.Fatalf("code=%d out=%q", code, out)
		}
		want := fmt.Sprintf("soho: warning: "+sliceWarningText, "worker", 150, 120)
		if n := strings.Count(errText, want); n != 1 {
			t.Fatalf("want the warning exactly once, got %d: stderr=%q", n, errText)
		}
		if !strings.Contains(out, `"slice_minutes":150`) {
			t.Fatalf("wait line missing slice_minutes: %q", out)
		}
		if n := strings.Count(flog, fmt.Sprintf(sliceWarningText, "worker", 150, 120)); n != 1 {
			t.Fatalf("friction log must carry the warning exactly once: %q", flog)
		}
	})
	t.Run("wait: the warning is independent of metrics=on", func(t *testing.T) {
		resetSliceConfigWarned(t)
		f := newSliceTimeFixture(t, metricsImplementerRoster, metricsImplementerReport, 150)
		f.set("metrics", "on")
		out, errText, _, code := f.run(t)
		if code != 0 || !strings.Contains(out, `"status":"done"`) {
			t.Fatalf("code=%d out=%q", code, out)
		}
		if !strings.Contains(errText, fmt.Sprintf("soho: warning: "+sliceWarningText, "worker", 150, 120)) || !strings.Contains(out, `"slice_minutes":150`) {
			t.Fatalf("stderr=%q out=%q", errText, out)
		}
	})
}

func TestSliceTimeUnderLimit(t *testing.T) { // mutation: dropping the comparison warns every readable duration
	t.Run("wait: an implementer report under the limit does not warn", func(t *testing.T) {
		resetSliceConfigWarned(t)
		f := newSliceTimeFixture(t, metricsImplementerRoster, metricsImplementerReport, 30)
		out, errText, _, code := f.run(t)
		if code != 0 || !strings.Contains(out, `"status":"done"`) {
			t.Fatalf("code=%d out=%q", code, out)
		}
		if strings.Contains(errText, "slice of 'worker'") || strings.Contains(out, "slice_minutes") {
			t.Fatalf("a 30-minute slice must stay quiet: stderr=%q out=%q", errText, out)
		}
	})
}

func TestSliceTimeOtherRole(t *testing.T) { // mutation: dropping the role gate warns every role
	t.Run("wait: a reviewer report over the limit does not warn", func(t *testing.T) {
		resetSliceConfigWarned(t)
		f := newSliceTimeFixture(t, metricsReviewerRoster, reviewReportBody(0, 0, 0, 0, "pass"), 150)
		out, errText, _, code := f.run(t)
		if code != 0 || !strings.Contains(out, `"status":"done"`) {
			t.Fatalf("code=%d out=%q", code, out)
		}
		if strings.Contains(errText, "slice of 'worker'") || strings.Contains(out, "slice_minutes") {
			t.Fatalf("a reviewer never warns on slice time: stderr=%q out=%q", errText, out)
		}
	})
}

func TestSliceTimeCustomLimit(t *testing.T) { // mutation: not reading the key keeps the default 120
	t.Run("wait: slice_max_minutes=30 moves the limit: a 45-minute implementer warns over 30", func(t *testing.T) {
		resetSliceConfigWarned(t)
		f := newSliceTimeFixture(t, metricsImplementerRoster, metricsImplementerReport, 45)
		f.set("slice_max_minutes", "30")
		out, errText, _, code := f.run(t)
		if code != 0 || !strings.Contains(out, `"status":"done"`) {
			t.Fatalf("code=%d out=%q", code, out)
		}
		if !strings.Contains(errText, fmt.Sprintf("soho: warning: "+sliceWarningText, "worker", 45, 30)) || !strings.Contains(out, `"slice_minutes":45`) {
			t.Fatalf("stderr=%q out=%q", errText, out)
		}
	})
}

func TestSliceTimeInvalidValue(t *testing.T) { // mutation: accepting a refused value drops the default and the configuration warning
	t.Run("wait: slice_max_minutes=0 uses the default 120 and warns the configuration", func(t *testing.T) {
		resetSliceConfigWarned(t)
		f := newSliceTimeFixture(t, metricsImplementerRoster, metricsImplementerReport, 150)
		f.set("slice_max_minutes", "0")
		out, errText, _, code := f.run(t)
		if code != 0 || !strings.Contains(out, `"status":"done"`) {
			t.Fatalf("code=%d out=%q", code, out)
		}
		if !strings.Contains(errText, "soho: warning: invalid value '0' for slice_max_minutes; using the default 120") {
			t.Fatalf("missing the configuration warning: stderr=%q", errText)
		}
		if !strings.Contains(errText, fmt.Sprintf("soho: warning: "+sliceWarningText, "worker", 150, 120)) || !strings.Contains(out, `"slice_minutes":150`) {
			t.Fatalf("the default 120 must stand: stderr=%q out=%q", errText, out)
		}
	})
	t.Run("wait: slice_max_minutes=abc uses the default 120 and warns the configuration", func(t *testing.T) {
		resetSliceConfigWarned(t)
		f := newSliceTimeFixture(t, metricsImplementerRoster, metricsImplementerReport, 150)
		f.set("slice_max_minutes", "abc")
		out, errText, _, code := f.run(t)
		if code != 0 || !strings.Contains(out, `"status":"done"`) {
			t.Fatalf("code=%d out=%q", code, out)
		}
		if !strings.Contains(errText, "soho: warning: invalid value 'abc' for slice_max_minutes; using the default 120") {
			t.Fatalf("missing the configuration warning: stderr=%q", errText)
		}
		if !strings.Contains(errText, fmt.Sprintf("soho: warning: "+sliceWarningText, "worker", 150, 120)) || !strings.Contains(out, `"slice_minutes":150`) {
			t.Fatalf("the default 120 must stand: stderr=%q out=%q", errText, out)
		}
	})
}

func TestSliceTimeNoDuration(t *testing.T) { // mutation: an unreadable duration still runs the comparison
	t.Run("checkSliceTime: without a last-report marker there is no warning and no slice_minutes", func(t *testing.T) {
		resetSliceConfigWarned(t)
		f := newSliceTimeFixture(t, metricsImplementerRoster, metricsImplementerReport, 150)
		if err := os.Remove(core.LastReportPath(f.sd, "worker")); err != nil {
			t.Fatal(err)
		}
		line := jsonjs.O("agent", "worker", "status", "done", "report", f.report)
		var stderr bytes.Buffer
		oldErr := platform.Stderr
		platform.Stderr = &stderr
		checkSliceTime(f.sd, "worker", f.report, line, f.ctx, f.env)
		platform.Stderr = oldErr
		if strings.Contains(jsonjs.Stringify(line), "slice_minutes") {
			t.Fatalf("slice_minutes set without a duration: %s", jsonjs.Stringify(line))
		}
		if stderr.Len() != 0 {
			t.Fatalf("warning without a duration: %q", stderr.String())
		}
	})
}
