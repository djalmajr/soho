package hcbackend

import (
	"bytes"
	"context"
	"path/filepath"
	"runtime"
	"strings"
	"testing"

	"github.com/djalmajr/soho/internal/platform"
	"github.com/djalmajr/soho/internal/testutil/fakecli"
	"github.com/djalmajr/soho/internal/transport"
)

// SOH-757 (native arm): the hooks_off warning dedupe keys on the
// (agent name, value) pair, so a second agent carrying the same
// value on the same backend instance warns once for itself. The
// value-only mutant (keying on the value alone) suppresses the
// second agent's warning and fails here.
func TestSoh757HooksOffWarningOncePerAgentNameSameValue(t *testing.T) {
	// Mirror TestSoh749HooksOffWarningOncePerNameValuePerInstance: an
	// empty bin dir leaves `env` unresolvable, so both starts take
	// the plain command and warn.
	dir := filepath.Join(t.TempDir(), "bin")
	env, conn, _ := startEnv(t, []fakecli.Rule{
		{Argv: []string{"get", "t7", "--json"}, Stdout: startReadyIdle},
	})
	env["PATH"] = dir + string(filepath.ListSeparator) + env["PATH"]
	if runtime.GOOS == "windows" {
		env["PATHEXT"] = ".exe"
	}
	var stderr bytes.Buffer
	previous := platform.Stderr
	platform.Stderr = &stderr
	t.Cleanup(func() { platform.Stderr = previous })
	b := newBackend(env, conn)
	start := func(name string) {
		t.Helper()
		req := transport.Start{Name: name, Kind: "claude", Timeout: "3000", Args: []string{"--model", "m"}, HooksOff: "checklist"}
		if rep := b.Start(context.Background(), req, transport.Call{}); rep.Err != nil || !rep.Valid {
			t.Fatalf("Start %s = %+v, want ready (stderr=%q)", name, rep, stderr.String())
		}
	}

	start("w7")
	if n := strings.Count(stderr.String(), "worker.hooks_off=checklist"); n != 1 {
		t.Fatalf("warning lines after w7/checklist = %d, want 1: stderr=%q", n, stderr.String())
	}
	if !strings.Contains(stderr.String(), "SOHO_HOOKS_OFF is not set for 'w7'") {
		t.Fatalf("warning for w7 missing its name: stderr=%q", stderr.String())
	}
	// Same value, different agent name: the warning fires again.
	start("w8")
	if n := strings.Count(stderr.String(), "worker.hooks_off=checklist"); n != 2 {
		t.Fatalf("warning lines after w8/checklist = %d, want 2: stderr=%q (dedupe keys on the (name, value) pair)", n, stderr.String())
	}
	if !strings.Contains(stderr.String(), "SOHO_HOOKS_OFF is not set for 'w8'") {
		t.Fatalf("warning for w8 missing its name: stderr=%q", stderr.String())
	}
	// The original pair still dedupes on the same instance.
	start("w7")
	if n := strings.Count(stderr.String(), "worker.hooks_off=checklist"); n != 2 {
		t.Fatalf("warning lines after repeated w7/checklist = %d, want 2: stderr=%q", n, stderr.String())
	}
}
