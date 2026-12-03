package hcbackend

import (
	"context"
	"strings"
	"testing"

	"github.com/djalmajr/soho/internal/testutil/fakecli"
	"github.com/djalmajr/soho/internal/transport"
)

// GitHub #62: managed OMP 19.1.1 reaches reported idle while the first-use
// setup wizard (provider sign-in, "Setup step 1 of 6") still owns the
// screen, and the first dispatch cannot proceed from that frame. The start
// now holds the qualified ordinary success until one visible read proves
// there is no first-use wizard: the waiting wizard is the blocked failure
// (the terminal stays open and spawn finalizes the blocked start), clipped
// or unavailable wizard evidence keeps polling under the readiness
// deadline, and the live editor — above wizard history or not — keeps the
// ordinary ready reply.

// ompFirstUseWizardScreen is the retained macOS OMP 19.1.1 first-use frame
// as the visible read of a managed worker returns it: the artwork, the
// brand line, the step line, the question, the provider picker and the
// setup footer as the last visible content.
const ompFirstUseWizardScreen = `
                      ████████████
                         ██  ██
                         ██  ██
                         ▒▒  ██
                             ██
                           omp
                    Setup step 1 of 6

    Sign in to your providers
    Sign in to one or more providers. Press ⎋ when you'r…

    ╭─ Select provider to login ────────────────────╮
    │ ❯ Anthropic (Claude Pro/Max)                │ │
    │   GitHub Copilot                            │ │
    ╰───────────────────────────────────────────────╯

     ↑/↓ select · ⏎ confirm · ⎋ skip · ⌃C exit setup
`

// ompFirstUseClippedScreen is a read clipped to the wizard's step and
// question lines: first-use evidence that is not a complete frame and
// proves neither the wizard's answer affordance nor the editor.
const ompFirstUseClippedScreen = "\n omp\nSetup step 1 of 6\nSign in to your providers\n"

// managedOMPGet answers every readiness poll with the qualified record;
// the screen read in front of each poll decides the outcome.
func managedOMPGet() fakecli.Rule {
	return fakecli.Rule{Argv: []string{"get", "t7", "--json"}, Stdout: managedOMPReadyRecord()}
}

// TestStartManagedOMPFirstUseWizardIsBlocked: the exact qualified record
// whose screen still shows the waiting first-use wizard never reports
// ready. The start answers with the blocked failure carrying the created
// address (the terminal stays; spawn registers the blocked worker), and
// the message names the wizard and the operator's recovery in the
// terminal. This is the false-ready contradiction of the original report:
// against a build without the first-use gate the start returns ready here.
func TestStartManagedOMPFirstUseWizardIsBlocked(t *testing.T) {
	env, conn, calls := startEnv(t, []fakecli.Rule{
		managedOMPGet(),
		managedOMPRead(`{"text":`+quoteJSON(ompFirstUseWizardScreen)+`,"complete":true,"how":"screen"}`, 0),
	})
	b := newBackend(env, conn)
	rep := b.Start(context.Background(), managedOMPStart(t), transport.Call{})
	if rep.Err == nil || rep.Err.Kind != transport.FailureBlocked {
		t.Fatalf("rep: %+v want the blocked failure while the first-use wizard shows", rep)
	}
	if rep.Value != "t7" || rep.Valid {
		t.Fatalf("the blocked failure must carry the created address for the managed finalize path: %+v", rep)
	}
	if !strings.Contains(rep.Err.Message, "first-use setup wizard") || !strings.Contains(rep.Err.Message, "Escape") {
		t.Fatalf("rep.Err = %+v, want the wizard named with the operator recovery", rep.Err)
	}
	reads := 0
	for _, c := range calls() {
		if len(c.Argv) >= 2 && c.Argv[0] == "read" && c.Argv[1] == "t7" {
			reads++
		}
	}
	if reads == 0 {
		t.Fatal("the first-use gate never read the created terminal's screen")
	}
}

// TestStartManagedOMPFirstUseClippedScreenHoldsUntilEditor: a clipped read
// of the wizard frame is inconclusive, not permission to register a ready
// worker. The gate re-checks on the ordinary poll, so the editor drawing
// after the clip still decides ready inside the same window.
func TestStartManagedOMPFirstUseClippedScreenHoldsUntilEditor(t *testing.T) {
	env, conn, calls := startEnv(t, []fakecli.Rule{
		managedOMPGet(),
		managedOMPRead(`{"text":`+quoteJSON(ompFirstUseClippedScreen)+`,"complete":true,"how":"screen"}`, 1),
		managedOMPRead(managedOMPEditorRead, 0),
	})
	b := newBackend(env, conn)
	rep := b.Start(context.Background(), managedOMPStart(t), transport.Call{})
	if rep.Err != nil || !rep.Valid || rep.Value != "t7" {
		t.Fatalf("rep: %+v want ready after the editor drew", rep)
	}
	reads := 0
	for _, c := range calls() {
		if len(c.Argv) >= 2 && c.Argv[0] == "read" && c.Argv[1] == "t7" {
			reads++
		}
	}
	if reads < 2 {
		t.Fatalf("reads=%d, want the clipped screen and the editor observed", reads)
	}
}

