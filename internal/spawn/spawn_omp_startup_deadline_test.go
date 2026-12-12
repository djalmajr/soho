package spawn

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/djalmajr/soho/internal/platform"
	"github.com/djalmajr/soho/internal/transport"
)

// ompDeadlineLegacy fakes only the agent get the startup observer issues;
// any other legacy call falls through to the nil embedded interface and
// fails the test instead of silently succeeding.
type ompDeadlineLegacy struct {
	transport.LegacyTransport
	agent func(ctx context.Context, call transport.Call) transport.Reply[string]
}

func (f ompDeadlineLegacy) AgentGetRaw(ctx context.Context, _ transport.Target, call transport.Call) transport.Reply[string] {
	return f.agent(ctx, call)
}

// ompDeadlineRuntime fakes only the screen read the startup observer issues.
type ompDeadlineRuntime struct {
	transport.Transport
	read func(ctx context.Context, call transport.Call) transport.Reply[string]
}

func (f ompDeadlineRuntime) Read(ctx context.Context, _ transport.Target, _ transport.Read, call transport.Call) transport.Reply[string] {
	return f.read(ctx, call)
}

func ompDeadlineOptions() spawnOptions {
	launch := ompStartupAgent{
		Name:     "worker",
		Pane:     "w1:p2",
		Kind:     "omp",
		Terminal: "term_omp_start",
		Session:  ompAgentSession{Kind: "path", Source: "herdr:omp", Value: "omp-session-start"},
	}
	return spawnOptions{name: "worker", pane: "w1:p2", ompLaunch: &launch}
}

func ompDeadlineServices(legacy ompDeadlineLegacy, runtime ompDeadlineRuntime) transport.Services {
	return transport.Services{Runtime: runtime, Legacy: legacy}
}

// ompDeadlineObserve runs observeOMPStart in-process, capturing the refusal
// it dies with and keeping its friction output out of the test log.
func ompDeadlineObserve(t *testing.T, svc transport.Services, deadline time.Time) (code int, message string) {
	t.Helper()
	oldOut, oldErr := platform.Stdout, platform.Stderr
	var out, stderr strings.Builder
	platform.Stdout, platform.Stderr = &out, &stderr
	defer func() { platform.Stdout, platform.Stderr = oldOut, oldErr }()
	return configuredExit(func() {
		observeOMPStart(ompDeadlineOptions(), svc, deadline)
	})
}

// TestOMPStartupFailedAgentReadAtDeadlineExpires is the deterministic form
// of the truncated legacy timeout: the fake read fails only when the call
// timeout — the fractional remainder before the deadline — ends, so the
// context deadline has passed by the time the failure is observed. The
// refusal must be the startup-window expiry, not "could not be observed".
func TestOMPStartupFailedAgentReadAtDeadlineExpires(t *testing.T) {
	var sawTimeout time.Duration
	legacy := ompDeadlineLegacy{agent: func(ctx context.Context, call transport.Call) transport.Reply[string] {
		sawTimeout = call.Timeout
		<-ctx.Done()
		return transport.Reply[string]{Err: &transport.Failure{Kind: transport.FailureCommand, Message: "killed at call timeout"}}
	}}
	svc := ompDeadlineServices(legacy, ompDeadlineRuntime{})
	// Room for setup on a loaded or race-instrumented runner: the test only
	// needs a positive remainder before the deadline, not a specific value.
	deadline := time.Now().Add(50*time.Millisecond + 400*time.Microsecond)
	code, message := ompDeadlineObserve(t, svc, deadline)
	if sawTimeout <= 0 || sawTimeout > 50*time.Millisecond+400*time.Microsecond {
		t.Fatalf("fake read did not receive a remainder before the deadline: call timeout=%v", sawTimeout)
	}
	if code != 4 || !strings.Contains(message, "the startup window expired") || strings.Contains(message, "could not be observed") {
		t.Fatalf("exit=%d refusal=%q want startup-window-expired, not could-not-be-observed", code, message)
	}
}

// TestOMPStartupFailedAgentReadBeforeDeadlineUnverified is the control: a
// read that fails while the deadline is still far away keeps the honest
// "could not be observed" refusal.
func TestOMPStartupFailedAgentReadBeforeDeadlineUnverified(t *testing.T) {
	legacy := ompDeadlineLegacy{agent: func(context.Context, transport.Call) transport.Reply[string] {
		return transport.Reply[string]{Err: &transport.Failure{Kind: transport.FailureCommand, Message: "agent_not_found"}}
	}}
	svc := ompDeadlineServices(legacy, ompDeadlineRuntime{})
	code, message := ompDeadlineObserve(t, svc, time.Now().Add(5*time.Second))
	if code != 4 || !strings.Contains(message, "the launched agent could not be observed") || strings.Contains(message, "startup window expired") {
		t.Fatalf("exit=%d refusal=%q want could-not-be-observed", code, message)
	}
}

// TestOMPStartupFailedScreenReadAtDeadlineExpires covers the screen-read
// twin of the agent-read rule: the first agent read succeeds, then the
// screen read fails only when the context deadline passes.
func TestOMPStartupFailedScreenReadAtDeadlineExpires(t *testing.T) {
	record := ompStartupRecord("w1:p2", "term_omp_start", "omp-session-start")
	legacy := ompDeadlineLegacy{agent: func(context.Context, transport.Call) transport.Reply[string] {
		return transport.Reply[string]{Value: record, Valid: true}
	}}
	runtime := ompDeadlineRuntime{read: func(ctx context.Context, call transport.Call) transport.Reply[string] {
		<-ctx.Done()
		return transport.Reply[string]{Err: &transport.Failure{Kind: transport.FailureCommand, Message: "killed at call timeout"}}
	}}
	svc := ompDeadlineServices(legacy, runtime)
	code, message := ompDeadlineObserve(t, svc, time.Now().Add(2400*time.Microsecond))
	if code != 4 || !strings.Contains(message, "the startup window expired") || strings.Contains(message, "visible screen could not be verified") {
		t.Fatalf("exit=%d refusal=%q want startup-window-expired, not screen-unverified", code, message)
	}
}
