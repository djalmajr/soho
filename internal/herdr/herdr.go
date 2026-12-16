// Package herdr is the only Go client for the Herdr CLI.
package herdr

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"strconv"
	"strings"
	"time"

	"github.com/djalmajr/soho/internal/codexenv"
	"github.com/djalmajr/soho/internal/jsonjs"
	"github.com/djalmajr/soho/internal/platform"
	"github.com/djalmajr/soho/internal/text"
	"github.com/djalmajr/soho/internal/workerexit"
)

// legacyLauncherEnvArgs forwards the private Gemini bootstrap only when a
// caller explicitly prepared it for a newly allocated pane. Other kinds and
// adoptions never carry these variables into a shell.
func legacyLauncherEnvArgs(env platform.Env) []string {
	root := env.Get(workerexit.LegacyGeminiLauncherEnv)
	if root == "" {
		return nil
	}
	args := []string{"--env", workerexit.LegacyGeminiLauncherEnv + "=" + root}
	if path := env.Get("PATH"); path != "" {
		args = append(args, "--env", "PATH="+path)
	}
	return args
}

const Timeout = 30 * time.Second

var DefaultRetryPauses = []time.Duration{time.Second, 2 * time.Second}

const notRunning = "not running inside Herdr (HERDR_ENV != 1); refusing to control a session from outside"

type AgentStateResult struct {
	State string
	Cause string
	Seq   any
}
type PaneLayoutResult = platform.RunResult
type TabGetResult struct {
	Ok    bool
	Label string
	Root  string
}
type TabCreateResult struct {
	Ok   bool
	Tab  string
	Root string
}
type PaneSplitResult struct {
	Ok   bool
	Pane string
}
type PaneMoveResult struct {
	Ok   bool
	Pane string
	Tab  string
}
type AgentPromptResult struct {
	Ok  bool
	Raw string
}

func run(args []string, env platform.Env, callCtx ...context.Context) platform.RunResult {
	return runWithTimeout(args, env, Timeout, callCtx...)
}
func runWithTimeout(args []string, env platform.Env, timeout time.Duration, callCtx ...context.Context) platform.RunResult {
	var ctx context.Context
	if len(callCtx) > 0 {
		ctx = callCtx[0]
	}
	return platform.RunCli("herdr", args, platform.RunOptions{Env: env, Context: ctx, TimeoutMs: legacyTimeoutMsUp(timeout)})
}

// legacyTimeoutMsUp converts a duration to whole milliseconds without ever
// shortening it: a positive duration becomes the smallest whole number of
// milliseconds that is not shorter (1.5 ms -> 2, 0.3 ms -> 1, 5 ms -> 5),
// so a caller deadline ending at time.Until(deadline) cannot kill the child
// up to a millisecond early. Zero or negative stays at the truncated value
// the plain conversion produced.
func legacyTimeoutMsUp(d time.Duration) int {
	if d <= 0 {
		return int(d / time.Millisecond)
	}
	ms := d / time.Millisecond
	if d%time.Millisecond != 0 {
		ms++
	}
	return int(ms)
}
func parsed(s string) any { v, _ := jsonjs.Parse([]byte(s)); return v }
func get(v any, keys ...string) any {
	for _, k := range keys {
		o, ok := v.(*jsonjs.Object)
		if !ok {
			return nil
		}
		v, _ = o.Get(k)
	}
	return v
}
func str(v any) string {
	if v == false {
		return ""
	}
	return jsString(v)
}
func ok(r platform.RunResult) bool { return !r.NotFound && r.Status != nil && *r.Status == 0 }
func dieError(r platform.RunResult) int {
	if r.NotFound {
		return 127
	}
	if r.Status != nil {
		return *r.Status
	}
	if r.Signal != "" {
		return 128 + signalNumber(r.Signal)
	}
	return 1
}
func timeoutMsg(what string, d time.Duration) string {
	return fmt.Sprintf("herdr %s timed out after %gs", what, d.Seconds())
}

