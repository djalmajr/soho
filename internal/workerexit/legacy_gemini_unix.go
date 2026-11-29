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
	"os/signal"
	"path/filepath"
	"sync"
	"syscall"
	"time"

	"github.com/djalmajr/soho/internal/platform"
)

// This file is the low-level private supervisor for a legacy Herdr Gemini
// worker. It is not wired into spawn, release, flags, settings or the public
// CLI. The shell that starts the wrapper has already granted the foreground
// group; this code never calls Setpgid and never takes over a terminal. The
// only process it may signal is the exact direct child it started itself.

// ReadLegacyReceipt and SendLegacy are the controller-side channel calls for
// a legacy pane. They reuse the bounded Core channel mechanics but qualify
// the identity with the legacy wN:pN rule, never by loosening ValidIdentity.
func ReadLegacyReceipt(ctx context.Context, root string) (Receipt, error) {
	return readReceiptWith(ctx, root, ValidLegacyIdentity)
}

func SendLegacy(ctx context.Context, root string, id Identity) (bool, error) {
	return sendWith(ctx, root, id, ValidLegacyIdentity)
}

const (
	// legacyGeminiDrainTimeout is the one absolute supervisor-owned bound
	// after the child is reaped. The poll cadence is not a settling delay.
	legacyGeminiDrainTimeout = 15 * time.Second
	legacyGeminiPoll         = 10 * time.Millisecond
)

// Nil-by-default fixtures for the supervisor refusal boundaries. Production
// never installs one; a test installs a hook only in its own process.
var (
	legacyBeforeListenHook    func()
	legacyAfterListenHook     func()
	legacySocketChmodHook     func(string) error
	legacyAfterChildStartHook func(*exec.Cmd)
	legacyNonceReadHook       func([]byte) (int, error)
	legacyIdentityHook        func(*Identity)
)

// Nil-by-default fixture seams for the receipt publication boundaries. Production
// never installs one; a test installs a hook only in its own process.
var (
	// legacyReceiptWriterHook observes the exclusive receipt writer before
	// the producer closes it.
	legacyReceiptWriterHook func(*os.File)
	// legacyReceiptPublishHook runs after the proof exists and before the
	// public hard link is created.
	legacyReceiptPublishHook func()
	// legacyReceiptPostLinkHook runs after the public hard link is created
	// and before the published inode is checked.
	legacyReceiptPostLinkHook func()
)

// writeLegacyReceipt publishes the bound receipt from its proven exclusive
// temp. The temp is held, verified and anchored in the proof directory
// before any public receipt appears: the controller can never observe a
// public leaf without the proof that pins the exact inode. The generic Core
// writeReceipt is left untouched; the hard link refuses a public leaf that
// appeared in the meantime, and the proven temp is left for cleanup rather
// than removed over a contender.
func writeLegacyReceipt(root string, receipt Receipt) error {
	dir, err := checkRoot(root)
	if err != nil {
		return err
	}
	body := encode(receipt)
	if len(body) == 0 || len(body) > MaxReceiptBytes {
		return ErrInvalid
	}
	tmpBase := ReceiptFile + ".tmp"
	tmp := filepath.Join(dir, tmpBase)
	if _, err := ownedFile(tmp, 0); err == nil {
		return ErrRoot
	}
	if _, err := os.Lstat(filepath.Join(dir, ReceiptFile)); !errors.Is(err, os.ErrNotExist) {
		return ErrUnavailable
	}
	file, err := os.OpenFile(tmp, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600)
	if err != nil {
		return ErrUnavailable
	}
	if legacyReceiptWriterHook != nil {
		legacyReceiptWriterHook(file)
	}
	_, writeErr := file.Write(body)
	info, statErr := file.Stat()
	proofErr := error(nil)
	if writeErr == nil && statErr == nil {
		proofErr = legacyLinkTempProof(dir, tmpBase, legacyProofLeafNames[ReceiptFile], info)
	}
	closeErr := file.Close()
	removeTmp := func() {
		if info == nil {
			return
		}
		if after, err := os.Lstat(tmp); err == nil && os.SameFile(info, after) {
			_ = os.Remove(tmp)
		}
	}
	if writeErr != nil || statErr != nil || closeErr != nil || proofErr != nil {
		removeTmp()
		return ErrUnavailable
	}
	// The public leaf is published only after its proof exists, via the
	// same-directory hard link: a contender created after the link fails.
	if legacyReceiptPublishHook != nil {
		legacyReceiptPublishHook()
	}
	if err := os.Link(tmp, filepath.Join(dir, ReceiptFile)); err != nil {
		removeTmp()
		return ErrUnavailable
	}
	if legacyReceiptPostLinkHook != nil {
		legacyReceiptPostLinkHook()
	}
	published, err := os.Lstat(filepath.Join(dir, ReceiptFile))
	if err != nil || !os.SameFile(info, published) {
		removeTmp()
		return ErrUnavailable
	}
	removeTmp()
	return nil
}

