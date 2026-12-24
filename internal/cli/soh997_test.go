package cli

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/djalmajr/soho/internal/core"
	"github.com/djalmajr/soho/internal/herdr"
	"github.com/djalmajr/soho/internal/opencodestate"
	"github.com/djalmajr/soho/internal/platform"
	"github.com/djalmajr/soho/internal/testutil/fakecli"
	"github.com/djalmajr/soho/internal/transport"
)

// SOH-997: dispatch, compact, release and reopen use the account that the
// roster row records. Every case has the files of both accounts.

// accountField is the account column for name=folder pairs, in the order given.
func accountField(pairs ...string) string {
	escape := strings.NewReplacer("%", "%25", "/", "%2F", `\`, "%5C", ":", "%3A", " ", "+", "=", "%3D", ",", "%2C", "+", "%2B")
	items := []string{}
	for i := 0; i < len(pairs); i += 2 {
		items = append(items, pairs[i]+"="+escape.Replace(pairs[i+1]))
	}
	return "account:v1:" + strings.Join(items, ",")
}

// recordWorkerAccount writes field into column 23 of the row of "worker".
func recordWorkerAccount(t *testing.T, roster, field string) {
	t.Helper()
	data, err := os.ReadFile(roster)
	if err != nil {
		t.Fatal(err)
	}
	lines, found := strings.Split(string(data), "\n"), false
	for i, line := range lines {
		if !strings.HasPrefix(line, "worker\t") {
			continue
		}
		row := strings.Split(line, "\t")
		for len(row) < 24 {
			row = append(row, "")
		}
		row[23], found = field, true
		lines[i] = strings.Join(row, "\t")
	}
	if !found {
		t.Fatal("the roster has no worker row")
	}
	writeCLIFile(t, roster, strings.Join(lines, "\n"))
}

func TestSoh997DispatchCodexReadersUseTheWorkerAccount(t *testing.T) {
	const drops = "[shell_environment_policy]\ninclude_only = [\"PATH\"]\n"
	const admits = "[shell_environment_policy]\ninclude_only = [\"WAYLAND_DISPLAY\"]\n"
	for _, tc := range []struct {
		name, field string
		warn        bool
	}{
		{"the worker's account", "worker", true},
		{"a field that cannot be read takes no account", "account:v9:", false},
		{"a value that is not kept takes no account", "account:v1:CODEX_HOME?", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := newDispatchArrivalFixture(t, "idle", 1, 2, "", "0")
			f.env["SOHO_PROMPT_CHECK_SECONDS"], f.env["WAYLAND_DISPLAY"] = "0", "display-value"
			caller, worker := filepath.Join(f.root, "caller-codex"), filepath.Join(f.root, "worker-codex")
			f.env["CODEX_HOME"] = caller
			callerPolicy, field := drops, tc.field
			if field == "worker" {
				callerPolicy, field = admits, accountField("CODEX_HOME", worker)
			}
			writeCLIFile(t, filepath.Join(caller, "config.toml"), callerPolicy)
			writeCLIFile(t, filepath.Join(worker, "config.toml"), drops)
			writeCLIFile(t, f.brief, "Type: ui\n\n# Goal\n\nDispatch.\n")
			recordWorkerAccount(t, filepath.Join(f.state, "ws", "agents.tsv"), field)
			asked := ""
			old := dispatchCodexSupportsNoDaemon
			dispatchCodexSupportsNoDaemon = func(env platform.Env, _ string) bool { asked = env.Get("CODEX_HOME"); return false }
			t.Cleanup(func() { dispatchCodexSupportsNoDaemon = old })
			code, out, stderr := f.run(t, "worker", f.brief, "--no-wait")
			if got := strings.Contains(stderr, "does not receive WAYLAND_DISPLAY"); code != 0 || got != tc.warn {
				t.Fatalf("exit=%d warned=%v want %v: %s%s", code, got, tc.warn, out, stderr)
			}
			if want := map[bool]string{true: worker}[tc.field == "worker"]; asked != want {
				t.Fatalf("the help probe ran with CODEX_HOME=%q want %q", asked, want)
			}
			if strings.Contains(out+stderr, worker) {
				t.Fatalf("the output shows the folder: %s%s", out, stderr)
			}
		})
	}
}

func TestSoh997DispatchClaudeTranscriptOfTheWorkerAccount(t *testing.T) {
	pinDispatchClock(t)
	f := newClaudeDispatchFixture(t, "working", 5, "id", claudeTranscriptSession, "0")
	f.seedTranscript(t, claudeTranscriptLine("user", "earlier"))
	worker := f.env["CLAUDE_CONFIG_DIR"]
	relative, err := filepath.Rel(worker, f.transcript)
	if err != nil {
		t.Fatal(err)
	}
	f.env["CLAUDE_CONFIG_DIR"] = t.TempDir()
	writeCLIFile(t, filepath.Join(f.env["CLAUDE_CONFIG_DIR"], relative), claudeTranscriptLine("user", "earlier")+"\n")
	recordWorkerAccount(t, filepath.Join(f.state, "ws", "agents.tsv"), accountField("CLAUDE_CONFIG_DIR", worker))
	withEarlierReport(t, f)
	appendTranscriptLine(t, f, claudeTranscriptLine("user", claudeDispatchText(f.composed, f.report, true)))
	code, out, stderr := f.run(t, "worker", f.brief, "--amend", "--no-wait")
	if code != 0 || dispatchOutputStatus(t, out) != "queued" {
		t.Fatalf("the transcript of the worker's account did not prove the arrival: exit=%d %s%s", code, out, stderr)
	}
}

func TestSoh997DispatchCopilotReceiptOfTheWorkerAccount(t *testing.T) {
	t.Run("a session known before the send", func(t *testing.T) {
		soh997CopilotDispatch(t, func(t *testing.T) *copilotDispatchFixture {
			return newCopilotDispatchFixture(t, "idle", 1, copilotTranscriptSession, "", "0")
		})
	})
	t.Run("a session published by the send", func(t *testing.T) {
		soh997CopilotDispatch(t, func(t *testing.T) *copilotDispatchFixture {
			return newCopilotColdDispatchFixture(t, "idle", 1, "id", copilotTranscriptSession, copilotSessionHeader(copilotTranscriptSession))
		})
	})
}

func soh997CopilotDispatch(t *testing.T, fixture func(*testing.T) *copilotDispatchFixture) {
	t.Helper()
	pinDispatchClock(t)
	f := fixture(t)
	f.seedCopilotEvents(t, copilotSessionHeader(copilotTranscriptSession))
	worker := f.env["COPILOT_HOME"]
	f.env["COPILOT_HOME"] = t.TempDir()
	callerEvents := copilotEventsPath(t, f.dispatchArrivalFixture, copilotTranscriptSession)
	writeCLIFile(t, callerEvents, copilotSessionHeader(copilotTranscriptSession)+"\n")
	recordWorkerAccount(t, filepath.Join(f.state, "ws", "agents.tsv"), accountField("COPILOT_HOME", worker))
	appendCopilotReceipt(t, f, func(sent string) string { return copilotReceiptLine(sent) })
	code, out, stderr := f.run(t, "worker", f.brief, "--no-wait")
	if code != 0 || dispatchOutputStatus(t, out) != "submitted" {
		t.Fatalf("the events of the worker's account did not prove the arrival: exit=%d %s%s", code, out, stderr)
	}
}

// The first send to a pane without a session yet goes through the probe.
func TestSoh997DispatchCopilotProbeOfTheWorkerAccount(t *testing.T) {
	account := platform.Env{"COPILOT_HOME": t.TempDir()}
	caller := t.TempDir()
	bin := t.TempDir()
	if _, err := fakecli.Install(t, bin, "herdr", []fakecli.Rule{{Argv: []string{"agent", "get", "worker"}, Stdout: copilotAgentGet("idle", 1, "id", copilotTranscriptSession)}}); err != nil {
		t.Fatal(err)
	}
	env := platform.Env{"PATH": bin, "SOHO_FAKECLI_CONFIG": bin, "COPILOT_HOME": caller, "HOME": caller}
	for _, root := range []string{account["COPILOT_HOME"], caller} {
		line := copilotSessionHeader(copilotTranscriptSession) + "\n"
		if root != caller {
			line += copilotReceiptLine("first second token-997") + "\n"
		}
		writeCLIFile(t, filepath.Join(root, "session-state", copilotTranscriptSession, "events.jsonl"), line)
	}
	if got := herdr.CopilotReceiptProbe("worker", env, "first", "second", "token-997"); got != 0 {
		t.Fatalf("the control failed: the caller's file gives %d", got)
	}
	reply := herdr.WithAccount(nil, env, account).CopilotReceiptProbe(t.Context(), transport.Target{ID: "worker"}, "first", "second", "token-997")
	if !reply.Valid || reply.Value != 1 {
		t.Fatalf("the probe read another account: %+v", reply)
	}
}

func TestSoh997CompactClaudeTranscriptOfTheWorkerAccount(t *testing.T) {
	const cwd = "/tmp/dot_work_1"
	for _, inWorker := range []bool{true, false} {
		f := newCompactFixture(t, "claude", []fakecli.Rule{
			{Argv: []string{"agent", "get", "worker"}, Stdout: claudeAgentGetJSON("idle", cwd)},
			{Argv: []string{"pane", "send-text", "p1", "/compact"}, Stdout: `{"result":{}}`},
			{Argv: []string{"pane", "send-keys", "p1", "Enter"}, Stdout: `{"result":{}}`},
			{Argv: compactReadArgv("worker"), ArgvPrefix: true, Stdout: "older conversation\n"},
		})
		caller, worker := filepath.Join(f.root, "caller"), filepath.Join(f.root, "worker")
		f.env["CLAUDE_CONFIG_DIR"] = caller
		want, holder := "missing", caller
		if inWorker {
			want, holder = "counted", worker
		}
		writeCLIFile(t, filepath.Join(holder, "projects", herdr.ClaudeProjectDir(cwd), transcriptTestUUID+".jsonl"), `{"type":"user","content":"x"}`+"\n")
		recordWorkerAccount(t, filepath.Join(f.env["SOHO_DIR"], "ws", "agents.tsv"), accountField("CLAUDE_CONFIG_DIR", worker))
		code, out, stderr := f.run(t, "compact", "worker", "--timeout", "3000")
		if code != 9 || compactJSON(t, out)["transcript"] != want {
			t.Fatalf("exit=%d want transcript %s: %s%s", code, want, out, stderr)
		}
	}
}

// openCodeAccounts gives the caller and the worker a state folder each, both
// with the same tabs, and a fake CLI that records the folder it ran for.
func openCodeAccounts(t *testing.T, env platform.Env, bin, root, wdir string) (worker, callerTabs, workerTabs string, dataHomes func() []string) {
	t.Helper()
	worker = filepath.Join(root, "worker account")
	env["XDG_DATA_HOME"], env["XDG_STATE_HOME"] = filepath.Join(root, "caller", "data"), filepath.Join(root, "caller", "state")
	_, callerTabs = opencodestate.Paths(env)
	workerTabs = filepath.Join(worker, "state", "opencode", "latest", "tui", "tabs.json")
	writeCLIFile(t, callerTabs, opencodeTabsFixture(wdir))
	writeCLIFile(t, workerTabs, opencodeTabsFixture(wdir))
	if _, err := fakecli.InstallWithOptions(t, bin, "opencode", workerSessionRules(t, wdir), fakecli.InstallOptions{CaptureEnv: []string{"XDG_DATA_HOME"}}); err != nil {
		t.Fatal(err)
	}
	return worker, callerTabs, workerTabs, func() []string {
		calls, err := fakecli.ReadCalls(filepath.Join(bin, "opencode.calls.jsonl"))
		if err != nil && !os.IsNotExist(err) {
			t.Fatal(err)
		}
		homes := []string{}
		for _, call := range calls {
			homes = append(homes, call.Env["XDG_DATA_HOME"])
		}
		return homes
	}
}

func openCodeAccountField(worker string) string {
	return accountField("XDG_DATA_HOME", filepath.Join(worker, "data"), "XDG_STATE_HOME", filepath.Join(worker, "state"))
}

func TestSoh997ReleaseOpenCodeOfTheWorkerAccount(t *testing.T) {
	for _, recorded := range []bool{true, false} {
		of := newOpenCodeReleaseFixture(t, false)
		worker, callerTabs, workerTabs, homes := openCodeAccounts(t, of.f.env, of.f.fakeDir, t.TempDir(), of.f.cwd)
		recordWorkerAccount(t, filepath.Join(of.f.state, "agents.tsv"), openCodeAccountField(worker))
		calls := 2
		if recorded {
			calls = 1
			if err := opencodestate.RecordSession(of.f.state, "worker", of.started, "ses_worker"); err != nil {
				t.Fatal(err)
			}
		}
		before := readTabsBytes(t, callerTabs)
		r := of.f.run(t, "worker", "--close", "--keep-procs")
		if r.code != 0 || r.stderr != "" {
			t.Fatalf("recorded=%v: code=%d stdout=%q stderr=%q", recorded, r.code, r.stdout, r.stderr)
		}
		got := homes()
		if len(got) != calls {
			t.Fatalf("recorded=%v: calls=%q want %d", recorded, got, calls)
		}
		for _, home := range got {
			if home != filepath.Join(worker, "data") {
				t.Fatalf("recorded=%v: opencode ran in %q, not in the worker's account", recorded, home)
			}
		}
		assertTabsFiltered(t, workerTabs, of.f.cwd)
		if after := readTabsBytes(t, callerTabs); after != before {
			t.Fatalf("recorded=%v: the caller's tabs changed: %s", recorded, after)
		}
	}
}

func TestSoh997ReleaseOpenCodeOfAnUnknownAccountDeletesNothing(t *testing.T) {
	for field, cause := range map[string]string{
		"account:v9:":                   "the account of the worker is not known",
		"account:v1:XDG_STATE_HOME?":    "XDG_STATE_HOME was set to a value that is not an absolute path",
		"account:v1:HOME-,USERPROFILE-": "opened without a home variable",
	} {
		t.Run(field, func(t *testing.T) {
			of := newOpenCodeReleaseFixture(t, false)
			_, callerTabs, workerTabs, homes := openCodeAccounts(t, of.f.env, of.f.fakeDir, t.TempDir(), of.f.cwd)
			recordWorkerAccount(t, filepath.Join(of.f.state, "agents.tsv"), field)
			if err := opencodestate.RecordSession(of.f.state, "worker", of.started, "ses_worker"); err != nil {
				t.Fatal(err)
			}
			before := readTabsBytes(t, callerTabs)
			r := of.f.run(t, "worker", "--close", "--keep-procs")
			if r.code != 0 || stderrLines(r.stderr) != 1 || !strings.Contains(r.stderr, "was not cleaned") || !strings.Contains(r.stderr, cause) {
				t.Fatalf("code=%d stderr=%q want one line with %q", r.code, r.stderr, cause)
			}
			if calls := homes(); len(calls) != 0 || readTabsBytes(t, callerTabs) != before || readTabsBytes(t, workerTabs) != before {
				t.Fatalf("something was deleted: calls=%q", calls)
			}
		})
	}
}

// Two workers of two accounts in one folder: each release cleans its own.
func TestSoh997ReleaseOpenCodeTwoAccountsInOneFolder(t *testing.T) {
	of := newOpenCodeReleaseFixture(t, false)
	worker, callerTabs, workerTabs, homes := openCodeAccounts(t, of.f.env, of.f.fakeDir, t.TempDir(), of.f.cwd)
	recordWorkerAccount(t, filepath.Join(of.f.state, "agents.tsv"), "account:v1:")
	other := strings.Split(core.RosterLine(of.f.state, "worker"), "\t")
	other[0], other[1], other[23] = "other", "p-other", openCodeAccountField(worker)
	core.RosterAppend(of.f.state, other)
	if r := of.f.run(t, "worker", "--close", "--keep-procs"); r.code != 0 || r.stderr != "" {
		t.Fatalf("code=%d stderr=%q", r.code, r.stderr)
	}
	assertTabsFiltered(t, callerTabs, of.f.cwd)
	if got := readTabsBytes(t, workerTabs); got != opencodeTabsFixture(of.f.cwd) {
		t.Fatalf("the tabs of the other account changed: %s", got)
	}
	for _, home := range homes() {
		if home != of.f.env["XDG_DATA_HOME"] {
			t.Fatalf("opencode ran in %q", home)
		}
	}
}

func TestSoh997DispatchRecordsTheOpenCodeSessionOfTheWorkerAccount(t *testing.T) {
	for _, known := range []bool{true, false} {
		f := newDispatchArrivalFixture(t, "idle", 1, 2, "", "0")
		f.env["SOHO_PROMPT_CHECK_SECONDS"] = "0"
		wdir := t.TempDir()
		started := core.NowStamp(time.Now().Add(-5 * time.Minute))
		sd := filepath.Join(f.state, "ws")
		writeCLIFile(t, filepath.Join(sd, "agents.tsv"), strings.Join([]string{"worker", "w0test:p0a", "opencode", "implementer", "opencode", "0", wdir, started, "p/m", "task", "implementer", "", "", "", "high"}, "\t")+"\n")
		worker, _, _, homes := openCodeAccounts(t, f.env, f.bin, t.TempDir(), wdir)
		field := openCodeAccountField(worker)
		if !known {
			field = "account:v9:"
		}
		recordWorkerAccount(t, filepath.Join(sd, "agents.tsv"), field)
		code, out, stderr := f.run(t, "worker", f.brief, "--no-wait")
		record, found, err := opencodestate.ReadSessionRecord(sd, "worker")
		if code != 0 || err != nil || found != known || known && record.ID != "ses_worker" {
			t.Fatalf("known=%v: exit=%d record=%+v found=%v err=%v: %s%s", known, code, record, found, err, out, stderr)
		}
		if got := homes(); known && (len(got) != 1 || got[0] != filepath.Join(worker, "data")) || !known && len(got) != 0 {
			t.Fatalf("known=%v: opencode ran in %q", known, got)
		}
	}
}

// A dispatch takes a released worker back with its account.
func TestSoh997DispatchReleasedWorkerKeepsTheAccount(t *testing.T) {
	f := newAdoptFixture(t)
	fields := strings.Split(f.row, "\t")
	for len(fields) < 23 {
		fields = append(fields, "")
	}
	f.row = strings.Join(append(fields, accountField("CODEX_HOME", t.TempDir())), "\t")
	f.writeRoster(t, f.row)
	f.release(t)
	code, out, stderr := runCommandOutput(t, []string{"dispatch", "worker", f.brief, "--no-wait"}, f.env)
	if code != 0 {
		t.Fatalf("dispatch: code=%d out=%q stderr=%q", code, out, stderr)
	}
	f.assertAdopted(t)
}

// reopenAccountRow is a claude worker of the fixture opened with field.
func reopenAccountRow(t *testing.T, f *reopenHcFixture, field string) {
	t.Helper()
	row := []string{"worker", "t7", "claude", "implementer", "anthropic", "1", f.cwd, "now", "", "auto", "implementer", "", "", "", "high", "inherit"}
	writeCLIFile(t, filepath.Join(f.sd, "agents.tsv"), "# header\n"+strings.Join(row, "\t")+"\n")
	recordWorkerAccount(t, filepath.Join(f.sd, "agents.tsv"), field)
}

func TestSoh997ReopenKeepsTheAccount(t *testing.T) {
	account, now := filepath.Join(t.TempDir(), "conta ã 1"), filepath.Join(t.TempDir(), "account-now")
	for _, dir := range []string{account, now} {
		if err := os.MkdirAll(dir, 0o700); err != nil {
			t.Fatal(err)
		}
	}
	field := strings.ReplaceAll(accountField("CLAUDE_CONFIG_DIR", account), "ã", "%C3%A3")
	for _, tc := range []struct {
		name, field, caller, workerEnv, sent, want string
	}{
		{name: "the recorded folder", field: field, sent: account, want: field},
		{name: "over another folder in worker.env now", field: field, workerEnv: now, sent: account, want: field},
		{name: "the default account over worker.env now", field: "account:v1:", workerEnv: now, want: "account:v1:"},
		{name: "the account the caller has too", field: "account:v1:", caller: account, sent: account, want: "account:v1:"},
		{name: "a dropped profile", field: "account:v1:CLAUDE_CONFIG_DIR-", caller: account, workerEnv: now, want: "account:v1:CLAUDE_CONFIG_DIR-"},
		{name: "a row of v0.8.11 follows worker.env", workerEnv: account, sent: account, want: field},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := newReopenHcFixture(t)
			reopenAccountRow(t, f, tc.field)
			if tc.caller != "" {
				f.env["CLAUDE_CONFIG_DIR"] = tc.caller
			}
			if tc.workerEnv != "" {
				f.env["SOHO_WORKER_ENV_CLAUDE_CONFIG_DIR"] = tc.workerEnv
			}
			code, out, stderr := f.run(t, "reopen", "worker")
			if code != 0 {
				t.Fatalf("exit=%d stdout=%q stderr=%q", code, out, stderr)
			}
			request, err := os.ReadFile(f.rpcRequest)
			if err != nil {
				t.Fatal(err)
			}
			if got := strings.Contains(string(request), `"CLAUDE_CONFIG_DIR"`); got != (tc.sent != "") || tc.sent != "" && !strings.Contains(string(request), jsonKey(tc.sent)) || tc.sent != now && strings.Contains(string(request), "account-now") {
				t.Fatalf("the launch does not carry %q: %s", tc.sent, request)
			}
			if fields := strings.Split(core.RosterLine(f.sd, "worker"), "\t"); len(fields) != 24 || fields[23] != tc.want {
				t.Fatalf("fields=%q want the last one %q", fields, tc.want)
			}
		})
	}
}

func TestSoh997ReopenRefusesBeforeClosing(t *testing.T) {
	gone := filepath.Join(t.TempDir(), "gone-folder")
	for _, tc := range []struct{ name, field, want string }{
		{"the folder is gone", accountField("CLAUDE_CONFIG_DIR", gone), "reopen: 'worker' was opened with CLAUDE_CONFIG_DIR set to a folder that no longer exists"},
		{"the value was not kept", "account:v1:CLAUDE_CONFIG_DIR?", "reopen: 'worker' was opened with CLAUDE_CONFIG_DIR set to a value that is not an absolute path"},
		{"the field cannot be read", "account:v9:", "reopen: invalid stored worker account"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := newReopenHcFixture(t)
			reopenAccountRow(t, f, tc.field)
			before := core.RosterLine(f.sd, "worker")
			code, out, stderr := f.run(t, "reopen", "worker")
			if code != 2 || out != "" || !strings.Contains(stderr, tc.want) || strings.Contains(stderr, "gone-folder") {
				t.Fatalf("exit=%d stdout=%q stderr=%q", code, out, stderr)
			}
			if verbs := reopenHcVerbLog(t, f); core.RosterLine(f.sd, "worker") != before || strings.Contains(verbs, "kill") || strings.Contains(verbs, "rm ") {
				t.Fatalf("the refusal closed the worker: %q", verbs)
			}
		})
	}
}

// The folders of the old assistant are not handed to another one.
func TestSoh997ReopenWithAnotherKindLeavesTheAccount(t *testing.T) {
	f := newReopenHcFixture(t)
	account := t.TempDir()
	recordWorkerAccount(t, filepath.Join(f.sd, "agents.tsv"), accountField("CODEX_HOME", account))
	code, out, stderr := f.run(t, "reopen", "worker", "--kind", "claude")
	request, err := os.ReadFile(f.rpcRequest)
	if code != 0 || err != nil || strings.Contains(string(request), "CODEX_HOME") || !strings.Contains(stderr, "'worker' was opened with another codex account; the claude worker opens with the account that worker.env chooses now") {
		t.Fatalf("exit=%d err=%v stdout=%q stderr=%q", code, err, out, stderr)
	}
	if strings.Contains(out+stderr, account) {
		t.Fatalf("the output shows the folder: %s%s", out, stderr)
	}
}

// No reader of the roster shows the folders of the account.
func TestSoh997RosterAndStatusHideTheFolders(t *testing.T) {
	f := newReopenHcFixture(t)
	reopenAccountRow(t, f, accountField("CLAUDE_CONFIG_DIR", filepath.Join(t.TempDir(), "hidden-folder")))
	rules := append([]fakecli.Rule{{Argv: []string{"ls", "--json"}, Stdout: `{"terminals":[]}`}}, f.rules(t)...)
	writeLifecycleRules(t, f.bin, rules)
	for _, args := range [][]string{{"roster"}, {"roster", "--json"}, {"status", "worker"}, {"status", "worker", "--json"}} {
		_, out, stderr := f.run(t, args...)
		if text := out + stderr; !strings.Contains(text, "worker") || strings.Contains(text, "hidden-folder") || strings.Contains(text, "account:v1") {
			t.Fatalf("soho %s: %s", strings.Join(args, " "), text)
		}
	}
}
