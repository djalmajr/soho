package spawn

import (
	"strings"
	"testing"

	"github.com/djalmajr/soho/internal/core"
	"github.com/djalmajr/soho/internal/platform"
	"github.com/djalmajr/soho/internal/testutil/fakecli"
)

// SOH-897 fixtures keep the real spawn path and the fake Core transport. The
// directory is always a fixture directory, never a real assistant home.
type configDirKindSpawnFixture struct {
	cwd, bin, state string
	env             platform.Env
	ctx             *core.Config
	dir             string
}

func newConfigDirKindSpawnFixture(t *testing.T, kind string) *configDirKindSpawnFixture {
	t.Helper()
	cwd, bin, state, env, ctx := hcSpawnFixture(t, "reviewer", kind)
	f := &configDirKindSpawnFixture{cwd: cwd, bin: bin, state: state, env: env, ctx: ctx, dir: configDirFixtureDir(t)}
	f.env["SOHO_LANES"] = "on"
	f.env["SOHO_LANE_REVIEW_ROLES"] = "reviewer"
	f.env["SOHO_LANE_REVIEW_KIND"] = "claude"
	f.env["SOHO_LANE_REVIEW_CONFIG_DIR"] = f.dir
	f.env["SOHO_LANE_REVIEW_PANES"] = "2"
	if kind == "pi" {
		skipUnlessPiManagedChannelHost(t)
		installPiHelp(t, bin, "Usage: pi\n")
	} else {
		skipUnlessWorkerExitSupervisorBuilt(t)
	}
	return f
}

func (f *configDirKindSpawnFixture) installHc(t *testing.T, kind string) {
	t.Helper()
	record := hcReadyWorker
	if kind != "pi" {
		record = managedCoreRecord("t7", "reviewer", kind, "idle")
	}
	rules := append(hcFixtureRules(), fakecli.Rule{Argv: []string{"get", "t7", "--json"}, Stdout: record})
	if kind == "pi" {
		rules = append(rules, fakecli.Rule{Argv: []string{"read", "t7", "--lines", "0", "--json"}, Stdout: soh779ScreenJSON(t, "ready\nmodel • unavailable\n")})
	}
	if _, err := fakecli.Install(t, f.bin, "hc", rules); err != nil {
		t.Fatal(err)
	}
}

func (f *configDirKindSpawnFixture) conn(t *testing.T, kind string) *fakeSpawnRPCConn {
	t.Helper()
	conn := newFakeSpawnRPCConn(rpcHelloSuccess + "\n" + rpcRunSuccess + "\n")
	if kind != "pi" {
		seedWorkerExitReceipt(t, conn)
	}
	return conn
}

func assertConfigDirKindSpawnApplied(t *testing.T, f *configDirKindSpawnFixture, kind string, args []string, wantDir, wantFrom string) {
	t.Helper()
	f.installHc(t, kind)
	conn := f.conn(t, kind)
	out, stderr, _ := spawnHcWithConn(t, f.bin, args, f.ctx, f.env, f.cwd, conn)
	if !spawnJSONHasField(t, out.String(), `"status": "ready"`) {
		t.Fatalf("spawn did not become ready: %s", out.String())
	}
	_, params := parseTerminalRunReq(t, conn.getWritten())
	envGot, _ := params["env"].(map[string]any)
	if envGot["CLAUDE_CONFIG_DIR"] != wantDir {
		t.Fatalf("env=%v, want CLAUDE_CONFIG_DIR=%q", envGot, wantDir)
	}
	if strings.Contains(stderr.String(), "config_dir is for kind") {
		t.Fatalf("applied config_dir was dropped: %s", stderr.String())
	}
	if !spawnJSONHasField(t, out.String(), `"config_dir": "`+wantDir+`"`) || !spawnJSONHasField(t, out.String(), `"config_dir_from": "`+wantFrom+`"`) {
		t.Fatalf("spawn JSON lost the applied directory or origin: %s", out.String())
	}
}

