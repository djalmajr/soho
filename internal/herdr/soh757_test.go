package herdr

import (
	"context"
	"strings"
	"testing"

	"github.com/djalmajr/soho/internal/platform"
	"github.com/djalmajr/soho/internal/testutil/fakecli"
	"github.com/djalmajr/soho/internal/transport"
)

// SOH-757 (legacy arm): the hooks_off warning dedupe keys on the
// (agent name, value) pair, so a second agent carrying the same
// value on the same backend instance warns once for itself. The
// value-only mutant (keying on the value alone) suppresses the
// second agent's warning and fails here.
func TestSoh757HooksOffWarningOncePerAgentNameSameValue(t *testing.T) {
	root := t.TempDir()
	rule := func(name string) fakecli.Rule {
		return fakecli.Rule{
			Argv:   []string{"agent", "start", name, "--kind", "pi", "--pane", "p2", "--timeout", "120", "--", "-m", "fast"},
			Stdout: `{"result":{"started":true}}`,
		}
	}
	if _, err := fakecli.Install(t, root, "herdr", []fakecli.Rule{rule("worker"), rule("other")}); err != nil {
		t.Fatal(err)
	}
	env := platform.Env{}
	for _, entry := range fakecli.Env([]string{"HOME=" + root, "USERPROFILE=" + root, "XDG_CONFIG_HOME=" + root, "TMPDIR=" + root}, root) {
		k, v, _ := strings.Cut(entry, "=")
		env[k] = v
	}
	stderr := captureLegacyStderr(t)
	svc := New(env)
	start := func(name string) {
		t.Helper()
		req := transport.Start{Name: name, Kind: "pi", PaneID: "p2", Timeout: "120", Args: []string{"-m", "fast"}, HooksOff: "feedback"}
		if got := svc.Terminal.Start(context.Background(), req, transport.Call{}); !got.Valid || got.Err != nil {
			t.Fatalf("start %s = %+v, want ready (stderr=%q)", name, got, stderr.String())
		}
	}
	wantWarn := func(name string) string {
		return "soho: warning: spawn: worker.hooks_off=feedback is not applied on the legacy transport; SOHO_HOOKS_OFF is not set for '" + name + "'\n"
	}

	start("worker")
	if stderr.String() != wantWarn("worker") {
		t.Fatalf("stderr after worker/feedback = %q, want %q", stderr.String(), wantWarn("worker"))
	}
	// Same value, different agent name: the warning fires again.
	start("other")
	if want := wantWarn("worker") + wantWarn("other"); stderr.String() != want {
		t.Fatalf("stderr after other/feedback = %q, want %q (dedupe keys on the (name, value) pair)", stderr.String(), want)
	}
	// The original pair still dedupes on the same instance.
	start("worker")
	if n := strings.Count(stderr.String(), legacyHooksOffWarning); n != 2 {
		t.Fatalf("warning lines after repeated worker/feedback = %d, want 2: %q", n, stderr.String())
	}
}
