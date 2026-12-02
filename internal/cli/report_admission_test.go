package cli

// SOH-560 admission contract for `soho report` on the agent branch: the
// pointer is decided before any text read. A peer's nested path, a linked
// final report and an over-cap nested report all reach the ordinary absence
// message with exit 1 (no partial text, no followed link), while the
// explicit --file read and the out-of-state-tree (scratch-shaped) pointer
// keep their historical raw behavior.

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/djalmajr/soho/internal/core"
)

func TestReportPeerNestedPointerRefused(t *testing.T) {
	env, cwd, sd, _ := reportFixture(t)
	peer := filepath.Join(sd, "reports", "other", "worker-x.md")
	if err := os.MkdirAll(filepath.Dir(peer), 0o700); err != nil {
		t.Fatal(err)
	}
	writeReportFixtureFile(t, peer, "# peer report\n")
	writeReportFixtureFile(t, core.LastReportPath(sd, "worker"), peer+"\n")
	code, out, stderr := runIn(t, []string{"report", "worker", "--json"}, env, cwd)
	if code != 1 || strings.Contains(out, "peer report") || !strings.Contains(stderr, "no report for worker") {
		t.Fatalf("code=%d out=%q stderr=%q, want the peer nested pointer to be the ordinary absence", code, out, stderr)
	}
}

func TestReportLinkedNestedFinalRefused(t *testing.T) {
	env, cwd, sd, _ := reportFixture(t)
	target := filepath.Join(sd, "elsewhere.md")
	writeReportFixtureFile(t, target, "# linked body\n")
	dir := filepath.Join(sd, "reports", "worker")
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	linked := filepath.Join(dir, "worker-x.md")
	if err := os.Symlink(target, linked); err != nil {
		t.Skipf("the test user cannot create symlinks: %v", err)
	}
	writeReportFixtureFile(t, core.LastReportPath(sd, "worker"), linked+"\n")
	code, out, stderr := runIn(t, []string{"report", "worker", "--json"}, env, cwd)
	if code != 1 || strings.Contains(out, "linked body") || !strings.Contains(stderr, "no report for worker") {
		t.Fatalf("code=%d out=%q stderr=%q, want the linked final report refused without following it", code, out, stderr)
	}
}

func TestReportOversizeNestedRefused(t *testing.T) {
	env, cwd, sd, _ := reportFixture(t)
	nested := filepath.Join(sd, "reports", "worker", "worker-x.md")
	if err := os.MkdirAll(filepath.Dir(nested), 0o700); err != nil {
		t.Fatal(err)
	}
	writeReportFixtureFile(t, nested, strings.Repeat("x", 1<<20+1))
	writeReportFixtureFile(t, core.LastReportPath(sd, "worker"), nested+"\n")
	code, _, stderr := runIn(t, []string{"report", "worker", "--json"}, env, cwd)
	if code != 1 || !strings.Contains(stderr, "no report for worker") {
		t.Fatalf("code=%d stderr=%q, want the over-cap nested report refused, never truncated", code, stderr)
	}
}

func TestReportFileFlagKeepsRawRead(t *testing.T) {
	env, cwd, sd, _ := reportFixture(t)
	peer := filepath.Join(sd, "reports", "other", "worker-x.md")
	if err := os.MkdirAll(filepath.Dir(peer), 0o700); err != nil {
		t.Fatal(err)
	}
	writeReportFixtureFile(t, peer, reportFixtureText)
	code, out, stderr := runIn(t, []string{"report", "--file", peer, "--json"}, env, cwd)
	if code != 0 {
		t.Fatalf("code=%d stderr=%q, want --file to keep reading any path raw", code, stderr)
	}
	if got := parseReportOutput(t, out); got.ReportPath != peer {
		t.Fatalf("path=%q, want the explicit --file path", got.ReportPath)
	}
}

func TestReportScratchPointerKeepsRawRead(t *testing.T) {
	env, cwd, sd, _ := reportFixture(t)
	scratch := filepath.Join(t.TempDir(), "soho", "ws", "reports", "worker-x.md")
	if err := os.MkdirAll(filepath.Dir(scratch), 0o700); err != nil {
		t.Fatal(err)
	}
	writeReportFixtureFile(t, scratch, reportFixtureText)
	writeReportFixtureFile(t, core.LastReportPath(sd, "worker"), scratch+"\n")
	code, out, stderr := runIn(t, []string{"report", "worker", "--json"}, env, cwd)
	if code != 0 {
		t.Fatalf("code=%d stderr=%q, want the scratch-shaped pointer to keep the historical raw read", code, stderr)
	}
	if got := parseReportOutput(t, out); got.ReportPath != scratch {
		t.Fatalf("path=%q, want the scratch pointer path", got.ReportPath)
	}
}

// TestReportEmptyNestedSwap: the release-path delivered gate is the anchored
// stat: a nested final entry replaced for a relative in-tree link counts as
// no report, while a flat symlink keeps the historical followed stat.
func TestReportEmptyNestedSwap(t *testing.T) {
	_, _, sd, _ := reportFixture(t)
	dir := filepath.Join(sd, "reports", "worker")
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	nested := filepath.Join(dir, "worker-x.md")
	writeReportFixtureFile(t, nested, "# report\n")
	if reportEmpty(sd, "worker", nested) {
		t.Fatal("reportEmpty on the regular nested report, want delivered")
	}
	twin := filepath.Join(dir, "twin.md")
	writeReportFixtureFile(t, twin, "# report\n")
	if err := os.Remove(nested); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink("twin.md", nested); err != nil {
		t.Skipf("the test user cannot create symlinks: %v", err)
	}
	if !reportEmpty(sd, "worker", nested) {
		t.Fatal("reportEmpty accepted an in-tree link swapped into the nested report")
	}
	elseFile := filepath.Join(sd, "elsewhere.md")
	writeReportFixtureFile(t, elseFile, "# elsewhere\n")
	flatLink := filepath.Join(sd, "reports", "flat-link.md")
	if err := os.MkdirAll(filepath.Join(sd, "reports"), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(elseFile, flatLink); err != nil {
		t.Fatal(err)
	}
	if reportEmpty(sd, "worker", flatLink) {
		t.Fatal("reportEmpty stopped following a flat symlink, changing historical behavior")
	}
}

// TestPromoteNestedPointerForms: a pointer whose nested final entry is a link
// refuses promotion; the worker's own regular nested report promotes as any
// other delivered report.
func TestPromoteNestedPointerForms(t *testing.T) {
	_, _, sd, _ := reportFixture(t)
	dir := filepath.Join(sd, "reports", "worker")
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	nested := filepath.Join(dir, "worker-x.md")
	writeReportFixtureFile(t, nested, "# report\n")
	writeReportFixtureFile(t, core.LastReportPath(sd, "worker"), nested+"\n")
	if pointer, refusal, code := promoteReportPointer(sd, "worker"); refusal != "" || code != 0 || pointer != nested {
		t.Fatalf("promote=(%q, %q, %d), want the regular nested pointer accepted", pointer, refusal, code)
	}
	twin := filepath.Join(dir, "twin.md")
	writeReportFixtureFile(t, twin, "# report\n")
	if err := os.Remove(nested); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink("twin.md", nested); err != nil {
		t.Skipf("the test user cannot create symlinks: %v", err)
	}
	if _, refusal, code := promoteReportPointer(sd, "worker"); refusal == "" || code != promoteRefused {
		t.Fatalf("promote refusal=%q code=%d, want the linked nested pointer refused", refusal, code)
	}
}
