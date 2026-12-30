package cli

// SOH-944: the commands that read exit 16 of a settle — accept, release
// --close and a blocking dispatch — and the refusal of collaborate start.

import (
	"encoding/json"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"

	"github.com/djalmajr/soho/internal/core"
	"github.com/djalmajr/soho/internal/jsonjs"
	"github.com/djalmajr/soho/internal/platform"
	"github.com/djalmajr/soho/internal/taskreport"
	"github.com/djalmajr/soho/internal/testutil/fakecli"
)

func hardVerifyPOSIXOnly(t *testing.T) {
	t.Helper()
	if runtime.GOOS == "windows" {
		t.Skip("the hard lines of these fixtures are POSIX programs")
	}
}

// hardAcceptFixture is a settled worker whose brief carries one hard line.
func hardAcceptFixture(t *testing.T, command string) *releaseFixture {
	t.Helper()
	hardVerifyPOSIXOnly(t)
	f := soh269AcceptFixture(t, "idle", true)
	reopenDispatchWrite(t, filepath.Join(f.state, "reports", "worker.brief.md"), "Worktree: "+t.TempDir()+"\n\nHard verify: "+command+" → ok\n")
	return f
}

func hardAccepted(f *releaseFixture) bool {
	_, err := os.Stat(filepath.Join(f.state, "accepted", "worker"))
	return err == nil
}

func TestAcceptRefusesAHardFailure(t *testing.T) {
	for _, args := range [][]string{{"worker"}, {"worker", "--keep", "reuse"}} {
		f := hardAcceptFixture(t, "false")
		r := f.runCommand(t, append([]string{"accept"}, args...)...)
		if r.code != 16 || !strings.Contains(r.stdout, `"hard_failed"`) || !strings.Contains(r.stdout, `"status":"done"`) {
			t.Fatalf("accept %v exit=%d stdout=%q", args, r.code, r.stdout)
		}
		if n := strings.Count(r.stderr, "soho: accept: 'worker' is not accepted"); n != 1 || !strings.Contains(r.stderr, "is not accepted: a Hard verify line did not pass; send a correction; if the line itself is wrong, dispatch a new brief, not an amendment, with it fixed or removed; or close the worker without acceptance: soho release worker --close\n") {
			t.Fatalf("stderr=%q; want one line that says what to do", r.stderr)
		}
		if hardAccepted(f) || core.RosterLine(f.state, "worker") == "" || len(callsTo(r.calls, "pane", "close", "p-worker")) != 0 {
			t.Fatalf("a refused accept wrote the record or closed the worker: %v", r.calls)
		}
		// The correction arrives as a new report with its own brief.
		second := filepath.Join(f.state, "reports", "worker-2.md")
		reopenDispatchWrite(t, second, "done\n")
		reopenDispatchWrite(t, filepath.Join(f.state, "reports", "worker-2.brief.md"), "Worktree: "+t.TempDir()+"\n\nHard verify: true → ok\n")
		reopenDispatchWrite(t, core.LastReportPath(f.state, "worker"), second+"\n")
		if r = f.runCommand(t, append([]string{"accept"}, args...)...); r.code != 0 || !hardAccepted(f) {
			t.Fatalf("accept after the correction exit=%d stderr=%q", r.code, r.stderr)
		}
		if strings.Contains(r.stderr, "Hard verify") {
			t.Fatalf("an accepted worker closed with a hard-check note: %q", r.stderr)
		}
	}
}

func TestReleaseHardFailureClosesAndSays(t *testing.T) {
	const note = "soho: release: the Hard verify check of 'worker' "
	for _, tc := range []struct{ name, command, says string }{
		{"failed", "false", "did not pass;"},
		{"never settled", "true", "did not run;"},
		{"passed", "true", ""},
		{"report rewritten after its pass", "true", "did not run;"},
		{"report under another name", "true", "did not run;"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := hardAcceptFixture(t, tc.command)
			report := filepath.Join(f.state, "reports", "worker.md")
			later := time.Now().Add(time.Hour)
			if tc.name == "report under another name" {
				other := filepath.Join(f.state, "reports", "worker-20261223T110000.md")
				if err := os.Rename(report, other); err != nil {
					t.Fatal(err)
				}
				report = other
			} else if tc.name != "never settled" {
				f.runCommand(t, "wait", "worker", "--timeout", "10s")
			}
			if strings.HasPrefix(tc.name, "report ") {
				if err := os.Chtimes(report, later, later); err != nil {
					t.Fatal(err)
				}
			}
			r := f.runCommand(t, "release", "worker", "--close")
			if r.code != 0 || core.RosterLine(f.state, "worker") != "" || len(callsTo(r.calls, "pane", "close", "p-worker")) != 1 {
				t.Fatalf("release exit=%d stderr=%q; want it closed", r.code, r.stderr)
			}
			if said := strings.Contains(r.stderr, note); said != (tc.says != "") || !strings.Contains(r.stderr, tc.says) {
				t.Fatalf("stderr = %q, want the note to say %q", r.stderr, tc.says)
			}
			if hardAccepted(f) {
				t.Fatal("release wrote an acceptance record")
			}
		})
	}
}

