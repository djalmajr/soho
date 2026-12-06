package cli

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"time"

	"github.com/djalmajr/soho/internal/core"
	"github.com/djalmajr/soho/internal/platform"
)

const worktreeUsage = "usage: soho worktree add <name> [--branch <b>] [--base <ref>] | rm <name> [--force]\n<name> matches ^[a-z0-9][a-z0-9._-]{0,63}$; rm refuses an unregistered worktree, a dirty one without --force, and one a live process has its cwd inside"

// worktreeGitTimeout bounds every git subprocess the worktree commands run,
// the same 60 s the job's local git steps use (internal/job/gitsync.go).
const worktreeGitTimeout = 60_000

// worktreeProcessCwds is the process scan the rm gate reads (SOH-581a,
// review fix F1): every live process of the user, not only the orphans, so a
// shell or an editor with a live parent is seen and the removal refuses. It
// is platform.UserProcessCwds; tests swap it to run on a controlled listing.
var worktreeProcessCwds = platform.UserProcessCwds

// cmdWorktree runs the soho worktree lifecycle (SOH-581, decisions 2 and 3):
// `add` creates <project root>/.worktrees/<name> with git worktree add and
// registers it, `rm` removes a worktree soho registered in this project and
// drops its line.
func cmdWorktree(argv []string, ctx *core.Config, env platform.Env, cwd string) int {
	if len(argv) == 0 {
		return worktreeUsageError()
	}
	switch argv[0] {
	case "add":
		return worktreeAdd(argv[1:], ctx, env, cwd)
	case "rm":
		return worktreeRm(argv[1:], ctx, env, cwd)
	}
	return worktreeUsageError()
}

func worktreeUsageError() int {
	_, _ = fmt.Fprintf(platform.Stderr, "soho: %s\n", worktreeUsage)
	return 2
}

// worktreeAdd parses `add <name> [--branch <b>] [--base <ref>]`, runs
// `git -C <root> worktree add` in <root>/.worktrees/<name> (with -b <b>
// from --base, default the current checkout's HEAD; without --branch,
// --detach at --base), prints the absolute path and registers the line.
// A destination that already exists refuses with exit 2 and creates nothing;
// a failed git run exits 4.
func worktreeAdd(argv []string, ctx *core.Config, env platform.Env, cwd string) int {
	var name, branch, base string
	branchSeen, baseSeen := false, false
	for i := 0; i < len(argv); i++ {
		arg := argv[i]
		switch {
		case arg == "--branch":
			if branchSeen || i+1 >= len(argv) || argv[i+1] == "" || strings.HasPrefix(argv[i+1], "-") {
				return worktreeUsageError()
			}
			branch, branchSeen = argv[i+1], true
			i++
		case arg == "--base":
			if baseSeen || i+1 >= len(argv) || argv[i+1] == "" || strings.HasPrefix(argv[i+1], "-") {
				return worktreeUsageError()
			}
			base, baseSeen = argv[i+1], true
			i++
		case strings.HasPrefix(arg, "-"):
			return worktreeUsageError()
		default:
			if name != "" {
				return worktreeUsageError()
			}
			name = arg
		}
	}
	if name == "" || !resourceDirNamePattern.MatchString(name) {
		return worktreeUsageError()
	}
	root := resolveResourceRoot("worktree add", env, cwd)
	boundary, code := checkResourceBoundary("worktree add", root, ".worktrees", true)
	if code != 0 {
		return code
	}
	dir := filepath.Join(boundary, name)
	if _, err := os.Lstat(dir); err == nil {
		_, _ = fmt.Fprintf(platform.Stderr, "soho: worktree add: refusing '%s': %s already exists (nothing created)\n", name, dir)
		return 2
	} else if !errors.Is(err, os.ErrNotExist) {
		core.DieFriction(fmt.Sprintf("worktree add: cannot inspect %s (%v)", dir, err), 4, frictionLogPath, "worktree")
	}
	args := []string{"-C", root, "worktree", "add"}
	if branchSeen {
		args = append(args, "-b", branch)
	} else {
		args = append(args, "--detach")
	}
	args = append(args, dir)
	if baseSeen {
		args = append(args, base)
	}
	run := platform.RunCli("git", args, platform.RunOptions{Env: env, TimeoutMs: worktreeGitTimeout})
	if run.NotFound || run.TimedOut || run.Status == nil || *run.Status != 0 {
		_, _ = fmt.Fprintf(platform.Stderr, "soho: worktree add: git worktree add failed (%s); nothing registered\n", gitFailureCause(run))
		return 4
	}
	_, _ = fmt.Fprintln(platform.Stdout, dir)
	sd := registryDestination(env)
	if sd == "" {
		sd = core.StateDir(ctx, env, cwd)
	}
	pane, lookupFailed := registrantPane(env)
	owner, pane := registrantFromEnv(sd, env, pane, lookupFailed)
	recordedBase := "HEAD"
	if baseSeen {
		recordedBase = base
	}
	row := core.WorktreeRow{Path: dir, Owner: owner, Pane: pane, Created: core.FrictionISO(platform.Now()), Branch: branch, Base: recordedBase}
	warnings, err := core.UpsertWorktree(sd, root, row)
	for _, warning := range warnings {
		core.Warn(warning, frictionLogPath, "worktree")
	}
	if err != nil {
		var locked *core.RegistryLockedError
		if errors.As(err, &locked) {
			core.DieFriction(err.Error(), 4, frictionLogPath, "worktree")
		}
		core.DieFriction(fmt.Sprintf("worktree add: created %s but could not register it (%v)", dir, err), 4, frictionLogPath, "worktree")
	}
	return 0
}

