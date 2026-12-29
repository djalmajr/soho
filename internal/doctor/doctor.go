package doctor

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"regexp"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/djalmajr/soho/internal/agentexec"
	"github.com/djalmajr/soho/internal/backend"
	"github.com/djalmajr/soho/internal/codexenv"
	"github.com/djalmajr/soho/internal/core"
	"github.com/djalmajr/soho/internal/dispatch"
	"github.com/djalmajr/soho/internal/hc"
	"github.com/djalmajr/soho/internal/herdr"
	"github.com/djalmajr/soho/internal/install"
	"github.com/djalmajr/soho/internal/inventory"
	"github.com/djalmajr/soho/internal/jsonjs"
	"github.com/djalmajr/soho/internal/kinds"
	"github.com/djalmajr/soho/internal/layout"
	"github.com/djalmajr/soho/internal/platform"
	setupcmd "github.com/djalmajr/soho/internal/setup"
	"github.com/djalmajr/soho/internal/setuptext"
	"github.com/djalmajr/soho/internal/spawn"
	textutil "github.com/djalmajr/soho/internal/text"
	"github.com/djalmajr/soho/internal/transport"
	"github.com/djalmajr/soho/internal/update"
	waitpkg "github.com/djalmajr/soho/internal/wait"
	skillassets "github.com/djalmajr/soho/skills"
)

type Say struct {
	Out      io.Writer
	OK, Warn int
	source   *accountSource // the accounts of this run
}

func (s *Say) Ok(v string)      { fmt.Fprintf(s.Out, "ok     %s\n", v); s.OK++ }
func (s *Say) Warning(v string) { fmt.Fprintf(s.Out, "warn   %s\n", v); s.Warn++ }

func doctorLaneRoles(csv string) []string {
	parts := strings.Split(csv, ",")
	roles := make([]string, 0, len(parts))
	for _, role := range parts {
		role = strings.TrimFunc(role, isDoctorJSWhitespace)
		if role != "" {
			roles = append(roles, role)
		}
	}
	return roles
}

func isDoctorJSWhitespace(r rune) bool {
	return r >= 0x9 && r <= 0xd || r == 0x20 || r == 0xa0 || r == 0x1680 ||
		r >= 0x2000 && r <= 0x200a || r == 0x2028 || r == 0x2029 || r == 0x202f || r == 0x205f || r == 0x3000 || r == 0xfeff
}

var decimal = regexp.MustCompile(`^[0-9]+$`)
var teamChoice = regexp.MustCompile(`^(multi_role|role\.[A-Za-z0-9_-]+\.kind|lane\.[A-Za-z0-9_-]+\.kind)=`)
var releaseSkillVersion = regexp.MustCompile(`^v[0-9]+\.[0-9]+\.[0-9]+(-rc\.[0-9]+)?$`)

// BuildVersion is supplied by the CLI before running doctor, init, or its hook.
var BuildVersion = "dev"

func ProjectHasRoster(ctx *core.Config, env platform.Env, cwd string) bool {
	root := core.StateRootPath(ctx, env, cwd)
	found := false
	_ = filepath.WalkDir(root, func(p string, d os.DirEntry, e error) error {
		if e != nil {
			return nil
		}
		if d.IsDir() {
			return nil
		}
		if d.Name() != "agents.tsv" {
			return nil
		}
		raw, err := platform.ReadTextFile(p)
		if err != nil {
			return nil
		}
		for _, line := range strings.Split(raw, "\n") {
			if strings.HasPrefix(line, "#") {
				continue
			}
			if strings.TrimSpace(line) != "" {
				found = true
				return filepath.SkipAll
			}
		}
		return nil
	})
	return found
}

func setupUnifiedDiff(before, after, label string) string {
	before = quoteConfigDiffLines(before)
	after = quoteConfigDiffLines(after)
	return setupcmd.UnifiedDiff(before, after, label)
}

func quoteConfigDiffLines(contents string) string {
	lines := strings.Split(contents, "\n")
	for i, line := range lines {
		lines[i] = textutil.QuoteControls(line)
	}
	return strings.Join(lines, "\n")
}

func CmdInit(ctx *core.Config, env platform.Env, cwd string) {
	// The explicit HC branch validates its own terminal/session/root/
	// roster and registers the private record; it never enters the Herdr
	// naming/title/doctor flow (DJA-611 D4).
	if env.Get("SOHO_TRANSPORT") == "hc" {
		cmdInitHc(ctx, env, cwd)
		return
	}
	herdr.RequireEnv(env, platform.Current(), os.Getpid(), nil)
	// Refuse before DoctorCheck: the state check would create the state dir
	// inside the skill before the refusal. Decided with StateInSkill/
	// StateRootPath, so the refusal itself has no side effect.
	if skill := core.StateInSkill(ctx, env, cwd); skill != "" {
		platform.Die(fmt.Sprintf("the state dir '%s' would be inside the soho skill ('%s'); run soho from the project's directory (nothing was written)", core.StateRootPath(ctx, env, cwd), skill), 2)
	}
	localInit := setupcmd.LocalStateSetupInEffect(platform.StateProjectRoot(env, cwd), ctx, env)
	if localInit {
		// The shared pure admission check refuses a pending setup migration
		// before any local exclude or state write, with the ordinary message.
		if message := core.FormerStateRefusal(ctx, env, cwd); message != "" {
			platform.Die(message, 2)
		}
	}
	// The caller-pane check runs before naming the caller's agent and
	// titling the claimed pane (DJA-394).
	if localInit {
		core.CallerGateLocal("init", ctx, env, cwd)
	} else {
		core.CallerGate("init", ctx, env, cwd)
	}
	// Caller and state-in-skill refusals above run before any write. In local
	// mode, hide the state path through the common git dir here so the doctor
	// state check can initialize state without touching the tracked .gitignore.
	setupcmd.EnsureLocalStateExclude(platform.StateProjectRoot(env, cwd), ctx, env, cwd, "init")
	oldOut := platform.Stdout
	platform.Stdout = platform.Stderr
	// Init shares the diagnostic but must not add a Pi subprocess.
	doctorCheck(ctx, env, cwd, platform.Stderr, false)
	platform.Stdout = oldOut
	state := core.StateDir(ctx, env, cwd)
	friction := filepath.Join(state, "friction.log")
	name := spawn.EnsureOrchestratorName(ctx, env, cwd, "init")
	// One backend for this invocation: the init's pane read, title and the
	// context claims all run through it (DJA-596).
	svc := backend.New(env)
	pane := svc.Runtime.Caller().PaneID
	_, _, callerInRoster := spawn.RosterCaller(ctx, env, cwd, pane)
	paneID := ""
	title := ""
	if pane != "" {
		rep := svc.Legacy.PaneGetRaw(context.Background(), transport.Target{ID: pane}, transport.Call{Timeout: herdr.Timeout})
		r := rep.Process
		var payload any
		if v, e := jsonjs.Parse([]byte(r.Stdout)); e == nil {
			payload = v
		}
		existing := ""
		if root, ok := payload.(*jsonjs.Object); ok {
			if result, ok := root.Get("result"); ok {
				if po, ok := result.(*jsonjs.Object); ok {
					if pv, ok := po.Get("pane"); ok {
						if paneObj, ok := pv.(*jsonjs.Object); ok {
							if v, ok := paneObj.Get("title"); ok && v != nil && v != false {
								existing, _ = v.(string)
							}
						}
					}
				}
			}
		}
		if r.NotFound || r.Status == nil || *r.Status != 0 {
			core.Warn(fmt.Sprintf("init: HERDR_PANE_ID '%s' is not a live pane; pane title left as is and pane_id left empty", pane), friction)
		} else {
			paneID = pane
			if existing != "" {
				title = existing
			} else if !callerInRoster {
				// A roster pane is a worker another orchestrator opened: this
				// init does not touch its title.
				fresh := "orchestrator: " + filepath.Base(platform.ProjectRoot(env, cwd))
				if svc.Window.Title(context.Background(), pane, &fresh, transport.Call{Timeout: herdr.Timeout}).Value {
					title = fresh
				} else {
					core.Warn("init: herdr pane report-metadata failed; pane title left as is", friction)
				}
			}
		}
	}
	first := ProjectIsFirstRun(ctx, env, cwd)
	layoutName := core.CfgDefault(ctx, "layout", env)
	session := core.WorkspaceID(ctx, env, cwd)
	// The auxiliary private orchestrator registration (DJA-611 D4): it
	// warns on every refusal and never changes the init's output.
	registerInitRecord(ctx, env, cwd, svc, pane, name, title, session, friction)
	obj := jsonjs.O("orchestrator", name, "pane_id", paneID, "tab_id", svc.Runtime.Caller().TabID, "workspace_id", session, "layout", layoutName, "state_dir", state, "first_run", first, "title", title)
	fmt.Fprintln(platform.Stdout, jsonjs.StringifyIndent(obj, 2))
}

func ProjectIsFirstRun(ctx *core.Config, env platform.Env, cwd string) bool {
	// The first-run answer reads the one resolved project config file
	// (ProjectConfigPath): in a linked worktree the main checkout's file,
	// the same file the project layer loads.
	file := core.ProjectConfigPath(env, cwd)
	if raw, e := platform.ReadTextFile(file); e == nil {
		for _, line := range strings.Split(raw, "\n") {
			line = inlineComment.ReplaceAllString(line, "")
			line = strings.TrimSpace(line)
			if teamChoice.MatchString(line) {
				return false
			}
		}
	}
	// A team chosen in the user's own file is in effect in every project that
	// does not override it, the same reading setup applies to its notice.
	if setupcmd.UserLayerChoosesTeam(ctx) {
		return false
	}
	return !ProjectHasRoster(ctx, env, cwd)
}

var inlineComment = regexp.MustCompile(`[ \t]#.*$`)

func isFile(p string) bool { st, e := os.Stat(p); return e == nil && st.Mode().IsRegular() }

// entryScript is the native executable for the setup guidance
// lines: the absolute SOHO_BIN override or the currently running binary
// (platform.LauncherPath), never the obsolete skill scripts launcher.
func entryScript(env platform.Env) string {
	return platform.LauncherPath(env)
}

func CmdDoctor(args []string, ctx *core.Config, env platform.Env, cwd string) {
	fix := false
	panes := ""
	where := "project"
	for i := 0; i < len(args); i++ {
		switch args[i] {
		case "--fix":
			fix = true
		case "--panes":
			i++
			if i < len(args) {
				panes = args[i]
			}
		case "--user":
			where = "user"
		case "--session":
			where = "session"
		default:
			platform.DieFriction(fmt.Sprintf("doctor: unknown option '%s'", args[i]), 2)
		}
	}
	if fix {
		doctorFix(where, panes, ctx, env, cwd)
		if env.Get("SOHO_LIB") == "1" {
			return
		}
		fresh := core.LoadConfig(env, cwd)
		DoctorCheck(&fresh, env, cwd, platform.Stdout)
		return
	}
	DoctorCheck(ctx, env, cwd, platform.Stdout)
}

func doctorFix(where, panes string, ctx *core.Config, env platform.Env, cwd string) {
	// Refuse a write inside the skill before any file or herdr call: the
	// project target is the project root, the session target the state root.
	if where == "session" {
		if skill := core.StateInSkill(ctx, env, cwd); skill != "" {
			platform.DieFriction(core.StateInSkillMessage("doctor --fix", core.StateRootPath(ctx, env, cwd), skill), 2)
		}
	} else if where == "project" {
		root := platform.ProjectRoot(env, cwd)
		if skill := core.StatePathInSkill(env, root); skill != "" {
			platform.DieFriction(core.StateInSkillMessage("doctor --fix", root, skill), 2)
		}
		// The project config write carries the same refusal against its
		// resolved destination (a config symlink into the skill), before any
		// file or herdr call.
		if skill, path := core.ProjectConfigSkillRefusal(env, cwd); skill != "" {
			platform.DieFriction(core.StateInSkillMessage("doctor --fix", path, skill), 2)
		}
	}
	dest := core.ConfigFileFor(where, env, cwd)
	if where == "session" {
		dest = core.SessionConfPath(ctx, env, cwd)
		if dest == "" {
			platform.DieFriction("doctor: --session needs a Herdr workspace", 2)
		}
	}
	if panes != "" && panes != "2" && panes != "3" && panes != "4" {
		platform.DieFriction("doctor --fix: --panes must be 2, 3 or 4", 2)
	}
	if panes == "" {
		panes = core.FileKeyValue(dest, "panes")
	}
	if panes != "2" && panes != "3" && panes != "4" {
		if panes == "" {
			platform.DieFriction(fmt.Sprintf("doctor --fix: panes is not set in %s. Orchestrator: ask the user whether to run 2, 3 or 4 panes, then re-run 'doctor --fix --panes <n>'.", dest), 2)
		}
		platform.DieFriction(fmt.Sprintf("doctor --fix: panes=%s in %s is not 2, 3 or 4", panes, dest), 2)
	}
	before, _ := platform.ReadTextFile(dest)
	before = strings.TrimRight(before, "\n")
	hadOwnLayout := core.FileKeyValue(dest, "panes") != "" || core.FileLaneSignature(dest) != ""
	repairEnv := core.PresetRepairEnv(env)
	if !doctorCanRepairPreset(dest, where, repairEnv, cwd) {
		fmt.Fprintf(platform.Stderr, "doctor --fix: custom group roles in %s; left the file unchanged.\n", textutil.QuoteControls(dest))
		return
	}
	for _, line := range doctorDropRetiredModelKeys(dest) {
		fmt.Fprintln(platform.Stdout, line)
	}
	keepZero := core.LocalUnlimitedWorkers(dest)
	oldSplit := core.FileKeyValue(dest, "split_max_panes")
	lines := core.ApplyLaneFileThrough(dest, panes, repairEnv, cwd, where)
	fixed := core.LoadConfig(repairEnv, cwd)
	if where != "session" {
		selected := core.Config{Entries: make(map[string]core.ConfigEntry)}
		for _, layer := range fixed.Layers {
			if layer.Source == "session" || (where == "user" && layer.Source == "project") {
				continue
			}
			for key, entry := range layer.Entries {
				selected.Entries[key] = entry
			}
		}
		for _, key := range fixed.Order {
			if _, ok := selected.Entries[key]; ok {
				selected.Order = append(selected.Order, key)
			}
		}
		fixed = selected
	}
	// The repaired limit describes the destination file alone: transient
	// overrides (SOHO_PANES, SOHO_LANE_*_PANES) never leak into it, for the
	// user, project and session destinations alike.
	capacityEnv := repairEnv
	sum := core.LaneCapacitySum(&fixed, capacityEnv)
	if core.PaneMode(&fixed, capacityEnv) == "flex" {
		sum += core.FlexExtra(&fixed, capacityEnv)
	}
	if hadOwnLayout && !keepZero {
		core.ConfigWritePair(dest, "max_workers", strconv.Itoa(sum), env, cwd)
	}
	hasSplit := hadOwnLayout && core.FileKeyValue(dest, "split_max_panes") != ""
	splitCap := 1 + sum
	if keepZero || sum == 0 {
		splitCap, _ = strconv.Atoi(panes)
		if core.PaneMode(&fixed, capacityEnv) == "flex" {
			splitCap += core.FlexExtra(&fixed, capacityEnv)
		}
	}
	if hasSplit || keepZero {
		core.ConfigWritePair(dest, "split_max_panes", strconv.Itoa(splitCap), env, cwd)
	}
	for _, line := range lines {
		if keepZero && (strings.HasPrefix(line, "removed split_max_panes=") || strings.HasPrefix(line, "set split_max_panes=")) {
			continue
		}
		if strings.HasPrefix(line, "set max_workers=") {
			line = "set max_workers=" + strconv.Itoa(sum)
		} else if strings.HasPrefix(line, "set split_max_panes=") && hasSplit {
			line = "set split_max_panes=" + strconv.Itoa(splitCap)
		}
		fmt.Fprintln(platform.Stdout, line)
	}
	if keepZero && oldSplit != strconv.Itoa(splitCap) {
		fmt.Fprintln(platform.Stdout, "set split_max_panes="+strconv.Itoa(splitCap))
	}
	after, _ := platform.ReadTextFile(dest)
	if before == strings.TrimRight(after, "\n") {
		fmt.Fprintf(platform.Stdout, "doctor --fix: no changes in %s\n", dest)
	} else {
		fmt.Fprintf(platform.Stdout, "doctor --fix: updated %s\n", dest)
		fmt.Fprint(platform.Stdout, setupUnifiedDiff(before, after, dest))
	}
}
func DoctorCheck(ctx *core.Config, env platform.Env, cwd string, out io.Writer) {
	doctorCheck(ctx, env, cwd, out, true)
}

