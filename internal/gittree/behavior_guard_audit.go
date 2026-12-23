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

// RemovedBehaviorOmission is one removed behavior guard, or one disabled or
// removed test, that a report did not disclose: the repository-relative path
// exactly as the inventory spelled it, the line and the category in the
// existing spelling. The line is OldLine for everything that is gone and
// NewLine for a disabled test, whose line exists only after the change; the
// other one is zero. It carries no line text, no test name and no patch.
type RemovedBehaviorOmission struct {
	Path     string
	OldLine  int
	NewLine  int
	Category string
}

// IsTest reports whether the omission is a disabled or removed test instead of
// a removed guard.
func (o RemovedBehaviorOmission) IsTest() bool {
	return o.Category == string(guardTestSkipped) || o.Category == string(guardTestRemoved)
}

// AuditChecks tells which parts of an audit were read whole. The omissions say
// nothing about a part that was not.
type AuditChecks struct {
	Guards bool
	Tests  bool
}

// Unchecked is the end of a warning that lists omissions: it names the part that
// was not checked, and is empty when both were.
func (c AuditChecks) Unchecked() string {
	switch {
	case !c.Guards:
		return "; the removed behavior guards were not checked"
	case !c.Tests:
		return "; the tests were not checked"
	}
	return ""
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
// The disabled and removed tests are a second collection inside the same
// context (collectGuardTests). It gets half of the time left after the guards,
// so a slow test read cannot consume the final verification and silence the
// guards. When it is unavailable it adds nothing. The other way round, a guard
// batch refused by a cap does not hide the tests: a deleted test file easily
// holds more removed guards than the cap. checked says so then, so the
// caller can say that the list is silent about guards.
//
// The first result is available and non-nil whenever the whole audit
// completed: an empty slice means everything was disclosed. The guards come
// first, in their order, then the tests. It is nil
// whenever anything was unavailable - no matcher, an already ended context, an
// unreadable or unbound sidecar, truncated citations, a failed live check or
// marker verification, an unavailable collection, or a context that ended
// before admission - so no partial prefix is ever published.
func AuditRemovedBehavior(ctx context.Context, env platform.Env, sidecar, repository, reportText string, matches GuardOriginMatcher) (omissions []RemovedBehaviorOmission, checked AuditChecks, ok bool) {
	if matches == nil {
		return nil, AuditChecks{}, false
	}
	ctx, cancel := context.WithTimeout(ctx, guardPatchTimeout)
	defer cancel()
	if ctx.Err() != nil {
		return nil, AuditChecks{}, false
	}
	record, ok := readGuardDispatchRecord(sidecar, env)
	if !ok {
		return nil, AuditChecks{}, false
	}
	origin, ok := guardSnapshotOrigin(record.fields, record.snapshot)
	if !ok {
		return nil, AuditChecks{}, false
	}
	marker, ok := stringField(origin, "marker")
	if !ok {
		return nil, AuditChecks{}, false
	}
	disclosures := reportscan.BehaviorChangeCitations(reportText)
	if disclosures.Truncated {
		return nil, AuditChecks{}, false
	}
	// The matcher sees the collector's isolated environment, never the
	// caller's inherited Git selectors, on both verifications.
	gitEnv := collectorGitEnv(env)
	if !verifyGuardDispatchBaseline(ctx, env, record.baseline) {
		return nil, AuditChecks{}, false
	}
	if !matches(ctx, gitEnv, repository, record.baseline.worktree, marker) {
		return nil, AuditChecks{}, false
	}
	groups, guardsOK := collectGuardRemovalBatch(ctx, env, record.baseline)
	if ctx.Err() != nil {
		return nil, AuditChecks{}, false
	}
	changes, testsOK := auditGuardTests(ctx, env, record.baseline)
	tests := undisclosedGuardTests(changes, disclosures.Citations)
	if !guardsOK && len(tests) == 0 {
		return nil, AuditChecks{}, false
	}
	if !verifyGuardDispatchBaseline(ctx, env, record.baseline) {
		return nil, AuditChecks{}, false
	}
	if !matches(ctx, gitEnv, repository, record.baseline.worktree, marker) {
		return nil, AuditChecks{}, false
	}
	removed, ok := compareGuardDisclosures(groups, disclosures)
	if !ok || ctx.Err() != nil {
		return nil, AuditChecks{}, false
	}
	out := make([]RemovedBehaviorOmission, 0, len(removed)+len(tests))
	for _, omission := range removed {
		out = append(out, RemovedBehaviorOmission{Path: omission.path, OldLine: omission.oldLine, Category: string(omission.category)})
	}
	for _, change := range tests {
		out = append(out, RemovedBehaviorOmission{Path: change.path, OldLine: change.oldLine, NewLine: change.newLine, Category: string(change.category)})
	}
	return out, AuditChecks{Guards: guardsOK, Tests: testsOK}, true
}
