package core

import (
	"fmt"
	"os"
	"path/filepath"
	"strconv"

	"github.com/djalmajr/soho/internal/backend"
	"github.com/djalmajr/soho/internal/herdr"
	"github.com/djalmajr/soho/internal/platform"
	"github.com/djalmajr/soho/internal/transport"
)

// callerCheckModeOk reports whether a caller_check value is one of the
// three the key accepts (refuse, warn, off).
func callerCheckModeOk(value string) bool {
	return value == "refuse" || value == "warn" || value == "off"
}

// CallerCheckMode resolves the caller_check policy (DJA-394): refuse by
// default, then warn or off. The SOHO_CALLER_CHECK environment layer wins
// over the file layers; an invalid value in either layer counts as
// refuse.
func CallerCheckMode(ctx *Config, env platform.Env) string {
	if value := env.Get("SOHO_CALLER_CHECK"); value != "" {
		if callerCheckModeOk(value) {
			return value
		}
		return "refuse"
	}
	if ctx != nil {
		if entry, ok := ctx.Entries["caller_check"]; ok && entry.Value != "" {
			if callerCheckModeOk(entry.Value) {
				return entry.Value
			}
		}
	}
	return "refuse"
}

// callerGateLine is the shared mismatch text (the command prefix is
// added by the caller; the friction line is the same text, the `soho: `
// prefix belongs to stderr only). After the fixed sentence it says what the
// session check (DJA-406) found: the two Claude Code sessions when no
// continued-in record links them, and the one other pane that shows this
// process's session. The suggestion is only text; no pane is ever switched.
// nativeOtherTerminalReason is the hcbackend other-terminal mismatch
// reason (SOH-224, hcbackend.CallerReasonOtherTerminal); the legacy
// transports never produce it.
const nativeOtherTerminalReason = "native caller in another terminal"

// The two generic native mismatch reasons (hcbackend.CallerReasonMissesDeclared
// and CallerReasonReusedPID, SOH-224 F1): the chain misses the declared
// terminal's pid, or reaches the pid with a different start time. Both
// render native HC_TERMINAL_ID text; neither may fall through to the
// legacy HERDR_PANE_ID line, which is false on hc (no pane, no shell pid,
// and for a reused pid the tree did reach the pid).
const (
	nativeMissesDeclaredReason = "tree does not reach the caller terminal's process"
	nativeReusedPIDReason      = "tree reaches the caller terminal's pid with a different start time"
)

// IsNativeCallerReason reports whether reason is one of the native
// (hcbackend) caller-mismatch reasons the gate and doctor render with
// HC_TERMINAL_ID text.
func IsNativeCallerReason(reason string) bool {
	return reason == nativeOtherTerminalReason || reason == nativeMissesDeclaredReason || reason == nativeReusedPIDReason
}

// CallerMismatchLine is callerGateLine exported for the doctor, which
// repeats the gate's mismatch text instead of its own (SOH-224 F1).
func CallerMismatchLine(res herdr.CallerCheck) string { return callerGateLine(res) }

func callerGateLine(res herdr.CallerCheck) string {
	if res.Reason == nativeOtherTerminalReason && res.ShownIn != "" {
		return fmt.Sprintf("HC_TERMINAL_ID='%s' claims this process runs in it, but its process tree reaches terminal '%s'; the id was inherited from another process, such as a forked session. ", res.Pane, res.ShownIn)
	}
	if res.Reason == nativeMissesDeclaredReason {
		return fmt.Sprintf("HC_TERMINAL_ID='%s' is a live terminal but this process does not run in it (its process tree does not reach the terminal's process %d); the id was inherited from another process, such as a forked session. ", res.Pane, res.ShellPID)
	}
	if res.Reason == nativeReusedPIDReason {
		return fmt.Sprintf("HC_TERMINAL_ID='%s' is a live terminal but this process does not run in it (its process tree reaches the terminal's pid %d with a different start time, so the pid was reused); the id was inherited from another process, such as a forked session. ", res.Pane, res.ShellPID)
	}
	if res.Reason == herdr.CallerReasonSharedCodexExecutor {
		return SharedCodexCallerDescription(res.Pane, res.CodexSession, res.ShownIn)
	}
	line := fmt.Sprintf("HERDR_PANE_ID='%s' is a live pane but this process does not run in it (its process tree does not reach the pane's shell %d); the id was inherited from another process, such as a forked session. ", res.Pane, res.ShellPID)
	if res.Session != "" && res.PaneSession != "" {
		line += fmt.Sprintf("This process is Claude Code session %s; the pane hosts session %s, and no continued-in record links them. ", res.Session, res.PaneSession)
	}
	if res.ShownIn != "" {
		line += fmt.Sprintf("This Claude Code session is shown in pane '%s'; run with HERDR_PANE_ID=%s. ", res.ShownIn, res.ShownIn)
	}
	return line
}

// SharedCodexCallerDescription formats validated diagnostic fields from the
// shared-executor decision for both the command gate and doctor. It suggests
// a resume command without promoting the mismatch or switching panes.
func SharedCodexCallerDescription(pane, session, shownIn string) string {
	line := fmt.Sprintf("HERDR_PANE_ID='%s' cannot identify this Codex executor: its complete ancestry contains at least two Codex executables, so it may carry another pane's identity. ", pane)
	if shownIn != "" {
		line += fmt.Sprintf("This Codex session is shown in pane '%s'. ", shownIn)
	}
	if session == "" {
		session = "<session>"
	}
	return line + fmt.Sprintf("Resume this agent in the intended pane with 'codex resume --no-daemon %s'. ", session)
}

