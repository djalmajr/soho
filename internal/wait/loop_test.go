package wait

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/djalmajr/soho/internal/core"
	"github.com/djalmajr/soho/internal/testutil/fakecli"
)

// loopRepetitiveScreen is a changing screen dominated by one announcement:
// 20 copies of the same line plus 10 distinct lines carrying the sample
// marker, so the fingerprint region changes every minute while at least
// 60% of the last 30 non-empty lines are exact duplicates.
func loopRepetitiveScreen(sample int) string {
	var b strings.Builder
	for i := 0; i < 20; i++ {
		b.WriteString("GO. Emit. NOW. Commentary.\n")
	}
	for i := 0; i < 10; i++ {
		fmt.Fprintf(&b, "announcement attempt %d line %d\n", sample, i)
	}
	return b.String()
}

// loopVariedScreen is a changing screen of 30 distinct lines.
func loopVariedScreen(sample int) string {
	var b strings.Builder
	for i := 0; i < 30; i++ {
		fmt.Fprintf(&b, "step %d output line %d of sample %d\n", i, i*i, sample)
	}
	return b.String()
}

func TestLoopRepetitive(t *testing.T) {
	twenty := append(repeatLine("GO. Emit. NOW. Commentary.", 20), distinctLines("step", 10)...)
	thirty := distinctLines("output", 30)
	for _, tc := range []struct {
		name  string
		lines []string
		want  bool
	}{
		{"20 copies of one announcement in 30", twenty, true},
		{"30 distinct lines", thirty, false},
		{"fewer than 10 non-empty lines", []string{"a", "a", "a", "b", "c", "", "  "}, false},
		{"exactly 60 percent duplicates", append(repeatLine("same", 18), distinctLines("other", 12)...), true},
		{"just under 60 percent duplicates", append(repeatLine("same", 17), distinctLines("other", 13)...), false},
		{"duplicates older than the last 30 do not count", append(append(repeatLine("old announcement", 25), distinctLines("fresh", 5)...), distinctLines("newer", 30)...), false},
		{"blank lines are skipped before counting", append([]string{"", "  "}, append(repeatLine("same", 12), distinctLines("other", 3)...)...), true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if got := loopRepetitive(tc.lines); got != tc.want {
				t.Fatalf("loopRepetitive(%v) = %v, want %v", tc.lines, got, tc.want)
			}
		})
	}
}

func repeatLine(line string, n int) []string {
	out := make([]string, n)
	for i := range out {
		out[i] = line
	}
	return out
}

func distinctLines(prefix string, n int) []string {
	out := make([]string, n)
	for i := range out {
		out[i] = fmt.Sprintf("%s line %d", prefix, i)
	}
	return out
}

func loopTestSD(t *testing.T) string {
	t.Helper()
	sd := filepath.Join(t.TempDir(), "state")
	if err := os.MkdirAll(filepath.Join(sd, "wait"), 0o700); err != nil {
		t.Fatal(err)
	}
	return sd
}

