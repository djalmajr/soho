package core

// SOH-860: worker.env.<NAME> is the configuration key family a native Core
// worker gets in its own environment at exec. These tests run the real
// `config set` command (CmdConfigSet, the handler cli.go dispatches to) with
// the motivating key, the reserved names and the malformed names: the
// accepted plan is the command's own dry-run output, every refusal is the
// exit-2 diagnostic set with the key named and no value printed. The frozen
// listing order and the get-side resolution are pinned as controls.

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/djalmajr/soho/internal/platform"
)

// TestWorkerEnvConfigSetDryRunAcceptsTheMotivatingKey: E1's accepted side —
// `soho config set worker.env.OPPI_OUTPUT_DIR '{repo_root}/.tmp/oppi-output'
// --user --dry-run` prints the write plan and creates nothing; the project
// scope prints the project file the same way.
func TestWorkerEnvConfigSetDryRunAcceptsTheMotivatingKey(t *testing.T) {
	env, repo := fixture(t)
	ctx := LoadConfig(env, repo)
	const value = "{repo_root}/.tmp/oppi-output"

	userFile := ConfigFileFor("user", env, repo)
	text, _ := capture(t, func() {
		if code, msg := panelExit(t, func() {
			CmdConfigSet([]string{"worker.env.OPPI_OUTPUT_DIR", value, "--user", "--dry-run"}, &ctx, env, repo)
		}); code != 0 || msg != "" {
			t.Fatalf("dry-run exit=(%d, %q), want (0, \"\")", code, msg)
		}
	})
	if want := "would set worker.env.OPPI_OUTPUT_DIR=" + value + " in " + userFile + "\n"; text != want {
		t.Fatalf("dry-run text = %q, want %q", text, want)
	}
	if _, err := os.Stat(userFile); !os.IsNotExist(err) {
		t.Fatalf("dry-run created the user file: %v", err)
	}

	projectFile := filepath.Join(repo, ".agents", "soho.conf")
	text, _ = capture(t, func() {
		if code, msg := panelExit(t, func() {
			CmdConfigSet([]string{"worker.env.OPPI_OUTPUT_DIR", value, "--dry-run"}, &ctx, env, repo)
		}); code != 0 || msg != "" {
			t.Fatalf("dry-run exit=(%d, %q), want (0, \"\")", code, msg)
		}
	})
	if want := "would set worker.env.OPPI_OUTPUT_DIR=" + value + " in " + projectFile + "\n"; text != want {
		t.Fatalf("dry-run text = %q, want %q", text, want)
	}
}

// TestWorkerEnvConfigSetRefusesReservedAndMalformedNames: E1's refused
// side. Every reserved name (the identity and routing names, the SOHO_, HC_
// and HERDR_ namespaces, the credential suffixes) and every name failing the
// ^[A-Z_][A-Z0-9_]*$ grammar ends `config set` with exit 2 and the fixed
// message naming the key; no value is ever printed. The writing form and the
// dry-run JSON form agree on the message.
func TestWorkerEnvConfigSetRefusesReservedAndMalformedNames(t *testing.T) {
	env, repo := fixture(t)
	ctx := LoadConfig(env, repo)
	for _, tc := range []struct{ key, message string }{
		{"worker.env.PATH", "config set: worker.env.PATH is a reserved name"},
		{"worker.env.HOME", "config set: worker.env.HOME is a reserved name"},
		{"worker.env.SHELL", "config set: worker.env.SHELL is a reserved name"},
		{"worker.env.USER", "config set: worker.env.USER is a reserved name"},
		{"worker.env.TMPDIR", "config set: worker.env.TMPDIR is a reserved name"},
		{"worker.env.SOHO_TRANSPORT", "config set: worker.env.SOHO_TRANSPORT is a reserved name"},
		{"worker.env.HC_TERMINAL_ID", "config set: worker.env.HC_TERMINAL_ID is a reserved name"},
		{"worker.env.HERDR_ENV", "config set: worker.env.HERDR_ENV is a reserved name"},
		{"worker.env.OPENAI_API_KEY", "config set: worker.env.OPENAI_API_KEY is a reserved name"},
		{"worker.env.GITHUB_TOKEN", "config set: worker.env.GITHUB_TOKEN is a reserved name"},
		{"worker.env.DEPLOY_SECRET", "config set: worker.env.DEPLOY_SECRET is a reserved name"},
		{"worker.env.DB_PASSWORD", "config set: worker.env.DB_PASSWORD is a reserved name"},
		{"worker.env.foo", "config set: worker.env.foo is not a valid key: NAME must match ^[A-Z_][A-Z0-9_]*$"},
		{"worker.env.9FOO", "config set: worker.env.9FOO is not a valid key: NAME must match ^[A-Z_][A-Z0-9_]*$"},
		{"worker.env.FOO-BAR", "config set: worker.env.FOO-BAR is not a valid key: NAME must match ^[A-Z_][A-Z0-9_]*$"},
		{"worker.env.", "config set: worker.env. is not a valid key: NAME must match ^[A-Z_][A-Z0-9_]*$"},
	} {
		t.Run(tc.key, func(t *testing.T) {
			const secret = "FAKE-value-never-printed"
			code, msg := panelExit(t, func() {
				CmdConfigSet([]string{tc.key, secret}, &ctx, env, repo)
			})
			if code != 2 || msg != tc.message {
				t.Fatalf("set exit=(%d, %q), want (2, %q)", code, msg, tc.message)
			}
			if strings.Contains(msg, secret) {
				t.Fatalf("the refusal printed the value: %q", msg)
			}
			dryCode, dryMsg := panelExit(t, func() {
				CmdConfigSet([]string{tc.key, secret, "--dry-run", "--json"}, &ctx, env, repo)
			})
			if dryCode != 2 || dryMsg != tc.message {
				t.Fatalf("dry-run exit=(%d, %q), want the same (2, %q)", dryCode, dryMsg, tc.message)
			}
		})
	}
}

