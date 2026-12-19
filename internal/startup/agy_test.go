package startup

import (
	"os"
	"strconv"
	"strings"
	"testing"
)

// TestEvaluateAgyTrust pins SOH-811 E2: agy's folder-trust screen ("Do
// you trust the contents of this project?") refuses with workspace-trust
// when its whole block owns the bottom of the visible frame. The screen is
// kind-scoped: the anchor matches agy's "contents of this project"
// question, not claude's "files in this folder" trust dialog, and a failed
// read never refuses.
func TestEvaluateAgyTrust(t *testing.T) {
	fixture, err := os.ReadFile("testdata/agy-folder-trust.txt")
	if err != nil {
		t.Fatal(err)
	}
	// The trust block in scrolled history above a live agy composer: the
	// bottom of the frame belongs to the composer.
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

// TestAgyTrustCaptureBlocks pins class variant R.1: the real capture
// blocks as captured while the dialog owns the bottom of the frame — its
// "↑/↓ Navigate · enter Confirm" hint is the last line, or is followed
// only by agy's status row ("auto · <model> · <effort>", the capture's
// last line, optional). Trailing blank lines are ignored.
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

// TestAgyTrustComposerAfterCaptureStaysReady pins the ready-frame guard:
// the capture followed by agy's ready input row means the frame has moved
// on — not blocked.
func TestAgyTrustComposerAfterCaptureStaysReady(t *testing.T) {
	screen := readSOH811Fixture(t, "agy-folder-trust.txt") + "❯ describe a task\n"
	if got := EvaluateAgyTrust(screen, true); got.Refuses() {
		t.Fatalf("EvaluateAgyTrust(%q) = %+v, want observed (input row owns the frame)", screen, got)
	}
}

// TestAgyTrustOutputAfterCaptureStaysReady pins the output guard: the
// capture followed by one line of command output — not blocked.
func TestAgyTrustOutputAfterCaptureStaysReady(t *testing.T) {
	screen := readSOH811Fixture(t, "agy-folder-trust.txt") + "edited src/main.go (42 lines)\n"
	if got := EvaluateAgyTrust(screen, true); got.Refuses() {
		t.Fatalf("EvaluateAgyTrust(%q) = %+v, want observed (output owns the frame)", screen, got)
	}
}

// TestAgyTrustWithoutNoExitStaysReady pins the complete-block invariant:
// the agy trust screen requires BOTH options — "Yes, I trust this folder"
// and "No, exit". A capture missing "No, exit" is not the complete trust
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

// TestAgyTrustWrappedHintBlocks pins class variant F1.1 and the round-2
// wrap cases: a narrow terminal wraps the navigate/confirm hint over two
// lines, possibly mid-word ("Conf"/"irm"). Whitespace only ever changes by
// the wrap, so every two-line wrap of the hint still refuses — with agy's
// status row below the hint as well as without it.
func TestAgyTrustWrappedHintBlocks(t *testing.T) {
	fixture := readSOH811Fixture(t, "agy-folder-trust.txt")
	withoutStatus := dropLastContentLine(fixture)
	const hint = "↑/↓ Navigate · enter Confirm"
	for _, tc := range []struct{ name, screen string }{
		{"hint wrapped after enter, status row below", replaceOnce(fixture, hint, "↑/↓ Navigate · enter\nConfirm")},
		{"hint wrapped after the separator, status row below", replaceOnce(fixture, hint, "↑/↓ Navigate ·\nenter Confirm")},
		{"hint wrapped mid-word, status row below", replaceOnce(fixture, hint, "↑/↓ Navigate · enter Conf\nirm")},
		{"hint wrapped after enter, no status row", replaceOnce(withoutStatus, hint, "↑/↓ Navigate · enter\nConfirm")},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got := EvaluateAgyTrust(tc.screen, true)
			if !got.Refuses() || got.Reason != ReasonWorkspaceTrust {
				t.Fatalf("EvaluateAgyTrust(%q) = %+v, want blocked workspace-trust", tc.screen, got)
			}
		})
	}
}

