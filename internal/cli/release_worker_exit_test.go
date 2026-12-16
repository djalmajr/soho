package cli

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"

	"github.com/djalmajr/soho/internal/core"
	"github.com/djalmajr/soho/internal/platform"
	"github.com/djalmajr/soho/internal/testutil/fakecli"
	"github.com/djalmajr/soho/internal/transport"
	"github.com/djalmajr/soho/internal/workerexit"
)

const workerExitSupervisorPID = 54449

const workerExitCreatedMS = int64(1795828533311)

func workerExitDigest() string {
	sum := sha256.Sum256([]byte(""))
	return hex.EncodeToString(sum[:])
}

func workerExitIdentity(pid int64) transport.CoreRecordID {
	return transport.CoreRecordID{
		Address: "t7", Name: "worker", Parent: "t1", Workspace: "sX",
		ArgvDigest: workerExitDigest(), PID: pid, CreatedMS: workerExitCreatedMS,
	}
}

func workerExitLiveRecord(app string) string {
	return fmt.Sprintf(`{"address":"t7","name":"worker","state":"live","reported":true,"parent":"t1","created_ms":1795828533311,"labels":{"soho.session":"sX"},"status":{"state":"idle","app":%q},"pid":%d}`, app, workerExitSupervisorPID)
}

func workerExitFinishedRecord(code, pid int) string {
	return fmt.Sprintf(`{"address":"t7","name":"worker","state":"finished","reason":"exited","exit_code":%d,"signal":null,"parent":"t1","created_ms":1795828533311,"labels":{"soho.session":"sX"},"status":{"state":"done"},"pid":%d}`, code, pid)
}

func workerExitRules(app string, code int) []fakecli.Rule {
	finished := workerExitFinishedRecord(code, workerExitSupervisorPID)
	return []fakecli.Rule{
		{Argv: []string{"get", "worker", "--json"}, ArgvPrefix: true, Stdout: workerExitLiveRecord(app)},
		{Argv: []string{"get", "t7", "--json"}, ArgvPrefix: true, Call: 1, Stdout: workerExitLiveRecord(app)},
		{Argv: []string{"get", "t7", "--json"}, ArgvPrefix: true, Call: 2, Stdout: finished},
		{Argv: []string{"get", "t7", "--json"}, ArgvPrefix: true, Stdout: finished},
		{Argv: []string{"kill", "t7", "--json"}, ArgvPrefix: true, Stdout: `{"killed":"t7"}`},
		{Argv: []string{"rm", "t7", "--json"}, ArgvPrefix: true, Stdout: `{"removed":"t7"}`},
	}
}

// removeFixtureWxRoot registers the cleanup that removes a /tmp/wx-* root a
// test prepared. It only ever removes a path that still starts with the
// fixture prefix and is a real, non-symlink directory at cleanup time; a root
// release already removed is not an error, and anything else is left alone.
func removeFixtureWxRoot(t *testing.T, root string) {
	t.Helper()
	t.Cleanup(func() {
		if err := removeWxRootIfFixture(root); err != nil {
			t.Errorf("fixture root %s: %v", root, err)
		}
	})
}

// removeWxRootIfFixture removes root only when it is under the /tmp/wx-
// fixture prefix and is a real, non-symlink directory. Every other path, an
// already-removed root and a symlink are refused or ignored, never removed.
func removeWxRootIfFixture(root string) error {
	if !strings.HasPrefix(root, "/tmp/wx-") {
		return nil
	}
	info, err := os.Lstat(root)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return nil
		}
		return err
	}
	if !info.IsDir() || info.Mode()&os.ModeSymlink != 0 {
		return fmt.Errorf("refusing to remove non-directory or symlink at %s", root)
	}
	return os.RemoveAll(root)
}

// soh578DeadPID returns a PID proved not running: it spawns a short-lived
// child (the test binary running no test), waits for it to exit, and returns
// its PID, retrying while the PID collides with the fixture supervisor PID
// or with PID 1 (launchd/init, always running).
func soh578DeadPID(t *testing.T) int {
	t.Helper()
	exe, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	for attempt := 0; attempt < 100; attempt++ {
		cmd := exec.Command(exe, "-test.run=^$", "-test.timeout=60s")
		if err := cmd.Run(); err != nil {
			t.Fatalf("dead-pid child: %v", err)
		}
		if pid := cmd.Process.Pid; pid > 1 && pid != workerExitSupervisorPID {
			return pid
		}
	}
	t.Fatal("no dead PID distinct from the fixture supervisor PID")
	return 0
}

