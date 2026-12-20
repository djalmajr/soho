package core

// SOH-879 stage-1 correction (review F1): the post-root Git probes on the
// state-ignore path — StateRoot's rev-parse gate and GitignoreNeeds'
// check-ignore — must run with the scrubbed environment, exactly like the
// root probe platform.StateProjectRoot already runs through platform.runGit.
// The fixtures mirror the reviewer's consumer probe
// (.tmp/release-089/soh879-rev-20261220T031914.probe.consumer.go): two
// repositories under t.TempDir(), the other one already ignoring .soho/
// with its state dir present, so an unscrubbed probe that answers for the
// other repository reports the state dir as ignored and skips this
// repository's .gitignore rule. The stale-git-dir and bad-config-parameters
// variants flip the rev-parse gate's exit status (128), which no work-tree
// spelling does.

import (
	"os"
	"os/exec"
	"path/filepath"
	"testing"

	"github.com/djalmajr/soho/internal/platform"
	"github.com/djalmajr/soho/internal/testutil"
)

// stateIgnoreHostileFixture builds the two-repository fixture and returns
// it with the hermetic base environment every variant extends: a PATH that
// resolves only the system git, fixture-owned home locations and the host
// Git configuration switched off.
func stateIgnoreHostileFixture(t *testing.T) (repo, other string, env platform.Env) {
	t.Helper()
	base := t.TempDir()
	repo = filepath.Join(base, "repo")
	other = filepath.Join(base, "other")
	for _, dir := range []string{repo, other} {
		if err := os.MkdirAll(dir, 0o700); err != nil {
			t.Fatal(err)
		}
		cmd := exec.Command("git", "init", "-q", dir)
		cmd.Env = testutil.HermeticGitEnv(testutil.CleanEnv(t))
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("git init %s: %v: %s", dir, err, out)
		}
	}
	if err := os.WriteFile(filepath.Join(other, ".gitignore"), []byte(".soho/\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	for _, soho := range []string{filepath.Join(repo, ".soho"), filepath.Join(other, ".soho")} {
		if err := os.Mkdir(soho, 0o700); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.WriteFile(filepath.Join(repo, ".gitignore"), nil, 0o600); err != nil {
		t.Fatal(err)
	}
	home := t.TempDir()
	env = platform.Env{
		"PATH":                gitOnlyDir(t),
		"HOME":                home,
		"USERPROFILE":         home,
		"XDG_CONFIG_HOME":     filepath.Join(home, ".config"),
		"GIT_CONFIG_NOSYSTEM": "1",
		"GIT_CONFIG_GLOBAL":   os.DevNull,
	}
	return repo, other, env
}

type stateIgnoreVariant struct {
	name  string
	sub   bool
	setup func(env platform.Env, repo, other string)
}

// stateIgnoreVariants covers the review's classes: the redirect variables
// that answer for another worktree (GIT_WORK_TREE alone and with GIT_DIR,
// GIT_DIR, the config-parameter and config-pair injections), the discovery
// guard from a subdirectory, and the two inherited values that flip the
// rev-parse gate's exit status instead of its answer.
func stateIgnoreVariants() []stateIgnoreVariant {
	return []stateIgnoreVariant{
		{name: "clean"},
		{name: "git-dir", setup: func(env platform.Env, repo, other string) {
			env["GIT_DIR"] = filepath.Join(other, ".git")
		}},
		{name: "work-tree", setup: func(env platform.Env, repo, other string) {
			env["GIT_WORK_TREE"] = other
		}},
		{name: "dir-and-work-tree", setup: func(env platform.Env, repo, other string) {
			env["GIT_DIR"] = filepath.Join(other, ".git")
			env["GIT_WORK_TREE"] = other
		}},
		{name: "config-parameters", setup: func(env platform.Env, repo, other string) {
			env["GIT_CONFIG_PARAMETERS"] = "'core.worktree=" + other + "'"
		}},
		{name: "config-pairs", setup: func(env platform.Env, repo, other string) {
			env["GIT_CONFIG_COUNT"] = "1"
			env["GIT_CONFIG_KEY_0"] = "core.worktree"
			env["GIT_CONFIG_VALUE_0"] = other
		}},
		{name: "ceiling", sub: true, setup: func(env platform.Env, repo, other string) {
			env["GIT_CEILING_DIRECTORIES"] = repo
		}},
		{name: "stale-git-dir", setup: func(env platform.Env, repo, other string) {
			env["GIT_DIR"] = filepath.Join(filepath.Dir(repo), "gone")
		}},
		{name: "bad-config-parameters", setup: func(env platform.Env, repo, other string) {
			env["GIT_CONFIG_PARAMETERS"] = "not-a-pair"
		}},
	}
}

// TestStateRootHostileGitEnv: under every inherited hostile environment
// StateRoot answers the cwd repository's own state path and appends the
// ignore rule to that repository's .gitignore, never the other one's. The
// clean variant is the control the hostile ones must match.
func TestStateRootHostileGitEnv(t *testing.T) {
	resolved := func(t *testing.T, dir string) string {
		t.Helper()
		real, err := filepath.EvalSymlinks(dir)
		if err != nil {
			t.Fatal(err)
		}
		return real
	}
	for _, variant := range stateIgnoreVariants() {
		t.Run(variant.name, func(t *testing.T) {
			repo, other, env := stateIgnoreHostileFixture(t)
			cwd := repo
			if variant.sub {
				cwd = filepath.Join(repo, "sub")
				if err := os.MkdirAll(cwd, 0o700); err != nil {
					t.Fatal(err)
				}
			}
			if variant.setup != nil {
				variant.setup(env, repo, other)
			}
			got := StateRoot(&Config{}, env, cwd)
			if filepath.Base(got) != ".soho" {
				t.Errorf("StateRoot() = %q, want the .soho state root of the cwd repository", got)
			}
			if stateParent := resolved(t, filepath.Dir(got)); stateParent != resolved(t, repo) || stateParent == resolved(t, other) {
				t.Errorf("StateRoot() = %q: the state root is not the cwd repository's own (%q)", got, filepath.Dir(got))
			}
			after, err := os.ReadFile(filepath.Join(repo, ".gitignore"))
			if err != nil || string(after) != ".soho/\n" {
				t.Errorf("the cwd repository .gitignore = %q (err %v), want the appended %q", after, err, ".soho/\n")
			}
			otherAfter, err := os.ReadFile(filepath.Join(other, ".gitignore"))
			if err != nil || string(otherAfter) != ".soho/\n" {
				t.Errorf("the other repository .gitignore = %q (err %v), want it untouched", otherAfter, err)
			}
		})
	}
}

// TestGitignoreNeedsHostileGitEnv: GitignoreNeeds consults the cwd
// repository's own ignore rules only — under the redirect variants the
// other repository already ignores the path but the rule is still needed
// here. The control flips the fixture's own .gitignore and requires false,
// so the assertion is not an unconditional true.
func TestGitignoreNeedsHostileGitEnv(t *testing.T) {
	repo, other, base := stateIgnoreHostileFixture(t)
	variants := []struct {
		name  string
		setup func(env platform.Env)
	}{
		{name: "work-tree", setup: func(env platform.Env) { env["GIT_WORK_TREE"] = other }},
		{name: "dir-and-work-tree", setup: func(env platform.Env) {
			env["GIT_DIR"] = filepath.Join(other, ".git")
			env["GIT_WORK_TREE"] = other
		}},
		{name: "config-pairs", setup: func(env platform.Env) {
			env["GIT_CONFIG_COUNT"] = "1"
			env["GIT_CONFIG_KEY_0"] = "core.worktree"
			env["GIT_CONFIG_VALUE_0"] = other
		}},
		{name: "stale-git-dir", setup: func(env platform.Env) {
			env["GIT_DIR"] = filepath.Join(filepath.Dir(repo), "gone")
		}},
	}
	for _, variant := range variants {
		env := platform.Env{}
		for key, value := range base {
			env[key] = value
		}
		variant.setup(env)
		if !GitignoreNeeds(repo, ".soho", env) {
			t.Errorf("%s: GitignoreNeeds() = false, want true: the probe answered for the other repository", variant.name)
		}
	}
	if err := os.WriteFile(filepath.Join(repo, ".gitignore"), []byte(".soho/\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if GitignoreNeeds(repo, ".soho", base) {
		t.Error("GitignoreNeeds() = true for an already-ignored path, want false")
	}
}
