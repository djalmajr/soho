package cli

// Cursor and Gemini retired with SoHo 0.5.0: a dispatch onto a roster row
// of a retired kind is refused at the entry, before the first transport
// call, task state write or report pointer — the pane, the roster row and
// every wait marker keep their exact state, so the operator can still
// release or reopen the worker. A --no-wait consumer reads the refusal in
// the existing error vocabulary with cause "retired-kind". The former
// Cursor startup preflight, rechecks and MCP-dialog gates left with the
// kind; the Agy sign-in admission below is the screen gate that remains,
// and the wait-phase MCP coverage lives in dispatch_mcp_wait_test.go.

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/djalmajr/soho/internal/jsonjs"
	"github.com/djalmajr/soho/internal/kinds"
	"github.com/djalmajr/soho/internal/startup"
	"github.com/djalmajr/soho/internal/taskreport"
	"github.com/djalmajr/soho/internal/testutil/fakecli"
)

// cursorTUIScreen is the historical cursor-agent booting screen with a live
// composer; it now serves as a generic safe composer screen for the kinds
// that still dispatch.
const cursorTUIScreen = "cursor ready\n❯ booting\n"

func setDispatchPlatform(t *testing.T, goos string) {
	t.Helper()
	old := startup.CurrentPlatform
	startup.CurrentPlatform = func() string { return goos }
	t.Cleanup(func() { startup.CurrentPlatform = old })
}

// newDispatchKindFixture records a roster row for one kind in an otherwise
// idle fixture: the dispatch's visible reads all see the given screen.
func newDispatchKindFixture(t *testing.T, kind, screen, settle string, failedRead bool, extra ...fakecli.Rule) *dispatchArrivalFixture {
	t.Helper()
	visible := fakecli.Rule{Argv: []string{"agent", "read", "worker", "--source", "visible"}, ArgvPrefix: true, Stdout: screen}
	if failedRead {
		visible.Stdout = ""
		visible.Code = 1
		visible.Stderr = `{"error":{"code":"read_failed","message":"the fake read failed"}}`
	}
	f := newDispatchArrivalFixture(t, "idle", 1, 1, "", settle, append([]fakecli.Rule{visible}, extra...)...)
	roster := "# name\tpane\tkind\trole\tfamily\tcreated_pane\tcwd\tstarted\tmodel\tapprovals\troles\tlane\tmode\targs\teffort\n" +
		"worker\tw0test:p0a\t" + kind + "\timplementer\t" + kinds.KindFamily(kind) + "\t0\t\tnow\t\ttask\timplementer\t\t\t\thigh\n"
	if err := os.WriteFile(filepath.Join(f.state, "ws", "agents.tsv"), []byte(roster), 0o600); err != nil {
		t.Fatalf("roster: %v", err)
	}
	return f
}

// workingArrivalRules is the post-send state of a normal agent: idle (seq
// 1) before the send, working (seq 2) at the arrival probes — the seq rise
// is the arrival proof the check window needs.
func workingArrivalRules() []fakecli.Rule {
	return []fakecli.Rule{
		{Argv: []string{"agent", "get", "worker"}, Call: 1, Stdout: `{"result":{"agent":{"agent_status":"idle","state_change_seq":1}}}`},
		{Argv: []string{"agent", "get", "worker"}, ArgvPrefix: true, Stdout: `{"result":{"agent":{"agent_status":"working","state_change_seq":2}}}`},
	}
}

// dispatchCalls reads the fake herdr's call log.
func dispatchCalls(t *testing.T, f *dispatchArrivalFixture) []fakecli.Call {
	t.Helper()
	calls, err := fakecli.ReadCalls(filepath.Join(f.bin, "herdr.calls.jsonl"))
	if err != nil {
		t.Fatalf("the fake call log is unreadable: %v", err)
	}
	return calls
}