// Init's pre-registration check skips standalone advice and the Pi probe.
func doctorCheck(ctx *core.Config, env platform.Env, cwd string, out io.Writer, standalone bool) {
	s := &Say{Out: out}
	// One backend for this invocation: every herdr probe of the doctor runs
	// through it (DJA-596).
	svc := backend.New(env)
	svc.Runtime = &listOnceRuntime{Transport: svc.Runtime}
	doctorRestartNotices(ctx, env, cwd, platform.Stderr)
	if svc.Runtime.Caller().Inside {
		// Under the native transport HERDR_PANE_ID holds a Core terminal
		// address, not a legacy pane: the legacy pane-context probe has no
		// meaning there and would warn about a healthy session.
		if core.TransportMode(ctx, env) != "hc" {
			herdrContextCheck(svc, s)
		}
		// After the context check: this process must actually run in the
		// claimed pane (DJA-394). The warning appears for every
		// caller_check value except off; the command itself keeps its own
		// gate.
		if core.CallerCheckMode(ctx, env) != "off" {
			if res := svc.Runtime.CheckCaller(context.Background(), transport.Call{}).Value; res.State == string(herdr.CallerMismatch) {
				if res.Reason == herdr.CallerReasonSharedCodexExecutor {
					s.Warning("Herdr context invalid: " + core.SharedCodexCallerDescription(res.Pane, res.CodexSession, res.ShownIn))
				} else if core.IsNativeCallerReason(res.Reason) {
					// SOH-224 F1: a native mismatch repeats the gate's
					// HC_TERMINAL_ID line; the legacy inherited-HERDR_*
					// remedy cannot work on hc.
					s.Warning(strings.TrimSpace(core.CallerMismatchLine(herdr.CallerCheck{State: herdr.CallerMismatch, Pane: res.Pane, ShellPID: res.ShellPID, Reason: res.Reason, ShownIn: res.ShownIn})))
				} else {
					s.Warning(fmt.Sprintf("Herdr context invalid: HERDR_PANE_ID='%s' is live but this process does not run in it (its process tree does not reach shell pid %d); fix the inherited HERDR_* environment", res.Pane, res.ShellPID))
				}
			}
		}
	} else if core.TransportMode(ctx, env) != "hc" {
		// The native backend reports the api snapshot unsupported and
		// there is no legacy TUI to diagnose, so this branch prints nothing
		// on hc.
		//
		// The codexenv diagnose's two raw herdr operations run through the
		// invocation's backend (DJA-596): the api snapshot and one pane
		// process-info per candidate pane, both with the diagnose's 10 s
		// bound.
		s.Warning(codexenv.DiagnoseOutsideHerdr("HERDR_ENV != 1: not inside a Herdr pane", env, platform.Current(), 0, nil, codexenv.DiagnoseRunners{
			Snapshot: func() platform.RunResult {
				rep := svc.Legacy.SnapshotRaw(context.Background(), transport.Target{}, transport.Call{Timeout: 10 * time.Second})
				return replyRunResult(rep.Value, rep.Process)
			},
			ProcessInfo: func(paneID string) platform.RunResult {
				rep := svc.Legacy.ProcessInfo(context.Background(), transport.Target{ID: paneID}, transport.Call{Timeout: 10 * time.Second})
				return replyRunResult(string(rep.Value), rep.Process)
			},
		}))
	}
	_, herdrFound := platform.FindExecutable("herdr", env, platform.Current())
	cliVersion := ""
	if core.TransportMode(ctx, env) == "hc" {
		// The native backend runs no legacy 'herdr --version' or 'status
		// server' probe (both report unsupported), so the line this branch
		// used to print had an empty version. The version line of a native
		// session is the hc client's, printed by doctorHcTransport below.
	} else if herdrFound {
		v := svc.Legacy.VersionRaw(context.Background(), transport.Call{})
		for _, line := range strings.Split(v.Value, "\n") {
			f := strings.Fields(line)
			if len(f) > 1 {
				cliVersion += f[1] + "\n"
			}
		}
		srv := svc.Legacy.StatusServerRaw(context.Background(), transport.Call{})
		server := regexp.MustCompile(`[0-9]+\.[0-9]+\.[0-9]+`).FindString(srv.Value)
		cliVersion = strings.TrimSuffix(cliVersion, "\n")
		if server != "" && server != cliVersion {
			s.Warning(fmt.Sprintf("herdr client %s vs server %s: restart the server (herdr update --handoff) so CLI and server agree", cliVersion, server))
		} else {
			s.Ok("herdr " + cliVersion)
		}
	} else {
		s.Warning("herdr CLI not in PATH")
	}
	// The transport=hc check sits next to the herdr version check it will
	// join: with the default transport it runs nothing and prints nothing
	// new.
	if core.TransportMode(ctx, env) == "hc" {
		doctorHcTransport(env, s)
	}
	doctorWindowsUnsupervised(s, runtime.GOOS)
	home := platform.HomeDir(platform.Current(), env)
	doctorSohoSkill(env, s)
	skill := ""
	for _, p := range []string{filepath.Join(home, ".agents", "skills", "herdr", "SKILL.md"), filepath.Join(home, ".claude", "skills", "herdr", "SKILL.md")} {
		if isFile(p) {
			skill = p
			break
		}
	}
	if skill == "" {
		s.Warning("official herdr skill not installed: bunx skills add herdrdev/herdr --skill herdr -g -y")
	} else if core.TransportMode(ctx, env) == "hc" {
		// The comparison with 'herdr --skill' goes through SkillRaw, which
		// the native backend reports unsupported: it would print a false
		// "differs" line, so only the presence check runs on hc.
	} else {
		same := false
		if herdrFound {
			r := svc.Legacy.SkillRaw(context.Background(), transport.Call{})
			b, e := platform.ReadTextFile(skill)
			same = e == nil && r.Value == b
		}
		if herdrFound && !same {
			s.Warning(fmt.Sprintf("official herdr skill at %s differs from 'herdr --skill' (stale after herdr update?): bunx skills update herdr -g", skill))
		} else {
			s.Ok("official herdr skill matches the binary (" + skill + ")")
		}
	}
	used := usedKinds(ctx, env, cwd)
	checkCodex := uiRoleUsesCodex(ctx, env, cwd, func(string) bool { return true })
	for _, kind := range used {
		if kind == "codex" {
			checkCodex = true
			break
		}
	}
	if checkCodex {
		doctorCodexRegistryPolicy(ctx, env, cwd, s)
	}
	var missing, retired []string
	for _, k := range used {
		if isRetired := agentexec.RetiredKind(k); isRetired != "" {
			retired = append(retired, isRetired)
			continue
		}
		if _, ok := platform.FindExecutable(kindExe(k), env, platform.Current()); !ok {
			missing = append(missing, k)
		}
	}
	if len(used) == 0 {
		s.Ok("kinds: none configured (spawn passes --kind)")
	} else {
		if len(retired) > 0 {
			s.Warning("kinds in use but retired: " + strings.Join(retired, " ") + " (launches are refused; re-point those roles or lanes with 'soho config set role.<role>.kind <kind>', see: soho kinds)")
		}
		switch {
		case len(missing) > 0:
			s.Warning("kinds in use but not in PATH: " + strings.Join(missing, " ") + " (roles or lanes using them will fail to start)")
		case len(retired) == 0:
			s.Ok("kinds in use and installed: " + strings.Join(used, " "))
		}
	}
	doctorOpenCodeTabs(ctx, env, used, s)
	doctorFxAuth(ctx, env, cwd, used, s)
	if persisted := core.PersistedRetiredKindKeys(ctx, env); len(persisted) > 0 {
		s.Warning("retired-kind config kept on disk (inert, never rewritten automatically): " + strings.Join(persisted, ", ") + " — remove those keys or re-point them to an active kind")
	}
	for _, key := range core.PersistedRetiredRoleKeys(ctx, env) {
		if strings.HasPrefix(key, "lane.") {
			// The list can name roles still in use: drop only the retired one.
			s.Warning(key + ": role 'sub-orchestrator' is retired; remove it from this list and keep the other roles")
			continue
		}
		s.Warning(key + ": role 'sub-orchestrator' is retired; drop this key")
	}
	for _, key := range core.PersistedOrchestratorModelKeys(ctx, env) {
		s.Warning(key + ": the orchestrator model position was used only by the retired role 'sub-orchestrator'; drop this key")
	}
	// SOH-633: an invalid worker.hooks_off value, or the checklist hook
	// turned off for an edit role.
	for _, w := range hooksOffWarnings(ctx, env) {
		s.Warning(w)
	}
	declared, warnings := doctorOwnProviders(ctx, env, cwd, s.accounts(ctx, env, cwd))
	for _, w := range warnings {
		s.Warning(w)
	}
	if declared && len(warnings) == 0 {
		s.Ok("own providers: no known trap")
	}
	// SOH-779 stage a: the same two models.json checks for every pi model
	// the effective config references.
	for _, w := range doctorPiModelsWarnings(ctx, env, cwd, s.accounts(ctx, env, cwd)) {
		s.Warning(w)
	}
	// A state dir inside the skill is a warn, not a probe: the pure path
	// resolver resolves it without creating anything, and the doctor goes on.
	// The former state dir waiting for the setup migration is the same: probing
	// would create the target, so the check says the dir is intentionally not
	// created and runs no MkdirAll (nowrite keeps today's branch). The ordinary
	// branch below resolves the configured state path without writing a Git
	// ignore file.
	if skill := core.StateInSkill(ctx, env, cwd); skill != "" {
		s.Warning(fmt.Sprintf("state dir: '%s' would be inside the soho skill ('%s'); run soho from the project's directory", core.StateRootPath(ctx, env, cwd), skill))
	} else if former, target, waiting := core.FormerStateWaiting(ctx, env, cwd); waiting && !core.Nowrite(env) {
		s.Ok(fmt.Sprintf("state dir not created: 'soho setup' moves %s to %s", former, target))
	} else {
		d := core.StateRootPath(ctx, env, cwd)
		if core.Nowrite(env) {
			if st, e := os.Stat(d); e != nil {
				if os.IsNotExist(e) {
					s.Ok("state dir absent (no-write mode, not created): " + d)
				} else {
					s.Warning("state dir not writable: " + d)
				}
			} else if st.IsDir() && isWritable(d) {
				s.Ok("state dir writable: " + d)
			} else {
				s.Warning("state dir not writable: " + d)
			}
		} else {
			if os.MkdirAll(d, 0777) == nil && isWritable(d) {
				s.Ok("state dir writable: " + d)
			} else {
				s.Warning("state dir not writable: " + d)
			}
		}
	}
	for _, layer := range ctx.Layers {
		if _, present := layer.Entries["family_check"]; present {
			s.Warning(fmt.Sprintf("config: family_check is retired (%s); delete the family_check line from %s", layer.Source, layer.File))
		}
	}
	if projectConfig := core.ProjectConfigFileUsed(env, cwd); projectConfig == "" {
		s.Ok("project config: none")
	} else {
		s.Ok("project config: " + projectConfig)
	}
	for _, w := range core.LegacyLeftovers(env, cwd, platform.Current()) {
		s.Warning(w)
	}
	layoutName := core.CfgDefault(ctx, "layout", env)
	if layoutName == "split" || layoutName == "tab" {
		s.Ok(fmt.Sprintf("config: layout=%s approvals=%s auto_approve=%s reuse_workers=%s multi_role=%s worker_context=%s", layoutName, core.Cfg(ctx, "approvals", "", env), core.CfgDefault(ctx, "auto_approve", env), core.CfgDefault(ctx, "reuse_workers", env), core.CfgDefault(ctx, "multi_role", env), core.Cfg(ctx, "worker_context", "", env)))
	} else {
		s.Warning(fmt.Sprintf("config: invalid layout '%s' (split|tab)", layoutName))
	}
	mr := core.CfgDefault(ctx, "multi_role", env)
	if mr != "on" && mr != "off" {
		s.Warning(fmt.Sprintf("config: multi_role='%s' is not on|off (cross-role reuse stays off until it is)", mr))
	}
	if hr := core.CfgDefault(ctx, "hooks_review", env); !core.HooksReviewModeOk(hr) {
		s.Warning(fmt.Sprintf("config: hooks_review='%s' is not trust|block (it applies as block)", hr))
	}
	trustCwdCheck(ctx, env, s)
	capRaw := core.Cfg(ctx, "split_max_panes", "4", env)
	cap := layout.SplitCap(ctx, env)
	pcsRaw := core.Cfg(ctx, "pane_columns", "", env)
	_, _, paneColumnsSet := layout.PaneColumns(ctx, env)
	capDisplay := strconv.Itoa(cap)
	if !decimal.MatchString(capRaw) {
		s.Warning(fmt.Sprintf("config: split_max_panes='%s' is not a number (using 4)", capRaw))
	} else if !paneColumnsSet && cap < 2 && core.TransportMode(ctx, env) != "hc" {
		s.Warning(fmt.Sprintf("config: split_max_panes=%d leaves no room next to the caller; every worker will overflow into herd tabs (set 2 or more)", cap))
	} else if paneColumnsSet {
		// The declared shape decides the cap: balance, last-column and new-column
		// leave the caller tab uncapped (shown as none); tab caps it at the
		// declared total (an explicit split_max_panes wins and shows the
		// number).
		if displayCap, unlimited := layout.SplitCapDeclared(ctx, env); unlimited {
			capDisplay = "none"
		} else {
			capDisplay = strconv.Itoa(displayCap)
		}
		// The raw pane_overflow shows, so an invalid value (read as
		// balance) is visible.
		columnsDisplay := pcsRaw
		if pcsRaw == "auto" {
			columnsDisplay += fmt.Sprintf(" pane_column_rows=%d", layout.PaneColumnRows(ctx, env))
		}
		s.Ok(fmt.Sprintf("config: split_max_panes=%s split_min_pane=%g pane_columns=%s pane_overflow=%s", capDisplay, layout.SplitMin(ctx, env), columnsDisplay, core.Cfg(ctx, "pane_overflow", layout.DefaultPaneOverflow, env)))
	} else {
		s.Ok(fmt.Sprintf("config: split_max_panes=%d split_min_pane=%g", cap, layout.SplitMin(ctx, env)))
	}
	if pcsRaw != "" && !paneColumnsSet {
		s.Warning(fmt.Sprintf("config: pane_columns='%s' must be auto or 1 to 6 comma-separated row counts from 1 to 9, like 1,2,3 (using the default grid)", pcsRaw))
	}
	rowsRaw := core.Cfg(ctx, "pane_column_rows", "3", env)
	if !core.ConfigValueOk("pane_column_rows", rowsRaw, env, cwd) {
		s.Warning(fmt.Sprintf("config: pane_column_rows='%s' must be a row count from 1 to 9 (using 3 with pane_columns=auto)", rowsRaw))
	}
	if paneColumnsSet {
		if core.CfgDefault(ctx, "layout", env) == "tab" {
			s.Warning("config: pane_columns has no effect with layout=tab")
		}
		if core.CfgDefault(ctx, "regrid", env) == "off" {
			s.Warning("config: pane_columns is set but regrid=off; workers are placed by split only, not in the declared columns")
		}
	}
	mwRaw := core.Cfg(ctx, "max_workers", "3", env)
	mw := core.MaxWorkers(ctx, env)
	if !decimal.MatchString(mwRaw) {
		s.Warning(fmt.Sprintf("config: max_workers='%s' is not a number (using 3)", mwRaw))
	} else if mw == "0" {
		s.Ok("config: max_workers=0 (no cap on live workers)")
	} else {
		s.Ok(fmt.Sprintf("config: max_workers=%s (orchestrator + %s workers)", mw, mw))
	}
	if core.LanesEnabled(ctx, env) {
		doctorLaneWarnings(ctx, env, cwd, s)
	} else {
		s.Ok("config: lanes=off (per-role reuse unchanged)")
	}
	// SOH-780: one warning per project-layer key of the settled families
	// that hides a user value, next to the lanes check it extends.
	doctorConfigOverrides(ctx, env, cwd, s)
	// SOH-860 stage b: one warning per worker.env key of the project and
	// user files the family refuses or mis-spells (worker_env.go).
	doctorWorkerEnv(ctx, env, s)
	doctorLoginShell(ctx, env, cwd, s)
	doctorProjectRoles(env, cwd, s)
	doctorOrphans(ctx, svc, env, cwd, s)
	doctorNativeOrphanChildren(ctx, svc, env, cwd, s)
	doctorHandoffOrchestrators(ctx, svc, env, cwd, s)
	doctorBackgroundBinding(ctx, env, cwd, s)
	doctorDoneOpen(ctx, svc, env, cwd, s)
	doctorCopiesDirAdvice(ctx, env, cwd, s)
	doctorCopySetupWarning(ctx, env, cwd, s)
	doctorCopiesPressure(ctx, env, cwd, s)
	doctorCopyProcesses(ctx, env, cwd, s)
	doctorLeftovers(ctx, env, cwd, s)
	doctorWorkerCwds(ctx, svc, env, cwd, s)
	doctorNativeParentless(ctx, svc, env, cwd, s)
	doctorDiscardedModels(ctx, env, cwd, s)
	doctorModelPairs(ctx, env, cwd, s)
	doctorLaneArgs(ctx, env, s)
	doctorContextWindow(ctx, env, s)
	doctorBackgroundPatterns(ctx, env, s)
	doctorApprovals(ctx, env, s)
	doctorMcp(ctx, env, s)
	piUsed := slices.Contains(used, "pi")
	// With lanes off, a configured Pi documenter can spawn with the role's
	// default mcp: none even when no other effective role uses Pi. Keep the
	// informational usedKinds list and its planner exclusion untouched.
	if !piUsed && !core.LanesEnabled(ctx, env) && doctorDocumenterUsesPi(ctx, env, cwd) {
		piUsed = true
	}
	if standalone && piUsed {
		doctorPiCapabilityWarning(env, cwd, s)
	}
	if kinds.GrokClaudeHooksRisk(env, platform.ProjectRoot(env, cwd)) == kinds.GrokHooksWarn {
		s.Warning(kinds.GrokClaudeHooksWarningText)
	}
	doctorCodexApprovalOverrides(ctx, env, cwd, s)
	doctorCodexNetwork(ctx, env, cwd, s)
	doctorAccountFolders(ctx, env, cwd, s)
	codexAccounts, _ := s.accounts(ctx, env, cwd).list("codex")
	for _, account := range codexAccounts {
		file := ""
		if !account.only {
			file = account.file("config.toml")
		}
		codexenv.DoctorCodexAccountPolicyWarnings(account.env, platform.Current(), file, s.Warning)
	}
	doctorFeedback(ctx, env, s)
	minRaw := core.Cfg(ctx, "split_min_pane", "0.18", env)
	if !regexp.MustCompile(`^0?\.[0-9]+$`).MatchString(minRaw) {
		s.Warning(fmt.Sprintf("config: split_min_pane='%s' must be a fraction like 0.18 (using 0.18)", minRaw))
	}
	hlm := core.Cfg(ctx, "herd_label_max", "16", env)
	if !decimal.MatchString(hlm) {
		s.Warning(fmt.Sprintf("config: herd_label_max='%s' is not a number (using 16)", hlm))
	} else {
		s.Ok(fmt.Sprintf("config: herd_label='%s' herd_label_max=%d", core.Cfg(ctx, "herd_label", "{roles}", env), layout.HerdLabelMax(ctx, env)))
	}
	// The three setup checks share one memoized local-setup decision;
	// each root is probed once because tracking runs several git commands.
	doctorSetupChecks(ctx, env, cwd, s, &doctorSetupMemo{})
	// SOH-781 stage b: warn when a VALIDATION.md command layer runs a
	// program the worker PATH does not carry (validation_path.go).
	doctorValidationPath(ctx, env, cwd, s)
	doctorLocalDB(env, s)
	doctorStackParts(ctx, env, cwd, s)
	doctorPeerInbound(ctx, svc, env, cwd, s)
	doctorFootprint(ctx, svc, env, cwd, s)
	doctorUpdateNotice(ctx, env, cwd, out)
	if standalone && inventory.CurrentMissingRegistration(env, cwd, ctx.User, svc) {
		s.Warning(inventory.MissingRegistrationAdvisory)
	}
	fmt.Fprintf(out, "first_run: %t\n%d ok, %d warning(s)\n", ProjectIsFirstRun(ctx, env, cwd), s.OK, s.Warn)
}

