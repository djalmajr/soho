package gittree_test

import (
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"strconv"
	"strings"
	"testing"

	"github.com/djalmajr/soho/internal/gittree"
)

// mergeFixtureEnv is the fixture env minus the selectors the fixture
// plants to prove the audit cleans them.
func mergeFixtureEnv(f *diffFixture) []string {
	env := []string{}
	for k, v := range f.env {
		switch strings.ToUpper(k) {
		case "GIT_DIR", "GIT_WORK_TREE", "GIT_INDEX_FILE":
			continue
		}
		env = append(env, k+"="+v)
	}
	return env
}

// mergeFixtureGit runs real Git in f.tree with the fixture env minus the
// selectors the fixture plants to prove the audit cleans them.
func mergeFixtureGit(t *testing.T, f *diffFixture, args ...string) string {
	t.Helper()
	gitBin, err := exec.LookPath("git")
	if err != nil {
		t.Skip("real git unavailable")
	}
	cmd := exec.Command(gitBin, append([]string{"-C", f.tree}, args...)...)
	cmd.Env = mergeFixtureEnv(f)
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("git %v: %v\n%s", args, err, out)
	}
	return strings.TrimSpace(string(out))
}

// newMergeDiffFixture builds a repository where `other` changes three
// files, HEAD changes two of them differently, and then — per mode —
// starts a merge the worker finishes (mode "merge"/"broken") or the
// worker edits all three with no merge in progress (mode "control").
// The recorded dispatch head is HEAD at the moment the worker starts,
// so `other`'s commits are not the worker's. None of the three files
// is owned.
func newMergeDiffFixture(t *testing.T, mode string) *diffFixture {
	t.Helper()
	files := map[string]string{
		"src/a.go":     "package a\n",
		"clean.txt":    "clean base\n",
		"conflict.txt": "conflict base\n",
		"edited.txt":   "l1 base\nl2\nl3\nl4\nl5\nl6 base\n",
	}
	report := "Done.\n\n## Files changed\n- `clean.txt`\n- `conflict.txt`\n- `edited.txt`\n"
	f := newDiffFixtureFiles(t, "# Owned files\n- `src/a.go`\n", report, "implementer", files)
	mergeFixtureGit(t, f, "config", "user.email", "fixture@example.invalid")
	mergeFixtureGit(t, f, "config", "user.name", "Fixture")
	mergeFixtureGit(t, f, "config", "commit.gpgsign", "false")
	mergeFixtureGit(t, f, "checkout", "-qb", "other")
	diffWrite(t, filepath.Join(f.tree, "clean.txt"), "clean theirs\n")
	diffWrite(t, filepath.Join(f.tree, "conflict.txt"), "conflict theirs\n")
	diffWrite(t, filepath.Join(f.tree, "edited.txt"), "l1 base\nl2\nl3\nl4\nl5\nl6 theirs\n")
	mergeFixtureGit(t, f, "commit", "-qam", "other")
	mergeFixtureGit(t, f, "checkout", "-q", "main")
	diffWrite(t, filepath.Join(f.tree, "conflict.txt"), "conflict ours\n")
	diffWrite(t, filepath.Join(f.tree, "edited.txt"), "l1 ours\nl2\nl3\nl4\nl5\nl6 base\n")
	mergeFixtureGit(t, f, "commit", "-qam", "ours")
	head := mergeFixtureGit(t, f, "rev-parse", "HEAD")
	diffWrite(t, f.sidecar, `{"git_tree":`+strconv.Quote(f.tree)+`,"git_head":`+strconv.Quote(head)+`,"git_branch":"main","role":"implementer"}`)
	f.head = head
	if mode == "control" {
		diffWrite(t, filepath.Join(f.tree, "clean.txt"), "clean worker\n")
		diffWrite(t, filepath.Join(f.tree, "conflict.txt"), "conflict worker\n")
		diffWrite(t, filepath.Join(f.tree, "edited.txt"), "l1 ours\nl2\nl3\nl4\nl5\nl6 base\nl7 worker\n")
		return f
	}
	gitBin, err := exec.LookPath("git")
	if err != nil {
		t.Skip("real git unavailable")
	}
	cmd := exec.Command(gitBin, "-C", f.tree, "merge", "--no-commit", "other")
	env := []string{}
	for k, v := range f.env {
		switch strings.ToUpper(k) {
		case "GIT_DIR", "GIT_WORK_TREE", "GIT_INDEX_FILE":
			continue
		}
		env = append(env, k+"="+v)
	}
	cmd.Env = mergeFixtureEnv(f)
	out, err := cmd.CombinedOutput()
	if err == nil || !strings.Contains(string(out), "CONFLICT") {
		t.Fatalf("merge should stop on conflict: err=%v out=%s", err, out)
	}
	if got := mergeFixtureGit(t, f, "rev-parse", "-q", "--verify", "MERGE_HEAD"); got == "" {
		t.Fatal("merge left no MERGE_HEAD")
	}
	// The worker resolves the conflict, edits the auto-merged file
	// further, and leaves the other auto-merged file untouched.
	diffWrite(t, filepath.Join(f.tree, "conflict.txt"), "conflict worker-resolved\n")
	mergeFixtureGit(t, f, "add", "conflict.txt")
	diffWrite(t, filepath.Join(f.tree, "edited.txt"), "l1 ours\nl2\nl3\nl4\nl5\nl6 theirs\nl7 worker\n")
	if mode == "broken" {
		// MERGE_HEAD names a missing object, so the merge probe fails.
		diffWrite(t, filepath.Join(f.tree, ".git", "MERGE_HEAD"), strings.Repeat("0", 40)+"\n")
	}
	return f
}

