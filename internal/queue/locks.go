package queue

import (
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"time"
)

// MaxLocks is the most --lock names one queue run may carry.
const MaxLocks = 8

var lockNameRe = regexp.MustCompile(`^[a-z0-9][a-z0-9._:-]*$`)

// ValidateLock reports whether name is a lock name: 1 to 64 characters
// matching [a-z0-9][a-z0-9._:-]*. It is checked before a name reaches
// a terminal line or a file, so hostile characters never get there.
func ValidateLock(name string) bool {
	if len(name) < 1 || len(name) > 64 {
		return false
	}
	return lockNameRe.MatchString(name)
}

// NormalizeLocks validates and deduplicates locks in first-seen order.
// The returned problem names the first bad name or the count overflow.
func NormalizeLocks(locks []string) ([]string, string) {
	if len(locks) > MaxLocks {
		return nil, "too many --lock names: at most 8"
	}
	seen := map[string]bool{}
	out := make([]string, 0, len(locks))
	for _, name := range locks {
		if !ValidateLock(name) {
			return nil, "invalid --lock name " + name + ": must be 1 to 64 characters matching [a-z0-9][a-z0-9._:-]*"
		}
		if !seen[name] {
			seen[name] = true
			out = append(out, name)
		}
	}
	return out, ""
}

// EnqueueSpec carries the conflict identity of one enqueue: lock names,
// the --alone and --parallel choices, and the repository and worktree
// resolved from the caller's folder. Empty Repo/Worktree means no
// known repository (an older record, or a caller that did not resolve
// one): such a ticket only takes its slot.
type EnqueueSpec struct {
	Locks    []string
	Alone    bool
	Parallel bool
	Repo     string
	Worktree string
	// MemoryBytes and Cores are the caller's declaration for this
	// run; 0 means undeclared.
	MemoryBytes int64
	Cores       float64
	// WeightMemoryBytes and WeightCores are the weight the caller
	// computed for this job (Weight over its record and its
	// declaration); 0 means the ticket records no weight and
	// counts as the default weight.
	WeightMemoryBytes int64
	WeightCores       float64
	// WeightMemoryGuess and WeightCoresGuess say, per dimension,
	// whether the weight is a guess (no kept passing run and no
	// declaration); see guessFromRecord.
	WeightMemoryGuess bool
	WeightCoresGuess  bool
	// Short and UsualWallMs are the caller's short decision and
	// the record's median passing wall time, computed at entry.
	Short       bool
	UsualWallMs int64
	// Task is the caller's current task number (0: no task) and Test
	// marks a test command, both computed at entry.
	Task int64
	Test bool
}

// ResolveIdentity returns the repository (common Git folder) and the
// worktree (checkout root) for cwd, reading .git only — no child
// process. A mutation copy belongs to the repository of its
// .soho-origin marker and is a worktree of its own. So is a folder
// right below a .worktrees folder with no .git of its own (a copy
// made with rsync, for example): it belongs to the repository around
// it. A folder with no Git is a repository and worktree of its own
// (itself). Identities
// are `<dev>:<ino>` from os.Stat (which follows links), so case
// spellings, symlinks and Unicode forms of one folder give one
// answer; when a folder cannot be read, its resolved path is the
// identity as a last resort. Tickets of an older version keep their
// text identity and never match a dev:ino identity by accident.
func ResolveIdentity(cwd string) (repo, worktree string) {
	repoPath, worktreePath := resolveIdentityPaths(cwd)
	if repoPath == "" {
		return "", ""
	}
	return identityOrPath(repoPath), identityOrPath(worktreePath)
}

// resolveIdentityPaths is the one walk behind ResolveIdentity and
// the weight record key: it returns the repository (common Git
// folder) and the worktree (checkout root) as resolved paths. A
// mutation-copy marker's project= names the repository; a folder
// with no Git is a repository and worktree of its own (itself).
func resolveIdentityPaths(cwd string) (repoPath, worktreePath string) {
	abs, err := filepath.Abs(cwd)
	if err != nil {
		return "", ""
	}
	abs = filepath.Clean(abs)
	// The walks below go up the text of the path, so a link into the
	// middle of a worktree must be resolved before them. A folder that
	// is gone or cannot be read keeps its text.
	if real, err := filepath.EvalSymlinks(abs); err == nil {
		abs = real
	}
	// Mutation-copy marker first: a sibling <root>.soho-origin file
	// naming project= attributes the copy to that repository.
	for dir := abs; ; dir = filepath.Dir(dir) {
		if project := readOriginProject(dir + ".soho-origin"); project != "" {
			return canonicalPath(project), canonicalPath(dir)
		}
		parent := filepath.Dir(dir)
		if parent == dir {
			break
		}
	}
	// copyRoot is the innermost folder right below a .worktrees folder
	// met on the way up before any .git: a copy with no Git of its own.
	copyRoot := ""
	checkout := func(dir string) string {
		if copyRoot != "" {
			return canonicalPath(copyRoot)
		}
		return canonicalPath(dir)
	}
	for dir := abs; ; dir = filepath.Dir(dir) {
		gitPath := filepath.Join(dir, ".git")
		if info, err := os.Stat(gitPath); err == nil {
			if info.IsDir() {
				return canonicalPath(gitPath), checkout(dir)
			}
			if info.Mode().IsRegular() {
				if gitdir := readGitdirFile(gitPath); gitdir != "" {
					common := gitdir
					if commondir, ok := readCommondir(gitdir); ok && commondir != "" {
						common = commondir
					}
					return canonicalPath(common), checkout(dir)
				}
			}
		}
		parent := filepath.Dir(dir)
		if copyRoot == "" && filepath.Base(parent) == ".worktrees" {
			copyRoot = dir
		}
		if parent == dir {
			break
		}
	}
	return abs, abs
}

