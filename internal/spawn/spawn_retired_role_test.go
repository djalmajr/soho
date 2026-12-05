package spawn

// The retired sub-orchestrator role refuses a new opening at the earliest
// point of the spawn preparation: exit 2 with the shared retirement
// diagnostic, before the lane gate, the settings fallbacks, the caller gate,
// every transport call that could create a terminal, pane or agent, and
// every roster write. run delegates to the same preparation, and the reopen
// preflight runs through it before the release half closes anything. Existing
// roster rows stay readable: release and status keep working on them.

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/djalmajr/soho/internal/core"
)

const retiredRoleRefusal = "spawn: role 'sub-orchestrator' is retired: the orchestrator plans and runs the team itself; existing roster rows stay readable for status, collect and release"

func assertRetiredRoleRefusal(t *testing.T, f spawnFixture, args ...string) {
	t.Helper()
	rosterPath := filepath.Join(f.state, "ws", "agents.tsv")
	before, beforeErr := os.ReadFile(rosterPath)
	code, message, calls := runCmdSpawnExpectError(t, f, args)
	if code != 2 || message != retiredRoleRefusal {
		t.Fatalf("exit=%d message=%q, want exit 2 with the exact refusal %q", code, message, retiredRoleRefusal)
	}
	if len(calls) != 0 {
		t.Fatalf("the refusal touched the transport: %#v", calls)
	}
	after, afterErr := os.ReadFile(rosterPath)
	if beforeErr == nil {
		if afterErr != nil || string(after) != string(before) {
			t.Fatalf("the refusal changed the roster: %q err=%v", after, afterErr)
		}
	} else if !os.IsNotExist(afterErr) {
		t.Fatalf("the refusal created the roster: %q", after)
	}
}

func TestSpawnRetiredRoleRefusedBeforeAnyEffect(t *testing.T) {
	t.Run("lanes off refuses before any call or roster row", func(t *testing.T) {
		f := newSpawnFixture(t, freshSpawnRules())
		configureSpawnFixture(t, &f)
		assertRetiredRoleRefusal(t, f, "sub-orchestrator")
	})
	t.Run("a custom lane listing the role does not exempt it", func(t *testing.T) {
		// Before the retirement this combination passed the lane gate and
		// reached the transport; the refusal precedes the lane gate.
		f := newSpawnFixture(t, freshSpawnRules())
		configureSpawnFixture(t, &f)
		f.env["SOHO_LANES"] = "on"
		f.env["SOHO_LANE_PLANNERS_ROLES"] = "planner,sub-orchestrator,job-orchestrator"
		assertRetiredRoleRefusal(t, f, "sub-orchestrator")
	})
	t.Run("persisted role settings do not exempt it", func(t *testing.T) {
		f := newSpawnFixture(t, freshSpawnRules())
		configureSpawnFixture(t, &f)
		f.env["SOHO_LANES"] = "on"
		f.env["SOHO_LANE_PLANNERS_ROLES"] = "planner,sub-orchestrator,job-orchestrator"
		f.ctx.Entries["role_sub_orchestrator_kind"] = core.ConfigEntry{Value: "claude", Source: "project"}
		assertRetiredRoleRefusal(t, f, "sub-orchestrator")
	})
	t.Run("an active role on the same fixture still opens", func(t *testing.T) {
		// Control: the refusal is role-driven, not fixture noise.
		f := newSpawnFixture(t, freshSpawnRules())
		configureSpawnFixture(t, &f)
		code, stdout, stderr, _ := runCmdSpawn(t, f, []string{"worker"})
		if code != 0 {
			t.Fatalf("exit=%d stdout=%q stderr=%q", code, stdout, stderr)
		}
		if strings.Contains(stderr, "retired") {
			t.Fatalf("the active spawn mentions retirement: %q", stderr)
		}
		if roster, err := os.ReadFile(filepath.Join(f.state, "ws", "agents.tsv")); err != nil || !strings.Contains(string(roster), "\tworker\t") {
			t.Fatalf("roster=%q err=%v", roster, err)
		}
	})
}

func TestSpawnRetiredRoleAlternativeSpellingsKeepOrdinaryResolution(t *testing.T) {
	// The check adds no new normalization: alternative spellings resolve
	// like any other unknown name — the ordinary unknown-role refusal, not
	// the retirement diagnostic. These two spellings match no role file on
	// any filesystem (space and underscore differ from the hyphen).
	for _, spelling := range []string{"sub orchestrator", "sub_orchestrator"} {
		f := newSpawnFixture(t, freshSpawnRules())
		configureSpawnFixture(t, &f)
		code, message, _ := runCmdSpawnExpectError(t, f, []string{spelling})
		if code != 3 || !strings.Contains(message, "unknown role") || strings.Contains(message, "retired") {
			t.Fatalf("spelling=%q exit=%d message=%q, want the unknown-role refusal", spelling, code, message)
		}
	}
	// The case variant depends on the filesystem's case sensitivity (an
	// existing ordinary resolution this slice does not change); what the
	// retirement check guarantees is that it never draws the diagnostic.
	f := newSpawnFixture(t, freshSpawnRules())
	configureSpawnFixture(t, &f)
	_, message, _ := runCmdSpawnExpectError(t, f, []string{"Sub-Orchestrator"})
	if strings.Contains(message, "retired") {
		t.Fatalf("spelling=%q message=%q, want no retirement diagnostic", "Sub-Orchestrator", message)
	}
}
