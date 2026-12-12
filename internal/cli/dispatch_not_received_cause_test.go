package cli

import (
	"bytes"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/djalmajr/soho/internal/platform"
	"github.com/djalmajr/soho/internal/testutil/fakecli"
)

// TestDispatchNotReceivedOtherKindsNameScreenCause is SOH-721 E2/E3/E4: a
// not-received dispatch to a non-pi worker whose screen shows a quota or
// provider-error line names that line in `cause` plus the stderr line,
// keeping exit 15 and wait_status not-received; a clean screen (or a
// failed read) leaves the result exactly as before.
func TestDispatchNotReceivedOtherKindsNameScreenCause(t *testing.T) {
	subscription := "AI.Error: The OpenCode Go subscription for this API key's workspace has ended."
	cases := []struct {
		name, kind, screen, wantCause string
		readFail                      bool
	}{
		{name: "opencode subscription ended", kind: "opencode", screen: subscription + "\n", wantCause: subscription},
		{name: "claude request timed out", kind: "claude", screen: "Error: Request timed out.\n", wantCause: "Error: Request timed out."},
		{name: "codex request timed out", kind: "codex", screen: "Error: Request timed out.\n", wantCause: "Error: Request timed out."},
		{name: "control characters are sanitized", kind: "opencode", screen: subscription + "\a\n", wantCause: subscription},
		{name: "clean screen unchanged", kind: "opencode", screen: "idle prompt\n"},
		{name: "read failure unchanged", kind: "opencode", readFail: true},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			payload, err := json.Marshal(map[string]any{"text": tc.screen, "complete": true})
			if err != nil {
				t.Fatal(err)
			}
			read := fakecli.Rule{Argv: []string{"read", "worker"}, ArgvPrefix: true, Stdout: string(payload)}
			if tc.readFail {
				read = fakecli.Rule{Argv: []string{"read", "worker"}, ArgvPrefix: true, Code: 1, Stderr: `{"error":{"kind":"internal","message":"read failed"}}`}
			}
			f := newDispatchHcFixture(t, append(guardProbeRules(), []fakecli.Rule{
				{Argv: []string{"get", "worker", "--json"}, ArgvPrefix: true, Stdout: hcWorkerGet(7, "idle")},
				read,
			}...))
			sidecar := filepath.Join(f.sd, "briefs", "worker-x.dispatch.json")
			report := filepath.Join(f.sd, "reports", "worker-x.md")
			taskReport := filepath.Join(f.sd, "reports", "worker-x.current.md")
			var out, errText bytes.Buffer
			oldOut, oldErr := platform.Stdout, platform.Stderr
			platform.Stdout, platform.Stderr = &out, &errText
			code := dispatchNotReceived("worker", "implementer", tc.kind, "composed.md", report, taskReport, f.sd, sidecar, "", "m", "high", "sX", "sha", f.env, false, false, "no turn started under hc")
			platform.Stdout, platform.Stderr = oldOut, oldErr
			if code != 15 {
				t.Fatalf("code=%d out=%s stderr=%s", code, out.String(), errText.String())
			}
			var value map[string]any
			if err := json.Unmarshal([]byte(strings.TrimSpace(out.String())), &value); err != nil {
				t.Fatalf("dispatch JSON %q: %v", out.String(), err)
			}
			if value["wait_status"] != "not-received" {
				t.Fatalf("wait_status=%v, want not-received (out=%s)", value["wait_status"], out.String())
			}
			cause, _ := value["cause"].(string)
			if cause != tc.wantCause {
				t.Fatalf("cause=%q want %q (out=%s)", cause, tc.wantCause, out.String())
			}
			warnLine := "prompt to 'worker' was not received: the terminal shows a provider error: " + tc.wantCause
			if tc.wantCause == "" {
				if strings.Contains(errText.String(), "the terminal shows a provider error:") {
					t.Fatalf("clean/failed screen added a cause warning: %s", errText.String())
				}
			} else if !strings.Contains(errText.String(), warnLine) {
				t.Fatalf("stderr=%q, want %q", errText.String(), warnLine)
			}
			reads := 0
			for _, c := range f.hcCalls(t) {
				if len(c.Argv) > 1 && c.Argv[0] == "read" && c.Argv[1] == "worker" {
					reads++
				}
			}
			if reads != 1 {
				t.Fatalf("screen reads=%d, want exactly one", reads)
			}
			f.assertHcNeverTouchedHerdr(t)
		})
	}
}

// screenReads counts the fixture's `read worker` calls.
func screenReads(t *testing.T, f *dispatchHcFixture) int {
	t.Helper()
	n := 0
	for _, c := range f.hcCalls(t) {
		if len(c.Argv) > 1 && c.Argv[0] == "read" && c.Argv[1] == "worker" {
			n++
		}
	}
	return n
}

