//go:build (darwin && !ios) || (linux && !android)

package cli

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"math"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/djalmajr/soho/internal/platform"
	"github.com/djalmajr/soho/internal/testutil/fakecli"
	"github.com/djalmajr/soho/internal/transport"
	"github.com/djalmajr/soho/internal/workerexit"
)

// The worker-exit root tests create their roots in a test temporary
// directory: the scanned root is the injectable gcWorkerExitRootParent
// (its default is the /tmp literal), and no test creates anything at the
// production root location.

// gcWorkerExitScanParent returns the injected scan parent: a short private
// directory under /var/tmp. The workerexit root contract bounds the root
// path at workerexit.MaxRootBytes (the socket sun_path margin), and
// checkRoot and ReadReceipt enforce that bound themselves, so the test
// scratch must stay short: the test suite's temporary root is already
// longer than the bound, and /var/tmp — a separate directory from the /tmp
// literal the production scan uses — is the short writable root here. The
// scratch is a test-named directory and the roots live inside it; nothing
// is created at the production root location.
func gcWorkerExitScanParent(t *testing.T) string {
	t.Helper()
	parent, err := os.MkdirTemp("/var/tmp", "gwl")
	if err != nil {
		t.Skipf("no short scratch root under /var/tmp: %v", err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(parent) })
	return parent
}

// gcWorkerExitSeams inject the scan parent, the root-shape predicate and —
// when gone is not nil — the liveness seam (a pid reads as proved gone only
// when the map says so); all are restored when the test ends. A nil gone
// keeps the production liveness read. The injected predicate is
// workerexit.ValidRoot with the scanned parent in place of the /tmp
// literal: every shape element, the bound included, which the short
// scratch satisfies.
func gcWorkerExitSeams(t *testing.T, parent string, gone map[int]bool) {
	t.Helper()
	oldParent, oldGone, oldShape := gcWorkerExitRootParent, gcWorkerExitPidGone, gcWorkerExitRootShape
	t.Cleanup(func() {
		gcWorkerExitRootParent, gcWorkerExitPidGone, gcWorkerExitRootShape = oldParent, oldGone, oldShape
	})
	gcWorkerExitRootParent = parent
	gcWorkerExitRootShape = func(path string) bool {
		return filepath.IsAbs(path) && filepath.Dir(path) == filepath.Clean(gcWorkerExitRootParent) &&
			strings.HasPrefix(filepath.Base(path), gcWorkerExitRootPrefix) &&
			len(path) <= workerexit.MaxRootBytes
	}
	if gone != nil {
		gcWorkerExitPidGone = func(pid int, env platform.Env) bool { return gone[pid] }
	}
}

// gcWorkerExitFakeInfo is the os.FileInfo the ownership guard test feeds.
type gcWorkerExitFakeInfo struct{ sys any }

func (i gcWorkerExitFakeInfo) Name() string       { return "wx-fake" }
func (i gcWorkerExitFakeInfo) Mode() fs.FileMode  { return fs.ModeDir | 0o700 }
func (i gcWorkerExitFakeInfo) ModTime() time.Time { return time.Time{} }
func (i gcWorkerExitFakeInfo) IsDir() bool        { return true }
func (i gcWorkerExitFakeInfo) Size() int64        { return 0 }
func (i gcWorkerExitFakeInfo) Sys() any           { return i.sys }

// gcWorkerExitFakeWindow answers ListPanes with the configured reply; the
// embedded nil interface makes any other call fail loudly.
type gcWorkerExitFakeWindow struct {
	transport.Window
	rep transport.Reply[[]transport.View]
}

func (w *gcWorkerExitFakeWindow) ListPanes(context.Context, transport.Scope, transport.Call) transport.Reply[[]transport.View] {
	return w.rep
}

func gcWorkerExitSvc(rep transport.Reply[[]transport.View]) transport.Services {
	return transport.Services{Window: &gcWorkerExitFakeWindow{rep: rep}}
}

// gcWorkerExitValidListing is the successful machine-wide listing the
// terminalOwnership pattern reads: the panes it holds are live.
func gcWorkerExitValidListing(panes ...string) transport.Reply[[]transport.View] {
	out := make([]transport.View, 0, len(panes))
	for _, pane := range panes {
		out = append(out, transport.View{PaneID: pane})
	}
	return transport.Reply[[]transport.View]{Value: out, Valid: true}
}

