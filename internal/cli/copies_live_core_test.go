package cli

import (
	"bytes"
	"fmt"
	"net"
	"os"
	"os/exec"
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
	base := filepath.Join("/tmp", fmt.Sprintf("%d-%d", os.Getpid(), atomic.AddInt32(&liveCoreRootSeq, 1)))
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
		"; stop it with: env -i HOME=" + reopenShellQuote(filepath.Join(copy, ".tmp", "e2e", "home")) +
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

// --- SOH-865 review round: symlink confinement, literal scan, nested
// copies, previews, second-phase rechecks and the quoted stop command.

// newSymlinkEscapeFixture builds the F1 fixture: a registered copy whose
// e2e home (or final socket) is a symlink to a live socket in an outside
// copy. The outside copy keeps its own row-free live listener.
func newSymlinkEscapeFixture(t *testing.T, kind string) (*copiesFixture, string, string, string) {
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
	f.writeCopies(t, []core.CopyRow{
		{Path: host, Owner: "worker", Pane: "p-worker", Created: "2020-01-01T00:00:00Z", Source: "-", Origin: "mutation-copy"},
		{Path: spare, Owner: "worker", Pane: "p-worker", Created: "2020-01-01T00:00:00Z", Source: "-", Origin: "mutation-copy"},
	})
	outside := newLiveCoreRoot(t)
	outsideSocket := makeLiveCoreSocket(t, outside, true)
	switch kind {
	case "home":
		home := filepath.Join(host, ".tmp", "e2e", "home")
		if err := os.MkdirAll(filepath.Dir(home), 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.Symlink(filepath.Join(outside, ".tmp", "e2e", "home"), home); err != nil {
			t.Fatal(err)
		}
	case "socket":
		inside := filepath.Join(append([]string{host}, liveCoreSocketRel...)...)
		if err := os.MkdirAll(filepath.Dir(inside), 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.Symlink(outsideSocket, inside); err != nil {
			t.Fatal(err)
		}
	case "profile":
		profiles := filepath.Join(host, ".tmp", "e2e", "home", ".local", "state", "herdr-core")
		if err := os.MkdirAll(profiles, 0o700); err != nil {
			t.Fatal(err)
		}
		outProfile := filepath.Join(outside, ".tmp", "e2e", "home", ".local", "state", "herdr-core", "default")
		if err := os.Symlink(outProfile, filepath.Join(profiles, "default")); err != nil {
			t.Fatal(err)
		}
	default:
		t.Fatalf("unknown kind %q", kind)
	}
	return f, host, spare, outsideSocket
}

// TestCopiesLiveCoreSymlinkEscapeKeepsCopy is F1: a symlink anywhere from
// the copy root to a control socket refuses the candidate — it is never
// dialed — and the copy is kept with the unproven-path line, so a hostile
// link never lets a live core be deleted.
func TestCopiesLiveCoreSymlinkEscapeKeepsCopy(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("the fixture binds a unix socket under /tmp; the Windows run needs a native path short enough for sun_path")
	}
	for _, kind := range []string{"home", "socket", "profile"} {
		t.Run(kind, func(t *testing.T) {
			f, host, spare, outsideSocket := newSymlinkEscapeFixture(t, kind)
			code, out, errOut := f.run(t, f.env, "release", "worker")
			if code != 0 {
				t.Fatalf("code=%d out=%q stderr=%q", code, out, errOut)
			}
			if _, err := os.Stat(host); err != nil {
				t.Fatalf("the copy with the symlinked socket was removed: %v (stderr=%q)", err, errOut)
			}
			if !strings.Contains(errOut, "could not be proven inside the copy") {
				t.Fatalf("stderr=%q; want the unproven-socket kept line", errOut)
			}
			if !strings.Contains(out, "removed copy "+spare) {
				t.Fatalf("stdout=%q; want the unrelated copy removed in the same run", out)
			}
			// The outside listener was never touched: still answering.
			conn, err := net.DialTimeout("unix", outsideSocket, 100*time.Millisecond)
			if err != nil {
				t.Fatalf("the outside live socket stopped answering: %v", err)
			}
			_ = conn.Close()
		})
	}
}

// TestCopiesLiveCoreGlobMetaRootKeepsCopy is F2 on the production path: a
// copy root whose name is a glob metacharacter is enumerated literally, so
// its live core is found and the copy kept.
func TestCopiesLiveCoreGlobMetaRootKeepsCopy(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("the fixture binds a unix socket under /tmp; the Windows run needs a native path short enough for sun_path")
	}
	f := newCopiesFixture(t, []fakecli.Rule{{Argv: []string{"agent", "get", "worker"}, Stdout: agentIdleJSON}})
	f.writeRoster(t, copiesRosterRow("worker", "p-worker"))
	addReleaseReport(t, f.stateDir(t), "worker", false)
	base := newLiveCoreRoot(t)
	host := filepath.Join(base, "[")
	if err := os.MkdirAll(host, 0o700); err != nil {
		t.Fatal(err)
	}
	socket := makeLiveCoreSocket(t, host, true)
	f.writeCopies(t, []core.CopyRow{
		{Path: host, Owner: "worker", Pane: "p-worker", Created: "2020-01-01T00:00:00Z", Source: "-", Origin: "mutation-copy"},
	})
	code, out, errOut := f.run(t, f.env, "release", "worker")
	if code != 0 {
		t.Fatalf("code=%d out=%q stderr=%q", code, out, errOut)
	}
	if _, err := os.Stat(host); err != nil {
		t.Fatalf("the live-core copy below the metacharacter root was removed: %v (stderr=%q)", err, errOut)
	}
	if !strings.Contains(errOut, wantLiveCoreKeptLine(host, socket)) {
		t.Fatalf("stderr=%q; want the kept line %q", errOut, wantLiveCoreKeptLine(host, socket))
	}
}

// TestLiveHerdrCoreSocketGlobStarRootStaysLiteral is F2's sibling: a root
// named "*" never globs into a sibling directory's socket.
func TestLiveHerdrCoreSocketGlobStarRootStaysLiteral(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("the fixture binds a unix socket under /tmp; the Windows run needs a native path short enough for sun_path")
	}
	base := newLiveCoreRoot(t)
	star := filepath.Join(base, "*")
	other := filepath.Join(base, "other")
	if err := os.MkdirAll(star, 0o700); err != nil {
		t.Fatal(err)
	}
	otherSocket := makeLiveCoreSocket(t, other, true)
	if got := liveHerdrCoreSocket(star); got != "" {
		t.Fatalf("the glob-star root dialed the sibling socket %q instead of %q", got, otherSocket)
	}
}

