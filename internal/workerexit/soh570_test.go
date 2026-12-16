//go:build (darwin && !ios) || (linux && !android)

package workerexit

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"
)

// setReadyWaitHook installs opencodeReadyWaitHook for one test and restores
// the previous value afterwards, the pattern the sibling tests use.
func setReadyWaitHook(t *testing.T, hook func()) {
	t.Helper()
	old := opencodeReadyWaitHook
	opencodeReadyWaitHook = hook
	t.Cleanup(func() { opencodeReadyWaitHook = old })
}

// SOH-570: the adapter's own startup deadline fires first, and the caller
// cancels afterwards, before awaitReady observes the done context. The
// recorded cause of the ready context is the adapter timeout, so the
// adapter's "within <budget>" message wins even though the parent is by
// then cancelled. The old code re-read the parent after Done and returned
// the bare context error for this order.
func TestSoh570AdapterDeadlineBeatsLaterParentCancel(t *testing.T) {
	r := &OpenCodeRuntime{launch: OpenCodeLaunch{Root: t.TempDir(), Startup: 250 * time.Millisecond}}
	parent, cancelParent := context.WithCancel(context.Background())
	defer cancelParent()
	readyCtx, cancel := context.WithTimeoutCause(parent, 30*time.Millisecond, errOpenCodeReadyTimeout)
	defer cancel()
	setReadyWaitHook(t, func() {
		<-readyCtx.Done() // the adapter deadline has fired
		cancelParent()    // the caller cancels only after that
	})
	err := r.awaitReady(readyCtx, parent, time.Now())
	if err == nil {
		t.Fatal("awaitReady succeeded with no readiness receipt")
	}
	if want := "opencode TUI readiness receipt not published within 250ms"; err.Error() != want {
		t.Fatalf("error %q, want the adapter message %q", err.Error(), want)
	}
	if errors.Is(err, context.Canceled) {
		t.Fatalf("error %v wraps the later parent cancellation", err)
	}
}

// SOH-570: the caller cancels first, while the adapter budget is still
// open. The ready context's cause is the caller's cancellation, so the
// caller's error is reported and never the adapter's deadline text.
func TestSoh570ParentCancelBeatsAdapterDeadline(t *testing.T) {
	r := &OpenCodeRuntime{launch: OpenCodeLaunch{Root: t.TempDir(), Startup: 250 * time.Millisecond}}
	parent, cancelParent := context.WithCancel(context.Background())
	defer cancelParent()
	readyCtx, cancel := context.WithTimeoutCause(parent, time.Minute, errOpenCodeReadyTimeout)
	defer cancel()
	setReadyWaitHook(t, func() { cancelParent() })
	err := r.awaitReady(readyCtx, parent, time.Now())
	if err == nil {
		t.Fatal("awaitReady succeeded with no readiness receipt")
	}
	if !errors.Is(err, context.Canceled) {
		t.Fatalf("error %v, want the caller cancellation", err)
	}
	if strings.Contains(err.Error(), "not published") {
		t.Fatalf("cancellation reported a deadline text: %q", err.Error())
	}
}

// SOH-570: the caller's own deadline fires first. The ready context's
// cause is that deadline (not the adapter cause), so the caller deadline
// message with the elapsed time is reported, as before.
func TestSoh570CallerDeadlineBeatsAdapterDeadline(t *testing.T) {
	r := &OpenCodeRuntime{launch: OpenCodeLaunch{Root: t.TempDir(), Startup: 250 * time.Millisecond}}
	parent, cancelParent := context.WithTimeout(context.Background(), 30*time.Millisecond)
	defer cancelParent()
	readyCtx, cancel := context.WithTimeoutCause(parent, time.Minute, errOpenCodeReadyTimeout)
	defer cancel()
	setReadyWaitHook(t, func() { <-readyCtx.Done() })
	err := r.awaitReady(readyCtx, parent, time.Now())
	if err == nil {
		t.Fatal("awaitReady succeeded with no readiness receipt")
	}
	if !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("error %v, want errors.Is(err, context.DeadlineExceeded)", err)
	}
	if !strings.Contains(err.Error(), "caller deadline exceeded after") {
		t.Fatalf("error %q, want the caller deadline named", err.Error())
	}
	if strings.Contains(err.Error(), "within 250ms") {
		t.Fatalf("the adapter budget text leaked for a caller deadline: %q", err.Error())
	}
}

// SOH-570 through StartOpenCode: the production ready context carries the
// adapter cause, so when the startup budget fires and the caller cancels
// only afterwards (inside the ready-wait seam, past the budget), the
// adapter message is reported.
func TestSoh570StartOpenCodeAdapterDeadlineBeatsLaterParentCancel(t *testing.T) {
	root := ocTestRoot(t)
	launch := ocLaunch(t, root, "tui-no-ready")
	launch.Startup = 3 * time.Second
	t.Chdir(launch.Cwd)
	for _, key := range []string{"HOME", "USERPROFILE", "XDG_CONFIG_HOME", "TMPDIR", "PATH"} {
		t.Setenv(key, launch.Cwd)
	}
	t.Setenv("OPENCODE_CONFIG_CONTENT", "{}")
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	setReadyWaitHook(t, func() {
		// Past the adapter budget: the ready context has fired with the
		// adapter cause before the caller cancels.
		time.Sleep(3600 * time.Millisecond)
		cancel()
	})
	_, err := StartOpenCode(ctx, launch)
	if err == nil {
		t.Fatal("a TUI that never published readiness succeeded")
	}
	if !strings.Contains(err.Error(), "opencode TUI readiness receipt not published within 3s") {
		t.Fatalf("error %q, want the adapter timeout message", err.Error())
	}
	if strings.Contains(err.Error(), "caller deadline") {
		t.Fatalf("the later parent cancellation stole the attribution: %q", err.Error())
	}
}
