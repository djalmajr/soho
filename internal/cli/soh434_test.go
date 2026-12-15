package cli

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// SOH-434 item 2: release --force on a worker with an open task prints one
// stderr line naming what may still be held outside soho; without --force,
// or with no open task, nothing new is printed. The exit code is unchanged.
func TestSoh434ReleaseForceWarnsAboutOutsideState(t *testing.T) {
	want := "soho: release: 'worker' had an open task; anything it took outside soho (a lock, a lease, a queue ticket) is still held — check the project's holders\n"

	t.Run("open task with force warns once", func(t *testing.T) {
		f := newReleaseFixture(t, "", "")
		report := filepath.Join(f.state, "reports", "worker.md")
		writeTaskPointer(t, f.state, "worker", report, report)
		r := f.run(t, "worker", "--force")
		if r.code != 0 || strings.Count(r.stderr, want) != 1 || !strings.Contains(r.stdout, "released worker") {
			t.Fatalf("code=%d stdout=%q stderr=%q", r.code, r.stdout, r.stderr)
		}
	})

	t.Run("open task without force stays silent", func(t *testing.T) {
		f := newReleaseFixture(t, "", "")
		report := filepath.Join(f.state, "reports", "worker.md")
		writeTaskPointer(t, f.state, "worker", report, report)
		addReleaseReport(t, f.state, "worker", false)
		r := f.run(t, "worker")
		if r.code != 0 || strings.Contains(r.stderr, "took outside soho") {
			t.Fatalf("code=%d stdout=%q stderr=%q", r.code, r.stdout, r.stderr)
		}
	})

	t.Run("no open task with force stays silent", func(t *testing.T) {
		f := newReleaseFixture(t, "", "")
		r := f.run(t, "worker", "--force")
		if r.code != 0 || strings.Contains(r.stderr, "took outside soho") {
			t.Fatalf("code=%d stdout=%q stderr=%q", r.code, r.stdout, r.stderr)
		}
	})

	t.Run("legacy task file with force warns", func(t *testing.T) {
		f := newReleaseFixture(t, "", "")
		if err := os.WriteFile(filepath.Join(f.state, "task-worker"), []byte("task\n"), 0o600); err != nil {
			t.Fatal(err)
		}
		r := f.run(t, "worker", "--force")
		if r.code != 0 || strings.Count(r.stderr, want) != 1 {
			t.Fatalf("code=%d stdout=%q stderr=%q", r.code, r.stdout, r.stderr)
		}
	})

	// F1: the legacy done marker (release.go:1197) closes the task; without the
	// marker check this subtest would see the warning line and fail.
	t.Run("legacy done task file with force stays silent", func(t *testing.T) {
		f := newReleaseFixture(t, "", "")
		if err := os.WriteFile(filepath.Join(f.state, "task-worker"), []byte("implementer: t \u2713\n"), 0o600); err != nil {
			t.Fatal(err)
		}
		r := f.run(t, "worker", "--force")
		if r.code != 0 || strings.Contains(r.stderr, "took outside soho") {
			t.Fatalf("code=%d stdout=%q stderr=%q", r.code, r.stdout, r.stderr)
		}
	})

	// F1: a valid retired pointer (current="") is exclusive (release.go:1187-1191):
	// it closes the task even when an open legacy file remains.
	t.Run("retired pointer with force stays silent", func(t *testing.T) {
		f := newReleaseFixture(t, "", "")
		report := filepath.Join(f.state, "reports", "worker.md")
		writeTaskPointer(t, f.state, "worker", report, "")
		if err := os.WriteFile(filepath.Join(f.state, "task-worker"), []byte("implementer: t\n"), 0o600); err != nil {
			t.Fatal(err)
		}
		r := f.run(t, "worker", "--force")
		if r.code != 0 || strings.Contains(r.stderr, "took outside soho") {
			t.Fatalf("code=%d stdout=%q stderr=%q", r.code, r.stdout, r.stderr)
		}
	})

	// F1: an invalid pointer falls back to the legacy file (release.go:1192-1197):
	// an open legacy file warns even though a pointer file exists.
	t.Run("invalid pointer falls back to legacy file", func(t *testing.T) {
		f := newReleaseFixture(t, "", "")
		if err := os.WriteFile(filepath.Join(f.state, "task-report-worker.json"), []byte("not json\n"), 0o600); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(f.state, "task-worker"), []byte("implementer: t\n"), 0o600); err != nil {
			t.Fatal(err)
		}
		r := f.run(t, "worker", "--force")
		if r.code != 0 || strings.Count(r.stderr, want) != 1 {
			t.Fatalf("code=%d stdout=%q stderr=%q", r.code, r.stdout, r.stderr)
		}
	})
}
