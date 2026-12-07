package testenv

import (
	"errors"
	"os"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"
)

func mkdirAged(t *testing.T, path string, age time.Duration) string {
	t.Helper()
	if err := os.MkdirAll(path, 0o700); err != nil {
		t.Fatal(err)
	}
	stamp := time.Now().Add(-age)
	if err := os.Chtimes(path, stamp, stamp); err != nil {
		t.Fatal(err)
	}
	return path
}

func alwaysGone(int) bool { return true }

func TestNewTestHomeInCreatesHomeUnderSharedParent(t *testing.T) {
	root := t.TempDir()
	home, cleanup, err := newTestHomeIn(root, alwaysGone)
	if err != nil {
		t.Fatal(err)
	}
	parent := filepath.Join(root, testHomeParent)
	if filepath.Dir(home) != parent {
		t.Fatalf("home %q not under %q", home, parent)
	}
	name := filepath.Base(home)
	prefix := strconv.Itoa(os.Getpid()) + "-"
	if !strings.HasPrefix(name, prefix) || len(name) == len(prefix) {
		t.Fatalf("home name %q does not carry the pid prefix", name)
	}
	info, err := os.Stat(parent)
	if err != nil {
		t.Fatal(err)
	}
	if !info.IsDir() {
		t.Fatalf("the shared parent %q is not a directory", parent)
	}
	// Windows synthesizes mode bits from the read-only attribute, so the
	// 0700 the parent was created with is not what it reads back there.
	if got := info.Mode().Perm(); runtime.GOOS != "windows" && got != 0o700 {
		t.Fatalf("parent mode = %v, want 0700", got)
	}
	if _, err := os.Stat(home); err != nil {
		t.Fatal(err)
	}
	cleanup()
	if _, err := os.Lstat(home); !os.IsNotExist(err) {
		t.Fatalf("cleanup left the home: %v", err)
	}
	if _, err := os.Stat(parent); err != nil {
		t.Fatalf("cleanup removed the shared parent: %v", err)
	}
}

func TestNewTestHomeInSweepsBeforeCreating(t *testing.T) {
	root := t.TempDir()
	orphan := mkdirAged(t, filepath.Join(root, testHomeParent, "424242-1"), 2*testHomeMaxAge)
	if _, _, err := newTestHomeIn(root, alwaysGone); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Lstat(orphan); !os.IsNotExist(err) {
		t.Fatalf("newTestHomeIn left the orphan home: %v", err)
	}
}

func TestSweepKeepsFreshGonePidHomeAndRemovesTheAged(t *testing.T) {
	root := t.TempDir()
	parent := mkdirAged(t, filepath.Join(root, testHomeParent), 0)
	fresh := filepath.Join(parent, "424242-1")
	if err := os.Mkdir(fresh, 0o700); err != nil {
		t.Fatal(err)
	}
	aged := mkdirAged(t, filepath.Join(parent, "424243-1"), 2*testHomeMaxAge)
	sweepTestHomes(root, time.Now(), alwaysGone)
	if _, err := os.Lstat(fresh); err != nil {
		t.Fatalf("the sweep removed a home younger than %v: %v", testHomeMaxAge, err)
	}
	if _, err := os.Lstat(aged); !os.IsNotExist(err) {
		t.Fatalf("the sweep kept an aged home of a gone pid: %v", err)
	}
}

func TestSweepIgnoresSymlink(t *testing.T) {
	root := t.TempDir()
	parent := mkdirAged(t, filepath.Join(root, testHomeParent), 0)
	target := mkdirAged(t, filepath.Join(root, "target"), 2*testHomeMaxAge)
	link := filepath.Join(parent, "424244-1")
	if err := os.Symlink(target, link); err != nil {
		t.Skipf("symlinks unavailable: %v", err)
	}
	sweepTestHomes(root, time.Now(), alwaysGone)
	if _, err := os.Lstat(link); err != nil {
		t.Fatalf("the sweep removed a symlink: %v", err)
	}
	if _, err := os.Lstat(target); err != nil {
		t.Fatalf("the sweep removed the symlink target: %v", err)
	}
}

func TestSweepKeepsForeignOwnerHome(t *testing.T) {
	root := t.TempDir()
	parent := mkdirAged(t, filepath.Join(root, testHomeParent), 0)
	foreign := mkdirAged(t, filepath.Join(parent, "424249-1"), 2*testHomeMaxAge)
	saved := sameTestHomeOwner
	sameTestHomeOwner = func(os.FileInfo) bool { return false }
	t.Cleanup(func() { sameTestHomeOwner = saved })
	sweepTestHomes(root, time.Now(), alwaysGone)
	if _, err := os.Lstat(foreign); err != nil {
		t.Fatalf("the sweep removed a home of another user: %v", err)
	}
}

