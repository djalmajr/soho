package spawn

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"sync/atomic"
	"time"

	"github.com/djalmajr/soho/internal/kinds"
	"github.com/djalmajr/soho/internal/platform"
	"github.com/djalmajr/soho/internal/transport"
)

// The worker-side half of the Grok effort preflight (issue #565). The launcher
// does not run the catalog query itself: a query it spawns directly answers for
// the launcher's own Grok profile, and the warning is about the worker's. It
// runs one bounded helper through the transport, in the execution context the
// worker is about to get (the pane shell this spawn created on the legacy
// transport, the core's environment through hc exec on native Core), and judges
// the outcome the backend reports.
//
// A backend without the worker-exec capability, a run the transport refused or
// could not complete, and an argument the transport refuses each leave the
// result inconclusive: the launch proceeds with the requested arguments,
// nothing is warned, and no other layer is consulted for a second guess.

// grokWorkerCatalog runs the one catalog query for a fresh Grok launch and
// returns what it established. Run is false when no query could be attempted in
// the worker's context. When Run is true the fields carry the query's outcome
// (the helper's exit code, its reply, a timeout or an output bound the
// transport hit); the warning needs exit 0 with a determinate reply.
//
// paneID names the pane the worker will run in; it is empty on native Core,
// where the core's own environment is the worker context. owned reports whether
// this spawn created that context: the probe writes one command into the pane
// shell, and only a pane this spawn opened is known to be sitting at its own
// prompt, so a pane the operator supplied gets no query and no warning.
//
// loginShell is this spawn's effective launch decision (the same value the
// worker's start request carries): the absolute login shell the worker is about
// to be wrapped in, or "" when it starts directly. It is non-empty only on
// native Core, and there it means the worker's Grok profile will be the one that
// shell's profile selects. hc exec runs the helper with the core's own
// environment and has no way in (its options are cwd, extra variables, a timeout
// and stdin), so the only query available would answer for a menu the worker does
// not have, and re-running the login shell for a diagnostic alone would repeat the
// user's startup side effects. The worker's menu is then not established: no
// query is attempted and nothing warns.
//
// envDrop is this spawn's effective removal list (the same names the worker's
// start request carries; only a native Core launch can have them). hc exec runs
// the helper with the core's own environment, which still holds those names, so
// on that path the query is wrapped in the same worker-environment helper that
// filters the worker's launch: the helper removes exactly those entries and
// execs the query, and the catalog answer comes from the profile the worker is
// about to get. With no names to remove the query goes unwrapped, byte for byte
// as before.
//
// workerExe is the absolute worker executable this spawn resolved from the
// caller's environment, the same program the worker's own launch runs (empty
// when the spawn could not establish it, or on a transport that does not go
// through the Core launch). The query runs that exact program and skips the
// PATH search, so the harness the caller resolves answers for its own menu
// rather than whatever the Core's PATH happens to hold first: the two can name
// different programs, and only the worker's decides the warning. Without it the
// query searches the worker context's PATH as before: a harness it cannot
// resolve leaves the outcome inconclusive.
func grokWorkerCatalog(svc transport.Services, paneID string, owned bool, cwd, sd string, env platform.Env, loginShell string, envDrop []string, workerExe string) kinds.GrokCatalogOutcome {
	return grokWorkerCatalogWithEnv(svc, paneID, owned, cwd, sd, env, loginShell, envDrop, workerExe, nil)
}

// grokWorkerCatalogWithEnv is the family-aware form (SOH-860 round 2, F1):
// preSpawnEnv is the worker's effective environment the caller built for
// the pre-spawn readers — caller, then the family, the --env-from snapshot
// and the launch profile, the final start's order — and the probe's exec
// request carries it, so the catalog query runs in the environment the
// worker itself will run in. The plain grokWorkerCatalog delegates with
// no environment: an absent family leaves the query byte for byte as
// before.
func grokWorkerCatalogWithEnv(svc transport.Services, paneID string, owned bool, cwd, sd string, env platform.Env, loginShell string, envDrop []string, workerExe string, preSpawnEnv platform.Env) kinds.GrokCatalogOutcome {
	if cwd == "" || sd == "" || !owned {
		return kinds.GrokCatalogOutcome{}
	}
	if loginShell != "" {
		return kinds.GrokCatalogOutcome{}
	}
	exec, ok := svc.Runtime.(transport.WorkerExec)
	if !ok {
		return kinds.GrokCatalogOutcome{}
	}
	self, err := os.Executable()
	if err != nil {
		return kinds.GrokCatalogOutcome{}
	}
	timeoutMs := kinds.GrokCatalogProbeTimeout(env)
	// Only the legacy pane lifecycle reads a receipt file: hc exec reports the
	// run in its own record, so on native Core the probe needs no file and no
	// directory. The pane's backend appends the receipt path to the command and
	// polls for it, so the private directory exists only for that transport, and
	// a Core probe never touches the session directory.
	receipt := ""
	if paneID != "" {
		// One private directory per query: the clock can give two queries of this
		// process the same tick, and RemoveAll on the directory reaps whatever the
		// helper left inside it (receipt, partial file, or a file published after
		// this function returned). The helper writes into the directory and never
		// recreates it, so a publish after the cleanup fails instead of landing.
		receiptDir := filepath.Join(sd, fmt.Sprintf("grok-catalog-%d-%d-%d", os.Getpid(), platform.Now().UnixNano(), grokCatalogReceiptSeq.Add(1)))
		if err := os.Mkdir(receiptDir, 0o700); err != nil {
			return kinds.GrokCatalogOutcome{}
		}
		receipt = filepath.Join(receiptDir, "receipt.json")
		defer os.RemoveAll(receiptDir)
	}
	// The wall-clock instant this caller stops waiting for the receipt, carried
	// in the helper's argv: the pane's shell is not stopped when the wait ends,
	// so a helper that starts or publishes later would drop its file into the
	// session directory after the cleanup above. Past the deadline it publishes
	// nothing (kinds.GrokCatalogProbe).
	notAfter := platform.Now().Add(grokCatalogCallTimeout(timeoutMs)).UnixMilli()
	// The absolute harness travels whenever the spawn established one, with or
	// without a wrap: the Core's PATH can resolve a different program than the
	// one this spawn's worker launch runs, and only the worker's own harness
	// has the menu the warning is about. Without a resolved harness the query is
	// the baseline query byte for byte.
	grokProgram := workerExe
	argv := append([]string{self}, kinds.GrokCatalogProbeArgv(cwd, timeoutMs, "", notAfter, grokProgram)...)
	if len(envDrop) > 0 {
		argv = workerEnvFilterArgv(self, envDrop, argv)
	}
	rep := grokWorkerExec(context.Background(), exec, transport.WorkerExecRequest{
		PaneID:  paneID,
		Cwd:     cwd,
		Argv:    argv,
		Receipt: receipt,
		Env:     preSpawnEnv,
		Timeout: grokCatalogCallTimeout(timeoutMs),
	}, transport.Call{Timeout: grokCatalogCallTimeout(timeoutMs)})
	return grokCatalogOutcome(rep)
}

