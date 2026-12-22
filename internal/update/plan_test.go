package update

import (
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"sort"
	"strings"
	"testing"

	"github.com/djalmajr/soho/internal/core"
	"github.com/djalmajr/soho/internal/jsonjs"
	"github.com/djalmajr/soho/internal/platform"
	"github.com/djalmajr/soho/internal/setup"
	"github.com/djalmajr/soho/internal/setuptext"
)

var testErr = errors.New("the check could not run")

// homeSkillFor creates the home skill dir and returns it.
func homeSkillFor(t *testing.T, env platform.Env) string {
	t.Helper()
	home := platform.HomeDir(platform.Current(), env)
	dir := filepath.Join(home, ".agents", "skills", "soho")
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	return dir
}

func TestHomeSkillPartStates(t *testing.T) {
	t.Run("missing", func(t *testing.T) {
		env := testUpdateEnv(t, t.TempDir())
		part := HomeSkillPart(env, "v0.3.1-rc.19")
		if part.Name != PartHomeSkill || part.State != StateMissing {
			t.Fatalf("part = %+v, want missing", part)
		}
	})
	t.Run("verified", func(t *testing.T) {
		home := t.TempDir()
		env := testUpdateEnv(t, home)
		dir := homeSkillFor(t, env)
		copyBundle(t, dir)
		part := HomeSkillPart(env, "v0.3.1-rc.19")
		if part.State != StateVerified {
			t.Fatalf("part = %+v, want verified", part)
		}
	})
	t.Run("differs", func(t *testing.T) {
		home := t.TempDir()
		env := testUpdateEnv(t, home)
		dir := homeSkillFor(t, env)
		staleSkillDir(t, dir)
		part := HomeSkillPart(env, "v0.3.1-rc.19")
		if part.State != StateDiffers {
			t.Fatalf("part = %+v, want differs", part)
		}
	})
	t.Run("skipped for a dev build", func(t *testing.T) {
		home := t.TempDir()
		env := testUpdateEnv(t, home)
		dir := homeSkillFor(t, env)
		staleSkillDir(t, dir)
		part := HomeSkillPart(env, "dev")
		if part.State != StateSkipped {
			t.Fatalf("part = %+v, want skipped", part)
		}
	})
}

// writeFile writes a file under root.
func writeFile(t *testing.T, root, rel, content string) {
	t.Helper()
	path := filepath.Join(root, filepath.FromSlash(rel))
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(content), 0o644); err != nil {
		t.Fatal(err)
	}
}

func TestBinaryPartStates(t *testing.T) {
	t.Run("named", func(t *testing.T) {
		part := BinaryPart("v0.3.1-rc.19", "rc", "v0.3.1-rc.18", nil, true)
		if part.State != StateNamed || part.Detail != "v0.3.1-rc.19" {
			t.Fatalf("part = %+v, want named", part)
		}
	})
	t.Run("newer", func(t *testing.T) {
		part := BinaryPart("v0.3.1-rc.19", "rc", "v0.3.1-rc.18", nil, false)
		if part.State != StateNewer {
			t.Fatalf("part = %+v, want newer", part)
		}
	})
	t.Run("same", func(t *testing.T) {
		part := BinaryPart("v0.3.1-rc.18", "rc", "v0.3.1-rc.18", nil, false)
		if part.State != StateSame {
			t.Fatalf("part = %+v, want same", part)
		}
	})
	t.Run("lower", func(t *testing.T) {
		part := BinaryPart("v0.3.0", "stable", "v0.3.1-rc.18", nil, false)
		if part.State != StateLower {
			t.Fatalf("part = %+v, want lower", part)
		}
	})
	t.Run("could-not-resolve", func(t *testing.T) {
		part := BinaryPart("", "rc", "v0.3.1-rc.18", testErr, false)
		if part.State != StateUnresolvable {
			t.Fatalf("part = %+v, want could-not-resolve", part)
		}
	})
}

func TestPluginPartNeverClaimsAVersion(t *testing.T) {
	part := PluginPart("v0.3.1-rc.19")
	if part.State != StateUnknown {
		t.Fatalf("part = %+v, want unknown", part)
	}
	if !strings.Contains(part.Detail, "herdr plugin install djalmajr/soho/plugin --ref v0.3.1-rc.19") {
		t.Fatalf("detail = %q, want the plugin guidance", part.Detail)
	}
	part = PluginPart("")
	if strings.Contains(part.Detail, "--ref v") {
		t.Fatalf("detail = %q, must not claim a version", part.Detail)
	}
}

