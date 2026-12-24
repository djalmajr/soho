package cli

import (
	"fmt"
	"io/fs"
	"net"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"time"

	"github.com/djalmajr/soho/internal/core"
	"github.com/djalmajr/soho/internal/platform"
)

// copyIdentityInside requires the held path itself to exist, then compares
// each existing ancestor with the target by filesystem identity.
func copyIdentityInside(target fs.FileInfo, held string) bool {
	inside, unread := copyIdentityWithin(target, held)
	return inside && !unread
}

// copyIdentityWithin is copyIdentityInside that tells a held path that does
// not exist (not inside) from one that cannot be read: unread is then true,
// and inside says whether a readable ancestor of it is the target.
func copyIdentityWithin(target fs.FileInfo, held string) (inside, unread bool) {
	if _, err := os.Stat(held); err != nil {
		if pathAbsent(err) {
			return false, false
		}
		unread = true
	}
	for p := filepath.Clean(held); ; p = filepath.Dir(p) {
		info, err := os.Stat(p)
		if err != nil && !unread {
			return false, false
		}
		if err == nil && os.SameFile(target, info) {
			return true, unread
		}
		if p == filepath.Dir(p) {
			return false, unread
		}
	}
}

// copyGuardRoot maps a configured scan root to its resolved spelling once.
// Registered paths outside those roots are checked from the filesystem root.
// When roots overlap (a copies_dir link inside TMPDIR), the most specific
// root that holds the path wins, so a configured root's own link is never
// judged as an ancestor below a wider root.
func copyGuardRoot(path string, env platform.Env, cwd string) (string, string) {
	bestRoot, bestPath, bestLen := "", "", -1
	for _, raw := range core.CopiesScanDirs(env, cwd) {
		resolved, err := filepath.EvalSymlinks(raw)
		if err != nil {
			continue
		}
		for _, base := range []string{filepath.Clean(raw), resolved} {
			rel, err := filepath.Rel(base, path)
			if err == nil && rel != ".." && !strings.HasPrefix(rel, ".."+string(filepath.Separator)) && len(base) > bestLen {
				bestRoot, bestPath, bestLen = resolved, filepath.Join(resolved, rel), len(base)
			}
		}
	}
	if bestLen >= 0 {
		return bestRoot, bestPath
	}
	// Resolving system aliases above the scan root is necessary for legacy
	// registered paths. Other ancestor links remain visible below the root.
	p := filepath.Clean(path)
	for _, alias := range []string{"/var", "/tmp"} {
		if p == alias || strings.HasPrefix(p, alias+string(filepath.Separator)) {
			if resolved, err := filepath.EvalSymlinks(alias); err == nil && resolved == "/private"+alias {
				p = resolved + strings.TrimPrefix(p, alias)
				break
			}
		}
	}
	return filepath.VolumeName(p) + string(filepath.Separator), p
}

func copyAncestorGuard(path string, env platform.Env, cwd string) string {
	root, p := copyGuardRoot(path, env, cwd)
	if p == root {
		root = filepath.VolumeName(p) + string(filepath.Separator)
	}
	for p = filepath.Dir(p); p != root; p = filepath.Dir(p) {
		if p == filepath.Dir(p) {
			return "cannot verify the copy root"
		}
		info, err := os.Lstat(p)
		if err != nil {
			return "cannot verify the copy path"
		}
		if info.Mode()&os.ModeSymlink != 0 {
			return fmt.Sprintf("an ancestor is a symbolic link (%s)", p)
		}
	}
	return ""
}

// copyDeletionGuard runs after main's path check and before a destructive
// action. Registry read errors are distinct from ordinary refusals.
func copyDeletionGuard(path, owner, sd string, env platform.Env, cwd string) (string, error) {
	return copyDeletionGuardFor(path, owner, sd, env, cwd, false)
}

