//go:build (darwin && !ios) || (linux && !android)

package workerexit

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"os"
	"os/signal"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"
)

const testTerminal = "t1275"

// TestMain gives each synthetic child its own mode before the test binary runs
// its tests. The supervisor is exercised in-process by the tests; the child is
// a real subprocess started and owned by that supervisor.
func TestMain(m *testing.M) {
	// The child role and its fixture controls are explicit argv, supplied by
	// startSupervisor after the command separator. No inherited environment
	// is consulted to decide whether this process is the owned child.
	args := os.Args[1:]
	runLegacyGeminiProbeFixture(args)
	if len(args) >= 4 && args[0] == "--worker-child" {
		runTestChild(args[1], args[2], args[3], args[4:])
		return
	}
	os.Exit(m.Run())
}

func runTestChild(mode, dir, exitArg string, childArgs []string) {
	_ = os.WriteFile(filepath.Join(dir, "argv.txt"), []byte(strings.Join(childArgs, "\n")+"\n"), 0o600)
	ready := filepath.Join(dir, "ready")
	switch mode {
	case "exit":
		_ = os.WriteFile(ready, nil, 0o600)
		deadline := time.Now().Add(10 * time.Second)
		for time.Now().Before(deadline) {
			if _, err := os.Stat(filepath.Join(dir, "release")); err == nil {
				break
			}
			time.Sleep(5 * time.Millisecond)
		}
		code, _ := strconv.Atoi(exitArg)
		os.Exit(code)
	case "signal":
		received := make(chan os.Signal, 8)
		signal.Notify(received, syscall.SIGTERM)
		_ = os.WriteFile(ready, nil, 0o600)
		select {
		case <-received:
		case <-time.After(10 * time.Second):
			os.Exit(124)
		}
		countPath := filepath.Join(dir, "signals.txt")
		_ = os.WriteFile(countPath, []byte("1\n"), 0o600)
		select {
		case <-received:
			_ = os.WriteFile(countPath, []byte("2\n"), 0o600)
		case <-time.After(200 * time.Millisecond):
		}
		os.Exit(143)
	default:
		os.Exit(125)
	}
}

type superviseResult struct {
	code int
	err  error
}

func ownedRoot(t *testing.T) string {
	t.Helper()
	// A short /tmp root keeps the Unix socket name within sun_path limits;
	// every path below is owned by this test and removed by its cleanup.
	root, err := os.MkdirTemp("/tmp", "wx-")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(root) })
	if err := os.Chmod(root, 0o700); err != nil {
		t.Fatal(err)
	}
	info, err := os.Lstat(root)
	if err != nil || !info.IsDir() || info.Mode().Perm() != 0o700 {
		t.Fatalf("temp root %q mode %v err=%v", root, info, err)
	}
	return root
}

func startSupervisor(t *testing.T, root, mode string, exitCode int) <-chan superviseResult {
	t.Helper()
	exe, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	t.Setenv("HC_TERMINAL_ID", testTerminal)
	done := make(chan superviseResult, 1)
	go func() {
		code, err := Supervise([]string{"--root", root, "--", exe,
			"--worker-child", mode, root, strconv.Itoa(exitCode),
			"child-arg-one", "child-arg two"})
		done <- superviseResult{code: code, err: err}
	}()
	return done
}

func waitFile(t *testing.T, path string) {
	t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		if _, err := os.Stat(path); err == nil {
			return
		}
		time.Sleep(5 * time.Millisecond)
	}
	t.Fatalf("timed out waiting for %s", path)
}

func waitReceipt(t *testing.T, root string) Receipt {
	t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		receipt, err := ReadReceipt(context.Background(), root)
		if err == nil {
			return receipt
		}
		time.Sleep(5 * time.Millisecond)
	}
	t.Fatal("timed out waiting for the launch receipt")
	return Receipt{}
}

func result(t *testing.T, done <-chan superviseResult) superviseResult {
	t.Helper()
	select {
	case got := <-done:
		return got
	case <-time.After(10 * time.Second):
		t.Fatal("supervisor did not exit")
		return superviseResult{}
	}
}

