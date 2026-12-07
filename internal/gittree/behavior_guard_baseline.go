package gittree

import (
	"path/filepath"
	"sort"
	"strings"
	"time"

	"github.com/djalmajr/soho/internal/core"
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

// readGuardDispatchBaseline admits one caller-supplied exact dispatch sidecar
// as a baseline for guard-removal attribution and verifies it against the live
// repository. It reads no report and no brief: the paths come from the
// dispatch-time snapshot, never from ## Files changed or report text.
//
// The metadata must be an accepted edit-role dispatch (an accepted submission
// and an edit role), record an absolute worktree and a full Git commit id, and
// carry a complete dirty-path snapshot through the existing snapshot reader
// (the inline git_snapshot object or the external git_snapshot_file companion,
// within its bounds). A present empty snapshot is an admitted clean baseline.
// Missing, attempted, non-edit, malformed, over-limit or incomplete metadata
// makes the baseline unavailable (false), never partial.
//
// Git then verifies, read-only and bounded, that the recorded directory is the
// worktree root (Git's own toplevel spelling, compared with the canonical path
// rules), that the recorded object is itself a commit and not a name that
// merely peels to one, and that the worktree's present HEAD is that commit. A
// different HEAD can include intervening commits, so it makes the baseline
// unavailable for this stage instead of claiming their removals; a detached
// HEAD at the same commit is admitted because no branch is required. Every
// probe runs with the collector's isolated environment and no replacement
// objects.
func readGuardDispatchBaseline(sidecar string, env platform.Env) (guardDispatchBaseline, bool) {
	o := readSidecarInspect(sidecar)
	if o == nil {
		return guardDispatchBaseline{}, false
	}
	submission, _ := stringField(o, "submission")
	if submission != "accepted" {
		return guardDispatchBaseline{}, false
	}
	tree, _ := stringField(o, "git_tree")
	if !filepath.IsAbs(tree) {
		return guardDispatchBaseline{}, false
	}
	role, _ := stringField(o, "role")
	// The read-only role decision is the inspection twin of RoleIsEdit: an
	// unavailable custom role is simply not an edit role, never a Die.
	if role == "" || !core.RoleIsEditReadOnly(role, env, tree) {
		return guardDispatchBaseline{}, false
	}
	head, _ := stringField(o, "git_head")
	if !diffHeadRE.MatchString(head) {
		return guardDispatchBaseline{}, false
	}
	snapshot, ok := snapshotFromSidecar(sidecar, o)
	if !ok {
		return guardDispatchBaseline{}, false
	}
	dirty := make([]string, 0, len(snapshot.Keys()))
	for _, name := range snapshot.Keys() {
		// A non-string entry is an incomplete snapshot: its path set cannot be
		// trusted, and an mtime guess is not a substitute for it. A nil value
		// fails the string assertion too.
		value, _ := snapshot.Get(name)
		if _, isString := value.(string); !isString {
			return guardDispatchBaseline{}, false
		}
		dirty = append(dirty, name)
	}
	sort.Strings(dirty)
	toplevel, ok := guardBaselineGit(env, tree, "rev-parse", "--show-toplevel")
	if !ok || toplevel == "" {
		return guardDispatchBaseline{}, false
	}
	goos := platform.Current()
	if platform.CanonPath(toplevel, goos) != platform.CanonPath(tree, goos) {
		return guardDispatchBaseline{}, false
	}
	// The recorded id must itself be a commit: ^{commit} peels a tag or a tree
	// to another object (or fails), so a name that merely resolves to a commit
	// is refused.
	recorded, ok := guardBaselineGit(env, tree, "rev-parse", "--verify", "--end-of-options", head+"^{commit}")
	if !ok || recorded != head {
		return guardDispatchBaseline{}, false
	}
	// A different present HEAD, even an ancestor, can include intervening
	// commits; this stage must not claim removals across them.
	current, ok := guardBaselineGit(env, tree, "rev-parse", "--verify", "--end-of-options", "HEAD^{commit}")
	if !ok || current != recorded {
		return guardDispatchBaseline{}, false
	}
	return guardDispatchBaseline{worktree: tree, base: head, dirty: dirty}, true
}

// guardBaselineGit runs one bounded, read-only Git probe in tree: the
// collector's isolated environment (no inherited GIT_* selector or override),
// no replacement objects, no pager and the collector's per-call time bound. It
// returns trimmed stdout only for a successful, in-bounds run without an
// execution error; every failure is unavailable, never empty success.
func guardBaselineGit(env platform.Env, tree string, args ...string) (string, bool) {
	argv := append([]string{"--no-replace-objects", "-C", tree, "--no-pager"}, args...)
	res := platform.RunCli("git", argv, platform.RunOptions{
		Env:       collectorGitEnv(env),
		TimeoutMs: int(guardPatchTimeout / time.Millisecond),
	})
	if res.NotFound || res.TimedOut || res.Status == nil || *res.Status != 0 || res.Error != "" {
		return "", false
	}
	return strings.TrimSpace(res.Stdout), true
}
