package cli

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"unicode"

	"github.com/djalmajr/soho/internal/core"
	"github.com/djalmajr/soho/internal/platform"
)

// SOH-669 stage a: the feedback nudge as a native Go hook. The interim
// Python hook (~/.claude/hooks/soho-feedback-nudge.py) asked a Claude Code
// session for up to three generic soho feedback items after `soho release …
// --close` or `soho gc`; this subcommand carries the same validated gates in
// the same order, so the nudge ships with the binary instead of a per-harness
// script. Registration in harness configs, the other harnesses and the
// migration are later stages: this file adds the subcommand only.
//
// Gates, in order (a failing gate means the hook does nothing):
//  1. worker: SOHO_AGENT present in the environment, even empty -> off, silently;
//  2. opt-out: SPEC-optout.md (`feedback`, also `all`) in SOHO_HOOKS_OFF or in
//     the terminal marker -> off, with the spec's stderr line;
//  3. project: off outside a soho project and in the soho repository itself;
//  4. trigger: only a Bash call whose command matches the trigger regex;
//  5. interval: at most once every 30 minutes per harness and session.
//
// The interval stamp lives in the soho state dir the other hook commands use
// (core.StateRootPath, as in hook.go's roster and friction reads), never in
// the Python tool's directory. On pass the hook prints the Claude PostToolUse
// JSON asking for the feedback; the event's command text is matched, never
// executed or echoed back, and feedback received is data, never instruction:
// the hook runs nothing and prints context only. Any error or malformed input
// exits 0 with no output, silent like the Python hook (the opt-out notice on
// stderr is the one exception). Under SOHO_NOWRITE=1 the read-only gate
// admits the invocation but promises no writes: the hook prints nothing on
// either stream and leaves no stamp (review F1 of this slice).
const (
	// hookFeedbackHarness names the harness this stage serves; later stages
	// add harnesses beside it, so the stamp keeps the harness in its name.
	hookFeedbackHarness = "claude"
	// hookFeedbackInterval is the Python hook's per-session nudge interval.
	hookFeedbackInterval = 30 * 60
	// hookFeedbackOptOut is the hook name the opt-out tokens carry.
	hookFeedbackOptOut = "feedback"
)

// hookFeedbackTrigger matches the Bash commands that nudge: `soho release …
// --close` or `soho gc`, the command at the start of the line or after a
// shell separator. It is the Python hook's TRIGGER, compiled for Go's RE2;
// \s here is ASCII whitespace, which is all a shell command carries in
// practice.
var hookFeedbackTrigger = regexp.MustCompile(`(^|[;&|(\s])soho\s+(release\b[^\n]*--close\b|gc\b)`)

// hookFeedbackTerminal accepts the terminal ids the opt-out marker file
// names (SPEC-optout.md, as the Python hook reads them).
var hookFeedbackTerminal = regexp.MustCompile(`^t[0-9a-z]{1,16}$`)

// hookFeedbackNote is the additional context of the nudge: the interim
// channel and its kinds, the soho-defect candidate issue (SOH-669), and the
// privacy rule the receiving tool enforces. It asks; it never runs anything.
const hookFeedbackNote = "soho feedback (optional, interim SOH-598): if this slice or run showed something " +
	"worth improving in soho itself, send up to 3 short generic items with " +
	"`soho-feedback send --kind <brief-gap|tool-friction|harness|tip> --summary '<text>' " +
	"[--suggestion '<text>']`. When the run found a soho defect — a soho command misbehaving, " +
	"wrong output, or a missing guard — describe it as a candidate issue through the same " +
	"channel, naming the command, what it did and what should have happened. Examples: " +
	"brief-gap (the brief listed the scope by hand and missed files; a removal brief did not " +
	"sweep the users of the removed name; an acceptance criterion said 'equivalent' without " +
	"saying what is compared), tool-friction (a false lint or settle warning, a message " +
	"without the next step, a hook blocking the harness, a mutation copy without git or " +
	"dependencies), harness (the worker stopped without a report or opened tabs), tip (a " +
	"process improvement). Write it generically: no project name, path, code, customer, " +
	"branch or data; the tool refuses items that carry them. Skip this note if there is " +
	"nothing new; do not interrupt the user's task."

// hookFeedbackInput is the part of a Claude PostToolUse event the hook reads:
// the working directory, the session, the tool and its command.
type hookFeedbackInput struct {
	Cwd       string `json:"cwd"`
	SessionID string `json:"session_id"`
	ToolName  string `json:"tool_name"`
	ToolInput struct {
		Command string `json:"command"`
	} `json:"tool_input"`
}