// dispatchAssertNoInput reports when the dispatch typed or sent a key to
// the agent: a refusal must leave the pane untouched.
func dispatchAssertNoInput(t *testing.T, calls []fakecli.Call) {
	t.Helper()
	for _, call := range calls {
		if len(call.Argv) >= 2 && call.Argv[0] == "agent" && (call.Argv[1] == "prompt" || call.Argv[1] == "send-keys") {
			t.Fatalf("the dispatch typed into the dialog: %#v", call)
		}
	}
}

// dispatchAssertNoTaskArtifacts reports when the refusal touched the task
// state: no task-report pointer, no last-report file (unless the test
// pre-created it, for --amend), no composed brief or sidecar.
func dispatchAssertNoTaskArtifacts(t *testing.T, f *dispatchArrivalFixture, allowLastReport bool) {
	t.Helper()
	if _, err := os.Stat(filepath.Join(f.state, "ws", "task-report-worker.json")); err == nil {
		t.Fatalf("the refusal wrote the task-report pointer")
	}
	if !allowLastReport {
		if _, err := os.Stat(filepath.Join(f.state, "ws", "last-report-worker")); err == nil {
			t.Fatalf("the refusal wrote the last-report")
		}
	}
	briefs, err := os.ReadDir(filepath.Join(f.state, "ws", "briefs"))
	if err != nil {
		t.Fatalf("briefs: %v", err)
	}
	if len(briefs) != 0 {
		t.Fatalf("the refusal wrote brief artifacts: %v", briefs)
	}
}

// dispatchCallsLogged reads a fake herdr call log; a log that was never
// created recorded zero calls, which is what a refusal must leave behind.
func dispatchCallsLogged(t *testing.T, logPath string) []fakecli.Call {
	t.Helper()
	calls, err := fakecli.ReadCalls(logPath)
	if os.IsNotExist(err) {
		return nil
	}
	if err != nil {
		t.Fatalf("the fake call log is unreadable: %v", err)
	}
	return calls
}

func TestDispatchRetiredKindRefusedBeforeAnyCall(t *testing.T) {
	for _, retired := range []string{"cursor", "gemini"} {
		for _, noWait := range []bool{false, true} {
			name := retired
			if noWait {
				name += "/no-wait"
			} else {
				name += "/blocking"
			}
			t.Run(name, func(t *testing.T) {
				f := newDispatchKindFixture(t, retired, cursorTUIScreen, "0", false)
				sd := filepath.Join(f.state, "ws")
				rosterPath := filepath.Join(sd, "agents.tsv")
				rawRoster, err := os.ReadFile(rosterPath)
				if err != nil {
					t.Fatal(err)
				}
				preserved := map[string]string{
					filepath.Join(sd, "wait", "worker.queued"):       "previous queue\n",
					filepath.Join(sd, "wait", "worker.not-received"): "previous delivery\n",
					filepath.Join(sd, "wait", "worker.approvals"):    "2\n",
					filepath.Join(sd, "last-report-worker"):          "the prior last-report\n",
					taskreport.TaskReportPointerPath(sd, "worker"):   "{\"version\":1}\n",
				}
				for path, value := range preserved {
					if err := os.WriteFile(path, []byte(value), 0o600); err != nil {
						t.Fatal(err)
					}
				}
				args := []string{"worker", f.brief}
				if noWait {
					args = append(args, "--no-wait")
				} else {
					args = append(args, "--timeout", "2s")
				}
				code, out, errText := f.run(t, args...)
				if code != 2 {
					t.Fatalf("exit=%d stdout=%q stderr=%q", code, out, errText)
				}
				if !strings.Contains(errText, "worker kind '"+retired+"' is retired") || !strings.Contains(errText, "nothing was sent") {
					t.Fatalf("the refusal names the retired kind: %q", errText)
				}
				if noWait {
					if !strings.Contains(out, `"wait_status":"error"`) || !strings.Contains(out, `"cause":"retired-kind"`) || !strings.Contains(out, `"kind":"`+retired+`"`) || !strings.Contains(out, `"report_exists":false`) {
						t.Fatalf("the --no-wait refusal JSON is not machine-readable: %s", out)
					}
				} else if out != "" {
					t.Fatalf("the blocking refusal printed %q, want nothing on stdout", out)
				}
				// Zero transport calls of any kind: not even a read.
				calls := dispatchCallsLogged(t, filepath.Join(f.bin, "herdr.calls.jsonl"))
				if len(calls) != 0 {
					t.Fatalf("the retired dispatch touched the transport: %#v", calls)
				}
				if raw, err := os.ReadFile(rosterPath); err != nil || string(raw) != string(rawRoster) {
					t.Fatalf("the refusal changed the roster: %q err=%v", raw, err)
				}
				for path, want := range preserved {
					got, err := os.ReadFile(path)
					if err != nil || string(got) != want {
						t.Fatalf("the refusal touched %s: %q err=%v", filepath.Base(path), got, err)
					}
				}
				if briefs, err := os.ReadDir(filepath.Join(f.state, "ws", "briefs")); err != nil || len(briefs) != 0 {
					t.Fatalf("the refusal wrote brief artifacts: %v err=%v", briefs, err)
				}
			})
		}
	}
}