func TestConfigDirKindLaneDropThroughSpawn(t *testing.T) {
	f := newConfigDirKindSpawnFixture(t, "pi")
	f.installHc(t, "pi")
	conn := f.conn(t, "pi")
	out, stderr, _ := spawnHcWithConn(t, f.bin, []string{"reviewer", "--kind", "pi", "--model", "ai-01/mistral-5-nano"}, f.ctx, f.env, f.cwd, conn)
	if !spawnJSONHasField(t, out.String(), `"status": "ready"`) {
		t.Fatalf("spawn did not become ready: %s", out.String())
	}
	_, params := parseTerminalRunReq(t, conn.getWritten())
	envGot, _ := params["env"].(map[string]any)
	if _, present := envGot["CLAUDE_CONFIG_DIR"]; present {
		t.Fatalf("dropped lane config_dir reached the start env: %v", envGot)
	}
	want := "spawn: lane.review.config_dir is for kind 'claude'; this pi worker starts without it"
	if strings.Count(stderr.String(), want) != 1 {
		t.Fatalf("stderr=%q, want one %q line", stderr.String(), want)
	}
	if strings.Contains(out.String(), "config_dir") {
		t.Fatalf("dropped config_dir appeared in spawn JSON: %s", out.String())
	}
}

func TestConfigDirKindLaneMatchThroughSpawn(t *testing.T) {
	f := newConfigDirKindSpawnFixture(t, "claude")
	f.installHc(t, "claude")
	conn := f.conn(t, "claude")
	out, stderr, _ := spawnHcWithConn(t, f.bin, []string{"reviewer"}, f.ctx, f.env, f.cwd, conn)
	if !spawnJSONHasField(t, out.String(), `"status": "ready"`) {
		t.Fatalf("spawn did not become ready: %s", out.String())
	}
	_, params := parseTerminalRunReq(t, conn.getWritten())
	envGot, _ := params["env"].(map[string]any)
	if envGot["CLAUDE_CONFIG_DIR"] != f.dir {
		t.Fatalf("env=%v, want CLAUDE_CONFIG_DIR=%q", envGot, f.dir)
	}
	if strings.Contains(stderr.String(), "config_dir is for kind") {
		t.Fatalf("matching lane config_dir was dropped: %s", stderr.String())
	}
	if !spawnJSONHasField(t, out.String(), `"config_dir_from": "lane.review.config_dir"`) {
		t.Fatalf("spawn JSON lost the lane origin: %s", out.String())
	}
}

func TestConfigDirKindExplicitFlagStillRefused(t *testing.T) {
	f := newConfigDirKindSpawnFixture(t, "pi")
	f.installHc(t, "pi")
	flagDir := configDirFixtureDir(t)
	conn := f.conn(t, "pi")
	exit, out, stderr, _ := spawnHcExitWithConn(t, f.bin, []string{"reviewer", "--kind", "pi", "--config-dir", flagDir}, f.ctx, f.env, f.cwd, conn)
	if exit == nil || exit.Code != 2 || exit.Msg != "spawn: config_dir is not supported for kind 'pi' (claude and codex only)" {
		t.Fatalf("exit=%+v stderr=%q, want the existing unsupported-kind refusal", exit, stderr.String())
	}
	if conn.getConnectCount() != 0 || len(conn.getWritten()) != 0 {
		t.Fatal("explicit config_dir refusal started a terminal")
	}
	if strings.Contains(out.String(), "config_dir") {
		t.Fatalf("refused spawn emitted config_dir metadata: %s", out.String())
	}
}

