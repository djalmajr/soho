//go:build (darwin && !ios) || (linux && !android)

package workerexit

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"testing"
	"time"
)

func TestCodexEndpointValidationClosesRejectedDescriptor(t *testing.T) {
	root := ownedRoot(t)
	endpoint := filepath.Join(root, CodexEndpointFile)
	target := fixtureRendezvous(fixtureBase(t))(endpoint)
	listener := fakeEndpoint(t, endpoint, target)
	defer func() { _ = listener.Close() }()

	var captured *os.File
	codexEndpointOpenedTestHook = func(desc *os.File) {
		captured = desc
		t.Cleanup(func() { _ = desc.Close() })
	}
	defer func() { codexEndpointOpenedTestHook = nil }()

	desc, err := validateCodexEndpoint(root, endpoint, target+"-unexpected")
	if captured == nil {
		t.Fatalf("validation never opened the endpoint: %v", err)
	}
	if _, statErr := captured.Stat(); !errors.Is(statErr, os.ErrClosed) {
		t.Fatalf("rejected endpoint descriptor Stat error = %v, want os.ErrClosed", statErr)
	}
	if desc != nil || !errors.Is(err, ErrCodexEndpoint) {
		t.Fatalf("validation returned descriptor %v and error %v, want nil and ErrCodexEndpoint", desc, err)
	}
}

func TestCodexRunCleanupClosesEndpointDescriptor(t *testing.T) {
	root := ownedRoot(t)
	t.Setenv("HC_TERMINAL_ID", testTerminal)
	endpoint := filepath.Join(root, CodexEndpointFile)
	staged := filepath.Join(root, "staged-endpoint")
	start := newFakeStart()
	rt, _ := testRuntime(start, fixtureBase(t))
	listener := fakeEndpoint(t, staged, rt.rendezvous(endpoint))
	defer func() { _ = listener.Close() }()

	var captured *os.File
	codexEndpointOpenedTestHook = func(desc *os.File) {
		captured = desc
		t.Cleanup(func() { _ = desc.Close() })
	}
	defer func() { codexEndpointOpenedTestHook = nil }()

	release := make(chan struct{})
	start.onStart = func(name string, child *fakeProc) {
		if name == "server" {
			if err := os.Rename(staged, endpoint); err != nil {
				t.Errorf("publish fixture endpoint: %v", err)
			}
		}
		go func() {
			select {
			case <-child.signaled:
			case <-release:
			}
			close(child.release)
		}()
	}

	var result CodexResult
	var runErr error
	done := make(chan struct{})
	go func() {
		defer close(done)
		result, runErr = runCodex(root, launchFixture(), rt)
	}()
	defer func() {
		close(release)
		<-done
	}()

	receipt := waitReceipt(t, root)
	ctx, cancel := context.WithTimeout(context.Background(), RequestTimeout)
	defer cancel()
	if accepted, err := Send(ctx, root, receipt.Identity); err != nil || !accepted {
		t.Fatalf("cooperative close accepted = %v, error = %v", accepted, err)
	}
	select {
	case <-done:
	case <-time.After(5 * time.Second):
		t.Fatal("Codex run did not return after cooperative close")
	}
	if captured == nil {
		t.Fatal("Codex run never opened the endpoint")
	}
	if _, err := captured.Stat(); !errors.Is(err, os.ErrClosed) {
		t.Fatalf("endpoint descriptor Stat error after runCodex = %v, want os.ErrClosed", err)
	}
	if runErr != nil || result.Status != CodexNormal || result.Code != 0 || !result.Requested {
		t.Fatalf("runCodex returned %+v, %v, want a successful cooperative close", result, runErr)
	}
	if _, err := os.Lstat(endpoint); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("endpoint Lstat error after runCodex = %v, want os.ErrNotExist", err)
	}
}