// legacyGuard records the single accepted signal request separately from
// completion. A request acknowledgement is written before the child is
// reaped; the completion artifact is written only after the drain succeeds.
type legacyGuard struct {
	signal    *signalGuard
	mu        sync.Mutex
	requested bool
}

func (g *legacyGuard) accept() bool {
	g.mu.Lock()
	defer g.mu.Unlock()
	if g.requested || !g.signal.signalOnce() {
		return false
	}
	g.requested = true
	return true
}

func (g *legacyGuard) wasRequested() bool {
	g.mu.Lock()
	defer g.mu.Unlock()
	return g.requested
}

// superviseLegacyGeminiRuntime owns one private invocation. It requires the
// already granted supervisor-led foreground group, binds the launch root to
// the exact legacy pane and both distinct positive PIDs, and preserves the
// child's actual wait status. Completion is published only on the accepted
// request path after a trusted group drain.
func superviseLegacyGeminiRuntime(root, terminal string, launch Launch) (int, error) {
	if !ValidLegacyTerminal(terminal) {
		return clientExitCode, ErrMalformed
	}
	pgid := syscall.Getpgrp()
	if pgid <= 0 || pgid != os.Getpid() {
		return clientExitCode, ErrUnavailable
	}
	dir, err := checkRoot(root)
	if err != nil {
		return clientExitCode, err
	}
	if len(filepath.Join(dir, SocketFile)) > 104 {
		return clientExitCode, ErrRoot
	}
	claim, err := claimRoot(root)
	if err != nil {
		return clientExitCode, err
	}
	// The supervisor is the producer of the startup artifacts: before the
	// bound receipt can admit the launch, the claim's exclusive marker and
	// the socket must be anchored in the private proof directory.
	var claimMarkerInfo os.FileInfo
	claimMarkerInfo, err = legacyClaimMarker(dir)
	if err != nil {
		releaseLegacyClaim(dir, claim, claimMarkerInfo)
		return clientExitCode, ErrUnavailable
	}
	var listener *net.UnixListener
	defer func() {
		if listener != nil {
			// Startup and request artifacts stay on disk for the later
			// public consumer; closing does not unlink our socket.
			_ = listener.Close()
		}
	}()

	if legacyBeforeListenHook != nil {
		legacyBeforeListenHook()
	}
	listener, err = net.ListenUnix("unix", &net.UnixAddr{Name: filepath.Join(dir, SocketFile), Net: "unix"})
	if err != nil {
		releaseLegacyClaim(dir, claim, claimMarkerInfo)
		return clientExitCode, ErrUnavailable
	}
	listener.SetUnlinkOnClose(false)
	if legacyAfterListenHook != nil {
		legacyAfterListenHook()
	}
	socketPath := filepath.Join(dir, SocketFile)
	info, err := os.Lstat(socketPath)
	if err != nil || info.Mode()&os.ModeSocket == 0 || !owned(info) {
		releaseLegacyClaim(dir, claim, claimMarkerInfo)
		return clientExitCode, ErrUnavailable
	}
	chmodErr := error(nil)
	if legacySocketChmodHook != nil {
		chmodErr = legacySocketChmodHook(socketPath)
	} else {
		chmodErr = os.Chmod(socketPath, 0o600)
	}
	if chmodErr != nil {
		releaseLegacyClaim(dir, claim, claimMarkerInfo)
		return clientExitCode, ErrUnavailable
	}
	if err := legacyLinkLeaf(dir, SocketFile, info); err != nil {
		releaseLegacyClaim(dir, claim, claimMarkerInfo)
		return clientExitCode, ErrUnavailable
	}

	// A terminal interrupt already reaches Gemini in this foreground
	// group. Catch it here so the supervisor can still reap the child and
	// return its status. The child's exec restores the caught dispositions.
	terminalSignals := make(chan os.Signal, 1)
	signal.Notify(terminalSignals, syscall.SIGINT, syscall.SIGQUIT)
	defer signal.Stop(terminalSignals)

	cmd := exec.Command(launch.Program, launch.Args...)
	cmd.Stdin, cmd.Stdout, cmd.Stderr = os.Stdin, os.Stdout, os.Stderr
	if err := cmd.Start(); err != nil {
		releaseLegacyClaim(dir, claim, claimMarkerInfo)
		return clientExitCode, ErrUnavailable
	}
	if legacyAfterChildStartHook != nil {
		legacyAfterChildStartHook(cmd)
	}
	nonce := make([]byte, 16)
	nonceErr := error(nil)
	if legacyNonceReadHook != nil {
		_, nonceErr = legacyNonceReadHook(nonce)
	} else {
		_, nonceErr = rand.Read(nonce)
	}
	if nonceErr != nil {
		_ = cmd.Process.Kill()
		_ = cmd.Wait()
		releaseLegacyClaim(dir, claim, claimMarkerInfo)
		return clientExitCode, ErrUnavailable
	}
	identity := Identity{
		Terminal:      terminal,
		Nonce:         hex.EncodeToString(nonce),
		SupervisorPID: os.Getpid(),
		ChildPID:      cmd.Process.Pid,
	}
	if legacyIdentityHook != nil {
		legacyIdentityHook(&identity)
	}
	if identity.SupervisorPID <= 0 || identity.ChildPID <= 0 || identity.SupervisorPID == identity.ChildPID {
		_ = cmd.Process.Kill()
		_ = cmd.Wait()
		releaseLegacyClaim(dir, claim, claimMarkerInfo)
		return clientExitCode, ErrUnavailable
	}
	// Record the direct child's launch-owned start identity before the
	// controller can read the receipt. The shell may exec its final
	// interpreter later; the start identity survives that exec.
	_, planID, planErr := readLegacyGeminiProgram(dir)
	start, _, startLive := platform.ProcStartIdentity(cmd.Process.Pid, platform.EnvFromOS())
	if planErr != nil || start == "" || startLive != platform.ProcRunning {
		_ = cmd.Process.Kill()
		_ = cmd.Wait()
		releaseLegacyClaim(dir, claim, claimMarkerInfo)
		return clientExitCode, ErrUnavailable
	}
	if err := writeLegacyChildIdentity(root, legacyChildIdentity{
		Version: Version, ChildPID: cmd.Process.Pid, Start: start, ProgramID: planID,
	}); err != nil {
		_ = cmd.Process.Kill()
		_ = cmd.Wait()
		releaseLegacyClaim(dir, claim, claimMarkerInfo)
		return clientExitCode, err
	}
	if err := writeLegacyReceipt(root, Receipt{Version: Version, Identity: identity}); err != nil {
		_ = cmd.Process.Kill()
		_ = cmd.Wait()
		releaseLegacyClaim(dir, claim, claimMarkerInfo)
		return clientExitCode, err
	}

	guard := &legacyGuard{signal: &signalGuard{cmd: cmd, expected: identity}}
	done := make(chan struct{})
	go legacyServe(listener, guard, done)
	waitErr := cmd.Wait()
	guard.signal.markWaited()
	close(done)
	status, statusErr := exitStatus(waitErr)
	if statusErr != nil {
		return clientExitCode, statusErr
	}
	if guard.wasRequested() {
		// The group helper re-verifies that this supervisor is still the
		// live leader on every snapshot; a failed read, an expired bound,
		// a changed identity or a remaining member all refuse completion.
		drainCtx, cancel := context.WithTimeout(context.Background(), legacyGeminiDrainTimeout)
		err := waitLegacyForegroundGroupDrained(drainCtx, legacyGeminiPoll)
		cancel()
		if err == nil {
			completion := LegacyCompletion{
				Version:  Version,
				Identity: identity,
				PGID:     pgid,
				ExitCode: status,
			}
			if err := writeLegacyCompletion(root, completion); err != nil {
				return clientExitCode, err
			}
		}
	}
	return status, nil
}