// worktreeRm parses `rm <name> [--force]` and removes the worktree soho
// registered in this project (SOH-581, decision 3). It refuses with exit 2,
// removing nothing, when the worktree is not registered, when
// `git status --porcelain` is not empty without --force, or when the live
// process read fails or a live process has its cwd inside it. After
// `git worktree remove` (with --force only under --force) it deletes the
// local branch only when `git branch -d` accepts it — git branch -d refuses
// a branch that is not merged, and that branch stays and the output says
// so; `git branch -D` is never run. The registry line goes last.
func worktreeRm(argv []string, ctx *core.Config, env platform.Env, cwd string) int {
	var name string
	nameSeen := false
	force := false
	for i := 0; i < len(argv); i++ {
		arg := argv[i]
		if arg == "--force" {
			force = true
			continue
		}
		if strings.HasPrefix(arg, "-") || nameSeen {
			return worktreeUsageError()
		}
		name, nameSeen = arg, true
	}
	if !nameSeen || !resourceDirNamePattern.MatchString(name) {
		return worktreeUsageError()
	}
	root := resolveResourceRoot("worktree rm", env, cwd)
	boundary, code := checkResourceBoundary("worktree rm", root, ".worktrees", false)
	if code != 0 {
		return code
	}
	dir := filepath.Join(boundary, name)
	// The final entry is re-checked before any removal (SOH-581a, review fix
	// F2): a link there would hand git a path outside the project root.
	if info, err := os.Lstat(dir); err == nil {
		if info.Mode()&os.ModeSymlink != 0 {
			_, _ = fmt.Fprintf(platform.Stderr, "soho: worktree rm: refusing '%s': %s exists and is a symbolic link (nothing removed)\n", name, dir)
			return 2
		}
	} else if !errors.Is(err, os.ErrNotExist) {
		core.DieFriction(fmt.Sprintf("worktree rm: cannot inspect %s (%v)", dir, err), 4, frictionLogPath, "worktree")
	}
	sd := registryDestination(env)
	if sd == "" {
		sd = core.StateDir(ctx, env, cwd)
	}
	rows, warnings, err := core.ReadWorktrees(sd, root)
	for _, warning := range warnings {
		core.Warn(warning, frictionLogPath, "worktree")
	}
	if err != nil {
		core.DieFriction(fmt.Sprintf("worktree rm: cannot read the worktree registry (%v)", err), 4, frictionLogPath, "worktree")
	}
	var row *core.WorktreeRow
	for i := range rows {
		if filepath.Clean(rows[i].Path) == dir {
			row = &rows[i]
			break
		}
	}
	if row == nil {
		_, _ = fmt.Fprintf(platform.Stderr, "soho: worktree rm: refusing '%s': it is not a worktree soho registered in this project (nothing removed)\n", name)
		return 2
	}
	// The live-process gate: every live process of the user, not only the
	// orphans (SOH-581a, review fix F1), with its cwd compared by path
	// component. A failed read refuses too (decision 3); on a platform that
	// cannot read process cwds (Windows) that is every removal, which the
	// emptyLeftover rule below cannot replace, so the refusal gives the
	// operational way out (review fix F3).
	list, procErr := worktreeProcessCwds()
	if procErr != nil {
		if errors.Is(procErr, platform.ErrOrphansNotDetected) {
			_, _ = fmt.Fprintf(platform.Stderr, "soho: worktree rm: refusing '%s': the live processes cannot be read on this platform (%v); close every program running inside it, then remove it with git worktree remove (path: %s); soho's registry line for it stays behind\n", name, procErr, dir)
		} else {
			_, _ = fmt.Fprintf(platform.Stderr, "soho: worktree rm: refusing '%s': the live processes cannot be read (%v); nothing removed\n", name, procErr)
		}
		return 2
	}
	// A process whose cwd the kernel hides (CwdHidden) cannot be placed: one
	// started before the worktree was created cannot have inherited a cwd
	// inside it and is passed over; one started at or after that moment, or
	// with no readable start time or creation time, refuses (SOH-581a, the
	// point check of the EACCES fix).
	created, createdErr := time.Parse(time.RFC3339, row.Created)
	for _, proc := range list {
		if proc.CwdHidden {
			if createdErr != nil || proc.Started.IsZero() || !proc.Started.Before(created) {
				_, _ = fmt.Fprintf(platform.Stderr, "soho: worktree rm: refusing '%s': process %d (%s) started after the worktree was created and its cwd cannot be read; nothing removed\n", name, proc.Pid, proc.Name)
				return 2
			}
			continue
		}
		if proc.Cwd != "" && orphanWithin(proc.Cwd, dir) {
			_, _ = fmt.Fprintf(platform.Stderr, "soho: worktree rm: refusing '%s': process %d (%s) has its cwd inside it; nothing removed\n", name, proc.Pid, proc.Name)
			return 2
		}
	}
	status := platform.RunCli("git", []string{"-C", dir, "status", "--porcelain"}, platform.RunOptions{Env: env, TimeoutMs: worktreeGitTimeout})
	if status.NotFound || status.TimedOut || status.Status == nil || *status.Status != 0 {
		_, _ = fmt.Fprintf(platform.Stderr, "soho: worktree rm: refusing '%s': git status failed (%s); nothing removed\n", name, gitFailureCause(status))
		return 2
	}
	if strings.TrimSpace(status.Stdout) != "" && !force {
		_, _ = fmt.Fprintf(platform.Stderr, "soho: worktree rm: refusing '%s': it is dirty (git status --porcelain is not empty); commit or discard the changes by hand, or pass --force\n", name)
		return 2
	}
	removeArgs := []string{"-C", root, "worktree", "remove"}
	if force {
		removeArgs = append(removeArgs, "--force")
	}
	removeArgs = append(removeArgs, dir)
	run := platform.RunCli("git", removeArgs, platform.RunOptions{Env: env, TimeoutMs: worktreeGitTimeout})
	if run.NotFound || run.TimedOut || run.Status == nil || *run.Status != 0 {
		// A git refusal, except the emptyLeftover of decision 7: git removed
		// the work and its registration but could not delete the directory
		// itself (on Windows a terminal's cwd can still hold it), which is
		// the removal done once the empty directory is gone or still empty.
		if !worktreeEmptyLeftover(root, dir, env) || !acceptWorktreeLeftover(dir) {
			_, _ = fmt.Fprintf(platform.Stderr, "soho: worktree rm: git worktree remove failed for '%s' (%s); the worktree stays\n", name, gitFailureCause(run))
			return 4
		}
	}
	_, _ = fmt.Fprintf(platform.Stdout, "worktree rm: removed %s\n", dir)
	if row.Branch != "" {
		worktreeRemoveBranch(root, row.Branch, env)
	}
	if err := core.DropWorktrees(sd, root, dir); err != nil {
		core.DieFriction(fmt.Sprintf("worktree rm: removed %s but could not drop its registry line (%v)", dir, err), 4, frictionLogPath, "worktree")
	}
	return 0
}

