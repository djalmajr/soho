package cli

// SOH-504 remainder (SOH-723 stage 2): `soho handoff <terminal> --plan`
// prints what the handoff would do and changes nothing, and the rearm
// command a real handoff prints, run from the target terminal, arms its
// wake child with the target as caller (the parent the wake tests in
// internal/wait assert on the recorded terminal.run params: p["caller"]).

import (
	"bytes"
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	"github.com/djalmajr/soho/internal/platform"
	"github.com/djalmajr/soho/internal/testutil/fakecli"
)

// handoffRPCControlFile is the control file the rearm test assigns in the
// project root: its content is the path the re-executed RPC fake records the
// terminal.run params to (the writeBindRPCControl pattern).
const handoffRPCControlFile = ".handoff-rpc-log-path"

// This fixture is the test image installed as hc: for `hc connect --json` it
// answers the handshake, records the terminal.run params and answers the run
// with a fresh wake address, so a `wait --wake --add` arming leaves its
// caller on disk. It runs only when its control file sits in the cwd (the
// project root the command runs in); the bind fixture's init above returns
// first when its own control file is absent.
func init() {
	if len(os.Args) != 3 || os.Args[1] != "connect" || os.Args[2] != "--json" {
		return
	}
	data, err := os.ReadFile(handoffRPCControlFile)
	if err != nil {
		return
	}
	log := strings.TrimSpace(string(data))
	if log == "" {
		return
	}
	decoder := json.NewDecoder(os.Stdin)
	var request struct {
		Method string          `json:"method"`
		Params json.RawMessage `json:"params"`
	}
	if decoder.Decode(&request) != nil || request.Method != "hello" {
		os.Exit(90)
	}
	fmt.Fprintln(os.Stdout, `{"jsonrpc":"2.0","id":1,"result":{"generation":1}}`)
	if decoder.Decode(&request) != nil || request.Method != "terminal.run" {
		os.Exit(91)
	}
	line := append(append([]byte{}, request.Params...), '\n')
	file, err := os.OpenFile(log, os.O_WRONLY|os.O_CREATE|os.O_APPEND, 0o600)
	if err != nil {
		os.Exit(92)
	}
	_, _ = file.Write(line)
	_ = file.Close()
	fmt.Fprintln(os.Stdout, `{"jsonrpc":"2.0","id":2,"result":{"address":"twake1"}}`)
	os.Exit(0)
}

// runHandoffArgs runs `soho <argv...>` capturing the exit code and writers.
func runHandoffArgs(t *testing.T, env platform.Env, argv ...string) (int, string, string) {
	t.Helper()
	oldOut, oldErr := platform.Stdout, platform.Stderr
	var out, errOut bytes.Buffer
	platform.Stdout, platform.Stderr = &out, &errOut
	defer func() { platform.Stdout, platform.Stderr = oldOut, oldErr }()
	code := Run(argv, env.Clone())
	return code, out.String(), errOut.String()
}

// handoffPlanJSONLine splits a plan (or real handoff) stdout into its JSON
// line as a map, asserting the line count.
func handoffPlanJSONLine(t *testing.T, out string) (map[string]any, string) {
	t.Helper()
	lines := strings.Split(strings.TrimRight(out, "\n"), "\n")
	if len(lines) != 2 {
		t.Fatalf("stdout holds %d lines: %q", len(lines), out)
	}
	var parsed map[string]any
	if err := json.Unmarshal([]byte(lines[0]), &parsed); err != nil {
		t.Fatalf("the stdout JSON line: %v: %s", err, lines[0])
	}
	return parsed, lines[1]
}

