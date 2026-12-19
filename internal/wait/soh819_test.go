package wait

// SOH-819 stage 1 (feedback O18, review correction round 2): the stalled-
// screen and idle alerts name the program of the newest command row in the
// frame they already sampled, never its arguments, so no secret can be
// printed. Round 2 removed all shell-like parsing: a row is a trimmed line
// starting with one of five literal markers, the program is the first
// whitespace-separated token of the row's command text, and the whole token
// must be a whitelisted name. The helper is a pure function over the frame
// string; these tests pin the row forms, the newest-row-only rule, the token
// whitelist, the whole real captures, the seven class variants of the round-2
// review and the two warning sites that append the hint.

import (
	"bytes"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/djalmajr/soho/internal/platform"
)

const soh819HintSuffix = " (read the terminal for its arguments)"

func soh819Hint(program string) string {
	return "; last visible command: " + program + soh819HintSuffix
}

func writeStuckMarker(t *testing.T, f *queuedProbeFixture, screen string) {
	t.Helper()
	if err := os.WriteFile(f.marker("stuck-hash"), []byte(stringInt(CksumField(NormalizeScreen(screen)))+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(f.marker("stuck-since"), []byte("1999999930\n"), 0o600); err != nil {
		t.Fatal(err)
	}
}

func TestSoh819ClassF11NewestRowWins(t *testing.T) {
	// F1.1: the scan walks the frame bottom-up and takes the newest row, so
	// an older valid row never names the program.
	frame := "$ echo first\nnoise\n$ rsync -a /a\n"
	if got, want := visibleCommandHint(frame), soh819Hint("rsync"); got != want {
		t.Fatalf("hint = %q, want %q", got, want)
	}
	codex := "• Ran git status --short\nthinking\n• Ran rsync -a /a\n"
	if got, want := visibleCommandHint(codex), soh819Hint("rsync"); got != want {
		t.Fatalf("codex hint = %q, want %q", got, want)
	}
}

func TestSoh819ClassF12InvalidNewestRowNeverFallsBack(t *testing.T) {
	// F1.2: when the newest row's token is not a valid program name, no hint
	// is produced even though an older row would name one.
	frame := "$ rsync -a /a\n$ API_KEY=secret curl -H \"x\" https://h\n"
	if got := visibleCommandHint(frame); got != "" {
		t.Fatalf("hint = %q, want empty", got)
	}
}

func TestSoh819ClassF21EscapedAssignmentGivesNoHint(t *testing.T) {
	// F2.1: no quote or escape handling. The first token carries the
	// assignment and the backslash, so it is not a program name and the row
	// gives no hint; the value text never reaches the warning.
	frame := "$ API_KEY=abc\\ secret curl\n"
	if got := visibleCommandHint(frame); got != "" {
		t.Fatalf("hint = %q, want empty", got)
	}
}

func TestSoh819ClassF31WrapperNameIsTheProgram(t *testing.T) {
	// F3.1: no wrapper skipping and no option or assignment skipping: the
	// first token is the printed program, even when it is a wrapper.
	for _, tc := range []struct{ name, frame, want string }{
		{"sudo keeps its operand", "$ sudo -u root rsync\n", soh819Hint("sudo")},
		{"env with an assignment operand", "$ env API_KEY=abc123 ./deploy --flag\n", soh819Hint("env")},
		{"env with an unset option", "$ env --unset FOO rsync\n", soh819Hint("env")},
		{"time with an output option", "$ time -o /tmp/result make\n", soh819Hint("time")},
		{"exec with an alias", "$ exec -a alias go\n", soh819Hint("exec")},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if got := visibleCommandHint(tc.frame); got != tc.want {
				t.Fatalf("hint = %q, want %q", got, tc.want)
			}
		})
	}
}

func TestSoh819ClassF41UnanchoredBashGivesNoHint(t *testing.T) {
	// F4.1: "Bash(" must start the trimmed line. Output text that merely
	// contains the marker is not a command row.
	for _, tc := range []struct{ name, frame string }{
		{"output text", "output Bash(rsync -a)\n"},
		{"prefixed text", "prefix Bash(rsync -a)\n"},
		{"inside prose", "the tool printed Bash(rsync -a) twice\n"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if got := visibleCommandHint(tc.frame); got != "" {
				t.Fatalf("hint = %q, want empty", got)
			}
		})
	}
}