func TestSweepKeepsMalformedAndNonDirectoryNames(t *testing.T) {
	root := t.TempDir()
	parent := mkdirAged(t, filepath.Join(root, testHomeParent), 0)
	names := []string{
		"not-a-home",     // the pid part does not parse
		"12abc-3",        // the pid part does not parse
		"0-1",            // a pid of zero is not a process id
		"-5-1",           // the dash opens the name
		"424245-",        // the random part is empty
		"424246",         // no dash at all
		"soho-test-home", // the legacy prefix inside the parent
	}
	for _, name := range names {
		mkdirAged(t, filepath.Join(parent, name), 2*testHomeMaxAge)
	}
	file := filepath.Join(parent, "424247-1")
	if err := os.WriteFile(file, []byte("x"), 0o600); err != nil {
		t.Fatal(err)
	}
	aged := mkdirAged(t, filepath.Join(parent, "424248-1"), 2*testHomeMaxAge)
	sweepTestHomes(root, time.Now(), alwaysGone)
	for _, name := range names {
		if _, err := os.Lstat(filepath.Join(parent, name)); err != nil {
			t.Errorf("the sweep removed %q: %v", name, err)
		}
	}
	if _, err := os.Lstat(file); err != nil {
		t.Errorf("the sweep removed the plain file: %v", err)
	}
	if _, err := os.Lstat(aged); !os.IsNotExist(err) {
		t.Errorf("the control home survived: %v", err)
	}
}

func TestSweepLegacyBoundAndShapes(t *testing.T) {
	root := t.TempDir()
	mkdirAged(t, filepath.Join(root, testHomeParent), 0)
	fresh := mkdirAged(t, filepath.Join(root, legacyTestHomePrefix+"fresh"), 0)
	aged := mkdirAged(t, filepath.Join(root, legacyTestHomePrefix+"old"), 25*time.Hour)
	bare := mkdirAged(t, filepath.Join(root, legacyTestHomePrefix), 25*time.Hour)
	plain := filepath.Join(root, legacyTestHomePrefix+"file")
	if err := os.WriteFile(plain, []byte("x"), 0o600); err != nil {
		t.Fatal(err)
	}
	sweepTestHomes(root, time.Now(), alwaysGone)
	if _, err := os.Lstat(fresh); err != nil {
		t.Fatalf("the sweep removed a legacy home younger than %v: %v", legacyTestHomeMaxAge, err)
	}
	if _, err := os.Lstat(aged); !os.IsNotExist(err) {
		t.Fatalf("the sweep kept an aged legacy home: %v", err)
	}
	if _, err := os.Lstat(bare); err != nil {
		t.Fatalf("the sweep removed the bare legacy prefix: %v", err)
	}
	if _, err := os.Lstat(plain); err != nil {
		t.Fatalf("the sweep removed the legacy plain file: %v", err)
	}
}

func TestSweepNilGoneKeepsEveryHome(t *testing.T) {
	root := t.TempDir()
	kept := mkdirAged(t, filepath.Join(root, testHomeParent, "424250-1"), 2*testHomeMaxAge)
	sweepTestHomes(root, time.Now(), nil)
	if _, err := os.Lstat(kept); err != nil {
		t.Fatalf("the sweep removed a home with a nil liveness read: %v", err)
	}
}

func TestSweepMissingParentIsQuiet(t *testing.T) {
	root := t.TempDir()
	sweepTestHomes(root, time.Now(), alwaysGone)
	if _, err := os.Lstat(filepath.Join(root, testHomeParent)); !os.IsNotExist(err) {
		t.Fatalf("the sweep created the parent: %v", err)
	}
	if _, cleanup, err := newTestHomeIn(root, alwaysGone); err != nil {
		t.Fatal(err)
	} else {
		cleanup()
	}
	if _, err := os.Stat(filepath.Join(root, testHomeParent)); err != nil {
		t.Fatalf("newTestHomeIn did not create the parent: %v", err)
	}
}

func TestParentNameIsPerUser(t *testing.T) {
	if got := testHomeParentName(1000); got != "soho-test-homes-1000" {
		t.Fatalf("uid 1000 parent = %q", got)
	}
	if got := testHomeParentName(-1); got != "soho-test-homes" {
		t.Fatalf("no-uid parent = %q", got)
	}
}

func TestSweepNeverGoesThroughSymlinkedParent(t *testing.T) {
	root := t.TempDir()
	elsewhere := mkdirAged(t, filepath.Join(root, "elsewhere"), 0)
	victim := mkdirAged(t, filepath.Join(elsewhere, "424260-1"), 2*testHomeMaxAge)
	if err := os.Symlink(elsewhere, filepath.Join(root, testHomeParent)); err != nil {
		t.Skipf("symlinks unavailable: %v", err)
	}
	sweepTestHomes(root, time.Now(), alwaysGone)
	if _, err := os.Lstat(victim); err != nil {
		t.Fatalf("the sweep removed a directory through a symlinked parent: %v", err)
	}
	if _, _, err := newTestHomeIn(root, alwaysGone); err == nil || !strings.Contains(err.Error(), "not a private directory") {
		t.Fatalf("newTestHomeIn accepted a symlinked parent: %v", err)
	}
}

