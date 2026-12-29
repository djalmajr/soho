//go:build !windows

package queue

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"os/signal"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"sync/atomic"
	"syscall"
	"testing"
	"time"

	"github.com/djalmajr/soho/internal/platform"
	"github.com/djalmajr/soho/internal/testutil/fakecli"
	"github.com/djalmajr/soho/internal/testutil/testenv"
)

const helperFlag = "--queue-helper="

func TestMain(m *testing.M) {
	if len(os.Args) > 1 && strings.HasPrefix(os.Args[1], helperFlag) {
		os.Exit(helperMain(strings.TrimPrefix(os.Args[1], helperFlag), os.Args[2:]))
	}
	defaultNice = 0
	// Under the race detector a program sleeps for 1 second as it exits: the
	// helpers do not, so a command here ends when its work ends.
	if err := os.Setenv("GORACE", fakecli.RaceOptions([]string{"GORACE=" + testenv.HostRaceOptions()})); err != nil {
		panic(err)
	}
	os.Exit(m.Run())
}

func helperOptions(dir string) Options {
	return Options{Dir: dir, Slots: 1, Env: platform.EnvFromOS()}
}

func helperAcquire(dir, label, project string) (*Hold, error) {
	t, err := Enqueue(helperOptions(dir), PriorityNormal, label, project)
	if err != nil {
		return nil, err
	}
	ctx, cancel := context.WithTimeout(context.Background(), 8*time.Second)
	defer cancel()
	return Acquire(ctx, helperOptions(dir), t, 10*time.Millisecond, nil)
}

func writeMarker(path, content string) error {
	return os.WriteFile(path, []byte(content), 0o600)
}

// helperOnceLookup is the --once look-up for helper queue runs:
// a real `bin once --check`, silent on a miss.
func helperOnceLookup(bin string) func([]string, string, platform.Env, io.Writer, io.Writer) bool {
	return func(argv []string, cwd string, env platform.Env, stdout, _ io.Writer) bool {
		cmd := exec.Command(bin, append([]string{"once", "--check", "--"}, argv...)...)
		cmd.Dir = cwd
		cmd.Env = env.List()
		var out bytes.Buffer
		cmd.Stdout = &out
		if err := cmd.Run(); err != nil {
			return false
		}
		_, _ = stdout.Write(out.Bytes())
		return true
	}
}

func signalNotifyForHelper(ch chan os.Signal) {
	signal.Notify(ch, syscall.SIGTERM, syscall.SIGINT, syscall.SIGHUP)
}

