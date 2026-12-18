package wait

// SOH-819 stage 1 (feedback O18, review correction): the stalled-screen and
// idle alerts name the program of the newest command row visible in the frame
// they already sampled, never its arguments, so no secret can be printed.
// The helper is a pure function over the frame string; these tests pin the
// three row forms, the wrapper/assignment skip, the program whitelist, the
// 8-line bound and the two warning sites that append the hint.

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

func TestSoh819VisibleCommandHintVariants(t *testing.T) {
	// E1: the three recognised row forms, the newest-match rule and ANSI
	// stripping. Only the program is printed, never the arguments.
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
			name:  "claude Bash call names the program",
			frame: "⏺ Bash(rsync -a /a /b)\n⎿  Output\n",
			want:  soh819Hint("rsync"),
		},
		{
			name:  "codex Ran row names the program",
			frame: "thinking\n• Ran git status --short\n  └ (no output)\n",
			want:  soh819Hint("git"),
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
			name:  "leading assignment and wrappers are skipped",
			frame: "$ env API_KEY=abc123 ./deploy --flag\n",
			want:  soh819Hint("deploy"),
		},
		{
			name:  "absolute program path prints its base name",
			frame: "$ /usr/bin/rsync -a /a /b\n",
			want:  soh819Hint("rsync"),
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if got := visibleCommandHint(tc.frame); got != tc.want {
				t.Fatalf("hint = %q, want %q", got, tc.want)
			}
		})
	}
}

func TestSoh819ClassF11ArgumentsAreNeverPrinted(t *testing.T) {
	// F1.1 (was: credential leak through the printed arguments). The whole
	// row's text stays out of the hint: only the whitelisted program token.
	frame := "$ API_KEY=\"abc def\" curl -H \"Authorization: Basic x\" https://u:p@h\n"
	got := visibleCommandHint(frame)
	if want := soh819Hint("curl"); got != want {
		t.Fatalf("hint = %q, want %q", got, want)
	}
	for _, leaked := range []string{"abc", "def", "Basic", "Authorization", "u:p", "API_KEY"} {
		if strings.Contains(got, leaked) {
			t.Fatalf("hint %q leaks %q", got, leaked)
		}
	}
}

func TestSoh819ClassF21RealCodexCaptureNamesGit(t *testing.T) {
	// F2.1: the repository's real Codex capture. The window is the eight
	// lines starting at the "• Ran git status --short" row, so that row is
	// the newest command row inside the helper's bound.
	raw, err := os.ReadFile(filepath.Join("..", "cli", "testdata", "codex-0.164-compacted-windowless.txt"))
	if err != nil {
		t.Fatal(err)
	}
	lines := strings.Split(strings.ReplaceAll(string(raw), "\r\n", "\n"), "\n")
	start := -1
	for i, line := range lines {
		if strings.HasPrefix(strings.TrimSpace(line), commandRanPrefix) && strings.Contains(line, "git status") {
			start = i
			break
		}
	}
	if start < 0 {
		t.Fatal("capture has no '• Ran git status' row")
	}
	end := min(len(lines), start+commandHintScanLines)
	frame := strings.Join(lines[start:end], "\n")
	if got, want := visibleCommandHint(frame), soh819Hint("git"); got != want {
		t.Fatalf("hint = %q, want %q", got, want)
	}
}

func TestSoh819ClassF31QuotedParenthesisKeepsProgram(t *testing.T) {
	// F3.1 (was: the depth counter cut the call at a quoted ")").
	frame := "⏺ Bash(echo \"foo)\")\n"
	if got, want := visibleCommandHint(frame), soh819Hint("echo"); got != want {
		t.Fatalf("hint = %q, want %q", got, want)
	}
	nested := "⏺ Bash(echo \"$(date)\")\n"
	if got, want := visibleCommandHint(nested), soh819Hint("echo"); got != want {
		t.Fatalf("nested hint = %q, want %q", got, want)
	}
}

func TestSoh819ClassF41ControlRuneProgramGivesNoHint(t *testing.T) {
	// F4.1 (was: DEL and C1 runes reached the warning). A program token
	// carrying a control rune is not a printable program name, so no hint.
	for _, tc := range []struct{ name, frame string }{
		{"del in the program token", "$ rs\x7fn -a /a /b\n"},
		{"next line rune in the program token", "$ rs\u0085ync -a /a /b\n"},
		{"del in a bash call", "⏺ Bash(te\x7fst /a)\n"},
		{"del in a codex row", "• Ran gi\x7ft status\n"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if got := visibleCommandHint(tc.frame); got != "" {
				t.Fatalf("hint = %q, want empty", got)
			}
		})
	}
}

func TestSoh819ClassF12WrappersAndAssignmentsAreSkipped(t *testing.T) {
	// F1.2: sudo -E nice -n 19 rsync ... names rsync.
	for _, tc := range []struct{ name, frame, want string }{
		{
			name:  "sudo env nice with level",
			frame: "$ sudo -E nice -n 19 rsync -a \"$SRC/\" /\n",
			want:  soh819Hint("rsync"),
		},
		{
			name:  "time with an option",
			frame: "$ time -p make build\n",
			want:  soh819Hint("make"),
		},
		{
			name:  "command and exec",
			frame: "$ exec command go test ./internal/wait\n",
			want:  soh819Hint("go"),
		},
		{
			name:  "nice without a level",
			frame: "$ nice rsync -a /a /b\n",
			want:  soh819Hint("rsync"),
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if got := visibleCommandHint(tc.frame); got != tc.want {
				t.Fatalf("hint = %q, want %q", got, tc.want)
			}
		})
	}
}

func TestSoh819ClassF13NoCommandRowLeavesTheWarningUnchanged(t *testing.T) {
	// F1.3: no command row in the last 8 lines gives no hint, and the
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

func TestSoh819VisibleCommandHintNoMatch(t *testing.T) {
	// E1 bound: no row in the last 8 lines, an empty frame, a row beyond the
	// bound, a dollar without a space, and an incomplete claude call.
	for _, tc := range []struct {
		name  string
		frame string
	}{
		{"no command line", "progress 10%\nworking\nstill working\n"},
		{"empty frame", ""},
		{"command beyond the last 8 lines", "$ rm -rf /\n" + strings.Repeat("filler\n", 8)},
		{"dollar without space is not a prompt", "$rsync -a /a /b\n"},
		{"Bash without a closing paren", "⏺ Bash(rsync -a /a /b\n"},
		{"empty Bash call", "⏺ Bash()\n"},
		{"program token over 64 characters", "$ " + strings.Repeat("a", 65) + " -a\n"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if got := visibleCommandHint(tc.frame); got != "" {
				t.Fatalf("hint = %q, want empty", got)
			}
		})
	}
}

func TestSoh819StuckWarningCarriesCommandHint(t *testing.T) {
	// E2 on the stuck-screen site: the warning keeps its byte-identical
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
		})
	}
}

func TestSoh819IdleAlertCarriesCommandHint(t *testing.T) {
	// E2 on the idle-alert site: the alert keeps its byte-identical base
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
