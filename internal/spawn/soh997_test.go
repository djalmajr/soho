package spawn

import (
	"io/fs"
	"os"
	"path/filepath"
	"reflect"
	"runtime"
	"slices"
	"strings"
	"testing"

	"github.com/djalmajr/soho/internal/core"
	"github.com/djalmajr/soho/internal/platform"
	"github.com/djalmajr/soho/internal/testutil/fakecli"
)

// SOH-997: the roster row says which account a worker was opened with, and
// reuse, reopen and the live readers follow it.

// accountRow is a row with marker in the account column, after the columns a
// native spawn of today writes.
func accountRow(marker string, fields ...string) []string {
	for len(fields) < 23 {
		fields = append(fields, "")
	}
	if marker != "" {
		fields = append(fields, marker)
	}
	return fields
}

// urlFolder escapes a folder of the fixture the way the row keeps it. The
// fixture folders hold only characters listed here.
func urlFolder(folder string) string {
	return strings.NewReplacer("%", "%25", "/", "%2F", `\`, "%5C", ":", "%3A", " ", "+", "\t", "%09", "\n", "%0A", "ã", "%C3%A3", "=", "%3D", ",", "%2C", "+", "%2B").Replace(folder)
}

func TestSoh997ReuseFollowsTheAccount(t *testing.T) {
	const model = "gpt-9-shared"
	for _, tc := range []struct {
		name      string
		marker    string // A is the folder of account A
		workerEnv string // the folder the request asks for: A, B or none
		reused    bool
	}{
		{"same account", "account:v1:CODEX_HOME=A", "A", true},
		{"another account", "account:v1:CODEX_HOME=A", "B", false},
		{"the default account for a request of B", "account:v1:CODEX_HOME-", "B", false},
		{"account A for a request of the default one", "account:v1:CODEX_HOME=A", "", false},
		{"the default account twice", "account:v1:CODEX_HOME-", "", true},
		{"a row of v0.8.11", "", "B", true},
		{"a variable that codex does not read", "account:v1:CLAUDE_CONFIG_DIR=A,CODEX_HOME=A,XDG_DATA_HOME=A", "A", true},
		{"a value the row does not keep", "account:v1:CODEX_HOME?", "A", false},
		{"a value the row does not keep, for the default account", "account:v1:CODEX_HOME?", "", false},
		{"a field that cannot be read", "account:v9:CODEX_HOME=A", "A", false},
		{"another home", "account:v1:CODEX_HOME-,HOME=A", "", false},
	} {
		for _, lanes := range []string{"off", "on"} {
			t.Run(tc.name+", lanes "+lanes, func(t *testing.T) {
				cwd, bin, state, env, ctx := hcSpawnFixture(t, "reviewer", "codex")
				env["SOHO_LANES"], env["SOHO_LANE_REVIEW_PANES"] = lanes, "2"
				folders := map[string]string{"A": filepath.Join(t.TempDir(), "a"), "B": filepath.Join(t.TempDir(), "b")}
				for _, dir := range []string{filepath.Join(env["HOME"], ".codex"), folders["A"], folders["B"]} {
					writeCodexCatalog(t, dir, model, "high")
				}
				if folder := folders[tc.workerEnv]; folder != "" {
					setWorkerEnv(ctx, "CODEX_HOME", folder)
				}
				marker := strings.ReplaceAll(tc.marker, "=A", "="+urlFolder(folders["A"]))
				row := strings.Join(accountRow(marker, "old", "t7", "codex", "reviewer", "openai", "0", cwd, "now", model, "full", "reviewer", "review", "", "", "high", "inherit"), "\t")
				writeAccountFile(t, filepath.Join(state, "sX", "agents.tsv"), row+"\n")
				if _, err := fakecli.Install(t, bin, "hc", []fakecli.Rule{
					{Argv: []string{"get", "t1", "--json"}, Stdout: hcCallerTerminal},
					{Argv: []string{"get", "old", "--json"}, Stdout: `{"address":"t7","state":"live","status":{"state":"idle","app":"codex"}}`},
					{Argv: []string{"get", "t8", "--json"}, Stdout: managedCoreRecord("t8", "reviewer", "codex", "idle")},
					{Argv: []string{"ls", "--label", "soho.session=sX", "--json"}, Stdout: `{"terminals":[{"address":"t7","name":"old","state":"live","status":{"state":"idle","app":"codex"}}]}`},
				}); err != nil {
					t.Fatal(err)
				}
				conn := newFakeSpawnRPCConn(rpcHelloSuccess + "\n" + rpcRunNewWorker + "\n")
				seedWorkerExitReceiptAt(t, conn, "t8")
				exit, out, stderr, _ := spawnHcExitWithConn(t, bin, []string{"reviewer", "--reuse", "--model", model, "--effort", "high", "--approvals", "full"}, ctx, env, cwd, conn)
				if exit != nil {
					t.Fatalf("exit=%+v out=%s stderr=%s", exit, out, stderr)
				}
				opened := conn.getConnectCount() != 0
				if got := spawnJSONHasField(t, out.String(), `"reused": true`); got != tc.reused || opened == tc.reused {
					t.Fatalf("reused=%v opened=%v, want reused=%v: %s%s", got, opened, tc.reused, out, stderr)
				}
				assertNoFolder(t, out.String()+stderr.String(), folders["A"], folders["B"])
				if tc.reused == false && lanes == "on" && !strings.Contains(stderr.String(), "account differs") {
					t.Fatalf("the line does not say that the account differs: %s", stderr)
				}
			})
		}
	}
}

// A full lane says why the idle worker does not serve, without a folder.
func TestSoh997FullLaneNamesTheAccountWithoutTheFolder(t *testing.T) {
	cwd, bin, state, env, ctx := hcReuseFixture(t, "1")
	folder := filepath.Join(t.TempDir(), "worker-account")
	row := accountRow("account:v1:CODEX_HOME="+urlFolder(folder), strings.Split(strings.Replace(hcReuseWorkerRow, "%s", cwd, 1), "\t")...)
	writeAccountFile(t, filepath.Join(state, "sX", "agents.tsv"), strings.Join(row, "\t")+"\n")
	conn := newFakeSpawnRPCConn()
	exit, out, stderr, _ := spawnHcExitWithConn(t, bin, []string{"reviewer"}, ctx, env, cwd, conn)
	if exit == nil || exit.Code != 13 || conn.getConnectCount() != 0 || !strings.Contains(out.String(), `"session_account"`) || !strings.Contains(stderr.String(), "account differs") {
		t.Fatalf("exit=%+v out=%s stderr=%s", exit, out, stderr)
	}
	assertNoFolder(t, out.String()+stderr.String(), folder)
}

func assertNoFolder(t *testing.T, output string, folders ...string) {
	t.Helper()
	for _, folder := range folders {
		if strings.Contains(output, folder) || strings.Contains(output, urlFolder(folder)) || strings.Contains(output, filepath.Base(folder)+`"`) {
			t.Fatalf("the output shows the folder %q: %s", folder, output)
		}
	}
}

