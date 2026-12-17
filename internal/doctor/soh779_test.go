package doctor

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/djalmajr/soho/internal/platform"
)

// SOH-779 stage a: doctor prints the two models.json checks — a referenced
// model its own provider does not list, and a listed model without thinking
// levels under a requested effort — for every pi model the effective config
// references (model.pi.*, lane.*.model(s) of a pi lane, role.*.model of a
// role that resolves to pi). Warn only; a built-in provider or a missing
// models.json prints nothing new.

// soh779DoctorFixture is the tm6 doctor environment with a pi role file and
// a models.json under the fixture HOME. The three bodies are the three
// fixtures of the spawn warnings (E1): an id that is never listed, an id
// listed with reasoning, an id listed without reasoning.
func soh779DoctorFixture(t *testing.T, modelsBody string) (platform.Env, string) {
	t.Helper()
	env, root := tm6DoctorEnv(t)
	if err := os.WriteFile(filepath.Join(env.Get("SOHO_ROLES"), "piworker.md"), []byte("---\nkind: pi\n---\n"), 0600); err != nil {
		t.Fatal(err)
	}
	if modelsBody != "" {
		pi := filepath.Join(env.Get("HOME"), ".pi", "agent", "models.json")
		if err := os.MkdirAll(filepath.Dir(pi), 0700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(pi, []byte(modelsBody), 0600); err != nil {
			t.Fatal(err)
		}
	}
	return env, root
}

const (
	soh779UnlistedBody = `{"providers":{"vendor":{"apiKey":"sk-soh779-DO_NOT_PRINT","models":[{"id":"listed"}]}}}`
	soh779ReasonBody   = `{"providers":{"vendor":{"apiKey":"sk-soh779-DO_NOT_PRINT","models":[{"id":"m","thinkingLevelMap":{"low":"low"}}]}}}`
	soh779NoReasonBody = `{"providers":{"vendor":{"apiKey":"sk-soh779-DO_NOT_PRINT","models":[{"id":"m"}]}}}`
)

// TestSoh779DoctorUnlistedModelLines the three fixtures through every
// reference family: each family prints the settled unlisted line for the
// missing id, nothing for the listed-with-reasoning model, and nothing for
// the listed model without effort.
func TestSoh779DoctorUnlistedModel(t *testing.T) {
	for _, tc := range []struct {
		name, body, model, want string
	}{
		{name: "id not in models.json", body: soh779UnlistedBody, model: "vendor/unlisted", want: "pi model 'vendor/unlisted' referenced by model.pi.worker is not in models.json; pi will run it as a custom id and ignore --thinking and the context window"},
		{name: "id listed with reasoning", body: soh779ReasonBody, model: "vendor/m", want: ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			env, root := soh779DoctorFixture(t, tc.body)
			ctx := tm6DoctorConfig(map[string]string{"model_pi_worker": tc.model, "effort_pi": "high"}, "project")
			out := tm6DoctorOutput(t, ctx, env, root)
			if tc.want != "" {
				if !strings.Contains(out, tc.want) {
					t.Fatalf("missing %q in output=%s", tc.want, out)
				}
			} else if strings.Contains(out, "pi model '") {
				t.Fatalf("unexpected pi model line in %s", out)
			}
			if strings.Contains(out, "sk-soh779-DO_NOT_PRINT") {
				t.Fatalf("apiKey value leaked: %s", out)
			}
		})
	}
}

