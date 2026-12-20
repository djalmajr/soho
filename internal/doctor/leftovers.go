package doctor

import (
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"reflect"
	"regexp"
	"runtime"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/djalmajr/soho/internal/core"
	"github.com/djalmajr/soho/internal/gitenv"
	"github.com/djalmajr/soho/internal/platform"
	"github.com/djalmajr/soho/internal/release"
)

// What previous sessions left behind: worktrees opened and already
// integrated, a .tmp/ grown past tmp_max_size_mb, and /tmp entries named
// after the project. Every check here is read-only — nothing removes, moves
// or writes — and every failure (a git that cannot be read, a directory that
// cannot be listed) stays silent, like the other doctor probes.

const (
	// doctorTmpMaxSizeKey is the configuration key of the .tmp/ size limit,
	// in megabytes; the default is 2048. Only a positive decimal integer is
	// valid; anything else falls back to the default with the project's
	// warning line, the gcPressureThreshold pattern.
	doctorTmpMaxSizeKey       = "tmp_max_size_mb"
	doctorTmpMaxSizeDefaultMB = 2048

	// doctorTmpEntryMinAge is the fixed age of a /tmp entry the warning
	// names: 24 h or older.
	doctorTmpEntryMinAge = 24 * time.Hour

	// doctorTmpMinProjectNameRunes is the minimum length of the project's
	// root folder name for the /tmp warning to run: a shorter name matches
	// too many unrelated entries (a false positive).
	doctorTmpMinProjectNameRunes = 4

	// doctorWorktreeWarningLimit caps the per-worktree warning lines: the
	// first ten, then one line with the count of the rest.
	doctorWorktreeWarningLimit = 10

	// doctorGitTimeoutMs bounds one read-only git call.
	doctorGitTimeoutMs = 10_000

	// doctorTmpScanBatch is the number of directory entries one ReadDir
	// batch reads: the measurement checks its budget between batches, so no
	// whole-directory read ever happens outside the budget.
	doctorTmpScanBatch = 256
)

// doctorTmpScanTimeout and doctorTmpScanMaxEntries bound one size
// measurement: a measurement that reaches either bound stops and reports the
// size measured so far, and the warning says "at least". The .tmp/ warning
// and the /tmp entries warning each get one bounded measurement. They are
// variables so the tests inject their own bounds.
var (
	doctorTmpScanTimeout    = 2 * time.Second
	doctorTmpScanMaxEntries = 200_000
)

// doctorTmpMaxSizeRE is the valid domain of tmp_max_size_mb: a positive
// decimal integer.
var doctorTmpMaxSizeRE = regexp.MustCompile(`^[1-9][0-9]*$`)

// doctorTmpScanRoots are the literal directories the /tmp warning scans —
// never TMPDIR. It is a package variable so the tests inject their own
// temporary roots; no test creates anything in the real /tmp.
var doctorTmpScanRoots = []string{"/tmp", "/var/tmp"}

// doctorTmpEntriesAllowed is the platform gate of the /tmp warning: darwin
// and linux only. It is a variable so the gate itself is testable off those
// platforms.
var doctorTmpEntriesAllowed = runtime.GOOS == "darwin" || runtime.GOOS == "linux"

// doctorGitRun runs one read-only git command in dir. The optional locks are
// off so no probe refreshes an index or takes a lock; a git that is missing,
// times out, fails or errors reports ("", false) and the caller stays
// silent.
func doctorGitRun(dir string, env platform.Env, args ...string) (string, bool) {
	argv := append([]string{"--no-optional-locks", "-C", dir}, args...)
	// SOH-879: the scrubbed environment (gitenv.Scrub) — every leftover probe
	// (worktree list, branch, status, merge-base) runs through here, and an
	// inherited GIT_DIR, GIT_WORK_TREE, GIT_CONFIG_PARAMETERS or
	// GIT_CEILING_DIRECTORIES would answer for the caller's repository.
	r := platform.RunCli("git", argv, platform.RunOptions{Env: gitenv.Scrub(env), Cwd: dir, TimeoutMs: doctorGitTimeoutMs})
	if r.NotFound || r.TimedOut || r.Error != "" || r.Status == nil || *r.Status != 0 {
		return "", false
	}
	return r.Stdout, true
}

