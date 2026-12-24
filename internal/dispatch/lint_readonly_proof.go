package dispatch

import (
	"fmt"
	"strings"

	"github.com/djalmajr/soho/internal/briefverify"
)

// SOH-776: a brief-quality suggestion that never refuses (not under
// brief_lint=strict either; brief_lint=off returns before this file runs):
// an edit-role brief whose Goal or Expected result (outside fenced code)
// claims a read-only mode — a whole token --check, --dry-run or --plan, or
// the phrases "não grava", "does not write", "no writes", "read-only mode"
// or "dry run" — and that carries no Verify: line and no 'Read-only proof:'
// line, is suggested to carry a criterion that measures the claim: the hash
// and mtime of the target files equal before and after, or a tree-content
// comparison test. A criterion accepted without measurement is how the
// appliance shipped an unproven "--check não grava".
//
// The trigger is the SOH-599 mechanism itself: whole words only inside the
// Goal and Expected result sections, text inside backticks or fenced code
// never counts, and the neighbour rule of hasWholePhrase keeps --plan from
// matching --planned or planned.
var readOnlyModePhrases = []string{
	"--check", "--dry-run", "--plan",
	"não grava", "does not write", "no writes",
	"read-only mode", "dry run",
}

// briefReadonlyProofWarnings returns the SOH-776 warning of one edit-role
// brief. The caller appends it to Warnings only.
func briefReadonlyProofWarnings(brief, body string, aliases map[string][]string) []string {
	lines := strings.Split(body, "\n")
	mask := briefFenceMask(lines)
	text := normalizeOracleText(sectionText(lines, mask, "Goal", aliases) + "\n" + sectionText(lines, mask, "Expected result", aliases))
	if text == "" || !hasWholePhrase(text, readOnlyModePhrases) {
		return nil
	}
	// A well-formed Verify: or Hard verify: line is the brief's existing
	// proof channel (briefverify.Parse counts the lines the lint records): a
	// hash or mtime comparison is naturally a Verify command, so one line
	// silences the suggestion.
	if verifies, _ := briefverify.Parse(body); len(verifies) > 0 {
		return nil
	}
	if verifies, _ := briefverify.ParseHard(body); len(verifies) > 0 {
		return nil
	}
	if hasReadonlyProofLine(lines, mask) {
		return nil
	}
	return []string{fmt.Sprintf("brief %s claims a read-only mode and carries no 'Verify:' line and no 'Read-only proof:' line: add a criterion proving the hash and mtime of the target files are equal before and after, or a tree-content comparison test", brief)}
}

// hasReadonlyProofLine reports whether a Read-only proof: line outside
// fenced code declares a value, or an n/a waiver in the only form that
// counts (SOH-758): `n/a: <reason>` with a letter or digit in the reason.
// An empty value, or any other value starting with n/a, does not count. The
// grammar is hasRoundTripLine's, for this prefix.
func hasReadonlyProofLine(lines []string, mask []bool) bool {
	for i, line := range lines {
		if mask[i] {
			continue
		}
		value, ok := oracleLineValue(line, "read-only proof:")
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
