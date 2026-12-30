// SOH-587 (stage b1): running the Verify: acceptance lines of a settled
// report at settle time. When the wait's done case settles the report of an
// implementer or critical-implementer task and the verify key is not off
// (decision 1: off|on|warn, default on), every Verify: line of the composed
// brief (decision 2) runs in the task worktree (decision 3) through the gate
// executor (decision 5), and each outcome joins the wait line as verify plus
// verify_log (decision 7). The exit code never changes, and the observer
// never reaches this: only the foreground wait and the dispatch that waits
// settle (decision 9).
//
// The worktree grammar is reproduced here, not imported: internal/dispatch
// imports internal/wait, so DeclaredWorktree's reading of the Worktree: line
// (internal/dispatch/dispatch.go) is duplicated with its fence mask, the way
// internal/briefverify already did for the same reason.

package wait

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"github.com/djalmajr/soho/internal/briefverify"
	"github.com/djalmajr/soho/internal/core"
	"github.com/djalmajr/soho/internal/gate"
	"github.com/djalmajr/soho/internal/gotest"
	"github.com/djalmajr/soho/internal/jsonjs"
	"github.com/djalmajr/soho/internal/once"
	"github.com/djalmajr/soho/internal/platform"
	"github.com/djalmajr/soho/internal/reportscan"
	"github.com/djalmajr/soho/internal/tasks"
	"github.com/djalmajr/soho/internal/worktask"
)

const (
	// verifyDefaultMode is the verify default (SOH-587 decision 1): an
	// invalid value keeps it with one configuration warning per wait run.
	verifyDefaultMode = "on"

	// verifyTimeoutDefault is the verify_timeout_seconds default (decision
	// 1): the gate bound of every Verify: command.
	verifyTimeoutDefault = 300

	// verifyClaimPrefix names the per-report claim files of the wait folder
	// (decision 8, race sweep): <agent>.verify-<short hash of the report
	// path>, created exclusively before the commands run.
	verifyClaimPrefix = "verify-"

	// verifyDir is the state-dir folder holding each run's evidence.
	verifyDir = "verify"
)

// verifyConfigWarned records the invalid configuration values this process
// already warned about: every `soho wait` is one process, so one wait run
// warns once per key and value however many settled rounds it runs, and the
// next run warns again (the slice-time reader's rule).
var verifyConfigWarned = map[string]bool{}

// verifyMode reads the verify key the way the nudge keys read theirs:
// core.Cfg over the environment layer over the file layers, and a value
// core.ConfigValueOk refuses keeps the default with one configuration warning
// per wait run.
func verifyMode(ctx *core.Config, env platform.Env) string {
	raw := core.Cfg(ctx, "verify", verifyDefaultMode, env)
	if core.ConfigValueOk("verify", raw, env, "") {
		return raw
	}
	warnVerifyConfig("verify", raw, verifyDefaultMode)
	return verifyDefaultMode
}

// verifyOnceEnabled reads verify_once the same way: on|off, default on,
// an invalid value warns once per wait run and counts as on.
func verifyOnceEnabled(ctx *core.Config, env platform.Env) bool {
	raw := core.Cfg(ctx, "verify_once", "on", env)
	if core.ConfigValueOk("verify_once", raw, env, "") {
		return raw == "on"
	}
	warnVerifyConfig("verify_once", raw, "on")
	return true
}

// verifyOnceOptions builds the once options of one Verify: line: the
// user age limit and the project declarations, read in one place.
func verifyOnceOptions(env platform.Env, dir string, command string) once.Options {
	envNames, files := core.OnceProjectDecls(env, dir)
	return once.Options{
		Env: env, Cwd: dir, Argv: strings.Fields(command),
		MaxAgeDays: core.OnceMaxAgeDays(env), EnvNames: envNames, Files: files,
	}
}

// verifyReuseEligible reports whether a line may reuse or record a
// `soho once` pass: only an exit-0 expectation. Hard verify: lines
// never reach here with reuse allowed.
func verifyReuseEligible(v briefverify.Verify) bool {
	return v.Expect == "exit" && v.ExitCode == 0
}