// TestLoopSamplerRunResetPersistAndShare drives the sampler directly:
// a varied sample restarts the run, the persisted record lets a fresh
// sampler (a re-armed wait) keep counting, and a second sampler inside
// the same minute does not double-count the shared sample.
func TestLoopSamplerRunResetPersistAndShare(t *testing.T) {
	sd := loopTestSD(t)
	base := time.Unix(1700000000, 0)
	at := func(min int) time.Time { return base.Add(time.Duration(min) * time.Minute) }
	s := &loopSampler{}
	steps := []struct {
		min     int
		screen  string
		looping bool
		minutes int64
	}{
		{0, loopRepetitiveScreen(0), false, 0}, // first sample records the region only
		{1, loopRepetitiveScreen(1), false, 0}, // run starts
		{2, loopRepetitiveScreen(2), false, 0}, // elapsed 1
		{3, loopVariedScreen(3), false, 0},     // varied sample resets the run
		{4, loopRepetitiveScreen(4), false, 0}, // new run starts here
		{5, loopRepetitiveScreen(5), false, 0}, // elapsed 1
		{6, loopRepetitiveScreen(6), false, 0}, // elapsed 2
	}
	for _, tc := range steps {
		got := s.sample(sd, "worker", "task-1", tc.screen, "claude", at(tc.min), 3)
		if got.looping != tc.looping || got.minutes != tc.minutes {
			t.Fatalf("minute %d: got %+v, want looping=%v minutes=%d", tc.min, got, tc.looping, tc.minutes)
		}
	}
	// A fresh sampler (re-armed wait) inside the same minute as the last
	// persisted sample must not count it twice.
	other := &loopSampler{}
	if got := other.sample(sd, "worker", "task-1", loopRepetitiveScreen(6), "claude", at(6).Add(30*time.Second), 3); got.looping {
		t.Fatalf("shared sampler double-counted minute 6: %+v", got)
	}
	// The next minute, the fresh sampler continues the persisted run and
	// detects at elapsed 3 without being the process that warns.
	got := other.sample(sd, "worker", "task-1", loopRepetitiveScreen(7), "claude", at(7), 3)
	if !got.looping || got.minutes != 3 || got.alreadyDetected {
		t.Fatalf("re-armed sampler at minute 7: got %+v, want looping minutes=3 already=false", got)
	}
	// A third sampler re-detects the same recorded detection (already=true)
	// so the caller can emit the line without warning twice.
	third := &loopSampler{}
	got = third.sample(sd, "worker", "task-1", loopRepetitiveScreen(8), "claude", at(8), 3)
	if !got.looping || !got.alreadyDetected {
		t.Fatalf("sharing sampler at minute 8: got %+v, want looping already=true", got)
	}
	// A still region resets: the same screen twice in a row.
	s2 := &loopSampler{}
	sd2 := loopTestSD(t)
	s2.sample(sd2, "worker", "task-1", loopRepetitiveScreen(20), "claude", at(0), 3)
	s2.sample(sd2, "worker", "task-1", loopRepetitiveScreen(21), "claude", at(1), 3)
	if got := s2.sample(sd2, "worker", "task-1", loopRepetitiveScreen(21), "claude", at(2), 3); got.looping {
		t.Fatalf("a still region counted as a loop: %+v", got)
	}
	got = s2.sample(sd2, "worker", "task-1", loopRepetitiveScreen(22), "claude", at(3), 3)
	if got.looping {
		t.Fatalf("still sample did not reset the run (restart needs 3 min): %+v", got)
	}
	// A new task identity drops the persisted run.
	s2.sample(sd2, "worker", "task-2", loopRepetitiveScreen(23), "claude", at(4), 3)
	if got := s2.sample(sd2, "worker", "task-2", loopRepetitiveScreen(24), "claude", at(5), 3); got.looping {
		t.Fatalf("a new task inherited the old run: %+v", got)
	}
}

func loopScreenRules(screens func(call int) string, calls int) []fakecli.Rule {
	var rules []fakecli.Rule
	for i := 1; i <= calls; i++ {
		rules = append(rules, fakecli.Rule{
			Argv:   []string{"read", "worker", "--lines", "0", "--json"},
			Call:   i,
			Stdout: `{"text":` + fmt.Sprintf("%q", screens(i)) + `}`,
		})
	}
	return rules
}

func loopFixture(t *testing.T, loopValue, fallbackEdit string) *hcWakeFixture {
	t.Helper()
	f := newHcWakeFixture(t, "1", "none")
	f.ctx = &core.Config{Entries: map[string]core.ConfigEntry{
		"settled_grace":       {Value: "0"},
		"stuck_warn_minutes":  {Value: "0"},
		"idle_alert_minutes":  {Value: "0"},
		"loop_detect_minutes": {Value: loopValue},
		"fallback_edit":       {Value: fallbackEdit},
		"fallback_review":     {Value: "claude sonnet low"},
	}}
	return f
}

