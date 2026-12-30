package cli

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/djalmajr/soho/internal/backend"
	"github.com/djalmajr/soho/internal/core"
	"github.com/djalmajr/soho/internal/platform"
	"github.com/djalmajr/soho/internal/tasks"
	waitpkg "github.com/djalmajr/soho/internal/wait"
	"github.com/djalmajr/soho/internal/worktask"
)

// cmdReleaseOrAccept routes the release case: accept is release's
// settle-first sibling, so both share the case (and its line).
func cmdReleaseOrAccept(command string, argv []string, ctx *core.Config, env platform.Env, cwd string) int {
	if command == "accept" {
		return cmdAccept(argv, ctx, env, cwd)
	}
	return cmdRelease(argv, ctx, env, cwd)
}

// cmdAccept settles one agent's current report exactly as `soho wait <agent>`
// does, writes the acceptance record, then closes the worker through the
// release --close path (or keeps it open with --keep <reason>). It never
// waits: a report that is not complete yet exits 9 before anything is
// written or closed, and one whose Hard verify: check did not pass exits 16
// the same way (SOH-944).
func cmdAccept(argv []string, ctx *core.Config, env platform.Env, cwd string) int {
	agent, keep, keepSet := "", "", false
	for i := 0; i < len(argv); i++ {
		arg := argv[i]
		switch {
		case arg == "--keep":
			if i+1 >= len(argv) {
				core.DieFriction("accept: --keep expects a reason", 2, frictionLogPath, "accept")
			}
			reason := argv[i+1]
			if strings.TrimSpace(reason) == "" || strings.ContainsAny(reason, "\r\n\t") {
				core.DieFriction("accept: --keep expects a non-empty one-line reason", 2, frictionLogPath, "accept")
			}
			keep, keepSet = reason, true
			i++
		case strings.HasPrefix(arg, "--"):
			core.DieFriction("accept: unknown option "+arg, 2, frictionLogPath, "accept")
		case agent == "":
			agent = arg
		default:
			core.DieFriction("accept: give exactly one agent name", 2, frictionLogPath, "accept")
		}
	}
	if agent == "" {
		core.DieFriction("accept: give an agent name", 2, frictionLogPath, "accept")
	}

	refuseSelfTarget("accept", agent, core.StateDirPath(ctx, env, cwd), env)

	inRoster, complete := acceptReportComplete(ctx, env, cwd, agent)
	if inRoster && !complete {
		platform.Die(fmt.Sprintf("accept: %s has no complete report yet; arm soho wait %s --wake", agent, agent), 9)
	}

	// The identity of the report this accept settles, read before the
	// settle: the record below is written only when the report is still
	// the same one right before it (E2). A report the settle cannot
	// resolve here keeps the check off: the settle itself names it.
	sd := core.StateDirPath(ctx, env, cwd)
	beforeReport := waitpkg.ResolveRenamedReport(sd, agent, core.FollowReportPointer(sd, agent, core.LastReport(sd, agent)), env)
	beforeID, beforeOK := "", false
	if beforeReport != "" {
		beforeID, beforeOK = waitpkg.ReportIdentity(sd, agent, beforeReport)
	}

	// Settle through the same entry the wait command runs, capturing its
	// stdout so the done line's report path can name the record; the line
	// itself goes out unchanged and first.
	var captured bytes.Buffer
	previous := platform.Stdout
	platform.Stdout = io.MultiWriter(previous, &captured)
	defer func() { platform.Stdout = previous }()
	code := waitpkg.CmdWaitWithGuardOrigin([]string{agent}, ctx, env, cwd, snapshotOriginMatchesContext)
	if code == waitpkg.HardVerifyExit {
		_, _ = fmt.Fprintf(platform.Stderr, "soho: accept: '%s' is not accepted: a Hard verify line did not pass; %s\n", agent, waitpkg.HardVerifyNext(agent, acceptHardFailed(captured.String(), agent)))
	}
	if code != 0 {
		return code
	}
	report := acceptSettledReport(captured.String(), agent)
	if report == "" {
		report = core.FollowReportPointer(sd, agent, core.LastReport(sd, agent))
	}
	if report == "" {
		core.DieFriction(fmt.Sprintf("accept: %s settled without a report path to record", agent), 4, frictionLogPath, "accept")
	}
	// Nothing in the settle changes the report or its path: if it changed
	// anyway (a line of the settle ran while the report was rewritten),
	// refuse the new text. Exit 9, nothing recorded, no task ended, no
	// worker closed.
	if beforeOK {
		afterID, afterOK := waitpkg.ReportIdentity(sd, agent, report)
		if !afterOK || report != beforeReport || afterID != beforeID {
			platform.Die(fmt.Sprintf("accept: the report of '%s' changed while it was accepted; run soho wait %s and accept again", agent, agent), 9)
		}
	}
	if err := writeAcceptanceRecord(sd, agent, report, keep, keepSet); err != nil {
		core.DieFriction("accept: cannot write acceptance record: "+err.Error(), 4, frictionLogPath, "accept")
	}
	worktask.End(env, tasks.Holder{State: sd, Agent: agent}, true, worktask.NewFriction(worktask.FrictionPath(sd), "accept"))
	if keepSet {
		_, _ = fmt.Fprintf(platform.Stdout, "kept %s: %s\n", agent, keep)
		return 0
	}
	return cmdRelease([]string{agent, "--close"}, ctx, env, cwd)
}

