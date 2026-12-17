package wait

// SOH-783 item 2: a citation that is not a file at the worktree root is
// tried against the resolution bases — the brief's Owned files (the
// caller's variadic bases) and the report's own Files changed paths —
// before the "not a file in the worktree" warning stands.

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// soh783Tree writes the fixture worktree of the given slash-separated
// files and returns its root.
func soh783Tree(t *testing.T, files map[string]string) string {
	t.Helper()
	root := t.TempDir()
	for rel, content := range files {
		path := filepath.Join(root, filepath.FromSlash(rel))
		if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, []byte(content), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	return root
}

// soh783Lines renders n one-word lines ending in a newline.
func soh783Lines(n int) string {
	lines := make([]string, n)
	for i := range lines {
		lines[i] = "line"
	}
	return strings.Join(lines, "\n") + "\n"
}

// TestSoh783CitationOwnedBaseResolves: a report citing `tests/foo.ts:12`
// with the brief's Owned `packages/ui/tests/foo.ts` does not warn (the
// caller hands the Owned files in as bases); a citation that resolves
// nowhere still warns; a hostile `..` Owned base is dropped, so it
// neither rescues the nowhere citation nor opens anything outside the
// root.
func TestSoh783CitationOwnedBaseResolves(t *testing.T) {
	root := soh783Tree(t, map[string]string{
		"packages/ui/tests/foo.ts": soh783Lines(20),
	})
	got := CitationWarnings("worker", "# Report\n\n- subpackage-relative `tests/foo.ts:12`.\n", root, "packages/ui/tests/foo.ts")
	if len(got) != 0 {
		t.Fatalf("warnings = %v, want none: the citation resolves under the Owned file's directory chain", got)
	}
	nowhere := "# Report\n\n- nowhere `nope/nothere.ts:1`.\n"
	got = CitationWarnings("worker", nowhere, root, "packages/ui/tests/foo.ts")
	if len(got) != 1 || !strings.Contains(got[0].Message, "`nope/nothere.ts:1`") {
		t.Fatalf("warnings = %v, want exactly the nowhere citation", got)
	}
	// A hostile `..` Owned base is dropped: the nowhere citation still
	// warns, and no lookup can leave the worktree root.
	got = CitationWarnings("worker", nowhere, root, "../../outside/base.ts")
	if len(got) != 1 || !strings.Contains(got[0].Message, "`nope/nothere.ts:1`") {
		t.Fatalf("warnings = %v, want the nowhere citation to stand against a hostile base", got)
	}
}

// TestSoh783CitationFilesChangedBase: the report's own Files changed
// section is a resolution base without the caller supplying anything (the
// settle path hands CitationWarnings the report text alone): a citation
// relative to a changed file's directory chain — including a grandparent,
// the ancestor case — resolves, and a citation that resolves nowhere
// still warns.
func TestSoh783CitationFilesChangedBase(t *testing.T) {
	root := soh783Tree(t, map[string]string{
		"packages/ui/tests/foo.ts": soh783Lines(20),
		"packages/ui/other.go":     "package ui\n",
	})
	text := "# Report\n\n" +
		"- subpackage-relative `tests/foo.ts:12`.\n" +
		"- grandparent-relative `ui/other.go:1`.\n" +
		"- nowhere `nope/nothere.ts:1`.\n" +
		"## Files changed\n\n" +
		"- `packages/ui/tests/foo.ts:1` — the edited module.\n"
	got := CitationWarnings("worker", text, root)
	if len(got) != 1 || !strings.Contains(got[0].Message, "`nope/nothere.ts:1`") {
		t.Fatalf("warnings = %v, want exactly the nowhere citation", got)
	}
}

// TestSoh783CitationFilesChangedFenced: a Files changed path inside a
// fenced block is structure, not a base, so the subpackage-relative
// claim warns.
func TestSoh783CitationFilesChangedFenced(t *testing.T) {
	root := soh783Tree(t, map[string]string{"packages/ui/tests/foo.ts": soh783Lines(20)})
	text := "# Report\n\n" +
		"- claim `tests/foo.ts:12`.\n" +
		"## Files changed\n\n" +
		"```\n- `packages/ui/tests/foo.ts`\n```\n"
	got := CitationWarnings("worker", text, root)
	if len(got) != 1 || !strings.Contains(got[0].Message, "`tests/foo.ts:12`") {
		t.Fatalf("warnings = %v, want the fenced Files changed path to earn no base", got)
	}
}

// TestSoh783CitationHostileFilesChangedBasesWarn: an escaping and an
// absolute Files changed path are dropped as bases — the warning stands
// and no lookup can leave the worktree root.
func TestSoh783CitationHostileFilesChangedBasesWarn(t *testing.T) {
	root := soh783Tree(t, map[string]string{"packages/ui/tests/foo.ts": soh783Lines(20)})
	text := "# Report\n\n" +
		"- claim `tests/foo.ts:12`.\n" +
		"## Files changed\n\n" +
		"- `../outside/foo.ts`\n- `/etc/hosts`\n"
	got := CitationWarnings("worker", text, root)
	if len(got) != 1 || !strings.Contains(got[0].Message, "`tests/foo.ts:12`") {
		t.Fatalf("warnings = %v, want the claim to stand against hostile bases", got)
	}
}