// TestAgyTrustTripleWrappedHintBlocks pins class variant F1.2: a hint
// split over three lines is still the same whitespace-free text, so the
// dialog still refuses.
func TestAgyTrustTripleWrappedHintBlocks(t *testing.T) {
	screen := replaceOnce(readSOH811Fixture(t, "agy-folder-trust.txt"), "↑/↓ Navigate · enter Confirm", "↑/↓ Navigate ·\nenter\nConfirm")
	if got := EvaluateAgyTrust(screen, true); !got.Refuses() || got.Reason != ReasonWorkspaceTrust {
		t.Fatalf("EvaluateAgyTrust(%q) = %+v, want blocked workspace-trust", screen, got)
	}
}

// TestAgyTrustAnchorWrapsBlock pins class variant F2.1: the wrapped agy
// question (the anchor) and the wrapped status row are the same
// whitespace-free text, so the block still parses.
func TestAgyTrustAnchorWrapsBlock(t *testing.T) {
	fixture := readSOH811Fixture(t, "agy-folder-trust.txt")
	for _, tc := range []struct{ name, screen string }{
		{"question split", replaceOnce(fixture, "Do you trust the contents of this project?", "Do you trust the contents of this\nproject?")},
		{"status row split", replaceOnce(fixture, "auto · Gemini Hydrogen · medium", "auto · Gemini Hydrogen ·\nmedium")},
		{"status row split mid-field", replaceOnce(fixture, "auto · Gemini Hydrogen · medium", "auto · Gemini Hydroge\nn · medium")},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got := EvaluateAgyTrust(tc.screen, true)
			if !got.Refuses() || got.Reason != ReasonWorkspaceTrust {
				t.Fatalf("EvaluateAgyTrust(%q) = %+v, want blocked workspace-trust", tc.screen, got)
			}
		})
	}
}

// TestAgyTrustWrappedCaptureWithComposerStaysReady pins the ready-frame
// guard for the wrapped capture: agy's ready input row after a wrapped
// trust dialog means the frame has moved on — not blocked.
func TestAgyTrustWrappedCaptureWithComposerStaysReady(t *testing.T) {
	screen := replaceOnce(readSOH811Fixture(t, "agy-folder-trust.txt"), "↑/↓ Navigate · enter Confirm", "↑/↓ Navigate · enter\nConfirm") + "❯ describe a task\n"
	if got := EvaluateAgyTrust(screen, true); got.Refuses() {
		t.Fatalf("EvaluateAgyTrust(%q) = %+v, want observed (input row owns the frame)", screen, got)
	}
}

// TestAgyTrustWrapSweep is the SOH-811b E4 sweep for the agy dialog:
// every wrap point of the hint, of the anchor (the question) and of the
// status row (every character boundary) still blocks, and the frame that
// is not the dialog — text between the last dialog line and the hint,
// output quoting the hint, the whole block followed by any other line —
// stays ready.
func TestAgyTrustWrapSweep(t *testing.T) {
	fixture := readSOH811Fixture(t, "agy-folder-trust.txt")
	const hint = "↑/↓ Navigate · enter Confirm"
	const anchor = "Do you trust the contents of this project?"
	const status = "auto · Gemini Hydrogen · medium"
	for _, pt := range runeSplitPoints(hint) {
		t.Run("hint wrap at "+strconv.Itoa(pt), func(t *testing.T) {
			assertBlocked(t, EvaluateAgyTrust(replaceOnce(fixture, hint, wrapAt(hint, pt)), true), ReasonWorkspaceTrust)
		})
	}
	for _, pt := range runeSplitPoints(anchor) {
		t.Run("anchor wrap at "+strconv.Itoa(pt), func(t *testing.T) {
			assertBlocked(t, EvaluateAgyTrust(replaceOnce(fixture, anchor, wrapAt(anchor, pt)), true), ReasonWorkspaceTrust)
		})
	}
	for _, pt := range runeSplitPoints(status) {
		t.Run("status row wrap at "+strconv.Itoa(pt), func(t *testing.T) {
			assertBlocked(t, EvaluateAgyTrust(replaceOnce(fixture, status, wrapAt(status, pt)), true), ReasonWorkspaceTrust)
		})
	}
	// A wrap into three lines: split the hint at two interior rune
	// boundaries, near the one-third and two-thirds points.
	ps := runeSplitPoints(hint)
	third, twoThirds := ps[len(ps)/3], ps[2*len(ps)/3]
	t.Run("hint wrapped over three lines", func(t *testing.T) {
		// Insert the later boundary first so the earlier offset stays
		// valid (the newline shifts every byte after it).
		assertBlocked(t, EvaluateAgyTrust(replaceOnce(fixture, hint, wrapAt(wrapAt(hint, twoThirds), third)), true), ReasonWorkspaceTrust)
	})
	// Text between the last dialog line ("No, exit") and the hint is not
	// the dialog: the block must parse completely, ending with the hint.
	t.Run("text before the hint is not the dialog", func(t *testing.T) {
		var out []string
		inserted := false
		for _, line := range strings.Split(fixture, "\n") {
			if !inserted && strings.Contains(line, hint) {
				out = append(out, "  edited src/main.go (42 lines)")
				inserted = true
			}
			out = append(out, line)
		}
		if !inserted {
			t.Fatalf("fixture did not contain the hint line")
		}
		if got := EvaluateAgyTrust(strings.Join(out, "\n"), true); got.Refuses() {
			t.Fatalf("EvaluateAgyTrust = %+v, want observed", got)
		}
	})
	// Output quoting the hint, and the whole block followed by any other
	// line, stay ready (F3.1, F3.2).
	t.Run("hint quoted in output", func(t *testing.T) {
		if got := EvaluateAgyTrust(fixture+"output: "+hint+"\n", true); got.Refuses() {
			t.Fatalf("EvaluateAgyTrust = %+v, want observed", got)
		}
	})
	t.Run("hint quoted in wrapped output", func(t *testing.T) {
		screen := fixture + "output: ↑/↓ Navigate · enter\nConfirm\n"
		if got := EvaluateAgyTrust(screen, true); got.Refuses() {
			t.Fatalf("EvaluateAgyTrust = %+v, want observed", got)
		}
	})
	t.Run("block followed by another line", func(t *testing.T) {
		if got := EvaluateAgyTrust(fixture+"done\n", true); got.Refuses() {
			t.Fatalf("EvaluateAgyTrust = %+v, want observed", got)
		}
	})
}

