package core

// SOH-870: the config gate refuses a worker.env key spelled outside the
// family's own spelling — its NormalizeKey form starts with worker_env_ while
// the raw key does not start with worker.env. — with the spawn's fixed
// message (core.WorkerEnvKeyRefusal), exit 2 and no value, in the text form
// and in the dry-run JSON form. The controls pin the settled decisions: the
// family's own spelling stays accepted, and a key outside the family keeps
// its unknown-key message with its value.

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// spellingRefusalSuffix is the fixed tail of core.WorkerEnvKeyRefusal, the
// same text the spawn prints; the tests assert the literal, never the helper.
const spellingRefusalSuffix = " is not a worker.env key; the family is spelled worker.env.<NAME>"

// TestWorkerEnvConfigSetRefusesStoredSpelling: every spelling that folds
// into the family — the stored one (worker_env_<NAME>), the dash separator
// (worker-env.<NAME>), the underscore after env (worker.env_<NAME>) — ends
// `config set` with exit 2 and the family message, ahead of the name rule
// (a reserved or malformed NAME under a foreign spelling gets the spelling
// message, like the spawn's), never "unknown key", and never the value; the
// project file stays unwritten.
func TestWorkerEnvConfigSetRefusesStoredSpelling(t *testing.T) {
	// Mutations: dropping the spelling gate lets each key fall through to
	// the unknown-key refusal, which prints "unknown key '<key>'" instead.
	for _, key := range []string{"worker_env_FOO", "worker-env.FOO", "worker_env_PATH", "worker-env.PATH", "worker_env_foo", "worker_env_", "worker.env_FOO", "worker-env._X9", "WORKER_ENV_FOO", "Worker_env_FOO", "worker_ENV_FOO", "Worker.Env.FOO"} {
		t.Run(key, func(t *testing.T) {
			env, repo := fixture(t)
			ctx := LoadConfig(env, repo)
			const secret = "FAKE-stored-spelling-secret"
			want := "config set: " + key + spellingRefusalSuffix
			out, errOut := capture(t, func() {
				if code, msg := panelExit(t, func() {
					CmdConfigSet([]string{key, secret}, &ctx, env, repo)
				}); code != 2 || msg != want {
					t.Fatalf("set exit/message = (%d, %q), want (2, %q)", code, msg, want)
				}
			})
			if out != "" || strings.Contains(errOut, secret) {
				t.Fatalf("the refusal carried the value: stdout %q stderr %q", out, errOut)
			}
			if _, err := os.Stat(filepath.Join(repo, ".agents", "soho.conf")); !os.IsNotExist(err) {
				t.Fatalf("the refusal wrote the project config: %v", err)
			}
		})
	}
}

// TestWorkerEnvConfigSetStoredSpellingRefusalStaysValueFreeInDryRunJSON:
// the refused plan of a foreign spelling carries no value into the JSON
// error object — the site the `!ConfigKeyOk` branch used to print in JSON:
// the object keeps the key, valid:false, the empty value and the family
// message, and no "would set" plan runs.
func TestWorkerEnvConfigSetStoredSpellingRefusalStaysValueFreeInDryRunJSON(t *testing.T) {
	// Mutations: keeping plan.Value on the refused plan puts the secret back
	// into the JSON object at CmdConfigSet.
	for _, key := range []string{"worker_env_FOO", "worker-env.FOO", "worker_env_PATH", "WORKER_ENV_FOO", "worker_ENV_FOO"} {
		t.Run(key, func(t *testing.T) {
			env, repo := fixture(t)
			ctx := LoadConfig(env, repo)
			const secret = "FAKE-dry-run-json-secret"
			out, errOut := capture(t, func() {
				if code, _ := panelExit(t, func() {
					CmdConfigSet([]string{key, secret, "--dry-run", "--json"}, &ctx, env, repo)
				}); code != 2 {
					t.Fatalf("set exit = %d, want 2", code)
				}
			})
			if strings.Contains(out+errOut, secret) {
				t.Fatalf("the dry-run JSON printed the value: stdout %q stderr %q", out, errOut)
			}
			if !strings.Contains(out, `"key":"`+key+`"`) || !strings.Contains(out, `"valid":false`) || !strings.Contains(out, `"value":""`) {
				t.Fatalf("the JSON error object lost the key, valid:false or the empty value: %q", out)
			}
			if !strings.Contains(out, spellingRefusalSuffix) || strings.Contains(out, "unknown key") {
				t.Fatalf("the JSON error carries neither the family refusal nor no unknown-key message: %q", out)
			}
			if strings.Contains(out, "would set") {
				t.Fatalf("the refusal ran the write plan: %q", out)
			}
		})
	}
}

