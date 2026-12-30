package cli

// SOH-1017 Stop hook: an unread report without its role's final form gets
// its own sentence naming `soho wait`; a report a settle already read
// silences the hook; the others keep the no-live-wake sentence.

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/djalmajr/soho/internal/platform"
	"github.com/djalmajr/soho/internal/testutil/fakecli"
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

// The scratch report is gone and its protected mirror is the present report:
// the hook reads it with no call to the transport besides the ones it always
// makes, so a Core that fails later cannot silence it.
func TestReadReportHookStopMirrorAddsNoTransportCall(t *testing.T) {
	calls := func(mirrored bool) (int, string) {
		f := newStopHookFixture(t, "a")
		setStopHookRoles(t, f, map[string]string{"a": "implementer"})
		body := []byte("# Relatorio\n\n## Arquivos alterados\n\n- x\n")
		mirror := filepath.Join(f.sd, "reports", "a-20261230T062915.md")
		if err := os.MkdirAll(filepath.Dir(mirror), 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(mirror, body, 0o600); err != nil {
			t.Fatal(err)
		}
		pointer := mirror
		if mirrored {
			pointer = filepath.Join(t.TempDir(), "soho", filepath.Base(f.sd), "reports", filepath.Base(mirror))
		}
		if err := os.WriteFile(filepath.Join(f.sd, "last-report-a"), []byte(pointer+"\n"), 0o600); err != nil {
			t.Fatal(err)
		}
		code, out, stderr := f.run(t, stopHookInput)
		if code != 0 || stderr != "" {
			t.Fatalf("code=%d stderr=%q", code, stderr)
		}
		raw, err := os.ReadFile(filepath.Join(f.bin, "hc.json"))
		if err != nil {
			t.Fatal(err)
		}
		var document struct {
			Log string `json:"log"`
		}
		if err := json.Unmarshal(raw, &document); err != nil {
			t.Fatal(err)
		}
		made, err := fakecli.ReadCalls(document.Log)
		if err != nil {
			t.Fatal(err)
		}
		return len(made), out
	}
	plain, _ := calls(false)
	mirrored, out := calls(true)
	if plain == 0 || mirrored != plain {
		t.Errorf("transport calls = %d with the mirror, %d without it", mirrored, plain)
	}
	if !strings.Contains(out, "a left a report without the final form of the role") {
		t.Errorf("out=%q, want the sentence of the final form", out)
	}
}
