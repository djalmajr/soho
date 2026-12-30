package cli

import (
	"bytes"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"github.com/djalmajr/soho/internal/core"
	"github.com/djalmajr/soho/internal/job"
	"github.com/djalmajr/soho/internal/once"
	"github.com/djalmajr/soho/internal/platform"
	"github.com/djalmajr/soho/internal/queue"
)

// configGetKeyOk is the `config get` key criterion: exactly the keys
// config set accepts (core.ConfigKeyOk on the raw argument).
func configGetKeyOk(raw string) bool {
	return core.ConfigKeyOk(raw)
}

func configGetScalarKey(key string) bool {
	for _, scalar := range core.ConfigScalarKeys {
		if scalar == key {
			return true
		}
	}
	return false
}

// cmdConfigGet implements `soho config get <key>`: it prints the effective
// value of the key, exactly as its consumer reads it, plus a newline, and
// exits 0 (an empty value prints only the newline). The seven machine keys
// the job reads print the raw string job.MachineValues resolves (the job's
// defaults over the user file, no ~ expansion, zero user selection like
// LoadMachine); job_auto_cleanup and job_human_input_minutes print the
// autoCloseSettings resolution over the cwd; the keys of the SOH-844
// defaults table (core.ConfigDefaultFor) print the consumer's own fallback
// when no layer sets the key; every other key prints the `soho config`
// listing's VALUE column for the key.
func cmdConfigGet(argv []string, configCtx *core.Config, env platform.Env, cwd string) {
	if len(argv) != 1 {
		platform.Die("usage: config get <key>", 2)
	}
	raw := argv[0]
	// SOH-870: a worker.env key spelled outside the family's own spelling is
	// refused with the spawn's fixed message before the key gate, so the
	// value layer is never read for it and the message names the key only.
	if refusal := core.WorkerEnvSpellingRefusal(raw); refusal != "" {
		platform.Die("config get: "+refusal, 2)
	}
	if !configGetKeyOk(raw) {
		platform.Die("config get: unknown key '"+raw+"'", 2)
	}
	key := core.NormalizeKey(raw)
	if def, ok := core.ConfigDefaultFor(key); ok {
		// SOH-844: the key is a scalar switch whose consumer reads def as
		// its fallback when no layer sets it (the table in
		// internal/core/config_defaults.go): print the effective value the
		// consumer uses, with the Cfg precedence — the environment first,
		// then the layers, then the consumer's default from the table.
		_, _ = fmt.Fprintf(platform.Stdout, "%s\n", core.Cfg(configCtx, key, def, env))
		return
	}
	var value string
	switch {
	case key == "opencode_tui_profile":
		var err error
		value, err = core.OpenCodeTUIProfile(configCtx, env)
		if err != nil {
			platform.Die("config get: "+err.Error(), 2)
		}
	case key == "queue_dir" || key == "queue_slots" || key == "queue_aging_minutes" || key == "queue_max_hold_minutes" || key == "queue_max_load_per_core" || key == "queue_min_memory_percent" || key == "queue_pressure_wait_minutes" || key == "queue_nice" || key == "queue_reserve_percent" || key == "queue_start_gap_seconds":
		values, err := queueMachineValues(env)
		if err != nil {
			var platformExit *platform.ExitError
			if errors.As(err, &platformExit) && platformExit != nil {
				platform.Die(platformExit.Msg, platformExit.Code)
			}
			platform.Die("config get: "+err.Error(), 2)
		}
		value = values[key]
	case key == "machine_label" || key == "job_orgs" || key == "job_repos_root" || key == "job_timeout" || key == "job_blocked_timeout" || key == "job_finishing_timeout" || key == "job_wake_cmd":
		values, err := job.MachineValues(platform.Current(), env, core.UserSelection{})
		if err != nil {
			var platformExit *platform.ExitError
			if errors.As(err, &platformExit) && platformExit != nil {
				platform.Die(platformExit.Msg, platformExit.Code)
			}
			platform.Die("config get: "+err.Error(), 2)
		}
		value = values[key]
	case key == "once_max_age_days":
		// once_max_age_days prints what `soho once` reads: the user
		// configuration file alone, never the project or environment
		// layers.
		value = strconv.Itoa(core.OnceMaxAgeDays(env))
	case key == "gate_preflight":
		// gate.preflight prints what the gate reads: the project layer's
		// value via core.GatePreflight, never an environment or user value.
		value = core.GatePreflight(configCtx)
	case key == "gate_queue":
		// gate.queue likewise prints on/off from the project layer only,
		// exactly what core.GateQueueOn reports to the gate.
		if core.GateQueueOn(configCtx) {
			value = "on"
		} else {
			value = "off"
		}
	case key == "queue_heavy":
		// queue.heavy prints the project file's value via
		// core.QueueHeavyRaw, never a user, session or environment value.
		value = core.QueueHeavyRaw(configCtx)
	case key == "copy_setup":
		// copy.setup prints what `mutation-copy --prepare` would run: the
		// project file's command via core.CopySetup, never the
		// SOHO_COPY_SETUP environment layer the generic read would show.
		value = core.CopySetup(configCtx)
	case key == "job_auto_cleanup", key == "job_human_input_minutes":
		// The same resolution the job's autoCloseSettings makes over the
		// cwd's layered configuration.
		fallback := job.DefaultJobAutoCleanup
		if key == "job_human_input_minutes" {
			fallback = job.DefaultJobHumanInputMinutes
		}
		ctx := core.LoadConfig(env, cwd)
		value = core.Cfg(&ctx, key, fallback, env)
	case configGetScalarKey(key):
		value = core.ConfigScalarValue(configCtx, key, env, cwd)
	default:
		value = core.Cfg(configCtx, key, "", env)
	}
	_, _ = fmt.Fprintf(platform.Stdout, "%s\n", value)
}

