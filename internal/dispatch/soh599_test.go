package dispatch

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// SOH-599: Changes: faults, Round trip: and Oracle: warnings. Every case
// runs BriefLintFindings on a brief file over a throwaway git repository.

const soh599RoundTripWarning = "writes state and has no 'Round trip: <writer> → <reader>' line: the check must run the real reader on what the real writer wrote"
const soh599OracleWarning = "asks for an equivalent result and has no 'Oracle: <what is compared>; out: <what is left out>' line"

// soh599Brief writes a section-complete brief: Type, Goal and Expected
// result as given, extra lines (scope lines, Round trip:, Oracle:) at
// column 0 after the Worktree line, and Owned as given.
func soh599Brief(t *testing.T, repo, typ, goal, expected string, extra, owned []string) string {
	t.Helper()
	var b strings.Builder
	fmt.Fprintf(&b, "Worktree: %s\nType: %s\n", repo, typ)
	for _, line := range extra {
		fmt.Fprintf(&b, "%s\n", line)
	}
	fmt.Fprintf(&b, "\n# Brief — SOH-599 fixture\n\n## Goal\n\n%s\n\n## Expected result\n\n%s\n\n## Owned files\n", goal, expected)
	for _, item := range owned {
		fmt.Fprintf(&b, "- %s\n", item)
	}
	b.WriteString("\n## Forbidden\n\nNo commit/push.\n\n## Report\n\nFixture report.\n")
	file := filepath.Join(t.TempDir(), "brief.md")
	if err := os.WriteFile(file, []byte(b.String()), 0600); err != nil {
		t.Fatal(err)
	}
	return file
}

func soh599Lint(t *testing.T, file string, env map[string]string, opts BriefLintOptions) BriefLintResult {
	t.Helper()
	got := BriefLintFindings(file, scopeLintCtx(), env, opts)
	return got
}

func soh599Warns(warnings []string, substr string) bool {
	for _, w := range warnings {
		if strings.Contains(w, substr) {
			return true
		}
	}
	return false
}

// TestSoh599ChangesFaultOutsideOwned is E1 and the KAS-358 card case (E6):
// the semantics of updatedAt changed, a consumer outside Owned files faults
// under Changes:, warn warns and strict refuses through the same fault list.
func TestSoh599ChangesFaultOutsideOwned(t *testing.T) {
	repo, env := scopeFixtureRepo(t, map[string]string{
		"internal/snap/snap.go":      "package snap\n\nvar updatedAt string\n",
		"internal/snap/snap_test.go": "package snap\n\nvar _ = updatedAt\n",
	})
	file := soh599Brief(t, repo, "backend", "Change the snapshot semantics.", "The new semantics hold.",
		[]string{"Changes: updatedAt"}, []string{"internal/snap/snap.go"})
	want := "Changes 'updatedAt' is used in 1 path(s) outside Owned files: internal/snap/snap_test.go"
	for _, mode := range []string{"warn", "strict"} {
		env["SOHO_BRIEF_LINT"] = mode
		got := soh599Lint(t, file, env, BriefLintOptions{})
		if !strings.Contains(got.MissingMessage, want) {
			t.Errorf("%s: MissingMessage = %q, want it to contain %q", mode, got.MissingMessage, want)
		}
		if strings.Contains(got.MissingMessage, "Removes 'updatedAt'") {
			t.Errorf("%s: fault must name Changes:, got %q", mode, got.MissingMessage)
		}
	}
	// E5: off silences the Changes fault too.
	env["SOHO_BRIEF_LINT"] = "off"
	if got := soh599Lint(t, file, env, BriefLintOptions{}); got.MissingMessage != "" {
		t.Errorf("off: MissingMessage = %q, want empty", got.MissingMessage)
	}
	// E1: the worker prompt lists the probe.
	got := scopeProbeRuleFor("Changes: updatedAt\n")
	if !strings.Contains(got, "git grep -n -F -e 'updatedAt'") {
		t.Errorf("probe = %q, want the updatedAt grep", got)
	}
}

