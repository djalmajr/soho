package cli

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/djalmajr/soho/internal/core"
	"github.com/djalmajr/soho/internal/platform"
)

// soh269AcceptFixture is a release fixture whose worker has a settled
// report the wait loop and the status resolver both read as done.
func soh269AcceptFixture(t *testing.T, agentStatus string, withReport bool) *releaseFixture {
	t.Helper()
	f := newReleaseFixture(t, agentStatus, "")
	f.env["SOHO_REPORT_WORKING_MAX"] = "0"
	if withReport {
		addReleaseReport(t, f.state, "worker", false)
	}
	return f
}

func soh269Record(t *testing.T, f *releaseFixture) string {
	t.Helper()
	raw, err := os.ReadFile(filepath.Join(f.state, "accepted", "worker"))
	if err != nil {
		t.Fatalf("acceptance record: %v", err)
	}
	return string(raw)
}

func TestSoh269AcceptCompleteReportClosesWorker(t *testing.T) {
	f := soh269AcceptFixture(t, "idle", true)
	report := filepath.Join(f.state, "reports", "worker.md")
	r := f.runCommand(t, "accept", "worker")
	if r.code != 0 {
		t.Fatalf("accept exit=%d stdout=%q stderr=%q", r.code, r.stdout, r.stderr)
	}
	doneAt := strings.Index(r.stdout, `"status":"done"`)
	releasedAt := strings.Index(r.stdout, "released worker\n")
	if doneAt < 0 || releasedAt < 0 || doneAt > releasedAt {
		t.Fatalf("stdout=%q; want the wait done line before released", r.stdout)
	}
	if !strings.Contains(r.stdout, `"report":"`+report+`"`) {
		t.Fatalf("stdout=%q; want the settled report %s", r.stdout, report)
	}
	if got := callsTo(r.calls, "pane", "close", "p-worker"); len(got) != 1 {
		t.Fatalf("pane close calls=%v; want exactly one through release --close", got)
	}
	if core.RosterLine(f.state, "worker") != "" {
		t.Fatalf("roster still holds worker after accept closed it")
	}
	record := soh269Record(t, f)
	fields := strings.Split(strings.TrimRight(record, "\n"), "\t")
	if len(fields) != 2 || fields[0] != report {
		t.Fatalf("record=%q; want report path then time, tab separated", record)
	}
	if _, err := time.Parse(time.RFC3339, fields[1]); err != nil {
		t.Fatalf("record time %q does not parse as RFC3339: %v", fields[1], err)
	}
	if strings.Contains(record, "keep:") {
		t.Fatalf("record=%q; a closing accept records no keep reason", record)
	}
}

func TestSoh269AcceptIncompleteReportExits9AndChangesNothing(t *testing.T) {
	for _, tc := range []struct {
		name        string
		agentStatus string
		withReport  bool
		workingMax  bool
	}{
		{"no report yet", "idle", false, true},
		{"report still working", "working", true, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := soh269AcceptFixture(t, tc.agentStatus, tc.withReport)
			if !tc.workingMax {
				// A fresh report under a working terminal is a working
				// draft only below the default report-working ceiling.
				delete(f.env, "SOHO_REPORT_WORKING_MAX")
			}
			r := f.runCommand(t, "accept", "worker")
			want := "soho: accept: worker has no complete report yet; arm soho wait worker --wake\n"
			if r.code != 9 || r.stdout != "" || r.stderr != want {
				t.Fatalf("exit=%d stdout=%q stderr=%q; want 9 with %q", r.code, r.stdout, r.stderr, want)
			}
			if _, err := os.Stat(filepath.Join(f.state, "accepted", "worker")); !os.IsNotExist(err) {
				t.Fatalf("acceptance record exists after an incomplete accept: %v", err)
			}
			if core.RosterLine(f.state, "worker") == "" {
				t.Fatalf("roster lost worker after an incomplete accept")
			}
			if got := callsTo(r.calls, "pane", "close", "p-worker"); len(got) != 0 {
				t.Fatalf("pane close calls=%v after an incomplete accept", got)
			}
		})
	}
}

