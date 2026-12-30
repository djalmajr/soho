// SOH-944: the Hard verify: lines of a settled report. They run through the
// executor of the Verify: lines (verify.go), but their outcome decides the
// wait's exit code: anything other than verified makes a done report exit
// HardVerifyExit, and `soho accept` refuses it.
//
// The dispatch keeps the lines themselves before it sends the task, in
// <state>/wait/<agent>.hard-lines-<hash of the report path>, and marks the
// task pointer. The settle reads them from there, so a brief that is gone or
// edited changes nothing. Only a task without either (an older binary sent
// it) reads the composed brief.
//
// Every path that cannot prove a pass is a failure. The result is kept in
// <state>/wait/<agent>.hard-verify-<hash of the report path>, tied to the
// identity of the report file, so a later wait answers from the record
// without running anything. A lock the OS drops with its process serializes
// the waits on one report: the loser reads the winner's result, and a record
// still marked running after the lock is free means the run died, so the
// lines run again.

package wait

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/djalmajr/soho/internal/briefverify"
	"github.com/djalmajr/soho/internal/core"
	"github.com/djalmajr/soho/internal/jsonjs"
	"github.com/djalmajr/soho/internal/platform"
	"github.com/djalmajr/soho/internal/taskreport"
	"github.com/djalmajr/soho/internal/transport"
)

// HardVerifyExit is the exit code of a wait on a done report whose
// Hard verify: check did not pass.
const HardVerifyExit = 16

const (
	hardVerifyRunning = "running"
	hardVerifyDone    = "done"
	hardVerifyPoll    = 100 * time.Millisecond
)

// hardVerifyItem is the outcome of one Hard verify: line. An empty status is
// never a pass.
type hardVerifyItem struct {
	Line    int    `json:"line"`
	Command string `json:"command"`
	Status  string `json:"status"`
	Reason  string `json:"reason,omitempty"`
}

// hardVerifyRecord is the kept result of one report. Report is the identity
// of the report file alone, Identity adds the lines it answers. Attempt
// counts the earlier runs of the same report that died.
type hardVerifyRecord struct {
	Version  int              `json:"version"`
	Identity string           `json:"identity"`
	Report   string           `json:"report"`
	Attempt  int              `json:"attempt,omitempty"`
	State    string           `json:"state"`
	Items    []hardVerifyItem `json:"items"`
	Log      string           `json:"log,omitempty"`
}

// hardVerifyOutcome is what one settle learned: the lines that did not pass,
// out of Total, the evidence directory and the report's identity. Gone says
// the worker is no longer in the roster with this report as its present
// task: the wait answers gone (exit 6) and prints no hard_failed.
type hardVerifyOutcome struct {
	Failed   []hardVerifyItem
	Total    int
	Log      string
	Identity string
	Gone     bool
}

// HardVerifyKey is the task pointer field that says the dispatch kept Hard
// verify: lines for the task.
const HardVerifyKey = "hard_verify"

// hardVerifyLines is what the dispatch keeps: every line that holds for the
// task, its Worktree: line and the number of the first item, after the
// Verify: lines of the same brief.
type hardVerifyLines struct {
	Version   int                  `json:"version"`
	Worktree  string               `json:"worktree"`
	First     int                  `json:"first"`
	Lines     []briefverify.Verify `json:"lines"`
	Malformed []hardVerifyItem     `json:"malformed"`
}

// hardVerifyPlan is what a task declares: the lines to run, the malformed
// ones (they never run, so they never pass), the body whose Worktree: line
// applies and the number of the first item. lost says why the lines of a
// task that has some cannot be read.
type hardVerifyPlan struct {
	lines     []briefverify.Verify
	malformed []hardVerifyItem
	body      string
	first     int
	lost      string
}

func (p hardVerifyPlan) empty() bool { return p.lost == "" && len(p.lines)+len(p.malformed) == 0 }

func (p hardVerifyPlan) total() int { return len(p.failAll("")) }

// failAll is every declared line not-run for one reason.
func (p hardVerifyPlan) failAll(reason string) []hardVerifyItem {
	if p.lost != "" {
		return []hardVerifyItem{{Status: "not-run", Reason: p.lost}}
	}
	items := make([]hardVerifyItem, 0, len(p.lines)+len(p.malformed))
	for _, v := range p.lines {
		items = append(items, hardVerifyItem{Line: v.Line, Command: v.Command, Status: "not-run", Reason: reason})
	}
	return append(items, p.malformed...)
}

