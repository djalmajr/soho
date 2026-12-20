package setup

// SOH-879 stage 4: the local-setup Git calls — trackingStatus's ls-files,
// the gitOutput helper behind the exclude path, common-dir and work-tree
// probes, and checkedExcludeStatus's verification — and the ignore
// migration's insideGitRepo and confAlreadyIgnored probes run with the
// scrubbed environment (gitenv.ScrubList, internal/gitenv). The fixtures
// mirror the stage-1 hostile tests: the project repository plus a second
// one that already ignores the state path and the soho config, so an
// unscrubbed probe answers for the other repository and the ignore rules
// land in the wrong tree, the exclude verification flips, the tracking
// lookup skips a tracked file's rewrite, or the migration skips.

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/djalmajr/soho/internal/platform"
	"github.com/djalmajr/soho/internal/testutil"
)

// localGitEnvOtherRepo builds the second repository the hostile variants
// point at: it ignores the state path — with and without the trailing
// slash, so both the directory rule and the bare-path probe answer
// "ignored" — and the soho config, so an unscrubbed check-ignore answers
// "ignored" for both and an unscrubbed exclude probe resolves into its
// metadata.
func localGitEnvOtherRepo(t *testing.T) string {
	t.Helper()
	other := filepath.Join(t.TempDir(), "other")
	if err := os.MkdirAll(other, 0o700); err != nil {
		t.Fatal(err)
	}
	cmd := exec.Command("git", "init", "-q", other)
	cmd.Env = testutil.HermeticGitEnv(testutil.CleanEnv(t))
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("git init %s: %v: %s", other, err, out)
	}
	if err := os.WriteFile(filepath.Join(other, ".gitignore"), []byte(".soho/\n.soho\n.agents/soho.conf\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	return other
}

type localGitEnvVariant struct {
	name  string
	setup func(env platform.Env, root, other string)
}

// localGitEnvVariants covers the brief's hostile set — the redirect
// variables (GIT_DIR with GIT_WORK_TREE, each alone and together), the
// config-parameter and config-pair injections, the discovery guard — plus
// the stale-git-dir value that flips the probes' exit status instead of
// their answer. The clean variant is the control the hostile ones must
// match.
func localGitEnvVariants() []localGitEnvVariant {
	return []localGitEnvVariant{
		{name: "clean"},
		{name: "git-dir", setup: func(env platform.Env, root, other string) {
			env["GIT_DIR"] = filepath.Join(other, ".git")
		}},
		{name: "work-tree", setup: func(env platform.Env, root, other string) {
			env["GIT_WORK_TREE"] = other
		}},
		{name: "dir-and-work-tree", setup: func(env platform.Env, root, other string) {
			env["GIT_DIR"] = filepath.Join(other, ".git")
			env["GIT_WORK_TREE"] = other
		}},
		{name: "config-parameters", setup: func(env platform.Env, root, other string) {
			env["GIT_CONFIG_PARAMETERS"] = "'core.worktree=" + other + "'"
		}},
		{name: "config-pairs", setup: func(env platform.Env, root, other string) {
			env["GIT_CONFIG_COUNT"] = "1"
			env["GIT_CONFIG_KEY_0"] = "core.worktree"
			env["GIT_CONFIG_VALUE_0"] = other
		}},
		{name: "ceiling", setup: func(env platform.Env, root, other string) {
			env["GIT_CEILING_DIRECTORIES"] = root
		}},
		{name: "stale-git-dir", setup: func(env platform.Env, root, other string) {
			env["GIT_DIR"] = filepath.Join(filepath.Dir(root), "gone")
		}},
	}
}

// TestSetupLocalIgnoreHostileGitEnv: under every inherited hostile
// environment 'soho setup --local' writes the ignore rules into the project
// repository's own common git exclude, and a tracked CLAUDE.local.md keeps
// its content with the skip note — the tracking lookup answers this
// repository — and the other repository the variant points at stays
// untouched. The clean variant is the control.
func TestSetupLocalIgnoreHostileGitEnv(t *testing.T) {
	for _, variant := range localGitEnvVariants() {
		t.Run(variant.name, func(t *testing.T) {
			root, env, ctx := setupWriteFixture(t)
			other := localGitEnvOtherRepo(t)
			// A tracked local instruction file: only a tracking probe that
			// answers this repository leaves it as is.
			instruction := "fixture local instructions\n"
			if err := os.WriteFile(filepath.Join(root, "CLAUDE.local.md"), []byte(instruction), 0o600); err != nil {
				t.Fatal(err)
			}
			cmd := exec.Command("git", "-C", root, "add", "CLAUDE.local.md")
			cmd.Env = env.List()
			if out, err := cmd.CombinedOutput(); err != nil {
				t.Fatalf("git add CLAUDE.local.md: %v: %s", err, out)
			}
			if variant.setup != nil {
				variant.setup(env, root, other)
			}
			code, out, msg := runSetupWrite([]string{"--local", "--no-hooks"}, ctx, env, root)
			if code != 0 {
				t.Fatalf("code=%d message=%s stdout=%q", code, msg, out)
			}
			exclude := filepath.Join(root, ".git", "info", "exclude")
			data, err := os.ReadFile(exclude)
			if err != nil {
				t.Fatalf("the project's own exclude %s: %v (stdout=%q)", exclude, err, out)
			}
			for _, entry := range []string{"/CLAUDE.local.md\n", "/.soho\n", "/.tmp\n", "/.worktrees\n"} {
				if !strings.Contains(string(data), entry) {
					t.Errorf("the project's exclude %q lacks %q (stdout=%q)", data, entry, out)
				}
			}
			if !strings.Contains(out, "CLAUDE.local.md is tracked; --local leaves it as is") {
				t.Errorf("the tracked-file skip note is missing (stdout=%q)", out)
			}
			if got, err := os.ReadFile(filepath.Join(root, "CLAUDE.local.md")); err != nil || string(got) != instruction {
				t.Errorf("CLAUDE.local.md = %q (err %v), want the tracked content left as is", got, err)
			}
			otherData, err := os.ReadFile(filepath.Join(other, ".git", "info", "exclude"))
			if err == nil && strings.Contains(string(otherData), "/.soho") {
				t.Errorf("the other repository's exclude %q gained the rule", otherData)
			}
			otherGitignore, err := os.ReadFile(filepath.Join(other, ".gitignore"))
			if err != nil || string(otherGitignore) != ".soho/\n.soho\n.agents/soho.conf\n" {
				t.Errorf("the other repository .gitignore = %q (err %v), want it untouched", otherGitignore, err)
			}
		})
	}
}

// TestMigrateIgnoreRuleHostileGitEnv: the ignore migration consults this
// repository only: under every inherited hostile environment it adds the
// soho.conf rule right after the former rule in the project's own
// .gitignore, and never touches the other repository — whose .gitignore
// already ignores the soho config, so an unscrubbed check-ignore would
// answer "ignored" and skip the rule here. The clean variant is the
// control.
func TestMigrateIgnoreRuleHostileGitEnv(t *testing.T) {
	for _, variant := range localGitEnvVariants() {
		t.Run(variant.name, func(t *testing.T) {
			env, cwd := ignoreRepoEnv(t)
			other := localGitEnvOtherRepo(t)
			gitignore := filepath.Join(cwd, ".gitignore")
			if err := os.WriteFile(gitignore, []byte("# project\n/.agents/herdr-soho.conf\nnode_modules\n"), 0o600); err != nil {
				t.Fatal(err)
			}
			if variant.setup != nil {
				variant.setup(env, cwd, other)
			}
			lines := migrateIgnoreRule(cwd, env, false)
			if len(lines) != 1 || !strings.Contains(lines[0], "migrate: added /.agents/soho.conf to "+gitignore) {
				t.Fatalf("migrate lines=%q, want the rule added to %s", lines, gitignore)
			}
			data, err := os.ReadFile(gitignore)
			if err != nil {
				t.Fatal(err)
			}
			want := "# project\n/.agents/herdr-soho.conf\n/.agents/soho.conf\nnode_modules\n"
			if string(data) != want {
				t.Errorf("the project's .gitignore = %q, want %q", data, want)
			}
			otherGitignore, err := os.ReadFile(filepath.Join(other, ".gitignore"))
			if err != nil || string(otherGitignore) != ".soho/\n.soho\n.agents/soho.conf\n" {
				t.Errorf("the other repository .gitignore = %q (err %v), want it untouched", otherGitignore, err)
			}
			otherData, err := os.ReadFile(filepath.Join(other, ".git", "info", "exclude"))
			if err == nil && strings.Contains(string(otherData), "soho.conf") {
				t.Errorf("the other repository's exclude %q gained the rule", otherData)
			}
		})
	}
}
