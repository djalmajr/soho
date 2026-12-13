package cli

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"

	"github.com/djalmajr/soho/internal/backend"
	"github.com/djalmajr/soho/internal/core"
	"github.com/djalmajr/soho/internal/doctor"
	"github.com/djalmajr/soho/internal/hcbackend"
	"github.com/djalmajr/soho/internal/jsonjs"
	"github.com/djalmajr/soho/internal/kinds"
	"github.com/djalmajr/soho/internal/platform"
	"github.com/djalmajr/soho/internal/sessionmeta"
	"github.com/djalmajr/soho/internal/transport"
	waitpkg "github.com/djalmajr/soho/internal/wait"
)

// cmdHandoff is `soho handoff <terminal> [--plan]` (SOH-504): the orchestrator of an
// hc session hands the orchestration to another live terminal of the same
// project. With --plan (before or after the terminal) it runs the same
// checks and prints what the handoff would do without changing anything.
// Every refusal runs before the first change; after it, in order,
// the target is labeled with the session, the label is read back, the
// private orchestrator record is rewritten with the target's identity (the
// session start is preserved), the summary is published atomically at
// <state>/handoff.json, and the caller's recorded wakes that Core reports
// live and parented by the caller are closed through the transport. No
// other child is touched, the target is never renamed or retitled, no roster
// row is removed and the old terminal's label stays. Exit codes: 2 usage or
// a non-hc transport, 3 a refusal of the caller or the target, 4 state
// unavailable or unreadable, 6 a partial result after the first change.
func cmdHandoff(argv []string, cfg *core.Config, env platform.Env, cwd string) int {
	plan := false
	targetArg := ""
	for _, arg := range argv {
		switch {
		case arg == "--plan":
			if plan {
				platform.Die("handoff: usage: soho handoff <terminal> [--plan]", 2)
			}
			plan = true
		case arg == "" || arg[0] == '-':
			platform.Die("handoff: usage: soho handoff <terminal> [--plan]", 2)
		default:
			if targetArg != "" {
				platform.Die("handoff: usage: soho handoff <terminal> [--plan]", 2)
			}
			targetArg = arg
		}
	}
	if targetArg == "" {
		platform.Die("handoff: usage: soho handoff <terminal> [--plan]", 2)
	}
	// The transport refusal comes before any transport call: a non-hc
	// invocation never reaches hc.
	if env.Get("SOHO_TRANSPORT") != "hc" {
		platform.Die("handoff: needs transport=hc; nothing was changed", 2)
	}
	target := targetArg
	if !transport.ValidTerminalName(target) {
		platform.Die("handoff: "+strconv.Quote(target)+" is not a valid Core terminal name; nothing was changed", 2)
	}

	// The caller: the session it resolves and the registered record must name
	// this terminal.
	caller := env.Get("HC_TERMINAL_ID")
	if caller == "" {
		platform.Die("handoff: not inside an hc terminal (HC_TERMINAL_ID is not set); nothing was changed", 2)
	}
	session, err := hcbackend.Session(env)
	if err != nil {
		if errors.Is(err, hcbackend.ErrNotInHcTerminal) {
			platform.Die("handoff: not inside an hc terminal (HC_TERMINAL_ID is not set); nothing was changed", 2)
		}
		platform.Die("handoff: the caller terminal's soho session could not be read: "+err.Error(), 4)
	}
	if !sessionmeta.ValidSessionID(session) {
		platform.Die("handoff: the session is not a safe state component; nothing was changed", 2)
	}
	root, err := doctor.StrictProjectRoot(env, cwd)
	if err != nil {
		platform.Die("handoff: the canonical project root could not be resolved: "+err.Error(), 4)
	}
	stateBase := core.StateRootPathForProject(cfg, env, root)
	stateDir := filepath.Join(stateBase, session)
	store := sessionmeta.Store{StateBase: stateBase, SessionID: session}
	record, present, err := store.Read()
	if err != nil {
		platform.Die("handoff: the orchestrator record is unreadable: "+err.Error(), 4)
	}
	if !present {
		platform.Die("handoff: no initialized orchestrator record for this session; run 'soho init' first", 4)
	}
	if record.Terminal != caller {
		platform.Die("handoff: this terminal ("+caller+") is not the orchestrator of the session; the record names "+record.Terminal+"; nothing was changed", 3)
	}

	// The target: live, not the caller, not a worker of the session, not the
	// orchestrator of another session, same project root.
	if target == caller {
		platform.Die("handoff: the target is the caller terminal; nothing was changed", 3)
	}
	info, err := hcbackend.Inspect(env, target)
	if err != nil {
		platform.Die("handoff: cannot read terminal "+target+": "+err.Error()+"; nothing was changed", 4)
	}
	if info.State != "live" {
		platform.Die(fmt.Sprintf("handoff: terminal %s is not live (state %s); nothing was changed", target, strconv.Quote(info.State)), 3)
	}
	svc := backend.New(env)
	roster, err := handoffRoster(stateBase, session)
	if err != nil {
		platform.Die("handoff: the session roster is unreadable: "+err.Error(), 4)
	}
	if inRoster, err := handoffRosterWorker(roster, target); err != nil {
		platform.Die("handoff: the session roster is unreadable: "+err.Error(), 4)
	} else if inRoster {
		platform.Die("handoff: terminal "+target+" holds a worker row of the session roster; nothing was changed", 3)
	}
	if info.Session != "" && info.Session != session {
		other, otherPresent, err := (sessionmeta.Store{StateBase: stateBase, SessionID: info.Session}).Read()
		if err != nil {
			platform.Die("handoff: the orchestrator record of the session "+info.Session+" that "+target+" resolves is unreadable: "+err.Error(), 4)
		}
		if otherPresent && other.Terminal == target {
			platform.Die("handoff: terminal "+target+" already orchestrates the session "+info.Session+"; nothing was changed", 3)
		}
	}
	detail := svc.Runtime.Get(context.Background(), transport.Target{ID: target}, transport.Call{})
	if detail.Err != nil || !detail.Valid || detail.Value.PaneID != target {
		cause := "the terminal detail is malformed"
		if detail.Err != nil {
			cause = detail.Err.Error()
		}
		platform.Die("handoff: cannot read terminal "+target+": "+cause+"; nothing was changed", 4)
	}
	if detail.Value.Cwd == "" {
		platform.Die("handoff: terminal "+target+" reports no cwd; nothing was changed", 3)
	}
	targetRoot, err := doctor.StrictProjectRoot(env, detail.Value.Cwd)
	if err != nil || targetRoot != root {
		platform.Die("handoff: terminal "+target+"'s project root does not match the session's; nothing was changed", 3)
	}
	// The record's identity comes from the target terminal: its name (the
	// address when it has none) and the kind its program hints name.
	kind := kinds.KindFromProgramHints(detail.Value.ProgramHints)
	if kind == "" {
		platform.Die("handoff: terminal "+target+" names no known kind; nothing was changed", 3)
	}
	name := detail.Value.Name
	if name == "" {
		name = target
	}

	// --plan: the checks above are the whole contract. From here it only
	// reads — the terminal listing, the recorded wakes, the state dir
	// pointers, the checklists and the resource listing — all through the
	// same helpers the real path uses, and prints the summary it would
	// write. No label call, no record rewrite, no summary write, no wake
	// close, no terminal start or kill.
	if plan {
		summary, _, err := buildHandoffSummary(svc, stateDir, session, caller, target, root, roster, record.Name, env)
		if err != nil {
			platform.Die("handoff: "+err.Error()+"; nothing was changed", 4)
		}
		data, err := json.MarshalIndent(summary, "", "  ")
		if err != nil {
			platform.Die("handoff: the summary could not be encoded: "+err.Error()+"; nothing was changed", 4)
		}
		summaryObj, err := jsonjs.Parse(data)
		if err != nil {
			platform.Die("handoff: the summary could not be encoded: "+err.Error()+"; nothing was changed", 4)
		}
		wakesToClose := make([]any, 0, len(summary.Wakes))
		for _, wake := range summary.Wakes {
			wakesToClose = append(wakesToClose, wake.Terminal)
		}
		out := jsonjs.O(
			"handoff", "planned",
			"session", session,
			"from", caller,
			"to", target,
			"summary_path", filepath.Join(stateDir, "handoff.json"),
			"wakes_to_close", wakesToClose,
			"rearm", handoffRearmCommands(summary.Wakes),
			"children", handoffChildrenJSON(summary.Children),
			"summary", summaryObj,
		)
		_, _ = fmt.Fprintln(platform.Stdout, jsonjs.Stringify(out))
		_, _ = fmt.Fprintln(platform.Stdout, "handoff plan: nothing was changed; run 'soho handoff "+target+"' to do it")
		return 0
	}

	// From here on every failure is a partial result (exit 6) that says what
	// already changed; the command never answers success without proof.

	// 1. Label the target with the session, then read the label back: only a
	// target that resolves the session keeps going.
	if err := hcbackend.Label(env, target, hcbackend.SessionLabel, session); err != nil {
		platform.Die("handoff: could not label "+target+" with "+hcbackend.SessionLabel+"="+session+": "+err.Error()+"; the orchestrator record was not rewritten", 6)
	}
	verified, err := hcbackend.Inspect(env, target)
	if err != nil {
		platform.Die("handoff: the label on "+target+" could not be read back: "+err.Error()+"; the orchestrator record was not rewritten", 6)
	}
	if verified.Session != session {
		platform.Die("handoff: the label on "+target+" does not read back as session "+session+"; the orchestrator record was not rewritten", 6)
	}
	// The target was live before the label; one that ended since must not
	// receive the orchestration.
	if verified.State != "live" {
		platform.Die("handoff: terminal "+target+" is "+verified.State+" after the label; the orchestrator record was not rewritten", 6)
	}

	// 2. Rewrite the record with the target's identity. The project root is
	// the session's (checked), so mergeRecord preserves the recorded start
	// the way init's registration does; the task carries over because a
	// replacement terminal takes the input task.
	if _, err := store.Register(sessionmeta.Record{
		Schema:      sessionmeta.Schema,
		ProjectRoot: root,
		SessionID:   session,
		Terminal:    target,
		Name:        name,
		Kind:        kind,
		StartedMS:   platform.Now().UTC().UnixMilli(),
		Task:        record.Task,
	}); err != nil {
		platform.Die("handoff: "+target+" is labeled with the session but the orchestrator record could not be rewritten: "+err.Error(), 6)
	}

	// 3. The summary snapshot: the live listing, the recorded wakes of the
	// caller (before any of them is closed), the pointers and the resource
	// registries, then the atomic write of <state>/handoff.json.
	summary, checklists, err := buildHandoffSummary(svc, stateDir, session, caller, target, root, roster, record.Name, env)
	if err != nil {
		platform.Die("handoff: the orchestration moved to "+target+" but "+err.Error()+"; the summary is missing", 6)
	}
	wakes := summary.Wakes
	data, err := json.MarshalIndent(summary, "", "  ")
	if err != nil {
		platform.Die("handoff: the orchestration moved to "+target+" but the summary could not be encoded: "+err.Error(), 6)
	}
	summaryPath := filepath.Join(stateDir, "handoff.json")
	if err := writeHandoffSummary(summaryPath, data); err != nil {
		platform.Die("handoff: the orchestration moved to "+target+" but the summary could not be written: "+err.Error(), 6)
	}

	// 4. Close the caller's recorded wakes through the transport. Wakes of
	// another parent and every other child stay untouched.
	closed, _, err := waitpkg.StopCallerWakes(svc, caller, stateDir)
	if err != nil {
		platform.Die("handoff: the orchestration moved to "+target+" and the summary is at "+summaryPath+", but the caller's wakes could not be closed: "+err.Error()+"; read the summary in "+target+" and rearm the wakes there", 6)
	}

	// 5. One machine-readable line, then the guidance line for the new
	// orchestrator's terminal.
	rearm := handoffRearmCommands(wakes)
	children := handoffChildrenJSON(summary.Children)
	closedWakes := make([]any, 0, len(closed))
	for _, address := range closed {
		closedWakes = append(closedWakes, address)
	}
	out := jsonjs.O(
		"handoff", "done",
		"session", session,
		"from", caller,
		"to", target,
		"summary_path", summaryPath,
		"wakes_closed", closedWakes,
		"rearm", rearm,
		"children", children,
	)
	_, _ = fmt.Fprintln(platform.Stdout, jsonjs.Stringify(out))
	openChecklistSuffix := ""
	if open := handoffOpenChecklistCount(checklists); open > 0 {
		openChecklistSuffix = fmt.Sprintf(" (%d open checklist items in the summary)", open)
	}
	if len(rearm) > 0 {
		commands := make([]string, 0, len(rearm))
		for _, command := range rearm {
			commands = append(commands, command.(string))
		}
		_, _ = fmt.Fprintf(platform.Stdout, "soho: next in %s: read %s and rearm each wake: %s%s\n", target, summaryPath, strings.Join(commands, " | "), openChecklistSuffix)
	} else {
		_, _ = fmt.Fprintf(platform.Stdout, "soho: next in %s: read %s%s\n", target, summaryPath, openChecklistSuffix)
	}
	return 0
}