// doctorUpdateNotice is the passive update line (SOH-447): one line when the
// cached check says a newer release exists in the running build's channel. It
// never announces from a build that is not a release (there is no channel
// position to compare), never runs under SOHO_NOWRITE (the check caches to the
// state dir), honors update_check=off and SOHO_NO_UPDATE_CHECK=1, and is
// silent on every failure; the network bound is internal/update's 2 s.
func doctorUpdateNotice(ctx *core.Config, env platform.Env, cwd string, out io.Writer) {
	if env.Get("SOHO_NOWRITE") == "1" {
		return
	}
	if _, err := update.ParseVersion(BuildVersion); err != nil {
		return
	}
	if core.CfgDefault(ctx, "update_check", env) == "off" {
		return
	}
	if env.Get(update.EnvNoUpdateCheck) == "1" {
		return
	}
	state := doctorStateDirPath(ctx, env, cwd)
	if state == "" {
		return
	}
	tag, err := update.Notice(context.Background(), update.NoticeOptions{
		Current:  BuildVersion,
		StateDir: state,
		API:      env.Get(install.EnvReleasesAPI),
	})
	if err != nil || tag == "" {
		return
	}
	fmt.Fprintf(out, "update available: %s (soho update)\n", tag)
}

// doctorStateDirPath resolves the state dir only when it already exists and
// the state admission allows it (core.StateDirForRead), and never lets a
// refusal reach the doctor's own output. "" means the notice stays silent.
func doctorStateDirPath(ctx *core.Config, env platform.Env, cwd string) (dir string) {
	defer func() {
		if value := recover(); value != nil {
			if _, ok := value.(*platform.ExitError); !ok {
				panic(value)
			}
			dir = ""
		}
	}()
	return core.StateDirForRead(ctx, env, cwd)
}

func doctorSohoSkill(env platform.Env, s *Say) {
	dir, source := platform.SkillDirSourceOrEmpty(env)
	receipt := update.CompareHomeSkill(env, BuildVersion)
	// On a release build the receipt line replaces the legacy home-skill
	// lines (the ok line and the differs tail) for a skill resolved from
	// home: one line per condition, one warning for a stale skill. A dev
	// build (receipt skipped) and a skill resolved from elsewhere keep
	// the legacy lines unchanged.
	if source == "home" && dir == receipt.Dir && receipt.State != update.HomeSkillStateSkipped {
		printHomeSkillReceipt(receipt, s)
		return
	}
	if dir != "" {
		s.Ok(fmt.Sprintf("skill: %s (%s)", dir, source))
	}
	printHomeSkillReceipt(receipt, s)
	if dir == "" || source != "home" {
		return
	}
	same, err := skillassets.MatchesEmbedded(dir)
	if err != nil {
		s.Warning(fmt.Sprintf("skill: cannot read %s: %v", dir, err))
	} else if !same {
		if releaseSkillVersion.MatchString(BuildVersion) {
			s.Warning(fmt.Sprintf("skill: %s differs from the skill built into soho %s; update it with: npx -y skills add \"djalmajr/soho#%s\" --global --skill soho -y", dir, BuildVersion, BuildVersion))
		} else {
			s.Warning(fmt.Sprintf("skill: %s differs from the skill of this build", dir))
		}
	}
}

// doctorStackParts prints one line per part of the stack whose state is
// mixed: the marked block and the hooks of the selected target (canonical
// or local) differ from the current setup text. It uses the same target
// decision and the same row functions as `soho update --plan`: a local
// project never warns about the canonical files local setup does not own.
// The skill and the update-available line keep their own checks and lines;
// a missing block target is the existing checkSetup's business, not this
// one's, while a missing hooks file counts as a difference because the
// refresh writes it.
func doctorStackParts(_ *core.Config, env platform.Env, cwd string, s *Say) {
	target := setupcmd.RefreshTargetFor(env, cwd)
	blockPart := update.MarkedBlockPartFor(target.Dest, target.Ctx, env)
	switch blockPart.State {
	case update.StateDiffers:
		s.Warning(fmt.Sprintf("marked block differs from the current setup text: %s", blockPart.Detail))
	case update.StateRefused:
		s.Warning(fmt.Sprintf("marked block unreadable or unpaired: %s", blockPart.Detail))
	}
	hooksPart := update.HooksPartFor(env, target.Root, target.Local, target.Cache)
	switch hooksPart.State {
	case update.StateDiffers:
		s.Warning(fmt.Sprintf("hooks differ from the current setup text: %s", hooksPart.Detail))
	case update.StateRefused:
		s.Warning(fmt.Sprintf("hooks unreadable or unpaired: %s", hooksPart.Detail))
	}
}

// doctorHcTransport is the transport=hc doctor check (DJA-603 stage 2a):
// it runs the hc capability probe and prints exactly one line for the
// outcome it reaches, plus the experimental warning in every case. As of
// DJA-604 2b-4 status, wait, spawn, dispatch and release run through hc.
func doctorHcTransport(env platform.Env, s *Say) {
	probe := hc.Probe(context.Background(), env)
	var hcErr *hc.Error
	switch {
	case errors.Is(probe.Err, hc.ErrNotInstalled):
		s.Warning("transport=hc but the hc CLI is not in PATH")
	case errors.As(probe.Err, &hcErr) && hcErr.Kind == "unsupported_generation":
		s.Warning(fmt.Sprintf("hc core speaks another protocol generation (%s); this soho speaks generation 1", hcErr.Hint))
	case probe.Version != "" && !probe.VersionOK:
		s.Warning(fmt.Sprintf("hc %s is older than %s, the oldest version this soho supports with transport=hc: update hc", probe.Version, hc.MinVersion))
	case probe.Err != nil:
		// A decoded error carries its kind ("" when the stderr was not the
		// error JSON or the step failed to parse); the line keeps the
		// format readable without inventing a kind.
		kind, message := "", ""
		if errors.As(probe.Err, &hcErr) {
			kind = hcErr.Kind
			message = hcErr.Message
			if hcErr.Hint != "" {
				message += " (" + hcErr.Hint + ")"
			}
		} else {
			message = probe.Err.Error()
		}
		line := "hc core unavailable: "
		if kind != "" {
			line += kind + ": "
		}
		s.Warning(line + message)
	default:
		s.Ok(fmt.Sprintf("hc %s, core %s running, protocol generation 1", probe.Version, probe.CoreName))
	}
	s.Warning("transport=hc is experimental: status, wait, spawn, dispatch and release run through hc")
}

