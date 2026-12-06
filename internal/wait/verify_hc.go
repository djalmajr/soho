// SOH-587 (stage b2): the Core path of the settle-time verification. When
// the wait runs inside the Herdr Core with the native transport, every
// Verify: command runs as a child terminal of the orchestrator — visible in
// hc — instead of inside the wait process, and its result comes from the
// exit file the child writes. Every other case keeps the b1 gate path.

package wait

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"github.com/djalmajr/soho/internal/backend"
	"github.com/djalmajr/soho/internal/briefverify"
	"github.com/djalmajr/soho/internal/core"
	"github.com/djalmajr/soho/internal/jsonjs"
	"github.com/djalmajr/soho/internal/platform"
	"github.com/djalmajr/soho/internal/transport"
)

// verifyHcServices builds the transport services the Core verify path runs
// on; tests replace it with a fake, the way the wake tests replace
// wakeServices.
var verifyHcServices = backend.New

// verifyBashLookup resolves the bash of the host; tests replace it to cover
// the no-bash fallback of decision 2.
var verifyBashLookup = exec.LookPath

// verifyCore is the resolved Core child path of one verify run: the
// transport capability that arms the visible children, the runtime that
// closes them when their bound expires, the bash that runs each command, and
// the state root handed to the child like the wake arming does.
type verifyCore struct {
	runner   transport.ChildRunner
	runtime  transport.Transport
	bash     string
	stateDir string
}

// verifyCorePath resolves the Core path once per run (decisions 1 and 2):
// the ChildRunner comes from the type assertion of the transport services,
// exactly like the wake arming (internal/wait/wake.go), and HC_TERMINAL_ID
// must be set. A nil *verifyCore means the b1 gate path runs instead — also
// when the host has no bash: the Windows Core has none, so its items run
// through the gate in this process, without error (decision 2).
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
	bash, err := verifyBashLookup("bash")
	if err != nil {
		// Decision 2: no bash on this host (the Windows Core has none), so
		// the command cannot run as a visible child: the b1 gate path runs
		// it in this process instead, without error.
		return nil
	}
	// Decision 4: the state root follows the wake arming — the caller's
	// resolved root when SOHO_DIR or SOHO_STATE_DIR sets it, "" otherwise; a
	// root the wake contract refuses ends the run the way it ends the wake.
	cwd, _ := os.Getwd()
	return &verifyCore{runner: runner, runtime: svc.Runtime, bash: bash, stateDir: wakeStateDir(ctx, env, cwd)}
}

// verifyExitPrefix marks the line the child's script writes to its exit file.
const verifyExitPrefix = "soho-verify-exit="

// verifyExitPoll is the exit file poll interval (decision 6).
const verifyExitPoll = 200 * time.Millisecond

// verifyChildName is the child terminal name of one Verify: item
// (decision 5): verify-<agent>-<n> when that satisfies the native name rule,
// else verify- plus the first 8 hex digits of the SHA-256 of the full name,
// the way WakeName hashes a name that does not fit.
func verifyChildName(agent string, n int) string {
	name := "verify-" + agent + "-" + strconv.Itoa(n)
	if transport.ValidTerminalName(name) {
		return name
	}
	sum := sha256.Sum256([]byte(name))
	return "verify-" + hex.EncodeToString(sum[:])[:8]
}

// verifyCoreQuote single-quotes one word for the child's bash script: the
// inner single quote is escaped by closing the quoted word, emitting a
// backslash-escaped quote, and reopening it.
func verifyCoreQuote(word string) string {
	return "'" + strings.ReplaceAll(word, "'", `'\''`) + "'"
}

// verifyCoreScript is the child's bash script (decision 3): the command's
// fields run as a group — each single-quoted — with both streams merged and
// teed to the item's log, and the pipeline status is written to the item's
// exit file as soho-verify-exit=<N>. Under pipefail the status is the last
// non-zero of the group and tee, so a tee failure also counts as a
// verification failure.
func verifyCoreScript(command, logPath, exitPath string) string {
	fields := strings.Fields(command)
	quoted := make([]string, 0, len(fields))
	for _, field := range fields {
		quoted = append(quoted, verifyCoreQuote(field))
	}
	return "( " + strings.Join(quoted, " ") + " ) 2>&1 | tee " + verifyCoreQuote(logPath) +
		"; echo \"soho-verify-exit=$?\" > " + verifyCoreQuote(exitPath)
}