// TestRemoveWxRootIfFixtureGuard pins the removal invariant of
// removeWxRootIfFixture: it removes exactly the /tmp/wx-* fixture directory
// it owns and refuses every other path, including a symlink that carries the
// fixture prefix. The literal /tmp/wx-* cases run only on the platforms whose
// worker-exit layout is that POSIX root (darwin and linux) — the control
// against an unrelated directory runs on every host.
func TestRemoveWxRootIfFixtureGuard(t *testing.T) {
	uniq := fmt.Sprintf("guard-%d-%d", os.Getpid(), time.Now().UnixNano())

	// Control: a directory outside the fixture prefix is never removed.
	other := filepath.Join(t.TempDir(), "wx-"+uniq)
	if err := os.MkdirAll(other, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := removeWxRootIfFixture(other); err != nil {
		t.Fatalf("non-fixture path returned an error: %v", err)
	}
	if _, err := os.Stat(other); err != nil {
		t.Fatalf("removed a path outside the fixture prefix: %v", err)
	}

	// The fixture layout is the POSIX /tmp/wx-* root the worker-exit collector
	// owns; on any other host the literal prefix cases do not exist, and this
	// test must not create a machine-wide /tmp to imitate them.
	if runtime.GOOS != "darwin" && runtime.GOOS != "linux" {
		return
	}

	// Negative: a symlink carrying the fixture prefix is refused and its
	// target survives.
	target := t.TempDir()
	link := filepath.Join("/tmp", "wx-"+uniq+"-link")
	if err := os.Symlink(target, link); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.Remove(link) })
	if err := removeWxRootIfFixture(link); err == nil {
		t.Fatal("a fixture-prefixed symlink was accepted for removal")
	}
	if _, err := os.Lstat(link); err != nil {
		t.Fatalf("the refused symlink was removed: %v", err)
	}
	if _, err := os.Stat(target); err != nil {
		t.Fatalf("the symlink target was touched: %v", err)
	}

	// A file (not a directory) under the fixture prefix is refused too.
	file := filepath.Join("/tmp", "wx-"+uniq+"-file")
	if err := os.WriteFile(file, []byte("x"), 0o600); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.Remove(file) })
	if err := removeWxRootIfFixture(file); err == nil {
		t.Fatal("a fixture-prefixed file was accepted for removal")
	}

	// Positive: the owned fixture directory is removed with its contents.
	root := filepath.Join("/tmp", "wx-"+uniq+"-root")
	if err := os.MkdirAll(filepath.Join(root, ".proof"), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(root, "bound-v1.json"), []byte("{}"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := removeWxRootIfFixture(root); err != nil {
		t.Fatalf("owned fixture root returned an error: %v", err)
	}
	if _, err := os.Lstat(root); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("owned fixture root survived: %v", err)
	}

	// An already-removed root is not an error.
	if err := removeWxRootIfFixture(filepath.Join("/tmp", "wx-"+uniq+"-gone")); err != nil {
		t.Fatalf("a missing fixture root returned an error: %v", err)
	}
}

type fakeWorkerExitChannel struct {
	session  *workerexit.Session
	listener *net.UnixListener
	stop     chan struct{}
}

// addManagedWorkerExit prepares the same private index and receipt the spawn
// path writes, and answers exactly one bounded request over a real local
// socket. Only subprocesses this test owns are started.
func addManagedWorkerExit(t *testing.T, f *releaseHcFixture, kind string, supervisorPID int) *fakeWorkerExitChannel {
	t.Helper()
	t.Setenv("SOHO_WORKEREXIT_TEST_PREFIX", "wx-test-")
	session, err := workerexit.Prepare(f.sd, kind, "sX")
	if err != nil {
		t.Fatal(err)
	}
	removeFixtureWxRoot(t, session.Root)
	receipt := workerexit.Receipt{Version: workerexit.Version, Identity: workerexit.Identity{
		Terminal: "t7", Nonce: "0123456789abcdef0123456789abcdef",
		SupervisorPID: supervisorPID, ChildPID: supervisorPID + 1,
	}}
	body, err := json.Marshal(receipt)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(session.Root, workerexit.ReceiptFile), append(body, '\n'), 0o600); err != nil {
		t.Fatal(err)
	}
	session.Identity = workerExitIdentity(int64(supervisorPID))
	if err := workerexit.RecordLaunch(f.sd, "t7", session); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(session.Root, workerexit.SocketFile)
	listener, err := net.ListenUnix("unix", &net.UnixAddr{Name: path, Net: "unix"})
	if err != nil {
		t.Fatal(err)
	}
	listener.SetUnlinkOnClose(false)
	if err := os.Chmod(path, 0o600); err != nil {
		t.Fatal(err)
	}
	channel := &fakeWorkerExitChannel{session: session, listener: listener, stop: make(chan struct{})}
	go func() {
		for {
			conn, err := listener.Accept()
			if err != nil {
				return
			}
			_ = conn.SetDeadline(time.Now().Add(time.Second))
			var req workerexit.Request
			accepted := json.NewDecoder(conn).Decode(&req) == nil && workerexit.SameRequest(req, receipt.Identity)
			response := workerexit.Response{Version: workerexit.Version, Accepted: accepted}
			if !accepted {
				response.Reason = workerexit.ErrInvalid.Error()
			}
			body, _ := json.Marshal(response)
			_, _ = conn.Write(append(body, '\n'))
			_ = conn.Close()
			if accepted {
				return
			}
		}
	}()
	t.Cleanup(func() {
		close(channel.stop)
		_ = listener.Close()
		_ = os.Remove(path)
		_ = workerexit.DiscardPrepared(f.sd, session)
	})
	return channel
}

