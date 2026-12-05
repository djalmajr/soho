package doctor

import (
	"bytes"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/djalmajr/soho/internal/core"
	"github.com/djalmajr/soho/internal/platform"
	setupcmd "github.com/djalmajr/soho/internal/setup"
	"github.com/djalmajr/soho/internal/setuptext"
)

// TestDoctorStackPartsUsesSelectedTarget proves the doctor reads the same
// target the no-migration refresh selects, like update --plan does: a
// configured local project with stale canonical files gets no warning,
// while the canonical control on the same fixture warns for the stale
// block and the stale hooks.
func TestDoctorStackPartsUsesSelectedTarget(t *testing.T) {
	for _, mode := range []string{"local", "canonical"} {
		t.Run(mode, func(t *testing.T) {
			root := t.TempDir()
			gitBin, err := exec.LookPath("git")
			if err != nil {
				t.Skip("git is required")
			}
			if out, err := exec.Command(gitBin, "init", "-q", root).CombinedOutput(); err != nil {
				t.Fatalf("git init: %v: %s", err, out)
			}
			write := func(rel, text string) {
				t.Helper()
				path := filepath.Join(root, filepath.FromSlash(rel))
				if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
					t.Fatal(err)
				}
				if err := os.WriteFile(path, []byte(text), 0o600); err != nil {
					t.Fatal(err)
				}
			}
			write("AGENTS.md", "# Project\n\n<!-- soho:start -->\nstale canonical rules\n<!-- soho:end -->\n")
			write("CLAUDE.local.md", "# Project\n\n"+setuptext.SetupBlock())
			write(".agents/soho.conf", "setup_target="+mode+"\n")
			write(".claude/settings.json", "{\"hooks\":{}}\n")
			if mode == "local" {
				// The local mode owns the local hooks: current local
				// settings, so the selected target is clean.
				write(".claude/settings.local.json", *setuptext.SettingsHooksResult(nil))
			}
			write(".codex/hooks.json", *setuptext.CodexHooksResult(nil))
			write(".pi/extensions/soho-inbound.ts", setuptext.PiInboundExtension())
			if out, err := exec.Command(gitBin, "-C", root, "add", "AGENTS.md", ".agents/soho.conf").CombinedOutput(); err != nil {
				t.Fatalf("git add: %v: %s", err, out)
			}
			home := t.TempDir()
			env := platform.Env{
				"HOME":            home,
				"USERPROFILE":     home,
				"XDG_CONFIG_HOME": filepath.Join(home, ".config"),
				"PATH":            filepath.Dir(gitBin),
			}
			target := setupcmd.RefreshTargetFor(env, root)
			if target.Local != (mode == "local") {
				t.Fatalf("fixture target local=%v, want %v", target.Local, mode == "local")
			}
			var out bytes.Buffer
			s := &Say{Out: &out}
			ctx := &core.Config{Entries: map[string]core.ConfigEntry{}, Order: []string{}}
			doctorStackParts(ctx, env, root, s)
			t.Logf("mode=%s warnings=%d output=%s", mode, s.Warn, out.String())
			if mode == "local" && s.Warn != 0 {
				t.Errorf("doctor reports stale canonical files that the selected local refresh does not own")
			}
			if mode == "canonical" && s.Warn != 2 {
				t.Errorf("canonical control warnings=%d, want 2", s.Warn)
			}
			if mode == "local" && strings.Contains(out.String(), "AGENTS.md") {
				t.Errorf("local doctor output names the untouched canonical block: %s", out.String())
			}
		})
	}
}

// TestDoctorStackPartsShortBlockIsCurrent proves G1 decision 3: the doctor
// block row compares against the configured setup.block variant, so an
// up-to-date short block draws no warning while the same file under the
// full variant would.
func TestDoctorStackPartsShortBlockIsCurrent(t *testing.T) {
	root := t.TempDir()
	gitBin, err := exec.LookPath("git")
	if err != nil {
		t.Skip("git is required")
	}
	if out, err := exec.Command(gitBin, "init", "-q", root).CombinedOutput(); err != nil {
		t.Fatalf("git init: %v: %s", err, out)
	}
	write := func(rel, text string) {
		t.Helper()
		path := filepath.Join(root, filepath.FromSlash(rel))
		if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, []byte(text), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	write(".agents/soho.conf", "setup.block=short\n")
	write("AGENTS.md", "# Project\n\n"+setuptext.SetupBlockFor(setuptext.SetupBlockShort)+"\n")
	write(".claude/settings.json", *setuptext.SettingsHooksResult(nil))
	write(".codex/hooks.json", *setuptext.CodexHooksResult(nil))
	write(".pi/extensions/soho-inbound.ts", setuptext.PiInboundExtension())
	if out, err := exec.Command(gitBin, "-C", root, "add", "-A").CombinedOutput(); err != nil {
		t.Fatalf("git add: %v: %s", err, out)
	}
	home := t.TempDir()
	env := platform.Env{
		"HOME":            home,
		"USERPROFILE":     home,
		"XDG_CONFIG_HOME": filepath.Join(home, ".config"),
		"PATH":            filepath.Dir(gitBin),
	}
	var out bytes.Buffer
	s := &Say{Out: &out}
	ctx := &core.Config{Entries: map[string]core.ConfigEntry{}, Order: []string{}}
	doctorStackParts(ctx, env, root, s)
	t.Logf("warnings=%d output=%s", s.Warn, out.String())
	if strings.Contains(out.String(), "marked block differs") {
		t.Errorf("doctor warns about an up-to-date short block: %s", out.String())
	}
	// The control: the same fixture without the key compares against the
	// full block and warns about the short one.
	write(".agents/soho.conf", "setup_target=canonical\n")
	var out2 bytes.Buffer
	s2 := &Say{Out: &out2}
	doctorStackParts(ctx, env, root, s2)
	if !strings.Contains(out2.String(), "marked block differs") {
		t.Errorf("doctor does not warn about the short block under the full variant: %s", out2.String())
	}
}
