package queue

import (
	"bytes"
	"encoding/json"
	"math"
	"strings"
	"testing"
	"time"
)

func int64Ptr(v int64) *int64 { return &v }

func seenHolder(now time.Time, memGuess, coresGuess bool, peak *int64, cores *float64, at time.Time) Holder {
	return Holder{
		Ticket: Ticket{
			PID: 42, Label: "job", WeightMemoryBytes: 4 << 30, WeightCores: 4,
			WeightMemoryGuess: memGuess, WeightCoresGuess: coresGuess,
		},
		Since:         now.Add(-10 * time.Minute),
		SeenPeakBytes: peak,
		SeenCores:     cores,
		SeenAt:        at,
		Held:          true,
	}
}

// E1: a guessed weight shrinks to 1.5 times what the job showed,
// floored at 1 GiB or 1 core; only the guessed dimensions move.
func TestSeenHolderWeightShrinksPerDimension(t *testing.T) {
	now := time.Now().UTC()
	at := now.Add(-30 * time.Second)
	cases := []struct {
		name          string
		mem, cores    bool
		peak          *int64
		coresSeen     *float64
		wantMem, want float64
		wantMemBytes  int64
	}{
		{"both", true, true, int64Ptr(1 << 30), float64Ptr(0.8), 0, 0, 3 << 29},
		{"memory only", true, false, int64Ptr(1 << 30), float64Ptr(0.8), 0, 0, 3 << 29},
		{"cores only", false, true, int64Ptr(1 << 30), float64Ptr(0.8), 0, 0, 4 << 30},
		{"floor", true, true, int64Ptr(256 << 20), float64Ptr(0.1), 0, 0, 1 << 30},
	}
	for _, tc := range cases {
		mem, cores := holderWeight(seenHolder(now, tc.mem, tc.cores, tc.peak, tc.coresSeen, at), now)
		if mem != tc.wantMemBytes {
			t.Errorf("%s: memory=%d, want %d", tc.name, mem, tc.wantMemBytes)
		}
		wantCores := 4.0
		if tc.cores {
			wantCores = 1.2
			if tc.name == "floor" {
				wantCores = 1.0
			}
		}
		if math.Abs(cores-wantCores) > 1e-9 {
			t.Errorf("%s: cores=%v, want %v", tc.name, cores, wantCores)
		}
	}
	// A peak that grows again counts for more, capped at the ticket.
	mem, _ := holderWeight(seenHolder(now, true, false, int64Ptr(3<<30), nil, at), now)
	if mem != 4<<30 {
		t.Fatalf("growing peak: memory=%d, want capped at 4 GiB", mem)
	}
}

// E3: a measured or declared weight (no guess flag) never shrinks.
func TestSeenHolderWeightMeasuredNeverShrinks(t *testing.T) {
	now := time.Now().UTC()
	mem, cores := holderWeight(seenHolder(now, false, false, int64Ptr(1<<20), float64Ptr(0.1), now.Add(-30*time.Second)), now)
	if mem != 4<<30 || cores != 4 {
		t.Fatalf("measured: %d, %v, want 4 GiB, 4", mem, cores)
	}
}

// E4: before 5 minutes, with no published value, with a stale one
// and with one from the future by more than 2 minutes: full weight.
func TestSeenHolderWeightFreshness(t *testing.T) {
	now := time.Now().UTC()
	base := seenHolder(now, true, true, int64Ptr(1<<20), float64Ptr(0.1), now.Add(-30*time.Second))
	// Before 5 minutes.
	young := base
	young.Since = now.Add(-4 * time.Minute)
	if mem, cores := holderWeight(young, now); mem != 4<<30 || cores != 4 {
		t.Fatalf("young: %d, %v, want full weight", mem, cores)
	}
	// No published value.
	none := base
	none.SeenAt, none.SeenPeakBytes, none.SeenCores = time.Time{}, nil, nil
	if mem, cores := holderWeight(none, now); mem != 4<<30 || cores != 4 {
		t.Fatalf("no seen: %d, %v, want full weight", mem, cores)
	}
	// Stale by 3 minutes.
	stale := base
	stale.SeenAt = now.Add(-3 * time.Minute)
	if mem, cores := holderWeight(stale, now); mem != 4<<30 || cores != 4 {
		t.Fatalf("stale: %d, %v, want full weight", mem, cores)
	}
	// Future by 3 minutes.
	future := base
	future.SeenAt = now.Add(3 * time.Minute)
	if mem, cores := holderWeight(future, now); mem != 4<<30 || cores != 4 {
		t.Fatalf("future: %d, %v, want full weight", mem, cores)
	}
	// Future by 1 minute still counts (only more than 2m is out).
	future1 := base
	future1.SeenAt = now.Add(time.Minute)
	if mem, _ := holderWeight(future1, now); mem != 1<<30 {
		t.Fatalf("future by 1m: memory=%d, want floored counted weight", mem)
	}
}

