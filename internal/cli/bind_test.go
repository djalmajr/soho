package cli

import "testing"

// F1 (SOH-509 review): pressure derives nothing from the inherited terminal
// id, so the background-job identity gate must skip it like inventory does.
// Before pressure joined knownCommands it fell into the unknown-command
// skip; registering it flipped --json to gated.
func TestBackgroundBindPressureGateModes(t *testing.T) {
	if got := backgroundGateMode([]string{"pressure", "--json"}); got != bgSkip {
		t.Fatalf("backgroundGateMode(pressure --json) = %d, want bgSkip (%d)", got, bgSkip)
	}
	if got := backgroundGateMode([]string{"pressure"}); got != bgSkip {
		t.Fatalf("backgroundGateMode(pressure) = %d, want bgSkip (%d)", got, bgSkip)
	}
	// Controls: inventory is the established skip beside pressure; a
	// terminal-bound command stays gated.
	if got := backgroundGateMode([]string{"inventory", "--json"}); got != bgSkip {
		t.Fatalf("control inventory = %d, want bgSkip (%d)", got, bgSkip)
	}
	if got := backgroundGateMode([]string{"status"}); got != bgGated {
		t.Fatalf("control status = %d, want bgGated (%d)", got, bgGated)
	}
}

// The unbound background job from the review trigger: CLAUDE_JOB_DIR set,
// inherited HC_TERMINAL_ID, transport=hc, default caller_check=refuse, and
// no binding. Without the skip the gate dies exit 2 before dispatch and no
// JSON is printed.
func TestBackgroundBindPressureRunsWithoutBinding(t *testing.T) {
	f, bin := newBgFixture(t)
	calls := pressureFixture(t, pressureSources(), "linux")
	// pressureRun is env-driven; use the fixture runner so the gate sees
	// the background-job environment.
	code, out, errOut := f.run(t, "pressure", "--json")
	if code != 0 || errOut != "" {
		t.Fatalf("exit=%d out=%q stderr=%q, want the snapshot with no gate refusal", code, out, errOut)
	}
	doc := pressureDoc(t, out)
	pressureFixtureTime(t, doc)
	if got := pressureNumber(t, doc, "memory", "total_bytes"); got != 16384000*1024 {
		t.Fatalf("memory.total_bytes=%v", got)
	}
	if *calls != 1 {
		t.Fatalf("collect calls=%d, want 1", *calls)
	}
	onlyInherited(t, bin)
}

// Misuse as an unbound background job answers with the pressure usage
// line, not the background-job refusal.
func TestBackgroundBindPressureMisuseWithoutBinding(t *testing.T) {
	f, _ := newBgFixture(t)
	calls := pressureFixture(t, pressureSources(), "linux")
	code, out, errOut := f.run(t, "pressure")
	if code != 2 || out != "" || errOut != "soho: usage: soho pressure --json\n" {
		t.Fatalf("exit=%d out=%q stderr=%q, want usage exit 2", code, out, errOut)
	}
	if *calls != 0 {
		t.Fatalf("misuse called collect %d times", *calls)
	}
}
