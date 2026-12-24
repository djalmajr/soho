package herdr

import (
	"context"
	"os"
	"path/filepath"

	"github.com/djalmajr/soho/internal/platform"
	"github.com/djalmajr/soho/internal/transcript"
)

// CopilotReceiptProbe is the first-send receipt probe for a pane whose typed
// session only appears during the dispatch's own send (the stock Copilot
// hook publishes the pane's session once the first user prompt is
// submitted, so before the send there is no agent_session to arm a pinned
// read on). One call runs one agent get plus one bounded read: it rechecks
// the pane's identity (the same resolution rules as CopilotSessionPath) and
// counts the user receipts the recorded session's events file already holds
// that carry the locators and the attempt token, so a swapped target or a
// session that is not a local Copilot id yields no window instead of
// adopting another pane's transcript. It returns -1 — no proof, distinct
// from a genuine zero — when the session does not resolve or the window
// cannot be read (see transcript.CopilotReceiptWindow); a zero means the
// resolved session has no record of this attempt yet, which is not an
// arrival. Identity and count are decided by the same call, so no pass can
// read one session's file after another session took the pane.
func CopilotReceiptProbe(agent string, env platform.Env, marker, secondMarker, token string, callCtx ...context.Context) int {
	return copilotReceiptProbeOf(agent, env, env, marker, secondMarker, token, callCtx...)
}

func copilotReceiptProbeOf(agent string, env, account platform.Env, marker, secondMarker, token string, callCtx ...context.Context) int {
	path := copilotSessionPathOf(agent, env, account, callCtx...)
	if path == "" {
		return -1
	}
	// The identity lookup may have used the probe's whole budget; a read
	// started after the call context expired would run past the deadline the
	// caller allowed and its result could not be accepted anyway.
	for _, ctx := range callCtx {
		if ctx.Err() != nil {
			return -1
		}
	}
	return transcript.CopilotReceiptWindow(path, filepath.Base(filepath.Dir(path)), marker, secondMarker, token)
}

// CopilotSessionPath returns the path of the agent's GitHub Copilot CLI
// session events file (<root>/session-state/<id>/events.jsonl) that the
// agent get reports, or "" when any data is missing: the agent get call
// fails, the agent has no agent_session, the session kind is not "id", the
// value is not a UUID that can name exactly one session directory (a value
// carrying a path separator, a dot or any other character names nothing),
// the session root cannot be resolved (COPILOT_HOME, else HOME/USERPROFILE
// plus .copilot), any component below the root (the session-state
// directory, the session directory, the events file) is a symlink (a link
// below the root can escape it, so it never names the recorded session), or
// the events file does not exist locally. A root the caller cannot see or
// read (for example a pane running with a private COPILOT_HOME) resolves
// nothing and leaves the caller's screen-based path standing.
func CopilotSessionPath(agent string, env platform.Env, callCtx ...context.Context) string {
	return copilotSessionPathOf(agent, env, env, callCtx...)
}

// copilotSessionPathOf asks herdr with env and looks for the file in the
// folders that account names.
func copilotSessionPathOf(agent string, env, account platform.Env, callCtx ...context.Context) string {
	r := run([]string{"agent", "get", agent}, env, callCtx...)
	if !ok(r) {
		return ""
	}
	agentObj := get(parsed(r.Stdout), "result", "agent")
	session := get(agentObj, "agent_session")
	if str(get(session, "kind")) != "id" {
		return ""
	}
	value := str(get(session, "value"))
	if !copilotSessionIDNamesOneDir(value) {
		return ""
	}
	root := account.Get("COPILOT_HOME")
	if root == "" {
		home := account.Get("HOME")
		if home == "" {
			home = account.Get("USERPROFILE")
		}
		if home == "" {
			return ""
		}
		root = filepath.Join(home, ".copilot")
	}
	state := filepath.Join(root, "session-state")
	sessionDir := filepath.Join(state, value)
	path := filepath.Join(sessionDir, "events.jsonl")
	// Lstat every component below the root and refuse a symlink on any of
	// them; the final Lstat is also the existence gate the other resolvers
	// apply with os.Stat.
	for _, component := range []string{state, sessionDir, path} {
		info, err := os.Lstat(component)
		if err != nil || info.Mode()&os.ModeSymlink != 0 {
			return ""
		}
	}
	return path
}

// copilotSessionIDNamesOneDir reports whether value can name exactly one
// directory under session-state: the recorded session id is a UUID, so the
// value must be 36 characters in the 8-4-4-4-12 hyphen-separated hexadecimal
// shape. That shape holds no path separator, no dot and no other character,
// so no value that passes can traverse out of session-state or name a
// second element.
func copilotSessionIDNamesOneDir(value string) bool {
	if len(value) != 36 {
		return false
	}
	for i := 0; i < len(value); i++ {
		c := value[i]
		if i == 8 || i == 13 || i == 18 || i == 23 {
			if c != '-' {
				return false
			}
			continue
		}
		switch {
		case c >= '0' && c <= '9', c >= 'a' && c <= 'f', c >= 'A' && c <= 'F':
		default:
			return false
		}
	}
	return true
}