// newNestedLiveCoreFixture is the F3 fixture: a registered parent copy
// without a socket of its own, and a registered child below it with a live
// core. childFirst picks the registry order. ghostOwned builds the gc shape
// (old ghost lines, the candidates gc offers); the owned shape belongs to
// worker with a release report, the rows soho release and copies release
// act on.
func newNestedLiveCoreFixture(t *testing.T, childFirst, ghostOwned bool) (*copiesFixture, string, string, string) {
	t.Helper()
	var f *copiesFixture
	var owner string
	if ghostOwned {
		f = gcEmptyFixture(t)
		owner = "ghost"
	} else {
		f = newCopiesFixture(t, []fakecli.Rule{{Argv: []string{"agent", "get", "worker"}, Stdout: agentIdleJSON}})
		f.writeRoster(t, copiesRosterRow("worker", "p-worker"))
		addReleaseReport(t, f.stateDir(t), "worker", false)
		owner = "worker"
	}
	base := newLiveCoreRoot(t)
	parent := filepath.Join(base, "p")
	child := filepath.Join(parent, "n")
	if err := os.MkdirAll(child, 0o700); err != nil {
		t.Fatal(err)
	}
	childSocket := makeLiveCoreSocket(t, child, true)
	created := "2020-01-01T00:00:00Z"
	if ghostOwned {
		created = core.FrictionISO(platform.Now().Add(-3 * time.Hour))
	}
	parentRow := core.CopyRow{Path: parent, Owner: owner, Pane: "p-worker", Created: created, Source: "-", Origin: "mutation-copy"}
	childRow := core.CopyRow{Path: child, Owner: owner, Pane: "p-worker", Created: created, Source: "-", Origin: "mutation-copy"}
	ordered := []core.CopyRow{childRow, parentRow}
	if !childFirst {
		ordered = []core.CopyRow{parentRow, childRow}
	}
	f.writeCopies(t, ordered)
	return f, parent, child, childSocket
}

// TestCopiesLiveCoreNestedReleaseKeepsParent is F3 on soho release: a live
// core in a registered child keeps the parent, and the line names the child.
func TestCopiesLiveCoreNestedReleaseKeepsParent(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("the fixture binds a unix socket under /tmp; the Windows run needs a native path short enough for sun_path")
	}
	f, parent, child, childSocket := newNestedLiveCoreFixture(t, false, false)
	code, out, errOut := f.run(t, f.env, "release", "worker")
	if code != 0 {
		t.Fatalf("code=%d out=%q stderr=%q", code, out, errOut)
	}
	for _, path := range []string{parent, child} {
		if _, err := os.Stat(path); err != nil {
			t.Fatalf("%s was removed with its parent: %v (stderr=%q)", path, err, errOut)
		}
	}
	if !strings.Contains(errOut, "nested copy "+child+": live Herdr Core control socket "+childSocket) {
		t.Fatalf("stderr=%q; want the kept line naming the nested child %s", errOut, child)
	}
}

// TestCopiesLiveCoreNestedCopiesReleaseKeepsParent is F3 on copies
// release: the nested live core keeps the parent with a kept line, and the
// run exits 0 (a kept line, not a failed run).
func TestCopiesLiveCoreNestedCopiesReleaseKeepsParent(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("the fixture binds a unix socket under /tmp; the Windows run needs a native path short enough for sun_path")
	}
	f, parent, child, childSocket := newNestedLiveCoreFixture(t, false, false)
	f.env["SOHO_AGENT"] = "worker"
	code, out, errOut := f.run(t, f.env, "copies", "release", parent)
	if code != 0 {
		t.Fatalf("code=%d out=%q stderr=%q; want 0: the nested keep is a kept line", code, out, errOut)
	}
	if _, err := os.Stat(child); err != nil {
		t.Fatalf("the nested live core was removed by copies release: %v (stderr=%q)", err, errOut)
	}
	if !strings.Contains(errOut, "nested copy "+child+": live Herdr Core control socket "+childSocket) {
		t.Fatalf("stderr=%q; want the kept line naming the nested child %s", errOut, child)
	}
	conn, err := net.DialTimeout("unix", childSocket, 100*time.Millisecond)
	if err != nil {
		t.Fatalf("the nested listener stopped answering: %v", err)
	}
	_ = conn.Close()
}

// TestCopiesLiveCoreNestedGcKeepsParent is F3 on gc, in both registry
// orders: the live child keeps the parent, and the child itself is never
// removed as "with" the parent.
func TestCopiesLiveCoreNestedGcKeepsParent(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("the fixture binds a unix socket under /tmp; the Windows run needs a native path short enough for sun_path")
	}
	for _, childFirst := range []bool{false, true} {
		name := "parent-first"
		if childFirst {
			name = "child-first"
		}
		t.Run(name, func(t *testing.T) {
			f, parent, child, childSocket := newNestedLiveCoreFixture(t, childFirst, true)
			code, out, errOut := f.run(t, f.env, "gc", "--yes")
			if code != 0 {
				t.Fatalf("code=%d out=%q stderr=%q", code, out, errOut)
			}
			if _, err := os.Stat(child); err != nil {
				t.Fatalf("the nested live core was removed by gc: %v (stderr=%q)", err, errOut)
			}
			if _, err := os.Stat(parent); err != nil {
				t.Fatalf("the parent was removed: %v (stderr=%q)", err, errOut)
			}
			if !strings.Contains(errOut, "nested copy "+child+": live Herdr Core control socket "+childSocket) {
				t.Fatalf("stderr=%q; want the kept line naming the nested child %s", errOut, child)
			}
		})
	}
}

// --- SOH-865 review round 2 F1: nested copies by filesystem identity and
// a fresh registry read at removal. The four review probes (symlink alias
// on release, copies release and gc, the case alias, and the registration
// race) plus the phase-two registration arm live here.

// newNestedAliasLiveCoreFixture is the round-2 F1 fixture: the F3 nested
// shape with the child registered through a symlink alias of the parent
// (alias/n instead of p/n). ghostOwned picks the gc shape (old ghost
// lines, the candidates gc offers); the owned shape belongs to worker
// with a release report, the rows soho release and copies release act on.
func newNestedAliasLiveCoreFixture(t *testing.T, ghostOwned bool) (*copiesFixture, string, string, string, string) {
	t.Helper()
	var f *copiesFixture
	owner := "worker"
	created := "2020-01-01T00:00:00Z"
	if ghostOwned {
		f = gcEmptyFixture(t)
		owner = "ghost"
		created = core.FrictionISO(platform.Now().Add(-3 * time.Hour))
	} else {
		f = newCopiesFixture(t, []fakecli.Rule{{Argv: []string{"agent", "get", "worker"}, Stdout: agentIdleJSON}})
		f.writeRoster(t, copiesRosterRow("worker", "p-worker"))
		addReleaseReport(t, f.stateDir(t), "worker", false)
	}
	base := newLiveCoreRoot(t)
	parent := filepath.Join(base, "p")
	child := filepath.Join(parent, "n")
	if err := os.MkdirAll(child, 0o700); err != nil {
		t.Fatal(err)
	}
	childSocket := makeLiveCoreSocket(t, child, true)
	alias := filepath.Join(base, "alias")
	if err := os.Symlink(parent, alias); err != nil {
		t.Fatal(err)
	}
	aliasedChild := filepath.Join(alias, "n")
	f.writeCopies(t, []core.CopyRow{
		{Path: parent, Owner: owner, Pane: "p-worker", Created: created, Source: "-", Origin: "mutation-copy"},
		{Path: aliasedChild, Owner: owner, Pane: "p-worker", Created: created, Source: "-", Origin: "mutation-copy"},
	})
	return f, parent, child, childSocket, aliasedChild
}

