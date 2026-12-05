//go:build (darwin && !ios) || (linux && !android)

package workerexit

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
	"time"
)

// The supervisor validates the TUI argv, so pass the fixture mode through a
// test-only environment variable. Re-exec in place to keep the child PID that
// the existing fixture writes into its readiness receipt.
func init() {
	mode := os.Getenv("SOHO_OC_SUPERVISE_TEST_MODE")
	if mode == "" || os.Getenv("SOHO_OC_TEST_MODE") != "" || len(os.Args) < 2 {
		return
	}
	switch os.Args[1] {
	case "serve":
		mode = "server"
	case "--server":
	default:
		return
	}
	if err := os.Setenv("SOHO_OC_TEST_MODE", mode); err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(126)
	}
	if err := syscall.Exec(os.Args[0], os.Args, os.Environ()); err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(126)
	}
}

func TestOpenCodeSuperviseRefusalClosesAssets(t *testing.T) {
	for _, tc := range []struct {
		name       string
		mode       string
		wantReaped bool
		afterStart func(*testing.T, *OpenCodeRuntime, OpenCodeReady)
	}{
		{
			name: "ready-not-ok",
			mode: "tui-early",
			afterStart: func(_ *testing.T, r *OpenCodeRuntime, _ OpenCodeReady) {
				// StartOpenCode can only succeed after accepting readiness.
				// Invalidate that observation to exercise the supervisor's refusal.
				r.mu.Lock()
				r.ready = OpenCodeReady{}
				r.mu.Unlock()
			},
		},
		{
			name: "receipt-write-failure",
			mode: "tui-ok",
			afterStart: func(t *testing.T, r *OpenCodeRuntime, _ OpenCodeReady) {
				// claimRoot has already succeeded. The directory now makes
				// writeReceipt refuse to replace an existing receipt leaf.
				if err := os.Mkdir(filepath.Join(r.launch.Root, ReceiptFile), 0o700); err != nil {
					t.Fatalf("create receipt collision: %v", err)
				}
			},
		},
		{
			name:       "abnormal-outcome",
			mode:       "tui-signal",
			wantReaped: true,
			afterStart: func(t *testing.T, r *OpenCodeRuntime, ready OpenCodeReady) {
				if err := r.RequestExit(ready.Terminal, ready.Nonce, ready.PID); err != nil {
					t.Fatalf("request TUI exit: %v", err)
				}
			},
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			root := ocTestRoot(t)
			spec := ocLaunch(t, root, tc.mode)
			t.Chdir(spec.Cwd)
			for _, key := range []string{"HOME", "USERPROFILE", "XDG_CONFIG_HOME", "TMPDIR", "PATH"} {
				t.Setenv(key, spec.Cwd)
			}
			t.Setenv("OPENCODE_CONFIG_CONTENT", "{}")
			t.Setenv("SOHO_OC_TEST_MODE", "")
			t.Setenv("SOHO_OC_SUPERVISE_TEST_MODE", tc.mode)
			t.Setenv("SOHO_OC_TEST_PASSWORD", spec.Env["SOHO_OC_TEST_PASSWORD"])

			type pinnedLeaf struct {
				path string
				desc *os.File
				info os.FileInfo
			}
			var runtime *OpenCodeRuntime
			var pins []pinnedLeaf
			returned := false
			defer func() {
				openCodeSuperviseRuntimeHook = nil
				if runtime != nil && t.Failed() {
					if !returned {
						runtime.Rollback()
					}
					// Clean up an aborted fixture or a deliberately mutated supervisor.
					runtime.closeAssets()
				}
			}()
			openCodeSuperviseRuntimeHook = func(r *OpenCodeRuntime) {
				runtime = r
				ready, ok := r.Ready()
				if !ok {
					t.Fatal("fake TUI did not publish validated readiness")
				}
				tc.afterStart(t, r, ready)
				r.mu.Lock()
				defer r.mu.Unlock()
				for _, leaf := range r.assets {
					info, err := leaf.desc.Stat()
					if err != nil {
						t.Fatalf("leaf %s lost its pin before refusal: %v", leaf.path, err)
					}
					before, err := os.Lstat(leaf.path)
					if err != nil || !os.SameFile(info, before) {
						t.Fatalf("leaf %s does not name its pinned inode: %v", leaf.path, err)
					}
					pins = append(pins, pinnedLeaf{path: leaf.path, desc: leaf.desc, info: before})
				}
			}

			code, err := superviseOpenCodeRuntime(root, spec.Terminal, Launch{Program: spec.Program})
			returned = true
			if code != clientExitCode || !errors.Is(err, ErrUnavailable) {
				t.Errorf("supervisor returned (%d, %v), want (%d, %v)", code, err, clientExitCode, ErrUnavailable)
			}
			if runtime == nil || len(pins) == 0 {
				t.Fatal("supervisor did not reach the fixture with pinned leaves")
			}
			if runtime.server.ProcessState == nil || runtime.tui.ProcessState == nil || runtime.reaped != tc.wantReaped {
				t.Errorf("unexpected child completion: server=%v TUI=%v graceful server cleanup=%t, want cleanup=%t", runtime.server.ProcessState, runtime.tui.ProcessState, runtime.reaped, tc.wantReaped)
			}
			if count := len(runtime.assets); count != 0 {
				t.Errorf("supervisor refusal retained %d assets, want 0", count)
			}
			for _, pin := range pins {
				if _, err := pin.desc.Stat(); !errors.Is(err, os.ErrClosed) {
					t.Errorf("leaf %s descriptor still open or unexpectedly failed: %v", pin.path, err)
				}
				after, err := os.Lstat(pin.path)
				if err != nil || !os.SameFile(pin.info, after) {
					t.Errorf("supervisor refusal changed leaf %s: %v", pin.path, err)
				}
			}
		})
	}
}

