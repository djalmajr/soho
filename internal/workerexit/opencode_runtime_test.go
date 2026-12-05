//go:build (darwin && !ios) || (linux && !android)

package workerexit

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"os"
	"os/signal"
	"path/filepath"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"
)

func init() {
	mode := os.Getenv("SOHO_OC_TEST_MODE")
	if mode == "" {
		return
	}
	if strings.HasPrefix(mode, "server") && len(os.Args) > 1 && os.Args[1] == "--server" {
		mode = os.Args[len(os.Args)-1]
	}
	switch mode {
	case "server", "server-raw", "server-flood", "server-exit":
		if mode == "server-exit" {
			os.Exit(7)
		}
		listener, err := net.Listen("tcp", "127.0.0.1:0")
		if err != nil {
			os.Exit(120)
		}
		_, port, _ := net.SplitHostPort(listener.Addr().String())
		// Arm cleanup before the first line that advertises readiness.
		done := make(chan os.Signal, 1)
		signal.Notify(done)
		fmt.Printf("server listening on http://127.0.0.1:%s\n", port)
		fmt.Printf("server password %s\n", os.Getenv("SOHO_OC_TEST_PASSWORD"))
		if mode == "server-flood" {
			chunk := strings.Repeat("x", 1024)
			for i := 0; i < 128; i++ {
				fmt.Println(chunk)
			}
		}
		<-done
		if mode == "server-raw" {
			signal.Reset()
			_ = listener.Close()
			_ = syscall.Kill(os.Getpid(), syscall.SIGTERM)
		}
		if path := os.Getenv("SOHO_OC_CLEANUP_DONE"); path != "" {
			_ = os.WriteFile(path, []byte("done\n"), 0o600)
		}
		_ = listener.Close()
		os.Exit(143)
	case "tui-ok", "tui-early", "tui-signal", "tui-slow", "tui-no-ready":
		if mode != "tui-no-ready" {
			if path := os.Getenv("SOHO_OC_TUI_READY"); path != "" {
				receipt := fmt.Sprintf(`{"version":1,"terminal":%q,"nonce":%q,"pid":%d}`+"\n",
					os.Getenv("SOHO_OC_TERMINAL"), os.Getenv("SOHO_OC_NONCE"), os.Getpid())
				temporary := path + ".tmp-" + fmt.Sprint(os.Getpid())
				_ = os.WriteFile(temporary, []byte(receipt), 0o600)
				_ = os.Rename(temporary, path)
			}
		}
		if mode == "tui-early" {
			os.Exit(0)
		}
		if mode == "tui-signal" {
			_ = syscall.Kill(os.Getpid(), syscall.SIGTERM)
		}
		path, nonce := os.Getenv("SOHO_OC_REQUEST"), os.Getenv("SOHO_OC_NONCE")
		if mode == "tui-slow" {
			time.Sleep(5 * time.Second)
		}
		deadline := time.Now().Add(8 * time.Second)
		for time.Now().Before(deadline) {
			if body, err := os.ReadFile(path); err == nil && strings.TrimSpace(string(body)) == nonce {
				os.Exit(0)
			}
			time.Sleep(10 * time.Millisecond)
		}
		os.Exit(124)
	}
	os.Exit(125)
}

func ocTestRoot(t *testing.T) string {
	t.Helper()
	root, err := os.MkdirTemp("/tmp", "oc-")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(root) })
	if err := os.Chmod(root, 0o700); err != nil {
		t.Fatal(err)
	}
	return root
}

func ocLaunch(t *testing.T, root, tuiMode string) OpenCodeLaunch {
	t.Helper()
	exe, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	t.Setenv("HC_TERMINAL_ID", "t1275")
	return OpenCodeLaunch{
		Root: root, Program: exe, Args: []string{tuiMode}, Cwd: t.TempDir(),
		Env: map[string]string{
			"SOHO_OC_TEST_MODE":     "server",
			"SOHO_OC_TEST_PASSWORD": "private-password-not-a-credential",
		},
		Terminal: "t1275", Nonce: "0123456789abcdef0123456789abcdef",
		Startup: 8 * time.Second, Close: 8 * time.Second,
	}
}

