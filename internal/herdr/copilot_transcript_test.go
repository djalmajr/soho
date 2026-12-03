package herdr

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"testing"

	"github.com/djalmajr/soho/internal/platform"
	"github.com/djalmajr/soho/internal/testutil/fakecli"
)

// The Copilot resolver binds a pane to the session id herdr recorded for it
// (agent_session kind "id") and names the recorded session's events file
// under the dispatcher-visible root (COPILOT_HOME, else HOME/USERPROFILE
// plus .copilot). Every missing or unsafe piece resolves nothing, so the
// caller keeps the screen-based path.

const copilotTestSession = "af9ddc4b-718b-42b1-bed2-2c704f752d49"

// copilotAgentGetWithSession is an agent get response carrying the
// agent_session the way herdr reports it for a copilot agent; the body goes
// through json.Marshal so any value stays valid JSON.
func copilotAgentGetWithSession(kind, value string) string {
	agent := map[string]any{"agent": "copilot", "agent_status": "idle"}
	if kind != "" || value != "" {
		agent["agent_session"] = map[string]any{"source": "herdr:copilot", "agent": "copilot", "kind": kind, "value": value}
	}
	body, err := json.Marshal(map[string]any{"result": map[string]any{"agent": agent}})
	if err != nil {
		panic(fmt.Sprintf("copilotAgentGetWithSession: %v", err))
	}
	return string(body)
}

// writeCopilotEvents creates root/session-state/<id>/events.jsonl with the
// given content and returns its path.
func writeCopilotEvents(t *testing.T, root, id, content string) string {
	t.Helper()
	path := filepath.Join(root, "session-state", id, "events.jsonl")
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(content), 0o600); err != nil {
		t.Fatal(err)
	}
	return path
}

func copilotEventsGet() []fakecli.Rule {
	return []fakecli.Rule{{Argv: []string{"agent", "get", "w"}, Stdout: copilotAgentGetWithSession("id", copilotTestSession)}}
}