// TestCopiesLiveCoreNestedAliasReleaseKeepsParent is round-2 F1 on
// soho release: a child registered through a symlink alias is nested by
// filesystem identity, so the parent stays and the line names the child.
func TestCopiesLiveCoreNestedAliasReleaseKeepsParent(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("the fixture binds a unix socket under /tmp; the Windows run needs a native path short enough for sun_path")
	}
	f, parent, child, childSocket, aliasedChild := newNestedAliasLiveCoreFixture(t, false)
	code, out, errOut := f.run(t, f.env, "release", "worker")
	if code != 0 {
		t.Fatalf("release failed: code=%d out=%q stderr=%q", code, out, errOut)
	}
	for _, path := range []string{parent, child} {
		if _, err := os.Stat(path); err != nil {
			t.Fatalf("%s was removed with the alias-nested child: %v (stderr=%q)", path, err, errOut)
		}
	}
	if got := liveHerdrCoreSocket(child); got != childSocket {
		t.Fatalf("nested listener is not live after release: got %q want %q", got, childSocket)
	}
	if !strings.Contains(errOut, "nested copy "+aliasedChild+": live Herdr Core control socket") {
		t.Fatalf("stderr=%q; want the kept line naming the alias-nested child %s", errOut, aliasedChild)
	}
	if strings.Contains(out, "removed copy "+parent) {
		t.Fatalf("stdout=%q; the alias-nested parent was removed", out)
	}
}

// TestCopiesLiveCoreNestedAliasCopiesReleaseKeepsParent is round-2 F1 on
// copies release: the alias-nested live core keeps the parent with the
// kept line, and the run exits 0 (a kept line, not a failed run).
func TestCopiesLiveCoreNestedAliasCopiesReleaseKeepsParent(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("the fixture binds a unix socket under /tmp; the Windows run needs a native path short enough for sun_path")
	}
	f, parent, child, childSocket, aliasedChild := newNestedAliasLiveCoreFixture(t, false)
	f.env["SOHO_AGENT"] = "worker"
	code, out, errOut := f.run(t, f.env, "copies", "release", parent)
	if code != 0 {
		t.Fatalf("code=%d out=%q stderr=%q; want 0: the nested keep is a kept line", code, out, errOut)
	}
	if _, err := os.Stat(child); err != nil {
		t.Fatalf("the alias-nested live core was removed by copies release: %v (stderr=%q)", err, errOut)
	}
	if got := liveHerdrCoreSocket(child); got != childSocket {
		t.Fatalf("nested listener is not live after copies release: got %q want %q", got, childSocket)
	}
	if !strings.Contains(errOut, "nested copy "+aliasedChild+": live Herdr Core control socket") {
		t.Fatalf("stderr=%q; want the kept line naming the alias-nested child %s", errOut, aliasedChild)
	}
}

// TestCopiesLiveCoreNestedAliasGcKeepsParent is round-2 F1 on gc: the
// alias-nested live core keeps the parent, and the child is never removed
// as "with" the parent.
func TestCopiesLiveCoreNestedAliasGcKeepsParent(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("the fixture binds a unix socket under /tmp; the Windows run needs a native path short enough for sun_path")
	}
	f, parent, child, childSocket, aliasedChild := newNestedAliasLiveCoreFixture(t, true)
	code, out, errOut := f.run(t, f.env, "gc", "--yes")
	if code != 0 {
		t.Fatalf("code=%d out=%q stderr=%q", code, out, errOut)
	}
	if _, err := os.Stat(child); err != nil {
		t.Fatalf("the alias-nested live core was removed by gc: %v (stderr=%q)", err, errOut)
	}
	if got := liveHerdrCoreSocket(child); got != childSocket {
		t.Fatalf("nested listener is not live after gc: got %q want %q", got, childSocket)
	}
	if _, err := os.Stat(parent); err != nil {
		t.Fatalf("the parent was removed: %v (stderr=%q)", err, errOut)
	}
	if !strings.Contains(errOut, "nested copy "+aliasedChild+": live Herdr Core control socket") {
		t.Fatalf("stderr=%q; want the kept line naming the alias-nested child %s", errOut, aliasedChild)
	}
}

// TestCopiesLiveCoreNestedCaseAliasReleaseKeepsParent is round-2 F1's
// case arm on soho release: on a case-insensitive filesystem a child
// registered under the parent's case alias (P/n for p) is nested too —
// EvalSymlinks keeps the case a macOS volume reports, so the compare folds
// on darwin and Windows the way mutationPathContains folds.
func TestCopiesLiveCoreNestedCaseAliasReleaseKeepsParent(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("the fixture binds a unix socket under /tmp; the Windows run needs a native path short enough for sun_path")
	}
	f := newCopiesFixture(t, []fakecli.Rule{{Argv: []string{"agent", "get", "worker"}, Stdout: agentIdleJSON}})
	f.writeRoster(t, copiesRosterRow("worker", "p-worker"))
	addReleaseReport(t, f.stateDir(t), "worker", false)
	base := newLiveCoreRoot(t)
	parent := filepath.Join(base, "p")
	child := filepath.Join(parent, "n")
	if err := os.MkdirAll(child, 0o700); err != nil {
		t.Fatal(err)
	}
	childSocket := makeLiveCoreSocket(t, child, true)
	upperParent := filepath.Join(filepath.Dir(parent), strings.ToUpper(filepath.Base(parent)))
	parentInfo, err := os.Stat(parent)
	if err != nil {
		t.Fatal(err)
	}
	upperInfo, err := os.Stat(upperParent)
	if os.IsNotExist(err) {
		t.Skip("fixture requires a case-insensitive filesystem")
	}
	if err != nil {
		t.Fatal(err)
	}
	if !os.SameFile(parentInfo, upperInfo) {
		t.Skip("fixture requires a case-insensitive filesystem")
	}
	aliasedChild := filepath.Join(upperParent, "n")
	f.writeCopies(t, []core.CopyRow{
		{Path: parent, Owner: "worker", Pane: "p-worker", Created: "2020-01-01T00:00:00Z", Source: "-", Origin: "mutation-copy"},
		{Path: aliasedChild, Owner: "worker", Pane: "p-worker", Created: "2020-01-01T00:00:00Z", Source: "-", Origin: "mutation-copy"},
	})
	code, out, errOut := f.run(t, f.env, "release", "worker")
	if code != 0 {
		t.Fatalf("release failed: code=%d out=%q stderr=%q", code, out, errOut)
	}
	for _, path := range []string{parent, child} {
		if _, err := os.Stat(path); err != nil {
			t.Fatalf("%s was removed with the case-alias-nested child: %v (stderr=%q)", path, err, errOut)
		}
	}
	if got := liveHerdrCoreSocket(child); got != childSocket {
		t.Fatalf("nested listener is not live after release: got %q want %q", got, childSocket)
	}
	if !strings.Contains(errOut, "nested copy "+aliasedChild+": live Herdr Core control socket") {
		t.Fatalf("stderr=%q; want the kept line naming the case-alias-nested child %s", errOut, aliasedChild)
	}
}

