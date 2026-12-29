package queue

import (
	"errors"
	"testing"
	"time"
)

func scriptedReader(tables ...[]procInfo) procReader {
	i := 0
	return func() ([]procInfo, error) {
		if i >= len(tables) {
			return tables[len(tables)-1], nil
		}
		t := tables[i]
		i++
		return t, nil
	}
}

func samplerPeak(tables ...[]procInfo) int64 {
	s := newUsageSampler(10, false, scriptedReader(tables...), time.Hour)
	for range tables {
		s.sample()
	}
	return s.peak
}

// E1: descendants count toward the peak, unrelated PIDs do not.
func TestSamplerCountsDescendantsOnly(t *testing.T) {
	got := samplerPeak(
		[]procInfo{
			{PID: 10, PPID: 1, PGID: 10, RSS: 100, Start: "a"},
			{PID: 11, PPID: 10, PGID: 10, RSS: 200, Start: "b"},
			{PID: 12, PPID: 11, PGID: 10, RSS: 50, Start: "c"},
			{PID: 99, PPID: 1, PGID: 99, RSS: 9999, Start: "z"},
		},
	)
	if got != 350 {
		t.Fatalf("peak=%d, want 350 (root + descendants, not the stranger)", got)
	}
}

// Background mode: every process of the group counts, even one that
// is not a descendant.
func TestSamplerBackgroundCountsWholeGroup(t *testing.T) {
	s := newUsageSampler(10, true, scriptedReader(
		[]procInfo{
			{PID: 10, PPID: 1, PGID: 10, RSS: 100, Start: "a"},
			{PID: 20, PPID: 1, PGID: 10, RSS: 25, Start: "s"},
			{PID: 30, PPID: 1, PGID: 30, RSS: 9999, Start: "z"},
		},
	), time.Hour)
	s.sample()
	if s.peak != 125 {
		t.Fatalf("peak=%d, want 125 (group members, not other groups)", s.peak)
	}
}

// F4: a descendant counts even when its start is another than the
// one seen before: a build that starts many short processes reuses
// a PID inside its own tree.
func TestSamplerDescendantCountsOnReusedPID(t *testing.T) {
	s := newUsageSampler(10, false, scriptedReader(
		[]procInfo{
			{PID: 10, PPID: 1, PGID: 10, RSS: 100, Start: "a"},
			{PID: 11, PPID: 10, PGID: 10, RSS: 200, Start: "b"},
		},
		[]procInfo{
			{PID: 10, PPID: 1, PGID: 10, RSS: 100, Start: "a"},
			{PID: 11, PPID: 10, PGID: 77, RSS: 200, Start: "DIFFERENT"}, // reused PID, still a descendant
		},
	), time.Hour)
	s.sample()
	if s.peak != 300 {
		t.Fatalf("after first sample peak=%d, want 300", s.peak)
	}
	s.sample()
	seen, ok := s.seen[11]
	if !ok || seen.start != "DIFFERENT" {
		t.Fatalf("seen[11]=%+v ok=%v, want the reused descendant counted with its new start", seen, ok)
	}
}

// F4.1: a stranger with the PID of a seen process and the group of
// the shell, in foreground mode, does not count; the same start
// keeps it counting.
func TestSamplerStrangerDoesNotCount(t *testing.T) {
	s := newUsageSampler(10, false, scriptedReader(
		[]procInfo{
			{PID: 10, PPID: 1, PGID: 10, RSS: 100, Start: "a"},
			{PID: 11, PPID: 10, PGID: 10, RSS: 200, Start: "b"},
		},
		[]procInfo{
			{PID: 10, PPID: 1, PGID: 10, RSS: 100, Start: "a"},
			{PID: 11, PPID: 1, PGID: 99, RSS: 200, Start: "DIFFERENT"}, // a stranger, shell's group
		},
		[]procInfo{
			{PID: 10, PPID: 1, PGID: 10, RSS: 100, Start: "a"},
			{PID: 11, PPID: 1, PGID: 99, RSS: 200, Start: "b"}, // same start as the first sample
		},
	), time.Hour)
	s.sample()
	s.sample()
	if _, ok := s.seen[11]; ok {
		t.Fatal("seen kept a stranger with a different start and the shell's group")
	}
	// A same-start sighting is counted again only through the
	// descendant/group rules: it is neither, so it stays out.
	s.sample()
	if _, ok := s.seen[11]; ok {
		t.Fatal("seen kept a non-descendant with a start seen two samples ago")
	}
}

