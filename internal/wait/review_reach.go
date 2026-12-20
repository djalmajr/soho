package wait

// The P2 normal-path advisory of settled review reports (SOH-837).
//
// checkReviewReach warns, once per report, when a counted P2 finding of a
// review report carries no `Normal path:` line: every P2, in any round,
// names the ordinary use that reaches the defect, or it is graded P3. The
// findings are the reportscan recognizer's (reportscan.FindingLines, the
// lines reportscan.FindingMarks counts), matched by their F-number, and a
// finding's text runs from its line up to the next counted finding line,
// the next level-2 heading or the end of the report. A `Normal path:` line
// inside fenced code, an HTML comment or the ## Ruled out section does not
// count, and the finding's own line never counts, whatever its prefix: only
// a later line inside the span covers. The check never changes the wait's
// status, exit code or counts, and review_reach=off silences it.

import (
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"

	"github.com/djalmajr/soho/internal/core"
	"github.com/djalmajr/soho/internal/gittree"
	"github.com/djalmajr/soho/internal/platform"
	"github.com/djalmajr/soho/internal/reportscan"
)

// reviewReachPriorityRE reads a finding line's priority the way the rounds
// ledger reads it (internal/rounds/ledger.go, ledgerPriorityRE): a
// standalone P0–P3 token, a non-alphanumeric character or the line edge on
// both sides. The ledger's own read is unexported and reportscan carries no
// second P0–P3 regex, so the same rule is read here on the shared finding
// lines.
var reviewReachPriorityRE = regexp.MustCompile(`(^|[^A-Za-z0-9])P([0-3])($|[^A-Za-z0-9])`)

// reviewReachListPrefixRE matches the optional list marker and spaces a
// `Normal path:` line may carry before its label (a -, * or + bullet or a
// numbered item, with the indentation of either).
var reviewReachListPrefixRE = regexp.MustCompile(`^[ \t]*(?:[-*+][ \t]+|[0-9]+[.)][ \t]+)?[ \t]*`)

// reviewReachHeading2RE matches a level-2 ATX heading (up to three spaces
// of indentation, then ## and either a space or a tab or the end of the
// line): a finding's text ends at it. A ### heading is not one.
var reviewReachHeading2RE = regexp.MustCompile(`^ {0,3}##([ \t].*)?$`)

// checkReviewReach is the done case's P2 normal-path advisory, called from
// checkFindingMarks after its existing work: with a review header, every
// counted P2 finding carries a `Normal path:` line inside its own text. A
// missing one warns once per report, through the review-reach-warned wait
// file, exactly as the finding-marks warning does. It never changes status,
// exit or counts.
func checkReviewReach(sd, agent, report, text string, header *reportscan.ReviewHeaderResult, cwd string, env platform.Env) {
	// Without a review header the report is not a review, whatever P2 lines
	// it quotes; the caller already required one, and the guard keeps the
	// check independent of its caller.
	if text == "" || header == nil {
		return
	}
	if reviewReachSilenced(sd, report, cwd, env) {
		return
	}
	missing := reviewReachP2WithoutNormalPath(text)
	if len(missing) == 0 {
		return
	}
	prev, _ := readWaitFile(sd, agent, "review-reach-warned")
	if prev == report {
		return
	}
	sendWarning(reviewReachWarning(agent, missing))
	// The warning already went out; a marker that cannot persist only lets
	// it repeat on the next poll, never aborting the settlement.
	_ = os.WriteFile(filepath.Join(sd, "wait", agent+".review-reach-warned"), []byte(report+"\n"), 0o666)
}

// reviewReachWarning builds the advisory message: the report's agent, the
// count and the F-numbers of the P2 findings without a `Normal path:` line.
func reviewReachWarning(agent string, numbers []int) string {
	parts := make([]string, len(numbers))
	for i, n := range numbers {
		parts[i] = "F" + strconv.Itoa(n)
	}
	return fmt.Sprintf("report of '%s' has %d P2 finding(s) without a 'Normal path:' line (%s): name the ordinary use that reaches each one, or grade it P3", agent, len(numbers), strings.Join(parts, ", "))
}

// reviewReachSilenced reports whether review_reach=off silences the
// advisory: any other value, absent or empty, keeps it on. The key reads
// with the precedence the other wait keys use (core.Cfg: the
// SOHO_REVIEW_REACH environment variable first, then the configuration
// layers); checkFindingMarks carries no config context, so the layers load
// from the worker's recorded root, and a report without an absolute
// recorded root reads the wait's own working directory — the cwd passed to
// WaitFor, the root the other wait config keys use when there is no sidecar,
// never the process cwd (SOH-845) — and only then falls back to on.
func reviewReachSilenced(sd, report, cwd string, env platform.Env) bool {
	// The override reads the wait's own env, not the process environment
	// (SOH-878). The config layers below still load with the process
	// environment: the wait's env may carry no skill directory or HOME (a
	// library caller's minimal env), and LoadConfig needs both.
	if value := env.Get("SOHO_REVIEW_REACH"); value != "" {
		return value == "off"
	}
	root := gittree.GitTree(sd, report)
	if root == "" {
		// The wait's own cwd, not the process cwd (SOH-845): a library
		// caller's WaitFor cwd can differ from os.Getwd.
		root = cwd
	}
	ctx := core.LoadConfig(platform.EnvFromOS(), root)
	if entry, ok := ctx.Entries["review_reach"]; ok {
		return entry.Value == "off"
	}
	return false
}

