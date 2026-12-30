package wait

// SOH-1017 wake behavior: a report a settle already read (the
// wait/<agent>.report-read mark) is not carried, and a named agent
// keeps the already-complete line with a read next; under --any a
// submit-failed or settled-no-report agent is left out with a
// not-armed line when another agent stays to be watched.

import (
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	"github.com/djalmajr/soho/internal/testutil/fakecli"
)

func setWakeAgentRole(t *testing.T, f *wakeFixture, agent, role string) {
	t.Helper()
	raw, err := os.ReadFile(filepath.Join(f.sd, "agents.tsv"))
	if err != nil {
		t.Fatal(err)
	}
	lines := strings.Split(strings.TrimRight(string(raw), "\n"), "\n")
	for i, line := range lines {
		if fields := strings.Split(line, "\t"); len(fields) > 3 && fields[0] == agent {
			fields[3] = role
			lines[i] = strings.Join(fields, "\t")
		}
	}
	if err := os.WriteFile(filepath.Join(f.sd, "agents.tsv"), []byte(strings.Join(lines, "\n")+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
}

func seedReadReportMark(t *testing.T, f *wakeFixture, agent, report string) {
	t.Helper()
	id, ok := ReportIdentity(f.sd, agent, report)
	if !ok {
		t.Fatal("ReportIdentity failed for wake report")
	}
	if err := os.MkdirAll(filepath.Join(f.sd, "wait"), 0o700); err != nil {
		t.Fatal(err)
	}
	writeWaitFile(f.sd, agent, reportReadMarker, report+"\t"+id+"\n")
}

func TestReadReportWakeNamedReadKeepsAlreadyCompleteWithReadNext(t *testing.T) {
	f, conn := wakeCarryFixture(t, map[string]string{})
	report := writeCurrentReport(t, f, "a1", readReportPortuguese)
	setWakeAgentRole(t, f, "a1", "implementer")
	seedReadReportMark(t, f, "a1", report)
	code, msg, out, stderr := f.cmd(t, "a1", "--wake", "--timeout", "600000")
	if code != 0 || msg != "" {
		t.Fatalf("code=%d msg=%q stderr=%q", code, msg, stderr)
	}
	lines := wakeJSONLines(t, out)
	if len(lines) != 2 {
		t.Fatalf("lines=%v, want already-complete + not-armed", lines)
	}
	if lines[0]["agent"] != "a1" || lines[0]["status"] != "already-complete" || lines[0]["report"] != report {
		t.Fatalf("already-complete line=%v", lines[0])
	}
	if !strings.Contains(fmt.Sprint(lines[0]["next"]), "already read") || !strings.Contains(fmt.Sprint(lines[0]["next"]), "accept") || !strings.Contains(fmt.Sprint(lines[0]["next"]), "dispatch") {
		t.Fatalf("next=%v, want it to say the report was read and to accept or dispatch new work", lines[0]["next"])
	}
	if lines[1]["wake"] != "not-armed" {
		t.Fatalf("not-armed line=%v", lines[1])
	}
	if len(conn.runs(t)) != 0 {
		t.Fatalf("runs=%v, want no child", conn.runs(t))
	}
}

func TestReadReportWakeCarriedReadAgentLeftOutSilently(t *testing.T) {
	name := WakeName([]string{"a3"})
	f, conn := wakeCarryFixture(t, map[string]string{"t9": "a1\n"}, notFoundRule(name))
	report := writeCurrentReport(t, f, "a1", readReportPortuguese)
	setWakeAgentRole(t, f, "a1", "implementer")
	seedReadReportMark(t, f, "a1", report)
	code, msg, out, stderr := f.cmd(t, "a3", "--wake", "--timeout", "600000")
	if code != 0 || msg != "" {
		t.Fatalf("code=%d msg=%q stderr=%q out=%q", code, msg, stderr, out)
	}
	if strings.Contains(out, "already-complete") {
		t.Fatalf("carried read agent named already-complete: %q", out)
	}
	arm := wakeJSON(t, out)
	if got := stringsOf(arm["agents"]); !reflect.DeepEqual(got, []string{"a3"}) {
		t.Fatalf("agents=%v, want [a3] only (line %v)", got, arm)
	}
	if _, ok := arm["carried"]; ok {
		t.Fatalf("read agent carried: %v", arm)
	}
	runs := conn.runs(t)
	if len(runs) != 1 {
		t.Fatalf("runs=%v, want one child for a3", runs)
	}
	for _, arg := range stringsOf(runs[0]["argv"]) {
		if arg == "a1" {
			t.Fatalf("child argv=%v, want a1 not carried", runs[0]["argv"])
		}
	}
}

func TestReadReportWakeCarriedUnreadPortugueseAgentStillCarried(t *testing.T) {
	name := WakeName([]string{"a3", "a1"})
	f, conn := wakeCarryFixture(t, map[string]string{"t9": "a1\n"}, notFoundRule(name))
	writeCurrentReport(t, f, "a1", readReportPortuguese)
	setWakeAgentRole(t, f, "a1", "implementer")
	code, msg, out, stderr := f.cmd(t, "a3", "--wake", "--timeout", "600000")
	if code != 0 || msg != "" {
		t.Fatalf("code=%d msg=%q stderr=%q", code, msg, stderr)
	}
	arm := wakeJSON(t, out)
	if got := stringsOf(arm["carried"]); !reflect.DeepEqual(got, []string{"a1"}) {
		t.Fatalf("carried=%v, want [a1] (unread, control)", got)
	}
	if len(conn.runs(t)) != 1 {
		t.Fatalf("runs=%v, want one child", conn.runs(t))
	}
}

func TestReadReportWakeAnySubmitFailedLeftOutWhenOtherStays(t *testing.T) {
	conn := newWakeRPCConn(wakeRPCRun)
	f := newWakeFixture(t, conn, []string{"a1", "a2"},
		fakecli.Rule{Argv: []string{"ls", "--json"}, Stdout: `{"terminals":[]}`},
		notFoundRule(WakeName([]string{"a1"})))
	if err := os.MkdirAll(filepath.Join(f.sd, "wait"), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(f.sd, "wait", "a2.submit-failed"), []byte(fmt.Sprintf("123 %s -\n", strings.Repeat("a", 64))), 0o600); err != nil {
		t.Fatal(err)
	}
	code, msg, out, stderr := f.cmd(t, "a1", "a2", "--wake", "--any", "--timeout", "600000")
	if code != 0 || msg != "" {
		t.Fatalf("code=%d msg=%q stderr=%q out=%q", code, msg, stderr, out)
	}
	lines := wakeJSONLines(t, out)
	if len(lines) != 2 {
		t.Fatalf("lines=%v, want not-armed + armed", lines)
	}
	if lines[0]["agent"] != "a2" || lines[0]["status"] != "not-armed" || lines[0]["state"] != "submit-failed" || fmt.Sprint(lines[0]["next"]) == "" {
		t.Fatalf("not-armed line=%v", lines[0])
	}
	arm := lines[1]
	if got := stringsOf(arm["agents"]); !reflect.DeepEqual(got, []string{"a1"}) {
		t.Fatalf("agents=%v, want [a1] only (line %v)", got, arm)
	}
	runs := conn.runs(t)
	if len(runs) != 1 {
		t.Fatalf("runs=%v, want one child", runs)
	}
	for _, arg := range stringsOf(runs[0]["argv"]) {
		if arg == "a2" {
			t.Fatalf("child argv=%v, want a2 not armed", runs[0]["argv"])
		}
	}
	if strings.Contains(stderr, "a2") {
		t.Fatalf("stderr=%q, want no settled-state warning for the excluded agent", stderr)
	}
}

func TestReadReportWakeAnySubmitFailedAloneArmedAsToday(t *testing.T) {
	conn := newWakeRPCConn(wakeRPCRun)
	f := newWakeFixture(t, conn, []string{"a2"},
		fakecli.Rule{Argv: []string{"ls", "--json"}, Stdout: `{"terminals":[]}`},
		notFoundRule(WakeName([]string{"a2"})))
	if err := os.MkdirAll(filepath.Join(f.sd, "wait"), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(f.sd, "wait", "a2.submit-failed"), []byte(fmt.Sprintf("123 %s -\n", strings.Repeat("a", 64))), 0o600); err != nil {
		t.Fatal(err)
	}
	code, msg, out, stderr := f.cmd(t, "a2", "--wake", "--any", "--timeout", "600000")
	if code != 0 || msg != "" {
		t.Fatalf("code=%d msg=%q stderr=%q", code, msg, stderr)
	}
	if strings.Contains(out, "not-armed") && strings.Contains(out, "submit-failed") {
		t.Fatalf("sole agent not-armed: %q", out)
	}
	arm := wakeJSON(t, out)
	if got := stringsOf(arm["agents"]); !reflect.DeepEqual(got, []string{"a2"}) {
		t.Fatalf("agents=%v, want [a2] armed as today (line %v)", got, arm)
	}
	if len(conn.runs(t)) != 1 {
		t.Fatalf("runs=%v, want one child", conn.runs(t))
	}
}

func TestReadReportWakeAnySettledNoReportLeftOutWhenOtherStays(t *testing.T) {
	conn := newWakeRPCConn(wakeRPCRun)
	f := newWakeFixture(t, conn, []string{"a1", "a2"},
		fakecli.Rule{Argv: []string{"get", "a2", "--json"}, Stdout: `{"address":"a2","state":"live","status":{"state":"idle"}}`},
		fakecli.Rule{Argv: []string{"ls", "--json"}, Stdout: `{"terminals":[]}`},
		notFoundRule(WakeName([]string{"a1"})))
	soh814WriteWaitFile(t, f, "a2", "settled-at", "1765000000 42\n")
	code, msg, out, stderr := f.cmd(t, "a1", "a2", "--wake", "--any", "--timeout", "600000")
	if code != 0 || msg != "" {
		t.Fatalf("code=%d msg=%q stderr=%q out=%q", code, msg, stderr, out)
	}
	lines := wakeJSONLines(t, out)
	if len(lines) != 2 {
		t.Fatalf("lines=%v, want not-armed + armed", lines)
	}
	if lines[0]["agent"] != "a2" || lines[0]["status"] != "not-armed" || lines[0]["state"] != "settled-no-report" {
		t.Fatalf("not-armed line=%v", lines[0])
	}
	if got := stringsOf(lines[1]["agents"]); !reflect.DeepEqual(got, []string{"a1"}) {
		t.Fatalf("agents=%v, want [a1] only (line %v)", got, lines[1])
	}
}

func TestReadReportWakeAnyBlockedStillArmedWithOthers(t *testing.T) {
	conn := newWakeRPCConn(wakeRPCRun)
	f := newWakeFixture(t, conn, []string{"a1", "a2"},
		fakecli.Rule{Argv: []string{"ls", "--json"}, Stdout: `{"terminals":[]}`},
		notFoundRule(WakeName([]string{"a1", "a2"})))
	soh814WriteWaitFile(t, f, "a2", "blocked", "")
	code, msg, out, stderr := f.cmd(t, "a1", "a2", "--wake", "--any", "--timeout", "600000")
	if code != 0 || msg != "" {
		t.Fatalf("code=%d msg=%q stderr=%q", code, msg, stderr)
	}
	if strings.Contains(out, "not-armed") {
		t.Fatalf("blocked agent not-armed: %q", out)
	}
	arm := wakeJSON(t, out)
	if got := stringsOf(arm["agents"]); !reflect.DeepEqual(got, []string{"a1", "a2"}) {
		t.Fatalf("agents=%v, want [a1 a2] (blocked unchanged)", got)
	}
}

// The agent that an earlier wake watched and whose dispatch was not received is
// left out like a named one, and the line of the arming does not call it
// carried.
func TestReadReportWakeAnyCarriedSubmitFailedLeftOut(t *testing.T) {
	f, conn := wakeCarryFixture(t, map[string]string{"t9": "a1\n", "t10": "a2\n"}, notFoundRule(WakeName([]string{"a3", "a2"})))
	if err := os.MkdirAll(filepath.Join(f.sd, "wait"), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(f.sd, "wait", "a1.submit-failed"), []byte(fmt.Sprintf("123 %s -\n", strings.Repeat("a", 64))), 0o600); err != nil {
		t.Fatal(err)
	}
	code, msg, out, stderr := f.cmd(t, "a3", "--wake", "--any", "--timeout", "600000")
	if code != 0 || msg != "" {
		t.Fatalf("code=%d msg=%q stderr=%q out=%q", code, msg, stderr, out)
	}
	lines := wakeJSONLines(t, out)
	if len(lines) != 2 || lines[0]["agent"] != "a1" || lines[0]["status"] != "not-armed" || lines[0]["state"] != "submit-failed" {
		t.Fatalf("lines=%v, want a1 not-armed and the arming", lines)
	}
	if got := stringsOf(lines[1]["agents"]); !reflect.DeepEqual(got, []string{"a3", "a2"}) {
		t.Errorf("agents=%v, want [a3 a2]", got)
	}
	if got := stringsOf(lines[1]["carried"]); !reflect.DeepEqual(got, []string{"a2"}) {
		t.Errorf("carried=%v, want [a2]", got)
	}
	if runs := conn.runs(t); len(runs) != 1 {
		t.Errorf("runs=%v, want one child", runs)
	}
}
