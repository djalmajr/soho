package cli

import (
	"bytes"
	"path/filepath"
	"strings"
	"testing"

	"github.com/djalmajr/soho/internal/core"
	"github.com/djalmajr/soho/internal/platform"
	"github.com/djalmajr/soho/internal/testutil"
	"github.com/djalmajr/soho/internal/testutil/fakecli"
)

// runEnvRevision runs cmdEnv with the build-info seam set to info and the
// ldflags version set to buildVersion, against a fake git whose log prints
// a different (checkout) HEAD, and returns the full env output.
func runEnvRevision(t *testing.T, info envBuildInfo, buildVersion string) string {
	t.Helper()
	oldVersion, oldRead, oldOut := version, readEnvBuildInfo, platform.Stdout
	var out bytes.Buffer
	platform.Stdout = &out
	t.Cleanup(func() {
		version, readEnvBuildInfo, platform.Stdout = oldVersion, oldRead, oldOut
	})
	version = buildVersion
	readEnvBuildInfo = func() envBuildInfo { return info }

	bin := t.TempDir()
	if _, err := fakecli.Install(t, bin, "git", []fakecli.Rule{{ArgvPrefix: true, Argv: []string{"-C"}, Stdout: "41420268 2026-01-01\n"}}); err != nil {
		t.Fatal(err)
	}
	env := platform.Env{}
	testutil.MergeEnv(env, fakecli.Env(testutil.CleanEnv(t), bin))
	env["PATH"] = bin
	env["HOME"], env["USERPROFILE"] = t.TempDir(), t.TempDir()
	env["XDG_CONFIG_HOME"] = filepath.Join(t.TempDir(), "config")
	env["TMPDIR"] = t.TempDir()
	env["SOHO_SKILL_DIR"] = filepath.Join(t.TempDir(), "skill")

	cmdEnv(&core.Config{Entries: map[string]core.ConfigEntry{}}, env, t.TempDir())
	return out.String()
}

func TestEnvRevisionBuildInfoWinsOverSkillDirGit(t *testing.T) {
	revision := envBuildInfo{revision: "abcdef1234567890abcdef", time: "2026-12-13T10:20:30Z"}

	t.Run("E4 dev build prints the binary revision and date, never the checkout HEAD", func(t *testing.T) {
		out := runEnvRevision(t, revision, "dev")
		if !strings.HasPrefix(out, "soho: abcdef12 2026-12-13\n") || strings.Contains(out, "41420268") {
			t.Fatalf("out=%q, want soho line abcdef12 2026-12-13", out)
		}
	})

	t.Run("E4 release build prints the ldflags version before the revision", func(t *testing.T) {
		out := runEnvRevision(t, revision, "v0.8.3")
		if !strings.HasPrefix(out, "soho: v0.8.3 abcdef12 2026-12-13\n") || strings.Contains(out, "41420268") {
			t.Fatalf("out=%q, want soho line v0.8.3 abcdef12 2026-12-13", out)
		}
	})

	t.Run("E4 a modified build appends (modified)", func(t *testing.T) {
		info := revision
		info.modified = true
		out := runEnvRevision(t, info, "dev")
		if !strings.HasPrefix(out, "soho: abcdef12 2026-12-13 (modified)\n") {
			t.Fatalf("out=%q, want modified soho line", out)
		}
	})

	t.Run("E5 without a build-info revision the skill dir git log runs", func(t *testing.T) {
		out := runEnvRevision(t, envBuildInfo{}, "dev")
		if !strings.HasPrefix(out, "soho: 41420268 2026-01-01\n") {
			t.Fatalf("out=%q, want the git log soho line", out)
		}
	})
}
