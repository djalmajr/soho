package herdr

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/djalmajr/soho/internal/platform"
)

// TestSoh760CancelledPromptFakeRunnerReportsCancellation drives
// AgentPrompt with a fake runner result shaped like the Windows
// runner's cancelled outcome (TimedOut=false, killed by signal; see
// internal/platform/process_windows.go) while the call context is
// cancelled during the run. AgentPrompt must still report the
// cancellation, as the Unix path does through TimedOut (SOH-760).
func TestSoh760CancelledPromptFakeRunnerReportsCancellation(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	ran := false
	runner := agentPromptRunner
	agentPromptRunner = func(exe string, args []string, opts platform.RunOptions) platform.RunResult {
		ran = true
		if exe != "herdr" || len(args) != 4 || args[0] != "agent" || args[1] != "prompt" || args[2] != "a" || args[3] != "hello" {
			t.Errorf("runner called with exe=%q args=%v, want herdr agent prompt …", exe, args)
		}
		cancel()
		return platform.RunResult{Signal: "SIGTERM"}
	}
	t.Cleanup(func() { agentPromptRunner = runner })

	raw := AgentPrompt("a", "hello", platform.Env{}, ctx)
	if !ran {
		t.Fatal("fake runner was never called")
	}
	if raw.Ok {
		t.Fatalf("cancelled prompt = %#v, want failure", raw)
	}
	if !strings.Contains(raw.Raw, "cancelled") || strings.Contains(raw.Raw, "timed out") || strings.Contains(raw.Raw, "30s") {
		t.Fatalf("cancelled prompt raw=%q, want a cancellation message without the 30s timeout claim", raw.Raw)
	}
}

// TestSoh760AgentPromptContextExpiryVariants pins each branch of the
// context-expiry clause in AgentPrompt (review F1/F2, SOH-760):
//
//   - success_keeps_output_after_cancel: Status=0 and the context is
//     cancelled during the run; the success and its output survive.
//   - success_with_kill_evidence_keeps_output_after_cancel: the same
//     success plus a signal, so the kill-evidence conjunct alone would
//     take the failure path; this subtest is the one that pins the
//     !ok(r) guard itself (mutant M2 removes it).
//   - genuine_failure_keeps_own_output_after_cancel: Status=1 with its
//     own output and the context expiring afterwards; AgentPrompt
//     must keep "boom-failure", not replace it with a cancellation
//     claim (F2; removing the kill-evidence conjunct fails it).
//   - cancelled_empty_result_reports_cancellation and
//     cancelled_not_found_reports_cancellation: a stopped child with
//     no status of its own (empty result, or NotFound) and a cancelled
//     context report the cancellation.
//   - deadline_sigterm_reports_timeout: TimedOut=false, the deadline
//     expires during the run, and the result carries Signal="SIGTERM"
//     with no status; the timeout message is reported, neither a
//     cancellation nor an empty raw (mutant M4, restricting the
//     clause to context.Canceled, fails it).
func TestSoh760AgentPromptContextExpiryVariants(t *testing.T) {
	zero, one := 0, 1
	tests := []struct {
		name            string
		result          platform.RunResult
		deadline        bool
		wantOk          bool
		wantRaw         string
		wantContains    string
		wantNotContains string
	}{
		{name: "success_keeps_output_after_cancel", result: platform.RunResult{Status: &zero, Stdout: "ok\n"}, wantOk: true, wantRaw: "ok"},
		{name: "success_with_kill_evidence_keeps_output_after_cancel", result: platform.RunResult{Status: &zero, Signal: "SIGTERM", Stdout: "ok\n"}, wantOk: true, wantRaw: "ok"},
		{name: "genuine_failure_keeps_own_output_after_cancel", result: platform.RunResult{Status: &one, Stdout: "boom-failure\n"}, wantOk: false, wantRaw: "boom-failure"},
		{name: "cancelled_empty_result_reports_cancellation", result: platform.RunResult{}, wantOk: false, wantContains: "cancelled", wantNotContains: "timed out"},
		{name: "cancelled_not_found_reports_cancellation", result: platform.RunResult{NotFound: true}, wantOk: false, wantContains: "cancelled", wantNotContains: "timed out"},
		{name: "deadline_sigterm_reports_timeout", result: platform.RunResult{Signal: "SIGTERM"}, deadline: true, wantOk: false, wantContains: "timed out after", wantNotContains: "cancelled"},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			var ctx context.Context
			var cancel context.CancelFunc
			if tc.deadline {
				ctx, cancel = context.WithTimeout(context.Background(), 20*time.Millisecond)
			} else {
				ctx, cancel = context.WithCancel(context.Background())
			}
			defer cancel()
			runner := agentPromptRunner
			agentPromptRunner = func(exe string, args []string, opts platform.RunOptions) platform.RunResult {
				if tc.deadline {
					time.Sleep(60 * time.Millisecond)
				} else {
					cancel()
				}
				return tc.result
			}
			t.Cleanup(func() { agentPromptRunner = runner })

			raw := AgentPrompt("a", "hello", platform.Env{}, ctx)
			if raw.Ok != tc.wantOk {
				t.Fatalf("prompt = %#v, want Ok=%v", raw, tc.wantOk)
			}
			if tc.wantRaw != "" && raw.Raw != tc.wantRaw {
				t.Fatalf("prompt raw=%q, want %q", raw.Raw, tc.wantRaw)
			}
			if tc.wantContains != "" && !strings.Contains(raw.Raw, tc.wantContains) {
				t.Fatalf("prompt raw=%q, want it to contain %q", raw.Raw, tc.wantContains)
			}
			if tc.wantNotContains != "" && strings.Contains(raw.Raw, tc.wantNotContains) {
				t.Fatalf("prompt raw=%q, want it not to contain %q", raw.Raw, tc.wantNotContains)
			}
		})
	}
}