// E1.1: a descendant whose parent ended (reparented to 1) keeps
// counting while it has the same start.
func TestSamplerSeenKeepsOrphan(t *testing.T) {
	s := newUsageSampler(10, false, scriptedReader(
		[]procInfo{
			{PID: 10, PPID: 1, PGID: 10, RSS: 100, Start: "a"},
			{PID: 11, PPID: 10, PGID: 10, RSS: 200, Start: "b"},
		},
		[]procInfo{
			{PID: 11, PPID: 1, PGID: 55, RSS: 200, Start: "b"}, // parent gone, same start
		},
	), time.Hour)
	s.sample()
	s.sample()
	if s.peak != 300 {
		t.Fatalf("peak=%d, want 300 (orphan with same start keeps counting)", s.peak)
	}
}

// A reading error drops the sample and changes nothing.
func TestSamplerReaderErrorDropsSample(t *testing.T) {
	calls := 0
	s := newUsageSampler(10, false, func() ([]procInfo, error) {
		calls++
		if calls == 2 {
			return nil, errors.New("ps missing")
		}
		return []procInfo{{PID: 10, PPID: 1, PGID: 10, RSS: 100, Start: "a"}}, nil
	}, time.Hour)
	s.sample()
	s.sample()
	if s.peak != 100 {
		t.Fatalf("peak=%d, want 100", s.peak)
	}
}

// stop waits at most sampleStopWait for a sampler stuck in a read.
func TestSamplerStopIsBounded(t *testing.T) {
	old := sampleStopWait
	sampleStopWait = 100 * time.Millisecond
	t.Cleanup(func() { sampleStopWait = old })
	release := make(chan struct{})
	s := newUsageSampler(10, false, func() ([]procInfo, error) {
		<-release
		return []procInfo{{PID: 10, PPID: 1, PGID: 10, RSS: 42, Start: "a"}}, nil
	}, time.Hour)
	s.start()
	started := time.Now()
	peak := s.stop()
	if d := time.Since(started); d > time.Second {
		t.Fatalf("stop took %v, want at most about 100ms bound plus slack", d)
	}
	if peak != 0 {
		t.Fatalf("peak=%d, want 0 (the read never returned)", peak)
	}
	close(release)
}

func TestParseMemoryValue(t *testing.T) {
	for _, tc := range []struct {
		v    string
		want int64
	}{
		{"1M", 1 << 20}, {"6G", 6 << 30}, {"1024G", 1024 << 30}, {"1048576M", 1024 << 30},
	} {
		if got, problem := parseMemoryValue(tc.v); problem != "" || got != tc.want {
			t.Fatalf("parseMemoryValue(%q) = %d, %q, want %d", tc.v, got, problem, tc.want)
		}
	}
	for _, v := range []string{"6", "0M", "0G", "1025G", "1048577M", "1.5G", "-1G", "6g", "6m", "", "M", "G", "1T", " 6G", "6G ", "8589934592G", "17179869184G", "9223372036854775807M"} {
		if got, problem := parseMemoryValue(v); problem == "" {
			t.Fatalf("parseMemoryValue(%q) = %d, want a problem", v, got)
		}
	}
	if _, problem := parseMemoryValue("6"); problem != `invalid --memory "6": must be a whole number followed by M or G, from 1M to 1024G` {
		t.Fatalf("problem=%q, want the exact --memory text", problem)
	}
}

