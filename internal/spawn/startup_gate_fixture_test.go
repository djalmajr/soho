package spawn

// Shared fixtures for the startup-screen gate tests. The retired Cursor
// startup gate left with the kind in 0.5.0; Agy's sign-in selector is the
// reuse/start gate that remains, and the platform seam helper serves every
// test that simulates a host platform.

import (
	"strings"
	"testing"

	"github.com/djalmajr/soho/internal/startup"
	"github.com/djalmajr/soho/internal/testutil/fakecli"
)

// setStartupPlatform points the shared gate at a simulated platform for
// the duration of the test (the production code uses platform.Current).
func setStartupPlatform(t *testing.T, goos string) {
	t.Helper()
	old := startup.CurrentPlatform
	startup.CurrentPlatform = func() string { return goos }
	t.Cleanup(func() { startup.CurrentPlatform = old })
}

const agyIdleState = `{"result":{"agent":{"agent_status":"idle"}}}`

// agySignInScreen is the verified Antigravity CLI sign-in selector: a
// blocked, not-signed-in start (startup.EvaluateAgyLogin).
const agySignInScreen = "Welcome to the Antigravity CLI. You are currently not signed in.\n" +
	"Select login method:\n" +
	"> 1. Google OAuth\n"

// agyReuseRow records a reusable agy worker row in the fixture's cwd, so
// these tests reach the reused-session startup checks. The effort matches
// what the fresh request carries after the agy ceiling, so the planner
// reuses the row instead of starting a replacement.
func agyReuseRow(name, wdir string) string {
	return strings.Join([]string{name, "p-" + name, "agy", "implementer", "google", "1", wdir, "now", "", "auto", "implementer", "", "", "", "high"}, "\t")
}

// agyReuseFixture registers a reusable agy worker whose visible screen
// reads as `screen`, with the legacy transport so the Agy gate runs.
func agyReuseFixture(t *testing.T, screen string) spawnFixture {
	t.Helper()
	rules := []fakecli.Rule{
		{Argv: []string{"agent", "get", "implementer"}, Stdout: agyIdleState},
		{Argv: []string{"agent", "read", "implementer", "--source", "visible"}, Stdout: screen},
	}
	f := newSpawnFixture(t, append(rules, freshSpawnRules()...))
	configureSpawnFixture(t, &f)
	f.env["SOHO_WAIT_POLL_MS"] = "50"
	f.roster(t, agyReuseRow("implementer", f.cwd))
	return f
}