// TestSoh599RefusesInvalidChangesInLint is E2 at the lint: a shell-syntax or
// space identifier is a malformed Changes fault and never probes.
func TestSoh599RefusesInvalidChangesInLint(t *testing.T) {
	repo, env := scopeFixtureRepo(t, map[string]string{"a.txt": "updatedAt here\n"})
	env["SOHO_BRIEF_LINT"] = "warn"
	file := soh599Brief(t, repo, "backend", "Change it.", "Done.",
		[]string{"Changes: updatedAt; rm -rf /"}, []string{"a.txt"})
	got := soh599Lint(t, file, env, BriefLintOptions{})
	if !strings.Contains(got.MissingMessage, "malformed Changes line") || !strings.Contains(got.MissingMessage, "Changes identifier") {
		t.Errorf("MissingMessage = %q, want a malformed Changes fault", got.MissingMessage)
	}
	if strings.Contains(got.MissingMessage, "is used in") {
		t.Errorf("MissingMessage = %q, a refused identifier must never probe", got.MissingMessage)
	}
	// Inherited Owned files: warns once, compares nothing (decision 1).
	file = soh599Brief(t, repo, "backend", "Change it.", "Done.",
		[]string{"Changes: updatedAt"}, []string{"inherit: previous brief"})
	got = soh599Lint(t, file, env, BriefLintOptions{})
	if !soh599Warns(got.Warnings, "Scope query not compared: Owned files inherits the previous brief") {
		t.Errorf("inherit: Warnings = %#v, want the not-compared warning", got.Warnings)
	}
	if strings.Contains(got.MissingMessage, "Changes 'updatedAt'") {
		t.Errorf("inherit: MissingMessage = %q, want no comparison", got.MissingMessage)
	}
}