// add joins the lines of one composed brief to the plan.
func (p *hardVerifyPlan) add(body string) {
	verifies, malformed := briefverify.ParseHard(body)
	for _, v := range verifies {
		if !slices.ContainsFunc(p.lines, func(have briefverify.Verify) bool {
			have.Line = v.Line
			return have == v
		}) {
			p.lines = append(p.lines, v)
		}
	}
	lines := strings.Split(body, "\n")
	for _, m := range malformed {
		raw := strings.TrimSpace(strings.TrimPrefix(lines[m.Line-1], "Hard verify:"))
		p.malformed = append(p.malformed, hardVerifyItem{Line: m.Line, Command: raw, Status: "not-run", Reason: hardVerifyMalformed + m.Reason})
	}
}

// setBody names the brief whose Worktree: line and Verify: count apply.
func (p *hardVerifyPlan) setBody(body string) {
	soft, _ := briefverify.Parse(body)
	p.body, p.first = body, 1+len(soft)
}

// readHardVerifyPlan returns the lines that hold for a report. A report that
// settled under another name answers for the dispatched one, so the task is
// always the dispatched path. Its kept lines decide; a task marked without
// readable lines is lost.
func readHardVerifyPlan(sd, agent, report string) hardVerifyPlan {
	task := core.LastReport(sd, agent)
	if task == "" {
		task = report
	}
	current, marked := "", false
	var history []any
	if pointer := taskreport.ReadTaskReportPointer(sd, agent); pointer != nil {
		current, _ = sidecarString(pointer, "current")
		value, _ := pointer.Get("history")
		history, _ = value.([]any)
		_, marked = pointer.Get(HardVerifyKey)
	}
	open := current != "" && (current == report || current == task)
	raw, err := os.ReadFile(hardVerifyLinesFile(sd, agent, task))
	switch {
	case err == nil:
		var kept hardVerifyLines
		if json.Unmarshal(raw, &kept) != nil || kept.Version != 1 || kept.First < 1 || len(kept.Lines)+len(kept.Malformed) == 0 {
			return hardVerifyPlan{lost: hardVerifyLost}
		}
		return hardVerifyPlan{lines: kept.Lines, malformed: kept.Malformed, body: kept.Worktree, first: kept.First}
	case !errors.Is(err, os.ErrNotExist) || marked && open:
		return hardVerifyPlan{lost: hardVerifyLost}
	}
	return hardVerifyBriefPlan(sd, report, task, open, history)
}

// hardVerifyBriefPlan reads the lines from the composed briefs, for a task
// an older binary sent: those of its own brief and, for an amendment, those
// of every earlier brief of the same task, because an amendment leaves the
// rest of the brief in force.
func hardVerifyBriefPlan(sd, report, task string, open bool, history []any) hardVerifyPlan {
	plan := hardVerifyPlan{}
	body := composedBriefBody(sd, task)
	if body == "" {
		body = composedBriefBody(sd, report)
	}
	plan.setBody(body)
	// The history belongs to this report only while the pointer names the
	// task the wait follows.
	if open {
		for _, member := range history {
			if path, ok := member.(string); ok && path != "" && path != task {
				plan.add(composedBriefBody(sd, path))
			}
		}
	}
	plan.add(body)
	return plan
}

// HardVerifyTask is the obligation of one agent's open task, which an
// amendment inherits.
type HardVerifyTask struct {
	plan hardVerifyPlan
	// role is the role the task runs with, as the wait reads it.
	role string
}

// ReadHardVerifyTask reads the obligation of the open task.
func ReadHardVerifyTask(sd, agent string) HardVerifyTask {
	return HardVerifyTask{plan: readHardVerifyPlan(sd, agent, core.LastReport(sd, agent)), role: TaskRole(sd, agent)}
}

// AmendRefusal says why the task cannot take an amendment for role, or "".
// A read-only role would drop the lines of an edit task, and lines that
// cannot be read cannot be carried over.
func (t HardVerifyTask) AmendRefusal(role string, env platform.Env, cwd string) string {
	if t.plan.empty() {
		return ""
	}
	if t.plan.lost != "" {
		return t.plan.lost + "; dispatch a new brief, not an amendment"
	}
	if t.amendDrops(role, env, cwd) {
		return fmt.Sprintf("the open task has %d Hard verify line(s), and role '%s' cannot edit, so it never runs them; amend with an edit role, or dispatch a new brief", t.plan.total(), role)
	}
	return ""
}