// workerEnvFilterArgv wraps one program argv in the same worker-environment
// helper the native launch puts in front of the worker: the helper removes
// exactly these names from the environment it was started with and execs the
// wrapped program, keeping its arguments verbatim. The helper is the caller's
// own executable, so the wrap adds no dependency and no interpreter, and the
// program keeps its absolute path: a dropped PATH cannot stop the query from
// starting. The wrapped argv also carries the absolute harness the spawn
// resolved (--grok), so the query runs the executable the worker runs and does
// not depend on the filtered PATH at all; only a spawn that could not
// establish that executable falls back to resolving the harness there, and an
// unresolvable harness leaves the outcome inconclusive.
func workerEnvFilterArgv(helper string, names []string, argv []string) []string {
	wrapped := make([]string, 0, len(argv)+len(names)+3)
	wrapped = append(wrapped, helper, platform.WorkerEnvExecMode)
	wrapped = append(wrapped, platform.WorkerEnvExecArgv(names, argv[0], argv[1:])...)
	return wrapped
}

// grokCatalogReceiptSeq keeps one process's concurrent receipt names apart;
// grokWorkerCatalog reads it with the nanosecond clock.
var grokCatalogReceiptSeq atomic.Uint64

// grokWorkerExec is the one transport round trip of the catalog query: the
// request goes to the backend's worker-exec capability and the reply comes
// back. It is a test seam in the package's existing form (a variable holding
// the call, as codexHelp and warnOnce do): a consumer test stands in for the
// pane or core that would run the program, and everything above the round trip
// (the argv, the receipt path, the bound, the outcome mapping, the warning
// guard) still runs. The round trip itself has its own tests, with real
// subprocesses, in internal/herdr and internal/hcbackend.
var grokWorkerExec = func(ctx context.Context, exec transport.WorkerExec, req transport.WorkerExecRequest, call transport.Call) transport.Reply[transport.WorkerExecResult] {
	return exec.ExecWorker(ctx, req, call)
}

// grokCatalogOutcome maps one worker-exec reply onto the probe outcome: a
// refused or unfinished run is inconclusive; otherwise the helper's exit code
// and reply come from the fields the backend could fill (its direct report, or
// the receipt file the program published). The helper reports a deadline as
// exit 2 and the transport reports one on its own fields; both set TimedOut.
func grokCatalogOutcome(rep transport.Reply[transport.WorkerExecResult]) kinds.GrokCatalogOutcome {
	if rep.Err != nil {
		return kinds.GrokCatalogOutcome{Run: true, NotFound: rep.Value.NotFound || rep.Process.NotFound, TimedOut: rep.Value.TimedOut || rep.Process.TimedOut, Code: 1}
	}
	res := rep.Value
	out := kinds.GrokCatalogOutcome{Run: true, TimedOut: res.TimedOut, Truncated: res.Truncated}
	if res.Status != nil {
		out.Code = *res.Status
		out.Reply = res.Stdout
	} else {
		out = kinds.ParseCatalogReceipt(res.Receipt)
		out.TimedOut = out.TimedOut || res.TimedOut
		out.Truncated = out.Truncated || res.Truncated
	}
	if out.Code == grokCatalogHelperTimeoutExit {
		out.TimedOut = true
	}
	return out
}

// grokCatalogHelperTimeoutExit is the helper's exit code for a deadline that
// ended the exchange (kinds.GrokCatalogProbe).
const grokCatalogHelperTimeoutExit = 2

// grokCatalogCallTimeout bounds one worker-exec call: the exchange bound the
// helper was given, plus the window the pane's shell needs to start the helper
// and publish its receipt before the transport stops waiting.
func grokCatalogCallTimeout(timeoutMs int) time.Duration {
	return kinds.CatalogReceiptTimeout(timeoutMs)
}
