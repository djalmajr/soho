package cli

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/djalmajr/soho/internal/backend"
	"github.com/djalmajr/soho/internal/collaboration"
	"github.com/djalmajr/soho/internal/core"
	"github.com/djalmajr/soho/internal/hc"
	"github.com/djalmajr/soho/internal/platform"
	"github.com/djalmajr/soho/internal/sessionmeta"
	"github.com/djalmajr/soho/internal/transport"
	waitpkg "github.com/djalmajr/soho/internal/wait"
)

// hookStopCheckTimeout bounds the read-only part of the Stop check. The
// hook never keeps a turn open waiting for Core or for a state file.
const hookStopCheckTimeout = 3 * time.Second
const hookStopDrainGrace = 200 * time.Millisecond

type hookStopAgent struct {
	name   string
	report string
}

type hookStopResult struct {
	agents []hookStopAgent
	// noForm names the unwatched agents whose report file has text, was
	// not read and lacks the final form of its recorded role (SOH-1017):
	// they get their own sentence naming `soho wait` instead of the
	// no-live-wake sentence.
	noForm   []string
	stateDir string
	key      string
	seen     bool
	failed   bool
	nowrite  bool
}

// cmdHookStop is the Claude Code Stop safety net. It only reads the roster,
// reports and wake records; the single key write happens after the bounded
// check succeeds. Every failure is advisory and returns exit 0 without output.
func cmdHookStop(env platform.Env, cwd string) (code int) {
	code = 0
	defer func() {
		if recover() != nil {
			code = 0
		}
	}()
	// Nothing below acts without a Core terminal, a legacy caller included, so
	// return before the unbounded stdin read.
	if env.Get("HC_TERMINAL_ID") == "" {
		return 0
	}
	nowrite := core.Nowrite(env)
	readOnlyEnv := env.Clone()
	readOnlyEnv["SOHO_NOWRITE"] = "1"
	input, tooLarge, ok := readHookInput()
	if !ok || tooLarge {
		return 0
	}
	var in struct {
		StopHookActive bool `json:"stop_hook_active"`
	}
	if err := json.Unmarshal(input, &in); err != nil || in.StopHookActive {
		return 0
	}
	checkCtx, cancelCheck := context.WithCancel(context.Background())
	defer cancelCheck()
	resultCh := make(chan hookStopResult, 1)
	go func() {
		result := hookStopResult{}
		defer func() {
			if recover() != nil {
				result.failed = true
			}
			resultCh <- result
		}()
		// Run deliberately does not prepare the transport for this hook. Resolve
		// it (and the session layer when needed) under checkCtx, before any
		// backend is constructed.
		resolvedEnv := hookStopResolveEnv(checkCtx, readOnlyEnv, cwd)
		if resolvedEnv.Get("SOHO_TRANSPORT") != "hc" || resolvedEnv.Get("HC_TERMINAL_ID") == "" {
			return
		}
		readEnv := resolvedEnv.Clone()
		readEnv["SOHO_NOWRITE"] = "1"
		result.nowrite = nowrite
		if hookCallerInRosterContext(checkCtx, readEnv, cwd) {
			return
		}
		caller := hookCallerWithContext(checkCtx, readEnv)
		if !caller.Inside || caller.PaneID == "" || caller.WorkspaceID == "" {
			return
		}
		ctx := loadHookConfig(readEnv, cwd, caller.WorkspaceID)
		mode := core.Cfg(&ctx, "stop_hook", "on", readEnv)
		if mode != "on" && mode != "off" {
			result.failed = true
			return
		}
		if mode == "off" {
			return
		}
		stateDir := filepath.Join(core.StateRootPath(&ctx, readEnv, cwd), caller.WorkspaceID)
		info, err := os.Stat(stateDir)
		if err != nil || !info.IsDir() {
			return
		}
		if hookCallerReleased(stateDir, caller) {
			return
		}
		rows := core.RosterRows(stateDir)
		if len(rows) == 0 {
			return
		}
		seenNames := make(map[string]bool)
		var ordered []hookStopAgent
		for _, row := range rows {
			fields := strings.Split(row, "\t")
			if len(fields) == 0 || fields[0] == "" || seenNames[fields[0]] {
				continue
			}
			name := fields[0]
			seenNames[name] = true
			if core.RosterLine(stateDir, name) == "" {
				continue
			}
			pointer := core.LastReport(stateDir, name)
			if pointer == "" {
				continue
			}
			if _, complete := waitpkg.AlreadyCompleteReport(stateDir, name, &ctx, func() platform.Env { return readEnv }, func(pane string) bool {
				return stopHookActiveCollaboration(checkCtx, stateDir, pane, caller.WorkspaceID, readEnv)
			}); complete {
				continue
			}
			report := core.FollowReportPointer(stateDir, name, pointer)
			if report == "" {
				report = pointer
			}
			// The report a settle would read: the protected mirror when
			// a scratch report is gone, and the renamed form, so the
			// final-form check below reads the same file a wait reads.
			// No transport call: the session comes from the state directory.
			if current := waitpkg.PresentReport(stateDir, name, func() platform.Env { return readEnv }); current != "" {
				report = current
			}
			ordered = append(ordered, hookStopAgent{name: name, report: report})
		}
		if len(ordered) == 0 {
			return
		}
		covered, err := waitpkg.LiveWakeAgentsContext(checkCtx, backend.New(readEnv), caller.PaneID, stateDir)
		if err != nil {
			result.failed = true
			return
		}
		var unwatched []hookStopAgent
		for _, agent := range ordered {
			if !covered[agent.name] {
				unwatched = append(unwatched, agent)
			}
		}
		if len(unwatched) == 0 {
			return
		}
		// AlreadyCompleteReport above already silenced every report a
		// settle read, so only unread reports reach here. One with text
		// that lacks its role's final form gets its own sentence; the
		// rest keep the no-live-wake sentence. No transport call.
		for _, agent := range unwatched {
			if waitpkg.ReportWithoutFinalForm(stateDir, agent.name, agent.report) {
				result.noForm = append(result.noForm, agent.name)
			}
		}
		result.stateDir = stateDir
		result.agents = unwatched
		sorted := append([]hookStopAgent(nil), unwatched...)
		sort.Slice(sorted, func(i, j int) bool {
			if sorted[i].name == sorted[j].name {
				return sorted[i].report < sorted[j].report
			}
			return sorted[i].name < sorted[j].name
		})
		hash := sha256.New()
		for _, agent := range sorted {
			_, _ = hash.Write([]byte(agent.name))
			_, _ = hash.Write([]byte{0})
			_, _ = hash.Write([]byte(agent.report))
			_, _ = hash.Write([]byte{0})
		}
		result.key = hex.EncodeToString(hash.Sum(nil))
		raw, readErr := platform.ReadRegularTextFile(filepath.Join(stateDir, "hook-stop-seen"))
		if readErr == nil && strings.TrimSpace(raw) == result.key {
			result.seen = true
		} else if readErr != nil && !os.IsNotExist(readErr) {
			result.failed = true
		}
	}()
	timer := time.NewTimer(hookStopCheckTimeout)
	defer timer.Stop()
	select {
	case result := <-resultCh:
		if result.failed || len(result.agents) == 0 || result.seen {
			return 0
		}
		if !result.nowrite {
			if err := platform.AtomicWrite(filepath.Join(result.stateDir, "hook-stop-seen"), result.key+"\n"); err != nil {
				return 0
			}
		}
		noFormSet := make(map[string]bool, len(result.noForm))
		for _, name := range result.noForm {
			noFormSet[name] = true
		}
		var names []string
		for _, agent := range result.agents {
			if !noFormSet[agent.name] {
				names = append(names, agent.name)
			}
		}
		var reason string
		if len(names) > 0 {
			verb := "are"
			if len(names) == 1 {
				verb = "is"
			}
			reason = fmt.Sprintf("soho: %s %s working with no live wake; arm one before ending the turn: soho wait %s --wake --any", strings.Join(names, ", "), verb, strings.Join(names, " "))
		}
		if len(result.noForm) > 0 {
			sentence := fmt.Sprintf("soho: %s left a report without the final form of the role; read it with: soho wait %s", strings.Join(result.noForm, ", "), strings.Join(result.noForm, " "))
			if reason != "" {
				reason += " " + sentence
			} else {
				reason = sentence
			}
		}
		block := struct {
			Decision string `json:"decision"`
			Reason   string `json:"reason"`
		}{Decision: "block", Reason: reason}
		var line bytes.Buffer
		encoder := json.NewEncoder(&line)
		encoder.SetEscapeHTML(false)
		if err := encoder.Encode(block); err != nil {
			return 0
		}
		_, _ = platform.Stdout.Write(line.Bytes())
	case <-timer.C:
		cancelCheck()
		drain := time.NewTimer(hookStopDrainGrace)
		defer drain.Stop()
		select {
		case <-resultCh:
		case <-drain.C:
		}
		return 0
	}
	return 0
}