// E2: a working worker whose screen changes every minute with the same
// repeated announcement settles looping after 10 fake minutes.
func TestWaitLoopingWorkerSettlesWithFallback(t *testing.T) {
	f := loopFixture(t, "10", "codex gpt-5 high")
	rules := []fakecli.Rule{fakecliRuleGetWorker(hcWakeWorking5), fakecliRuleHcWaitAny()}
	rules = append(rules, loopScreenRules(func(call int) string { return loopRepetitiveScreen(call) }, 40)...)
	f.installHc(t, rules...)
	code, out, stderr := f.runWait(t, true, 0)
	if code != 6 {
		t.Fatalf("code=%d out=%q stderr=%q, want looping exit 6", code, out, stderr)
	}
	wantNext := `"next":"soho reopen worker --kind codex --model gpt-5 --effort high --redispatch"`
	for _, want := range []string{
		`"status":"looping"`,
		`"cause":"repeating the same text without tool calls for 10 minutes"`,
		wantNext,
		"GO. Emit. NOW. Commentary.",
	} {
		if !strings.Contains(out, want) {
			t.Fatalf("missing %q in out=%q stderr=%q", want, out, stderr)
		}
	}
	warning := "agent 'worker' is repeating the same text without tool calls for 10 minutes; run: soho reopen worker --kind codex --model gpt-5 --effort high --redispatch"
	if got := strings.Count(stderr, warning); got != 1 {
		t.Fatalf("looping warning count=%d, want 1: stderr=%q", got, stderr)
	}
	f.assertNoHerdr(t)
}

// E3: varied changing output never trips the detector; the timeout keeps
// today's shape (exit 9, checkpoint:true).
func TestWaitVariedWorkerTimesOutAsCheckpoint(t *testing.T) {
	f := loopFixture(t, "10", "codex gpt-5 high")
	rules := []fakecli.Rule{fakecliRuleGetWorker(hcWakeWorking5), fakecliRuleHcWaitAny()}
	rules = append(rules, loopScreenRules(func(call int) string {
		if call%3 == 0 {
			// One repetitive-looking frame in three cannot sustain a run:
			// the varied frames around it keep resetting any run.
			return loopRepetitiveScreen(call)
		}
		return loopVariedScreen(call)
	}, 40)...)
	f.installHc(t, rules...)
	code, out, stderr := f.runWait(t, true, float64((15*time.Minute)/time.Millisecond))
	if code != 9 {
		t.Fatalf("code=%d out=%q stderr=%q, want the timeout exit 9", code, out, stderr)
	}
	if !strings.Contains(out, `"status":"timeout"`) || !strings.Contains(out, `"checkpoint":true`) {
		t.Fatalf("out=%q, want timeout checkpoint:true as today", out)
	}
	if strings.Contains(out, "looping") || strings.Contains(stderr, "repeating the same text") {
		t.Fatalf("varied output tripped the loop detector: out=%q stderr=%q", out, stderr)
	}
	f.assertNoHerdr(t)
}

// E4: a repetitive run interrupted by a varied sample restarts the count,
// so nothing detects at the original minute-10 boundary.
func TestWaitLoopRunRestartedByVariedSample(t *testing.T) {
	f := loopFixture(t, "10", "codex gpt-5 high")
	rules := []fakecli.Rule{fakecliRuleGetWorker(hcWakeWorking5), fakecliRuleHcWaitAny()}
	rules = append(rules, loopScreenRules(func(call int) string {
		if call == 7 {
			return loopVariedScreen(call)
		}
		return loopRepetitiveScreen(call)
	}, 40)...)
	f.installHc(t, rules...)
	// 16 fake minutes: past the minute-10 boundary the uninterrupted run
	// would have crossed, short of the restarted run's own 10 minutes.
	code, out, stderr := f.runWait(t, true, float64((16*time.Minute)/time.Millisecond))
	if code != 9 {
		t.Fatalf("code=%d out=%q stderr=%q, want timeout 9 (restarted run must not detect early)", code, out, stderr)
	}
	if strings.Contains(out, "looping") || strings.Contains(stderr, "repeating the same text") {
		t.Fatalf("interrupted run detected anyway: out=%q stderr=%q", out, stderr)
	}
	f.assertNoHerdr(t)
}

