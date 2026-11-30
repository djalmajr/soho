package hcbackend

import (
	"context"
	"strings"
	"testing"

	"github.com/djalmajr/soho/internal/testutil/fakecli"
	"github.com/djalmajr/soho/internal/transport"
)

// SOH-420: the first dispatch to a fresh native opencode worker reached the
// terminal while the TUI still could not submit it: the worker reported the
// exact live primary record (reported, idle, app opencode, the primary
// label) while its screen still showed startup output, and the brief typed
// into that screen sat in the composer unsubmitted. The start now holds the
// ordinary readiness success until one visible read of the created terminal
// shows OpenCode's interactive session bar; the readiness deadline already
// running bounds the wait, and blocked, exited, cancelled and timeout keep
// their original priority.

// openCodeInteractiveScreenText is the interactive session bar as the
// dispatch context reader sees it on a live OpenCode worker: the line ends
// with "ctrl+p commands" and carries the cwd (and the context use) left of
// it.
const openCodeInteractiveScreenText = "/repo/work  3.2K (1%)  ctrl+p commands\n"

// openCodeStartupScreenText is a fresh OpenCode screen that proves nothing
// about input readiness: startup output without the session bar.
const openCodeStartupScreenText = "loading session...\n"

// openCodeInteractiveBarRead is the ready record's follow-up: the visible
// read the input-readiness gate takes after an ordinary primary success,
// answered with OpenCode's interactive session bar. The pre-existing
// primary-profile fixtures script this same read.
const openCodeInteractiveBarRead = `{"text":"/repo/work  3.2K (1%)  ctrl+p commands\n","complete":true,"how":"screen"}`

// openCodeRead answers the readiness gate's visible read with the screen.
func openCodeRead(screen string, call int) fakecli.Rule {
	return fakecli.Rule{Argv: []string{"read", "t7"}, ArgvPrefix: true, Call: call, Stdout: `{"text":` + quoteJSON(screen) + `,"complete":true,"how":"screen"}`}
}

// TestStartOpenCodeInputReadyHoldsUntilScreenIsInteractive: the exact
// reported+idle primary record whose screen still shows startup output is
// not ready. The start never reports success on the record alone; the
// readiness deadline decides and the reply is the existing startup-timeout
// failure.
func TestStartOpenCodeInputReadyHoldsUntilScreenIsInteractive(t *testing.T) {
	env, conn, calls, _ := startOpenCodeEnv(t, []fakecli.Rule{
		{Argv: []string{"get", "t7", "--json"}, ArgvPrefix: true, Stdout: opencodeReadyIdle},
		openCodeRead(openCodeStartupScreenText, 0),
	})
	b := newBackend(env, conn)
	rep := b.Start(context.Background(), buildOpenCodePlan(t, "", "", false), transport.Call{})
	if rep.Err == nil || rep.Valid {
		t.Fatalf("start reported ready without the interactive screen: %+v", rep)
	}
	if rep.Value != "t7" {
		t.Fatalf("the timeout failure must carry the address for cleanup: %+v", rep)
	}
	if rep.Err.Kind != transport.FailureCommand || !strings.Contains(rep.Err.Message, "still not ready") {
		t.Fatalf("rep.Err = %+v, want the startup-timeout failure", rep.Err)
	}
	ready := false
	for _, c := range calls() {
		if len(c.Argv) >= 2 && c.Argv[0] == "read" && c.Argv[1] == "t7" {
			ready = true
		}
	}
	if !ready {
		t.Fatal("the readiness gate never read the created terminal's screen")
	}
}

// TestStartOpenCodeInputReadyReturnsOnInteractiveScreen: with the session
// bar on the screen the ordinary primary readiness stands, in the one-read
// order: the session's caller get, one terminal get, one visible read.
func TestStartOpenCodeInputReadyReturnsOnInteractiveScreen(t *testing.T) {
	env, conn, calls, _ := startOpenCodeEnv(t, []fakecli.Rule{
		{Argv: []string{"get", "t7", "--json"}, ArgvPrefix: true, Stdout: opencodeReadyIdle},
		openCodeRead(openCodeInteractiveScreenText, 0),
	})
	b := newBackend(env, conn)
	rep := b.Start(context.Background(), buildOpenCodePlan(t, "", "", false), transport.Call{})
	if rep.Err != nil || !rep.Valid || rep.Value != "t7" {
		t.Fatalf("rep: %+v want ready with Value t7", rep)
	}
	wantArgv(t, calls(), [][]string{
		{"get", "t1", "--json"},
		{"get", "t7", "--json"},
		{"read", "t7", "--lines", "0", "--json"},
	})
}