// gcWorkerExitRootFixture creates one scanned root directory (0700, owned)
// under the injected scan parent.
func gcWorkerExitRootFixture(t *testing.T, parent, name string) string {
	t.Helper()
	path := filepath.Join(parent, name)
	if err := os.MkdirAll(path, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(path, 0o700); err != nil {
		t.Fatal(err)
	}
	return path
}

// gcWorkerExitReceiptFixture writes the versioned launch receipt into the
// root, in the exact shape workerexit.ReadReceipt reads: a regular 0600
// file of the current user, version 1, a valid terminal, a 32-hex nonce
// and the two PIDs. The nonce and PIDs are this test's own; no fixture
// signature of another slice appears here or in production. It returns the
// receipt body so a test can assert the measured size.
func gcWorkerExitReceiptFixture(t *testing.T, root, terminal string, supervisorPID, childPID int) string {
	t.Helper()
	body := fmt.Sprintf(`{"version":1,"terminal":%q,"nonce":%q,"supervisor_pid":%d,"child_pid":%d}`+"\n",
		terminal, strings.Repeat("ab", 16), supervisorPID, childPID)
	if err := os.WriteFile(filepath.Join(root, workerexit.ReceiptFile), []byte(body), 0o600); err != nil {
		t.Fatal(err)
	}
	return body
}

// gcWorkerExitSocketFixture writes the socket leaf (a regular file named
// request.sock: the no-receipt rule only checks that the leaf exists).
func gcWorkerExitSocketFixture(t *testing.T, root string) {
	t.Helper()
	if err := os.WriteFile(filepath.Join(root, workerexit.SocketFile), []byte{}, 0o600); err != nil {
		t.Fatal(err)
	}
}

// gcWorkerExitAgeFixture sets the root's mtime age relative to the scan's
// clock, so a unit scan with a fixed now reads the exact age.
func gcWorkerExitAgeFixture(t *testing.T, path string, now time.Time, age time.Duration) {
	t.Helper()
	stamp := now.Add(-age)
	if err := os.Chtimes(path, stamp, stamp); err != nil {
		t.Fatal(err)
	}
}

// gcWorkerExitIndexFixture writes one launch index entry of this project
// (<stateDir>/workerexit/<address>.json) naming root, in the shape
// workerexit writes.
func gcWorkerExitIndexFixture(t *testing.T, stateDir, address, root string) string {
	t.Helper()
	dir := filepath.Join(stateDir, gcWorkerExitIndexDir)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	body := fmt.Sprintf(`{"version":1,"address":%q,"root":%q,"id":%q,"kind":"k","workspace":"w"}`+"\n",
		address, root, strings.Repeat("cd", 16))
	path := filepath.Join(dir, address+".json")
	if err := os.WriteFile(path, []byte(body), 0o600); err != nil {
		t.Fatal(err)
	}
	return path
}

// gcWorkerExitScanPaths renders the scanned roots as one string so a test
// can assert membership without order assumptions.
func gcWorkerExitScanPaths(roots []gcWorkerExitRoot) string {
	paths := make([]string, len(roots))
	for i := range roots {
		paths[i] = roots[i].path
	}
	return strings.Join(paths, "\n")
}

// gcWorkerExitFixture is the copies fixture with the gc worker-exit tests'
// transport: SOHO_TRANSPORT=hc, HC_TERMINAL_ID set, and a fake hc answering
// the caller's session read (`hc get <id> --json`, the soho.session label
// the copies fixture's workspace keeps) and the machine-wide listing
// (`hc ls --json`, the given live terminals). The copies fixture's fake
// herdr stays installed but unused: under transport=hc the gc path reaches
// the transport only through the session read and the worker-exit listing
// (the fixture writes no copy or process rows). The s85 measurements are
// faked the way gcGuardFixture fakes them, so the golden output stays
// hermetic.
func gcWorkerExitFixture(t *testing.T, terminals ...string) *copiesFixture {
	t.Helper()
	f := newCopiesFixture(t, nil)
	f.stateDir(t)
	records := make([]string, 0, len(terminals))
	for _, terminal := range terminals {
		records = append(records, fmt.Sprintf(`{"address":%q}`, terminal))
	}
	listing := `{"terminals":[` + strings.Join(records, ",") + `]}`
	caller := `{"address":"t1","labels":{"soho.session":"ws"}}`
	rules := []fakecli.Rule{
		{Argv: []string{"get", "t1", "--json"}, Stdout: caller},
		{Argv: []string{"ls", "--json"}, Stdout: listing},
	}
	fakeDir := f.env["SOHO_FAKECLI_CONFIG"]
	if _, err := fakecli.Install(t, fakeDir, "hc", rules); err != nil {
		t.Fatal(err)
	}
	f.env["SOHO_TRANSPORT"] = "hc"
	f.env["HC_TERMINAL_ID"] = "t1"
	oldDisk, oldSwap := platform.DiskFree, platform.SwapUsage
	platform.DiskFree = func(string) (int64, int64, bool) {
		return int64(60) * 1024 * 1024 * 1024, int64(100) * 1024 * 1024 * 1024, true
	}
	platform.SwapUsage = func(platform.Env) (int64, int64, bool) {
		return int64(30) * 1024 * 1024 * 1024, int64(100) * 1024 * 1024 * 1024, true
	}
	t.Cleanup(func() { platform.DiskFree, platform.SwapUsage = oldDisk, oldSwap })
	return f
}

// TestGcWorkerExitReceiptRule covers the readable-receipt rule: collect
// only when both PIDs read proved gone and the successful machine-wide
// listing lacks the receipt's terminal; every doubt keeps. The listing is
// read only under transport=hc — the legacy transport keeps the root
// (unknown state) — and a stale request.sock leaf collects under the
// socket rule only with the same proof; every other socket root stays kept.
func TestGcWorkerExitReceiptRule(t *testing.T) {
	now := time.Date(2026, 12, 5, 12, 0, 0, 0, time.UTC)
	gone := map[int]bool{71001: true, 71002: true}
	cases := []struct {
		name     string
		rep      transport.Reply[[]transport.View]
		noWindow bool
		legacy   bool
		socket   bool
		supPID   int
		childPID int
		want     string
	}{
		{name: "collects when both pids are gone and the listing lacks the terminal", rep: gcWorkerExitValidListing(), supPID: 71001, childPID: 71002, want: gcWorkerExitRulePidsGone},
		{name: "collects with another pane listed", rep: gcWorkerExitValidListing("other"), supPID: 71001, childPID: 71002, want: gcWorkerExitRulePidsGone},
		{name: "keeps when the supervisor pid runs", rep: gcWorkerExitValidListing(), supPID: os.Getpid(), childPID: 71002},
		{name: "keeps when the child pid runs", rep: gcWorkerExitValidListing(), supPID: 71001, childPID: os.Getpid()},
		{name: "keeps when the terminal is live", rep: gcWorkerExitValidListing("t9"), supPID: 71001, childPID: 71002},
		{name: "keeps when the listing failed", rep: transport.Reply[[]transport.View]{Err: &transport.Failure{Kind: transport.FailureCommand, Message: "failed"}}, supPID: 71001, childPID: 71002},
		{name: "keeps when the listing is not valid", rep: transport.Reply[[]transport.View]{Valid: false}, supPID: 71001, childPID: 71002},
		{name: "keeps when there is no window service", noWindow: true, supPID: 71001, childPID: 71002},
		{name: "keeps when the transport is legacy", rep: gcWorkerExitValidListing(), legacy: true, supPID: 71001, childPID: 71002},
		{name: "collects a stale socket root when pids are gone and the terminal is absent", rep: gcWorkerExitValidListing(), socket: true, supPID: 71001, childPID: 71002, want: gcWorkerExitRuleSocketPidsGone},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			parent := gcWorkerExitScanParent(t)
			gcWorkerExitSeams(t, parent, gone)
			root := gcWorkerExitRootFixture(t, parent, "wx-a")
			gcWorkerExitReceiptFixture(t, root, "t9", tc.supPID, tc.childPID)
			if tc.socket {
				gcWorkerExitSocketFixture(t, root)
			}
			env := platform.Env{"SOHO_TRANSPORT": "hc"}
			if tc.legacy {
				env = platform.Env{}
			}
			svc := transport.Services{}
			if !tc.noWindow {
				svc = gcWorkerExitSvc(tc.rep)
			}
			got := gcWorkerExitScan(svc, env, now)
			if tc.want == "" {
				if len(got) != 0 {
					t.Fatalf("scan collected %+v; want kept", got)
				}
				return
			}
			if len(got) != 1 || got[0].path != root || got[0].rule != tc.want {
				t.Fatalf("scan = %+v; want one %s root at %s", got, tc.want, root)
			}
		})
	}
}

