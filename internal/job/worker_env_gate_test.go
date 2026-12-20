package job

// SOH-870: the team validation refuses a worker.env key spelled outside the
// family's own spelling with the spawn's fixed message, on the team file and
// on the brief overrides, and a family invalid-value refusal names the key
// only. The tests run the real loader (ResolveTeam) on the team fixture.

import (
	"strings"
	"testing"
)

// TestWorkerEnvTeamFileRefusesStoredSpelling: a team file — and an override
// map — carrying a key that folds into the family (the stored spelling, the
// dash separator, the reserved name) is refused by validatePair with exit 2
// and the family message naming the key, ahead of the unknown-key gate, and
// the supplied value is nowhere in the error.
func TestWorkerEnvTeamFileRefusesStoredSpelling(t *testing.T) {
	// Mutations: dropping the gate lets each key fall through to
	// "team: unknown key '<key>'" instead of the family message.
	for _, key := range []string{"worker_env_FOO", "worker-env.FOO", "worker_env_PATH"} {
		t.Run(key, func(t *testing.T) {
			f := newTeamFix(t)
			const secret = "FAKE-team-secret"
			f.writeTeam(t, "repo", key+"="+secret+"\nlane.build.roles=implementer\n")
			f.writeTeam(t, "default", "panes=3\nlane.build.roles=implementer\n")
			err := f.wantCode(t, nil, 2)
			want := "team: " + key + " is not a worker.env key; the family is spelled worker.env.<NAME>"
			if !strings.Contains(err.Error(), want) {
				t.Fatalf("err = %v, want it to contain %q", err, want)
			}
			if strings.Contains(err.Error(), secret) {
				t.Fatalf("the team refusal printed the value: %q", err)
			}
		})
	}
	t.Run("override", func(t *testing.T) {
		f := newTeamFix(t)
		const secret = "FAKE-override-secret"
		f.writeTeam(t, "repo", "lane.build.roles=implementer\n")
		err := f.wantCode(t, map[string]string{"worker-env.FOO": secret}, 2)
		want := "team: worker-env.FOO is not a worker.env key; the family is spelled worker.env.<NAME>"
		if !strings.Contains(err.Error(), want) {
			t.Fatalf("override err = %v, want it to contain %q", err, want)
		}
		if strings.Contains(err.Error(), secret) {
			t.Fatalf("the override refusal printed the value: %q", err)
		}
	})
}

// TestWorkerEnvTeamInvalidValueNamesTheKeyOnly: an invalid value under a
// family key (the generic value ban: a tab) is refused with
// "team: invalid value for <key>" — the quoted-value form never prints the
// family value — while a key outside the family keeps the message it always
// had, value included (the settled decision).
func TestWorkerEnvTeamInvalidValueNamesTheKeyOnly(t *testing.T) {
	// Mutations: dropping the family branch puts the value back into the
	// team invalid-value message.
	f := newTeamFix(t)
	const secret = "FAKE\tteam-secret"
	f.writeTeam(t, "repo", "worker.env.TOOL_OUTPUT_DIR="+secret+"\nlane.build.roles=implementer\n")
	f.writeTeam(t, "default", "panes=3\nlane.build.roles=implementer\n")
	err := f.wantCode(t, nil, 2)
	want := "team: invalid value for worker.env.TOOL_OUTPUT_DIR"
	if !strings.Contains(err.Error(), want) {
		t.Fatalf("err = %v, want it to contain %q", err, want)
	}
	if strings.Contains(err.Error(), "invalid value '") || strings.Contains(err.Error(), "team-secret") {
		t.Fatalf("the family refusal carried the value: %q", err)
	}
	f2 := newTeamFix(t)
	f2.writeTeam(t, "repo", "lane.build.effort=turbo\nlane.build.roles=implementer\n")
	f2.writeTeam(t, "default", "panes=3\nlane.build.roles=implementer\n")
	err2 := f2.wantCode(t, nil, 2)
	if !strings.Contains(err2.Error(), "team: invalid value 'turbo' for lane.build.effort") {
		t.Fatalf("the control lost its message: %q", err2)
	}
}
