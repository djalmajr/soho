package spawn

import (
	"testing"

	"github.com/djalmajr/soho/internal/core"
	"github.com/djalmajr/soho/internal/platform"
)

// [E1] SOH-744: workerExitMemoryPressure reads pressure_swap_percent with
// the core's rule (internal/core decimalRE: digits only). A signed value
// is invalid, so it falls back to the default limit 80 like any other
// invalid raw value; only the unsigned "0" disables the clause.
func TestSoh744RefusesSignedPressureSwapPercent(t *testing.T) {
	old := platform.SwapUsage
	t.Cleanup(func() { platform.SwapUsage = old })
	cases := []struct {
		name string
		raw  string
		used int64
		want string
	}{
		{"plus_zero_is_invalid_not_off", "+0", 85, "memory pressure: swap 85% used"},
		{"minus_zero_is_invalid_not_off", "-0", 85, "memory pressure: swap 85% used"},
		{"plus_85_is_invalid_uses_default_80", "+85", 85, "memory pressure: swap 85% used"},
		{"zero_still_disables", "0", 85, ""},
		{"unsigned_85_at_limit_emits_nothing", "85", 85, ""},
		{"unsigned_85_above_limit_emits", "85", 86, "memory pressure: swap 86% used"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			ctx := &core.Config{Entries: map[string]core.ConfigEntry{"pressure_swap_percent": {Value: tc.raw, Source: "user"}}}
			platform.SwapUsage = func(platform.Env) (int64, int64, bool) { return tc.used, 100, true }
			if got := workerExitMemoryPressure(ctx, platform.Env{}); got != tc.want {
				t.Fatalf("pressure_swap_percent=%q swap=%d%% clause=%q, want %q", tc.raw, tc.used, got, tc.want)
			}
		})
	}
}