func rawRequest(t *testing.T, root string, payload string) string {
	t.Helper()
	conn, err := net.Dial("unix", filepath.Join(root, SocketFile))
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = conn.Close() }()
	if err := conn.SetDeadline(time.Now().Add(2 * time.Second)); err != nil {
		t.Fatal(err)
	}
	if _, err := io.WriteString(conn, payload); err != nil {
		t.Fatal(err)
	}
	body, err := io.ReadAll(io.LimitReader(conn, 4096))
	if err != nil {
		t.Fatal(err)
	}
	return string(body)
}

func TestSuperviseArgsConsumesOpenCodeAdapterPair(t *testing.T) {
	launch, adapter, err := SuperviseArgs([]string{"--root", "/tmp/x", "--adapter", OpenCodeAdapter, "--", "/bin/opencode", "--auto"})
	if err != nil || adapter != OpenCodeAdapter ||
		launch.Root != "/tmp/x" || launch.Program != "/bin/opencode" ||
		len(launch.Args) != 1 || launch.Args[0] != "--auto" {
		t.Fatalf("launch=%+v adapter=%q err=%v", launch, adapter, err)
	}
}

func TestParseArgsAndValidation(t *testing.T) {
	if _, err := ParseArgs([]string{"--root", "relative", "--", "/bin/true"}); !errors.Is(err, ErrMalformed) {
		t.Fatalf("relative root err=%v", err)
	}
	if _, err := ParseArgs([]string{"--root", "/tmp/x", "--", "relative"}); !errors.Is(err, ErrMalformed) {
		t.Fatalf("relative program err=%v", err)
	}
	launch, err := ParseArgs([]string{"--root", "/tmp/x", "--", "/bin/echo", "a b", "--flag"})
	if err != nil || launch.Program != "/bin/echo" || strings.Join(launch.Args, "|") != "a b|--flag" {
		t.Fatalf("launch=%+v err=%v", launch, err)
	}
	if !ValidTerminal("t1275-2") || ValidTerminal("w0:p0") || ValidTerminal("") {
		t.Fatal("terminal validation drifted")
	}
	if !ValidNonce("0123456789abcdef0123456789abcdef") || ValidNonce("0123456789ABCDEF0123456789abcdef") {
		t.Fatal("nonce validation drifted")
	}
}

func TestSuperviseNaturalExitAndArgv(t *testing.T) {
	root := ownedRoot(t)
	done := startSupervisor(t, root, "exit", 7)
	waitFile(t, filepath.Join(root, "ready"))
	receipt := waitReceipt(t, root)
	if !ValidIdentity(receipt.Identity) || receipt.Version != Version ||
		receipt.Terminal != testTerminal || receipt.SupervisorPID <= 0 || receipt.ChildPID <= 0 {
		t.Fatalf("receipt %+v", receipt)
	}
	argv, err := os.ReadFile(filepath.Join(root, "argv.txt"))
	if err != nil || string(argv) != "child-arg-one\nchild-arg two\n" {
		t.Fatalf("child argv %q err=%v", argv, err)
	}
	if err := os.WriteFile(filepath.Join(root, "release"), nil, 0o600); err != nil {
		t.Fatal(err)
	}
	got := result(t, done)
	if got.err != nil || got.code != 7 {
		t.Fatalf("result %+v want exit 7", got)
	}
	if _, err := os.Lstat(filepath.Join(root, SocketFile)); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("socket was not cleaned up: %v", err)
	}
	if _, err := ReadReceipt(context.Background(), root); !errors.Is(err, ErrUnavailable) {
		t.Fatalf("receipt was not cleaned up: %v", err)
	}
}

func TestSuperviseExactSignalOnce(t *testing.T) {
	root := ownedRoot(t)
	done := startSupervisor(t, root, "signal", 0)
	waitFile(t, filepath.Join(root, "ready"))
	receipt := waitReceipt(t, root)

	accepted, err := Send(context.Background(), root, receipt.Identity)
	if err != nil || !accepted {
		t.Fatalf("exact request accepted=%v err=%v", accepted, err)
	}
	accepted, err = Send(context.Background(), root, receipt.Identity)
	if err != nil || !accepted {
		t.Fatalf("duplicate request accepted=%v err=%v", accepted, err)
	}
	got := result(t, done)
	if got.err != nil || got.code != 143 {
		t.Fatalf("result %+v want 143 after SIGTERM", got)
	}
	count, err := os.ReadFile(filepath.Join(root, "signals.txt"))
	if err != nil || strings.TrimSpace(string(count)) != "1" {
		t.Fatalf("signal count %q err=%v want exactly one", count, err)
	}
}