// TestAgyTrustShortTailStaysReady pins class variant F3.1 (SOH-811b
// correction round 1): a short trailing word after the real capture is
// ready output, not the status row's effort. The reviewed matcher bounded
// the effort to eight runes and joined every tail line, so "ok", "hi" and
// "x" became the effort and blocked; the effort field is now one of the
// fixed levels agy offers (internal/kinds), whatever the tail says.
func TestAgyTrustShortTailStaysReady(t *testing.T) {
	fixture := readSOH811Fixture(t, "agy-folder-trust.txt")
	withoutStatus := dropLastContentLine(fixture)
	for _, tc := range []struct{ name, screen string }{
		{"status row then ok", fixture + "ok\n"},
		{"status row then hi", fixture + "hi\n"},
		{"status row then x", fixture + "x\n"},
		{"no status row then ok", withoutStatus + "ok\n"},
		{"no status row then hi", withoutStatus + "hi\n"},
		{"no status row then x", withoutStatus + "x\n"},
		{"unknown effort turbo", strings.Replace(fixture, "auto · Gemini Hydrogen · medium", "auto · Gemini Hydrogen · turbo", 1)},
		{"unknown effort minimal", strings.Replace(fixture, "auto · Gemini Hydrogen · medium", "auto · Gemini Hydrogen · minimal", 1)},
		{"effort above agy's ceiling xhigh", strings.Replace(fixture, "auto · Gemini Hydrogen · medium", "auto · Gemini Hydrogen · xhigh", 1)},
		{"status row, blank, then ok", fixture + "\nok\n"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if got := EvaluateAgyTrust(tc.screen, true); got.Refuses() {
				t.Fatalf("EvaluateAgyTrust(%q) = %+v, want observed (ready output owns the tail)", tc.screen, got)
			}
		})
	}
}

// TestAgyTrustBoxTailStaysReady pins class variant F3.2 (SOH-811b
// correction round 1): a box-only line below the hint — the frame's rule
// characters, "────" or "+" — is not the status row and means the frame
// moved on. Box-only lines are dropped above the hint only; below it they
// are output like any other text.
func TestAgyTrustBoxTailStaysReady(t *testing.T) {
	fixture := readSOH811Fixture(t, "agy-folder-trust.txt")
	for _, tail := range []string{"────────────────────────────────────────", "+", "╌╌╌╌╌╌╌╌", "││", "+----+"} {
		t.Run("box tail "+tail, func(t *testing.T) {
			if got := EvaluateAgyTrust(fixture+tail+"\n", true); got.Refuses() {
				t.Fatalf("EvaluateAgyTrust(fixture+%q) = %+v, want observed (box-only tail is not the status row)", tail, got)
			}
		})
	}
}

