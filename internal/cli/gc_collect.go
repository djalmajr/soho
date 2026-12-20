package cli

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"github.com/djalmajr/soho/internal/core"
	"github.com/djalmajr/soho/internal/gitenv"
	"github.com/djalmajr/soho/internal/herdr"
	"github.com/djalmajr/soho/internal/platform"
	"github.com/djalmajr/soho/internal/transport"
)

// gcCollect is the SOH-581 collection step of `soho gc`, beside the
// registry sweep (gc_registry.go), which only drops lines whose path is
// already gone. This step removes what soho registered itself and can
// prove finished:
//
//   - a registered worktree under <root>/.worktrees/ that is a real git
//     worktree, clean, with no live terminal cwd inside it, and merged:
//     its HEAD is an ancestor of origin/main or of the current
//     origin/release/* branch, or `git cherry` against one of those lists
//     only `-` lines;
//   - a registered task directory under <root>/.tmp/ whose owning session
//     is proven finished (the "-" owner's terminal is absent from a
//     successful listing, or the roster owner's state reads gone) and no
//     live terminal has its cwd inside it.
//
// Unregistered paths are never listed: only registry rows are evaluated.
// A row outside the project's .tmp/ or .worktrees/, a symlinked final
// entry or boundary, a resolved path outside the boundary, and the frozen
// release-070 worktree are refused silently (the registry read already
// warns about out-of-scope lines). A row whose path is gone belongs to
// the registry sweep, not to this step. Without --yes each evaluated
// candidate is listed as `would remove` or `kept (<reason>)`; with --yes
// it is re-evaluated right before its removal and removed in the same
// order, the registry line going only after a successful removal. A
// failed removal keeps the line. The step never changes gc's exit code
// and is skipped under the read-only gate (SOHO_NOWRITE), like the sweep.
// It returns how many candidates it listed, so cmdGc can weigh the step
// against its closing lines.
const gcFrozenWorktreeName = "release-070-c305c4ec"

// gcCollectListing is one successful transport read for the collection
// step: the pane ids a machine-wide listing holds and the working
// directories of its terminals ("" entries omitted). ok is false when a
// read failed or was not valid: nothing is proven, so nothing is removed.
type gcCollectListing struct {
	panes map[string]bool
	cwds  []string
	ok    bool
}

// gcCollectListingHook replaces the listing gcCollect reads; tests swap
// it to run on a controlled listing, in the pattern of worktreeProcessCwds.
var gcCollectListingHook func(svc transport.Services) gcCollectListing

// gcCollectBeforeRemoveHook runs between the evaluation of a removal
// candidate and its recheck; tests swap it to change the candidate there
// (a worktree that turns dirty), proving the recheck earns its keep.
var gcCollectBeforeRemoveHook func(path string)

const (
	gcCollectSkip      = iota // not a candidate: never listed
	gcCollectKept             // a candidate held back, with its reason
	gcCollectCandidate        // a candidate proven removable
)

func gcCollectListingFor(svc transport.Services) gcCollectListing {
	if gcCollectListingHook != nil {
		return gcCollectListingHook(svc)
	}
	if svc.Window == nil || svc.Runtime == nil {
		return gcCollectListing{}
	}
	panesRep := svc.Window.ListPanes(context.Background(), transport.Scope{All: true}, transport.Call{Timeout: herdr.Timeout})
	if panesRep.Err != nil || !panesRep.Valid {
		return gcCollectListing{}
	}
	termsRep := svc.Runtime.List(context.Background(), transport.Scope{All: true}, transport.Call{Timeout: herdr.Timeout})
	if termsRep.Err != nil || !termsRep.Valid {
		return gcCollectListing{}
	}
	listing := gcCollectListing{panes: map[string]bool{}, ok: true}
	for _, view := range panesRep.Value {
		if view.PaneID != "" {
			listing.panes[view.PaneID] = true
		}
	}
	live := 0
	for _, term := range termsRep.Value {
		switch term.NativeState {
		case "finished", "gone", "closed":
			continue
		}
		live++
		cwd := term.CurrentCwd
		if cwd == "" {
			cwd = term.Cwd
		}
		if cwd != "" {
			listing.cwds = append(listing.cwds, cwd)
		}
		if term.Target.ID != "" {
			listing.panes[term.Target.ID] = true
		}
		// The runtime leg also names the terminal's pane: a pane list can
		// read empty while the agent list still proves the pane live, so
		// absence from the pane list alone must not prove a tmps owner
		// finished (F4).
		if term.PaneID != "" {
			listing.panes[term.PaneID] = true
		}
	}
	// An empty pane list beside live runtime terminals is inconsistent:
	// every live terminal occupies a pane, so the pane read failed
	// silently and absence
	// from it proves nothing (F4). Only live terminals count here: a
	// listing of finished terminals alone occupies no pane, so it is
	// treated like an empty runtime listing (SOH-746).
	if len(panesRep.Value) == 0 && live > 0 {
		return gcCollectListing{}
	}
	return listing
}

