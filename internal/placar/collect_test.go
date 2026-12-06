package placar

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/djalmajr/soho/internal/jsonjs"
	"github.com/djalmajr/soho/internal/platform"
)

// fixture is a project directory whose state dir holds composed briefs,
// dispatch sidecars and reports, assembled by the test. The project column
// derives from the command cwd (the repository root), never from the state
// dir (SOH-584 review F3).
type fixture struct {
	t       *testing.T
	root    string
	sd      string
	briefs  string
	reports string
	sohoDir string // the SOHO_DIR env value; "" derives <root>/.soho
}

func newFixture(t *testing.T) *fixture {
	t.Helper()
	root := filepath.Join(t.TempDir(), "proj")
	return newFixtureAt(t, root, filepath.Join(root, ".soho"), "ws")
}

// newFixtureAt builds a fixture with an explicit project directory (the
// command cwd and HOME base), state root and workspace, creating the state
// dir's briefs and reports.
func newFixtureAt(t *testing.T, root, sohoDir, ws string) *fixture {
	t.Helper()
	f := &fixture{
		t:       t,
		root:    root,
		sd:      filepath.Join(sohoDir, ws),
		briefs:  filepath.Join(sohoDir, ws, "briefs"),
		reports: filepath.Join(sohoDir, ws, "reports"),
		sohoDir: sohoDir,
	}
	for _, dir := range []string{root, f.briefs, f.reports} {
		if err := os.MkdirAll(dir, 0o700); err != nil {
			t.Fatal(err)
		}
	}
	return f
}

// newBareFixture is a fixture with no state dir at all: the state root does
// not exist, and nothing may create it (SOH-584 review F2).
func newBareFixture(t *testing.T) *fixture {
	t.Helper()
	root := filepath.Join(t.TempDir(), "proj")
	if err := os.MkdirAll(root, 0o700); err != nil {
		t.Fatal(err)
	}
	sd := filepath.Join(root, ".soho", "ws")
	return &fixture{t: t, root: root, sd: sd, briefs: filepath.Join(sd, "briefs"), reports: filepath.Join(sd, "reports")}
}

