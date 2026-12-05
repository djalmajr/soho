package hcbackend

import (
	"context"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/djalmajr/soho/internal/platform"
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

// ompFirstUseSplashScreen is the captured macOS startup animation frame of
// the same managed worker: the splash art, the OMP logo and the one-sided
// shaded "press ⏎ to skip" footer, before the wizard draws. Committed as
// the startup package's testdata so the gate and the classifier replay the
// exact captured bytes.
func ompFirstUseSplashScreen(t *testing.T) string {
	t.Helper()
	input, err := os.ReadFile("../startup/testdata/omp-splash-gate.txt")
	if err != nil {
		t.Fatalf("read the captured splash frame: %v", err)
	}
	return string(input)
}

// TestStartManagedOMPFirstUseSplashHoldsThenWizardBlocks: the captured
// startup animation is not ordinary output. The gate holds ready on it, so
// the same start observes the wizard when it draws and answers with the
// blocked failure instead of the premature ready of the original report.
func TestStartManagedOMPFirstUseSplashHoldsThenWizardBlocks(t *testing.T) {
	splash := `{"text":` + quoteJSON(ompFirstUseSplashScreen(t)) + `,"complete":true,"how":"screen"}`
	env, conn, calls := startEnv(t, []fakecli.Rule{
		managedOMPGet(),
		managedOMPRead(splash, 1),
		managedOMPRead(`{"text":`+quoteJSON(ompFirstUseWizardScreen)+`,"complete":true,"how":"screen"}`, 0),
	})
	b := newBackend(env, conn)
	rep := b.Start(context.Background(), managedOMPStart(t), transport.Call{})
	if rep.Err == nil || rep.Err.Kind != transport.FailureBlocked || rep.Value != "t7" {
		t.Fatalf("rep: %+v want the blocked failure after the splash held and the wizard drew", rep)
	}
	if !strings.Contains(rep.Err.Message, "first-use setup wizard") {
		t.Fatalf("rep.Err = %+v, want the wizard named", rep.Err)
	}
	reads := 0
	for _, c := range calls() {
		if len(c.Argv) >= 2 && c.Argv[0] == "read" && c.Argv[1] == "t7" {
			reads++
		}
	}
	if reads < 2 {
		t.Fatalf("reads=%d, want the splash held and the wizard observed", reads)
	}
}

// TestStartManagedOMPFirstUseSplashHoldsUntilEditor: the animation resolves
// to the settled editor (the operator skipped setup on the real machine).
// The hold is not a stall: the editor inside the same readiness window
// still answers ready, with the animation frame proven not to have been
// accepted as the editor.
func TestStartManagedOMPFirstUseSplashHoldsUntilEditor(t *testing.T) {
	splash := `{"text":` + quoteJSON(ompFirstUseSplashScreen(t)) + `,"complete":true,"how":"screen"}`
	env, conn, calls := startEnv(t, []fakecli.Rule{
		managedOMPGet(),
		managedOMPRead(splash, 1),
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
		t.Fatalf("reads=%d, want the splash held before the editor verified", reads)
	}
}

// TestStartManagedOMPFirstUseSplashNeverReady: a frame that stays the
// startup animation past the deadline is never a ready worker; the gate
// keeps polling and the existing startup-timeout failure decides.
func TestStartManagedOMPFirstUseSplashNeverReady(t *testing.T) {
	splash := `{"text":` + quoteJSON(ompFirstUseSplashScreen(t)) + `,"complete":true,"how":"screen"}`
	env, conn, _ := startEnv(t, []fakecli.Rule{
		managedOMPGet(),
		managedOMPRead(splash, 0),
	})
	b := newBackend(env, conn)
	rep := b.Start(context.Background(), managedOMPStart(t), transport.Call{})
	if rep.Err == nil || rep.Valid {
		t.Fatalf("start reported ready on the startup animation: %+v", rep)
	}
	if rep.Err.Kind != transport.FailureCommand || !strings.Contains(rep.Err.Message, "still not ready") {
		t.Fatalf("rep.Err = %+v, want the startup-timeout failure", rep.Err)
	}
}

// TestStartManagedOMPFirstUsePartialLogoNeverReady: the captured variant
// where the logo was still rendering (sparkles inside the column spacing,
// right-shaded skip footer) is the same animation, not ordinary output.
// The gate holds ready on it; a frame that never resolves past it is never
// a ready worker.
func TestStartManagedOMPFirstUsePartialLogoNeverReady(t *testing.T) {
	input, err := os.ReadFile("../startup/testdata/omp-splash-variant.txt")
	if err != nil {
		t.Fatalf("read the captured partial-logo frame: %v", err)
	}
	variant := `{"text":` + quoteJSON(string(input)) + `,"complete":true,"how":"screen"}`
	env, conn, _ := startEnv(t, []fakecli.Rule{
		managedOMPGet(),
		managedOMPRead(variant, 0),
	})
	b := newBackend(env, conn)
	rep := b.Start(context.Background(), managedOMPStart(t), transport.Call{})
	if rep.Err == nil || rep.Valid {
		t.Fatalf("start reported ready on the partially rendered logo: %+v", rep)
	}
	if rep.Err.Kind != transport.FailureCommand || !strings.Contains(rep.Err.Message, "still not ready") {
		t.Fatalf("rep.Err = %+v, want the startup-timeout failure", rep.Err)
	}
}

// TestStartManagedOMPFirstUsePlainArtNeverReady: the captured frame of the
// retry snapshot — legitimate artwork fragments with no complete logo and
// the skip hint shaded on both sides (dark shade immediately beside the
// text) — is the same startup animation for the managed gate. It holds
// ready; a frame that never resolves is never a ready worker.
func TestStartManagedOMPFirstUsePlainArtNeverReady(t *testing.T) {
	input, err := os.ReadFile("../startup/testdata/omp-splash-plainart.txt")
	if err != nil {
		t.Fatalf("read the captured plain-artwork frame: %v", err)
	}
	frame := `{"text":` + quoteJSON(string(input)) + `,"complete":true,"how":"screen"}`
	env, conn, _ := startEnv(t, []fakecli.Rule{
		managedOMPGet(),
		managedOMPRead(frame, 0),
	})
	b := newBackend(env, conn)
	rep := b.Start(context.Background(), managedOMPStart(t), transport.Call{})
	if rep.Err == nil || rep.Valid {
		t.Fatalf("start reported ready on pure startup artwork: %+v", rep)
	}
	if rep.Err.Kind != transport.FailureCommand || !strings.Contains(rep.Err.Message, "still not ready") {
		t.Fatalf("rep.Err = %+v, want the startup-timeout failure", rep.Err)
	}
}

// ompCapturedFrameRead answers the first-use gate's visible read with a
// captured frame from the startup package's testdata.
func ompCapturedFrameRead(t *testing.T, name string, call int) fakecli.Rule {
	t.Helper()
	input, err := os.ReadFile("../startup/testdata/" + name)
	if err != nil {
		t.Fatalf("read the captured frame %s: %v", name, err)
	}
	return managedOMPRead(`{"text":`+quoteJSON(string(input))+`,"complete":true,"how":"screen"}`, call)
}

// TestStartManagedOMPFirstUseSetupSavedHoldsUntilEditor is the fresh-start
// admission edge of GitHub #62 review F1: the captured frame the real
// receipt holds right after the operator's last Escape — artwork with a
// "Setup saved" toast, the editor not drawn yet — classifies as ordinary
// output, and a fresh managed start that sampled it must NOT report ready:
// a qualified record with that first frame keeps polling, and only the
// genuine editor (here the captured hint-free frame, so the admission
// never leans on the optional effort hint) completes the start inside the
// same readiness window.
func TestStartManagedOMPFirstUseSetupSavedHoldsUntilEditor(t *testing.T) {
	env, conn, calls := startEnv(t, []fakecli.Rule{
		managedOMPGet(),
		ompCapturedFrameRead(t, "omp-setupsaved.txt", 1),
		ompCapturedFrameRead(t, "omp-editor-nohint.txt", 0),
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
		t.Fatalf("reads=%d, want the setup-saved frame held before the editor verified", reads)
	}
}

// TestStartManagedOMPFirstUseSetupSavedNeverReady is the control that
// never draws an editor: the setup-saved transition frame answering every
// visible read is never a ready worker on a fresh start, and the existing
// startup-timeout failure answers within the deadline already running.
func TestStartManagedOMPFirstUseSetupSavedNeverReady(t *testing.T) {
	env, conn, _ := startEnv(t, []fakecli.Rule{
		managedOMPGet(),
		ompCapturedFrameRead(t, "omp-setupsaved.txt", 0),
	})
	b := newBackend(env, conn)
	rep := b.Start(context.Background(), managedOMPStart(t), transport.Call{})
	if rep.Err == nil || rep.Valid {
		t.Fatalf("start reported ready on the pre-editor setup-saved frame: %+v", rep)
	}
	if rep.Err.Kind != transport.FailureCommand || !strings.Contains(rep.Err.Message, "still not ready") {
		t.Fatalf("rep.Err = %+v, want the startup-timeout failure", rep.Err)
	}
	if !strings.Contains(rep.Err.Message, "composer-unproven") {
		t.Fatalf("rep.Err = %+v, want the last failure to name the missing composer evidence", rep.Err)
	}
}

// The GitHub #574 pair below pins the fix for the Ubuntu race failure of
// TestStartManagedOMPFirstUseSetupSavedNeverReady: on a loaded host the
// readiness deadline closes while the first-use gate still holds the
// pre-editor "Setup saved" frame, and the end-of-window read came back
// screen-unavailable instead of the established composer-unproven. A read
// the deadline cancelled is an incomplete cancellation, not proof the screen
// is unreadable, and it must not replace the last meaningful observation.
// Both tests drive the window through the readiness seams and one held read,
// so the regression is proved without relying on host scheduling.

// TestStartManagedOMPFirstUseCanceledReadKeepsDiagnostic: the deadline
// cancels the gate's read in flight after a meaningful read of the
// setup-saved frame already held. The cancellation proves neither the frame
// nor its unavailability, so the timeout failure keeps naming the retained
// composer-unproven evidence. Against the pre-fix runtime the cancelled read
// overwrote it with screen-unavailable and this fails.
func TestStartManagedOMPFirstUseCanceledReadKeepsDiagnostic(t *testing.T) {
	env, conn, _ := startEnv(t, []fakecli.Rule{
		managedOMPGet(),
		ompCapturedFrameRead(t, "omp-setupsaved.txt", 0),
	})
	b := newBackend(env, conn)
	// One meaningful poll, then the window closes: call 4 yields the first
	// poll promptly, calls 5-7 carry the second poll into the gate, and the
	// wait after it times the start out.
	remainingCalls := 0
	b.readyRemaining = func(time.Time) time.Duration {
		remainingCalls++
		switch {
		case remainingCalls == 4:
			return time.Millisecond
		case remainingCalls <= 7:
			return time.Second
		default:
			return 0
		}
	}
	b.readyContext = func(ctx context.Context, _ time.Duration) (context.Context, context.CancelFunc) {
		return context.WithCancel(ctx)
	}
	launch := b.client.Launch
	reads := 0
	b.client.Launch = func(ctx context.Context, env platform.Env, args ...string) platform.RunResult {
		if len(args) > 0 && args[0] == "read" {
			reads++
			switch reads {
			case 1:
				// The meaningful read survives host load: take it out from
				// under the readiness deadline.
				bounded, cancel := context.WithTimeout(context.WithoutCancel(ctx), 30*time.Second)
				defer cancel()
				ctx = bounded
			case 2:
				// The read under test: hold it in flight until the
				// readiness deadline cancels it.
				<-ctx.Done()
				return platform.RunResult{Error: "ETIMEDOUT"}
			}
			// reads >= 3 is the timeout reply's own diagnostic read: it
			// runs normally.
		}
		return launch(ctx, env, args...)
	}
	start := managedOMPStart(t)
	// A short real deadline is what cancels the held read; the seams above
	// drive the poll, so this only bounds how long the held read waits.
	start.Timeout = "100"
	rep := b.Start(context.Background(), start, transport.Call{})
	if rep.Err == nil || rep.Valid {
		t.Fatalf("start reported ready on a window that closed unproven: %+v", rep)
	}
	if rep.Err.Kind != transport.FailureCommand || !strings.Contains(rep.Err.Message, "still not ready") {
		t.Fatalf("rep.Err = %+v, want the startup-timeout failure", rep.Err)
	}
	if !strings.Contains(rep.Err.Message, "composer-unproven") {
		t.Fatalf("rep.Err = %+v, want the retained composer-unproven diagnostic, not the cancelled read", rep.Err)
	}
	if reads < 2 {
		t.Fatalf("reads = %d, want the meaningful read and the cancelled read", reads)
	}
}

// TestStartManagedOMPFirstUseClosedWindowKeepsDiagnostic: the second gate
// entry finds the readiness window already elapsed, so it reads nothing and
// must not overwrite the composer-unproven evidence the first poll held.
// This is the entry-side twin of the cancelled read: the deadline elapsed
// before the gate could observe, which is not a screen-unavailable frame.
func TestStartManagedOMPFirstUseClosedWindowKeepsDiagnostic(t *testing.T) {
	env, conn, _ := startEnv(t, []fakecli.Rule{
		managedOMPGet(),
		ompCapturedFrameRead(t, "omp-setupsaved.txt", 0),
	})
	b := newBackend(env, conn)
	// The first poll holds the meaningful read; the second gate entry (call
	// 7) finds the window closed, and the wait after it times out.
	remainingCalls := 0
	b.readyRemaining = func(time.Time) time.Duration {
		remainingCalls++
		switch {
		case remainingCalls == 4:
			return time.Millisecond
		case remainingCalls <= 6:
			return time.Second
		default:
			return 0
		}
	}
	b.readyContext = func(ctx context.Context, _ time.Duration) (context.Context, context.CancelFunc) {
		return context.WithCancel(ctx)
	}
	launch := b.client.Launch
	b.client.Launch = func(ctx context.Context, env platform.Env, args ...string) platform.RunResult {
		if len(args) > 0 && args[0] == "read" {
			// Every read here completes: the window closes at the gate
			// entry, not mid-read, so only host-load protection is needed.
			bounded, cancel := context.WithTimeout(context.WithoutCancel(ctx), 30*time.Second)
			defer cancel()
			ctx = bounded
		}
		return launch(ctx, env, args...)
	}
	rep := b.Start(context.Background(), managedOMPStart(t), transport.Call{})
	if rep.Err == nil || rep.Valid {
		t.Fatalf("start reported ready on a window that closed unproven: %+v", rep)
	}
	if rep.Err.Kind != transport.FailureCommand || !strings.Contains(rep.Err.Message, "still not ready") {
		t.Fatalf("rep.Err = %+v, want the startup-timeout failure", rep.Err)
	}
	if !strings.Contains(rep.Err.Message, "composer-unproven") {
		t.Fatalf("rep.Err = %+v, want the retained composer-unproven diagnostic, not the closed window", rep.Err)
	}
}
