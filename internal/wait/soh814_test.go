package wait

// SOH-814: arming a wake for an agent whose current task already reached
// another final state (blocked, failed submission, settled without a report)
// arms it anyway with one stderr warning per agent naming the agent and its
// state, and the next plain arm carries the still-pending agents of a wake
// Core no longer reports live, exactly like a live wake's. Correction round
// 2 answers the second review: the wake record keeps the baseline bytes — one
// agent per line, nothing else — and the arming caller lives in an owner
// sidecar under <state>/wake-owners/<terminal>, so an older reader never sees
// it (F1, F3); a fired record is carried only when its sidecar holds exactly
// the caller's address and a newline; the settled warning prints once per
// agent in first-seen order (F2). The fake hc and the fake terminal.run stand
// in for Core; no real terminal is killed.

import (
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"runtime"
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

// plantWakeOwnerSidecar plants one owner sidecar under wake-owners/ with the
// given whole content — recordWake writes the arming caller's address and a
// newline; the hostile variants of review F3.1 pass their own bytes.
func plantWakeOwnerSidecar(t *testing.T, f *wakeFixture, address, content string) {
	t.Helper()
	dir := filepath.Join(f.sd, "wake-owners")
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, address), []byte(content), 0o600); err != nil {
		t.Fatal(err)
	}
}

