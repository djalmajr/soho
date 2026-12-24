// The comeback model's Go tests (SOH-998 stage 1): each invariant fails on a
// snapshot that breaks it and holds on the one next to it, and the actions run
// through the handler over the real soho and the fake core.
package main

import (
	"encoding/json"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"testing"
)

// wantComeback runs the check and compares the invariant it names ("" = none).
func wantComeback(t *testing.T, want string, rows []comebackSnapRow, events ...comebackEvent) {
	t.Helper()
	if name, message, _, _ := checkComeback(rows, events); name != want || (name != "") != (message != "") {
		t.Fatalf("checkComeback = %q (%s), want %q", name, message, want)
	}
}

func TestComebackNeverOnItself(t *testing.T) {
	state := comebackState{Roster: "r", Released: "l", Terminal: "t", Accepted: "a"}
	for _, op := range []string{"release", "reopen", "accept"} {
		event := func(exit int, after comebackState) comebackEvent {
			return comebackEvent{
				Action: comebackAction{Op: op, Name: "w", Caller: comebackSelf},
				Worker: comebackWorker{Name: "w", State: comebackLive},
				Exit:   exit, Want: 2, Before: state, After: after,
			}
		}
		for _, tc := range []struct {
			name, want string
			ev         comebackEvent
		}{
			{"refused", "", event(2, state)},
			{"accepted_command", "never-on-itself", event(0, state)},
			{"other_exit", "never-on-itself", event(3, state)},
			{"roster_changed", "never-on-itself", event(2, comebackState{"", "l", "t", "a"})},
			{"released_list_changed", "never-on-itself", event(2, comebackState{"r", "", "t", "a"})},
			{"terminal_changed", "never-on-itself", event(2, comebackState{"r", "l", "", "a"})},
			{"accepted_record_changed", "never-on-itself", event(2, comebackState{"r", "l", "t", ""})},
		} {
			t.Run(op+"/"+tc.name, func(t *testing.T) { wantComeback(t, tc.want, nil, tc.ev) })
		}
	}
}

func TestComebackOneRow(t *testing.T) {
	row := func(name, terminal, list string, live bool) comebackSnapRow {
		return comebackSnapRow{Name: name, Terminal: terminal, List: list, Live: live}
	}
	for _, tc := range []struct {
		name, want string
		rows       []comebackSnapRow
	}{
		{"one_each", "", []comebackSnapRow{row("a", "t1", "roster", true), row("b", "t2", "released", true)}},
		{"both_lists", "one-row", []comebackSnapRow{row("a", "t1", "roster", true), row("a", "t1", "released", true)}},
		{"twice_in_the_roster", "one-row", []comebackSnapRow{row("a", "t1", "roster", true), row("a", "t1", "roster", true)}},
		{"twice_in_the_released_list", "one-row", []comebackSnapRow{row("a", "t1", "released", true), row("a", "t1", "released", true)}},
		{"one_terminal_two_names", "one-row", []comebackSnapRow{row("a", "t1", "roster", true), row("b", "t1", "released", true)}},
		{"one_name_two_terminals", "one-row", []comebackSnapRow{row("a", "t1", "roster", true), row("a", "t2", "released", true)}},
		{"the_row_of_a_gone_terminal", "", []comebackSnapRow{row("a", "t1", "roster", true), row("a", "t2", "released", false)}},
	} {
		t.Run(tc.name, func(t *testing.T) { wantComeback(t, tc.want, tc.rows) })
	}
}

