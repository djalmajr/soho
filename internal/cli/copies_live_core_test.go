package cli

import (
	"fmt"
	"net"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/djalmajr/soho/internal/core"
	"github.com/djalmajr/soho/internal/platform"
	"github.com/djalmajr/soho/internal/testutil/fakecli"
)

// liveCoreSocketRel is the e2e control-socket path inside a copy
// (e2e/scripts/run.sh:39): <copy>/.tmp/e2e/home/.local/state/herdr-core/default/default.sock.
var liveCoreSocketRel = []string{".tmp", "e2e", "home", ".local", "state", "herdr-core", "default", "default.sock"}

// newLiveCoreRoot creates the short, uniquely named directory a copy
// fixture lives in: a copy below TMPDIR makes the e2e socket path pass the
// 104-byte sun_path limit on darwin (internal/core/copies_socket.go:20-27),
// and the fixture's listener must bind at the socket path itself — a
// symlink does not help, the connect path is length-checked before it is
// resolved. The brief sanctions a short directory under /tmp for this; the
// fixture owns the directory and removes it in cleanup. The returned
// spelling is resolved (/private/tmp on darwin), the one commands store.
// The name is built by hand, not through os.MkdirTemp: a pattern ending in
// a digit gets that digit run replaced by a long random suffix, which
// would push the socket path over the limit.
var liveCoreRootSeq int32

func newLiveCoreRoot(t *testing.T) string {
	t.Helper()
	base := filepath.Join("/tmp", fmt.Sprintf("lc-%d-%d", os.Getpid(), atomic.AddInt32(&liveCoreRootSeq, 1)))
	if err := os.Mkdir(base, 0o700); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(base) })
	resolved, err := filepath.EvalSymlinks(base)
	if err != nil {
		t.Fatal(err)
	}
	return resolved
}

// makeLiveCoreSocketAt puts rel under copyRoot in place. listen=true starts
// a real unix listener at the path; listen=false leaves a plain file: the
// socket path is present, no listener answers it. Everything the fixture
// creates, the copy root included, is aged past gc's idle threshold: the
// idle rule reads the newest modification of any entry of the copy, and a
// fresh fixture entry would keep gc from offering the copy at all.
func makeLiveCoreSocketAt(t *testing.T, copyRoot string, rel []string, listen bool) string {
	t.Helper()
	socketPath := filepath.Join(append([]string{copyRoot}, rel...)...)
	if err := os.MkdirAll(filepath.Dir(socketPath), 0o700); err != nil {
		t.Fatal(err)
	}
	if listen {
		l, err := net.Listen("unix", socketPath)
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() {
			_ = l.Close()
			_ = os.Remove(socketPath)
		})
	} else {
		if err := os.WriteFile(socketPath, []byte{}, 0o600); err != nil {
			t.Fatal(err)
		}
	}
	old := platform.Now().Add(-3 * time.Hour)
	for p := filepath.Dir(socketPath); ; p = filepath.Dir(p) {
		if err := os.Chtimes(p, old, old); err != nil {
			t.Fatal(err)
		}
		if p == copyRoot || p == filepath.Dir(p) {
			break
		}
	}
	if err := os.Chtimes(socketPath, old, old); err != nil {
		t.Fatal(err)
	}
	return socketPath
}

func makeLiveCoreSocket(t *testing.T, copyRoot string, listen bool) string {
	t.Helper()
	return makeLiveCoreSocketAt(t, copyRoot, liveCoreSocketRel, listen)
}

// wantLiveCoreKeptLine is the kept line the removal paths must print for a
// copy hosting a live core: the copy, its socket and the stop command under
// the fake home inside the copy.
func wantLiveCoreKeptLine(copy, socket string) string {
	return copy + ": kept: live Herdr Core control socket " + socket +
		"; stop it with: env -i HOME=" + filepath.Join(copy, ".tmp", "e2e", "home") +
		" PATH=/usr/bin:/bin:/usr/sbin:/sbin hc server stop"
}