// queueMachineValues is the raw string of the queue machine keys:
// the defaults (queue_dir empty, queue_slots 0, queue_aging_minutes 60,
// queue_max_hold_minutes 60, queue_max_load_per_core 1.5,
// queue_min_memory_percent 10, queue_pressure_wait_minutes 5,
// queue_nice 10, queue_reserve_percent 20, queue_start_gap_seconds 30)
// overridden only by the user configuration file, before any validation
// or expansion, like job.MachineValues. An unreadable user file is an
// error with code 2.
func queueMachineValues(env platform.Env) (map[string]string, error) {
	file := core.EffectiveUserConfigFile(platform.Current(), env, core.UserSelection{})
	pairs, err := core.ReadConfigFilePairs(file)
	if err != nil && !os.IsNotExist(err) {
		return nil, &platform.ExitError{Msg: "queue: cannot read user configuration", Code: 2}
	}
	values := map[string]string{
		"queue_dir":                   "",
		"queue_slots":                 "0",
		"queue_aging_minutes":         "60",
		"queue_max_hold_minutes":      "60",
		"queue_max_load_per_core":     "1.5",
		"queue_min_memory_percent":    "10",
		"queue_pressure_wait_minutes": "5",
		"queue_nice":                  "10",
		"queue_reserve_percent":       "20",
		"queue_start_gap_seconds":     "30",
	}
	for _, pair := range pairs {
		if _, known := values[pair.Key]; known {
			values[pair.Key] = pair.Value
		}
	}
	return values, nil
}

// buildQueueRunConfig resolves the RunConfig for `soho queue run` from
// the user configuration file alone (queueMachineValues). An invalid
// value prints a line naming the key to stderr and reports exit 2.
// queue_dir expands a leading ~ from the selected home; empty stays
// empty so queue.DefaultDir decides.
func buildQueueRunConfig(env platform.Env) (queue.RunConfig, int) {
	cfg, problem, code := queueRunConfig(env)
	if problem != "" {
		_, _ = fmt.Fprintln(platform.Stderr, problem)
	}
	return cfg, code
}

