package wait

// SOH-996: a wait is killed while a child terminal runs a Verify: or Hard
// verify: line, and the next run meets the name that child still holds. The
// fake Core keeps terminals by name, state and parent, as the native one does.

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/djalmajr/soho/internal/briefverify"
	"github.com/djalmajr/soho/internal/core"
	"github.com/djalmajr/soho/internal/jsonjs"
	"github.com/djalmajr/soho/internal/platform"
	"github.com/djalmajr/soho/internal/transport"
)

type retryTerminal struct {
	name, parent, address string
	finished              bool
	run                   transport.ChildRun
}

// retryCore is the fake Core. A launch number in kill ends the wait there:
// the terminal stays live and the panic unwinds the wait, which drops its
// lock as the end of the process does.
type retryCore struct {
	fakeVerifyRuntime
	terminals []*retryTerminal
	runs      []transport.ChildRun
	kill      int
	// before runs ahead of launch n, counted from 1.
	before func(n int)
	// full answers every launch with a conflict; unknown makes the reply of
	// every launch the unknown outcome.
	full, unknown bool
}

type retryKilled struct{}

func (c *retryCore) find(name string) *retryTerminal {
	for _, term := range c.terminals {
		if term.name == name {
			return term
		}
	}
	return nil
}

func (c *retryCore) names() []string {
	names := []string{}
	for _, term := range c.terminals {
		names = append(names, term.name)
	}
	return names
}

func (c *retryCore) launched() []string {
	names := []string{}
	for _, run := range c.runs {
		names = append(names, run.Name)
	}
	return names
}

// end writes the gate's result of one terminal and finishes it.
func (c *retryCore) end(term *retryTerminal, exit int) {
	for _, file := range [][2]string{
		{".stdout", "hello\n"},
		{".stderr", ""},
		{".result.json", fmt.Sprintf(`{"native_exit":%d,"wait_joined":true}`, exit)},
	} {
		if err := os.WriteFile(term.run.Args[1]+file[0], []byte(file[1]), 0o600); err != nil {
			panic(err)
		}
	}
	term.finished = true
}

func (c *retryCore) RunChild(_ context.Context, run transport.ChildRun, _ transport.Call) transport.Reply[string] {
	if len(c.runs) > 20 {
		panic("the launches never end")
	}
	if c.before != nil {
		c.before(len(c.runs) + 1)
	}
	c.runs = append(c.runs, run)
	if !transport.ValidTerminalName(run.Name) {
		return transport.Reply[string]{Err: &transport.Failure{Kind: transport.FailureCommand, Message: "invalid name"}}
	}
	if c.full || c.find(run.Name) != nil {
		return transport.Reply[string]{Err: &transport.Failure{Kind: transport.FailureConflict, Message: "name_taken: " + run.Name}}
	}
	term := &retryTerminal{name: run.Name, parent: "t1", address: fmt.Sprintf("addr-%d", len(c.runs)), run: run}
	c.terminals = append(c.terminals, term)
	if c.kill == len(c.runs) {
		panic(retryKilled{})
	}
	c.end(term, 0)
	if c.unknown {
		return transport.Reply[string]{Err: &transport.Failure{Kind: transport.FailureRunOutcomeUnknown, Message: "outcome unknown"}}
	}
	return transport.Reply[string]{Value: term.address, Valid: true}
}

func (c *retryCore) RemoveFinishedChild(_ context.Context, name string, _ transport.Call) transport.Reply[bool] {
	term := c.find(name)
	if term == nil || !term.finished || term.parent != "t1" {
		return transport.Reply[bool]{Valid: true}
	}
	c.terminals = slices.DeleteFunc(c.terminals, func(have *retryTerminal) bool { return have == term })
	return transport.Reply[bool]{Value: true, Valid: true}
}

func (c *retryCore) Close(_ context.Context, target transport.Target, _ transport.Call) transport.Reply[bool] {
	c.terminals = slices.DeleteFunc(c.terminals, func(have *retryTerminal) bool { return have.address == target.ID })
	return transport.Reply[bool]{Value: true, Valid: true}
}

func installRetryCore(t *testing.T) *retryCore {
	t.Helper()
	resetVerifyConfigWarned(t)
	c := &retryCore{}
	old := verifyHcServices
	verifyHcServices = func(platform.Env) transport.Services { return transport.Services{Runtime: c, Terminal: c} }
	t.Cleanup(func() { verifyHcServices = old })
	return c
}

// killedDuring runs one check that the fake Core kills at launch n.
func (c *retryCore) killedDuring(t *testing.T, n int, check func()) {
	t.Helper()
	c.kill = len(c.runs) + n
	defer func() {
		c.kill = 0
		if _, ok := recover().(retryKilled); !ok {
			t.Fatal("the check was not killed")
		}
	}()
	check()
}

