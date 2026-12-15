package core

// SOH-224 (E2/E6): the native other-terminal refusal shape in the gate,
// and the legacy shared-Codex line unchanged.

import (
	"strings"
	"testing"

	"github.com/djalmajr/soho/internal/herdr"
)

func TestCallerGateLineNativeOtherTerminal(t *testing.T) {
	res := herdr.CallerCheck{
		State:    herdr.CallerMismatch,
		Pane:     "t1",
		ShellPID: 4242,
		Reason:   nativeOtherTerminalReason,
		ShownIn:  "t2",
	}
	want := "HC_TERMINAL_ID='t1' claims this process runs in it, but its process tree reaches terminal 't2'; the id was inherited from another process, such as a forked session. "
	if got := callerGateLine(res); got != want {
		t.Fatalf("callerGateLine=%q, want %q", got, want)
	}
}

func TestCallerGateLineLegacySharedCodexUnchanged(t *testing.T) {
	// E6 control: the legacy shared-Codex description is untouched.
	res := herdr.CallerCheck{
		State:        herdr.CallerMismatch,
		Pane:         "w1:p9",
		ShellPID:     4000,
		Reason:       herdr.CallerReasonSharedCodexExecutor,
		CodexSession: "66bf36b5-9b48-4b58-88a3-5da128ff288b",
		ShownIn:      "w2:p8",
	}
	got := callerGateLine(res)
	if !strings.HasPrefix(got, "HERDR_PANE_ID='w1:p9' cannot identify this Codex executor:") ||
		!strings.Contains(got, "shown in pane 'w2:p8'") {
		t.Fatalf("callerGateLine=%q, want the legacy shared-Codex text", got)
	}
}