func TestDispatchHardFailureExits16(t *testing.T) {
	hardVerifyPOSIXOnly(t)
	for _, tc := range []struct {
		command, format string
		want            int
	}{{"false", "detailed", 16}, {"false", "concise", 16}, {"true", "detailed", 0}} {
		f := newDispatchArrivalFixture(t, "idle", 1, 2, "", "0")
		f.env["SOHO_PROMPT_CHECK_SECONDS"] = "0"
		f.env["SOHO_SETTLED_GRACE"], f.env["SOHO_WAIT_POLL_MS"] = "0", "1"
		reopenDispatchWrite(t, f.brief, "Worktree: "+f.root+"\n\n## Owned files\n- owned.txt\n\nHard verify: "+tc.command+" → ok\n")
		realWait := dispatchWaitFor
		dispatchWaitFor = func(agents []string, sd string, ctx *core.Config, env platform.Env, timeout float64, any bool, cwd string) int {
			reopenDispatchWrite(t, core.LastReport(sd, "worker"), "Completed.\n")
			return realWait(agents, sd, ctx, env, timeout, any, cwd)
		}
		code, out, stderr := f.run(t, "worker", f.brief, "--role", "implementer", "--timeout", "10s", "--format", tc.format)
		dispatchWaitFor = realWait
		if code != tc.want || !strings.Contains(out, `"wait_status":"done"`) {
			t.Fatalf("%+v: exit=%d stdout=%s stderr=%s", tc, code, out, stderr)
		}
		if got := strings.Contains(out, `"hard_failed":[{`); got != (tc.want == 16) {
			t.Fatalf("%+v: hard_failed present = %v: %s", tc, got, out)
		}
	}
}

func TestDuplicateDispatchForwardsHardFailed(t *testing.T) {
	root := t.TempDir()
	dup := &dispatchDuplicate{composed: filepath.Join(root, "brief.md"), report: filepath.Join(root, "report.md"), taskReport: filepath.Join(root, "task.md"), duplicateOf: "prior"}
	last := jsonjs.O("status", "done", "hard_failed", []any{jsonjs.O("command", "false", "reason", "exit 1")})
	var out strings.Builder
	previous := platform.Stdout
	platform.Stdout = &out
	code := emitDuplicateDispatchResult("worker", "implementer", "codex", dup, last, 16, root, dispatchWriter{})
	platform.Stdout = previous
	if code != 16 || !strings.Contains(out.String(), `"hard_failed":[{"command":"false"`) {
		t.Fatalf("exit=%d out=%s", code, out.String())
	}
}

func TestCollaborateStartRefusesHardVerify(t *testing.T) {
	for _, line := range []string{"Hard verify: true → ok", "Hard verify: true"} {
		f, brief := collaborationFixture(t, false)
		body, err := os.ReadFile(brief)
		if err != nil {
			t.Fatal(err)
		}
		reopenDispatchWrite(t, brief, string(body)+line+"\n")
		code, out, stderr := f.run(t, f.env, "collaborate", "start", "author", "reviewer", "--brief", brief)
		if code != 2 || out != "" || !strings.Contains(stderr, "never runs Hard verify lines") {
			t.Fatalf("%q: exit=%d stdout=%q stderr=%q", line, code, out, stderr)
		}
		reopenDispatchWrite(t, brief, string(body)+"Verify: true → ok\n")
		startCollaboration(t, f, brief)
	}
}

// hardTaskFixture dispatches through the real command to a live worker.
type hardTaskFixture struct {
	*dispatchArrivalFixture
	sd, dir string
}

