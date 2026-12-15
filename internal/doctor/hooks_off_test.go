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
