package cli

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"runtime/debug"
	"strconv"
	"strings"

	"github.com/djalmajr/soho/internal/backend"
	"github.com/djalmajr/soho/internal/core"
	"github.com/djalmajr/soho/internal/doctor"
	evidencepkg "github.com/djalmajr/soho/internal/evidence"
	"github.com/djalmajr/soho/internal/gate"
	"github.com/djalmajr/soho/internal/herdr"
	"github.com/djalmajr/soho/internal/hostpressure"
	"github.com/djalmajr/soho/internal/job"
	"github.com/djalmajr/soho/internal/jsonjs"
	"github.com/djalmajr/soho/internal/kinds"
	"github.com/djalmajr/soho/internal/metrics"
	"github.com/djalmajr/soho/internal/peer"
	"github.com/djalmajr/soho/internal/platform"
	pluginpkg "github.com/djalmajr/soho/internal/plugin"
	queuepkg "github.com/djalmajr/soho/internal/queue"
	"github.com/djalmajr/soho/internal/setup"
	"github.com/djalmajr/soho/internal/spawn"
	"github.com/djalmajr/soho/internal/stats"
	"github.com/djalmajr/soho/internal/transport"
	"github.com/djalmajr/soho/internal/update"
	waitpkg "github.com/djalmajr/soho/internal/wait"
)

// knownCommands is the native command inventory: every entry has a native
// case in Run (R1 retired the JS fallback), so any other command dies with
// the unknown-command diagnostic before any probe or side effect.
var knownCommands = map[string]bool{
	"config": true, "session": true, "roles": true, "role": true, "kinds": true,
	"models": true, "model": true, "spawn": true, "dispatch": true, "lint": true,
	"find": true, "run": true, "status": true, "resume": true, "wait": true, "collect": true,
	"send": true, "stats": true, "release": true, "accept": true, "clean": true, "setup": true,
	"doctor": true, "explain": true, "init": true, "title": true, "regrid": true,
	"roster": true, "friction": true, "feedback": true, "tab-label": true,
	"layout-plan": true, "env": true, "mutation-guard": true, "mutation-copy": true, "mutation-run": true, "gocacheprog": true, "gate": true, "review-snapshot": true, "review-context": true,
	"reopen": true, "compact": true, "metrics": true, "copies": true, "gc": true,
	"procs": true, "install": true, "update": true, "promote": true, "validate": true,
	"collaborate": true, "capabilities": true, "hook": true, "job": true, "inventory": true,
	"report": true, "model-set": true, "evidence": true, "release-status": true, "bind": true, "handoff": true,
	"tmp": true, "worktree": true, "queue": true, "pressure": true, "once": true, "task": true,
}

// unknownCommandAliases maps a retired or natural word to the command that
// replaces it. Keys are matched exactly: a hostile word is printed quoted and
// cannot steer the suggestion by case folding or punctuation.
var unknownCommandAliases = map[string]string{
	"stop": "release <name> --close", "kill": "release <name> --close",
	"close": "release <name> --close", "rm": "release <name> --close",
	"start": "spawn <role>", "open": "spawn <role>", "new": "spawn <role>",
	"send": "dispatch <name> <brief>", "prompt": "dispatch <name> <brief>",
	"ls": "roster", "list": "roster", "ps": "roster",
}

// unknownCommandMessage keeps the exit-2 diagnostic and adds a suggestion
// only from the fixed alias map or one unambiguous near miss. An unrelated
// word, a short word and a tie keep the historical message unchanged.
func unknownCommandMessage(word string) string {
	message := "unknown command '" + word + "'"
	suggestion, ok := unknownCommandAliases[word]
	if !ok {
		suggestion = nearestCommand(word)
	}
	if suggestion != "" {
		message += "; did you mean: " + suggestion
	}
	return message
}

// nearestCommand picks a near miss only when one known command is nearest.
// Words shorter than three characters never get a near-miss suggestion;
// three- and four-character words allow one edit, longer words allow two.
// A word of the same length still wins (so a transposed `stauts` names
// `status`, not the shorter `stats`); two commands equally near mean no
// suggestion at all, rather than an arbitrary map-order pick. A registered
// command never suggests itself.
func nearestCommand(word string) string {
	limit := 2
	if len(word) >= 3 && len(word) <= 4 {
		limit = 1
	}
	if len(word) < 3 || knownCommands[word] {
		return ""
	}
	best, bestDistance, bestLenDiff, tie := "", 3, 3, false
	for command := range knownCommands {
		lenDiff := len(word) - len(command)
		if lenDiff < 0 {
			lenDiff = -lenDiff
		}
		if lenDiff > limit {
			continue
		}
		distance := boundedEditDistance(word, command, limit)
		if distance > limit {
			continue
		}
		if lenDiff < bestLenDiff || (lenDiff == bestLenDiff && distance < bestDistance) {
			best, bestDistance, bestLenDiff, tie = command, distance, lenDiff, false
			continue
		}
		if lenDiff == bestLenDiff && distance == bestDistance && best != command {
			tie = true
		}
	}
	if tie {
		return ""
	}
	return best
}

// boundedEditDistance is Levenshtein distance over bytes, abandoned as soon
// as it exceeds limit (returning limit+1), so a long hostile word cannot turn
// a refusal into an unbounded computation.
func boundedEditDistance(a, b string, limit int) int {
	if a == b {
		return 0
	}
	if len(a) > len(b) {
		a, b = b, a
	}
	if len(b)-len(a) > limit {
		return limit + 1
	}
	previous := make([]int, len(a)+1)
	current := make([]int, len(a)+1)
	for i := range previous {
		previous[i] = i
	}
	for j := 1; j <= len(b); j++ {
		current[0] = j
		minimum := current[0]
		for i := 1; i <= len(a); i++ {
			cost := 1
			if a[i-1] == b[j-1] {
				cost = 0
			}
			deletion := previous[i] + 1
			insertion := current[i-1] + 1
			substitution := previous[i-1] + cost
			current[i] = deletion
			if insertion < current[i] {
				current[i] = insertion
			}
			if substitution < current[i] {
				current[i] = substitution
			}
			if current[i] < minimum {
				minimum = current[i]
			}
		}
		if minimum > limit {
			return limit + 1
		}
		previous, current = current, previous
	}
	return previous[len(a)]
}

var frictionLogPath string

// version is set for release builds with -ldflags. Keep dev builds useful by
// appending the VCS revision recorded by the Go toolchain when available.
var version = "dev"

func versionText(buildVersion, revision string) string {
	if buildVersion == "" {
		buildVersion = "dev"
	}
	if buildVersion == "dev" && revision != "" {
		buildVersion += "+" + revision
	}
	return "soho " + buildVersion + "\n"
}

func vcsRevision() string {
	info, ok := debug.ReadBuildInfo()
	if !ok {
		return ""
	}
	for _, setting := range info.Settings {
		if setting.Key == "vcs.revision" {
			return setting.Value
		}
	}
	return ""
}

