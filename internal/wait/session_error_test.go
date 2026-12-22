package wait

// SOH-976: a session that answers the nudge with the same error. The wait
// and status tests run the production commands over the fake hc and herdr; the
// class variants run repeatedSessionError and lastScreenError on screens
// written out by hand.

import (
	"bytes"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/djalmajr/soho/internal/backend"
	"github.com/djalmajr/soho/internal/core"
	"github.com/djalmajr/soho/internal/platform"
	"github.com/djalmajr/soho/internal/testutil/fakecli"
)

const (
	soh976Error = "Error: Function name must be a-z, A-Z, 0-9, or contain underscores and dashes, with a maximum length of 64."
	soh976Cause = "the session answered the nudge with the same error: " + soh976Error
)

func soh976ReadRule(t *testing.T, call int, screen string) fakecli.Rule {
	t.Helper()
	data, err := json.Marshal(map[string]string{"text": screen})
	if err != nil {
		t.Fatal(err)
	}
	return fakecli.Rule{Argv: []string{"read", "worker", "--lines", "40", "--json"}, Call: call, Stdout: string(data)}
}

// soh976Fixture is a stopped worker whose recent screen is before until the
// first push went out (the settlement reads it twice: the provider scan and
// the push evaluation) and after from then on.
func soh976Fixture(t *testing.T, before string, after func(report string) string) *hcWakeFixture {
	t.Helper()
	f := newNudgeFixture(t)
	f.installNudgeHc(t,
		fakecli.Rule{Argv: []string{"get", "worker", "--json"}, Stdout: hcWakeIdle7},
		soh976ReadRule(t, 1, before),
		soh976ReadRule(t, 2, before),
		soh976ReadRule(t, 0, after(f.report)),
		nudgeSendRule(),
	)
	return f
}

// soh976Screen is the screen of a pushed worker: what was there, the push in
// a TUI's message box, and what came back.
func soh976Screen(before, reply string) func(string) string {
	return func(report string) string {
		return before + "\n\n┃\n┃  " + nudgeMessage(report) + "\n┃\n\n" + reply + "\n"
	}
}

func soh976Line(t *testing.T, out, status string) map[string]any {
	t.Helper()
	for _, line := range strings.Split(out, "\n") {
		var m map[string]any
		if json.Unmarshal([]byte(line), &m) == nil && m["status"] == status {
			return m
		}
	}
	t.Fatalf("no %s line in %q", status, out)
	return nil
}

func soh976FrictionLine(t *testing.T, friction, want string) string {
	t.Helper()
	for _, line := range strings.Split(friction, "\n") {
		if strings.Contains(line, want) {
			return line
		}
	}
	t.Fatalf("friction log lacks %q: %q", want, friction)
	return ""
}

func TestSoh976RepeatedErrorEndsAfterOneNudge(t *testing.T) {
	for _, max := range []string{"2", "1"} {
		t.Run("nudge_max="+max, func(t *testing.T) {
			f := soh976Fixture(t, soh976Error, soh976Screen(soh976Error, soh976Error))
			f.env["SOHO_NUDGE_MAX"] = max
			code, out, stderr := f.runWait(t, true, 0)
			if code != 14 {
				t.Fatalf("code=%d out=%q stderr=%q, want exit 14", code, out, stderr)
			}
			if sends := nudgeSends(t, f); len(sends) != 1 {
				t.Fatalf("sends=%d, want one push only", len(sends))
			}
			line := soh976Line(t, out, "provider-error")
			want := map[string]any{
				"agent": "worker", "report": f.report, "kind": "claude", "cause": soh976Cause,
				"session_unusable": true, "nudges": float64(1), "next": "soho reopen worker --redispatch",
			}
			for key, value := range want {
				if line[key] != value {
					t.Fatalf("line[%q]=%#v, want %#v: %q", key, line[key], value, out)
				}
			}
			if strings.Contains(out, "settled-no-report") || strings.Contains(out, "stalled after") {
				t.Fatalf("out=%q, want no settlement of today's path", out)
			}
			friction := nudgeFriction(t, f)
			nudged := soh976FrictionLine(t, friction, "nudged worker (1/"+max+")")
			if !strings.HasSuffix(nudged, "no report at "+f.report+"; last error on screen: "+soh976Error) {
				t.Fatalf("nudged warning %q does not name the error", nudged)
			}
			warned := soh976FrictionLine(t, friction, "provider error: agent 'worker'")
			if !strings.HasSuffix(warned, soh976Cause+"; run: soho reopen worker --redispatch") {
				t.Fatalf("provider warning %q lacks the cause and the command", warned)
			}
		})
	}
}

// The state needs an accepted push of this task: a screen that already shows
// the shape (a push typed by a person, a lost counter) is pushed first.
func TestSoh976NoStateBeforeAnAcceptedPush(t *testing.T) {
	f := newNudgeFixture(t)
	f.installNudgeHc(t,
		fakecli.Rule{Argv: []string{"get", "worker", "--json"}, Stdout: hcWakeIdle7},
		soh976ReadRule(t, 0, soh976Screen(soh976Error, soh976Error)(f.report)),
		nudgeSendRule(),
	)
	code, out, stderr := f.runWait(t, true, 0)
	if code != 14 || soh976Line(t, out, "provider-error")["nudges"] != float64(1) {
		t.Fatalf("code=%d out=%q stderr=%q, want the state after one push", code, out, stderr)
	}
	if sends := nudgeSends(t, f); len(sends) != 1 {
		t.Fatalf("sends=%d, want the one push before the state", len(sends))
	}
}

func TestSoh976ObserveWaitSharesTheState(t *testing.T) {
	f := soh976Fixture(t, soh976Error, soh976Screen(soh976Error, soh976Error))
	var out, stderr bytes.Buffer
	oldNow, oldOut, oldErr, oldFriction := platform.Now, platform.Stdout, platform.Stderr, frictionLogFile
	platform.Stdout, platform.Stderr = &out, &stderr
	SetFrictionLogFile(filepath.Join(f.base, "friction.log"))
	platform.Now = func() time.Time {
		return time.Unix(1700000000, 0).Add(time.Duration(f.getPolls(t)) * time.Minute)
	}
	t.Cleanup(func() {
		platform.Now, platform.Stdout, platform.Stderr = oldNow, oldOut, oldErr
		SetFrictionLogFile(oldFriction)
	})
	code := CmdWait([]string{"worker", "--observe", "--timeout", "6000000"}, f.ctx, f.env, f.base)
	if code != 14 || soh976Line(t, out.String(), "provider-error")["session_unusable"] != true {
		t.Fatalf("code=%d out=%q stderr=%q, want the observer to report the unusable session", code, out.String(), stderr.String())
	}
	if sends := nudgeSends(t, f); len(sends) != 1 {
		t.Fatalf("sends=%d, want one push", len(sends))
	}
}