// TestGcWorkerExitEmptyRule covers the no-receipt rule: collect only when
// no receipt reads, no socket leaf exists and the root is 24 h or older —
// the bound is fixed and --older-than does not move it. A malformed,
// wrong-version or oversized receipt is illegible, and the rule falls to
// the empty rule with the same socket and age guards.
func TestGcWorkerExitEmptyRule(t *testing.T) {
	now := time.Date(2026, 12, 5, 12, 0, 0, 0, time.UTC)
	writeReceiptBody := func(body string) func(*testing.T, string) {
		return func(t *testing.T, root string) {
			t.Helper()
			if err := os.WriteFile(filepath.Join(root, workerexit.ReceiptFile), []byte(body), 0o600); err != nil {
				t.Fatal(err)
			}
		}
	}
	invalidReceipt := `{"version":1,"terminal":"t9","nonce":"` + strings.Repeat("ab", 16) + `","supervisor_pid":71001,"child_pid":71002`
	cases := []struct {
		name string
		age  time.Duration
		leaf func(*testing.T, string)
		want string
	}{
		{name: "collects at exactly 24 h", age: 24 * time.Hour, want: gcWorkerExitRuleEmpty},
		{name: "keeps at 23h59m", age: 24*time.Hour - time.Minute},
		{name: "keeps a young root", age: 2 * time.Hour},
		{name: "keeps when the socket leaf exists", age: 30 * time.Hour, leaf: func(t *testing.T, root string) {
			t.Helper()
			gcWorkerExitSocketFixture(t, root)
		}},
		{name: "collects when the receipt is malformed", age: 30 * time.Hour, leaf: writeReceiptBody("not json\n"), want: gcWorkerExitRuleEmpty},
		{name: "collects when the receipt version is wrong", age: 30 * time.Hour, leaf: writeReceiptBody(`{"version":2,"terminal":"t9","nonce":"` + strings.Repeat("ab", 16) + `","supervisor_pid":71001,"child_pid":71002}` + "\n"), want: gcWorkerExitRuleEmpty},
		{name: "collects when the receipt is oversized", age: 30 * time.Hour, leaf: writeReceiptBody(invalidReceipt + `,"pad":"` + strings.Repeat("x", workerexit.MaxReceiptBytes) + `"}` + "\n"), want: gcWorkerExitRuleEmpty},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			parent := gcWorkerExitScanParent(t)
			gcWorkerExitSeams(t, parent, map[int]bool{71001: true, 71002: true})
			root := gcWorkerExitRootFixture(t, parent, "wx-d")
			if tc.leaf != nil {
				tc.leaf(t, root)
			}
			gcWorkerExitAgeFixture(t, root, now, tc.age)
			got := gcWorkerExitScan(gcWorkerExitSvc(gcWorkerExitValidListing()), platform.Env{}, now)
			if tc.want == "" {
				if len(got) != 0 {
					t.Fatalf("scan collected %+v; want kept", got)
				}
				return
			}
			if len(got) != 1 || got[0].path != root || got[0].rule != tc.want {
				t.Fatalf("scan = %+v; want one %s root at %s", got, tc.want, root)
			}
		})
	}
}