// buildHandoffSummary reads everything the summary holds: the live listing,
// the recorded wakes of the caller (before any of them is closed), the
// pointers, the resource registries and the open checklist items. Both the
// real handoff and --plan build the summary here, so the preview cannot
// drift from what the real path writes.
func buildHandoffSummary(svc transport.Services, stateDir, session, caller, target, root string, roster []core.RosterRow, recordName string, env platform.Env) (handoffSummary, []handoffChecklist, error) {
	listing := svc.Runtime.List(context.Background(), transport.Scope{All: true}, transport.Call{})
	if listing.Err != nil || !listing.Valid {
		cause := "the terminal listing is invalid"
		if listing.Err != nil {
			cause = listing.Err.Error()
		}
		return handoffSummary{}, nil, fmt.Errorf("the terminal listing failed (%s)", cause)
	}
	wakes, err := handoffRecordedWakes(stateDir, listing.Value, caller)
	if err != nil {
		return handoffSummary{}, nil, fmt.Errorf("the recorded wakes could not be read: %w", err)
	}
	reports, tasks, err := handoffPointers(stateDir)
	if err != nil {
		return handoffSummary{}, nil, fmt.Errorf("the state dir could not be listed: %w", err)
	}
	// The open checklist items ride along in the same step: they are read
	// here, before the summary is written, and never fail the handoff.
	checklists := handoffChecklists(stateDir, roster, recordName, env)
	summary := handoffSummary{
		Session:     session,
		From:        caller,
		To:          target,
		Timestamp:   platform.Now().UTC().UnixMilli(),
		ProjectRoot: root,
		Workers:     handoffWorkers(roster, listing.Value),
		Reports:     reports,
		Tasks:       tasks,
		Checklists:  checklists,
		Wakes:       wakes,
		Children:    handoffChildren(svc, listing.Value, caller, target, roster, wakes),
		Resources:   handoffResourceListing(stateDir),
	}
	return summary, checklists, nil
}