func hookStopCwd() string {
	cwd, _ := os.Getwd()
	return cwd
}

// hookStopResolveTransport resolves the transport that Run would have prepared
// for the other commands. It never uses SessionConfPath: that helper resolves
// the caller with a background context. The session file is read directly after
// a context-aware caller lookup instead.
func hookStopResolveTransport(ctx context.Context, env platform.Env, cwd string) platform.Env {
	resolved := env.Clone()
	if resolved.Get("HC_TERMINAL_ID") == "" || resolved.Get("SOHO_TRANSPORT") != "" {
		return resolved
	}
	base := core.LoadConfigThrough(resolved, cwd, "project")
	mode := core.TransportMode(&base, resolved)
	workspace := ""
	var legacyCaller transport.Caller
	if mode == "herdr" {
		legacyCaller = backend.New(resolved).Runtime.Caller()
	}
	if mode == "herdr" && legacyCaller.Inside {
		// A legacy caller is pure; do not turn a legacy Stop hook into a Core
		// lookup just to discover its session file.
		workspace = legacyCaller.WorkspaceID
	} else {
		hcEnv := resolved.Clone()
		hcEnv["SOHO_TRANSPORT"] = "hc"
		workspace = hookCallerWithContext(ctx, hcEnv).WorkspaceID
	}
	if workspace != "" {
		cfg := loadHookConfig(resolved, cwd, workspace)
		resolved["SOHO_TRANSPORT"] = core.TransportMode(&cfg, resolved)
		return resolved
	}
	resolved["SOHO_TRANSPORT"] = mode
	return resolved
}

