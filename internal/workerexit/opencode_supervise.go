//go:build (darwin && !ios) || (linux && !android)

package workerexit

import (
	"bufio"
	"context"
	"crypto/rand"
	"encoding/hex"
	"fmt"
	"io"
	"net"
	"os"
	"path/filepath"
	"sync"
	"time"
)

// SuperviseArgs extends ParseArgs with the optional private --adapter pair.
func SuperviseArgs(args []string) (Launch, string, error) {
	if len(args) >= 4 && args[0] == "--root" && args[2] == "--adapter" {
		base, err := ParseArgs(append(append([]string(nil), args[:2]...), args[4:]...))
		return base, args[3], err
	}
	launch, err := ParseArgs(args)
	return launch, "", err
}

// openCodeSuperviseRuntimeHook is a same-package test seam for a started runtime.
var openCodeSuperviseRuntimeHook func(*OpenCodeRuntime)

// openCodeSuperviseLaunchHook is a same-package test seam that rewrites the
// adapter launch before the runtime starts. It is nil in production, where the
// adapter keeps its own budgets.
var openCodeSuperviseLaunchHook func(*OpenCodeLaunch)

// superviseOpenCodeRuntime runs the private OpenCode adapter as the exact
// child of this supervisor and serves the same nonce-bound request channel.
// The wrapper exit is the adapter's typed normal completion, never a generic
// kill or a caller-guessed PID.
func superviseOpenCodeRuntime(root, terminal string, launch Launch) (int, error) {
	if err := ValidAdapterArgs(OpenCodeAdapter, launch.Args); err != nil {
		return clientExitCode, err
	}
	claim, err := claimRoot(root)
	if err != nil {
		return clientExitCode, err
	}
	var listener *net.UnixListener
	var socket *ownedSocket
	defer func() {
		if listener != nil {
			_ = listener.Close()
			socket.remove()
		}
		claim.release()
	}()
	listener, err = net.ListenUnix("unix", &net.UnixAddr{Name: filepath.Join(root, SocketFile), Net: "unix"})
	if err != nil {
		return clientExitCode, ErrUnavailable
	}
	listener.SetUnlinkOnClose(false)
	socketPath := filepath.Join(root, SocketFile)
	info, err := os.Lstat(socketPath)
	if err != nil || info.Mode()&os.ModeSocket == 0 || !owned(info) {
		return clientExitCode, ErrUnavailable
	}
	if err := os.Chmod(socketPath, 0o600); err != nil {
		return clientExitCode, ErrUnavailable
	}
	socket = &ownedSocket{path: socketPath, info: info}

	nonce := make([]byte, 16)
	if _, err := rand.Read(nonce); err != nil {
		return clientExitCode, ErrUnavailable
	}
	identity := Identity{
		Terminal:      terminal,
		Nonce:         hex.EncodeToString(nonce),
		SupervisorPID: os.Getpid(),
	}
	env := map[string]string{"HC_TERMINAL_ID": terminal}
	if wd, err := os.Getwd(); err == nil {
		env["PWD"] = wd
	}
	ocLaunch := OpenCodeLaunch{
		Root:     root,
		Program:  launch.Program,
		Args:     launch.Args,
		Cwd:      os.Getenv("PWD"),
		Env:      env,
		Terminal: terminal,
		Nonce:    identity.Nonce,
	}
	if openCodeSuperviseLaunchHook != nil {
		openCodeSuperviseLaunchHook(&ocLaunch)
	}
	runtime, err := StartOpenCode(context.Background(), ocLaunch)
	if err != nil {
		// The refusal keeps the adapter's own cause behind the fixed
		// ErrUnavailable token: the exit status and the errors.Is verdict
		// stay exactly as before, and stderr names the failing stage.
		return clientExitCode, fmt.Errorf("%w: %w", ErrUnavailable, err)
	}
	if openCodeSuperviseRuntimeHook != nil {
		openCodeSuperviseRuntimeHook(runtime)
	}
	ready, ok := runtime.Ready()
	if !ok || ready.PID <= 0 {
		runtime.Rollback()
		runtime.closeAssets()
		return clientExitCode, ErrUnavailable
	}
	identity.ChildPID = ready.PID
	if err := writeReceipt(root, Receipt{Version: Version, Identity: identity}); err != nil {
		runtime.Rollback()
		runtime.closeAssets()
		return clientExitCode, err
	}
	guard := &openCodeGuard{runtime: runtime, expected: identity}
	done := make(chan struct{})
	go serveAdapter(listener, guard, done)
	result := runtime.Await()
	guard.markDone()
	close(done)
	removeOwnedReceipt(root, identity)
	if result != nil {
		runtime.closeAssets()
		return clientExitCode, ErrUnavailable
	}
	if err := runtime.discardAssets(); err != nil {
		return clientExitCode, err
	}
	return 0, nil
}

// openCodeGuard accepts only the exact binding and turns it into one adapter
// request on the observed child PID.
type openCodeGuard struct {
	runtime  *OpenCodeRuntime
	expected Identity
	done     bool
	mu       sync.Mutex
}

func (g *openCodeGuard) handle(id Identity) bool {
	g.mu.Lock()
	defer g.mu.Unlock()
	if g.done || id != g.expected {
		return false
	}
	ready, ok := g.runtime.Ready()
	if !ok || !SameIdentity(id, ready) {
		return false
	}
	return g.runtime.RequestExit(id.Terminal, id.Nonce, ready.PID) == nil
}

func (g *openCodeGuard) markDone() {
	g.mu.Lock()
	g.done = true
	g.mu.Unlock()
}

func serveAdapter(listener *net.UnixListener, guard *openCodeGuard, done <-chan struct{}) {
	for {
		conn, err := listener.Accept()
		if err != nil {
			return
		}
		go func() {
			select {
			case <-done:
				_ = conn.Close()
				return
			default:
			}
			answerAdapter(conn, guard)
		}()
	}
}

func answerAdapter(conn net.Conn, guard *openCodeGuard) {
	defer func() { _ = conn.Close() }()
	_ = conn.SetDeadline(time.Now().Add(RequestTimeout))
	reader := bufio.NewReader(io.LimitReader(conn, int64(MaxRequestBytes+1)))
	line, err := reader.ReadBytes('\n')
	if err != nil {
		return
	}
	var req Request
	accepted := decodeExact(line, MaxRequestBytes, &req) == nil && SameRequest(req, guard.expected) && guard.handle(req.Identity)
	response := Response{Version: Version, Accepted: accepted}
	if !accepted {
		response.Reason = ErrInvalid.Error()
	}
	body := encode(response)
	if len(body) > 0 {
		_, _ = conn.Write(body)
	}
}

// SameIdentity compares the receipt binding with the ready TUI identity.
func SameIdentity(id Identity, ready OpenCodeReady) bool {
	return id.Terminal == ready.Terminal && id.Nonce == ready.Nonce && id.ChildPID == ready.PID
}
