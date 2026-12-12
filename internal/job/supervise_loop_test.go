package job

import (
	"strings"
	"testing"
)

// E3 (SOH-683 follow-up): a looping job orchestrator belongs to the
// gone family like settled-no-report — three looping reads fail the job
// through the same streak, and no tick falls to frictionUnknown.
func TestSuperviseLoopingOrchestratorFailsLikeSettledNoReport(t *testing.T) {
	var friction []string
	store, _, _, team, _, sup := failBlockedSetup(t, &friction)
	// working reads, then three looping reads: the gone-family streak
	// (the same shape the settled-no-report script drives to ExitFailed).
	team.statusScript = []fakeStatus{
		{State: "working"}, {State: "working"},
		{State: "looping"}, {State: "looping"}, {State: "looping"},
	}
	exit, err := sup.Run()
	if err != nil {
		t.Fatalf("Run: %v", err)
	}
	if exit != ExitFailed {
		t.Fatalf("exit = %d, want %d (looping must fail like settled-no-report)", exit, ExitFailed)
	}
	st := supState(t, store)
	if st.Status != StatusFailed {
		t.Fatalf("status = %s, want failed", st.Status)
	}
	for _, msg := range friction {
		if strings.Contains(msg, "unknown state 'looping'") {
			t.Fatalf("looping fell to frictionUnknown: %q", msg)
		}
	}
}