// liveAgentsFriction adapts the raw agent list's DieError-equivalent panics
// at living command boundaries. The JS entry records non-empty DieErrors for
// these commands, while an empty message only preserves Herdr's exit code.
// The signature keeps env (its callers in other files pass it), so the
// service is built here, one per invocation.
func liveAgentsFriction(env platform.Env) []any {
	defer func() {
		if value := recover(); value != nil {
			exitErr, ok := value.(*platform.ExitError)
			if !ok {
				panic(value)
			}
			platform.DieFriction(exitErr.Msg, exitErr.Code)
		}
	}()
	svc := backend.New(env)
	raw := svc.Legacy.AgentListRaw(context.Background(), transport.Call{Timeout: herdr.Timeout}).Value
	return rawObjects(raw)
}

// rawObjects re-parses the raw JSON values a legacy raw listing returns, so
// callers that read the projection-free objects get the same tree the
// adapter's parsed result held. The values are the backend's own
// re-stringified objects, so a parse failure is unreachable.
func rawObjects(raw []json.RawMessage) []any {
	out := make([]any, 0, len(raw))
	for _, value := range raw {
		parsed, _ := jsonjs.Parse(value)
		out = append(out, parsed)
	}
	return out
}

// Run routes the native commands; any other dies 2 without probing a runtime (R1 retired the JS fallback).
func Run(args []string, env platform.Env) (code int) {
	defer observeRun(args, &code) // First, so it sees the code the recovery below sets.
	frictionLogPath = ""
	herdr.ResetCallerCheck()
	defer func() {
		value := recover()
		if value == nil {
			return
		}
		exitErr, ok := value.(*platform.ExitError)
		if !ok {
			panic(value)
		}
		if exitErr.Msg != "" {
			_, _ = fmt.Fprintf(platform.Stderr, "soho: %s\n", exitErr.Msg)
			if exitErr.Friction && frictionLogPath != "" {
				core.RecordFrictionError(exitErr.Msg, exitErr.Code, frictionLogPath)
			}
		}
		code = exitErr.Code
	}()
	if len(args) == 2 && args[0] == "hook" && args[1] == "stop" { // The hook derives its transport and caller under checkCtx.
		return cmdHookStop(job.WithoutLaunchLocators(env), hookStopCwd())
	}
	env = enforceBackgroundJobIdentity(args, env)
	refuseOrchestratorChild(args, env)
	env = adoptDispatchParentSession(args, env) // A dispatch from a roster-less Core child adopts its registered orchestrator parent's session (SOH-545); every other command and every terminal with a roster of its own is untouched.
	// Exact command help does not load configuration, state, or transport.
	// Keep the existing NOWRITE policy for every invocation.
	if len(args) == 2 && knownCommands[args[0]] && (args[1] == "--help" || args[1] == "-h") && env.Get("SOHO_NOWRITE") != "1" {
		_, _ = io.WriteString(platform.Stdout, commandHelp(args[0]))
		return 0
	}
	// promote is retired: the sub-orchestrator role it promoted is gone, so
	// every invocation answers with the fixed refusal, before any transport,
	// NOWRITE or caller gate and before any read or write of its own; the
	// answer is the same on every path. The name stays registered
	// (knownCommands and the dispatch case) only to route here; arguments
	// never change the refusal.
	if len(args) > 0 && args[0] == "promote" {
		return cmdPromoteRetired()
	}
	// Reject malformed compact help before reaching the generic help shortcut
	// or consulting a Core terminal. Exact two-token help is handled above.
	if env.Get("SOHO_TRANSPORT") == "hc" && len(args) > 2 && args[0] == "compact" &&
		(args[1] == "--help" || args[1] == "-h") {
		platform.Die("compact help does not accept extra arguments", 2)
	}
	// Machine-wide inventory owns its read-only bootstrap; it must not
	// enter caller, managed-job, current-project or friction setup.
	if len(args) > 0 && args[0] == "inventory" {
		return cmdInventory(args[1:], job.WithoutLaunchLocators(env))
	}
	// The host snapshot is another standalone read: it loads no config,
	// state, caller identity or transport, so it runs without Herdr and
	// under NOWRITE on every supported build.
	if len(args) > 0 && args[0] == "pressure" {
		return cmdPressure(args[1:])
	}
	if len(args) == 1 && args[0] == "--version" {
		_, _ = io.WriteString(platform.Stdout, versionText(version, vcsRevision()))
		return 0
	}
	if len(args) == 2 && args[0] == "capabilities" && args[1] == "--json" {
		// transport is the configured worker transport for this directory
		// (DJA-603); the other fields are fixed for this binary.
		cwd, _ := os.Getwd()
		_, _ = fmt.Fprintf(platform.Stdout, "{\"schema\":1,\"worker_collaboration\":1,\"ephemeral_job\":1,\"job_events\":1,\"inventory\":1,\"report_json\":1,\"team_json\":1,\"config_dry_run\":1,\"config_unset\":1,\"roster_workers\":1,\"roster_detached\":1,\"release_json\":1,\"queue\":1,\"transport\":%q}\n", core.TransportModeAt(env, cwd))
		return 0
	}

	// evidence routes locally before backend discovery, configuration and
	// state: it reads the supplied inventory only and works under NOWRITE.
	if len(args) > 0 && args[0] == "evidence" {
		return evidencepkg.Run(args[1:], platform.Stdout, platform.Stderr)
	}

	// The job start's private launch locators are read once here and
	// dropped from the environment every command uses and hands to its
	// external processes; only the job supervisor and the team commands it
	// runs and binds use them, explicitly (internal/job/locator.go,
	// internal/job/managed.go).
	launch := job.ReadLaunchLocators(env)
	env = job.WithoutLaunchLocators(env)
	decisionEnv := env.Clone()

	// The SoHo panel runs outside a Herdr terminal. A roster --json caller
	// with no transport identity takes the read-only detached path after the
	// private locators are dropped, so its hc child cannot inherit them, and
	// before caller, friction, state or transport setup; every other form
	// keeps its existing refusal (SOH-451).
	if len(args) >= 2 && args[0] == "roster" {
		cwd, _ := os.Getwd()
		if runDetachedRoster(args[1:], env, cwd) {
			return 0
		}
	}
	command := ""
	if len(args) != 0 {
		command = args[0]
	}
	core.SetFrictionCommand(command)

	if command == "bind" {
		if decisionEnv.Get("SOHO_NOWRITE") == "1" {
			dieNowriteGenericRefusal(command, args)
		}
		bindCwd, _ := os.Getwd()
		return cmdBind(args[1:], decisionEnv, bindCwd)
	}
	if command == "mutation-guard" {
		if decisionEnv.Get("SOHO_NOWRITE") == "1" {
			dieNowriteGenericRefusal(command, args)
		}
		if len(args) > 1 && (args[1] == "--help" || args[1] == "-h") {
			_, _ = io.WriteString(platform.Stdout, commandHelp(command))
			return 0
		}
		return runMutationGuard(args[1:], decisionEnv)
	}
	// gocacheprog is the internal GOCACHEPROG child: go starts it as a
	// subprocess, so it runs before configuration, transport and NOWRITE
	// gates, exactly like mutation-guard.
	if command == "gocacheprog" {
		return runGocacheprog(args[1:])
	}
	// gate needs no Herdr context and no configuration: like mutation-guard
	// it runs before the project is read and before the transport guard. It
	// writes its four artifacts, so SOHO_NOWRITE=1 refuses it.
	if command == "gate" {
		if decisionEnv.Get("SOHO_NOWRITE") == "1" {
			dieNowriteGenericRefusal(command, args)
		}
		if len(args) > 1 && (args[1] == "--help" || args[1] == "-h") {
			_, _ = io.WriteString(platform.Stdout, commandHelp(command))
			return 0
		}
		// Hand the gate the caller's current task number the way it
		// hands its child the turn file, for the run and no longer.
		previousTask, hadPreviousTask := os.LookupEnv(gate.QueueTaskEnvVar)
		if task := queueTaskForEnv(decisionEnv); task > 0 {
			_ = os.Setenv(gate.QueueTaskEnvVar, strconv.FormatInt(task, 10))
			defer func() {
				if hadPreviousTask {
					_ = os.Setenv(gate.QueueTaskEnvVar, previousTask)
				} else {
					_ = os.Unsetenv(gate.QueueTaskEnvVar)
				}
			}()
		}
		return gate.Run(args[1:], platform.Stdout, platform.Stderr)
	}
	// queue needs no Herdr context and no configuration: like gate it runs
	// before the project is read and before the transport guard, so it
	// works outside Herdr on either transport. `run` writes tickets and
	// slot records, so SOHO_NOWRITE=1 refuses it; `status` and `weights`
	// never write and are admitted under NOWRITE in both forms. Its
	// machine keys are read from the user configuration file only.
	if command == "queue" {
		isStatus := len(args) > 1 && args[1] == "status"
		if decisionEnv.Get("SOHO_NOWRITE") == "1" && !isStatus && !(len(args) > 1 && args[1] == "weights") {
			dieNowriteGenericRefusal(command, args)
		}
		if len(args) > 1 && (args[1] == "--help" || args[1] == "-h") {
			_, _ = io.WriteString(platform.Stdout, commandHelp(command))
			return 0
		}
		queueConfig, code := buildQueueRunConfig(decisionEnv)
		if code != 0 {
			return code
		}
		if isStatus {
			return queuepkg.Status(args[1:], queueConfig, platform.Stdout, platform.Stderr)
		}
		return queuepkg.Run(args[1:], queueConfig, platform.Stdout, platform.Stderr)
	}
	// once needs no Herdr context and no configuration load: like queue it
	// runs before the project is read and before the transport guard, so
	// it works outside Herdr on either transport. --check never writes and
	// is admitted under SOHO_NOWRITE=1; a run writes a record, so the
	// generic read-only refusal applies to it (cmdOnce parses first so a
	// bad invocation still exits 2).
	if command == "once" {
		onceCwd, _ := os.Getwd()
		return cmdOnce(args[1:], decisionEnv, onceCwd)
	}
	var configCtx *core.Config
	commandCwd, _ := os.Getwd()
	// A team command the bound job supervisor runs reads its user
	// configuration from the supervisor's explicit selection, and only
	// when the private launch binding proves it (internal/job/managed.go);
	// every other command selects from its environment as always. A team
	// command whose parent is a job supervisor (or could not be told
	// apart from one) without a binding that holds stops here, before any
	// read or write of its own, instead of acting with the environment's
	// configuration.
	var userSel core.UserSelection
	if launch.Present {
		sel, outcome := job.ManagedSelection(args, launch, decisionEnv, commandCwd)
		if outcome == job.ManagedRefused {
			platform.Die(command+": the job supervisor's launch binding does not hold", 2)
		}
		userSel = sel
	}
	var commandConfig *core.Config
	modelOpenCode := command == "model" && len(args) > 2 && args[1] == "opencode" && args[2] != ""
	if modelOpenCode {
		ctx := core.LoadMetadataConfigFor(decisionEnv, commandCwd, userSel)
		commandConfig = &ctx
	}
	readOnlyRejectedDoctor := command == "doctor" && decisionEnv.Get("SOHO_NOWRITE") == "1" && len(args) > 1
	if !readOnlyRejectedDoctor && (command == "review-snapshot" || command == "config" || command == "session" || command == "roles" || command == "role" || command == "explain" || command == "layout-plan" || command == "regrid" || command == "tab-label" || command == "stats" || command == "metrics" || command == "collect" || command == "setup" || command == "release" || command == "accept" || command == "doctor" || command == "init" || command == "spawn" || command == "dispatch" || command == "resume" || command == "run" || command == "lint" || command == "wait" || command == "status" || command == "validate" || command == "model-set" || command == "handoff") {
		ctx := core.LoadConfigFor(decisionEnv, commandCwd, userSel)
		configCtx = &ctx
	}
	if command == "env" {
		ctx := core.LoadConfigFor(decisionEnv, commandCwd, userSel)
		configCtx = &ctx
	}
	if command == "send" || command == "find" || command == "collaborate" {
		ctx := core.LoadConfigFor(decisionEnv, commandCwd, userSel)
		commandConfig = &ctx
	}
	// The worker transport is resolved from the configuration this command
	// loaded and travels in the environment (DJA-604 stage 2b): every
	// downstream backend.New(env) and the hc entry guard below see the
	// resolved mode, and child processes that inherit the env keep it.
	effectiveCfg := commandConfig
	if effectiveCfg == nil {
		effectiveCfg = configCtx
	}
	// Preserve whether the selector was absent before transportModeFor
	// records the resolved default in both environments. A native id is
	// diagnostic evidence only; it never selects a transport or caller.
	nativeTransportUnselected := false
	if decisionEnv.Get("SOHO_TRANSPORT") == "" && decisionEnv.Get("HERDR_ENV") != "1" && decisionEnv.Get("HC_TERMINAL_ID") != "" {
		selectorCfg := effectiveCfg
		if selectorCfg == nil {
			ctx := core.LoadMetadataConfigFor(decisionEnv, commandCwd, userSel)
			selectorCfg = &ctx
		}
		entry, exists := selectorCfg.Entries["transport"]
		nativeTransportUnselected = !exists || entry.Source == "defaults"
	}
	transportMode := transportModeFor(effectiveCfg, env, decisionEnv, commandCwd)
	if modelOpenCode && transportMode != "hc" {
		selector, err := core.OpenCodeTUIProfile(effectiveCfg, decisionEnv)
		if err != nil {
			platform.Die(err.Error(), 2)
		}
		decisionEnv["SOHO_OPENCODE_TUI_PROFILE"] = selector
	}
	// The hc entry guard: under transport=hc only the read side and the
	// explicitly allowed commands run; every other command dies here, before
	// any read or write of its own, with the one fixed line. An unknown
	// command keeps its own unknown-command diagnostic below.
	if transportMode == "hc" && (knownCommands[command] || command == "plugin") && !hcCommandAllowed(command) {
		platform.Die(fmt.Sprintf("%s does not support transport=hc yet; set transport=herdr or see DJA-604", command), 2)
	}
	// A writing job subcommand under NOWRITE dies with the job-specific
	// message before the generic refusal; the five read subcommands (and
	// their flags) pass through nowriteReadInvocation below.
	if decisionEnv.Get("SOHO_NOWRITE") == "1" && command == "job" && len(args) > 1 && !nowriteJobRead(args[1:]) {
		platform.Die("SOHO_NOWRITE=1 is read-only: job "+args[1]+" writes; only job status, wait, events, collect and list run", 2)
	}
	if decisionEnv.Get("SOHO_NOWRITE") == "1" && !nowriteReadInvocation(args) {
		dieNowriteGenericRefusal(command, args)
	}
	if command == "help" && len(args) > 1 {
		// help <command> prints what <command> --help prints (SOH-307);
		// help help, help --help and help -h print help's own line.
		if args[1] == "--help" || args[1] == "-h" {
			args[1] = "help"
		}
		if args[1] != "help" && !knownCommands[args[1]] {
			platform.Die(unknownCommandMessage(args[1]), 2)
		}
		_, _ = io.WriteString(platform.Stdout, commandHelp(args[1]))
		return 0
	}
	if command == "help" || command == "-h" || command == "--help" || command == "" {
		_, _ = io.WriteString(platform.Stdout, usage)
		return 0
	}
	if command == "plugin" {
		if len(args) < 2 || (args[1] != "bridge" && args[1] != "board" && args[1] != "clipboard" && args[1] != "picker" && args[1] != "team") {
			return pluginpkg.PluginCommand(args[1:], env, platform.Current(), "", "")
		}
		input := ""
		if args[1] == "clipboard" {
			data, err := io.ReadAll(os.Stdin)
			if err != nil {
				fmt.Fprintf(platform.Stderr, "soho plugin: cannot read clipboard input: %s\n", err)
				return 2
			}
			input = string(data)
		}
		executable, err := os.Executable()
		if err != nil && (args[1] == "bridge" || args[1] == "picker" || args[1] == "board" || args[1] == "team") {
			fmt.Fprintf(platform.Stderr, "soho plugin: cannot resolve executable: %s\n", err)
			return 4
		}
		return pluginpkg.PluginCommand(args[1:], env, platform.Current(), executable, input)
	}
	if !knownCommands[command] {
		platform.Die(unknownCommandMessage(command), 2)
	}
	// The first argument after a known command asks for that command's usage
	// lines; --help anywhere else is a regular argument (a send message may
	// contain "--help").
	if len(args) > 1 && (args[1] == "--help" || args[1] == "-h") {
		_, _ = io.WriteString(platform.Stdout, commandHelp(command))
		return 0
	}
	if command == "doctor" || command == "init" || command == "hook" {
		doctor.BuildVersion = version
	}
	if command == "hook" {
		return cmdHook(args[1:], decisionEnv, commandCwd)
	}
	if command == "roster" || command == "friction" || command == "title" || command == "clean" || command == "feedback" || command == "regrid" || command == "tab-label" || command == "release" || command == "accept" || command == "reopen" || command == "spawn" || command == "dispatch" || command == "resume" || command == "run" || command == "collect" || command == "init" || command == "wait" || command == "status" || command == "compact" || command == "model-set" || command == "copies" || command == "gc" || command == "procs" || command == "tmp" || command == "worktree" {
		ctx := core.LoadConfigFor(decisionEnv, commandCwd, userSel)
		commandConfig = &ctx
		// The herdr environment check belongs to the herdr transport: under
		// hc there is no HERDR_ENV to require and no herdr binary to demand
		// (DJA-604 stage 2b); the read side runs on the hc backend.
		if transportMode != "hc" {
			if nativeTransportUnselected {
				platform.Die("not running inside Herdr (HERDR_ENV != 1); HC_TERMINAL_ID is present; select the native transport with SOHO_TRANSPORT=hc or soho config set transport hc", 2)
			}
			herdr.RequireEnv(decisionEnv, platform.Current(), os.Getpid(), nil)
		}
		frictionLogPath = ""
		// Under hc no friction state is initialized before the command's
		// own validation: a rejected HC init/title must not create state
		// merely because the herdr binary happens to be installed
		// (DJA-611 D4).
		if transportMode == "hc" && command != "init" && command != "title" && !core.Nowrite(decisionEnv) {
			// StateDirPath uses the command's hc session resolver, but StateRoot
			// can update .gitignore. Resolve with a read-only clone and leave
			// caller failures to the command itself. Init/title validate a
			// stricter caller and project root, so do not guess their path here.
			// Known limit (R395 F1): this is a lookup of its own, so a caller
			// whose hc session changes between it and the command's lookup
			// would log the command's warnings in the previous session's
			// existing friction.log; nothing is created either way.
			func() {
				defer func() {
					if value := recover(); value != nil {
						if _, ok := value.(*platform.ExitError); !ok {
							panic(value)
						}
					}
				}()
				readEnv := decisionEnv.Clone()
				readEnv["SOHO_NOWRITE"] = "1"
				sd := core.StateDirPath(commandConfig, readEnv, commandCwd)
				if info, err := os.Stat(sd); err == nil && info.IsDir() {
					frictionLogPath = filepath.Join(sd, "friction.log")
				}
			}()
		} else if transportMode != "hc" {
			if !core.Nowrite(decisionEnv) {
				if _, found := platform.FindExecutable("herdr", decisionEnv, platform.Current()); found {
					if command == "release" || command == "reopen" || command == "accept" || command == "dispatch" || command == "compact" {
						// Preserve StateDir's existing safety refusals, which run
						// before any initialization or gitignore update.
						_, _, formerWaiting := core.FormerStateWaiting(commandConfig, decisionEnv, commandCwd)
						if core.StateInSkill(commandConfig, decisionEnv, commandCwd) != "" || formerWaiting {
							core.StateDir(commandConfig, decisionEnv, commandCwd)
						}
						// An unknown worker must not initialize state just to log
						// the refusal. Existing state keeps its friction log.
						sd := core.StateDirPath(commandConfig, decisionEnv, commandCwd)
						if info, err := os.Stat(sd); err == nil && info.IsDir() {
							if command == "dispatch" || command == "compact" {
								// Existing state keeps the usual phase initialization; a missing
								// dir is left for dispatch/compact's own refusal.
								frictionLogPath = filepath.Join(core.StateDir(commandConfig, decisionEnv, commandCwd), "friction.log")
							} else {
								frictionLogPath = filepath.Join(sd, "friction.log")
							}
						}
					} else {
						// Local init does no state discovery here: WorkspaceID would
						// query the legacy pane and could replace the pure state
						// admission diagnostic, and an early friction sink could
						// write before admission. CmdInit runs the admission checks
						// and caller gate first, then resolves state itself.
						localInit := command == "init" && commandConfig != nil &&
							setup.LocalStateSetupInEffect(platform.StateProjectRoot(decisionEnv, commandCwd), commandConfig, decisionEnv)
						if !localInit {
							frictionLogPath = filepath.Join(core.StateDir(commandConfig, decisionEnv, commandCwd), "friction.log")
						}
					}
				}
			}
		}
	}
	if command == "wait" || command == "status" || command == "accept" {
		waitpkg.SetFrictionLogFile(frictionLogPath)
	}
	if command == "collect" && transportMode != "hc" {
		frictionLogPath = ""
		if !core.Nowrite(decisionEnv) {
			if _, found := platform.FindExecutable("herdr", decisionEnv, platform.Current()); found {
				frictionLogPath = filepath.Join(core.StateDir(configCtx, decisionEnv, commandCwd), "friction.log")
			}
		}
	}
	if command == "resume" {
		return cmdResume(args[1:], configCtx, decisionEnv, commandCwd)
	}
	if command == "review-snapshot" || command == "review-context" {
		return reviewSnapshotOrContext(command, args, configCtx, decisionEnv, commandCwd)
	}
	if command == "mutation-copy" {
		return runMutationCopy(args[1:], decisionEnv)
	}
	if command == "mutation-run" {
		return runMutationRun(args[1:], decisionEnv)
	}
	if command == "config" || command == "session" {
		if command == "config" {
			if len(args) > 1 && args[1] == "set" {
				core.CmdConfigSet(args[2:], configCtx, decisionEnv, commandCwd)
			} else if len(args) > 1 && args[1] == "unset" {
				core.CmdConfigUnset(args[2:], decisionEnv, commandCwd)
			} else if len(args) > 1 && args[1] == "get" {
				cmdConfigGet(args[2:], configCtx, decisionEnv, commandCwd)
			} else {
				core.CmdConfig(configCtx, decisionEnv, commandCwd)
			}
			return 0
		}
		core.CmdSession(args[1:], configCtx, decisionEnv, commandCwd)
		return 0
	}
	if command == "setup" {
		ctx := core.LoadConfigFor(decisionEnv, commandCwd, userSel)
		setup.BuildVersion = version
		setup.CmdSetup(args[1:], &ctx, decisionEnv, commandCwd)
		return 0
	}
	if command == "doctor" {
		doctor.CmdDoctor(args[1:], configCtx, decisionEnv, commandCwd)
		return 0
	}
	if command == "init" {
		doctor.CmdInit(configCtx, decisionEnv, commandCwd)
		return 0
	}
	ctx := commandConfig
	if ctx == nil {
		ctx = configCtx
	}
	switch command {
	case "collaborate":
		if decisionEnv.Get("HERDR_WORKSPACE_ID") == "" {
			decisionEnv["HERDR_WORKSPACE_ID"] = core.WorkspaceID(ctx, decisionEnv, commandCwd)
		}
		return cmdCollaborate(args[1:], ctx, decisionEnv, commandCwd)
	case "capabilities":
		platform.Die("usage: capabilities --json", 2)
	case "report":
		return cmdReport(args[1:], decisionEnv, commandCwd)
	case "job":
		// The job family loads no Herdr environment, never calls Herdr and
		// leaves frictionLogPath empty (it runs outside Herdr).
		return cmdJob(args[1:], decisionEnv, commandCwd, launch)
	case "kinds":
		kinds.CmdKinds(decisionEnv, platform.Current())
		return 0
	case "models":
		return cmdModels(args[1:], decisionEnv)
	case "model":
		return cmdModel(args[1:], decisionEnv)
	case "model-set":
		return cmdModelSet(args[1:], ctx, decisionEnv, commandCwd)
	case "env":
		cmdEnv(configCtx, decisionEnv, commandCwd)
		return 0
	case "roster":
		cmdRoster(args[1:], ctx, decisionEnv, commandCwd)
		return 0
	case "friction":
		cmdFriction(args[1:], ctx, decisionEnv, commandCwd)
		return 0
	case "title":
		cmdTitle(args[1:], ctx, decisionEnv, commandCwd)
		return 0
	case "handoff":
		return cmdHandoff(args[1:], ctx, decisionEnv, commandCwd)
	case "clean":
		cmdClean(args[1:], ctx, decisionEnv, commandCwd)
		return 0
	case "copies":
		return cmdCopies(args[1:], ctx, decisionEnv, commandCwd)
	case "procs":
		return cmdProcs(args[1:], ctx, decisionEnv, commandCwd)
	case "gc":
		return cmdGc(args[1:], ctx, decisionEnv, commandCwd)
	case "tmp":
		return cmdTmp(args[1:], ctx, decisionEnv, commandCwd)
	case "worktree":
		return cmdWorktree(args[1:], ctx, decisionEnv, commandCwd)
	case "release", "accept":
		return cmdReleaseOrAccept(command, args[1:], ctx, decisionEnv, commandCwd)
	case "reopen":
		return cmdReopen(args[1:], ctx, decisionEnv, commandCwd)
	case "feedback":
		return cmdFeedback(args[1:], ctx, decisionEnv, commandCwd)
	case "spawn":
		spawn.CmdSpawn(args[1:], ctx, decisionEnv, commandCwd)
		return 0
	case "dispatch":
		return cmdDispatch(args[1:], ctx, decisionEnv, commandCwd)
	case "compact":
		return cmdCompact(args[1:], ctx, decisionEnv, commandCwd)
	case "run":
		return cmdRun(args[1:], ctx, decisionEnv, commandCwd)
	case "roles":
		if len(args) == 2 && args[1] == "--json" {
			// The panel's extended read reuses doctor's first-run predicate:
			// team_exists is its negation, with no second rule to drift.
			ctx := configCtx
			if ctx == nil {
				loaded := core.LoadConfigFor(decisionEnv, commandCwd, userSel)
				ctx = &loaded
			}
			core.CmdRolesPanelJSON(ctx, decisionEnv, commandCwd, !doctor.ProjectIsFirstRun(ctx, decisionEnv, commandCwd))
		} else {
			cmdRoles(args[1:], decisionEnv, commandCwd)
		}
		return 0
	case "role":
		cmdRole(args[1:], decisionEnv, commandCwd)
		return 0
	case "explain":
		cmdExplain(args[1:], ctx, decisionEnv, commandCwd)
		return 0
	case "send":
		if transportMode == "hc" {
			return cmdSendHc(args[1:], ctx, decisionEnv, commandCwd)
		}
		return peer.CmdSend(args[1:], ctx, decisionEnv, commandCwd)
	case "find":
		return peer.CmdFind(args[1:], decisionEnv)
	case "layout-plan":
		return cmdLayoutPlan(args[1:], ctx, decisionEnv, commandCwd)
	case "regrid":
		return cmdRegrid(args[1:], ctx, decisionEnv, commandCwd)
	case "promote":
		// Unreachable behind the early refusal above; the registered route
		// answers with the same retirement refusal.
		return cmdPromoteRetired()
	case "tab-label":
		return cmdTabLabel(args[1:], ctx, decisionEnv, commandCwd)
	case "stats":
		return stats.CmdStats(args[1:], stats.CommandContext{Config: ctx, Env: decisionEnv, Cwd: commandCwd, FrictionLog: frictionLogPath})
	case "metrics":
		return metrics.CmdMetrics(args[1:], metrics.CommandContext{Config: ctx, Env: decisionEnv, Cwd: commandCwd, FrictionLog: frictionLogPath})
	case "collect":
		code := stats.CmdCollect(args[1:], stats.CommandContext{Config: ctx, Env: decisionEnv, Cwd: commandCwd, FrictionLog: frictionLogPath})
		if code == 0 {
			collectGitCheck(args[1:], ctx, decisionEnv, commandCwd, frictionLogPath)
		}
		return code
	case "wait":
		core.PressureWarnThrottled(ctx, decisionEnv, commandCwd)
		return waitpkg.CmdWaitWithGuardOrigin(args[1:], ctx, decisionEnv, commandCwd, snapshotOriginMatchesContext)
	case "status":
		core.PressureWarnThrottled(ctx, decisionEnv, commandCwd)
		return waitpkg.CmdStatus(args[1:], ctx, decisionEnv, commandCwd)
	case "lint":
		return cmdLint(args[1:], ctx, decisionEnv, commandCwd)
	case "validate":
		return cmdValidate(args[1:], ctx, decisionEnv, commandCwd)
	case "install":
		return cmdInstall(args[1:], decisionEnv)
	case "update":
		return cmdUpdate(args[1:], decisionEnv)
	case "release-status":
		return cmdReleaseStatus(args[1:], decisionEnv)
	case "task":
		return cmdTask(args[1:], decisionEnv, commandCwd)
	}
	// A registered command without a native case dies with the same
	// diagnostic as an unknown one: nothing is probed or executed.
	platform.Die(unknownCommandMessage(command), 2)
	return 2
}

