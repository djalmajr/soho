package cli

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"

	"github.com/djalmajr/soho/internal/core"
	"github.com/djalmajr/soho/internal/testutil/fakecli"
)

// bindRPCControlFile is the control file the fixture assigns in the project
// root: its content is the path the re-executed RPC fake records the
// terminal.run params to. The role arrives in argv and the control in a
// file — the fixture pattern copies_release_test.go uses — so the
// re-executed fake reads nothing from the environment outside the
// architectural boundary.
const bindRPCControlFile = ".bind-rpc-log-path"

// This fixture is the test image installed as hc: for `hc connect --json` it
// answers the handshake, records the terminal.run params (caller and labels)
// and fails the run, so a spawn leaves its identity on disk without a worker.
func init() {
	if len(os.Args) != 3 || os.Args[1] != "connect" || os.Args[2] != "--json" {
		return
	}
	data, err := os.ReadFile(bindRPCControlFile)
	if err != nil {
		return
	}
	log := strings.TrimSpace(string(data))
	if log == "" {
		return
	}
	decoder := json.NewDecoder(os.Stdin)
	var request struct {
		Method string          `json:"method"`
		Params json.RawMessage `json:"params"`
	}
	if decoder.Decode(&request) != nil || request.Method != "hello" {
		os.Exit(90)
	}
	fmt.Fprintln(os.Stdout, `{"jsonrpc":"2.0","id":1,"result":{"generation":1}}`)
	if decoder.Decode(&request) != nil || (request.Method != "terminal.run") {
		os.Exit(91)
	}
	line := append(append([]byte{}, request.Params...), '\n')
	file, err := os.OpenFile(log, os.O_WRONLY|os.O_CREATE|os.O_APPEND, 0o600)
	if err != nil {
		os.Exit(92)
	}
	_, _ = file.Write(line)
	_ = file.Close()
	fmt.Fprintln(os.Stdout, `{"jsonrpc":"2.0","id":2,"error":{"code":-32000,"message":"stop here","data":{"kind":"internal","hint":"fixture"}}}`)
	os.Exit(0)
}

