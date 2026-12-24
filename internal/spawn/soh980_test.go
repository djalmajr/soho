package spawn

import (
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"

	"github.com/djalmajr/soho/internal/core"
	"github.com/djalmajr/soho/internal/hc"
	backend "github.com/djalmajr/soho/internal/hcbackend"
	"github.com/djalmajr/soho/internal/platform"
	"github.com/djalmajr/soho/internal/testutil/fakecli"
)

// SOH-980: on native Core the trust entry goes to the file the claude worker
// reads, which only what the launch sends can move. Every directory lives under
// the test's own temporary tree.

const soh980LoginShellNote = "; login_shell=on: a shell profile that sets CLAUDE_CONFIG_DIR makes the worker read another file"

// soh980WorkerTrustFile resolves the file as claude does, from the environment
// the fake hc received in the launch: the variable, else $HOME. The Core gives
// the worker the fixture's HOME.
func soh980WorkerTrustFile(f *hcClaudeTrustFixture, params map[string]any) string {
	sent, _ := params["env"].(map[string]any)
	dir, _ := sent["CLAUDE_CONFIG_DIR"].(string)
	if dir == "" {
		dir = f.homeDir
	}
	return filepath.Join(dir, ".claude.json")
}

// soh980AssertOnlyTarget asserts the entry is in target and no other fixture
// file changed by one byte.
func soh980AssertOnlyTarget(t *testing.T, f *hcClaudeTrustFixture, target string) {
	t.Helper()
	assertClaudeTrustFileSeeded(t, target, f.root)
	for _, path := range []string{f.homeFile, f.workerFile, f.flagFile, f.callerFile} {
		if path != target {
			assertClaudeTrustFileUnchanged(t, path)
		}
	}
}

// soh980AssertLine asserts the whole success line, so a suffix or another file
// name fails.
func soh980AssertLine(t *testing.T, stderr, root, file, note string) {
	t.Helper()
	want := "spawn: trust_cwd: trusted " + root + " in " + file + " for 'reviewer'" + note + "\n"
	if strings.Count(stderr, want) != 1 || strings.Count(stderr, "trust_cwd:") != 1 {
		t.Fatalf("stderr=%q want one line=%q", stderr, want)
	}
}

func soh980Entry(value, original string) core.ConfigEntry {
	return core.ConfigEntry{Value: value, Source: "project", Original: original}
}

func TestSoh980TrustFileFollowsTheLaunchEnvironment(t *testing.T) {
	workerEnv := func(f *hcClaudeTrustFixture) {
		f.ctx.Entries["worker_env_CLAUDE_CONFIG_DIR"] = soh980Entry(f.workerDir, "worker.env.CLAUDE_CONFIG_DIR")
	}
	callerVar := func(f *hcClaudeTrustFixture) { f.env["CLAUDE_CONFIG_DIR"] = f.callerDir }
	laneConfig := func(f *hcClaudeTrustFixture) {
		f.env["SOHO_LANES"] = "on"
		f.env["SOHO_LANE_REVIEW_ROLES"] = "reviewer"
		f.env["SOHO_LANE_REVIEW_KIND"] = "claude"
		f.env["SOHO_LANE_REVIEW_PANES"] = "2"
		f.env["SOHO_LANE_REVIEW_CONFIG_DIR"] = f.workerDir
	}
	home := func(f *hcClaudeTrustFixture) string { return f.homeFile }
	worker := func(f *hcClaudeTrustFixture) string { return f.workerFile }
	flag := func(f *hcClaudeTrustFixture) string { return f.flagFile }
	for _, tc := range []struct {
		name  string
		setup []func(*hcClaudeTrustFixture)
		args  func(*hcClaudeTrustFixture) []string
		want  func(*hcClaudeTrustFixture) string
	}{
		{name: "E1 caller variable absolute", setup: []func(*hcClaudeTrustFixture){callerVar}, want: home},
		{name: "E1 caller variable relative", setup: []func(*hcClaudeTrustFixture){func(f *hcClaudeTrustFixture) { f.env["CLAUDE_CONFIG_DIR"] = "caller-relative" }}, want: home},
		{name: "E2 config_dir flag", setup: []func(*hcClaudeTrustFixture){callerVar}, args: func(f *hcClaudeTrustFixture) []string { return []string{"--config-dir", f.flagDir} }, want: flag},
		{name: "E2 config_dir of the role", setup: []func(*hcClaudeTrustFixture){callerVar, func(f *hcClaudeTrustFixture) {
			f.ctx.Entries["role_reviewer_config_dir"] = soh980Entry(f.workerDir, "role.reviewer.config_dir")
		}}, want: worker},
		{name: "E2 config_dir of the lane", setup: []func(*hcClaudeTrustFixture){callerVar, laneConfig}, want: worker},
		{name: "E2 caller variable equals the lane config_dir", setup: []func(*hcClaudeTrustFixture){laneConfig, func(f *hcClaudeTrustFixture) { f.env["CLAUDE_CONFIG_DIR"] = f.workerDir }}, want: worker},
		{name: "E3 caller variable absent", want: home},
		{name: "E3 caller variable empty", setup: []func(*hcClaudeTrustFixture){func(f *hcClaudeTrustFixture) { f.env["CLAUDE_CONFIG_DIR"] = "" }}, want: home},
		{name: "worker.env", setup: []func(*hcClaudeTrustFixture){callerVar, workerEnv}, want: worker},
		{name: "config_dir wins over worker.env", setup: []func(*hcClaudeTrustFixture){callerVar, workerEnv}, args: func(f *hcClaudeTrustFixture) []string { return []string{"--config-dir", f.flagDir} }, want: flag},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := newHcClaudeTrustFixture(t)
			for _, setup := range tc.setup {
				setup(f)
			}
			var args []string
			if tc.args != nil {
				args = tc.args(f)
			}
			_, stderr, params := f.run(t, args...)
			want := tc.want(f)
			if got := soh980WorkerTrustFile(f, params); got != want {
				t.Fatalf("the worker reads %s, want %s (env=%v)", got, want, params["env"])
			}
			soh980AssertOnlyTarget(t, f, want)
			soh980AssertLine(t, stderr, f.root, want, "")
		})
	}
}

