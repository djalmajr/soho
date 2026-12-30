//go:build !windows

package once

import (
	"bytes"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/djalmajr/soho/internal/platform"
	"github.com/djalmajr/soho/internal/testutil"
)

// TestOnceTeeSignalAfterEnd: a signal to soho alone ends the call
// after the command ended, forwards to the group, and records
// nothing (E10, D2.1).
func TestOnceTeeSignalAfterEnd(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("signal test is unix-only")
	}
	for _, sig := range []syscall.Signal{syscall.SIGINT, syscall.SIGTERM} {
		want := 128 + int(sig)
		t.Run(sig.String(), func(t *testing.T) {
			repo := initRepo(t)
			state := filepath.Join(t.TempDir(), "state")
			marker := filepath.Join(t.TempDir(), "ticks")
			script := filepath.Join(t.TempDir(), "forever.sh")
			body := "#!/bin/sh\n(while true; do printf 'x'; printf '%s\\n' tick >> " + marker + "; sleep 0.5; done) &\nprintf 'ok  \\texample/x\\t0.01s\\n'\nexit 0\n"
			if err := os.WriteFile(script, []byte(body), 0o755); err != nil {
				t.Fatal(err)
			}
			env := platform.Env{"HOME": filepath.Join(t.TempDir(), "home"), "XDG_STATE_HOME": state, "PATH": testutil.HostPath()}
			var out, errOut bytes.Buffer
			result := make(chan int, 1)
			start := time.Now()
			go func() {
				result <- Run(Options{Env: env, Cwd: repo, Stdout: &out, Stderr: &errOut, Argv: []string{script, "test", "./x/", "-run", "TestA"}, AllowWrite: true, MaxAgeDays: DefaultMaxAgeDays, Again: "probe"})
			}()
			time.Sleep(time.Second)
			if err := syscall.Kill(syscall.Getpid(), sig); err != nil {
				t.Fatal(err)
			}
			select {
			case code := <-result:
				if code != want || time.Since(start) >= 5*time.Second {
					t.Fatalf("code=%d elapsed=%v, want %d in less than 5s", code, time.Since(start), want)
				}
			case <-time.After(5 * time.Second):
				t.Fatal("Run did not end within 5s of the signal")
			}
			before, _ := os.ReadFile(marker)
			time.Sleep(1500 * time.Millisecond)
			after, _ := os.ReadFile(marker)
			if len(after) != len(before) {
				t.Fatalf("descendant still writing after the signal: %d -> %d bytes", len(before), len(after))
			}
			if rec, _ := LookupReuse(Options{Env: env, Cwd: repo, Argv: []string{script, "test", "./x/", "-run", "TestA"}, MaxAgeDays: DefaultMaxAgeDays}); rec != nil {
				t.Fatalf("recorded after a signaled run: %v", rec)
			}
		})
	}
}

// TestOnceTeeSignalBeforeEnd: a signal that arrives while the command
// runs is the command's own to answer: its last output arrives and its
// exit code stays. The sleep keeps the output open after the end, so the
// wait for the output is always reached.
func TestOnceTeeSignalBeforeEnd(t *testing.T) {
	repo := initRepo(t)
	script := filepath.Join(t.TempDir(), "trap.sh")
	if err := os.WriteFile(script, []byte("#!/bin/sh\ntrap 'echo goodbye; sleep 1 & exit 3' TERM\necho ready\nwhile true; do sleep 0.1; done\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	env := platform.Env{"HOME": filepath.Join(t.TempDir(), "home"), "XDG_STATE_HOME": filepath.Join(t.TempDir(), "state"), "PATH": testutil.HostPath()}
	out := &readyWriter{ready: make(chan struct{})}
	var errOut bytes.Buffer
	go func() {
		<-out.ready
		_ = syscall.Kill(syscall.Getpid(), syscall.SIGTERM)
	}()
	code := Run(Options{Env: env, Cwd: repo, Stdout: out, Stderr: &errOut, Argv: []string{script, "test", "./x/", "-run", "TestA"}, AllowWrite: true, MaxAgeDays: DefaultMaxAgeDays})
	if code != 3 || !strings.Contains(string(out.data), "goodbye") {
		t.Fatalf("code=%d out=%q err=%q, want 3 with the last output", code, out.data, errOut.String())
	}
}

// readyWriter closes ready at its first write.
type readyWriter struct {
	data  []byte
	ready chan struct{}
}

func (w *readyWriter) Write(p []byte) (int, error) {
	if len(w.data) == 0 {
		close(w.ready)
	}
	w.data = append(w.data, p...)
	return len(p), nil
}

// stuckWriter never returns from a write until release is closed.
type stuckWriter struct {
	entered chan struct{}
	release chan struct{}
}

func (w *stuckWriter) Write(p []byte) (int, error) {
	select {
	case w.entered <- struct{}{}:
	default:
	}
	<-w.release
	return len(p), nil
}

// TestOnceTeeSignalDuringBlockedWrite: the command has ended and the
// reader is stopped; a signal still ends the call (D2.1).
func TestOnceTeeSignalDuringBlockedWrite(t *testing.T) {
	repo := initRepo(t)
	script := filepath.Join(t.TempDir(), "mid.sh")
	if err := os.WriteFile(script, []byte("#!/bin/sh\nprintf 'ok  \\texample/x\\t0.01s\\n'\nexit 0\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	env := platform.Env{"HOME": filepath.Join(t.TempDir(), "home"), "XDG_STATE_HOME": filepath.Join(t.TempDir(), "state"), "PATH": testutil.HostPath()}
	w := &stuckWriter{entered: make(chan struct{}, 1), release: make(chan struct{})}
	defer close(w.release)
	argv := []string{script, "test", "./x/", "-run", "TestA"}
	var errOut bytes.Buffer
	result := make(chan int, 1)
	go func() {
		result <- Run(Options{Env: env, Cwd: repo, Stdout: w, Stderr: &errOut, Argv: argv, AllowWrite: true, MaxAgeDays: DefaultMaxAgeDays})
	}()
	<-w.entered
	// The clock of 2 seconds must not end the call during the write.
	select {
	case code := <-result:
		t.Fatalf("ended with %d while a write was blocked", code)
	case <-time.After(3 * time.Second):
	}
	if err := syscall.Kill(syscall.Getpid(), syscall.SIGTERM); err != nil {
		t.Fatal(err)
	}
	select {
	case code := <-result:
		if code != 128+int(syscall.SIGTERM) {
			t.Fatalf("code=%d, want 143", code)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("Run did not end within 5s of the signal")
	}
	if rec, _ := LookupReuse(Options{Env: env, Cwd: repo, Argv: argv, MaxAgeDays: DefaultMaxAgeDays}); rec != nil {
		t.Fatalf("recorded after a signaled run: %v", rec)
	}
}
