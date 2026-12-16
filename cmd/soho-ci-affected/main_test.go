package main

import (
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"sort"
	"strings"
	"testing"

	"github.com/djalmajr/soho/internal/testutil"
)

var testBinary string

// TestMain builds the command once; the tests run it in the fixture
// repository as a child process, the same entry point the workflow uses.
func TestMain(m *testing.M) {
	tmp, err := os.MkdirTemp("", "soho-ci-affected-bin-*")
	if err != nil {
		fmt.Fprintln(os.Stderr, "build soho-ci-affected:", err)
		os.Exit(1)
	}
	// go build writes the binary at the exact -o path; Windows exec only
	// runs a name that carries the .exe suffix.
	name := "soho-ci-affected"
	if runtime.GOOS == "windows" {
		name += ".exe"
	}
	testBinary = filepath.Join(tmp, name)
	cmd := exec.Command("go", "build", "-o", testBinary, ".")
	cmd.Stdout = os.Stdout
	cmd.Stderr = os.Stderr
	if err := cmd.Run(); err != nil {
		fmt.Fprintln(os.Stderr, "build soho-ci-affected:", err)
		os.RemoveAll(tmp)
		os.Exit(1)
	}
	code := m.Run()
	os.RemoveAll(tmp)
	os.Exit(code)
}

// copyFixture copies a testdata fixture module into a fresh temp dir.
func copyFixture(t *testing.T, name string) string {
	t.Helper()
	src := filepath.Join("testdata", name)
	dst := t.TempDir()
	err := filepath.Walk(src, func(p string, info os.FileInfo, err error) error {
		if err != nil {
			return err
		}
		rel, err := filepath.Rel(src, p)
		if err != nil {
			return err
		}
		if rel == "." {
			return nil
		}
		target := filepath.Join(dst, rel)
		if info.IsDir() {
			return os.MkdirAll(target, 0o755)
		}
		data, err := os.ReadFile(p)
		if err != nil {
			return err
		}
		return os.WriteFile(target, data, info.Mode().Perm())
	})
	if err != nil {
		t.Fatalf("copy fixture %s: %v", name, err)
	}
	return dst
}

func fixtureEnv(t *testing.T) []string {
	t.Helper()
	return testutil.HermeticGitEnv(testutil.CleanEnv(t))
}

func gitOut(t *testing.T, root string, env []string, args ...string) string {
	t.Helper()
	cmd := exec.Command("git", append([]string{"-C", root}, args...)...)
	cmd.Env = env
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("git %v in %s: %v\n%s", args, root, err, out)
	}
	return strings.TrimSpace(string(out))
}

// setupFixtureRepo copies the fixture, initializes a git repository and
// commits the initial state, returning the repo root and its base commit.
func setupFixtureRepo(t *testing.T, name string) (string, string) {
	t.Helper()
	root := copyFixture(t, name)
	env := fixtureEnv(t)
	gitOut(t, root, env, "init", "-q", "-b", "main")
	gitOut(t, root, env, "config", "user.email", "soho-test@invalid")
	gitOut(t, root, env, "config", "user.name", "Soho Test")
	gitOut(t, root, env, "add", "-A")
	gitOut(t, root, env, "commit", "-q", "-m", "fixture")
	return root, gitOut(t, root, env, "rev-parse", "HEAD")
}

// changeFixtureFile rewrites one file, commits and returns the new head SHA.
func changeFixtureFile(t *testing.T, root string, env []string, change string, content string) string {
	t.Helper()
	p := filepath.Join(root, filepath.FromSlash(change))
	if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(p, []byte(content), 0o644); err != nil {
		t.Fatal(err)
	}
	gitOut(t, root, env, "add", "-A")
	gitOut(t, root, env, "commit", "-q", "-m", "change "+change)
	return gitOut(t, root, env, "rev-parse", "HEAD")
}

// runAffected runs the built command in the fixture repository and returns
// its stdout (exit code expected to be 0).
func runAffected(t *testing.T, root string, env []string, base, head string) string {
	t.Helper()
	cmd := exec.Command(testBinary, "--base", base, "--head", head)
	cmd.Dir = root
	cmd.Env = env
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("soho-ci-affected --base %s --head %s: %v\n%s", base, head, err, out)
	}
	return string(out)
}

