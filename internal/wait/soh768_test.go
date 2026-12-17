package wait

// SOH-768: the inspection's working branch adopts wait's GH-565 atomic fast
// path exactly as wait decides, so accept's pre-check and doctor's done
// view answer as the report wait settles while the pane still works. The
// fixture is the hc twin of the status view fixture: the fake hc carries the
// worker's working record, the fake herdr answers the legacy control, and
// the state dir holds the report, the last-report pointer and (for the
// atomic contract) the task-report pointer whose current is the exact
// report.

import (
	"bytes"
	"os"
	"path/filepath"
	"testing"

	"github.com/djalmajr/soho/internal/backend"
	"github.com/djalmajr/soho/internal/core"
	"github.com/djalmajr/soho/internal/platform"
	"github.com/djalmajr/soho/internal/taskreport"
	"github.com/djalmajr/soho/internal/testutil/fakecli"
)

// soh768AtomicReport is the finished atomic report for the recorded
// implementer role: the files section the role's shape requires and the
// shared completion marker as its final line.
const soh768AtomicReport = "# Report\n\n## Files changed\n\n- internal/wait/report_files.go: the working branch adopts the atomic fast path.\n\n" + reportCompleteMarker + "\n"

// soh768DraftReport is the same report unfinished in the atomic sense: the
// shape holds, but the completion marker is missing, so the atomic contract
// is not finished.
const soh768DraftReport = "# Report\n\n## Files changed\n\n- internal/wait/report_files.go: the working branch adopts the atomic fast path.\n"

type soh768Fixture struct {
	cwd   string
	sd    string
	state string
	tmp   string
	bin   string
	ctx   *core.Config
	env   platform.Env
}

