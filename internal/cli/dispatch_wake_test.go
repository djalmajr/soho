package cli

import (
	"bytes"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/djalmajr/soho/internal/core"
	"github.com/djalmajr/soho/internal/platform"
	"github.com/djalmajr/soho/internal/testutil/fakecli"
)

// newDispatchWakeFixture keeps the ordinary hc dispatch delivery path and
// adds the terminal.run bridge used by the wake child. The wake rule is a
// parameter so the same fixture can prove both a successful arm and a refusal.
func newDispatchWakeFixture(t *testing.T, wakeRule fakecli.Rule) *dispatchHcFixture {
	t.Helper()
	rules := append(guardProbeRules(), []fakecli.Rule{
		{Argv: []string{"get", "worker", "--json"}, Call: 1, Stdout: hcWorkerGet(7, "idle")},
		{Argv: []string{"get", "worker", "--json"}, ArgvPrefix: true, Stdout: hcWorkerGet(7, "idle")},
		{Argv: []string{"send", "--if", "idle", "--json", "--", "worker"}, ArgvPrefix: true, Stdout: `{"turn":7,"started":true}`},
		{Argv: []string{"read", "worker"}, ArgvPrefix: true},
		{Argv: []string{"ls", "--json"}, ArgvPrefix: true, Stdout: `{"terminals":[]}`},
		wakeRule,
	}...)
	f := newDispatchHcFixture(t, rules)
	f.env["SOHO_REOPEN_RPC_FRAME"] = `{"jsonrpc":"2.0","id":2,"result":{"address":"t9"}}`
	f.env["SOHO_REOPEN_RPC_REQUEST"] = filepath.Join(f.root, "dispatch-wake-rpc-request.json")
	f.env["SOHO_WORKEREXIT_TEST_PREFIX"] = "wx-test-"
	return f
}

func dispatchWakeNotFoundRule() fakecli.Rule {
	return fakecli.Rule{Argv: []string{"get", "wake-worker", "--json"}, Code: 3, Stderr: `{"error":{"kind":"not_found","message":"no such terminal"}}`}
}

func dispatchWakeOutputLines(t *testing.T, out string) []map[string]any {
	t.Helper()
	var lines []map[string]any
	for _, line := range strings.Split(strings.TrimSpace(out), "\n") {
		if line == "" {
			continue
		}
		var value map[string]any
		if err := json.Unmarshal([]byte(line), &value); err != nil {
			t.Fatalf("decode output line %q: %v", line, err)
		}
		lines = append(lines, value)
	}
	return lines
}

func TestDispatchWakeNoWaitArmsOneChild(t *testing.T) {
	f := newDispatchWakeFixture(t, dispatchWakeNotFoundRule())
	code, out, stderr := f.run(t, "worker", f.brief, "--no-wait")
	if code != 0 {
		t.Fatalf("code=%d out=%q stderr=%q", code, out, stderr)
	}
	lines := dispatchWakeOutputLines(t, out)
	if len(lines) != 2 || lines[0]["wait_status"] != "submitted" || lines[1]["wake"] != "armed" || lines[1]["name"] != "wake-worker" || lines[1]["timeout_ms"] != float64(1800000) {
		t.Fatalf("output=%#v stderr=%q calls=%#v, want dispatch then one armed wake with the 30-minute checkpoint", lines, stderr, f.hcCalls(t))
	}
	if _, err := os.Stat(f.env["SOHO_REOPEN_RPC_REQUEST"]); err != nil {
		t.Fatal(err)
	}
}

func TestDispatchWakeOffAndLegacyArmNothing(t *testing.T) {
	t.Run("dispatch_wake=off", func(t *testing.T) {
		f := newDispatchWakeFixture(t, dispatchWakeNotFoundRule())
		f.env["SOHO_DISPATCH_WAKE"] = "off"
		code, out, stderr := f.run(t, "worker", f.brief, "--no-wait")
		if code != 0 || len(dispatchWakeOutputLines(t, out)) != 1 || strings.Contains(out, `"wake"`) {
			t.Fatalf("code=%d out=%q stderr=%q, want no wake arm", code, out, stderr)
		}
	})
	t.Run("legacy transport", func(t *testing.T) {
		f := newDispatchArrivalFixture(t, "working", 5, 6, "", "0")
		code, out, stderr := f.run(t, "worker", f.brief, "--no-wait")
		if code != 0 || strings.Contains(out, `"wake"`) || strings.Contains(stderr, "the wake was not armed") {
			t.Fatalf("code=%d out=%q stderr=%q, want no wake arm or arm failure", code, out, stderr)
		}
	})
}

func TestRunWakeSingleArm(t *testing.T) {
	for _, off := range []bool{false, true} {
		t.Run(fmt.Sprintf("dispatch_wake_off=%t", off), func(t *testing.T) {
			f := newDispatchWakeFixture(t, dispatchWakeNotFoundRule())
			if off {
				f.env["SOHO_DISPATCH_WAKE"] = "off"
			}
			oldSpawn := runSpawnCmd
			runSpawnCmd = func(argv []string, ctx *core.Config, env platform.Env, cwd string) {
				fmt.Fprintln(platform.Stdout, `{"name":"worker"}`)
			}
			t.Cleanup(func() { runSpawnCmd = oldSpawn })
			oldOut, oldErr := platform.Stdout, platform.Stderr
			var out, errText bytes.Buffer
			platform.Stdout, platform.Stderr = &out, &errText
			code := func() (code int) {
				defer func() {
					platform.Stdout, platform.Stderr = oldOut, oldErr
					if value := recover(); value != nil {
						if exit, ok := value.(*platform.ExitError); ok {
							code = exit.Code
						} else {
							panic(value)
						}
					}
				}()
				return cmdRun([]string{"implementer", f.brief, "--no-wait"}, f.ctx, f.env, f.root)
			}()
			if code != 0 {
				t.Fatalf("code=%d out=%q stderr=%q", code, out.String(), errText.String())
			}
			lines := dispatchWakeOutputLines(t, out.String())
			armed := 0
			for _, line := range lines {
				if line["wake"] == "armed" {
					armed++
				}
			}
			if armed != 1 {
				t.Fatalf("off=%t output=%#v stderr=%q, want exactly one armed wake", off, lines, errText.String())
			}
		})
	}
}

func TestDispatchWakeArmFailureKeepsDispatchResult(t *testing.T) {
	f := newDispatchWakeFixture(t, dispatchWakeNotFoundRule())
	f.env["SOHO_REOPEN_RPC_FRAME"] = `{"jsonrpc":"2.0","id":2,"error":{"code":-32000,"message":"wake refused","data":{"kind":"internal"}}}`
	code, out, stderr := f.run(t, "worker", f.brief, "--no-wait")
	if code != 0 {
		t.Fatalf("code=%d out=%q stderr=%q, want the dispatch to keep exit 0", code, out, stderr)
	}
	lines := dispatchWakeOutputLines(t, out)
	if len(lines) != 1 || lines[0]["wait_status"] != "submitted" {
		t.Fatalf("output=%#v, want only the dispatch result", lines)
	}
	want := "soho: dispatch: the wake was not armed:"
	if !strings.Contains(stderr, want) || !strings.Contains(stderr, "arm it with: soho wait worker --wake --any") {
		t.Fatalf("stderr=%q, want the dispatch arm failure and retry command", stderr)
	}
}