// identityOrPath returns the dev:ino identity of path, or its
// resolved path when the folder cannot be read.
func identityOrPath(path string) string {
	if id := fileIdentity(path); id != "" {
		return id
	}
	return canonicalPath(path)
}

func canonicalPath(p string) string {
	if resolved, err := filepath.EvalSymlinks(p); err == nil {
		return resolved
	}
	if abs, err := filepath.Abs(p); err == nil {
		return filepath.Clean(abs)
	}
	return filepath.Clean(p)
}

func readOriginProject(markerPath string) string {
	info, err := os.Lstat(markerPath)
	if err != nil || info.Mode()&os.ModeSymlink != 0 || !info.Mode().IsRegular() {
		return ""
	}
	data, err := os.ReadFile(markerPath)
	if err != nil {
		return ""
	}
	for _, line := range strings.Split(string(data), "\n") {
		if v, ok := strings.CutPrefix(line, "project="); ok && v != "" {
			return v
		}
	}
	return ""
}

func readGitdirFile(path string) string {
	data, err := os.ReadFile(path)
	if err != nil {
		return ""
	}
	line := strings.TrimSpace(strings.SplitN(string(data), "\n", 2)[0])
	gitdir, ok := strings.CutPrefix(line, "gitdir:")
	if !ok {
		return ""
	}
	gitdir = strings.TrimSpace(gitdir)
	if gitdir == "" {
		return ""
	}
	if !filepath.IsAbs(gitdir) {
		gitdir = filepath.Join(filepath.Dir(path), gitdir)
	}
	return filepath.Clean(gitdir)
}

func readCommondir(gitdir string) (string, bool) {
	data, err := os.ReadFile(filepath.Join(gitdir, "commondir"))
	if err != nil {
		return "", false
	}
	value := strings.TrimSpace(string(data))
	if value == "" {
		return "", false
	}
	if !filepath.IsAbs(value) {
		value = filepath.Join(gitdir, value)
	}
	return filepath.Clean(value), true
}

func hasLock(t Ticket, locks []string) bool {
	for _, l := range t.Locks {
		for _, want := range locks {
			if l == want {
				return true
			}
		}
	}
	return false
}

func lockOverlap(a, b Ticket) bool {
	for _, l := range a.Locks {
		for _, m := range b.Locks {
			if l == m {
				return true
			}
		}
	}
	return false
}

// repoConflict: same known repository, unless both jobs say --parallel.
// An unknown repository (empty) never conflicts.
func repoConflict(a, b Ticket) bool {
	if a.Repo == "" || b.Repo == "" || a.Repo != b.Repo {
		return false
	}
	return !(a.Parallel && b.Parallel)
}

// worktreeConflict: same known worktree, always, even with --parallel.
func worktreeConflict(a, b Ticket) bool {
	return a.Worktree != "" && b.Worktree != "" && a.Worktree == b.Worktree
}

func holderLabel(h Holder) string {
	if h.Ticket.Label != "" {
		return h.Ticket.Label
	}
	return "-"
}

// grantContext carries what one grant round decides with: the
// slot limit (0 = no limit), whether the scan found no free slot
// descriptor, the capacity (nil when no dimension is known), the
// start gap, the pressure maximum that bounds bypass, the
// check-3 decision (nil when check 3 cannot decide), and the
// check-3 state behind it, which the non-delay pass for an aged
// fit-blocker reuses for the uses of the running jobs.
type grantContext struct {
	now          time.Time
	limit        int
	noFreeSlot   bool
	cap          *capacity
	gap          time.Duration
	pressureWait time.Duration
	fit3         func(w Ticket, committedCores float64) (bool, string)
	check3       *check3State
}

