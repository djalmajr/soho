//go:build (darwin && !ios) || (linux && !android)

package workerexit

import (
	"bufio"
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"io"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"sync"
	"syscall"
	"time"

	"github.com/djalmajr/soho/internal/platform"
)

// clientExitCode is the supervisor's refusal status for a bad invocation or a
// channel it could not own. It is deliberately not a CLI status.
const clientExitCode = 125

// claimName is the short, exclusive marker inside an independently allocated
// launch root. Creating it with Mkdir is the atomic first claim: only one
// supervisor can own a root, and a stale claim is never reassigned here.
const claimName = "claim"

// signalGuard owns the one child the supervisor started. The mutex makes the
// signal/Wait ordering explicit: a request can never signal after Wait has
// reaped the child, and two requests can never deliver two signals.
type signalGuard struct {
	mu       sync.Mutex
	cmd      *exec.Cmd
	expected Identity
	signaled bool
	waited   bool
}

func (g *signalGuard) signalOnce() bool {
	g.mu.Lock()
	defer g.mu.Unlock()
	if g.waited {
		return false
	}
	if g.signaled {
		return true
	}
	if err := g.cmd.Process.Signal(syscall.SIGTERM); err != nil {
		return false
	}
	g.signaled = true
	return true
}

func (g *signalGuard) markWaited() {
	g.mu.Lock()
	defer g.mu.Unlock()
	g.waited = true
}

// rootClaim is the exclusive claim this launch created. release only removes
// the same directory inode it created, so a replacement claim is never
// unlinked by its predecessor's cleanup.
type rootClaim struct {
	path string
	info os.FileInfo
}

func (c *rootClaim) release() {
	if c == nil {
		return
	}
	if after, err := os.Lstat(c.path); err == nil && os.SameFile(c.info, after) {
		_ = os.Remove(c.path)
	}
}

// claimRoot refuses a root that already holds a socket, receipt or claim, then
// atomically marks it. It never unlinks or adopts another launch's files, and
// it rejects a pre-existing claim even when no process is currently running —
// stale ownership is cleared by the caller's verified cleanup of that launch.
func claimRoot(root string) (*rootClaim, error) {
	dir, err := checkRoot(root)
	if err != nil {
		return nil, err
	}
	for _, leaf := range []string{SocketFile, ReceiptFile, claimName} {
		if _, err := os.Lstat(filepath.Join(dir, leaf)); !errors.Is(err, os.ErrNotExist) {
			return nil, ErrUnavailable
		}
	}
	path := filepath.Join(dir, claimName)
	if len(path) > 104 {
		return nil, ErrRoot
	}
	if err := os.Mkdir(path, 0o700); err != nil {
		return nil, ErrUnavailable
	}
	_ = os.Chmod(path, 0o700)
	info, err := os.Lstat(path)
	if err != nil || !info.IsDir() || info.Mode()&os.ModeSymlink != 0 || !owned(info) {
		return nil, ErrUnavailable
	}
	return &rootClaim{path: path, info: info}, nil
}

// ownedSocket records the exact socket inode this launch bound. It is the
// only socket final cleanup is allowed to unlink.
type ownedSocket struct {
	path string
	info os.FileInfo
}

func (s *ownedSocket) remove() {
	if s == nil {
		return
	}
	if after, err := os.Lstat(s.path); err == nil && os.SameFile(s.info, after) {
		_ = os.Remove(s.path)
	}
}