// cmdPressure prints one versioned JSON snapshot of read-only host data.
// The OS reads are bounded and owned by hostpressure; misuse exits 2 before
// any read, and a valid snapshot exits 0 even when every metric is
// unavailable.
func cmdPressure(args []string) int {
	if len(args) == 1 && (args[0] == "--help" || args[0] == "-h") {
		_, _ = io.WriteString(platform.Stdout, commandHelp("pressure"))
		return 0
	}
	if len(args) != 1 || args[0] != "--json" {
		platform.Die("usage: soho pressure --json", 2)
	}
	body, err := json.Marshal(hostpressure.Collect(platform.Now()))
	if err != nil {
		platform.Die("pressure: unavailable", 4)
	}
	if _, err := platform.Stdout.Write(append(body, '\n')); err != nil {
		platform.Die("pressure: unavailable", 4)
	}
	return 0
}

// transportModeFor resolves the worker transport for the configuration a
// command loaded and records it on the env the command and its helpers
// receive (DJA-604 stage 2b): every downstream backend.New(env) sees the
// resolved mode. A command that loads no configuration resolves it from the
// file layers at cwd (core.TransportModeAt), so a project file selecting hc
// reaches the guard for every command, not only the config-loading ones. It
// returns the resolved mode.
func transportModeFor(ctx *core.Config, env, decisionEnv platform.Env, cwd string) string {
	var mode string
	if ctx != nil {
		mode = core.TransportMode(ctx, decisionEnv)
	} else {
		mode = core.TransportModeAt(decisionEnv, cwd)
	}
	env["SOHO_TRANSPORT"] = mode
	decisionEnv["SOHO_TRANSPORT"] = mode
	return mode
}

