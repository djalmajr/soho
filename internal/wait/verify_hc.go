// SOH-587 (stage b2): the Core path of the settle-time verification. When
// the wait runs inside the Herdr Core with the native transport, every
// Verify: command runs as a child terminal of the orchestrator — visible in
// hc — instead of inside the wait process. The child runs the same executor
// as the b1 gate path — `soho gate <prefix> <bound> -- <program> [args…]` —
// so the gate distinguishes a start failure from the native exit and applies
// the bound inside the child (SIGTERM to the process group, grace, SIGKILL):
// the child ends by itself even when the wait loses its address, and the
// path needs no bash. The command's output lands in the gate's evidence
// files; the child terminal shows only the gate's summary line. Every other
// case keeps the b1 in-process gate path.

package wait

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/djalmajr/soho/internal/backend"
	"github.com/djalmajr/soho/internal/briefverify"
	"github.com/djalmajr/soho/internal/core"
	"github.com/djalmajr/soho/internal/gate"
	"github.com/djalmajr/soho/internal/jsonjs"
	"github.com/djalmajr/soho/internal/platform"
	queuepkg "github.com/djalmajr/soho/internal/queue"
	"github.com/djalmajr/soho/internal/transport"
)

// verifyHcServices builds the transport services the Core verify path runs
// on; tests replace it with a fake, the way the wake tests replace
// wakeServices.
var verifyHcServices = backend.New

// verifyCore is the resolved Core child path of one verify run: the
// transport capability that arms the visible children, the runtime that
// closes them when their bound expires, the soho launcher the children run
// (the gate command), and the state root handed to the child like the wake
// arming does.
type verifyCore struct {
	runner   transport.ChildRunner
	runtime  transport.Transport
	launcher string
	stateDir string
	// path is the wait process's PATH ("" when unset): the one caller
	// entry the verify child receives, because the child inherits the
	// daemon's environment, not the wait's (SOH-694).
	path string
	// taken are the first names that another terminal still held when this
	// run wanted them; removeTaken cleans them after the last line.
	taken []string
	// queueTask is the task number of the agent whose report is checked,
	// handed to the gate child through gate.QueueTaskEnvVar.
	queueTask int64
}

// verifyCorePath resolves the Core path once per run: the ChildRunner comes
// from the type assertion of the transport services, exactly like the wake
// arming (internal/wait/wake.go), and HC_TERMINAL_ID must be set. A nil
// *verifyCore means the b1 in-process gate path runs instead. The child runs
// the soho launcher — the gate command, like the wake arming arms its child
// (internal/wait/wake.go) — so the path needs no bash and works wherever the
// launcher runs, Windows Core included.
func verifyCorePath(ctx *core.Config, env platform.Env) *verifyCore {
	if env.Get("HC_TERMINAL_ID") == "" {
		return nil
	}
	svc := verifyHcServices(env)
	var runner transport.ChildRunner
	for _, candidate := range []any{svc.Terminal, svc.Runtime} {
		if r, ok := candidate.(transport.ChildRunner); ok {
			runner = r
			break
		}
	}
	if runner == nil {
		return nil
	}
	// The state root follows the wake arming: the caller's resolved root when
	// SOHO_DIR or SOHO_STATE_DIR sets it, "" otherwise; a root the wake
	// contract refuses ends the run the way it ends the wake.
	cwd, _ := os.Getwd()
	// SOH-696: a PATH that is not valid UTF-8 makes Core refuse the child
	// (internal/hc/terminal_run.go), losing every Verify item. Leave it
	// out of the child's environment instead and warn once, here at the
	// once-per-run resolution, without ever printing the raw value.
	path := env.Get("PATH")
	if path != "" && !utf8.ValidString(path) {
		sendWarning("verify: PATH is not valid UTF-8; the Verify child runs without it")
		path = ""
	}
	return &verifyCore{runner: runner, runtime: svc.Runtime, launcher: platform.LauncherPath(env), stateDir: wakeStateDir(ctx, env, cwd), path: path}
}

// verifyResultPoll is the result poll interval.
const verifyResultPoll = 200 * time.Millisecond