// gcTerminalCwdInside reports whether any listed terminal works inside
// dir (itself included), compared by path component.
func gcTerminalCwdInside(cwds []string, dir string) bool {
	for _, cwd := range cwds {
		if cwd != "" && orphanWithin(cwd, dir) {
			return true
		}
	}
	return false
}

func gcCollect(sd, cwd string, env platform.Env, svc transport.Services, yes bool) int {
	if core.Nowrite(env) {
		return 0
	}
	root, err := filepath.EvalSymlinks(platform.ProjectRoot(env, cwd))
	if err != nil {
		core.Warn(fmt.Sprintf("gc: could not resolve the project root (%v); no registered worktree or task directory was collected", err), frictionLogPath, "gc")
		return 0
	}
	worktrees, _, err := core.ReadWorktrees(sd, root)
	if err != nil {
		core.Warn(fmt.Sprintf("gc: cannot read the worktree registry (%v); no worktree was collected", err), frictionLogPath, "gc")
		worktrees = nil
	}
	tmps, _, err := core.ReadTmps(sd, root)
	if err != nil {
		core.Warn(fmt.Sprintf("gc: cannot read the tmp registry (%v); no task directory was collected", err), frictionLogPath, "gc")
		tmps = nil
	}
	if len(worktrees) == 0 && len(tmps) == 0 {
		return 0
	}
	ctx := &gcCollectCtx{sd: sd, cwd: cwd, root: root, env: env, svc: svc}
	ctx.listing = gcCollectListingFor(svc)
	ctx.worktreePaths = gitWorktreePaths(root, env)

	listed := 0
	for i := range worktrees {
		verdict, reason := ctx.evaluateWorktree(worktrees[i])
		if verdict == gcCollectSkip {
			continue
		}
		listed++
		if verdict == gcCollectKept || !yes {
			gcCollectPrint(verdict, "worktree", worktrees[i].Path, reason)
			continue
		}
		verdict, reason = ctx.removeWorktree(worktrees[i])
		gcCollectPrint(verdict, "worktree", worktrees[i].Path, reason)
	}
	for i := range tmps {
		verdict, reason := ctx.evaluateTmp(tmps[i])
		if verdict == gcCollectSkip {
			continue
		}
		listed++
		if verdict == gcCollectKept || !yes {
			gcCollectPrint(verdict, "tmp", tmps[i].Path, reason)
			continue
		}
		verdict, reason = ctx.removeTmp(tmps[i])
		gcCollectPrint(verdict, "tmp", tmps[i].Path, reason)
	}
	return listed
}

// gcCollectPrint prints one evaluated candidate in the mode the verdict
// was reached: a preview would-remove, a kept reason, or a removal the
// --yes phase just proved (removed) or refused at the recheck (kept with
// the reason removeWorktree/removeTmp returned through the verdict line).
func gcCollectPrint(verdict int, kind, path, reason string) {
	switch verdict {
	case gcCollectCandidate:
		_, _ = fmt.Fprintf(platform.Stdout, "gc: collect: would remove %s %s\n", kind, path)
	case gcCollectRemoved:
		_, _ = fmt.Fprintf(platform.Stdout, "gc: collect: removed %s %s\n", kind, path)
	default:
		_, _ = fmt.Fprintf(platform.Stdout, "gc: collect: kept %s %s (%s)\n", kind, path, reason)
	}
}

