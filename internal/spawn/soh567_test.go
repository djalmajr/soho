package spawn

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/djalmajr/soho/internal/core"
	"github.com/djalmajr/soho/internal/platform"
)

// soh567Load writes the given user and project layers into a fresh spawn
// fixture and loads them through the real loader, so layer presence (not
// just the merged entries) is what ConfigNativeArgs sees.
func soh567Load(t *testing.T, user, project string) (platform.Env, string, *core.Config) {
	t.Helper()
	f := newSpawnFixture(t, nil)
	if user != "" {
		userFile := platform.UserConfigPath(platform.Current(), f.env)
		if err := os.MkdirAll(filepath.Dir(userFile), 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(userFile, []byte(user), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	if project != "" {
		projectFile := filepath.Join(f.cwd, ".agents", "soho.conf")
		if err := os.MkdirAll(filepath.Dir(projectFile), 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(projectFile, []byte(project), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	ctx := core.LoadConfig(f.env, f.cwd)
	return f.env, f.cwd, &ctx
}

// SOH-567 correction (review decision 4): a present-but-empty
// role.<role>.args stops inheritance from lane.<name>.args, and a
// present-but-empty lane.<name>.args stops inheritance from args.<kind>.
// Non-empty scoped args keep combining with args.<kind> as before.
func TestSoh567EmptyScopedArgsStopFallback(t *testing.T) {
	t.Run("empty role args passes no args over lane and kind", func(t *testing.T) {
		env, cwd, ctx := soh567Load(t,
			"args.claude=--user-kind\nrole.implementer.args=--user-role\n",
			"lane.build.kind=claude\nlane.build.args=--x\nrole.implementer.args=\n")
		if got := ConfigNativeArgs("claude", "build", "implementer", ctx, env, cwd, nil); got != "" {
			t.Fatalf("empty role args = %q, want no args (lane --x and user kind args must not leak)", got)
		}
	})

	t.Run("empty lane args passes no kind args", func(t *testing.T) {
		env, cwd, ctx := soh567Load(t,
			"args.claude=--user-kind\n",
			"lane.build.kind=claude\nlane.build.args=\n")
		if got := ConfigNativeArgs("claude", "build", "implementer", ctx, env, cwd, nil); got != "" {
			t.Fatalf("empty lane args = %q, want no args (user kind args must not leak)", got)
		}
	})

	t.Run("non-empty lane args still combine with kind args", func(t *testing.T) {
		env, cwd, ctx := soh567Load(t,
			"args.claude=--kind\n",
			"lane.build.kind=claude\nlane.build.args=--lane\n")
		if got := ConfigNativeArgs("claude", "build", "implementer", ctx, env, cwd, nil); got != "--kind --lane" {
			t.Fatalf("lane args = %q, want %q", got, "--kind --lane")
		}
	})

	t.Run("non-empty role args still combine with kind args and replace lane", func(t *testing.T) {
		env, cwd, ctx := soh567Load(t,
			"args.claude=--kind\n",
			"lane.build.kind=claude\nlane.build.args=--lane\nrole.implementer.kind=claude\nrole.implementer.args=--role\n")
		if got := ConfigNativeArgs("claude", "build", "implementer", ctx, env, cwd, nil); got != "--kind --role" {
			t.Fatalf("role args = %q, want %q", got, "--kind --role")
		}
	})

	t.Run("absent scoped args keep the lane fallback", func(t *testing.T) {
		env, cwd, ctx := soh567Load(t,
			"args.claude=--kind\n",
			"lane.build.kind=claude\nlane.build.args=--lane\n")
		if got := ConfigNativeArgs("claude", "build", "worker", ctx, env, cwd, nil); got != "--kind --lane" {
			t.Fatalf("absent role args = %q, want the lane fallback %q", got, "--kind --lane")
		}
	})
}