func newHardTaskFixture(t *testing.T, mode string, extra ...fakecli.Rule) *hardTaskFixture {
	t.Helper()
	hardVerifyPOSIXOnly(t)
	extra = append(extra, fakecli.Rule{Argv: []string{"agent", "list"}, ArgvPrefix: true, Stdout: `{"result":{"agents":[{"name":"worker","pane_id":"w0test:p0a"}]}}`})
	f := newDispatchArrivalFixture(t, mode, 1, 2, "", "0")
	f.env["SOHO_PROMPT_CHECK_SECONDS"], f.env["SOHO_SETTLED_GRACE"], f.env["SOHO_WAIT_POLL_MS"], f.env["SOHO_REPORT_WORKING_MAX"] = "0", "0", "1", "0"
	reopenDispatchWrite(t, filepath.Join(f.root, "roles", "reviewer.md"), "---\nname: Reviewer\nmode: read-only\n---\nRead-only.\n")
	hard := &hardTaskFixture{f, filepath.Join(f.state, "ws"), t.TempDir()}
	hard.answer(t, extra...)
	return hard
}

// answer puts rules before those of the fake herdr.
func (f *hardTaskFixture) answer(t *testing.T, first ...fakecli.Rule) {
	t.Helper()
	path := filepath.Join(f.bin, "herdr.json")
	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	var config map[string]json.RawMessage
	var rules []fakecli.Rule
	if err := json.Unmarshal(raw, &config); err != nil {
		t.Fatal(err)
	}
	if err := json.Unmarshal(config["rules"], &rules); err != nil {
		t.Fatal(err)
	}
	config["rules"], _ = json.Marshal(append(first, rules...))
	raw, _ = json.Marshal(config)
	reopenDispatchWrite(t, path, string(raw))
}

// counted runs once per call and never meets its expectation.
func (f *hardTaskFixture) counted() string { return "mktemp " + f.dir + "/run-XXXXXX → exit 9" }

func (f *hardTaskFixture) runs(t *testing.T) int {
	t.Helper()
	files, err := filepath.Glob(filepath.Join(f.dir, "run-*"))
	if err != nil {
		t.Fatal(err)
	}
	return len(files)
}

func (f *hardTaskFixture) command(t *testing.T, args ...string) (int, string, string) {
	t.Helper()
	oldOut, oldErr := platform.Stdout, platform.Stderr
	var out, stderr strings.Builder
	platform.Stdout, platform.Stderr = &out, &stderr
	defer func() { platform.Stdout, platform.Stderr = oldOut, oldErr }()
	code := Run(args, f.env)
	return code, out.String(), stderr.String()
}

// send dispatches a brief with the given lines and returns its composed path.
func (f *hardTaskFixture) send(t *testing.T, lines string, args ...string) string {
	t.Helper()
	reopenDispatchWrite(t, f.brief, "Worktree: "+f.root+"\n\n"+lines+"\n")
	code, out, stderr := f.run(t, append([]string{"worker", f.brief, "--no-wait"}, args...)...)
	if code != 0 {
		t.Fatalf("dispatch exit=%d stdout=%s stderr=%s", code, out, stderr)
	}
	composed, _ := dispatchOutputField(t, out, "composed_prompt")
	return composed
}

func (f *hardTaskFixture) report(t *testing.T) {
	t.Helper()
	reopenDispatchWrite(t, core.LastReport(f.sd, "worker"), "Completed.\n")
}

// refused asserts that accept refuses with one failed line and no record.
func (f *hardTaskFixture) refused(t *testing.T, command string) {
	t.Helper()
	code, out, stderr := f.command(t, "accept", "worker", "--keep", "reuse")
	if code != 16 || !strings.Contains(out, `"hard_failed":[{`) || !strings.Contains(out, `"command":"`+command) {
		t.Fatalf("accept exit=%d, want 16 for %q: %s %s", code, command, out, stderr)
	}
	if _, err := os.Stat(filepath.Join(f.sd, "accepted", "worker")); err == nil {
		t.Fatal("a refused accept wrote the record")
	}
}

func (f *hardTaskFixture) keptLines(t *testing.T) []string {
	t.Helper()
	files, err := filepath.Glob(filepath.Join(f.sd, "wait", "worker.hard-lines-*"))
	if err != nil {
		t.Fatal(err)
	}
	return files
}