// runVerifyItemCore runs one Verify: command as a child terminal of the
// orchestrator (SOH-587 stage b2, decisions 3-7) and compares the outcome
// like the gate path does: the expected exit against the exit file, the
// expected text against the log the child teed.
func runVerifyItemCore(child *verifyCore, dir, logDir, agent string, n int, v briefverify.Verify, timeout time.Duration) *jsonjs.Object {
	logPath := filepath.Join(logDir, strconv.Itoa(n)+".log")
	exitPath := filepath.Join(logDir, strconv.Itoa(n)+".exit")
	name := verifyChildName(agent, n)
	rep := child.runner.RunChild(context.Background(), transport.ChildRun{
		Name:          name,
		Program:       child.bash,
		Args:          []string{"-o", "pipefail", "-c", verifyCoreScript(v.Command, logPath, exitPath)},
		Cwd:           dir,
		NotifyCaller:  false,
		OutliveCaller: false,
		StateDir:      child.stateDir,
	}, transport.Call{})
	if rep.Err != nil {
		_ = child.runner.RemoveFinishedChild(context.Background(), name, transport.Call{})
		return verifyItem(v, "not-run", "child failed: "+rep.Err.Error())
	}
	exit, ok := waitForVerifyExit(exitPath, timeout)
	if !ok {
		// Decision 6: the bound expired — the runtime closes the child (hc
		// kill + hc rm) and the item is not-run (timeout).
		child.runtime.Close(context.Background(), transport.Target{ID: rep.Value}, transport.Call{})
		_ = child.runner.RemoveFinishedChild(context.Background(), name, transport.Call{})
		return verifyItem(v, "not-run", "timeout")
	}
	// Decision 6: after any end the finished child's record is removed; its
	// failure is never the item's failure.
	_ = child.runner.RemoveFinishedChild(context.Background(), name, transport.Call{})
	return compareVerifyCoreResult(v, exit, logPath)
}

// waitForVerifyExit polls the child's exit file every 200ms until it carries
// the well-formed line (decision 6) or the timeout expires.
func waitForVerifyExit(path string, timeout time.Duration) (int, bool) {
	deadline := time.Now().Add(timeout)
	for {
		if exit, ok := readVerifyExit(path); ok {
			return exit, true
		}
		if !time.Now().Before(deadline) {
			return 0, false
		}
		time.Sleep(verifyExitPoll)
	}
}

// readVerifyExit reads the child's exit file: ok is true only when the file
// carries the well-formed soho-verify-exit=<N> line.
func readVerifyExit(path string) (int, bool) {
	data, err := os.ReadFile(path)
	if err != nil {
		return 0, false
	}
	for _, line := range strings.Split(string(data), "\n") {
		rest, found := strings.CutPrefix(line, verifyExitPrefix)
		if !found {
			continue
		}
		code, err := strconv.Atoi(strings.TrimSpace(rest))
		if err != nil {
			return 0, false
		}
		return code, true
	}
	return 0, false
}

// compareVerifyCoreResult applies the b1 comparison to the child's outcome
// (decision 7): the expected exit against the exit file's exit; the expected
// text against the log the child teed, which joins both streams.
func compareVerifyCoreResult(v briefverify.Verify, exit int, logPath string) *jsonjs.Object {
	if v.Expect == "exit" {
		if exit == v.ExitCode {
			return verifyItem(v, "verified", "")
		}
		return verifyItem(v, "failed", fmt.Sprintf("exit %d, expected %d", exit, v.ExitCode))
	}
	data, err := os.ReadFile(logPath)
	if err != nil {
		return verifyItem(v, "not-run", "child evidence unreadable")
	}
	if strings.Contains(string(data), v.Text) {
		return verifyItem(v, "verified", "")
	}
	return verifyItem(v, "failed", "output lacks "+v.Text)
}