func TestRenderTextAndJSON(t *testing.T) {
	p := &Plan{
		Mode:            "plan",
		Current:         "v0.3.1-rc.18",
		Channel:         "rc",
		Tag:             "v0.3.1-rc.19",
		UpdateAvailable: true,
		Parts: []Part{
			{Name: PartBinary, State: StateNewer, Detail: "newest rc: v0.3.1-rc.19"},
			{Name: PartHomeSkill, State: StateDiffers, Detail: "/home/x/.agents/skills/soho"},
			{Name: PartBlock, State: StateUnchanged, Detail: "AGENTS.md"},
			{Name: PartHooks, State: StateUnchanged, Detail: ".claude/settings.json"},
			{Name: PartPlugin, State: StateUnknown, Detail: "never auto-installed — herdr plugin install djalmajr/soho/plugin --ref v0.3.1-rc.19"},
		},
	}
	var text strings.Builder
	RenderText(&text, p)
	out := text.String()
	for _, line := range []string{"soho update --plan", "binary", "home skill", "marked block", "hooks", "plugin", "v0.3.1-rc.19"} {
		if !strings.Contains(out, line) {
			t.Fatalf("text output misses %q:\n%s", line, out)
		}
	}
	var jsonBuf strings.Builder
	if err := RenderJSON(&jsonBuf, p); err != nil {
		t.Fatal(err)
	}
	doc := jsonBuf.String()
	if !strings.Contains(doc, `"schema": "1"`) {
		t.Fatalf("json output misses schema 1:\n%s", doc)
	}
	if !strings.Contains(doc, `"update_available": true`) {
		t.Fatalf("json output misses update_available:\n%s", doc)
	}
	if !strings.Contains(doc, `"part": "binary"`) || !strings.Contains(doc, `"part": "home_skill"`) {
		t.Fatalf("json output misses parts:\n%s", doc)
	}
}

// A plan built against a fixture home must never read the real home: the
// row for a missing home dir is computed from the fixture, not the OS.
func TestHomeSkillPartIsFixtureBound(t *testing.T) {
	home := t.TempDir()
	env := testUpdateEnv(t, home)
	part := HomeSkillPart(env, "v0.3.1-rc.19")
	if !strings.HasPrefix(part.Detail, home) {
		t.Fatalf("detail = %q, must be under the fixture home %s", part.Detail, home)
	}
}

func TestHomeSkillPartDevBuildMissingSkips(t *testing.T) {
	// The dev-build check runs before the missing branch, so a dev build with no
	// home skill reports skipped — never missing, never an npx line for a tag
	// that does not exist.
	env := testUpdateEnv(t, t.TempDir())
	part := HomeSkillPart(env, "dev")
	if part.Name != PartHomeSkill || part.State != StateSkipped {
		t.Fatalf("part = %+v, want skipped", part)
	}
}

// TestMarkedBlockPartForStates proves the target-aware block row reads one
// file — never the canonical default — and names that file in the row.
func TestMarkedBlockPartForStates(t *testing.T) {
	t.Run("missing", func(t *testing.T) {
		root := t.TempDir()
		part := MarkedBlockPartFor(filepath.Join(root, "CLAUDE.local.md"), setupBlockCtx(""), platform.Env{})
		if part.Name != PartBlock || part.State != StateMissing {
			t.Fatalf("part = %+v, want missing", part)
		}
		if part.Detail != filepath.Join(root, "CLAUDE.local.md") {
			t.Fatalf("part.Detail = %q, want the selected file", part.Detail)
		}
	})
	t.Run("unchanged", func(t *testing.T) {
		root := t.TempDir()
		writeFile(t, root, "CLAUDE.local.md", "Here is the instructions.\n\n"+setuptext.SetupBlock()+"\n")
		part := MarkedBlockPartFor(filepath.Join(root, "CLAUDE.local.md"), setupBlockCtx(""), platform.Env{})
		if part.State != StateUnchanged {
			t.Fatalf("part = %+v, want unchanged", part)
		}
	})
	t.Run("differs", func(t *testing.T) {
		root := t.TempDir()
		writeFile(t, root, "CLAUDE.local.md", "stale block:\n\n<!-- soho:start -->\nstale rules\n<!-- soho:end -->\n")
		part := MarkedBlockPartFor(filepath.Join(root, "CLAUDE.local.md"), setupBlockCtx(""), platform.Env{})
		if part.State != StateDiffers {
			t.Fatalf("part = %+v, want differs", part)
		}
	})
	t.Run("refused", func(t *testing.T) {
		root := t.TempDir()
		writeFile(t, root, "CLAUDE.local.md", "<!-- soho:start -->\nno end marker\n")
		part := MarkedBlockPartFor(filepath.Join(root, "CLAUDE.local.md"), setupBlockCtx(""), platform.Env{})
		if part.State != StateRefused {
			t.Fatalf("part = %+v, want refused", part)
		}
	})
	// G1: the row compares against the configured setup.block variant; an
	// up-to-date short block reports unchanged, and an unsupported value
	// refuses the row instead of silently comparing against the full block.
	t.Run("short block is unchanged when short is configured", func(t *testing.T) {
		root := t.TempDir()
		writeFile(t, root, "CLAUDE.local.md", "Here is the instructions.\n\n"+setuptext.SetupBlockFor(setuptext.SetupBlockShort)+"\n")
		part := MarkedBlockPartFor(filepath.Join(root, "CLAUDE.local.md"), setupBlockCtx("short"), platform.Env{})
		if part.State != StateUnchanged {
			t.Fatalf("part = %+v, want unchanged", part)
		}
	})
	t.Run("full block differs when short is configured", func(t *testing.T) {
		root := t.TempDir()
		writeFile(t, root, "CLAUDE.local.md", "Here is the instructions.\n\n"+setuptext.SetupBlock()+"\n")
		part := MarkedBlockPartFor(filepath.Join(root, "CLAUDE.local.md"), setupBlockCtx("short"), platform.Env{})
		if part.State != StateDiffers {
			t.Fatalf("part = %+v, want differs", part)
		}
	})
	t.Run("unsupported value refuses the row", func(t *testing.T) {
		root := t.TempDir()
		writeFile(t, root, "CLAUDE.local.md", "Here is the instructions.\n\n"+setuptext.SetupBlock()+"\n")
		part := MarkedBlockPartFor(filepath.Join(root, "CLAUDE.local.md"), setupBlockCtx("algo"), platform.Env{})
		if part.State != StateRefused {
			t.Fatalf("part = %+v, want refused", part)
		}
		for _, want := range []string{"setup.block", "full", "short"} {
			if !strings.Contains(part.Detail, want) {
				t.Fatalf("part.Detail = %q, want it to name %q", part.Detail, want)
			}
		}
	})
}

