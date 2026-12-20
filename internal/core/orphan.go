package core

import (
	"encoding/base64"
	"path/filepath"
	"sort"
	"strings"

	"github.com/djalmajr/soho/internal/backend"
	"github.com/djalmajr/soho/internal/jsonjs"
	"github.com/djalmajr/soho/internal/platform"
	textutil "github.com/djalmajr/soho/internal/text"
	"github.com/djalmajr/soho/internal/transport"
)

// livePanes re-reads a pane listing as the field objects the core helpers
// read: one entry per view, re-parsed from the raw object the transport kept
// on the view.
func livePanes(views []transport.View) []any {
	out := make([]any, 0, len(views))
	for _, v := range views {
		if len(v.Raw) == 0 {
			continue
		}
		if value, _ := jsonjs.Parse(v.Raw); value != nil {
			out = append(out, value)
		}
	}
	return out
}

// Orphan is a live Herdr agent of the current workspace that this project no
// longer owns: its pane and name both match a row of this project's
// released-panes registry (a release without --close leaves the pane alive
// and idle outside the roster), and it is not a roster pane nor the
// orchestrator's own pane.
type Orphan struct {
	Name  string
	Pane  string
	State string
}

// ReleasedPane is one row of the project's released-panes registry
// (<state>/released-panes.tsv): a pane this project released without --close,
// kept until its pane is closed, re-rostered by a spawn, or gone from Herdr.
type ReleasedPane struct {
	Name     string
	Pane     string
	Kind     string
	Released string
	// Row is the agent's full roster line at release time, decoded from the
	// registry's optional fifth column (base64.StdEncoding, so it holds no
	// tabs or newlines). Empty when the column is absent (a row released by
	// an older soho) or undecodable. Only a re-adopt reads it; every other
	// reader uses the first four columns as before.
	Row string
}

// releasedRowArg returns the optional roster line a record caller stored.
func releasedRowArg(row []string) string {
	if len(row) > 0 {
		return row[0]
	}
	return ""
}

const releasedPanesFile = "released-panes.tsv"

const releasedPanesHeader = "# name\tpane\tkind\treleased\n"

// ReleasedPanes reads the registry; a missing or unreadable file reads as no
// released panes. Rows keep file order.
func ReleasedPanes(ctx *Config, env platform.Env, cwd string) []ReleasedPane {
	return readReleasedPanes(StateDirPath(ctx, env, cwd))
}

func readReleasedPanes(dir string) []ReleasedPane {
	raw, err := platform.ReadTextFile(filepath.Join(dir, releasedPanesFile))
	if err != nil {
		return []ReleasedPane{}
	}
	rows := []ReleasedPane{}
	for _, line := range strings.Split(raw, "\n") {
		if line == "" || strings.HasPrefix(line, "#") {
			continue
		}
		f := strings.Split(line, "\t")
		if len(f) < 4 || f[0] == "" || f[1] == "" {
			continue
		}
		row := ReleasedPane{Name: f[0], Pane: f[1], Kind: f[2], Released: f[3]}
		if len(f) > 4 && f[4] != "" {
			if decoded, err := base64.StdEncoding.DecodeString(f[4]); err == nil {
				row.Row = string(decoded)
			}
		}
		rows = append(rows, row)
	}
	return rows
}

// releasedPanesWrite applies one registry change the way the other state
// files are written: StateDir refuses a state dir inside the skill before any
// write, the roster lock serializes the read/rewrite, rows whose pane is
// gone from Herdr (herdr pane get reports pane_not_found) are pruned, and
// the file is rewritten atomically. A pane that fails the get for any other
// cause is kept, so a herdr outage never wipes the registry.
func releasedPanesWrite(ctx *Config, env platform.Env, cwd string, mutate func(rows []ReleasedPane) []ReleasedPane) {
	if err := releasedPanesWriteErr(ctx, env, cwd, mutate); err != nil {
		panic(err)
	}
}

// releasedPanesWriteErr applies the same locked read/prune/rewrite as the
// existing callers, but reports the atomic write failure to the caller that
// needs to handle it (a failed Pi launch). It does not recover panics from
// other failures; only the ordinary write error is returned.
func releasedPanesWriteErr(ctx *Config, env platform.Env, cwd string, mutate func(rows []ReleasedPane) []ReleasedPane) error {
	sd := StateDir(ctx, env, cwd)
	svc := backend.New(env)
	var writeErr error
	WithRosterLock(sd, func() {
		current := readReleasedPanes(sd)
		pruned := make([]ReleasedPane, 0, len(current))
		for _, row := range current {
			if !svc.Terminal.GetGone(nil, transport.Target{ID: row.Pane}, transport.Call{}).Value {
				pruned = append(pruned, row)
			}
		}
		writeErr = writeReleasedPanesErr(sd, mutate(pruned))
	})
	return writeErr
}