// TestHandoffPlanValidTarget (E1): a valid target under --plan exits 0 with
// handoff=planned, the full summary it would write (same shape and content
// as the real handoff's file), no mutating hc call, no handoff.json file
// and the orchestrator record byte-identical. The trailing and leading
// flag positions both work (E3 happy half).
func TestHandoffPlanValidTarget(t *testing.T) {
	for _, tc := range []struct {
		name string
		argv []string
	}{
		{"trailing", []string{handoffTarget, "--plan"}},
		{"leading", []string{"--plan", handoffTarget}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			env, repo, fakeDir, record := newHandoffFixture(t, handoffFixtureOpts{plantWakes: true, plantSummary: true})
			code, out, stderr := runHandoff(t, env, tc.argv...)
			if code != 0 || stderr != "" {
				t.Fatalf("code=%d stderr=%q out=%q", code, stderr, out)
			}
			parsed, guidance := handoffPlanJSONLine(t, out)
			if guidance != "handoff plan: nothing was changed; run 'soho handoff "+handoffTarget+"' to do it" {
				t.Fatalf("the guidance line: %q", guidance)
			}
			if parsed["handoff"] != "planned" || parsed["session"] != handoffSession || parsed["from"] != handoffCaller || parsed["to"] != handoffTarget {
				t.Fatalf("plan JSON: %s", out)
			}
			summaryPath := filepath.Join(env["SOHO_DIR"], handoffSession, "handoff.json")
			if parsed["summary_path"] != summaryPath {
				t.Fatalf("summary_path: %v want %s", parsed["summary_path"], summaryPath)
			}
			if got := parsed["wakes_to_close"]; !reflect.DeepEqual(got, []any{handoffWakeTerm}) {
				t.Fatalf("wakes_to_close: %v", got)
			}
			if got := parsed["rearm"]; !reflect.DeepEqual(got, []any{"soho wait worker1 --wake --add"}) {
				t.Fatalf("rearm: %v", got)
			}
			children, ok := parsed["children"].([]any)
			if !ok || len(children) != 1 {
				t.Fatalf("children: %v", parsed["children"])
			}
			child, ok := children[0].(map[string]any)
			if !ok || child["name"] != "prwatch" || child["address"] != handoffChildTerm {
				t.Fatalf("child: %v", children[0])
			}
			if argv, _ := child["argv"].([]any); !reflect.DeepEqual(argv, []any{"node", "watch.js"}) {
				t.Fatalf("child argv: %v", child["argv"])
			}
			summary, ok := parsed["summary"].(map[string]any)
			if !ok {
				t.Fatalf("summary: %T %v", parsed["summary"], parsed["summary"])
			}
			if summary["session"] != handoffSession || summary["from"] != handoffCaller || summary["to"] != handoffTarget || summary["project_root"] != repo {
				t.Fatalf("summary header: %v", summary)
			}
			if ts, _ := summary["timestamp"].(float64); ts <= 0 {
				t.Fatalf("summary timestamp: %v", summary["timestamp"])
			}
			workers, _ := summary["workers"].([]any)
			if len(workers) != 2 {
				t.Fatalf("summary workers: %v", summary["workers"])
			}
			wakes, _ := summary["wakes"].([]any)
			if len(wakes) != 1 {
				t.Fatalf("summary wakes: %v", summary["wakes"])
			}
			if _, ok := summary["checklists"]; !ok {
				t.Fatalf("summary carries no checklists: %v", summary)
			}
			if !reflect.DeepEqual(summary["reports"], []any{"last-report-worker1"}) {
				t.Fatalf("summary reports: %v", summary["reports"])
			}
			// Nothing changed: the record is byte-identical, no summary
			// file exists and no mutating (or terminal-starting) hc call
			// was made — every recorded call is a read.
			assertHandoffUntouched(t, env, fakeDir, record)
			for _, call := range handoffCalls(t, fakeDir) {
				first := strings.Fields(call)[0]
				if first != "get" && first != "ls" {
					t.Fatalf("a non-read hc call under --plan: %s (all: %v)", call, handoffCalls(t, fakeDir))
				}
			}
			// The planted wake record stays exactly as planted.
			if data, err := os.ReadFile(filepath.Join(env["SOHO_DIR"], handoffSession, "wakes", handoffWakeTerm)); err != nil || string(data) != "worker1\n" {
				t.Fatalf("the wake record changed under --plan: %q %v", data, err)
			}
		})
	}
}

