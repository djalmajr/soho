package placar

import (
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/djalmajr/soho/internal/jsonjs"
	"github.com/djalmajr/soho/internal/platform"
)

// fixture is a project directory whose state dir holds composed briefs,
// dispatch sidecars and reports, assembled by the test: the project root is
// <root>/proj, so the project column is always "proj".
type fixture struct {
	t       *testing.T
	root    string
	sd      string
	briefs  string
	reports string
}

func newFixture(t *testing.T) *fixture {
	t.Helper()
	root := filepath.Join(t.TempDir(), "proj")
	f := &fixture{
		t:       t,
		root:    root,
		sd:      filepath.Join(root, ".soho", "ws"),
		briefs:  filepath.Join(root, ".soho", "ws", "briefs"),
		reports: filepath.Join(root, ".soho", "ws", "reports"),
	}
	for _, dir := range []string{root, f.briefs, f.reports} {
		if err := os.MkdirAll(dir, 0o700); err != nil {
			t.Fatal(err)
		}
	}
	return f
}

// env points HOME, USERPROFILE, XDG_CONFIG_HOME, TMPDIR and PATH at the
// fixture, so the role lookup reads nothing outside it.
func (f *fixture) env() platform.Env {
	return platform.Env{
		"HERDR_ENV":          "1",
		"SOHO_DIR":           filepath.Join(f.root, ".soho"),
		"HERDR_WORKSPACE_ID": "ws",
		"HOME":               f.root,
		"USERPROFILE":        f.root,
		"XDG_CONFIG_HOME":    filepath.Join(f.root, "config"),
		"TMPDIR":             filepath.Join(f.root, "tmp"),
		"PATH":               filepath.Join(f.root, "bin"),
	}
}

// dispatch writes the composed brief and the sidecar of one dispatch. The
// sidecar starts from an accepted edit dispatch and the given fields
// override it; a nil fields map writes the base sidecar as is.
func (f *fixture) dispatch(agent, ts, brief string, fields map[string]any) {
	f.t.Helper()
	if err := os.WriteFile(filepath.Join(f.briefs, agent+"-"+ts+".md"), []byte(brief), 0o600); err != nil {
		f.t.Fatal(err)
	}
	obj := jsonjs.O("version", 1, "kind", "claude", "model", "claude-x", "effort", "high", "submission", "accepted")
	for k, v := range fields {
		obj.Set(k, v)
	}
	if err := os.WriteFile(filepath.Join(f.briefs, agent+"-"+ts+".dispatch.json"), []byte(jsonjs.Stringify(obj)+"\n"), 0o600); err != nil {
		f.t.Fatal(err)
	}
}

// rawSidecar writes a sidecar file as given, for the malformed cases.
func (f *fixture) rawSidecar(agent, ts, content string) {
	f.t.Helper()
	if err := os.WriteFile(filepath.Join(f.briefs, agent+"-"+ts+".dispatch.json"), []byte(content), 0o600); err != nil {
		f.t.Fatal(err)
	}
}

// report writes one report and stamps its mtime when given.
func (f *fixture) report(agent, ts, content string, mtime *time.Time) {
	f.t.Helper()
	path := filepath.Join(f.reports, agent+"-"+ts+".md")
	if err := os.WriteFile(path, []byte(content), 0o600); err != nil {
		f.t.Fatal(err)
	}
	if mtime != nil {
		if err := os.Chtimes(path, *mtime, *mtime); err != nil {
			f.t.Fatal(err)
		}
	}
}

func at(y int, m time.Month, d, hh, mm int) time.Time {
	return time.Date(y, m, d, hh, mm, 0, 0, time.Local)
}

// TestSliceKey is the decision-1 table: the Slice: line wins, then the
// agent name without the final round suffix and the last role token.
func TestSliceKey(t *testing.T) {
	for _, tc := range []struct{ name, agent, brief, want string }{
		{"impl role token", "s597a-impl", "", "s597a"},
		{"round suffix before role", "g1-rev-2", "", "g1"},
		{"rev2 role token", "s597b-rev2", "", "s597b"},
		{"scout role token", "placar-scout", "", "placar"},
		{"round suffix with letter", "s597b-rev-2b", "", "s597b"},
		{"fix2 role token", "s587b2-fix2", "", "s587b2"},
		{"only the last role token goes", "s588-impl-amend", "", "s588-impl"},
		{"glued digit is part of the slice", "s587b2", "", "s587b2"},
		{"glued digit with role", "s587b2-fix", "", "s587b2"},
		{"round suffix without role", "g1-2", "", "g1"},
		{"point role token", "s589a-point", "", "s589a"},
		{"name without role or round", "s597a", "", "s597a"},
		{"a lone role token keeps itself", "impl", "", "impl"},
		{"slice line wins", "s584a-impl", "Slice: SOH-584a\n# Goal\n", "SOH-584a"},
		{"slice line outside a fence wins", "s584a-impl", "```md\nSlice: fenced\n```\nSlice: real\n", "real"},
		{"tilde fence slice line", "s584a-impl", "~~~\nSlice: fenced\n~~~\nSlice: real\n", "real"},
		{"indented slice line is not column 0", "s584a-impl", "  Slice: indented\nSlice: col0\n", "col0"},
		{"empty slice line keeps scanning", "s584a-impl", "Slice: \nSlice: x\n", "x"},
		{"slice line with prose around", "s584a-impl", "# Brief\n\nSlice: s584a\n\n## Goal\n", "s584a"},
	} {
		if got := SliceKey(tc.agent, tc.brief); got != tc.want {
			t.Errorf("SliceKey(%q, %q) = %q, want %q", tc.agent, tc.brief, got, tc.want)
		}
	}
}