func TestConfigDirKindRoleDropThroughSpawn(t *testing.T) {
	f := newConfigDirKindSpawnFixture(t, "claude")
	delete(f.env, "SOHO_LANE_REVIEW_CONFIG_DIR")
	f.env["SOHO_ROLE_REVIEWER_KIND"] = "codex"
	f.env["SOHO_ROLE_REVIEWER_CONFIG_DIR"] = f.dir
	f.installHc(t, "claude")
	conn := f.conn(t, "claude")
	out, stderr, _ := spawnHcWithConn(t, f.bin, []string{"reviewer", "--kind", "claude"}, f.ctx, f.env, f.cwd, conn)
	if !spawnJSONHasField(t, out.String(), `"status": "ready"`) {
		t.Fatalf("spawn did not become ready: %s", out.String())
	}
	_, params := parseTerminalRunReq(t, conn.getWritten())
	envGot, _ := params["env"].(map[string]any)
	if _, present := envGot["CODEX_HOME"]; present {
		t.Fatalf("role config_dir reached a claude worker: %v", envGot)
	}
	if _, present := envGot["CLAUDE_CONFIG_DIR"]; present {
		t.Fatalf("dropped role config_dir leaked into the start env: %v", envGot)
	}
	want := "spawn: role.reviewer.config_dir is for kind 'codex'; this claude worker starts without it"
	if strings.Count(stderr.String(), want) != 1 {
		t.Fatalf("stderr=%q, want one %q line", stderr.String(), want)
	}
}

func TestConfigDirKindSameKindFlagThroughSpawn(t *testing.T) {
	f := newConfigDirKindSpawnFixture(t, "claude")
	assertConfigDirKindSpawnApplied(t, f, "claude", []string{"reviewer", "--kind", "claude"}, f.dir, "lane.review.config_dir")
}

func TestConfigDirKindUnsetLayerKindThroughSpawn(t *testing.T) {
	t.Run("lane without kind", func(t *testing.T) {
		f := newConfigDirKindSpawnFixture(t, "claude")
		delete(f.env, "SOHO_LANE_REVIEW_KIND")
		assertConfigDirKindSpawnApplied(t, f, "claude", []string{"reviewer"}, f.dir, "lane.review.config_dir")
	})

	t.Run("role without kind or lane kind", func(t *testing.T) {
		f := newConfigDirKindSpawnFixture(t, "claude")
		delete(f.env, "SOHO_LANE_REVIEW_KIND")
		roleDir := configDirFixtureDir(t)
		f.env["SOHO_ROLE_REVIEWER_CONFIG_DIR"] = roleDir
		assertConfigDirKindSpawnApplied(t, f, "claude", []string{"reviewer"}, roleDir, "role.reviewer.config_dir")
	})

	t.Run("lanes off", func(t *testing.T) {
		f := newConfigDirKindSpawnFixture(t, "claude")
		f.env["SOHO_LANES"] = "off"
		roleDir := configDirFixtureDir(t)
		f.env["SOHO_ROLE_REVIEWER_CONFIG_DIR"] = roleDir
		assertConfigDirKindSpawnApplied(t, f, "claude", []string{"reviewer"}, roleDir, "role.reviewer.config_dir")
	})
}

func TestConfigDirKindDroppedRoleFallsBackToLaneThroughSpawn(t *testing.T) {
	f := newConfigDirKindSpawnFixture(t, "claude")
	roleDir := configDirFixtureDir(t)
	f.env["SOHO_ROLE_REVIEWER_KIND"] = "codex"
	f.env["SOHO_ROLE_REVIEWER_CONFIG_DIR"] = roleDir
	f.installHc(t, "claude")
	conn := f.conn(t, "claude")
	out, stderr, _ := spawnHcWithConn(t, f.bin, []string{"reviewer", "--kind", "claude"}, f.ctx, f.env, f.cwd, conn)
	if !spawnJSONHasField(t, out.String(), `"status": "ready"`) {
		t.Fatalf("spawn did not become ready: %s", out.String())
	}
	_, params := parseTerminalRunReq(t, conn.getWritten())
	envGot, _ := params["env"].(map[string]any)
	if envGot["CLAUDE_CONFIG_DIR"] != f.dir {
		t.Fatalf("env=%v, want the lane fallback CLAUDE_CONFIG_DIR=%q", envGot, f.dir)
	}
	if _, present := envGot["CODEX_HOME"]; present {
		t.Fatalf("dropped role config_dir reached the start env: %v", envGot)
	}
	want := "spawn: role.reviewer.config_dir is for kind 'codex'; this claude worker starts without it"
	if strings.Count(stderr.String(), want) != 1 {
		t.Fatalf("stderr=%q, want one role drop line %q", stderr.String(), want)
	}
	if !spawnJSONHasField(t, out.String(), `"config_dir": "`+f.dir+`"`) || !spawnJSONHasField(t, out.String(), `"config_dir_from": "lane.review.config_dir"`) {
		t.Fatalf("spawn JSON did not name the lane fallback: %s", out.String())
	}
}

