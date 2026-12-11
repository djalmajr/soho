package cli

// SOH-685: a pi worker showing its authentication selector is explained
// on the dispatch failure paths (correction: no pre-send screen read on
// either transport — legacy has no pi read that fits the pre-compact
// boundary either, so both transports use the failure-time read).
// The composer control dispatches as today.

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/djalmajr/soho/internal/testutil/fakecli"
)

const piAuthSelectorScreen = "Select authentication method for Radius:\n" +
	"→ Sign in with an account\n" +
	"  Sign in with an API key\n" +
	"  Sign in with Radius\n" +
	"↑↓ navigate  enter select  esc cancel\n" +
	"model • high\n"

const piComposerScreen = "model • high • ~/Developer/djalmajr/soho\n❯ \n"

// piDispatchWantMessage is the submit-failed wording: the send was
// refused before reaching the terminal, so "nothing was sent" holds.
func piDispatchWantMessage(terminal string) string {
	return "dispatch: pi is asking how to sign in (authentication selector) in 'worker'; press Escape in the worker terminal (hc keys " + terminal + " esc) or sign in yourself, then dispatch again; nothing was sent"
}

// piReachedWantMessage is the not-received wording (F1): the prompt was
// already typed toward the selector, so it must never claim nothing was
// sent; the hc keys hint rides only on hc.
func piReachedWantMessage(hc bool) string {
	keys := "press Escape in the worker terminal"
	if hc {
		keys += " (hc keys worker esc)"
	}
	return "dispatch: pi is showing its authentication selector in 'worker'; the prompt may have reached it — check the terminal, " + keys + " or sign in yourself, then dispatch again"
}

func TestDispatchPiSelectorExplainedLegacyOnNotReceived(t *testing.T) {
	f := newDispatchKindFixture(t, "pi", piAuthSelectorScreen, "0", false)
	code, out, errText := f.run(t, "worker", f.brief, "--no-wait")
	if code != 15 {
		t.Fatalf("exit=%d stdout=%q stderr=%q", code, out, errText)
	}
	if !strings.Contains(errText, piReachedWantMessage(false)) || strings.Contains(errText, "nothing was sent") {
		t.Fatalf("stderr missing the true reached message (or claims nothing was sent): %q", errText)
	}
	if !strings.Contains(out, `"wait_status":"not-received"`) {
		t.Fatalf("stdout missing not-received: %s", out)
	}
	// Failure-time semantics, honestly pinned: the prompt was attempted
	// (one agent prompt) and never arrived under the selector.
	prompts := 0
	for _, call := range dispatchCalls(t, f) {
		if len(call.Argv) >= 2 && call.Argv[0] == "agent" && call.Argv[1] == "prompt" {
			prompts++
		}
	}
	if prompts != 1 {
		t.Fatalf("prompt calls=%d, want 1 (failure-time explanation, not a pre-send refusal)", prompts)
	}
}

func TestDispatchPiComposerDispatchesLegacy(t *testing.T) {
	f := newDispatchKindFixture(t, "pi", piComposerScreen, "0", false, workingArrivalRules()...)
	code, out, errText := f.run(t, "worker", f.brief, "--no-wait")
	if code != 0 || !strings.Contains(out, `"wait_status":"submitted"`) {
		t.Fatalf("exit=%d stdout=%q stderr=%q", code, out, errText)
	}
}

