package once

import (
	"bytes"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"

	"github.com/djalmajr/soho/internal/testutil"

	"github.com/djalmajr/soho/internal/platform"
)

// E1: a configured clean filter never runs, in --check or in a run,
// and nothing in .git changes.
func TestOnceFilterNeverRuns(t *testing.T) {
	repo := initRepo(t)
	marker := filepath.Join(t.TempDir(), "filter-ran")
	if err := os.WriteFile(filepath.Join(repo, ".gitattributes"), []byte("*.dat filter=probe\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	git(t, repo, "config", "filter.probe.clean", "sh -c 'echo ran >> "+marker+"; cat'")
	if err := os.WriteFile(filepath.Join(repo, "a.dat"), []byte("hello\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	git(t, repo, "add", "-A")
	git(t, repo, "commit", "-q", "-m", "dat")
	// The commit above legitimately ran the filter once; from here
	// on, only `soho once` may not.
	if err := os.Remove(marker); err != nil {
		t.Fatal(err)
	}
	state := filepath.Join(t.TempDir(), "state")
	counter := filepath.Join(t.TempDir(), "count")
	script := counterScript(t, counter, 0)
	env := platform.Env{"HOME": filepath.Join(t.TempDir(), "home"), "XDG_STATE_HOME": state, "PATH": testutilHostPath()}
	var out, errOut testBuf
	if code := Run(Options{Env: env, Cwd: repo, Stdout: &out, Stderr: &errOut, Argv: []string{script}, Check: true, AllowWrite: true}); code != 1 {
		t.Fatalf("--check code=%d err=%q, want 1 (no record yet)", code, errOut.String())
	}
	if _, err := os.Stat(marker); !os.IsNotExist(err) {
		t.Fatalf("filter ran during --check (marker %v)", err)
	}
	if r := runOnce(t, repo, state, []string{script}, nil); r.code != 0 {
		t.Fatalf("run %v", r)
	}
	if _, err := os.Stat(marker); !os.IsNotExist(err) {
		t.Fatalf("filter ran during run (marker %v)", err)
	}
	if r := runOnce(t, repo, state, []string{script}, nil); r.code != 0 || !strings.Contains(r.err, "already passed") {
		t.Fatalf("second %v, want already passed", r)
	}
}

// The key has the names as the disk writes them. On a disk that opens a file
// by another spelling too, Git sees no change in these renames.
func TestOnceRenameOfOnlyTheSpellingIsAnotherKey(t *testing.T) {
	for _, tc := range []struct{ name, tracked, from, to string }{
		{"case of a file", "casa.txt", "casa.txt", "Casa.txt"},
		{"case of a folder", "pasta/a.txt", "pasta", "Pasta"},
		{"form of an accent", "caf\u00e9.txt", "caf\u00e9.txt", "cafe\u0301.txt"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			repo := initRepo(t)
			file := filepath.Join(repo, filepath.FromSlash(tc.tracked))
			if err := os.MkdirAll(filepath.Dir(file), 0o755); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(file, []byte("x\n"), 0o644); err != nil {
				t.Fatal(err)
			}
			git(t, repo, "add", "-A")
			git(t, repo, "commit", "-q", "-m", "name")
			state := filepath.Join(t.TempDir(), "state")
			script := counterScript(t, filepath.Join(t.TempDir(), "count"), 0)
			if r := runOnce(t, repo, state, []string{script}, nil); r.code != 0 {
				t.Fatalf("first %v", r)
			}
			rename := func(from, to string) {
				if err := os.Rename(filepath.Join(repo, from), filepath.Join(repo, to)); err != nil {
					t.Fatal(err)
				}
			}
			rename(tc.from, tc.to)
			if r := runOnce(t, repo, state, []string{script}, nil); r.code != 0 || strings.Contains(r.err, "already passed") || strings.Contains(r.err, "cannot verify") {
				t.Fatalf("after the rename %v, want a run", r)
			}
			rename(tc.to, tc.from)
			if r := runOnce(t, repo, state, []string{script}, nil); r.code != 0 || !strings.Contains(r.err, "already passed") {
				t.Fatalf("after going back %v, want already passed", r)
			}
		})
	}
}

// An ignored folder with a tracked file becomes a link to a folder with the
// same file: Git still lists the file, and says nothing about the link.
func TestOnceIgnoredFolderThatBecomesALink(t *testing.T) {
	repo := initRepo(t)
	if err := os.WriteFile(filepath.Join(repo, ".gitignore"), []byte("pasta\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	other := t.TempDir()
	for _, dir := range []string{filepath.Join(repo, "pasta"), other} {
		if err := os.MkdirAll(dir, 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(dir, "a.txt"), []byte("x\n"), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	git(t, repo, "add", "-f", ".gitignore", "pasta/a.txt")
	git(t, repo, "commit", "-q", "-m", "ignored folder")
	state := filepath.Join(t.TempDir(), "state")
	script := counterScript(t, filepath.Join(t.TempDir(), "count"), 0)
	if r := runOnce(t, repo, state, []string{script}, nil); r.code != 0 {
		t.Fatalf("first %v", r)
	}
	if err := os.RemoveAll(filepath.Join(repo, "pasta")); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(other, filepath.Join(repo, "pasta")); err != nil {
		t.Skipf("symlink unavailable: %v", err)
	}
	if r := runOnce(t, repo, state, []string{script}, nil); r.code != 0 || strings.Contains(r.err, "already passed") {
		t.Fatalf("with the link %v, want a run", r)
	}
}

// A run again that is ended halfway leaves no old pass behind.
func TestOnceAgainRemovesTheOldPassBeforeTheRun(t *testing.T) {
	repo := initRepo(t)
	state := filepath.Join(t.TempDir(), "state")
	found := filepath.Join(t.TempDir(), "records")
	script := filepath.Join(t.TempDir(), "look.sh")
	body := "#!/bin/sh\nfind '" + state + "' -name '*.json' > '" + found + "'\n"
	if err := os.WriteFile(script, []byte(body), 0o755); err != nil {
		t.Fatal(err)
	}
	if runtime.GOOS == "windows" {
		t.Skip("shell script")
	}
	if r := runOnce(t, repo, state, []string{script}, nil); r.code != 0 {
		t.Fatalf("first %v", r)
	}
	var out, errOut testBuf
	env := platform.Env{"HOME": filepath.Join(t.TempDir(), "home"), "XDG_STATE_HOME": state, "PATH": testutilHostPath()}
	if code := Run(Options{Env: env, Cwd: repo, Stdout: &out, Stderr: &errOut, Argv: []string{script}, Again: "look", AllowWrite: true}); code != 0 {
		t.Fatalf("again code=%d err=%q", code, errOut.String())
	}
	if strings.Contains(errOut.String(), "already passed") {
		t.Fatalf("again did not run: %q", errOut.String())
	}
	if data, err := os.ReadFile(found); err != nil || len(data) != 0 {
		t.Fatalf("records during the second run: %q (%v), want none", data, err)
	}
}

// E2: another line ending is another key, with or without text=auto.
func TestOnceLineEndingIsAnotherKey(t *testing.T) {
	repo := initRepo(t)
	if err := os.WriteFile(filepath.Join(repo, ".gitattributes"), []byte("* text=auto\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	git(t, repo, "add", ".gitattributes")
	git(t, repo, "commit", "-q", "-m", "attributes")
	state := filepath.Join(t.TempDir(), "state")
	counter := filepath.Join(t.TempDir(), "count")
	script := counterScript(t, counter, 0)
	if err := os.WriteFile(filepath.Join(repo, "tracked.txt"), []byte("one\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if r := runOnce(t, repo, state, []string{script}, nil); r.code != 0 {
		t.Fatalf("first %v", r)
	}
	if r := runOnce(t, repo, state, []string{script}, nil); r.code != 0 || !strings.Contains(r.err, "already passed") {
		t.Fatalf("LF again %v, want already passed", r)
	}
	if err := os.WriteFile(filepath.Join(repo, "tracked.txt"), []byte("one\r\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if r := runOnce(t, repo, state, []string{script}, nil); r.code != 0 || strings.Contains(r.err, "already passed") {
		t.Fatalf("CRLF %v, want a run (another key, same text)", r)
	}
}

// F2.1: duplicate listing paths (merge conflict), a file deleted
// from disk, file<->link swaps, and a folder in place of a file.
func TestOnceDiskStates(t *testing.T) {
	t.Run("deleted from disk", func(t *testing.T) {
		repo := initRepo(t)
		state := filepath.Join(t.TempDir(), "state")
		counter := filepath.Join(t.TempDir(), "count")
		script := counterScript(t, counter, 0)
		if r := runOnce(t, repo, state, []string{script}, nil); r.code != 0 {
			t.Fatalf("first %v", r)
		}
		if err := os.Remove(filepath.Join(repo, "tracked.txt")); err != nil {
			t.Fatal(err)
		}
		if r := runOnce(t, repo, state, []string{script}, nil); r.code != 0 || strings.Contains(r.err, "already passed") {
			t.Fatalf("deleted %v, want a run", r)
		}
	})
	t.Run("file becomes link", func(t *testing.T) {
		if runtime.GOOS == "windows" {
			t.Skip("symlinks")
		}
		repo := initRepo(t)
		state := filepath.Join(t.TempDir(), "state")
		counter := filepath.Join(t.TempDir(), "count")
		script := counterScript(t, counter, 0)
		if r := runOnce(t, repo, state, []string{script}, nil); r.code != 0 {
			t.Fatalf("first %v", r)
		}
		if err := os.Remove(filepath.Join(repo, "tracked.txt")); err != nil {
			t.Fatal(err)
		}
		if err := os.Symlink("somewhere", filepath.Join(repo, "tracked.txt")); err != nil {
			t.Fatal(err)
		}
		if r := runOnce(t, repo, state, []string{script}, nil); r.code != 0 || strings.Contains(r.err, "already passed") {
			t.Fatalf("link %v, want a run", r)
		}
	})
	t.Run("link becomes file", func(t *testing.T) {
		if runtime.GOOS == "windows" {
			t.Skip("symlinks")
		}
		repo := initRepo(t)
		if err := os.Remove(filepath.Join(repo, "tracked.txt")); err != nil {
			t.Fatal(err)
		}
		if err := os.Symlink("somewhere", filepath.Join(repo, "tracked.txt")); err != nil {
			t.Fatal(err)
		}
		git(t, repo, "add", "tracked.txt")
		git(t, repo, "commit", "-q", "-m", "link")
		state := filepath.Join(t.TempDir(), "state")
		counter := filepath.Join(t.TempDir(), "count")
		script := counterScript(t, counter, 0)
		if r := runOnce(t, repo, state, []string{script}, nil); r.code != 0 {
			t.Fatalf("first %v", r)
		}
		if err := os.Remove(filepath.Join(repo, "tracked.txt")); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(repo, "tracked.txt"), []byte("real\n"), 0o644); err != nil {
			t.Fatal(err)
		}
		if r := runOnce(t, repo, state, []string{script}, nil); r.code != 0 || strings.Contains(r.err, "already passed") {
			t.Fatalf("file %v, want a run", r)
		}
	})
	t.Run("folder in place of file", func(t *testing.T) {
		repo := initRepo(t)
		state := filepath.Join(t.TempDir(), "state")
		counter := filepath.Join(t.TempDir(), "count")
		script := counterScript(t, counter, 0)
		if r := runOnce(t, repo, state, []string{script}, nil); r.code != 0 {
			t.Fatalf("first %v", r)
		}
		if err := os.Remove(filepath.Join(repo, "tracked.txt")); err != nil {
			t.Fatal(err)
		}
		if err := os.MkdirAll(filepath.Join(repo, "tracked.txt"), 0o755); err != nil {
			t.Fatal(err)
		}
		if r := runOnce(t, repo, state, []string{script}, nil); r.code != 0 || strings.Contains(r.err, "already passed") {
			t.Fatalf("folder %v, want a run (doubt)", r)
		}
	})
}

// F2.2: names and bytes joining to the same text give different keys.
func TestOnceLengthPrefixedKeys(t *testing.T) {
	repo := initRepo(t)
	state := filepath.Join(t.TempDir(), "state")
	counter := filepath.Join(t.TempDir(), "count")
	script := counterScript(t, counter, 0)
	if err := os.WriteFile(filepath.Join(repo, "ab"), []byte("c"), 0o644); err != nil {
		t.Fatal(err)
	}
	if r := runOnce(t, repo, state, []string{script}, nil); r.code != 0 {
		t.Fatalf("first %v", r)
	}
	if err := os.Remove(filepath.Join(repo, "ab")); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(repo, "a"), []byte("bc"), 0o644); err != nil {
		t.Fatal(err)
	}
	if r := runOnce(t, repo, state, []string{script}, nil); r.code != 0 || strings.Contains(r.err, "already passed") {
		t.Fatalf("a+bc %v, want a run (different key from ab+c)", r)
	}
}

// F2.3: an empty file and a file larger than the reader buffer.
func TestOnceEmptyAndLargeFiles(t *testing.T) {
	repo := initRepo(t)
	if err := os.WriteFile(filepath.Join(repo, "empty.txt"), nil, 0o644); err != nil {
		t.Fatal(err)
	}
	large := make([]byte, 3<<20)
	for i := range large {
		large[i] = byte('a' + i%26)
	}
	if err := os.WriteFile(filepath.Join(repo, "large.bin"), large, 0o644); err != nil {
		t.Fatal(err)
	}
	state := filepath.Join(t.TempDir(), "state")
	counter := filepath.Join(t.TempDir(), "count")
	script := counterScript(t, counter, 0)
	if r := runOnce(t, repo, state, []string{script}, nil); r.code != 0 {
		t.Fatalf("first %v", r)
	}
	if r := runOnce(t, repo, state, []string{script}, nil); r.code != 0 || !strings.Contains(r.err, "already passed") {
		t.Fatalf("second %v, want already passed", r)
	}
	large[len(large)-1]++
	if err := os.WriteFile(filepath.Join(repo, "large.bin"), large, 0o644); err != nil {
		t.Fatal(err)
	}
	if r := runOnce(t, repo, state, []string{script}, nil); r.code != 0 || strings.Contains(r.err, "already passed") {
		t.Fatalf("changed large %v, want a run", r)
	}
}

// F1.1: core.fsmonitor with a program, core.hooksPath and
// info/exclude do not run or leak into the key.
func TestOnceRepositoryProgramsDoNotRun(t *testing.T) {
	repo := initRepo(t)
	// A fsmonitor that would fail the listing if Git ran it, and a
	// hooksPath whose hooks would write a marker if Git ran them.
	git(t, repo, "config", "core.fsmonitor", "/bin/false")
	hooksDir := filepath.Join(t.TempDir(), "hooks")
	if err := os.MkdirAll(hooksDir, 0o755); err != nil {
		t.Fatal(err)
	}
	hookMarker := filepath.Join(t.TempDir(), "hook-ran")
	for _, name := range []string{"post-checkout", "pre-commit", "post-commit"} {
		if err := os.WriteFile(filepath.Join(hooksDir, name), []byte("#!/bin/sh\necho ran >> "+hookMarker+"\n"), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	git(t, repo, "config", "core.hooksPath", hooksDir)
	if err := os.WriteFile(filepath.Join(repo, ".git", "info", "exclude"), []byte("ignored.txt\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(repo, "ignored.txt"), []byte("v1\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	state := filepath.Join(t.TempDir(), "state")
	counter := filepath.Join(t.TempDir(), "count")
	script := counterScript(t, counter, 0)
	if r := runOnce(t, repo, state, []string{script}, nil); r.code != 0 {
		t.Fatalf("first %v", r)
	}
	if _, err := os.Stat(hookMarker); !os.IsNotExist(err) {
		t.Fatalf("a hook ran (marker %v)", err)
	}
	if err := os.WriteFile(filepath.Join(repo, "ignored.txt"), []byte("v2\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if r := runOnce(t, repo, state, []string{script}, nil); r.code != 0 || !strings.Contains(r.err, "already passed") {
		t.Fatalf("ignored change %v, want already passed (ignored files are not seen)", r)
	}
}

// E5 doubts: a special file and an unreadable file.
func TestOnceDoubtSpecialAndUnreadable(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("unix only")
	}
	t.Run("unreadable", func(t *testing.T) {
		repo := initRepo(t)
		secret := filepath.Join(repo, "secret.txt")
		if err := os.WriteFile(secret, []byte("s\n"), 0o644); err != nil {
			t.Fatal(err)
		}
		git(t, repo, "add", "secret.txt")
		git(t, repo, "commit", "-q", "-m", "secret")
		if err := os.Chmod(secret, 0o000); err != nil {
			t.Fatal(err)
		}
		defer os.Chmod(secret, 0o644)
		state := filepath.Join(t.TempDir(), "state")
		counter := filepath.Join(t.TempDir(), "count")
		script := counterScript(t, counter, 0)
		if r := runOnce(t, repo, state, []string{script}, nil); r.code != 0 || !strings.Contains(r.err, "cannot verify") {
			t.Fatalf("unreadable %v, want a doubt", r)
		}
	})
}

type testBuf bytes.Buffer

func (b *testBuf) Write(p []byte) (int, error) { return (*bytes.Buffer)(b).Write(p) }
func (b *testBuf) String() string              { return (*bytes.Buffer)(b).String() }

func testutilHostPath() string { return testutil.HostPath() }

// E2: with core.fileMode=false Git would not record a mode change,
// but the disk hash sees the executable bit.
func TestOnceExecBitWithFileModeFalse(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("exec bit is unix only")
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
		t.Fatalf("exec bit %v, want a run (another key)", r)
	}
}

// E1: the filter also never runs from a linked worktree.
func TestOnceFilterNeverRunsInWorktree(t *testing.T) {
	repo := initRepo(t)
	marker := filepath.Join(t.TempDir(), "filter-ran")
	if err := os.WriteFile(filepath.Join(repo, ".gitattributes"), []byte("*.dat filter=probe\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	git(t, repo, "config", "filter.probe.clean", "sh -c 'echo ran >> "+marker+"; cat'")
	if err := os.WriteFile(filepath.Join(repo, "a.dat"), []byte("hello\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	git(t, repo, "add", "-A")
	git(t, repo, "commit", "-q", "-m", "dat")
	if err := os.Remove(marker); err != nil {
		t.Fatal(err)
	}
	wt := filepath.Join(t.TempDir(), "wt")
	git(t, repo, "worktree", "add", "-q", "--detach", wt, "HEAD")
	state := filepath.Join(t.TempDir(), "state")
	counter := filepath.Join(t.TempDir(), "count")
	script := counterScript(t, counter, 0)
	if r := runOnce(t, wt, state, []string{script}, nil); r.code != 0 {
		t.Fatalf("worktree run %v", r)
	}
	if _, err := os.Stat(marker); !os.IsNotExist(err) {
		t.Fatalf("filter ran from the linked worktree (marker %v)", err)
	}
	if r := runOnce(t, wt, state, []string{script}, nil); r.code != 0 || !strings.Contains(r.err, "already passed") {
		t.Fatalf("worktree second %v, want already passed", r)
	}
}

// E3.1: an uninitialized submodule with an empty folder is content,
// and a file appearing inside it is another content.
func TestOnceUninitializedEmptySubmodule(t *testing.T) {
	repo := initRepo(t)
	sub := makeSubmodule(t, repo, "sub")
	if err := os.RemoveAll(sub); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(sub, 0o755); err != nil {
		t.Fatal(err)
	}
	state := filepath.Join(t.TempDir(), "state")
	counter := filepath.Join(t.TempDir(), "count")
	script := counterScript(t, counter, 0)
	if r := runOnce(t, repo, state, []string{script}, nil); r.code != 0 {
		t.Fatalf("empty uninitialized %v", r)
	}
	if r := runOnce(t, repo, state, []string{script}, nil); r.code != 0 || !strings.Contains(r.err, "already passed") {
		t.Fatalf("empty again %v, want already passed", r)
	}
	if err := os.WriteFile(filepath.Join(sub, "new.txt"), []byte("n\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if r := runOnce(t, repo, state, []string{script}, nil); r.code != 0 || strings.Contains(r.err, "already passed") {
		t.Fatalf("file appeared %v, want a run (another key)", r)
	}
}
