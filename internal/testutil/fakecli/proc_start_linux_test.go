//go:build linux

package fakecli

import (
	"testing"
	"time"
)

// parseUptime reads the first /proc/uptime field to the hundredth and
// refuses what is not a non-negative decimal (SOH-881).
func TestParseUptime(t *testing.T) {
	now := time.Unix(1_800_000_000, 0)
	for _, tc := range []struct {
		in   string
		want time.Duration
		ok   bool
	}{
		{"12345.67", 12345*time.Second + 670*time.Millisecond, true},
		{"0.05", 50 * time.Millisecond, true},
		{"7", 7 * time.Second, true},
		{"-1.00", 0, false},
		{"1.-5", 0, false},
		{"x.10", 0, false},
	} {
		got, gotNow, err := parseUptime(tc.in, now)
		if (err == nil) != tc.ok {
			t.Fatalf("parseUptime(%q) err=%v, want ok=%v", tc.in, err, tc.ok)
		}
		if tc.ok && (got != tc.want || !gotNow.Equal(now)) {
			t.Fatalf("parseUptime(%q) = %s, %v; want %s", tc.in, got, gotNow, tc.want)
		}
	}
}