func TestSoh997SpawnRecordsTheAccountFolders(t *testing.T) {
	root := t.TempDir()
	odd := filepath.Join(root, "conta ã")
	if runtime.GOOS != "windows" {
		odd = filepath.Join(root, "conta ã\tx\ny")
	}
	plain := filepath.Join(root, "plain")
	for _, dir := range []string{odd, plain} {
		if err := os.MkdirAll(dir, 0o700); err != nil {
			t.Fatal(err)
		}
	}
	for _, tc := range []struct {
		name      string
		caller    map[string]string
		workerEnv map[string]string
		args      []string
		want      string
	}{
		{name: "nothing chosen", want: "account:v1:CODEX_HOME-"},
		{name: "a plain folder", workerEnv: map[string]string{"CODEX_HOME": plain}, want: "account:v1:CODEX_HOME=" + urlFolder(plain)},
		{name: "a folder with a tab, a line break and a letter outside ASCII", workerEnv: map[string]string{"CODEX_HOME": odd}, want: "account:v1:CODEX_HOME=" + urlFolder(odd)},
		{name: "two variables, in the order of the list", workerEnv: map[string]string{"XDG_DATA_HOME": plain, "CODEX_HOME": plain}, want: "account:v1:CODEX_HOME=" + urlFolder(plain) + ",XDG_DATA_HOME=" + urlFolder(plain)},
		{name: "the value of the caller", caller: map[string]string{"CODEX_HOME": plain}, workerEnv: map[string]string{"CODEX_HOME": plain}, want: "account:v1:CODEX_HOME=" + urlFolder(plain)},
		{name: "a relative path", workerEnv: map[string]string{"XDG_DATA_HOME": "relative-secret/dir"}, want: "account:v1:CODEX_HOME-,XDG_DATA_HOME?"},
		{name: "a tilde", workerEnv: map[string]string{"XDG_DATA_HOME": "~/tilde-secret"}, want: "account:v1:CODEX_HOME-,XDG_DATA_HOME?"},
		{name: "an empty value", workerEnv: map[string]string{"XDG_DATA_HOME": ""}, want: "account:v1:CODEX_HOME-"},
		{name: "the caller's profile is not sent", caller: map[string]string{"CODEX_HOME": plain}, want: "account:v1:CODEX_HOME-"},
		{name: "HOME dropped", args: []string{"--env-drop", "HOME"}, want: "account:v1:CODEX_HOME-,HOME-"},
		{name: "HOME dropped, with USERPROFILE", caller: map[string]string{"USERPROFILE": plain}, args: []string{"--env-drop", "HOME"}, want: "account:v1:CODEX_HOME-,HOME-"},
		{name: "config_dir", args: []string{"--config-dir", plain}, want: "account:v1:CODEX_HOME=" + urlFolder(plain)},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if len(tc.args) != 0 && tc.args[0] == "--env-drop" && runtime.GOOS == "windows" {
				t.Skip("--env-drop requires native Core on macOS or Linux")
			}
			const secret = "sk-FAKE-997-token"
			cwd, bin, state, env, ctx := hcSpawnFixture(t, "reviewer", "codex")
			delete(env, "USERPROFILE")
			for name, value := range tc.caller {
				env[name] = value
			}
			setWorkerEnv(ctx, "DEPLOY_NOTE", secret)
			setWorkerEnv(ctx, "OTHER_HOME", filepath.Join(root, "other-home-folder"))
			for name, value := range tc.workerEnv {
				setWorkerEnv(ctx, name, value)
			}
			rules := append(hcFixtureRules(), fakecli.Rule{Argv: []string{"get", "t7", "--json"}, Stdout: managedCoreRecord("t7", "reviewer", "codex", "idle")})
			if _, err := fakecli.Install(t, bin, "hc", rules); err != nil {
				t.Fatal(err)
			}
			conn := newFakeSpawnRPCConn(rpcHelloSuccess + "\n" + rpcRunSuccess + "\n")
			seedWorkerExitReceipt(t, conn)
			out, stderr, _ := spawnHcWithConn(t, bin, append([]string{"reviewer", "--fresh"}, tc.args...), ctx, env, cwd, conn)
			row := strings.Split(coreRosterLine(t, state, "reviewer"), "\t")
			if len(row) != 24 || row[23] != tc.want {
				t.Fatalf("row %q\nwant 24 columns with the last one %q", row, tc.want)
			}
			if !strings.Contains(string(conn.getWritten()), secret) {
				t.Fatal("the control failed: the key did not reach the worker")
			}
			output := out.String() + stderr.String()
			for _, hidden := range []string{secret, "DEPLOY_NOTE", "OTHER_HOME", "other-home-folder", "relative-secret", "tilde-secret"} {
				if strings.Contains(output, hidden) {
					t.Fatalf("the output shows %q: %s", hidden, output)
				}
				if file := fileWith(t, state, hidden); file != "" {
					t.Fatalf("%s holds %q", file, hidden)
				}
			}
			if len(tc.args) == 0 {
				assertNoFolder(t, output, plain, odd)
			}
		})
	}
}

