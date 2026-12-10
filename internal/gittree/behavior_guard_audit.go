package gittree

import (
	"context"

	"github.com/djalmajr/soho/internal/platform"
	"github.com/djalmajr/soho/internal/reportscan"
)

// GuardOriginMatcher reports whether recorded is still the origin marker of
// worktree, read through repository under the caller's context. It is the
// caller's existing snapshotOriginMatchesContext, passed as a value so this
// package never imports cli; a nil matcher is refused before any Git work.
type GuardOriginMatcher func(ctx context.Context, env platform.Env, repository, worktree, recorded string) bool

// RemovedBehaviorOmission is one removed behavior guard that a report did not
// disclose: the repository-relative path exactly as the inventory spelled it,
// the parser's old-side line and the guard category in the existing spelling.
// It carries no line text and no patch.
type RemovedBehaviorOmission struct {
	Path     string
	OldLine  int
	Category string
}

// AuditRemovedBehavior composes the dispatch baseline, the bound worktree
// origin, live verification, bounded collection and citation comparison into
// one read-only audit of one caller-supplied sidecar and report text. It
// writes no Git, index, marker or state file, attributes nothing to an author,
// and returns no CLI or persisted output.
//
// The sidecar and its snapshot are parsed once, and the audit requires the
// same metadata the baseline reader admits plus a worktree origin whose digest
// binds those exact loaded tree, head and snapshot values (guardSnapshotOrigin);
// a legacy or altered record without that binding is unavailable. The report's
// Behavior changes citations are parsed next: a truncated list is unavailable,
// while an absent or empty section is a complete empty disclosure list.
//
// One context, guardPatchTimeout or the caller's earlier deadline, bounds the
// whole operation: metadata and citations are checked against it, every live
// baseline probe runs under it, both marker verifications receive it, and the
// bounded collector inherits it. Live Git validation and the matcher run
// before collection; after collection the live root/HEAD and the same recorded
// marker are verified again before any result is admitted. Every probe keeps
// its original per-probe cap. Agreement at these boundaries cannot establish
// an atomic snapshot or distinguish a byte-identical substitution of the
// marker, which the audit does not claim.
//
// The first result is available and non-nil whenever the whole audit
// completed: an empty slice means every removed guard was disclosed. It is nil
// whenever anything was unavailable - no matcher, an already ended context, an
// unreadable or unbound sidecar, truncated citations, a failed live check or
// marker verification, an unavailable collection, or a context that ended
// before admission - so no partial prefix is ever published.
func AuditRemovedBehavior(ctx context.Context, env platform.Env, sidecar, repository, reportText string, matches GuardOriginMatcher) ([]RemovedBehaviorOmission, bool) {
	if matches == nil {
		return nil, false
	}
	ctx, cancel := context.WithTimeout(ctx, guardPatchTimeout)
	defer cancel()
	if ctx.Err() != nil {
		return nil, false
	}
	record, ok := readGuardDispatchRecord(sidecar, env)
	if !ok {
		return nil, false
	}
	origin, ok := guardSnapshotOrigin(record.fields, record.snapshot)
	if !ok {
		return nil, false
	}
	marker, ok := stringField(origin, "marker")
	if !ok {
		return nil, false
	}
	disclosures := reportscan.BehaviorChangeCitations(reportText)
	if disclosures.Truncated {
		return nil, false
	}
	// The matcher sees the collector's isolated environment, never the
	// caller's inherited Git selectors, on both verifications.
	gitEnv := collectorGitEnv(env)
	if !verifyGuardDispatchBaseline(ctx, env, record.baseline) {
		return nil, false
	}
	if !matches(ctx, gitEnv, repository, record.baseline.worktree, marker) {
		return nil, false
	}
	groups, ok := collectGuardRemovalBatch(ctx, env, record.baseline)
	if !ok {
		return nil, false
	}
	if !verifyGuardDispatchBaseline(ctx, env, record.baseline) {
		return nil, false
	}
	if !matches(ctx, gitEnv, repository, record.baseline.worktree, marker) {
		return nil, false
	}
	omissions, ok := compareGuardDisclosures(groups, disclosures)
	if !ok || ctx.Err() != nil {
		return nil, false
	}
	out := make([]RemovedBehaviorOmission, 0, len(omissions))
	for _, omission := range omissions {
		out = append(out, RemovedBehaviorOmission{Path: omission.path, OldLine: omission.oldLine, Category: string(omission.category)})
	}
	return out, true
}
