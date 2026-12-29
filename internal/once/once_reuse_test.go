package once

import (
	"bytes"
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

// unwrapCases: the four wrapped forms have one key, two different
// commands never do. The proof is a second call answering already
// passed after a wrapped first call.
func TestOnceWrapperFormsShareKey(t *testing.T) {
	if _, err := exec.LookPath("nice"); err != nil {
		t.Skip("nice not available")
	}
	repo := initRepo(t)
	state := filepath.Join(t.TempDir(), "state")
	counter := filepath.Join(t.TempDir(), "count")
	script := counterScript(t, counter, 0)
	// Run the plain script once, then each wrapped form must answer
	// already passed (same key after unwrapping).
	run := func(argv []string) runResult {
		env := platform.Env{"HOME": filepath.Join(t.TempDir(), "home"), "XDG_STATE_HOME": state, "PATH": testutil.HostPath()}
		var out, errOut bytes.Buffer
		code := Run(Options{Env: env, Cwd: repo, Stdout: &out, Stderr: &errOut, Argv: argv, AllowWrite: true, MaxAgeDays: DefaultMaxAgeDays})
		return runResult{code, out.String(), errOut.String()}
	}
	if r := run([]string{script}); r.code != 0 {
		t.Fatalf("plain first %v", r)
	}
	wrapped := [][]string{
		{"nice", "-n", "15", script},
		{"soho", "queue", "run", "--label", "a", "--", script},
		{"soho", "gate", "p", "5m", "--", script},
		{"soho", "queue", "run", "--label", "a", "--", "soho", "gate", "p", "5m", "--", script},
		{"nice", "-n", "15", "soho", "queue", "run", "--label", "a", "--", "nice", "-n", "19", script},
	}
	for _, argv := range wrapped {
		if r := run(argv); r.code != 0 || !strings.Contains(r.err, "already passed") {
			t.Errorf("wrapped %v: code=%d err=%q, want already passed", argv, r.code, r.err)
		}
	}
	// A different argument list never shares the key.
	if r := run([]string{script, "different"}); r.code != 0 || strings.Contains(r.err, "already passed") {
		t.Errorf("different args %v", r)
	}
}

func TestUnwrapArgv(t *testing.T) {
	cases := []struct {
		in, want []string
	}{
		{[]string{"go", "test", "./x/"}, []string{"go", "test", "./x/"}},
		{[]string{"nice", "-n", "15", "go", "test"}, []string{"go", "test"}},
		{[]string{"nice", "-n15", "go", "test"}, []string{"go", "test"}},
		{[]string{"nice", "-15", "go", "test"}, []string{"go", "test"}},
		{[]string{"nice", "--adjustment=15", "go", "test"}, []string{"go", "test"}},
		{[]string{"soho", "queue", "run", "--label", "a", "--", "go", "test"}, []string{"go", "test"}},
		{[]string{"soho", "gate", "p", "5m", "--", "go", "test"}, []string{"go", "test"}},
		{[]string{"nice", "-n", "15", "soho", "queue", "run", "--", "nice", "-n", "19", "soho", "gate", "p", "5m", "--", "go", "test"}, []string{"go", "test"}},
		{[]string{"soho", "queue", "run", "--label", "a", "go", "test"}, []string{"soho", "queue", "run", "--label", "a", "go", "test"}},
		{[]string{"soho", "other", "--", "go", "test"}, []string{"soho", "other", "--", "go", "test"}},
		{[]string{"soho", "queue", "run", "--"}, []string{"soho", "queue", "run", "--"}},
		{[]string{"nice", "go", "test"}, []string{"go", "test"}},
		{[]string{"nice", "nice", "-n", "15", "go", "test"}, []string{"go", "test"}},
		{[]string{"nice", "-n", "5", "nice", "--", "go", "test"}, []string{"go", "test"}},
		{[]string{"nice", "-n", "-5", "go", "test"}, []string{"go", "test"}},
		{[]string{"nice", "-n", "x", "go", "test"}, []string{"nice", "-n", "x", "go", "test"}},
		{[]string{"nice"}, []string{"nice"}},
		{[]string{"nice", "-n", "15"}, []string{"nice", "-n", "15"}},
		{[]string{"nice", "--version"}, []string{"nice", "--version"}},
	}
	for _, tc := range cases {
		if got := unwrapArgv(tc.in); strings.Join(got, " ") != strings.Join(tc.want, " ") {
			t.Errorf("unwrapArgv(%v) = %v, want %v", tc.in, got, tc.want)
		}
	}
}

// TestOnceGoTestNoRunNotRecorded: `go test -run` matching nothing
// exits 0, runs, says so on stderr and records nothing.
func TestOnceGoTestNoRunNotRecorded(t *testing.T) {
	repo := initRepo(t)
	// A package with one test, run through a wrapper that names the
	// go-test shape but prints a no-test output and exits 0.
	script := filepath.Join(t.TempDir(), "fake-go-test.sh")
	if err := os.WriteFile(script, []byte("#!/bin/sh\nprintf 'ok  \\texample/x\\t0.01s [no tests to run]\\n'\nexit 0\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	state := filepath.Join(t.TempDir(), "state")
	run := func(argv []string) runResult {
		env := platform.Env{"HOME": filepath.Join(t.TempDir(), "home"), "XDG_STATE_HOME": state, "PATH": testutil.HostPath()}
		var out, errOut bytes.Buffer
		code := Run(Options{Env: env, Cwd: repo, Stdout: &out, Stderr: &errOut, Argv: argv, AllowWrite: true, MaxAgeDays: DefaultMaxAgeDays})
		return runResult{code, out.String(), errOut.String()}
	}
	argv := []string{script, "test", "./x/", "-run", "Nothing"}
	if r := run(argv); r.code != 0 || !strings.Contains(r.err, "soho once: no test ran; not recorded") || !strings.Contains(r.out, "[no tests to run]") {
		t.Fatalf("no-run %v, want stderr note and copied output", r)
	}
	if r := run(argv); r.code != 0 || strings.Contains(r.err, "already passed") {
		t.Fatalf("second no-run %v, want a run again", r)
	}
}

// TestOnceListShowsReusableOnly: after a pass on the present content,
// --list shows it; after a byte change it does not; JSON carries
// schema, passes and skipped.
// TestOnceListSkipsAMisnamedRecord: a record whose key is not the name of
// its file is not reused, so --list does not show it.
func TestOnceListSkipsAMisnamedRecord(t *testing.T) {
	repo := initRepo(t)
	state := filepath.Join(t.TempDir(), "state")
	script := filepath.Join(t.TempDir(), "ok.sh")
	if err := os.WriteFile(script, []byte("#!/bin/sh\nexit 0\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	opts := Options{Env: platform.Env{"HOME": filepath.Join(t.TempDir(), "home"), "XDG_STATE_HOME": state, "PATH": testutil.HostPath()}, Cwd: repo, Argv: []string{script}, AllowWrite: true, MaxAgeDays: DefaultMaxAgeDays}
	if r := runOnce(t, repo, state, []string{script}, nil); r.code != 0 {
		t.Fatalf("first run %v", r)
	}
	files, err := filepath.Glob(filepath.Join(state, "soho", "once", "*.json"))
	if err != nil || len(files) != 1 {
		t.Fatalf("records = %v err=%v, want one", files, err)
	}
	listed := func() int {
		passes, _, err := listPasses(opts)
		if err != nil {
			t.Fatal(err)
		}
		return len(passes)
	}
	if n := listed(); n != 1 {
		t.Fatalf("listed %d before the rename, want 1", n)
	}
	if err := os.Rename(files[0], filepath.Join(filepath.Dir(files[0]), strings.Repeat("e", 64)+".json")); err != nil {
		t.Fatal(err)
	}
	if rec, _ := LookupReuse(opts); rec != nil {
		t.Fatalf("reused a misnamed record: %v", rec)
	}
	if n := listed(); n != 0 {
		t.Fatalf("listed %d misnamed records, want 0", n)
	}
}

func TestOnceListShowsReusableOnly(t *testing.T) {
	repo := initRepo(t)
	state := filepath.Join(t.TempDir(), "state")
	script := filepath.Join(t.TempDir(), "ok.sh")
	if err := os.WriteFile(script, []byte("#!/bin/sh\nexit 0\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	run := func(list, listJSON bool, argv []string) runResult {
		env := platform.Env{"HOME": filepath.Join(t.TempDir(), "home"), "XDG_STATE_HOME": state, "PATH": testutil.HostPath()}
		var out, errOut bytes.Buffer
		code := Run(Options{Env: env, Cwd: repo, Stdout: &out, Stderr: &errOut, Argv: argv, List: list, JSON: listJSON, AllowWrite: true, MaxAgeDays: DefaultMaxAgeDays})
		return runResult{code, out.String(), errOut.String()}
	}
	if r := run(false, false, []string{script}); r.code != 0 {
		t.Fatalf("first run %v", r)
	}
	if r := run(true, false, nil); r.code != 0 || !strings.Contains(r.out, script) || !strings.Contains(r.out, "soho once: passed at ") {
		t.Fatalf("list %v, want the pass in local time", r)
	}
	if r := run(true, true, nil); r.code != 0 {
		t.Fatalf("list json code=%d out=%q", r.code, r.out)
	} else {
		var obj struct {
			Schema int `json:"schema"`
			Passes []struct {
				Command string `json:"command"`
			} `json:"passes"`
			Skipped int `json:"skipped"`
		}
		if err := json.Unmarshal([]byte(strings.TrimSpace(r.out)), &obj); err != nil {
			t.Fatalf("list json: %v (%q)", err, r.out)
		}
		if obj.Schema != 3 || len(obj.Passes) != 1 || !strings.Contains(obj.Passes[0].Command, "ok.sh") {
			t.Fatalf("list json = %+v", obj)
		}
	}
	if err := os.WriteFile(filepath.Join(repo, "tracked.txt"), []byte("two\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if r := run(true, false, nil); r.code != 0 || !strings.Contains(r.out, "no recorded passes") {
		t.Fatalf("list after change %v, want no recorded passes", r)
	}
}

// TestOnceFailureRemovesEveryBase: passes recorded with two PATHs are
// both taken away by a failure with a third PATH, and by a failing
// --again (F1.1).
func TestOnceFailureRemovesEveryBase(t *testing.T) {
	repo := initRepo(t)
	state := filepath.Join(t.TempDir(), "state")
	counter := filepath.Join(t.TempDir(), "count")
	// Same argv for every call: the script exits 3 only when PATH
	// carries a /fail/ entry, so a failure with a third PATH shares
	// the base of the two passes.
	script := filepath.Join(t.TempDir(), "pathfail.sh")
	if err := os.WriteFile(script, []byte("#!/bin/sh\ncase \"$PATH\" in */fail*) exit 3;; esac\nprintf x >> "+counter+"\nexit 0\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	run := func(path string, again string) runResult {
		env := platform.Env{"HOME": filepath.Join(t.TempDir(), "home"), "XDG_STATE_HOME": state, "PATH": path}
		var out, errOut bytes.Buffer
		code := Run(Options{Env: env, Cwd: repo, Stdout: &out, Stderr: &errOut, Argv: []string{script}, Again: again, AllowWrite: true, MaxAgeDays: DefaultMaxAgeDays})
		return runResult{code, out.String(), errOut.String()}
	}
	pathA := testutil.HostPath()
	pathB := pathA + string(os.PathListSeparator) + filepath.Join(t.TempDir(), "b")
	pathC := pathA + string(os.PathListSeparator) + filepath.Join(t.TempDir(), "fail")
	if r := run(pathA, ""); r.code != 0 {
		t.Fatalf("pass A %v", r)
	}
	if r := run(pathB, ""); r.code != 0 {
		t.Fatalf("pass B %v", r)
	}
	if r := run(pathC, ""); r.code != 3 {
		t.Fatalf("failure C code=%d, want 3 (%v)", r.code, r)
	}
	if rec, doubt := LookupReuse(Options{Env: platform.Env{"HOME": filepath.Join(t.TempDir(), "home"), "XDG_STATE_HOME": state, "PATH": pathA}, Cwd: repo, Argv: []string{script}, MaxAgeDays: DefaultMaxAgeDays}); rec != nil || doubt {
		t.Fatalf("after failure: rec=%v doubt=%v, want no reuse", rec, doubt)
	}
	// --again that fails takes the pass away too.
	if r := run(pathA, ""); r.code != 0 {
		t.Fatalf("re-pass %v", r)
	}
	// A --again run with the failing PATH: still the same argv, so
	// the base is the same and the pass leaves.
	if r := run(pathC, "again"); r.code != 3 {
		t.Fatalf("--again failure code=%d, want 3 (%v)", r.code, r)
	}
	if rec, _ := LookupReuse(Options{Env: platform.Env{"HOME": filepath.Join(t.TempDir(), "home"), "XDG_STATE_HOME": state, "PATH": pathA}, Cwd: repo, Argv: []string{script}, MaxAgeDays: DefaultMaxAgeDays}); rec != nil {
		t.Fatalf("after failing --again: rec=%v, want no reuse", rec)
	}
}

// TestLookupReuseSkipsBadFiles: a cut file, a link and a record from
// the future do not stop the good record being reused (E2).
func TestLookupReuseSkipsBadFiles(t *testing.T) {
	repo := initRepo(t)
	state := filepath.Join(t.TempDir(), "state")
	script := filepath.Join(t.TempDir(), "ok.sh")
	if err := os.WriteFile(script, []byte("#!/bin/sh\nexit 0\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	env := platform.Env{"HOME": filepath.Join(t.TempDir(), "home"), "XDG_STATE_HOME": state, "PATH": testutil.HostPath()}
	var out, errOut bytes.Buffer
	if code := Run(Options{Env: env, Cwd: repo, Stdout: &out, Stderr: &errOut, Argv: []string{script}, AllowWrite: true, MaxAgeDays: DefaultMaxAgeDays}); code != 0 {
		t.Fatalf("first run code=%d err=%q", code, errOut.String())
	}
	dir := filepath.Join(state, "soho", "once")
	entries, err := os.ReadDir(dir)
	if err != nil {
		t.Fatal(err)
	}
	var good *Record
	for _, e := range entries {
		if strings.HasSuffix(e.Name(), ".json") {
			data, _ := os.ReadFile(filepath.Join(dir, e.Name()))
			var rec Record
			if json.Unmarshal(data, &rec) == nil {
				good = &rec
			}
		}
	}
	if good == nil {
		t.Fatal("no good record written")
	}
	if err := os.WriteFile(filepath.Join(dir, strings.Repeat("a", 64)+".json"), []byte(`{"schema":3,"key":"cut`), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(filepath.Join(dir, good.Key+".json"), filepath.Join(dir, strings.Repeat("b", 64)+".json")); err != nil {
		t.Fatal(err)
	}
	future := *good
	future.Key = strings.Repeat("c", 64)
	future.Started = time.Now().Add(24 * time.Hour).UTC().Format(time.RFC3339Nano)
	data, _ := json.Marshal(future)
	if err := os.WriteFile(filepath.Join(dir, future.Key+".json"), data, 0o600); err != nil {
		t.Fatal(err)
	}
	rec, doubt := LookupReuse(Options{Env: env, Cwd: repo, Argv: []string{script}, MaxAgeDays: DefaultMaxAgeDays})
	if doubt || rec == nil || rec.Key != good.Key {
		t.Fatalf("LookupReuse rec=%v doubt=%v, want the good record", rec, doubt)
	}
	var listOut bytes.Buffer
	if code := Run(Options{Env: env, Cwd: repo, Stdout: &listOut, Stderr: &errOut, List: true, AllowWrite: true, MaxAgeDays: DefaultMaxAgeDays}); code != 0 || strings.Count(listOut.String(), "soho once: passed at") != 1 {
		t.Fatalf("list code=%d out=%q, want exactly the good pass", code, listOut.String())
	}
}

// TestLookupReuseNewestWinsOtherWorktree: two good records of one
// base, the newest in another worktree (F2.1).
func TestLookupReuseNewestWinsOtherWorktree(t *testing.T) {
	repo := initRepo(t)
	state := filepath.Join(t.TempDir(), "state")
	script := filepath.Join(t.TempDir(), "ok.sh")
	if err := os.WriteFile(script, []byte("#!/bin/sh\nexit 0\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	other := filepath.Join(t.TempDir(), "other")
	git(t, repo, "worktree", "add", "-q", other, "HEAD")
	run := func(cwd, path string) {
		t.Helper()
		env := platform.Env{"HOME": filepath.Join(t.TempDir(), "home"), "XDG_STATE_HOME": state, "PATH": path}
		var out, errOut bytes.Buffer
		if code := Run(Options{Env: env, Cwd: cwd, Stdout: &out, Stderr: &errOut, Argv: []string{script}, AllowWrite: true, MaxAgeDays: DefaultMaxAgeDays}); code != 0 {
			t.Fatalf("run in %s code=%d err=%q", cwd, code, errOut.String())
		}
	}
	run(repo, testutil.HostPath())
	run(other, testutil.HostPath()+string(os.PathListSeparator)+filepath.Join(t.TempDir(), "alt"))
	otherResolved, err := filepath.EvalSymlinks(other)
	if err != nil {
		t.Fatal(err)
	}
	rec, doubt := LookupReuse(Options{Env: platform.Env{"HOME": filepath.Join(t.TempDir(), "home"), "XDG_STATE_HOME": state, "PATH": testutil.HostPath()}, Cwd: repo, Argv: []string{script}, MaxAgeDays: DefaultMaxAgeDays})
	if doubt || rec == nil || rec.Worktree != otherResolved {
		t.Fatalf("LookupReuse rec=%v doubt=%v, want the newest (other worktree %s)", rec, doubt, otherResolved)
	}
}

// TestListReadsNoProgramForOtherContents: 10,000 records of other
// contents, --list reads the bytes of no program (E4).
func TestListReadsNoProgramForOtherContents(t *testing.T) {
	repo := initRepo(t)
	state := filepath.Join(t.TempDir(), "state")
	dir := filepath.Join(state, "soho", "once")
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	// A real program, so without the cheap prefilter every record
	// would key it and read its bytes.
	script := filepath.Join(t.TempDir(), "ok.sh")
	if err := os.WriteFile(script, []byte("#!/bin/sh\nexit 0\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	now := time.Now().UTC().Format(time.RFC3339Nano)
	for i := 0; i < 10000; i++ {
		name := strings.Repeat("0", 60) + hex.EncodeToString([]byte{byte(i >> 8), byte(i)}) + ".json"
		rec := Record{Schema: Schema, Key: strings.TrimSuffix(name, ".json"), Base: "other", Tree: "other-tree", Dir: ".", Argv: []string{script}, OS: runtime.GOOS, Arch: runtime.GOARCH, Started: now, Exit: 0}
		data, _ := json.Marshal(rec)
		if err := os.WriteFile(filepath.Join(dir, name), data, 0o600); err != nil {
			t.Fatal(err)
		}
	}
	reads := 0
	old := readProgramFile
	readProgramFile = func(path string) (string, error) { reads++; return old(path) }
	defer func() { readProgramFile = old }()
	env := platform.Env{"HOME": filepath.Join(t.TempDir(), "home"), "XDG_STATE_HOME": state, "PATH": testutil.HostPath()}
	var out, errOut bytes.Buffer
	if code := Run(Options{Env: env, Cwd: repo, Stdout: &out, Stderr: &errOut, List: true, AllowWrite: true, MaxAgeDays: DefaultMaxAgeDays}); code != 0 || !strings.Contains(out.String(), "no recorded passes") {
		t.Fatalf("list code=%d out=%q", code, out.String())
	}
	if reads != 0 {
		t.Fatalf("program reads=%d, want 0", reads)
	}
}

// TestWriteRecordPrunesOldFiles: a record file older than the age
// limit leaves with the next write; a file with another name stays (E5).
func TestWriteRecordPrunesOldFiles(t *testing.T) {
	repo := initRepo(t)
	state := filepath.Join(t.TempDir(), "state")
	script := filepath.Join(t.TempDir(), "ok.sh")
	if err := os.WriteFile(script, []byte("#!/bin/sh\nexit 0\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	env := platform.Env{"HOME": filepath.Join(t.TempDir(), "home"), "XDG_STATE_HOME": state, "PATH": testutil.HostPath()}
	run := func(argv []string) {
		t.Helper()
		var out, errOut bytes.Buffer
		if code := Run(Options{Env: env, Cwd: repo, Stdout: &out, Stderr: &errOut, Argv: argv, AllowWrite: true, MaxAgeDays: DefaultMaxAgeDays}); code != 0 {
			t.Fatalf("run %v code=%d err=%q", argv, code, errOut.String())
		}
	}
	run([]string{script})
	dir := filepath.Join(state, "soho", "once")
	old := time.Now().Add(-30 * 24 * time.Hour)
	oldRec := filepath.Join(dir, strings.Repeat("d", 64)+".json")
	if err := os.WriteFile(oldRec, []byte("{}"), 0o600); err != nil {
		t.Fatal(err)
	}
	keep := filepath.Join(dir, "keep.txt")
	if err := os.WriteFile(keep, []byte("keep"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Chtimes(oldRec, old, old); err != nil {
		t.Fatal(err)
	}
	if err := os.Chtimes(keep, old, old); err != nil {
		t.Fatal(err)
	}
	run([]string{script, "second"})
	if _, err := os.Stat(oldRec); !os.IsNotExist(err) {
		t.Fatalf("old record file still present (err=%v)", err)
	}
	if _, err := os.Stat(keep); err != nil {
		t.Fatalf("keep.txt gone: %v", err)
	}
}

// slowWriter waits 3 seconds before its first Write, then keeps all
// bytes.
type slowWriter struct {
	once bool
	data []byte
}

func (w *slowWriter) Write(p []byte) (int, error) {
	if !w.once {
		w.once = true
		time.Sleep(3 * time.Second)
	}
	w.data = append(w.data, p...)
	return len(p), nil
}

// TestOnceTeeSlowReaderGetsEveryByte: a reader that waits 3 seconds
// before reading gets all 200 KB (E6).
func TestOnceTeeSlowReaderGetsEveryByte(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("POSIX script")
	}
	repo := initRepo(t)
	state := filepath.Join(t.TempDir(), "state")
	script := filepath.Join(t.TempDir(), "big.sh")
	if err := os.WriteFile(script, []byte("#!/bin/sh\nhead -c 200000 /dev/zero | tr '\\0' 'a'\nprintf 'ok  \\texample/x\\t0.01s\\n'\nexit 0\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	env := platform.Env{"HOME": filepath.Join(t.TempDir(), "home"), "XDG_STATE_HOME": state, "PATH": testutil.HostPath()}
	var errOut bytes.Buffer
	slow := &slowWriter{}
	code := Run(Options{Env: env, Cwd: repo, Stdout: slow, Stderr: &errOut, Argv: []string{script, "test", "./x/", "-run", "TestA"}, AllowWrite: true, MaxAgeDays: DefaultMaxAgeDays})
	if code != 0 {
		t.Fatalf("code=%d err=%q", code, errOut.String())
	}
	if len(slow.data) < 200000 {
		t.Fatalf("got %d bytes, want at least 200000", len(slow.data))
	}
}

// TestOnceTeeTricklingDescendant: a descendant that writes one byte
// every second for 5 seconds after the main command exits holds the
// call back only while it writes, and every byte arrives (E6).
func TestOnceTeeTricklingDescendant(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("POSIX script")
	}
	repo := initRepo(t)
	state := filepath.Join(t.TempDir(), "state")
	script := filepath.Join(t.TempDir(), "trickle.sh")
	if err := os.WriteFile(script, []byte("#!/bin/sh\n(for i in 1 2 3 4 5; do printf 'x'; sleep 1; done) &\nprintf 'ok  \\texample/x\\t0.01s\\n'\nexit 0\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	env := platform.Env{"HOME": filepath.Join(t.TempDir(), "home"), "XDG_STATE_HOME": state, "PATH": testutil.HostPath()}
	var out, errOut bytes.Buffer
	start := time.Now()
	code := Run(Options{Env: env, Cwd: repo, Stdout: &out, Stderr: &errOut, Argv: []string{script, "test", "./x/", "-run", "TestA"}, AllowWrite: true, MaxAgeDays: DefaultMaxAgeDays})
	if code != 0 {
		t.Fatalf("code=%d err=%q", code, errOut.String())
	}
	if n := strings.Count(out.String(), "x"); n < 5 {
		t.Fatalf("got %d x bytes, want 5: %q", n, out.String())
	}
	if time.Since(start) < 5*time.Second {
		t.Fatalf("returned in %v, before the descendant finished", time.Since(start))
	}
}

// pausedWriter blocks its first Write, as a full pipe with a paused
// reader does.
type pausedWriter struct {
	data  []byte
	pause time.Duration
	done  bool
}

func (w *pausedWriter) Write(p []byte) (int, error) {
	if !w.done {
		w.done = true
		time.Sleep(w.pause)
	}
	w.data = append(w.data, p...)
	return len(p), nil
}

// TestOnceTeeBlockedWriteFitsPipe: output that fits in the pipe, so
// the command ends while the write is blocked; every byte arrives
// (E8).
func TestOnceTeeBlockedWriteFitsPipe(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("POSIX script")
	}
	repo := initRepo(t)
	script := filepath.Join(t.TempDir(), "mid.sh")
	if err := os.WriteFile(script, []byte("#!/bin/sh\nhead -c 40000 /dev/zero | tr '\\0' 'a'\nprintf 'ok  \\texample/x\\t0.01s\\n'\nexit 0\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	env := platform.Env{"HOME": filepath.Join(t.TempDir(), "home"), "XDG_STATE_HOME": filepath.Join(t.TempDir(), "state"), "PATH": testutil.HostPath()}
	for _, pause := range []time.Duration{0, 3 * time.Second} {
		var errOut bytes.Buffer
		w := &pausedWriter{pause: pause}
		code := Run(Options{Env: env, Cwd: repo, Stdout: w, Stderr: &errOut, Argv: []string{script, "test", "./x/", "-run", "TestA"}, AllowWrite: true, MaxAgeDays: DefaultMaxAgeDays, Again: "probe"})
		if code != 0 || len(w.data) < 40000 {
			t.Errorf("pause=%v code=%d bytes=%d err=%q, want 0 and at least 40000", pause, code, len(w.data), errOut.String())
		}
	}
}

// TestOnceTeeBlockedWriteNoTestAtEnd: the lost part holds the
// `no tests to run` line, and the run is not recorded (E9).
func TestOnceTeeBlockedWriteNoTestAtEnd(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("POSIX script")
	}
	repo := initRepo(t)
	state := filepath.Join(t.TempDir(), "state")
	script := filepath.Join(t.TempDir(), "mid.sh")
	if err := os.WriteFile(script, []byte("#!/bin/sh\nhead -c 40000 /dev/zero | tr '\\0' 'a'\nprintf '\\nok  \\texample/x\\t0.01s [no tests to run]\\n'\nexit 0\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	env := platform.Env{"HOME": filepath.Join(t.TempDir(), "home"), "XDG_STATE_HOME": state, "PATH": testutil.HostPath()}
	w := &pausedWriter{pause: 3 * time.Second}
	var errOut bytes.Buffer
	code := Run(Options{Env: env, Cwd: repo, Stdout: w, Stderr: &errOut, Argv: []string{script, "test", "./x/", "-run", "Nothing"}, AllowWrite: true, MaxAgeDays: DefaultMaxAgeDays, Again: "probe"})
	if code != 0 || !strings.Contains(errOut.String(), "soho once: no test ran; not recorded") {
		t.Fatalf("code=%d err=%q, want the no-test line", code, errOut.String())
	}
	if rec, _ := LookupReuse(Options{Env: env, Cwd: repo, Argv: []string{script, "test", "./x/", "-run", "Nothing"}, MaxAgeDays: DefaultMaxAgeDays}); rec != nil {
		t.Fatalf("recorded a no-test run: %v", rec)
	}
}

// TestOnceTeeBlockedWriteOnStderr: the blocked write is on stderr
// and the stdout output is quiet (D1.1).
func TestOnceTeeBlockedWriteOnStderr(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("POSIX script")
	}
	repo := initRepo(t)
	script := filepath.Join(t.TempDir(), "err.sh")
	if err := os.WriteFile(script, []byte("#!/bin/sh\nhead -c 40000 /dev/zero | tr '\\0' 'e' >&2\nprintf 'ok  \\texample/x\\t0.01s\\n'\nexit 0\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	env := platform.Env{"HOME": filepath.Join(t.TempDir(), "home"), "XDG_STATE_HOME": filepath.Join(t.TempDir(), "state"), "PATH": testutil.HostPath()}
	var out bytes.Buffer
	w := &pausedWriter{pause: 3 * time.Second}
	code := Run(Options{Env: env, Cwd: repo, Stdout: &out, Stderr: w, Argv: []string{script, "test", "./x/", "-run", "TestA"}, AllowWrite: true, MaxAgeDays: DefaultMaxAgeDays, Again: "probe"})
	if code != 0 || len(w.data) < 40000 || !strings.Contains(out.String(), "ok") {
		t.Fatalf("code=%d stderr bytes=%d stdout=%q, want 0, at least 40000 and ok", code, len(w.data), out.String())
	}
}

// TestOnceTeeQuietDescendantTwoSeconds: a descendant that is quiet
// and keeps the output open holds the call back for 2 seconds and
// no more (E11).
func TestOnceTeeQuietDescendantTwoSeconds(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("POSIX script")
	}
	repo := initRepo(t)
	script := filepath.Join(t.TempDir(), "quiet.sh")
	if err := os.WriteFile(script, []byte("#!/bin/sh\n(sleep 30) &\nprintf 'ok  \\texample/x\\t0.01s\\n'\nexit 0\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	env := platform.Env{"HOME": filepath.Join(t.TempDir(), "home"), "XDG_STATE_HOME": filepath.Join(t.TempDir(), "state"), "PATH": testutil.HostPath()}
	var out, errOut bytes.Buffer
	start := time.Now()
	code := Run(Options{Env: env, Cwd: repo, Stdout: &out, Stderr: &errOut, Argv: []string{script, "test", "./x/", "-run", "TestA"}, AllowWrite: true, MaxAgeDays: DefaultMaxAgeDays, Again: "probe"})
	elapsed := time.Since(start)
	if code != 0 || elapsed < 1500*time.Millisecond || elapsed >= 4*time.Second {
		t.Fatalf("code=%d elapsed=%v, want 0 and between 1.5s and 4s", code, elapsed)
	}
}

// TestPumpTeeLongLineBetweenChunks: a line longer than the kept part that
// starts and ends in the middle of a chunk is forwarded whole, and the
// line after it is still read.
func TestPumpTeeLongLineBetweenChunks(t *testing.T) {
	for _, size := range []int{teeLineKeep - 1, teeLineKeep, teeLineKeep + 1, 9000, 3 * teeLineKeep} {
		in := "hello\n" + strings.Repeat("a", size) + "\nok  \texample/x\t0.01s [no tests to run]\n"
		var out bytes.Buffer
		det := newTeeDetector([]string{"go", "test", "./x/", "-run", "Nothing"})
		pumpTee(strings.NewReader(in), &out, det, nil)
		if out.String() != in {
			t.Fatalf("size %d: got %d bytes, want %d", size, out.Len(), len(in))
		}
		if !det.noTest() {
			t.Fatalf("size %d: the line after the long one was not read", size)
		}
	}
	// The words in the output of a test are not the line of go test.
	det := newTeeDetector([]string{"go", "test", "./x/", "-run", "TestA"})
	pumpTee(strings.NewReader("log: [no tests to run]\n"), &bytes.Buffer{}, det, nil)
	if det.noTest() {
		t.Fatal("the words outside a result line counted")
	}
}