func shortWorkerExitBounds(f *releaseHcFixture) {
	f.env["SOHO_WORKEREXIT_CLOSE_DEADLINE_MS"] = "5000"
	f.env["SOHO_WORKEREXIT_CLOSE_POLL_MS"] = "50"
}

func assertNoHardClose(t *testing.T, calls []fakecli.Call) int {
	t.Helper()
	for _, call := range calls {
		if len(call.Argv) > 1 && call.Argv[0] == "kill" && call.Argv[1] == "t7" {
			t.Fatalf("managed close reached a hard kill: %v", call.Argv)
		}
	}
	removed := 0
	for _, call := range calls {
		if len(call.Argv) > 1 && call.Argv[0] == "rm" && call.Argv[1] == "t7" {
			removed++
		}
	}
	return removed
}

func TestReleaseHcManagedWorkerExitCooperative(t *testing.T) {
	skipUnlessWorkerExitSupervisorBuilt(t)
	for _, tc := range []struct {
		name, kind string
		code       int
	}{
		{"claude-143", "claude", 143},
		{"grok-0", "grok", 0},
		{"codex-0", "codex", 0},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := newReleaseHcFixture(t, workerExitRules(tc.kind, tc.code))
			setReleaseHcKind(t, f, tc.kind)
			addReleaseHcReport(t, f, false)
			channel := addManagedWorkerExit(t, f, tc.kind, workerExitSupervisorPID)
			shortWorkerExitBounds(f)
			code, _, stderr := f.run(t, "worker", "--close")
			removed := assertNoHardClose(t, f.hcCalls(t))
			if code != 0 || removed != 1 {
				t.Fatalf("code=%d removes=%d stderr=%q", code, removed, stderr)
			}
			if core.RosterLine(f.sd, "worker") != "" {
				t.Fatal("roster row was kept after a proved close")
			}
			if _, err := workerexit.LookupLaunch(f.sd, "t7"); err == nil {
				t.Fatal("launch index survived a proved close")
			}
			if _, err := os.Lstat(channel.session.Root); !os.IsNotExist(err) {
				t.Fatalf("owned root survived a proved close: %v", err)
			}
		})
	}
}

func TestReleaseHcManagedWorkerExitNaturalZero(t *testing.T) {
	skipUnlessWorkerExitSupervisorBuilt(t)
	f := newReleaseHcFixture(t, workerExitRules("claude", 0))
	setReleaseHcKind(t, f, "claude")
	addReleaseHcReport(t, f, false)
	addManagedWorkerExit(t, f, "claude", workerExitSupervisorPID)
	shortWorkerExitBounds(f)
	code, _, stderr := f.run(t, "worker", "--close")
	removed := assertNoHardClose(t, f.hcCalls(t))
	if code != 0 || removed != 1 {
		t.Fatalf("code=%d removes=%d stderr=%q", code, removed, stderr)
	}
}

func TestReleaseHcManagedWorkerExitUnauthorized143(t *testing.T) {
	skipUnlessWorkerExitSupervisorBuilt(t)
	rules := workerExitRules("claude", 143)
	rules[1].Stdout = workerExitFinishedRecord(143, workerExitSupervisorPID)
	rules[2].Stdout = workerExitFinishedRecord(143, workerExitSupervisorPID)
	f := newReleaseHcFixture(t, rules)
	setReleaseHcKind(t, f, "claude")
	report := addReleaseHcReport(t, f, false)
	channel := addManagedWorkerExit(t, f, "claude", workerExitSupervisorPID)
	shortWorkerExitBounds(f)
	code, _, stderr := f.run(t, "worker", "--close")
	removed := assertNoHardClose(t, f.hcCalls(t))
	if code != 4 || removed != 0 || !strings.Contains(stderr, "without an accepted cooperative request") {
		t.Fatalf("code=%d removes=%d stderr=%q", code, removed, stderr)
	}
	if core.RosterLine(f.sd, "worker") == "" {
		t.Fatal("roster row was removed on an unproven departure")
	}
	if _, err := os.Stat(report); err != nil {
		t.Fatalf("report was removed: %v", err)
	}
	if _, err := os.Lstat(channel.session.Root); err != nil {
		t.Fatalf("owned root was discarded on refusal: %v", err)
	}
}