// handoffRearmCommands is the JSON form of the rearm command of each wake
// whose record names its agents.
func handoffRearmCommands(wakes []handoffWake) []any {
	rearm := make([]any, 0, len(wakes))
	for _, wake := range wakes {
		if wake.Rearm != "" {
			rearm = append(rearm, wake.Rearm)
		}
	}
	return rearm
}

// handoffChildrenJSON is the JSON form of the summary's other live children.
func handoffChildrenJSON(children []handoffChild) []any {
	out := make([]any, 0, len(children))
	for _, child := range children {
		argv := make([]any, len(child.Argv))
		for i, arg := range child.Argv {
			argv[i] = arg
		}
		out = append(out, jsonjs.O("name", child.Name, "address", child.Address, "argv", argv))
	}
	return out
}

// handoffSummary is the <state>/handoff.json document: everything the new
// orchestrator needs to take over, derived from what the state dir and the
// listing already hold.
type handoffSummary struct {
	Session     string             `json:"session"`
	From        string             `json:"from"`
	To          string             `json:"to"`
	Timestamp   int64              `json:"timestamp"`
	ProjectRoot string             `json:"project_root"`
	Workers     []handoffWorker    `json:"workers"`
	Reports     []string           `json:"reports"`
	Tasks       []string           `json:"tasks"`
	Checklists  []handoffChecklist `json:"checklists"`
	Wakes       []handoffWake      `json:"wakes"`
	Children    []handoffChild     `json:"children"`
	Resources   handoffResources   `json:"resources"`
}

