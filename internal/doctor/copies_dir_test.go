package doctor

import (
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"

	"github.com/djalmajr/soho/internal/core"
	"github.com/djalmajr/soho/internal/platform"
)

func TestDoctorCopiesDirWorldWritable(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("Unix mode bits required")
	}
	env, root := paneContextFixture(t, doctorFootprintRules())
	tmp := t.TempDir()
	if err := os.Chmod(tmp, os.ModeSticky|0777); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.Chmod(tmp, 0700) })
	env["TMPDIR"] = tmp
	want := fmt.Sprintf("TMPDIR %s is world-writable (mode 1777): mutation copies there can fail a project's trusted-path checks; set copies_dir to a private directory, for example ~/.cache/soho/copies", tmp)
	got := doctorCheckOutput(t, env, root)
	if strings.Count(got, want) != 1 {
		t.Fatalf("warning missing or duplicated: %s", got)
	}
	env["SOHO_COPIES_DIR"] = t.TempDir()
	if got = doctorCheckOutput(t, env, root); strings.Contains(got, "is world-writable") {
		t.Fatalf("configured dir warned: %s", got)
	}
	delete(env, "SOHO_COPIES_DIR")
	if err := os.Chmod(tmp, 0700); err != nil {
		t.Fatal(err)
	}
	if got = doctorCheckOutput(t, env, root); strings.Contains(got, "is world-writable") {
		t.Fatalf("private tmp warned: %s", got)
	}
}

// An unset TMPDIR falls back to the system default (/tmp on Linux, mode
// 1777): that is every Linux user's normal setup, so it stays quiet even
// when the default directory is world-writable.
func TestDoctorCopiesDirUnsetTMPDIRIsQuiet(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("Unix mode bits required")
	}
	env, root := paneContextFixture(t, doctorFootprintRules())
	shared := t.TempDir()
	if err := os.Chmod(shared, os.ModeSticky|0777); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.Chmod(shared, 0700) })
	// The process default (os.TempDir) points at the world-writable
	// directory; the doctor's environment names no TMPDIR.
	t.Setenv("TMPDIR", shared)
	delete(env, "TMPDIR")
	if got := doctorCheckOutput(t, env, root); strings.Contains(got, "is world-writable") {
		t.Fatalf("an unset TMPDIR warned: %s", got)
	}
}

// copies_dir is a machine setting: copies land outside the repository, so a
// value that only the project file sets dies with the checkout. The doctor
// says so once, and only then (SOH-448).
const copiesDirUserWarning = "warn   copies_dir is a machine setting; set it with --user so workers in other repositories use it too (soho config set copies_dir <path> --user)"