// setupBlockCtx builds the configuration a block row reads: the setup.block
// entry under its normalized key, or an empty configuration when value is
// empty (the row then falls back to the full variant).
func setupBlockCtx(value string) *core.Config {
	ctx := &core.Config{Entries: map[string]core.ConfigEntry{}, Order: []string{}}
	if value != "" {
		ctx.Entries["setup_block"] = core.ConfigEntry{Value: value, Source: "project"}
		ctx.Order = append(ctx.Order, "setup_block")
	}
	return ctx
}

// settingsWithEvent renders one settings file carrying only the given
// event with the given command, the shape a hand-split install carries.
func settingsWithEvent(event, command string) string {
	hook := jsonjs.O("type", "command", "command", command)
	row := jsonjs.O("hooks", []any{hook})
	hooks := jsonjs.O(event, []any{row})
	return jsonjs.StringifyIndent(jsonjs.O("hooks", hooks), 2) + "\n"
}

// currentCodex writes the current codex hooks file.
func currentCodex(t *testing.T, root string) {
	t.Helper()
	writeFile(t, root, ".codex/hooks.json", *setuptext.CodexHooksResult(nil))
}

// currentPi writes the current pi extension.
func currentPi(t *testing.T, root string) {
	t.Helper()
	writeFile(t, root, ".pi/extensions/soho-inbound.ts", setuptext.PiInboundExtension())
}