// AmendWarning says that the lines of the task do not run for role, or "". It
// speaks for the amendments that AmendRefusal lets through: the task already
// ran with a read-only role, so the amendment loses no check.
func (t HardVerifyTask) AmendWarning(role string, env platform.Env, cwd string) string {
	if t.plan.empty() {
		return ""
	}
	if applies, _ := hardVerifyRole(role, env, cwd); applies {
		return ""
	}
	return fmt.Sprintf("the open task has %d Hard verify line(s), and they do not run for role '%s', which cannot edit", t.plan.total(), role)
}

// amendDrops reports whether the lines run for the task's own role and would
// not run for the role of the amendment.
func (t HardVerifyTask) amendDrops(role string, env platform.Env, cwd string) bool {
	if applies, _ := hardVerifyRole(role, env, cwd); applies {
		return false
	}
	applies, _ := hardVerifyRole(t.role, env, cwd)
	return applies
}

// KeepHardVerifyLines keeps the lines of the composed brief, after those the
// amended task already has, and reports whether there are any. It runs
// before the task pointer is published and before anything is sent.
func KeepHardVerifyLines(sd, agent, report, composed string, prior HardVerifyTask) (bool, error) {
	plan := hardVerifyPlan{lines: slices.Clone(prior.plan.lines), malformed: slices.Clone(prior.plan.malformed)}
	plan.add(composed)
	if plan.empty() {
		return false, nil
	}
	plan.setBody(composed)
	worktree, _ := verifyWorktreeLine(composed)
	raw, err := json.Marshal(hardVerifyLines{Version: 1, Worktree: worktree, First: plan.first, Lines: plan.lines, Malformed: plan.malformed})
	if err != nil {
		return false, err
	}
	return true, platform.AtomicWrite(hardVerifyLinesFile(sd, agent, report), string(raw)+"\n")
}

// DropHardVerifyLines removes the kept lines of a task that was not sent.
func DropHardVerifyLines(sd, agent, report string) {
	_ = os.Remove(hardVerifyLinesFile(sd, agent, report))
}

func hardVerifyLinesFile(sd, agent, report string) string {
	sum := sha256.Sum256([]byte(report))
	return filepath.Join(sd, "wait", agent+".hard-lines-"+hex.EncodeToString(sum[:])[:16])
}

// hardVerifyRole reports whether the lines apply to the role, and a reason
// when that cannot be decided. A role known to be read-only never runs them
// (the lint faults such a brief); an unknown role fails closed.
func hardVerifyRole(role string, env platform.Env, cwd string) (applies bool, reason string) {
	if core.RoleIsEditReadOnly(role, env, cwd) {
		return true, ""
	}
	if core.IsReviewRole(role) || role != "" && core.RoleFileReadOnly(role, env, cwd) != "" {
		return false, ""
	}
	return true, fmt.Sprintf("the role '%s' of the task could not be resolved", role)
}

// checkHardVerify settles the Hard verify: lines of one report and sets
// hard_failed on the wait line when at least one did not pass. A brief
// without such lines, or a read-only role, leaves everything untouched, and
// so does a pass.
func checkHardVerify(sd, agent, report, role string, line *jsonjs.Object, ctx *core.Config, env platform.Env, cwd string) hardVerifyOutcome {
	plan := readHardVerifyPlan(sd, agent, report)
	reportID, identity, unread := hardVerifyIdentity(sd, agent, report, plan)
	out := hardVerifyOutcome{Total: plan.total(), Identity: identity}
	if failed, total, log := keptHardVerifyFailure(sd, agent, report, reportID, plan); len(failed) > 0 {
		out.Failed, out.Total, out.Log = failed, total, log
	} else {
		if plan.empty() {
			return hardVerifyOutcome{}
		}
		applies, reason := hardVerifyRole(role, env, cwd)
		switch {
		case !applies:
			return hardVerifyOutcome{}
		case plan.lost != "" || reason != "":
			out.Failed = plan.failAll(reason)
		case unread != "":
			out.Failed = plan.failAll(unread)
		default:
			out.Failed, out.Log, out.Gone = settleHardVerify(sd, agent, report, plan, reportID, identity, ctx, env)
		}
	}
	if len(out.Failed) == 0 {
		return out
	}
	// A failure of a report whose worker has left the roster (or whose present
	// task is another report) answers gone, not 16. Release removes the roster
	// row before the kept result and the kept lines, so what is missing after
	// it never reads as a failed check.
	if !verifyPresentTask(sd, agent, report, env) {
		return hardVerifyOutcome{Total: out.Total, Identity: identity, Gone: true}
	}
	items := make([]any, 0, len(out.Failed))
	for _, item := range out.Failed {
		items = append(items, jsonjs.O("line", item.Line, "command", item.Command, "status", item.Status, "reason", item.Reason))
	}
	line.Set("hard_failed", items)
	if _, set := line.Get("verify_log"); !set && out.Log != "" {
		line.Set("verify_log", out.Log)
	}
	return out
}