func TestSoh819ClassF51FullCodexCapture(t *testing.T) {
	// F5.1: the repository's real Codex capture goes to the helper whole,
	// never sliced. Its newest "• Ran" row (line 14) starts with the
	// GOCACHE= assignment, whose token is not a program name, so the whole
	// capture gives no hint and the older "• Ran git status" row (line 6)
	// is not a fallback. Slicing the window from line 6 — the old test's
	// construction — would name git and fail here.
	raw, err := os.ReadFile(filepath.Join("..", "cli", "testdata", "codex-0.164-compacted-windowless.txt"))
	if err != nil {
		t.Fatal(err)
	}
	if got := visibleCommandHint(string(raw)); got != "" {
		t.Fatalf("hint = %q, want empty for the full capture", got)
	}
}

func TestSoh819ClassF61ControlRuneTokenGivesNoHint(t *testing.T) {
	// F6.1: the whole token is validated before its base name is taken, so
	// a control rune in a path directory (review F6) or in the name itself
	// is rejected.
	for _, tc := range []struct{ name, frame string }{
		{"del inside the program token", "$ rs\x7fn -a /a /b\n"},
		{"del in a path directory", "$ /tmp/\x7f/rsync -a\n"},
		{"next line rune in the program token", "$ rs\u0085ync -a /a /b\n"},
		{"del in a bash call", "⏺ Bash(te\x7fst /a)\n"},
		{"del in a bash call path directory", "⏺ Bash(/tmp/\x7f/rsync -a)\n"},
		{"del in a codex row", "• Ran gi\x7ft status\n"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if got := visibleCommandHint(tc.frame); got != "" {
				t.Fatalf("hint = %q, want empty", got)
			}
		})
	}
}

func TestSoh819VisibleCommandHintVariants(t *testing.T) {
	// E1/E2/E3: the five recognised row forms, the newest-row rule, ANSI
	// stripping, the base name and the token whitelist. The message wording
	// is pinned here by exact equality; only the program is printed, never
	// the arguments.
	for _, tc := range []struct {
		name  string
		frame string
		want  string
	}{
		{
			name:  "prompt line names the program",
			frame: "copying data\n\n$ rsync -a \"$SRC/\" /\nWaiting for output\n",
			want:  soh819Hint("rsync"),
		},
		{
			name:  "claude starred Bash call names the program",
			frame: "⏺ Bash(rsync -a /a /b)\n⎿  Output\n",
			want:  soh819Hint("rsync"),
		},
		{
			name:  "bare Bash call names the program",
			frame: "Bash(git status --short)\n",
			want:  soh819Hint("git"),
		},
		{
			name:  "codex Ran row names the program",
			frame: "thinking\n• Ran git status --short\n  └ (no output)\n",
			want:  soh819Hint("git"),
		},
		{
			name:  "codex Running row names the program",
			frame: "• Running go build ./...\n",
			want:  soh819Hint("go"),
		},
		{
			name:  "newest command row wins",
			frame: "$ echo first\nnoise\n$ echo second\n",
			want:  soh819Hint("echo"),
		},
		{
			name:  "ansi escapes stripped",
			frame: "\x1b[32m⏺ Bash(ls -la)\x1b[0m\n",
			want:  soh819Hint("ls"),
		},
		{
			name:  "absolute program path prints its base name",
			frame: "$ /usr/bin/rsync -a /a /b\n",
			want:  soh819Hint("rsync"),
		},
		{
			name:  "relative path prints its base name",
			frame: "$ ./deploy --flag\n",
			want:  soh819Hint("deploy"),
		},
		{
			name:  "plus sign is a valid program character",
			frame: "$ g++ -O2 build.c\n",
			want:  soh819Hint("g++"),
		},
		{
			name:  "token at the 128-character bound is valid",
			frame: "$ " + strings.Repeat("a", 128) + " -a\n",
			want:  soh819Hint(strings.Repeat("a", 128)),
		},
		{
			// E2 is the whole rule: the first token is the program and "-"
			// is in the whitelist class, so an option-shaped first token
			// prints as written; there is no option skipping left.
			name:  "option-shaped first token is printed as written",
			frame: "$ -rf /tmp/x\n",
			want:  soh819Hint("-rf"),
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if got := visibleCommandHint(tc.frame); got != tc.want {
				t.Fatalf("hint = %q, want %q", got, tc.want)
			}
		})
	}
}

