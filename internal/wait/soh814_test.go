package wait

// SOH-814: arming a wake for an agent whose current task already reached
// another final state (blocked, failed submission, settled without a report)
// arms it anyway with one stderr warning naming the agent and its state, and
// the next plain arm carries the still-pending agents of a wake Core no
// longer reports live, exactly like a live wake's. The fake hc and the fake
// terminal.run stand in for Core; no real terminal is killed.

import (
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	"github.com/djalmajr/soho/internal/core"
	"github.com/djalmajr/soho/internal/testutil/fakecli"
)

// soh814Warning is the one line SOH-814 prints for an armed agent whose
// current task already reached a final state.
func soh814Warning(agent, state string) string {
	return fmt.Sprintf("soho: wait: agent '%s' already reached a final state (%s); arming it anyway, and an --any wake can end at once on it\n", agent, state)
}

func soh814WriteWaitFile(t *testing.T, f *wakeFixture, agent, name, value string) {
	t.Helper()
	if err := os.WriteFile(filepath.Join(f.sd, "wait", agent+"."+name), []byte(value), 0o600); err != nil {
		t.Fatal(err)
	}
}

// E1: a blocked agent is armed with exactly one stderr warning naming the
// agent and its state; the control without the marker is quiet. The wake
// still arms one child for it, so an --any wake that fires at once is
// expected.
func TestSoh814WakeWarnsBlockedAgentAndArms(t *testing.T) {
	t.Run("blocked", func(t *testing.T) {
		conn := newWakeRPCConn(wakeRPCRun)
		f := newWakeFixture(t, conn, []string{"a1"}, notFoundRule(WakeName([]string{"a1"})))
		soh814WriteWaitFile(t, f, "a1", "blocked", "")
		code, msg, out, stderr := f.cmd(t, "a1", "--wake", "--timeout", "600000")
		if code != 0 || msg != "" {
			t.Fatalf("code=%d msg=%q stderr=%q", code, msg, stderr)
		}
		if stderr != soh814Warning("a1", "blocked") {
			t.Fatalf("stderr=%q, want the one blocked warning", stderr)
		}
		if strings.Contains(out, "final state") {
			t.Fatalf("warning leaked to stdout: %q", out)
		}
		arm := wakeJSON(t, out)
		if got := stringsOf(arm["agents"]); !reflect.DeepEqual(got, []string{"a1"}) {
			t.Fatalf("agents=%v, want [a1] armed anyway (line %v)", got, arm)
		}
		if len(conn.runs(t)) != 1 {
			t.Fatalf("runs=%v, want one child", conn.runs(t))
		}
	})
	t.Run("pending", func(t *testing.T) {
		conn := newWakeRPCConn(wakeRPCRun)
		f := newWakeFixture(t, conn, []string{"a1"}, notFoundRule(WakeName([]string{"a1"})))
		code, msg, out, stderr := f.cmd(t, "a1", "--wake", "--timeout", "600000")
		if code != 0 || msg != "" {
			t.Fatalf("code=%d msg=%q", code, msg)
		}
		if stderr != "" {
			t.Fatalf("stderr=%q, want quiet for a pending agent", stderr)
		}
		if strings.Contains(out, "final state") {
			t.Fatalf("out=%q, want no warning", out)
		}
	})
}

// E1: a failed submission arms with the warning too — the well-formed
// not-received marker and its malformed "unknown" twin alike.
func TestSoh814WakeWarnsSubmitFailedAgentAndArms(t *testing.T) {
	for _, tc := range []struct{ name, marker string }{
		{"not-received", fmt.Sprintf("123 %s -\n", strings.Repeat("a", 64))},
		{"unknown", "garbage\n"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			conn := newWakeRPCConn(wakeRPCRun)
			f := newWakeFixture(t, conn, []string{"a1"}, notFoundRule(WakeName([]string{"a1"})))
			soh814WriteWaitFile(t, f, "a1", "submit-failed", tc.marker)
			code, msg, out, stderr := f.cmd(t, "a1", "--wake", "--timeout", "600000")
			if code != 0 || msg != "" {
				t.Fatalf("code=%d msg=%q stderr=%q", code, msg, stderr)
			}
			if stderr != soh814Warning("a1", "submit-failed") {
				t.Fatalf("stderr=%q, want the one submit-failed warning", stderr)
			}
			arm := wakeJSON(t, out)
			if got := stringsOf(arm["agents"]); !reflect.DeepEqual(got, []string{"a1"}) {
				t.Fatalf("agents=%v, want [a1] armed anyway (line %v)", got, arm)
			}
		})
	}
}