// reviewReachP2WithoutNormalPath returns the numbers of the report's
// counted P2 findings whose text carries no `Normal path:` line, in report
// order. One ordered walk reads the report the way FindingLines reads it
// (the shared walker's fence, comment and Ruled out bounds, the masked line
// matched byte for byte), keeping the current finding open from its line to
// the next counted finding line, the next level-2 heading or the end of the
// text. The scan is bounded by the report text and builds no regex from it.
func reviewReachP2WithoutNormalPath(text string) []int {
	out := []int{}
	fls := reportscan.FindingLines(text)
	if len(fls) == 0 {
		return out
	}
	ruledOut := reportscan.OutsideRuledOutFlags(text)
	priorities := make([]int, len(fls))
	for i, fl := range fls {
		priorities[i] = reviewReachPriority(fl.Line)
	}
	covered := make([]bool, len(fls))
	next, open := 0, -1
	fence := ""
	inComment := false
	for i, raw := range strings.Split(text, "\n") {
		var masked string
		if inComment {
			// The comment state is tracked before fences, the shared
			// walker's order: a fence opener inside a comment opens none.
			masked, inComment = reviewReachMask(raw, true)
		} else {
			if fence == "" {
				if opened := metricsFenceOpen.FindStringSubmatch(raw); opened != nil {
					fence = opened[1]
					continue
				}
			} else {
				if closed := metricsFenceClose.FindStringSubmatch(raw); closed != nil && closed[1][0] == fence[0] && len(closed[1]) >= len(fence) {
					fence = ""
				}
				continue
			}
			masked, inComment = reviewReachMask(strings.TrimRight(raw, "\r"), false)
		}
		// A line the walker hides entirely (empty or comment-carried) and a
		// line inside ## Ruled out carry no finding text and no label.
		if masked == "" || i >= len(ruledOut) || !ruledOut[i] {
			continue
		}
		if next < len(fls) && masked == fls[next].Line {
			// The counted finding's own line: its text starts here, and the
			// label never counts from this line, whatever its prefix (the
			// settled rule): only a later line inside the span covers, so a
			// line that begins with the label still warns.
			open, next = next, next+1
			continue
		}
		if reviewReachHeading2RE.MatchString(masked) {
			open = -1
			continue
		}
		if open >= 0 && reviewReachNormalPath(masked) {
			covered[open] = true
		}
	}
	for i, fl := range fls {
		if !covered[i] && priorities[i] == 2 {
			out = append(out, fl.Number)
		}
	}
	return out
}

// reviewReachPriority returns the finding line's priority (0–3 for the P0–P3
// token it carries, -1 when it carries no readable one), read the way the
// rounds ledger reads it.
func reviewReachPriority(line string) int {
	m := reviewReachPriorityRE.FindStringSubmatch(line)
	if m == nil {
		return -1
	}
	priority, _ := strconv.Atoi(m[2])
	return priority
}

// reviewReachNormalPath reports whether the masked line is a `Normal path:`
// line: the label case-sensitively after an optional list marker and
// spaces. A comment span (the NUL runs reviewReachMask writes) leaves the
// text after it visible, so the runs read as spaces here.
func reviewReachNormalPath(masked string) bool {
	rest := reviewReachListPrefixRE.ReplaceAllString(masked, "")
	return strings.HasPrefix(rest, "Normal path:")
}

// reviewReachMask replaces every HTML comment span of line with NUL runs —
// the shared walker's masking (reportscan's commentSpan), byte for byte, so
// the masked lines compare equal to reportscan.FindingLines' — and reports
// whether a comment is still open at the line's end. A comment hides only
// its own span: the visible text before and after it stays, and a later
// "<!--" on the closing line can open a new comment.
func reviewReachMask(line string, inComment bool) (string, bool) {
	if !inComment && !strings.Contains(line, "<!--") {
		return line, false
	}
	var out strings.Builder
	out.Grow(len(line))
	hidden, i := inComment, 0
	for i < len(line) {
		if hidden {
			end := strings.Index(line[i:], "-->")
			if end < 0 {
				out.WriteString(strings.Repeat("\x00", len(line)-i))
				return out.String(), true
			}
			out.WriteString(strings.Repeat("\x00", end+3))
			i += end + 3
			hidden = false
			continue
		}
		open := strings.Index(line[i:], "<!--")
		if open < 0 {
			out.WriteString(line[i:])
			return out.String(), false
		}
		open += i
		out.WriteString(line[i:open])
		close := strings.Index(line[open+4:], "-->")
		if close < 0 {
			out.WriteString(strings.Repeat("\x00", len(line)-open))
			return out.String(), true
		}
		i = open + 4 + close + 3
		out.WriteString(strings.Repeat("\x00", i-open))
	}
	return out.String(), false
}