func TestParseCoresValue(t *testing.T) {
	for _, tc := range []struct {
		v    string
		want float64
	}{
		{"0.1", 0.1}, {"1", 1}, {"1.5", 1.5}, {"1024", 1024}, {"1024.0", 1024.0},
	} {
		if got, problem := parseCoresValue(tc.v); problem != "" || got != tc.want {
			t.Fatalf("parseCoresValue(%q) = %v, %q, want %v", tc.v, got, problem, tc.want)
		}
	}
	for _, v := range []string{"0", "0.0", "0.05", "1.25", "1024.1", "1025", "-1", ".5", "1.", "abc", "", "1,5"} {
		if got, problem := parseCoresValue(v); problem == "" {
			t.Fatalf("parseCoresValue(%q) = %v, want a problem", v, got)
		}
	}
}

// A run shorter than one second counts as one second of wall time.
func TestCoresOfShortRun(t *testing.T) {
	for _, tc := range []struct {
		wall, cpu int64
		want      float64
	}{{100, 50, 0.05}, {999, 500, 0.5}, {1000, 500, 0.5}, {2000, 3000, 1.5}, {0, 0, 0}} {
		if got := (weightRun{WallMs: tc.wall, CpuMs: tc.cpu}).coresOf(); got != tc.want {
			t.Errorf("wall %d ms, cpu %d ms: cores=%v, want %v", tc.wall, tc.cpu, got, tc.want)
		}
	}
}

func TestWeight(t *testing.T) {
	rec := &weightRecord{Schema: 1, Repo: "/r", Label: "x", Runs: []weightRun{
		{Ended: "2026-12-28T00:00:00Z", WallMs: 2000, CpuMs: 3000, PeakBytes: 100 << 20, Exit: 0},
	}}
	// No record: declared, else defaults.
	if mem, cores := Weight(nil, 6<<30, 2.5); mem != 6<<30 || cores != 2.5 {
		t.Fatalf("Weight(nil, declared) = %d, %v, want declared", mem, cores)
	}
	if mem, cores := Weight(nil, 0, 0); mem != 4<<30 || cores != 4 {
		t.Fatalf("Weight(nil, none) = %d, %v, want 4 GiB, 4", mem, cores)
	}
	if mem, cores := Weight(nil, 2<<30, 0); mem != 2<<30 || cores != 4 {
		t.Fatalf("Weight(nil, memory only) = %d, %v, want declared memory and default cores", mem, cores)
	}
	// Record: highest plus 50% (100 MiB → 150 MiB, 1.5 cores → 2.25).
	if mem, cores := Weight(rec, 0, 0); mem != 150<<20 || cores != 2.25 {
		t.Fatalf("Weight(rec) = %d, %v, want 150 MiB, 2.25", mem, cores)
	}
	// Declared above the measure wins; below it, the measure wins.
	if mem, cores := Weight(rec, 200<<20, 3); mem != 200<<20 || cores != 3 {
		t.Fatalf("Weight(rec, above) = %d, %v, want declared", mem, cores)
	}
	if mem, cores := Weight(rec, 50<<20, 1); mem != 150<<20 || cores != 2.25 {
		t.Fatalf("Weight(rec, below) = %d, %v, want measure plus 50%%", mem, cores)
	}
	// Only one declared: the other still comes from the record.
	if mem, cores := Weight(rec, 200<<20, 0); mem != 200<<20 || cores != 2.25 {
		t.Fatalf("Weight(rec, memory only) = %d, %v, want declared memory, record cores", mem, cores)
	}
}