// SOH-685 correction E1: on hc the pi dispatch makes NO pre-send screen
// read. When the prompt is not received while the selector owns the
// screen, the failure-time read explains it with the selector message at
// the existing exit code (15 not-received, 4 submit-failed still-starting);
// a composer screen keeps the old message. Zero reads before the send.
func TestDispatchHcPiSelectorExplainedOnFailure(t *testing.T) {
	for _, tc := range []struct {
		name, screen string
		stillStart   bool
		writeFailed  bool
		wantCode     int
		wantTerminal string
	}{
		{name: "not received with selector", screen: piAuthSelectorScreen, wantCode: 15, wantTerminal: "reached"},
		{name: "still starting with selector", screen: piAuthSelectorScreen, stillStart: true, wantCode: 4, wantTerminal: "t7"},
		// Review 2 F5: a send failure that does not prove a refusal before
		// write (here exit 1 mid-write) may have typed the prompt, so the
		// message must not claim nothing was sent.
		{name: "send failed mid-write with selector", screen: piAuthSelectorScreen, writeFailed: true, wantCode: 4, wantTerminal: "reached"},
		{name: "not received with composer", screen: piComposerScreen, wantCode: 15},
	} {
		t.Run(tc.name, func(t *testing.T) {
			payload, err := json.Marshal(map[string]any{"text": tc.screen, "complete": true})
			if err != nil {
				t.Fatal(err)
			}
			send := fakecli.Rule{Argv: []string{"send", "--if", "idle", "--json", "--", "worker"}, ArgvPrefix: true, Stdout: `{"turn":7,"started":false}`}
			if tc.stillStart {
				send.Stdout = ""
				send.Code = 5
				send.Stderr = `{"error":{"kind":"unavailable","message":"worker is still starting: its output has not settled (nothing was typed)"}}`
			}
			if tc.writeFailed {
				send.Stdout = ""
				send.Code = 1
				send.Stderr = `{"error":{"kind":"io","message":"connection reset while writing"}}`
			}
			f := newDispatchHcFixture(t, append(guardProbeRules(), []fakecli.Rule{
				{Argv: []string{"get", "worker", "--json"}, ArgvPrefix: true, Stdout: hcWorkerGet(7, "idle")},
				send,
				{Argv: []string{"read", "worker"}, ArgvPrefix: true, Stdout: string(payload)},
			}...))
			roster := "# name\tpane\tkind\trole\tfamily\tcreated_pane\tcwd\tstarted\tmodel\tapprovals\troles\tlane\tmode\targs\teffort\n" +
				"worker\tt7\tpi\timplementer\tanthropic\t0\t\tnow\t\ttask\timplementer\t\t\t\thigh\n"
			if err := os.WriteFile(filepath.Join(f.sd, "agents.tsv"), []byte(roster), 0o600); err != nil {
				t.Fatal(err)
			}
			code, out, errText := f.run(t, "worker", f.brief, "--no-wait")
			if code != tc.wantCode {
				t.Fatalf("exit=%d want=%d stdout=%q stderr=%q", code, tc.wantCode, out, errText)
			}
			if tc.wantTerminal != "" {
				want := piDispatchWantMessage(tc.wantTerminal)
				if tc.wantTerminal == "reached" {
					want = piReachedWantMessage(true)
				} else if !strings.Contains(errText, "nothing was sent") {
					t.Fatalf("submit-failed selector message lost its nothing-was-sent truth: %q", errText)
				}
				if !strings.Contains(errText, want) || (tc.wantTerminal == "reached" && strings.Contains(errText, "nothing was sent")) {
					t.Fatalf("stderr missing the selector message (or claims nothing was sent): %q", errText)
				}
				if !strings.Contains(out, `"wait_status":"not-received"`) && !tc.stillStart && !tc.writeFailed {
					t.Fatalf("stdout missing not-received: %s", out)
				}
			} else if strings.Contains(errText, "authentication selector") {
				t.Fatalf("composer screen got the selector message: %q", errText)
			}
			// Zero screen reads before the first real send (the pinned
			// NoPreSendScreens contract this correction restores).
			sends := 0
			for _, c := range f.hcCalls(t) {
				if len(c.Argv) == 0 {
					continue
				}
				if isRealSend(c.Argv) {
					sends++
				} else if c.Argv[0] == "read" && sends == 0 {
					t.Fatalf("pre-send screen read under hc: %#v", c)
				}
			}
			if sends != 1 {
				t.Fatalf("sends=%d, want 1", sends)
			}
			f.assertHcNeverTouchedHerdr(t)
		})
	}
}

// F3: the hc failure-time selector explanation is pinned to kind == pi
// at both failure sites. A grok worker showing the same selector screen
// keeps the original failure message on the not-received path (exit 15)
// and on the still-starting submit-failed path (exit 4).
func TestDispatchHcNonPiSelectorScreenKeepsOriginalFailure(t *testing.T) {
	for _, tc := range []struct {
		name       string
		stillStart bool
		wantCode   int
		wantText   string
	}{
		{name: "not received", wantCode: 15, wantText: "was not received after no turn started under hc"},
		{name: "still starting", stillStart: true, wantCode: 4, wantText: "still starting: its output has not settled"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			payload, err := json.Marshal(map[string]any{"text": piAuthSelectorScreen, "complete": true})
			if err != nil {
				t.Fatal(err)
			}
			send := fakecli.Rule{Argv: []string{"send", "--if", "idle", "--json", "--", "worker"}, ArgvPrefix: true, Stdout: `{"turn":7,"started":false}`}
			if tc.stillStart {
				send.Stdout = ""
				send.Code = 5
				send.Stderr = `{"error":{"kind":"unavailable","message":"worker is still starting: its output has not settled (nothing was typed)"}}`
			}
			f := newDispatchHcFixture(t, append(guardProbeRules(), []fakecli.Rule{
				{Argv: []string{"get", "worker", "--json"}, ArgvPrefix: true, Stdout: hcWorkerGet(7, "idle")},
				send,
				{Argv: []string{"read", "worker"}, ArgvPrefix: true, Stdout: string(payload)},
			}...))
			roster := "# name\tpane\tkind\trole\tfamily\tcreated_pane\tcwd\tstarted\tmodel\tapprovals\troles\tlane\tmode\targs\teffort\n" +
				"worker\tt7\tgrok\timplementer\txai\t0\t\tnow\t\ttask\timplementer\t\t\t\thigh\n"
			if err := os.WriteFile(filepath.Join(f.sd, "agents.tsv"), []byte(roster), 0o600); err != nil {
				t.Fatal(err)
			}
			code, out, errText := f.run(t, "worker", f.brief, "--no-wait")
			if code != tc.wantCode {
				t.Fatalf("exit=%d want=%d stdout=%q stderr=%q", code, tc.wantCode, out, errText)
			}
			if strings.Contains(errText, "authentication selector") || strings.Contains(out, "authentication selector") {
				t.Fatalf("non-pi worker got the pi selector explanation: out=%s stderr=%q", out, errText)
			}
			if !strings.Contains(errText, tc.wantText) && !strings.Contains(out, tc.wantText) {
				t.Fatalf("original failure message lost: want %q in out=%s stderr=%q", tc.wantText, out, errText)
			}
			f.assertHcNeverTouchedHerdr(t)
		})
	}
}