// RequireEnv verifies the Herdr marker and CLI, using the Codex ancestry
// diagnostic when the marker was stripped by shell_environment_policy.
func RequireEnv(env platform.Env, goos string, pid int, ancestors []codexenv.Process) {
	if env.Get("HERDR_ENV") != "1" {
		platform.Die(codexenv.DiagnoseOutsideHerdr(notRunning, env, goos, pid, ancestors), 2)
	}
	if _, found := platform.FindExecutable("herdr", env, goos); !found {
		platform.Die("herdr CLI not found in PATH", 2)
	}
}

func LiveAgents(env platform.Env, timeout time.Duration) []any {
	if timeout <= 0 {
		timeout = Timeout
	}
	r := runWithTimeout([]string{"agent", "list"}, env, timeout)
	if r.NotFound {
		platform.DieFriction("herdr CLI not found in PATH", 2)
	}
	if r.TimedOut {
		platform.DieFriction(timeoutMsg("agent list", timeout), 4)
	}
	if !ok(r) {
		if r.Stdout != "" {
			_, _ = platform.Stdout.Write([]byte(r.Stdout))
		}
		if r.Stderr != "" {
			_, _ = platform.Stderr.Write([]byte(r.Stderr))
		}
		platform.Die("", dieError(r))
	}
	agents := get(parsed(r.Stdout), "result", "agents")
	if arr, yes := agents.([]any); yes {
		return arr
	}
	platform.DieFriction("herdr agent list returned no agent list", 4)
	return nil
}
func PaneList(env platform.Env, ws string) []any {
	panes, _ := paneListOK(env, []string{"pane", "list", "--workspace", ws})
	return panes
}
func PaneListAll(env platform.Env) []any {
	panes, _ := PaneListAllOK(env)
	return panes
}

// PaneListAllOK is PaneListAll that also reports whether the read
// succeeded, for callers that must tell an empty listing from a failed
// one: a failed run and output with no panes array both report false.
func PaneListAllOK(env platform.Env) ([]any, bool) {
	return paneListOK(env, []string{"pane", "list"})
}

func paneListOK(env platform.Env, args []string) ([]any, bool) {
	r := run(args, env)
	if !ok(r) {
		return []any{}, false
	}
	if a, yes := get(parsed(r.Stdout), "result", "panes").([]any); yes {
		return a, true
	}
	return []any{}, false
}
func TabList(env platform.Env, ws string) []any {
	r := run([]string{"tab", "list", "--workspace", ws}, env)
	if !ok(r) {
		return []any{}
	}
	if a, yes := get(parsed(r.Stdout), "result", "tabs").([]any); yes {
		return a
	}
	return []any{}
}

// AgentReadOK is AgentRead that also reports whether the read succeeded, for
// callers that must tell an empty screen from a failed read.
func AgentReadOK(env platform.Env, agent, source string, lines *int, callCtx ...context.Context) (string, bool) {
	r := agentRead(env, agent, source, lines, callCtx...)
	if !ok(r) {
		return "", false
	}
	return r.Stdout, true
}

// agentRead runs `herdr agent read`. A full-screen TUI (opencode) keeps its
// history on the alternate screen, which Herdr captures only while the agent
// is idle: a `recent` read of a working one fails with agent_not_idle. The
// visible screen is what such an agent shows, so that read takes its place;
// without it every check on a working opencode read an empty screen (the
// prompt of a dispatch or amendment, a quota or auth error).
func agentRead(env platform.Env, agent, source string, lines *int, callCtx ...context.Context) platform.RunResult {
	args := []string{"agent", "read", agent, "--source", source}
	if lines != nil {
		args = append(args, "--lines", fmt.Sprint(*lines))
	}
	r := run(args, env, callCtx...)
	if ok(r) || !strings.HasPrefix(source, "recent") {
		return r
	}
	raw := r.Stderr
	if raw == "" {
		raw = r.Stdout
	}
	if code, _ := errorInfo(raw); code != "agent_not_idle" {
		return r
	}
	return run([]string{"agent", "read", agent, "--source", "visible"}, env, callCtx...)
}