func TestSoh976OtherScreensKeepTodaysNudgePath(t *testing.T) {
	const other = "Error: the context window is full."
	quoted := "```\n" + soh976Error + "\n```"
	for _, tc := range []struct {
		name   string
		before string
		screen func(report string) string
	}{
		{"E2 normal output after the push", soh976Error, soh976Screen(soh976Error, "I will continue from the checklist.")},
		{"E3 output between the push and the error", soh976Error, soh976Screen(soh976Error, "I ran the tests.\n\n"+soh976Error)},
		{"E4 another error after the push", soh976Error, soh976Screen(soh976Error, other)},
		{"E5 quoted error above other content", "done", soh976Screen(quoted+"\nThat is the text of the brief.", soh976Error)},
		{"E5 code block as the last content", quoted, soh976Screen(quoted, soh976Error)},
		{"E5 old error higher on the screen", "done", soh976Screen(soh976Error+"\n\nI fixed that and ran the tests.", soh976Error)},
		{"E5 push quoted by the assistant", soh976Error, func(report string) string {
			return soh976Error + "\n\nI was told: " + nudgeMessage(report) + "\n\n" + soh976Error + "\n"
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := soh976Fixture(t, tc.before, tc.screen)
			code, out, stderr := f.runWait(t, true, 0)
			if code != 6 {
				t.Fatalf("code=%d out=%q stderr=%q, want today's exit 6", code, out, stderr)
			}
			line := soh976Line(t, out, "settled-no-report")
			if line["cause"] != "stalled after 2 nudges" || line["session_unusable"] != nil {
				t.Fatalf("out=%q, want today's stalled line", out)
			}
			if sends := nudgeSends(t, f); len(sends) != 2 {
				t.Fatalf("sends=%d, want both pushes of the budget", len(sends))
			}
		})
	}
}

func TestSoh976ProviderRefusalKeepsItsResult(t *testing.T) {
	const refused = "Error: This content can't be shown"
	f := soh976Fixture(t, refused, soh976Screen(refused, refused))
	code, out, stderr := f.runWait(t, true, 0)
	line := soh976Line(t, out, "settled-no-report")
	if code != 6 || line["refused"] != true || line["session_unusable"] != nil {
		t.Fatalf("code=%d out=%q stderr=%q, want today's refusal settlement", code, out, stderr)
	}
}

func TestSoh976ReportPublishedDuringTheReadWins(t *testing.T) {
	f := newNudgeFixture(t)
	after := soh976ReadRule(t, 4, soh976Screen(soh976Error, soh976Error)(f.report))
	after.WaitFile = f.report
	f.installNudgeHc(t,
		fakecli.Rule{Argv: []string{"get", "worker", "--json"}, Stdout: hcWakeIdle7},
		soh976ReadRule(t, 1, soh976Error),
		soh976ReadRule(t, 2, soh976Error),
		soh976ReadRule(t, 3, soh976Error),
		after,
		soh976ReadRule(t, 0, soh976Error),
		nudgeSendRule(),
	)
	written := make(chan struct{})
	go func() {
		defer close(written)
		deadline := time.Now().Add(10 * time.Second)
		for time.Now().Before(deadline) {
			calls, err := fakecli.ReadCalls(filepath.Join(f.bin, "hc.calls.jsonl"))
			reads := 0
			for _, c := range calls {
				if err == nil && equalArgv(c.Argv, after.Argv) {
					reads++
				}
			}
			if reads >= 4 {
				if err := os.MkdirAll(filepath.Dir(f.report), 0o700); err != nil {
					t.Error(err)
				}
				if err := os.WriteFile(f.report, []byte("Done: the work is done.\n"), 0o600); err != nil {
					t.Error(err)
				}
				return
			}
			time.Sleep(5 * time.Millisecond)
		}
		t.Error("the report writer never saw the read after the push")
	}()
	code, out, stderr := f.runWait(t, true, 0)
	<-written
	if code != 0 || strings.Contains(out, "provider-error") {
		t.Fatalf("code=%d out=%q stderr=%q, want the done report to win", code, out, stderr)
	}
	soh976Line(t, out, "done")
}

// A wait that holds the nudge lock decides; the other one keeps watching.
func TestSoh976DecisionRunsUnderTheNudgeLock(t *testing.T) {
	f := newNudgeFixture(t)
	f.installNudgeHc(t,
		soh976ReadRule(t, 0, soh976Screen(soh976Error, soh976Error)(f.report)),
		nudgeSendRule(),
	)
	task := idleTask(f.sd, "worker", f.report)
	nudgeWrite(f.sd, "worker", task, 1, false, 1699999999)
	svc := backend.New(f.env)
	unlock, err := core.TryLockPath(filepath.Join(f.sd, "wait", "worker.nudges.lock"))
	if err != nil {
		t.Fatal(err)
	}
	push, _, hold, dead := nudgeAtSettlement(f.sd, "worker", f.report, task, f.ctx, f.env, svc, time.Now().Add(time.Minute))
	unlock()
	if push || !hold || dead != nil {
		t.Fatalf("with the lock held: push=%v hold=%v dead=%v, want to keep watching", push, hold, dead)
	}
	push, _, hold, dead = nudgeAtSettlement(f.sd, "worker", f.report, task, f.ctx, f.env, svc, time.Now().Add(time.Minute))
	if push || hold || dead == nil || dead.nudges != 1 || dead.cause != soh976Cause {
		t.Fatalf("with the lock free: push=%v hold=%v dead=%+v, want the unusable session", push, hold, dead)
	}
	if sends := nudgeSends(t, f); len(sends) != 0 {
		t.Fatalf("sends=%d, want none", len(sends))
	}
}