// TestGcWorkerExitShapeGuards covers the guards the scan mirrors from
// checkRoot/owned: a symlink, a non-directory, a wx- path over the bound,
// a permission that is not 0700 and an entry without the wx- prefix are
// all ignored; the real 30 h root beside them is still collected. A root
// of another user is covered by the ownership guard test (creating a
// foreign-uid directory needs privileges).
func TestGcWorkerExitShapeGuards(t *testing.T) {
	parent := gcWorkerExitScanParent(t)
	gcWorkerExitSeams(t, parent, map[int]bool{71001: true, 71002: true})
	now := time.Date(2026, 12, 5, 12, 0, 0, 0, time.UTC)
	real := gcWorkerExitRootFixture(t, parent, "wx-real")
	gcWorkerExitAgeFixture(t, real, now, 30*time.Hour)
	link := filepath.Join(parent, "wx-link")
	if err := os.Symlink(real, link); err != nil {
		t.Skipf("symlink unavailable: %v", err)
	}
	file := filepath.Join(parent, "wx-file")
	if err := os.WriteFile(file, []byte("x"), 0o600); err != nil {
		t.Fatal(err)
	}
	lax := gcWorkerExitRootFixture(t, parent, "wx-lax")
	gcWorkerExitAgeFixture(t, lax, now, 30*time.Hour)
	if err := os.Chmod(lax, 0o755); err != nil {
		t.Fatal(err)
	}
	long := filepath.Join(parent, "wx-"+strings.Repeat("l", 70))
	if err := os.MkdirAll(long, 0o700); err != nil {
		t.Fatal(err)
	}
	gcWorkerExitAgeFixture(t, long, now, 30*time.Hour)
	plain := filepath.Join(parent, "plain")
	if err := os.MkdirAll(plain, 0o700); err != nil {
		t.Fatal(err)
	}

	got := gcWorkerExitScan(gcWorkerExitSvc(gcWorkerExitValidListing()), platform.Env{}, now)
	listed := gcWorkerExitScanPaths(got)
	if !strings.Contains(listed, real) {
		t.Fatalf("the real root was not collected: %v", got)
	}
	for _, unwanted := range []string{link, file, lax, long, plain} {
		if strings.Contains(listed, unwanted) {
			t.Fatalf("%s was collected: %v", unwanted, got)
		}
	}
}

// TestGcWorkerExitOwnedGuard is the negative test of the ownership
// invariant with its controls: a root is owned only when the platform stat
// type carries the current user's uid; a foreign uid, a missing stat and a
// stat type without a Uid field (the Windows shape, where the scan never
// runs) all keep the root.
func TestGcWorkerExitOwnedGuard(t *testing.T) {
	uid := uint32(os.Getuid())
	cases := []struct {
		name string
		sys  any
		want bool
	}{
		{name: "the current user's uid", sys: &syscall.Stat_t{Uid: uid}, want: true},
		{name: "a foreign uid", sys: &syscall.Stat_t{Uid: uid + 1}},
		{name: "no stat"},
		{name: "a stat type without Uid", sys: struct{ Name string }{Name: "x"}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := gcWorkerExitOwned(gcWorkerExitFakeInfo{sys: tc.sys}); got != tc.want {
				t.Fatalf("gcWorkerExitOwned = %t; want %t", got, tc.want)
			}
		})
	}
}