func AgentRead(env platform.Env, agent, source string, lines *int, callCtx ...context.Context) string {
	r := agentRead(env, agent, source, lines, callCtx...)
	if !ok(r) {
		return ""
	}
	return r.Stdout
}

// PaneRead runs `herdr pane read <pane> --source <source> [--lines N]`. It
// reads the pane itself, so it works before (or without) a registered agent:
// a start that failed has no agent to read. ok is false when the read fails.
func PaneRead(env platform.Env, pane, source string, lines *int) (string, bool) {
	args := []string{"pane", "read", pane, "--source", source}
	if lines != nil {
		args = append(args, "--lines", fmt.Sprint(*lines))
	}
	r := run(args, env)
	if !ok(r) {
		return "", false
	}
	return r.Stdout, true
}
func AgentState(target string, env platform.Env, timeout time.Duration, retryPauses []time.Duration, callCtx ...context.Context) AgentStateResult {
	return agentState(target, env, timeout, retryPauses, nil, callCtx...)
}

func agentState(target string, env platform.Env, timeout time.Duration, retryPauses []time.Duration, workingClaudeReply *string, callCtx ...context.Context) AgentStateResult {
	if timeout <= 0 {
		timeout = Timeout
	}
	if retryPauses == nil {
		retryPauses = DefaultRetryPauses
	}
	var r platform.RunResult
	for attempt := 0; ; attempt++ {
		r = runWithTimeout([]string{"agent", "get", target}, env, timeout, callCtx...)
		if attempt >= len(retryPauses) || !transientKill(r) {
			break
		}
		if len(callCtx) == 0 || callCtx[0] == nil {
			time.Sleep(retryPauses[attempt])
		} else {
			timer := time.NewTimer(retryPauses[attempt])
			select {
			case <-timer.C:
			case <-callCtx[0].Done():
			}
			timer.Stop()
			if callCtx[0].Err() != nil {
				break
			}
		}
	}
	empty := AgentStateResult{Seq: ""}
	if r.Error == "ETIMEDOUT" {
		return AgentStateResult{"unavailable", timeoutMsg("agent get", timeout), ""}
	}
	rc := dieError(r)
	raw := r.Stderr
	if raw == "" {
		raw = r.Stdout
	}
	code, msg := errorInfo(raw)
	if code == "agent_not_found" {
		return AgentStateResult{"gone", "", ""}
	}
	if rc == 0 && code == "" {
		v := parsed(r.Stdout)
		ag := get(v, "result", "agent")
		status := str(get(ag, "agent_status"))
		empty.Seq = jsSequence(get(ag, "state_change_seq"))
		if status != "" {
			if workingClaudeReply != nil && status == "working" && str(get(ag, "agent")) == "claude" {
				*workingClaudeReply = r.Stdout
			}
			empty.State = status
			return empty
		}
		raw = "agent get returned no agent_status"
	}
	if code != "" {
		cause := text.SanitizeCause(code + ": " + msg)
		if cause == "" {
			cause = fmt.Sprintf("herdr agent get failed (exit %d)", rc)
		}
		return AgentStateResult{"unavailable", cause, empty.Seq}
	}
	if r.Signal != "" || rc >= 128 {
		signal := r.Signal
		if signal == "" && rc > 128 {
			signal = signalName(rc - 128)
		}
		if signal != "" {
			return AgentStateResult{"unavailable", fmt.Sprintf("herdr agent get was killed (exit %d, %s: memory pressure or an external kill)", rc, signal), empty.Seq}
		}
	}
	if raw == "" {
		raw = fmt.Sprintf("herdr agent get failed (exit %d)", rc)
	}
	cause := text.SanitizeCause(raw)
	if cause == "" {
		cause = fmt.Sprintf("herdr agent get failed (exit %d)", rc)
	}
	return AgentStateResult{"unavailable", cause, empty.Seq}
}
func transientKill(r platform.RunResult) bool {
	if r.NotFound || r.Error == "ETIMEDOUT" {
		return false
	}
	killed := r.Signal != "" || (r.Status != nil && *r.Status >= 128)
	if !killed {
		return false
	}
	for _, s := range []string{r.Stderr, r.Stdout} {
		if jsTruthy(getErrorCode(s)) {
			return false
		}
	}
	return true
}
func errorInfo(raw string) (string, string) {
	v, err := jsonjs.Parse([]byte(raw))
	if err != nil {
		return "", ""
	}
	code := get(v, "error", "code")
	if code == nil || code == false {
		return "", ""
	}
	return jsString(code), jsString(get(v, "error", "message"))
}
func jsSequence(value any) any {
	var number float64
	switch v := value.(type) {
	case json.Number:
		parsed, err := strconv.ParseFloat(string(v), 64)
		if err != nil {
			return ""
		}
		number = parsed
	case float64:
		number = v
	default:
		return ""
	}
	if math.IsNaN(number) || math.IsInf(number, 0) || math.Trunc(number) != number {
		return ""
	}
	if number >= math.MinInt64 && number < math.MaxInt64 {
		return int64(number)
	}
	return number
}
func getErrorCode(raw string) any {
	v, err := jsonjs.Parse([]byte(raw))
	if err != nil {
		return nil
	}
	return get(v, "error", "code")
}
func jsTruthy(v any) bool {
	switch value := v.(type) {
	case nil:
		return false
	case bool:
		return value
	case string:
		return value != ""
	case json.Number:
		number, err := strconv.ParseFloat(string(value), 64)
		return err == nil && number != 0
	case float64:
		return value != 0
	default:
		return true
	}
}
func jsString(v any) string {
	switch value := v.(type) {
	case nil:
		return ""
	case string:
		return value
	case bool:
		if value {
			return "true"
		}
		return "false"
	case *jsonjs.Object:
		return "[object Object]"
	case []any:
		parts := make([]string, len(value))
		for i, item := range value {
			parts[i] = jsString(item)
		}
		return strings.Join(parts, ",")
	default:
		return jsonjs.Stringify(v)
	}
}
func PaneTitle(pane string, title *string, env platform.Env) bool {
	args := []string{"pane", "report-metadata", pane, "--source", "soho"}
	if title == nil {
		args = append(args, "--clear-title")
	} else {
		args = append(args, "--title", *title)
	}
	return ok(run(args, env))
}
func PaneLayout(env platform.Env, pane string) PaneLayoutResult {
	args := []string{"pane", "layout", "--current"}
	if pane != "" {
		args = []string{"pane", "layout", "--pane", pane}
	}
	return run(args, env)
}
func TabGet(tab string, env platform.Env) TabGetResult {
	r := run([]string{"tab", "get", tab}, env)
	v := parsed(r.Stdout)
	return TabGetResult{ok(r), str(get(v, "result", "tab", "label")), str(get(v, "result", "root_pane", "pane_id"))}
}
func TabRename(tab, label string, env platform.Env) bool {
	return ok(run([]string{"tab", "rename", tab, label}, env))
}
func TabCreate(env platform.Env, ws, cwd, label string) TabCreateResult {
	args := []string{"tab", "create", "--workspace", ws, "--cwd", cwd, "--label", label, "--no-focus"}
	if registryDir := env.Get("SOHO_REGISTRY_DIR"); registryDir != "" {
		args = append(args, "--env", "SOHO_REGISTRY_DIR="+registryDir)
	}
	if port := env.Get("SOHO_SPAWN_E2E_PORT"); port != "" {
		args = append(args, "--env", "E2E_PORT="+port)
	}
	args = append(args, legacyLauncherEnvArgs(env)...)
	r := run(args, env)
	v := parsed(r.Stdout)
	if env.Get("SOHO_SPAWN_E2E_PORT") != "" && ok(r) {
		env["SOHO_CREATED_E2E_PANE"] = str(get(v, "result", "root_pane", "pane_id"))
	}
	return TabCreateResult{ok(r), str(get(v, "result", "tab", "tab_id")), str(get(v, "result", "root_pane", "pane_id"))}
}
func PaneSplit(anchor, direction, cwd string, env platform.Env, ratio *string) PaneSplitResult {
	args := []string{"pane", "split", anchor, "--direction", direction, "--cwd", cwd, "--no-focus"}
	if ratio != nil {
		args = append(args, "--ratio", *ratio)
	}
	if registryDir := env.Get("SOHO_REGISTRY_DIR"); registryDir != "" {
		args = append(args, "--env", "SOHO_REGISTRY_DIR="+registryDir)
	}
	if port := env.Get("SOHO_SPAWN_E2E_PORT"); port != "" {
		args = append(args, "--env", "E2E_PORT="+port)
	}
	args = append(args, legacyLauncherEnvArgs(env)...)
	r := run(args, env)
	if env.Get("SOHO_SPAWN_E2E_PORT") != "" && ok(r) {
		env["SOHO_CREATED_E2E_PANE"] = str(get(parsed(r.Stdout), "result", "pane", "pane_id"))
	}
	return PaneSplitResult{ok(r), str(get(parsed(r.Stdout), "result", "pane", "pane_id"))}
}

