package doctor

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/djalmajr/soho/internal/core"
	"github.com/djalmajr/soho/internal/platform"
)

func copySetupWarningFor(found string) string {
	return "mutation copies of this project will lack its installed dependencies (found " + found + "); set copy.setup in .agents/soho.conf (for example the install command) or use mutation-copy --link"
}

func copySetupDoctorCtx(withKey bool) *core.Config {
	ctx := &core.Config{Entries: map[string]core.ConfigEntry{}}
	if withKey {
		ctx.Entries["copy_setup"] = core.ConfigEntry{Value: "npm ci", Source: "project"}
		ctx.Layers = []core.ConfigLayer{{
			Source: "project",
			Entries: map[string]core.ConfigEntry{
				"copy_setup": {Value: "npm ci", Source: "project"},
			},
		}}
	}
	return ctx
}

func writeLockfiles(t *testing.T, root string, names ...string) {
	t.Helper()
	for _, name := range names {
		if err := os.WriteFile(filepath.Join(root, name), []byte("{}\n"), 0o600); err != nil {
			t.Fatal(err)
		}
	}
}

// copySetupGitEnv puts only the system git on PATH, so the warning's
// status-checked `git rev-parse` finds it while nothing else leaks in.
func copySetupGitEnv(t *testing.T) platform.Env {
	t.Helper()
	return platform.Env{"PATH": a13GitOnlyPath(t)}
}

func copySetupGitInit(t *testing.T, root string) {
	t.Helper()
	a13Git(t, root, "init", "-q")
}

func runCopySetupWarning(ctx *core.Config, env platform.Env, root string) string {
	var out strings.Builder
	s := &Say{Out: &out}
	doctorCopySetupWarning(ctx, env, root, s)
	return out.String()
}

func TestCopySetupLockfileWarningPackageLock(t *testing.T) {
	root := t.TempDir()
	copySetupGitInit(t, root)
	writeLockfiles(t, root, "package-lock.json")
	got := runCopySetupWarning(copySetupDoctorCtx(false), copySetupGitEnv(t), root)
	want := "warn   " + copySetupWarningFor("package-lock.json") + "\n"
	if got != want {
		t.Fatalf("warning=%q want %q", got, want)
	}
}

func TestCopySetupLockfileWarningFirstInOrder(t *testing.T) {
	root := t.TempDir()
	copySetupGitInit(t, root)
	writeLockfiles(t, root, "yarn.lock", "bun.lock")
	got := runCopySetupWarning(copySetupDoctorCtx(false), copySetupGitEnv(t), root)
	want := "warn   " + copySetupWarningFor("bun.lock") + "\n"
	if got != want {
		t.Fatalf("warning=%q want %q", got, want)
	}
}

func TestCopySetupLockfileWarningKeySetIsSilent(t *testing.T) {
	root := t.TempDir()
	copySetupGitInit(t, root)
	writeLockfiles(t, root, "package-lock.json")
	if got := runCopySetupWarning(copySetupDoctorCtx(true), copySetupGitEnv(t), root); got != "" {
		t.Fatalf("key set warned: %q", got)
	}
}

func TestCopySetupLockfileWarningNoLockfileIsSilent(t *testing.T) {
	root := t.TempDir()
	copySetupGitInit(t, root)
	if got := runCopySetupWarning(copySetupDoctorCtx(false), copySetupGitEnv(t), root); got != "" {
		t.Fatalf("no lockfile warned: %q", got)
	}
}

func TestCopySetupOutsideGitProjectIsSilent(t *testing.T) {
	env := copySetupGitEnv(t)
	root := t.TempDir()
	writeLockfiles(t, root, "package-lock.json")
	if got := runCopySetupWarning(copySetupDoctorCtx(false), env, root); got != "" {
		t.Fatalf("outside a git project warned: %q", got)
	}
	copySetupGitInit(t, root)
	got := runCopySetupWarning(copySetupDoctorCtx(false), env, root)
	want := "warn   " + copySetupWarningFor("package-lock.json") + "\n"
	if got != want {
		t.Fatalf("inside a git project: warning=%q want %q", got, want)
	}
}

func TestCopySetupDoctorCheckWiring(t *testing.T) {
	env, root, ctx := copiesDirConfigFixture(t, "", "")
	copySetupGitInit(t, root)
	env["PATH"] = env["PATH"] + string(filepath.ListSeparator) + a13GitOnlyPath(t)
	writeLockfiles(t, root, "package-lock.json")
	got := doctorCheckLayers(t, &ctx, env, root)
	want := "warn   " + copySetupWarningFor("package-lock.json") + "\n"
	if n := strings.Count(got, want); n != 1 {
		t.Fatalf("doctor wiring: warning count=%d want 1:\n%s", n, got)
	}
}