func (f *hardTaskFixture) marked(t *testing.T) bool {
	t.Helper()
	raw, err := os.ReadFile(taskreport.TaskReportPointerPath(f.sd, "worker"))
	if err != nil && !os.IsNotExist(err) {
		t.Fatal(err)
	}
	return strings.Contains(string(raw), `"hard_verify"`)
}

// The real clean drops the old brief of a live worker and keeps its
// obligation, settled before or not.
func TestCleanKeepsTheHardVerifyLines(t *testing.T) {
	for _, settled := range []bool{false, true} {
		f := newHardTaskFixture(t, "idle")
		composed := f.send(t, "Hard verify: "+f.counted())
		f.report(t)
		if settled {
			f.refused(t, "mktemp")
		}
		old := time.Now().Add(-30 * 24 * time.Hour)
		if err := filepath.WalkDir(f.sd, func(path string, _ os.DirEntry, err error) error {
			if err != nil || path == core.LastReport(f.sd, "worker") {
				return err
			}
			return os.Chtimes(path, old, old)
		}); err != nil {
			t.Fatal(err)
		}
		if code, out, stderr := f.command(t, "clean"); code != 0 || core.RosterLine(f.sd, "worker") == "" {
			t.Fatalf("clean exit=%d: %s %s", code, out, stderr)
		}
		if _, err := os.Stat(composed); !os.IsNotExist(err) {
			t.Fatalf("clean kept the composed brief, so this proves nothing: %v", err)
		}
		f.refused(t, "mktemp")
		if n := f.runs(t); n != 1 {
			t.Fatalf("settled=%v: %d runs, want 1", settled, n)
		}
	}
}

// A worker that is gone takes its kept lines and result with it.
func TestCleanDropsTheHardVerifyLinesOfAGoneWorker(t *testing.T) {
	f := newHardTaskFixture(t, "idle", fakecli.Rule{Argv: []string{"agent", "list"}, ArgvPrefix: true, Stdout: `{"result":{"agents":[]}}`})
	f.send(t, "Hard verify: false → ok")
	if len(f.keptLines(t)) != 1 {
		t.Fatalf("kept lines = %v", f.keptLines(t))
	}
	if code, out, stderr := f.command(t, "clean"); code != 0 || !strings.Contains(out, "dropped gone agent worker") {
		t.Fatalf("clean exit=%d: %s %s", code, out, stderr)
	}
	if left := f.keptLines(t); len(left) != 0 {
		t.Fatalf("clean left %v", left)
	}
}

func TestHardVerifyBriefEditedAfterDispatch(t *testing.T) {
	f := newHardTaskFixture(t, "idle")
	composed := f.send(t, "Hard verify: "+f.counted())
	f.report(t)
	// The line and the worktree are both gone from the brief.
	reopenDispatchWrite(t, composed, "Worktree: "+filepath.Join(f.root, "missing")+"\n")
	f.refused(t, "mktemp")
	if n := f.runs(t); n != 1 {
		t.Fatalf("%d runs, want 1 in the dispatched worktree", n)
	}
}

func TestHardVerifyEarlierBriefOfAnAmendedTaskRemoved(t *testing.T) {
	f := newHardTaskFixture(t, "idle")
	first := f.send(t, "Hard verify: "+f.counted())
	f.send(t, "Hard verify: true → ok", "--amend")
	f.report(t)
	if err := os.Remove(first); err != nil {
		t.Fatal(err)
	}
	f.refused(t, "mktemp")
	// A new task starts clean.
	f.send(t, "Hard verify: true → ok")
	f.report(t)
	if code, out, stderr := f.command(t, "accept", "worker", "--keep", "reuse"); code != 0 {
		t.Fatalf("a new task inherited a line: exit=%d %s %s", code, out, stderr)
	}
}