// TestAgyTrustStatusWrapBoundary pins the [boundary] marker of the
// correction (F3.3): the status row's wrap joins at most two lines, and
// only when the joined text matches "auto · <model> · <effort>" exactly —
// a two-line wrap still blocks, a three-line wrap is ready.
func TestAgyTrustStatusWrapBoundary(t *testing.T) {
	fixture := readSOH811Fixture(t, "agy-folder-trust.txt")
	const status = "auto · Gemini Hydrogen · medium"
	t.Run("two-line wrap blocks", func(t *testing.T) {
		for _, pt := range []int{5, 16, 19, 24} {
			assertBlocked(t, EvaluateAgyTrust(strings.Replace(fixture, status, wrapAt(status, pt), 1), true), ReasonWorkspaceTrust)
		}
	})
	t.Run("wrap inside the right-aligned indentation blocks", func(t *testing.T) {
		// SOH-811b review round 2 F1: the capture right-aligns the row; a
		// narrow terminal can wrap inside that indentation, leaving a
		// whitespace-only fragment above the row.
		for _, pad := range []string{" ", "   ", "\t "} {
			assertBlocked(t, EvaluateAgyTrust(strings.Replace(fixture, status, pad+"\n"+status, 1), true), ReasonWorkspaceTrust)
		}
	})
	t.Run("whitespace fragment plus a wrapped row blocks", func(t *testing.T) {
		// SOH-811b review round 3 F1: an indentation fragment and a row
		// wrapped in two are still the status row.
		assertBlocked(t, EvaluateAgyTrust(strings.Replace(fixture, status, "   \n"+wrapAt(status, 19), 1), true), ReasonWorkspaceTrust)
	})
	t.Run("output among the wrapped fragments stays ready", func(t *testing.T) {
		for _, tail := range []string{wrapAt(status, 19) + "\nok", "ok\n" + wrapAt(status, 19), wrapAt(status, 19) + "\n────"} {
			if got := EvaluateAgyTrust(strings.Replace(fixture, status, tail, 1), true); got.Refuses() {
				t.Fatalf("EvaluateAgyTrust(%q) = %+v, want observed", tail, got)
			}
		}
	})
	t.Run("three-line wrap blocks", func(t *testing.T) {
		// Insert the later boundary first so the earlier offset stays valid.
		three := wrapAt(wrapAt(status, 19), 5)
		assertBlocked(t, EvaluateAgyTrust(strings.Replace(fixture, status, three, 1), true), ReasonWorkspaceTrust)
	})
}

// TestAgyTrustStatusWrapAnyWidth is SOH-811c: the right-aligned status row,
// indentation included, wrapped at any terminal width still blocks, while a
// word among the fragments stays ready. The bound is on the joined text, not
// on the raw lines.
func TestAgyTrustStatusWrapAnyWidth(t *testing.T) {
	fixture := readSOH811Fixture(t, "agy-folder-trust.txt")
	const status = "auto · Gemini Hydrogen · medium"
	var row string
	for _, line := range strings.Split(fixture, "\n") {
		if strings.Contains(line, status) {
			row = line
		}
	}
	if row == "" {
		t.Fatal("the capture has no status row")
	}
	wrapCols := func(line string, cols int) string {
		runes := []rune(line)
		var parts []string
		for len(runes) > cols {
			parts = append(parts, string(runes[:cols]))
			runes = runes[cols:]
		}
		parts = append(parts, string(runes))
		return strings.Join(parts, "\n")
	}
	for _, cols := range []int{4, 10, 20, 33} {
		wrapped := wrapCols(row, cols)
		assertBlocked(t, EvaluateAgyTrust(strings.Replace(fixture, row, wrapped, 1), true), ReasonWorkspaceTrust)
		withWord := wrapped + "\nok"
		if got := EvaluateAgyTrust(strings.Replace(fixture, row, withWord, 1), true); got.Refuses() {
			t.Fatalf("cols %d + trailing word: %+v, want observed", cols, got)
		}
	}
	long := "auto · " + strings.Repeat("G", agyStatusTailMaxRunes) + " · medium"
	if got := EvaluateAgyTrust(strings.Replace(fixture, status, long, 1), true); got.Refuses() {
		t.Fatalf("a status text over the rune bound must not block: %+v", got)
	}
}