// PaneMove runs a pane move with the caller's arguments unchanged. The
// result accepts both move_result.pane and the older result.pane response.
func PaneMove(args []string, env platform.Env) PaneMoveResult {
	r := run(append([]string{"pane", "move"}, args...), env)
	if !ok(r) {
		return PaneMoveResult{}
	}
	if strings.TrimSpace(r.Stdout) == "" {
		return PaneMoveResult{Ok: true}
	}
	v, err := jsonjs.Parse([]byte(r.Stdout))
	if err != nil {
		return PaneMoveResult{}
	}
	first, valid := jqPath(v, "result", "move_result", "pane", "pane_id")
	if !valid {
		return PaneMoveResult{}
	}
	id := first
	if id == nil || id == false {
		id, valid = jqPath(v, "result", "pane", "pane_id")
		if !valid {
			return PaneMoveResult{}
		}
	}
	if id == nil || id == false {
		id = ""
	}
	pane, valid := jqPath(v, "result", "move_result", "pane")
	if !valid {
		return PaneMoveResult{}
	}
	tabValue := get(pane, "tab_id")
	tab := jqString(tabValue)
	if tabValue == false {
		tab = "false"
	}
	return PaneMoveResult{Ok: true, Pane: jqString(id), Tab: tab}
}

func jqPath(value any, keys ...string) (any, bool) {
	for _, key := range keys {
		if value == nil {
			return nil, true
		}
		object, ok := value.(*jsonjs.Object)
		if !ok {
			return nil, false
		}
		value, _ = object.Get(key)
	}
	return value, true
}

