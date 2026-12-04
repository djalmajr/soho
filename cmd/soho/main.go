package main

import (
	"fmt"
	"os"

	"github.com/djalmajr/soho/internal/cli"
	"github.com/djalmajr/soho/internal/kinds"
	"github.com/djalmajr/soho/internal/platform"
	"github.com/djalmajr/soho/internal/workerexit"
)

func main() {
	if handled, code, err := workerexit.RunLegacyGeminiLauncher(os.Args); handled {
		if err != nil {
			fmt.Fprintln(os.Stderr, "soho: "+err.Error())
		}
		os.Exit(code)
	}
	// The private worker-exit supervisor owns its CLI child and is routing
	// before configuration, state or transport work, like the environment
	// helper below. It is never a user-facing command.
	if len(os.Args) >= 2 && os.Args[1] == workerexit.Mode {
		code, err := workerexit.Supervise(os.Args[2:])
		if err != nil {
			fmt.Fprintln(os.Stderr, "soho: "+err.Error())
		}
		os.Exit(code)
	}
	// The Grok catalog probe helper runs before any configuration, state or
	// transport work: it is the one program a spawn starts inside the worker's
	// own execution context to read that profile's model menu, and it stays
	// limited to that single query. It is never a user-facing command.
	if len(os.Args) >= 2 && os.Args[1] == kinds.GrokCatalogProbeMode {
		code, err := kinds.GrokCatalogProbe(os.Args[2:])
		if err != nil {
			fmt.Fprintln(os.Stderr, "soho: "+err.Error())
		}
		os.Exit(code)
	}
	// The native worker environment helper runs before any configuration,
	// state or transport work: it filters only its named entries and execs
	// the worker in this process.
	if len(os.Args) >= 2 && os.Args[1] == platform.WorkerEnvExecMode {
		if err := platform.WorkerEnvExec(os.Args[2:]); err != nil {
			fmt.Fprintln(os.Stderr, "soho: "+err.Error())
			os.Exit(4)
		}
		return
	}
	os.Exit(cli.Run(os.Args[1:], platform.EnvFromOS()))
}
