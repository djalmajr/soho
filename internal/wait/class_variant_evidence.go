package wait

// Class variant evidence of settled correction reports (SOH-534).
//
// A correction report that marks a finding fixed must cite, for every
// variant the dispatched brief listed under ## Class variants, a distinct
// named test under ## Class variant evidence. This file reads the expected
// IDs from the settled report's accepted dispatch sidecar and withholds a
// fixed answer the report's evidence does not completely cover: the answer
// stays out of review_responses.fixed and is listed, with its coverage, in
// review_responses.fixed_without_variant_evidence. The sidecar and the
// report are untrusted text: nothing here runs a cited test or reads Git.

import (
	"fmt"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"

	"github.com/djalmajr/soho/internal/core"
	"github.com/djalmajr/soho/internal/jsonjs"
	"github.com/djalmajr/soho/internal/reportscan"
)

// classVariantSidecarLimit is the size bound of one dispatch sidecar read:
// the same 1 MiB per-sidecar cap the gittree inspection uses. A longer
// sidecar is refused as a whole, never truncated.
const classVariantSidecarLimit = 1 << 20

// WarningReviewVariantEvidence is the review-responses marker key of the
// warning for fixed answers without complete class variant evidence. It is
// distinct from every other review warning key, so a warning of another
// kind never silences it and it never silences another.
const WarningReviewVariantEvidence = "variant-evidence"

// classVariantIDRE is the canonical sidecar spelling of one variant ID:
// F<n>.<m> with positive numbers and no leading zero, the spelling the
// brief's ## Class variants section and the report evidence use.
var classVariantIDRE = regexp.MustCompile(`^F([1-9][0-9]*)\.([1-9][0-9]*)$`)

// classVariantSidecar reads the first readable dispatch sidecar of the
// report, in the order every existing sidecar lookup uses: the state briefs
// directory, then beside the report. The first readable sidecar is final:
// when it is malformed or lacks the field, a second copy is never consulted,
// so a legacy task cannot borrow IDs from another dispatch's copy.
func classVariantSidecar(sd, report string) *jsonjs.Object {
	base := strings.TrimSuffix(filepath.Base(report), ".md") + ".dispatch.json"
	for _, path := range []string{filepath.Join(sd, "briefs", base), filepath.Join(filepath.Dir(report), base)} {
		raw, err := core.ReadScratchReportLimited(path, classVariantSidecarLimit)
		if err != nil {
			continue
		}
		value, err := jsonjs.Parse(raw)
		obj, _ := value.(*jsonjs.Object)
		if err != nil || obj == nil {
			return nil
		}
		return obj
	}
	return nil
}

// classVariantExpectedIDs returns the canonical variant IDs the settled
// correction's accepted dispatch recorded, or nil when no valid inventory is
// available. Only the sidecar of this report counts, and only when it is the
// accepted dispatch of the settled role with a recorded brief digest: a
// mismatched role, an attempted dispatch, a missing digest or a sidecar
// without the field (a legacy dispatch) yields none. An inventory that is not
// entirely canonical is unavailable as a whole: a partially decoded list
// cannot prove completeness.
func classVariantExpectedIDs(sd, report, role string) []reportscan.ClassVariantID {
	sidecar := classVariantSidecar(sd, report)
	if sidecar == nil {
		return nil
	}
	submission, _ := sidecarString(sidecar, "submission")
	recorded, _ := sidecarString(sidecar, "role")
	digest, _ := sidecarString(sidecar, "brief_sha256")
	if submission != "accepted" || role == "" || recorded != role || digest == "" {
		return nil
	}
	value, ok := sidecar.Get("class_variant_ids")
	if !ok {
		return nil
	}
	items, ok := value.([]any)
	if !ok {
		return nil
	}
	ids := make([]reportscan.ClassVariantID, 0, len(items))
	for _, item := range items {
		raw, ok := item.(string)
		if !ok {
			return nil
		}
		id, ok := parseClassVariantID(raw)
		if !ok {
			return nil
		}
		ids = append(ids, id)
	}
	return ids
}