// TestWorkerEnvSessionSetRefusesStoredSpelling: the session command meets
// the same gate ahead of the name rule and the key gate: exit 2, the family
// message naming the key, and the supplied value nowhere.
func TestWorkerEnvSessionSetRefusesStoredSpelling(t *testing.T) {
	// Mutations: dropping the gate lets the key reach ConfigKeyOk, which
	// refuses it with "unknown key" instead of the family message.
	for _, key := range []string{"worker_env_FOO", "worker-env.FOO", "worker_env_PATH"} {
		t.Run(key, func(t *testing.T) {
			env, repo := fixture(t)
			ctx := LoadConfig(env, repo)
			const secret = "FAKE-session-secret"
			want := "session set: " + key + spellingRefusalSuffix
			out, errOut := capture(t, func() {
				if code, msg := panelExit(t, func() {
					CmdSessionSet([]string{key, secret}, &ctx, env, repo)
				}); code != 2 || msg != want {
					t.Fatalf("session set exit/message = (%d, %q), want (2, %q)", code, msg, want)
				}
			})
			if out != "" || strings.Contains(errOut, secret) {
				t.Fatalf("the refusal carried the value: stdout %q stderr %q", out, errOut)
			}
		})
	}
}

// TestWorkerEnvConfigSetKeepsTheFamilyAndOtherKeys: the controls of the
// settled decisions — the family's own spelling stays accepted (the dry-run
// prints the write plan, exit 0), and a key outside the family keeps its
// unknown-key message with its value in the text and JSON forms (item 3:
// keys outside the family are not a secret channel).
func TestWorkerEnvConfigSetKeepsTheFamilyAndOtherKeys(t *testing.T) {
	// Mutations: widening the gate to the family's own spelling refuses the
	// accepted key; dropping the value from the unknown-key JSON object
	// changes what a key outside the family keeps.
	env, repo := fixture(t)
	ctx := LoadConfig(env, repo)
	const secret = "FAKE-control-secret"
	if code, msg := panelExit(t, func() {
		CmdConfigSet([]string{"worker.env.FOO", "FAKE-own-spelling", "--dry-run"}, &ctx, env, repo)
	}); code != 0 || msg != "" {
		t.Fatalf("the own spelling was refused: exit/message = (%d, %q)", code, msg)
	}
	if code, msg := panelExit(t, func() {
		CmdConfigSet([]string{"nope", secret}, &ctx, env, repo)
	}); code != 2 || msg != "config set: unknown key 'nope'" {
		t.Fatalf("set exit/message = (%d, %q)", code, msg)
	}
	out, _ := capture(t, func() {
		if code, _ := panelExit(t, func() {
			CmdConfigSet([]string{"nope", secret, "--dry-run", "--json"}, &ctx, env, repo)
		}); code != 2 {
			t.Fatalf("set exit = %d, want 2", code)
		}
	})
	if !strings.Contains(out, "unknown key") || !strings.Contains(out, `"value":"`+secret+`"`) {
		t.Fatalf("the unknown key outside the family lost its message or value: %q", out)
	}
}

// TestWorkerEnvConfigSetKeepsNearMissKeysOnTheUnknownKeyMessage: the class
// boundary — a key that only looks like the family (no NAME after the
// separator, an embedded worker_env_, a foreign prefix, another case) keeps
// the unknown-key message; the gate fires on keys that normalize into the
// family, not on lookalikes.
func TestWorkerEnvConfigSetKeepsNearMissKeysOnTheUnknownKeyMessage(t *testing.T) {
	// Mutations: a gate that fires on every non-family key changes one of these messages into the family refusal.
	for _, key := range []string{"worker-env", "worker_envX_FOO", "my_worker_env_FOO", "worker.env"} {
		t.Run(key, func(t *testing.T) {
			env, repo := fixture(t)
			ctx := LoadConfig(env, repo)
			const secret = "FAKE-near-miss-secret"
			want := "config set: unknown key '" + key + "'"
			if code, msg := panelExit(t, func() {
				CmdConfigSet([]string{key, secret}, &ctx, env, repo)
			}); code != 2 || msg != want {
				t.Fatalf("set exit/message = (%d, %q), want (2, %q)", code, msg, want)
			}
		})
	}
}

// TestWorkerEnvUnsetAndClearRefuseStoredSpelling (SOH-870 review F2): config
// unset and session clear meet the same spelling gate as the setters, ahead
// of the key gate: exit 2 and the family message, never "unknown key".
func TestWorkerEnvUnsetAndClearRefuseStoredSpelling(t *testing.T) {
	// Mutations: dropping either gate lets the key reach ConfigKeyOk, which
	// refuses it with "unknown key" instead of the family message.
	for _, key := range []string{"worker_env_FOO", "worker-env.FOO", "WORKER_ENV_FOO"} {
		t.Run(key, func(t *testing.T) {
			env, repo := fixture(t)
			want := "config unset: " + key + spellingRefusalSuffix
			if code, msg := panelExit(t, func() {
				CmdConfigUnset([]string{key}, env, repo)
			}); code != 2 || msg != want {
				t.Fatalf("config unset exit/message = (%d, %q), want (2, %q)", code, msg, want)
			}
			ctx := LoadConfig(env, repo)
			want = "session clear: " + key + spellingRefusalSuffix
			if code, msg := panelExit(t, func() {
				CmdSessionClear([]string{key}, &ctx, env, repo)
			}); code != 2 || msg != want {
				t.Fatalf("session clear exit/message = (%d, %q), want (2, %q)", code, msg, want)
			}
		})
	}
}