// evaluateGrant scans ordered waiters against the held holders,
// applying the passing rules. It returns the index of the first
// waiter that could start now (or -1), and for every waiter that
// cannot start, the waiting-for reasons. A blocked waiter still
// claims what it asks for: later waiters needing the same lock,
// repository or worktree are held back by the claim. A waiting
// --alone job at the head holds back every later waiter; behind
// the head it holds back nobody. Grantable waiters behind the
// first grantable one are reported as waiting for the earlier
// job. A waiter that does not fit lets later waiters that fit go
// in front of it until it has waited the pressure maximum since
// its arrival (0: nobody goes in front). From then on a later
// waiter starts only when it passes every check of its own and
// does not delay the first such aged fit-blocker (doesNotDelay);
// one that would delay it keeps the waiting-for-earlier-job
// reason. With the limit reached, the waiting line
// names the slot and the lock, repository or worktree that also
// holds the job back.
func evaluateGrant(ordered []Ticket, holders []Holder, ctx grantContext) (int, map[int][]string) {
	reasons := map[int][]string{}
	heldHolders := holdersHeld(holders)
	heldCount := len(heldHolders)
	anyFitCheck := ctx.cap != nil && (ctx.cap.MemoryOK || ctx.cap.CoresOK)
	firstGrantable := -1
	granted := 0
	var grantedTickets []Ticket
	headAlone := len(ordered) > 0 && ordered[0].Alone
	agedFitBlocker := -1
	now := ctx.now
	for i, w := range ordered {
		var why []string
		add := func(s string) {
			for _, existing := range why {
				if existing == s {
					return
				}
			}
			why = append(why, s)
		}
		if headAlone && i > 0 {
			add(`waiting for alone job "` + sanitizeForLine(ordered[0].Label) + `"`)
		}
		for _, h := range heldHolders {
			if h.Ticket.Alone {
				add(`waiting for alone job "` + sanitizeForLine(holderLabel(h)) + `"`)
			}
			for _, l := range w.Locks {
				if hasLock(h.Ticket, []string{l}) {
					add(`waiting for lock ` + l + `, held by "` + sanitizeForLine(holderLabel(h)) + `"` + sinceSuffix(h.Since))
				}
			}
			if repoConflict(w, h.Ticket) {
				add(`waiting for repository, held by "` + sanitizeForLine(holderLabel(h)) + `"`)
			}
			if worktreeConflict(w, h.Ticket) {
				add(`waiting for worktree, held by "` + sanitizeForLine(holderLabel(h)) + `"`)
			}
		}
		for j := 0; j < i; j++ {
			earlier := ordered[j]
			for _, l := range w.Locks {
				if hasLock(earlier, []string{l}) {
					add(`waiting for lock ` + l + `, held by earlier waiter "` + sanitizeForLine(earlier.Label) + `"`)
				}
			}
			if repoConflict(w, earlier) {
				add(`waiting for repository, held by earlier waiter "` + sanitizeForLine(earlier.Label) + `"`)
			}
			if worktreeConflict(w, earlier) {
				add(`waiting for worktree, held by earlier waiter "` + sanitizeForLine(earlier.Label) + `"`)
			}
		}
		if w.Alone && (heldCount > 0 || granted > 0) {
			add(`waiting for alone job to have every slot free`)
		}
		if slotBlocked := ctx.noFreeSlot || (ctx.limit > 0 && heldCount+granted >= ctx.limit); slotBlocked {
			if heldCount > 0 {
				h := heldHolders[0]
				add(`waiting for slot, held by "` + sanitizeForLine(holderLabel(h)) + `"` + sinceSuffix(h.Since))
			} else {
				add(`waiting for a free slot`)
			}
		}
		// The aged fit-blocker reason is added last, apart from the
		// other reasons: a waiter held back only by it still runs
		// its own fit checks, so the non-delay pass can be judged
		// on its own checks. A waiter held back by anything else
		// keeps the aged reason too and runs no fit checks.
		otherReasons := len(why) > 0
		behindAged := agedFitBlocker >= 0
		agedReason := ""
		if behindAged {
			agedReason = `waiting for earlier job "` + sanitizeForLine(ordered[agedFitBlocker].Label) + `"`
			add(agedReason)
		}
		onlyAged := func() bool {
			return len(why) == 0 || (behindAged && len(why) == 1 && why[0] == agedReason)
		}
		fitFailed := false
		// Fit checks run only while a job is running or would be
		// granted beside this one: with nobody running a job
		// starts whatever its weight. The order is the cheap
		// checks first: the sums, then the gap, then the reading
		// of the process table, so during the gap nobody reads
		// the table, and a job that does not fit by the sums says
		// so also during the gap.
		if !otherReasons && heldCount+granted > 0 && anyFitCheck {
			if ok, reason := checkSums(w, heldHolders, grantedTickets, *ctx.cap, now); !ok {
				add(reason)
				fitFailed = true
			}
		}
		if !otherReasons && onlyAged() && ctx.gap > 0 && heldCount > 0 {
			if ok, reason := gapReason(heldHolders, now, ctx.gap); !ok {
				add(reason)
				otherReasons = true
			}
		}
		if !otherReasons && onlyAged() && anyFitCheck && ctx.fit3 != nil {
			committedCores := 0.0
			for _, h := range heldHolders {
				_, co := holderWeight(h, now)
				committedCores += co
			}
			for _, g := range grantedTickets {
				_, co := ticketWeight(g)
				committedCores += co
			}
			if ok, reason := ctx.fit3(w, committedCores); !ok {
				add(reason)
				fitFailed = true
			}
		}
		grantable := len(why) == 0
		if !grantable && behindAged && onlyAged() && ctx.pressureWait != 0 && ctx.cap != nil {
			// Held back only by the aged fit-blocker, having
			// passed every check of its own: it starts when it
			// does not delay the blocker. The blocker stays
			// protected on its own; a pass delays it by at most
			// one start gap. With no maximum (0) nobody passes.
			var uses map[int]int64
			var available *int64
			check3Known := false
			if ctx.check3 != nil {
				if u, ok := ctx.check3.uses(); ok {
					uses, available, check3Known = u, ctx.check3.available, true
				}
			}
			if doesNotDelay(ordered[agedFitBlocker], w, heldHolders, grantedTickets, *ctx.cap, ctx.limit, now, uses, available, check3Known) {
				why = nil
				grantable = true
			}
		}
		if grantable {
			granted++
			grantedTickets = append(grantedTickets, w)
			if firstGrantable < 0 {
				firstGrantable = i
			} else {
				reasons[i] = []string{`waiting for earlier job "` + sanitizeForLine(ordered[firstGrantable].Label) + `"`}
			}
		} else {
			reasons[i] = why
			// A fit-only blocker past the pressure maximum holds
			// back everyone behind it; with no maximum, nobody
			// ever goes in front of a fit-blocked job.
			if fitFailed && !otherReasons && agedFitBlocker < 0 &&
				(ctx.pressureWait == 0 || !now.Before(w.Arrival.Add(ctx.pressureWait))) {
				agedFitBlocker = i
			}
		}
	}
	return firstGrantable, reasons
}

