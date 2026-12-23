package cli

// SOH-944: the commands that read exit 16 of a settle — accept, release
// --close and a blocking dispatch — and the refusal of collaborate start.

import (
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"

	"github.com/djalmajr/soho/internal/core"
	"github.com/djalmajr/soho/internal/jsonjs"
	"github.com/djalmajr/soho/internal/platform"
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
		if n := strings.Count(r.stderr, "soho: accept: 'worker' is not accepted"); n != 1 || !strings.Contains(r.stderr, "send a correction, or close the worker without acceptance: soho release worker --close") {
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
	const note = "soho: release: the Hard verify check of 'worker' did not pass"
	for _, tc := range []struct {
		name, command string
		settle, says  bool
	}{
		{"failed", "false", true, true},
		{"never settled", "true", false, true},
		{"passed", "true", true, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := hardAcceptFixture(t, tc.command)
			if tc.settle {
				f.runCommand(t, "wait", "worker", "--timeout", "10s")
			}
			r := f.runCommand(t, "release", "worker", "--close")
			if r.code != 0 || core.RosterLine(f.state, "worker") != "" || len(callsTo(r.calls, "pane", "close", "p-worker")) != 1 {
				t.Fatalf("release exit=%d stderr=%q; want it closed", r.code, r.stderr)
			}
			if got := strings.Contains(r.stderr, note); got != tc.says {
				t.Fatalf("note present = %v, want %v: %q", got, tc.says, r.stderr)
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
