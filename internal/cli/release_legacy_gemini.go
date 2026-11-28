package cli

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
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
	ctx, cancel := context.WithTimeout(context.Background(), legacyGeminiCloseBounds(env))
	defer cancel()

	completion, completionErr := workerexit.ReadLegacyCompletion(ctx, launch.Root)
	requested := completionErr == nil && completion.Identity == launch.Identity
	if !requested {
		receipt, receiptErr := workerexit.ReadLegacyReceipt(ctx, launch.Root)
		if receiptErr != nil || !workerexit.ValidLegacyIdentity(receipt.Identity) || receipt.Identity != launch.Identity {
			return true, false, permanentManaged("pane %s no longer carries its exact legacy gemini receipt; it was not closed", pane)
		}
		if !workerexit.LegacyGroupLeaderLive(ctx, receipt.Identity.SupervisorPID) {
			return true, false, permanentManaged("the legacy gemini supervisor of %s is no longer the live group leader; it was not closed", pane)
		}
		accepted, sendErr := workerexit.SendLegacy(ctx, launch.Root, receipt.Identity)
		if sendErr != nil || !accepted {
			return true, false, fmt.Errorf("the exact legacy gemini close request was not accepted for %s; its state was kept", pane)
		}
		launch.Requested = true
		_ = workerexit.RecordLegacyLaunch(sd, pane, launch)
		deadline := time.Now().Add(legacyGeminiCloseBounds(env))
		for {
			completion, completionErr = workerexit.ReadLegacyCompletion(ctx, launch.Root)
			if completionErr == nil && completion.Identity == launch.Identity {
				requested = true
				break
			}
			if ctx.Err() != nil || time.Now().After(deadline) {
				return true, false, fmt.Errorf("legacy gemini completion for %s was not proven before the deadline; its state was kept for retry", pane)
			}
			time.Sleep(25 * time.Millisecond)
		}
	}

	result := svc.Runtime.Close(context.Background(), transport.Target{ID: pane}, transport.Call{})
	if !result.Value {
		return true, false, fmt.Errorf("the legacy gemini pane %s could not be closed after proven completion", pane)
	}
	removeLegacyGeminiLeaves(sd, pane, launch)
	return true, true, nil
}

// removeLegacyGeminiLeaves removes only the exact bounded leaves of the
// verified launch. A foreign or replaced leaf is preserved.
func removeLegacyGeminiLeaves(sd, pane string, launch *workerexit.LegacyLaunch) {
	for _, leaf := range []string{
		workerexit.LegacyCompletionFile, workerexit.ReceiptFile, workerexit.SocketFile,
		"claim", "gemini", "legacy-launch-v1.json",
	} {
		path := filepath.Join(launch.Root, leaf)
		info, err := os.Lstat(path)
		if err != nil || info.Mode()&os.ModeSymlink != 0 {
			continue
		}
		_ = os.Remove(path)
	}
	_ = workerexit.RemoveLegacyLaunch(sd, pane, launch.ID)
}
