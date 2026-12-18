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

// dropLastContentLine removes the last non-empty line of a screen and
// keeps the rest byte for byte; it builds the "no status row" variant of
// the agy capture.
func dropLastContentLine(screen string) string {
	lines := strings.Split(screen, "\n")
	for i := len(lines) - 1; i >= 0; i-- {
		if strings.TrimSpace(lines[i]) != "" {
			return strings.Join(lines[:i], "\n")
		}
	}
	return screen
}

// TestAgyTrustCaptureBlocks pins class variant F1.1 for agy: the real
// capture blocks while the dialog owns the bottom of the frame — its
// "↑/↓ Navigate · enter Confirm" hint is the last non-empty line, or is
// followed only by agy's status row ("auto · <model> · <effort>", the
// capture's last line). Trailing blank lines are ignored.
func TestAgyTrustCaptureBlocks(t *testing.T) {
	fixture := readSOH811Fixture(t, "agy-folder-trust.txt")
	withoutStatus := dropLastContentLine(fixture)
	for _, tc := range []struct{ name, screen string }{
		{"trust capture with status row", fixture},
		{"trust capture without status row", withoutStatus},
		{"trust capture with trailing blank lines", fixture + "\n\n"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got := EvaluateAgyTrust(tc.screen, true)
			if !got.Refuses() || got.Reason != ReasonWorkspaceTrust {
				t.Fatalf("EvaluateAgyTrust(%q) = %+v, want blocked workspace-trust", tc.screen, got)
			}
		})
	}
}

// TestAgyTrustComposerAfterCaptureStaysReady pins class variant F1.2 for
// agy: the capture followed by agy's ready input row means the frame has
// moved on — not blocked.
func TestAgyTrustComposerAfterCaptureStaysReady(t *testing.T) {
	screen := readSOH811Fixture(t, "agy-folder-trust.txt") + "❯ describe a task\n"
	if got := EvaluateAgyTrust(screen, true); got.Refuses() {
		t.Fatalf("EvaluateAgyTrust(%q) = %+v, want observed (input row owns the frame)", screen, got)
	}
}

// TestAgyTrustOutputAfterCaptureStaysReady pins class variant F1.3 for
// agy: the capture followed by one line of command output — not blocked.
func TestAgyTrustOutputAfterCaptureStaysReady(t *testing.T) {
	screen := readSOH811Fixture(t, "agy-folder-trust.txt") + "edited src/main.go (42 lines)\n"
	if got := EvaluateAgyTrust(screen, true); got.Refuses() {
		t.Fatalf("EvaluateAgyTrust(%q) = %+v, want observed (output owns the frame)", screen, got)
	}
}

// TestAgyTrustWithoutNoExitStaysReady pins class variant F3.1: the agy
// trust screen requires BOTH options — "Yes, I trust this folder" and
// "No, exit". A capture missing "No, exit" is not the complete trust
// dialog and never blocks.
func TestAgyTrustWithoutNoExitStaysReady(t *testing.T) {
	lines := strings.Split(readSOH811Fixture(t, "agy-folder-trust.txt"), "\n")
	var without strings.Builder
	for _, line := range lines {
		if strings.TrimSpace(line) == "No, exit" {
			continue
		}
		without.WriteString(line)
		without.WriteString("\n")
	}
	got := EvaluateAgyTrust(without.String(), true)
	if got.Refuses() {
		t.Fatalf("EvaluateAgyTrust(screen without 'No, exit') = %+v, want observed", got)
	}
}

// TestAgyTrustWrappedHintBlocks pins class variant F1.3 of the round-2
// correction (E1): a narrow terminal wraps the navigate/confirm hint over
// two lines. Joined with one space the last two non-empty lines carry the
// full hint, so the dialog owns the frame bottom and the spawn refuses —
// with agy's status row below the hint as well as without it.
func TestAgyTrustWrappedHintBlocks(t *testing.T) {
	fixture := readSOH811Fixture(t, "agy-folder-trust.txt")
	withoutStatus := dropLastContentLine(fixture)
	for _, tc := range []struct{ name, screen string }{
		{"hint wrapped after enter, status row below", strings.Replace(fixture, "↑/↓ Navigate · enter Confirm", "↑/↓ Navigate · enter\nConfirm", 1)},
		{"hint wrapped after the separator, status row below", strings.Replace(fixture, "↑/↓ Navigate · enter Confirm", "↑/↓ Navigate ·\nenter Confirm", 1)},
		{"hint wrapped after enter, no status row", strings.Replace(withoutStatus, "↑/↓ Navigate · enter Confirm", "↑/↓ Navigate · enter\nConfirm", 1)},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got := EvaluateAgyTrust(tc.screen, true)
			if !got.Refuses() || got.Reason != ReasonWorkspaceTrust {
				t.Fatalf("EvaluateAgyTrust(%q) = %+v, want blocked workspace-trust", tc.screen, got)
			}
		})
	}
}

// TestAgyTrustTripleWrappedHintStaysReady pins the two-line join boundary
// of the wrapped-hint rule: a hint split over three lines never joins, so
// it does not own the frame bottom and the spawn stays ready.
func TestAgyTrustTripleWrappedHintStaysReady(t *testing.T) {
	screen := strings.Replace(readSOH811Fixture(t, "agy-folder-trust.txt"), "↑/↓ Navigate · enter Confirm", "↑/↓ Navigate ·\nenter\nConfirm", 1)
	if got := EvaluateAgyTrust(screen, true); got.Refuses() {
		t.Fatalf("three-line wrapped hint was refused: %+v", got)
	}
}

// TestAgyTrustWrappedCaptureWithComposerStaysReady pins class variant
// F1.4 for the wrapped capture: agy's ready input row after a wrapped
// trust dialog means the frame has moved on — not blocked.
func TestAgyTrustWrappedCaptureWithComposerStaysReady(t *testing.T) {
	screen := strings.Replace(readSOH811Fixture(t, "agy-folder-trust.txt"), "↑/↓ Navigate · enter Confirm", "↑/↓ Navigate · enter\nConfirm", 1) + "❯ describe a task\n"
	if got := EvaluateAgyTrust(screen, true); got.Refuses() {
		t.Fatalf("EvaluateAgyTrust(%q) = %+v, want observed (input row owns the frame)", screen, got)
	}
}