// verifyTimeoutSeconds reads verify_timeout_seconds the same way: a positive
// integer of seconds, the default with one warning on any other value.
func verifyTimeoutSeconds(ctx *core.Config, env platform.Env) int {
	raw := core.Cfg(ctx, "verify_timeout_seconds", strconv.Itoa(verifyTimeoutDefault), env)
	if core.ConfigValueOk("verify_timeout_seconds", raw, env, "") {
		if seconds, err := strconv.Atoi(raw); err == nil && seconds > 0 {
			return seconds
		}
	}
	warnVerifyConfig("verify_timeout_seconds", raw, verifyTimeoutDefault)
	return verifyTimeoutDefault
}

// warnVerifyConfig is the configuration warning of the verify readers: an
// invalid value — reached through the config file or through the SOHO_
// environment variable core.Cfg reads first — goes to the friction log and
// stderr through sendWarning, once per wait run, and the default stands.
func warnVerifyConfig(key, raw string, def any) {
	id := key + "\x00" + raw
	if verifyConfigWarned[id] {
		return
	}
	verifyConfigWarned[id] = true
	sendWarning(fmt.Sprintf("invalid value '%s' for %s; using the default %v", raw, key, def))
}

// verifySummary is the outcome summary of one settled report's verification
// (SOH-587 stage b3, decision 1): how many verify items landed in each
// status, whether the run happened at all and the run's evidence directory.
// Without a run every count is zero, LogDir is empty and none of the stage
// b3 effects (the warnings, the partial metric effect, the verify metric
// counts) fire.
type verifySummary struct {
	Ran      bool
	Verified int
	Failed   int
	NotRun   int
	LogDir   string
	// HardFailed counts the Hard verify: lines that did not pass (SOH-944).
	// They stay out of the counts above and out of Ran.
	HardFailed int
	// Gone says that the worker was closed before the lines started (an
	// accept beside this wait): no line ran and no claim was made.
	Gone bool
}

// checkVerify is the wait's done-case call (decision 9): for an implementer
// or critical-implementer report it runs every Verify: line of the composed
// brief and sets verify and verify_log on the wait line when at least one
// item exists (decision 7). verify=off, another role, no composed brief or
// no valid Verify: line leave the line untouched. One run per report
// (decision 8): the report's claim file is created exclusively before the
// commands run, so a report that settles again — or a second wait racing on
// it — never runs them twice. It returns the run's summary (stage b3,
// decision 1): zero without a run, the status counts and the evidence
// directory with one.
func checkVerify(sd, agent, report, role string, line *jsonjs.Object, ctx *core.Config, env platform.Env) verifySummary {
	if role != "implementer" && role != "critical-implementer" {
		return verifySummary{}
	}
	if verifyMode(ctx, env) == "off" {
		return verifySummary{}
	}
	body := composedBriefBody(sd, report)
	if body == "" {
		return verifySummary{}
	}
	verifies, _ := briefverify.Parse(body)
	if len(verifies) == 0 {
		return verifySummary{}
	}
	if !verifyPresentTask(sd, agent, report, env) {
		return verifySummary{Gone: true}
	}
	// The Core path resolves before the claim (third review F1): resolving
	// the launcher or the state root can end the run (an invalid SOHO_BIN),
	// and a run that ended after claiming would leave the report unverified
	// for good once the configuration is fixed.
	child := verifyCorePath(ctx, env)
	// One run per report, claimed before running (decision 8, race sweep):
	// the claim is created with O_CREATE|O_EXCL, so two waits racing on the
	// same report leave exactly one running the commands. Accepted
	// consequence of claiming before running: a wait that dies mid-run
	// leaves this report unverified for good — the claim is never released.
	claimed, err := claimVerifyReport(sd, agent, report)
	if !claimed {
		if err != nil {
			sendWarning("verify: could not claim the report of '" + agent + "': " + err.Error())
		}
		return verifySummary{}
	}
	// SOH-670: a report that changed nothing runs no line. The claim above
	// is still taken, so a later settle does not run them either.
	if reason := verifyReportSkipReason(verifyReportText(sd, agent, report)); reason != "" {
		items := allVerifyItems(verifies, reason)
		line.Set("verify", items)
		return summarizeVerify(items, "")
	}
	items, logDir := runVerifyItems(sd, agent, body, verifies, 1, child, ctx, env, verifyOnceEnabled(ctx, env))
	line.Set("verify", items)
	if logDir != "" {
		line.Set("verify_log", logDir)
	}
	return summarizeVerify(items, logDir)
}

