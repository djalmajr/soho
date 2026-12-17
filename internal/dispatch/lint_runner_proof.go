package dispatch

import (
	"fmt"
	"strings"

	"github.com/djalmajr/soho/internal/gittree"
)

// SOH-777: a brief-quality suggestion that never refuses (not under
// brief_lint=strict either; brief_lint=off returns before this file runs):
// an edit-role brief whose Owned files carry a CI job file — .github/workflows/
// or .gitlab-ci.yml, with the scopeOwnedMatch semantics the Owned audit uses,
// so globs and directory patterns count — and that carries no 'Runner proof:'
// line, is suggested to list what only the CI runner proves and to check that
// the job's triggers (paths, changes) cover the files the new step validates.
// Local proof on a dev machine misses system libraries, seccomp and the
// runner's shell expansion, and a step in a job whose triggers do not cover
// its files never runs at all.
func briefRunnerProofWarnings(brief, body string, aliases map[string][]string) []string {
	if !ownsCIJobFile(body, aliases) {
		return nil
	}
	lines := strings.Split(body, "\n")
	mask := briefFenceMask(lines)
	if hasRunnerProofLine(lines, mask) {
		return nil
	}
	return []string{fmt.Sprintf("brief %s owns a CI job file and carries no 'Runner proof:' line: list what only the CI runner proves and check that the job's triggers (paths, changes) cover the files the new step validates", brief)}
}

// ownsCIJobFile reports whether the brief's Owned files section names a CI
// job file: one of its anchored path tokens is .gitlab-ci.yml, a path under
// .github/workflows/, or a pattern that covers either (scopeOwnedMatch
// semantics, so '.github/workflows/*.yml' and the '.github/workflows/'
// directory count). The tokens come from the lint's own anchored Owned item
// reader, so a backticked name inside a parenthesized note never counts.
func ownsCIJobFile(body string, aliases map[string][]string) bool {
	for _, line := range ownedBriefSectionLines(body, aliases) {
		tokens, skip := gittree.OwnedItemLintTokensAnchored(line, "")
		if skip {
			continue
		}
		for _, token := range tokens {
			if ciJobPathOwned(token) {
				return true
			}
		}
	}
	return false
}

// ciJobPathOwned reports whether one Owned token names or covers a CI job
// file: the two exact CI paths, anything under .github/workflows/, or — with
// the same matcher the scope audit uses — a glob or directory pattern that
// covers a representative file of either (.github/workflows/ci.yml,
// .gitlab-ci.yml).
func ciJobPathOwned(token string) bool {
	trimmed := strings.TrimSuffix(token, "/")
	if trimmed == ".gitlab-ci.yml" || trimmed == ".github/workflows" || strings.HasPrefix(trimmed, ".github/workflows/") {
		return true
	}
	return scopeOwnedMatch(token, ".github/workflows/ci.yml") || scopeOwnedMatch(token, ".gitlab-ci.yml")
}

// hasRunnerProofLine reports whether a Runner proof: line outside fenced
// code declares a value, or an n/a waiver in the only form that counts
// (SOH-758): `n/a: <reason>` with a letter or digit in the reason. An
// empty value, or any other value starting with n/a, does not count. The
// grammar is hasRoundTripLine's, for this prefix.
func hasRunnerProofLine(lines []string, mask []bool) bool {
	for i, line := range lines {
		if mask[i] {
			continue
		}
		value, ok := oracleLineValue(line, "runner proof:")
		if !ok {
			continue
		}
		if rest, isNA := cutOracleNA(value); isNA {
			if naReasonValid(rest) {
				return true
			}
			continue
		}
		if strings.TrimSpace(value) != "" {
			return true
		}
	}
	return false
}
