package doctor

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/djalmajr/soho/internal/core"
	"github.com/djalmajr/soho/internal/platform"
)

type globalFeedbackDoctorFixture struct {
	root   string
	repo   string
	home   string
	config string
	env    platform.Env
}

func newGlobalFeedbackDoctorFixture(t *testing.T) *globalFeedbackDoctorFixture {
	t.Helper()
	root := t.TempDir()
	f := &globalFeedbackDoctorFixture{
		root:   root,
		repo:   filepath.Join(root, "repo"),
		home:   filepath.Join(root, "home"),
		config: filepath.Join(root, "claude-config"),
	}
	for _, dir := range []string{f.repo, f.home, f.config, filepath.Join(root, "bin"), filepath.Join(root, "skill"), filepath.Join(root, "state"), filepath.Join(root, "xdg")} {
		if err := os.MkdirAll(dir, 0o700); err != nil {
			t.Fatal(err)
		}
	}
	f.env = platform.Env{
		"HOME": f.home, "USERPROFILE": f.home,
		"XDG_CONFIG_HOME": filepath.Join(root, "xdg"),
		"PATH":            filepath.Join(root, "bin"),
		"SOHO_DIR":        filepath.Join(root, "state"), "SOHO_SKILL_DIR": filepath.Join(root, "skill"),
		"SOHO_LANES": "off", "CLAUDE_CONFIG_DIR": f.config,
	}
	return f
}

func (f *globalFeedbackDoctorFixture) write(t *testing.T, file, body string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(file), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(file, []byte(body), 0o600); err != nil {
		t.Fatal(err)
	}
}

func (f *globalFeedbackDoctorFixture) run(t *testing.T) string {
	t.Helper()
	ctx := core.Config{Entries: map[string]core.ConfigEntry{}}
	var out strings.Builder
	DoctorCheck(&ctx, f.env, f.repo, &out)
	return out.String()
}

func globalFeedbackDoctorSettings(command string) string {
	return "{\"hooks\":{\"PostToolUse\":[{\"hooks\":[{\"type\":\"command\",\"command\":\"" + command + "\"}]}]}}\n"
}

func TestFeedbackHookGlobalDoctorUserSettings(t *testing.T) {
	f := newGlobalFeedbackDoctorFixture(t)
	userFile := filepath.Join(f.config, "settings.json")
	out := f.run(t)
	want := "user feedback hook missing in settings.json of the account in CLAUDE_CONFIG_DIR of this shell:"
	if strings.Count(out, want) != 1 || strings.Contains(out, "hook missing in "+f.config) {
		t.Fatalf("missing user settings warning count != 1:\n%s", out)
	}
	entry := `{"hooks":[{"type":"command","command":"soho hook feedback"}]}`
	if !strings.Contains(out, entry) {
		t.Fatalf("warning does not name the exact JSON row %s:\n%s", entry, out)
	}
	if _, err := os.Stat(userFile); !os.IsNotExist(err) {
		t.Fatalf("doctor created the missing fixture user settings: %v", err)
	}

	f.write(t, userFile, globalFeedbackDoctorSettings("soho hook feedback"))
	before, err := os.ReadFile(userFile)
	if err != nil {
		t.Fatal(err)
	}
	out = f.run(t)
	if strings.Contains(out, "user feedback hook missing") {
		t.Fatalf("doctor warns although the fixture user hook is present:\n%s", out)
	}
	after, err := os.ReadFile(userFile)
	if err != nil {
		t.Fatal(err)
	}
	if string(before) != string(after) {
		t.Fatalf("doctor changed the fixture user settings:\n--- before ---\n%s\n--- after ---\n%s", before, after)
	}
}