// summarizeVerify counts the statuses of one run's verify items (stage b3):
// the counts agree with the wait line's verify array because the status read
// here is the one verifyItem wrote.
func summarizeVerify(items []any, logDir string) verifySummary {
	summary := verifySummary{Ran: true, LogDir: logDir}
	for _, entry := range items {
		item, ok := entry.(*jsonjs.Object)
		if !ok {
			continue
		}
		status, _ := item.Get("status")
		switch status {
		case "verified":
			summary.Verified++
		case "failed":
			summary.Failed++
		case "not-run":
			summary.NotRun++
		}
	}
	return summary
}

// verifySettleWarnings builds the stage b3 warnings of one settled report's
// verification result, in warning order: verify-failed when at least one
// line failed — modes on and warn both run the verification, so both warn —
// and verify-diverged when the run failed while the report admits no gap at
// all (decision 3: no [partial], [env] or [skipped] item). A not-run item
// counts toward neither warning. Without a run, or without a failed line,
// there is no warning: a summary is zero whenever checkVerify did not run,
// and a run that failed nothing has nothing to report.
func verifySettleWarnings(agent string, summary verifySummary, text string, partial, envCount int) []ReportWarning {
	out := []ReportWarning{}
	if !summary.Ran || summary.Failed == 0 {
		return out
	}
	out = append(out, VerifyFailedWarning(agent, summary.Failed, summary.Verified+summary.Failed, summary.LogDir))
	if partial == 0 && envCount == 0 && metricsMarkerCount(text, "[skipped]") == 0 {
		out = append(out, VerifyDivergedWarning(agent, summary.Failed))
	}
	return out
}

// claimVerifyReport claims the report's verification with an exclusive
// create (O_CREATE|O_EXCL) of <state>/wait/<agent>.verify-<short hash of the
// report path>: it returns true only for the caller that created the file.
// A claim that already exists means the report's verification ran or is
// running. The claim file carries the report path; the claim is never
// released.
func claimVerifyReport(sd, agent, report string) (bool, error) {
	f, err := os.OpenFile(verifyClaimFile(sd, agent, report), os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0o600)
	if err != nil {
		if errors.Is(err, os.ErrExist) {
			return false, nil
		}
		return false, err
	}
	if _, werr := f.WriteString(report + "\n"); werr != nil {
		_ = f.Close()
		return true, werr
	}
	return true, f.Close()
}

// verifyClaimFile is the claim file of one report: the short hash keeps the
// name bounded whatever the report path's length.
func verifyClaimFile(sd, agent, report string) string {
	sum := sha256.Sum256([]byte(report))
	return filepath.Join(sd, "wait", agent+"."+verifyClaimPrefix+hex.EncodeToString(sum[:])[:16])
}