func soh814SidecarPath(f *wakeFixture, address string) string {
	return filepath.Join(f.sd, "wake-owners", address)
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
	plantWakeOwnerSidecar(t, f, "t8", "t1\n")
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

// E2: a wake Core no longer reports live has already fired — the caller's
// own fired record (its sidecar under wake-owners holds t1, the caller) makes
// the next plain arm drop the record and its sidecar without a kill and carry
// its still-rostered pending agent exactly like a live wake's: carried names
// it, replaced stays empty.
func TestSoh814CarriesFiredWakePendingAgents(t *testing.T) {
	conn := newWakeRPCConn(wakeRPCRun)
	name := WakeName([]string{"a3", "a1"})
	f := newWakeFixture(t, conn, []string{"a1", "a2", "a3"},
		fakecli.Rule{Argv: []string{"ls", "--json"}, Stdout: `{"terminals":[]}`},
		notFoundRule(name))
	writeWakeRecord(t, f, "t8", "a1\n")
	plantWakeOwnerSidecar(t, f, "t8", "t1\n")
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
	if _, err := os.Stat(soh814SidecarPath(f, "t8")); !os.IsNotExist(err) {
		t.Fatalf("fired record's sidecar remains: %v", err)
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
	plantWakeOwnerSidecar(t, f, "t8", "t1\n")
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
	plantWakeOwnerSidecar(t, f, "t8", "t1\n")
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
// symlink record all drop as today — no carry (none of them has a sidecar,
// so the ownership gate carries nothing whatever their bytes hold), no kill,
// the arm still runs; the symlink's target is never read or touched.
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
	plantWakeOwnerSidecar(t, f, "t8", "t1\n")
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

// Review F1.3: a fired record whose sidecar names another caller is not
// carried and its agents do not appear in `carried`; the record is still
// dropped exactly when the baseline dropped it — with its sidecar — and no
// terminal is closed for it. The match is the exact terminal address: a
// sidecar that only prefixes the caller's is another owner too.
func TestSoh814FiredRecordOfAnotherCallerNotCarried(t *testing.T) {
	for _, tc := range []struct{ name, owner string }{
		{"other terminal", "t2"},
		{"sidecar prefixes the caller", "t1x"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			conn := newWakeRPCConn(wakeRPCRun)
			f := newWakeFixture(t, conn, []string{"a1", "a3"},
				fakecli.Rule{Argv: []string{"ls", "--json"}, Stdout: `{"terminals":[]}`},
				notFoundRule(WakeName([]string{"a3"})))
			writeWakeRecord(t, f, "t8", "a1\n")
			plantWakeOwnerSidecar(t, f, "t8", tc.owner+"\n")
			code, msg, out, _ := f.cmd(t, "a3", "--wake", "--timeout", "600000")
			if code != 0 || msg != "" {
				t.Fatalf("code=%d msg=%q out=%q", code, msg, out)
			}
			arm := wakeJSON(t, out)
			if _, ok := arm["carried"]; ok {
				t.Fatalf("arm line carried %v, want the other caller's agent dropped (line %v)", arm["carried"], arm)
			}
			if got := stringsOf(arm["agents"]); !reflect.DeepEqual(got, []string{"a3"}) {
				t.Fatalf("agents=%v, want [a3] (line %v)", got, arm)
			}
			for _, arg := range stringsOf(conn.runs(t)[0]["argv"]) {
				if arg == "a1" {
					t.Fatalf("child argv=%v, want a1 not carried", conn.runs(t)[0]["argv"])
				}
			}
			if _, err := os.Stat(filepath.Join(f.sd, "wakes", "t8")); !os.IsNotExist(err) {
				t.Fatalf("fired record remains: %v", err)
			}
			if _, err := os.Stat(soh814SidecarPath(f, "t8")); !os.IsNotExist(err) {
				t.Fatalf("the dropped record's sidecar remains: %v", err)
			}
			assertNoClose(t, f)
		})
	}
}

// Review F1.4: a fired record without a sidecar — written by an older binary,
// which never had one — contributes no agents; it is still dropped as the
// baseline dropped it.
func TestSoh814FiredRecordWithoutSidecarNotCarried(t *testing.T) {
	conn := newWakeRPCConn(wakeRPCRun)
	f := newWakeFixture(t, conn, []string{"a1", "a3"},
		fakecli.Rule{Argv: []string{"ls", "--json"}, Stdout: `{"terminals":[]}`},
		notFoundRule(WakeName([]string{"a3"})))
	writeWakeRecord(t, f, "t8", "a1\n")
	code, msg, out, _ := f.cmd(t, "a3", "--wake", "--timeout", "600000")
	if code != 0 || msg != "" {
		t.Fatalf("code=%d msg=%q out=%q", code, msg, out)
	}
	arm := wakeJSON(t, out)
	if _, ok := arm["carried"]; ok {
		t.Fatalf("arm line carried %v, want a record without a sidecar to contribute none (line %v)", arm["carried"], arm)
	}
	if got := stringsOf(arm["agents"]); !reflect.DeepEqual(got, []string{"a3"}) {
		t.Fatalf("agents=%v, want [a3] (line %v)", got, arm)
	}
	if _, err := os.Stat(filepath.Join(f.sd, "wakes", "t8")); !os.IsNotExist(err) {
		t.Fatalf("fired record remains: %v", err)
	}
	assertNoClose(t, f)
}

// Review F3.1: a sidecar whose whole content is not exactly the caller's
// address and a newline — extra text, spaces, no newline, a second line —
// carries nothing; the record is still dropped. The control that the exact
// `t1\n` sidecar carries is TestSoh814CarriesFiredWakePendingAgents.
func TestSoh814SidecarWithExtraTextNotCarried(t *testing.T) {
	for _, tc := range []struct{ name, sidecar string }{
		{"extra text", "t1 extra\n"},
		{"leading space", " t1\n"},
		{"trailing space", "t1 \n"},
		{"no newline", "t1"},
		{"second line", "t1\nw1\n"},
		{"empty second line", "t1\n\n"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			conn := newWakeRPCConn(wakeRPCRun)
			f := newWakeFixture(t, conn, []string{"a1", "a3"},
				fakecli.Rule{Argv: []string{"ls", "--json"}, Stdout: `{"terminals":[]}`},
				notFoundRule(WakeName([]string{"a3"})))
			writeWakeRecord(t, f, "t8", "a1\n")
			plantWakeOwnerSidecar(t, f, "t8", tc.sidecar)
			code, msg, out, _ := f.cmd(t, "a3", "--wake", "--timeout", "600000")
			if code != 0 || msg != "" {
				t.Fatalf("code=%d msg=%q out=%q", code, msg, out)
			}
			arm := wakeJSON(t, out)
			if _, ok := arm["carried"]; ok {
				t.Fatalf("arm line carried %v, want a sidecar %q to contribute none (line %v)", arm["carried"], tc.sidecar, arm)
			}
			if _, err := os.Stat(filepath.Join(f.sd, "wakes", "t8")); !os.IsNotExist(err) {
				t.Fatalf("fired record remains: %v", err)
			}
			if _, err := os.Stat(soh814SidecarPath(f, "t8")); !os.IsNotExist(err) {
				t.Fatalf("the dropped record's sidecar remains: %v", err)
			}
		})
	}
}

// Review F1: the live record is read with the baseline bytes — every line an
// agent — in the carry, and in the handoff's StopCallerWakes, which answers
// the record's agents without a roster filter. Neither reader can see an
// owner anywhere in the record.
func TestSoh814BaselineRecordsReadByCarryAndHandoff(t *testing.T) {
	t.Run("carry", func(t *testing.T) {
		name := WakeName([]string{"a3", "a1"})
		conn := newWakeRPCConn(wakeRPCRun)
		rules := []fakecli.Rule{
			{Argv: []string{"ls", "--json"}, Stdout: `{"terminals":[{"address":"t9","name":"wake-a1","state":"live","parent":"t1"}]}`},
			notFoundRule(name),
		}
		rules = append(rules, hcCloseRules("t9")...)
		f := newWakeFixture(t, conn, []string{"a1", "a3"}, rules...)
		writeWakeRecord(t, f, "t9", "a1\n")
		code, msg, out, stderr := f.cmd(t, "a3", "--wake", "--timeout", "600000")
		if code != 0 || msg != "" {
			t.Fatalf("code=%d msg=%q stderr=%q", code, msg, stderr)
		}
		arm := wakeJSON(t, out)
		if got := stringsOf(arm["carried"]); !reflect.DeepEqual(got, []string{"a1"}) {
			t.Fatalf("carried=%v, want [a1] (line %v)", got, arm)
		}
		if got := stringsOf(arm["agents"]); !reflect.DeepEqual(got, []string{"a3", "a1"}) {
			t.Fatalf("agents=%v, want [a3 a1] (line %v)", got, arm)
		}
		for _, arg := range stringsOf(conn.runs(t)[0]["argv"]) {
			if arg == "owner" || arg == "t1" {
				t.Fatalf("child argv=%v, want only the record's agents", conn.runs(t)[0]["argv"])
			}
		}
	})
	t.Run("handoff agents", func(t *testing.T) {
		f := newHcWakeFixture(t, "1", "none")
		plantWakeRecord(t, f.sd, "t9", "w1\nw2\n")
		f.installHc(t,
			fakecli.Rule{Argv: []string{"ls", "--json"}, Stdout: `{"terminals":[{"address":"t9","name":"wake-w1","state":"live","parent":"t1"}]}`},
			fakecli.Rule{Argv: []string{"kill", "t9", "--json"}},
			fakecli.Rule{Argv: []string{"rm", "t9", "--json"}},
		)
		terminals, agents, err := StopCallerWakes(wakeServices(f.env), "t1", f.sd)
		if err != nil {
			t.Fatalf("StopCallerWakes: %v", err)
		}
		if !reflect.DeepEqual(terminals, []string{"t9"}) {
			t.Fatalf("terminals=%v, want [t9]", terminals)
		}
		if !reflect.DeepEqual(agents, []string{"w1", "w2"}) {
			t.Fatalf("agents=%v, want [w1 w2] (the baseline record bytes are the agents)", agents)
		}
	})
}

// Review F2.1: a failed listing exits 4 before anything is armed, and prints
// no settled warning — plain and --add alike.
func TestSoh814NoSettledWarningWhenListingFails(t *testing.T) {
	for _, tc := range []struct {
		name    string
		argv    []string
		wantMsg string
	}{
		{"plain", []string{"w1", "--wake", "--timeout", "600000"}, "could not stop previous wakes"},
		{"add", []string{"w1", "--wake", "--add"}, "could not check existing wakes"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			conn := newWakeRPCConn(wakeRPCRun)
			f := newWakeFixture(t, conn, []string{"w1"},
				fakecli.Rule{Argv: []string{"ls", "--json"}, Code: 1, Stderr: `{"error":{"kind":"internal","message":"boom"}}`},
				notFoundRule("wake-w1"))
			soh814WriteWaitFile(t, f, "w1", "blocked", "")
			code, msg, out, stderr := f.cmd(t, tc.argv...)
			if code != 4 || !strings.Contains(msg, tc.wantMsg) {
				t.Fatalf("code=%d msg=%q out=%q, want exit 4 naming %q", code, msg, out, tc.wantMsg)
			}
			if strings.Contains(stderr, "already reached a final state") {
				t.Fatalf("warning claims an arm after the listing failed; stderr=%q", stderr)
			}
			if len(conn.runs(t)) != 0 {
				t.Fatalf("runs=%v, want no child", conn.runs(t))
			}
		})
	}
}