// copiesDirConfigFixture writes the project and user config files (an empty
// string leaves that file out) and returns the config loaded from them, so
// the test exercises the same layers `soho doctor` reads.
func copiesDirConfigFixture(t *testing.T, project, user string) (platform.Env, string, core.Config) {
	t.Helper()
	env, root := paneContextFixture(t, doctorFootprintRules())
	// The user file is the fixture's own: never the machine's.
	env["XDG_CONFIG_HOME"] = filepath.Join(root, "xdg")
	delete(env, "TMPDIR")
	delete(env, "SOHO_COPIES_DIR")
	if project != "" {
		dir := filepath.Join(root, ".agents")
		if err := os.MkdirAll(dir, 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(dir, "soho.conf"), []byte(project), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	if user != "" {
		file := core.EffectiveUserConfigFile(platform.Current(), env, core.UserSelection{})
		if err := os.MkdirAll(filepath.Dir(file), 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(file, []byte(user), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	if file := core.ProjectConfigFileUsed(env, root); project != "" && !strings.HasSuffix(file, filepath.Join(".agents", "soho.conf")) {
		t.Fatalf("project layer reads %q, not the fixture's file", file)
	}
	if file := core.EffectiveUserConfigFile(platform.Current(), env, core.UserSelection{}); user != "" {
		if _, err := os.Stat(file); err != nil {
			t.Fatalf("user layer reads %q: %v", file, err)
		}
	}
	return env, root, core.LoadConfig(env, root)
}

func doctorCheckLayers(t *testing.T, ctx *core.Config, env platform.Env, root string) string {
	t.Helper()
	var out strings.Builder
	DoctorCheck(ctx, env, root, &out)
	return out.String()
}

func TestDoctorCopiesDirProjectOnlyWarnsToUseUser(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "copies")
	env, root, ctx := copiesDirConfigFixture(t, "copies_dir="+dir+"\n", "")
	got := doctorCheckLayers(t, &ctx, env, root)
	if n := strings.Count(got, copiesDirUserWarning); n != 1 {
		t.Fatalf("warning count=%d, want 1: %s", n, got)
	}
}

func TestDoctorCopiesDirUserOnlyIsSilent(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "copies")
	env, root, ctx := copiesDirConfigFixture(t, "", "copies_dir="+dir+"\n")
	if got := doctorCheckLayers(t, &ctx, env, root); strings.Contains(got, copiesDirUserWarning) {
		t.Fatalf("a user-file copies_dir warned: %s", got)
	}
}

// The user file already carries the machine-wide setting, so the project file
// repeating it needs no advice: this is the case the mutation turns red.
func TestDoctorCopiesDirInBothFilesIsSilent(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "copies")
	env, root, ctx := copiesDirConfigFixture(t, "copies_dir="+dir+"\n", "copies_dir="+dir+"\n")
	if got := doctorCheckLayers(t, &ctx, env, root); strings.Contains(got, copiesDirUserWarning) {
		t.Fatalf("both files set copies_dir and the doctor warned: %s", got)
	}
}

func TestDoctorCopiesDirNeitherFileIsSilent(t *testing.T) {
	env, root, ctx := copiesDirConfigFixture(t, "", "")
	if got := doctorCheckLayers(t, &ctx, env, root); strings.Contains(got, copiesDirUserWarning) {
		t.Fatalf("no file sets copies_dir and the doctor warned: %s", got)
	}
}

// An empty value is not a setting: config resolves past it, so a project file
// carrying `copies_dir=` changes nothing and earns no advice.
func TestDoctorCopiesDirEmptyProjectValueIsSilent(t *testing.T) {
	env, root, ctx := copiesDirConfigFixture(t, "copies_dir=\n", "")
	if got := doctorCheckLayers(t, &ctx, env, root); strings.Contains(got, copiesDirUserWarning) {
		t.Fatalf("an empty project value warned: %s", got)
	}
}

// The same emptiness in the user file does not make that file the machine-wide
// setting: the effective value still comes from the project file, so the
// advice stands.
func TestDoctorCopiesDirEmptyUserValueStillWarns(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "copies")
	env, root, ctx := copiesDirConfigFixture(t, "copies_dir="+dir+"\n", "copies_dir=\n")
	got := doctorCheckLayers(t, &ctx, env, root)
	if n := strings.Count(got, copiesDirUserWarning); n != 1 {
		t.Fatalf("warning count=%d, want 1: %s", n, got)
	}
}

// A session-layer value and no project file: the check reads file layers only,
// so a transient session setting never produces the advice.
func TestDoctorCopiesDirSessionLayerOnlyIsSilent(t *testing.T) {
	env, root, ctx := copiesDirConfigFixture(t, "", "")
	ctx.Layers = append(ctx.Layers, core.ConfigLayer{Source: "session", Entries: map[string]core.ConfigEntry{
		"copies_dir": {Value: filepath.Join(root, "copies"), Source: "session"},
	}, OriginalKeys: []string{"copies_dir"}})
	if got := doctorCheckLayers(t, &ctx, env, root); strings.Contains(got, copiesDirUserWarning) {
		t.Fatalf("a session-only copies_dir warned: %s", got)
	}
}

func TestDoctorCopiesDirEnvironmentSatisfiesTheAdvice(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "copies")
	env, root, ctx := copiesDirConfigFixture(t, "copies_dir="+dir+"\n", "")
	env["SOHO_COPIES_DIR"] = dir
	if got := doctorCheckLayers(t, &ctx, env, root); strings.Contains(got, copiesDirUserWarning) {
		t.Fatalf("SOHO_COPIES_DIR in the environment still warned: %s", got)
	}
}