// fileWith names the first file below root that holds text.
func fileWith(t *testing.T, root, text string) string {
	t.Helper()
	found := ""
	if err := filepath.WalkDir(root, func(path string, entry fs.DirEntry, err error) error {
		if err != nil || !entry.Type().IsRegular() || found != "" {
			return err
		}
		data, err := os.ReadFile(path)
		if strings.Contains(string(data), text) {
			found = path
		}
		return err
	}); err != nil {
		t.Fatal(err)
	}
	return found
}

func TestSoh997EnvFromWinsOverWorkerEnv(t *testing.T) {
	folder, caller := t.TempDir(), t.TempDir()
	env := platform.Env{"SOHO_TRANSPORT": "hc", "HOME": "/h", "PI_CODING_AGENT_DIR": caller}
	o := spawnOptions{workerEnv: map[string]string{"PI_CODING_AGENT_DIR": folder}}
	if got, want := accountRowMarker(&o, "pi", env), "account:v1:PI_CODING_AGENT_DIR="+urlFolder(folder); got != want {
		t.Fatalf("worker.env alone: %q want %q", got, want)
	}
	o.envSnapshot = map[string]string{"PI_CODING_AGENT_DIR": caller}
	if got, want := accountRowMarker(&o, "pi", env), "account:v1:PI_CODING_AGENT_DIR="+urlFolder(caller); got != want {
		t.Fatalf("--env-from sent the caller's folder: %q want %q", got, want)
	}
	env["SOHO_TRANSPORT"] = "herdr"
	if got := accountRowMarker(&o, "pi", env); got != "" {
		t.Fatalf("the legacy transport applies no channel and records %q", got)
	}
}