// verifyCoreGrace is the margin the result poll adds to the command bound:
// the gate applies the bound inside the child, and the child's termination
// sequence (SIGTERM, 5s of grace, SIGKILL) runs after the bound before the
// result is written, so the wait keeps polling while the child finishes its
// own limit. Tests shorten it; production keeps the 10s margin.
var verifyCoreGrace = 10 * time.Second

// verifyQueueWaitLimit is the gate's queue wait limit: a child
// terminal whose turn file says `waiting` keeps the result poll from
// expiring, and the poll's deadline restarts at `running`. Tests
// shorten it; production keeps the gate's 2 hours.
var verifyQueueWaitLimit = queuepkg.TurnWaitLimit

// verifyChildName is the child terminal name of one Verify: item:
// verify-<agent>-<n> when that satisfies the native name rule, else verify-
// plus the first 8 hex digits of the SHA-256 of the full name, the way
// WakeName hashes a name that does not fit.
func verifyChildName(agent string, n int) string {
	name := "verify-" + agent + "-" + strconv.Itoa(n)
	if transport.ValidTerminalName(name) {
		return name
	}
	sum := sha256.Sum256([]byte(name))
	return "verify-" + hex.EncodeToString(sum[:])[:8]
}

// verifyRetryName is the second name of one item, for when another terminal
// holds the first: verify- plus 8 hex digits of the SHA-256 of the item's
// evidence prefix. The evidence folder belongs to this run alone.
func verifyRetryName(prefix string) string {
	sum := sha256.Sum256([]byte(prefix))
	return "verify-" + hex.EncodeToString(sum[:])[:8]
}

// runVerifyItemCore runs one Verify: command as a child terminal of the
// orchestrator (SOH-587 stage b2): the child runs `soho gate <prefix>
// <bound> -- <program> [args…]` — the same executor as the b1 path — and the
// wait polls the gate's result.json and compares it through the same
// classification the gate path uses.
func runVerifyItemCore(child *verifyCore, dir, logDir, agent string, n int, v briefverify.Verify, timeout time.Duration) *jsonjs.Object {
	prefix := filepath.Join(logDir, strconv.Itoa(n))
	name := verifyChildName(agent, n)
	argv := strings.Fields(v.Command)
	args := append([]string{"gate", prefix, timeout.String(), "--"}, argv...)
	// The verify child inherits the daemon's environment, not the wait's:
	// hand it exactly the wait's PATH (nothing when empty), never the rest
	// of the caller's environment (SOH-694).
	var childEnv map[string]string
	if child.path != "" {
		childEnv = map[string]string{"PATH": child.path}
	}
	if child.queueTask > 0 {
		if childEnv == nil {
			childEnv = map[string]string{}
		}
		childEnv[gate.QueueTaskEnvVar] = strconv.FormatInt(child.queueTask, 10)
	}
	launch := func(name string) transport.Reply[string] {
		return child.runner.RunChild(context.Background(), transport.ChildRun{
			Name:          name,
			Program:       child.launcher,
			Args:          args,
			Cwd:           dir,
			Env:           childEnv,
			NotifyCaller:  false,
			OutliveCaller: false,
			StateDir:      child.stateDir,
		}, transport.Call{})
	}
	rep := launch(name)
	// SOH-996: the child of a killed wait can still hold the name. It is
	// removed when it is finished and ours, never killed, and the item
	// launches once more under a name no other run has.
	if rep.Err != nil && rep.Err.Kind == transport.FailureConflict {
		if gone := child.runner.RemoveFinishedChild(context.Background(), name, transport.Call{}); gone.Err != nil || !gone.Value {
			child.taken = append(child.taken, name)
		}
		name = verifyRetryName(prefix)
		rep = launch(name)
	}
	// An unknown outcome means the request went out and the child may be
	// running: the wait does not give up, it keeps polling the result like a
	// normal launch and reports what the end shows. Every other RunChild
	// failure — a second name conflict, a validation — refuses the item at
	// once.
	unknown := rep.Err != nil && rep.Err.Kind == transport.FailureRunOutcomeUnknown
	if rep.Err != nil && !unknown {
		_ = child.runner.RemoveFinishedChild(context.Background(), name, transport.Call{})
		return verifyItem(v, "not-run", "child failed: "+rep.Err.Error())
	}
	// The poll covers the command bound plus the grace of the gate: the
	// child's own bound ends the program, then its termination sequence runs
	// (SIGTERM, grace, SIGKILL), and only then the gate writes the result.
	res, ok := waitForVerifyResult(prefix+".result.json", timeout+verifyCoreGrace)
	// At the end, normal or timeout, the child's record is cleaned by name
	// first and by address last.
	cleanupVerifyChild(child, name, rep.Value)
	if !ok {
		if unknown {
			// No result file by the end: the outcome stays unknown. The
			// child ends by itself — the gate inside it applies the bound
			// (SIGTERM to the process group, grace, SIGKILL) — even without
			// an address for the wait to close it with.
			return verifyItem(v, "not-run", verifyChildUnknownReason)
		}
		// The bound expired — the item is not-run (timeout); the cleanup
		// above closed the child through its address.
		return verifyItem(v, "not-run", verifyTimeoutReason)
	}
	return compareGateOutcome(v, res, prefix)
}

