// Package release holds the local, read-only facts of a release round: the
// version a branch name carries, the newest v* tag (SemVer, rc-aware) and
// the checklist of the release PR's body. The forge half of the contract —
// the release PR, its body and the merged PRs into the release branch —
// lives in internal/cli/release_status.go; this file is deliberately free
// of network access and process execution so it stays unit-testable.
package release

import (
	"regexp"
	"strconv"
	"strings"

	"github.com/djalmajr/soho/internal/update"
)

// releaseBranchPrefix is the prefix of the release branches the delivery
// rule names: release/<X.Y.Z>.
const releaseBranchPrefix = "release/"

// keyForm matches the two key shapes a scope item and a merged PR may carry:
// an uppercase card key (SOH-524) or a bare "#123" number. The key is a
// token bounded by a space or by a line boundary; anything else is not a key.
var keyForm = regexp.MustCompile(`[A-Z][A-Z0-9]*-[0-9]+|#[0-9]+`)

// keyToken is the whole-token form: a key with no adjacent text.
var keyToken = regexp.MustCompile(`^(?:[A-Z][A-Z0-9]*-[0-9]+|#[0-9]+)$`)

// checkboxRe matches the start of a scope checklist line: optional leading
// spaces, a dash, one space and a checkbox. The checkbox is informational;
// the state of the item comes from the forge.
var checkboxRe = regexp.MustCompile(`^\s*-\s*\[([ xX])\]\s*`)

// controlEsc matches an ANSI/OSC escape sequence anywhere in a line, plus
// every remaining control byte. The PR body and the PR titles are untrusted
// input, so nothing from them reaches a terminal or a file raw.
var controlEsc = regexp.MustCompile(`\x1b(?:\[[0-?]*[ -/]*[@-~]|\][^\x07]*(?:\x07|\x1b\\)|[@-Z\\-_])`)
var controlBytes = regexp.MustCompile(`[\x00-\x08\x0b\x0c\x0e-\x1f\x7f]`)

// ScopeItem is one line of the release PR's checklist. Checked mirrors the
// checkbox exactly (it is informational only); Key and Title are sanitized.
type ScopeItem struct {
	Key     string
	Title   string
	Checked bool
}

// VersionFromBranch reports the version the branch name carries: exactly
// release/<X.Y.Z> with three all-digit fields, no v prefix, no prerelease.
// Anything else reports "" — the caller then reports version unknown with
// the raw branch and never guesses.
func VersionFromBranch(branch string) string {
	if !strings.HasPrefix(branch, releaseBranchPrefix) {
		return ""
	}
	name := strings.TrimPrefix(branch, releaseBranchPrefix)
	fields := strings.Split(name, ".")
	if len(fields) != 3 {
		return ""
	}
	for _, field := range fields {
		if field == "" {
			return ""
		}
		for i := 0; i < len(field); i++ {
			if field[i] < '0' || field[i] > '9' {
				return ""
			}
		}
	}
	// The version is the name after the prefix; leading zeros are kept as
	// typed so the raw branch and the reported version agree.
	return name
}

// CompareBranchVersions orders two release/<X.Y.Z> branch names by their
// version, using the SemVer ordering (release > prerelease of the same
// core). A name that is not a release branch is lower than any release
// branch; the caller only ever compares release branches.
func CompareBranchVersions(a, b string) int {
	va, oka := parseCore(VersionFromBranch(a))
	vb, okb := parseCore(VersionFromBranch(b))
	switch {
	case !oka && !okb:
		return 0
	case !oka:
		return -1
	case !okb:
		return 1
	}
	return update.Compare(va, vb)
}

// parseCore turns a strict X.Y.Z string into a Version. The all-digit fields
// are already validated by VersionFromBranch, so the parse cannot fail
// here; the ok return is kept defensive.
func parseCore(name string) (update.Version, bool) {
	fields := strings.Split(name, ".")
	if len(fields) != 3 {
		return update.Version{}, false
	}
	for _, field := range fields {
		if field == "" {
			return update.Version{}, false
		}
		if _, err := strconv.Atoi(field); err != nil {
			return update.Version{}, false
		}
	}
	return update.Version{Major: fields[0], Minor: fields[1], Patch: fields[2]}, true
}

// NewestTag returns the newest v* tag: SemVer ordering over the tags that
// parse, with a prerelease lower than the final release of the same core
// (the update package's ordering). Ties return the first spelling seen; a
// tag that does not parse is skipped. An empty result is "".
func NewestTag(tags []string) string {
	best := ""
	var bestV update.Version
	first := true
	for _, tag := range tags {
		v, err := update.ParseVersion(tag)
		if err != nil {
			continue
		}
		if first || update.Compare(v, bestV) > 0 {
			best, bestV, first = tag, v, false
		}
	}
	return best
}

// ParseScopeBody reads the Markdown checklist of the release PR body: a
// line `- [ ] KEY title` or `- [x] KEY title`. The checkbox is informational
// only. Lines that are not a checklist item, whose key is neither the card
// key nor the bare #-number form, are skipped. Titles are sanitized to one
// line of printable text.
func ParseScopeBody(body string) []ScopeItem {
	var items []ScopeItem
	for _, raw := range strings.Split(body, "\n") {
		line := strings.TrimSuffix(raw, "\r")
		match := checkboxRe.FindStringSubmatch(line)
		if match == nil {
			continue
		}
		rest := strings.TrimSpace(line[len(match[0]):])
		space := strings.IndexAny(rest, " \t")
		key := rest
		title := ""
		if space >= 0 {
			key = rest[:space]
			title = strings.TrimSpace(rest[space:])
		}
		if !keyToken.MatchString(key) {
			continue
		}
		items = append(items, ScopeItem{
			Key:     SanitizeLine(key),
			Title:   SanitizeLine(title),
			Checked: match[1] == "x" || match[1] == "X",
		})
	}
	return items
}

// KeyFromBranch derives the key of a merged or open PR from its head branch
// name: `<type>/<KEY>-<subject>` (the delivery rule's spelling). The key is
// the first uppercase card key in the branch part. An empty branch name, a
// branch without the type/key form or a branch with no key give "".
func KeyFromBranch(branch string) string {
	slash := strings.Index(branch, "/")
	if slash < 0 {
		return ""
	}
	rest := branch[slash+1:]
	return keyForm.FindString(rest)
}

// KeyFromTitle derives the key of a merged or open PR from its title: the
// first uppercase card key or bare #-number in the title, in the order the
// string shows them. An empty match gives "".
func KeyFromTitle(title string) string {
	return keyForm.FindString(sanitizeLine(title))
}

// SanitizeLine strips ANSI/OSC escape sequences and control bytes from a
// line of untrusted text and returns one printable line. A tab becomes a
// space and any remaining runes stay as-is; the result is never longer than
// the input.
func SanitizeLine(s string) string {
	return sanitizeLine(s)
}

func sanitizeLine(s string) string {
	s = controlEsc.ReplaceAllString(s, "")
	s = strings.Join(strings.Fields(s), " ")
	return controlBytes.ReplaceAllString(s, "")
}