// TestCopiesLiveCoreNestedRegistrationRaceKeepsParent is round-2 F1's
// registration race on gc: a child registered after the run's snapshot,
// inside the removal window the hook stands in for, keeps the parent —
// the fresh registry read at removal runs after the hook, before the
// recursive removal.
func TestCopiesLiveCoreNestedRegistrationRaceKeepsParent(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("the fixture binds a unix socket under /tmp; the Windows run needs a native path short enough for sun_path")
	}
	f := gcEmptyFixture(t)
	base := newLiveCoreRoot(t)
	parent := filepath.Join(base, "p")
	if err := os.MkdirAll(parent, 0o700); err != nil {
		t.Fatal(err)
	}
	writeFileAt(t, filepath.Join(parent, "a.txt"), "0123456789", platform.Now().Add(-3*time.Hour))
	old := core.FrictionISO(platform.Now().Add(-3 * time.Hour))
	f.writeCopies(t, []core.CopyRow{{Path: parent, Owner: "ghost", Pane: "-", Created: old, Source: "-", Origin: "mutation-copy"}})
	child := filepath.Join(parent, "n")
	var childSocket string
	original := removeCopyHook
	registered := false
	removeCopyHook = func(path string) {
		if path != parent || registered {
			return
		}
		registered = true
		if err := os.MkdirAll(child, 0o700); err != nil {
			t.Fatal(err)
		}
		childSocket = makeLiveCoreSocket(t, child, true)
		rows := f.copiesRows(t)
		rows = append(rows, core.CopyRow{Path: child, Owner: "ghost", Pane: "-", Created: old, Source: "-", Origin: "mutation-copy"})
		f.writeCopies(t, rows)
	}
	t.Cleanup(func() { removeCopyHook = original })
	code, out, errOut := f.run(t, f.env, "gc", "--yes")
	if code != 0 {
		t.Fatalf("code=%d out=%q stderr=%q", code, out, errOut)
	}
	if !registered {
		t.Fatal("the probe did not register the nested copy in the removal window")
	}
	if _, err := os.Stat(child); err != nil {
		t.Fatalf("a nested copy registered during gc was removed with its parent: %v (stderr=%q)", err, errOut)
	}
	if got := liveHerdrCoreSocket(child); got != childSocket {
		t.Fatalf("the nested listener registered during gc is not live: got %q want %q", got, childSocket)
	}
	if !strings.Contains(errOut, "nested copy "+child+": live Herdr Core control socket") {
		t.Fatalf("stderr=%q; want the kept line naming the nested child %s", errOut, child)
	}
}

// TestCopiesLiveCoreNestedCopiesReleaseSecondPhaseRegistrationKeepsParent
// is the phase-two arm of round-2 F1's fresh read: a child row registered
// after the phase-one check — the drop hook stands in for the window — is
// seen by the removal-time read, remapped into the discard and keeps the
// copy with the nested line. The hook places the child's live core under
// the discard: the shape the remap scans, a child whose files moved with
// the tree while its row still spells the pre-move path (SOH-865 F3).
func TestCopiesLiveCoreNestedCopiesReleaseSecondPhaseRegistrationKeepsParent(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("the fixture binds a unix socket under /tmp; the Windows run needs a native path short enough for sun_path")
	}
	f := newCopiesFixture(t, []fakecli.Rule{{Argv: []string{"agent", "get", "worker"}, Stdout: agentIdleJSON}})
	f.writeRoster(t, copiesRosterRow("worker", "p-worker"))
	addReleaseReport(t, f.stateDir(t), "worker", false)
	base := newLiveCoreRoot(t)
	host := filepath.Join(base, "host")
	if err := os.MkdirAll(host, 0o700); err != nil {
		t.Fatal(err)
	}
	child := filepath.Join(host, "n")
	f.writeCopies(t, []core.CopyRow{
		{Path: host, Owner: "worker", Pane: "p-worker", Created: "2020-01-01T00:00:00Z", Source: "-", Origin: "mutation-copy"},
	})
	original := copiesReleaseDrop
	var discard, childSocket string
	copiesReleaseDrop = func(sd string, removed map[string]bool) error {
		entries, err := os.ReadDir(filepath.Dir(host))
		if err != nil {
			return err
		}
		for _, entry := range entries {
			if strings.HasPrefix(entry.Name(), "host.soho-gc-") {
				discard = filepath.Join(filepath.Dir(host), entry.Name())
				childInDiscard := filepath.Join(discard, "n")
				if err := os.MkdirAll(childInDiscard, 0o700); err != nil {
					return err
				}
				childSocket = makeLiveCoreSocket(t, childInDiscard, true)
				rows := f.copiesRows(t)
				rows = append(rows, core.CopyRow{Path: child, Owner: "worker", Pane: "p-worker", Created: "2020-01-01T00:00:00Z", Source: "-", Origin: "mutation-copy"})
				f.writeCopies(t, rows)
				break
			}
		}
		if discard == "" {
			t.Fatal("the discard was not created")
		}
		return original(sd, removed)
	}
	t.Cleanup(func() { copiesReleaseDrop = original })
	f.env["SOHO_AGENT"] = "worker"
	code, out, errOut := f.run(t, f.env, "copies", "release", host)
	if code != 0 {
		t.Fatalf("code=%d out=%q stderr=%q; want 0: the nested keep is a kept line", code, out, errOut)
	}
	if discard == "" {
		t.Fatal("the phase-two probe did not create a discard")
	}
	if _, err := os.Stat(filepath.Join(discard, "n")); err != nil {
		t.Fatalf("the nested copy registered in the window was removed with the discard: %v (stderr=%q)", err, errOut)
	}
	if got := liveHerdrCoreSocket(filepath.Join(discard, "n")); got != childSocket {
		t.Fatalf("the nested listener registered in the window is not live: got %q want %q", got, childSocket)
	}
	if !strings.Contains(errOut, "nested copy "+child+": live Herdr Core control socket") {
		t.Fatalf("stderr=%q; want the kept line naming the nested child %s", errOut, child)
	}
	if !strings.Contains(errOut, "the copy stays at "+discard) {
		t.Fatalf("stderr=%q; want the discard location named", errOut)
	}
}

// TestCopiesLiveCoreGcPreviewKeepsCopy is F4: the dry run reports the same
// keep the destructive run does — an idle-owner live copy, an orphan live
// copy and a live unregistered entry — and promises no removal.
func TestCopiesLiveCoreGcPreviewKeepsCopy(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("the fixture binds a unix socket under /tmp; the Windows run needs a native path short enough for sun_path")
	}
	t.Run("idle owner", func(t *testing.T) {
		g, host, _, _ := newIdleLiveCoreFixture(t, true)
		code, out, errOut := g.f.run(t, g.f.env, "gc")
		if code != 0 {
			t.Fatalf("code=%d out=%q stderr=%q", code, out, errOut)
		}
		if strings.Contains(out, "would remove "+host) {
			t.Fatalf("the preview promises removal of the live-core copy gc --yes keeps: %q", out)
		}
		if !strings.Contains(out, host+": kept: live Herdr Core control socket") {
			t.Fatalf("stdout=%q; want the kept line in the preview", out)
		}
	})
	t.Run("orphan batch", func(t *testing.T) {
		f := gcEmptyFixture(t)
		f.writeRoster(t, copiesRosterRow("worker", "p-worker"))
		base := newLiveCoreRoot(t)
		live := filepath.Join(base, "orphan-live")
		if err := os.MkdirAll(live, 0o700); err != nil {
			t.Fatal(err)
		}
		writeFileAt(t, filepath.Join(live, "a.txt"), "0123456789", platform.Now().Add(-3*time.Hour))
		makeLiveCoreSocket(t, live, true)
		f.writeCopies(t, []core.CopyRow{
			{Path: live, Owner: "ghost", Pane: "-", Created: core.FrictionISO(platform.Now().Add(-3 * time.Hour)), Source: "-", Origin: "mutation-copy"},
		})
		code, out, errOut := f.run(t, f.env, "gc")
		if code != 0 {
			t.Fatalf("code=%d out=%q stderr=%q", code, out, errOut)
		}
		if strings.Contains(out, "would remove "+live) {
			t.Fatalf("the preview promises removal of the live-core copy gc --yes keeps: %q", out)
		}
		if !strings.Contains(out, live+": kept: live Herdr Core control socket") {
			t.Fatalf("stdout=%q; want the kept line in the preview", out)
		}
	})
	t.Run("unregistered", func(t *testing.T) {
		f := gcEmptyFixture(t)
		f.writeRoster(t, copiesRosterRow("worker", "p-worker"))
		base := newLiveCoreRoot(t)
		f.env["SOHO_COPIES_DIR"] = base
		live := filepath.Join(base, "soho-mutation-live")
		if err := os.MkdirAll(live, 0o700); err != nil {
			t.Fatal(err)
		}
		writeFileAt(t, filepath.Join(live, "a.txt"), "0123456789", platform.Now().Add(-3*time.Hour))
		writeTestOriginMarker(t, live, gitCommonDirOf(t, f.repo, f.env), f.repo)
		makeLiveCoreSocket(t, live, true)
		code, out, errOut := f.run(t, f.env, "gc")
		if code != 0 {
			t.Fatalf("code=%d out=%q stderr=%q", code, out, errOut)
		}
		if !strings.Contains(out, live+": kept: live Herdr Core control socket") {
			t.Fatalf("stdout=%q; want the kept line for the live unregistered copy", out)
		}
	})
}

