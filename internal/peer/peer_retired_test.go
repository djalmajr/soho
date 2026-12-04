package peer_test

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/djalmajr/soho/internal/collaboration"
	"github.com/djalmajr/soho/internal/core"
	"github.com/djalmajr/soho/internal/peer"
	"github.com/djalmajr/soho/internal/testutil/fakecli"
)

// retiredSendAgent is an `agent get` for the live pane hosting the given
// assistant kind: the retired-recipient refusal keys on this live identity,
// so the fixture reports the kind the pane really runs.
func retiredSendAgent(kind, status, seq string) string {
	return fmt.Sprintf(`{"result":{"agent":{"pane_id":"w0test:p0a","agent":%q,"agent_status":%q,"state_change_seq":%q}}}`, kind, status, seq)
}

// TestSendRetiredRecipient is the published-contract consumer for F1: a new
// `soho send` prompt to a live historical Cursor or Gemini row is refused
// with the shared retirement diagnostic, before any input; an active or
// unlisted peer keeps its existing routing (no blanket refusal for a peer
// without a proven retired kind). The peer log records the refusal, not a
// delivery.
func TestSendRetiredRecipient(t *testing.T) {
	for _, tc := range []struct {
		name       string
		kind       string
		rosterKind string
		refused    bool
	}{
		{"cursor", "cursor", "", true},
		{"gemini", "gemini", "", true},
		{"active-grok", "grok", "", false},
		{"unlisted-copilot", "copilot", "", false},
		// A stale retired roster row never refuses on its own: the live
		// pane identity decides, so a pane now running an active kind
		// keeps its routing.
		{"stale-roster-live-active", "grok", "cursor", false},
	} {
		rosterKind := tc.kind
		if tc.rosterKind != "" {
			rosterKind = tc.rosterKind
		}
		t.Run(tc.name, func(t *testing.T) {
			f := newFixture(t, []fakecli.Rule{
				{Argv: []string{"agent", "get", "w0test:p0a"}, Call: 4, Stdout: retiredSendAgent(tc.kind, "working", "2")},
				{Argv: []string{"agent", "get", "w0test:p0a"}, Stdout: retiredSendAgent(tc.kind, "idle", "1")},
				{Argv: []string{"agent", "read", "w0test:p0a"}, ArgvPrefix: true, Stdout: "ordinary editor\n"},
				{Argv: []string{"agent", "prompt", "w0test:p0a"}, ArgvPrefix: true},
			})
			sd := filepath.Join(f.env["SOHO_DIR"], "ws-test")
			if err := os.MkdirAll(sd, 0o755); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(filepath.Join(sd, "agents.tsv"), []byte("worker\tw0test:p0a\t"+rosterKind+"\timplementer\n"), 0o600); err != nil {
				t.Fatal(err)
			}
			code, out, stderr := f.run([]string{"send", "w0test:p0a", "hello"})
			prompts := len(assignmentPrompts(t, f))
			if !tc.refused {
				if code != 0 || prompts != 1 {
					t.Fatalf("active peer lost its routing: code=%d prompts=%d stderr=%q", code, prompts, stderr)
				}
				return
			}
			if code != 2 {
				t.Fatalf("code=%d out=%q stderr=%q, want exit 2", code, out, stderr)
			}
			if !strings.Contains(stderr, fmt.Sprintf("worker kind '%s' is retired", tc.kind)) || !strings.Contains(stderr, "nothing was sent") {
				t.Fatalf("retirement diagnostic missing: stderr=%q", stderr)
			}
			if prompts != 0 {
				t.Fatalf("retired recipient took input: prompts=%d", prompts)
			}
			if raw, err := os.ReadFile(filepath.Join(sd, "peer-messages.tsv")); err == nil && strings.Contains(string(raw), "\tsent\t") {
				t.Fatalf("refusal recorded a delivery: %s", raw)
			}
		})
	}
}