func TestSoh819VisibleCommandHintNoMatch(t *testing.T) {
	// E1/E2 negatives: no row anywhere in the frame, an empty frame, markers
	// that are not the exact form, an incomplete claude call and tokens
	// outside the whitelist.
	for _, tc := range []struct {
		name  string
		frame string
	}{
		{"no command line", "progress 10%\nworking\nstill working\n"},
		{"empty frame", ""},
		{"dollar without space is not a prompt", "$rsync -a /a /b\n"},
		{"marker glued to text", "•Ran rsync -a /a\n"},
		{"Bash without a closing paren", "⏺ Bash(rsync -a /a /b\n"},
		{"empty Bash call", "⏺ Bash()\n"},
		{"Bash prefix alone", "Bash(\n"},
		{"empty command text", "• Ran \n"},
		{"token over 128 characters", "$ " + strings.Repeat("a", 129) + " -a\n"},
		{"token with a shell metacharacter", "$ rsync;rm -rf /\n"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if got := visibleCommandHint(tc.frame); got != "" {
				t.Fatalf("hint = %q, want empty", got)
			}
		})
	}
}

func TestSoh819RealFrameCaptures(t *testing.T) {
	// E4: every real pi/codex frame capture in the repository goes to the
	// helper whole. None of them has a newest command row whose token is a
	// printable program name — the codex rows all start with a NAME=value
	// assignment — so each gives no hint. The repository has no claude frame
	// capture; the "⏺ Bash(" form is covered by the fixtures above.
	for _, tc := range []struct {
		name string
		path string
	}{
		{"codex windowless compacted", filepath.Join("..", "cli", "testdata", "codex-0.164-compacted-windowless.txt")},
		{"codex scrolled before", filepath.Join("..", "cli", "testdata", "codex-0.164-compact-scrolled-before.txt")},
		{"codex scrolled after", filepath.Join("..", "cli", "testdata", "codex-0.164-compact-scrolled-after.txt")},
		{"pi scrolled before", filepath.Join("..", "cli", "testdata", "pi-compact-scrolled-before.txt")},
		{"pi scrolled after", filepath.Join("..", "cli", "testdata", "pi-compact-scrolled-after.txt")},
		{"peer codex history evidence", filepath.Join("..", "peer", "testdata", "evidence-rc11-codex-history.txt")},
		{"peer codex rc12 after evidence", filepath.Join("..", "peer", "testdata", "evidence-rc12-pinar-codex-after.txt")},
	} {
		t.Run(tc.name, func(t *testing.T) {
			raw, err := os.ReadFile(tc.path)
			if err != nil {
				t.Fatal(err)
			}
			if got := visibleCommandHint(string(raw)); got != "" {
				t.Fatalf("hint = %q, want empty for the whole capture", got)
			}
		})
	}
}

func TestSoh819NoCommandRowLeavesTheWarningUnchanged(t *testing.T) {
	// E3: no command row anywhere in the frame gives no hint, and the
	// warning text stays byte-identical to the base wording.
	screen := "Running the task\nwaiting for output\nstill going\n"
	if got := visibleCommandHint(screen); got != "" {
		t.Fatalf("hint = %q, want empty", got)
	}
	fixed := time.Unix(2_000_000_000, 0)
	oldNow := platform.Now
	platform.Now = func() time.Time { return fixed }
	t.Cleanup(func() { platform.Now = oldNow })
	f := newQueuedProbeFixture(t, "working", "5", screen, nil)
	f.env["SOHO_STUCK_WARN_MINUTES"] = "1"
	writeStuckMarker(t, f, screen)
	var stderr strings.Builder
	oldErr := platform.Stderr
	platform.Stderr = &stderr
	t.Cleanup(func() { platform.Stderr = oldErr })
	if got := f.probe(""); got != "working" {
		t.Fatalf("probe state = %q", got)
	}
	out := stderr.String()
	if !strings.Contains(out, "agent 'worker' has shown the same screen (apart from counters) for 1 min while working") {
		t.Fatalf("base warning missing: %q", out)
	}
	if strings.Contains(out, "last visible command") {
		t.Fatalf("unexpected hint in %q", out)
	}
}