// TestHooksPartForStates proves the target-aware hooks row mirrors the
// hooks writer: it reads the selected settings file through the writer's
// own decision, counts every missing selected file as differs (the refresh
// creates it), and reports the pi extension the refresh writes.
func TestHooksPartForStates(t *testing.T) {
	t.Run("canonical selects the canonical settings file", func(t *testing.T) {
		root := t.TempDir()
		writeFile(t, root, ".claude/settings.json", *setuptext.SettingsHooksResult(nil))
		currentCodex(t, root)
		currentPi(t, root)
		part := hooksRow(t, "", root, false)
		if part.State != StateUnchanged {
			t.Fatalf("part = %+v, want unchanged", part)
		}
		if part.Detail != filepath.Join(root, ".claude", "settings.json") {
			t.Fatalf("part.Detail = %q, want the canonical settings file", part.Detail)
		}
	})
	t.Run("local selects the local settings file, never the canonical one", func(t *testing.T) {
		root := t.TempDir()
		writeFile(t, root, ".claude/settings.json", "stale canonical")
		writeFile(t, root, ".claude/settings.local.json", *setuptext.SettingsHooksResult(nil))
		currentCodex(t, root)
		currentPi(t, root)
		part := hooksRow(t, "", root, true)
		if part.State != StateUnchanged {
			t.Fatalf("part = %+v, want unchanged", part)
		}
		if strings.Contains(part.Detail, "settings.json") && !strings.Contains(part.Detail, "settings.local.json") {
			t.Fatalf("part.Detail = %q, want the local settings file", part.Detail)
		}
	})
	t.Run("missing selected settings differs", func(t *testing.T) {
		root := t.TempDir()
		currentCodex(t, root)
		currentPi(t, root)
		part := hooksRow(t, "", root, false)
		if part.State != StateDiffers {
			t.Fatalf("part = %+v, want differs (the refresh creates the file)", part)
		}
		if !strings.Contains(part.Detail, filepath.Join(".claude", "settings.json")) {
			t.Fatalf("part.Detail = %q, want the missing settings file named", part.Detail)
		}
	})
	t.Run("missing local settings differs", func(t *testing.T) {
		root := t.TempDir()
		writeFile(t, root, ".claude/settings.json", "stale canonical")
		currentCodex(t, root)
		currentPi(t, root)
		part := hooksRow(t, "", root, true)
		if part.State != StateDiffers {
			t.Fatalf("part = %+v, want differs (the refresh creates the file)", part)
		}
		if !strings.Contains(part.Detail, filepath.Join(".claude", "settings.local.json")) {
			t.Fatalf("part.Detail = %q, want the missing local settings file named", part.Detail)
		}
	})
	t.Run("missing codex differs", func(t *testing.T) {
		root := t.TempDir()
		writeFile(t, root, ".claude/settings.json", *setuptext.SettingsHooksResult(nil))
		currentPi(t, root)
		part := hooksRow(t, "", root, false)
		if part.State != StateDiffers {
			t.Fatalf("part = %+v, want differs (the refresh creates the file)", part)
		}
		if !strings.Contains(part.Detail, filepath.Join(".codex", "hooks.json")) {
			t.Fatalf("part.Detail = %q, want the missing codex file named", part.Detail)
		}
	})
	t.Run("missing settings and codex name both", func(t *testing.T) {
		root := t.TempDir()
		currentPi(t, root)
		part := hooksRow(t, "", root, false)
		if part.State != StateDiffers {
			t.Fatalf("part = %+v, want differs", part)
		}
		if !strings.Contains(part.Detail, filepath.Join(".claude", "settings.json")) || !strings.Contains(part.Detail, filepath.Join(".codex", "hooks.json")) {
			t.Fatalf("part.Detail = %q, want both missing files named", part.Detail)
		}
	})
	t.Run("canonical split hooks get only the local Stop hook (local reminder, shared doctor)", func(t *testing.T) {
		root := t.TempDir()
		writeFile(t, root, ".claude/settings.json", settingsWithEvent("SessionStart", setuptext.SetupHookDoctor()))
		writeFile(t, root, ".claude/settings.local.json", settingsWithEvent("UserPromptSubmit", setuptext.SetupHookReminder()))
		currentCodex(t, root)
		currentPi(t, root)
		part := hooksRow(t, "", root, false)
		// The refresh leaves the split events alone and adds Stop to the local
		// file, so the row names that file and not the shared one.
		if part.State != StateDiffers || part.Detail != filepath.Join(root, ".claude", "settings.local.json") {
			t.Fatalf("part = %+v, want differs on the local file only", part)
		}
	})
	t.Run("canonical split hooks get only the local Stop hook (local doctor, shared reminder)", func(t *testing.T) {
		root := t.TempDir()
		writeFile(t, root, ".claude/settings.json", settingsWithEvent("UserPromptSubmit", setuptext.SetupHookReminder()))
		writeFile(t, root, ".claude/settings.local.json", settingsWithEvent("SessionStart", setuptext.SetupHookDoctor()))
		currentCodex(t, root)
		currentPi(t, root)
		part := hooksRow(t, "", root, false)
		// The refresh leaves the split events alone and adds Stop to the local
		// file, so the row names that file and not the shared one.
		if part.State != StateDiffers || part.Detail != filepath.Join(root, ".claude", "settings.local.json") {
			t.Fatalf("part = %+v, want differs on the local file only", part)
		}
	})
	t.Run("both events local: shared file untouched", func(t *testing.T) {
		root := t.TempDir()
		writeFile(t, root, ".claude/settings.json", `{"hooks":{}}`+"\n")
		writeFile(t, root, ".claude/settings.local.json", *setuptext.SettingsHooksResult(nil))
		currentCodex(t, root)
		currentPi(t, root)
		part := hooksRow(t, "", root, false)
		if part.State != StateUnchanged {
			t.Fatalf("part = %+v, want unchanged: both events are local, the shared file changes nothing", part)
		}
	})
	t.Run("missing shared file with full local hooks", func(t *testing.T) {
		root := t.TempDir()
		writeFile(t, root, ".claude/settings.local.json", *setuptext.SettingsHooksResult(nil))
		currentCodex(t, root)
		currentPi(t, root)
		part := hooksRow(t, "", root, false)
		if part.State != StateUnchanged {
			t.Fatalf("part = %+v, want unchanged: the missing shared file is not a refusal", part)
		}
		if part.Detail != filepath.Join(root, ".claude", "settings.json") {
			t.Fatalf("part.Detail = %q, want the missing shared file", part.Detail)
		}
	})
	t.Run("unreadable settings refuses", func(t *testing.T) {
		root := t.TempDir()
		writeFile(t, root, ".claude/settings.json", "not json at all")
		currentCodex(t, root)
		currentPi(t, root)
		part := hooksRow(t, "", root, false)
		if part.State != StateRefused {
			t.Fatalf("part = %+v, want refused", part)
		}
		if !strings.Contains(part.Detail, "unreadable or unpaired") {
			t.Fatalf("part.Detail = %q, want the refusal reason", part.Detail)
		}
	})
	t.Run("missing pi extension differs", func(t *testing.T) {
		root := t.TempDir()
		writeFile(t, root, ".claude/settings.json", *setuptext.SettingsHooksResult(nil))
		currentCodex(t, root)
		part := hooksRow(t, "", root, false)
		if part.State != StateDiffers {
			t.Fatalf("part = %+v, want differs", part)
		}
		// The plan reports the writer's native path: the fixture writes the
		// file under the native separators (setup.previewHooksPi joins the
		// slash-form relation with filepath.FromSlash), so the expected path
		// carries them too. On macOS and Linux FromSlash is the identity.
		if !strings.Contains(part.Detail, filepath.FromSlash(".pi/extensions/soho-inbound.ts")) {
			t.Fatalf("part.Detail = %q, want the pi extension path", part.Detail)
		}
	})
	t.Run("stale pi extension differs", func(t *testing.T) {
		root := t.TempDir()
		writeFile(t, root, ".claude/settings.json", *setuptext.SettingsHooksResult(nil))
		currentCodex(t, root)
		writeFile(t, root, ".pi/extensions/soho-inbound.ts", setuptext.PiInboundMarker+"\n// stale extension\n")
		part := hooksRow(t, "", root, false)
		if part.State != StateDiffers {
			t.Fatalf("part = %+v, want differs", part)
		}
	})
	t.Run("unmarked pi extension is unchanged", func(t *testing.T) {
		root := t.TempDir()
		writeFile(t, root, ".claude/settings.json", *setuptext.SettingsHooksResult(nil))
		currentCodex(t, root)
		writeFile(t, root, ".pi/extensions/soho-inbound.ts", "// project-owned extension\n")
		part := hooksRow(t, "", root, false)
		if part.State != StateUnchanged {
			t.Fatalf("part = %+v, want unchanged", part)
		}
	})
}