// TestWorkerEnvConfigSetRoundTripsTheLoader: the accepted key survives the
// real write and the loader's normalization: the file keeps the dotted
// spelling the user typed, LoadConfig stores it under the normalized key
// with the NAME case kept, and `config get`'s resolution (cmdConfigGet's
// default branch: ConfigKeyOk on the raw argument, then Cfg over the
// normalized key) prints the stored value, with the environment layer above
// it exactly as every other key.
func TestWorkerEnvConfigSetRoundTripsTheLoader(t *testing.T) {
	env, repo := fixture(t)
	const value = "{repo_root}/.tmp/oppi-output"
	capture(t, func() {
		if code, msg := panelExit(t, func() {
			CmdConfigSet([]string{"worker.env.OPPI_OUTPUT_DIR", value}, nil, env, repo)
		}); code != 0 || msg != "" {
			t.Fatalf("set exit=(%d, %q), want (0, \"\")", code, msg)
		}
	})
	file := filepath.Join(repo, ".agents", "soho.conf")
	raw, err := os.ReadFile(file)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(raw), "worker.env.OPPI_OUTPUT_DIR="+value) {
		t.Fatalf("the file does not keep the dotted spelling: %q", raw)
	}
	ctx := LoadConfig(env, repo)
	key := NormalizeKey("worker.env.OPPI_OUTPUT_DIR")
	if key != "worker_env_OPPI_OUTPUT_DIR" {
		t.Fatalf("NormalizeKey=%q, want the dotted form normalized with the case kept", key)
	}
	entry, ok := ctx.Entries[key]
	if !ok || entry.Value != value || entry.Source != "project" {
		t.Fatalf("Entries[%q]=%+v, want the project value %q", key, entry, value)
	}
	if got := Cfg(&ctx, key, "", env); got != value {
		t.Fatalf("Cfg=%q, want %q", got, value)
	}
	env["SOHO_WORKER_ENV_OPPI_OUTPUT_DIR"] = "/tmp/override"
	if got := Cfg(&ctx, key, "", env); got != "/tmp/override" {
		t.Fatalf("Cfg env layer=%q, want /tmp/override", got)
	}
}