// E1: the settled-at marker with a fresh state read showing the worker idle
// is settled-no-report; the control with the worker working again (the same
// marker) is quiet, so the warning names the state SettledWithoutReport
// answers, not the marker alone.
func TestSoh814WakeWarnsSettledNoReportAgentAndArms(t *testing.T) {
	for _, tc := range []struct {
		name   string
		state  string
		warned bool
	}{{"idle", "idle", true}, {"working", "working", false}} {
		t.Run(tc.name, func(t *testing.T) {
			conn := newWakeRPCConn(wakeRPCRun)
			f := newWakeFixture(t, conn, []string{"a1"},
				fakecli.Rule{Argv: []string{"get", "a1", "--json"}, Stdout: `{"address":"a1","state":"live","status":{"state":"` + tc.state + `"}}`},
				notFoundRule(WakeName([]string{"a1"})))
			soh814WriteWaitFile(t, f, "a1", "settled-at", "1765000000 42\n")
			code, msg, out, stderr := f.cmd(t, "a1", "--wake", "--timeout", "600000")
			if code != 0 || msg != "" {
				t.Fatalf("code=%d msg=%q stderr=%q", code, msg, stderr)
			}
			if tc.warned {
				if stderr != soh814Warning("a1", "settled-no-report") {
					t.Fatalf("stderr=%q, want the one settled-no-report warning", stderr)
				}
			} else if stderr != "" {
				t.Fatalf("stderr=%q, want quiet while the worker is working", stderr)
			}
			arm := wakeJSON(t, out)
			if got := stringsOf(arm["agents"]); !reflect.DeepEqual(got, []string{"a1"}) {
				t.Fatalf("agents=%v, want [a1] armed (line %v)", got, arm)
			}
		})
	}
}

// E1 identity: an agent both requested and named in a fired record is warned
// exactly once — the requested set covers it, so the carry never names it.
func TestSoh814SettledWarningNamesAgentOnce(t *testing.T) {
	conn := newWakeRPCConn(wakeRPCRun)
	name := WakeName([]string{"a1", "a3"})
	f := newWakeFixture(t, conn, []string{"a1", "a3"},
		fakecli.Rule{Argv: []string{"ls", "--json"}, Stdout: `{"terminals":[]}`},
		notFoundRule(name))
	writeWakeRecord(t, f, "t8", "a1\n")
	soh814WriteWaitFile(t, f, "a1", "blocked", "")
	code, msg, out, stderr := f.cmd(t, "a1", "a3", "--wake", "--timeout", "600000")
	if code != 0 || msg != "" {
		t.Fatalf("code=%d msg=%q stderr=%q", code, msg, stderr)
	}
	if got := strings.Count(stderr, soh814Warning("a1", "blocked")); got != 1 {
		t.Fatalf("warning count=%d (stderr %q), want exactly 1", got, stderr)
	}
	arm := wakeJSON(t, out)
	if _, ok := arm["carried"]; ok {
		t.Fatalf("requested agent carried again: %v", arm)
	}
	if got := stringsOf(arm["agents"]); !reflect.DeepEqual(got, []string{"a1", "a3"}) {
		t.Fatalf("agents=%v, want [a1 a3] (line %v)", got, arm)
	}
}

// E2: a wake Core no longer reports live has already fired — the next plain
// arm drops its record without a kill and carries its still-rostered pending
// agent exactly like a live wake's: carried names it, replaced stays empty.
func TestSoh814CarriesFiredWakePendingAgents(t *testing.T) {
	conn := newWakeRPCConn(wakeRPCRun)
	name := WakeName([]string{"a3", "a1"})
	f := newWakeFixture(t, conn, []string{"a1", "a2", "a3"},
		fakecli.Rule{Argv: []string{"ls", "--json"}, Stdout: `{"terminals":[]}`},
		notFoundRule(name))
	writeWakeRecord(t, f, "t8", "a1\n")
	code, msg, out, stderr := f.cmd(t, "a3", "--wake", "--timeout", "600000")
	if code != 0 || msg != "" {
		t.Fatalf("code=%d msg=%q stderr=%q", code, msg, stderr)
	}
	if stderr != "" {
		t.Fatalf("stderr=%q, want no warning for a pending carried agent", stderr)
	}
	arm := wakeJSON(t, out)
	if got := stringsOf(arm["carried"]); !reflect.DeepEqual(got, []string{"a1"}) {
		t.Fatalf("carried=%v, want [a1] (line %v)", got, arm)
	}
	if got := stringsOf(arm["agents"]); !reflect.DeepEqual(got, []string{"a3", "a1"}) {
		t.Fatalf("agents=%v, want [a3 a1] (line %v)", got, arm)
	}
	if got := stringsOf(arm["replaced"]); len(got) != 0 {
		t.Fatalf("replaced=%v, want empty: a fired wake stops no terminal", got)
	}
	assertNoClose(t, f)
	if _, err := os.Stat(filepath.Join(f.sd, "wakes", "t8")); !os.IsNotExist(err) {
		t.Fatalf("fired record remains: %v", err)
	}
	runs := conn.runs(t)
	if len(runs) != 1 || runs[0]["name"] != name {
		t.Fatalf("runs=%v, want one child %s", runs, name)
	}
	argv := stringsOf(runs[0]["argv"])
	if len(argv) < 4 || argv[1] != "wait" || argv[2] != "a3" || argv[3] != "a1" {
		t.Fatalf("child argv=%v, want wait a3 a1 ...", argv)
	}
}

