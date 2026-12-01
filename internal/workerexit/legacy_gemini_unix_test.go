//go:build (darwin && !ios) || (linux && !android)

package workerexit

import (
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/djalmajr/soho/internal/testutil/testenv"
)

const (
	legacyWrapperEnv = "G74_LEGACY_WRAPPER_ENTRY"
	legacyRootEnv    = "G74_LEGACY_WRAPPER_ROOT"
	legacyChildDir   = "G74_LEGACY_CHILD_DIR"
	legacyTerminal   = "w12:p34"
	legacyFaultEnv   = "G74_LEGACY_FAULT"
	legacyChildProg  = "G74_LEGACY_CHILD_PROGRAM"
)

// TestLegacyGeminiWrapperEntry is the re-executed private-CLI seam: the same
// Supervise entry cmd/soho uses, with a real group already granted by the
// test that started this process. It does nothing in the normal test run.
func TestLegacyGeminiWrapperEntry(t *testing.T) {
	if os.Getenv(legacyWrapperEnv) == "" {
		return
	}
	exe, err := os.Executable()
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(clientExitCode)
	}
	childDir := os.Getenv(legacyChildDir)
	root := os.Getenv(legacyRootEnv)
	legacyInstallRefusalFault(root)
	child := exe
	if missing := os.Getenv(legacyChildProg); missing != "" {
		child = missing
	}
	mode, childCode := "signal", "143"
	if os.Getenv("G74_LEGACY_EXIT_NOW") != "" {
		mode, childCode = "exit", "0"
	}
	args := []string{
		"--root", root,
		"--adapter", LegacyGeminiAdapter,
		"--", child, "--worker-child", mode, childDir, childCode,
	}
	if os.Getenv("G74_LEGACY_INTERRUPT_CHILD") != "" {
		args = append(args[:5], "/bin/sleep", "4")
	}
	exitCode, err := Supervise(args)
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
	}
	os.Exit(exitCode)
}

func prepareLegacyTestRoot(t *testing.T, root string) {
	t.Helper()
	exe, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	if err := PrepareLegacyGeminiLauncher(root, "/bin/echo", exe); err != nil {
		t.Fatalf("preparing legacy launcher: %v", err)
	}
}

func startLegacyWrapper(t *testing.T, root, childDir string, extraEnv ...string) *exec.Cmd {
	t.Helper()
	exe, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	cmd := exec.Command(exe, "-test.run=^TestLegacyGeminiWrapperEntry$")
	cmd.Env = []string{
		"HOME=" + t.TempDir(),
		"TMPDIR=" + t.TempDir(),
		"PATH=" + testenv.HostPath(),
		legacyWrapperEnv + "=1",
		legacyRootEnv + "=" + root,
		legacyChildDir + "=" + childDir,
		"HC_TERMINAL_ID=" + legacyTerminal,
	}
	cmd.Env = append(cmd.Env, extraEnv...)
	// The wrapper must already be its own group leader; the production
	// shell grants this, and the test harness grants it here.
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	if err := cmd.Start(); err != nil {
		t.Fatalf("starting legacy wrapper: %v", err)
	}
	t.Cleanup(func() {
		// The wrapper leads its own process group; its children write in the
		// test's temporary directories and may outlive a wrapper the test
		// already killed. Kill the whole group and wait until it is gone, so
		// no member still writes there when the temporary directories are
		// removed.
		pid := cmd.Process.Pid
		_ = syscall.Kill(-pid, syscall.SIGKILL)
		if cmd.ProcessState == nil {
			_ = cmd.Wait()
		}
		deadline := time.Now().Add(5 * time.Second)
		for syscall.Kill(-pid, 0) == nil && time.Now().Before(deadline) {
			time.Sleep(10 * time.Millisecond)
		}
	})
	return cmd
}

func awaitLegacyReceipt(t *testing.T, root string) Receipt {
	t.Helper()
	deadline := time.Now().Add(4 * time.Second)
	for {
		ctx, cancel := context.WithTimeout(context.Background(), time.Second)
		receipt, err := ReadLegacyReceipt(ctx, root)
		cancel()
		if err == nil {
			return receipt
		}
		if time.Now().After(deadline) {
			t.Fatalf("receipt never appeared: %v", err)
		}
		time.Sleep(5 * time.Millisecond)
	}
}

