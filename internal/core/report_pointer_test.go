package core

// SOH-560 admission tests for the shared pointer classification: the raw
// consumers' one decision point before any follow, listing or completion
// check. Every historical form classifies as Other (the raw behavior does
// not move), the expected worker's own single-level nested path classifies
// as eligible with Lstat-verified real components, and every ambiguous or
// peer shape — another worker's directory, a planted link at any level, a
// nonregular final entry, a deeper path, an expected agent that cannot own
// a directory — is refused. The state root is honored in its configured and
// its canonical spelling. The confined text read accepts the eligible form,
// refuses over-cap and linked finals instead of truncating or following.

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestClassifyReportPointerForms(t *testing.T) {
	outside := t.TempDir()
	if err := os.WriteFile(filepath.Join(outside, "target.md"), []byte("outside\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		name  string
		agent string
		build func(t *testing.T, sd string) string
		want  ReportPointerForm
	}{
		{"flat state", "worker", func(t *testing.T, sd string) string {
			return filepath.Join(sd, "reports", "worker-x.md")
		}, ReportPointerOther},
		{"scratch shape", "worker", func(t *testing.T, sd string) string {
			path := filepath.Join(t.TempDir(), "soho", "ws", "reports", "worker-x.md")
			return path
		}, ReportPointerOther},
		{"out of tree", "worker", func(t *testing.T, sd string) string {
			return filepath.Join(outside, "target.md")
		}, ReportPointerOther},
		{"relative", "worker", func(t *testing.T, sd string) string { return "reports/worker-x.md" }, ReportPointerOther},
		{"empty", "worker", func(t *testing.T, sd string) string { return "" }, ReportPointerOther},
		{"own nested absent", "worker", func(t *testing.T, sd string) string {
			return filepath.Join(sd, "reports", "worker", "worker-x.md")
		}, ReportPointerOwnNested},
		{"own nested regular", "worker", func(t *testing.T, sd string) string {
			path := filepath.Join(sd, "reports", "worker", "worker-x.md")
			if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(path, []byte("own\n"), 0o600); err != nil {
				t.Fatal(err)
			}
			return path
		}, ReportPointerOwnNested},
		{"peer nested", "worker", func(t *testing.T, sd string) string {
			path := filepath.Join(sd, "reports", "other", "worker-x.md")
			if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(path, []byte("peer\n"), 0o600); err != nil {
				t.Fatal(err)
			}
			return path
		}, ReportPointerRefused},
		{"nested without an expected agent", "", func(t *testing.T, sd string) string {
			path := filepath.Join(sd, "reports", "worker", "worker-x.md")
			if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(path, []byte("own\n"), 0o600); err != nil {
				t.Fatal(err)
			}
			return path
		}, ReportPointerRefused},
		{"deeper than one level", "worker", func(t *testing.T, sd string) string {
			path := filepath.Join(sd, "reports", "worker", "sub", "worker-x.md")
			if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
				t.Fatal(err)
			}
			return path
		}, ReportPointerRefused},
		{"linked reports dir", "worker", func(t *testing.T, sd string) string {
			if err := os.Symlink(outside, filepath.Join(sd, "reports")); err != nil {
				t.Skipf("the test user cannot create symlinks: %v", err)
			}
			return filepath.Join(sd, "reports", "worker", "target.md")
		}, ReportPointerRefused},
		{"linked agent dir", "worker", func(t *testing.T, sd string) string {
			if err := os.MkdirAll(filepath.Join(sd, "reports"), 0o700); err != nil {
				t.Fatal(err)
			}
			if err := os.Symlink(outside, filepath.Join(sd, "reports", "worker")); err != nil {
				t.Skipf("the test user cannot create symlinks: %v", err)
			}
			return filepath.Join(sd, "reports", "worker", "target.md")
		}, ReportPointerRefused},
		{"linked final report", "worker", func(t *testing.T, sd string) string {
			dir := filepath.Join(sd, "reports", "worker")
			if err := os.MkdirAll(dir, 0o700); err != nil {
				t.Fatal(err)
			}
			if err := os.Symlink(filepath.Join(outside, "target.md"), filepath.Join(dir, "worker-x.md")); err != nil {
				t.Skipf("the test user cannot create symlinks: %v", err)
			}
			return filepath.Join(dir, "worker-x.md")
		}, ReportPointerRefused},
		{"nonregular final entry", "worker", func(t *testing.T, sd string) string {
			dir := filepath.Join(sd, "reports", "worker", "worker-x.md")
			if err := os.MkdirAll(dir, 0o700); err != nil {
				t.Fatal(err)
			}
			return dir
		}, ReportPointerRefused},
	} {
		t.Run(tc.name, func(t *testing.T) {
			sd := t.TempDir()
			report := tc.build(t, sd)
			if got := ClassifyReportPointer(sd, tc.agent, report); got != tc.want {
				t.Fatalf("form=%d, want %d for %q", got, tc.want, report)
			}
			wantFollowed := ""
			if tc.want != ReportPointerRefused {
				wantFollowed = report
			}
			if got := FollowReportPointer(sd, tc.agent, report); got != wantFollowed {
				t.Fatalf("follow=%q, want %q", got, wantFollowed)
			}
		})
	}
}