const callerGateFix = " Run soho from the pane that hosts this agent (a Claude Code background session runs with HERDR_PANE_ID set to the pane that shows it), or set caller_check=warn"

// CallerGate applies the caller_check policy before the command acts on
// the claimed pane (the commands that open, title or write in its name:
// spawn/run/reopen, send, regrid, title, init and the collaborate
// operations that use the caller pane). It is a no-op for
// SOHO_NOWRITE=1, caller_check=off, and for verified and unknown results
// (a pane whose Claude Code session is this process's, or continued in it,
// is verified: no line in stderr or in the friction log).
// A mismatch with refuse records the line in the command's friction log
// and exits 2 without changing anything; with warn it logs the line and
// returns so the command proceeds.
//
// The refusal comes after the state refusals (the state dir inside the
// skill, the former state dir waiting for the setup): with either one the
// line goes to stderr only, without resolving the state dir or writing
// the friction log. Otherwise the log directory is created if it is
// missing (a first invocation in a workspace without state) so the
// refusal is recorded; the roster and every other state file are left
// alone. The `cli.Run` state skeleton (briefs, reports, wait and the
// roster header) that some commands get before their handler predates
// the gate and is outside this guarantee: a refusal never appends a
// roster line, event, delivery or message, nor changes a pane or a state
// that already existed.
func CallerGate(command string, ctx *Config, env platform.Env, cwd string) {
	callerGateWithState(command, ctx, env, cwd, false)
}

// CallerGateLocal is CallerGate for local init: a mismatch emits the same
// diagnostic and keeps the same status, but never resolves state, creates a
// directory or opens a file-backed friction sink. Admission and the local
// exclude happen after this gate in the init handler.
func CallerGateLocal(command string, ctx *Config, env platform.Env, cwd string) {
	callerGateWithState(command, ctx, env, cwd, true)
}

func callerGateWithState(command string, ctx *Config, env platform.Env, cwd string, readOnlyState bool) {
	if ctx == nil {
		ctx = &Config{}
	}
	if Nowrite(env) {
		return
	}
	mode := CallerCheckMode(ctx, env)
	if mode == "off" {
		return
	}
	svc := backend.New(env)
	res := svc.Runtime.CheckCaller(nil, transport.Call{})
	check := herdr.CallerCheck{
		State:        herdr.CallerState(res.Value.State),
		Pane:         res.Value.Pane,
		ShellPID:     res.Value.ShellPID,
		Reason:       res.Value.Reason,
		Session:      res.Value.Session,
		PaneSession:  res.Value.PaneSession,
		ShownIn:      res.Value.ShownIn,
		CodexSession: res.Value.CodexSession,
	}
	if check.State != herdr.CallerMismatch {
		return
	}
	fix := callerGateFix
	if IsNativeCallerReason(check.Reason) {
		fix = " Run soho from the terminal that hosts this agent, or set caller_check=warn"
	} else if check.Reason == herdr.CallerReasonSharedCodexExecutor {
		fix = " For intentional nested codex exec, caller_check=warn is available."
	}
	logFile := ""
	if !readOnlyState && !callerGateStateless(ctx, env, cwd) {
		logFile = filepath.Join(StateDirPath(ctx, env, cwd), "friction.log")
		// Only the directory that holds the log: no roster, no other file.
		_ = os.MkdirAll(filepath.Dir(logFile), 0o777)
	}
	if mode == "refuse" {
		message := command + ": " + callerGateLine(check) + "Nothing was changed." + fix
		RecordFrictionError(message, 2, logFile, command)
		platform.Die(message, 2)
	}
	Warn(command+": "+callerGateLine(check)+"Continuing because caller_check=warn."+fix, logFile, command)
}

// callerGateStateless reports the two cases where the state dir is not
// resolved or written: inside the soho skill, or the former state dir
// still waiting for `soho setup`.
func callerGateStateless(ctx *Config, env platform.Env, cwd string) bool {
	if StateInSkill(ctx, env, cwd) != "" {
		return true
	}
	_, _, waiting := FormerStateWaiting(ctx, env, cwd)
	return waiting
}

// BackgroundJobLine is the one-line text of the background-job identity
// gate (the command prefix is part of the line, the `soho: ` prefix belongs
// to stderr). The inherited id is printed only as diagnostics: it came from
// the daemon that started the job and nothing proves it for this process.
// A refusal says nothing was changed; warn says why the command continues.
func BackgroundJobLine(command, inherited string, refuse bool) string {
	tail := "continuing because caller_check=warn"
	if refuse {
		tail = "nothing was changed"
	}
	return command + ": " + BackgroundJobInstruction(inherited) + "; " + tail
}

// BackgroundJobInstruction is the part of the line the doctor repeats: what
// the process is, which id it inherited and how to bind it.
func BackgroundJobInstruction(inherited string) string {
	shown := inherited
	if !transport.ValidTerminalName(inherited) {
		quoted := strconv.Quote(inherited)
		shown = quoted[1 : len(quoted)-1]
	}
	return fmt.Sprintf("this process is a Claude Code background job; HC_TERMINAL_ID='%s' was inherited from the daemon that started it and is not verified; run 'soho bind <terminal>' with the terminal that shows this session", shown)
}
