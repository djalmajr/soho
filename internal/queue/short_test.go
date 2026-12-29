//go:build !windows

package queue

import (
	"context"
	"encoding/json"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/djalmajr/soho/internal/platform"
)

func TestShortFromRecord(t *testing.T) {
	rec := func(runs ...weightRun) *weightRecord {
		return &weightRecord{Schema: 1, Repo: "r", Label: "l", Runs: runs}
	}
	pass := func(wall int64) weightRun { return weightRun{Ended: "2026-12-28T00:00:00Z", WallMs: wall, Exit: 0} }
	fail := func(wall int64) weightRun { return weightRun{Ended: "2026-12-28T00:00:00Z", WallMs: wall, Exit: 1} }
	cases := []struct {
		name     string
		rec      *weightRecord
		declared bool
		want     bool
	}{
		{"no record, flag", nil, true, true},
		{"no record, no flag", nil, false, false},
		{"pass at exactly 60 seconds", rec(pass(60000)), false, true},
		{"pass under 60 seconds", rec(pass(1000), pass(59000)), false, true},
		{"pass over 60 seconds beats flag", rec(pass(61000)), true, false},
		{"only failures uses flag", rec(fail(10), fail(20)), true, true},
		{"only failures no flag", rec(fail(10)), false, false},
		{"long failure makes longest over", rec(pass(1000), fail(120000)), true, false},
	}
	for _, tc := range cases {
		if got := shortFromRecord(tc.rec, tc.declared); got != tc.want {
			t.Fatalf("%s: shortFromRecord=%v, want %v", tc.name, got, tc.want)
		}
	}
}

func TestUsualWallMsMedian(t *testing.T) {
	pass := func(wall int64) weightRun { return weightRun{Ended: "2026-12-28T00:00:00Z", WallMs: wall, Exit: 0} }
	fail := func(wall int64) weightRun { return weightRun{Ended: "2026-12-28T00:00:00Z", WallMs: wall, Exit: 1} }
	rec := &weightRecord{Schema: 1, Repo: "r", Label: "l", Runs: []weightRun{pass(1000), fail(9999), pass(20000), pass(100000)}}
	if got, ok := usualWallMsFromRecord(rec); !ok || got != 20000 {
		t.Fatalf("usual=%d ok=%v, want median of passing (1000,20000,100000)=20000", got, ok)
	}
	// Median, not mean: mean of 10, 20, 1000 is 343, median is 20.
	rec.Runs = []weightRun{pass(10), pass(20), pass(1000)}
	if got, ok := usualWallMsFromRecord(rec); !ok || got != 20 {
		t.Fatalf("usual=%d ok=%v, want median 20 (not mean 343)", got, ok)
	}
	rec.Runs = []weightRun{pass(10), pass(30)}
	if got, ok := usualWallMsFromRecord(rec); !ok || got != 20 {
		t.Fatalf("even usual=%d ok=%v, want mean of middles 20", got, ok)
	}
	rec.Runs = []weightRun{fail(10)}
	if _, ok := usualWallMsFromRecord(rec); ok {
		t.Fatal("only failures: want no usual")
	}
	if _, ok := usualWallMsFromRecord(nil); ok {
		t.Fatal("nil record: want no usual")
	}
}

func TestShortOrder(t *testing.T) {
	now := time.Unix(1_700_000_000, 0).UTC()
	mk := func(name string, p Priority, age time.Duration, short bool) Ticket {
		return Ticket{Name: name, Priority: p, Arrival: now.Add(-age), PID: 1, Short: short}
	}
	names := func(ts []Ticket) string {
		var out []string
		for _, tk := range ts {
			out = append(out, tk.Name)
		}
		return strings.Join(out, ",")
	}
	// Short passes a fresh long job within the same priority.
	got := Order([]Ticket{
		mk("long", PriorityNormal, 10*time.Minute, false),
		mk("short", PriorityNormal, time.Minute, true),
		mk("release-long", PriorityRelease, time.Minute, false),
	}, now, 0, 30*time.Minute)
	if names(got) != "release-long,short,long" {
		t.Fatalf("short order=%s, want release-long,short,long (priority wins, short passes long)", names(got))
	}
	// Two shorts keep arrival order.
	got = Order([]Ticket{
		mk("short-late", PriorityNormal, time.Minute, true),
		mk("short-early", PriorityNormal, 5*time.Minute, true),
	}, now, 0, 30*time.Minute)
	if names(got) != "short-early,short-late" {
		t.Fatalf("two shorts=%s, want arrival order", names(got))
	}
	// A long job waited the pressure maximum: short no longer passes it.
	for _, age := range []time.Duration{30 * time.Minute, 31 * time.Minute} {
		got = Order([]Ticket{
			mk("long", PriorityNormal, age, false),
			mk("short", PriorityNormal, time.Minute, true),
		}, now, 0, 30*time.Minute)
		if names(got) != "long,short" {
			t.Fatalf("aged long (age %s)=%s, want long,short", age, names(got))
		}
	}
	// Zero pressure maximum ages every job: nobody is passed.
	got = Order([]Ticket{
		mk("long", PriorityNormal, time.Minute, false),
		mk("short", PriorityNormal, time.Minute, true),
	}, now, 0, 0)
	if names(got) != "long,short" {
		t.Fatalf("zero pressure=%s, want long,short", names(got))
	}
}

