package cli

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/djalmajr/soho/internal/platform"
)

// configDefaultsFixture is commandFixture with a skill directory that carries
// no config.defaults: the defaults layer sets nothing, so the keys below are
// unset in every layer and `config get` must print the consumer's own
// fallback from the defaults table (internal/core/config_defaults.go) — the
// value the consumer's Cfg call returns when no layer sets the key.
func configDefaultsFixture(t *testing.T) (platform.Env, string) {
	t.Helper()
	env, cwd := commandFixture(t)
	skill := filepath.Join(t.TempDir(), "soho")
	if err := os.MkdirAll(skill, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(skill, "SKILL.md"), []byte("# soho\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	env["SOHO_SKILL_DIR"] = skill
	return env, cwd
}

// TestConfigGetUpdateCheckPrintsTheConsumerDefault covers update_check: the
// passive update check stays on until a layer turns it off, exactly the
// fallback doctor reads (core.Cfg(ctx, "update_check", "on", env),
// internal/doctor/doctor.go:783).
func TestConfigGetUpdateCheckPrintsTheConsumerDefault(t *testing.T) {
	env, cwd := configDefaultsFixture(t)
	code, out, errOut := runIn(t, []string{"config", "get", "update_check"}, env, cwd)
	if code != 0 || out != "on\n" || errOut != "" {
		t.Fatalf("update_check unset: code=%d out=%q err=%q, want on", code, out, errOut)
	}
	writeConfigFile(t, filepath.Join(cwd, ".agents", "soho.conf"), "update_check=off\n")
	code, out, errOut = runIn(t, []string{"config", "get", "update_check"}, env, cwd)
	if code != 0 || out != "off\n" || errOut != "" {
		t.Fatalf("update_check project off: code=%d out=%q err=%q, want off", code, out, errOut)
	}
	env["SOHO_UPDATE_CHECK"] = "on"
	code, out, errOut = runIn(t, []string{"config", "get", "update_check"}, env, cwd)
	if code != 0 || out != "on\n" || errOut != "" {
		t.Fatalf("update_check env on: code=%d out=%q err=%q, want on", code, out, errOut)
	}
}

// TestConfigGetReuseWorkersPrintsTheConsumerDefault covers reuse_workers:
// an idle worker is reused until a layer turns it off, the fallback the
// roster and the spawn read (core.Cfg(ctx, "reuse_workers", "on", env),
// internal/cli/roster.go:227 and internal/spawn/spawn.go:1730).
func TestConfigGetReuseWorkersPrintsTheConsumerDefault(t *testing.T) {
	env, cwd := configDefaultsFixture(t)
	code, out, errOut := runIn(t, []string{"config", "get", "reuse_workers"}, env, cwd)
	if code != 0 || out != "on\n" || errOut != "" {
		t.Fatalf("reuse_workers unset: code=%d out=%q err=%q, want on", code, out, errOut)
	}
	writeConfigFile(t, filepath.Join(cwd, ".agents", "soho.conf"), "reuse_workers=off\n")
	code, out, errOut = runIn(t, []string{"config", "get", "reuse_workers"}, env, cwd)
	if code != 0 || out != "off\n" || errOut != "" {
		t.Fatalf("reuse_workers project off: code=%d out=%q err=%q, want off", code, out, errOut)
	}
	env["SOHO_REUSE_WORKERS"] = "on"
	code, out, errOut = runIn(t, []string{"config", "get", "reuse_workers"}, env, cwd)
	if code != 0 || out != "on\n" || errOut != "" {
		t.Fatalf("reuse_workers env on: code=%d out=%q err=%q, want on", code, out, errOut)
	}
}

// TestConfigGetMultiRolePrintsTheConsumerDefault covers multi_role: one
// worker may serve several roles until a layer turns it off, the fallback
// the roster and the spawn read (core.Cfg(ctx, "multi_role", "on", env),
// internal/cli/roster.go:228 and internal/spawn/spawn.go:790).
func TestConfigGetMultiRolePrintsTheConsumerDefault(t *testing.T) {
	env, cwd := configDefaultsFixture(t)
	code, out, errOut := runIn(t, []string{"config", "get", "multi_role"}, env, cwd)
	if code != 0 || out != "on\n" || errOut != "" {
		t.Fatalf("multi_role unset: code=%d out=%q err=%q, want on", code, out, errOut)
	}
	writeConfigFile(t, filepath.Join(cwd, ".agents", "soho.conf"), "multi_role=off\n")
	code, out, errOut = runIn(t, []string{"config", "get", "multi_role"}, env, cwd)
	if code != 0 || out != "off\n" || errOut != "" {
		t.Fatalf("multi_role project off: code=%d out=%q err=%q, want off", code, out, errOut)
	}
	env["SOHO_MULTI_ROLE"] = "on"
	code, out, errOut = runIn(t, []string{"config", "get", "multi_role"}, env, cwd)
	if code != 0 || out != "on\n" || errOut != "" {
		t.Fatalf("multi_role env on: code=%d out=%q err=%q, want on", code, out, errOut)
	}
}

// TestConfigGetReviewReachPrintsTheConsumerDefault covers review_reach: the
// settled-report advisory stays on and only "off" silences it (the fallback
// the wait reads, internal/wait/review_reach.go:100-110).
func TestConfigGetReviewReachPrintsTheConsumerDefault(t *testing.T) {
	env, cwd := configDefaultsFixture(t)
	code, out, errOut := runIn(t, []string{"config", "get", "review_reach"}, env, cwd)
	if code != 0 || out != "on\n" || errOut != "" {
		t.Fatalf("review_reach unset: code=%d out=%q err=%q, want on", code, out, errOut)
	}
	writeConfigFile(t, filepath.Join(cwd, ".agents", "soho.conf"), "review_reach=off\n")
	code, out, errOut = runIn(t, []string{"config", "get", "review_reach"}, env, cwd)
	if code != 0 || out != "off\n" || errOut != "" {
		t.Fatalf("review_reach project off: code=%d out=%q err=%q, want off", code, out, errOut)
	}
	env["SOHO_REVIEW_REACH"] = "on"
	code, out, errOut = runIn(t, []string{"config", "get", "review_reach"}, env, cwd)
	if code != 0 || out != "on\n" || errOut != "" {
		t.Fatalf("review_reach env on: code=%d out=%q err=%q, want on", code, out, errOut)
	}
}

// TestConfigGetAutoApprovePrintsTheConsumerDefault covers auto_approve: no
// dialog is answered automatically until a layer turns it on, the fallback
// the roster and the wait read (core.Cfg(ctx, "auto_approve", "off", env),
// internal/cli/roster.go:229 and internal/wait/wait.go:448).
func TestConfigGetAutoApprovePrintsTheConsumerDefault(t *testing.T) {
	env, cwd := configDefaultsFixture(t)
	code, out, errOut := runIn(t, []string{"config", "get", "auto_approve"}, env, cwd)
	if code != 0 || out != "off\n" || errOut != "" {
		t.Fatalf("auto_approve unset: code=%d out=%q err=%q, want off", code, out, errOut)
	}
	writeConfigFile(t, filepath.Join(cwd, ".agents", "soho.conf"), "auto_approve=on\n")
	code, out, errOut = runIn(t, []string{"config", "get", "auto_approve"}, env, cwd)
	if code != 0 || out != "on\n" || errOut != "" {
		// The file value must win over the table's off.
		t.Fatalf("auto_approve project on: code=%d out=%q err=%q, want on", code, out, errOut)
	}
	env["SOHO_AUTO_APPROVE"] = "off"
	code, out, errOut = runIn(t, []string{"config", "get", "auto_approve"}, env, cwd)
	if code != 0 || out != "off\n" || errOut != "" {
		t.Fatalf("auto_approve env off: code=%d out=%q err=%q, want off", code, out, errOut)
	}
}

// TestConfigGetTestStrengthPrintsTheConsumerDefault covers test_strength,
// folded into the same table (its own branch is gone): the dispatch rules
// stay enabled until a layer turns them off, exactly the fallback the prompt
// composition reads (core.Cfg(ctx, "test_strength", "on", env),
// internal/dispatch/dispatch.go:93 and internal/wait/test_strength.go:80).
func TestConfigGetTestStrengthPrintsTheConsumerDefault(t *testing.T) {
	env, cwd := configDefaultsFixture(t)
	code, out, errOut := runIn(t, []string{"config", "get", "test_strength"}, env, cwd)
	if code != 0 || out != "on\n" || errOut != "" {
		t.Fatalf("test_strength unset: code=%d out=%q err=%q, want on", code, out, errOut)
	}
	writeConfigFile(t, filepath.Join(cwd, ".agents", "soho.conf"), "test_strength=off\n")
	code, out, errOut = runIn(t, []string{"config", "get", "test_strength"}, env, cwd)
	if code != 0 || out != "off\n" || errOut != "" {
		t.Fatalf("test_strength project off: code=%d out=%q err=%q, want off", code, out, errOut)
	}
	env["SOHO_TEST_STRENGTH"] = "on"
	code, out, errOut = runIn(t, []string{"config", "get", "test_strength"}, env, cwd)
	if code != 0 || out != "on\n" || errOut != "" {
		t.Fatalf("test_strength env on: code=%d out=%q err=%q, want on", code, out, errOut)
	}
}

// TestConfigGetKeysOutsideTheTableKeepTheListingValue pins that the table
// carries only its keys: layout has no entry, so with no layer setting it
// `config get` keeps printing the listing's VALUE column (empty) instead of
// a consumer fallback.
func TestConfigGetKeysOutsideTheTableKeepTheListingValue(t *testing.T) {
	env, cwd := configDefaultsFixture(t)
	code, out, errOut := runIn(t, []string{"config", "get", "layout"}, env, cwd)
	if code != 0 || out != "\n" || errOut != "" {
		t.Fatalf("layout unset outside the table: code=%d out=%q err=%q, want the empty listing value", code, out, errOut)
	}
	writeConfigFile(t, filepath.Join(cwd, ".agents", "soho.conf"), "layout=tab\n")
	code, out, errOut = runIn(t, []string{"config", "get", "layout"}, env, cwd)
	if code != 0 || out != "tab\n" || errOut != "" {
		t.Fatalf("layout project tab: code=%d out=%q err=%q, want tab", code, out, errOut)
	}
}
