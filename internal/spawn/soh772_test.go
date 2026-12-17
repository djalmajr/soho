package spawn

// SOH-772: the sidecar reader refuses every sidecar entry that is not a
// plain regular file. A symlink to a regular file, a dangling symlink
// (Lstat succeeds, but the old ReadFile saw ENOENT and reported no set)
// and a symlinked or non-directory jail-readonly directory all return
// the fixed sidecar error, so reopen refuses before closing the old
// worker; only Lstat ENOENT means missing (SOH-623 stage c behavior).

import (
	"errors"
	"os"
	"path/filepath"
	"runtime"
	"testing"
)

func soh772StateDir(t *testing.T) (root, sd string) {
	t.Helper()
	root = t.TempDir()
	sd = filepath.Join(root, "state")
	if err := os.MkdirAll(sd, 0o700); err != nil {
		t.Fatal(err)
	}
	return root, sd
}

func TestSoh772ReadRefusesSymlinkSidecarToRegularFile(t *testing.T) {
	root, sd := soh772StateDir(t)
	dir := filepath.Join(sd, "jail-readonly")
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	// A valid absolute line inside the target, so only the entry type
	// discriminates: the old reader followed the symlink and replayed it.
	target := filepath.Join(root, "target.txt")
	if err := os.WriteFile(target, []byte(filepath.Join(root, "wt", "gate.sh")+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	sidecar := filepath.Join(dir, "w1.txt")
	if err := os.Symlink(target, sidecar); err != nil {
		t.Skipf("symlinks unavailable: %v", err)
	}
	if paths, err := ReadJailReadOnlySidecar(sd, "w1"); !errors.Is(err, errInvalidJailReadOnlySidecar) || paths != nil {
		t.Fatalf("symlink sidecar = %v, %v; want nil, the fixed sidecar error", paths, err)
	}
}

func TestSoh772ReadRefusesDanglingSymlinkSidecar(t *testing.T) {
	_, sd := soh772StateDir(t)
	dir := filepath.Join(sd, "jail-readonly")
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	// Lstat on the dangling symlink succeeds; the old ReadFile returned
	// ENOENT and classified it as a missing sidecar (fail-open).
	sidecar := filepath.Join(dir, "w1.txt")
	if err := os.Symlink(filepath.Join(sd, "nowhere.txt"), sidecar); err != nil {
		t.Skipf("symlinks unavailable: %v", err)
	}
	if _, err := os.Lstat(sidecar); err != nil {
		t.Fatalf("the dangling symlink must exist for Lstat: %v", err)
	}
	if paths, err := ReadJailReadOnlySidecar(sd, "w1"); !errors.Is(err, errInvalidJailReadOnlySidecar) || paths != nil {
		t.Fatalf("dangling symlink sidecar = %v, %v; want nil, the fixed sidecar error", paths, err)
	}
}

func TestSoh772ReadRefusesSymlinkedSidecarDirectory(t *testing.T) {
	root, sd := soh772StateDir(t)
	realDir := filepath.Join(root, "real-jail-readonly")
	if err := os.MkdirAll(realDir, 0o700); err != nil {
		t.Fatal(err)
	}
	body := filepath.Join(root, "wt", "gate.sh") + "\n"
	if err := os.WriteFile(filepath.Join(realDir, "w1.txt"), []byte(body), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(realDir, filepath.Join(sd, "jail-readonly")); err != nil {
		t.Skipf("symlinks unavailable: %v", err)
	}
	if paths, err := ReadJailReadOnlySidecar(sd, "w1"); !errors.Is(err, errInvalidJailReadOnlySidecar) || paths != nil {
		t.Fatalf("symlinked sidecar directory = %v, %v; want nil, the fixed sidecar error", paths, err)
	}
	// Control: with a plain directory the same recorded set reads fine,
	// so the refusal above comes from the symlink, not the content.
	if err := os.Remove(filepath.Join(sd, "jail-readonly")); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Join(sd, "jail-readonly"), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(sd, "jail-readonly", "w1.txt"), []byte(body), 0o600); err != nil {
		t.Fatal(err)
	}
	paths, err := ReadJailReadOnlySidecar(sd, "w1")
	if err != nil || len(paths) != 1 || paths[0] != filepath.Join(root, "wt", "gate.sh") {
		t.Fatalf("plain directory sidecar = %q, %v; want the recorded set", paths, err)
	}
}

func TestSoh772ReadRefusesUnsearchableSidecarDirectory(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("windows chmod cannot make a directory unsearchable")
	}
	if os.Geteuid() == 0 {
		t.Skip("root ignores mode bits")
	}
	_, sd := soh772StateDir(t)
	dir := filepath.Join(sd, "jail-readonly")
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	// The directory check passes (a plain directory exists), then the
	// sidecar Lstat itself fails: with the directory unsearchable, the
	// path lookup returns EACCES, which is not ENOENT and must refuse
	// (SOH-772 fail-open rule), never read as a missing sidecar.
	if err := os.WriteFile(filepath.Join(dir, "w1.txt"), []byte("/a/b\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(dir, 0); err != nil {
		t.Fatal(err)
	}
	// Restore the mode before t.TempDir removes the tree, so the sidecar
	// file inside can still be deleted.
	t.Cleanup(func() { _ = os.Chmod(dir, 0o700) })
	paths, err := ReadJailReadOnlySidecar(sd, "w1")
	if !errors.Is(err, errInvalidJailReadOnlySidecar) || paths != nil {
		t.Fatalf("unsearchable dir = %v, %v; want nil, the fixed sidecar error", paths, err)
	}
}

func TestSoh772ReadRefusesSidecarDirectoryThatIsARegularFile(t *testing.T) {
	_, sd := soh772StateDir(t)
	// A regular file stands where the sidecar directory belongs: the
	// sidecar directory check refuses it (the Lstat succeeds but the
	// entry is not a directory), before the sidecar Lstat is reached.
	if err := os.WriteFile(filepath.Join(sd, "jail-readonly"), []byte("x"), 0o600); err != nil {
		t.Fatal(err)
	}
	if paths, err := ReadJailReadOnlySidecar(sd, "w1"); !errors.Is(err, errInvalidJailReadOnlySidecar) || paths != nil {
		t.Fatalf("regular-file sidecar directory = %v, %v; want nil, the fixed sidecar error", paths, err)
	}
}

func TestSoh772ReadMissingSidecarStillMeansNoSet(t *testing.T) {
	_, sd := soh772StateDir(t)
	// Neither the sidecar nor the directory exists: no set, no error
	// (SOH-623 stage c behavior preserved).
	if paths, err := ReadJailReadOnlySidecar(sd, "w1"); err != nil || paths != nil {
		t.Fatalf("missing sidecar = %v, %v; want nil, nil", paths, err)
	}
	dir := filepath.Join(sd, "jail-readonly")
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	if paths, err := ReadJailReadOnlySidecar(sd, "w1"); err != nil || paths != nil {
		t.Fatalf("missing sidecar in present directory = %v, %v; want nil, nil", paths, err)
	}
}