func TestSoh269AcceptKeepRecordsReasonAndLeavesWorkerOpen(t *testing.T) {
	f := soh269AcceptFixture(t, "idle", true)
	report := filepath.Join(f.state, "reports", "worker.md")
	r := f.runCommand(t, "accept", "worker", "--keep", "reuse for the fix round")
	if r.code != 0 {
		t.Fatalf("accept --keep exit=%d stdout=%q stderr=%q", r.code, r.stdout, r.stderr)
	}
	if !strings.Contains(r.stdout, `"status":"done"`) || !strings.Contains(r.stdout, "kept worker: reuse for the fix round\n") {
		t.Fatalf("stdout=%q; want the wait done line then the kept line", r.stdout)
	}
	if strings.Contains(r.stdout, "released worker") {
		t.Fatalf("stdout=%q; a kept accept must not print the released line", r.stdout)
	}
	if got := callsTo(r.calls, "pane", "close", "p-worker"); len(got) != 0 {
		t.Fatalf("pane close calls=%v; --keep must not close", got)
	}
	if core.RosterLine(f.state, "worker") == "" {
		t.Fatalf("roster lost worker after accept --keep")
	}
	record := soh269Record(t, f)
	fields := strings.Split(strings.TrimRight(record, "\n"), "\t")
	if len(fields) != 3 || fields[0] != report || fields[2] != "keep: reuse for the fix round" {
		t.Fatalf("record=%q; want report, time and keep reason", record)
	}
	if _, err := time.Parse(time.RFC3339, fields[1]); err != nil {
		t.Fatalf("record time %q does not parse as RFC3339: %v", fields[1], err)
	}
}

func TestSoh269AcceptCommandListsAndHelp(t *testing.T) {
	if !knownCommands["accept"] {
		t.Fatal("accept missing from knownCommands")
	}
	if !hcCommandAllowed("accept") {
		t.Fatal("accept missing from hcCommandAllowed (wait and release both run on hc)")
	}
	if nowriteReadInvocation([]string{"accept", "worker"}) {
		t.Fatal("accept writes state and must stay refused under SOHO_NOWRITE=1")
	}
	help := commandHelp("accept")
	if !strings.HasPrefix(help, "  soho accept <agent>") || !strings.Contains(help, "--keep <reason>") {
		t.Fatalf("accept help=%q; want its own usage lines", help)
	}
	if !strings.Contains(usage, "soho accept <agent>") {
		t.Fatal("full usage missing the accept line")
	}
	env, cwd := commandFixture(t)
	env["SOHO_TRANSPORT"] = "hc"
	code, out, stderr := runIn(t, []string{"accept", "--help"}, env, cwd)
	if code != 0 || out != help || stderr != "" {
		t.Fatalf("accept --help without transport: exit=%d stdout=%q stderr=%q", code, out, stderr)
	}
	code, out, stderr = runIn(t, []string{"help", "accept"}, env, cwd)
	if code != 0 || out != help || stderr != "" {
		t.Fatalf("help accept: exit=%d stdout=%q stderr=%q", code, out, stderr)
	}

	f := soh269AcceptFixture(t, "idle", true)
	nowrite := f.env.Clone()
	nowrite["SOHO_NOWRITE"] = "1"
	oldOut, oldErr := platform.Stdout, platform.Stderr
	var outBuf, errBuf strings.Builder
	platform.Stdout, platform.Stderr = &outBuf, &errBuf
	code = Run([]string{"accept", "worker"}, nowrite)
	platform.Stdout, platform.Stderr = oldOut, oldErr
	if code != 2 || outBuf.Len() != 0 || !strings.Contains(errBuf.String(), "SOHO_NOWRITE=1 is read-only") {
		t.Fatalf("accept under NOWRITE: exit=%d stdout=%q stderr=%q", code, outBuf.String(), errBuf.String())
	}
	if _, err := os.Stat(filepath.Join(f.state, "accepted", "worker")); !os.IsNotExist(err) {
		t.Fatalf("acceptance record written under NOWRITE: %v", err)
	}
}

func TestSoh269AcceptUsageErrors(t *testing.T) {
	f := soh269AcceptFixture(t, "idle", true)
	for _, args := range [][]string{
		{"accept"},
		{"accept", "worker", "--keep"},
		{"accept", "worker", "--keep", ""},
		{"accept", "worker", "--keep", "two\nlines"},
		{"accept", "worker", "--bogus"},
		{"accept", "worker", "other"},
	} {
		r := f.runCommand(t, args...)
		if r.code != 2 || r.stdout != "" {
			t.Fatalf("%v: exit=%d stdout=%q stderr=%q; want usage exit 2", args, r.code, r.stdout, r.stderr)
		}
		if _, err := os.Stat(filepath.Join(f.state, "accepted", "worker")); !os.IsNotExist(err) {
			t.Fatalf("%v: acceptance record written on a usage error", args)
		}
	}
}