// runVerifyItems creates this run's unique evidence directory and resolves
// the worktree (decision 3), returning one JSON object per Verify: line and
// the evidence directory ("" when it could not be created). A Worktree: line
// that names no absolute path refuses every item (F1): it never falls back
// to another directory. A directory that does not exist refuses every item;
// otherwise each command runs — as a visible child terminal when the Core
// path resolves (SOH-587 stage b2), else through the gate — and the evidence
// of item n lands in logDir under the name n (decision 5). Items are numbered
// from first, so the Hard verify: run never reuses a child name of the
// Verify: run before it.
func runVerifyItems(sd, agent, body string, verifies []briefverify.Verify, first int, child *verifyCore, ctx *core.Config, env platform.Env, reuse bool) ([]any, string) {
	logDir, err := makeVerifyLogDir(sd, agent)
	if err != nil {
		return allVerifyItems(verifies, fmt.Sprintf("verify log could not be created: %v", err)), ""
	}
	dir, state := verifyWorkdir(sd, agent, body)
	if state == verifyWorktreeInvalid {
		return allVerifyItems(verifies, verifyWorktreeReason), logDir
	}
	if st, err := os.Stat(dir); err != nil || !st.IsDir() {
		return allVerifyItems(verifies, fmt.Sprintf("worktree %s does not exist", dir)), logDir
	}
	timeout := verifyBound(verifyTimeoutSeconds(ctx, env))
	// Hand the gate the task number of the agent whose report is
	// checked, the way the gate hands its child the turn file: the
	// child terminal gets it in its environment, and the in-process
	// gate reads the process environment, so it is set here for the
	// run and restored after it.
	queueTask := worktask.CurrentNumber(env, tasks.Holder{State: sd, Agent: agent})
	if child != nil {
		child.queueTask = queueTask
	}
	previousTask, hadPreviousTask := os.LookupEnv(gate.QueueTaskEnvVar)
	if queueTask > 0 {
		_ = os.Setenv(gate.QueueTaskEnvVar, strconv.FormatInt(queueTask, 10))
	} else {
		_ = os.Unsetenv(gate.QueueTaskEnvVar)
	}
	defer func() {
		if hadPreviousTask {
			_ = os.Setenv(gate.QueueTaskEnvVar, previousTask)
		} else {
			_ = os.Unsetenv(gate.QueueTaskEnvVar)
		}
	}()
	items := make([]any, 0, len(verifies))
	for n, v := range verifies {
		items = append(items, runVerifyItemOnce(dir, logDir, agent, first+n, v, timeout, child, ctx, env, reuse))
	}
	if child != nil {
		child.removeTaken()
	}
	return items, logDir
}

// makeVerifyLogDir creates this run's evidence directory (F2): a MkdirTemp
// under <state>/verify named <agent>-<ts>-<random>, so two runs of the same
// agent in the same second never share it and a run never reads another
// run's evidence.
func makeVerifyLogDir(sd, agent string) (string, error) {
	parent := filepath.Join(sd, verifyDir)
	if err := os.MkdirAll(parent, 0o700); err != nil {
		return "", err
	}
	return os.MkdirTemp(parent, agent+"-"+core.NowStamp(platform.Now())+"-")
}

// allVerifyItems is every Verify: line not-run with one reason.
func allVerifyItems(verifies []briefverify.Verify, reason string) []any {
	items := make([]any, 0, len(verifies))
	for _, v := range verifies {
		items = append(items, verifyItem(v, "not-run", reason))
	}
	return items
}

// verifyWorktreeState is the outcome of reading the Worktree: line: absent
// (no line outside fenced code), invalid (a line that names no absolute
// path) or path (a usable absolute path).
type verifyWorktreeState int

const (
	verifyWorktreeAbsent verifyWorktreeState = iota
	verifyWorktreeInvalid
	verifyWorktreePath
)

// verifyWorkdir resolves where the Verify: commands run (decision 3): the
// first Worktree: line of the composed brief when it names an absolute path,
// else the worker's cwd in the roster (column 6, as the wait reads it
// elsewhere). An invalid Worktree: line is its own state (F1): it never
// falls back to the roster cwd.
func verifyWorkdir(sd, agent, body string) (string, verifyWorktreeState) {
	tree, state := verifyDeclaredWorktree(body)
	if state == verifyWorktreePath {
		return tree, state
	}
	if state == verifyWorktreeInvalid {
		return "", state
	}
	return field(strings.Split(core.RosterLine(sd, agent), "\t"), 6), verifyWorktreeAbsent
}

// verifyDeclaredWorktree returns the absolute path in the first Worktree:
// line outside fenced code blocks: the path between backticks when the value
// starts with one, else the first field. Text after the path, backticks
// included, is ignored. This is dispatch.DeclaredWorktree's grammar,
// reproduced here because internal/dispatch imports internal/wait and cannot
// be imported back. F1: an invalid first declaration — a relative path, an
// unclosed backtick, an empty value — is its own state, not the absent one:
// it refuses the run instead of selecting another directory.
func verifyDeclaredWorktree(body string) (string, verifyWorktreeState) {
	line, found := verifyWorktreeLine(body)
	if !found {
		return "", verifyWorktreeAbsent
	}
	value := strings.TrimSpace(strings.TrimPrefix(line, "Worktree:"))
	tree := ""
	if rest, quoted := strings.CutPrefix(value, "`"); quoted {
		var closed bool
		tree, _, closed = strings.Cut(rest, "`")
		if !closed {
			return "", verifyWorktreeInvalid
		}
	} else if fields := strings.Fields(value); len(fields) > 0 {
		tree = fields[0]
	}
	if DeclaredPathAbs(tree) {
		return tree, verifyWorktreePath
	}
	return "", verifyWorktreeInvalid
}