func awaitLegacyCompletion(t *testing.T, root string) LegacyCompletion {
	t.Helper()
	deadline := time.Now().Add(18 * time.Second)
	for {
		ctx, cancel := context.WithTimeout(context.Background(), time.Second)
		completion, err := ReadLegacyCompletion(ctx, root)
		cancel()
		if err == nil {
			return completion
		}
		if time.Now().After(deadline) {
			t.Fatalf("completion never appeared: %v", err)
		}
		time.Sleep(10 * time.Millisecond)
	}
}

func TestLegacyGeminiAcceptedFlowPublishesCompletion(t *testing.T) {
	root := ownedRoot(t)
	childDir := t.TempDir()
	prepareLegacyTestRoot(t, root)
	wrapper := startLegacyWrapper(t, root, childDir)
	receipt := awaitLegacyReceipt(t, root)
	if receipt.Terminal != legacyTerminal || !ValidLegacyIdentity(receipt.Identity) {
		t.Fatalf("receipt %+v is not the exact legacy pane", receipt)
	}
	if receipt.SupervisorPID != wrapper.Process.Pid || receipt.ChildPID <= 0 || receipt.ChildPID == receipt.SupervisorPID {
		t.Fatalf("receipt PIDs do not bind this wrapper's own child: %+v", receipt.Identity)
	}
	ctx, cancel := context.WithTimeout(context.Background(), time.Second)
	accepted, err := SendLegacy(ctx, root, receipt.Identity)
	cancel()
	if err != nil || !accepted {
		t.Fatalf("accepted=%t err=%v", accepted, err)
	}
	_ = wrapper.Wait()
	if code := wrapper.ProcessState.ExitCode(); code != 143 {
		t.Fatalf("wrapper exit=%d, want the child's actual 143", code)
	}
	completion := awaitLegacyCompletion(t, root)
	if completion.Identity != receipt.Identity || completion.PGID != wrapper.Process.Pid || completion.ExitCode != 143 {
		t.Fatalf("completion %+v does not match the requested departure", completion)
	}
	// Startup and request artifacts are kept for the future public consumer.
	for _, leaf := range []string{SocketFile, ReceiptFile, claimName, LegacyCompletionFile} {
		if _, err := os.Lstat(filepath.Join(root, leaf)); err != nil {
			t.Fatalf("completion consumer lost %s: %v", leaf, err)
		}
	}
	// The completion proof pins the published leaf inode.
	completionLeaf, err := os.Lstat(filepath.Join(root, LegacyCompletionFile))
	if err != nil {
		t.Fatal(err)
	}
	completionProof, err := os.Lstat(filepath.Join(root, ".proof", "completion"))
	if err != nil || !os.SameFile(completionLeaf, completionProof) {
		t.Fatalf("completion proof does not pin the published leaf: %v", err)
	}
}

