package setup

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/djalmajr/soho/internal/platform"
	"github.com/djalmajr/soho/internal/testutil/fakecli"
)

func probeQuotaEnv(t *testing.T, stdout string) platform.Env {
	t.Helper()
	bin := t.TempDir()
	if _, err := fakecli.Install(t, bin, "claude", []fakecli.Rule{{Argv: []string{"-p", ProbePrompt}, Stdout: stdout}}); err != nil {
		t.Fatal(err)
	}
	env := fakeEnv(t, bin)
	env["SOHO_SKILL_DIR"] = filepath.Join("..", "..", "skills", "soho")
	return env
}

// SOH-657 E3/E4: a fake CLI that prints the free-tier quota text and
// exits 0 still probes `quota` (the detector runs before the exit-code
// check); the plain OK control stays `ready`.
func TestProbeFreeTierQuotaExitZero(t *testing.T) {
	env := probeQuotaEnv(t, "Free usage limit reached. Upgrade to continue.\n")
	got := probeOne(nil, "claude", "", "configured", 3, env, os.TempDir())
	if got.Status != "quota" || got.Cause != "quota exhausted" {
		t.Fatalf("probe=%+v, want quota/quota exhausted", got)
	}
}

func TestProbeFreeTierOKControlReady(t *testing.T) {
	env := probeQuotaEnv(t, "ok\n")
	got := probeOne(nil, "claude", "", "configured", 3, env, os.TempDir())
	if got.Status != "ready" || got.Cause != "" {
		t.Fatalf("probe=%+v, want ready with no cause", got)
	}
}