// copyDeletionGuardFor is copyDeletionGuard that, with anyOwner, also
// refuses a copy holding a registered copy of the same owner. gc sets it
// for a candidate admitted by the empty-.git exception (gcAllowEmptyGit):
// that decision was made on an earlier registry read, and a copy registered
// inside it since then must keep the parent (R593). It returns the first
// blocker only; the gc preview uses copyDeletionGuardsFor, which returns
// every blocker, so a planned first blocker cannot hide a second one
// that persists (SOH-399 F1).
func copyDeletionGuardFor(path, owner, sd string, env platform.Env, cwd string, anyOwner bool) (string, error) {
	blockers, err := copyDeletionGuardsMode(path, owner, sd, env, cwd, copyGuardMode{anyOwner: anyOwner})
	if err != nil || len(blockers) == 0 {
		return "", err
	}
	return blockers[0], nil
}

// copyDeletionGuardsFor is copyDeletionGuardFor returning every blocker
// holding the copy, in registry order, for the gc preview.
func copyDeletionGuardsFor(path, owner, sd string, env platform.Env, cwd string, anyOwner bool) ([]string, error) {
	return copyDeletionGuardsMode(path, owner, sd, env, cwd, copyGuardMode{anyOwner: anyOwner, all: true})
}

// copyGuardMode is how copyDeletionGuardsMode runs. all returns every
// blocker. The other three belong to the decision before a second removal
// (removalGate.secondDecision): strict makes a held path inside the copy
// that cannot be read a blocker too, remap gives the current path of a row
// that names the copy from before its rename, and rows are the lines the
// run read before, for one that left the registry since.
type copyGuardMode struct {
	anyOwner, all, strict bool
	remap                 func(string) string
	rows                  []core.CopyRow
}

func copyDeletionGuardsMode(path, owner, sd string, env platform.Env, cwd string, mode copyGuardMode) ([]string, error) {
	holds := func(target fs.FileInfo, held string) bool {
		if mode.remap != nil {
			held = mode.remap(held)
		}
		inside, unread := copyIdentityWithin(target, held)
		if !inside || unread {
			return inside && mode.strict
		}
		info, err := os.Stat(held)
		return err == nil && !os.SameFile(target, info)
	}
	if cause := copyAncestorGuard(path, env, cwd); cause != "" {
		return []string{cause}, nil
	}
	target, err := os.Stat(path)
	if err != nil {
		return []string{"cannot verify the copy path"}, nil
	}
	dirs := []string{sd}
	if hint := registryDestination(env); hint != "" {
		a, ae := os.Stat(sd)
		b, be := os.Stat(hint)
		if filepath.Clean(sd) != filepath.Clean(hint) && (ae != nil || be != nil || !os.SameFile(a, b)) {
			dirs = append(dirs, hint)
		}
	}
	blockers := []string{}
	for _, dir := range dirs {
		rows, err := core.ReadCopies(dir)
		if err != nil {
			return nil, fmt.Errorf("cannot read copy registry %s (%v); fix it and retry", core.CopiesFile(dir), err)
		}
		for _, row := range append(rows, mode.rows...) {
			if (mode.anyOwner || row.Owner != owner) && holds(target, row.Path) {
				blockers = append(blockers, fmt.Sprintf("holds %s registered by %s", row.Path, row.Owner))
				if !mode.all {
					return blockers, nil
				}
			}
		}
		snapshots, err := readReviewSnapshots(dir)
		if err != nil {
			return nil, fmt.Errorf("cannot read snapshot registry %s (%v); fix it and retry", filepath.Join(dir, "snapshots.tsv"), err)
		}
		for _, row := range snapshots {
			for _, held := range []string{row[1], row[3]} {
				if holds(target, held) {
					blockers = append(blockers, fmt.Sprintf("holds %s registered by %s", held, row[0]))
					if !mode.all {
						return blockers, nil
					}
				}
			}
		}
	}
	return blockers, nil
}

