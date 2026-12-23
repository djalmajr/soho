package dispatch

import (
	"fmt"
	"os"
	"regexp"
	"strings"
	"time"

	"github.com/djalmajr/soho/internal/platform"
	"github.com/djalmajr/soho/internal/reviewctx"
	"github.com/djalmajr/soho/internal/text"
)

// reviewGuardRoles are the roles whose dispatch must review a change, not a
// baseline: their dispatch probes the declared worktree before the send.
// core.ReviewRoles lacks validator and core.ReviewRolesAll adds ui-reviewer
// and inspector, which this guard keeps out on purpose, so the set is its
// own list here.
var reviewGuardRoles = "reviewer security-reviewer validator"

// reviewGuardRole reports whether the review worktree guard covers the role.
func reviewGuardRole(role string) bool {
	for _, word := range strings.Fields(reviewGuardRoles) {
		if word == role {
			return true
		}
	}
	return false
}

// ReviewWorktreeFinding is the send-boundary probe of the declared review
// worktree. Applicable is true only for a covered role with a usable
// declared tree; then EqualMessage is a refusal that stands regardless of
// brief_lint (the worktree HEAD is the resolved Baseline, so the review
// would see the baseline itself), and DirtyMessage is a warning the caller
// refuses under brief_lint=strict and skips under off. Equality is checked
// independently of dirtiness and its refusal has precedence: a tree that is
// both equal and dirty still carries the equality message alone, because
// committing is the remedy for both. AncestryMessage follows brief_lint like
// DirtyMessage: the resolved Baseline is not in the history of HEAD, so the
// diff from it also shows work that is not the slice's.
type ReviewWorktreeFinding struct {
	Applicable      bool
	Brief           string
	Tree            string
	Baseline        string
	mode            string
	EqualMessage    string
	AncestryMessage string
	DirtyMessage    string
}

// ReviewWorktreeGuard probes the effective declared worktree of a review-role
// dispatch before anything is sent. body is the brief being dispatched;
// inheritedBody is the open task's composed brief for an amendment (empty for
// every other route). The effective Worktree: follows ComposeAmendment's
// precedence exactly: the dispatch's own declaration wins whenever it parses
// (an explicit absolute path that no longer exists stays the declaration and
// keeps the guard unapplicable — the composed prompt keeps it too, so a stale
// explicit tree is never inherited around); only a brief with no parsable
// Worktree: line at all takes the original's. mode is the brief_lint mode the
// caller already resolved (the guard reads no config): the dirty probe
// follows it, the equality refusal does not. An out-of-scope role, a missing,
// relative or not-existing effective tree, or a Git failure keeps the
// existing admission behavior: no probe of any other directory, and unknown
// is never equal.
func ReviewWorktreeGuard(briefPath, body, inheritedBody, role, mode string, env platform.Env) ReviewWorktreeFinding {
	finding := ReviewWorktreeFinding{Brief: briefPath, mode: mode}
	if !reviewGuardRole(role) {
		return finding
	}
	tree := DeclaredWorktree(body)
	if tree == "" {
		tree = DeclaredWorktree(inheritedBody)
	}
	if tree == "" || !existingReviewTree(tree) {
		return finding
	}
	finding.Applicable, finding.Tree = true, tree
	// A missing or empty Baseline never proves equality and never blocks the
	// dirty check: an own line with an empty value falls through to the
	// inherited one, which is the original's effective declaration.
	value, found := declaredBaselineValue(body)
	if !found || value == "" {
		value, _ = declaredBaselineValue(inheritedBody)
	}
	if value != "" {
		finding.Baseline = value
		head, headOK := resolveCommitObject(env, tree, "HEAD")
		base, baseOK := resolveCommitObject(env, tree, value)
		if headOK && baseOK && head == base {
			finding.EqualMessage = fmt.Sprintf("dispatch: brief %s declares Worktree: %s whose HEAD is the declared Baseline %s: the review would see the baseline, not a change; commit the change in that worktree or correct the Baseline; nothing was sent.",
				text.SanitizeCause(briefPath), text.SanitizeCause(tree), text.SanitizeCause(value))
			return finding
		}
		if mode != "off" && headOK && baseOK {
			finding.AncestryMessage = baselineAncestryMessage(env, time.Time{}, briefPath, tree, value, base, head)
		}
	}
	if mode != "off" && reviewTreeIsDirty(env, tree) {
		finding.DirtyMessage = fmt.Sprintf("brief %s declares Worktree: %s with staged, unstaged or untracked changes: commit the change so the review sees a recorded tree",
			text.SanitizeCause(briefPath), text.SanitizeCause(tree))
	}
	return finding
}