func helperMain(mode string, args []string) int {
	switch mode {
	case "acquire-hold":
		// dir label project startFile endFile holdMs
		hold, err := helperAcquire(args[0], args[1], args[2])
		if err != nil {
			return 3
		}
		defer hold.Release()
		if err := writeMarker(args[3], strconv.FormatInt(time.Now().UnixNano(), 10)); err != nil {
			return 4
		}
		ms, _ := strconv.Atoi(args[5])
		time.Sleep(time.Duration(ms) * time.Millisecond)
		if err := writeMarker(args[4], strconv.FormatInt(time.Now().UnixNano(), 10)); err != nil {
			return 5
		}
		return 0
	case "acquire-block":
		// dir label project readyFile
		hold, err := helperAcquire(args[0], args[1], args[2])
		if err != nil {
			return 3
		}
		defer hold.Release()
		if err := writeMarker(args[3], strconv.Itoa(os.Getpid())); err != nil {
			return 4
		}
		time.Sleep(60 * time.Second)
		return 0
	case "acquire-grandchild":
		// dir label project readyFile gcPidFile
		hold, err := helperAcquire(args[0], args[1], args[2])
		if err != nil {
			return 3
		}
		defer hold.Release()
		gc := exec.Command(os.Args[0], helperFlag+"grandchild", args[4])
		gc.ExtraFiles = []*os.File{hold.File}
		gc.Env = os.Environ()
		if err := gc.Start(); err != nil {
			return 4
		}
		defer func() { _ = gc.Process.Kill() }()
		// Wait until the grandchild published its pid, then signal ready.
		deadline := time.Now().Add(5 * time.Second)
		for {
			if _, err := os.Stat(args[4]); err == nil {
				break
			}
			if time.Now().After(deadline) {
				return 5
			}
			time.Sleep(10 * time.Millisecond)
		}
		if err := writeMarker(args[3], strconv.Itoa(os.Getpid())); err != nil {
			return 6
		}
		time.Sleep(60 * time.Second)
		return 0
	case "grandchild":
		// pidFile; inherits the slot descriptor as fd 3 via ExtraFiles.
		if err := writeMarker(args[0], strconv.Itoa(os.Getpid())); err != nil {
			return 1
		}
		time.Sleep(60 * time.Second)
		return 0
	case "enqueue-exit":
		// dir label project readyFile
		if _, err := Enqueue(helperOptions(args[0]), PriorityNormal, args[1], args[2]); err != nil {
			return 3
		}
		if err := writeMarker(args[3], strconv.Itoa(os.Getpid())); err != nil {
			return 4
		}
		return 0
	case "sleep":
		if err := writeMarker(args[0], strconv.Itoa(os.Getpid())); err != nil {
			return 1
		}
		time.Sleep(60 * time.Second)
		return 0
	case "exit":
		code, _ := strconv.Atoi(args[0])
		return code
	case "mem-holder":
		// pidFile: hold 200 MiB resident, publish in <pidFile>.rss how
		// much this process takes with them, then the pid, and sleep.
		blob := make([]byte, 200<<20)
		for i := range blob {
			blob[i] = byte(i)
		}
		var ru syscall.Rusage
		if err := syscall.Getrusage(syscall.RUSAGE_SELF, &ru); err != nil {
			return 1
		}
		used := int64(ru.Maxrss)
		if runtime.GOOS != "darwin" {
			used *= 1024
		}
		if err := writeMarker(args[0]+".rss", strconv.FormatInt(used, 10)); err != nil {
			return 1
		}
		if err := writeMarker(args[0], strconv.Itoa(os.Getpid())); err != nil {
			return 1
		}
		time.Sleep(6 * time.Second)
		return 0
	case "mem-parent":
		// pidFile: run a mem-holder grandchild, then sleep past the
		// first sampler readings, then end it.
		gc := exec.Command(os.Args[0], helperFlag+"mem-holder", args[0])
		gc.Env = os.Environ()
		if err := gc.Start(); err != nil {
			return 4
		}
		deadline := time.Now().Add(5 * time.Second)
		for {
			if _, err := os.Stat(args[0]); err == nil {
				break
			}
			if time.Now().After(deadline) {
				return 5
			}
			time.Sleep(10 * time.Millisecond)
		}
		time.Sleep(5500 * time.Millisecond)
		_ = gc.Process.Kill()
		_, _ = gc.Process.Wait()
		return 0
	case "term-trap":
		// pidFile termFile: publish the pid, then record the first
		// TERM and exit.
		ch := make(chan os.Signal, 1)
		signal.Notify(ch, syscall.SIGTERM)
		if err := writeMarker(args[0], strconv.Itoa(os.Getpid())); err != nil {
			return 1
		}
		<-ch
		_ = writeMarker(args[1], "term")
		return 0
	case "term-trap-parent":
		// pidFile termFile: run a term-trap grandchild, then exit
		// at once, leaving the grandchild in the group.
		gc := exec.Command(os.Args[0], helperFlag+"term-trap", args[0], args[1])
		gc.Env = os.Environ()
		if err := gc.Start(); err != nil {
			return 4
		}
		deadline := time.Now().Add(5 * time.Second)
		for {
			if _, err := os.Stat(args[0]); err == nil {
				break
			}
			if time.Now().After(deadline) {
				return 5
			}
			time.Sleep(10 * time.Millisecond)
		}
		return 0
	case "cpu-busy":
		// cpuFile: keep two shell loop children busy for 2 seconds,
		// then write the processor time, in milliseconds, that the
		// system gave to both.
		children := make([]*exec.Cmd, 0, 2)
		for i := 0; i < 2; i++ {
			c := exec.Command("/bin/sh", "-c", "while :; do :; done")
			if err := c.Start(); err != nil {
				return 4
			}
			children = append(children, c)
		}
		time.Sleep(2 * time.Second)
		var used time.Duration
		for _, c := range children {
			_ = c.Process.Kill()
			state, err := c.Process.Wait()
			if err != nil {
				return 5
			}
			used += state.UserTime() + state.SystemTime()
		}
		if err := writeMarker(args[0], strconv.FormatInt(used.Milliseconds(), 10)); err != nil {
			return 1
		}
		return 0
	case "record-sleep":
		// startFile endFile ms
		if err := writeMarker(args[0], strconv.FormatInt(time.Now().UnixNano(), 10)); err != nil {
			return 1
		}
		ms, _ := strconv.Atoi(args[2])
		time.Sleep(time.Duration(ms) * time.Millisecond)
		if err := writeMarker(args[1], strconv.FormatInt(time.Now().UnixNano(), 10)); err != nil {
			return 1
		}
		return 0
	case "signal-exit":
		// readyFile signalFile exitCode: record the first TERM/INT/HUP
		// received, then exit with exitCode.
		ch := make(chan os.Signal, 1)
		signalNotifyForHelper(ch)
		if err := writeMarker(args[0], strconv.Itoa(os.Getpid())); err != nil {
			return 1
		}
		sig := <-ch
		_ = writeMarker(args[1], sig.String())
		code, _ := strconv.Atoi(args[2])
		return code
	case "nested-outer":
		// dir slots: run a nested `queue run` of an exit-5 helper and
		// return its code. The ambient SOHO_QUEUE_HELD=1 must make the
		// inner Run go direct instead of queueing against the outer.
		slots, _ := strconv.Atoi(args[1])
		code := Run([]string{"run", "--label", "inner", "--", os.Args[0], helperFlag + "exit", "5"},
			RunConfig{Dir: args[0], Slots: slots, Env: platform.EnvFromOS()}, os.Stdout, os.Stderr)
		return code
	case "nested-memory-max":
		// dir slots: a nested `queue run` with --memory-max of an
		// exit-5 helper. The inner Run must run directly with no
		// scope and no probe, printing the inside-another-job line.
		slots, _ := strconv.Atoi(args[1])
		code := Run([]string{"run", "--memory-max", "64M", "--label", "inner", "--", os.Args[0], helperFlag + "exit", "5"},
			RunConfig{Dir: args[0], Slots: slots, Env: platform.EnvFromOS()}, os.Stdout, os.Stderr)
		return code
	case "queue-run":
		// args are Run's args (starting at "run"); the queue comes from
		// TEST_QUEUE_DIR / TEST_QUEUE_SLOTS in the environment. When
		// TEST_SOHO_BIN is set, --once look-ups and runs go through
		// that real binary.
		slots := 1
		if v := os.Getenv("TEST_QUEUE_SLOTS"); v != "" {
			slots, _ = strconv.Atoi(v)
		}
		cfg := RunConfig{Dir: os.Getenv("TEST_QUEUE_DIR"), Slots: slots,
			Env: platform.EnvFromOS()}
		if bin := os.Getenv("TEST_SOHO_BIN"); bin != "" {
			cfg.OnceProgram = func() (string, error) { return bin, nil }
			cfg.OnceLookup = helperOnceLookup(bin)
		}
		return Run(args, cfg, os.Stdout, os.Stderr)
	case "nested-once":
		// args: slots, marker. Runs as a payload of an outer queue
		// run (fd 3 held), so the inner --once goes directly.
		slots, _ := strconv.Atoi(args[0])
		bin := os.Getenv("TEST_SOHO_BIN")
		cfg := RunConfig{Dir: os.Getenv("TEST_QUEUE_DIR"), Slots: slots,
			Env: platform.EnvFromOS()}
		if bin != "" {
			cfg.OnceProgram = func() (string, error) { return bin, nil }
		}
		return Run([]string{"run", "--once", "--label", "nested-once", "--", "sh", "-c", "echo run >> " + args[1]}, cfg, os.Stdout, os.Stderr)
	}
	return 2
}

