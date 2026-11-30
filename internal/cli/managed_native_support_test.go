package cli

import (
	"errors"
	"os"
	"path/filepath"
	"testing"

	"github.com/djalmajr/soho/internal/platform"
	"github.com/djalmajr/soho/internal/workerexit"
)

// noFollowOpenSupported asks the product's own primitive whether this build
// can open a file atomically without following the last symlink:
// platform.OpenRegularFileNoFollow answers errors.ErrUnsupported where the
// open carries no no-follow flag (internal/platform/regular_open_other.go,
// //go:build !unix, mirrored by internal/platform/regular_open_unix.go
// //go:build unix). Every managed native OMP proof and every managed Pi
// launch-index proof in this package reads through it, so a test of one of
// those supported paths runs only where the answer is yes. The probe shape
// follows internal/cli/dispatch_omp_transcript_test.go.
func noFollowOpenSupported(t *testing.T) bool {
	t.Helper()
	probe := filepath.Join(t.TempDir(), "no-follow")
	if err := os.WriteFile(probe, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	file, err := platform.OpenRegularFileNoFollow(probe)
	if errors.Is(err, errors.ErrUnsupported) {
		return false
	}
	if err != nil {
		t.Fatal(err)
	}
	if err := file.Close(); err != nil {
		t.Fatal(err)
	}
	return true
}

// skipUnlessManagedOMPEvidence gates a test of the managed native OMP launch
// supported path (dispatch, compact, reopen, release close, event proof).
// Windows keeps its fail-closed proof in TestDispatchHcManagedOMPCoreRefuses-
// BeforeWrites, which asserts the exact refusal diagnostic, the exit code,
// and that nothing was sent or written there.
func skipUnlessManagedOMPEvidence(t *testing.T) {
	t.Helper()
	if !noFollowOpenSupported(t) {
		t.Skip("managed native OMP launch proof: unsupported on windows (no atomic no-follow open)")
	}
}

// skipUnlessManagedPiIndexReadable gates a test of the managed Pi shutdown
// channel supported path (launch-index proofs on release and dispatch).
// Windows keeps its fail-closed proof in release_hc_pi_windows_test.go.
func skipUnlessManagedPiIndexReadable(t *testing.T) {
	t.Helper()
	if !noFollowOpenSupported(t) {
		t.Skip("managed Pi launch index proof: unsupported on windows (no atomic no-follow open)")
	}
}

// skipUnlessWorkerExitSupervisorBuilt gates a test of the worker-exit
// supervised-launch supported path: internal/workerexit/workerexit_unix.go
// carries //go:build (darwin && !ios) || (linux && !android) and
// internal/workerexit/workerexit_other.go's Supervise answers the fixed
// ErrUnsupported before parsing anything. The probe calls that same entry
// with no control arguments: the parse refuses with the fixed malformed
// error and nothing is claimed, opened or sent. Windows keeps its fail-closed
// proof in cmd/soho TestWorkerExitEntryRouting.
func skipUnlessWorkerExitSupervisorBuilt(t *testing.T) {
	t.Helper()
	if _, err := workerexit.Supervise(nil); errors.Is(err, workerexit.ErrUnsupported) {
		t.Skip("worker-exit supervision: unsupported on this platform (workerexit: unsupported on this platform)")
	}
}