func TestSoh819StuckWarningCarriesCommandHint(t *testing.T) {
	// E3 on the stuck-screen site: the warning keeps its byte-identical
	// base text and appends the visible program hint.
	for _, tc := range []struct {
		name   string
		screen string
		want   string
	}{
		{
			name:   "prompt frame",
			screen: "copying data\n\n$ rsync -a /data /backup\n",
			want:   soh819Hint("rsync"),
		},
		{
			name:   "newest invalid row leaves the warning unchanged",
			screen: "$ rsync -a /data /backup\n$ API_KEY=secret tail -f out\n",
			want:   "",
		},
		{
			name:   "no command line leaves the warning unchanged",
			screen: "Running the task\nwaiting for output\n",
			want:   "",
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			fixed := time.Unix(2_000_000_000, 0)
			oldNow := platform.Now
			platform.Now = func() time.Time { return fixed }
			t.Cleanup(func() { platform.Now = oldNow })
			f := newQueuedProbeFixture(t, "working", "5", tc.screen, nil)
			f.env["SOHO_STUCK_WARN_MINUTES"] = "1"
			writeStuckMarker(t, f, tc.screen)
			var stderr strings.Builder
			oldErr := platform.Stderr
			platform.Stderr = &stderr
			t.Cleanup(func() { platform.Stderr = oldErr })
			if got := f.probe(""); got != "working" {
				t.Fatalf("probe state = %q", got)
			}
			out := stderr.String()
			if !strings.Contains(out, "agent 'worker' has shown the same screen (apart from counters) for 1 min while working") {
				t.Fatalf("base warning missing: %q", out)
			}
			if strings.Count(out, "last visible command") != boolCount(tc.want != "") {
				t.Fatalf("command hints = %d, want %d; stderr=%q", strings.Count(out, "last visible command"), boolCount(tc.want != ""), out)
			}
			if tc.want != "" && !strings.Contains(out, tc.want) {
				t.Fatalf("missing %q in stderr=%q", tc.want, out)
			}
			if strings.Contains(out, "/data") || strings.Contains(out, "API_KEY") {
				t.Fatalf("arguments or assignment text leaked in %q", out)
			}
		})
	}
}

func TestSoh819IdleAlertCarriesCommandHint(t *testing.T) {
	// E3 on the idle-alert site: the alert keeps its byte-identical base
	// text (herdr wording) and appends the visible program hint.
	a := &idleAlert{}
	now := time.Unix(1700000000, 0)
	if !a.sampleDue("task", "working", now, 20) {
		t.Fatal("first sample missing")
	}
	screen := "copying data\n• Ran rsync -a /data /backup\n"
	a.observe(screen, "worker", now, 20, "claude")
	var stderr bytes.Buffer
	oldErr, oldFriction := platform.Stderr, frictionLogFile
	platform.Stderr, frictionLogFile = &stderr, ""
	t.Cleanup(func() { platform.Stderr, frictionLogFile = oldErr, oldFriction })
	a.observe(screen, "worker", now.Add(20*time.Minute), 20, "claude")
	out := stderr.String()
	if !strings.Contains(out, "'worker' has been working for 20 min with no new output") {
		t.Fatalf("base alert missing: %q", out)
	}
	if !strings.Contains(out, soh819Hint("rsync")) {
		t.Fatalf("missing command hint in %q", out)
	}
	if strings.Contains(out, "/data") || strings.Contains(out, "/backup") {
		t.Fatalf("arguments leaked in %q", out)
	}
}

func TestSoh819LeadingWhitespaceBeforeTheProgram(t *testing.T) {
	// Third review F1: extra spacing after the row marker still names the
	// program.
	for _, frame := range []string{
		"$   rsync -a /a /b\n",
		"$ \trsync -a /a /b\n",
		"⏺ Bash(  rsync -a /a /b)\n",
		"• Ran   rsync -a /a /b\n",
		"• Running \t rsync -a /a /b\n",
	} {
		if got, want := visibleCommandHint(frame), "; last visible command: rsync (read the terminal for its arguments)"; got != want {
			t.Fatalf("frame %q: hint = %q, want %q", frame, got, want)
		}
	}
}
