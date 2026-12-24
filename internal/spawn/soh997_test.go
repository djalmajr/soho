package spawn

import (
	"io/fs"
	"os"
	"path/filepath"
	"reflect"
	"runtime"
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
		{"the default account for a request of B", "account:v1:", "B", false},
		{"account A for a request of the default one", "account:v1:CODEX_HOME=A", "", false},
		{"the default account twice", "account:v1:", "", true},
		{"a row of v0.8.11", "", "B", true},
		{"a variable that codex does not read", "account:v1:CLAUDE_CONFIG_DIR=A,CODEX_HOME=A,XDG_DATA_HOME=A", "A", true},
		{"a value the row does not keep", "account:v1:CODEX_HOME?", "A", false},
		{"a value the row does not keep, for the default account", "account:v1:CODEX_HOME?", "", false},
		{"a field that cannot be read", "account:v9:CODEX_HOME=A", "A", false},
		{"another home", "account:v1:HOME=A", "", false},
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
		{name: "nothing chosen", want: "account:v1:"},
		{name: "a plain folder", workerEnv: map[string]string{"CODEX_HOME": plain}, want: "account:v1:CODEX_HOME=" + urlFolder(plain)},
		{name: "a folder with a tab, a line break and a letter outside ASCII", workerEnv: map[string]string{"CODEX_HOME": odd}, want: "account:v1:CODEX_HOME=" + urlFolder(odd)},
		{name: "two variables, in the order of the list", workerEnv: map[string]string{"XDG_DATA_HOME": plain, "CODEX_HOME": plain}, want: "account:v1:CODEX_HOME=" + urlFolder(plain) + ",XDG_DATA_HOME=" + urlFolder(plain)},
		{name: "the value of the caller", caller: map[string]string{"CODEX_HOME": plain}, workerEnv: map[string]string{"CODEX_HOME": plain}, want: "account:v1:"},
		{name: "a relative path", workerEnv: map[string]string{"XDG_DATA_HOME": "relative-secret/dir"}, want: "account:v1:XDG_DATA_HOME?"},
		{name: "a tilde", workerEnv: map[string]string{"XDG_DATA_HOME": "~/tilde-secret"}, want: "account:v1:XDG_DATA_HOME?"},
		{name: "an empty value", workerEnv: map[string]string{"XDG_DATA_HOME": ""}, want: "account:v1:"},
		{name: "the caller's profile is not sent", caller: map[string]string{"CODEX_HOME": plain}, want: "account:v1:CODEX_HOME-"},
		{name: "HOME dropped", args: []string{"--env-drop", "HOME"}, want: "account:v1:HOME-"},
		{name: "HOME dropped, with USERPROFILE", caller: map[string]string{"USERPROFILE": plain}, args: []string{"--env-drop", "HOME"}, want: "account:v1:HOME-"},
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
	if got := accountRowMarker(&o, "pi", env); got != "account:v1:" {
		t.Fatalf("--env-from brings the caller's folder back: %q", got)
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
		{name: "nothing differs", kind: "opencode", marker: "account:v1:"},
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