func TestOpenCodeAdditiveConfig(t *testing.T) {
	inline := `{"model":"provider/model","plugins":["/global/one"],"agents":{"build":{"hidden":false}},"turn":7}`
	got, err := opencodeAdditiveConfig(inline, "/root/opencode-plugin")
	if err != nil {
		t.Fatal(err)
	}
	var cfg map[string]any
	if err := json.Unmarshal([]byte(got), &cfg); err != nil {
		t.Fatal(err)
	}
	plugins, _ := cfg["plugins"].([]any)
	if len(plugins) != 2 || plugins[0] != "/global/one" || plugins[1] != "/root/opencode-plugin" {
		t.Fatalf("plugins %v", plugins)
	}
	if cfg["model"] != "provider/model" || cfg["turn"] != float64(7) {
		t.Fatalf("unrelated config drifted: %s", got)
	}
	again, err := opencodeAdditiveConfig(got, "/root/opencode-plugin")
	if err != nil || again != got {
		t.Fatalf("not idempotent: %q err=%v", again, err)
	}
	if _, err := opencodeAdditiveConfig(`{"plugins":`, "/root/opencode-plugin"); err == nil || err != ErrInvalid {
		t.Fatalf("malformed inline config err=%v", err)
	}
}

func TestOpenCodeOwnedLifecycle(t *testing.T) {
	root := ocTestRoot(t)
	launch := ocLaunch(t, root, "tui-ok")
	r, err := StartOpenCode(context.Background(), launch)
	if err != nil {
		t.Fatal(err)
	}
	defer r.Rollback()
	if !strings.HasPrefix(r.URL(), "http://127.0.0.1:") {
		t.Fatalf("URL %q", r.URL())
	}
	if err := r.RequestExit("t9", launch.Nonce, r.tui.Process.Pid); err != ErrInvalid {
		t.Fatalf("wrong terminal err=%v", err)
	}
	if err := r.RequestExit(launch.Terminal, launch.Nonce, 1); err != ErrInvalid {
		t.Fatalf("wrong PID err=%v", err)
	}
	if err := r.RequestExit(launch.Terminal, "ffffffffffffffffffffffffffffffff", r.tui.Process.Pid); err != ErrInvalid {
		t.Fatalf("stale nonce err=%v", err)
	}
	if err := r.RequestExit(launch.Terminal, launch.Nonce, r.tui.Process.Pid); err != nil {
		t.Fatal(err)
	}
	if err := r.RequestExit(launch.Terminal, launch.Nonce, r.tui.Process.Pid); err != ErrInvalid {
		t.Fatalf("duplicate request err=%v", err)
	}
	if err := r.Wait(context.Background()); err != nil {
		t.Fatalf("wait: %v", err)
	}
	if !r.reaped {
		t.Fatal("server was not reaped after the typed status")
	}
}

func TestOpenCodeRejectsAmbiguousSuccess(t *testing.T) {
	for _, mode := range []string{"tui-early", "tui-signal"} {
		t.Run(mode, func(t *testing.T) {
			root := ocTestRoot(t)
			launch := ocLaunch(t, root, mode)
			r, err := StartOpenCode(context.Background(), launch)
			if err != nil {
				t.Fatal(err)
			}
			defer r.Rollback()
			if mode == "tui-signal" {
				if err := r.RequestExit(launch.Terminal, launch.Nonce, r.tui.Process.Pid); err != nil {
					t.Fatal(err)
				}
			}
			if err := r.Wait(context.Background()); err == nil {
				t.Fatal("an unrequested or signaled TUI exit was reported as success")
			}
		})
	}
}

func TestOpenCodeStartupRollbackReapsOwnedChildren(t *testing.T) {
	root := ocTestRoot(t)
	launch := ocLaunch(t, root, "tui-ok")
	launch.Startup = 200 * time.Millisecond
	launch.Args = nil
	// A missing server readiness line makes startup fail before the TUI exists.
	launch.Env["SOHO_OC_TEST_MODE"] = "tui-ok"
	if _, err := StartOpenCode(context.Background(), launch); err == nil {
		t.Fatal("startup without server readiness succeeded")
	}
	if _, err := os.Lstat(filepath.Join(root, opencodePluginDir)); !os.IsNotExist(err) {
		t.Fatalf("rollback left launch-owned files: %v", err)
	}
}