// doctorWorktreeEntry is one entry of `git worktree list --porcelain`.
type doctorWorktreeEntry struct {
	path string
	head string
}

// doctorWorktreeList parses the NUL-separated porcelain worktree listing
// (`git worktree list --porcelain -z`) of the repository at dir; the first
// entry is the main checkout. The -z form keeps every path raw: a path with
// spaces, non-ASCII characters or even a newline stays one field, and the
// fields split on NUL, never on a line break.
func doctorWorktreeList(dir string, env platform.Env) ([]doctorWorktreeEntry, bool) {
	out, ok := doctorGitRun(dir, env, "worktree", "list", "--porcelain", "-z")
	if !ok {
		return nil, false
	}
	entries := []doctorWorktreeEntry{}
	cur := doctorWorktreeEntry{}
	flush := func() {
		if cur.path != "" {
			entries = append(entries, cur)
		}
		cur = doctorWorktreeEntry{}
	}
	for _, field := range strings.Split(out, "\x00") {
		if field == "" {
			flush()
			continue
		}
		switch {
		case strings.HasPrefix(field, "worktree "):
			flush()
			cur.path = strings.TrimPrefix(field, "worktree ")
		case strings.HasPrefix(field, "HEAD "):
			cur.head = strings.TrimPrefix(field, "HEAD ")
		}
	}
	flush()
	return entries, true
}

// doctorResolveReleaseBranch mirrors internal/cli's resolveReleaseBranch with
// no flag: the current branch when it is a release/<X.Y.Z> branch, else the
// highest release/<X.Y.Z> among the local and origin/ branches, else "" — no
// release branch exists, so only origin/main decides integration.
func doctorResolveReleaseBranch(dir string, env platform.Env) string {
	current, ok := doctorGitRun(dir, env, "branch", "--show-current")
	if !ok {
		return ""
	}
	current = strings.TrimSpace(current)
	branches, ok := doctorGitRun(dir, env, "for-each-ref", "--format=%(refname:short)", "refs/heads", "refs/remotes")
	if !ok {
		return ""
	}
	best := ""
	for _, line := range strings.Split(branches, "\n") {
		name := strings.TrimSpace(line)
		if name == "" {
			continue
		}
		short := strings.TrimPrefix(name, "origin/")
		if release.VersionFromBranch(short) == "" {
			continue
		}
		if best == "" || release.CompareBranchVersions(short, best) > 0 {
			best = short
		}
	}
	if release.VersionFromBranch(current) != "" {
		return current
	}
	return best
}

// DoctorWorktree is one linked worktree of a repository with its integration
// fact: the worktree is clean and its HEAD is an ancestor of a published
// reference — origin/main, or origin/<release> where <release> is the release
// branch resolveReleaseBranch picks. A local branch alone never integrates a
// worktree. The doctor warning and release --close share this rule.
type DoctorWorktree struct {
	Path       string
	Head       string
	Integrated bool
}

// DoctorWorktrees lists the linked worktrees of the repository at dir — the
// main checkout, the first entry of the porcelain listing, is never returned
// — each with its integration fact. A git read that fails yields no
// worktrees and the callers stay silent.
func DoctorWorktrees(dir string, env platform.Env) []DoctorWorktree {
	entries, ok := doctorWorktreeList(dir, env)
	if !ok || len(entries) <= 1 {
		return nil
	}
	// Integration requires a published reference: origin/main, or the
	// origin/ counterpart of the release branch resolveReleaseBranch picks.
	// A local release/<version> branch ahead of its remote does not
	// integrate a worktree, and without origin/<release> only origin/main
	// decides.
	refs := []string{"origin/main"}
	if branch := doctorResolveReleaseBranch(dir, env); branch != "" {
		refs = append(refs, "origin/"+branch)
	}
	// The ancestry answer is memoized per HEAD+ref: many worktrees share a
	// HEAD, and one merge-base call then decides them all.
	ancestor := map[string]bool{}
	out := make([]DoctorWorktree, 0, len(entries)-1)
	for _, entry := range entries[1:] {
		if entry.path == "" || entry.head == "" {
			continue
		}
		integrated := false
		if out, ok := doctorGitRun(entry.path, env, "status", "--porcelain"); ok && strings.TrimSpace(out) == "" {
			for _, ref := range refs {
				key := entry.head + " " + ref
				if known, seen := ancestor[key]; seen {
					if known {
						integrated = true
						break
					}
					continue
				}
				_, isAncestor := doctorGitRun(entry.path, env, "merge-base", "--is-ancestor", entry.head, ref)
				ancestor[key] = isAncestor
				if isAncestor {
					integrated = true
					break
				}
			}
		}
		out = append(out, DoctorWorktree{Path: entry.path, Head: entry.head, Integrated: integrated})
	}
	return out
}