// TestGcWorkerExitUnknownPIDKeeps exercises the production liveness read
// with a pid no platform can host: ProcStartIdentity reads it unknown, and
// unknown keeps the root. The same read answers ProcRunning for the running
// test process, which also keeps; the collected control runs with the
// injected seam in the receipt-rule test.
func TestGcWorkerExitUnknownPIDKeeps(t *testing.T) {
	parent := gcWorkerExitScanParent(t)
	gcWorkerExitSeams(t, parent, nil) // the production liveness read
	now := time.Date(2026, 12, 5, 12, 0, 0, 0, time.UTC)
	root := gcWorkerExitRootFixture(t, parent, "wx-u")
	gcWorkerExitReceiptFixture(t, root, "t9", math.MaxInt32+1, 71002)
	// The hc transport keeps the listing trusted, so the unknown pid is the
	// only thing that can keep the root here.
	if got := gcWorkerExitScan(gcWorkerExitSvc(gcWorkerExitValidListing()), platform.Env{"SOHO_TRANSPORT": "hc"}, now); len(got) != 0 {
		t.Fatalf("an unknown pid collected a root: %+v", got)
	}
	if gcWorkerExitPidGone(math.MaxInt32+1, platform.Env{}) {
		t.Fatal("an out-of-range pid read as gone")
	}
	if gcWorkerExitPidGone(os.Getpid(), platform.Env{}) {
		t.Fatal("the running test process read as gone")
	}
}

// TestGcWorkerExitIndexPrune covers the index pruning: the entries of this
// project naming a removed root go; an entry naming another root, a
// malformed entry, a symlinked entry and another project's index are all
// left alone. A missing index directory is no error.
func TestGcWorkerExitIndexPrune(t *testing.T) {
	sd := t.TempDir()
	other := t.TempDir()
	rootX := filepath.Join(sd, "wx-x")
	rootY := filepath.Join(sd, "wx-y")
	pruned := gcWorkerExitIndexFixture(t, sd, "t9", rootX)
	keptOther := gcWorkerExitIndexFixture(t, sd, "t10", rootY)
	bad := filepath.Join(sd, gcWorkerExitIndexDir, "bad.json")
	if err := os.WriteFile(bad, []byte("{"), 0o600); err != nil {
		t.Fatal(err)
	}
	target := filepath.Join(sd, gcWorkerExitIndexDir, "target.txt")
	if err := os.WriteFile(target, []byte(`{"root":"`+rootX+`"}`), 0o600); err != nil {
		t.Fatal(err)
	}
	link := filepath.Join(sd, gcWorkerExitIndexDir, "link.json")
	if err := os.Symlink(target, link); err != nil {
		t.Skipf("symlink unavailable: %v", err)
	}
	foreign := gcWorkerExitIndexFixture(t, other, "t9", rootX)

	if err := gcWorkerExitPruneIndex(sd, []string{rootX}); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Lstat(pruned); !os.IsNotExist(err) {
		t.Fatalf("the pruned entry %s remains: %v", pruned, err)
	}
	for _, path := range []string{keptOther, bad, link, target, foreign} {
		if _, err := os.Lstat(path); err != nil {
			t.Fatalf("%s was touched: %v", path, err)
		}
	}
	if err := gcWorkerExitPruneIndex(filepath.Join(t.TempDir(), "nope"), []string{rootX}); err != nil {
		t.Fatal(err)
	}
}