type handoffWorker struct {
	Name     string `json:"name"`
	Role     string `json:"role"`
	Terminal string `json:"terminal"`
	State    string `json:"state"`
}

type handoffWake struct {
	Terminal string   `json:"terminal"`
	Agents   []string `json:"agents"`
	Rearm    string   `json:"rearm"`
}

type handoffChild struct {
	Name    string   `json:"name"`
	Address string   `json:"address"`
	Argv    []string `json:"argv"`
}

type handoffResources struct {
	Copies    []handoffCopy `json:"copies"`
	Procs     []handoffProc `json:"procs"`
	CopiesErr string        `json:"copies_error,omitempty"`
	ProcsErr  string        `json:"procs_error,omitempty"`
}

type handoffCopy struct {
	Path  string `json:"path"`
	Owner string `json:"owner"`
}

type handoffProc struct {
	Pid   int    `json:"pid"`
	Name  string `json:"name"`
	Owner string `json:"owner"`
}

// handoffRoster reads the session's roster rows through the confined source
// (the rosterWorker pattern): a missing session dir or roster is an empty
// source, an unsafe or corrupt roster is an error.
func handoffRoster(stateBase, session string) ([]core.RosterRow, error) {
	source, err := core.OpenSessionSource(stateBase, session, "")
	if err != nil {
		return nil, err
	}
	defer func() { _ = source.Close() }()
	return source.Roster().Rows, nil
}