// worktreeRemoveBranch deletes the local branch with `git branch -d` only,
// never `-D`: when git refuses (the branch is not merged into the current
// HEAD), the branch stays and the output says so, with git's own reason.
func worktreeRemoveBranch(root, branch string, env platform.Env) {
	exists := platform.RunCli("git", []string{"-C", root, "show-ref", "--verify", "--quiet", "refs/heads/" + branch}, platform.RunOptions{Env: env, TimeoutMs: worktreeGitTimeout})
	if exists.Status == nil || *exists.Status != 0 {
		// The branch is already gone (or unreadable): nothing to delete and
		// nothing to report as staying.
		return
	}
	del := platform.RunCli("git", []string{"-C", root, "branch", "-d", branch}, platform.RunOptions{Env: env, TimeoutMs: worktreeGitTimeout})
	if del.Status != nil && *del.Status == 0 {
		_, _ = fmt.Fprintf(platform.Stdout, "worktree rm: branch %s was merged and is deleted\n", branch)
		return
	}
	_, _ = fmt.Fprintf(platform.Stdout, "worktree rm: branch %s stays: git branch -d refused it (%s)\n", branch, gitFailureCause(del))
}

// worktreeEmptyLeftover reports whether dir is an empty real directory that
// the checkout no longer lists as a worktree: git removes a worktree's files
// and its registration even when it cannot delete the directory itself, and
// nothing of the work is left in such a directory (decision 7, the
// emptyLeftover of internal/job/worktree_remove.go). A read failure, a
// non-empty directory, a listed path, or a failed list reports false.
func worktreeEmptyLeftover(root, dir string, env platform.Env) bool {
	entries, err := os.ReadDir(dir)
	if err != nil || len(entries) != 0 {
		return false
	}
	out := platform.RunCli("git", []string{"-C", root, "worktree", "list", "--porcelain"}, platform.RunOptions{Env: env, TimeoutMs: worktreeGitTimeout})
	if out.NotFound || out.TimedOut || out.Status == nil || *out.Status != 0 {
		return false
	}
	for _, line := range strings.Split(strings.ReplaceAll(out.Stdout, "\r\n", "\n"), "\n") {
		if path, ok := strings.CutPrefix(line, "worktree "); ok && sameFilePath(filepath.FromSlash(path), dir) {
			return false
		}
	}
	return true
}