// TestHandoffPlanSummaryMatchesReal (E1 shape): the plan's summary equals
// the document the real handoff writes, apart from the timestamp and the
// project root (each fixture has its own repo).
func TestHandoffPlanSummaryMatchesReal(t *testing.T) {
	planEnv, planRepo, _, _ := newHandoffFixture(t, handoffFixtureOpts{plantWakes: true, plantSummary: true})
	code, out, stderr := runHandoff(t, planEnv, handoffTarget, "--plan")
	if code != 0 {
		t.Fatalf("plan: code=%d stderr=%q", code, stderr)
	}
	parsed, _ := handoffPlanJSONLine(t, out)
	planSummary, ok := parsed["summary"].(map[string]any)
	if !ok {
		t.Fatalf("plan summary: %v", parsed["summary"])
	}

	realEnv, realRepo, _, _ := newHandoffFixture(t, handoffFixtureOpts{plantWakes: true, plantSummary: true})
	code, _, stderr = runHandoff(t, realEnv, handoffTarget)
	if code != 0 {
		t.Fatalf("real handoff: code=%d stderr=%q", code, stderr)
	}
	data, err := os.ReadFile(filepath.Join(realEnv["SOHO_DIR"], handoffSession, "handoff.json"))
	if err != nil {
		t.Fatal(err)
	}
	var realSummary map[string]any
	if err := json.Unmarshal(data, &realSummary); err != nil {
		t.Fatalf("the real summary: %v: %s", err, data)
	}
	for _, summary := range []map[string]any{planSummary, realSummary} {
		delete(summary, "timestamp")
	}
	planSummary["project_root"] = "ROOT"
	realSummary["project_root"] = "ROOT"
	_ = planRepo
	_ = realRepo
	if !reflect.DeepEqual(planSummary, realSummary) {
		planJSON, _ := json.Marshal(planSummary)
		realJSON, _ := json.Marshal(realSummary)
		t.Fatalf("the plan summary drifts from the real one:\nplan: %s\nreal: %s", planJSON, realJSON)
	}
}

// handoffRefusalFixture builds one refusal scenario of
// TestHandoffCallerRefusals / TestHandoffTargetRefusals by name.
func handoffRefusalFixture(t *testing.T, name string) (platform.Env, string, []byte) {
	t.Helper()
	switch name {
	case "no-record":
		env, _, fakeDir, _ := newHandoffFixture(t, handoffFixtureOpts{noRecord: true})
		return env, fakeDir, nil
	case "unreadable-record":
		env, _, fakeDir, _ := newHandoffFixture(t, handoffFixtureOpts{})
		path := filepath.Join(env["SOHO_DIR"], handoffSession, "orchestrator.json")
		if err := os.WriteFile(path, []byte("{corrupt"), 0o600); err != nil {
			t.Fatal(err)
		}
		return env, fakeDir, nil
	case "record-names-another-terminal":
		env, _, fakeDir, record := newHandoffFixture(t, handoffFixtureOpts{recordTerminal: "telse"})
		return env, fakeDir, record
	case "target-is-the-caller":
		env, _, fakeDir, record := newHandoffFixture(t, handoffFixtureOpts{})
		return env, fakeDir, record
	case "target-not-live":
		env, _, fakeDir, record := newHandoffFixture(t, handoffFixtureOpts{
			targetGets: []fakecli.Rule{
				{Argv: []string{"get", handoffTarget, "--json"}, Stdout: `{"address":"tnew","state":"finished","status":{"app":"claude"}}`},
			},
		})
		return env, fakeDir, record
	case "target-is-a-worker":
		env, _, fakeDir, record := newHandoffFixture(t, handoffFixtureOpts{})
		rosterPath := filepath.Join(env["SOHO_DIR"], handoffSession, "agents.tsv")
		roster, err := os.ReadFile(rosterPath)
		if err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(rosterPath, append(roster, []byte("worker3\t"+handoffTarget+"\tclaude\timplementer\n")...), 0o600); err != nil {
			t.Fatal(err)
		}
		return env, fakeDir, record
	case "target-orchestrates-another-session":
		env, _, fakeDir, record := newHandoffFixture(t, handoffFixtureOpts{targetPrecheck: "hsOther", otherSessionRecord: true})
		return env, fakeDir, record
	case "target-other-project-root":
		other, err := filepath.EvalSymlinks(t.TempDir())
		if err != nil {
			t.Fatal(err)
		}
		git := exec.Command("git", "init", "-q")
		git.Dir = other
		if out, err := git.CombinedOutput(); err != nil {
			t.Fatalf("git init: %s: %v", out, err)
		}
		env, _, fakeDir, record := newHandoffFixture(t, handoffFixtureOpts{targetCwd: other})
		return env, fakeDir, record
	case "target-names-no-known-kind":
		env, _, fakeDir, record := newHandoffFixture(t, handoffFixtureOpts{targetApp: "zsh"})
		return env, fakeDir, record
	}
	t.Fatalf("unknown refusal scenario %q", name)
	return nil, "", nil
}

func handoffRefusalTarget(name string) string {
	if name == "target-is-the-caller" {
		return handoffCaller
	}
	return handoffTarget
}