// freeHolders counts the unheld holders of a snapshot.
func freeHolders(holders []Holder) int {
	n := 0
	for _, h := range holders {
		if !h.Held {
			n++
		}
	}
	return n
}

func holdersHeld(holders []Holder) []Holder {
	var out []Holder
	for _, h := range holders {
		if h.Held {
			out = append(out, h)
		}
	}
	return out
}

func sinceSuffix(t time.Time) string {
	if t.IsZero() {
		return ""
	}
	return " since " + t.Local().Format("15:04")
}

// isSlotFullReason reports a plain slot-full blocked reason (no free
// slot, or the free slots are taken by earlier jobs): the queue run
// waiting line renders those with the original holder text instead
// of the compact blocked-by form.
func isSlotFullReason(reason string) bool {
	return strings.HasPrefix(reason, "waiting for slot") || reason == "waiting for a free slot"
}

// reasonKey is the repetition key of a waiting line: the kind of the
// reason and who it names. The free amounts of a weight and the seconds of
// a gap change at each round, so they are not in the key and the line
// prints once in 60 seconds; every other reason is its own key, with the
// digits that a label may have.
func reasonKey(reason string) string {
	if strings.HasPrefix(reason, "needs ") {
		return "needs"
	}
	if rest, ok := strings.CutPrefix(reason, "starts in "); ok {
		_, who, _ := strings.Cut(rest, ", after ")
		return "starts after " + who
	}
	return reason
}

// applyReasonKey maps each reason of a waiting line through
// reasonKey, for the repetition key of a multi-reason line.
func applyReasonKey(reasons []string) []string {
	out := make([]string, len(reasons))
	for i, r := range reasons {
		out[i] = reasonKey(r)
	}
	return out
}

// compactBlockedBy renders a waiting-for reason for the queue run
// waiting line: `waiting for lock screen, held by "x" since 14:02`
// becomes `lock screen held by "x" since 14:02`.
func compactBlockedBy(reason string) string {
	r := strings.TrimPrefix(reason, "waiting for ")
	r = strings.Replace(r, ", held by", " held by", 1)
	return r
}

// sortedLocks returns a copy sorted for stable display.
func sortedLocks(locks []string) []string {
	out := append([]string(nil), locks...)
	sort.Strings(out)
	return out
}