func TestReverseDependencyExpansion(t *testing.T) {
	root, base := setupFixtureRepo(t, "graph")
	env := fixtureEnv(t)
	head := changeFixtureFile(t, root, env, "a/a.go", "package a\n\nfunc A() int { return 2 }\n")

	got := runAffected(t, root, env, base, head)

	want := []string{
		"example.com/graph/a",
		"example.com/graph/b",
		"example.com/graph/c",
	}
	gotPackages := splitOutput(got)
	if !sameStrings(gotPackages, want) {
		t.Fatalf("affected packages = %q, want %q", gotPackages, want)
	}
}

func TestEmbeddedFileChangeAffectsEmbedderAndItsImporter(t *testing.T) {
	root, base := setupFixtureRepo(t, "graph")
	env := fixtureEnv(t)
	head := changeFixtureFile(t, root, env, "res/data.txt", "changed\n")

	got := runAffected(t, root, env, base, head)

	want := []string{
		"example.com/graph/d",
		"example.com/graph/res",
	}
	gotPackages := splitOutput(got)
	if !sameStrings(gotPackages, want) {
		t.Fatalf("affected packages = %q, want %q", gotPackages, want)
	}
}

func TestGoModChangeAffectsEveryPackage(t *testing.T) {
	root, base := setupFixtureRepo(t, "graph")
	env := fixtureEnv(t)
	head := changeFixtureFile(t, root, env, "go.mod", "module example.com/graph\n\ngo 1.25\n\n// touched\n")

	got := runAffected(t, root, env, base, head)

	want := []string{
		"example.com/graph/a",
		"example.com/graph/b",
		"example.com/graph/c",
		"example.com/graph/d",
		"example.com/graph/res",
	}
	gotPackages := splitOutput(got)
	if !sameStrings(gotPackages, want) {
		t.Fatalf("affected packages = %q, want %q", gotPackages, want)
	}
}

func TestWorkflowFileChangeAffectsEveryPackage(t *testing.T) {
	root, base := setupFixtureRepo(t, "graph")
	env := fixtureEnv(t)
	head := changeFixtureFile(t, root, env, ".github/workflows/extra.yml", "name: extra\n\non: [push]\n\njobs: {}\n")

	got := runAffected(t, root, env, base, head)

	want := []string{
		"example.com/graph/a",
		"example.com/graph/b",
		"example.com/graph/c",
		"example.com/graph/d",
		"example.com/graph/res",
	}
	gotPackages := splitOutput(got)
	if !sameStrings(gotPackages, want) {
		t.Fatalf("affected packages = %q, want %q", gotPackages, want)
	}
}

func TestOnlyDocChangePrintsNothing(t *testing.T) {
	root, base := setupFixtureRepo(t, "graph")
	env := fixtureEnv(t)
	head := changeFixtureFile(t, root, env, "README.md", "# Changed\n")

	got := runAffected(t, root, env, base, head)

	if strings.TrimSpace(got) != "" {
		t.Fatalf("affected packages = %q, want empty output", got)
	}
}

func TestSameCommitPrintsNothing(t *testing.T) {
	root, base := setupFixtureRepo(t, "graph")
	env := fixtureEnv(t)

	got := runAffected(t, root, env, base, base)

	if strings.TrimSpace(got) != "" {
		t.Fatalf("affected packages = %q, want empty output", got)
	}
}

func TestDocFileWithSpacesInNamePrintsNothing(t *testing.T) {
	root, base := setupFixtureRepo(t, "spaces")
	env := fixtureEnv(t)
	head := changeFixtureFile(t, root, env, "data with spaces.txt", "changed\n")

	got := runAffected(t, root, env, base, head)

	if strings.TrimSpace(got) != "" {
		t.Fatalf("affected packages = %q, want empty output", got)
	}
}

func TestGoFileWithSpacesInNameAffectsItsPackage(t *testing.T) {
	root, base := setupFixtureRepo(t, "spaces")
	env := fixtureEnv(t)
	head := changeFixtureFile(t, root, env, "script with spaces.go", "package spaces\n\nfunc S() int { return 1 }\n")

	got := runAffected(t, root, env, base, head)

	want := []string{"example.com/spaces"}
	gotPackages := splitOutput(got)
	if !sameStrings(gotPackages, want) {
		t.Fatalf("affected packages = %q, want %q", gotPackages, want)
	}
}

