package core

import (
	"runtime"
	"testing"
)

func TestQueueMachineKeysKnownAndValidated(t *testing.T) {
	for _, key := range []string{"queue_dir", "queue_slots", "queue_aging_minutes"} {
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
		"queue_dir":           {"", absolute, "~/queue", "~", `~\queue`},
		"queue_slots":         {"1", "2", "16"},
		"queue_aging_minutes": {"0", "1", "60", "1440"},
	}
	for key, values := range valid {
		for _, v := range values {
			if !ConfigValueOk(key, v, nil, "") {
				t.Fatalf("ConfigValueOk(%q,%q) = false, want valid", key, v)
			}
		}
	}
	invalid := map[string][]string{
		"queue_dir":           {"relative/path", "queue", "./queue"},
		"queue_slots":         {"", "0", "-1", "1.5", "two"},
		"queue_aging_minutes": {"", "-1", "1.5", "soon"},
	}
	for key, values := range invalid {
		for _, v := range values {
			if ConfigValueOk(key, v, nil, "") {
				t.Fatalf("ConfigValueOk(%q,%q) = true, want invalid", key, v)
			}
		}
	}
}