// Review F2.2: a failed terminal.run exits 4 and prints no settled warning.
func TestSoh814NoSettledWarningWhenChildStartFails(t *testing.T) {
	conn := newWakeRPCConn(`{"jsonrpc":"2.0","id":2,"error":{"code":-32000,"message":"no room","data":{"kind":"other"}}}`)
	f := newWakeFixture(t, conn, []string{"w1"}, notFoundRule("wake-w1"))
	soh814WriteWaitFile(t, f, "w1", "blocked", "")
	code, msg, out, stderr := f.cmd(t, "w1", "--wake", "--timeout", "600000")
	if code != 4 || !strings.Contains(msg, "could not start its child terminal") {
		t.Fatalf("code=%d msg=%q out=%q, want exit 4 naming the failed start", code, msg, out)
	}
	if strings.Contains(stderr, "already reached a final state") {
		t.Fatalf("warning claims an arm after terminal.run failed; stderr=%q", stderr)
	}
}

// Review F2.3: an --add arm whose agent is already covered prints no settled
// warning; when only some agents are covered, the warning names only the
// agents the new child actually watches.
func TestSoh814NoSettledWarningForCoveredAddAgent(t *testing.T) {
	t.Run("covered only", func(t *testing.T) {
		conn := newWakeRPCConn(wakeRPCRun)
		live := `{"terminals":[{"address":"t9","name":"wake-w1","state":"live","parent":"t1"}]}`
		f := newWakeFixture(t, conn, []string{"w1"},
			fakecli.Rule{Argv: []string{"ls", "--json"}, Stdout: live},
			notFoundRule("wake-w1"))
		writeWakeRecord(t, f, "t9", "w1\n")
		soh814WriteWaitFile(t, f, "w1", "blocked", "")
		code, msg, out, stderr := f.cmd(t, "w1", "--wake", "--add", "--timeout", "600000")
		if code != 0 || msg != "" || out != "" {
			t.Fatalf("code=%d msg=%q out=%q, want the covered answer", code, msg, out)
		}
		if !strings.Contains(stderr, "already armed (t9)") {
			t.Fatalf("stderr=%q, want the already-armed line", stderr)
		}
		if strings.Contains(stderr, "already reached a final state") {
			t.Fatalf("warning claims an arm for a covered agent; stderr=%q", stderr)
		}
		if len(conn.runs(t)) != 0 {
			t.Fatalf("runs=%v, want none", conn.runs(t))
		}
	})
	t.Run("covered and open", func(t *testing.T) {
		conn := newWakeRPCConn(`{"jsonrpc":"2.0","id":2,"result":{"address":"t10"}}`)
		live := `{"terminals":[{"address":"t9","name":"wake-w1","state":"live","parent":"t1"}]}`
		f := newWakeFixture(t, conn, []string{"w1", "w2"},
			fakecli.Rule{Argv: []string{"ls", "--json"}, Stdout: live},
			notFoundRule("wake-w2"))
		writeWakeRecord(t, f, "t9", "w1\n")
		soh814WriteWaitFile(t, f, "w1", "blocked", "")
		soh814WriteWaitFile(t, f, "w2", "blocked", "")
		code, msg, out, stderr := f.cmd(t, "w1", "w2", "--wake", "--add", "--timeout", "600000")
		if code != 0 || msg != "" {
			t.Fatalf("code=%d msg=%q out=%q", code, msg, out)
		}
		if !strings.Contains(stderr, soh814Warning("w2", "blocked")) {
			t.Fatalf("stderr=%q, want w2's warning (the open agent the child watches)", stderr)
		}
		if strings.Contains(stderr, soh814Warning("w1", "blocked")) {
			t.Fatalf("stderr=%q, want no settled warning for w1 (covered by t9)", stderr)
		}
		if !strings.Contains(stderr, "already armed (t9)") {
			t.Fatalf("stderr=%q, want the already-armed line for the covered agent", stderr)
		}
		arm := wakeJSON(t, out)
		if got := stringsOf(arm["agents"]); !reflect.DeepEqual(got, []string{"w2"}) {
			t.Fatalf("agents=%v, want [w2] (line %v)", got, arm)
		}
		if _, ok := arm["carried"]; ok {
			t.Fatalf("--add line carries: %v", arm)
		}
	})
}

