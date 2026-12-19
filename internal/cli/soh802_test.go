package cli

// SOH-802: release --close on an orphan — a released-panes row whose agent
// is no longer in the roster — prints the same open-findings warning as the
// roster path before it closes the terminal (releaseOrphan calls
// releaseOpenFindingsWarning right after it resolves the state dir). The
// warning never refuses and never changes the exit code: the release still
// exits 0, closes the terminal and prints its usual line. The orphan test
// also orders the two events — the warning's stderr write is recorded and
// must precede the fake transport's first recorded close call — and the
// accepted variant (every open finding answered fixed) prints no warning
// and still closes. The fixture is the SOH-752 hc orphan shape (fake hc on
// PATH, one released-panes row, a live terminal parented by the caller)
// plus the dispatch sidecars and round reports the ledger reads through the
// SOH-562e helpers.

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/djalmajr/soho/internal/core"
	"github.com/djalmajr/soho/internal/platform"
	"github.com/djalmajr/soho/internal/testutil/fakecli"
)

// soh802ErrRecorder forwards platform.Stderr writes and records the wall
// clock of the first write that carries the open-findings warning ("holds
// slice"). Together with the fake transport's recorded call starts
// (fakecli.ReadCallStarts) it orders the warning against Runtime.Close:
// the warning must be recorded before hc kill runs.
type soh802ErrRecorder struct {
	inner    *strings.Builder
	warnedAt time.Time
}

func (r *soh802ErrRecorder) Write(p []byte) (int, error) {
	if r.warnedAt.IsZero() && strings.Contains(string(p), "holds slice") {
		r.warnedAt = time.Now()
	}
	return r.inner.Write(p)
}

// soh802Fixture is the SOH-752 hc orphan shape: a fake hc on PATH, one
// released-panes row (orphan1 on t2) and a live terminal parented by the
// caller. Each test adds its own slice rounds through soh562eRound.
type soh802Fixture struct {
	env  platform.Env
	sd   string
	bin  string
	root string
}

func newSoh802OrphanFixture(t *testing.T) *soh802Fixture {
	t.Helper()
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
	return &soh802Fixture{env: env, sd: sd, bin: bin, root: root}
}

// soh802Run is one release run with everything the test orders on: the
// exit code, both streams, the recorded warning time and the fake
// transport's recorded calls with their start times.
type soh802Run struct {
	code     int
	stdout   string
	stderr   string
	warnedAt time.Time
	calls    []fakecli.Call
	starts   []time.Time
}

func (f *soh802Fixture) run(t *testing.T, args ...string) soh802Run {
	t.Helper()
	oldOut, oldErr := platform.Stdout, platform.Stderr
	var out strings.Builder
	rec := &soh802ErrRecorder{inner: &strings.Builder{}}
	platform.Stdout, platform.Stderr = &out, rec
	code := Run(append([]string{"release"}, args...), f.env)
	platform.Stdout, platform.Stderr = oldOut, oldErr
	calls, err := fakecli.ReadCallsForConfig(filepath.Join(f.bin, "hc.json"))
	if err != nil {
		t.Fatal(err)
	}
	starts, err := fakecli.ReadCallStarts(filepath.Join(f.bin, "hc.calls.jsonl"))
	if err != nil {
		t.Fatal(err)
	}
	if len(starts) != len(calls) {
		t.Fatalf("the fake recorded %d starts for %d calls", len(starts), len(calls))
	}
	return soh802Run{code: code, stdout: out.String(), stderr: rec.inner.String(), warnedAt: rec.warnedAt, calls: calls, starts: starts}
}