func hookStopResolveEnv(ctx context.Context, env platform.Env, cwd string) platform.Env {
	return hookStopBackgroundEnv(ctx, hookStopResolveTransport(ctx, env, cwd), cwd)
}

// hookStopBackgroundEnv applies the same soft background-job identity binding
// as Run, but reads the binding through ctx so a slow Core cannot outlive the
// Stop hook's bound.
func hookStopBackgroundEnv(ctx context.Context, env platform.Env, cwd string) platform.Env {
	if !core.BackgroundJob(env) || env.Get("HC_TERMINAL_ID") == "" {
		return env
	}
	caller := hookCallerWithContext(ctx, env)
	cfg := loadHookConfig(env, cwd, caller.WorkspaceID)
	if core.TransportMode(&cfg, env) != "hc" || core.CallerCheckMode(&cfg, env) == "off" {
		return env
	}
	root := core.StateRootPath(&cfg, env, cwd)
	if terminal, ok := hookStopBoundTerminal(ctx, root, env); ok {
		bound := env.Clone()
		bound["HC_TERMINAL_ID"] = terminal
		return bound
	}
	return env
}

func hookStopBoundTerminal(ctx context.Context, root string, env platform.Env) (string, bool) {
	session := env.Get("CLAUDE_CODE_SESSION_ID")
	if !core.ValidBindSession(session) {
		return "", false
	}
	record, found, err := core.ReadBind(root, session)
	if err != nil || !found {
		return "", false
	}
	state, created, err := hookStopInspect(ctx, env, record.Terminal)
	if err != nil || state != "live" || created != record.TerminalCreatedMS {
		return "", false
	}
	return record.Terminal, true
}