// verifyWorktreeLine is the first Worktree: line outside fenced code.
func verifyWorktreeLine(body string) (string, bool) {
	lines := strings.Split(body, "\n")
	fenced := verifyFenceMask(lines)
	for i, line := range lines {
		if !fenced[i] && strings.HasPrefix(line, "Worktree:") {
			return line, true
		}
	}
	return "", false
}

// verifyFenceMask is internal/dispatch's briefFenceMask reproduced so the
// Worktree: grammar stays a copy: a line belongs to a fenced code block when
// it is a fence line (three or more ` or ~, up to three leading spaces) or
// sits inside one. A fence closes only with the same character, at least as
// many marks, and nothing after but spaces or tabs.
func verifyFenceMask(lines []string) []bool {
	mask := make([]bool, len(lines))
	inFence := false
	fenceChar := byte(0)
	fenceLen := 0
	for i, line := range lines {
		indent := 0
		for indent < len(line) && indent < 4 && line[indent] == ' ' {
			indent++
		}
		if indent <= 3 && indent < len(line) && (line[indent] == '`' || line[indent] == '~') {
			end := indent
			for end < len(line) && line[end] == line[indent] {
				end++
			}
			if end-indent >= 3 {
				if !inFence {
					inFence, fenceChar, fenceLen = true, line[indent], end-indent
				} else if line[indent] == fenceChar && end-indent >= fenceLen && strings.Trim(line[end:], " \t\r") == "" {
					inFence = false
				}
				mask[i] = true
				continue
			}
		}
		mask[i] = inFence
	}
	return mask
}

// verifyBound turns the seconds of verify_timeout_seconds into the gate
// bound, clamped to the gate's 1s..1h limits: the key has no ceiling of its
// own, and the executor refuses a bound outside them. The seconds reach here
// already parsed as a positive int, so no overflow can reach the product.
func verifyBound(seconds int) time.Duration {
	if seconds > int(gate.MaxBound/time.Second) {
		return gate.MaxBound
	}
	if seconds < int(gate.MinBound/time.Second) {
		return gate.MinBound
	}
	return time.Duration(seconds) * time.Second
}

// verifyShellTokens are the shell constructs a Verify: command may not hold
// (decision 4): the gate starts the program directly, so an operator would
// reach the program as an argument instead of chaining, piping or
// redirecting. The two-character tokens are listed first so a left-to-right
// scan names && and || before |.
var verifyShellTokens = []string{"&&", "||", "$(", "|", ";", ">", "<", "`"}

// verifyShellSyntax returns the first shell construct the command holds,
// scanning left to right, or "" when it holds none.
func verifyShellSyntax(command string) string {
	for i := 0; i < len(command); i++ {
		for _, token := range verifyShellTokens {
			if strings.HasPrefix(command[i:], token) {
				return token
			}
		}
	}
	return ""
}

// runVerifyItem runs one Verify: line in the worktree and compares the
// outcome with the expectation: a command holding shell syntax is refused
// without running; the item runs as a visible child terminal when the Core
// path resolved (SOH-587 stage b2), else through the gate in this process.
func runVerifyItem(dir, logDir, agent string, n int, v briefverify.Verify, timeout time.Duration, child *verifyCore) *jsonjs.Object {
	if token := verifyShellSyntax(v.Command); token != "" {
		return verifyItem(v, "not-run", verifyShellSyntaxReason+token+")")
	}
	if child != nil {
		return runVerifyItemCore(child, dir, logDir, agent, n, v, timeout)
	}
	return runVerifyItemGate(dir, logDir, n, v, timeout)
}