// TestGcWorkerExitRemove covers the removal: a collected root goes with
// every leaf it owns; a root that changed since the scan (gone, replaced by
// a symlink, or no longer the proved shape) is kept with the changed cause
// and its target untouched.
func TestGcWorkerExitRemove(t *testing.T) {
	parent := gcWorkerExitScanParent(t)
	gcWorkerExitSeams(t, parent, map[int]bool{71001: true, 71002: true})
	now := time.Date(2026, 12, 5, 12, 0, 0, 0, time.UTC)
	env := platform.Env{"SOHO_TRANSPORT": "hc"}
	root := gcWorkerExitRootFixture(t, parent, "wx-r")
	gcWorkerExitReceiptFixture(t, root, "t9", 71001, 71002)
	if err := os.MkdirAll(filepath.Join(root, "claim"), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(root, "opencode-request"), []byte("x"), 0o600); err != nil {
		t.Fatal(err)
	}
	got := gcWorkerExitScan(gcWorkerExitSvc(gcWorkerExitValidListing()), env, now)
	if len(got) != 1 || got[0].path != root {
		t.Fatalf("scan = %+v; want one collected root at %s", got, root)
	}
	if err := gcWorkerExitRemove(got[0], env); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Lstat(root); !os.IsNotExist(err) {
		t.Fatalf("the root remains: %v", err)
	}
	// A path that is gone is kept with the changed cause.
	gonePath := filepath.Join(parent, "wx-gone")
	if err := gcWorkerExitRemove(gcWorkerExitRoot{path: gonePath, rule: gcWorkerExitRuleEmpty}, env); !errors.Is(err, errWorkerExitChanged) {
		t.Fatalf("err = %v; want the changed cause", err)
	}
	// A symlink leaf is kept with the changed cause; its target untouched.
	target := gcWorkerExitRootFixture(t, parent, "wx-target")
	link := filepath.Join(parent, "wx-sl")
	if err := os.Symlink(target, link); err != nil {
		t.Skipf("symlink unavailable: %v", err)
	}
	if err := gcWorkerExitRemove(gcWorkerExitRoot{path: link, rule: gcWorkerExitRuleEmpty}, env); !errors.Is(err, errWorkerExitChanged) {
		t.Fatalf("err = %v; want the changed cause", err)
	}
	if _, err := os.Lstat(target); err != nil {
		t.Fatalf("the symlink's target was touched: %v", err)
	}
}

// TestGcWorkerExitRemoveRevalidates is the discriminating coverage of the
// removal's revalidation: the socket, the directory's identity and the
// rule's own conditions are proved again immediately before the removal,
// and every divergence after the scan keeps the root with the changed
// cause. Each subtest changes exactly one mechanism: the socket leaf, the
// directory behind the same name, a pid that is alive again, and a receipt
// that became legible.
func TestGcWorkerExitRemoveRevalidates(t *testing.T) {
	now := time.Date(2026, 12, 5, 12, 0, 0, 0, time.UTC)
	env := platform.Env{"SOHO_TRANSPORT": "hc"}

	t.Run("keeps when the socket appears after the scan", func(t *testing.T) {
		parent := gcWorkerExitScanParent(t)
		gcWorkerExitSeams(t, parent, map[int]bool{71001: true, 71002: true})
		root := gcWorkerExitRootFixture(t, parent, "wx-c")
		gcWorkerExitReceiptFixture(t, root, "t9", 71001, 71002)
		got := gcWorkerExitScan(gcWorkerExitSvc(gcWorkerExitValidListing()), env, now)
		if len(got) != 1 || got[0].rule != gcWorkerExitRulePidsGone {
			t.Fatalf("scan = %+v; want one pids-gone root", got)
		}
		// A socket leaf appears after the scan on a readable-receipt root:
		// the receipt and the PIDs still prove the rule, so the removal's
		// socket check is the only guard between the root and the removal.
		gcWorkerExitSocketFixture(t, root)
		if err := gcWorkerExitRemove(got[0], env); !errors.Is(err, errWorkerExitChanged) {
			t.Fatalf("err = %v; want the changed cause", err)
		}
		if _, err := os.Lstat(filepath.Join(root, workerexit.SocketFile)); err != nil {
			t.Fatalf("the kept root lost its socket: %v", err)
		}
		if _, err := os.Lstat(root); err != nil {
			t.Fatalf("the kept root was removed: %v", err)
		}
	})

	t.Run("keeps when the directory is replaced", func(t *testing.T) {
		parent := gcWorkerExitScanParent(t)
		gcWorkerExitSeams(t, parent, map[int]bool{71001: true, 71002: true})
		root := gcWorkerExitRootFixture(t, parent, "wx-x")
		gcWorkerExitAgeFixture(t, root, now, 30*time.Hour)
		got := gcWorkerExitScan(gcWorkerExitSvc(gcWorkerExitValidListing()), env, now)
		if len(got) != 1 {
			t.Fatalf("scan = %+v; want one collected root", got)
		}
		// Replace the classified directory with a same-name, same-shape,
		// same-age directory holding new content: every rule condition
		// still holds, and only the identity differs. The old directory is
		// renamed aside instead of removed, so its inode stays allocated
		// and the replacement cannot inherit it.
		aside := filepath.Join(parent, "wx-aside")
		if err := os.Rename(root, aside); err != nil {
			t.Fatal(err)
		}
		replacement := gcWorkerExitRootFixture(t, parent, "wx-x")
		if replacement != root {
			t.Fatalf("the replacement path %s differs from %s", replacement, root)
		}
		marker := filepath.Join(root, "new-content")
		if err := os.WriteFile(marker, []byte("x"), 0o600); err != nil {
			t.Fatal(err)
		}
		// The age goes last: writing the marker updates the directory's
		// mtime, and the age revalidation must still pass so the identity
		// check is the only guard between the replacement and the removal.
		gcWorkerExitAgeFixture(t, root, now, 30*time.Hour)
		if err := gcWorkerExitRemove(got[0], env); !errors.Is(err, errWorkerExitChanged) {
			t.Fatalf("err = %v; want the changed cause", err)
		}
		if _, err := os.Lstat(marker); err != nil {
			t.Fatalf("the replacement was removed: %v", err)
		}
	})

	t.Run("keeps when a pid is alive again at removal", func(t *testing.T) {
		parent := gcWorkerExitScanParent(t)
		gcWorkerExitSeams(t, parent, map[int]bool{71001: true, 71002: true})
		root := gcWorkerExitRootFixture(t, parent, "wx-b")
		gcWorkerExitReceiptFixture(t, root, "t9", 71001, 71002)
		got := gcWorkerExitScan(gcWorkerExitSvc(gcWorkerExitValidListing()), env, now)
		if len(got) != 1 || got[0].rule != gcWorkerExitRulePidsGone {
			t.Fatalf("scan = %+v; want one pids-gone root", got)
		}
		// A pid reused by a live process between the scan and the removal:
		// the liveness read answers running, and the root stays.
		gcWorkerExitPidGone = func(pid int, env platform.Env) bool { return false }
		if err := gcWorkerExitRemove(got[0], env); !errors.Is(err, errWorkerExitChanged) {
			t.Fatalf("err = %v; want the changed cause", err)
		}
		if _, err := os.Lstat(root); err != nil {
			t.Fatalf("the kept root was removed: %v", err)
		}
	})

	t.Run("keeps when the receipt becomes legible after the scan", func(t *testing.T) {
		parent := gcWorkerExitScanParent(t)
		gcWorkerExitSeams(t, parent, map[int]bool{71001: true, 71002: true})
		root := gcWorkerExitRootFixture(t, parent, "wx-d")
		gcWorkerExitAgeFixture(t, root, now, 30*time.Hour)
		got := gcWorkerExitScan(gcWorkerExitSvc(gcWorkerExitValidListing()), env, now)
		if len(got) != 1 || got[0].rule != gcWorkerExitRuleEmpty {
			t.Fatalf("scan = %+v; want one empty-rule root", got)
		}
		gcWorkerExitReceiptFixture(t, root, "t9", 71001, 71002)
		// The age goes last: writing the receipt updates the directory's
		// mtime, and the age revalidation must still pass so the receipt
		// legibility is the only guard between the root and the removal.
		gcWorkerExitAgeFixture(t, root, now, 30*time.Hour)
		if err := gcWorkerExitRemove(got[0], env); !errors.Is(err, errWorkerExitChanged) {
			t.Fatalf("err = %v; want the changed cause", err)
		}
		if _, err := os.Lstat(filepath.Join(root, workerexit.ReceiptFile)); err != nil {
			t.Fatalf("the kept root lost its receipt: %v", err)
		}
	})
}

