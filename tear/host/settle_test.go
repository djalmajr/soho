package main

// The settle model's own tests (SOH-823 stage 3): the fake hc's send/schema
// delivery surface and its dispatched-task state through the real built
// fakehc binary, the model's invariants through checkSettle (the function
// the check handler calls), the planted bug's stale claim, the handler
// wiring of the third test, and the F1.1–F1.8 class variants end to end
// through the handle entry over the real soho binary. Every child
// environment here is built through testutil.CleanEnv (the
// internal/archtest environment boundary).

import (
	"encoding/json"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"testing"
)

// ---------------------------------------------------------------------------------------------
// The fake hc's delivery surface and dispatched-task state (real binary).

// TestFakehcSendSurface holds the guarded send's three argvs through the
// real fakehc binary: the parser probe (`send --help`, whose --if line names
// the possible values the client parses), the serving probe (`schema --json`,
// the OpenRPC document whose terminal.send if enum the client resolves), and
// the delivery itself — the guarded `send --if <guard> --json -- <addr>
// <text>` and the unguarded `send --json -- <addr> <text>`, each answered
// with the SendResult record whose turn counts up per send under the core
// directory (the arrival proof dispatch reads). An unknown guard word, a
// missing --, a flag-shaped address and a schema argv without --json are
// unplanned and fail loudly (exit 65).
func TestFakehcSendSurface(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("the fake core's child runs /bin/sh; Windows has no such shell here (SOH-848)")
	}
	bin := buildFakehc(t)
	log := filepath.Join(t.TempDir(), "fakehc.log")
	core := t.TempDir()
	code, out, _ := runFakehcCore(t, bin, log, core, "", "send", "--help")
	if code != 0 || !strings.Contains(out, "--if <STATUS>") || !strings.Contains(out, "[possible values: idle, ready]") {
		t.Fatalf("send --help: code=%d out=%q", code, out)
	}
	code, out, _ = runFakehcCore(t, bin, log, core, "", "schema", "--json")
	if code != 0 {
		t.Fatalf("schema --json exited %d", code)
	}
	var doc struct {
		Components struct {
			Schemas map[string]struct {
				Enum []string `json:"enum"`
			}
		} `json:"components"`
		Methods []struct {
			Name   string `json:"name"`
			Params []struct {
				Name string `json:"name"`
			} `json:"params"`
		} `json:"methods"`
	}
	if err := json.Unmarshal([]byte(out), &doc); err != nil {
		t.Fatalf("the schema is not one JSON document: %v", err)
	}
	if !slices.Equal(doc.Components.Schemas["IdleOrWorking"].Enum, []string{"idle", "ready"}) {
		t.Fatalf("the serving enum = %v, want idle and ready", doc.Components.Schemas["IdleOrWorking"].Enum)
	}
	found := false
	for _, m := range doc.Methods {
		if m.Name != "terminal.send" {
			continue
		}
		for _, p := range m.Params {
			if p.Name == "if" {
				found = true
			}
		}
	}
	if !found {
		t.Fatal("the schema carries no terminal.send if param")
	}
	// The deliveries: the turn counts up per send under the core directory.
	for i, want := range []int{1, 2} {
		code, out, _ = runFakehcCore(t, bin, log, core, "", "send", "--if", "ready", "--json", "--", "w0", "brief text")
		if code != 0 || !strings.Contains(out, `"started":true`) || !strings.Contains(out, `"turn":`+strconv.Itoa(want)) {
			t.Fatalf("guarded send %d: code=%d out=%q", i+1, code, out)
		}
	}
	code, out, _ = runFakehcCore(t, bin, log, core, "", "send", "--json", "--", "w1", "brief text")
	if code != 0 || !strings.Contains(out, `"turn":1`) {
		t.Fatalf("unguarded send: code=%d out=%q", code, out)
	}
	// The other address counts from its own one.
	code, out, _ = runFakehcCore(t, bin, log, core, "", "send", "--if", "idle", "--json", "--", "w1", "again")
	if code != 0 || !strings.Contains(out, `"turn":2`) {
		t.Fatalf("guarded send to w1: code=%d out=%q", code, out)
	}
	for _, argv := range [][]string{
		{"send", "--if", "bogus", "--json", "--", "w0", "x"},
		{"send", "--json", "w0", "x"},
		{"send", "--if", "ready", "--json", "--", "--flag", "x"},
		{"schema"},
		{"schema", "--on", "m"},
	} {
		if code, _, _ := runFakehcCore(t, bin, log, core, "", argv...); code != 65 {
			t.Fatalf("%v exited %d, want 65 (unplanned)", argv, code)
		}
	}
}

// TestFakehcGetFollowsDispatchedTask holds the fictional worker's state
// derivation through the real fakehc binary: "working" while the state dir's
// task-report pointer names a current report that is not on disk yet (the
// state soho writes for a dispatched task), "idle" once the report is on
// disk, idle after the pointer retires, and idle with no pointer at all.
func TestFakehcGetFollowsDispatchedTask(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("the fake core's child runs /bin/sh; Windows has no such shell here (SOH-848)")
	}
	bin := buildFakehc(t)
	log := filepath.Join(t.TempDir(), "fakehc.log")
	core := t.TempDir()
	state := t.TempDir()
	// The fake labels every terminal it answers for with its own session
	// (soho.session=tear-fake-session, the fakehc header's contract), so
	// soho resolves this session directory and the fake reads the pointer
	// from it.
	sess := filepath.Join(state, "tear-fake-session")
	if err := os.MkdirAll(sess, 0o700); err != nil {
		t.Fatal(err)
	}
	report := filepath.Join(sess, "reports", "w0-task.md")
	if err := os.MkdirAll(filepath.Dir(report), 0o700); err != nil {
		t.Fatal(err)
	}
	writePointer := func(current string) {
		t.Helper()
		data, _ := json.Marshal(map[string]any{"version": 1, "task_report": report, "current": current, "role": "implementer"})
		if err := os.WriteFile(filepath.Join(sess, "task-report-w0.json"), data, 0o600); err != nil {
			t.Fatal(err)
		}
	}
	getState := func() string {
		t.Helper()
		cmd := fakehcCmd(t, bin, log, core, "get", "w0", "--json")
		cmd.Env = append(cmd.Env, "SOHO_STATE_DIR="+state)
		var stdout strings.Builder
		cmd.Stdout = &stdout
		cmd.Stderr = &stdout
		if err := cmd.Run(); err != nil {
			t.Fatalf("get w0: %v (%s)", err, stdout.String())
		}
		var rec struct {
			Status map[string]string `json:"status"`
		}
		if err := json.Unmarshal([]byte(stdout.String()), &rec); err != nil {
			t.Fatalf("the get record is not JSON: %v", err)
		}
		return rec.Status["state"]
	}
	if got := getState(); got != "idle" {
		t.Fatalf("no pointer: state %q, want idle", got)
	}
	writePointer(report)
	if got := getState(); got != "working" {
		t.Fatalf("open task without a report: state %q, want working", got)
	}
	if err := os.WriteFile(report, []byte("# report\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if got := getState(); got != "idle" {
		t.Fatalf("delivered report: state %q, want idle", got)
	}
	writePointer("")
	if got := getState(); got != "idle" {
		t.Fatalf("retired pointer: state %q, want idle", got)
	}
}