func TestComebackKeepsTheWorker(t *testing.T) {
	good := comebackRosterRow{Terminal: "w", Gen: 1, Role: "implementer", Kind: "pi", Folder: "a", Live: true, Line: "w\tw\tpi\timplementer\tgpt"}
	with := func(change func(*comebackRosterRow)) []comebackRosterRow {
		row := good
		change(&row)
		return []comebackRosterRow{row}
	}
	for _, tc := range []struct {
		name, want string
		exit       int
		rows       []comebackRosterRow
	}{
		{"same_worker", "", 0, []comebackRosterRow{good}},
		{"other_terminal", "comeback-keeps-the-worker", 0, with(func(r *comebackRosterRow) { r.Terminal = "w-2" })},
		{"new_terminal_of_the_name", "comeback-keeps-the-worker", 0, with(func(r *comebackRosterRow) { r.Gen = 2 })},
		{"other_role", "comeback-keeps-the-worker", 0, with(func(r *comebackRosterRow) { r.Role = "scouter" })},
		{"other_kind", "comeback-keeps-the-worker", 0, with(func(r *comebackRosterRow) { r.Kind = "claude" })},
		{"other_folder", "comeback-keeps-the-worker", 0, with(func(r *comebackRosterRow) { r.Folder = "b" })},
		{"other_setting", "comeback-keeps-the-worker", 0, with(func(r *comebackRosterRow) { r.Line = "w\tw\tpi\timplementer\tother" })},
		{"terminal_gone", "comeback-keeps-the-worker", 0, with(func(r *comebackRosterRow) { r.Live = false })},
		{"no_row", "comeback-keeps-the-worker", 0, nil},
		{"two_rows", "comeback-keeps-the-worker", 0, []comebackRosterRow{good, good}},
		{"refused_by_a_full_lane", "", 10, nil},
	} {
		t.Run(tc.name, func(t *testing.T) {
			wantComeback(t, tc.want, nil, comebackEvent{
				Action: comebackAction{Op: "dispatch", Name: "w"},
				Worker: comebackWorker{Name: "w", State: comebackReleased, Terminal: "w", Gen: 1, Role: "implementer", Folder: "a", Row: good.Line},
				Exit:   tc.exit, Rows: tc.rows, TerminalLive: true,
			})
		})
	}
}

func TestComebackClosedStaysClosed(t *testing.T) {
	for _, tc := range []struct {
		name, want string
		exit       int
		rows       []comebackRosterRow
		live       bool
	}{
		{"refused", "", 3, nil, false},
		{"dispatched", "closed-stays-closed", 0, nil, false},
		{"in_the_roster", "closed-stays-closed", 3, []comebackRosterRow{{Terminal: "w"}}, false},
		{"terminal_live", "closed-stays-closed", 3, nil, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			wantComeback(t, tc.want, nil, comebackEvent{
				Action: comebackAction{Op: "dispatch", Name: "w"},
				Worker: comebackWorker{Name: "w", State: comebackClosed},
				Exit:   tc.exit, Want: 3, Rows: tc.rows, TerminalLive: tc.live,
			})
		})
	}
}

// The terminal of a closed worker is looked at without any dispatch.
func TestComebackClosedTerminalIsGone(t *testing.T) {
	row := comebackSnapRow{Name: "w", Terminal: "w", List: comebackClosed}
	wantComeback(t, "", []comebackSnapRow{row})
	row.Live = true
	wantComeback(t, "closed-stays-closed", []comebackSnapRow{row})
}

// TestComebackReopenOpensATerminal holds a reopen that exits 0 and opens
// nothing, over a stand-in for soho: a live worker and a released one.
func TestComebackReopenOpensATerminal(t *testing.T) {
	for _, state := range []string{comebackLive, comebackReleased} {
		t.Run(state, func(t *testing.T) {
			h := fakeSohoHost(t, 0)
			d := openComebackTrial(t, h, "")
			w := &comebackWorker{Name: "soh998-c0", State: state, Terminal: "soh998-c0", Gen: 1}
			h.trial.comeback.workers = []*comebackWorker{w}
			count := filepath.Join(h.trial.coreDir, "spawns", w.Name)
			if err := os.MkdirAll(filepath.Dir(count), 0o700); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(count, []byte("1\n"), 0o600); err != nil {
				t.Fatal(err)
			}
			reply := d.act("reopen", w.Name, false, "")
			if reply.OK || reply.Error.Failure == nil || reply.Error.Failure.Name != "act-reopen-replacement" {
				t.Fatalf("a reopen that opened nothing answered %+v, want act-reopen-replacement", reply)
			}
			// The control: the core counted a new terminal.
			if err := os.WriteFile(count, []byte("2\n"), 0o600); err != nil {
				t.Fatal(err)
			}
			if reply := d.act("reopen", w.Name, false, ""); !reply.OK || w.State != comebackLive || w.Gen != 2 {
				t.Fatalf("a reopen that opened a terminal answered %+v with %+v", reply, *w)
			}
		})
	}
}

