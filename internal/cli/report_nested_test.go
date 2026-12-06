package cli

// SOH-560 consumer contract for `soho report`: the command reads the
// pointer's path as written, so an isolated worker's report under the
// nested state dir <sd>/reports/<agent>/<name> is consumed exactly like a
// flat one — same identity, same parsed counts — with no layout knowledge
// beyond the pointer.

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/djalmajr/soho/internal/core"
)

func TestReportNestedPointer(t *testing.T) {
	env, cwd, sd, report := reportFixture(t)
	body, err := os.ReadFile(report)
	if err != nil {
		t.Fatal(err)
	}
	nested := filepath.Join(sd, "reports", "worker", filepath.Base(report))
	if err := os.MkdirAll(filepath.Dir(nested), 0o700); err != nil {
		t.Fatal(err)
	}
	writeReportFixtureFile(t, nested, string(body))
	writeReportFixtureFile(t, core.LastReportPath(sd, "worker"), nested+"\n")
	code, out, stderr := runIn(t, []string{"report", "worker", "--json"}, env, cwd)
	if code != 0 {
		t.Fatalf("code=%d stderr=%q, want the nested report consumed", code, stderr)
	}
	got := parseReportOutput(t, out)
	if got.Agent != "worker" || got.ReportPath != nested {
		t.Fatalf("identity: agent=%q path=%q, want worker at the nested path %q", got.Agent, got.ReportPath, nested)
	}
	if got.Counts.Done != 1 || got.Counts.Partial != 1 || got.Counts.Skipped != 1 {
		t.Fatalf("counts: %+v, want the same parse as the flat fixture", got.Counts)
	}
	if !got.TestLayers.Found || got.TestLayers.Pass != 1 || got.TestLayers.Fail != 1 {
		t.Fatalf("test layers: %+v, want the same parse as the flat fixture", got.TestLayers)
	}
}
