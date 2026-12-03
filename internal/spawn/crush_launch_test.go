package spawn

// Issue 565 unit proofs for the crush launch policy: the profile resolver's
// refusal matrix (explicit selections refuse, inherited defaults only warn),
// the mcp=none source guards (system file, bounded project walk, inspection
// errors), and the per-launch fresh isolated layers with the models.large
// pin. All fixtures are hermetic: no provider, no network, no user config.

import (
	"encoding/json"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"testing"

	"github.com/djalmajr/soho/internal/core"
	"github.com/djalmajr/soho/internal/kinds"
	"github.com/djalmajr/soho/internal/launchprofile"
	"github.com/djalmajr/soho/internal/platform"
	"github.com/djalmajr/soho/internal/testutil/fakecli"
)

// crushUnitFixture is the hc spawn fixture pointed at a nonexistent system
// config: the guard must see plain absence unless a test plants one.
func crushUnitFixture(t *testing.T) (cwd, state string, env platform.Env, ctx *core.Config) {
	t.Helper()
	var bin string
	cwd, bin, state, env, ctx = hcSpawnFixture(t, "worker", "crush")
	// The resolver reads the session through the caller's own get, so the
	// fake hc must answer it: the shared fixture rules give t1 session sX.
	if _, err := fakecli.Install(t, bin, "hc", hcFixtureRules()); err != nil {
		t.Fatal(err)
	}
	crushUseTestSystemConfig(t, filepath.Join(t.TempDir(), "absent-crush.json"))
	return cwd, state, env, ctx
}

func crushUseTestSystemConfig(t *testing.T, path string) {
	t.Helper()
	old := crushSystemConfigPath
	crushSystemConfigPath = path
	t.Cleanup(func() { crushSystemConfigPath = old })
}

func crushOptions(cwd, mcp string) spawnOptions {
	return spawnOptions{name: "worker", cwd: cwd, mcp: mcp}
}

func crushResolve(t *testing.T, cwd, state, mcp, model, effort string, explicitModel, explicitEffort bool, env platform.Env, ctx *core.Config) (kinds.LaunchProfile, []string, error) {
	t.Helper()
	var warns []string
	p, err := crushLaunchProfile(crushOptions(cwd, mcp), cwd, model, effort, explicitModel, explicitEffort, ctx, env, func(msg string) { warns = append(warns, msg) })
	return p, warns, err
}

func TestCrushResolverLegacyRefuses(t *testing.T) {
	cwd, state, env, ctx := crushUnitFixture(t)
	env["SOHO_TRANSPORT"] = "herdr"
	if _, _, err := crushResolve(t, cwd, state, "none", "", "", false, false, env, ctx); !errors.Is(err, errCrushLegacyTransport) {
		t.Fatalf("legacy transport err=%v", err)
	}
}

func TestCrushResolverMcpListRefuses(t *testing.T) {
	cwd, state, env, ctx := crushUnitFixture(t)
	if _, _, err := crushResolve(t, cwd, state, "context7,github", "", "", false, false, env, ctx); !errors.Is(err, errCrushMcpList) {
		t.Fatalf("mcp list err=%v", err)
	}
}

func TestCrushResolverInherit(t *testing.T) {
	cwd, state, env, ctx := crushUnitFixture(t)
	p, warns, err := crushResolve(t, cwd, state, "inherit", "", "", false, false, env, ctx)
	if err != nil || p.Name != launchprofile.CrushNativeProfile {
		t.Fatalf("bare inherit: %+v err=%v", p, err)
	}
	if len(p.ExtraArgs) != 0 || len(p.EnvOverrides) != 0 || len(warns) != 0 {
		t.Fatalf("bare inherit must be silent and bare: %+v %v", p, warns)
	}
	// An inherited default cannot ride the layers SoHo never writes: it
	// launches unpinned with the note, and the profile stays bare.
	p, warns, err = crushResolve(t, cwd, state, "inherit", "openai/gpt-5", "xhigh", false, false, env, ctx)
	if err != nil || p.Name != launchprofile.CrushNativeProfile || len(p.ExtraArgs) != 0 {
		t.Fatalf("inherit inherited default: %+v err=%v", p, err)
	}
	if len(warns) != 1 || !strings.Contains(warns[0], "inherited SoHo default") {
		t.Fatalf("inherit inherited warns=%v", warns)
	}
	// The same selection given as a flag refuses: crush cannot express it
	// without writing an inherited layer.
	if _, _, err := crushResolve(t, cwd, state, "inherit", "openai/gpt-5", "", true, false, env, ctx); !errors.Is(err, errCrushPinNeedsNone) {
		t.Fatalf("inherit explicit model err=%v", err)
	}
	if _, _, err := crushResolve(t, cwd, state, "inherit", "", "low", false, true, env, ctx); !errors.Is(err, errCrushPinNeedsNone) {
		t.Fatalf("inherit explicit effort err=%v", err)
	}
}