// hcCommandAllowed lists the commands that run under transport=hc
// (DJA-604): the five transport commands (status, wait, spawn, dispatch,
// release), the housekeeping commands (copies, gc, procs, friction, roster,
// collect), collaborate (without identity verification yet), the
// diagnostics and configuration commands (doctor, config, explain,
// capabilities), the usage and version invocations, the advisory hook, and
// the commands that never touch the transport (kinds, models, model, roles,
// role, lint, install, update, env, stats — env reports the herdr version
// through a one-shot external binary call, stats reads only state files).
// is refused at the entry with the guard's line.
// setup skips TUI plugin migration; mutation-copy uses the guarded copier.
func hcCommandAllowed(command string) bool {
	switch command {
	case "send":
		// Native peer send (SOH-629): cmdSendHc resolves the roster name
		// and sends through Core; the assignment form delegates to the
		// peer package's hc delivery.
		return true
	case "model-set":
		// hc keys accepts single characters and "space", so /model and
		// /thinking are typed one key at a time on the worker's terminal.
		return true
	case "mutation-copy", "mutation-run", "review-snapshot", "session", "review-context":
		return true
	case "", "help", "-h", "--help":
		return true
	case "status", "wait", "spawn", "dispatch", "run", "compact", "release", "accept", "reopen", "collaborate", "doctor", "config", "explain", "capabilities", "report", "release-status":
		return true
	case "copies", "gc", "procs", "friction", "roster", "collect":
		// The housekeeping commands (DJA-604): they read and write soho's own
		// state, and reach the transport only through its neutral reads (the
		// terminal state, the terminal listing, the recent output); gc and
		// procs never close or signal a terminal.
		return true
	case "tmp", "worktree":
		// The temporary and worktree lifecycle commands (SOH-581): they
		// create and register resources under the project root and read and
		// write soho's own state; they never touch the worker transport.
		return true
	case "kinds", "models", "model", "roles", "role", "lint", "install", "update", "env", "validate", "setup", "stats", "once", "task":
		// validate never touches the worker transport: it reads the project's
		// VALIDATION.md and runs its declared test layers through sh, like env
		// runs the herdr binary version probe, never the transport.
		return true
	case "inventory":
		return true
	case "init", "title":
		// The explicit init/title support the private orchestrator record
		// on the hc transport (DJA-611 D4); their NOWRITE refusal and the
		// hc validation before any state write keep their boundaries.
		return true
	case "handoff":
		// Handing the session's orchestration to another terminal
		// (SOH-504): it reads the caller and the target, labels the target,
		// rewrites the private orchestrator record, lists the live terminals
		// and closes the caller's recorded wakes through the transport.
		return true
	case "hook":
		// Advisory and never blocking: an exit 2 from a UserPromptSubmit
		// hook would block the host assistant's prompt.
		return true
	}
	return false
}