var retryName = regexp.MustCompile(`^verify-[0-9a-f]{8}$`)

func retryFixture(t *testing.T, lines string) *verifyFixture {
	t.Helper()
	f := newVerifyFixture(t, metricsImplementerRoster, hardCleanReport, verifyBrief(t.TempDir(), lines))
	f.env["HC_TERMINAL_ID"] = "t1"
	return f
}

func retryHardCheck(f *verifyFixture) hardVerifyOutcome {
	return checkHardVerify(f.sd, "worker", f.report, "implementer", jsonjs.O(), f.ctx, f.env, "")
}

func retryRewriteReport(t *testing.T, f *verifyFixture) {
	t.Helper()
	if err := os.WriteFile(f.report, []byte(hardCleanReport+"- slice b [done]\n"), 0o600); err != nil {
		t.Fatal(err)
	}
}

func TestHardVerifyKilledRunThenAChangedReport(t *testing.T) {
	for _, holder := range []string{"finished", "live", "foreign"} {
		t.Run(holder, func(t *testing.T) {
			c := installRetryCore(t)
			f := retryFixture(t, "Hard verify: probe → ok\nHard verify: probe → hello")
			c.killedDuring(t, 1, func() { retryHardCheck(f) })
			if rec, found, err := readHardVerifyRecord(hardRecord(t, f)); err != nil || !found || rec.State != "running" {
				t.Fatalf("record = %+v %v %v, want the running one of a killed wait", rec, found, err)
			}
			old := c.find("verify-worker-1")
			switch holder {
			case "finished":
				c.end(old, 1)
			case "foreign":
				old.parent = "t9"
				c.end(old, 1)
			}
			retryRewriteReport(t, f)
			out, stderr, _, code := f.run(t)
			if code != 0 || hardFailed(t, out) != nil {
				t.Fatalf("exit %d: %s %s", code, out, stderr)
			}
			names := c.launched()
			if len(names) != 4 || names[1] != "verify-worker-1" || !retryName.MatchString(names[2]) || names[3] != "verify-worker-2" {
				t.Fatalf("launches = %v", names)
			}
			// Neither run writes in the folder of the other.
			if filepath.Dir(c.runs[2].Args[1]) == filepath.Dir(c.runs[0].Args[1]) {
				t.Fatalf("both runs write to %s", c.runs[2].Args[1])
			}
			want := "[verify-worker-1]"
			if holder == "finished" {
				want = "[]"
			}
			if got := fmt.Sprint(c.names()); got != want {
				t.Fatalf("terminals left = %s, want %s", got, want)
			}
			// The result is kept: nothing runs again.
			if _, _, _, code := f.run(t); code != 0 || len(c.runs) != 4 {
				t.Fatalf("second settle: exit %d, %d launches", code, len(c.runs))
			}
		})
	}
}

// The old child is live when the item starts and ends while a later line
// runs: it fails in its own folder, and its terminal goes with the run.
func TestHardVerifyOldChildEndsDuringTheRun(t *testing.T) {
	c := installRetryCore(t)
	f := retryFixture(t, "Hard verify: probe → ok\nHard verify: probe two → ok")
	c.killedDuring(t, 1, func() { retryHardCheck(f) })
	old := c.find("verify-worker-1")
	c.before = func(n int) {
		if n == 4 {
			c.end(old, 1)
		}
	}
	retryRewriteReport(t, f)
	if got := retryHardCheck(f); len(got.Failed) != 0 || len(c.names()) != 0 {
		t.Fatalf("failed %+v, terminals left %v", got.Failed, c.names())
	}
}

// Two killed runs of one report leave names of the second attempt too.
func TestHardVerifyChangedReportCleansEveryAttempt(t *testing.T) {
	c := installRetryCore(t)
	f := retryFixture(t, "Hard verify: probe → ok\nHard verify: probe two → ok")
	c.killedDuring(t, 1, func() { retryHardCheck(f) })
	c.killedDuring(t, 2, func() { retryHardCheck(f) })
	if got := fmt.Sprint(c.names()); got != "[verify-worker-1 verify-worker-4]" {
		t.Fatalf("control: terminals = %s", got)
	}
	for _, term := range c.terminals {
		c.end(term, 1)
	}
	retryRewriteReport(t, f)
	if got := retryHardCheck(f); len(got.Failed) != 0 || len(c.names()) != 0 {
		t.Fatalf("failed %+v, terminals left %v", got.Failed, c.names())
	}
}

