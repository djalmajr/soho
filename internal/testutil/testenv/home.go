package testenv

import (
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"
)

// testHomeParent is the single parent of this user's test homes:
// soho-test-homes-<uid> on unix, so users who share one temp root (a
// Linux /tmp with TMPDIR unset) never share or block each other's parent,
// and plain soho-test-homes on Windows, whose temp root is per-user.
var testHomeParent = testHomeParentName(os.Getuid())

// TestHomeParent returns the name of this user's test home parent
// under the temp root.
func TestHomeParent() string { return testHomeParent }

func testHomeParentName(uid int) string {
	if uid < 0 {
		return "soho-test-homes"
	}
	return "soho-test-homes-" + strconv.Itoa(uid)
}

const (
	// legacyTestHomePrefix names the test home directories created
	// directly in the temp root before the shared parent existed.
	legacyTestHomePrefix = "soho-test-home-"
	// legacyMovedPrefix names a legacy home moved into the private
	// parent for removal; it never parses as a <pid>-<random> home.
	legacyMovedPrefix = "legacy."
	// testHomeMaxAge is how long a soho-test-homes entry of a proved
	// dead pid must be untouched before the sweep removes it.
	testHomeMaxAge = time.Hour
	// legacyTestHomeMaxAge is the same bound for the legacy layout,
	// which carries no pid in its name.
	legacyTestHomeMaxAge = 24 * time.Hour
)

// NewTestHome creates a fresh home directory for a test suite and returns
// its path with the cleanup that removes it. The suite calls the cleanup
// from its RunTests callback, as it called os.RemoveAll on the old
// per-package temp directory.
//
// The home lives under <os.TempDir()>/soho-test-homes-<uid>/, one parent
// whose entries the next sweep cleans: a suite killed by a timeout or a
// signal never reaches its cleanup callback, and per-package
// os.MkdirTemp("", "soho-test-home-") homes accumulated as orphans (59
// on the reference Mac, 324 at the worst). The parent stays in the system
// temp on purpose: a home inside the repository tree makes the tests' Git
// repository discovery find soho itself, and Go's t.TempDir() already
// lives in the system temp.
//
// gone reports whether a pid reads as proved absent; only a proved
// absence removes an entry, and a nil gone keeps every entry. The caller
// supplies the platform liveness read (internal/platform
// ProcStartIdentity); this package stays a leaf so the platform package's
// own tests can use it without an import cycle.
func NewTestHome(gone func(pid int) bool) (string, func(), error) {
	return newTestHomeIn(os.TempDir(), gone)
}

// newTestHomeIn is NewTestHome with the temp root injected as a
// parameter, so the tests run entirely inside their own t.TempDir(). It
// sweeps the shared parent and the legacy layout first, then creates the
// home as <pid>-<random> under the shared parent; the returned cleanup
// removes only the home and leaves the parent for the next sweep.
func newTestHomeIn(root string, gone func(pid int) bool) (string, func(), error) {
	parent := filepath.Join(root, testHomeParent)
	if err := os.Mkdir(parent, 0o700); err != nil && !os.IsExist(err) {
		return "", nil, err
	}
	if err := checkTestHomeParent(parent); err != nil {
		return "", nil, err
	}
	sweepTestHomes(root, time.Now(), gone)
	home, err := os.MkdirTemp(parent, strconv.Itoa(os.Getpid())+"-")
	if err != nil {
		return "", nil, err
	}
	return home, func() { _ = os.RemoveAll(home) }, nil
}

// checkTestHomeParent refuses a parent that is a symlink, not a
// directory, owned by another user or open to group or other access, so
// neither the sweep nor a new home goes through a path someone else
// planted. The threat it covers is another user: the parent is this
// user's own private directory and the temp root of a shared host is
// sticky, so only the same user could swap it after the check.
func checkTestHomeParent(parent string) error {
	info, err := os.Lstat(parent)
	if err != nil {
		return err
	}
	if info.Mode()&os.ModeSymlink != 0 || !info.IsDir() || !sameTestHomeOwner(info) || !privateTestHomeParent(info) {
		return fmt.Errorf("test home parent %s is not a private directory of this user (symlink, other owner or group/other access): remove it if it is yours, or set TMPDIR to a private directory, and run the tests again", parent)
	}
	return nil
}