// newOwnedLiveCoreFixture builds the fixture shared by the release and
// copies-release runs: worker owns host (its e2e socket path in place, a
// listener when listen) and spare, both under the short root.
func newOwnedLiveCoreFixture(t *testing.T, listen bool) (*copiesFixture, string, string, string) {
	t.Helper()
	f := newCopiesFixture(t, []fakecli.Rule{{Argv: []string{"agent", "get", "worker"}, Stdout: agentIdleJSON}})
	f.writeRoster(t, copiesRosterRow("worker", "p-worker"))
	addReleaseReport(t, f.stateDir(t), "worker", false)
	base := newLiveCoreRoot(t)
	host := filepath.Join(base, "host")
	spare := filepath.Join(base, "spare")
	for _, dir := range []string{host, spare} {
		if err := os.MkdirAll(dir, 0o700); err != nil {
			t.Fatal(err)
		}
	}
	socket := makeLiveCoreSocket(t, host, listen)
	f.writeCopies(t, []core.CopyRow{
		{Path: host, Owner: "worker", Pane: "p-worker", Created: "2020-01-01T00:00:00Z", Source: "-", Origin: "mutation-copy"},
		{Path: spare, Owner: "worker", Pane: "p-worker", Created: "2020-01-01T00:00:00Z", Source: "-", Origin: "mutation-copy"},
	})
	return f, host, spare, socket
}

// newIdleLiveCoreFixture builds the gc fixture: a live idle owner "worker"
// with one copy the gc idle rule offers (newIdleGc's shape, relocated to
// the short root so the socket path fits the sun_path limit), plus an old
// ghost-owned copy the same run must remove.
func newIdleLiveCoreFixture(t *testing.T, listen bool) (*idleGc, string, string, string) {
	t.Helper()
	g := newIdleGc(t, idleRules("idle"))
	base := newLiveCoreRoot(t)
	host := filepath.Join(base, "host")
	if err := os.MkdirAll(host, 0o700); err != nil {
		t.Fatal(err)
	}
	socket := makeLiveCoreSocket(t, host, listen)
	g.row.Path = host
	g.copy = host
	spare := filepath.Join(base, "spare")
	if err := os.MkdirAll(spare, 0o700); err != nil {
		t.Fatal(err)
	}
	writeFileAt(t, filepath.Join(spare, "a.txt"), "0123456789", platform.Now().Add(-3*time.Hour))
	g.f.writeCopies(t, []core.CopyRow{
		g.row,
		{Path: spare, Owner: "ghost", Pane: "-", Created: core.FrictionISO(platform.Now().Add(-3 * time.Hour)), Source: "-", Origin: "mutation-copy"},
	})
	return g, host, spare, socket
}

func TestCopiesLiveCoreReleaseKeepsCopy(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("the fixture binds a unix socket under /tmp; the Windows run needs a native path short enough for sun_path")
	}
	f, host, spare, socket := newOwnedLiveCoreFixture(t, true)
	code, out, errOut := f.run(t, f.env, "release", "worker")
	if code != 0 {
		t.Fatalf("code=%d out=%q stderr=%q; want 0: a live core keeps one copy, not the release", code, out, errOut)
	}
	if _, err := os.Stat(host); err != nil {
		t.Fatalf("the live-core copy was removed: %v (stderr=%q)", err, errOut)
	}
	if !strings.Contains(errOut, wantLiveCoreKeptLine(host, socket)) {
		t.Fatalf("stderr=%q; want the kept line %q", errOut, wantLiveCoreKeptLine(host, socket))
	}
	if _, err := os.Stat(spare); !os.IsNotExist(err) {
		t.Fatalf("the unrelated copy stayed: %v", err)
	}
	if !strings.Contains(out, "removed copy "+spare) {
		t.Fatalf("stdout=%q; want the unrelated copy removed in the same run", out)
	}
	rows := f.copiesRows(t)
	if len(rows) != 1 || rows[0].Path != host {
		t.Fatalf("registry rows=%#v; want only the live-core copy's line", rows)
	}
}

func TestCopiesLiveCoreCopiesReleaseKeepsCopy(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("the fixture binds a unix socket under /tmp; the Windows run needs a native path short enough for sun_path")
	}
	f, host, spare, socket := newOwnedLiveCoreFixture(t, true)
	f.env["SOHO_AGENT"] = "worker"
	code, out, errOut := f.run(t, f.env, "copies", "release", host, spare)
	if code != 4 {
		t.Fatalf("code=%d out=%q stderr=%q; want 4, as a guard-kept copy fails the run", code, out, errOut)
	}
	if _, err := os.Stat(host); err != nil {
		t.Fatalf("the live-core copy was removed: %v (stderr=%q)", err, errOut)
	}
	if !strings.Contains(errOut, wantLiveCoreKeptLine(host, socket)) {
		t.Fatalf("stderr=%q; want the kept line %q", errOut, wantLiveCoreKeptLine(host, socket))
	}
	if _, err := os.Stat(spare); !os.IsNotExist(err) {
		t.Fatalf("the unrelated copy stayed: %v", err)
	}
	if !strings.Contains(out, "removed "+spare) {
		t.Fatalf("stdout=%q; want the unrelated copy removed in the same run", out)
	}
	rows := f.copiesRows(t)
	if len(rows) != 1 || rows[0].Path != host {
		t.Fatalf("registry rows=%#v; want only the live-core copy's line", rows)
	}
}