// hooksEnv is the hermetic fixture env for the hooks row: HOME, USERPROFILE,
// XDG_CONFIG_HOME and TMPDIR point at fixture directories, and PATH holds
// either nothing (git not found) or git's own directory when gitBin names
// one. No global gitignore or global git configuration reaches the fixture:
// every git command it runs uses this env. The gate command itself runs in
// the developer's shell; this env belongs to the fixture.
func hooksEnv(t *testing.T, gitBin string) platform.Env {
	t.Helper()
	home := t.TempDir()
	path := t.TempDir()
	if gitBin != "" {
		path = filepath.Dir(gitBin)
	}
	return platform.Env{
		"HOME":            home,
		"USERPROFILE":     home,
		"XDG_CONFIG_HOME": filepath.Join(home, ".config"),
		"TMPDIR":          t.TempDir(),
		"PATH":            path,
	}
}

// gitIn runs one git command in the fixture env, so what counts as tracked
// is decided without the developer's global configuration.
func gitIn(t *testing.T, env platform.Env, args ...string) {
	t.Helper()
	cmd := exec.Command("git", args...)
	cmd.Env = env.List()
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("git %v: %v: %s", args, err, out)
	}
}

// gitFixtureEnv builds the fixture env and a fresh git repository inside it.
func gitFixtureEnv(t *testing.T, gitBin string) (platform.Env, string) {
	t.Helper()
	env := hooksEnv(t, gitBin)
	root := t.TempDir()
	gitIn(t, env, "init", "-q", root)
	return env, root
}

// hooksRow calls HooksPartFor with its own fixture env and a fresh tracking
// cache — what the plan receives from RefreshTargetFor. gitBin names the
// fixture's git ("" for a PATH that holds none).
func hooksRow(t *testing.T, gitBin, root string, local bool) Part {
	t.Helper()
	return HooksPartFor(hooksEnv(t, gitBin), root, local, &setup.SetupTracking{})
}

// requireGit finds git for the tracking fixtures.
func requireGit(t *testing.T) string {
	t.Helper()
	gitBin, err := exec.LookPath("git")
	if err != nil {
		t.Skip("git is required for the tracked-file fixtures")
	}
	return gitBin
}

// The three stale-but-mergeable hook contents the fixtures stage: the
// refresh would rewrite every one of them if the writer were allowed to.
const staleHookJSON = "{\"hooks\":{}}\n"

func currentLocalSettings() string { return *setuptext.SettingsHooksResult(nil) }

func currentPiText() string { return setuptext.PiInboundExtension() }

func stalePiText() string { return setuptext.PiInboundExtension() + "\n// stale\n" }

var localHookRels = []string{".claude/settings.local.json", ".codex/hooks.json", ".pi/extensions/soho-inbound.ts"}

// localHookFixture writes the local-mode project inside the git fixture:
// stale selected files where asked, current elsewhere, staging exactly the
// listed rels so the rest stay untracked.
func localHookFixture(t *testing.T, env platform.Env, root string, settingsStale, codexStale, piStale bool, staged []string) {
	t.Helper()
	writeFile(t, root, ".agents/soho.conf", "setup_target=local\n")
	settings := currentLocalSettings()
	if settingsStale {
		settings = staleHookJSON
	}
	writeFile(t, root, ".claude/settings.local.json", settings)
	if codexStale {
		writeFile(t, root, ".codex/hooks.json", staleHookJSON)
	} else {
		currentCodex(t, root)
	}
	if piStale {
		writeFile(t, root, ".pi/extensions/soho-inbound.ts", stalePiText())
	} else {
		currentPi(t, root)
	}
	if len(staged) > 0 {
		gitIn(t, env, append([]string{"-C", root, "add", "--"}, staged...)...)
	}
}

