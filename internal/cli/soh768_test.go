package cli

// SOH-768: accept's pre-check answers as wait settles: an atomic-published
// report the fast path accepts is complete while the pane still works, so
// accept exits 0 and records the acceptance instead of exiting 9 with "has
// no complete report yet". The fixture is the hc twin of the SOH-269 accept
// fixture: the caller terminal t1 of session sX, the worker roster row on
// the hc address t7, the pane reporting working, the flat state report the
// last-report pointer names, and the task-report pointer whose current is
// the exact report.

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/djalmajr/soho/internal/core"
	"github.com/djalmajr/soho/internal/platform"
	"github.com/djalmajr/soho/internal/testutil/fakecli"
)

// soh768FinishedReport is the finished atomic report for the roster's
// implementer role: the files section the role's shape requires and the
// shared completion marker as its final line.
const soh768FinishedReport = "# Report\n\n## Files changed\n\n- internal/wait/report_files.go: the working branch adopts the atomic fast path.\n\n<!-- soho:report-complete -->\n"

// soh768DraftReport is the same report unfinished in the atomic sense: the
// shape holds, but the completion marker is missing.
const soh768DraftReport = "# Report\n\n## Files changed\n\n- internal/wait/report_files.go: the working branch adopts the atomic fast path.\n"

type soh768HcFixture struct {
	env platform.Env
	cwd string
	sd  string
	bin string
}

