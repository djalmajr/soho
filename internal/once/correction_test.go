package once

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"

	"github.com/djalmajr/soho/internal/platform"
	"github.com/djalmajr/soho/internal/testutil"
)

func sha256File(t *testing.T, path string) string {
	t.Helper()
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	sum := sha256.Sum256(data)
	return hex.EncodeToString(sum[:])
}

func gitOK(t *testing.T, dir string, args ...string) string {
	t.Helper()
	cmd := exec.Command("git", args...)
	cmd.Dir = dir
	cmd.Env = append(testutil.CleanEnv(t), "GIT_CONFIG_NOSYSTEM=1")
	out, _ := cmd.CombinedOutput()
	return string(out)
}

func makeSubmodule(t *testing.T, repo, name string) string {
	t.Helper()
	src := filepath.Join(t.TempDir(), "subsrc")
	if err := os.MkdirAll(src, 0o755); err != nil {
		t.Fatal(err)
	}
	git(t, src, "init", "-q", "-b", "main")
	git(t, src, "config", "user.email", "once@example.invalid")
	git(t, src, "config", "user.name", "Once Test")
	if err := os.WriteFile(filepath.Join(src, "sub.txt"), []byte("sub\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	git(t, src, "add", "sub.txt")
	git(t, src, "commit", "-q", "-m", "sub initial")
	git(t, repo, "-c", "protocol.file.allow=always", "submodule", "add", "-q", src, name)
	git(t, repo, "commit", "-q", "-m", "add submodule")
	return filepath.Join(repo, name)
}

func runOnceArgs(t *testing.T, repo, state string, argv []string, again string, extra platform.Env) runResult {
	t.Helper()
	env := platform.Env{"HOME": filepath.Join(t.TempDir(), "home"), "XDG_STATE_HOME": state, "PATH": testutil.HostPath()}
	for k, v := range extra {
		env[k] = v
	}
	var out, errOut bytes.Buffer
	code := Run(Options{Env: env, Cwd: repo, Stdout: &out, Stderr: &errOut, Argv: argv, Again: again, AllowWrite: true})
	return runResult{code, out.String(), errOut.String()}
}

func TestOnceAgainFailureRemovesRecord(t *testing.T) {
	repo := initRepo(t)
	state := filepath.Join(t.TempDir(), "state")
	marker := filepath.Join(t.TempDir(), "falha")
	script := filepath.Join(t.TempDir(), "t.sh")
	// Passes while FALHA is unset; fails (exit 1) when it is set.
	if err := os.WriteFile(script, []byte("#!/bin/sh\ntest ! -e \"$FALHA\"\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	if r := runOnce(t, repo, state, []string{script}, nil); r.code != 0 {
		t.Fatalf("first %v", r)
	}
	if err := os.WriteFile(marker, nil, 0o644); err != nil {
		t.Fatal(err)
	}
	if r := runOnceArgs(t, repo, state, []string{script}, "recheck", platform.Env{"FALHA": marker}); r.code != 1 {
		t.Fatalf("--again failing code=%d want 1 (%v)", r.code, r)
	}
	// The old record must be gone: a plain call runs (and passes now
	// only when the marker is removed first).
	if err := os.Remove(marker); err != nil {
		t.Fatal(err)
	}
	if r := runOnce(t, repo, state, []string{script}, nil); r.code != 0 || strings.Contains(r.err, "already passed") {
		t.Fatalf("after failure %v, want a run (record removed)", r)
	}
	if r := runOnce(t, repo, state, []string{script}, nil); r.code != 0 || !strings.Contains(r.err, "already passed") {
		t.Fatalf("re-recorded %v, want already passed", r)
	}
}

func TestOnceAgainSignalAndCannotStartRemoveRecord(t *testing.T) {
	// A failing --again that ends by signal or cannot start must also
	// remove the record. The marker form covers failure; here the same
	// script exits 3 via a different env, and a missing program on the
	// same argv is exercised through a recorded key that is then
	// deleted by a --again whose program cannot start only when the
	// program file is replaced by a directory (same argv, new key).
	// The discriminating case is the marker form above plus the
	// cannot-start exit for a fresh key in the E4 suite; this test
	// pins that a --again ending by signal leaves no record for its
	// own key: record a passing signal script, then make it kill
	// itself through the marker and run twice.
	if runtime.GOOS == "windows" {
		t.Skip("signal test is unix-only")
	}
	repo := initRepo(t)
	state := filepath.Join(t.TempDir(), "state")
	marker := filepath.Join(t.TempDir(), "falha")
	script := filepath.Join(t.TempDir(), "sig.sh")
	if err := os.WriteFile(script, []byte("#!/bin/sh\nif [ -e \"$FALHA\" ]; then kill -TERM $$; fi\nexit 0\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	if r := runOnce(t, repo, state, []string{script}, nil); r.code != 0 {
		t.Fatalf("first %v", r)
	}
	if err := os.WriteFile(marker, nil, 0o644); err != nil {
		t.Fatal(err)
	}
	if r := runOnceArgs(t, repo, state, []string{script}, "recheck", platform.Env{"FALHA": marker}); r.code != 143 {
		t.Fatalf("--again signal code=%d want 143 (%v)", r.code, r)
	}
	if err := os.Remove(marker); err != nil {
		t.Fatal(err)
	}
	if r := runOnce(t, repo, state, []string{script}, nil); r.code != 0 || strings.Contains(r.err, "already passed") {
		t.Fatalf("after signal failure %v, want a run (record removed)", r)
	}
}

func TestOnceCheckDoesNotRemoveExpiredRecord(t *testing.T) {
	repo := initRepo(t)
	state := filepath.Join(t.TempDir(), "state")
	counter := filepath.Join(t.TempDir(), "count")
	script := counterScript(t, counter, 0)
	if r := runOnce(t, repo, state, []string{script}, nil); r.code != 0 {
		t.Fatalf("first %v", r)
	}
	recordDir := filepath.Join(state, "soho", "once")
	entries, _ := os.ReadDir(recordDir)
	var recPath string
	for _, e := range entries {
		if strings.HasSuffix(e.Name(), ".json") {
			recPath = filepath.Join(recordDir, e.Name())
		}
	}
	if recPath == "" {
		t.Fatal("no record")
	}
	data, _ := os.ReadFile(recPath)
	var rec Record
	if err := json.Unmarshal(data, &rec); err != nil {
		t.Fatal(err)
	}
	rec.Started = time.Now().Add(-15 * 24 * time.Hour).UTC().Format(time.RFC3339Nano)
	expired, _ := json.Marshal(rec)
	if err := os.WriteFile(recPath, expired, 0o600); err != nil {
		t.Fatal(err)
	}
	env := platform.Env{"HOME": filepath.Join(t.TempDir(), "home"), "XDG_STATE_HOME": state, "PATH": testutil.HostPath()}
	var out, errOut bytes.Buffer
	if code := Run(Options{Env: env, Cwd: repo, Stdout: &out, Stderr: &errOut, Argv: []string{script}, Check: true, AllowWrite: true}); code != 1 || !strings.Contains(out.String(), "older than 14 days") {
		t.Fatalf("check code=%d out=%q, want 1 with the age reason", code, out.String())
	}
	if _, err := os.Stat(recPath); err != nil {
		t.Fatalf("--check removed the expired record: %v", err)
	}
	if r := runOnce(t, repo, state, []string{script}, nil); r.code != 0 {
		t.Fatalf("run %v", r)
	}
}

func TestOnceGitCallsDoNotTouchIndex(t *testing.T) {
	repo := initRepo(t)
	// A nested repository makes --check run `git status` in it: the
	// call that used to refresh an index when the file's time changed.
	nested := nestedRepo(t, repo, "nova/dentro")
	state := filepath.Join(t.TempDir(), "state")
	counter := filepath.Join(t.TempDir(), "count")
	script := counterScript(t, counter, 0)
	if r := runOnce(t, repo, state, []string{script}, nil); r.code != 0 {
		t.Fatalf("first %v", r)
	}
	other := filepath.Join(t.TempDir(), "other")
	git(t, repo, "worktree", "add", "-q", other, "HEAD")
	now := time.Now()
	if err := os.Chtimes(filepath.Join(repo, "tracked.txt"), now, now); err != nil {
		t.Fatal(err)
	}
	if err := os.Chtimes(filepath.Join(nested, "x.txt"), now, now); err != nil {
		t.Fatal(err)
	}
	indexPath := func(dir string) string {
		gitDir := strings.TrimSpace(git(t, dir, "rev-parse", "--path-format=absolute", "--git-dir"))
		return filepath.Join(gitDir, "index")
	}
	beforeMain := sha256File(t, indexPath(repo))
	beforeOther := sha256File(t, indexPath(other))
	beforeNested := sha256File(t, indexPath(nested))
	env := platform.Env{"HOME": filepath.Join(t.TempDir(), "home"), "XDG_STATE_HOME": state, "PATH": testutil.HostPath()}
	var out, errOut bytes.Buffer
	if code := Run(Options{Env: env, Cwd: repo, Stdout: &out, Stderr: &errOut, Argv: []string{script}, Check: true, AllowWrite: true}); code != 0 {
		t.Fatalf("--check code=%d err=%q", code, errOut.String())
	}
	// The worktree has no nested folder, so its content differs (the
	// main tree carries the nested repo as a gitlink): "no record"
	// is the right answer. What matters here is the index.
	_ = Run(Options{Env: env, Cwd: other, Stdout: &out, Stderr: &errOut, Argv: []string{script}, Check: true, AllowWrite: true})
	if after := sha256File(t, indexPath(repo)); after != beforeMain {
		t.Fatal("main index changed by --check")
	}
	if after := sha256File(t, indexPath(other)); after != beforeOther {
		t.Fatal("worktree index changed by --check")
	}
	if after := sha256File(t, indexPath(nested)); after != beforeNested {
		t.Fatal("nested index changed by --check")
	}
}

func TestOnceDirtySubmodule(t *testing.T) {
	repo := initRepo(t)
	sub := makeSubmodule(t, repo, "sub")
	state := filepath.Join(t.TempDir(), "state")
	counter := filepath.Join(t.TempDir(), "count")
	script := counterScript(t, counter, 0)
	if r := runOnce(t, repo, state, []string{script}, nil); r.code != 0 {
		t.Fatalf("first %v", r)
	}
	if err := os.WriteFile(filepath.Join(sub, "sub.txt"), []byte("dirty\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if r := runOnce(t, repo, state, []string{script}, nil); r.code != 0 || strings.Contains(r.err, "already passed") {
		t.Fatalf("dirty submodule %v, want a run", r)
	}
}

func TestOnceSubmoduleOtherCommit(t *testing.T) {
	repo := initRepo(t)
	sub := makeSubmodule(t, repo, "sub")
	state := filepath.Join(t.TempDir(), "state")
	counter := filepath.Join(t.TempDir(), "count")
	script := counterScript(t, counter, 0)
	if r := runOnce(t, repo, state, []string{script}, nil); r.code != 0 {
		t.Fatalf("first %v", r)
	}
	if err := os.WriteFile(filepath.Join(sub, "more.txt"), []byte("more\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	git(t, sub, "add", "more.txt")
	git(t, sub, "commit", "-q", "-m", "sub advance")
	if r := runOnce(t, repo, state, []string{script}, nil); r.code != 0 || strings.Contains(r.err, "already passed") {
		t.Fatalf("other commit %v, want a run", r)
	}
}

func TestOnceUninitializedSubmoduleWithFiles(t *testing.T) {
	repo := initRepo(t)
	sub := makeSubmodule(t, repo, "sub")
	if err := os.RemoveAll(filepath.Join(sub, ".git")); err != nil {
		t.Fatal(err)
	}
	state := filepath.Join(t.TempDir(), "state")
	counter := filepath.Join(t.TempDir(), "count")
	script := counterScript(t, counter, 0)
	if r := runOnce(t, repo, state, []string{script}, nil); r.code != 0 || strings.Contains(r.err, "already passed") {
		t.Fatalf("uninitialized with files %v, want a run (doubt)", r)
	}
}

func nestedRepo(t *testing.T, parent, name string) string {
	t.Helper()
	dir := filepath.Join(parent, name)
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	git(t, dir, "init", "-q", "-b", "main")
	git(t, dir, "config", "user.email", "once@example.invalid")
	git(t, dir, "config", "user.name", "Once Test")
	if err := os.WriteFile(filepath.Join(dir, "x.txt"), []byte("1\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	git(t, dir, "add", "x.txt")
	git(t, dir, "commit", "-q", "-m", "nested")
	return dir
}

func TestOnceNestedRepoDirtyDepths(t *testing.T) {
	for _, depth := range []string{"nova/dentro", "nova/a/dentro"} {
		t.Run(depth, func(t *testing.T) {
			repo := initRepo(t)
			leaf := nestedRepo(t, repo, depth)
			state := filepath.Join(t.TempDir(), "state")
			counter := filepath.Join(t.TempDir(), "count")
			script := counterScript(t, counter, 0)
			if r := runOnce(t, repo, state, []string{script}, nil); r.code != 0 {
				t.Fatalf("first %v", r)
			}
			if err := os.WriteFile(filepath.Join(leaf, "x.txt"), []byte("2\n"), 0o644); err != nil {
				t.Fatal(err)
			}
			if r := runOnce(t, repo, state, []string{script}, nil); r.code != 0 || strings.Contains(r.err, "already passed") {
				t.Fatalf("dirty nested at %s %v, want a run", depth, r)
			}
		})
	}
}

func TestOnceNestedDepthBoundary(t *testing.T) {
	buildChain := func(t *testing.T, levels int) string {
		repo := initRepo(t)
		parent := repo
		for i := 0; i < levels; i++ {
			parent = nestedRepo(t, parent, "n")
		}
		return repo
	}
	t.Run("8 levels pass", func(t *testing.T) {
		repo := buildChain(t, 8)
		state := filepath.Join(t.TempDir(), "state")
		counter := filepath.Join(t.TempDir(), "count")
		script := counterScript(t, counter, 0)
		if r := runOnce(t, repo, state, []string{script}, nil); r.code != 0 {
			t.Fatalf("first %v", r)
		}
		if r := runOnce(t, repo, state, []string{script}, nil); r.code != 0 || !strings.Contains(r.err, "already passed") {
			t.Fatalf("second %v, want already passed", r)
		}
	})
	t.Run("9 levels doubt", func(t *testing.T) {
		repo := buildChain(t, 9)
		state := filepath.Join(t.TempDir(), "state")
		counter := filepath.Join(t.TempDir(), "count")
		script := counterScript(t, counter, 0)
		if r := runOnce(t, repo, state, []string{script}, nil); r.code != 0 || strings.Contains(r.err, "already passed") {
			t.Fatalf("first %v, want a run", r)
		}
		if r := runOnce(t, repo, state, []string{script}, nil); r.code != 0 || strings.Contains(r.err, "already passed") {
			t.Fatalf("second %v, want a run (doubt)", r)
		}
		if got := runs(t, counter); got != 2 {
			t.Fatalf("runs=%d want 2", got)
		}
	})
}

func TestOnceFakeGitFailsWriteTree(t *testing.T) {
	realGit, err := exec.LookPath("git")
	if err != nil {
		t.Skip("no git")
	}
	repo := initRepo(t)
	state := filepath.Join(t.TempDir(), "state")
	counter := filepath.Join(t.TempDir(), "count")
	script := counterScript(t, counter, 0)
	fakeDir := t.TempDir()
	body := "#!/bin/sh\nfor a in \"$@\"; do if [ \"$a\" = \"write-tree\" ]; then exit 1; fi; done\nexec " + realGit + " \"$@\"\n"
	if err := os.WriteFile(filepath.Join(fakeDir, "git"), []byte(body), 0o755); err != nil {
		t.Fatal(err)
	}
	// exec.Command resolves "git" against the process PATH, so the
	// fake must be first there too, not only in the Run env.
	t.Setenv("PATH", fakeDir+string(os.PathListSeparator)+testutil.HostPath())
	extra := platform.Env{"PATH": fakeDir + string(os.PathListSeparator) + testutil.HostPath()}
	if r := runOnce(t, repo, state, []string{script}, extra); r.code != 0 || strings.Contains(r.err, "already passed") {
		t.Fatalf("fake git first %v, want a run", r)
	}
	if r := runOnce(t, repo, state, []string{script}, extra); r.code != 0 || strings.Contains(r.err, "already passed") {
		t.Fatalf("fake git second %v, want a run (doubt)", r)
	}
	if got := runs(t, counter); got != 2 {
		t.Fatalf("runs=%d want 2", got)
	}
}

func TestOnceRecordFolderWithoutPermission(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("permission test is unix-only")
	}
	repo := initRepo(t)
	state := filepath.Join(t.TempDir(), "state")
	counter := filepath.Join(t.TempDir(), "count")
	script := counterScript(t, counter, 0)
	if r := runOnce(t, repo, state, []string{script}, nil); r.code != 0 {
		t.Fatalf("first %v", r)
	}
	recordDir := filepath.Join(state, "soho", "once")
	if err := os.Chmod(recordDir, 0o000); err != nil {
		t.Fatal(err)
	}
	r := runOnce(t, repo, state, []string{script}, nil)
	if err := os.Chmod(recordDir, 0o700); err != nil {
		t.Fatal(err)
	}
	if r.code != 0 || strings.Contains(r.err, "already passed") {
		t.Fatalf("no-permission %v, want a run", r)
	}
	if entries, err := os.ReadDir(recordDir); err != nil || len(entries) == 0 {
		t.Fatalf("record folder damaged: entries=%v err=%v", entries, err)
	}
}

func TestOnceProgramRelativeInWorktree(t *testing.T) {
	repo := initRepo(t)
	script := filepath.Join(repo, "t.sh")
	if err := os.WriteFile(script, []byte("#!/bin/sh\nexit 0\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	git(t, repo, "add", "t.sh")
	git(t, repo, "commit", "-q", "-m", "t.sh")
	state := filepath.Join(t.TempDir(), "state")
	if r := runOnce(t, repo, state, []string{"./t.sh"}, nil); r.code != 0 {
		t.Fatalf("first %v", r)
	}
	other := filepath.Join(t.TempDir(), "other")
	git(t, repo, "worktree", "add", "-q", other, "HEAD")
	env := platform.Env{"HOME": filepath.Join(t.TempDir(), "home"), "XDG_STATE_HOME": state, "PATH": testutil.HostPath()}
	var out, errOut bytes.Buffer
	if code := Run(Options{Env: env, Cwd: other, Stdout: &out, Stderr: &errOut, Argv: []string{"./t.sh"}, Check: true, AllowWrite: true}); code != 0 || !strings.Contains(out.String(), "already passed") {
		t.Fatalf("worktree check code=%d out=%q err=%q, want already passed", code, out.String(), errOut.String())
	}
	// D5.1: links resolve to the program identity. A link outside
	// pointing into the repo, and a link inside pointing outside,
	// each record under the resolved identity and answer on repeat.
	link := filepath.Join(t.TempDir(), "outside-link.sh")
	if err := os.Symlink(script, link); err != nil {
		t.Skipf("symlink: %v", err)
	}
	if r := runOnce(t, repo, state, []string{link}, nil); r.code != 0 {
		t.Fatalf("outside link first %v", r)
	}
	if r := runOnce(t, repo, state, []string{link}, nil); r.code != 0 || !strings.Contains(r.err, "already passed") {
		t.Fatalf("outside link second %v, want already passed", r)
	}
	outside := counterScript(t, filepath.Join(t.TempDir(), "count"), 0)
	inLink := filepath.Join(repo, "in-link.sh")
	if err := os.Symlink(outside, inLink); err != nil {
		t.Skipf("symlink: %v", err)
	}
	if r := runOnce(t, repo, state, []string{"./in-link.sh"}, nil); r.code != 0 {
		t.Fatalf("in-repo link first %v", r)
	}
	if r := runOnce(t, repo, state, []string{"./in-link.sh"}, nil); r.code != 0 || !strings.Contains(r.err, "already passed") {
		t.Fatalf("in-repo link second %v, want already passed", r)
	}
}

func TestOnceAssumeUnchangedAndSkipWorktree(t *testing.T) {
	for _, flag := range []string{"--assume-unchanged", "--skip-worktree"} {
		t.Run(flag, func(t *testing.T) {
			repo := initRepo(t)
			state := filepath.Join(t.TempDir(), "state")
			counter := filepath.Join(t.TempDir(), "count")
			script := counterScript(t, counter, 0)
			if r := runOnce(t, repo, state, []string{script}, nil); r.code != 0 {
				t.Fatalf("first %v", r)
			}
			git(t, repo, "update-index", flag, "tracked.txt")
			if err := os.WriteFile(filepath.Join(repo, "tracked.txt"), []byte("changed\n"), 0o644); err != nil {
				t.Fatal(err)
			}
			if r := runOnce(t, repo, state, []string{script}, nil); r.code != 0 || strings.Contains(r.err, "already passed") {
				t.Fatalf("%s %v, want a run", flag, r)
			}
		})
	}
}

func TestOnceMergeConflictAndRebaseRun(t *testing.T) {
	t.Run("merge conflict", func(t *testing.T) {
		repo := initRepo(t)
		state := filepath.Join(t.TempDir(), "state")
		counter := filepath.Join(t.TempDir(), "count")
		script := counterScript(t, counter, 0)
		if r := runOnce(t, repo, state, []string{script}, nil); r.code != 0 {
			t.Fatalf("clean record %v", r)
		}
		git(t, repo, "checkout", "-q", "-b", "side")
		if err := os.WriteFile(filepath.Join(repo, "tracked.txt"), []byte("side\n"), 0o644); err != nil {
			t.Fatal(err)
		}
		git(t, repo, "commit", "-q", "-am", "side")
		git(t, repo, "checkout", "-q", "main")
		if err := os.WriteFile(filepath.Join(repo, "tracked.txt"), []byte("main\n"), 0o644); err != nil {
			t.Fatal(err)
		}
		git(t, repo, "commit", "-q", "-am", "main")
		_ = gitOK(t, repo, "merge", "side")
		// The conflict state is different content from the clean state:
		// a call made while it is present must run, not answer from
		// any earlier pass. (It may record the conflict tree itself;
		// the brief allows "another content or a doubt".)
		if r := runOnce(t, repo, state, []string{script}, nil); r.code != 0 || strings.Contains(r.err, "already passed") {
			t.Fatalf("conflict %v, want a run", r)
		}
	})
	t.Run("rebase in progress", func(t *testing.T) {
		repo := initRepo(t)
		state := filepath.Join(t.TempDir(), "state")
		counter := filepath.Join(t.TempDir(), "count")
		script := counterScript(t, counter, 0)
		if r := runOnce(t, repo, state, []string{script}, nil); r.code != 0 {
			t.Fatalf("clean record %v", r)
		}
		git(t, repo, "checkout", "-q", "-b", "side")
		if err := os.WriteFile(filepath.Join(repo, "tracked.txt"), []byte("side\n"), 0o644); err != nil {
			t.Fatal(err)
		}
		git(t, repo, "commit", "-q", "-am", "side")
		git(t, repo, "checkout", "-q", "main")
		if err := os.WriteFile(filepath.Join(repo, "tracked.txt"), []byte("main\n"), 0o644); err != nil {
			t.Fatal(err)
		}
		git(t, repo, "commit", "-q", "-am", "main")
		git(t, repo, "checkout", "-q", "side")
		_ = gitOK(t, repo, "rebase", "main")
		if r := runOnce(t, repo, state, []string{script}, nil); r.code != 0 || strings.Contains(r.err, "already passed") {
			t.Fatalf("rebase %v, want a run", r)
		}
	})
}

func TestOnceAttributesDoubt(t *testing.T) {
	for _, name := range []string{"text=auto", "filter=custom"} {
		t.Run(name, func(t *testing.T) {
			repo := initRepo(t)
			ext := "txt"
			if strings.HasPrefix(name, "filter") {
				ext = "bin"
			}
			if err := os.WriteFile(filepath.Join(repo, ".gitattributes"), []byte("*."+ext+" "+name+"\n"), 0o644); err != nil {
				t.Fatal(err)
			}
			git(t, repo, "add", ".gitattributes")
			git(t, repo, "commit", "-q", "-m", "attributes")
			state := filepath.Join(t.TempDir(), "state")
			counter := filepath.Join(t.TempDir(), "count")
			script := counterScript(t, counter, 0)
			if r := runOnce(t, repo, state, []string{script}, nil); r.code != 0 {
				t.Fatalf("%s first %v", name, r)
			}
			// Change the file the attribute applies to: the tree may
			// not show the change, so this must be a doubt, not a pass.
			target := filepath.Join(repo, "tracked.txt")
			if ext == "bin" {
				target = filepath.Join(repo, "blob.bin")
				if err := os.WriteFile(target, []byte("bin\n"), 0o644); err != nil {
					t.Fatal(err)
				}
				git(t, repo, "add", "blob.bin")
				git(t, repo, "commit", "-q", "-m", "blob")
				if r := runOnce(t, repo, state, []string{script}, nil); r.code != 0 {
					t.Fatalf("%s record %v", name, r)
				}
			}
			if err := os.WriteFile(target, []byte("changed\r\n"), 0o644); err != nil {
				t.Fatal(err)
			}
			if r := runOnce(t, repo, state, []string{script}, nil); r.code != 0 || !strings.Contains(r.err, "text conversion or a clean filter") {
				t.Fatalf("%s changed %v, want doubt", name, r)
			}
		})
	}
}

func TestOnceFileModeFalse(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("mode test is unix-only")
	}
	repo := initRepo(t)
	git(t, repo, "config", "core.fileMode", "false")
	state := filepath.Join(t.TempDir(), "state")
	counter := filepath.Join(t.TempDir(), "count")
	script := counterScript(t, counter, 0)
	if r := runOnce(t, repo, state, []string{script}, nil); r.code != 0 {
		t.Fatalf("first %v", r)
	}
	if err := os.Chmod(filepath.Join(repo, "tracked.txt"), 0o755); err != nil {
		t.Fatal(err)
	}
	if r := runOnce(t, repo, state, []string{script}, nil); r.code != 0 || strings.Contains(r.err, "already passed") {
		t.Fatalf("fileMode=false exec change %v, want a run", r)
	}
}