// keptHardVerifyFailure returns the failure an earlier wait kept for this
// very report: it refuses the report whatever can still be read of the
// brief. Without a plan, a record that proves no pass of this report is a
// failure too, because only a report with hard lines has one.
func keptHardVerifyFailure(sd, agent, report, reportID string, plan hardVerifyPlan) (failed []hardVerifyItem, total int, log string) {
	rec, found, err := readHardVerifyRecord(hardVerifyFile(sd, agent, report))
	if err == nil && !found {
		return nil, 0, ""
	}
	same := err == nil && reportID != "" && rec.Report == reportID && rec.State == hardVerifyDone
	if same {
		for _, item := range rec.Items {
			if item.Status != "verified" {
				failed = append(failed, item)
			}
		}
	}
	proved := same && len(rec.Items) > 0
	if len(failed) == 0 && plan.empty() && !proved {
		return []hardVerifyItem{{Status: "not-run", Reason: hardVerifyLost}}, 1, ""
	}
	return failed, len(rec.Items), rec.Log
}

// verifyPresentTask reports whether the worker is still in the roster
// with report as its present task: the roster row, and the report as the
// dispatched path (LastReport, or the task pointer's current), or as the
// renamed version of that path the wait follows. A worker of the same name
// with another present task is another task. A row can also be missing with the
// task still open (SOH-942), and a wait settles that report: release retires the
// task pointer before it removes the row, so a pointer that still names the
// report tells the two apart.
func verifyPresentTask(sd, agent, report string, env platform.Env) bool {
	if core.RosterLine(sd, agent) == "" {
		open, ok := completeTaskReportForMissingRoster(sd, agent)
		return ok && open == report
	}
	dispatched := core.LastReport(sd, agent)
	if dispatched == report {
		return true
	}
	if pointer := taskreport.ReadTaskReportPointer(sd, agent); pointer != nil {
		if current, ok := sidecarString(pointer, "current"); ok && current != "" {
			if current == report {
				return true
			}
			if current != dispatched {
				return false
			}
		}
	}
	if dispatched == "" {
		return false
	}
	// The wait reads a scratch report that is gone from its protected mirror.
	mirror := protectedMirror(sd, dispatched)
	if mirror == report {
		return true
	}
	for _, path := range []string{dispatched, mirror} {
		if resolved, _ := resolveRenamedReport(sd, agent, path, env); resolved == report {
			return true
		}
	}
	return false
}