// TestLegacyGeminiAnchorsEveryStartupLeaf asserts that every producer-owned
// leaf is anchored in the private proof directory before the receipt can
// admit the launch, and that the anchor pins the original inode (a same-type
// replacement cannot answer for the original).
func TestLegacyGeminiAnchorsEveryStartupLeaf(t *testing.T) {
	root := ownedRoot(t)
	prepareLegacyTestRoot(t, root)
	wrapper := startLegacyWrapper(t, root, t.TempDir())
	receipt := awaitLegacyReceipt(t, root)
	if receipt.SupervisorPID != wrapper.Process.Pid {
		t.Fatal("receipt names a different supervisor")
	}
	// prepare created the launcher plan and the gemini alias proofs.
	for _, name := range []string{"launcher", "gemini"} {
		if _, err := os.Lstat(filepath.Join(root, ".proof", name)); err != nil {
			t.Fatalf("proof %s: %v", name, err)
		}
	}
	// The supervisor anchored the claim marker, the socket and the child
	// identity before the receipt was admitted to the launch.
	for _, pair := range []struct{ proof string }{
		{"claim-marker"}, {"socket"}, {"child-identity"}, {"receipt"},
	} {
		if _, err := os.Lstat(filepath.Join(root, ".proof", pair.proof)); err != nil {
			t.Fatalf("proof %s: %v", pair.proof, err)
		}
	}
	// The socket proof pins the inode actually serving the controller.
	proofInfo, err := os.Lstat(filepath.Join(root, ".proof", "socket"))
	if err != nil {
		t.Fatal(err)
	}
	socketInfo, err := os.Lstat(filepath.Join(root, SocketFile))
	if err != nil || !os.SameFile(proofInfo, socketInfo) {
		t.Fatalf("socket proof does not pin the serving socket: %v", err)
	}
	// The claim marker proof pins the exclusive marker inside the claim.
	markerInfo, err := os.Lstat(filepath.Join(root, claimName, "marker"))
	if err != nil {
		t.Fatal(err)
	}
	claimProof, err := os.Lstat(filepath.Join(root, ".proof", "claim-marker"))
	if err != nil || !os.SameFile(markerInfo, claimProof) {
		t.Fatalf("claim marker proof does not pin the exclusive marker: %v", err)
	}
	// The receipt proof pins the leaf the controller just read.
	receiptInfo, err := os.Lstat(filepath.Join(root, ReceiptFile))
	if err != nil {
		t.Fatal(err)
	}
	receiptProof, err := os.Lstat(filepath.Join(root, ".proof", "receipt"))
	if err != nil || !os.SameFile(receiptInfo, receiptProof) {
		t.Fatalf("receipt proof does not pin the receipt: %v", err)
	}
	// A successful publication retires the exclusive temp; the proof must
	// pin the public leaf, never the temp inode. The public receipt read
	// alone does not prove the producer has finished: the temp is removed
	// only after the public leaf is linked and checked. The cooperative
	// request is accepted only by the supervisor's serve loop, which starts
	// only after writeLegacyReceipt has returned, so acceptance is the
	// observable event that publication is complete.
	ctx, cancel := context.WithTimeout(context.Background(), time.Second)
	accepted, err := SendLegacy(ctx, root, receipt.Identity)
	cancel()
	if err != nil || !accepted {
		t.Fatalf("accepted=%t err=%v", accepted, err)
	}
	assertNoLegacyTempLeaf(t, root)
	// The child-identity proof pins the leaf the controller binds from.
	childInfo, err := os.Lstat(filepath.Join(root, LegacyChildIdentityFile))
	if err != nil {
		t.Fatal(err)
	}
	childProof, err := os.Lstat(filepath.Join(root, ".proof", "child-identity"))
	if err != nil || !os.SameFile(childInfo, childProof) {
		t.Fatalf("child-identity proof does not pin the leaf: %v", err)
	}
	// The launcher plan proof pins the leaf the launcher reads.
	launcherInfo, err := os.Lstat(filepath.Join(root, legacyGeminiLaunchFile))
	if err != nil {
		t.Fatal(err)
	}
	launcherProof, err := os.Lstat(filepath.Join(root, ".proof", "launcher"))
	if err != nil || !os.SameFile(launcherInfo, launcherProof) {
		t.Fatalf("launcher proof does not pin the plan: %v", err)
	}
	// The alias proof pins the symlink the launcher execs.
	aliasInfo, err := os.Lstat(filepath.Join(root, "gemini"))
	if err != nil || aliasInfo.Mode()&os.ModeSymlink == 0 {
		t.Fatal(err)
	}
	aliasProof, err := os.Lstat(filepath.Join(root, ".proof", "gemini"))
	if err != nil || !os.SameFile(aliasInfo, aliasProof) {
		t.Fatalf("alias proof does not pin the symlink: %v", err)
	}
	_ = wrapper.Process.Kill()
	_ = wrapper.Wait()
}

func TestLegacyGeminiInterruptKeepsSupervisorResponsibleForChild(t *testing.T) {
	root := ownedRoot(t)
	prepareLegacyTestRoot(t, root)
	wrapper := startLegacyWrapper(t, root, t.TempDir(), "G74_LEGACY_INTERRUPT_CHILD=1")
	receipt := awaitLegacyReceipt(t, root)
	if receipt.SupervisorPID != wrapper.Process.Pid {
		t.Fatal("receipt names a different supervisor")
	}
	group, err := syscall.Getpgid(receipt.ChildPID)
	if err != nil || group != wrapper.Process.Pid {
		t.Fatalf("child group=%d err=%v, want the test-owned foreground group", group, err)
	}
	child, err := os.FindProcess(receipt.ChildPID)
	if err != nil {
		t.Fatal(err)
	}
	// A terminal interrupt reaches both members. Signal the two exact
	// test-owned processes individually to keep the exercise scoped.
	if err := wrapper.Process.Signal(syscall.SIGINT); err != nil {
		t.Fatal(err)
	}
	if err := child.Signal(syscall.SIGINT); err != nil {
		t.Fatal(err)
	}
	_ = wrapper.Wait()
	if code := wrapper.ProcessState.ExitCode(); code != 130 {
		t.Fatalf("supervisor status=%s code=%d, want the child's actual 130", wrapper.ProcessState, code)
	}
	if _, err := os.Lstat(filepath.Join(root, LegacyCompletionFile)); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("a terminal interrupt published a cooperative completion: %v", err)
	}
}