// ReleasedPanesRecord registers a release without --close: one row per
// (name, pane), a repeated release refreshes the row.
func ReleasedPanesRecord(ctx *Config, env platform.Env, cwd string, name, pane, kind string, row ...string) {
	releasedPanesWrite(ctx, env, cwd, func(rows []ReleasedPane) []ReleasedPane {
		for i, existing := range rows {
			if existing.Name == name && existing.Pane == pane {
				rows = append(rows[:i], rows[i+1:]...)
				break
			}
		}
		return append(rows, ReleasedPane{Name: name, Pane: pane, Kind: kind, Released: NowStamp(platform.Now()), Row: releasedRowArg(row)})
	})
}

// ReleasedPanesForget removes the registry rows of a pane: the pane is
// closed, or a spawn re-rostered it.
func ReleasedPanesForget(ctx *Config, env platform.Env, cwd string, pane string) {
	releasedPanesWrite(ctx, env, cwd, func(rows []ReleasedPane) []ReleasedPane {
		out := make([]ReleasedPane, 0, len(rows))
		for _, row := range rows {
			if row.Pane != pane {
				out = append(out, row)
			}
		}
		return out
	})
}

func writeReleasedPanes(dir string, rows []ReleasedPane) {
	if err := writeReleasedPanesErr(dir, rows); err != nil {
		panic(err)
	}
}

func writeReleasedPanesErr(dir string, rows []ReleasedPane) error {
	lines := make([]string, 0, len(rows)+1)
	lines = append(lines, releasedPanesHeader)
	for _, row := range rows {
		line := row.Name + "\t" + row.Pane + "\t" + row.Kind + "\t" + row.Released
		if row.Row != "" {
			line += "\t" + base64.StdEncoding.EncodeToString([]byte(row.Row))
		}
		lines = append(lines, line)
	}
	content := ""
	if len(lines) != 0 {
		content = strings.Join(lines, "\n") + "\n"
	}
	return platform.AtomicWrite(filepath.Join(dir, releasedPanesFile), content)
}

// ReleasedPanesRecordErr registers a release without --close and reports a
// bounded registry write failure. It is the Pi failed-start variant of
// ReleasedPanesRecord; the existing callers keep their panic-on-write behavior.
func ReleasedPanesRecordErr(ctx *Config, env platform.Env, cwd string, name, pane, kind string, row ...string) error {
	return releasedPanesWriteErr(ctx, env, cwd, func(rows []ReleasedPane) []ReleasedPane {
		for i, existing := range rows {
			if existing.Name == name && existing.Pane == pane {
				rows = append(rows[:i], rows[i+1:]...)
				break
			}
		}
		return append(rows, ReleasedPane{Name: name, Pane: pane, Kind: kind, Released: NowStamp(platform.Now()), Row: releasedRowArg(row)})
	})
}

// OrphansOf classifies a herdr agent list into the orphans of the current
// workspace: a live agent whose pane and name both match a row of this
// project's released-panes registry, that is not a roster pane and is not
// the orchestrator's own pane (HERDR_PANE_ID). A failed pane list reads as no
// workspace pane, so nothing is classified (no false orphan).
func OrphansOf(ctx *Config, env platform.Env, cwd string, live []any) []Orphan {
	svc := backend.New(env)
	return orphansOfServices(ctx, env, cwd, live, svc)
}

func orphansOfServices(ctx *Config, env platform.Env, cwd string, live []any, svc transport.Services) []Orphan {
	workspacePanes := map[string]bool{}
	for _, pane := range livePanes(svc.Window.ListPanes(nil, transport.Scope{WorkspaceID: WorkspaceID(ctx, env, cwd)}, transport.Call{}).Value) {
		if id := agentField(pane, "pane_id"); id != "" {
			workspacePanes[id] = true
		}
	}
	return classifyOrphans(ctx, env, cwd, live, workspacePanes, svc.Runtime.Caller().PaneID)
}

