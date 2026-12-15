package doctor

import (
	"strings"
	"testing"

	"github.com/djalmajr/soho/internal/core"
	"github.com/djalmajr/soho/internal/platform"
)

func TestHooksOffWarnings(t *testing.T) {
	for _, tc := range []struct {
		name    string
		entries map[string]core.ConfigEntry
		want    []string
	}{
		{
			name:    "checklist off for edit roles",
			entries: map[string]core.ConfigEntry{"worker_hooks_off": {Value: "checklist"}},
			want:    []string{"turns the checklist hook off for edit role 'implementer'", "turns the checklist hook off for edit role 'designer'"},
		},
		{
			name:    "all off for one edit role only",
			entries: map[string]core.ConfigEntry{"role_tester_hooks_off": {Value: "all"}},
			want:    []string{"turns the checklist hook off for edit role 'tester'"},
		},
		{
			name:    "feedback off keeps the checklist",
			entries: map[string]core.ConfigEntry{"worker_hooks_off": {Value: "feedback"}},
			want:    nil,
		},
		{
			name:    "checklist off for a review role is silent",
			entries: map[string]core.ConfigEntry{"role_reviewer_hooks_off": {Value: "checklist"}},
			want:    nil,
		},
		{
			name:    "invalid worker value",
			entries: map[string]core.ConfigEntry{"worker_hooks_off": {Value: "bogus"}},
			want:    []string{`worker.hooks_off="bogus" is invalid`},
		},
		{
			name:    "invalid role value",
			entries: map[string]core.ConfigEntry{"role_implementer_hooks_off": {Value: "nope"}},
			want:    []string{`role.implementer.hooks_off="nope" is invalid`},
		},
		{
			name:    "checklist off for the dashed edit role",
			entries: map[string]core.ConfigEntry{"role_critical_implementer_hooks_off": {Value: "checklist"}},
			want:    []string{"turns the checklist hook off for edit role 'critical-implementer'"},
		},
		{
			name:    "invalid dashed role value",
			entries: map[string]core.ConfigEntry{"role_critical_implementer_hooks_off": {Value: "nope"}},
			want:    []string{`role.critical_implementer.hooks_off="nope" is invalid`},
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ctx := &core.Config{Entries: tc.entries}
			joined := strings.Join(hooksOffWarnings(ctx, platform.Env{}), "\n")
			for _, want := range tc.want {
				if !strings.Contains(joined, want) {
					t.Errorf("warnings missing %q:\n%s", want, joined)
				}
			}
			if tc.want == nil && joined != "" {
				t.Errorf("warnings=%q, want none", joined)
			}
		})
	}
}

// TestHooksOffWarningsRoleEnvOverride is the SOH-662 F2 probe: the per-role
// invalid-value warning must read the EFFECTIVE value through core.Cfg
// (env override beats file), like the worker warning does.
func TestHooksOffWarningsRoleEnvOverride(t *testing.T) {
	t.Run("bogus file overridden by valid env", func(t *testing.T) {
		ctx := &core.Config{Entries: map[string]core.ConfigEntry{"role_implementer_hooks_off": {Value: "bogus"}}}
		joined := strings.Join(hooksOffWarnings(ctx, platform.Env{"SOHO_ROLE_IMPLEMENTER_HOOKS_OFF": "all"}), "\n")
		if strings.Contains(joined, `role.implementer.hooks_off="bogus" is invalid`) {
			t.Errorf("false invalid warning despite valid env override:\n%s", joined)
		}
		if !strings.Contains(joined, "turns the checklist hook off for edit role 'implementer'") {
			t.Errorf("effective env value 'all' should warn about checklist for implementer:\n%s", joined)
		}
	})
	t.Run("valid file overridden by bogus env", func(t *testing.T) {
		ctx := &core.Config{Entries: map[string]core.ConfigEntry{"role_implementer_hooks_off": {Value: "all"}}}
		joined := strings.Join(hooksOffWarnings(ctx, platform.Env{"SOHO_ROLE_IMPLEMENTER_HOOKS_OFF": "bogus"}), "\n")
		if !strings.Contains(joined, `role.implementer.hooks_off="bogus" is invalid`) {
			t.Errorf("missing invalid warning for bogus env override:\n%s", joined)
		}
	})
	t.Run("bogus env override with no file entry", func(t *testing.T) {
		ctx := &core.Config{Entries: map[string]core.ConfigEntry{}}
		joined := strings.Join(hooksOffWarnings(ctx, platform.Env{"SOHO_ROLE_IMPLEMENTER_HOOKS_OFF": "bogus"}), "\n")
		if !strings.Contains(joined, `role.implementer.hooks_off="bogus" is invalid`) {
			t.Errorf("missing invalid warning for env-only bogus role override:\n%s", joined)
		}
	})
}

func TestHooksOffWarningsEnvOverride(t *testing.T) {
	ctx := &core.Config{Entries: map[string]core.ConfigEntry{}}
	joined := strings.Join(hooksOffWarnings(ctx, platform.Env{"SOHO_WORKER_HOOKS_OFF": "bogus"}), "\n")
	if !strings.Contains(joined, `worker.hooks_off="bogus" is invalid`) {
		t.Errorf("env-override invalid warning missing:\n%s", joined)
	}
	joined = strings.Join(hooksOffWarnings(ctx, platform.Env{"SOHO_WORKER_HOOKS_OFF": "checklist"}), "\n")
	if !strings.Contains(joined, "turns the checklist hook off for edit role 'implementer'") {
		t.Errorf("env-override checklist warning missing:\n%s", joined)
	}
}
