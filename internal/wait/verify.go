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
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"github.com/djalmajr/soho/internal/briefverify"
	"github.com/djalmajr/soho/internal/core"
	"github.com/djalmajr/soho/internal/gate"
	"github.com/djalmajr/soho/internal/jsonjs"
	"github.com/djalmajr/soho/internal/platform"
)

const (
	// verifyDefaultMode is the verify default (SOH-587 decision 1): an
	// invalid value keeps it with one configuration warning per wait run.
	verifyDefaultMode = "on"

	// verifyTimeoutDefault is the verify_timeout_seconds default (decision
	// 1): the gate bound of every Verify: command.
	verifyTimeoutDefault = 300

	// verifyDoneMarker names the wait file recording the report the
	// verification already ran for (decision 8): one run per report.
	verifyDoneMarker = "verify-done"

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

// checkVerify is the wait's done-case call (decision 9): for an implementer
// or critical-implementer report it runs every Verify: line of the composed
// brief and sets verify and verify_log on the wait line when at least one
// item exists (decision 7). verify=off, another role, no composed brief or
// no valid Verify: line leave the line untouched, and the verify-done marker
// keeps a report that settles again from running twice (decision 8).
func checkVerify(sd, agent, report, role string, line *jsonjs.Object, ctx *core.Config, env platform.Env) {
	if role != "implementer" && role != "critical-implementer" {
		return
	}
	if verifyMode(ctx, env) == "off" {
		return
	}
	body := composedBriefBody(sd, report)
	if body == "" {
		return
	}
	verifies, _ := briefverify.Parse(body)
	if len(verifies) == 0 {
		return
	}
	if prev, ok := readWaitFile(sd, agent, verifyDoneMarker); ok && prev == report {
		return
	}
	logDir := filepath.Join(sd, verifyDir, agent+"-"+core.NowStamp(platform.Now()))
	items := runVerifyItems(sd, agent, body, verifies, logDir, ctx, env)
	line.Set("verify", items)
	line.Set("verify_log", logDir)
	writeWaitFile(sd, agent, verifyDoneMarker, report+"\n")
}

// runVerifyItems creates the evidence directory and resolves the worktree
// (decision 3), returning one JSON object per Verify: line. A directory that
// does not exist refuses every item; otherwise the gate runs each command
// and the evidence of item n lands in logDir under the name n (decision 5).
func runVerifyItems(sd, agent, body string, verifies []briefverify.Verify, logDir string, ctx *core.Config, env platform.Env) []any {
	if err := os.MkdirAll(logDir, 0o700); err != nil {
		items := make([]any, 0, len(verifies))
		for _, v := range verifies {
			items = append(items, verifyItem(v, "not-run", fmt.Sprintf("verify log %s could not be created: %v", logDir, err)))
		}
		return items
	}
	dir := verifyWorkdir(sd, agent, body)
	if st, err := os.Stat(dir); err != nil || !st.IsDir() {
		items := make([]any, 0, len(verifies))
		for _, v := range verifies {
			items = append(items, verifyItem(v, "not-run", fmt.Sprintf("worktree %s does not exist", dir)))
		}
		return items
	}
	timeout := verifyBound(verifyTimeoutSeconds(ctx, env))
	items := make([]any, 0, len(verifies))
	for n, v := range verifies {
		items = append(items, runVerifyItem(dir, logDir, n+1, v, timeout))
	}
	return items
}

// verifyWorkdir resolves where the Verify: commands run (decision 3): the
// first Worktree: line of the composed brief, else the worker's cwd in the
// roster (column 6, as the wait reads it elsewhere). It returns "" when
// neither names a directory.
func verifyWorkdir(sd, agent, body string) string {
	if tree := verifyDeclaredWorktree(body); tree != "" {
		return tree
	}
	return field(strings.Split(core.RosterLine(sd, agent), "\t"), 6)
}

// verifyDeclaredWorktree returns the absolute path in the first Worktree:
// line outside fenced code blocks: the path between backticks when the value
// starts with one, else the first field. Text after the path, backticks
// included, is ignored. This is dispatch.DeclaredWorktree's grammar,
// reproduced here because internal/dispatch imports internal/wait and cannot
// be imported back. An invalid first declaration has no tree.
func verifyDeclaredWorktree(body string) string {
	lines := strings.Split(body, "\n")
	fenced := verifyFenceMask(lines)
	for i, line := range lines {
		if fenced[i] || !strings.HasPrefix(line, "Worktree:") {
			continue
		}
		value := strings.TrimSpace(strings.TrimPrefix(line, "Worktree:"))
		tree := ""
		if rest, quoted := strings.CutPrefix(value, "`"); quoted {
			var closed bool
			tree, _, closed = strings.Cut(rest, "`")
			if !closed {
				return ""
			}
		} else if fields := strings.Fields(value); len(fields) > 0 {
			tree = fields[0]
		}
		if filepath.IsAbs(tree) {
			return tree
		}
		return ""
	}
	return ""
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

// runVerifyItem runs one Verify: line through the gate in the worktree and
// compares the outcome with the expectation (decision 6): a command holding
// shell syntax is refused without running, a timeout or a program that does
// not start is not-run, and everything else is verified or failed against
// the expected exit or text.
func runVerifyItem(dir, logDir string, n int, v briefverify.Verify, timeout time.Duration) *jsonjs.Object {
	if token := verifyShellSyntax(v.Command); token != "" {
		return verifyItem(v, "not-run", "shell syntax is not run ("+token+")")
	}
	argv := strings.Fields(v.Command)
	prefix := filepath.Join(logDir, strconv.Itoa(n))
	args := append([]string{prefix, timeout.String(), "--"}, argv...)
	var out, errOut bytes.Buffer
	code := gate.RunIn(dir, args, &out, &errOut)
	res, err := readGateResult(prefix + ".result.json")
	if err != nil {
		reason := fmt.Sprintf("gate exited %d without a result", code)
		if msg := strings.TrimSpace(errOut.String()); msg != "" {
			reason += ": " + msg
		}
		return verifyItem(v, "not-run", reason)
	}
	switch {
	case res.ContextExpired:
		return verifyItem(v, "not-run", "timeout")
	case res.StartError != "":
		return verifyItem(v, "not-run", "start failed: "+res.StartError)
	case res.Signal != "":
		return verifyItem(v, "not-run", "killed by signal "+res.Signal)
	case res.WaitError != "":
		return verifyItem(v, "not-run", "wait failed: "+res.WaitError)
	}
	if v.Expect == "exit" {
		if res.NativeExit == v.ExitCode {
			return verifyItem(v, "verified", "")
		}
		return verifyItem(v, "failed", fmt.Sprintf("exit %d, expected %d", res.NativeExit, v.ExitCode))
	}
	// A text expectation looks at stdout plus stderr, case-sensitive, and
	// never at the exit (decision 6).
	stdout, outErr := os.ReadFile(prefix + ".stdout")
	stderr, errErr := os.ReadFile(prefix + ".stderr")
	if outErr != nil || errErr != nil {
		return verifyItem(v, "not-run", "gate evidence unreadable")
	}
	if strings.Contains(string(stdout)+string(stderr), v.Text) {
		return verifyItem(v, "verified", "")
	}
	return verifyItem(v, "failed", "output lacks "+v.Text)
}

// gateResult is the part of the gate's result.json the verification reads:
// how the started process really ended (internal/gate's resultRecord).
type gateResult struct {
	NativeExit     int    `json:"native_exit"`
	Signal         string `json:"signal"`
	ContextExpired bool   `json:"context_expired"`
	WaitJoined     bool   `json:"wait_joined"`
	WaitError      string `json:"wait_error"`
	StartError     string `json:"start_error"`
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