// SOH-441: the filesystem warning names the effective copies directory and
// HOME, fires only across devices with a lockfile present (E2), and stays
// silent on the same device, without a lockfile, or when a device cannot
// be read (E3). The device reader is injected; HOME is a temp dir.
func TestSoh441CopiesDirFilesystemWarning(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("filesystem check is skipped on Windows")
	}
	for _, tc := range []struct {
		name      string
		lockfile  string // "" = no lockfile in the project root
		copiesDev string
		homeDev   string
		copiesOK  bool
		homeOK    bool
		useCfgDir bool // copies_dir configured instead of the TMPDIR fallback
		wantWarn  bool
	}{
		{name: "different devices with lockfile warns", lockfile: "bun.lock", copiesDev: "2", homeDev: "1", copiesOK: true, homeOK: true, wantWarn: true},
		{name: "different devices with lockfile via copies_dir warns", lockfile: "package-lock.json", copiesDev: "2", homeDev: "1", copiesOK: true, homeOK: true, useCfgDir: true, wantWarn: true},
		{name: "same device stays silent", lockfile: "bun.lock", copiesDev: "1", homeDev: "1", copiesOK: true, homeOK: true},
		{name: "no lockfile stays silent", copiesDev: "2", homeDev: "1", copiesOK: true, homeOK: true},
		{name: "unreadable copies device stays silent", lockfile: "yarn.lock", copiesDev: "2", homeDev: "1", homeOK: true},
		{name: "unreadable home device stays silent", lockfile: "pnpm-lock.yaml", copiesDev: "2", homeDev: "1", copiesOK: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			project := t.TempDir()
			if tc.lockfile != "" {
				if err := os.WriteFile(filepath.Join(project, tc.lockfile), []byte("{}\n"), 0o600); err != nil {
					t.Fatal(err)
				}
			}
			home := t.TempDir()
			tmpDir := t.TempDir()
			cfgDir := t.TempDir()
			effective := tmpDir
			env := platform.Env{"HOME": home, "TMPDIR": tmpDir}
			if tc.useCfgDir {
				effective = cfgDir
				env["SOHO_COPIES_DIR"] = cfgDir
			}
			devices := map[string]string{home: tc.homeDev, tmpDir: tc.copiesDev, cfgDir: tc.copiesDev}
			readable := map[string]bool{}
			if tc.homeOK {
				readable[home] = true
			}
			if tc.copiesOK {
				readable[tmpDir] = true
			}
			if tc.useCfgDir && tc.copiesOK {
				readable[cfgDir] = true
			}
			old := platform.DiskDevice
			platform.DiskDevice = func(path string) (string, bool) {
				if dev, ok := devices[path]; ok && readable[path] {
					return dev, true
				}
				return "", false
			}
			t.Cleanup(func() { platform.DiskDevice = old })

			ctx := core.Config{Entries: map[string]core.ConfigEntry{}}
			var out strings.Builder
			s := &Say{Out: &out}
			doctorCopiesDirFilesystem(&ctx, env, project, s)
			got := out.String()
			if tc.wantWarn {
				if s.Warn != 1 || strings.Count(got, "warn   ") != 1 {
					t.Fatalf("warnings=%d output=%q, want exactly one", s.Warn, got)
				}
				for _, want := range []string{effective, home, "same filesystem as the package cache", "outside the repository", "copies_dir"} {
					if !strings.Contains(got, want) {
						t.Fatalf("warning %q missing %q", got, want)
					}
				}
			} else if got != "" {
				t.Fatalf("unexpected warning: %q", got)
			}
		})
	}
}