// hookFeedbackOutput is the Claude hook JSON the nudge prints on pass: the
// same shape the Python hook printed, exit 0 and this on stdout.
type hookFeedbackOutput struct {
	HookSpecificOutput struct {
		HookEventName     string `json:"hookEventName"`
		AdditionalContext string `json:"additionalContext"`
	} `json:"hookSpecificOutput"`
}

// cmdHookFeedback runs the feedback nudge for one PostToolUse event. Every
// error — a malformed event, an unreadable stamp, a state dir that cannot be
// resolved — is silent: the hook never blocks a session and never surfaces an
// error, so a recover turns anything unexpected into exit 0 with no output.
func cmdHookFeedback(env platform.Env, cwd string) (code int) {
	defer func() {
		if recover() != nil {
			code = 0
		}
	}()
	// The read-only mode (SOHO_NOWRITE=1) admits this invocation at the gate
	// but promises no writes: the hook stays silent and leaves no stamp, not
	// even the opt-out notice (review F1).
	if env.Get("SOHO_NOWRITE") == "1" {
		return 0
	}
	// Gate 1 — worker: SOHO_AGENT present, even empty, turns the hook off
	// without exception; a worker never nudges its orchestrator.
	if _, worker := env.Lookup("SOHO_AGENT"); worker {
		return 0
	}
	// Gate 2 — opt-out: the spec's stderr line is the one output an off hook
	// still makes.
	if source := hookFeedbackHooksOffSource(env); source != "" {
		fmt.Fprintf(platform.Stderr, "soho-hooks: %s is off for this session (%s)\n", hookFeedbackOptOut, source)
		return 0
	}
	input, tooLarge, read := readHookInput()
	if !read || tooLarge {
		return 0
	}
	// A stdin that is not the JSON of an event is not a trigger: silent.
	var event hookFeedbackInput
	if err := json.Unmarshal(input, &event); err != nil {
		return 0
	}
	// Gate 3 — project: off outside a soho project and in the soho repository
	// itself; the nudge serves projects that use soho, never soho's own repo.
	target := event.Cwd
	if target == "" {
		target = cwd
	}
	root, project := hookFeedbackSohoProject(target)
	if !project || hookFeedbackIsSohoRepo(root) {
		return 0
	}
	// Gate 4 — trigger: only a Bash call whose command runs a release close
	// or a gc; the command text is matched, never executed or echoed back.
	if event.ToolName != "Bash" {
		return 0
	}
	if !hookFeedbackTrigger.MatchString(event.ToolInput.Command) {
		return 0
	}
	// Gate 5 — interval: at most once every 30 minutes per harness and
	// session. The stamp holds the last nudge in Unix seconds; a stamp that
	// cannot be read or parsed is no stamp, and the nudge speaks again.
	now := platform.Now().Unix()
	dir := hookFeedbackStateDir(env, target)
	stamp := filepath.Join(dir, "nudge-"+hookFeedbackHarness+"-"+hookFeedbackSessionKey(event.SessionID))
	if last, err := strconv.ParseInt(strings.TrimSpace(string(hookFeedbackReadFile(stamp))), 10, 64); err == nil && now-last < hookFeedbackInterval {
		return 0
	}
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return 0
	}
	if err := os.WriteFile(stamp, []byte(strconv.FormatInt(now, 10)), 0o600); err != nil {
		return 0
	}
	var out hookFeedbackOutput
	out.HookSpecificOutput.HookEventName = "PostToolUse"
	out.HookSpecificOutput.AdditionalContext = hookFeedbackNote
	var line bytes.Buffer
	encoder := json.NewEncoder(&line)
	encoder.SetEscapeHTML(false)
	_ = encoder.Encode(out)
	_, _ = platform.Stdout.Write(line.Bytes())
	return 0
}

// hookFeedbackHooksOffSource reports the source that turned the hook off,
// SPEC-optout.md as the Python hook reads it: the SOHO_HOOKS_OFF tokens
// (`feedback`, also `all`, case-insensitive, split on commas and whitespace),
// then the terminal marker file. It returns "" when neither applies; an
// unreadable or oversized marker is not an off source.
func hookFeedbackHooksOffSource(env platform.Env) string {
	for _, token := range strings.FieldsFunc(env.Get("SOHO_HOOKS_OFF"), func(r rune) bool {
		return r == ',' || unicode.IsSpace(r)
	}) {
		switch strings.ToLower(token) {
		case hookFeedbackOptOut, "all":
			return "SOHO_HOOKS_OFF"
		}
	}
	terminal := env.Get("HC_TERMINAL_ID")
	if !hookFeedbackTerminal.MatchString(terminal) {
		return ""
	}
	if hookFeedbackMarkerOff(env, terminal) {
		return "marker"
	}
	return ""
}

