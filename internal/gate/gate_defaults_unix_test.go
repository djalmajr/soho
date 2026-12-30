//go:build !windows

package gate

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/djalmajr/soho/internal/hostpressure"
	"github.com/djalmajr/soho/internal/platform"
	queuepkg "github.com/djalmajr/soho/internal/queue"
	"github.com/djalmajr/soho/internal/testutil"
)

// The tests in this file execute the production defaults behind the
// seams the Soh540/Soh604 tests replace (round-2 review F1): the real
// verifiedHeldSlot over an inherited fd 3, the real signal-cancellable
// wait context, and the real acquireQueueSlot against a busy slot.
// Every fixture lives in t.TempDir(); no real state dir is touched.

func heldQueueDir(t *testing.T) (string, string) {
	t.Helper()
	dir := t.TempDir()
	if err := queuepkg.EnsureDir(dir); err != nil {
		t.Fatal(err)
	}
	return dir, filepath.Join(dir, "slots", "0.lock")
}

func openSlotFile(t *testing.T, path string, lock bool) *os.File {
	t.Helper()
	f, err := os.OpenFile(path, os.O_RDWR|os.O_CREATE, 0o600)
	if err != nil {
		t.Fatal(err)
	}
	if lock {
		if err := syscall.Flock(int(f.Fd()), syscall.LOCK_EX); err != nil {
			t.Fatal(err)
		}
	}
	t.Cleanup(func() {
		_ = syscall.Flock(int(f.Fd()), syscall.LOCK_UN)
		_ = f.Close()
	})
	return f
}

// runHeldCheck passes file as the child's fd 3 (the first ExtraFiles
// entry) and returns the boolean the helper computed with the real
// predicate (mode "direct") or the real alreadyHeld (mode "already").
func runHeldCheck(t *testing.T, file *os.File, qdir, mode string, extraEnv ...string) bool {
	t.Helper()
	result := filepath.Join(t.TempDir(), "result")
	cmd := exec.Command(os.Args[0], helperFlag+"held-check", result, qdir, mode)
	cmd.Env = append(testutil.CleanEnv(t), extraEnv...)
	cmd.ExtraFiles = []*os.File{file}
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("held-check helper (%s): err=%v out=%s", mode, err, out)
	}
	got := strings.TrimSpace(readFile(t, result))
	if got != "true" && got != "false" {
		t.Fatalf("held-check helper (%s) wrote %q", mode, got)
	}
	return got == "true"
}

