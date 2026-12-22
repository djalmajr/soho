package cli

import (
	"bytes"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/djalmajr/soho/internal/core"
	"github.com/djalmajr/soho/internal/platform"
	"github.com/djalmajr/soho/internal/testutil"
	"github.com/djalmajr/soho/internal/testutil/fakecli"
)

// newRosterLossFixture builds a state dir with one live worker and three
// finished reviewers. The gate, when nonempty, pauses R1's pane close so a
// test can change the roster read permissions at the release boundary.
func newRosterLossFixture(t *testing.T, gate string) (*releaseFixture, []string) {
	t.Helper()
	f := soh269AcceptFixture(t, "idle", true)
	reviewers := []string{"R1", "R2", "R3"}

	var roster strings.Builder
	roster.WriteString("# header\n")
	roster.WriteString(releaseRow("worker", "p-worker", "1", "implementer", false, f.cwd) + "\n")
	for _, name := range reviewers {
		roster.WriteString(releaseRow(name, "p-"+name, "1", "reviewer", false, f.cwd) + "\n")
		addReleaseReport(t, f.state, name, false)
	}
	if err := os.WriteFile(filepath.Join(f.state, "agents.tsv"), []byte(roster.String()), 0o600); err != nil {
		t.Fatal(err)
	}

	rules := []fakecli.Rule{}
	for _, name := range append([]string{"worker"}, reviewers...) {
		pane := "p-" + name
		if name == "worker" {
			pane = "p-worker"
		}
		closeRule := fakecli.Rule{Argv: []string{"pane", "close", pane}}
		if name == "R1" && gate != "" {
			closeRule.WaitFile = gate
		}
		rules = append(rules,
			fakecli.Rule{Argv: []string{"agent", "get", name}, Stdout: `{"result":{"agent":{"name":"` + name + `","agent_status":"idle"}}}`},
			fakecli.Rule{Argv: []string{"agent", "read", name}, ArgvPrefix: true, Stdout: "done\n"},
			closeRule,
			fakecli.Rule{Argv: []string{"pane", "report-metadata", pane, "--source", "soho", "--clear-title"}},
		)
	}
	rules = append(rules,
		fakecli.Rule{Argv: []string{"pane", "list", "--workspace", "ws"}, Stdout: `{"result":{"panes":[]}}`},
		fakecli.Rule{Argv: []string{"tab", "get", "t1"}, Stdout: `{"result":{"tab":{"label":"old"}}}`},
		fakecli.Rule{Argv: []string{"tab", "rename", "t1", "herd"}},
	)
	fakeDir := t.TempDir()
	if _, err := fakecli.Install(t, fakeDir, "herdr", rules); err != nil {
		t.Fatal(err)
	}
	f.env = withFakeCLI(f.env, fakeDir)
	f.configFile = filepath.Join(fakeDir, "herdr.json")
	return f, reviewers
}

func waitForRosterLossCall(t *testing.T, f *releaseFixture, argv ...string) {
	t.Helper()
	deadline := time.Now().Add(10 * time.Second)
	for {
		calls, err := fakecli.ReadCallsForConfig(f.configFile)
		if err == nil {
			for _, call := range calls {
				if strings.Join(call.Argv, "\x00") == strings.Join(argv, "\x00") {
					return
				}
			}
		} else if !os.IsNotExist(err) {
			t.Fatal(err)
		}
		if time.Now().After(deadline) {
			t.Fatalf("fake call %q did not arrive", argv)
		}
		time.Sleep(10 * time.Millisecond)
	}
}

// TestRosterLossSequentialAcceptKeepsLiveWorker drives the real accept
// command for three finished reviewers while an unrelated worker remains
// live.
func TestRosterLossSequentialAcceptKeepsLiveWorker(t *testing.T) {
	f, reviewers := newRosterLossFixture(t, "")
	f.env["SOHO_REGRID"] = "on"
	for _, name := range reviewers {
		r := f.runCommand(t, "accept", name)
		if r.code != 0 {
			t.Fatalf("accept %s exit=%d stdout=%q stderr=%q", name, r.code, r.stdout, r.stderr)
		}
	}
	want := releaseRow("worker", "p-worker", "1", "implementer", false, f.cwd)
	if got := core.RosterLine(f.state, "worker"); got != want {
		t.Fatalf("live worker row changed or was lost: got %q want %q", got, want)
	}
	raw, err := os.ReadFile(filepath.Join(f.state, "released-panes.tsv"))
	if err == nil && strings.Contains(string(raw), "worker\t") {
		t.Fatalf("live worker was recorded as released: %q", raw)
	} else if err != nil && !os.IsNotExist(err) {
		t.Fatal(err)
	}
}