// TestSoh802OrphanCloseWarnsOpenFindings covers E1 on the orphan: the
// warning names the slice's open findings and its review report — in the
// slash form the ledger prints (the dispatch sidecar carries the report
// path through filepath.ToSlash) — before the close, and the release still
// exits 0, closes the terminal and clears the released-panes row.
func TestSoh802OrphanCloseWarnsOpenFindings(t *testing.T) {
	f := newSoh802OrphanFixture(t)
	// The slice the orphan holds: its author round plus a failing review
	// whose three findings stay open in the ledger.
	soh562eRound(t, f.sd, "soh802-x", "orphan1", "20261218T090000", 1, "author", "# impl round 1\n\n- [done] delivered\n")
	reviewReport := soh562eRound(t, f.sd, "soh802-x", "reviewer2", "20261218T100000", 2, "reviewer", soh562eReviewBody)
	r := f.run(t, "orphan1", "--close", "--force")
	// The ledger prints the sidecar's report path, which the round helper
	// writes in slash form, so the expectation compares that form: the
	// native form rejects a correct release on Windows (F1).
	want := "soho: release: 'orphan1' holds slice 'soh802-x' with open P0–P2 findings (F1, F2, F3) from " + filepath.ToSlash(reviewReport) + "; keeping it lets the correction round reuse its context\n"
	killIdx := callsTo(r.calls, "kill", "t2", "--json")
	if r.code != 0 || strings.Count(r.stderr, "holds slice") != 1 || !strings.Contains(r.stderr, want) ||
		!strings.Contains(r.stdout, "released orphan1 (terminal t2 closed; it was no longer in the roster)") ||
		core.RosterLine(f.sd, "orphan1") != "" || len(killIdx) != 1 {
		t.Fatalf("release status=%d stdout=%q stderr=%q calls=%#v roster=%q", r.code, r.stdout, r.stderr, r.calls, core.RosterLine(f.sd, "orphan1"))
	}
	// The warning precedes the close: its stderr write is recorded before
	// the fake transport's first close call (hc kill) began running.
	if r.warnedAt.IsZero() {
		t.Fatal("the open-findings warning never reached stderr")
	}
	if !r.warnedAt.Before(r.starts[killIdx[0]]) {
		t.Fatalf("warning recorded at %s does not precede the close (hc kill start %s)",
			r.warnedAt.Format(time.RFC3339Nano), r.starts[killIdx[0]].Format(time.RFC3339Nano))
	}
	// The released-panes row goes with the closed terminal.
	if rows := core.ReleasedPanes(&core.Config{Entries: map[string]core.ConfigEntry{}}, f.env, f.root); len(rows) != 0 {
		t.Fatalf("released-panes rows after the close: %#v", rows)
	}
}

// TestSoh802OrphanCloseSilentWithoutOpenFindings covers the no-open-findings
// variant: the orphan holds a slice whose review findings the next author
// round answers fixed (the ledger's Open stays empty), so --close prints no
// warning and still closes the terminal — exit 0, the usual released line,
// the recorded kill and rm pair and the released-panes row gone.
func TestSoh802OrphanCloseSilentWithoutOpenFindings(t *testing.T) {
	f := newSoh802OrphanFixture(t)
	soh562eRound(t, f.sd, "soh802-y", "orphan1", "20261218T090000", 1, "author", "# impl round 1\n\n- [done] delivered\n")
	soh562eRound(t, f.sd, "soh802-y", "reviewer2", "20261218T100000", 2, "reviewer", soh562eAnsweredReviewBody)
	soh562eRound(t, f.sd, "soh802-y", "orphan1", "20261218T110000", 3, "author", soh562eAnswerBody)
	r := f.run(t, "orphan1", "--close", "--force")
	killIdx := callsTo(r.calls, "kill", "t2", "--json")
	rmIdx := callsTo(r.calls, "rm", "t2", "--json")
	if r.code != 0 || strings.Contains(r.stderr, "holds slice") || !r.warnedAt.IsZero() ||
		!strings.Contains(r.stdout, "released orphan1 (terminal t2 closed; it was no longer in the roster)") ||
		core.RosterLine(f.sd, "orphan1") != "" || len(killIdx) != 1 || len(rmIdx) != 1 {
		t.Fatalf("release status=%d stdout=%q stderr=%q calls=%#v roster=%q", r.code, r.stdout, r.stderr, r.calls, core.RosterLine(f.sd, "orphan1"))
	}
	if rows := core.ReleasedPanes(&core.Config{Entries: map[string]core.ConfigEntry{}}, f.env, f.root); len(rows) != 0 {
		t.Fatalf("released-panes rows after the close: %#v", rows)
	}
}
