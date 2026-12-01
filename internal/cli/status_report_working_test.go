package cli

import (
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/djalmajr/soho/internal/platform"
	"github.com/djalmajr/soho/internal/testutil/fakecli"
)

func TestWaitStatusReportWorking(t *testing.T) {
	row := "worker\tp0a\tclaude\timplementer\t\t\t\t\t\t\t\t\n"
	f := newWaitStatusFixture(t, row, []fakecli.Rule{{Argv: []string{"agent", "get", "worker"}, Stdout: `{"result":{"agent":{"agent_status":"working"}}}`}})
	for _, key := range []string{"HOME", "USERPROFILE", "XDG_CONFIG_HOME", "TMPDIR"} {
		f.env[key] = t.TempDir()
	}
	report := filepath.Join(t.TempDir(), "report.md")
	if err := os.WriteFile(report, []byte("partial report"), 0600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(f.state, "last-report-worker"), []byte(report+"\n"), 0600); err != nil {
		t.Fatal(err)
	}
	code, out, stderr := f.run(t, "worker")
	if code != 0 || !strings.Contains(out, "worker\tworking\t"+report) || !strings.Contains(out, "report draft: pane working") || stderr != "" {
		t.Fatalf("status code=%d out=%s stderr=%s", code, out, stderr)
	}
	calls, err := fakecli.ReadCallsForConfig(filepath.Join(f.bin, "herdr.json"))
	if err != nil || len(calls) == 0 || strings.Join(calls[0].Argv, " ") != "agent get worker" {
		t.Fatalf("status did not query the pane: calls=%v err=%v", calls, err)
	}
	if _, err := os.Stat(filepath.Join(f.state, "wait", "worker.report-stable-at")); !os.IsNotExist(err) {
		t.Fatalf("status created a stability clock: %v", err)
	}
	code, out, stderr = f.runWait(t, "worker", "--timeout", "100")
	if code != 9 || !strings.Contains(out, `"status":"timeout"`) || !strings.Contains(out, `"state":"pending"`) {
		t.Fatalf("wait code=%d out=%s stderr=%s", code, out, stderr)
	}
	f.env["SOHO_REPORT_WORKING_MAX"] = "0"
	code, out, stderr = f.runWait(t, "worker", "--timeout", "1000")
	if code != 0 || !strings.Contains(out, `"status":"done"`) {
		t.Fatalf("disabled wait code=%d out=%s stderr=%s", code, out, stderr)
	}
}

// TestStatusWaitParityAtCompleteReportGrace (SOH-529 F1): `status` and
// `wait` must give one answer for a complete, byte-stable report whose pane
// still shows working once settled_grace has passed. `wait` settles it on the
// grace; `status` (read-only) must report it final too, not a draft, before
// any wait has written the settlement markers.
func TestStatusWaitParityAtCompleteReportGrace(t *testing.T) {
	row := "worker\tp0a\tclaude\treviewer\t\t\t\t\t\t\t\t\n"
	f := newWaitStatusFixture(t, row, []fakecli.Rule{{Argv: []string{"agent", "get", "worker"}, Stdout: `{"result":{"agent":{"agent_status":"working"}}}`}})
	for _, key := range []string{"HOME", "USERPROFILE", "XDG_CONFIG_HOME", "TMPDIR"} {
		f.env[key] = t.TempDir()
	}
	report := filepath.Join(t.TempDir(), "report.md")
	if err := os.WriteFile(report, []byte("findings: 0 (P0 0, P1 0, P2 0, P3 0) | verdict: pass\n\n## Items\n- [done] gate passes\n"), 0600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(f.state, "last-report-worker"), []byte(report+"\n"), 0600); err != nil {
		t.Fatal(err)
	}
	old := platform.Now
	clock := time.Unix(2_000_000_000, 0)
	platform.Now = func() time.Time { r := clock; clock = clock.Add(time.Second); return r }
	t.Cleanup(func() { platform.Now = old })
	// Arm the stability clock the ordinary way: one bounded wait pass.
	if code, out, stderr := f.runWait(t, "worker", "--timeout", "10000"); code != 9 {
		t.Fatalf("arming wait code=%d, want 9 (timeout): out=%q stderr=%q", code, out, stderr)
	}
	raw, err := os.ReadFile(filepath.Join(f.state, "wait", "worker.report-stable-at"))
	if err != nil {
		t.Fatalf("no stability clock after the first wait: %v", err)
	}
	at, err := strconv.ParseInt(strings.Fields(string(raw))[0], 10, 64)
	if err != nil {
		t.Fatal(err)
	}
	// Move to settled_grace + 1 s from the stable observation. The clock keeps
	// its one-second step so a pending answer still ends the wait at its
	// deadline instead of hanging on a frozen clock.
	clock = time.Unix(at+46, 0)
	sCode, sOut, sErr := f.run(t, "worker")
	wCode, wOut, wErr := f.runWait(t, "worker", "--timeout", "1000")
	statusDone := sCode == 0 && strings.Contains(sOut, "worker\tdone\t"+report+"\t") && !strings.Contains(sOut, "report draft")
	waitDone := wCode == 0 && strings.Contains(wOut, `"status":"done"`)
	if !statusDone || !waitDone {
		t.Fatalf("status/wait parity at the grace: status_done=%v wait_done=%v\nstatus: code=%d out=%q stderr=%q\nwait:   code=%d out=%q stderr=%q", statusDone, waitDone, sCode, sOut, sErr, wCode, wOut, wErr)
	}
	if !strings.Contains(wErr, "complete report stable for") || !strings.Contains(wErr, "while the terminal still shows working") {
		t.Fatalf("wait did not name the grace reason at settle: stderr=%q", wErr)
	}
}

