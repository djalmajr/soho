package inventory

import (
	"path/filepath"
	"testing"

	"github.com/djalmajr/soho/internal/testutil/fakecli"
)

// A roster row of a retired kind stays inspectable: the inventory keeps it
// as a known-kind worker with its identity and state, not as an
// unregistered terminal, so the operator can decide to release it or
// reopen it onto an active kind.
func TestInventoryCollectKeepsRetiredKindRow(t *testing.T) {
	env, fixture, home := inventoryFixture(t)
	repo := filepath.Join(fixture, "repo")
	gitRepo(t, home, repo, filepath.Join(fixture, "work"))
	canon := canonical(t, repo)
	writeFile(t, filepath.Join(repo, ".agents", "soho.conf"), "inventory=show\ninventory_name=acme/web\n")
	writeState(t, canon, "ws1",
		"# roster\n"+
			rosterRow("legacy", "p2", "cursor", "implementer", startedStamp(), "", "")+"\n",
		map[string]any{
			"schema": 1, "project_root": canon, "session_id": "ws1",
			"terminal": "p1", "name": "orchestrator", "kind": "claude",
			"started_ms": int64(1793372400000), "task": "Keep watching the legacy worker",
		},
		nil,
		nil,
	)
	rules := []fakecli.Rule{
		herdrList(t,
			herdrAgentEntry("orchestrator", "p1", "claude", "ws1", canon),
			herdrAgentEntry("legacy", "p2", "cursor", "ws1", canon),
		),
		herdrGet("orchestrator", "working"),
		herdrReadVisible("orchestrator", "planning the next move\n"),
		herdrGet("legacy", "idle"),
		fakecli.Rule{Argv: []string{"agent", "read", "legacy", "--source", "visible", "--lines", "20"}, Stdout: "waiting\n"},
		fakecli.Rule{Argv: []string{"agent", "read", "legacy", "--source", "recent-unwrapped", "--lines", "40"}, Stdout: "waiting\n"},
	}
	fakeEnv, _ := withFakeHerdr(t, env, rules)
	doc, err := collect(t, fakeEnv, 1793376000000)
	if err != nil {
		t.Fatalf("Collect: %v", err)
	}
	if len(doc.Projects) != 1 || len(doc.Projects[0].Sessions) != 1 {
		t.Fatalf("document = %+v, want the one project and session", doc)
	}
	var legacy *Agent
	for i, agent := range doc.Projects[0].Sessions[0].Agents {
		if agent.Name == "legacy" {
			legacy = &doc.Projects[0].Sessions[0].Agents[i]
		}
	}
	if legacy == nil {
		t.Fatalf("the retired-kind row left the inventory: %+v", doc.Projects[0].Sessions[0].Agents)
	}
	if legacy.Kind != "cursor" || legacy.Terminal != "p2" || legacy.Role != "implementer" {
		t.Fatalf("retired row identity = %+v, want the roster binding kept", legacy)
	}
}