// TestSendRetiredSwitchAfterResolution covers the identity re-reads of
// the send flow: a target that resolves onto an active pane but reports a
// retired kind on a later read is refused before the next input action
// (the prompt after screenGet/preGet, the next dialog-wait round after
// the loop's get, and the recovery Enter after a successful or stalled prompt). Every case
// starts active (grok/codex) and switches to cursor on a numbered
// identical `agent get` call.
func TestSendRetiredSwitchAfterResolution(t *testing.T) {
	for _, tc := range []struct {
		name       string
		kind       string // identity the send starts with
		switchCall int    // which identical `agent get` reports cursor
		rules      func(pre, box, prompt string) []fakecli.Rule
		wantStage  string
		enter      bool // exercise the preEnterGet gate (prompt was typed)
		skipNow    bool // the dialog loop only runs without --now
	}{
		{
			name: "screen-get", kind: "grok", switchCall: 2,
			rules:     func(pre, box, prompt string) []fakecli.Rule { return nil },
			wantStage: "after the send resolved it",
		},
		{
			name: "pre-get", kind: "grok", switchCall: 3,
			rules:     func(pre, box, prompt string) []fakecli.Rule { return nil },
			wantStage: "after the send resolved it",
		},
		{
			name: "dialog-loop", kind: "grok", switchCall: 3,
			rules: func(pre, box, prompt string) []fakecli.Rule {
				return []fakecli.Rule{{Argv: []string{"agent", "read", "w0test:p0a", "--source", "visible"}, ArgvPrefix: true, Stdout: "Do you trust the files in this folder? [y/n]\n"}}
			},
			wantStage: "while the send waited for the dialog to clear",
			skipNow:   true,
		},
		{
			name: "pre-enter", kind: "codex", switchCall: 5,
			rules: func(pre, box, prompt string) []fakecli.Rule {
				return []fakecli.Rule{
					{Argv: []string{"agent", "read", "w0test:p0a", "--source", "visible"}, Call: 1, Stdout: pre},
					{Argv: []string{"agent", "read", "w0test:p0a", "--source", "recent-unwrapped"}, ArgvPrefix: true, Stdout: "history without receipt\n"},
					fakecli.Rule{Argv: []string{"agent", "prompt", "w0test:p0a", prompt, "--wait", "--until", "working", "--until", "blocked", "--until", "idle", "--until", "done", "--timeout", "15000"}},
				}
			},
			wantStage: "after the message was typed",
			enter:     true,
		},
		{
			name: "stalled-pre-enter", kind: "codex", switchCall: 4,
			rules: func(pre, box, prompt string) []fakecli.Rule {
				return []fakecli.Rule{
					{Argv: []string{"agent", "read", "w0test:p0a", "--source", "visible"}, Call: 1, Stdout: pre},
					{Argv: []string{"agent", "prompt", "w0test:p0a", prompt, "--wait", "--until", "working", "--until", "blocked", "--until", "idle", "--until", "done", "--timeout", "15000"}, Stderr: stalledPromptErr, Code: 1},
				}
			},
			wantStage: "after the message was typed",
			enter:     true,
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			id, prompt := stalledID(t)
			pre := codexPreScreen(t)
			box := strings.Replace(pre, "› Ask Codex to do anything", "› "+peer.PeerOpenTag(id)+" pending", 1)
			rules := tc.rules(pre, box, prompt)
			rules = append(rules,
				fakecli.Rule{Argv: []string{"agent", "get", "w0test:p0a"}, Call: tc.switchCall, Stdout: retiredSendAgent("cursor", "idle", "1")},
				fakecli.Rule{Argv: []string{"agent", "get", "w0test:p0a"}, Stdout: retiredSendAgent(tc.kind, "idle", "1")},
			)
			if tc.enter {
				rules = append(rules, fakecli.Rule{Argv: []string{"agent", "read", "w0test:p0a", "--source", "visible"}, Call: 2, Stdout: box})
			}
			rules = append(rules,
				fakecli.Rule{Argv: []string{"agent", "read", "w0test:p0a"}, ArgvPrefix: true, Stdout: "ordinary editor\n"},
				fakecli.Rule{Argv: []string{"agent", "prompt", "w0test:p0a"}, ArgvPrefix: true},
				fakecli.Rule{Argv: []string{"agent", "send-keys", "w0test:p0a", "enter"}},
			)
			f := newFixture(t, rules)
			dja651Isolate(f)
			args := []string{"send", "w0test:p0a", "hello", "--timeout", "1s"}
			if !tc.skipNow {
				args = append(args, "--now")
			}
			code, out, stderr := f.run(args)
			if code != 2 {
				t.Fatalf("code=%d out=%q stderr=%q, want exit 2", code, out, stderr)
			}
			if !strings.Contains(stderr, "worker kind 'cursor' is retired") || !strings.Contains(stderr, tc.wantStage) {
				t.Fatalf("switch refusal missing (want stage %q): stderr=%q", tc.wantStage, stderr)
			}
			calls, err := fakecli.ReadCallsForConfig(filepath.Join(filepath.Dir(f.bin), "herdr.json"))
			if err != nil {
				t.Fatal(err)
			}
			prompts, enters := 0, 0
			for _, c := range calls {
				if len(c.Argv) > 1 && c.Argv[1] == "prompt" {
					prompts++
				}
				if len(c.Argv) > 1 && c.Argv[1] == "send-keys" {
					enters++
				}
			}
			if want := 0; !tc.enter && prompts != want {
				t.Fatalf("refusal reached the prompt: prompts=%d", prompts)
			}
			if tc.enter && (prompts != 1 || enters != 0) {
				t.Fatalf("Enter gate wrong: prompts=%d send-keys=%d, want 1/0", prompts, enters)
			}
		})
	}
}