func TestShortOrderEveryPermutation(t *testing.T) {
	now := time.Unix(1_700_000_000, 0).UTC()
	// Short early, short late, long fresh and long aged (31m > 30m
	// maximum), all normal: the first tier is short-or-aged by
	// arrival, the rest by arrival.
	base := []Ticket{
		{Name: "short-early", Priority: PriorityNormal, Arrival: now.Add(-20 * time.Minute), PID: 1, Short: true},
		{Name: "short-late", Priority: PriorityNormal, Arrival: now.Add(-time.Minute), PID: 2, Short: true},
		{Name: "long-fresh", Priority: PriorityNormal, Arrival: now.Add(-5 * time.Minute), PID: 3},
		{Name: "long-aged", Priority: PriorityNormal, Arrival: now.Add(-31 * time.Minute), PID: 4},
	}
	want := "long-aged,short-early,short-late,long-fresh"
	var permute func([]Ticket, int)
	permute = func(ts []Ticket, i int) {
		if i == len(ts) {
			got := Order(ts, now, 0, 30*time.Minute)
			var names []string
			for _, tk := range got {
				names = append(names, tk.Name)
			}
			if strings.Join(names, ",") != want {
				t.Fatalf("permutation %v sorted to %s, want %s", ts, strings.Join(names, ","), want)
			}
			return
		}
		for j := i; j < len(ts); j++ {
			ts[i], ts[j] = ts[j], ts[i]
			permute(ts, i+1)
			ts[i], ts[j] = ts[j], ts[i]
		}
	}
	permute(append([]Ticket(nil), base...), 0)
	// A short job that arrived before an aged long job stays in
	// front of it: the first tier sorts by arrival.
	got := Order([]Ticket{
		{Name: "long-aged", Priority: PriorityNormal, Arrival: now.Add(-31 * time.Minute), PID: 4},
		{Name: "short-early", Priority: PriorityNormal, Arrival: now.Add(-32 * time.Minute), PID: 1, Short: true},
	}, now, 0, 30*time.Minute)
	if got[0].Name != "short-early" {
		t.Fatalf("short before aged=%v, want short-early first", got)
	}
	// Equal arrivals: tier, then PID, then name.
	got = Order([]Ticket{
		{Name: "b-long", Priority: PriorityNormal, Arrival: now, PID: 2},
		{Name: "a-short", Priority: PriorityNormal, Arrival: now, PID: 2, Short: true},
		{Name: "c-aged", Priority: PriorityNormal, Arrival: now, PID: 1},
	}, now, 0, 0)
	if got[0].Name != "c-aged" || got[1].Name != "a-short" || got[2].Name != "b-long" {
		t.Fatalf("equal arrivals=%v, want c-aged (aged, pid 1), a-short (short), b-long", got)
	}
}

func TestShortTicketRoundTripAndHostileFields(t *testing.T) {
	qdir, _ := queueDir(t)
	o := Options{Dir: qdir, Slots: 1, Env: platform.EnvFromOS()}
	tk, err := EnqueueWith(o, PriorityNormal, "short-lbl", "proj", EnqueueSpec{Short: true, UsualWallMs: 360000})
	if err != nil {
		t.Fatal(err)
	}
	snap, err := Read(o)
	if err != nil || len(snap.Waiting) != 1 {
		t.Fatalf("Read snap=%+v err=%v, want one waiting", snap, err)
	}
	if !snap.Waiting[0].Short || snap.Waiting[0].UsualWallMs != 360000 {
		t.Fatalf("waiting ticket=%+v, want short=true usual=360000", snap.Waiting[0])
	}
	// A holder record carries the same fields.
	hold, err := Acquire(context.Background(), o, tk, 10*time.Millisecond, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = hold.Release() }()
	if !hold.Ticket.Short || hold.Ticket.UsualWallMs != 360000 {
		t.Fatalf("hold ticket=%+v, want short and usual preserved", hold.Ticket)
	}
	// Hostile field values in a foreign ticket count as absent.
	var rec ticketJSON
	if err := json.Unmarshal([]byte(`{"priority":2,"arrival_ns":1,"pid":7,"short":"yes","usual_wall_ms":-5}`), &rec); err != nil {
		t.Fatal(err)
	}
	if got := rec.toTicket("x", qdir); got.Short || got.UsualWallMs != 0 {
		t.Fatalf("hostile decode=%+v, want not short and no usual", got)
	}
	if err := json.Unmarshal([]byte(`{"priority":2,"arrival_ns":1,"pid":7,"short":true,"usual_wall_ms":99999999999999}`), &rec); err != nil {
		t.Fatal(err)
	}
	if got := rec.toTicket("x", qdir); !got.Short || got.UsualWallMs != 0 {
		t.Fatalf("out-of-range usual decode=%+v, want short and no usual", got)
	}
	// Older ticket without the fields reads as not short, no usual.
	writeTicketFile(t, qdir, Ticket{Priority: PriorityNormal, Arrival: time.Now().UTC(), PID: os.Getpid(), Label: "old"})
	snap2, err := Read(o)
	if err != nil {
		t.Fatal(err)
	}
	for _, w := range snap2.Waiting {
		if w.Label == "old" && (w.Short || w.UsualWallMs != 0) {
			t.Fatalf("old ticket=%+v, want not short and no usual", w)
		}
	}
}