// TestRosterLossAcceptUnreadableRosterKeepsLiveWorker puts the roster read
// denial at the exact release boundary. The old legacy reader turned that
// error into an empty snapshot and erased the unrelated live row.
func TestRosterLossAcceptSettlesMovedRowFromTaskReport(t *testing.T) {
	f := newOrphanReleaseFixture(t,
		`[{"name":"worker","pane_id":"p-worker","agent_status":"idle"}]`,
		`[{"pane_id":"p-worker"}]`, "",
		[]string{releasedRow("worker", "p-worker")},
		[]fakecli.Rule{
			{Argv: []string{"agent", "get", "worker"}, Stdout: `{"result":{"agent":{"name":"worker","agent_status":"idle"}}}`},
			{Argv: []string{"pane", "get", "p-worker"}, Stdout: `{"result":{"pane":{"pane_id":"p-worker"}}}`},
			{Argv: []string{"pane", "close", "p-worker"}},
			{Argv: []string{"pane", "report-metadata", "p-worker", "--source", "soho", "--clear-title"}},
		})
	f.env["SOHO_REPORT_WORKING_MAX"] = "0"
	report := filepath.Join(f.state, "reports", "worker.md")
	if err := os.MkdirAll(filepath.Dir(report), 0o700); err != nil {
		t.Fatal(err)
	}
	body := "# Report\n\n## Files changed\n- internal/core/state.go: fixed\n"
	if err := os.WriteFile(report, []byte(body), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(core.LastReportPath(f.state, "worker"), []byte(report+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	pointer, err := json.Marshal(map[string]any{
		"version": 1, "task_report": report, "current": report, "history": []string{}, "role": "implementer",
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(f.state, "task-report-worker.json"), pointer, 0o600); err != nil {
		t.Fatal(err)
	}
	core.RosterRemove(f.state, "worker")
	r := f.runCommand(t, "accept", "worker")
	if r.code != 0 || !strings.Contains(r.stdout, `"status":"done"`) || !strings.Contains(r.stdout, "released worker") {
		t.Fatalf("accept exit=%d stdout=%q stderr=%q; want the complete report settled and the released orphan closed", r.code, r.stdout, r.stderr)
	}
}

func TestReleaseUnreadableReleasedPanesKeepsRosterRow(t *testing.T) {
	f := newOrphanReleaseFixture(t,
		`[{"name":"worker","pane_id":"p-worker","agent_status":"idle"}]`,
		`[{"pane_id":"p-worker"}]`, "", nil, []fakecli.Rule{
			{Argv: []string{"agent", "get", "worker"}, Stdout: `{"result":{"agent":{"name":"worker","agent_status":"idle"}}}`},
			{Argv: []string{"pane", "report-metadata", "p-worker", "--source", "soho", "--clear-title"}},
			{Argv: []string{"tab", "get", "t1"}, Stdout: `{"result":{"tab":{"label":"old"}}}`},
			{Argv: []string{"tab", "rename", "t1", "herd"}},
		})
	addReleaseReport(t, f.state, "worker", false)
	rosterPath := filepath.Join(f.state, "agents.tsv")
	registryPath := filepath.Join(f.state, "released-panes.tsv")
	rosterBefore, err := os.ReadFile(rosterPath)
	if err != nil {
		t.Fatal(err)
	}
	registryBefore, err := os.ReadFile(registryPath)
	if err != nil {
		t.Fatal(err)
	}
	deny := testutil.DenyFileReads(t, registryPath)
	oldOut, oldErr := platform.Stdout, platform.Stderr
	var out, errOut bytes.Buffer
	platform.Stdout, platform.Stderr = &out, &errOut
	code := 0
	var recovered any
	func() {
		defer func() { recovered = recover() }()
		code = Run([]string{"release", "worker"}, f.env)
	}()
	platform.Stdout, platform.Stderr = oldOut, oldErr
	deny()
	if recovered != nil {
		t.Fatalf("release panicked instead of refusing: %v", recovered)
	}
	if code != 4 || !strings.Contains(errOut.String(), "released-panes registry is unreadable") {
		t.Fatalf("release exit=%d stdout=%q stderr=%q; want the registry refusal", code, out.String(), errOut.String())
	}
	rosterAfter, err := os.ReadFile(rosterPath)
	if err != nil {
		t.Fatal(err)
	}
	if string(rosterAfter) != string(rosterBefore) {
		t.Fatalf("release removed the roster row after the registry refusal:\n%q\nwant:\n%q", rosterAfter, rosterBefore)
	}
	registryAfter, err := os.ReadFile(registryPath)
	if err != nil {
		t.Fatal(err)
	}
	if string(registryAfter) != string(registryBefore) {
		t.Fatalf("registry changed after the refusal: %q", registryAfter)
	}
}

func TestReleaseSanitizesCorruptRosterCause(t *testing.T) {
	f := newOrphanReleaseFixture(t,
		`[{"name":"worker","pane_id":"p-worker","agent_status":"idle"}]`,
		`[{"pane_id":"p-worker"}]`, "", nil, []fakecli.Rule{
			{Argv: []string{"agent", "get", "worker"}, Stdout: `{"result":{"agent":{"name":"worker","agent_status":"idle"}}}`},
			{Argv: []string{"pane", "report-metadata", "p-worker", "--source", "soho", "--clear-title"}},
			{Argv: []string{"tab", "get", "t1"}, Stdout: `{"result":{"tab":{"label":"old"}}}`},
			{Argv: []string{"tab", "rename", "t1", "herd"}},
		})
	pane := "p-worker\x1b[2J"
	first := releaseRow("worker", pane, "1", "implementer", false, "/tmp/work")
	second := strings.Replace(first, "\tnow\t", "\tother-start\t", 1)
	roster := "# header\n" + first + "\n" + second + "\n"
	if err := os.WriteFile(filepath.Join(f.state, "agents.tsv"), []byte(roster), 0o600); err != nil {
		t.Fatal(err)
	}
	addReleaseReport(t, f.state, "worker", false)
	r := f.run(t, "worker")
	if r.code != 4 || !strings.Contains(r.stderr, "could not remove the verified roster row") || strings.Contains(r.stderr, "\x1b") || strings.Count(r.stderr, "\n") != 1 {
		t.Fatalf("release exit=%d stdout=%q stderr=%q; want one sanitized refusal", r.code, r.stdout, r.stderr)
	}
	after, err := os.ReadFile(filepath.Join(f.state, "agents.tsv"))
	if err != nil {
		t.Fatal(err)
	}
	if string(after) != roster {
		t.Fatalf("corrupt roster changed after the refusal: %q", after)
	}
}

func TestRosterLossAcceptUnreadableRosterRefusesWithoutSettlement(t *testing.T) {
	f := newOrphanReleaseFixture(t,
		`[{"name":"worker","pane_id":"p-worker","agent_status":"idle"}]`,
		`[{"pane_id":"p-worker"}]`, "", nil, []fakecli.Rule{
			{Argv: []string{"agent", "get", "worker"}, Stdout: `{"result":{"agent":{"name":"worker","agent_status":"idle"}}}`},
			{Argv: []string{"pane", "get", "p-worker"}, Stdout: `{"result":{"pane":{"pane_id":"p-worker"}}}`},
			{Argv: []string{"pane", "close", "p-worker"}},
			{Argv: []string{"pane", "report-metadata", "p-worker", "--source", "soho", "--clear-title"}},
		})
	f.env["SOHO_REPORT_WORKING_MAX"] = "0"
	report := filepath.Join(f.state, "reports", "worker.md")
	if err := os.MkdirAll(filepath.Dir(report), 0o700); err != nil {
		t.Fatal(err)
	}
	body := "# Report\n\n## Files changed\n- internal/core/state.go: fixed\n"
	if err := os.WriteFile(report, []byte(body), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(core.LastReportPath(f.state, "worker"), []byte(report+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	pointer, err := json.Marshal(map[string]any{
		"version": 1, "task_report": report, "current": report, "history": []string{}, "role": "implementer",
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(f.state, "task-report-worker.json"), pointer, 0o600); err != nil {
		t.Fatal(err)
	}
	deny := testutil.DenyFileReads(t, filepath.Join(f.state, "agents.tsv"))
	r := f.runCommand(t, "accept", "worker")
	deny()
	if r.code != 4 || strings.Contains(r.stdout, `"status":"done"`) || !strings.Contains(r.stderr, "roster is unreadable") {
		t.Fatalf("accept exit=%d stdout=%q stderr=%q; want the unreadable-roster refusal", r.code, r.stdout, r.stderr)
	}
	if _, err := os.Stat(filepath.Join(f.state, "accepted", "worker")); !os.IsNotExist(err) {
		t.Fatalf("accept wrote an acceptance record: %v", err)
	}
	if len(callsTo(r.calls, "pane", "close", "p-worker")) != 0 {
		t.Fatalf("accept closed the pane after the roster refusal: %#v", r.calls)
	}
}

func TestRosterLossAcceptUnreadableRosterKeepsLiveWorker(t *testing.T) {
	gate := filepath.Join(t.TempDir(), "close-gate")
	f, _ := newRosterLossFixture(t, gate)
	f.env["SOHO_REGRID"] = "off"
	type result struct {
		code           int
		stdout, stderr string
	}
	done := make(chan result, 1)
	go func() {
		code, out, errOut := runCommandOutput(t, []string{"accept", "R1"}, f.env)
		done <- result{code: code, stdout: out, stderr: errOut}
	}()
	waitForRosterLossCall(t, f, "pane", "close", "p-R1")
	releaseReadDenial := testutil.DenyFileReads(t, filepath.Join(f.state, "agents.tsv"))
	if err := os.WriteFile(gate, []byte("close\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	got := <-done
	releaseReadDenial()
	want := releaseRow("worker", "p-worker", "1", "implementer", false, f.cwd)
	if row := core.RosterLine(f.state, "worker"); row != want {
		t.Fatalf("accept exit=%d stdout=%q stderr=%q erased the live row: got %q want %q", got.code, got.stdout, got.stderr, row, want)
	}
}

func TestReleaseChangedRowRefusesBeforeDestructiveSteps(t *testing.T) {
	for _, tc := range []struct {
		name      string
		close     bool
		different bool
	}{
		{name: "without_close_identical"},
		{name: "without_close_different", different: true},
		{name: "with_close_identical", close: true},
		{name: "with_close_different", close: true, different: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := newOrphanReleaseFixture(t,
				`[{"name":"worker","pane_id":"p-worker","agent_status":"idle"}]`,
				`[{"pane_id":"p-worker"}]`, "", nil, []fakecli.Rule{
					{Argv: []string{"agent", "get", "worker"}, Stdout: `{"result":{"agent":{"name":"worker","agent_status":"idle"}}}`},
					{Argv: []string{"pane", "report-metadata", "p-worker", "--source", "soho", "--clear-title"}},
					{Argv: []string{"tab", "get", "t1"}, Stdout: `{"result":{"tab":{"label":"old"}}}`},
					{Argv: []string{"tab", "rename", "t1", "herd"}},
				})
			addReleaseReport(t, f.state, "worker", false)
			first := releaseRow("worker", "p-worker", "1", "implementer", false, "/tmp/work")
			second := first
			if tc.different {
				second = strings.Replace(first, "\tnow\t", "\tother-start\t", 1)
			}
			roster := "# header\n" + first + "\n" + second + "\n"
			if err := os.WriteFile(filepath.Join(f.state, "agents.tsv"), []byte(roster), 0o600); err != nil {
				t.Fatal(err)
			}
			args := []string{"worker"}
			if tc.close {
				args = append(args, "--close")
			}
			r := f.run(t, args...)
			if r.code != 4 {
				t.Fatalf("release exit=%d stdout=%q stderr=%q; want the changed-row refusal", r.code, r.stdout, r.stderr)
			}
			if got := len(callsTo(r.calls, "pane", "close", "p-worker")); got != 0 {
				t.Fatalf("release closed the pane before the row check: %#v", r.calls)
			}
			after, err := os.ReadFile(filepath.Join(f.state, "agents.tsv"))
			if err != nil {
				t.Fatal(err)
			}
			if string(after) != roster {
				t.Fatalf("the changed roster was touched:\n%q\nwant:\n%q", after, roster)
			}
			registry, err := os.ReadFile(filepath.Join(f.state, "released-panes.tsv"))
			if err != nil {
				t.Fatal(err)
			}
			if strings.Contains(string(registry), "worker\t") {
				t.Fatalf("release recorded the pane before the row check: %q", registry)
			}
		})
	}
}

type blockingReleaseResult struct {
	code        int
	out, errOut string
}

func newBlockingReleaseFixture(t *testing.T) (*releaseFixture, string) {
	t.Helper()
	gate := filepath.Join(t.TempDir(), "close-gate")
	f := newOrphanReleaseFixture(t,
		`[{"name":"worker","pane_id":"p-worker","agent_status":"idle"}]`,
		`[{"pane_id":"p-worker"}]`, "", nil, []fakecli.Rule{
			{Argv: []string{"agent", "get", "worker"}, Stdout: `{"result":{"agent":{"name":"worker","agent_status":"idle"}}}`},
			{Argv: []string{"pane", "report-metadata", "p-worker", "--source", "soho", "--clear-title"}},
			{Argv: []string{"pane", "close", "p-worker"}, WaitFile: gate},
			{Argv: []string{"tab", "get", "t1"}, Stdout: `{"result":{"tab":{"label":"old"}}}`},
			{Argv: []string{"tab", "rename", "t1", "herd"}},
		})
	addReleaseReport(t, f.state, "worker", false)
	return f, gate
}

func startBlockingRelease(t *testing.T, f *releaseFixture, gate string) (<-chan blockingReleaseResult, <-chan struct{}) {
	t.Helper()
	done := make(chan blockingReleaseResult, 1)
	finished := make(chan struct{})
	go func() {
		code, out, errOut := runCommandOutput(t, []string{"release", "worker", "--close"}, f.env)
		done <- blockingReleaseResult{code: code, out: out, errOut: errOut}
		close(finished)
	}()
	t.Cleanup(func() {
		_ = os.WriteFile(gate, []byte("close\n"), 0o600)
		select {
		case <-finished:
		case <-time.After(5 * time.Second):
		}
	})
	return done, finished
}

func TestReleaseCloseDoesNotHoldRosterLock(t *testing.T) {
	f, gate := newBlockingReleaseFixture(t)
	done, _ := startBlockingRelease(t, f, gate)
	waitForRosterLossCall(t, f, "pane", "close", "p-worker")
	lockPath := filepath.Join(f.state, "agents.lock")
	if _, err := os.Lstat(lockPath); !os.IsNotExist(err) {
		t.Fatalf("release holds the roster lock while close is blocked: %v", err)
	}
	acquired := make(chan struct{})
	go func() {
		core.WithRosterLock(f.state, func() { close(acquired) })
	}()
	select {
	case <-acquired:
	case <-time.After(5 * time.Second):
		t.Fatal("a second goroutine could not take the roster lock while close was blocked")
	}
	if err := os.WriteFile(gate, []byte("close\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	result := <-done
	if result.code != 0 {
		t.Fatalf("release exit=%d stdout=%q stderr=%q", result.code, result.out, result.errOut)
	}
}

func TestReleaseCloseChangedRowKeepsRowAndReportsClosedTerminal(t *testing.T) {
	for _, tc := range []struct{ name, from, to string }{
		{name: "other_start", from: "\tnow\t", to: "\tchanged-during-close\t"},
		{name: "other_pane", from: "\tp-worker\t", to: "\tp-other\t"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f, gate := newBlockingReleaseFixture(t)
			done, _ := startBlockingRelease(t, f, gate)
			waitForRosterLossCall(t, f, "pane", "close", "p-worker")
			row := core.RosterLine(f.state, "worker")
			changed := strings.Replace(row, tc.from, tc.to, 1)
			if changed == row {
				t.Fatalf("fixture row did not contain the changed field: %q", row)
			}
			roster := "# header\n" + changed + "\n"
			if err := os.WriteFile(filepath.Join(f.state, "agents.tsv"), []byte(roster), 0o600); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(gate, []byte("close\n"), 0o600); err != nil {
				t.Fatal(err)
			}
			result := <-done
			if result.code != 4 || !strings.Contains(result.errOut, "terminal was closed") || !strings.Contains(result.errOut, "row was kept") {
				t.Fatalf("release exit=%d stdout=%q stderr=%q; want closed-terminal/row-kept refusal", result.code, result.out, result.errOut)
			}
			after, err := os.ReadFile(filepath.Join(f.state, "agents.tsv"))
			if err != nil {
				t.Fatal(err)
			}
			if string(after) != roster {
				t.Fatalf("changed row was not kept:\n%q\nwant:\n%q", after, roster)
			}
		})
	}
}
