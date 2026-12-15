package gittree_test

// SOH-634: a bare Owned file name resolves, at settle, against the files
// recorded at the dispatch's git_head — exactly one candidate covers that
// path; zero or several cover nothing beyond the root file. The full-path
// and glob controls keep today's cover.

import (
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	"github.com/djalmajr/soho/internal/gittree"
	"github.com/djalmajr/soho/internal/platform"
)

func TestOwnedBareCandidatesAtHead(t *testing.T) {
	f := newDiffFixtureFiles(t, "# Owned files\n- `x.go`\n", "Completed.\n", "implementer", map[string]string{
		"internal/a/x.go": "package a\n",
		"src/b.go":        "package b\n",
	})
	if got, ok := gittree.OwnedBareCandidatesAtHead(f.env, f.tree, f.head, "x.go"); !ok || !reflect.DeepEqual(got, []string{"internal/a/x.go"}) {
		t.Fatalf("[E1] at-head candidates = %v ok=%v, want [internal/a/x.go]", got, ok)
	}
	if got, ok := gittree.OwnedBareCandidates(f.env, f.tree, "x.go"); !ok || !reflect.DeepEqual(got, []string{"internal/a/x.go"}) {
		t.Fatalf("[E1] live candidates = %v ok=%v, want [internal/a/x.go]", got, ok)
	}
	if got, ok := gittree.OwnedBareCandidatesAtHead(f.env, f.tree, f.head, "ghost.go"); !ok || len(got) != 0 {
		t.Fatalf("[E3] ghost candidates = %v ok=%v, want none", got, ok)
	}
	if got := gittree.BareNameCandidates([]string{"x.go", "a/x.go", "a/y.go"}, "x.go"); !reflect.DeepEqual(got, []string{"x.go", "a/x.go"}) {
		t.Fatalf("root counts as a candidate: %v", got)
	}
	for _, name := range []string{"x.go", "Makefile"} {
		if !gittree.IsBareOwnedName(name) {
			t.Fatalf("%q must be bare", name)
		}
	}
	for _, name := range []string{"", ".", "..", "a/x.go", "*.go", "x?.go", "src/", "\x00new tests"} {
		if gittree.IsBareOwnedName(name) {
			t.Fatalf("%q must not be bare", name)
		}
	}
}

func TestDiffOwnedBareSettleOneCandidate(t *testing.T) {
	f := newDiffFixtureFiles(t, "# Owned files\n- `x.go`\n", "Completed.\n", "implementer", map[string]string{
		"internal/a/x.go": "package a\n",
		"src/b.go":        "package b\n",
	})
	diffWrite(t, filepath.Join(f.tree, "internal", "a", "x.go"), "package a\n// changed\n")
	value, _, stderr := f.wait(t)
	if value["outside_owned"] != nil {
		t.Fatalf("[E1] outside_owned = %v, want none (stderr=%s)", value["outside_owned"], stderr)
	}
}

func TestDiffOwnedBareSettleSeveralCandidatesCoverNothing(t *testing.T) {
	f := newDiffFixtureFiles(t, "# Owned files\n- `x.go`\n", "Completed.\n", "implementer", map[string]string{
		"internal/a/x.go": "package a\n",
		"internal/b/x.go": "package b\n",
	})
	diffWrite(t, filepath.Join(f.tree, "internal", "a", "x.go"), "package a\n// changed\n")
	value, _, _ := f.wait(t)
	if !reflect.DeepEqual(value["outside_owned"], []any{"internal/a/x.go"}) {
		t.Fatalf("[E2] outside_owned = %v, want [internal/a/x.go]", value["outside_owned"])
	}
}

func TestDiffOwnedBareSettleAtRecordedHead(t *testing.T) {
	f := newDiffFixtureFiles(t, "# Owned files\n- `x.go`\n", "Completed.\n", "implementer", map[string]string{
		"internal/a/x.go": "package a\n",
		"src/b.go":        "package b\n",
	})
	// The tree gains a second x.go after dispatch (staged, so the live
	// index lists it): resolution at the recorded git_head still sees one.
	diffWrite(t, filepath.Join(f.tree, "internal", "b", "x.go"), "package b\n")
	git, err := exec.LookPath("git")
	if err != nil {
		t.Skip("real git unavailable")
	}
	env := platform.Env{}
	for key, value := range f.env {
		switch strings.ToUpper(key) {
		case "GIT_DIR", "GIT_WORK_TREE", "GIT_INDEX_FILE":
			continue
		}
		env[key] = value
	}
	cmd := exec.Command(git, "-C", f.tree, "add", "internal/b/x.go")
	cmd.Env = env.List()
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("git add: %v %s", err, out)
	}
	diffWrite(t, filepath.Join(f.tree, "internal", "a", "x.go"), "package a\n// changed\n")
	value, _, _ := f.wait(t)
	if !reflect.DeepEqual(value["outside_owned"], []any{"internal/b/x.go"}) {
		t.Fatalf("[E4] outside_owned = %v, want only [internal/b/x.go]", value["outside_owned"])
	}
}

func TestDiffOwnedBareSettleControls(t *testing.T) {
	for name, owned := range map[string]string{
		"full path": "# Owned files\n- internal/a/x.go\n",
		"glob":      "# Owned files\n- `internal/*/x.go`\n",
	} {
		t.Run(name, func(t *testing.T) {
			f := newDiffFixtureFiles(t, owned, "Completed.\n", "implementer", map[string]string{
				"internal/a/x.go": "package a\n",
				"src/b.go":        "package b\n",
			})
			diffWrite(t, filepath.Join(f.tree, "internal", "a", "x.go"), "package a\n// changed\n")
			value, _, stderr := f.wait(t)
			if value["outside_owned"] != nil {
				t.Fatalf("[E5] outside_owned = %v, want none (stderr=%s)", value["outside_owned"], stderr)
			}
		})
	}
}

func TestOwnedBareCandidatesNotAGitTree(t *testing.T) {
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "x.go"), []byte("package x\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	git, err := exec.LookPath("git")
	if err != nil {
		t.Skip("real git unavailable")
	}
	env := platform.Env{"PATH": filepath.Dir(git), "HOME": dir, "GIT_CONFIG_NOSYSTEM": "1"}
	if _, ok := gittree.OwnedBareCandidates(env, dir, "x.go"); ok {
		t.Fatal("a non-tree must not list candidates")
	}
	if _, ok := gittree.OwnedBareCandidatesAtHead(env, dir, strings.Repeat("0", 40), "x.go"); ok {
		t.Fatal("an unknown head must not list candidates")
	}
}