func TestLegacyGeminiWrongIdentityRefusesBeforeSignal(t *testing.T) {
	root := ownedRoot(t)
	childDir := t.TempDir()
	prepareLegacyTestRoot(t, root)
	wrapper := startLegacyWrapper(t, root, childDir)
	receipt := awaitLegacyReceipt(t, root)
	stale := receipt.Identity
	stale.Nonce = strings.Repeat("0", 32)
	ctx, cancel := context.WithTimeout(context.Background(), time.Second)
	accepted, err := SendLegacy(ctx, root, stale)
	cancel()
	if accepted || !errors.Is(err, ErrInvalid) {
		t.Fatalf("stale request accepted=%t err=%v, want ErrInvalid before any signal", accepted, err)
	}
	if _, err := os.Lstat(filepath.Join(root, LegacyCompletionFile)); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("a refused request left a completion artifact: %v", err)
	}
	// The child is still live: a real snapshot must still list it.
	snapCtx, snapCancel := context.WithTimeout(context.Background(), 2*time.Second)
	rows, err := readLegacyGroupSnapshot(snapCtx)
	snapCancel()
	if err != nil {
		t.Fatalf("snapshot after refusal: %v", err)
	}
	live := false
	for _, row := range rows {
		if row.pid == receipt.ChildPID && row.pgid == wrapper.Process.Pid && legacyGroupStateOf(row.state) == legacyStateLive {
			live = true
		}
	}
	if !live {
		t.Fatal("the refused request signalled or removed the owned child")
	}
	// The exact request still works on the same channel.
	ctx, cancel = context.WithTimeout(context.Background(), time.Second)
	accepted, err = SendLegacy(ctx, root, receipt.Identity)
	cancel()
	if err != nil || !accepted {
		t.Fatalf("exact retry accepted=%t err=%v", accepted, err)
	}
	_ = wrapper.Wait()
	if wrapper.ProcessState.ExitCode() != 143 {
		t.Fatalf("wrapper exit=%d, want 143", wrapper.ProcessState.ExitCode())
	}
	_ = awaitLegacyCompletion(t, root)
}

func TestLegacyGeminiUnsignaledDepartureHasNoCompletion(t *testing.T) {
	root := ownedRoot(t)
	prepareLegacyTestRoot(t, root)
	childDir := t.TempDir()
	exe, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	wrapper := exec.Command(exe, "-test.run=^TestLegacyGeminiWrapperEntry$")
	wrapper.Env = []string{
		"HOME=" + t.TempDir(),
		"TMPDIR=" + t.TempDir(),
		"PATH=" + testenv.HostPath(),
		legacyWrapperEnv + "=1",
		legacyRootEnv + "=" + root,
		legacyChildDir + "=" + childDir,
		"HC_TERMINAL_ID=" + legacyTerminal,
		"G74_LEGACY_EXIT_NOW=1",
	}
	wrapper.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	if err := wrapper.Start(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if wrapper.ProcessState == nil {
			_ = wrapper.Process.Kill()
			_ = wrapper.Wait()
		}
	})
	_ = wrapper.Wait()
	if wrapper.ProcessState.ExitCode() != 0 {
		t.Fatalf("unsignaled child exit=%d, want 0", wrapper.ProcessState.ExitCode())
	}
	if _, err := os.Lstat(filepath.Join(root, LegacyCompletionFile)); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("plain child departure claimed completion: %v", err)
	}
}