func TestStatusReportWorkingNowrite(t *testing.T) {
	nr := newNowriteReads(t, true)
	bin := t.TempDir()
	if _, err := fakecli.Install(t, bin, "herdr", []fakecli.Rule{{Argv: []string{"agent", "get", "worker"}, Stdout: `{"result":{"agent":{"agent_status":"working"}}}`}}); err != nil {
		t.Fatal(err)
	}
	nr.f.env["PATH"], nr.f.env["SOHO_FAKECLI_CONFIG"] = bin, bin
	code, out, stderr := nr.runNowrite(t, "status", "worker")
	if code != 0 || !strings.Contains(out, "worker\tworking\t"+nr.report) || !strings.Contains(out, "report draft: pane working") || stderr != "" {
		t.Fatalf("code=%d out=%s stderr=%s", code, out, stderr)
	}
}

// The review probe uses separate public waits, with time advancing between
// them while the same report and the same working pane remain in place.
func TestReview486RepeatedWaitCap(t *testing.T) {
	f, report := repeatedReportWaitFixture(t)
	clock := time.Unix(2_000_000_000, 0)
	old := platform.Now
	platform.Now = func() time.Time { r := clock; clock = clock.Add(time.Second); return r }
	t.Cleanup(func() { platform.Now = old })
	code, out, stderr := f.runWait(t, "worker", "--timeout", "10000")
	timer := filepath.Join(f.state, "wait", "worker.report-stable-at")
	first, err := os.ReadFile(timer)
	if err != nil || code != 9 {
		t.Fatalf("first wait code=%d out=%s stderr=%s timer=%q err=%v", code, out, stderr, first, err)
	}
	var at int64
	if _, err := fmt.Sscan(string(first), &at); err != nil {
		t.Fatal(err)
	}
	clock = time.Unix(at+601, 0)
	code, out, stderr = f.runWait(t, "worker", "--timeout", "10000")
	t.Logf("same report %s, pane continuously working; timer=%q second wait starts=%d code=%d out=%q stderr=%q", report, first, at+601, code, out, stderr)
	if code != 0 || !strings.Contains(out, `"status":"done"`) || !strings.Contains(stderr, "treating the report as final") {
		t.Fatal("a new wait reset the unchanged report's clock")
	}
	if _, err := os.Stat(timer); !os.IsNotExist(err) {
		t.Fatalf("done left timer: %v", err)
	}
	// A third wait must keep the completed result despite clearing worker.size.
	code, out, stderr = f.runWait(t, "worker", "--timeout", "10000")
	if code != 0 || !strings.Contains(out, `"status":"done"`) || stderr != "" {
		t.Fatalf("latched wait code=%d out=%s stderr=%s", code, out, stderr)
	}
}

