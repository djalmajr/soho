package cli

// SOH-460/SOH-458: every command that resolves a worker name keeps its
// refusal and exit code, and appends why spawn never opened that name.

import (
	"encoding/json"
	"os"
	"strings"
	"testing"

	"github.com/djalmajr/soho/internal/testutil/fakecli"
)

func rosterHintInvalidNames() []struct{ name, reason string } {
	long := strings.Repeat("a", 33)
	return []struct{ name, reason string }{
		{long, "; '" + long + "' is not a valid agent name (longer than 32 characters), so spawn never opened it"},
		{"Review", "; 'Review' is not a valid agent name (must start with a lowercase letter), so spawn never opened it"},
		{"review.1", "; 'review.1' is not a valid agent name (only a-z, 0-9, _ and - are allowed), so spawn never opened it"},
	}
}

func TestReleaseReopenInvalidNameReason(t *testing.T) {
	for _, tc := range rosterHintInvalidNames() {
		t.Run(tc.name, func(t *testing.T) {
			f := newReleaseFixture(t, "", "")
			r := f.run(t, tc.name)
			// SOH-854 round 2 F2: the release not-found refusal keeps the
			// reason and ends with the cwd rule; reopen keeps its own wording.
			if r.code != 3 || !strings.HasSuffix(r.stderr, tc.reason+"; soho resolves the session from the current directory\n") {
				t.Fatalf("release: code=%d stderr=%q want 3 ending with %q", r.code, r.stderr, tc.reason)
			}

			o := newReopenFixture(t, "")
			reopened := o.reopen(t, tc.name)
			if reopened.code != 3 || !strings.HasSuffix(reopened.stderr, tc.reason+"\n") {
				t.Fatalf("reopen: code=%d stderr=%q want 3 ending with %q", reopened.code, reopened.stderr, tc.reason)
			}
		})
	}
}

func TestDispatchInvalidNameReason(t *testing.T) {
	for _, tc := range rosterHintInvalidNames() {
		t.Run(tc.name, func(t *testing.T) {
			f := newDispatchArrivalFixture(t, "idle", 1, 2, "", "0")
			code, _, stderr := f.run(t, tc.name, f.brief, "--no-wait")
			want := "soho: agent '" + tc.name + "' is not in this skill's roster (spawn it first, or pass a name you spawned)" + tc.reason + "\n"
			if code != 3 || stderr != want {
				t.Fatalf("dispatch: code=%d stderr=%q want 3 %q", code, stderr, want)
			}
		})
	}
}

func TestModelSetInvalidNameReason(t *testing.T) {
	for _, tc := range rosterHintInvalidNames() {
		t.Run(tc.name, func(t *testing.T) {
			f := newModelSetHcFixture(t, "")
			code, _, stderr := f.run(t, tc.name, "openai/gpt-5")
			want := "soho: agent '" + tc.name + "' is not in this skill's roster (spawn it first, or pass a name you spawned)" + tc.reason + "\n"
			if code != 3 || stderr != want {
				t.Fatalf("model-set: code=%d stderr=%q want 3 %q", code, stderr, want)
			}
		})
	}
}

func TestRosterHintKeepsValidMissingNameUnchanged(t *testing.T) {
	f := newReleaseFixture(t, "", "")
	r := f.run(t, "absent")
	// SOH-854 F1: every release not-found refusal — hc or herdr, state
	// present or missing — ends with the same cwd rule; the base message is
	// unchanged and the full refusal is asserted directly.
	want := "soho: agent 'absent' is not in the roster (state dir: " + f.state +
		"); soho resolves the session from the current directory; run release from the project that spawned absent\n"
	if r.code != 3 || r.stderr != want {
		t.Fatalf("release: code=%d stderr=%q want 3 %q", r.code, r.stderr, want)
	}
}

// TestReleaseHerdrInvalidNameEndsWithCwdRule is SOH-854 round 2 F2 adapted
// from the review probe TestReviewRound2HerdrInvalidNameNeedsCwdRule: on
// herdr too, an invalid-name not-found refusal ends with the cwd rule.
func TestReleaseHerdrInvalidNameEndsWithCwdRule(t *testing.T) {
	f := newReleaseFixture(t, "", "")
	r := f.run(t, "Worker")
	want := "soho: agent 'Worker' is not in the roster (state dir: " + f.state +
		"); 'Worker' is not a valid agent name (must start with a lowercase letter), so spawn never opened it; soho resolves the session from the current directory\n"
	if r.code != 3 || r.stderr != want {
		t.Fatalf("code=%d stderr=%q; want 3 %q", r.code, r.stderr, want)
	}
}

// TestReleaseHerdrCloseUnknownKeepsRefusal sweeps the herdr --close class:
// the orphan lookup keeps its own (FindOrphan) path without a snapshot, the
// refusal keeps the cwd rule, and the exit code stays the usual not-found 3.
func TestReleaseHerdrCloseUnknownKeepsRefusal(t *testing.T) {
	f := newReleaseFixture(t, "", "")
	// The orphan lookup reads the agent list; a failed list dies with the
	// backend's own error, so the fixture answers it with no agents.
	raw, err := os.ReadFile(f.configFile)
	if err != nil {
		t.Fatal(err)
	}
	var script struct {
		Log   string         `json:"log"`
		Rules []fakecli.Rule `json:"rules"`
	}
	if err := json.Unmarshal(raw, &script); err != nil {
		t.Fatal(err)
	}
	script.Rules = append(script.Rules, fakecli.Rule{Argv: []string{"agent", "list"}, Stdout: `{"result":{"agents":[]}}`})
	out, err := json.Marshal(script)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(f.configFile, out, 0o600); err != nil {
		t.Fatal(err)
	}
	r := f.run(t, "absent", "--close")
	want := "soho: agent 'absent' is not in the roster (state dir: " + f.state + "); soho resolves the session from the current directory; run release from the project that spawned absent\n"
	if r.code != 3 || r.stderr != want {
		t.Fatalf("code=%d stderr=%q; want 3 %q", r.code, r.stderr, want)
	}
}
