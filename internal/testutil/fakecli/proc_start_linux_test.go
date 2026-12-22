//go:build linux

package fakecli

import (
	"strconv"
	"strings"
	"testing"
	"time"
)

// procStartWithInjectedBracket runs the real procStart path with a synthetic
// proc pair and a clock that makes every read bracket the requested width.
// The returned instant's reference is the first clock reading.
func procStartWithInjectedBracket(t *testing.T, bracket time.Duration, ticks int64) (time.Time, time.Duration, time.Time) {
	t.Helper()
	oldRead, oldNow := procStartReadFile, procStartNow
	defer func() {
		procStartReadFile, procStartNow = oldRead, oldNow
	}()
	first := time.Now()
	current := first
	procStartNow = func() time.Time {
		value := current
		current = current.Add(bracket)
		return value
	}
	procStartReadFile = func(path string) ([]byte, error) {
		switch path {
		case "/proc/self/stat":
			return []byte("(fake) " + strings.Repeat("0 ", 19) + strconv.FormatInt(ticks, 10) + "\n"), nil
		case "/proc/uptime":
			return []byte("0.00 0.00\n"), nil
		default:
			return oldRead(path)
		}
	}
	at, margin, err := procStart()
	if err != nil {
		t.Fatalf("procStart with injected bracket %s: %v", bracket, err)
	}
	return at, margin, first
}

func TestProcStartMarginGrowsWithSelectedBracket(t *testing.T) {
	_, narrowMargin, _ := procStartWithInjectedBracket(t, time.Millisecond, 0)
	at, wideMargin, before := procStartWithInjectedBracket(t, 200*time.Millisecond, 0)
	if wideMargin <= narrowMargin {
		t.Fatalf("wide bracket margin %s is not wider than narrow bracket margin %s", wideMargin, narrowMargin)
	}
	// The midpoint reading is inside the margin around the first clock read;
	// a margin that ignores the selected bracket cannot contain it.
	if at.Before(before.Add(-wideMargin)) || at.After(before.Add(wideMargin)) {
		t.Fatalf("instant %s is outside the %s margin around %s", at, wideMargin, before)
	}
	// At this bracket width the clock-tick terms plus half the bracket are
	// below the full bracket; using the full bracket would be too wide.
	if wideMargin >= 200*time.Millisecond {
		t.Fatalf("margin %s does not use half of the %s bracket", wideMargin, 200*time.Millisecond)
	}
}

func TestProcStartPlausibilityUsesSelectedBracketMargin(t *testing.T) {
	// Three ticks against a zero uptime put the raw estimate 30 ms outside
	// the old fixed resolution, while the wide bracket's own margin covers it.
	_, margin, _ := procStartWithInjectedBracket(t, 200*time.Millisecond, 3)
	if margin <= ProcStartResolution {
		t.Fatalf("wide bracket margin %s did not grow beyond the minimum %s", margin, ProcStartResolution)
	}
}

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
