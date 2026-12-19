package cli

import (
	"encoding/json"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"

	"github.com/djalmajr/soho/internal/platform"
)

// SOH-669 stage c: the feedback hook names a portable destination. The note
// picks its channel from the project config read with the resolved project
// root: a non-empty feedback_command first, then the feedback policy (local,
// ask, on), and feedback=off turns the hook off with nothing printed and no
// stamp. Every test is hermetic: commandFixture puts HOME, the config dir,
// the state dir and TMPDIR on temp roots, and the config the hook reads is
// the fixture repo's own .agents/soho.conf project layer.

// soh669cWriteProjectConfig writes the project config layer the hook reads.
func soh669cWriteProjectConfig(t *testing.T, cwd, body string) {
	t.Helper()
	if err := os.WriteFile(filepath.Join(cwd, ".agents", "soho.conf"), []byte(body), 0o600); err != nil {
		t.Fatal(err)
	}
}

// soh669cNote runs the hook with one project config body and returns the
// note the nudge printed, byte for byte, plus the run's code and streams.
func soh669cNote(t *testing.T, env platform.Env, cwd, configBody, session string) (int, string, string, string) {
	t.Helper()
	soh669cWriteProjectConfig(t, cwd, configBody)
	code, out, stderr := soh669Run(t, env, cwd, soh669Event(cwd, session, "soho gc"))
	if code != 0 || out == "" {
		return code, out, stderr, ""
	}
	lines := strings.Split(strings.TrimSuffix(out, "\n"), "\n")
	if len(lines) != 1 {
		t.Fatalf("note %s: stdout has %d lines; want exactly one JSON line", session, len(lines))
	}
	var parsed hookFeedbackOutput
	if err := json.Unmarshal([]byte(lines[0]), &parsed); err != nil {
		t.Fatalf("note %s: stdout is not JSON: %v", session, err)
	}
	if parsed.HookSpecificOutput.HookEventName != "PostToolUse" {
		t.Fatalf("note %s: hookEventName=%q; want PostToolUse", session, parsed.HookSpecificOutput.HookEventName)
	}
	return code, out, stderr, parsed.HookSpecificOutput.AdditionalContext
}

// soh669cCommandNote is the command-channel note for feedback_command
// "my-feedback send", pinned byte for byte.
const soh669cCommandNote = "soho feedback (optional): if this slice or run showed something worth improving in soho itself, " +
	"send up to 3 short generic items (kinds <brief-gap|tool-friction|harness|tip>) with `my-feedback send`. " +
	"When the run found a soho defect — a soho command misbehaving, wrong output, or a missing guard — " +
	"describe it as a candidate issue through the same channel, naming the command, what it did and what " +
	"should have happened. Examples: brief-gap (the brief listed the scope by hand and missed files; " +
	"a removal brief did not sweep the users of the removed name; an acceptance criterion said " +
	"'equivalent' without saying what is compared), tool-friction (a false lint or settle warning, " +
	"a message without the next step, a hook blocking the harness, a mutation copy without git or " +
	"dependencies), harness (the worker stopped without a report or opened tabs), tip (a process " +
	"improvement). Write it generically: no project name, path, code, customer, branch or data; " +
	"the tool refuses items that carry them. Skip this note if there is nothing new; do not " +
	"interrupt the user's task."

// TestSoh669cNoteCommandChannel proves channel 1: a non-empty
// feedback_command is the channel the note names, keeping the kinds and
// examples text in place of the interim send literal, whatever the policy.
func TestSoh669cNoteCommandChannel(t *testing.T) {
	env, cwd := soh669Fixture(t)
	const command = "my-feedback send"
	_, _, stderr, note := soh669cNote(t, env, cwd, "feedback=ask\nfeedback_command="+command+"\n", "soh669c-command")
	if stderr != "" {
		t.Fatalf("command channel: stderr=%q; want silence", stderr)
	}
	want := soh669cCommandNote
	if note != want {
		t.Fatalf("command channel note:\n got %q\nwant %q", note, want)
	}
	if _, err := os.Stat(soh669StampPath(t, env, "soh669c-command")); err != nil {
		t.Fatalf("command channel stamp missing: %v", err)
	}
}

// TestSoh669cNoteLocalChannel proves channel 2: feedback=local names
// `soho feedback send <report.md> "<summary>"` in the note.
func TestSoh669cNoteLocalChannel(t *testing.T) {
	env, cwd := soh669Fixture(t)
	_, _, stderr, note := soh669cNote(t, env, cwd, "feedback=local\n", "soh669c-local")
	if stderr != "" {
		t.Fatalf("local channel: stderr=%q; want silence", stderr)
	}
	want := "soho feedback (optional): if this slice or run showed something worth improving in soho itself, " +
		"file up to 3 short generic items with `soho feedback send <report.md> \"<summary>\"` (feedback=local): " +
		"write each item as a report file, then send it with a one-line summary. " +
		"When the run found a soho defect — a soho command misbehaving, wrong output, or a missing guard — " +
		"describe it as a candidate issue through the same channel, naming the command, what it did and what " +
		"should have happened. Write it generically: no project name, path, code, customer, branch or data; " +
		"the tool refuses items that carry them. Skip this note if there is nothing new; do not " +
		"interrupt the user's task."
	if note != want {
		t.Fatalf("local channel note:\n got %q\nwant %q", note, want)
	}
}