// env points HOME, USERPROFILE, XDG_CONFIG_HOME, TMPDIR and PATH at the
// fixture, so the role lookup reads nothing outside it.
func (f *fixture) env() platform.Env {
	sohoDir := f.sohoDir
	if sohoDir == "" {
		sohoDir = filepath.Join(f.root, ".soho")
	}
	return platform.Env{
		"HERDR_ENV":          "1",
		"SOHO_DIR":           sohoDir,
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

// The review F1 tests: every placar read ignores a symlink at the file or
// at an intermediate component, ignores a file over the 1 MiB bound, and
// only reads regular files inside the state dir.

// TestPlacarSymlinkedBriefIgnored: an accepted brief that is a symlink to an
// outside file is ignored — its content must not control Fatia and Tipo.
func TestPlacarSymlinkedBriefIgnored(t *testing.T) {
	f := newFixture(t)
	outside := filepath.Join(f.root, "outside-brief.md")
	if err := os.WriteFile(outside, []byte("Slice: escaped\nType: security\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	f.rawSidecar("s920a-impl", "20261201T100000", `{"version":1,"kind":"claude","model":"m","effort":"high","submission":"accepted","role":"implementer"}`)
	if err := os.Symlink(outside, filepath.Join(f.briefs, "s920a-impl-20261201T100000.md")); err != nil {
		t.Fatal(err)
	}
	if rows := collectSlices(f.sd, f.env(), f.root); len(rows) != 0 {
		t.Fatalf("a symlinked brief was followed: %+v", rows)
	}
}

// TestPlacarSymlinkedSidecarIgnored: a sidecar that is a symlink to an
// outside accepted sidecar is ignored, so the dispatch does not count.
func TestPlacarSymlinkedSidecarIgnored(t *testing.T) {
	f := newFixture(t)
	outside := filepath.Join(f.root, "outside-sidecar.json")
	if err := os.WriteFile(outside, []byte(`{"version":1,"kind":"claude","model":"m","effort":"high","submission":"accepted","role":"implementer"}`), 0o600); err != nil {
		t.Fatal(err)
	}
	f.dispatch("s920b-impl", "20261201T100000", "Type: backend\n", nil)
	if err := os.Remove(filepath.Join(f.briefs, "s920b-impl-20261201T100000.dispatch.json")); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(outside, filepath.Join(f.briefs, "s920b-impl-20261201T100000.dispatch.json")); err != nil {
		t.Fatal(err)
	}
	if rows := collectSlices(f.sd, f.env(), f.root); len(rows) != 0 {
		t.Fatalf("a symlinked sidecar was followed: %+v", rows)
	}
}

// TestPlacarSymlinkedReportIgnored: an edit report and a review report that
// are symlinks to outside files are ignored — Min stays nil and the first
// review stays nil.
func TestPlacarSymlinkedReportIgnored(t *testing.T) {
	f := newFixture(t)
	f.dispatch("s920c-impl", "20261201T100000", "Type: backend\n",
		map[string]any{"role": "implementer"})
	outsideReport := filepath.Join(f.root, "outside-report.md")
	if err := os.WriteFile(outsideReport, []byte("[done] x\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(outsideReport, filepath.Join(f.reports, "s920c-impl-20261201T100000.md")); err != nil {
		t.Fatal(err)
	}
	f.dispatch("s920c-rev", "20261201T110000", "# review\n",
		map[string]any{"role": "reviewer"})
	outsideReview := filepath.Join(f.root, "outside-review.md")
	if err := os.WriteFile(outsideReview, []byte("findings: 1 (p0 0, p1 1, p2 0, p3 0) | verdict: pass\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(outsideReview, filepath.Join(f.reports, "s920c-rev-20261201T110000.md")); err != nil {
		t.Fatal(err)
	}
	rows := collectSlices(f.sd, f.env(), f.root)
	if len(rows) != 1 {
		t.Fatalf("rows=%d want 1: %+v", len(rows), rows)
	}
	if rows[0].Minutes != nil {
		t.Errorf("minutes=%v want nil: the symlinked report is ignored", rows[0].Minutes)
	}
	if rows[0].Review != nil {
		t.Errorf("review=%v want nil: the symlinked review report is ignored", rows[0].Review)
	}
}

// TestPlacarSymlinkedBriefsDirIgnored: the briefs dir itself a symlink to an
// outside dir is never scanned, even when the outside dir holds a complete
// valid pair.
func TestPlacarSymlinkedBriefsDirIgnored(t *testing.T) {
	f := newFixture(t)
	outside := filepath.Join(f.root, "outside-briefs")
	if err := os.MkdirAll(outside, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(outside, "s920d-impl-20261201T100000.md"), []byte("Type: backend\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(outside, "s920d-impl-20261201T100000.dispatch.json"), []byte(`{"version":1,"kind":"claude","model":"m","effort":"high","submission":"accepted","role":"implementer"}`), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Remove(f.briefs); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(outside, f.briefs); err != nil {
		t.Fatal(err)
	}
	if rows := collectSlices(f.sd, f.env(), f.root); len(rows) != 0 {
		t.Fatalf("a symlinked briefs dir was scanned: %+v", rows)
	}
}

// TestPlacarSymlinkedReportsDirIgnored: with the reports dir a symlink to an
// outside dir, the reports resolve outside the state dir and the row keeps
// Min nil.
func TestPlacarSymlinkedReportsDirIgnored(t *testing.T) {
	f := newFixture(t)
	f.dispatch("s920e-impl", "20261201T100000", "Type: backend\n",
		map[string]any{"role": "implementer"})
	outside := filepath.Join(f.root, "outside-reports")
	if err := os.MkdirAll(outside, 0o700); err != nil {
		t.Fatal(err)
	}
	report := filepath.Join(outside, "s920e-impl-20261201T100000.md")
	if err := os.WriteFile(report, []byte("[done] x\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	stamp := at(2026, time.December, 1, 10, 42)
	if err := os.Chtimes(report, stamp, stamp); err != nil {
		t.Fatal(err)
	}
	if err := os.Remove(f.reports); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(outside, f.reports); err != nil {
		t.Fatal(err)
	}
	rows := collectSlices(f.sd, f.env(), f.root)
	if len(rows) != 1 {
		t.Fatalf("rows=%d want 1: %+v", len(rows), rows)
	}
	if rows[0].Minutes != nil {
		t.Errorf("minutes=%v want nil: the report resolves outside the state dir", rows[0].Minutes)
	}
}

// TestPlacarSymlinkInsideTargetIgnored: the regular-file rule is stronger
// than containment — a symlink is ignored even when its target is a regular
// file inside the state dir, which is the case the containment layer alone
// would allow.
func TestPlacarSymlinkInsideTargetIgnored(t *testing.T) {
	f := newFixture(t)
	inside := filepath.Join(f.sd, "inside-target.md")
	if err := os.WriteFile(inside, []byte("Slice: inside\nType: backend\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	f.rawSidecar("s926a-impl", "20261201T100000", `{"version":1,"kind":"claude","model":"m","effort":"high","submission":"accepted","role":"implementer"}`)
	if err := os.Symlink(inside, filepath.Join(f.briefs, "s926a-impl-20261201T100000.md")); err != nil {
		t.Fatal(err)
	}
	if rows := collectSlices(f.sd, f.env(), f.root); len(rows) != 0 {
		t.Fatalf("an inside-target symlink was followed: %+v", rows)
	}
}

// TestPlacarSymlinkedBriefsDirInsideIgnored: the briefs dir symlink is
// ignored even when it points at a real directory inside the state dir.
func TestPlacarSymlinkedBriefsDirInsideIgnored(t *testing.T) {
	f := newFixture(t)
	inside := filepath.Join(f.sd, "real-briefs")
	if err := os.MkdirAll(inside, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(inside, "s926b-impl-20261201T100000.md"), []byte("Type: backend\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(inside, "s926b-impl-20261201T100000.dispatch.json"), []byte(`{"version":1,"kind":"claude","model":"m","effort":"high","submission":"accepted","role":"implementer"}`), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Remove(f.briefs); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(inside, f.briefs); err != nil {
		t.Fatal(err)
	}
	if rows := collectSlices(f.sd, f.env(), f.root); len(rows) != 0 {
		t.Fatalf("an inside-target briefs symlink was scanned: %+v", rows)
	}
}

// TestPlacarOversizedFilesIgnored: a brief or sidecar over the 1 MiB bound
// skips its dispatch; an over-bound report leaves the row, with Min nil.
func TestPlacarOversizedFilesIgnored(t *testing.T) {
	f := newFixture(t)
	padding := strings.Repeat("p", maxFileBytes)
	// s921a: an oversized brief skips the dispatch.
	f.dispatch("s921a-impl", "20261201T100000", "Type: backend\n"+padding,
		map[string]any{"role": "implementer"})
	// s921b: an oversized sidecar skips the dispatch.
	if err := os.WriteFile(filepath.Join(f.briefs, "s921b-impl-20261201T101000.md"), []byte("Type: backend\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	f.rawSidecar("s921b-impl", "20261201T101000", `{"version":1,"kind":"claude","model":"m","effort":"high","submission":"accepted","role":"implementer","note":"`+padding+`"}`)
	// s921c: an oversized report leaves the row, with Min nil.
	f.dispatch("s921c-impl", "20261201T102000", "Type: backend\n",
		map[string]any{"role": "implementer"})
	report := filepath.Join(f.reports, "s921c-impl-20261201T102000.md")
	if err := os.WriteFile(report, []byte(strings.Repeat("r", maxFileBytes+1)), 0o600); err != nil {
		t.Fatal(err)
	}
	rows := collectSlices(f.sd, f.env(), f.root)
	if len(rows) != 1 || rows[0].Slice != "s921c" {
		t.Fatalf("rows=%+v want only s921c", rows)
	}
	if rows[0].Minutes != nil {
		t.Errorf("minutes=%v want nil: the oversized report is ignored", rows[0].Minutes)
	}
}

// An ai-jail worker's report lives in its private report directory,
// <sd>/reports/<agent>/<base>.md; the slice still gets its minutes and its
// first review counters from there (SOH-584 second review F1).
func TestCollectSlicesReadsTheJailedPrivateReport(t *testing.T) {
	f := newFixture(t)
	f.dispatch("s905a-impl", "20261201T100000", "Type: backend\n# Goal\nDo it.\n",
		map[string]any{"role": "implementer"})
	f.dispatch("s905a-rev", "20261201T110000", "# Brief — review\n",
		map[string]any{"role": "reviewer"})
	for agent, body := range map[string]string{
		"s905a-impl": "[done] implemented\n",
		"s905a-rev":  "findings: 1 (p0 0, p1 0, p2 1, p3 0) | verdict: fail\n",
	} {
		dir := filepath.Join(f.reports, agent)
		if err := os.MkdirAll(dir, 0o700); err != nil {
			t.Fatal(err)
		}
		ts := "20261201T100000"
		if agent == "s905a-rev" {
			ts = "20261201T110000"
		}
		path := filepath.Join(dir, agent+"-"+ts+".md")
		if err := os.WriteFile(path, []byte(body), 0o600); err != nil {
			t.Fatal(err)
		}
		if agent == "s905a-impl" {
			when := at(2026, time.December, 1, 10, 42)
			if err := os.Chtimes(path, when, when); err != nil {
				t.Fatal(err)
			}
		}
	}
	rows := collectSlices(f.sd, f.env(), f.root)
	if len(rows) != 1 {
		t.Fatalf("rows=%d want 1: %+v", len(rows), rows)
	}
	r := rows[0]
	if r.Minutes == nil || *r.Minutes != 42 {
		t.Errorf("minutes=%v want 42 from the private report", r.Minutes)
	}
	if r.Review == nil || *r.Review != (reviewCounts{P2: 1}) {
		t.Errorf("review=%v want P0 0/P1 0/P2 1/P3 0 from the private review report", r.Review)
	}
}

// A symlinked private report file is not followed: the flat report stays
// the source (the review F1 rules still hold for the private path).
func TestCollectSlicesIgnoresASymlinkedPrivateReport(t *testing.T) {
	f := newFixture(t)
	f.dispatch("s906a-impl", "20261201T100000", "Type: backend\n",
		map[string]any{"role": "implementer"})
	outside := filepath.Join(t.TempDir(), "outside.md")
	if err := os.WriteFile(outside, []byte("[done] escaped\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	dir := filepath.Join(f.reports, "s906a-impl")
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(outside, filepath.Join(dir, "s906a-impl-20261201T100000.md")); err != nil {
		t.Skip("symlinks unavailable:", err)
	}
	f.report("s906a-impl", "20261201T100000", "[done] flat\n", ptr(at(2026, time.December, 1, 10, 30)))
	rows := collectSlices(f.sd, f.env(), f.root)
	if len(rows) != 1 || rows[0].Minutes == nil || *rows[0].Minutes != 30 {
		t.Fatalf("rows=%+v; want one row with 30 minutes from the flat report (the symlinked private report is ignored)", rows)
	}
}

// TestSliceLineForLastAcceptedDispatch (SOH-584 fatia 3): the line is the
// slice of the agent's LAST accepted dispatch — when the same agent was
// dispatched twice under two slice keys, the last one decides.
func TestSliceLineForLastAcceptedDispatch(t *testing.T) {
	f := newFixture(t)
	f.dispatch("s931a-impl", "20261201T100000", "Slice: FIRST\nType: backend\n",
		map[string]any{"role": "implementer", "kind": "claude", "model": "m1", "effort": "high"})
	f.dispatch("s931a-impl", "20261201T120000", "Slice: SECOND\nType: ui\n",
		map[string]any{"role": "implementer", "kind": "claude", "model": "m2", "effort": ""})
	line, ok := SliceLineFor(f.sd, f.env(), f.root, "s931a-impl")
	if !ok {
		t.Fatal("SliceLineFor: no line")
	}
	if want := sliceLineOf(t, f, "SECOND"); line != want {
		t.Fatalf("line=%q want %q", line, want)
	}
}

// TestSliceLineForIgnoresNonAccepted: an attempted later dispatch does not
// replace the last accepted one.
func TestSliceLineForIgnoresNonAccepted(t *testing.T) {
	f := newFixture(t)
	f.dispatch("s934a-impl", "20261201T100000", "Slice: FIRST\n",
		map[string]any{"role": "implementer", "kind": "claude", "model": "m", "effort": ""})
	f.dispatch("s934a-impl", "20261201T120000", "Slice: SECOND\n",
		map[string]any{"role": "implementer", "kind": "claude", "model": "m", "effort": "", "submission": "attempted"})
	line, ok := SliceLineFor(f.sd, f.env(), f.root, "s934a-impl")
	if !ok {
		t.Fatal("SliceLineFor: no line")
	}
	if want := sliceLineOf(t, f, "FIRST"); line != want {
		t.Fatalf("line=%q want %q", line, want)
	}
}

// TestSliceLineForAgentRuleKey: without a Slice: line the key is the agent
// name rule, and the line is that slice's scoreboard row.
func TestSliceLineForAgentRuleKey(t *testing.T) {
	f := newFixture(t)
	f.dispatch("s933a-impl", "20261201T100000", "Type: backend\n",
		map[string]any{"role": "implementer", "kind": "claude", "model": "m", "effort": ""})
	line, ok := SliceLineFor(f.sd, f.env(), f.root, "s933a-impl")
	if !ok {
		t.Fatal("SliceLineFor: no line")
	}
	if want := sliceLineOf(t, f, "s933a"); line != want {
		t.Fatalf("line=%q want %q", line, want)
	}
}

// TestSliceLineForNoEditSlice: a scout-only slice and an agent with no
// accepted dispatch return false — the release reminder is of implementers.
func TestSliceLineForNoEditSlice(t *testing.T) {
	f := newFixture(t)
	f.dispatch("s932a-scout", "20261201T100000", "Type: docs\n",
		map[string]any{"role": "scouter", "kind": "claude", "model": "m", "effort": ""})
	if line, ok := SliceLineFor(f.sd, f.env(), f.root, "s932a-scout"); ok {
		t.Fatalf("scout-only slice returned a line: %q", line)
	}
	if line, ok := SliceLineFor(f.sd, f.env(), f.root, "nobody-impl"); ok {
		t.Fatalf("unknown agent returned a line: %q", line)
	}
}

// sliceLineOf returns the scoreboard text line of one slice.
func sliceLineOf(t *testing.T, f *fixture, slice string) string {
	t.Helper()
	for _, r := range collectSlices(f.sd, f.env(), f.root) {
		if r.Slice == slice {
			return r.text()
		}
	}
	t.Fatalf("no row for slice %q", slice)
	return ""
}
