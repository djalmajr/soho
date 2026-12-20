package cli

// SOH-870: `config get` refuses a worker.env key spelled outside the family's
// own spelling with the spawn's fixed message before it reads any value
// layer; the family's own spelling keeps printing its effective value. The
// tests run the real command through Run (runIn) on the tm9 fixture.

import (
	"strings"
	"testing"
)

// TestWorkerEnvConfigGetRefusesStoredSpelling: with the value present in the
// environment layer, every spelling that folds into the family — the stored
// one, the dash separator, the reserved name — is refused with exit 2 and
// the family message naming the key, and the value is never printed: the
// gate fires before the key gate reads the layers.
func TestWorkerEnvConfigGetRefusesStoredSpelling(t *testing.T) {
	// Mutations: dropping the gate before configGetKeyOk prints
	// "config get: unknown key '<key>'" instead of the family message.
	for _, key := range []string{"worker_env_FOO", "worker-env.FOO", "worker_env_PATH"} {
		t.Run(key, func(t *testing.T) {
			env, cwd := tm9CommandFixture(t)
			const secret = "FAKE-get-secret"
			env["SOHO_WORKER_ENV_FOO"] = secret
			env["SOHO_WORKER_ENV_PATH"] = secret
			code, out, errOut := runIn(t, []string{"config", "get", key}, env, cwd)
			if code != 2 {
				t.Fatalf("config get exit = %d, want 2; stdout=%q stderr=%q", code, out, errOut)
			}
			want := "config get: " + key + " is not a worker.env key; the family is spelled worker.env.<NAME>"
			if !strings.Contains(errOut, want) {
				t.Fatalf("stderr = %q, want it to contain %q", errOut, want)
			}
			if strings.Contains(out, secret) || strings.Contains(errOut, secret) {
				t.Fatalf("config get printed the value: stdout=%q stderr=%q", out, errOut)
			}
		})
	}
}

// TestWorkerEnvConfigGetKeepsTheOwnSpellingWorking: the control — the
// family's own spelling is not a refusal case: `config get worker.env.FOO`
// prints the effective value (the environment layer) with exit 0.
func TestWorkerEnvConfigGetKeepsTheOwnSpellingWorking(t *testing.T) {
	// Mutations: a gate that fires on the own spelling refuses this key.
	env, cwd := tm9CommandFixture(t)
	const secret = "FAKE-control-secret"
	env["SOHO_WORKER_ENV_FOO"] = secret
	code, out, errOut := runIn(t, []string{"config", "get", "worker.env.FOO"}, env, cwd)
	if code != 0 || out != secret+"\n" || errOut != "" {
		t.Fatalf("config get = (%d, %q, %q), want (0, %q, \"\")", code, out, errOut, secret+"\n")
	}
}

// TestWorkerEnvSetupPlanRefusesStoredSpelling: `setup --plan --set` and
// `--user-set` meet the same gate through the real command: exit 2, the
// family message naming the key, the supplied value nowhere.
func TestWorkerEnvSetupPlanRefusesStoredSpelling(t *testing.T) {
	// Mutations: dropping the gate in plan.go prints
	// "setup --plan: unknown key '<key>'" instead of the family message.
	for _, key := range []string{"worker_env_FOO", "worker-env.FOO"} {
		for _, flag := range []string{"--set", "--user-set"} {
			t.Run(key+flag, func(t *testing.T) {
				env, cwd := tm9CommandFixture(t)
				const secret = "FAKE-setup-secret"
				code, out, errOut := runIn(t, []string{"setup", "--plan", "--target", "AGENTS.md", "--no-hooks", flag, key, secret}, env, cwd)
				if code != 2 {
					t.Fatalf("setup --plan exit = %d, want 2; stdout=%q stderr=%q", code, out, errOut)
				}
				want := "setup --plan: " + key + " is not a worker.env key; the family is spelled worker.env.<NAME>"
				if !strings.Contains(errOut, want) {
					t.Fatalf("stderr = %q, want it to contain %q", errOut, want)
				}
				if strings.Contains(out, secret) || strings.Contains(errOut, secret) {
					t.Fatalf("setup --plan printed the supplied value: stdout=%q stderr=%q", out, errOut)
				}
			})
		}
	}
}