// sweepTestHomes removes the orphan test homes of this user under root:
// the entries of <root>/<testHomeParent>/ whose pid reads as proved gone
// and whose mtime is at least testHomeMaxAge old, plus the legacy
// <root>/soho-test-home-* directories at least legacyTestHomeMaxAge old.
// A home of a running process is never removed; an absent or unsafe
// parent keeps everything, legacy homes included. Removal goes through
// an os.Root opened on the checked parent, so a symlink entry is never
// followed out of it. now and gone are injected so the tests fix the
// clock and the liveness read.
func sweepTestHomes(root string, now time.Time, gone func(pid int) bool) {
	parent := filepath.Join(root, testHomeParent)
	if checkTestHomeParent(parent) != nil {
		return
	}
	r, err := os.OpenRoot(parent)
	if err != nil {
		return
	}
	defer r.Close()
	if entries, err := fs.ReadDir(r.FS(), "."); err == nil {
		for _, entry := range entries {
			pid, _, ok := parseTestHomeName(entry.Name())
			if !ok || gone == nil {
				continue // a name outside the format, or no liveness read, is kept
			}
			info, err := r.Lstat(entry.Name())
			if err != nil || !removableTestHome(info, now, testHomeMaxAge) || !gone(pid) {
				continue // running or unknown keeps the home
			}
			// An entry that vanished mid-sweep is ignored.
			_ = r.RemoveAll(entry.Name())
		}
	}
	sweepLegacyTestHomes(root, r, now)
}

// sweepLegacyTestHomes removes the aged legacy homes of root through the
// private parent r. Each candidate is first renamed into the parent: in
// a sticky shared temp root only the entry's owner can rename it, so the
// entry that arrives is the one this user owns, and nobody else can
// replace it inside the private parent before it is checked again and
// removed. An entry that fails the second check goes back to its place.
func sweepLegacyTestHomes(root string, r *os.Root, now time.Time) {
	entries, err := os.ReadDir(root)
	if err != nil {
		return
	}
	for _, entry := range entries {
		name := entry.Name()
		if !strings.HasPrefix(name, legacyTestHomePrefix) || len(name) == len(legacyTestHomePrefix) {
			continue
		}
		path := filepath.Join(root, name)
		info, err := os.Lstat(path)
		if err != nil || !removableTestHome(info, now, legacyTestHomeMaxAge) {
			continue
		}
		moved := legacyMovedPrefix + name
		if err := os.Rename(path, filepath.Join(r.Name(), moved)); err != nil {
			continue
		}
		info, err = r.Lstat(moved)
		if err != nil || !removableTestHome(info, now, legacyTestHomeMaxAge) {
			_ = os.Rename(filepath.Join(r.Name(), moved), path)
			continue
		}
		_ = r.RemoveAll(moved)
	}
}

// removableTestHome reports whether info, read with Lstat, names a
// directory of the current user, not a symlink, whose mtime is at least
// maxAge before now.
func removableTestHome(info os.FileInfo, now time.Time, maxAge time.Duration) bool {
	if info.Mode()&os.ModeSymlink != 0 || !info.IsDir() {
		return false
	}
	if !sameTestHomeOwner(info) {
		return false
	}
	return now.Sub(info.ModTime()) >= maxAge
}

// parseTestHomeName splits a <pid>-<random> home name; a name outside
// that format (no dash, a non-positive or unparsable pid, an empty
// random part) is not a home and is kept.
func parseTestHomeName(name string) (int, string, bool) {
	dash := strings.Index(name, "-")
	if dash <= 0 {
		return 0, "", false
	}
	pid, err := strconv.Atoi(name[:dash])
	if err != nil || pid <= 0 {
		return 0, "", false
	}
	random := name[dash+1:]
	if random == "" {
		return 0, "", false
	}
	return pid, random, true
}