// RemovalHint is the "how to remove it" clause for a worktree whose path the
// same line already names, for the host it is printed on (removalHintFor).
func RemovalHint(path string) string {
	return removalHintFor(runtime.GOOS, path)
}

// removalHintFor renders the removal clause. Elsewhere than Windows it is a
// copyable command with the path in POSIX single quotes, each embedded single
// quote closed and re-opened with '\”, so spaces, quotes and a dollar sign
// stay literal. On Windows no quoting is literal in both cmd.exe (%VAR%) and
// PowerShell ($VAR, $(...)), so the clause builds no command line at all: it
// names the git command and points at the path the line already shows.
func removalHintFor(goos, path string) string {
	if goos == "windows" {
		return "remove it with git worktree remove and the path above"
	}
	return "remove it with: git worktree remove '" + strings.ReplaceAll(path, "'", `'\''`) + "'"
}

// doctorWorktreesWarning names the linked worktrees that are integrated and
// clean, one line each with the path and the removal command; the main
// checkout is never named. More than ten: the first ten and one line with
// the count of the rest. A git failure warns nothing.
func doctorWorktreesWarning(env platform.Env, cwd string, s *Say) {
	root := platform.ProjectRoot(env, cwd)
	open := []string{}
	for _, worktree := range DoctorWorktrees(root, env) {
		if worktree.Integrated {
			open = append(open, worktree.Path)
		}
	}
	for i, path := range open {
		if i == doctorWorktreeWarningLimit {
			s.Warning(fmt.Sprintf("and %d more integrated worktrees", len(open)-i))
			break
		}
		s.Warning(fmt.Sprintf("worktree %s is integrated and clean; %s", path, RemovalHint(path)))
	}
}

// doctorTmpMaxSizeMB reads tmp_max_size_mb exactly like the gc pressure
// thresholds read their keys: only a positive decimal integer up to the cap
// (core.TmpMaxSizeCapMB, 1 TB) is valid; anything else falls back to the
// default with the project's warning line. The cap keeps the MB-to-bytes
// conversion of the callers from overflowing a signed integer.
func doctorTmpMaxSizeMB(ctx *core.Config, env platform.Env) int {
	raw := core.Cfg(ctx, doctorTmpMaxSizeKey, strconv.Itoa(doctorTmpMaxSizeDefaultMB), env)
	if doctorTmpMaxSizeRE.MatchString(raw) {
		if value, err := strconv.Atoi(raw); err == nil && value <= core.TmpMaxSizeCapMB {
			return value
		}
	}
	_, _ = fmt.Fprintf(platform.Stderr, "soho: warning: invalid value '%s' for %s; using the default %d\n", raw, doctorTmpMaxSizeKey, doctorTmpMaxSizeDefaultMB)
	return doctorTmpMaxSizeDefaultMB
}