func TestCrushResolverSelectionMatrix(t *testing.T) {
	cwd, state, env, ctx := crushUnitFixture(t)
	for _, tc := range []struct {
		name                          string
		model, effort                 string
		explicitModel, explicitEffort bool
		wantErr                       error
		wantWarn                      bool
	}{
		{name: "explicit pinnable pair", model: "openai/gpt-4o", effort: "low", explicitModel: true, explicitEffort: true},
		{name: "inherited pinnable pair", model: "openai/gpt-4o", effort: "low"},
		{name: "explicit foreign provider effort", model: "anthropic/claude-opus", effort: "low", explicitModel: true, explicitEffort: true, wantErr: errCrushEffortCombo},
		{name: "explicit xhigh refuses never downgrades", model: "openai/gpt-4o", effort: "xhigh", explicitModel: true, explicitEffort: true, wantErr: errCrushEffortCombo},
		{name: "explicit max refuses", effort: "max", explicitEffort: true, wantErr: errCrushEffortCombo},
		{name: "explicit model grammar", model: "gpt-4o", explicitModel: true, wantErr: errCrushModelGrammar},
		{name: "explicit variant marker", model: "openai/gpt-4o#thinking", explicitModel: true, wantErr: errCrushModelGrammar},
		{name: "explicit effort without model", effort: "low", explicitEffort: true, wantErr: errCrushEffortCombo},
		// The role-file regression: a default written for another
		// assistant launches the crush worker unpinned and notes it.
		{name: "inherited role effort launches unpinned", effort: "xhigh", wantWarn: true},
		{name: "inherited alias model launches unpinned", model: "auto", wantWarn: true},
		{name: "inherited foreign effort keeps model pin", model: "openai/gpt-4o", effort: "max", wantWarn: true},
		{name: "inherited foreign model pins alone", model: "anthropic/claude-opus"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			p, warns, err := crushResolve(t, cwd, state, "none", tc.model, tc.effort, tc.explicitModel, tc.explicitEffort, env, ctx)
			if tc.wantErr != nil {
				if !errors.Is(err, tc.wantErr) {
					t.Fatalf("err=%v, want %v", err, tc.wantErr)
				}
				return
			}
			if err != nil || p.Name != launchprofile.CrushNativeProfile {
				t.Fatalf("profile=%+v err=%v", p, err)
			}
			if len(warns) != 0 && !tc.wantWarn {
				t.Fatalf("unexpected warns %v", warns)
			}
			if tc.wantWarn && (len(warns) != 1 || !strings.Contains(warns[0], "inherited SoHo default")) {
				t.Fatalf("warns=%v, want the inherited-default note", warns)
			}
		})
	}
}

