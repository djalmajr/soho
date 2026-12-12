package wait

// SOH-560 consumer tests for the opt-in nested state report form
// <sd>/reports/<agent>/<name>: the acquired-source inspection settles on an
// authorized nested report exactly as it does on the flat one, a pointer
// alone never authorizes the nested read (a nested path under another
// worker's directory, a nested scratch path or a symlinked nested directory
// is unknown, never a settled report), the renamed-report lookup and the
// real wait loop consume the nested layout — an atomic `.part` publication
// settling the worker — and the restart-task brief derivation keeps state
// briefs under <sd>/briefs for both flat and nested state reports.

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/djalmajr/soho/internal/backend"
	"github.com/djalmajr/soho/internal/core"
	"github.com/djalmajr/soho/internal/platform"
	"github.com/djalmajr/soho/internal/taskreport"
	"github.com/djalmajr/soho/internal/testutil/fakecli"
)

// writeNestedFinalReport is writeFinalReport with the report under the
// worker's own nested state dir; the pointer and the report-working-final
// marker are the same records dispatch and wait leave behind.
func writeNestedFinalReport(t *testing.T, f statusViewFixture, agent string) string {
	t.Helper()
	report := filepath.Join(f.sd, "reports", agent, agent+"-final.md")
	if err := os.MkdirAll(filepath.Dir(report), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(report, []byte("final report\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(f.sd, "last-report-"+agent), []byte(report+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	info, err := os.Stat(report)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(f.sd, "wait", agent+".report-working-final"), []byte(reportIdentity(report, info)), 0o600); err != nil {
		t.Fatal(err)
	}
	return report
}

var nestedViewProbe = []fakecli.Rule{{Argv: []string{"agent", "get", "unused"}}}

const nestedViewRoster = "worker\tp1\tclaude\timplementer\tanthropic\t\t\t\tmodel-x\t\t\t\n"

// TestStatusViewSourceNestedReportDone: the final report in the worker's own
// nested state dir renders done with the report observed and no probe, and
// the command renders the same line — the nested form carries the same
// report authority as the flat one.
func TestStatusViewSourceNestedReportDone(t *testing.T) {
	f := newSourceViewFixture(t, nestedViewRoster, nestedViewProbe)
	report := writeNestedFinalReport(t, f.statusViewFixture, "worker")
	before := f.fixtureBefore(t)
	view := f.inspectWith(t, "worker")
	if view.State != "done" || view.TerminalState != "" || !view.ReportReady {
		t.Fatalf("nested view=%+v, want done / no terminal probe / report ready", view)
	}
	wantCalls(t, f.callLog(t))
	assertTreeUnchanged(t, "inspect", before, f.fixtureBefore(t))
	code, out, errOut := f.runStatus(t, []string{"worker"})
	if code != 0 || errOut != "" || !strings.HasPrefix(out, "worker\tdone\t"+report+"\t") {
		t.Fatalf("cmdstatus code=%d out=%q stderr=%q, want the nested done line", code, out, errOut)
	}
}

// TestStatusViewSourceNestedUnapproved: a pointer naming a nested path that
// is not the expected worker's own state dir — a peer's nested directory, a
// nested scratch path — authorizes nothing: the present file is not report
// evidence, the outcome is the conservative unknown and no probe runs. The
// pointer alone never makes a peer's nested report eligible.
func TestStatusViewSourceNestedUnapproved(t *testing.T) {
	// (a) The pointer names the same file name under another worker's dir.
	f := newSourceViewFixture(t, nestedViewRoster, nestedViewProbe)
	peer := filepath.Join(f.sd, "reports", "other", "worker-final.md")
	if err := os.MkdirAll(filepath.Dir(peer), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(peer, []byte("peer report\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(f.sd, "last-report-worker"), []byte(peer+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	view := f.inspectWith(t, "worker")
	if view.State != "unknown" || view.ReportReady {
		t.Fatalf("peer-nested view=%+v, want unknown with no report ready", view)
	}
	wantCalls(t, f.callLog(t))

	// (b) The nested shape exists only on the state branch: a scratch
	// reports/worker/name path is approved nowhere.
	f2 := newSourceViewFixture(t, nestedViewRoster, nestedViewProbe)
	scratchNested := filepath.Join(f2.tmp, "soho", "ws", "reports", "worker", "worker-final.md")
	if err := os.MkdirAll(filepath.Dir(scratchNested), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(scratchNested, []byte("scratch nested\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(f2.sd, "last-report-worker"), []byte(scratchNested+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	view = f2.inspectWith(t, "worker")
	if view.State != "unknown" || view.ReportReady {
		t.Fatalf("nested-scratch view=%+v, want unknown with no report ready (no nested scratch form)", view)
	}
	wantCalls(t, f2.callLog(t))

	// (c) The nested state directory is a symlink: the confined walk
	// refuses the linked component — an error distinct from absence — so
	// the evidence is unsafe, never the linked report's bytes.
	f3 := newSourceViewFixture(t, nestedViewRoster, nestedViewProbe)
	outside := t.TempDir()
	if err := os.WriteFile(filepath.Join(outside, "worker-final.md"), []byte("outside\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Join(f3.sd, "reports"), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(outside, filepath.Join(f3.sd, "reports", "worker")); err != nil {
		t.Skipf("the test user cannot create symlinks: %v", err)
	}
	linked := filepath.Join(f3.sd, "reports", "worker", "worker-final.md")
	if err := os.WriteFile(filepath.Join(f3.sd, "last-report-worker"), []byte(linked+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	view = f3.inspectWith(t, "worker")
	if view.State != "unknown" || view.ReportReady {
		t.Fatalf("linked-nested view=%+v, want unknown with no report ready", view)
	}
	wantCalls(t, f3.callLog(t))
}

// TestStatusViewSourceNestedAbsentNormal: an absent report at the nested
// state path is the ordinary absence — the usual working state with the
// probe, not the conservative unknown, and no scratch mirror is fabricated
// on the state branch.
func TestStatusViewSourceNestedAbsentNormal(t *testing.T) {
	f := newSourceViewFixture(t, nestedViewRoster, []fakecli.Rule{
		{Argv: []string{"agent", "get", "worker"}, Stdout: `{"result":{"agent":{"agent_status":"working"}}}`},
		{Argv: []string{"agent", "list"}, Stdout: `{"result":{"agents":[]}}`},
		{Argv: []string{"agent", "read", "worker", "--source", "visible"}, Stdout: "Busy on the task 30%\n"},
	})
	nested := filepath.Join(f.sd, "reports", "worker", "worker-final.md")
	if err := os.MkdirAll(filepath.Dir(nested), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(f.sd, "last-report-worker"), []byte(nested+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	view := f.inspectWith(t, "worker")
	if view.State != "working" || view.TerminalState != "working" || view.ReportReady {
		t.Fatalf("absent-nested view=%+v, want the usual working state", view)
	}
}

// TestResolveRenamedReportNestedOwnDir: the dispatched report sits in the
// worker's own nested dir; a renamed report written after the dispatch in
// that same dir is taken, while a fresh candidate in the flat reports dir
// (another dir now) and one in a peer's nested dir are out of reach, and a
// `.part` publication file is never a candidate.
func TestResolveRenamedReportNestedOwnDir(t *testing.T) {
	sd := t.TempDir()
	dir := filepath.Join(sd, "reports", "worker")
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	expected := filepath.Join(dir, "worker-dispatched.md")
	pointer := filepath.Join(sd, "last-report-worker")
	if err := os.WriteFile(pointer, []byte(expected+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	peerDir := filepath.Join(sd, "reports", "other")
	for path, body := range map[string]string{
		filepath.Join(dir, "worker-20261211T133458.md"):           "# own rename\n",
		filepath.Join(sd, "reports", "worker-20261211T133503.md"): "# flat sibling\n",
		filepath.Join(peerDir, "worker-20261211T133504.md"):       "# peer dir\n",
		filepath.Join(dir, "worker-staged.md.part"):               "# publication in progress\n",
	} {
		if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, []byte(body), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	info, err := os.Stat(pointer)
	if err != nil {
		t.Fatal(err)
	}
	later := info.ModTime().Add(time.Second)
	for _, path := range []string{
		filepath.Join(dir, "worker-20261211T133458.md"),
		filepath.Join(sd, "reports", "worker-20261211T133503.md"),
		filepath.Join(peerDir, "worker-20261211T133504.md"),
	} {
		if err := os.Chtimes(path, later, later); err != nil {
			t.Fatal(err)
		}
	}
	report, warn := resolveRenamedReport(sd, "worker", expected, platform.Env{})
	if report != filepath.Join(dir, "worker-20261211T133458.md") {
		t.Fatalf("report=%q, want the rename inside the worker's own nested dir", report)
	}
	if !strings.Contains(warn, expected) {
		t.Fatalf("warning %q, want one naming the dispatched nested path", warn)
	}
}

// TestNestedAtomicReportWaitEndToEnd runs the real wait loop on the nested
// layout: the pointer names the nested final path, a `.part` staging file
// holds the draft while the worker's background task runs, and the atomic
// rename onto the pointer's path is what settles the wait — done, exit 0,
// the nested report observed, never settled-no-report.
func TestNestedAtomicReportWaitEndToEnd(t *testing.T) {
	f := newBackgroundFixture(t, backgroundShellScreen, claudePattern(t))
	platform.Now = time.Now
	f.ctx.Entries["settled_grace"] = core.ConfigEntry{Value: "0"}
	f.env["HERDR_WORKSPACE_ID"] = "ws"
	dir := filepath.Join(f.sd, "reports", "worker")
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	final := filepath.Join(dir, "worker-20261202T000000.md")
	if err := os.WriteFile(filepath.Join(f.sd, "last-report-worker"), []byte(final+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	part := final + ".part"
	if err := os.WriteFile(part, []byte("# Report\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	done := make(chan struct{})
	go func() {
		defer close(done)
		// Publish once the wait has announced the background task, so a
		// slow runner cannot end the wait settled-no-report first; a
		// notice that never comes still publishes after 15 s.
		deadline := time.Now().Add(15 * time.Second)
		for time.Now().Before(deadline) {
			if raw, err := os.ReadFile(f.friction); err == nil && strings.Contains(string(raw), "background task still running") {
				break
			}
			time.Sleep(20 * time.Millisecond)
		}
		_ = os.Rename(part, final)
	}()
	code, out := f.waitForRun(t, 20000)
	<-done
	if code != 0 {
		t.Fatalf("code=%d out=%q, want exit 0 on the nested atomic publication", code, out)
	}
	if strings.Contains(out, "settled-no-report") {
		t.Fatalf("wait JSON = %q, want the nested publication to settle the wait", out)
	}
	var doneLine map[string]any
	for _, line := range strings.Split(out, "\n") {
		if strings.TrimSpace(line) == "" {
			continue
		}
		var m map[string]any
		if err := json.Unmarshal([]byte(line), &m); err != nil {
			t.Fatalf("decode wait line %q: %v", line, err)
		}
		if m["status"] == "done" {
			doneLine = m
		}
	}
	if doneLine == nil {
		t.Fatalf("wait JSON = %q, want a done line", out)
	}
	if doneLine["report"] != final {
		t.Fatalf("done line = %v, want the exact nested report path %q", doneLine, final)
	}
}

// TestInspectRestartTaskNestedCurrent: the restart-task brief derivation
// keeps the state brief under the session briefs dir for both the flat and
// the nested state form of the expected worker; a scratch current keeps its
// sibling .brief.md artifact, and a nested current under another worker's
// dir (not a state form of this worker) takes the same conservative scratch
// treatment.
func TestInspectRestartTaskNestedCurrent(t *testing.T) {
	boot := time.Now().Add(-time.Hour)
	stamp := "worker-20260101T000000"
	env := platform.Env{}
	for _, tc := range []struct {
		name    string
		current func(t *testing.T, sd string) string
		brief   func(t *testing.T, sd, current string) string
	}{
		{
			name: "flat state",
			current: func(t *testing.T, sd string) string {
				return filepath.Join(sd, "reports", stamp+".md")
			},
			brief: func(t *testing.T, sd, current string) string {
				return filepath.Join(sd, "briefs", stamp+".md")
			},
		},
		{
			name: "own nested state",
			current: func(t *testing.T, sd string) string {
				return filepath.Join(sd, "reports", "worker", stamp+".md")
			},
			brief: func(t *testing.T, sd, current string) string {
				return filepath.Join(sd, "briefs", stamp+".md")
			},
		},
		{
			name: "scratch",
			current: func(t *testing.T, sd string) string {
				return filepath.Join(t.TempDir(), "soho", "ws", "reports", stamp+".md")
			},
			brief: func(t *testing.T, sd, current string) string {
				return filepath.Join(filepath.Dir(current), stamp+".brief.md")
			},
		},
		{
			name: "peer nested state",
			current: func(t *testing.T, sd string) string {
				return filepath.Join(sd, "reports", "other", stamp+".md")
			},
			brief: func(t *testing.T, sd, current string) string {
				return filepath.Join(filepath.Dir(current), stamp+".brief.md")
			},
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			sd := t.TempDir()
			if err := os.WriteFile(filepath.Join(sd, "agents.tsv"), []byte("worker\tp0a\tclaude\timplementer\t\t\t\t\t\t\t\t\n"), 0o600); err != nil {
				t.Fatal(err)
			}
			current := tc.current(t, sd)
			pointer := `{"version":1,"task_report":"` + jsonEscape(current) + `","current":"` + jsonEscape(current) + `","history":[]}`
			if err := os.WriteFile(taskreport.TaskReportPointerPath(sd, "worker"), []byte(pointer), 0o600); err != nil {
				t.Fatal(err)
			}
			task := inspectRestartTask("worker", sd, boot, backend.New(env), &stateProbe{State: "idle"})
			if task.Code != 0 {
				t.Fatalf("task=%+v, want code 0 for an interrupted pre-boot dispatch", task)
			}
			if want := tc.brief(t, sd, current); task.Brief != want {
				t.Fatalf("brief=%q, want %q", task.Brief, want)
			}
		})
	}
}

// jsonEscape quotes a path for the hand-built pointer JSON (test paths are
// plain, so only the quotes need escaping).
func jsonEscape(path string) string {
	return strings.ReplaceAll(path, `\`, `\\`)
}
