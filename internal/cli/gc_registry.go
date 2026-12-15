package cli

import (
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"slices"

	"github.com/djalmajr/soho/internal/core"
	"github.com/djalmajr/soho/internal/platform"
)

// gcLstatHook replaces the stat the registry sweep runs on a line's path,
// in the pattern of gcBeforeBatchHook and worktreeProcessCwds; production
// never sets it.
var gcLstatHook func(string) (os.FileInfo, error)

func gcLstat(path string) (os.FileInfo, error) {
	if gcLstatHook != nil {
		return gcLstatHook(path)
	}
	return os.Lstat(path)
}

// gcRegistryLines is the gc step of SOH-581b: a tmp.tsv or worktrees.tsv
// line whose path is gone from disk (os.Lstat answers fs.ErrNotExist)
// leaves the registry; nothing else does. A path that exists is always
// kept, empty or not; any other Lstat error keeps the line and warns
// through the friction log. Nothing on disk is removed by this step, only
// the registry line. Without --yes it reports each line it would drop;
// with --yes it rewrites the registry under its lock and reports each line
// it dropped. It returns how many lines it reported (without --yes) or
// dropped (with --yes), so cmdGc can weigh the step against its own
// closing lines; 0 when the step did nothing or warned instead. A lock,
// read or write failure warns and never changes gc's exit code. The
// read-only gate (SOHO_NOWRITE) skips the step entirely: it locks and may
// rewrite, and a NOWRITE run proves the tree untouched.
func gcRegistryLines(sd, cwd string, env platform.Env, yes bool) int {
	if core.Nowrite(env) {
		return 0
	}
	// Scope the registry reads by the resolved project root, not the
	// caller's cwd, so a run from any repository subdirectory sees the
	// same rows as a run from the root (the F1 pattern gcCollect fixes).
	root, err := filepath.EvalSymlinks(platform.ProjectRoot(env, cwd))
	if err != nil {
		core.Warn(fmt.Sprintf("gc: could not resolve the project root (%v); no registry line was dropped", err), frictionLogPath, "gc")
		return 0
	}
	return gcDropGoneTmpLines(sd, root, yes) + gcDropGoneWorktreeLines(sd, root, yes)
}

func gcDropGoneTmpLines(sd, cwd string, yes bool) int {
	unlock, err := core.LockTmp(sd)
	if err != nil {
		core.Warn(fmt.Sprintf("gc: could not take the tmp registry lock (%v); its lines were left as they are", err), frictionLogPath, "gc")
		return 0
	}
	defer unlock()
	rows, warnings, err := core.ReadTmps(sd, cwd)
	for _, warning := range warnings {
		core.Warn(warning, frictionLogPath, "gc")
	}
	if err != nil {
		core.Warn(fmt.Sprintf("gc: cannot read the tmp registry (%v); its lines were left as they are", err), frictionLogPath, "gc")
		return 0
	}
	var gone []string
	for _, row := range rows {
		_, statErr := gcLstat(row.Path)
		switch {
		case errors.Is(statErr, fs.ErrNotExist):
			gone = append(gone, row.Path)
		case statErr != nil:
			core.Warn(fmt.Sprintf("gc: could not inspect %s (%v); the tmp line was kept", row.Path, statErr), frictionLogPath, "gc")
		}
	}
	if len(gone) == 0 {
		return 0
	}
	if !yes {
		for _, path := range gone {
			_, _ = fmt.Fprintf(platform.Stdout, "gc: registry: would drop tmp line %s (path is gone)\n", path)
		}
		return len(gone)
	}
	kept := make([]core.TmpRow, 0, len(rows))
	for _, row := range rows {
		if !slices.Contains(gone, row.Path) {
			kept = append(kept, row)
		}
	}
	if err := core.WriteTmps(sd, kept); err != nil {
		core.Warn(fmt.Sprintf("gc: cannot write the tmp registry (%v); the lines were left as they are", err), frictionLogPath, "gc")
		return 0
	}
	for _, path := range gone {
		_, _ = fmt.Fprintf(platform.Stdout, "gc: registry: dropped tmp line %s (path is gone)\n", path)
	}
	return len(gone)
}

func gcDropGoneWorktreeLines(sd, cwd string, yes bool) int {
	unlock, err := core.LockWorktrees(sd)
	if err != nil {
		core.Warn(fmt.Sprintf("gc: could not take the worktrees registry lock (%v); its lines were left as they are", err), frictionLogPath, "gc")
		return 0
	}
	defer unlock()
	rows, warnings, err := core.ReadWorktrees(sd, cwd)
	for _, warning := range warnings {
		core.Warn(warning, frictionLogPath, "gc")
	}
	if err != nil {
		core.Warn(fmt.Sprintf("gc: cannot read the worktrees registry (%v); its lines were left as they are", err), frictionLogPath, "gc")
		return 0
	}
	var gone []string
	for _, row := range rows {
		_, statErr := gcLstat(row.Path)
		switch {
		case errors.Is(statErr, fs.ErrNotExist):
			gone = append(gone, row.Path)
		case statErr != nil:
			core.Warn(fmt.Sprintf("gc: could not inspect %s (%v); the worktree line was kept", row.Path, statErr), frictionLogPath, "gc")
		}
	}
	if len(gone) == 0 {
		return 0
	}
	if !yes {
		for _, path := range gone {
			_, _ = fmt.Fprintf(platform.Stdout, "gc: registry: would drop worktree line %s (path is gone)\n", path)
		}
		return len(gone)
	}
	kept := make([]core.WorktreeRow, 0, len(rows))
	for _, row := range rows {
		if !slices.Contains(gone, row.Path) {
			kept = append(kept, row)
		}
	}
	if err := core.WriteWorktrees(sd, kept); err != nil {
		core.Warn(fmt.Sprintf("gc: cannot write the worktrees registry (%v); the lines were left as they are", err), frictionLogPath, "gc")
		return 0
	}
	for _, path := range gone {
		_, _ = fmt.Fprintf(platform.Stdout, "gc: registry: dropped worktree line %s (path is gone)\n", path)
	}
	return len(gone)
}
