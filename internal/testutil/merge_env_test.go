package testutil

import (
	"testing"

	"github.com/djalmajr/soho/internal/platform"
)

// TestMergeEnvKeepsFixtureKeys: a pair whose key the fixture already holds
// is ignored — the fixture's own value survives; a pair whose key the
// fixture did not set is added exactly as written, including an empty
// value. This is the guard that keeps CleanEnv-inherited process values
// (HOME, XDG_CONFIG_HOME, PATH, ...) from silently pointing a fixture at
// the developer's real machine.
func TestMergeEnvKeepsFixtureKeys(t *testing.T) {
	env := platform.Env{
		"HOME":               "fixture-home",
		"XDG_CONFIG_HOME":    "fixture-conf",
		"SOHO_DIR":           "fixture-state",
		"PATH":               "fixture-path",
		"HERDR_WORKSPACE_ID": "ws",
		"SOHO_SKILL_DIR":     "fixture-skill",
	}
	MergeEnv(env, []string{
		"HOME=inherited-home",
		"XDG_CONFIG_HOME=inherited-conf",
		"SOHO_DIR=inherited-state",
		"PATH=inherited-path",
		"HERDR_WORKSPACE_ID=inherited-ws",
		"SOHO_SKILL_DIR=inherited-skill",
		"HERDR_SOCKET_PATH=/tmp/fixture.sock",
		"SOHO_FAKECLI_CONFIG=/tmp/fixture-bin",
		"GORACE=atexit_sleep_ms=0",
		"EMPTY_VALUE=",
		"NO_EQUALS_SIGN",
		"=leading-empty-key",
	})
	want := map[string]string{
		"HOME":                "fixture-home",
		"XDG_CONFIG_HOME":     "fixture-conf",
		"SOHO_DIR":            "fixture-state",
		"PATH":                "fixture-path",
		"HERDR_WORKSPACE_ID":  "ws",
		"SOHO_SKILL_DIR":      "fixture-skill",
		"HERDR_SOCKET_PATH":   "/tmp/fixture.sock",
		"SOHO_FAKECLI_CONFIG": "/tmp/fixture-bin",
		"GORACE":              "atexit_sleep_ms=0",
		"EMPTY_VALUE":         "",
	}
	for key, value := range want {
		if got := env[key]; got != value {
			t.Errorf("env[%q] = %q, want %q", key, got, value)
		}
	}
	if _, ok := env["NO_EQUALS_SIGN"]; ok {
		t.Error("a pair without an equals sign was added")
	}
	if _, ok := env[""]; ok {
		t.Error("a pair with an empty key was added")
	}
}

// TestMergeEnvAddsOnlyAbsentKeys: a key set explicitly after the merge
// wins over anything the pairs would have added, and an explicit set after
// the merge is the sanctioned way to override.
func TestMergeEnvAddsOnlyAbsentKeys(t *testing.T) {
	env := platform.Env{}
	MergeEnv(env, []string{"FAKE_CLI_MARKER=bin-dir", "SOHO_FAKECLI_CONFIG=bin-dir"})
	if env["FAKE_CLI_MARKER"] != "bin-dir" || env["SOHO_FAKECLI_CONFIG"] != "bin-dir" {
		t.Fatalf("absent keys were not added: %#v", env)
	}
	env["SOHO_FAKECLI_CONFIG"] = "explicit"
	MergeEnv(env, []string{"SOHO_FAKECLI_CONFIG=pair-value"})
	if env["SOHO_FAKECLI_CONFIG"] != "explicit" {
		t.Fatalf("a pair overwrote an explicit set: %#v", env)
	}
}