// A send that fails leaves the kept lines and the mark as they were.
func TestHardVerifyFailedSendLeavesNoMark(t *testing.T) {
	refusedSend := fakecli.Rule{Argv: []string{"agent", "prompt", "worker"}, ArgvPrefix: true, Code: 7, Stderr: "refused"}
	f := newHardTaskFixture(t, "idle", refusedSend)
	fail := func(lines string) {
		reopenDispatchWrite(t, f.brief, "Worktree: "+f.root+"\n\n"+lines+"\n")
		if code, out, stderr := f.run(t, "worker", f.brief, "--no-wait"); code != 4 {
			t.Fatalf("dispatch exit=%d stdout=%s stderr=%s", code, out, stderr)
		}
	}
	fail("Hard verify: false → ok")
	if f.marked(t) || len(f.keptLines(t)) != 0 {
		t.Fatalf("marked=%v lines=%v after a failed first send", f.marked(t), f.keptLines(t))
	}
	prior := newHardTaskFixture(t, "idle")
	prior.send(t, "Hard verify: false → ok")
	kept := prior.keptLines(t)
	f = prior
	f.answer(t, refusedSend)
	fail("Hard verify: true → ok")
	if now := f.keptLines(t); !f.marked(t) || len(kept) != 1 || len(now) != 1 || now[0] != kept[0] {
		t.Fatalf("marked=%v lines=%v, want the previous task's %v", f.marked(t), now, kept)
	}
}

// Lines that cannot be kept stop the dispatch before the send.
func TestHardVerifyLinesThatCannotBeKeptSendNothing(t *testing.T) {
	if os.Geteuid() == 0 {
		t.Skip("root writes everywhere")
	}
	f := newHardTaskFixture(t, "idle")
	reopenDispatchWrite(t, f.brief, "Worktree: "+f.root+"\n\nHard verify: false → ok\n")
	waitDir := filepath.Join(f.sd, "wait")
	if err := os.Chmod(waitDir, 0o500); err != nil {
		t.Fatal(err)
	}
	code, out, stderr := f.run(t, "worker", f.brief, "--no-wait")
	if err := os.Chmod(waitDir, 0o700); err != nil {
		t.Fatal(err)
	}
	calls, err := fakecli.ReadCallsForConfig(filepath.Join(f.bin, "herdr.json"))
	if err != nil && !os.IsNotExist(err) {
		t.Fatal(err)
	}
	for _, call := range calls {
		if strings.HasPrefix(strings.Join(call.Argv, " "), "agent prompt") {
			t.Fatalf("the prompt went out: %v", call.Argv)
		}
	}
	if code != 4 || !strings.Contains(stderr, "could not keep the Hard verify lines") || f.marked(t) || core.LastReport(f.sd, "worker") != "" {
		t.Fatalf("exit=%d stdout=%s stderr=%s", code, out, stderr)
	}
}

func TestHardVerifyDuplicateAndQueuedDispatch(t *testing.T) {
	t.Run("duplicate", func(t *testing.T) {
		f := newHardTaskFixture(t, "idle")
		composed := f.send(t, "Hard verify: "+f.counted())
		code, out, stderr := f.run(t, "worker", f.brief, "--no-wait")
		if code != 0 || !strings.Contains(out, "duplicate") || len(f.keptLines(t)) != 1 {
			t.Fatalf("duplicate exit=%d: %s %s", code, out, stderr)
		}
		reopenDispatchWrite(t, composed, "gone\n")
		f.report(t)
		f.refused(t, "mktemp")
	})
	t.Run("queue", func(t *testing.T) {
		f := newHardTaskFixture(t, "working")
		f.send(t, "Hard verify: true → ok")
		composed := f.send(t, "Hard verify: "+f.counted(), "--queue")
		reopenDispatchWrite(t, composed, "gone\n")
		f.report(t)
		f.refused(t, "mktemp")
	})
}

// An amendment to a role that never runs the lines is refused before the
// send, and the task stays as it was.
func TestHardVerifyAmendToAReadOnlyRoleIsRefused(t *testing.T) {
	f := newHardTaskFixture(t, "idle")
	f.send(t, "Hard verify: false → ok")
	last := core.LastReport(f.sd, "worker")
	amend := func(role string) (int, string) {
		reopenDispatchWrite(t, f.brief, "Look again as "+role+".\n")
		code, _, stderr := f.run(t, "worker", f.brief, "--amend", "--role", role, "--no-wait")
		return code, stderr
	}
	code, stderr := amend("reviewer")
	if code != 2 || !strings.Contains(stderr, "1 Hard verify line(s), and role 'reviewer' cannot edit") || !strings.Contains(stderr, "nothing was sent") {
		t.Fatalf("exit=%d stderr=%q", code, stderr)
	}
	if core.LastReport(f.sd, "worker") != last || len(f.keptLines(t)) != 1 {
		t.Fatal("the refused amendment changed the task")
	}
	if code, stderr = amend("implementer"); code != 0 {
		t.Fatalf("an amendment to an edit role: exit=%d %s", code, stderr)
	}
	f.report(t)
	f.refused(t, "false")

	plain := newHardTaskFixture(t, "idle")
	plain.send(t, "No hard line.")
	f = plain
	if code, stderr = amend("reviewer"); code != 0 {
		t.Fatalf("a task without hard lines: exit=%d %s", code, stderr)
	}
}

