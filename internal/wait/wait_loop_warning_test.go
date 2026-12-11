package wait

// SOH-683 review F1: the one-warning suppression at wait level. When a
// sharing wait (the --wake observer, or an earlier foreground wait)
// already recorded this task's loop detection in the persisted .loop
// record, a later wait still settles the worker as looping but must not
// warn a second time.

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/djalmajr/soho/internal/core"
	"github.com/djalmajr/soho/internal/testutil/fakecli"
)

func TestWaitLoopingAlreadyDetectedSuppressesSecondWarning(t *testing.T) {
	// Pointer mode: the task identity idleTask derives is f.report (the
	// last-report pointer), which is what the pre-written record keys on.
	f := newHcWakeFixture(t, "1", "pointer")
	f.ctx = &core.Config{Entries: map[string]core.ConfigEntry{
		"settled_grace":       {Value: "0"},
		"stuck_warn_minutes":  {Value: "0"},
		"idle_alert_minutes":  {Value: "0"},
		"loop_detect_minutes": {Value: "10"},
		"fallback_edit":       {Value: "codex gpt-5 high"},
		"fallback_review":     {Value: "claude sonnet low"},
	}}
	// The fake clock in runWait is base 1700000000 + one minute per worker
	// state read, so the first poll samples at base+60. Pre-write the
	// task's persisted record as a sharing wait left it: detected=1, a
	// run start 20 minutes before the base (elapsed 21 at the first
	// sample, past loop_detect_minutes=10), a last sample 60 s old (inside
	// the consecutive window, so the run is not restarted), and the hash
	// of a different repetitive screen (the region changed).
	const base = 1700000000
	prev := idleFingerprint(loopRepetitiveScreen(999), "claude")
	record := fmt.Sprintf("%s\t%d\t%d\t%x\t1\n", f.report, base-20*60, base, prev[:])
	if err := os.WriteFile(filepath.Join(f.sd, "wait", "worker.loop"), []byte(record), 0o600); err != nil {
		t.Fatal(err)
	}
	rules := []fakecli.Rule{fakecliRuleGetWorker(hcWakeWorking5), fakecliRuleHcWaitAny()}
	rules = append(rules, loopScreenRules(func(call int) string { return loopRepetitiveScreen(call) }, 10)...)
	f.installHc(t, rules...)
	code, out, stderr := f.runWait(t, true, 0)
	if code != 6 {
		t.Fatalf("code=%d out=%q stderr=%q, want looping exit 6", code, out, stderr)
	}
	for _, want := range []string{
		`"status":"looping"`,
		`"cause":"repeating the same text without tool calls for 21 minutes"`,
		`"next":"soho reopen worker --kind codex --model gpt-5 --effort high --redispatch"`,
	} {
		if !strings.Contains(out, want) {
			t.Fatalf("missing %q in out=%q stderr=%q", want, out, stderr)
		}
	}
	if got := strings.Count(stderr, "repeating the same text"); got != 0 {
		t.Fatalf("second wait warned %d times, want 0: stderr=%q", got, stderr)
	}
	f.assertNoHerdr(t)
}