func TestSoh976WarningWithoutAnErrorLineIsUnchanged(t *testing.T) {
	for _, screen := range []string{"command output", "Errors: 0", "error handling is done", soh976Error + "\n\nI fixed it."} {
		f := soh976Fixture(t, screen, func(string) string { return screen })
		f.env["SOHO_NUDGE_MAX"] = "1"
		code, out, stderr := f.runWait(t, true, 0)
		if code != 6 {
			t.Fatalf("screen %q: code=%d out=%q stderr=%q", screen, code, out, stderr)
		}
		line := soh976FrictionLine(t, nudgeFriction(t, f), "nudged worker (1/1)")
		if !strings.HasSuffix(line, "nudged worker (1/1): no report at "+f.report) {
			t.Fatalf("screen %q: nudged warning changed: %q", screen, line)
		}
	}
}

func TestSoh976SecretsAreRedacted(t *testing.T) {
	for name, tc := range map[string]struct{ screen, shown string }{
		"one line":       {"Error: bad key sk-abcdefghijklmnop for the account", "Error: bad key [redacted] for the account"},
		"cut by a wrap":  {"Error: bad key sk-abc\ndefghijklmnop for the account", "Error: [redacted]"},
		"wrapped bearer": {"API Error 400 Bearer\nabcdefghijklmnop", "API Error  [redacted]"},
	} {
		t.Run(name, func(t *testing.T) {
			f := soh976Fixture(t, tc.screen, soh976Screen(tc.screen, tc.screen))
			code, out, stderr := f.runWait(t, true, 0)
			if code != 14 {
				t.Fatalf("code=%d out=%q stderr=%q", code, out, stderr)
			}
			friction := nudgeFriction(t, f)
			// The cause makes one space of a run of spaces.
			shown := strings.Join(strings.Fields(tc.shown), " ")
			if got := soh976Line(t, out, "provider-error")["cause"]; got != "the session answered the nudge with the same error: "+shown {
				t.Fatalf("cause=%q, want the redacted %q", got, shown)
			}
			nudged := soh976FrictionLine(t, friction, "nudged worker (1/2)")
			if !strings.HasSuffix(nudged, "; last error on screen: "+shown) {
				t.Fatalf("nudged warning %q, want the redacted %q", nudged, shown)
			}
			for _, part := range []string{out, friction, stderr} {
				if strings.Contains(part, "defghij") {
					t.Fatalf("the secret leaked: %q", part)
				}
			}
		})
	}
}

func soh976Status(t *testing.T, kind, screen string) (int, string, string) {
	t.Helper()
	f := newStatusViewFixture(t, "worker\tp1\t"+kind+"\timplementer\tanthropic\t\t\t\tmodel-x\t\t\t\n", []fakecli.Rule{
		{Argv: []string{"agent", "get", "worker"}, Stdout: `{"result":{"agent":{"agent_status":"idle"}}}`},
		{Argv: []string{"agent", "list"}, Stdout: `{"result":{"agents":[]}}`},
		{Argv: []string{"agent", "read", "worker", "--source", "visible", "--lines", "20"}, Stdout: screen},
		{Argv: []string{"agent", "read", "worker", "--source", "recent-unwrapped", "--lines", "40"}, Stdout: screen},
	})
	return f.runStatus(t, []string{"worker"})
}

func TestSoh976StatusViewNamesTheLastError(t *testing.T) {
	const claude = "⎿  API Error 400 bad request\n\n──────────────\n❯ \n──────────────\n  ? for shortcuts\n"
	const labeled = "⎿  API Error 400 bad request\n\n──── review ────\n❯ \n──────────────\n  ? for shortcuts\n"
	const codex = "Error: stream closed\n\n› Ask anything\n\n  100% context left\n"
	const pi = "Error: 400 bad request\n\n──────────────\n\n──────────────\n~/project (main)\n"
	for _, tc := range []struct{ name, kind, screen, column string }{
		{"error line", "opencode", soh976Error + "\n", "last error on screen: " + soh976Error + "\t"},
		{"claude composer", "claude", claude, "last error on screen: API Error 400 bad request\t"},
		{"claude labeled border", "claude", labeled, "last error on screen: API Error 400 bad request\t"},
		{"codex composer", "codex", codex, "last error on screen: Error: stream closed\t"},
		{"pi composer", "pi", pi, "last error on screen: Error: 400 bad request\t"},
		{"secret", "opencode", "Error: bad token=abcdef\n", "last error on screen: Error: bad token=[redacted]\t"},
		{"no error line", "claude", "All done.\n", ""},
		{"error followed by output", "opencode", soh976Error + "\n\nI fixed it.\n", ""},
		{"error inside a closed fence", "opencode", "Tool output:\n```\n" + soh976Error + "\n```\n", ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			code, out, stderr := soh976Status(t, tc.kind, tc.screen)
			want := "worker\tno-report-yet\t\t" + tc.column + "-\t-\n"
			if code != 0 || out != want {
				t.Fatalf("code=%d out=%q stderr=%q, want %q", code, out, stderr, want)
			}
		})
	}
}

func TestSoh976NudgeTextVariants(t *testing.T) {
	const report = "/var/state/soho/reports/soh976-impl-20261222T105620.md"
	message := nudgeMessage(report)
	// wrap cuts the message every width bytes, inside words too, and puts the
	// gutter before each piece.
	wrap := func(gutter string, width int) string {
		var lines []string
		for rest := message; rest != ""; {
			n := min(width, len(rest))
			lines = append(lines, gutter+strings.TrimSpace(rest[:n]))
			rest = rest[n:]
		}
		return strings.Join(lines, "\n")
	}
	words := strings.ReplaceAll(message, " ", "\n┃  ")
	screen := func(echo string) string { return soh976Error + "\n\n" + echo + "\n\n" + soh976Error + "\n" }
	cases := map[string]string{
		"one line":     screen(message),
		"at each word": screen("┃  " + words),
		"inside words": screen(wrap("  ", 17)),
		"gutter box":   screen(wrap("┃  ", 40)),
		"gutter line":  screen(wrap("│ ", 40)),
		"gutter quote": screen(wrap("> ", 40)),
		"gutter codex": screen("› " + message),
		"right border": screen("│ " + message + " │"),
		"twice":        soh976Error + "\n\n" + message + "\n\n" + screen(message),
		"glyph boxes":  "╭──────╮\n│ " + soh976Error + " │\n╰──────╯\n┃\n┃  " + message + "\n┃\n" + soh976Error + "\n╹▀▀▀▀\n",
	}
	for name, value := range cases {
		if got, ok := repeatedSessionError(value, message); !ok || got != soh976Error {
			t.Errorf("%s: got (%q, %v), want the repeated error: %q", name, got, ok, value)
		}
	}
	pieces := strings.Split(wrap("┃  ", 40), "\n")
	scrolled := strings.Join(pieces[1:], "\n") + "\n\n" + soh976Error + "\n"
	for name, value := range map[string]string{
		"partly scrolled off": scrolled,
		"never sent":          soh976Error + "\n\n" + soh976Error + "\n",
		"text after it":       screen(message + " (quoted)"),
		"another report path": screen(nudgeMessage("/var/other.md")),
		"nothing after it":    soh976Error + "\n\n" + message + "\n",
		"nothing before it":   message + "\n\n" + soh976Error + "\n",
	} {
		if got, ok := repeatedSessionError(value, message); ok {
			t.Errorf("%s: got the repeated error %q: %q", name, got, value)
		}
	}
}

