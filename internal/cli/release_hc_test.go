package cli

// DJA-604 2b-4/5: soho release under transport=hc. The fake-hc technique is
// the one the spawn and dispatch hc tests use (fakecli.Install on PATH plus
// SOHO_FAKECLI_CONFIG): the fake records every call in a JSONL log and
// answers with scripted JSON. A fake herdr is installed too and fails the
// test if it is ever called.

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/djalmajr/soho/internal/core"
	"github.com/djalmajr/soho/internal/hc"
	"github.com/djalmajr/soho/internal/hcbackend"
	"github.com/djalmajr/soho/internal/ompevents"
	"github.com/djalmajr/soho/internal/pishutdown"
	"github.com/djalmajr/soho/internal/platform"
	"github.com/djalmajr/soho/internal/taskreport"
	"github.com/djalmajr/soho/internal/testutil"
	"github.com/djalmajr/soho/internal/testutil/fakecli"
	"github.com/djalmajr/soho/internal/transport"
)

const (
	hcReleaseCaller     = `{"address":"t1","state":"live","labels":{"soho.session":"sX"}}`
	hcReleaseWorkerLive = `{"address":"t7","name":"worker","state":"live","turn":5,"reported":true,"status":{"state":"idle"}}`
)

type releaseHcFixture struct {
	root  string
	state string
	sd    string
	bin   string
	env   platform.Env
	ctx   *core.Config
	rules []fakecli.Rule
}

// newReleaseHcFixture sets up a release for transport=hc in root: the
// caller terminal t1 of session sX, the fixture state dir (sd is
// <state>/sX, the session standing in for the workspace under hc), the
// worker roster row (its pane field is the hc address t7, created by this
// skill), the fake herdr, and the fake hc rules the test names.
func newReleaseHcFixture(t *testing.T, rules []fakecli.Rule) *releaseHcFixture {
	t.Helper()
	root := t.TempDir()
	state, bin := filepath.Join(root, "state"), filepath.Join(root, "bin")
	home, conf := filepath.Join(root, "home"), filepath.Join(root, "conf")
	sd := filepath.Join(state, "sX")
	for _, dir := range []string{state, filepath.Join(sd, "wait"), home, conf, bin} {
		if err := os.MkdirAll(dir, 0o700); err != nil {
			t.Fatal(err)
		}
	}
	t.Chdir(root)
	roster := "# name\tpane\tkind\trole\tfamily\tcreated_pane\tcwd\tstarted\tmodel\tapprovals\troles\tlane\tmode\targs\teffort\nworker\tt7\tcodex\timplementer\topenai\t1\t" + root + "\tnow\tgpt-5\ttask\timplementer\t\t\t--no-daemon\thigh\n"
	if err := os.WriteFile(filepath.Join(sd, "agents.tsv"), []byte(roster), 0o600); err != nil {
		t.Fatal(err)
	}
	all := append([]fakecli.Rule{
		{Argv: []string{"get", "t1", "--json"}, ArgvPrefix: true, Stdout: hcReleaseCaller},
	}, rules...)
	if _, err := fakecli.Install(t, bin, "hc", all); err != nil {
		t.Fatal(err)
	}
	if _, err := fakecli.Install(t, bin, "herdr", nil); err != nil {
		t.Fatal(err)
	}
	env := platform.Env{
		"PATH": bin, "HOME": home, "USERPROFILE": home, "XDG_CONFIG_HOME": conf,
		"TMPDIR": root, "SOHO_FAKECLI_CONFIG": bin,
		// The fake hc/herdr binaries are re-executions of this test binary.
		// Under -race their default atexit sleep is about one second per
		// call, which breaks the managed sequence's short bounds. Pass the
		// repository's standard race options to every child.
		"GORACE":   fakecli.RaceOptions([]string{"GORACE=" + testutil.HostRaceOptions()}),
		"SOHO_DIR": state, "SOHO_TRANSPORT": "hc", "HC_TERMINAL_ID": "t1",
		"SOHO_LANES": "off", "SOHO_WAIT_POLL_MS": "50",
	}
	return &releaseHcFixture{root: root, state: state, sd: sd, bin: bin, env: env, ctx: &core.Config{Entries: map[string]core.ConfigEntry{}}, rules: all}
}

// useControlledHcLaunches keeps the real hc client, the record parser and the
// hc backend in the release delivery path and replaces only the fake-process
// round trips of this fixture: each hc call is answered in-process from the
// fixture's own script, with the rules, per-argv call counters, exit codes
// and streams fakecli applies, and is still logged to hc.calls.jsonl in
// order. The launch recovery, the request and receipt validation, the files
// and the roster, index and report assertions are unchanged; only the child
// launches (whose race-instrumented startup eats the managed-close budget on
// loaded hosts) are scripted.
func (f *releaseHcFixture) useControlledHcLaunches(t *testing.T) {
	t.Helper()
	for _, rule := range f.rules {
		if rule.AnyArgs || rule.WaitFile != "" || rule.Signal != "" || rule.Delay != 0 {
			t.Fatalf("unsupported controlled release hc rule: %+v", rule)
		}
	}
	log, err := os.OpenFile(filepath.Join(f.bin, "hc.calls.jsonl"), os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0o600)
	if err != nil {
		t.Fatal(err)
	}
	oldServices := newReleaseServices
	t.Cleanup(func() {
		newReleaseServices = oldServices
		if err := log.Close(); err != nil {
			t.Error(err)
		}
	})
	calls := json.NewEncoder(log)
	numbers := make(map[string]int)
	newReleaseServices = func(env platform.Env) transport.Services {
		if env.Get("SOHO_TRANSPORT") != "hc" {
			t.Fatal("controlled release launcher requires transport=hc")
		}
		client := hc.New(env)
		client.Launch = func(ctx context.Context, _ platform.Env, argv ...string) platform.RunResult {
			if err := ctx.Err(); err != nil {
				return platform.RunResult{Error: err.Error()}
			}
			if err := calls.Encode(fakecli.Call{Argv: argv, Cwd: f.root}); err != nil {
				t.Fatal(err)
			}
			key := strings.Join(argv, "\x00")
			numbers[key]++
			for _, rule := range f.rules {
				matches := slices.Equal(argv, rule.Argv) ||
					(rule.ArgvPrefix && len(argv) >= len(rule.Argv) && slices.Equal(argv[:len(rule.Argv)], rule.Argv))
				if !matches || (rule.Call != 0 && rule.Call != numbers[key]) {
					continue
				}
				code := rule.Code
				return platform.RunResult{Status: &code, Stdout: rule.Stdout + string(rule.StdoutBytes), Stderr: rule.Stderr + string(rule.StderrBytes)}
			}
			t.Fatalf("no controlled release hc rule for %q", argv)
			return platform.RunResult{}
		}
		return hcbackend.NewWithClient(env, client)
	}
}

func (f *releaseHcFixture) run(t *testing.T, args ...string) (int, string, string) {
	t.Helper()
	oldOut, oldErr := platform.Stdout, platform.Stderr
	var out, stderr bytes.Buffer
	platform.Stdout, platform.Stderr = &out, &stderr
	code := func() int {
		defer func() { platform.Stdout, platform.Stderr = oldOut, oldErr }()
		return Run(append([]string{"release"}, args...), f.env)
	}()
	return code, out.String(), stderr.String()
}

func (f *releaseHcFixture) hcCalls(t *testing.T) []fakecli.Call {
	t.Helper()
	calls, err := fakecli.ReadCalls(filepath.Join(f.bin, "hc.calls.jsonl"))
	if err != nil {
		if os.IsNotExist(err) {
			return nil
		}
		t.Fatal(err)
	}
	return calls
}

// assertHcNeverTouchedHerdr fails the test when the fake herdr recorded any
// call: under transport=hc the release must reach the worker only through
// hc.
func (f *releaseHcFixture) assertHcNeverTouchedHerdr(t *testing.T) {
	t.Helper()
	if _, err := os.Stat(filepath.Join(f.bin, "herdr.calls.jsonl")); err == nil {
		calls, _ := fakecli.ReadCalls(filepath.Join(f.bin, "herdr.calls.jsonl"))
		t.Fatalf("herdr was called: %#v", calls)
	}
}

// hcCallIndexes returns the indexes of the recorded calls whose argv starts
// with the given prefix.
func hcCallIndexes(calls []fakecli.Call, prefix []string) []int {
	indexes := []int{}
	for i, c := range calls {
		if len(c.Argv) < len(prefix) {
			continue
		}
		match := true
		for j := range prefix {
			if c.Argv[j] != prefix[j] {
				match = false
				break
			}
		}
		if match {
			indexes = append(indexes, i)
		}
	}
	return indexes
}

