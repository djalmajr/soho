package wait

// SOH-1017 settle side effects: a non-observe done settle writes the
// report-read mark and warns once per report when the settled report
// lacks its role's final form; --observe writes neither.

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestReadReportSettleWritesMarkAndWarnsOnce(t *testing.T) {
	o := newObserveFixture(t)
	if err := os.WriteFile(o.report, []byte(readReportPortuguese), 0o600); err != nil {
		t.Fatal(err)
	}
	mark := filepath.Join(o.sd, "wait", "worker."+reportReadMarker)
	if _, err := os.Stat(mark); !os.IsNotExist(err) {
		t.Fatalf("mark exists before any settle: %v", err)
	}
	code, msg, out, stderr := o.cmd(t, "worker", "--timeout", "5000")
	if code != 0 || msg != "" {
		t.Fatalf("first wait code=%d msg=%q out=%q stderr=%q", code, msg, out, stderr)
	}
	if !strings.Contains(out, `"status":"done"`) {
		t.Fatalf("out=%q, want done", out)
	}
	if !strings.Contains(stderr, "has no \"## Files changed\" section; the role requires that exact title") {
		t.Fatalf("stderr=%q, want the final-form warning", stderr)
	}
	if got, err := os.ReadFile(mark); err != nil {
		t.Fatalf("settle wrote no read mark: %v", err)
	} else if !strings.HasPrefix(string(got), o.report+"\t") {
		t.Fatalf("mark=%q, want the report path and an identity", got)
	}
	// Second wait on the same report: warning does not repeat.
	code, msg, _, stderr2 := o.cmd(t, "worker", "--timeout", "5000")
	if code != 0 || msg != "" {
		t.Fatalf("second wait code=%d msg=%q stderr=%q", code, msg, stderr2)
	}
	if strings.Contains(stderr2, "has no \"## Files changed\" section") {
		t.Fatalf("second wait repeated the final-form warning: %q", stderr2)
	}
}

func TestReadReportObserveWritesNoMarkAndNoWarning(t *testing.T) {
	o := newObserveFixture(t)
	if err := os.WriteFile(o.report, []byte(readReportPortuguese), 0o600); err != nil {
		t.Fatal(err)
	}
	code, msg, out, stderr := o.cmd(t, "worker", "--observe", "--timeout", "5000")
	if code != 0 || msg != "" {
		t.Fatalf("observe code=%d msg=%q out=%q stderr=%q", code, msg, out, stderr)
	}
	if !strings.Contains(out, `"observe":true`) {
		t.Fatalf("out=%q, want the observe line", out)
	}
	if _, err := os.Stat(filepath.Join(o.sd, "wait", "worker."+reportReadMarker)); !os.IsNotExist(err) {
		t.Fatalf("--observe wrote the read mark: %v", err)
	}
	if strings.Contains(stderr, "has no \"## Files changed\" section") {
		t.Fatalf("--observe warned about the final form: %q", stderr)
	}
}
