package core

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/djalmajr/soho/internal/platform"
)

// TestSliceSizeKeysHaveBundledDefaults: config get shows the effective value
// of the SOH-585 keys, so the bundled defaults carry the same values the
// readers fall back to (2nd-stage review, F1).
func TestSliceSizeKeysHaveBundledDefaults(t *testing.T) {
	data, err := os.ReadFile(filepath.Join("..", "..", "skills", "soho", "config.defaults"))
	if err != nil {
		t.Fatal(err)
	}
	want := map[string]string{"brief_max_owned": "8", "brief_max_owned_dirs": "3", "slice_max_minutes": "120", "verify": "on", "verify_timeout_seconds": "300"}
	got := map[string][]string{}
	for _, line := range strings.Split(string(data), "\n") {
		if key, value, ok := strings.Cut(line, "="); ok && want[key] != "" {
			got[key] = append(got[key], value)
		}
	}
	for key, value := range want {
		if len(got[key]) != 1 || got[key][0] != value {
			t.Fatalf("config.defaults %s = %v, want exactly one line %s=%s", key, got[key], key, value)
		}
		if !ConfigValueOk(key, value, platform.Env{}, "") {
			t.Fatalf("the bundled default %s=%s is refused by ConfigValueOk", key, value)
		}
	}
}