// TestCopiesLiveCoreReleasePreflightReportsKeep is F4 on the release
// preflight: the read-only preflight prints the same kept line the removal
// phase prints, so the run emits it twice.
func TestCopiesLiveCoreReleasePreflightReportsKeep(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("the fixture binds a unix socket under /tmp; the Windows run needs a native path short enough for sun_path")
	}
	f, _, _, _ := newOwnedLiveCoreFixture(t, true)
	code, out, errOut := f.run(t, f.env, "release", "worker")
	if code != 0 {
		t.Fatalf("code=%d out=%q stderr=%q", code, out, errOut)
	}
	if got := strings.Count(errOut, "kept: live Herdr Core control socket"); got != 2 {
		t.Fatalf("the live-core kept line appears %d times in stderr=%q; want 2: preflight and removal phase", got, errOut)
	}
}

// TestCopiesLiveCoreCopiesReleaseSecondPhaseKeepsCopy is F5 on copies
// release: a core started after the first check but before the phase-two
// removal keeps the copy, left at its discard name.
func TestCopiesLiveCoreCopiesReleaseSecondPhaseKeepsCopy(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("the fixture binds a unix socket under /tmp; the Windows run needs a native path short enough for sun_path")
	}
	f, host, _, _ := newOwnedLiveCoreFixture(t, false)
	original := copiesReleaseDrop
	var discard string
	copiesReleaseDrop = func(sd string, removed map[string]bool) error {
		entries, err := os.ReadDir(filepath.Dir(host))
		if err != nil {
			return err
		}
		for _, entry := range entries {
			if strings.HasPrefix(entry.Name(), "host.soho-gc-") {
				discard = filepath.Join(filepath.Dir(host), entry.Name())
				stale := filepath.Join(append([]string{discard}, liveCoreSocketRel...)...)
				if err := os.Remove(stale); err != nil && !os.IsNotExist(err) {
					return err
				}
				makeLiveCoreSocket(t, discard, true)
				break
			}
		}
		if discard == "" {
			t.Fatal("the discard was not created")
		}
		return original(sd, removed)
	}
	t.Cleanup(func() { copiesReleaseDrop = original })
	f.env["SOHO_AGENT"] = "worker"
	code, out, errOut := f.run(t, f.env, "copies", "release", host)
	if code != 0 {
		t.Fatalf("code=%d out=%q stderr=%q", code, out, errOut)
	}
	if discard == "" {
		t.Fatal("the second-phase probe did not create a discard")
	}
	if _, err := os.Stat(discard); err != nil {
		t.Fatalf("a core started between the first check and removal was deleted: %v (stderr=%q)", err, errOut)
	}
	if !strings.Contains(errOut, host+": kept: live Herdr Core control socket") {
		t.Fatalf("stderr=%q; want the kept line for the second-phase core", errOut)
	}
	if !strings.Contains(errOut, "the copy stays at "+discard) {
		t.Fatalf("stderr=%q; want the discard location named", errOut)
	}
}

// TestCopiesLiveCoreGcIdleSecondPhaseKeepsCopy is F5 on the gc idle-owner
// path: a core started in the discard window (after the first check, during
// the registry section) keeps the copy, left at its discard, and the
// removal never runs. The control arm starts no listener in the window and
// the copy is removed as before.
func TestCopiesLiveCoreGcIdleSecondPhaseKeepsCopy(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("the fixture binds a unix socket under /tmp; the Windows run needs a native path short enough for sun_path")
	}
	t.Run("core starts in the window", func(t *testing.T) {
		g, host, _, _ := newIdleLiveCoreFixture(t, false)
		originalSection := gcIdleSectionHook
		originalRemove := removeCopyHook
		var removed []string
		gcIdleSectionHook = func(path string) {
			if path != host {
				return
			}
			stale := filepath.Join(append([]string{host}, liveCoreSocketRel...)...)
			if err := os.Remove(stale); err != nil && !os.IsNotExist(err) {
				t.Fatal(err)
			}
			makeLiveCoreSocket(t, host, true)
		}
		removeCopyHook = func(path string) { removed = append(removed, path) }
		t.Cleanup(func() {
			gcIdleSectionHook = originalSection
			removeCopyHook = originalRemove
		})
		code, out, errOut := g.f.run(t, g.f.env, "gc", "--yes")
		if code != 0 {
			t.Fatalf("code=%d out=%q stderr=%q", code, out, errOut)
		}
		entries, err := os.ReadDir(filepath.Dir(host))
		if err != nil {
			t.Fatal(err)
		}
		var discard string
		for _, entry := range entries {
			if strings.HasPrefix(entry.Name(), "host.soho-gc-") {
				discard = filepath.Join(filepath.Dir(host), entry.Name())
			}
		}
		if discard == "" {
			t.Fatalf("no discard beside the copy; base entries: see out=%q stderr=%q", out, errOut)
		}
		if _, err := os.Stat(filepath.Join(discard, liveCoreSocketRel[0])); err != nil {
			t.Fatalf("the copy kept in the discard window was deleted: %v (stderr=%q)", err, errOut)
		}
		for _, path := range removed {
			if strings.Contains(path, ".soho-gc-") {
				t.Fatalf("the removal ran for the live-core discard %s", path)
			}
		}
		if !strings.Contains(out, discard+" (live Herdr Core control socket") && !strings.Contains(errOut, "live Herdr Core control socket") {
			t.Fatalf("out=%q stderr=%q; want the kept line naming the live core", out, errOut)
		}
	})
	t.Run("control: no core in the window", func(t *testing.T) {
		g, host, _, _ := newIdleLiveCoreFixture(t, false)
		originalSection := gcIdleSectionHook
		gcIdleSectionHook = func(path string) {
			if path != host {
				return
			}
			stale := filepath.Join(append([]string{host}, liveCoreSocketRel...)...)
			if err := os.Remove(stale); err != nil && !os.IsNotExist(err) {
				t.Fatal(err)
			}
			socketPath := filepath.Join(append([]string{host}, liveCoreSocketRel...)...)
			if err := os.WriteFile(socketPath, []byte{}, 0o600); err != nil {
				t.Fatal(err)
			}
		}
		t.Cleanup(func() { gcIdleSectionHook = originalSection })
		code, out, errOut := g.f.run(t, g.f.env, "gc", "--yes")
		if code != 0 {
			t.Fatalf("code=%d out=%q stderr=%q", code, out, errOut)
		}
		if strings.Contains(errOut, "live Herdr Core") {
			t.Fatalf("a stale socket in the window blocked the removal: stderr=%q", errOut)
		}
		if _, err := os.Stat(host); !os.IsNotExist(err) {
			t.Fatalf("the copy was not removed: %v (out=%q)", err, out)
		}
	})
}

