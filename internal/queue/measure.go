package queue

import (
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"math"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"
)

// Usage measurement for `soho queue run`: a slotted command is sampled
// while it runs, and one record per (repository, label) keeps the 10
// newest runs. Measurement never changes the command's output, exit code
// or signals: every error in the sample or the record is dropped.

// sampleInterval is how often the sampler reads the process table; a
// reading also happens once right after the command starts.
var sampleInterval = 2 * time.Second

// sampleStopWait bounds how long the end of a command waits for the
// sampler goroutine to finish.
var sampleStopWait = 200 * time.Millisecond

// beforeSamplerStopForTest, when non-nil, runs as a stop begins. Test
// seam only (tests restore it with t.Cleanup); nil in production.
var beforeSamplerStopForTest func()

// shortLimitMs is the longest kept run a record may have for the
// job to count as short: 60 seconds.
const shortLimitMs = 60_000

// maxWeightRuns is how many runs one record keeps, newest last.
const maxWeightRuns = 10

// defaultWeightMemory and defaultWeightCores are the weight of a job
// with no record and no declaration.
const (
	defaultWeightMemory = 4 << 30 // 4 GiB
	defaultWeightCores  = 4.0
)

// measureConfig carries what a slotted run records: the queue dir,
// the repository key and the label.
type measureConfig struct {
	dir   string
	repo  string
	label string
}

// weightRecordName returns the file name of the record for (repo, label):
// the hex SHA-256 of repo, a NUL byte and label, as the JSON of the
// record keeps them: a byte that is not UTF-8 becomes U+FFFD.
func weightRecordName(repo, label string) string {
	sum := sha256.Sum256([]byte(string([]rune(repo + "\x00" + label))))
	return hex.EncodeToString(sum[:]) + ".json"
}

// procInfo is one row of a process-table reading. Start is an opaque
// start identity (a starttime on Linux, the lstart on macOS); "" when
// the reader cannot tell. RSS is resident memory in bytes. CPU is the
// processor time of the process and its waited-for children in clock
// ticks of 1/100 s (Linux fields 14 to 17 of /proc/<pid>/stat), or
// nil when the reader gives no processor time: on macOS, which gives
// no processor time of finished children, it is always nil.
type procInfo struct {
	PID   int
	PPID  int
	PGID  int
	RSS   int64
	Start string
	CPU   *uint64
}

// cpuWindow is the window over which the sampler averages processor
// time into cores: a window closes at the first good reading at least
// this long after the previous one, and the cores are the processor
// time used in the window over its length.
const cpuWindow = 60 * time.Second

// cpuTicksPerSecond is the clock rate of /proc/<pid>/stat fields.
const cpuTicksPerSecond = 100

// procReader reads the whole process table. A test replaces the
// production reader with a fake one; a reader never reads a command
// line or an environment.
type procReader func() ([]procInfo, error)

type seenProc struct {
	start string
	pgid  int
}

// usageSampler tracks the peak resident memory of a command and its
// descendants, reading the process table every sampleInterval.
type usageSampler struct {
	root     int
	inGroup  bool // background mode: every process of the group counts too
	read     procReader
	interval time.Duration
	now      func() time.Time

	mu       sync.Mutex
	peak     int64
	seen     map[int]seenProc
	done     chan struct{}
	finished chan struct{}
	stopped  bool

	// Cores window: peakCores is the highest closed-window average,
	// set only once a window has closed; cpuWindowSum is the
	// processor time of the whole tree, in ticks, at its opening.
	peakCores    float64
	hasCores     bool
	cpuWindowOn  bool
	cpuWindowAt  time.Time
	cpuWindowSum uint64

	// Seen publishing: set only for a job with a guessed weight.
	// After each sample, once seenStart is seenFirstAge old and
	// then every seenInterval, seenPublish is called with the
	// snapshot. Nil in every other run.
	seenStart   time.Time
	seenLast    time.Time
	seenPublish func(peak int64, cores *float64, at time.Time)
}

