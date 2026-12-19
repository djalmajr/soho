package core

import "testing"

// SOH-835 stage 1: test_strength is a key the config entries accept without
// joining the frozen listing order, exactly like update_check and
// config_override_warnings, and no near-miss spelling joins by accident.
func TestSoh835ConfigKeyOkAcceptsTestStrength(t *testing.T) {
	if !ConfigKeyOk("test_strength") {
		t.Fatalf("ConfigKeyOk(test_strength) = false, want true")
	}
	for _, key := range []string{"test_strength_off", "test-strength", "strength", "test"} {
		if ConfigKeyOk(key) {
			t.Fatalf("ConfigKeyOk(%q) = true, want false", key)
		}
	}
}