// openCodeTabsVerifiedVersion is the opencode release the
// OPENCODE_CLI_CONFIG_CONTENT tabs-off mechanism was verified on (2.4.5,
// confirmed against the installed binary); an older build may ignore the
// variable the Core launch injects, so the doctor treats it as risk when
// the user's cli.json does not turn the TUI tabs off itself.
const openCodeTabsVerifiedVersion = "2.4.5"

// doctorOpenCodeTabs warns when a managed Core worker may leave TUI tabs:
// the transport is hc, a role in use carries the opencode kind and the
// executable is in PATH (the same criteria the kind checks above apply:
// usedKinds and FindExecutable), the user's opencode cli.json does not set
// the TUI tabs mode off itself, and the installed opencode predates
// openCodeTabsVerifiedVersion or its version cannot be read (an unknown
// version may mean the OPENCODE_CLI_CONFIG_CONTENT the Core launch injects
// is ignored). The warning is one line naming the version (or "unknown"),
// the effective tabs mode and the cli.json path to set. The check reads the
// cli.json and runs 'opencode --version' through the shared kinds probe; it
// writes nothing to the cli.json or any other user file.
func doctorOpenCodeTabs(ctx *core.Config, env platform.Env, used []string, s *Say) {
	if core.TransportMode(ctx, env) != "hc" {
		return
	}
	opencodeUsed := false
	for _, kind := range used {
		if kind == "opencode" {
			opencodeUsed = true
			break
		}
	}
	if !opencodeUsed {
		return
	}
	if _, ok := platform.FindExecutable(kindExe("opencode"), env, platform.Current()); !ok {
		return
	}
	xdg := env.Get("XDG_CONFIG_HOME")
	if xdg == "" {
		xdg = filepath.Join(platform.HomeDir(platform.Current(), env), ".config")
	}
	cliPath := filepath.Join(xdg, "opencode", "cli.json")
	mode := openCodeTabsMode(cliPath)
	if mode == "off" {
		return
	}
	version, _ := kinds.ProbeOpenCodeVersion(env, kinds.OpenCodeVersionProbeTimeoutMs)
	if version != "" && openCodeTabsVersionAtLeast(version, openCodeTabsVerifiedVersion) {
		return
	}
	shown := version
	if shown == "" {
		shown = "unknown"
	}
	s.Warning(fmt.Sprintf(`opencode %s may ignore OPENCODE_CLI_CONFIG_CONTENT (verified from %s) and cli.json tabs.mode is %s: workers on Core may leave TUI tabs; upgrade opencode or set {"tabs":{"mode":"off"}} in %s`, shown, openCodeTabsVerifiedVersion, mode, cliPath))
}

// openCodeTabsMode reads the user's opencode cli.json and returns the
// effective TUI tabs mode. opencode validates the document against its
// cli.json schema, so every known tabs field must carry a value the schema
// admits — mode the string auto, on or off, enabled a boolean — or the whole
// document invalidates and the effective mode falls to the schema default,
// auto: a valid mode does not mask an invalid enabled. When both known
// fields are valid, mode wins; the legacy tabs.enabled boolean reads as "on"
// or "off" only when the mode key is absent. Unknown tabs fields change
// nothing. An absent file, an unreadable one, a document that is not a JSON
// object, a missing tabs object or no known field at all also read as auto.
// It writes nothing.
func openCodeTabsMode(path string) string {
	data, err := os.ReadFile(path)
	if err != nil {
		return "auto"
	}
	var root map[string]any
	if err := json.Unmarshal(data, &root); err != nil {
		return "auto"
	}
	tabs, ok := root["tabs"].(map[string]any)
	if !ok {
		return "auto"
	}
	modeValue, hasMode := tabs["mode"]
	enabledValue, hasEnabled := tabs["enabled"]
	mode, isModeString := modeValue.(string)
	if hasMode && (!isModeString || (mode != "auto" && mode != "on" && mode != "off")) {
		return "auto"
	}
	enabled, isEnabledBool := enabledValue.(bool)
	if hasEnabled && !isEnabledBool {
		return "auto"
	}
	if hasMode {
		return mode
	}
	if hasEnabled {
		if enabled {
			return "on"
		}
		return "off"
	}
	return "auto"
}

// openCodeTabsVersionAtLeast reports whether the dotted version is at least
// min, element by element, missing elements counting as 0 (the same
// semantics the hc probe applies to its own version floor).
func openCodeTabsVersionAtLeast(version, min string) bool {
	a := strings.Split(version, ".")
	b := strings.Split(min, ".")
	for i := 0; i < len(a) || i < len(b); i++ {
		var av, bv int
		if i < len(a) {
			av, _ = strconv.Atoi(a[i])
		}
		if i < len(b) {
			bv, _ = strconv.Atoi(b[i])
		}
		if av != bv {
			return av > bv
		}
	}
	return true
}

// doctorFootprint warns when the team's total on-disk footprint (the
// registered copies on disk plus the state dir plus the workspace
// scratch, measured read-only) is at or above footprint_warn_gb (1 GB =
// 1024^3 bytes). With the limit at 0 or unreadable, nothing is measured
// or printed; outside a Herdr workspace there is no team footprint to
// measure, and the check stays silent.
func doctorFootprint(ctx *core.Config, svc transport.Services, env platform.Env, cwd string, s *Say) {
	workspaceID := svc.Runtime.Caller().WorkspaceID
	if workspaceID == "" {
		return
	}
	raw := core.Cfg(ctx, "footprint_warn_gb", "5", env)
	limit, err := strconv.ParseInt(raw, 10, 64)
	if err != nil || limit <= 0 {
		return
	}
	fp := core.MeasureFootprint(filepath.Join(core.StateRootPath(ctx, env, cwd), workspaceID), workspaceID, env)
	if line := doctorFootprintLine(fp, raw); line != "" {
		s.Warning(line)
	}
}

// doctorFootprintLine is the exact warning (or "" when it is not due):
// the limit must be above 0 and the total at or above it.
func doctorFootprintLine(fp *core.Footprint, raw string) string {
	limit, err := strconv.ParseInt(raw, 10, 64)
	if err != nil || !core.FootprintLimitReached(fp.Total, limit) {
		return ""
	}
	return "footprint: " + core.FootprintDiskText(fp) + " is at or above footprint_warn_gb=" + raw + "; run 'soho gc' or release idle workers with --close. This logical size can be much larger than physical space with clones and hard links."
}

// herdrContextCheck verifies the context HERDR_ENV=1 claims: the inherited
// pane id must be a live pane of the caller's workspace, or the current pane
// must resolve with the same argv core.WorkspaceID uses.
func herdrContextCheck(svc transport.Services, s *Say) {
	if pane := svc.Runtime.Caller().PaneID; pane != "" {
		rep := svc.Legacy.PaneGetRaw(context.Background(), transport.Target{ID: pane}, transport.Call{Timeout: herdr.Timeout})
		r := rep.Process
		if r.NotFound || r.Status == nil || *r.Status != 0 {
			s.Warning(fmt.Sprintf("Herdr context invalid: HERDR_PANE_ID=%s is not a live pane (%s)", pane, herdrCause("pane get", r)))
			return
		}
		ws := svc.Runtime.Caller().WorkspaceID
		if ws == "" {
			s.Ok("inside Herdr (HERDR_ENV=1)")
			return
		}
		paneWs := paneWorkspaceID(r.Stdout)
		if paneWs == ws {
			s.Ok("inside Herdr (HERDR_ENV=1)")
			return
		}
		s.Warning(fmt.Sprintf("Herdr context invalid: pane %s belongs to workspace '%s', not HERDR_WORKSPACE_ID '%s'", pane, paneWs, ws))
		return
	}
	rep := svc.Legacy.PaneCurrentRaw(context.Background(), transport.Call{Timeout: herdr.Timeout})
	r := rep.Process
	if !r.NotFound && r.Status != nil && *r.Status == 0 {
		s.Ok("inside Herdr (HERDR_ENV=1)")
		return
	}
	s.Warning(fmt.Sprintf("Herdr context invalid: HERDR_PANE_ID is unset and herdr pane current failed (%s)", herdrCause("pane current", r)))
}

// paneWorkspaceID reads result.pane.workspace_id from a herdr pane payload,
// the same navigation core.WorkspaceID applies to the pane current result.
func paneWorkspaceID(stdout string) string {
	v, err := jsonjs.Parse([]byte(stdout))
	if err != nil {
		return ""
	}
	root, ok := v.(*jsonjs.Object)
	if !ok {
		return ""
	}
	result, _ := root.Get("result")
	resultObject, ok := result.(*jsonjs.Object)
	if !ok {
		return ""
	}
	pane, _ := resultObject.Get("pane")
	paneObject, ok := pane.(*jsonjs.Object)
	if !ok {
		return ""
	}
	id, ok := paneObject.Get("workspace_id")
	if !ok || id == nil || id == false {
		return ""
	}
	if s, ok := id.(string); ok {
		return s
	}
	return fmt.Sprint(id)
}

// herdrCause extracts the same short failure cause internal/herdr derives
// from a failed herdr call: the structured error code and message when the
// output carries one, the sanitized raw output otherwise, and a fallback
// with the exit code when there is nothing to read.
func herdrCause(what string, r transport.ProcessResult) string {
	if r.NotFound {
		return "herdr CLI not found in PATH"
	}
	if r.TimedOut || r.Error == "ETIMEDOUT" {
		return fmt.Sprintf("herdr %s timed out after 30s", what)
	}
	fallback := fmt.Sprintf("herdr %s failed (exit %d)", what, herdrExitCode(r))
	raw := r.Stderr
	if raw == "" {
		raw = r.Stdout
	}
	if code, message := herdrErrorInfo(raw); code != "" {
		if cause := textutil.SanitizeCause(code + ": " + message); cause != "" {
			return cause
		}
	}
	if raw == "" {
		return fallback
	}
	if cause := textutil.SanitizeCause(raw); cause != "" {
		return cause
	}
	return fallback
}

func herdrExitCode(r transport.ProcessResult) int {
	if r.Status != nil {
		return *r.Status
	}
	if r.Signal != "" {
		return 128
	}
	return 1
}

// replyRunResult mirrors one transport raw reply into the platform result
// shape the codexenv diagnose reads (status, stdout, stderr, lookup and
// timeout): the diagnose's own exit-status judgment is unchanged (DJA-596).
func replyRunResult(stdout string, p transport.ProcessResult) platform.RunResult {
	return platform.RunResult{NotFound: p.NotFound, Status: p.Status, Stdout: stdout, Stderr: p.Stderr, TimedOut: p.TimedOut, Error: p.Error}
}

func herdrErrorInfo(raw string) (string, string) {
	v, err := jsonjs.Parse([]byte(raw))
	if err != nil {
		return "", ""
	}
	root, ok := v.(*jsonjs.Object)
	if !ok {
		return "", ""
	}
	errValue, _ := root.Get("error")
	errObject, ok := errValue.(*jsonjs.Object)
	if !ok {
		return "", ""
	}
	code, _ := errObject.Get("code")
	if code == nil || code == false {
		return "", ""
	}
	message, _ := errObject.Get("message")
	return herdrCauseString(code), herdrCauseString(message)
}

func herdrCauseString(value any) string {
	if value == false {
		return ""
	}
	switch v := value.(type) {
	case string:
		return v
	case nil:
		return ""
	case bool:
		return "true"
	default:
		return jsonjs.Stringify(v)
	}
}

func kindExe(k string) string {
	switch k {
	case "codex":
		return "codex"
	case "claude":
		return "claude"
	case "grok":
		return "grok"
	case "agy":
		return "agy"
	case "pi":
		return "pi"
	case "opencode":
		return "opencode"
	}
	return k
}
func usedKinds(ctx *core.Config, env platform.Env, cwd string) []string {
	set := map[string]bool{}
	if core.LanesEnabled(ctx, env) {
		for _, lane := range core.LaneNames(ctx, env) {
			for _, role := range doctorLaneRoles(core.LaneRolesCSV(ctx, lane, env)) {
				if role == "planner" {
					continue
				}
				res := core.ResolveRoleSettings(role, ctx, env, cwd, core.RoleFlags{})
				if res.Kind != "" {
					set[res.Kind] = true
				}
			}
		}
	} else {
		seen := map[string]bool{}
		for _, d := range core.RoleDirs(env, cwd) {
			entries, _ := os.ReadDir(d)
			for _, entry := range entries {
				n := strings.TrimSuffix(entry.Name(), ".md")
				if entry.IsDir() || !strings.HasSuffix(entry.Name(), ".md") || strings.HasSuffix(entry.Name(), ".append.md") || seen[n] || n == "documenter" || n == "planner" {
					continue
				}
				seen[n] = true
				if v := core.ResolveRoleSettings(n, ctx, env, cwd, core.RoleFlags{}).Kind; v != "" {
					set[v] = true
				}
			}
		}
	}
	out := make([]string, 0, len(set))
	for k := range set {
		out = append(out, k)
	}
	textutil.SortUTF16(out)
	return out
}

// doctorDocumenterUsesPi reports whether the documenter resolves to pi
// with lanes off, through the same effective-kind resolution spawn uses
// (a distributed frontmatter kind yields to lane.build.kind, SOH-507).
func doctorDocumenterUsesPi(ctx *core.Config, env platform.Env, cwd string) bool {
	return core.ResolveRoleSettings("documenter", ctx, env, cwd, core.RoleFlags{}).Kind == "pi"
}

func doctorCanRepairPreset(dest, where string, env platform.Env, cwd string) bool {
	selected := core.LoadConfigThrough(env, cwd, where)
	return core.IsPresetLaneSignature(core.FileLaneSignature(dest), core.PaneMode(&selected, nil))
}