// Names have no case on Windows: worker.env.codex_home wins over CODEX_HOME.
func TestSoh997WindowsNamesHaveNoCase(t *testing.T) {
	values := map[string]string{"codex_home": "w", "Other": "x"}
	if got := accountNames(values, "win32"); !reflect.DeepEqual(got, map[string]string{"CODEX_HOME": "w", "Other": "x"}) {
		t.Fatalf("win32: %v", got)
	}
	if got := accountNames(values, "darwin"); !reflect.DeepEqual(got, values) {
		t.Fatalf("darwin: %v", got)
	}
	if !reflect.DeepEqual(values, map[string]string{"codex_home": "w", "Other": "x"}) {
		t.Fatalf("the input changed: %v", values)
	}
}

func TestSoh997LiveWorkerEnvironment(t *testing.T) {
	folder := t.TempDir()
	env := platform.Env{"HOME": "/caller", "XDG_DATA_HOME": "/caller-data", "COPILOT_HOME": "/caller-copilot", "KEEP": "1"}
	before := env.Clone()
	for _, tc := range []struct {
		name, kind, marker string
		change             map[string]string // "" removes the name
		unknown            bool
	}{
		{name: "a row of v0.8.11", kind: "opencode"},
		{name: "nothing is known", kind: "opencode", marker: "account:v1:"},
		{name: "a folder", kind: "opencode", marker: "account:v1:XDG_DATA_HOME=" + urlFolder(folder), change: map[string]string{"XDG_DATA_HOME": folder}},
		{name: "a drop", kind: "copilot", marker: "account:v1:COPILOT_HOME-", change: map[string]string{"COPILOT_HOME": ""}},
		{name: "a value not kept of another kind", kind: "opencode", marker: "account:v1:CODEX_HOME?"},
		{name: "a value not kept", kind: "opencode", marker: "account:v1:XDG_STATE_HOME?", unknown: true},
		{name: "another version", kind: "opencode", marker: "account:v2:", unknown: true},
		{name: "an unknown name", kind: "opencode", marker: "account:v1:OPENAI_API_KEY=%2Fx", unknown: true},
		{name: "a repeated name", kind: "opencode", marker: "account:v1:HOME-,HOME-", unknown: true},
		{name: "a relative folder", kind: "opencode", marker: "account:v1:HOME=rel", unknown: true},
		{name: "a broken escape", kind: "opencode", marker: "account:v1:HOME=%2", unknown: true},
		{name: "another order", kind: "opencode", marker: "account:v1:HOME-,CODEX_HOME-", unknown: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			row := accountRow(tc.marker, "worker", "p", tc.kind)
			got, err := LiveWorkerAccount(env, tc.kind, row)
			if (err != nil) != tc.unknown {
				t.Fatalf("err=%v want unknown=%v", err, tc.unknown)
			}
			want := env.Clone()
			for name, value := range tc.change {
				if want[name] = value; value == "" {
					delete(want, name)
				}
			}
			if tc.unknown {
				// No reader may fall back to the caller's account.
				got = LiveWorkerEnv(env, tc.kind, row)
				want = platform.Env{"COPILOT_HOME": "/caller-copilot", "KEEP": "1"}
			}
			if !reflect.DeepEqual(got, want) {
				t.Fatalf("got %v want %v", got, want)
			}
		})
	}
	if !reflect.DeepEqual(env, before) {
		t.Fatalf("the caller's environment changed: %v", env)
	}
}

