package cli

// run delegates the opening to the spawn preparation, so the retired role
// refuses there too: exit 2 with the shared retirement diagnostic, before
// any transport call and before any roster row. The pane, the roster and
// every task marker keep their exact state.

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/djalmajr/soho/internal/platform"
	"github.com/djalmajr/soho/internal/testutil/fakecli"
)

func TestRunRetiredRoleRefused(t *testing.T) {
	f := newReleaseFixture(t, "idle", "")
	setReopenRules(t, f)
	rosterPath := filepath.Join(f.state, "agents.tsv")
	raw, err := os.ReadFile(rosterPath)
	if err != nil {
		t.Fatal(err)
	}
	oldOut, oldErr := platform.Stdout, platform.Stderr
	var out, stderr strings.Builder
	platform.Stdout, platform.Stderr = &out, &stderr
	code := Run([]string{"run", "sub-orchestrator", "brief.md"}, f.env)
	platform.Stdout, platform.Stderr = oldOut, oldErr
	calls, err := fakecli.ReadCallsForConfig(f.configFile)
	if err != nil && !os.IsNotExist(err) {
		t.Fatal(err)
	}
	if code != 2 {
		t.Fatalf("exit=%d stdout=%q stderr=%q", code, out.String(), stderr.String())
	}
	want := "role 'sub-orchestrator' is retired: the orchestrator plans and runs the team itself; existing roster rows stay readable for status, collect and release"
	if !strings.Contains(stderr.String(), want) {
		t.Fatalf("the refusal lacks the shared diagnostic %q: %q", want, stderr.String())
	}
	if len(calls) != 0 {
		t.Fatalf("the refusal touched the transport: %#v", calls)
	}
	if after, err := os.ReadFile(rosterPath); err != nil || string(after) != string(raw) {
		t.Fatalf("the refusal changed the roster: %q err=%v", after, err)
	}
}
