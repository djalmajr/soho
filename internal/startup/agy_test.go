package startup

import (
	"os"
	"strings"
	"testing"
)

// TestEvaluateAgyTrust pins SOH-811 E2: agy's folder-trust screen ("Do
// you trust the contents of this project?") refuses with workspace-trust
// when it owns the tail of the visible frame. The screen is kind-scoped:
// the line matches agy's "contents of this project" question, not claude's
// "files in this folder" trust dialog, and a failed read never refuses.
func TestEvaluateAgyTrust(t *testing.T) {
	fixture, err := os.ReadFile("testdata/agy-folder-trust.txt")
	if err != nil {
		t.Fatal(err)
	}
	// The trust block in scrolled history above a live agy composer: the
	// tail bound belongs to the composer.
	scrollback := string(fixture) +
		"❯ describe a task\n" +
		"one more line\n" +
		"yet another line\n"
	// claude's folder-trust question is a different screen: the agy
	// detector must not claim it (the spawn gates stay kind-scoped, and
	// the anchors do not overlap).
	const claudeTrust = "Accessing workspace:\n\n/work/project\n\nDo you trust the files in this folder?\n\n❯ No, exit\n  Yes, I trust this folder\n\nenter to confirm · esc to cancel\n"
	const composer = "Antigravity CLI\n\n❯ describe a task\n"
	for _, tc := range []struct {
		name, screen  string
		read, blocked bool
	}{
		{"trust fixture", string(fixture), true, true},
		{"trust uppercase", strings.ToUpper(string(fixture)), true, true},
		{"trust scrollback above composer", scrollback, true, false},
		{"claude trust screen", claudeTrust, true, false},
		{"question only", "Do you trust the contents of this project?\n", true, false},
		{"composer", composer, true, false},
		{"read failure", string(fixture), false, false},
		{"empty", "", true, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got := EvaluateAgyTrust(tc.screen, tc.read)
			if got.Refuses() != tc.blocked {
				t.Fatalf("EvaluateAgyTrust(%q, %t) = %+v, blocked=%t", tc.screen, tc.read, got, tc.blocked)
			}
			if tc.blocked && (got.Verdict != VerdictBlocked || got.Reason != ReasonWorkspaceTrust || got.Source != SourceVisible) {
				t.Fatalf("EvaluateAgyTrust(%q, %t) = %+v, want workspace-trust", tc.screen, tc.read, got)
			}
		})
	}
}
