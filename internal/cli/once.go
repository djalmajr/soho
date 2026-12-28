package cli

import (
	"fmt"
	"io"
	"os"

	"github.com/djalmajr/soho/internal/core"
	"github.com/djalmajr/soho/internal/once"
	"github.com/djalmajr/soho/internal/platform"
)

// onceOptions is the parsed `soho once` invocation.
type onceOptions struct {
	check bool
	again string
	json  bool
	list  bool
	argv  []string
}

// parseOnceArgs parses `soho once [--check] [--again <reason>] [--json] -- <command> [args…]`
// and `soho once [--list [--json]]`: --list takes no command and no other
// option than --json.
func parseOnceArgs(args []string) (onceOptions, error) {
	var opts onceOptions
	for i := 0; i < len(args); i++ {
		switch args[i] {
		case "--check":
			opts.check = true
		case "--json":
			opts.json = true
		case "--list":
			opts.list = true
		case "--again":
			if i+1 >= len(args) || args[i+1] == "" {
				return opts, fmt.Errorf("usage: soho once --again <reason> -- <command> [args…]")
			}
			opts.again = args[i+1]
			i++
		case "--":
			if opts.list {
				return opts, fmt.Errorf("usage: soho once --list [--json]")
			}
			if i+1 >= len(args) {
				return opts, fmt.Errorf("usage: soho once [--list [--json]] | [--check] [--again <reason>] [--json] -- <command> [args…]")
			}
			opts.argv = args[i+1:]
			return opts, nil
		default:
			return opts, fmt.Errorf("usage: soho once [--list [--json]] | [--check] [--again <reason>] [--json] -- <command> [args…]")
		}
	}
	if opts.list {
		if opts.check || opts.again != "" {
			return opts, fmt.Errorf("usage: soho once --list [--json]")
		}
		return opts, nil
	}
	return opts, fmt.Errorf("usage: soho once [--list [--json]] | [--check] [--again <reason>] [--json] -- <command> [args…]")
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
	if opts.json && !opts.check && !opts.list {
		fmt.Fprintln(platform.Stderr, "soho once: --json goes only with --check or --list")
		return 2
	}
	if opts.again != "" && opts.check {
		fmt.Fprintln(platform.Stderr, "soho once: --again does not go with --check")
		return 2
	}
	if env.Get("SOHO_NOWRITE") == "1" && !opts.check && !opts.list {
		dieNowriteGenericRefusal("once", append([]string{"once"}, args...))
	}
	if cwd == "" {
		if dir, err := os.Getwd(); err == nil {
			cwd = dir
		}
	}
	envNames, files := core.OnceProjectDecls(env, cwd)
	return once.Run(once.Options{
		Env:        env,
		Cwd:        cwd,
		Stdout:     platform.Stdout,
		Stderr:     platform.Stderr,
		Argv:       opts.argv,
		Check:      opts.check,
		Again:      opts.again,
		JSON:       opts.json,
		List:       opts.list,
		MaxAgeDays: core.OnceMaxAgeDays(env),
		EnvNames:   envNames,
		Files:      files,
		AllowWrite: env.Get("SOHO_NOWRITE") != "1",
	})
}
