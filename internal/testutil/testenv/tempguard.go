package testenv

import (
	"fmt"
	"os"
	"path/filepath"
)

// RefuseTempInRepository ends the test binary with exit status 2, before any
// test runs, when the temporary folder (os.TempDir, which t.TempDir uses) is
// inside a repository. A test that needs a folder outside any repository would
// otherwise resolve the enclosing checkout as its project root and write there
// (SOH-977). A package TestMain calls it after its helper-process dispatch and
// before it creates anything. It never moves the temporary folder.
func RefuseTempInRepository() {
	folder, root, found := enclosingRepository(os.TempDir())
	if !found {
		return
	}
	fmt.Fprintf(os.Stderr, "refusing to run: the temporary folder %s is inside the repository %s; these tests write to the project root that they find. Unset TMPDIR or point it outside any repository\n", folder, root)
	os.Exit(2)
}

// enclosingRepository looks for a .git entry in dir, with its symlinks
// resolved, and in every parent up to the volume root. It reads the file system
// only and runs no Git command. A .git folder, a .git file (linked worktree,
// submodule) and a .git symlink, broken or not, all count. A bare repository
// has no .git entry and is not detected. It returns the resolved folder and the
// folder that holds the .git entry.
func enclosingRepository(dir string) (folder, root string, found bool) {
	folder = resolveFolder(dir)
	for current := folder; ; {
		if _, err := os.Lstat(filepath.Join(current, ".git")); err == nil {
			return folder, current, true
		}
		parent := filepath.Dir(current)
		if parent == current {
			return folder, "", false
		}
		current = parent
	}
}

// resolveFolder makes dir absolute and resolves its symlinks. When dir does not
// exist, the deepest part that does is resolved and the rest is appended: the
// walk still sees the parents that a later MkdirAll would use.
func resolveFolder(dir string) string {
	if !filepath.IsAbs(dir) {
		// Joined without cleaning: EvalSymlinks applies ".." after it
		// follows a link, as the file system does.
		if wd, err := os.Getwd(); err == nil {
			dir = wd + string(os.PathSeparator) + dir
		}
	}
	rest := ""
	for current := dir; ; {
		if resolved, err := filepath.EvalSymlinks(current); err == nil {
			return filepath.Join(resolved, rest)
		}
		parent := filepath.Dir(current)
		if parent == current {
			return filepath.Clean(dir)
		}
		rest = filepath.Join(filepath.Base(current), rest)
		current = parent
	}
}
