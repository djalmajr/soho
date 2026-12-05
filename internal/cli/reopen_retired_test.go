package cli

// A roster row of a retired kind cannot be reopened on its own: the reopen
// is refused before the release half, so the pane stays open, the roster
// row and every task marker keep their exact state, and the operator gets
// the actionable advice (reopen it onto an active kind with --kind). An
// explicit --kind that names a retired kind is refused outright.

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func reopenRetiredRow(t *testing.T, f *releaseFixture, kind string) {
	t.Helper()
	row := strings.Join([]string{"worker", "p-worker", kind, "implementer", "xai", "1", f.cwd, "now", "", "ask", "implementer", "build", "", "", "high"}, "\t")
	if err := os.WriteFile(filepath.Join(f.state, "agents.tsv"), []byte("# header\n"+row+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
}

func TestReopenRetiredRowRefusesBeforeRelease(t *testing.T) {
	for _, retired := range []string{"cursor", "gemini"} {
		t.Run(retired, func(t *testing.T) {
			f := newReopenFixture(t, "idle")
			reopenRetiredRow(t, f, retired)
			setReopenRules(t, f)
			rosterPath := filepath.Join(f.state, "agents.tsv")
			raw, err := os.ReadFile(rosterPath)
			if err != nil {
				t.Fatal(err)
			}
			run := f.reopen(t, "worker")
			if run.code != 2 || !strings.Contains(run.stderr, "worker kind '"+retired+"' is retired") || !strings.Contains(run.stderr, "nothing was closed") {
				t.Fatalf("exit=%d stderr=%q", run.code, run.stderr)
			}
			if !strings.Contains(run.stderr, "reopen it onto an active kind with --kind") {
				t.Fatalf("the refusal lacks the actionable advice: %q", run.stderr)
			}
			if len(run.calls) != 0 {
				t.Fatalf("the refusal touched the transport: %#v", run.calls)
			}
			if after, err := os.ReadFile(rosterPath); err != nil || string(after) != string(raw) {
				t.Fatalf("the refusal changed the roster: %q err=%v", after, err)
			}
			// The escape hatch: an explicit active --kind reopens the row.
			f2 := newReopenFixture(t, "idle")
			reopenRetiredRow(t, f2, retired)
			setReopenRules(t, f2)
			report := filepath.Join(f2.state, "reports", "worker.md")
			if err := os.MkdirAll(filepath.Dir(report), 0o700); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(report, []byte("# done\n"), 0o600); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(filepath.Join(f2.state, "last-report-worker"), []byte(report+"\n"), 0o600); err != nil {
				t.Fatal(err)
			}
			f2.env["SOHO_LAYOUT"] = "split"
			moved := f2.reopen(t, "worker", "--kind", "grok", "--force")
			if moved.code != 0 {
				t.Fatalf("cross-kind reopen exit=%d stdout=%q stderr=%q", moved.code, moved.stdout, moved.stderr)
			}
			if n := countArgvPrefix(moved.calls, []string{"pane", "close"}); n == 0 {
				t.Fatalf("the cross-kind reopen never closed the retired pane: %#v", moved.calls)
			}
			if n := countArgvPrefix(moved.calls, []string{"agent", "start"}); n == 0 {
				t.Fatalf("the cross-kind reopen never started the replacement: %#v", moved.calls)
			}
		})
	}
}

func TestReopenRetiredKindFlagRefused(t *testing.T) {
	f := newReopenFixture(t, "idle")
	setReopenRules(t, f)
	for _, retired := range []string{"cursor", "gemini"} {
		run := f.reopen(t, "worker", "--kind", retired)
		if run.code != 2 || !strings.Contains(run.stderr, "reopen: worker kind '"+retired+"' is retired") {
			t.Fatalf("kind=%s exit=%d stderr=%q", retired, run.code, run.stderr)
		}
	}
	// Refused at flag parsing: the active grok row is still intact.
	if raw, err := os.ReadFile(filepath.Join(f.state, "agents.tsv")); err != nil || !strings.Contains(string(raw), "\tgrok\t") {
		t.Fatalf("the flag refusal changed the roster: %q err=%v", raw, err)
	}
}