// runVerifyItemOnce runs one Verify: or Hard verify: line, reusing a
// `soho once` pass when reuse is allowed and the line is eligible, and
// recording a verified run so the next check reuses it. A failed
// ok / exit 0 line removes every pass of the same base, Hard
// included, and so does one that the time limit or a signal ended. A
// line whose program never started takes nothing away. A lookup doubt runs
// the line as today; a recording error changes nothing in the item.
func runVerifyItemOnce(dir, logDir, agent string, n int, v briefverify.Verify, timeout time.Duration, child *verifyCore, ctx *core.Config, env platform.Env, reuse bool) *jsonjs.Object {
	if token := verifyShellSyntax(v.Command); token != "" {
		return verifyItem(v, "not-run", verifyShellSyntaxReason+token+")")
	}
	if !verifyReuseEligible(v) {
		return runVerifyItem(dir, logDir, agent, n, v, timeout, child)
	}
	opts := verifyOnceOptions(env, dir, v.Command)
	if reuse {
		if rec, doubt := once.LookupReuse(opts); rec != nil && !doubt {
			if data, err := json.Marshal(rec); err == nil {
				_ = platform.AtomicWrite(filepath.Join(logDir, strconv.Itoa(n)+".reused.json"), string(data)+"\n")
			}
			item := jsonjs.O("line", v.Line, "command", v.Command, "status", "verified", "reused", true, "passed_at", rec.Started, "reused_from", rec.Worktree)
			return item
		}
	}
	before, _ := once.ComputeKeyCreatingSalt(opts)
	started := time.Now()
	item := runVerifyItem(dir, logDir, agent, n, v, timeout, child)
	if before == nil {
		return item
	}
	status, _ := item.Get("status")
	switch status {
	case "verified":
		if reuse && verifyChildRecords(child, env, opts.EnvNames) {
			_ = once.WritePass(opts, before, started)
		}
	case "failed":
		_ = once.RemoveByBaseFor(env, before.Base)
	case "not-run":
		// The program ran, or may have run, without a result: an older
		// pass is in doubt.
		if reason, _ := item.Get("reason"); verifyCutReason(reason) {
			_ = once.RemoveByBaseFor(env, before.Base)
		}
	}
	return item
}

// verifyCutReason reports whether a not-run reason is of a program that
// started, or may have started: the time limit or a signal ended it, or
// its outcome could not be read.
func verifyCutReason(reason any) bool {
	text, _ := reason.(string)
	switch text {
	case verifyTimeoutReason, verifyChildUnknownReason, verifyEvidenceReason:
		return true
	}
	return strings.HasPrefix(text, verifySignalReason) || strings.HasPrefix(text, verifyWaitFailedReason) ||
		strings.HasPrefix(text, verifyResultLostReason)
}

// verifyChildRecords reports whether a verified run on the Core child
// path may be recorded: the child runs in the daemon's environment
// with only the wait's PATH, so a project once.env declaration (whose
// values the child cannot be proved to have) or a child that ran
// without the wait's PATH leaves no record.
func verifyChildRecords(child *verifyCore, env platform.Env, envNames string) bool {
	if child == nil {
		return true
	}
	if child.path == "" || child.path != env.Get("PATH") {
		return false
	}
	for _, name := range strings.Split(envNames, ",") {
		if strings.TrimSpace(name) != "" {
			return false
		}
	}
	return true
}

// verifyGateUsageExit is the exit code the gate uses for its own usage and
// reservation refusals, before the program starts.
const verifyGateUsageExit = 2

// runVerifyItemGate runs one Verify: line through the gate in the worktree
// and compares the outcome with the expectation (decision 6): a timeout or a
// program that does not start is not-run, and everything else is verified or
// failed against the expected exit or text.
func runVerifyItemGate(dir, logDir string, n int, v briefverify.Verify, timeout time.Duration) *jsonjs.Object {
	argv := strings.Fields(v.Command)
	prefix := filepath.Join(logDir, strconv.Itoa(n))
	args := append([]string{prefix, timeout.String(), "--"}, argv...)
	var out, errOut bytes.Buffer
	code := gate.RunIn(dir, args, &out, &errOut)
	// Decision 8 (review P3): the gate's own usage or reservation refusal
	// never reads a result.json — a planted one is not this run's outcome.
	// The program's own exit 2 stays distinct: there the gate wrote this
	// run's result and left stderr empty.
	if code == verifyGateUsageExit && errOut.Len() > 0 {
		return verifyItem(v, "not-run", verifyGateRefusal(errOut.String()))
	}
	res, err := readGateResult(prefix + ".result.json")
	if err != nil {
		return verifyItem(v, "not-run", gateWithoutResult(prefix, code, errOut.String()))
	}
	return compareGateOutcome(v, res, prefix)
}

