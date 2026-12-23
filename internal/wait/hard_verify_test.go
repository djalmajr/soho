package wait

// SOH-944: the Hard verify: lines at settle, driven through WaitFor (the
// loop `soho wait` runs) with the fixtures of verify_test.go. The commands
// are real programs the gate starts.

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/djalmajr/soho/internal/core"
	"github.com/djalmajr/soho/internal/jsonjs"
	"github.com/djalmajr/soho/internal/platform"
	"github.com/djalmajr/soho/internal/taskreport"
	"github.com/djalmajr/soho/internal/testutil/fakecli"
)

const hardCleanReport = "# Report\n\n- slice a [done]\n"

func hardFixture(t *testing.T, roster, report, brief string) *verifyFixture {
	t.Helper()
	resetVerifyConfigWarned(t)
	verifyPOSIXOnly(t)
	return newVerifyFixture(t, roster, report, brief)
}

func hardRoster(role string) string {
	return strings.ReplaceAll(metricsImplementerRoster, "implementer", role)
}

// hardFailed reads hard_failed off the done line; nil when absent.
func hardFailed(t *testing.T, out string) []map[string]any {
	t.Helper()
	raw, ok := verifyDoneLine(t, out)["hard_failed"]
	if !ok {
		return nil
	}
	list, ok := raw.([]any)
	if !ok || len(list) == 0 {
		t.Fatalf("hard_failed = %v, want a non-empty list", raw)
	}
	items := []map[string]any{}
	for _, entry := range list {
		items = append(items, entry.(map[string]any))
	}
	return items
}

func hardWant(t *testing.T, out string, code int, command, reason string) {
	t.Helper()
	if code != 16 {
		t.Fatalf("exit = %d, want 16: %s", code, out)
	}
	items := hardFailed(t, out)
	if len(items) != 1 || items[0]["command"] != command || !strings.Contains(fmt.Sprint(items[0]["reason"]), reason) {
		t.Fatalf("hard_failed = %v, want %q with a reason holding %q", items, command, reason)
	}
}

// hardRuns counts the runs of a mktemp command in dir.
func hardRuns(t *testing.T, dir string) int {
	t.Helper()
	files, err := filepath.Glob(filepath.Join(dir, "run-*"))
	if err != nil {
		t.Fatal(err)
	}
	return len(files)
}

// hardCounted runs once per call and then fails its expectation.
func hardCounted(dir string) string { return "mktemp " + dir + "/run-XXXXXX" }

func TestHardVerifyFailureExits16(t *testing.T) {
	dir := t.TempDir()
	f := hardFixture(t, metricsImplementerRoster, hardCleanReport, verifyBrief(dir, "Hard verify: true → ok\nHard verify: false → ok"))
	out, errText, _, code := f.run(t)
	hardWant(t, out, code, "false", "exit 1, expected 0")
	value := verifyDoneLine(t, out)
	if value["status"] != "done" || value["report"] != f.report {
		t.Fatalf("the report must stay done: %v", value)
	}
	if n := strings.Count(strings.ToLower(errText), "verify of 'worker'"); n != 1 || strings.Contains(errText, "says ok") || !strings.Contains(errText, "Hard verify of 'worker': 1 of 2 line(s) did not pass") || !strings.Contains(errText, "soho release worker --close") {
		t.Fatalf("want one warning naming the way out, got %q", errText)
	}
	if _, ok := value["verify"]; ok {
		t.Fatalf("a hard line joined the Verify: results: %v", value)
	}
}

func TestHardVerifyPassChangesNothing(t *testing.T) {
	dir := t.TempDir()
	run := func(line string) (map[string]any, string, int) {
		f := hardFixture(t, metricsImplementerRoster, hardCleanReport, verifyBrief(dir, line))
		out, errText, _, code := f.run(t)
		value := verifyDoneLine(t, out)
		delete(value, "report")
		return value, errText, code
	}
	plain, plainErr, _ := run("")
	hard, hardErr, code := run("Hard verify: " + hardCounted(dir) + " → ok")
	if hardRuns(t, dir) != 1 {
		t.Fatal("the hard line did not run")
	}
	if code != 0 || hardErr != plainErr || fmt.Sprint(hard) != fmt.Sprint(plain) {
		t.Fatalf("a passing hard line changed the settle: exit %d, line %v want %v, stderr %q want %q", code, hard, plain, hardErr, plainErr)
	}
}