func TestFeedbackHookGlobalDoctorHomeFallback(t *testing.T) {
	for _, mode := range []string{"unset", "empty", "relative"} {
		t.Run(mode, func(t *testing.T) {
			f := newGlobalFeedbackDoctorFixture(t)
			switch mode {
			case "unset":
				delete(f.env, "CLAUDE_CONFIG_DIR")
			case "empty":
				f.env["CLAUDE_CONFIG_DIR"] = ""
			case "relative":
				f.env["CLAUDE_CONFIG_DIR"] = filepath.Join("relative-config", filepath.Base(f.root))
			}
			homeFile := filepath.Join(f.home, ".claude", "settings.json")
			f.write(t, homeFile, globalFeedbackDoctorSettings("soho hook feedback"))
			if out := f.run(t); strings.Contains(out, "user feedback hook missing") {
				t.Fatalf("home fallback did not find the fixture hook:\n%s", out)
			}
			if err := os.Remove(homeFile); err != nil {
				t.Fatal(err)
			}
			out := f.run(t)
			if !strings.Contains(out, "user feedback hook missing in ~/.claude/settings.json") {
				t.Fatalf("home fallback warning does not use the home-relative file name:\n%s", out)
			}
		})
	}
}

func TestFeedbackHookGlobalDoctorLocalProjectLeftover(t *testing.T) {
	f := newGlobalFeedbackDoctorFixture(t)
	f.write(t, filepath.Join(f.config, "settings.json"), globalFeedbackDoctorSettings("soho hook feedback"))
	projectFile := filepath.Join(f.repo, ".claude", "settings.local.json")
	f.write(t, projectFile, globalFeedbackDoctorSettings("soho hook feedback"))
	out := f.run(t)
	want := "project feedback hook remains in " + projectFile + ": run '" + entryScript(f.env) + " setup --local' to remove it"
	if strings.Count(out, want) != 1 || strings.Count(out, "project feedback hook remains in ") != 1 {
		t.Fatalf("local project leftover warning missing, repeated, or missing --local:\n%s", out)
	}
}

func initGlobalFeedbackDoctorGit(t *testing.T, f *globalFeedbackDoctorFixture) string {
	t.Helper()
	gitBin, err := exec.LookPath("git")
	if err != nil {
		t.Skip("git is required for the tracked-settings fixture")
	}
	f.env["PATH"] = filepath.Dir(gitBin)
	cmd := exec.Command(gitBin, "init", "-q", f.repo)
	cmd.Env = f.env.List()
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("git init: %v: %s", err, out)
	}
	resolved, err := filepath.EvalSymlinks(f.repo)
	if err != nil {
		t.Fatal(err)
	}
	f.repo = resolved
	return gitBin
}

func globalFeedbackDoctorGit(t *testing.T, f *globalFeedbackDoctorFixture, gitBin string, args ...string) {
	t.Helper()
	argv := append([]string{"-C", f.repo}, args...)
	cmd := exec.Command(gitBin, argv...)
	cmd.Env = f.env.List()
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("git %v: %v: %s", args, err, out)
	}
}

func TestFeedbackHookGlobalDoctorLocalModeSharedLeftover(t *testing.T) {
	for _, tracked := range []bool{false, true} {
		name := "untracked"
		if tracked {
			name = "tracked"
		}
		t.Run(name, func(t *testing.T) {
			f := newGlobalFeedbackDoctorFixture(t)
			gitBin := initGlobalFeedbackDoctorGit(t, f)
			f.write(t, filepath.Join(f.config, "settings.json"), globalFeedbackDoctorSettings("soho hook feedback"))
			projectFile := filepath.Join(f.repo, ".claude", "settings.json")
			f.write(t, projectFile, globalFeedbackDoctorSettings("soho hook feedback"))
			if tracked {
				globalFeedbackDoctorGit(t, f, gitBin, "add", "--", ".claude/settings.json")
			}
			ctx := core.Config{Entries: map[string]core.ConfigEntry{
				"setup_target": {Value: "local", Source: "project"},
			}}
			var out strings.Builder
			DoctorCheck(&ctx, f.env, f.repo, &out)
			got := out.String()
			if strings.Count(got, "project feedback hook remains in ") != 1 {
				t.Fatalf("local shared leftover warning count is not one:\n%s", got)
			}
			if tracked {
				want := "project feedback hook remains in " + projectFile + ": shared .claude/settings.json still holds soho hooks; once .claude/settings.local.json holds the soho hooks (setup --local writes them there), remove them from .claude/settings.json"
				if !strings.Contains(got, want) {
					t.Fatalf("tracked shared leftover does not use setup's manual-removal wording:\n%s", got)
				}
				if strings.Contains(got, "project feedback hook remains in "+projectFile+": run ") {
					t.Fatalf("tracked shared leftover still promises a setup command:\n%s", got)
				}
			} else {
				want := "project feedback hook remains in " + projectFile + ": run '" + entryScript(f.env) + " setup --local' to remove it"
				if !strings.Contains(got, want) {
					t.Fatalf("untracked local shared leftover does not name setup --local:\n%s", got)
				}
			}
		})
	}
}

