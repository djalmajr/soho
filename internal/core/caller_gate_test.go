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

// TestCallerGateLineNativeMissesDeclared is F1: the generic native
// misses-declared reason renders HC_TERMINAL_ID text, never the legacy
// HERDR_PANE_ID line.
func TestCallerGateLineNativeMissesDeclared(t *testing.T) {
	res := herdr.CallerCheck{State: herdr.CallerMismatch, Pane: "t1", ShellPID: 4242, Reason: nativeMissesDeclaredReason}
	want := "HC_TERMINAL_ID='t1' is a live terminal but this process does not run in it (its process tree does not reach the terminal's process 4242); the id was inherited from another process, such as a forked session. "
	if got := callerGateLine(res); got != want {
		t.Fatalf("callerGateLine=%q, want %q", got, want)
	}
	if !IsNativeCallerReason(res.Reason) {
		t.Fatalf("IsNativeCallerReason(%q)=false, want true", res.Reason)
	}
}

// TestCallerGateLineNativeReusedPID is F1: the reused-pid reason says the
// tree did reach the pid, with a different start time.
func TestCallerGateLineNativeReusedPID(t *testing.T) {
	res := herdr.CallerCheck{State: herdr.CallerMismatch, Pane: "t1", ShellPID: 4242, Reason: nativeReusedPIDReason}
	want := "HC_TERMINAL_ID='t1' is a live terminal but this process does not run in it (its process tree reaches the terminal's pid 4242 with a different start time, so the pid was reused); the id was inherited from another process, such as a forked session. "
	if got := callerGateLine(res); got != want {
		t.Fatalf("callerGateLine=%q, want %q", got, want)
	}
	if !IsNativeCallerReason(res.Reason) || IsNativeCallerReason(herdr.CallerReasonSharedCodexExecutor) {
		t.Fatalf("IsNativeCallerReason misclassifies the reused or shared-codex reason")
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
