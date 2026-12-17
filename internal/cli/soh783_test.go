package cli

// SOH-783 item 3a: mutation-copy prints one advisory line when the copy
// carries a dependency directory (node_modules, .venv, vendor, target)
// over the 200 MB bound, suggesting --exclude plus an install in the copy
// or --link to a target outside the source. The command never links and
// never excludes on its own.

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// soh783SparseFile creates path with the given apparent size as a sparse
// file: one byte at the last offset, the rest a hole.
func soh783SparseFile(t *testing.T, path string, size int64) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		t.Fatal(err)
	}
	fh, err := os.Create(path)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = fh.Close() }()
	if _, err := fh.WriteAt([]byte{1}, size-1); err != nil {
		t.Fatal(err)
	}
}

const soh783HeavyDependencyBytes = 201 * 1024 * 1024

// TestSoh783MutationCopyHeavyDependencyAdvice: the advisory fires for a
// dependency directory over the bound the copy carries, and stays silent
// below the bound, when the directory is excluded with --exclude, and
// when git ignores it — the copy never carries an ignored directory, so
// the advice never fires for one, whatever its size.
func TestSoh783MutationCopyHeavyDependencyAdvice(t *testing.T) {
	t.Run("heavy-carried", func(t *testing.T) {
		f := newMutationCopyFixture(t)
		soh783SparseFile(t, filepath.Join(f.source, "node_modules", "big.bin"), soh783HeavyDependencyBytes)
		code, _, errOut := runMutationCopyCmd(t, f, f.source, nil, "--source", f.source, "--dest", filepath.Join(f.root, "copy"))
		if code != 0 {
			t.Fatalf("code=%d stderr=%q", code, errOut)
		}
		if !strings.Contains(errOut, "heavy dependency directories over 200 MB") || !strings.Contains(errOut, "node_modules") {
			t.Fatalf("stderr lacks the advisory:\n%s", errOut)
		}
		if !strings.Contains(errOut, "--exclude") || !strings.Contains(errOut, "--link") {
			t.Fatalf("advisory lacks the --exclude/--link suggestions:\n%s", errOut)
		}
	})
	t.Run("below-bound", func(t *testing.T) {
		f := newMutationCopyFixture(t)
		soh783SparseFile(t, filepath.Join(f.source, "node_modules", "small.bin"), 1024)
		code, _, errOut := runMutationCopyCmd(t, f, f.source, nil, "--source", f.source, "--dest", filepath.Join(f.root, "copy"))
		if code != 0 {
			t.Fatalf("code=%d stderr=%q", code, errOut)
		}
		if strings.Contains(errOut, "heavy dependency") {
			t.Fatalf("stderr gained an advisory below the bound:\n%s", errOut)
		}
	})
	t.Run("excluded", func(t *testing.T) {
		f := newMutationCopyFixture(t)
		soh783SparseFile(t, filepath.Join(f.source, "node_modules", "big.bin"), soh783HeavyDependencyBytes)
		code, _, errOut := runMutationCopyCmd(t, f, f.source, nil, "--source", f.source, "--dest", filepath.Join(f.root, "copy"), "--exclude", "node_modules")
		if code != 0 {
			t.Fatalf("code=%d stderr=%q", code, errOut)
		}
		if strings.Contains(errOut, "heavy dependency") {
			t.Fatalf("stderr gained an advisory for an excluded directory:\n%s", errOut)
		}
	})
	t.Run("git-ignored-not-carried", func(t *testing.T) {
		f := newMutationCopyFixture(t)
		if err := os.WriteFile(filepath.Join(f.source, ".gitignore"), []byte("node_modules/\n"), 0o600); err != nil {
			t.Fatal(err)
		}
		soh783SparseFile(t, filepath.Join(f.source, "node_modules", "big.bin"), soh783HeavyDependencyBytes)
		dest := filepath.Join(f.root, "copy")
		code, _, errOut := runMutationCopyCmd(t, f, f.source, nil, "--source", f.source, "--dest", dest)
		if code != 0 {
			t.Fatalf("code=%d stderr=%q", code, errOut)
		}
		if strings.Contains(errOut, "heavy dependency") {
			t.Fatalf("stderr gained an advisory for a directory the copy never carries:\n%s", errOut)
		}
		if _, err := os.Lstat(filepath.Join(dest, "node_modules")); !os.IsNotExist(err) {
			t.Fatalf("the ignored dependency directory was carried into the copy (lstat err=%v)", err)
		}
	})
}