func TestFeedbackHookGlobalDoctorTrackingSweep(t *testing.T) {
	for _, mode := range []string{"canonical", "local"} {
		for _, fileKind := range []string{"shared", "local"} {
			for _, tracked := range []bool{false, true} {
				name := mode + "/" + fileKind + "/"
				if tracked {
					name += "tracked"
				} else {
					name += "untracked"
				}
				t.Run(name, func(t *testing.T) {
					f := newGlobalFeedbackDoctorFixture(t)
					gitBin := initGlobalFeedbackDoctorGit(t, f)
					f.write(t, filepath.Join(f.config, "settings.json"), globalFeedbackDoctorSettings("soho hook feedback"))
					rel := ".claude/settings.json"
					if fileKind == "local" {
						rel = ".claude/settings.local.json"
					}
					projectFile := filepath.Join(f.repo, filepath.FromSlash(rel))
					f.write(t, projectFile, globalFeedbackDoctorSettings("soho hook feedback"))
					if tracked {
						globalFeedbackDoctorGit(t, f, gitBin, "add", "--", rel)
					}
					ctx := core.Config{Entries: map[string]core.ConfigEntry{
						"setup_target": {Value: mode, Source: "project"},
					}}
					var out strings.Builder
					DoctorCheck(&ctx, f.env, f.repo, &out)
					got := out.String()
					prefix := "project feedback hook remains in " + projectFile
					var line string
					count := 0
					for _, candidate := range strings.Split(got, "\n") {
						if strings.Contains(candidate, prefix) {
							line = candidate
							count++
						}
					}
					if count != 1 {
						t.Fatalf("leftover warning count=%d, want one:\n%s", count, got)
					}
					want := ""
					switch {
					case mode == "canonical" && fileKind == "shared":
						want = prefix + ": run '" + entryScript(f.env) + " setup' to remove it"
					case !tracked:
						want = prefix + ": run '" + entryScript(f.env) + " setup --local' to remove it"
					case fileKind == "shared":
						want = prefix + ": shared .claude/settings.json still holds soho hooks; once .claude/settings.local.json holds the soho hooks (setup --local writes them there), remove them from .claude/settings.json"
					default:
						want = prefix + ": remove the feedback entry by hand; setup leaves this file untouched when it is tracked or its tracking is unknown"
					}
					if !strings.Contains(line, want) {
						t.Fatalf("advice mismatch:\n got: %s\nwant: %s", line, want)
					}
				})
			}
		}
	}
}

func TestFeedbackHookGlobalDoctorProjectLeftover(t *testing.T) {
	f := newGlobalFeedbackDoctorFixture(t)
	f.write(t, filepath.Join(f.config, "settings.json"), globalFeedbackDoctorSettings("soho hook feedback"))
	projectFile := filepath.Join(f.repo, ".claude", "settings.json")
	f.write(t, projectFile, globalFeedbackDoctorSettings("soho hook feedback"))
	out := f.run(t)
	want := "project feedback hook remains in " + projectFile + ": run '" + entryScript(f.env) + " setup' to remove it"
	if strings.Count(out, want) != 1 || strings.Contains(out, "hook missing in "+f.config) {
		t.Fatalf("project leftover warning missing or repeated:\n%s", out)
	}
	if strings.Contains(out, "user feedback hook missing") {
		t.Fatalf("project leftover caused an unrelated user warning:\n%s", out)
	}
}