func dieNowriteGenericRefusal(command string, args []string) {
	shown, extra := command, ""
	if command == "" {
		shown = "(none)"
	} else if len(args) > 1 {
		count := len(args) - 1
		noun := "argument"
		if count > 1 {
			noun = "arguments"
		}
		extra = fmt.Sprintf(" (%d extra %s not allowed)", count, noun)
	}
	platform.Die("soho: SOHO_NOWRITE=1 is read-only: only these invocations run (the plugin's reads): "+nowriteReadList()+"; rejected: "+shown+extra+" — unset SOHO_NOWRITE to write", 2)
}

// nowriteReadShape is one invocation shape admitted under
// SOHO_NOWRITE=1. The refusal message and the admission gate share this
// one table (SOH-527): each entry carries the human-readable label the
// message prints and the predicate that admits the shape, with the
// command it belongs to, so a newly admitted shape cannot be admitted
// without also being named in the refusal. Matching receives the full
// argv; every predicate below reproduces the shape the pre-table switch
// admitted, including through the same sub-classifiers.
type nowriteReadShape struct {
	label   string
	command string
	match   func(args []string) bool
}

var nowriteReadShapes = []nowriteReadShape{
	{label: "'doctor'", command: "doctor", match: func(args []string) bool {
		return nowriteBareOrReviewContext(args)
	}},
	{label: "'roster [--scope workspace|server] [--json]'", command: "roster", match: func(args []string) bool {
		_, _, ok := rosterArgs(args[1:])
		return ok
	}},
	{label: "'explain'", command: "explain", match: func(args []string) bool {
		return nowriteBareOrReviewContext(args)
	}},
	{label: "'config [get <key>]'", command: "config", match: func(args []string) bool {
		return len(args) == 1 || (len(args) == 3 && args[1] == "get" && args[2] != "")
	}},
	{label: "'config set <key> <value> --dry-run [--json]'", command: "config", match: func(args []string) bool {
		// Only the write-free preview runs under the read-only gate; unset
		// and a real set are refused. --dry-run must be present, every other
		// token is the set grammar the preview validates itself.
		return nowriteConfigSetDryRun(args[1:])
	}},
	{label: "'inventory --json'", command: "inventory", match: func(args []string) bool {
		return len(args) == 2 && args[1] == "--json"
	}},
	{label: "'pressure --json'", command: "pressure", match: func(args []string) bool {
		return len(args) == 2 && args[1] == "--json"
	}},
	{label: "'hook reminder|doctor|inbound [--codex|--pi]', 'hook feedback', 'hook stop'", command: "hook", match: func(args []string) bool {
		// Advisory and never blocking: an exit 2 from a UserPromptSubmit
		// hook would block the host assistant's prompt. The --codex/--pi
		// forms run the same check and reminder or doctor, so they pass the
		// gate too: a hook never fails or blocks a prompt because of the
		// read-only refusal. The feedback nudge (SOH-669) passes in its
		// one-argument form only; under this gate it writes nothing and
		// stays silent (cmdHookFeedback).
		if len(args) == 2 && (args[1] == "feedback" || args[1] == "stop") {
			return true
		}
		sub := len(args) >= 2 && (args[1] == "reminder" || args[1] == "doctor" || args[1] == "inbound")
		if !sub {
			return false
		}
		return len(args) == 2 || (len(args) == 3 && (args[2] == "--codex" || args[2] == "--pi"))
	}},
	{label: "'report <agent>|--file <path> [--json]'", command: "report", match: func(args []string) bool {
		_, ok := parseReportArgs(args[1:])
		return ok
	}},
	{label: "'job status|wait|events|collect --id <id> [flags]'", command: "job", match: func(args []string) bool {
		return nowriteJobRead(args[1:])
	}},
	{label: "'job list [--state <state>]'", command: "job", match: func(args []string) bool {
		return nowriteJobRead(args[1:])
	}},
	{label: "'review-context <range> [--cwd <dir>] without --out'", command: "review-context", match: func(args []string) bool {
		return nowriteBareOrReviewContext(args)
	}},
	{label: "'roles [--json]'", command: "roles", match: func(args []string) bool {
		return len(args) == 1 || (len(args) == 2 && args[1] == "--json")
	}},
	{label: "'friction' with the read options --since, --level, --command, --agent, --summary, --patterns, --json", command: "friction", match: func(args []string) bool {
		return nowriteFlagOnly(args[1:], []string{"--since", "--level", "--command", "--agent"}, []string{"--summary", "--patterns", "--json"})
	}},
	{label: "'collect <agent> [--lines N] [--verify]'", command: "collect", match: func(args []string) bool {
		return nowriteCollectRead(args[1:])
	}},
	{label: "'copies'", command: "copies", match: func(args []string) bool {
		return nowriteBareOrReviewContext(args)
	}},
	{label: "'procs'", command: "procs", match: func(args []string) bool {
		return nowriteBareOrReviewContext(args)
	}},
	{label: "'status [agents...]'", command: "status", match: func(args []string) bool {
		for _, agent := range args[1:] {
			if agent == "" || strings.HasPrefix(agent, "-") {
				return false
			}
		}
		return true
	}},
	{label: "'gc' without --yes [--older-than <hours>] [--include-unregistered] [--verbose]", command: "gc", match: func(args []string) bool {
		return nowriteFlagOnly(args[1:], []string{"--older-than"}, []string{"--include-unregistered", "--verbose"})
	}},
	{label: "'collaborate status <assignment> [--json]'", command: "collaborate", match: func(args []string) bool {
		return len(args) >= 3 && len(args) <= 4 && args[1] == "status" && args[2] != "" && !strings.HasPrefix(args[2], "-") && (len(args) == 3 || args[3] == "--json")
	}},
	{label: "'capabilities --json'", command: "capabilities", match: func(args []string) bool {
		return len(args) == 2 && args[1] == "--json"
	}},
	{label: "'update --check [--json] [--channel stable|rc]'", command: "update", match: func(args []string) bool {
		return nowriteUpdateCheck(args[1:])
	}},
	{label: "'update --plan [--json] [--channel stable|rc] [--version vTAG]'", command: "update", match: func(args []string) bool {
		return nowriteUpdateCheck(args[1:])
	}},
	{label: "'release-status [--json] [--branch <name>] [--no-pr]'", command: "release-status", match: func(args []string) bool {
		return nowriteReleaseStatus(args[1:])
	}},
	{label: "'handoff --plan <terminal>'", command: "handoff", match: func(args []string) bool {
		// SOH-729: only the --plan preview runs here — exactly one terminal
		// argument that does not start with "-", plus --plan, before or
		// after the terminal. The real handoff and every other shape stay
		// refused.
		return len(args) == 3 &&
			((args[2] == "--plan" && args[1] != "" && !strings.HasPrefix(args[1], "-")) ||
				(args[1] == "--plan" && args[2] != "" && !strings.HasPrefix(args[2], "-")))
	}},
	{label: "'task list [--project <dir>] [--all] [--done] [--json]'", command: "task", match: func(args []string) bool {
		return len(args) > 1 && args[1] == "list" && nowriteTaskList(args[2:])
	}},
	{label: "'task show <n> [--json]'", command: "task", match: func(args []string) bool {
		return len(args) > 1 && args[1] == "show" && nowriteTaskShow(args[2:])
	}},
}