// Recheck re-runs the two probes at the send boundary, after a wait that may
// have moved the tree (the --when-idle loop, the hc idle wait before a
// retry). It returns (equalMessage, dirtyMessage); each is empty when that
// check allows the submission. Equality refuses under every brief_lint mode;
// its message names the restoration the caller performs, so a refusal
// mid-wait is never read as a no-op. The dirty message is mode-policed by the
// caller, not here: brief_lint=strict must refuse it, warn must print it once
// and send, off never probes (f.mode). The probe runs only when the guard
// point found the tree clean, so an already-warned dirty never duplicates;
// an equality hit skips it.
func (f ReviewWorktreeFinding) Recheck(env platform.Env) (string, string) {
	return f.RecheckWithin(env, 0)
}

// RecheckWithin is Recheck with a bound for the caller's remaining dispatch
// deadline, so a send-boundary re-probe cannot overrun the shared --no-wait
// ceiling with its own Git work: within == 0 keeps the default five-second
// bound per probe, within > 0 sets one batch deadline that every probe of
// this call shares — each command keeps the default five-second cap
// shortened to the time the deadline leaves, so consecutive probes cannot
// each consume the full remaining time — and within < 0 skips the probes,
// which then answer like any failed probe: unknown, never equal, never dirt.
func (f ReviewWorktreeFinding) RecheckWithin(env platform.Env, within time.Duration) (string, string) {
	if !f.Applicable || within < 0 {
		return "", ""
	}
	deadline := time.Time{}
	if within > 0 {
		deadline = time.Now().Add(within)
	}
	if f.Baseline != "" {
		head, headOK := resolveCommitObjectDeadline(env, deadline, f.Tree, "HEAD")
		base, baseOK := resolveCommitObjectDeadline(env, deadline, f.Tree, f.Baseline)
		if headOK && baseOK && head == base {
			return fmt.Sprintf("dispatch: brief %s declares Worktree: %s whose HEAD became the declared Baseline %s while dispatch waited: the review would see the baseline, not a change; commit the change in that worktree or correct the Baseline; the task state was restored and nothing was sent.",
				text.SanitizeCause(f.Brief), text.SanitizeCause(f.Tree), text.SanitizeCause(f.Baseline)), ""
		}
	}
	if f.mode != "off" && f.DirtyMessage == "" && reviewTreeIsDirtyDeadline(env, deadline, f.Tree) {
		return "", fmt.Sprintf("dispatch: brief %s declares Worktree: %s that became dirty before submission: commit the change so the review sees a recorded tree",
			text.SanitizeCause(f.Brief), text.SanitizeCause(f.Tree))
	}
	return "", ""
}

// RecheckAncestry repeats the ancestry check at the send boundary, under the
// bound RecheckWithin documents. It resolves the Baseline and HEAD again,
// because a rebase during the wait moves either one. It answers empty under
// off, and when the guard point or an earlier recheck already reported it.
func (f ReviewWorktreeFinding) RecheckAncestry(env platform.Env, within time.Duration) string {
	if !f.Applicable || within < 0 || f.mode == "off" || f.Baseline == "" || f.AncestryMessage != "" {
		return ""
	}
	deadline := time.Time{}
	if within > 0 {
		deadline = time.Now().Add(within)
	}
	return declaredBaselineAncestry(env, deadline, f.Brief, f.Tree, f.Baseline)
}

// lintBaselineAncestry is the same check for `soho lint` and the pre-spawn
// lint of `soho run`. The dispatch lint is left out (ExpandedBody marks it):
// there ReviewWorktreeGuard reports the finding, once. A standalone lint
// without --role runs as the default edit role, so for it a Type: review
// brief counts as one for a covered role.
func lintBaselineAncestry(briefPath, body string, options BriefLintOptions, env platform.Env) string {
	standaloneReview := options.LintInheritHintPath != "" && !options.ReadOnly && BriefType(body) == "review"
	if options.ExpandedBody != "" || !reviewGuardRole(options.Role) && !standaloneReview {
		return ""
	}
	tree := DeclaredWorktree(body)
	value, _ := declaredBaselineValue(body)
	if tree == "" || value == "" || !existingReviewTree(tree) {
		return ""
	}
	return declaredBaselineAncestry(env, time.Time{}, briefPath, tree, value)
}

// declaredBaselineAncestry resolves the Baseline and HEAD once and compares
// those two commits.
func declaredBaselineAncestry(env platform.Env, deadline time.Time, briefPath, tree, value string) string {
	head, headOK := resolveCommitObjectDeadline(env, deadline, tree, "HEAD")
	base, baseOK := resolveCommitObjectDeadline(env, deadline, tree, value)
	if !headOK || !baseOK {
		return ""
	}
	return baselineAncestryMessage(env, deadline, briefPath, tree, value, base, head)
}