// A relative value reaches the worker as it is, so claude resolves it from the
// worker's cwd, not from the directory soho runs in.
func TestSoh980RelativeSentValueResolvesFromTheWorkerCwd(t *testing.T) {
	f := newHcClaudeTrustFixture(t)
	dir := filepath.Join(f.cwd, "relative-config")
	if err := os.Mkdir(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	file := filepath.Join(dir, ".claude.json")
	if err := os.WriteFile(file, []byte(`{}`), 0o600); err != nil {
		t.Fatal(err)
	}
	f.ctx.Entries["worker_env_CLAUDE_CONFIG_DIR"] = soh980Entry("relative-config", "worker.env.CLAUDE_CONFIG_DIR")
	_, stderr, params := f.run(t)
	if sent, _ := params["env"].(map[string]any); sent["CLAUDE_CONFIG_DIR"] != "relative-config" {
		t.Fatalf("env=%v, want the relative value as sent", params["env"])
	}
	soh980AssertOnlyTarget(t, f, file)
	soh980AssertLine(t, stderr, f.root, file, "")
}

// --env-drop removes the exact name at the worker's final exec; another letter
// case is another variable there and leaves CLAUDE_CONFIG_DIR in the worker.
func TestSoh980EnvDrop(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("--env-drop needs macOS or Linux")
	}
	for _, tc := range []struct {
		name, dropped string
		want          func(*hcClaudeTrustFixture) string
	}{
		{"exact name", "CLAUDE_CONFIG_DIR", func(f *hcClaudeTrustFixture) string { return f.homeFile }},
		{"another letter case", "claude_config_dir", func(f *hcClaudeTrustFixture) string { return f.workerFile }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := newHcClaudeTrustFixture(t)
			f.env["CLAUDE_CONFIG_DIR"] = f.callerDir
			f.ctx.Entries["worker_env_CLAUDE_CONFIG_DIR"] = soh980Entry(f.workerDir, "worker.env.CLAUDE_CONFIG_DIR")
			_, stderr, _ := f.run(t, "--fresh", "--env-drop", tc.dropped)
			soh980AssertOnlyTarget(t, f, tc.want(f))
			soh980AssertLine(t, stderr, f.root, tc.want(f), "")
		})
	}
}