// --- process helpers (test-owned processes only) ---

type helperProc struct {
	cmd    *exec.Cmd
	done   chan error
	exited int32
}

func startHelper(t *testing.T, workdir, mode string, args ...string) *helperProc {
	t.Helper()
	argv := append([]string{helperFlag + mode}, args...)
	cmd := exec.Command(os.Args[0], argv...)
	cmd.Dir = workdir
	env := testenv.CleanEnv(t)
	env = append(env, "GOMAXPROCS=1", "GOMEMLIMIT=64MiB")
	cmd.Env = env
	if err := cmd.Start(); err != nil {
		t.Fatalf("start helper %s: %v", mode, err)
	}
	hp := &helperProc{cmd: cmd, done: make(chan error, 1)}
	go func() {
		err := cmd.Wait()
		atomic.StoreInt32(&hp.exited, 1)
		hp.done <- err
	}()
	t.Cleanup(func() {
		if atomic.LoadInt32(&hp.exited) != 0 {
			return
		}
		_ = cmd.Process.Kill()
		<-hp.done
	})
	return hp
}

func (hp *helperProc) pid() int { return hp.cmd.Process.Pid }

func (hp *helperProc) wait(t *testing.T) error {
	t.Helper()
	select {
	case err := <-hp.done:
		return err
	case <-time.After(8 * time.Second):
		t.Fatal("helper did not finish within 8s")
		return nil
	}
}

func (hp *helperProc) kill(t *testing.T) {
	t.Helper()
	if err := hp.cmd.Process.Signal(syscall.SIGKILL); err != nil {
		t.Fatalf("SIGKILL helper: %v", err)
	}
	_ = hp.wait(t)
}

func waitFile(t *testing.T, path string) string {
	t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for {
		data, err := os.ReadFile(path)
		if err == nil && len(data) > 0 {
			return strings.TrimSpace(string(data))
		}
		if time.Now().After(deadline) {
			t.Fatalf("timed out waiting for %s", path)
		}
		time.Sleep(10 * time.Millisecond)
	}
}

func queueDir(t *testing.T) (string, Options) {
	t.Helper()
	dir := filepath.Join(t.TempDir(), "queue")
	o := Options{Dir: dir, Slots: 1, Env: platform.EnvFromOS()}
	if err := EnsureDir(dir); err != nil {
		t.Fatal(err)
	}
	return dir, o
}

func projectDir(t *testing.T) string {
	t.Helper()
	dir := t.TempDir()
	if err := os.Mkdir(filepath.Join(dir, "proj"), 0o700); err != nil {
		t.Fatal(err)
	}
	return filepath.Join(dir, "proj")
}