func TestSoh976ErrorLineVariants(t *testing.T) {
	message := nudgeMessage("/var/r.md")
	around := func(before, after string) string { return before + "\n\n┃  " + message + "\n\n" + after + "\n" }
	for name, tc := range map[string]struct{ before, after, want string }{
		"Error":            {"Error: boom", "Error: boom", "Error: boom"},
		"lower case":       {"error: boom", "error: boom", "error: boom"},
		"API Error":        {"API Error 400 boom", "API Error 400 boom", "API Error 400 boom"},
		"API Error colon":  {"api error: boom", "api error: boom", "api error: boom"},
		"status glyph":     {"  ⎿  API Error 400 boom", "  ⎿  API Error 400 boom", "API Error 400 boom"},
		"quote gutter":     {"> Error: boom", "> Error: boom", "Error: boom"},
		"two lines":        {"Error: the function name\nis not valid", "Error: the function\nname is not valid", "Error: the function name is not valid"},
		"code after":       {"Error: boom\n(code -32600)", "Error: boom\n(code -32600)", "Error: boom (code -32600)"},
		"white space":      {"Error:  two   words", "Error: two words", "Error: two words"},
		"control runes":    {"Error: \x1bboom\x07", "Error: boom", "Error: boom"},
		"text above error": {"Running the tool.\nError: boom", "Error: boom", "Error: boom"},
	} {
		if got, ok := repeatedSessionError(around(tc.before, tc.after), message); !ok || got != tc.want {
			t.Errorf("%s: got (%q, %v), want %q", name, got, ok, tc.want)
		}
	}
	long := "Error: a\nb\nc\nd\ne\nf\ng"
	for name, tc := range map[string]struct{ before, after string }{
		"Errors count":       {"Errors: 0", "Errors: 0"},
		"prose":              {"error handling", "error handling"},
		"API Errors":         {"API Errors are handled", "API Errors are handled"},
		"mid sentence":       {"I saw Error: boom", "I saw Error: boom"},
		"inside a fence":     {"```\nError: boom\n```", "Error: boom"},
		"fenced reply":       {"Error: boom", "```\nError: boom\n```"},
		"other tail":         {"Error: boom at line 1", "Error: boom at line 2"},
		"longer tail":        {"Error: boom", "Error: boom again"},
		"tail on a new line": {"Error: boom", "Error: boom\nbut it was retried"},
		"too long for one":   {long, long},
		"only boxes":         {"──────", "──────"},
	} {
		if got, ok := repeatedSessionError(around(tc.before, tc.after), message); ok {
			t.Errorf("%s: got the repeated error %q", name, got)
		}
	}
}

// The capture is a real opencode screen on native Core, with a provider that
// answers every message with one error: rows 1-10 are the first turn, 11-14
// the push in its box, 16 the second error, 18 its turn line, 114-118 the
// composer and 119 the status row.
const soh976CaptureReport = "/repo/.soho/reports/x-20261222T000000.md"

func soh976Capture(t *testing.T) []string {
	t.Helper()
	data, err := os.ReadFile(filepath.Join("testdata", "soh976-opencode-screen.txt"))
	if err != nil {
		t.Fatal(err)
	}
	rows := strings.Split(strings.ReplaceAll(string(data), "\r\n", "\n"), "\n")
	if len(rows) < 119 || !strings.Contains(rows[11], soh976CaptureReport) || !strings.Contains(rows[15], soh976Error) || !strings.Contains(rows[113], "┃") {
		t.Fatalf("the capture does not have the described rows: %d rows", len(rows))
	}
	return rows
}

// soh976Row returns a copy of rows with row number n (from 1) replaced by the
// given rows.
func soh976Row(rows []string, n int, with ...string) []string {
	out := append([]string(nil), rows[:n-1]...)
	out = append(out, with...)
	return append(out, rows[n:]...)
}

// soh976UpperHalf is the capture before the push, with the composer.
func soh976UpperHalf(rows []string) string {
	return strings.Join(append(append([]string(nil), rows[:10]...), rows[18:]...), "\n")
}

