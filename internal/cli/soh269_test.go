package cli

import (
	"encoding/json"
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
	if !strings.Contains(r.stdout, soh269ReportField(report)) {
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
	// The kept worker is read: neither a wake nor the Stop hook asks for it
	// again (SOH-1017), until its report changes.
	mark, err := os.ReadFile(filepath.Join(f.state, "wait", "worker.report-read"))
	if err != nil || !strings.HasPrefix(string(mark), report+"\t") {
		t.Fatalf("read mark=%q err=%v, want one for %s", mark, err, report)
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
		{"accept", "worker", "--keep", "reuse\tfor the fix round"},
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

// soh269RenamedFixture builds a worker whose dispatched report name
// (expectedRel under the state dir) is missing and whose report stands
// under the given stamp names written after the dispatch (the pointer
// file's mtime): the SOH-538 renamed-report case wait's poll loop
// resolves. It returns the fixture and the absolute expected and
// renamed paths.
func soh269RenamedFixture(t *testing.T, expectedRel string, renamedRels ...string) (*releaseFixture, string, []string) {
	t.Helper()
	f := soh269AcceptFixture(t, "idle", false)
	expected := filepath.Join(f.state, filepath.FromSlash(expectedRel))
	renamed := make([]string, len(renamedRels))
	pointerAt := time.Date(2026, 12, 16, 11, 59, 0, 0, time.UTC)
	for i, rel := range renamedRels {
		path := filepath.Join(f.state, filepath.FromSlash(rel))
		renamed[i] = path
		if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, []byte("done\n"), 0o600); err != nil {
			t.Fatal(err)
		}
		at := pointerAt.Add(time.Duration(i+1) * time.Minute)
		if err := os.Chtimes(path, at, at); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.MkdirAll(filepath.Dir(expected), 0o700); err != nil {
		t.Fatal(err)
	}
	pointer := core.LastReportPath(f.state, "worker")
	if err := os.WriteFile(pointer, []byte(expected+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Chtimes(pointer, pointerAt, pointerAt); err != nil {
		t.Fatal(err)
	}
	return f, expected, renamed
}

func TestSoh269AcceptRenamedReportClosesWorker(t *testing.T) {
	f, _, renamed := soh269RenamedFixture(t, "reports/worker.md", "reports/worker-20261216T120000.md")
	report := renamed[0]
	r := f.runCommand(t, "accept", "worker")
	if r.code != 0 {
		t.Fatalf("accept exit=%d stdout=%q stderr=%q", r.code, r.stdout, r.stderr)
	}
	if !strings.Contains(r.stdout, soh269ReportField(report)) || !strings.Contains(r.stdout, "released worker\n") {
		t.Fatalf("stdout=%q; want the wait done line on the renamed report then released", r.stdout)
	}
	if got := callsTo(r.calls, "pane", "close", "p-worker"); len(got) != 1 {
		t.Fatalf("pane close calls=%v; want exactly one", got)
	}
	if core.RosterLine(f.state, "worker") != "" {
		t.Fatalf("roster still holds worker after accept closed it")
	}
	fields := strings.Split(strings.TrimRight(soh269Record(t, f), "\n"), "\t")
	if len(fields) != 2 || fields[0] != report {
		t.Fatalf("record fields=%q; want the renamed report path recorded", fields)
	}
}

func TestSoh269AcceptRenamedReportKeepRecordsRenamedPath(t *testing.T) {
	f, _, renamed := soh269RenamedFixture(t, "reports/worker.md", "reports/worker-20261216T120000.md")
	report := renamed[0]
	r := f.runCommand(t, "accept", "worker", "--keep", "reuse for the fix round")
	if r.code != 0 {
		t.Fatalf("accept --keep exit=%d stdout=%q stderr=%q", r.code, r.stdout, r.stderr)
	}
	if !strings.Contains(r.stdout, soh269ReportField(report)) || !strings.Contains(r.stdout, "kept worker: reuse for the fix round\n") {
		t.Fatalf("stdout=%q; want the renamed done line then the kept line", r.stdout)
	}
	if got := callsTo(r.calls, "pane", "close", "p-worker"); len(got) != 0 {
		t.Fatalf("pane close calls=%v; --keep must not close", got)
	}
	if core.RosterLine(f.state, "worker") == "" {
		t.Fatalf("roster lost worker after accept --keep")
	}
	fields := strings.Split(strings.TrimRight(soh269Record(t, f), "\n"), "\t")
	if len(fields) != 3 || fields[0] != report || fields[2] != "keep: reuse for the fix round" {
		t.Fatalf("record fields=%q; want the renamed report path and the keep reason", fields)
	}
}

func TestSoh269AcceptNestedRenamedReport(t *testing.T) {
	f, _, renamed := soh269RenamedFixture(t, "reports/worker/worker.md", "reports/worker/worker-20261216T120000.md")
	report := renamed[0]
	r := f.runCommand(t, "accept", "worker", "--keep", "reuse nested")
	if r.code != 0 {
		t.Fatalf("accept --keep exit=%d stdout=%q stderr=%q", r.code, r.stdout, r.stderr)
	}
	if !strings.Contains(r.stdout, soh269ReportField(report)) {
		t.Fatalf("stdout=%q; want the wait done line on the nested renamed report %s", r.stdout, report)
	}
	fields := strings.Split(strings.TrimRight(soh269Record(t, f), "\n"), "\t")
	if len(fields) != 3 || fields[0] != report || fields[2] != "keep: reuse nested" {
		t.Fatalf("record fields=%q; want the nested renamed report path recorded", fields)
	}
	if core.RosterLine(f.state, "worker") == "" {
		t.Fatalf("roster lost worker after accept --keep")
	}
}

func TestSoh269AcceptAmbiguousRenamedReportsExit9(t *testing.T) {
	f, _, _ := soh269RenamedFixture(t, "reports/worker.md",
		"reports/worker-20261216T120000.md", "reports/worker-20261216T120100.md")
	r := f.runCommand(t, "accept", "worker")
	want := "soho: accept: worker has no complete report yet; arm soho wait worker --wake\n"
	if r.code != 9 || r.stdout != "" || r.stderr != want {
		t.Fatalf("exit=%d stdout=%q stderr=%q; want 9 with %q", r.code, r.stdout, r.stderr, want)
	}
	if _, err := os.Stat(filepath.Join(f.state, "accepted", "worker")); !os.IsNotExist(err) {
		t.Fatalf("acceptance record written on an ambiguous renamed report: %v", err)
	}
	if core.RosterLine(f.state, "worker") == "" {
		t.Fatalf("roster lost worker after an ambiguous accept")
	}
	if got := callsTo(r.calls, "pane", "close", "p-worker"); len(got) != 0 {
		t.Fatalf("pane close calls=%v after an ambiguous accept", got)
	}
}

func TestSoh269AcceptScratchReportPresent(t *testing.T) {
	f := soh269AcceptFixture(t, "idle", false)
	report := filepath.Join(f.env.Get("TMPDIR"), "soho", "ws", "reports", "worker.md")
	if err := os.MkdirAll(filepath.Dir(report), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(report, []byte("done\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	pointer := core.LastReportPath(f.state, "worker")
	if err := os.WriteFile(pointer, []byte(report+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	r := f.runCommand(t, "accept", "worker", "--keep", "reuse scratch")
	if r.code != 0 {
		t.Fatalf("accept --keep exit=%d stdout=%q stderr=%q", r.code, r.stdout, r.stderr)
	}
	if !strings.Contains(r.stdout, soh269ReportField(report)) || !strings.Contains(r.stdout, "kept worker: reuse scratch\n") {
		t.Fatalf("stdout=%q; want the done line on the scratch report then the kept line", r.stdout)
	}
	fields := strings.Split(strings.TrimRight(soh269Record(t, f), "\n"), "\t")
	if len(fields) != 3 || fields[0] != report || fields[2] != "keep: reuse scratch" {
		t.Fatalf("record fields=%q; want the scratch report path recorded", fields)
	}
}

func TestSoh269AcceptScratchGoneMirrorReport(t *testing.T) {
	f := soh269AcceptFixture(t, "idle", false)
	report := filepath.Join(f.state, "reports", "worker.md")
	if err := os.MkdirAll(filepath.Dir(report), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(report, []byte("done\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	scratch := filepath.Join(f.env.Get("TMPDIR"), "soho", "ws", "reports", "worker.md")
	pointer := core.LastReportPath(f.state, "worker")
	if err := os.WriteFile(pointer, []byte(scratch+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	r := f.runCommand(t, "accept", "worker", "--keep", "reuse mirror")
	if r.code != 0 {
		t.Fatalf("accept --keep exit=%d stdout=%q stderr=%q", r.code, r.stdout, r.stderr)
	}
	if !strings.Contains(r.stdout, soh269ReportField(report)) || !strings.Contains(r.stdout, "kept worker: reuse mirror\n") {
		t.Fatalf("stdout=%q; want the done line on the mirror report then the kept line", r.stdout)
	}
	fields := strings.Split(strings.TrimRight(soh269Record(t, f), "\n"), "\t")
	if len(fields) != 3 || fields[0] != report || fields[2] != "keep: reuse mirror" {
		t.Fatalf("record fields=%q; want the mirror report path recorded", fields)
	}
}

func TestSoh269AcceptUsageErrorDoesNotInitializeState(t *testing.T) {
	env, cwd := commandFixture(t)
	env = herdrInitFixtureOver(t, env, cwd, herdrAgentEntry("orchestrator", "p1", "claude", "ws", cwd))
	code, out, stderr := runIn(t, []string{"accept"}, env, cwd)
	if code != 2 || out != "" || !strings.Contains(stderr, "accept: give an agent name") {
		t.Fatalf("exit=%d stdout=%q stderr=%q; want the usage refusal", code, out, stderr)
	}
	if _, err := os.Stat(filepath.Join(env.Get("SOHO_DIR"), "ws")); !os.IsNotExist(err) {
		t.Fatalf("accept usage error initialized the state directory: %v", err)
	}
	if _, err := os.Stat(filepath.Join(cwd, ".gitignore")); !os.IsNotExist(err) {
		t.Fatalf("accept usage error wrote .gitignore in the project: %v", err)
	}
}

func TestSoh269AcceptNestedPointerReportPresent(t *testing.T) {
	f := soh269AcceptFixture(t, "idle", false)
	report := filepath.Join(f.state, "reports", "worker", "worker.md")
	if err := os.MkdirAll(filepath.Dir(report), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(report, []byte("done\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	pointer := core.LastReportPath(f.state, "worker")
	if err := os.WriteFile(pointer, []byte(report+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	r := f.runCommand(t, "accept", "worker", "--keep", "reuse nested pointer")
	if r.code != 0 {
		t.Fatalf("accept --keep exit=%d stdout=%q stderr=%q", r.code, r.stdout, r.stderr)
	}
	if !strings.Contains(r.stdout, soh269ReportField(report)) {
		t.Fatalf("stdout=%q; want the done line on the nested pointer report %s", r.stdout, report)
	}
	fields := strings.Split(strings.TrimRight(soh269Record(t, f), "\n"), "\t")
	if len(fields) != 3 || fields[0] != report || fields[2] != "keep: reuse nested pointer" {
		t.Fatalf("record fields=%q; want the nested pointer report path recorded", fields)
	}
}

// soh269ReportField is the "report" member of the settled wait JSON line for
// path: the path goes through the JSON encoder, so a Windows backslash is
// escaped exactly as the command prints it.
func soh269ReportField(path string) string {
	encoded, err := json.Marshal(path)
	if err != nil {
		panic(err)
	}
	return `"report":` + string(encoded)
}
