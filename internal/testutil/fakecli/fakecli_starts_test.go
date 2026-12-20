package fakecli

import (
	"os"
	"path/filepath"
	"strconv"
	"testing"
	"time"

	"github.com/djalmajr/soho/internal/platform"
)

// Mutation captured: taking the time after the rule's delay, or not recording
// it per call, breaks the origin the clamp tests measure from. The first call
// runs 120 ms, so the second one must start at least that long after it.
func TestCallStartsRecordTheStartOfEachCallInTheLogOrder(t *testing.T) {
	dir := t.TempDir()
	rules := []Rule{
		{Argv: []string{"first"}, Delay: 120},
		{Argv: []string{"second"}},
	}
	if _, err := Install(t, dir, "probe", rules); err != nil {
		t.Fatal(err)
	}
	env := waitFileEnvFor(t, dir)
	before := time.Now()
	for _, arg := range []string{"first", "second"} {
		r := platform.RunCli("probe", []string{arg}, platform.RunOptions{Env: env, Platform: platform.Current(), TimeoutMs: 30000})
		if r.Status == nil || *r.Status != 0 {
			t.Fatalf("call %s: %+v", arg, r)
		}
	}
	after := time.Now()
	log := filepath.Join(dir, "probe.calls.jsonl")
	calls, err := ReadCalls(log)
	if err != nil {
		t.Fatal(err)
	}
	starts, err := ReadCallStarts(log)
	if err != nil {
		t.Fatal(err)
	}
	if len(calls) != 2 || len(starts) != len(calls) {
		t.Fatalf("calls = %d, starts = %d, want two of each", len(calls), len(starts))
	}
	if calls[0].Argv[0] != "first" || calls[1].Argv[0] != "second" {
		t.Fatalf("log order = %v, %v, want first then second", calls[0].Argv, calls[1].Argv)
	}
	if !starts[0].Before(starts[1]) {
		t.Errorf("starts = %v, %v, want increasing", starts[0], starts[1])
	}
	if gap := starts[1].Sub(starts[0]); gap < 120*time.Millisecond {
		t.Errorf("second call started %v after the first, want at least its 120 ms delay", gap)
	}
	if starts[0].Before(before) || starts[1].After(after) {
		t.Errorf("starts %v, %v outside the run window %v .. %v", starts[0], starts[1], before, after)
	}
}

// The reader reports a missing starts file instead of returning no starts.
func TestReadCallStartsReportsAMissingFile(t *testing.T) {
	if starts, err := ReadCallStarts(filepath.Join(t.TempDir(), "none.calls.jsonl")); err == nil {
		t.Fatalf("starts = %v, want an error", starts)
	}
}

// The creation column is the OS fork stamp of the re-executed child, not a
// second Main reading: it precedes the Main time of the same call, keeps the
// call order and spans the run window like the Main times do (SOH-869).
func TestCallProcStartsRecordTheOSCreationOfEachCall(t *testing.T) {
	if _, err := procStart(); err != nil {
		t.Skipf("no process start instant on this platform: %v", err)
	}
	dir := t.TempDir()
	rules := []Rule{
		{Argv: []string{"first"}, Delay: 120},
		{Argv: []string{"second"}},
	}
	if _, err := Install(t, dir, "probe", rules); err != nil {
		t.Fatal(err)
	}
	env := waitFileEnvFor(t, dir)
	before := time.Now()
	for _, arg := range []string{"first", "second"} {
		r := platform.RunCli("probe", []string{arg}, platform.RunOptions{Env: env, Platform: platform.Current(), TimeoutMs: 30000})
		if r.Status == nil || *r.Status != 0 {
			t.Fatalf("call %s: %+v", arg, r)
		}
	}
	after := time.Now()
	log := filepath.Join(dir, "probe.calls.jsonl")
	starts, err := ReadCallStarts(log)
	if err != nil {
		t.Fatal(err)
	}
	created, err := ReadCallProcStarts(log)
	if err != nil {
		t.Fatal(err)
	}
	if len(starts) != 2 || len(created) != 2 {
		t.Fatalf("starts = %d, created = %d, want two of each", len(starts), len(created))
	}
	for i := range created {
		if created[i].IsZero() {
			t.Fatalf("call %d recorded no creation instant: %v", i, created)
		}
		// The kernel stamps the creation at fork, which precedes Main; the
		// platform's resolution (Linux ticks) is the only allowed slack.
		if created[i].After(starts[i].Add(ProcStartResolution)) {
			t.Errorf("call %d: creation %s is after the Main time %s (resolution %s)", i, created[i], starts[i], ProcStartResolution)
		}
		// The run window holds the creation within the platform's
		// resolution and nothing more: a creation placed through a
		// whole-second boot time could sit up to a second early (SOH-881).
		if created[i].Before(before.Add(-ProcStartResolution)) || created[i].After(after.Add(ProcStartResolution)) {
			t.Errorf("call %d: creation %s outside the run window %v .. %v (resolution %s)", i, created[i], before, after, ProcStartResolution)
		}
	}
	if !created[1].After(created[0]) {
		t.Errorf("creations = %v, %v, want increasing", created[0], created[1])
	}
	if gap := created[1].Sub(created[0]); gap < 120*time.Millisecond {
		t.Errorf("second creation %v after the first, want at least its 120 ms delay", gap)
	}
}

// A one-field starts line — a platform without a creation instant, or a
// fixture that appends its own — still reports the Main time, and reads as
// the zero creation instant.
func TestReadCallStartsAcceptsLinesWithoutACreationField(t *testing.T) {
	dir := t.TempDir()
	log := filepath.Join(dir, "probe.calls.jsonl")
	first := time.Now().Add(-2 * time.Second).UnixNano()
	main2 := first + int64(2*time.Second)
	cre2 := first + int64(time.Second)
	body := strconv.FormatInt(first, 10) + "\n" + strconv.FormatInt(main2, 10) + " " + strconv.FormatInt(cre2, 10) + "\n"
	if err := os.WriteFile(log+".starts", []byte(body), 0o600); err != nil {
		t.Fatal(err)
	}
	starts, err := ReadCallStarts(log)
	if err != nil {
		t.Fatal(err)
	}
	wantStarts := []time.Time{time.Unix(0, first), time.Unix(0, main2)}
	if len(starts) != 2 || !starts[0].Equal(wantStarts[0]) || !starts[1].Equal(wantStarts[1]) {
		t.Fatalf("starts = %v, want %v", starts, wantStarts)
	}
	created, err := ReadCallProcStarts(log)
	if err != nil {
		t.Fatal(err)
	}
	if len(created) != 2 || !created[0].IsZero() || !created[1].Equal(time.Unix(0, cre2)) {
		t.Fatalf("created = %v, want zero then the recorded instant", created)
	}
}
