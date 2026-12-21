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
	"strings"
	"time"

	"github.com/djalmajr/soho/internal/backend"
	"github.com/djalmajr/soho/internal/collaboration"
	"github.com/djalmajr/soho/internal/core"
	"github.com/djalmajr/soho/internal/platform"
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
	agents   []hookStopAgent
	stateDir string
	key      string
	seen     bool
	failed   bool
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
	if env.Get("SOHO_TRANSPORT") != "hc" || env.Get("HC_TERMINAL_ID") == "" {
		return 0
	}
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
	readEnv := env.Clone()
	readEnv["SOHO_NOWRITE"] = "1"
	nowrite := core.Nowrite(env)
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
		if !nowrite {
			if err := platform.AtomicWrite(filepath.Join(result.stateDir, "hook-stop-seen"), result.key+"\n"); err != nil {
				return 0
			}
		}
		names := make([]string, len(result.agents))
		for i, agent := range result.agents {
			names[i] = agent.name
		}
		verb := "are"
		if len(names) == 1 {
			verb = "is"
		}
		reason := fmt.Sprintf("soho: %s %s working with no live wake; arm one before ending the turn: soho wait %s --wake --any", strings.Join(names, ", "), verb, strings.Join(names, " "))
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
