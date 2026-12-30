package wait

import (
	"bytes"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/djalmajr/soho/internal/core"
	"github.com/djalmajr/soho/internal/platform"
	"github.com/djalmajr/soho/internal/testutil/fakecli"
)

const blockedAnnouncedScreen = "Do you want to proceed?\nwill automatically block this request in 1:38\n> 1. Yes\n  2. No\n"

func blockedAnnouncedSetNow(t *testing.T, fixed *time.Time) {
	t.Helper()
	oldNow := platform.Now
	platform.Now = func() time.Time { return *fixed }
	t.Cleanup(func() { platform.Now = oldNow })
}

func blockedAnnouncedMarker(t *testing.T, f *queuedProbeFixture, name string) string {
	t.Helper()
	data, err := os.ReadFile(f.marker(name))
	if err != nil {
		t.Fatalf("marker %s missing: %v", name, err)
	}
	return strings.TrimSpace(string(data))
}

func TestBlockedAnnouncedCountdownDefersUntilEnd(t *testing.T) {
	fixed := time.Unix(2_000_000_000, 0)
	blockedAnnouncedSetNow(t, &fixed)
	f := newQueuedProbeFixture(t, "blocked", "5", blockedAnnouncedScreen, map[string]string{"blocked": "\n"})
	if got := f.probe(""); got != "working" {
		t.Fatalf("first countdown probe=%q, want working", got)
	}
	wantEnd := fixed.Unix() + 98 + 15
	if got := blockedAnnouncedMarker(t, f, "auto-block-until"); got != strconv.FormatInt(wantEnd, 10) {
		t.Fatalf("auto-block-until=%q, want %d", got, wantEnd)
	}
	if hasCall(f.calls(), "agent send-keys worker enter") {
		t.Fatal("countdown deferral sent a key")
	}
	// A frozen screen must not push the end back.
	fixed = fixed.Add(10 * time.Second)
	if got := f.probe(""); got != "working" {
		t.Fatalf("frozen-screen probe=%q, want working", got)
	}
	if got := blockedAnnouncedMarker(t, f, "auto-block-until"); got != strconv.FormatInt(wantEnd, 10) {
		t.Fatalf("frozen screen moved auto-block-until to %q, want first end %d", got, wantEnd)
	}
	// Past the first end, the same screen announces blocked.
	fixed = time.Unix(wantEnd+1, 0)
	if got := f.probe(""); got != "blocked" {
		t.Fatalf("expired probe=%q, want blocked", got)
	}
}