func hookStopInspect(ctx context.Context, env platform.Env, address string) (string, int64, error) {
	if !transport.ValidTerminalName(address) {
		return "", 0, fmt.Errorf("not a valid Core terminal name")
	}
	out, err := hc.New(env).Run(ctx, "get", address)
	if err != nil {
		return "", 0, err
	}
	var record struct {
		Address string          `json:"address"`
		State   string          `json:"state"`
		Created json.RawMessage `json:"created_ms"`
	}
	if err := json.Unmarshal([]byte(out), &record); err != nil {
		return "", 0, err
	}
	if record.Address != address {
		return "", 0, fmt.Errorf("hc get returned another terminal")
	}
	var created int64
	if record.Created != nil {
		value, parseErr := strconv.ParseInt(strings.TrimSpace(string(record.Created)), 10, 64)
		if parseErr == nil && value > 0 {
			created = value
		}
	}
	return record.State, created, nil
}

// hookContextCaller is the optional context-aware caller surface implemented
// by the Core backend. Other transports keep their pure Caller method.
type hookContextCaller interface {
	CallerContext(context.Context) transport.Caller
}

func hookCallerWithContext(ctx context.Context, env platform.Env) transport.Caller {
	svc := backend.New(env)
	if caller, ok := svc.Runtime.(hookContextCaller); ok {
		return caller.CallerContext(ctx)
	}
	return svc.Runtime.Caller()
}

// loadHookConfig loads the base layers without asking SessionConfPath to
// resolve a caller. The session file is then read directly for the workspace
// already resolved through ctx, preserving session overrides without a second
// background Core lookup.
func loadHookConfig(env platform.Env, cwd, workspace string) core.Config {
	ctx := core.LoadConfigThrough(env, cwd, "project")
	if workspace == "" {
		return ctx
	}
	sessionFile := filepath.Join(core.StateRootPath(&ctx, env, cwd), workspace, "session.conf")
	pairs, err := core.ReadConfigFilePairs(sessionFile)
	if err != nil {
		return ctx
	}
	for _, pair := range pairs {
		if _, exists := ctx.Entries[pair.Key]; !exists {
			ctx.Order = append(ctx.Order, pair.Key)
		}
		ctx.Entries[pair.Key] = core.ConfigEntry{Value: pair.Value, Source: "session", Original: pair.Original}
	}
	return ctx
}

func hookCallerInRosterContext(ctx context.Context, env platform.Env, cwd string) bool {
	caller := hookCallerWithContext(ctx, env)
	pane, workspace := caller.PaneID, caller.WorkspaceID
	if pane == "" || workspace == "" {
		return false
	}
	readEnv := env.Clone()
	readEnv["SOHO_NOWRITE"] = "1"
	config := loadHookConfig(readEnv, cwd, workspace)
	dir := filepath.Join(core.StateRootPath(&config, readEnv, cwd), workspace)
	for _, line := range core.RosterRows(dir) {
		f := strings.Split(line, "\t")
		if len(f) > 3 && f[0] != "" && f[1] == pane {
			return true
		}
	}
	return false
}

// hookCallerReleased reports whether the caller is a worker that release left
// open without --close: its terminal has a released-panes row and is not the
// one in the session's orchestrator record. An unreadable registry or record
// answers false, so the check goes on as for an orchestrator.
func hookCallerReleased(stateDir string, caller transport.Caller) bool {
	if !core.ReleasedPaneInDir(stateDir, caller.PaneID) {
		return false
	}
	record, found, err := (sessionmeta.Store{StateBase: filepath.Dir(stateDir), SessionID: caller.WorkspaceID}).Read()
	return err == nil && (!found || record.Terminal != caller.PaneID)
}

func stopHookActiveCollaboration(ctx context.Context, sd, pane, workspace string, env platform.Env) bool {
	store := collaboration.Store{StateDir: sd}
	assignment, err := store.ActiveFor(pane)
	if err != nil {
		return true
	}
	if assignment == nil {
		return false
	}
	_ = collaboration.CheckParticipantsForWorkspace(*assignment, sd, workspace, env, ctx)
	return true
}