// TestComebackChoices holds what each state offers: the self actions while the
// terminal is open and never after it closed.
func TestComebackChoices(t *testing.T) {
	forms := func(m *comebackModel, name string) []string {
		out := []string{}
		for _, c := range m.choices() {
			a := c.(map[string]any)["action"].(comebackAction)
			if a.Name != name {
				continue
			}
			form := a.Op
			if a.Close {
				form += "--close"
			}
			if a.Caller != "" {
				form = a.Caller + ":" + form
			}
			out = append(out, form)
		}
		slices.Sort(out)
		return out
	}
	self := []string{"self:accept", "self:release", "self:release--close", "self:reopen"}
	for _, tc := range []struct {
		state, task string
		want        []string
	}{
		{"", "", []string{"spawn"}},
		{comebackLive, "", append([]string{"accept", "dispatch", "release", "release--close", "reopen"}, self...)},
		{comebackLive, taskOpen, append([]string{"accept", "dispatch", "release", "release--close", "reopen", "report"}, self...)},
		{comebackReleased, "", append([]string{"dispatch", "release--close", "reopen"}, append(self, "spawn")...)},
		{comebackClosed, "", []string{"dispatch", "spawn"}},
	} {
		m := newComebackModel()
		if tc.state != "" {
			m.workers = []*comebackWorker{{Name: "soh998-c0", State: tc.state, Task: tc.task}}
		}
		if got := forms(m, "soh998-c0"); !slices.Equal(got, tc.want) {
			t.Errorf("state %q task %q offers %v, want %v", tc.state, tc.task, got, tc.want)
		}
	}
}

// TestComebackUnexpectedExitFails holds the acts no invariant judges: an exit
// the documentation does not give is a named assertion and records nothing.
func TestComebackUnexpectedExitFails(t *testing.T) {
	h := fakeSohoHost(t, 4)
	d := openComebackTrial(t, h, "")
	reply := d.act("spawn", "soh998-c0", false, "")
	if reply.OK || reply.Error.Failure == nil || reply.Error.Failure.Name != "act-spawn-exit" {
		t.Fatalf("a spawn that exited 4 answered %+v, want act-spawn-exit", reply)
	}
	if len(h.trial.comeback.workers) != 0 {
		t.Fatalf("the failed spawn recorded %+v", h.trial.comeback.workers)
	}
	// The trial's folder goes with it after a failure too.
	dir := h.trial.dir
	h.closeTrial()
	if _, err := os.Stat(dir); !os.IsNotExist(err) {
		t.Fatalf("the trial's folder is still there: %v", err)
	}
}

func TestComebackOpenRefusesAnotherBug(t *testing.T) {
	h := &host{tmp: t.TempDir()}
	reply, _ := h.handle(Request{ID: 1, Op: "open", Raw: map[string]json.RawMessage{
		"test": json.RawMessage(`"comeback"`), "bug": json.RawMessage(`"stale-roster"`),
	}})
	if reply.OK || h.trial != nil {
		t.Fatalf("open = %+v, want the other test's bug refused", reply)
	}
}

// comebackDriver runs one trial through the handler, as tear does.
type comebackDriver struct {
	t  *testing.T
	h  *host
	id int
}