func TestCopiesLiveCoreGcKeepsCopy(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("the fixture binds a unix socket under /tmp; the Windows run needs a native path short enough for sun_path")
	}
	g, host, spare, socket := newIdleLiveCoreFixture(t, true)
	code, out, errOut := g.f.run(t, g.f.env, "gc", "--yes")
	if code != 0 {
		t.Fatalf("code=%d out=%q stderr=%q", code, out, errOut)
	}
	if _, err := os.Stat(host); err != nil {
		t.Fatalf("the live-core copy was removed: %v (stderr=%q)", err, errOut)
	}
	if !strings.Contains(errOut, wantLiveCoreKeptLine(host, socket)) {
		t.Fatalf("stderr=%q; want the kept line %q", errOut, wantLiveCoreKeptLine(host, socket))
	}
	if _, err := os.Stat(spare); !os.IsNotExist(err) {
		t.Fatalf("the unrelated copy stayed: %v", err)
	}
	if !strings.Contains(out, "removed "+spare) {
		t.Fatalf("stdout=%q; want the unrelated copy removed in the same run", out)
	}
	rows := g.f.copiesRows(t)
	if len(rows) != 1 || rows[0].Path != host {
		t.Fatalf("registry rows=%#v; want only the live-core copy's line", rows)
	}
}

func TestCopiesLiveCoreStaleSocketRemoved(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("the fixture binds a unix socket under /tmp; the Windows run needs a native path short enough for sun_path")
	}
	t.Run("release", func(t *testing.T) {
		f, host, spare, _ := newOwnedLiveCoreFixture(t, false)
		code, out, errOut := f.run(t, f.env, "release", "worker")
		if code != 0 {
			t.Fatalf("code=%d out=%q stderr=%q", code, out, errOut)
		}
		if strings.Contains(errOut, "live Herdr Core") {
			t.Fatalf("a stale socket blocked the removal: stderr=%q", errOut)
		}
		for _, path := range []string{host, spare} {
			if _, err := os.Stat(path); !os.IsNotExist(err) {
				t.Fatalf("%s was not removed: %v", path, err)
			}
		}
		if !strings.Contains(out, "removed copy "+host) || !strings.Contains(out, "removed copy "+spare) {
			t.Fatalf("stdout=%q; want both copies removed", out)
		}
		if rows := f.copiesRows(t); len(rows) != 0 {
			t.Fatalf("registry rows=%#v; want both lines dropped", rows)
		}
	})
	t.Run("copies release", func(t *testing.T) {
		f, host, spare, _ := newOwnedLiveCoreFixture(t, false)
		f.env["SOHO_AGENT"] = "worker"
		code, out, errOut := f.run(t, f.env, "copies", "release", host, spare)
		if code != 0 {
			t.Fatalf("code=%d out=%q stderr=%q", code, out, errOut)
		}
		if strings.Contains(errOut, "live Herdr Core") {
			t.Fatalf("a stale socket blocked the removal: stderr=%q", errOut)
		}
		for _, path := range []string{host, spare} {
			if _, err := os.Stat(path); !os.IsNotExist(err) {
				t.Fatalf("%s was not removed: %v", path, err)
			}
		}
		if rows := f.copiesRows(t); len(rows) != 0 {
			t.Fatalf("registry rows=%#v; want both lines dropped", rows)
		}
	})
	t.Run("gc", func(t *testing.T) {
		g, host, spare, _ := newIdleLiveCoreFixture(t, false)
		code, out, errOut := g.f.run(t, g.f.env, "gc", "--yes")
		if code != 0 {
			t.Fatalf("code=%d out=%q stderr=%q", code, out, errOut)
		}
		if strings.Contains(errOut, "live Herdr Core") {
			t.Fatalf("a stale socket blocked the removal: stderr=%q", errOut)
		}
		for _, path := range []string{host, spare} {
			if _, err := os.Stat(path); !os.IsNotExist(err) {
				t.Fatalf("%s was not removed: %v", path, err)
			}
		}
		if !strings.Contains(out, "removed "+host) || !strings.Contains(out, "removed "+spare) {
			t.Fatalf("stdout=%q; want both copies removed", out)
		}
		if rows := g.f.copiesRows(t); len(rows) != 0 {
			t.Fatalf("registry rows=%#v; want both lines dropped", rows)
		}
	})
}