// TestCopiesLiveCoreStopCommandQuotesHome is F6: the printed stop command
// keeps the fake home one POSIX shell word.
func TestCopiesLiveCoreStopCommandQuotesHome(t *testing.T) {
	// No socket is opened here, so the root needs no short /tmp path.
	copyRoot := filepath.Join(t.TempDir(), "with space")
	if err := os.MkdirAll(copyRoot, 0o700); err != nil {
		t.Fatal(err)
	}
	socket := filepath.Join(copyRoot, ".tmp", "e2e", "home", ".local", "state", "herdr-core", "default", "default.sock")
	got := liveHerdrCoreKept(copyRoot, socket)
	home := filepath.Join(copyRoot, ".tmp", "e2e", "home")
	want := "env -i HOME=" + reopenShellQuote(home) + " PATH=/usr/bin:/bin:/usr/sbin:/sbin hc server stop"
	if !strings.Contains(got, want) {
		t.Fatalf("the stop command does not preserve the home as one shell word: %q; want substring %q", got, want)
	}
	if strings.Contains(got, "HOME="+home+" ") {
		t.Fatalf("the home is unquoted in %q", got)
	}
}

// --- SOH-865 slice 2: the public nested-registration windows. A removal
// path claims its copy (and, when it renames the tree, the discard itself)
// under the registry lock before its last nested check; every registration
// inside the claim fails (core.UpsertCopies) and the refusal is recorded,
// so the removal's last gate keeps the parent instead of deleting the
// child with its live core. The four tests below are the reviewer's public
// probes (release, gc idle, copies release phase two and the drop window)
// copied in with the refusal asserted; the remaining tests cover the claim
// lifecycle: staleness, the outside-parent control and the clear after a
// finished removal.

// newRegistrationFixtureDir makes a directory under the short live-core
// root for a registration-side test.
func newRegistrationFixtureDir(t *testing.T, base, name string) string {
	t.Helper()
	dir := filepath.Join(base, name)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	return dir
}

// TestCopiesLiveCoreRegistrationReleaseWindowRefusedKeepsParent is the
// release probe: a child registered through public copies add after the
// run's nested check and inside the removal window is refused (exit 2, the
// claim's line), the removal is abandoned, and the child with its live
// core stays.
func TestCopiesLiveCoreRegistrationReleaseWindowRefusedKeepsParent(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("the fixture binds a unix socket under /tmp; the Windows run needs a native path short enough for sun_path")
	}
	f, host, spare, _ := newOwnedLiveCoreFixture(t, false)
	child := filepath.Join(host, "n")
	hooked := false
	addCode := -1
	original := removeCopyHook
	removeCopyHook = func(path string) {
		if path != host || hooked {
			return
		}
		hooked = true
		if err := os.MkdirAll(child, 0o700); err != nil {
			t.Fatal(err)
		}
		makeLiveCoreSocket(t, child, true)
		ctx := core.LoadConfig(f.env, f.cwd)
		addCode = copiesAdd([]string{child}, &ctx, f.env, f.cwd)
	}
	t.Cleanup(func() { removeCopyHook = original })
	f.env["SOHO_AGENT"] = "worker"
	code, out, errOut := f.run(t, f.env, "release", "worker")
	if code != 0 {
		t.Fatalf("release failed: code=%d out=%q stderr=%q", code, out, errOut)
	}
	if !hooked {
		t.Fatal("the public registration hook did not run")
	}
	if addCode != 2 {
		t.Fatalf("copies add inside the removal window returned %d; want 2: the claim refuses it (stderr=%q)", addCode, errOut)
	}
	if !strings.Contains(errOut, "copies add: refusing") || !strings.Contains(errOut, "is being removed") {
		t.Fatalf("stderr=%q; want the copies add refusal line naming the claim", errOut)
	}
	if !strings.Contains(errOut, "kept") || !strings.Contains(errOut, child) {
		t.Fatalf("stderr=%q; want the gate's kept line naming the refused registration %s", errOut, child)
	}
	if _, err := os.Stat(child); err != nil {
		t.Fatalf("the child registered through copies add during release was removed: %v (stderr=%q)", err, errOut)
	}
	if _, err := os.Stat(host); err != nil {
		t.Fatalf("the parent kept for the refused registration was removed: %v", err)
	}
	conn, err := net.DialTimeout("unix", liveHerdrCoreSocket(child), 100*time.Millisecond)
	if err != nil {
		t.Fatalf("the child's listener stopped answering: %v", err)
	}
	_ = conn.Close()
	if _, err := os.Stat(spare); !os.IsNotExist(err) {
		t.Fatalf("the unrelated copy stayed: %v", err)
	}
	rows := f.copiesRows(t)
	if len(rows) != 1 || rows[0].Path != host {
		t.Fatalf("registry rows=%#v; want only the kept parent's line", rows)
	}
	claims, refusals, err := core.ReadCopiesRemoving(f.stateDir(t))
	if err != nil || len(claims) != 0 || len(refusals) != 0 {
		t.Fatalf("claims=%#v refusals=%#v err=%v; want the abandoned removal's claim cleared", claims, refusals, err)
	}
}

// TestCopiesLiveCoreRegistrationGcIdleWindowRefusedKeepsDiscard is the
// gc idle-owner probe: a child registered through public copies add inside
// the discard window (after the rename, before the recursive removal) is
// refused, and the discard with the child and its live core stays.
func TestCopiesLiveCoreRegistrationGcIdleWindowRefusedKeepsDiscard(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("the fixture binds a unix socket under /tmp; the Windows run needs a native path short enough for sun_path")
	}
	g, _, _, _ := newIdleLiveCoreFixture(t, false)
	var discard, child string
	hooked := false
	addCode := -1
	original := removeCopyHook
	removeCopyHook = func(path string) {
		if !strings.Contains(path, ".soho-gc-") || hooked {
			return
		}
		hooked = true
		discard = path
		child = filepath.Join(path, "n")
		if err := os.MkdirAll(child, 0o700); err != nil {
			t.Fatal(err)
		}
		makeLiveCoreSocket(t, child, true)
		ctx := core.LoadConfig(g.f.env, g.f.cwd)
		addCode = copiesAdd([]string{child}, &ctx, g.f.env, g.f.cwd)
	}
	t.Cleanup(func() { removeCopyHook = original })
	code, out, errOut := g.f.run(t, g.f.env, "gc", "--yes")
	if code != 0 {
		t.Fatalf("gc failed: code=%d out=%q stderr=%q", code, out, errOut)
	}
	if !hooked {
		t.Fatal("the gc idle probe did not reach the discard")
	}
	if addCode != 2 {
		t.Fatalf("copies add inside the gc idle discard window returned %d; want 2: the discard's claim refuses it (stderr=%q)", addCode, errOut)
	}
	if !strings.Contains(errOut, "copies add: refusing") || !strings.Contains(errOut, "is being removed") {
		t.Fatalf("stderr=%q; want the copies add refusal line naming the claim", errOut)
	}
	if !strings.Contains(out, discard) || !strings.Contains(out, "kept") {
		t.Fatalf("out=%q; want the kept line naming the discard %s", out, discard)
	}
	if _, err := os.Stat(child); err != nil {
		t.Fatalf("the child registered through copies add in the gc idle window was removed: %v (out=%q)", err, out)
	}
	if _, err := os.Stat(discard); err != nil {
		t.Fatalf("the discard kept for the refused registration was removed: %v", err)
	}
	conn, err := net.DialTimeout("unix", liveHerdrCoreSocket(child), 100*time.Millisecond)
	if err != nil {
		t.Fatalf("the child's listener stopped answering: %v", err)
	}
	_ = conn.Close()
	claims, refusals, err := core.ReadCopiesRemoving(g.f.stateDir(t))
	if err != nil || len(claims) != 0 || len(refusals) != 0 {
		t.Fatalf("claims=%#v refusals=%#v err=%v; want the abandoned removal's claims cleared", claims, refusals, err)
	}
}

