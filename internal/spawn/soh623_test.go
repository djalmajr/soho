package spawn

// SOH-623 stage a: --jail-read-only carries declared paths into the
// worker jail and records them in the sidecar. The flag is valid only
// with --ai-jail, a relative path resolves against the worker cwd, the
// backend admission stays the only validator, and the sidecar is written
// only after a successful launch and removed by release (through
// RemoveJailReadOnlySidecar, the seam release calls).

import (
	"os"
	"path/filepath"
	"reflect"
	"runtime"
	"strings"
	"testing"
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