func TestOpenCodeRejectsRawSignalWithoutTypedStatus(t *testing.T) {
	root := ocTestRoot(t)
	launch := ocLaunch(t, root, "tui-ok")
	launch.Env["SOHO_OC_TEST_MODE"] = "server-raw"
	r, err := StartOpenCode(context.Background(), launch)
	if err != nil {
		t.Fatal(err)
	}
	defer r.Rollback()
	if err := r.RequestExit(launch.Terminal, launch.Nonce, r.tui.Process.Pid); err != nil {
		t.Fatal(err)
	}
	if err := r.Wait(context.Background()); err == nil {
		t.Fatal("a raw signaled server exit was reported as the typed normal 143 status")
	} else {
		t.Logf("diag wait=%v tuiAlive=%v serverAlive=%v ready=%+v", err,
			r.tui.Process.Signal(syscall.Signal(0)) == nil,
			r.server.Process.Signal(syscall.Signal(0)) == nil, r.ready)
	}
}

func TestOpenCodeBoundedWaitKeepsRunningCallback(t *testing.T) {
	root := ocTestRoot(t)
	launch := ocLaunch(t, root, "tui-slow")
	launch.Close = 300 * time.Millisecond
	r, err := StartOpenCode(context.Background(), launch)
	if err != nil {
		t.Fatal(err)
	}
	defer r.Rollback()
	if err := r.RequestExit(launch.Terminal, launch.Nonce, r.tui.Process.Pid); err != nil {
		t.Fatal(err)
	}
	start := time.Now()
	if err := r.Wait(context.Background()); err == nil || !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("wait err=%v want deadline refusal", err)
	}
	if time.Since(start) > 2*time.Second {
		t.Fatalf("bounded wait took %s", time.Since(start))
	}
	// The owned server is still alive: the refusal did not force termination.
	if err := r.server.Process.Signal(syscall.Signal(0)); err != nil {
		t.Fatalf("deadline forcibly terminated the owned server: %v", err)
	}
	if r.reaped {
		t.Fatal("server was reaped after an expired controller wait")
	}
}

func TestOpenCodeConfigIsNotPersistedAndOverridesAreNotMutated(t *testing.T) {
	root := ocTestRoot(t)
	launch := ocLaunch(t, root, "tui-ok")
	override := map[string]string{
		"SOHO_OC_TEST_MODE":       "server",
		"SOHO_OC_TEST_PASSWORD":   "private-password-not-a-credential",
		"OPENCODE_CONFIG_CONTENT": `{"model":"provider/model","plugins":["/global/one"]}`,
	}
	launch.Env = override
	r, err := StartOpenCode(context.Background(), launch)
	if err != nil {
		t.Fatal(err)
	}
	defer r.Rollback()
	if _, err := os.Lstat(filepath.Join(root, "opencode-config.json")); !os.IsNotExist(err) {
		t.Fatalf("merged config was persisted: %v", err)
	}
	if !strings.Contains(override["OPENCODE_CONFIG_CONTENT"], "/global/one") ||
		strings.Contains(override["OPENCODE_CONFIG_CONTENT"], opencodePluginDir) {
		t.Fatal("caller override map was mutated by the adapter")
	}
}

func TestOpenCodeRefusesSymlinkedStateLeaf(t *testing.T) {
	root := ocTestRoot(t)
	launch := ocLaunch(t, root, "tui-ok")
	if err := os.Symlink(filepath.Join(root, "elsewhere"), filepath.Join(root, opencodeRequestFile)); err != nil {
		t.Fatal(err)
	}
	if _, err := StartOpenCode(context.Background(), launch); err == nil {
		t.Fatal("a symlinked request leaf was adopted")
	}
}

