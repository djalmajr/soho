package main

import (
	"os"
	"path/filepath"
	"testing"
)

// SOH-879 stage 5: changedFiles inherits the process environment, scrubbed.
// With the redirect family set for this test only, the diff must answer for
// the repository it was given, not the decoy GIT_DIR names, and no trace
// output may land in the inherited trace target.

func TestChangedFilesIgnoresHostileGitEnvironment(t *testing.T) {
	root, base := setupFixtureRepo(t, "graph")
	env := fixtureEnv(t)
	head := changeFixtureFile(t, root, env, "a/a.go", "package a\n\nfunc A() int { return 2 }\n")

	decoy := t.TempDir()
	gitOut(t, decoy, env, "init", "-q", "-b", "main")
	gitOut(t, decoy, env, "config", "user.email", "soho-test@invalid")
	gitOut(t, decoy, env, "config", "user.name", "Soho Test")
	if err := os.WriteFile(filepath.Join(decoy, "decoy.go"), []byte("package decoy\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	gitOut(t, decoy, env, "add", "-A")
	gitOut(t, decoy, env, "commit", "-q", "-m", "decoy")

	trace := filepath.Join(t.TempDir(), "hostile-trace.event")
	t.Setenv("GIT_DIR", filepath.Join(decoy, ".git"))
	t.Setenv("GIT_WORK_TREE", decoy)
	t.Setenv("gIT_config_parameters", "core.worktree="+decoy)
	t.Setenv("GIT_CONFIG_COUNT", "1")
	t.Setenv("GIT_CONFIG_KEY_0", "core.bare")
	t.Setenv("GIT_CONFIG_VALUE_0", "true")
	t.Setenv("GIT_OBJECT_DIRECTORY", filepath.Join(decoy, ".git", "objects"))
	t.Setenv("GIT_CEILING_DIRECTORIES", filepath.Dir(root))
	t.Setenv("GIT_TRACE2_EVENT", trace)

	got, err := changedFiles(root, base, head)
	if err != nil {
		t.Fatalf("changedFiles failed under the hostile environment: %v", err)
	}
	want := []string{"a/a.go"}
	if !sameStrings(got, want) {
		t.Errorf("changedFiles = %q, want the given repository's diff %q (the decoy answers otherwise)", got, want)
	}
	if _, err := os.Stat(trace); err == nil {
		t.Errorf("the child Git wrote trace output to %s: the inherited GIT_TRACE2_EVENT survived", trace)
	} else if !os.IsNotExist(err) {
		t.Fatalf("cannot check the trace target: %v", err)
	}
}
