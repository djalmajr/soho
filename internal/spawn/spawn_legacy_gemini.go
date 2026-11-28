package spawn

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"time"

	"github.com/djalmajr/soho/internal/core"
	"github.com/djalmajr/soho/internal/platform"
	"github.com/djalmajr/soho/internal/transport"
	"github.com/djalmajr/soho/internal/workerexit"
)

// prepareLegacyGeminiLauncher binds a short private root and the real native
// Gemini executable before a new legacy pane is allocated. The wrapper is
// installed only in that pane's environment; neither the user's profile nor
// any other kind or transport is touched.
func prepareLegacyGeminiLauncher(o *spawnOptions, env, paneEnv platform.Env, svc transport.Services) {
	if o.kind != "gemini" || env.Get("SOHO_TRANSPORT") == "hc" || o.pane != "" || o.legacyGemini != nil {
		return
	}
	program, ok := platform.FindExecutable("gemini", env, platform.Current())
	if !ok || !filepath.IsAbs(program) {
		core.DieFriction("spawn: cannot resolve an absolute legacy gemini executable", 4, "", "spawn")
	}
	executable, err := platform.WorkerExecutable()
	if err != nil || !filepath.IsAbs(executable) {
		core.DieFriction("spawn: cannot resolve the private soho executable", 4, "", "spawn")
	}
	workspace := svc.Runtime.Caller().WorkspaceID
	launch, err := workerexit.PrepareLegacyLaunch(o.registryDir, workspace, executable, program)
	if err != nil {
		core.DieFriction("spawn: could not prepare the legacy gemini launcher", 4, "", "spawn")
	}
	paneEnv[workerexit.LegacyGeminiLauncherEnv] = launch.Root
	paneEnv["PATH"] = launch.Root + string(os.PathListSeparator) + paneEnv.Get("PATH")
	o.legacyGemini = launch
}

// bindLegacyGeminiLaunch refuses a ready pane unless it carries the exact
// receipt, the verified foreground supervisor and the expected executable.
// An idle observation without that evidence is never managed registration.
func bindLegacyGeminiLaunch(o *spawnOptions, svc transport.Services, env platform.Env, blocked bool) {
	if o.legacyGemini == nil || blocked {
		return
	}
	launch := o.legacyGemini
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	receipt, err := workerexit.ReadLegacyReceipt(ctx, launch.Root)
	if err != nil || !workerexit.ValidLegacyIdentity(receipt.Identity) || receipt.Identity.Terminal != o.pane {
		core.DieFriction("spawn: the legacy gemini pane did not publish the exact managed receipt", 4, "", "spawn")
	}
	qualified := *launch
	qualified.Identity = receipt.Identity
	if !workerexit.LegacyGroupLeaderLive(ctx, receipt.Identity.SupervisorPID) {
		core.DieFriction("spawn: the legacy gemini supervisor is not the live foreground group leader", 4, "", "spawn")
	}
	legacy, ok := svc.Runtime.(transport.LegacyTransport)
	if !ok {
		core.DieFriction("spawn: this transport cannot verify a legacy gemini process", 4, "", "spawn")
	}
	reply := legacy.ProcessInfo(ctx, transport.Target{ID: o.pane}, transport.Call{})
	if reply.Err != nil || !reply.Valid {
		core.DieFriction("spawn: could not read the legacy gemini foreground process", 4, "", "spawn")
	}
	info, parseErr := workerexit.ParseLegacyProcessInfo(reply.Value, o.pane)
	if parseErr != nil || !info.HasPID(receipt.Identity.ChildPID) || info.ForegroundProcessGroupID != receipt.Identity.SupervisorPID {
		core.DieFriction("spawn: the legacy gemini pane does not carry the receipted child in the verified group", 4, "", "spawn")
	}
	shellStart, _, shellLive := platform.ProcStartIdentity(info.ShellPID, env)
	if shellStart == "" || shellLive != platform.ProcRunning {
		core.DieFriction("spawn: the legacy gemini opening shell has no stable start identity", 4, "", "spawn")
	}
	// The launch-owned child proof was written by the exact supervisor before
	// the receipt. Bind the direct child by parent, group and start identity;
	// an interpreter exec over the prepared script is legitimate.
	proof, proofErr := workerexit.ReadLegacyChildIdentity(launch.Root)
	if proofErr != nil || proof.ChildPID != receipt.Identity.ChildPID || proof.ProgramID != launch.ProgramID {
		core.DieFriction("spawn: the legacy gemini child plan proof is unavailable", 4, "", "spawn")
	}
	if !workerexit.LegacyChildProgramQualified(receipt.Identity.ChildPID, receipt.Identity.SupervisorPID,
		launch.Program, launch.ProgramID, proof.Start, env) {
		core.DieFriction("spawn: the receipted legacy gemini child is not the selected native program", 4, "", "spawn")
	}
	if exe, err := platform.ProcExecutable(receipt.Identity.SupervisorPID); err == nil {
		running, runErr := platform.WorkerExecutable()
		actual, actualErr := os.Stat(exe)
		expected, expectedErr := os.Stat(running)
		if runErr == nil && actualErr == nil && expectedErr == nil && !os.SameFile(expected, actual) {
			core.DieFriction("spawn: the legacy gemini supervisor is not the private soho executable", 4, "", "spawn")
		}
	}
	qualified.PGID = receipt.Identity.SupervisorPID
	qualified.ShellPID = info.ShellPID
	qualified.ShellStart = shellStart
	workerexit.CaptureLegacyAssetIDs(&qualified)
	if err := workerexit.RecordLegacyLaunch(o.registryDir, o.pane, &qualified); err != nil {
		core.DieFriction("spawn: could not index the managed legacy gemini launch", 4, "", "spawn")
	}
	launch.Identity = qualified.Identity
	launch.PGID = qualified.PGID
	launch.ShellPID = qualified.ShellPID
	launch.ShellStart = qualified.ShellStart
}

func processInfoHasPID(raw json.RawMessage, pid int) bool {
	var info struct {
		Result struct {
			ProcessInfo struct {
				ForegroundProcesses []struct {
					PID int `json:"pid"`
				} `json:"foreground_processes"`
			} `json:"process_info"`
		} `json:"result"`
	}
	if json.Unmarshal(raw, &info) != nil {
		return false
	}
	for _, proc := range info.Result.ProcessInfo.ForegroundProcesses {
		if proc.PID == pid {
			return true
		}
	}
	return false
}

// discardLegacyGeminiLaunch removes only a prepared root that never bound a
// managed pane. A bound launch keeps its evidence for release.
func discardLegacyGeminiLaunch(o *spawnOptions) {
	if o != nil && o.legacyGemini != nil && o.legacyGemini.Identity.Terminal == "" {
		_ = os.RemoveAll(o.legacyGemini.Root)
		o.legacyGemini = nil
	}
}
