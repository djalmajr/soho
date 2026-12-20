package cli

import (
	"fmt"
	"io/fs"
	"net"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/djalmajr/soho/internal/core"
	"github.com/djalmajr/soho/internal/platform"
)

// copyIdentityInside requires the held path itself to exist, then compares
// each existing ancestor with the target by filesystem identity.
func copyIdentityInside(target fs.FileInfo, held string) bool {
	if _, err := os.Stat(held); err != nil {
		return false
	}
	for p := filepath.Clean(held); ; p = filepath.Dir(p) {
		info, err := os.Stat(p)
		if err != nil {
			return false
		}
		if os.SameFile(target, info) {
			return true
		}
		if p == filepath.Dir(p) {
			return false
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
	blockers, err := copyDeletionGuardsMode(path, owner, sd, env, cwd, anyOwner, false)
	if err != nil || len(blockers) == 0 {
		return "", err
	}
	return blockers[0], nil
}

// copyDeletionGuardsFor is copyDeletionGuardFor returning every blocker
// holding the copy, in registry order, for the gc preview.
func copyDeletionGuardsFor(path, owner, sd string, env platform.Env, cwd string, anyOwner bool) ([]string, error) {
	return copyDeletionGuardsMode(path, owner, sd, env, cwd, anyOwner, true)
}

func copyDeletionGuardsMode(path, owner, sd string, env platform.Env, cwd string, anyOwner, all bool) ([]string, error) {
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
		for _, row := range rows {
			if (anyOwner || row.Owner != owner) && copyIdentityInside(target, row.Path) {
				held, err := os.Stat(row.Path)
				if err == nil && !os.SameFile(target, held) {
					blockers = append(blockers, fmt.Sprintf("holds %s registered by %s", row.Path, row.Owner))
					if !all {
						return blockers, nil
					}
				}
			}
		}
		snapshots, err := readReviewSnapshots(dir)
		if err != nil {
			return nil, fmt.Errorf("cannot read snapshot registry %s (%v); fix it and retry", filepath.Join(dir, "snapshots.tsv"), err)
		}
		for _, row := range snapshots {
			for _, held := range []string{row[1], row[3]} {
				if copyIdentityInside(target, held) {
					blockers = append(blockers, fmt.Sprintf("holds %s registered by %s", held, row[0]))
					if !all {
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

// liveHerdrCoreSocket returns the control socket of a Herdr Core still
// listening under the copy root, or "" when none is. The scan is the fixed
// e2e layout — <copy>/.tmp/e2e/home/.local/state/herdr-core/<profile>/*.sock
// (e2e/scripts/run.sh:39), one profile directory deep, never a recursive
// walk of the copy. A socket counts as live only when a unix dial to it
// succeeds within liveHerdrCoreDialBound, so a stale socket file reads as
// none and never blocks a removal.
func liveHerdrCoreSocket(copyRoot string) string {
	matches, err := filepath.Glob(filepath.Join(copyRoot, ".tmp", "e2e", "home", ".local", "state", "herdr-core", "*", "*.sock"))
	if err != nil {
		return ""
	}
	for _, match := range matches {
		conn, err := net.DialTimeout("unix", match, liveHerdrCoreDialBound)
		if err != nil {
			continue
		}
		_ = conn.Close()
		return match
	}
	return ""
}

// liveHerdrCoreKept is the kept-line cause of a copy hosting a live core:
// the socket and the command that stops the core under the fake home the
// e2e suite started it in. soho never runs the command itself.
func liveHerdrCoreKept(copyRoot, socket string) string {
	return fmt.Sprintf("live Herdr Core control socket %s; stop it with: env -i HOME=%s PATH=/usr/bin:/bin:/usr/sbin:/sbin hc server stop",
		socket, filepath.Join(copyRoot, ".tmp", "e2e", "home"))
}
