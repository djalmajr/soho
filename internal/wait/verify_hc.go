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
	"errors"
	"fmt"
	"io/fs"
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
	// F1: the program resolves before the child launches — a missing program
	// is a start failure on the gate path, while bash would report its exit
	// 127 as if the program had run. An unresolvable program refuses the
	// item with the gate's start-failure text, without launching anything.
	fields := strings.Fields(v.Command)
	if err := resolveVerifyProgram(fields[0], dir); err != nil {
		return verifyItem(v, "not-run", "start failed: "+err.Error())
	}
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
	// F2: an unknown outcome means the request went out and the child may be
	// running: the wait does not give up, it keeps polling the exit file like
	// a normal launch and reports what the end shows. Every other RunChild
	// failure — a name conflict, a validation — refuses the item at once.
	unknown := rep.Err != nil && rep.Err.Kind == transport.FailureRunOutcomeUnknown
	if rep.Err != nil && !unknown {
		_ = child.runner.RemoveFinishedChild(context.Background(), name, transport.Call{})
		return verifyItem(v, "not-run", "child failed: "+rep.Err.Error())
	}
	exit, ok := waitForVerifyExit(exitPath, timeout)
	// F2/P3: at the end, normal or timeout, the child's record is cleaned by
	// name first and by address last.
	cleanupVerifyChild(child, name, rep.Value)
	if !ok {
		if unknown {
			// No exit file by the bound: the child's outcome stays unknown.
			return verifyItem(v, "not-run", "child outcome unknown")
		}
		// Decision 6: the bound expired — the item is not-run (timeout); the
		// cleanup above closed the child through its address.
		return verifyItem(v, "not-run", "timeout")
	}
	return compareVerifyCoreResult(v, exit, logPath)
}

// verifyChildCleanupBound is how long the post-item child cleanup retries the
// name-based removal, and verifyChildCleanupRetry the pause between attempts
// (F2/P3): the exit file can appear before the backend marks the child
// finished, so one refusal must not abandon the record.
const (
	verifyChildCleanupBound = 2 * time.Second
	verifyChildCleanupRetry = 100 * time.Millisecond
)

// cleanupVerifyChild cleans the child's record after the item ended, normal
// or timeout (F2 and its P3): the name-based RemoveFinishedChild is retried
// for up to 2s, because the exit file can appear before the backend marks
// the child finished; when it is still not accepted, the runtime closes the
// child by its RunChild address — Close serves a live and a finished child
// alike (hc kill + hc rm). An empty address — the unknown-outcome launch
// never got one — leaves only the name-based removal; the transport has no
// API that closes a live child by name.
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

// resolveVerifyProgram resolves the command's program the way the gate's
// exec.Command would (F1): a name without a separator is looked up with
// exec.LookPath — the same lookup the gate's start performs — and a name
// with a separator is the path the child execs, relative to the item's
// directory when it is not absolute. The refusal error carries the gate's
// start-failure shape (fork/exec <name>: <cause>), so both paths report a
// missing program with the same text.
func resolveVerifyProgram(name, dir string) error {
	if !strings.ContainsAny(name, `/\`) {
		_, err := exec.LookPath(name)
		return err
	}
	path := name
	if !filepath.IsAbs(path) {
		path = filepath.Join(dir, name)
	}
	info, err := os.Stat(path)
	if err != nil {
		var pathErr *fs.PathError
		if errors.As(err, &pathErr) {
			pathErr.Op = "fork/exec"
			pathErr.Path = name
			return pathErr
		}
		return err
	}
	if info.IsDir() || info.Mode()&0o111 == 0 {
		return &fs.PathError{Op: "fork/exec", Path: name, Err: fs.ErrPermission}
	}
	return nil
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