// TestCopiesLiveCoreRegistrationCopiesReleaseWindowRefusedKeepsDiscard is
// the copies release phase-two probe: a discard-spelled child registered
// through public copies add after the phase-one check is refused, and the
// copy stays at its discard with the child and its live core.
func TestCopiesLiveCoreRegistrationCopiesReleaseWindowRefusedKeepsDiscard(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("the fixture binds a unix socket under /tmp; the Windows run needs a native path short enough for sun_path")
	}
	f := newCopiesFixture(t, []fakecli.Rule{{Argv: []string{"agent", "get", "worker"}, Stdout: agentIdleJSON}})
	f.writeRoster(t, copiesRosterRow("worker", "p-worker"))
	addReleaseReport(t, f.stateDir(t), "worker", false)
	base := newLiveCoreRoot(t)
	host := filepath.Join(base, "host")
	if err := os.MkdirAll(host, 0o700); err != nil {
		t.Fatal(err)
	}
	f.writeCopies(t, []core.CopyRow{{Path: host, Owner: "worker", Pane: "p-worker", Created: "2020-01-01T00:00:00Z", Source: "-", Origin: "mutation-copy"}})
	var discard, child string
	hooked := false
	addCode := -1
	original := removeCopyHook
	removeCopyHook = func(path string) {
		if !strings.Contains(path, ".soho-gc-") || hooked {
			return
		}
		hooked = true
		discard = path
		child = filepath.Join(path, "n")
		if err := os.MkdirAll(child, 0o700); err != nil {
			t.Fatal(err)
		}
		makeLiveCoreSocket(t, child, true)
		ctx := core.LoadConfig(f.env, f.cwd)
		addCode = copiesAdd([]string{child}, &ctx, f.env, f.cwd)
	}
	t.Cleanup(func() { removeCopyHook = original })
	f.env["SOHO_AGENT"] = "worker"
	code, out, errOut := f.run(t, f.env, "copies", "release", host)
	if code != 0 {
		t.Fatalf("copies release failed: code=%d out=%q stderr=%q", code, out, errOut)
	}
	if !hooked {
		t.Fatal("the phase-two probe did not reach the discard")
	}
	if addCode != 2 {
		t.Fatalf("copies add inside the phase-two window returned %d; want 2: the discard's claim refuses it (stderr=%q)", addCode, errOut)
	}
	if !strings.Contains(errOut, "copies add: refusing") || !strings.Contains(errOut, "is being removed") {
		t.Fatalf("stderr=%q; want the copies add refusal line naming the claim", errOut)
	}
	if !strings.Contains(errOut, "the copy stays at "+discard) {
		t.Fatalf("stderr=%q; want the kept line naming the discard %s", errOut, discard)
	}
	if _, err := os.Stat(child); err != nil {
		t.Fatalf("the discard-spelled child registered through copies add was removed: %v (stderr=%q)", err, errOut)
	}
	if _, err := os.Stat(discard); err != nil {
		t.Fatalf("the discard kept for the refused registration was removed: %v", err)
	}
	conn, err := net.DialTimeout("unix", liveHerdrCoreSocket(child), 100*time.Millisecond)
	if err != nil {
		t.Fatalf("the child's listener stopped answering: %v", err)
	}
	_ = conn.Close()
	claims, refusals, err := core.ReadCopiesRemoving(f.stateDir(t))
	if err != nil || len(claims) != 0 || len(refusals) != 0 {
		t.Fatalf("claims=%#v refusals=%#v err=%v; want the abandoned removal's claims cleared", claims, refusals, err)
	}
}

// TestCopiesLiveCoreRegistrationCopiesReleaseDropWindowRefusedKeepsChild
// is the drop-window arm of the same probe: the phase-one registry section
// holds the registry lock, so a registration inside it cannot reach the
// claim check at all — it fails on the lock instead, and the run refuses
// rather than removing the tree: the child stays, unregistered.
func TestCopiesLiveCoreRegistrationCopiesReleaseDropWindowRefusedKeepsChild(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("the fixture binds a unix socket under /tmp; the Windows run needs a native path short enough for sun_path")
	}
	f := newCopiesFixture(t, []fakecli.Rule{{Argv: []string{"agent", "get", "worker"}, Stdout: agentIdleJSON}})
	f.writeRoster(t, copiesRosterRow("worker", "p-worker"))
	addReleaseReport(t, f.stateDir(t), "worker", false)
	base := newLiveCoreRoot(t)
	host := filepath.Join(base, "host")
	if err := os.MkdirAll(host, 0o700); err != nil {
		t.Fatal(err)
	}
	f.writeCopies(t, []core.CopyRow{{Path: host, Owner: "worker", Pane: "p-worker", Created: "2020-01-01T00:00:00Z", Source: "-", Origin: "mutation-copy"}})
	oldTimeout := core.CopiesLockTimeout
	core.CopiesLockTimeout = 300 * time.Millisecond
	t.Cleanup(func() { core.CopiesLockTimeout = oldTimeout })
	var discard, child string
	hooked := false
	original := copiesReleaseDrop
	copiesReleaseDrop = func(sd string, removed map[string]bool) error {
		entries, err := os.ReadDir(filepath.Dir(host))
		if err != nil {
			return err
		}
		for _, entry := range entries {
			if !strings.HasPrefix(entry.Name(), "host.soho-gc-") {
				continue
			}
			discard = filepath.Join(filepath.Dir(host), entry.Name())
			child = filepath.Join(discard, "n")
			if err := os.MkdirAll(child, 0o700); err != nil {
				return err
			}
			makeLiveCoreSocket(t, child, true)
			// The registration panics the run through the lock refusal
			// (DieFriction), so the probe marks the window before it.
			hooked = true
			ctx := core.LoadConfig(f.env, f.cwd)
			copiesAdd([]string{child}, &ctx, f.env, f.cwd)
			break
		}
		if !hooked {
			t.Fatal("the drop-window probe did not reach the discard")
		}
		return original(sd, removed)
	}
	t.Cleanup(func() { copiesReleaseDrop = original })
	f.env["SOHO_AGENT"] = "worker"
	code, out, errOut := f.run(t, f.env, "copies", "release", host)
	if !hooked {
		t.Fatalf("the drop-window probe did not reach the discard: code=%d out=%q stderr=%q", code, out, errOut)
	}
	if code == 0 {
		t.Fatalf("the registration inside the locked section succeeded; want the run to refuse: out=%q stderr=%q", out, errOut)
	}
	if _, err := os.Stat(child); err != nil {
		t.Fatalf("the child created in the drop window was removed: %v (code=%d stderr=%q)", err, code, errOut)
	}
	for _, row := range f.copiesRows(t) {
		if row.Path == child {
			t.Fatalf("the registration inside the locked section reached the registry: %#v", row)
		}
	}
}