// TestSoh779DoctorEffortIgnoredWithoutReasoning: the listed model declares no
// thinking levels and an effort was requested — doctor prints the effort
// line for the pi kind key, the pi lane and the pi role, and stays silent
// when no effort was requested.
func TestSoh779DoctorEffortIgnoredWithoutReasoning(t *testing.T) {
	env, root := soh779DoctorFixture(t, soh779NoReasonBody)
	t.Run("kind key with effort_pi", func(t *testing.T) {
		out := tm6DoctorOutput(t, tm6DoctorConfig(map[string]string{"model_pi_worker": "vendor/m", "effort_pi": "high"}, "project"), env, root)
		want := "pi model 'vendor/m' referenced by model.pi.worker declares no thinking levels in models.json; the requested effort 'high' is ignored"
		if !strings.Contains(out, want) {
			t.Fatalf("missing %q in %s", want, out)
		}
	})
	t.Run("no effort requested is silent", func(t *testing.T) {
		out := tm6DoctorOutput(t, tm6DoctorConfig(map[string]string{"model_pi_worker": "vendor/m"}, "project"), env, root)
		if strings.Contains(out, "declares no thinking levels") {
			t.Fatalf("no-effort config printed the effort line: %s", out)
		}
	})
	t.Run("lane reference with the lane effort", func(t *testing.T) {
		ctx := tm6DoctorConfig(map[string]string{"lanes": "on", "lane_build_kind": "pi", "lane_build_model": "vendor/m", "lane_build_effort": "medium"}, "project")
		out := tm6DoctorOutput(t, ctx, env, root)
		want := "pi model 'vendor/m' referenced by lane.build.model declares no thinking levels in models.json; the requested effort 'medium' is ignored"
		if !strings.Contains(out, want) {
			t.Fatalf("missing %q in %s", want, out)
		}
	})
	t.Run("lane without its own effort falls back to effort.pi", func(t *testing.T) {
		ctx := tm6DoctorConfig(map[string]string{"lanes": "on", "lane_build_kind": "pi", "lane_build_model": "vendor/m", "effort_pi": "high"}, "project")
		out := tm6DoctorOutput(t, ctx, env, root)
		want := "pi model 'vendor/m' referenced by lane.build.model declares no thinking levels in models.json; the requested effort 'high' is ignored"
		if !strings.Contains(out, want) {
			t.Fatalf("missing %q in %s", want, out)
		}
	})
	t.Run("role reference with the role effort", func(t *testing.T) {
		ctx := tm6DoctorConfig(map[string]string{"lanes": "on", "lane_build_kind": "pi", "lane_build_roles": "piworker", "role_piworker_model": "vendor/m", "role_piworker_effort": "low"}, "project")
		out := tm6DoctorOutput(t, ctx, env, root)
		want := "pi model 'vendor/m' referenced by role.piworker.model declares no thinking levels in models.json; the requested effort 'low' is ignored"
		if !strings.Contains(out, want) {
			t.Fatalf("missing %q in %s", want, out)
		}
	})
	t.Run("a non-pi lane and role are never checked", func(t *testing.T) {
		ctx := tm6DoctorConfig(map[string]string{"lanes": "on", "lane_build_kind": "grok", "lane_build_model": "vendor/m", "lane_build_roles": "piworker", "role_piworker_kind": "grok", "role_piworker_model": "vendor/m"}, "project")
		out := tm6DoctorOutput(t, ctx, env, root)
		if strings.Contains(out, "vendor/m") {
			t.Fatalf("non-pi reference checked: %s", out)
		}
	})
}

// TestSoh779DoctorSilentWhenReasoningTrueWithoutMap: a listed model with
// reasoning: true and no level map declares reasoning — the effort line stays
// silent even with an effort requested (SOH-779 F2).
func TestSoh779DoctorSilentWhenReasoningTrueWithoutMap(t *testing.T) {
	env, root := soh779DoctorFixture(t, `{"providers":{"vendor":{"apiKey":"sk-soh779-DO_NOT_PRINT","models":[{"id":"m","reasoning":true}]}}}`)
	out := tm6DoctorOutput(t, tm6DoctorConfig(map[string]string{"model_pi_worker": "vendor/m", "effort_pi": "high"}, "project"), env, root)
	if strings.Contains(out, "declares no thinking levels") {
		t.Fatalf("reasoning model printed the effort line: %s", out)
	}
	if strings.Contains(out, "sk-soh779-DO_NOT_PRINT") {
		t.Fatalf("apiKey value leaked: %s", out)
	}
}