// liveHerdrCoreDialBound bounds the liveness dial: a core that does not
// answer within it reads as gone, like a socket file no listener holds.
const liveHerdrCoreDialBound = 500 * time.Millisecond

// liveCoreScanRel is the fixed e2e layout below a copy root
// (<copy>/.tmp/e2e/home/.local/state/herdr-core, e2e/scripts/run.sh:39).
// The scan enumerates these components literally — no glob over the root,
// so a root whose spelling contains glob metacharacters stays a literal
// directory name (SOH-865 F2) — one profile directory deep below
// herdr-core, never a recursive walk of the copy.
var liveCoreScanRel = []string{".tmp", "e2e", "home", ".local", "state", "herdr-core"}

// liveCoreScan is one copy root's liveness scan. socket is the path of
// a control socket that answered the liveness dial after being proved to
// sit inside the resolved copy root. refused lists the candidates never
// dialed: a symlink component, or a resolved path outside the copy root,
// keeps their location unproven (SOH-865 F1). A refused candidate is
// treated as live — the copy is kept — so a hostile link never lets a live
// core be deleted.
//
// A socket counts as live only when a unix dial to it succeeds within
// liveHerdrCoreDialBound, so a stale socket file reads as none and never
// blocks a removal. The dial runs on the resolved path: a link swapped in
// after the proof cannot redirect it outside the copy.
//
// unread is the first path the scan could not look at. The first checks of
// a removal ignore it, because nothing below it can be removed yet; the
// decision before a second removal keeps the copy (undecided).
type liveCoreScan struct {
	socket  string
	refused []string
	unread  string
}

// undecided is the kept-line cause of a scan that kept the copy or could not
// look everywhere, "" when it proved that no live core is there.
func (s liveCoreScan) undecided(copyRoot string) string {
	switch {
	case s.kept():
		return s.keptLine(copyRoot)
	case s.unread != "":
		return fmt.Sprintf("%s could not be read; the copy is kept so a live Herdr Core is never deleted", s.unread)
	}
	return ""
}

// miss records a path the scan could not look at.
func (s *liveCoreScan) miss(path string, err error) {
	if s.unread == "" && !pathAbsent(err) {
		s.unread = path
	}
}

// kept reports whether the scan keeps the copy: a live socket answered, or
// a candidate could not be proved inside the copy.
func (s liveCoreScan) kept() bool { return s.socket != "" || len(s.refused) > 0 }

// keptLine is the kept-line cause of the scan under copyRoot.
func (s liveCoreScan) keptLine(copyRoot string) string {
	if s.socket != "" {
		return liveHerdrCoreKept(copyRoot, s.socket)
	}
	return fmt.Sprintf("control socket path(s) %s could not be proven inside the copy; the copy is kept so a live Herdr Core is never deleted",
		strings.Join(s.refused, ", "))
}

// liveHerdrCoreSocket returns the control socket of a Herdr Core still
// listening inside the copy root, or "" when none is. Candidates that fail
// the inside-the-copy proof are refused and read as none here; the removal
// paths use liveHerdrCoreScan, which also keeps on a refusal.
func liveHerdrCoreSocket(copyRoot string) string {
	return liveHerdrCoreScan(copyRoot).socket
}