func newUsageSampler(root int, inGroup bool, read procReader, interval time.Duration) *usageSampler {
	return &usageSampler{
		root:     root,
		inGroup:  inGroup,
		read:     read,
		interval: interval,
		now:      time.Now,
		seen:     map[int]seenProc{},
		done:     make(chan struct{}),
		finished: make(chan struct{}),
	}
}

// start launches the sampler goroutine: one reading at once, then one
// every interval until stop.
func (s *usageSampler) start() {
	go func() {
		defer close(s.finished)
		s.sample()
		t := time.NewTicker(s.interval)
		defer t.Stop()
		for {
			select {
			case <-s.done:
				return
			case <-t.C:
				s.sample()
			}
		}
	}()
}

// stop ends the sampler, waiting at most sampleStopWait for its
// goroutine, and returns the peak seen so far. A sample still running
// past the bound does not change the returned value.
func (s *usageSampler) stop() int64 {
	if beforeSamplerStopForTest != nil {
		beforeSamplerStopForTest()
	}
	s.mu.Lock()
	if s.stopped {
		peak := s.peak
		s.mu.Unlock()
		return peak
	}
	s.stopped = true
	s.mu.Unlock()
	close(s.done)
	select {
	case <-s.finished:
	case <-time.After(sampleStopWait):
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.peak
}

// sample takes one reading and folds it into the peak. Any error in
// the reading drops the whole sample.
func (s *usageSampler) sample() {
	entries, err := s.read()
	if err != nil {
		return
	}
	byPID := make(map[int]procInfo, len(entries))
	children := make(map[int][]int)
	for _, e := range entries {
		byPID[e.PID] = e
		if e.PPID != 0 {
			children[e.PPID] = append(children[e.PPID], e.PID)
		}
	}
	// Descendants of the command, by parent chain.
	counted := map[int]bool{}
	if _, ok := byPID[s.root]; ok {
		stack := []int{s.root}
		counted[s.root] = true
		for len(stack) > 0 {
			pid := stack[len(stack)-1]
			stack = stack[:len(stack)-1]
			for _, kid := range children[pid] {
				if !counted[kid] {
					counted[kid] = true
					stack = append(stack, kid)
				}
			}
		}
	}
	// Background mode: every process of the command's group counts too.
	if s.inGroup {
		for _, e := range entries {
			if e.PGID == s.root {
				counted[e.PID] = true
			}
		}
	}
	// A PID that is a descendant now, or a member of the group in
	// background mode, counts even when its start is another than
	// the one seen before: a build that starts many short processes
	// reuses a PID inside its own tree. The start and the group of
	// a seen PID decide only for a PID in neither of those.
	s.mu.Lock()
	for pid, prev := range s.seen {
		if counted[pid] {
			continue
		}
		e, ok := byPID[pid]
		if !ok {
			continue
		}
		sameStart := e.Start != "" && prev.start != "" && e.Start == prev.start
		if sameStart || e.PGID == prev.pgid {
			counted[pid] = true
		}
	}
	s.mu.Unlock()
	var sum int64
	seen := make(map[int]seenProc, len(counted))
	for pid := range counted {
		e, ok := byPID[pid]
		if !ok || e.RSS < 0 {
			continue
		}
		if sum > math.MaxInt64-e.RSS {
			sum = math.MaxInt64
		} else {
			sum += e.RSS
		}
		seen[pid] = seenProc{start: e.Start, pgid: e.PGID}
	}
	// Processor time of the counted tree, when the reader gives
	// it: a window opens at the first good reading and closes at
	// the first good reading at least cpuWindow later. The time
	// used is the difference of the sums of the whole tree, never
	// of each process: when a child ends and its parent waits for
	// it, all its time moves to the parent, and a difference by
	// process would count it again. A sum that went down (a process
	// left the tree) counts as zero. Readings with no processor time
	// at all (macOS) touch no window.
	var cpuSum uint64
	cpuKnown := false
	for pid := range counted {
		if e, ok := byPID[pid]; ok && e.CPU != nil {
			cpuKnown = true
			if cpuSum > math.MaxUint64-*e.CPU {
				cpuSum = math.MaxUint64
			} else {
				cpuSum += *e.CPU
			}
		}
	}
	now := s.now()
	s.mu.Lock()
	if sum > s.peak {
		s.peak = sum
	}
	s.seen = seen
	if cpuKnown {
		elapsed := now.Sub(s.cpuWindowAt)
		switch {
		case !s.cpuWindowOn:
			s.cpuWindowOn = true
			s.cpuWindowAt, s.cpuWindowSum = now, cpuSum
		case elapsed >= cpuWindow:
			used := 0.0
			if cpuSum > s.cpuWindowSum {
				used = float64(cpuSum-s.cpuWindowSum) / cpuTicksPerSecond
			}
			if avg := used / elapsed.Seconds(); !s.hasCores || avg > s.peakCores {
				s.peakCores = avg
				s.hasCores = true
			}
			s.cpuWindowAt, s.cpuWindowSum = now, cpuSum
		}
	}
	s.mu.Unlock()
	s.maybePublishSeen()
}

// seenSnapshot returns the peak memory and, when a cores window has
// closed, the highest window average as a copy. The cores pointer is
// nil when the cores are unknown.
func (s *usageSampler) seenSnapshot() (int64, *float64) {
	s.mu.Lock()
	defer s.mu.Unlock()
	var cores *float64
	if s.hasCores {
		v := s.peakCores
		cores = &v
	}
	return s.peak, cores
}

// maybePublishSeen publishes the snapshot once seenStart is
// seenFirstAge old and then every seenInterval. It runs in the
// sampler goroutine after each sample, so the writer ends with
// the sampler; a publish in progress is held back by the Hold's
// mutex when Release lands, and a publish after Release sees the
// released mark and drops.
func (s *usageSampler) maybePublishSeen() {
	if s.seenPublish == nil || s.seenStart.IsZero() {
		return
	}
	now := s.now()
	if now.Before(s.seenStart.Add(seenFirstAge)) {
		return
	}
	if !s.seenLast.IsZero() && now.Before(s.seenLast.Add(seenInterval)) {
		return
	}
	s.mu.Lock()
	if s.stopped {
		s.mu.Unlock()
		return
	}
	s.seenLast = now
	s.mu.Unlock()
	peak, cores := s.seenSnapshot()
	s.seenPublish(peak, cores, now)
}

// weightRun is one measured run of a command.
type weightRun struct {
	Ended     string `json:"ended"` // RFC 3339, UTC
	WallMs    int64  `json:"wall_ms"`
	CpuMs     int64  `json:"cpu_ms"`
	PeakBytes int64  `json:"peak_bytes"`
	Exit      int    `json:"exit"`
}

// coresOf is the processor time over the wall time, with the wall time
// never less than one second.
func (r weightRun) coresOf() float64 {
	wall := r.WallMs
	if wall < 1000 {
		wall = 1000
	}
	return float64(r.CpuMs) / float64(wall)
}

// weightRecord is one kept history of (repository, label): the newest
// run last.
type weightRecord struct {
	Schema int         `json:"schema"`
	Repo   string      `json:"repo"`
	Label  string      `json:"label"`
	Runs   []weightRun `json:"runs"`
}

// appendWeightRun folds run into rec and returns the kept record. A
// run that did not end with 0 is kept only when its peak or its cores
// are above all the others, so ten quick failures do not make a heavy
// job look light. Only the newest maxWeightRuns runs stay.
func appendWeightRun(rec weightRecord, run weightRun) weightRecord {
	if run.Exit != 0 && len(rec.Runs) > 0 {
		// Above all the others: above the strongest other, in peak
		// or in cores.
		maxPeak, maxCores := int64(0), 0.0
		for _, other := range rec.Runs {
			if other.PeakBytes > maxPeak {
				maxPeak = other.PeakBytes
			}
			if c := other.coresOf(); c > maxCores {
				maxCores = c
			}
		}
		if !(run.PeakBytes > maxPeak || run.coresOf() > maxCores) {
			return rec
		}
	}
	rec.Runs = append(rec.Runs, run)
	if len(rec.Runs) > maxWeightRuns {
		rec.Runs = append([]weightRun(nil), rec.Runs[len(rec.Runs)-maxWeightRuns:]...)
	}
	return rec
}

// maxSanity bounds a recorded number: 2^42 ms is about 139 years and
// 2^62 bytes is beyond any resident set.
const maxSanityMs = 1 << 42
const maxSanityBytes = 1 << 62

// validateWeightRecord reports whether a record read from disk can be
// trusted: right schema, a repository and a label, and numbers that
// are neither negative nor too big.
func validateWeightRecord(rec weightRecord) bool {
	if rec.Schema != 1 || rec.Repo == "" || rec.Label == "" {
		return false
	}
	if len(rec.Runs) == 0 || len(rec.Runs) > maxWeightRuns {
		return false
	}
	for _, r := range rec.Runs {
		if _, err := time.Parse(time.RFC3339, r.Ended); err != nil {
			return false
		}
		if r.WallMs < 0 || r.WallMs > maxSanityMs || r.CpuMs < 0 || r.CpuMs > maxSanityMs {
			return false
		}
		if r.PeakBytes < 0 || r.PeakBytes > maxSanityBytes {
			return false
		}
		if r.Exit < 0 || r.Exit > 255 {
			return false
		}
	}
	return true
}

// guessFromRecord decides, per dimension, whether the weight a job
// enters with is a guess: no kept run ended with 0, and no value
// was declared for that dimension. A nil record is no kept run.
// A declared value (a positive declaration) is never a guess, and
// a kept passing run makes the measured weight, never a guess.
func guessFromRecord(rec *weightRecord, declaredMemory int64, declaredCores float64) (memoryGuess, coresGuess bool) {
	hasPass := false
	if rec != nil {
		for _, r := range rec.Runs {
			if r.Exit == 0 {
				hasPass = true
				break
			}
		}
	}
	return !hasPass && declaredMemory <= 0, !hasPass && declaredCores <= 0
}

// Weight is the weight of one (repository, label) for the next slice:
// for memory and for cores, the highest value of the kept runs plus
// 50%, and never less than what was declared. With no record: what was
// declared; with neither: 4 GB and 4 cores. A measure never replaces a
// declared value that is higher.
func Weight(rec *weightRecord, declaredMemory int64, declaredCores float64) (int64, float64) {
	if rec == nil || len(rec.Runs) == 0 {
		mem := declaredMemory
		if mem <= 0 {
			mem = defaultWeightMemory
		}
		cores := declaredCores
		if cores <= 0 {
			cores = defaultWeightCores
		}
		return mem, cores
	}
	// A record with only failures says nothing about how much the
	// job needs: the weight is never less than the default.
	hasPass := false
	maxPeak := int64(0)
	maxCores := 0.0
	for _, r := range rec.Runs {
		if r.Exit == 0 {
			hasPass = true
		}
		if r.PeakBytes > maxPeak {
			maxPeak = r.PeakBytes
		}
		if c := r.coresOf(); c > maxCores {
			maxCores = c
		}
	}
	if !hasPass {
		mem := declaredMemory
		if mem < defaultWeightMemory {
			mem = defaultWeightMemory
		}
		cores := declaredCores
		if cores < defaultWeightCores {
			cores = defaultWeightCores
		}
		return mem, cores
	}
	mem := int64(math.Round(float64(maxPeak) * 1.5))
	if declaredMemory > mem {
		mem = declaredMemory
	}
	cores := maxCores * 1.5
	if declaredCores > cores {
		cores = declaredCores
	}
	return mem, cores
}

// WeightWithLimit is the weight of one job with a --memory-max
// limit. With a kept run that ended with 0, it is the measured
// weight (Weight), never above the limit. With no such run — no
// record, or only failures — it is --memory when given, and
// otherwise the 4 GB default, or 1.5 times the highest failed peak
// when that is more, never above the limit: a limit is a ceiling
// against an accident, not what the job is expected to use, and a
// job that failed at its limit is known to need that much. Cores
// follow Weight in the no-pass case: declared, else the default. A
// limit <= 0 leaves the weight alone.
func WeightWithLimit(rec *weightRecord, declaredMemory int64, declaredCores float64, limit int64) (int64, float64) {
	if limit <= 0 {
		return Weight(rec, declaredMemory, declaredCores)
	}
	hasPass := false
	failedPeak := int64(0)
	if rec != nil {
		for _, r := range rec.Runs {
			if r.Exit == 0 {
				hasPass = true
				break
			}
			if r.PeakBytes > failedPeak {
				failedPeak = r.PeakBytes
			}
		}
	}
	if hasPass {
		mem, cores := Weight(rec, declaredMemory, declaredCores)
		if mem > limit {
			mem = limit
		}
		return mem, cores
	}
	mem := declaredMemory
	if mem <= 0 {
		mem = defaultWeightMemory
		if peak := int64(math.Round(float64(failedPeak) * 1.5)); peak > mem {
			mem = peak
		}
		if mem > limit {
			mem = limit
		}
	}
	cores := declaredCores
	if cores <= 0 {
		cores = defaultWeightCores
	}
	return mem, cores
}

// shortFromRecord decides the short flag at entry. A record with
// a run that ended with 0 says itself: short when the longest
// kept run took shortLimitMs or less, longer otherwise, and the
// caller's --short does nothing then. With no such run (no record
// or only failures) --short decides.
func shortFromRecord(rec *weightRecord, declared bool) bool {
	if rec == nil {
		return declared
	}
	hasPass := false
	longest := int64(0)
	for _, r := range rec.Runs {
		if r.Exit == 0 {
			hasPass = true
		}
		if r.WallMs > longest {
			longest = r.WallMs
		}
	}
	if !hasPass {
		return declared
	}
	return longest <= shortLimitMs
}

// usualWallMsFromRecord is the median wall time of the kept runs
// that ended with 0, or absent when there is no such run. For an
// even count it is the mean of the two middle values.
func usualWallMsFromRecord(rec *weightRecord) (int64, bool) {
	if rec == nil {
		return 0, false
	}
	var passing []int64
	for _, r := range rec.Runs {
		if r.Exit == 0 {
			passing = append(passing, r.WallMs)
		}
	}
	if len(passing) == 0 {
		return 0, false
	}
	sort.Slice(passing, func(i, j int) bool { return passing[i] < passing[j] })
	mid := len(passing) / 2
	if len(passing)%2 == 1 {
		return passing[mid], true
	}
	return (passing[mid-1] + passing[mid]) / 2, true
}

// weightSummary is one row of `soho queue weights`.
type weightSummary struct {
	Repo          string
	Label         string
	Runs          int
	PeakBytes     int64
	Cores         float64
	LastWallMs    int64
	LongestWallMs int64
	WeightMemory  int64
	WeightCores   float64
	LastEnded     time.Time
}

// summarizeWeights folds one record into its row: highest peak,
// highest cores, longest and last wall time, and the weight with no
// declaration.
func summarizeWeights(rec weightRecord) weightSummary {
	s := weightSummary{Repo: rec.Repo, Label: rec.Label, Runs: len(rec.Runs)}
	for _, r := range rec.Runs {
		if r.PeakBytes > s.PeakBytes {
			s.PeakBytes = r.PeakBytes
		}
		if c := r.coresOf(); c > s.Cores {
			s.Cores = c
		}
		if r.WallMs > s.LongestWallMs {
			s.LongestWallMs = r.WallMs
		}
	}
	if len(rec.Runs) > 0 {
		last := rec.Runs[len(rec.Runs)-1]
		s.LastWallMs = last.WallMs
		s.LastEnded, _ = time.Parse(time.RFC3339, last.Ended)
	}
	s.WeightMemory, s.WeightCores = Weight(&rec, 0, 0)
	return s
}

// sortWeightSummaries orders rows newest first, by the last run's
// ended time, then repository and label for a stable tiebreak.
func sortWeightSummaries(rows []weightSummary) {
	sort.SliceStable(rows, func(i, j int) bool {
		if !rows[i].LastEnded.Equal(rows[j].LastEnded) {
			return rows[i].LastEnded.After(rows[j].LastEnded)
		}
		if rows[i].Repo != rows[j].Repo {
			return rows[i].Repo < rows[j].Repo
		}
		return rows[i].Label < rows[j].Label
	})
}

// formatBytes renders a byte count with one decimal in the largest
// 1024-based unit that fits (GB, MB, KB, or plain bytes).
func formatBytes(n int64) string {
	switch {
	case n >= 1<<30:
		return fmt.Sprintf("%.1f GB", float64(n)/(1<<30))
	case n >= 1<<20:
		return fmt.Sprintf("%.1f MB", float64(n)/(1<<20))
	case n >= 1<<10:
		return fmt.Sprintf("%.1f KB", float64(n)/(1<<10))
	default:
		return fmt.Sprintf("%d B", n)
	}
}

// formatWall renders a millisecond duration the way a duration
// prints: whole seconds and up as 4m10s, below a second as 500ms.
func formatWall(ms int64) string {
	if ms < 1000 {
		return fmt.Sprintf("%dms", ms)
	}
	return (time.Duration(ms) * time.Millisecond).Truncate(time.Second).String()
}

// parseMemoryMaxValue parses --memory-max with the same form as
// --memory, naming the flag in its problem.
func parseMemoryMaxValue(v string) (int64, string) {
	return parseMemoryValueForFlag(v, "--memory-max")
}

// parseMemoryValue parses --memory: a whole number followed by M or G,
// from 1M to 1024G. It returns the byte count and, on a bad form, the
// problem.
func parseMemoryValue(v string) (int64, string) {
	return parseMemoryValueForFlag(v, "--memory")
}

func parseMemoryValueForFlag(v, flag string) (int64, string) {
	problem := fmt.Sprintf("invalid %s %q: must be a whole number followed by M or G, from 1M to 1024G", flag, v)
	if len(v) < 2 {
		return 0, problem
	}
	var mult int64
	switch v[len(v)-1] {
	case 'M':
		mult = 1 << 20
	case 'G':
		mult = 1 << 30
	default:
		return 0, problem
	}
	num := v[:len(v)-1]
	for _, c := range num {
		if c < '0' || c > '9' {
			return 0, problem
		}
	}
	n, err := strconv.ParseInt(num, 10, 64)
	if err != nil || n < 1 || n > (1024<<30)/mult {
		return 0, problem
	}
	return n * mult, ""
}

// parseCoresValue parses --cores: from 0.1 to 1024, at most one
// decimal. It returns the value and, on a bad form, the problem.
func parseCoresValue(v string) (float64, string) {
	problem := fmt.Sprintf("invalid --cores %q: must be a number from 0.1 to 1024 with at most one decimal", v)
	intPart, fracPart, hasDot := strings.Cut(v, ".")
	if intPart == "" {
		return 0, problem
	}
	for _, c := range intPart {
		if c < '0' || c > '9' {
			return 0, problem
		}
	}
	if hasDot {
		if len(fracPart) != 1 {
			return 0, problem
		}
		if fracPart[0] < '0' || fracPart[0] > '9' {
			return 0, problem
		}
	}
	f, err := strconv.ParseFloat(v, 64)
	if err != nil || f < 0.1 || f > 1024 {
		return 0, problem
	}
	return f, ""
}