func TestCrushResolverIsolatesFreshPerLaunch(t *testing.T) {
	cwd, state, env, ctx := crushUnitFixture(t)
	first, _, err := crushResolve(t, cwd, state, "none", "", "", false, false, env, ctx)
	if err != nil {
		t.Fatal(err)
	}
	if first.Name != launchprofile.CrushNativeProfile {
		t.Fatalf("profile %+v", first)
	}
	ws := crushWorkspacePinDir(first)
	configDir := first.EnvOverrides["CRUSH_GLOBAL_CONFIG"]
	dataDir := first.EnvOverrides["CRUSH_GLOBAL_DATA"]
	if ws == "" || configDir == "" || dataDir == "" {
		t.Fatalf("missing pins: %+v", first)
	}
	if !filepath.IsAbs(configDir) || !filepath.IsAbs(dataDir) || !filepath.IsAbs(ws) {
		t.Fatalf("pins must be absolute: %v", first)
	}
	base := filepath.Dir(ws)
	if !strings.HasPrefix(base, state) || !strings.Contains(base, filepath.Join("crush-launch", "worker-")) {
		t.Fatalf("base %q outside %s", base, state)
	}
	if filepath.Base(configDir) != "config" || filepath.Base(dataDir) != "data" || filepath.Base(ws) != "workspace" {
		t.Fatalf("layer layout %v %v %v", configDir, dataDir, ws)
	}
	if len(first.ExtraArgs) != 2 || first.ExtraArgs[0] != "--data-dir" || first.ExtraArgs[1] != ws {
		t.Fatalf("extra args %v", first.ExtraArgs)
	}
	// Discriminating control for the fresh-layer fix: a second resolution
	// (a reopen included) must not reuse the first launch's directories.
	second, _, err := crushResolve(t, cwd, state, "none", "", "", false, false, env, ctx)
	if err != nil {
		t.Fatal(err)
	}
	if crushWorkspacePinDir(second) == ws {
		t.Fatalf("two launches share the isolated layer %q", ws)
	}
}

func TestCrushGuardProjectConfigs(t *testing.T) {
	cwd, state, env, ctx := crushUnitFixture(t)
	for _, name := range crushProjectConfigNames {
		t.Run(name, func(t *testing.T) {
			path := filepath.Join(cwd, name)
			if err := os.WriteFile(path, []byte("{}"), 0o600); err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() { _ = os.Remove(path) })
			_, _, err := crushResolve(t, cwd, state, "none", "", "", false, false, env, ctx)
			if err == nil || !strings.Contains(err.Error(), name) || !strings.Contains(err.Error(), "refuses to start") {
				t.Fatalf("present %s: err=%v", name, err)
			}
		})
	}
	// Clean fixture: an empty JSON file is not required; presence alone
	// refused, and with nothing planted the launch resolves.
	if _, _, err := crushResolve(t, cwd, state, "none", "", "", false, false, env, ctx); err != nil {
		t.Fatalf("clean fixture must resolve: %v", err)
	}
}