func liveHerdrCoreScan(copyRoot string) liveCoreScan {
	scan := liveCoreScan{}
	root, err := filepath.EvalSymlinks(copyRoot)
	if err != nil {
		scan.miss(copyRoot, err)
		return scan
	}
	dir := root
	for _, component := range liveCoreScanRel {
		dir = filepath.Join(dir, component)
		info, err := os.Lstat(dir)
		if err != nil {
			scan.miss(dir, err)
			return scan
		}
		if info.Mode()&os.ModeSymlink != 0 {
			return liveCoreScan{refused: []string{dir}}
		}
		if !info.IsDir() {
			return scan
		}
	}
	profiles, err := os.ReadDir(dir)
	if err != nil {
		scan.miss(dir, err)
		return scan
	}
	for _, profile := range profiles {
		profilePath := filepath.Join(dir, profile.Name())
		info, err := os.Lstat(profilePath)
		if err != nil {
			scan.miss(profilePath, err)
			continue
		}
		if info.Mode()&os.ModeSymlink != 0 {
			scan.refused = append(scan.refused, profilePath)
			continue
		}
		if !info.IsDir() {
			continue
		}
		sockets, err := os.ReadDir(profilePath)
		if err != nil {
			scan.miss(profilePath, err)
			continue
		}
		for _, entry := range sockets {
			if !strings.HasSuffix(entry.Name(), ".sock") {
				continue
			}
			socketPath := filepath.Join(profilePath, entry.Name())
			info, err := os.Lstat(socketPath)
			if err != nil {
				scan.miss(socketPath, err)
				continue
			}
			if info.Mode()&os.ModeSymlink != 0 {
				scan.refused = append(scan.refused, socketPath)
				continue
			}
			resolved, err := filepath.EvalSymlinks(socketPath)
			if err != nil || !pathInsideCleanRoot(root, resolved) {
				scan.refused = append(scan.refused, socketPath)
				continue
			}
			conn, err := net.DialTimeout("unix", resolved, liveHerdrCoreDialBound)
			if err != nil {
				continue
			}
			_ = conn.Close()
			scan.socket = socketPath
			return scan
		}
	}
	return scan
}

// pathInsideCleanRoot reports whether path sits strictly below root.
func pathInsideCleanRoot(root, path string) bool {
	rel, err := filepath.Rel(root, path)
	return err == nil && rel != "." && rel != ".." && !strings.HasPrefix(rel, ".."+string(filepath.Separator))
}

// liveNestedCoreKept returns the kept-line cause when a copy registered
// under parent hosts a live Herdr Core: the recursive removal of parent
// would delete that core with it (SOH-865 F3), so the parent is kept and
// the line names the child. remap, when not nil, translates a registered
// child path to its current spelling — the copies release phase two renames
// the whole tree to a discard name before removing it.
//
// Containment is by filesystem identity, not by spelling (SOH-865 review
// round 2 F1): a child registered through a symlink alias, the macOS
// /tmp → /private/tmp system alias or a case alias is nested too, and the
// lexical compare that missed it let the parent's removal delete its live
// core.
func liveNestedCoreKept(parent string, rows []core.CopyRow, remap func(string) string) string {
	parentCanonical, parentOK := canonicalCopyPath(parent)
	for _, row := range rows {
		if row.Path == parent || !nestedCopyInside(parent, parentCanonical, parentOK, row.Path) {
			continue
		}
		child := row.Path
		if remap != nil {
			child = remap(row.Path)
		}
		if scan := liveHerdrCoreScan(child); scan.kept() {
			return fmt.Sprintf("nested copy %s: %s", row.Path, scan.keptLine(child))
		}
	}
	return ""
}

// liveNestedCoreKeptFresh runs liveNestedCoreKept on a registry read taken
// at removal time, so a child registered after the run's first snapshot
// still keeps its parent (SOH-865 review round 2 F1). The lock discipline
// is the caller's: a path that holds the registry lock reads under it, and
// the others read the way they read elsewhere at removal time
// (copyDeletionGuard). When the fresh read fails the caller's snapshot rows
// stay: the check runs on the best registry the run can read.
func liveNestedCoreKeptFresh(parent, sd string, snapshot []core.CopyRow, remap func(string) string) string {
	rows, err := core.ReadCopies(sd)
	if err != nil {
		rows = snapshot
	}
	return liveNestedCoreKept(parent, rows, remap)
}