// TestCopiesLiveCoreRegistrationOutsideRemovingParentUnaffected is the
// scope control: the claim refuses only what sits inside the claimed copy
// — a registration of a sibling copy succeeds while the parent is claimed.
func TestCopiesLiveCoreRegistrationOutsideRemovingParentUnaffected(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("the fixture binds a unix socket under /tmp; the Windows run needs a native path short enough for sun_path")
	}
	f := newCopiesFixture(t, nil)
	base := newLiveCoreRoot(t)
	claimed := newRegistrationFixtureDir(t, base, "claimed")
	sibling := newRegistrationFixtureDir(t, base, "sibling")
	insideClaimed := newRegistrationFixtureDir(t, claimed, "n")
	insideSibling := newRegistrationFixtureDir(t, sibling, "n")
	sd := f.stateDir(t)
	if err := core.ClaimCopiesRemoving(sd, claimed, os.Getpid(), ""); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = core.ClearCopiesRemoving(sd, claimed) })
	if code, out, errOut := f.run(t, f.env, "copies", "add", insideClaimed); code != 2 {
		t.Fatalf("copies add inside the claimed copy returned %d; want 2: out=%q stderr=%q", code, out, errOut)
	}
	if code, out, errOut := f.run(t, f.env, "copies", "add", insideSibling); code != 0 {
		t.Fatalf("copies add outside the claimed copy returned %d; want 0: out=%q stderr=%q", code, out, errOut)
	}
	rows := f.copiesRows(t)
	if len(rows) != 1 || rows[0].Path != insideSibling {
		t.Fatalf("registry rows=%#v; want only the sibling's line", rows)
	}
}

// TestCopiesLiveCoreRegistrationStaleClaimDoesNotBlock covers the claim's
// expiry: a claim whose process is proved gone, or whose pid reads as
// another start (a reused pid), never blocks a registration; the control
// arm keeps a claim of this very process with its real start identity and
// the registration is refused.
func TestCopiesLiveCoreRegistrationStaleClaimDoesNotBlock(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("the fixture binds a unix socket under /tmp; the Windows run needs a native path short enough for sun_path")
	}
	f := newCopiesFixture(t, nil)
	base := newLiveCoreRoot(t)
	claimed := newRegistrationFixtureDir(t, base, "claimed")
	child := newRegistrationFixtureDir(t, claimed, "n")
	sd := f.stateDir(t)
	// A pid the kernel proves gone: a reaped child of this test.
	dead := exec.Command("/bin/sh", "-c", "exit 0")
	if err := dead.Run(); err != nil {
		t.Fatal(err)
	}
	deadPid := dead.Process.Pid
	if err := core.ClaimCopiesRemoving(sd, claimed, deadPid, "test-start-identity"); err != nil {
		t.Fatal(err)
	}
	if code, out, errOut := f.run(t, f.env, "copies", "add", child); code != 0 {
		t.Fatalf("a claim of a gone pid blocked the registration: code=%d out=%q stderr=%q", code, out, errOut)
	}
	// A reused pid: this process, with a start identity it does not have.
	if err := core.ClaimCopiesRemoving(sd, claimed, os.Getpid(), "not-the-real-start"); err != nil {
		t.Fatal(err)
	}
	reusedChild := newRegistrationFixtureDir(t, claimed, "n2")
	if code, out, errOut := f.run(t, f.env, "copies", "add", reusedChild); code != 0 {
		t.Fatalf("a claim of a reused pid blocked the registration: code=%d out=%q stderr=%q", code, out, errOut)
	}
	// The control: this process with its real start identity stays live.
	identity, _, live := platform.ProcStartIdentity(os.Getpid(), platform.Env{})
	if live != platform.ProcRunning || identity == "" {
		t.Skipf("the platform cannot read this process's start identity (live=%d); the staleness control needs it", live)
	}
	if err := core.ClaimCopiesRemoving(sd, claimed, os.Getpid(), identity); err != nil {
		t.Fatal(err)
	}
	liveChild := newRegistrationFixtureDir(t, claimed, "n3")
	if code, out, errOut := f.run(t, f.env, "copies", "add", liveChild); code != 2 {
		t.Fatalf("a claim of this live process returned %d; want 2: out=%q stderr=%q", code, out, errOut)
	}
}

// TestCopiesLiveCoreRegistrationClaimClearedAfterRemoval is the
// lifecycle control: a removal that runs to completion leaves no claim and
// no refusal behind, and the copies it removes go as they did before the
// claim existed.
func TestCopiesLiveCoreRegistrationClaimClearedAfterRemoval(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("the fixture binds a unix socket under /tmp; the Windows run needs a native path short enough for sun_path")
	}
	f, host, spare, _ := newOwnedLiveCoreFixture(t, false)
	code, out, errOut := f.run(t, f.env, "release", "worker")
	if code != 0 {
		t.Fatalf("release failed: code=%d out=%q stderr=%q", code, out, errOut)
	}
	for _, path := range []string{host, spare} {
		if _, err := os.Stat(path); !os.IsNotExist(err) {
			t.Fatalf("%s was not removed: %v", path, err)
		}
	}
	if _, err := os.Stat(core.CopiesRemovingFile(f.stateDir(t))); !os.IsNotExist(err) {
		t.Fatalf("the removing-claims sidecar stayed after a finished removal: %v", err)
	}
	claims, refusals, err := core.ReadCopiesRemoving(f.stateDir(t))
	if err != nil || len(claims) != 0 || len(refusals) != 0 {
		t.Fatalf("claims=%#v refusals=%#v err=%v; want none", claims, refusals, err)
	}
}

// TestCopiesLiveCoreRegistrationMutationCopyRefusedInsideRemovingParent
// is the mutation-copy arm of the registration refusal: the row of a copy
// made inside a claimed parent stays out of the registry, with the same
// not-registered warning every refused registration prints.
func TestCopiesLiveCoreRegistrationMutationCopyRefusedInsideRemovingParent(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("the fixture binds a unix socket under /tmp; the Windows run needs a native path short enough for sun_path")
	}
	f := newCopiesFixture(t, nil)
	f.writeRoster(t, copiesRosterRow("worker", "p-worker"))
	f.env["SOHO_AGENT"] = "worker"
	base := newLiveCoreRoot(t)
	claimed := newRegistrationFixtureDir(t, base, "claimed")
	dest := newRegistrationFixtureDir(t, claimed, "copy")
	sd := f.stateDir(t)
	if err := core.ClaimCopiesRemoving(sd, claimed, os.Getpid(), ""); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = core.ClearCopiesRemoving(sd, claimed) })
	oldErr := platform.Stderr
	var errOut bytes.Buffer
	platform.Stderr = &errOut
	t.Cleanup(func() { platform.Stderr = oldErr })
	worker, pane, _ := registerMutationCopy(f.env, f.cwd, filepath.Join(f.repo, "source"), dest)
	// The refusal keeps the attribution the command would have written on
	// the origin marker: the generic error path returns "-" instead.
	if worker != "worker" || pane != "p-worker" {
		t.Fatalf("registerMutationCopy returned (%q, %q); want the roster owner and pane of the refused copy", worker, pane)
	}
	if !strings.Contains(errOut.String(), "copy not registered") || !strings.Contains(errOut.String(), "is being removed") {
		t.Fatalf("stderr=%q; want the not-registered warning naming the claim", errOut.String())
	}
	for _, row := range f.copiesRows(t) {
		if row.Path == dest {
			t.Fatalf("the copy inside the claimed parent reached the registry: %#v", row)
		}
	}
}
