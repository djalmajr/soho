package kinds

// The per-assistant approvals table of skills/soho/references/kinds.md is
// rendered here from KindApprovalArgs, the mapping spawn uses, and compared to
// the file between its two markers: a mapping change that leaves the table
// behind fails this test. Retired worker kinds are the one exemption: their
// columns are inert (no consumer asks for their approval args any more), so a
// column that still lists a retired kind is skipped and the docs slice removes
// it; a column for any other kind is compared exactly.

import (
	"os"
	"path/filepath"
	"regexp"
	"runtime"
	"strings"
	"testing"

	"github.com/djalmajr/soho/internal/agentexec"
)

const (
	approvalsTableStart = "<!-- approvals-table:start (rendered from KindApprovalArgs by internal/kinds/approvals_table_test.go) -->"
	approvalsTableEnd   = "<!-- approvals-table:end -->"
)

var (
	approvalsTableKinds = []string{"claude", "codex", "grok", "agy", "pi", "opencode", "fx"}
	approvalsTableModes = []string{"ask", "edits", "auto", "full", "unsandboxed"}
	runsAsRE            = regexp.MustCompile(`runs as (\w+)`)
)

// approvalsCell renders one mapping result: the exact native flags, or
// "warning, runs as <mode>" / "warning, no flags" when the mapping warns.
func approvalsCell(kind, mode string) string {
	var warnings []string
	args, err := KindApprovalArgs(kind, mode, func(msg string) { warnings = append(warnings, msg) })
	if err != nil {
		return "refused: " + err.Error()
	}
	flags := "no flags"
	if len(args) > 0 {
		flags = "`" + strings.Join(args, " ") + "`"
	}
	if len(warnings) == 0 {
		return flags
	}
	lead := "warning, no flags"
	if m := runsAsRE.FindStringSubmatch(strings.Join(warnings, " ")); m != nil {
		lead = "warning, runs as " + m[1]
	}
	if len(args) == 0 {
		return lead
	}
	return lead + ": " + flags
}

// tableCells splits a table row on unescaped pipes: a cell whose text
// carries a literal pipe (the fx edits refusal names its modes with
// separators) is written with `\|` in the document and restored here.
func tableCells(line string) []string {
	protected := strings.ReplaceAll(strings.TrimSpace(line), `\|`, "\x00")
	cells := strings.Split(protected, "|")
	out := make([]string, 0, len(cells))
	for _, cell := range cells {
		cell = strings.ReplaceAll(cell, "\x00", "|")
		cells := strings.TrimSpace(cell)
		if cells == "" {
			continue
		}
		out = append(out, cells)
	}
	return out
}

func readKindsDoc(t *testing.T) string {
	t.Helper()
	_, file, _, ok := runtime.Caller(0)
	if !ok {
		t.Fatal("cannot locate the test source")
	}
	data, err := os.ReadFile(filepath.Join(filepath.Dir(file), "..", "..", "skills", "soho", "references", "kinds.md"))
	if err != nil {
		t.Fatal(err)
	}
	return string(data)
}

func TestKindsDocApprovalsTableMatchesTheMapping(t *testing.T) {
	doc := readKindsDoc(t)
	start := strings.Index(doc, approvalsTableStart)
	end := strings.Index(doc, approvalsTableEnd)
	if start < 0 || end < start {
		t.Fatalf("skills/soho/references/kinds.md must hold the approvals table between %q and %q", approvalsTableStart, approvalsTableEnd)
	}
	lines := strings.Split(strings.TrimSpace(doc[start+len(approvalsTableStart):end]), "\n")
	if len(lines) != 1+len(approvalsTableModes)+1 {
		t.Fatalf("approvals table has %d lines, want %d", len(lines), len(approvalsTableModes)+2)
	}
	header := tableCells(lines[0])
	kinds := make([]string, 0, len(header)-1)
	for _, cell := range header[1:] {
		kind := strings.Trim(cell, "` ")
		if agentexec.RetiredKind(kind) != "" {
			continue
		}
		kinds = append(kinds, kind)
	}
	if strings.Join(kinds, ",") != strings.Join(approvalsTableKinds, ",") {
		t.Fatalf("approvals table columns=%v, want the active mapping kinds %v", kinds, approvalsTableKinds)
	}
	for i, mode := range approvalsTableModes {
		cells := tableCells(lines[i+2])
		if len(cells) != len(header) {
			t.Fatalf("mode %q has %d cells, want %d", mode, len(cells), len(header))
		}
		for column, cell := range header[1:] {
			kind := strings.Trim(cell, "` ")
			if agentexec.RetiredKind(kind) != "" {
				continue
			}
			got := strings.TrimSpace(cells[column+1])
			if want := approvalsCell(kind, mode); got != want {
				t.Fatalf("the approvals table of kinds.md differs from the mapping at %s/%s:\nfile:    %s\nmapping: %s", mode, kind, got, want)
			}
		}
	}
}

// The line people were told wrongly: Codex `full` keeps the sandbox.
func TestKindsDocStatesCodexFullKeepsTheSandbox(t *testing.T) {
	const line = "For Codex, `full` keeps the `workspace-write` sandbox (`.git` read-only) and only `unsandboxed` uses `danger-full-access`."
	if !strings.Contains(readKindsDoc(t), line) {
		t.Fatalf("skills/soho/references/kinds.md must state: %s", line)
	}
	if cell := approvalsCell("codex", "full"); !strings.Contains(cell, "-s workspace-write") || strings.Contains(cell, "danger-full-access") {
		t.Fatalf("codex full maps to %s: the documented line no longer holds", cell)
	}
	if cell := approvalsCell("codex", "unsandboxed"); !strings.Contains(cell, "-s danger-full-access") {
		t.Fatalf("codex unsandboxed maps to %s: the documented line no longer holds", cell)
	}
	for _, mode := range []string{"ask", "edits", "auto", "full"} {
		if cell := approvalsCell("codex", mode); strings.Contains(cell, "danger-full-access") {
			t.Fatalf("codex %s maps to %s: only unsandboxed may use danger-full-access", mode, cell)
		}
	}
}
