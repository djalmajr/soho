//go:build !windows

package queue

import (
	"bytes"
	"context"
	"io"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/djalmajr/soho/internal/platform"
)

func onceRunConfig(qdir, p string, lookup func(argv []string, cwd string, env platform.Env, stdout, stderr io.Writer) bool, run func(argv []string, cwd string, env platform.Env, stdout, stderr io.Writer) int) RunConfig {
	env := platform.EnvFromOS()
	env["SOHO_QUEUE_POLL_MS"] = "50"
	return RunConfig{Dir: qdir, Slots: 1, Env: env, Cwd: p, OnceLookup: lookup, OnceRun: run}
}

func TestOncePreLineReuse(t *testing.T) {
	qdir, _ := queueDir(t)
	p := projectDir(t)
	// Occupy the only slot: a pre-line pass must answer without
	// waiting for it, while an at-turn-only check would block.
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
	var runs atomic.Int32
	lookup := func(_ []string, _ string, _ platform.Env, stdout, stderr io.Writer) bool {
		_, _ = io.WriteString(stdout, "soho once: already passed on this content at 15:04 (1m0s, worktree proj); not run. Number of tests not known. Run again with --again <reason>.\n")
		return true
	}
	cfg := onceRunConfig(qdir, p, lookup, func([]string, string, platform.Env, io.Writer, io.Writer) int {
		runs.Add(1)
		return 0
	})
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
	if runs.Load() != 0 {
		t.Fatal("OnceRun called on a pre-line pass")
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
	var runs atomic.Int32
	lookup := func(_ []string, _ string, _ platform.Env, stdout, stderr io.Writer) bool {
		if calls.Add(1) < 2 {
			return false // pre-line: no pass yet
		}
		_, _ = io.WriteString(stdout, "soho once: already passed on this content at 15:04 (1m0s, worktree proj); not run. Number of tests not known. Run again with --again <reason>.\n")
		return true // at the turn: a pass appeared while waiting
	}
	cfg := onceRunConfig(qdir, p, lookup, func([]string, string, platform.Env, io.Writer, io.Writer) int {
		runs.Add(1)
		return 0
	})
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
		if code != 0 || runs.Load() != 0 || calls.Load() != 2 {
			t.Fatalf("at-turn code=%d runs=%d lookups=%d out=%q, want 0, no run, 2 look-ups", code, runs.Load(), calls.Load(), out.String())
		}
	case <-time.After(5 * time.Second):
		t.Fatal("at-turn waiter did not finish after slot release")
	}
	if entries, _ := os.ReadDir(waitingDir(qdir)); len(entries) != 0 {
		t.Fatalf("waiting dir=%v, want no ticket after at-turn reuse", entries)
	}
}

func TestOnceNoPassRunsAndNotMeasured(t *testing.T) {
	qdir, _ := queueDir(t)
	p := projectDir(t)
	recordWeight(qdir, resolveRepoPath(p), "once-lbl", weightRun{Ended: "2026-12-28T00:00:00Z", WallMs: 1000, CpuMs: 1, PeakBytes: 1, Exit: 0})
	before, err := os.ReadFile(filepath.Join(qdir, "weights", weightRecordName(resolveRepoPath(p), "once-lbl")))
	if err != nil {
		t.Fatal(err)
	}
	var lookups, runs atomic.Int32
	cfg := onceRunConfig(qdir, p,
		func([]string, string, platform.Env, io.Writer, io.Writer) bool { lookups.Add(1); return false },
		func(_ []string, _ string, _ platform.Env, _ io.Writer, _ io.Writer) int { runs.Add(1); return 7 })
	var out, errBuf bytes.Buffer
	code := Run([]string{"run", "--once", "--label", "once-lbl", "--", "true"}, cfg, &out, &errBuf)
	if code != 7 || lookups.Load() != 2 || runs.Load() != 1 {
		t.Fatalf("no-pass code=%d lookups=%d runs=%d, want 7, 2 look-ups, 1 run", code, lookups.Load(), runs.Load())
	}
	after, err := os.ReadFile(filepath.Join(qdir, "weights", weightRecordName(resolveRepoPath(p), "once-lbl")))
	if err != nil || !bytes.Equal(before, after) {
		t.Fatalf("weight record changed by --once run: before=%q after=%q err=%v", before, after, err)
	}
}

func TestOnceConcurrentOneRuns(t *testing.T) {
	qdir, _ := queueDir(t)
	p := projectDir(t)
	var recorded atomic.Bool
	var runs atomic.Int32
	lookup := func([]string, string, platform.Env, io.Writer, io.Writer) bool {
		return recorded.Load()
	}
	run := func(_ []string, _ string, _ platform.Env, _ io.Writer, _ io.Writer) int {
		runs.Add(1)
		time.Sleep(200 * time.Millisecond)
		recorded.Store(true) // the once runner recorded the pass
		return 0
	}
	cfg := onceRunConfig(qdir, p, lookup, run)
	var wgCount atomic.Int32
	done := make(chan int, 2)
	for i := 0; i < 2; i++ {
		go func() {
			var out, errBuf bytes.Buffer
			done <- Run([]string{"run", "--once", "--label", "conc-lbl", "--", "true"}, cfg, &out, &errBuf)
			wgCount.Add(1)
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
	if runs.Load() != 1 {
		t.Fatalf("OnceRun called %d times, want exactly one", runs.Load())
	}
}
