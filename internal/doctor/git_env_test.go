package doctor

// SOH-879 stage 4: the doctor Git probes — doctorGitRun behind the leftover
// warnings, copySetupGitRoot's rev-parse and the copies-pressure identity
// probe — run with the scrubbed environment (gitenv.Scrub, internal/gitenv).
// The fixtures mirror the package's existing ones (leftoverRepoFixture,
// copySetupGitEnv, the copies-pressure listing fixture): two repositories
// under t.TempDir(), the probe pointed at the project one, the hostile
// variants pointing it at the other. An unscrubbed probe answers for the
// other repository: the leftover warning names the other worktree, the
// copy-setup warning looks for lockfiles in the wrong tree, and the
// pressure listing labels the copies by the wrong identity.

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/djalmajr/soho/internal/core"
	"github.com/djalmajr/soho/internal/platform"
)

type gitEnvVariant struct {
	name  string
	setup func(env platform.Env, project, other string)
}

// gitEnvVariants covers the brief's hostile set: the redirect variables
// (GIT_DIR with GIT_WORK_TREE), the config-parameter and config-pair
// injections, and the discovery guard. The clean variant is the control.
func gitEnvVariants() []gitEnvVariant {
	return []gitEnvVariant{
		{name: "clean"},
		{name: "dir-and-work-tree", setup: func(env platform.Env, project, other string) {
			env["GIT_DIR"] = filepath.Join(other, ".git")
			env["GIT_WORK_TREE"] = other
		}},
		{name: "config-parameters", setup: func(env platform.Env, project, other string) {
			env["GIT_CONFIG_PARAMETERS"] = "'core.worktree=" + other + "'"
		}},
		{name: "config-pairs", setup: func(env platform.Env, project, other string) {
			env["GIT_CONFIG_COUNT"] = "1"
			env["GIT_CONFIG_KEY_0"] = "core.worktree"
			env["GIT_CONFIG_VALUE_0"] = other
		}},
		{name: "ceiling", setup: func(env platform.Env, project, other string) {
			env["GIT_CEILING_DIRECTORIES"] = project
		}},
	}
}

// mustEvalSymlinks resolves the fixture path the way the Git probes report
// it (macOS hands t.TempDir back through a symlink).
func mustEvalSymlinks(t *testing.T, path string) string {
	t.Helper()
	resolved, err := filepath.EvalSymlinks(path)
	if err != nil {
		t.Fatal(err)
	}
	return resolved
}

// TestDoctorLeftoversHostileGitEnv: under every inherited hostile
// environment the leftover warning names the project repository's own
// integrated worktree and never the other repository's, which carries an
// equally warnable worktree of its own. The clean variant is the control.
func TestDoctorLeftoversHostileGitEnv(t *testing.T) {
	for _, variant := range gitEnvVariants() {
		t.Run(variant.name, func(t *testing.T) {
			repo, first, _ := leftoverRepoFixture(t)
			other, otherFirst, _ := leftoverRepoFixture(t)
			wt := leftoverWorktree(t, repo, filepath.Dir(repo), "wt-main", first)
			otherWt := leftoverWorktree(t, other, filepath.Dir(other), "wt-other", otherFirst)
			env := leftoverEnv(t)
			if variant.setup != nil {
				variant.setup(env, repo, other)
			}
			var out strings.Builder
			doctorWorktreesWarning(env, repo, &Say{Out: &out})
			got := out.String()
			if !strings.Contains(got, gitWorktreePath(wt)) {
				t.Errorf("the leftover warning does not name the project's own worktree %s:\n%s", gitWorktreePath(wt), got)
			}
			if strings.Contains(got, gitWorktreePath(otherWt)) {
				t.Errorf("the leftover warning names the other repository's worktree %s:\n%s", gitWorktreePath(otherWt), got)
			}
		})
	}
}