// E5: one quick failure and no pass: the weight is the default.
// Then one pass: the weight comes from the measure.
func TestWeightOnlyFailuresIsDefault(t *testing.T) {
	failed := &weightRecord{Schema: 1, Repo: "/r", Label: "x", Runs: []weightRun{
		{Ended: "2026-12-28T00:00:00Z", WallMs: 50, CpuMs: 1, PeakBytes: 1 << 20, Exit: 1},
	}}
	if mem, cores := Weight(failed, 0, 0); mem != 4<<30 || cores != 4 {
		t.Fatalf("Weight(only failures) = %d, %v, want the default 4 GiB, 4", mem, cores)
	}
	// A declaration above the default still wins over the floor.
	if mem, cores := Weight(failed, 8<<30, 0); mem != 8<<30 || cores != 4 {
		t.Fatalf("Weight(only failures, declared) = %d, %v, want declared memory, default cores", mem, cores)
	}
	passed := &weightRecord{Schema: 1, Repo: "/r", Label: "x", Runs: []weightRun{
		{Ended: "2026-12-28T00:00:00Z", WallMs: 50, CpuMs: 1, PeakBytes: 1 << 20, Exit: 1},
		{Ended: "2026-12-28T01:00:00Z", WallMs: 2000, CpuMs: 3000, PeakBytes: 100 << 20, Exit: 0},
	}}
	if mem, cores := Weight(passed, 0, 0); mem != 150<<20 || cores != 2.25 {
		t.Fatalf("Weight(failure then pass) = %d, %v, want 150 MiB, 2.25 from the measure", mem, cores)
	}
}

// E4: eleven runs keep ten; a quick failure after a heavy run is
// dropped, a heavy failure is kept.
func TestAppendWeightRunRetention(t *testing.T) {
	rec := weightRecord{Schema: 1, Repo: "/r", Label: "x"}
	heavy := weightRun{Ended: "2026-12-28T00:00:00Z", WallMs: 5000, CpuMs: 5000, PeakBytes: 300 << 20, Exit: 0}
	rec = appendWeightRun(rec, heavy)
	for i := 0; i < 11; i++ {
		rec = appendWeightRun(rec, weightRun{Ended: "2026-12-28T00:00:00Z", WallMs: 1000, CpuMs: 100, PeakBytes: 10 << 20, Exit: 0})
	}
	if len(rec.Runs) != 10 {
		t.Fatalf("kept %d runs, want 10", len(rec.Runs))
	}
	if rec.Runs[0].PeakBytes == 300<<20 {
		t.Fatalf("oldest kept run is still the heavy one after 11 light ones, want it dropped")
	}
	// Quick failure after a heavy run changes nothing.
	before := len(rec.Runs)
	rec = appendWeightRun(rec, weightRun{Ended: "2026-12-28T00:00:00Z", WallMs: 10, CpuMs: 1, PeakBytes: 1 << 20, Exit: 1})
	if len(rec.Runs) != before || rec.Runs[len(rec.Runs)-1].PeakBytes != 10<<20 {
		t.Fatalf("quick failure entered: runs=%d last=%+v, want unchanged", len(rec.Runs), rec.Runs[len(rec.Runs)-1])
	}
	// A heavy failure (peak above all others) is kept.
	rec = appendWeightRun(rec, weightRun{Ended: "2026-12-28T00:00:00Z", WallMs: 5000, CpuMs: 100, PeakBytes: 400 << 20, Exit: 2})
	if len(rec.Runs) != before || rec.Runs[len(rec.Runs)-1].PeakBytes != 400<<20 {
		t.Fatalf("heavy failure dropped: runs=%d last=%+v, want kept", len(rec.Runs), rec.Runs[len(rec.Runs)-1])
	}
	// A first failure with no others is kept.
	first := appendWeightRun(weightRecord{Schema: 1, Repo: "/r", Label: "x"}, weightRun{Ended: "2026-12-28T00:00:00Z", WallMs: 10, CpuMs: 1, PeakBytes: 1, Exit: 1})
	if len(first.Runs) != 1 {
		t.Fatalf("first failure kept %d runs, want 1", len(first.Runs))
	}
}

