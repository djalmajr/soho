package spawn

// SOH-623 stage a: --jail-read-only carries declared paths into the
// worker jail and records them in the sidecar. The flag is valid only
// with --ai-jail, a relative path resolves against the worker cwd, the
// backend admission stays the only validator, and the sidecar is written
// only after a successful launch and removed by release (through
// RemoveJailReadOnlySidecar, the seam release calls).

import (
	"errors"
	"os"
	"path/filepath"
	"reflect"
	"runtime"
	"strings"
	"testing"

	"github.com/djalmajr/soho/internal/testutil/fakecli"
)

func soh623WriteFile(t *testing.T, path string) {
	t.Helper()
	if err := os.WriteFile(path, []byte("fixture\n"), 0o600); err != nil {
		t.Fatal(err)
	}
}

func soh623SidecarAbsent(t *testing.T, sd, agent string) {
	t.Helper()
	if _, err := os.Lstat(JailReadOnlySidecarPath(sd, agent)); !os.IsNotExist(err) {
		t.Fatalf("sidecar for %s present or unreadable: %v", agent, err)
	}
}

func TestSoh623RefusesJailReadOnlyWithoutAiJail(t *testing.T) {
	f := newJailSpawnFixture(t, "claude")
	f.hc(t)
	gate := filepath.Join(f.cwd, "gate.sh")
	soh623WriteFile(t, gate)
	before := f.rosterBytes()
	conn := newFakeSpawnRPCConn()
	exit, _, stderr, _ := spawnHcExitWithConn(t, f.bin, []string{"worker", "--fresh", "--name", "w1", "--jail-read-only", gate}, f.ctx, f.env, f.cwd, conn)
	if exit == nil || exit.Code != 2 {
		t.Fatalf("exit = %+v, want code 2 (stderr %s)", exit, stderr.String())
	}
	if exit.Msg != "spawn: --jail-read-only requires --ai-jail" {
		t.Fatalf("refusal = %q, want the fixed requires-ai-jail message (stderr %q)", exit.Msg, stderr.String())
	}
	if conn.getConnectCount() != 0 {
		t.Fatalf("a refused read-only request still opened terminal.run: %d connects", conn.getConnectCount())
	}
	if after := f.rosterBytes(); !reflect.DeepEqual(before, after) {
		t.Fatalf("the refusal changed the roster: before %q after %q", before, after)
	}
	soh623SidecarAbsent(t, f.sd, "w1")
}

func TestSoh623JailReadOnlyPathsReachWorkerJailLaunch(t *testing.T) {
	f := newJailSpawnFixture(t, "claude")
	f.hc(t)
	gate := filepath.Join(f.cwd, "gate.sh")
	accept := filepath.Join(f.cwd, "acceptance.txt")
	soh623WriteFile(t, gate)
	soh623WriteFile(t, accept)
	start, _ := captureSpawn(t, f.bin, f.env, f.ctx, f.cwd, []string{
		"worker", "--fresh", "--name", "w1", "--ai-jail", f.session,
		"--jail-read-only", gate,
		"--jail-read-only", "acceptance.txt",
	})
	if start.WorkerJail == nil {
		t.Fatalf("captured start carries no worker jail: %+v", start)
	}
	want := []string{gate, accept}
	if !reflect.DeepEqual(start.WorkerJail.ReadOnlyPaths, want) {
		t.Fatalf("WorkerJailLaunch.ReadOnlyPaths = %q, want the absolute path as given and the relative one resolved against the worker cwd %q", start.WorkerJail.ReadOnlyPaths, want)
	}
}

func TestSoh623JailReadOnlySidecarWrittenAfterSpawn(t *testing.T) {
	f := newJailSpawnFixture(t, "claude")
	f.hc(t)
	gate := filepath.Join(f.cwd, "gate.sh")
	accept := filepath.Join(f.cwd, "acceptance.txt")
	soh623WriteFile(t, gate)
	soh623WriteFile(t, accept)
	captureSpawn(t, f.bin, f.env, f.ctx, f.cwd, []string{
		"worker", "--fresh", "--name", "w1", "--ai-jail", f.session,
		"--jail-read-only", gate,
		"--jail-read-only", "acceptance.txt",
	})
	sidecar := JailReadOnlySidecarPath(f.sd, "w1")
	body, err := os.ReadFile(sidecar)
	if err != nil {
		t.Fatalf("sidecar not written after spawn: %v", err)
	}
	want := gate + "\n" + accept + "\n"
	if string(body) != want {
		t.Fatalf("sidecar = %q, want %q", body, want)
	}
	if runtime.GOOS != "windows" {
		if info, err := os.Lstat(sidecar); err != nil || info.Mode().Perm() != 0o600 {
			t.Fatalf("sidecar mode = %v, want 0600 (%v)", info.Mode(), err)
		}
		if info, err := os.Lstat(filepath.Join(f.sd, "jail-readonly")); err != nil || info.Mode().Perm() != 0o700 {
			t.Fatalf("sidecar directory mode = %v, want 0700 (%v)", info.Mode(), err)
		}
	}
	row := rosterRow(t, f.state, "sX")
	if row[20] != "ai-jail:v1:"+f.session {
		t.Fatalf("stored jail choice = %q, want the unchanged ai-jail:v1: marker", row[20])
	}
}