func TestDispatchRetiredKindAmendKeepsLastReport(t *testing.T) {
	// The refusal is independent of --queue, --resend and --amend: the
	// retired row refuses under each flag with the task state intact.
	for _, flag := range []string{"--queue", "--resend", "--amend"} {
		f := newDispatchKindFixture(t, "cursor", cursorTUIScreen, "0", false)
		lastReport := filepath.Join(f.state, "ws", "last-report-worker")
		if err := os.WriteFile(lastReport, []byte("the prior last-report\n"), 0o600); err != nil {
			t.Fatal(err)
		}
		code, out, errText := f.run(t, "worker", f.brief, "--no-wait", flag)
		if code != 2 || !strings.Contains(errText, "worker kind 'cursor' is retired") {
			t.Fatalf("flag=%s exit=%d stdout=%q stderr=%q", flag, code, out, errText)
		}
		if calls := dispatchCallsLogged(t, filepath.Join(f.bin, "herdr.calls.jsonl")); len(calls) != 0 {
			t.Fatalf("flag=%s touched the transport: %#v", flag, calls)
		}
		if data, err := os.ReadFile(lastReport); err != nil || string(data) != "the prior last-report\n" {
			t.Fatalf("flag=%s touched the last-report: %q err=%v", flag, data, err)
		}
	}
}

func TestDispatchActiveKindControlStillSends(t *testing.T) {
	// Control on the same fixture: the identical screen on an active kind
	// is not refused — the retired refusal is kind-driven, not fixture
	// noise.
	f := newDispatchKindFixture(t, "grok", cursorTUIScreen, "0", false,
		fakecli.Rule{Argv: []string{"agent", "get", "worker"}, Call: 1, Stdout: `{"result":{"agent":{"agent_status":"idle","state_change_seq":1}}}`},
		fakecli.Rule{Argv: []string{"agent", "get", "worker"}, ArgvPrefix: true, Stdout: `{"result":{"agent":{"agent_status":"working","state_change_seq":2}}}`},
	)
	code, out, errText := f.run(t, "worker", f.brief, "--no-wait")
	if code != 0 || !strings.Contains(out, `"wait_status":"submitted"`) {
		t.Fatalf("exit=%d stdout=%q stderr=%q", code, out, errText)
	}
	if strings.Contains(out, "retired") {
		t.Fatalf("the active dispatch mentions retirement: %s", out)
	}
}

