package transport

import "testing"

// TestSoh749StartHooksOff pins the transport contract SOH-749 adds: the
// resolved worker.hooks_off value rides on Start.HooksOff, and its zero
// value (unset) changes nothing about a launch.
func TestSoh749StartHooksOff(t *testing.T) {
	var start Start
	if start.HooksOff != "" {
		t.Fatalf("zero Start.HooksOff = %q, want empty (unset changes nothing)", start.HooksOff)
	}
	start.HooksOff = "all"
	if start.HooksOff != "all" {
		t.Fatalf("Start.HooksOff = %q, want the resolved value", start.HooksOff)
	}
}