// TestSoh599RoundTripWarning is E3 and the appliance #130→#143 card case
// (E6): a backend brief that writes state with no Round trip: line warns.
func TestSoh599RoundTripWarning(t *testing.T) {
	repo, env := scopeFixtureRepo(t, map[string]string{"a.txt": "x\n"})
	cases := []struct {
		name     string
		typ      string
		goal     string
		expected string
		extra    []string
		opts     BriefLintOptions
		want     bool
	}{
		{"backend writes state, no line", "backend", "The appliance writes its state file on boot.", "The state round-trips.", nil, BriefLintOptions{}, true},
		{"backend, write word in Expected result", "backend", "Boot.", "The writer saves the cache.", nil, BriefLintOptions{}, true},
		{"with a Round trip line", "backend", "The appliance writes its state file.", "Done.", []string{"Round trip: store.Open → store.Load"}, BriefLintOptions{}, false},
		{"with -> spelling", "backend", "The appliance writes its state file.", "Done.", []string{"Round trip: store.Open -> store.Load"}, BriefLintOptions{}, false},
		{"with n/a reason", "backend", "The appliance writes its state file.", "Done.", []string{"Round trip: n/a: no persisted state"}, BriefLintOptions{}, false},
		{"n/a without reason still warns", "backend", "The appliance writes its state file.", "Done.", []string{"Round trip: n/a:"}, BriefLintOptions{}, true},
		{"empty Round trip still warns", "backend", "The appliance writes its state file.", "Done.", []string{"Round trip:"}, BriefLintOptions{}, true},
		{"formatter does not match format", "backend", "Run the formatter over the input.", "Done.", nil, BriefLintOptions{}, false},
		{"internal cache store.go path is silent", "backend", "Touch internal/cache/store.go today.", "Done.", nil, BriefLintOptions{}, false},
		{"format.go path is silent", "backend", "Update format.go today.", "Done.", nil, BriefLintOptions{}, false},
		{"write_file identifier is silent", "backend", "Rename the write_file helper.", "Done.", nil, BriefLintOptions{}, false},
		{"_write identifier is silent", "backend", "Rename the _write helper.", "Done.", nil, BriefLintOptions{}, false},
		{"write-state hyphenated is silent", "backend", "Rename the write-state helper.", "Done.", nil, BriefLintOptions{}, false},
		{"persisted is silent", "backend", "Rename the persisted entry.", "Done.", nil, BriefLintOptions{}, false},
		{"savestate is silent", "backend", "Rename the savestate entry.", "Done.", nil, BriefLintOptions{}, false},
		{"inline code writes is silent", "backend", "The brief `writes state` on boot.", "Done.", nil, BriefLintOptions{}, false},
		{"writes before sentence period warns", "backend", "The appliance writes.", "Done.", nil, BriefLintOptions{}, true},
		{"indented Round trip does not silence", "backend", "The appliance writes its state file.", "Done.", []string{" Round trip: store.Open \u2192 store.Load"}, BriefLintOptions{}, true},
		{"list item Round trip does not silence", "backend", "The appliance writes its state file.", "Done.", []string{"- Round trip: store.Open \u2192 store.Load"}, BriefLintOptions{}, true},
		{"bare n/a does not silence", "backend", "The appliance writes its state file.", "Done.", []string{"Round trip: n/a"}, BriefLintOptions{}, true},
		{"n/a punctuation reason does not silence", "backend", "The appliance writes its state file.", "Done.", []string{"Round trip: n/a: !!!"}, BriefLintOptions{}, true},
		{"n/a digit reason silences", "backend", "The appliance writes its state file.", "Done.", []string{"Round trip: n/a: 0"}, BriefLintOptions{}, false},
		{"mechanical never warns", "mechanical", "The appliance writes its state file.", "Done.", nil, BriefLintOptions{}, false},
		{"read-only never warns", "backend", "The appliance writes its state file.", "Done.", nil, BriefLintOptions{ReadOnly: true}, false},
		{"no write word", "backend", "Rename the flag.", "Done.", nil, BriefLintOptions{}, false},
		{"word inside fenced code only", "backend", "Rename the flag.", "Done.\n\n```\nwrites the state file\n```", nil, BriefLintOptions{}, false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			for _, mode := range []string{"warn", "strict"} {
				env["SOHO_BRIEF_LINT"] = mode
				file := soh599Brief(t, repo, tc.typ, tc.goal, tc.expected, tc.extra, []string{"a.txt"})
				got := soh599Lint(t, file, env, tc.opts)
				if soh599Warns(got.Warnings, soh599RoundTripWarning) != tc.want {
					t.Errorf("%s: Warnings = %#v, want Round trip warning=%v", mode, got.Warnings, tc.want)
				}
				// E5: the warning never joins the refusal message.
				if strings.Contains(got.MissingMessage, "Round trip") {
					t.Errorf("%s: MissingMessage = %q, want no Round trip refusal", mode, got.MissingMessage)
				}
			}
		})
	}
	env["SOHO_BRIEF_LINT"] = "off"
	file := soh599Brief(t, repo, "backend", "The appliance writes its state file.", "Done.", nil, []string{"a.txt"})
	if got := soh599Lint(t, file, env, BriefLintOptions{}); soh599Warns(got.Warnings, soh599RoundTripWarning) {
		t.Errorf("off: Warnings = %#v, want silence", got.Warnings)
	}
}