// E2 filters: a fired record's agent that left the roster is not carried, and
// one with an already complete report is named already-complete and left out
// of the union, like the live path's.
func TestSoh814FiredCarrySkipsGoneAndComplete(t *testing.T) {
	conn := newWakeRPCConn(wakeRPCRun)
	f := newWakeFixture(t, conn, []string{"a1", "a2", "a3"},
		fakecli.Rule{Argv: []string{"ls", "--json"}, Stdout: `{"terminals":[]}`},
		notFoundRule(WakeName([]string{"a3"})))
	writeWakeRecord(t, f, "t8", "a1\na2\n")
	core.RosterRemove(f.sd, "a2")
	report := writeCurrentReport(t, f, "a1", wakeCarryCompleteBody)
	code, msg, out, stderr := f.cmd(t, "a3", "--wake", "--timeout", "600000")
	if code != 0 || msg != "" {
		t.Fatalf("code=%d msg=%q stderr=%q", code, msg, stderr)
	}
	lines := wakeJSONLines(t, out)
	if len(lines) != 2 {
		t.Fatalf("lines=%v, want already-complete + armed", lines)
	}
	if lines[0]["agent"] != "a1" || lines[0]["status"] != "already-complete" || lines[0]["report"] != report {
		t.Fatalf("already-complete line=%v", lines[0])
	}
	arm := lines[1]
	if _, ok := arm["carried"]; ok {
		t.Fatalf("arm line carried %v, want none (a2 gone, a1 complete)", arm)
	}
	if got := stringsOf(arm["agents"]); !reflect.DeepEqual(got, []string{"a3"}) {
		t.Fatalf("agents=%v, want [a3] only (line %v)", got, arm)
	}
	for _, arg := range stringsOf(conn.runs(t)[0]["argv"]) {
		if arg == "a1" || arg == "a2" {
			t.Fatalf("child argv=%v, want only a3", conn.runs(t)[0]["argv"])
		}
	}
}

// E2 order: a live stopped wake's agents come first, then the fired record's,
// each group in record order; replaced still names only the stopped terminal.
func TestSoh814FiredCarryAfterLiveStops(t *testing.T) {
	conn := newWakeRPCConn(wakeRPCRun)
	name := WakeName([]string{"a3", "a2", "a1"})
	rules := []fakecli.Rule{
		{Argv: []string{"ls", "--json"}, Stdout: `{"terminals":[{"address":"t9","name":"wake-a2","state":"live","parent":"t1"}]}`},
		notFoundRule(name),
	}
	rules = append(rules, hcCloseRules("t9")...)
	f := newWakeFixture(t, conn, []string{"a1", "a2", "a3"}, rules...)
	writeWakeRecord(t, f, "t9", "a2\n")
	writeWakeRecord(t, f, "t8", "a1\n")
	code, msg, out, stderr := f.cmd(t, "a3", "--wake", "--timeout", "600000")
	if code != 0 || msg != "" {
		t.Fatalf("code=%d msg=%q stderr=%q", code, msg, stderr)
	}
	arm := wakeJSON(t, out)
	if got := stringsOf(arm["carried"]); !reflect.DeepEqual(got, []string{"a2", "a1"}) {
		t.Fatalf("carried=%v, want [a2 a1] (live stop first, then the fired record; line %v)", got, arm)
	}
	if got := stringsOf(arm["replaced"]); !reflect.DeepEqual(got, []string{"t9"}) {
		t.Fatalf("replaced=%v, want [t9] (line %v)", got, arm)
	}
	if data, err := os.ReadFile(filepath.Join(f.sd, "wakes", "t9")); err != nil || string(data) != "a3\na2\na1\n" {
		t.Fatalf("new record=%q err=%v, want a3\\na2\\na1 under the child's address t9", data, err)
	}
}