// ocSuperviseNoReadyFixture prepares the hermetic environment of a supervised
// launch whose TUI never publishes its readiness receipt, and injects the
// startup budget through the test seam so the deadline is reached promptly.
func ocSuperviseNoReadyFixture(t *testing.T, startup time.Duration) (string, OpenCodeLaunch) {
	t.Helper()
	root := ocTestRoot(t)
	spec := ocLaunch(t, root, "tui-no-ready")
	t.Chdir(spec.Cwd)
	for _, key := range []string{"HOME", "USERPROFILE", "XDG_CONFIG_HOME", "TMPDIR", "PATH"} {
		t.Setenv(key, spec.Cwd)
	}
	t.Setenv("OPENCODE_CONFIG_CONTENT", "{}")
	t.Setenv("SOHO_OC_TEST_MODE", "")
	t.Setenv("SOHO_OC_SUPERVISE_TEST_MODE", "tui-no-ready")
	t.Setenv("SOHO_OC_TEST_PASSWORD", spec.Env["SOHO_OC_TEST_PASSWORD"])
	openCodeSuperviseLaunchHook = func(launch *OpenCodeLaunch) { launch.Startup = startup }
	t.Cleanup(func() { openCodeSuperviseLaunchHook = nil })
	return root, spec
}

// TestOpenCodeSuperviseStartupTimeoutKeepsCause fails against the old
// causeless refusal and passes with the wrapped one: the supervisor's error
// names the exact timed-out stage, and the fixture password stays out of it.
func TestOpenCodeSuperviseStartupTimeoutKeepsCause(t *testing.T) {
	root, spec := ocSuperviseNoReadyFixture(t, 3*time.Second)
	code, err := superviseOpenCodeRuntime(root, spec.Terminal, Launch{Program: spec.Program})
	if code != clientExitCode {
		t.Errorf("supervisor exit code %d, want %d", code, clientExitCode)
	}
	if err == nil {
		t.Fatal("supervisor accepted a TUI that never published readiness")
	}
	want := "workerexit: channel unavailable: opencode TUI readiness receipt not published within 3s"
	if err.Error() != want {
		t.Errorf("supervisor error %q, want exact %q", err, want)
	}
	if strings.Contains(err.Error(), spec.Env["SOHO_OC_TEST_PASSWORD"]) {
		t.Error("the startup refusal leaked the fixture password")
	}
}

// TestOpenCodeSuperviseStartupTimeoutKeepsUnavailableVerdict proves the
// refusal keeps its typed contract: exit 125 and errors.Is(ErrUnavailable),
// now behind the preserved cause.
func TestOpenCodeSuperviseStartupTimeoutKeepsUnavailableVerdict(t *testing.T) {
	root, spec := ocSuperviseNoReadyFixture(t, 3*time.Second)
	code, err := superviseOpenCodeRuntime(root, spec.Terminal, Launch{Program: spec.Program})
	if code != clientExitCode {
		t.Errorf("supervisor exit code %d, want %d", code, clientExitCode)
	}
	if !errors.Is(err, ErrUnavailable) {
		t.Errorf("supervisor error %v is not ErrUnavailable", err)
	}
}
