package wait

// SOH-683: loop detection for a worker that stays working while emitting
// the same announcing text minute after minute with no tool call. The
// stuck warning and the idle alert key on a still screen, so fresh text
// resets both; this sampler instead asks, at most once a minute and only
// while the worker is working, whether the fingerprint region (the same
// region the idle alert fingerprints) changed since the previous sample
// and is dominated by exact-duplicate lines. A run of repetitive samples
// spanning loop_detect_minutes settles the agent as looping, with the
// lane-fallback advice. A still region never counts: that remains the
// stuck warning's job.
//
// The run start, the last sample time, the previous region hash and the
// detected flag persist per task in wait/<agent>.loop, keyed by the task
// identity idleTask derives, so a re-armed wait keeps counting. The
// read-sample-write sequence runs under the per-agent loop lock, and the
// persisted last-sample time bounds sampling to one sample per minute
// across processes, so a `wait --wake` observer sharing the loop with the
// foreground wait neither double-counts a minute nor re-warns a detection
// the other process already reported.

import (
	"encoding/hex"
	"fmt"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"github.com/djalmajr/soho/internal/core"
	"github.com/djalmajr/soho/internal/platform"
)

const (
	// loopDetectMinutesDefault is the loop_detect_minutes default: ten
	// consecutive repetitive minutes before the wait settles the worker
	// as looping. 0 turns detection off.
	loopDetectMinutesDefault int64 = 10
	loopWindowLines                = 30
	// loopMinLines is the fewest non-empty lines in the window a repetitive
	// verdict needs; fewer lines never count as a loop.
	loopMinLines = 10
)

// loopDetectMinutes resolves loop_detect_minutes like nudgeMax resolves
// nudge_max: a value config set would refuse falls back to the default
// with a once-per-run warning. 0 is valid and disables detection.
func loopDetectMinutes(ctx *core.Config, env platform.Env) int64 {
	raw := core.Cfg(ctx, "loop_detect_minutes", "10", env)
	n, err := strconv.ParseInt(raw, 10, 64)
	if !core.ConfigValueOk("loop_detect_minutes", raw, env, "") || err != nil || n < 0 {
		warnLoopConfig(raw)
		return loopDetectMinutesDefault
	}
	return n
}

// loopConfigWarned records the invalid values this process already warned
// about, mirroring nudgeConfigWarned: one warning per key and value per
// wait run.
var loopConfigWarned = map[string]bool{}

func warnLoopConfig(raw string) {
	if loopConfigWarned[raw] {
		return
	}
	loopConfigWarned[raw] = true
	sendWarning(fmt.Sprintf("invalid value '%s' for loop_detect_minutes; using the default %d", raw, loopDetectMinutesDefault))
}

// loopRepetitive reports whether the last 30 non-empty normalized lines of
// lines hold at least 60% exact duplicates of another line in those 30,
// with at least loopMinLines non-empty lines present. Normalization is a
// trim of surrounding whitespace; screen text is only compared, never
// executed.
func loopRepetitive(lines []string) bool {
	norm := make([]string, 0, len(lines))
	for _, line := range lines {
		if t := strings.TrimSpace(line); t != "" {
			norm = append(norm, t)
		}
	}
	if len(norm) > loopWindowLines {
		norm = norm[len(norm)-loopWindowLines:]
	}
	if len(norm) < loopMinLines {
		return false
	}
	counts := make(map[string]int, len(norm))
	for _, line := range norm {
		counts[line]++
	}
	dup := 0
	for _, line := range norm {
		if counts[line] > 1 {
			dup++
		}
	}
	// At least 60%: dup/len >= 3/5, in integers.
	return dup*5 >= 3*len(norm)
}

// loopResult is one sampler verdict.
type loopResult struct {
	looping bool
	// minutes is the length of the repetitive run when looping fired.
	minutes int64
	// alreadyDetected is true when another wait process already recorded
	// this task's detection: the caller still emits the looping line but
	// must not warn a second time.
	alreadyDetected bool
}

// loopSampler is the in-process gate (at most one sample attempt per
// minute per process); the persisted record under the loop lock is the
// cross-process gate.
type loopSampler struct {
	lastRead time.Time
	// active records that this process has taken at least one sample, so
	// resetRun only touches the persisted record on the working ->
	// non-working transition, not on every later poll.
	active bool
}

// loopState is the persisted per-task record in wait/<agent>.loop:
// task, run start unix, last sample unix, previous region hash (hex),
// detected flag.
type loopState struct {
	runStart   int64
	lastSample int64
	prevHash   string
	detected   bool
}