func classifyOrphans(ctx *Config, env platform.Env, cwd string, live []any, workspacePanes map[string]bool, orchestrator string) []Orphan {
	rosterPanes := map[string]bool{}
	for _, line := range RosterRows(StateDirPath(ctx, env, cwd)) {
		fields := strings.Split(line, "\t")
		if len(fields) > 1 && fields[1] != "" {
			rosterPanes[fields[1]] = true
		}
	}
	released := map[string]bool{}
	for _, row := range ReleasedPanes(ctx, env, cwd) {
		released[row.Name+"\x00"+row.Pane] = true
	}
	out := []Orphan{}
	for _, agent := range live {
		name := agentField(agent, "name")
		pane := agentField(agent, "pane_id")
		if name == "" || pane == "" {
			continue
		}
		if rosterPanes[pane] || pane == orchestrator || !workspacePanes[pane] {
			continue
		}
		if !released[name+"\x00"+pane] {
			continue
		}
		out = append(out, Orphan{Name: name, Pane: pane, State: agentField(agent, "agent_status")})
	}
	sort.SliceStable(out, func(i, j int) bool { return textutil.CompareUTF16(out[i].Name, out[j].Name) < 0 })
	return out
}

// Orphans is OrphansOf over herdr.LiveAgents: a failed agent list dies with
// herdr.LiveAgents' own error, the same way the roster's "other live agents"
// section fails.
func Orphans(ctx *Config, env platform.Env, cwd string) []Orphan {
	svc := backend.New(env)
	live := svc.Runtime.List(nil, transport.Scope{}, transport.Call{}).Value
	return orphansOfServices(ctx, env, cwd, orphanAgentRows(live), svc)
}

// OrphansWithServices uses an invocation's services for its observations.
// Native Core's all-local snapshot also carries each terminal's session, so
// it can supply both the agent and workspace-pane views without another list.
// Legacy retains its distinct agent and workspace-pane operations.
func OrphansWithServices(ctx *Config, env platform.Env, cwd string, svc transport.Services) []Orphan {
	if TransportMode(ctx, env) != "hc" {
		live := svc.Runtime.List(nil, transport.Scope{}, transport.Call{}).Value
		return orphansOfServices(ctx, env, cwd, orphanAgentRows(live), svc)
	}
	caller := svc.Runtime.Caller()
	if caller.WorkspaceID == "" {
		return nil
	}
	listed := svc.Runtime.List(nil, transport.Scope{All: true}, transport.Call{})
	if listed.Err != nil || !listed.Valid {
		return nil
	}
	workspacePanes := map[string]bool{}
	live := make([]transport.Terminal, 0, len(listed.Value))
	for _, terminal := range listed.Value {
		// The explicit label, as the labeled listing selected it: an
		// unlabeled terminal's hc-<address> fallback is not membership.
		if terminal.SessionLabel == caller.WorkspaceID {
			workspacePanes[terminal.PaneID] = true
			live = append(live, terminal)
		}
	}
	return classifyOrphans(ctx, env, cwd, orphanAgentRows(live), workspacePanes, caller.PaneID)
}

func orphanAgentRows(live []transport.Terminal) []any {
	rows := make([]any, 0, len(live))
	for _, a := range live {
		rows = append(rows, jsonjs.O("name", a.Name, "pane_id", a.PaneID, "agent_status", a.State))
	}
	return rows
}

// FindOrphan reports the orphan named exactly name, when it has one.
func FindOrphan(name string, ctx *Config, env platform.Env, cwd string) (Orphan, bool) {
	for _, orphan := range Orphans(ctx, env, cwd) {
		if orphan.Name == name {
			return orphan, true
		}
	}
	return Orphan{}, false
}

// FindOrphanInSnapshot reports the orphan named exactly name in a terminal
// listing the caller already took: the one bounded session-scoped snapshot
// the release --close path shares with its not-in-roster refusal (SOH-854
// round 2 F1), collapsing FindOrphan's two session reads — the session's
// agent list and its workspace pane list — into that single listing. The
// listing is the caller's session already (hc's ls --label filter), so
// every terminal it returns is a workspace pane and an agent candidate,
// the same two sets FindOrphan's reads produced, and the classification is
// classifyOrphans' over them: the caller's own pane is never an orphan. It
// lists nothing; a nil listing — a timed-out or failed snapshot — finds no
// orphan, as Orphans reads a failed session list.
func FindOrphanInSnapshot(name string, ctx *Config, env platform.Env, cwd string, caller transport.Caller, terminals []transport.Terminal) (Orphan, bool) {
	if caller.WorkspaceID == "" {
		return Orphan{}, false
	}
	workspacePanes := map[string]bool{}
	live := make([]transport.Terminal, 0, len(terminals))
	for _, terminal := range terminals {
		workspacePanes[terminal.PaneID] = true
		live = append(live, terminal)
	}
	for _, orphan := range classifyOrphans(ctx, env, cwd, orphanAgentRows(live), workspacePanes, caller.PaneID) {
		if orphan.Name == name {
			return orphan, true
		}
	}
	return Orphan{}, false
}
