package herdr

import (
	"context"
	"strings"
	"testing"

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
