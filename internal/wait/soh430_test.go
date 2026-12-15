package wait

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/djalmajr/soho/internal/core"
)

// soh430Registry writes a copies.tsv in sd with one copy owned by owner
// and returns the copy path.
func soh430Registry(t *testing.T, sd, owner string) string {
	t.Helper()
	copyDir := filepath.Join(sd, "copyA")
	if err := os.MkdirAll(filepath.Join(copyDir, "logs"), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(copyDir, "logs", "run.log"), []byte("log\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	rows := []core.CopyRow{{Path: copyDir, Owner: owner, Pane: "p1", Created: "2026-01-01T00:00:00Z", Source: "-", Origin: "mutation-copy"}}
	if err := core.WriteCopies(sd, rows); err != nil {
		t.Fatal(err)
	}
	return copyDir
}

// TestSoh430OwnCopyCitationWarnsOnce: a report citing paths inside its
// own registered copy earns exactly one warning naming the first cited
// path (without its :line) and saying the copy is removed at release
// (E3).
func TestSoh430OwnCopyCitationWarnsOnce(t *testing.T) {
	sd := t.TempDir()
	copyDir := soh430Registry(t, sd, "worker")
	first := filepath.Join(copyDir, "logs", "run.log")
	text := "- first `" + first + ":12` and again `" + first + "`\n" +
		"- second `" + filepath.Join(copyDir, "logs", "other.log") + "`\n"
	got := SettledCopyEvidenceWarnings("worker", text, sd)
	if len(got) != 1 {
		t.Fatalf("warnings = %v, want exactly one per report", got)
	}
	if got[0].Kind != WarningCopyEvidence {
		t.Fatalf("kind = %q, want %q", got[0].Kind, WarningCopyEvidence)
	}
	for _, want := range []string{first, "removed at release", "beside the report"} {
		if !strings.Contains(got[0].Message, want) {
			t.Fatalf("warning %q lacks %q", got[0].Message, want)
		}
	}
	if strings.Contains(got[0].Message, "other.log") {
		t.Fatalf("warning %q names a second cited path; want the first only", got[0].Message)
	}
}

// TestSoh430OtherCopyAndNoCopyStaySilent (E3 control): a path in another
// agent's copy, in an ownerless copy, in a sibling directory sharing the
// copy's prefix, or with no registry at all warns nothing.
func TestSoh430OtherCopyAndNoCopyStaySilent(t *testing.T) {
	sd := t.TempDir()
	copyDir := soh430Registry(t, sd, "other-worker")
	cited := filepath.Join(copyDir, "logs", "run.log")
	text := "- cited `" + cited + "`\n"
	if got := SettledCopyEvidenceWarnings("worker", text, sd); len(got) != 0 {
		t.Fatalf("another agent's copy warned: %v", got)
	}
	rows := []core.CopyRow{{Path: copyDir, Owner: "-", Pane: "p1", Created: "c", Source: "-", Origin: "mutation-copy"}}
	if got := CopyEvidenceWarnings("worker", text, rows); len(got) != 0 {
		t.Fatalf("ownerless copy warned: %v", got)
	}
	if got := SettledCopyEvidenceWarnings("worker", text, t.TempDir()); len(got) != 0 {
		t.Fatalf("no registry warned: %v", got)
	}
	sibling := copyDir + "-evil"
	rows = []core.CopyRow{{Path: copyDir, Owner: "worker", Pane: "p1", Created: "c", Source: "-", Origin: "mutation-copy"}}
	siblingText := "- cited `" + filepath.Join(sibling, "logs", "run.log") + "`\n"
	if got := CopyEvidenceWarnings("worker", siblingText, rows); len(got) != 0 {
		t.Fatalf("prefix-sibling path warned: %v", got)
	}
}

// TestSoh430DotDotEscapeAndSymlinkedRegistry: a cited path whose `..`
// segments escape the copy never warns, and a symlinked copies.tsv is
// never followed (the settled read abstains) (E3, hostile).
func TestSoh430DotDotEscapeAndSymlinkedRegistry(t *testing.T) {
	sd := t.TempDir()
	copyDir := soh430Registry(t, sd, "worker")
	rows := []core.CopyRow{{Path: copyDir, Owner: "worker", Pane: "p1", Created: "c", Source: "-", Origin: "mutation-copy"}}
	for _, cited := range []string{
		filepath.Join(copyDir, "..", "outside.log"),
		copyDir + "/logs/../../outside.log",
	} {
		text := "- cited `" + cited + "`\n"
		if got := CopyEvidenceWarnings("worker", text, rows); len(got) != 0 {
			t.Fatalf("escaping citation %q warned: %v", cited, got)
		}
	}

	// A symlinked registry: the bounded reader refuses it and settle
	// abstains, reading nothing through the link.
	realDir := t.TempDir()
	realCopy := soh430Registry(t, realDir, "worker")
	linkDir := t.TempDir()
	if err := os.Symlink(filepath.Join(realDir, "copies.tsv"), filepath.Join(linkDir, "copies.tsv")); err != nil {
		t.Skipf("symlink unavailable: %v", err)
	}
	text := "- cited `" + filepath.Join(realCopy, "logs", "run.log") + "`\n"
	if got := SettledCopyEvidenceWarnings("worker", text, linkDir); len(got) != 0 {
		t.Fatalf("symlinked copies.tsv warned (it must never be followed): %v", got)
	}
}
