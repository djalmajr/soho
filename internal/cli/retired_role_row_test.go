package cli

// An old sub-orchestrator roster row stays readable and releasable: status
// reports it and release --close closes it like any worker. The slice
// refuses new openings only; the row keeps its exact lifecycle.

import (
	"bytes"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/djalmajr/soho/internal/platform"
)

func TestRetiredRoleRowStaysReadableForStatusAndRelease(t *testing.T) {
	f := newReleaseFixture(t, "idle", "")
	f.env["SOHO_LANES"] = "off"
	row := strings.Join([]string{"worker", "p-worker", "grok", "sub-orchestrator", "xai", "1", f.cwd, "now", "grok-4.7", "full", "sub-orchestrator", "build"}, "\t")
	if err := os.WriteFile(filepath.Join(f.state, "agents.tsv"), []byte("# header\n"+row+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	runCLI := func(args ...string) (int, string, string) {
		oldOut, oldErr := platform.Stdout, platform.Stderr
		var out, stderr bytes.Buffer
		platform.Stdout, platform.Stderr = &out, &stderr
		code := Run(args, f.env)
		platform.Stdout, platform.Stderr = oldOut, oldErr
		return code, out.String(), stderr.String()
	}
	// status reads the row: the agent is known, not an unknown agent.
	code, out, stderr := runCLI("status", "worker")
	if code != 0 || !strings.Contains(out, "worker") || strings.Contains(out, "unknown-agent") {
		t.Fatalf("status exit=%d out=%q stderr=%q", code, out, stderr)
	}
	// With its report, release --close closes the worker like any other.
	addReleaseReport(t, f.state, "worker", false)
	r := f.run(t, "worker", "--close")
	if r.code != 0 {
		t.Fatalf("release exit=%d stdout=%q stderr=%q", r.code, r.stdout, r.stderr)
	}
	if n := countArgvPrefix(r.calls, []string{"pane", "close"}); n == 0 {
		t.Fatalf("release never closed the pane: %#v", r.calls)
	}
	if after, err := os.ReadFile(filepath.Join(f.state, "agents.tsv")); err != nil || strings.Contains(string(after), "sub-orchestrator") {
		t.Fatalf("release left the row behind: %q err=%v", after, err)
	}
}