func TestSuperviseRefusesWrongIdentityWithoutSignaling(t *testing.T) {
	root := ownedRoot(t)
	done := startSupervisor(t, root, "signal", 0)
	waitFile(t, filepath.Join(root, "ready"))
	receipt := waitReceipt(t, root)
	otherNonce := "ffffffffffffffffffffffffffffffff"
	if otherNonce == receipt.Nonce {
		otherNonce = "00000000000000000000000000000000"
	}
	cases := []struct {
		name string
		id   Identity
	}{
		{"stale nonce", Identity{receipt.Terminal, otherNonce, receipt.SupervisorPID, receipt.ChildPID}},
		{"wrong terminal", Identity{"t9", receipt.Nonce, receipt.SupervisorPID, receipt.ChildPID}},
		{"wrong supervisor", Identity{receipt.Terminal, receipt.Nonce, 1, receipt.ChildPID}},
		{"wrong child", Identity{receipt.Terminal, receipt.Nonce, receipt.SupervisorPID, 1}},
		{"zero child", Identity{receipt.Terminal, receipt.Nonce, receipt.SupervisorPID, 0}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			accepted, err := Send(context.Background(), root, tc.id)
			if accepted || !errors.Is(err, ErrInvalid) {
				t.Fatalf("accepted=%v err=%v want ErrInvalid", accepted, err)
			}
		})
	}
	if _, err := os.Lstat(filepath.Join(root, "signals.txt")); !errors.Is(err, os.ErrNotExist) {
		t.Fatal("a refused request signaled the child")
	}

	t.Run("malformed wire", func(t *testing.T) {
		answer := rawRequest(t, root, "{\"version\":1,\"terminal\":\n")
		if !strings.Contains(answer, ErrInvalid.Error()) {
			t.Fatalf("answer %q", answer)
		}
	})
	t.Run("wrong version", func(t *testing.T) {
		body := fmt.Sprintf(`{"version":2,"terminal":%q,"nonce":%q,"supervisor_pid":%d,"child_pid":%d}`+"\n",
			receipt.Terminal, receipt.Nonce, receipt.SupervisorPID, receipt.ChildPID)
		if answer := rawRequest(t, root, body); !strings.Contains(answer, ErrInvalid.Error()) {
			t.Fatalf("answer %q", answer)
		}
	})

	accepted, err := Send(context.Background(), root, receipt.Identity)
	if err != nil || !accepted {
		t.Fatalf("exact request after refusals accepted=%v err=%v", accepted, err)
	}
	got := result(t, done)
	if got.err != nil || got.code != 143 {
		t.Fatalf("result %+v", got)
	}
	count, err := os.ReadFile(filepath.Join(root, "signals.txt"))
	if err != nil || strings.TrimSpace(string(count)) != "1" {
		t.Fatalf("signal count %q err=%v", count, err)
	}
}