// parseClassVariantID validates one canonical F<n>.<m> sidecar string.
func parseClassVariantID(raw string) (reportscan.ClassVariantID, bool) {
	m := classVariantIDRE.FindStringSubmatch(raw)
	if m == nil {
		return reportscan.ClassVariantID{}, false
	}
	finding, err := strconv.Atoi(m[1])
	if err != nil {
		return reportscan.ClassVariantID{}, false
	}
	variant, err := strconv.Atoi(m[2])
	if err != nil {
		return reportscan.ClassVariantID{}, false
	}
	return reportscan.ClassVariantID{Finding: finding, Variant: variant}, true
}

// variantWithholding is one fixed answer withheld from the line: the finding
// and the coverage that did not prove it.
type variantWithholding struct {
	Finding  int
	Coverage reportscan.ClassVariantCoverage
}

// reviewVariantWithholdings applies the expected IDs to the report's fixed
// answers: a known finding with expected variants keeps its fixed answer only
// on complete evidence. A finding the review does not number, and one
// without expected variants, keeps the existing answer semantics untouched.
// The returned kept list preserves the fixed answer order.
func reviewVariantWithholdings(reportText string, fixed, reviewNumbers []int, expected []reportscan.ClassVariantID) ([]int, []variantWithholding) {
	if len(expected) == 0 {
		return fixed, nil
	}
	evidence := reportscan.ClassVariantEvidence(reportText)
	kept := make([]int, 0, len(fixed))
	withheld := []variantWithholding{}
	for _, n := range fixed {
		if !slices.Contains(reviewNumbers, n) || !classVariantsFor(expected, n) {
			kept = append(kept, n)
			continue
		}
		coverage := evidence.Coverage(n, expected)
		if coverage.State != reportscan.ClassVariantsIncomplete {
			kept = append(kept, n)
			continue
		}
		withheld = append(withheld, variantWithholding{Finding: n, Coverage: coverage})
	}
	return kept, withheld
}

// classVariantsFor reports whether the inventory expects any variant of the
// finding, so Coverage runs only on an applicable finding.
func classVariantsFor(expected []reportscan.ClassVariantID, finding int) bool {
	for _, id := range expected {
		if id.Finding == finding {
			return true
		}
	}
	return false
}

// variantWithheldEntries is the JSON form of the withheld answers: one object
// per finding in fixed-response order, its counts, the canonical ID arrays and
// the truncation flag.
func variantWithheldEntries(withheld []variantWithholding) []any {
	out := make([]any, len(withheld))
	for i, w := range withheld {
		c := w.Coverage
		out[i] = jsonjs.O(
			"finding", c.Finding,
			"expected", c.Expected,
			"covered", c.Covered,
			"missing", classVariantIDStrings(c.Missing),
			"ambiguous", classVariantIDStrings(c.Ambiguous),
			"repeated", classVariantIDStrings(c.Repeated),
			"truncated", c.Truncated,
		)
	}
	return out
}

// classVariantIDStrings is the JSON array form of canonical variant IDs.
func classVariantIDStrings(ids []reportscan.ClassVariantID) []any {
	out := make([]any, len(ids))
	for i, id := range ids {
		out[i] = id.String()
	}
	return out
}

// VariantEvidenceWarning builds the one warning of a report with withheld
// fixed answers: it names the affected findings and the evidence heading the
// worker must add. Only numbers this check derived are printed; the report's
// citation text never is.
func VariantEvidenceWarning(agent string, withheld []variantWithholding) ReportWarning {
	findings := make([]int, len(withheld))
	for i, w := range withheld {
		findings[i] = w.Finding
	}
	message := fmt.Sprintf("report of '%s' marks %d finding(s) fixed without complete class variant evidence (%s): add a '## Class variant evidence' entry '- F<n>.<m>: `<test>`' for each expected variant, with a distinct test per variant", agent, len(findings), formatFindingNumbers(findings))
	return ReportWarning{WarningReviewVariantEvidence, message}
}
