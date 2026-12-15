package dispatch

import (
	"fmt"
	"regexp"
	"strings"
)

// SOH-400: a brief dispatched to the validator that names login, sign-up
// or accounts (English or Portuguese) carries a `Credentials: <channel>`
// line at column 0 outside fenced code naming where the secrets come
// from, never the secrets. Without it the lint warns once — never
// refuses, not under brief_lint=strict either — so the validator does
// not stop in round one for want of a channel nobody named.
// SOH-745: the same warning fires on sign up, log-in, logins, signups
// and sign-ups; whole-word matching keeps look-alikes such as blog in
// or designup silent.

var credentialTriggerPattern = regexp.MustCompile(`(?i)(?:\blog\s+in\b|\blog-in\b|\bsign\s+in\b|\bsign\s+up\b|\bsign-ups?\b|\bsignups?\b|\blogins?\b|\baccounts?\b|\bcontas?\b|\bcadastro\b)`)

// CredentialsWarnings returns the single SOH-400 warning for a validator
// brief, or nil for every other role. The check keys on the dispatched
// role, never the brief title. A trigger word inside fenced code or as
// part of another word does not count; a `Credentials:` line inside
// fenced code, indented, or with no channel does not satisfy the check.
func CredentialsWarnings(briefPath, body, role string) []string {
	if role != "validator" {
		return nil
	}
	lines := strings.Split(body, "\n")
	mask := briefFenceMask(lines)
	mentioned := false
	for i, line := range lines {
		if mask[i] {
			continue
		}
		if credentialTriggerPattern.MatchString(line) {
			mentioned = true
			break
		}
	}
	if !mentioned || hasCredentialsChannelLine(lines, mask) {
		return nil
	}
	return []string{fmt.Sprintf("brief %s names login, sign-up or accounts for the validator and has no 'Credentials: <channel>' line at column 0 outside fenced code: name where the secrets come from, never the secrets", briefPath)}
}

func hasCredentialsChannelLine(lines []string, mask []bool) bool {
	for i, line := range lines {
		if mask[i] {
			continue
		}
		if rest, ok := strings.CutPrefix(line, "Credentials:"); ok && strings.TrimSpace(rest) != "" {
			return true
		}
	}
	return false
}
