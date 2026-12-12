package wait

// SOH-635/SOH-706: a plain --wake carries the still-rostered agents of the
// wakes it replaces instead of leaving them unwatched, and an agent whose
// current report is already complete is not armed at all. The fake hc and
// fake terminal.run stand in for Core; no real terminal is killed.

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	"github.com/djalmajr/soho/internal/collaboration"
	"github.com/djalmajr/soho/internal/core"
	"github.com/djalmajr/soho/internal/platform"
	"github.com/djalmajr/soho/internal/testutil/fakecli"
)

func wakeJSONLines(t *testing.T, out string) []map[string]any {
	t.Helper()
	lines := []map[string]any{}
	for _, line := range strings.Split(strings.TrimSpace(out), "\n") {
		if line == "" {
			continue
		}
		var obj map[string]any
		if err := json.Unmarshal([]byte(line), &obj); err != nil {
			t.Fatalf("decode %q: %v", line, err)
		}
		lines = append(lines, obj)
	}
	return lines
}

// wakeCarryFixture is wakeReplaceFixture with caller-supplied extra rules
// (for the hash name of a union wake) installed before the fake hc starts.
func wakeCarryFixture(t *testing.T, records map[string]string, extra ...fakecli.Rule) (*wakeFixture, *wakeRPCConn) {
	t.Helper()
	conn := newWakeRPCConn(wakeRPCRun)
	live := `{"terminals":[{"address":"t9","name":"wake-a1","state":"live","parent":"t1"},{"address":"t10","name":"wake-a2","state":"live","parent":"t1"}]}`
	rules := []fakecli.Rule{
		{Argv: []string{"ls", "--json"}, Stdout: live},
		notFoundRule("wake-a1"), notFoundRule("wake-a2"), notFoundRule("wake-a3"),
	}
	rules = append(rules, extra...)
	rules = append(rules, hcCloseRules("t9")...)
	rules = append(rules, hcCloseRules("t10")...)
	f := newWakeFixture(t, conn, []string{"a1", "a2", "a3"}, rules...)
	for address, agents := range records {
		writeWakeRecord(t, f, address, agents)
	}
	return f, conn
}