// verifyChildCleanupBound is how long the post-item child cleanup retries the
// name-based removal, and verifyChildCleanupRetry the pause between attempts:
// the result file can appear before the backend marks the child finished, so
// one refusal must not abandon the record.
const (
	verifyChildCleanupBound = 2 * time.Second
	verifyChildCleanupRetry = 100 * time.Millisecond
)

// cleanupVerifyChild cleans the child's record after the item ended, normal
// or timeout: the name-based RemoveFinishedChild is retried for up to 2s,
// because the result file can appear before the backend marks the child
// finished; when it is still not accepted, the runtime closes the child by
// its RunChild address — Close serves a live and a finished child alike (hc
// kill + hc rm). An empty address — the unknown-outcome launch never got
// one — leaves only the name-based removal; the child of an unknown outcome
// ends by itself through the gate's own bound.
func cleanupVerifyChild(child *verifyCore, name, address string) {
	deadline := time.Now().Add(verifyChildCleanupBound)
	for {
		rep := child.runner.RemoveFinishedChild(context.Background(), name, transport.Call{})
		if rep.Err == nil && rep.Value {
			return
		}
		if !time.Now().Before(deadline) {
			break
		}
		time.Sleep(verifyChildCleanupRetry)
	}
	if address != "" {
		child.runtime.Close(context.Background(), transport.Target{ID: address}, transport.Call{})
	}
}

// removeTaken removes the terminals that held a first name of this run and
// finished since: one attempt each, so the run never waits for a live one.
func (c *verifyCore) removeTaken() {
	for _, name := range c.taken {
		_ = c.runner.RemoveFinishedChild(context.Background(), name, transport.Call{})
	}
	c.taken = nil
}

// waitForVerifyResult polls the gate's result.json every 200ms until it
// reads as a well-formed result or the bound expires. While the gate's
// turn file says `waiting` the deadline moves: the child is still
// waiting for its turn, and at `running` the deadline is the bound
// plus the grace from then on.
func waitForVerifyResult(path string, timeout time.Duration) (gateResult, bool) {
	turnPath := strings.TrimSuffix(path, ".result.json") + ".turn"
	deadline := time.Now().Add(timeout)
	runningSeen := false
	// The file of a gate that died says `waiting` for ever: the wait for a
	// turn ends here too, a grace after the limit of the gate.
	turnLimit := time.Now().Add(timeout + verifyQueueWaitLimit + verifyCoreGrace)
	for {
		res, err := readGateResult(path)
		if err == nil {
			return res, true
		}
		if state, _, ok := queuepkg.ReadTurnFile(turnPath); ok {
			switch state {
			case queuepkg.TurnWaiting:
				if !runningSeen && time.Now().Before(turnLimit) {
					// Still waiting for the turn: keep polling
					// instead of expiring. The gate ends the
					// child itself at its queue wait limit.
					deadline = time.Now().Add(verifyResultPoll)
				}
			case queuepkg.TurnRunning:
				if !runningSeen {
					runningSeen = true
					deadline = time.Now().Add(timeout)
				}
			}
		}
		if !time.Now().Before(deadline) {
			return gateResult{}, false
		}
		time.Sleep(verifyResultPoll)
	}
}