// TestStartOpenCodeInputReadyConvergesWhenTheBarAppears: the bar drawing
// late inside the same readiness window still decides ready: the gate
// re-checks on the ordinary poll, it is not a one-shot refusal.
func TestStartOpenCodeInputReadyConvergesWhenTheBarAppears(t *testing.T) {
	env, conn, calls, _ := startOpenCodeEnv(t, []fakecli.Rule{
		{Argv: []string{"get", "t7", "--json"}, ArgvPrefix: true, Stdout: opencodeReadyIdle},
		openCodeRead(openCodeStartupScreenText, 1),
		openCodeRead(openCodeInteractiveScreenText, 0),
	})
	b := newBackend(env, conn)
	rep := b.Start(context.Background(), buildOpenCodePlan(t, "", "", false), transport.Call{})
	if rep.Err != nil || !rep.Valid || rep.Value != "t7" {
		t.Fatalf("rep: %+v want ready after the bar appeared", rep)
	}
	reads := 0
	for _, c := range calls() {
		if len(c.Argv) >= 2 && c.Argv[0] == "read" && c.Argv[1] == "t7" {
			reads++
		}
	}
	if reads < 2 {
		t.Fatalf("reads=%d, want the startup screen and the interactive screen observed", reads)
	}
}

// TestStartOpenCodeInputReadyKeepsBlockedPriority: the gate applies to the
// ordinary success only. A blocked primary record keeps the blocked failure
// with its original priority, decided on the record alone and with no
// screen read spent on it.
func TestStartOpenCodeInputReadyKeepsBlockedPriority(t *testing.T) {
	blocked := `{"address":"t7","state":"live","reported":true,"labels":{"soho.session":"sX","soho.launch_profile":"opencode-primary-v2"},"status":{"state":"blocked","msg":"permission: write to file","app":"opencode"}}`
	env, conn, calls, _ := startOpenCodeEnv(t, []fakecli.Rule{
		{Argv: []string{"get", "t7", "--json"}, ArgvPrefix: true, Stdout: blocked},
	})
	b := newBackend(env, conn)
	rep := b.Start(context.Background(), buildOpenCodePlan(t, "", "", false), transport.Call{})
	if rep.Err == nil || rep.Err.Kind != transport.FailureBlocked {
		t.Fatalf("rep: %+v want the blocked failure", rep)
	}
	for _, c := range calls() {
		if len(c.Argv) >= 1 && c.Argv[0] == "read" {
			t.Fatalf("a screen read was spent for the blocked record: %#v", c.Argv)
		}
	}
}

// TestOpenCodeInteractiveScreenGrammar pins the bar grammar the gate reads:
// the footer with and without the context use counts; startup output, a
// bare bar fragment alone on a line and an empty screen do not.
func TestOpenCodeInteractiveScreenGrammar(t *testing.T) {
	cases := []struct {
		name   string
		screen string
		want   bool
	}{
		{"footer with usage", openCodeInteractiveScreenText, true},
		{"footer without usage (a fresh session)", "/repo/work  ctrl+p commands\n", true},
		{"footer after other output", "session list...\n\n  /a/b  12.5K (62%)  ctrl+p commands\n\n", true},
		{"startup output only", openCodeStartupScreenText, false},
		{"the bar words mid-line are not the bar", "the manual says ctrl+p commands open the palette\n", false},
		{"the bare bar alone proves nothing", "ctrl+p commands\n", false},
		{"empty", "", false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := openCodeInteractiveScreen(tc.screen); got != tc.want {
				t.Fatalf("openCodeInteractiveScreen(%q)=%v want %v", tc.screen, got, tc.want)
			}
		})
	}
}
