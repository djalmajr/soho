package cli

// The retired sub-orchestrator roster row no longer qualifies the caller as
// the orchestrator: collaborate start decides on the registered orchestrator
// name alone. The worker-row refusal keeps its place, and a caller whose
// terminal carries the orchestrator name is still admitted with the old row
// present. The row itself stays readable for status, collect and release.

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/djalmajr/soho/internal/core"
)

func collaborateStateDir(t *testing.T, f *copiesFixture) string {
	t.Helper()
	ctx := core.LoadConfig(f.env, f.repo)
	return core.StateDirPath(&ctx, f.env, f.repo)
}

func TestCollaborateSubOrchestratorRowNoLongerQualifies(t *testing.T) {
	f, brief := collaborationFixtureWithCaller(t, false, "sub-orch")
	sd := collaborateStateDir(t, f)
	core.RosterAppend(sd, []string{"sub-orch", "ws:p0", "codex", "sub-orchestrator", "openai", "0", f.repo, "sub-start", "gpt-5.4", "ask", "sub-orchestrator", ""})
	code, out, stderr := f.run(t, f.env, "collaborate", "start", "author", "reviewer", "--brief", brief)
	want := "current pane is not the registered orchestrator"
	if code != 2 || !strings.Contains(stderr, want) {
		t.Fatalf("exit=%d out=%q stderr=%q, want exit 2 with %q", code, out, stderr, want)
	}
	if entries, err := os.ReadDir(filepath.Join(sd, "collaboration")); err == nil && len(entries) != 0 {
		t.Fatalf("the refusal created an assignment: %v", entries)
	}
}

func TestCollaborateOrchestratorNameRouteStillAdmitsWithRetiredRow(t *testing.T) {
	// Control: the registered orchestrator name is still the admission
	// route, even with the old row present on the caller pane.
	f, brief := collaborationFixtureWithCaller(t, false, "orchestrator")
	sd := collaborateStateDir(t, f)
	core.RosterAppend(sd, []string{"sub-orch", "ws:p0", "codex", "sub-orchestrator", "openai", "0", f.repo, "sub-start", "gpt-5.4", "ask", "sub-orchestrator", ""})
	a := startCollaboration(t, f, brief)
	if a.ID == "" {
		t.Fatalf("the name route did not admit the caller: %+v", a)
	}
}

func TestCollaborateWorkerRowStillRefuses(t *testing.T) {
	// Control: a row of any active role on the caller pane keeps the
	// ordinary worker refusal.
	f, brief := collaborationFixtureWithCaller(t, false, "orchestrator")
	sd := collaborateStateDir(t, f)
	core.RosterAppend(sd, []string{"worky", "ws:p0", "codex", "implementer", "openai", "0", f.repo, "work-start", "gpt-5.4", "ask", "implementer", "build"})
	code, out, stderr := f.run(t, f.env, "collaborate", "start", "author", "reviewer", "--brief", brief)
	want := "operation belongs to the orchestrator, not a worker"
	if code != 2 || !strings.Contains(stderr, want) {
		t.Fatalf("exit=%d out=%q stderr=%q, want exit 2 with %q", code, out, stderr, want)
	}
}