// TestSoh779DoctorUnlistedRoleAndLane: the unlisted line names the family
// that references the model — the lane key, the role key — and the same
// model reached through several keys at the same effort prints once.
func TestSoh779DoctorUnlistedRoleAndLane(t *testing.T) {
	env, root := soh779DoctorFixture(t, soh779UnlistedBody)
	t.Run("lane", func(t *testing.T) {
		ctx := tm6DoctorConfig(map[string]string{"lanes": "on", "lane_build_kind": "pi", "lane_build_model": "vendor/unlisted"}, "project")
		out := tm6DoctorOutput(t, ctx, env, root)
		want := "pi model 'vendor/unlisted' referenced by lane.build.model is not in models.json; pi will run it as a custom id and ignore --thinking and the context window"
		if !strings.Contains(out, want) {
			t.Fatalf("missing %q in %s", want, out)
		}
	})
	t.Run("role", func(t *testing.T) {
		ctx := tm6DoctorConfig(map[string]string{"lanes": "on", "lane_build_kind": "pi", "lane_build_roles": "piworker", "role_piworker_model": "vendor/unlisted"}, "project")
		out := tm6DoctorOutput(t, ctx, env, root)
		want := "pi model 'vendor/unlisted' referenced by role.piworker.model is not in models.json; pi will run it as a custom id and ignore --thinking and the context window"
		if !strings.Contains(out, want) {
			t.Fatalf("missing %q in %s", want, out)
		}
	})
	t.Run("the same model through two keys prints once", func(t *testing.T) {
		ctx := tm6DoctorConfig(map[string]string{"lanes": "on", "lane_build_kind": "pi", "lane_build_roles": "piworker", "role_piworker_model": "vendor/unlisted", "model_pi_worker": "vendor/unlisted"}, "project")
		out := tm6DoctorOutput(t, ctx, env, root)
		if got := strings.Count(out, "is not in models.json"); got != 1 {
			t.Fatalf("lines=%d, want 1: %s", got, out)
		}
	})
}

// TestSoh779DoctorSilentForBuiltinAndMissing: a provider models.json does
// not declare, and a missing models.json, print nothing new.
func TestSoh779DoctorSilentForBuiltinAndMissing(t *testing.T) {
	t.Run("built-in provider", func(t *testing.T) {
		env, root := soh779DoctorFixture(t, soh779UnlistedBody)
		out := tm6DoctorOutput(t, tm6DoctorConfig(map[string]string{"model_pi_worker": "built-in/m"}, "project"), env, root)
		if strings.Contains(out, "models.json; pi will run it") {
			t.Fatalf("built-in provider checked: %s", out)
		}
	})
	t.Run("missing models.json", func(t *testing.T) {
		env, root := soh779DoctorFixture(t, "")
		out := tm6DoctorOutput(t, tm6DoctorConfig(map[string]string{"model_pi_worker": "vendor/m", "effort_pi": "high", "lanes": "on", "lane_build_kind": "pi", "lane_build_model": "vendor/m"}, "project"), env, root)
		if strings.Contains(out, "models.json; pi will run it") || strings.Contains(out, "declares no thinking levels") {
			t.Fatalf("missing models.json printed a new line: %s", out)
		}
	})
}

// TestSoh779DoctorPiRefs enumerates the reference families directly: the
// kind keys, the pi lane model and the pi role model, each with its effort.
func TestSoh779DoctorPiRefs(t *testing.T) {
	env, root := soh779DoctorFixture(t, soh779NoReasonBody)
	ctx := tm6DoctorConfig(map[string]string{
		"lanes": "on", "lane_build_kind": "pi", "lane_build_model": "vendor/lane", "lane_build_effort": "medium",
		"lane_build_roles": "piworker", "role_piworker_model": "vendor/role", "role_piworker_effort": "low",
		"model_pi": "vendor/kind", "model_pi_worker": "vendor/worker", "model_pi_orchestrator": "vendor/orchestrator",
		"effort_pi": "high",
	}, "project")
	refs := doctorPiModelRefs(ctx, env, root)
	want := []piModelRef{
		{model: "vendor/kind", effort: "high", key: "model.pi"},
		{model: "vendor/worker", effort: "high", key: "model.pi.worker"},
		{model: "vendor/orchestrator", effort: "high", key: "model.pi.orchestrator"},
		{model: "vendor/lane", effort: "medium", key: "lane.build.model"},
		{model: "vendor/role", effort: "low", key: "role.piworker.model"},
	}
	if len(refs) != len(want) {
		t.Fatalf("refs=%+v, want %+v", refs, want)
	}
	for i, ref := range refs {
		if ref != want[i] {
			t.Fatalf("ref[%d]=%+v, want %+v", i, ref, want[i])
		}
	}
}