// verdict removed is kept distinct from candidate: the --yes phase prints
// it instead of the preview line.
const gcCollectRemoved = gcCollectCandidate + 1

type gcCollectCtx struct {
	sd, cwd, root string
	env           platform.Env
	svc           transport.Services
	listing       gcCollectListing
	worktreePaths []string
}

// gcCollectBoundaryUsable reports whether <root>/<sub> is a real
// directory when it exists (a link or a non-directory would move a
// removal outside the project root); a missing boundary collects nothing.
func (ctx *gcCollectCtx) gcCollectBoundaryUsable(sub string) bool {
	info, err := os.Lstat(filepath.Join(ctx.root, sub))
	if err != nil {
		return false
	}
	return info.IsDir() && info.Mode()&os.ModeSymlink == 0
}

// gcCollectPathUsable is the hostile gate of one registry row: the path
// exists as a real directory (not a link), its symlink-resolved form is
// strictly inside the resolved boundary, and its ghost stat agrees.
// ok=false means the row is not a candidate at all and is never listed.
func (ctx *gcCollectCtx) gcCollectPathUsable(path, sub string) bool {
	info, err := gcLstat(path)
	if err != nil || !info.IsDir() || info.Mode()&os.ModeSymlink != 0 {
		return false
	}
	resolved, err := filepath.EvalSymlinks(path)
	if err != nil {
		return false
	}
	rel, err := filepath.Rel(filepath.Join(ctx.root, sub), resolved)
	if err != nil || filepath.IsAbs(rel) {
		return false
	}
	return rel != "." && rel != ".." && !strings.HasPrefix(rel, ".."+string(filepath.Separator))
}

func (ctx *gcCollectCtx) evaluateWorktree(row core.WorktreeRow) (int, string) {
	if filepath.Base(row.Path) == gcFrozenWorktreeName {
		return gcCollectSkip, ""
	}
	if ctx.worktreePaths == nil || !ctx.gcCollectBoundaryUsable(".worktrees") {
		return gcCollectSkip, ""
	}
	if !ctx.gcCollectPathUsable(row.Path, ".worktrees") {
		return gcCollectSkip, ""
	}
	listed := false
	for _, wt := range ctx.worktreePaths {
		if sameFilePath(wt, row.Path) {
			listed = true
			break
		}
	}
	if !listed {
		// Registered but not a git worktree (a plain directory): not a
		// candidate this step can remove with git worktree remove.
		return gcCollectSkip, ""
	}
	status := gcRunGit(ctx.env, row.Path, "status", "--porcelain")
	if status.Status == nil || *status.Status != 0 {
		return gcCollectKept, "could not check whether it is dirty"
	}
	if strings.TrimSpace(status.Stdout) != "" {
		return gcCollectKept, "dirty"
	}
	if !ctx.listing.ok {
		return gcCollectKept, "could not check the live terminals"
	}
	if gcTerminalCwdInside(ctx.listing.cwds, row.Path) {
		return gcCollectKept, "a live terminal works inside it"
	}
	if !ctx.worktreeMerged(row.Path) {
		return gcCollectKept, "not merged"
	}
	return gcCollectCandidate, ""
}

func (ctx *gcCollectCtx) evaluateTmp(row core.TmpRow) (int, string) {
	if !ctx.gcCollectBoundaryUsable(".tmp") {
		return gcCollectSkip, ""
	}
	if !ctx.gcCollectPathUsable(row.Path, ".tmp") {
		return gcCollectSkip, ""
	}
	finished, live, assessed := ctx.tmpOwnerFinished(row)
	if !assessed {
		// A "-" owner whose terminal could not be checked because the
		// listing failed is a candidate held back with its reason, like
		// the worktree counterpart; the unverified pane and the
		// no-roster named owner stay skips by design (F2).
		if row.Owner == "-" && row.Pane != registrantUnverifiedPane && !ctx.listing.ok {
			return gcCollectKept, "could not check the live terminals"
		}
		return gcCollectSkip, ""
	}
	if live {
		return gcCollectKept, "its owning session is live"
	}
	if !finished {
		return gcCollectSkip, ""
	}
	if !ctx.listing.ok {
		return gcCollectKept, "could not check the live terminals"
	}
	if gcTerminalCwdInside(ctx.listing.cwds, row.Path) {
		return gcCollectKept, "a live terminal works inside it"
	}
	return gcCollectCandidate, ""
}