func repeatedReportWaitFixture(t *testing.T) (*waitStatusFixture, string) {
	t.Helper()
	f := newWaitStatusFixture(t, "worker\tp0a\tclaude\timplementer\t\t\t\t\t\t\t\t\n", []fakecli.Rule{{Argv: []string{"agent", "get", "worker"}, Stdout: `{"result":{"agent":{"agent_status":"working"}}}`}})
	for _, key := range []string{"HOME", "USERPROFILE", "XDG_CONFIG_HOME", "TMPDIR"} {
		f.env[key] = t.TempDir()
	}
	report := filepath.Join(t.TempDir(), "report.md")
	if err := os.WriteFile(report, []byte("report body"), 0600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(f.state, "last-report-worker"), []byte(report+"\n"), 0600); err != nil {
		t.Fatal(err)
	}
	return f, report
}

func TestReportChangedBetweenWaits(t *testing.T) {
	for _, change := range []string{"size", "same size new mtime", "path"} {
		t.Run(change, func(t *testing.T) {
			f, report := repeatedReportWaitFixture(t)
			clock := time.Unix(2_000_000_000, 0)
			old := platform.Now
			platform.Now = func() time.Time { r := clock; clock = clock.Add(time.Second); return r }
			t.Cleanup(func() { platform.Now = old })
			code, out, stderr := f.runWait(t, "worker", "--timeout", "10000")
			if code != 9 {
				t.Fatalf("first wait code=%d out=%s stderr=%s", code, out, stderr)
			}
			timer := filepath.Join(f.state, "wait", "worker.report-stable-at")
			first, err := os.ReadFile(timer)
			if err != nil {
				t.Fatal(err)
			}
			var at int64
			if _, err := fmt.Sscan(string(first), &at); err != nil {
				t.Fatal(err)
			}
			info, err := os.Stat(report)
			if err != nil {
				t.Fatal(err)
			}
			switch change {
			case "size":
				if err := os.WriteFile(report, []byte("a report with more bytes"), 0600); err != nil {
					t.Fatal(err)
				}
			case "same size new mtime":
				if err := os.WriteFile(report, []byte("new content"), 0600); err != nil {
					t.Fatal(err)
				}
				if err := os.Chtimes(report, info.ModTime().Add(time.Second), info.ModTime().Add(time.Second)); err != nil {
					t.Fatal(err)
				}
				changed, err := os.Stat(report)
				if err != nil || changed.Size() != info.Size() || changed.ModTime().Equal(info.ModTime()) {
					t.Fatalf("mtime fixture old=%v new=%v err=%v", info, changed, err)
				}
			case "path":
				next := filepath.Join(t.TempDir(), "report.md")
				raw, err := os.ReadFile(report)
				if err != nil {
					t.Fatal(err)
				}
				if err := os.WriteFile(next, raw, 0600); err != nil {
					t.Fatal(err)
				}
				if err := os.Chtimes(next, info.ModTime(), info.ModTime()); err != nil {
					t.Fatal(err)
				}
				if err := os.WriteFile(filepath.Join(f.state, "last-report-worker"), []byte(next+"\n"), 0600); err != nil {
					t.Fatal(err)
				}
			}
			clock = time.Unix(at+601, 0)
			code, out, stderr = f.runWait(t, "worker", "--timeout", "10000")
			second, err := os.ReadFile(timer)
			var nextAt int64
			if err != nil {
				t.Fatal(err)
			}
			if _, err := fmt.Sscan(string(second), &nextAt); err != nil {
				t.Fatal(err)
			}
			if code != 9 || !strings.Contains(out, `"state":"pending"`) || strings.Contains(stderr, "treating the report as final") || nextAt < at+601 {
				t.Fatalf("change=%s code=%d out=%s stderr=%s old timer=%q new timer=%q", change, code, out, stderr, first, second)
			}
			clock = time.Unix(nextAt+601, 0)
			code, out, stderr = f.runWait(t, "worker", "--timeout", "10000")
			if code != 0 || !strings.Contains(out, `"status":"done"`) || !strings.Contains(stderr, "treating the report as final") {
				t.Fatalf("new stable report code=%d out=%s stderr=%s", code, out, stderr)
			}
		})
	}
}