// TestHooksPartForLocalTrackedFilesAreSkipped is the F1 fixture: in local
// mode writeHooksSection deliberately leaves a tracked hook file as is
// ("is tracked; --local leaves it as is"), so the plan, the apply table and
// doctor must not call it differs. Before the fix the row re-derived the
// decision from the merge alone and named every file the refresh skips.
func TestHooksPartForLocalTrackedFilesAreSkipped(t *testing.T) {
	gitBin := requireGit(t)
	for _, tc := range []struct {
		name    string
		stale   []string
		tracked []string
	}{
		{name: "settings only", stale: []string{".claude/settings.local.json"}, tracked: []string{".claude/settings.local.json"}},
		{name: "codex only", stale: []string{".codex/hooks.json"}, tracked: []string{".codex/hooks.json"}},
		{name: "pi only", stale: []string{".pi/extensions/soho-inbound.ts"}, tracked: []string{".pi/extensions/soho-inbound.ts"}},
		{name: "all three", stale: localHookRels, tracked: localHookRels},
	} {
		t.Run(tc.name, func(t *testing.T) {
			env, root := gitFixtureEnv(t, gitBin)
			localHookFixture(t, env, root,
				containsRel(tc.stale, ".claude/settings.local.json"),
				containsRel(tc.stale, ".codex/hooks.json"),
				containsRel(tc.stale, ".pi/extensions/soho-inbound.ts"),
				tc.tracked)
			part := HooksPartFor(env, root, true, &setup.SetupTracking{})
			if part.State != StateUnchanged {
				t.Fatalf("state=%s detail=%q, want unchanged: the writer leaves the tracked stale files as is, so the refresh changes nothing", part.State, part.Detail)
			}
			// The unchanged row names the settings file it read (the wording
			// it has always had); it must never name the Codex or pi files.
			if strings.Contains(part.Detail, ".codex") || strings.Contains(part.Detail, ".pi") {
				t.Fatalf("detail=%q names a file the refresh does not touch", part.Detail)
			}
		})
	}
}

func containsRel(rels []string, want string) bool {
	for _, rel := range rels {
		if rel == want {
			return true
		}
	}
	return false
}

// TestHooksPartForUnresolvableTrackingSharesTheSkipBranch proves the
// trackingUnknown edge: a Git lookup that cannot resolve shares --local's
// skip branch (the writer must not rewrite a file it cannot prove
// untracked), and the row agrees with that skip instead of naming the file.
func TestHooksPartForUnresolvableTrackingSharesTheSkipBranch(t *testing.T) {
	t.Run("git not found", func(t *testing.T) {
		gitBin := requireGit(t)
		env, root := gitFixtureEnv(t, gitBin)
		localHookFixture(t, env, root, true, true, true, localHookRels)
		// The row runs with a PATH that holds no git: every status is
		// trackingUnknown, and the hasGitMetadata guard keeps the
		// outside-repository override away from this repository.
		part := HooksPartFor(hooksEnv(t, ""), root, true, &setup.SetupTracking{})
		if part.State != StateUnchanged {
			t.Fatalf("state=%s detail=%q, want unchanged: an unresolvable lookup shares the skip branch the writer takes", part.State, part.Detail)
		}
		if strings.Contains(part.Detail, ".codex") || strings.Contains(part.Detail, ".pi") {
			t.Fatalf("detail=%q names a file the refresh leaves as is", part.Detail)
		}
		// Control with git present: the tracked skip agrees.
		if withGit := HooksPartFor(env, root, true, &setup.SetupTracking{}); withGit.State != part.State || withGit.Detail != part.Detail {
			t.Fatalf("git present state=%s detail=%q differs from git missing state=%s detail=%q", withGit.State, withGit.Detail, part.State, part.Detail)
		}
	})
	t.Run("lookup fails with git present", func(t *testing.T) {
		gitBin := requireGit(t)
		env := hooksEnv(t, gitBin)
		root := t.TempDir()
		// A .git file that points at nothing: the lookup runs git and fails,
		// while hasGitMetadata still sees the metadata, so the status stays
		// trackingUnknown instead of the outside-repository override.
		if err := os.WriteFile(filepath.Join(root, ".git"), []byte("gitdir: /nonexistent-soho-fixture\n"), 0o644); err != nil {
			t.Fatal(err)
		}
		writeFile(t, root, ".agents/soho.conf", "setup_target=local\n")
		writeFile(t, root, ".claude/settings.local.json", staleHookJSON)
		writeFile(t, root, ".codex/hooks.json", staleHookJSON)
		writeFile(t, root, ".pi/extensions/soho-inbound.ts", stalePiText())
		part := HooksPartFor(env, root, true, &setup.SetupTracking{})
		if part.State != StateUnchanged {
			t.Fatalf("state=%s detail=%q, want unchanged: a failed lookup shares the skip branch", part.State, part.Detail)
		}
	})
}