func TestHardVerifyNotRunIsAFailure(t *testing.T) {
	dir := t.TempDir()
	missing := filepath.Join(dir, "missing")
	for _, tc := range []struct{ name, report, brief, command, reason string }{
		{"shell syntax", hardCleanReport, verifyBrief(dir, "Hard verify: true && true → ok"), "true && true", "shell syntax"},
		{"no worktree", hardCleanReport, verifyBrief(missing, "Hard verify: true → ok"), "true", "does not exist"},
		{"relative worktree", hardCleanReport, verifyBrief("rel", "Hard verify: true → ok"), "true", "not an absolute path"},
		{"timeout", hardCleanReport, verifyBrief(dir, "Hard verify: sleep 30 → ok"), "sleep 30", "timeout"},
		{"no such program", hardCleanReport, verifyBrief(dir, "Hard verify: soh944-no-such-program → ok"), "soh944-no-such-program", "start failed"},
		{"no test matched", hardCleanReport, verifyBrief(dir, "Hard verify: echo go test -run X [no test files] testing: warning: no tests to run → ok"), "echo go test -run X [no test files] testing: warning: no tests to run", "no test matched"},
		{"changed nothing", hardCleanReport + "\n## Files changed\n\n- None\n", verifyBrief(dir, "Hard verify: true → ok"), "true", "changed nothing"},
		{"blocked by scope", hardCleanReport + "- x [partial] blocked-by-scope: a.go:1 — change it\n", verifyBrief(dir, "Hard verify: true → ok"), "true", "blocked by scope"},
		{"malformed", hardCleanReport, verifyBrief(dir, "Hard verify: true"), "true", "malformed"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := hardFixture(t, metricsImplementerRoster, tc.report, tc.brief)
			f.set("verify_timeout_seconds", "1")
			out, _, _, code := f.run(t)
			hardWant(t, out, code, tc.command, tc.reason)
			// The reason is kept with the result.
			out, _, _, code = f.run(t)
			hardWant(t, out, code, tc.command, tc.reason)
		})
	}
}

func TestHardVerifyRolesAndModes(t *testing.T) {
	for _, role := range []string{"implementer", "critical-implementer", "tester", "designer", "tasker", "porter"} {
		for _, mode := range []string{"on", "off", "warn"} {
			t.Run(role+"/"+mode, func(t *testing.T) {
				dir := t.TempDir()
				f := hardFixture(t, hardRoster(role), hardCleanReport, verifyBrief(dir, "Verify: false → ok\nHard verify: false → exit 0"))
				roles := t.TempDir()
				if err := os.WriteFile(filepath.Join(roles, "porter.md"), []byte("---\nname: porter\nmode: edit\n---\nPort.\n"), 0o600); err != nil {
					t.Fatal(err)
				}
				f.env["SOHO_ROLES"] = roles
				f.set("verify", mode)
				out, _, _, code := f.run(t)
				hardWant(t, out, code, "false", "exit 1")
				// The Verify: line keeps its own rule.
				_, soft := verifyDoneLine(t, out)["verify"]
				if want := strings.HasSuffix(role, "implementer") && mode != "off"; soft != want {
					t.Fatalf("verify present = %v, want %v", soft, want)
				}
			})
		}
	}
}

func TestHardVerifyReadOnlyAndUnknownRole(t *testing.T) {
	dir := t.TempDir()
	brief := verifyBrief(dir, "Hard verify: "+hardCounted(dir)+" → exit 9")
	f := hardFixture(t, metricsReviewerRoster, "findings: 0 (P0 0, P1 0, P2 0, P3 0) | verdict: pass\n", brief)
	if out, _, _, code := f.run(t); code != 0 || hardFailed(t, out) != nil {
		t.Fatalf("a read-only role settled a hard line: exit %d %s", code, out)
	}
	f = hardFixture(t, hardRoster("nobody"), hardCleanReport, brief)
	out, _, _, code := f.run(t)
	hardWant(t, out, code, hardCounted(dir), "could not be resolved")
	if hardRuns(t, dir) != 0 {
		t.Fatal("a role that is not a known edit role ran the command")
	}
}

