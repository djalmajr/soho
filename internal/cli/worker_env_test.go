package cli

// SOH-860 correction round 1: the consumer sweep of the worker.env family.
// These tests run the real commands through Run (runIn) and the real job
// team loader: a reserved worker.env name is refused by ConfigKeyOk before
// any consumer can print a value — config get, session set (core side, see
// internal/core/worker_env_test.go), the team file validation and the setup
// plan — and the reopen flow refuses a jailed replacement whose family the
// jail admission rejects before it closes the old worker.

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/djalmajr/soho/internal/job"
	"github.com/djalmajr/soho/internal/platform"
)

// TestWorkerEnvConfigGetRefusesReservedName is F3's config-get side: with
// the value present in the environment layer, `config get worker.env.PATH`
// is refused with exit 2 and never prints it — the key gate refuses the
// family's reserved name before the value is read.
func TestWorkerEnvConfigGetRefusesReservedName(t *testing.T) {
	// Mutations: admitting the reserved name at the key gate prints the
	// effective value with exit 0.
	env, cwd := tm9CommandFixture(t)
	const secret = "FAKE-get-secret"
	env["SOHO_WORKER_ENV_PATH"] = secret
	code, out, errOut := runIn(t, []string{"config", "get", "worker.env.PATH"}, env, cwd)
	if code != 2 {
		t.Fatalf("config get exit = %d, want 2; stdout=%q stderr=%q", code, out, errOut)
	}
	if strings.Contains(out, secret) || strings.Contains(errOut, secret) {
		t.Fatalf("config get printed the reserved value: stdout=%q stderr=%q", out, errOut)
	}
}

// TestWorkerEnvSetupPlanRefusesReservedName is F3's setup-plan side:
// `setup --plan --set worker.env.PATH <value>` is refused with exit 2 and
// the message names the key, never the supplied value.
func TestWorkerEnvSetupPlanRefusesReservedName(t *testing.T) {
	env, cwd := tm9CommandFixture(t)
	const secret = "FAKE-setup-secret"
	code, out, errOut := runIn(t, []string{"setup", "--plan", "--set", "worker.env.PATH", secret}, env, cwd)
	if code != 2 {
		t.Fatalf("setup --plan exit = %d, want 2; stdout=%q stderr=%q", code, out, errOut)
	}
	if strings.Contains(out, secret) || strings.Contains(errOut, secret) {
		t.Fatalf("setup --plan printed the supplied value: stdout=%q stderr=%q", out, errOut)
	}
	if !strings.Contains(errOut, "worker.env.PATH") {
		t.Fatalf("setup --plan refusal does not name the key: %q", errOut)
	}
}

// TestWorkerEnvTeamFileRefusesReservedName is F3's team side: a team file
// carrying worker.env.PATH is refused by the team loader with an error that
// names the key and never the supplied value.
func TestWorkerEnvTeamFileRefusesReservedName(t *testing.T) {
	root := t.TempDir()
	home := filepath.Join(root, "home")
	repo := filepath.Join(root, "repo")
	conf := filepath.Join(root, "conf")
	// The team file lands where the loader looks: the user config directory's
	// teams/ tree (platform.UserConfigPath under XDG_CONFIG_HOME).
	for _, dir := range []string{filepath.Join(conf, "soho", "teams", "org"), repo, home} {
		if err := os.MkdirAll(dir, 0o700); err != nil {
			t.Fatal(err)
		}
	}
	const secret = "FAKE-team-secret"
	teamFile := filepath.Join(conf, "soho", "teams", "org", "repo.conf")
	if err := os.WriteFile(teamFile, []byte("worker.env.PATH="+secret+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	env := platform.Env{"HOME": home, "XDG_CONFIG_HOME": filepath.Join(root, "conf"), "PATH": ""}
	_, err := job.ResolveTeam("darwin", env, repo, "org", "repo", nil)
	if err == nil {
		t.Fatal("team reserved value was accepted")
	}
	if strings.Contains(err.Error(), secret) {
		t.Fatalf("team refusal printed the supplied value: %q", err)
	}
	if !strings.Contains(err.Error(), "worker.env.PATH") {
		t.Fatalf("team refusal does not name the key: %q", err)
	}
}

// TestWorkerEnvReopenJailRefusesBeforeClosing is F1's reopen side: reopening
// a jailed worker whose family pre-empts the session directory refuses with
// the preflight's exit-2 message before the old worker is closed and before
// any reports/<name> staging — the release verbs never reach the fake Core.
func TestWorkerEnvReopenJailRefusesBeforeClosing(t *testing.T) {
	f := newReopenHcFixture(t)
	session := filepath.Join(f.root, "session")
	jailRow(t, f, session, "ai-jail:v1:"+session)
	installReopenJailTool(t, f, reopenJailCapabilitiesOK)
	other := filepath.Join(f.root, "other-session")
	f.env["SOHO_WORKER_ENV_CLAUDE_CONFIG_DIR"] = other
	if err := os.MkdirAll(other, 0o700); err != nil {
		t.Fatal(err)
	}
	project := filepath.Join(f.cwd, ".agents")
	if err := os.MkdirAll(project, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(project, "soho.conf"), []byte("worker.env.CLAUDE_CONFIG_DIR="+other+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	code, _, stderr := f.run(t, "reopen", "worker")
	if code == 0 {
		t.Errorf("reopen unexpectedly succeeded: %s", stderr)
	}
	if code != 2 {
		t.Errorf("reopen exit = %d, want the preflight refusal 2: %s", code, stderr)
	}
	verbs := reopenHcVerbLog(t, f)
	if strings.Contains(verbs, "kill t7 --json") || strings.Contains(verbs, "rm t7 --json") {
		t.Errorf("old worker was closed before the replacement refused: %s", verbs)
	}
	if _, err := os.Lstat(filepath.Join(f.sd, "reports", "worker")); err == nil {
		t.Errorf("report directory was staged before the replacement refused")
	} else if !os.IsNotExist(err) {
		t.Fatal(err)
	}
}