// settleHardVerify answers from the kept result, or takes the report's lock
// and runs the lines. It returns the lines that did not pass, the evidence
// directory and whether the worker left the roster with this report as its
// present task while the check was pending (gone: no line ran, no record
// was written).
func settleHardVerify(sd, agent, report string, plan hardVerifyPlan, reportID, identity string, ctx *core.Config, env platform.Env) ([]hardVerifyItem, string, bool) {
	file := hardVerifyFile(sd, agent, report)
	if rec, found, err := readHardVerifyRecord(file); err == nil && found && rec.Identity == identity && rec.State == hardVerifyDone {
		if !verifyPresentTask(sd, agent, report, env) {
			return nil, "", true
		}
		return hardVerifyFailures(plan, rec), rec.Log, false
	}
	if core.Nowrite(env) {
		return plan.failAll("SOHO_NOWRITE=1: the check cannot run"), "", false
	}
	// The holder runs every line within its own bound; past the sum of them
	// the loser stops waiting and fails closed. A line may wait for its
	// turn in the queue before that, and a loser that gives up early would
	// fail a run that was still waiting.
	bound := verifyBound(verifyTimeoutSeconds(ctx, env)) + verifyCoreGrace + verifyChildCleanupBound
	deadline := hardVerifyLockDeadline(time.Now(), len(plan.lines)+1, bound)
	var unlock func()
	for {
		var err error
		if unlock, err = core.TryLockPath(file + ".lock"); err == nil {
			break
		}
		if !errors.Is(err, core.ErrWorkerLifecycleBusy) {
			return plan.failAll("the result cannot be kept: " + err.Error()), "", false
		}
		if !time.Now().Before(deadline) {
			return plan.failAll("another wait still holds the check of this report"), "", false
		}
		time.Sleep(hardVerifyPoll)
	}
	defer unlock()
	// The lock is held: a wait that lost it to an accept that closed the
	// worker finds no present task here. Answer gone before any line
	// starts, and write no record.
	if !verifyPresentTask(sd, agent, report, env) {
		return nil, "", true
	}
	rec, found, err := readHardVerifyRecord(file)
	if err != nil {
		return plan.failAll("the kept result cannot be read: " + err.Error()), "", false
	}
	// The lock is free, so a record of this report that still says running
	// belongs to a wait that was killed: its lines run again.
	died := found && rec.Identity == identity && rec.State == hardVerifyRunning
	if found && rec.Identity == identity && !died {
		return hardVerifyFailures(plan, rec), rec.Log, false
	}
	attempt := 0
	if died {
		attempt = rec.Attempt + 1
	}
	// The child names a killed run of this path used, also when the report
	// changed since.
	used := 0
	if found && rec.State == hardVerifyRunning {
		used = (rec.Attempt + 1) * len(plan.lines)
	}
	// The Core path can end the process (an invalid SOHO_BIN), so it resolves
	// before the record says that the run started.
	child := verifyCorePath(ctx, env)
	rec = hardVerifyRecord{Version: 1, Identity: identity, Report: reportID, Attempt: attempt, State: hardVerifyRunning}
	if err := writeHardVerifyRecord(file, rec); err != nil {
		return plan.failAll("the result cannot be kept: " + err.Error()), "", false
	}
	// A report that changed no file still runs the lines: their result decides.
	if skip := verifyReportSkipReason(verifyReportText(sd, agent, report)); skip == verifySkipBlocked {
		rec.Items = plan.failAll(skip)
	} else {
		// The child terminals of a killed wait can still run, so another
		// attempt takes other names.
		first := plan.first + attempt*len(plan.lines)
		var items []any
		items, rec.Log = runVerifyItems(sd, agent, plan.body, plan.lines, first, child, ctx, env, false)
		for _, entry := range items {
			rec.Items = append(rec.Items, hardVerifyItemOf(entry))
		}
		rec.Items = append(rec.Items, plan.malformed...)
		if child != nil {
			for n := plan.first; n < plan.first+used; n++ {
				_ = child.runner.RemoveFinishedChild(context.Background(), verifyChildName(agent, n), transport.Call{})
			}
		}
		// The report is the identity the lines answered for: if it changed
		// while they ran, this wait does not pass. The kept result stays
		// under the old identity (the running record just written), so the
		// next wait runs the lines for the new text.
		if _, again, unread := hardVerifyIdentity(sd, agent, report, plan); unread != "" || again != identity {
			return plan.failAll(hardVerifyChanged), rec.Log, false
		}
	}
	rec.State = hardVerifyDone
	if err := writeHardVerifyRecord(file, rec); err != nil {
		return plan.failAll("the result cannot be kept: " + err.Error()), rec.Log, false
	}
	return hardVerifyFailures(plan, rec), rec.Log, false
}

// hardVerifyLockDeadline is how long a wait that lost the lock of the
// hard check waits for the holder: the holder runs one line after the
// other, and each one can wait for its own turn before its bound starts.
func hardVerifyLockDeadline(now time.Time, lines int, bound time.Duration) time.Time {
	return now.Add(time.Duration(lines) * (bound + verifyQueueWaitLimit))
}