// baselineAncestryMessage is the text of a Baseline that is proven not to be
// an ancestor of HEAD, and empty in every other case.
func baselineAncestryMessage(env platform.Env, deadline time.Time, briefPath, tree, value, base, head string) string {
	ancestry := baseAncestryDeadline(env, deadline, tree, base, head)
	if !ancestry.NotAncestor {
		return ""
	}
	message := fmt.Sprintf("brief %s declares Baseline: %s, which is not an ancestor of HEAD in Worktree: %s: the diff from it also shows work that is not part of the change; ",
		text.SanitizeCause(briefPath), text.SanitizeCause(value), text.SanitizeCause(tree))
	// A rebase can drop the Baseline from the branch; the merge base is then
	// older than the commit the branch starts from.
	const rebased = "; if the branch was rebased, the right Baseline is the commit that it starts from now"
	switch {
	case ancestry.MergeBase == "":
		return message + "the two have no common history, so there is no merge base to use: correct the Baseline or the Worktree" + rebased
	case ancestry.MergeBase == head:
		// Naming HEAD as the Baseline would only meet the equality refusal.
		return message + fmt.Sprintf("their merge base is HEAD itself (%s), so the branch has no commit of its own: commit the change in that worktree or correct the Worktree", head)
	case ancestry.Others > 0:
		return message + fmt.Sprintf("use the merge base (one of %d): `Baseline: %s`", ancestry.Others+1, ancestry.MergeBase) + rebased
	}
	return message + fmt.Sprintf("use the merge base: `Baseline: %s`", ancestry.MergeBase) + rebased
}

// BaseAncestry compares two resolved commits of the repository at tree
// through the environment-cleaned ReferenceGit runner.
func BaseAncestry(env platform.Env, tree, base, head string) reviewctx.Ancestry {
	return baseAncestryDeadline(env, time.Time{}, tree, base, head)
}

func baseAncestryDeadline(env platform.Env, deadline time.Time, tree, base, head string) reviewctx.Ancestry {
	return reviewctx.ProbeAncestry(func(args ...string) (string, int) {
		res := ReferenceGitWithin(probeBound(deadline), env, append([]string{"-C", tree}, args...)...)
		if res.NotFound || res.TimedOut || res.Status == nil {
			return "", -1
		}
		return res.Stdout, *res.Status
	}, base, head)
}

// existingReviewTree is the existence check of the effective declaration: a
// tree that does not exist leaves the guard unapplicable — it never falls
// through to a directory nobody declared.
func existingReviewTree(tree string) bool {
	st, err := os.Stat(tree)
	return err == nil && st.IsDir()
}

var reviewCommitID = regexp.MustCompile(`^[0-9a-f]{4,64}$`)

// resolveCommitObject resolves a ref to a commit object id through the
// read-only, environment-cleaned ReferenceGit runner. The ref crosses as one
// argv operand (no shell) and --end-of-options keeps even a leading-dash
// value an operand, so the full set of revisions Git itself can name —
// Unicode branch names included — is decided by Git's resolver, not by a
// local grammar: an option-like or unknown operand simply fails to resolve.
// Only a pure hex id counts as resolved; a failed, timed-out, missing or
// oddly answered probe is unknown, never equal.
func resolveCommitObject(env platform.Env, tree, ref string) (string, bool) {
	return resolveCommitObjectDeadline(env, time.Time{}, tree, ref)
}

// resolveCommitObjectDeadline probes one ref under a shared recheck batch
// deadline; the zero deadline is the unbounded guard-point probe.
func resolveCommitObjectDeadline(env platform.Env, deadline time.Time, tree, ref string) (string, bool) {
	if ref == "" {
		return "", false
	}
	res := ReferenceGitWithin(probeBound(deadline), env, "-C", tree, "rev-parse", "--verify", "--end-of-options", ref+"^{commit}")
	if res.NotFound || res.TimedOut || res.Status == nil || *res.Status != 0 {
		return "", false
	}
	id := strings.TrimSpace(res.Stdout)
	if !reviewCommitID.MatchString(id) {
		return "", false
	}
	return id, true
}

// reviewTreeIsDirty is the dirty probe: staged, unstaged or untracked changes
// answer true; ignored files stay clean; a failed, missing or timed-out git
// answers false, so a Git failure keeps the existing admission behavior.
func reviewTreeIsDirty(env platform.Env, tree string) bool {
	return reviewTreeIsDirtyDeadline(env, time.Time{}, tree)
}

func reviewTreeIsDirtyDeadline(env platform.Env, deadline time.Time, tree string) bool {
	res := ReferenceGitWithin(probeBound(deadline), env, "-C", tree, "status", "--porcelain", "-z", "--untracked-files=normal")
	if res.NotFound || res.TimedOut || res.Status == nil || *res.Status != 0 {
		return false
	}
	return strings.Trim(res.Stdout, "\x00") != ""
}

// probeBound converts a recheck batch deadline into the ReferenceGitWithin
// bound of one probe: the zero deadline keeps the default five-second cap,
// a live deadline shortens it to the time the deadline leaves (monotonic),
// and a passed deadline yields -1, which runs no probe and answers like a
// timed-out one.
func probeBound(deadline time.Time) time.Duration {
	if deadline.IsZero() {
		return 0
	}
	left := time.Until(deadline)
	if left <= 0 {
		return -1
	}
	return left
}