func TestDiffReportMergeDiscountsUntouchedAutoMerged(t *testing.T) {
	f := newMergeDiffFixture(t, "merge")
	value, _, stderr := f.wait(t)
	if want := []any{"conflict.txt", "edited.txt"}; !reflect.DeepEqual(value["outside_owned"], want) {
		t.Fatalf("outside_owned=%v want %v stderr=%q", value["outside_owned"], want, stderr)
	}
	wantLine := "worktree files changed during the task for 'worker' outside its Owned files: conflict.txt, edited.txt (1 files from the in-progress merge not counted)"
	if !strings.Contains(stderr, wantLine) {
		t.Fatalf("stderr=%q want line %q", stderr, wantLine)
	}
	if _, err := os.Stat(filepath.Join(f.tree, ".git", "MERGE_HEAD")); err != nil {
		t.Fatalf("merge still in progress after audit: %v", err)
	}
}

func TestDiffReportNoMergeChargesEveryEdit(t *testing.T) {
	f := newMergeDiffFixture(t, "control")
	value, _, stderr := f.wait(t)
	if want := []any{"clean.txt", "conflict.txt", "edited.txt"}; !reflect.DeepEqual(value["outside_owned"], want) {
		t.Fatalf("outside_owned=%v want %v stderr=%q", value["outside_owned"], want, stderr)
	}
	if strings.Contains(stderr, "not counted") {
		t.Fatalf("stderr=%q must carry no merge note without a merge", stderr)
	}
}

func TestDiffReportMergeProbeFailureChargesEverything(t *testing.T) {
	f := newMergeDiffFixture(t, "broken")
	value, _, stderr := f.wait(t)
	if want := []any{"clean.txt", "conflict.txt", "edited.txt"}; !reflect.DeepEqual(value["outside_owned"], want) {
		t.Fatalf("outside_owned=%v want %v stderr=%q", value["outside_owned"], want, stderr)
	}
	if strings.Contains(stderr, "not counted") {
		t.Fatalf("stderr=%q must carry no merge note when the probe fails", stderr)
	}
}

// newModifyDeleteMergeFixture builds a repository where `other`
// modifies name and HEAD deletes it, then starts a merge that stops on
// the modify/delete conflict. The worker resolves it by keeping the
// modified side the merge left in the tree (git add). When clean is
// set, `other` also changes clean.txt alone, which auto-merges and
// stays untouched, so the probe's success (not just its charge-all
// fallback) is observable in the note.
func newModifyDeleteMergeFixture(t *testing.T, name string, clean bool) *diffFixture {
	t.Helper()
	files := map[string]string{"src/a.go": "package a\n", name: "base\n"}
	reportFiles := "- `" + name + "`\n"
	if clean {
		files["clean.txt"] = "clean base\n"
		reportFiles += "- `clean.txt`\n"
	}
	report := "Done.\n\n## Files changed\n" + reportFiles
	f := newDiffFixtureFiles(t, "# Owned files\n- `src/a.go`\n", report, "implementer", files)
	mergeFixtureGit(t, f, "config", "user.email", "fixture@example.invalid")
	mergeFixtureGit(t, f, "config", "user.name", "Fixture")
	mergeFixtureGit(t, f, "config", "commit.gpgsign", "false")
	mergeFixtureGit(t, f, "checkout", "-qb", "other")
	diffWrite(t, filepath.Join(f.tree, name), "theirs\n")
	if clean {
		diffWrite(t, filepath.Join(f.tree, "clean.txt"), "clean theirs\n")
	}
	mergeFixtureGit(t, f, "commit", "-qam", "other")
	mergeFixtureGit(t, f, "checkout", "-q", "main")
	mergeFixtureGit(t, f, "rm", "-q", name)
	mergeFixtureGit(t, f, "commit", "-qm", "ours")
	head := mergeFixtureGit(t, f, "rev-parse", "HEAD")
	diffWrite(t, f.sidecar, `{"git_tree":`+strconv.Quote(f.tree)+`,"git_head":`+strconv.Quote(head)+`,"git_branch":"main","role":"implementer"}`)
	f.head = head
	gitBin, err := exec.LookPath("git")
	if err != nil {
		t.Skip("real git unavailable")
	}
	cmd := exec.Command(gitBin, "-C", f.tree, "merge", "--no-commit", "other")
	cmd.Env = mergeFixtureEnv(f)
	out, err := cmd.CombinedOutput()
	if err == nil || !strings.Contains(string(out), "CONFLICT") {
		t.Fatalf("merge should stop on conflict: err=%v out=%s", err, out)
	}
	// The worker resolves the modify/delete conflict by keeping the
	// modified version the merge left in the tree.
	mergeFixtureGit(t, f, "add", name)
	return f
}

