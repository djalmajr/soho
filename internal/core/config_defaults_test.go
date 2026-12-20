package core

import (
	"testing"

	"github.com/djalmajr/soho/internal/platform"
)

// TestConsumerDefaultsMatchTheConsumerReads pins the SOH-844 defaults table
// to the fallback each consumer reads when no layer sets the key. The
// literals are the consumers' own, cited at their call sites; the production
// read (Cfg over an empty config and an empty environment, the read every
// consumer makes) must return the consumer's literal for every key, and the
// table must carry the same literal, so `config get` cannot drift from what
// the consumer uses on an unset key.
func TestConsumerDefaultsMatchTheConsumerReads(t *testing.T) {
	cases := []struct {
		key     string
		literal string
		site    string
	}{
		{"update_check", "on", "internal/doctor/doctor.go:783"},
		{"reuse_workers", "on", "internal/cli/roster.go:227, internal/spawn/spawn.go:1730"},
		{"multi_role", "on", "internal/cli/roster.go:228, internal/spawn/spawn.go:790"},
		{"review_reach", "on", "internal/wait/review_reach.go:100-110: only \"off\" silences the advisory, absent keeps it on"},
		{"auto_approve", "off", "internal/cli/roster.go:229, internal/wait/wait.go:448"},
		{"test_strength", "on", "internal/dispatch/dispatch.go:93, internal/wait/test_strength.go:80"},
	}
	for _, tc := range cases {
		t.Run(tc.key, func(t *testing.T) {
			def, ok := ConfigDefaultFor(tc.key)
			if !ok {
				t.Fatalf("%s: key missing from the defaults table (consumer reads %q, %s)", tc.key, tc.literal, tc.site)
			}
			if def != tc.literal {
				t.Errorf("%s: table default %q, consumer reads %q (%s)", tc.key, def, tc.literal, tc.site)
			}
			// The production read over an empty config returns the
			// fallback the consumer passes: the table's entry, and nothing
			// else.
			if got := Cfg(&Config{}, tc.key, def, platform.Env{}); got != tc.literal {
				t.Errorf("%s: Cfg over empty config = %q, want the consumer's %q", tc.key, got, tc.literal)
			}
			// An empty entry is no value: the read falls through to the
			// fallback, exactly as the consumers' Cfg calls do.
			empty := &Config{Entries: map[string]ConfigEntry{tc.key: {Value: ""}}}
			if got := Cfg(empty, tc.key, def, platform.Env{}); got != tc.literal {
				t.Errorf("%s: Cfg over an empty entry = %q, want the consumer's %q", tc.key, got, tc.literal)
			}
		})
	}
}

// TestConfigDefaultForUnknownKeys pins the table's boundary: a key outside
// it is not in the table, so `config get` leaves it to the listing's VALUE
// column and the table never shadows a layer that sets the key.
func TestConfigDefaultForUnknownKeys(t *testing.T) {
	for _, key := range []string{"layout", "max_workers", "state_dir", "approvals", "nope"} {
		if def, ok := ConfigDefaultFor(key); ok {
			t.Errorf("ConfigDefaultFor(%q) = (%q, true), want the key outside the table", key, def)
		}
	}
}
