package cli

// SOH-879 stage 3a: every Git call of the cli copy, guard, snapshot and
// worktree commands runs under the shared scrub (cliGitEnv → gitenv.Scrub).
// These tests inherit the hostile environment the scout map describes —
// GIT_DIR+GIT_WORK_TREE, GIT_CONFIG_PARAMETERS, a GIT_CONFIG_COUNT pair,
// GIT_OBJECT_DIRECTORY and GIT_CEILING_DIRECTORIES pointing at another
// repository — and assert each command still acts on the source project.
// Every assertion goes through the production path: the command Run or the
// function the command calls, never a copy of the scrub itself.

import (
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/djalmajr/soho/internal/core"
	"github.com/djalmajr/soho/internal/platform"
	"github.com/djalmajr/soho/internal/testutil"
	"github.com/djalmajr/soho/internal/testutil/fakecli"
)

// soh879HostileGitKeys are the hostile variables the brief names, every
// repository redirect pointing at otherRepo. The values stay path-free and
// parseable (a fixture root may hold spaces): the redirect itself comes from
// GIT_DIR/GIT_WORK_TREE, and an inherited GIT_CONFIG_PARAMETERS or pair
// must not answer regardless of its content.
func soh879HostileGitKeys(otherRepo string) platform.Env {
	return platform.Env{
		"GIT_DIR":                 filepath.Join(otherRepo, ".git"),
		"GIT_WORK_TREE":           otherRepo,
		"GIT_CONFIG_PARAMETERS":   "'core.autocrlf=false'",
		"GIT_CONFIG_COUNT":        "1",
		"GIT_CONFIG_KEY_0":        "core.autocrlf",
		"GIT_CONFIG_VALUE_0":      "false",
		"GIT_OBJECT_DIRECTORY":    filepath.Join(otherRepo, ".git", "objects"),
		"GIT_CEILING_DIRECTORIES": filepath.Dir(otherRepo),
	}
}

// soh879InitRepo creates a committed repository at dir with the clean,
// identity-set environment the fixtures use (never the hostile one).
func soh879InitRepo(t *testing.T, dir string) {
	t.Helper()
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	soh879Git(t, dir, "init", "-q")
	soh879Git(t, dir, "commit", "-q", "--allow-empty", "-m", "fixture")
}

func soh879Git(t *testing.T, dir string, args ...string) string {
	t.Helper()
	gitPath, err := exec.LookPath("git")
	if err != nil {
		t.Skip("git is not available on PATH")
	}
	cmd := exec.Command(gitPath, args...)
	cmd.Dir = dir
	cmd.Env = append(testutil.CleanEnv(t),
		"GIT_CONFIG_GLOBAL="+os.DevNull, "GIT_CONFIG_SYSTEM="+os.DevNull,
		"GIT_AUTHOR_NAME=fixture", "GIT_AUTHOR_EMAIL=fixture@example.invalid",
		"GIT_COMMITTER_NAME=fixture", "GIT_COMMITTER_EMAIL=fixture@example.invalid")
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("git %v: %v\n%s", args, err, out)
	}
	return string(out)
}

func soh879GitOutput(t *testing.T, dir string, args ...string) string {
	t.Helper()
	gitPath, err := exec.LookPath("git")
	if err != nil {
		t.Skip("git is not available on PATH")
	}
	cmd := exec.Command(gitPath, args...)
	cmd.Dir = dir
	cmd.Env = append(testutil.CleanEnv(t),
		"GIT_CONFIG_GLOBAL="+os.DevNull, "GIT_CONFIG_SYSTEM="+os.DevNull)
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("git %v: %v\n%s", args, err, out)
	}
	return string(out)
}

// TestSoh879MutationCopyHostileGitEnv proves (a): `soho mutation-copy`
// copies the source worktree's tracked files, never the other repository
// the hostile environment points Git at.
func TestSoh879MutationCopyHostileGitEnv(t *testing.T) {
	f := newMutationCopyFixture(t)
	other := filepath.Join(f.root, "other")
	gitRepoAll(t, f, other, "other.txt", "other repository\n")
	otherHead := strings.TrimSpace(fixtureGit(t, f, other, "rev-parse", "HEAD"))

	dest := filepath.Join(f.root, "copy")
	if err := os.Mkdir(dest, 0o700); err != nil {
		t.Fatal(err)
	}
	code, out, errOut := runMutationCopyCmd(t, f, f.root, soh879HostileGitKeys(other),
		"--source", f.source, "--dest", dest)
	if code != 0 {
		t.Fatalf("code=%d out=%q err=%q; want the copy to succeed under the hostile environment", code, out, errOut)
	}
	got := decodedCopy(t, out)
	if got.Source != f.source || got.Copy != dest {
		t.Fatalf("source=%q copy=%q; want %q / %q", got.Source, got.Copy, f.source, dest)
	}
	// The fixture's three committed files (.gitignore, tracked.txt,
	// sub/deep.txt): the other repository contributes none of its own.
	if got.Files != 3 {
		t.Fatalf("files=%d; want 3 (the source worktree's files, never the other repository's)\n%s", got.Files, out)
	}
	if content, err := os.ReadFile(filepath.Join(dest, "tracked.txt")); err != nil || string(content) != "v1\n" {
		t.Fatalf("tracked.txt was not copied from the source: %q %v", content, err)
	}
	if _, err := os.Stat(filepath.Join(dest, "other.txt")); !os.IsNotExist(err) {
		t.Fatal("the other repository's file was copied")
	}
	if content, err := os.ReadFile(filepath.Join(dest, "sub", "deep.txt")); err != nil || string(content) != "deep\n" {
		t.Fatalf("sub/deep.txt missing: %q %v", content, err)
	}
	// The other repository is untouched, not only uncopied.
	if head := strings.TrimSpace(fixtureGit(t, f, other, "rev-parse", "HEAD")); head != otherHead {
		t.Fatalf("the other repository changed: %s != %s", head, otherHead)
	}
}

