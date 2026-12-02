package wait

// SOH-559: the workspace status listing, the named-status resolution and the
// lane text of the quota line follow the current effective lane membership.
// The live roster fixture carries one admitted role, one omitted role wearing
// the admitted lane's recorded name and one admitted role whose recorded
// column is stale. Omitted rows are never probed, never shown and never
// counted; a named query for one refuses instead of emitting a status line;
// the lane text ignores the recorded column; lanes=off keeps the installed
// behavior.

import (
	"strings"
	"testing"

	"github.com/djalmajr/soho/internal/core"
	"github.com/djalmajr/soho/internal/testutil/fakecli"
)

// laneProbeRules names the fake herdr answers for the roster workers. With
// quota set, the visible read shows a quota stop instead of a plain screen.
type laneProbeRules struct {
	states map[string]string // agent -> agent_status
	quota  bool
}

func (g laneProbeRules) rules() []fakecli.Rule {
	rules := []fakecli.Rule{{Argv: []string{"agent", "list"}, Stdout: `{"result":{"agents":[]}}`}}
	for name, state := range g.states {
		rules = append(rules, fakecli.Rule{Argv: []string{"agent", "get", name}, Stdout: `{"result":{"agent":{"agent_status":"` + state + `"}}}`})
		visible := "plain screen\n"
		if g.quota {
			visible = "You've hit your usage limit\nResets at 9:00 AM\n"
		}
		rules = append(rules,
			fakecli.Rule{Argv: []string{"agent", "read", name, "--source", "visible", "--lines", "20"}, Stdout: visible},
			fakecli.Rule{Argv: []string{"agent", "read", name, "--source", "recent-unwrapped", "--lines", "40"}, Stdout: "plain screen\n"},
		)
	}
	return rules
}

// activeLaneFixture: lanes carry only implementer (lane "build"); inspector
// is omitted by choice and its row records the admitted lane's name; the
// "stale" row is admitted but its recorded column names a lane that exists
// in no config.
func activeLaneFixture(t *testing.T, probe laneProbeRules) statusViewFixture {
	t.Helper()
	f := newStatusViewFixture(t,
		"impl\tp1\tclaude\timplementer\tanthropic\t\t\t\tmodel-x\t\t\tbuild\n"+
			"omit\tp2\tagy\tinspector\tagy\t\t\t\tmodel-y\t\t\tbuild\n"+
			"stale\tp3\tclaude\timplementer\tanthropic\t\t\t\tmodel-x\t\t\tops\n",
		probe.rules())
	f.ctx.Entries["lane_build_roles"] = core.ConfigEntry{Value: "implementer", Source: "project"}
	f.ctx.Order = append(f.ctx.Order, "lane_build_roles")
	return f
}

func TestStatusWorkspaceListingSkipsRolesOutsideLanes(t *testing.T) {
	// Mutation captured: listing the roster by the recorded lane column (or
	// unfiltered) probes and shows the omitted inspector row.
	f := activeLaneFixture(t, laneProbeRules{states: map[string]string{"impl": "idle", "omit": "idle", "stale": "idle"}})
	before := f.fixtureBefore(t)
	code, out, errOut := f.runStatus(t, nil)
	if code != 0 {
		t.Fatalf("code=%d out=%q stderr=%q", code, out, errOut)
	}
	if !strings.Contains(out, "impl\tno-report-yet") || !strings.Contains(out, "stale\tno-report-yet") {
		t.Fatalf("admitted workers missing from listing: %q", out)
	}
	// The listing publishes no group, names or count of omitted rows, not
	// even as a skip note.
	if strings.Contains(out, "omit") || strings.Contains(errOut, "omit") || strings.Contains(errOut, "skipped") {
		t.Fatalf("row outside every lane was shown or counted: out=%q stderr=%q", out, errOut)
	}
	// The omitted worker was not probed at all.
	for _, argv := range f.callLog(t) {
		if argv == "agent get omit" || strings.HasPrefix(argv, "agent read omit") {
			t.Fatalf("the omitted row was probed: %q", argv)
		}
	}
	// status leaves the omitted worker's bytes (and every state byte) unchanged.
	assertTreeUnchanged(t, "workspace status", before, f.fixtureBefore(t))
}