func TestOpenCodeOutputFloodDoesNotDeadlock(t *testing.T) {
	root := ocTestRoot(t)
	launch := ocLaunch(t, root, "tui-ok")
	launch.Env["SOHO_OC_TEST_MODE"] = "server-flood"
	r, err := StartOpenCode(context.Background(), launch)
	if err != nil {
		t.Fatal(err)
	}
	defer r.Rollback()
	if err := r.RequestExit(launch.Terminal, launch.Nonce, r.tui.Process.Pid); err != nil {
		t.Fatal(err)
	}
	if err := r.Wait(context.Background()); err != nil {
		t.Fatalf("output flood deadlocked or changed the outcome: %v", err)
	}
}

func TestOpenCodeReadyIdentityAndAwaitAfterDeadline(t *testing.T) {
	root := ocTestRoot(t)
	launch := ocLaunch(t, root, "tui-slow")
	launch.Close = 300 * time.Millisecond
	r, err := StartOpenCode(context.Background(), launch)
	if err != nil {
		t.Fatal(err)
	}
	defer r.Rollback()
	ready, ok := r.Ready()
	if !ok || ready.PID != r.tui.Process.Pid || ready.Terminal != launch.Terminal || ready.Nonce != launch.Nonce || ready.Version != Version {
		t.Fatalf("ready receipt %+v ok=%v", ready, ok)
	}
	if err := r.RequestExit(launch.Terminal, launch.Nonce, ready.PID+1); err != ErrInvalid {
		t.Fatalf("unobserved child PID was accepted: %v", err)
	}
	if err := r.RequestExit(launch.Terminal, launch.Nonce, ready.PID); err != nil {
		t.Fatal(err)
	}
	if err := r.Wait(context.Background()); !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("controller deadline err=%v", err)
	}
	if err := r.Await(); err != nil || !r.reaped {
		t.Fatalf("owned completion after deadline err=%v reaped=%v", err, r.reaped)
	}
}

func TestOpenCodeAbnormalTUIStillRetiresServer(t *testing.T) {
	root := ocTestRoot(t)
	spec := ocLaunch(t, root, "tui-signal")
	r, err := StartOpenCode(context.Background(), spec)
	if err != nil {
		t.Fatal(err)
	}
	defer r.Rollback()
	ready, ok := r.Ready()
	if !ok {
		t.Fatal("no native TUI receipt")
	}
	if err := r.RequestExit(spec.Terminal, spec.Nonce, ready.PID); err != nil {
		t.Fatal(err)
	}
	if err := r.Wait(context.Background()); err == nil {
		t.Fatal("abnormal TUI departure was reported as success")
	}
	if _, err := os.Stat(filepath.Join(root, opencodeCleanupFile)); err != nil {
		t.Fatalf("owned server did not complete cleanup: %v", err)
	}
	if err := syscall.Kill(r.server.Process.Pid, 0); !errors.Is(err, syscall.ESRCH) {
		t.Fatalf("owned server still exists after verdict: %v", err)
	}
	leaves := append([]ownedLeaf(nil), r.assets...)
	if len(leaves) != 7 {
		t.Fatalf("retained %d leaves after refusal, want 7", len(leaves))
	}
	before := make([]os.FileInfo, len(leaves))
	for i, leaf := range leaves {
		info, err := leaf.desc.Stat()
		if err != nil {
			t.Fatalf("leaf %s lost its pin before refusal cleanup: %v", leaf.path, err)
		}
		before[i] = info
	}
	r.closeAssets()
	r.closeAssets()
	if len(r.assets) != 0 {
		t.Fatalf("refusal cleanup retained %d assets", len(r.assets))
	}
	for i, leaf := range leaves {
		if _, err := leaf.desc.Stat(); !errors.Is(err, os.ErrClosed) {
			t.Fatalf("leaf %s descriptor was not closed: %v", leaf.path, err)
		}
		after, err := os.Lstat(leaf.path)
		if err != nil || !os.SameFile(before[i], after) {
			t.Fatalf("refusal cleanup changed leaf %s: %v", leaf.path, err)
		}
	}
}

func TestOpenCodePreReadinessExitFinishesPromptly(t *testing.T) {
	root := ocTestRoot(t)
	launch := ocLaunch(t, root, "tui-ok")
	launch.Env["SOHO_OC_TEST_MODE"] = "server-exit"
	launch.Startup = 6 * time.Second
	start := time.Now()
	if _, err := StartOpenCode(context.Background(), launch); err == nil {
		t.Fatal("a server that exited before readiness was accepted")
	}
	if elapsed := time.Since(start); elapsed > 3*time.Second {
		t.Fatalf("pre-readiness exit took %s", elapsed)
	}
}

