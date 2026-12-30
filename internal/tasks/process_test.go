package tasks

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/djalmajr/soho/internal/platform"
	"github.com/djalmajr/soho/internal/testutil/testenv"
)

const helperFlag = "--tasks-helper="

func TestMain(m *testing.M) {
	if len(os.Args) > 1 && strings.HasPrefix(os.Args[1], helperFlag) {
		os.Exit(helperMain(strings.TrimPrefix(os.Args[1], helperFlag), os.Args[2:]))
	}
	os.Exit(m.Run())
}

func helperMain(mode string, args []string) int {
	env := platform.EnvFromOS()
	switch mode {
	case "take-many":
		// args: stateDir, agent, first, last. Takes every task in
		// first..last once, printing "id:number" for each success.
		store, err := Open(context.Background(), env, "test")
		if err != nil {
			fmt.Fprintf(os.Stderr, "take-many open: %v\n", err)
			return 1
		}
		defer func() { _ = store.Close() }()
		first, _ := strconv.Atoi(args[2])
		last, _ := strconv.Atoi(args[3])
		for id := first; id <= last; id++ {
			claim, err := store.Take(context.Background(), int64(id), Holder{State: args[0], Agent: args[1]}, time.Hour)
			if err == nil {
				fmt.Printf("%d:%d\n", claim.Task, claim.Number)
				continue
			}
			if errors.Is(err, ErrHeld) || errors.Is(err, ErrWaiting) || errors.Is(err, ErrClosed) {
				continue
			}
			fmt.Fprintf(os.Stderr, "take-many %d: %v\n", id, err)
			return 1
		}
		return 0
	case "hold":
		// args: id, readyFile. Takes the task with a short lease,
		// signals readiness, then sleeps until killed.
		store, err := Open(context.Background(), env, "test")
		if err != nil {
			fmt.Fprintf(os.Stderr, "hold open: %v\n", err)
			return 1
		}
		defer func() { _ = store.Close() }()
		id, _ := strconv.Atoi(args[0])
		if _, err := store.Take(context.Background(), int64(id), Holder{State: env.Get("XDG_STATE_HOME"), Agent: "holder"}, 150*time.Millisecond); err != nil {
			fmt.Fprintf(os.Stderr, "hold take: %v\n", err)
			return 1
		}
		if err := os.WriteFile(args[1], []byte("ready"), 0o600); err != nil {
			fmt.Fprintf(os.Stderr, "hold ready: %v\n", err)
			return 1
		}
		time.Sleep(60 * time.Second)
		return 0
	}
	fmt.Fprintf(os.Stderr, "unknown helper mode %q\n", mode)
	return 2
}

func helperExe(t *testing.T) string {
	t.Helper()
	exe, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	return exe
}

func childEnv(t *testing.T, env platform.Env) []string {
	t.Helper()
	out := testenv.CleanEnv(t)
	var filtered []string
	for _, kv := range out {
		key, _, _ := strings.Cut(kv, "=")
		if key == "HOME" || key == "XDG_STATE_HOME" || key == "XDG_DATA_HOME" || strings.EqualFold(key, "LOCALAPPDATA") {
			continue
		}
		filtered = append(filtered, kv)
	}
	for k, v := range env {
		if k == "PATH" {
			continue
		}
		filtered = append(filtered, k+"="+v)
	}
	return filtered
}

// Eight processes take 50 tasks: every task is taken exactly once,
// with claim number 1.
func TestProcessesTakeEachTaskOnce(t *testing.T) {
	env := testEnv(t)
	now := baseTime
	s := openStore(t, env, &now)
	for i := 0; i < 50; i++ {
		mustCreate(t, s, New{Project: abs("/p"), Title: fmt.Sprintf("task %d", i+1)})
	}
	_ = s.Close()
	type result struct {
		out string
		err error
		log string
	}
	results := make(chan result, 8)
	child := childEnv(t, env)
	stateDir := filepath.Join(t.TempDir(), "state")
	for i := 0; i < 8; i++ {
		go func(i int) {
			cmd := exec.Command(helperExe(t), helperFlag+"take-many", stateDir, fmt.Sprintf("worker-%d", i), "1", "50")
			cmd.Env = child
			var stdout, stderr bytes.Buffer
			cmd.Stdout = &stdout
			cmd.Stderr = &stderr
			err := cmd.Run()
			results <- result{out: stdout.String(), err: err, log: stderr.String()}
		}(i)
	}
	taken := map[int64]int{}
	numbers := map[int64]int64{}
	for i := 0; i < 8; i++ {
		res := <-results
		if res.err != nil {
			t.Fatalf("take-many child failed: %v: %s", res.err, res.log)
		}
		for _, line := range strings.Fields(res.out) {
			idStr, numStr, ok := strings.Cut(line, ":")
			if !ok {
				t.Fatalf("child printed %q", line)
			}
			id, _ := strconv.ParseInt(idStr, 10, 64)
			num, _ := strconv.ParseInt(numStr, 10, 64)
			taken[id]++
			numbers[id] = num
		}
	}
	if len(taken) != 50 {
		t.Fatalf("taken %d distinct tasks, want 50: %v", len(taken), taken)
	}
	for id := int64(1); id <= 50; id++ {
		if taken[id] != 1 || numbers[id] != 1 {
			t.Fatalf("task %d taken %d times with number %d, want once with 1", id, taken[id], numbers[id])
		}
	}
}

// A process killed while holding a task leaves the lease to expire;
// another process then takes it with the next number.
func TestProcessKilledWhileHolding(t *testing.T) {
	env := testEnv(t)
	// Real clock for this test: the parent's store uses the real clock.
	store, err := Open(context.Background(), env, "test")
	if err != nil {
		t.Fatal(err)
	}
	id, err := store.Create(context.Background(), New{Project: abs("/p"), Title: "held"})
	if err != nil {
		t.Fatal(err)
	}
	_ = store.Close()
	ready := filepath.Join(t.TempDir(), "ready")
	cmd := exec.Command(helperExe(t), helperFlag+"hold", strconv.FormatInt(id, 10), ready)
	cmd.Env = childEnv(t, env)
	var stderr bytes.Buffer
	cmd.Stderr = &stderr
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	deadline := time.Now().Add(10 * time.Second)
	for {
		if _, err := os.Stat(ready); err == nil {
			break
		}
		if time.Now().After(deadline) {
			_ = cmd.Process.Kill()
			_ = cmd.Wait()
			t.Fatalf("hold helper never signalled readiness: %s", stderr.String())
		}
		time.Sleep(20 * time.Millisecond)
	}
	if err := cmd.Process.Kill(); err != nil {
		t.Fatal(err)
	}
	_ = cmd.Wait()
	store, err = Open(context.Background(), env, "test")
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = store.Close() }()
	deadline = time.Now().Add(5 * time.Second)
	for {
		claim, err := store.Take(context.Background(), id, Holder{State: filepath.Join(t.TempDir(), "state"), Agent: "second"}, time.Minute)
		if err == nil {
			if claim.Number != 2 {
				t.Fatalf("retake number = %d, want 2", claim.Number)
			}
			return
		}
		if time.Now().After(deadline) {
			t.Fatalf("no retake after the lease: %v", err)
		}
		time.Sleep(20 * time.Millisecond)
	}
}
