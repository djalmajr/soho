package cli

// SOH-563: the gc --yes copy summary leads with the per-volume free-space
// line ("volume free: <before> -> <after> (<signed delta>, includes other
// processes' activity) on <parent>", or "volume free: not measured on
// <parent>") and only then, on its own line, the logical size of the
// removed copies ("copies removed: <size> (logical size)"). The delta is
// the volume's, so it covers concurrent activity too; the exact lines and
// their order are pinned for a positive, a zero, a negative and an
// unavailable measurement.

import (
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/djalmajr/soho/internal/core"
	"github.com/djalmajr/soho/internal/platform"
)

// soh563RunGc removes one 7 B copy (a single "payload" file) under a
// simulated volume whose free space reads 100 GiB before the removal and
// 100 GiB + delta after it (unavailable when failBefore). It returns the
// copy's parent directory and the gc --yes stdout.
func soh563RunGc(t *testing.T, delta int64, failBefore bool) (string, string) {
	t.Helper()
	f := gcEmptyFixture(t)
	copyPath := filepath.Join(f.tmp, "parent-0", "copy")
	writeFileAt(t, filepath.Join(copyPath, "data"), "payload", platform.Now().Add(-3*time.Hour))
	f.writeCopies(t, []core.CopyRow{{Path: copyPath, Owner: "ghost", Pane: "-", Created: core.FrictionISO(platform.Now().Add(-3 * time.Hour)), Source: "-", Origin: "add"}})
	oldDevice, oldDisk := platform.DiskDevice, platform.DiskFree
	t.Cleanup(func() { platform.DiskDevice, platform.DiskFree = oldDevice, oldDisk })
	platform.DiskDevice = func(path string) (string, bool) { return "device-0", true }
	calls := 0
	platform.DiskFree = func(path string) (int64, int64, bool) {
		if path == f.stateDir(t) {
			return 60 << 30, 100 << 30, true // the existing pressure read
		}
		calls++
		if calls == 1 {
			return 100 << 30, 200 << 30, !failBefore
		}
		return (100 << 30) + delta, 200 << 30, !failBefore
	}
	code, out, errOut := f.run(t, f.env, "gc", "--yes")
	if code != 0 || errOut != "" {
		t.Fatalf("code=%d out=%q err=%q; want a clean gc --yes", code, out, errOut)
	}
	return filepath.Dir(copyPath), out
}

// soh563WantSummary asserts the volume line immediately precedes the
// copies-removed line (the two exact lines, adjacent, in that order) and
// that the old "freed:" summary is gone.
func soh563WantSummary(t *testing.T, out, volumeLine string) {
	t.Helper()
	want := volumeLine + "\ncopies removed: 7 B (logical size)\n"
	if !strings.Contains(out, want) {
		t.Fatalf("stdout=%q; want the adjacent summary:\n%s", out, want)
	}
	if strings.Contains(out, "freed:") || strings.Contains(out, "see volume free below") {
		t.Fatalf("stdout=%q; the old freed summary must be gone", out)
	}
	if strings.Index(out, volumeLine) > strings.Index(out, "copies removed:") {
		t.Fatalf("stdout=%q; the volume line must come first", out)
	}
}

func TestSoh563VolumePositiveDeltaFirst(t *testing.T) {
	parent, out := soh563RunGc(t, 6<<30, false)
	soh563WantSummary(t, out, "volume free: 100.0 GB -> 106.0 GB (+6.0 GB, includes other processes' activity) on "+parent)
}

func TestSoh563VolumeZeroDeltaFirst(t *testing.T) {
	parent, out := soh563RunGc(t, 0, false)
	soh563WantSummary(t, out, "volume free: 100.0 GB -> 100.0 GB (+0 B, includes other processes' activity) on "+parent)
}

func TestSoh563VolumeNegativeDeltaFirst(t *testing.T) {
	parent, out := soh563RunGc(t, -6<<30, false)
	soh563WantSummary(t, out, "volume free: 100.0 GB -> 94.0 GB (-6.0 GB, includes other processes' activity) on "+parent)
}

func TestSoh563VolumeNotMeasuredFirst(t *testing.T) {
	parent, out := soh563RunGc(t, 6<<30, true)
	soh563WantSummary(t, out, "volume free: not measured on "+parent)
	if strings.Contains(out, "(+") || strings.Contains(out, "(-") {
		t.Fatalf("stdout=%q; an unmeasured volume carries no delta", out)
	}
}