// handoffRosterWorker reports whether a roster row names the terminal in its
// pane column — the actual row membership the doctor's rosterWorker uses,
// never a name prefix — and refuses a malformed row the way it does.
func handoffRosterWorker(rows []core.RosterRow, terminal string) (bool, error) {
	if terminal == "" {
		return false, nil
	}
	for _, row := range rows {
		if len(row.Fields) > 1 && row.Fields[1] == terminal {
			return true, nil
		}
		if !row.Valid {
			return false, errors.New("the session roster has a malformed row; caller membership cannot be resolved")
		}
	}
	return false, nil
}

// handoffWorkers projects the roster rows onto the summary: name, role, the
// terminal address and the live state the listing reports for it ("gone"
// when the listing does not carry the terminal).
func handoffWorkers(rows []core.RosterRow, listing []transport.Terminal) []handoffWorker {
	byAddress := make(map[string]transport.Terminal, len(listing))
	for _, term := range listing {
		byAddress[term.Target.ID] = term
	}
	workers := []handoffWorker{}
	for _, row := range rows {
		if len(row.Fields) < 2 {
			continue
		}
		worker := handoffWorker{Name: row.Fields[0], Terminal: row.Fields[1], State: "gone"}
		if len(row.Fields) > 3 {
			worker.Role = row.Fields[3]
		}
		if term, ok := byAddress[worker.Terminal]; ok {
			worker.State = term.State
		}
		workers = append(workers, worker)
	}
	return workers
}

// handoffRecordedWakes lists the wakes recorded in the state dir that the
// listing reports live and parented by the caller, with the agents each
// record names and the rearm command for them, in record order. It changes
// nothing; waitpkg.StopCallerWakes is the closing step with the same
// matching rule.
func handoffRecordedWakes(stateDir string, listing []transport.Terminal, caller string) ([]handoffWake, error) {
	dir := filepath.Join(stateDir, "wakes")
	entries, err := os.ReadDir(dir)
	if err != nil {
		if os.IsNotExist(err) {
			return nil, nil
		}
		return nil, err
	}
	live := make(map[string]bool)
	children := make(map[string]bool)
	for _, term := range listing {
		if term.NativeState != "live" {
			continue
		}
		live[term.Target.ID] = true
		if term.ParentKnown && term.Parent == caller {
			children[term.Target.ID] = true
		}
	}
	wakes := []handoffWake{}
	for _, entry := range entries {
		name := entry.Name()
		if !handoffValidWakeAddress(name) {
			return nil, fmt.Errorf("invalid wake record %q", name)
		}
		if !live[name] || !children[name] {
			continue
		}
		info, err := os.Lstat(filepath.Join(dir, name))
		if err != nil {
			return nil, err
		}
		if !info.Mode().IsRegular() {
			return nil, fmt.Errorf("invalid wake record %q", name)
		}
		agents := handoffWakeAgents(filepath.Join(dir, name))
		wake := handoffWake{Terminal: name, Agents: agents}
		if len(agents) > 0 {
			// --add keeps every rearm: a plain --wake replaces the caller's
			// earlier wake, so a second rearm line would drop the first one's
			// agents (two wakes of one caller come from an --add arming).
			wake.Rearm = "soho wait " + strings.Join(agents, " ") + " --wake --add"
		}
		wakes = append(wakes, wake)
	}
	return wakes, nil
}

// handoffWakeAgents reads the agents named in one wake record, one per line.
// An unreadable record contributes no agents, the way the wake replacement
// is lenient about a membership it cannot read.
func handoffWakeAgents(path string) []string {
	data, err := os.ReadFile(path)
	if err != nil {
		return nil
	}
	agents := []string{}
	for _, agent := range strings.Split(strings.TrimSuffix(string(data), "\n"), "\n") {
		if agent != "" {
			agents = append(agents, agent)
		}
	}
	return agents
}

func handoffValidWakeAddress(terminal string) bool {
	return terminal != "" && terminal != "." && terminal != ".." && !strings.ContainsAny(terminal, "/\\\x00\r\n")
}