// TestReleaseHcCodexUnrequestedZeroIsKept pins the public boundary: a Codex
// wrapper that finished with a typed zero before any accepted request is not
// mapped to a normal wrapper zero. The roster, index and private root stay.
func TestReleaseHcCodexUnrequestedZeroIsKept(t *testing.T) {
	skipUnlessWorkerExitSupervisorBuilt(t)
	rules := workerExitRules("codex", 0)
	rules[1].Stdout = workerExitFinishedRecord(0, workerExitSupervisorPID)
	rules[2].Stdout = workerExitFinishedRecord(0, workerExitSupervisorPID)
	f := newReleaseHcFixture(t, rules)
	setReleaseHcKind(t, f, "codex")
	report := addReleaseHcReport(t, f, false)
	channel := addManagedWorkerExit(t, f, "codex", workerExitSupervisorPID)
	shortWorkerExitBounds(f)
	code, _, stderr := f.run(t, "worker", "--close")
	removed := assertNoHardClose(t, f.hcCalls(t))
	if code != 4 || removed != 0 || !strings.Contains(stderr, "before an accepted Codex adapter close") {
		t.Fatalf("code=%d removes=%d stderr=%q", code, removed, stderr)
	}
	if core.RosterLine(f.sd, "worker") == "" {
		t.Fatal("roster row was removed on an unrequested zero")
	}
	if _, err := workerexit.LookupLaunch(f.sd, "t7"); err != nil {
		t.Fatalf("index was discarded on an unrequested zero: %v", err)
	}
	if _, err := os.Lstat(channel.session.Root); err != nil {
		t.Fatalf("private root was discarded on an unrequested zero: %v", err)
	}
	if _, err := os.Stat(report); err != nil {
		t.Fatalf("report was removed: %v", err)
	}
}

func TestReleaseHcManagedWorkerExitStaleReceipt(t *testing.T) {
	skipUnlessWorkerExitSupervisorBuilt(t)
	f := newReleaseHcFixture(t, workerExitRules("claude", 143))
	setReleaseHcKind(t, f, "claude")
	addReleaseHcReport(t, f, false)
	channel := addManagedWorkerExit(t, f, "claude", workerExitSupervisorPID)
	stale := workerexit.Receipt{Version: workerexit.Version, Identity: workerexit.Identity{
		Terminal: "t7", Nonce: "0123456789abcdef0123456789abcdef",
		SupervisorPID: soh578DeadPID(t), ChildPID: workerExitSupervisorPID + 1,
	}}
	body, _ := json.Marshal(stale)
	if err := os.WriteFile(filepath.Join(channel.session.Root, workerexit.ReceiptFile), append(body, '\n'), 0o600); err != nil {
		t.Fatal(err)
	}
	shortWorkerExitBounds(f)
	code, _, stderr := f.run(t, "worker", "--close")
	removed := assertNoHardClose(t, f.hcCalls(t))
	if code != 4 || removed != 0 || !strings.Contains(stderr, "no exact live worker-exit receipt") {
		t.Fatalf("code=%d removes=%d stderr=%q", code, removed, stderr)
	}
}

func TestReleaseHcManagedWorkerExitTimeoutKeepsState(t *testing.T) {
	skipUnlessWorkerExitSupervisorBuilt(t)
	rules := []fakecli.Rule{
		{Argv: []string{"get", "worker", "--json"}, ArgvPrefix: true, Stdout: workerExitLiveRecord("claude")},
		{Argv: []string{"get", "t7", "--json"}, ArgvPrefix: true, Stdout: workerExitLiveRecord("claude")},
		{Argv: []string{"kill", "t7", "--json"}, ArgvPrefix: true, Stdout: `{"killed":"t7"}`},
		{Argv: []string{"rm", "t7", "--json"}, ArgvPrefix: true, Stdout: `{"removed":"t7"}`},
	}
	f := newReleaseHcFixture(t, rules)
	setReleaseHcKind(t, f, "claude")
	report := addReleaseHcReport(t, f, false)
	channel := addManagedWorkerExit(t, f, "claude", workerExitSupervisorPID)
	shortWorkerExitBounds(f)
	f.env["SOHO_WORKEREXIT_CLOSE_DEADLINE_MS"] = "1500"
	f.env["SOHO_WORKEREXIT_CLOSE_POLL_MS"] = "100"
	code, _, stderr := f.run(t, "worker", "--close")
	removed := assertNoHardClose(t, f.hcCalls(t))
	if code != 4 || removed != 0 || !strings.Contains(stderr, "deadline elapsed") {
		t.Fatalf("code=%d removes=%d stderr=%q", code, removed, stderr)
	}
	if core.RosterLine(f.sd, "worker") == "" || func() bool { _, err := os.Stat(report); return err != nil }() {
		t.Fatal("timeout removed roster or report")
	}
	if _, err := workerexit.LookupLaunch(f.sd, "t7"); err != nil {
		t.Fatalf("timeout discarded the launch index: %v", err)
	}
	if _, err := os.Lstat(channel.session.Root); err != nil {
		t.Fatalf("timeout discarded the owned root: %v", err)
	}
}

