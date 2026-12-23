// SOH-944: the Hard verify: lines of a settled report. They run through the
// executor of the Verify: lines (verify.go), but their outcome decides the
// wait's exit code: anything other than verified makes a done report exit
// HardVerifyExit, and `soho accept` refuses it.
//
// Every path that cannot prove a pass is a failure. The result is kept in
// <state>/wait/<agent>.hard-verify-<hash of the report path>, tied to the
// identity of the report file, so a later wait answers from the record
// without running anything. A lock the OS drops with its process serializes
// the waits on one report: the loser reads the winner's result, and a record
// still marked running after the lock is free means the run died.

package wait

import (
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

// hardVerifyRecord is the kept result of one report.
type hardVerifyRecord struct {
	Version  int              `json:"version"`
	Identity string           `json:"identity"`
	State    string           `json:"state"`
	Items    []hardVerifyItem `json:"items"`
	Log      string           `json:"log,omitempty"`
}

// hardVerifyOutcome is what one settle learned: the lines that did not pass,
// out of Total, the evidence directory and the report's identity.
type hardVerifyOutcome struct {
	Failed   []hardVerifyItem
	Total    int
	Log      string
	Identity string
}

// hardVerifyPlan is what the briefs of the task declare: the lines to run,
// the malformed ones (they never run, so they never pass) and the body whose
// Worktree: line applies.
type hardVerifyPlan struct {
	lines     []briefverify.Verify
	malformed []hardVerifyItem
	body      string
}

func (p hardVerifyPlan) empty() bool { return len(p.lines)+len(p.malformed) == 0 }

// failAll is every declared line not-run for one reason.
func (p hardVerifyPlan) failAll(reason string) []hardVerifyItem {
	items := make([]hardVerifyItem, 0, len(p.lines)+len(p.malformed))
	for _, v := range p.lines {
		items = append(items, hardVerifyItem{Line: v.Line, Command: v.Command, Status: "not-run", Reason: reason})
	}
	return append(items, p.malformed...)
}

// readHardVerifyPlan collects the hard lines that hold for a report: those
// of its own brief and, for an amendment, those of every earlier brief of the
// same task, because an amendment leaves the rest of the brief in force. A
// report settled under another name reads the brief of the dispatched path.
func readHardVerifyPlan(sd, agent, report string) hardVerifyPlan {
	current := ""
	var history []any
	if pointer := taskreport.ReadTaskReportPointer(sd, agent); pointer != nil {
		current, _ = sidecarString(pointer, "current")
		value, _ := pointer.Get("history")
		history, _ = value.([]any)
	}
	last := core.LastReport(sd, agent)
	plan := hardVerifyPlan{body: composedBriefBody(sd, report)}
	if plan.body == "" && last != "" && last != report {
		plan.body = composedBriefBody(sd, last)
	}
	bodies := []string{}
	// The history belongs to this report only while the pointer names the
	// task the wait follows.
	if current != "" && (current == report || current == last) {
		for _, member := range history {
			if path, ok := member.(string); ok && path != "" && path != current {
				bodies = append(bodies, composedBriefBody(sd, path))
			}
		}
	}
	bodies = append(bodies, plan.body)
	for _, body := range bodies {
		verifies, malformed := briefverify.ParseHard(body)
		for _, v := range verifies {
			if !slices.ContainsFunc(plan.lines, func(have briefverify.Verify) bool {
				have.Line = v.Line
				return have == v
			}) {
				plan.lines = append(plan.lines, v)
			}
		}
		if len(malformed) > 0 {
			lines := strings.Split(body, "\n")
			for _, m := range malformed {
				raw := strings.TrimSpace(strings.TrimPrefix(lines[m.Line-1], "Hard verify:"))
				plan.malformed = append(plan.malformed, hardVerifyItem{Line: m.Line, Command: raw, Status: "not-run", Reason: "malformed Hard verify line: " + m.Reason})
			}
		}
	}
	return plan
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
	if plan.empty() {
		return hardVerifyOutcome{}
	}
	applies, reason := hardVerifyRole(role, env, cwd)
	if !applies {
		return hardVerifyOutcome{}
	}
	out := hardVerifyOutcome{Total: len(plan.lines) + len(plan.malformed)}
	if reason != "" {
		out.Failed = plan.failAll(reason)
	} else {
		out.Identity, reason = hardVerifyIdentity(sd, agent, report, plan)
		if reason != "" {
			out.Failed = plan.failAll(reason)
		} else {
			out.Failed, out.Log = settleHardVerify(sd, agent, report, plan, out.Identity, ctx, env)
		}
	}
	if len(out.Failed) == 0 {
		return out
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

// settleHardVerify answers from the kept result, or takes the report's lock
// and runs the lines. It returns the lines that did not pass and the evidence
// directory.
func settleHardVerify(sd, agent, report string, plan hardVerifyPlan, identity string, ctx *core.Config, env platform.Env) ([]hardVerifyItem, string) {
	file := hardVerifyFile(sd, agent, report)
	if rec, found, err := readHardVerifyRecord(file); err == nil && found && rec.Identity == identity && rec.State == hardVerifyDone {
		return hardVerifyFailures(plan, rec), rec.Log
	}
	if core.Nowrite(env) {
		return plan.failAll("SOHO_NOWRITE=1: the check cannot run"), ""
	}
	// The holder runs every line within its own bound; past the sum of them
	// the loser stops waiting and fails closed.
	bound := verifyBound(verifyTimeoutSeconds(ctx, env)) + verifyCoreGrace + verifyChildCleanupBound
	deadline := time.Now().Add(time.Duration(len(plan.lines)+1) * bound)
	var unlock func()
	for {
		var err error
		if unlock, err = core.TryLockPath(file + ".lock"); err == nil {
			break
		}
		if !errors.Is(err, core.ErrWorkerLifecycleBusy) {
			return plan.failAll("the result cannot be kept: " + err.Error()), ""
		}
		if !time.Now().Before(deadline) {
			return plan.failAll("another wait still holds the check of this report"), ""
		}
		time.Sleep(hardVerifyPoll)
	}
	defer unlock()
	rec, found, err := readHardVerifyRecord(file)
	if err != nil {
		return plan.failAll("the kept result cannot be read: " + err.Error()), ""
	}
	if found && rec.Identity == identity {
		return hardVerifyFailures(plan, rec), rec.Log
	}
	// The Core path can end the process (an invalid SOHO_BIN), so it resolves
	// before the record says that the run started.
	child := verifyCorePath(ctx, env)
	rec = hardVerifyRecord{Version: 1, Identity: identity, State: hardVerifyRunning}
	if err := writeHardVerifyRecord(file, rec); err != nil {
		return plan.failAll("the result cannot be kept: " + err.Error()), ""
	}
	if skip := verifyReportSkipReason(verifyReportText(sd, agent, report)); skip != "" {
		rec.Items = plan.failAll(skip)
	} else {
		first := 1
		if soft, _ := briefverify.Parse(plan.body); len(soft) > 0 {
			first += len(soft)
		}
		var items []any
		items, rec.Log = runVerifyItems(sd, agent, plan.body, plan.lines, first, child, ctx, env)
		for _, entry := range items {
			rec.Items = append(rec.Items, hardVerifyItemOf(entry))
		}
		rec.Items = append(rec.Items, plan.malformed...)
	}
	rec.State = hardVerifyDone
	if err := writeHardVerifyRecord(file, rec); err != nil {
		return plan.failAll("the result cannot be kept: " + err.Error()), rec.Log
	}
	return hardVerifyFailures(plan, rec), rec.Log
}

// hardVerifyFailures reads a record against the plan: every declared line
// needs its own verified item. A record that never finished passes nothing.
func hardVerifyFailures(plan hardVerifyPlan, rec hardVerifyRecord) []hardVerifyItem {
	if rec.State != hardVerifyDone {
		return plan.failAll("an earlier wait ended before the check finished")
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

// hardVerifyIdentity ties a kept result to one report file and to the lines
// it answers: a path that is used again has another time or content.
func hardVerifyIdentity(sd, agent, report string, plan hardVerifyPlan) (identity, reason string) {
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
	for _, v := range plan.lines {
		_, _ = fmt.Fprintf(h, " %+q", []string{strconv.Itoa(v.Line), v.Command, v.Expect, strconv.Itoa(v.ExitCode), v.Text})
	}
	for _, m := range plan.malformed {
		_, _ = fmt.Fprintf(h, " %d %q", m.Line, m.Command)
	}
	return hex.EncodeToString(h.Sum(nil)), ""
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
	sendWarning(fmt.Sprintf("Hard verify of '%s': %d of %d line(s) did not pass%s; first: '%s': %s. The report cannot be accepted: %s", agent, len(out.Failed), out.Total, where, first.Command, first.Reason, HardVerifyNext(agent)))
	if out.Identity != "" {
		_ = platform.AtomicWrite(filepath.Join(sd, "wait", agent+"."+marker), out.Identity+"\n")
	}
}

// HardVerifyNext says what the orchestrator can do with a report whose hard
// check did not pass.
func HardVerifyNext(agent string) string {
	return fmt.Sprintf("send a correction, or close the worker without acceptance: soho release %s --close", agent)
}

// HardVerifyUnproved reports, without running or writing anything, whether
// the report's task declares Hard verify: lines that no kept result proves.
// It answers release --close, which still closes the worker.
func HardVerifyUnproved(sd, agent, report string, env platform.Env, cwd string) bool {
	plan := readHardVerifyPlan(sd, agent, report)
	if plan.empty() {
		return false
	}
	applies, reason := hardVerifyRole(TaskRole(sd, agent), env, cwd)
	if !applies {
		return false
	}
	if reason != "" {
		return true
	}
	identity, reason := hardVerifyIdentity(sd, agent, report, plan)
	if reason != "" {
		return true
	}
	rec, found, err := readHardVerifyRecord(hardVerifyFile(sd, agent, report))
	return err != nil || !found || rec.Identity != identity || len(hardVerifyFailures(plan, rec)) > 0
}
