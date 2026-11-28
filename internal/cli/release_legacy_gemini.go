package cli

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"strconv"
	"strings"
	"time"

	"github.com/djalmajr/soho/internal/platform"
	"github.com/djalmajr/soho/internal/transport"
	"github.com/djalmajr/soho/internal/workerexit"
)

// legacyGeminiCloseBounds is the controller's bounded wait for the private
// completion artifact. A deadline keeps every piece of evidence for retry.
func legacyGeminiCloseBounds(env platform.Env) time.Duration {
	deadline := 8 * time.Second
	if raw := strings.TrimSpace(env.Get("SOHO_LEGACY_GEMINI_CLOSE_MS")); raw != "" {
		if ms, err := strconv.ParseInt(raw, 10, 64); err == nil && ms > 0 && ms <= 15000 {
			deadline = time.Duration(ms) * time.Millisecond
		}
	}
	return deadline
}

func legacyDecodedForeground(ctx context.Context, svc transport.Services, pane string) (workerexit.LegacyProcessInfo, bool) {
	legacy, ok := svc.Runtime.(transport.LegacyTransport)
	if !ok {
		return workerexit.LegacyProcessInfo{}, false
	}
	reply := legacy.ProcessInfo(ctx, transport.Target{ID: pane}, transport.Call{})
	if reply.Err != nil || !reply.Valid {
		return workerexit.LegacyProcessInfo{}, false
	}
	info, err := workerexit.ParseLegacyProcessInfo(reply.Value, pane)
	if err != nil {
		return workerexit.LegacyProcessInfo{}, false
	}
	return info, true
}

// legacyShellStartReader is a same-package seam so fixtures can supply a
// stable opening-shell identity without a live test terminal.
var legacyShellStartReader = platform.ProcStartIdentity

// legacyGroupDrain is the same-package seam for the trusted passive group
// observation. Production always uses workerexit's trusted OS process snapshot.
var legacyGroupDrain = workerexit.WaitLegacyGroupDrained

// legacyGroupPoll is the observation cadence of the passive natural-departure
// drain, not a settling delay; the caller's context bounds the whole wait.
const legacyGroupPoll = 25 * time.Millisecond

func legacyShellStillOpening(ctx context.Context, svc transport.Services, launch *workerexit.LegacyLaunch) bool {
	info, ok := legacyDecodedForeground(ctx, svc, launch.Identity.Terminal)
	if !ok || launch.ShellPID <= 0 || info.ShellPID != launch.ShellPID ||
		info.ForegroundProcessGroupID != info.ShellPID || !info.ShellOnly() {
		return false
	}
	start, _, live := legacyShellStartReader(info.ShellPID, platform.EnvFromOS())
	return start != "" && live == platform.ProcRunning && start == launch.ShellStart
}

func legacyChildStillForeground(ctx context.Context, svc transport.Services, launch *workerexit.LegacyLaunch) bool {
	info, ok := legacyDecodedForeground(ctx, svc, launch.Identity.Terminal)
	if !ok || launch.ShellPID <= 0 || info.ShellPID != launch.ShellPID ||
		info.ForegroundProcessGroupID != launch.PGID || !info.HasPID(launch.Identity.ChildPID) {
		return false
	}
	start, _, live := legacyShellStartReader(info.ShellPID, platform.EnvFromOS())
	return start != "" && live == platform.ProcRunning && start == launch.ShellStart
}

func legacyCallerMatches(svc transport.Services, launch *workerexit.LegacyLaunch) bool {
	caller := svc.Runtime.Caller().WorkspaceID
	return caller == "" || caller == launch.Workspace
}