func TestHardVerifyKeepsTheResult(t *testing.T) {
	dir := t.TempDir()
	f := hardFixture(t, metricsImplementerRoster, hardCleanReport, verifyBrief(dir, "Hard verify: "+hardCounted(dir)+" → exit 9"))
	for i := range 3 {
		out, errText, _, code := f.run(t)
		hardWant(t, out, code, hardCounted(dir), "exit 0, expected 9")
		if warned := strings.Contains(errText, "Hard verify of"); warned != (i == 0) {
			t.Fatalf("settle %d: warned = %v", i, warned)
		}
	}
	if n := hardRuns(t, dir); n != 1 {
		t.Fatalf("the command ran %d times for one report, want 1", n)
	}
	// The same path written again is another report, same content included.
	later := time.Now().Add(time.Hour)
	if err := os.Chtimes(f.report, later, later); err != nil {
		t.Fatal(err)
	}
	out, errText, _, code := f.run(t)
	hardWant(t, out, code, hardCounted(dir), "exit 0, expected 9")
	if n := hardRuns(t, dir); n != 2 || !strings.Contains(errText, "Hard verify of") {
		t.Fatalf("a reused path took the kept result: %d runs, stderr %q", n, errText)
	}
}

func TestHardVerifyKeepsAPass(t *testing.T) {
	dir := t.TempDir()
	f := hardFixture(t, metricsImplementerRoster, hardCleanReport, verifyBrief(dir, "Hard verify: "+hardCounted(dir)+" → ok"))
	for range 2 {
		if out, _, _, code := f.run(t); code != 0 || hardFailed(t, out) != nil {
			t.Fatalf("exit %d: %s", code, out)
		}
	}
	if n := hardRuns(t, dir); n != 1 {
		t.Fatalf("the command ran %d times, want 1", n)
	}
}

func TestHardVerifyConcurrentWaitsRunOnce(t *testing.T) {
	dir := t.TempDir()
	// The slow second line keeps the winner inside the check while the
	// other wait arrives.
	f := hardFixture(t, metricsImplementerRoster, hardCleanReport, verifyBrief(dir, "Hard verify: "+hardCounted(dir)+" → ok\nHard verify: sleep 1 → exit 9"))
	outcomes := make([]hardVerifyOutcome, 2)
	var wg sync.WaitGroup
	for i := range outcomes {
		wg.Add(1)
		go func() {
			defer wg.Done()
			outcomes[i] = checkHardVerify(f.sd, "worker", f.report, "implementer", jsonjs.O(), f.ctx, f.env, "")
		}()
	}
	wg.Wait()
	for i, got := range outcomes {
		if len(got.Failed) != 1 || got.Failed[0].Reason != "exit 0, expected 9" {
			t.Fatalf("wait %d: failed = %+v, want the winner's result", i, got.Failed)
		}
	}
	if n := hardRuns(t, dir); n != 1 {
		t.Fatalf("two waits ran the command %d times, want 1", n)
	}
}

