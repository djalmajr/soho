package doctor

import (
	"fmt"
	"os"
	"path/filepath"
	"runtime"

	"github.com/djalmajr/soho/internal/core"
	"github.com/djalmajr/soho/internal/platform"
)

// doctorCopiesDir warns only about the default placement, before any copies
// are made, and only for a TMPDIR set explicitly to a world-writable
// directory (the reported case: a reviewer's TMPDIR=/private/tmp on macOS).
// An unset TMPDIR falls back to the system default (/tmp on Linux, mode
// 1777 everywhere), which would warn every Linux user: that case stays
// quiet, and the key is documented in references/mutation-copies.md.
func doctorCopiesDir(ctx *core.Config, env platform.Env, cwd string, s *Say) {
	// SOH-441: the filesystem check runs for the effective copies directory
	// whether copies_dir is configured or TMPDIR is the fallback; the
	// world-writable advice below only covers the unset-copies_dir case.
	// It takes the caller's cwd (threaded from doctorCopiesDirAdvice),
	// never os.Getwd(): DoctorCheck is invoked with an explicit project
	// directory that need not be the process working directory.
	doctorCopiesDirFilesystem(ctx, env, cwd, s)
	if runtime.GOOS == "windows" || core.Cfg(ctx, "copies_dir", "", env) != "" {
		return
	}
	tmp := env.Get("TMPDIR")
	if tmp == "" {
		return
	}
	info, err := os.Stat(tmp)
	if err != nil || info.Mode().Perm()&0002 == 0 {
		return
	}
	mode := uint32(info.Mode().Perm())
	if info.Mode()&os.ModeSticky != 0 {
		mode |= 01000
	}
	if info.Mode()&os.ModeSetgid != 0 {
		mode |= 02000
	}
	if info.Mode()&os.ModeSetuid != 0 {
		mode |= 04000
	}
	s.Warning(fmt.Sprintf("TMPDIR %s is world-writable (mode %o): mutation copies there can fail a project's trusted-path checks; set copies_dir to a private directory, for example ~/.cache/soho/copies", tmp, mode))
}

// doctorCopiesDirFilesystem warns once when the effective copies directory
// (copies_dir, else TMPDIR) is on a different filesystem than HOME and the
// project root carries a package-manager lockfile: an install inside such a
// copy cannot hardlink or clone from the package cache, so it pays the full
// download/copy size the card measured (~1.7 GB per copy). The warning
// names both paths and suggests a copies_dir on the same filesystem as the
// package cache, outside the repository. A device that cannot be read
// stays silent (never a warning), and Windows skips the check outright.
func doctorCopiesDirFilesystem(ctx *core.Config, env platform.Env, cwd string, s *Say) {
	if runtime.GOOS == "windows" {
		return
	}
	if !copiesDirProjectHasLockfile(env, cwd) {
		return
	}
	copiesDir, _, err := core.CopiesParent(ctx, env, cwd)
	if err != nil || copiesDir == "" {
		return
	}
	home := env.Get("HOME")
	if home == "" {
		return
	}
	copiesDev, copiesOK := core.CopiesDevice(copiesDir)
	homeDev, homeOK := core.CopiesDevice(home)
	if !copiesOK || !homeOK || copiesDev == homeDev {
		return
	}
	s.Warning(fmt.Sprintf("mutation copies go to %s, on a different filesystem than HOME %s: installing dependencies in a copy there cannot link from the package cache and copies the full size instead; set copies_dir to a directory on the same filesystem as the package cache, outside the repository (soho config set copies_dir <path> --user)", copiesDir, home))
}

// copiesDirProjectHasLockfile reports whether the project root carries any
// of the package-manager lockfiles whose install would link from the cache
// (the same list the copy.setup warning uses). The project root is
// platform.ProjectRoot(env, cwd): a doctor run from a subdirectory of the
// repository still finds the root lockfile, and outside a Git repository
// ProjectRoot falls back to cwd itself.
func copiesDirProjectHasLockfile(env platform.Env, cwd string) bool {
	root := platform.ProjectRoot(env, cwd)
	for _, name := range copySetupLockfiles {
		info, err := os.Stat(filepath.Join(root, name))
		if err == nil && !info.IsDir() {
			return true
		}
	}
	return false
}