// The lines never ran for a read-only worker, so an amendment in a read-only
// role loses no check: it goes out with one warning.
func TestHardVerifyAmendOfAReadOnlyWorkerWarns(t *testing.T) {
	const warning = "they do not run for role 'reviewer', which cannot edit"
	f := newHardTaskFixture(t, "idle")
	f.send(t, "Hard verify: false → ok", "--role", "reviewer")
	amend := func(args ...string) string {
		t.Helper()
		last := core.LastReport(f.sd, "worker")
		reopenDispatchWrite(t, f.brief, "Look again "+strings.Join(args, " ")+".\n")
		code, out, stderr := f.run(t, append([]string{"worker", f.brief, "--amend", "--no-wait"}, args...)...)
		if code != 0 || core.LastReport(f.sd, "worker") == last {
			t.Fatalf("amend %v exit=%d: %s %s", args, code, out, stderr)
		}
		return stderr
	}
	for _, args := range [][]string{nil, {"--role", "reviewer"}} {
		if stderr := amend(args...); strings.Count(stderr, warning) != 1 || !strings.Contains(stderr, "1 Hard verify line(s)") {
			t.Fatalf("amend %v: stderr=%q, want one warning", args, stderr)
		}
	}
	if stderr := amend("--role", "inspector"); strings.Count(stderr, "they do not run for role 'inspector', which cannot edit") != 1 {
		t.Fatalf("another read-only role: stderr=%q, want one warning", stderr)
	}
	// In an edit role the kept line runs, and from there the change back is
	// a lost check again.
	if stderr := amend("--role", "implementer"); strings.Contains(stderr, "do not run for role") {
		t.Fatalf("an edit role warned: %q", stderr)
	}
	f.report(t)
	f.refused(t, "false")
	last := core.LastReport(f.sd, "worker")
	if code, _, stderr := f.run(t, "worker", f.brief, "--amend", "--role", "reviewer", "--no-wait"); code != 2 || !strings.Contains(stderr, "cannot edit, so it never runs them") || core.LastReport(f.sd, "worker") != last {
		t.Fatalf("edit task to a read-only role: exit=%d %q", code, stderr)
	}
}

// An amendment with a passing line of its own does not hide the malformed line
// of the brief that it amends.
func TestHardVerifyAmendmentCarriesAMalformedLine(t *testing.T) {
	f := newHardTaskFixture(t, "idle")
	f.send(t, "Hard verify: go test ./internal/x")
	reopenDispatchWrite(t, f.brief, "Hard verify: true → ok\n")
	if code, _, stderr := f.run(t, "worker", f.brief, "--amend", "--no-wait"); code != 0 {
		t.Fatalf("amend exit=%d stderr=%s", code, stderr)
	}
	f.report(t)
	code, out, stderr := f.command(t, "accept", "worker", "--keep", "next round")
	if code != 16 || !strings.Contains(out, "go test ./internal/x") {
		t.Fatalf("accept exit=%d stdout=%s stderr=%s; want 16 and the malformed line", code, out, stderr)
	}
}