func TestLegacyGeminiLiveMemberHoldsCompletionUntilDrain(t *testing.T) {
	root := ownedRoot(t)
	childDir := t.TempDir()
	prepareLegacyTestRoot(t, root)
	wrapper := startLegacyWrapper(t, root, childDir)
	receipt := awaitLegacyReceipt(t, root)

	// A joined same-group witness outlives the signalled child. The wrapper
	// must stay in its bounded drain and withhold completion until it leaves.
	witness := exec.Command("/bin/sleep", "2")
	witness.SysProcAttr = &syscall.SysProcAttr{Setpgid: true, Pgid: wrapper.Process.Pid}
	if err := witness.Start(); err != nil {
		t.Fatalf("starting owned witness: %v", err)
	}
	t.Cleanup(func() { _ = witness.Wait() })

	ctx, cancel := context.WithTimeout(context.Background(), time.Second)
	accepted, err := SendLegacy(ctx, root, receipt.Identity)
	cancel()
	if err != nil || !accepted {
		t.Fatalf("accepted=%t err=%v", accepted, err)
	}
	// While the witness is live, the wrapper has not returned and no
	// completion artifact exists.
	time.Sleep(200 * time.Millisecond)
	if wrapper.ProcessState != nil {
		t.Fatal("wrapper returned while a same-group member was still live")
	}
	if _, err := os.Lstat(filepath.Join(root, LegacyCompletionFile)); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("completion was published before the group drained: %v", err)
	}
	_ = wrapper.Wait()
	if wrapper.ProcessState.ExitCode() != 143 {
		t.Fatalf("wrapper exit=%d, want 143", wrapper.ProcessState.ExitCode())
	}
	completion := awaitLegacyCompletion(t, root)
	if completion.ExitCode != 143 || completion.PGID != wrapper.Process.Pid {
		t.Fatalf("completion %+v after drain", completion)
	}
}

func legacyCompletionFixture() LegacyCompletion {
	return LegacyCompletion{
		Version: Version,
		Identity: Identity{
			Terminal: legacyTerminal, Nonce: strings.Repeat("a", 32),
			SupervisorPID: 100, ChildPID: 101,
		},
		PGID: 100, ExitCode: 143,
	}
}

func withPublishHook(t *testing.T, hook func()) {
	t.Helper()
	legacyCompletionPublishHook = hook
	t.Cleanup(func() { legacyCompletionPublishHook = nil })
}

func withReadHook(t *testing.T, hook func()) {
	t.Helper()
	legacyArtifactReadHook = hook
	t.Cleanup(func() { legacyArtifactReadHook = nil })
}

func withPostReadHook(t *testing.T, hook func()) {
	t.Helper()
	legacyArtifactPostReadHook = hook
	t.Cleanup(func() { legacyArtifactPostReadHook = nil })
}

func TestWriteLegacyCompletionNeverReplacesContender(t *testing.T) {
	root := ownedRoot(t)
	// The producer creates the private proof directory before publication.
	if _, err := legacyEnsureProofDir(root); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(root, LegacyCompletionFile)
	var contenderInfo os.FileInfo
	// The leaf is absent when publication starts; the contender appears
	// only in the window after the initial Lstat and before the final link.
	withPublishHook(t, func() {
		_ = os.WriteFile(path, []byte("contender\n"), 0o600)
		contenderInfo, _ = os.Lstat(path)
	})
	if err := writeLegacyCompletion(root, legacyCompletionFixture()); !errors.Is(err, ErrUnavailable) {
		t.Fatalf("raced publication err=%v, want ErrUnavailable", err)
	}
	after, err := os.ReadFile(path)
	if err != nil || string(after) != "contender\n" {
		t.Fatalf("the contender was replaced: after=%q err=%v", after, err)
	}
	afterInfo, err := os.Lstat(path)
	if err != nil || !os.SameFile(contenderInfo, afterInfo) {
		t.Fatalf("the contender inode was replaced: err=%v", err)
	}
	if _, err := os.Lstat(filepath.Join(root, LegacyCompletionFile+".tmp")); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("exact temp inode was not cleaned: %v", err)
	}
	// The retained proof from the failed publication pins the original
	// temp inode; it must never qualify the contender leaf.
	proofInfo, err := os.Lstat(filepath.Join(root, ".proof", "completion"))
	if err != nil {
		t.Fatalf("the failed publication retained no proof: %v", err)
	}
	if os.SameFile(proofInfo, contenderInfo) {
		t.Fatal("the retained proof qualified the contender leaf")
	}
}

func TestReadLegacyCompletionRacedLeafIsRefused(t *testing.T) {
	root := ownedRoot(t)
	// The producer creates the private proof directory before publication.
	if _, err := legacyEnsureProofDir(root); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(root, LegacyCompletionFile)
	if err := writeLegacyCompletion(root, legacyCompletionFixture()); err != nil {
		t.Fatal(err)
	}
	other := legacyCompletionFixture()
	other.Nonce = strings.Repeat("b", 32)
	withReadHook(t, func() {
		_ = os.Remove(path)
		_ = os.WriteFile(path, encode(other), 0o600)
	})
	ctx, cancel := context.WithTimeout(context.Background(), time.Second)
	defer cancel()
	if _, err := ReadLegacyCompletion(ctx, root); !errors.Is(err, ErrUnavailable) {
		t.Fatalf("raced completion read err=%v, want ErrUnavailable", err)
	}
}