func doctorLaneWarnings(ctx *core.Config, env platform.Env, cwd string, s *Say) {
	src := core.CfgSource(ctx, "panes", env)
	p := core.CfgDefault(ctx, "panes", env)
	if v := core.CfgDefault(ctx, "lanes", env); v != "on" && v != "off" {
		s.Warning(fmt.Sprintf("config: lanes='%s' is not on|off", v))
	}
	entry := entryScript(env)
	eff := core.EffectiveLaneSignature(ctx, env)
	custom := !core.IsPresetLaneSignature(eff, core.PaneMode(ctx, env))
	// Native Core workers have no panel: the pane-count advice (ask for 2, 3
	// or 4 panes) and the split_max_panes alignment below are legacy-TUI
	// layout advice and stay off with transport=hc.
	native := core.TransportMode(ctx, env) == "hc"
	if native {
		// no pane-count line on native Core
	} else if p == "2" || p == "3" || p == "4" {
		if src == "defaults" || src == "builtin" {
			message := fmt.Sprintf("config: panes is not set in the project or user file (default %s).", p)
			if doctorCanRepairPreset(core.ConfigFileFor("project", env, cwd), "project", env, cwd) {
				message += fmt.Sprintf(" Ask the user for 2, 3 or 4 panes, then run '%s doctor --fix --panes <n>' with their answer.", entry)
			}
			s.Warning(message)
		} else {
			s.Ok(fmt.Sprintf("config: panes=%s (%s)", p, src))
		}
	} else {
		message := fmt.Sprintf("config: panes='%s' is not 2, 3 or 4.", p)
		if command := core.PresetRepairCommand(ctx, src); !custom && command != "" {
			message += fmt.Sprintf(" Use '%s' for the %s preset.", command, src)
		}
		s.Warning(message)
	}
	mode := core.Cfg(ctx, "pane_mode", "strict", env)
	if mode == "strict" {
		s.Ok(fmt.Sprintf("config: pane_mode=strict (%s panels before on-demand work)", core.PanesValue(ctx, env)))
	} else if mode == "flex" {
		s.Ok(fmt.Sprintf("config: pane_mode=flex (+%d temporary panel for %s)", core.FlexExtra(ctx, env), core.Cfg(ctx, "flex_roles", "reviewer,documenter", env)))
	} else {
		s.Warning(fmt.Sprintf("config: pane_mode='%s' is not strict|flex", mode))
	}
	unknown, dups, mixed := "", "", ""
	seen := map[string]bool{}
	for _, lane := range core.LaneNames(ctx, env) {
		roles := core.LaneRolesCSV(ctx, lane, env)
		edit, review := false, false
		for _, r := range doctorLaneRoles(roles) {
			if core.RoleFile(r, env, cwd) == "" {
				unknown += " " + lane + ":" + r
			}
			if seen[r] {
				dups += " " + r
			}
			seen[r] = true
			edit = edit || core.RoleIsEdit(r, env, cwd)
			review = review || core.IsReviewRole(r)
			if r == "planner" && custom {
				s.Warning(fmt.Sprintf("lanes: '%s' includes planner. The orchestrator is the planner and opens no pane; remove it from the lane.", lane))
			}
		}
		if edit && review {
			mixed += " " + lane
		}
		doctorRoleOverrides(lane, doctorLaneRoles(roles), ctx, env, cwd, s)
	}
	if unknown != "" {
		s.Warning("lanes: unknown roles:" + unknown + ". Use a role from 'roles', or remove it.")
	} else {
		s.Ok("lanes: every role is known")
	}
	if dups != "" {
		s.Warning("lanes: roles in more than one lane:" + dups + ". Keep each role in one lane.")
	} else {
		s.Ok("lanes: no role is in two lanes")
	}
	if mixed != "" {
		s.Warning("lanes:" + mixed + " mix an edit role with a review role (a session must not review code it wrote). Split them the way panes=4 separates builders from reviewers.")
	} else {
		s.Ok("lanes: edit and review roles are separated")
	}
	// SOH-559: no baseline-presence diagnostic. A role the operator omitted
	// from every custom group is a choice, not an invalid configuration: the
	// lane-entry checks above (unknown, duplicate, mixed roles) decide what
	// doctor warns about, and spawn/dispatch admission refuses the omitted
	// role where it matters.
	legacyKeys := map[string]bool{}
	for _, warning := range core.LegacyPresetGroupWarnings(ctx, env, "") {
		s.Warning(warning.Message)
		legacyKeys[warning.Key] = true
	}
	for _, preset := range []string{"4", "3"} {
		signature := core.LegacyPresetSignature(preset)
		if eff == signature {
			names := make([]string, 0, strings.Count(signature, "\n")+1)
			for _, line := range strings.Split(signature, "\n") {
				name, _, _ := strings.Cut(line, "=")
				names = append(names, name)
			}
			s.Warning(fmt.Sprintf("lanes: the lanes come from an old preset (%s).", strings.Join(names, ", ")))
			break
		}
	}
	knownLanes := map[string]bool{}
	lanesForOrphans := core.LaneNames(ctx, env)
	for _, lane := range lanesForOrphans {
		knownLanes[lane] = true
	}
	orphanKeys := append([]string(nil), ctx.Order...)
	textutil.SortUTF16(orphanKeys)
	for _, key := range orphanKeys {
		if !strings.HasPrefix(key, "lane_") || legacyKeys[key] {
			continue
		}
		rest := strings.TrimPrefix(key, "lane_")
		attr := ""
		for _, candidate := range []string{"roles", "kind", "model", "models", "effort", "approvals", "panes", "args", "mcp"} {
			if strings.HasSuffix(rest, "_"+candidate) {
				attr = candidate
				break
			}
		}
		if attr == "" {
			continue
		}
		lane := strings.TrimSuffix(rest, "_"+attr)
		value := core.Cfg(ctx, key, "", env)
		if value == "" || knownLanes[lane] || (!core.CustomLanesPresent(ctx, env) && lane == "reviewers") {
			continue
		}
		source := core.CfgSource(ctx, key, env)
		message := fmt.Sprintf("config: lane.%s.%s=%s (%s) sets a lane that does not exist (lanes: %s).", lane, attr, textutil.QuoteControls(value), source, strings.Join(lanesForOrphans, " "))
		if command := core.PresetRepairCommand(ctx, source); command != "" && !slices.Contains(core.PresetLaneNamesFor("4", "strict"), lane) {
			message += " '" + command + "' removes the old key."
		}
		s.Warning(message)
	}
	lanes := core.LaneNames(ctx, env)
	caps := []string{}
	sum := 0
	full := 0
	for _, l := range lanes {
		c := core.LaneCapacity(ctx, l, env)
		full += c
		caps = append(caps, fmt.Sprintf("%s=%d", l, c))
		if !core.LaneOnDemand(ctx, l, env) {
			sum += c
		}
	}
	if mode == "flex" {
		full += core.FlexExtra(ctx, env)
	}
	mw := core.Cfg(ctx, "max_workers", "3", env)
	limit, err := strconv.Atoi(core.MaxWorkers(ctx, env))
	if err == nil && limit == 0 {
		s.Ok("config: max_workers=0 (no cap on live workers)")
	} else if core.ConfigExplicit(ctx, "max_workers", env) && (err != nil || limit < sum || limit > full) {
		source := core.CfgSource(ctx, "max_workers", env)
		advice := fmt.Sprintf("Set max_workers=%d in the %s layer (soho config set max_workers %d).", full, source, full)
		switch source {
		case "user":
			advice = fmt.Sprintf("Set max_workers=%d in the user layer (soho config set max_workers %d --user).", full, full)
		case "session":
			for _, layer := range ctx.Layers {
				if layer.Source == "session" {
					advice = fmt.Sprintf("set max_workers=%d in %s.", full, layer.File)
					break
				}
			}
		case "env":
			advice = fmt.Sprintf("SOHO_MAX_WORKERS=%s overrides the files: set it to %d.", mw, full)
		}
		s.Warning(fmt.Sprintf("config: max_workers=%s but the lanes hold %d always-open to %d total workers (%s). %s", mw, sum, full, strings.Join(caps, " "), advice))
	} else if limit < full {
		if mode == "flex" && core.FlexExtra(ctx, env) > 0 {
			fmt.Fprintf(s.Out, "note   config: max_workers=%d allows creating a new worker in an on-demand lane or a temporary flex worker only when a slot is free; spawn refuses creation when the limit is reached\n", limit)
		} else {
			fmt.Fprintf(s.Out, "note   config: max_workers=%d allows creating a new worker in an on-demand lane only when a slot is free; spawn refuses creation when the limit is reached\n", limit)
		}
	} else {
		s.Ok(fmt.Sprintf("config: max_workers=%s matches the lanes (%s)", core.MaxWorkers(ctx, env), strings.Join(caps, " ")))
	}
	if !native && core.ConfigExplicit(ctx, "split_max_panes", env) {
		sp := core.Cfg(ctx, "split_max_panes", "", env)
		n, e := strconv.Atoi(sp)
		mw, _ := strconv.Atoi(core.MaxWorkers(ctx, env))
		ref := 1 + mw
		if mw == 0 {
			ref, _ = strconv.Atoi(core.PanesValue(ctx, env))
			if mode == "flex" {
				ref += core.FlexExtra(ctx, env)
			}
		}
		if e == nil && n > ref {
			message := fmt.Sprintf("config: split_max_panes=%s is greater than 1 + max_workers=%d. Set split_max_panes=%d.", sp, mw, ref)
			if command := core.PresetRepairCommand(ctx, core.CfgSource(ctx, "split_max_panes", env)); !custom && command != "" {
				message += " '" + command + "' aligns it."
			}
			s.Warning(message)
		}
		if core.LanesEnabled(ctx, env) && e == nil && n < ref {
			s.Warning(fmt.Sprintf("config: split_max_panes=%s leaves no room for the whole team (1 + max_workers=%d); the last workers will open in a herd tab. Remove split_max_panes or set %d.", sp, mw, ref))
		}
	}
	plannerKeys := make([]string, 0, len(ctx.Entries))
	for key := range ctx.Entries {
		if strings.HasPrefix(key, "role_planner_") {
			plannerKeys = append(plannerKeys, key)
		}
	}
	textutil.SortUTF16(plannerKeys)
	for _, key := range plannerKeys {
		source := core.CfgSource(ctx, key, env)
		if source == "user" || source == "project" || source == "env" || source == "session" {
			message := fmt.Sprintf("config: %s is set (%s) but the planner is the orchestrator and opens no pane. Remove it.", key, source)
			if command := core.PresetRepairCommand(ctx, source); command != "" && strings.HasPrefix(ctx.Entries[key].Original, "role.planner.") {
				message += " '" + command + "' removes it."
			}
			s.Warning(message)
		}
	}
}

// doctorOrphans reports one warn per live lane-worker pane that has already
// left the roster, with the command to close it. Outside a Herdr pane
// (HERDR_ENV != 1) there is no live-agent context to check; a failing herdr
// call is swallowed and the doctor keeps going, like its other herdr probes.
func doctorOrphans(ctx *core.Config, svc transport.Services, env platform.Env, cwd string, s *Say) {
	if !svc.Runtime.Caller().Inside {
		return
	}
	var orphans []core.Orphan
	func() {
		defer func() {
			if value := recover(); value != nil {
				if _, ok := value.(*platform.ExitError); !ok {
					panic(value)
				}
			}
		}()
		// The roster and released-pane registry reads are diagnostic-only:
		// keep them off the Git ignore write path without changing the
		// invocation's environment or the live agent listing.
		readEnv := env.Clone()
		readEnv["SOHO_NOWRITE"] = "1"
		orphans = core.OrphansWithServices(ctx, readEnv, cwd, svc)
	}()
	for _, orphan := range orphans {
		state := orphan.State
		if state == "" {
			state = "null"
		}
		s.Warning(fmt.Sprintf("orphan pane: '%s' (%s, %s) is not in the roster; close it with: soho release %s --close", orphan.Name, orphan.Pane, state, orphan.Name))
	}
}

func doctorProjectRoles(env platform.Env, cwd string, s *Say) {
	root := platform.ProjectRoot(env, cwd)
	if _, err := os.Lstat(filepath.Join(root, ".agents", "herdr-roles")); err == nil {
		s.Warning(".agents/herdr-roles/ is the old project roles directory; run soho setup --roles to move it to .agents/soho-roles/")
	}
	project := filepath.Join(root, ".agents", "soho-roles")
	entries, _ := os.ReadDir(project)
	for _, entry := range entries {
		if entry.IsDir() || !strings.HasSuffix(entry.Name(), ".md") {
			continue
		}
		path := filepath.Join(project, entry.Name())
		if strings.HasSuffix(entry.Name(), ".append.md") {
			body, err := os.ReadFile(path)
			if err == nil && strings.Split(strings.ReplaceAll(string(body), "\r\n", "\n"), "\n")[0] == "---" {
				s.Warning("project role append " + entry.Name() + " has frontmatter; it is ignored and only the body is appended")
			}
			role := strings.TrimSuffix(entry.Name(), ".append.md")
			if isFile(filepath.Join(project, role+".md")) {
				s.Warning("project role " + role + " has both an override and an append; the pair is redundant")
			}
			continue
		}
		role := strings.TrimSuffix(entry.Name(), ".md")
		skill := filepath.Join(platform.SkillDir(env), "roles", role+".md")
		skillInfo, err := os.Stat(skill)
		if err != nil {
			continue
		}
		projectInfo, err := os.Stat(path)
		if err != nil {
			continue
		}
		projectBody, pe := os.ReadFile(path)
		skillBody, se := os.ReadFile(skill)
		if pe != nil || se != nil || bytes.Equal(projectBody, skillBody) {
			continue
		}
		current := fmt.Sprintf("%x", sha256.Sum256(skillBody))[:12]
		basedOn := core.FmGet(path, "based_on")
		switch {
		case basedOn != "" && !validRoleBasedOn(basedOn):
			s.Warning(fmt.Sprintf("project role %s has malformed based_on %q in its frontmatter; expected 12 lowercase hex characters (the first 12 hex characters of the skill role's SHA-256)", role, basedOn))
		case basedOn != "" && basedOn == current:
			continue
		case basedOn != "":
			s.Warning(fmt.Sprintf("project role %s was reviewed against skill role %s, and the skill's role is now %s; compare with %s and update based_on", role, basedOn, current, skill))
			continue
		}
		if !projectInfo.ModTime().Before(skillInfo.ModTime()) {
			continue
		}
		s.Warning(fmt.Sprintf("project role %s overrides the skill's and is older than it (%s < %s); diff them or move your additions to .agents/soho-roles/%s.append.md, or record based_on: %s in its frontmatter to keep it on purpose", role, projectInfo.ModTime().UTC().Format(time.RFC3339), skillInfo.ModTime().UTC().Format(time.RFC3339), role, current))
	}
}

func validRoleBasedOn(value string) bool {
	if len(value) != 12 {
		return false
	}
	for _, c := range value {
		if (c < '0' || c > '9') && (c < 'a' || c > 'f') {
			return false
		}
	}
	return true
}