func TestShortEntryStatsFromRecord(t *testing.T) {
	qdir, _ := queueDir(t)
	p := projectDir(t)
	repo := resolveRepoPath(p)
	run := func(wall int64, exit int) weightRun {
		return weightRun{Ended: "2026-12-28T00:00:00Z", WallMs: wall, CpuMs: 1, PeakBytes: 1, Exit: exit}
	}
	recordWeight(qdir, repo, "lbl", run(10000, 0))
	recordWeight(qdir, repo, "lbl", run(30000, 0))
	_, _, short, usual := entryStats(qdir, p, "lbl", 0, 0, false, 0)
	if !short || usual != 20000 {
		t.Fatalf("entryStats short=%v usual=%d, want true and median 20000", short, usual)
	}
	recordWeight(qdir, repo, "long", run(120000, 0))
	_, _, short, usual = entryStats(qdir, p, "long", 0, 0, true, 0)
	if short || usual != 120000 {
		t.Fatalf("long entryStats short=%v usual=%d, want false (record beats flag) and 120000", short, usual)
	}
	_, _, short, usual = entryStats(qdir, p, "missing", 0, 0, true, 0)
	if !short || usual != 0 {
		t.Fatalf("missing entryStats short=%v usual=%d, want flag and no usual", short, usual)
	}
}

func TestShortPassingStopsAtPressureMax(t *testing.T) {
	qdir, o := queueDir(t)
	o.Slots = 2
	base := time.Unix(1_700_000_000, 0).UTC()
	nowOpts := func(at time.Time) Options {
		return Options{Dir: qdir, Slots: 2, Env: platform.EnvFromOS(), PressureWait: 30 * time.Minute, Now: func() time.Time { return at }}
	}
	long, err := EnqueueWith(nowOpts(base), PriorityNormal, "long", "proj", EnqueueSpec{})
	if err != nil {
		t.Fatal(err)
	}
	short, err := EnqueueWith(nowOpts(base.Add(time.Minute)), PriorityNormal, "short", "proj", EnqueueSpec{Short: true})
	if err != nil {
		t.Fatal(err)
	}
	if _, ok, err := TryAcquire(nowOpts(base.Add(time.Minute)), long); err != nil || ok {
		t.Fatalf("long before short aged: ok=%v err=%v, want blocked behind short", ok, err)
	}
	h, ok, err := TryAcquire(nowOpts(base.Add(time.Minute)), short)
	if err != nil || !ok {
		t.Fatalf("short TryAcquire ok=%v err=%v, want grant", ok, err)
	}
	if err := h.Release(); err != nil {
		t.Fatal(err)
	}
	// Clear the first long ticket so only the aged scenario remains.
	if hLong, ok, err := TryAcquire(nowOpts(base.Add(time.Minute)), long); err != nil || !ok {
		t.Fatalf("long after short released: ok=%v err=%v, want grant", ok, err)
	} else {
		_ = hLong.Release()
	}
	// Past the pressure maximum the long job is first again.
	long2, err := EnqueueWith(nowOpts(base), PriorityNormal, "long2", "proj", EnqueueSpec{})
	if err != nil {
		t.Fatal(err)
	}
	_, err = EnqueueWith(nowOpts(base.Add(time.Minute)), PriorityNormal, "short2", "proj", EnqueueSpec{Short: true})
	if err != nil {
		t.Fatal(err)
	}
	h2, ok, err := TryAcquire(nowOpts(base.Add(31*time.Minute)), long2)
	if err != nil || !ok {
		t.Fatalf("aged long TryAcquire ok=%v err=%v, want grant (short may not pass it)", ok, err)
	}
	_ = h2.Release()
}
