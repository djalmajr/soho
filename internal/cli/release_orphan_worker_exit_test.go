package cli

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/djalmajr/soho/internal/testutil/fakecli"
	"github.com/djalmajr/soho/internal/workerexit"
)

func detachedWorkerExitFixture(t *testing.T, rules []fakecli.Rule) *releaseHcFixture {
	t.Helper()
	sessionList := `{"terminals":[{"address":"t7","name":"worker","state":"live","turn":1,"reported":true,"labels":{"soho.session":"sX"},"status":{"state":"idle"}}]}`
	rules = append([]fakecli.Rule{{Argv: []string{"ls", "--label", "soho.session=sX", "--json"}, ArgvPrefix: true, Stdout: sessionList}}, rules...)
	f := newReleaseHcFixture(t, rules)
	if err := os.WriteFile(filepath.Join(f.sd, "agents.tsv"), []byte("# name\tpane\tkind\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	row := "# name\tpane\tkind\treleased\nworker\tt7\tclaude\t2026-11-27T00:00:00Z\n"
	if err := os.WriteFile(filepath.Join(f.sd, "released-panes.tsv"), []byte(row), 0o600); err != nil {
		t.Fatal(err)
	}
	return f
}

func detachedCooperativeRules(gone fakecli.Rule) []fakecli.Rule {
	finished := workerExitFinishedRecord(143, workerExitSupervisorPID)
	rules := []fakecli.Rule{
		{Argv: []string{"get", "worker", "--json"}, ArgvPrefix: true, Stdout: workerExitLiveRecord("claude")},
	}
	for i := 1; i <= 5; i++ {
		stdout := workerExitLiveRecord("claude")
		if i > 1 {
			stdout = finished
		}
		rules = append(rules, fakecli.Rule{Argv: []string{"get", "t7", "--json"}, ArgvPrefix: true, Call: i, Stdout: stdout})
	}
	gone.Argv = []string{"get", "t7", "--json"}
	gone.ArgvPrefix = true
	gone.Call = 6
	rules = append(rules,
		gone,
		fakecli.Rule{Argv: []string{"get", "t7", "--json"}, ArgvPrefix: true, Stdout: finished},
		fakecli.Rule{Argv: []string{"kill", "t7", "--json"}, ArgvPrefix: true, Stdout: `{"killed":"t7"}`},
		fakecli.Rule{Argv: []string{"rm", "t7", "--json"}, ArgvPrefix: true, Stdout: `{"removed":"t7"}`},
	)
	return rules
}

func countHcCalls(calls []fakecli.Call, verb, target string) int {
	count := 0
	for _, call := range calls {
		if len(call.Argv) > 1 && call.Argv[0] == verb && call.Argv[1] == target {
			count++
		}
	}
	return count
}

func TestReleaseDetachedManagedWorkerExitCooperative(t *testing.T) {
	skipUnlessWorkerExitSupervisorBuilt(t)
	rules := detachedCooperativeRules(fakecli.Rule{
		Code: 3, Stderr: `{"error":{"kind":"not_found","message":"no such terminal"}}`,
	})
	f := detachedWorkerExitFixture(t, rules)
	channel := addManagedWorkerExit(t, f, "claude", workerExitSupervisorPID)
	shortWorkerExitBounds(f)
	code, out, stderr := f.run(t, "worker", "--close")
	calls := f.hcCalls(t)
	removes, kills := countHcCalls(calls, "rm", "t7"), countHcCalls(calls, "kill", "t7")
	if code != 0 || removes != 1 || kills != 0 {
		t.Fatalf("code=%d rm=%d kill=%d out=%q stderr=%q", code, removes, kills, out, stderr)
	}
	if !strings.Contains(out, "released worker (terminal t7 closed; it was no longer in the roster)") {
		t.Fatalf("output %q", out)
	}
	for _, row := range releasedPanesRows(t, f.sd, "worker") {
		if row.Pane == "t7" {
			t.Fatal("released-panes row survived a proved close")
		}
	}
	if _, err := workerexit.LookupLaunch(f.sd, "t7"); err == nil {
		t.Fatal("managed index survived a proved close")
	}
	if _, err := os.Lstat(filepath.Join(channel.session.Root, "request.sock")); !os.IsNotExist(err) {
		t.Fatalf("socket survived a proved close: %v", err)
	}
}

func TestReleaseDetachedManagedWorkerExitTimeoutKeepsState(t *testing.T) {
	skipUnlessWorkerExitSupervisorBuilt(t)
	live := workerExitLiveRecord("claude")
	rules := []fakecli.Rule{
		{Argv: []string{"get", "worker", "--json"}, ArgvPrefix: true, Stdout: live},
		{Argv: []string{"get", "t7", "--json"}, ArgvPrefix: true, Stdout: live},
		{Argv: []string{"kill", "t7", "--json"}, ArgvPrefix: true, Stdout: `{"killed":"t7"}`},
		{Argv: []string{"rm", "t7", "--json"}, ArgvPrefix: true, Stdout: `{"removed":"t7"}`},
	}
	f := detachedWorkerExitFixture(t, rules)
	channel := addManagedWorkerExit(t, f, "claude", workerExitSupervisorPID)
	shortWorkerExitBounds(f)
	code, _, stderr := f.run(t, "worker", "--close")
	calls := f.hcCalls(t)
	if code != 4 || countHcCalls(calls, "kill", "t7") != 0 || countHcCalls(calls, "rm", "t7") != 0 {
		t.Fatalf("code=%d calls=%#v stderr=%q", code, calls, stderr)
	}
	if !strings.Contains(stderr, "deadline elapsed") {
		t.Fatalf("stderr %q", stderr)
	}
	found := false
	for _, row := range releasedPanesRows(t, f.sd, "worker") {
		if row.Pane == "t7" {
			found = true
		}
	}
	if !found {
		t.Fatal("released-panes row was discarded on timeout")
	}
	if _, err := workerexit.LookupLaunch(f.sd, "t7"); err != nil {
		t.Fatalf("index discarded on timeout: %v", err)
	}
	if _, err := os.Lstat(channel.session.Root); err != nil {
		t.Fatalf("owned root discarded on timeout: %v", err)
	}
}

func TestReleaseDetachedManagedWorkerExitForceCleansOnGone(t *testing.T) {
	skipUnlessWorkerExitSupervisorBuilt(t)
	rules := []fakecli.Rule{
		{Argv: []string{"get", "t7", "--json"}, ArgvPrefix: true, Call: 1, Code: 3, Stderr: `{"error":{"kind":"not_found","message":"no such terminal"}}`},
		{Argv: []string{"kill", "t7", "--json"}, ArgvPrefix: true, Stdout: `{"killed":"t7"}`},
		{Argv: []string{"rm", "t7", "--json"}, ArgvPrefix: true, Stdout: `{"removed":"t7"}`},
	}
	f := detachedWorkerExitFixture(t, rules)
	channel := addManagedWorkerExit(t, f, "claude", workerExitSupervisorPID)
	code, _, stderr := f.run(t, "worker", "--close", "--force")
	calls := f.hcCalls(t)
	if code != 0 || countHcCalls(calls, "kill", "t7") != 1 || countHcCalls(calls, "rm", "t7") != 1 {
		t.Fatalf("code=%d kill=%d rm=%d stderr=%q", code, countHcCalls(calls, "kill", "t7"), countHcCalls(calls, "rm", "t7"), stderr)
	}
	if _, err := workerexit.LookupLaunch(f.sd, "t7"); err == nil {
		t.Fatal("index survived a confirmed forced removal")
	}
	if _, err := os.Lstat(channel.session.Root); !os.IsNotExist(err) {
		t.Fatalf("owned root survived a confirmed forced removal: %v", err)
	}
}

func TestReleaseDetachedManagedWorkerExitForceKeepsStateWhenGoneUnproven(t *testing.T) {
	skipUnlessWorkerExitSupervisorBuilt(t)
	rules := []fakecli.Rule{
		{Argv: []string{"get", "t7", "--json"}, ArgvPrefix: true, Call: 1, Code: 1, Stderr: `{"error":{"kind":"internal","message":"core exploded"}}`},
		{Argv: []string{"kill", "t7", "--json"}, ArgvPrefix: true, Stdout: `{"killed":"t7"}`},
		{Argv: []string{"rm", "t7", "--json"}, ArgvPrefix: true, Stdout: `{"removed":"t7"}`},
	}
	f := detachedWorkerExitFixture(t, rules)
	channel := addManagedWorkerExit(t, f, "claude", workerExitSupervisorPID)
	code, _, stderr := f.run(t, "worker", "--close", "--force")
	if code != 0 {
		t.Fatalf("force code=%d stderr=%q", code, stderr)
	}
	if _, err := workerexit.LookupLaunch(f.sd, "t7"); err != nil {
		t.Fatalf("index discarded without an authoritative gone: %v", err)
	}
	if _, err := os.Lstat(channel.session.Root); err != nil {
		t.Fatalf("owned root discarded without an authoritative gone: %v", err)
	}
}
