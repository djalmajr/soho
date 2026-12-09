package testutil

import (
	"bytes"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
)

// R1: every GIT_* family member a parent can export is removed (keys match
// case-insensitively and an empty value still counts as present), unrelated
// entries survive verbatim, and the host-independent configuration is
// appended exactly once without touching the caller's slice.
func TestHermeticGitEnvRemovesGitFamiliesAndAppendsHostIndependentConfig(t *testing.T) {
	hostKeys := []string{
		"GIT_DIR",
		"GIT_WORK_TREE",
		"GIT_INDEX_FILE",
		"GIT_OBJECT_DIRECTORY",
		"GIT_ALTERNATE_OBJECT_DIRECTORIES",
		"GIT_COMMON_DIR",
		"GIT_NAMESPACE",
		"GIT_CEILING_DIRECTORIES",
		"GIT_CONFIG",
		"GIT_CONFIG_GLOBAL",
		"GIT_CONFIG_SYSTEM",
		"GIT_CONFIG_NOSYSTEM",
		"GIT_CONFIG_COUNT",
		"GIT_CONFIG_PARAMETERS",
		"GIT_CONFIG_KEY_0",
		"GIT_CONFIG_VALUE_0",
		"GIT_TERMINAL_PROMPT",
		"GIT_ASKPASS",
		"SSH_ASKPASS",
	}
	// GIT_DIRX, GIT_CONFIGURE and XGIT_DIR are lookalikes of the stripped
	// families: only exact keys and the two config prefixes are removed.
	base := []string{"PATH=/x", "HOME=/h", "NOEQUALS", "GIT_DIRX=keep", "GIT_CONFIGURE=keep", "XGIT_DIR=keep"}
	for _, key := range hostKeys {
		base = append(base, key+"=host-value")
	}
	// Mixed case and an empty value count as present and are removed too.
	base = append(base, "git_dir=/host/.git", "Git_Config_Key_1=core.hooksPath")
	// GIT_CONFIG_PARAMETERS is the quoted list `git -c` passes to children.
	base = append(base, `GIT_CONFIG_PARAMETERS='core.hooksPath'='/host'`)
	before := append([]string(nil), base...)

	env := HermeticGitEnv(base)

	if !reflect.DeepEqual(base, before) {
		t.Fatalf("base was modified:\ngot  %q\nwant %q", base, before)
	}
	removed := make(map[string]bool, len(hostKeys))
	for _, key := range hostKeys {
		removed[key] = true
	}
	// The three host-independent entries are deliberately re-added even
	// though some of their keys were just removed from base.
	appended := map[string]bool{
		"GIT_CONFIG_NOSYSTEM=1":           true,
		"GIT_CONFIG_GLOBAL=" + os.DevNull: true,
		"GIT_TERMINAL_PROMPT=0":           true,
	}
	for _, item := range env {
		key, _, ok := strings.Cut(item, "=")
		if !ok {
			continue
		}
		upper := strings.ToUpper(key)
		if (removed[upper] || strings.HasPrefix(upper, "GIT_CONFIG_KEY_") || strings.HasPrefix(upper, "GIT_CONFIG_VALUE_")) && !appended[item] {
			t.Fatalf("inherited %s survived: %q", key, item)
		}
	}
	for _, want := range []string{"PATH=/x", "HOME=/h", "NOEQUALS", "GIT_DIRX=keep", "GIT_CONFIGURE=keep", "XGIT_DIR=keep"} {
		found := 0
		for _, item := range env {
			if item == want {
				found++
			}
		}
		if found != 1 {
			t.Fatalf("%q appears %d times in %q, want exactly once", want, found, env)
		}
	}
	for _, want := range []string{"GIT_CONFIG_NOSYSTEM=1", "GIT_CONFIG_GLOBAL=" + os.DevNull, "GIT_TERMINAL_PROMPT=0"} {
		found := 0
		for _, item := range env {
			if item == want {
				found++
			}
		}
		if found != 1 {
			t.Fatalf("%q appears %d times in %q, want exactly once", want, found, env)
		}
	}
}

// R2: a subprocess that inherits GIT_DIR must not touch the repository it
// names. The decoy stands in for the host repository; before the helper
// existed, `git init <target>` re-initialized the decoy instead of creating
// the fixture repository.
func TestHermeticGitEnvKeepsTheDecoyRepositoryUntouched(t *testing.T) {
	git, err := exec.LookPath("git")
	if err != nil {
		t.Skip("git is not on PATH")
	}
	decoy, target := t.TempDir(), t.TempDir()

	initDecoy := exec.Command(git, "init", "-q")
	initDecoy.Dir = decoy
	initDecoy.Env = HermeticGitEnv(CleanEnv(t))
	if out, err := initDecoy.CombinedOutput(); err != nil {
		t.Fatalf("git init decoy: %v: %s", err, out)
	}
	decoyConfig := filepath.Join(decoy, ".git", "config")
	before, err := os.ReadFile(decoyConfig)
	if err != nil {
		t.Fatal(err)
	}

	cmd := exec.Command(git, "init", "-q", target)
	cmd.Env = HermeticGitEnv(append(CleanEnv(t), "GIT_DIR="+filepath.Join(decoy, ".git")))
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("git init target: %v: %s", err, out)
	}

	if _, err := os.Stat(filepath.Join(target, ".git")); err != nil {
		t.Fatalf("target was not initialized as a repository: %v", err)
	}
	after, err := os.ReadFile(decoyConfig)
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(before, after) {
		t.Fatalf("the decoy repository's config changed:\nbefore:\n%s\nafter:\n%s", before, after)
	}
}
