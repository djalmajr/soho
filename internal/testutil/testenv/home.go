package testenv

import (
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"
)

const (
	// testHomeParent is the single shared parent of every test home.
	testHomeParent = "soho-test-homes"
	// legacyTestHomePrefix names the test home directories created
	// directly in the temp root before the shared parent existed.
	legacyTestHomePrefix = "soho-test-home-"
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
// The home lives under <os.TempDir()>/soho-test-homes/, one shared parent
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
	sweepTestHomes(root, time.Now(), gone)
	parent := filepath.Join(root, testHomeParent)
	if err := os.MkdirAll(parent, 0o700); err != nil {
		return "", nil, err
	}
	home, err := os.MkdirTemp(parent, strconv.Itoa(os.Getpid())+"-")
	if err != nil {
		return "", nil, err
	}
	return home, func() { _ = os.RemoveAll(home) }, nil
}

// sweepTestHomes removes the orphan test homes of this user under root:
// the entries of <root>/soho-test-homes/ whose pid reads as proved gone
// and whose mtime is at least testHomeMaxAge old, plus the legacy
// <root>/soho-test-home-* directories at least legacyTestHomeMaxAge old.
// A home of a running process is never removed; an unreadable or absent
// parent keeps everything and the sweep goes on. now and gone are
// injected so the tests fix the clock and the liveness read.
func sweepTestHomes(root string, now time.Time, gone func(pid int) bool) {
	entries, err := os.ReadDir(filepath.Join(root, testHomeParent))
	if err == nil {
		for _, entry := range entries {
			pid, _, ok := parseTestHomeName(entry.Name())
			if !ok {
				continue // a name outside the format is kept
			}
			path := filepath.Join(root, testHomeParent, entry.Name())
			if !removableTestHome(path, now, testHomeMaxAge) {
				continue
			}
			if gone == nil || !gone(pid) {
				continue // running or unknown keeps the home
			}
			// An entry that vanished mid-sweep is ignored.
			_ = os.RemoveAll(path)
		}
	}
	legacy, err := os.ReadDir(root)
	if err != nil {
		return
	}
	for _, entry := range legacy {
		name := entry.Name()
		if !strings.HasPrefix(name, legacyTestHomePrefix) || len(name) == len(legacyTestHomePrefix) {
			continue
		}
		path := filepath.Join(root, name)
		if !removableTestHome(path, now, legacyTestHomeMaxAge) {
			continue
		}
		_ = os.RemoveAll(path)
	}
}

// removableTestHome reports whether path is a directory of the current
// user, not a symlink, whose mtime is at least maxAge before now.
func removableTestHome(path string, now time.Time, maxAge time.Duration) bool {
	link, err := os.Lstat(path)
	if err != nil {
		return false // gone or unreadable: nothing to remove
	}
	if link.Mode()&os.ModeSymlink != 0 {
		return false
	}
	info, err := os.Stat(path)
	if err != nil {
		return false
	}
	if !info.IsDir() {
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