func readMarkerInt(t *testing.T, path string) int64 {
	t.Helper()
	n, err := strconv.ParseInt(waitFile(t, path), 10, 64)
	if err != nil {
		t.Fatalf("%s: %v", path, err)
	}
	return n
}

// --- E1/E2/E3: pure functions and dir discipline ---

func TestParsePriorityAndOrder(t *testing.T) {
	for s, want := range map[string]Priority{"release": PriorityRelease, "e2e": PriorityE2E, "normal": PriorityNormal} {
		got, err := ParsePriority(s)
		if err != nil || got != want || got.String() != s {
			t.Fatalf("ParsePriority(%q) = %v, %v; String=%q", s, got, err, got.String())
		}
	}
	for _, s := range []string{"", "high", "Release", "RELEASE", "normal "} {
		_, err := ParsePriority(s)
		if err == nil || !strings.Contains(err.Error(), "release") || !strings.Contains(err.Error(), "e2e") || !strings.Contains(err.Error(), "normal") {
			t.Fatalf("ParsePriority(%q) error = %v, want naming all three", s, err)
		}
	}

	base := time.Unix(1_700_000_000, 0).UTC()
	now := base.Add(3 * time.Hour)
	aging := time.Hour
	tickets := []Ticket{
		{Name: "n-recent", Priority: PriorityNormal, Arrival: now.Add(-time.Minute), PID: 30},
		{Name: "e2e-fresh", Priority: PriorityE2E, Arrival: now.Add(-10 * time.Minute), PID: 20},
		{Name: "n-old", Priority: PriorityNormal, Arrival: now.Add(-2 * time.Hour), PID: 10},
		{Name: "release-late", Priority: PriorityRelease, Arrival: now.Add(-time.Second), PID: 40},
		{Name: "n-boundary", Priority: PriorityNormal, Arrival: now.Add(-aging), PID: 50},
	}
	orig := append([]Ticket(nil), tickets...)
	got := Order(tickets, now, aging, 0)
	want := []string{"release-late", "n-old", "e2e-fresh", "n-boundary", "n-recent"}
	// n-old aged into e2e and wins by its own earlier arrival; n-boundary
	// (age == aging, not >) stays normal, ahead of n-recent by arrival.
	names := make([]string, len(got))
	for i, tk := range got {
		names[i] = tk.Name
	}
	if strings.Join(names, ",") != strings.Join(want, ",") {
		t.Fatalf("Order with aging = %v, want %v", names, want)
	}
	for i := range tickets {
		if tickets[i].Name != orig[i].Name {
			t.Fatal("Order mutated its input")
		}
	}

	got = Order(tickets, now, 0, 0)
	want = []string{"release-late", "e2e-fresh", "n-old", "n-boundary", "n-recent"}
	names = names[:0]
	for _, tk := range got {
		names = append(names, tk.Name)
	}
	if strings.Join(names, ",") != strings.Join(want, ",") {
		t.Fatalf("Order aging<=0 = %v, want %v", names, want)
	}

	// Tie-breaks: same effective priority and arrival sort by PID then Name.
	tie := []Ticket{
		{Name: "b", Priority: PriorityNormal, Arrival: base, PID: 2},
		{Name: "a", Priority: PriorityNormal, Arrival: base, PID: 2},
		{Name: "c", Priority: PriorityNormal, Arrival: base, PID: 1},
	}
	got = Order(tie, now, 0, 0)
	if got[0].Name != "c" || got[1].Name != "a" || got[2].Name != "b" {
		t.Fatalf("tie-break = %+v", got)
	}
}

func TestDefaultDir(t *testing.T) {
	abs := t.TempDir()
	if got, err := DefaultDir(platform.Env{"XDG_STATE_HOME": abs}); err != nil || got != filepath.Join(abs, "soho", "queue") {
		t.Fatalf("absolute XDG = %q, %v", got, err)
	}
	home := filepath.Join(abs, "home")
	got, err := DefaultDir(platform.Env{"XDG_STATE_HOME": "relative/state", "HOME": home})
	if err != nil || got != filepath.Join(home, ".local", "state", "soho", "queue") {
		t.Fatalf("relative XDG fallback = %q, %v", got, err)
	}
	if _, err := DefaultDir(platform.Env{}); err == nil {
		t.Fatal("neither set: want error")
	}
	if _, err := DefaultDir(platform.Env{"XDG_STATE_HOME": "rel", "HOME": "relhome"}); err == nil {
		t.Fatal("relative XDG and HOME: want error")
	}
}