// Hostile published values count as not published, per dimension.
func TestSeenHolderWeightHostileValues(t *testing.T) {
	now := time.Now().UTC()
	at := now.Add(-30 * time.Second)
	mem, cores := holderWeight(seenHolder(now, true, true, int64Ptr(-1), float64Ptr(math.NaN()), at), now)
	if mem != 4<<30 || cores != 4 {
		t.Fatalf("negative/NaN: %d, %v, want full weight", mem, cores)
	}
	mem, cores = holderWeight(seenHolder(now, true, true, int64Ptr(1<<62+1), float64Ptr(2e6), at), now)
	if mem != 4<<30 || cores != 4 {
		t.Fatalf("enormous: %d, %v, want full weight", mem, cores)
	}
	// One hostile dimension leaves the other to shrink.
	mem, cores = holderWeight(seenHolder(now, true, true, int64Ptr(1<<30), float64Ptr(math.Inf(1)), at), now)
	if mem != 3<<29 || cores != 4 {
		t.Fatalf("one hostile: %d, %v, want 1.5 GiB, 4", mem, cores)
	}
}

func TestSeenGuessFromRecord(t *testing.T) {
	if mem, cores := guessFromRecord(nil, 0, 0); !mem || !cores {
		t.Fatalf("no record: %v %v, want both guesses", mem, cores)
	}
	if mem, cores := guessFromRecord(nil, 1<<30, 0); mem || !cores {
		t.Fatalf("declared memory: %v %v, want only cores guess", mem, cores)
	}
	if mem, cores := guessFromRecord(nil, 0, 2); !mem || cores {
		t.Fatalf("declared cores: %v %v, want only memory guess", mem, cores)
	}
	pass := &weightRecord{Runs: []weightRun{{Exit: 0}}}
	if mem, cores := guessFromRecord(pass, 0, 0); mem || cores {
		t.Fatalf("passing run: %v %v, want no guess", mem, cores)
	}
	failOnly := &weightRecord{Runs: []weightRun{{Exit: 1}}}
	if mem, cores := guessFromRecord(failOnly, 0, 0); !mem || !cores {
		t.Fatalf("failures only: %v %v, want both guesses", mem, cores)
	}
}

// E8: guess flags round-trip through ticket JSON; an older record
// without them reads as not a guess.
func TestSeenTicketGuessRoundTrip(t *testing.T) {
	tk := Ticket{Priority: PriorityNormal, Arrival: time.Now().UTC(), PID: 7, WeightMemoryGuess: true, WeightCoresGuess: false}
	data, err := json.Marshal(ticketFromTicket(tk))
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(data), `"weight_memory_guess":true`) || strings.Contains(string(data), "weight_cores_guess") {
		t.Fatalf("ticket JSON=%s, want only weight_memory_guess", data)
	}
	var rec ticketJSON
	if err := json.Unmarshal(data, &rec); err != nil {
		t.Fatal(err)
	}
	got := rec.toTicket("n", "")
	if !got.WeightMemoryGuess || got.WeightCoresGuess {
		t.Fatalf("round trip guesses=%v %v, want true false", got.WeightMemoryGuess, got.WeightCoresGuess)
	}
	var old ticketJSON
	if err := json.Unmarshal([]byte(`{"priority":2,"arrival_ns":1,"pid":7}`), &old); err != nil {
		t.Fatal(err)
	}
	if old.toTicket("n", "").WeightMemoryGuess || old.toTicket("n", "").WeightCoresGuess {
		t.Fatal("older ticket read as a guess")
	}
}

func TestSeenParseHolderSeenHostile(t *testing.T) {
	rec := holderJSON{
		SeenPeakBytes: json.RawMessage("-5"),
		SeenCores:     json.RawMessage("NaN"),
		SeenAtNS:      json.RawMessage("abc"),
	}
	if peak, cores, at := parseHolderSeen(rec); peak != nil || cores != nil || !at.IsZero() {
		t.Fatalf("hostile seen: %+v %+v %v, want all absent", peak, cores, at)
	}
	rec = holderJSON{
		SeenPeakBytes: json.RawMessage("268435456"),
		SeenCores:     json.RawMessage("0.25"),
		SeenAtNS:      json.RawMessage("1700000000000000000"),
	}
	peak, cores, at := parseHolderSeen(rec)
	if peak == nil || *peak != 268435456 || cores == nil || *cores != 0.25 || at.UnixNano() != 1700000000000000000 {
		t.Fatalf("good seen: %+v %+v %v", peak, cores, at)
	}
}