// hardVerifyFailures reads a record against the plan: every declared line
// needs its own verified item. A record in an unknown state passes nothing.
func hardVerifyFailures(plan hardVerifyPlan, rec hardVerifyRecord) []hardVerifyItem {
	if rec.State != hardVerifyDone {
		return plan.failAll("the kept result has an unknown state")
	}
	failed := []hardVerifyItem{}
	// By position: two briefs of one task can hold the same command on the
	// same line with another expected result.
	for i, want := range plan.failAll("the kept result does not name this line") {
		switch {
		case i >= len(rec.Items) || rec.Items[i].Line != want.Line || rec.Items[i].Command != want.Command:
			failed = append(failed, want)
		case rec.Items[i].Status != "verified":
			failed = append(failed, rec.Items[i])
		}
	}
	return failed
}

func hardVerifyItemOf(entry any) hardVerifyItem {
	item := hardVerifyItem{}
	obj, ok := entry.(*jsonjs.Object)
	if !ok {
		return item
	}
	if v, ok := obj.Get("line"); ok {
		item.Line, _ = v.(int)
	}
	item.Command, _ = sidecarString(obj, "command")
	item.Status, _ = sidecarString(obj, "status")
	item.Reason, _ = sidecarString(obj, "reason")
	return item
}

// reportFileIdentity hashes one report file alone: its path, size, mtime and
// text, so a path reused for another report (or rewritten) has another
// identity. A report that cannot be read has none.
func reportFileIdentity(sd, agent, report string) (string, string) {
	info, err := core.StatReport(sd, agent, report)
	if err != nil {
		return "", "the report cannot be read: " + err.Error()
	}
	text, err := core.ReadReportText(sd, agent, report)
	if err != nil {
		return "", "the report cannot be read: " + err.Error()
	}
	h := sha256.New()
	_, _ = fmt.Fprintf(h, "%q %d %d %q", report, info.Size(), info.ModTime().UnixNano(), text)
	return hex.EncodeToString(h.Sum(nil)), ""
}

// ReportIdentity is reportFileIdentity for callers outside this package
// (`soho accept`): the identity of a report before a settle and right
// before the acceptance record, so a report that changed in between is
// never accepted as the text that was settled.
func ReportIdentity(sd, agent, report string) (string, bool) {
	id, reason := reportFileIdentity(sd, agent, report)
	return id, reason == ""
}

// hardVerifyIdentity ties a kept result to one report file, and to the lines
// it answers: a path that is used again has another time or content.
func hardVerifyIdentity(sd, agent, report string, plan hardVerifyPlan) (reportID, identity, reason string) {
	reportID, reason = reportFileIdentity(sd, agent, report)
	if reason != "" {
		return "", "", reason
	}
	h := sha256.New()
	// The identity joins the report file's identity to the lines it answers.
	_, _ = fmt.Fprintf(h, "%s", reportID)
	for _, v := range plan.lines {
		_, _ = fmt.Fprintf(h, " %+q", []string{strconv.Itoa(v.Line), v.Command, v.Expect, strconv.Itoa(v.ExitCode), v.Text})
	}
	for _, m := range plan.malformed {
		_, _ = fmt.Fprintf(h, " %d %q", m.Line, m.Command)
	}
	return reportID, hex.EncodeToString(h.Sum(nil)), ""
}

func hardVerifyFile(sd, agent, report string) string {
	sum := sha256.Sum256([]byte(report))
	return filepath.Join(sd, "wait", agent+".hard-verify-"+hex.EncodeToString(sum[:])[:16])
}

func readHardVerifyRecord(file string) (rec hardVerifyRecord, found bool, err error) {
	raw, err := os.ReadFile(file)
	if errors.Is(err, os.ErrNotExist) {
		return hardVerifyRecord{}, false, nil
	}
	if err != nil {
		return hardVerifyRecord{}, false, err
	}
	if err := json.Unmarshal(raw, &rec); err != nil {
		return hardVerifyRecord{}, false, err
	}
	if rec.Version != 1 || rec.Identity == "" {
		return hardVerifyRecord{}, false, errors.New("unknown record")
	}
	return rec, true, nil
}

func writeHardVerifyRecord(file string, rec hardVerifyRecord) error {
	raw, err := json.Marshal(rec)
	if err != nil {
		return err
	}
	return platform.AtomicWrite(file, string(raw)+"\n")
}