// TestStartManagedOMPFirstUseClippedScreenNeverReady: a wizard clip that
// never resolves past the step lines is never treated as the editor. No
// ready reply is issued on partial first-use evidence and the existing
// startup-timeout failure answers within the deadline already running.
func TestStartManagedOMPFirstUseClippedScreenNeverReady(t *testing.T) {
	env, conn, _ := startEnv(t, []fakecli.Rule{
		managedOMPGet(),
		managedOMPRead(`{"text":`+quoteJSON(ompFirstUseClippedScreen)+`,"complete":true,"how":"screen"}`, 0),
	})
	b := newBackend(env, conn)
	rep := b.Start(context.Background(), managedOMPStart(t), transport.Call{})
	if rep.Err == nil || rep.Valid {
		t.Fatalf("start reported ready on a clipped wizard frame: %+v", rep)
	}
	if rep.Value != "t7" {
		t.Fatalf("the timeout failure must carry the address for cleanup: %+v", rep)
	}
	if rep.Err.Kind != transport.FailureCommand || !strings.Contains(rep.Err.Message, "still not ready") {
		t.Fatalf("rep.Err = %+v, want the startup-timeout failure", rep.Err)
	}
}

// TestStartManagedOMPFirstUseFailedReadNeverReady: a refused visible read
// on an otherwise qualified record is unverified, not observed. The start
// keeps polling and the deadline decides; a failed read never authorizes
// the first dispatch.
func TestStartManagedOMPFirstUseFailedReadNeverReady(t *testing.T) {
	env, conn, _ := startEnv(t, []fakecli.Rule{
		managedOMPGet(),
		{Argv: []string{"read", "t7"}, ArgvPrefix: true, Code: 1, Stderr: "terminal is not readable"},
	})
	b := newBackend(env, conn)
	rep := b.Start(context.Background(), managedOMPStart(t), transport.Call{})
	if rep.Err == nil || rep.Valid {
		t.Fatalf("start reported ready without any screen proof: %+v", rep)
	}
	if rep.Err.Kind != transport.FailureCommand || !strings.Contains(rep.Err.Message, "still not ready") {
		t.Fatalf("rep.Err = %+v, want the startup-timeout failure", rep.Err)
	}
}

// TestStartManagedOMPFirstUseBlankReadNeverReady: a read the transport
// reported as valid but whose text is absent is not an affirmative frame
// (the hc read record's Valid flag says a record arrived, not that the
// screen has content). The gate holds on it like on a failed read, and
// the deadline decides; a blank frame never authorizes the first dispatch.
func TestStartManagedOMPFirstUseBlankReadNeverReady(t *testing.T) {
	env, conn, _ := startEnv(t, []fakecli.Rule{
		managedOMPGet(),
		managedOMPRead(`{"text":"","complete":true,"how":"screen"}`, 0),
	})
	b := newBackend(env, conn)
	rep := b.Start(context.Background(), managedOMPStart(t), transport.Call{})
	if rep.Err == nil || rep.Valid {
		t.Fatalf("start reported ready on a blank visible reply: %+v", rep)
	}
	if rep.Err.Kind != transport.FailureCommand || !strings.Contains(rep.Err.Message, "still not ready") {
		t.Fatalf("rep.Err = %+v, want the startup-timeout failure", rep.Err)
	}
}

// TestStartManagedOMPFirstUseKeepsBlockedPriority: the gate applies to the
// ordinary success only. A blocked managed record keeps the blocked failure
// decided on the record alone, with no screen read spent on it.
func TestStartManagedOMPFirstUseKeepsBlockedPriority(t *testing.T) {
	blocked := `{"address":"t7","name":"w7","state":"live","reported":true,"labels":{"soho.session":"sX","soho.launch_profile":"omp-native-managed-v1"},"status":{"state":"blocked","app":"omp"},"pid":54449}`
	env, conn, calls := startEnv(t, []fakecli.Rule{{Argv: []string{"get", "t7", "--json"}, Call: 1, Stdout: blocked}})
	b := newBackend(env, conn)
	rep := b.Start(context.Background(), managedOMPStart(t), transport.Call{})
	if rep.Err == nil || rep.Err.Kind != transport.FailureBlocked {
		t.Fatalf("rep: %+v want the blocked failure", rep)
	}
	for _, c := range calls() {
		if len(c.Argv) >= 1 && c.Argv[0] == "read" {
			t.Fatalf("a screen read was spent for the blocked record: %#v", c.Argv)
		}
	}
}

// TestStartManagedOMPFirstUseProtocolPriority: a record that does not
// qualify under the managed metadata is still the fixed protocol mismatch,
// decided without spending a screen read on it.
func TestStartManagedOMPFirstUseProtocolPriority(t *testing.T) {
	foreign := `{"address":"t7","name":"w7","state":"live","reported":true,"labels":{"soho.session":"sX","soho.launch_profile":"omp-native-managed-v1"},"status":{"state":"idle","app":"codex"},"pid":54449}`
	env, conn, calls := startEnv(t, []fakecli.Rule{{Argv: []string{"get", "t7", "--json"}, Call: 1, Stdout: foreign}})
	b := newBackend(env, conn)
	rep := b.Start(context.Background(), managedOMPStart(t), transport.Call{})
	if rep.Err == nil || rep.Err.Kind != transport.FailureProtocol ||
		rep.Err.Message != "native managed OMP readiness metadata mismatch" {
		t.Fatalf("rep: %+v", rep)
	}
	for _, c := range calls() {
		if len(c.Argv) >= 1 && c.Argv[0] == "read" {
			t.Fatalf("a screen read was spent for the unqualified record: %#v", c.Argv)
		}
	}
}