func TestRootAndChannelModes(t *testing.T) {
	t.Setenv("HC_TERMINAL_ID", testTerminal)
	root := ownedRoot(t)
	if err := os.Chmod(root, 0o777); err != nil {
		t.Fatal(err)
	}
	if _, err := checkRoot(root); !errors.Is(err, ErrRoot) {
		t.Fatalf("loose root err=%v", err)
	}
	if _, err := ReadReceipt(context.Background(), root); !errors.Is(err, ErrRoot) {
		t.Fatalf("loose root receipt err=%v", err)
	}
	if _, err := Supervise([]string{"--root", root, "--", "/bin/true"}); !errors.Is(err, ErrRoot) {
		t.Fatalf("loose root supervise err=%v", err)
	}
	if err := os.Chmod(root, 0o700); err != nil {
		t.Fatal(err)
	}
	link := filepath.Join(filepath.Dir(root), "workerexit-link")
	_ = os.Remove(link)
	if err := os.Symlink(root, link); err != nil {
		t.Fatal(err)
	}
	defer func() { _ = os.Remove(link) }()
	if _, err := checkRoot(link); !errors.Is(err, ErrRoot) {
		t.Fatalf("symlink root err=%v", err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if _, err := Send(ctx, root, Identity{"t1", "0123456789abcdef0123456789abcdef", 1, 2}); !errors.Is(err, context.Canceled) {
		t.Fatalf("canceled request err=%v", err)
	}
}

// TestMalformedFrameThenExactOnce reproduces the first review finding: a
// valid identity followed by malformed JSON in one newline frame must be
// refused without signaling, and the surviving launch must still accept one
// exact frame. Trailing whitespace is a separate positive case.
func TestMalformedFrameThenExactOnce(t *testing.T) {
	root := ownedRoot(t)
	done := startSupervisor(t, root, "signal", 0)
	waitFile(t, filepath.Join(root, "ready"))
	receipt := waitReceipt(t, root)

	malformed := strings.TrimSpace(string(encode(receipt))) + " {invalid-suffix\n"
	var refused Response
	if answer := rawRequest(t, root, malformed); json.Unmarshal([]byte(answer), &refused) != nil {
		t.Fatalf("malformed answer %q", answer)
	}
	if refused.Accepted || refused.Reason != ErrInvalid.Error() {
		t.Fatalf("malformed frame answer %+v", refused)
	}
	if _, err := os.Lstat(filepath.Join(root, "signals.txt")); !errors.Is(err, os.ErrNotExist) {
		t.Fatal("a malformed frame signaled the child")
	}

	accepted, err := Send(context.Background(), root, receipt.Identity)
	if err != nil || !accepted {
		t.Fatalf("exact frame accepted=%v err=%v", accepted, err)
	}
	whitespace := strings.TrimSpace(string(encode(receipt))) + "  \n"
	var positive Response
	if answer := rawRequest(t, root, whitespace); json.Unmarshal([]byte(answer), &positive) != nil {
		t.Fatalf("whitespace answer %q", answer)
	}
	if !positive.Accepted {
		t.Fatalf("trailing whitespace was refused: %+v", positive)
	}
	got := result(t, done)
	if got.err != nil || got.code != 143 {
		t.Fatalf("result %+v want 143", got)
	}
	count, err := os.ReadFile(filepath.Join(root, "signals.txt"))
	if err != nil || strings.TrimSpace(string(count)) != "1" {
		t.Fatalf("signal count %q err=%v want exactly one", count, err)
	}
}

// TestDuplicateRootIsRefused reproduces the second finding: a second launch
// cannot unlink the live socket, replace the receipt, start its child, or
// leave the first controller without a path. The surviving launch still
// accepts the exact signal request.
func TestDuplicateRootIsRefused(t *testing.T) {
	root := ownedRoot(t)
	done := startSupervisor(t, root, "signal", 0)
	waitFile(t, filepath.Join(root, "ready"))
	receipt := waitReceipt(t, root)
	sentinel := filepath.Join(root, "duplicate-ran")

	code, err := Supervise([]string{"--root", root, "--", "/bin/sh", "-c", `printf launched > "$1"`, "duplicate", sentinel})
	if code == 0 || err == nil {
		t.Fatalf("duplicate launch code=%d err=%v; it took over the root", code, err)
	}
	if _, statErr := os.Stat(sentinel); !errors.Is(statErr, os.ErrNotExist) {
		t.Fatal("the duplicate launch started its child")
	}
	observed, err := ReadReceipt(context.Background(), root)
	if err != nil || observed != receipt {
		t.Fatalf("original binding changed: %+v err=%v", observed, err)
	}
	accepted, err := Send(context.Background(), root, receipt.Identity)
	if err != nil || !accepted {
		t.Fatalf("surviving launch refused the exact request: %v %v", accepted, err)
	}
	got := result(t, done)
	if got.err != nil || got.code != 143 {
		t.Fatalf("surviving launch result %+v", got)
	}
	count, err := os.ReadFile(filepath.Join(root, "signals.txt"))
	if err != nil || strings.TrimSpace(string(count)) != "1" {
		t.Fatalf("signal count %q err=%v", count, err)
	}
	if _, err := os.Lstat(filepath.Join(root, SocketFile)); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("socket was not cleaned up: %v", err)
	}
	if _, err := os.Lstat(filepath.Join(root, claimName)); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("claim was not released: %v", err)
	}
}

