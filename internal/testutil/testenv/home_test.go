package testenv

import (
	"os"
	"path/filepath"
	"strconv"
	"strings"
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
	if !info.IsDir() || info.Mode().Perm() != 0o700 {
		t.Fatalf("parent dir=%v mode=%v", info.IsDir(), info.Mode().Perm())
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