// Supervise is the private launcher entry point. It claims an exclusive root
// before any child starts, consumes only the control arguments, owns the CLI
// child, publishes the exact binding and serves the cooperative-exit socket
// until the child exits. It returns the child's actual exit status (128+signal
// when signaled) or a fixed refusal status.
func Supervise(args []string) (code int, err error) {
	launch, adapter, parseErr := SuperviseArgs(args)
	if parseErr != nil {
		return clientExitCode, parseErr
	}
	terminal := os.Getenv("HC_TERMINAL_ID")
	switch adapter {
	case LegacyGeminiAdapter:
		// Legacy panes use their own bounded wN:pN address and are
		// qualified inside the legacy supervisor. The direct private
		// adapter entry also supports its existing test/controller input.
		if pane := os.Getenv("HERDR_PANE_ID"); pane != "" {
			terminal = pane
		}
		return superviseLegacyGeminiRuntime(launch.Root, terminal, launch)
	case OpenCodeAdapter:
		if !ValidTerminal(terminal) {
			return clientExitCode, ErrMalformed
		}
		return superviseOpenCodeRuntime(launch.Root, terminal, launch)
	case CodexAdapter:
		return superviseCodexRuntime(launch.Root, os.Getenv("PWD"), launch)
	}
	if !ValidTerminal(terminal) {
		return clientExitCode, ErrMalformed
	}
	root, rootErr := checkRoot(launch.Root)
	if rootErr != nil {
		return clientExitCode, rootErr
	}
	if len(filepath.Join(root, SocketFile)) > 104 {
		return clientExitCode, ErrRoot
	}
	claim, err := claimRoot(root)
	if err != nil {
		return clientExitCode, err
	}
	var listener *net.UnixListener
	var socket *ownedSocket
	var cmd *exec.Cmd
	started, finished := false, false
	defer func() {
		if started && !finished {
			_ = cmd.Process.Kill()
			_ = cmd.Wait()
		}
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
	// Removal is delegated to ownedSocket, which checks the inode. The
	// listener's default unlink-on-close would remove a replacement socket.
	listener.SetUnlinkOnClose(false)
	socketPath := filepath.Join(root, SocketFile)
	socketInfo, err := os.Lstat(socketPath)
	if err != nil || socketInfo.Mode()&os.ModeSocket == 0 || !owned(socketInfo) {
		return clientExitCode, ErrUnavailable
	}
	if err := os.Chmod(socketPath, 0o600); err != nil {
		return clientExitCode, ErrUnavailable
	}
	socket = &ownedSocket{path: socketPath, info: socketInfo}

	cmd = exec.Command(launch.Program, launch.Args...)
	cmd.Stdin, cmd.Stdout, cmd.Stderr = os.Stdin, os.Stdout, os.Stderr
	if err := cmd.Start(); err != nil {
		return clientExitCode, ErrUnavailable
	}
	started = true
	nonce := make([]byte, 16)
	if _, err := rand.Read(nonce); err != nil {
		return clientExitCode, ErrUnavailable
	}
	identity := Identity{
		Terminal:      terminal,
		Nonce:         hex.EncodeToString(nonce),
		SupervisorPID: os.Getpid(),
		ChildPID:      cmd.Process.Pid,
	}
	if err := writeReceipt(root, Receipt{Version: Version, Identity: identity}); err != nil {
		return clientExitCode, err
	}

	guard := &signalGuard{cmd: cmd, expected: identity}
	done := make(chan struct{})
	go serve(listener, guard, done)
	waitErr := cmd.Wait()
	finished = true
	guard.markWaited()
	close(done)
	removeOwnedReceipt(root, identity)
	return exitStatus(waitErr)
}

// serve answers requests until the listener is closed after Wait. A request
// is never allowed to read stdin, the environment or a client-chosen PID.
func serve(listener *net.UnixListener, guard *signalGuard, done <-chan struct{}) {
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
			answer(conn, guard)
		}()
	}
}

func answer(conn net.Conn, guard *signalGuard) {
	defer func() { _ = conn.Close() }()
	_ = conn.SetDeadline(time.Now().Add(RequestTimeout))
	// One newline-terminated JSON value, bounded before decoding. Reading to
	// EOF would wait for a client that is still waiting for our answer.
	reader := bufio.NewReader(io.LimitReader(conn, int64(MaxRequestBytes+1)))
	line, err := reader.ReadBytes('\n')
	if err != nil || len(line) > MaxRequestBytes {
		return
	}
	var req Request
	if decodeExact(line, MaxRequestBytes, &req) != nil || !SameRequest(req, guard.expected) {
		_ = writeResponse(conn, Response{Version: Version, Reason: describe(ErrInvalid)})
		return
	}
	_ = writeResponse(conn, Response{Version: Version, Accepted: guard.signalOnce()})
}

func writeResponse(conn net.Conn, response Response) error {
	body := encode(response)
	if len(body) == 0 {
		return ErrUnavailable
	}
	_, err := conn.Write(body)
	return err
}

// exitStatus maps the child's real Wait result to the supervisor's status. A
// signaled child reports 128+signal, so a SIGTERM that the CLI does not trap
// still surfaces as 143, the same value a trapped exit reports.
func exitStatus(err error) (int, error) {
	if err == nil {
		return 0, nil
	}
	var exited *exec.ExitError
	if errors.As(err, &exited) {
		if status, ok := exited.Sys().(syscall.WaitStatus); ok && status.Signaled() {
			return 128 + int(status.Signal()), nil
		}
		return exited.ExitCode(), nil
	}
	return clientExitCode, ErrUnavailable
}