// nowriteTaskList accepts only the read-only `task list` shape: bare
// --all, --done and --json, and --project with a value, no positionals.
func nowriteTaskList(argv []string) bool {
	for i := 0; i < len(argv); i++ {
		switch {
		case argv[i] == "--all", argv[i] == "--done", argv[i] == "--json":
		case argv[i] == "--project":
			if i+1 >= len(argv) || argv[i+1] == "" {
				return false
			}
			i++
		case strings.HasPrefix(argv[i], "--project=") && len(argv[i]) > len("--project="):
		default:
			return false
		}
	}
	return true
}

// nowriteTaskShow accepts only `task show <n> [--json]`: one positive
// number and nothing else.
func nowriteTaskShow(argv []string) bool {
	seenNumber := false
	for _, arg := range argv {
		if arg == "--json" {
			continue
		}
		if seenNumber || strings.HasPrefix(arg, "-") {
			return false
		}
		if _, ok := parseTaskNumber(arg); !ok {
			return false
		}
		seenNumber = true
	}
	return seenNumber
}

// nowriteReadList is the refusal message's enumeration of the admitted
// shapes: every entry of the shared table, in table order.
func nowriteReadList() string {
	labels := make([]string, len(nowriteReadShapes))
	for i, shape := range nowriteReadShapes {
		labels[i] = shape.label
	}
	return strings.Join(labels, ", ")
}