func TestParentWithGroupAccessIsRefusedAndNotSwept(t *testing.T) {
	root := t.TempDir()
	parent := mkdirAged(t, filepath.Join(root, testHomeParent), 0)
	orphan := mkdirAged(t, filepath.Join(parent, "424261-1"), 2*testHomeMaxAge)
	if err := os.Chmod(parent, 0o770); err != nil {
		t.Fatal(err)
	}
	if privateTestHomeParent(mustLstat(t, parent)) {
		t.Skip("this platform does not report group access in mode bits")
	}
	sweepTestHomes(root, time.Now(), alwaysGone)
	if _, err := os.Lstat(orphan); err != nil {
		t.Fatalf("the sweep ran in a parent open to the group: %v", err)
	}
	if _, _, err := newTestHomeIn(root, alwaysGone); err == nil {
		t.Fatal("newTestHomeIn accepted a parent open to the group")
	}
}

func mustLstat(t *testing.T, path string) os.FileInfo {
	t.Helper()
	info, err := os.Lstat(path)
	if err != nil {
		t.Fatal(err)
	}
	return info
}

func TestSweepRemovalStaysInTheCheckedParentAfterASwap(t *testing.T) {
	const windowsSharingViolation = syscall.Errno(32)
	root := t.TempDir()
	parent := mkdirAged(t, filepath.Join(root, testHomeParent), 0)
	orphanName := "424262-1"
	mkdirAged(t, filepath.Join(parent, orphanName), 2*testHomeMaxAge)
	elsewhere := mkdirAged(t, filepath.Join(root, "elsewhere"), 0)
	other := mkdirAged(t, filepath.Join(elsewhere, orphanName), 2*testHomeMaxAge)
	moved := parent + "-moved"
	checkedParent := parent
	readLiveness := false
	sweepTestHomes(root, time.Now(), func(int) bool {
		if !readLiveness {
			readLiveness = true
			if err := os.Rename(parent, moved); err != nil {
				// Windows can keep the checked parent in place while its
				// handle is open. Verify cleanup there in that case.
				if runtime.GOOS == "windows" && errors.Is(err, windowsSharingViolation) {
					return true
				}
				t.Fatalf("renaming the checked parent away: %v", err)
			}
			checkedParent = moved
			if err := os.Symlink(elsewhere, parent); err != nil {
				t.Skipf("symlinks unavailable: %v", err)
			}
		}
		return true
	})
	if !readLiveness {
		t.Fatal("the sweep never reached the liveness read")
	}
	if _, err := os.Lstat(other); err != nil {
		t.Fatalf("the sweep removed a directory through the swapped parent: %v", err)
	}
	if _, err := os.Lstat(filepath.Join(checkedParent, orphanName)); !os.IsNotExist(err) {
		t.Fatalf("the sweep did not remove the orphan from the checked parent: %v", err)
	}
}

func TestSweepKeepsLegacyHomesWithoutAPrivateParent(t *testing.T) {
	root := t.TempDir()
	aged := mkdirAged(t, filepath.Join(root, legacyTestHomePrefix+"old"), 25*time.Hour)
	sweepTestHomes(root, time.Now(), alwaysGone)
	if _, err := os.Lstat(aged); err != nil {
		t.Fatalf("the sweep removed a legacy home without a private parent: %v", err)
	}
}

func TestLegacyHomeThatFailsTheSecondCheckGoesBack(t *testing.T) {
	root := t.TempDir()
	mkdirAged(t, filepath.Join(root, testHomeParent), 0)
	aged := mkdirAged(t, filepath.Join(root, legacyTestHomePrefix+"swapped"), 25*time.Hour)
	saved := sameTestHomeOwner
	t.Cleanup(func() { sameTestHomeOwner = saved })
	sameTestHomeOwner = func(info os.FileInfo) bool {
		// The parent and the first read pass; the entry read inside the
		// parent after the rename reads as another user's.
		return !strings.HasPrefix(info.Name(), legacyMovedPrefix)
	}
	sweepTestHomes(root, time.Now(), alwaysGone)
	if _, err := os.Lstat(aged); err != nil {
		t.Fatalf("a legacy home that failed the second check did not go back: %v", err)
	}
	if _, err := os.Lstat(filepath.Join(root, testHomeParent, legacyMovedPrefix+filepath.Base(aged))); !os.IsNotExist(err) {
		t.Fatalf("the moved entry stayed in the parent: %v", err)
	}
}