// Review F1.1: a record armed by the new binary holds exactly the baseline
// bytes — one agent per line, nothing else — and the owner lives only in the
// sidecar under wake-owners/, private like wakes/. An older reader parses the
// record as pure agents.
func TestSoh814RecordBytesMatchBaseline(t *testing.T) {
	conn := newWakeRPCConn(wakeRPCRun)
	name := WakeName([]string{"a3", "a1"})
	f := newWakeFixture(t, conn, []string{"a1", "a3"},
		fakecli.Rule{Argv: []string{"ls", "--json"}, Stdout: `{"terminals":[]}`},
		notFoundRule(name))
	code, msg, out, stderr := f.cmd(t, "a3", "a1", "--wake", "--timeout", "600000")
	if code != 0 || msg != "" || stderr != "" {
		t.Fatalf("code=%d msg=%q stderr=%q out=%q", code, msg, stderr, out)
	}
	// The record lives under the child's terminal address, t9 in the fake.
	data, err := os.ReadFile(filepath.Join(f.sd, "wakes", "t9"))
	if err != nil || string(data) != "a3\na1\n" {
		t.Fatalf("record=%q err=%v, want the baseline bytes a3\\na1\\n", data, err)
	}
	sidecar, err := os.ReadFile(soh814SidecarPath(f, "t9"))
	if err != nil || string(sidecar) != "t1\n" {
		t.Fatalf("sidecar=%q err=%v, want the caller's address and a newline", sidecar, err)
	}
	if runtime.GOOS == "windows" {
		return // no POSIX permission bits to compare there
	}
	if info, err := os.Lstat(filepath.Join(f.sd, "wakes", "t9")); err != nil || info.Mode().Perm() != 0o600 {
		t.Fatalf("record mode=%v err=%v, want 0600", info.Mode(), err)
	}
	if info, err := os.Lstat(soh814SidecarPath(f, "t9")); err != nil || info.Mode().Perm() != 0o600 {
		t.Fatalf("sidecar mode=%v err=%v, want 0600", info.Mode(), err)
	}
	if info, err := os.Lstat(filepath.Join(f.sd, "wake-owners")); err != nil || !info.IsDir() || info.Mode().Perm() != 0o700 {
		t.Fatalf("wake-owners dir mode=%v err=%v, want 0700", info.Mode(), err)
	}
}