// TestSoh669cNoteAskChannel proves channel 3 with the default policy: the
// note asks the session to describe the candidate issue to the user and,
// with their yes, file it on the feedback_repo repository following the
// skill's "Improving this skill" section.
func TestSoh669cNoteAskChannel(t *testing.T) {
	env, cwd := soh669Fixture(t)
	_, _, stderr, note := soh669cNote(t, env, cwd, "feedback=ask\nfeedback_repo=example/improve\n", "soh669c-ask")
	if stderr != "" {
		t.Fatalf("ask channel: stderr=%q; want silence", stderr)
	}
	want := "soho feedback (optional): if this slice or run showed something worth improving in soho itself, " +
		"describe the candidate issue to the user — a soho command misbehaving, wrong output, a missing " +
		"guard, or any other improvement — and, with their yes, file it on the example/improve repository " +
		"following the skill's \"Improving this skill\" section. Write it generically: no project name, " +
		"path, code, customer, branch or data; the tool refuses items that carry them. Skip this note if " +
		"there is nothing new; do not interrupt the user's task."
	if note != want {
		t.Fatalf("ask channel note:\n got %q\nwant %q", note, want)
	}
}

// TestSoh669cNoteOnChannel proves channel 3 with feedback=on: the note files
// the candidate issue directly on the feedback_repo repository.
func TestSoh669cNoteOnChannel(t *testing.T) {
	env, cwd := soh669Fixture(t)
	_, _, stderr, note := soh669cNote(t, env, cwd, "feedback=on\nfeedback_repo=example/improve\n", "soh669c-on")
	if stderr != "" {
		t.Fatalf("on channel: stderr=%q; want silence", stderr)
	}
	want := "soho feedback (optional): if this slice or run showed something worth improving in soho itself, " +
		"describe the candidate issue to the user — a soho command misbehaving, wrong output, a missing " +
		"guard, or any other improvement — and file it directly on the example/improve repository " +
		"following the skill's \"Improving this skill\" section. Write it generically: no project name, " +
		"path, code, customer, branch or data; the tool refuses items that carry them. Skip this note if " +
		"there is nothing new; do not interrupt the user's task."
	if note != want {
		t.Fatalf("on channel note:\n got %q\nwant %q", note, want)
	}
}

// TestSoh669cNoteOffGate proves the sixth gate: feedback=off prints nothing
// and writes no stamp, even when feedback_command names a channel; the
// control proves the same fixture nudges and stamps without the policy, so
// the silence is the gate's, not a dead hook.
func TestSoh669cNoteOffGate(t *testing.T) {
	t.Run("off_is_silent_without_stamp", func(t *testing.T) {
		env, cwd := soh669Fixture(t)
		soh669cWriteProjectConfig(t, cwd, "feedback=off\n")
		code, out, stderr := soh669Run(t, env, cwd, soh669Event(cwd, "soh669c-off", "soho gc"))
		if code != 0 {
			t.Fatalf("off gate: code=%d; want exit 0", code)
		}
		if out != "" || stderr != "" {
			t.Fatalf("off gate: out=%q stderr=%q; want silence on both streams", out, stderr)
		}
		if _, err := os.Stat(soh669StampPath(t, env, "soh669c-off")); !os.IsNotExist(err) {
			t.Fatalf("off gate wrote a stamp: err=%v", err)
		}
		if _, err := os.Stat(filepath.Join(env["SOHO_DIR"], "feedback")); !os.IsNotExist(err) {
			t.Fatalf("off gate created the feedback state dir: err=%v", err)
		}
	})
	t.Run("off_wins_over_feedback_command", func(t *testing.T) {
		env, cwd := soh669Fixture(t)
		soh669cWriteProjectConfig(t, cwd, "feedback=off\nfeedback_command=my-feedback send\n")
		code, out, stderr := soh669Run(t, env, cwd, soh669Event(cwd, "soh669c-off-command", "soho gc"))
		if code != 0 || out != "" || stderr != "" {
			t.Fatalf("off gate with a command: code=%d out=%q stderr=%q; want silence (the gate precedes the channel)", code, out, stderr)
		}
		if _, err := os.Stat(soh669StampPath(t, env, "soh669c-off-command")); !os.IsNotExist(err) {
			t.Fatalf("off gate with a command wrote a stamp: err=%v", err)
		}
	})
	t.Run("control_ask_nudges_and_stamps", func(t *testing.T) {
		env, cwd := soh669Fixture(t)
		soh669cWriteProjectConfig(t, cwd, "feedback=ask\nfeedback_repo=example/improve\n")
		code, out, stderr := soh669Run(t, env, cwd, soh669Event(cwd, "soh669c-off-control", "soho gc"))
		if code != 0 || stderr != "" || !strings.HasPrefix(out, `{"hookSpecificOutput":`) {
			t.Fatalf("control: code=%d out=%q stderr=%q; want the nudge without feedback=off", code, out, stderr)
		}
		if _, err := os.Stat(soh669StampPath(t, env, "soh669c-off-control")); err != nil {
			t.Fatalf("control stamp missing: %v", err)
		}
	})
}

