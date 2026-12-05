package core

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/djalmajr/soho/internal/testutil"
	"github.com/djalmajr/soho/internal/testutil/fakecli"
)

func TestModelCapRehearsalExcludesUnassignedWorker(t *testing.T) {
	env, repo := fixture(t)
	env["SOHO_LANES"] = "on"
	env["SOHO_LANE_BUILD_ROLES"] = "implementer"
	bin := t.TempDir()
	rules := []fakecli.Rule{
		{Argv: []string{"agent", "get", "eligible"}, Stdout: `{"result":{"agent":{"agent_status":"working"}}}`},
		{Argv: []string{"agent", "get", "excluded"}, Stdout: `{"result":{"agent":{"agent_status":"working"}}}`},
		{Argv: []string{"agent", "get", "alien"}, Stdout: `{"result":{"agent":{"agent_status":"working"}}}`},
		{Argv: []string{"agent", "get", "sub"}, Stdout: `{"result":{"agent":{"agent_status":"working"}}}`},
		{Argv: []string{"agent", "get", "wt"}, Stdout: `{"result":{"agent":{"agent_status":"working"}}}`},
		{Argv: []string{"agent", "get", "rel"}, Stdout: `{"result":{"agent":{"agent_status":"working"}}}`},
	}
	if _, err := fakecli.Install(t, bin, "herdr", rules); err != nil {
		t.Fatal(err)
	}
	testutil.MergeEnv(env, fakecli.Env(testutil.CleanEnv(t), bin))
	env["PATH"] = bin + string(os.PathListSeparator) + env["PATH"]
	workspace := filepath.Join(env.Get("SOHO_DIR"), "ws")
	if err := os.MkdirAll(workspace, 0o700); err != nil {
		t.Fatal(err)
	}
	row := func(name, role string) string {
		fields := strings.Split(modelCountRow(name, "m1"), "\t")
		fields[3] = role
		fields[6] = repo
		return strings.Join(fields, "\t")
	}
	data := row("eligible", "implementer") + "\n" + row("excluded", "documenter") + "\n"
	// A dedicated local role retains its own name instead of using a legacy
	// alias, so the documenter has no lane in this project.
	roles := filepath.Join(repo, ".agents", "soho-roles")
	if err := os.MkdirAll(roles, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(roles, "documenter.md"), []byte("# Test role\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(workspace, "agents.tsv"), []byte(data), 0o600); err != nil {
		t.Fatal(err)
	}
	ctx := LoadConfig(env, repo)
	if !RosterRoleAdmitted(&ctx, env, repo, "implementer") || RosterRoleAdmitted(&ctx, env, repo, "documenter") {
		t.Fatal("fixture did not admit only the implementer")
	}
	if got := LiveModelCounts(&ctx, env, repo); got["m1"] != 1 {
		t.Fatalf("live model counts = %#v; want m1=1 from the lane-admitted worker", got)
	}
	// The scope guards, on the real row shapes: a subdirectory and a linked
	// worktree of the same repository canonicalize to this project and drop
	// their unassigned rows; a foreign working directory and a relative
	// recorded cwd cannot verify identity and keep the legacy count; and
	// lanes=off counts every row again.
	root := filepath.Dir(repo)
	git := func(args ...string) {
		t.Helper()
		cmd := exec.Command("git", args...)
		cmd.Dir = repo
		cmd.Env = append(testutil.CleanEnv(t), "GIT_CONFIG_GLOBAL="+os.DevNull, "GIT_CONFIG_SYSTEM="+os.DevNull)
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("git %v: %s: %v", args, out, err)
		}
	}
	if err := os.MkdirAll(filepath.Join(repo, "sub"), 0o700); err != nil {
		t.Fatal(err)
	}
	git("config", "user.email", "t@example.invalid")
	git("config", "user.name", "Fixture")
	git("config", "commit.gpgsign", "false")
	git("add", "-A")
	git("commit", "-q", "-m", "seed")
	wt := filepath.Join(root, "wt")
	git("worktree", "add", "-q", "--detach", wt, "HEAD")
	for _, adjust := range []struct {
		name, cwd string
	}{
		{"alien", filepath.Join(env.Get("SOHO_DIR"), "elsewhere")},
		{"sub", filepath.Join(repo, "sub")},
		{"wt", wt},
		{"rel", "."},
	} {
		fields := strings.Split(row(adjust.name, "documenter"), "\t")
		fields[6] = adjust.cwd
		data += strings.Join(fields, "\t") + "\n"
	}
	if err := os.WriteFile(filepath.Join(workspace, "agents.tsv"), []byte(data), 0o600); err != nil {
		t.Fatal(err)
	}
	if got := LiveModelCounts(&ctx, env, repo); got["m1"] != 3 {
		t.Fatalf("live model counts = %#v; want eligible, alien and rel: the subdirectory and worktree rows belong and drop", got)
	}
	off := env.Clone()
	off["SOHO_LANES"] = "off"
	if got := LiveModelCounts(&ctx, off, repo); got["m1"] != 6 {
		t.Fatalf("lanes=off counts = %#v; want the legacy count of every row", got)
	}
}
