package gittree

import "testing"

// TestRemovedBehaviorGuard pins the fixed vocabulary of the removed-line
// detector: the real workflow regression and one case per supported source
// family, each with comment, near-name and unrelated-file controls.
func TestRemovedBehaviorGuard(t *testing.T) {
	tests := []struct {
		name string
		path string
		line string
		want guardCategory
	}{
		// The real regression shape: a removed workflow line that carried
		// the always() guard.
		{"workflow regression", ".github/workflows/e2e.yaml", "if: ${{ always() }}", guardAlways},
		{"workflow always without if", ".github/workflows/release.yml", "  if: always()", guardAlways},
		{"workflow list item", ".github/workflows/ci.yml", "    - if: ${{ always() }}", guardAlways},
		{"workflow yml extension", ".github/workflows/e2e.yml", "if: ${{ always() }}", guardAlways},
		{"workflow if only", ".github/workflows/ci.yml", "if: ${{ !cancelled() }}", guardWorkflowIf},
		{"workflow comment", ".github/workflows/e2e.yaml", "# if: ${{ always() }}", guardNone},
		{"workflow near-name always", ".github/workflows/e2e.yaml", "run: ${{ alwaysEnabled() }}", guardNone},
		{"workflow near-name keeps if", ".github/workflows/e2e.yaml", "if: ${{ alwaysEnabled() }}", guardWorkflowIf},
		{"workflow notalways", ".github/workflows/e2e.yaml", "run: notalways()", guardNone},
		{"workflow inline if text", ".github/workflows/ci.yml", "run: echo 'if: not a key'", guardNone},
		{"workflow unrelated directory", ".github/e2e.yaml", "if: ${{ always() }}", guardNone},
		{"workflow nested directory", ".github/workflows/nested/e2e.yaml", "if: ${{ always() }}", guardNone},
		{"workflow blank", ".github/workflows/e2e.yaml", "   ", guardNone},
		{"workflow non-condition name", ".github/workflows/ci.yml", "name: Show always()", guardNone},
		{"workflow non-condition run", ".github/workflows/ci.yml", "run: echo 'always()'", guardNone},
		{"workflow quoted always in if", ".github/workflows/ci.yml", "if: ${{ contains('always()', 'x') }}", guardWorkflowIf},
		{"workflow comment always in if", ".github/workflows/ci.yml", "if: success() # always()", guardWorkflowIf},
		{"workflow double-quoted always in if", ".github/workflows/ci.yml", `if: "always()"`, guardAlways},
		{"workflow double-quoted expression", ".github/workflows/ci.yml", `if: "${{ always() }}"`, guardAlways},
		{"workflow single-quoted expression", ".github/workflows/ci.yml", `if: '${{ always() }}'`, guardAlways},
		{"workflow single-quoted expression comment", ".github/workflows/ci.yml", `if: '${{ always() }}' # gate`, guardAlways},
		{"workflow quoted expression string", ".github/workflows/ci.yml", `if: "${{ contains('always()', 'x') }}"`, guardWorkflowIf},
		{"workflow single-quoted expression string", ".github/workflows/ci.yml", `if: '${{ contains(''always()'', ''x'') }}'`, guardWorkflowIf},
		{"workflow quoted near-name", ".github/workflows/ci.yml", `if: "${{ alwaysEnabled() }}"`, guardWorkflowIf},
		{"workflow quoted comment outside scalar", ".github/workflows/ci.yml", `if: "success()" # always()`, guardWorkflowIf},
		{"workflow escaped literal delimiters", ".github/workflows/ci.yml", `if: "${{ contains(\x27 always() \x27, \x27 x \x27) }}"`, guardWorkflowIf},
		{"workflow invalid tail after scalar", ".github/workflows/ci.yml", `if: "success()" always()`, guardWorkflowIf},
		{"workflow quoted non-condition run", ".github/workflows/ci.yml", `run: "${{ always() }}"`, guardNone},
		{"workflow escaped quote in if", ".github/workflows/ci.yml", "if: contains('it''s always()', 'x')", guardWorkflowIf},
		{"workflow unterminated quote", ".github/workflows/ci.yml", "if: contains('always()", guardWorkflowIf},
		{"workflow unterminated double-quoted scalar", ".github/workflows/ci.yml", `if: "${{ always() }}`, guardWorkflowIf},
		{"workflow unterminated single-quoted scalar", ".github/workflows/ci.yml", `if: '${{ always() }}`, guardWorkflowIf},
		{"workflow compound condition", ".github/workflows/ci.yml", "if: always() && runner.os == 'Windows'", guardAlways},
		{"workflow always before comment", ".github/workflows/ci.yml", "if: ${{ always() }} # always()", guardAlways},

		{"go if", "internal/x/file.go", "if err != nil {", guardGoIf},
		{"go if paren", "main.go", "if (ok) {", guardGoIf},
		{"go near-name", "main.go", "iface := newThing()", guardNone},
		{"go comment", "main.go", "// if err != nil {", guardNone},
		{"go plain", "main.go", "return nil", guardNone},
		{"go unrelated extension", "notes.md", "if err != nil {", guardNone},

		{"js if", "web/app.js", "if (ready) {", guardJSIf},
		{"js if without space", "web/app.js", "if(ready){", guardJSIf},
		{"js expect", "web/app.test.js", "expect(value).toBe(1);", guardJSExpect},
		{"js assert", "web/app.test.js", "assert(value);", guardJSAssert},
		{"js assert member", "web/app.test.js", "assert.equal(a, b);", guardJSAssertMember},
		{"js assert member chain", "web/app.test.ts", "assert.deep.equal(a, b);", guardJSAssertMember},
		{"js tsx supported", "web/view.tsx", "expect(value).toBeTruthy();", guardJSExpect},
		{"js mjs supported", "web/run.mjs", "assert.ok(value);", guardJSAssertMember},
		{"js near-name expect", "web/app.test.js", "expected(value);", guardNone},
		{"js near-name assert", "web/app.test.js", "assertive(value);", guardNone},
		{"js iffy", "web/app.js", "iffy(ready);", guardNone},
		{"js gift", "web/app.js", "gift(value);", guardNone},
		{"js comment", "web/app.test.js", "// expect(value);", guardNone},
		{"js mid-line call", "web/app.test.js", "const v = expect(value);", guardNone},
		{"js unrelated extension", "web/data.json", "if (ready) {", guardNone},

		{"sql where", "db/schema.sql", "WHERE id = 1", guardSQLWhere},
		{"sql where lowercase indented", "db/schema.sql", "  where id = 1", guardSQLWhere},
		{"sql near-name", "db/schema.sql", "WHEREAS id = 1", guardNone},
		{"sql comment", "db/schema.sql", "-- WHERE id = 1", guardNone},
		{"sql no where", "db/schema.sql", "SELECT * FROM t", guardNone},
		{"sql inline where", "db/schema.sql", "SELECT * FROM t WHERE id = 1", guardNone},
		{"sql unrelated extension", "db/notes.txt", "WHERE id = 1", guardNone},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := removedBehaviorGuard(tt.path, tt.line); got != tt.want {
				t.Fatalf("removedBehaviorGuard(%q, %q) = %q, want %q", tt.path, tt.line, got, tt.want)
			}
		})
	}
}