func jqString(value any) string {
	if value == nil || value == false {
		return ""
	}
	if text, ok := value.(string); ok {
		return text
	}
	return jsonjs.StringifyIndent(value, 2)
}
func CallerAgentName(env platform.Env) string {
	return str(get(parsed(func() string {
		r := run([]string{"agent", "get", env.Get("HERDR_PANE_ID")}, env)
		if !ok(r) {
			return ""
		}
		return r.Stdout
	}()), "result", "agent", "name"))
}
func AgentFocus(agent string, env platform.Env) bool {
	return ok(run([]string{"agent", "focus", agent}, env))
}
func PaneFocusBack(direction, pane string, env platform.Env) bool {
	return ok(run([]string{"pane", "focus", "--direction", direction, "--pane", pane}, env))
}
func AgentSendKeys(agent, key string, env platform.Env) bool {
	return ok(run([]string{"agent", "send-keys", agent, key}, env))
}

// notificationShow runs the best-effort notification and reports the raw
// result. NotificationShow keeps the no-result behavior by delegating to it.
func notificationShow(title, body string, env platform.Env) platform.RunResult {
	return run([]string{"notification", "show", title, "--body", body, "--sound", "done"}, env)
}
func NotificationShow(title, body string, env platform.Env) {
	_ = notificationShow(title, body, env)
}
func PaneClose(pane string, env platform.Env) bool {
	return ok(run([]string{"pane", "close", pane}, env))
}

