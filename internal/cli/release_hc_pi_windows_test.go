//go:build windows

package cli

import (
	"errors"
	"os"
	"path/filepath"
	"reflect"
	"testing"

	"github.com/djalmajr/soho/internal/core"
	"github.com/djalmajr/soho/internal/pishutdown"
)

// TestReleaseHcManagedPiRefusesUnreadableIndexOnWindows keeps the managed Pi
// shutdown channel's fail-closed proof on the release path in Windows, where
// the supported-path tests in release_hc_test.go are gated out: with a
// recorded managed launch, release refuses because the platform has no
// atomic no-follow open for the launch index
// (internal/platform/regular_open_other.go, where regularNoFollowFlag is 0).
// The refusal exits with the fixed status, names the unsupported cause, and
// writes nothing: tryManagedPiClose returns its permanent refusal at
// internal/cli/release.go:86-87 before the first write, so the roster row,
// the report and its pointer, the launch-index entries and the channel files
// all survive byte-identical and no request.json is published. It sends no
// kill or rm: a release that cannot prove the managed departure never
// touches the terminal.
func TestReleaseHcManagedPiRefusesUnreadableIndexOnWindows(t *testing.T) {
	f := newReleaseHcFixture(t, managedReleaseRules())
	setReleaseHcKind(t, f, "pi")
	report := addReleaseHcReport(t, f, false)
	launch := addManagedPiChannel(t, f, "t7")
	shortManagedBounds(f)
	read := func(path string) []byte {
		t.Helper()
		data, err := os.ReadFile(path)
		if err != nil {
			t.Fatal(err)
		}
		return data
	}
	request := filepath.Join(launch.Dir, "request.json")
	rosterBefore := read(filepath.Join(f.sd, "agents.tsv"))
	pointerBefore := read(core.LastReportPath(f.sd, "worker"))
	reportBefore := read(report)
	indexBefore := snapshotTree(t, filepath.Join(f.sd, "pishutdown"))
	channelBefore := snapshotTree(t, launch.Dir)
	// The comparison must not be vacuous: the fixture really left one index
	// entry and the identity + asset files of the prepared channel.
	if len(indexBefore) != 1 {
		t.Fatalf("fixture launch index entries = %v, want exactly one", indexBefore)
	}
	if _, ok := channelBefore["identity.json"]; !ok {
		t.Fatalf("fixture channel has no identity.json: %v", channelBefore)
	}
	if _, err := os.Stat(request); !os.IsNotExist(err) {
		t.Fatalf("request.json exists before the close: %v", err)
	}
	code, out, errText := f.run(t, "worker", "--close")
	// The fixed user-facing refusal: the permanent-managed diagnostic of
	// release.go wrapping the index lookup error, the kept state, and the
	// explicit force path.
	want := "soho: release: managed Pi launch index is unusable (" +
		pishutdown.ErrUnreadable.Error() + ": " + errors.ErrUnsupported.Error() +
		"); the roster and report were kept; inspect it, then release --close --force\n"
	if code != 4 || out != "" || errText != want {
		t.Fatalf("code=%d out=%q\nstderr %q\nwant   %q", code, out, errText, want)
	}
	if after := read(filepath.Join(f.sd, "agents.tsv")); string(after) != string(rosterBefore) {
		t.Fatalf("the refused release rewrote the roster:\nbefore %q\nafter  %q", rosterBefore, after)
	}
	if after := read(core.LastReportPath(f.sd, "worker")); string(after) != string(pointerBefore) {
		t.Fatalf("the refused release retired the report pointer:\nbefore %q\nafter  %q", pointerBefore, after)
	}
	if after := read(report); string(after) != string(reportBefore) {
		t.Fatalf("the refused release rewrote the report:\nbefore %q\nafter  %q", reportBefore, after)
	}
	if after := snapshotTree(t, filepath.Join(f.sd, "pishutdown")); !reflect.DeepEqual(indexBefore, after) {
		t.Fatalf("the refused release changed the launch index: before %v after %v", indexBefore, after)
	}
	if after := snapshotTree(t, launch.Dir); !reflect.DeepEqual(channelBefore, after) {
		t.Fatalf("the refused release changed the channel files: before %v after %v", channelBefore, after)
	}
	if _, err := os.Stat(request); !os.IsNotExist(err) {
		t.Fatalf("the refused release published a shutdown request: %v", err)
	}
	if kills := hcCallIndexes(f.hcCalls(t), []string{"kill", "t7"}); len(kills) != 0 {
		t.Fatalf("the refused release killed the terminal: %v", kills)
	}
	if rms := hcCallIndexes(f.hcCalls(t), []string{"rm", "t7"}); len(rms) != 0 {
		t.Fatalf("the refused release removed the terminal: %v", rms)
	}
}