// TestWorkerEnvKeyGateAndFrozenListing: the family joins the config entries
// without joining the frozen listing order — no worker.env key appears in
// ConfigScalarKeys — and the value gate meets the stored spelling: a caller
// holding the normalized key is refused a reserved name exactly like the
// dotted form config set validates.
func TestWorkerEnvKeyGateAndFrozenListing(t *testing.T) {
	for _, key := range []string{"worker.env.OPPI_OUTPUT_DIR", "worker.env.A", "worker.env._X9"} {
		if !ConfigKeyOk(key) {
			t.Fatalf("config set/get refused %s", key)
		}
	}
	for _, key := range []string{"worker.env.foo", "worker.env.9X", "worker.env", "worker.envx.FOO", "worker_envOppi_OUTPUT_DIR"} {
		if ConfigKeyOk(key) {
			t.Fatalf("config set/get accepted %s", key)
		}
	}
	for _, scalar := range ConfigScalarKeys {
		if name, ok := WorkerEnvNameFromKey(scalar); ok {
			t.Fatalf("the family joined the frozen listing order: %s (%s)", scalar, name)
		}
	}
	if !ConfigValueOk("worker.env.OPPI_OUTPUT_DIR", "{repo_root}/x", nil, "") {
		t.Fatal("ConfigValueOk refused a valid worker.env key")
	}
	if ConfigValueOk("worker_env_PATH", "x", nil, "") {
		t.Fatal("ConfigValueOk accepted the reserved name in the stored spelling")
	}
	if ConfigValueOk("worker.env.SOHO_X", "x", nil, "") {
		t.Fatal("ConfigValueOk accepted a SOHO_ name")
	}
	if !WorkerEnvNameOk("_X9") || WorkerEnvNameOk("9X") || WorkerEnvNameOk("x") {
		t.Fatal("WorkerEnvNameOk disagrees with the grammar")
	}
}

// TestWorkerEnvValueGrammarHoldsTheGenericBan: the value-level bans of every
// config value (newline, tab, '#') apply to the family like every other
// key — a value carrying one never reaches a worker environment.
func TestWorkerEnvValueGrammarHoldsTheGenericBan(t *testing.T) {
	for _, value := range []string{"a\nb", "a\tb", "a#b"} {
		if ConfigValueOk("worker.env.OPPI_OUTPUT_DIR", value, nil, "") {
			t.Fatalf("ConfigValueOk accepted the value %q", value)
		}
	}
	// The empty value stays the base refusal (configEmptyValueOk), so the
	// family never carries an empty assignment through config set.
	if _, msg := panelExit(t, func() {
		CmdConfigSet([]string{"worker.env.OPPI_OUTPUT_DIR", ""}, nil, platform.Env{"HOME": t.TempDir(), "PATH": ""}, t.TempDir())
	}); msg != "config set: empty value" {
		t.Fatalf("empty value message = %q", msg)
	}
}

// --- correction round 1 (SOH-860 review): F3 named tests ---

// TestWorkerEnvKeyGateRefusesReservedNames is F3's gate: ConfigKeyOk itself
// refuses the family's reserved names, so every consumer of the gate —
// config get, session set, team validation, setup plan — refuses them
// before any value reaches a diagnostic; a malformed NAME never passes the
// gate either.
func TestWorkerEnvKeyGateRefusesReservedNames(t *testing.T) {
	// Mutations: admitting the reserved name at the gate lets each consumer
	// print the value in its own diagnostics.
	for _, name := range []string{"PATH", "HOME", "SHELL", "USER", "TMPDIR", "SOHO_TRANSPORT", "HC_TERMINAL_ID", "HERDR_ENV", "OPENAI_API_KEY", "GITHUB_TOKEN", "DEPLOY_SECRET", "DB_PASSWORD"} {
		if ConfigKeyOk("worker.env." + name) {
			t.Fatalf("ConfigKeyOk admitted the reserved name worker.env.%s", name)
		}
	}
	for _, key := range []string{"worker.env.foo", "worker.env.9X", "worker.env.", "worker.env"} {
		if ConfigKeyOk(key) {
			t.Fatalf("ConfigKeyOk admitted the malformed key %q", key)
		}
	}
	for _, key := range []string{"worker.env.OPPI_OUTPUT_DIR", "worker.env.A", "worker.env._X9"} {
		if !ConfigKeyOk(key) {
			t.Fatalf("ConfigKeyOk refused the valid key %q", key)
		}
	}
}

// TestWorkerEnvSessionSetRefusesReservedName is F3's session-set side: the
// session command refuses the reserved name with exit 2, the message names
// the key and the rule, and never prints the supplied value.
func TestWorkerEnvSessionSetRefusesReservedName(t *testing.T) {
	env, repo := fixture(t)
	ctx := LoadConfig(env, repo)
	const secret = "FAKE-review-secret"
	code, msg := panelExit(t, func() {
		CmdSessionSet([]string{"worker.env.PATH", secret}, &ctx, env, repo)
	})
	if code != 2 {
		t.Fatalf("session set exit = %d, want 2; message=%q", code, msg)
	}
	if strings.Contains(msg, secret) {
		t.Fatalf("session set printed the supplied value: %q", msg)
	}
	if !strings.Contains(msg, "reserved name") {
		t.Fatalf("session set refusal = %q, want the reserved-name rule", msg)
	}
}