// A private FX_HOME that soho makes for each launch is not an account, and the
// request and the row agree about it.
func TestSoh997FxPrivateHomeIsNotAnAccount(t *testing.T) {
	env := platform.Env{"SOHO_TRANSPORT": "hc", "HOME": "/h"}
	o := spawnOptions{name: "fx", mcp: "none"}
	armFxMcpHome(&o, t.TempDir())
	marker := accountRowMarker(&o, "fx", env)
	if marker != "account:v1:" {
		t.Fatalf("marker=%q", marker)
	}
	if !newAccountRequest(&spawnOptions{mcp: "none"}, "fx", env).matches(accountRow(marker, "fx", "t7", "fx"), "fx") {
		t.Fatal("the next request does not match the worker")
	}
}

// spawn --reuse --name takes a released worker back only for its own account.
func TestSoh997ReadoptChecksTheAccount(t *testing.T) {
	for _, same := range []bool{true, false} {
		f := readoptFixture(t, "idle", "grok", "")
		folder := t.TempDir()
		fields := accountRow("account:v1:GROK_HOME="+urlFolder(folder), readoptStoredFields(f.cwd)...)
		writeStoredReleasedRow(t, &f, fields)
		if same {
			f.env["GROK_HOME"] = folder
		}
		args := []string{"worker", "--reuse", "--name", "build-2"}
		if !same {
			code, message, calls := runCmdSpawnExpectError(t, f, args)
			if want := "spawn: released worker 'build-2' cannot be re-adopted: account differs; release it with --close or pick another name"; code != 2 || message != want {
				t.Fatalf("exit=%d message=%q", code, message)
			}
			assertNoTerminalOpened(t, calls)
			continue
		}
		code, stdout, stderr, _ := runCmdSpawn(t, f, args)
		assertNoFolder(t, stdout+stderr, folder)
		if rows := rosterRowsOf(t, f); code != 0 || len(rows) != 1 || rows[0] != strings.Join(fields, "\t") {
			t.Fatalf("exit=%d rows=%q stderr=%q", code, rows, stderr)
		}
	}
}