func TestTestImportsAffectTestOnlyImporters(t *testing.T) {
	root, base := setupFixtureRepo(t, "testimports")
	env := fixtureEnv(t)
	head := changeFixtureFile(t, root, env, "helper/helper.go", "package helper\n\nfunc Value() int { return 2 }\n")

	got := runAffected(t, root, env, base, head)

	want := []string{
		"example.com/testimports/helper",
		"example.com/testimports/in_test",
		"example.com/testimports/prod",
		"example.com/testimports/x_test",
	}
	gotPackages := splitOutput(got)
	if !sameStrings(gotPackages, want) {
		t.Fatalf("affected packages = %q, want %q", gotPackages, want)
	}
}

func TestDeletedGoFileFromRemainingPackageSelectsSourcePackage(t *testing.T) {
	root, base := setupFixtureRepo(t, "rename")
	env := fixtureEnv(t)
	gitOut(t, root, env, "rm", "old/one.go")
	gitOut(t, root, env, "commit", "-q", "-m", "delete one file")
	head := gitOut(t, root, env, "rev-parse", "HEAD")

	got := runAffected(t, root, env, base, head)

	want := []string{"example.com/rename/old"}
	gotPackages := splitOutput(got)
	if !sameStrings(gotPackages, want) {
		t.Fatalf("affected packages = %q, want %q", gotPackages, want)
	}
}