// TestGcWorkerExitPreviewAndYes is the end-to-end contract: the preview
// lists the collectable roots with their rule, size and age, the total sums
// them, and --yes removes them, prunes this project's index entries that
// name a removed root and leaves every kept root and the foreign entry
// alone.
func TestGcWorkerExitPreviewAndYes(t *testing.T) {
	f := gcWorkerExitFixture(t)
	sd := f.stateDir(t)
	parent := gcWorkerExitScanParent(t)
	gcWorkerExitSeams(t, parent, map[int]bool{71001: true, 71002: true})

	wxA := gcWorkerExitRootFixture(t, parent, "wx-a")
	receipt := gcWorkerExitReceiptFixture(t, wxA, "t9", 71001, 71002)
	wxB := gcWorkerExitRootFixture(t, parent, "wx-b")
	gcWorkerExitReceiptFixture(t, wxB, "t9", os.Getpid(), 71002)
	wxD := gcWorkerExitRootFixture(t, parent, "wx-d")
	gcWorkerExitAgeFixture(t, wxD, platform.Now(), 30*time.Hour)
	wxE := gcWorkerExitRootFixture(t, parent, "wx-e")
	gcWorkerExitAgeFixture(t, wxE, platform.Now(), 2*time.Hour)
	wxF := gcWorkerExitRootFixture(t, parent, "wx-f")
	gcWorkerExitSocketFixture(t, wxF)
	gcWorkerExitAgeFixture(t, wxF, platform.Now(), 30*time.Hour)
	link := filepath.Join(parent, "wx-g")
	if err := os.Symlink(wxE, link); err != nil {
		t.Skipf("symlink unavailable: %v", err)
	}

	idxA := gcWorkerExitIndexFixture(t, sd, "t9", wxA)
	idxD := gcWorkerExitIndexFixture(t, sd, "t10", wxD)
	idxE := gcWorkerExitIndexFixture(t, sd, "t11", wxE)

	sizeA := int64(len(receipt))
	code, out, errOut := f.run(t, f.env, "gc")
	if code != 0 || errOut != "" {
		t.Fatalf("preview code=%d out=%q err=%q", code, out, errOut)
	}
	want := gcPressureNone + "\n" +
		fmt.Sprintf("would remove %s  %s  0m  worker-exit root (%s)\n", wxA, humanSize(sizeA), gcWorkerExitRulePidsGone) +
		fmt.Sprintf("would remove %s  %s  %s  worker-exit root (%s)\n", wxD, humanSize(0), "1d", gcWorkerExitRuleEmpty) +
		"total: " + humanSize(sizeA) + "\n" +
		"run 'soho gc --yes' to remove them\n"
	if out != want {
		t.Fatalf("preview stdout=%q; want\n%s", out, want)
	}

	code, out, errOut = f.run(t, f.env, "gc", "--yes")
	if code != 0 || errOut != "" {
		t.Fatalf("--yes code=%d out=%q err=%q", code, out, errOut)
	}
	wantYes := gcPressureNone + "\n" +
		fmt.Sprintf("removed %s  %s\n", wxA, humanSize(sizeA)) +
		fmt.Sprintf("removed %s  %s\n", wxD, humanSize(0)) +
		"freed: " + humanSize(sizeA) + "\n"
	if out != wantYes {
		t.Fatalf("--yes stdout=%q; want\n%s", out, wantYes)
	}
	for _, path := range []string{wxA, wxD} {
		if _, err := os.Lstat(path); !os.IsNotExist(err) {
			t.Fatalf("--yes did not remove %s: %v", path, err)
		}
	}
	for _, path := range []string{wxB, wxE, wxF, link} {
		if _, err := os.Lstat(path); err != nil {
			t.Fatalf("--yes touched a kept path %s: %v", path, err)
		}
	}
	for _, path := range []string{idxA, idxD} {
		if _, err := os.Lstat(path); !os.IsNotExist(err) {
			t.Fatalf("index entry %s remains: %v", path, err)
		}
	}
	if _, err := os.Lstat(idxE); err != nil {
		t.Fatalf("the index entry of a kept root was pruned: %v", err)
	}
}