// releaseLegacyClaim removes the marker (while it is still the exact inode
// the producer created) and then releases the claim. It never removes a
// claim whose marker has been swapped.
func releaseLegacyClaim(dir string, claim *rootClaim, markerInfo os.FileInfo) {
	if markerInfo != nil {
		legacyClaimMarkerRelease(dir, markerInfo)
	}
	claim.release()
}

func legacyServe(listener *net.UnixListener, guard *legacyGuard, done <-chan struct{}) {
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
			legacyAnswer(conn, guard)
		}()
	}
}

func legacyAnswer(conn net.Conn, guard *legacyGuard) {
	defer func() { _ = conn.Close() }()
	_ = conn.SetDeadline(time.Now().Add(RequestTimeout))
	reader := bufio.NewReader(io.LimitReader(conn, int64(MaxRequestBytes+1)))
	line, err := reader.ReadBytes('\n')
	if err != nil || len(line) > MaxRequestBytes {
		return
	}
	var req Request
	if decodeExact(line, MaxRequestBytes, &req) != nil || !SameRequest(req, guard.signal.expected) {
		_ = writeResponse(conn, Response{Version: Version, Reason: describe(ErrInvalid)})
		return
	}
	_ = writeResponse(conn, Response{Version: Version, Accepted: guard.accept(), Reason: describe(ErrClosed)})
}