func TestHardVerifyInterruptedOrUnreadableRunFails(t *testing.T) {
	for _, tc := range []struct{ name, edit, reason string }{
		{"died in the middle", `"state":"running"`, "ended before the check finished"},
		{"corrupt", "", "cannot be read"},
		{"other version", `"version":9`, "cannot be read"},
		{"line missing", `"items":[]`, "does not name this line"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := t.TempDir()
			f := hardFixture(t, metricsImplementerRoster, hardCleanReport, verifyBrief(dir, "Hard verify: "+hardCounted(dir)+" → ok"))
			if _, _, _, code := f.run(t); code != 0 {
				t.Fatalf("control exit = %d", code)
			}
			files, _ := filepath.Glob(filepath.Join(f.sd, "wait", "worker.hard-verify-*"))
			record := ""
			for _, file := range files {
				if !strings.HasSuffix(file, "-warned") && !strings.HasSuffix(file, ".lock") {
					record = file
				}
			}
			raw, err := os.ReadFile(record)
			if err != nil {
				t.Fatal(err)
			}
			body := "{"
			if tc.edit != "" {
				var fields map[string]json.RawMessage
				if err := json.Unmarshal(raw, &fields); err != nil {
					t.Fatal(err)
				}
				key, value, _ := strings.Cut(tc.edit, ":")
				fields[strings.Trim(key, `"`)] = json.RawMessage(value)
				edited, _ := json.Marshal(fields)
				body = string(edited)
			}
			if err := os.WriteFile(record, []byte(body), 0o600); err != nil {
				t.Fatal(err)
			}
			out, _, _, code := f.run(t)
			hardWant(t, out, code, hardCounted(dir), tc.reason)
			if n := hardRuns(t, dir); n != 1 {
				t.Fatalf("the command ran again: %d runs", n)
			}
		})
	}
}

// A state folder that cannot keep the result, and the read-only mode, fail
// closed without running anything; a result already kept still answers.
func TestHardVerifyCannotKeepFails(t *testing.T) {
	dir := t.TempDir()
	f := hardFixture(t, metricsImplementerRoster, hardCleanReport, verifyBrief(dir, "Hard verify: "+hardCounted(dir)+" → ok"))
	check := func(env platform.Env) []hardVerifyItem {
		return checkHardVerify(f.sd, "worker", f.report, "implementer", jsonjs.O(), f.ctx, env, "").Failed
	}
	readOnly := f.env.Clone()
	readOnly["SOHO_NOWRITE"] = "1"
	if got := check(readOnly); len(got) != 1 || !strings.Contains(got[0].Reason, "SOHO_NOWRITE") {
		t.Fatalf("nowrite: %+v", got)
	}
	waitDir := filepath.Join(f.sd, "wait")
	if os.Geteuid() != 0 {
		if err := os.Chmod(waitDir, 0o500); err != nil {
			t.Fatal(err)
		}
		got := check(f.env)
		if err := os.Chmod(waitDir, 0o700); err != nil {
			t.Fatal(err)
		}
		if len(got) != 1 || !strings.Contains(got[0].Reason, "cannot be kept") {
			t.Fatalf("unwritable state: %+v", got)
		}
	}
	if hardRuns(t, dir) != 0 {
		t.Fatal("a check whose result cannot be kept ran")
	}
	if got := check(f.env); len(got) != 0 || hardRuns(t, dir) != 1 {
		t.Fatalf("control: %+v, %d runs", got, hardRuns(t, dir))
	}
	if got := check(readOnly); len(got) != 0 {
		t.Fatalf("nowrite with a kept pass: %+v", got)
	}
}

func TestHardVerifyBothKindsAndTheSameCommand(t *testing.T) {
	dir := t.TempDir()
	command := hardCounted(dir)
	f := hardFixture(t, metricsImplementerRoster, hardCleanReport, verifyBrief(dir, "Verify: "+command+" → ok\nHard verify: "+command+" → exit 9"))
	out, _, _, code := f.run(t)
	hardWant(t, out, code, command, "expected 9")
	items := verifyItems(t, verifyDoneLine(t, out))
	if len(items) != 1 || items[0]["status"] != "verified" {
		t.Fatalf("verify = %v, want the one Verify: line verified", items)
	}
	if n := hardRuns(t, dir); n != 2 {
		t.Fatalf("%d runs, want one per line", n)
	}
}