// The account column keeps the place of the effective effort before it, and
// model-set still writes that column only on a row that recorded it.
func TestSoh997EffortWritersKeepTheAccount(t *testing.T) {
	dir := t.TempDir()
	row := accountRow("account:v1:HOME-", "worker", "t7", "pi")
	core.RosterAppend(dir, row)
	core.RosterUpdateEffortEffective(dir, "worker", "low")
	if got := core.RosterLine(dir, "worker"); got != strings.Join(row, "\t") {
		t.Fatalf("model-set wrote an effort nobody recorded: %q", got)
	}
	core.RosterRecordEffortEffective(dir, "worker", "high")
	core.RosterUpdateEffortEffective(dir, "worker", "max")
	core.RosterSetRole(dir, "worker", "reviewer")
	core.RosterSetModel(dir, "worker", "m", "low")
	core.RosterReplacePane(dir, "t7", "t9")
	fields := strings.Split(core.RosterLine(dir, "worker"), "\t")
	if len(fields) != 24 || fields[22] != "max" || fields[23] != "account:v1:HOME-" || fields[1] != "t9" || fields[3] != "reviewer" || fields[8] != "m" {
		t.Fatalf("fields=%q", fields)
	}
}

// accountCase is one shell and its configuration: what the caller has in the
// variable, what worker.env sends, and the login shell.
type accountCase struct{ caller, workerEnv, login string }

func (c accountCase) options(name, kind string) (*spawnOptions, platform.Env) {
	env := platform.Env{"SOHO_TRANSPORT": "hc", "HOME": "/no-such-home"}
	if c.caller != "" {
		env[name] = c.caller
	}
	o := &spawnOptions{name: "w", loginShell: c.login}
	if c.workerEnv != "" {
		o.workerEnv = map[string]string{name: c.workerEnv}
	}
	return o, env
}

// The account of a worker does not depend on the shell that asks: the field
// says what the worker got, for every variable that its kind reads.
func TestSoh997AnotherShellKeepsTheAccount(t *testing.T) {
	folder, shell := t.TempDir(), t.TempDir()
	variables := map[string]string{
		"CLAUDE_CONFIG_DIR": "claude", "CODEX_HOME": "codex", "PI_CODING_AGENT_DIR": "pi", "COPILOT_HOME": "copilot", "GROK_HOME": "grok",
		"XDG_CONFIG_HOME": "opencode", "XDG_DATA_HOME": "opencode", "XDG_STATE_HOME": "opencode",
	}
	for name, kind := range variables {
		for _, tc := range []struct {
			name      string
			open, ask accountCase
			item      string // what the field holds for the variable
			live      string // what a reader in the asking shell uses
			reused    bool
			sent      string // what reopen sends
		}{
			{"opened without, asked from a shell with it", accountCase{}, accountCase{caller: shell}, name + "-", "", true, ""},
			{"opened from a shell with it, asked without", accountCase{caller: shell}, accountCase{}, name + "-", "", true, ""},
			{"in the shell and in worker.env, asked without the first", accountCase{caller: folder, workerEnv: folder}, accountCase{workerEnv: folder}, name + "=" + urlFolder(folder), folder, true, folder},
			{"in worker.env, asked from another shell without it", accountCase{workerEnv: folder}, accountCase{caller: shell}, name + "=" + urlFolder(folder), folder, false, folder},
			{"login shell on both sides", accountCase{caller: shell, login: "/bin/zsh"}, accountCase{caller: folder, login: "/bin/zsh"}, "", folder, true, ""},
			{"login shell when opened", accountCase{login: "/bin/zsh"}, accountCase{caller: shell}, "", shell, true, ""},
			{"login shell when asked", accountCase{}, accountCase{caller: shell, login: "/bin/zsh"}, name + "-", "", true, ""},
			{"login shell when opened, a folder asked for", accountCase{login: "/bin/zsh"}, accountCase{workerEnv: folder}, "", "", false, ""},
		} {
			t.Run(name+", "+tc.name, func(t *testing.T) {
				o, env := tc.open.options(name, kind)
				row := accountRow(accountRowMarker(o, kind, env), "w", "t7", kind)
				items := strings.Split(strings.TrimPrefix(row[23], "account:v1:"), ",")
				if found := slices.Contains(items, tc.item); found != true && tc.item != "" || tc.item == "" && strings.Contains(row[23], name) {
					t.Fatalf("field %q, want the item %q", row[23], tc.item)
				}
				ask, askEnv := tc.ask.options(name, kind)
				if live := LiveWorkerEnv(askEnv, kind, row).Get(name); live != tc.live {
					t.Fatalf("a reader uses %q, want %q", live, tc.live)
				}
				if got := newAccountRequest(ask, kind, askEnv).matches(row, kind); got != tc.reused {
					t.Fatalf("reused=%v want %v", got, tc.reused)
				}
				account, err := RosterWorkerAccount(row)
				if err != nil {
					t.Fatal(err)
				}
				applyReopenAccount(ask, kind, account, askEnv)
				if got := ask.workerEnv[name]; got != tc.sent {
					t.Fatalf("reopen sends %q, want %q", got, tc.sent)
				}
			})
		}
	}
}

