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
	"github.com/djalmajr/soho/internal/core"
	"github.com/djalmajr/soho/internal/platform"
	waitpkg "github.com/djalmajr/soho/internal/wait"
)

// hookStopCheckTimeout bounds the read-only part of the Stop check. The
// hook never keeps a turn open waiting for Core or for a state file.
const hookStopCheckTimeout = 3 * time.Second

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
		if hookCallerInRoster(readEnv, cwd) {
			return
		}
		ctx := core.LoadConfig(readEnv, cwd)
		mode := core.Cfg(&ctx, "stop_hook", "on", readEnv)
		if mode != "on" && mode != "off" {
			result.failed = true
			return
		}
		if mode == "off" {
			return
		}
		caller := backend.New(readEnv).Runtime.Caller()
		if !caller.Inside || caller.PaneID == "" || caller.WorkspaceID == "" {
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
			if _, complete := waitpkg.AlreadyCompleteReport(stateDir, name, &ctx, func() platform.Env { return readEnv }); complete {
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
		<-resultCh
		return 0
	}
	return 0
}
