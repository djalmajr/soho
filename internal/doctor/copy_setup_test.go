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

func runCopySetupWarning(ctx *core.Config, root string) string {
	var out strings.Builder
	s := &Say{Out: &out}
	doctorCopySetupWarning(ctx, platform.Env{}, root, s)
	return out.String()
}

func TestCopySetupLockfileWarningPackageLock(t *testing.T) {
	root := t.TempDir()
	writeLockfiles(t, root, "package-lock.json")
	got := runCopySetupWarning(copySetupDoctorCtx(false), root)
	want := "warn   " + copySetupWarningFor("package-lock.json") + "\n"
	if got != want {
		t.Fatalf("warning=%q want %q", got, want)
	}
}

func TestCopySetupLockfileWarningFirstInOrder(t *testing.T) {
	root := t.TempDir()
	writeLockfiles(t, root, "yarn.lock", "bun.lock")
	got := runCopySetupWarning(copySetupDoctorCtx(false), root)
	want := "warn   " + copySetupWarningFor("bun.lock") + "\n"
	if got != want {
		t.Fatalf("warning=%q want %q", got, want)
	}
}

func TestCopySetupLockfileWarningKeySetIsSilent(t *testing.T) {
	root := t.TempDir()
	writeLockfiles(t, root, "package-lock.json")
	if got := runCopySetupWarning(copySetupDoctorCtx(true), root); got != "" {
		t.Fatalf("key set warned: %q", got)
	}
}

func TestCopySetupLockfileWarningNoLockfileIsSilent(t *testing.T) {
	root := t.TempDir()
	if got := runCopySetupWarning(copySetupDoctorCtx(false), root); got != "" {
		t.Fatalf("no lockfile warned: %q", got)
	}
}

func TestCopySetupDoctorCheckWiring(t *testing.T) {
	env, root, ctx := copiesDirConfigFixture(t, "", "")
	writeLockfiles(t, root, "package-lock.json")
	got := doctorCheckLayers(t, &ctx, env, root)
	want := "warn   " + copySetupWarningFor("package-lock.json") + "\n"
	if n := strings.Count(got, want); n != 1 {
		t.Fatalf("doctor wiring: warning count=%d want 1:\n%s", n, got)
	}
}