// spawn admits --env-from only for pi and fx, so a claude launch carries no
// snapshot today. The command refuses before any trust write, and the
// production seed function follows the snapshot when a launch does carry it,
// above worker.env.
func TestSoh980EnvFrom(t *testing.T) {
	t.Run("the command refuses a claude worker and writes nothing", func(t *testing.T) {
		f := newHcClaudeTrustFixture(t)
		f.env["CLAUDE_CONFIG_DIR"] = f.callerDir
		exit, _, stderr, _ := spawnHcExitWithConn(t, f.bin, []string{"reviewer", "--fresh", "--env-from", "CLAUDE_CONFIG_DIR"}, f.ctx, f.env, f.cwd, nil)
		if exit == nil || exit.Code != 2 || exit.Msg != "spawn: --env-from is not supported for kind 'claude' (supported: pi, fx)" {
			t.Fatalf("exit=%+v stderr=%q", exit, stderr.String())
		}
		for _, path := range []string{f.homeFile, f.callerFile, f.workerFile, f.flagFile} {
			assertClaudeTrustFileUnchanged(t, path)
		}
	})
	t.Run("the snapshot moves the file", func(t *testing.T) {
		f := newHcClaudeTrustFixture(t)
		f.env["CLAUDE_CONFIG_DIR"] = f.callerDir
		stderr := soh980Seed(t, f, spawnOptions{name: "reviewer", cwd: f.cwd, loginShell: "/bin/sh",
			workerEnv:   map[string]string{"CLAUDE_CONFIG_DIR": f.workerDir},
			envSnapshot: map[string]string{"CLAUDE_CONFIG_DIR": f.callerDir},
		})
		soh980AssertOnlyTarget(t, f, f.callerFile)
		soh980AssertLine(t, stderr, f.root, f.callerFile, soh980LoginShellNote)
	})
}

// soh980Seed runs the production seed function and returns what it printed.
func soh980Seed(t *testing.T, f *hcClaudeTrustFixture, o spawnOptions) string {
	t.Helper()
	oldErr := platform.Stderr
	var errOut strings.Builder
	platform.Stderr = &errOut
	defer func() { platform.Stderr = oldErr }()
	seedClaudeTrustCwd(o, f.env)
	return errOut.String()
}

// No claude launch profile carries an environment today, so the profile layer
// is exercised on the production seed function itself, above the other two.
func TestSoh980LaunchProfileOverride(t *testing.T) {
	f := newHcClaudeTrustFixture(t)
	f.env["CLAUDE_CONFIG_DIR"] = f.callerDir
	o := spawnOptions{name: "reviewer", cwd: f.cwd,
		workerEnv:   map[string]string{"CLAUDE_CONFIG_DIR": f.workerDir},
		envSnapshot: map[string]string{"CLAUDE_CONFIG_DIR": f.callerDir},
	}
	o.launchProfile.EnvOverrides = map[string]string{"CLAUDE_CONFIG_DIR": f.flagDir}
	stderr := soh980Seed(t, f, o)
	soh980AssertOnlyTarget(t, f, f.flagFile)
	soh980AssertLine(t, stderr, f.root, f.flagFile, "")
}

func TestSoh980LegacyTransportKeepsTheCallerVariable(t *testing.T) {
	c := newClaudeTrustSpawnFixture(t, true)
	c.f.env["SOHO_LOGIN_SHELL"] = "on"
	c.f.env["SHELL"] = "/bin/sh"
	homeFile := filepath.Join(c.f.env["HOME"], ".claude.json")
	if err := os.WriteFile(homeFile, []byte(`{}`), 0o600); err != nil {
		t.Fatal(err)
	}
	code, _, stderr, _ := c.run(t, "claude")
	if code != 0 {
		t.Fatalf("exit=%d stderr=%q", code, stderr)
	}
	assertClaudeTrustFileSeeded(t, c.configFile, c.root)
	assertClaudeTrustFileUnchanged(t, homeFile)
	if want := claudeTrustLine(c.root, c.configFile, "soh886-impl"); strings.Count(stderr, want) != 1 {
		t.Fatalf("stderr=%q want line=%q", stderr, want)
	}
}

func TestSoh980LoginShellNote(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("login_shell=on is refused on Windows")
	}
	workerEnv := func(f *hcClaudeTrustFixture) {
		f.ctx.Entries["worker_env_CLAUDE_CONFIG_DIR"] = soh980Entry(f.workerDir, "worker.env.CLAUDE_CONFIG_DIR")
	}
	home := func(f *hcClaudeTrustFixture) string { return f.homeFile }
	for _, tc := range []struct {
		name  string
		login string
		setup func(*hcClaudeTrustFixture)
		args  func(*hcClaudeTrustFixture) []string
		want  func(*hcClaudeTrustFixture) string
		note  string
	}{
		{name: "nothing sent", login: "on", want: home, note: soh980LoginShellNote},
		{name: "off and nothing sent", login: "off", want: home},
		// The profile runs after the launch environment, so it can also replace
		// a directory soho sent.
		{name: "config_dir sent", login: "on", args: func(f *hcClaudeTrustFixture) []string { return []string{"--config-dir", f.flagDir} }, want: func(f *hcClaudeTrustFixture) string { return f.flagFile }, note: soh980LoginShellNote},
		{name: "worker.env sent", login: "on", setup: workerEnv, want: func(f *hcClaudeTrustFixture) string { return f.workerFile }, note: soh980LoginShellNote},
		{name: "off and config_dir sent", login: "off", args: func(f *hcClaudeTrustFixture) []string { return []string{"--config-dir", f.flagDir} }, want: func(f *hcClaudeTrustFixture) string { return f.flagFile }},
		// The drop runs after the profile, so a profile cannot move the file.
		{name: "dropped after the profile", login: "on", args: func(*hcClaudeTrustFixture) []string { return []string{"--fresh", "--env-drop", "CLAUDE_CONFIG_DIR"} }, want: home},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := newHcClaudeTrustFixture(t)
			f.env["CLAUDE_CONFIG_DIR"] = f.callerDir
			f.env["SOHO_LOGIN_SHELL"] = tc.login
			f.env["SHELL"] = "/bin/sh"
			if tc.setup != nil {
				tc.setup(f)
			}
			var args []string
			if tc.args != nil {
				args = tc.args(f)
			}
			_, stderr, _ := f.run(t, args...)
			soh980AssertOnlyTarget(t, f, tc.want(f))
			soh980AssertLine(t, stderr, f.root, tc.want(f), tc.note)
		})
	}
}