// E5 (off): loop_detect_minutes=0 disables detection entirely.
func TestWaitLoopDetectionOffAtZero(t *testing.T) {
	f := loopFixture(t, "0", "codex gpt-5 high")
	rules := []fakecli.Rule{fakecliRuleGetWorker(hcWakeWorking5), fakecliRuleHcWaitAny()}
	rules = append(rules, loopScreenRules(func(call int) string { return loopRepetitiveScreen(call) }, 40)...)
	f.installHc(t, rules...)
	code, out, stderr := f.runWait(t, true, float64((15*time.Minute)/time.Millisecond))
	if code != 9 {
		t.Fatalf("code=%d out=%q stderr=%q, want timeout 9 with detection off", code, out, stderr)
	}
	if strings.Contains(out, "looping") || strings.Contains(stderr, "repeating the same text") {
		t.Fatalf("loop_detect_minutes=0 still detected: out=%q stderr=%q", out, stderr)
	}
	f.assertNoHerdr(t)
}

// E5 (invalid): an invalid value warns once and the default 10 stands.
func TestWaitLoopInvalidValueWarnsOnceAndUsesDefault(t *testing.T) {
	f := loopFixture(t, "bogus-loop", "codex gpt-5 high")
	rules := []fakecli.Rule{fakecliRuleGetWorker(hcWakeWorking5), fakecliRuleHcWaitAny()}
	rules = append(rules, loopScreenRules(func(call int) string { return loopRepetitiveScreen(call) }, 40)...)
	f.installHc(t, rules...)
	code, out, stderr := f.runWait(t, true, 0)
	if code != 6 || !strings.Contains(out, `"status":"looping"`) {
		t.Fatalf("code=%d out=%q stderr=%q, want looping on the default 10", code, out, stderr)
	}
	warning := "invalid value 'bogus-loop' for loop_detect_minutes; using the default 10"
	if got := strings.Count(stderr, warning); got != 1 {
		t.Fatalf("invalid-value warning count=%d, want 1: stderr=%q", got, stderr)
	}
	if !strings.Contains(out, "without tool calls for 10 minutes") {
		t.Fatalf("out=%q, want the default 10 minutes in the cause", out)
	}
	f.assertNoHerdr(t)
}

// F2 (review): a run is consecutive. Repetitive samples at minutes 0 and
// 1, nothing for 30 minutes, then a repetitive sample at minute 31 must
// restart the run at minute 31, not settle on the persisted run start.
func TestLoopSamplerGapRestartsRun(t *testing.T) {
	sd := loopTestSD(t)
	base := time.Unix(1700000000, 0)
	at := func(min int) time.Time { return base.Add(time.Duration(min) * time.Minute) }
	s := &loopSampler{}
	s.sample(sd, "worker", "task-1", loopRepetitiveScreen(0), "claude", at(0), 10)
	if got := s.sample(sd, "worker", "task-1", loopRepetitiveScreen(1), "claude", at(1), 10); got.looping {
		t.Fatalf("minute 1: looping early: %+v", got)
	}
	// A fresh sampler (a re-armed wait) after the 30-minute gap.
	s2 := &loopSampler{}
	if got := s2.sample(sd, "worker", "task-1", loopRepetitiveScreen(31), "claude", at(31), 10); got.looping {
		t.Fatalf("minute 31 after a 30-minute gap: looping=%+v, want the run restarted at 31", got)
	}
	for m := 32; m <= 41; m++ {
		got := s2.sample(sd, "worker", "task-1", loopRepetitiveScreen(m), "claude", at(m), 10)
		if m < 41 && got.looping {
			t.Fatalf("minute %d: looping before the restarted run spans 10 minutes: %+v", m, got)
		}
		if m == 41 && (!got.looping || got.minutes != 10) {
			t.Fatalf("minute 41: got %+v, want looping with minutes=10 from the restarted run", got)
		}
	}
}
