package setup

// SOH-879 stage-1 correction (review F1): the canonical state-ignore
// writers — writeCanonicalStateIgnore behind a plain setup and the --plan
// preview — run their rev-parse gate with the scrubbed environment, like
// the root probe and the core ignore probes. The fixtures mirror the
// reviewer's consumer probe: the fixture repository plus a second one that
// already ignores .soho/, so an unscrubbed probe answering for the other
// repository skips the ignore update (write) or hides the planned diff
// (plan). The stale-git-dir and bad-config-parameters variants flip the
// gate's exit status (128), which no work-tree spelling does.
//
// The full-flow tests below leave the GIT_DIR-carrying variants to the
// direct writer test: an inherited GIT_DIR also redirects the stage-4 git
// calls this slice must not fix (trackingStatus's ls-files behind the
// implicit-local probe), which moves the fixture to the local setup before
// the canonical ignore block runs — evidence for the stage-4 sweep, not a
// behavior of the four scrubbed sites.

import (
	"bytes"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/djalmajr/soho/internal/platform"
	"github.com/djalmajr/soho/internal/testutil"
)

// stateIgnoreOtherRepo builds the second repository the hostile variants
// point at: it already ignores .soho/ with its state dir present, so an
// unscrubbed probe answering for it reports the state dir as ignored.
func stateIgnoreOtherRepo(t *testing.T) string {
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
	if err := os.WriteFile(filepath.Join(other, ".gitignore"), []byte(".soho/\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Mkdir(filepath.Join(other, ".soho"), 0o700); err != nil {
		t.Fatal(err)
	}
	return other
}

// stateIgnoreCanonicalFile is the .gitignore the canonical writers manage,
// under the symlink-resolved spelling the git probes print.
func stateIgnoreCanonicalFile(t *testing.T, root string) string {
	t.Helper()
	resolved, err := filepath.EvalSymlinks(root)
	if err != nil {
		t.Fatal(err)
	}
	return filepath.Join(resolved, ".gitignore")
}

type stateIgnoreHostileVariant struct {
	name  string
	setup func(env platform.Env, root, other string)
}

// stateIgnoreHostileVariants covers the review's classes: the redirect
// variables that answer for another worktree (GIT_WORK_TREE alone and with
// GIT_DIR, GIT_DIR, the config-parameter and config-pair injections), the
// discovery guard, and the two inherited values that flip the gate's exit
// status instead of its answer. The clean variant is the control.
func stateIgnoreHostileVariants() []stateIgnoreHostileVariant {
	return []stateIgnoreHostileVariant{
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
		{name: "bad-config-parameters", setup: func(env platform.Env, root, other string) {
			env["GIT_CONFIG_PARAMETERS"] = "not-a-pair"
		}},
	}
}

// stateIgnoreFlowVariants are the variants the full setup flow tolerates:
// the GIT_DIR-carrying ones are covered by the direct writer test below
// (the file header explains why).
func stateIgnoreFlowVariants() []stateIgnoreHostileVariant {
	var out []stateIgnoreHostileVariant
	for _, variant := range stateIgnoreHostileVariants() {
		if variant.name == "git-dir" || variant.name == "dir-and-work-tree" {
			continue
		}
		out = append(out, variant)
	}
	return out
}

// stateIgnoreCaptureStdout runs fn with the process stdout captured and a
// recovered platform.ExitError reported as a code, like runSetupWrite.
func stateIgnoreCaptureStdout(t *testing.T, fn func()) (code int, stdout string) {
	t.Helper()
	old := platform.Stdout
	var out bytes.Buffer
	platform.Stdout = &out
	defer func() { platform.Stdout = old }()
	defer func() {
		if value := recover(); value != nil {
			if e, ok := value.(*platform.ExitError); ok {
				code, stdout = e.Code, out.String()
				return
			}
			panic(value)
		}
	}()
	fn()
	return 0, out.String()
}

// TestSetupCanonicalIgnoreHostileGitEnv: under every environment the full
// setup flow tolerates, a plain setup still adds the state dir and the
// resource dirs to the fixture repository's own .gitignore, and the other
// repository is left untouched.
func TestSetupCanonicalIgnoreHostileGitEnv(t *testing.T) {
	for _, variant := range stateIgnoreFlowVariants() {
		t.Run(variant.name, func(t *testing.T) {
			root, env, ctx := setupWriteFixture(t)
			other := stateIgnoreOtherRepo(t)
			if variant.setup != nil {
				variant.setup(env, root, other)
			}
			code, out, msg := runSetupWrite([]string{"--no-hooks"}, ctx, env, root)
			file := stateIgnoreCanonicalFile(t, root)
			got, err := os.ReadFile(file)
			if code != 0 || err != nil || string(got) != ".soho/\n.tmp/\n.worktrees/\n" {
				t.Fatalf("code=%d %s=%q err=%v stdout=%q message=%q", code, file, got, err, out, msg)
			}
			otherGot, err := os.ReadFile(filepath.Join(other, ".gitignore"))
			if err != nil || string(otherGot) != ".soho/\n" {
				t.Fatalf("the other repository .gitignore=%q err=%v, want it untouched", otherGot, err)
			}
		})
	}
}

// TestSetupCanonicalIgnorePlanHostileGitEnv: under the same environments
// the --plan preview still shows the three ignore lines the plain setup
// would add to the fixture repository's own .gitignore and writes nothing.
func TestSetupCanonicalIgnorePlanHostileGitEnv(t *testing.T) {
	for _, variant := range stateIgnoreFlowVariants() {
		t.Run(variant.name, func(t *testing.T) {
			root, env, ctx := setupWriteFixture(t)
			other := stateIgnoreOtherRepo(t)
			if variant.setup != nil {
				variant.setup(env, root, other)
			}
			code, out, msg := runSetupWrite([]string{"--plan", "--no-hooks"}, ctx, env, root)
			file := stateIgnoreCanonicalFile(t, root)
			if code != 0 || !strings.Contains(out, "# would update: "+file) ||
				!strings.Contains(out, "+.soho/") || !strings.Contains(out, "+.tmp/") || !strings.Contains(out, "+.worktrees/") {
				t.Fatalf("code=%d stdout=%q message=%q, want the planned update of %s", code, out, msg, file)
			}
			if _, err := os.Stat(file); !os.IsNotExist(err) {
				t.Fatalf("the plan wrote %s: %v", file, err)
			}
			otherGot, err := os.ReadFile(filepath.Join(other, ".gitignore"))
			if err != nil || string(otherGot) != ".soho/\n" {
				t.Fatalf("the other repository .gitignore=%q err=%v, want it untouched", otherGot, err)
			}
		})
	}
}

// TestSetupCanonicalIgnoreWriterHostileGitEnv runs the production writer
// behind the plain setup directly, so every hostile variant — including
// the GIT_DIR ones the full flow cannot carry — reaches the scrubbed gate
// of the site this slice fixes.
func TestSetupCanonicalIgnoreWriterHostileGitEnv(t *testing.T) {
	for _, variant := range stateIgnoreHostileVariants() {
		t.Run(variant.name, func(t *testing.T) {
			root, env, ctx := setupWriteFixture(t)
			other := stateIgnoreOtherRepo(t)
			if variant.setup != nil {
				variant.setup(env, root, other)
			}
			code, out := stateIgnoreCaptureStdout(t, func() {
				writeCanonicalStateIgnore(ctx, env, root, &setupTracking{})
			})
			file := stateIgnoreCanonicalFile(t, root)
			got, err := os.ReadFile(file)
			if code != 0 || err != nil || string(got) != ".soho/\n.tmp/\n.worktrees/\n" {
				t.Fatalf("code=%d %s=%q err=%v stdout=%q", code, file, got, err, out)
			}
			otherGot, err := os.ReadFile(filepath.Join(other, ".gitignore"))
			if err != nil || string(otherGot) != ".soho/\n" {
				t.Fatalf("the other repository .gitignore=%q err=%v, want it untouched", otherGot, err)
			}
		})
	}
}
