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
	waitpkg "github.com/djalmajr/soho/internal/wait"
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
	return newDispatchWakeFixtureWithRules(t, rules)
}

// newDispatchWakeFixtureWithRules is the same bridge for a dispatch scenario
// that needs different delivery rules. The caller still owns the ordinary
// dispatch fixture and its roster.
func newDispatchWakeFixtureWithRules(t *testing.T, rules []fakecli.Rule) *dispatchHcFixture {
	t.Helper()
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

func dispatchWakeRPCArgv(t *testing.T, f *dispatchHcFixture) []string {
	t.Helper()
	data, err := os.ReadFile(f.env["SOHO_REOPEN_RPC_REQUEST"])
	if err != nil {
		t.Fatalf("read terminal.run request: %v", err)
	}
	var request struct {
		Method string `json:"method"`
		Params struct {
			Argv []string `json:"argv"`
		} `json:"params"`
	}
	if err := json.Unmarshal(data, &request); err != nil {
		t.Fatalf("decode terminal.run request: %v", err)
	}
	if request.Method != "terminal.run" {
		t.Fatalf("method=%q, want terminal.run", request.Method)
	}
	return request.Params.Argv
}

func dispatchWakeAssertNoRPC(t *testing.T, f *dispatchHcFixture) {
	t.Helper()
	if _, err := os.Stat(f.env["SOHO_REOPEN_RPC_REQUEST"]); !os.IsNotExist(err) {
		t.Fatalf("terminal.run request exists or stat failed: %v", err)
	}
}

func TestDispatchWakeQueuedNoWaitArmsNothing(t *testing.T) {
	f := newDispatchWakeFixtureWithRules(t, append(guardProbeRules(), []fakecli.Rule{
		{Argv: []string{"get", "worker", "--json"}, ArgvPrefix: true, Stdout: hcWorkerGet(7, "working")},
		{Argv: []string{"send", "--if", "idle", "--json", "--", "worker"}, ArgvPrefix: true, Code: 10, Stderr: `{"error":{"kind":"status_mismatch","message":"busy"}}`},
		{Argv: []string{"send", "--json", "--", "worker"}, ArgvPrefix: true, Stdout: `{"turn":7,"started":false}`},
		{Argv: []string{"read", "worker"}, ArgvPrefix: true},
		{Argv: []string{"ls", "--json"}, ArgvPrefix: true, Stdout: `{"terminals":[]}`},
		dispatchWakeNotFoundRule(),
	}...))
	setLiveRunWorkerKind(t, f, "pi")
	f.env["SOHO_PROMPT_SETTLE_SECONDS"] = "0"
	code, out, stderr := f.run(t, "worker", f.brief, "--queue", "--no-wait")
	if code != 0 {
		t.Fatalf("code=%d out=%q stderr=%q, want a queued dispatch", code, out, stderr)
	}
	if strings.Contains(out, `"wake"`) {
		t.Fatalf("queued dispatch printed an arm: %q", out)
	}
	dispatchWakeAssertNoRPC(t, f)
	if dispatchHcOutputStatus(t, out) != "queued" {
		t.Fatalf("out=%q, want wait_status queued", out)
	}
}

func TestDispatchWakeBlockingDispatchArmsNothing(t *testing.T) {
	f := newDispatchWakeFixture(t, dispatchWakeNotFoundRule())
	oldWait := dispatchWaitFor
	dispatchWaitFor = func(_ []string, _ string, _ *core.Config, _ platform.Env, _ float64, _ bool, _ string) int {
		return 0
	}
	t.Cleanup(func() { dispatchWaitFor = oldWait })
	code, out, stderr := f.run(t, "worker", f.brief)
	if code != 0 {
		t.Fatalf("code=%d out=%q stderr=%q, want a completed blocking dispatch", code, out, stderr)
	}
	if strings.Contains(out, `"wake"`) {
		t.Fatalf("blocking dispatch printed an arm: %q", out)
	}
	dispatchWakeAssertNoRPC(t, f)
}

func TestDispatchWakeFailedDispatchArmsNothing(t *testing.T) {
	f := newDispatchWakeFixtureWithRules(t, append(guardProbeRules(), []fakecli.Rule{
		{Argv: []string{"get", "worker", "--json"}, ArgvPrefix: true, Stdout: hcWorkerGet(7, "working")},
		{Argv: []string{"send", "--if", "idle", "--json", "--", "worker"}, ArgvPrefix: true, Code: 1, Stderr: "send failed"},
		{Argv: []string{"read", "worker"}, ArgvPrefix: true},
		{Argv: []string{"ls", "--json"}, ArgvPrefix: true, Stdout: `{"terminals":[]}`},
		dispatchWakeNotFoundRule(),
	}...))
	code, out, stderr := f.run(t, "worker", f.brief, "--no-wait")
	if code == 0 {
		t.Fatalf("code=0 out=%q stderr=%q, want a failed dispatch", out, stderr)
	}
	if !strings.Contains(out, `"agent":"worker"`) || strings.Contains(out, `"wait_status":"queued"`) {
		t.Fatalf("output=%q, want a non-queued result naming the agent", out)
	}
	dispatchWakeAssertNoRPC(t, f)
}

func TestDispatchWakeDuplicateNoWaitArms(t *testing.T) {
	f := newDispatchWakeFixture(t, dispatchWakeNotFoundRule())
	firstCode, _, firstErr := f.run(t, "worker", f.brief, "--no-wait")
	if firstCode != 0 {
		t.Fatalf("first code=%d stderr=%q", firstCode, firstErr)
	}
	code, out, stderr := f.run(t, "worker", f.brief, "--no-wait")
	if code != 0 {
		t.Fatalf("duplicate code=%d out=%q stderr=%q", code, out, stderr)
	}
	if !strings.Contains(out, `"duplicate_of":`) {
		t.Fatalf("second dispatch was not a duplicate: %q", out)
	}
	lines := dispatchWakeOutputLines(t, out)
	armed := false
	for _, line := range lines {
		if line["wake"] == "armed" {
			armed = true
		}
	}
	if !armed {
		t.Fatalf("duplicate output=%#v stderr=%q, want an armed wake", lines, stderr)
	}
	_ = dispatchWakeRPCArgv(t, f)
}

func TestDispatchWakeArmUsesDefaultCarryAndAny(t *testing.T) {
	live := `{"terminals":[{"address":"t9","name":"wake-reviewer","state":"live","parent":"t1"}]}`
	unionName := waitpkg.WakeName([]string{"worker", "reviewer"})
	rules := append(guardProbeRules(), []fakecli.Rule{
		{Argv: []string{"get", "worker", "--json"}, ArgvPrefix: true, Stdout: hcWorkerGet(7, "idle")},
		{Argv: []string{"send", "--if", "idle", "--json", "--", "worker"}, ArgvPrefix: true, Stdout: `{"turn":7,"started":true}`},
		{Argv: []string{"read", "worker"}, ArgvPrefix: true},
		{Argv: []string{"ls", "--json"}, ArgvPrefix: true, Stdout: live},
		{Argv: []string{"kill", "t9", "--json"}, Stdout: `{"address":"t9","state":"finished","parent":"t1"}`},
		{Argv: []string{"rm", "t9", "--json"}, Stdout: `{"removed":"t9"}`},
		{Argv: []string{"get", unionName, "--json"}, Code: 3, Stderr: `{"error":{"kind":"not_found","message":"no such terminal"}}`},
	}...)
	f := newDispatchWakeFixtureWithRules(t, rules)
	// Use a fresh child address so adding --add cannot be masked by a record
	// conflict; the carried-agent assertion then decides the mutation.
	f.env["SOHO_REOPEN_RPC_FRAME"] = `{"jsonrpc":"2.0","id":2,"result":{"address":"t10"}}`
	rosterPath := filepath.Join(f.sd, "agents.tsv")
	roster, err := os.ReadFile(rosterPath)
	if err != nil {
		t.Fatal(err)
	}
	roster = append(roster, []byte("reviewer\tp0a\tclaude\treviewer\n")...)
	if err := os.WriteFile(rosterPath, roster, 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Join(f.sd, "wakes"), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(f.sd, "wakes", "t9"), []byte("reviewer\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	code, out, stderr := f.run(t, "worker", f.brief, "--no-wait")
	if code != 0 {
		t.Fatalf("code=%d out=%q stderr=%q", code, out, stderr)
	}
	lines := dispatchWakeOutputLines(t, out)
	var arm map[string]any
	for _, line := range lines {
		if line["wake"] == "armed" {
			arm = line
		}
	}
	if arm == nil {
		t.Fatalf("output=%#v stderr=%q, want an armed wake", lines, stderr)
	}
	carried, _ := arm["carried"].([]any)
	if len(carried) != 1 || carried[0] != "reviewer" {
		t.Fatalf("carried=%v, want reviewer; arm=%#v", arm["carried"], arm)
	}
	argv := dispatchWakeRPCArgv(t, f)
	hasAny, hasReviewer := false, false
	for _, arg := range argv {
		hasAny = hasAny || arg == "--any"
		hasReviewer = hasReviewer || arg == "reviewer"
	}
	if !hasAny || !hasReviewer {
		t.Fatalf("child argv=%q, want --any and carried reviewer", argv)
	}
}

func TestRunWakeDispatchArmFailureMakesOneAttempt(t *testing.T) {
	f := newDispatchWakeFixture(t, dispatchWakeNotFoundRule())
	f.env["SOHO_REOPEN_RPC_FRAME"] = `{"jsonrpc":"2.0","id":2,"error":{"code":-32000,"message":"wake refused","data":{"kind":"internal"}}}`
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
		t.Fatalf("code=%d out=%q stderr=%q, want the failed dispatch arm not to fail run", code, out.String(), errText.String())
	}
	if got := strings.Count(errText.String(), "soho: dispatch: the wake was not armed:"); got != 1 {
		t.Fatalf("dispatch arm failures=%d stderr=%q, want one", got, errText.String())
	}
	if strings.Contains(errText.String(), "soho: wait:") || strings.Contains(errText.String(), "terminal.run") {
		t.Fatalf("stderr=%q, want no second wait attempt", errText.String())
	}
	_ = dispatchWakeRPCArgv(t, f)
}
