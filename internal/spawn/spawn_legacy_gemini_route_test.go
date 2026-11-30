package spawn

import (
	"testing"

	"github.com/djalmajr/soho/internal/backend"
	"github.com/djalmajr/soho/internal/platform"
	"github.com/djalmajr/soho/internal/workerexit"
)

// TestPrepareLegacyGeminiLauncherRoutingGuards is the routing guard that only
// a fresh gemini pane on the legacy transport enters the legacy Gemini
// launcher preparation, and it must hold on every platform. The early return
// happens at the entry of prepareLegacyGeminiLauncher, before any trusted
// Unix primitive is reached, so it runs ungated while the preparation,
// bind and discard paths stay gated in spawn_legacy_gemini_test.go
// (//go:build (darwin && !ios) || (linux && !android)). The fixtures keep
// gemini unresolvable on purpose: a regressed guard refuses through
// DieFriction, whose panic fails the subtest even on a platform where the
// supported preparation cannot run.
func TestPrepareLegacyGeminiLauncherRoutingGuards(t *testing.T) {
	env := platform.Env{"PATH": t.TempDir(), "HERDR_WORKSPACE_ID": "ws"}
	svc := backend.New(env)
	state := t.TempDir()

	t.Run("another kind", func(t *testing.T) {
		other := &spawnOptions{kind: "grok", registryDir: state}
		otherEnv := env.Clone()
		prepareLegacyGeminiLauncher(other, env, otherEnv, svc)
		if other.legacyGemini != nil || otherEnv.Get(workerexit.LegacyGeminiLauncherEnv) != "" {
			t.Fatal("launcher leaked into another kind")
		}
	})

	t.Run("a user-supplied pane", func(t *testing.T) {
		given := &spawnOptions{kind: "gemini", registryDir: state, pane: "w1:p9"}
		givenEnv := env.Clone()
		prepareLegacyGeminiLauncher(given, env, givenEnv, svc)
		if given.legacyGemini != nil || givenEnv.Get(workerexit.LegacyGeminiLauncherEnv) != "" {
			t.Fatal("launcher leaked into a user-supplied pane")
		}
	})

	t.Run("transport=hc", func(t *testing.T) {
		hc := platform.Env{"PATH": t.TempDir(), "SOHO_TRANSPORT": "hc"}
		hcOpts := &spawnOptions{kind: "gemini", registryDir: state}
		hcEnv := hc.Clone()
		prepareLegacyGeminiLauncher(hcOpts, hc, hcEnv, backend.New(hc))
		if hcOpts.legacyGemini != nil {
			t.Fatal("legacy launcher prepared under transport=hc")
		}
	})
}