// TestHandoffPlanRefusalsMatch (E2): every caller and target refusal of the
// real handoff answers byte-identically under --plan — same exit code, same
// stderr, empty stdout, nothing changed.
func TestHandoffPlanRefusalsMatch(t *testing.T) {
	for _, name := range []string{
		"no-record",
		"unreadable-record",
		"record-names-another-terminal",
		"target-is-the-caller",
		"target-not-live",
		"target-is-a-worker",
		"target-orchestrates-another-session",
		"target-other-project-root",
		"target-names-no-known-kind",
	} {
		t.Run(name, func(t *testing.T) {
			target := handoffRefusalTarget(name)
			env, fakeDir, record := handoffRefusalFixture(t, name)
			codeReal, outReal, errReal := runHandoff(t, env, target)
			if codeReal == 0 || outReal != "" {
				t.Fatalf("the real run was not a refusal: code=%d out=%q stderr=%q", codeReal, outReal, errReal)
			}
			assertHandoffUntouched(t, env, fakeDir, record)

			envPlan, fakeDirPlan, recordPlan := handoffRefusalFixture(t, name)
			codePlan, outPlan, errPlan := runHandoff(t, envPlan, target, "--plan")
			if codePlan != codeReal || outPlan != outReal || errPlan != errReal {
				t.Fatalf("plan diverges from the real refusal:\nplan: code=%d out=%q stderr=%q\nreal: code=%d out=%q stderr=%q",
					codePlan, outPlan, errPlan, codeReal, outReal, errReal)
			}
			assertHandoffUntouched(t, envPlan, fakeDirPlan, recordPlan)
		})
	}
}

// TestHandoffPlanFlagPositions (E3): an unknown flag is still a usage error
// (exit 2), before or after the terminal, and a bare --plan (no terminal)
// is a usage error too. The leading and trailing --plan happy paths are in
// TestHandoffPlanValidTarget.
func TestHandoffPlanFlagPositions(t *testing.T) {
	for _, tc := range []struct {
		name string
		argv []string
	}{
		{"unknown-flag-trailing", []string{handoffTarget, "--sideways"}},
		{"unknown-flag-leading", []string{"--sideways", handoffTarget}},
		{"plan-without-terminal", []string{"--plan"}},
		{"plan-twice", []string{handoffTarget, "--plan", "--plan"}},
		{"plan-twice-leading", []string{"--plan", "--plan", handoffTarget}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			env, _, fakeDir, record := newHandoffFixture(t, handoffFixtureOpts{plantWakes: true})
			code, out, stderr := runHandoff(t, env, tc.argv...)
			if code != 2 || out != "" || !strings.Contains(stderr, "handoff: usage: soho handoff <terminal> [--plan]") {
				t.Fatalf("code=%d out=%q stderr=%q", code, out, stderr)
			}
			assertHandoffUntouched(t, env, fakeDir, record)
		})
	}
}

