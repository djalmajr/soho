package cli

// The retired sub-orchestrator role: `soho role` refuses it with the shared
// retirement diagnostic (exit 2, the prefix pattern spawn, run and reopen
// use), before any role file resolution, and no listing offers it again —
// with lanes on, with lanes=off and as the plugin's JSON read.

import (
	"strings"
	"testing"

	"github.com/djalmajr/soho/internal/core"
)

func TestRoleRefusesTheRetiredSubOrchestrator(t *testing.T) {
	env, cwd := tm6CLIEnv(t)
	code, out, stderr := runIn(t, []string{"role", "sub-orchestrator"}, env, cwd)
	want := "soho: role: " + core.RetiredRoleMessage("sub-orchestrator") + "\n"
	if code != 2 || stderr != want || out != "" {
		t.Fatalf("code=%d stderr=%q out=%q; want exit 2, stderr %q, empty stdout", code, stderr, out, want)
	}
	// The control: an active role keeps answering as before, and the refusal
	// is not an "unknown role" (exit 3).
	code, out, stderr = runIn(t, []string{"role", "implementer"}, env, cwd)
	if code != 0 || stderr != "" || !strings.Contains(out, `"name": "implementer"`) {
		t.Fatalf("implementer: code=%d stderr=%q out=%q", code, stderr, out)
	}
}

func TestRolesNeverListsTheRetiredRole(t *testing.T) {
	for _, lanes := range []string{"", "off"} {
		env, cwd := tm6CLIEnv(t)
		if lanes != "" {
			env["SOHO_LANES"] = lanes
		}
		code, out, stderr := runIn(t, []string{"roles"}, env, cwd)
		if code != 0 || stderr != "" {
			t.Fatalf("roles lanes=%q: code=%d stderr=%q", lanes, code, stderr)
		}
		if strings.Contains(out, "sub-orchestrator") {
			t.Errorf("roles lanes=%q lists the retired role:\n%s", lanes, out)
		}
		code, out, stderr = runIn(t, []string{"roles", "--json"}, env, cwd)
		if code != 0 || stderr != "" {
			t.Fatalf("roles --json lanes=%q: code=%d stderr=%q", lanes, code, stderr)
		}
		if strings.Contains(out, "sub-orchestrator") {
			t.Errorf("roles --json lanes=%q lists the retired role:\n%s", lanes, out)
		}
	}
	// The control: the listing still carries the active roles in both modes.
	for _, lanes := range []string{"", "off"} {
		env, cwd := tm6CLIEnv(t)
		if lanes != "" {
			env["SOHO_LANES"] = lanes
		}
		code, out, stderr := runIn(t, []string{"roles"}, env, cwd)
		if code != 0 || stderr != "" || !strings.Contains(out, "implementer") {
			t.Fatalf("roles lanes=%q lost implementer: code=%d stderr=%q", lanes, code, stderr)
		}
	}
}
