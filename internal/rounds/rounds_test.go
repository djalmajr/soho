package rounds

// SOH-562 stage a (decision 3): the read-only round list reads the sidecars
// of a state dir and orders a slice's rounds oldest first. The fixtures are
// the sidecar records the dispatch writes (internal/cli/dispatch.go): the
// slice object with its key and declared flag, the round number, the role
// kind, the session, worktree, report, task report and brief digest.

import (
	"os"
	"path/filepath"
	"testing"
)

// soh562State builds an empty state dir under the test's temp root.
func soh562State(t *testing.T) string {
	t.Helper()
	dir := t.TempDir()
	for _, sub := range []string{"briefs", "reports"} {
		if err := os.MkdirAll(filepath.Join(dir, sub), 0o700); err != nil {
			t.Fatal(err)
		}
	}
	return dir
}

// soh562WriteSidecar writes one sidecar fixture under the given directory
// of the state dir.
func soh562WriteSidecar(t *testing.T, state, dir, name, body string) {
	t.Helper()
	path := filepath.Join(state, dir, name)
	if err := os.WriteFile(path, []byte(body), 0o600); err != nil {
		t.Fatal(err)
	}
}

// TestSoh562RoundsListOrdersFixtureSidecarsOldestFirst covers decision 3:
// the list returns the slice's rounds from the state dir's sidecars oldest
// first — oldest dispatch stamp first whatever the write order — across the
// briefs and reports directories, carrying the recorded fields.
func TestSoh562RoundsListOrdersFixtureSidecarsOldestFirst(t *testing.T) {
	state := soh562State(t)
	// Written newest first on purpose: the order must come from the
	// recorded dispatch stamp in the name, not the directory walk.
	soh562WriteSidecar(t, state, "briefs", "worker-20261217T120000-2.dispatch.json", `{
		"version": 1, "kind": "codex", "model": "gpt-5", "effort": "high",
		"submission": "accepted", "session": "now",
		"slice": {"key": "soh562-demo", "declared": true}, "round": 1,
		"role_kind": "author", "worktree": "/w/two",
		"report": "/s/ws/reports/worker-20261217T120000-2.md",
		"task_report": "/s/ws/reports/worker-20261217T100000.current.md",
		"brief_sha256": "digest-three"}`)
	soh562WriteSidecar(t, state, "briefs", "worker-20261217T110000.dispatch.json", `{
		"version": 1, "kind": "codex", "model": "gpt-5", "effort": "high",
		"submission": "accepted", "session": "now",
		"slice": {"key": "soh562-demo", "declared": true}, "round": 1,
		"role_kind": "author",
		"report": "/s/ws/reports/worker-20261217T110000.md",
		"task_report": "/s/ws/reports/worker-20261217T100000.current.md",
		"brief_sha256": "digest-two"}`)
	soh562WriteSidecar(t, state, "reports", "worker-20261217T090000.dispatch.json", `{
		"version": 1, "kind": "codex", "model": "gpt-5", "effort": "high",
		"submission": "accepted", "session": "now",
		"slice": {"key": "soh562-demo", "declared": false}, "round": 1,
		"role_kind": "author", "worktree": "/w/one",
		"report": "/s/ws/reports/worker-20261217T090000.md",
		"task_report": "/s/ws/reports/worker-20261217T090000.current.md",
		"brief_sha256": "digest-one"}`)
	soh562WriteSidecar(t, state, "briefs", "worker-20261217T130000.dispatch.json", `{
		"version": 1, "kind": "codex", "model": "gpt-5", "effort": "high",
		"submission": "accepted", "session": "later",
		"slice": {"key": "soh562-demo", "declared": true}, "round": 2,
		"role_kind": "reviewer", "worktree": "/w/one",
		"report": "/s/ws/reports/worker-20261217T130000.md",
		"task_report": "/s/ws/reports/worker-20261217T100000.current.md",
		"brief_sha256": "digest-four"}`)

	got := List(state, "soh562-demo")
	if len(got) != 4 {
		t.Fatalf("List returned %d rounds, want 4: %#v", len(got), got)
	}
	for i, want := range []struct {
		stamp    string
		round    int
		roleKind string
		report   string
		sidecar  string
	}{
		{"20261217T090000", 1, "author", "/s/ws/reports/worker-20261217T090000.md", filepath.Join(state, "reports", "worker-20261217T090000.dispatch.json")},
		{"20261217T110000", 1, "author", "/s/ws/reports/worker-20261217T110000.md", filepath.Join(state, "briefs", "worker-20261217T110000.dispatch.json")},
		{"20261217T120000", 1, "author", "/s/ws/reports/worker-20261217T120000-2.md", filepath.Join(state, "briefs", "worker-20261217T120000-2.dispatch.json")},
		{"20261217T130000", 2, "reviewer", "/s/ws/reports/worker-20261217T130000.md", filepath.Join(state, "briefs", "worker-20261217T130000.dispatch.json")},
	} {
		rec := got[i]
		if rec.stamp != want.stamp || rec.Round != want.round || rec.RoleKind != want.roleKind || rec.Report != want.report || rec.Sidecar != want.sidecar {
			t.Fatalf("round %d = stamp %s round %d role %q report %s sidecar %s, want stamp %s round %d role %q report %s sidecar %s",
				i, rec.stamp, rec.Round, rec.RoleKind, rec.Report, rec.Sidecar, want.stamp, want.round, want.roleKind, want.report, want.sidecar)
		}
	}
	// The derived record keeps its flag, the reported ones its declared flag,
	// and every round carries the task report and brief digest.
	if got[0].Declared {
		t.Fatalf("the task-lineage round reports declared = true, want false")
	}
	for _, rec := range got[1:] {
		if !rec.Declared {
			t.Fatalf("round %s reports declared = false, want true", rec.stamp)
		}
	}
	if got[0].TaskReport != "/s/ws/reports/worker-20261217T090000.current.md" || got[0].BriefSHA != "digest-one" {
		t.Fatalf("first round lost its task report or digest: %#v", got[0])
	}
	if got[3].Session != "later" || got[3].Worktree != "/w/one" {
		t.Fatalf("review round lost its session or worktree: %#v", got[3])
	}
	if got[1].Worktree != "" {
		t.Fatalf("a round without a declared worktree reports %q, want empty", got[1].Worktree)
	}
}