// E7: status shows the counted weight only for a job that counts
// for less, in text and in --json.
func TestSeenStatusCountedWeight(t *testing.T) {
	now := time.Now().UTC()
	shrunk := seenHolder(now, true, true, int64Ptr(1<<30), float64Ptr(0.8), now.Add(-30*time.Second))
	plain := seenHolder(now, false, false, nil, nil, time.Time{})
	plain.Ticket.PID = 43
	plain.Ticket.Label = "plain"
	old := seenHolder(now, false, false, nil, nil, time.Time{})
	old.Ticket.PID = 44
	old.Ticket.Label = "old"
	snap := Snapshot{Holders: []Holder{shrunk, plain, old}}
	doc := buildStatus(snap, now, RunConfig{Slots: 3}, MachineState{}, capacity{}, nil, nil)
	if len(doc.Holders) != 3 {
		t.Fatalf("holders=%+v, want 3", doc.Holders)
	}
	if doc.Holders[0].CountedMemoryBytes == nil || *doc.Holders[0].CountedMemoryBytes != 3<<29 ||
		doc.Holders[0].CountedCores == nil || math.Abs(*doc.Holders[0].CountedCores-1.2) > 1e-9 {
		t.Fatalf("shrunk holder=%+v, want counted 1.5 GiB, 1.2 cores", doc.Holders[0])
	}
	if doc.Holders[1].CountedMemoryBytes != nil || doc.Holders[1].CountedCores != nil ||
		doc.Holders[2].CountedMemoryBytes != nil || doc.Holders[2].CountedCores != nil {
		t.Fatalf("non-shrunk holders carry counted fields: %+v %+v", doc.Holders[1], doc.Holders[2])
	}
	data, _ := json.Marshal(doc)
	if !strings.Contains(string(data), `"counted_memory_bytes":1610612736`) || strings.Count(string(data), "counted_memory_bytes") != 1 {
		t.Fatalf("JSON=%s, want exactly one counted_memory_bytes", data)
	}
	var out bytes.Buffer
	if code := writeStatusText(&out, snap, now, RunConfig{Slots: 3}, MachineState{}, capacity{}, nil, nil); code != 0 {
		t.Fatalf("writeStatusText=%d", code)
	}
	if !strings.Contains(out.String(), "1.5 GB, 1.2 cores (guess 4.0 GB, 4.0 cores)") {
		t.Fatalf("text=%q, want counted weight with guess", out.String())
	}
}

func cpuProc(pid, ppid, pgid int, rss int64, cpu uint64) procInfo {
	c := cpu
	return procInfo{PID: pid, PPID: ppid, PGID: pgid, RSS: rss, Start: "a", CPU: &c}
}