func TestConfigDirKindDroppedRoleLaneKindMismatchThroughSpawn(t *testing.T) {
	f := newConfigDirKindSpawnFixture(t, "claude")
	roleDir := configDirFixtureDir(t)
	f.env["SOHO_ROLE_REVIEWER_KIND"] = "pi"
	f.env["SOHO_ROLE_REVIEWER_CONFIG_DIR"] = roleDir
	f.env["SOHO_LANE_REVIEW_KIND"] = "codex"
	f.installHc(t, "claude")
	conn := f.conn(t, "claude")
	out, stderr, _ := spawnHcWithConn(t, f.bin, []string{"reviewer", "--kind", "claude"}, f.ctx, f.env, f.cwd, conn)
	if !spawnJSONHasField(t, out.String(), `"status": "ready"`) {
		t.Fatalf("spawn did not become ready: %s", out.String())
	}
	_, params := parseTerminalRunReq(t, conn.getWritten())
	envGot, _ := params["env"].(map[string]any)
	if _, present := envGot["CLAUDE_CONFIG_DIR"]; present {
		t.Fatalf("mismatched lane fallback reached CLAUDE_CONFIG_DIR: %v", envGot)
	}
	if _, present := envGot["CODEX_HOME"]; present {
		t.Fatalf("mismatched lane fallback reached CODEX_HOME: %v", envGot)
	}
	want := "spawn: role.reviewer.config_dir is for kind 'pi'; this claude worker starts without it"
	if strings.Count(stderr.String(), "config_dir is for kind") != 1 || strings.Count(stderr.String(), want) != 1 {
		t.Fatalf("stderr=%q, want exactly one role drop line %q", stderr.String(), want)
	}
	if strings.Contains(out.String(), "config_dir") {
		t.Fatalf("dropped fallback appeared in spawn JSON: %s", out.String())
	}
}

func TestConfigDirKindUnsupportedConfiguredValueRefusedThroughSpawn(t *testing.T) {
	for _, tc := range []struct {
		name          string
		unsetLaneKind bool
	}{
		{name: "matching lane kind", unsetLaneKind: false},
		{name: "unset lane kind with pi role file", unsetLaneKind: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := newConfigDirKindSpawnFixture(t, "pi")
			if tc.unsetLaneKind {
				delete(f.env, "SOHO_LANE_REVIEW_KIND")
			} else {
				f.env["SOHO_LANE_REVIEW_KIND"] = "pi"
			}
			f.installHc(t, "pi")
			conn := f.conn(t, "pi")
			exit, out, stderr, _ := spawnHcExitWithConn(t, f.bin, []string{"reviewer"}, f.ctx, f.env, f.cwd, conn)
			want := "spawn: config_dir is not supported for kind 'pi' (claude and codex only)"
			if exit == nil || exit.Code != 2 || exit.Msg != want {
				t.Fatalf("exit=%+v stderr=%q, want code 2 and %q", exit, stderr.String(), want)
			}
			if conn.getConnectCount() != 0 || len(conn.getWritten()) != 0 {
				t.Fatal("unsupported configured config_dir refusal started a terminal")
			}
			if line := rosterRowMaybe(t, f.state); strings.Contains(line, "reviewer") {
				t.Fatalf("refusal wrote a roster row: %q", line)
			}
			if strings.Contains(out.String(), "config_dir") {
				t.Fatalf("refused spawn emitted config_dir metadata: %s", out.String())
			}
		})
	}
}