// acceptWorktreeLeftover deletes the empty leftover directory and reports
// whether it counts as removed: deleted, already gone, or — when the
// deletion fails, as for a directory still held on Windows — still an empty
// real directory on a fresh read.
func acceptWorktreeLeftover(dir string) bool {
	err := os.Remove(dir)
	if err == nil || os.IsNotExist(err) {
		return true
	}
	entries, readErr := os.ReadDir(dir)
	return readErr == nil && len(entries) == 0
}

func sameFilePath(a, b string) bool {
	a, b = filepath.Clean(a), filepath.Clean(b)
	if a == b {
		return true
	}
	return runtime.GOOS == "windows" && strings.EqualFold(a, b)
}

// gitFailureCause is the one-line cause of a failed git run: the missing
// binary, the timeout, the exit code or the runner's error, plus the first
// line of git's own output when it holds one.
func gitFailureCause(run platform.RunResult) string {
	var cause string
	switch {
	case run.NotFound:
		cause = "git was not found on PATH"
	case run.TimedOut:
		cause = fmt.Sprintf("git timed out after %d ms", worktreeGitTimeout)
	case run.Status == nil:
		cause = strings.TrimSpace(run.Error)
		if cause == "" {
			cause = "git failed"
		}
	default:
		cause = fmt.Sprintf("git exited %d", *run.Status)
	}
	detail := strings.TrimSpace(strings.ReplaceAll(run.Stderr, "\r\n", "\n"))
	if detail == "" {
		detail = strings.TrimSpace(strings.ReplaceAll(run.Stdout, "\r\n", "\n"))
	}
	if detail != "" {
		if first, _, ok := strings.Cut(detail, "\n"); ok {
			detail = first
		}
		if runes := []rune(detail); len(runes) > 200 {
			detail = string(runes[:200]) + "..."
		}
		return cause + ": " + detail
	}
	return cause
}
