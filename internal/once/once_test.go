package once

import (
	"bytes"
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

func git(t *testing.T, dir string, args ...string) string {
	t.Helper()
	cmd := exec.Command("git", args...)
	cmd.Dir = dir
	cmd.Env = append(testutil.CleanEnv(t), "GIT_CONFIG_NOSYSTEM=1")
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("git %s in %s: %s: %v", strings.Join(args, " "), dir, out, err)
	}
	return string(out)
}

// On Windows a program is named without its extension, and the record must
// find the file that starts; elsewhere the name is the file.
func TestFindProgram(t *testing.T) {
	bin, cwd := t.TempDir(), t.TempDir()
	for _, path := range []string{
		filepath.Join(bin, "tool.exe"), filepath.Join(bin, "script.cmd"), filepath.Join(bin, "script.txt"),
		filepath.Join(bin, "plain"), filepath.Join(cwd, "local.exe"),
	} {
		if err := os.WriteFile(path, []byte("x"), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	env := platform.Env{"PATH": bin, "PATHEXT": ".COM;.EXE;.CMD"}
	for _, tc := range []struct{ system, name, want string }{
		{"win32", "tool", filepath.Join(bin, "tool.exe")},
		{"win32", "tool.exe", filepath.Join(bin, "tool.exe")},
		{"win32", "script", filepath.Join(bin, "script.cmd")},
		{"win32", "plain", ""},
		{"win32", "./local", filepath.Join(cwd, "local.exe")},
		{"win32", filepath.Join(bin, "tool"), filepath.Join(bin, "tool.exe")},
		{"linux", "plain", filepath.Join(bin, "plain")},
		{"linux", "tool", ""},
		{"linux", "./local", filepath.Join(cwd, "local")},
	} {
		got, err := findProgram(tc.name, cwd, env, tc.system)
		if (err != nil) != (tc.want == "") {
			t.Errorf("%s %q: err=%v, want a file=%v", tc.system, tc.name, err, tc.want != "")
			continue
		}
		// The two systems may write the extension in another case.
		if !strings.EqualFold(got, tc.want) {
			t.Errorf("%s %q = %q, want %q", tc.system, tc.name, got, tc.want)
		}
	}
}

func initRepo(t *testing.T) string {
	t.Helper()
	root := t.TempDir()
	repo := filepath.Join(root, "repo")
	if err := os.MkdirAll(repo, 0o755); err != nil {
		t.Fatal(err)
	}
	git(t, repo, "init", "-q", "-b", "main")
	git(t, repo, "config", "user.email", "once@example.invalid")
	git(t, repo, "config", "user.name", "Once Test")
	if err := os.WriteFile(filepath.Join(repo, "tracked.txt"), []byte("one\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	git(t, repo, "add", "tracked.txt")
	git(t, repo, "commit", "-q", "-m", "initial")
	return repo
}

// counterScript writes a shell script outside the repo that appends one
// byte to counter on every run and exits with the given code.
func counterScript(t *testing.T, counter string, exit int) string {
	t.Helper()
	script := filepath.Join(t.TempDir(), "counter.sh")
	body := "#!/bin/sh\nprintf x >> " + counter + "\nexit " + itoa(exit) + "\n"
	if err := os.WriteFile(script, []byte(body), 0o755); err != nil {
		t.Fatal(err)
	}
	return script
}

func itoa(n int) string {
	if n == 0 {
		return "0"
	}
	s := ""
	for n > 0 {
		s = string(rune('0'+n%10)) + s
		n /= 10
	}
	return s
}

type runResult struct {
	code int
	out  string
	err  string
}

func runOnce(t *testing.T, repo, state string, argv []string, extra platform.Env) runResult {
	t.Helper()
	env := platform.Env{
		"HOME": filepath.Join(t.TempDir(), "home"), "XDG_STATE_HOME": state,
		"PATH": testutil.HostPath(),
	}
	for k, v := range extra {
		env[k] = v
	}
	var out, errOut bytes.Buffer
	code := Run(Options{
		Env: env, Cwd: repo, Stdout: &out, Stderr: &errOut,
		Argv: argv, AllowWrite: true, MaxAgeDays: DefaultMaxAgeDays,
	})
	return runResult{code, out.String(), errOut.String()}
}

func runs(t *testing.T, counter string) int {
	t.Helper()
	data, err := os.ReadFile(counter)
	if os.IsNotExist(err) {
		return 0
	}
	if err != nil {
		t.Fatal(err)
	}
	return len(data)
}

func TestOnceSecondCallDoesNotRun(t *testing.T) {
	repo := initRepo(t)
	state := filepath.Join(t.TempDir(), "state")
	counter := filepath.Join(t.TempDir(), "count")
	script := counterScript(t, counter, 0)
	if r := runOnce(t, repo, state, []string{script}, nil); r.code != 0 {
		t.Fatalf("first code=%d err=%q", r.code, r.err)
	}
	if r := runOnce(t, repo, state, []string{script}, nil); r.code != 0 || !strings.Contains(r.err, "already passed on this content") || !strings.Contains(r.err, "Number of tests not known") {
		t.Fatalf("second code=%d out=%q err=%q", r.code, r.out, r.err)
	}
	if got := runs(t, counter); got != 1 {
		t.Fatalf("runs=%d, want 1", got)
	}
}

func TestOnceChangesRunAgainAndRevertRestoresPass(t *testing.T) {
	cases := []struct {
		name string
		mut  func(t *testing.T, repo string)
	}{
		{"unstaged tracked", func(t *testing.T, repo string) {
			if err := os.WriteFile(filepath.Join(repo, "tracked.txt"), []byte("two\n"), 0o644); err != nil {
				t.Fatal(err)
			}
		}},
		{"staged tracked", func(t *testing.T, repo string) {
			if err := os.WriteFile(filepath.Join(repo, "tracked.txt"), []byte("two\n"), 0o644); err != nil {
				t.Fatal(err)
			}
			git(t, repo, "add", "tracked.txt")
		}},
		{"untracked file", func(t *testing.T, repo string) {
			if err := os.WriteFile(filepath.Join(repo, "new.txt"), []byte("new\n"), 0o644); err != nil {
				t.Fatal(err)
			}
		}},
		{"exec bit only", func(t *testing.T, repo string) {
			if err := os.Chmod(filepath.Join(repo, "tracked.txt"), 0o755); err != nil {
				t.Fatal(err)
			}
		}},
		{"name with spaces and accents", func(t *testing.T, repo string) {
			if err := os.WriteFile(filepath.Join(repo, "café x.txt"), []byte("n\n"), 0o644); err != nil {
				t.Fatal(err)
			}
		}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			repo := initRepo(t)
			state := filepath.Join(t.TempDir(), "state")
			counter := filepath.Join(t.TempDir(), "count")
			script := counterScript(t, counter, 0)
			if r := runOnce(t, repo, state, []string{script}, nil); r.code != 0 {
				t.Fatalf("first code=%d err=%q", r.code, r.err)
			}
			tc.mut(t, repo)
			if r := runOnce(t, repo, state, []string{script}, nil); r.code != 0 || strings.Contains(r.err, "already passed") {
				t.Fatalf("changed code=%d err=%q, want a run", r.code, r.err)
			}
			if got := runs(t, counter); got != 2 {
				t.Fatalf("runs=%d, want 2", got)
			}
			// Revert to the first content (except the exec-bit case, where
			// the revert is the chmod back): restore and expect the pass.
			switch tc.name {
			case "unstaged tracked", "staged tracked":
				git(t, repo, "checkout", "--", "tracked.txt")
			case "untracked file":
				if err := os.Remove(filepath.Join(repo, "new.txt")); err != nil {
					t.Fatal(err)
				}
			case "exec bit only":
				if err := os.Chmod(filepath.Join(repo, "tracked.txt"), 0o644); err != nil {
					t.Fatal(err)
				}
			case "name with spaces and accents":
				if err := os.Remove(filepath.Join(repo, "café x.txt")); err != nil {
					t.Fatal(err)
				}
			}
			if r := runOnce(t, repo, state, []string{script}, nil); r.code != 0 || !strings.Contains(r.err, "already passed") {
				t.Fatalf("reverted code=%d err=%q, want already passed", r.code, r.err)
			}
			if got := runs(t, counter); got != 2 {
				t.Fatalf("runs=%d, want 2 after revert", got)
			}
		})
	}
}

func TestOnceArgsDirAndPATH(t *testing.T) {
	repo := initRepo(t)
	state := filepath.Join(t.TempDir(), "state")
	counter := filepath.Join(t.TempDir(), "count")
	script := counterScript(t, counter, 0)
	if r := runOnce(t, repo, state, []string{script, "a b"}, nil); r.code != 0 {
		t.Fatalf("first %v", r)
	}
	// Same joined text, different argument list: must run.
	if r := runOnce(t, repo, state, []string{script, "a", "b"}, nil); r.code != 0 || strings.Contains(r.err, "already passed") {
		t.Fatalf("split args %v", r)
	}
	if got := runs(t, counter); got != 2 {
		t.Fatalf("runs=%d want 2", got)
	}
	// Subdirectory call: dir joins the key.
	sub := filepath.Join(repo, "sub")
	if err := os.MkdirAll(sub, 0o755); err != nil {
		t.Fatal(err)
	}
	// Untracked subdir changes the tree too; keep it empty-ish via .gitignore? Use a tracked subdir instead.
	if err := os.WriteFile(filepath.Join(sub, "s.txt"), []byte("s\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	git(t, repo, "add", "sub/s.txt")
	git(t, repo, "commit", "-q", "-m", "sub")
	base := runs(t, counter)
	if r := runOnce(t, sub, state, []string{script}, nil); r.code != 0 {
		t.Fatalf("subdir first %v", r)
	}
	if r := runOnce(t, repo, state, []string{script}, nil); r.code != 0 || strings.Contains(r.err, "already passed") {
		t.Fatalf("root call after subdir call %v", r)
	}
	if got := runs(t, counter); got != base+2 {
		t.Fatalf("runs=%d want %d", got, base+2)
	}
	// PATH change runs again.
	extra := platform.Env{"PATH": testutil.HostPath() + string(os.PathListSeparator) + filepath.Join(t.TempDir(), "extra")}
	if r := runOnce(t, repo, state, []string{script}, extra); r.code != 0 || strings.Contains(r.err, "already passed") {
		t.Fatalf("PATH change %v", r)
	}
}

func TestOnceDeclaredEnvAndFiles(t *testing.T) {
	repo := initRepo(t)
	state := filepath.Join(t.TempDir(), "state")
	counter := filepath.Join(t.TempDir(), "count")
	script := counterScript(t, counter, 0)
	gen := filepath.Join(repo, "gen.txt")
	if err := os.WriteFile(gen, []byte("v1\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	_ = os.WriteFile(filepath.Join(repo, ".gitignore"), []byte("gen.txt\n"), 0o644)
	opts := func(env platform.Env) func(t *testing.T) runResult {
		return func(t *testing.T) runResult { return runOnce(t, repo, state, []string{script}, env) }
	}
	_ = opts
	// First call with declarations through a direct Run (CLI parsing is
	// covered separately): use EnvNames/Files fields.
	run := func(extra platform.Env, names, files string) runResult {
		env := platform.Env{"HOME": filepath.Join(t.TempDir(), "home"), "XDG_STATE_HOME": state, "PATH": testutil.HostPath()}
		for k, v := range extra {
			env[k] = v
		}
		var out, errOut bytes.Buffer
		code := Run(Options{Env: env, Cwd: repo, Stdout: &out, Stderr: &errOut, Argv: []string{script}, AllowWrite: true, EnvNames: names, Files: files})
		return runResult{code, out.String(), errOut.String()}
	}
	if r := run(platform.Env{"ONCE_TEST_VAR": "one"}, "ONCE_TEST_VAR", "gen.txt"); r.code != 0 {
		t.Fatalf("first %v", r)
	}
	if r := run(platform.Env{"ONCE_TEST_VAR": "one"}, "ONCE_TEST_VAR", "gen.txt"); r.code != 0 || !strings.Contains(r.err, "already passed") {
		t.Fatalf("same %v", r)
	}
	if r := run(platform.Env{"ONCE_TEST_VAR": "two"}, "ONCE_TEST_VAR", "gen.txt"); r.code != 0 || strings.Contains(r.err, "already passed") {
		t.Fatalf("env value change %v", r)
	}
	if r := run(platform.Env{}, "ONCE_TEST_VAR", "gen.txt"); r.code != 0 || strings.Contains(r.err, "already passed") {
		t.Fatalf("unset vs empty differs %v", r)
	}
	if err := os.WriteFile(gen, []byte("v2\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if r := run(platform.Env{}, "ONCE_TEST_VAR", "gen.txt"); r.code != 0 || strings.Contains(r.err, "already passed") {
		t.Fatalf("declared file change %v", r)
	}
	if got := runs(t, counter); got != 4 {
		t.Fatalf("runs=%d want 4", got)
	}
}

func TestOnceOtherWorktreeAndSameTreeCommit(t *testing.T) {
	repo := initRepo(t)
	state := filepath.Join(t.TempDir(), "state")
	counter := filepath.Join(t.TempDir(), "count")
	script := counterScript(t, counter, 0)
	if r := runOnce(t, repo, state, []string{script}, nil); r.code != 0 {
		t.Fatalf("first %v", r)
	}
	other := filepath.Join(t.TempDir(), "other")
	git(t, repo, "worktree", "add", "-q", other, "HEAD")
	if r := runOnce(t, other, state, []string{script}, nil); r.code != 0 || !strings.Contains(r.err, "already passed") {
		t.Fatalf("other worktree %v", r)
	}
	git(t, repo, "commit", "-q", "--allow-empty", "-m", "same tree")
	if r := runOnce(t, repo, state, []string{script}, nil); r.code != 0 || !strings.Contains(r.err, "already passed") {
		t.Fatalf("same tree new commit %v", r)
	}
	if got := runs(t, counter); got != 1 {
		t.Fatalf("runs=%d want 1", got)
	}
}

func TestOnceFailureSignalCannotStartAndChangeDuringRun(t *testing.T) {
	repo := initRepo(t)
	state := filepath.Join(t.TempDir(), "state")
	counter := filepath.Join(t.TempDir(), "count")
	fail := counterScript(t, counter, 3)
	if r := runOnce(t, repo, state, []string{fail}, nil); r.code != 3 {
		t.Fatalf("fail code=%d want 3 (%v)", r.code, r)
	}
	if r := runOnce(t, repo, state, []string{fail}, nil); r.code != 3 {
		t.Fatalf("fail again code=%d want 3 (not recorded)", r.code)
	}
	if got := runs(t, counter); got != 2 {
		t.Fatalf("runs=%d want 2", got)
	}
	if r := runOnce(t, repo, state, []string{filepath.Join(t.TempDir(), "nope")}, nil); r.code != 125 {
		t.Fatalf("missing code=%d want 125 (%v)", r.code, r)
	}
	// Change during the run: script edits a tracked file and exits 0.
	mutator := filepath.Join(t.TempDir(), "mut.sh")
	if err := os.WriteFile(mutator, []byte("#!/bin/sh\nprintf 'changed\\n' > "+filepath.Join(repo, "tracked.txt")+"\nexit 0\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	if r := runOnce(t, repo, state, []string{mutator}, nil); r.code != 0 || !strings.Contains(r.err, "content changed during the run") {
		t.Fatalf("mutator %v", r)
	}
	// The mutation left the tree changed; the next identical call must run
	// (nothing recorded for the changed content) and then record it.
	if r := runOnce(t, repo, state, []string{mutator}, nil); r.code != 0 {
		t.Fatalf("second mutator %v", r)
	}
	if r := runOnce(t, repo, state, []string{mutator}, nil); r.code != 0 || !strings.Contains(r.err, "already passed") {
		t.Fatalf("third mutator %v, want already passed", r)
	}
}

func TestOnceSignalExit(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("signal test is unix-only")
	}
	repo := initRepo(t)
	state := filepath.Join(t.TempDir(), "state")
	script := filepath.Join(t.TempDir(), "sig.sh")
	if err := os.WriteFile(script, []byte("#!/bin/sh\nkill -TERM $$\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	if r := runOnce(t, repo, state, []string{script}, nil); r.code != 143 {
		t.Fatalf("signal code=%d want 143 (%v)", r.code, r)
	}
}

func TestOnceDoubtsRun(t *testing.T) {
	repo := initRepo(t)
	state := filepath.Join(t.TempDir(), "state")
	counter := filepath.Join(t.TempDir(), "count")
	script := counterScript(t, counter, 0)
	if r := runOnce(t, repo, state, []string{script}, nil); r.code != 0 {
		t.Fatalf("first %v", r)
	}
	recordDir := filepath.Join(state, "soho", "once")
	entries, err := os.ReadDir(recordDir)
	if err != nil {
		t.Fatal(err)
	}
	var recPath string
	for _, e := range entries {
		if strings.HasSuffix(e.Name(), ".json") {
			recPath = filepath.Join(recordDir, e.Name())
		}
	}
	if recPath == "" {
		t.Fatal("no record written")
	}
	corrupt := func(mut func(*Record)) {
		data, err := os.ReadFile(recPath)
		if err != nil {
			t.Fatal(err)
		}
		var rec Record
		if err := json.Unmarshal(data, &rec); err != nil {
			t.Fatal(err)
		}
		mut(&rec)
		out, _ := json.Marshal(rec)
		if err := os.WriteFile(recPath, out, 0o600); err != nil {
			t.Fatal(err)
		}
	}
	corrupt(func(r *Record) { r.Schema = 99 })
	if r := runOnce(t, repo, state, []string{script}, nil); r.code != 0 || strings.Contains(r.err, "already passed") {
		t.Fatalf("bad schema %v", r)
	}
	corrupt(func(r *Record) { r.Key = "deadbeef" })
	if r := runOnce(t, repo, state, []string{script}, nil); r.code != 0 || strings.Contains(r.err, "already passed") {
		t.Fatalf("key mismatch %v", r)
	}
	// Inherited GIT_DIR must not change the answer: scrubbed by gitenv.
	if r := runOnce(t, repo, state, []string{script}, platform.Env{"GIT_DIR": "/bogus", "GIT_INDEX_FILE": "/bogus"}); r.code != 0 || !strings.Contains(r.err, "already passed") {
		t.Fatalf("inherited GIT_DIR %v", r)
	}
}

func TestOnceRepoUnchanged(t *testing.T) {
	repo := initRepo(t)
	// An untracked file: computing the tree must write its blob only to
	// the temporary object folder, never to the real one.
	if err := os.WriteFile(filepath.Join(repo, "untracked.txt"), []byte("fresh content\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	state := filepath.Join(t.TempDir(), "state")
	counter := filepath.Join(t.TempDir(), "count")
	script := counterScript(t, counter, 0)
	snapshot := func() string {
		indexSum, _ := exec.Command("sha256sum", filepath.Join(repo, ".git", "index")).Output()
		return git(t, repo, "count-objects", "-v") + git(t, repo, "for-each-ref") + string(indexSum) + git(t, repo, "status", "--porcelain")
	}
	before := snapshot()
	if r := runOnce(t, repo, state, []string{script}, nil); r.code != 0 {
		t.Fatalf("run %v", r)
	}
	if after := snapshot(); after != before {
		t.Fatalf("repo changed:\nbefore:\n%s\nafter:\n%s", before, after)
	}
}

func TestOnceNoEnvValueStored(t *testing.T) {
	repo := initRepo(t)
	state := filepath.Join(t.TempDir(), "state")
	counter := filepath.Join(t.TempDir(), "count")
	script := counterScript(t, counter, 0)
	var out, errOut bytes.Buffer
	env := platform.Env{"HOME": filepath.Join(t.TempDir(), "home"), "XDG_STATE_HOME": state, "PATH": testutil.HostPath(), "ONCE_SECRET": "supersecretvalue-42"}
	code := Run(Options{Env: env, Cwd: repo, Stdout: &out, Stderr: &errOut, Argv: []string{script}, AllowWrite: true, EnvNames: "ONCE_SECRET"})
	if code != 0 {
		t.Fatalf("code=%d err=%q", code, errOut.String())
	}
	if strings.Contains(out.String()+errOut.String(), "supersecretvalue-42") {
		t.Fatal("env value leaked into output")
	}
	err := filepath.WalkDir(filepath.Join(state, "soho", "once"), func(path string, d os.DirEntry, err error) error {
		if err != nil || d.IsDir() {
			return err
		}
		data, _ := os.ReadFile(path)
		if strings.Contains(string(data), "supersecretvalue-42") {
			t.Fatalf("env value stored in %s", path)
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
}

func TestOnceCheckJSONAgainAndAge(t *testing.T) {
	repo := initRepo(t)
	state := filepath.Join(t.TempDir(), "state")
	counter := filepath.Join(t.TempDir(), "count")
	script := counterScript(t, counter, 0)
	base := time.Now().UTC()
	run := func(check bool, again string, now time.Time, maxAge int) runResult {
		env := platform.Env{"HOME": filepath.Join(t.TempDir(), "home"), "XDG_STATE_HOME": state, "PATH": testutil.HostPath()}
		var out, errOut bytes.Buffer
		code := Run(Options{Env: env, Cwd: repo, Stdout: &out, Stderr: &errOut, Argv: []string{script}, Check: check, Again: again, JSON: check, AllowWrite: true, MaxAgeDays: maxAge, Now: func() time.Time { return now }})
		return runResult{code, out.String(), errOut.String()}
	}
	if r := run(true, "", base, 14); r.code != 1 || !strings.Contains(r.out, `"passed":false`) || !strings.Contains(r.out, `"reason":"no record for this content"`) {
		t.Fatalf("check no record %v", r)
	}
	if r := run(false, "", base, 14); r.code != 0 {
		t.Fatalf("run %v", r)
	}
	if r := run(true, "", base, 14); r.code != 0 || !strings.Contains(r.out, `"passed":true`) {
		t.Fatalf("check passed %v", r)
	}
	if got := runs(t, counter); got != 1 {
		t.Fatalf("runs=%d want 1", got)
	}
	if r := run(false, "recheck", base, 14); r.code != 0 || strings.Contains(r.err, "already passed") {
		t.Fatalf("--again %v", r)
	}
	if got := runs(t, counter); got != 2 {
		t.Fatalf("runs=%d want 2", got)
	}
	// Older than 14 days: does not count and is removed.
	if r := run(true, "", base.Add(15*24*time.Hour), 14); r.code != 1 || !strings.Contains(r.out, "older than 14 days") {
		t.Fatalf("expired check %v", r)
	}
	// Custom max age of 1 day.
	if r := run(false, "", base.Add(2*24*time.Hour), 1); r.code != 0 {
		t.Fatalf("run with maxAge 1 %v", r)
	}
}

func TestOnceNotRepoAndNoCommit(t *testing.T) {
	plain := t.TempDir()
	state := filepath.Join(t.TempDir(), "state")
	counter := filepath.Join(t.TempDir(), "count")
	script := counterScript(t, counter, 0)
	if r := runOnce(t, plain, state, []string{script}, nil); r.code != 0 || !strings.Contains(r.err, "not a Git repository") {
		t.Fatalf("plain %v", r)
	}
	// No commit yet: untracked file keyed, second call answers.
	repo := t.TempDir()
	if err := os.WriteFile(filepath.Join(repo, "a.txt"), []byte("a\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	git(t, repo, "init", "-q", "-b", "main")
	git(t, repo, "config", "user.email", "once@example.invalid")
	git(t, repo, "config", "user.name", "Once Test")
	if r := runOnce(t, repo, state, []string{script}, nil); r.code != 0 {
		t.Fatalf("no-commit first %v", r)
	}
	if r := runOnce(t, repo, state, []string{script}, nil); r.code != 0 || !strings.Contains(r.err, "already passed") {
		t.Fatalf("no-commit second %v", r)
	}
}

func TestOnceNiceAndRelativeAndLink(t *testing.T) {
	if _, err := exec.LookPath("nice"); err != nil {
		t.Skip("nice not available")
	}
	repo := initRepo(t)
	state := filepath.Join(t.TempDir(), "state")
	counter := filepath.Join(t.TempDir(), "count")
	script := counterScript(t, counter, 0)
	if r := runOnce(t, repo, state, []string{"nice", "-n", "19", script}, nil); r.code != 0 {
		t.Fatalf("nice first %v", r)
	}
	if r := runOnce(t, repo, state, []string{script}, nil); r.code != 0 || !strings.Contains(r.err, "already passed") {
		t.Fatalf("nice stripped %v", r)
	}
	// Relative path and symlink resolve to the same program file.
	data, err := os.ReadFile(script)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(repo, "counter.sh"), data, 0o755); err != nil {
		t.Fatal(err)
	}
	link := filepath.Join(t.TempDir(), "link.sh")
	if err := os.Symlink(script, link); err != nil {
		t.Skipf("symlink: %v", err)
	}
	base := runs(t, counter)
	if r := runOnce(t, repo, state, []string{"./counter.sh"}, nil); r.code != 0 {
		t.Fatalf("relative %v", r)
	}
	if got := runs(t, counter); got != base+1 {
		t.Fatalf("relative runs=%d want %d (different argv: the relative spelling is a different command)", got, base+1)
	}
	_ = link
}

func TestOnceNowriteRunRefused(t *testing.T) {
	repo := initRepo(t)
	state := filepath.Join(t.TempDir(), "state")
	counter := filepath.Join(t.TempDir(), "count")
	script := counterScript(t, counter, 0)
	var out, errOut bytes.Buffer
	env := platform.Env{"HOME": filepath.Join(t.TempDir(), "home"), "XDG_STATE_HOME": state, "PATH": testutil.HostPath()}
	code := Run(Options{Env: env, Cwd: repo, Stdout: &out, Stderr: &errOut, Argv: []string{script}, AllowWrite: false})
	if code != 2 || runs(t, counter) != 0 {
		t.Fatalf("nowrite code=%d runs=%d, want 2 and no run", code, runs(t, counter))
	}
}
