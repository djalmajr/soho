package gittree

import (
	"context"
	"path/filepath"
	"sort"
	"strings"
	"time"

	"github.com/djalmajr/soho/internal/core"
	"github.com/djalmajr/soho/internal/jsonjs"
	"github.com/djalmajr/soho/internal/platform"
)

// guardDispatchBaseline is the verified dispatch-time baseline of one edit
// task: the worktree the dispatch recorded, the commit it started from, and
// the exact paths already dirty when its snapshot was captured.
//
// dirty is the snapshot's key set only. The stored fingerprints prove that a
// path was dirty at dispatch, but they cannot reconstruct that path's old line
// content, so a later HEAD-to-current guard comparison excludes these paths
// instead of attributing their removals to the task. This is attribution to
// the recorded task worktree delta, not authorship.
type guardDispatchBaseline struct {
	worktree string
	base     string
	dirty    []string
}

// guardDispatchRecord is one parsed dispatch sidecar: the admitted baseline,
// the exact sidecar object it came from and the exact snapshot it loaded. A
// caller that needs to bind further proof (the worktree origin marker) uses
// these loaded values instead of reading the sidecar or snapshot again.
type guardDispatchRecord struct {
	baseline guardDispatchBaseline
	fields   *jsonjs.Object
	snapshot *jsonjs.Object
}

// readGuardDispatchRecord admits one caller-supplied exact dispatch sidecar as
// a baseline for guard-removal attribution: the metadata half, with no Git
// work. It reads no report and no brief: the paths come from the dispatch-time
// snapshot, never from ## Files changed or report text.
//
// The metadata must be an accepted edit-role dispatch (an accepted submission
// and an edit role), record an absolute worktree and a full Git commit id, and
// carry a complete dirty-path snapshot through the existing snapshot reader
// (the inline git_snapshot object or the external git_snapshot_file companion,
// within its bounds). A present empty snapshot is an admitted clean baseline.
// Missing, attempted, non-edit, malformed, over-limit or incomplete metadata
// returns false, never a partial record.
func readGuardDispatchRecord(sidecar string, env platform.Env) (guardDispatchRecord, bool) {
	o := readSidecarInspect(sidecar)
	if o == nil {
		return guardDispatchRecord{}, false
	}
	submission, _ := stringField(o, "submission")
	if submission != "accepted" {
		return guardDispatchRecord{}, false
	}
	tree, _ := stringField(o, "git_tree")
	if !filepath.IsAbs(tree) {
		return guardDispatchRecord{}, false
	}
	role, _ := stringField(o, "role")
	// The read-only role decision is the inspection twin of RoleIsEdit: an
	// unavailable custom role is simply not an edit role, never a Die.
	if role == "" || !core.RoleIsEditReadOnly(role, env, tree) {
		return guardDispatchRecord{}, false
	}
	head, _ := stringField(o, "git_head")
	if !diffHeadRE.MatchString(head) {
		return guardDispatchRecord{}, false
	}
	snapshot, ok := snapshotFromSidecar(sidecar, o)
	if !ok {
		return guardDispatchRecord{}, false
	}
	dirty := make([]string, 0, len(snapshot.Keys()))
	for _, name := range snapshot.Keys() {
		// A non-string entry is an incomplete snapshot: its path set cannot be
		// trusted, and an mtime guess is not a substitute for it. A nil value
		// fails the string assertion too.
		value, _ := snapshot.Get(name)
		if _, isString := value.(string); !isString {
			return guardDispatchRecord{}, false
		}
		dirty = append(dirty, name)
	}
	sort.Strings(dirty)
	return guardDispatchRecord{
		baseline: guardDispatchBaseline{worktree: tree, base: head, dirty: dirty},
		fields:   o,
		snapshot: snapshot,
	}, true
}

// readGuardDispatchBaseline admits one caller-supplied exact dispatch sidecar
// and verifies it against the live repository under the caller's context.
// Metadata admission is readGuardDispatchRecord's; the live half is
// verifyGuardDispatchBaseline's. An unavailable metadata read or a failed live
// check returns the zero baseline (false), never a partial one.
func readGuardDispatchBaseline(ctx context.Context, sidecar string, env platform.Env) (guardDispatchBaseline, bool) {
	record, ok := readGuardDispatchRecord(sidecar, env)
	if !ok {
		return guardDispatchBaseline{}, false
	}
	if !verifyGuardDispatchBaseline(ctx, env, record.baseline) {
		return guardDispatchBaseline{}, false
	}
	return record.baseline, true
}

// verifyGuardDispatchBaseline verifies, read-only, bounded and under the
// caller's context, that the recorded directory is the worktree root (Git's
// own toplevel spelling, compared with the canonical path rules), that the
// recorded object is itself a commit and not a name that merely peels to one,
// and that the worktree's present HEAD is that commit. A different HEAD can
// include intervening commits, so it makes the baseline unavailable for this
// stage instead of claiming their removals; a detached HEAD at the same commit
// is admitted because no branch is required. Every probe runs with the
// collector's isolated environment and no replacement objects. A probe that
// the context cancels is unavailable, never empty success.
func verifyGuardDispatchBaseline(ctx context.Context, env platform.Env, baseline guardDispatchBaseline) bool {
	if ctx.Err() != nil {
		return false
	}
	toplevel, ok := guardBaselineGit(ctx, env, baseline.worktree, "rev-parse", "--show-toplevel")
	if !ok || toplevel == "" {
		return false
	}
	goos := platform.Current()
	if platform.CanonPath(toplevel, goos) != platform.CanonPath(baseline.worktree, goos) {
		return false
	}
	// The recorded id must itself be a commit: ^{commit} peels a tag or a tree
	// to another object (or fails), so a name that merely resolves to a commit
	// is refused.
	recorded, ok := guardBaselineGit(ctx, env, baseline.worktree, "rev-parse", "--verify", "--end-of-options", baseline.base+"^{commit}")
	if !ok || recorded != baseline.base {
		return false
	}
	// A different present HEAD, even an ancestor, can include intervening
	// commits; this stage must not claim removals across them.
	current, ok := guardBaselineGit(ctx, env, baseline.worktree, "rev-parse", "--verify", "--end-of-options", "HEAD^{commit}")
	return ok && current == recorded
}

// guardBaselineGit runs one bounded, read-only Git probe in tree: the
// collector's isolated environment (no inherited GIT_* selector or override),
// no replacement objects, no pager, the collector's per-call time bound and the
// caller's context, so an earlier caller deadline stops the subprocess instead
// of a later cap. It returns trimmed stdout only for a successful, in-bounds
// run without an execution error; every failure is unavailable, never empty
// success.
func guardBaselineGit(ctx context.Context, env platform.Env, tree string, args ...string) (string, bool) {
	argv := append([]string{"--no-replace-objects", "-C", tree, "--no-pager"}, args...)
	res := platform.RunCli("git", argv, platform.RunOptions{
		Context:   ctx,
		Env:       collectorGitEnv(env),
		TimeoutMs: int(guardPatchTimeout / time.Millisecond),
	})
	if res.NotFound || res.TimedOut || res.Status == nil || *res.Status != 0 || res.Error != "" {
		return "", false
	}
	return strings.TrimSpace(res.Stdout), true
}