func doctorDiscardedModels(ctx *core.Config, env platform.Env, cwd string, s *Say) {
	for _, warning := range core.ModelShadowWarnings(ctx, env) {
		s.Warning(warning)
	}
	for _, role := range doctorModelRoles(ctx, env, cwd) {
		if core.LanesEnabled(ctx, env) && core.LaneOfRole(ctx, role, env) != "" {
			res := core.ResolveRoleSettings(role, ctx, env, cwd, core.RoleFlags{})
			if res.DiscardedFrontmatterModel != "" {
				s.Warning(fmt.Sprintf("config: role file model '%s' of '%s' is ignored: effective kind %s from %s differs from its frontmatter kind", res.DiscardedFrontmatterModel, role, res.Kind, res.KindFrom))
			}
			continue
		}
		prefix := "role_" + strings.ReplaceAll(role, "-", "_") + "_"
		kk, mk := prefix+"kind", prefix+"model"
		kind, model := core.Cfg(ctx, kk, "", env), core.Cfg(ctx, mk, "", env)
		if kind == "" {
			continue
		}
		modelWins := model != "" && core.CfgLayerRank(ctx, mk, env) >= core.CfgLayerRank(ctx, kk, env)
		if model != "" && !modelWins {
			s.Warning(fmt.Sprintf("config: role.%s.model=%s (%s) is ignored: role.%s.kind=%s comes from a higher layer (%s) without a model", role, model, core.CfgSource(ctx, mk, env), role, kind, core.CfgSource(ctx, kk, env)))
		}
		if front := core.FmGet(core.RoleFile(role, env, cwd), "model"); front != "" && !modelWins {
			s.Warning(fmt.Sprintf("config: role file model '%s' of '%s' is ignored: role.%s.kind=%s comes from a higher layer (%s)", front, role, role, kind, core.CfgSource(ctx, kk, env)))
		}
	}
}

func sourceLayer(from string) string {
	if i := strings.LastIndex(from, "("); i >= 0 && strings.HasSuffix(from, ")") {
		return from[i+1 : len(from)-1]
	}
	return from
}
func unresolvedModel(kind, spec string, env platform.Env) bool {
	unresolved := false
	_, err := kinds.ResolveModel(kind, spec, "", env, func(message string) {
		if message == fmt.Sprintf("no %s model matches '%s'; passing it through unchanged", kind, spec) {
			unresolved = true
		}
	})
	return unresolved || err != nil
}

func doctorModelRoles(ctx *core.Config, env platform.Env, cwd string) []string {
	seen := map[string]bool{"planner": true}
	var roles []string
	add := func(role string) {
		if !seen[role] {
			roles = append(roles, role)
			seen[role] = true
		}
	}
	if core.LanesEnabled(ctx, env) {
		for _, lane := range core.LaneNames(ctx, env) {
			for _, role := range doctorLaneRoles(core.LaneRolesCSV(ctx, lane, env)) {
				add(role)
			}
		}
	}
	for _, dir := range core.RoleDirs(env, cwd) {
		entries, _ := os.ReadDir(dir)
		for _, entry := range entries {
			if !entry.IsDir() && strings.HasSuffix(entry.Name(), ".md") && !strings.HasSuffix(entry.Name(), ".append.md") {
				add(strings.TrimSuffix(entry.Name(), ".md"))
			}
		}
	}
	return roles
}

func doctorModelPairs(ctx *core.Config, env platform.Env, cwd string, s *Say) {
	configured := s.accounts(ctx, env, cwd).configured
	for _, role := range doctorModelRoles(ctx, env, cwd) {
		res := core.ResolveRoleSettings(role, ctx, env, cwd, core.RoleFlags{})
		if res.Kind == "" || res.ModelSpec == "" {
			continue
		}
		// The catalog of the account the role's worker gets (SOH-981).
		// The other kinds share one model list per kind.
		catalogEnv := env
		if res.Kind == "codex" {
			account := configured.Of(res.Kind, roleConfigDir(res, ctx, env))
			if account.Unusable != "" {
				continue // doctorAccountFolders has its line
			}
			catalogEnv = account.Env
		}
		specs := res.LaneModels
		if len(specs) == 0 {
			specs = []string{res.ModelSpec}
		}
		for _, spec := range specs {
			if unresolvedModel(res.Kind, spec, catalogEnv) {
				s.Warning(fmt.Sprintf("config: role '%s' model '%s' (%s) does not resolve for kind '%s' (%s)", role, spec, sourceLayer(res.ModelFrom), res.Kind, sourceLayer(res.KindFrom)))
			}
		}
	}
}

func doctorFeedback(ctx *core.Config, env platform.Env, s *Say) {
	if core.Cfg(ctx, "feedback", "ask", env) != "local" {
		return
	}
	dir := core.Cfg(ctx, "feedback_dir", "", env)
	info, err := os.Stat(dir)
	if dir == "" || !filepath.IsAbs(dir) || err != nil || !info.IsDir() {
		s.Warning("config: feedback=local but feedback_dir is empty, relative or not a directory; set feedback_dir to the maintainer's directory, as an absolute path (feedback send dies 2 until then)")
	}
}

// doctorConfigKeyPresent reports whether a config key is set for doctor's
// args-key choices: a non-empty effective value (the environment counts,
// an empty environment value reads as absent everywhere), or a loaded
// layer naming the key even with an empty value. That mirrors spawn's
// configLayerPresent (SOH-567): a present-but-empty role.<role>.args
// suppresses lane.<lane>.args, so doctor must not fall back to the lane
// key behind it. A hand-built Config without Layers keeps the legacy
// empty-means-absent reading of its entries, as spawn does.
func doctorConfigKeyPresent(ctx *core.Config, normalized string, env platform.Env) bool {
	if ctx == nil {
		return false
	}
	if core.Cfg(ctx, normalized, "", env) != "" {
		return true
	}
	for i := len(ctx.Layers) - 1; i >= 0; i-- {
		if _, ok := ctx.Layers[i].Entries[normalized]; ok {
			return true
		}
	}
	return false
}

func doctorRoleOverrides(lane string, roles []string, ctx *core.Config, env platform.Env, cwd string, s *Say) {
	seen := map[string]bool{}
	for _, role := range roles {
		if seen[role] {
			continue
		}
		seen[role] = true
		res := core.ResolveRoleSettings(role, ctx, env, cwd, core.RoleFlags{})
		if res.Lane != lane {
			continue
		}
		roleArgs := "role." + role + ".args"
		groupArgs := "lane." + lane + ".args"
		if doctorConfigKeyPresent(ctx, core.NormalizeKey(roleArgs), env) && core.Cfg(ctx, core.NormalizeKey(groupArgs), "", env) != "" {
			printRoleOverride(roleArgs, groupArgs, ctx, env, s)
		}
		laneKind := core.Cfg(ctx, core.LaneKey(lane, "kind"), "", env)
		for _, field := range []struct{ name, from string }{
			{"kind", res.KindFrom}, {"model", res.ModelFrom}, {"effort", res.EffortFrom}, {"approvals", res.ApprovalsFrom},
		} {
			if !strings.HasPrefix(field.from, "role config (") {
				continue
			}
			laneAttr := field.name
			if field.name == "model" {
				if res.Kind != laneKind {
					continue
				}
				if len(core.LaneModels(ctx, lane, env)) > 0 {
					laneAttr = "models"
				}
			}
			roleKey := "role_" + strings.ReplaceAll(role, "-", "_") + "_" + field.name
			laneKey := core.LaneKey(lane, laneAttr)
			laneValue := core.Cfg(ctx, laneKey, "", env)
			if laneValue == "" || core.CfgLayerRank(ctx, roleKey, env) >= core.CfgLayerRank(ctx, laneKey, env) {
				continue
			}
			printRoleOverride("role."+role+"."+field.name, "lane."+lane+"."+laneAttr, ctx, env, s)
		}
	}
}

func printRoleOverride(role, group string, ctx *core.Config, env platform.Env, s *Say) {
	roleKey, groupKey := core.NormalizeKey(role), core.NormalizeKey(group)
	fmt.Fprintf(s.Out, "doctor: %s=%s (%s) overrides %s=%s (%s)\n",
		role, textutil.QuoteControls(core.Cfg(ctx, roleKey, "", env)), core.CfgSource(ctx, roleKey, env),
		group, textutil.QuoteControls(core.Cfg(ctx, groupKey, "", env)), core.CfgSource(ctx, groupKey, env))
}

func doctorLaneArgs(ctx *core.Config, env platform.Env, s *Say) {
	if core.LanesEnabled(ctx, env) {
		return
	}
	keys := []string{}
	for key := range ctx.Entries {
		if strings.HasPrefix(key, "lane_") && strings.HasSuffix(key, "_args") && core.Cfg(ctx, key, "", env) != "" {
			keys = append(keys, key)
		}
	}
	textutil.SortUTF16(keys)
	for _, key := range keys {
		lane := strings.TrimSuffix(strings.TrimPrefix(key, "lane_"), "_args")
		roles := doctorLaneRoles(core.LaneRolesCSV(ctx, lane, env))
		suffix := ""
		if len(roles) > 0 {
			suffix = " (" + strings.Join(roles, ", ") + ")"
		}
		s.Warning(fmt.Sprintf("config: lane.%s.args is ignored (lanes=off); set role.<role>.args for its roles instead%s", lane, suffix))
	}
}

func doctorContextWindow(ctx *core.Config, env platform.Env, s *Say) {
	entries := core.ContextWindowEntries(ctx, env)
	kinds := make([]string, 0, len(entries))
	for kind := range entries {
		kinds = append(kinds, kind)
	}
	textutil.SortUTF16(kinds)
	for _, kind := range kinds {
		entry := entries[kind]
		display := "context_window." + kind
		if kind != "grok" {
			s.Warning(fmt.Sprintf("config: %s=%s has no effect (only grok uses context_window.<kind>)", display, entry.Value))
			continue
		}
		if !core.ContextWindowValueOk(entry.Value) {
			s.Warning(fmt.Sprintf("config: %s='%s' is not a token count like 500k or 256000 (ignored)", display, entry.Value))
		}
	}
}

// doctorBackgroundPatterns warns about a background_patterns.<kind> value that
// does not compile: wait ignores it, so the kind keeps today's behavior.
func doctorBackgroundPatterns(ctx *core.Config, env platform.Env, s *Say) {
	entries := core.BackgroundPatternEntries(ctx, env)
	kinds := make([]string, 0, len(entries))
	for kind := range entries {
		kinds = append(kinds, kind)
	}
	textutil.SortUTF16(kinds)
	for _, kind := range kinds {
		if _, err := regexp.Compile(entries[kind].Value); err != nil {
			s.Warning(fmt.Sprintf("config: background_patterns.%s: invalid regular expression (ignored): %v", kind, err))
		}
	}
}

// doctorApprovals reports effective configuration keys, including environment
// overrides; a lower layer's unsandboxed value must not produce a warning.
func doctorApprovals(ctx *core.Config, env platform.Env, s *Say) {
	keys := map[string]string{"approvals": "approvals"}
	add := func(key, original string) {
		if (strings.HasPrefix(key, "role_") || strings.HasPrefix(key, "lane_")) && strings.HasSuffix(key, "_approvals") {
			if original == "" {
				prefix, rest, _ := strings.Cut(key, "_")
				original = prefix + "." + strings.TrimSuffix(rest, "_approvals") + ".approvals"
			}
			keys[key] = original
		}
	}
	for key, entry := range ctx.Entries {
		add(key, entry.Original)
	}
	for key := range env {
		if strings.HasPrefix(key, "SOHO_") {
			normalized := strings.ToLower(strings.TrimPrefix(key, "SOHO_"))
			if _, exists := keys[normalized]; !exists {
				add(normalized, "")
			}
		}
	}
	ordered := make([]string, 0, len(keys))
	for key := range keys {
		ordered = append(ordered, key)
	}
	textutil.SortUTF16(ordered)
	var unsandboxed []string
	for _, key := range ordered {
		if core.Cfg(ctx, key, "", env) == "unsandboxed" {
			unsandboxed = append(unsandboxed, keys[key])
		}
	}
	if len(unsandboxed) > 0 {
		s.Warning(fmt.Sprintf("config: %s=unsandboxed; workers run without a sandbox by the owner's choice", strings.Join(unsandboxed, ", ")))
	}
}

// doctorMcp warns about a role.<role>.mcp or lane.<lane>.mcp file value that
// the spawn would refuse (DJA-693): the spawn exits 2 with the same detail
// before opening a pane. The existence of the servers is not checked here —
// only at the spawn, against the live listing.
func doctorMcp(ctx *core.Config, env platform.Env, s *Say) {
	keys := map[string]string{}
	for key, entry := range ctx.Entries {
		for _, prefix := range []string{"role_", "lane_"} {
			// role_mcp names no role: no resolver reads it.
			if rest, ok := strings.CutPrefix(key, prefix); ok && strings.HasSuffix(rest, "_mcp") {
				keys[key] = entry.Original
			}
		}
	}
	ordered := make([]string, 0, len(keys))
	for key := range keys {
		ordered = append(ordered, key)
	}
	textutil.SortUTF16(ordered)
	for _, key := range ordered {
		value := core.Cfg(ctx, key, "", env)
		if value == "" {
			// The spawn skips an empty layer: nothing would be refused.
			continue
		}
		if detail := core.McpValueError(value); detail != "" {
			s.Warning(fmt.Sprintf("config: %s=%s: %s", textutil.SanitizeCause(keys[key]), textutil.SanitizeCause(value), detail))
		}
	}
}

// doctorPiCapabilityWarning covers the legacy limitation of #282: doctor
// can only see the pi on its own PATH, while a herdr target pane resolves pi
// inside the pane. An authoritative negative here is advisory only; the
// worker's explicit MCP choice is never changed.
func doctorPiCapabilityWarning(env platform.Env, cwd string, s *Say) {
	if env.Get("SOHO_TRANSPORT") == "hc" {
		return
	}
	program, ok := platform.FindExecutable("pi", env, platform.Current())
	if !ok {
		return
	}
	if absolute, err := filepath.Abs(program); err == nil {
		program = absolute
	}
	if kinds.PiNoMcpCapabilityProgram(env, cwd, program) == kinds.McpCapabilityUnsupported {
		s.Warning(fmt.Sprintf("pi visible to doctor at %s does not document --no-mcp; the target Herdr pane can resolve another pi, so check that pi before spawning with --mcp none (advisory only; no MCP policy or argv is changed)", program))
	}
}

