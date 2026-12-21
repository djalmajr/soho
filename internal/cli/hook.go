package cli

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"

	"github.com/djalmajr/soho/internal/backend"
	"github.com/djalmajr/soho/internal/core"
	"github.com/djalmajr/soho/internal/doctor"
	"github.com/djalmajr/soho/internal/peerauth"
	"github.com/djalmajr/soho/internal/platform"
)

const hookReminder = "soho: this project routes non-trivial work through /soho — surveys go to a scouter, slices to workers; the orchestrator keeps only one-or-two-file changes."

// hookInputLimit bounds what a hook reads from its stdin.
const hookInputLimit = 4 << 20

// hookStdin is the hook's stdin; tests replace it. A terminal is never read.
var hookStdin io.Reader = os.Stdin

// cmdHook is native, advisory hook handling. A hook outside Herdr is silent;
// doctor warnings never block the host agent's session startup. `reminder` and
// `inbound` first check the peer messages of a UserPromptSubmit prompt
// (peerauth) and may block it; the reminder itself stays Herdr-only. With
// --codex or --pi the reminder and the doctor stay silent in a worker pane:
// the reminder says to delegate and the doctor's warnings are for the
// orchestrator, and a worker acts on neither; the peer check always runs and
// the reminder stays silent on prompts that are only hc notes or legacy
// peer-tag lines; a prompt with no readable text keeps the reminder.
func cmdHook(args []string, env platform.Env, cwd string) int {
	// SOH-669 stage a: the feedback nudge is a PostToolUse hook. It reads the
	// event from stdin instead of the peer prompt path (hookInbound), so it
	// routes around that check, and it takes no --codex/--pi flag in this
	// stage: the Claude hook is the only one registered yet.
	if len(args) == 1 && args[0] == "feedback" {
		return cmdHookFeedback(env, cwd)
	}
	if len(args) == 1 && args[0] == "stop" {
		return cmdHookStop(env, cwd)
	}
	codex := len(args) == 2 && (args[1] == "--codex" || args[1] == "--pi")
	if (len(args) != 1 && !codex) || (args[0] != "reminder" && args[0] != "doctor" && args[0] != "inbound") {
		platform.Die("usage: hook reminder|doctor|inbound|feedback|stop [--codex|--pi]", 2)
	}
	if args[0] != "doctor" {
		blocked, prompt := hookInbound(env, cwd, codex)
		if blocked {
			return 0
		}
		if args[0] == "reminder" && backend.New(env).Runtime.Caller().Inside && (prompt == nil || !hookPromptOnlyNotesOrPeer(*prompt)) {
			if !(codex && hookCallerInRoster(env, cwd)) {
				fmt.Fprintln(platform.Stdout, hookReminder)
			}
		}
		return 0
	}
	if !backend.New(env).Runtime.Caller().Inside {
		return 0
	}
	if codex && hookCallerInRoster(env, cwd) {
		return 0
	}
	if project := env.Get("CLAUDE_PROJECT_DIR"); project != "" {
		cwd = project
	}
	readEnv := env.Clone()
	readEnv["SOHO_NOWRITE"] = "1"
	out := platform.Stdout
	var captured bytes.Buffer
	platform.Stdout = &captured
	defer func() { platform.Stdout = out }()
	func() {
		defer func() {
			if failure := recover(); failure != nil {
				if e, ok := failure.(*platform.ExitError); ok {
					fmt.Fprintf(&captured, "warn   %s\n", e.Msg)
				} else {
					panic(failure)
				}
			}
		}()
		ctx := core.LoadConfig(readEnv, cwd)
		doctor.CmdDoctor(nil, &ctx, readEnv, cwd)
	}()
	var warnings []string
	for _, line := range strings.Split(captured.String(), "\n") {
		if rest, ok := strings.CutPrefix(line, "warn"); ok && strings.HasPrefix(rest, " ") {
			warnings = append(warnings, strings.TrimLeft(rest, " \t"))
		}
	}
	shown, hidden := hookSeenWarnings(env, cwd, warnings)
	for _, warning := range shown {
		fmt.Fprintf(out, "soho doctor: %s\n", warning)
	}
	if hidden > 0 {
		fmt.Fprintf(out, "soho doctor: %d warning(s) shown in the last 24h are hidden; run 'soho doctor' to see all\n", hidden)
	}
	return 0
}

