package setup

// G1: the setup.block configuration key selects the instruction-block
// variant the setup assembles (full by default, short for the condensed
// block). These tests pin the forwarding — the write, the plan and the
// dry-run all use the configured variant — and the refusal: an unsupported
// value exits 2 before any write and names the accepted values.

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/djalmajr/soho/internal/core"
	"github.com/djalmajr/soho/internal/platform"
	"github.com/djalmajr/soho/internal/setuptext"
)

// blockVariantFixture is the write fixture with setup.block recorded in the
// project layer; the returned configuration is the one the commands read.
func blockVariantFixture(t *testing.T, value string) (string, platform.Env, *core.Config) {
	t.Helper()
	root, env, _ := setupWriteFixture(t)
	if err := os.MkdirAll(filepath.Join(root, ".agents"), 0o700); err != nil {
		t.Fatal(err)
	}
	file := filepath.Join(root, ".agents", "soho.conf")
	if err := os.WriteFile(file, []byte("setup.block="+value+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	ctx := core.LoadConfig(env, root)
	return root, env, &ctx
}

// TestSetupBlockVariantReadsTheConfiguredValue: the key is read through the
// usual layers under its normalized name (setup_block, the normalized
// spelling of setup.block); absent or empty falls back to full; an
// unsupported value refuses with exit 2 naming both accepted values.
func TestSetupBlockVariantReadsTheConfiguredValue(t *testing.T) {
	env := fakeEnv(t, t.TempDir())
	for _, tc := range []struct {
		name  string
		set   bool
		value string
		want  string
	}{
		{name: "an absent key falls back to full", want: "full"},
		{name: "an empty value falls back to full", set: true, want: "full"},
		{name: "full", set: true, value: "full", want: "full"},
		{name: "short", set: true, value: "short", want: "short"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ctx := &core.Config{Entries: map[string]core.ConfigEntry{}, Order: []string{}}
			if tc.set {
				ctx.Entries["setup_block"] = core.ConfigEntry{Value: tc.value, Source: "project"}
				ctx.Order = append(ctx.Order, "setup_block")
			}
			if got := setupBlockVariant(ctx, env); got != tc.want {
				t.Fatalf("variant=%q, want %q", got, tc.want)
			}
		})
	}
	for _, value := range []string{"algo", "SHORT", "full short"} {
		ctx := &core.Config{Entries: map[string]core.ConfigEntry{"setup_block": {Value: value, Source: "project"}}, Order: []string{"setup_block"}}
		func() {
			defer func() {
				e, ok := recover().(*platform.ExitError)
				if !ok {
					t.Fatalf("value %q: no ExitError", value)
				}
				if e.Code != 2 {
					t.Fatalf("value %q: code=%d, want 2", value, e.Code)
				}
				for _, want := range []string{"setup.block", "full", "short"} {
					if !strings.Contains(e.Msg, want) {
						t.Fatalf("value %q: message %q lacks %q", value, e.Msg, want)
					}
				}
			}()
			setupBlockVariant(ctx, env)
			t.Fatalf("value %q was accepted", value)
		}()
	}
}

// TestSetupBlockShortConfigSelectsTheShortBlock: the write path assembles
// the configured variant — the file holds the short block byte for byte.
func TestSetupBlockShortConfigSelectsTheShortBlock(t *testing.T) {
	root, env, ctx := blockVariantFixture(t, "short")
	code, _, message := runSetupWrite([]string{"--target", "AGENTS.md", "--no-hooks"}, ctx, env, root)
	if code != 0 {
		t.Fatalf("setup: code=%d message=%q", code, message)
	}
	content, err := os.ReadFile(filepath.Join(root, "AGENTS.md"))
	if err != nil {
		t.Fatal(err)
	}
	if string(content) != setuptext.SetupBlockFor(setuptext.SetupBlockShort) {
		t.Fatalf("the written block is not the configured short variant:\n%s", content)
	}
}

// TestSetupBlockDefaultConfigSelectsTheFullBlock: without the key the write
// path keeps today's behavior — the full block.
func TestSetupBlockDefaultConfigSelectsTheFullBlock(t *testing.T) {
	root, env, _ := setupWriteFixture(t)
	ctx := core.LoadConfig(env, root)
	ctxPtr := &ctx
	code, _, message := runSetupWrite([]string{"--target", "AGENTS.md", "--no-hooks"}, ctxPtr, env, root)
	if code != 0 {
		t.Fatalf("setup: code=%d message=%q", code, message)
	}
	content, err := os.ReadFile(filepath.Join(root, "AGENTS.md"))
	if err != nil {
		t.Fatal(err)
	}
	if string(content) != setuptext.SetupBlock() {
		t.Fatalf("the written block is not the default full variant:\n%s", content)
	}
}

// TestSetupBlockShortConfigPreviewsTheShortBlock: the plan previews the
// configured variant (the short-only wording appears, the full-only one
// does not).
func TestSetupBlockShortConfigPreviewsTheShortBlock(t *testing.T) {
	root, env, ctx := blockVariantFixture(t, "short")
	if err := os.WriteFile(filepath.Join(root, "AGENTS.md"), []byte("# Project\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	code, stdout, message := runPlanResult([]string{"--target", "AGENTS.md", "--no-hooks"}, ctx, env, root)
	if code != 0 || message != "" {
		t.Fatalf("setup --plan: code=%d message=%q", code, message)
	}
	if !strings.Contains(stdout, "soho explain` and `soho config get <key>") {
		t.Fatalf("the plan does not preview the short variant:\n%s", stdout)
	}
	if strings.Contains(stdout, "gets a reviewer before push") {
		t.Fatalf("the plan previews the full variant:\n%s", stdout)
	}
}

// TestSetupBlockDefaultConfigPreviewsTheFullBlock: without the key the plan
// previews the full block (plus its own generated text).
func TestSetupBlockDefaultConfigPreviewsTheFullBlock(t *testing.T) {
	root, env, _ := setupWriteFixture(t)
	ctx := core.LoadConfig(env, root)
	ctxPtr := &ctx
	if err := os.WriteFile(filepath.Join(root, "AGENTS.md"), []byte("# Project\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	code, stdout, message := runPlanResult([]string{"--target", "AGENTS.md", "--no-hooks"}, ctxPtr, env, root)
	if code != 0 || message != "" {
		t.Fatalf("setup --plan: code=%d message=%q", code, message)
	}
	if !strings.Contains(stdout, "gets a reviewer before push") {
		t.Fatalf("the plan does not preview the full variant:\n%s", stdout)
	}
	if strings.Contains(stdout, "soho config get <key>") {
		t.Fatalf("the full preview carries short-only wording:\n%s", stdout)
	}
}

// TestSetupBlockShortConfigDryRunPreviewsTheShortBlock: the --dry-run print
// shows the configured variant — the short wording appears, the full-only
// one does not, and nothing is written.
func TestSetupBlockShortConfigDryRunPreviewsTheShortBlock(t *testing.T) {
	root, env, ctx := blockVariantFixture(t, "short")
	code, stdout, message := runSetupWrite([]string{"--target", "AGENTS.md", "--no-hooks", "--dry-run"}, ctx, env, root)
	if code != 0 {
		t.Fatalf("setup --dry-run: code=%d message=%q", code, message)
	}
	if !strings.Contains(stdout, "soho explain` and `soho config get <key>") {
		t.Fatalf("the dry-run does not preview the short variant:\n%s", stdout)
	}
	if strings.Contains(stdout, "gets a reviewer before push") {
		t.Fatalf("the dry-run previews the full variant:\n%s", stdout)
	}
	if _, err := os.Stat(filepath.Join(root, "AGENTS.md")); !os.IsNotExist(err) {
		t.Fatalf("the dry-run wrote the instruction file: %v", err)
	}
}

// TestSetupBlockUnsupportedValueRefusesBeforeWriting: the write and the plan
// both refuse an unsupported setup.block with exit 2, the message names the
// accepted values, and no instruction file is written.
func TestSetupBlockUnsupportedValueRefusesBeforeWriting(t *testing.T) {
	root, env, ctx := blockVariantFixture(t, "algo")
	agents := filepath.Join(root, "AGENTS.md")
	code, _, message := runSetupWrite([]string{"--target", "AGENTS.md", "--no-hooks"}, ctx, env, root)
	if code != 2 {
		t.Fatalf("write: code=%d, want 2 (message %q)", code, message)
	}
	for _, want := range []string{"setup.block", "full", "short"} {
		if !strings.Contains(message, want) {
			t.Fatalf("write refusal %q lacks %q", message, want)
		}
	}
	if _, err := os.Stat(agents); !os.IsNotExist(err) {
		t.Fatalf("the refused write created %s: %v", agents, err)
	}
	code, _, message = runPlanResult([]string{"--target", "AGENTS.md", "--no-hooks"}, ctx, env, root)
	if code != 2 {
		t.Fatalf("plan: code=%d, want 2 (message %q)", code, message)
	}
	for _, want := range []string{"setup.block", "full", "short"} {
		if !strings.Contains(message, want) {
			t.Fatalf("plan refusal %q lacks %q", message, want)
		}
	}
	if _, err := os.Stat(agents); !os.IsNotExist(err) {
		t.Fatalf("the refused plan created %s: %v", agents, err)
	}
}

// TestSetupSetValidatesTheBlockVariant: setup --set validates setup.block
// through the core entries (decision 1): full previews, an unsupported
// value refuses with exit 2 before any write. --set is a --plan option by
// design (the write path points at `config set`).
func TestSetupSetValidatesTheBlockVariant(t *testing.T) {
	root, env, _ := setupWriteFixture(t)
	ctx := core.LoadConfig(env, root)
	ctxPtr := &ctx
	code, _, message := runPlanResult([]string{"--target", "AGENTS.md", "--no-hooks", "--set", "setup.block", "short"}, ctxPtr, env, root)
	if code != 0 {
		t.Fatalf("setup --plan --set setup.block short: code=%d message=%q", code, message)
	}
	code, _, message = runPlanResult([]string{"--target", "AGENTS.md", "--no-hooks", "--set", "setup.block", "algo"}, ctxPtr, env, root)
	if code != 2 {
		t.Fatalf("setup --plan --set setup.block algo: code=%d, want 2 (message %q)", code, message)
	}
	if !strings.Contains(message, "invalid value") || !strings.Contains(message, "setup.block") {
		t.Fatalf("setup --plan --set setup.block algo: message %q lacks the invalid-value reason", message)
	}
}

// TestSetupPlanPreviewsTheSimulatedBlockVariant: the plan previews the
// variant the simulated configuration selects (review F2): --set, --user-set
// and --session-set apply to the real layers in the write path's load order
// — defaults < user < project < session, with SOHO_SETUP_BLOCK above every
// file (TestLoadConfigPrecedence pins the order: project over user, session
// over project, env over session) — so the preview shows the block the
// write path assembles after the same config and session writes.
func TestSetupPlanPreviewsTheSimulatedBlockVariant(t *testing.T) {
	const shortOnly = "soho explain` and `soho config get <key>"
	const fullOnly = "gets a reviewer before push"
	assertVariant := func(t *testing.T, stdout, want string) {
		t.Helper()
		if want == setuptext.SetupBlockShort {
			if !strings.Contains(stdout, shortOnly) || strings.Contains(stdout, fullOnly) {
				t.Fatalf("the plan does not preview the short variant:\n%s", stdout)
			}
			return
		}
		if !strings.Contains(stdout, fullOnly) || strings.Contains(stdout, shortOnly) {
			t.Fatalf("the plan does not preview the full variant:\n%s", stdout)
		}
	}
	plan := func(t *testing.T, args []string, ctx *core.Config, env platform.Env, root string) string {
		t.Helper()
		code, stdout, message := runPlanResult(append([]string{"--target", "AGENTS.md", "--no-hooks"}, args...), ctx, env, root)
		if code != 0 || message != "" {
			t.Fatalf("setup --plan %v: code=%d message=%q", args, code, message)
		}
		return stdout
	}
	writeTarget := func(t *testing.T, root string) {
		t.Helper()
		if err := os.WriteFile(filepath.Join(root, "AGENTS.md"), []byte("# Project\n"), 0o600); err != nil {
			t.Fatal(err)
		}
	}

	t.Run("full to short with --set", func(t *testing.T) {
		root, env, ctx := blockVariantFixture(t, setuptext.SetupBlockFull)
		writeTarget(t, root)
		assertVariant(t, plan(t, []string{"--set", "setup.block", setuptext.SetupBlockShort}, ctx, env, root), setuptext.SetupBlockShort)
	})
	t.Run("short to full with --set", func(t *testing.T) {
		root, env, ctx := blockVariantFixture(t, setuptext.SetupBlockShort)
		writeTarget(t, root)
		assertVariant(t, plan(t, []string{"--set", "setup.block", setuptext.SetupBlockFull}, ctx, env, root), setuptext.SetupBlockFull)
	})
	t.Run("--user-set simulates the user layer over the defaults", func(t *testing.T) {
		root, env, _ := setupWriteFixture(t)
		ctx := core.LoadConfig(env, root)
		writeTarget(t, root)
		assertVariant(t, plan(t, []string{"--user-set", "setup.block", setuptext.SetupBlockShort}, &ctx, env, root), setuptext.SetupBlockShort)
	})
	t.Run("the project layer beats a --user-set simulation", func(t *testing.T) {
		root, env, ctx := blockVariantFixture(t, setuptext.SetupBlockFull)
		writeTarget(t, root)
		assertVariant(t, plan(t, []string{"--user-set", "setup.block", setuptext.SetupBlockShort}, ctx, env, root), setuptext.SetupBlockFull)
	})
	t.Run("--session-set simulates the session layer", func(t *testing.T) {
		root, env, _ := setupWriteFixture(t)
		env["HERDR_WORKSPACE_ID"] = "fixture-workspace"
		ctx := core.LoadConfig(env, root)
		writeTarget(t, root)
		assertVariant(t, plan(t, []string{"--session-set", "setup.block", setuptext.SetupBlockShort}, &ctx, env, root), setuptext.SetupBlockShort)
	})
	t.Run("a stronger layer pins the value against a weaker simulation", func(t *testing.T) {
		root, env, _ := setupWriteFixture(t)
		env["HERDR_WORKSPACE_ID"] = "fixture-workspace"
		ctx := core.LoadConfig(env, root)
		sessionFile := core.SessionConfPath(&ctx, env, root)
		if sessionFile == "" {
			t.Fatal("the fixture has no session layer to pin the value")
		}
		if err := os.MkdirAll(filepath.Dir(sessionFile), 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(sessionFile, []byte("setup.block="+setuptext.SetupBlockFull+"\n"), 0o600); err != nil {
			t.Fatal(err)
		}
		ctx = core.LoadConfig(env, root)
		writeTarget(t, root)
		// The session layer pins full; the simulated project --set short is
		// weaker and does not change the variant.
		assertVariant(t, plan(t, []string{"--set", "setup.block", setuptext.SetupBlockShort}, &ctx, env, root), setuptext.SetupBlockFull)
	})
	t.Run("SOHO_SETUP_BLOCK wins over every simulated layer", func(t *testing.T) {
		root, env, ctx := blockVariantFixture(t, setuptext.SetupBlockFull)
		env["SOHO_SETUP_BLOCK"] = setuptext.SetupBlockFull
		writeTarget(t, root)
		assertVariant(t, plan(t, []string{"--set", "setup.block", setuptext.SetupBlockShort}, ctx, env, root), setuptext.SetupBlockFull)
	})
	t.Run("an unsupported real value yields to a valid --set override", func(t *testing.T) {
		root, env, ctx := blockVariantFixture(t, "algo")
		writeTarget(t, root)
		assertVariant(t, plan(t, []string{"--set", "setup.block", setuptext.SetupBlockShort}, ctx, env, root), setuptext.SetupBlockShort)
	})
}

// TestSetupPreflightPreviewsTheConfiguredVariant: the preflight preview is
// assembled with the configured variant (the setupPreflight site), so the
// plan and the write agree on the block before anything runs.
func TestSetupPreflightPreviewsTheConfiguredVariant(t *testing.T) {
	root, env, _ := setupWriteFixture(t)
	if err := os.MkdirAll(filepath.Join(root, ".agents"), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(root, ".agents", "soho.conf"), []byte("setup.block=short\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	ctx := core.LoadConfig(env, root)
	before, preview := setupPreflight(root, &ctx, env, root, false, filepath.Join(root, "AGENTS.md"), false, false, false, &setupTracking{})
	if before != nil {
		t.Fatalf("the destination does not exist yet: %v", *before)
	}
	if preview == nil || *preview != setuptext.SetupBlockFor(setuptext.SetupBlockShort) {
		t.Fatalf("the preflight preview is not the configured short variant:\n%v", preview)
	}
}

// TestTrackedClaudeBlockHintFollowsTheVariant: the tracked-file note marks
// the block older only against the configured variant (the trackedClaudeBlock
// site): the current short block draws no hint under setup.block=short, the
// same block is older under the full variant.
func TestTrackedClaudeBlockHintFollowsTheVariant(t *testing.T) {
	root, env, _ := setupWriteFixture(t)
	if err := os.WriteFile(filepath.Join(root, "CLAUDE.md"), []byte("# Project\n\n"+setuptext.SetupBlockFor(setuptext.SetupBlockShort)), 0o600); err != nil {
		t.Fatal(err)
	}
	cmd := exec.Command("git", "-C", root, "add", "CLAUDE.md")
	cmd.Env = env.List()
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("git add: %v: %s", err, out)
	}
	if err := os.MkdirAll(filepath.Join(root, ".agents"), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(root, ".agents", "soho.conf"), []byte("setup.block=short\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	ctxShort := core.LoadConfig(env, root)
	cache := &setupTracking{}
	// The production callers hand trackedClaudeBlock the project root as Git
	// resolves it (platform.ProjectRoot); on macOS t.TempDir sits under the
	// /var symlink and the EvalSymlinks inside the function needs the
	// resolved root, exactly as the refresh sees it.
	projectRoot := platform.ProjectRoot(env, root)
	_, noteShort := trackedClaudeBlock(projectRoot, &ctxShort, env, cache)
	if !strings.Contains(noteShort, "soho block already in") || strings.Contains(noteShort, "its block is older") {
		t.Fatalf("the current short block must not be marked older: %q", noteShort)
	}
	ctxFull := &core.Config{Entries: map[string]core.ConfigEntry{}, Order: []string{}}
	_, noteFull := trackedClaudeBlock(projectRoot, ctxFull, env, cache)
	if !strings.Contains(noteFull, "its block is older") {
		t.Fatalf("the short block under the full variant must be marked older: %q", noteFull)
	}
}

// legacyVariantFixture is the write fixture with setup.block only in a
// former-name project config (.agents/herdr-soho.conf or
// .agents/herdr-agents.conf), the state the name migration moves to
// .agents/soho.conf and reloads the context from (review F2).
func legacyVariantFixture(t *testing.T, legacyName, value string) (string, platform.Env, *core.Config) {
	t.Helper()
	root, env, _ := setupWriteFixture(t)
	if err := os.MkdirAll(filepath.Join(root, ".agents"), 0o700); err != nil {
		t.Fatal(err)
	}
	file := filepath.Join(root, ".agents", legacyName)
	if err := os.WriteFile(file, []byte("setup.block="+value+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	ctx := core.LoadConfig(env, root)
	return root, env, &ctx
}

// TestSetupBlockLegacyConfigMigrationSelectsTheVariant: the write path
// recomputes the block variant after the former-name migration reloaded the
// context and before it writes (review F2): a legacy config holding
// setup.block=short migrates to .agents/soho.conf and the short block is
// what lands, byte for byte. The plan projects the same migration: the
// preview shows the short block while the legacy file stays in place.
func TestSetupBlockLegacyConfigMigrationSelectsTheVariant(t *testing.T) {
	const shortOnly = "soho explain` and `soho config get <key>"
	const fullOnly = "gets a reviewer before push"
	for _, legacyName := range []string{"herdr-soho.conf", "herdr-agents.conf"} {
		t.Run(legacyName+" write", func(t *testing.T) {
			root, env, ctx := legacyVariantFixture(t, legacyName, setuptext.SetupBlockShort)
			legacy := filepath.Join(root, ".agents", legacyName)
			code, _, message := runSetupWrite([]string{"--target", "AGENTS.md", "--no-hooks"}, ctx, env, root)
			if code != 0 {
				t.Fatalf("setup: code=%d message=%q", code, message)
			}
			if _, err := os.Stat(legacy); !os.IsNotExist(err) {
				t.Fatalf("the legacy config was not migrated: %v", err)
			}
			migrated, err := os.ReadFile(filepath.Join(root, ".agents", "soho.conf"))
			if err != nil || string(migrated) != "setup.block="+setuptext.SetupBlockShort+"\n" {
				t.Fatalf("the migrated project config is wrong: %q err=%v", migrated, err)
			}
			content, err := os.ReadFile(filepath.Join(root, "AGENTS.md"))
			if err != nil {
				t.Fatal(err)
			}
			if string(content) != setuptext.SetupBlockFor(setuptext.SetupBlockShort) {
				t.Fatalf("the written block is not the migrated short variant:\n%s", content)
			}
		})
		t.Run(legacyName+" plan", func(t *testing.T) {
			root, env, ctx := legacyVariantFixture(t, legacyName, setuptext.SetupBlockShort)
			if err := os.WriteFile(filepath.Join(root, "AGENTS.md"), []byte("# Project\n"), 0o600); err != nil {
				t.Fatal(err)
			}
			code, stdout, message := runPlanResult([]string{"--target", "AGENTS.md", "--no-hooks"}, ctx, env, root)
			if code != 0 || message != "" {
				t.Fatalf("setup --plan: code=%d message=%q", code, message)
			}
			if !strings.Contains(stdout, shortOnly) {
				t.Fatalf("the plan does not preview the migrated short variant:\n%s", stdout)
			}
			if strings.Contains(stdout, fullOnly) {
				t.Fatalf("the plan previews the full variant although the legacy config selects short:\n%s", stdout)
			}
			if _, err := os.Stat(filepath.Join(root, ".agents", legacyName)); err != nil {
				t.Fatalf("the plan moved the legacy config: %v", err)
			}
			if _, err := os.Stat(filepath.Join(root, ".agents", "soho.conf")); !os.IsNotExist(err) {
				t.Fatalf("the plan created the migrated project config: %v", err)
			}
		})
	}
}

// TestSetupBlockLegacyConfigInvalidValueRefusesBeforeMigration: an
// unsupported setup.block value the former-name migration would bring
// refuses before the migration renames anything (review F2, the brief's
// chosen option): exit 2, the message still says no files were changed,
// and the legacy file, the migrated name and the instruction file are all
// absent-or-untouched. The plan refuses the same value the same way.
func TestSetupBlockLegacyConfigInvalidValueRefusesBeforeMigration(t *testing.T) {
	root, env, ctx := legacyVariantFixture(t, "herdr-soho.conf", "bogus")
	legacy := filepath.Join(root, ".agents", "herdr-soho.conf")
	agents := filepath.Join(root, "AGENTS.md")
	code, _, message := runSetupWrite([]string{"--target", "AGENTS.md", "--no-hooks"}, ctx, env, root)
	if code != 2 {
		t.Fatalf("write: code=%d, want 2 (message %q)", code, message)
	}
	for _, want := range []string{"setup.block", "full", "short", "no files were changed"} {
		if !strings.Contains(message, want) {
			t.Fatalf("write refusal %q lacks %q", message, want)
		}
	}
	if kept, err := os.ReadFile(legacy); err != nil || string(kept) != "setup.block=bogus\n" {
		t.Fatalf("the refused write migrated or touched the legacy config: %q err=%v", kept, err)
	}
	if _, err := os.Stat(filepath.Join(root, ".agents", "soho.conf")); !os.IsNotExist(err) {
		t.Fatalf("the refused write created the migrated project config: %v", err)
	}
	if _, err := os.Stat(agents); !os.IsNotExist(err) {
		t.Fatalf("the refused write created %s: %v", agents, err)
	}
	code, _, message = runPlanResult([]string{"--target", "AGENTS.md", "--no-hooks"}, ctx, env, root)
	if code != 2 {
		t.Fatalf("plan: code=%d, want 2 (message %q)", code, message)
	}
	for _, want := range []string{"setup.block", "full", "short", "no files were changed"} {
		if !strings.Contains(message, want) {
			t.Fatalf("plan refusal %q lacks %q", message, want)
		}
	}
	if kept, err := os.ReadFile(legacy); err != nil || string(kept) != "setup.block=bogus\n" {
		t.Fatalf("the refused plan touched the legacy config: %q err=%v", kept, err)
	}
	if _, err := os.Stat(agents); !os.IsNotExist(err) {
		t.Fatalf("the refused plan created %s: %v", agents, err)
	}
}

// TestSetupBlockKeptLegacyConfigDoesNotRefuse: a former-name config the
// migration keeps in place (its soho name already exists, merge by hand)
// never reaches the configuration: an unsupported value sitting in the kept
// legacy file does not refuse the run, and the write assembles the variant
// the in-place .agents/soho.conf selects (review F2 projection).
func TestSetupBlockKeptLegacyConfigDoesNotRefuse(t *testing.T) {
	root, env, ctx := blockVariantFixture(t, setuptext.SetupBlockShort)
	legacy := filepath.Join(root, ".agents", "herdr-soho.conf")
	if err := os.WriteFile(legacy, []byte("setup.block=bogus\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	code, _, message := runSetupWrite([]string{"--target", "AGENTS.md", "--no-hooks"}, ctx, env, root)
	if code != 0 {
		t.Fatalf("setup: code=%d message=%q", code, message)
	}
	if kept, err := os.ReadFile(legacy); err != nil || string(kept) != "setup.block=bogus\n" {
		t.Fatalf("the kept legacy config changed: %q err=%v", kept, err)
	}
	content, err := os.ReadFile(filepath.Join(root, "AGENTS.md"))
	if err != nil {
		t.Fatal(err)
	}
	if string(content) != setuptext.SetupBlockFor(setuptext.SetupBlockShort) {
		t.Fatalf("the written block is not the soho.conf short variant:\n%s", content)
	}
}

// TestSetupBlockLegacyConfigTouchedPlanAndDryRunProjectTheMigration: a plan
// that touches the project layer (--panes, --set) and a --dry-run preview
// the block the write path assembles after the former-name migration
// (review round 3, F1): with setup.block=short only in a legacy project
// config, each preview shows the short block, and nothing moves.
func TestSetupBlockLegacyConfigTouchedPlanAndDryRunProjectTheMigration(t *testing.T) {
	const shortOnly = "soho explain` and `soho config get <key>"
	for _, legacyName := range []string{"herdr-soho.conf", "herdr-agents.conf"} {
		for _, tc := range []struct {
			name string
			opts []string
			dry  bool
		}{
			{"plan --panes", []string{"--panes", "2"}, false},
			{"plan --set", []string{"--set", "panes", "2"}, false},
			{"dry-run", []string{"--dry-run"}, true},
		} {
			t.Run(legacyName+" "+tc.name, func(t *testing.T) {
				root, env, ctx := legacyVariantFixture(t, legacyName, setuptext.SetupBlockShort)
				args := append([]string{"--target", "AGENTS.md", "--no-hooks"}, tc.opts...)
				var code int
				var out, message string
				if tc.dry {
					code, out, message = runSetupWrite(args, ctx, env, root)
				} else {
					code, out, message = runPlanResult(args, ctx, env, root)
				}
				if code != 0 || !strings.Contains(out, shortOnly) {
					t.Fatalf("preview: code=%d short=%v message=%q", code, strings.Contains(out, shortOnly), message)
				}
				if _, err := os.Stat(filepath.Join(root, ".agents", legacyName)); err != nil {
					t.Fatalf("the preview moved the legacy config: %v", err)
				}
				if _, err := os.Stat(filepath.Join(root, ".agents", "soho.conf")); !os.IsNotExist(err) {
					t.Fatalf("the preview wrote the new config: %v", err)
				}
			})
		}
	}
}