// ReadReceipt reads the versioned launch receipt only from a short owned
// directory and a regular 0600 file of the same user. It is bounded and
// checked again after the read, so a replaced or redirected file is refused.
func ReadReceipt(ctx context.Context, root string) (Receipt, error) {
	return readReceiptWith(ctx, root, ValidIdentity)
}

// legacyArtifactReadHook runs after the no-follow open and descriptor stat,
// before the pre-read pathname recheck. Tests use it to install a replacement
// without timing sleeps.
var (
	legacyArtifactReadHook     func()
	legacyArtifactPostReadHook func()
)

// ownedRegularValidatedHook is a test seam after validation and the final
// pathname check, while the original descriptor is still pinned.
var ownedRegularValidatedHook func(*os.File, os.FileInfo)

// readOwnedRegular keeps the opened leaf pinned through the bounded read,
// validation, and final pathname check. Keeping the original descriptor
// open prevents an unlink and recreation from reusing its inode.
func readOwnedRegular(ctx context.Context, path string, limit int, validate func([]byte) error) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	info, err := ownedFile(path, 0)
	if err != nil || !info.Mode().IsRegular() {
		return ErrUnavailable
	}
	file, err := platform.OpenRegularFileNoFollow(path)
	if err != nil {
		return ErrUnavailable
	}
	defer func() { _ = file.Close() }()
	opened, err := file.Stat()
	if err != nil || !os.SameFile(info, opened) || opened.Size() != info.Size() ||
		opened.Mode().Perm() != 0o600 || !owned(opened) {
		return ErrUnavailable
	}
	if legacyArtifactReadHook != nil {
		legacyArtifactReadHook()
	}
	if !ownedLeafStill(ctx, path, opened) {
		return ErrUnavailable
	}
	data, err := io.ReadAll(io.LimitReader(file, int64(limit+1)))
	if err != nil {
		return ErrUnavailable
	}
	if legacyArtifactPostReadHook != nil {
		legacyArtifactPostReadHook()
	}
	if err := validate(data); err != nil {
		return err
	}
	if !ownedLeafStill(ctx, path, opened) {
		return ErrUnavailable
	}
	if ownedRegularValidatedHook != nil {
		ownedRegularValidatedHook(file, opened)
	}
	return nil
}

// ownedLeafStill repeats the identity and size check after a read, so a leaf
// replaced while the bytes were being read cannot answer the caller.
func ownedLeafStill(ctx context.Context, path string, info os.FileInfo) bool {
	if ctx.Err() != nil || info == nil {
		return false
	}
	after, err := os.Lstat(path)
	return err == nil && os.SameFile(info, after) && after.Size() == info.Size()
}

// readReceiptWith is the bounded reader shared by the Core and legacy
// namespaces. The validation function is supplied by the caller, so a legacy
// wN:pN identity never has to loosen the Core terminal codec.
func readReceiptWith(ctx context.Context, root string, valid func(Identity) bool) (Receipt, error) {
	dir, err := checkRoot(root)
	if err != nil {
		return Receipt{}, err
	}
	var receipt Receipt
	err = readOwnedRegular(ctx, filepath.Join(dir, ReceiptFile), MaxReceiptBytes, func(data []byte) error {
		if decodeExact(data, MaxReceiptBytes, &receipt) != nil ||
			receipt.Version != Version || !valid(receipt.Identity) {
			return ErrInvalid
		}
		return nil
	})
	if err != nil {
		return Receipt{}, err
	}
	return receipt, nil
}

// Send sends one exact identity to the supervisor's private socket. The
// controller supplies the already verified terminal, nonce and both PIDs from
// the receipt; none of them is used to choose a signal target.
func Send(ctx context.Context, root string, id Identity) (bool, error) {
	return sendWith(ctx, root, id, ValidIdentity)
}

