package wait

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/djalmajr/soho/internal/core"
)

const soh994Limit = int64(5120) << 20

type soh994Size struct {
	bytes int64
	whole bool
}

// soh994Fixture is a finished worker with registered copies, whose sizes come
// from the test by folder name.
func soh994Fixture(t *testing.T, sizes map[string]soh994Size, owners map[string]string) (*metricsFixture, map[string]string) {
	t.Helper()
	m := newMetricsFixture(t, "off", metricsImplementerRoster, "# Report\n\n- [done] x\n", metricsBriefBackend, "")
	paths := map[string]string{}
	var rows []core.CopyRow
	for name, owner := range owners {
		path := filepath.Join(m.sd, name)
		if err := os.MkdirAll(path, 0o700); err != nil {
			t.Fatal(err)
		}
		paths[name] = path
		rows = append(rows, core.CopyRow{Path: path, Owner: owner, Pane: "p1", Created: "2026-01-01T00:00:00Z", Source: "-", Origin: "mutation-copy"})
	}
	if err := core.WriteCopies(m.sd, rows); err != nil {
		t.Fatal(err)
	}
	old := settledCopySize
	settledCopySize = func(_ context.Context, path string) (int64, bool) {
		size := sizes[filepath.Base(path)]
		return size.bytes, size.whole
	}
	t.Cleanup(func() { settledCopySize = old })
	return m, paths
}

func soh994Lines(stderr string) []string {
	var out []string
	for _, line := range strings.Split(stderr, "\n") {
		if strings.Contains(line, "copy_warn_mb") {
			out = append(out, line)
		}
	}
	return out
}

func TestSoh994WaitWarnsPerLargeCopyOnce(t *testing.T) {
	m, paths := soh994Fixture(t, map[string]soh994Size{
		"exact": {soh994Limit, true}, "over": {soh994Limit + 1, true},
		"partial-over": {2 * soh994Limit, false}, "partial-under": {soh994Limit - 1, false},
		"theirs": {2 * soh994Limit, true}, "nobodys": {2 * soh994Limit, true},
	}, map[string]string{"exact": "worker", "over": "worker", "partial-over": "worker", "partial-under": "worker", "theirs": "other", "nobodys": "-"})
	stdout, stderr, code := m.run(t)
	lines := soh994Lines(stderr)
	if code != 0 || !strings.Contains(stdout, `"status":"done"`) || strings.Contains(stdout, "copy_warn") || len(lines) != 2 {
		t.Fatalf("code=%d stdout=%q lines=%q", code, stdout, lines)
	}
	for i, want := range []string{
		paths["over"] + " of 'worker' has 5.0 GB, over copy_warn_mb=5120;",
		paths["partial-over"] + " of 'worker' has at least 10.0 GB, over copy_warn_mb=5120;",
	} {
		if !strings.Contains(lines[i], want) {
			t.Errorf("line %q lacks %q", lines[i], want)
		}
	}
	if !strings.Contains(lines[0], core.CopyReleaseCommand(paths["over"])) {
		t.Errorf("no release command: %q", lines[0])
	}
	if _, stderr, _ := m.run(t); len(soh994Lines(stderr)) != 0 {
		t.Fatalf("the second wait warned again: %q", stderr)
	}
}

func TestSoh994LimitKey(t *testing.T) {
	for _, tc := range []struct {
		value string
		want  int
		text  string
	}{
		{"0", 0, ""},
		{"1", 1, "over copy_warn_mb=1;"},
		{"6000", 0, ""},
		{"-1", 2, "invalid value '-1' for copy_warn_mb; using the default 5120"},
	} {
		t.Run(tc.value, func(t *testing.T) {
			m, _ := soh994Fixture(t, map[string]soh994Size{"c": {soh994Limit + 1, true}}, map[string]string{"c": "worker"})
			m.ctx.Entries["copy_warn_mb"] = core.ConfigEntry{Value: tc.value}
			_, stderr, code := m.run(t)
			if lines := soh994Lines(stderr); code != 0 || len(lines) != tc.want || !strings.Contains(stderr, tc.text) {
				t.Fatalf("code=%d lines=%q; want %d with %q", code, lines, tc.want, tc.text)
			}
		})
	}
}