func TestEnsureDir(t *testing.T) {
	root := t.TempDir()
	dir := filepath.Join(root, "queue")
	for _, level := range []string{dir, filepath.Join(dir, "waiting"), filepath.Join(dir, "slots")} {
		if err := os.MkdirAll(level, 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.Chmod(level, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	if err := EnsureDir(dir); err != nil {
		t.Fatal(err)
	}
	for _, level := range []string{dir, filepath.Join(dir, "waiting"), filepath.Join(dir, "slots")} {
		info, err := os.Stat(level)
		if err != nil {
			t.Fatal(err)
		}
		if info.Mode().Perm() != 0o700 {
			t.Fatalf("%s mode = %o, want 700", level, info.Mode().Perm())
		}
	}

	// Symlinked dir refused, naming the path.
	target := filepath.Join(root, "target")
	if err := os.Mkdir(target, 0o700); err != nil {
		t.Fatal(err)
	}
	link := filepath.Join(root, "linkqueue")
	if err := os.Symlink(target, link); err != nil {
		t.Fatal(err)
	}
	if err := EnsureDir(link); err == nil || !strings.Contains(err.Error(), link) {
		t.Fatalf("symlinked dir error = %v, want naming %s", err, link)
	}

	// Symlinked waiting refused.
	dir2 := filepath.Join(root, "q2")
	if err := os.Mkdir(dir2, 0o700); err != nil {
		t.Fatal(err)
	}
	wlink := filepath.Join(dir2, "waiting")
	if err := os.Symlink(target, wlink); err != nil {
		t.Fatal(err)
	}
	if err := EnsureDir(dir2); err == nil || !strings.Contains(err.Error(), wlink) {
		t.Fatalf("symlinked waiting error = %v, want naming %s", err, wlink)
	}
}

// --- E4/E5/E6: real processes ---

func TestExclusionAcrossProjects(t *testing.T) {
	qdir, _ := queueDir(t)
	p1, p2 := projectDir(t), projectDir(t)
	s1, e1 := filepath.Join(p1, "start"), filepath.Join(p1, "end")
	s2, e2 := filepath.Join(p2, "start"), filepath.Join(p2, "end")
	h1 := startHelper(t, p1, "acquire-hold", qdir, "job-one", "proj-one", s1, e1, "300")
	h2 := startHelper(t, p2, "acquire-hold", qdir, "job-two", "proj-two", s2, e2, "300")
	_ = h1.pid()
	_ = h2.pid()
	if err := h1.wait(t); err != nil {
		t.Fatalf("helper1: %v", err)
	}
	if err := h2.wait(t); err != nil {
		t.Fatalf("helper2: %v", err)
	}
	start1, end1 := readMarkerInt(t, s1), readMarkerInt(t, e1)
	start2, end2 := readMarkerInt(t, s2), readMarkerInt(t, e2)
	if !(end1 <= start2 || end2 <= start1) {
		t.Fatalf("intervals overlap: [%d,%d] [%d,%d]", start1, end1, start2, end2)
	}
}

func TestHolderKilled(t *testing.T) {
	qdir, o := queueDir(t)
	p := projectDir(t)
	ready := filepath.Join(p, "ready")
	h := startHelper(t, p, "acquire-block", qdir, "holder", "proj", ready)
	_ = waitFile(t, ready)

	ticket, err := Enqueue(o, PriorityNormal, "waiter", "proj")
	if err != nil {
		t.Fatal(err)
	}
	type result struct {
		hold *Hold
		err  error
	}
	ch := make(chan result, 1)
	go func() {
		ctx, cancel := context.WithTimeout(context.Background(), 8*time.Second)
		defer cancel()
		hold, err := Acquire(ctx, o, ticket, 20*time.Millisecond, nil)
		ch <- result{hold, err}
	}()
	h.kill(t) // SIGKILL: kernel drops the flock; no cleanup runs in helper.
	select {
	case r := <-ch:
		if r.err != nil {
			t.Fatalf("Acquire after holder killed: %v", r.err)
		}
		if err := r.hold.Release(); err != nil {
			t.Fatalf("release: %v", err)
		}
	case <-time.After(8 * time.Second):
		t.Fatal("timed out waiting for slot after holder SIGKILL")
	}
}

func TestInheritedDescriptor(t *testing.T) {
	qdir, o := queueDir(t)
	p := projectDir(t)
	ready := filepath.Join(p, "ready")
	gcPidFile := filepath.Join(p, "gc.pid")
	h := startHelper(t, p, "acquire-grandchild", qdir, "holder", "proj", ready, gcPidFile)
	_ = waitFile(t, ready)
	gcPid, err := strconv.Atoi(waitFile(t, gcPidFile))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = syscall.Kill(gcPid, syscall.SIGKILL) })

	h.kill(t) // helper SIGKILLed; grandchild still holds the inherited fd.

	ticket, err := Enqueue(o, PriorityNormal, "waiter", "proj")
	if err != nil {
		t.Fatal(err)
	}
	hold, ok, err := TryAcquire(o, ticket)
	if err != nil || ok || hold != nil {
		t.Fatalf("TryAcquire while grandchild lives = %v %v %v, want busy", hold, ok, err)
	}
	snap, err := Read(o)
	if err != nil {
		t.Fatal(err)
	}
	if len(snap.Holders) != 1 || !snap.Holders[0].Held {
		t.Fatalf("Read holders = %+v, want slot 0 Held", snap.Holders)
	}

	if err := syscall.Kill(gcPid, syscall.SIGKILL); err != nil {
		t.Fatalf("kill grandchild: %v", err)
	}
	deadline := time.Now().Add(5 * time.Second)
	for {
		hold, ok, err = TryAcquire(o, ticket)
		if err != nil {
			t.Fatal(err)
		}
		if ok {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("slot not acquired within 5s after grandchild died")
		}
		time.Sleep(20 * time.Millisecond)
	}
	if err := hold.Release(); err != nil {
		t.Fatal(err)
	}
}

// --- E7/E12: in-process ordering and release ---

func TestAcquisitionOrder(t *testing.T) {
	_, o := queueDir(t)
	holder, err := Enqueue(o, PriorityNormal, "holder", "proj")
	if err != nil {
		t.Fatal(err)
	}
	hold, ok, err := TryAcquire(o, holder)
	if err != nil || !ok {
		t.Fatalf("initial TryAcquire = %v %v", ok, err)
	}

	mk := func(p Priority, label string) *Ticket {
		tk, err := Enqueue(o, p, label, "proj")
		if err != nil {
			t.Fatal(err)
		}
		time.Sleep(2 * time.Millisecond)
		return tk
	}
	a := mk(PriorityNormal, "A")
	b := mk(PriorityRelease, "B")
	c := mk(PriorityE2E, "C")

	if err := hold.Release(); err != nil {
		t.Fatal(err)
	}
	if _, ok, err := TryAcquire(o, a); err != nil || ok {
		t.Fatalf("TryAcquire A first = ok=%v err=%v, want not-ok (rank 2)", ok, err)
	}
	holdB, ok, err := TryAcquire(o, b)
	if err != nil || !ok {
		t.Fatalf("TryAcquire B = ok=%v err=%v, want hold", ok, err)
	}
	if err := holdB.Release(); err != nil {
		t.Fatal(err)
	}
	holdC, ok, err := TryAcquire(o, c)
	if err != nil || !ok {
		t.Fatalf("TryAcquire C = ok=%v err=%v, want hold", ok, err)
	}
	if err := holdC.Release(); err != nil {
		t.Fatal(err)
	}
	holdA, ok, err := TryAcquire(o, a)
	if err != nil || !ok {
		t.Fatalf("TryAcquire A last = ok=%v err=%v, want hold", ok, err)
	}
	if err := holdA.Release(); err != nil {
		t.Fatal(err)
	}
}

func TestReleaseNeverUnlinksLockFile(t *testing.T) {
	qdir, o := queueDir(t)
	t1, err := Enqueue(o, PriorityNormal, "first", "proj")
	if err != nil {
		t.Fatal(err)
	}
	hold1, ok, err := TryAcquire(o, t1)
	if err != nil || !ok {
		t.Fatalf("TryAcquire first = %v %v", ok, err)
	}
	lockPath := slotLockPath(qdir, 0)
	fd, err := syscall.Open(lockPath, syscall.O_RDWR, 0)
	if err != nil {
		t.Fatal(err)
	}
	contender := os.NewFile(uintptr(fd), lockPath)
	defer contender.Close()

	t2, err := Enqueue(o, PriorityNormal, "second", "proj")
	if err != nil {
		t.Fatal(err)
	}
	if err := hold1.Release(); err != nil {
		t.Fatal(err)
	}
	lockInfo, err := os.Stat(lockPath)
	if err != nil {
		t.Fatalf("lock file after release: %v", err)
	}
	contInfo, err := contender.Stat()
	if err != nil {
		t.Fatal(err)
	}
	if !os.SameFile(lockInfo, contInfo) {
		t.Fatal("lock file inode changed across release (unlinked?)")
	}
	hold2, ok, err := TryAcquire(o, t2)
	if err != nil || !ok {
		t.Fatalf("TryAcquire second = %v %v", ok, err)
	}
	defer hold2.Release()
	// The pre-release contender descriptor must still contend on the same
	// inode hold2 locks: flock must refuse.
	if err := syscall.Flock(int(contender.Fd()), syscall.LOCK_EX|syscall.LOCK_NB); !errors.Is(err, syscall.EWOULDBLOCK) {
		t.Fatalf("contender flock after second acquire = %v, want EWOULDBLOCK", err)
	}
}

// --- E8: liveness ---

func writeTicketFile(t *testing.T, dir string, tk Ticket) string {
	t.Helper()
	if err := EnsureDir(dir); err != nil {
		t.Fatal(err)
	}
	name := ticketName(tk.Priority, tk.Arrival, tk.PID)
	data, err := json.Marshal(ticketFromTicket(tk))
	if err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(waitingDir(dir), name)
	if err := os.WriteFile(path, data, 0o600); err != nil {
		t.Fatal(err)
	}
	return path
}

func TestLivenessDeadPIDRead(t *testing.T) {
	qdir, o := queueDir(t)
	p := projectDir(t)
	ready := filepath.Join(p, "ready")
	h := startHelper(t, p, "enqueue-exit", qdir, "dead", "proj", ready)
	if err := h.wait(t); err != nil {
		t.Fatalf("enqueue-exit helper: %v", err)
	}
	deadPid := h.pid()
	entries, err := os.ReadDir(waitingDir(qdir))
	if err != nil || len(entries) != 1 {
		t.Fatalf("waiting before Read = %v %v", entries, err)
	}
	path := filepath.Join(waitingDir(qdir), entries[0].Name())
	if _, err := Read(o); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(path); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("dead ticket %s still present (pid %d)", path, deadPid)
	}
}