// soh441FilesystemRun injects a device reader over the given paths and runs
// the filesystem check directly, returning its output.
func soh441FilesystemRun(t *testing.T, env platform.Env, cwd string, devices map[string]string, readable map[string]bool) (string, *Say) {
	t.Helper()
	old := platform.DiskDevice
	platform.DiskDevice = func(path string) (string, bool) {
		if readable[path] {
			return devices[path], true
		}
		return "", false
	}
	t.Cleanup(func() { platform.DiskDevice = old })
	ctx := core.Config{Entries: map[string]core.ConfigEntry{}}
	var out strings.Builder
	s := &Say{Out: &out}
	doctorCopiesDirFilesystem(&ctx, env, cwd, s)
	return out.String(), s
}

// SOH-441 variant: every lockfile name in the settled list warns on its
// own, including bun.lockb, which the table above never exercised.
func TestSoh441CopiesDirFilesystemWarningEveryLockfile(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("filesystem check is skipped on Windows")
	}
	for _, name := range []string{"bun.lock", "bun.lockb", "package-lock.json", "pnpm-lock.yaml", "yarn.lock"} {
		t.Run(name, func(t *testing.T) {
			project := t.TempDir()
			if err := os.WriteFile(filepath.Join(project, name), []byte("{}\n"), 0o600); err != nil {
				t.Fatal(err)
			}
			home := t.TempDir()
			tmpDir := t.TempDir()
			env := platform.Env{"HOME": home, "TMPDIR": tmpDir}
			got, s := soh441FilesystemRun(t, env, project,
				map[string]string{home: "1", tmpDir: "2"},
				map[string]bool{home: true, tmpDir: true})
			if s.Warn != 1 || !strings.Contains(got, tmpDir) || !strings.Contains(got, home) {
				t.Fatalf("lockfile %s: warnings=%d output=%q, want one warning naming both paths", name, s.Warn, got)
			}
		})
	}
}

// SOH-441 variants: a directory wearing a lockfile name is not a lockfile;
// an unset HOME stays silent; and a not-yet-created nested copies_dir
// resolves its device through the nearest existing ancestor.
func TestSoh441CopiesDirFilesystemWarningVariants(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("filesystem check is skipped on Windows")
	}
	t.Run("lockfile directory stays silent", func(t *testing.T) {
		project := t.TempDir()
		if err := os.Mkdir(filepath.Join(project, "bun.lock"), 0o700); err != nil {
			t.Fatal(err)
		}
		home, tmpDir := t.TempDir(), t.TempDir()
		env := platform.Env{"HOME": home, "TMPDIR": tmpDir}
		got, s := soh441FilesystemRun(t, env, project,
			map[string]string{home: "1", tmpDir: "2"}, map[string]bool{home: true, tmpDir: true})
		if s.Warn != 0 || got != "" {
			t.Fatalf("warnings=%d output=%q, want silence", s.Warn, got)
		}
	})
	t.Run("unset HOME stays silent", func(t *testing.T) {
		project := t.TempDir()
		if err := os.WriteFile(filepath.Join(project, "bun.lock"), []byte("{}\n"), 0o600); err != nil {
			t.Fatal(err)
		}
		tmpDir := t.TempDir()
		env := platform.Env{"TMPDIR": tmpDir}
		got, s := soh441FilesystemRun(t, env, project,
			map[string]string{tmpDir: "2"}, map[string]bool{tmpDir: true})
		if s.Warn != 0 || got != "" {
			t.Fatalf("warnings=%d output=%q, want silence", s.Warn, got)
		}
	})
	t.Run("nested copies_dir resolves the ancestor device", func(t *testing.T) {
		project := t.TempDir()
		if err := os.WriteFile(filepath.Join(project, "package-lock.json"), []byte("{}\n"), 0o600); err != nil {
			t.Fatal(err)
		}
		home, cfgDir := t.TempDir(), t.TempDir()
		nested := filepath.Join(cfgDir, "nested", "deeper")
		env := platform.Env{"HOME": home, "SOHO_COPIES_DIR": nested}
		got, s := soh441FilesystemRun(t, env, project,
			map[string]string{home: "1", cfgDir: "2"}, map[string]bool{home: true, cfgDir: true})
		if s.Warn != 1 || !strings.Contains(got, nested) {
			t.Fatalf("warnings=%d output=%q, want one warning naming %q", s.Warn, got, nested)
		}
	})
}