func TestDispatchAgyLoginAdmission(t *testing.T) {
	const login = "Welcome to the Antigravity CLI. You are currently not signed in.\nSelect login method:\n> 1. Google OAuth\n"
	const ready = "Agy ready\n❯ "
	readVisible := []string{"agent", "read", "worker", "--source", "visible"}
	for _, tc := range []struct {
		name, flag  string
		blockAt     int
		check       bool
		wantPrompts int
	}{
		{"preflight", "", 1, false, 0},
		{"queue", "--queue", 1, false, 0},
		{"resend", "--resend", 1, false, 0},
		{"amend", "--amend", 1, false, 0},
		{"after claim", "--queue", 2, false, 0},
		{"before retry", "", 5, true, 1},
		{"unreadable", "", -1, false, 1},
		{"stale transcript", "", 0, false, 1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			rules := []fakecli.Rule{}
			if tc.blockAt > 0 {
				rules = append(rules, fakecli.Rule{Argv: readVisible, Call: tc.blockAt, Stdout: login})
			} else if tc.blockAt < 0 {
				rules = append(rules, fakecli.Rule{Argv: readVisible, Code: 1, Stderr: "fixture read failed"})
			}
			rules = append(rules, fakecli.Rule{Argv: readVisible, Stdout: login + ready})
			f := newDispatchArrivalFixture(t, "idle", 1, 1, "", "0", rules...)
			sd := filepath.Join(f.state, "ws")
			roster := "worker\tw0test:p0a\tagy\timplementer\tgoogle\t0\t\tnow\t\ttask\timplementer\t\t\t\thigh\n"
			if err := os.WriteFile(filepath.Join(sd, "agents.tsv"), []byte(roster), 0o600); err != nil {
				t.Fatal(err)
			}
			if !tc.check {
				f.env["SOHO_PROMPT_CHECK_SECONDS"] = "0"
			}
			priorReport := filepath.Join(sd, "reports", "prior.md")
			priorPointer := jsonjs.O("version", 1, "task_report", priorReport, "current", priorReport, "history", []any{}, "pane", "w0test:p0a")
			preserved := map[string]string{
				taskreport.TaskReportPointerPath(sd, "worker"):    jsonjs.Stringify(priorPointer) + "\n",
				filepath.Join(sd, "last-report-worker"):           priorReport + "\n",
				filepath.Join(sd, "wait", "worker.queued"):        "previous queue\n",
				filepath.Join(sd, "wait", "worker.not-received"):  "previous delivery\n",
				filepath.Join(sd, "wait", "worker.submit-failed"): "previous failure\n",
			}
			for path, value := range preserved {
				if err := os.WriteFile(path, []byte(value), 0o600); err != nil {
					t.Fatal(err)
				}
			}
			args := []string{"worker", f.brief, "--no-wait"}
			if tc.flag != "" {
				args = append(args, tc.flag)
			}
			code, out, warnings := f.run(t, args...)
			if tc.blockAt > 0 {
				if code != 7 || !strings.Contains(out, `"wait_status":"blocked"`) || !strings.Contains(out, `"cause":"agy-startup-sign-in-required"`) || !strings.Contains(out, `"startup_evidence":{"state":"idle","reason":"sign-in-required","source":"visible"}`) || !strings.Contains(warnings, "Agy requires Google OAuth sign-in") {
					t.Fatalf("exit=%d stdout=%q stderr=%q", code, out, warnings)
				}
				for path, want := range preserved {
					got, err := os.ReadFile(path)
					if err != nil || string(got) != want {
						t.Fatalf("prior %s = %q, err=%v, want %q", filepath.Base(path), got, err, want)
					}
				}
				if tc.blockAt == 1 {
					entries, err := os.ReadDir(filepath.Join(sd, "briefs"))
					if err != nil || len(entries) != 0 {
						t.Fatalf("initial refusal wrote brief artifacts: %v, %v", entries, err)
					}
				}
			} else if code != 0 || !strings.Contains(out, `"wait_status":"submitted"`) || strings.Contains(out, "startup_evidence") {
				t.Fatalf("exit=%d stdout=%q stderr=%q", code, out, warnings)
			}
			prompts := 0
			for _, call := range dispatchCalls(t, f) {
				if len(call.Argv) < 2 {
					continue
				}
				switch strings.Join(call.Argv[:2], " ") {
				case "agent prompt":
					prompts++
				case "agent send-keys", "pane send-keys", "pane send-text":
					t.Fatalf("unexpected input: %#v", call)
				}
			}
			if prompts != tc.wantPrompts {
				t.Fatalf("prompt calls=%d, want %d", prompts, tc.wantPrompts)
			}
		})
	}
}
