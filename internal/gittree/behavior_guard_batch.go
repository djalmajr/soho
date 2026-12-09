package gittree

import (
	"context"

	"github.com/djalmajr/soho/internal/platform"
)

// The hard bounds of one guard-removal batch: at most guardBatchMaxPaths
// candidate paths and guardBatchMaxRemovals accumulated removed guards across
// them. Exactly the cap is admissible; one more refuses the whole batch, which
// never publishes a prefix.
const (
	guardBatchMaxPaths    = 128
	guardBatchMaxRemovals = 128
)

// guardBatchGroup is one candidate path's nonempty removed-guard group: the
// path exactly as the inventory spelled it, and the parser's removals in patch
// order.
type guardBatchGroup struct {
	path     string
	removals []removedGuard
}

// collectGuardRemovalBatch composes the candidate inventory and the literal
// per-file patch collector into one bounded, read-only audit of a verified
// dispatch baseline. It enumerates the candidates once, then reads each
// candidate's patch through collectGuardRemovals with the same worktree and
// base commit, so one caller-verified tree and exact commit decide the whole
// batch. Only nonempty per-path removal groups are returned, in candidate
// order; an available empty inventory or a batch whose patches carry no guard
// removals is valid evidence with no groups. It takes no report input and
// writes no Git, index or state file, and it attributes nothing to an author.
//
// One shared budget bounds the whole operation: guardPatchTimeout, or the
// caller's earlier deadline, covers candidate discovery, every patch
// collection and the final admission, so a late result is never published.
// The second result is false, with no groups, whenever the inventory is
// unavailable, any patch is unavailable (including one that fails after
// earlier valid removals), the deadline expires or the caller cancels. No
// patch command is launched after an unavailable inventory or a known
// path-cap overflow, and an overflow of either hard cap refuses the entire
// batch instead of returning the prefix collected so far.
func collectGuardRemovalBatch(ctx context.Context, env platform.Env, baseline guardDispatchBaseline) ([]guardBatchGroup, bool) {
	// The one shared budget: the inner collectors derive their per-call bound
	// from this context, so neither can outlive it.
	ctx, cancel := context.WithTimeout(ctx, guardPatchTimeout)
	defer cancel()
	paths, ok := guardCandidatePaths(ctx, env, baseline)
	if !ok {
		return nil, false
	}
	if len(paths) > guardBatchMaxPaths {
		return nil, false
	}
	groups := make([]guardBatchGroup, 0, len(paths))
	total := 0
	for _, relPath := range paths {
		// A deadline that already expired launches no further patch.
		if ctx.Err() != nil {
			return nil, false
		}
		removals, ok := collectGuardRemovals(ctx, env, baseline.worktree, baseline.base, relPath)
		if !ok {
			return nil, false
		}
		total += len(removals)
		if total > guardBatchMaxRemovals {
			return nil, false
		}
		if len(removals) > 0 {
			groups = append(groups, guardBatchGroup{path: relPath, removals: removals})
		}
	}
	// Final admission: a result completed after the deadline or a
	// cancellation is not evidence.
	if ctx.Err() != nil {
		return nil, false
	}
	return groups, true
}