func writeCurrentReport(t *testing.T, f *wakeFixture, agent, body string) string {
	t.Helper()
	report := filepath.Join(f.sd, "reports", agent+".md")
	if err := os.MkdirAll(filepath.Dir(report), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(report, []byte(body), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(f.sd, "last-report-"+agent), []byte(report+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	return report
}

const wakeCarryCompleteBody = "# Report\n\nDone.\n\n<!-- soho:report-complete -->\n"

// E1: a plain --wake for a3 carries the pending agent a1 of the wake it
// replaces: one child for a3 a1, carried names a1, replaced names the old
// wake, and neither an unwatched field nor a rearm hint appears.
func TestWakeCarryPendingAgent(t *testing.T) {
	name := WakeName([]string{"a3", "a1"})
	f, conn := wakeCarryFixture(t, map[string]string{"t9": "a1\n"}, notFoundRule(name))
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
	if got := stringsOf(arm["replaced"]); !reflect.DeepEqual(got, []string{"t9"}) {
		t.Fatalf("replaced=%v, want [t9] (line %v)", got, arm)
	}
	if _, ok := arm["unwatched"]; ok {
		t.Fatalf("arm line still carries unwatched: %v", arm)
	}
	if stderr != "" {
		t.Fatalf("stderr=%q, want no rearm hint", stderr)
	}
	if arm["name"] != name {
		t.Fatalf("name=%v, want %s (WakeName over the union)", arm["name"], name)
	}
	runs := conn.runs(t)
	if len(runs) != 1 {
		t.Fatalf("runs=%v, want one child for the union", runs)
	}
	argv := stringsOf(runs[0]["argv"])
	if len(argv) < 4 || argv[1] != "wait" || argv[2] != "a3" || argv[3] != "a1" {
		t.Fatalf("child argv=%v, want wait a3 a1 ...", argv)
	}
}

// E2 (control): --add keeps its behavior — only the passed agent is armed,
// the previous wake is kept, and nothing is carried.
func TestWakeCarryAddUnchanged(t *testing.T) {
	f, conn := wakeCarryFixture(t, map[string]string{"t9": "a1\n"})
	conn.response = wakeRPCHello + "\n" + `{"jsonrpc":"2.0","id":2,"result":{"address":"t11"}}` + "\n"
	code, msg, out, stderr := f.cmd(t, "a3", "--wake", "--add", "--timeout", "600000")
	if code != 0 || msg != "" {
		t.Fatalf("code=%d msg=%q stderr=%q", code, msg, stderr)
	}
	arm := wakeJSON(t, out)
	if got := stringsOf(arm["agents"]); !reflect.DeepEqual(got, []string{"a3"}) {
		t.Fatalf("agents=%v, want [a3] (line %v)", got, arm)
	}
	if _, ok := arm["carried"]; ok {
		t.Fatalf("--add claimed carried: %v", arm)
	}
	assertNoClose(t, f)
	if data, err := os.ReadFile(filepath.Join(f.sd, "wakes", "t9")); err != nil || string(data) != "a1\n" {
		t.Fatalf("previous record=%q err=%v, want a1 kept", data, err)
	}
	runs := conn.runs(t)
	if len(runs) != 1 {
		t.Fatalf("runs=%v, want one child", runs)
	}
	argv := stringsOf(runs[0]["argv"])
	if len(argv) < 3 || argv[1] != "wait" || argv[2] != "a3" {
		t.Fatalf("child argv=%v, want wait a3 ...", argv)
	}
	for _, arg := range argv {
		if arg == "a1" {
			t.Fatalf("child argv=%v, want a1 not carried under --add", argv)
		}
	}
}

// E3: a replaced-wake agent that left the roster is not carried.
func TestWakeCarrySkipsAgentGoneFromRoster(t *testing.T) {
	name := WakeName([]string{"a3", "a1"})
	f, conn := wakeCarryFixture(t, map[string]string{"t9": "a1\n", "t10": "a2\n"}, notFoundRule(name))
	core.RosterRemove(f.sd, "a2")
	code, msg, out, stderr := f.cmd(t, "a3", "--wake", "--timeout", "600000")
	if code != 0 || msg != "" {
		t.Fatalf("code=%d msg=%q stderr=%q", code, msg, stderr)
	}
	arm := wakeJSON(t, out)
	if got := stringsOf(arm["carried"]); !reflect.DeepEqual(got, []string{"a1"}) {
		t.Fatalf("carried=%v, want [a1] (a2 left the roster; line %v)", got, arm)
	}
	if got := stringsOf(arm["agents"]); !reflect.DeepEqual(got, []string{"a3", "a1"}) {
		t.Fatalf("agents=%v, want [a3 a1] (line %v)", got, arm)
	}
	runs := conn.runs(t)
	if len(runs) != 1 {
		t.Fatalf("runs=%v, want one child", runs)
	}
	for _, arg := range stringsOf(runs[0]["argv"]) {
		if arg == "a2" {
			t.Fatalf("child argv=%v, want a2 not carried", stringsOf(runs[0]["argv"]))
		}
	}
}

// E4: every requested agent already complete — nothing is armed, no
// previous wake is stopped, exit 0.
func TestWakeAlreadyCompleteArmsNothing(t *testing.T) {
	f, conn := wakeCarryFixture(t, map[string]string{"t9": "a1\n"})
	report := writeCurrentReport(t, f, "a1", wakeCarryCompleteBody)
	code, msg, out, stderr := f.cmd(t, "a1", "--wake", "--timeout", "600000")
	if code != 0 || msg != "" {
		t.Fatalf("code=%d msg=%q stderr=%q, want exit 0", code, msg, stderr)
	}
	lines := wakeJSONLines(t, out)
	if len(lines) != 2 {
		t.Fatalf("lines=%v, want already-complete + not-armed", lines)
	}
	first := lines[0]
	if first["agent"] != "a1" || first["status"] != "already-complete" || first["report"] != report ||
		first["next"] != "run soho wait a1 to settle it" {
		t.Fatalf("already-complete line=%v, want agent a1 with report %s", first, report)
	}
	if lines[1]["wake"] != "not-armed" || lines[1]["reason"] != "every agent already has a complete report" {
		t.Fatalf("not-armed line=%v", lines[1])
	}
	if len(conn.runs(t)) != 0 {
		t.Fatalf("runs=%v, want no child started", conn.runs(t))
	}
	assertNoClose(t, f)
	if data, err := os.ReadFile(filepath.Join(f.sd, "wakes", "t9")); err != nil || string(data) != "a1\n" {
		t.Fatalf("previous record=%q err=%v, want it untouched", data, err)
	}
	if stderr != "" {
		t.Fatalf("stderr=%q, want empty", stderr)
	}
}

// E5: one complete and one pending agent — only the pending one is armed.
func TestWakeAlreadyCompleteExcludesOnlyThatAgent(t *testing.T) {
	f, conn := wakeCarryFixture(t, map[string]string{})
	report := writeCurrentReport(t, f, "a1", wakeCarryCompleteBody)
	code, msg, out, stderr := f.cmd(t, "a1", "a3", "--wake", "--timeout", "600000")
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
	if arm["wake"] != "armed" {
		t.Fatalf("second line=%v, want armed", arm)
	}
	if got := stringsOf(arm["agents"]); !reflect.DeepEqual(got, []string{"a3"}) {
		t.Fatalf("agents=%v, want [a3] only (line %v)", got, arm)
	}
	runs := conn.runs(t)
	if len(runs) != 1 {
		t.Fatalf("runs=%v, want one child for a3", runs)
	}
	argv := stringsOf(runs[0]["argv"])
	if len(argv) < 3 || argv[1] != "wait" || argv[2] != "a3" {
		t.Fatalf("child argv=%v, want wait a3 ...", argv)
	}
	for _, arg := range argv {
		if arg == "a1" {
			t.Fatalf("child argv=%v, want complete a1 excluded", argv)
		}
	}
}

// E6 (control): a missing report and a still-partial report (no completion
// marker) are armed as today.
func TestWakeAlreadyCompletePartialOrMissingArmed(t *testing.T) {
	t.Run("partial", func(t *testing.T) {
		f, conn := wakeCarryFixture(t, map[string]string{})
		writeCurrentReport(t, f, "a1", "# Report\n\nWork in progress.\n")
		code, msg, out, _ := f.cmd(t, "a1", "--wake", "--timeout", "600000")
		if code != 0 || msg != "" {
			t.Fatalf("code=%d msg=%q out=%q, want armed", code, msg, out)
		}
		if strings.Contains(out, "already-complete") {
			t.Fatalf("partial report counted complete: %q", out)
		}
		if len(conn.runs(t)) != 1 {
			t.Fatalf("runs=%v, want one child", conn.runs(t))
		}
	})
	t.Run("missing", func(t *testing.T) {
		f, conn := wakeCarryFixture(t, map[string]string{})
		code, msg, out, _ := f.cmd(t, "a1", "--wake", "--timeout", "600000")
		if code != 0 || msg != "" {
			t.Fatalf("code=%d msg=%q out=%q, want armed", code, msg, out)
		}
		if strings.Contains(out, "already-complete") {
			t.Fatalf("missing report counted complete: %q", out)
		}
		if len(conn.runs(t)) != 1 {
			t.Fatalf("runs=%v, want one child", conn.runs(t))
		}
	})
}

// A carried agent gets the same already-complete check: it is named and
// left out of the union, while a pending carried agent still rides along.
func TestWakeAlreadyCompleteCarriedAgentExcluded(t *testing.T) {
	name := WakeName([]string{"a3", "a2"})
	f, conn := wakeCarryFixture(t, map[string]string{"t9": "a1\n", "t10": "a2\n"}, notFoundRule(name))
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
	if got := stringsOf(arm["carried"]); !reflect.DeepEqual(got, []string{"a2"}) {
		t.Fatalf("carried=%v, want [a2] (line %v)", got, arm)
	}
	if got := stringsOf(arm["agents"]); !reflect.DeepEqual(got, []string{"a3", "a2"}) {
		t.Fatalf("agents=%v, want [a3 a2] (line %v)", got, arm)
	}
	if len(conn.runs(t)) != 1 {
		t.Fatalf("runs=%v, want one child", conn.runs(t))
	}
}

// E1: an agent in an active collaboration (reviewing) whose report on disk
// is complete is not already-complete — the foreground wait would keep it
// pending as collaborating, so the wake arms it. The finished control names
// the same complete report already-complete, so the collaboration is the
// only discriminating variable.
func TestWakeAlreadyCompleteCollaborationReviewing(t *testing.T) {
	complete := func(t *testing.T, phase string) bool {
		t.Helper()
		f, report := activeStatusFixture(t, collabFixtureOptions{workspaceID: "ws", policyMode: "policy"}, phase, "received")
		if err := os.WriteFile(report, []byte("# Report\n\n## Files changed\n\n- x\n\n<!-- soho:report-complete -->\n"), 0o600); err != nil {
			t.Fatal(err)
		}
		_, done := alreadyCompleteReport(f.sd, "author", f.ctx, func() platform.Env { return f.env })
		return done
	}
	if complete(t, collaboration.Reviewing) {
		t.Fatal("reviewing agent with a complete report counted already-complete")
	}
	if !complete(t, collaboration.Finished) {
		t.Fatal("finished agent with a complete report not counted already-complete")
	}
}

// E1 (cmdWake): the same precedence arms the collaborating agent instead of
// answering already-complete/not-armed with no watcher started.
func TestWakeCollaborationCompleteReportArmed(t *testing.T) {
	f, conn := wakeCarryFixture(t, map[string]string{})
	writeCurrentReport(t, f, "a1", wakeCarryCompleteBody)
	f.env["HERDR_WORKSPACE_ID"] = "sW"
	cwd, err := filepath.EvalSymlinks(f.base)
	if err != nil {
		t.Fatal(err)
	}
	store := collaboration.Store{StateDir: f.sd}
	created, err := store.Create(collaboration.Assignment{
		Author: collaboration.Participant{
			Name: "a1", Pane: "p0a", Role: "implementer", Kind: "claude",
			Family: "anthropic", Started: "2026-10-04T12:00:00Z", Model: "claude-sonnet-4-5",
			Session: collaboration.Hash([]byte("pi\x00s-1")), Cwd: cwd,
		},
		Reviewer: collaboration.Participant{
			Name: "a2", Pane: "p0b", Role: "reviewer", Kind: "grok",
			Family: "xai", Started: "2026-10-04T12:00:05Z", Model: "grok-4",
			Session: collaboration.Hash([]byte("pi\x00s-2")), Cwd: cwd,
		},
		Workspace: "sW", Root: cwd, BriefHash: "0", Paths: []string{cwd}, MaxRounds: 3,
	})
	if err != nil {
		t.Fatalf("seed collaboration: %v", err)
	}
	if _, err := store.Update(created.ID, created.Generation, func(a *collaboration.Assignment) error {
		a.Phase = collaboration.Reviewing
		a.Round = 1
		a.Revision = "rev-1"
		return nil
	}); err != nil {
		t.Fatalf("set reviewing phase: %v", err)
	}
	code, msg, out, stderr := f.cmd(t, "a1", "--wake", "--timeout", "600000")
	if code != 0 || msg != "" {
		t.Fatalf("code=%d msg=%q stderr=%q out=%q, want armed", code, msg, stderr, out)
	}
	if strings.Contains(out, "already-complete") {
		t.Fatalf("collaborating agent counted already-complete: %q", out)
	}
	arm := wakeJSON(t, out)
	if got := stringsOf(arm["agents"]); !reflect.DeepEqual(got, []string{"a1"}) {
		t.Fatalf("agents=%v, want [a1] armed (line %v)", got, arm)
	}
	if len(conn.runs(t)) != 1 {
		t.Fatalf("runs=%v, want one child", conn.runs(t))
	}
}

// E2: a failed submission state with an old complete report is armed, never
// already-complete — the foreground wait settles it as not-received from the
// marker, not from the previous task's report.
func TestWakeSubmitFailureCompleteReportArmed(t *testing.T) {
	f, conn := wakeCarryFixture(t, map[string]string{})
	writeCurrentReport(t, f, "a1", wakeCarryCompleteBody)
	marker := fmt.Sprintf("123 %s -\n", strings.Repeat("a", 64))
	if err := os.MkdirAll(filepath.Join(f.sd, "wait"), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(f.sd, "wait", "a1.submit-failed"), []byte(marker), 0o600); err != nil {
		t.Fatal(err)
	}
	code, msg, out, stderr := f.cmd(t, "a1", "--wake", "--timeout", "600000")
	if code != 0 || msg != "" {
		t.Fatalf("code=%d msg=%q stderr=%q out=%q, want armed", code, msg, stderr, out)
	}
	if strings.Contains(out, "already-complete") {
		t.Fatalf("failed-submission agent counted already-complete: %q", out)
	}
	arm := wakeJSON(t, out)
	if got := stringsOf(arm["agents"]); !reflect.DeepEqual(got, []string{"a1"}) {
		t.Fatalf("agents=%v, want [a1] armed (line %v)", got, arm)
	}
	if len(conn.runs(t)) != 1 {
		t.Fatalf("runs=%v, want one child", conn.runs(t))
	}
}

// E2 (SOH-716): the same precedence for the `unknown` submit-failure
// state — a malformed marker (`garbage`) cannot authorize treating the
// previous task's complete report as this task's completion, so the
// agent is armed, never already-complete. The well-formed marker case is
// TestWakeSubmitFailureCompleteReportArmed above.
func TestWakeSubmitFailureMalformedMarkerCompleteReportArmed(t *testing.T) {
	f, conn := wakeCarryFixture(t, map[string]string{})
	writeCurrentReport(t, f, "a1", wakeCarryCompleteBody)
	if err := os.MkdirAll(filepath.Join(f.sd, "wait"), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(f.sd, "wait", "a1.submit-failed"), []byte("garbage\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	code, msg, out, stderr := f.cmd(t, "a1", "--wake", "--timeout", "600000")
	if code != 0 || msg != "" {
		t.Fatalf("code=%d msg=%q stderr=%q out=%q, want armed", code, msg, stderr, out)
	}
	if strings.Contains(out, "already-complete") {
		t.Fatalf("malformed-marker agent counted already-complete: %q", out)
	}
	arm := wakeJSON(t, out)
	if got := stringsOf(arm["agents"]); !reflect.DeepEqual(got, []string{"a1"}) {
		t.Fatalf("agents=%v, want [a1] armed (line %v)", got, arm)
	}
	if len(conn.runs(t)) != 1 {
		t.Fatalf("runs=%v, want one child", conn.runs(t))
	}
}

// E3: a report complete by its recorded role shape alone (an implementer's
// `## Files changed`, no completion marker) is already-complete.
func TestWakeAlreadyCompleteRoleShapeOnly(t *testing.T) {
	f, conn := wakeCarryFixture(t, map[string]string{})
	roster := "a1\tp0a\tclaude\timplementer\n" +
		"a2\tp0a\tclaude\tnorole\n" +
		"a3\tp0a\tclaude\tnorole\n"
	if err := os.WriteFile(filepath.Join(f.sd, "agents.tsv"), []byte(roster), 0o600); err != nil {
		t.Fatal(err)
	}
	report := writeCurrentReport(t, f, "a1", "# Report\n\n## Files changed\n\n- x\n")
	code, msg, out, stderr := f.cmd(t, "a1", "--wake", "--timeout", "600000")
	if code != 0 || msg != "" {
		t.Fatalf("code=%d msg=%q stderr=%q, want exit 0", code, msg, stderr)
	}
	lines := wakeJSONLines(t, out)
	if len(lines) != 2 {
		t.Fatalf("lines=%v, want already-complete + not-armed", lines)
	}
	if lines[0]["agent"] != "a1" || lines[0]["status"] != "already-complete" || lines[0]["report"] != report {
		t.Fatalf("already-complete line=%v, want a1 report %s", lines[0], report)
	}
	if lines[1]["wake"] != "not-armed" {
		t.Fatalf("not-armed line=%v", lines[1])
	}
	if len(conn.runs(t)) != 0 {
		t.Fatalf("runs=%v, want no child started", conn.runs(t))
	}
}

// E4: a complete requested agent that the replaced wake also recorded is
// named already-complete exactly once — the requested set excludes it from
// the carry candidates.
func TestWakeCompleteRequestedInReplacedWakeNamedOnce(t *testing.T) {
	f, conn := wakeCarryFixture(t, map[string]string{"t9": "a1\n"})
	writeCurrentReport(t, f, "a1", wakeCarryCompleteBody)
	code, msg, out, stderr := f.cmd(t, "a1", "a3", "--wake", "--timeout", "600000")
	if code != 0 || msg != "" {
		t.Fatalf("code=%d msg=%q stderr=%q out=%q", code, msg, stderr, out)
	}
	lines := wakeJSONLines(t, out)
	complete := 0
	for _, line := range lines {
		if line["status"] == "already-complete" {
			complete++
			if line["agent"] != "a1" {
				t.Fatalf("already-complete line=%v, want only a1", line)
			}
		}
	}
	if complete != 1 {
		t.Fatalf("already-complete lines=%d, want exactly 1 (out %q)", complete, out)
	}
	if len(lines) != 2 {
		t.Fatalf("lines=%v, want already-complete + armed", lines)
	}
	arm := lines[1]
	if got := stringsOf(arm["agents"]); !reflect.DeepEqual(got, []string{"a3"}) {
		t.Fatalf("agents=%v, want [a3] only (line %v)", got, arm)
	}
	if _, ok := arm["carried"]; ok {
		t.Fatalf("complete requested agent carried again: %v", arm)
	}
	if len(conn.runs(t)) != 1 {
		t.Fatalf("runs=%v, want one child for a3", conn.runs(t))
	}
}
