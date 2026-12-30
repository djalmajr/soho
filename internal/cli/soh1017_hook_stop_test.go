package cli

// SOH-1017 Stop hook: an unread report without its role's final form gets
// its own sentence naming `soho wait`; a report a settle already read
// silences the hook; the others keep the no-live-wake sentence.

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/djalmajr/soho/internal/platform"
	waitpkg "github.com/djalmajr/soho/internal/wait"
)

func setStopHookRoles(t *testing.T, f *stopHookFixture, roles map[string]string) {
	t.Helper()
	var rows []string
	for _, agent := range []string{"a", "b"} {
		if role, ok := roles[agent]; ok {
			rows = append(rows, agent+"\tp0a\tclaude\t"+role+"\n")
		}
	}
	if len(rows) == 0 {
		return
	}
	if err := os.WriteFile(filepath.Join(f.sd, "agents.tsv"), []byte(joinRows(rows)), 0o600); err != nil {
		t.Fatal(err)
	}
}

func joinRows(rows []string) string {
	out := ""
	for _, row := range rows {
		out += row
	}
	return out
}

func TestReadReportHookStopNoFinalFormSentence(t *testing.T) {
	f := newStopHookFixture(t, "a")
	setStopHookRoles(t, f, map[string]string{"a": "implementer"})
	f.report(t, "a", "a.md", "# Report\n\nWorking.\n")
	code, out, stderr := f.run(t, stopHookInput)
	want := stopHookBlock("soho: a left a report without the final form of the role; read it with: soho wait a")
	if code != 0 || out != want || stderr != "" {
		t.Fatalf("code=%d stdout=%q stderr=%q, want %q", code, out, stderr, want)
	}
}

func TestReadReportHookStopMixedNoFinalFormAndNoWake(t *testing.T) {
	f := newStopHookFixture(t, "b", "a")
	setStopHookRoles(t, f, map[string]string{"b": "norole", "a": "implementer"})
	f.report(t, "b", "b.md", "working b")
	f.report(t, "a", "a.md", "# Report\n\nWorking.\n")
	code, out, stderr := f.run(t, stopHookInput)
	want := stopHookBlock("soho: b is working with no live wake; arm one before ending the turn: soho wait b --wake --any soho: a left a report without the final form of the role; read it with: soho wait a")
	if code != 0 || out != want || stderr != "" {
		t.Fatalf("code=%d stdout=%q stderr=%q, want %q", code, out, stderr, want)
	}
}

func TestReadReportHookStopSilentForReadReport(t *testing.T) {
	f := newStopHookFixture(t, "a")
	setStopHookRoles(t, f, map[string]string{"a": "implementer"})
	report := f.report(t, "a", "a.md", "# Relatório\n\n## Arquivos alterados\n\n- x\n")
	if err := os.MkdirAll(filepath.Join(f.sd, "wait"), 0o700); err != nil {
		t.Fatal(err)
	}
	id, ok := waitpkg.ReportIdentity(f.sd, "a", report)
	if !ok {
		t.Fatal("ReportIdentity failed")
	}
	if err := platform.AtomicWrite(filepath.Join(f.sd, "wait", "a.report-read"), report+"\t"+id+"\n"); err != nil {
		t.Fatal(err)
	}
	f.assertSilent(t, stopHookInput)
}

func TestReadReportHookStopNoFinalFormSecondRunSilent(t *testing.T) {
	f := newStopHookFixture(t, "a")
	setStopHookRoles(t, f, map[string]string{"a": "implementer"})
	f.report(t, "a", "a.md", "# Report\n\nWorking.\n")
	if _, out, _ := f.run(t, stopHookInput); out == "" {
		t.Fatal("first run silent, want the no-final-form block")
	}
	f.assertSilent(t, stopHookInput)
}