// TestSoh879MutationGuardHostileGitEnv proves (b): the guard names the
// source's repository top, not the other repository the hostile environment
// points Git at. The copy sits inside the source's main repository while the
// source itself is a linked worktree of it, so the only check that can fire
// is copy-outside-repository.
func TestSoh879MutationGuardHostileGitEnv(t *testing.T) {
	root, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	repoA := filepath.Join(root, "repo")
	wt := filepath.Join(root, "wt")
	other := filepath.Join(root, "other")
	soh879InitRepo(t, repoA)
	soh879Git(t, repoA, "worktree", "add", "--detach", wt)
	copyDir := filepath.Join(repoA, "copy")
	if err := os.Mkdir(copyDir, 0o700); err != nil {
		t.Fatal(err)
	}
	soh879InitRepo(t, other)

	env := make(platform.Env)
	testutil.MergeEnv(env, testutil.CleanEnv(t))
	env["HOME"] = filepath.Join(root, "home")
	env["XDG_CONFIG_HOME"] = filepath.Join(root, "config")
	for key, value := range soh879HostileGitKeys(other) {
		env[key] = value
	}
	code, out, errOut := runIn(t, []string{"mutation-guard", copyDir, "--source", wt}, env, root)
	if code != 1 {
		t.Fatalf("code=%d out=%q err=%q; want the repository refusal naming the source's top", code, out, errOut)
	}
	want := "fail copy-outside-repository: the copy is inside the repository at " + repoA
	if !strings.Contains(out, want) {
		t.Fatalf("out=%q; want %q", out, want)
	}
	if errOut != "" {
		t.Fatalf("stderr=%q; want the refusal on stdout only", errOut)
	}
}

// TestSoh879ReviewSnapshotHostileGitEnv proves (c): `soho review-snapshot`
// snapshots the source's index and diff, answering every probe from the
// source repository and leaving the other repository alone. The snapshot's
// private GIT_INDEX_FILE (set after the scrub) still works.
func TestSoh879ReviewSnapshotHostileGitEnv(t *testing.T) {
	f := newSnapshotFixture(t)
	other := filepath.Join(f.root, "other")
	gitRepoAll(t, f.mutationCopyFixture, other, "other.txt", "other repository\n")
	otherHead := strings.TrimSpace(fixtureGit(t, f.mutationCopyFixture, other, "rev-parse", "HEAD"))

	base := strings.TrimSpace(fixtureGit(t, f.mutationCopyFixture, f.src, "rev-parse", "HEAD"))
	refs := fixtureGit(t, f.mutationCopyFixture, f.src, "show-ref")
	hostile := soh879HostileGitKeys(other)
	for key, value := range hostile {
		f.env[key] = value
	}
	code, out, stderr := f.run(t, "review-snapshot", f.src, "--base", base)
	for key := range hostile {
		delete(f.env, key)
	}
	if code != 0 {
		t.Fatalf("exit=%d out=%s err=%s; want the snapshot under the hostile environment", code, out, stderr)
	}
	var obj map[string]string
	if err := json.Unmarshal([]byte(out), &obj); err != nil {
		t.Fatalf("stdout is not the snapshot JSON: %v\n%s", err, out)
	}
	if obj["base"] != base {
		t.Fatalf("base=%q want %q; the probe answered another repository", obj["base"], base)
	}
	if got := strings.TrimSpace(fixtureGit(t, f.mutationCopyFixture, f.src, "rev-parse", obj["sha"]+"^")); got != base {
		t.Fatalf("parent=%s base=%s; the snapshot sha is not the source's", got, base)
	}
	if got := fixtureGit(t, f.mutationCopyFixture, f.src, "show-ref"); got != refs {
		t.Fatalf("refs changed: %s / %s", refs, got)
	}
	if got := strings.TrimSpace(fixtureGit(t, f.mutationCopyFixture, obj["snapshot"], "rev-parse", "--abbrev-ref", "HEAD")); got != "HEAD" {
		t.Fatalf("snapshot not detached: %s", got)
	}
	if head := strings.TrimSpace(fixtureGit(t, f.mutationCopyFixture, other, "rev-parse", "HEAD")); head != otherHead {
		t.Fatalf("the other repository changed: %s != %s", head, otherHead)
	}
}

