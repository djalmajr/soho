package gittree

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/djalmajr/soho/internal/platform"
)

// SOH-879 stage 5: CleanGitEnv is the shared gitenv.Scrub plus
// GIT_OPTIONAL_LOCKS=0. These tests drive the production function and the
// production gitOutput with a hostile environment built from a real decoy
// repository, never a copy of the scrub lists.

// hostileGitEnv returns f.env plus the redirect family SOH-879 scrubs, in
// mixed case spellings, every value naming the decoy repository or a trace
// target. The fixture's own keys (PATH, the config sources, the author
// identity) stay, so the scrub under test keeps what it must keep.
func hostileGitEnv(f *collectGitFixture, decoy string) platform.Env {
	hostile := platform.Env{}
	for key, value := range f.env {
		hostile[key] = value
	}
	hostile["GIT_DIR"] = filepath.Join(decoy, ".git")
	hostile["GIT_WORK_TREE"] = decoy
	hostile["GIT_INDEX_FILE"] = filepath.Join(decoy, ".git", "index")
	hostile["GIT_COMMON_DIR"] = filepath.Join(decoy, ".git")
	hostile["GIT_OBJECT_DIRECTORY"] = filepath.Join(decoy, ".git", "objects")
	hostile["GIT_ALTERNATE_OBJECT_DIRECTORIES"] = filepath.Join(decoy, ".git", "objects", "info")
	hostile["gIT_config_parameters"] = "core.worktree=" + decoy
	hostile["GIT_CONFIG_COUNT"] = "1"
	hostile["GIT_CONFIG_KEY_0"] = "core.worktree"
	hostile["GIT_CONFIG_VALUE_0"] = decoy
	hostile["git_ceiling_directories"] = f.root
	hostile["GIT_DISCOVERY_ACROSS_FILESYSTEM"] = "0"
	hostile["GIT_TRACE2_EVENT"] = filepath.Join(f.root, "hostile-trace.event")
	hostile["GIT_OPTIONAL_LOCKS"] = "1"
	return hostile
}

// TestCleanGitEnvDropsHostileFamiliesKeepsTheRest: every redirect-family
// variable the hostile environment carries is gone in any case spelling,
// optional locks are forced to 0, the unrelated and kept variables survive
// unchanged, and the caller's map is not modified.
func TestCleanGitEnvDropsHostileFamiliesKeepsTheRest(t *testing.T) {
	f := newCollectGitFixture(t, map[string]string{"tracked.txt": "base\n"})
	decoy := filepath.Join(f.root, "decoy")
	hostile := hostileGitEnv(f, decoy)
	hostile["SOHO_TRANSPORT"] = "hc"
	kept := map[string]string{
		"PATH": hostile["PATH"], "HOME": hostile["HOME"],
		"GIT_CONFIG_GLOBAL":   hostile["GIT_CONFIG_GLOBAL"],
		"GIT_CONFIG_NOSYSTEM": hostile["GIT_CONFIG_NOSYSTEM"],
		"GIT_AUTHOR_NAME":     hostile["GIT_AUTHOR_NAME"],
		"SOHO_TRANSPORT":      "hc",
	}

	clean := CleanGitEnv(hostile)

	// The keys the hostile environment added beyond the fixture: every one
	// must be gone in any case spelling, except GIT_OPTIONAL_LOCKS, which is
	// forced to 0 rather than dropped.
	hostileKeys := []string{
		"GIT_DIR", "GIT_WORK_TREE", "GIT_INDEX_FILE", "GIT_COMMON_DIR",
		"GIT_OBJECT_DIRECTORY", "GIT_ALTERNATE_OBJECT_DIRECTORIES",
		"gIT_config_parameters", "GIT_CONFIG_COUNT", "GIT_CONFIG_KEY_0",
		"GIT_CONFIG_VALUE_0", "git_ceiling_directories",
		"GIT_DISCOVERY_ACROSS_FILESYSTEM", "GIT_TRACE2_EVENT",
	}
	for _, key := range hostileKeys {
		for k, v := range clean {
			if strings.EqualFold(k, key) {
				t.Errorf("hostile variable %s survived the shared scrub as %s = %q", key, k, v)
			}
		}
	}
	for key, want := range kept {
		if got := clean[key]; got != want {
			t.Errorf("CleanGitEnv dropped or changed a kept variable: %s = %q, want %q", key, got, want)
		}
	}
	if clean["GIT_OPTIONAL_LOCKS"] != "0" {
		t.Errorf("GIT_OPTIONAL_LOCKS = %q, want 0", clean["GIT_OPTIONAL_LOCKS"])
	}
	if hostile["GIT_OPTIONAL_LOCKS"] != "1" || hostile["GIT_DIR"] != filepath.Join(decoy, ".git") {
		t.Errorf("CleanGitEnv modified the caller's environment: GIT_OPTIONAL_LOCKS = %q, GIT_DIR = %q", hostile["GIT_OPTIONAL_LOCKS"], hostile["GIT_DIR"])
	}
	if _, ok := clean["SOHO_TRANSPORT"]; !ok {
		t.Error("SOHO_TRANSPORT did not survive CleanGitEnv")
	}
}

// TestGitOutputAnswersForItsTreeUnderHostileEnv: with the redirect family
// pointing at a decoy repository, gitOutput answers for the tree it was
// given — the tree's own HEAD — and writes no trace output anywhere. The
// benign control proves the fixture repository itself is sound.
func TestGitOutputAnswersForItsTreeUnderHostileEnv(t *testing.T) {
	f := newCollectGitFixture(t, map[string]string{"tracked.txt": "base\n"})
	realHead := f.run(t, "rev-parse", "HEAD")

	decoy := filepath.Join(f.root, "decoy")
	if err := os.MkdirAll(decoy, 0o755); err != nil {
		t.Fatal(err)
	}
	f.gitIn(t, decoy, "init", "-q")
	if err := os.WriteFile(filepath.Join(decoy, "decoy.txt"), []byte("decoy\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	f.gitIn(t, decoy, "add", "-A")
	f.gitIn(t, decoy, "commit", "-q", "-m", "decoy")
	decoyHead := f.gitIn(t, decoy, "rev-parse", "HEAD")
	if decoyHead == realHead {
		t.Fatal("the decoy and the real repository share a HEAD: the fixture cannot discriminate")
	}

	control, ok := gitOutput(f.env, f.tree, "rev-parse", "HEAD")
	if !ok || strings.TrimSpace(control) != realHead {
		t.Fatalf("the control gitOutput answered %q (ok=%t), want the fixture HEAD %q", control, ok, realHead)
	}

	hostile := hostileGitEnv(f, decoy)
	out, ok := gitOutput(hostile, f.tree, "rev-parse", "HEAD")
	if !ok {
		t.Fatal("gitOutput failed under the hostile environment; want this tree's HEAD")
	}
	if got := strings.TrimSpace(out); got != realHead {
		t.Errorf("gitOutput answered %q under the hostile environment, want this tree's HEAD %q (the decoy answers %q)", got, realHead, decoyHead)
	}
	trace := filepath.Join(f.root, "hostile-trace.event")
	if _, err := os.Stat(trace); err == nil {
		t.Errorf("gitOutput let Git write trace output to %s: the inherited GIT_TRACE2_EVENT survived", trace)
	} else if !os.IsNotExist(err) {
		t.Fatalf("cannot check the trace target: %v", err)
	}
}