// TestDoctorCopySetupHostileGitEnv: under every inherited hostile
// environment the copy-setup warning resolves the project repository's own
// top level — it warns about the lockfile the project carries and stays
// silent about the one only the other repository carries. The clean
// variant is the control.
func TestDoctorCopySetupHostileGitEnv(t *testing.T) {
	ctx := copySetupDoctorCtx(false)
	for _, variant := range gitEnvVariants() {
		t.Run(variant.name+"/project-lockfile", func(t *testing.T) {
			base := t.TempDir()
			project := filepath.Join(base, "projeto")
			other := filepath.Join(base, "other")
			for _, dir := range []string{project, other} {
				if err := os.MkdirAll(dir, 0o700); err != nil {
					t.Fatal(err)
				}
			}
			copySetupGitInit(t, project)
			copySetupGitInit(t, other)
			writeLockfiles(t, project, "package-lock.json")
			env := copySetupGitEnv(t)
			if variant.setup != nil {
				variant.setup(env, project, other)
			}
			got := runCopySetupWarning(ctx, env, project)
			if !strings.Contains(got, copySetupWarningFor("package-lock.json")) {
				t.Errorf("the copy-setup warning is missing under %s:\n%s", variant.name, got)
			}
		})
		t.Run(variant.name+"/other-lockfile", func(t *testing.T) {
			base := t.TempDir()
			project := filepath.Join(base, "projeto")
			other := filepath.Join(base, "other")
			for _, dir := range []string{project, other} {
				if err := os.MkdirAll(dir, 0o700); err != nil {
					t.Fatal(err)
				}
			}
			copySetupGitInit(t, project)
			copySetupGitInit(t, other)
			writeLockfiles(t, other, "package-lock.json")
			env := copySetupGitEnv(t)
			if variant.setup != nil {
				variant.setup(env, project, other)
			}
			got := runCopySetupWarning(ctx, env, project)
			if got != "" {
				t.Errorf("the copy-setup warning names the other repository's lockfile under %s:\n%s", variant.name, got)
			}
		})
	}
}

// TestDoctorCopiesPressureHostileGitEnv: under every inherited hostile
// environment the pressure listing labels each unregistered copy by the
// project repository's own git common-directory identity — the copy marked
// with the project's identity stays "this project", the one marked with the
// other repository's stays "other project". The clean variant is the
// control.
func TestDoctorCopiesPressureHostileGitEnv(t *testing.T) {
	for _, variant := range gitEnvVariants() {
		t.Run(variant.name, func(t *testing.T) {
			env, _ := paneContextFixture(t, doctorFootprintRules())
			base := t.TempDir()
			project := filepath.Join(base, "projeto")
			other := filepath.Join(base, "other")
			for _, dir := range []string{project, other} {
				if err := os.MkdirAll(dir, 0o700); err != nil {
					t.Fatal(err)
				}
			}
			a13Git(t, project, "init", "-q")
			a13Git(t, other, "init", "-q")
			projectCommon := filepath.Join(mustEvalSymlinks(t, project), ".git")
			otherCommon := filepath.Join(mustEvalSymlinks(t, other), ".git")
			parent := t.TempDir()
			tmp := t.TempDir()
			env["TMPDIR"] = tmp
			env["SOHO_COPIES_DIR"] = parent
			env["SOHO_PRESSURE_DISK_FREE_PERCENT"] = "15"
			env["SOHO_PRESSURE_DISK_FREE_MIN_GB"] = "0"
			env["HERDR_WORKSPACE_ID"] = "ws"
			// The identity probe runs the real git, and nothing else.
			env["PATH"] = a13GitOnlyPath(t) + string(os.PathListSeparator) + env.Get("PATH")
			oldDisk, oldDevice := platform.DiskFree, platform.DiskDevice
			t.Cleanup(func() { platform.DiskFree, platform.DiskDevice = oldDisk, oldDevice })
			platform.DiskDevice = func(path string) (string, bool) {
				if strings.HasPrefix(path, parent) || strings.HasPrefix(path, tmp) {
					return "copy", true
				}
				return "state", true
			}
			platform.DiskFree = func(path string) (int64, int64, bool) {
				if path == parent {
					return 1, 100, true
				}
				return 50, 100, true
			}
			mine := filepath.Join(parent, "soho-mutation-mine")
			theirs := filepath.Join(parent, "soho-mutation-theirs")
			for _, p := range []string{mine, theirs} {
				if err := os.MkdirAll(p, 0o700); err != nil {
					t.Fatal(err)
				}
				if err := os.WriteFile(filepath.Join(p, "data"), []byte("x"), 0o600); err != nil {
					t.Fatal(err)
				}
			}
			if err := os.WriteFile(mine+".soho-origin", []byte("project="+projectCommon+"\nsource=/source\ncreated=now\n"), 0o600); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(theirs+".soho-origin", []byte("project="+otherCommon+"\nsource=/source\ncreated=now\n"), 0o600); err != nil {
				t.Fatal(err)
			}
			if variant.setup != nil {
				variant.setup(env, project, other)
			}
			var out strings.Builder
			doctorCopiesPressure(&core.Config{Entries: map[string]core.ConfigEntry{}}, env, project, &Say{Out: &out})
			got := out.String()
			if !strings.Contains(got, mine+"  this project") {
				t.Errorf("the project's copy lost the %q label under %s:\n%s", "this project", variant.name, got)
			}
			if !strings.Contains(got, theirs+"  other project") {
				t.Errorf("the other repository's copy lost the %q label under %s:\n%s", "other project", variant.name, got)
			}
		})
	}
}