func TestReleaseHcManagedWorkerExitTypedRecheck(t *testing.T) {
	skipUnlessWorkerExitSupervisorBuilt(t)
	rules := workerExitRules("claude", 143)
	rules[3].Stdout = `{"address":"t7","name":"worker","state":"finished","reason":"exited","exit_code":143,"signal":9,"labels":{"soho.session":"sX"},"pid":54449}`
	f := newReleaseHcFixture(t, rules)
	setReleaseHcKind(t, f, "claude")
	addReleaseHcReport(t, f, false)
	addManagedWorkerExit(t, f, "claude", workerExitSupervisorPID)
	shortWorkerExitBounds(f)
	code, _, stderr := f.run(t, "worker", "--close")
	removed := assertNoHardClose(t, f.hcCalls(t))
	if code != 4 || removed != 0 || !(strings.Contains(stderr, "final recheck failed") || strings.Contains(stderr, "replaced or disappeared") || strings.Contains(stderr, "exited abnormally")) {
		t.Fatalf("code=%d removes=%d stderr=%q", code, removed, stderr)
	}
	if core.RosterLine(f.sd, "worker") == "" {
		t.Fatal("roster was removed after a failed final recheck")
	}
}

func TestReleaseHcManagedWorkerExitForceCleansAfterGone(t *testing.T) {
	skipUnlessWorkerExitSupervisorBuilt(t)
	for _, kind := range []string{"claude", "grok", "codex", "opencode"} {
		t.Run(kind, func(t *testing.T) {
			rules := workerExitRules(kind, 143)
			rules = append([]fakecli.Rule{{Argv: []string{"get", "t7", "--json"}, ArgvPrefix: true, Call: 1, Code: 3, Stderr: `{"error":{"kind":"not_found","message":"no such terminal"}}`}}, rules...)
			f := newReleaseHcFixture(t, rules)
			setReleaseHcKind(t, f, kind)
			addReleaseHcReport(t, f, false)
			channel := addManagedWorkerExit(t, f, kind, workerExitSupervisorPID)
			shortWorkerExitBounds(f)
			code, _, stderr := f.run(t, "worker", "--close", "--force")
			if code != 0 {
				t.Fatalf("force code=%d stderr=%q", code, stderr)
			}
			if _, err := workerexit.LookupLaunch(f.sd, "t7"); err == nil {
				var seen []string
				for _, call := range f.hcCalls(t) {
					seen = append(seen, strings.Join(call.Argv, " "))
				}
				t.Fatalf("force left the managed index behind; calls=%v", seen)
			}
			if _, err := os.Lstat(channel.session.Root); !os.IsNotExist(err) {
				t.Fatalf("force left the owned root behind: %v", err)
			}
		})
	}
}

// TestReleaseHcManagedOpenCodeForcePreservesUnprovenAssets proves the public
// force path reports and keeps a same-shape adapter leaf while still clearing
// the exact stale index after confirmed absence.
func TestReleaseHcManagedOpenCodeForcePreservesUnprovenAssets(t *testing.T) {
	skipUnlessWorkerExitSupervisorBuilt(t)
	rules := workerExitRules("opencode", 143)
	rules = append([]fakecli.Rule{{Argv: []string{"get", "t7", "--json"}, ArgvPrefix: true, Call: 1, Code: 3, Stderr: `{"error":{"kind":"not_found","message":"no such terminal"}}`}}, rules...)
	f := newReleaseHcFixture(t, rules)
	setReleaseHcKind(t, f, "opencode")
	addReleaseHcReport(t, f, false)
	channel := addManagedWorkerExit(t, f, "opencode", workerExitSupervisorPID)
	plugin := filepath.Join(channel.session.Root, "opencode-plugin")
	if err := os.Mkdir(plugin, 0o700); err != nil {
		t.Fatal(err)
	}
	asset := filepath.Join(plugin, "server.ts")
	if err := os.WriteFile(asset, []byte("same-shape replacement"), 0o600); err != nil {
		t.Fatal(err)
	}
	before, err := os.Lstat(asset)
	if err != nil {
		t.Fatal(err)
	}
	code, _, stderr := f.run(t, "worker", "--close", "--force")
	if code != 0 {
		t.Fatalf("force code=%d stderr=%q", code, stderr)
	}
	if _, err := workerexit.LookupLaunch(f.sd, "t7"); err == nil {
		t.Fatal("index survived a proved force close")
	}
	after, err := os.Lstat(asset)
	if err != nil || !os.SameFile(before, after) {
		t.Fatalf("unproven asset was removed: before=%v after=%v err=%v", before, after, err)
	}
	if !strings.Contains(stderr, "managed adapter assets in "+channel.session.Root+" were preserved") {
		t.Fatalf("no actionable diagnostic: %q", stderr)
	}
}