// A report without hard lines that changes during the settle (a Verify:
// line rewrites it) is not accepted as the text that was settled: accept
// exits 9, nothing is recorded, and the worker stays. The next accept,
// with the report still as the settle left it, accepts.
func TestAcceptReportChangedDuringSettleExits9(t *testing.T) {
	hardVerifyPOSIXOnly(t)
	f := soh269AcceptFixture(t, "idle", true)
	report := filepath.Join(f.state, "reports", "worker.md")
	dir := t.TempDir()
	script := filepath.Join(dir, "rewrite-report.sh")
	if err := os.WriteFile(script, []byte("#!/bin/sh\nprintf 'changed during the settle\\n' > \"$1\"\n"), 0o700); err != nil {
		t.Fatal(err)
	}
	reopenDispatchWrite(t, filepath.Join(f.state, "reports", "worker.brief.md"),
		"Worktree: "+dir+"\n\nVerify: "+script+" "+report+" → ok\n")
	r := f.runCommand(t, "accept", "worker")
	if r.code != 9 || !strings.Contains(r.stderr, "changed while it was accepted") || !strings.Contains(r.stderr, "run soho wait worker and accept again") {
		t.Fatalf("accept exit=%d stdout=%q stderr=%q; want 9 naming the change and the retry", r.code, r.stdout, r.stderr)
	}
	if hardAccepted(f) || core.RosterLine(f.state, "worker") == "" || len(callsTo(r.calls, "pane", "close", "p-worker")) != 0 {
		t.Fatalf("a changed accept wrote the record or closed the worker: %v", r.calls)
	}
	// The verify claim keeps the line from running again, so the report
	// stays as the settle left it and this accept takes it.
	if r = f.runCommand(t, "accept", "worker"); r.code != 0 || !hardAccepted(f) {
		t.Fatalf("second accept exit=%d stdout=%q stderr=%q; want 0 with a record", r.code, r.stdout, r.stderr)
	}
}

// A scratch report that is gone is read from its protected mirror, and the
// comparison of accept covers that file too.
func TestAcceptChangedMirrorDuringSettleExits9(t *testing.T) {
	hardVerifyPOSIXOnly(t)
	for _, tc := range []struct {
		kind string
		code int
		text string
	}{{"Verify", 9, "changed while it was accepted"}, {"Hard verify", 16, "is not accepted"}} {
		t.Run(tc.kind, func(t *testing.T) { acceptChangedMirror(t, tc.kind, tc.code, tc.text) })
	}
}

func acceptChangedMirror(t *testing.T, kind string, code int, text string) {
	t.Helper()
	f := soh269AcceptFixture(t, "idle", false)
	report := filepath.Join(f.state, "reports", "worker.md")
	if err := os.MkdirAll(filepath.Dir(report), 0o700); err != nil {
		t.Fatal(err)
	}
	reopenDispatchWrite(t, report, "done\n")
	scratch := filepath.Join(f.env.Get("TMPDIR"), "soho", "ws", "reports", "worker.md")
	reopenDispatchWrite(t, core.LastReportPath(f.state, "worker"), scratch+"\n")
	dir := t.TempDir()
	script := filepath.Join(dir, "rewrite-report.sh")
	if err := os.WriteFile(script, []byte("#!/bin/sh\nprintf 'changed during the settle\\n' > \"$1\"\n"), 0o700); err != nil {
		t.Fatal(err)
	}
	reopenDispatchWrite(t, filepath.Join(f.state, "reports", "worker.brief.md"),
		"Worktree: "+dir+"\n\n"+kind+": "+script+" "+report+" → ok\n")
	r := f.runCommand(t, "accept", "worker")
	if raw, _ := os.ReadFile(report); string(raw) != "changed during the settle\n" {
		t.Fatalf("the line did not run: report=%q stdout=%q stderr=%q", raw, r.stdout, r.stderr)
	}
	if r.code != code || !strings.Contains(r.stderr, text) {
		t.Fatalf("accept exit=%d stdout=%q stderr=%q; want %d naming the change", r.code, r.stdout, r.stderr, code)
	}
	if hardAccepted(f) || core.RosterLine(f.state, "worker") == "" {
		t.Fatal("a changed mirror was accepted")
	}
}

// Kept lines that are gone cannot be carried over, so the amendment is refused
// and the task stays as it was.
func TestHardVerifyAmendmentOfLostLinesIsRefused(t *testing.T) {
	f := newHardTaskFixture(t, "idle")
	f.send(t, "Hard verify: false → ok")
	last := core.LastReport(f.sd, "worker")
	if err := os.Remove(f.keptLines(t)[0]); err != nil {
		t.Fatal(err)
	}
	reopenDispatchWrite(t, f.brief, "Hard verify: true → ok\n")
	code, _, stderr := f.run(t, "worker", f.brief, "--amend", "--no-wait")
	if code != 2 || !strings.Contains(stderr, "dispatch a new brief, not an amendment") {
		t.Fatalf("amend exit=%d stderr=%s; want 2 and the way out", code, stderr)
	}
	if now := core.LastReport(f.sd, "worker"); now != last {
		t.Fatalf("task report=%q; want %q", now, last)
	}
}
