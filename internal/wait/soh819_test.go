package wait

// SOH-819 (feedback O18): the stalled-screen and idle alerts name the last
// command line visible in the frame they already sampled. The helper is a
// pure function over the frame string; these tests pin the forms, the
// redaction, the 120-rune bound, the newest-match rule and the two warning
// sites that append the hint.

import (
	"bytes"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/djalmajr/soho/internal/platform"
)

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
	for _, tc := range []struct {
		name  string
		frame string
		want  string
	}{
		{ // F1.1: pi/plain shell prompt line.
			name:  "pi frame names the rsync line",
			frame: "copying data\n\n$ rsync -a \"$SRC/\" /\nWaiting for output\n",
			want:  `; last visible command: rsync -a "$SRC/" /`,
		},
		{ // F1.2: claude tool call line.
			name:  "claude Bash call names the command",
			frame: "⏺ Bash(rsync -a /a /b)\n⎿  Output\n",
			want:  "; last visible command: rsync -a /a /b",
		},
		{ // F1.3: a key assignment in the form text.RedactSecrets covers is redacted.
			// The brief's uppercase literal API_KEY=abc123 is NOT redacted by
			// keyValueRE (internal/text/text.go:14, no (?i)); see report.
			name:  "api key value redacted",
			frame: "$ export api_key=abc123\n",
			want:  "; last visible command: export api_key=[redacted]",
		},
		{ // F1.3: a bearer token value is redacted before printing.
			name:  "bearer value redacted",
			frame: "$ curl -H \"Authorization: Bearer xyz\" https://example.test\n",
			want:  "; last visible command: curl -H \"Authorization: Bearer [redacted]\" https://example.test",
		},
		{ // Hostile screen text: ANSI escapes never reach the warning.
			name:  "ansi escapes stripped",
			frame: "\x1b[32m⏺ Bash(ls -la)\x1b[0m\n",
			want:  "; last visible command: ls -la",
		},
		{ // F1.6: the newest (lowest) command line wins.
			name:  "newest command wins",
			frame: "$ echo first\nnoise\n$ echo second\n",
			want:  "; last visible command: echo second",
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if got := visibleCommandHint(tc.frame); got != tc.want {
				t.Fatalf("hint = %q, want %q", got, tc.want)
			}
		})
	}
}

func TestSoh819CaseInsensitiveRedaction(t *testing.T) {
	// Amendment (option c): a second, case-insensitive pass inside
	// visibleCommandHint covers the common env-assignment forms text.RedactSecrets
	// misses (keyValueRE is case-sensitive) and the --token/--password flag pair.
	for _, tc := range []struct {
		name, frame, want string
	}{
		{
			name:  "uppercase API_KEY",
			frame: "$ run API_KEY=abc123 ./deploy\n",
			want:  "; last visible command: run API_KEY=[redacted] ./deploy",
		},
		{
			name:  "prefixed provider key",
			frame: "$ export ANTHROPIC_API_KEY=sk-x\n",
			want:  "; last visible command: export ANTHROPIC_API_KEY=[redacted]",
		},
		{
			name:  "github token",
			frame: "$ env GITHUB_TOKEN=ghp_x make\n",
			want:  "; last visible command: env GITHUB_TOKEN=[redacted] make",
		},
		{
			name:  "mixed-case password",
			frame: "$ ./db --user root Db_Password=x\n",
			want:  "; last visible command: ./db --user root Db_Password=[redacted]",
		},
		{
			name:  "token flag pair",
			frame: "$ fetch --token abc https://example.test\n",
			want:  "; last visible command: fetch --token [redacted] https://example.test",
		},
		{
			name:  "uppercase password flag pair",
			frame: "$ fetch --PASSWORD abc https://example.test\n",
			want:  "; last visible command: fetch --PASSWORD [redacted] https://example.test",
		},
		{
			name:  "PATH is not a secret name",
			frame: "$ make PATH=/usr/bin build\n",
			want:  "; last visible command: make PATH=/usr/bin build",
		},
		{
			name:  "plain command untouched",
			frame: "$ rsync -a \"$SRC/\" /\n",
			want:  `; last visible command: rsync -a "$SRC/" /`,
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if got := visibleCommandHint(tc.frame); got != tc.want {
				t.Fatalf("hint = %q, want %q", got, tc.want)
			}
		})
	}
}

func TestSoh819VisibleCommandHintCutsTo120Runes(t *testing.T) {
	// F1.4: a 400-rune command is cut to 120 runes plus the ellipsis.
	cmd := strings.Repeat("a", 400)
	got := visibleCommandHint("$ " + cmd + "\n")
	want := "; last visible command: " + strings.Repeat("a", 120) + "…"
	if got != want {
		t.Fatalf("hint = %q (len %d runes), want %q", got, len([]rune(got)), want)
	}
}

func TestSoh819VisibleCommandHintNoMatch(t *testing.T) {
	// F1.5: no command line in the last 8 lines, an empty frame and a
	// command beyond the 8-line bound all give no hint.
	for _, tc := range []struct {
		name  string
		frame string
	}{
		{"no command line", "progress 10%\nworking\nstill working\n"},
		{"empty frame", ""},
		{"command beyond the last 8 lines", "$ rm -rf /\n" + strings.Repeat("filler\n", 8)},
		{"dollar without space is not a prompt", "$rsync -a /a /b\n"},
		{"Bash without a closing paren", "⏺ Bash(rsync -a /a /b\n"},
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
	// base text and appends the visible command hint.
	for _, tc := range []struct {
		name   string
		screen string
		want   string
	}{
		{
			name:   "pi frame",
			screen: "copying data\n\n$ rsync -a /data /backup\n",
			want:   "; last visible command: rsync -a /data /backup",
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
	// text (herdr wording) and appends the visible command hint.
	a := &idleAlert{}
	now := time.Unix(1700000000, 0)
	if !a.sampleDue("task", "working", now, 20) {
		t.Fatal("first sample missing")
	}
	a.observe("copying data\n$ rsync -a /data /backup\n", "worker", now, 20, "claude")
	var stderr bytes.Buffer
	oldErr, oldFriction := platform.Stderr, frictionLogFile
	platform.Stderr, frictionLogFile = &stderr, ""
	t.Cleanup(func() { platform.Stderr, frictionLogFile = oldErr, oldFriction })
	a.observe("copying data\n$ rsync -a /data /backup\n", "worker", now.Add(20*time.Minute), 20, "claude")
	out := stderr.String()
	if !strings.Contains(out, "'worker' has been working for 20 min with no new output") {
		t.Fatalf("base alert missing: %q", out)
	}
	if !strings.Contains(out, "; last visible command: rsync -a /data /backup") {
		t.Fatalf("missing command hint in %q", out)
	}
}