// warnHardVerify prints the one warning of a report whose hard check did not
// pass. The marker holds the report's identity, so a reused path warns again;
// a state folder that cannot be written only repeats the warning.
func warnHardVerify(sd, agent string, out hardVerifyOutcome) {
	if len(out.Failed) == 0 {
		return
	}
	const marker = "hard-verify-warned"
	if prev, _ := readWaitFile(sd, agent, marker); out.Identity != "" && prev == out.Identity {
		return
	}
	first := out.Failed[0]
	where := ""
	if out.Log != "" {
		where = " (" + out.Log + ")"
	}
	sendWarning(fmt.Sprintf("Hard verify of '%s': %d of %d line(s) did not pass%s; first: '%s': %s. The report cannot be accepted: %s", agent, len(out.Failed), out.Total, where, first.Command, first.Reason, hardVerifyNext(agent, out.Failed)))
	if out.Identity != "" {
		_ = platform.AtomicWrite(filepath.Join(sd, "wait", agent+"."+marker), out.Identity+"\n")
	}
}

// The reasons that decide what the orchestrator can do.
const (
	hardVerifyMalformed = "malformed Hard verify line: "
	hardVerifyLost      = "the Hard verify lines of the task cannot be read"
	hardVerifyChanged   = "the report changed while the check ran"
)

// HardVerifyNext says what the orchestrator can do with the failures of one
// hard_failed list, given as status and reason pairs.
func HardVerifyNext(agent string, failed [][2]string) string {
	items := make([]hardVerifyItem, 0, len(failed))
	for _, f := range failed {
		items = append(items, hardVerifyItem{Status: f[0], Reason: f[1]})
	}
	return hardVerifyNext(agent, items)
}

func hardVerifyNext(agent string, failed []hardVerifyItem) string {
	var correction, hang, maybeLine, line, environment, lost, changed bool
	for _, item := range failed {
		reason := item.Reason
		switch {
		case reason == hardVerifyChanged:
			changed = true
		case reason == hardVerifyLost:
			lost = true
		case reason == verifySkipBlocked:
			correction = true
		case strings.HasPrefix(reason, hardVerifyMalformed), strings.HasPrefix(reason, verifyShellSyntaxReason), reason == verifyWorktreeReason:
			line = true
		case item.Status == "failed":
			correction, maybeLine = true, true
		case strings.HasPrefix(reason, verifyStartReason):
			// A program that is missing, or one the line misspells.
			environment, maybeLine = true, true
		case reason == verifyTimeoutReason, strings.HasPrefix(reason, verifySignalReason):
			// The code can be the cause, or the machine.
			environment, hang = true, true
		default:
			environment = true
		}
	}
	parts := []string{}
	switch {
	case correction:
		parts = append(parts, "send a correction")
	case hang:
		parts = append(parts, "if the code hangs or crashes, send a correction")
	}
	switch {
	case line:
		parts = append(parts, "dispatch a new brief, not an amendment, with the line fixed or removed")
	case maybeLine:
		parts = append(parts, "if the line itself is wrong, dispatch a new brief, not an amendment, with it fixed or removed")
	}
	if environment {
		parts = append(parts, "repair the environment and ask for a new report")
	}
	if lost {
		parts = append(parts, "dispatch the brief again, not as an amendment")
	}
	if changed {
		parts = append(parts, fmt.Sprintf("read the new report and run 'soho wait %s' again; no correction is asked from the worker", agent))
	}
	return strings.Join(append(parts, fmt.Sprintf("or close the worker without acceptance: soho release %s --close", agent)), "; ")
}

// HardVerifyGap says, without running or writing anything, how the Hard
// verify: check of the report falls short: "did not pass", "did not run", or
// "" when it passed or the task has no such line. It answers release
// --close, which still closes the worker.
func HardVerifyGap(sd, agent, report string, env platform.Env, cwd string) string {
	plan := readHardVerifyPlan(sd, agent, report)
	reportID, identity, _ := hardVerifyIdentity(sd, agent, report, plan)
	failed, _, _ := keptHardVerifyFailure(sd, agent, report, reportID, plan)
	if len(failed) > 0 && failed[0].Reason != hardVerifyLost {
		return "did not pass"
	}
	if len(failed) == 0 && plan.empty() {
		return ""
	}
	if applies, _ := hardVerifyRole(TaskRole(sd, agent), env, cwd); !applies {
		return ""
	}
	rec, found, err := readHardVerifyRecord(hardVerifyFile(sd, agent, report))
	if plan.lost != "" || err != nil || !found || rec.Identity != identity || rec.State != hardVerifyDone {
		return "did not run"
	}
	if len(hardVerifyFailures(plan, rec)) > 0 {
		return "did not pass"
	}
	return ""
}
