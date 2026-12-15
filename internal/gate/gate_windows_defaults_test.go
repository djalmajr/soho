//go:build windows

package gate

import (
	"testing"

	queuepkg "github.com/djalmajr/soho/internal/queue"
)

// TestSoh540VerifiedHeldSlotWindowsStubIsFalse proves the Windows stub
// of the production predicate (round-2 review F1): no slot can be held
// through fd 3 there, so it is always false. Runs in the Windows CI job.
func TestSoh540VerifiedHeldSlotWindowsStubIsFalse(t *testing.T) {
	if verifiedHeldSlot(queuepkg.Options{}) {
		t.Fatal("verifiedHeldSlot = true on Windows, want the constant false stub")
	}
}