// removalGate is the last check a removal runs right before the recursive
// removal, after the hook window (SOH-865 slice 2): the claim a removal
// path wrote before its nested check makes every registration inside the
// parent fail (core.UpsertCopies), and the gate closes what is left — a
// registered child nested in the target with a live core on a fresh
// registry read, or a registration the claim refused inside the target
// (recorded in the sidecar): either keeps the copy, the removal is
// abandoned and the gate's caller clears the claim. sd is the state dir;
// snapshot are the rows the run read before (the fallback of the fresh
// read); remap translates a registered child path to its current spelling
// when the tree moved (the copies release phase two, the gc idle discard).
// env, cwd, owner and allowEmptyGit are what the caller's own checks ran
// with, for secondDecision.
type removalGate struct {
	sd            string
	snapshot      []core.CopyRow
	remap         func(string) string
	env           platform.Env
	cwd           string
	owner         string
	allowEmptyGit bool
}

// secondDecision is the caller's whole decision again, after the closed
// folders of target were opened and before its second removal: the path
// check, the deletion guard, the live-core scan of the copy and of every
// copy registered inside it, and the gate. Unlike the first time, what still
// cannot be read keeps the copy. It returns the cause and the check it comes
// from; "" lets the removal run.
func (g removalGate) secondDecision(target string, parent fs.FileInfo) (keptKind, string) {
	resolved, cause := copyPathCheck(target, g.env, g.cwd, g.allowEmptyGit, true)
	if cause != "" {
		return keptByPath, cause
	}
	// The checks read by path and the removal goes through the descriptor:
	// both must still be the same directory.
	now, err := statByHandle(filepath.Dir(target))
	if err != nil || resolved != target || !os.SameFile(now, parent) {
		return keptByPath, errCopyChanged.Error()
	}
	held, err := copyDeletionGuardsMode(target, g.owner, g.sd, g.env, g.cwd, copyGuardMode{anyOwner: g.allowEmptyGit, strict: true, remap: g.remap, rows: g.snapshot})
	if err != nil {
		return keptByRead, err.Error()
	}
	if len(held) > 0 {
		return keptByGuard, held[0]
	}
	if cause := liveHerdrCoreScan(target).undecided(target); cause != "" {
		return keptByCore, cause
	}
	rows, err := core.ReadCopies(g.sd)
	if err != nil {
		return keptByRead, fmt.Sprintf("cannot read copy registry %s (%v)", core.CopiesFile(g.sd), err)
	}
	canonical, ok := canonicalCopyPath(target)
	for _, row := range append(rows, g.snapshot...) {
		child := row.Path
		if g.remap != nil {
			child = g.remap(child)
		}
		if child == target || !nestedCopyInside(target, canonical, ok, child) {
			continue
		}
		if cause := liveHerdrCoreScan(child).undecided(child); cause != "" {
			return keptByCore, fmt.Sprintf("nested copy %s: %s", row.Path, cause)
		}
	}
	return keptByGate, g.keepCause(target)
}

// remapRenamed gives the current path of a registered path at or below a
// copy that was renamed from old to current beside itself, and any other
// path as it is. The registered spelling may reach the copy's folder through
// a link or, where names ignore case, in another case: the ancestor that
// names the copy is found by the identity of its parent.
func remapRenamed(old, current string) func(string) string {
	parent, parentErr := os.Stat(filepath.Dir(old))
	foldCase := runtime.GOOS == "darwin" || runtime.GOOS == "windows"
	return func(path string) string {
		if path == old || inside(old, path) {
			return current + strings.TrimPrefix(path, old)
		}
		if parentErr != nil {
			return path
		}
		for p := filepath.Clean(path); p != filepath.Dir(p); p = filepath.Dir(p) {
			if base := filepath.Base(p); base != filepath.Base(old) && !(foldCase && strings.EqualFold(base, filepath.Base(old))) {
				continue
			}
			if info, err := os.Stat(filepath.Dir(p)); err == nil && os.SameFile(parent, info) {
				return current + strings.TrimPrefix(filepath.Clean(path), p)
			}
		}
		return path
	}
}