func doctorCodexApprovalOverrides(ctx *core.Config, env platform.Env, cwd string, s *Say) {
	roles := map[string]bool{}
	for _, dir := range core.RoleDirs(env, cwd) {
		entries, _ := os.ReadDir(dir)
		for _, entry := range entries {
			if !entry.IsDir() && strings.HasSuffix(entry.Name(), ".md") && !strings.HasSuffix(entry.Name(), ".append.md") {
				roles[strings.TrimSuffix(entry.Name(), ".md")] = true
			}
		}
	}
	if core.LanesEnabled(ctx, env) {
		for _, lane := range core.LaneNames(ctx, env) {
			for _, role := range doctorLaneRoles(core.LaneRolesCSV(ctx, lane, env)) {
				roles[role] = true
			}
		}
	}
	ordered := make([]string, 0, len(roles))
	for role := range roles {
		ordered = append(ordered, role)
	}
	textutil.SortUTF16(ordered)
	for _, role := range ordered {
		res := core.ResolveRoleSettings(role, ctx, env, cwd, core.RoleFlags{})
		if res.Kind != "codex" || res.Approvals == "ask" {
			continue
		}
		args := spawn.ConfigNativeArgs("codex", res.Lane, role, ctx, env, cwd, nil)
		if flag := kinds.CodexApprovalOverrideFlag(strings.Fields(args)); flag != "" {
			s.Warning(fmt.Sprintf("config: %s runs codex with %s in its args; approvals=%s is not added (the args win)", role, flag, res.Approvals))
		}
	}
}

func doctorCodexNetwork(ctx *core.Config, env platform.Env, cwd string, s *Say) {
	for _, role := range []string{"designer", "inspector"} {
		res := core.ResolveRoleSettings(role, ctx, env, cwd, core.RoleFlags{})
		if res.Kind != "codex" {
			continue
		}
		args := spawn.ConfigNativeArgs("codex", res.Lane, role, ctx, env, cwd, nil)
		if len(dispatch.SandboxNotes("codex", args, res.Approvals)) > 1 {
			key := "role." + role + ".args"
			if res.Lane != "" && !doctorConfigKeyPresent(ctx, core.NormalizeKey(key), env) {
				key = "lane." + res.Lane + ".args"
			}
			s.Warning(fmt.Sprintf("config: %s runs on codex without network: it cannot open a local port, so the UI and e2e tests do not run (listen EPERM); set %s=-c sandbox_workspace_write.network_access=true, or run the e2e yourself", role, key))
		}
	}
}

// claudeUserSettingsPath resolves only the explicit fixture/production
// environment. An empty HOME or USERPROFILE means there is no fallback to
// the process-global home directory.
func claudeUserSettingsPath(env platform.Env) string {
	if config := env.Get("CLAUDE_CONFIG_DIR"); config != "" && filepath.IsAbs(config) {
		return filepath.Join(config, "settings.json")
	}
	home := env.Get("HOME")
	if home == "" {
		home = env.Get("USERPROFILE")
	}
	if home == "" {
		return ""
	}
	return filepath.Join(home, ".claude", "settings.json")
}

// doctorFeedbackHookChecks reads, but never writes, the user and project
// Claude settings, the user ones in every claude account. The user hook is
// the only place feedback belongs now.
func doctorFeedbackHookChecks(root string, ctx *core.Config, env platform.Env, cwd string, s *Say, entry string, setupLocal bool) {
	accounts, _ := s.accounts(ctx, env, cwd).list("claude")
	for _, account := range accounts {
		userFile := claudeUserSettingsPath(account.env)
		if userFile == "" {
			continue
		}
		raw, err := platform.ReadTextFile(userFile)
		if err != nil || !setuptext.FeedbackHookPresent(&raw) {
			entry := jsonjs.Stringify(jsonjs.O("hooks", []any{jsonjs.O("type", "command", "command", setuptext.SetupHookFeedback())}))
			s.Warning(fmt.Sprintf("user feedback hook missing in %s: add %s to PostToolUse", account.file("settings.json"), entry))
		}
	}
	for _, rel := range []string{".claude/settings.json", ".claude/settings.local.json"} {
		file := filepath.Join(root, filepath.FromSlash(rel))
		raw, err := platform.ReadTextFile(file)
		if err == nil && setuptext.FeedbackHookPresent(&raw) {
			if rel == ".claude/settings.local.json" {
				localSkipped := false
				for _, decision := range setupcmd.PreviewHooks(env, root, true, new(setupcmd.SetupTracking)) {
					if decision.Rel == rel && decision.Action == setupcmd.HookFileSkipped {
						localSkipped = true
						break
					}
				}
				if localSkipped {
					s.Warning(fmt.Sprintf("project feedback hook remains in %s: remove the feedback entry by hand; setup leaves this file untouched when it is tracked or its tracking is unknown", file))
					continue
				}
			}
			if rel == ".claude/settings.json" && setupLocal {
				if warning := setupcmd.SharedHooksTrackingWarning(root, env); warning != "" {
					s.Warning(fmt.Sprintf("project feedback hook remains in %s: %s", file, warning))
					continue
				}
			}
			localArg := ""
			if setupLocal || strings.HasSuffix(rel, "settings.local.json") {
				localArg = " --local"
			}
			s.Warning(fmt.Sprintf("project feedback hook remains in %s: run '%s setup%s' to remove it", file, entry, localArg))
		}
	}
}

func checkSetup(ctx *core.Config, env platform.Env, cwd string, s *Say, memo *doctorSetupMemo) {
	root := platform.ProjectRoot(env, cwd)
	target := ""
	for _, name := range []string{"AGENTS.md", "CLAUDE.md"} {
		p := filepath.Join(root, name)
		if isFile(p) {
			raw, _ := platform.ReadTextFile(p)
			if strings.Contains(raw, setuptext.SetupStart) || strings.Contains(raw, setuptext.LegacySetupStart) {
				target = p
				break
			}
		}
	}
	tn, tl := false, false
	if target != "" {
		raw, _ := platform.ReadTextFile(target)
		tn = strings.Contains(raw, setuptext.SetupStart)
		tl = strings.Contains(raw, setuptext.LegacySetupStart)
	}
	local := filepath.Join(root, "CLAUDE.local.md")
	localRaw, _ := platform.ReadTextFile(local)
	ln, ll := strings.Contains(localRaw, setuptext.SetupStart), strings.Contains(localRaw, setuptext.LegacySetupStart)
	setupLocal := memo.local(ctx, env, cwd)
	entry := entryScript(env)
	if tn {
		s.Ok("instruction block present in " + filepath.Base(target))
	} else if ln {
		s.Ok("instruction block present in CLAUDE.local.md")
	} else if tl || ll {
		if ll || setupLocal {
			s.Warning(fmt.Sprintf("an older instruction block in CLAUDE.local.md: run '%s setup --local' to rename it in place (its text is kept)", entry))
		} else {
			s.Warning(fmt.Sprintf("an older instruction block in %s: run '%s setup' to rename it in place (its text is kept)", filepath.Base(target), entry))
		}
	} else if setupLocal {
		s.Warning(fmt.Sprintf("no soho block in CLAUDE.local.md: run '%s setup --local' (writes the delegation rules between <!-- soho:start/end --> markers, kept unversioned)", entry))
	} else {
		s.Warning(fmt.Sprintf("no soho block in AGENTS.md/CLAUDE.md: run '%s setup' (writes the delegation rules between <!-- soho:start/end --> markers)", entry))
	}
	// A separate CLAUDE.md (not a symlink, not the file setup targets) that
	// still carries only the pre-rename block: Claude Code keeps reading it.
	claudeMd := filepath.Join(root, "CLAUDE.md")
	if info, err := os.Lstat(claudeMd); err == nil && info.Mode().IsRegular() && claudeMd != target {
		claudeRaw, _ := platform.ReadTextFile(claudeMd)
		if strings.Contains(claudeRaw, setuptext.LegacySetupStart) && !strings.Contains(claudeRaw, setuptext.SetupStart) {
			s.Warning(fmt.Sprintf("an older instruction block in CLAUDE.md: run '%s setup --target CLAUDE.md' to rename it in place (its text is kept)", entry))
		}
	}
	var nativeFiles []string
	obsolete := false
	for _, rel := range []string{".claude/settings.json", ".claude/settings.local.json"} {
		hook := settingsDoctorHook(filepath.Join(root, filepath.FromSlash(rel)))
		localArg := ""
		if ll || setupLocal || strings.HasSuffix(rel, "settings.local.json") {
			localArg = " --local"
		}
		switch hook {
		case "native":
			nativeFiles = append(nativeFiles, rel)
		case "old":
			obsolete = true
			s.Warning(fmt.Sprintf("old herdr-soho shell hooks in %s: run '%s setup%s' to replace them with the native hook commands", rel, entry, localArg))
		case "legacy":
			obsolete = true
			s.Warning(fmt.Sprintf("an older version of the hooks in %s: run '%s setup%s' to replace them", rel, entry, localArg))
		}
	}
	sharedSettings := filepath.Join(root, ".claude", "settings.json")
	localSettings := filepath.Join(root, ".claude", "settings.local.json")
	combinedStatus := settingsDoctorHookStatus(sharedSettings, localSettings)
	if combinedStatus.class == "native" && len(nativeFiles) == 0 {
		nativeFiles = append(nativeFiles, ".claude/settings.json")
	}
	if len(nativeFiles) > 0 {
		s.Ok("Claude hooks present in " + strings.Join(nativeFiles, ", "))
	} else if obsolete {
		// Each obsolete file already has its own migration warning.
	} else {
		localSplit := settingsDoctorHookStatus(localSettings).hasSoho()
		remedy := ""
		if ln || setupLocal || localSplit {
			remedy = " --local"
		}
		hookList := "UserPromptSubmit reminder + SessionStart doctor + Stop"
		missing := combinedStatus.missingEvents()
		switch {
		case len(missing) == 3:
			s.Warning(fmt.Sprintf("no soho hooks in .claude/settings.json: run '%s setup%s' (%s)", entry, remedy, hookList))
		case len(missing) == 1:
			s.Warning(fmt.Sprintf("missing soho hook: %s; run '%s setup%s' (%s)", missing[0], entry, remedy, hookList))
		default:
			s.Warning(fmt.Sprintf("missing soho hooks: %s; run '%s setup%s' (%s)", strings.Join(missing, ", "), entry, remedy, hookList))
		}
	}
	doctorFeedbackHookChecks(root, ctx, env, cwd, s, entry, ll || setupLocal)
}

// settingsDoctorStatus is the parsed state of the generated hooks in one or
// more settings files. The class keeps the old doctor contract; current and
// the missing event list let checkSetup distinguish a partial install from an
// empty one. Recognition is by exact command equality; a foreign command that
// merely mentions herdr-soho is not a soho hook.
type settingsDoctorStatus struct {
	class   string
	current map[string]bool
	old     bool
	legacy  bool
}

func settingsDoctorHookStatus(files ...string) settingsDoctorStatus {
	specs := []struct {
		event, current, previous, legacy string
	}{
		{"UserPromptSubmit", setuptext.SetupHookReminder(), setuptext.PreviousHookReminder(), setuptext.LegacyHookReminder()},
		{"SessionStart", setuptext.SetupHookDoctor(), setuptext.PreviousHookDoctor(), setuptext.LegacyHookDoctor()},
		{"Stop", setuptext.SetupHookStop(), "", ""},
	}
	status := settingsDoctorStatus{current: make(map[string]bool)}
	for _, name := range files {
		raw, e := platform.ReadTextFile(name)
		if e != nil {
			continue
		}
		v, e := jsonjs.Parse([]byte(raw))
		if e != nil {
			continue
		}
		o, ok := v.(*jsonjs.Object)
		if !ok {
			continue
		}
		hooks, _ := o.Get("hooks")
		ho, ok := hooks.(*jsonjs.Object)
		if !ok {
			continue
		}
		for _, spec := range specs {
			ev, _ := ho.Get(spec.event)
			arr, ok := ev.([]any)
			if !ok {
				continue
			}
			for _, row := range arr {
				ro, ok := row.(*jsonjs.Object)
				if !ok {
					continue
				}
				hv, _ := ro.Get("hooks")
				ha, ok := hv.([]any)
				if !ok {
					continue
				}
				for _, h := range ha {
					obj, ok := h.(*jsonjs.Object)
					if !ok {
						continue
					}
					c, _ := obj.Get("command")
					if text, ok := c.(string); ok && setuptext.HookCommandMatches(text, spec.current) {
						status.current[spec.event] = true
					}
					if spec.previous != "" && c == spec.previous {
						status.old = true
					}
					if spec.legacy != "" && c == spec.legacy {
						status.legacy = true
					}
				}
			}
		}
	}
	if status.old {
		status.class = "old"
	} else if status.legacy {
		status.class = "legacy"
	} else if status.current["UserPromptSubmit"] && status.current["SessionStart"] && status.current["Stop"] {
		status.class = "native"
	}
	return status
}

// settingsDoctorHook classifies the generated hooks the settings file
// carries: "native" when the current reminder, doctor and Stop commands are
// all present, "old" or "legacy" for a recognized previous command, and ""
// for anything else.
func settingsDoctorHook(file string, additional ...string) string {
	return settingsDoctorHookStatus(append([]string{file}, additional...)...).class
}

func (status settingsDoctorStatus) missingEvents() []string {
	missing := make([]string, 0, 3)
	for _, event := range []string{"UserPromptSubmit", "SessionStart", "Stop"} {
		if !status.current[event] {
			missing = append(missing, event)
		}
	}
	return missing
}

func (status settingsDoctorStatus) hasSoho() bool {
	return len(status.current) > 0 || status.old || status.legacy
}

func trustCwdCheck(ctx *core.Config, env platform.Env, s *Say) {
	raw := core.CfgDefault(ctx, "trust_cwd", env)
	if raw != "on" && raw != "off" {
		s.Warning(fmt.Sprintf("config: trust_cwd='%s' is not on|off (it applies as off)", raw))
	}
	description := "codex and claude workers trust their repository root; codex uses a session override and claude writes its trust file; an agy worker gets one Enter on the question about its own folder; set trust_cwd=off to keep their folder dialogs"
	if core.TrustCwdMode(ctx, env) == "off" {
		description = "codex, claude and agy workers keep their folder dialogs"
	}
	s.Ok(fmt.Sprintf("trust_cwd: %s (%s) [%s]", core.TrustCwdMode(ctx, env), description, core.CfgSource(ctx, "trust_cwd", env)))
}

// Restart notices are advisory even when doctor runs outside a resolvable
// Herdr workspace, like its other best-effort workspace probes.
func doctorRestartNotices(ctx *core.Config, env platform.Env, cwd string, out io.Writer) {
	defer func() {
		if value := recover(); value != nil {
			if _, ok := value.(*platform.ExitError); !ok {
				panic(value)
			}
		}
	}()
	readEnv := platform.Env{}
	for key, value := range env {
		readEnv[key] = value
	}
	readEnv["SOHO_NOWRITE"] = "1"
	waitpkg.RestartNotices(core.StateDirPath(ctx, readEnv, cwd), readEnv, out, nil)
}

