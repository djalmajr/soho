package core

import "testing"

func TestOnceConfigKeys(t *testing.T) {
	for _, key := range []string{"once_max_age_days", "once.env", "once.files", "verify_once"} {
		if !ConfigKeyOk(key) {
			t.Fatalf("ConfigKeyOk(%q) = false, want true", key)
		}
	}
	cases := []struct {
		key, value string
		ok         bool
	}{
		{"once_max_age_days", "14", true},
		{"once_max_age_days", "1", true},
		{"once_max_age_days", "365", true},
		{"once_max_age_days", "0", false},
		{"once_max_age_days", "366", false},
		{"once_max_age_days", "abc", false},
		{"once.env", "", true},
		{"once.env", "FOO,BAR_1", true},
		{"once.env", "1BAD", false},
		{"once.env", "FOO,,BAR", false},
		{"once.files", "", true},
		{"once.files", "gen/out.txt,config.json", true},
		{"once.files", "../escape", false},
		{"once.files", "/absolute", false},
		{"once.files", "a/../../escape", false},
		{"verify_once", "on", true},
		{"verify_once", "off", true},
		{"verify_once", "bogus", false},
		{"verify_once", "", false},
	}
	for _, tc := range cases {
		if got := ConfigValueOk(tc.key, tc.value, nil, ""); got != tc.ok {
			t.Fatalf("ConfigValueOk(%q, %q) = %v, want %v", tc.key, tc.value, got, tc.ok)
		}
	}
}