func TestSoh623JailReadOnlySidecarAbsentWithoutFlag(t *testing.T) {
	f := newJailSpawnFixture(t, "claude")
	f.hc(t)
	// Seed a stale sidecar for the agent name: a jailed spawn without
	// the flag must remove it rather than leave it for a later reopen.
	if err := os.MkdirAll(filepath.Join(f.sd, "jail-readonly"), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(JailReadOnlySidecarPath(f.sd, "w1"), []byte("stale\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	captureSpawn(t, f.bin, f.env, f.ctx, f.cwd, []string{
		"worker", "--fresh", "--name", "w1", "--ai-jail", f.session,
	})
	soh623SidecarAbsent(t, f.sd, "w1")
}

func TestSoh623JailReadOnlySidecarNotWrittenWhenLaunchFails(t *testing.T) {
	f := newJailSpawnFixture(t, "claude")
	f.hc(t)
	gate := filepath.Join(f.cwd, "gate.sh")
	soh623WriteFile(t, gate)
	// EOF after hello: the launch outcome is uncertain and the spawn
	// dies after the jail staging, before any roster row.
	conn := newFakeSpawnRPCConn(rpcHelloSuccess + "\n")
	exit, _, _, _ := spawnHcExitWithConn(t, f.bin, []string{
		"worker", "--fresh", "--name", "w1", "--ai-jail", f.session,
		"--jail-read-only", gate,
	}, f.ctx, f.env, f.cwd, conn)
	if exit == nil || exit.Code != 4 {
		t.Fatalf("exit = %+v, want code 4", exit)
	}
	if !strings.Contains(exit.Msg, "outcome is uncertain") {
		t.Fatalf("refusal = %q, want the uncertain-outcome refusal", exit.Msg)
	}
	soh623SidecarAbsent(t, f.sd, "w1")
}

func TestSoh623JailReadOnlyOutsideWorkerCwdRefusedAtPreflight(t *testing.T) {
	f := newJailSpawnFixture(t, "claude")
	f.hc(t)
	outside := filepath.Join(filepath.Dir(f.cwd), "outside.txt")
	soh623WriteFile(t, outside)
	before := f.rosterBytes()
	conn := newFakeSpawnRPCConn()
	exit, _, stderr, _ := spawnHcExitWithConn(t, f.bin, []string{
		"worker", "--fresh", "--name", "w1", "--ai-jail", f.session,
		"--jail-read-only", outside,
	}, f.ctx, f.env, f.cwd, conn)
	if exit == nil || exit.Code != 2 {
		t.Fatalf("exit = %+v, want code 2 (stderr %s)", exit, stderr.String())
	}
	if exit.Msg != "spawn: worker jail launch is invalid" {
		t.Fatalf("refusal = %q, want the backend invalid-launch refusal (stderr %q)", exit.Msg, stderr.String())
	}
	if conn.getConnectCount() != 0 {
		t.Fatalf("a backend-refused read-only path still opened terminal.run: %d connects", conn.getConnectCount())
	}
	if after := f.rosterBytes(); !reflect.DeepEqual(before, after) {
		t.Fatalf("the refusal changed the roster: before %q after %q", before, after)
	}
	soh623SidecarAbsent(t, f.sd, "w1")
}

func TestSoh623StageWorkerJailCarriesResolvedReadOnlyPaths(t *testing.T) {
	root := t.TempDir()
	sd := filepath.Join(root, "sX")
	if err := os.MkdirAll(sd, 0o700); err != nil {
		t.Fatal(err)
	}
	workerCwd := filepath.Join(root, "wt")
	abs := filepath.Join(root, "wt", "gate.sh")
	o := spawnOptions{
		aiJail:       filepath.Join(root, "session"),
		registryDir:  sd,
		name:         "w1",
		cwd:          workerCwd,
		jailReadOnly: []string{abs, "acceptance.txt"},
	}
	spec := stageWorkerJail(&o)
	if spec == nil {
		t.Fatal("staging returned no spec")
	}
	want := []string{abs, filepath.Join(workerCwd, "acceptance.txt")}
	if !reflect.DeepEqual(spec.ReadOnlyPaths, want) {
		t.Fatalf("staged ReadOnlyPaths = %q, want %q", spec.ReadOnlyPaths, want)
	}
}

func TestSoh623JailReadOnlySidecarWriterAndReleaseRemoval(t *testing.T) {
	root := t.TempDir()
	sd := filepath.Join(root, "sX")
	if err := os.MkdirAll(sd, 0o700); err != nil {
		t.Fatal(err)
	}
	workerCwd := filepath.Join(root, "wt")
	abs := filepath.Join(root, "wt", "gate.sh")
	o := spawnOptions{
		aiJail:       filepath.Join(root, "session"),
		name:         "w1",
		cwd:          workerCwd,
		jailReadOnly: []string{abs, "acceptance.txt"},
	}
	if err := writeJailReadOnlySidecar(&o, sd); err != nil {
		t.Fatal(err)
	}
	sidecar := JailReadOnlySidecarPath(sd, "w1")
	if sidecar != filepath.Join(sd, "jail-readonly", "w1.txt") {
		t.Fatalf("sidecar path = %q", sidecar)
	}
	body, err := os.ReadFile(sidecar)
	if err != nil {
		t.Fatal(err)
	}
	want := abs + "\n" + filepath.Join(workerCwd, "acceptance.txt") + "\n"
	if string(body) != want {
		t.Fatalf("sidecar = %q, want %q", body, want)
	}
	RemoveJailReadOnlySidecar(sd, "w1")
	soh623SidecarAbsent(t, sd, "w1")
	// A no-flag write removes a stale file instead of writing one.
	if err := os.WriteFile(sidecar, []byte("stale\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	o.jailReadOnly = nil
	if err := writeJailReadOnlySidecar(&o, sd); err != nil {
		t.Fatal(err)
	}
	soh623SidecarAbsent(t, sd, "w1")
}

// SOH-623 stage c F1: the sidecar path, remover, writer and reader all
// apply the writer's name bound. An unbounded name names no file, so a
// traversal name deletes and writes nothing outside the sidecar
// directory.
func TestSoh623SidecarTraversalNameDoesNothing(t *testing.T) {
	root := t.TempDir()
	sd := filepath.Join(root, "state")
	if err := os.MkdirAll(sd, 0o700); err != nil {
		t.Fatal(err)
	}
	victim := filepath.Join(sd, "victim.txt")
	victim2 := filepath.Join(root, "victim2.txt")
	if err := os.WriteFile(victim, []byte("keep-one\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(victim2, []byte("keep-two\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{"../victim", "../../victim2", "..", ".", "", "a/b"} {
		if got := JailReadOnlySidecarPath(sd, name); got != "" {
			t.Fatalf("JailReadOnlySidecarPath(%q) = %q, want empty for an unbounded name", name, got)
		}
		RemoveJailReadOnlySidecar(sd, name)
	}
	for path, want := range map[string]string{victim: "keep-one\n", victim2: "keep-two\n"} {
		body, err := os.ReadFile(path)
		if err != nil || string(body) != want {
			t.Fatalf("traversal removal touched %s: body=%q err=%v, want %q", path, body, err, want)
		}
	}
	// The writer keeps its bound: a traversal name writes nothing and
	// reports no error (the spawn gate refuses such a name earlier).
	o := spawnOptions{
		aiJail:       filepath.Join(root, "session"),
		name:         "../victim",
		cwd:          filepath.Join(root, "wt"),
		jailReadOnly: []string{filepath.Join(root, "wt", "gate.sh")},
	}
	if err := writeJailReadOnlySidecar(&o, sd); err != nil {
		t.Fatalf("bounded writer returned %v, want nil", err)
	}
	if body, err := os.ReadFile(victim); err != nil || string(body) != "keep-one\n" {
		t.Fatalf("bounded writer touched %s: body=%q err=%v", victim, body, err)
	}
	if got := JailReadOnlySidecarPath("", "w1"); got != "" {
		t.Fatalf("JailReadOnlySidecarPath with an empty state dir = %q, want empty (never a relative join)", got)
	}
	// A bounded name still names the plain sidecar file.
	if got, want := JailReadOnlySidecarPath(sd, "w1"), filepath.Join(sd, "jail-readonly", "w1.txt"); got != want {
		t.Fatalf("JailReadOnlySidecarPath(w1) = %q, want %q", got, want)
	}
}

// SOH-623 stage c: the reader reopen replays from. Missing is no set;
// a present set comes back in file order; an unreadable, non-absolute
// or oversized sidecar is the one fixed error.
func TestSoh623ReadJailReadOnlySidecar(t *testing.T) {
	root := t.TempDir()
	sd := filepath.Join(root, "state")
	sidecar := filepath.Join(sd, "jail-readonly", "w1.txt")
	if paths, err := ReadJailReadOnlySidecar(sd, "w1"); err != nil || paths != nil {
		t.Fatalf("missing sidecar = %v, %v; want nil, nil", paths, err)
	}
	seed := func(body string) {
		t.Helper()
		if err := os.MkdirAll(filepath.Dir(sidecar), 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(sidecar, []byte(body), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	gate := filepath.Join(root, "wt", "gate.sh")
	accept := filepath.Join(root, "wt", "acceptance.txt")
	seed(gate + "\n" + accept + "\n")
	paths, err := ReadJailReadOnlySidecar(sd, "w1")
	if err != nil || !reflect.DeepEqual(paths, []string{gate, accept}) {
		t.Fatalf("recorded set = %q, %v; want file order %q", paths, err, []string{gate, accept})
	}
	seed("relative/gate.sh\n")
	if _, err := ReadJailReadOnlySidecar(sd, "w1"); !errors.Is(err, errInvalidJailReadOnlySidecar) {
		t.Fatalf("non-absolute line error = %v, want the fixed sidecar error", err)
	}
	seed(gate + "\n\n")
	if _, err := ReadJailReadOnlySidecar(sd, "w1"); !errors.Is(err, errInvalidJailReadOnlySidecar) {
		t.Fatalf("blank line error = %v, want the fixed sidecar error", err)
	}
	many := make([]string, 0, 257)
	for i := 0; i < 257; i++ {
		many = append(many, filepath.Join(root, "wt", "f"+strings.Repeat("x", i)+".txt"))
	}
	seed(strings.Join(many, "\n") + "\n")
	if _, err := ReadJailReadOnlySidecar(sd, "w1"); !errors.Is(err, errInvalidJailReadOnlySidecar) {
		t.Fatalf("257 lines error = %v, want the fixed sidecar error", err)
	}
	seed(strings.Join(many[:256], "\n") + "\n")
	if paths, err := ReadJailReadOnlySidecar(sd, "w1"); err != nil || len(paths) != 256 {
		t.Fatalf("256 lines = %d paths, %v; want the boundary set accepted", len(paths), err)
	}
	// Unreadable: a directory stands where the sidecar file belongs.
	if err := os.Remove(sidecar); err != nil {
		t.Fatal(err)
	}
	if err := os.Mkdir(sidecar, 0o700); err != nil {
		t.Fatal(err)
	}
	if _, err := ReadJailReadOnlySidecar(sd, "w1"); !errors.Is(err, errInvalidJailReadOnlySidecar) {
		t.Fatalf("directory sidecar error = %v, want the fixed sidecar error", err)
	}
	// An unbounded name is refused, never read through a traversal.
	if _, err := ReadJailReadOnlySidecar(sd, "../w1"); !errors.Is(err, errInvalidJailReadOnlySidecar) {
		t.Fatalf("traversal name error = %v, want the fixed sidecar error", err)
	}
}

func soh623SeedStaleSidecar(t *testing.T, sd, agent string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Join(sd, "jail-readonly"), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(JailReadOnlySidecarPath(sd, agent), []byte("/stale/gate.sh\n"), 0o600); err != nil {
		t.Fatal(err)
	}
}

// SOH-623 stage c F2: a stale sidecar does not survive a failed launch.
// The uncertain-outcome spawn dies after staging, before any roster
// row; the pre-launch removal has already cleared the stale set.
func TestSoh623StaleSidecarRemovedBeforeFailedLaunch(t *testing.T) {
	f := newJailSpawnFixture(t, "claude")
	f.hc(t)
	gate := filepath.Join(f.cwd, "gate.sh")
	soh623WriteFile(t, gate)
	soh623SeedStaleSidecar(t, f.sd, "w1")
	conn := newFakeSpawnRPCConn(rpcHelloSuccess + "\n")
	exit, _, _, _ := spawnHcExitWithConn(t, f.bin, []string{
		"worker", "--fresh", "--name", "w1", "--ai-jail", f.session,
		"--jail-read-only", gate,
	}, f.ctx, f.env, f.cwd, conn)
	if exit == nil || exit.Code != 4 {
		t.Fatalf("exit = %+v, want code 4 for the uncertain launch", exit)
	}
	soh623SidecarAbsent(t, f.sd, "w1")
}

// SOH-623 stage c F2: a stale sidecar does not survive a successful
// unjailed spawn for the same name either.
func TestSoh623StaleSidecarRemovedByUnjailedSpawn(t *testing.T) {
	f := newJailSpawnFixture(t, "claude")
	f.hc(t)
	soh623SeedStaleSidecar(t, f.sd, "w1")
	captureSpawn(t, f.bin, f.env, f.ctx, f.cwd, []string{
		"worker", "--fresh", "--name", "w1",
	})
	soh623SidecarAbsent(t, f.sd, "w1")
}

// SOH-623 stage c F3: a sidecar write failure after a successful
// jailed launch with a non-empty set fails closed — the just-launched
// worker is closed, its roster row retired, and the spawn exits 4
// with the fixed message instead of reporting ready. The failure is
// forced with `jail-readonly` as a regular file, so the writer's
// directory check refuses.
func TestSoh623SidecarWriteFailureClosesLaunchedWorker(t *testing.T) {
	f := newJailSpawnFixture(t, "claude")
	rules := append(hcFixtureRules(),
		fakecli.Rule{Argv: []string{"get", "t7", "--json"}, Call: 1, Stdout: managedCoreRecord("t7", "w1", "claude", "idle")},
		fakecli.Rule{Argv: []string{"get", "t7", "--json"}, Call: 2, Stdout: managedCoreRecord("t7", "w1", "claude", "idle")},
		fakecli.Rule{Argv: []string{"get", "t7", "--json"}, Call: 3, Stdout: managedCoreRecord("t7", "w1", "claude", "idle")},
		fakecli.Rule{Argv: []string{"kill", "t7", "--json"}, Stdout: `{"address":"t7","state":"finished"}`},
		fakecli.Rule{Argv: []string{"rm", "t7", "--json"}, Stdout: `{"removed":"t7"}`},
	)
	if _, err := fakecli.Install(t, f.bin, "hc", rules); err != nil {
		t.Fatal(err)
	}
	gate := filepath.Join(f.cwd, "gate.sh")
	soh623WriteFile(t, gate)
	if err := os.WriteFile(filepath.Join(f.sd, "jail-readonly"), []byte("not a directory\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	conn := newFakeSpawnRPCConn(rpcHelloSuccess + "\n" + rpcRunSuccess + "\n")
	seedWorkerExitReceipt(t, conn)
	exit, out, _, calls := spawnHcExitWithConn(t, f.bin, []string{
		"worker", "--fresh", "--name", "w1", "--ai-jail", f.session,
		"--jail-read-only", gate,
	}, f.ctx, f.env, f.cwd, conn)
	if exit == nil || exit.Code != 4 {
		t.Fatalf("exit = %+v, want code 4 (stdout %s)", exit, out.String())
	}
	wantMsg := "spawn: worker jail read-only sidecar could not be written; closed the just-launched worker"
	if exit.Msg != wantMsg {
		t.Fatalf("refusal = %q, want the fixed F3 message %q", exit.Msg, wantMsg)
	}
	if strings.Contains(out.String(), `"status": "ready"`) {
		t.Fatalf("a fail-closed spawn reported ready: %s", out.String())
	}
	killed, removed := false, false
	for _, call := range calls {
		if len(call.Argv) >= 2 && call.Argv[0] == "kill" && call.Argv[1] == "t7" {
			killed = true
		}
		if len(call.Argv) >= 2 && call.Argv[0] == "rm" && call.Argv[1] == "t7" {
			removed = true
		}
	}
	if !killed || !removed {
		t.Fatalf("the just-launched worker was not closed: kill=%v rm=%v calls=%v", killed, removed, calls)
	}
	body, err := os.ReadFile(filepath.Join(f.sd, "agents.tsv"))
	if err != nil {
		t.Fatal(err)
	}
	for _, line := range strings.Split(string(body), "\n") {
		if fields := strings.Split(line, "\t"); len(fields) > 0 && fields[0] == "w1" {
			t.Fatalf("the fail-closed spawn left a roster row for w1: %q", line)
		}
	}
}
