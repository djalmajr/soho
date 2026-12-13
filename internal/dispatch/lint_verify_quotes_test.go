package dispatch

import (
	"fmt"
	"strings"
	"testing"
)

// SOH-730: a Verify: line whose command contains a single or double quote
// warns on the Warnings channel (never a refusal, warn and strict alike),
// because Verify lines run without a shell and the quotes would become
// part of the argument (E3). A quote-free command stays silent (E4).

func TestVerifyQuotesWarnsSingleAndDouble(t *testing.T) {
	for _, tc := range []struct {
		name    string
		command string
	}{
		{"single quotes", "go test ./internal/x/ -run 'A|B'"},
		{"double quotes", `go test ./internal/x/ -run "A|B"`},
		{"single quotes with shell syntax", "go test ./internal/x/ -run 'A' && echo ok"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			root := t.TempDir()
			brief := writeVerifyBrief(t, root, "Verify: "+tc.command+" → ok")
			want := fmt.Sprintf("brief %s: Verify line 12 quotes an argument (%s); Verify lines run without a shell, so the quotes become part of the argument: remove them", brief, tc.command)
			for _, mode := range []string{"warn", "strict"} {
				result := verifyTestLint(brief, mode, BriefLintOptions{})
				found := false
				for _, warning := range result.Warnings {
					if warning == want {
						found = true
					}
				}
				if !found {
					t.Errorf("%s: Warnings = %q, want it to contain %q", mode, result.Warnings, want)
				}
				if strings.Contains(result.MissingMessage, "quotes an argument") {
					t.Errorf("%s: the quotes warning must never refuse, MissingMessage = %q", mode, result.MissingMessage)
				}
				for _, unseen := range result.UnseenPaths {
					if unseen == want {
						t.Errorf("%s: the quotes warning must never join UnseenPaths", mode)
					}
				}
			}
			off := verifyTestLint(brief, "off", BriefLintOptions{})
			for _, warning := range off.Warnings {
				if strings.Contains(warning, "quotes an argument") {
					t.Errorf("off: brief_lint=off must silence the quotes warning, got %q", warning)
				}
			}
		})
	}
}

func TestVerifyQuotesControlWithoutQuotes(t *testing.T) {
	root := t.TempDir()
	brief := writeVerifyBrief(t, root, "Verify: go test ./internal/x/ -run A|B → ok", "Verify: echo ok → ok")
	for _, mode := range []string{"warn", "strict"} {
		result := verifyTestLint(brief, mode, BriefLintOptions{})
		for _, warning := range result.Warnings {
			if strings.Contains(warning, "quotes an argument") {
				t.Errorf("%s: a quote-free Verify command warned: %q", mode, warning)
			}
		}
	}
}
