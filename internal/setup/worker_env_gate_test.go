package setup

// SOH-870: `setup --plan --set` / `--user-set` refuse a worker.env key
// spelled outside the family's own spelling with the spawn's fixed message,
// and a family invalid-value refusal names the key only. The tests run the
// real CmdPlan entry point (runPlanStreams recovers its exit-2 diagnostic).

import (
	"strings"
	"testing"

	"github.com/djalmajr/soho/internal/core"
	"github.com/djalmajr/soho/internal/platform"
)

func workerEnvGateFixture(t *testing.T) (platform.Env, string, *core.Config) {
	t.Helper()
	env, cwd := migrateEnv(t)
	// The native transport skips the plugin step, so the plan reaches the
	// key gate without any herdr call; the refusal happens in the argument
	// grammar, ahead of every write.
	env["SOHO_TRANSPORT"] = "hc"
	ctx := core.LoadConfig(env, cwd)
	return env, cwd, &ctx
}

// TestWorkerEnvSetupPlanRefusesStoredSpelling: both set flags meet the gate
// ahead of the unknown-key check: exit 2, the family message naming the key,
// the supplied value nowhere.
func TestWorkerEnvSetupPlanRefusesStoredSpelling(t *testing.T) {
	// Mutations: dropping the gate prints
	// "setup --plan: unknown key '<key>'" instead of the family message.
	for _, key := range []string{"worker_env_FOO", "worker-env.FOO", "worker_env_PATH"} {
		for _, flag := range []string{"--set", "--user-set"} {
			t.Run(key+flag, func(t *testing.T) {
				env, cwd, ctx := workerEnvGateFixture(t)
				const secret = "FAKE-setup-secret"
				code, out, stderr, message := runPlanStreams([]string{"--target", "AGENTS.md", "--no-hooks", flag, key, secret}, ctx, env, cwd)
				if code != 2 {
					t.Fatalf("setup --plan exit = %d, want 2; message=%q stdout=%q stderr=%q", code, message, out, stderr)
				}
				want := "setup --plan: " + key + " is not a worker.env key; the family is spelled worker.env.<NAME>"
				if message != want {
					t.Fatalf("message = %q, want %q", message, want)
				}
				if strings.Contains(out+stderr+message, secret) {
					t.Fatalf("setup --plan printed the supplied value: message=%q stdout=%q stderr=%q", message, out, stderr)
				}
			})
		}
	}
}

// TestWorkerEnvSetupPlanInvalidValueNamesTheKeyOnly: an invalid value under
// a family key (the generic value ban: a tab) reads
// "setup --plan: invalid value for <key>" with the quoted-value form gone,
// while a key outside the family keeps the message it always had, value
// included (the settled decision).
func TestWorkerEnvSetupPlanInvalidValueNamesTheKeyOnly(t *testing.T) {
	// Mutations: dropping the family branch puts the value back into the
	// setup invalid-value message.
	env, cwd, ctx := workerEnvGateFixture(t)
	const secret = "FAKE\tsetup-secret"
	code, _, _, message := runPlanStreams([]string{"--target", "AGENTS.md", "--no-hooks", "--set", "worker.env.TOOL_OUTPUT_DIR", secret}, ctx, env, cwd)
	if code != 2 {
		t.Fatalf("setup --plan exit = %d, want 2; message=%q", code, message)
	}
	if want := "setup --plan: invalid value for worker.env.TOOL_OUTPUT_DIR"; message != want {
		t.Fatalf("message = %q, want %q", message, want)
	}
	if strings.Contains(message, "invalid value '") || strings.Contains(message, "setup-secret") {
		t.Fatalf("the family refusal carried the value: %q", message)
	}
	code, _, _, message = runPlanStreams([]string{"--target", "AGENTS.md", "--no-hooks", "--set", "setup.block", "bogus"}, ctx, env, cwd)
	if code != 2 || message != "setup --plan: invalid value 'bogus' for setup.block" {
		t.Fatalf("the control lost its message: exit=%d message=%q", code, message)
	}
}
