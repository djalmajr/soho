package cli

// SOH-802: release --close on an orphan — a released-panes row whose agent
// is no longer in the roster — prints the same open-findings warning as the
// roster path before it closes the terminal (releaseOrphan calls
// releaseOpenFindingsWarning right after it resolves the state dir). The
// warning never refuses and never changes the exit code: the release still
// exits 0, closes the terminal and prints its usual line. The fixture is
// the SOH-752 hc orphan shape (fake hc on PATH, one released-panes row, a
// live terminal parented by the caller) plus the dispatch sidecars and round
// reports the ledger reads through the SOH-562e helpers.

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/djalmajr/soho/internal/core"
	"github.com/djalmajr/soho/internal/platform"
	"github.com/djalmajr/soho/internal/testutil/fakecli"
)

func TestSoh802OrphanCloseWarnsOpenFindings(t *testing.T) {
	root := t.TempDir()
	if resolved, err := filepath.EvalSymlinks(root); err == nil {
		root = resolved
	}
	state, bin := filepath.Join(root, "state"), filepath.Join(root, "bin")
	home, conf := filepath.Join(root, "conf"), filepath.Join(root, "home")
	sd := filepath.Join(state, "sX")
	for _, dir := range []string{state, sd, filepath.Join(sd, "wait"), home, conf, bin} {
		if err := os.MkdirAll(dir, 0o700); err != nil {
			t.Fatal(err)
		}
	}
	t.Chdir(root)
	if err := os.WriteFile(filepath.Join(sd, "agents.tsv"), []byte("# name\tpane\tkind\trole\tfamily\tcreated_pane\tcwd\tstarted\tmodel\tapprovals\troles\tlane\tmode\targs\teffort\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(sd, "released-panes.tsv"), []byte("# name\tpane\tkind\treleased\n"+
		"orphan1\tt2\tcodex\t2026-12-18T00:00:00Z\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := core.WriteCopies(sd, []core.CopyRow{}); err != nil {
		t.Fatal(err)
	}
	if err := core.WriteProcs(sd, []core.ProcRow{}); err != nil {
		t.Fatal(err)
	}
	// The slice the orphan holds: its author round plus a failing review
	// whose three findings stay open in the ledger.
	soh562eRound(t, sd, "soh802-x", "orphan1", "20261218T090000", 1, "author", "# impl round 1\n\n- [done] delivered\n")
	reviewReport := soh562eRound(t, sd, "soh802-x", "reviewer2", "20261218T100000", 2, "reviewer", soh562eReviewBody)

	term := func(address, name, parent, status string) string {
		return fmt.Sprintf(`{"address":%q,"name":%q,"state":"live","parent":%s,"cwd":%q,"labels":{"soho.session":"sX"},"status":{"state":%q,"app":"codex"}}`,
			address, name, parent, root, status)
	}
	listing := `{"terminals":[` + strings.Join([]string{
		term("t1", "orchestrator", `null`, "idle"),
		term("t2", "orphan1", `"t1"`, "idle"),
	}, ",") + `]}`
	rules := []fakecli.Rule{
		{Argv: []string{"get", "t1", "--json"}, ArgvPrefix: true, Stdout: `{"address":"t1","state":"live","labels":{"soho.session":"sX"}}`},
		{Argv: []string{"get", "t2", "--json"}, ArgvPrefix: true, Stdout: term("t2", "orphan1", `"t1"`, "idle")},
		{Argv: []string{"ls", "--label", "soho.session=sX", "--json"}, ArgvPrefix: true, Stdout: listing},
		{Argv: []string{"ls", "--json"}, ArgvPrefix: true, Stdout: listing},
		{Argv: []string{"kill", "t2", "--json"}, ArgvPrefix: true, Stdout: `{"address":"t2","state":"finished"}`},
		{Argv: []string{"rm", "t2", "--json"}, ArgvPrefix: true, Stdout: `{"removed":"t2"}`},
	}
	if _, err := fakecli.Install(t, bin, "hc", rules); err != nil {
		t.Fatal(err)
	}
	if _, err := fakecli.Install(t, bin, "herdr", nil); err != nil {
		t.Fatal(err)
	}
	env := platform.Env{
		"PATH": bin, "HOME": home, "USERPROFILE": home, "XDG_CONFIG_HOME": conf,
		"TMPDIR": root, "SOHO_FAKECLI_CONFIG": bin,
		"SOHO_DIR": state, "SOHO_TRANSPORT": "hc", "HC_TERMINAL_ID": "t1",
		"SOHO_LANES": "off",
	}
	oldOut, oldErr := platform.Stdout, platform.Stderr
	var out, stderr strings.Builder
	platform.Stdout, platform.Stderr = &out, &stderr
	code := Run([]string{"release", "orphan1", "--close", "--force"}, env)
	platform.Stdout, platform.Stderr = oldOut, oldErr
	calls, err := fakecli.ReadCallsForConfig(filepath.Join(bin, "hc.json"))
	if err != nil {
		t.Fatal(err)
	}
	want := "soho: release: 'orphan1' holds slice 'soh802-x' with open P0–P2 findings (F1, F2, F3) from " + reviewReport + "; keeping it lets the correction round reuse its context\n"
	if code != 0 || strings.Count(stderr.String(), "holds slice") != 1 || !strings.Contains(stderr.String(), want) ||
		!strings.Contains(out.String(), "released orphan1 (terminal t2 closed; it was no longer in the roster)") ||
		core.RosterLine(sd, "orphan1") != "" || len(callsTo(calls, "kill", "t2", "--json")) != 1 {
		t.Fatalf("release status=%d stdout=%q stderr=%q calls=%#v roster=%q", code, out.String(), stderr.String(), calls, core.RosterLine(sd, "orphan1"))
	}
	// The released-panes row goes with the closed terminal.
	if rows := core.ReleasedPanes(&core.Config{Entries: map[string]core.ConfigEntry{}}, env, root); len(rows) != 0 {
		t.Fatalf("released-panes rows after the close: %#v", rows)
	}
}