// An older binary settled the report: it left its Verify: claim and no hard
// result. The next wait still runs the hard lines, and only them.
func TestHardVerifyReportSettledByAnOlderBinary(t *testing.T) {
	dir := t.TempDir()
	f := hardFixture(t, metricsImplementerRoster, hardCleanReport, verifyBrief(dir, "Verify: true → ok\nHard verify: false → ok"))
	if err := os.WriteFile(verifyClaimFile(f.sd, "worker", f.report), []byte(f.report+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	out, _, _, code := f.run(t)
	hardWant(t, out, code, "false", "exit 1")
	if _, ok := verifyDoneLine(t, out)["verify"]; ok {
		t.Fatal("the claimed Verify: line ran again")
	}
}

// The hard lines of the original brief hold for the report of an amendment;
// the history of another task does not.
func TestHardVerifyAmendmentKeepsTheOriginalLines(t *testing.T) {
	dir := t.TempDir()
	f := hardFixture(t, metricsImplementerRoster, hardCleanReport, "# Amendment to your current brief\n\nWorktree: "+dir+"\n\nHard verify: true → ok\n")
	original := filepath.Join(f.sd, "reports", "worker-first.md")
	if err := os.WriteFile(filepath.Join(f.sd, "reports", "worker-first.brief.md"), []byte(verifyBrief(dir, "Hard verify: false → ok\nHard verify: true → ok")), 0o600); err != nil {
		t.Fatal(err)
	}
	pointer := func(history ...any) {
		if err := taskreport.WriteTaskReportPointer(f.sd, "worker", jsonjs.O("version", 1, "task_report", filepath.Join(f.sd, "reports", "worker.current.md"), "current", f.report, "history", history, "role", "implementer")); err != nil {
			t.Fatal(err)
		}
	}
	pointer(original)
	out, _, _, code := f.run(t)
	hardWant(t, out, code, "false", "exit 1")
	pointer()
	if out, _, _, code := f.run(t); code != 0 {
		t.Fatalf("a new task inherited a line of another one: exit %d %s", code, out)
	}
}

// The original brief and the amendment hold one command on the same line with
// different expected results: each line answers for itself.
func TestHardVerifySameLineInTwoBriefs(t *testing.T) {
	dir := t.TempDir()
	f := hardFixture(t, metricsImplementerRoster, hardCleanReport, verifyBrief(dir, "Hard verify: false → ok"))
	original := filepath.Join(f.sd, "reports", "worker-first.md")
	if err := os.WriteFile(filepath.Join(f.sd, "reports", "worker-first.brief.md"), []byte(verifyBrief(dir, "Hard verify: false → exit 1")), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := taskreport.WriteTaskReportPointer(f.sd, "worker", jsonjs.O("version", 1, "task_report", filepath.Join(f.sd, "reports", "worker.current.md"), "current", f.report, "history", []any{original}, "role", "implementer")); err != nil {
		t.Fatal(err)
	}
	for range 2 {
		out, _, _, code := f.run(t)
		hardWant(t, out, code, "false", "exit 1, expected 0")
	}
}

func TestHardVerifyMetricsAndConcise(t *testing.T) {
	dir := t.TempDir()
	f := hardFixture(t, metricsImplementerRoster, hardCleanReport, verifyBrief(dir, "Hard verify: false → ok\nHard verify: true → exit 4\nHard verify: true → ok"))
	f.set("metrics", "on")
	out, _, _, _ := f.run(t)
	raw, line := verifyMetricsLine(t, f)
	if got := verifyMetricsCount(t, line, "hard_failed"); got != 2 {
		t.Fatalf("metrics hard_failed = %v, want 2", got)
	}
	if strings.Contains(raw, "verify_failed") {
		t.Fatalf("a hard line joined the Verify: counts: %s", raw)
	}
	parsed, err := jsonjs.Parse([]byte(strings.TrimSpace(out)))
	if err != nil {
		t.Fatal(err)
	}
	concise := jsonjs.Stringify(waitWriter{format: "concise"}.object(parsed.(*jsonjs.Object)))
	if !strings.Contains(concise, `"hard_failed":[{`) {
		t.Fatalf("the concise line drops hard_failed: %s", concise)
	}

	pass := hardFixture(t, metricsImplementerRoster, hardCleanReport, verifyBrief(dir, "Hard verify: true → ok"))
	pass.set("metrics", "on")
	pass.run(t)
	if raw, _ := verifyMetricsLine(t, pass); strings.Contains(raw, "hard_failed") {
		t.Fatalf("a pass counts as a failure: %s", raw)
	}
}

// On native Core the lines run in a child terminal, numbered after the
// Verify: lines so the two runs never share a child name.
func TestHardVerifyCoreChild(t *testing.T) {
	resetVerifyConfigWarned(t)
	dir := t.TempDir()
	runner := &fakeVerifyRunner{address: "addr-1", resultExit: 3}
	installVerifyCoreServices(t, runner)
	f := newVerifyFixture(t, metricsImplementerRoster, hardCleanReport, verifyBrief(dir, "Verify: probe → exit 3\nHard verify: probe → ok"))
	env := f.env.Clone()
	env["HC_TERMINAL_ID"] = "t1"
	line := jsonjs.O()
	checkVerify(f.sd, "worker", f.report, "implementer", line, f.ctx, env)
	got := checkHardVerify(f.sd, "worker", f.report, "implementer", line, f.ctx, env, "")
	if len(got.Failed) != 1 || got.Failed[0].Reason != "exit 3, expected 0" {
		t.Fatalf("failed = %+v", got.Failed)
	}
	if len(runner.runs) != 2 || runner.runs[0].Name != "verify-worker-1" || runner.runs[1].Name != "verify-worker-2" {
		t.Fatalf("children = %+v, want verify-worker-1 then verify-worker-2", runner.runs)
	}
}

func TestHardVerifyRankAcrossAgents(t *testing.T) {
	resetVerifyConfigWarned(t)
	verifyPOSIXOnly(t)
	for _, tc := range []struct {
		name, state, screen string
		blocked             bool
		want                int
	}{
		{"above blocked", "blocked", "waiting for approval\n", true, 16},
		{"below a provider refusal", "idle", refusalScreen, false, 14},
	} {
		for _, order := range [][]string{{"worker", "other"}, {"other", "worker"}} {
			t.Run(tc.name+"/"+order[0]+" first", func(t *testing.T) {
				f := newStatusViewFixture(t, metricsImplementerRoster+"other\tp0b\tclaude\timplementer\tanthropic\t\t\t\tmodel-x\t\t\t\n", []fakecli.Rule{
					{Argv: []string{"agent", "get", "worker"}, Stdout: `{"result":{"agent":{"agent_status":"idle","state_change_seq":5}}}`},
					{Argv: []string{"agent", "get", "other"}, Stdout: fmt.Sprintf(`{"result":{"agent":{"agent_status":%q,"state_change_seq":5}}}`, tc.state)},
					{Argv: []string{"agent", "read", "worker"}, ArgvPrefix: true, Stdout: "done\n"},
					{Argv: []string{"agent", "read", "other"}, ArgvPrefix: true, Stdout: tc.screen},
				})
				f.env["SOHO_WAIT_POLL_MS"] = "1"
				if tc.blocked {
					if err := os.WriteFile(filepath.Join(f.sd, "wait", "other.blocked"), nil, 0o600); err != nil {
						t.Fatal(err)
					}
				}
				report := filepath.Join(f.sd, "reports", "worker.md")
				if err := os.MkdirAll(filepath.Dir(report), 0o700); err != nil {
					t.Fatal(err)
				}
				for path, body := range map[string]string{
					report: hardCleanReport,
					filepath.Join(filepath.Dir(report), "worker.brief.md"): verifyBrief(t.TempDir(), "Hard verify: false → ok"),
					core.LastReportPath(f.sd, "worker"):                    report + "\n",
				} {
					if err := os.WriteFile(path, []byte(body), 0o600); err != nil {
						t.Fatal(err)
					}
				}
				code, out, errText := runAnyFinalWait(t, f, append(order, "--timeout", "10000")...)
				if code != tc.want || !strings.Contains(out, `"hard_failed"`) {
					t.Fatalf("exit = %d, want %d: %s %s", code, tc.want, out, errText)
				}
			})
		}
	}
}
