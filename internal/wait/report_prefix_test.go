package wait

// SOH-674: two live agents whose names share a prefix, `worker` and
// `worker-2`, each write their report under a different name than the one
// dispatch published. isRenamedReportName must refuse `worker-2-<stamp>.md`
// as a report of `worker`: it is worker-2's report, and worker-2's is the
// newer one. A wait for either agent settles on that agent's own renamed
// report and never on the prefix-sharing peer's.

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/djalmajr/soho/internal/testutil/fakecli"
)

const (
	hcWakeIdleWorker2 = `{"address":"t8","name":"worker-2","state":"live","turn":7,"reported":true,"status":{"state":"idle"}}`
)

// reportPrefixFixture lays out the hc fixture with both prefix-sharing
// agents live on the roster, each pointer naming a dispatched report that
// was never written, and each agent's own stamp-named report standing in
// the shared reports dir after its dispatch instant. worker-2's report is
// the newer of the two.
func reportPrefixFixture(t *testing.T) (*wakeFixture, string, string) {
	t.Helper()
	f := newHcWakeFixture(t, "1", "none")
	roster := "# name\tpane\tkind\trole\tfamily\tcreated_pane\tcwd\tstarted\tmodel\tapprovals\troles\tlane\n" +
		"worker\tp0a\tclaude\timplementer\t\t\t\t\t\t\t\t\n" +
		"worker-2\tp0b\tclaude\timplementer\t\t\t\t\t\t\t\t\n"
	if err := os.WriteFile(filepath.Join(f.sd, "agents.tsv"), []byte(roster), 0o600); err != nil {
		t.Fatal(err)
	}
	f.installHc(t,
		fakecli.Rule{Argv: []string{"get", "worker", "--json"}, Stdout: hcWakeIdle7},
		fakecli.Rule{Argv: []string{"get", "worker-2", "--json"}, Stdout: hcWakeIdleWorker2},
		fakecli.Rule{Argv: []string{"read", "worker-2", "--lines", "0", "--json"}, Stdout: `{"text":"command output"}`},
		fakecli.Rule{Argv: []string{"read", "worker-2", "--lines", "20", "--json"}, Stdout: `{"text":"command output"}`},
		fakecli.Rule{Argv: []string{"read", "worker-2", "--lines", "40", "--json"}, Stdout: `{"text":"command output"}`},
	)
	dir := filepath.Join(f.sd, "reports")
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	dispatched := time.Unix(1700000000, 0)
	workerReport := filepath.Join(dir, "worker-20261211T133458.md")
	worker2Report := filepath.Join(dir, "worker-2-20261211T133459.md")
	for agent, expected := range map[string]string{
		"worker":   filepath.Join(dir, "worker-dispatched.md"),
		"worker-2": filepath.Join(dir, "worker-2-dispatched.md"),
	} {
		pointer := filepath.Join(f.sd, "last-report-"+agent)
		if err := os.WriteFile(pointer, []byte(expected+"\n"), 0o600); err != nil {
			t.Fatal(err)
		}
		if err := os.Chtimes(pointer, dispatched, dispatched); err != nil {
			t.Fatal(err)
		}
	}
	for path, after := range map[string]time.Duration{workerReport: time.Second, worker2Report: 2 * time.Second} {
		if err := os.WriteFile(path, []byte("# Report\n\nDone.\n"), 0o600); err != nil {
			t.Fatal(err)
		}
		at := dispatched.Add(after)
		if err := os.Chtimes(path, at, at); err != nil {
			t.Fatal(err)
		}
	}
	return &wakeFixture{hcWakeFixture: f}, workerReport, worker2Report
}

// TestReportPrefixNameRefusesThePeersReport pins the name check itself:
// the stamp of agent worker-2 sits at a different fixed position than the
// stamp of agent worker, so each agent's own name passes only for itself.
func TestReportPrefixNameRefusesThePeersReport(t *testing.T) {
	if isRenamedReportName("worker-2-20261211T133459.md", "worker") {
		t.Fatal("worker-2-<stamp>.md accepted as a renamed report of worker")
	}
	if !isRenamedReportName("worker-20261211T133458.md", "worker") {
		t.Fatal("worker-<stamp>.md refused as a renamed report of worker")
	}
	if !isRenamedReportName("worker-2-20261211T133459.md", "worker-2") {
		t.Fatal("worker-2-<stamp>.md refused as a renamed report of worker-2")
	}
	if isRenamedReportName("worker-20261211T133458.md", "worker-2") {
		t.Fatal("worker-<stamp>.md accepted as a renamed report of worker-2")
	}
}

// TestReportPrefixWaitSettlesOnTheOwnReport runs the real wait for each
// agent: worker settles on its own older renamed report although
// worker-2's newer report stands beside it, and worker-2 settles on its
// own.
func TestReportPrefixWaitSettlesOnTheOwnReport(t *testing.T) {
	cases := []struct {
		agent string
		want  func(worker, worker2 string) string
		peer  func(worker, worker2 string) string
	}{
		{"worker", func(w, _ string) string { return w }, func(_, w2 string) string { return filepath.Base(w2) }},
		{"worker-2", func(_, w2 string) string { return w2 }, func(w, _ string) string { return filepath.Base(w) }},
	}
	for _, tc := range cases {
		t.Run(tc.agent, func(t *testing.T) {
			f, workerReport, worker2Report := reportPrefixFixture(t)
			code, msg, out, stderr := f.cmd(t, tc.agent, "--timeout", "5000")
			if code != 0 || msg != "" {
				t.Fatalf("code=%d msg=%q stderr=%q out=%q, want done / exit 0", code, msg, stderr, out)
			}
			line := wakeJSON(t, out)
			want := tc.want(workerReport, worker2Report)
			if line["agent"] != tc.agent || line["status"] != "done" || line["report"] != want {
				t.Fatalf("line %v, want agent=%s status=done report=%s", line, tc.agent, want)
			}
			if strings.Contains(out, tc.peer(workerReport, worker2Report)) {
				t.Fatalf("out %q names the peer report %s", out, tc.peer(workerReport, worker2Report))
			}
		})
	}
}