// newBlockedAnnouncedStateFixture is a queuedProbeFixture whose agent-get
// state changes on successive probes (call 1, 2, …), for leave-block tests.
func newBlockedAnnouncedStateFixture(t *testing.T, states []string, screen string, markers map[string]string) *queuedProbeFixture {
	t.Helper()
	base := t.TempDir()
	f := &queuedProbeFixture{sd: filepath.Join(base, "state", "ws"), bin: filepath.Join(base, "bin"), ctx: &core.Config{Entries: map[string]core.ConfigEntry{}}}
	waitDir := filepath.Join(f.sd, "wait")
	if err := os.MkdirAll(waitDir, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(f.sd, "agents.tsv"), []byte("# name\tpane\tkind\trole\tfamily\tcreated_pane\tcwd\tstarted\tmodel\tapprovals\troles\tlane\nworker\tp0a\tclaude\timplementer\t\t\t\t\t\t\t\t\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	for name, contents := range markers {
		if err := os.WriteFile(filepath.Join(waitDir, "worker."+name), []byte(contents), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	var rules []fakecli.Rule
	for i, state := range states {
		rules = append(rules, fakecli.Rule{Argv: []string{"agent", "get", "worker"}, Call: i + 1, Stdout: `{"result":{"agent":{"agent_status":"` + state + `","state_change_seq":` + strconv.Itoa(i+5) + `}}}`})
	}
	for _, read := range [][]string{
		{"agent", "read", "worker", "--source", "visible", "--lines", "20"},
		{"agent", "read", "worker", "--source", "visible", "--lines", "40"},
		{"agent", "read", "worker", "--source", "visible"},
		{"agent", "read", "worker", "--source", "recent-unwrapped", "--lines", "40"},
	} {
		rules = append(rules, fakecli.Rule{Argv: read, Stdout: screen})
	}
	rules = append(rules, fakecli.Rule{Argv: []string{"agent", "send-keys", "worker", "enter"}})
	if _, err := fakecli.Install(t, f.bin, "herdr", rules); err != nil {
		t.Fatal(err)
	}
	f.env = platform.Env{"PATH": f.bin, "GORACE": "atexit_sleep_ms=0", "SOHO_FAKECLI_CONFIG": f.bin, "HERDR_SOCKET_PATH": filepath.Join(base, "none.sock"), "SOHO_WAIT_POLL_MS": "1"}
	return f
}

func TestBlockedAnnouncedCountdownWorkerBackToWorkClearsEnd(t *testing.T) {
	fixed := time.Unix(2_000_000_000, 0)
	blockedAnnouncedSetNow(t, &fixed)
	f := newBlockedAnnouncedStateFixture(t, []string{"blocked", "working"}, blockedAnnouncedScreen, map[string]string{"blocked": "\n"})
	if got := f.probe(""); got != "working" {
		t.Fatalf("countdown probe=%q, want working", got)
	}
	if _, err := os.Stat(f.marker("auto-block-until")); err != nil {
		t.Fatalf("countdown probe did not record an end: %v", err)
	}
	// The next poll finds the worker back at work: no blocked line, and
	// the stored end goes away with the block.
	if got := f.probe(""); got != "working" {
		t.Fatalf("back-to-work probe=%q, want working", got)
	}
	if _, err := os.Stat(f.marker("auto-block-until")); !os.IsNotExist(err) {
		t.Fatalf("auto-block-until remains after leaving blocked: err=%v", err)
	}
}

func TestBlockedAnnouncedCountdownSecondRequestOwnEnd(t *testing.T) {
	fixed := time.Unix(2_000_000_000, 0)
	blockedAnnouncedSetNow(t, &fixed)
	f := newBlockedAnnouncedStateFixture(t, []string{"blocked", "working", "blocked", "blocked"}, blockedAnnouncedScreen, map[string]string{"blocked": "\n"})
	if got := f.probe(""); got != "working" {
		t.Fatalf("first countdown probe=%q, want working", got)
	}
	firstEnd := blockedAnnouncedMarker(t, f, "auto-block-until")
	if got := f.probe(""); got != "working" {
		t.Fatalf("working probe=%q, want working", got)
	}
	// The working poll removed the blocked confirmation marker, so the
	// second block first records it again, then defers on the next poll.
	if got := f.probe(""); got != "working" {
		t.Fatalf("second block first probe=%q, want working", got)
	}
	fixed = fixed.Add(2 * time.Minute)
	if got := f.probe(""); got != "working" {
		t.Fatalf("second countdown probe=%q, want working", got)
	}
	wantEnd := fixed.Unix() + 98 + 15
	if got := blockedAnnouncedMarker(t, f, "auto-block-until"); got != strconv.FormatInt(wantEnd, 10) || got == firstEnd {
		t.Fatalf("second request end=%q, want its own %d (first was %q)", got, wantEnd, firstEnd)
	}
}

func TestBlockedAnnouncedCountdownIgnoredCases(t *testing.T) {
	t.Run("older than last 20 lines", func(t *testing.T) {
		fixed := time.Unix(2_000_000_000, 0)
		blockedAnnouncedSetNow(t, &fixed)
		var b strings.Builder
		b.WriteString("will automatically block this request in 1:38\n")
		for i := 1; i <= 21; i++ {
			b.WriteString("output line " + strconv.Itoa(i) + "\n")
		}
		f := newQueuedProbeFixture(t, "blocked", "5", b.String(), map[string]string{"blocked": "\n"})
		if got := f.probe(""); got != "blocked" {
			t.Fatalf("probe=%q, want blocked", got)
		}
		if _, err := os.Stat(f.marker("auto-block-until")); !os.IsNotExist(err) {
			t.Fatal("countdown above the last 20 lines recorded an end")
		}
	})
	t.Run("99:99 is not a countdown", func(t *testing.T) {
		fixed := time.Unix(2_000_000_000, 0)
		blockedAnnouncedSetNow(t, &fixed)
		screen := "Do you want to proceed?\nwill automatically block this request in 99:99\n> 1. Yes\n"
		f := newQueuedProbeFixture(t, "blocked", "5", screen, map[string]string{"blocked": "\n"})
		if got := f.probe(""); got != "blocked" {
			t.Fatalf("probe=%q, want blocked", got)
		}
		if _, err := os.Stat(f.marker("auto-block-until")); !os.IsNotExist(err) {
			t.Fatal("99:99 recorded an end")
		}
	})
	t.Run("other kinds do not defer", func(t *testing.T) {
		fixed := time.Unix(2_000_000_000, 0)
		blockedAnnouncedSetNow(t, &fixed)
		f := newQueuedProbeFixture(t, "blocked", "5", blockedAnnouncedScreen, map[string]string{"blocked": "\n"})
		if err := os.WriteFile(filepath.Join(f.sd, "agents.tsv"), []byte("# name\tpane\tkind\trole\tfamily\tcreated_pane\tcwd\tstarted\tmodel\tapprovals\troles\tlane\nworker\tp0a\tcodex\timplementer\t\t\t\t\t\t\t\t\n"), 0o600); err != nil {
			t.Fatal(err)
		}
		if got := f.probe(""); got != "blocked" {
			t.Fatalf("probe=%q, want blocked", got)
		}
		if _, err := os.Stat(f.marker("auto-block-until")); !os.IsNotExist(err) {
			t.Fatal("a non-claude worker recorded an end")
		}
	})
}

func TestBlockedAnnouncedCountdownMalformedAndFarAheadEndsCountAbsent(t *testing.T) {
	for _, seeded := range []string{"garbage\n", "not-a-number\n"} {
		fixed := time.Unix(2_000_000_000, 0)
		blockedAnnouncedSetNow(t, &fixed)
		f := newQueuedProbeFixture(t, "blocked", "5", blockedAnnouncedScreen, map[string]string{"blocked": "\n", "auto-block-until": seeded})
		if got := f.probe(""); got != "working" {
			t.Fatalf("seeded %q probe=%q, want working", seeded, got)
		}
		if got := blockedAnnouncedMarker(t, f, "auto-block-until"); got != strconv.FormatInt(fixed.Unix()+98+15, 10) {
			t.Fatalf("seeded %q end=%q, want a fresh end", seeded, got)
		}
	}
	fixed := time.Unix(2_000_000_000, 0)
	blockedAnnouncedSetNow(t, &fixed)
	far := strconv.FormatInt(fixed.Unix()+4000, 10) + "\n"
	f := newQueuedProbeFixture(t, "blocked", "5", blockedAnnouncedScreen, map[string]string{"blocked": "\n", "auto-block-until": far})
	if got := f.probe(""); got != "working" {
		t.Fatalf("far-ahead probe=%q, want working", got)
	}
	if got := blockedAnnouncedMarker(t, f, "auto-block-until"); got != strconv.FormatInt(fixed.Unix()+98+15, 10) {
		t.Fatalf("far-ahead end=%q, want a fresh end", got)
	}
}

func TestBlockedAnnouncedCountdownParse(t *testing.T) {
	for _, tc := range []struct {
		screen string
		want   int64
		ok     bool
	}{
		{"will automatically block this request in 1:38\n", 98, true},
		{"will automatically block this request in 12:05\n", 725, true},
		{"will automatically block this request in 0:00\n", 0, true},
		{"will automatically block this request in 99:99\n", 0, false},
		{"will automatically block this request in 1:60\n", 0, false},
		{"will automatically block this request in 1:5\n", 0, false},
		{"nothing here\n", 0, false},
	} {
		got, ok := autoBlockCountdownSeconds(tc.screen)
		if got != tc.want || ok != tc.ok {
			t.Errorf("autoBlockCountdownSeconds(%q)=%d,%v, want %d,%v", tc.screen, got, ok, tc.want, tc.ok)
		}
	}
}

func TestBlockedAnnouncedObserveEndsFirstTimeThenStaysPending(t *testing.T) {
	f := newAnyFinalFixture(t, "blocked", "waiting for approval\n")
	code, out, stderr := runAnyFinalWait(t, f, "settled", "working", "--any", "--observe", "--timeout", "2000")
	if code != 7 || !strings.Contains(out, `"status":"blocked"`) {
		t.Fatalf("first observe code=%d out=%q stderr=%q, want exit 7 blocked", code, out, stderr)
	}
	if _, err := os.Stat(filepath.Join(f.sd, "wait", "settled.blocked-announced")); err != nil {
		t.Fatalf("announced mark not written: %v", err)
	}
	// A new wake child on the same screen stays pending: no line, exit 9.
	code, out, _ = runAnyFinalWait(t, f, "settled", "working", "--any", "--observe", "--timeout", "300")
	if code != 9 {
		t.Fatalf("second observe code=%d out=%q, want exit 9 checkpoint", code, out)
	}
	if strings.Contains(out, `"status":"blocked"`) {
		t.Fatalf("second observe re-announced the same block: %q", out)
	}
	// A foreground wait still answers blocked each time.
	code, out, _ = runAnyFinalWait(t, f, "settled", "working", "--any", "--timeout", "2000")
	if code != 7 || !strings.Contains(out, `"status":"blocked"`) {
		t.Fatalf("foreground code=%d out=%q, want exit 7 blocked", code, out)
	}
}

func TestBlockedAnnouncedObserveDigitsOnlyDifferenceStaysPending(t *testing.T) {
	// The fixture screen differs from the announced one only in digits:
	// normalized hashes are equal, so the observe stays pending.
	f := newAnyFinalFixture(t, "blocked", "will automatically block this request in 1:37 · elapsed 3m\n")
	writeBlockedAnnounced(f.sd, "settled", "blocked", "will automatically block this request in 1:38 · elapsed 2m\n")
	if err := os.WriteFile(filepath.Join(f.sd, "wait", "settled.blocked"), nil, 0o600); err != nil {
		t.Fatal(err)
	}
	code, out, _ := runAnyFinalWait(t, f, "settled", "working", "--any", "--observe", "--timeout", "300")
	if code != 9 || strings.Contains(out, `"status":"blocked"`) {
		t.Fatalf("digit-only difference code=%d out=%q, want exit 9 with no blocked line", code, out)
	}
}

func TestBlockedAnnouncedObserveChangedScreenEnds(t *testing.T) {
	f := newAnyFinalFixture(t, "blocked", "a different dialog\n")
	writeBlockedAnnounced(f.sd, "settled", "blocked", "waiting for approval\n")
	if err := os.WriteFile(filepath.Join(f.sd, "wait", "settled.blocked"), nil, 0o600); err != nil {
		t.Fatal(err)
	}
	code, out, _ := runAnyFinalWait(t, f, "settled", "working", "--any", "--observe", "--timeout", "2000")
	if code != 7 || !strings.Contains(out, `"status":"blocked"`) {
		t.Fatalf("changed screen code=%d out=%q, want exit 7 blocked", code, out)
	}
}

func TestBlockedAnnouncedObserveQuestionEndsFirstTimeThenStaysPending(t *testing.T) {
	screen := "Which branch should I use?\n> 1. main\n  2. release\nEnter to select · Tab/Arrow keys to navigate · Esc to cancel\n"
	f := newAnyFinalFixture(t, "blocked", screen)
	code, out, _ := runAnyFinalWait(t, f, "settled", "working", "--any", "--observe", "--timeout", "2000")
	if code != 7 || !strings.Contains(out, `"status":"question"`) {
		t.Fatalf("first observe code=%d out=%q, want exit 7 question", code, out)
	}
	if _, err := os.Stat(filepath.Join(f.sd, "wait", "settled.blocked-announced")); err != nil {
		t.Fatalf("question mark not written: %v", err)
	}
	code, out, _ = runAnyFinalWait(t, f, "settled", "working", "--any", "--observe", "--timeout", "300")
	if code != 9 || strings.Contains(out, `"status":"question"`) {
		t.Fatalf("second observe code=%d out=%q, want exit 9 with no question line", code, out)
	}
}

func TestBlockedAnnouncedAnyEndsForOtherAgentWhileAnnouncedStays(t *testing.T) {
	rows := "a\tp0a\tclaude\timplementer\tanthropic\t\t\t\tmodel-x\t\t\t\nc\tp0b\tclaude\timplementer\tanthropic\t\t\t\tmodel-x\t\t\t\n"
	rules := []fakecli.Rule{
		{Argv: []string{"agent", "get", "a"}, Stdout: `{"result":{"agent":{"agent_status":"idle","state_change_seq":5}}}`},
		{Argv: []string{"agent", "get", "c"}, Stdout: `{"result":{"agent":{"agent_status":"blocked","state_change_seq":5}}}`},
		{Argv: []string{"agent", "read", "a"}, ArgvPrefix: true, Stdout: quotaScreen},
		{Argv: []string{"agent", "read", "c"}, ArgvPrefix: true, Stdout: "waiting for approval\n"},
	}
	f := newStatusViewFixture(t, rows, rules)
	f.env["SOHO_WAIT_POLL_MS"] = "1"
	if err := os.WriteFile(filepath.Join(f.sd, "wait", "c.blocked"), nil, 0o600); err != nil {
		t.Fatal(err)
	}
	writeBlockedAnnounced(f.sd, "c", "blocked", "waiting for approval\n")
	code, out, stderr := runAnyWait(t, f.cwd, f.ctx, f.env, "a", "c", "--any", "--observe", "--timeout", "2000")
	if code != 11 {
		t.Fatalf("code=%d out=%q stderr=%q, want exit 11 for a", code, out, stderr)
	}
	if strings.Contains(out, `"agent":"c","status":"blocked"`) {
		t.Fatalf("announced carried agent ended the child: %q", out)
	}
	if !strings.Contains(out, `"unwatched":["c"]`) {
		t.Fatalf("unwatched does not name the carried agent: %q", out)
	}
}

func TestBlockedAnnouncedUnreadableScreenAnnouncesAsToday(t *testing.T) {
	rows := "worker\tp0a\tclaude\timplementer\tanthropic\t\t\t\tmodel-x\t\t\t\n"
	rules := []fakecli.Rule{
		{Argv: []string{"agent", "get", "worker"}, Stdout: `{"result":{"agent":{"agent_status":"blocked","state_change_seq":5}}}`},
		{Argv: []string{"agent", "read", "worker", "--source", "visible", "--lines", "20"}, Code: 1, Stderr: "read failed\n"},
		{Argv: []string{"agent", "read", "worker", "--source", "visible", "--lines", "40"}, Code: 1, Stderr: "read failed\n"},
		{Argv: []string{"agent", "read", "worker", "--source", "visible"}, Code: 1, Stderr: "read failed\n"},
		{Argv: []string{"agent", "read", "worker", "--source", "recent-unwrapped", "--lines", "40"}, Stdout: "waiting for approval\n"},
		{Argv: []string{"agent", "send-keys", "worker", "enter"}},
	}
	f := newStatusViewFixture(t, rows, rules)
	f.env["SOHO_WAIT_POLL_MS"] = "1"
	if err := os.WriteFile(filepath.Join(f.sd, "wait", "worker.blocked"), nil, 0o600); err != nil {
		t.Fatal(err)
	}
	code, out, stderr := runAnyWait(t, f.cwd, f.ctx, f.env, "worker", "--timeout", "2000")
	if code != 7 || !strings.Contains(out, `"status":"blocked"`) {
		t.Fatalf("code=%d out=%q stderr=%q, want exit 7 blocked as today", code, out, stderr)
	}
	if _, err := os.Stat(filepath.Join(f.sd, "wait", "worker.blocked-announced")); !os.IsNotExist(err) {
		t.Fatalf("unreadable screen wrote an announced mark: err=%v", err)
	}
}

func TestBlockedAnnouncedLeavesBlockedClearsMarks(t *testing.T) {
	f := newQueuedProbeFixture(t, "working", "5", "still running\n", map[string]string{
		"blocked":           "\n",
		"blocked-announced": "blocked\tdeadbeef\n",
		"auto-block-until":  "2000000100\n",
	})
	if got := f.probe(""); got != "working" {
		t.Fatalf("probe=%q, want working", got)
	}
	for _, name := range []string{"blocked-announced", "auto-block-until"} {
		if _, err := os.Stat(f.marker(name)); !os.IsNotExist(err) {
			t.Fatalf("%s remains after leaving blocked: err=%v", name, err)
		}
	}
}

func TestBlockedAnnouncedReleasePrefixCoversMarks(t *testing.T) {
	// Release drops every wait/<agent>.* file (internal/cli/release.go);
	// both new marks keep that prefix so a new worker with the same name
	// inherits nothing.
	for _, name := range []string{"blocked-announced", "auto-block-until"} {
		if !strings.HasPrefix("worker."+name, "worker.") {
			t.Fatalf("%s is not under the agent prefix", name)
		}
	}
}

func TestBlockedAnnouncedArmingWarning(t *testing.T) {
	sd := t.TempDir()
	if err := os.MkdirAll(filepath.Join(sd, "wait"), 0o700); err != nil {
		t.Fatal(err)
	}
	runWarning := func() string {
		oldErr := platform.Stderr
		var buf bytes.Buffer
		platform.Stderr = &buf
		wakeSettledWarning(sd, "worker", "blocked")
		platform.Stderr = oldErr
		return buf.String()
	}
	if got := runWarning(); !strings.Contains(got, "already reached a final state") {
		t.Fatalf("unannounced warning=%q, want the SOH-814 line", got)
	}
	writeWaitFile(sd, "worker", "blocked-announced", "blocked\tnot-a-sha256\n")
	if got := runWarning(); !strings.Contains(got, "already reached a final state") {
		t.Fatalf("damaged mark warning=%q, want the SOH-814 line", got)
	}
	writeBlockedAnnounced(sd, "worker", "blocked", "waiting for approval\n")
	if got := runWarning(); !strings.Contains(got, "already announced") || !strings.Contains(got, "screen changes") {
		t.Fatalf("announced warning=%q, want already-announced with screen-change wording", got)
	}
	writeWaitFile(sd, "worker", "auto-block-until", strconv.FormatInt(platform.Now().Unix()+100, 10)+"\n")
	if got := runWarning(); got != "" {
		t.Fatalf("countdown warning=%q, want silence", got)
	}
}

// Another dialog takes the place of the one with the countdown: it is a block
// of its own and is announced, also while the stored end is ahead.
func TestBlockedAnnouncedCountdownGoneFromTheScreenIsAnnounced(t *testing.T) {
	fixed := time.Unix(2_000_000_000, 0)
	blockedAnnouncedSetNow(t, &fixed)
	f := newQueuedProbeFixture(t, "blocked", "5", "Do you trust this folder?\n> 1. Yes\n  2. No\n", map[string]string{"blocked": "\n", "auto-block-until": strconv.FormatInt(fixed.Unix()+90, 10) + "\n"})
	if got := f.probe(""); got != "blocked" {
		t.Fatalf("probe=%q, want blocked", got)
	}
}

// A shorter countdown in the same block brings the end forward.
func TestBlockedAnnouncedCountdownShorterReadingBringsTheEndForward(t *testing.T) {
	fixed := time.Unix(2_000_000_000, 0)
	blockedAnnouncedSetNow(t, &fixed)
	f := newQueuedProbeFixture(t, "blocked", "5", blockedAnnouncedScreen, map[string]string{"blocked": "\n", "auto-block-until": strconv.FormatInt(fixed.Unix()+900, 10) + "\n"})
	if got := f.probe(""); got != "working" {
		t.Fatalf("probe=%q, want working", got)
	}
	if got, want := blockedAnnouncedMarker(t, f, "auto-block-until"), strconv.FormatInt(fixed.Unix()+98+15, 10); got != want {
		t.Fatalf("auto-block-until=%q, want %q", got, want)
	}
}

// The wake child that stays with an announced block says nothing at each
// probe; the wait that announces it says the warning once.
func TestBlockedAnnouncedWarningsComeWithTheAnnouncement(t *testing.T) {
	const limit = "reached max_auto_approvals"
	f := newAnyFinalFixture(t, "blocked", "waiting for approval\n")
	if err := os.WriteFile(filepath.Join(f.sd, "wait", "settled.approvals"), []byte("999\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	f.ctx.Entries["auto_approve"] = core.ConfigEntry{Value: "on"}
	_, _, stderr := runAnyFinalWait(t, f, "settled", "working", "--any", "--observe", "--timeout", "2000")
	if got := strings.Count(stderr, limit); got != 1 {
		t.Fatalf("announcement: %d warnings in %q, want 1", got, stderr)
	}
	code, _, stderr := runAnyFinalWait(t, f, "settled", "working", "--any", "--observe", "--timeout", "300")
	if code != 9 || strings.Contains(stderr, limit) {
		t.Fatalf("announced block: code=%d stderr=%q, want 9 and no warning", code, stderr)
	}
}

// A countdown longer than the bound of one hour does not hold the wait: its end
// would never be read back, and a frozen screen would never expire.
func TestBlockedAnnouncedCountdownLongerThanTheBoundIsAnnounced(t *testing.T) {
	fixed := time.Unix(2_000_000_000, 0)
	blockedAnnouncedSetNow(t, &fixed)
	for countdown, want := range map[string]string{"99:00": "blocked", "59:46": "blocked", "59:45": "working"} {
		f := newQueuedProbeFixture(t, "blocked", "5", "will automatically block this request in "+countdown+"\n> 1. Yes\n", map[string]string{"blocked": "\n"})
		if got := f.probe(""); got != want {
			t.Errorf("%s: probe=%q, want %s", countdown, got, want)
		}
	}
}

// The dialog with the countdown gives way to another one and a new countdown
// comes with no work in between: the new one has its own end.
func TestBlockedAnnouncedCountdownAfterAnotherDialogHasItsOwnEnd(t *testing.T) {
	fixed := time.Unix(2_000_000_000, 0)
	blockedAnnouncedSetNow(t, &fixed)
	sd := t.TempDir()
	if err := os.MkdirAll(filepath.Join(sd, "wait"), 0o700); err != nil {
		t.Fatal(err)
	}
	if !autoBlockDeferForScreen(sd, "worker", "claude", blockedAnnouncedScreen) {
		t.Fatal("the first countdown did not defer")
	}
	fixed = fixed.Add(100 * time.Second)
	if autoBlockDeferForScreen(sd, "worker", "claude", "Do you trust this folder?\n> 1. Yes\n") {
		t.Fatal("a dialog without a countdown deferred")
	}
	if !autoBlockDeferForScreen(sd, "worker", "claude", blockedAnnouncedScreen) {
		t.Fatal("the second countdown did not defer")
	}
	if end, ok := autoBlockUntil(sd, "worker", fixed.Unix()); !ok || end != fixed.Unix()+98+15 {
		t.Fatalf("end=%d ok=%v, want the end of the second countdown %d", end, ok, fixed.Unix()+98+15)
	}
}

// A question or a provider refusal that takes the place of the countdown ends
// it, with the terminal still blocked: the next countdown has its own end.
func TestBlockedAnnouncedQuestionAndRefusalEndTheCountdown(t *testing.T) {
	fixed := time.Unix(2_000_000_000, 0)
	blockedAnnouncedSetNow(t, &fixed)
	for want, screen := range map[string]string{
		"question":         "Which branch should I use?\n> 1. main\n  2. release\nEnter to select · Tab/Arrow keys to navigate · Esc to cancel\n",
		"provider-refusal": refusalScreen,
	} {
		f := newQueuedProbeFixture(t, "blocked", "5", screen, map[string]string{"blocked": "\n", "auto-block-until": strconv.FormatInt(fixed.Unix()+100, 10) + "\n"})
		if got := f.probe(""); got != want {
			t.Errorf("probe=%q, want %s", got, want)
		}
		if _, err := os.Stat(f.marker("auto-block-until")); !os.IsNotExist(err) {
			t.Errorf("%s left the end of the old countdown: %v", want, err)
		}
	}
}