func loopStateRead(sd, agent, task string) loopState {
	raw, ok := readWaitFile(sd, agent, "loop")
	if !ok {
		return loopState{}
	}
	parts := strings.SplitN(strings.TrimRight(raw, "\n"), "\t", 5)
	if len(parts) != 5 || parts[0] != task {
		return loopState{}
	}
	runStart, err1 := strconv.ParseInt(parts[1], 10, 64)
	lastSample, err2 := strconv.ParseInt(parts[2], 10, 64)
	if err1 != nil || err2 != nil || runStart < 0 || lastSample < 0 {
		return loopState{}
	}
	if hash, err := hex.DecodeString(parts[3]); err != nil || len(hash) != 32 {
		return loopState{}
	}
	return loopState{runStart: runStart, lastSample: lastSample, prevHash: parts[3], detected: parts[4] == "1"}
}

func loopStateWrite(sd, agent, task string, st loopState) {
	flag := "0"
	if st.detected {
		flag = "1"
	}
	writeWaitFile(sd, agent, "loop", fmt.Sprintf("%s\t%d\t%d\t%s\t%s\n", task, st.runStart, st.lastSample, st.prevHash, flag))
}

// sample takes this minute's sample of screen for a working agent, when
// due. It returns looping=true once a repetitive run spans minutes
// consecutive minutes. A sample that is not repetitive — varied output, a
// still region, or fewer than loopMinLines lines — resets the run. The
// first sample ever (no previous hash) only records the region: it cannot
// be repetitive because nothing proves it changed.
func (s *loopSampler) sample(sd, agent, task, screen, kind string, now time.Time, minutes int64) loopResult {
	if minutes <= 0 || s == nil {
		return loopResult{}
	}
	if !s.lastRead.IsZero() && now.Sub(s.lastRead) < time.Minute {
		return loopResult{}
	}
	if strings.TrimSpace(screen) == "" {
		return loopResult{}
	}
	unlock, err := core.TryLockPath(filepath.Join(sd, "wait", agent+".loop.lock"))
	if err != nil {
		// Another wait is sampling this minute: skip without counting.
		return loopResult{}
	}
	defer unlock()
	s.active = true
	st := loopStateRead(sd, agent, task)
	nowUnix := now.Unix()
	if st.lastSample > 0 && nowUnix-st.lastSample < 60 {
		// A sample this minute already happened (this process after a
		// re-arm, or the sharing observer): do not double-count it.
		// Anchor the in-process gate to that persisted sample, not to
		// now, so the next minute still samples on time.
		s.lastRead = time.Unix(st.lastSample, 0)
		return loopResult{}
	}
	s.lastRead = now
	// SOH-683 review F2: the run must be consecutive. When the previous
	// sample is more than 120 s old (no wait was armed in between, so the
	// worker may have varied output unseen), the persisted run start is
	// dropped and a repetitive sample starts a fresh run at now.
	if st.lastSample > 0 && nowUnix-st.lastSample > 120 {
		st.runStart = 0
	}
	fp := idleFingerprint(screen, kind)
	hash := hex.EncodeToString(fp[:])
	repetitive := st.prevHash != "" && st.prevHash != hash && loopRepetitive(idleRegionLines(screen, kind))
	if !repetitive {
		loopStateWrite(sd, agent, task, loopState{lastSample: nowUnix, prevHash: hash, detected: st.detected})
		return loopResult{}
	}
	runStart := st.runStart
	if runStart <= 0 {
		runStart = nowUnix
	}
	elapsed := (nowUnix - runStart) / 60
	if elapsed >= minutes {
		already := st.detected
		loopStateWrite(sd, agent, task, loopState{runStart: runStart, lastSample: nowUnix, prevHash: hash, detected: true})
		return loopResult{looping: true, minutes: elapsed, alreadyDetected: already}
	}
	loopStateWrite(sd, agent, task, loopState{runStart: runStart, lastSample: nowUnix, prevHash: hash, detected: st.detected})
	return loopResult{}
}

// resetRun ends the current repetitive run (the worker left the working
// state) without touching the sample clock or the previous hash, so the
// next working sample decides from a fresh run.
func (s *loopSampler) resetRun(sd, agent, task string) {
	if s == nil || !s.active {
		return
	}
	s.active = false
	unlock, err := core.TryLockPath(filepath.Join(sd, "wait", agent+".loop.lock"))
	if err != nil {
		return
	}
	defer unlock()
	st := loopStateRead(sd, agent, task)
	if st.runStart == 0 && !st.detected {
		return
	}
	loopStateWrite(sd, agent, task, loopState{lastSample: st.lastSample, prevHash: st.prevHash})
}