// TestHandoffRearmArmsWakeInNewTerminal (E4): after a real handoff, one
// printed rearm command run from the target terminal (HC_TERMINAL_ID set to
// the target) arms a wake whose terminal.run caller is the target — the
// same recorded-run check the wake tests use — and the old caller's wake
// was closed through kill then rm recorded by the fake hc.
func TestHandoffRearmArmsWakeInNewTerminal(t *testing.T) {
	env, repo, fakeDir, _ := newHandoffFixture(t, handoffFixtureOpts{
		plantWakes: true,
		extraRules: []fakecli.Rule{
			// From the target the later session reads resolve the handed-off
			// session label. The fixture's three Call-numbered target reads
			// match first; this rule answers every get after them.
			{Argv: []string{"get", handoffTarget, "--json"}, Stdout: `{"address":"tnew","name":"neworch","state":"live","labels":{"soho.session":"hs"},"status":{"state":"working","app":"claude"}}`},
			{Argv: []string{"get", "wake-worker1", "--json"}, Code: 3, Stderr: `{"error":{"kind":"not_found","message":"no such terminal"}}`},
		},
	})
	code, out, stderr := runHandoff(t, env, handoffTarget)
	if code != 0 {
		t.Fatalf("the real handoff: code=%d stderr=%q", code, stderr)
	}
	parsed, _ := handoffPlanJSONLine(t, out)
	rearm, _ := parsed["rearm"].([]any)
	if len(rearm) != 1 {
		t.Fatalf("rearm: %v", parsed["rearm"])
	}
	rearmCmd, _ := rearm[0].(string)
	fields := strings.Fields(rearmCmd)
	if len(fields) < 2 || fields[0] != "soho" || fields[1] != "wait" {
		t.Fatalf("the rearm command: %q", rearmCmd)
	}

	// The old caller's wake was closed through kill then rm, and its record
	// is gone.
	callsBefore := handoffCalls(t, fakeDir)
	kill, rm := -1, -1
	for i, call := range callsBefore {
		if call == "kill "+handoffWakeTerm+" --json" {
			kill = i
		}
		if call == "rm "+handoffWakeTerm+" --json" {
			rm = i
		}
	}
	if kill < 0 || rm < 0 || kill > rm {
		t.Fatalf("the old caller's wake was not closed through kill then rm: %v", callsBefore)
	}
	if _, err := os.Stat(filepath.Join(env["SOHO_DIR"], handoffSession, "wakes", handoffWakeTerm)); !os.IsNotExist(err) {
		t.Fatalf("the closed wake's record remains: %v", err)
	}

	// Run the printed rearm from the target terminal, through the fixture's
	// fake hc connect (the init at the top of this file).
	rpcLog := filepath.Join(repo, "handoff-rpc.log")
	if err := os.WriteFile(filepath.Join(repo, handoffRPCControlFile), []byte(rpcLog+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	rearmEnv := env.Clone()
	rearmEnv["HC_TERMINAL_ID"] = handoffTarget
	code, out, stderr = runHandoffArgs(t, rearmEnv, fields[1:]...)
	if code != 0 {
		t.Fatalf("the rearm from the target: code=%d out=%q stderr=%q calls=%v", code, out, stderr, handoffCalls(t, fakeDir))
	}
	var arm map[string]any
	if err := json.Unmarshal([]byte(strings.TrimSpace(strings.Split(out, "\n")[0])), &arm); err != nil {
		t.Fatalf("the arming line %q: %v", out, err)
	}
	if arm["wake"] != "armed" || arm["terminal"] != "twake1" || arm["name"] != "wake-worker1" {
		t.Fatalf("the arming line: %v (stderr %q)", arm, stderr)
	}
	if agents, _ := arm["agents"].([]any); !reflect.DeepEqual(agents, []any{"worker1"}) {
		t.Fatalf("the arming agents: %v", arm["agents"])
	}

	raw, err := os.ReadFile(rpcLog)
	if err != nil {
		t.Fatalf("no terminal.run reached hc: %v (calls %v)", err, handoffCalls(t, fakeDir))
	}
	var params struct {
		Caller string            `json:"caller"`
		Name   string            `json:"name"`
		Labels map[string]string `json:"labels"`
		Argv   []string          `json:"argv"`
	}
	if err := json.Unmarshal([]byte(strings.TrimSpace(strings.Split(string(raw), "\n")[0])), &params); err != nil {
		t.Fatal(err)
	}
	if params.Caller != handoffTarget {
		t.Fatalf("the wake child was armed with caller %q, want the target %s", params.Caller, handoffTarget)
	}
	if params.Caller == handoffCaller {
		t.Fatalf("the wake child names the old caller %s as parent", handoffCaller)
	}
	if params.Name != "wake-worker1" || params.Labels["soho.session"] != handoffSession {
		t.Fatalf("the run params: %+v", params)
	}
	joinedArgv := strings.Join(params.Argv, " ")
	if !strings.Contains(joinedArgv, "wait worker1") || !strings.Contains(joinedArgv, "--observe") || strings.Contains(joinedArgv, "--wake") {
		t.Fatalf("the wake child argv: %q", joinedArgv)
	}
}

// TestHandoffPlanReadFailureChangesNothing pins the plan branch's read
// failure after the checks (here the terminal listing): exit 4, nothing on
// stdout, the "nothing was changed" suffix and no mutating call. The real
// path reports the same failure as exit 6, after the label and the record
// rewrite, so the two must not share the code.
func TestHandoffPlanReadFailureChangesNothing(t *testing.T) {
	env, _, fakeDir, record := newHandoffFixture(t, handoffFixtureOpts{plantWakes: true, listing: "not json"})
	code, out, stderr := runHandoff(t, env, handoffTarget, "--plan")
	if code != 4 || out != "" {
		t.Fatalf("code=%d want 4, out=%q stderr=%q", code, out, stderr)
	}
	if !strings.HasPrefix(stderr, "soho: handoff: the terminal listing failed (") || !strings.HasSuffix(stderr, "; nothing was changed\n") {
		t.Fatalf("stderr=%q", stderr)
	}
	assertHandoffUntouched(t, env, fakeDir, record)
}