// TestClassifyReportPointerRootAlias: a host whose state dir sits behind a
// link applies the same policy to the canonical spelling dispatch recorded
// (the EvalSymlinks form) as to the configured one.
func TestClassifyReportPointerRootAlias(t *testing.T) {
	real := t.TempDir()
	link := filepath.Join(t.TempDir(), "state")
	if err := os.Symlink(real, link); err != nil {
		t.Skipf("the test user cannot create symlinks: %v", err)
	}
	dir := filepath.Join(real, "reports", "worker")
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "worker-x.md"), []byte("own\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	// The canonical spelling is the fully resolved one — a half-resolved
	// spelling is neither form of this host's layout and stays the historical
	// raw behavior.
	canonical, err := filepath.EvalSymlinks(real)
	if err != nil {
		t.Fatal(err)
	}
	if got := ClassifyReportPointer(link, "worker", filepath.Join(canonical, "reports", "worker", "worker-x.md")); got != ReportPointerOwnNested {
		t.Fatalf("canonical-spelling form=%d, want the eligible nested form", got)
	}
	if got := ClassifyReportPointer(link, "worker", filepath.Join(link, "reports", "worker", "worker-x.md")); got != ReportPointerOwnNested {
		t.Fatalf("configured-spelling form=%d, want the eligible nested form", got)
	}
	if got := ClassifyReportPointer(link, "worker", filepath.Join(real, "reports", "worker", "worker-x.md")); got != ReportPointerOther {
		t.Fatalf("half-resolved spelling form=%d, want the historical Other", got)
	}
}

func TestReadNestedReportText(t *testing.T) {
	sd := t.TempDir()
	dir := filepath.Join(sd, "reports", "worker")
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	nested := filepath.Join(dir, "worker-x.md")
	if _, err := ReadNestedReportText(sd, "worker", nested); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("absent read err=%v, want the ordinary absence", err)
	}
	if err := os.WriteFile(nested, []byte("nested body\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	text, err := ReadNestedReportText(sd, "worker", nested)
	if err != nil || !strings.Contains(text, "nested body") {
		t.Fatalf("read=(%q, %v), want the decoded nested text", text, err)
	}
	if err := os.WriteFile(nested, []byte(strings.Repeat("x", int(NestedReportTextMax)+1)), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := ReadNestedReportText(sd, "worker", nested); err == nil || errors.Is(err, os.ErrNotExist) {
		t.Fatalf("over-cap read err=%v, want a refusal distinct from absence", err)
	}
	if err := os.WriteFile(nested, []byte("again\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := ReadNestedReportText(sd, "other", nested); err == nil {
		t.Fatal("peer-agent read of the same path succeeded, want a refusal")
	}
	if _, err := ReadNestedReportText(sd, "worker", filepath.Join(sd, "reports", "worker-x.md")); err == nil {
		t.Fatal("flat path through the nested reader succeeded, want a refusal")
	}
}
