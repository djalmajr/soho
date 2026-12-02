package core

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/djalmajr/soho/internal/testutil"
	"github.com/djalmajr/soho/internal/testutil/fakecli"
)

func TestModelCapRehearsalKeepsSiblingLaneSettings(t *testing.T) {
	env, repo := fixture(t)
	stateRoot := env.Get("SOHO_DIR")
	delete(env, "SOHO_DIR")
	env["SOHO_STATE_DIR"] = stateRoot
	write(t, filepath.Join(repo, ".agents", "soho.conf"), "lanes=on\nlane.build.roles=implementer\n")
	bin := t.TempDir()
	if _, err := fakecli.Install(t, bin, "herdr", []fakecli.Rule{
		{Argv: []string{"agent", "get", "sibling"}, Stdout: `{"result":{"agent":{"agent_status":"working"}}}`},
		{Argv: []string{"agent", "get", "sibling-excluded"}, Stdout: `{"result":{"agent":{"agent_status":"working"}}}`},
	}); err != nil {
		t.Fatal(err)
	}
	testutil.MergeEnv(env, fakecli.Env(testutil.CleanEnv(t), bin))
	env["PATH"] = bin + string(os.PathListSeparator) + env["PATH"]
	write(t, filepath.Join(stateRoot, "sibling", "session.conf"), "lanes=off\n")
	row := strings.Split(modelCountRow("sibling", "m1"), "\t")
	row[3] = "unassigned-test-role"
	row[6] = repo
	write(t, filepath.Join(stateRoot, "sibling", "agents.tsv"), strings.Join(row, "\t")+"\n")
	write(t, filepath.Join(stateRoot, "sibling-strict", "session.conf"), "lane.build.roles=reviewer\n")
	strictRow := strings.Split(modelCountRow("sibling-excluded", "m2"), "\t")
	strictRow[6] = repo
	write(t, filepath.Join(stateRoot, "sibling-strict", "agents.tsv"), strings.Join(strictRow, "\t")+"\n")
	ctx := LoadConfig(env, repo)
	sibling, err := LoadReadOnlyConfig(env, repo, "sibling", UserSelection{})
	if err != nil || sibling.StateDir != filepath.Join(stateRoot, "sibling") {
		t.Fatalf("sibling identity: %q, %v", sibling.StateDir, err)
	}
	if RosterRoleAdmitted(&ctx, env, repo, row[3]) || !RosterRoleAdmitted(&sibling.Config, env, repo, row[3]) {
		t.Fatal("fixture must admit the sibling worker only in its own session")
	}
	strict, err := LoadReadOnlyConfig(env, repo, "sibling-strict", UserSelection{})
	if err != nil || strict.StateDir != filepath.Join(stateRoot, "sibling-strict") {
		t.Fatalf("strict sibling identity: %q, %v", strict.StateDir, err)
	}
	if !RosterRoleAdmitted(&ctx, env, repo, strictRow[3]) || RosterRoleAdmitted(&strict.Config, env, repo, strictRow[3]) {
		t.Fatal("fixture must admit the second role in the caller and exclude it in its own session")
	}
	if counts := LiveModelCounts(&ctx, env, repo); counts["m1"] != 1 || counts["m2"] != 0 {
		t.Fatalf("model counts = %#v; want m1=1 from sibling with lanes off and m2=0 from sibling with restricted lanes", counts)
	}
}