// acceptReportComplete reports, without writing anything, whether agent is
// in the roster and its current report is complete (the done view with a
// ready report, as doctor's done-open check reads it). A missing roster row
// leaves inRoster false so the caller delegates to wait, which answers with
// wait's own not-in-roster refusal and exit code.
func acceptReportComplete(ctx *core.Config, env platform.Env, cwd string, agent string) (inRoster, complete bool) {
	readEnv := env.Clone()
	readEnv["SOHO_NOWRITE"] = "1"
	session := core.WorkspaceID(ctx, readEnv, cwd)
	scratch := readEnv.Get("TMPDIR")
	if scratch == "" {
		scratch = os.TempDir()
	}
	source, err := core.OpenSessionSource(core.StateRootPath(ctx, readEnv, cwd), session, scratch)
	if err != nil {
		return false, false
	}
	defer source.Close()
	if _, ok := source.Roster().Row(agent); !ok {
		return false, false
	}
	view := waitpkg.InspectAgentStatus(waitpkg.AgentStatusRequest{
		StateDir: source.StateDir(), SessionID: session, Agent: agent, Cwd: cwd,
		Config: ctx, Env: readEnv, Services: backend.New(env), Source: source,
	})
	return true, view.State == "done" && view.ReportReady
}

// acceptSettledReport reads the report path out of the done JSON line wait
// printed for agent.
func acceptSettledReport(output, agent string) string {
	for _, line := range strings.Split(output, "\n") {
		if !strings.HasPrefix(strings.TrimSpace(line), "{") {
			continue
		}
		var parsed struct {
			Agent  string `json:"agent"`
			Status string `json:"status"`
			Report string `json:"report"`
		}
		if err := json.Unmarshal([]byte(line), &parsed); err != nil {
			continue
		}
		if parsed.Agent == agent && parsed.Status == "done" {
			return parsed.Report
		}
	}
	return ""
}

// acceptHardFailed reads the status and the reason of each hard_failed item
// out of the done JSON line wait printed for agent.
func acceptHardFailed(output, agent string) [][2]string {
	failed := [][2]string{}
	for _, line := range strings.Split(output, "\n") {
		var parsed struct {
			Agent      string `json:"agent"`
			HardFailed []struct {
				Status string `json:"status"`
				Reason string `json:"reason"`
			} `json:"hard_failed"`
		}
		if json.Unmarshal([]byte(line), &parsed) != nil || parsed.Agent != agent {
			continue
		}
		for _, item := range parsed.HardFailed {
			failed = append(failed, [2]string{item.Status, item.Reason})
		}
	}
	return failed
}

// writeAcceptanceRecord writes <state>/accepted/<agent> atomically: one
// line naming the settled report path, the RFC3339 acceptance time and,
// when kept, `keep: <reason>` (tab separated).
func writeAcceptanceRecord(sd, agent, report, keep string, keepSet bool) error {
	dir := filepath.Join(sd, "accepted")
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return err
	}
	line := report + "\t" + platform.Now().UTC().Format(time.RFC3339)
	if keepSet {
		line += "\tkeep: " + keep
	}
	return platform.AtomicWrite(filepath.Join(dir, agent), line+"\n")
}
