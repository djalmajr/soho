//go:build !windows

package queue

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/djalmajr/soho/internal/platform"
)

func buildSohoBinaryForQueueTest(t *testing.T) string {
	t.Helper()
	goBin, err := exec.LookPath("go")
	if err != nil {
		t.Skip("go is not in PATH")
	}
	_, thisFile, _, _ := runtime.Caller(0)
	repoRoot := filepath.Dir(filepath.Dir(filepath.Dir(thisFile)))
	bin := filepath.Join(t.TempDir(), "soho")
	cmd := exec.Command(goBin, "build", "-o", bin, "github.com/djalmajr/soho/cmd/soho")
	cmd.Dir = repoRoot
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("building soho: %v\n%s", err, out)
	}
	return bin
}

func gitRepoForQueueTest(t *testing.T) string {
	t.Helper()
	p := projectDir(t)
	run := func(args ...string) {
		t.Helper()
		cmd := exec.Command("git", append([]string{"-c", "user.name=test", "-c", "user.email=test@example.invalid"}, args...)...)
		cmd.Dir = p
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("git %v: %s: %v", args, out, err)
		}
	}
	run("init", "-q")
	if err := os.WriteFile(filepath.Join(p, "a.txt"), []byte("a\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	run("add", "a.txt")
	run("commit", "-q", "-m", "initial")
	return p
}

func onceConfigForQueueTest(qdir, p, bin string) RunConfig {
	env := platform.EnvFromOS()
	env["SOHO_QUEUE_POLL_MS"] = "50"
	return RunConfig{Dir: qdir, Slots: 1, Env: env, Cwd: p,
		OnceLookup:  helperOnceLookup(bin),
		OnceProgram: func() (string, error) { return bin, nil }}
}

func readWeightRuns(t *testing.T, qdir, repo, label string) []weightRun {
	t.Helper()
	data, err := os.ReadFile(filepath.Join(qdir, "weights", weightRecordName(repo, label)))
	if err != nil {
		t.Fatalf("weight record %s/%s: %v", repo, label, err)
	}
	var rec weightRecord
	if err := json.Unmarshal(data, &rec); err != nil {
		t.Fatal(err)
	}
	return rec.Runs
}

func TestOncePreLineReuse(t *testing.T) {
	qdir, _ := queueDir(t)
	p := projectDir(t)
	o := Options{Dir: qdir, Slots: 1, Env: platform.EnvFromOS()}
	holder, err := EnqueueWith(o, PriorityNormal, "pre-holder", "proj", EnqueueSpec{})
	if err != nil {
		t.Fatal(err)
	}
	hold, err := Acquire(context.Background(), o, holder, 10*time.Millisecond, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = hold.Release() }()
	lookup := func(_ []string, _ string, _ platform.Env, stdout, _ io.Writer) bool {
		_, _ = io.WriteString(stdout, "soho once: already passed on this content at 15:04 (1m0s, worktree proj); not run. Number of tests not known. Run again with --again <reason>.\n")
		return true
	}
	env := platform.EnvFromOS()
	env["SOHO_QUEUE_POLL_MS"] = "50"
	cfg := RunConfig{Dir: qdir, Slots: 1, Env: env, Cwd: p, OnceLookup: lookup}
	var out, errBuf bytes.Buffer
	done := make(chan int, 1)
	go func() { done <- Run([]string{"run", "--once", "--label", "pre-lbl", "--", "true"}, cfg, &out, &errBuf) }()
	select {
	case code := <-done:
		if code != 0 || !strings.Contains(out.String(), "already passed on this content") {
			t.Fatalf("pre-line code=%d out=%q err=%q, want 0 with the once line", code, out.String(), errBuf.String())
		}
	case <-time.After(5 * time.Second):
		t.Fatal("pre-line pass waited for the slot: it was not answered before the line")
	}
	if entries, _ := os.ReadDir(waitingDir(qdir)); len(entries) != 0 {
		t.Fatalf("waiting dir=%v, want no ticket for a pre-line pass", entries)
	}
}

func TestOnceAtTurnReuse(t *testing.T) {
	qdir, _ := queueDir(t)
	p := projectDir(t)
	o := Options{Dir: qdir, Slots: 1, Env: platform.EnvFromOS()}
	holder, err := EnqueueWith(o, PriorityNormal, "once-holder", "proj", EnqueueSpec{})
	if err != nil {
		t.Fatal(err)
	}
	hold, err := Acquire(context.Background(), o, holder, 10*time.Millisecond, nil)
	if err != nil {
		t.Fatal(err)
	}
	var calls atomic.Int32
	lookup := func(_ []string, _ string, _ platform.Env, stdout, _ io.Writer) bool {
		if calls.Add(1) < 2 {
			return false
		}
		_, _ = io.WriteString(stdout, "soho once: already passed on this content at 15:04 (1m0s, worktree proj); not run. Number of tests not known. Run again with --again <reason>.\n")
		return true
	}
	env := platform.EnvFromOS()
	env["SOHO_QUEUE_POLL_MS"] = "50"
	cfg := RunConfig{Dir: qdir, Slots: 1, Env: env, Cwd: p, OnceLookup: lookup}
	var out, errBuf bytes.Buffer
	done := make(chan int, 1)
	go func() {
		done <- Run([]string{"run", "--once", "--label", "turn-lbl", "--", "true"}, cfg, &out, &errBuf)
	}()
	deadline := time.Now().Add(5 * time.Second)
	for calls.Load() < 1 && time.Now().Before(deadline) {
		time.Sleep(10 * time.Millisecond)
	}
	time.Sleep(100 * time.Millisecond)
	_ = hold.Release()
	select {
	case code := <-done:
		if code != 0 || calls.Load() != 2 {
			t.Fatalf("at-turn code=%d lookups=%d out=%q, want 0 and 2 look-ups", code, calls.Load(), out.String())
		}
	case <-time.After(5 * time.Second):
		t.Fatal("at-turn waiter did not finish after slot release")
	}
}

func TestOnceRealProgramMeasuredAndReused(t *testing.T) {
	bin := buildSohoBinaryForQueueTest(t)
	qdir, _ := queueDir(t)
	p := gitRepoForQueueTest(t)
	marker := filepath.Join(t.TempDir(), "runs.txt")
	cfg := onceConfigForQueueTest(qdir, p, bin)
	var out, errBuf bytes.Buffer
	code := Run([]string{"run", "--once", "--label", "once-real", "--", "sh", "-c", "echo run >> " + marker}, cfg, &out, &errBuf)
	if code != 0 {
		t.Fatalf("first --once code=%d err=%q", code, errBuf.String())
	}
	if !strings.Contains(errBuf.String(), "running once-real") {
		t.Fatalf("first stderr=%q, want the running line", errBuf.String())
	}
	if data, _ := os.ReadFile(marker); string(data) != "run\n" {
		t.Fatalf("marker=%q, want one run", data)
	}
	runs := readWeightRuns(t, qdir, resolveRepoPath(p), "once-real")
	if len(runs) != 1 || runs[0].Exit != 0 {
		t.Fatalf("weight runs=%+v, want one measured passing run", runs)
	}
	out.Reset()
	errBuf.Reset()
	code = Run([]string{"run", "--once", "--label", "once-real", "--", "sh", "-c", "echo run >> " + marker}, cfg, &out, &errBuf)
	if code != 0 {
		t.Fatalf("second --once code=%d err=%q", code, errBuf.String())
	}
	if data, _ := os.ReadFile(marker); string(data) != "run\n" {
		t.Fatalf("marker after second=%q, want still one run", data)
	}
	if runs := readWeightRuns(t, qdir, resolveRepoPath(p), "once-real"); len(runs) != 1 {
		t.Fatalf("weight runs after reuse=%+v, want still one", runs)
	}
	// A command that cannot start is no run; one that fails is.
	if code := Run([]string{"run", "--once", "--label", "once-missing", "--", "soho-no-such-program-xyz"}, cfg, &out, &errBuf); code != 125 {
		t.Fatalf("missing command code=%d err=%q, want 125", code, errBuf.String())
	}
	if _, err := os.Stat(filepath.Join(qdir, "weights", weightRecordName(resolveRepoPath(p), "once-missing"))); !os.IsNotExist(err) {
		t.Fatalf("a command that did not start has a record (err=%v)", err)
	}
	if code := Run([]string{"run", "--once", "--label", "once-fails", "--", "sh", "-c", "exit 3"}, cfg, &out, &errBuf); code != 3 {
		t.Fatalf("failing command code=%d err=%q, want 3", code, errBuf.String())
	}
	if runs := readWeightRuns(t, qdir, resolveRepoPath(p), "once-fails"); len(runs) != 1 || runs[0].Exit != 3 {
		t.Fatalf("weight runs of a failure=%+v, want it measured", runs)
	}
}

func TestOnceProgramUnknown(t *testing.T) {
	qdir, _ := queueDir(t)
	p := projectDir(t)
	env := platform.EnvFromOS()
	env["SOHO_QUEUE_POLL_MS"] = "50"
	cfg := RunConfig{Dir: qdir, Slots: 1, Env: env, Cwd: p,
		OnceProgram: func() (string, error) { return "", errUnknownProgram }}
	var out, errBuf bytes.Buffer
	if code := Run([]string{"run", "--once", "--label", "unknown-lbl", "--", "true"}, cfg, &out, &errBuf); code != 125 {
		t.Fatalf("unknown program code=%d err=%q, want 125", code, errBuf.String())
	}
	if !strings.Contains(errBuf.String(), "soho program path is not known") {
		t.Fatalf("stderr=%q, want the one unknown-program line", errBuf.String())
	}
}

var errUnknownProgram = errors.New("no program")

func TestOnceConcurrentRealPrograms(t *testing.T) {
	bin := buildSohoBinaryForQueueTest(t)
	qdir, _ := queueDir(t)
	p := gitRepoForQueueTest(t)
	marker := filepath.Join(t.TempDir(), "runs.txt")
	cfg := onceConfigForQueueTest(qdir, p, bin)
	done := make(chan int, 2)
	for i := 0; i < 2; i++ {
		go func() {
			var out, errBuf bytes.Buffer
			done <- Run([]string{"run", "--once", "--label", "conc-real", "--", "sh", "-c", "echo run >> " + marker}, cfg, &out, &errBuf)
		}()
	}
	for i := 0; i < 2; i++ {
		select {
		case code := <-done:
			if code != 0 {
				t.Fatalf("concurrent code=%d, want 0", code)
			}
		case <-time.After(10 * time.Second):
			t.Fatal("concurrent --once run did not finish")
		}
	}
	if data, _ := os.ReadFile(marker); string(data) != "run\n" {
		t.Fatalf("marker=%q, want exactly one run", data)
	}
}

func TestOnceStopAndSignalRealProgram(t *testing.T) {
	bin := buildSohoBinaryForQueueTest(t)
	qdir, _ := queueDir(t)
	p := projectDir(t)
	extra := []string{"TEST_SOHO_BIN=" + bin}
	// --stop ends the wrapped `soho once` child past --max-hold.
	proc := startQueueRunEnv(t, p, qdir, 1, extra, nil,
		append([]string{"run", "--once", "--label", "once-stop", "--max-hold", "1s", "--stop"}, append([]string{"--"}, payloadArgv("sleep", filepath.Join(p, "stop.pid"))...)...)...)
	if code := proc.waitCode(t); code != 124 {
		t.Fatalf("--once --stop code=%d stderr=%q, want 124", code, proc.stderr())
	}
	// SIGTERM to the waiting/running queue process forwards to the
	// wrapped child group and ends 143.
	pidFile := filepath.Join(p, "sig.pid")
	proc = startQueueRunEnv(t, p, qdir, 1, extra, nil,
		append([]string{"run", "--once", "--label", "once-sig"}, append([]string{"--"}, payloadArgv("sleep", pidFile)...)...)...)
	waitFile(t, pidFile)
	proc.signal(t, 15)
	if code := proc.waitCode(t); code != 143 {
		t.Fatalf("--once SIGTERM code=%d stderr=%q, want 143", code, proc.stderr())
	}
}