// legacyCompletionPublishHook is a deterministic same-package seam invoked
// after the exclusive temp is written and before publication.
var legacyCompletionPublishHook func()

// writeLegacyCompletion publishes one inode-safe, bounded marker. The final
// step is a same-directory hard link to the exclusive temp: os.Link fails
// when the leaf already exists, so a contender created after the initial Lstat
// can never be replaced. Cleanup removes only the exact temp inode.
func writeLegacyCompletion(root string, completion LegacyCompletion) error {
	dir, err := checkRoot(root)
	if err != nil {
		return err
	}
	body := encode(completion)
	if len(body) == 0 || len(body) > MaxReceiptBytes {
		return ErrInvalid
	}
	path := filepath.Join(dir, LegacyCompletionFile)
	if _, err := os.Lstat(path); !errors.Is(err, os.ErrNotExist) {
		return ErrUnavailable
	}
	tmpBase := LegacyCompletionFile + ".tmp"
	tmp := filepath.Join(dir, tmpBase)
	if _, err := ownedFile(tmp, 0); err == nil {
		return ErrRoot
	}
	file, err := os.OpenFile(tmp, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600)
	if err != nil {
		return ErrUnavailable
	}
	_, writeErr := file.Write(body)
	info, statErr := file.Stat()
	// The exclusive temp is the producer's proof: anchor it in the private
	// proof directory while the descriptor is still open, before any
	// no-clobber publication can happen. A retained proof from a failed
	// publication never qualifies another public leaf.
	proofErr := error(nil)
	if writeErr == nil && statErr == nil {
		proofErr = legacyLinkCompletionTemp(dir, tmpBase, info)
	}
	closeErr := file.Close()
	removeTmp := func() {
		if info == nil {
			return
		}
		if after, err := os.Lstat(tmp); err == nil && os.SameFile(info, after) {
			_ = os.Remove(tmp)
		}
	}
	if writeErr != nil || statErr != nil || closeErr != nil || proofErr != nil {
		removeTmp()
		return ErrUnavailable
	}
	if legacyCompletionPublishHook != nil {
		legacyCompletionPublishHook()
	}
	if err := os.Link(tmp, path); err != nil {
		removeTmp()
		return ErrUnavailable
	}
	published, err := os.Lstat(path)
	if err != nil || !os.SameFile(info, published) {
		removeTmp()
		return ErrUnavailable
	}
	removeTmp()
	return nil
}

// ReadLegacyCompletion is the controller-side read of the bounded completion
// artifact. It uses the shared no-follow regular reader, compares the pre-read
// inode with the opened handle and repeats the identity check after the read,
// so a FIFO, symlink or raced replacement cannot block or answer it.
func ReadLegacyCompletion(ctx context.Context, root string) (LegacyCompletion, error) {
	dir, err := checkRoot(root)
	if err != nil {
		return LegacyCompletion{}, err
	}
	path := filepath.Join(dir, LegacyCompletionFile)
	var completion LegacyCompletion
	err = readOwnedRegular(ctx, path, MaxReceiptBytes, func(data []byte) error {
		if decodeExact(data, MaxReceiptBytes, &completion) != nil || !ValidLegacyCompletion(completion) {
			return ErrInvalid
		}
		return nil
	})
	if err != nil {
		return LegacyCompletion{}, err
	}
	return completion, nil
}
