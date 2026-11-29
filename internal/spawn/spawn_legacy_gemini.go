package spawn

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"strings"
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
// Once a pane has been created the launch root is never discarded on refusal:
// an unknown or replaced target is preserved for operator recovery.
func bindLegacyGeminiLaunch(o *spawnOptions, svc transport.Services, env platform.Env, blocked bool) {
	if o.legacyGemini == nil {
		return
	}
	launch := o.legacyGemini
	fail := func(msg string) bool {
		warnLegacyRootKept(o, launch, msg)
		if blocked {
			return true
		}
		core.DieFriction(msg, 4, "", "spawn")
		return false
	}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	receipt, err := workerexit.ReadLegacyReceipt(ctx, launch.Root)
	if err != nil || !workerexit.ValidLegacyIdentity(receipt.Identity) || receipt.Identity.Terminal != o.pane {
		if fail("spawn: the legacy gemini pane did not publish the exact managed receipt") {
			return
		}
	}
	qualified := *launch
	qualified.Identity = receipt.Identity
	if !workerexit.LegacyGroupLeaderLive(ctx, receipt.Identity.SupervisorPID) {
		if fail("spawn: the legacy gemini supervisor is not the live foreground group leader") {
			return
		}
	}
	legacy, ok := svc.Runtime.(transport.LegacyTransport)
	if !ok {
		if fail("spawn: this transport cannot verify a legacy gemini process") {
			return
		}
	}
	reply := legacy.ProcessInfo(ctx, transport.Target{ID: o.pane}, transport.Call{})
	if reply.Err != nil || !reply.Valid {
		if fail("spawn: could not read the legacy gemini foreground process") {
			return
		}
	}
	info, parseErr := workerexit.ParseLegacyProcessInfo(reply.Value, o.pane)
	if parseErr != nil || !info.HasPID(receipt.Identity.ChildPID) || info.ForegroundProcessGroupID != receipt.Identity.SupervisorPID {
		if fail("spawn: the legacy gemini pane does not carry the receipted child in the verified group") {
			return
		}
	}
	shellStart, _, shellLive := platform.ProcStartIdentity(info.ShellPID, env)
	if shellStart == "" || shellLive != platform.ProcRunning {
		if fail("spawn: the legacy gemini opening shell has no stable start identity") {
			return
		}
	}
	proof, proofErr := workerexit.ReadLegacyChildIdentity(launch.Root)
	if proofErr != nil || proof.ChildPID != receipt.Identity.ChildPID || proof.ProgramID != launch.ProgramID {
		if fail("spawn: the legacy gemini child plan proof is unavailable") {
			return
		}
	}
	if !workerexit.LegacyChildProgramQualified(receipt.Identity.ChildPID, receipt.Identity.SupervisorPID,
		launch.Program, launch.ProgramID, proof.Start, env) {
		if fail("spawn: the receipted legacy gemini child is not the selected native program") {
			return
		}
	}
	if exe, err := platform.ProcExecutable(receipt.Identity.SupervisorPID); err == nil {
		running, runErr := platform.WorkerExecutable()
		actual, actualErr := os.Stat(exe)
		expected, expectedErr := os.Stat(running)
		if runErr == nil && actualErr == nil && expectedErr == nil && !os.SameFile(expected, actual) {
			if fail("spawn: the legacy gemini supervisor is not the private soho executable") {
				return
			}
		}
	}
	qualified.PGID = receipt.Identity.SupervisorPID
	qualified.ShellPID = info.ShellPID
	qualified.ShellStart = shellStart
	// The prepared identity was captured once, at preparation: the record
	// carries the prepared root and proof-directory identities. Before the
	// pane is accepted, the prepared proof and every startup leaf pair must
	// still verify; a record that was never prepared cannot gain the new
	// proof version by observing filenames at bind.
	if !workerexit.VerifyLegacyAssetIDs(&qualified) {
		if fail("spawn: the legacy gemini prepared state no longer carries real proof; it was not accepted") {
			return
		}
	}
	if err := workerexit.RecordLegacyLaunch(o.registryDir, o.pane, &qualified); err != nil {
		if fail(fmt.Sprintf("spawn: could not index the managed legacy gemini launch: %v", err)) {
			return
		}
	}
	launch.Identity = qualified.Identity
	launch.PGID = qualified.PGID
	launch.ShellPID = qualified.ShellPID
	launch.ShellStart = qualified.ShellStart
}

func warnLegacyRootKept(o *spawnOptions, launch *workerexit.LegacyLaunch, reason string) {
	_, _ = fmt.Fprintf(platform.Stderr, "soho: warning: spawn: legacy gemini worker '%s' in pane %s retained channel %s for recovery (%s)\n", o.name, o.pane, launch.Root, reason)
}

// markLegacyGeminiStart records that a prepared root may now own a live
// subprocess. It runs before any backend submission, so a panic or decline
// before bind keeps the channel for operator recovery.
func markLegacyGeminiStart(o *spawnOptions) {
	if o != nil && o.legacyGemini != nil {
		o.legacyGemini.Started = true
		o.legacyGemini.PlannedOnly = false
	}
}

// discardPlannedLegacyGemini retires only a root that never launched anything.
func discardPlannedLegacyGemini(o *spawnOptions) {
	if o == nil || o.legacyGemini == nil {
		return
	}
	preserved := workerexit.DiscardLegacyPlannedRoot(o.legacyGemini)
	if len(preserved) != 0 {
		_, _ = fmt.Fprintf(platform.Stderr, "soho: warning: spawn: legacy gemini planned leaves %s were preserved; root %s was kept\n", strings.Join(preserved, ","), o.legacyGemini.Root)
	}
	o.legacyGemini = nil
}
