package herdr

import (
	"testing"
	"time"
)

// TestTimeoutRoundMsUpLegacy pins the round-up conversion used by the legacy
// runner: a positive duration becomes the smallest whole number of
// milliseconds that is not shorter, and zero or negative stays at today's
// truncated value.
func TestTimeoutRoundMsUpLegacy(t *testing.T) {
	for _, tc := range []struct {
		name string
		in   time.Duration
		want int
	}{
		{name: "one and a half milliseconds rounds up", in: 1500 * time.Microsecond, want: 2},
		{name: "fractional millisecond rounds up to one", in: 300 * time.Microsecond, want: 1},
		{name: "exactly five milliseconds is unchanged", in: 5 * time.Millisecond, want: 5},
		{name: "zero is unchanged", in: 0, want: 0},
		{name: "negative one millisecond keeps today's truncated value", in: -time.Millisecond, want: -1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if got := legacyTimeoutMsUp(tc.in); got != tc.want {
				t.Fatalf("legacyTimeoutMsUp(%v) = %d, want %d", tc.in, got, tc.want)
			}
		})
	}
}
