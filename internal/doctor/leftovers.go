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
	r := platform.RunCli("git", argv, platform.RunOptions{Env: env, Cwd: dir, TimeoutMs: doctorGitTimeoutMs})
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

// doctorWorktreeList parses the porcelain worktree listing of the repository
// at dir; the first entry is the main checkout.
func doctorWorktreeList(dir string, env platform.Env) ([]doctorWorktreeEntry, bool) {
	out, ok := doctorGitRun(dir, env, "worktree", "list", "--porcelain")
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
	for _, line := range strings.Split(strings.ReplaceAll(out, "\r\n", "\n"), "\n") {
		switch {
		case line == "":
			flush()
		case strings.HasPrefix(line, "worktree "):
			flush()
			cur.path = strings.TrimPrefix(line, "worktree ")
		case strings.HasPrefix(line, "HEAD "):
			cur.head = strings.TrimPrefix(line, "HEAD ")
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
// fact: the worktree is clean and its HEAD is an ancestor of origin/main or
// of the release branch resolveReleaseBranch picks. The doctor warning and
// release --close share this rule.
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
	refs := []string{"origin/main"}
	if branch := doctorResolveReleaseBranch(dir, env); branch != "" {
		refs = append(refs, branch, "origin/"+branch)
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
		s.Warning(fmt.Sprintf("worktree %s is integrated and clean; remove it with: git worktree remove %s", path, path))
	}
}

// doctorTmpMaxSizeMB reads tmp_max_size_mb exactly like the gc pressure
// thresholds read their keys: only a positive decimal integer is valid;
// anything else falls back to the default with the project's warning line.
func doctorTmpMaxSizeMB(ctx *core.Config, env platform.Env) int {
	raw := core.Cfg(ctx, doctorTmpMaxSizeKey, strconv.Itoa(doctorTmpMaxSizeDefaultMB), env)
	if doctorTmpMaxSizeRE.MatchString(raw) {
		if value, err := strconv.Atoi(raw); err == nil {
			return value
		}
	}
	_, _ = fmt.Fprintf(platform.Stderr, "soho: warning: invalid value '%s' for %s; using the default %d\n", raw, doctorTmpMaxSizeKey, doctorTmpMaxSizeDefaultMB)
	return doctorTmpMaxSizeDefaultMB
}

// doctorTmpSizeWarning warns when the project's .tmp/ directory holds more
// than tmp_max_size_mb megabytes, with the size and the limit; "at least"
// when the bounded measurement stopped early. The measurement never follows
// a symlink and stops after doctorTmpScanTimeout or doctorTmpScanMaxEntries
// entries.
func doctorTmpSizeWarning(ctx *core.Config, env platform.Env, cwd string, s *Say) {
	limitMB := doctorTmpMaxSizeMB(ctx, env)
	limit := int64(limitMB) * 1024 * 1024
	tmp := filepath.Join(platform.ProjectRoot(env, cwd), ".tmp")
	info, err := os.Lstat(tmp)
	if err != nil || !info.IsDir() {
		return
	}
	measure := newDoctorSizeMeasure()
	measure.walk(tmp)
	if measure.size <= limit {
		return
	}
	atLeast := ""
	if measure.bounded {
		atLeast = "at least "
	}
	s.Warning(fmt.Sprintf("%s holds %s%s, above %s=%d", tmp, atLeast, platform.HumanSize(measure.size), doctorTmpMaxSizeKey, limitMB))
}

// doctorSizeMeasure is one bounded size measurement: regular files add their
// logical size, directories are walked, symlinks are never followed (they
// add nothing), and the measurement stops at the shared budget with the
// bounded flag on.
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

// walk sums the regular files under root, root included as an entry. An
// entry is processed before the budget is checked, so the measurement that
// stops at a bound still reports every byte it read before stopping.
func (m *doctorSizeMeasure) walk(root string) {
	_ = filepath.WalkDir(root, func(path string, d fs.DirEntry, err error) error {
		if err != nil {
			return nil // an unreadable entry is skipped, never fatal
		}
		m.entries++
		if !d.IsDir() && d.Type().IsRegular() {
			if info, err := d.Info(); err == nil {
				m.size += info.Size()
			}
		}
		if m.overBudget() {
			m.bounded = true
			return filepath.SkipAll
		}
		return nil
	})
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
// than four characters. The project root itself is never an entry.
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
	matches := []string{}
	for _, scanRoot := range doctorTmpScanRoots {
		entries, err := os.ReadDir(scanRoot)
		if err != nil {
			continue
		}
		for _, entry := range entries {
			entryName := entry.Name()
			if strings.HasPrefix(entryName, "wx-") || !strings.Contains(entryName, name) {
				continue
			}
			path := filepath.Join(scanRoot, entryName)
			if path == root {
				continue // the project itself is not a leftover entry
			}
			info, err := os.Lstat(path) // a symlink is named but never followed
			if err != nil || !doctorTmpEntryOwned(info) {
				continue
			}
			if now.Sub(info.ModTime()) < doctorTmpEntryMinAge {
				continue
			}
			matches = append(matches, path)
		}
	}
	if len(matches) == 0 {
		return
	}
	measure := newDoctorSizeMeasure()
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
	noun := "entries"
	if len(matches) == 1 {
		noun = "entry"
	}
	s.Warning(fmt.Sprintf("leftover /tmp entries of project '%s': %d %s, %s%s (mtime 24h+); task temporaries belong under %s",
		name, len(matches), noun, atLeast, platform.HumanSize(measure.size), filepath.Join(root, ".tmp", "<task>")))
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
