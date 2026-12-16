package cli

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/djalmajr/soho/internal/testutil/fakecli"
)

// soh556ReleaseFixture is the release copies sweep over the legacy
// (herdr CLI) transport: one roster worker (pane p-worker) and the
// given machine-wide `pane list` rule.
func soh556ReleaseFixture(t *testing.T, machineRule fakecli.Rule) (*copiesFixture, string) {
	t.Helper()
	f := newCopiesFixture(t, []fakecli.Rule{
		{Argv: []string{"pane", "list", "--workspace", "ws"}, Stdout: `{"result":{"panes":[]}}`},
		machineRule,
	})
	f.writeRoster(t, copiesRosterRow("worker", "p-worker"))
	addReleaseReport(t, filepath.Join(f.state, "ws"), "worker", false)
	f.writeCopies(t, nil)
	project, err := gitCommonDirResolved(f.cwd, f.env)
	if err != nil {
		t.Fatal(err)
	}
	return f, project
}

// SOH-556: on the legacy transport a failing machine-wide pane listing
// proves nothing about an old-marker copy's terminal, so the release
// sweep keeps the copy; a successful listing that lacks the terminal
// still removes it.
func TestSoh556ReleaseSweepKeepsCopyOnLegacyListingFailure(t *testing.T) {
	t.Run("a failing listing keeps the old-marker copy", func(t *testing.T) {
		f, project := soh556ReleaseFixture(t, fakecli.Rule{
			Argv: []string{"pane", "list"}, Code: 1, Stderr: "boom\n",
		})
		dir := mkMarkedCopy(t, f.tmp, "soho-mutation-mine", attributionMarker(project, f.cwd, "worker", "p-worker"))
		code, out, stderr := f.run(t, f.env, "release", "worker", "--keep-procs")
		if code != 0 {
			t.Fatalf("code=%d out=%q stderr=%q", code, out, stderr)
		}
		if strings.Contains(out, "removed copy "+dir) {
			t.Fatalf("the sweep removed the copy on a failed listing: %q", out)
		}
		if _, err := os.Stat(dir); err != nil {
			t.Fatalf("the copy vanished on a failed listing: %v", err)
		}
		if _, err := os.Stat(dir + ".soho-origin"); err != nil {
			t.Fatalf("the marker vanished on a failed listing: %v", err)
		}
	})
	t.Run("a successful listing without the terminal removes the copy", func(t *testing.T) {
		f, project := soh556ReleaseFixture(t, fakecli.Rule{
			Argv: []string{"pane", "list"}, Stdout: `{"result":{"panes":[]}}`,
		})
		dir := mkMarkedCopy(t, f.tmp, "soho-mutation-mine", attributionMarker(project, f.cwd, "worker", "p-worker"))
		code, out, stderr := f.run(t, f.env, "release", "worker", "--keep-procs")
		if code != 0 {
			t.Fatalf("code=%d out=%q stderr=%q", code, out, stderr)
		}
		if !strings.Contains(out, "removed copy "+dir+"\n") {
			t.Fatalf("out=%q; want the old-marker copy removed", out)
		}
		if _, err := os.Lstat(dir); !os.IsNotExist(err) {
			t.Fatalf("the copy survived a successful listing without its terminal: %v", err)
		}
		if _, err := os.Lstat(dir + ".soho-origin"); !os.IsNotExist(err) {
			t.Fatalf("the marker survived: %v", err)
		}
	})
}