// TestSoh879WorktreeHostileGitEnv proves (d): `soho worktree` add and rm act
// on the project's worktrees and leave the other repository's worktree alone,
// and the empty-leftover list probe reads the project's worktree list.
func TestSoh879WorktreeHostileGitEnv(t *testing.T) {
	f := newCopiesFixture(t, []fakecli.Rule{})
	swapWorktreeProcessCwds(t, func() ([]platform.OrphanProc, error) { return nil, nil })
	other := filepath.Join(f.root, "other")
	soh879InitRepo(t, other)
	otherWorktree := filepath.Join(other, ".worktrees", "x")
	soh879Git(t, other, "worktree", "add", "-q", otherWorktree)
	otherHead := strings.TrimSpace(soh879GitOutput(t, other, "rev-parse", "HEAD"))
	hostile := f.env.Clone()
	for key, value := range soh879HostileGitKeys(other) {
		hostile[key] = value
	}

	// rm: the registered worktree of the project is removed; the other
	// repository's worktree and HEAD stay.
	if code, _, _ := f.run(t, f.env, "worktree", "add", "w1", "--branch", "soho/w1"); code != 0 {
		t.Fatalf("add exited %d", code)
	}
	dir := filepath.Join(f.repo, ".worktrees", "w1")
	code, out, errOut := f.run(t, hostile, "worktree", "rm", "w1")
	if code != 0 || errOut != "" {
		t.Fatalf("rm under the hostile environment: code=%d out=%q err=%q; want the project's worktree removed", code, out, errOut)
	}
	if !strings.Contains(out, "removed "+dir) || !strings.Contains(out, "branch soho/w1 was merged and is deleted") {
		t.Fatalf("out=%q; want the removed and deleted lines", out)
	}
	if _, err := os.Lstat(dir); !os.IsNotExist(err) {
		t.Fatalf("the worktree directory stayed: %v", err)
	}
	if _, err := os.Lstat(otherWorktree); err != nil {
		t.Fatalf("the other repository's worktree was touched: %v", err)
	}
	if head := strings.TrimSpace(soh879GitOutput(t, other, "rev-parse", "HEAD")); head != otherHead {
		t.Fatalf("the other repository changed: %s != %s", head, otherHead)
	}
	if worktreeBranchExists(t, f, "soho/w1") {
		t.Fatal("the branch of the removed worktree stayed in the project repository")
	}

	// add: the new worktree lands in the project repository, registered in
	// its list, never in the other repository's.
	code, _, errOut = f.run(t, hostile, "worktree", "add", "w2", "--branch", "soho/w2")
	if code != 0 {
		t.Fatalf("add under the hostile environment: code=%d err=%q", code, errOut)
	}
	w2 := filepath.Join(f.repo, ".worktrees", "w2")
	if !worktreeBranchExists(t, f, "soho/w2") {
		t.Fatal("the branch was not created in the project repository")
	}
	list := soh879GitOutput(t, f.repo, "worktree", "list", "--porcelain")
	if !strings.Contains(list, "worktree "+gitWorktreePath(w2)) {
		t.Fatalf("the project's worktree list lacks the new worktree:\n%s", list)
	}
	otherList := soh879GitOutput(t, other, "worktree", "list", "--porcelain")
	if strings.Contains(otherList, gitWorktreePath(w2)) {
		t.Fatalf("the other repository registered the new worktree:\n%s", otherList)
	}

	// The empty-leftover probe (:374) lists the project's worktrees: an
	// emptied registered worktree is still listed, so it is not a leftover;
	// an empty directory the project does not list is one.
	empty := filepath.Join(f.root, "wt-empty")
	soh879Git(t, f.repo, "worktree", "add", "--detach", empty)
	entries, err := os.ReadDir(empty)
	if err != nil {
		t.Fatal(err)
	}
	for _, entry := range entries {
		if err := os.RemoveAll(filepath.Join(empty, entry.Name())); err != nil {
			t.Fatal(err)
		}
	}
	if worktreeEmptyLeftover(f.repo, empty, hostile) {
		t.Fatal("an emptied registered worktree was called a leftover under the hostile environment")
	}
	stray := filepath.Join(f.root, "stray")
	if err := os.Mkdir(stray, 0o700); err != nil {
		t.Fatal(err)
	}
	if !worktreeEmptyLeftover(f.repo, stray, hostile) {
		t.Fatal("an empty unregistered directory is a leftover")
	}

	rows, _, err := core.ReadWorktrees(f.stateDir(t), f.repo)
	if err != nil {
		t.Fatal(err)
	}
	paths := make([]string, 0, len(rows))
	for _, row := range rows {
		paths = append(paths, row.Path)
	}
	if len(paths) != 1 || paths[0] != w2 {
		t.Fatalf("registry rows=%v; want only %s (the removed worktree's line dropped)", rows, w2)
	}
}