func TestStatusNamedQueryRefusesRowOutsideLanes(t *testing.T) {
	// Mutation captured: allowing the omitted named-status query (no
	// membership check in the resolver) probes the row and emits its status
	// line instead of refusing.
	f := activeLaneFixture(t, laneProbeRules{states: map[string]string{"impl": "idle", "omit": "idle", "stale": "idle"}})
	before := f.fixtureBefore(t)
	code, out, errOut := f.runStatus(t, []string{"omit"})
	if code != 0 {
		t.Fatalf("code=%d out=%q stderr=%q, want the refusal at code 0", code, out, errOut)
	}
	if strings.Contains(out, "omit") {
		t.Fatalf("a row outside every lanes emitted a status line: %q", out)
	}
	if !strings.Contains(errOut, "'omit'") || !strings.Contains(errOut, "role 'inspector'") || !strings.Contains(errOut, "not in any lane") {
		t.Fatalf("stderr lacks the named refusal: %q", errOut)
	}
	for _, argv := range f.callLog(t) {
		if argv == "agent get omit" || strings.HasPrefix(argv, "agent read omit") {
			t.Fatalf("the refused row was probed: %q", argv)
		}
	}
	assertTreeUnchanged(t, "named status refusal", before, f.fixtureBefore(t))
}

func TestStatusQuotaLaneTextFollowsMembership(t *testing.T) {
	// Mutation captured: reading the lane text from the recorded column
	// reports lane=ops for the stale implementer quota stop; the omitted
	// inspector must not be probed or reported at all.
	f := activeLaneFixture(t, laneProbeRules{states: map[string]string{"impl": "error", "omit": "error", "stale": "error"}, quota: true})
	code, out, _ := f.runStatus(t, []string{"impl"})
	if code != 11 || !strings.Contains(out, `"status":"quota"`) || !strings.Contains(out, `"lane":"build"`) {
		t.Fatalf("admitted quota: code=%d out=%q", code, out)
	}
	code, out, _ = f.runStatus(t, []string{"stale"})
	if code != 11 || !strings.Contains(out, `"status":"quota"`) || !strings.Contains(out, `"lane":"build"`) {
		t.Fatalf("stale column must not drive the lane text: code=%d out=%q", code, out)
	}
	code, out, errOut := f.runStatus(t, []string{"omit"})
	if code != 0 || strings.Contains(out, `"status":"quota"`) || !strings.Contains(errOut, "not in any lane") {
		t.Fatalf("omitted quota must refuse, not report: code=%d out=%q stderr=%q", code, out, errOut)
	}
}

func TestStatusListingAllRowsHiddenPublishesNoCounts(t *testing.T) {
	// With every roster row outside the lanes, the listing points at the raw
	// roster without naming or counting the hidden rows.
	f := activeLaneFixture(t, laneProbeRules{states: map[string]string{"impl": "idle", "omit": "idle", "stale": "idle"}})
	f.env["SOHO_LANES"] = "on"
	f.ctx.Entries["lane_build_roles"] = core.ConfigEntry{Value: "tester", Source: "project"}
	code, out, errOut := f.runStatus(t, nil)
	if code != 0 {
		t.Fatalf("code=%d out=%q stderr=%q", code, out, errOut)
	}
	if strings.Contains(out, "\t") {
		t.Fatalf("hidden rows were listed: %q", out)
	}
	if !strings.Contains(errOut, "no roster row is visible") || strings.Contains(errOut, "no agents in the roster") {
		t.Fatalf("stderr must point at the raw roster without claiming an empty one: %q", errOut)
	}
	if strings.Contains(errOut, "omit") || strings.Contains(errOut, "impl") {
		t.Fatalf("hidden rows were named: %q", errOut)
	}
}

func TestStatusListingLanesOffShowsEveryRow(t *testing.T) {
	// lanes=off keeps the installed listing: no filtering, no skip note, and
	// the omitted-looking row resolves by name exactly as before.
	f := activeLaneFixture(t, laneProbeRules{states: map[string]string{"impl": "idle", "omit": "idle", "stale": "idle"}})
	f.env["SOHO_LANES"] = "off"
	code, out, errOut := f.runStatus(t, nil)
	if code != 0 || !strings.Contains(out, "impl\tno-report-yet") || !strings.Contains(out, "omit\tno-report-yet") {
		t.Fatalf("lanes=off listing: code=%d out=%q", code, out)
	}
	if strings.Contains(errOut, "skipped") {
		t.Fatalf("lanes=off must not skip rows: %q", errOut)
	}
	if code, out, _ := f.runStatus(t, []string{"omit"}); code != 0 || !strings.Contains(out, "omit\tno-report-yet") {
		t.Fatalf("lanes=off named status: code=%d out=%q", code, out)
	}
}