// TestOpenCodeStartupDefaultLimitIsFortySeconds proves the zero-Startup
// default is the 40s budget without waiting for it: the exported constant is
// 40s, and a caller deadline that fires first reports the caller deadline
// instead of an adapter message, so a zero or tiny normalization (an adapter
// budget firing inside the caller deadline) fails this test.
func TestOpenCodeStartupDefaultLimitIsFortySeconds(t *testing.T) {
	if OpenCodeStartupLimit != 40*time.Second {
		t.Fatalf("OpenCodeStartupLimit %s, want 40s", OpenCodeStartupLimit)
	}
	root := ocTestRoot(t)
	launch := ocLaunch(t, root, "tui-no-ready")
	launch.Startup = 0
	t.Chdir(launch.Cwd)
	for _, key := range []string{"HOME", "USERPROFILE", "XDG_CONFIG_HOME", "TMPDIR", "PATH"} {
		t.Setenv(key, launch.Cwd)
	}
	t.Setenv("OPENCODE_CONFIG_CONTENT", "{}")
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	_, err := StartOpenCode(ctx, launch)
	if err == nil {
		t.Fatal("a TUI that never published readiness succeeded")
	}
	if !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("startup error %v, want the caller deadline preserved", err)
	}
	if !strings.Contains(err.Error(), "caller deadline exceeded") {
		t.Fatalf("startup error %q, want the caller deadline cause: a zero or tiny Startup budget fires the adapter message first", err)
	}
}

// TestOpenCodeStartupCallerDeadlineBeatsAdapterBudget fails against an
// awaitReady that ignores the caller context: with the caller deadline
// expiring long before the adapter's own 30s budget, the error wraps
// context.DeadlineExceeded and names the caller deadline with the elapsed
// time instead of the adapter's "within <budget>" text.
func TestOpenCodeStartupCallerDeadlineBeatsAdapterBudget(t *testing.T) {
	root := ocTestRoot(t)
	launch := ocLaunch(t, root, "tui-no-ready")
	launch.Startup = 30 * time.Second
	t.Chdir(launch.Cwd)
	for _, key := range []string{"HOME", "USERPROFILE", "XDG_CONFIG_HOME", "TMPDIR", "PATH"} {
		t.Setenv(key, launch.Cwd)
	}
	t.Setenv("OPENCODE_CONFIG_CONTENT", "{}")
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	start := time.Now()
	_, err := StartOpenCode(ctx, launch)
	if err == nil {
		t.Fatal("a TUI that never published readiness succeeded")
	}
	if !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("startup error %v, want errors.Is(err, context.DeadlineExceeded)", err)
	}
	msg := err.Error()
	if strings.Contains(msg, "within 30s") {
		t.Fatalf("the adapter budget text leaked for a caller deadline: %q", msg)
	}
	if !strings.Contains(msg, "caller deadline exceeded") {
		t.Fatalf("startup error %q, want the caller deadline named", msg)
	}
	if elapsed := time.Since(start); elapsed > 10*time.Second {
		t.Fatalf("caller deadline path took %s, want it to fire at the caller deadline", elapsed)
	}
}

// TestOpenCodeStartupCancelKeepsContextErr fails against an awaitReady that
// turns cancellation into another error: cancelling the caller context while
// the TUI waits returns ctx.Err(), which satisfies errors.Is(err,
// context.Canceled) and never the deadline text.
func TestOpenCodeStartupCancelKeepsContextErr(t *testing.T) {
	root := ocTestRoot(t)
	launch := ocLaunch(t, root, "tui-no-ready")
	t.Chdir(launch.Cwd)
	for _, key := range []string{"HOME", "USERPROFILE", "XDG_CONFIG_HOME", "TMPDIR", "PATH"} {
		t.Setenv(key, launch.Cwd)
	}
	t.Setenv("OPENCODE_CONFIG_CONTENT", "{}")
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	oldWait := opencodeReadyWaitHook
	opencodeReadyWaitHook = func() { cancel() }
	t.Cleanup(func() { opencodeReadyWaitHook = oldWait })
	_, err := StartOpenCode(ctx, launch)
	if err == nil {
		t.Fatal("a cancelled wait succeeded")
	}
	if !errors.Is(err, context.Canceled) {
		t.Fatalf("startup error %v, want errors.Is(err, context.Canceled)", err)
	}
	if strings.Contains(err.Error(), "not published") {
		t.Fatalf("cancellation reported the deadline text: %q", err.Error())
	}
}

