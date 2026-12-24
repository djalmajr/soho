package cli

import (
	"bytes"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	"github.com/djalmajr/soho/internal/core"
	"github.com/djalmajr/soho/internal/platform"
	"github.com/djalmajr/soho/internal/setuptext"
	"github.com/djalmajr/soho/internal/testutil"
	"github.com/djalmajr/soho/internal/testutil/fakecli"
)

const hcRefusalLine = "does not support transport=hc yet; set transport=herdr or see DJA-604"

// treePaths lists every path under root, relative to it ("" for root
// itself).
func treePaths(t *testing.T, root string) []string {
	t.Helper()
	var paths []string
	err := filepath.WalkDir(root, func(path string, _ fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		rel, _ := filepath.Rel(root, path)
		paths = append(paths, rel)
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	return paths
}

// hcRefusedCommands is every known command the hc entry guard refuses; stats left it in SOH-784 (it reads only the state dir's files, the session state under .soho/hc-<id> included, never the transport).
var hcRefusedCommands = []string{
	"find", "resume",
	"clean",
	"regrid", "feedback", "tab-label",
	"layout-plan",
	"metrics",
	"job", "plugin",
}

// hcGuardFixture is one temp project root with an empty bin dir on PATH
// (no hc, no herdr: a refused command must not launch anything) and the
// hc-mode environment.
type hcGuardFixture struct {
	root string
	env  platform.Env
}

func newHcGuardFixture(t *testing.T) hcGuardFixture {
	t.Helper()
	root := t.TempDir()
	bin := filepath.Join(root, "bin")
	if err := os.MkdirAll(bin, 0o700); err != nil {
		t.Fatal(err)
	}
	t.Chdir(root)
	env := platform.Env{
		"HOME":           root,
		"USERPROFILE":    root,
		"SOHO_DIR":       filepath.Join(root, "state"),
		"TMPDIR":         root,
		"PATH":           bin,
		"SOHO_TRANSPORT": "hc",
		"GORACE":         fakecli.RaceOptions([]string{"GORACE=" + testutil.HostRaceOptions()}),
	}
	return hcGuardFixture{root: root, env: env}
}

// run swaps the platform writers around one Run call and returns the exit
// code plus the captured stdout and stderr.
func (f hcGuardFixture) run(t *testing.T, args ...string) (int, string, string) {
	t.Helper()
	oldOut, oldErr := platform.Stdout, platform.Stderr
	var out, errOut bytes.Buffer
	platform.Stdout, platform.Stderr = &out, &errOut
	code := Run(append([]string{}, args...), f.env.Clone())
	platform.Stdout, platform.Stderr = oldOut, oldErr
	return code, out.String(), errOut.String()
}

// TestHcGuardRefusesEveryOtherCommand is the entry-guard table under
// SOHO_TRANSPORT=hc (DJA-604 stage 2b): every command outside the allowed
// set dies with exit 2 and the one exact line, before any read or write of
// its own (the fixture tree is unchanged and the empty PATH holds no
// binary to launch); every command in the allowed set gets past the guard
// (it runs its own path and dies, if at all, with its own message).
func TestHcGuardRefusesEveryOtherCommand(t *testing.T) {
	f := newHcGuardFixture(t)
	// Warm the process-level skill bundle cache once, before the table:
	// the first config load in this process writes $HOME/.cache/soho
	// (the bundled skill snapshot), which is a process-level artifact, not
	// a command effect. The per-command tree snapshot then measures the
	// command itself.
	f.run(t, "config")
	// The full allowed set: the read side (status, wait) plus spawn,
	// dispatch, release and collaborate, which run through hc (DJA-604
	// 2b-2b / 2b-3a / 2b-4 and the DJA-604 follow-up), the housekeeping
	// commands (copies, gc, procs, friction, roster, collect), the explicitly
	// allowed commands (doctor, config, explain, capabilities), the usage and
	// version invocations, and the commands that never touch the transport
	// (kinds, models, model, roles, role, lint, install, env), and hook,
	// which is advisory and must never block the host assistant. DJA-611
	// also admits private-record init/title and caller-free inventory;
	// their positive/refusal behavior is covered by their command tests.
	allowed := map[string]bool{
		"": true, "help": true, "-h": true, "--help": true,
		"status": true, "wait": true, "spawn": true, "dispatch": true, "run": true, "compact": true, "release": true, "collaborate": true, "send": true,
		"doctor": true, "config": true, "explain": true, "capabilities": true,
		"init": true, "title": true, "inventory": true,
		"mutation-copy": true, "review-snapshot": true, "session": true,
		"copies": true, "gc": true, "procs": true, "friction": true, "roster": true, "collect": true,
		"kinds": true, "models": true, "model": true, "roles": true, "role": true,
		"lint": true, "install": true, "env": true, "hook": true, "setup": true,
		// stats reads only the state dir's files under hc (SOH-784); the
		// fixture has no hc terminal, so it dies on its own session
		// resolution, never at the guard.
		"stats": true,
		// promote gets past the entry guard only to answer its own
		// retirement refusal before any gate (promote_retired_test.go).
		"promote": true,
	}
	for _, command := range hcRefusedCommands {
		command := command
		t.Run("refused "+command, func(t *testing.T) {
			before := treePaths(t, f.root)
			code, out, errOut := f.run(t, command)
			if code != 2 {
				t.Fatalf("exit = %d, want 2 (out=%q stderr=%q)", code, out, errOut)
			}
			want := "soho: " + command + " " + hcRefusalLine + "\n"
			if errOut != want {
				t.Fatalf("stderr = %q, want exactly %q", errOut, want)
			}
			if out != "" {
				t.Fatalf("stdout = %q, want nothing before the refusal", out)
			}
			after := treePaths(t, f.root)
			if !reflect.DeepEqual(before, after) {
				t.Fatalf("the refusal touched the tree: before %#v after %#v", before, after)
			}
		})
	}
	t.Run("unknown command keeps its own diagnostic", func(t *testing.T) {
		code, out, errOut := f.run(t, "frobnicate")
		if code != 2 || out != "" {
			t.Fatalf("exit = %d out = %q, want exit 2 and no output", code, out)
		}
		if want := "soho: unknown command 'frobnicate'\n"; errOut != want {
			t.Fatalf("stderr = %q, want exactly %q", errOut, want)
		}
	})
	for command := range allowed {
		command := command
		t.Run("allowed "+command, func(t *testing.T) {
			code, out, errOut := f.run(t, command)
			if strings.Contains(errOut, hcRefusalLine) {
				t.Fatalf("exit = %d stderr = %q, the guard refused an allowed command", code, errOut)
			}
			switch command {
			case "", "help", "-h", "--help":
				if code != 0 || out == "" {
					t.Fatalf("exit = %d out = %q, want the usage", code, out)
				}
			case "env", "config", "roles", "kinds":
				if code != 0 {
					t.Fatalf("exit = %d stderr = %q, want the command's own result", code, errOut)
				}
			}
		})
	}
}

// TestHcGuardRefusesFromFileMode pins the guard reading the resolved mode:
// with the project file selecting transport=hc and no SOHO_TRANSPORT in
// the environment, every refused command is refused by the guard with the
// exact line, the ones that load no configuration of their own included.
func TestHcGuardRefusesFromFileMode(t *testing.T) {
	root := t.TempDir()
	bin := filepath.Join(root, "bin")
	if err := os.MkdirAll(filepath.Join(root, ".agents"), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(bin, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(root, ".agents", "soho.conf"), []byte("transport=hc\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	t.Chdir(root)
	f := hcGuardFixture{root: root, env: platform.Env{
		"HOME":        root,
		"USERPROFILE": root,
		"SOHO_DIR":    filepath.Join(root, "state"),
		"TMPDIR":      root,
		"PATH":        bin,
	}}
	for _, command := range hcRefusedCommands {
		command := command
		t.Run(command, func(t *testing.T) {
			code, out, errOut := f.run(t, command)
			if code != 2 {
				t.Fatalf("exit = %d, want 2 (out=%q stderr=%q)", code, out, errOut)
			}
			if want := "soho: " + command + " " + hcRefusalLine + "\n"; errOut != want {
				t.Fatalf("stderr = %q, want %q", errOut, want)
			}
		})
	}
}

// TestTransportModeForPropagatesToTheCommandEnv pins the mode propagation
// (DJA-604 stage 2b): a project .agents/soho.conf holding transport=hc
// leaves SOHO_TRANSPORT=hc on the env the command and its helpers receive,
// and the default leaves herdr.
func TestTransportModeForPropagatesToTheCommandEnv(t *testing.T) {
	t.Run("project file hc", func(t *testing.T) {
		root := t.TempDir()
		if err := os.MkdirAll(filepath.Join(root, ".agents"), 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(root, ".agents", "soho.conf"), []byte("transport=hc\n"), 0o600); err != nil {
			t.Fatal(err)
		}
		t.Chdir(root)
		base := platform.Env{"HOME": root, "USERPROFILE": root, "SOHO_DIR": filepath.Join(root, "state")}
		ctx := core.LoadConfigFor(base, root, core.UserSelection{})
		decision := base.Clone()
		if mode := transportModeFor(&ctx, base, decision, root); mode != "hc" {
			t.Fatalf("mode = %q, want hc", mode)
		}
		if base["SOHO_TRANSPORT"] != "hc" || decision["SOHO_TRANSPORT"] != "hc" {
			t.Fatalf("envs carry SOHO_TRANSPORT=%q / %q, want hc on both", base["SOHO_TRANSPORT"], decision["SOHO_TRANSPORT"])
		}
	})
	t.Run("default herdr", func(t *testing.T) {
		root := t.TempDir()
		t.Chdir(root)
		base := platform.Env{"HOME": root, "USERPROFILE": root, "SOHO_DIR": filepath.Join(root, "state")}
		ctx := core.LoadConfigFor(base, root, core.UserSelection{})
		decision := base.Clone()
		if mode := transportModeFor(&ctx, base, decision, root); mode != "herdr" {
			t.Fatalf("mode = %q, want herdr", mode)
		}
		if base["SOHO_TRANSPORT"] != "herdr" || decision["SOHO_TRANSPORT"] != "herdr" {
			t.Fatalf("envs carry SOHO_TRANSPORT=%q / %q, want herdr on both", base["SOHO_TRANSPORT"], decision["SOHO_TRANSPORT"])
		}
	})
}

// TestStatusReadsThroughHc is the read-only status under transport=hc
// (DJA-604 stage 2b): the project file selects hc (no SOHO_TRANSPORT in
// the environment), the roster's worker pane is an hc address, and the
// fake hc serves the states. The session comes from the fake's
// soho.session label (the state dir and the ls label filter both use it),
// and the worker's idle state is read through hc.
func TestStatusReadsThroughHc(t *testing.T) {
	t.Setenv("GORACE", "halt_on_error=1 atexit_sleep_ms=230")
	root := t.TempDir()
	bin := filepath.Join(root, "bin")
	state := filepath.Join(root, "state")
	for _, dir := range []string{bin, filepath.Join(root, ".agents"), filepath.Join(state, "sX", "wait")} {
		if err := os.MkdirAll(dir, 0o700); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.WriteFile(filepath.Join(root, ".agents", "soho.conf"), []byte("transport=hc\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	roster := "# name\tpane\tkind\trole\tfamily\tcreated_pane\tcwd\tstarted\tmodel\tapprovals\troles\tlane\n" +
		"worker\tworker\tclaude\timplementer\tanthropic\t\t\t\tmodel-x\t\t\t\n"
	if err := os.WriteFile(filepath.Join(state, "sX", "agents.tsv"), []byte(roster), 0o600); err != nil {
		t.Fatal(err)
	}
	caller := `{"address":"t1","state":"live","labels":{"soho.session":"sX"},"status":{"state":"idle","turn":1}}`
	worker := `{"address":"worker","state":"live","status":{"state":"idle","turn":4}}`
	rosterList := `{"terminals":[{"address":"worker","name":"worker","state":"live","status":{"state":"idle","turn":4}}]}`
	if _, err := fakecli.InstallWithOptions(t, bin, "hc", []fakecli.Rule{
		{Argv: []string{"get", "t1", "--json"}, Stdout: caller},
		{Argv: []string{"get", "worker", "--json"}, Stdout: worker},
		{Argv: []string{"ls", "--label", "soho.session=sX", "--json"}, Stdout: rosterList},
	}, fakecli.InstallOptions{CaptureEnv: []string{"GORACE"}}); err != nil {
		t.Fatal(err)
	}
	t.Chdir(root)
	env := platform.Env{
		"HOME":                root,
		"USERPROFILE":         root,
		"SOHO_DIR":            state,
		"TMPDIR":              root,
		"PATH":                bin,
		"HC_TERMINAL_ID":      "t1",
		"SOHO_FAKECLI_CONFIG": bin,
		"GORACE":              fakecli.RaceOptions([]string{"GORACE=" + testutil.HostRaceOptions()}),
	}
	oldOut, oldErr := platform.Stdout, platform.Stderr
	var out, errOut bytes.Buffer
	platform.Stdout, platform.Stderr = &out, &errOut
	code := Run([]string{"status", "worker"}, env)
	platform.Stdout, platform.Stderr = oldOut, oldErr
	// Idle with no report yet is the roster agent's mapped state (the
	// herdr parity rendering): the row proves the command got past the
	// guard and read the worker through hc.
	if code != 0 || out.String() != "worker\tno-report-yet\t\t-\t-\n" {
		t.Fatalf("exit = %d out = %q stderr = %q, want the idle worker's mapped row", code, out.String(), errOut.String())
	}
	calls, err := fakecli.ReadCalls(filepath.Join(bin, "hc.calls.jsonl"))
	if err != nil {
		t.Fatal(err)
	}
	// The status reader's screen probes read the worker at its own line
	// counts (recent-screen semantics), so the read argv is pattern-allowed.
	allowedArgv := map[string]bool{
		`["get" "t1" "--json"]`:                       true,
		`["get" "worker" "--json"]`:                   true,
		`["ls" "--label" "soho.session=sX" "--json"]`: true,
	}
	seen := map[string]bool{}
	for _, c := range calls {
		if got := c.Env["GORACE"]; got != "halt_on_error=1 atexit_sleep_ms=0" {
			t.Fatalf("hc %v received GORACE=%q", c.Argv, got)
		}
		argv := fmt.Sprintf("%q", c.Argv)
		if isWorkerRead(c.Argv) {
			seen[argv] = true
			continue
		}
		if !allowedArgv[argv] {
			t.Fatalf("unexpected hc call %s (the status must read only through the session, the roster and the worker)", argv)
		}
		seen[argv] = true
	}
	for _, want := range []string{
		`["get" "t1" "--json"]`,
		`["get" "worker" "--json"]`,
		`["ls" "--label" "soho.session=sX" "--json"]`,
	} {
		if !seen[want] {
			t.Fatalf("hc calls %#v lack %s: the status did not read through hc (or the session label was not used)", seen, want)
		}
	}
}

// isWorkerRead reports whether argv is a read of the worker's screen at
// some line count: ["read" "worker" "--lines" N "--json"].
func isWorkerRead(argv []string) bool {
	if len(argv) != 5 || argv[0] != "read" || argv[1] != "worker" || argv[2] != "--lines" || argv[4] != "--json" {
		return false
	}
	if argv[3] == "" {
		return false
	}
	for _, r := range argv[3] {
		if r < '0' || r > '9' {
			return false
		}
	}
	return true
}

// Setup may read the caller's session while loading configuration, but must
// never send a legacy plugin operation or copy Core metadata into the project.
func TestSetupUsesResolvedHcSessionConfig(t *testing.T) {
	for _, mode := range []string{"file", "environment", "missing-caller", "failed-core"} {
		t.Run(mode, func(t *testing.T) {
			f := newHcGuardFixture(t)
			f.env["XDG_CONFIG_HOME"] = filepath.Join(f.root, "config")
			f.env["HC_TERMINAL_ID"] = "t1"
			f.env["SOHO_FAKECLI_CONFIG"] = f.env.Get("PATH")
			if mode != "environment" {
				delete(f.env, "SOHO_TRANSPORT")
			}
			if mode == "missing-caller" {
				delete(f.env, "HC_TERMINAL_ID")
			}
			for rel, data := range map[string]string{
				".agents/soho.conf":     "transport=hc\n",
				"state/sX/session.conf": "setup_target=local\n",
			} {
				path := filepath.Join(f.root, rel)
				if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
					t.Fatal(err)
				}
				if err := os.WriteFile(path, []byte(data), 0o600); err != nil {
					t.Fatal(err)
				}
			}
			rule := fakecli.Rule{Argv: []string{"get", "t1", "--json"}, Stdout: `{"address":"t1","state":"live","labels":{"soho.session":"sX"}}`}
			if mode == "failed-core" {
				rule.Code = 3
				rule.Stdout = ""
			}
			if _, err := fakecli.Install(t, f.env.Get("PATH"), "hc", []fakecli.Rule{rule}); err != nil {
				t.Fatal(err)
			}
			code, out, errOut := f.run(t, "setup")
			if code != 0 {
				t.Fatalf("exit=%d stdout=%q stderr=%q", code, out, errOut)
			}
			local := mode == "file" || mode == "environment"
			want, absent := "AGENTS.md", "CLAUDE.local.md"
			if local {
				want, absent = absent, want
			}
			data, err := os.ReadFile(filepath.Join(f.root, want))
			if err != nil || string(data) != setuptext.SetupBlock() {
				t.Fatalf("%s: err=%v content=%q (mode=%s)", want, err, data, mode)
			}
			if _, err := os.Stat(filepath.Join(f.root, absent)); !os.IsNotExist(err) {
				t.Fatalf("unexpected %s: %v", absent, err)
			}
			settings := ".claude/settings.json"
			if local {
				settings = ".claude/settings.local.json"
			}
			if _, err := os.Stat(filepath.Join(f.root, settings)); err != nil {
				t.Fatalf("%s: %v", settings, err)
			}
			data, err = os.ReadFile(filepath.Join(f.root, "state/sX/session.conf"))
			if err != nil || string(data) != "setup_target=local\n" {
				t.Fatalf("session changed: %q %v", data, err)
			}
		})
	}
}

func TestSetupOnHc(t *testing.T) {
	for _, mode := range []string{"", "--dry-run", "--local", "--plan", "--detect", "--probe"} {
		t.Run(mode, func(t *testing.T) {
			f := newHcGuardFixture(t)
			bin := f.env.Get("PATH")
			f.env["XDG_CONFIG_HOME"] = filepath.Join(f.root, "config")
			f.env["HC_TERMINAL_ID"] = "t1"
			f.env["SOHO_FAKECLI_CONFIG"] = bin
			const poison = "CORE_METADATA_MUST_NOT_BE_WRITTEN"
			if _, err := fakecli.Install(t, bin, "hc", []fakecli.Rule{{
				Argv:   []string{"get", "t1", "--json"},
				Stdout: `{"address":"t1","state":"live","labels":{"soho.session":"sX","untrusted":"` + poison + `"},"name":"` + poison + `"}`,
			}}); err != nil {
				t.Fatal(err)
			}
			if _, err := fakecli.Install(t, bin, "herdr", []fakecli.Rule{{AnyArgs: true, Code: 99}}); err != nil {
				t.Fatal(err)
			}
			// Warm only the bundled skill cache, before measuring command effects.
			f.run(t, "config")
			pathsBefore := treePaths(t, f.root)
			before := map[string]string{}
			for _, rel := range treePaths(t, f.root) {
				if data, err := os.ReadFile(filepath.Join(f.root, rel)); err == nil {
					before[rel] = string(data)
				}
			}
			args := []string{"setup"}
			if mode != "" {
				args = append(args, mode)
			}
			code, out, errOut := f.run(t, args...)
			if code != 0 {
				t.Fatalf("exit=%d stdout=%q stderr=%q", code, out, errOut)
			}
			wantSkip := 1
			if mode == "--detect" || mode == "--probe" {
				wantSkip = 0 // These paths never enter plugin migration.
			}
			if got := strings.Count(errOut, "the Herdr TUI plugin step is skipped on the native transport\n"); got != wantSkip {
				t.Fatalf("skip lines=%d want=%d stderr=%q", got, wantSkip, errOut)
			}
			calls, err := fakecli.ReadCalls(filepath.Join(bin, "hc.calls.jsonl"))
			if err != nil || len(calls) == 0 {
				t.Fatalf("Core session calls=%v err=%v", calls, err)
			}
			accountQuestions := 0
			for _, call := range calls {
				// --probe asks Core once which codex account a worker inherits (SOH-997).
				if mode == "--probe" && len(call.Argv) == 6 && reflect.DeepEqual(call.Argv[:5], []string{"exec", "--timeout", "5", "sh", "-c"}) &&
					strings.HasPrefix(call.Argv[5], "printf 'soho-account-1\\0'; if test -n \"${CODEX_HOME+x}\"") {
					accountQuestions++
					continue
				}
				if !reflect.DeepEqual(call.Argv, []string{"get", "t1", "--json"}) {
					t.Fatalf("unexpected Core call: %q", call.Argv)
				}
			}
			if accountQuestions > 1 {
				t.Fatalf("setup asked Core %d times for the account, want one at most", accountQuestions)
			}
			legacyCalls, err := fakecli.ReadCalls(filepath.Join(bin, "herdr.calls.jsonl"))
			if err != nil && !os.IsNotExist(err) || len(legacyCalls) != 0 {
				t.Fatalf("legacy calls=%v err=%v", legacyCalls, err)
			}
			readOnly := mode != "" && mode != "--local"
			if readOnly && !reflect.DeepEqual(pathsBefore, treePaths(t, f.root)) {
				t.Fatal("read-only setup changed the fixture's paths")
			}
			for _, rel := range treePaths(t, f.root) {
				data, err := os.ReadFile(filepath.Join(f.root, rel))
				if err != nil || strings.HasPrefix(rel, "bin"+string(filepath.Separator)) {
					continue
				}
				if strings.Contains(string(data), poison) {
					t.Fatalf("Core metadata written into %s", rel)
				}
				if readOnly && before[rel] != string(data) {
					t.Fatalf("read-only setup changed %s", rel)
				}
				delete(before, rel)
			}
			if readOnly {
				for rel := range before {
					if !strings.HasPrefix(rel, "bin"+string(filepath.Separator)) {
						t.Fatalf("read-only setup removed %s", rel)
					}
				}
			} else if mode == "--local" {
				for rel, want := range map[string]string{
					"CLAUDE.local.md":                setuptext.SetupBlock(),
					".claude/settings.local.json":    "UserPromptSubmit",
					".codex/hooks.json":              "SessionStart",
					".pi/extensions/soho-inbound.ts": "",
				} {
					data, err := os.ReadFile(filepath.Join(f.root, rel))
					if err != nil || !strings.Contains(string(data), want) {
						t.Fatalf("%s missing content %q: err=%v", rel, want, err)
					}
				}
			} else {
				data, err := os.ReadFile(filepath.Join(f.root, "AGENTS.md"))
				if err != nil || string(data) != setuptext.SetupBlock() {
					t.Fatalf("canonical block: err=%v content=%q", err, data)
				}
			}
		})
	}
}