func TestValidateWeightRecord(t *testing.T) {
	good := weightRecord{Schema: 1, Repo: "/r", Label: "x", Runs: []weightRun{{Ended: "2026-12-28T00:00:00Z", WallMs: 1, CpuMs: 1, PeakBytes: 1, Exit: 0}}}
	if !validateWeightRecord(good) {
		t.Fatal("good record rejected")
	}
	bad := []weightRecord{
		{Schema: 2, Repo: "/r", Label: "x", Runs: good.Runs},
		{Schema: 1, Repo: "", Label: "x", Runs: good.Runs},
		{Schema: 1, Repo: "/r", Label: "", Runs: good.Runs},
		{Schema: 1, Repo: "/r", Label: "x"},
		{Schema: 1, Repo: "/r", Label: "x", Runs: []weightRun{{Ended: "not-a-time", WallMs: 1, CpuMs: 1, PeakBytes: 1, Exit: 0}}},
		{Schema: 1, Repo: "/r", Label: "x", Runs: []weightRun{{Ended: "2026-12-28T00:00:00Z", WallMs: -1, CpuMs: 1, PeakBytes: 1, Exit: 0}}},
		{Schema: 1, Repo: "/r", Label: "x", Runs: []weightRun{{Ended: "2026-12-28T00:00:00Z", WallMs: 1, CpuMs: 1, PeakBytes: (1 << 62) + 1, Exit: 0}}},
		{Schema: 1, Repo: "/r", Label: "x", Runs: []weightRun{{Ended: "2026-12-28T00:00:00Z", WallMs: 1, CpuMs: 1, PeakBytes: 1, Exit: -1}}},
	}
	for i, rec := range bad {
		if validateWeightRecord(rec) {
			t.Fatalf("bad record %d accepted: %+v", i, rec)
		}
	}
}

func TestFormatBytesAndWall(t *testing.T) {
	if got := formatBytes(2<<30 + 1<<28); got != "2.2 GB" {
		t.Fatalf("formatBytes(2.25 GiB)=%q, want 2.2 GB", got)
	}
	if got := formatBytes(200 << 20); got != "200.0 MB" {
		t.Fatalf("formatBytes(200 MiB)=%q, want 200.0 MB", got)
	}
	if got := formatWall(250); got != "250ms" {
		t.Fatalf("formatWall(250)=%q, want 250ms", got)
	}
	if got := formatWall(4*60*1000 + 10*1000); got != "4m10s" {
		t.Fatalf("formatWall(4m10s)=%q", got)
	}
}

func TestWeightRecordName(t *testing.T) {
	if weightRecordName("/a", "x") == weightRecordName("/a", "y") {
		t.Fatal("different labels share a record name")
	}
	if weightRecordName("/a", "x") == weightRecordName("/b", "x") {
		t.Fatal("different repositories share a record name")
	}
	if got := weightRecordName("/a", "x"); len(got) != 69 || got[64:] != ".json" {
		t.Fatalf("record name=%q, want 64 hex chars + .json", got)
	}
}

func TestParseRunArgsMemoryCores(t *testing.T) {
	req, problem := parseRunArgs([]string{"run", "--memory", "6G", "--cores", "1.5", "--label", "app", "--", "npm", "test"})
	if problem != "" {
		t.Fatalf("problem=%q, want none", problem)
	}
	if req.memoryBytes != 6<<30 || req.cores != 1.5 {
		t.Fatalf("memory=%d cores=%v, want 6 GiB and 1.5", req.memoryBytes, req.cores)
	}
	if _, problem := parseRunArgs([]string{"run", "--memory=6", "--", "true"}); problem != `invalid --memory "6": must be a whole number followed by M or G, from 1M to 1024G` {
		t.Fatalf("problem=%q, want the exact --memory text", problem)
	}
	if _, problem := parseRunArgs([]string{"run", "--cores", "1.25", "--", "true"}); problem == "" {
		t.Fatal("two-decimal --cores accepted, want a problem")
	}
	if _, problem := parseRunArgs([]string{"run", "--memory"}); problem != "--memory needs a value" {
		t.Fatalf("problem=%q, want '--memory needs a value'", problem)
	}
}