// hookCallerInRoster reports whether the calling pane holds a row of this
// project's roster: the pane is a worker another orchestrator opened (the
// same recognition as the roster row check in spawn, internal/spawn), and the
// reminder and the doctor's warnings are for the orchestrator, not for it.
// The identity comes from the transport's pure Caller() (the inherited
// environment, never a server query) and the read is pure: the configuration
// loads read-only (SOHO_NOWRITE) and the roster file is read in place. A
// roster that cannot be read is the orchestrator: the hooks keep printing,
// and the check creates nothing.
func hookCallerInRoster(env platform.Env, cwd string) bool {
	caller := backend.New(env).Runtime.Caller()
	pane, workspace := caller.PaneID, caller.WorkspaceID
	if pane == "" || workspace == "" {
		return false
	}
	readEnv := env.Clone()
	readEnv["SOHO_NOWRITE"] = "1"
	ctx := core.LoadConfig(readEnv, cwd)
	dir := filepath.Join(core.StateRootPath(&ctx, readEnv, cwd), workspace)
	for _, line := range core.RosterRows(dir) {
		f := strings.Split(line, "\t")
		if len(f) > 3 && f[0] != "" && f[1] == pane {
			return true
		}
	}
	return false
}

// hookPromptInput is the part of a UserPromptSubmit input the check reads.
type hookPromptInput struct {
	HookEventName string  `json:"hook_event_name"`
	Prompt        *string `json:"prompt"`
	Cwd           string  `json:"cwd"`
}

// hookBlock is the decision a blocked prompt prints: exit 0 and this JSON,
// never exit 2, which would echo the whole refused text back.
type hookBlock struct {
	Decision string `json:"decision"`
	Reason   string `json:"reason"`
	Specific struct {
		HookEventName          string `json:"hookEventName"`
		SuppressOriginalPrompt bool   `json:"suppressOriginalPrompt"`
	} `json:"hookSpecificOutput"`
}

// hookInbound runs the peer check on the hook's stdin and reports whether it
// blocked the prompt, with the prompt it read (nil when there was none). It
// reads the stdin first and only the prompt: a prompt with no peer header
// reads no configuration and creates nothing. A stdin
// over hookInputLimit is not interpreted and is blocked whole (hookTooLarge).
// A stdin of up to that size that is not the JSON of a UserPromptSubmit does
// not come from a prompt: it passes, with a line in the friction log.
func hookInbound(env platform.Env, cwd string, codex bool) (bool, *string) {
	input, tooLarge, read := readHookInput()
	if !read {
		return false, nil
	}
	if tooLarge {
		return hookTooLarge(env, cwd, codex), nil
	}
	target := cwd
	if project := env.Get("CLAUDE_PROJECT_DIR"); project != "" {
		target = project
	}
	readEnv := env.Clone()
	readEnv["SOHO_NOWRITE"] = "1"
	var in hookPromptInput
	if err := json.Unmarshal(input, &in); err != nil || in.HookEventName != "UserPromptSubmit" || in.Prompt == nil {
		hookFriction(readEnv, target, "hook inbound: stdin is not the JSON of a UserPromptSubmit; nothing was checked")
		return false, nil
	}
	if env.Get("CLAUDE_PROJECT_DIR") == "" && in.Cwd != "" {
		target = in.Cwd
	}
	if len(peerauth.FindHeaders(*in.Prompt)) == 0 {
		return false, in.Prompt
	}
	userFile := core.EffectiveUserConfigFile(platform.Current(), env, core.UserSelection{})
	src := peerauth.Source{
		Dir: filepath.Dir(userFile),
		ProjectInboundOff: func() (off bool, err error) {
			defer func() {
				if failure := recover(); failure != nil {
					if _, ok := failure.(*platform.ExitError); !ok {
						panic(failure)
					}
					err = fmt.Errorf("project configuration cannot be loaded")
				}
			}()
			ctx := core.LoadConfig(readEnv, target)
			for _, layer := range ctx.Layers {
				if layer.ReadError != nil {
					return false, layer.ReadError
				}
			}
			return core.Cfg(&ctx, "inbound", "auto", readEnv) == "off", nil
		},
		Pane: backend.New(env).Runtime.Caller().PaneID,
		Now:  platform.Now,
	}
	outcome := peerauth.Check(*in.Prompt, src)
	for _, v := range outcome.Refused() {
		ref := "#" + v.Header.ID
		if v.Header.NativeRef != "" {
			ref = "hc " + v.Header.NativeRef
		}
		hookFriction(readEnv, target, fmt.Sprintf("hook inbound: refused peer message %s (%s)", ref, v.Result))
	}
	if outcome.Block {
		writeHookBlock(outcome, codex)
		return true, in.Prompt
	}
	return false, in.Prompt
}