// doctorTmpSizeWarning warns when the project's .tmp/ directory holds more
// than tmp_max_size_mb megabytes, with the size and the limit; "at least"
// when the bounded measurement stopped early. When the budget ends before the
// sum can reach the limit, the warning says the measurement is incomplete,
// even below the limit. The measurement never follows a symlink, reads every
// directory in bounded batches, and stops after doctorTmpScanTimeout or
// doctorTmpScanMaxEntries entries; the clock starts before the first read.
func doctorTmpSizeWarning(ctx *core.Config, env platform.Env, cwd string, s *Say) {
	limitMB := doctorTmpMaxSizeMB(ctx, env)
	// The cap doctorTmpMaxSizeMB enforces keeps this multiplication in range.
	limit := int64(limitMB) * 1024 * 1024
	tmp := filepath.Join(platform.ProjectRoot(env, cwd), ".tmp")
	measure := newDoctorSizeMeasure()
	info, err := os.Lstat(tmp)
	if err != nil || !info.IsDir() {
		return
	}
	measure.walk(tmp)
	if measure.size > limit {
		atLeast := ""
		if measure.bounded {
			atLeast = "at least "
		}
		s.Warning(fmt.Sprintf("%s holds %s%s, above %s=%d", tmp, atLeast, platform.HumanSize(measure.size), doctorTmpMaxSizeKey, limitMB))
		return
	}
	if measure.bounded {
		s.Warning(fmt.Sprintf("%s measurement incomplete: at least %s measured in %d entries; the scan stopped at its limit", tmp, platform.HumanSize(measure.size), measure.entries))
	}
}

// doctorSizeMeasure is one bounded size measurement: regular files add their
// logical size, directories are read in bounded batches and descended into,
// symlinks are never followed (they add nothing), and the measurement stops
// at the shared budget with the bounded flag on. The budget includes the
// directory reads themselves: the clock starts before the first read of the
// measurement.
type doctorSizeMeasure struct {
	size     int64
	entries  int
	bounded  bool
	deadline time.Time
}

func newDoctorSizeMeasure() *doctorSizeMeasure {
	return &doctorSizeMeasure{deadline: time.Now().Add(doctorTmpScanTimeout)}
}

func (m *doctorSizeMeasure) overBudget() bool {
	return m.entries > doctorTmpScanMaxEntries || time.Now().After(m.deadline)
}

// walk sums the regular files under root, root counted as an entry. An entry
// is processed before the budget is checked, so the measurement that stops at
// a bound still reports every byte it read before stopping.
func (m *doctorSizeMeasure) walk(root string) {
	f, err := os.Open(root)
	if err != nil {
		return
	}
	defer f.Close()
	m.entries++
	m.readDir(f)
}

// readDir reads the open directory in bounded batches until it ends or the
// shared budget runs out, counting and processing every entry it reads: no
// whole-directory read ever happens outside the budget.
func (m *doctorSizeMeasure) readDir(f *os.File) {
	for {
		if m.overBudget() {
			m.bounded = true
			return
		}
		list, err := f.ReadDir(doctorTmpScanBatch)
		for _, d := range list {
			m.entries++
			switch {
			case d.Type()&fs.ModeSymlink != 0:
				// Never followed, adds nothing.
			case d.IsDir():
				if sub, err := os.Open(filepath.Join(f.Name(), d.Name())); err == nil {
					m.readDir(sub)
					sub.Close()
				}
			case d.Type().IsRegular():
				if info, err := d.Info(); err == nil {
					m.size += info.Size()
				}
			}
			if m.overBudget() {
				m.bounded = true
				return
			}
		}
		if err != nil || len(list) == 0 {
			return
		}
	}
}

// scanTmpRoot reads one /tmp scan root in the same bounded batches and
// appends to *matches its direct entries of the current user that carry the
// project name, are not worker-exit roots, are not the project itself and are
// aged enough. The scan root's own entries share the measure's budget: the
// clock runs from this first read, and a symlink entry is named but never
// followed.
func (m *doctorSizeMeasure) scanTmpRoot(scanRoot, projectName, root string, now time.Time, matches *[]string) {
	f, err := os.Open(scanRoot)
	if err != nil {
		return
	}
	defer f.Close()
	for {
		if m.overBudget() {
			m.bounded = true
			return
		}
		list, err := f.ReadDir(doctorTmpScanBatch)
		for _, d := range list {
			m.entries++
			name := d.Name()
			path := filepath.Join(scanRoot, name)
			if !strings.HasPrefix(name, "wx-") && strings.Contains(name, projectName) && path != root {
				if info, err := os.Lstat(path); err == nil && doctorTmpEntryOwned(info) && now.Sub(info.ModTime()) >= doctorTmpEntryMinAge {
					*matches = append(*matches, path)
				}
			}
			if m.overBudget() {
				m.bounded = true
				return
			}
		}
		if err != nil || len(list) == 0 {
			return
		}
	}
}