// nowriteReadInvocation decides, from the shape of the invocation alone, what
// runs under SOHO_NOWRITE=1: the doctor/roster reads (the plugin's
// actions, roster with its --scope and --json shapes), the exact explain,
// config (the listing), config get <key> and the config set --dry-run
// preview, inventory --json, the advisory hook forms, report, the
// read-only job subcommands, review-context without --out, copies and
// procs, roles with the optional --json, friction with only the read
// options, collect <agent> with its options, status with agent names, gc
// without --yes, collaborate status, capabilities --json, the read-only
// update --check and --plan, release-status, handoff --plan and pressure --json. Every other
// shape is rejected before any command runs, so a rejected invocation
// writes nothing (not even a friction line).
func nowriteReadInvocation(args []string) bool {
	if len(args) == 0 {
		return false
	}
	for _, shape := range nowriteReadShapes {
		if shape.command == args[0] && shape.match(args) {
			return true
		}
	}
	return false
}

// nowriteUpdateCheck accepts only the read-only `update --check` and
// `update --plan` shapes: the check or the plan itself with the optional
// --json, --channel stable|rc and (--plan only) --version vTAG. Anything
// else (an install, an apply or a refresh) writes and is refused before it
// runs.
func nowriteUpdateCheck(argv []string) bool {
	seenCheck := false
	seenPlan := false
	for i := 0; i < len(argv); i++ {
		switch argv[i] {
		case "--check":
			if seenCheck || seenPlan {
				return false
			}
			seenCheck = true
		case "--plan":
			if seenCheck || seenPlan {
				return false
			}
			seenPlan = true
		case "--json":
		case "--channel":
			if i+1 >= len(argv) || (argv[i+1] != update.ChannelStable && argv[i+1] != update.ChannelRC) {
				return false
			}
			i++
		case "--version":
			if seenCheck {
				return false
			}
			if i+1 >= len(argv) || !strings.HasPrefix(argv[i+1], "v") {
				return false
			}
			i++
		default:
			return false
		}
	}
	return seenCheck || seenPlan
}