func TestDiffReportMergeModifyDeleteKeptASCIICharged(t *testing.T) {
	f := newModifyDeleteMergeFixture(t, "plain.txt", false)
	value, _, stderr := f.wait(t)
	if want := []any{"plain.txt"}; !reflect.DeepEqual(value["outside_owned"], want) {
		t.Fatalf("outside_owned=%v want %v stderr=%q", value["outside_owned"], want, stderr)
	}
	if strings.Contains(stderr, "not counted") {
		t.Fatalf("stderr=%q must carry no merge note for a charged kept conflict", stderr)
	}
}

func TestDiffReportMergeModifyDeleteKeptNonASCIICharged(t *testing.T) {
	f := newModifyDeleteMergeFixture(t, "café.txt", true)
	value, _, stderr := f.wait(t)
	if want := []any{"café.txt"}; !reflect.DeepEqual(value["outside_owned"], want) {
		t.Fatalf("outside_owned=%v want %v stderr=%q", value["outside_owned"], want, stderr)
	}
	// clean.txt was discounted, which only happens when the merge-tree
	// probe parsed successfully; dropping -z loses that and charges it.
	wantLine := "worktree files changed during the task for 'worker' outside its Owned files: café.txt (1 files from the in-progress merge not counted)"
	if !strings.Contains(stderr, wantLine) {
		t.Fatalf("stderr=%q want line %q", stderr, wantLine)
	}
}

func TestDiffReportMergeDeletedLeftDeletedDiscounted(t *testing.T) {
	files := map[string]string{"src/a.go": "package a\n", "gone.txt": "gone base\n", "main.txt": "main base\n"}
	report := "Done.\n\n## Files changed\n- `gone.txt`\n- `extra.txt`\n"
	f := newDiffFixtureFiles(t, "# Owned files\n- `src/a.go`\n", report, "implementer", files)
	mergeFixtureGit(t, f, "config", "user.email", "fixture@example.invalid")
	mergeFixtureGit(t, f, "config", "user.name", "Fixture")
	mergeFixtureGit(t, f, "config", "commit.gpgsign", "false")
	mergeFixtureGit(t, f, "checkout", "-qb", "other")
	mergeFixtureGit(t, f, "rm", "-q", "gone.txt")
	mergeFixtureGit(t, f, "commit", "-qm", "other deletes gone")
	mergeFixtureGit(t, f, "checkout", "-q", "main")
	diffWrite(t, filepath.Join(f.tree, "main.txt"), "main ours\n")
	mergeFixtureGit(t, f, "commit", "-qam", "ours")
	head := mergeFixtureGit(t, f, "rev-parse", "HEAD")
	diffWrite(t, f.sidecar, `{"git_tree":`+strconv.Quote(f.tree)+`,"git_head":`+strconv.Quote(head)+`,"git_branch":"main","role":"implementer"}`)
	f.head = head
	// A dispatch snapshot is what puts the merge-driven deletion in the
	// task diff at all; record the clean tree before the merge starts.
	gittree.Preserve(f.sidecar, gittree.Snapshot(f.env, f.tree))
	mergeFixtureGit(t, f, "merge", "--no-commit", "other")
	if _, err := os.Stat(filepath.Join(f.tree, "gone.txt")); !os.IsNotExist(err) {
		t.Fatalf("merge should have deleted gone.txt, stat err=%v", err)
	}
	// The worker leaves the deletion alone and adds an unowned file,
	// which stays charged so the discount note is still emitted.
	diffWrite(t, filepath.Join(f.tree, "extra.txt"), "worker\n")
	value, _, stderr := f.wait(t)
	if want := []any{"extra.txt"}; !reflect.DeepEqual(value["outside_owned"], want) {
		t.Fatalf("outside_owned=%v want %v stderr=%q", value["outside_owned"], want, stderr)
	}
	wantLine := "worktree files changed during the task for 'worker' outside its Owned files: extra.txt (1 files from the in-progress merge not counted)"
	if !strings.Contains(stderr, wantLine) {
		t.Fatalf("stderr=%q want line %q", stderr, wantLine)
	}
}