func heldEnv(t *testing.T, qdir string, held string) []string {
	t.Helper()
	xdg := t.TempDir()
	config := filepath.Join(xdg, "soho", "config")
	if err := os.MkdirAll(filepath.Dir(config), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(config, []byte("queue_dir="+qdir+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	env := []string{"XDG_CONFIG_HOME=" + xdg}
	if held != "" {
		env = append(env, "SOHO_QUEUE_HELD="+held)
	}
	return env
}

func TestSoh540VerifiedHeldSlotRealDefaults(t *testing.T) {
	t.Run("locked_fd_3_is_held", func(t *testing.T) {
		qdir, slot := heldQueueDir(t)
		f := openSlotFile(t, slot, true)
		if !runHeldCheck(t, f, qdir, "direct") {
			t.Fatal("verifiedHeldSlot = false for a locked slot inherited as fd 3, want true")
		}
	})
	t.Run("fresh_open_of_locked_slot_is_false", func(t *testing.T) {
		// Reviewer probe port (round-3 F1a): the holder locks the slot;
		// fd 3 is a second, unlocked open of the same path. The busy-path
		// check passes, so only the final fd-3 flock distinguishes this
		// fresh description from the holder's held one (mutant MB).
		qdir, slot := heldQueueDir(t)
		_ = openSlotFile(t, slot, true)         // holder locks the slot
		foreign := openSlotFile(t, slot, false) // fresh description, unlocked
		if runHeldCheck(t, foreign, qdir, "direct") {
			t.Fatal("verifiedHeldSlot = true for a fresh unlocked description of a locked slot file, want false")
		}
	})
	t.Run("unlocked_fd_3_same_file_is_false", func(t *testing.T) {
		qdir, slot := heldQueueDir(t)
		f := openSlotFile(t, slot, false)
		if runHeldCheck(t, f, qdir, "direct") {
			t.Fatal("verifiedHeldSlot = true for an unlocked slot file, want false (a forged SOHO_QUEUE_HELD=1 must not prove a slot)")
		}
	})
	t.Run("foreign_locked_file_is_false", func(t *testing.T) {
		qdir, slot := heldQueueDir(t)
		_ = openSlotFile(t, slot, true)
		foreign := openSlotFile(t, filepath.Join(t.TempDir(), "foreign.lock"), true)
		if runHeldCheck(t, foreign, qdir, "direct") {
			t.Fatal("verifiedHeldSlot = true for a foreign locked file, want false")
		}
	})
	t.Run("already_held_locked_with_env_is_true", func(t *testing.T) {
		qdir, slot := heldQueueDir(t)
		f := openSlotFile(t, slot, true)
		if !runHeldCheck(t, f, qdir, "already", heldEnv(t, qdir, "1")...) {
			t.Fatal("alreadyHeld = false for SOHO_QUEUE_HELD=1 with a locked fd 3, want true")
		}
	})
	t.Run("already_held_locked_without_env_is_false", func(t *testing.T) {
		qdir, slot := heldQueueDir(t)
		f := openSlotFile(t, slot, true)
		if runHeldCheck(t, f, qdir, "already", heldEnv(t, qdir, "")...) {
			t.Fatal("alreadyHeld = true without SOHO_QUEUE_HELD=1, want false")
		}
	})
	t.Run("already_held_unlocked_with_env_is_false", func(t *testing.T) {
		qdir, slot := heldQueueDir(t)
		f := openSlotFile(t, slot, false)
		if runHeldCheck(t, f, qdir, "already", heldEnv(t, qdir, "1")...) {
			t.Fatal("alreadyHeld = true for SOHO_QUEUE_HELD=1 with an unlocked fd 3, want false")
		}
	})
}

// TestSoh540DefaultWaitContextCanceledBySIGINT runs helper subprocesses
// on the production waitContext default and signals only that recorded
// PID: each of SIGINT, SIGTERM and SIGHUP (in the production list)
// cancels the context, so the helper exits 125 with the cancellation
// recorded; SIGQUIT (outside the list, ignored by the helper itself)
// must not cancel it — the helper then exits 3 after its bounded
// wait with nothing recorded. A NotifyContext registered for every
// signal would cancel on SIGQUIT too (mutant M3).
func TestSoh540DefaultWaitContextCanceledBySIGINT(t *testing.T) {
	run := func(t *testing.T, sig syscall.Signal) (error, string, string) {
		t.Helper()
		dir := t.TempDir()
		ready := filepath.Join(dir, "ready")
		doneFile := filepath.Join(dir, "done")
		cmd := exec.Command(os.Args[0], helperFlag+"wait-context-signal", ready, doneFile)
		cmd.Env = testutil.CleanEnv(t)
		var out strings.Builder
		cmd.Stdout = &out
		cmd.Stderr = &out
		if err := cmd.Start(); err != nil {
			t.Fatal(err)
		}
		waitCh := make(chan error, 1)
		go func() { waitCh <- cmd.Wait() }()
		waited := false
		defer func() {
			if !waited {
				_ = cmd.Process.Kill()
				<-waitCh
			}
		}()
		deadline := time.Now().Add(6 * time.Second)
		for {
			if _, err := os.Stat(ready); err == nil {
				break
			}
			if time.Now().After(deadline) {
				t.Fatalf("helper never signaled readiness; out=%s", out.String())
			}
			time.Sleep(20 * time.Millisecond)
		}
		if err := cmd.Process.Signal(sig); err != nil {
			t.Fatal(err)
		}
		select {
		case err := <-waitCh:
			waited = true
			_, statErr := os.Stat(doneFile)
			if statErr != nil {
				return err, "", out.String()
			}
			return err, readFile(t, doneFile), out.String()
		case <-time.After(6 * time.Second):
			t.Fatalf("helper did not end within 6s of %v", sig)
			return nil, "", ""
		}
	}
	for _, tc := range []struct {
		name string
		sig  syscall.Signal
	}{
		{"sigint_cancels", syscall.SIGINT},
		{"sigterm_cancels", syscall.SIGTERM},
		{"sighup_cancels", syscall.SIGHUP},
	} {
		tc := tc
		t.Run(tc.name, func(t *testing.T) {
			err, recorded, out := run(t, tc.sig)
			var exitErr *exec.ExitError
			if !errors.As(err, &exitErr) || exitErr.ExitCode() != 125 {
				t.Fatalf("helper ended err=%v out=%s, want exit 125 from the canceled wait context", err, out)
			}
			if !strings.Contains(recorded, "context canceled") {
				t.Fatalf("helper recorded %q, want the context cancellation", recorded)
			}
		})
	}
	t.Run("sigquit_does_not_cancel", func(t *testing.T) {
		err, recorded, out := run(t, syscall.SIGQUIT)
		var exitErr *exec.ExitError
		if !errors.As(err, &exitErr) || exitErr.ExitCode() != 3 {
			t.Fatalf("helper ended err=%v out=%s, want exit 3: SIGQUIT ignored by the helper must survive its bounded wait uncanceled", err, out)
		}
		if recorded != "" {
			t.Fatalf("helper recorded %q after SIGQUIT, want no cancellation: the production waitContext listens to SIGINT/SIGTERM/SIGHUP only", recorded)
		}
	})
}

// TestSoh540AcquireQueueSlotCancelRemovesTicketReal takes the slot in a
// temp queue dir, then calls the real acquireQueueSlot under a context
// canceled while the slot is busy: Acquire must remove the ticket and
// hand back no hold.
func TestSoh540AcquireQueueSlotCancelRemovesTicketReal(t *testing.T) {
	qdir, _ := heldQueueDir(t)
	opts := queuepkg.Options{Dir: qdir, Slots: 1, Env: platform.EnvFromOS()}
	holder, err := func() (*queuepkg.Hold, error) {
		ticket, err := queuepkg.Enqueue(opts, queuepkg.PriorityNormal, "holder", t.TempDir())
		if err != nil {
			return nil, err
		}
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		return queuepkg.Acquire(ctx, opts, ticket, 10*time.Millisecond, nil)
	}()
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = holder.Release() }()

	xdg := t.TempDir()
	config := filepath.Join(xdg, "soho", "config")
	if err := os.MkdirAll(filepath.Dir(config), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(config, []byte("queue_dir="+qdir+"\nqueue_slots=1\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	t.Setenv("XDG_CONFIG_HOME", xdg)

	ctx, cancel := context.WithCancel(context.Background())
	type acquired struct {
		release func()
		err     error
	}
	done := make(chan acquired, 1)
	project := t.TempDir()
	go func() {
		release, err := acquireQueueSlot(ctx, project, io.Discard, "")
		done <- acquired{release: release, err: err}
	}()
	waiting := filepath.Join(qdir, "waiting")
	deadline := time.Now().Add(8 * time.Second)
	for {
		entries, err := os.ReadDir(waiting)
		if err == nil && len(entries) > 0 {
			break
		}
		if time.Now().After(deadline) {
			cancel()
			t.Fatal("acquireQueueSlot never enqueued its ticket")
		}
		time.Sleep(20 * time.Millisecond)
	}
	cancel()
	var got acquired
	select {
	case got = <-done:
	case <-time.After(8 * time.Second):
		t.Fatal("acquireQueueSlot did not return after the wait context was canceled (a Background context would restore the leaked ticket)")
	}
	if !errors.Is(got.err, context.Canceled) {
		t.Fatalf("acquireQueueSlot err=%v, want context.Canceled", got.err)
	}
	if got.release != nil {
		got.release()
		t.Fatal("acquireQueueSlot handed back a hold for a canceled wait")
	}
	entries, err := os.ReadDir(waiting)
	if err != nil {
		t.Fatal(err)
	}
	if len(entries) != 0 {
		t.Fatalf("waiting dir holds %v after the canceled wait, want the ticket removed", entries)
	}
	// The busy slot stays busy: a fresh ticket still cannot take it.
	probe, err := queuepkg.Enqueue(opts, queuepkg.PriorityNormal, "probe", project)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = probe.Remove() }()
	_, ok, err := queuepkg.TryAcquire(opts, probe)
	if err != nil {
		t.Fatal(err)
	}
	if ok {
		t.Fatal("probe acquired a slot the holder still holds")
	}
}

// F4: over several rounds, the wait prints one machine busy line. The machine
// is a fixed reading, so the load of this computer does not matter.
func TestGateMachineBusyLineOnce(t *testing.T) {
	load, cpus, rounds := 90.0, 10, 0
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	opts := queuepkg.Options{
		Dir: filepath.Join(t.TempDir(), "q"), Slots: 1,
		MaxLoadPerCore: 1.5, PressureWait: time.Hour,
		MachineReader: func() hostpressure.Machine {
			if rounds++; rounds == 4 {
				cancel()
			}
			return hostpressure.Machine{LoadOneMinute: &load, CPUs: &cpus, Memory: "unknown"}
		},
	}
	var errBuf strings.Builder
	if _, err := waitForSlot(ctx, opts, t.TempDir(), 5*time.Millisecond, &errBuf, "", 0); err != context.Canceled {
		t.Fatalf("waitForSlot err=%v, want context.Canceled", err)
	}
	if got := strings.Count(errBuf.String(), "machine busy:"); got != 1 || rounds < 4 {
		t.Fatalf("machine busy lines=%d in %d rounds, stderr=%q, want exactly one", got, rounds, errBuf.String())
	}
	if !strings.Contains(errBuf.String(), "soho: gate:") {
		t.Fatalf("stderr=%q, want the gate prefix", errBuf.String())
	}
}

// TestGateQueueEnqueuesRepoWorktree proves gate.queue=on enqueues
// with the repository and worktree of its folder and no lock names:
// the ticket is observed in the waiting directory while a holder
// keeps the slot busy, then the wait is canceled.
func TestGateQueueEnqueuesRepoWorktree(t *testing.T) {
	qdir, _ := heldQueueDir(t)
	opts := queuepkg.Options{Dir: qdir, Slots: 1, Env: platform.EnvFromOS()}
	holder, err := func() (*queuepkg.Hold, error) {
		ticket, err := queuepkg.Enqueue(opts, queuepkg.PriorityNormal, "holder", t.TempDir())
		if err != nil {
			return nil, err
		}
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		return queuepkg.Acquire(ctx, opts, ticket, 10*time.Millisecond, nil)
	}()
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = holder.Release() }()

	xdg := t.TempDir()
	config := filepath.Join(xdg, "soho", "config")
	if err := os.MkdirAll(filepath.Dir(config), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(config, []byte("queue_dir="+qdir+"\nqueue_slots=1\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	t.Setenv("XDG_CONFIG_HOME", xdg)

	workdir := t.TempDir()
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() {
		_, err := acquireQueueSlot(ctx, workdir, io.Discard, "")
		done <- err
	}()
	var raw []byte
	deadline := time.Now().Add(8 * time.Second)
	for {
		entries, _ := os.ReadDir(filepath.Join(qdir, "waiting"))
		if len(entries) == 1 {
			raw, err = os.ReadFile(filepath.Join(qdir, "waiting", entries[0].Name()))
			break
		}
		if time.Now().After(deadline) {
			cancel()
			t.Fatal("gate ticket never appeared in waiting")
		}
		time.Sleep(20 * time.Millisecond)
	}
	cancel()
	<-done
	var rec struct {
		Label    string   `json:"label"`
		Locks    []string `json:"locks"`
		Repo     string   `json:"repo"`
		Worktree string   `json:"worktree"`
	}
	if err := json.Unmarshal(raw, &rec); err != nil {
		t.Fatalf("gate ticket %q: %v", raw, err)
	}
	wantRepo, wantWt := queuepkg.ResolveIdentity(workdir)
	if rec.Label != "gate" || len(rec.Locks) != 0 || rec.Repo != wantRepo || rec.Worktree != wantWt {
		t.Fatalf("gate ticket = %+v, want label gate, no locks, repo %q worktree %q", rec, wantRepo, wantWt)
	}
}

// Machine defaults: gateQueueOptions carries the same machine keys
// (and defaults) as `soho queue run`, so gate.queue=on gets the same
// machine rule through the same Acquire.
func TestGateMachineDefaults(t *testing.T) {
	xdg := t.TempDir()
	t.Setenv("XDG_CONFIG_HOME", xdg)
	config := filepath.Join(xdg, "soho", "config")
	if err := os.MkdirAll(filepath.Dir(config), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(config, []byte("queue_dir="+filepath.Join(t.TempDir(), "q")+"\nqueue_max_load_per_core=2.5\nqueue_min_memory_percent=20\nqueue_pressure_wait_minutes=3\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	opts, err := gateQueueOptions(platform.EnvFromOS())
	if err != nil {
		t.Fatal(err)
	}
	if opts.MaxLoadPerCore != 2.5 || opts.MinMemoryPercent != 20 || opts.PressureWait != 3*time.Minute {
		t.Fatalf("gate machine options=%+v", opts)
	}
	if opts.Slots != 0 || opts.ReservePercent != 20 || opts.StartGap != 30*time.Second {
		t.Fatalf("gate defaults slots=%d reserve=%d gap=%s, want 0, 20, 30s", opts.Slots, opts.ReservePercent, opts.StartGap)
	}
	if err := os.WriteFile(config, []byte("queue_max_load_per_core=nan\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := gateQueueOptions(platform.EnvFromOS()); err == nil {
		t.Fatal("invalid queue_max_load_per_core accepted by gateQueueOptions")
	}
}