// PaneGetGone re-queries the pane with `herdr pane get` after a failed close:
// true only when the query fails with the pane_not_found code (the pane is
// already gone). A present pane, or a failure with any other cause, reports
// false so the caller keeps its "still open" report.
func PaneGetGone(pane string, env platform.Env) bool {
	r := run([]string{"pane", "get", pane}, env)
	if ok(r) {
		return false
	}
	raw := r.Stderr
	if raw == "" {
		raw = r.Stdout
	}
	code, _ := errorInfo(raw)
	return code == "pane_not_found"
}
func PaneSendText(pane, text string, env platform.Env, callCtx ...context.Context) bool {
	return ok(run([]string{"pane", "send-text", pane, text}, env, callCtx...))
}
func PaneSendKeys(pane, keys string, env platform.Env, callCtx ...context.Context) bool {
	return ok(run([]string{"pane", "send-keys", pane, keys}, env, callCtx...))
}

// agentPromptRunner executes the bare prompt subprocess. It is a
// variable so tests can fake a runner result the real runner cannot
// produce on every platform (SOH-760); production uses platform.RunCli.
var agentPromptRunner = platform.RunCli

// AgentPrompt runs one bare `agent prompt`. An optional call context
// bounds it together with the fixed Timeout ceiling: the effective
// deadline is the earlier of the caller's remaining time and Timeout,
// so a caller deadline already passed (or expiring mid-prompt) stops
// the prompt instead of waiting out the full Timeout. Without a
// context the behaviour is exactly the former fixed-Timeout run.
func AgentPrompt(agent, prompt string, env platform.Env, callCtx ...context.Context) AgentPromptResult {
	started := time.Now()
	timeout := Timeout
	opts := platform.RunOptions{Env: env, MergeOutput: true}
	var ctx context.Context
	// promptFailure reports why the prompt stopped: a cancelled caller
	// context is a cancellation after the elapsed time, never the
	// full Timeout ceiling as a timeout (SOH-735 F3); a deadline (or
	// no context) keeps the timeout message at the shown budget.
	promptFailure := func() AgentPromptResult {
		if ctx != nil && errors.Is(ctx.Err(), context.Canceled) {
			return AgentPromptResult{false, fmt.Sprintf("herdr agent prompt cancelled after %s", time.Since(started).Truncate(time.Millisecond))}
		}
		shown := timeout
		if shown < 0 {
			shown = 0
		}
		return AgentPromptResult{false, timeoutMsg("agent prompt", shown)}
	}
	if len(callCtx) > 0 && callCtx[0] != nil {
		ctx = callCtx[0]
		opts.Context = ctx
		if deadline, hasDeadline := ctx.Deadline(); hasDeadline {
			if remaining := time.Until(deadline); remaining < timeout {
				timeout = remaining
			}
		}
		if ctx.Err() != nil {
			return promptFailure()
		}
	}
	opts.TimeoutMs = legacyTimeoutMsUp(timeout)
	if opts.TimeoutMs <= 0 {
		opts.TimeoutMs = 1
	}
	r := agentPromptRunner("herdr", []string{"agent", "prompt", agent, prompt}, opts)
	raw := strings.TrimRight(r.Stdout, "\n")
	// A run stopped by the caller's context takes the failure path
	// whatever TimedOut says: the Windows runner reports a cancelled
	// run with TimedOut=false (SOH-760). Only a stopped child (signal
	// or no status of its own) takes that path, so a genuine failure
	// keeps its own output, and a successful run keeps its result.
	if r.TimedOut || (ctx != nil && ctx.Err() != nil && !ok(r) && (r.Signal != "" || r.Status == nil)) {
		return promptFailure()
	}
	return AgentPromptResult{ok(r), raw}
}