func TestCrushGuardSystemConfig(t *testing.T) {
	cwd, state, env, ctx := crushUnitFixture(t)
	systemPath := crushSystemConfigPath
	if err := os.MkdirAll(filepath.Dir(systemPath), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(systemPath, []byte("{}"), 0o600); err != nil {
		t.Fatal(err)
	}
	_, _, err := crushResolve(t, cwd, state, "none", "", "", false, false, env, ctx)
	if err == nil || !strings.Contains(err.Error(), "system config") {
		t.Fatalf("system config present: err=%v", err)
	}
	// The refusal names the fixed path it checked, never user data.
	if !strings.Contains(err.Error(), systemPath) {
		t.Fatalf("refusal must name the path: %v", err)
	}
}

func TestCrushGuardWalkStopsAtProjectBoundary(t *testing.T) {
	root := t.TempDir()
	realRoot, err := filepath.EvalSymlinks(root)
	if err != nil {
		t.Fatal(err)
	}
	repo := filepath.Join(realRoot, "repo")
	sub := filepath.Join(repo, "cmd", "sub")
	if err := os.MkdirAll(sub, 0o700); err != nil {
		t.Fatal(err)
	}
	if out, err := exec.Command("git", "init", "-q", repo).CombinedOutput(); err != nil {
		t.Skipf("git unavailable: %v %s", err, out)
	}
	_, state, env, ctx := crushUnitFixture(t)
	gitPath, err := exec.LookPath("git")
	if err != nil {
		t.Skip("git not installed")
	}
	env["PATH"] = filepath.Dir(gitPath) + string(os.PathListSeparator) + env["PATH"]
	// A project config at the git root applies to the subdirectory worker:
	// the walk mirrors crush's own bound and refuses before Start.
	if err := os.WriteFile(filepath.Join(repo, "crush.json"), []byte("{}"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, _, err := crushResolve(t, sub, state, "none", "", "", false, false, env, ctx); err == nil || !strings.Contains(err.Error(), "crush.json") {
		t.Fatalf("config at git root seen from sub: err=%v", err)
	}
	// A config above the boundary is invisible to crush and must not
	// refuse (the walk is bounded, not unbounded): removing the repo copy
	// and planting one outside must resolve clean.
	if err := os.Remove(filepath.Join(repo, "crush.json")); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(realRoot, ".crush.json"), []byte("{}"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, _, err := crushResolve(t, sub, state, "none", "", "", false, false, env, ctx); err != nil {
		t.Fatalf("config above the boundary must not refuse: %v", err)
	}
	alias := filepath.Join(realRoot, "alias")
	if err := os.Symlink(repo, alias); err != nil {
		t.Skipf("symlinks unavailable: %v", err)
	}
	if _, _, err := crushResolve(t, filepath.Join(alias, "cmd", "sub"), state, "none", "", "", false, false, env, ctx); err != nil {
		t.Fatalf("config above the symlinked project boundary must not refuse: %v", err)
	}
}

func TestCrushGuardSeesSymlinkAncestorConfigs(t *testing.T) {
	// Launch can use the physical working directory or retain a valid
	// logical PWD. Keep the ancestors disjoint so the controls can verify
	// each lookup independently.
	root := t.TempDir()
	repo := filepath.Join(root, "elsewhere", "repo")
	if err := os.MkdirAll(repo, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Join(root, "here"), 0o700); err != nil {
		t.Fatal(err)
	}
	if out, err := exec.Command("git", "init", "-q", filepath.Join(root, "elsewhere")).CombinedOutput(); err != nil {
		t.Skipf("git unavailable: %v %s", err, out)
	}
	gitPath, err := exec.LookPath("git")
	if err != nil {
		t.Skip("git not installed")
	}
	link := filepath.Join(root, "here", "link")
	if err := os.Symlink(repo, link); err != nil {
		t.Fatal(err)
	}
	_, state, env, ctx := crushUnitFixture(t)
	env["PATH"] = filepath.Dir(gitPath) + string(os.PathListSeparator) + env["PATH"]
	for _, parent := range []string{"elsewhere", "here"} {
		t.Run(parent, func(t *testing.T) {
			config := filepath.Join(root, parent, ".crush.json")
			if err := os.WriteFile(config, []byte("{}"), 0o600); err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() {
				if err := os.Remove(config); err != nil {
					t.Error(err)
				}
			})
			profile, _, err := crushResolve(t, link, state, "none", "", "", false, false, env, ctx)
			if err == nil || !strings.Contains(err.Error(), ".crush.json") || !strings.Contains(err.Error(), "refuses to start") {
				t.Fatalf("config in the %s ancestor: err=%v", parent, err)
			}
			if profile.Name != "" || len(profile.ExtraArgs) != 0 || len(profile.EnvOverrides) != 0 {
				t.Fatalf("refusal must leave no launch profile: %+v", profile)
			}
		})
	}
	if _, _, err := crushResolve(t, link, state, "none", "", "", false, false, env, ctx); err != nil {
		t.Fatalf("clean control must resolve: %v", err)
	}
}

func TestCrushGuardUnresolvableCwdRefuses(t *testing.T) {
	// A worker directory whose physical path cannot be resolved (a dangling
	// symlink) refuses mcp=none before Start: the guard cannot match the
	// chain the child would walk, so it refuses instead of guessing the
	// lexical chain clean.
	cwd, state, env, ctx := crushUnitFixture(t)
	dangling := filepath.Join(cwd, "dangling")
	if err := os.Symlink(filepath.Join(cwd, "never-exists"), dangling); err != nil {
		t.Fatal(err)
	}
	_, _, err := crushResolve(t, dangling, state, "none", "", "", false, false, env, ctx)
	if err == nil || !strings.Contains(err.Error(), "could not be resolved") {
		t.Fatalf("dangling cwd: err=%v", err)
	}
}

func TestCrushGuardInspectionErrorRefuses(t *testing.T) {
	// Discriminating control for the guard fix: an inspection error that
	// is not plain absence refuses mcp=none instead of guessing absence.
	cwd, state, env, ctx := crushUnitFixture(t)
	// Go rejects a path containing NUL before passing it to the filesystem.
	// Unlike a regular file used as a directory on Windows, this fails
	// with an invalid path error instead of file-not-found.
	configRoot := t.TempDir()
	invalid := filepath.Join(configRoot, "bad\x00crush.json")
	if _, err := os.Lstat(invalid); err == nil || errors.Is(err, os.ErrNotExist) {
		t.Fatalf("invalid config fixture: got %v, want a non-absence inspection error", err)
	}
	crushUseTestSystemConfig(t, invalid)
	_, _, err := crushResolve(t, cwd, state, "none", "", "", false, false, env, ctx)
	if err == nil {
		t.Fatal("uninspectable system config must refuse mcp=none")
	}
	if !strings.Contains(err.Error(), "could not be inspected") {
		t.Fatalf("err=%v, want the inspection-error refusal", err)
	}
	crushUseTestSystemConfig(t, filepath.Join(configRoot, "absent-crush.json"))
	if _, _, err := crushResolve(t, cwd, state, "none", "", "", false, false, env, ctx); err != nil {
		t.Fatalf("readable system config path must resolve: %v", err)
	}
	if runtime.GOOS == "windows" {
		// Only the EACCES leg below is Unix-specific — it needs POSIX search
		// permission, which Windows chmod cannot take away. The portable leg
		// above is the inspection-error proof on Windows; nothing here skips
		// the refusal check on that platform.
		return
	}
	// Unix leg: the permission-denied proof stays on the bounded walk
	// itself — a worker directory that cannot be inspected must refuse, and
	// the same directory once readable must resolve. The permission change
	// is scoped to this fixture directory and restored below and on
	// cleanup.
	locked := filepath.Join(cwd, "locked")
	if err := os.Mkdir(locked, 0o700); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.Chmod(locked, 0o700) })
	if err := os.Chmod(locked, 0o000); err != nil {
		t.Skipf("chmod 0 unavailable: %v", err)
	}
	_, _, err = crushResolve(t, locked, state, "none", "", "", false, false, env, ctx)
	if err == nil {
		t.Fatal("unreadable directory must refuse mcp=none")
	}
	if !strings.Contains(err.Error(), "could not be inspected") {
		t.Fatalf("err=%v, want the inspection-error refusal", err)
	}
	if err := os.Chmod(locked, 0o700); err != nil {
		t.Fatal(err)
	}
	if _, _, err := crushResolve(t, locked, state, "none", "", "", false, false, env, ctx); err != nil {
		t.Fatalf("readable directory must resolve: %v", err)
	}
}

func TestCrushMaterializeFreshLayersAndPin(t *testing.T) {
	cwd, state, env, ctx := crushUnitFixture(t)
	p, _, err := crushResolve(t, cwd, state, "none", "openai/gpt-4o", "low", true, true, env, ctx)
	if err != nil {
		t.Fatal(err)
	}
	if err := crushMaterializeLaunch(p, "openai/gpt-4o", "low"); err != nil {
		t.Fatal(err)
	}
	configDir := p.EnvOverrides["CRUSH_GLOBAL_CONFIG"]
	ws := crushWorkspacePinDir(p)
	for _, dir := range []string{configDir, p.EnvOverrides["CRUSH_GLOBAL_DATA"], ws} {
		info, err := os.Stat(dir)
		if err != nil || !info.IsDir() {
			t.Fatalf("layer %s missing: %v", dir, err)
		}
	}
	pinBytes, err := os.ReadFile(filepath.Join(configDir, "crush.json"))
	if err != nil {
		t.Fatal(err)
	}
	var pin map[string]any
	if err := json.Unmarshal(pinBytes, &pin); err != nil {
		t.Fatalf("pin %s: %v", pinBytes, err)
	}
	models, _ := pin["models"].(map[string]any)
	large, _ := models["large"].(map[string]any)
	if large["model"] != "gpt-4o" || large["provider"] != "openai" || large["reasoning_effort"] != "low" {
		t.Fatalf("pin %s", pinBytes)
	}
	if _, ok := pin["model"]; ok {
		t.Fatalf("root model key must stay crush's enum, not the selection: %s", pinBytes)
	}
	// The workspace pin layer carries no config of its own at launch.
	if entries, err := os.ReadDir(ws); err != nil || len(entries) != 0 {
		t.Fatalf("workspace layer must start empty: %v %v", entries, err)
	}
	// Discriminating control for the fresh-layer fix: materializing the
	// same launch a second time fails instead of silently reusing files a
	// previous crush wrote into the layer.
	if err := crushMaterializeLaunch(p, "openai/gpt-4o", "low"); err == nil {
		t.Fatal("second materialize of one launch must not reuse the layer")
	}
	// A reopen resolves a new base and materializes clean next to it.
	second, _, err := crushResolve(t, cwd, state, "none", "openai/gpt-4o", "low", true, true, env, ctx)
	if err != nil {
		t.Fatal(err)
	}
	if err := crushMaterializeLaunch(second, "openai/gpt-4o", "low"); err != nil {
		t.Fatalf("reopen materialize: %v", err)
	}
}

func TestCrushMaterializeSkipsInexpressiblePin(t *testing.T) {
	cwd, state, env, ctx := crushUnitFixture(t)
	p, _, err := crushResolve(t, cwd, state, "none", "auto", "xhigh", false, false, env, ctx)
	if err != nil {
		t.Fatal(err)
	}
	if err := crushMaterializeLaunch(p, "auto", "xhigh"); err != nil {
		t.Fatalf("inherited inexpressible selection must not fail materialize: %v", err)
	}
	configDir := p.EnvOverrides["CRUSH_GLOBAL_CONFIG"]
	if _, err := os.Stat(configDir); err != nil {
		t.Fatalf("isolated layers must still exist: %v", err)
	}
	if _, err := os.Stat(filepath.Join(configDir, "crush.json")); !os.IsNotExist(err) {
		t.Fatalf("no pin file for an inexpressible selection: %v", err)
	}
	// The bare inherit profile materializes nothing and cannot fail.
	bare, _, err := crushResolve(t, cwd, state, "inherit", "", "", false, false, env, ctx)
	if err != nil {
		t.Fatal(err)
	}
	if err := crushMaterializeLaunch(bare, "", ""); err != nil {
		t.Fatalf("inherit materialize: %v", err)
	}
}

func TestCrushReopenCarries(t *testing.T) {
	for _, tc := range []struct {
		name          string
		model, effort string
		wantModel     bool
		wantEffort    bool
	}{
		{name: "no model carries nothing", effort: "medium"},
		{name: "pinned pair carries", model: "openai/gpt-5", effort: "medium", wantModel: true, wantEffort: true},
		{name: "model alone carries", model: "openai/gpt-5", wantModel: true},
		{name: "model with unpinnable effort drops effort", model: "openai/gpt-5", effort: "xhigh", wantModel: true},
		{name: "model with foreign provider drops effort", model: "anthropic/claude", effort: "low", wantModel: true},
		{name: "alias model carries nothing", model: "auto", effort: "xhigh"},
		{name: "model without provider carries nothing", model: "gpt-5", effort: "high"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			cm, ce := CrushReopenCarries(tc.model, tc.effort)
			if cm != tc.wantModel || ce != tc.wantEffort {
				t.Fatalf("CrushReopenCarries(%q,%q)=(%v,%v), want (%v,%v)", tc.model, tc.effort, cm, ce, tc.wantModel, tc.wantEffort)
			}
		})
	}
}