// The whole spawn, with the same default account in both shells.
func TestSoh997ReuseFromAnotherShell(t *testing.T) {
	const model = "gpt-9-shared"
	for _, tc := range []struct {
		name, marker      string
		caller, workerEnv string // A, B or none
	}{
		{"opened without, asked with", "account:v1:CODEX_HOME-", "B", ""},
		{"opened and asked without", "account:v1:CODEX_HOME-", "", ""},
		{"worker.env, asked with another folder in the shell", "account:v1:CODEX_HOME=A", "B", "A"},
		{"login shell when opened", "account:v1:", "B", ""},
	} {
		for _, lanes := range []string{"off", "on"} {
			t.Run(tc.name+", lanes "+lanes, func(t *testing.T) {
				cwd, bin, state, env, ctx := hcSpawnFixture(t, "reviewer", "codex")
				env["SOHO_LANES"], env["SOHO_LANE_REVIEW_PANES"] = lanes, "2"
				folders := map[string]string{"A": t.TempDir(), "B": t.TempDir()}
				for _, dir := range []string{filepath.Join(env["HOME"], ".codex"), folders["A"], folders["B"]} {
					writeCodexCatalog(t, dir, model, "high")
				}
				if tc.caller != "" {
					env["CODEX_HOME"] = folders[tc.caller]
				}
				if tc.workerEnv != "" {
					setWorkerEnv(ctx, "CODEX_HOME", folders[tc.workerEnv])
				}
				row := accountRow(strings.ReplaceAll(tc.marker, "=A", "="+urlFolder(folders["A"])), "old", "t7", "codex", "reviewer", "openai", "0", cwd, "now", model, "full", "reviewer", "review", "", "", "high", "inherit")
				writeAccountFile(t, filepath.Join(state, "sX", "agents.tsv"), strings.Join(row, "\t")+"\n")
				if _, err := fakecli.Install(t, bin, "hc", []fakecli.Rule{
					{Argv: []string{"get", "t1", "--json"}, Stdout: hcCallerTerminal},
					{Argv: []string{"get", "old", "--json"}, Stdout: `{"address":"t7","state":"live","status":{"state":"idle","app":"codex"}}`},
					{Argv: []string{"get", "t8", "--json"}, Stdout: managedCoreRecord("t8", "reviewer", "codex", "idle")},
					{Argv: []string{"ls", "--label", "soho.session=sX", "--json"}, Stdout: `{"terminals":[{"address":"t7","name":"old","state":"live","status":{"state":"idle","app":"codex"}}]}`},
				}); err != nil {
					t.Fatal(err)
				}
				conn := newFakeSpawnRPCConn(rpcHelloSuccess + "\n" + rpcRunNewWorker + "\n")
				seedWorkerExitReceiptAt(t, conn, "t8")
				exit, out, stderr, _ := spawnHcExitWithConn(t, bin, []string{"reviewer", "--reuse", "--model", model, "--effort", "high", "--approvals", "full"}, ctx, env, cwd, conn)
				if exit != nil || !spawnJSONHasField(t, out.String(), `"reused": true`) || conn.getConnectCount() != 0 {
					t.Fatalf("exit=%+v out=%s stderr=%s", exit, out, stderr)
				}
			})
		}
	}
}