// gateWithoutResult is the reason of a gate that left no result to read. The
// gate writes command.json right before it starts the program, and a refusal
// (the preflight, the queue) comes before it: only with the file may the
// program have run, and the reason says that its result is lost.
func gateWithoutResult(prefix string, code int, stderr string) string {
	reason := fmt.Sprintf("gate exited %d without a result", code)
	if _, err := os.Stat(prefix + ".command.json"); err == nil {
		reason = verifyResultLostReason + reason
	}
	if msg := strings.TrimSpace(stderr); msg != "" {
		reason += ": " + msg
	}
	return reason
}

// compareGateOutcome applies the b1 comparison to a gate result (decision
// 6): the expiry, the start failure, the signal and the wait error classify
// before the exit; the expected exit compares against the native exit, while
// the expected text looks at stdout plus stderr, case-sensitive, and never at
// the exit. Both the in-process gate path and the Core child path — whose
// child runs the same executor — read through it.
func compareGateOutcome(v briefverify.Verify, res gateResult, prefix string) *jsonjs.Object {
	switch {
	case res.QueueWaitExpired:
		reason := res.QueueWaitReason
		if reason == "" {
			reason = verifyQueueWaitReason
		}
		return verifyItem(v, "not-run", reason)
	case res.ContextExpired:
		return verifyItem(v, "not-run", verifyTimeoutReason)
	case res.StartError != "":
		return verifyItem(v, "not-run", verifyStartReason+res.StartError)
	case res.Signal != "":
		return verifyItem(v, "not-run", verifySignalReason+res.Signal)
	case res.WaitError != "":
		return verifyItem(v, "not-run", verifyWaitFailedReason+res.WaitError)
	}
	if v.Expect == "exit" {
		if res.NativeExit == v.ExitCode {
			if res.NativeExit == 0 && gotest.IsGoTestRunCommand(strings.Fields(v.Command)) {
				output, ok := readGateOutput(prefix)
				if !ok {
					return verifyItem(v, "not-run", verifyEvidenceReason)
				}
				if gotest.NoTestRan(strings.Fields(v.Command), output) {
					return verifyItem(v, "failed", "no test matched -run")
				}
			}
			return verifyItem(v, "verified", "")
		}
		return verifyItem(v, "failed", fmt.Sprintf("exit %d, expected %d", res.NativeExit, v.ExitCode))
	}
	stdout, outErr := os.ReadFile(prefix + ".stdout")
	stderr, errErr := os.ReadFile(prefix + ".stderr")
	if outErr != nil || errErr != nil {
		return verifyItem(v, "not-run", verifyEvidenceReason)
	}
	if strings.Contains(string(stdout)+string(stderr), v.Text) {
		if res.NativeExit == 0 && gotest.IsGoTestRunCommand(strings.Fields(v.Command)) && gotest.NoTestRan(strings.Fields(v.Command), string(stdout)+string(stderr)) {
			return verifyItem(v, "failed", "no test matched -run")
		}
		return verifyItem(v, "verified", "")
	}
	return verifyItem(v, "failed", "output lacks "+v.Text)
}

// verifyGateRefusal is the reason of a gate refusal: the gate's first
// diagnostic line, without the "soho: gate: " prefix.
func verifyGateRefusal(stderr string) string {
	for _, line := range strings.Split(stderr, "\n") {
		if msg, found := strings.CutPrefix(strings.TrimSpace(line), "soho: gate: "); found && msg != "" {
			return msg
		}
	}
	return "gate refused the run"
}

// gateResult is the part of the gate's result.json the verification reads:
// how the started process really ended (internal/gate's resultRecord).
type gateResult struct {
	NativeExit       int    `json:"native_exit"`
	Signal           string `json:"signal"`
	ContextExpired   bool   `json:"context_expired"`
	WaitJoined       bool   `json:"wait_joined"`
	WaitError        string `json:"wait_error"`
	StartError       string `json:"start_error"`
	QueueWaitMs      int64  `json:"queue_wait_ms"`
	QueueWaitExpired bool   `json:"queue_wait_expired"`
	QueueWaitReason  string `json:"queue_wait_reason"`
}