// Review F1.5: the sidecar's lifetime is its record's. A stopped live wake
// and a fired wake take their sidecars with them; an orphan sidecar — its
// record already gone, as an older binary's drop leaves one — is pruned at
// the next arm; the sidecar of another caller's live record is never touched.
func TestSoh814SidecarLifetime(t *testing.T) {
	t.Run("stopped live wake", func(t *testing.T) {
		conn := newWakeRPCConn(wakeRPCRun)
		rules := []fakecli.Rule{
			{Argv: []string{"ls", "--json"}, Call: 1, Stdout: `{"terminals":[]}`},
			{Argv: []string{"ls", "--json"}, Stdout: `{"terminals":[{"address":"t9","name":"wake-w1","state":"live","parent":"t1"}]}`},
			notFoundRule("wake-w1"), notFoundRule(WakeName([]string{"w2", "w1"})),
		}
		f := newWakeFixture(t, conn, []string{"w1", "w2"}, append(rules, hcCloseRules("t9")...)...)
		if code, msg, _, _ := f.cmd(t, "w1", "--wake", "--timeout", "600000"); code != 0 || msg != "" {
			t.Fatalf("first: %d %s", code, msg)
		}
		if data, err := os.ReadFile(soh814SidecarPath(f, "t9")); err != nil || string(data) != "t1\n" {
			t.Fatalf("first sidecar=%q err=%v, want t1\\n", data, err)
		}
		conn.response = wakeRPCHello + "\n" + `{"jsonrpc":"2.0","id":2,"result":{"address":"t10"}}` + "\n"
		if code, msg, _, _ := f.cmd(t, "w2", "--wake", "--timeout", "600000"); code != 0 || msg != "" {
			t.Fatalf("second: %d %s", code, msg)
		}
		if _, err := os.Stat(filepath.Join(f.sd, "wakes", "t9")); !os.IsNotExist(err) {
			t.Fatalf("old record remains: %v", err)
		}
		if _, err := os.Stat(soh814SidecarPath(f, "t9")); !os.IsNotExist(err) {
			t.Fatalf("the stopped wake's sidecar remains: %v", err)
		}
		if data, err := os.ReadFile(soh814SidecarPath(f, "t10")); err != nil || string(data) != "t1\n" {
			t.Fatalf("new sidecar=%q err=%v, want t1\\n under the new child's address", data, err)
		}
	})
	t.Run("fired record", func(t *testing.T) {
		conn := newWakeRPCConn(wakeRPCRun)
		f := newWakeFixture(t, conn, []string{"w1"},
			fakecli.Rule{Argv: []string{"ls", "--json"}, Stdout: `{"terminals":[]}`},
			notFoundRule("wake-w1"))
		writeWakeRecord(t, f, "t8", "w1\n")
		plantWakeOwnerSidecar(t, f, "t8", "t1\n")
		if code, msg, _, _ := f.cmd(t, "w1", "--wake", "--timeout", "600000"); code != 0 || msg != "" {
			t.Fatalf("code=%d msg=%q", code, msg)
		}
		if _, err := os.Stat(filepath.Join(f.sd, "wakes", "t8")); !os.IsNotExist(err) {
			t.Fatalf("fired record remains: %v", err)
		}
		if _, err := os.Stat(soh814SidecarPath(f, "t8")); !os.IsNotExist(err) {
			t.Fatalf("the fired record's sidecar remains: %v", err)
		}
	})
	t.Run("orphan sidecar", func(t *testing.T) {
		conn := newWakeRPCConn(wakeRPCRun)
		f := newWakeFixture(t, conn, []string{"w1"},
			fakecli.Rule{Argv: []string{"ls", "--json"}, Stdout: `{"terminals":[]}`},
			notFoundRule("wake-w1"))
		plantWakeOwnerSidecar(t, f, "t7", "t1\n") // no record: an older binary dropped it
		if code, msg, _, _ := f.cmd(t, "w1", "--wake", "--timeout", "600000"); code != 0 || msg != "" {
			t.Fatalf("code=%d msg=%q", code, msg)
		}
		if _, err := os.Stat(soh814SidecarPath(f, "t7")); !os.IsNotExist(err) {
			t.Fatalf("the orphan sidecar remains: %v", err)
		}
	})
	t.Run("another caller's live record untouched", func(t *testing.T) {
		conn := newWakeRPCConn(wakeRPCRun)
		live := `{"terminals":[{"address":"t8","name":"wake-w1","state":"live","parent":"t2"}]}`
		f := newWakeFixture(t, conn, []string{"w1"},
			fakecli.Rule{Argv: []string{"ls", "--json"}, Stdout: live},
			notFoundRule("wake-w1"))
		writeWakeRecord(t, f, "t8", "w1\n")
		plantWakeOwnerSidecar(t, f, "t8", "t2\n")
		if code, msg, _, _ := f.cmd(t, "w1", "--wake", "--timeout", "600000"); code != 0 || msg != "" {
			t.Fatalf("code=%d msg=%q", code, msg)
		}
		if data, err := os.ReadFile(filepath.Join(f.sd, "wakes", "t8")); err != nil || string(data) != "w1\n" {
			t.Fatalf("the other owner's record changed: %q %v", data, err)
		}
		if data, err := os.ReadFile(soh814SidecarPath(f, "t8")); err != nil || string(data) != "t2\n" {
			t.Fatalf("the other owner's sidecar changed: %q %v", data, err)
		}
		assertNoClose(t, f)
	})
}

