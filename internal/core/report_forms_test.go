package core

// SOH-560: the single additional state report shape reports/<agent>/<name>
// is recognized only for the caller's expected agent, through the same
// confined observation (plain-directory components, nonregular final
// entries refused) as the flat form. A pointer naming another worker's
// subdirectory matches no form and authorizes no nested read, the scratch
// root keeps no nested level, and the historical flat and scratch forms
// keep working.

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// TestSessionSourceNestedStateForm: the nested form of the expected agent
// observes through the same confined path as the flat form; the flat form
// still observes (the historical layout); a nested path under another
// worker's directory is absence for the expected worker, never the peer's
// entry; a caller without an expected agent approves no nested form; the
// root classification keeps the nested form on the state branch.
func TestSessionSourceNestedStateForm(t *testing.T) {
	base, sd := sessionFixture(t, "s1")
	nested := filepath.Join(sd, "reports", "w1", "w1-final.md")
	if err := os.MkdirAll(filepath.Dir(nested), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(nested, []byte("nested\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	flat := filepath.Join(sd, "reports", "w1-flat.md")
	if err := os.WriteFile(flat, []byte("flat\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	peer := filepath.Join(sd, "reports", "w2", "w1-final.md")
	if err := os.MkdirAll(filepath.Dir(peer), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(peer, []byte("peer\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	s := openSource(t, base, "s1", "")
	if info, err := s.ObserveReport("w1", nested); err != nil || info.Size() != 7 {
		t.Fatalf("own nested observe = (%v, %v), want the 7-byte nested report", info, err)
	}
	if root, ok := s.ApprovedReportRoot("w1", nested); !ok || root != "state" {
		t.Fatalf("nested classification = (%q, %v), want state (never scratch, never mirrored)", root, ok)
	}
	if _, err := s.ObserveStateReport("w1", nested); err != nil {
		t.Fatalf("ObserveStateReport on the nested path = %v, want the observation", err)
	}
	// The flat form keeps working (the historical layout).
	if info, err := s.ObserveReport("w1", flat); err != nil || info.Size() != 5 {
		t.Fatalf("flat observe = (%v, %v), want the 5-byte flat report", info, err)
	}
	if root, ok := s.ApprovedReportRoot("w1", flat); !ok || root != "state" {
		t.Fatalf("flat classification = (%q, %v), want state", root, ok)
	}
	// A peer's nested entry is absence for the expected worker: the same
	// file name under another worker's directory names no approved form,
	// and the peer's content never becomes eligible.
	if _, err := s.ObserveReport("w1", peer); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("peer nested observe = %v, want os.ErrNotExist", err)
	}
	if root, ok := s.ApprovedReportRoot("w1", peer); ok || root != "" {
		t.Fatalf("peer nested classification = (%q, %v), want unapproved", root, ok)
	}
	// The same nested path IS the peer's own form.
	if info, err := s.ObserveReport("w2", peer); err != nil || info.Size() != 5 {
		t.Fatalf("w2's own nested observe = (%v, %v), want the 5-byte peer report", info, err)
	}
	// A caller without an expected worker approves no nested form: the
	// pointer's own directory never authorizes the nested read.
	if _, err := s.ObserveReport("", nested); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("no-agent nested observe = %v, want os.ErrNotExist", err)
	}
	// A deeper path is not a valid nested relative path.
	deep := filepath.Join(sd, "reports", "w1", "sub", "w1-final.md")
	if err := os.MkdirAll(filepath.Dir(deep), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(deep, []byte("deep\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := s.ObserveReport("w1", deep); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("deeper nested observe = %v, want os.ErrNotExist", err)
	}
}

// TestSessionSourceNestedLinkedLevel: a symlink planted at the nested
// reports/<agent> level is refused through the per-component plain-
// directory check (an error distinct from absence), and a non-directory
// intermediate refuses the same way; the observation never follows the
// link and never reads the final bytes.
func TestSessionSourceNestedLinkedLevel(t *testing.T) {
	base, sd := sessionFixture(t, "s1")
	outside := filepath.Join(t.TempDir(), "elsewhere")
	if err := os.MkdirAll(outside, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(outside, "w1-final.md"), []byte("outside\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Join(sd, "reports"), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(outside, filepath.Join(sd, "reports", "w1")); err != nil {
		t.Skipf("the test user cannot create symlinks: %v", err)
	}
	s := openSource(t, base, "s1", "")
	nested := filepath.Join(sd, "reports", "w1", "w1-final.md")
	if _, err := s.ObserveReport("w1", nested); err == nil || errors.Is(err, os.ErrNotExist) {
		t.Fatalf("linked nested level = %v, want a refusal distinct from absence", err)
	}
	// A regular file at the nested level is a non-directory intermediate,
	// never traversed.
	base2, sd2 := sessionFixture(t, "s2")
	if err := os.MkdirAll(filepath.Join(sd2, "reports"), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(sd2, "reports", "w1"), []byte("x"), 0o600); err != nil {
		t.Fatal(err)
	}
	s2 := openSource(t, base2, "s2", "")
	if _, err := s2.ObserveReport("w1", filepath.Join(sd2, "reports", "w1", "w1-final.md")); err == nil || errors.Is(err, os.ErrNotExist) {
		t.Fatalf("non-directory nested level = %v, want a refusal distinct from absence", err)
	}
}

// TestSessionSourceNestedScratchUnapproved: the nested shape exists only
// on the state branch — a scratch path shaped reports/<agent>/<name> is
// approved nowhere, and the flat scratch form keeps working.
func TestSessionSourceNestedScratchUnapproved(t *testing.T) {
	base, _ := sessionFixture(t, "s1")
	tmp := t.TempDir()
	reports := filepath.Join(tmp, "soho", "s1", "reports")
	if err := os.MkdirAll(filepath.Join(reports, "w1"), 0o700); err != nil {
		t.Fatal(err)
	}
	nested := filepath.Join(reports, "w1", "w1-final.md")
	if err := os.WriteFile(nested, []byte("nested scratch\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	flat := filepath.Join(reports, "w1-flat.md")
	if err := os.WriteFile(flat, []byte("flat scratch\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	s := openSource(t, base, "s1", tmp)
	if _, err := s.ObserveReport("w1", nested); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("nested scratch observe = %v, want os.ErrNotExist (no nested scratch form)", err)
	}
	if root, ok := s.ApprovedReportRoot("w1", nested); ok || root != "" {
		t.Fatalf("nested scratch classification = (%q, %v), want unapproved", root, ok)
	}
	if _, err := s.ObserveReport("w1", flat); err != nil {
		t.Fatalf("flat scratch observe = %v, want the historical scratch form to keep working", err)
	}
	if root, ok := s.ApprovedReportRoot("w1", flat); !ok || root != "scratch" {
		t.Fatalf("flat scratch classification = (%q, %v), want scratch", root, ok)
	}
}

// TestApprovedStateReportParent: the raw-path classifier shares the shape
// of the source's forms — flat and the expected agent's nested form
// approve, a peer's nested directory, a deeper path and a no-agent nested
// read do not.
func TestApprovedStateReportParent(t *testing.T) {
	sd := filepath.Join(string(filepath.Separator), "state", "ws")
	for _, tc := range []struct {
		agent, report string
		want          bool
	}{
		{"w1", filepath.Join(sd, "reports", "w1-x.md"), true},
		{"w1", filepath.Join(sd, "reports", "w1", "w1-x.md"), true},
		{"w1", filepath.Join(sd, "reports", "w2", "w1-x.md"), false},
		{"w1", filepath.Join(sd, "reports", "w1", "sub", "w1-x.md"), false},
		{"", filepath.Join(sd, "reports", "w1", "w1-x.md"), false},
		{"w1", filepath.Join(sd, "reports"), false},
		{"w1", filepath.Join(sd, "briefs", "w1-x.md"), false},
		{"w1", filepath.Join(sd, "reports", "w2", "w2-x.md"), false},
		{"w2", filepath.Join(sd, "reports", "w2", "w2-x.md"), true},
		{"w1", filepath.Join(sd, "reports", "w1", "..", "w1-x.md"), true},
	} {
		if got := ApprovedStateReportParent(sd, tc.agent, tc.report); got != tc.want {
			t.Fatalf("ApprovedStateReportParent(%q, %q) = %v, want %v", tc.agent, tc.report, got, tc.want)
		}
	}
}

// TestAuxNestedStateForm: the inspection's bounded auxiliary reads follow
// a nested report into its own worker directory (sidecar, snapshot and
// brief siblings of the report-name convention), and refuse a peer's
// directory, an untied name, a deeper path and any nested scratch level.
func TestAuxNestedStateForm(t *testing.T) {
	base, sd := sessionFixture(t, "s1")
	dir := filepath.Join(sd, "reports", "w1")
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	sidecar := filepath.Join(dir, "w1-x.dispatch.json")
	if err := os.WriteFile(sidecar, []byte(`{"role":"implementer"}`), 0o600); err != nil {
		t.Fatal(err)
	}
	peer := filepath.Join(sd, "reports", "w2", "w1-x.dispatch.json")
	if err := os.MkdirAll(filepath.Dir(peer), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(peer, []byte(`{"role":"peer"}`), 0o600); err != nil {
		t.Fatal(err)
	}
	untied := filepath.Join(dir, "notes.dispatch.json")
	if err := os.WriteFile(untied, []byte(`{"role":"untied"}`), 0o600); err != nil {
		t.Fatal(err)
	}
	s := openSource(t, base, "s1", "")
	got, err := s.ReadAuxFile(sidecar, 64<<10)
	if err != nil || !strings.Contains(got, "implementer") {
		t.Fatalf("nested auxiliary read = (%q, %v), want the confined sidecar", got, err)
	}
	if _, err := s.ReadAuxFile(peer, 64<<10); err == nil || errors.Is(err, os.ErrNotExist) {
		t.Fatalf("peer-directory auxiliary read = %v, want a refusal distinct from absence", err)
	}
	if _, err := s.ReadAuxFile(untied, 64<<10); err == nil || errors.Is(err, os.ErrNotExist) {
		t.Fatalf("untied-name auxiliary read = %v, want a refusal distinct from absence", err)
	}
	deep := filepath.Join(dir, "sub", "w1-x.dispatch.json")
	if err := os.MkdirAll(filepath.Dir(deep), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(deep, []byte(`{"role":"deep"}`), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := s.ReadAuxFile(deep, 64<<10); err == nil || errors.Is(err, os.ErrNotExist) {
		t.Fatalf("deeper nested auxiliary read = %v, want a refusal distinct from absence", err)
	}
	// Scratch keeps no nested level.
	tmp := t.TempDir()
	scratchNested := filepath.Join(tmp, "soho", "s1", "reports", "w1", "w1-x.dispatch.json")
	if err := os.MkdirAll(filepath.Dir(scratchNested), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(scratchNested, []byte(`{"role":"scratch"}`), 0o600); err != nil {
		t.Fatal(err)
	}
	s2 := openSource(t, base, "s1", tmp)
	if _, err := s2.ReadAuxFile(scratchNested, 64<<10); err == nil || errors.Is(err, os.ErrNotExist) {
		t.Fatalf("nested scratch auxiliary read = %v, want a refusal distinct from absence", err)
	}
}