// newSoh768Fixture builds the fixture: the roster's worker on the hc address
// t7, the report body at the flat state report path the last-report pointer
// names, and the task-report pointer with the atomic publication
// discriminator when atomic. Both transport fakes report working, so every
// control answer is the working branch's own.
func newSoh768Fixture(t *testing.T, reportBody string, atomic bool) soh768Fixture {
	t.Helper()
	base := t.TempDir()
	cwd := filepath.Join(base, "cwd")
	state := filepath.Join(base, "state")
	bin := filepath.Join(base, "bin")
	home := filepath.Join(base, "home")
	tmp := filepath.Join(base, "tmp")
	for _, dir := range []string{cwd, filepath.Join(state, "ws", "wait"), filepath.Join(state, "ws", "reports"), bin, home, tmp} {
		if err := os.MkdirAll(dir, 0o700); err != nil {
			t.Fatal(err)
		}
	}
	roster := "# name\tpane\tkind\trole\tfamily\tcreated_pane\tcwd\tstarted\tmodel\tapprovals\troles\tlane\n" +
		"worker\tt7\tcodex\timplementer\topenai\t1\t" + cwd + "\t2026-12-17T12:00:00Z\tgpt-5\ttask\timplementer\t\n"
	if err := os.WriteFile(filepath.Join(state, "ws", "agents.tsv"), []byte(roster), 0o600); err != nil {
		t.Fatal(err)
	}
	report := filepath.Join(state, "ws", "reports", "worker.md")
	if reportBody != "" {
		if err := os.WriteFile(report, []byte(reportBody), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.WriteFile(filepath.Join(state, "ws", "last-report-worker"), []byte(report+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if atomic {
		pointer := `{"version":1,"task_report":"` + jsonEscape(report) + `","current":"` + jsonEscape(report) + `","history":[],"atomic_report":1}`
		if err := os.WriteFile(taskreport.TaskReportPointerPath(filepath.Join(state, "ws"), "worker"), []byte(pointer), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	workerRecord := `{"address":"t7","name":"worker","state":"live","turn":5,"reported":true,"status":{"state":"working"}}`
	if _, err := fakecli.Install(t, bin, "hc", []fakecli.Rule{
		{Argv: []string{"get", "worker", "--json"}, ArgvPrefix: true, Stdout: workerRecord},
	}); err != nil {
		t.Fatal(err)
	}
	if _, err := fakecli.Install(t, bin, "herdr", []fakecli.Rule{
		{Argv: []string{"agent", "get", "worker"}, Stdout: `{"result":{"agent":{"agent_status":"working"}}}`},
	}); err != nil {
		t.Fatal(err)
	}
	env := platform.Env{
		"PATH":                bin,
		"HOME":                home,
		"USERPROFILE":         home,
		"XDG_CONFIG_HOME":     home,
		"TMPDIR":              tmp,
		"SOHO_DIR":            state,
		"SOHO_FAKECLI_CONFIG": bin,
		"SOHO_TRANSPORT":      "hc",
	}
	return soh768Fixture{cwd: cwd, sd: filepath.Join(state, "ws"), state: state, tmp: tmp, bin: bin, ctx: &core.Config{Entries: map[string]core.ConfigEntry{}}, env: env}
}

// inspect runs the read-only inspection the accept pre-check runs (the
// known-session source over session ws) with the given env and returns its
// view, asserting the inspection printed nothing.
func (f soh768Fixture) inspect(t *testing.T, env platform.Env) AgentStatusView {
	t.Helper()
	source, err := core.OpenSessionSource(f.state, "ws", f.tmp)
	if err != nil {
		t.Fatal(err)
	}
	defer source.Close()
	oldOut, oldErr := platform.Stdout, platform.Stderr
	var out, errOut bytes.Buffer
	platform.Stdout, platform.Stderr = &out, &errOut
	view := InspectAgentStatus(AgentStatusRequest{
		StateDir: f.sd, SessionID: "ws", Agent: "worker", Cwd: f.cwd,
		Config: f.ctx, Env: env, Services: backend.New(env), Source: source,
	})
	platform.Stdout, platform.Stderr = oldOut, oldErr
	if out.Len() != 0 || errOut.Len() != 0 {
		t.Fatalf("the read-only inspect printed: stdout=%q stderr=%q", out.String(), errOut.String())
	}
	return view
}

// assertWaitDirEmpty pins that the inspection wrote no wait marker: the
// completeness decision happens before anything is written or closed.
func (f soh768Fixture) assertWaitDirEmpty(t *testing.T) {
	t.Helper()
	entries, err := os.ReadDir(filepath.Join(f.sd, "wait"))
	if err != nil {
		t.Fatal(err)
	}
	if len(entries) != 0 {
		names := make([]string, 0, len(entries))
		for _, entry := range entries {
			names = append(names, entry.Name())
		}
		t.Fatalf("the inspection wrote wait files: %v", names)
	}
}

// assertNoCalls fails when the named fake CLI recorded a call: under hc the
// herdr sentinel stays untouched, and on the legacy transport the hc fake
// does.
func (f soh768Fixture) assertNoCalls(t *testing.T, name string) {
	t.Helper()
	if _, err := os.Stat(filepath.Join(f.bin, name+".calls.jsonl")); err == nil {
		calls, readErr := fakecli.ReadCalls(filepath.Join(f.bin, name+".calls.jsonl"))
		if readErr != nil {
			t.Fatal(readErr)
		}
		t.Fatalf("%s was called: %#v", name, calls)
	}
}

func TestSoh768InspectWorkingBranchAdoptsAtomicReport(t *testing.T) {
	f := newSoh768Fixture(t, soh768AtomicReport, true)
	view := f.inspect(t, f.env)
	if view.State != "done" || view.TerminalState != "working" || !view.ReportReady {
		t.Fatalf("atomic hc view=%+v, want done over the working terminal with the report ready", view)
	}
	f.assertWaitDirEmpty(t)
	f.assertNoCalls(t, "herdr")
}

func TestSoh768InspectKeepsWorkingWithoutTheAtomicContract(t *testing.T) {
	t.Run("pointer without the discriminator", func(t *testing.T) {
		f := newSoh768Fixture(t, soh768AtomicReport, false)
		view := f.inspect(t, f.env)
		if view.State != "working" || view.TerminalState != "working" || !view.ReportReady {
			t.Fatalf("non-atomic hc view=%+v, want the working branch's own answer", view)
		}
		f.assertWaitDirEmpty(t)
	})
	t.Run("unfinished report", func(t *testing.T) {
		f := newSoh768Fixture(t, soh768DraftReport, true)
		view := f.inspect(t, f.env)
		if view.State != "working" || view.TerminalState != "working" || !view.ReportReady {
			t.Fatalf("unfinished atomic view=%+v, want working: the atomic contract is not finished", view)
		}
		f.assertWaitDirEmpty(t)
	})
	t.Run("non-hc transport", func(t *testing.T) {
		f := newSoh768Fixture(t, soh768AtomicReport, true)
		env := f.env.Clone()
		delete(env, "SOHO_TRANSPORT")
		view := f.inspect(t, env)
		if view.State != "working" || view.TerminalState != "working" || !view.ReportReady {
			t.Fatalf("legacy transport view=%+v, want the working branch's own answer: the atomic contract is hc-only", view)
		}
		f.assertWaitDirEmpty(t)
		f.assertNoCalls(t, "hc")
	})
}

// Review F1 control: callers that pass no Source (status, the roster panel)
// keep today's working answer for an atomic report; only the accept
// inspection, which holds a confined source, adopts the atomic path.
func TestSoh768PanelWithoutSourceKeepsWorking(t *testing.T) {
	f := newSoh768Fixture(t, soh768AtomicReport, true)
	oldOut, oldErr := platform.Stdout, platform.Stderr
	var out, errOut bytes.Buffer
	platform.Stdout, platform.Stderr = &out, &errOut
	panel := InspectAgentPanelStatus(AgentStatusRequest{
		StateDir: f.sd, SessionID: "ws", Agent: "worker", Cwd: f.cwd,
		Config: f.ctx, Env: f.env, Services: backend.New(f.env),
	})
	platform.Stdout, platform.Stderr = oldOut, oldErr
	if panel.State != "working" {
		t.Fatalf("panel without a source = %q, want working", panel.State)
	}
	f.assertWaitDirEmpty(t)
}