// E6/E2: cores are the highest average over a 60s window; a later
// quiet window does not lower the peak, and ticks going back count
// as zero.
func TestSeenSamplerCoresWindow(t *testing.T) {
	cur := time.Now().UTC()
	s := newUsageSampler(10, false, scriptedReader(
		[]procInfo{cpuProc(10, 1, 10, 100, 0)},
		[]procInfo{cpuProc(10, 1, 10, 100, 3000)},  // 30s in 60s
		[]procInfo{cpuProc(10, 1, 10, 100, 3000)},  // quiet window: 0
		[]procInfo{cpuProc(10, 1, 10, 100, 3000)},  // quiet window: 0
		[]procInfo{cpuProc(10, 1, 10, 100, 12000)}, // 90s in 60s: 1.5
	), time.Hour)
	s.now = func() time.Time { return cur }
	s.sample()
	cur = cur.Add(30 * time.Second)
	s.sample()
	if s.hasCores {
		t.Fatal("window closed before 60s")
	}
	cur = cur.Add(30 * time.Second)
	s.sample()
	if !s.hasCores || s.peakCores != 0.5 {
		t.Fatalf("after first window peakCores=%v has=%v, want 0.5", s.peakCores, s.hasCores)
	}
	cur = cur.Add(60 * time.Second)
	s.sample()
	if s.peakCores != 0.5 {
		t.Fatalf("quiet window lowered peak: %v, want 0.5", s.peakCores)
	}
	cur = cur.Add(60 * time.Second)
	s.sample()
	if s.peakCores != 1.5 {
		t.Fatalf("busy window: peakCores=%v, want 1.5", s.peakCores)
	}

	// A child that worked for two windows ends, and its parent waits
	// for it: all its time moves to the parent. It counts one time.
	child := newUsageSampler(10, false, scriptedReader(
		[]procInfo{cpuProc(10, 1, 10, 100, 0), cpuProc(11, 10, 10, 100, 0)},
		[]procInfo{cpuProc(10, 1, 10, 100, 0), cpuProc(11, 10, 10, 100, 6000)},
		[]procInfo{cpuProc(10, 1, 10, 100, 0), cpuProc(11, 10, 10, 100, 12000)},
		[]procInfo{cpuProc(10, 1, 10, 100, 13000)},
	), time.Hour)
	child.now = func() time.Time { return cur }
	for i := 0; i < 4; i++ {
		child.sample()
		cur = cur.Add(60 * time.Second)
	}
	if child.peakCores != 1 {
		t.Fatalf("child waited for: peakCores=%v, want 1", child.peakCores)
	}

	// A child born and waited for between two readings counts too.
	born := newUsageSampler(10, false, scriptedReader(
		[]procInfo{cpuProc(10, 1, 10, 100, 0)},
		[]procInfo{cpuProc(10, 1, 10, 100, 9000), cpuProc(12, 10, 10, 100, 3000)},
	), time.Hour)
	born.now = func() time.Time { return cur }
	born.sample()
	cur = cur.Add(60 * time.Second)
	born.sample()
	if born.peakCores != 2 {
		t.Fatalf("new child: peakCores=%v, want 2", born.peakCores)
	}

	// Ticks going back count as zero.
	s2 := newUsageSampler(10, false, scriptedReader(
		[]procInfo{cpuProc(10, 1, 10, 100, 1000)},
		[]procInfo{cpuProc(10, 1, 10, 100, 0)},
	), time.Hour)
	s2.now = func() time.Time { return cur }
	s2.sample()
	cur = cur.Add(60 * time.Second)
	s2.sample()
	if !s2.hasCores || s2.peakCores != 0 {
		t.Fatalf("ticks back: peakCores=%v has=%v, want 0", s2.peakCores, s2.hasCores)
	}
}

// Unknown processor time (macOS) never produces cores, while the
// memory peak still folds.
func TestSeenSamplerUnknownCores(t *testing.T) {
	cur := time.Now().UTC()
	s := newUsageSampler(10, false, scriptedReader(
		[]procInfo{{PID: 10, PPID: 1, PGID: 10, RSS: 100, Start: "a"}},
		[]procInfo{{PID: 10, PPID: 1, PGID: 10, RSS: 200, Start: "a"}},
	), time.Hour)
	s.now = func() time.Time { return cur }
	s.sample()
	cur = cur.Add(time.Minute)
	s.sample()
	if s.hasCores {
		t.Fatal("cores known without processor time")
	}
	if _, cores := s.seenSnapshot(); cores != nil {
		t.Fatalf("seenSnapshot cores=%v, want nil", cores)
	}
	if s.peak != 200 {
		t.Fatalf("peak=%d, want 200", s.peak)
	}
}

// Publishing fires at 5 minutes and then every 30 seconds.
func TestSeenSamplerPublishTiming(t *testing.T) {
	start := time.Now().UTC()
	cur := start
	type pub struct {
		peak  int64
		cores *float64
		at    time.Time
	}
	var pubs []pub
	s := newUsageSampler(10, false, scriptedReader(
		[]procInfo{{PID: 10, PPID: 1, PGID: 10, RSS: 100, Start: "a"}},
	), time.Hour)
	s.now = func() time.Time { return cur }
	s.seenStart = start
	s.seenPublish = func(peak int64, cores *float64, at time.Time) {
		pubs = append(pubs, pub{peak, cores, at})
	}
	s.sample()
	cur = start.Add(4*time.Minute + 59*time.Second)
	s.sample()
	if len(pubs) != 0 {
		t.Fatalf("published before 5m: %v", pubs)
	}
	cur = start.Add(5 * time.Minute)
	s.sample()
	if len(pubs) != 1 || pubs[0].peak != 100 {
		t.Fatalf("at 5m: pubs=%v, want one with peak 100", pubs)
	}
	cur = start.Add(5*time.Minute + 29*time.Second)
	s.sample()
	if len(pubs) != 1 {
		t.Fatalf("published before 30s cadence: %v", pubs)
	}
	cur = start.Add(5*time.Minute + 30*time.Second)
	s.sample()
	if len(pubs) != 2 {
		t.Fatalf("at 30s cadence: pubs=%v, want two", pubs)
	}
}