func TestCopilotSessionPath(t *testing.T) {
	t.Run("a kind id session under COPILOT_HOME resolves", func(t *testing.T) {
		root := t.TempDir()
		want := writeCopilotEvents(t, root, copilotTestSession, `{"type":"session.start","data":{"sessionId":"af9ddc4b-718b-42b1-bed2-2c704f752d49"}}`+"\n")
		env := newFake(t, "herdr", copilotEventsGet())
		env["COPILOT_HOME"] = root
		if got := CopilotSessionPath("w", env); got != want {
			t.Fatalf("path=%q want %q", got, want)
		}
	})
	t.Run("without COPILOT_HOME the HOME root resolves", func(t *testing.T) {
		home := t.TempDir()
		root := filepath.Join(home, ".copilot")
		want := writeCopilotEvents(t, root, copilotTestSession, `{"type":"session.start","data":{}}`+"\n")
		env := newFake(t, "herdr", copilotEventsGet())
		env["HOME"] = home
		delete(env, "COPILOT_HOME")
		if got := CopilotSessionPath("w", env); got != want {
			t.Fatalf("path=%q want %q", got, want)
		}
	})
	t.Run("without HOME or COPILOT_HOME the USERPROFILE root resolves", func(t *testing.T) {
		home := t.TempDir()
		root := filepath.Join(home, ".copilot")
		want := writeCopilotEvents(t, root, copilotTestSession, `{"type":"session.start","data":{}}`+"\n")
		env := newFake(t, "herdr", copilotEventsGet())
		delete(env, "COPILOT_HOME")
		delete(env, "HOME")
		env["USERPROFILE"] = home
		if got := CopilotSessionPath("w", env); got != want {
			t.Fatalf("path=%q want %q", got, want)
		}
	})
	t.Run("a private root the dispatcher cannot see resolves nothing", func(t *testing.T) {
		// The pane ran with a COPILOT_HOME the dispatcher's env does not
		// carry: resolution falls back to HOME, where no session exists.
		home := t.TempDir()
		env := newFake(t, "herdr", copilotEventsGet())
		delete(env, "COPILOT_HOME")
		env["HOME"] = home
		if got := CopilotSessionPath("w", env); got != "" {
			t.Fatalf("path=%q want empty", got)
		}
	})
	t.Run("a kind that is not id yields nothing", func(t *testing.T) {
		root := t.TempDir()
		writeCopilotEvents(t, root, copilotTestSession, "{}\n")
		env := newFake(t, "herdr", []fakecli.Rule{{Argv: []string{"agent", "get", "w"}, Stdout: copilotAgentGetWithSession("path", "/tmp/x")}})
		env["COPILOT_HOME"] = root
		if got := CopilotSessionPath("w", env); got != "" {
			t.Fatalf("path=%q want empty", got)
		}
	})
	t.Run("a missing agent_session yields nothing", func(t *testing.T) {
		root := t.TempDir()
		writeCopilotEvents(t, root, copilotTestSession, "{}\n")
		env := newFake(t, "herdr", []fakecli.Rule{{Argv: []string{"agent", "get", "w"}, Stdout: copilotAgentGetWithSession("", "")}})
		env["COPILOT_HOME"] = root
		if got := CopilotSessionPath("w", env); got != "" {
			t.Fatalf("path=%q want empty", got)
		}
	})
	t.Run("a session id that is not a plain UUID names nothing", func(t *testing.T) {
		for _, value := range []string{
			"../../etc",
			"af9ddc4b-718b-42b1-bed2-2c704f752d49/../../x",
			"af9ddc4b-718b-42b1-bed2-2c704f752d4.",
			"af9ddc4b718b42b1bed22c704f752d49",
			"",
			"af9ddc4b-718b-42b1-bed2-2c704f752d49z",
		} {
			root := t.TempDir()
			// Even a file planted at a path the shape would build (for the
			// traversal values) must not resolve.
			writeCopilotEvents(t, root, copilotTestSession, "{}\n")
			env := newFake(t, "herdr", []fakecli.Rule{{Argv: []string{"agent", "get", "w"}, Stdout: copilotAgentGetWithSession("id", value)}})
			env["COPILOT_HOME"] = root
			if got := CopilotSessionPath("w", env); got != "" {
				t.Fatalf("value %q resolved to %q", value, got)
			}
		}
	})
	t.Run("a missing events file yields nothing", func(t *testing.T) {
		root := t.TempDir()
		if err := os.MkdirAll(filepath.Join(root, "session-state", copilotTestSession), 0o700); err != nil {
			t.Fatal(err)
		}
		env := newFake(t, "herdr", copilotEventsGet())
		env["COPILOT_HOME"] = root
		if got := CopilotSessionPath("w", env); got != "" {
			t.Fatalf("path=%q want empty", got)
		}
	})
	t.Run("a symlink escaping the root yields nothing", func(t *testing.T) {
		for _, which := range []string{"state", "session", "file"} {
			t.Run(which, func(t *testing.T) {
				root := t.TempDir()
				elsewhere := t.TempDir()
				target := writeCopilotEvents(t, elsewhere, "other", "{}\n")
				state := filepath.Join(root, "session-state")
				sessionDir := filepath.Join(state, copilotTestSession)
				events := filepath.Join(sessionDir, "events.jsonl")
				switch which {
				case "state":
					if err := os.Symlink(elsewhere, state); err != nil {
						t.Fatal(err)
					}
					if err := os.MkdirAll(filepath.Join(elsewhere, copilotTestSession), 0o700); err != nil {
						t.Fatal(err)
					}
					if err := os.WriteFile(filepath.Join(elsewhere, copilotTestSession, "events.jsonl"), []byte("{}\n"), 0o600); err != nil {
						t.Fatal(err)
					}
				case "session":
					if err := os.MkdirAll(state, 0o700); err != nil {
						t.Fatal(err)
					}
					if err := os.Symlink(elsewhere, sessionDir); err != nil {
						t.Fatal(err)
					}
					if err := os.WriteFile(filepath.Join(elsewhere, "events.jsonl"), []byte("{}\n"), 0o600); err != nil {
						t.Fatal(err)
					}
				case "file":
					if err := os.MkdirAll(sessionDir, 0o700); err != nil {
						t.Fatal(err)
					}
					if err := os.Symlink(target, events); err != nil {
						t.Fatal(err)
					}
				}
				env := newFake(t, "herdr", copilotEventsGet())
				env["COPILOT_HOME"] = root
				if got := CopilotSessionPath("w", env); got != "" {
					t.Fatalf("a %s symlink resolved to %q", which, got)
				}
			})
		}
	})
	t.Run("an agent get failure yields nothing", func(t *testing.T) {
		root := t.TempDir()
		writeCopilotEvents(t, root, copilotTestSession, "{}\n")
		env := newFake(t, "herdr", []fakecli.Rule{{Argv: []string{"agent", "get", "w"}, Code: 1, Stderr: `{"error":{"code":"agent_not_found","message":"gone"}}`}})
		env["COPILOT_HOME"] = root
		if got := CopilotSessionPath("w", env); got != "" {
			t.Fatalf("path=%q want empty", got)
		}
	})
}

// The probe is the first-send receipt proof: one agent get plus one bounded
// read. It refuses (-1) whenever the window cannot be proved, answers 0
// when the resolved session holds no record of this attempt, and counts
// records that carry the locators and the attempt token.

const copilotProbeToken = "soho-attempt-0000beef"

func copilotProbeUserLine(content string) string {
	body, err := json.Marshal(map[string]any{"type": "user.message", "data": map[string]any{
		"content": content, "transformedContent": content, "delivery": "idle",
		"hasSubmittedTask": true, "turnId": "0",
	}})
	if err != nil {
		panic(err)
	}
	return string(body)
}

