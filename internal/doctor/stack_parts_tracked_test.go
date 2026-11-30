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
	"github.com/djalmajr/soho/internal/setuptext"
)

// TestDoctorStackPartsLocalTrackedHooksAreNotWarnings proves the doctor's
// hooks row honors --local's tracked-skip: a local-mode project whose
// tracked hook files carry stale hook text gets no hooks warning, because
// the refresh leaves every tracked file as is. The canonical control on the
// same stale files still warns: canonical mode rewrites tracked files.
func TestDoctorStackPartsLocalTrackedHooksAreNotWarnings(t *testing.T) {
	for _, mode := range []string{"local", "canonical"} {
		t.Run(mode, func(t *testing.T) {
			gitBin, err := exec.LookPath("git")
			if err != nil {
				t.Skip("git is required for the tracked-file fixtures")
			}
			root := t.TempDir()
			home := t.TempDir()
			env := platform.Env{
				"HOME":            home,
				"USERPROFILE":     home,
				"XDG_CONFIG_HOME": filepath.Join(home, ".config"),
				"PATH":            filepath.Dir(gitBin),
			}
			git := func(args ...string) {
				t.Helper()
				cmd := exec.Command(gitBin, args...)
				cmd.Env = env.List()
				if out, err := cmd.CombinedOutput(); err != nil {
					t.Fatalf("git %v: %v: %s", args, err, out)
				}
			}
			git("init", "-q", root)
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
			write(".agents/soho.conf", "setup_target="+mode+"\n")
			write("CLAUDE.local.md", "# Project\n\n"+setuptext.SetupBlock())
			settingsRel := ".claude/settings.json"
			if mode == "local" {
				settingsRel = ".claude/settings.local.json"
			} else {
				write("AGENTS.md", "# Project\n\n"+setuptext.SetupBlock())
			}
			write(settingsRel, "{\"hooks\":{}}\n")
			write(".codex/hooks.json", "{\"hooks\":{}}\n")
			write(".pi/extensions/soho-inbound.ts", setuptext.PiInboundExtension()+"\n// stale\n")
			git("-C", root, "add", "-A")
			var out bytes.Buffer
			s := &Say{Out: &out}
			ctx := &core.Config{Entries: map[string]core.ConfigEntry{}, Order: []string{}}
			doctorStackParts(ctx, env, root, s)
			text := out.String()
			t.Logf("mode=%s warnings=%d output=%s", mode, s.Warn, text)
			// The hooks row names the writer's native paths (setup previews
			// join each relation with filepath.FromSlash), so the expected
			// names carry the platform separators. On macOS and Linux
			// FromSlash is the identity.
			codexRel := filepath.FromSlash(".codex/hooks.json")
			piRel := filepath.FromSlash(".pi/extensions/soho-inbound.ts")
			if mode == "local" {
				if s.Warn != 0 {
					t.Errorf("doctor warns about tracked hook files the local refresh leaves as is: %s", text)
				}
				if strings.Contains(text, codexRel) || strings.Contains(text, piRel) {
					t.Errorf("doctor names files the local refresh does not touch: %s", text)
				}
				return
			}
			// Canonical control: the same tracked stale files are rewritten,
			// so the hooks row differs and the doctor warns about them.
			if s.Warn == 0 || !strings.Contains(text, codexRel) {
				t.Errorf("canonical control must warn about the stale hooks the refresh rewrites: warnings=%d output=%s", s.Warn, text)
			}
		})
	}
}
