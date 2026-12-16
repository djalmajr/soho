package dispatch

import (
	"testing"
)

// SOH-758: a Round trip:/Oracle: value starting with n/a silences its
// warning only in the form `n/a: <reason>` with a letter or digit in the
// reason, in any case.

func TestSoh758RoundTripNAFormsWarn(t *testing.T) {
	repo, env := scopeFixtureRepo(t, map[string]string{"a.txt": "x\n"})
	cases := []struct {
		name  string
		value string
		want  bool
	}{
		{"n/a dot warns", "Round trip: n/a.", true},
		{"n/a no state warns", "Round trip: n/a no state", true},
		{"bare n/a warns", "Round trip: n/a", true},
		{"n/a colon without reason warns", "Round trip: n/a:", true},
		{"n/a colon punctuation warns", "Round trip: n/a: .", true},
		{"uppercase N/A without colon warns", "Round trip: N/A no state", true},
		{"n/a with reason is silent", "Round trip: n/a: no state kept", false},
		{"uppercase N/A with reason is silent", "Round trip: N/A: no state kept", false},
		{"a real pair is silent", "Round trip: store.Open -> store.Load", false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			file := soh599Brief(t, repo, "backend", "The appliance writes its state file.", "Done.", []string{tc.value}, []string{"a.txt"})
			got := soh599Lint(t, file, env, BriefLintOptions{})
			if soh599Warns(got.Warnings, soh599RoundTripWarning) != tc.want {
				t.Fatalf("Warnings = %#v, want Round trip warning=%v", got.Warnings, tc.want)
			}
		})
	}
}

func TestSoh758OracleNAFormsWarn(t *testing.T) {
	repo, env := scopeFixtureRepo(t, map[string]string{"a.txt": "x\n"})
	cases := []struct {
		name  string
		value string
		want  bool
	}{
		{"n/a dot warns", "Oracle: n/a.", true},
		{"n/a no state warns", "Oracle: n/a no state", true},
		{"bare n/a warns", "Oracle: n/a", true},
		{"n/a colon without reason warns", "Oracle: n/a:", true},
		{"n/a colon punctuation warns", "Oracle: n/a: .", true},
		{"uppercase N/A without colon warns", "Oracle: N/A no state", true},
		{"n/a with reason is silent", "Oracle: n/a: no state kept", false},
		{"uppercase N/A with reason is silent", "Oracle: N/A: no state kept", false},
		{"n/a with reason before separator is silent", "Oracle: n/a: no state kept; out: header order", false},
		{"a real oracle is silent", "Oracle: status, body; out: header order", false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			file := soh599Brief(t, repo, "backend", "Do the slice.", "Behavior is equivalent to before.", []string{tc.value}, []string{"a.txt"})
			got := soh599Lint(t, file, env, BriefLintOptions{})
			if soh599Warns(got.Warnings, soh599OracleWarning) != tc.want {
				t.Fatalf("Warnings = %#v, want Oracle warning=%v", got.Warnings, tc.want)
			}
		})
	}
}