// soh768HcAcceptFixture builds the fixture with the report body: the worker
// pane reports working on both transports the fixture fakes, and the
// task-report pointer records the atomic publication contract with current
// == the report the last-report pointer names.
func soh768HcAcceptFixture(t *testing.T, reportBody string) *soh768HcFixture {
	t.Helper()
	env, cwd := commandFixture(t)
	env["SOHO_TRANSPORT"] = "hc"
	env["HC_TERMINAL_ID"] = "t1"
	env["SOHO_WAIT_POLL_MS"] = "1"
	sd := filepath.Join(env.Get("SOHO_DIR"), "sX")
	if err := os.MkdirAll(filepath.Join(sd, "wait"), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Join(sd, "reports"), 0o700); err != nil {
		t.Fatal(err)
	}
	roster := "# name\tpane\tkind\trole\tfamily\tcreated_pane\tcwd\tstarted\tmodel\tapprovals\troles\tlane\n" +
		"worker\tt7\tcodex\timplementer\topenai\t1\t" + cwd + "\t2026-12-17T12:00:00Z\tgpt-5\ttask\timplementer\t\n"
	if err := os.WriteFile(filepath.Join(sd, "agents.tsv"), []byte(roster), 0o600); err != nil {
		t.Fatal(err)
	}
	report := filepath.Join(sd, "reports", "worker.md")
	if err := os.WriteFile(report, []byte(reportBody), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(core.LastReportPath(sd, "worker"), []byte(report+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	pointer := `{"version":1,"task_report":` + soh768JSONString(t, report) + `,"current":` + soh768JSONString(t, report) + `,"history":[],"atomic_report":1}`
	if err := os.WriteFile(filepath.Join(sd, "task-report-worker.json"), []byte(pointer), 0o600); err != nil {
		t.Fatal(err)
	}
	bin := filepath.Join(cwd, "..", "bin")
	caller := `{"address":"t1","state":"live","labels":{"soho.session":"sX"}}`
	worker := `{"address":"t7","name":"worker","state":"live","turn":5,"reported":true,"status":{"state":"working"}}`
	if _, err := fakecli.Install(t, bin, "hc", []fakecli.Rule{
		{Argv: []string{"get", "t1", "--json"}, ArgvPrefix: true, Stdout: caller},
		{Argv: []string{"get", "worker", "--json"}, ArgvPrefix: true, Stdout: worker},
		// The working branch's activity classification reads the screen once;
		// the empty record keeps the classification silent.
		{Argv: []string{"read", "worker", "--lines", "0", "--json"}, ArgvPrefix: true, Stdout: `{"text":""}`},
	}); err != nil {
		t.Fatal(err)
	}
	if _, err := fakecli.Install(t, bin, "herdr", nil); err != nil {
		t.Fatal(err)
	}
	env = withFakeCLI(env, bin)
	return &soh768HcFixture{env: env, cwd: cwd, sd: sd, bin: bin}
}

// soh768JSONString quotes a path for the hand-built pointer JSON.
func soh768JSONString(t *testing.T, path string) string {
	t.Helper()
	raw, err := json.Marshal(path)
	if err != nil {
		t.Fatal(err)
	}
	return string(raw)
}

// soh768Record reads the acceptance record accept wrote for the worker.
func (f *soh768HcFixture) soh768Record(t *testing.T) string {
	t.Helper()
	raw, err := os.ReadFile(filepath.Join(f.sd, "accepted", "worker"))
	if err != nil {
		t.Fatalf("acceptance record: %v", err)
	}
	return string(raw)
}

// soh768CallKinds returns the first argv element of every recorded hc call,
// in order.
func (f *soh768HcFixture) soh768CallKinds(t *testing.T) []string {
	t.Helper()
	calls, err := fakecli.ReadCalls(filepath.Join(f.bin, "hc.calls.jsonl"))
	if err != nil {
		if os.IsNotExist(err) {
			return nil
		}
		t.Fatal(err)
	}
	kinds := make([]string, 0, len(calls))
	for _, call := range calls {
		if len(call.Argv) == 0 {
			kinds = append(kinds, "")
			continue
		}
		kinds = append(kinds, call.Argv[0])
	}
	return kinds
}

// soh768OnlyReads fails when an hc call is not a read: the completeness
// decision precedes every write, input or close.
func (f *soh768HcFixture) soh768OnlyReads(t *testing.T) {
	t.Helper()
	for _, kind := range f.soh768CallKinds(t) {
		if kind != "get" && kind != "read" {
			t.Fatalf("hc call kinds include %q; want only reads before the completeness decision", kind)
		}
	}
}

func TestSoh768AcceptAtomicReportWhileWorkerWorks(t *testing.T) {
	f := soh768HcAcceptFixture(t, soh768FinishedReport)
	report := filepath.Join(f.sd, "reports", "worker.md")
	r, out, stderr := runIn(t, []string{"accept", "worker", "--keep", "reuse for the fix round"}, f.env, f.cwd)
	if r != 0 {
		t.Fatalf("accept exit=%d stdout=%q stderr=%q; want the atomic-complete report accepted while the pane works", r, out, stderr)
	}
	if !strings.Contains(out, `"status":"done"`) || !strings.Contains(out, soh269ReportField(report)) {
		t.Fatalf("stdout=%q; want the wait done line on the atomic report %s", out, report)
	}
	if !strings.Contains(out, "kept worker: reuse for the fix round\n") {
		t.Fatalf("stdout=%q; want the kept line", out)
	}
	record := f.soh768Record(t)
	fields := strings.Split(strings.TrimRight(record, "\n"), "\t")
	if len(fields) != 3 || fields[0] != report || fields[2] != "keep: reuse for the fix round" {
		t.Fatalf("record=%q; want the report path, the time and the keep reason", record)
	}
	if _, err := time.Parse(time.RFC3339, fields[1]); err != nil {
		t.Fatalf("record time %q does not parse as RFC3339: %v", fields[1], err)
	}
	if core.RosterLine(f.sd, "worker") == "" {
		t.Fatal("roster lost worker after a kept accept")
	}
	// The ordering marker: nothing was sent, closed or removed — every hc
	// call is a read.
	f.soh768OnlyReads(t)
}

func TestSoh768AcceptAtomicUnfinishedReportExits9AndChangesNothing(t *testing.T) {
	f := soh768HcAcceptFixture(t, soh768DraftReport)
	r, out, stderr := runIn(t, []string{"accept", "worker"}, f.env, f.cwd)
	want := "soho: accept: worker has no complete report yet; arm soho wait worker --wake\n"
	if r != 9 || out != "" || stderr != want {
		t.Fatalf("exit=%d stdout=%q stderr=%q; want 9 with %q", r, out, stderr, want)
	}
	if _, err := os.Stat(filepath.Join(f.sd, "accepted", "worker")); !os.IsNotExist(err) {
		t.Fatalf("acceptance record exists after an unfinished atomic accept: %v", err)
	}
	if core.RosterLine(f.sd, "worker") == "" {
		t.Fatal("roster lost worker after an unfinished atomic accept")
	}
	f.soh768OnlyReads(t)
	if _, err := os.Stat(filepath.Join(f.bin, "herdr.calls.jsonl")); err == nil {
		t.Fatal("herdr was called under transport=hc")
	}
}
