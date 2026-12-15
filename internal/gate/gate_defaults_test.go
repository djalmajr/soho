package gate

import (
	"runtime"
	"testing"
)

// TestSoh540GateGOOSInitializerMatchesRuntime exercises the production
// initializer of gateGOOS (SOH-540 F4, round-2 review F1): the seam tests
// swap gateGOOS, so nothing else proves the shipped value follows the
// platform the binary was built for instead of a hardcoded host.
func TestSoh540GateGOOSInitializerMatchesRuntime(t *testing.T) {
	if gateGOOS != runtime.GOOS {
		t.Fatalf("gateGOOS=%q, want the production initializer runtime.GOOS=%q", gateGOOS, runtime.GOOS)
	}
}
