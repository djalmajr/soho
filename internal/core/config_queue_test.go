package core

import (
	"runtime"
	"testing"
)

func TestQueueNiceKnownAndValidated(t *testing.T) {
	if !ConfigKeyOk("queue_nice") {
		t.Fatal("ConfigKeyOk(queue_nice) = false, want a known machine key")
	}
	for _, scalar := range ConfigScalarKeys {
		if scalar == "queue_nice" {
			t.Fatal("queue_nice joined ConfigScalarKeys; machine keys stay out of the frozen listing")
		}
	}
	for _, v := range []string{"0", "1", "10", "19"} {
		if !ConfigValueOk("queue_nice", v, nil, "") {
			t.Fatalf("ConfigValueOk(queue_nice, %q) = false, want valid", v)
		}
	}
	for _, v := range []string{"", "-1", "20", "1.5", "high"} {
		if ConfigValueOk("queue_nice", v, nil, "") {
			t.Fatalf("ConfigValueOk(queue_nice, %q) = true, want invalid", v)
		}
	}
}

func TestQueueMachineKeysKnownAndValidated(t *testing.T) {
	for _, key := range []string{"queue_dir", "queue_slots", "queue_aging_minutes", "queue_max_hold_minutes", "queue_max_load_per_core", "queue_min_memory_percent", "queue_pressure_wait_minutes", "queue_nice", "queue_reserve_percent", "queue_start_gap_seconds"} {
		if !ConfigKeyOk(key) {
			t.Fatalf("ConfigKeyOk(%q) = false, want a known machine key", key)
		}
		for _, scalar := range ConfigScalarKeys {
			if scalar == key {
				t.Fatalf("%q joined ConfigScalarKeys; machine keys stay out of the frozen listing", key)
			}
		}
	}

	// An absolute path in the host's own form: "/tmp/queue" has no volume
	// and is not absolute on Windows.
	absolute := "/tmp/queue"
	if runtime.GOOS == "windows" {
		absolute = `C:\queue`
	}
	valid := map[string][]string{
		"queue_dir":                   {"", absolute, "~/queue", "~", `~\queue`},
		"queue_slots":                 {"0", "1", "2", "16"},
		"queue_aging_minutes":         {"0", "1", "60", "1440"},
		"queue_max_hold_minutes":      {"0", "1", "60", "1440"},
		"queue_max_load_per_core":     {"0", "1", "1.5", ".5", "100"},
		"queue_min_memory_percent":    {"0", "1", "10", "90"},
		"queue_pressure_wait_minutes": {"0", "1", "5", "1440"},
		"queue_nice":                  {"0", "1", "10", "19"},
		"queue_reserve_percent":       {"0", "1", "20", "90"},
		"queue_start_gap_seconds":     {"0", "1", "30", "600"},
	}
	for key, values := range valid {
		for _, v := range values {
			if !ConfigValueOk(key, v, nil, "") {
				t.Fatalf("ConfigValueOk(%q,%q) = false, want valid", key, v)
			}
		}
	}
	invalid := map[string][]string{
		"queue_dir":                   {"relative/path", "queue", "./queue"},
		"queue_slots":                 {"", "-1", "1.5", "two"},
		"queue_aging_minutes":         {"", "-1", "1.5", "soon"},
		"queue_max_hold_minutes":      {"", "-1", "1441", "1.5"},
		"queue_max_load_per_core":     {"", "-1", "1,5", "nan", "inf", "+Inf", "999999999999999999999", "101"},
		"queue_min_memory_percent":    {"", "-1", "91", "1.5", "soon"},
		"queue_pressure_wait_minutes": {"", "-1", "1441", "1.5"},
		"queue_nice":                  {"", "-1", "20", "1.5"},
		"queue_reserve_percent":       {"", "-1", "91", "1.5", "soon"},
		"queue_start_gap_seconds":     {"", "-1", "601", "1.5", "soon"},
	}
	for key, values := range invalid {
		for _, v := range values {
			if ConfigValueOk(key, v, nil, "") {
				t.Fatalf("ConfigValueOk(%q,%q) = true, want invalid", key, v)
			}
		}
	}
}