// tmpOwnerFinished assesses the owning session of a tmp row. Assessed is
// false when the row names no provable session: an "-" owner whose
// terminal is "unverified" or whose listing failed, or a named owner
// with no roster row (its session cannot be proven finished, so the row
// is not a candidate). Live is true when the owner's terminal is in a
// successful listing (the "-" owner) or the roster owner's state is not
// gone. Finished is true only on a proof of absence: the "-" owner's
// pane absent from a successful listing (pane "-" included, the
// terminalOwnership rule), or the roster owner's state reading gone.
func (ctx *gcCollectCtx) tmpOwnerFinished(row core.TmpRow) (finished, live, assessed bool) {
	if row.Owner == "-" {
		switch row.Pane {
		case registrantUnverifiedPane:
			return false, false, false
		case "", "-":
			if !ctx.listing.ok {
				return false, false, false
			}
			return true, false, true
		}
		if !ctx.listing.ok {
			return false, false, false
		}
		if ctx.listing.panes[row.Pane] {
			return false, true, true
		}
		return true, false, true
	}
	if core.RosterLine(ctx.sd, row.Owner) == "" {
		return false, false, false
	}
	if readState(ctx.svc, row.Owner, transport.Call{Timeout: herdr.Timeout}).State == "gone" {
		return true, false, true
	}
	return false, true, true
}

// removeWorktree re-evaluates the worktree right before removing it
// (the recheck of the --yes phase) and removes it with
// `git worktree remove`, dropping its registry line only after the
// removal. It returns the verdict and kept reason gcCollectPrint prints;
// a failed removal keeps the registry line.
func (ctx *gcCollectCtx) removeWorktree(row core.WorktreeRow) (int, string) {
	if gcCollectBeforeRemoveHook != nil {
		gcCollectBeforeRemoveHook(row.Path)
	}
	ctx.listing = gcCollectListingFor(ctx.svc)
	verdict, reason := ctx.evaluateWorktree(row)
	if verdict != gcCollectCandidate {
		if verdict == gcCollectSkip {
			reason = "changed after the check"
		}
		return gcCollectKept, reason
	}
	run := gcRunGit(ctx.env, ctx.root, "worktree", "remove", row.Path)
	if run.Status == nil || *run.Status != 0 {
		if !worktreeEmptyLeftover(ctx.root, row.Path, ctx.env) || !acceptWorktreeLeftover(row.Path) {
			return gcCollectKept, "removal failed: " + gitFailureCause(run)
		}
	}
	if err := core.DropWorktrees(ctx.sd, ctx.root, row.Path); err != nil {
		core.Warn(fmt.Sprintf("gc: removed worktree %s but could not drop its registry line (%v)", row.Path, err), frictionLogPath, "gc")
	}
	return gcCollectRemoved, ""
}

// removeTmp is removeWorktree for a task directory: recheck, RemoveAll,
// then drop the line under the tmp lock. A failed removal keeps the line.
func (ctx *gcCollectCtx) removeTmp(row core.TmpRow) (int, string) {
	if gcCollectBeforeRemoveHook != nil {
		gcCollectBeforeRemoveHook(row.Path)
	}
	ctx.listing = gcCollectListingFor(ctx.svc)
	verdict, reason := ctx.evaluateTmp(row)
	if verdict != gcCollectCandidate {
		if verdict == gcCollectSkip {
			reason = "changed after the check"
		}
		return gcCollectKept, reason
	}
	if err := os.RemoveAll(row.Path); err != nil {
		return gcCollectKept, fmt.Sprintf("removal failed: %v", err)
	}
	if err := gcDropTmpLine(ctx.sd, ctx.root, row.Path); err != nil {
		core.Warn(fmt.Sprintf("gc: removed tmp %s but could not drop its registry line (%v)", row.Path, err), frictionLogPath, "gc")
	}
	return gcCollectRemoved, ""
}