// writeBindRPCControl assigns the RPC fake its log path and returns it: the
// control file goes in the project root, the cwd the fake inherits.
func writeBindRPCControl(t *testing.T, root string) string {
	t.Helper()
	log := filepath.Join(root, "rpc.log")
	if err := os.WriteFile(filepath.Join(root, bindRPCControlFile), []byte(log+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	return log
}

const (
	bgSessionA = "0a1b2c3d-1111-4222-8333-444455556666"
	bgSessionB = "0a1b2c3d-7777-4888-8999-aaaabbbbcccc"
	bgInherit  = "t13ss"
	bgShown    = "tshow"
)

const bgRefusal = "soho: %s: this process is a Claude Code background job; HC_TERMINAL_ID='t13ss' was inherited from the daemon that started it and is not verified; run 'soho bind <terminal>' with the terminal that shows this session; nothing was changed\n"

// bgRecord is one live `hc get` record; the app is Claude Code unless named.
func bgRecord(address string, created int64, state, app string) string {
	return fmt.Sprintf(`{"address":%q,"state":%q,"created_ms":%d,"labels":{"soho.session":"s-%s"},"status":{"app":%q,"state":"working"}}`, address, state, created, address, app)
}

// newBgFixture is a hc project whose process is a Claude Code background
// job: CLAUDE_JOB_DIR and a session UUID set, the daemon's terminal
// inherited, and a fake hc that knows the inherited and the shown terminals.
func newBgFixture(t *testing.T, extra ...fakecli.Rule) (hcGuardFixture, string) {
	t.Helper()
	f := newHcGuardFixture(t)
	bin := f.env["PATH"]
	f.env["XDG_CONFIG_HOME"] = filepath.Join(f.root, "config")
	f.env["SOHO_FAKECLI_CONFIG"] = bin
	f.env["HC_TERMINAL_ID"] = bgInherit
	f.env["CLAUDE_JOB_DIR"] = filepath.Join(f.root, "job")
	f.env["CLAUDE_CODE_SESSION_ID"] = bgSessionA
	rules := []fakecli.Rule{
		{Argv: []string{"get", bgInherit, "--json"}, Stdout: bgRecord(bgInherit, 500, "live", "claude-code")},
		{Argv: []string{"get", bgShown, "--json"}, Stdout: bgRecord(bgShown, 1000, "live", "claude-code")},
		{Argv: []string{"ls", "--label", "soho.session=s-" + bgShown, "--json"}, Stdout: `{"terminals":[]}`},
		{Argv: []string{"ls", "--label", "soho.session=s-" + bgInherit, "--json"}, Stdout: `{"terminals":[]}`},
	}
	rules = append(extra, rules...)
	if _, err := fakecli.Install(t, bin, "hc", rules); err != nil {
		t.Fatal(err)
	}
	return f, bin
}

func hcCalls(t *testing.T, bin string) []string {
	t.Helper()
	calls, err := fakecli.ReadCalls(filepath.Join(bin, "hc.calls.jsonl"))
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	if err != nil {
		t.Fatal(err)
	}
	var out []string
	for _, call := range calls {
		out = append(out, strings.Join(call.Argv, " "))
	}
	return out
}

// onlyInherited asserts every hc call read the inherited terminal and returns
// how many there were: what a command did before this gate existed.
func onlyInherited(t *testing.T, bin string) int {
	t.Helper()
	calls := hcCalls(t, bin)
	for _, call := range calls {
		if call != "get "+bgInherit+" --json" {
			t.Fatalf("unexpected hc call %q in %v", call, calls)
		}
	}
	return len(calls)
}

// assertInheritedOnlyAsSessionRead fails when a call uses the inherited
// terminal beyond the gate's session-layer read of it: with a valid binding
// the bound terminal stays the identity, so no roster, label or terminal.run
// read may name the inherited one.
func assertInheritedOnlyAsSessionRead(t *testing.T, bin string) {
	t.Helper()
	for _, call := range hcCalls(t, bin) {
		if call == "get "+bgInherit+" --json" {
			continue
		}
		if strings.Contains(call, bgInherit) || strings.Contains(call, "s-"+bgInherit) {
			t.Fatalf("the inherited terminal was used beyond the session read: %s", call)
		}
	}
}

func bgBind(t *testing.T, f hcGuardFixture, terminal string) {
	t.Helper()
	code, out, stderr := f.run(t, "bind", terminal)
	if code != 0 {
		t.Fatalf("bind %s: code=%d out=%q stderr=%q", terminal, code, out, stderr)
	}
}

func TestBackgroundJobRefusedWithoutBind(t *testing.T) {
	for _, args := range [][]string{
		{"spawn", "implementer"}, {"run", "implementer", "brief.md"}, {"status"}, {"wait", "w1", "--wake"},
		{"wait", "w1"}, {"dispatch", "w1", "brief.md"}, {"init"}, {"title", "x"}, {"release", "w1"}, {"accept", "w1"},
		{"procs"}, {"copies"}, {"roster"}, {"collect", "w1"}, {"send", "t1", "hi"},
	} {
		t.Run(strings.Join(args, "_"), func(t *testing.T) {
			f, bin := newBgFixture(t)
			code, out, stderr := f.run(t, args...)
			if code != 2 || out != "" || stderr != fmt.Sprintf(bgRefusal, args[0]) {
				t.Fatalf("code=%d out=%q stderr=%q", code, out, stderr)
			}
			// The gate resolves the effective configuration, the session
			// layer included, so the only hc traffic a refusal makes is the
			// inherited session read; nothing else may reach hc.
			onlyInherited(t, bin)
			for _, name := range []string{filepath.Join("state", "hc-"+bgInherit), filepath.Join("state", "hc-"+bgShown), "state/friction.log"} {
				if _, err := os.Lstat(filepath.Join(f.root, name)); !os.IsNotExist(err) {
					t.Fatalf("%s exists after a refusal: %v", name, err)
				}
			}
		})
	}
}

func TestBackgroundJobExemptCommandsPassWithoutBind(t *testing.T) {
	for _, args := range [][]string{
		{"help"}, {"--help"}, {"-h"}, {"--version"}, {"spawn", "--help"}, {"bind", "--help"}, {"kinds"},
		{"config", "get", "transport"}, {"gate", "--help"}, {"mutation-guard", "--help"}, {"inventory", "--help"},
		{"lint"}, {"hook", "doctor"}, {"doctor"}, {"nonesuch"},
	} {
		t.Run(strings.Join(args, "_"), func(t *testing.T) {
			f, _ := newBgFixture(t)
			_, _, stderr := f.run(t, args...)
			if strings.Contains(stderr, "background job") && strings.Contains(stderr, "nothing was changed") {
				t.Fatalf("the identity gate refused an exempt command: %q", stderr)
			}
		})
	}
}

// baselineStatusCalls is the number of hc reads `soho status` makes in a
// plain hc terminal, with none of the Claude Code variables.
func baselineStatusCalls(t *testing.T) int {
	t.Helper()
	f, bin := newBgFixture(t)
	delete(f.env, "CLAUDE_JOB_DIR")
	delete(f.env, "CLAUDE_CODE_SESSION_ID")
	if code, _, stderr := f.run(t, "status"); code != 0 {
		t.Fatalf("baseline status: code=%d stderr=%q", code, stderr)
	}
	return onlyInherited(t, bin)
}

func TestForegroundSessionUnchanged(t *testing.T) {
	for _, mode := range []string{"unset", "empty"} {
		t.Run(mode, func(t *testing.T) {
			f, bin := newBgFixture(t)
			delete(f.env, "CLAUDE_JOB_DIR")
			if mode == "empty" {
				f.env["CLAUDE_JOB_DIR"] = ""
			}
			code, out, stderr := f.run(t, "status")
			if code != 0 || strings.Contains(stderr, "background job") {
				t.Fatalf("code=%d out=%q stderr=%q", code, out, stderr)
			}
			// The gate adds no read: the calls are the ones status made before it.
			if got, want := onlyInherited(t, bin), baselineStatusCalls(t); got != want {
				t.Fatalf("hc calls: %d want %d", got, want)
			}
		})
	}
}

func TestNonClaudeProcessUnchanged(t *testing.T) {
	f, bin := newBgFixture(t)
	delete(f.env, "CLAUDE_JOB_DIR")
	delete(f.env, "CLAUDE_CODE_SESSION_ID")
	code, _, stderr := f.run(t, "status")
	if code != 0 || strings.Contains(stderr, "background job") {
		t.Fatalf("code=%d stderr=%q", code, stderr)
	}
	if got, want := onlyInherited(t, bin), baselineStatusCalls(t); got != want {
		t.Fatalf("hc calls: %d want %d", got, want)
	}
}

func TestBindCommandVerifiesAndRecords(t *testing.T) {
	f, bin := newBgFixture(t, fakecli.Rule{Argv: []string{"get", "tother", "--json"}, Stdout: bgRecord("tother", 77, "live", "claude-code")})
	code, out, stderr := f.run(t, "bind", bgShown)
	if code != 0 || stderr != "" || out != fmt.Sprintf("{\"bound\":%q,\"session_id\":%q}\n", bgShown, bgSessionA) {
		t.Fatalf("code=%d out=%q stderr=%q", code, out, stderr)
	}
	// bind reads the shown terminal, then the inherited terminal's session
	// label to resolve the session layer the gate also reads.
	if calls := hcCalls(t, bin); strings.Join(calls, "|") != "get "+bgShown+" --json|get "+bgInherit+" --json" {
		t.Fatalf("hc calls: %v", calls)
	}
	root := filepath.Join(f.root, "state")
	file := core.BindPath(root, bgSessionA)
	raw, err := os.ReadFile(file)
	if err != nil {
		t.Fatal(err)
	}
	var rec core.BindRecord
	if err := json.Unmarshal(raw, &rec); err != nil {
		t.Fatal(err)
	}
	if rec.Version != 1 || rec.SessionID != bgSessionA || rec.Terminal != bgShown || rec.TerminalCreatedMS != 1000 || rec.BoundMS <= 0 {
		t.Fatalf("record: %+v", rec)
	}
	if runtime.GOOS != "windows" {
		fileInfo, _ := os.Stat(file)
		dirInfo, _ := os.Stat(core.BindsDir(root))
		if fileInfo.Mode().Perm() != 0o600 || dirInfo.Mode().Perm() != 0o700 {
			t.Fatalf("modes: file %v dir %v", fileInfo.Mode().Perm(), dirInfo.Mode().Perm())
		}
	}
	// A second bind to another terminal overwrites the same key.
	bgBind(t, f, "tother")
	got, found, err := core.ReadBind(root, bgSessionA)
	if err != nil || !found || got.Terminal != "tother" || got.TerminalCreatedMS != 77 {
		t.Fatalf("overwrite: %+v found=%v err=%v", got, found, err)
	}
	entries, _ := os.ReadDir(core.BindsDir(root))
	if len(entries) != 1 {
		t.Fatalf("one key expected, got %d entries", len(entries))
	}
}

func TestBindCommandRefusals(t *testing.T) {
	type tc struct {
		name   string
		args   []string
		mutate func(*testing.T, hcGuardFixture, string)
		want   string
		calls  int
	}
	for _, c := range []tc{
		{name: "traversal", args: []string{"bind", "../../etc"}, want: `bind: "../../etc" is not a valid Core terminal name`},
		{name: "injection", args: []string{"bind", "t1; rm"}, want: `bind: "t1; rm" is not a valid Core terminal name`},
		{name: "upper", args: []string{"bind", "T1"}, want: `is not a valid Core terminal name`},
		{name: "too-long", args: []string{"bind", strings.Repeat("a", 33)}, want: `is not a valid Core terminal name`},
		{name: "no-argument", args: []string{"bind"}, want: "bind: usage: soho bind <terminal>"},
		{name: "two-arguments", args: []string{"bind", "t1", "t2"}, want: "bind: usage: soho bind <terminal>"},
		{name: "not-claude-app", args: []string{"bind", "tshell"}, want: "terminal tshell does not show a Claude Code session", calls: 1},
		{name: "not-live", args: []string{"bind", "tdead"}, want: "terminal tdead is not live", calls: 1},
		{name: "unknown-terminal", args: []string{"bind", "tmissing"}, want: "bind: cannot read terminal tmissing", calls: 1},
		{name: "no-job-dir", args: []string{"bind", bgShown}, mutate: func(_ *testing.T, f hcGuardFixture, _ string) { delete(f.env, "CLAUDE_JOB_DIR") }, want: "bind: this process is not a Claude Code background job; nothing to bind"},
		{name: "empty-job-dir", args: []string{"bind", bgShown}, mutate: func(_ *testing.T, f hcGuardFixture, _ string) { f.env["CLAUDE_JOB_DIR"] = "" }, want: "nothing to bind"},
		{name: "session-traversal", args: []string{"bind", bgShown}, mutate: func(_ *testing.T, f hcGuardFixture, _ string) { f.env["CLAUDE_CODE_SESSION_ID"] = "../x" }, want: "nothing to bind"},
		{name: "session-not-uuid", args: []string{"bind", bgShown}, mutate: func(_ *testing.T, f hcGuardFixture, _ string) { f.env["CLAUDE_CODE_SESSION_ID"] = "session-1" }, want: "nothing to bind"},
		{name: "session-upper", args: []string{"bind", bgShown}, mutate: func(_ *testing.T, f hcGuardFixture, _ string) {
			f.env["CLAUDE_CODE_SESSION_ID"] = strings.ToUpper(bgSessionA)
		}, want: "nothing to bind"},
		{name: "no-session", args: []string{"bind", bgShown}, mutate: func(_ *testing.T, f hcGuardFixture, _ string) { delete(f.env, "CLAUDE_CODE_SESSION_ID") }, want: "nothing to bind"},
		{name: "legacy-transport", args: []string{"bind", bgShown}, mutate: func(_ *testing.T, f hcGuardFixture, _ string) { f.env["SOHO_TRANSPORT"] = "herdr" }, want: "bind: needs transport=hc"},
	} {
		t.Run(c.name, func(t *testing.T) {
			f, bin := newBgFixture(t,
				fakecli.Rule{Argv: []string{"get", "tshell", "--json"}, Stdout: bgRecord("tshell", 9, "live", "zsh")},
				fakecli.Rule{Argv: []string{"get", "tdead", "--json"}, Stdout: bgRecord("tdead", 9, "finished", "claude-code")})
			if c.mutate != nil {
				c.mutate(t, f, bin)
			}
			code, out, stderr := f.run(t, c.args...)
			if code != 2 || out != "" || !strings.HasPrefix(stderr, "soho: ") || !strings.Contains(stderr, c.want) || strings.Count(stderr, "\n") != 1 {
				t.Fatalf("code=%d out=%q stderr=%q want %q", code, out, stderr, c.want)
			}
			if calls := hcCalls(t, bin); len(calls) != c.calls {
				t.Fatalf("hc calls: %v want %d", calls, c.calls)
			}
			if _, err := os.Lstat(filepath.Join(f.root, "state", "binds")); !os.IsNotExist(err) {
				t.Fatalf("a refused bind wrote state: %v", err)
			}
		})
	}
}

func TestBindRefusesLinkAtBindingFile(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("symlink creation needs privileges on Windows")
	}
	for _, kind := range []string{"file-link", "directory", "dir-link"} {
		t.Run(kind, func(t *testing.T) {
			f, _ := newBgFixture(t)
			root := filepath.Join(f.root, "state")
			victim := filepath.Join(f.root, "victim.txt")
			if err := os.WriteFile(victim, []byte("keep"), 0o600); err != nil {
				t.Fatal(err)
			}
			if err := os.MkdirAll(filepath.Join(root, "binds"), 0o700); err != nil {
				t.Fatal(err)
			}
			file := core.BindPath(root, bgSessionA)
			switch kind {
			case "file-link":
				if err := os.Symlink(victim, file); err != nil {
					t.Fatal(err)
				}
			case "directory":
				if err := os.Mkdir(file, 0o700); err != nil {
					t.Fatal(err)
				}
			case "dir-link":
				other := filepath.Join(f.root, "elsewhere")
				if err := os.Mkdir(other, 0o700); err != nil {
					t.Fatal(err)
				}
				if err := os.Remove(filepath.Join(root, "binds")); err != nil {
					t.Fatal(err)
				}
				if err := os.Symlink(other, filepath.Join(root, "binds")); err != nil {
					t.Fatal(err)
				}
			}
			code, _, stderr := f.run(t, "bind", bgShown)
			if code != 2 || !strings.Contains(stderr, "bind: cannot record the binding") {
				t.Fatalf("bind: code=%d stderr=%q", code, stderr)
			}
			if raw, _ := os.ReadFile(victim); string(raw) != "keep" {
				t.Fatalf("the link target was written: %q", raw)
			}
			if kind == "dir-link" {
				if entries, _ := os.ReadDir(filepath.Join(f.root, "elsewhere")); len(entries) != 0 {
					t.Fatalf("written through the directory link: %v", entries)
				}
			}
			// In use the unreadable binding is no binding: the refusal returns.
			code, _, stderr = f.run(t, "status")
			if code != 2 || stderr != fmt.Sprintf(bgRefusal, "status") {
				t.Fatalf("status: code=%d stderr=%q", code, stderr)
			}
		})
	}
}

func TestBindUnusableFileMeansNoBinding(t *testing.T) {
	valid := `{"version":1,"session_id":"` + bgSessionA + `","terminal":"tshow","bound_ms":1,"terminal_created_ms":1000}`
	for name, content := range map[string]string{
		"corrupt":          "{not json",
		"unknown-version":  `{"version":2,"session_id":"` + bgSessionA + `","terminal":"tshow","bound_ms":1,"terminal_created_ms":1000}`,
		"other-session":    `{"version":1,"session_id":"` + bgSessionB + `","terminal":"tshow","bound_ms":1,"terminal_created_ms":1000}`,
		"bad-terminal":     `{"version":1,"session_id":"` + bgSessionA + `","terminal":"../x","bound_ms":1,"terminal_created_ms":1000}`,
		"extra-field":      `{"version":1,"session_id":"` + bgSessionA + `","terminal":"tshow","bound_ms":1,"terminal_created_ms":1000,"x":1}`,
		"trailing-garbage": valid + "garbage",
		"second-object":    valid + `{}`,
	} {
		t.Run(name, func(t *testing.T) {
			f, bin := newBgFixture(t)
			root := filepath.Join(f.root, "state")
			if err := os.MkdirAll(core.BindsDir(root), 0o700); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(core.BindPath(root, bgSessionA), []byte(content), 0o600); err != nil {
				t.Fatal(err)
			}
			code, _, stderr := f.run(t, "status")
			if code != 2 || stderr != fmt.Sprintf(bgRefusal, "status") {
				t.Fatalf("code=%d stderr=%q", code, stderr)
			}
			// The unusable binding triggers no read of its own; the only hc
			// traffic is the gate's inherited session-layer read.
			onlyInherited(t, bin)
		})
	}
}

func TestBindingMakesTheBoundTerminalTheIdentity(t *testing.T) {
	f, bin := newBgFixture(t)
	rpcLog := writeBindRPCControl(t, f.root)
	roles := filepath.Join(f.root, "roles")
	if err := os.MkdirAll(roles, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(roles, "worker.md"), []byte("---\nkind: pi\n---\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	f.env["SOHO_ROLES"], f.env["SOHO_LANES"] = roles, "off"
	for _, exe := range []string{"pi"} {
		if _, err := fakecli.Install(t, bin, exe, nil); err != nil {
			t.Fatal(err)
		}
	}
	bgBind(t, f, bgShown)
	code, out, stderr := f.run(t, "spawn", "worker", "--fresh")
	if code == 2 && strings.Contains(stderr, "background job") {
		t.Fatalf("a bound job was refused: %q", stderr)
	}
	raw, err := os.ReadFile(rpcLog)
	if err != nil {
		t.Fatalf("no terminal.run reached hc: code=%d out=%q stderr=%q", code, out, stderr)
	}
	var params struct {
		Caller string            `json:"caller"`
		Labels map[string]string `json:"labels"`
	}
	if err := json.Unmarshal([]byte(strings.TrimSpace(strings.Split(string(raw), "\n")[0])), &params); err != nil {
		t.Fatal(err)
	}
	if params.Caller != bgShown || params.Labels["soho.session"] != "s-"+bgShown {
		t.Fatalf("terminal.run identity: caller=%q labels=%v (the inherited terminal is %s)", params.Caller, params.Labels, bgInherit)
	}
	assertInheritedOnlyAsSessionRead(t, bin)
}

func TestBindingStatusReadsTheBoundRoster(t *testing.T) {
	f, bin := newBgFixture(t)
	bgBind(t, f, bgShown)
	code, _, stderr := f.run(t, "status")
	if code != 0 || strings.Contains(stderr, "background job") {
		t.Fatalf("code=%d stderr=%q", code, stderr)
	}
	calls := strings.Join(hcCalls(t, bin), "|")
	if !strings.Contains(calls, "get "+bgShown+" --json") {
		t.Fatalf("hc calls: %s", calls)
	}
	assertInheritedOnlyAsSessionRead(t, bin)
}

func TestBindingInvalidWhenTerminalGoneOrReused(t *testing.T) {
	for _, mode := range []string{"gone", "finished", "reused", "no-created"} {
		t.Run(mode, func(t *testing.T) {
			var rule fakecli.Rule
			switch mode {
			case "gone":
				rule = fakecli.Rule{Argv: []string{"get", bgShown, "--json"}, Code: 3}
			case "finished":
				rule = fakecli.Rule{Argv: []string{"get", bgShown, "--json"}, Stdout: bgRecord(bgShown, 1000, "finished", "claude-code")}
			case "reused":
				rule = fakecli.Rule{Argv: []string{"get", bgShown, "--json"}, Stdout: bgRecord(bgShown, 2000, "live", "claude-code")}
			case "no-created":
				rule = fakecli.Rule{Argv: []string{"get", bgShown, "--json"}, Stdout: `{"address":"tshow","state":"live","status":{"app":"claude-code"}}`}
			}
			// The first read is the bind's; the gate's is the second.
			rule.Call = 2
			f, _ := newBgFixture(t, rule)
			bgBind(t, f, bgShown)
			code, _, stderr := f.run(t, "status")
			if code != 2 || stderr != fmt.Sprintf(bgRefusal, "status") {
				t.Fatalf("code=%d stderr=%q", code, stderr)
			}
		})
	}
}

func TestTwoBackgroundJobsHaveIndependentBindings(t *testing.T) {
	f, bin := newBgFixture(t,
		fakecli.Rule{Argv: []string{"get", "tother", "--json"}, Stdout: bgRecord("tother", 77, "live", "claude-code")})
	bgBind(t, f, bgShown) // job A
	// Job B: same daemon, same inherited id, another session.
	f.env["CLAUDE_CODE_SESSION_ID"] = bgSessionB
	code, _, stderr := f.run(t, "status")
	if code != 2 || stderr != fmt.Sprintf(bgRefusal, "status") {
		t.Fatalf("job B without its own binding: code=%d stderr=%q", code, stderr)
	}
	bgBind(t, f, "tother")
	f.env["CLAUDE_CODE_SESSION_ID"] = bgSessionA
	root := filepath.Join(f.root, "state")
	a, _, _ := core.ReadBind(root, bgSessionA)
	b, _, _ := core.ReadBind(root, bgSessionB)
	if a.Terminal != bgShown || b.Terminal != "tother" {
		t.Fatalf("bindings: A=%+v B=%+v", a, b)
	}
	if code, _, stderr := f.run(t, "status"); code != 0 {
		t.Fatalf("job A: code=%d stderr=%q", code, stderr)
	}
	calls := hcCalls(t, bin)
	if last := calls[len(calls)-1]; last != "get "+bgShown+" --json" {
		t.Fatalf("job A read %q last; calls=%v", last, calls)
	}
}

func TestCallerCheckPolicyAppliesToBackgroundJobs(t *testing.T) {
	for _, tc := range []struct {
		value string
		code  int
		line  string
	}{
		{"refuse", 2, ""}, {"bogus", 2, ""},
		{"warn", 0, "soho: status: this process is a Claude Code background job; HC_TERMINAL_ID='t13ss' was inherited from the daemon that started it and is not verified; run 'soho bind <terminal>' with the terminal that shows this session; continuing because caller_check=warn\n"},
		{"off", 0, ""},
	} {
		t.Run(tc.value, func(t *testing.T) {
			f, bin := newBgFixture(t)
			f.env["SOHO_CALLER_CHECK"] = tc.value
			code, _, stderr := f.run(t, "status")
			if code != tc.code {
				t.Fatalf("code=%d stderr=%q want %d", code, stderr, tc.code)
			}
			switch tc.value {
			case "warn", "off":
				if tc.line != "" && !strings.HasPrefix(stderr, tc.line) {
					t.Fatalf("stderr=%q", stderr)
				}
				if tc.line == "" && strings.Contains(stderr, "background job") {
					t.Fatalf("off must say nothing: %q", stderr)
				}
				// The gate resolves the effective configuration before it
				// lets the command pass, so one session-layer read of the
				// inherited terminal joins the ones status makes itself.
				if got, want := onlyInherited(t, bin), baselineStatusCalls(t)+1; got != want {
					t.Fatalf("the inherited identity should be used: %d calls want %d", got, want)
				}
			default:
				if stderr != fmt.Sprintf(bgRefusal, "status") {
					t.Fatalf("stderr=%q", stderr)
				}
			}
		})
	}
}

func TestBackgroundJobGateFollowsConfigFile(t *testing.T) {
	f, _ := newBgFixture(t)
	if err := os.MkdirAll(filepath.Join(f.root, ".agents"), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(f.root, ".agents", "soho.conf"), []byte("caller_check=off\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if code, _, stderr := f.run(t, "status"); code != 0 || strings.Contains(stderr, "background job") {
		t.Fatalf("code=%d stderr=%q", code, stderr)
	}
}

// The gate decides with the same effective configuration the command loads,
// the session layer included: transport=hc that only session.conf carries
// still refuses the unbound job, and caller_check=off there lets it continue
// with the inherited identity.
func TestBackgroundJobGateReadsTheSessionLayer(t *testing.T) {
	t.Run("session-transport-hc-refuses-the-unbound-job", func(t *testing.T) {
		f, bin := newBgFixture(t)
		delete(f.env, "SOHO_TRANSPORT")
		f.env["HERDR_WORKSPACE_ID"] = "test-workspace"
		conf := filepath.Join(f.root, "state", "test-workspace", "session.conf")
		if err := os.MkdirAll(filepath.Dir(conf), 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(conf, []byte("transport=hc\n"), 0o600); err != nil {
			t.Fatal(err)
		}
		code, out, stderr := f.run(t, "status")
		if code != 2 || out != "" || stderr != fmt.Sprintf(bgRefusal, "status") {
			t.Fatalf("code=%d out=%q stderr=%q", code, out, stderr)
		}
		if calls := hcCalls(t, bin); len(calls) != 0 {
			t.Fatalf("the refusal called hc: %v", calls)
		}
	})
	t.Run("session-transport-hc-lets-bind-run", func(t *testing.T) {
		// The refusal tells the job to run soho bind; bind resolves the same
		// layers, so the advice works with transport=hc only in session.conf.
		f, _ := newBgFixture(t)
		delete(f.env, "SOHO_TRANSPORT")
		f.env["HERDR_WORKSPACE_ID"] = "test-workspace"
		conf := filepath.Join(f.root, "state", "test-workspace", "session.conf")
		if err := os.MkdirAll(filepath.Dir(conf), 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(conf, []byte("transport=hc\n"), 0o600); err != nil {
			t.Fatal(err)
		}
		code, _, stderr := f.run(t, "bind", bgShown)
		if code != 0 || strings.Contains(stderr, "needs transport=hc") {
			t.Fatalf("code=%d stderr=%q", code, stderr)
		}
	})
	t.Run("session-caller-check-off-continues", func(t *testing.T) {
		f, bin := newBgFixture(t)
		// The session file SessionConfPath names for the inherited terminal:
		// the hc session label of the fixture's `hc get` answer.
		conf := filepath.Join(f.root, "state", "s-"+bgInherit, "session.conf")
		if err := os.MkdirAll(filepath.Dir(conf), 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(conf, []byte("caller_check=off\n"), 0o600); err != nil {
			t.Fatal(err)
		}
		code, _, stderr := f.run(t, "status")
		if code != 0 || strings.Contains(stderr, "background job") {
			t.Fatalf("code=%d stderr=%q", code, stderr)
		}
		// The inherited identity is used, and the only hc traffic is the
		// session-layer reads of it.
		onlyInherited(t, bin)
	})
}

func TestLegacyTransportUnchangedByBackgroundGate(t *testing.T) {
	f, bin := newBgFixture(t)
	f.env["SOHO_TRANSPORT"] = "herdr"
	_, _, stderr := f.run(t, "status")
	if strings.Contains(stderr, "background job") {
		t.Fatalf("the hc gate ran under transport=herdr: %q", stderr)
	}
	if calls := hcCalls(t, bin); len(calls) != 0 {
		t.Fatalf("hc was called under transport=herdr: %v", calls)
	}
}

func TestBackgroundJobRefusalQuotesAHostileInheritedID(t *testing.T) {
	f, _ := newBgFixture(t)
	f.env["HC_TERMINAL_ID"] = "t1\nsoho: forged"
	code, _, stderr := f.run(t, "status")
	if code != 2 || strings.Count(stderr, "\n") != 1 || !strings.Contains(stderr, `HC_TERMINAL_ID='t1\nsoho: forged'`) {
		t.Fatalf("code=%d stderr=%q", code, stderr)
	}
}

func TestBindingWakeArmsUnderTheBoundTerminal(t *testing.T) {
	f, bin := newBgFixture(t,
		fakecli.Rule{Argv: []string{"ls", "--json"}, Stdout: `{"terminals":[]}`},
		fakecli.Rule{Argv: []string{"get", "wake-w1", "--json"}, Code: 3})
	rpcLog := writeBindRPCControl(t, f.root)
	bgBind(t, f, bgShown)
	// The roster the wake reads is the bound terminal's session, not the inherited one.
	sd := filepath.Join(f.root, "state", "s-"+bgShown)
	if err := os.MkdirAll(sd, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(sd, "agents.tsv"), []byte("w1\tt9\tclaude\timplementer\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	code, out, stderr := f.run(t, "wait", "w1", "--wake")
	if code == 2 && strings.Contains(stderr, "background job") {
		t.Fatalf("a bound job was refused: %q", stderr)
	}
	raw, err := os.ReadFile(rpcLog)
	if err != nil {
		t.Fatalf("no terminal.run reached hc: code=%d out=%q stderr=%q calls=%v", code, out, stderr, hcCalls(t, bin))
	}
	var params struct {
		Caller string            `json:"caller"`
		Labels map[string]string `json:"labels"`
	}
	if err := json.Unmarshal([]byte(strings.TrimSpace(strings.Split(string(raw), "\n")[0])), &params); err != nil {
		t.Fatal(err)
	}
	if params.Caller != bgShown || params.Labels["soho.session"] != "s-"+bgShown {
		t.Fatalf("wake identity: caller=%q labels=%v (the inherited terminal is %s)", params.Caller, params.Labels, bgInherit)
	}
	assertInheritedOnlyAsSessionRead(t, bin)
}

func TestBackgroundJobDoctorGivesTheBindInstruction(t *testing.T) {
	f, _ := newBgFixture(t)
	_, out, stderr := f.run(t, "doctor")
	if !strings.Contains(out, "warn   bind: this process is a Claude Code background job; HC_TERMINAL_ID='t13ss'") || strings.Contains(stderr, "nothing was changed") {
		t.Fatalf("doctor stdout=%q stderr=%q", out, stderr)
	}
	// With a valid binding the same doctor stays silent about it.
	bgBind(t, f, bgShown)
	_, out, _ = f.run(t, "doctor")
	if strings.Contains(out, "warn   bind:") {
		t.Fatalf("a bound job still got the instruction: %q", out)
	}
}

// bind records under the state root the gate reads: with state_dir in the
// project and a different state_dir in session.conf, the binding bind
// writes is the one status finds.
func TestBindRecordsUnderTheSessionStateRoot(t *testing.T) {
	f, _ := newBgFixture(t)
	delete(f.env, "SOHO_DIR")
	agents := filepath.Join(f.root, ".agents")
	if err := os.MkdirAll(agents, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(agents, "soho.conf"), []byte("state_dir=base\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	conf := filepath.Join(f.root, "base", "s-"+bgInherit, "session.conf")
	if err := os.MkdirAll(filepath.Dir(conf), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(conf, []byte("state_dir=redirected\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if code, out, stderr := f.run(t, "bind", bgShown); code != 0 {
		t.Fatalf("bind: code=%d out=%q stderr=%q", code, out, stderr)
	}
	if code, out, stderr := f.run(t, "status"); code != 0 || strings.Contains(stderr, "background job") {
		t.Fatalf("the binding bind recorded was not found: code=%d out=%q stderr=%q", code, out, stderr)
	}
}