func TestReadLegacyReceiptRacedLeafIsRefused(t *testing.T) {
	root := ownedRoot(t)
	path := filepath.Join(root, ReceiptFile)
	first := Receipt{Version: Version, Identity: Identity{
		Terminal: testTerminal, Nonce: strings.Repeat("a", 32), SupervisorPID: 100, ChildPID: 101,
	}}
	if err := writeReceipt(root, first); err != nil {
		t.Fatal(err)
	}
	second := first
	second.Nonce = strings.Repeat("b", 32)
	withReadHook(t, func() {
		_ = os.Remove(path)
		_ = os.WriteFile(path, encode(second), 0o600)
	})
	ctx, cancel := context.WithTimeout(context.Background(), time.Second)
	defer cancel()
	if _, err := ReadLegacyReceipt(ctx, root); !errors.Is(err, ErrUnavailable) {
		t.Fatalf("raced receipt read err=%v, want ErrUnavailable", err)
	}
}

func TestLegacyArtifactsRefuseFIFOAndSymlinkLeaves(t *testing.T) {
	for _, tc := range []struct {
		name string
		leaf string
		read func(context.Context, string) error
	}{
		{"completion", LegacyCompletionFile, func(ctx context.Context, root string) error {
			_, err := ReadLegacyCompletion(ctx, root)
			return err
		}},
		{"receipt", ReceiptFile, func(ctx context.Context, root string) error {
			_, err := ReadLegacyReceipt(ctx, root)
			return err
		}},
	} {
		t.Run(tc.name+" fifo", func(t *testing.T) {
			root := ownedRoot(t)
			if err := syscall.Mkfifo(filepath.Join(root, tc.leaf), 0o600); err != nil {
				t.Fatal(err)
			}
			ctx, cancel := context.WithTimeout(context.Background(), 500*time.Millisecond)
			defer cancel()
			started := time.Now()
			err := tc.read(ctx, root)
			if !errors.Is(err, ErrUnavailable) {
				t.Fatalf("FIFO leaf err=%v, want ErrUnavailable", err)
			}
			if time.Since(started) > 400*time.Millisecond {
				t.Fatal("the FIFO leaf blocked the controller past its deadline")
			}
		})
		t.Run(tc.name+" symlink", func(t *testing.T) {
			root := ownedRoot(t)
			target := filepath.Join(root, "target")
			if err := os.WriteFile(target, []byte("x\n"), 0o600); err != nil {
				t.Fatal(err)
			}
			if err := os.Symlink(target, filepath.Join(root, tc.leaf)); err != nil {
				t.Fatal(err)
			}
			ctx, cancel := context.WithTimeout(context.Background(), time.Second)
			defer cancel()
			if err := tc.read(ctx, root); !errors.Is(err, ErrUnavailable) {
				t.Fatalf("symlink leaf err=%v, want ErrUnavailable", err)
			}
		})
	}
}

func TestReadLegacyCompletionReplacedDuringReadIsRefused(t *testing.T) {
	root := ownedRoot(t)
	// The producer creates the private proof directory before publication.
	if _, err := legacyEnsureProofDir(root); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(root, LegacyCompletionFile)
	if err := writeLegacyCompletion(root, legacyCompletionFixture()); err != nil {
		t.Fatal(err)
	}
	other := legacyCompletionFixture()
	other.Nonce = strings.Repeat("c", 32)
	withPostReadHook(t, func() {
		_ = os.Remove(path)
		_ = os.WriteFile(path, encode(other), 0o600)
	})
	ctx, cancel := context.WithTimeout(context.Background(), time.Second)
	defer cancel()
	if _, err := ReadLegacyCompletion(ctx, root); !errors.Is(err, ErrUnavailable) {
		t.Fatalf("leaf replaced during the read err=%v, want ErrUnavailable", err)
	}
}