func gcDropTmpLine(sd, cwd, path string) error {
	unlock, err := core.LockTmp(sd)
	if err != nil {
		return err
	}
	defer unlock()
	rows, _, err := core.ReadTmps(sd, cwd)
	if err != nil {
		return err
	}
	kept := make([]core.TmpRow, 0, len(rows))
	for _, row := range rows {
		if row.Path != path {
			kept = append(kept, row)
		}
	}
	return core.WriteTmps(sd, kept)
}

// gcRunGit runs one bounded git command in dir and returns its result;
// callers check the exit status (0 is success). The environment is scrubbed
// (SOH-879): every gc git call runs through here, so an inherited
// GIT_DIR/GIT_WORK_TREE redirect or a config-injection pair cannot move the
// worktree probes into the caller's repository, and an inherited trace
// variable cannot make Git write output to a caller-chosen file.
func gcRunGit(env platform.Env, dir string, args ...string) platform.RunResult {
	full := append([]string{"-C", dir}, args...)
	return platform.RunCli("git", full, platform.RunOptions{Env: platform.Env(gitenv.Scrub(env)), TimeoutMs: worktreeGitTimeout})
}

func gcGitOK(env platform.Env, dir string, args ...string) bool {
	run := gcRunGit(env, dir, args...)
	return run.Status != nil && *run.Status == 0
}

// gcGitOutput is gcRunGit for a query whose failure must stay invisible
// (an absent ref is a normal answer, not an error): "" with ok=false.
func gcGitOutput(env platform.Env, dir string, args ...string) (string, bool) {
	run := gcRunGit(env, dir, args...)
	if run.Status == nil || *run.Status != 0 {
		return "", false
	}
	return run.Stdout, true
}

// worktreeMerged reports whether the worktree's HEAD is merged into
// origin/main or into the current origin/release/* branch: an ancestor
// of the target, or a `git cherry` against it listing only `-` lines
// (patch-equivalent commits, e.g. cherry-picked or squashed onto the
// target). A target whose ref does not exist proves nothing.
func (ctx *gcCollectCtx) worktreeMerged(dir string) bool {
	head, ok := gcGitOutput(ctx.env, dir, "rev-parse", "HEAD")
	if !ok {
		return false
	}
	head = strings.TrimSpace(head)
	if head == "" {
		return false
	}
	for _, target := range ctx.mergeTargets() {
		if gcGitOK(ctx.env, dir, "merge-base", "--is-ancestor", head, target) {
			return true
		}
		out, ok := gcGitOutput(ctx.env, dir, "cherry", target, head)
		if !ok {
			continue
		}
		merged := true
		for _, line := range strings.Split(strings.ReplaceAll(out, "\r\n", "\n"), "\n") {
			line = strings.TrimSpace(line)
			if line == "" {
				continue
			}
			if !strings.HasPrefix(line, "-") {
				merged = false
				break
			}
		}
		if merged {
			return true
		}
	}
	return false
}

// mergeTargets is origin/main plus the origin/release/* branch
// resolveReleaseBranch picks (the current release branch when the
// checkout is on one, else the highest release branch), each only when
// its remote ref exists.
func (ctx *gcCollectCtx) mergeTargets() []string {
	targets := []string{}
	if gcGitOK(ctx.env, ctx.root, "show-ref", "--verify", "--quiet", "refs/remotes/origin/main") {
		targets = append(targets, "origin/main")
	}
	branchesOut, ok := gcGitOutput(ctx.env, ctx.root, "for-each-ref", "--format=%(refname:short)", "refs/remotes/origin/release")
	if ok {
		current, _ := gcGitOutput(ctx.env, ctx.root, "branch", "--show-current")
		branch, version := resolveReleaseBranch("", strings.TrimSpace(current), branchesOut)
		if version != "" {
			ref := "origin/" + branch
			if gcGitOK(ctx.env, ctx.root, "show-ref", "--verify", "--quiet", "refs/remotes/"+ref) {
				targets = append(targets, ref)
			}
		}
	}
	return targets
}