func readGateResult(path string) (gateResult, error) {
	var res gateResult
	data, err := os.ReadFile(path)
	if err != nil {
		return gateResult{}, err
	}
	if err := json.Unmarshal(data, &res); err != nil {
		return gateResult{}, err
	}
	return res, nil
}

// readGateOutput reads a gate run's stdout plus stderr evidence.
func readGateOutput(prefix string) (string, bool) {
	stdout, outErr := os.ReadFile(prefix + ".stdout")
	stderr, errErr := os.ReadFile(prefix + ".stderr")
	if outErr != nil || errErr != nil {
		return "", false
	}
	return string(stdout) + string(stderr), true
}

// verifyReportText reads the settled report's text for the SOH-670 skip
// check; an unreadable report reads as empty and runs its lines as today.
func verifyReportText(sd, agent, report string) string {
	text, err := core.ReadReportText(sd, agent, report)
	if err != nil {
		return ""
	}
	return text
}

// The reasons the Hard verify: message tells apart (hard_verify.go).
const (
	verifySkipBlocked        = "report is blocked by scope"
	verifyShellSyntaxReason  = "shell syntax is not run ("
	verifyWorktreeReason     = "Worktree line is not an absolute path"
	verifyStartReason        = "start failed: "
	verifyWaitFailedReason   = "wait failed: "
	verifyResultLostReason   = "result lost: "
	verifyChildUnknownReason = "child outcome unknown"
	verifyEvidenceReason     = "gate evidence unreadable"
	verifyTimeoutReason      = "timeout"
	verifyQueueWaitReason    = "no turn in the queue after 2h0m0s"
	verifySignalReason       = "killed by signal "
)

// verifyReportSkipReason is the SOH-670 skip: "" when the report changed
// something, else the not-run reason every line takes. A scope block as
// read by the canonical reportscan.BlockedByScope (the reader wait
// publishes as blocked_by_scope) blocks the report only when no `## Files
// changed` section exists or its only item is `None` (case-insensitive).
// A blocked report with real changes runs its lines; without a scope block,
// a `## Files changed` section whose only item is `None` still changed nothing.
func verifyReportSkipReason(text string) string {
	if text == "" {
		return ""
	}
	blocked := len(reportscan.BlockedByScope(text)) > 0
	lines := strings.Split(text, "\n")
	mask := verifyFenceMask(lines)
	for i, line := range lines {
		if mask[i] {
			continue
		}
		m := completeHeading.FindStringSubmatch(strings.TrimRight(line, "\r"))
		if m == nil || strings.ToLower(strings.TrimSpace(m[2])) != "files changed" {
			continue
		}
		items := []string{}
		for j := i + 1; j < len(lines); j++ {
			if !mask[j] && completeHeading.MatchString(strings.TrimRight(lines[j], "\r")) {
				break
			}
			if mask[j] {
				continue
			}
			if item := strings.TrimSpace(lines[j]); item != "" {
				items = append(items, item)
			}
		}
		if len(items) == 1 && verifyNoneItem(items[0]) {
			if blocked {
				return verifySkipBlocked
			}
			return "report changed nothing"
		}
		return ""
	}
	if blocked {
		return verifySkipBlocked
	}
	return ""
}

// verifyNoneItem reports whether one Files changed item is just `None`:
// an optional list marker and backticks around it do not change that.
func verifyNoneItem(item string) bool {
	item = strings.TrimSpace(item)
	for _, marker := range []string{"- ", "* ", "+ "} {
		item = strings.TrimPrefix(item, marker)
	}
	item = strings.Trim(strings.TrimSpace(item), "`")
	return strings.EqualFold(item, "none")
}

// verifyItem is one entry of the wait line's verify array (decision 7): the
// brief line the command was read from, the command as written, the outcome
// status and, when the item did not verify, the reason.
func verifyItem(v briefverify.Verify, status, reason string) *jsonjs.Object {
	item := jsonjs.O("line", v.Line, "command", v.Command, "status", status)
	if reason != "" {
		item.Set("reason", reason)
	}
	return item
}