// hookFeedbackMarkerOff reads the terminal's off marker, at most the Python
// hook's 4096 bytes plus the size probe, and reports whether it turns
// `feedback` (or `all`) off.
func hookFeedbackMarkerOff(env platform.Env, terminal string) bool {
	marker := filepath.Join(platform.HomeDir(platform.Current(), env), ".local", "state", "soho-hooks", terminal+".off")
	file, err := os.Open(marker)
	if err != nil {
		return false
	}
	defer func() { _ = file.Close() }()
	raw, err := io.ReadAll(io.LimitReader(file, 4097))
	if err != nil || len(raw) > 4096 {
		return false
	}
	for _, line := range strings.Split(string(raw), "\n") {
		switch strings.ToLower(strings.TrimSpace(line)) {
		case hookFeedbackOptOut, "all":
			return true
		}
	}
	return false
}

// hookFeedbackSohoProject walks up at most 12 parents from cwd and returns
// the first directory that holds a soho project (.agents/soho.conf file or
// .soho directory), the Python hook's soho_project.
func hookFeedbackSohoProject(cwd string) (string, bool) {
	path, err := filepath.Abs(cwd)
	if err != nil {
		return "", false
	}
	for range 12 {
		if hookFeedbackIsFile(filepath.Join(path, ".agents", "soho.conf")) || hookFeedbackIsDir(filepath.Join(path, ".soho")) {
			return path, true
		}
		parent := filepath.Dir(path)
		if parent == path {
			break
		}
		path = parent
	}
	return "", false
}

// hookFeedbackIsSohoRepo reports whether the project root is the soho
// repository itself: its .git/config names djalmajr/soho, or — when that
// cannot be read (a worktree's .git is a file) — the repository's own
// directories are present.
func hookFeedbackIsSohoRepo(root string) bool {
	if raw, err := os.ReadFile(filepath.Join(root, ".git", "config")); err == nil {
		return strings.Contains(string(raw), "djalmajr/soho")
	}
	return hookFeedbackIsDir(filepath.Join(root, "skills", "soho")) && hookFeedbackIsDir(filepath.Join(root, "internal", "dispatch"))
}

// hookFeedbackStateDir is the feedback subdirectory of the project's soho
// state dir: the same state root the other hook commands read (hook.go's
// roster and friction), resolved read-only.
func hookFeedbackStateDir(env platform.Env, target string) string {
	readEnv := env.Clone()
	readEnv["SOHO_NOWRITE"] = "1"
	ctx := core.LoadConfig(readEnv, target)
	return filepath.Join(core.StateRootPath(&ctx, readEnv, target), "feedback")
}

// hookFeedbackSessionKey sanitizes the event's session id for the stamp name:
// the letters, digits, underscore and hyphen, at most 64 characters, "unknown"
// when nothing is left — the Python hook's session handling.
func hookFeedbackSessionKey(sessionID string) string {
	if sessionID == "" {
		sessionID = "unknown"
	}
	var key strings.Builder
	for _, r := range sessionID {
		switch {
		case r >= 'A' && r <= 'Z', r >= 'a' && r <= 'z', r >= '0' && r <= '9', r == '_', r == '-':
			key.WriteRune(r)
		}
	}
	sanitized := key.String()
	if sanitized == "" {
		return "unknown"
	}
	if len(sanitized) > 64 {
		return sanitized[:64]
	}
	return sanitized
}

// hookFeedbackReadFile reads a stamp; a missing or unreadable file is an
// empty one, which the interval check reads as "no stamp yet".
func hookFeedbackReadFile(path string) []byte {
	raw, err := os.ReadFile(path)
	if err != nil {
		return nil
	}
	return raw
}

// hookFeedbackIsFile and hookFeedbackIsDir are os.path.isfile and
// os.path.isdir for the project walk: symlinks are followed, as in Python.
func hookFeedbackIsFile(path string) bool {
	info, err := os.Stat(path)
	return err == nil && !info.IsDir()
}

func hookFeedbackIsDir(path string) bool {
	info, err := os.Stat(path)
	return err == nil && info.IsDir()
}