// TestHooksPartForLocalUntrackedRowsUnchangedFromToday is the negative
// control for the skip: untracked stale, missing and unmarked files keep
// exactly the rows the fix must never over-skip into unchanged.
func TestHooksPartForLocalUntrackedRowsUnchangedFromToday(t *testing.T) {
	t.Run("untracked stale still differs", func(t *testing.T) {
		gitBin := requireGit(t)
		env, root := gitFixtureEnv(t, gitBin)
		localHookFixture(t, env, root, true, true, true, nil)
		part := HooksPartFor(env, root, true, &setup.SetupTracking{})
		if part.State != StateDiffers {
			t.Fatalf("state=%s detail=%q, want differs: untracked stale files are written by the refresh", part.State, part.Detail)
		}
		for _, rel := range localHookRels {
			if !strings.Contains(part.Detail, filepath.FromSlash(rel)) {
				t.Fatalf("detail=%q misses %s", part.Detail, rel)
			}
		}
	})
	t.Run("untracked current stays unchanged", func(t *testing.T) {
		gitBin := requireGit(t)
		env, root := gitFixtureEnv(t, gitBin)
		localHookFixture(t, env, root, false, false, false, nil)
		if part := HooksPartFor(env, root, true, &setup.SetupTracking{}); part.State != StateUnchanged {
			t.Fatalf("state=%s detail=%q, want unchanged", part.State, part.Detail)
		}
	})
	t.Run("missing pi still differs in a git repo", func(t *testing.T) {
		gitBin := requireGit(t)
		env, root := gitFixtureEnv(t, gitBin)
		localHookFixture(t, env, root, false, false, false, nil)
		if err := os.RemoveAll(filepath.Join(root, ".pi")); err != nil {
			t.Fatal(err)
		}
		part := HooksPartFor(env, root, true, &setup.SetupTracking{})
		if part.State != StateDiffers || !strings.Contains(part.Detail, filepath.FromSlash(".pi/extensions/soho-inbound.ts")) {
			t.Fatalf("state=%s detail=%q, want differs naming the missing extension", part.State, part.Detail)
		}
	})
	t.Run("unmarked pi still unchanged", func(t *testing.T) {
		gitBin := requireGit(t)
		env, root := gitFixtureEnv(t, gitBin)
		localHookFixture(t, env, root, false, false, false, nil)
		writeFile(t, root, ".pi/extensions/soho-inbound.ts", "// project-owned extension\n")
		if part := HooksPartFor(env, root, true, &setup.SetupTracking{}); part.State != StateUnchanged {
			t.Fatalf("state=%s detail=%q, want unchanged: the writer leaves the unmarked extension untouched", part.State, part.Detail)
		}
	})
}

// TestHooksPartForCanonicalTrackedFilesStillDiffer proves canonical mode has
// no tracked skip: the canonical refresh rewrites tracked stale files (with
// its tracked-file warning), so the row keeps naming them, exactly as the
// rows before the fix did. The canonical local split of the first round is
// kept by the split sub-cases of TestHooksPartForStates.
func TestHooksPartForCanonicalTrackedFilesStillDiffer(t *testing.T) {
	gitBin := requireGit(t)
	env, root := gitFixtureEnv(t, gitBin)
	writeFile(t, root, "AGENTS.md", "# Project\n\n"+setuptext.SetupBlock())
	writeFile(t, root, ".claude/settings.json", staleHookJSON)
	writeFile(t, root, ".codex/hooks.json", staleHookJSON)
	writeFile(t, root, ".pi/extensions/soho-inbound.ts", stalePiText())
	gitIn(t, env, "-C", root, "add", "--", "AGENTS.md", ".claude/settings.json", ".codex/hooks.json", ".pi/extensions/soho-inbound.ts")
	part := HooksPartFor(env, root, false, &setup.SetupTracking{})
	if part.State != StateDiffers {
		t.Fatalf("state=%s detail=%q, want differs: canonical mode has no tracked skip", part.State, part.Detail)
	}
	for _, rel := range []string{".claude/settings.json", ".codex/hooks.json", ".pi/extensions/soho-inbound.ts"} {
		if !strings.Contains(part.Detail, filepath.FromSlash(rel)) {
			t.Fatalf("detail=%q misses %s", part.Detail, rel)
		}
	}
}

// refreshEquivalenceFixture builds one equivalence fixture: the hook files
// it writes ("" leaves the file absent) and the rels git stages. In local
// mode the staged ".claude/settings.json" names the selected local file.
type refreshEquivalenceFixture struct {
	settings      string
	localSettings string // .claude/settings.local.json for the canonical split
	codex         string
	pi            string
	agents        bool // write a current canonical AGENTS.md block
	staged        []string
}

func (f refreshEquivalenceFixture) build(t *testing.T, env platform.Env, root string, local bool) {
	t.Helper()
	settingsRel := ".claude/settings.json"
	if local {
		settingsRel = ".claude/settings.local.json"
		writeFile(t, root, ".agents/soho.conf", "setup_target=local\n")
	} else {
		writeFile(t, root, "AGENTS.md", "# Project\n\n"+setuptext.SetupBlock())
	}
	if f.settings != "" {
		writeFile(t, root, settingsRel, f.settings)
	}
	if f.localSettings != "" {
		writeFile(t, root, ".claude/settings.local.json", f.localSettings)
	}
	if f.codex != "" {
		writeFile(t, root, ".codex/hooks.json", f.codex)
	}
	if f.pi != "" {
		writeFile(t, root, ".pi/extensions/soho-inbound.ts", f.pi)
	}
	var toAdd []string
	if f.agents {
		toAdd = append(toAdd, "AGENTS.md")
	}
	for _, rel := range f.staged {
		if rel == ".claude/settings.json" && local {
			rel = ".claude/settings.local.json"
		}
		toAdd = append(toAdd, rel)
	}
	if len(toAdd) > 0 {
		gitIn(t, env, append([]string{"-C", root, "add", "--"}, toAdd...)...)
	}
}