func TestCopilotReceiptProbe(t *testing.T) {
	probe := func(env platform.Env) int {
		return CopilotReceiptProbe("w", env, "/tmp/st/ws/briefs/w-20261203T040000.md", "/tmp/st/ws/reports/w-20261203T040000.md", copilotProbeToken)
	}
	sent := "Read the file /tmp/st/ws/briefs/w-20261203T040000.md and write to /tmp/st/ws/reports/w-20261203T040000.md " + copilotProbeToken
	t.Run("an untyped session is no window", func(t *testing.T) {
		root := t.TempDir()
		writeCopilotEvents(t, root, copilotTestSession, `{"type":"session.start","data":{"sessionId":"af9ddc4b-718b-42b1-bed2-2c704f752d49"}}`+"\n")
		env := newFake(t, "herdr", []fakecli.Rule{{Argv: []string{"agent", "get", "w"}, Stdout: copilotAgentGetWithSession("", "")}})
		env["COPILOT_HOME"] = root
		if got := probe(env); got != -1 {
			t.Fatalf("untyped=%d want -1", got)
		}
	})
	t.Run("a typed session with a submitted record counts", func(t *testing.T) {
		root := t.TempDir()
		writeCopilotEvents(t, root, copilotTestSession,
			`{"type":"session.start","data":{"sessionId":"af9ddc4b-718b-42b1-bed2-2c704f752d49"}}`+"\n"+copilotProbeUserLine(sent)+"\n")
		env := newFake(t, "herdr", copilotEventsGet())
		env["COPILOT_HOME"] = root
		if got := probe(env); got != 1 {
			t.Fatalf("submitted=%d want 1", got)
		}
	})
	t.Run("a resolved session without this attempt's record answers zero", func(t *testing.T) {
		root := t.TempDir()
		stale := copilotProbeUserLine("Read the file /tmp/st/ws/briefs/w-20261203T040000.md and write to /tmp/st/ws/reports/w-20261203T040000.md")
		writeCopilotEvents(t, root, copilotTestSession,
			`{"type":"session.start","data":{"sessionId":"af9ddc4b-718b-42b1-bed2-2c704f752d49"}}`+"\n"+stale+"\n")
		env := newFake(t, "herdr", copilotEventsGet())
		env["COPILOT_HOME"] = root
		if got := probe(env); got != 0 {
			t.Fatalf("stale=%d want 0", got)
		}
	})
	t.Run("a foreign header under the resolved id refuses the window", func(t *testing.T) {
		// The events file under the id reported NOW carries the submitted
		// record for a different session id: the header self-attestation
		// fails, so another pane's record is never read as this pane's
		// arrival.
		root := t.TempDir()
		writeCopilotEvents(t, root, copilotTestSession,
			`{"type":"session.start","data":{"sessionId":"35ea3b40-20fa-403d-aded-42fde07bb2b9"}}`+"\n"+copilotProbeUserLine(sent)+"\n")
		env := newFake(t, "herdr", copilotEventsGet())
		env["COPILOT_HOME"] = root
		if got := probe(env); got != -1 {
			t.Fatalf("foreign header=%d want -1", got)
		}
	})
	t.Run("a non-copilot session kind is no window", func(t *testing.T) {
		root := t.TempDir()
		env := newFake(t, "herdr", []fakecli.Rule{{Argv: []string{"agent", "get", "w"}, Stdout: copilotAgentGetWithSession("path", "/tmp/claude-x.jsonl")}})
		env["COPILOT_HOME"] = root
		if got := probe(env); got != -1 {
			t.Fatalf("kind path=%d want -1", got)
		}
	})
	t.Run("a call context expired by the time the identity lookup returns refuses the read", func(t *testing.T) {
		// The identity lookup may have consumed the probe's whole budget; a
		// window read started after the deadline the caller allowed would
		// run past it and could not be accepted anyway. The live context
		// runs the agent get; the second one stands for the budget already
		// spent when it returns, so the read is refused rather than counted
		// late.
		root := t.TempDir()
		writeCopilotEvents(t, root, copilotTestSession,
			`{"type":"session.start","data":{"sessionId":"af9ddc4b-718b-42b1-bed2-2c704f752d49"}}`+"\n"+copilotProbeUserLine(sent)+"\n")
		env := newFake(t, "herdr", copilotEventsGet())
		env["COPILOT_HOME"] = root
		liveCtx, cancel := context.WithCancel(context.Background())
		defer cancel()
		expiredCtx, cancelExpired := context.WithCancel(context.Background())
		cancelExpired()
		got := CopilotReceiptProbe("w", env, "/tmp/st/ws/briefs/w-20261203T040000.md", "/tmp/st/ws/reports/w-20261203T040000.md", copilotProbeToken, liveCtx, expiredCtx)
		if got != -1 {
			t.Fatalf("expired budget=%d want -1 (no read started past the allowed deadline)", got)
		}
	})
}