// TestLegacyGeminiSocketProofCollisionRefusesStartup drives the real
// supervisor fixture with a pre-existing socket proof link, so the startup
// fails after the claim marker is created. The rollback must remove only the
// original claim/marker proof and leave the pre-existing socket proof alone.
func TestLegacyGeminiSocketProofCollisionRefusesStartup(t *testing.T) {
	root := ownedRoot(t)
	prepareLegacyTestRoot(t, root)
	// Pre-create the socket proof link (a parent-visible anchor the launcher
	// must refuse, never adopt).
	socketProof := filepath.Join(root, ".proof", "socket")
	if err := os.Link(filepath.Join(root, legacyGeminiLaunchFile), socketProof); err != nil {
		t.Fatal(err)
	}
	preExistingSocketProof, err := os.Lstat(socketProof)
	if err != nil {
		t.Fatal(err)
	}
	wrapper := startLegacyWrapper(t, root, t.TempDir())
	_ = wrapper.Wait()
	if code := wrapper.ProcessState.ExitCode(); code != clientExitCode {
		t.Fatalf("wrapper exit=%d, want %d (the expected startup refusal)", code, clientExitCode)
	}
	if _, err := os.Lstat(filepath.Join(root, claimName, legacyClaimMarkerName)); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("the original marker was left behind: %v", err)
	}
	if _, err := os.Lstat(filepath.Join(root, ".proof", "claim-marker")); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("the original claim-marker proof was left behind: %v", err)
	}
	if _, err := os.Lstat(filepath.Join(root, claimName)); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("the original claim directory was left behind: %v", err)
	}
	// The refusal happened inside the startup path: the socket was created
	// (startup never got past it), but the marker was rolled back.
	if _, err := os.Lstat(filepath.Join(root, SocketFile)); err != nil {
		t.Fatalf("startup did not reach the socket publication: %v", err)
	}
	// The pre-existing socket proof is left exactly as it was.
	after, err := os.Lstat(socketProof)
	if err != nil || !os.SameFile(preExistingSocketProof, after) {
		t.Fatalf("the pre-existing socket proof was touched: %v", err)
	}
}