// TestSoh562RoundsListSkipsForeignMalformedAndKeyless covers the read-only
// contract: another slice's sidecars, a malformed sidecar, one that is not
// an object, one without the slice record, one without a round number and a
// non-regular entry carry no round; they are skipped, never an error.
func TestSoh562RoundsListSkipsForeignMalformedAndKeyless(t *testing.T) {
	state := soh562State(t)
	soh562WriteSidecar(t, state, "briefs", "worker-20261217T100000.dispatch.json", `{"slice": {"key": "soh562-demo", "declared": true}, "round": 1, "role_kind": "author"}`)
	soh562WriteSidecar(t, state, "briefs", "worker-20261217T100100.dispatch.json", `{"slice": {"key": "other-slice", "declared": true}, "round": 1}`)
	soh562WriteSidecar(t, state, "briefs", "worker-20261217T100200.dispatch.json", `{not json`)
	soh562WriteSidecar(t, state, "briefs", "worker-20261217T100300.dispatch.json", `[{"slice": {"key": "soh562-demo"}, "round": 1}]`)
	soh562WriteSidecar(t, state, "briefs", "worker-20261217T100400.dispatch.json", `{"round": 1, "role_kind": "author"}`)
	soh562WriteSidecar(t, state, "briefs", "worker-20261217T100500.dispatch.json", `{"slice": {"key": "soh562-demo"}, "round": 0}`)
	soh562WriteSidecar(t, state, "briefs", "worker-20261217T100600.dispatch.json", `{"slice": {"key": "soh562-demo"}, "round": "1"}`)
	soh562WriteSidecar(t, state, "briefs", "worker-20261217T100700.json", `{"slice": {"key": "soh562-demo"}, "round": 1}`)
	if err := os.MkdirAll(filepath.Join(state, "briefs", "worker-20261217T100800.dispatch.json"), 0o700); err != nil {
		t.Fatal(err)
	}

	got := List(state, "soh562-demo")
	if len(got) != 1 {
		t.Fatalf("List returned %d rounds, want exactly the one valid record: %#v", len(got), got)
	}
	if got[0].SliceKey != "soh562-demo" || got[0].Round != 1 {
		t.Fatalf("the valid record was altered: %#v", got[0])
	}
}

// TestSoh562RoundsListMissingDirsListNothing covers the empty state: a state
// dir without the briefs and reports directories, and an empty slice key,
// list nothing and never error — a fresh state dir has no sidecars yet.
func TestSoh562RoundsListMissingDirsListNothing(t *testing.T) {
	empty := t.TempDir()
	if got := List(empty, "soh562-demo"); len(got) != 0 {
		t.Fatalf("a state dir without sidecars listed %d rounds, want 0", len(got))
	}
	state := soh562State(t)
	if got := List(state, ""); len(got) != 0 {
		t.Fatalf("an empty slice key listed %d rounds, want 0", len(got))
	}
	if got := List(state, "soh562-demo"); len(got) != 0 {
		t.Fatalf("an empty state dir listed %d rounds, want 0", len(got))
	}
}
