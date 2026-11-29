package update

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/djalmajr/soho/internal/platform"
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

func TestMarkedBlockPartStates(t *testing.T) {
	t.Run("missing", func(t *testing.T) {
		root := t.TempDir()
		part := MarkedBlockPart(root)
		if part.Name != PartBlock || part.State != StateMissing {
			t.Fatalf("part = %+v, want missing", part)
		}
	})
	t.Run("unchanged", func(t *testing.T) {
		root := t.TempDir()
		writeFile(t, root, "AGENTS.md", "Here is the instructions.\n\n"+setuptext.SetupBlock()+"\n")
		part := MarkedBlockPart(root)
		if part.State != StateUnchanged {
			t.Fatalf("part = %+v, want unchanged", part)
		}
	})
	t.Run("differs", func(t *testing.T) {
		root := t.TempDir()
		writeFile(t, root, "AGENTS.md", "stale block:\n\n<!-- soho:start -->\nstale rules\n<!-- soho:end -->\n")
		part := MarkedBlockPart(root)
		if part.State != StateDiffers {
			t.Fatalf("part = %+v, want differs", part)
		}
	})
}

func TestHooksPartStates(t *testing.T) {
	t.Run("missing", func(t *testing.T) {
		root := t.TempDir()
		part := HooksPart(root)
		if part.State != StateMissing {
			t.Fatalf("part = %+v, want missing", part)
		}
	})
	t.Run("differs", func(t *testing.T) {
		root := t.TempDir()
		writeFile(t, root, ".claude/settings.json", `{"hooks":{"SessionStart":[{"hooks":[{"type":"command","command":"soho hook doctor"}]}]}}`)
		part := HooksPart(root)
		if part.State != StateDiffers {
			t.Fatalf("part = %+v, want differs", part)
		}
	})
	t.Run("unchanged", func(t *testing.T) {
		root := t.TempDir()
		// The writer's own output for an empty file: identical to what
		// setup would write, so the row is unchanged.
		writeFile(t, root, ".claude/settings.json", *setuptext.SettingsHooksResult(nil))
		part := HooksPart(root)
		if part.State != StateUnchanged {
			t.Fatalf("part = %+v, want unchanged", part)
		}
	})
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
		part := MarkedBlockPartFor(filepath.Join(root, "CLAUDE.local.md"))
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
		part := MarkedBlockPartFor(filepath.Join(root, "CLAUDE.local.md"))
		if part.State != StateUnchanged {
			t.Fatalf("part = %+v, want unchanged", part)
		}
	})
	t.Run("differs", func(t *testing.T) {
		root := t.TempDir()
		writeFile(t, root, "CLAUDE.local.md", "stale block:\n\n<!-- soho:start -->\nstale rules\n<!-- soho:end -->\n")
		part := MarkedBlockPartFor(filepath.Join(root, "CLAUDE.local.md"))
		if part.State != StateDiffers {
			t.Fatalf("part = %+v, want differs", part)
		}
	})
	t.Run("refused", func(t *testing.T) {
		root := t.TempDir()
		writeFile(t, root, "CLAUDE.local.md", "<!-- soho:start -->\nno end marker\n")
		part := MarkedBlockPartFor(filepath.Join(root, "CLAUDE.local.md"))
		if part.State != StateRefused {
			t.Fatalf("part = %+v, want refused", part)
		}
	})
}

// TestHooksPartForStates proves the target-aware hooks row reads the
// selected settings file — never the canonical one in local mode — and
// reports the pi extension that the refresh writes.
func TestHooksPartForStates(t *testing.T) {
	t.Run("canonical selects the canonical settings file", func(t *testing.T) {
		root := t.TempDir()
		writeFile(t, root, ".claude/settings.json", *setuptext.SettingsHooksResult(nil))
		writeFile(t, root, ".pi/extensions/soho-inbound.ts", setuptext.PiInboundExtension())
		part := HooksPartFor(root, false)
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
		writeFile(t, root, ".pi/extensions/soho-inbound.ts", setuptext.PiInboundExtension())
		part := HooksPartFor(root, true)
		if part.State != StateUnchanged {
			t.Fatalf("part = %+v, want unchanged", part)
		}
		if strings.Contains(part.Detail, "settings.json") && !strings.Contains(part.Detail, "settings.local.json") {
			t.Fatalf("part.Detail = %q, want the local settings file", part.Detail)
		}
	})
	t.Run("missing pi extension differs", func(t *testing.T) {
		root := t.TempDir()
		writeFile(t, root, ".claude/settings.json", *setuptext.SettingsHooksResult(nil))
		part := HooksPartFor(root, false)
		if part.State != StateDiffers {
			t.Fatalf("part = %+v, want differs", part)
		}
		if !strings.Contains(part.Detail, ".pi/extensions/soho-inbound.ts") {
			t.Fatalf("part.Detail = %q, want the pi extension path", part.Detail)
		}
	})
	t.Run("stale pi extension differs", func(t *testing.T) {
		root := t.TempDir()
		writeFile(t, root, ".pi/extensions/soho-inbound.ts", setuptext.PiInboundMarker+"\n// stale extension\n")
		part := HooksPartFor(root, false)
		if part.State != StateDiffers {
			t.Fatalf("part = %+v, want differs", part)
		}
	})
	t.Run("unmarked pi extension is unchanged", func(t *testing.T) {
		root := t.TempDir()
		writeFile(t, root, ".pi/extensions/soho-inbound.ts", "// project-owned extension\n")
		part := HooksPartFor(root, false)
		if part.State != StateUnchanged {
			t.Fatalf("part = %+v, want unchanged", part)
		}
	})
}