// discardManagedLegacy finishes one verified launch and reports any leaf the
// exact discard refused to remove. A preserved leaf keeps the pane's evidence
// honest instead of silently claiming full cleanup.
func discardManagedLegacy(sd, pane string, launch *workerexit.LegacyLaunch) {
	preserved, err := workerexit.DiscardLegacyLaunch(sd, pane, launch.ID)
	if err != nil {
		_, _ = fmt.Fprintf(platform.Stderr, "soho: release: legacy gemini index %s was kept: %v\n", pane, err)
		return
	}
	for _, leaf := range preserved {
		_, _ = fmt.Fprintf(platform.Stderr, "soho: release: legacy gemini leaf %s was preserved; inspect the owned root\n", leaf)
	}
}

func closeLegacyPane(svc transport.Services, pane string) bool {
	if svc.Runtime.Close(context.Background(), transport.Target{ID: pane}, transport.Call{}).Value {
		return true
	}
	// A pane removed between completion and close is a confirmed close.
	return svc.Terminal.GetGone(context.Background(), transport.Target{ID: pane}, transport.Call{}).Value
}

func tryManagedLegacyGeminiClose(sd, pane, kind string, env platform.Env, svc transport.Services) (handled, closed bool, err error) {
	if kind != "gemini" || env.Get("SOHO_TRANSPORT") == "hc" {
		return false, false, nil
	}
	launch, lookupErr := workerexit.LookupLegacyLaunch(sd, pane)
	if errors.Is(lookupErr, workerexit.ErrNotManaged) {
		return false, false, nil
	}
	if lookupErr != nil {
		return true, false, permanentManaged("legacy gemini launch index is unusable (%v); pane %s was not closed", lookupErr, pane)
	}
	if !legacyCallerMatches(svc, launch) {
		return true, false, permanentManaged("pane %s is not owned by the caller's workspace; it was not closed", pane)
	}
	if !workerexit.VerifyLegacyAssetIDs(launch) {
		return true, false, permanentManaged("pane %s no longer carries its pinned legacy gemini root and leaves; it was not closed", pane)
	}
	ctx, cancel := context.WithTimeout(context.Background(), legacyGeminiCloseBounds(env))
	defer cancel()

	completion, completionErr := workerexit.ReadLegacyCompletion(ctx, launch.Root)
	proven := completionErr == nil && completion.Identity == launch.Identity
	if proven {
		// A retry after a controller deadline still has to prove the pane
		// no longer holds the receipted child before closing by address.
		if !legacyShellStillOpening(ctx, svc, launch) {
			return true, false, permanentManaged("pane %s no longer proves the completed legacy gemini opening shell; it was not closed", pane)
		}
	} else {
		receipt, receiptErr := workerexit.ReadLegacyReceipt(ctx, launch.Root)
		if receiptErr != nil || !workerexit.ValidLegacyIdentity(receipt.Identity) || receipt.Identity != launch.Identity {
			return true, false, permanentManaged("pane %s no longer carries its exact legacy gemini receipt; it was not closed", pane)
		}
		if workerexit.LegacyGroupLeaderLive(ctx, receipt.Identity.SupervisorPID) {
			if !legacyChildStillForeground(ctx, svc, launch) {
				return true, false, permanentManaged("pane %s has no verified legacy gemini child in the opening foreground; it was not closed", pane)
			}
			accepted, sendErr := workerexit.SendLegacy(ctx, launch.Root, receipt.Identity)
			if sendErr != nil || !accepted {
				return true, false, fmt.Errorf("the exact legacy gemini close request was not accepted for %s; its state was kept", pane)
			}
			if err := workerexit.RecordLegacyLaunch(sd, pane, launch); err != nil {
				return true, false, fmt.Errorf("legacy gemini request state for %s could not be kept; pane was not closed", pane)
			}
			deadline := time.Now().Add(legacyGeminiCloseBounds(env))
			for {
				completion, completionErr = workerexit.ReadLegacyCompletion(ctx, launch.Root)
				if completionErr == nil && completion.Identity == launch.Identity {
					proven = true
					break
				}
				if ctx.Err() != nil || time.Now().After(deadline) {
					return true, false, fmt.Errorf("legacy gemini completion for %s was not proven before the deadline; its state was kept for retry", pane)
				}
				time.Sleep(25 * time.Millisecond)
			}
			if !legacyShellStillOpening(ctx, svc, launch) {
				return true, false, permanentManaged("pane %s still holds a foreign legacy gemini foreground after completion; it was not closed", pane)
			}
		} else {
			// A natural or crashed departure leaves no live supervisor, but
			// the original shell can already be back while a same-group
			// SessionEnd callback is still running. Wait passively for the
			// recorded group to drain, then revalidate that same opening
			// shell. No process is signalled and no completion is claimed.
			if !legacyShellStillOpening(ctx, svc, launch) {
				return true, false, permanentManaged("pane %s still holds a foreign foreground after the supervisor departed; it was not closed", pane)
			}
			if err := legacyGroupDrain(ctx, launch.PGID, legacyGroupPoll); err != nil {
				if errors.Is(err, context.DeadlineExceeded) {
					return true, false, fmt.Errorf("legacy gemini close deadline elapsed while waiting for the recorded process group of %s; its pane and state were kept; retry release --close after the group exits", pane)
				}
				return true, false, fmt.Errorf("legacy gemini passive drain for %s could not be verified: %v; its pane and state were kept for retry", pane, err)
			}
			// The wait widens the ownership window: the index must still name
			// this launch and its exact receipt, with the original pinned
			// root and leaf identities still present on disk.
			current, currentErr := workerexit.LookupLegacyLaunch(sd, pane)
			if currentErr != nil || current.ID != launch.ID || current.Root != launch.Root ||
				current.Workspace != launch.Workspace || current.Identity != launch.Identity ||
				current.ShellPID != launch.ShellPID || current.ShellStart != launch.ShellStart ||
				current.RootID != launch.RootID || !maps.Equal(current.LeafIDs, launch.LeafIDs) {
				return true, false, permanentManaged("pane %s legacy gemini claim changed during the natural-departure drain; its pane and state were kept", pane)
			}
			if !workerexit.VerifyLegacyAssetIDs(launch) {
				return true, false, permanentManaged("pane %s legacy gemini root or leaves were replaced during the natural-departure drain; its pane and state were kept", pane)
			}
			finalReceipt, finalReceiptErr := workerexit.ReadLegacyReceipt(ctx, launch.Root)
			shellStillOpening := legacyShellStillOpening(ctx, svc, launch)
			if err := ctx.Err(); err != nil {
				return true, false, fmt.Errorf("could not finish verifying the legacy gemini receipt and opening shell for %s: %w; its pane and state were kept; retry release --close", pane, err)
			}
			if finalReceiptErr != nil || finalReceipt.Identity != launch.Identity {
				return true, false, permanentManaged("pane %s legacy gemini receipt changed during the natural-departure drain; its pane and state were kept", pane)
			}
			if !shellStillOpening {
				return true, false, permanentManaged("pane %s no longer proves the opening shell after the natural-departure drain; it was not closed", pane)
			}
		}
	}

	if proven {
		if err := workerexit.BindLegacyCompletionID(ctx, sd, pane, launch.ID); err != nil {
			return true, false, fmt.Errorf("legacy gemini completion assets for %s could not be bound; its state was kept", pane)
		}
	}
	if !closeLegacyPane(svc, pane) {
		return true, false, fmt.Errorf("the legacy gemini pane %s could not be closed after its state was retired", pane)
	}
	discardManagedLegacy(sd, pane, launch)
	return true, true, nil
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

// discardManagedLegacyByPane retires a verified legacy launch found by pane
// after a force close or a confirmed absence. An unusable index is ignored:
// force is the operator's escape hatch and must not become a new refusal.
func discardManagedLegacyByPane(sd, pane string) {
	launch, err := workerexit.LookupLegacyLaunch(sd, pane)
	if err != nil {
		return
	}
	discardManagedLegacy(sd, pane, launch)
}