// addReleaseHcReport records the worker's report pointer and, when not
// pointerOnly, writes the report file under it.
func addReleaseHcReport(t *testing.T, f *releaseHcFixture, pointerOnly bool) string {
	t.Helper()
	report := filepath.Join(f.sd, "reports", "worker.md")
	if err := os.MkdirAll(filepath.Dir(report), 0o700); err != nil {
		t.Fatal(err)
	}
	if !pointerOnly {
		if err := os.WriteFile(report, []byte("done\n"), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.WriteFile(core.LastReportPath(f.sd, "worker"), []byte(report+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	return report
}

// TestReleaseHcCloseIdleWorkerWithReport is acceptance (a): release --close
// of an idle worker with its report — kill and rm are recorded, the
// terminal line is printed, the roster row is gone, the task pointer is
// retired, and no herdr call is made.
func TestReleaseHcCloseIdleWorkerWithReport(t *testing.T) {
	f := newReleaseHcFixture(t, []fakecli.Rule{
		{Argv: []string{"get", "worker", "--json"}, ArgvPrefix: true, Stdout: hcReleaseWorkerLive},
		// The new typed address read must find this unmanaged codex worker
		// before the generic kill/rm path is allowed to proceed.
		{Argv: []string{"get", "t7", "--json"}, ArgvPrefix: true, Stdout: workerExitLiveRecord("codex")},
		{Argv: []string{"kill", "t7", "--json"}, ArgvPrefix: true, Stdout: `{"address":"t7","state":"finished"}`},
		{Argv: []string{"rm", "t7", "--json"}, ArgvPrefix: true, Stdout: `{"removed":"t7"}`},
	})
	report := addReleaseHcReport(t, f, false)
	writeTaskPointer(t, f.sd, "worker", report, report)
	code, out, errText := f.run(t, "worker", "--close")
	if code != 0 {
		t.Fatalf("code=%d out=%s stderr=%s", code, out, errText)
	}
	if !strings.Contains(out, "closed terminal t7\n") {
		t.Fatalf("stdout=%q, want the closed terminal line", out)
	}
	if strings.Contains(errText, "stays open") {
		t.Fatalf("stderr=%q, --close must not print the stays-open line", errText)
	}
	if row := core.RosterLine(f.sd, "worker"); row != "" {
		t.Fatalf("roster row kept: %q", row)
	}
	// kill then rm, in order, no other worker call.
	kills := hcCallIndexes(f.hcCalls(t), []string{"kill", "t7"})
	rms := hcCallIndexes(f.hcCalls(t), []string{"rm", "t7"})
	if len(kills) != 1 || len(rms) != 1 || rms[0] < kills[0] {
		t.Fatalf("kill/rm calls: kills=%v rms=%v calls=%#v", kills, rms, f.hcCalls(t))
	}
	// The task pointer is retired: current cleared, the report in history.
	pointer := taskreport.ReadTaskReportPointer(f.sd, "worker")
	if pointer == nil {
		t.Fatal("task pointer was removed instead of retired")
	}
	if current, _ := pointer.Get("current"); current != "" {
		t.Fatalf("pointer current=%v, want retired (empty)", current)
	}
	f.assertHcNeverTouchedHerdr(t)
}

// TestReleaseHcCloseFailureKeepsRosterAndReport is acceptance (b): the
// close fails — exit 4 with the terminal line, the roster and the report
// kept.
func TestReleaseHcCloseFailureKeepsRosterAndReport(t *testing.T) {
	f := newReleaseHcFixture(t, []fakecli.Rule{
		{Argv: []string{"get", "worker", "--json"}, ArgvPrefix: true, Stdout: hcReleaseWorkerLive},
		{Argv: []string{"kill", "t7", "--json"}, ArgvPrefix: true, Code: 1, Stderr: `{"error":{"kind":"refused","message":"the program is busy"}}`},
		{Argv: []string{"get", "t7", "--json"}, ArgvPrefix: true, Stdout: hcReleaseWorkerLive},
	})
	addReleaseHcReport(t, f, false)
	code, out, errText := f.run(t, "worker", "--close")
	if code != 4 {
		t.Fatalf("code=%d out=%s stderr=%s", code, out, errText)
	}
	if want := "release: could not close the terminal t7 of 'worker'; the roster and report were kept; retry release --close"; !strings.Contains(errText, want) {
		t.Fatalf("stderr=%q, want %q", errText, want)
	}
	if row := core.RosterLine(f.sd, "worker"); row == "" {
		t.Fatal("roster row was removed on a failed close")
	}
	if _, err := os.ReadFile(core.LastReportPath(f.sd, "worker")); err != nil {
		t.Fatalf("last-report pointer lost: %v", err)
	}
	if _, err := os.ReadFile(filepath.Join(f.sd, "reports", "worker.md")); err != nil {
		t.Fatalf("report lost: %v", err)
	}
	if rms := hcCallIndexes(f.hcCalls(t), []string{"rm", "t7"}); len(rms) != 0 {
		t.Fatalf("rm after a failed kill: %#v", f.hcCalls(t))
	}
	f.assertHcNeverTouchedHerdr(t)
}

// TestReleaseHcFinishedRecordIsNotClosed: under hc a close is kill plus
// rm, so a terminal whose program finished but whose record was not
// removed is not closed — the release fails and keeps the roster, the
// herdr "already gone" fallback does not apply.
func TestReleaseHcFinishedRecordIsNotClosed(t *testing.T) {
	finished := `{"address":"t7","name":"worker","state":"finished","exit_code":0,"reason":"killed"}`
	for _, tc := range []struct {
		name  string
		rules []fakecli.Rule
	}{
		{name: "kill ok, rm fails", rules: []fakecli.Rule{
			{Argv: []string{"kill", "t7", "--json"}, ArgvPrefix: true, Stdout: finished},
			{Argv: []string{"rm", "t7", "--json"}, ArgvPrefix: true, Code: 1, Stderr: `{"error":{"kind":"internal","message":"rm failed"}}`},
		}},
		{name: "kill fails", rules: []fakecli.Rule{
			{Argv: []string{"kill", "t7", "--json"}, ArgvPrefix: true, Code: 1, Stderr: `{"error":{"kind":"refused","message":"the program is busy"}}`},
		}},
	} {
		tc := tc
		t.Run(tc.name, func(t *testing.T) {
			rules := append([]fakecli.Rule{
				{Argv: []string{"get", "worker", "--json"}, ArgvPrefix: true, Stdout: hcReleaseWorkerLive},
			}, tc.rules...)
			rules = append(rules, fakecli.Rule{Argv: []string{"get", "t7", "--json"}, ArgvPrefix: true, Stdout: finished})
			f := newReleaseHcFixture(t, rules)
			addReleaseHcReport(t, f, false)
			code, out, errText := f.run(t, "worker", "--close")
			if code != 4 {
				t.Fatalf("code=%d out=%s stderr=%s", code, out, errText)
			}
			if strings.Contains(out, "closed terminal") {
				t.Fatalf("stdout=%q reports a close that did not remove the record", out)
			}
			if row := core.RosterLine(f.sd, "worker"); row == "" {
				t.Fatal("roster row was removed though the terminal record stayed")
			}
			if _, err := os.ReadFile(core.LastReportPath(f.sd, "worker")); err != nil {
				t.Fatalf("last-report pointer lost: %v", err)
			}
			f.assertHcNeverTouchedHerdr(t)
		})
	}
}

// TestReleaseHcWorkingWorkerWithoutReportIsRefused is acceptance (c): a
// working worker that has not written its report takes the existing
// refusal (exit 3), with no kill and no rm.
func TestReleaseHcWorkingWorkerWithoutReportIsRefused(t *testing.T) {
	working := `{"address":"t7","name":"worker","state":"live","turn":5,"reported":true,"status":{"state":"working"}}`
	f := newReleaseHcFixture(t, []fakecli.Rule{
		{Argv: []string{"get", "worker", "--json"}, ArgvPrefix: true, Stdout: working},
	})
	addReleaseHcReport(t, f, true)
	code, out, errText := f.run(t, "worker", "--close")
	if code != 3 {
		t.Fatalf("code=%d out=%s stderr=%s", code, out, errText)
	}
	if !strings.Contains(errText, "is still working and has not written") {
		t.Fatalf("stderr=%q, want the working refusal", errText)
	}
	if row := core.RosterLine(f.sd, "worker"); row == "" {
		t.Fatal("roster row was removed on the refusal")
	}
	for _, verb := range []string{"kill", "rm"} {
		if indexes := hcCallIndexes(f.hcCalls(t), []string{verb, "t7"}); len(indexes) != 0 {
			t.Fatalf("%s calls on the refusal: %#v", verb, f.hcCalls(t))
		}
	}
	f.assertHcNeverTouchedHerdr(t)
}

// TestReleaseHcWithoutCloseKeepsTheTerminal is acceptance (d): a release
// without --close keeps the terminal running outside the roster — no kill
// or rm, the row removed, the terminal registered for the orphan commands,
// no layout call, no herdr call.
func TestReleaseHcWithoutCloseKeepsTheTerminal(t *testing.T) {
	f := newReleaseHcFixture(t, []fakecli.Rule{
		{Argv: []string{"get", "worker", "--json"}, ArgvPrefix: true, Stdout: hcReleaseWorkerLive},
		{Argv: []string{"ls", "--label", "soho.session=sX", "--json"}, ArgvPrefix: true, Stdout: `{"terminals":[]}`},
	})
	addReleaseHcReport(t, f, false)
	code, out, errText := f.run(t, "worker")
	if code != 0 {
		t.Fatalf("code=%d out=%s stderr=%s", code, out, errText)
	}
	if row := core.RosterLine(f.sd, "worker"); row != "" {
		t.Fatalf("roster row kept: %q", row)
	}
	if !strings.Contains(errText, "soho: release: terminal t7 stays open outside the roster; close it later with: soho release worker --close") {
		t.Fatalf("stderr=%q, want the terminal stays-open line", errText)
	}
	for _, verb := range []string{"kill", "rm"} {
		if indexes := hcCallIndexes(f.hcCalls(t), []string{verb, "t7"}); len(indexes) != 0 {
			t.Fatalf("%s calls without --close: %#v", verb, f.hcCalls(t))
		}
	}
	// The terminal is registered for the orphan commands, unchanged from
	// the herdr path.
	registry, err := os.ReadFile(filepath.Join(f.sd, "released-panes.tsv"))
	if err != nil {
		t.Fatalf("released-panes registry missing: %v", err)
	}
	if !strings.Contains(string(registry), "worker\tt7\t") {
		t.Fatalf("registry=%q, want the worker terminal row", registry)
	}
	f.assertHcNeverTouchedHerdr(t)
}

// TestReleaseHcRegistryKeepsAFinishedTerminal: the released-panes
// registry prunes a row only when its terminal record is removed (hc get
// exits 3). A terminal whose program finished but whose record remains
// still holds its name and waits for its rm, so recording another release
// keeps its row.
func TestReleaseHcRegistryKeepsAFinishedTerminal(t *testing.T) {
	f := newReleaseHcFixture(t, []fakecli.Rule{
		{Argv: []string{"get", "worker", "--json"}, ArgvPrefix: true, Stdout: hcReleaseWorkerLive},
		{Argv: []string{"ls", "--label", "soho.session=sX", "--json"}, ArgvPrefix: true, Stdout: `{"terminals":[]}`},
		{Argv: []string{"get", "t9", "--json"}, ArgvPrefix: true, Stdout: `{"address":"t9","name":"older","state":"finished","exit_code":0,"reason":"exited"}`},
		{Argv: []string{"get", "t8", "--json"}, ArgvPrefix: true, Code: 3, Stderr: `{"error":{"kind":"not_found","message":"no such terminal"}}`},
	})
	registry := filepath.Join(f.sd, "released-panes.tsv")
	seed := "# name\tpane\tkind\treleased\nolder\tt9\tcodex\t2026-10-31T00:00:00Z\nremoved\tt8\tcodex\t2026-10-31T00:00:00Z\n"
	if err := os.WriteFile(registry, []byte(seed), 0o600); err != nil {
		t.Fatal(err)
	}
	addReleaseHcReport(t, f, false)
	if code, out, errText := f.run(t, "worker"); code != 0 {
		t.Fatalf("code=%d out=%s stderr=%s", code, out, errText)
	}
	data, err := os.ReadFile(registry)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(data), "older\tt9\t") {
		t.Fatalf("registry=%q, want the finished terminal t9 kept", data)
	}
	if strings.Contains(string(data), "removed\tt8\t") {
		t.Fatalf("registry=%q, want the removed terminal t8 pruned", data)
	}
	if !strings.Contains(string(data), "worker\tt7\t") {
		t.Fatalf("registry=%q, want the released worker t7 recorded", data)
	}
	f.assertHcNeverTouchedHerdr(t)
}

// TestReleaseHcFailedGetIsRefused is acceptance (e): a get that fails is
// the hc-named refusal (exit 4), with the roster kept.
func TestReleaseHcFailedGetIsRefused(t *testing.T) {
	f := newReleaseHcFixture(t, []fakecli.Rule{
		{Argv: []string{"get", "worker", "--json"}, ArgvPrefix: true, Code: 1, Stderr: `{"error":{"kind":"permission_denied","message":"denied"}}`},
	})
	addReleaseHcReport(t, f, true)
	code, out, errText := f.run(t, "worker", "--close")
	if code != 4 {
		t.Fatalf("code=%d out=%s stderr=%s", code, out, errText)
	}
	want := "agent 'worker': hc get failed (hc exited 1: permission_denied: denied). Refusing to release; the worker may still be live. Retry when hc answers, or pass --force."
	if !strings.Contains(errText, want) {
		t.Fatalf("stderr=%q, want %q", errText, want)
	}
	if row := core.RosterLine(f.sd, "worker"); row == "" {
		t.Fatal("roster row was removed on the refusal")
	}
	if strings.Contains(errText, "herdr agent get failed") {
		// The herdr wording must not leak into the hc refusal.
		t.Fatalf("stderr=%q, the hc refusal must name hc, not herdr", errText)
	}
	f.assertHcNeverTouchedHerdr(t)
}

// TestReleaseHcOrphanClosesTheTerminal is the orphan path (decision 6)
// under hc: a name not in the roster but in the released-panes registry,
// live in the session — release --close reads the session (List) and the
// worker (Get), closes through Runtime.Close, and forgets the registry row.
func TestReleaseHcOrphanClosesTheTerminal(t *testing.T) {
	sessionLS := `{"terminals":[` +
		`{"address":"t1","name":"orchestrator","state":"live","turn":1,"reported":true,"status":{"state":"idle"}},` +
		`{"address":"t7","name":"worker","state":"live","turn":9,"reported":true,"status":{"state":"idle"}}` +
		`]}`
	f := newReleaseHcFixture(t, []fakecli.Rule{
		{Argv: []string{"ls", "--label", "soho.session=sX", "--json"}, ArgvPrefix: true, Stdout: sessionLS},
		{Argv: []string{"get", "worker", "--json"}, ArgvPrefix: true, Stdout: hcReleaseWorkerLive},
		{Argv: []string{"get", "t7", "--json"}, ArgvPrefix: true, Stdout: workerExitLiveRecord("codex")},
		{Argv: []string{"kill", "t7", "--json"}, ArgvPrefix: true, Stdout: `{"address":"t7","state":"finished"}`},
		{Argv: []string{"rm", "t7", "--json"}, ArgvPrefix: true, Stdout: `{"removed":"t7"}`},
	})
	// The roster has no worker row: only the released-panes registry does.
	if err := os.WriteFile(filepath.Join(f.sd, "agents.tsv"), []byte("# name\tpane\tkind\trole\tfamily\tcreated_pane\tcwd\tstarted\tmodel\tapprovals\troles\tlane\tmode\targs\teffort\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(f.sd, "released-panes.tsv"), []byte("# name\tpane\tkind\treleased\nworker\tt7\tcodex\t2026-10-31T00:00:00Z\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	code, out, errText := f.run(t, "worker", "--close")
	if code != 0 {
		t.Fatalf("code=%d out=%s stderr=%s", code, out, errText)
	}
	if want := "released worker (terminal t7 closed; it was no longer in the roster)\n"; !strings.Contains(out, want) {
		t.Fatalf("stdout=%q, want %q", out, want)
	}
	kills := hcCallIndexes(f.hcCalls(t), []string{"kill", "t7"})
	rms := hcCallIndexes(f.hcCalls(t), []string{"rm", "t7"})
	if len(kills) != 1 || len(rms) != 1 || rms[0] < kills[0] {
		t.Fatalf("kill/rm calls: kills=%v rms=%v", kills, rms)
	}
	// The registry row is forgotten.
	registry, err := os.ReadFile(filepath.Join(f.sd, "released-panes.tsv"))
	if err != nil {
		t.Fatalf("registry missing after the orphan close: %v", err)
	}
	if strings.Contains(string(registry), "worker\tt7\t") {
		t.Fatalf("registry row kept: %q", registry)
	}
	f.assertHcNeverTouchedHerdr(t)
}

// Managed Pi close fixtures. The fake hc record for t7 is live on the first
// departure read and a normal finished exit on the second, so a removal is
// provable only after the callback and the raw record agree.

const managedPiFinished = `{"address":"t7","name":"worker","state":"finished","reason":"exited","exit_code":0,"signal":null}`

func managedReleaseRules() []fakecli.Rule {
	return []fakecli.Rule{
		{Argv: []string{"get", "worker", "--json"}, ArgvPrefix: true, Stdout: hcReleaseWorkerLive},
		{Argv: []string{"get", "t7", "--json"}, ArgvPrefix: true, Call: 1, Stdout: hcReleaseWorkerLive},
		{Argv: []string{"get", "t7", "--json"}, ArgvPrefix: true, Call: 2, Stdout: managedPiFinished},
		{Argv: []string{"get", "t7", "--json"}, ArgvPrefix: true, Stdout: managedPiFinished},
		{Argv: []string{"rm", "t7", "--json"}, ArgvPrefix: true, Stdout: `{"removed":"t7"}`},
	}
}

func addManagedPiChannel(t *testing.T, f *releaseHcFixture, address string) *pishutdown.Launch {
	t.Helper()
	launch, err := pishutdown.Prepare(f.sd)
	if err != nil {
		t.Fatal(err)
	}
	setManagedPiIdentity(t, launch, address)
	if err := pishutdown.RecordLaunch(f.sd, address, launch); err != nil {
		t.Fatal(err)
	}
	return launch
}

func setManagedPiIdentity(t *testing.T, launch *pishutdown.Launch, address string) {
	t.Helper()
	identity := pishutdown.Identity{
		Version: pishutdown.Version, LaunchID: launch.LaunchID,
		SessionID: "pi-session-1", Nonce: "nonce-1", TerminalID: address,
	}
	b, err := json.Marshal(identity)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(launch.Dir, "identity.json"), b, 0600); err != nil {
		t.Fatal(err)
	}
}

func answerManagedRequest(t *testing.T, launch *pishutdown.Launch) {
	t.Helper()
	stop := make(chan struct{})
	go func() {
		for {
			select {
			case <-stop:
				return
			default:
			}
			b, err := os.ReadFile(filepath.Join(launch.Dir, "request.json"))
			if err == nil {
				var req pishutdown.RequestRecord
				if json.Unmarshal(b, &req) == nil && req.RequestID != "" {
					receipt := pishutdown.Receipt{
						Version: req.Version, LaunchID: req.LaunchID, SessionID: req.SessionID,
						Nonce: req.Nonce, TerminalID: req.TerminalID, RequestID: req.RequestID,
						State: "completed",
					}
					rb, err := json.Marshal(receipt)
					// A failed publish is observed and retried on the
					// next tick: a release that never sees the receipt
					// fails its own assertion, never this write.
					if err == nil && publishManagedReceipt(launch.Dir, rb) == nil {
						return
					}
				}
			}
			time.Sleep(5 * time.Millisecond)
		}
	}()
	t.Cleanup(func() { close(stop) })
}

// publishManagedReceipt models the real extension's publisher
// (internal/pishutdown/pi_shutdown.ts): the receipt is created exclusively
// with a restricted mode and renamed over the final entry, so the waiting
// release never observes a partially written receipt and a failed publish
// returns an error to the caller instead of leaving a truncated file.
func publishManagedReceipt(dir string, body []byte) error {
	tmp, err := os.CreateTemp(dir, "receipt.json.tmp-")
	if err != nil {
		return err
	}
	name := tmp.Name()
	if _, err := tmp.Write(body); err != nil {
		tmp.Close()
		os.Remove(name)
		return err
	}
	if err := tmp.Close(); err != nil {
		os.Remove(name)
		return err
	}
	if err := os.Rename(name, filepath.Join(dir, "receipt.json")); err != nil {
		os.Remove(name)
		return err
	}
	return nil
}

func rewriteHcRuleStdout(t *testing.T, f *releaseHcFixture, index int, stdout string) {
	t.Helper()
	path := filepath.Join(f.bin, "hc.json")
	b, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	var script map[string]any
	if err := json.Unmarshal(b, &script); err != nil {
		t.Fatal(err)
	}
	rules, ok := script["rules"].([]any)
	if !ok || index >= len(rules) {
		t.Fatalf("hc script has no rule %d", index)
	}
	rule, ok := rules[index].(map[string]any)
	if !ok {
		t.Fatalf("hc rule %d is not an object", index)
	}
	rule["stdout"] = stdout
	// Keep the fixture's snapshot (the source of the controlled launcher)
	// in sync with the on-disk fakecli script.
	if index >= len(f.rules) {
		t.Fatalf("fixture rule snapshot has no rule %d", index)
	}
	f.rules[index].Stdout = stdout
	updated, err := json.Marshal(script)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, updated, 0600); err != nil {
		t.Fatal(err)
	}
}

func setReleaseHcKind(t *testing.T, f *releaseHcFixture, kind string) {
	t.Helper()
	path := filepath.Join(f.sd, "agents.tsv")
	b, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	lines := strings.Split(strings.TrimSuffix(string(b), "\n"), "\n")
	for i, line := range lines {
		if strings.HasPrefix(line, "worker\t") {
			fields := strings.Split(line, "\t")
			fields[2] = kind
			lines[i] = strings.Join(fields, "\t")
		}
	}
	if err := os.WriteFile(path, []byte(strings.Join(lines, "\n")+"\n"), 0600); err != nil {
		t.Fatal(err)
	}
}

func releaseRecordWithArgv(address string, argv []string) string {
	obj := map[string]any{
		"address": address, "name": "worker", "state": "live", "turn": 5,
		"reported": true, "status": map[string]any{"state": "idle"}, "argv": argv,
	}
	b, _ := json.Marshal(obj)
	return string(b)
}

// removeManagedIndex deletes only the index entry, leaving the launch asset
// and directory in place, the way the independent lost-index fixture does.
func removeManagedIndex(t *testing.T, sd, address string) {
	t.Helper()
	dir := filepath.Join(sd, "pishutdown")
	entries, err := os.ReadDir(dir)
	if err != nil {
		t.Fatal(err)
	}
	removed := 0
	for _, entry := range entries {
		if !entry.IsDir() && strings.HasSuffix(entry.Name(), ".json") {
			if err := os.Remove(filepath.Join(dir, entry.Name())); err != nil {
				t.Fatal(err)
			}
			removed++
		}
	}
	if removed != 1 {
		t.Fatalf("expected one index entry for %s, removed %d", address, removed)
	}
}

func shortManagedBounds(f *releaseHcFixture) {
	f.env["SOHO_PI_CLOSE_DEADLINE_MS"] = "500"
	f.env["SOHO_PI_CLOSE_POLL_MS"] = "20"
}

func TestReleaseHcManagedPiClosesAfterCallbackAndNormalExit(t *testing.T) {
	skipUnlessManagedPiIndexReadable(t)
	f := newReleaseHcFixture(t, managedReleaseRules())
	// Use controlled hc replies within the managed deadline while exercising
	// the request and receipt on the filesystem.
	f.useControlledHcLaunches(t)
	setReleaseHcKind(t, f, "pi")
	addReleaseHcReport(t, f, false)
	launch := addManagedPiChannel(t, f, "t7")
	answerManagedRequest(t, launch)
	shortManagedBounds(f)
	code, out, errText := f.run(t, "worker", "--close")
	if code != 0 {
		t.Fatalf("code=%d out=%s stderr=%s", code, out, errText)
	}
	if !strings.Contains(out, "closed terminal t7\n") {
		t.Fatalf("stdout=%q, want the closed terminal line", out)
	}
	rms := hcCallIndexes(f.hcCalls(t), []string{"rm", "t7"})
	if kills := hcCallIndexes(f.hcCalls(t), []string{"kill", "t7"}); len(kills) != 0 || len(rms) != 1 {
		t.Fatalf("managed close must not kill: kills=%v rms=%v", kills, rms)
	}
	if _, err := pishutdown.LookupLaunch(f.sd, "t7"); !errors.Is(err, pishutdown.ErrNotManaged) {
		t.Fatalf("launch index kept after confirmed removal: %v", err)
	}
	if row := core.RosterLine(f.sd, "worker"); row != "" {
		t.Fatalf("roster row kept: %q", row)
	}
	f.assertHcNeverTouchedHerdr(t)
}

func TestReleaseHcManagedPiTimeoutKeepsWorker(t *testing.T) {
	skipUnlessManagedPiIndexReadable(t)
	rules := managedReleaseRules()
	rules[2] = fakecli.Rule{Argv: []string{"get", "t7", "--json"}, ArgvPrefix: true, Stdout: hcReleaseWorkerLive}
	rules[3] = rules[2]
	f := newReleaseHcFixture(t, rules)
	setReleaseHcKind(t, f, "pi")
	addReleaseHcReport(t, f, false)
	addManagedPiChannel(t, f, "t7")
	f.env["SOHO_PI_CLOSE_DEADLINE_MS"] = "200"
	f.env["SOHO_PI_CLOSE_POLL_MS"] = "20"
	code, _, errText := f.run(t, "worker", "--close")
	if code != 4 || !strings.Contains(errText, "deadline") {
		t.Fatalf("code=%d stderr=%s, want deadline failure", code, errText)
	}
	if !strings.Contains(errText, "retry release --close") {
		t.Fatalf("a transient deadline must keep the retry hint: %q", errText)
	}
	if kills := hcCallIndexes(f.hcCalls(t), []string{"kill", "t7"}); len(kills) != 0 {
		t.Fatalf("timeout must not kill: %v", kills)
	}
	if rms := hcCallIndexes(f.hcCalls(t), []string{"rm", "t7"}); len(rms) != 0 {
		t.Fatalf("timeout must not remove: %v", rms)
	}
	if row := core.RosterLine(f.sd, "worker"); row == "" {
		t.Fatal("roster row was removed on timeout")
	}
	if _, err := pishutdown.LookupLaunch(f.sd, "t7"); err != nil {
		t.Fatalf("index was removed on timeout: %v", err)
	}
}

func TestReleaseHcManagedPiMismatchedIdentityKeepsWorker(t *testing.T) {
	skipUnlessManagedPiIndexReadable(t)
	rules := managedReleaseRules()
	rules[2] = fakecli.Rule{Argv: []string{"get", "t7", "--json"}, ArgvPrefix: true, Stdout: hcReleaseWorkerLive}
	rules[3] = rules[2]
	f := newReleaseHcFixture(t, rules)
	setReleaseHcKind(t, f, "pi")
	addReleaseHcReport(t, f, false)
	launch := addManagedPiChannel(t, f, "t7")
	setManagedPiIdentity(t, launch, "t-other")
	shortManagedBounds(f)
	code, _, errText := f.run(t, "worker", "--close")
	if code != 4 || !strings.Contains(errText, "unavailable") {
		t.Fatalf("code=%d stderr=%s, want unavailable failure", code, errText)
	}
	if kills := hcCallIndexes(f.hcCalls(t), []string{"kill", "t7"}); len(kills) != 0 {
		t.Fatalf("stale identity must not kill: %v", kills)
	}
	if row := core.RosterLine(f.sd, "worker"); row == "" {
		t.Fatal("roster row was removed on stale identity")
	}
	if _, err := pishutdown.LookupLaunch(f.sd, "t7"); err != nil {
		t.Fatalf("index was removed on stale identity: %v", err)
	}
}

func TestReleaseHcManagedPiAbnormalExitKeepsWorker(t *testing.T) {
	skipUnlessManagedPiIndexReadable(t)
	rules := managedReleaseRules()
	rules[2] = fakecli.Rule{Argv: []string{"get", "t7", "--json"}, ArgvPrefix: true, Stdout: `{"address":"t7","state":"finished","reason":"killed","exit_code":0}`}
	rules[3] = rules[2]
	f := newReleaseHcFixture(t, rules)
	setReleaseHcKind(t, f, "pi")
	addReleaseHcReport(t, f, false)
	launch := addManagedPiChannel(t, f, "t7")
	answerManagedRequest(t, launch)
	shortManagedBounds(f)
	code, _, errText := f.run(t, "worker", "--close")
	if code != 4 || !strings.Contains(errText, "abnormally") {
		t.Fatalf("code=%d stderr=%s, want abnormal-exit failure", code, errText)
	}
	if kills := hcCallIndexes(f.hcCalls(t), []string{"kill", "t7"}); len(kills) != 0 {
		t.Fatalf("abnormal exit must not kill: %v", kills)
	}
	if rms := hcCallIndexes(f.hcCalls(t), []string{"rm", "t7"}); len(rms) != 0 {
		t.Fatalf("abnormal exit must not remove: %v", rms)
	}
}

func TestReleaseHcManagedPiAlreadyFinishedRemovesWithoutHook(t *testing.T) {
	skipUnlessManagedPiIndexReadable(t)
	rules := managedReleaseRules()
	rules[1] = fakecli.Rule{Argv: []string{"get", "t7", "--json"}, ArgvPrefix: true, Call: 1, Stdout: managedPiFinished}
	f := newReleaseHcFixture(t, rules)
	setReleaseHcKind(t, f, "pi")
	addReleaseHcReport(t, f, false)
	addManagedPiChannel(t, f, "t7")
	shortManagedBounds(f)
	code, out, errText := f.run(t, "worker", "--close")
	if code != 0 || !strings.Contains(out, "closed terminal t7\n") {
		t.Fatalf("code=%d out=%s stderr=%s", code, out, errText)
	}
	if kills := hcCallIndexes(f.hcCalls(t), []string{"kill", "t7"}); len(kills) != 0 {
		t.Fatalf("pre-finished terminal must not be killed: %v", kills)
	}
	if rms := hcCallIndexes(f.hcCalls(t), []string{"rm", "t7"}); len(rms) != 1 {
		t.Fatalf("pre-finished terminal should be removed once: %v", rms)
	}
	if _, err := pishutdown.LookupLaunch(f.sd, "t7"); !errors.Is(err, pishutdown.ErrNotManaged) {
		t.Fatalf("index kept after removal: %v", err)
	}
}

func TestReleaseHcManagedPiMissingRecordIsAlreadyGone(t *testing.T) {
	skipUnlessManagedPiIndexReadable(t)
	rules := managedReleaseRules()
	rules[1] = fakecli.Rule{Argv: []string{"get", "t7", "--json"}, ArgvPrefix: true, Call: 1, Code: 3, Stderr: `{"error":{"kind":"not_found","message":"no such terminal"}}`}
	f := newReleaseHcFixture(t, rules)
	setReleaseHcKind(t, f, "pi")
	addReleaseHcReport(t, f, false)
	addManagedPiChannel(t, f, "t7")
	shortManagedBounds(f)
	code, out, errText := f.run(t, "worker", "--close")
	if code != 0 || !strings.Contains(out, "closed terminal t7\n") {
		t.Fatalf("code=%d out=%s stderr=%s", code, out, errText)
	}
	if kills := hcCallIndexes(f.hcCalls(t), []string{"kill", "t7"}); len(kills) != 0 {
		t.Fatalf("missing terminal must not be killed: %v", kills)
	}
	if rms := hcCallIndexes(f.hcCalls(t), []string{"rm", "t7"}); len(rms) != 0 {
		t.Fatalf("missing terminal needs no rm: %v", rms)
	}
	if _, err := pishutdown.LookupLaunch(f.sd, "t7"); !errors.Is(err, pishutdown.ErrNotManaged) {
		t.Fatalf("index kept for an already-gone terminal: %v", err)
	}
}

func TestReleaseHcManagedPiForceUsesHardClose(t *testing.T) {
	skipUnlessManagedPiIndexReadable(t)
	f := newReleaseHcFixture(t, []fakecli.Rule{
		{Argv: []string{"get", "worker", "--json"}, ArgvPrefix: true, Stdout: hcReleaseWorkerLive},
		{Argv: []string{"kill", "t7", "--json"}, ArgvPrefix: true, Stdout: `{"address":"t7","state":"finished"}`},
		{Argv: []string{"rm", "t7", "--json"}, ArgvPrefix: true, Stdout: `{"removed":"t7"}`},
	})
	setReleaseHcKind(t, f, "pi")
	addReleaseHcReport(t, f, false)
	addManagedPiChannel(t, f, "t7")
	shortManagedBounds(f)
	code, out, errText := f.run(t, "worker", "--close", "--force")
	if code != 0 {
		t.Fatalf("code=%d out=%s stderr=%s", code, out, errText)
	}
	kills := hcCallIndexes(f.hcCalls(t), []string{"kill", "t7"})
	rms := hcCallIndexes(f.hcCalls(t), []string{"rm", "t7"})
	if len(kills) != 1 || len(rms) != 1 || rms[0] < kills[0] {
		t.Fatalf("force must use hard close: kills=%v rms=%v", kills, rms)
	}
	if _, err := pishutdown.LookupLaunch(f.sd, "t7"); !errors.Is(err, pishutdown.ErrNotManaged) {
		t.Fatalf("index kept after confirmed force removal: %v", err)
	}
}

func TestReleaseHcManagedPiOrphanClose(t *testing.T) {
	skipUnlessManagedPiIndexReadable(t)
	for _, test := range []struct {
		name      string
		force     bool
		args      []string
		wantKills int
	}{
		{name: "managed", args: []string{"worker", "--close"}},
		{name: "forced", force: true, args: []string{"worker", "--close", "--force"}, wantKills: 1},
	} {
		t.Run(test.name, func(t *testing.T) {
			sessionLS := `{"terminals":[` +
				`{"address":"t1","name":"orchestrator","state":"live","turn":1,"reported":true,"status":{"state":"idle"}},` +
				`{"address":"t7","name":"worker","state":"live","turn":9,"reported":true,"status":{"state":"idle"}}` +
				`]}`
			f := newReleaseHcFixture(t, append([]fakecli.Rule{
				{Argv: []string{"ls", "--label", "soho.session=sX", "--json"}, ArgvPrefix: true, Stdout: sessionLS},
				{Argv: []string{"kill", "t7", "--json"}, ArgvPrefix: true, Stdout: `{"address":"t7","state":"finished"}`},
			}, managedReleaseRules()...))
			if err := os.WriteFile(filepath.Join(f.sd, "agents.tsv"), []byte("# name\tpane\tkind\trole\tfamily\tcreated_pane\tcwd\tstarted\tmodel\tapprovals\troles\tlane\tmode\targs\teffort\n"), 0600); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(filepath.Join(f.sd, "released-panes.tsv"), []byte("# name\tpane\tkind\treleased\nworker\tt7\tpi\t2026-11-27T00:00:00Z\n"), 0600); err != nil {
				t.Fatal(err)
			}
			launch := addManagedPiChannel(t, f, "t7")
			if !test.force {
				answerManagedRequest(t, launch)
			}
			shortManagedBounds(f)
			code, out, errText := f.run(t, test.args...)
			if code != 0 {
				t.Fatalf("code=%d out=%s stderr=%s", code, out, errText)
			}
			if want := "released worker (terminal t7 closed; it was no longer in the roster)\n"; !strings.Contains(out, want) {
				t.Fatalf("stdout=%q, want %q", out, want)
			}
			if kills := hcCallIndexes(f.hcCalls(t), []string{"kill", "t7"}); len(kills) != test.wantKills {
				t.Fatalf("orphan close got kills %v, want %d calls", kills, test.wantKills)
			}
			if _, err := pishutdown.LookupLaunch(f.sd, "t7"); !errors.Is(err, pishutdown.ErrNotManaged) {
				t.Fatalf("index kept after orphan removal: %v", err)
			}
			if _, err := os.Lstat(launch.Dir); !os.IsNotExist(err) {
				t.Fatalf("channel kept after orphan removal: %v", err)
			}
			registry, err := os.ReadFile(filepath.Join(f.sd, "released-panes.tsv"))
			if err != nil || strings.Contains(string(registry), "worker\tt7\t") {
				t.Fatalf("released-panes row kept: %q err=%v", registry, err)
			}
		})
	}
}

// TestReleaseHcGuardedCommandsKeepTheHerdrWording is the negative control:
// under transport=herdr the same fixture's lines keep the pane wording
// (the hc branches must not leak into the herdr path). The herdr-path
// release tests in release_test.go pin the full behavior; this pins the
// two lines this slice touches.
// TestManagedPiRequiresTypedDeparture replays the independent review
// control through the public release CLI: only an explicitly null signal and
// a numeric zero exit code, on both the observation and the final pre-remove
// read, authorize a removal.
func TestReleaseHcManagedPiLostIndexStillCloses(t *testing.T) {
	skipUnlessManagedPiIndexReadable(t)
	f := newReleaseHcFixture(t, managedReleaseRules())
	setReleaseHcKind(t, f, "pi")
	addReleaseHcReport(t, f, false)
	launch := addManagedPiChannel(t, f, "t7")
	argv := []string{"/bin/pi", "-e", filepath.Join(f.sd, "pishutdown-"+launch.LaunchID, "extension.ts")}
	rewriteHcRuleStdout(t, f, 2, releaseRecordWithArgv("t7", argv))
	removeManagedIndex(t, f.sd, "t7")
	if got, managed := pishutdown.ManagedLaunchIDFromArgv(argv, f.sd); !managed || got != launch.LaunchID {
		t.Fatalf("fixture marker id=%q managed=%t, want %q", got, managed, launch.LaunchID)
	}
	if fields := strings.Split(core.RosterLine(f.sd, "worker"), "\t"); len(fields) < 3 || fields[2] != "pi" {
		t.Fatalf("fixture kind=%v, want pi", fields)
	}
	answerManagedRequest(t, launch)
	shortManagedBounds(f)
	code, out, errText := f.run(t, "worker", "--close")
	if code != 0 || !strings.Contains(out, "closed terminal t7\n") {
		t.Fatalf("code=%d out=%s stderr=%s calls=%#v", code, out, errText, f.hcCalls(t))
	}
	calls := f.hcCalls(t)
	if kills := hcCallIndexes(calls, []string{"kill", "t7"}); len(kills) != 0 {
		t.Fatalf("lost index must not kill: %v", kills)
	}
	if rms := hcCallIndexes(calls, []string{"rm", "t7"}); len(rms) != 1 {
		t.Fatalf("want one rm after verified recovery: %v", rms)
	}
	if _, err := pishutdown.LookupLaunch(f.sd, "t7"); !errors.Is(err, pishutdown.ErrNotManaged) {
		t.Fatalf("index should stay absent: %v", err)
	}
	if _, err := os.Lstat(launch.AssetPath); !os.IsNotExist(err) {
		t.Fatalf("owned launch asset after successful recovery: %v", err)
	}

}

func TestReleaseHcManagedPiLostIndexWithoutCallbackRefuses(t *testing.T) {
	skipUnlessManagedPiIndexReadable(t)
	f := newReleaseHcFixture(t, managedReleaseRules())
	setReleaseHcKind(t, f, "pi")
	addReleaseHcReport(t, f, false)
	launch := addManagedPiChannel(t, f, "t7")
	argv := []string{"/bin/pi", "-e", filepath.Join(f.sd, "pishutdown-"+launch.LaunchID, "extension.ts")}
	rewriteHcRuleStdout(t, f, 2, releaseRecordWithArgv("t7", argv))
	// Confirmation stays live so no hook/departure can be claimed.
	rewriteHcRuleStdout(t, f, 3, releaseRecordWithArgv("t7", argv))
	rewriteHcRuleStdout(t, f, 4, releaseRecordWithArgv("t7", argv))
	removeManagedIndex(t, f.sd, "t7")
	f.env["SOHO_PI_CLOSE_DEADLINE_MS"] = "200"
	f.env["SOHO_PI_CLOSE_POLL_MS"] = "20"
	code, _, errText := f.run(t, "worker", "--close")
	if code != 4 || !strings.Contains(errText, "deadline") {
		t.Fatalf("code=%d stderr=%s, want deadline refusal", code, errText)
	}
	calls := f.hcCalls(t)
	if kills := hcCallIndexes(calls, []string{"kill", "t7"}); len(kills) != 0 {
		t.Fatalf("refusal must not kill: %v", kills)
	}
	if rms := hcCallIndexes(calls, []string{"rm", "t7"}); len(rms) != 0 {
		t.Fatalf("refusal must not remove: %v", rms)
	}
	if row := core.RosterLine(f.sd, "worker"); row == "" {
		t.Fatal("roster row was removed on refusal")
	}
}

func TestReleaseHcManagedPiLostIndexMalformedMarkerRefuses(t *testing.T) {
	skipUnlessManagedPiIndexReadable(t)
	f := newReleaseHcFixture(t, managedReleaseRules())
	setReleaseHcKind(t, f, "pi")
	addReleaseHcReport(t, f, false)
	launch := addManagedPiChannel(t, f, "t7")
	asset := filepath.Join(f.sd, "pishutdown-"+launch.LaunchID, "extension.ts")
	argv := []string{"/bin/pi", "-e", asset, "-e", asset}
	rewriteHcRuleStdout(t, f, 2, releaseRecordWithArgv("t7", argv))
	removeManagedIndex(t, f.sd, "t7")
	shortManagedBounds(f)
	code, _, errText := f.run(t, "worker", "--close")
	if code != 4 || !strings.Contains(errText, "ambiguous") {
		t.Fatalf("code=%d stderr=%s, want ambiguous-marker refusal", code, errText)
	}
	calls := f.hcCalls(t)
	if kills := hcCallIndexes(calls, []string{"kill", "t7"}); len(kills) != 0 || len(hcCallIndexes(calls, []string{"rm", "t7"})) != 0 {
		t.Fatalf("ambiguous marker must not reach destructive close: %#v", calls)
	}
}

func TestReleaseHcManagedPiMalformedIndexRefuses(t *testing.T) {
	f := newReleaseHcFixture(t, managedReleaseRules())
	setReleaseHcKind(t, f, "pi")
	addReleaseHcReport(t, f, false)
	launch := addManagedPiChannel(t, f, "t7")
	argv := []string{"/bin/pi", "-e", filepath.Join(f.sd, "pishutdown-"+launch.LaunchID, "extension.ts")}
	rewriteHcRuleStdout(t, f, 2, releaseRecordWithArgv("t7", argv))
	entries, err := os.ReadDir(filepath.Join(f.sd, "pishutdown"))
	if err != nil || len(entries) != 1 {
		t.Fatalf("index entries=%v err=%v", entries, err)
	}
	index := filepath.Join(f.sd, "pishutdown", entries[0].Name())
	if err := os.WriteFile(index, []byte("{malformed"), 0600); err != nil {
		t.Fatal(err)
	}
	shortManagedBounds(f)
	code, _, errText := f.run(t, "worker", "--close")
	if code != 4 || !strings.Contains(errText, "launch index") {
		t.Fatalf("code=%d stderr=%s, want malformed-index refusal", code, errText)
	}
	calls := f.hcCalls(t)
	if kills := hcCallIndexes(calls, []string{"kill", "t7"}); len(kills) != 0 || len(hcCallIndexes(calls, []string{"rm", "t7"})) != 0 {
		t.Fatalf("malformed index must not reach destructive close: %#v", calls)
	}
}

// It runs on Windows too: every pi worker that soho opens there has no index
// entry (SOH-979).
func TestReleaseHcGenuineUnindexedLegacyPiUsesHardClose(t *testing.T) {
	f := newReleaseHcFixture(t, []fakecli.Rule{
		{Argv: []string{"get", "worker", "--json"}, ArgvPrefix: true, Stdout: hcReleaseWorkerLive},
		{Argv: []string{"get", "t7", "--json"}, ArgvPrefix: true, Stdout: releaseRecordWithArgv("t7", []string{"/bin/pi", "--model", "old"})},
		{Argv: []string{"kill", "t7", "--json"}, ArgvPrefix: true, Stdout: `{"address":"t7","state":"finished"}`},
		{Argv: []string{"rm", "t7", "--json"}, ArgvPrefix: true, Stdout: `{"removed":"t7"}`},
	})
	setReleaseHcKind(t, f, "pi")
	addReleaseHcReport(t, f, false)
	code, out, errText := f.run(t, "worker", "--close")
	if code != 0 || !strings.Contains(out, "closed terminal t7\n") {
		t.Fatalf("code=%d out=%s stderr=%s", code, out, errText)
	}
	kills := hcCallIndexes(f.hcCalls(t), []string{"kill", "t7"})
	rms := hcCallIndexes(f.hcCalls(t), []string{"rm", "t7"})
	if len(kills) != 1 || len(rms) != 1 || rms[0] < kills[0] {
		t.Fatalf("legacy Pi must keep kill+rm: kills=%v rms=%v", kills, rms)
	}
}

func TestReleaseHcDetachedManagedPiLostIndexStillCloses(t *testing.T) {
	skipUnlessManagedPiIndexReadable(t)
	sessionLS := `{"terminals":[` +
		`{"address":"t1","name":"orchestrator","state":"live","turn":1,"reported":true,"status":{"state":"idle"}},` +
		`{"address":"t7","name":"worker","state":"live","turn":9,"reported":true,"status":{"state":"idle"}}` +
		`]}`
	f := newReleaseHcFixture(t, append([]fakecli.Rule{
		{Argv: []string{"ls", "--label", "soho.session=sX", "--json"}, ArgvPrefix: true, Stdout: sessionLS},
	}, managedReleaseRules()...))
	f.useControlledHcLaunches(t)
	if err := os.WriteFile(filepath.Join(f.sd, "agents.tsv"), []byte("# name\tpane\tkind\trole\tfamily\tcreated_pane\tcwd\tstarted\tmodel\tapprovals\troles\tlane\tmode\targs\teffort\n"), 0600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(f.sd, "released-panes.tsv"), []byte("# name\tpane\tkind\treleased\nworker\tt7\tpi\t2026-11-27T00:00:00Z\n"), 0600); err != nil {
		t.Fatal(err)
	}
	launch := addManagedPiChannel(t, f, "t7")
	argv := []string{"/bin/pi", "-e", filepath.Join(f.sd, "pishutdown-"+launch.LaunchID, "extension.ts")}
	rewriteHcRuleStdout(t, f, 3, releaseRecordWithArgv("t7", argv))
	removeManagedIndex(t, f.sd, "t7")
	answerManagedRequest(t, launch)
	shortManagedBounds(f)
	code, out, errText := f.run(t, "worker", "--close")
	if code != 0 || !strings.Contains(out, "released worker (terminal t7 closed; it was no longer in the roster)\n") {
		t.Fatalf("code=%d out=%s stderr=%s", code, out, errText)
	}
	calls := f.hcCalls(t)
	if kills := hcCallIndexes(calls, []string{"kill", "t7"}); len(kills) != 0 {
		t.Fatalf("detached lost index must not kill: %v", kills)
	}
	if rms := hcCallIndexes(calls, []string{"rm", "t7"}); len(rms) != 1 {
		t.Fatalf("detached lost index should remove once: %v", rms)
	}
}

func TestReleaseHcManagedPiVanishedRecordRecommendsRetry(t *testing.T) {
	skipUnlessManagedPiIndexReadable(t)
	rules := managedReleaseRules()
	rules[2] = fakecli.Rule{Argv: []string{"get", "t7", "--json"}, ArgvPrefix: true, Call: 2, Code: 3, Stderr: `{"error":{"kind":"not_found","message":"no such terminal"}}`}
	rules[3] = rules[2]
	f := newReleaseHcFixture(t, rules)
	setReleaseHcKind(t, f, "pi")
	report := addReleaseHcReport(t, f, false)
	launch := addManagedPiChannel(t, f, "t7")
	answerManagedRequest(t, launch)
	shortManagedBounds(f)
	code, _, errText := f.run(t, "worker", "--close")
	if code != 4 {
		t.Fatalf("code=%d stderr=%s, want managed refusal", code, errText)
	}
	if !strings.Contains(errText, "disappeared") || !strings.Contains(errText, "retry release --close") {
		t.Fatalf("vanished exact record must be transient: %q", errText)
	}
	if strings.Contains(errText, "--force") {
		t.Fatalf("vanished exact record must not escalate to force: %q", errText)
	}
	calls := f.hcCalls(t)
	if kills := hcCallIndexes(calls, []string{"kill", "t7"}); len(kills) != 0 || len(hcCallIndexes(calls, []string{"rm", "t7"})) != 0 {
		t.Fatalf("vanished record must not reach destructive close: %#v", calls)
	}
	if core.RosterLine(f.sd, "worker") == "" {
		t.Fatal("roster row was removed")
	}
	if _, err := os.Stat(report); err != nil {
		t.Fatalf("report was removed: %v", err)
	}
}

func TestReleaseHcManagedPiDefinitiveCrashPublicOutput(t *testing.T) {
	skipUnlessManagedPiIndexReadable(t)
	crashed := `{"address":"t7","state":"finished","reason":"exited","exit_code":1,"signal":null}`
	rules := managedReleaseRules()
	rules[2].Stdout = crashed
	rules[3].Stdout = crashed
	f := newReleaseHcFixture(t, rules)
	setReleaseHcKind(t, f, "pi")
	report := addReleaseHcReport(t, f, false)
	launch := addManagedPiChannel(t, f, "t7")
	answerManagedRequest(t, launch)
	shortManagedBounds(f)
	code, _, errText := f.run(t, "worker", "--close")
	if code != 4 {
		t.Fatalf("code=%d stderr=%s, want managed refusal", code, errText)
	}
	if !strings.Contains(errText, "exit 1") || !strings.Contains(errText, "--force") {
		t.Fatalf("diagnostic must show the numeric exit and the explicit force path: %q", errText)
	}
	if strings.Contains(errText, "retry release --close") {
		t.Fatalf("a definitive crash cannot be cleared by retrying: %q", errText)
	}
	calls := f.hcCalls(t)
	if kills := hcCallIndexes(calls, []string{"kill", "t7"}); len(kills) != 0 || len(hcCallIndexes(calls, []string{"rm", "t7"})) != 0 {
		t.Fatalf("definitive crash must not reach destructive close: %#v", calls)
	}
	if core.RosterLine(f.sd, "worker") == "" {
		t.Fatal("roster row was removed")
	}
	if _, err := os.Stat(report); err != nil {
		t.Fatalf("report was removed: %v", err)
	}
}

func TestManagedPiRequiresTypedDeparture(t *testing.T) {
	skipUnlessManagedPiIndexReadable(t)
	const normal = `{"address":"t7","state":"finished","reason":"exited","exit_code":0,"signal":null}`
	const signaled = `{"address":"t7","state":"finished","reason":"exited","exit_code":0,"signal":9}`
	const missingSignal = `{"address":"t7","state":"finished","reason":"exited","exit_code":0}`
	const stringExit = `{"address":"t7","state":"finished","reason":"exited","exit_code":"0","signal":null}`
	for _, tc := range []struct {
		name, observation, confirmation string
		want                            int
	}{
		{"matching-normal", normal, normal, 0},
		{"numeric-signal", signaled, signaled, 4},
		{"missing-signal", missingSignal, missingSignal, 4},
		{"exit-code-string", stringExit, stringExit, 4},
		{"recheck-became-signaled", normal, signaled, 4},
	} {
		t.Run(tc.name, func(t *testing.T) {
			rules := managedReleaseRules()
			rules[2].Stdout = tc.observation
			rules[3].Stdout = tc.confirmation
			f := newReleaseHcFixture(t, rules)
			f.useControlledHcLaunches(t)
			setReleaseHcKind(t, f, "pi")
			addReleaseHcReport(t, f, false)
			launch := addManagedPiChannel(t, f, "t7")
			answerManagedRequest(t, launch)
			shortManagedBounds(f)
			code, _, stderr := f.run(t, "worker", "--close")
			calls := f.hcCalls(t)
			kills := hcCallIndexes(calls, []string{"kill", "t7"})
			removes := hcCallIndexes(calls, []string{"rm", "t7"})
			kept := core.RosterLine(f.sd, "worker") != ""
			_, indexErr := pishutdown.LookupLaunch(f.sd, "t7")
			wantRemoval := tc.want == 0
			if code != tc.want || len(kills) != 0 || (len(removes) == 1) != wantRemoval || kept == wantRemoval || (indexErr == nil) == wantRemoval {
				t.Fatalf("exit=%d want=%d kills=%d removes=%d roster_kept=%t index_kept=%t stderr=%q", code, tc.want, len(kills), len(removes), kept, indexErr == nil, stderr)
			}
		})
	}
}

func TestReleaseHcGuardedCommandsKeepTheHerdrWording(t *testing.T) {
	t.Run("unavailable refusal names herdr", func(t *testing.T) {
		f := newReleaseFixture(t, "", `{"error":{"code":"permission_denied","message":"not allowed"}}`)
		addReleaseReport(t, f.state, "worker", true)
		r := f.run(t, "worker", "--close")
		if r.code != 4 || !strings.Contains(r.stderr, "herdr agent get failed") || strings.Contains(r.stderr, "hc get failed") {
			t.Fatalf("code=%d stderr=%q, want the herdr-named refusal", r.code, r.stderr)
		}
	})
	t.Run("close success keeps the pane line", func(t *testing.T) {
		f := newReleaseFixture(t, "", "")
		addReleaseReport(t, f.state, "worker", false)
		r := f.run(t, "worker", "--close")
		if r.code != 0 || !strings.Contains(r.stdout, "closed pane p-worker\n") || strings.Contains(r.stdout, "closed terminal") {
			t.Fatalf("code=%d stdout=%q, want the herdr pane line", r.code, r.stdout)
		}
	})
}

func TestReleaseHcLostPiIndexRequiresDecodableArgv(t *testing.T) {
	for _, item := range []struct{ name, raw string }{
		{"absent", ""},
		{"null", ",\"argv\":null"},
		{"wrong-type", ",\"argv\":\"pi\""},
		{"malformed-element", ",\"argv\":[\"/bin/pi\",9]"},
	} {
		t.Run(item.name, func(t *testing.T) {
			live := strings.TrimSuffix(hcReleaseWorkerLive, "}") + item.raw + "}"
			f := newReleaseHcFixture(t, []fakecli.Rule{
				{Argv: []string{"get", "worker", "--json"}, ArgvPrefix: true, Stdout: hcReleaseWorkerLive},
				{Argv: []string{"get", "t7", "--json"}, ArgvPrefix: true, Stdout: live},
				{Argv: []string{"kill", "t7", "--json"}, ArgvPrefix: true, Stdout: "{\"address\":\"t7\",\"state\":\"finished\"}"},
				{Argv: []string{"rm", "t7", "--json"}, ArgvPrefix: true, Stdout: "{\"removed\":\"t7\"}"},
			})
			setReleaseHcKind(t, f, "pi")
			addReleaseHcReport(t, f, false)
			launch := addManagedPiChannel(t, f, "t7")
			removeManagedIndex(t, f.sd, "t7")
			shortManagedBounds(f)
			code, _, stderr := f.run(t, "worker", "--close")
			calls := f.hcCalls(t)
			kills := hcCallIndexes(calls, []string{"kill", "t7"})
			removes := hcCallIndexes(calls, []string{"rm", "t7"})
			_, assetErr := os.Stat(launch.AssetPath)
			if code != 4 || len(kills) != 0 || len(removes) != 0 || core.RosterLine(f.sd, "worker") == "" || assetErr != nil {
				t.Fatalf("exit=%d kills=%d removes=%d asset_err=%v roster_kept=%t stderr=%q", code, len(kills), len(removes),
					assetErr, core.RosterLine(f.sd, "worker") != "", stderr)
			}
		})
	}
}

func TestReleaseHcUnconfirmedOMPRemovalKeepsObserver(t *testing.T) {
	for _, orphan := range []bool{false, true} {
		name := "roster"
		if orphan {
			name = "released_pane"
		}
		t.Run(name, func(t *testing.T) {
			f := newReleaseHcFixture(t, []fakecli.Rule{
				{Argv: []string{"ls", "--label", "soho.session=sX", "--json"}, ArgvPrefix: true, Stdout: `{"terminals":[{"address":"t7","name":"worker","state":"live","reported":true,"status":{"state":"idle"}}]}`},
				{Argv: []string{"get", "worker", "--json"}, ArgvPrefix: true, Stdout: hcReleaseWorkerLive},
				{Argv: []string{"get", "t7", "--json"}, ArgvPrefix: true, Stdout: hcReleaseWorkerLive},
				{Argv: []string{"kill", "t7", "--json"}, ArgvPrefix: true, Stdout: `{"address":"t7","state":"finished"}`},
				{Argv: []string{"rm", "t7", "--json"}, ArgvPrefix: true, Code: 1, Stderr: `{"error":{"kind":"internal","message":"rm failed"}}`},
			})
			rowPath := filepath.Join(f.sd, "agents.tsv")
			if orphan {
				if err := os.WriteFile(rowPath, []byte("# name\tpane\tkind\n"), 0o600); err != nil {
					t.Fatal(err)
				}
				rowPath = filepath.Join(f.sd, "released-panes.tsv")
				row := strings.Replace(releasedRow("worker", "t7"), "\tgrok\t", "\tomp\t", 1)
				if err := os.WriteFile(rowPath, []byte("# name\tpane\tkind\treleased\n"+row+"\n"), 0o600); err != nil {
					t.Fatal(err)
				}
			} else {
				setReleaseHcKind(t, f, "omp")
			}
			report := addReleaseHcReport(t, f, false)
			observer, events := writeOMPEventGeneration(t, f.sd, ompEventGeneration)
			writeOMPEventBindingFor(t, f.sd, "worker", ompEventGeneration)

			code, out, stderr := f.run(t, "worker", "--close")
			if code != 4 || out != "" || !strings.Contains(stderr, "could not close the terminal t7") {
				t.Fatalf("release exit=%d stdout=%q stderr=%q", code, out, stderr)
			}
			if calls := callsTo(f.hcCalls(t), "rm", "t7", "--json"); len(calls) != 1 {
				t.Fatalf("expected one failed removal, got %#v", calls)
			}
			row, err := os.ReadFile(rowPath)
			if err != nil || !strings.Contains(string(row), "worker\tt7\tomp\t") {
				t.Fatalf("release did not preserve the OMP row: %q (%v)", row, err)
			}
			for _, path := range []string{observer, events, ompevents.StatePath(f.sd, "worker"), report} {
				if _, err := os.Stat(path); err != nil {
					t.Errorf("release did not preserve %s: %v", path, err)
				}
			}
		})
	}
}

func TestReleaseHcOMPIgnoresStalePiChannelAtSameAddress(t *testing.T) {
	skipUnlessManagedPiIndexReadable(t)
	f := newReleaseHcFixture(t, []fakecli.Rule{
		{Argv: []string{"get", "worker", "--json"}, ArgvPrefix: true, Stdout: hcReleaseWorkerLive},
		{Argv: []string{"get", "t7", "--json"}, ArgvPrefix: true, Stdout: hcReleaseWorkerLive},
		{Argv: []string{"kill", "t7", "--json"}, ArgvPrefix: true, Stdout: `{"address":"t7","state":"finished"}`},
		{Argv: []string{"rm", "t7", "--json"}, ArgvPrefix: true, Stdout: `{"removed":"t7"}`},
	})
	setReleaseHcKind(t, f, "omp")
	addReleaseHcReport(t, f, false)
	stale := addManagedPiChannel(t, f, "t7")
	shortManagedBounds(f)

	code, out, stderr := f.run(t, "worker", "--close")
	if code != 0 || !strings.Contains(out, "closed terminal t7") || core.RosterLine(f.sd, "worker") != "" {
		t.Fatalf("release exit=%d stdout=%q stderr=%q", code, out, stderr)
	}
	calls := f.hcCalls(t)
	if len(callsTo(calls, "kill", "t7", "--json")) != 1 || len(callsTo(calls, "rm", "t7", "--json")) != 1 {
		t.Fatalf("expected close of the exact OMP terminal: %#v", calls)
	}
	if indexed, err := pishutdown.LookupLaunch(f.sd, "t7"); err != nil || indexed.AssetPath != stale.AssetPath {
		t.Fatalf("release changed the unrelated Pi index: %#v (%v)", indexed, err)
	}
	if _, err := os.Stat(stale.AssetPath); err != nil {
		t.Fatalf("release removed the unrelated Pi asset: %v", err)
	}
}