// reopen runs the same preparation as spawn with the recorded name.
func TestSoh980ReopenWritesTheWorkerFile(t *testing.T) {
	f := newHcClaudeTrustFixture(t)
	f.env["CLAUDE_CONFIG_DIR"] = f.callerDir
	rules := append(hcFixtureRules(), coreAccountRule("CLAUDE_CONFIG_DIR"), fakecli.Rule{Argv: []string{"get", "t7", "--json"}, Stdout: managedCoreRecord("t7", "reviewer", "claude", "idle")})
	if _, err := fakecli.Install(t, f.bin, "hc", rules); err != nil {
		t.Fatal(err)
	}
	conn := newFakeSpawnRPCConn()
	seedWorkerExitReceipt(t, conn)
	client := hc.New(f.env)
	client.Connect = conn.Connect
	oldOut, oldErr := platform.Stdout, platform.Stderr
	var out, errOut strings.Builder
	platform.Stdout, platform.Stderr = &out, &errOut
	t.Cleanup(func() { platform.Stdout, platform.Stderr = oldOut, oldErr })
	cmdSpawnPrepared([]string{"reviewer"}, f.ctx, f.env, f.cwd, func(c *core.Config, o *spawnOptions, k string, e platform.Env, a []string) {
		startHcAgentUsingServices(c, o, k, e, a, backend.NewWithClient(e, client))
	}, false, true, false)
	_, params := parseTerminalRunReq(t, conn.getWritten())
	if got := soh980WorkerTrustFile(f, params); got != f.homeFile {
		t.Fatalf("the worker reads %s, want %s", got, f.homeFile)
	}
	soh980AssertOnlyTarget(t, f, f.homeFile)
	soh980AssertLine(t, errOut.String(), f.root, f.homeFile, "")
}

func TestSoh980IdleReuseDoesNotWrite(t *testing.T) {
	f := newHcClaudeTrustFixture(t)
	f.env["CLAUDE_CONFIG_DIR"] = f.callerDir
	rules := append(hcFixtureRules(), coreAccountRule("CLAUDE_CONFIG_DIR"),
		fakecli.Rule{Argv: []string{"get", "reviewer", "--json"}, Stdout: `{"address":"t7","state":"live","status":{"state":"idle"}}`},
		fakecli.Rule{Argv: []string{"get", "t7", "--json"}, Stdout: managedCoreRecord("t7", "reviewer", "claude", "idle")},
	)
	if _, err := fakecli.Install(t, f.bin, "hc", rules); err != nil {
		t.Fatal(err)
	}
	conn := newFakeSpawnRPCConn()
	seedWorkerExitReceipt(t, conn)
	spawnHcWithConn(t, f.bin, []string{"reviewer"}, f.ctx, f.env, f.cwd, conn)
	assertClaudeTrustFileSeeded(t, f.homeFile, f.root)
	if err := os.WriteFile(f.homeFile, []byte(`{}`), 0o600); err != nil {
		t.Fatal(err)
	}
	again := newFakeSpawnRPCConn()
	seedWorkerExitReceipt(t, again)
	out, stderr, _ := spawnHcWithConn(t, f.bin, []string{"reviewer"}, f.ctx, f.env, f.cwd, again)
	if !spawnJSONHasField(t, out.String(), `"reused": true`) {
		t.Fatalf("second spawn did not reuse: %s; stderr=%s", out.String(), stderr.String())
	}
	for _, path := range []string{f.homeFile, f.callerFile, f.workerFile, f.flagFile} {
		assertClaudeTrustFileUnchanged(t, path)
	}
	if strings.Contains(stderr.String(), "trust_cwd:") {
		t.Fatalf("reuse emitted a trust line: %q", stderr.String())
	}
}
