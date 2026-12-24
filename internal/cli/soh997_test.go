package cli

import (
	"os"
	"path/filepath"
	"runtime"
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
		{"the default account, not the one of the shell", "account:v1:CODEX_HOME-", true},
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
			if tc.field == "account:v1:CODEX_HOME-" {
				callerPolicy = admits
				writeCLIFile(t, filepath.Join(f.env["HOME"], ".codex", "config.toml"), drops)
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
		"account:v1:XDG_STATE_HOME?":    "XDG_STATE_HOME was set to a value that the roster does not keep",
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
	// The first worker has the default account: the folders of the home, not
	// the ones that only the shell has.
	home := t.TempDir()
	of.f.env["HOME"] = home
	defaultTabs := filepath.Join(home, ".local", "state", "opencode", "latest", "tui", "tabs.json")
	writeCLIFile(t, defaultTabs, opencodeTabsFixture(of.f.cwd))
	recordWorkerAccount(t, filepath.Join(of.f.state, "agents.tsv"), "account:v1:XDG_CONFIG_HOME-,XDG_DATA_HOME-,XDG_STATE_HOME-")
	other := strings.Split(core.RosterLine(of.f.state, "worker"), "\t")
	other[0], other[1], other[23] = "other", "p-other", openCodeAccountField(worker)
	core.RosterAppend(of.f.state, other)
	if r := of.f.run(t, "worker", "--close", "--keep-procs"); r.code != 0 || r.stderr != "" {
		t.Fatalf("code=%d stderr=%q", r.code, r.stderr)
	}
	assertTabsFiltered(t, defaultTabs, of.f.cwd)
	for _, tabs := range []string{workerTabs, callerTabs} {
		if got := readTabsBytes(t, tabs); got != opencodeTabsFixture(of.f.cwd) {
			t.Fatalf("the tabs of another account changed: %s", got)
		}
	}
	if got := homes(); len(got) != 2 || got[0] != "" || got[1] != "" {
		t.Fatalf("opencode ran with XDG_DATA_HOME=%q, want it unset", got)
	}
}

// Core has XDG_DATA_HOME and XDG_STATE_HOME, and so do its worker and the
// caller. The row holds the folders of Core, as the spawn writes it
// (TestSoh997CoreAnswerThatIsNotWhole), and the release cleans that account
// and leaves the default one, from this shell and from one without them.
func TestSoh997ReleaseOpenCodeOfTheAccountOfCore(t *testing.T) {
	for _, callerHas := range []bool{true, false} {
		of := newOpenCodeReleaseFixture(t, false)
		root, home := t.TempDir(), t.TempDir()
		worker, _, workerTabs, homes := openCodeAccounts(t, of.f.env, of.f.fakeDir, root, of.f.cwd)
		of.f.env["HOME"] = home
		of.f.env["XDG_DATA_HOME"], of.f.env["XDG_STATE_HOME"] = filepath.Join(worker, "data"), filepath.Join(worker, "state")
		if !callerHas {
			delete(of.f.env, "XDG_DATA_HOME")
			delete(of.f.env, "XDG_STATE_HOME")
		}
		defaultTabs := filepath.Join(home, ".local", "state", "opencode", "latest", "tui", "tabs.json")
		writeCLIFile(t, defaultTabs, opencodeTabsFixture(of.f.cwd))
		recordWorkerAccount(t, filepath.Join(of.f.state, "agents.tsv"), strings.Replace(openCodeAccountField(worker), "account:v1:", "account:v1:XDG_CONFIG_HOME-,", 1))
		r := of.f.run(t, "worker", "--close", "--keep-procs")
		if r.code != 0 || r.stderr != "" {
			t.Fatalf("callerHas=%v: code=%d stdout=%q stderr=%q", callerHas, r.code, r.stdout, r.stderr)
		}
		assertTabsFiltered(t, workerTabs, of.f.cwd)
		if got := readTabsBytes(t, defaultTabs); got != opencodeTabsFixture(of.f.cwd) {
			t.Fatalf("callerHas=%v: the tabs of the default account changed: %s", callerHas, got)
		}
		for _, data := range homes() {
			if data != filepath.Join(worker, "data") {
				t.Fatalf("callerHas=%v: opencode ran in %q", callerHas, data)
			}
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
		// The session of an earlier worker of the same name never stays.
		if err := opencodestate.RecordSession(sd, "worker", core.NowStamp(time.Now().Add(-48*time.Hour)), "ses_earlier"); err != nil {
			t.Fatal(err)
		}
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
	folder := t.TempDir()
	for field, want := range map[string]string{accountField("CODEX_HOME", folder): folder, "account:v1:CODEX_HOME-": ""} {
		f := newAdoptFixture(t)
		fields := strings.Split(f.row, "\t")
		for len(fields) < 23 {
			fields = append(fields, "")
		}
		fields[13] = "" // without --no-daemon, dispatch asks the codex of the account
		f.row = strings.Join(append(fields, field), "\t")
		f.writeRoster(t, f.row)
		f.release(t)
		f.env["CODEX_HOME"] = t.TempDir() // another shell
		asked := []string{}
		old := dispatchCodexSupportsNoDaemon
		dispatchCodexSupportsNoDaemon = func(env platform.Env, _ string) bool {
			asked = append(asked, env.Get("CODEX_HOME"))
			return false
		}
		code, out, stderr := runCommandOutput(t, []string{"dispatch", "worker", f.brief, "--no-wait"}, f.env)
		dispatchCodexSupportsNoDaemon = old
		if code != 0 || len(asked) != 1 || asked[0] != want {
			t.Fatalf("dispatch: code=%d asked=%q want %q out=%q stderr=%q", code, asked, want, out, stderr)
		}
		f.assertAdopted(t)
	}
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
		name, field, caller, workerEnv, core, sent, want string
	}{
		{name: "the recorded folder, and Core has another", field: field, core: now, sent: account, want: field},
		{name: "a row of v0.8.11, and Core has the folder", caller: now, core: account, want: field},
		{name: "the recorded folder", field: field, sent: account, want: field},
		{name: "over another folder in worker.env now", field: field, workerEnv: now, sent: account, want: field},
		{name: "the default account over worker.env now", field: "account:v1:CLAUDE_CONFIG_DIR-", workerEnv: now, want: "account:v1:CLAUDE_CONFIG_DIR-"},
		{name: "the default account from a shell with another", field: "account:v1:CLAUDE_CONFIG_DIR-", caller: now, want: "account:v1:CLAUDE_CONFIG_DIR-"},
		{name: "the recorded folder from a shell with another", field: field, caller: now, sent: account, want: field},
		{name: "opened through the login shell", field: "account:v1:", caller: now, workerEnv: now, want: "account:v1:CLAUDE_CONFIG_DIR-"},
		{name: "a dropped profile", field: "account:v1:CLAUDE_CONFIG_DIR-", caller: account, workerEnv: now, want: "account:v1:CLAUDE_CONFIG_DIR-"},
		{name: "a row of v0.8.11 follows worker.env", workerEnv: account, sent: account, want: field},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := newReopenHcFixture(t)
			reopenAccountRow(t, f, tc.field)
			answer := "soho-account-1\x00CLAUDE_CONFIG_DIR"
			if tc.core != "" {
				answer += "=" + tc.core
			}
			writeLifecycleRules(t, f.bin, append([]fakecli.Rule{{Argv: []string{"exec", "--timeout", "5", "sh", "-c"}, ArgvPrefix: true, Stdout: answer + "\x00end\x00"}}, f.rules(t)...))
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
	now, file := t.TempDir(), filepath.Join(t.TempDir(), "a-file")
	writeCLIFile(t, file, "x")
	for _, tc := range []struct{ name, field, want, workerEnv string }{
		{"the folder is gone", accountField("CLAUDE_CONFIG_DIR", gone), "reopen: 'worker' was opened with CLAUDE_CONFIG_DIR set to a folder that no longer exists", ""},
		{"a file in the place of the folder", accountField("CLAUDE_CONFIG_DIR", file), "reopen: 'worker' was opened with CLAUDE_CONFIG_DIR set to a folder that no longer exists", ""},
		{"the value was not kept", "account:v1:CLAUDE_CONFIG_DIR?", "reopen: 'worker' was opened with CLAUDE_CONFIG_DIR set to a value that the roster does not keep", ""},
		{"the value was not kept, and worker.env has a folder now", "account:v1:CLAUDE_CONFIG_DIR?", "reopen: 'worker' was opened with CLAUDE_CONFIG_DIR set to a value that the roster does not keep", now},
		{"the field cannot be read", "account:v9:", "reopen: invalid stored worker account", ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := newReopenHcFixture(t)
			reopenAccountRow(t, f, tc.field)
			if tc.workerEnv != "" {
				f.env["SOHO_WORKER_ENV_CLAUDE_CONFIG_DIR"] = tc.workerEnv
			}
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
	if code != 0 || err != nil || strings.Contains(string(request), "CODEX_HOME") || !strings.Contains(stderr, "the recorded codex account folder of 'worker' does not go to the claude worker, which opens with the account of worker.env, or else of Herdr Core") {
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

// Only a variable that the assistant reads can keep a worker from reopening.
func TestSoh997ReopenCarriesTheFoldersOfOtherKindsUnchecked(t *testing.T) {
	never := filepath.Join(t.TempDir(), "never-created")
	for _, field := range []string{accountField("XDG_STATE_HOME", never), "account:v1:XDG_STATE_HOME?"} {
		f := newReopenHcFixture(t)
		reopenAccountRow(t, f, strings.Replace(field, "account:v1:", "account:v1:CLAUDE_CONFIG_DIR-,", 1))
		f.env["SOHO_WORKER_ENV_XDG_STATE_HOME"] = never
		code, out, stderr := f.run(t, "reopen", "worker")
		request, err := os.ReadFile(f.rpcRequest)
		if code != 0 || err != nil || !strings.Contains(string(request), jsonKey(never)) {
			t.Fatalf("%s: exit=%d err=%v stdout=%q stderr=%q request=%s", field, code, err, out, stderr, request)
		}
	}
}

// The legacy transport cannot deliver a chosen account, and opens a worker of
// the default one.
func TestSoh997ReopenOnTheLegacyTransport(t *testing.T) {
	for _, chosen := range []bool{true, false} {
		f := newReopenFixture(t, "idle")
		reopenMcpRow(t, f, "pi", "inherit")
		field := "account:v1:PI_CODING_AGENT_DIR-"
		if chosen {
			field = accountField("PI_CODING_AGENT_DIR", t.TempDir())
		}
		recordWorkerAccount(t, filepath.Join(f.state, "agents.tsv"), field)
		reopenWithReport(t, f)
		setReopenPiMcpRules(t, f)
		if _, err := fakecli.Install(t, f.fakeDir, "pi", nil); err != nil {
			t.Fatal(err)
		}
		before := core.RosterLine(f.state, "worker")
		run := f.reopen(t, "worker")
		if !chosen {
			if run.code != 0 {
				t.Fatalf("default account: exit=%d stdout=%q stderr=%q", run.code, run.stdout, run.stderr)
			}
			continue
		}
		if run.code != 2 || !strings.Contains(run.stderr, "'worker' has a recorded account folder, and only native Core can open it with that folder again; use transport=hc") || core.RosterLine(f.state, "worker") != before {
			t.Fatalf("exit=%d stdout=%q stderr=%q row=%q", run.code, run.stdout, run.stderr, core.RosterLine(f.state, "worker"))
		}
	}
}

// A reopen that fails after the close says that its command does not carry a
// chosen account, without the folder.
func TestSoh997FailedReopenSaysTheCommandLacksTheAccount(t *testing.T) {
	const line = "soho: reopen: 'worker' has a recorded account folder, which that command does not carry: if worker.env or Herdr Core no longer gives that folder, set worker.env before you run it\n"
	for _, chosen := range []bool{true, false} {
		f := newReopenHcFixture(t)
		field, account := "account:v1:CLAUDE_CONFIG_DIR-", filepath.Join(t.TempDir(), "hidden-folder")
		if chosen {
			if err := os.MkdirAll(account, 0o700); err != nil {
				t.Fatal(err)
			}
			field = accountField("CLAUDE_CONFIG_DIR", account)
		}
		reopenAccountRow(t, f, field)
		f.env["SOHO_REOPEN_RPC_FRAME"] = `{"jsonrpc":"2.0","id":2,"error":{"code":-32000,"message":"no terminal"}}`
		code, out, stderr := f.run(t, "reopen", "worker")
		if code == 0 || !strings.Contains(stderr, "to recover, run: soho spawn") || strings.Contains(stderr, line) != chosen || strings.Contains(out+stderr, "hidden-folder") {
			t.Fatalf("chosen=%v: exit=%d stdout=%q stderr=%q", chosen, code, out, stderr)
		}
	}
}

// A worker of the login shell that is reopened without it can change accounts:
// one line says so, only then, and the reopen goes on.
func TestSoh997ReopenWithoutTheLoginShellWarns(t *testing.T) {
	const said = "soho does not know which account"
	folder := t.TempDir()
	for _, tc := range []struct {
		name, field string
		env         map[string]string
		args        []string
		want        string
	}{
		{"opened with it, off now", "account:v1:", nil, nil, "soho: reopen: soho does not know which account 'worker' was opened with (the login shell chose it, or Herdr Core did not answer), and login_shell is off now, so its claude account can be another one\n"},
		{"off for the assistant", "account:v1:", map[string]string{"SOHO_LOGIN_SHELL": "on", "SOHO_LOGIN_SHELL_CLAUDE": "off"}, nil, "soho: reopen: soho does not know which account 'worker' was opened with (the login shell chose it, or Herdr Core did not answer), and login_shell.claude is off now, so its claude account can be another one\n"},
		{"still on", "account:v1:", map[string]string{"SOHO_LOGIN_SHELL": "on", "SHELL": "/bin/sh"}, nil, ""},
		{"opened without it", "account:v1:CLAUDE_CONFIG_DIR-", nil, nil, ""},
		{"a recorded folder", accountField("CLAUDE_CONFIG_DIR", folder), nil, nil, ""},
		{"a row of v0.8.11", "", nil, nil, ""},
		{"another assistant", "account:v1:", nil, []string{"--kind", "codex"}, ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if tc.env["SHELL"] != "" && runtime.GOOS == "windows" {
				t.Skip("no login shell on Windows")
			}
			f := newReopenHcFixture(t)
			reopenAccountRow(t, f, tc.field)
			for name, value := range tc.env {
				f.env[name] = value
			}
			if len(tc.args) != 0 {
				if _, err := fakecli.Install(t, f.env["PATH"], "codex", nil); err != nil {
					t.Fatal(err)
				}
			}
			code, out, stderr := f.run(t, append([]string{"reopen", "worker"}, tc.args...)...)
			if tc.args == nil && code != 0 {
				t.Fatalf("exit=%d stdout=%q stderr=%q", code, out, stderr)
			}
			if want := map[bool]int{true: 1}[tc.want != ""]; strings.Count(stderr, said) != want || !strings.Contains(stderr, tc.want) {
				t.Fatalf("want %d line %q: exit=%d stderr=%q", want, tc.want, code, stderr)
			}
		})
	}
}

// With the login shell, a recorded folder goes along like any other: the new
// worker gets it, the row keeps it, and no line warns.
func TestSoh997ReopenOfALoginShellWorkerSendsTheFolder(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("no login shell on Windows")
	}
	for _, login := range []string{"on", "off"} {
		folder := t.TempDir()
		field := accountField("CLAUDE_CONFIG_DIR", folder)
		f := newReopenHcFixture(t)
		reopenAccountRow(t, f, field)
		f.env["SOHO_LOGIN_SHELL"], f.env["SHELL"] = login, "/bin/sh"
		code, out, stderr := f.run(t, "reopen", "worker")
		if code != 0 || strings.Contains(stderr, "does not know which account") {
			t.Fatalf("login_shell=%s: exit=%d stdout=%q stderr=%q", login, code, out, stderr)
		}
		request, err := os.ReadFile(f.rpcRequest)
		if err != nil {
			t.Fatal(err)
		}
		if !strings.Contains(string(request), `"CLAUDE_CONFIG_DIR"`) || !strings.Contains(string(request), jsonKey(folder)) {
			t.Errorf("login_shell=%s: the launch does not carry the folder: %s", login, request)
		}
		if fields := strings.Split(core.RosterLine(f.sd, "worker"), "\t"); fields[len(fields)-1] != field {
			t.Errorf("login_shell=%s: the row ends with %q, want %q", login, fields[len(fields)-1], field)
		}
	}
}

// The preflight of a reopen and the replacement share one question to Core.
func TestSoh997ReopenAsksCoreOnce(t *testing.T) {
	f := newReopenHcFixture(t)
	row := []string{"worker", "t7", "codex", "implementer", "openai", "1", f.cwd, "now", "gpt-5", "ask", "implementer", "", "", "", "high", "inherit"}
	writeCLIFile(t, filepath.Join(f.sd, "agents.tsv"), "# header\n"+strings.Join(row, "\t")+"\n")
	recordWorkerAccount(t, filepath.Join(f.sd, "agents.tsv"), "account:v1:CODEX_HOME-")
	if _, err := fakecli.Install(t, f.bin, "codex", []fakecli.Rule{{AnyArgs: true}}); err != nil {
		t.Fatal(err)
	}
	code, out, stderr := f.run(t, "reopen", "worker")
	calls, err := fakecli.ReadCalls(filepath.Join(f.bin, "hc.calls.jsonl"))
	if err != nil {
		t.Fatal(err)
	}
	asked := 0
	for _, call := range calls {
		if strings.Contains(strings.Join(call.Argv, " "), "soho-account-1") {
			asked++
		}
	}
	// The start itself is not the subject: the request proves that both halves ran.
	if _, err := os.Stat(f.rpcRequest); err != nil || asked != 1 {
		t.Fatalf("Core was asked %d times: exit=%d stdout=%q stderr=%q", asked, code, out, stderr)
	}
}