func TestConfigDirKindUnsupportedRoleConfiguredValueRefusedThroughSpawn(t *testing.T) {
	for _, tc := range []struct {
		name          string
		unsetRoleKind bool
	}{
		{name: "matching role kind", unsetRoleKind: false},
		{name: "unset role kind with pi role file", unsetRoleKind: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := newConfigDirKindSpawnFixture(t, "pi")
			delete(f.env, "SOHO_LANE_REVIEW_CONFIG_DIR")
			f.env["SOHO_ROLE_REVIEWER_CONFIG_DIR"] = configDirFixtureDir(t)
			if tc.unsetRoleKind {
				delete(f.env, "SOHO_LANE_REVIEW_KIND")
			} else {
				f.env["SOHO_ROLE_REVIEWER_KIND"] = "pi"
			}
			f.installHc(t, "pi")
			conn := f.conn(t, "pi")
			exit, out, stderr, _ := spawnHcExitWithConn(t, f.bin, []string{"reviewer"}, f.ctx, f.env, f.cwd, conn)
			want := "spawn: config_dir is not supported for kind 'pi' (claude and codex only)"
			if exit == nil || exit.Code != 2 || exit.Msg != want {
				t.Fatalf("exit=%+v stderr=%q, want code 2 and %q", exit, stderr.String(), want)
			}
			if conn.getConnectCount() != 0 || len(conn.getWritten()) != 0 {
				t.Fatal("unsupported configured role config_dir refusal started a terminal")
			}
			if line := rosterRowMaybe(t, f.state); strings.Contains(line, "reviewer") {
				t.Fatalf("refusal wrote a roster row: %q", line)
			}
			if strings.Contains(out.String(), "config_dir") {
				t.Fatalf("refused spawn emitted config_dir metadata: %s", out.String())
			}
		})
	}
}

func TestConfigDirKindDroppedRoleFallsBackToLaneWithoutKindThroughSpawn(t *testing.T) {
	f := newConfigDirKindSpawnFixture(t, "claude")
	delete(f.env, "SOHO_LANE_REVIEW_KIND")
	roleDir := configDirFixtureDir(t)
	f.env["SOHO_ROLE_REVIEWER_KIND"] = "codex"
	f.env["SOHO_ROLE_REVIEWER_CONFIG_DIR"] = roleDir
	f.installHc(t, "claude")
	conn := f.conn(t, "claude")
	out, stderr, _ := spawnHcWithConn(t, f.bin, []string{"reviewer", "--kind", "claude"}, f.ctx, f.env, f.cwd, conn)
	if !spawnJSONHasField(t, out.String(), `"status": "ready"`) {
		t.Fatalf("spawn did not become ready: %s", out.String())
	}
	_, params := parseTerminalRunReq(t, conn.getWritten())
	envGot, _ := params["env"].(map[string]any)
	if envGot["CLAUDE_CONFIG_DIR"] != f.dir {
		t.Fatalf("env=%v, want the unset-kind lane fallback CLAUDE_CONFIG_DIR=%q", envGot, f.dir)
	}
	if _, present := envGot["CODEX_HOME"]; present {
		t.Fatalf("dropped role config_dir reached the start env: %v", envGot)
	}
	want := "spawn: role.reviewer.config_dir is for kind 'codex'; this claude worker starts without it"
	if strings.Count(stderr.String(), "config_dir is for kind") != 1 || strings.Count(stderr.String(), want) != 1 {
		t.Fatalf("stderr=%q, want exactly one role drop line %q", stderr.String(), want)
	}
	if !spawnJSONHasField(t, out.String(), `"config_dir": "`+f.dir+`"`) || !spawnJSONHasField(t, out.String(), `"config_dir_from": "lane.review.config_dir"`) {
		t.Fatalf("spawn JSON did not name the unset-kind lane fallback: %s", out.String())
	}
}