// hosting the given assistant kind, in the roster and in its live agent
// get (the participant re-verification requires the two to agree).
func retiredAssignedFixture(t *testing.T, reviewerKind string) (*fixture, collaboration.Store, collaboration.Assignment) {
	t.Helper()
	liveKind := reviewerKind
	dir, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	skill, _ := filepath.Abs(filepath.Join("..", "..", "skills", "soho"))
	rules := []fakecli.Rule{
		{Argv: []string{"agent", "get", "author"}, Stdout: workerAgent("author", "ws:p1", "codex", dir, "a1")},
		{Argv: []string{"agent", "get", "reviewer"}, Stdout: workerAgent("reviewer", "ws:p2", liveKind, dir, "r1")},
		{Argv: []string{"agent", "get", "ws:p2"}, Stdout: workerAgent("reviewer", "ws:p2", liveKind, dir, "r1")},
		{Argv: []string{"agent", "get", "ws:p1"}, Stdout: workerAgent("author", "ws:p1", "codex", dir, "a1")},
		{Argv: []string{"agent", "read"}, ArgvPrefix: true, Stdout: "Worker is editing files\n"},
		{Argv: []string{"agent", "prompt"}, ArgvPrefix: true},
	}
	f := newFixtureAt(t, dir, rules)
	f.env["SOHO_SKILL_DIR"] = skill
	f.env["HERDR_PANE_ID"] = "ws:p1"
	t.Chdir(dir)
	ctx := core.LoadConfig(f.env, dir)
	sd := core.StateDirPath(&ctx, f.env, dir)
	if err := os.MkdirAll(sd, 0o700); err != nil {
		t.Fatal(err)
	}
	roster := fmt.Sprintf("author\tws:p1\tcodex\timplementer\topenai\t\t%s\tfirst\tgpt-5.4\thigh\tmain\tbuild\nreviewer\tws:p2\t%s\treviewer\tanthropic\t\t%s\tsecond\tclaude-opus-5-5\tmedium\tmain\treview\n", dir, reviewerKind, dir)
	if err := os.WriteFile(filepath.Join(sd, "agents.tsv"), []byte(roster), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(core.SessionConfPath(&ctx, f.env, dir), []byte("worker_messages=policy\nworker_messages.rules.request.from=role:implementer\nworker_messages.rules.request.to=role:reviewer\nworker_messages.rules.request.types=review.ready,review.question\nworker_messages.rules.request.scope=assignment\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	ctx = core.LoadConfig(f.env, dir)
	author, err := collaboration.ResolveParticipant(sd, "author", f.env)
	if err != nil {
		t.Fatal(err)
	}
	reviewer, err := collaboration.ResolveParticipant(sd, "reviewer", f.env)
	if err != nil {
		t.Fatal(err)
	}
	s := collaboration.Store{StateDir: sd}
	a, err := s.Create(collaboration.Assignment{Author: author, Reviewer: reviewer, Workspace: "ws-test", Root: dir, BriefHash: "brief", Paths: []string{"file.go"}})
	if err != nil {
		t.Fatal(err)
	}
	return f, s, a
}

// TestAssignedSendRetiredRecipient is the assignment consumer for F1: the
// assignment input path refuses a recipient whose current identity is a
// retired kind before submitting and before recording a delivery; the
// active recipient submits once as before. The herdr route decides from
// the pane's live agent get; a roster/live kind mismatch never reaches
// the refusal because the existing participant re-verification already
// refuses the reused pane ("participant pane, workspace or session no
// longer matches its registration", internal/collaboration/identity.go),
// which is why the fixture keeps roster and live kind together.
func TestAssignedSendRetiredRecipient(t *testing.T) {
	for _, tc := range []struct {
		name    string
		kind    string
		refused bool
	}{
		{"cursor", "cursor", true},
		{"gemini", "gemini", true},
		{"active-claude", "claude", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f, s, a := retiredAssignedFixture(t, tc.kind)
			code, out, stderr := f.run([]string{"send", "reviewer", "question", "--assignment", a.ID, "--type", "review.question"})
			prompts := assignmentPrompts(t, f)
			if !tc.refused {
				if code != 0 || len(prompts) != 1 || !strings.Contains(out, `"status":"submitted"`) {
					t.Fatalf("active recipient lost its delivery: code=%d prompts=%d out=%q stderr=%q", code, len(prompts), out, stderr)
				}
				return
			}
			if code != 2 {
				t.Fatalf("code=%d out=%q stderr=%q, want exit 2", code, out, stderr)
			}
			if !strings.Contains(stderr, fmt.Sprintf("worker kind '%s' is retired", tc.kind)) || !strings.Contains(stderr, "nothing was sent") {
				t.Fatalf("retirement diagnostic missing: stderr=%q", stderr)
			}
			if len(prompts) != 0 {
				t.Fatalf("retired recipient took assignment input: %v", prompts)
			}
			if raw, err := os.ReadFile(filepath.Join(s.StateDir, "peer-messages.tsv")); err == nil && strings.Contains(string(raw), "\t"+a.ID+"\t") {
				t.Fatalf("refusal recorded a delivery: %s", raw)
			}
			current, err := s.Read(a.ID)
			if err != nil || current.Phase != collaboration.Preparing || len(current.Events) != 0 {
				t.Fatalf("refusal advanced the assignment: %+v err=%v", current, err)
			}
		})
	}
}