// keepCause returns the kept-line cause when the removal of target must be
// abandoned: a live claim covers target and the fresh registry read finds
// a nested live core, or a refusal was recorded inside target. "" lets the
// removal run. A claim or registry read that fails keeps the copy: the
// gate cannot prove the window is clean.
func (g removalGate) keepCause(target string) string {
	unlock, err := core.LockCopies(g.sd)
	if err != nil {
		return fmt.Sprintf("cannot lock the registry for the removal check (%v)", err)
	}
	claims, refusals, readErr := core.ReadCopiesRemovingHeld(g.sd)
	unlock()
	if readErr != nil {
		return fmt.Sprintf("cannot read the removing claims (%v)", readErr)
	}
	covered := false
	for _, claim := range claims {
		if core.RemovingClaimStale(claim.PID, claim.Started) {
			continue
		}
		if removalClaimCovers(claim.Path, target) {
			covered = true
			break
		}
	}
	if !covered {
		return ""
	}
	rows, err := core.ReadCopies(g.sd)
	if err != nil {
		return fmt.Sprintf("cannot read copy registry %s (%v)", core.CopiesFile(g.sd), err)
	}
	if cause := liveNestedCoreKept(target, rows, g.remap); cause != "" {
		return cause
	}
	for _, refusal := range refusals {
		if removalClaimCovers(target, refusal.Target) {
			return fmt.Sprintf("registration of %s was refused while the copy was being removed; the removal is abandoned", refusal.Target)
		}
	}
	return ""
}

// removalClaimCovers reports whether candidate sits at or below parent by
// filesystem identity — the containment the nested checks run (canonical
// spellings, case folded on darwin and Windows), so a claim, a row or a
// refused target spelled through an alias, the macOS system alias or a
// case alias is covered too.
func removalClaimCovers(parent, candidate string) bool {
	parentCanonical, parentOK := canonicalCopyPath(parent)
	return nestedCopyInside(parent, parentCanonical, parentOK, candidate)
}

// nestedCopyInside reports whether the registered copy candidate sits under
// parent by filesystem identity: the canonical spellings of both —
// canonicalCopyPath, the resolution copies add and release already apply,
// so a row spelled through a symlink alias or the macOS /tmp → /private/tmp
// system alias compares as the path it names — and, when a canonical form
// is unavailable, the spellings themselves.
func nestedCopyInside(parent, parentCanonical string, parentOK bool, candidate string) bool {
	if copyPathSpelledInside(parent, candidate) {
		return true
	}
	if !parentOK {
		return false
	}
	childCanonical, ok := canonicalCopyPath(candidate)
	if !ok {
		return false
	}
	return copyPathSpelledInside(parentCanonical, childCanonical)
}

// copyPathSpelledInside is inside with the case folding of
// mutationPathContains: darwin and Windows compare case-insensitively,
// because EvalSymlinks keeps the case a macOS volume reports and a
// case-alias row would stay invisible to a lexical compare (SOH-865
// review round 2 F1).
func copyPathSpelledInside(parent, candidate string) bool {
	if runtime.GOOS == "darwin" || runtime.GOOS == "windows" {
		return inside(strings.ToLower(parent), strings.ToLower(candidate))
	}
	return inside(parent, candidate)
}

// liveHerdrCoreKept is the kept-line cause of a copy hosting a live core:
// the socket and the command that stops the core under the fake home the
// e2e suite started it in. The home goes through the POSIX shell-quoting
// rule so a copy root with spaces or shell metacharacters keeps the home
// one shell word (SOH-865 F6). soho never runs the command itself.
func liveHerdrCoreKept(copyRoot, socket string) string {
	return fmt.Sprintf("live Herdr Core control socket %s; stop it with: env -i HOME=%s PATH=/usr/bin:/bin:/usr/sbin:/sbin hc server stop",
		socket, reopenShellQuote(filepath.Join(copyRoot, ".tmp", "e2e", "home")))
}