// TestReleaseDetachedManagedWorkerExitForceCleansCodexAndOpenCode covers the
// released-panes/orphan force path that the active-roster gate also owns.
func TestReleaseDetachedManagedWorkerExitForceCleansCodexAndOpenCode(t *testing.T) {
	skipUnlessWorkerExitSupervisorBuilt(t)
	for _, kind := range []string{"codex", "opencode"} {
		t.Run(kind, func(t *testing.T) {
			rules := []fakecli.Rule{
				{Argv: []string{"get", "t7", "--json"}, ArgvPrefix: true, Call: 1, Code: 3, Stderr: `{"error":{"kind":"not_found","message":"no such terminal"}}`},
				{Argv: []string{"kill", "t7", "--json"}, ArgvPrefix: true, Stdout: `{"killed":"t7"}`},
				{Argv: []string{"rm", "t7", "--json"}, ArgvPrefix: true, Stdout: `{"removed":"t7"}`},
			}
			f := detachedWorkerExitFixture(t, rules)
			row := "# name\tpane\tkind\treleased\nworker\tt7\t" + kind + "\t2026-11-27T00:00:00Z\n"
			if err := os.WriteFile(filepath.Join(f.sd, "released-panes.tsv"), []byte(row), 0o600); err != nil {
				t.Fatal(err)
			}
			channel := addManagedWorkerExit(t, f, kind, workerExitSupervisorPID)
			code, _, stderr := f.run(t, "worker", "--close", "--force")
			if code != 0 || countHcCalls(f.hcCalls(t), "kill", "t7") != 1 || countHcCalls(f.hcCalls(t), "rm", "t7") != 1 {
				t.Fatalf("code=%d calls=%#v stderr=%q", code, f.hcCalls(t), stderr)
			}
			if _, err := workerexit.LookupLaunch(f.sd, "t7"); err == nil {
				t.Fatal("orphan force left the managed index behind")
			}
			if _, err := os.Lstat(channel.session.Root); !os.IsNotExist(err) {
				t.Fatalf("orphan force left the owned root behind: %v", err)
			}
		})
	}
}

func TestReleaseHcUnmanagedClaudeKeepsLegacyPath(t *testing.T) {
	f := newReleaseHcFixture(t, workerExitRules("claude", 0))
	setReleaseHcKind(t, f, "claude")
	addReleaseHcReport(t, f, false)
	shortWorkerExitBounds(f)
	code, _, _ := f.run(t, "worker", "--close")
	calls := f.hcCalls(t)
	kills := 0
	for _, call := range calls {
		if len(call.Argv) > 1 && call.Argv[0] == "kill" && call.Argv[1] == "t7" {
			kills++
		}
	}
	if code != 0 || kills != 1 {
		t.Fatalf("code=%d kills=%d; unmanaged worker must keep the legacy close", code, kills)
	}
}

func TestReleaseHcManagedWorkerExitClaudeCodeReporter(t *testing.T) {
	skipUnlessWorkerExitSupervisorBuilt(t)
	rules := workerExitRules("claude", 143)
	rules[2].Stdout = workerExitLiveRecord("claude-code")
	f := newReleaseHcFixture(t, rules)
	setReleaseHcKind(t, f, "claude")
	addReleaseHcReport(t, f, false)
	addManagedWorkerExit(t, f, "claude", workerExitSupervisorPID)
	shortWorkerExitBounds(f)
	code, _, stderr := f.run(t, "worker", "--close")
	removed := assertNoHardClose(t, f.hcCalls(t))
	if code != 0 || removed != 1 {
		t.Fatalf("code=%d removes=%d stderr=%q; claude-code is the real reporter spelling", code, removed, stderr)
	}
}

func TestReleaseHcManagedWorkerExitFinishedZeroWithoutReceipt(t *testing.T) {
	skipUnlessWorkerExitSupervisorBuilt(t)
	rules := workerExitRules("grok", 0)
	rules[1].Stdout = workerExitFinishedRecord(0, workerExitSupervisorPID)
	rules[2].Stdout = workerExitFinishedRecord(0, workerExitSupervisorPID)
	f := newReleaseHcFixture(t, rules)
	setReleaseHcKind(t, f, "grok")
	addReleaseHcReport(t, f, false)
	channel := addManagedWorkerExit(t, f, "grok", workerExitSupervisorPID)
	if err := os.Remove(filepath.Join(channel.session.Root, workerexit.ReceiptFile)); err != nil {
		t.Fatal(err)
	}
	_ = channel.listener.Close()
	_ = os.Remove(filepath.Join(channel.session.Root, workerexit.SocketFile))
	shortWorkerExitBounds(f)
	code, _, stderr := f.run(t, "worker", "--close")
	removed := assertNoHardClose(t, f.hcCalls(t))
	if code != 0 || removed != 1 {
		t.Fatalf("code=%d removes=%d stderr=%q; a verified natural zero needs no receipt", code, removed, stderr)
	}
}