func TestLivenessDeadPIDTryAcquire(t *testing.T) {
	qdir, o := queueDir(t)
	p := projectDir(t)
	ready := filepath.Join(p, "ready")
	h := startHelper(t, p, "enqueue-exit", qdir, "dead", "proj", ready)
	if err := h.wait(t); err != nil {
		t.Fatalf("enqueue-exit helper: %v", err)
	}
	mine, err := Enqueue(o, PriorityNormal, "mine", "proj")
	if err != nil {
		t.Fatal(err)
	}
	// The dead ticket arrived first; only dropping it makes mine rank 0.
	hold, ok, err := TryAcquire(o, mine)
	if err != nil || !ok {
		t.Fatalf("TryAcquire behind dead ticket = ok=%v err=%v, want hold", ok, err)
	}
	if err := hold.Release(); err != nil {
		t.Fatal(err)
	}
}

func TestLivenessUnknownKeptAndIdentityMismatchDropped(t *testing.T) {
	qdir, _ := queueDir(t)
	p := projectDir(t)
	pidFile := filepath.Join(p, "sleep.pid")
	h := startHelper(t, p, "sleep", pidFile)
	livePid, err := strconv.Atoi(waitFile(t, pidFile))
	if err != nil {
		t.Fatal(err)
	}
	now := time.Now().UTC()

	// ProcUnknown keeps the ticket.
	unknownPath := writeTicketFile(t, qdir, Ticket{
		Priority: PriorityNormal, Arrival: now, PID: 424242, Identity: "ghost", Label: "unknown-pid",
	})
	oUnknown := Options{Dir: qdir, Slots: 1, Env: platform.EnvFromOS(),
		Liveness: func(pid int) (string, platform.ProcLiveness) { return "", platform.ProcUnknown }}
	snap, err := Read(oUnknown)
	if err != nil {
		t.Fatal(err)
	}
	found := false
	for _, w := range snap.Waiting {
		if w.Label == "unknown-pid" {
			found = true
		}
	}
	if !found {
		t.Fatalf("ProcUnknown ticket not in Waiting %+v", snap.Waiting)
	}
	if _, err := os.Stat(unknownPath); err != nil {
		t.Fatalf("ProcUnknown ticket file removed: %v", err)
	}

	// Running pid with a different identity drops the ticket.
	mismatchPath := writeTicketFile(t, qdir, Ticket{
		Priority: PriorityNormal, Arrival: now.Add(time.Second), PID: livePid, Identity: "someone-else", Label: "mismatch",
	})
	oMismatch := Options{Dir: qdir, Slots: 1, Env: platform.EnvFromOS(),
		Liveness: func(pid int) (string, platform.ProcLiveness) {
			if pid == livePid {
				return "real-identity", platform.ProcRunning
			}
			return "", platform.ProcUnknown
		}}
	if _, err := Read(oMismatch); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(mismatchPath); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("identity-mismatch ticket file still present (err=%v)", err)
	}
	_ = h
}