// Review F2.1: `soho wait a1 a1 --wake` arms both occurrences but prints the
// settled warning once — the warning is per agent, in first-seen order.
func TestSoh814SettledWarningPrintedOncePerAgent(t *testing.T) {
	conn := newWakeRPCConn(wakeRPCRun)
	f := newWakeFixture(t, conn, []string{"a1"}, notFoundRule(WakeName([]string{"a1"})))
	soh814WriteWaitFile(t, f, "a1", "blocked", "")
	code, msg, out, stderr := f.cmd(t, "a1", "a1", "--wake", "--timeout", "600000")
	if code != 0 || msg != "" {
		t.Fatalf("code=%d msg=%q", code, msg)
	}
	if stderr != soh814Warning("a1", "blocked") {
		t.Fatalf("stderr=%q, want exactly the one settled warning", stderr)
	}
	arm := wakeJSON(t, out)
	if got := stringsOf(arm["agents"]); !reflect.DeepEqual(got, []string{"a1", "a1"}) {
		t.Fatalf("agents=%v, want [a1 a1] armed as requested (line %v)", got, arm)
	}
	if data, err := os.ReadFile(filepath.Join(f.sd, "wakes", "t9")); err != nil || string(data) != "a1\na1\n" {
		t.Fatalf("record=%q err=%v, want a1\\na1\\n", data, err)
	}
}
