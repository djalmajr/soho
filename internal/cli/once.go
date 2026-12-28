package cli

import (
	"fmt"
	"io"
	"os"
	"strconv"

	"github.com/djalmajr/soho/internal/core"
	"github.com/djalmajr/soho/internal/once"
	"github.com/djalmajr/soho/internal/platform"
)

// onceOptions is the parsed `soho once` invocation.
type onceOptions struct {
	check bool
	again string
	json  bool
	argv  []string
}

// parseOnceArgs parses `soho once [--check] [--again <reason>] [--json] -- <command> [args…]`.
func parseOnceArgs(args []string) (onceOptions, error) {
	var opts onceOptions
	for i := 0; i < len(args); i++ {
		switch args[i] {
		case "--check":
			opts.check = true
		case "--json":
			opts.json = true
		case "--again":
			if i+1 >= len(args) || args[i+1] == "" {
				return opts, fmt.Errorf("usage: soho once --again <reason> -- <command> [args…]")
			}
			opts.again = args[i+1]
			i++
		case "--":
			if i+1 >= len(args) {
				return opts, fmt.Errorf("usage: soho once [--check] [--again <reason>] [--json] -- <command> [args…]")
			}
			opts.argv = args[i+1:]
			return opts, nil
		default:
			return opts, fmt.Errorf("usage: soho once [--check] [--again <reason>] [--json] -- <command> [args…]")
		}
	}
	return opts, fmt.Errorf("usage: soho once [--check] [--again <reason>] [--json] -- <command> [args…]")
}

// onceMaxAgeDays reads once_max_age_days from the user configuration file
// only (like the queue machine keys). An absent or invalid value keeps the
// default of 14 days.
func onceMaxAgeDays(env platform.Env) int {
	file := core.EffectiveUserConfigFile(platform.Current(), env, core.UserSelection{})
	pairs, err := core.ReadConfigFilePairs(file)
	if err != nil {
		return once.DefaultMaxAgeDays
	}
	for _, pair := range pairs {
		if pair.Key != "once_max_age_days" {
			continue
		}
		n, err := strconv.Atoi(pair.Value)
		if err == nil && n >= 1 && n <= 365 {
			return n
		}
	}
	return once.DefaultMaxAgeDays
}

// onceProjectDecls reads once.env and once.files from the project
// configuration file only. An absent file or key contributes nothing;
// malformed values are left for internal/once to refuse as a doubt.
func onceProjectDecls(env platform.Env, cwd string) (string, string) {
	file := core.ProjectConfigFileUsed(env, cwd)
	if file == "" {
		return "", ""
	}
	pairs, err := core.ReadConfigFilePairs(file)
	if err != nil {
		return "", ""
	}
	var envNames, files string
	for _, pair := range pairs {
		switch pair.Key {
		case "once_env":
			envNames = pair.Value
		case "once_files":
			files = pair.Value
		}
	}
	return envNames, files
}

func cmdOnce(args []string, env platform.Env, cwd string) int {
	if len(args) > 0 && (args[0] == "--help" || args[0] == "-h") {
		_, _ = io.WriteString(platform.Stdout, commandHelp("once"))
		return 0
	}
	opts, err := parseOnceArgs(args)
	if err != nil {
		fmt.Fprintln(platform.Stderr, "soho once:", err)
		return 2
	}
	if opts.json && !opts.check {
		fmt.Fprintln(platform.Stderr, "soho once: --json goes only with --check")
		return 2
	}
	if opts.again != "" && opts.check {
		fmt.Fprintln(platform.Stderr, "soho once: --again does not go with --check")
		return 2
	}
	if env.Get("SOHO_NOWRITE") == "1" && !opts.check {
		dieNowriteGenericRefusal("once", append([]string{"once"}, args...))
	}
	if cwd == "" {
		if dir, err := os.Getwd(); err == nil {
			cwd = dir
		}
	}
	envNames, files := onceProjectDecls(env, cwd)
	return once.Run(once.Options{
		Env:        env,
		Cwd:        cwd,
		Stdout:     platform.Stdout,
		Stderr:     platform.Stderr,
		Argv:       opts.argv,
		Check:      opts.check,
		Again:      opts.again,
		JSON:       opts.json,
		MaxAgeDays: onceMaxAgeDays(env),
		EnvNames:   envNames,
		Files:      files,
		AllowWrite: env.Get("SOHO_NOWRITE") != "1",
	})
}
