package cli

// An old roster row of the retired sub-orchestrator role cannot reopen: the
// row's role is the spawn's own role argument and reopen carries no --role
// override, so the reopen is refused before the release half closes
// anything. The pane, the roster row and every task marker keep their exact
// state, and the refusal carries the shared retirement diagnostic.

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestReopenRetiredRoleRowRefusesBeforeRelease(t *testing.T) {
	f := newReopenFixture(t, "idle")
	// The row keeps an active kind: the refusal is role-driven, not
	// kind-driven.
	row := strings.Join([]string{"worker", "p-worker", "grok", "sub-orchestrator", "xai", "1", f.cwd, "now", "", "ask", "sub-orchestrator", "build", "", "", "high"}, "\t")
	if err := os.WriteFile(filepath.Join(f.state, "agents.tsv"), []byte("# header\n"+row+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	setReopenRules(t, f)
	rosterPath := filepath.Join(f.state, "agents.tsv")
	raw, err := os.ReadFile(rosterPath)
	if err != nil {
		t.Fatal(err)
	}
	run := f.reopen(t, "worker")
	want := "reopen: role 'sub-orchestrator' is retired: the orchestrator plans and runs the team itself; existing roster rows stay readable for status, collect and release"
	if run.code != 2 || !strings.Contains(run.stderr, want) {
		t.Fatalf("exit=%d stderr=%q, want exit 2 with %q", run.code, run.stderr, want)
	}
	if len(run.calls) != 0 {
		t.Fatalf("the refusal touched the transport: %#v", run.calls)
	}
	if after, err := os.ReadFile(rosterPath); err != nil || string(after) != string(raw) {
		t.Fatalf("the refusal changed the roster: %q err=%v", after, err)
	}
}