func soh976OpenCodeRun(t *testing.T, after []string) (*hcWakeFixture, int, string, string) {
	t.Helper()
	rows := soh976Capture(t)
	f := soh976Fixture(t, soh976UpperHalf(rows), func(report string) string {
		return strings.ReplaceAll(strings.Join(after, "\n"), soh976CaptureReport, report)
	})
	if err := os.WriteFile(filepath.Join(f.sd, "agents.tsv"), []byte("worker\tp0a\topencode\timplementer\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	code, out, stderr := f.runWait(t, true, 0)
	return f, code, out, stderr
}

func TestSoh976OpenCodeCaptureEndsAfterOneNudge(t *testing.T) {
	rows := soh976Capture(t)
	f, code, out, stderr := soh976OpenCodeRun(t, rows)
	if code != 14 {
		t.Fatalf("code=%d out=%q stderr=%q, want exit 14", code, out, stderr)
	}
	line := soh976Line(t, out, "provider-error")
	if line["session_unusable"] != true || line["nudges"] != float64(1) || line["kind"] != "opencode" || line["cause"] != soh976Cause || line["next"] != "soho reopen worker --redispatch" {
		t.Fatalf("out=%q, want the unusable session", out)
	}
	if sends := nudgeSends(t, f); len(sends) != 1 {
		t.Fatalf("sends=%d, want one push", len(sends))
	}
	nudged := soh976FrictionLine(t, nudgeFriction(t, f), "nudged worker (1/2)")
	if !strings.HasSuffix(nudged, "; last error on screen: "+soh976Error) {
		t.Fatalf("first nudge warning %q does not name the error of the upper half", nudged)
	}
}

func TestSoh976StatusViewNamesTheErrorOfTheOpenCodeCapture(t *testing.T) {
	code, out, stderr := soh976Status(t, "opencode", soh976UpperHalf(soh976Capture(t)))
	want := "worker\tno-report-yet\t\tlast error on screen: " + soh976Error + "\t-\t-\n"
	if code != 0 || out != want {
		t.Fatalf("code=%d out=%q stderr=%q, want %q", code, out, stderr, want)
	}
}

func TestSoh976OpenCodeCaptureVariantsKeepTodaysNudgePath(t *testing.T) {
	const prose = "     I fixed the name and went on with the task."
	rows := soh976Capture(t)
	draft := soh976UpperHalf(rows)
	for name, after := range map[string][]string{
		"E3 text before the turn line": soh976Row(rows, 17, "", prose, ""),
		"E3 text after the turn line":  soh976Row(rows, 19, "", prose),
		"E3 text under the error":      soh976Row(rows, 17, prose, ""),
		"E4 another error":             soh976Row(rows, 16, "     Error: the context window is full."),
		"E4 a tool line":               soh976Row(rows, 15, "", "     → Read report.md", ""),
		"push unsent in the composer":  strings.Split(strings.Replace(draft, "  ┃  Build auto", "  ┃  "+nudgeMessage(soh976CaptureReport)+"\n  ┃  Build auto", 1), "\n"),
	} {
		t.Run(name, func(t *testing.T) {
			f, code, out, stderr := soh976OpenCodeRun(t, after)
			if code != 6 {
				t.Fatalf("code=%d out=%q stderr=%q, want today's exit 6", code, out, stderr)
			}
			line := soh976Line(t, out, "settled-no-report")
			if line["cause"] != "stalled after 2 nudges" || line["session_unusable"] != nil {
				t.Fatalf("out=%q, want today's stalled line", out)
			}
			if sends := nudgeSends(t, f); len(sends) != 2 {
				t.Fatalf("sends=%d, want both pushes", len(sends))
			}
		})
	}
}

// The composer of the other kinds stands under the second error too, and the
// push path still ends the session.
func TestSoh976OtherKindsEndUnderTheirComposer(t *testing.T) {
	for kind, composer := range map[string]string{
		"claude": "──────────────\n❯ \n──────────────\n  ? for shortcuts",
		"codex":  "› Ask anything\n\n  100% context left",
		"pi":     "──────────────\n\n──────────────\n~/project (main)",
	} {
		t.Run(kind, func(t *testing.T) {
			f := soh976Fixture(t, soh976Error+"\n\n"+composer+"\n", soh976Screen(soh976Error, soh976Error+"\n\n"+composer))
			if err := os.WriteFile(filepath.Join(f.sd, "agents.tsv"), []byte("worker\tp0a\t"+kind+"\timplementer\n"), 0o600); err != nil {
				t.Fatal(err)
			}
			code, out, stderr := f.runWait(t, true, 0)
			if code != 14 {
				t.Fatalf("code=%d out=%q stderr=%q, want exit 14", code, out, stderr)
			}
			if line := soh976Line(t, out, "provider-error"); line["session_unusable"] != true || line["kind"] != kind {
				t.Fatalf("out=%q, want the unusable session", out)
			}
		})
	}
}

// The capture as it was taken, through the same two steps nudge.go runs.
func TestSoh976CaptureAsTaken(t *testing.T) {
	rows := soh976Capture(t)
	message := nudgeMessage(soh976CaptureReport)
	match := func(rows []string) (string, bool) {
		return repeatedSessionError(composerless(strings.Join(rows, "\n"), "opencode"), message)
	}
	if got, ok := match(rows); !ok || got != soh976Error {
		t.Fatalf("got (%q, %v), want the repeated error", got, ok)
	}
	// Header text at the right end of a row of the push, of an error or of a
	// turn line: the match is missed, never made up.
	const header = "                              645Z"
	for _, n := range []int{7, 9, 12, 13, 16, 18} {
		if got, ok := match(soh976Row(rows, n, rows[n-1]+header)); ok {
			t.Errorf("header text on row %d: got the repeated error %q", n, got)
		}
	}
}

func TestSoh976WrapperVariants(t *testing.T) {
	const report = "/var/state/soho/reports/x.md"
	message := nudgeMessage(report)
	screen := func(echo string) string { return soh976Error + "\n\n" + echo + "\n\n" + soh976Error + "\n" }
	box := func(rows ...string) string { return "  ┃  " + strings.Join(rows, "\n  ┃  ") }
	head, tail := message[:60], message[60:]
	for name, echo := range map[string]string{
		"bare":                    box(message),
		"wrapped":                 box(`<hc from="t1abc">` + message + `</hc>`),
		"wrapped with a name":     box(`<hc from="t1abc the orchestrator > 2">` + message + `</hc>`),
		"several rows":            box(`<hc from="t1abc">`+head, tail+`</hc>`),
		"wrap inside the opening": box("<hc fr", `om="t1abc">`+head, tail+"</hc>"),
		"wrap after hc":           box("<hc", `from="t1abc">`+message+"</hc>"),
		"wrap before its end":     box(`<hc from="t1abc"`, ">"+message+"</hc>"),
		"wrap inside the closing": box(`<hc from="t1abc">`+message+"</hc", ">"),
		"side borders":            "│ <hc from=\"t1abc\">" + head + " │\n│ " + tail + "</hc> │",
		// An opening the assistant printed and never closed is not a wrapper
		// around the push.
		"a stray opening before": box(`printf '<hc from="x">'`) + "\n\n" + soh976Error + "\n\n" + box(`<hc from="t1abc">`+message+`</hc>`),
	} {
		if got, ok := repeatedSessionError(screen(echo), message); !ok || got != soh976Error {
			t.Errorf("%s: got (%q, %v), want the repeated error", name, got, ok)
		}
	}
	for name, echo := range map[string]string{
		"wrapped twice":              box(`<hc from="a"><hc from="b">` + message + `</hc></hc>`),
		"wrapped twice on rows":      box(`<hc from="a">`, `<hc from="b">`+message+`</hc>`, `</hc>`),
		"quoted in a longer message": box(`<hc from="a">your worker got:`, message, `answer it</hc>`),
		"quoted wrapper in a longer": box(`<hc from="a">your worker got:`, `<hc from="b">`+message+`</hc>`, `answer it</hc>`),
		"quoted over blank rows":     box(`<hc from="a">your worker got:`) + "\n  ┃\n" + box(message) + "\n  ┃\n" + box(`answer it</hc>`),
		"opening scrolled off":       box(message, `answer it</hc>`),
		"text inside the wrapper":    box(`<hc from="a">note: ` + message + `</hc>`),
		"text before the closing":    box(`<hc from="a">` + message + ` ok?</hc>`),
		"no closing":                 box(`<hc from="a">` + message),
		"closing alone":              box(message + `</hc>`),
		"two attributes":             box(`<hc from="a" to="b">` + message + `</hc>`),
		"another tag":                box(`<peer from="a">` + message + `</peer>`),
		"half a row empty":           box(`<hc from="a">`+head) + "\n\n" + box(tail+`</hc>`),
	} {
		if got, ok := repeatedSessionError(screen(echo), message); ok {
			t.Errorf("%s: got the repeated error %q", name, got)
		}
	}
}

// A longer message that carries both errors around the quoted push: only what
// follows the second error tells it apart from the session's own screen.
func TestSoh976QuotedSessionInsideAMessage(t *testing.T) {
	message := nudgeMessage("/var/r.md")
	opening := "  ┃  <hc from=\"a\">your worker shows:\n  ┃\n\n" + soh976Error + "\n\n  ┃  " + message + "\n\n" + soh976Error
	for name, screen := range map[string]string{
		"closing on the error row": opening + "</hc>\n",
		"closing on its own row":   opening + "\n\n  ┃  </hc>\n",
		"closing under the error":  opening + "\n  ┃  </hc>\n",
		"words after the error":    opening + "\n\n  ┃  what now?</hc>\n",
	} {
		if got, ok := repeatedSessionError(screen, message); ok {
			t.Errorf("%s: got the repeated error %q", name, got)
		}
	}
}

func TestSoh976TurnLineVariants(t *testing.T) {
	message := nudgeMessage("/var/r.md")
	// each turn of the screen ends with what closes after its error.
	screen := func(first, second string) string {
		return "Error: boom\n" + first + "\n┃  " + message + "\n\nError: boom\n" + second + "\n"
	}
	for name, closing := range map[string]string{
		"absent":           "",
		"separator ms":     "\n     ▣  Build · M · 154ms\n",
		"separator s":      "\n▣ Plan · M · 2.1s\n",
		"for minutes":      "\n✻ Cooked for 7m 37s\n",
		"hours":            "\nworked for 1h 2m\n",
		"under the error":  "Build · M · 154ms\n",
		"separator, hours": "\n· 1h 2m 3s\n",
	} {
		if got, ok := repeatedSessionError(screen(closing, closing), message); !ok || got != "Error: boom" {
			t.Errorf("%s: got (%q, %v), want the repeated error", name, got, ok)
		}
	}
	turn := "\nBuild · M · 154ms\n"
	for name, closing := range map[string]string{
		"two turn lines":          turn + turn,
		"two under the error":     "Build · M · 154ms\nBuild · M · 9ms\n",
		"prose with a duration":   "\nThe tests took 5s\n",
		"prose with in":           "\nDone in 2.1s\n",
		"for inside a word":       "\nwait-for 5s\n",
		"duration not at the end": "\nBuild · M · 154ms ok\n",
		"no unit":                 "\nBuild · M · 154\n",
	} {
		if got, ok := repeatedSessionError(screen(closing, ""), message); ok {
			t.Errorf("%s before the push: got the repeated error %q", name, got)
		}
		if got, ok := repeatedSessionError(screen("", closing), message); ok {
			t.Errorf("%s after the second error: got the repeated error %q", name, got)
		}
	}
	// An error line that ends with a duration is the error, not a turn line.
	const slow = "Error: gave up for 30s"
	if got, ok := repeatedSessionError(slow+"\n\n"+message+"\n\n"+slow+"\n", message); !ok || got != slow {
		t.Errorf("error with a duration: got (%q, %v)", got, ok)
	}
}

func TestSoh976ComposerVariants(t *testing.T) {
	const want = "Error: boom"
	const turn = "Error: boom\n\n     Build · M · 154ms\n\n\n"
	composer := func(rows ...string) string {
		return "  ┃\n  ┃  " + strings.Join(rows, "\n  ┃  ") + "\n  ┃\n  ╹▀▀▀▀▀▀▀▀\n"
	}
	for name, tc := range map[string]struct{ kind, screen string }{
		"one row":          {"opencode", turn + composer("Build auto · M fake") + "  /repo:main   ctrl+p commands\n"},
		"typed rows":       {"opencode", turn + composer("please try", "the other tool", "Build auto · M fake") + "  status\n"},
		"no status row":    {"opencode", turn + composer("Build auto · M fake")},
		"absent":           {"opencode", turn},
		"claude turn line": {"claude", "⎿  Error: boom\n\n✻ Cooked for 7m 37s\n\n──────\n❯ \n──────\n  ? for shortcuts\n"},
	} {
		if got := lastScreenError(tc.screen, tc.kind); got != want {
			t.Errorf("%s: got %q, want %q", name, got, want)
		}
	}
	for name, tc := range map[string]struct{ kind, screen string }{
		"two status rows":       {"opencode", turn + composer("x") + "  status\n  more\n"},
		"border without rows":   {"opencode", turn + "  ╹▀▀▀▀▀▀▀▀\n  status\n"},
		"rows without border":   {"opencode", turn + "  ┃  Build auto · M fake\n  status\n"},
		"text after the border": {"opencode", turn + composer("x") + "  status\n  I went on.\n"},
		"another kind":          {"pi", turn + composer("x") + "  status\n"},
	} {
		if got := lastScreenError(tc.screen, tc.kind); got != "" {
			t.Errorf("%s: got %q, want no error", name, got)
		}
	}
}

// soh976Recovery runs a wait where the push gets the error back and the second
// push is followed by the report: the condition passed.
func soh976Recovery(t *testing.T, reply string) (*hcWakeFixture, int, string, string) {
	t.Helper()
	f := newNudgeFixture(t)
	second := nudgeSendRule()
	second.Call, second.WaitFile = 2, f.report
	first := nudgeSendRule()
	first.Call = 1
	f.installNudgeHc(t,
		fakecli.Rule{Argv: []string{"get", "worker", "--json"}, Stdout: hcWakeIdle7},
		soh976ReadRule(t, 1, reply),
		soh976ReadRule(t, 2, reply),
		soh976ReadRule(t, 0, soh976Screen(reply, reply)(f.report)),
		first,
		second,
	)
	done := make(chan struct{})
	finished := make(chan struct{})
	go func() {
		defer close(finished)
		for {
			calls, err := fakecli.ReadCalls(filepath.Join(f.bin, "hc.calls.jsonl"))
			sends := 0
			for _, c := range calls {
				if err == nil && len(c.Argv) > 1 && c.Argv[0] == "send" && c.Argv[1] != "--help" {
					sends++
				}
			}
			if sends >= 2 {
				if err := os.MkdirAll(filepath.Dir(f.report), 0o700); err != nil {
					t.Error(err)
				}
				if err := os.WriteFile(f.report, []byte("Done: the work is done.\n"), 0o600); err != nil {
					t.Error(err)
				}
				return
			}
			select {
			case <-done:
				return
			case <-time.After(5 * time.Millisecond):
			}
		}
	}()
	code, out, stderr := f.runWait(t, true, 0)
	close(done)
	<-finished
	return f, code, out, stderr
}

// The errors the review found: each one passes, so the second push still goes
// out and the worker delivers. "Overloaded" is the capacity retry's, which
// sends its own continue.
func TestSoh976PassingErrorsRecoverOnTheSecondNudge(t *testing.T) {
	const nudge, capacity = "Your brief is not finished", "The model provider was at capacity"
	for name, tc := range map[string]struct{ reply, sent string }{
		"too many requests": {"Error: Too Many Requests", nudge},
		"rate limit":        {"Error: Rate limit reached for requests", nudge},
		"status in parens":  {"API Error: Request rejected (429) · slow down", nudge},
		"cannot connect":    {"API Error: Unable to connect to API (ENOTFOUND)", nudge},
		"name resolution":   {"Error: getaddrinfo ENOTFOUND api.example.com", nudge},
		"timed out":         {"Error: The operation timed out.", nudge},
		"overloaded lower":  {"error: overloaded", nudge},
		"disk full":         {"Error: ENOSPC: no space left on device, write", nudge},
		"overloaded":        {"Error: Overloaded", capacity},
	} {
		t.Run(name, func(t *testing.T) {
			f, code, out, stderr := soh976Recovery(t, tc.reply)
			if code != 0 || strings.Contains(out, "session_unusable") {
				t.Fatalf("code=%d out=%q stderr=%q, want the report", code, out, stderr)
			}
			soh976Line(t, out, "done")
			sends := nudgeSends(t, f)
			if len(sends) != 2 {
				t.Fatalf("sends=%d, want two", len(sends))
			}
			for _, c := range sends {
				if message := c.Argv[len(c.Argv)-1]; !strings.HasPrefix(message, tc.sent) {
					t.Fatalf("sent %q, want %q", message, tc.sent)
				}
			}
		})
	}
}

// The provider detector takes this one before any push, as it did.
func TestSoh976FetchFailedStaysWithTheProviderDetector(t *testing.T) {
	const reply = "Error: fetch failed"
	f := soh976Fixture(t, reply, soh976Screen(reply, reply))
	code, out, stderr := f.runWait(t, true, 0)
	if code != 14 || strings.Contains(out, "session_unusable") {
		t.Fatalf("code=%d out=%q stderr=%q, want today's provider error", code, out, stderr)
	}
	soh976Line(t, out, "provider-error")
	if sends := nudgeSends(t, f); len(sends) != 0 {
		t.Fatalf("sends=%d, want no push", len(sends))
	}
}

func TestSoh976PassingErrorIsNamedWhenTheBudgetEnds(t *testing.T) {
	const reply = "Error: Rate limit reached for requests"
	f := soh976Fixture(t, reply, soh976Screen(reply, reply))
	code, out, stderr := f.runWait(t, true, 0)
	if code != 6 {
		t.Fatalf("code=%d out=%q stderr=%q, want today's exit 6", code, out, stderr)
	}
	line := soh976Line(t, out, "settled-no-report")
	if line["cause"] != "stalled after 2 nudges" || line["session_unusable"] != nil {
		t.Fatalf("out=%q, want today's stalled line", out)
	}
	if sends := nudgeSends(t, f); len(sends) != 2 {
		t.Fatalf("sends=%d, want the whole budget", len(sends))
	}
	warned := soh976FrictionLine(t, nudgeFriction(t, f), "stalled after 2 nudges")
	if !strings.HasSuffix(warned, "no report at "+f.report+"; last error on screen: "+reply) {
		t.Fatalf("final warning %q does not name the last error", warned)
	}
}

// One case for each condition and each place a status stands, in both cases
// and inside a longer line.
func TestSoh976EveryPassingConditionKeepsTheBudget(t *testing.T) {
	message := nudgeMessage("/var/r.md")
	screen := func(reply string) string { return reply + "\n\n┃  " + message + "\n\n" + reply + "\n" }
	for _, reply := range []string{
		"Error: the Rate Limit of this plan is used up",
		"Error: got Too Many Requests from upstream",
		"Error: the server is Overloaded right now",
		"Error: no Capacity for this model",
		"Error: a Network problem happened",
		"Error: the Connection was lost",
		"Error: read ECONNREFUSED on the port",
		"Error: read ECONNRESET on the port",
		"Error: write ECONNABORTED on the port",
		"Error: the Socket hang up happened",
		"Error: the host is Unreachable now",
		"Error: write EPIPE on the stream",
		"Error: got a Broken Pipe on the stream",
		"Error: the Fetch Failed for this call",
		"Error: GETADDRINFO returned nothing",
		"Error: lookup ENOTFOUND api.example.com",
		"Error: lookup EAI_AGAIN api.example.com",
		"Error: the DNS answer was empty",
		"Error: Name Resolution did not work",
		"Error: could not Resolve Host api",
		"Error: the operation Timed Out after a while",
		"Error: a Temporary problem, sorry",
		"Error: please Try Again later",
		"Error: there is No Space Left on the device",
		"Error: write ENOSPC on the file",
		"Error: got Internal Server Error there",
		"Error: the Server had an Error while processing the request",
		"Error: Server_Error",
		"Error: got an Internal Error there",
		"Error: the Server is Busy, wait",
		"Error: the request was Throttled",
		"Error: the Rate Exceeded the plan",
		"Error: the Deadline Exceeded there",
		"Error: got a Premature Close there",
		"Error: got an Unexpected EOF there",
		"Error: the model is Unavailable now",
		"Error: got Bad Gateway there",
		"Error: got Service Unavailable there",
		"Error: got Too Early there",
		"Error: request failed with HTTP 503 there",
		"Error: request failed with Status 503 there",
		`Error: request failed, "status_code": 503, there`,
		"Error: request failed with Response Code 503",
		"Error: request failed with Error Code: 503",
		`Error: request failed {"code":503}`,
		"Error: the request was rejected (429) by the server",
		"Error: 503 from the server",
		"⎿  Error: 503 behind a glyph",
		"API Error: 500 from the server",
		"Error: the gateway sent HTTP 408.",
		"Error: the gateway sent HTTP 425.",
		"Error: the gateway sent HTTP 429.",
		"Error: the gateway sent HTTP 599.",
	} {
		for _, form := range []string{strings.ToUpper(reply), strings.ToLower(reply)} {
			if got, ok := repeatedSessionError(screen(form), message); ok {
				t.Errorf("%q: got the repeated error %q, want the budget kept", form, got)
			}
		}
	}
	// A wrap cuts a word, a number or the space between two words.
	for _, reply := range []string{
		"Error: the operation tim\ned out",
		"Error: request failed with status 5\n03",
		"Error: the rate\nlimit is used up",
		// Only the reading with a space finds this one.
		"Error: the request timed out\nafter a while",
	} {
		if got, ok := repeatedSessionError(screen(reply), message); ok {
			t.Errorf("%q: got the repeated error %q, want the budget kept", reply, got)
		}
	}
}

// A number that only looks like a status leaves the error permanent: one push.
func TestSoh976PermanentErrorsWithNumbersStillEnd(t *testing.T) {
	for name, reply := range map[string]string{
		"status 400":            "Error: 400 bad request",
		"labelled 400":          "Error: request failed with status 400",
		"request id":            "Error: invalid tool name, request id req_429abc503",
		"token count":           "Error: the request has 429503 tokens",
		"token count first":     "Error: 429 tokens over the limit",
		"longer number":         "Error: the maximum is 5030 tokens",
		"thousands":             "Error: 500,000 tokens are too many",
		"line number":           "Error: syntax error at line 503",
		"file position":         "Error: bad schema in tool.ts:429:12",
		"duration":              "Error: the call failed after 429 ms",
		"glued duration":        "API Error: 400 the call took 503ms",
		"a port":                "Error: bad reply from http://localhost:5030/v1",
		"runtime output":        "Error: the runtime output is not valid JSON",
		"generate limit":        "Error: cannot generate limit for this schema",
		"label and long number": "Error: HTTP 5031 is not a status",
	} {
		t.Run(name, func(t *testing.T) {
			f := soh976Fixture(t, reply, soh976Screen(reply, reply))
			code, out, stderr := f.runWait(t, true, 0)
			if code != 14 {
				t.Fatalf("code=%d out=%q stderr=%q, want exit 14", code, out, stderr)
			}
			if line := soh976Line(t, out, "provider-error"); line["session_unusable"] != true {
				t.Fatalf("out=%q, want the unusable session", out)
			}
			if sends := nudgeSends(t, f); len(sends) != 1 {
				t.Fatalf("sends=%d, want one push", len(sends))
			}
		})
	}
}

// The refusal marker stands far above the composer on a tall screen: the push
// budget and the result stay those of a session soho does not judge.
func TestSoh976RefusalOnEveryScreenKeepsTodaysResult(t *testing.T) {
	const refusal = "Error: This content can't be shown"
	blank := strings.Repeat("\n", 90)
	composer := "  ┃\n  ┃  Build auto · M fake\n  ┃\n  ╹▀▀▀▀▀▀▀▀\n  status\n"
	for name, tc := range map[string]struct {
		below   string
		refused bool
	}{
		// The baseline's own refusal read takes the last 40 rows, so on a
		// tall screen it names the fallback without the refused mark.
		"tall with a composer":    {blank + composer, false},
		"tall without a composer": {blank, false},
		"short":                   {"", true},
	} {
		t.Run(name, func(t *testing.T) {
			after := func(report string) string { return soh976Screen(refusal, refusal)(report) + tc.below }
			f := soh976Fixture(t, refusal+"\n"+tc.below, after)
			if err := os.WriteFile(filepath.Join(f.sd, "agents.tsv"), []byte("worker\tp0a\topencode\timplementer\n"), 0o600); err != nil {
				t.Fatal(err)
			}
			code, out, stderr := f.runWait(t, true, 0)
			if code != 6 {
				t.Fatalf("code=%d out=%q stderr=%q, want exit 6", code, out, stderr)
			}
			line := soh976Line(t, out, "settled-no-report")
			if line["session_unusable"] != nil || line["next"] != "soho reopen worker --kind claude --redispatch" || (line["refused"] == true) != tc.refused {
				t.Fatalf("out=%q, want another assistant and refused=%v", out, tc.refused)
			}
			if sends := nudgeSends(t, f); len(sends) != 2 {
				t.Fatalf("sends=%d, want the whole budget", len(sends))
			}
		})
	}
}

func TestSoh976SecretsCutTwiceAreHidden(t *testing.T) {
	for name, screen := range map[string]string{
		"two cuts inside the word":          "Error: auth Be\nare\nr abcdefghijkl\n",
		"one in the word, one at the space": "Error: Bear\ner\nabcdefghijkl\n",
		"three cuts in a key":               "Error: key sk-ab\ncdef\nghij\nklmn\n",
	} {
		t.Run(name, func(t *testing.T) {
			code, out, stderr := soh976Status(t, "opencode", screen)
			want := "worker\tno-report-yet\t\tlast error on screen: Error: [redacted]\t-\t-\n"
			if code != 0 || out != want {
				t.Fatalf("code=%d out=%q stderr=%q, want %q", code, out, stderr, want)
			}
		})
	}
}