// TestSoh599OracleWarning is E4 and the appliance #145 card case (E6): an
// equivalence claim with no Oracle: line warns; a bare "equivalent" /
// "equivalente" that claims nothing (a surviving mutant, an equivalent
// command, "N14 é equivalente") stays silent.
func TestSoh599OracleWarning(t *testing.T) {
	repo, env := scopeFixtureRepo(t, map[string]string{"a.txt": "x\n"})
	cases := []struct {
		name     string
		expected string
		extra    []string
		want     bool
	}{
		{"equivalent to the release response (#145), no Oracle", "The output is equivalent to the release response.", nil, true},
		{"equivalent behavior", "Equivalent behavior is preserved.", nil, true},
		{"equivalent behaviour", "Equivalent behaviour is preserved.", nil, true},
		{"equivalent result", "An equivalent result is produced.", nil, true},
		{"equivalent output", "Equivalent output is produced.", nil, true},
		{"behaves the same", "The appliance behaves the same on boot.", nil, true},
		{"same as before", "The output is the same as before.", nil, true},
		{"same behavior", "Same behavior as before.", nil, true},
		{"same behaviour", "Same behaviour as before.", nil, true},
		{"unchanged behavior", "Unchanged behavior on boot.", nil, true},
		{"equivalente a", "O resultado é equivalente a antes.", nil, true},
		{"equivalente ao", "O tempo de resposta fica EQUIVALENTE ao da versão anterior.", nil, true},
		{"equivalente à", "O comportamento é equivalente à versão anterior.", nil, true},
		{"equivalentes a", "Resultados equivalentes a antes foram mantidos.", nil, true},
		{"comportamento equivalente", "O comportamento equivalente foi mantido.", nil, true},
		{"resultado equivalente", "Resultado equivalente foi mantido.", nil, true},
		{"saída equivalente", "Saída equivalente foi mantida.", nil, true},
		{"igual a antes", "A saída é igual a antes.", nil, true},
		{"mesmo comportamento, no Oracle", "O comportamento é o mesmo comportamento de antes.", nil, true},
		{"with Oracle line", "Behavior is equivalent to before.", []string{"Oracle: status, body and headers; out: header order"}, false},
		{"with fora separator", "Behavior is equivalent to before.", []string{"Oracle: status e corpo; fora: ordem dos cabeçalhos"}, false},
		{"Oracle with empty compared part", "Behavior is equivalent to before.", []string{"Oracle: ; out: header order"}, true},
		{"claim inside fenced code only", "Done.\n\n```\nequivalent to before\n```", nil, false},
		{"equivalents is not the whole word", "The equivalents table is unchanged.", nil, false},
		{"equivalent_behavior identifier is silent", "The equivalent_behavior check is renamed.", nil, false},
		{"docs equivalent path is silent", "Update docs/equivalent today.", nil, false},
		{"equivalent tool does not match equivalent to", "The equivalent tool is renamed.", nil, false},
		{"inline code equivalent to is silent", "The brief `equivalent to before` check is renamed.", nil, false},
		{"indented Oracle does not silence", "Behavior is equivalent to before.", []string{" Oracle: status; out: header order"}, true},
		{"list item Oracle does not silence", "Behavior is equivalent to before.", []string{"- Oracle: status; out: header order"}, true},
		{"mutant killed, survived or equivalent is silent", "The mutant is killed, survived or equivalent.", nil, false},
		{"or equivalent command is silent", "Run the acceptance command or equivalent.", nil, false},
		{"N14 é equivalente is silent", "N14 é equivalente: não precisa de teste.", nil, false},
		{"no claim", "The flag is renamed.", nil, false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			for _, mode := range []string{"warn", "strict"} {
				env["SOHO_BRIEF_LINT"] = mode
				file := soh599Brief(t, repo, "backend", "Do the slice.", tc.expected, tc.extra, []string{"a.txt"})
				got := soh599Lint(t, file, env, BriefLintOptions{})
				if soh599Warns(got.Warnings, soh599OracleWarning) != tc.want {
					t.Errorf("%s: Warnings = %#v, want Oracle warning=%v", mode, got.Warnings, tc.want)
				}
				if strings.Contains(got.MissingMessage, "Oracle:") {
					t.Errorf("%s: MissingMessage = %q, want no Oracle refusal", mode, got.MissingMessage)
				}
			}
		})
	}
	env["SOHO_BRIEF_LINT"] = "off"
	file := soh599Brief(t, repo, "backend", "Do it.", "Behavior is equivalent to before.", nil, []string{"a.txt"})
	if got := soh599Lint(t, file, env, BriefLintOptions{}); soh599Warns(got.Warnings, soh599OracleWarning) {
		t.Errorf("off: Warnings = %#v, want silence", got.Warnings)
	}
}
