package wait

// SOH-725: --observe --any with two agents where the done report appears
// only after the wait has started. worker stays working in the fake hc;
// other is idle and its report lands mid-wait. The --any wait returns on
// other's report, names worker unwatched with its rearm, and settles
// nothing. Without --any the same wait returns only after worker's report
// also appears, with two done lines.

import (
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/djalmajr/soho/internal/core"
	"github.com/djalmajr/soho/internal/testutil/fakecli"
)

const observeOtherIdle = `{"address":"t9","name":"other","state":"live","turn":7,"reported":true,"status":{"state":"idle"}}`

// twoAgentObserveFixture is the fixture of
// TestObserveAnyReturnsOnTheFirstDone with the roles split between two
// agents: the observe fixture's worker report is removed so worker is
// still working in the fake hc, other is idle, and neither report exists
// yet. settled_grace is raised so the idle other cannot settle as
// settled-no-report before its delayed report lands, and
// report_working_max=0 makes worker's stable report final while its fake
// state stays working.
func twoAgentObserveFixture(t *testing.T) (*observeFixture, string) {
	t.Helper()
	o := newObserveFixture(t)
	o.ctx.Entries["settled_grace"] = core.ConfigEntry{Value: "45"}
	o.ctx.Entries["report_working_max"] = core.ConfigEntry{Value: "0"}
	roster := "# name\tpane\tkind\trole\tfamily\tcreated_pane\tcwd\tstarted\tmodel\tapprovals\troles\tlane\n" +
		"worker\tp0a\tclaude\timplementer\t\t\t\t\t\t\t\t\n" +
		"other\tp0b\tclaude\timplementer\t\t\t\t\t\t\t\t\n"
	if err := os.WriteFile(filepath.Join(o.sd, "agents.tsv"), []byte(roster), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Remove(o.report); err != nil {
		t.Fatal(err)
	}
	// newObserveFixture already installed the fake hc with worker idle as
	// its first rule; remove its binary link so the split roles below are
	// the first matching rules instead.
	for _, name := range []string{"hc", "hc.exe"} {
		if err := os.Remove(filepath.Join(o.bin, name)); err != nil && !os.IsNotExist(err) {
			t.Fatal(err)
		}
	}
	o.installHc(t,
		fakecli.Rule{Argv: []string{"get", "worker", "--json"}, Stdout: hcWakeWorking5},
		fakecli.Rule{Argv: []string{"get", "other", "--json"}, Stdout: observeOtherIdle},
		fakecli.Rule{Argv: []string{"read", "other", "--lines", "0", "--json"}, Stdout: `{"text":"command output"}`},
		fakecli.Rule{Argv: []string{"read", "other", "--lines", "20", "--json"}, Stdout: `{"text":"command output"}`},
		fakecli.Rule{Argv: []string{"read", "other", "--lines", "40", "--json"}, Stdout: `{"text":"command output"}`},
	)
	otherReport := filepath.Join(o.base, "other-report.md")
	if err := os.WriteFile(filepath.Join(o.sd, "last-report-other"), []byte(otherReport+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	return o, otherReport
}

// hcGetPolls counts the recorded fake hc `get <agent> --json` polls. It
// runs in the writer goroutine, so it never fails the test: a calls file
// that is missing or caught mid-write counts as no poll yet, and the next
// tick reads it again.
func hcGetPolls(o *observeFixture, agent string) int {
	calls, err := fakecli.ReadCalls(filepath.Join(o.bin, "hc.calls.jsonl"))
	if err != nil {
		return 0
	}
	n := 0
	for _, c := range calls {
		if len(c.Argv) == 3 && c.Argv[0] == "get" && c.Argv[1] == agent && c.Argv[2] == "--json" {
			n++
		}
	}
	return n
}

// writeReportsMidWait writes other's report once the wait has polled other
// at least twice, and — when alsoWorker — worker's report only after other
// reached done, signalled by the report-settled wait file its probe
// writes on the done poll, so worker's report cannot exist before other
// is done. The writer is joined through done after the wait returns; its
// deadline stays inside the wait's own timeout.
func writeReportsMidWait(t *testing.T, o *observeFixture, otherReport string, alsoWorker bool, done chan<- struct{}) {
	t.Helper()
	go func() {
		defer close(done)
		deadline := time.Now().Add(4 * time.Second)
		for time.Now().Before(deadline) {
			if hcGetPolls(o, "other") >= 2 {
				break
			}
			time.Sleep(5 * time.Millisecond)
		}
		if err := os.WriteFile(otherReport, []byte("# Report\n\nDone.\n"), 0o600); err != nil {
			t.Error(err)
			return
		}
		if !alsoWorker {
			return
		}
		settledMarker := filepath.Join(o.sd, "wait", "other.report-settled")
		for time.Now().Before(deadline) {
			if _, err := os.Stat(settledMarker); err == nil {
				break
			}
			time.Sleep(5 * time.Millisecond)
		}
		if err := os.WriteFile(o.report, []byte(observeReportBody), 0o600); err != nil {
			t.Error(err)
		}
	}()
}

// assertUnsettled reuses the observe fixture's settling check: no watcher
// markers, no metrics line and no report mirrored into the state dir.
func assertUnsettled(t *testing.T, o *observeFixture) {
	t.Helper()
	if got := o.markers(); len(got) != 0 {
		t.Fatalf("settling markers written: %v", got)
	}
	for _, suffix := range []string{"partial-warned", "env-warned", "metrics-recorded", "test-layers-warned", "finding-marks-warned", "review-responses-warned"} {
		if o.exists(filepath.Join(o.sd, "wait", "other."+suffix)) {
			t.Fatalf("settling marker other.%s written under --observe", suffix)
		}
	}
	if o.exists(filepath.Join(o.sd, "metrics.jsonl")) {
		t.Fatal("a metrics line was recorded under --observe")
	}
	if o.exists(filepath.Join(o.sd, "reports", o.stem+".md")) {
		t.Fatal("worker's report was mirrored into the state dir under --observe")
	}
}

func TestObserveAnyWithTwoAgentsReportAppearsMidWait(t *testing.T) {
	t.Run("any returns on other's mid-wait report", func(t *testing.T) {
		o, otherReport := twoAgentObserveFixture(t)
		done := make(chan struct{})
		writeReportsMidWait(t, o, otherReport, false, done)
		code, msg, out, stderr := o.cmd(t, "worker", "other", "--any", "--observe", "--timeout", "5000")
		<-done
		if code != 0 || msg != "" {
			t.Fatalf("code=%d msg=%q stderr=%q out=%q, want exit 0", code, msg, stderr, out)
		}
		lines := wakeJSONLines(t, out)
		if len(lines) != 2 {
			t.Fatalf("lines=%v, want other done + unwatched", lines)
		}
		if lines[0]["agent"] != "other" || lines[0]["status"] != "done" || lines[0]["report"] != otherReport || lines[0]["observe"] != true {
			t.Fatalf("done line %v, want other done at %s with observe true", lines[0], otherReport)
		}
		if got := stringsOf(lines[1]["unwatched"]); !reflect.DeepEqual(got, []string{"worker"}) {
			t.Fatalf("unwatched=%v, want [worker] (line %v)", got, lines[1])
		}
		if rearm, _ := lines[1]["rearm"].(string); rearm != "soho wait worker --wake --any --timeout 5000" {
			t.Fatalf("rearm=%q, want the worker rearm for this wait", rearm)
		}
		if !strings.Contains(out, `"unwatched":["worker"]`) {
			t.Fatalf("out %q does not name worker unwatched", out)
		}
		assertUnsettled(t, o)
	})

	t.Run("without any waits for both reports", func(t *testing.T) {
		o, otherReport := twoAgentObserveFixture(t)
		done := make(chan struct{})
		writeReportsMidWait(t, o, otherReport, true, done)
		code, msg, out, stderr := o.cmd(t, "worker", "other", "--observe", "--timeout", "5000")
		<-done
		if code != 0 || msg != "" {
			t.Fatalf("code=%d msg=%q stderr=%q out=%q, want exit 0", code, msg, stderr, out)
		}
		lines := wakeJSONLines(t, out)
		if len(lines) != 2 {
			t.Fatalf("lines=%v, want two done lines and no unwatched line", lines)
		}
		byAgent := map[string]map[string]any{}
		for _, line := range lines {
			agent, _ := line["agent"].(string)
			if _, dup := byAgent[agent]; dup {
				t.Fatalf("duplicate line for %s: %v", agent, lines)
			}
			if _, has := line["unwatched"]; has {
				t.Fatalf("unwatched line before both reports existed: %v", line)
			}
			byAgent[agent] = line
		}
		if line := byAgent["other"]; line["status"] != "done" || line["report"] != otherReport || line["observe"] != true {
			t.Fatalf("other line %v, want done at %s with observe true", line, otherReport)
		}
		if line := byAgent["worker"]; line["status"] != "done" || line["report"] != o.report || line["observe"] != true {
			t.Fatalf("worker line %v, want done at %s with observe true", line, o.report)
		}
		assertUnsettled(t, o)
	})
}