// nowriteReleaseStatus accepts exactly the shape the read command parses:
// release-status [--json] [--branch <name>] [--no-pr]. Anything else is
// refused before the command runs, so a rejected invocation writes nothing.
func nowriteReleaseStatus(argv []string) bool {
	seenBranch := false
	for i := 0; i < len(argv); i++ {
		switch argv[i] {
		case "--json", "--no-pr":
		case "--branch":
			if i+1 >= len(argv) || strings.HasPrefix(argv[i+1], "--") || argv[i+1] == "" {
				return false
			}
			if seenBranch {
				return false
			}
			seenBranch = true
			i++
		default:
			return false
		}
	}
	return true
}

// nowriteConfigSetDryRun admits exactly the shape the command itself calls a
// preview, through the command's own argument classifier: every preview form
// (set k v --dry-run, set k=v --dry-run, either with --json) runs, and every
// writing form stays behind the gate (F4).
func nowriteConfigSetDryRun(argv []string) bool {
	if len(argv) == 0 || argv[0] != "set" {
		return false
	}
	return core.ConfigSetPreviewShape(argv[1:])
}

// nowriteFlagOnly accepts a flag-only invocation: every token is one of the
// valued flags (consuming the following token, which must not look like a
// flag) or one of the bare flags; anything else is refused.
func nowriteFlagOnly(argv []string, valued, bare []string) bool {
	has := func(list []string, flag string) bool {
		for _, f := range list {
			if f == flag {
				return true
			}
		}
		return false
	}
	for i := 0; i < len(argv); i++ {
		a := argv[i]
		if has(valued, a) {
			if i+1 >= len(argv) || strings.HasPrefix(argv[i+1], "--") {
				return false
			}
			i++
		} else if !has(bare, a) {
			return false
		}
	}
	return true
}

// nowriteCollectRead accepts 'collect <agent> [--lines N] [--verify]'.
func nowriteCollectRead(argv []string) bool {
	if len(argv) == 0 || strings.HasPrefix(argv[0], "--") {
		return false
	}
	for i := 1; i < len(argv); i++ {
		switch argv[i] {
		case "--lines":
			if i+1 >= len(argv) || strings.HasPrefix(argv[i+1], "--") {
				return false
			}
			i++
		case "--verify":
		default:
			return false
		}
	}
	return true
}

func withoutArg(args []string, target string) []string {
	out := make([]string, 0, len(args))
	for _, arg := range args {
		if arg != target {
			out = append(out, arg)
		}
	}
	return out
}

// hasObserve identifies the non-mutating wait mode before friction setup.
func hasObserve(args []string) bool {
	for _, arg := range args {
		if arg == "--observe" {
			return true
		}
	}
	return false
}

// frictionReadOnly follows the friction parser's value-bearing options.
func frictionReadOnly(args []string) bool {
	for i := 0; i < len(args); i++ {
		switch args[i] {
		case "--since", "--level", "--command", "--agent", "--brief", "--key":
			i++
		default:
			if !strings.HasPrefix(args[i], "--") {
				return false
			}
		}
	}
	return true
}