// TestCollectSlicesEditAndReview is the acceptance case of a slice with one
// edit and one review dispatch: every column of the row, Rodadas counting
// only the edit dispatch, and the first review header counters.
func TestCollectSlicesEditAndReview(t *testing.T) {
	f := newFixture(t)
	f.dispatch("s900a-impl", "20261201T100000", "Type: backend\nSlice: s900a\n# Goal\nDo it.\n",
		map[string]any{"role": "implementer", "kind": "claude", "model": "opus-4-5", "effort": "high"})
	f.report("s900a-impl", "20261201T100000", "[done] implemented\n", ptr(at(2026, time.December, 1, 10, 42)))
	f.dispatch("s900a-rev", "20261201T110000", "# Brief — review\n",
		map[string]any{"role": "reviewer", "kind": "claude", "model": "opus-4-5", "effort": "high"})
	f.report("s900a-rev", "20261201T110000", "findings: 3 (p0 1, p1 0, p2 2, p3 0) | verdict: pass\n", nil)

	rows := collectSlices(f.sd, f.env(), f.root)
	if len(rows) != 1 {
		t.Fatalf("rows=%d want 1: %+v", len(rows), rows)
	}
	r := rows[0]
	if r.Date != "2026-12-01" || r.Slice != "s900a" {
		t.Errorf("date=%q slice=%q want 2026-12-01/s900a", r.Date, r.Slice)
	}
	if r.Type != "backend" || r.Model != "opus-4-5" || r.Harness != "claude (high)" {
		t.Errorf("type=%q model=%q harness=%q", r.Type, r.Model, r.Harness)
	}
	if r.Minutes == nil || *r.Minutes != 42 {
		t.Errorf("minutes=%v want 42", r.Minutes)
	}
	if r.Rounds != 1 {
		t.Errorf("rounds=%d want 1 (the review dispatch is not a round)", r.Rounds)
	}
	if r.Review == nil || *r.Review != (reviewCounts{P0: 1, P1: 0, P2: 2, P3: 0}) {
		t.Errorf("review=%v want P0 1/P1 0/P2 2/P3 0", r.Review)
	}
}

// TestCollectSlicesScoutOnlyStaysOut: a slice with no edit-role dispatch is
// not on the scoreboard.
func TestCollectSlicesScoutOnlyStaysOut(t *testing.T) {
	f := newFixture(t)
	f.dispatch("s901-scout", "20261201T090000", "Type: docs\n# Goal\nSurvey.\n",
		map[string]any{"role": "scouter", "kind": "claude", "model": "claude-x", "effort": "high"})
	f.report("s901-scout", "20261201T090000", "[done] surveyed\n", nil)
	if rows := collectSlices(f.sd, f.env(), f.root); len(rows) != 0 {
		t.Fatalf("scout-only slice made a row: %+v", rows)
	}
}