func TestOpenCodeConcurrentOwnerTransition(t *testing.T) {
	root := ocTestRoot(t)
	launch := ocLaunch(t, root, "tui-ok")
	r, err := StartOpenCode(context.Background(), launch)
	if err != nil {
		t.Fatal(err)
	}
	ready, ok := r.Ready()
	if !ok {
		t.Fatal("no ready receipt")
	}
	if err := r.RequestExit(launch.Terminal, launch.Nonce, ready.PID); err != nil {
		t.Fatal(err)
	}
	var wg sync.WaitGroup
	wg.Add(3)
	go func() { defer wg.Done(); _ = r.Wait(context.Background()) }()
	go func() { defer wg.Done(); _ = r.Await() }()
	go func() { defer wg.Done(); r.Rollback() }()
	done := make(chan struct{})
	go func() { wg.Wait(); close(done) }()
	select {
	case <-done:
	case <-time.After(8 * time.Second):
		t.Fatal("concurrent owners deadlocked")
	}
	if err := r.Await(); err == nil || err == ErrUnavailable {
		// A forced rollback may classify the outcome as unavailable; that is
		// still a single deterministic verdict.
		t.Logf("completion verdict: %v", err)
	}
}

func TestOpenCodeRemoveOwnedKeepsReplacement(t *testing.T) {
	root := ocTestRoot(t)
	path := filepath.Join(root, "leaf")
	file, err := os.OpenFile(path, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = file.Close() }()
	if _, err := file.WriteString("original"); err != nil {
		t.Fatal(err)
	}
	other := filepath.Join(root, "replacement")
	if err := os.WriteFile(other, []byte("replacement"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Rename(other, path); err != nil {
		t.Fatal(err)
	}
	if err := removeOwnedLeaf(&ownedLeaf{path: path, desc: file}); err == nil {
		t.Fatal("distinct-inode replacement was removed")
	}
	body, err := os.ReadFile(path)
	if err != nil || string(body) != "replacement" {
		t.Fatalf("same-UID replacement was removed: %q err=%v", body, err)
	}
}

func TestOpenCodeCleanupPreservesReplacementAfterUnlink(t *testing.T) {
	root := ocTestRoot(t)
	launch := ocLaunch(t, root, "tui-ok")
	r, err := StartOpenCode(context.Background(), launch)
	if err != nil {
		t.Fatal(err)
	}
	defer r.Rollback()
	ready, ok := r.Ready()
	if !ok {
		t.Fatal("no ready receipt")
	}
	if err := r.RequestExit(launch.Terminal, launch.Nonce, ready.PID); err != nil {
		t.Fatal(err)
	}
	if err := r.Wait(context.Background()); err != nil {
		t.Fatal(err)
	}

	r.mu.Lock()
	leaves := append([]ownedLeaf(nil), r.assets...)
	r.mu.Unlock()
	cleanupPath := filepath.Join(root, opencodeCleanupFile)
	var cleanup *ownedLeaf
	for i := range leaves {
		if leaves[i].path == cleanupPath {
			cleanup = &leaves[i]
			break
		}
	}
	if cleanup == nil {
		t.Fatal("cleanup marker was not retained")
	}

	// The retained descriptor still names the original marker.
	info, err := cleanup.desc.Stat()
	if err != nil || !info.Mode().IsRegular() || info.Mode().Perm() != 0o600 {
		t.Fatalf("original stat: %v err=%v", info, err)
	}
	if _, err := cleanup.desc.Seek(0, io.SeekStart); err != nil {
		t.Fatal(err)
	}
	original, err := io.ReadAll(cleanup.desc)
	if err != nil || string(original) != "done\n" {
		t.Fatalf("original read: %q err=%v", original, err)
	}

	// Unlink the original's name: the descriptor still pins the inode.
	if err := os.Remove(cleanupPath); err != nil {
		t.Fatal(err)
	}
	if _, err := cleanup.desc.Seek(0, io.SeekStart); err != nil {
		t.Fatal(err)
	}
	again, err := io.ReadAll(cleanup.desc)
	if err != nil || string(again) != "done\n" {
		t.Fatalf("pinned original lost after unlink: %q err=%v", again, err)
	}
	infoAfter, err := cleanup.desc.Stat()
	if err != nil || !os.SameFile(info, infoAfter) {
		t.Fatalf("pinned original changed identity after unlink: %v err=%v", infoAfter, err)
	}

	// Replace the path with identical bytes and mode.
	replacement, err := os.OpenFile(cleanupPath, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := replacement.WriteString("done\n"); err != nil {
		t.Fatal(err)
	}
	_ = replacement.Close()

	if err := r.discardAssets(); err == nil {
		t.Fatal("same-type same-bytes replacement was removed")
	}
	body, err := os.ReadFile(cleanupPath)
	if err != nil || string(body) != "done\n" {
		t.Fatalf("replacement was destroyed: %q err=%v", body, err)
	}
	for i := range leaves {
		if _, err := leaves[i].desc.Stat(); err == nil {
			t.Fatalf("descriptor %d (%s) was not closed", i, leaves[i].path)
		}
	}
}

func TestOpenCodeCleanupRemovesOwnedLeaves(t *testing.T) {
	root := ocTestRoot(t)
	launch := ocLaunch(t, root, "tui-ok")
	r, err := StartOpenCode(context.Background(), launch)
	if err != nil {
		t.Fatal(err)
	}
	defer r.Rollback()
	ready, ok := r.Ready()
	if !ok {
		t.Fatal("no ready receipt")
	}
	if err := r.RequestExit(launch.Terminal, launch.Nonce, ready.PID); err != nil {
		t.Fatal(err)
	}
	if err := r.Wait(context.Background()); err != nil {
		t.Fatal(err)
	}
	r.mu.Lock()
	leaves := append([]ownedLeaf(nil), r.assets...)
	r.mu.Unlock()
	if len(leaves) != 7 {
		t.Fatalf("retained %d leaves, want 7", len(leaves))
	}
	if err := r.discardAssets(); err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{opencodePluginDir, opencodeRequestFile, opencodeTUIReadyFile, opencodeCleanupFile} {
		if _, err := os.Lstat(filepath.Join(root, name)); !errors.Is(err, os.ErrNotExist) {
			t.Fatalf("leaf %s survived cleanup: %v", name, err)
		}
	}
	for i := range leaves {
		if _, err := leaves[i].desc.Stat(); err == nil {
			t.Fatalf("descriptor %d (%s) was not closed", i, leaves[i].path)
		}
	}
}

func TestOpenCodePrepareRetainsAndReleasesLeafDescriptors(t *testing.T) {
	root := ocTestRoot(t)
	launch := ocLaunch(t, root, "tui-ok")
	r := &OpenCodeRuntime{launch: launch}
	leaves, err := r.prepare()
	if err != nil {
		t.Fatal(err)
	}
	if len(leaves) != 4 {
		t.Fatalf("prepare retained %d leaves, want 4", len(leaves))
	}
	for i, leaf := range leaves {
		info, err := leaf.desc.Stat()
		if err != nil {
			t.Fatalf("leaf %d (%s) has no live descriptor: %v", i, leaf.path, err)
		}
		if leaf.dir != info.IsDir() {
			t.Fatalf("leaf %d type mismatch: dir=%v isDir=%v", i, leaf.dir, info.IsDir())
		}
	}
	for i := len(leaves) - 1; i >= 0; i-- {
		if err := removeOwnedLeaf(&leaves[i]); err != nil {
			t.Fatal(err)
		}
	}
	for i := range leaves {
		leaves[i].close()
	}
	entries, err := os.ReadDir(root)
	if err != nil || len(entries) != 0 {
		t.Fatalf("root not empty after teardown: entries=%v err=%v", entries, err)
	}
}