func TestVerifyKilledRunThenANewReport(t *testing.T) {
	for _, live := range []bool{false, true} {
		c := installRetryCore(t)
		f := retryFixture(t, "Verify: probe → ok")
		c.killedDuring(t, 1, func() {
			checkVerify(f.sd, "worker", f.report, "implementer", jsonjs.O(), f.ctx, f.env)
		})
		old := c.find("verify-worker-1")
		c.before = func(n int) {
			if n == 3 {
				c.end(old, 1)
			}
		}
		if live {
			c.before = nil
		}
		dir := filepath.Dir(f.report)
		brief, err := os.ReadFile(filepath.Join(dir, "worker.brief.md"))
		if err != nil {
			t.Fatal(err)
		}
		f.report = filepath.Join(dir, "worker-next.md")
		for path, body := range map[string]string{
			f.report: hardCleanReport,
			filepath.Join(dir, "worker-next.brief.md"): string(brief),
			core.LastReportPath(f.sd, "worker"):        f.report + "\n",
		} {
			if err := os.WriteFile(path, []byte(body), 0o600); err != nil {
				t.Fatal(err)
			}
		}
		out, _, _, code := f.run(t)
		items := verifyItems(t, verifyDoneLine(t, out))
		if code != 0 || len(items) != 1 || items[0]["status"] != "verified" {
			t.Fatalf("live=%v: exit %d, verify = %v", live, code, items)
		}
		if names := c.launched(); len(names) != 3 || !retryName.MatchString(names[2]) {
			t.Fatalf("launches = %v", names)
		}
		want := map[bool]string{false: "[]", true: "[verify-worker-1]"}[live]
		if got := fmt.Sprint(c.names()); got != want {
			t.Fatalf("live=%v: terminals left = %s, want %s", live, got, want)
		}
	}
}

func TestVerifySecondConflictIsNotRun(t *testing.T) {
	c := installRetryCore(t)
	c.full = true
	f := retryFixture(t, "Verify: probe → ok\nHard verify: probe → ok")
	line := jsonjs.O()
	start := time.Now()
	checkVerify(f.sd, "worker", f.report, "implementer", line, f.ctx, f.env)
	soft, _ := line.Get("verify")
	status, reason := verifyItemFields(t, soft.([]any)[0].(*jsonjs.Object))
	if len(c.runs) != 2 || status != "not-run" || reason != "child failed: name_taken: "+c.runs[1].Name {
		t.Fatalf("%v: %s %q", c.launched(), status, reason)
	}
	hard := retryHardCheck(f)
	if len(c.runs) != 4 || len(hard.Failed) != 1 || hard.Failed[0].Status != "not-run" || hard.Failed[0].Reason != "child failed: name_taken: "+c.runs[3].Name {
		t.Fatalf("%v: %+v", c.launched(), hard.Failed)
	}
	if took := time.Since(start); took > 10*time.Second {
		t.Fatalf("the conflicts took %s: the run waited for the holder", took)
	}
}

// Only a conflict launches again: the child of an unknown outcome can be
// running, and any other failure stays one.
func TestVerifyOnlyAConflictLaunchesAgain(t *testing.T) {
	v := briefverify.Verify{Line: 1, Command: "probe", Expect: "exit"}
	c := installRetryCore(t)
	c.unknown = true
	item := runVerifyItem(t.TempDir(), t.TempDir(), "worker", 1, v, time.Second, verifyCorePath(verifyCoreCtx(), verifyCoreEnv()))
	if status, reason := verifyItemFields(t, item); status != "verified" || len(c.runs) != 1 {
		t.Fatalf("unknown outcome: %s %q, launches %v", status, reason, c.launched())
	}
	// After a conflict, the unknown outcome of the second launch is polled
	// like that of a first one.
	c = installRetryCore(t)
	c.unknown = true
	c.terminals = append(c.terminals, &retryTerminal{name: "verify-worker-1", parent: "t1", address: "old"})
	item = runVerifyItem(t.TempDir(), t.TempDir(), "worker", 1, v, time.Second, verifyCorePath(verifyCoreCtx(), verifyCoreEnv()))
	if status, reason := verifyItemFields(t, item); status != "verified" || len(c.runs) != 2 {
		t.Fatalf("unknown outcome after a conflict: %s %q, launches %v", status, reason, c.launched())
	}
	other := &fakeVerifyRunner{noResult: true, runErr: &transport.Failure{Kind: transport.FailureUnavailable, Message: "down"}}
	installVerifyCoreServices(t, other)
	item = runVerifyItem(t.TempDir(), t.TempDir(), "worker", 1, v, time.Second, verifyCorePath(verifyCoreCtx(), verifyCoreEnv()))
	if status, reason := verifyItemFields(t, item); status != "not-run" || reason != "child failed: down" || len(other.runs) != 1 {
		t.Fatalf("other failure: %s %q, %d launches", status, reason, len(other.runs))
	}
}