// ---------------------------------------------------------------------------------------------
// The model's invariants through checkSettle (the function the check calls).

// settleTestFacts builds the facts of a hand-held model state: the snapshot
// the observe would report for it, without the bug.
func settleTestFacts(tasks []settleTask, events []settleActEvent, live []string) settleFacts {
	m := &settleModel{tasks: tasks, events: events}
	snap := &settleSnap{Roster: slices.Clone(live), Agents: []settleAgentSnap{}}
	for _, name := range settleNames {
		f := settleAgentSnap{Name: name, Roster: slices.Contains(live, name), ClaimTask: -1}
		if c := m.oracleClaim(name); c.Settled {
			f.ClaimSettled, f.ClaimTask = true, c.Task
		}
		snap.Agents = append(snap.Agents, f)
	}
	return settleFacts{Snap: snap, Tasks: tasks, Events: events, Live: live}
}

// TestStaleSettleClaimAndCheck holds the planted bug and its check: the
// observe reports the previous task's settlement as current (the claim names
// the settled task while the agent's current task is a newer, unsettled
// one), and checkSettle fails on no-stale-settlement; the control — the same
// facts with the honest claim — passes. This is the mutation kill for
// dropping the NoStaleSettlement check.
func TestStaleSettleClaimAndCheck(t *testing.T) {
	tasks := []settleTask{
		{Agent: settleNames[0], Report: "/x/first.md", State: taskSettled, WasSettled: true},
		{Agent: settleNames[0], Report: "/x/second.md", State: taskOpen},
	}
	facts := settleTestFacts(tasks, nil, []string{settleNames[0]})
	// The planted bug's claim: the first (settled) task answered as current.
	applyStaleSettle(facts.Snap, &settleModel{tasks: tasks})
	agent := facts.Snap.Agents[0]
	if !agent.ClaimSettled || agent.ClaimTask != 0 {
		t.Fatalf("the bug did not plant the stale claim: %+v", agent)
	}
	name, message, _, _ := checkSettle(facts)
	if name != "no-stale-settlement" {
		t.Fatalf("checkSettle = %q (%s), want no-stale-settlement", name, message)
	}
	// The control: the honest claim passes the whole check.
	honest := settleTestFacts(tasks, nil, []string{settleNames[0]})
	if name, _, _, _ := checkSettle(honest); name != "" {
		t.Fatalf("the honest claim failed %q", name)
	}
	// The retired variant: a settled task released (retired) with no current
	// task — the bug still claims it as current, the check still fails.
	retired := []settleTask{{Agent: settleNames[0], Report: "/x/first.md", State: taskRetired, WasSettled: true}}
	factsRetired := settleTestFacts(retired, nil, nil)
	applyStaleSettle(factsRetired.Snap, &settleModel{tasks: retired})
	if name, _, _, _ := checkSettle(factsRetired); name != "no-stale-settlement" {
		t.Fatalf("the retired-task claim answered %q, want no-stale-settlement", name)
	}
	// An agent that never settled loses nothing: the bug keeps the truth.
	quiet := settleTestFacts(nil, nil, []string{settleNames[0]})
	applyStaleSettle(quiet.Snap, &settleModel{})
	if name, _, _, _ := checkSettle(quiet); name != "" {
		t.Fatalf("a never-settled trial failed %q under the bug", name)
	}
}