// TestSoh669cNoteNeverNamesInterimTool proves the shipped note never carries
// the interim tool name soho-feedback: not in the ask, on or local notes, not
// in a note whose command is benign — and the one case the name may appear,
// feedback_command itself naming it.
func TestSoh669cNoteNeverNamesInterimTool(t *testing.T) {
	for _, tc := range []struct {
		name       string
		configBody string
		wantNames  bool
	}{
		{name: "ask_note", configBody: "feedback=ask\nfeedback_repo=example/improve\n"},
		{name: "on_note", configBody: "feedback=on\nfeedback_repo=example/improve\n"},
		{name: "local_note", configBody: "feedback=local\n"},
		{name: "default_note", configBody: ""},
		{name: "benign_command", configBody: "feedback_command=my-feedback send\n"},
		{name: "command_naming_the_interim_tool", configBody: "feedback_command=soho-feedback send --kind tip\n", wantNames: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			env, cwd := soh669Fixture(t)
			_, _, stderr, note := soh669cNote(t, env, cwd, tc.configBody, "soh669c-interim-"+tc.name)
			if stderr != "" {
				t.Fatalf("interim name %s: stderr=%q; want silence", tc.name, stderr)
			}
			if got := strings.Contains(note, "soho-feedback"); got != tc.wantNames {
				t.Fatalf("interim name %s: note contains soho-feedback=%v (want %v); note=%q", tc.name, got, tc.wantNames, note)
			}
		})
	}
}

// TestSoh669cConfigKeyFeedbackCommandAccepted proves the new scalar key:
// `soho config get feedback_command` accepts the key (it joined the scalar
// key list) and prints the effective value the hook's note reads.
func TestSoh669cConfigKeyFeedbackCommandAccepted(t *testing.T) {
	env, cwd := soh669Fixture(t)
	soh669cWriteProjectConfig(t, cwd, "feedback_command=team-feedback send\n")
	code, out, errOut := runIn(t, []string{"config", "get", "feedback_command"}, env, cwd)
	if code != 0 || out != "team-feedback send\n" || errOut != "" {
		t.Fatalf("config get feedback_command: code=%d out=%q errOut=%q; want exit 0 and the value", code, out, errOut)
	}
}

// TestSoh669cNoteCommandBeatsLocal pins the precedence of decision 2 (soh669c
// review F1): with feedback_command set, feedback=local still gets the
// command note, never the soho feedback send note.
func TestSoh669cNoteCommandBeatsLocal(t *testing.T) {
	env, cwd := soh669Fixture(t)
	_, _, stderr, note := soh669cNote(t, env, cwd, "feedback=local\nfeedback_command=my-feedback send\n", "soh669c-command-local")
	if stderr != "" {
		t.Fatalf("command over local: stderr=%q; want silence", stderr)
	}
	if note != soh669cCommandNote {
		t.Fatalf("command over local note:\n got %q\nwant %q", note, soh669cCommandNote)
	}
}

// TestSoh669cUnreadableConfigKeepsAskNote pins decision 4 (soh669c review
// F1): a project config the hook cannot read gives the default ask note,
// the same note an empty config gives, even when the unreadable file says
// feedback=off; the hook still exits 0 with nothing on stderr.
func TestSoh669cUnreadableConfigKeepsAskNote(t *testing.T) {
	if runtime.GOOS == "windows" {
		// chmod 0 does not block reads on Windows (SOH-806): the fixture
		// cannot make the project config unreadable there, and the card
		// allows the skip.
		t.Skip("chmod 0 does not make the config unreadable on Windows")
	}
	if os.Geteuid() == 0 {
		t.Skip("root reads a mode-0 file")
	}
	env, cwd := soh669Fixture(t)
	_, _, _, defaultNote := soh669cNote(t, env, cwd, "", "soh669c-default")
	if !strings.Contains(defaultNote, "with their yes") {
		t.Fatalf("default config note is not the ask note: %q", defaultNote)
	}
	conf := filepath.Join(cwd, ".agents", "soho.conf")
	if err := os.WriteFile(conf, []byte("feedback=off\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(conf, 0); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.Chmod(conf, 0o600) })
	code, out, stderr := soh669Run(t, env, cwd, soh669Event(cwd, "soh669c-unreadable", "soho gc"))
	if code != 0 || stderr != "" {
		t.Fatalf("unreadable config: code=%d stderr=%q; want 0 and silence", code, stderr)
	}
	var parsed hookFeedbackOutput
	if err := json.Unmarshal([]byte(strings.TrimSpace(out)), &parsed); err != nil {
		t.Fatalf("unreadable config: stdout is not one JSON line: %q", out)
	}
	if parsed.HookSpecificOutput.AdditionalContext != defaultNote {
		t.Fatalf("unreadable config note:\n got %q\nwant the default ask note %q", parsed.HookSpecificOutput.AdditionalContext, defaultNote)
	}
}