// TestLegacyGeminiClaimRollbackPreservesSwappedMarker is a narrow direct
// control: the marker replaced with a distinct inode must survive the
// rollback helper, byte-for-byte, without relying on allocator reuse.
func TestLegacyGeminiClaimRollbackPreservesSwappedMarker(t *testing.T) {
	root := ownedRoot(t)
	if _, err := legacyEnsureProofDir(root); err != nil {
		t.Fatal(err)
	}
	claim, err := claimRoot(root)
	if err != nil {
		t.Fatal(err)
	}
	markerInfo, err := legacyClaimMarker(root)
	if err != nil {
		t.Fatal(err)
	}
	markerPath := filepath.Join(root, claimName, legacyClaimMarkerName)
	keptPath := filepath.Join(root, claimName, "original-marker")
	// Keep the original inode alive under a different name, then replace the
	// marker with a fresh file so the replacement cannot reuse the inode.
	if err := os.Rename(markerPath, keptPath); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(markerPath, []byte("swapped-marker\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	swappedInfo, err := os.Lstat(markerPath)
	if err != nil {
		t.Fatal(err)
	}
	if os.SameFile(swappedInfo, markerInfo) {
		t.Fatal("the replacement marker reused the original inode")
	}
	releaseLegacyClaim(root, claim, markerInfo)
	after, err := os.ReadFile(markerPath)
	if err != nil {
		t.Fatalf("the swapped marker was removed: %v", err)
	}
	if string(after) != "swapped-marker\n" {
		t.Fatalf("the rollback helper replaced the swapped marker: %q", after)
	}
	if _, err := os.Lstat(keptPath); err != nil {
		t.Fatalf("the original marker was removed: %v", err)
	}
}

// TestLegacyGeminiClaimLeafRestoresMarkerOnRmdirFailure drives the claim-leaf
// cleanup with a foreign entry winning the window between the marker unlink
// and the directory removal, and asserts that the original marker is restored
// from the retained proof instead of being dropped.
func TestLegacyGeminiClaimLeafRestoresMarkerOnRmdirFailure(t *testing.T) {
	root := ownedRoot(t)
	if _, err := legacyEnsureProofDir(root); err != nil {
		t.Fatal(err)
	}
	if err := os.Mkdir(filepath.Join(root, claimName), 0o700); err != nil {
		t.Fatal(err)
	}
	markerPath := filepath.Join(root, claimName, legacyClaimMarkerName)
	original := []byte("claim-marker\n")
	if err := os.WriteFile(markerPath, original, 0o600); err != nil {
		t.Fatal(err)
	}
	markerInfo, err := os.Lstat(markerPath)
	if err != nil {
		t.Fatal(err)
	}
	proofName := legacyProofLeafNames[claimName]
	if err := os.Link(markerPath, filepath.Join(root, ".proof", proofName)); err != nil {
		t.Fatal(err)
	}
	leafInfo, err := os.Lstat(filepath.Join(root, claimName))
	if err != nil {
		t.Fatal(err)
	}
	rootInfo, err := os.Lstat(root)
	if err != nil {
		t.Fatal(err)
	}
	dir, err := legacyProofRoot(root)
	if err != nil {
		t.Fatal(err)
	}
	defer dir.Close()
	foreign := filepath.Join(root, claimName, "foreign")
	defer func() { legacyClaimAfterMarkerHook = nil }()
	legacyClaimAfterMarkerHook = func() {
		// A foreign entry wins the window between the marker unlink and
		// the directory removal.
		_ = os.WriteFile(foreign, []byte("foreign\n"), 0o600)
	}
	if err := legacyClaimLeafDiscard(dir, leafInfo, rootInfo, root); !errors.Is(err, ErrUnavailable) {
		t.Fatalf("rmdir failure err=%v, want ErrUnavailable", err)
	}
	after, err := os.ReadFile(markerPath)
	if err != nil {
		t.Fatalf("the marker was not restored from the retained proof: %v", err)
	}
	if string(after) != string(original) {
		t.Fatalf("restored marker bytes = %q, want %q", after, original)
	}
	afterInfo, err := os.Lstat(markerPath)
	if err != nil || !os.SameFile(markerInfo, afterInfo) {
		t.Fatalf("restored marker is not the original inode: %v", err)
	}
	if _, err := os.Lstat(foreign); err != nil {
		t.Fatalf("the foreign entry was removed: %v", err)
	}
	if _, err := os.Lstat(filepath.Join(root, ".proof", proofName)); err != nil {
		t.Fatalf("the retained proof was dropped: %v", err)
	}
}

// TestLegacyGeminiClaimLeafPreservesReplacedDirectory drives the claim-leaf
// cleanup with the claim directory replaced mid-cleanup, and asserts the
// replacement is never removed and no marker is restored into it.
func TestLegacyGeminiClaimLeafPreservesReplacedDirectory(t *testing.T) {
	root := ownedRoot(t)
	if _, err := legacyEnsureProofDir(root); err != nil {
		t.Fatal(err)
	}
	claimPath := filepath.Join(root, claimName)
	if err := os.Mkdir(claimPath, 0o700); err != nil {
		t.Fatal(err)
	}
	markerPath := filepath.Join(claimPath, legacyClaimMarkerName)
	if err := os.WriteFile(markerPath, []byte("claim-marker\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	proofName := legacyProofLeafNames[claimName]
	if err := os.Link(markerPath, filepath.Join(root, ".proof", proofName)); err != nil {
		t.Fatal(err)
	}
	leafInfo, err := os.Lstat(claimPath)
	if err != nil {
		t.Fatal(err)
	}
	rootInfo, err := os.Lstat(root)
	if err != nil {
		t.Fatal(err)
	}
	dir, err := legacyProofRoot(root)
	if err != nil {
		t.Fatal(err)
	}
	defer dir.Close()
	aside := filepath.Join(root, "replaced-claim")
	defer func() { legacyClaimAfterMarkerHook = nil }()
	legacyClaimAfterMarkerHook = func() {
		// Replace the claim directory with a different inode mid-cleanup.
		_ = os.Rename(claimPath, aside)
		_ = os.Mkdir(claimPath, 0o700)
	}
	if err := legacyClaimLeafDiscard(dir, leafInfo, rootInfo, root); !errors.Is(err, ErrUnavailable) {
		t.Fatalf("replaced directory err=%v, want ErrUnavailable", err)
	}
	if _, err := os.Lstat(claimPath); err != nil {
		t.Fatalf("the replacement directory was removed: %v", err)
	}
	if _, err := os.Lstat(markerPath); !os.IsNotExist(err) {
		t.Fatalf("a marker was restored into the replacement directory: %v", err)
	}
	if _, err := os.Lstat(filepath.Join(root, ".proof", proofName)); err != nil {
		t.Fatalf("the retained proof was dropped: %v", err)
	}
}