// SOH-441 variant: the lockfile probe follows platform.ProjectRoot, so a
// run from a subdirectory of the project still sees the root lockfile,
// and a lockfile only in the subdirectory does not count.
func TestSoh441CopiesDirFilesystemWarningSubdirectory(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("filesystem check is skipped on Windows")
	}
	setup := func(t *testing.T, rootLockfile, subLockfile bool) (platform.Env, string, string, string, map[string]string, map[string]bool) {
		t.Helper()
		project := t.TempDir()
		copySetupGitInit(t, project)
		sub := filepath.Join(project, "sub", "deep")
		if err := os.MkdirAll(sub, 0o700); err != nil {
			t.Fatal(err)
		}
		if rootLockfile {
			if err := os.WriteFile(filepath.Join(project, "pnpm-lock.yaml"), []byte("{}\n"), 0o600); err != nil {
				t.Fatal(err)
			}
		}
		if subLockfile {
			if err := os.WriteFile(filepath.Join(sub, "pnpm-lock.yaml"), []byte("{}\n"), 0o600); err != nil {
				t.Fatal(err)
			}
		}
		home, tmpDir := t.TempDir(), t.TempDir()
		env := platform.Env{"HOME": home, "TMPDIR": tmpDir, "PATH": a13GitOnlyPath(t)}
		return env, sub, home, tmpDir, map[string]string{home: "1", tmpDir: "2"}, map[string]bool{home: true, tmpDir: true}
	}
	t.Run("root lockfile warns from a subdirectory", func(t *testing.T) {
		env, sub, _, _, devices, readable := setup(t, true, false)
		got, s := soh441FilesystemRun(t, env, sub, devices, readable)
		if s.Warn != 1 {
			t.Fatalf("warnings=%d output=%q, want one", s.Warn, got)
		}
	})
	t.Run("subdirectory-only lockfile stays silent", func(t *testing.T) {
		env, sub, _, _, devices, readable := setup(t, false, true)
		got, s := soh441FilesystemRun(t, env, sub, devices, readable)
		if s.Warn != 0 || got != "" {
			t.Fatalf("warnings=%d output=%q, want silence", s.Warn, got)
		}
	})
}

// SOH-441 integration variant: the warning fires through the full
// DoctorCheck wiring with the caller's cwd (a subdirectory of the git
// project), not only when the helper is called directly. Removing the
// doctorCopiesDirFilesystem call from doctorCopiesDir, or reverting it to
// os.Getwd(), turns this test red.
func TestSoh441CopiesDirFilesystemWarningDoctorCheckWiring(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("filesystem check is skipped on Windows")
	}
	env, root, ctx := copiesDirConfigFixture(t, "", "")
	copySetupGitInit(t, root)
	env["PATH"] = env["PATH"] + string(filepath.ListSeparator) + a13GitOnlyPath(t)
	if err := os.WriteFile(filepath.Join(root, "bun.lockb"), []byte("{}\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	sub := filepath.Join(root, "sub")
	if err := os.MkdirAll(sub, 0o700); err != nil {
		t.Fatal(err)
	}
	home := env.Get("HOME")
	tmpDir := t.TempDir()
	env["TMPDIR"] = tmpDir
	delete(env, "SOHO_COPIES_DIR")
	old := platform.DiskDevice
	platform.DiskDevice = func(path string) (string, bool) {
		switch path {
		case home:
			return "1", true
		case tmpDir:
			return "2", true
		}
		return "", false
	}
	t.Cleanup(func() { platform.DiskDevice = old })
	got := doctorCheckLayers(t, &ctx, env, sub)
	want := "mutation copies go to " + tmpDir + ", on a different filesystem than HOME " + home + ":"
	if n := strings.Count(got, want); n != 1 {
		t.Fatalf("filesystem warning count=%d, want 1 (%q):\n%s", n, want, got)
	}
}