// --- E9: canceled waiter ---

func TestCanceledWaiter(t *testing.T) {
	qdir, o := queueDir(t)
	p := projectDir(t)
	ready := filepath.Join(p, "ready")
	h := startHelper(t, p, "acquire-block", qdir, "holder", "proj", ready)
	_ = waitFile(t, ready)
	defer func() { h.kill(t) }()

	ticket, err := Enqueue(o, PriorityNormal, "waiter", "proj")
	if err != nil {
		t.Fatal(err)
	}
	name := ticket.Name
	ctx, cancel := context.WithCancel(context.Background())
	time.AfterFunc(200*time.Millisecond, cancel)
	defer cancel()
	_, err = Acquire(ctx, o, ticket, 20*time.Millisecond, nil)
	if !errors.Is(err, context.Canceled) {
		t.Fatalf("Acquire canceled = %v, want context.Canceled", err)
	}
	if _, err := os.Stat(filepath.Join(waitingDir(qdir), name)); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("canceled ticket file still present (err=%v)", err)
	}
	snap, err := Read(o)
	if err != nil {
		t.Fatal(err)
	}
	if len(snap.Holders) != 1 || !snap.Holders[0].Held || snap.Holders[0].Ticket.Label != "holder" {
		t.Fatalf("holder after cancel = %+v, want Held holder", snap.Holders)
	}
}

// --- E10: Read snapshot ---