func TestReleaseHcManagedWorkerExitReplacementAtFinalRemoval(t *testing.T) {
	skipUnlessWorkerExitSupervisorBuilt(t)
	correct := workerExitFinishedRecord(143, workerExitSupervisorPID)
	replacement := workerExitFinishedRecord(143, 1)
	rules := []fakecli.Rule{
		{Argv: []string{"get", "worker", "--json"}, ArgvPrefix: true, Stdout: workerExitLiveRecord("claude")},
	}
	for i := 1; i <= 4; i++ {
		stdout := workerExitLiveRecord("claude")
		if i == 3 || i == 4 {
			stdout = correct
		}
		rules = append(rules, fakecli.Rule{Argv: []string{"get", "t7", "--json"}, ArgvPrefix: true, Call: i, Stdout: stdout})
	}
	rules = append(rules,
		fakecli.Rule{Argv: []string{"get", "t7", "--json"}, ArgvPrefix: true, Call: 5, Stdout: replacement},
		fakecli.Rule{Argv: []string{"get", "t7", "--json"}, ArgvPrefix: true, Stdout: replacement},
		fakecli.Rule{Argv: []string{"kill", "t7", "--json"}, ArgvPrefix: true, Stdout: `{"killed":"t7"}`},
		fakecli.Rule{Argv: []string{"rm", "t7", "--json"}, ArgvPrefix: true, Stdout: `{"removed":"t7"}`},
	)
	f := newReleaseHcFixture(t, rules)
	setReleaseHcKind(t, f, "claude")
	addReleaseHcReport(t, f, false)
	addManagedWorkerExit(t, f, "claude", workerExitSupervisorPID)
	shortWorkerExitBounds(f)
	code, _, stderr := f.run(t, "worker", "--close")
	removed := assertNoHardClose(t, f.hcCalls(t))
	if code != 4 || removed != 0 || !(strings.Contains(stderr, "final recheck failed") || strings.Contains(stderr, "identity changed before removal")) {
		t.Fatalf("code=%d removes=%d stderr=%q; a replaced PID must not be removed", code, removed, stderr)
	}
	if core.RosterLine(f.sd, "worker") == "" {
		t.Fatal("roster was removed after replacement")
	}
}

func TestReleaseHcManagedWorkerExitRejectedRequestThenUnproven143(t *testing.T) {
	skipUnlessWorkerExitSupervisorBuilt(t)
	f := newReleaseHcFixture(t, workerExitRules("claude", 143))
	setReleaseHcKind(t, f, "claude")
	addReleaseHcReport(t, f, false)
	channel := addManagedWorkerExit(t, f, "claude", workerExitSupervisorPID)
	// A different nonce is a well-formed receipt for another launch; the
	// private socket rejects it, so no accepted state may be recorded.
	stale := workerexit.Receipt{Version: workerexit.Version, Identity: workerexit.Identity{
		Terminal: "t7", Nonce: "ffffffffffffffffffffffffffffffff",
		SupervisorPID: workerExitSupervisorPID, ChildPID: workerExitSupervisorPID + 1,
	}}
	body, _ := json.Marshal(stale)
	if err := os.WriteFile(filepath.Join(channel.session.Root, workerexit.ReceiptFile), append(body, '\n'), 0o600); err != nil {
		t.Fatal(err)
	}
	shortWorkerExitBounds(f)
	code, _, stderr := f.run(t, "worker", "--close")
	removed := assertNoHardClose(t, f.hcCalls(t))
	if code != 4 || removed != 0 || !strings.Contains(stderr, "not accepted") {
		t.Fatalf("code=%d removes=%d stderr=%q", code, removed, stderr)
	}
	if core.RosterLine(f.sd, "worker") == "" {
		t.Fatal("roster was removed after a rejected request")
	}
	if session, err := workerexit.LookupLaunch(f.sd, "t7"); err != nil || session.Requested {
		t.Fatalf("a rejected request was recorded as accepted: %+v err=%v", session, err)
	}
}

// ambiguousRemoveRules runs one scoped rm whose acknowledgement is lost, then
// answers the separately bounded observation with the supplied stdout/code.
func ambiguousRemoveRules(observe fakecli.Rule) []fakecli.Rule {
	finished := workerExitFinishedRecord(143, workerExitSupervisorPID)
	rules := []fakecli.Rule{
		{Argv: []string{"get", "worker", "--json"}, ArgvPrefix: true, Stdout: workerExitLiveRecord("claude")},
		{Argv: []string{"get", "t7", "--json"}, ArgvPrefix: true, Call: 1, Stdout: workerExitLiveRecord("claude")},
		{Argv: []string{"get", "t7", "--json"}, ArgvPrefix: true, Call: 2, Stdout: finished},
		{Argv: []string{"get", "t7", "--json"}, ArgvPrefix: true, Call: 3, Stdout: finished},
		{Argv: []string{"get", "t7", "--json"}, ArgvPrefix: true, Call: 4, Stdout: finished},
		{Argv: []string{"get", "t7", "--json"}, ArgvPrefix: true, Call: 5, Stdout: finished},
	}
	observe.Argv = []string{"get", "t7", "--json"}
	observe.ArgvPrefix = true
	observe.Call = 6
	rules = append(rules, observe,
		fakecli.Rule{Argv: []string{"get", "t7", "--json"}, ArgvPrefix: true, Stdout: finished},
		fakecli.Rule{Argv: []string{"rm", "t7", "--json"}, ArgvPrefix: true, Code: 1, Stderr: ""},
	)
	return rules
}