func openComebackTrial(t *testing.T, h *host, bug string) *comebackDriver {
	t.Helper()
	return openTrialOf(t, h, comebackTestID, bug)
}

func openTrialOf(t *testing.T, h *host, test, bug string) *comebackDriver {
	t.Helper()
	d := &comebackDriver{t: t, h: h}
	raw := map[string]json.RawMessage{"test": json.RawMessage(`"` + test + `"`)}
	if bug != "" {
		raw["bug"] = json.RawMessage(`"` + bug + `"`)
	}
	if reply := d.handle("open", raw); !reply.OK {
		t.Fatalf("open = %+v", reply.Error)
	}
	t.Cleanup(func() { h.closeTrial() })
	return d
}

func (d *comebackDriver) handle(op string, raw map[string]json.RawMessage) *Reply {
	d.t.Helper()
	d.id++
	reply, err := d.h.handle(Request{ID: d.id, Op: op, Raw: raw})
	if err != nil {
		d.t.Fatal(err)
	}
	return reply
}

func (d *comebackDriver) act(op, name string, closeIt bool, caller string) *Reply {
	d.t.Helper()
	action, _ := json.Marshal(comebackAction{Op: op, Name: name, Close: closeIt, Caller: caller})
	return d.handle("act", map[string]json.RawMessage{"node": json.RawMessage(`"soho"`), "action": action})
}

// step acts, wants the exit and returns the invariant the check then names.
func (d *comebackDriver) step(form, name string, exit int) string {
	d.t.Helper()
	op, caller := form, ""
	if rest, ok := strings.CutPrefix(form, "self:"); ok {
		op, caller = rest, comebackSelf
	}
	op, closeIt := strings.CutSuffix(op, "--close")
	reply := d.act(op, name, closeIt, caller)
	if !reply.OK {
		d.t.Fatalf("%s %s = %+v", form, name, reply.Error)
	}
	if op != "report" && reply.Result.(map[string]any)["exit"] != exit {
		d.t.Fatalf("%s %s = %v, want exit %d", form, name, reply.Result, exit)
	}
	if look := d.handle("settle", nil); !look.OK {
		d.t.Fatalf("settle after %s %s = %+v", form, name, look.Error)
	}
	if check := d.handle("check", nil); !check.OK {
		if check.Error.Failure == nil {
			d.t.Fatalf("check after %s %s = %+v", form, name, check.Error)
		}
		return check.Error.Failure.Name
	}
	return ""
}

func (d *comebackDriver) clean(form, name string, exit int) {
	d.t.Helper()
	if broken := d.step(form, name, exit); broken != "" {
		d.t.Fatalf("%s %s broke %s", form, name, broken)
	}
}

// wantLists reads the two files soho wrote and compares their names.
func (d *comebackDriver) wantLists(roster, released string) {
	d.t.Helper()
	for file, want := range map[string]string{"agents.tsv": roster, "released-panes.tsv": released} {
		data, _ := os.ReadFile(filepath.Join(d.h.trial.stateDir, "tear-fake-session", file))
		names := []string{}
		for _, line := range strings.Split(string(data), "\n") {
			if name, _, ok := strings.Cut(line, "\t"); ok && !strings.HasPrefix(line, "#") {
				names = append(names, name)
			}
		}
		if got := strings.Join(names, " "); got != want {
			d.t.Fatalf("%s holds %q, want %q", file, got, want)
		}
	}
}

