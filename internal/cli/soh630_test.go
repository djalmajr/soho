package cli

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/djalmajr/soho/internal/testutil/fakecli"
)

// soh630AppendPeerRow adds a roster row for another worker in the given
// directory to the fixture's agents.tsv, in call (roster) order.
func soh630AppendPeerRow(t *testing.T, of opencodeReleaseFixture, name, wdir string) {
	t.Helper()
	roster := filepath.Join(of.f.state, "agents.tsv")
	rows, err := os.ReadFile(roster)
	if err != nil {
		t.Fatal(err)
	}
	row := strings.Join([]string{name, "p-" + name, "opencode", "implementer", "opencode", "1", wdir, of.started, "claude", "full", "implementer", "build"}, "\t")
	if err := os.WriteFile(roster, append(rows, row+"\n"...), 0o600); err != nil {
		t.Fatal(err)
	}
}

func soh630InstallAmbiguousFake(t *testing.T, of *opencodeReleaseFixture) {
	t.Helper()
	now := time.Now()
	of.installOpenCodeFake(t, []fakecli.Rule{{
		Argv: []string{"session", "list", "--format", "json", "--max-count", "10000"},
		Stdout: sessionListStdout(t,
			[3]any{"ses_a", of.f.cwd, now.Add(-4 * time.Minute).UnixMilli()},
			[3]any{"ses_b", of.f.cwd, now.Add(-3 * time.Minute).UnixMilli()},
		),
	}})
}

// TestSoh630ReleaseAmbiguousWarningNamesDirectoryCohorts is E1: two other
// live roster workers share the released worker's directory (one spelled
// with a trailing slash, one through a symlink alias, so the comparison
// has to be canonical), a third works elsewhere; the ambiguous-fallback
// warning names the cohorts in roster order and deletes nothing.
func TestSoh630ReleaseAmbiguousWarningNamesDirectoryCohorts(t *testing.T) {
	of := newOpenCodeReleaseFixture(t, true)
	before := readTabsBytes(t, of.tabsPath)

	aliasDir := filepath.Join(t.TempDir(), "alias")
	if err := os.Symlink(of.f.cwd, aliasDir); err != nil {
		t.Skipf("symlink alias unavailable: %v", err)
	}
	soh630AppendPeerRow(t, of, "peer-a", of.f.cwd+string(os.PathSeparator))
	soh630AppendPeerRow(t, of, "outsider", filepath.Join(of.f.cwd, "elsewhere"))
	soh630AppendPeerRow(t, of, "peer-b", aliasDir)

	soh630InstallAmbiguousFake(t, &of)
	r := of.f.run(t, "worker", "--close", "--keep-procs")
	if r.code != 0 {
		t.Fatalf("code=%d stdout=%q stderr=%q; the ambiguity must not fail the release", r.code, r.stdout, r.stderr)
	}
	want := "soho: warning: release: 2 sessions in " + of.f.cwd + " were created inside the worker's window of 'worker': none was deleted; opencode keeps the sessions and their tabs; also working in this directory: peer-a, peer-b\n"
	if r.stderr != want {
		t.Fatalf("stderr=%q want exactly %q", r.stderr, want)
	}
	if calls := of.calls(t); len(calls) != 1 {
		t.Fatalf("calls=%#v; want only the listing, no delete", calls)
	}
	if got := readTabsBytes(t, of.tabsPath); got != before {
		t.Fatalf("the tabs changed on an ambiguous pick: %s", got)
	}
}

// TestSoh630ReleaseAmbiguousWarningUnchangedForSingleWorker is E2: with
// no other worker in the directory the warning is byte-identical to the
// pre-SOH-630 text.
func TestSoh630ReleaseAmbiguousWarningUnchangedForSingleWorker(t *testing.T) {
	of := newOpenCodeReleaseFixture(t, true)
	before := readTabsBytes(t, of.tabsPath)

	soh630InstallAmbiguousFake(t, &of)
	r := of.f.run(t, "worker", "--close", "--keep-procs")
	if r.code != 0 {
		t.Fatalf("code=%d stdout=%q stderr=%q; the ambiguity must not fail the release", r.code, r.stdout, r.stderr)
	}
	want := "soho: warning: release: 2 sessions in " + of.f.cwd + " were created inside the worker's window of 'worker': none was deleted; opencode keeps the sessions and their tabs\n"
	if r.stderr != want {
		t.Fatalf("stderr=%q want exactly %q", r.stderr, want)
	}
	if calls := of.calls(t); len(calls) != 1 {
		t.Fatalf("calls=%#v; want only the listing, no delete", calls)
	}
	if got := readTabsBytes(t, of.tabsPath); got != before {
		t.Fatalf("the tabs changed on an ambiguous pick: %s", got)
	}
}

// TestSoh630ReleaseDirectoryCohortsLastRowWins pins the roster reading
// the suffix uses: the last row for a name is that worker's live row, the
// released worker never names itself, and an empty directory matches
// nobody.
func TestSoh630ReleaseDirectoryCohortsLastRowWins(t *testing.T) {
	sd := t.TempDir()
	work := filepath.Join(sd, "work")
	if err := os.MkdirAll(work, 0o700); err != nil {
		t.Fatal(err)
	}
	row := func(name, wdir string) string {
		return strings.Join([]string{name, "p-" + name, "opencode", "implementer", "opencode", "1", wdir, "now", "claude", "full", "implementer", "build"}, "\t")
	}
	rows := []string{
		"# header",
		row("worker", work),
		row("peer-a", work),
		row("peer-a", filepath.Join(sd, "moved")),
		row("peer-b", work+string(os.PathSeparator)),
		row("nodir", ""),
	}
	if err := os.WriteFile(filepath.Join(sd, "agents.tsv"), []byte(strings.Join(rows, "\n")+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	got := releaseDirectoryCohorts(sd, "worker", work)
	if len(got) != 1 || got[0] != "peer-b" {
		t.Fatalf("cohorts=%v want exactly [peer-b]", got)
	}
	if suffix := releaseDirectoryCohortSuffix(sd, "worker", filepath.Join(sd, "moved")); suffix != "; also working in this directory: peer-a" {
		t.Fatalf("suffix=%q want peer-a for the moved-to directory", suffix)
	}
	if suffix := releaseDirectoryCohortSuffix(sd, "worker", ""); suffix != "" {
		t.Fatalf("suffix=%q want empty for an empty directory", suffix)
	}
}