func TestLiveHerdrCoreSocket(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("the fixture binds a unix socket under /tmp; the Windows run needs a native path short enough for sun_path")
	}
	empty := t.TempDir()
	if got := liveHerdrCoreSocket(empty); got != "" {
		t.Fatalf("an empty root yielded %q; want none", got)
	}
	stale := newLiveCoreRoot(t)
	makeLiveCoreSocket(t, stale, false)
	if got := liveHerdrCoreSocket(stale); got != "" {
		t.Fatalf("a stale socket file yielded %q; want none", got)
	}
	live := newLiveCoreRoot(t)
	socket := makeLiveCoreSocket(t, live, true)
	if got := liveHerdrCoreSocket(live); got != socket {
		t.Fatalf("live socket=%q; want %q", got, socket)
	}
	// The scan is the fixed layout, one profile directory deep: a listening
	// socket below it (a recursive walk would find it) reads as none.
	deep := newLiveCoreRoot(t)
	makeLiveCoreSocketAt(t, deep, append(append([]string{}, liveCoreSocketRel[:6]...), "default", "inner", "x.sock"), true)
	if got := liveHerdrCoreSocket(deep); got != "" {
		t.Fatalf("a socket deeper than one profile directory yielded %q; the scan must not walk the copy", got)
	}
	direct := newLiveCoreRoot(t)
	makeLiveCoreSocketAt(t, direct, append(append([]string{}, liveCoreSocketRel[:6]...), "default.sock"), true)
	if got := liveHerdrCoreSocket(direct); got != "" {
		t.Fatalf("a socket directly below herdr-core yielded %q; the layout needs one profile directory", got)
	}
}

// TestCopiesLiveCoreGcBatchKeepsCopy covers the gc batch removal of orphan
// rows: the live-socket copy is kept with the line, the stale-socket copy is
// removed in the same run.
func TestCopiesLiveCoreGcBatchKeepsCopy(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("the fixture binds a unix socket under /tmp; the Windows run needs a native path short enough for sun_path")
	}
	f := gcEmptyFixture(t)
	f.writeRoster(t, copiesRosterRow("worker", "p-worker"))
	base := newLiveCoreRoot(t)
	live := filepath.Join(base, "orphan-live")
	stale := filepath.Join(base, "orphan-stale")
	for _, dir := range []string{live, stale} {
		if err := os.MkdirAll(dir, 0o700); err != nil {
			t.Fatal(err)
		}
		writeFileAt(t, filepath.Join(dir, "a.txt"), "0123456789", platform.Now().Add(-3*time.Hour))
	}
	socket := makeLiveCoreSocket(t, live, true)
	makeLiveCoreSocket(t, stale, false)
	threeHoursAgo := core.FrictionISO(platform.Now().Add(-3 * time.Hour))
	f.writeCopies(t, []core.CopyRow{
		{Path: live, Owner: "ghost", Pane: "-", Created: threeHoursAgo, Source: "-", Origin: "mutation-copy"},
		{Path: stale, Owner: "ghost", Pane: "-", Created: threeHoursAgo, Source: "-", Origin: "mutation-copy"},
	})
	code, out, errOut := f.run(t, f.env, "gc", "--yes")
	if code != 0 {
		t.Fatalf("code=%d out=%q stderr=%q", code, out, errOut)
	}
	if _, err := os.Stat(live); err != nil {
		t.Fatalf("the live-core copy was removed: %v (stderr=%q)", err, errOut)
	}
	if !strings.Contains(errOut, wantLiveCoreKeptLine(live, socket)) {
		t.Fatalf("stderr=%q; want the kept line %q", errOut, wantLiveCoreKeptLine(live, socket))
	}
	if _, err := os.Stat(stale); !os.IsNotExist(err) {
		t.Fatalf("the stale-socket copy stayed: %v", err)
	}
	if !strings.Contains(out, "removed "+stale) {
		t.Fatalf("stdout=%q; want the stale-socket copy removed in the same run", out)
	}
	rows := f.copiesRows(t)
	if len(rows) != 1 || rows[0].Path != live {
		t.Fatalf("registry rows=%#v; want only the live-core copy's line", rows)
	}
}