// TestComebackOverTheRealSoho drives fixed orders through the handler, with
// soho and the fake core built from this tree.
func TestComebackOverTheRealSoho(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("the Tear host runs on macOS and Linux only; no Windows job drives it")
	}
	root, err := repoRoot()
	if err != nil {
		t.Fatal(err)
	}
	h := &host{root: root, tmp: t.TempDir()}
	if err := h.build(); err != nil {
		t.Fatal(err)
	}
	previous := theHost
	theHost = h
	t.Cleanup(func() { theHost = previous })
	// Each order has a host of its own over the same binaries, so they run
	// side by side.
	open := func(t *testing.T, bug string) *comebackDriver {
		t.Parallel()
		return openComebackTrial(t, &host{tmp: h.tmp, hcBin: h.hcBin}, bug)
	}
	const c0, c1, c2 = "soh998-c0", "soh998-c1", "soh998-c2"

	// F1.1: released twice, with a comeback after each release.
	t.Run("released_twice_comes_back_twice", func(t *testing.T) {
		d := open(t, "")
		d.clean("spawn", c0, 0)
		d.clean("release", c0, 0)
		d.wantLists("", c0)
		d.clean("dispatch", c0, 0)
		d.wantLists(c0, "")
		d.clean("release", c0, 0)
		d.wantLists("", c0)
		d.clean("reopen", c0, 0)
		d.wantLists(c0, "")
		dir := d.h.trial.dir
		d.h.closeTrial()
		if _, err := os.Stat(dir); !os.IsNotExist(err) {
			t.Fatalf("the trial's folder is still there: %v", err)
		}
	})
	// F1.2: two workers of one role; only the released one moves, a full lane
	// keeps it out, and a freed slot lets it in.
	t.Run("two_of_a_role_one_released", func(t *testing.T) {
		d := open(t, "")
		d.clean("spawn", c0, 0)
		d.clean("spawn", c1, 0)
		d.clean("release", c0, 0)
		d.wantLists(c1, c0)
		d.clean("spawn", c2, 0)
		d.clean("dispatch", c0, 10)
		d.clean("reopen", c0, 10)
		d.wantLists(c1+" "+c2, c0)
		d.clean("release--close", c2, 0)
		d.clean("dispatch", c0, 0)
		d.wantLists(c1+" "+c0, "")
	})
	t.Run("never_on_itself", func(t *testing.T) {
		d := open(t, "")
		d.clean("spawn", c0, 0)
		d.clean("dispatch", c0, 0)
		d.clean("report", c0, 0)
		// The report is complete: only the refusal keeps the accept out.
		for _, form := range []string{"self:release", "self:release--close", "self:reopen", "self:accept"} {
			d.clean(form, c0, 2)
		}
		d.wantLists(c0, "")
		d.clean("release", c0, 0)
		for form, exit := range map[string]int{"self:release": 3, "self:release--close": 2, "self:reopen": 2, "self:accept": 3} {
			d.clean(form, c0, exit)
		}
		d.wantLists("", c0)
	})
	t.Run("closed_stays_closed", func(t *testing.T) {
		d := open(t, "")
		d.clean("spawn", c0, 0)
		d.clean("release", c0, 0)
		d.clean("release--close", c0, 0)
		d.clean("dispatch", c0, 3)
		d.clean("spawn", c0, 0)
		d.clean("dispatch", c0, 0)
		d.clean("report", c0, 0)
		d.clean("accept", c0, 0)
		d.clean("dispatch", c0, 3)
		d.wantLists("", "")
	})
	// A released name is taken in the core: its spawn opens a second worker.
	t.Run("spawn_of_a_released_name", func(t *testing.T) {
		d := open(t, "")
		d.clean("spawn", c0, 0)
		d.clean("release", c0, 0)
		d.clean("spawn", c0, 0)
		d.wantLists(c0+"-2", c0)
		d.clean("dispatch", c0, 0)
		d.wantLists(c0+"-2 "+c0, "")
	})
	// The planted bug fails at the comeback and not before it.
	t.Run("planted_kept_released_row", func(t *testing.T) {
		d := open(t, comebackBugName)
		d.clean("spawn", c0, 0)
		d.clean("release", c0, 0)
		if broken := d.step("dispatch", c0, 0); broken != "one-row" {
			t.Fatalf("the planted bug broke %q, want one-row", broken)
		}
	})
}
