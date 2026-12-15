package briefscope

import (
	"strings"
	"testing"
)

// SOH-599 decision 1: Changes: is parsed exactly like Removes:.
func TestSoh599ParseChanges(t *testing.T) {
	got := Parse("Changes: updatedAt")
	if len(got.Changes) != 1 || got.Changes[0].Line != 1 || strings.Join(got.Changes[0].Identifiers, ",") != "updatedAt" {
		t.Fatalf("Changes = %#v, want one updatedAt at line 1", got.Changes)
	}
	got = Parse("Changes:  alpha, beta,gamma  , \tdelta ")
	if len(got.Changes) != 1 || strings.Join(got.Changes[0].Identifiers, ",") != "alpha,beta,gamma,delta" {
		t.Fatalf("Changes = %#v, want alpha,beta,gamma,delta", got.Changes)
	}
	// Column 0 and outside fenced code, like every scope line.
	got = Parse(" Changes: alpha\n```\nChanges: beta\n```\nChanges: gamma")
	if len(got.Changes) != 1 || got.Changes[0].Line != 5 || got.Changes[0].Identifiers[0] != "gamma" {
		t.Fatalf("Changes = %#v, want only gamma at line 5", got.Changes)
	}
	if len(got.Malformed) != 0 {
		t.Fatalf("Malformed = %#v, want none", got.Malformed)
	}
}

// TestSoh599RefusesInvalidChangesIdentifiers: E2 — invalid Changes:
// identifiers are malformed like Removes: ones, named as Changes.
func TestSoh599RefusesInvalidChangesIdentifiers(t *testing.T) {
	for _, tc := range []struct{ name, body, reason string }{
		{"no identifier", "Changes:", "no identifier"},
		{"only commas", "Changes: , ,", "no identifier"},
		{"space", "Changes: foo bar", "Changes identifier foo bar is not allowed (space)"},
		{"single quote", "Changes: a'b", "Changes identifier a'b is not allowed (single quote)"},
		{"shell token", "Changes: a|b", "Changes identifier a|b is not allowed (shell syntax (|))"},
		{"quoted", "Changes: 'x'", "Changes identifier 'x' is not allowed (single quote)"},
		{"control", "Changes: a\x01b", "Changes identifier a\x01b is not allowed (control character)"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got := Parse(tc.body)
			if len(got.Changes) != 0 {
				t.Fatalf("Changes = %#v, want none", got.Changes)
			}
			if len(got.Malformed) != 1 || got.Malformed[0].Kind != KindChanges || got.Malformed[0].Reason != tc.reason {
				t.Fatalf("Malformed = %#v, want one Changes %q", got.Malformed, tc.reason)
			}
		})
	}
}

func TestSoh599ParseChangesKeepsValidIdentifiers(t *testing.T) {
	got := Parse("Changes: alpha, foo bar, beta")
	if len(got.Changes) != 1 || strings.Join(got.Changes[0].Identifiers, ",") != "alpha,beta" {
		t.Fatalf("Changes = %#v, want alpha and beta", got.Changes)
	}
	if len(got.Malformed) != 1 || got.Malformed[0].Reason != "Changes identifier foo bar is not allowed (space)" {
		t.Fatalf("Malformed = %#v, want the foo bar refusal", got.Malformed)
	}
}