// callNotReceivedDirect runs dispatchNotReceived once against a fixture
// whose worker screen is the given text, capturing JSON, stderr and code.
func callNotReceivedDirect(t *testing.T, kind, screen string, wasWorking bool) (map[string]any, string, int) {
	t.Helper()
	payload, err := json.Marshal(map[string]any{"text": screen, "complete": true})
	if err != nil {
		t.Fatal(err)
	}
	f := newDispatchHcFixture(t, append(guardProbeRules(), []fakecli.Rule{
		{Argv: []string{"get", "worker", "--json"}, ArgvPrefix: true, Stdout: hcWorkerGet(7, "idle")},
		{Argv: []string{"read", "worker"}, ArgvPrefix: true, Stdout: string(payload)},
	}...))
	sidecar := filepath.Join(f.sd, "briefs", "worker-x.dispatch.json")
	report := filepath.Join(f.sd, "reports", "worker-x.md")
	taskReport := filepath.Join(f.sd, "reports", "worker-x.current.md")
	var out, errText bytes.Buffer
	oldOut, oldErr := platform.Stdout, platform.Stderr
	platform.Stdout, platform.Stderr = &out, &errText
	code := dispatchNotReceived("worker", "implementer", kind, "composed.md", report, taskReport, f.sd, sidecar, "", "m", "high", "sX", "sha", f.env, wasWorking, false, "no turn started under hc")
	platform.Stdout, platform.Stderr = oldOut, oldErr
	if code != 15 {
		t.Fatalf("code=%d out=%s stderr=%s", code, out.String(), errText.String())
	}
	var value map[string]any
	if err := json.Unmarshal([]byte(strings.TrimSpace(out.String())), &value); err != nil {
		t.Fatalf("dispatch JSON %q: %v", out.String(), err)
	}
	f.assertHcNeverTouchedHerdr(t)
	return value, errText.String(), screenReads(t, f)
}

// TestDispatchNotReceivedWorkingWorkerNamesNoCause is SOH-721 correction
// E1 (review F1): a worker that was working holds its own output on the
// screen, so the non-pi path takes no read and names no cause from it.
func TestDispatchNotReceivedWorkingWorkerNamesNoCause(t *testing.T) {
	value, errText, reads := callNotReceivedDirect(t, "claude",
		"AI.Error: The OpenCode Go subscription for this API key's workspace has ended.\n", true)
	if value["cause"] != nil {
		t.Fatalf("working worker result carries a cause: %v (out=%v)", value["cause"], value)
	}
	if strings.Contains(errText, "the terminal shows a provider error:") {
		t.Fatalf("working worker named a provider error from its own output: %s", errText)
	}
	if reads != 0 {
		t.Fatalf("working worker screen read %d times, want no read", reads)
	}
}

// TestDispatchNotReceivedCapacityNamesNoCause is SOH-721 correction E3
// (review F2): only a provider-error detection names a cause; a capacity
// detection names none (the screen is still read once).
func TestDispatchNotReceivedCapacityNamesNoCause(t *testing.T) {
	value, errText, reads := callNotReceivedDirect(t, "claude", "■ at capacity\n", false)
	if value["cause"] != nil {
		t.Fatalf("capacity result carries a cause: %v (out=%v)", value["cause"], value)
	}
	if strings.Contains(errText, "the terminal shows a provider error:") {
		t.Fatalf("capacity detection added a provider-error line: %s", errText)
	}
	if reads != 1 {
		t.Fatalf("idle worker screen read %d times, want exactly one", reads)
	}
}

// TestDispatchNotReceivedOtherKindKnownSeqTakesNoFreshRead pins SOH-721's
// lifetime rule for the new path: a call site holding the lifecycle lock
// (knownSeq) gets no fresh screen read for a non-pi kind either.
func TestDispatchNotReceivedOtherKindKnownSeqTakesNoFreshRead(t *testing.T) {
	f := newDispatchHcFixture(t, append(guardProbeRules(), []fakecli.Rule{
		{Argv: []string{"get", "worker", "--json"}, ArgvPrefix: true, Stdout: hcWorkerGet(7, "idle")},
		{Argv: []string{"read", "worker"}, ArgvPrefix: true, Stdout: `{"text":"AI.Error: The OpenCode Go subscription for this API key's workspace has ended.\n","complete":true}`},
	}...))
	sidecar := filepath.Join(f.sd, "briefs", "worker-x.dispatch.json")
	report := filepath.Join(f.sd, "reports", "worker-x.md")
	taskReport := filepath.Join(f.sd, "reports", "worker-x.current.md")
	var out, errText bytes.Buffer
	oldOut, oldErr := platform.Stdout, platform.Stderr
	platform.Stdout, platform.Stderr = &out, &errText
	code := dispatchNotReceived("worker", "implementer", "opencode", "composed.md", report, taskReport, f.sd, sidecar, "", "m", "high", "sX", "sha", f.env, false, false, "no turn started under hc", "pre-seq")
	platform.Stdout, platform.Stderr = oldOut, oldErr
	if code != 15 {
		t.Fatalf("code=%d out=%s stderr=%s", code, out.String(), errText.String())
	}
	var value map[string]any
	if err := json.Unmarshal([]byte(strings.TrimSpace(out.String())), &value); err != nil {
		t.Fatalf("dispatch JSON %q: %v", out.String(), err)
	}
	if value["cause"] != nil {
		t.Fatalf("knownSeq result carries a cause: %v", value["cause"])
	}
	for _, c := range f.hcCalls(t) {
		if len(c.Argv) > 1 && c.Argv[0] == "read" && c.Argv[1] == "worker" {
			t.Fatalf("knownSeq result read the screen: %v", c.Argv)
		}
	}
	if _, err := os.Stat(sidecar); err != nil {
		t.Fatalf("sidecar: %v", err)
	}
	f.assertHcNeverTouchedHerdr(t)
}
