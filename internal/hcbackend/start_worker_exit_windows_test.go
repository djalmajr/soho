//go:build windows

package hcbackend

import (
	"context"
	"testing"

	"github.com/djalmajr/soho/internal/transport"
)

// TestStartEnvDropRefusesUnsupportedOnWindows keeps the environment-removal
// fail-closed proof on Windows: platform.WorkerEnvExecSupported() is false
// there (internal/platform/worker_env_exec_other.go, //go:build
// !((darwin && !ios) || (linux && !android))), so Start refuses with the
// fixed unsupported diagnostic before any terminal exists and sends nothing.
func TestStartEnvDropRefusesUnsupportedOnWindows(t *testing.T) {
	env, conn, _ := startEnv(t, nil)
	start := transport.Start{
		Name:    "w7",
		Kind:    "claude",
		Args:    []string{"--model", "provider/model"},
		EnvDrop: []string{"HOME"},
	}
	b := newBackend(env, conn)
	rep := b.Start(context.Background(), start, transport.Call{})
	if rep.Err == nil || rep.Err.Kind != transport.FailureUnsupported ||
		rep.Err.Message != "environment removal requires a macOS or Linux Core host" {
		t.Fatalf("rep: %+v", rep)
	}
	if conn.getConnectCount() != 0 {
		t.Fatal("unsupported environment removal reached terminal.run")
	}
}