// TestHooksRowEqualsRefreshChanges is the class equivalence proof: on every
// fixture the brief names, the files the row calls differs are exactly the
// files a real refresh then changes, compared by content before and after.
// The row is the pre-refresh HooksPartFor; the refresh is the same no-
// migration entry point update --all --project runs.
func TestHooksRowEqualsRefreshChanges(t *testing.T) {
	gitBin := requireGit(t)
	splitShared := settingsWithEvent("UserPromptSubmit", setuptext.SetupHookReminder())
	splitLocal := settingsWithEvent("SessionStart", setuptext.SetupHookDoctor())
	missing := "\x00absent"
	for _, tc := range []struct {
		name   string
		local  bool
		gitRun bool // false: neither the row nor the refresh sees git
		fix    refreshEquivalenceFixture
	}{
		{name: "local settings tracked", local: true, gitRun: true, fix: refreshEquivalenceFixture{settings: staleHookJSON, codex: *setuptext.CodexHooksResult(nil), pi: currentPiText(), staged: []string{".claude/settings.json"}}},
		{name: "local codex tracked", local: true, gitRun: true, fix: refreshEquivalenceFixture{settings: currentLocalSettings(), codex: staleHookJSON, pi: currentPiText(), staged: []string{".codex/hooks.json"}}},
		{name: "local pi tracked", local: true, gitRun: true, fix: refreshEquivalenceFixture{settings: currentLocalSettings(), codex: *setuptext.CodexHooksResult(nil), pi: stalePiText(), staged: []string{".pi/extensions/soho-inbound.ts"}}},
		{name: "local all tracked", local: true, gitRun: true, fix: refreshEquivalenceFixture{settings: staleHookJSON, codex: staleHookJSON, pi: stalePiText(), staged: localHookRels}},
		{name: "local unresolvable tracking", local: true, gitRun: false, fix: refreshEquivalenceFixture{settings: staleHookJSON, codex: staleHookJSON, pi: stalePiText(), staged: localHookRels}},
		{name: "local untracked stale", local: true, gitRun: true, fix: refreshEquivalenceFixture{settings: staleHookJSON, codex: staleHookJSON, pi: stalePiText()}},
		{name: "local untracked current", local: true, gitRun: true, fix: refreshEquivalenceFixture{settings: currentLocalSettings(), codex: *setuptext.CodexHooksResult(nil), pi: currentPiText()}},
		{name: "local unmarked pi", local: true, gitRun: true, fix: refreshEquivalenceFixture{settings: currentLocalSettings(), codex: *setuptext.CodexHooksResult(nil), pi: "// project-owned extension\n"}},
		{name: "local missing pi", local: true, gitRun: true, fix: refreshEquivalenceFixture{settings: currentLocalSettings(), codex: *setuptext.CodexHooksResult(nil)}},
		{name: "canonical tracked stale", local: false, gitRun: true, fix: refreshEquivalenceFixture{settings: staleHookJSON, codex: staleHookJSON, pi: stalePiText(), agents: true, staged: []string{".claude/settings.json", ".codex/hooks.json", ".pi/extensions/soho-inbound.ts"}}},
		{name: "canonical local split", local: false, gitRun: true, fix: refreshEquivalenceFixture{settings: splitShared, localSettings: splitLocal, codex: *setuptext.CodexHooksResult(nil), pi: currentPiText(), agents: true, staged: []string{".claude/settings.json", ".codex/hooks.json", ".pi/extensions/soho-inbound.ts"}}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			env, root := gitFixtureEnv(t, gitBin)
			tc.fix.build(t, env, root, tc.local)
			runEnv := env
			if !tc.gitRun {
				runEnv = hooksEnv(t, "")
			}
			row := HooksPartFor(runEnv, root, tc.local, &setup.SetupTracking{})
			var named []string
			switch row.State {
			case StateDiffers:
				for _, p := range strings.Split(row.Detail, ", ") {
					short, err := filepath.Rel(root, p)
					if err != nil {
						t.Fatalf("row names %q outside the fixture: %v", p, err)
					}
					named = append(named, filepath.ToSlash(short))
				}
			case StateUnchanged:
			default:
				t.Fatalf("row state=%s detail=%q: this fixture must resolve to differs or unchanged", row.State, row.Detail)
			}
			rels := []string{".claude/settings.json", ".codex/hooks.json", ".pi/extensions/soho-inbound.ts"}
			if tc.local {
				rels[0] = ".claude/settings.local.json"
			} else {
				rels = append(rels, ".claude/settings.local.json")
			}
			before := map[string]string{}
			for _, r := range rels {
				data, err := os.ReadFile(filepath.Join(root, filepath.FromSlash(r)))
				if err != nil {
					if !os.IsNotExist(err) {
						t.Fatal(err)
					}
					before[r] = missing
					continue
				}
				before[r] = string(data)
			}
			oldOut, oldErr := platform.Stdout, platform.Stderr
			var out, errOut strings.Builder
			platform.Stdout, platform.Stderr = &out, &errOut
			setup.CmdSetupNoMigration(runEnv, root)
			platform.Stdout, platform.Stderr = oldOut, oldErr
			var changed []string
			for _, r := range rels {
				data, err := os.ReadFile(filepath.Join(root, filepath.FromSlash(r)))
				if err != nil {
					if !os.IsNotExist(err) {
						t.Fatal(err)
					}
					if before[r] != missing {
						changed = append(changed, r)
					}
					continue
				}
				if string(data) != before[r] {
					changed = append(changed, r)
				}
			}
			sort.Strings(named)
			sort.Strings(changed)
			if strings.Join(named, ",") != strings.Join(changed, ",") {
				t.Fatalf("row differs set %v != files the refresh changed %v\nrefresh stdout:\n%s\nstderr:\n%s", named, changed, out.String(), errOut.String())
			}
		})
	}
}
