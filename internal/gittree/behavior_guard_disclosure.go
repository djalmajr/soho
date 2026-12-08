package gittree

import "github.com/djalmajr/soho/internal/reportscan"

// guardBatchOmission is one removed guard of an admitted batch that the report
// did not disclose: the group's path exactly as the inventory spelled it, the
// parser's old-side line and the guard category. It carries no line text.
type guardBatchOmission struct {
	path     string
	oldLine  int
	category guardCategory
}

// compareGuardDisclosures compares one complete, admitted guard-removal batch
// with the parsed Behavior changes disclosures and returns the removals no
// citation covers, in batch order: each group in order, and each group's
// removals in the parser's removal order. A removal is suppressed only by a
// citation whose path equals the group's path byte for byte and whose old-side
// line equals the removal's; the citation's line text and description are
// never interpreted, paths are never normalized or matched by pattern, and no
// path is opened.
//
// The second result reports whether the comparison is available. A truncated
// citation list is unavailable with no omissions, even when the batch is
// empty: the parser stopped before the section's end, so no partial comparison
// can establish a missing citation. A complete absent or empty section is
// different: it is an empty disclosure list, so every removal is an omission.
// An empty admitted batch with untruncated disclosures is available with an
// empty result. The available omissions are always non-nil, so a nil slice
// means the comparison is unavailable.
func compareGuardDisclosures(groups []guardBatchGroup, disclosures reportscan.BehaviorChangeCitationsResult) ([]guardBatchOmission, bool) {
	if disclosures.Truncated {
		return nil, false
	}
	omissions := []guardBatchOmission{}
	for _, group := range groups {
		for _, removal := range group.removals {
			if !guardDisclosed(group.path, removal.oldLine, disclosures.Citations) {
				omissions = append(omissions, guardBatchOmission{
					path:     group.path,
					oldLine:  removal.oldLine,
					category: removal.category,
				})
			}
		}
	}
	return omissions, true
}

// guardDisclosed reports whether one citation carries exactly this literal
// path and old-side line. Only those two identity fields are read; the
// citation's line text is not evidence.
func guardDisclosed(path string, oldLine int, citations []reportscan.BehaviorChangeCitation) bool {
	for _, citation := range citations {
		if citation.Path == path && citation.OldLine == oldLine {
			return true
		}
	}
	return false
}