// Two spellings of one folder are one account; the row keeps the text given.
func TestSoh997OneFolderInTwoSpellings(t *testing.T) {
	home := t.TempDir()
	real := filepath.Join(home, ".codex")
	link := filepath.Join(t.TempDir(), "link")
	if err := os.MkdirAll(filepath.Join(real, "sub"), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(real, link); err != nil {
		t.Skipf("no links here: %v", err)
	}
	slash := string(filepath.Separator)
	missing := filepath.Join(home, "missing")
	for _, tc := range []struct {
		name, kind, variable, open, ask string
		reused                          bool
	}{
		{"a final slash", "codex", "CODEX_HOME", real, real + slash, true},
		{"a link", "codex", "CODEX_HOME", real, link, true},
		{"a link when opened", "codex", "CODEX_HOME", link, real, true},
		{"a missing folder with a final slash", "codex", "CODEX_HOME", missing + slash, missing, true},
		{"two missing folders", "codex", "CODEX_HOME", missing, missing + "2", false},
		{"a folder inside", "codex", "CODEX_HOME", real, filepath.Join(real, "sub"), false},
		{"the default folder in full, asked", "codex", "CODEX_HOME", "", real, true},
		{"the default folder in full, opened", "codex", "CODEX_HOME", real, "", true},
		{"the default folder of XDG_DATA_HOME", "opencode", "XDG_DATA_HOME", "", filepath.Join(home, ".local", "share"), true},
		{"~/.claude in full is another account", "claude", "CLAUDE_CONFIG_DIR", "", filepath.Join(home, ".claude"), false},
		{"the home in full", "codex", "HOME", "", home + slash, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			env := platform.Env{"SOHO_TRANSPORT": "hc", "HOME": home}
			options := func(folder string) *spawnOptions {
				if folder == "" {
					return &spawnOptions{}
				}
				return &spawnOptions{workerEnv: map[string]string{tc.variable: folder}}
			}
			marker := accountRowMarker(options(tc.open), tc.kind, env)
			if tc.open != "" && !strings.Contains(marker, tc.variable+"="+urlFolder(tc.open)) {
				t.Fatalf("the row changed the text: %q", marker)
			}
			if got := newAccountRequest(options(tc.ask), tc.kind, env).matches(accountRow(marker, "w", "t7", tc.kind), tc.kind); got != tc.reused {
				t.Fatalf("reused=%v want %v", got, tc.reused)
			}
		})
	}
}

// A variable of another kind is recorded only when a channel sent it, and
// never decides about reuse.
func TestSoh997OtherKindsVariablesAreNotRecordedAsAbsent(t *testing.T) {
	env := platform.Env{"SOHO_TRANSPORT": "hc", "HOME": "/no-such-home", "GROK_HOME": "/shell"}
	marker := accountRowMarker(&spawnOptions{}, "codex", env)
	if marker != "account:v1:CODEX_HOME-" {
		t.Fatalf("marker=%q", marker)
	}
	other := &spawnOptions{workerEnv: map[string]string{"GROK_HOME": "/other"}}
	if !newAccountRequest(other, "codex", env).matches(accountRow(marker, "w", "t7", "codex"), "codex") {
		t.Fatal("a variable of grok kept a codex worker from reuse")
	}
}

// The jail delivers its session folder as the Claude profile.
func TestSoh997JailFolderIsTheAccount(t *testing.T) {
	jail := t.TempDir()
	env := platform.Env{"SOHO_TRANSPORT": "hc", "HOME": "/no-such-home", "CLAUDE_CONFIG_DIR": "/shell"}
	marker := accountRowMarker(&spawnOptions{aiJail: jail}, "claude", env)
	if want := "account:v1:CLAUDE_CONFIG_DIR=" + urlFolder(jail); marker != want {
		t.Fatalf("marker=%q want %q", marker, want)
	}
	if got := LiveWorkerEnv(env, "claude", accountRow(marker, "w", "t7", "claude")).Get("CLAUDE_CONFIG_DIR"); got != jail {
		t.Fatalf("a reader uses %q", got)
	}
}