func TestReleaseHcManagedWorkerExitLostRmAcknowledgement(t *testing.T) {
	skipUnlessWorkerExitSupervisorBuilt(t)
	rules := ambiguousRemoveRules(fakecli.Rule{
		Code: 3, Stderr: `{"error":{"kind":"not_found","message":"no such terminal"}}`,
	})
	f := newReleaseHcFixture(t, rules)
	setReleaseHcKind(t, f, "claude")
	addReleaseHcReport(t, f, false)
	addManagedWorkerExit(t, f, "claude", workerExitSupervisorPID)
	shortWorkerExitBounds(f)
	code, _, stderr := f.run(t, "worker", "--close")
	removed := assertNoHardClose(t, f.hcCalls(t))
	if code != 0 || removed != 1 {
		t.Fatalf("code=%d removes=%d stderr=%q; an authoritative gone must finish the close", code, removed, stderr)
	}
	if core.RosterLine(f.sd, "worker") != "" {
		t.Fatal("roster survived a proved gone")
	}
	if _, err := workerexit.LookupLaunch(f.sd, "t7"); err == nil {
		t.Fatal("index survived a proved gone")
	}
}

func TestReleaseHcManagedWorkerExitUncertainRemoveKeepsState(t *testing.T) {
	skipUnlessWorkerExitSupervisorBuilt(t)
	for _, tc := range []struct {
		name string
		rule fakecli.Rule
	}{
		{"unavailable observation", fakecli.Rule{Code: 1, Stderr: `{"error":{"kind":"internal","message":"core exploded"}}`}},
		{"replacement observation", fakecli.Rule{Stdout: workerExitFinishedRecord(143, 1)}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := newReleaseHcFixture(t, ambiguousRemoveRules(tc.rule))
			setReleaseHcKind(t, f, "claude")
			addReleaseHcReport(t, f, false)
			addManagedWorkerExit(t, f, "claude", workerExitSupervisorPID)
			shortWorkerExitBounds(f)
			code, _, stderr := f.run(t, "worker", "--close")
			removed := assertNoHardClose(t, f.hcCalls(t))
			if code != 4 || removed != 1 || !strings.Contains(stderr, "removal outcome was not proven") {
				t.Fatalf("code=%d removes=%d stderr=%q", code, removed, stderr)
			}
			if core.RosterLine(f.sd, "worker") == "" {
				t.Fatal("roster was removed on an unproven removal")
			}
			if _, err := workerexit.LookupLaunch(f.sd, "t7"); err != nil {
				t.Fatalf("index was discarded on an unproven removal: %v", err)
			}
		})
	}
}

func TestWorkerExitCloseTestBoundCannotLengthenProduction(t *testing.T) {
	env := platform.Env{"SOHO_WORKEREXIT_CLOSE_DEADLINE_MS": "60000"}
	deadline, poll := workerExitCloseBounds(env)
	if deadline > 20*time.Second || poll >= deadline {
		t.Fatalf("test-only bound lengthened production policy: deadline=%s poll=%s", deadline, poll)
	}
	env["SOHO_WORKEREXIT_CLOSE_DEADLINE_MS"] = "120"
	deadline, poll = workerExitCloseBounds(env)
	if deadline != 120*time.Millisecond || poll >= deadline {
		t.Fatalf("shortening bound failed: deadline=%s poll=%s", deadline, poll)
	}
}

// TestWorkerExitCloseBoundsProductionDefault pins the production ceiling: the
// managed cooperative close waits up to 20 seconds, longer than the OpenCode
// supervisor's own 10-second close budget, so a host under heavy swap load
// does not outlive the wait. The poll interval stays 50 milliseconds.
func TestWorkerExitCloseBoundsProductionDefault(t *testing.T) {
	deadline, poll := workerExitCloseBounds(platform.Env{})
	if deadline != 20*time.Second {
		t.Fatalf("production deadline=%s; want 20s", deadline)
	}
	if poll != 50*time.Millisecond || poll >= deadline {
		t.Fatalf("poll=%s; want 50ms below the deadline", poll)
	}
}

// TestWorkerExitCloseBoundHostileValuesFallBackToDefault pins the hostile
// class for the test-only bound: invalid, zero, negative and above-ceiling
// values all fall back to the production default instead of stretching it.
func TestWorkerExitCloseBoundHostileValuesFallBackToDefault(t *testing.T) {
	for _, raw := range []string{"20001", "60000", "0", "-5", "abc"} {
		env := platform.Env{"SOHO_WORKEREXIT_CLOSE_DEADLINE_MS": raw}
		deadline, poll := workerExitCloseBounds(env)
		if deadline != 20*time.Second || poll >= deadline {
			t.Fatalf("raw=%q: deadline=%s poll=%s; want the 20s production default", raw, deadline, poll)
		}
	}
}