// handoffChildren lists the live children of the caller that are not workers
// of the session, not recorded wakes (the closing step owns those) and not
// the target: their name, address and argv for manual recreation. The argv
// comes from one read of each child's own record; nil stays nil when the
// record does not carry it.
func handoffChildren(svc transport.Services, listing []transport.Terminal, caller, target string, roster []core.RosterRow, wakes []handoffWake) []handoffChild {
	closed := make(map[string]bool, len(wakes))
	for _, wake := range wakes {
		closed[wake.Terminal] = true
	}
	children := []handoffChild{}
	for _, term := range listing {
		address := term.Target.ID
		if address == target || closed[address] || !term.ParentKnown || term.Parent != caller || term.NativeState != "live" {
			continue
		}
		if inRoster, err := handoffRosterWorker(roster, address); err == nil && inRoster {
			continue
		}
		child := handoffChild{Name: term.Name, Address: address}
		if child.Name == "" {
			child.Name = address
		}
		if detail := svc.Runtime.Get(context.Background(), transport.Target{ID: address}, transport.Call{}); detail.Err == nil && detail.Valid && detail.Value.PaneID == address {
			child.Argv = detail.Value.NativeArgv
		}
		children = append(children, child)
	}
	return children
}

// handoffPointers lists the state dir's present pointers: the last-report-*
// report pointers and the task-* task pointers, each sorted by name.
func handoffPointers(stateDir string) (reports, tasks []string, err error) {
	entries, err := os.ReadDir(stateDir)
	if err != nil {
		return nil, nil, err
	}
	reports = []string{}
	tasks = []string{}
	for _, entry := range entries {
		name := entry.Name()
		switch {
		case strings.HasPrefix(name, "last-report-"):
			reports = append(reports, name)
		case strings.HasPrefix(name, "task-"):
			tasks = append(tasks, name)
		}
	}
	sort.Strings(reports)
	sort.Strings(tasks)
	return reports, tasks, nil
}

// handoffResourceListing lists the state dir's copy and process registries
// as they are; a registry that cannot be read is named by its error, never
// dropped silently.
func handoffResourceListing(stateDir string) handoffResources {
	resources := handoffResources{Copies: []handoffCopy{}, Procs: []handoffProc{}}
	if rows, err := core.ReadCopies(stateDir); err != nil {
		resources.CopiesErr = err.Error()
	} else {
		for _, row := range rows {
			resources.Copies = append(resources.Copies, handoffCopy{Path: row.Path, Owner: row.Owner})
		}
	}
	if rows, err := core.ReadProcs(stateDir); err != nil {
		resources.ProcsErr = err.Error()
	} else {
		for _, row := range rows {
			resources.Procs = append(resources.Procs, handoffProc{Pid: row.Pid, Name: row.Name, Owner: row.Owner})
		}
	}
	return resources
}

// writeHandoffSummary publishes the summary atomically the way core.WriteBind
// does: a 0600 temporary file in the session state dir, renamed over the
// final name; a link or a non-regular entry at the final name is refused and
// never followed. A repeated handoff overwrites the previous summary.
func writeHandoffSummary(final string, data []byte) error {
	dir := filepath.Dir(final)
	info, err := os.Lstat(dir)
	if err != nil {
		return err
	}
	if !info.IsDir() {
		return fmt.Errorf("%s is not a directory; refusing to write through it", dir)
	}
	if info, err := os.Lstat(final); err == nil {
		if !info.Mode().IsRegular() {
			return fmt.Errorf("%s is not a regular file (a link or a directory); refusing to follow it", final)
		}
	} else if !os.IsNotExist(err) {
		return err
	}
	nonce := make([]byte, 4)
	if _, err := rand.Read(nonce); err != nil {
		return err
	}
	tmp := filepath.Join(dir, fmt.Sprintf(".handoff-%d-%s.tmp", os.Getpid(), hex.EncodeToString(nonce)))
	file, err := os.OpenFile(tmp, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600)
	if err != nil {
		return err
	}
	if _, err := file.Write(append(data, '\n')); err != nil {
		_ = file.Close()
		_ = os.Remove(tmp)
		return err
	}
	if err := file.Chmod(0o600); err != nil {
		_ = file.Close()
		_ = os.Remove(tmp)
		return err
	}
	if err := file.Close(); err != nil {
		_ = os.Remove(tmp)
		return err
	}
	if err := os.Rename(tmp, final); err != nil {
		_ = os.Remove(tmp)
		return err
	}
	return nil
}