// hookTooLarge decides a stdin over hookInputLimit, which was read only up to
// that limit and not interpreted: nothing in it can be known, so the prompt
// is blocked whole with the too-large refusal (the JSON of hookBlock, exit 0)
// and the refusal is recorded in the receiver's log.
func hookTooLarge(env platform.Env, cwd string, codex bool) bool {
	userFile := core.EffectiveUserConfigFile(platform.Current(), env, core.UserSelection{})
	outcome := peerauth.CheckTooLarge(peerauth.Source{
		Dir:  filepath.Dir(userFile),
		Pane: backend.New(env).Runtime.Caller().PaneID,
		Now:  platform.Now,
	})
	writeHookBlock(outcome, codex)
	return true
}

// writeHookBlock prints the decision that blocks a prompt: exit 0 and this
// JSON, never exit 2, which would echo the whole refused text back.
func writeHookBlock(outcome peerauth.Outcome, codex bool) {
	var block hookBlock
	block.Decision, block.Reason = "block", outcome.Reason()
	block.Specific.HookEventName, block.Specific.SuppressOriginalPrompt = "UserPromptSubmit", true
	var output any = block
	if codex {
		output = map[string]string{"decision": "block", "reason": outcome.CodexReason()}
	}
	var line bytes.Buffer
	encoder := json.NewEncoder(&line)
	encoder.SetEscapeHTML(false)
	_ = encoder.Encode(output)
	_, _ = platform.Stdout.Write(line.Bytes())
}

// readHookInput reads the hook's stdin, at most hookInputLimit bytes, and
// nothing from a terminal. ok is false when there is nothing to check;
// tooLarge reports a stdin past the limit (data is then not the input).
func readHookInput() (data []byte, tooLarge, ok bool) {
	if file, isFile := hookStdin.(*os.File); isFile {
		if info, err := file.Stat(); err != nil || info.Mode()&os.ModeCharDevice != 0 {
			return nil, false, false
		}
	}
	data, err := io.ReadAll(io.LimitReader(hookStdin, hookInputLimit+1))
	if err != nil {
		return []byte("not-json"), false, true
	}
	if len(data) > hookInputLimit {
		return nil, true, true
	}
	return data, false, true
}

// hookFriction records a hook line the way core.Warn does, in the friction log
// of the target project's state dir when its workspace is known. It reads no
// herdr state and creates no directory.
func hookFriction(env platform.Env, target, message string) {
	logFile := ""
	if workspace := backend.New(env).Runtime.Caller().WorkspaceID; workspace != "" {
		func() {
			defer func() { _ = recover() }()
			ctx := core.LoadConfig(env, target)
			logFile = filepath.Join(core.StateRootPath(&ctx, env, target), workspace, "friction.log")
		}()
	}
	core.Warn(message, logFile, "hook")
}

// hookPromptOnlyNotesOrPeer reports whether a prompt is only hc notes or
// legacy peer-tag lines, with no user text of its own: one or more
// `<hc>…</hc>` blocks (the opening tag is `<hc>` or `<hc` plus attributes)
// separated only by whitespace, or lines that each start with the legacy
// `[soho:peer:` tag. Any other non-whitespace text, an unclosed `<hc>`, and
// an empty prompt keep the reminder.
func hookPromptOnlyNotesOrPeer(prompt string) bool {
	if hookPromptOnlyHCBlocks(prompt) {
		return true
	}
	lines := 0
	for _, line := range strings.Split(prompt, "\n") {
		line = strings.TrimSpace(line)
		if line == "" {
			continue
		}
		if !strings.HasPrefix(line, "[soho:peer:") {
			return false
		}
		lines++
	}
	return lines > 0
}

// hookPromptOnlyHCBlocks reports whether the trimmed prompt is one or more
// `<hc …>…</hc>` blocks separated only by whitespace.
func hookPromptOnlyHCBlocks(prompt string) bool {
	rest := strings.TrimSpace(prompt)
	blocks := 0
	for rest != "" {
		if !strings.HasPrefix(rest, "<hc") || len(rest) < 4 {
			return false
		}
		switch rest[3] {
		case '>', ' ', '\t', '\r', '\n', '\f', '\v':
		default:
			return false
		}
		gt := strings.IndexByte(rest, '>')
		if gt < 0 {
			return false
		}
		closeIdx := strings.Index(rest[gt+1:], "</hc>")
		if closeIdx < 0 {
			return false
		}
		blocks++
		rest = strings.TrimSpace(rest[gt+1+closeIdx+len("</hc>"):])
	}
	return blocks > 0
}