// sendWith is the bounded request sender shared by the Core and legacy
// namespaces; the caller supplies the exact identity qualification.
func sendWith(ctx context.Context, root string, id Identity, valid func(Identity) bool) (bool, error) {
	if err := ctx.Err(); err != nil {
		return false, err
	}
	if !valid(id) {
		return false, ErrInvalid
	}
	dir, err := checkRoot(root)
	if err != nil {
		return false, err
	}
	path := filepath.Join(dir, SocketFile)
	info, err := ownedFile(path, os.ModeSocket)
	if err != nil {
		return false, ErrUnavailable
	}
	deadline, ok := ctx.Deadline()
	if !ok || time.Until(deadline) > DefaultTimeout {
		var cancel context.CancelFunc
		ctx, cancel = context.WithTimeout(ctx, DefaultTimeout)
		defer cancel()
		deadline, ok = ctx.Deadline()
	}
	dialer := &net.Dialer{Timeout: time.Until(deadline)}
	conn, err := dialer.DialContext(ctx, "unix", path)
	if err != nil {
		return false, ErrUnavailable
	}
	defer func() { _ = conn.Close() }()
	if after, statErr := os.Lstat(path); statErr != nil || !os.SameFile(info, after) {
		return false, ErrUnavailable
	}
	_ = conn.SetDeadline(deadline)
	body := encode(Request{Version: Version, Identity: id})
	if len(body) == 0 {
		return false, ErrUnavailable
	}
	if _, err := conn.Write(body); err != nil {
		return false, ErrUnavailable
	}
	answer, err := io.ReadAll(io.LimitReader(conn, int64(MaxReceiptBytes+1)))
	if err != nil {
		return false, ErrUnavailable
	}
	var response Response
	if decodeExact(answer, MaxReceiptBytes, &response) != nil || response.Version != Version {
		return false, ErrInvalid
	}
	if response.Accepted {
		return true, nil
	}
	if response.Reason == describe(ErrInvalid) {
		return false, ErrInvalid
	}
	return false, ErrClosed
}

// checkRoot accepts only an absolute, non-symlinked directory owned by this
// user with exactly 0700 permissions. Ancestors may be symlinks (a platform
// temp root often is); the directory itself and every channel leaf may not.
func checkRoot(root string) (string, error) {
	if root == "" || !filepath.IsAbs(root) || len(root) > MaxRootBytes {
		return "", ErrRoot
	}
	clean := filepath.Clean(root)
	info, err := os.Lstat(clean)
	if err != nil || info.Mode()&os.ModeSymlink != 0 || !info.IsDir() ||
		info.Mode().Perm() != 0o700 || !owned(info) {
		return "", ErrRoot
	}
	return clean, nil
}

// ownedFile checks a channel path before it is opened or connected: a regular
// file or socket of the same user at 0600, with no symlink at the leaf.
func ownedFile(path string, kind os.FileMode) (os.FileInfo, error) {
	info, err := os.Lstat(path)
	if err != nil || info.Mode()&os.ModeSymlink != 0 || info.Mode().Perm() != 0o600 || !owned(info) {
		return nil, ErrRoot
	}
	if kind != 0 && info.Mode()&kind == 0 {
		return nil, ErrRoot
	}
	return info, nil
}

func owned(info os.FileInfo) bool {
	stat, ok := info.Sys().(*syscall.Stat_t)
	return ok && stat.Uid == uint32(os.Getuid())
}

// writeReceipt publishes a receipt only into an unclaimed leaf. An existing
// receipt is never replaced: that would take over another launch's identity.
func writeReceipt(root string, receipt Receipt) error {
	dir, err := checkRoot(root)
	if err != nil {
		return err
	}
	body := encode(receipt)
	if len(body) == 0 || len(body) > MaxReceiptBytes {
		return ErrInvalid
	}
	path := filepath.Join(dir, ReceiptFile)
	if _, err := os.Lstat(path); !errors.Is(err, os.ErrNotExist) {
		return ErrUnavailable
	}
	tmp := filepath.Join(dir, ReceiptFile+".tmp")
	if _, err := ownedFile(tmp, 0); err == nil {
		return ErrRoot
	}
	file, err := os.OpenFile(tmp, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600)
	if err != nil {
		return ErrUnavailable
	}
	_, writeErr := file.Write(body)
	closeErr := file.Close()
	if writeErr != nil || closeErr != nil || os.Rename(tmp, path) != nil {
		_ = os.Remove(tmp)
		return ErrUnavailable
	}
	return nil
}

// removeOwnedReceipt removes only the receipt that still names this exact
// launch. A replacement or a foreign receipt is left for the caller's verified
// cleanup of that root.
func removeOwnedReceipt(root string, id Identity) {
	dir, err := checkRoot(root)
	if err != nil {
		return
	}
	if receipt, err := ReadReceipt(context.Background(), root); err == nil && receipt.Identity == id {
		_ = os.Remove(filepath.Join(dir, ReceiptFile))
	}
}