func TestSoh994ObserveDoesNotMeasure(t *testing.T) {
	m, _ := soh994Fixture(t, nil, map[string]string{"c": "worker"})
	settledCopySize = func(context.Context, string) (int64, bool) {
		t.Error("--observe measured a copy")
		return 2 * soh994Limit, true
	}
	if _, stderr, _ := m.runObserve(t); len(soh994Lines(stderr)) != 0 {
		t.Fatalf("--observe warned: %q", stderr)
	}
}

// One deadline serves all the copies of the settle: six walks that never end
// by themselves, more than the ones that run together, end with it.
func TestSoh994OneDeadlineForTheSettle(t *testing.T) {
	if settledCopySizeTimeout != 2*time.Second {
		t.Fatalf("the settle measures for %s, want 2s", settledCopySizeTimeout)
	}
	owners := map[string]string{}
	for _, name := range []string{"a", "b", "c", "d", "e", "f"} {
		owners[name] = "worker"
	}
	m, _ := soh994Fixture(t, nil, owners)
	deadlines := make(chan time.Time, 6)
	settledCopySize = func(ctx context.Context, _ string) (int64, bool) {
		at, ok := ctx.Deadline()
		if !ok {
			t.Error("a walk has no deadline")
			return 0, false
		}
		deadlines <- at
		<-ctx.Done()
		return 2 * soh994Limit, false
	}
	old := settledCopySizeTimeout
	settledCopySizeTimeout = 50 * time.Millisecond
	t.Cleanup(func() { settledCopySizeTimeout = old })
	_, stderr, _ := m.run(t)
	if lines := soh994Lines(stderr); len(lines) != 6 || strings.Count(stderr, "has at least 10.0 GB") != 6 {
		t.Fatalf("lines = %q", lines)
	}
	first := <-deadlines
	for range 5 {
		if at := <-deadlines; !at.Equal(first) {
			t.Fatalf("two deadlines in one settle: %s and %s", first, at)
		}
	}
}

// A worker that cannot write the state folder leaves its registration in the
// queue: that copy counts too.
func TestSoh994QueuedCopyWarns(t *testing.T) {
	m, _ := soh994Fixture(t, map[string]soh994Size{"queued": {soh994Limit + 1, true}}, nil)
	m.env["TMPDIR"] = t.TempDir()
	path := filepath.Join(t.TempDir(), "queued")
	if err := os.Mkdir(path, 0o700); err != nil {
		t.Fatal(err)
	}
	if _, err := core.QueueCopy(m.env, filepath.Base(m.sd), m.sd, core.CopyRow{Path: path, Owner: "worker", Pane: "p1", Created: "2026-01-01T00:00:00Z", Source: "-", Origin: "mutation-copy"}); err != nil {
		t.Fatal(err)
	}
	if _, stderr, _ := m.run(t); len(soh994Lines(stderr)) != 1 || !strings.Contains(stderr, path) {
		t.Fatalf("stderr=%q; want one warning for the queued copy", stderr)
	}
}

// A wait that warned about nothing keeps no marker: a copy that grew past the
// limit is still named by the next wait on the same report.
func TestSoh994NoWarningLeavesNoMarker(t *testing.T) {
	sizes := map[string]soh994Size{"c": {soh994Limit, true}}
	m, _ := soh994Fixture(t, sizes, map[string]string{"c": "worker"})
	if _, stderr, _ := m.run(t); len(soh994Lines(stderr)) != 0 {
		t.Fatalf("a copy at the limit warned: %q", stderr)
	}
	sizes["c"] = soh994Size{soh994Limit + 1, true}
	if _, stderr, _ := m.run(t); len(soh994Lines(stderr)) != 1 {
		t.Fatalf("the grown copy was not named: %q", stderr)
	}
}