// An agent whose first name is already a hash, two equal lines, and both
// kinds in one brief: every held name gets its own second name.
func TestVerifyHardAndSoftConflictsTakeDistinctNames(t *testing.T) {
	long := strings.Repeat("a", 30)
	for _, agent := range []string{"worker", long} {
		c := installRetryCore(t)
		child := verifyCorePath(verifyCoreCtx(), verifyCoreEnv())
		dir := t.TempDir()
		body := verifyBrief(dir, "")
		v := briefverify.Verify{Line: 1, Command: "probe", Expect: "exit"}
		env := verifyCoreEnv()
		sd := t.TempDir()
		run := func(first int) {
			t.Helper()
			items, _ := runVerifyItems(sd, agent, body, []briefverify.Verify{v, v}, first, child, verifyCoreCtx(), env, false)
			for _, item := range items {
				if status, reason := verifyItemFields(t, item.(*jsonjs.Object)); status != "verified" {
					t.Fatalf("%s: %s %q", agent, status, reason)
				}
			}
		}
		run(1)
		run(3)
		firsts := c.launched()
		for _, name := range firsts {
			c.terminals = append(c.terminals, &retryTerminal{name: name, parent: "t1", address: "old-" + name})
		}
		run(1)
		run(3)
		if len(firsts) != 4 || len(c.runs) != 12 {
			t.Fatalf("%s: launches = %v", agent, c.launched())
		}
		seen := map[string]bool{}
		for _, name := range firsts {
			seen[name] = true
		}
		for i := 5; i < 12; i += 2 {
			name := c.runs[i].Name
			if !retryName.MatchString(name) || seen[name] {
				t.Fatalf("%s: second name %q of launch %d repeats or is malformed: %v", agent, name, i, c.launched())
			}
			seen[name] = true
		}
		if got := c.names(); !slices.Equal(got, firsts) {
			t.Fatalf("%s: terminals left = %v, want only the live %v", agent, got, firsts)
		}
	}
}

// Two waits on one report after a killed one: one of them runs the lines and
// the other reads its result.
func TestHardVerifyTwoWaitsAfterAKilledRun(t *testing.T) {
	c := installRetryCore(t)
	f := retryFixture(t, "Hard verify: probe → ok")
	c.killedDuring(t, 1, func() { retryHardCheck(f) })
	retryRewriteReport(t, f)
	arrived, done := make(chan struct{}), make(chan hardVerifyOutcome, 1)
	c.before = func(n int) {
		if n != 2 {
			return
		}
		go func() {
			close(arrived)
			done <- retryHardCheck(f)
		}()
		<-arrived
		time.Sleep(3 * hardVerifyPoll)
	}
	first := retryHardCheck(f)
	second := <-done
	if len(first.Failed)+len(second.Failed) != 0 || second.Total != 1 || len(c.runs) != 3 {
		t.Fatalf("first %+v, second %+v, launches %v", first, second, c.launched())
	}
}

// A line that ran out of time or died by a signal can be the fault of the
// code or of the machine, so the advice names both ways out.
func TestHardVerifyAdviceOfTimeoutAndSignal(t *testing.T) {
	const (
		correct = "if the code hangs or crashes, send a correction"
		repair  = "repair the environment and ask for a new report"
		closing = "or close the worker without acceptance: soho release worker --close"
	)
	dir := t.TempDir()
	crash := filepath.Join(dir, "crash")
	if err := os.WriteFile(crash, []byte("#!/bin/sh\nkill -KILL $$\n"), 0o700); err != nil {
		t.Fatal(err)
	}
	for reason, command := range map[string]string{"timeout": "sleep 30", "killed by signal": crash} {
		f := hardFixture(t, metricsImplementerRoster, hardCleanReport, verifyBrief(dir, "Hard verify: "+command+" → ok"))
		if reason == "timeout" { // The crash gets the default: a loaded machine can take a second to start it.
			f.set("verify_timeout_seconds", "1")
		}
		out, stderr, _, code := f.run(t)
		hardWant(t, out, code, command, reason)
		if !strings.Contains(stderr, "cannot be accepted: "+correct+"; "+repair+"; "+closing) {
			t.Fatalf("%s: stderr %q", reason, stderr)
		}
	}
	for _, tc := range []struct {
		name   string
		failed [][2]string
		want   string
	}{
		{"another environment reason", [][2]string{{"not-run", "child outcome unknown"}}, repair + "; " + closing},
		{"a failed line too", [][2]string{{"not-run", "timeout"}, {"failed", "exit 1, expected 0"}}, "send a correction; if the line itself is wrong, dispatch a new brief, not an amendment, with it fixed or removed; " + repair + "; " + closing},
	} {
		if got := HardVerifyNext("worker", tc.failed); got != tc.want {
			t.Fatalf("%s: %q, want %q", tc.name, got, tc.want)
		}
	}
}