// queueRunConfig is buildQueueRunConfig without the output: it returns the
// line of the problem, for a caller that only reads the queue.
func queueRunConfig(env platform.Env) (queue.RunConfig, string, int) {
	values, err := queueMachineValues(env)
	if err != nil {
		var platformExit *platform.ExitError
		if errors.As(err, &platformExit) && platformExit != nil {
			return queue.RunConfig{}, "soho: " + platformExit.Msg, platformExit.Code
		}
		return queue.RunConfig{}, fmt.Sprintf("soho queue: %v", err), 2
	}
	for _, key := range []string{"queue_dir", "queue_slots", "queue_aging_minutes", "queue_max_hold_minutes", "queue_max_load_per_core", "queue_min_memory_percent", "queue_pressure_wait_minutes", "queue_nice", "queue_reserve_percent", "queue_start_gap_seconds"} {
		if !core.ConfigValueOk(key, values[key], nil, "") {
			return queue.RunConfig{}, fmt.Sprintf("soho queue: invalid %s %q", key, values[key]), 2
		}
	}
	dir := values["queue_dir"]
	if dir == "~" {
		dir = core.SelectedHomeDir(platform.Current(), env, core.UserSelection{})
	} else if rest, ok := strings.CutPrefix(dir, "~/"); ok {
		dir = filepath.Join(core.SelectedHomeDir(platform.Current(), env, core.UserSelection{}), filepath.FromSlash(rest))
	} else if rest, ok := strings.CutPrefix(dir, `~\`); ok {
		dir = filepath.Join(core.SelectedHomeDir(platform.Current(), env, core.UserSelection{}), filepath.FromSlash(strings.ReplaceAll(rest, `\`, "/")))
	}
	slots, _ := strconv.Atoi(values["queue_slots"])
	agingMin, _ := strconv.Atoi(values["queue_aging_minutes"])
	maxHoldMin, _ := strconv.Atoi(values["queue_max_hold_minutes"])
	maxLoad, _ := strconv.ParseFloat(values["queue_max_load_per_core"], 64)
	minMem, _ := strconv.Atoi(values["queue_min_memory_percent"])
	pressureMin, _ := strconv.Atoi(values["queue_pressure_wait_minutes"])
	nice, _ := strconv.Atoi(values["queue_nice"])
	reserve, _ := strconv.Atoi(values["queue_reserve_percent"])
	startGap, _ := strconv.Atoi(values["queue_start_gap_seconds"])
	return queue.RunConfig{
		Dir:              dir,
		Slots:            slots,
		Aging:            time.Duration(agingMin) * time.Minute,
		MaxHold:          time.Duration(maxHoldMin) * time.Minute,
		Nice:             &nice,
		Env:              env,
		MaxLoadPerCore:   maxLoad,
		MinMemoryPercent: minMem,
		PressureWait:     time.Duration(pressureMin) * time.Minute,
		ReservePercent:   reserve,
		StartGap:         time.Duration(startGap) * time.Second,
		OnceLookup:       queueOnceLookup,
		OnceProgram:      os.Executable,
		Task:             func() int64 { return queueTaskForEnv(env) },
	}, "", 0
}

// queueOnceOptions builds the once.Options for a `queue run --once`
// look-up or run from the same sources as `soho once`: the user
// configuration for the age, the project file for env/files.
func queueOnceOptions(env platform.Env, cwd string, stdout, stderr io.Writer, argv []string, check bool) once.Options {
	envNames, files := core.OnceProjectDecls(env, cwd)
	return once.Options{
		Env:        env,
		Cwd:        cwd,
		Stdout:     stdout,
		Stderr:     stderr,
		Argv:       argv,
		Check:      check,
		MaxAgeDays: core.OnceMaxAgeDays(env),
		EnvNames:   envNames,
		Files:      files,
		AllowWrite: env.Get("SOHO_NOWRITE") != "1",
	}
}

// queueOnceLookup is the --once look-up the queue package calls
// over the once package: a read-only check, captured so a miss
// prints nothing on either stream; a pass flushes the `soho once`
// line to stdout and reports true.
func queueOnceLookup(argv []string, cwd string, env platform.Env, stdout, stderr io.Writer) bool {
	var buf bytes.Buffer
	code := once.Run(queueOnceOptions(env, cwd, &buf, io.Discard, argv, true))
	if code != 0 {
		return false
	}
	_, _ = stdout.Write(buf.Bytes())
	return true
}