func TestReadSnapshot(t *testing.T) {
	qdir, o := queueDir(t)
	p := projectDir(t)
	ready := filepath.Join(p, "ready")
	h := startHelper(t, p, "acquire-block", qdir, "holder-label", "holder-proj", ready)
	_ = waitFile(t, ready)

	if _, err := Enqueue(o, PriorityE2E, "wait-e2e", "proj"); err != nil {
		t.Fatal(err)
	}
	time.Sleep(2 * time.Millisecond)
	if _, err := Enqueue(o, PriorityNormal, "wait-normal", "proj"); err != nil {
		t.Fatal(err)
	}
	snap, err := Read(o)
	if err != nil {
		t.Fatal(err)
	}
	if len(snap.Holders) != 1 {
		t.Fatalf("holders = %+v", snap.Holders)
	}
	hd := snap.Holders[0]
	if !hd.Held || hd.Slot != 0 || hd.Ticket.Label != "holder-label" || hd.Ticket.Project != "holder-proj" || hd.Since.IsZero() {
		t.Fatalf("holder = %+v since=%v", hd, hd.Since)
	}
	if len(snap.Waiting) != 2 || snap.Waiting[0].Label != "wait-e2e" || snap.Waiting[1].Label != "wait-normal" {
		t.Fatalf("waiting = %+v", snap.Waiting)
	}

	// A held slot with an unreadable record lists a zero Ticket.
	if err := os.WriteFile(slotRecordPath(qdir, 0), []byte("{garbage"), 0o600); err != nil {
		t.Fatal(err)
	}
	snap, err = Read(o)
	if err != nil {
		t.Fatal(err)
	}
	if !snap.Holders[0].Held || snap.Holders[0].Ticket.PID != 0 || snap.Holders[0].Ticket.Label != "" {
		t.Fatalf("holder with garbage record = %+v", snap.Holders[0])
	}

	// After the holder dies the stale (garbage) record remains but Held=false;
	// restore a readable stale record to prove Held=false with a record present.
	h.kill(t)
	if err := os.WriteFile(slotRecordPath(qdir, 0), []byte(`{"priority":2,"arrival_ns":1700000000000000000,"pid":424242,"identity":"x","label":"stale","project":"old","since_ns":1700000001000000000}`), 0o600); err != nil {
		t.Fatal(err)
	}
	snap, err = Read(o)
	if err != nil {
		t.Fatal(err)
	}
	if snap.Holders[0].Held {
		t.Fatalf("free slot with stale record Held=true: %+v", snap.Holders[0])
	}
	if snap.Holders[0].Ticket.Label != "stale" {
		t.Fatalf("stale record not surfaced: %+v", snap.Holders[0].Ticket)
	}
}

// --- hostile inputs: ignored, never followed, never failing ---

func TestHostileFilesIgnored(t *testing.T) {
	qdir, o := queueDir(t)
	target := filepath.Join(t.TempDir(), "elsewhere.json")
	if err := os.WriteFile(target, []byte(`{"priority":2,"arrival_ns":1700000000000000000,"pid":424242,"identity":"x","label":"evil","project":"x"}`), 0o600); err != nil {
		t.Fatal(err)
	}
	junk := []string{
		filepath.Join(waitingDir(qdir), "README.txt"),
		filepath.Join(waitingDir(qdir), ".tmp-123456"),
		filepath.Join(waitingDir(qdir), "2-1700000000000000000-424242.json"), // malformed JSON below
		filepath.Join(slotsDir(qdir), "junk.json"),
	}
	for _, path := range junk {
		body := []byte("not json")
		if err := os.WriteFile(path, body, 0o600); err != nil {
			t.Fatal(err)
		}
	}
	// A symlink with a ticket-shaped name pointing outside must not be followed.
	linkName := ticketName(PriorityRelease, time.Unix(1_700_000_000, 0).UTC(), 424242)
	if err := os.Symlink(target, filepath.Join(waitingDir(qdir), linkName)); err != nil {
		t.Fatal(err)
	}
	// A directory with a ticket-shaped name.
	if err := os.Mkdir(filepath.Join(waitingDir(qdir), ticketName(PriorityE2E, time.Unix(1_700_000_001, 0).UTC(), 424243)), 0o700); err != nil {
		t.Fatal(err)
	}
	snap, err := Read(o)
	if err != nil {
		t.Fatalf("Read with hostile files: %v", err)
	}
	if len(snap.Waiting) != 0 {
		t.Fatalf("hostile waiting surfaced: %+v", snap.Waiting)
	}
	tk, err := Enqueue(o, PriorityNormal, "clean", "proj")
	if err != nil {
		t.Fatal(err)
	}
	hold, ok, err := TryAcquire(o, tk)
	if err != nil || !ok {
		t.Fatalf("TryAcquire with hostile files = ok=%v err=%v", ok, err)
	}
	if err := hold.Release(); err != nil {
		t.Fatal(err)
	}
	_ = fmt.Sprint()
}