// TestCopiesLiveCoreGcUnregisteredKeepsCopy covers the gc unregistered
// block (--include-unregistered): the live-socket copy is kept with the
// line, the stale-socket copy is removed in the same run. The configured
// copies_dir keeps the fixture copies under a path short enough for the
// socket, which is also where gc scans unregistered entries.
func TestCopiesLiveCoreGcUnregisteredKeepsCopy(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("the fixture binds a unix socket under /tmp; the Windows run needs a native path short enough for sun_path")
	}
	f := gcEmptyFixture(t)
	f.writeRoster(t, copiesRosterRow("worker", "p-worker"))
	base := newLiveCoreRoot(t)
	f.env["SOHO_COPIES_DIR"] = base
	live := filepath.Join(base, "soho-mutation-live")
	stale := filepath.Join(base, "soho-mutation-stale")
	for _, dir := range []string{live, stale} {
		if err := os.MkdirAll(dir, 0o700); err != nil {
			t.Fatal(err)
		}
		writeFileAt(t, filepath.Join(dir, "a.txt"), "0123456789", platform.Now().Add(-3*time.Hour))
		writeTestOriginMarker(t, dir, gitCommonDirOf(t, f.repo, f.env), f.repo)
	}
	socket := makeLiveCoreSocket(t, live, true)
	makeLiveCoreSocket(t, stale, false)
	code, out, errOut := f.run(t, f.env, "gc", "--yes", "--include-unregistered")
	if code != 0 {
		t.Fatalf("code=%d out=%q stderr=%q", code, out, errOut)
	}
	if _, err := os.Stat(live); err != nil {
		t.Fatalf("the live-core copy was removed: %v (stderr=%q)", err, errOut)
	}
	if !strings.Contains(errOut, wantLiveCoreKeptLine(live, socket)) {
		t.Fatalf("stderr=%q; want the kept line %q", errOut, wantLiveCoreKeptLine(live, socket))
	}
	if _, err := os.Stat(stale); !os.IsNotExist(err) {
		t.Fatalf("the stale-socket copy stayed: %v", err)
	}
	if !strings.Contains(out, "removed "+stale) {
		t.Fatalf("stdout=%q; want the stale-socket copy removed in the same run", out)
	}
}

// TestCopiesLiveCoreReleaseSweepKeepsCopy covers release's unregistered
// sweep: an attributed copy with a live core is kept with the line, the
// stale-socket attributed copy is removed in the same run.
func TestCopiesLiveCoreReleaseSweepKeepsCopy(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("the fixture binds a unix socket under /tmp; the Windows run needs a native path short enough for sun_path")
	}
	f, project := releaseCopiesSweepFixture(t, false)
	base := newLiveCoreRoot(t)
	f.env["SOHO_COPIES_DIR"] = base
	marker := attributionWorkspaceMarker(project, f.cwd, "worker", "-", "ws")
	live := mkMarkedCopy(t, base, "soho-mutation-live", marker)
	stale := mkMarkedCopy(t, base, "soho-mutation-stale", marker)
	socket := makeLiveCoreSocket(t, live, true)
	makeLiveCoreSocket(t, stale, false)
	code, out, errOut := f.run(t, f.env, "release", "worker", "--keep-procs")
	if code != 0 {
		t.Fatalf("code=%d out=%q stderr=%q", code, out, errOut)
	}
	if _, err := os.Stat(live); err != nil {
		t.Fatalf("the live-core copy was removed: %v (stderr=%q)", err, errOut)
	}
	if !strings.Contains(errOut, wantLiveCoreKeptLine(live, socket)) {
		t.Fatalf("stderr=%q; want the kept line %q", errOut, wantLiveCoreKeptLine(live, socket))
	}
	if _, err := os.Stat(stale); !os.IsNotExist(err) {
		t.Fatalf("the stale-socket copy stayed: %v", err)
	}
	if !strings.Contains(out, "removed copy "+stale) {
		t.Fatalf("stdout=%q; want the stale-socket copy removed in the same run", out)
	}
}