// E2 boundary and hostile records: an empty record, an unreadable one and a
// symlink record all drop as today — no carry, no kill, the arm still runs;
// the symlink's target is never read or touched.
func TestSoh814FiredRecordWithoutReadableAgentsDropped(t *testing.T) {
	conn := newWakeRPCConn(wakeRPCRun)
	f := newWakeFixture(t, conn, []string{"a1", "a3"},
		fakecli.Rule{Argv: []string{"ls", "--json"}, Stdout: `{"terminals":[]}`},
		notFoundRule(WakeName([]string{"a3"})))
	writeWakeRecord(t, f, "t7", "")
	unreadable := filepath.Join(f.sd, "wakes", "t6")
	if err := os.WriteFile(unreadable, []byte("a1\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(unreadable, 0o000); err != nil {
		t.Fatal(err)
	}
	target := filepath.Join(f.base, "outside-record")
	if err := os.WriteFile(target, []byte("a1\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(target, filepath.Join(f.sd, "wakes", "t8")); err != nil {
		t.Fatal(err)
	}
	code, msg, out, stderr := f.cmd(t, "a3", "--wake", "--timeout", "600000")
	if code != 0 || msg != "" {
		t.Fatalf("code=%d msg=%q stderr=%q", code, msg, stderr)
	}
	arm := wakeJSON(t, out)
	if _, ok := arm["carried"]; ok {
		t.Fatalf("arm line carried %v, want no carry from unreadable records", arm)
	}
	assertNoClose(t, f)
	for _, record := range []string{"t6", "t7", "t8"} {
		if _, err := os.Lstat(filepath.Join(f.sd, "wakes", record)); !os.IsNotExist(err) {
			t.Fatalf("record %s remains: %v", record, err)
		}
	}
	if data, err := os.ReadFile(target); err != nil || string(data) != "a1\n" {
		t.Fatalf("symlink target=%q err=%v, want it untouched", data, err)
	}
	_ = os.Chmod(unreadable, 0o600) // let t.TempDir cleanup remove it
}

// E1 × E2: a carried agent from a fired record in a final state gets the
// same warning a requested one gets.
func TestSoh814SettledWarningNamesCarriedAgent(t *testing.T) {
	conn := newWakeRPCConn(wakeRPCRun)
	name := WakeName([]string{"a3", "a1"})
	f := newWakeFixture(t, conn, []string{"a1", "a3"},
		fakecli.Rule{Argv: []string{"ls", "--json"}, Stdout: `{"terminals":[]}`},
		notFoundRule(name))
	writeWakeRecord(t, f, "t8", "a1\n")
	soh814WriteWaitFile(t, f, "a1", "submit-failed", fmt.Sprintf("123 %s -\n", strings.Repeat("b", 64)))
	code, msg, out, stderr := f.cmd(t, "a3", "--wake", "--timeout", "600000")
	if code != 0 || msg != "" {
		t.Fatalf("code=%d msg=%q stderr=%q", code, msg, stderr)
	}
	if stderr != soh814Warning("a1", "submit-failed") {
		t.Fatalf("stderr=%q, want the warning for the carried agent", stderr)
	}
	arm := wakeJSON(t, out)
	if got := stringsOf(arm["carried"]); !reflect.DeepEqual(got, []string{"a1"}) {
		t.Fatalf("carried=%v, want [a1] (line %v)", got, arm)
	}
}

// Control for the requested-set check: it runs under --add too, so the
// warning names the requested agent while the add line itself stays free of
// carried agents.
func TestSoh814AddPathWarnsRequestedAgent(t *testing.T) {
	conn := newWakeRPCConn(wakeRPCRun)
	f := newWakeFixture(t, conn, []string{"a1"},
		fakecli.Rule{Argv: []string{"ls", "--json"}, Stdout: `{"terminals":[]}`},
		notFoundRule(WakeName([]string{"a1"})))
	soh814WriteWaitFile(t, f, "a1", "blocked", "")
	code, msg, out, stderr := f.cmd(t, "a1", "--wake", "--add", "--timeout", "600000")
	if code != 0 || msg != "" {
		t.Fatalf("code=%d msg=%q stderr=%q", code, msg, stderr)
	}
	if stderr != soh814Warning("a1", "blocked") {
		t.Fatalf("stderr=%q, want the warning (the requested-set check runs under --add too)", stderr)
	}
	if _, ok := wakeJSON(t, out)["carried"]; ok {
		t.Fatalf("--add line carries: %q", out)
	}
}
