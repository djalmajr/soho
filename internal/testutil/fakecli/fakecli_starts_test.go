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
	if _, _, err := procStart(); err != nil {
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
	created, err := ReadCallProcStartsWithMargin(log)
	if err != nil {
		t.Fatal(err)
	}
	if len(starts) != 2 || len(created) != 2 {
		t.Fatalf("starts = %d, created = %d, want two of each", len(starts), len(created))
	}
	for i := range created {
		if created[i].At.IsZero() {
			t.Fatalf("call %d recorded no creation instant: %v", i, created)
		}
		if created[i].Margin <= 0 {
			t.Fatalf("call %d recorded no creation margin: %v", i, created[i])
		}
		// The kernel stamps the creation at fork, which precedes Main. The
		// reading's own margin, rather than a platform constant, is the slack.
		if created[i].At.After(starts[i].Add(created[i].Margin)) {
			t.Errorf("call %d: creation %s is after the Main time %s (margin %s)", i, created[i].At, starts[i], created[i].Margin)
		}
		// The run window widens by the same recorded margin on both sides.
		if created[i].At.Before(before.Add(-created[i].Margin)) || created[i].At.After(after.Add(created[i].Margin)) {
			t.Errorf("call %d: creation %s outside the run window %v .. %v (margin %s)", i, created[i].At, before, after, created[i].Margin)
		}
	}
	// Use the widest possible ordering allowed by both readings: the latest
	// second instant must follow the earliest first instant.
	if !created[1].At.Add(created[1].Margin).After(created[0].At.Add(-created[0].Margin)) {
		t.Errorf("creations = %v, %v, want increasing within their recorded margins", created[0], created[1])
	}
	// The widest possible gap is the raw gap plus both reading margins; a
	// shorter maximum cannot satisfy the original 120 ms delay bound.
	gap := created[1].At.Sub(created[0].At) + created[0].Margin + created[1].Margin
	if gap < 120*time.Millisecond {
		t.Errorf("second creation %v after the first, want at least its 120 ms delay (widest gap %s)", created[1].At, gap)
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
	records, err := ReadCallProcStartsWithMargin(log)
	if err != nil {
		t.Fatal(err)
	}
	if len(records) != 2 || !records[0].At.IsZero() || !records[1].At.Equal(time.Unix(0, cre2)) {
		t.Fatalf("records = %v, want zero then the recorded instant", records)
	}
	if records[1].Margin != time.Duration(ProcStartResolution) {
		t.Fatalf("legacy margin = %s, want the platform minimum %s", records[1].Margin, ProcStartResolution)
	}
}

// A new starts line round-trips both the creation instant and its own margin;
// this is the reader contract used by the spawn bounds on every platform.
func TestReadCallProcStartsWithMarginRoundTrip(t *testing.T) {
	dir := t.TempDir()
	log := filepath.Join(dir, "probe.calls.jsonl")
	main := time.Now().Add(-time.Second).UnixNano()
	created := main + int64(time.Second)
	margin := 37 * time.Millisecond
	body := strconv.FormatInt(main, 10) + " " + strconv.FormatInt(created, 10) + " " + strconv.FormatInt(margin.Nanoseconds(), 10) + "\n"
	if err := os.WriteFile(log+".starts", []byte(body), 0o600); err != nil {
		t.Fatal(err)
	}
	records, err := ReadCallProcStartsWithMargin(log)
	if err != nil {
		t.Fatal(err)
	}
	if len(records) != 1 || !records[0].At.Equal(time.Unix(0, created)) || records[0].Margin != margin {
		t.Fatalf("records = %v, want creation %s with margin %s", records, time.Unix(0, created), margin)
	}
}

// recordStart is the production writer; this round-trip proves that it does
// not silently drop a margin that differs from the platform minimum.
func TestRecordStartPersistsCreationMargin(t *testing.T) {
	log := filepath.Join(t.TempDir(), "probe.calls.jsonl")
	started := time.Now()
	created := started.Add(-time.Second)
	margin := 37 * time.Millisecond
	recordStart(log, started, created, margin)
	records, err := ReadCallProcStartsWithMargin(log)
	if err != nil {
		t.Fatal(err)
	}
	if len(records) != 1 || !records[0].At.Equal(created) || records[0].Margin != margin {
		t.Fatalf("records = %v, want creation %s with margin %s", records, created, margin)
	}
}