// TestGcWorkerExitNothingWhenRootsKept proves the kept roots change
// nothing in the closing lines: with only a running-PID root, a young root
// and a socketed root, every mode says "nothing to remove", --older-than 0
// does not move the fixed 24 h bound, and no root is touched.
func TestGcWorkerExitNothingWhenRootsKept(t *testing.T) {
	f := gcWorkerExitFixture(t)
	parent := gcWorkerExitScanParent(t)
	gcWorkerExitSeams(t, parent, map[int]bool{71001: true, 71002: true})
	wxB := gcWorkerExitRootFixture(t, parent, "wx-b")
	gcWorkerExitReceiptFixture(t, wxB, "t9", os.Getpid(), 71002)
	wxE := gcWorkerExitRootFixture(t, parent, "wx-e")
	gcWorkerExitAgeFixture(t, wxE, platform.Now(), 2*time.Hour)
	wxF := gcWorkerExitRootFixture(t, parent, "wx-f")
	gcWorkerExitSocketFixture(t, wxF)
	gcWorkerExitAgeFixture(t, wxF, platform.Now(), 30*time.Hour)

	want := gcPressureNone + "\nnothing to remove\n"
	for _, args := range [][]string{{"gc"}, {"gc", "--older-than", "0"}, {"gc", "--yes"}} {
		code, out, errOut := f.run(t, f.env, args...)
		if code != 0 || errOut != "" || out != want {
			t.Fatalf("%v code=%d out=%q err=%q; want\n%s", args, code, out, errOut, want)
		}
	}
	for _, path := range []string{wxB, wxE, wxF} {
		if _, err := os.Lstat(path); err != nil {
			t.Fatalf("a kept root was touched: %s %v", path, err)
		}
	}
}

// TestGcWorkerExitKeepsLiveTerminalRoot is the discriminating control of
// the listing read end to end under transport=hc: the same receipt and
// PIDs the collecting test collects stay kept while the successful
// machine-wide listing holds the terminal.
func TestGcWorkerExitKeepsLiveTerminalRoot(t *testing.T) {
	f := gcWorkerExitFixture(t, "t9")
	parent := gcWorkerExitScanParent(t)
	gcWorkerExitSeams(t, parent, map[int]bool{71001: true, 71002: true})
	root := gcWorkerExitRootFixture(t, parent, "wx-c")
	gcWorkerExitReceiptFixture(t, root, "t9", 71001, 71002)
	want := gcPressureNone + "\nnothing to remove\n"
	code, out, errOut := f.run(t, f.env, "gc")
	if code != 0 || errOut != "" || out != want {
		t.Fatalf("code=%d out=%q err=%q; want\n%s", code, out, errOut, want)
	}
	if _, err := os.Lstat(root); err != nil {
		t.Fatalf("the preview touched the live-terminal root: %v", err)
	}
}