// Worker cwd warnings are a read-only, best-effort workspace probe.
func doctorWorkerCwds(ctx *core.Config, svc transport.Services, env platform.Env, cwd string, s *Say) {
	if !svc.Runtime.Caller().Inside {
		return
	}
	defer func() {
		if value := recover(); value != nil {
			if _, ok := value.(*platform.ExitError); !ok {
				panic(value)
			}
		}
	}()
	readEnv := env.Clone()
	readEnv["SOHO_NOWRITE"] = "1"
	sd := core.StateDirPath(ctx, readEnv, cwd)
	seen := map[string]bool{}
	for _, row := range core.RosterRows(sd) {
		cols := strings.Split(row, "\t")
		if len(cols) <= 6 || seen[cols[0]] {
			continue
		}
		seen[cols[0]] = true
		if !waitpkg.WorkerCwdGone(cols[6]) {
			continue
		}
		// The agent get's child process ran with readEnv (SOHO_NOWRITE set),
		// not the invocation's env: a separate backend keeps that contract
		// (DJA-596).
		state := backend.New(readEnv).Runtime.Get(context.Background(), transport.Target{ID: cols[0]}, transport.Call{Timeout: herdr.Timeout}).Value.State
		if state != "" && state != "gone" && state != "unavailable" {
			s.Warning(fmt.Sprintf("worker '%s' runs in %s, which no longer exists; release it with --close", cols[0], cols[6]))
		}
	}
}

// doctorCopiesDirAdvice runs the copies_dir advice: the world-writable TMPDIR
// suggestion of copies_dir.go, the project-only warning below and the
// socket-path length check on the effective copies root.
func doctorCopiesDirAdvice(ctx *core.Config, env platform.Env, cwd string, s *Say) {
	doctorCopiesDir(ctx, env, cwd, s)
	doctorCopiesDirProjectOnly(ctx, env, s)
	doctorCopiesSocket(ctx, env, cwd, s)
}

// windowsUnsupervisedWarning is the one-line SOH-549 warning text for a
// platform, or "" where worker-exit supervision exists: on Windows the
// supervised kinds run without a launch receipt or cooperative close.
func windowsUnsupervisedWarning(goos string) string {
	if goos != "windows" {
		return ""
	}
	return "on Windows workers run without worker-exit supervision: no launch receipt and no cooperative close when the worker exits"
}

// doctorWindowsUnsupervised warns once (one line) on Windows that workers
// run unsupervised there (SOH-549), like doctorCopiesSocket receives its
// GOOS from the caller seam.
func doctorWindowsUnsupervised(s *Say, goos string) {
	if warning := windowsUnsupervisedWarning(goos); warning != "" {
		s.Warning(warning)
	}
}

// doctorCopiesSocket warns once when the effective copies root
// (copies_dir, or TMPDIR when unset) plus core's margin passes the
// platform's Unix socket path limit: socket tests inside a mutation copy
// under such a root can fail only in the copy.
func doctorCopiesSocket(ctx *core.Config, env platform.Env, cwd string, s *Say) {
	if warning := core.CopiesSocketRootWarning(ctx, env, cwd, runtime.GOOS); warning != "" {
		s.Warning(warning)
	}
}

// doctorCopiesDirProjectOnly warns when copies_dir comes from the project
// config file and no config file that outlives the checkout sets it: the
// setting is machine-wide (mutation copies land outside the repository), so a
// project-only value leaves every other repository on the default. The layers
// are read as config loads them (an empty value is not a setting), and an
// unresolved copies_dir still changes nothing here.
func doctorCopiesDirProjectOnly(ctx *core.Config, env platform.Env, s *Say) {
	// SOHO_COPIES_DIR exported in the environment already reaches every
	// repository this shell opens, which is what the advice asks for.
	if env.Get("SOHO_COPIES_DIR") != "" {
		return
	}
	project, user := false, false
	for _, layer := range ctx.Layers {
		entry, ok := layer.Entries["copies_dir"]
		if !ok || entry.Value == "" {
			continue
		}
		switch layer.Source {
		case "project":
			project = true
		case "user":
			user = true
		}
	}
	if !project || user {
		return
	}
	s.Warning("copies_dir is a machine setting; set it with --user so workers in other repositories use it too (soho config set copies_dir <path> --user)")
}

// doctorCopyProcessAge is the boundary for naming a process left in a copy:
// exactly at the boundary is not yet older than 30 minutes.
const doctorCopyProcessAge = 30 * time.Minute

// doctorCopyProcessesScan is the same process scan procs and gc use. The
// doctor only reads it; it never signals a process. A platform whose scan
// cannot read another process's working directory reports an error, and this
// check stays silent there instead of adding platform process code.
var doctorCopyProcessesScan = platform.UserOrphanProcesses

type doctorRegisteredCopy struct {
	path     string // the path as registered in copies.tsv, printed in the warning
	resolved string // the symlink-resolved directory used to match a cwd
}

// doctorCopyProcesses warns once per process older than 30 minutes whose cwd
// is inside a copy registered in this project's copies registry. It reports
// the OS stop command (the scan finds unregistered orphans, which soho procs
// stop refuses) and changes nothing; the owner decides to stop.
func doctorCopyProcesses(ctx *core.Config, env platform.Env, cwd string, s *Say) {
	stateDir := doctorStateDirPath(ctx, env, cwd)
	if stateDir == "" {
		return
	}
	rows, err := core.ReadCopies(stateDir)
	if err != nil || len(rows) == 0 {
		return
	}
	procs, err := doctorCopyProcessesScan()
	if err != nil || len(procs) == 0 {
		return
	}
	copies := make([]doctorRegisteredCopy, 0, len(rows))
	for _, row := range rows {
		resolved, err := filepath.EvalSymlinks(row.Path)
		if err != nil || resolved == "" {
			continue
		}
		copies = append(copies, doctorRegisteredCopy{path: row.Path, resolved: filepath.Clean(resolved)})
	}
	if len(copies) == 0 {
		return
	}
	now := platform.Now()
	for _, proc := range procs {
		age := now.Sub(proc.Started)
		if proc.Started.IsZero() || age <= doctorCopyProcessAge {
			continue
		}
		for _, copy := range copies {
			if !doctorProcessInsideCopy(proc.Cwd, copy.resolved) {
				continue
			}
			ageText := doctorProcessAgeText(age)
			name := doctorProcessName(proc.Name)
			s.Warning(fmt.Sprintf("process %d (%s, %s) has run inside copy %s for %s; stop it with: kill %d", proc.Pid, name, ageText, copy.path, ageText, proc.Pid))
			break // once per process, even when two registry rows match
		}
	}
}

// doctorProcessInsideCopy matches by path component: copy-2 is not copy,
// and a cwd whose symlinks resolve into the copy is still inside it.
func doctorProcessInsideCopy(cwd, copyDir string) bool {
	if cwd == "" || copyDir == "" || !filepath.IsAbs(cwd) {
		return false
	}
	if resolved, err := filepath.EvalSymlinks(cwd); err == nil && resolved != "" {
		cwd = resolved
	}
	rel, err := filepath.Rel(copyDir, filepath.Clean(cwd))
	if err != nil || rel == ".." || strings.HasPrefix(rel, ".."+string(filepath.Separator)) {
		return false
	}
	return true
}

// doctorProcessAgeText uses the same minute/hour/day shape as the copies and
// procs listings.
func doctorProcessAgeText(age time.Duration) string {
	if age < time.Hour {
		return fmt.Sprintf("%dm", int64(age.Minutes()))
	}
	if age < 24*time.Hour {
		return fmt.Sprintf("%dh", int64(age.Hours()))
	}
	return fmt.Sprintf("%dd", int64(age.Hours())/24)
}

// doctorProcessName prints only a sanitized, cut command name: never the
// arguments or the environment, which can hold credentials.
func doctorProcessName(name string) string {
	clean := textutil.SanitizeCause(textutil.RedactSecrets(name))
	runes := []rune(clean)
	if len(runes) > 64 {
		clean = string(runes[:64])
	}
	if clean == "" {
		return "-"
	}
	return clean
}

// OrphanWorkerTerminal is one live hc terminal the scan below classified
// as a worker of the caller that left the roster: a child of the caller,
// running a known assistant, with no roster row. Registered says the
// released-panes registry holds its name and address (a release without
// --close left it alive); CwdGone says a cwd the terminal reports no
// longer exists.
type OrphanWorkerTerminal struct {
	Name       string
	PaneID     string
	State      string
	Registered bool
	CwdGone    bool
}

// OrphanWorkerTerminals is the shared scan behind doctor's orphan-child
// warnings and gc's worker-terminal sweep: live hc children of the caller
// that run a known assistant (kinds.KindFromProgramHints) and have no
// roster row, whether or not the released-panes registry still records
// them. A terminal whose parent is not the caller, whose parent is
// unknown, that runs no known assistant, or a wake- wrapper of this caller
// is never returned. Doctor only warns from the result; gc closes only
// the registered idle or done ones, through the release close path.
func OrphanWorkerTerminals(ctx *core.Config, svc transport.Services, env platform.Env, cwd string) []OrphanWorkerTerminal {
	if core.TransportMode(ctx, env) != "hc" {
		return nil
	}
	caller := env.Get("HC_TERMINAL_ID")
	if caller == "" {
		return nil
	}
	listed := svc.Runtime.List(context.Background(), transport.Scope{All: true}, transport.Call{})
	if listed.Err != nil || !listed.Valid {
		return nil
	}
	// Roster and released-registry lookups are read-only; keep the
	// top-level state-writability probe on the invocation environment.
	readEnv := env.Clone()
	readEnv["SOHO_NOWRITE"] = "1"
	sd := core.StateDirPath(ctx, readEnv, cwd)
	// An unreadable registry cannot tell a registered terminal from an
	// unregistered one, so the scan classifies nothing rather than
	// mislabel the reason.
	if !releasedRegistryReadable(sd) {
		return nil
	}
	seen := map[string]bool{}
	out := []OrphanWorkerTerminal{}
	for _, terminal := range listed.Value {
		if terminal.PaneID == "" || seen[terminal.PaneID] || terminal.Name == "" {
			continue
		}
		if !terminal.ParentKnown || terminal.Parent != caller || terminal.NativeState != "live" {
			continue
		}
		if strings.HasPrefix(terminal.Name, "wake-") {
			continue
		}
		if kinds.KindFromProgramHints(terminal.ProgramHints) == "" || core.RosterLine(sd, terminal.Name) != "" {
			continue
		}
		seen[terminal.PaneID] = true
		out = append(out, OrphanWorkerTerminal{
			Name:       terminal.Name,
			PaneID:     terminal.PaneID,
			State:      terminal.State,
			Registered: waitpkg.ReleasedPaneRegistered(terminal.Name, terminal.PaneID, ctx, readEnv, cwd),
			CwdGone:    terminalCwdGone(terminal),
		})
	}
	return out
}

// releasedRegistryReadable reports whether the released-panes registry of
// sd can be read: a missing file reads as an empty registry, an existing
// file that cannot be read (a directory at its path, a permission error)
// does not.
func releasedRegistryReadable(sd string) bool {
	path := filepath.Join(sd, "released-panes.tsv")
	info, err := os.Stat(path)
	if errors.Is(err, os.ErrNotExist) {
		return true
	}
	if err != nil || info.IsDir() {
		return false
	}
	_, err = os.ReadFile(path)
	return err == nil
}

// terminalCwdGone reports whether a cwd the terminal record reports (its
// launch cwd or its foreground cwd) no longer exists. An unreported cwd
// proves nothing.
func terminalCwdGone(terminal transport.Terminal) bool {
	for _, reported := range []string{terminal.Cwd, terminal.CurrentCwd} {
		if reported == "" {
			continue
		}
		if _, err := os.Stat(reported); errors.Is(err, os.ErrNotExist) {
			return true
		}
	}
	return false
}

// doctorNativeOrphanChildren warns once per live hc terminal that is a child
// of this caller, runs a known assistant and has no roster row, whether or
// not the released-panes registry still records it. Under hc a release
// without --close leaves such a terminal alive with a registry row, the
// same row soho release <name> --close needs; an unregistered terminal
// gets no release suggestion, because that command would refuse it.
// doctorOrphans above keeps its released-panes contract unchanged.
func doctorNativeOrphanChildren(ctx *core.Config, svc transport.Services, env platform.Env, cwd string, s *Say) {
	for _, child := range OrphanWorkerTerminals(ctx, svc, env, cwd) {
		name := textutil.SanitizeCause(child.Name)
		state := textutil.SanitizeCause(child.State)
		if state == "" {
			state = "null"
		}
		pane := textutil.SanitizeCause(child.PaneID)
		if child.Registered {
			if child.CwdGone {
				s.Warning(fmt.Sprintf("orphan terminal: '%s' (%s, %s) is not in the roster (released without --close; its cwd no longer exists); close it with: soho release %s --close",
					name, pane, state, name))
			} else {
				s.Warning(fmt.Sprintf("orphan terminal: '%s' (%s, %s) is not in the roster; close it with: soho release %s --close",
					name, pane, state, name))
			}
			continue
		}
		reason := "is not in the roster or the released registry"
		if child.CwdGone {
			reason += "; its cwd no longer exists"
		}
		s.Warning(fmt.Sprintf("orphan terminal: '%s' (%s, %s) %s; close it by hand with: hc kill %s && hc rm %s",
			name, pane, state, reason, pane, pane))
	}
}

// printHomeSkillReceipt prints the one SOH-269 receipt line for the home
// skill: nothing for a dev build (skipped), an ok line when the home skill
// matches this binary's embedded bundle, and a warning with the npx remedy
// for this binary's tag when it is stale or missing. The read-only
// comparison classifies by content, so the receipt never reports refused.
// It writes nothing.
func printHomeSkillReceipt(receipt update.HomeSkillComparison, s *Say) {
	switch receipt.State {
	case update.HomeSkillStateSkipped:
	case update.HomeSkillStateCurrent:
		s.Ok(fmt.Sprintf("soho skill: current (%s)", receipt.Dir))
	case update.HomeSkillStateStale, update.HomeSkillStateMissing:
		s.Warning(fmt.Sprintf("soho skill: %s (%s); %s", receipt.State, receipt.Dir, update.NpxAdviceLine(BuildVersion)))
	default:
		s.Warning(fmt.Sprintf("soho skill: %s (%s); %s", receipt.State, receipt.Dir, update.NpxAdviceLine(BuildVersion)))
	}
}