// TestWaitHasReportCheckBothDirections holds WaitHasReport through the check:
// a settle event that answered done with no complete report on disk fails,
// and one that stayed pending although the report was there fails too; the
// matched pair (done with the report, pending without) passes. This is the
// mutation kill for treating any report path as complete.
func TestWaitHasReportCheckBothDirections(t *testing.T) {
	task := settleTask{Agent: settleNames[0], Report: "/x/nowhere.md", State: taskOpen}
	// Done claimed with no report on disk (the path exists nowhere).
	facts := settleTestFacts([]settleTask{task}, []settleActEvent{{
		Op: "settle", Agent: settleNames[0], Task: 0, ExpectDone: false, Done: true, DoneReport: "/x/nowhere.md",
	}}, []string{settleNames[0]})
	if name, _, _, _ := checkSettle(facts); name != "wait-has-report" {
		t.Fatalf("done without a report answered %q, want wait-has-report", name)
	}
	// Pending although the report is on disk: the model's expectation from the
	// disk was done, the wait stayed pending — the mismatch fails.
	dir := t.TempDir()
	report := filepath.Join(dir, "report.md")
	if err := os.WriteFile(report, []byte("# done\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	onDisk := settleTask{Agent: settleNames[0], Report: report, State: taskReported}
	facts = settleTestFacts([]settleTask{onDisk}, []settleActEvent{{
		Op: "settle", Agent: settleNames[0], Task: 0, ExpectDone: true, Done: false,
	}}, []string{settleNames[0]})
	if name, _, _, _ := checkSettle(facts); name != "wait-has-report" {
		t.Fatalf("pending with the report on disk answered %q, want wait-has-report", name)
	}
	// The matched pairs pass: done with the report on disk, pending without.
	facts = settleTestFacts([]settleTask{onDisk}, []settleActEvent{{
		Op: "settle", Agent: settleNames[0], Task: 0, ExpectDone: true, Done: true, DoneReport: report,
	}}, []string{settleNames[0]})
	if name, msg, _, _ := checkSettle(facts); name != "" {
		t.Fatalf("the matched done pair failed %q (%s)", name, msg)
	}
	facts = settleTestFacts([]settleTask{task}, []settleActEvent{{
		Op: "settle", Agent: settleNames[0], Task: 0, ExpectDone: false, Done: false,
	}}, []string{settleNames[0]})
	if name, _, _, _ := checkSettle(facts); name != "" {
		t.Fatalf("the matched pending pair failed %q", name)
	}
	// The done line naming a report outside its own task fails (the identity
	// rule: the settlement is matched by the report path, never the name).
	facts = settleTestFacts([]settleTask{onDisk}, []settleActEvent{{
		Op: "settle", Agent: settleNames[0], Task: 0, ExpectDone: true, Done: true, DoneReport: filepath.Join(dir, "other.md"),
	}}, []string{settleNames[0]})
	if name, _, _, _ := checkSettle(facts); name != "wait-has-report" {
		t.Fatalf("the foreign done report answered %q, want wait-has-report", name)
	}
}

// TestAcceptRecordCheckHoldsBothDirections holds the acceptance obligation:
// the accept's exit matches the report-complete expectation, a refused accept
// leaves the record as it was, an accepted one leaves a record naming the
// done line's report — and a record that changed under a refusal fails.
func TestAcceptRecordCheckHoldsBothDirections(t *testing.T) {
	dir := t.TempDir()
	report := filepath.Join(dir, "report.md")
	if err := os.WriteFile(report, []byte("# done\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	accepted := filepath.Join(dir, "accepted", settleNames[0])
	if err := os.MkdirAll(filepath.Dir(accepted), 0o700); err != nil {
		t.Fatal(err)
	}
	facts := settleTestFacts(
		[]settleTask{{Agent: settleNames[0], Report: report, State: taskSettled}},
		[]settleActEvent{{Op: "accept", Agent: settleNames[0], Exit: 9, ExpectDone: false, AcceptedBefore: "", AcceptedUnchanged: true}},
		[]string{settleNames[0]},
	)
	facts.SessDir = dir
	if name, msg, _, _ := checkSettle(facts); name != "" {
		t.Fatalf("the refused accept failed %q (%s)", name, msg)
	}
	if err := os.WriteFile(accepted, []byte(report+"\t2026-12-19T00:00:00Z\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	facts = settleTestFacts(
		[]settleTask{{Agent: settleNames[0], Report: report, State: taskRetired}},
		[]settleActEvent{{Op: "accept", Agent: settleNames[0], Exit: 0, ExpectDone: true, Done: true, DoneReport: report, Task: 0,
			AcceptedAfter: report + "\t2026-12-19T00:00:00Z\n", AcceptedAfterOK: true}},
		nil,
	)
	facts.SessDir = dir
	for i := range facts.Snap.Agents {
		if facts.Snap.Agents[i].Name == settleNames[0] {
			facts.Snap.Agents[i].Accepted = true
		}
	}
	if name, msg, _, _ := checkSettle(facts); name != "" {
		t.Fatalf("the accepted accept failed %q (%s)", name, msg)
	}
	// Review F1: the event's own record decides, not the file a later accept
	// rewrote. The same event with another report recorded fails, and with no
	// record left fails, whatever accepted/<name> holds now.
	for _, bad := range []settleActEvent{
		{Op: "accept", Agent: settleNames[0], Exit: 0, ExpectDone: true, Done: true, DoneReport: report, Task: 0, AcceptedAfter: "other\t2026-12-19T00:00:00Z\n", AcceptedAfterOK: true},
		{Op: "accept", Agent: settleNames[0], Exit: 0, ExpectDone: true, Done: true, DoneReport: report, Task: 0},
	} {
		facts.Events = []settleActEvent{bad}
		if name, _, _, _ := checkSettle(facts); name != "accept-record" {
			t.Fatalf("an accept whose own record is %q answered %q, want accept-record", bad.AcceptedAfter, name)
		}
	}
	// The exit against the wrong expectation fails (the accepted record of the
	// case above is out of the picture: a fresh refusal sees no record).
	if err := os.Remove(accepted); err != nil {
		t.Fatal(err)
	}
	facts = settleTestFacts(
		[]settleTask{{Agent: settleNames[0], Report: filepath.Join(dir, "missing.md"), State: taskOpen}},
		[]settleActEvent{{Op: "accept", Agent: settleNames[0], Exit: 0, ExpectDone: false, Task: 0}},
		[]string{settleNames[0]},
	)
	facts.SessDir = dir
	if name, _, _, _ := checkSettle(facts); name != "accept-record" {
		t.Fatalf("accept exit 0 without a complete report answered %q, want accept-record", name)
	}
	// A refusal that changed the record fails.
	if err := os.WriteFile(accepted, []byte("other\t2026-12-19T00:00:00Z\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	facts = settleTestFacts(
		[]settleTask{{Agent: settleNames[0], Report: filepath.Join(dir, "missing.md"), State: taskOpen}},
		[]settleActEvent{{Op: "accept", Agent: settleNames[0], Exit: 9, ExpectDone: false, AcceptedBefore: "gone", AcceptedUnchanged: false, Task: 0}},
		[]string{settleNames[0]},
	)
	facts.SessDir = dir
	for i := range facts.Snap.Agents {
		if facts.Snap.Agents[i].Name == settleNames[0] {
			facts.Snap.Agents[i].Accepted = true
		}
	}
	if name, _, _, _ := checkSettle(facts); name != "accept-record" {
		t.Fatalf("the changed record under a refusal answered %q, want accept-record", name)
	}
}

// TestForceWarningCheckHoldsBothDirections holds the SOH-434 obligation
// through the check: the warning exactly once for a force over an open task,
// never for a force with no open task (this is the mutation kill for
// expecting the warning on every force), never without --force, and the
// open-task capture is cross-checked against the model's task state.
func TestForceWarningCheckHoldsBothDirections(t *testing.T) {
	open := settleActEvent{Op: "release", Agent: settleNames[0], Exit: 0, Force: true, OpenTaskBefore: true, StateBefore: taskOpen, WarnCount: 1}
	closed := settleActEvent{Op: "release", Agent: settleNames[0], Exit: 0, Force: true, OpenTaskBefore: false, StateBefore: "", WarnCount: 0}
	plain := settleActEvent{Op: "release", Agent: settleNames[0], Exit: 0, StateBefore: taskOpen, OpenTaskBefore: true, WarnCount: 0}
	if name, msg, _, _ := checkSettle(settleTestFacts(nil, []settleActEvent{open}, nil)); name != "" {
		t.Fatalf("the warned force failed %q (%s)", name, msg)
	}
	if name, msg, _, _ := checkSettle(settleTestFacts(nil, []settleActEvent{closed}, nil)); name != "" {
		t.Fatalf("the silent force failed %q (%s)", name, msg)
	}
	if name, msg, _, _ := checkSettle(settleTestFacts(nil, []settleActEvent{plain}, nil)); name != "" {
		t.Fatalf("the plain release failed %q (%s)", name, msg)
	}
	// A warning over no open task fails (the mutant's divergence).
	loud := closed
	loud.WarnCount = 1
	if name, _, _, _ := checkSettle(settleTestFacts(nil, []settleActEvent{loud}, nil)); name != "soh434-force-warning" {
		t.Fatalf("a warning with no open task answered %q, want soh434-force-warning", name)
	}
	// A silent force over an open task fails, and so does a doubled warning.
	mute := open
	mute.WarnCount = 0
	if name, _, _, _ := checkSettle(settleTestFacts(nil, []settleActEvent{mute}, nil)); name != "soh434-force-warning" {
		t.Fatalf("a silent force over an open task answered %q, want soh434-force-warning", name)
	}
	double := open
	double.WarnCount = 2
	if name, _, _, _ := checkSettle(settleTestFacts(nil, []settleActEvent{double}, nil)); name != "soh434-force-warning" {
		t.Fatalf("a doubled warning answered %q, want soh434-force-warning", name)
	}
	// The capture against the model's state: a retired task captured open.
	mismatch := open
	mismatch.StateBefore = ""
	if name, _, _, _ := checkSettle(settleTestFacts(nil, []settleActEvent{mismatch}, nil)); name != "soh434-force-warning" {
		t.Fatalf("the capture mismatch answered %q, want soh434-force-warning", name)
	}
}

// TestNoStaleSettlementMarkerFacts holds the disk half of the settlement
// invariant: a settled-at marker standing at a quiet step fails (a dispatch
// clears it and no settle of this model reports settled-no-report), and the
// report-settled marker's identity names only the agent's own task reports.
func TestNoStaleSettlementMarkerFacts(t *testing.T) {
	dir := t.TempDir()
	sess := filepath.Join(dir, "tear-fake-session")
	if err := os.MkdirAll(filepath.Join(sess, "wait"), 0o700); err != nil {
		t.Fatal(err)
	}
	agent := settleNames[0]
	if err := os.WriteFile(filepath.Join(sess, "wait", agent+".settled-at"), []byte("1797600000 abc\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	facts := settleTestFacts(nil, nil, []string{agent})
	facts.SessDir = sess
	if name, _, _, _ := checkSettle(facts); name != "no-stale-settlement" {
		t.Fatalf("a standing settled-at answered %q, want no-stale-settlement", name)
	}
	if err := os.Remove(filepath.Join(sess, "wait", agent+".settled-at")); err != nil {
		t.Fatal(err)
	}
	// A report-settled identity naming a foreign report fails.
	identity := "10\t123\t" + strconv.Quote("/foreign/report.md")
	if err := os.WriteFile(filepath.Join(sess, "wait", agent+".report-settled"), []byte(identity+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if name, _, _, _ := checkSettle(facts); name != "no-stale-settlement" {
		t.Fatalf("a foreign report-settled answered %q, want no-stale-settlement", name)
	}
	// The own-task marker with a settled current task passes, and the
	// snapshot's report_settled_current is compared with the disk.
	report := filepath.Join(dir, "task.md")
	if err := os.WriteFile(report, []byte("# r\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	pointer, err := json.Marshal(map[string]any{"version": 1, "current": report, "task_report": report, "role": "implementer"})
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(sess, "task-report-"+agent+".json"), pointer, 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(sess, "wait", agent+".report-settled"), []byte("4\t123\t"+strconv.Quote(report)+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	facts = settleTestFacts(
		[]settleTask{{Agent: agent, Report: report, State: taskSettled}},
		nil, []string{agent},
	)
	facts.SessDir = sess
	for i := range facts.Snap.Agents {
		if facts.Snap.Agents[i].Name == agent {
			facts.Snap.Agents[i].TaskOpen = true
			facts.Snap.Agents[i].ReportOnDisk = true
			facts.Snap.Agents[i].ReportSettledCurrent = true
		}
	}
	if name, msg, _, _ := checkSettle(facts); name != "" {
		t.Fatalf("the settled own-task marker failed %q (%s)", name, msg)
	}
	// The marker naming the current report while the model never settled it
	// fails (a stale settlement answering the new task).
	facts.Tasks[0].State = taskOpen
	if name, _, _, _ := checkSettle(facts); name != "no-stale-settlement" {
		t.Fatalf("the marker settling an unsettled task answered %q, want no-stale-settlement", name)
	}
}

// ---------------------------------------------------------------------------------------------
// The handler wiring.

// TestHostDescribesSettleTest holds the describe listing through the handler:
// the seven tests with their own planted bugs (the reopen test declares none;
// SOH-823 stage 5b). This is the mutation kill for
// removing the planted bug's declaration.
func TestHostDescribesSettleTest(t *testing.T) {
	h := &host{}
	reply, err := h.handle(Request{ID: 1, Op: "describe", Raw: map[string]json.RawMessage{}})
	if err != nil {
		t.Fatal(err)
	}
	tests, ok := reply.Result.(map[string]any)["tests"].([]any)
	if !ok || len(tests) != 7 {
		t.Fatalf("describe result = %v, want seven tests", reply.Result)
	}
	found := false
	for _, item := range tests {
		m := item.(map[string]any)
		if m["id"] != settleTestID {
			continue
		}
		found = true
		if m["bug"] != settleBugName {
			t.Fatalf("the settle test declares bug %v, want %s", m["bug"], settleBugName)
		}
		if m["maxSteps"] != settleMaxSteps {
			t.Fatalf("the settle test maxSteps = %v, want %d", m["maxSteps"], settleMaxSteps)
		}
	}
	if !found {
		t.Fatal("describe does not list the settle test")
	}
}

// TestSettleOpenTrial holds the settle wiring through the handler: open builds
// the settle trial with its briefs directory, settle and check are quiet
// before any action, the empty trial offers only spawns, its own bug is
// admitted and another test's bug is a defect.
func TestSettleOpenTrial(t *testing.T) {
	h := &host{tmp: t.TempDir()}
	reply, err := h.handle(Request{ID: 2, Op: "open", Raw: map[string]json.RawMessage{
		"test": json.RawMessage(`"settle"`), "bug": json.RawMessage(`"stale-settle"`),
	}})
	if err != nil || !reply.OK {
		t.Fatalf("settle open refused: %v %+v", err, reply)
	}
	if h.trial == nil || h.trial.kind != settleTestID || h.trial.settle == nil {
		t.Fatalf("open did not build the settle trial: %+v", h.trial)
	}
	if _, err := os.Stat(filepath.Join(h.trial.dir, "briefs")); err != nil {
		t.Fatalf("the settle trial has no briefs dir: %v", err)
	}
	if reply, _ := h.handle(Request{ID: 3, Op: "settle", Raw: map[string]json.RawMessage{}}); !reply.OK {
		t.Fatalf("settle refused: %v", reply.Error)
	}
	if reply, _ := h.handle(Request{ID: 4, Op: "check", Raw: map[string]json.RawMessage{}}); !reply.OK {
		t.Fatalf("check refused: %v", reply.Error)
	}
	reply, _ = h.handle(Request{ID: 5, Op: "choices", Raw: map[string]json.RawMessage{}})
	choices, _ := reply.Result.(map[string]any)["choices"].([]any)
	if len(choices) == 0 {
		t.Fatal("the empty settle trial offers no choices")
	}
	for _, item := range choices {
		m := item.(map[string]any)
		if action := m["action"].(map[string]any); action["op"] != "spawn" {
			t.Fatalf("the empty settle trial offers %v, want only spawns", action)
		}
	}
	// Another test's bug on the settle test is a defect, as is an unknown test.
	h.trial = nil
	reply, _ = h.handle(Request{ID: 6, Op: "open", Raw: map[string]json.RawMessage{
		"test": json.RawMessage(`"settle"`), "bug": json.RawMessage(`"stale-roster"`),
	}})
	if reply.OK || reply.Error == nil || reply.Error.Kind != "defect" {
		t.Fatalf("settle open with the roster bug answered %+v, want a defect", reply)
	}
	h.trial = nil
	reply, _ = h.handle(Request{ID: 7, Op: "open", Raw: map[string]json.RawMessage{"test": json.RawMessage(`"settle"`)}})
	if !reply.OK {
		t.Fatalf("settle open without a bug refused: %v", reply.Error)
	}
	if h.trial.bug != "" || h.trial.settle == nil {
		t.Fatalf("open without a bug did not build a clean settle trial: %+v", h.trial)
	}
}

// TestSettleChoicesOfferTaskChain holds the choices over the model states:
// the worker with no task takes its first dispatch (the boundary), the open
// task takes report, settle (before the report — F1.1) and accept (F1.4) and
// the three release forms, the reported task takes settle (F1.2) and accept,
// and the settled task takes the second dispatch (F1.3), settle, accept
// (F1.5) and the releases.
func TestSettleChoicesOfferTaskChain(t *testing.T) {
	h := &host{tmp: t.TempDir()}
	if reply, err := h.handle(Request{ID: 1, Op: "open", Raw: map[string]json.RawMessage{"test": json.RawMessage(`"settle"`)}}); err != nil || !reply.OK {
		t.Fatalf("open: %v %+v", err, reply)
	}
	tr := h.trial
	tr.live = []string{settleNames[0]}
	tr.settle.tasks = []settleTask{}
	choiceKeys := func() []string {
		t.Helper()
		reply, err := h.handle(Request{ID: 2, Op: "choices", Raw: map[string]json.RawMessage{}})
		if err != nil || !reply.OK {
			t.Fatalf("choices: %v %+v", err, reply)
		}
		choices, _ := reply.Result.(map[string]any)["choices"].([]any)
		keys := []string{}
		for _, item := range choices {
			m := item.(map[string]any)
			action := m["action"].(map[string]any)
			key, _ := action["op"].(string)
			key += "|" + nameOf(action)
			if close, _ := action["close"].(bool); close {
				key += "|close"
			}
			if force, _ := action["force"].(bool); force {
				key += "|force"
			}
			keys = append(keys, key)
		}
		return keys
	}
	// No task: the first dispatch, and no report/settle/accept/release.
	keys := choiceKeys()
	if !slices.Contains(keys, "dispatch|"+settleNames[0]) {
		t.Fatalf("no first dispatch for the taskless worker: %v", keys)
	}
	for _, key := range keys {
		if strings.Contains(key, settleNames[0]) && (strings.HasPrefix(key, "report|") || strings.HasPrefix(key, "settle|") || strings.HasPrefix(key, "release|")) {
			t.Fatalf("the taskless worker offered %q", key)
		}
	}
	// The open task: report, settle, accept and the three releases.
	tr.settle.tasks = []settleTask{{Agent: settleNames[0], Report: "/x/1.md", State: taskOpen}}
	keys = choiceKeys()
	for _, want := range []string{"report|" + settleNames[0], "settle|" + settleNames[0], "accept|" + settleNames[0], "release|" + settleNames[0], "release|" + settleNames[0] + "|close", "release|" + settleNames[0] + "|force"} {
		if !slices.Contains(keys, want) {
			t.Fatalf("the open task does not offer %q: %v", want, keys)
		}
	}
	if slices.Contains(keys, "dispatch|"+settleNames[0]) {
		t.Fatalf("the open task offers a second dispatch: %v", keys)
	}
	// The reported task: settle, accept, releases — no report, no dispatch.
	tr.settle.tasks[0].State = taskReported
	keys = choiceKeys()
	if !slices.Contains(keys, "settle|"+settleNames[0]) || !slices.Contains(keys, "accept|"+settleNames[0]) {
		t.Fatalf("the reported task does not offer settle/accept: %v", keys)
	}
	if slices.Contains(keys, "report|"+settleNames[0]) || slices.Contains(keys, "dispatch|"+settleNames[0]) {
		t.Fatalf("the reported task offers report or dispatch: %v", keys)
	}
	// The settled task: the second dispatch (F1.3), settle, accept, releases.
	tr.settle.tasks[0].State = taskSettled
	keys = choiceKeys()
	for _, want := range []string{"dispatch|" + settleNames[0], "settle|" + settleNames[0], "accept|" + settleNames[0], "release|" + settleNames[0] + "|force"} {
		if !slices.Contains(keys, want) {
			t.Fatalf("the settled task does not offer %q: %v", want, keys)
		}
	}
}

func nameOf(action map[string]any) string {
	name, _ := action["name"].(string)
	return name
}

// ---------------------------------------------------------------------------------------------
// The class variants end to end (F1.1–F1.8), through the handle entry over
// the real soho binary the host builds from this worktree.

func settleE2EHost(t *testing.T) *host {
	t.Helper()
	root, err := repoRoot()
	if err != nil {
		t.Fatal(err)
	}
	h := &host{root: root, tmp: t.TempDir()}
	if err := h.build(); err != nil {
		t.Fatalf("build: %v", err)
	}
	theHost = h
	return h
}

func openSettleTrial(t *testing.T, h *host, bug string) {
	t.Helper()
	raw := map[string]json.RawMessage{"test": json.RawMessage(`"settle"`)}
	if bug != "" {
		raw["bug"] = json.RawMessage(strconv.Quote(bug))
	}
	reply, err := h.handle(Request{ID: 100, Op: "open", Raw: raw})
	if err != nil || !reply.OK {
		t.Fatalf("open: %v %+v", err, reply)
	}
}

// settleActOn runs one action through the handle entry and answers the reply.
func settleActOn(t *testing.T, h *host, id int, action map[string]any) map[string]any {
	t.Helper()
	data, err := json.Marshal(action)
	if err != nil {
		t.Fatal(err)
	}
	reply, err := h.handle(Request{ID: id, Op: "act", Raw: map[string]json.RawMessage{"action": json.RawMessage(data)}})
	if err != nil {
		t.Fatalf("act %v: %v", action, err)
	}
	if !reply.OK {
		t.Fatalf("act %v refused: %+v", action, reply.Error)
	}
	result, ok := reply.Result.(map[string]any)
	if !ok {
		t.Fatalf("act %v result is not an object: %v", action, reply.Result)
	}
	return result
}

func settleObserveOn(t *testing.T, h *host, id int) *settleSnap {
	t.Helper()
	reply, err := h.handle(Request{ID: id, Op: "settle", Raw: map[string]json.RawMessage{}})
	if err != nil || !reply.OK {
		t.Fatalf("settle: %v %+v", err, reply)
	}
	snap, ok := reply.Result.(*settleSnap)
	if !ok {
		// The wire codec answers the JSON-decoded snapshot; re-read it.
		data, err := json.Marshal(reply.Result)
		if err != nil {
			t.Fatal(err)
		}
		var decoded settleSnap
		if err := json.Unmarshal(data, &decoded); err != nil {
			t.Fatalf("the snapshot is not readable: %v", err)
		}
		return &decoded
	}
	return snap
}

func settleCheckOn(t *testing.T, h *host, id int) string {
	t.Helper()
	reply, err := h.handle(Request{ID: id, Op: "check", Raw: map[string]json.RawMessage{}})
	if err != nil {
		t.Fatalf("check: %v", err)
	}
	if !reply.OK {
		t.Fatalf("check failed: %+v", reply.Error)
	}
	return ""
}

func actSpawnS(t *testing.T, h *host, id int, name string) {
	t.Helper()
	res := settleActOn(t, h, id, map[string]any{"op": "spawn", "name": name})
	if code, _ := res["exit"].(int); code != 0 {
		t.Fatalf("spawn %s exited %v: %v", name, res["exit"], res)
	}
}

func actDispatchS(t *testing.T, h *host, id int, name string) {
	t.Helper()
	res := settleActOn(t, h, id, map[string]any{"op": "dispatch", "name": name})
	if code, _ := res["exit"].(int); code != 0 {
		t.Fatalf("dispatch %s exited %v: %v", name, res["exit"], res)
	}
	if status, _ := res["wait_status"].(string); status != "submitted" {
		t.Fatalf("dispatch %s answered %v, want submitted: %v", name, res["wait_status"], res)
	}
}

func actReportS(t *testing.T, h *host, id int, name string) {
	t.Helper()
	settleActOn(t, h, id, map[string]any{"op": "report", "name": name})
}

// TestSettleE2EBeforeReportNotDone holds F1.1 end to end: the settle before
// the report stays pending (exit 9, the timeout line), never done, and the
// check holds WaitHasReport.
func TestSettleE2EBeforeReportNotDone(t *testing.T) {
	settleE2ESkipWindows(t)
	h := settleE2EHost(t)
	defer h.closeTrial()
	openSettleTrial(t, h, "")
	actSpawnS(t, h, 101, settleNames[0])
	actDispatchS(t, h, 102, settleNames[0])
	res := settleActOn(t, h, 103, map[string]any{"op": "settle", "name": settleNames[0]})
	if code, _ := res["exit"].(int); code != 9 {
		t.Fatalf("the settle before the report exited %v, want 9: %v", res["exit"], res)
	}
	if status, _ := res["status"].(string); status != "timeout" {
		t.Fatalf("the settle before the report answered %v, want timeout: %v", res["status"], res)
	}
	ev := h.trial.settle.events[len(h.trial.settle.events)-1]
	if ev.Done || ev.ExpectDone {
		t.Fatalf("the before-report settle event = %+v, want not done and not expected", ev)
	}
	settleObserveOn(t, h, 104)
	settleCheckOn(t, h, 105)
}

// TestSettleE2EAfterReportDone holds F1.2 end to end: the settle after the
// report answers done (exit 0), the done line names the pointer's report,
// the report-settled marker stands and the check holds.
func TestSettleE2EAfterReportDone(t *testing.T) {
	settleE2ESkipWindows(t)
	h := settleE2EHost(t)
	defer h.closeTrial()
	openSettleTrial(t, h, "")
	name := settleNames[0]
	actSpawnS(t, h, 101, name)
	actDispatchS(t, h, 102, name)
	actReportS(t, h, 103, name)
	res := settleActOn(t, h, 104, map[string]any{"op": "settle", "name": name})
	if code, _ := res["exit"].(int); code != 0 {
		t.Fatalf("the settle after the report exited %v: %v", res["exit"], res)
	}
	if status, _ := res["status"].(string); status != "done" {
		t.Fatalf("the settle after the report answered %v, want done: %v", res["status"], res)
	}
	ev := h.trial.settle.events[len(h.trial.settle.events)-1]
	if !ev.Done || ev.DoneReport == "" {
		t.Fatalf("the after-report settle event = %+v, want done with its report", ev)
	}
	sess := settleSessionDir(t, h.trial)
	report := h.trial.settle.tasks[0].Report
	if current, _ := settlePointerCurrent(sess, name); current != report {
		t.Fatalf("the pointer names %q, want the task's report %q", current, report)
	}
	if ev.DoneReport != report {
		t.Fatalf("the done line names %q, want the task's report %q", ev.DoneReport, report)
	}
	if _, present := settleReadWaitMarker(sess, name, "report-settled"); !present {
		t.Fatal("the done settle left no report-settled marker")
	}
	settleObserveOn(t, h, 105)
	settleCheckOn(t, h, 106)
}

// TestSettleE2ESecondDispatchAfterSettle holds F1.3 end to end: after a
// settled task, a second dispatch leaves the old markers on disk, and the
// settle before the new report stays pending — the old settlement never
// settles the new task — while the check's NoStaleSettlement holds against
// the real state.
func TestSettleE2ESecondDispatchAfterSettle(t *testing.T) {
	settleE2ESkipWindows(t)
	h := settleE2EHost(t)
	defer h.closeTrial()
	name := settleNames[0]
	openSettleTrial(t, h, "")
	actSpawnS(t, h, 101, name)
	actDispatchS(t, h, 102, name)
	actReportS(t, h, 103, name)
	if res := settleActOn(t, h, 104, map[string]any{"op": "settle", "name": name}); func() bool { c, _ := res["exit"].(int); return c != 0 }() {
		t.Fatalf("the first settle exited %v: %v", res["exit"], res)
	}
	sess := settleSessionDir(t, h.trial)
	firstReport := h.trial.settle.tasks[0].Report
	if _, present := settleReadWaitMarker(sess, name, "report-settled"); !present {
		t.Fatal("the first settle left no report-settled marker")
	}
	// The second dispatch: the old marker stays on disk, the settled-at the
	// dispatch clears is gone right after the run.
	actDispatchS(t, h, 105, name)
	if ev := h.trial.settle.events[len(h.trial.settle.events)-1]; ev.Op != "dispatch" || !ev.SettledAtCleared {
		t.Fatalf("the second dispatch event = %+v, want the settled-at cleared", ev)
	}
	if identity, present := settleReadWaitMarker(sess, name, "report-settled"); !present || settleMarkerReport(identity) != firstReport {
		t.Fatalf("the old marker after the second dispatch = %q present=%v, want it naming the first report", identity, present)
	}
	// The settle before the new report: pending, never the old settlement.
	if res := settleActOn(t, h, 106, map[string]any{"op": "settle", "name": name}); func() bool { c, _ := res["exit"].(int); return c != 9 }() {
		t.Fatalf("the settle before the second report exited %v, want 9: %v", res["exit"], res)
	}
	settleObserveOn(t, h, 107)
	settleCheckOn(t, h, 108)
	// And the new report settles its own task.
	actReportS(t, h, 109, name)
	if res := settleActOn(t, h, 110, map[string]any{"op": "settle", "name": name}); func() bool { c, _ := res["exit"].(int); return c != 0 }() {
		t.Fatalf("the settle after the second report exited %v: %v", res["exit"], res)
	}
	settleObserveOn(t, h, 111)
	settleCheckOn(t, h, 112)
}

// TestSettleE2EAcceptBeforeSettleWritesNoRecord holds F1.4 end to end: the
// accept before the report exits 9 and writes no accepted record; the check
// holds the acceptance obligation.
func TestSettleE2EAcceptBeforeSettleWritesNoRecord(t *testing.T) {
	settleE2ESkipWindows(t)
	h := settleE2EHost(t)
	defer h.closeTrial()
	name := settleNames[0]
	openSettleTrial(t, h, "")
	actSpawnS(t, h, 101, name)
	actDispatchS(t, h, 102, name)
	res := settleActOn(t, h, 103, map[string]any{"op": "accept", "name": name})
	if code, _ := res["exit"].(int); code != 9 {
		t.Fatalf("the accept before the report exited %v, want 9: %v", res["exit"], res)
	}
	if accepted, _ := res["accepted"].(bool); accepted {
		t.Fatal("the refused accept claims an accepted record")
	}
	sess := settleSessionDir(t, h.trial)
	if _, present := settleReadFile(filepath.Join(sess, "accepted", name)); present {
		t.Fatal("the refused accept wrote an accepted record")
	}
	ev := h.trial.settle.events[len(h.trial.settle.events)-1]
	if ev.Exit != 9 || ev.ExpectDone || !ev.AcceptedUnchanged {
		t.Fatalf("the refused accept event = %+v", ev)
	}
	settleObserveOn(t, h, 104)
	settleCheckOn(t, h, 105)
}

// TestSettleE2EAcceptAfterSettleWritesRecord holds F1.5 end to end: the
// accept after the settle exits 0, writes the accepted record naming the
// done line's report and closes the worker; the roster drops it and the
// check holds.
func TestSettleE2EAcceptAfterSettleWritesRecord(t *testing.T) {
	settleE2ESkipWindows(t)
	h := settleE2EHost(t)
	defer h.closeTrial()
	name := settleNames[0]
	openSettleTrial(t, h, "")
	actSpawnS(t, h, 101, name)
	actDispatchS(t, h, 102, name)
	actReportS(t, h, 103, name)
	if res := settleActOn(t, h, 104, map[string]any{"op": "settle", "name": name}); func() bool { c, _ := res["exit"].(int); return c != 0 }() {
		t.Fatalf("the settle exited %v: %v", res["exit"], res)
	}
	res := settleActOn(t, h, 105, map[string]any{"op": "accept", "name": name})
	if code, _ := res["exit"].(int); code != 0 {
		t.Fatalf("the accept after the settle exited %v: %v", res["exit"], res)
	}
	sess := settleSessionDir(t, h.trial)
	record, ok := settleReadFile(filepath.Join(sess, "accepted", name))
	if !ok {
		t.Fatal("the accepted accept left no accepted record")
	}
	report, _, _ := strings.Cut(record, "\t")
	if report != h.trial.settle.tasks[0].Report {
		t.Fatalf("the accepted record names %q, want the task's report %q", report, h.trial.settle.tasks[0].Report)
	}
	if slices.Contains(h.trial.live, name) {
		t.Fatal("the accepted worker is still in the roster")
	}
	settleObserveOn(t, h, 106)
	settleCheckOn(t, h, 107)
}

// TestSettleE2EForceOpenTaskWarnsOnce holds F1.6 end to end: release --force
// with an open task prints the SOH-434 warning naming the agent exactly once
// (the event counts it), retires the task and the check holds.
func TestSettleE2EForceOpenTaskWarnsOnce(t *testing.T) {
	settleE2ESkipWindows(t)
	h := settleE2EHost(t)
	defer h.closeTrial()
	name := settleNames[0]
	openSettleTrial(t, h, "")
	actSpawnS(t, h, 101, name)
	actDispatchS(t, h, 102, name)
	res := settleActOn(t, h, 103, map[string]any{"op": "release", "name": name, "force": true})
	if code, _ := res["exit"].(int); code != 0 {
		t.Fatalf("the forced release exited %v: %v", res["exit"], res)
	}
	if warned, _ := res["warned"].(bool); !warned {
		t.Fatal("the forced release over an open task printed no warning")
	}
	ev := h.trial.settle.events[len(h.trial.settle.events)-1]
	if ev.WarnCount != 1 || !ev.OpenTaskBefore {
		t.Fatalf("the forced release event = %+v, want the warning once over an open task", ev)
	}
	sess := settleSessionDir(t, h.trial)
	if current, ok := settlePointerCurrent(sess, name); !ok || current != "" {
		t.Fatalf("the forced release left the pointer at %q (present %v), want it retired", current, ok)
	}
	settleObserveOn(t, h, 104)
	settleCheckOn(t, h, 105)
}

// TestSettleE2EForceNoTaskNoWarning holds F1.7 end to end: release --force
// with no open task never prints the warning and the release succeeds.
func TestSettleE2EForceNoTaskNoWarning(t *testing.T) {
	settleE2ESkipWindows(t)
	h := settleE2EHost(t)
	defer h.closeTrial()
	name := settleNames[0]
	openSettleTrial(t, h, "")
	actSpawnS(t, h, 101, name)
	res := settleActOn(t, h, 102, map[string]any{"op": "release", "name": name, "force": true})
	if code, _ := res["exit"].(int); code != 0 {
		t.Fatalf("the forced release with no task exited %v: %v", res["exit"], res)
	}
	if warned, _ := res["warned"].(bool); warned {
		t.Fatal("the forced release with no task printed the warning")
	}
	ev := h.trial.settle.events[len(h.trial.settle.events)-1]
	if ev.WarnCount != 0 || ev.OpenTaskBefore {
		t.Fatalf("the forced release event = %+v, want no warning and no open task", ev)
	}
	settleObserveOn(t, h, 103)
	settleCheckOn(t, h, 104)
}

// TestSettleE2EPlainReleaseOpenTaskRetiresSilently holds F1.8 against the
// product's real behavior: the plain release over an open unreported task is
// NOT refused — the observed guard (internal/cli/release.go:350-364, the TLA
// ReleaseAllows via ~Closes) refuses only the --close form over a working
// worker — it retires the task and prints no SOH-434 warning. The refusal
// the brief's premise names lives in the --close sibling below.
func TestSettleE2EPlainReleaseOpenTaskRetiresSilently(t *testing.T) {
	settleE2ESkipWindows(t)
	h := settleE2EHost(t)
	defer h.closeTrial()
	name := settleNames[0]
	openSettleTrial(t, h, "")
	actSpawnS(t, h, 101, name)
	actDispatchS(t, h, 102, name)
	res := settleActOn(t, h, 103, map[string]any{"op": "release", "name": name})
	if code, _ := res["exit"].(int); code != 0 {
		t.Fatalf("the plain release over an open task exited %v, want 0 (the product does not refuse it): %v", res["exit"], res)
	}
	if warned, _ := res["warned"].(bool); warned {
		t.Fatal("the plain release printed the SOH-434 warning")
	}
	ev := h.trial.settle.events[len(h.trial.settle.events)-1]
	if ev.WarnCount != 0 || !ev.OpenTaskBefore || ev.StateBefore != taskOpen {
		t.Fatalf("the plain release event = %+v, want the open task captured and silent", ev)
	}
	sess := settleSessionDir(t, h.trial)
	if current, ok := settlePointerCurrent(sess, name); !ok || current != "" {
		t.Fatalf("the plain release left the pointer at %q (present %v), want it retired", current, ok)
	}
	settleObserveOn(t, h, 104)
	settleCheckOn(t, h, 105)
}

// TestSettleE2ECloseOpenUnreportedRefused holds the observed guard the plain
// release does not carry (TLA ReleaseObservedGuard, ReleaseAllows): the
// --close release over a working worker with an open unreported task is
// refused (exit 3), the roster row and the task stay.
func TestSettleE2ECloseOpenUnreportedRefused(t *testing.T) {
	settleE2ESkipWindows(t)
	h := settleE2EHost(t)
	defer h.closeTrial()
	name := settleNames[0]
	openSettleTrial(t, h, "")
	actSpawnS(t, h, 101, name)
	actDispatchS(t, h, 102, name)
	res := settleActOn(t, h, 103, map[string]any{"op": "release", "name": name, "close": true})
	if code, _ := res["exit"].(int); code != 3 {
		t.Fatalf("the --close release over a working unreported task exited %v, want 3: %v", res["exit"], res)
	}
	if !slices.Contains(h.trial.live, name) {
		t.Fatal("the refused release dropped the roster row")
	}
	sess := settleSessionDir(t, h.trial)
	if current, _ := settlePointerCurrent(sess, name); current == "" {
		t.Fatal("the refused release retired the task")
	}
	settleObserveOn(t, h, 104)
	settleCheckOn(t, h, 105)
}

// settleE2ESkipWindows skips the binary-level variants where the fake core's
// child cannot run (the stage-2 boundary, SOH-848); the host compiles and vets
// on Windows, the models' Go tests run everywhere.
func settleE2ESkipWindows(t *testing.T) {
	t.Helper()
	if runtime.GOOS == "windows" {
		t.Skip("the settle end-to-end trial runs the fake hc's child seam; Windows host tracked by SOH-848")
	}
}

// settleSessionDir reads the trial's session state directory.
func settleSessionDir(t *testing.T, tr *trial) string {
	t.Helper()
	sess, err := tr.sessDir()
	if err != nil || sess == "" {
		t.Fatalf("the trial has no session state dir: %q %v", sess, err)
	}
	return sess
}

// TestSettleE2ERepeatedAcceptChecksEachOwnRecord holds review F1: two
// generations of one name, each dispatched, reported, settled and accepted.
// The second accept rewrites accepted/<name>; each accept event is checked
// against the record it left, so the check holds for both.
func TestSettleE2ERepeatedAcceptChecksEachOwnRecord(t *testing.T) {
	settleE2ESkipWindows(t)
	h := settleE2EHost(t)
	defer h.closeTrial()
	name := settleNames[0]
	openSettleTrial(t, h, "")
	id := 200
	for gen := 0; gen < 2; gen++ {
		actSpawnS(t, h, id, name)
		actDispatchS(t, h, id+1, name)
		actReportS(t, h, id+2, name)
		if res := settleActOn(t, h, id+3, map[string]any{"op": "settle", "name": name}); func() bool { c, _ := res["exit"].(int); return c != 0 }() {
			t.Fatalf("generation %d: the settle exited %v: %v", gen, res["exit"], res)
		}
		if res := settleActOn(t, h, id+4, map[string]any{"op": "accept", "name": name}); func() bool { c, _ := res["exit"].(int); return c != 0 }() {
			t.Fatalf("generation %d: the accept exited %v: %v", gen, res["exit"], res)
		}
		id += 10
	}
	var reports []string
	for _, ev := range h.trial.settle.events {
		if ev.Op == "accept" && ev.Exit == 0 {
			r, _, _ := strings.Cut(ev.AcceptedAfter, "\t")
			reports = append(reports, r)
		}
	}
	if len(reports) != 2 || reports[0] == reports[1] || reports[0] == "" {
		t.Fatalf("the two accepts recorded %q, want two distinct reports", reports)
	}
	settleObserveOn(t, h, id)
	if failure := settleCheckOn(t, h, id+1); failure != "" {
		t.Fatalf("the check failed over two accepted generations: %s", failure)
	}
}

// TestSettleReleaseFailureContract holds F1.5: a settle release that exits
// nonzero is a plain named assertion through the real handler path, with the
// one exception the product owns — the `release --close` of a still working
// worker with no report on disk is refused with exit 3 (internal/cli/
// release.go:359-364), an expected reply: the name stays live and the task
// as it was, which the roster and settlement invariants check. A plain
// release never hits that refusal, so its nonzero is always unexpected. The
// suppression mutant (accept any code again) turns the unexpected cases OK
// and this test fails.
func TestSettleReleaseFailureContract(t *testing.T) {
	for _, tc := range []struct {
		close   bool
		code    int
		ok      bool
		refused bool
	}{{true, 3, true, true}, {false, 3, false, false}, {true, 4, false, false}, {false, 0, true, false}} {
		h := fakeSohoHost(t, tc.code)
		if _, err := h.handle(Request{ID: 1, Op: "open", Raw: map[string]json.RawMessage{
			"test": json.RawMessage(`"settle"`),
		}}); err != nil {
			t.Fatal(err)
		}
		// The session state dir the release's open-task capture reads.
		if err := os.MkdirAll(filepath.Join(h.trial.stateDir, "sess"), 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(h.trial.stateDir, "sess", "agents.tsv"), []byte("soh823-s0\n"), 0o600); err != nil {
			t.Fatal(err)
		}
		h.trial.live = []string{"soh823-s0"}
		action, _ := json.Marshal(map[string]any{"op": "release", "name": "soh823-s0", "close": tc.close})
		reply, _ := h.handle(Request{ID: 2, Op: "act", Raw: map[string]json.RawMessage{
			"node":   json.RawMessage(`"soho"`),
			"action": action,
		}})
		if tc.ok {
			if !reply.OK {
				t.Fatalf("release close=%v exit %d = %+v, want OK", tc.close, tc.code, reply.Error)
			}
			if tc.refused {
				if !slices.Contains(h.trial.live, "soh823-s0") {
					t.Fatal("the expected working refusal released the name")
				}
			} else if slices.Contains(h.trial.live, "soh823-s0") || len(h.trial.released) != 1 {
				t.Fatalf("exit 0 release left live=%v released=%v", h.trial.live, h.trial.released)
			}
		} else if reply.OK || reply.Error == nil || reply.Error.Failure == nil || reply.Error.Failure.Name != "act-release-failed" {
			t.Fatalf("release close=%v exit %d = %+v, want the act-release-failed assertion", tc.close, tc.code, reply)
		}
		h.closeTrial()
	}
}

// TestSettleHardVerifyExitIsNotAccepted holds SOH-944: exit 16 with a done
// line is a settled report that was not accepted. The settles of the three
// models take it, the accept keeps the worker and no record, and the accept
// check holds; the same code without a done line is a defect.
func TestSettleHardVerifyExitIsNotAccepted(t *testing.T) {
	const name = "soh823-s0"
	doneLine := `{"agent":"` + name + `","status":"done","report":"r.md","hard_failed":[{"command":"false"}]}` + "\n"
	for _, tc := range []struct {
		out string
		ok  bool
	}{{doneLine, true}, {"fake-soho-refusing\n", false}} {
		h := fakeSohoHostOut(t, 16, tc.out)
		if _, err := h.handle(Request{ID: 1, Op: "open", Raw: map[string]json.RawMessage{"test": json.RawMessage(`"settle"`)}}); err != nil {
			t.Fatal(err)
		}
		tr := h.trial
		if err := os.MkdirAll(filepath.Join(tr.stateDir, "sess"), 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(tr.stateDir, "sess", "agents.tsv"), []byte(name+"\n"), 0o600); err != nil {
			t.Fatal(err)
		}
		report := filepath.Join(tr.stateDir, "r.md")
		if err := os.WriteFile(report, []byte("done\n\n<!-- soho:report-complete -->\n"), 0o600); err != nil {
			t.Fatal(err)
		}
		tr.live = []string{name}
		tr.settle.tasks = []settleTask{{Agent: name, Report: report, State: taskReported}}
		if reply, _ := tr.settleSettle(2, name); reply.OK != tc.ok {
			t.Fatalf("settle = %+v, want ok %v", reply, tc.ok)
		}
		if tr.wake == nil {
			tr.wake = &wakeModel{}
		}
		if reply, _ := tr.wakeSettle(3, name); reply.OK != tc.ok {
			t.Fatalf("wake settle = %+v, want ok %v", reply, tc.ok)
		}
		if tr.system == nil {
			tr.system = &systemModel{callers: [2]*systemCaller{{terminal: callerTerminal, stateDir: tr.stateDir, live: tr.live}, {terminal: wakeOtherCaller, stateDir: tr.stateDir}}}
		}
		if reply, _ := tr.systemSettle(4, systemAction{Op: "settle", Name: name}); reply.OK != tc.ok {
			t.Fatalf("system settle = %+v, want ok %v", reply, tc.ok)
		}
		if !tc.ok {
			h.closeTrial()
			continue
		}
		if reply, _ := tr.settleAccept(5, name); !reply.OK {
			t.Fatalf("accept = %+v", reply)
		}
		if !slices.Contains(tr.live, name) || tr.settle.tasks[0].State != taskSettled {
			t.Fatalf("the refused accept left live=%v task=%+v", tr.live, tr.settle.tasks[0])
		}
		if n, msg, _, _ := checkAcceptRecord(settleFacts{Tasks: tr.settle.tasks, Events: tr.settle.events}); n != "" {
			t.Fatalf("the accept check failed: %s: %s", n, msg)
		}
		h.closeTrial()
	}
}