// TestCollectSlicesOnlyAcceptedCounts: attempted, failed and malformed
// sidecars and a brief without a sidecar create no slice.
func TestCollectSlicesOnlyAcceptedCounts(t *testing.T) {
	f := newFixture(t)
	f.dispatch("s902a-impl", "20261201T100000", "Type: backend\n",
		map[string]any{"role": "implementer", "submission": "attempted"})
	f.dispatch("s902b-impl", "20261201T101000", "Type: backend\n",
		map[string]any{"role": "implementer", "submission": "failed"})
	f.dispatch("s902c-impl", "20261201T102000", "Type: backend\n", nil)
	f.rawSidecar("s902c-impl", "20261201T102000", "{not json")
	// A brief whose sidecar is absent creates no slice either.
	if err := os.WriteFile(filepath.Join(f.briefs, "s902d-impl-20261201T103000.md"), []byte("Type: backend\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if rows := collectSlices(f.sd, f.env(), f.root); len(rows) != 0 {
		t.Fatalf("non-accepted dispatches made rows: %+v", rows)
	}
}

// TestCollectSlicesMissingReportIsPlaceholder: the row stays, but Min and
// the review are the placeholder (nil) when the report is missing or empty.
func TestCollectSlicesMissingReportIsPlaceholder(t *testing.T) {
	f := newFixture(t)
	f.dispatch("s903a-impl", "20261201T100000", "Type: backend\n",
		map[string]any{"role": "implementer"})
	// s903a-impl has no report at all.
	f.dispatch("s903b-impl", "20261201T110000", "Type: ui\n",
		map[string]any{"role": "implementer"})
	f.report("s903b-impl", "20261201T110000", "", nil) // an empty report is not a report
	f.dispatch("s903a-rev", "20261201T120000", "# review\n",
		map[string]any{"role": "reviewer"})
	f.dispatch("s903a-rev2", "20261201T130000", "# review 2\n",
		map[string]any{"role": "validator"})
	f.report("s903a-rev2", "20261201T130000", "findings: 0 (p0 0, p1 0, p2 0, p3 0) | verdict: pass\n", nil)

	rows := collectSlices(f.sd, f.env(), f.root)
	if len(rows) != 2 {
		t.Fatalf("rows=%d want 2: %+v", len(rows), rows)
	}
	bySlice := map[string]row{}
	for _, r := range rows {
		bySlice[r.Slice] = r
	}
	a := bySlice["s903a"]
	if a.Minutes != nil {
		t.Errorf("s903a minutes=%v want nil (no report)", a.Minutes)
	}
	if a.Review != nil {
		t.Errorf("s903a review=%v want nil: the first review dispatch (s903a-rev) has no report, later ones never substitute", a.Review)
	}
	if a.Type != "backend" {
		t.Errorf("s903a type=%q want backend", a.Type)
	}
	b := bySlice["s903b"]
	if b.Minutes != nil {
		t.Errorf("s903b minutes=%v want nil (empty report)", b.Minutes)
	}
	if b.Review != nil {
		t.Errorf("s903b review=%v want nil", b.Review)
	}
}

// TestCollectSlicesMinutesAndRoundsAcrossRounds: Min runs from the first
// edit dispatch stamp to the newest non-empty edit report, and Rodadas
// counts every accepted edit dispatch, amendments included.
func TestCollectSlicesMinutesAndRoundsAcrossRounds(t *testing.T) {
	f := newFixture(t)
	f.dispatch("s904a-impl", "20261201T100000", "Type: backend\n",
		map[string]any{"role": "implementer"})
	// The first dispatch reports nothing; the second (an amendment round of
	// the same agent) reports at 11:15.
	f.dispatch("s904a-impl", "20261201T120000", "# Amendment to your current brief\nType: backend\n",
		map[string]any{"role": "implementer"})
	f.report("s904a-impl", "20261201T120000", "[done] fixed\n", ptr(at(2026, time.December, 1, 11, 15)))

	rows := collectSlices(f.sd, f.env(), f.root)
	if len(rows) != 1 {
		t.Fatalf("rows=%d want 1: %+v", len(rows), rows)
	}
	r := rows[0]
	if r.Minutes == nil || *r.Minutes != 75 {
		t.Errorf("minutes=%v want 75 (10:00 stamp to the 11:15 report)", r.Minutes)
	}
	if r.Rounds != 2 {
		t.Errorf("rounds=%d want 2", r.Rounds)
	}
}

// TestCollectSlicesHarnessWithoutEffortAndUnknownValues: the sidecar fields
// that are absent render as placeholders, and the harness keeps only the
// kind when there is no effort.
func TestCollectSlicesHarnessWithoutEffortAndUnknownValues(t *testing.T) {
	f := newFixture(t)
	f.rawSidecar("s905a-impl", "20261201T100000",
		`{"version":1,"submission":"accepted","kind":"pi","role":"implementer"}`)
	if err := os.WriteFile(filepath.Join(f.briefs, "s905a-impl-20261201T100000.md"), []byte("# Brief\nno Type here\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	rows := collectSlices(f.sd, f.env(), f.root)
	if len(rows) != 1 {
		t.Fatalf("rows=%d want 1: %+v", len(rows), rows)
	}
	r := rows[0]
	if r.Harness != "pi" {
		t.Errorf("harness=%q want pi", r.Harness)
	}
	if r.Model != "" || r.Type != "" {
		t.Errorf("model=%q type=%q want empty (placeholders in text)", r.Model, r.Type)
	}
}

func ptr(t time.Time) *time.Time { return &t }