// addEntry measures one top-level path: a regular file adds its size, a
// directory walks with the shared budget, a symlink adds nothing.
func (m *doctorSizeMeasure) addEntry(path string, info os.FileInfo) {
	if info.Mode()&fs.ModeSymlink != 0 {
		return
	}
	switch {
	case info.IsDir():
		m.walk(path)
	case info.Mode().IsRegular():
		m.entries++
		m.size += info.Size()
		if m.overBudget() {
			m.bounded = true
		}
	}
}

// doctorTmpEntriesWarning names the direct /tmp and /var/tmp entries of the
// current user whose name contains the project's root folder name and whose
// mtime is 24 h or older, in one line with the count, the total size (the
// same bounded measurement as the .tmp/ warning) and the rule: task
// temporaries belong under <project>/.tmp/<task>/. The worker-exit roots
// (wx-*) are excluded — gc already collects them. The check runs on darwin
// and linux only, and not at all when the project folder name is shorter
// than four characters. The project root itself is never an entry. One
// shared budget covers the scan roots' listing and the matched entries' size:
// the clock starts before the first read, and a symlink is named but never
// followed.
func doctorTmpEntriesWarning(env platform.Env, cwd string, s *Say) {
	if !doctorTmpEntriesAllowed {
		return
	}
	root := platform.ProjectRoot(env, cwd)
	name := filepath.Base(root)
	if utf8.RuneCountInString(name) < doctorTmpMinProjectNameRunes {
		return
	}
	now := platform.Now()
	measure := newDoctorSizeMeasure()
	matches := []string{}
	for _, scanRoot := range doctorTmpScanRoots {
		measure.scanTmpRoot(scanRoot, name, root, now, &matches)
		if measure.bounded {
			break
		}
	}
	// A listing the budget stopped is incomplete (review 2 F1): with no
	// match yet the warning says the scan did not finish, and with matches
	// the count is a lower bound too.
	listingBounded := measure.bounded
	tmpTarget := filepath.Join(root, ".tmp", "<task>")
	if len(matches) == 0 {
		if listingBounded {
			s.Warning(fmt.Sprintf("leftover /tmp entries of project '%s': the scan stopped at its limit before reading every entry; leftovers may exist; task temporaries belong under %s", name, tmpTarget))
		}
		return
	}
	for _, path := range matches {
		if info, err := os.Lstat(path); err == nil {
			measure.addEntry(path, info)
		}
		if measure.bounded {
			break
		}
	}
	atLeast := ""
	if measure.bounded {
		atLeast = "at least "
	}
	countAtLeast := ""
	if listingBounded {
		countAtLeast = "at least "
	}
	noun := "entries"
	if len(matches) == 1 {
		noun = "entry"
	}
	s.Warning(fmt.Sprintf("leftover /tmp entries of project '%s': %s%d %s, %s%s (mtime 24h+); task temporaries belong under %s",
		name, countAtLeast, len(matches), noun, atLeast, platform.HumanSize(measure.size), tmpTarget))
}

// doctorTmpEntryOwned reports whether info belongs to the current user. The
// uid is read by name from the platform stat type (the gc worker-exit rule
// does the same): a stat type without a readable Uid is not proof of
// ownership, and the entry is skipped.
func doctorTmpEntryOwned(info os.FileInfo) bool {
	value := reflect.ValueOf(info.Sys())
	if !value.IsValid() || value.Kind() != reflect.Pointer || value.IsNil() {
		return false
	}
	field := value.Elem().FieldByName("Uid")
	if !field.IsValid() || field.Kind() != reflect.Uint32 {
		return false
	}
	return field.Uint() == uint64(os.Getuid())
}

// doctorLeftovers runs the three leftover warnings: the open integrated
// worktrees, the .tmp/ size limit and the /tmp entries named after the
// project. Every check is read-only and silent on failure.
func doctorLeftovers(ctx *core.Config, env platform.Env, cwd string, s *Say) {
	doctorWorktreesWarning(env, cwd, s)
	doctorTmpSizeWarning(ctx, env, cwd, s)
	doctorTmpEntriesWarning(env, cwd, s)
}
