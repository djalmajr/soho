package wait

// SOH-559: the workspace status listing and the lane text of the quota and
// refusal lines follow the current effective lane membership. The live
// roster fixture carries one admitted role and one omitted role wearing the
// admitted lane's recorded name; the omitted worker is never probed or
// shown by the workspace listing, its bytes are never touched, and its
// direct `status <name>` and lane text keep their contracts.

import (
	"strings"
	"testing"

	"github.com/djalmajr/soho/internal/core"
	"github.com/djalmajr/soho/internal/testutil/fakecli"
)

// laneProbeRules names the fake herdr answers for the two roster workers.
// With quota set, the visible read shows a quota stop instead of a plain
// screen.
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
// is omitted by choice and its row records the admitted lane's name.
func activeLaneFixture(t *testing.T, probe laneProbeRules) statusViewFixture {
	t.Helper()
	f := newStatusViewFixture(t,
		"impl\tp1\tclaude\timplementer\tanthropic\t\t\t\tmodel-x\t\t\tbuild\n"+
			"omit\tp2\tagy\tinspector\tagy\t\t\t\tmodel-y\t\t\tbuild\n",
		probe.rules())
	f.ctx.Entries["lane_build_roles"] = core.ConfigEntry{Value: "implementer", Source: "project"}
	f.ctx.Order = append(f.ctx.Order, "lane_build_roles")
	return f
}

func TestStatusWorkspaceListingSkipsRolesOutsideLanes(t *testing.T) {
	// Mutation captured: listing the roster by the recorded lane column (or
	// unfiltered) probes and shows the omitted inspector row.
	f := activeLaneFixture(t, laneProbeRules{states: map[string]string{"impl": "idle", "omit": "idle"}})
	before := f.fixtureBefore(t)
	code, out, errOut := f.runStatus(t, nil)
	if code != 0 {
		t.Fatalf("code=%d out=%q stderr=%q", code, out, errOut)
	}
	if !strings.Contains(out, "impl\tno-report-yet") {
		t.Fatalf("admitted worker missing from listing: %q", out)
	}
	if strings.Contains(out, "omit") {
		t.Fatalf("row outside every lane was shown: %q", out)
	}
	if !strings.Contains(errOut, "skipped 1 roster row") || !strings.Contains(errOut, "outside every lane") {
		t.Fatalf("stderr lacks the skip note: %q", errOut)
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

func TestStatusDirectNameKeepsRowOutsideLanes(t *testing.T) {
	// Explicit lifecycle operations still resolve the unassigned-looking
	// managed row: the membership decision changes visibility and lane text,
	// never the row's own resolution.
	f := activeLaneFixture(t, laneProbeRules{states: map[string]string{"impl": "idle", "omit": "idle"}})
	code, out, errOut := f.runStatus(t, []string{"omit"})
	if code != 0 || !strings.Contains(out, "omit\tno-report-yet") {
		t.Fatalf("code=%d out=%q stderr=%q, want the direct row resolved", code, out, errOut)
	}
}

func TestStatusQuotaLaneTextFollowsMembership(t *testing.T) {
	// Mutation captured: reading the lane text from the recorded column
	// alone reports lane=build for the omitted inspector quota stop.
	f := activeLaneFixture(t, laneProbeRules{states: map[string]string{"impl": "error", "omit": "error"}, quota: true})
	code, out, _ := f.runStatus(t, []string{"impl"})
	if code != 11 || !strings.Contains(out, `"status":"quota"`) || !strings.Contains(out, `"lane":"build"`) {
		t.Fatalf("admitted quota: code=%d out=%q", code, out)
	}
	code, out, _ = f.runStatus(t, []string{"omit"})
	if code != 11 || !strings.Contains(out, `"status":"quota"`) || !strings.Contains(out, `"lane":""`) {
		t.Fatalf("omitted quota must not carry the stale lane: code=%d out=%q", code, out)
	}
}

func TestStatusListingLanesOffShowsEveryRow(t *testing.T) {
	// lanes=off keeps the installed listing: no filtering, no skip note.
	f := activeLaneFixture(t, laneProbeRules{states: map[string]string{"impl": "idle", "omit": "idle"}})
	f.env["SOHO_LANES"] = "off"
	code, out, errOut := f.runStatus(t, nil)
	if code != 0 || !strings.Contains(out, "impl\tno-report-yet") || !strings.Contains(out, "omit\tno-report-yet") {
		t.Fatalf("lanes=off listing: code=%d out=%q", code, out)
	}
	if strings.Contains(errOut, "skipped") {
		t.Fatalf("lanes=off must not skip rows: %q", errOut)
	}
}