func TestRenamedGoFileSelectsSourcePackage(t *testing.T) {
	root, base := setupFixtureRepo(t, "rename")
	env := fixtureEnv(t)
	if err := os.MkdirAll(filepath.Join(root, "new"), 0o755); err != nil {
		t.Fatal(err)
	}
	gitOut(t, root, env, "mv", "old/one.go", "new/one.go")
	if err := os.WriteFile(filepath.Join(root, "new", "one.go"), []byte("package new\n\nfunc One() int { return 1 }\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	gitOut(t, root, env, "add", "-A")
	gitOut(t, root, env, "commit", "-q", "-m", "rename")
	head := gitOut(t, root, env, "rev-parse", "HEAD")

	got := runAffected(t, root, env, base, head)

	want := []string{
		"example.com/rename/new",
		"example.com/rename/old",
	}
	gotPackages := splitOutput(got)
	if !sameStrings(gotPackages, want) {
		t.Fatalf("affected packages = %q, want %q", gotPackages, want)
	}
}

// setupGraphWithArchtest copies the graph fixture and adds an
// internal/archtest package to it, committing that as the base commit.
// The graph fixture itself carries no such package, which the absent-case
// test below relies on.
func setupGraphWithArchtest(t *testing.T) (string, []string, string) {
	t.Helper()
	root, _ := setupFixtureRepo(t, "graph")
	env := fixtureEnv(t)
	base := changeFixtureFile(t, root, env, "internal/archtest/arch.go", "package archtest\n\nfunc Arch() int { return 1 }\n")
	return root, env, base
}

func TestUnrelatedGoChangeAlsoSelectsWholeTreePackage(t *testing.T) {
	root, env, base := setupGraphWithArchtest(t)
	head := changeFixtureFile(t, root, env, "a/a.go", "package a\n\nfunc A() int { return 2 }\n")

	got := runAffected(t, root, env, base, head)

	want := []string{
		"example.com/graph/a",
		"example.com/graph/b",
		"example.com/graph/c",
		"example.com/graph/internal/archtest",
	}
	if gotPackages := splitOutput(got); !sameStrings(gotPackages, want) {
		t.Fatalf("affected packages = %q, want %q", gotPackages, want)
	}
}

func TestWholeTreePackageNotSelectedWhenOnlyDocChanges(t *testing.T) {
	root, env, base := setupGraphWithArchtest(t)
	head := changeFixtureFile(t, root, env, "README.md", "# Changed\n")

	got := runAffected(t, root, env, base, head)

	if strings.TrimSpace(got) != "" {
		t.Fatalf("affected packages = %q, want empty output", got)
	}
}

func TestWholeTreePackageListedOnceWhenItChangesItself(t *testing.T) {
	root, env, base := setupGraphWithArchtest(t)
	head := changeFixtureFile(t, root, env, "internal/archtest/arch.go", "package archtest\n\nfunc Arch() int { return 2 }\n")

	got := runAffected(t, root, env, base, head)

	if count := strings.Count(got, "example.com/graph/internal/archtest"); count != 1 {
		t.Fatalf("archtest listed %d times in %q, want once", count, got)
	}
	want := []string{"example.com/graph/internal/archtest"}
	if gotPackages := splitOutput(got); !sameStrings(gotPackages, want) {
		t.Fatalf("affected packages = %q, want %q", gotPackages, want)
	}
}

func TestWholeTreePackageAbsentFromPackageListIsSkipped(t *testing.T) {
	root, base := setupFixtureRepo(t, "graph")
	env := fixtureEnv(t)
	head := changeFixtureFile(t, root, env, "a/a.go", "package a\n\nfunc A() int { return 2 }\n")

	got := runAffected(t, root, env, base, head)

	want := []string{
		"example.com/graph/a",
		"example.com/graph/b",
		"example.com/graph/c",
	}
	if gotPackages := splitOutput(got); !sameStrings(gotPackages, want) {
		t.Fatalf("affected packages = %q, want %q", gotPackages, want)
	}
}

func splitOutput(out string) []string {
	var packages []string
	for _, line := range strings.Split(out, "\n") {
		line = strings.TrimSpace(line)
		if line != "" {
			packages = append(packages, line)
		}
	}
	sort.Strings(packages)
	return packages
}

func sameStrings(got, want []string) bool {
	if len(got) != len(want) {
		return false
	}
	for i := range got {
		if got[i] != want[i] {
			return false
		}
	}
	return true
}

// SOH-282: rest-packages is the `rest` shard's package list: every
// package except the internal/cli tree, sorted, with a sibling such
// as internal/clix kept in the rest.
func TestSoh282RestPackagesExcludeInternalCLI(t *testing.T) {
	root := t.TempDir()
	pkg := func(importPath, rel string) goPackage {
		dir := root
		if rel != "" {
			dir = filepath.Join(root, filepath.FromSlash(rel))
		}
		return goPackage{ImportPath: importPath, Dir: dir}
	}
	packages := []goPackage{
		pkg("example.com/m/internal/cli/sub", "internal/cli/sub"),
		pkg("example.com/m/internal/other", "internal/other"),
		pkg("example.com/m/internal/cli", "internal/cli"),
		pkg("example.com/m", ""),
		pkg("example.com/m/internal/clix", "internal/clix"),
		pkg("example.com/m/cmd/tool", "cmd/tool"),
	}
	want := []string{
		"example.com/m",
		"example.com/m/cmd/tool",
		"example.com/m/internal/clix",
		"example.com/m/internal/other",
	}
	if got := restPackagePaths(packages, root); !sameStrings(got, want) {
		t.Fatalf("restPackagePaths = %q, want %q", got, want)
	}
}

// SOH-282: the rest-packages subcommand runs through the same binary
// entry point the workflow uses; the graph fixture has no internal/cli
// package, so it lists every fixture package.
func TestSoh282RestPackagesBinaryListsFixturePackages(t *testing.T) {
	root, _ := setupFixtureRepo(t, "graph")
	cmd := exec.Command(testBinary, "rest-packages")
	cmd.Dir = root
	cmd.Env = fixtureEnv(t)
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("rest-packages: %v\n%s", err, out)
	}
	want := []string{
		"example.com/graph/a",
		"example.com/graph/b",
		"example.com/graph/c",
		"example.com/graph/d",
		"example.com/graph/res",
	}
	if got := splitOutput(string(out)); !sameStrings(got, want) {
		t.Fatalf("rest-packages = %q, want %q", got, want)
	}
}

// The whole-tree list names the packages whose tests read the tree without
// importing it; dropping one lets a card PR break it unnoticed (SOH-701).
func TestWholeTreePackagesList(t *testing.T) {
	want := []string{"internal/archtest", "skills"}
	if len(wholeTreePackages) != len(want) {
		t.Fatalf("wholeTreePackages = %q, want %q", wholeTreePackages, want)
	}
	for i := range want {
		if wholeTreePackages[i] != want[i] {
			t.Fatalf("wholeTreePackages = %q, want %q", wholeTreePackages, want)
		}
	}
}
