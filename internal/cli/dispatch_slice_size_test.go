package cli

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/djalmajr/soho/internal/testutil/fakecli"
)

// SOH-585 review F1: an amendment keeps the original brief's scope and is
// never measured, so nine Owned paths pass as eight do.
func TestDispatchAmendmentIsNotMeasuredForSliceSize(t *testing.T) {
	for _, n := range []int{8, 9} {
		t.Run(fmt.Sprint(n), func(t *testing.T) {
			f := newDispatchArrivalFixture(t, "idle", 1, 2, "", "0")
			reopenDispatchWrite(t, f.brief, "# Goal\nImplement.\n# Owned files\n- `src/`\n")
			firstDispatch(t, f)
			f.env["SOHO_BRIEF_LINT"] = "warn"
			var b strings.Builder
			b.WriteString("# Owned files\n")
			for i := 0; i < n; i++ {
				fmt.Fprintf(&b, "- `src/file%d.go`\n", i)
			}
			input := filepath.Join(t.TempDir(), "amend.md")
			reopenDispatchWrite(t, input, b.String())
			code, _, msg := f.run(t, "worker", input, "--amend", "--no-wait")
			if code != 0 {
				t.Fatalf("amendment with %d paths refused: exit %d: %s", n, code, msg)
			}
		})
	}
}

// SOH-585 review F2: a redispatch whose brief the slice size now refuses
// is refused before the release half closes the worker.
func TestReopenRedispatchRefusesOversizedBriefBeforeClosing(t *testing.T) {
	f := newReopenFixture(t, "idle")
	reopenRecordBrief(t, f)
	var b strings.Builder
	b.WriteString("# Role: implementer\n\nrole body\n\n# Brief\n\n# Goal\n\nDo it\n\n# Owned files\n")
	for i := 0; i < 9; i++ {
		fmt.Fprintf(&b, "- `src/f%d.go`\n", i)
	}
	b.WriteString("\n# Report contract\n\nwrite the report\n")
	p := filepath.Join(f.state, "briefs", "worker-20261119T200000.md")
	if err := os.WriteFile(p, []byte(b.String()), 0o600); err != nil {
		t.Fatal(err)
	}
	setReopenRulesWith(t, f, []fakecli.Rule{{Argv: []string{"agent", "prompt", "worker"}, ArgvPrefix: true, Stdout: `{"result":{"submitted":true}}`}})
	f.env["SOHO_LAYOUT"] = "split"
	f.env["SOHO_PROMPT_CHECK_SECONDS"] = "0"
	f.env["SOHO_BRIEF_LINT"] = "warn"
	run := f.reopen(t, "worker", "--redispatch")
	for _, c := range run.calls {
		if len(c.Argv) >= 2 && ((c.Argv[0] == "pane" && c.Argv[1] == "close") || (c.Argv[0] == "agent" && c.Argv[1] == "start")) {
			t.Fatalf("reopen touched the worker before refusing: %v", c.Argv)
		}
	}
	if run.code != 2 || !strings.Contains(run.stderr, "over the slice size limits") || !strings.Contains(run.stderr, "nothing was closed") {
		t.Fatalf("exit=%d stderr=%s", run.code, run.stderr)
	}
}

// SOH-585 review 2 F1: the reopen preflight resolves Owned paths against the
// same tree the lint uses, so a stale declared Worktree falls through to the
// worker's directory and nine root files there are refused before closing.
func TestReopenPreflightUsesTheLintTreeForAStaleWorktree(t *testing.T) {
	f := newReopenFixture(t, "idle")
	reopenRecordBrief(t, f)
	var b strings.Builder
	b.WriteString("# Role: implementer\n\nrole body\n\n# Brief\n\n# Goal\n\nDo it\n\nWorktree: " + filepath.Join(f.cwd, "missing") + "\n\n# Owned files\n")
	for i := 0; i < 9; i++ {
		name := fmt.Sprintf("rootfile%d", i)
		if err := os.WriteFile(filepath.Join(f.cwd, name), []byte("x"), 0o600); err != nil {
			t.Fatal(err)
		}
		// SOH-593/F1: the item must open with the path; a prose-opened item
		// ("- update `x`") names no path in any reader, lint included.
		fmt.Fprintf(&b, "- `%s`\n", name)
	}
	b.WriteString("\n# Report contract\n\nwrite the report\n")
	p := filepath.Join(f.state, "briefs", "worker-20261119T200000.md")
	if err := os.WriteFile(p, []byte(b.String()), 0o600); err != nil {
		t.Fatal(err)
	}
	setReopenRulesWith(t, f, []fakecli.Rule{{Argv: []string{"agent", "prompt", "worker"}, ArgvPrefix: true, Stdout: `{"result":{"submitted":true}}`}})
	f.env["SOHO_LAYOUT"] = "split"
	f.env["SOHO_PROMPT_CHECK_SECONDS"] = "0"
	f.env["SOHO_BRIEF_LINT"] = "warn"
	run := f.reopen(t, "worker", "--redispatch")
	for _, c := range run.calls {
		if len(c.Argv) >= 2 && ((c.Argv[0] == "pane" && c.Argv[1] == "close") || (c.Argv[0] == "agent" && c.Argv[1] == "start")) {
			t.Fatalf("reopen touched the worker before refusing: %v", c.Argv)
		}
	}
	if run.code != 2 || !strings.Contains(run.stderr, "9 paths") {
		t.Fatalf("exit=%d stderr=%s", run.code, run.stderr)
	}
}