// TestConcurrentFirstClaim checks that exactly one of several simultaneous
// supervisors can claim a freshly allocated root, and that losers never touch
// the winner's socket, receipt or claim.
func TestConcurrentFirstClaim(t *testing.T) {
	root := ownedRoot(t)
	const contenders = 8
	winners := make(chan *rootClaim, contenders)
	losers := make(chan error, contenders)
	for i := 0; i < contenders; i++ {
		go func() {
			claim, err := claimRoot(root)
			if err != nil {
				losers <- err
				return
			}
			winners <- claim
		}()
	}
	won := 0
	for i := 0; i < contenders; i++ {
		select {
		case claim := <-winners:
			won++
			if _, err := os.Lstat(claim.path); err != nil {
				t.Fatalf("winner lost its claim: %v", err)
			}
			defer claim.release()
		case err := <-losers:
			if !errors.Is(err, ErrUnavailable) {
				t.Fatalf("loser error %v want ErrUnavailable", err)
			}
		case <-time.After(5 * time.Second):
			t.Fatal("concurrent claim did not settle")
		}
	}
	if won != 1 {
		t.Fatalf("%d winners, want exactly one", won)
	}
	if _, err := os.Lstat(filepath.Join(root, SocketFile)); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("a loser created a socket: %v", err)
	}
	if _, err := os.Lstat(filepath.Join(root, ReceiptFile)); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("a loser created a receipt: %v", err)
	}
}

// TestCleanupKeepsForeignSocket proves final cleanup can only unlink the
// socket inode this launch bound: a replacement at the same path survives.
func TestCleanupKeepsForeignSocket(t *testing.T) {
	root := ownedRoot(t)
	done := startSupervisor(t, root, "exit", 0)
	waitFile(t, filepath.Join(root, "ready"))
	waitReceipt(t, root)
	path := filepath.Join(root, SocketFile)
	original, err := os.Lstat(path)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.Remove(path); err != nil {
		t.Fatal(err)
	}
	listener, err := net.ListenUnix("unix", &net.UnixAddr{Name: path, Net: "unix"})
	if err != nil {
		t.Fatal(err)
	}
	listener.SetUnlinkOnClose(false)
	_ = listener.Close()
	t.Cleanup(func() { _ = os.Remove(path) })
	replacement, err := os.Lstat(path)
	if err != nil || os.SameFile(original, replacement) {
		t.Fatalf("replacement socket = %v err=%v", replacement, err)
	}
	if err := os.WriteFile(filepath.Join(root, "release"), nil, 0o600); err != nil {
		t.Fatal(err)
	}
	got := result(t, done)
	if got.err != nil || got.code != 0 {
		t.Fatalf("result %+v", got)
	}
	after, err := os.Lstat(path)
	if err != nil || !os.SameFile(replacement, after) {
		t.Fatalf("foreign socket was unlinked: info=%v err=%v", after, err)
	}
	if _, err := os.Lstat(filepath.Join(root, claimName)); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("claim was not released: %v", err)
	}
}

func TestLegacyTerminalAndCompletionValidation(t *testing.T) {
	for _, tc := range []struct {
		value string
		want  bool
	}{
		{"w12:p34", true}, {"w1:p2", true}, {"w12345678:p87654321", true},
		{"t12", false}, {"w12:t34", false}, {"w0:p1", false},
		{"w1:p2:p3", false}, {"w-1:p2", false}, {"w1:", false},
		{"w123456789:p1", false}, {"w1:p123456789", false},
	} {
		if got := ValidLegacyTerminal(tc.value); got != tc.want {
			t.Errorf("ValidLegacyTerminal(%q)=%t, want %t", tc.value, got, tc.want)
		}
	}
	id := Identity{Terminal: "w12:p34", Nonce: strings.Repeat("a", 32), SupervisorPID: 100, ChildPID: 101}
	good := LegacyCompletion{Version: Version, Identity: id, PGID: 100, ExitCode: 143}
	if !ValidLegacyCompletion(good) {
		t.Fatal("valid legacy completion refused")
	}
	for i, bad := range []LegacyCompletion{
		{},
		{Version: Version + 1, Identity: id, PGID: 100, ExitCode: 143},
		{Version: Version, Identity: id, PGID: 99, ExitCode: 143},
		{Version: Version, Identity: id, PGID: 100, ExitCode: -1},
		{Version: Version, Identity: Identity{Terminal: "t1", Nonce: id.Nonce, SupervisorPID: 100, ChildPID: 101}, PGID: 100, ExitCode: 0},
		{Version: Version, Identity: Identity{Terminal: "w1:p2", Nonce: id.Nonce, SupervisorPID: 100, ChildPID: 100}, PGID: 100, ExitCode: 0},
	} {
		if ValidLegacyCompletion(bad) {
			t.Fatalf("case %d: invalid legacy completion accepted", i)
		}
	}
}
