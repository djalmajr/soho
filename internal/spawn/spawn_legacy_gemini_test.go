package spawn

import (
	"context"
	"encoding/json"
	"fmt"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"runtime"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/djalmajr/soho/internal/backend"
	"github.com/djalmajr/soho/internal/platform"
	"github.com/djalmajr/soho/internal/testutil/fakecli"
	"github.com/djalmajr/soho/internal/testutil/testenv"
	"github.com/djalmajr/soho/internal/workerexit"
)

func TestPrepareLegacyGeminiLauncherOnlyForNewOwnedPane(t *testing.T) {
	bin := t.TempDir()
	if err := os.WriteFile(filepath.Join(bin, "gemini"), []byte("#!/bin/sh\nexit 0\n"), 0o700); err != nil {
		t.Fatal(err)
	}
	env := platform.Env{"PATH": bin, "HERDR_WORKSPACE_ID": "ws"}
	svc := backend.New(env)
	state := t.TempDir()

	gemini := &spawnOptions{kind: "gemini", registryDir: state}
	paneEnv := env.Clone()
	prepareLegacyGeminiLauncher(gemini, env, paneEnv, svc)
	if gemini.legacyGemini == nil {
		t.Fatal("no launcher prepared for a fresh legacy gemini pane")
	}
	root := paneEnv.Get(workerexit.LegacyGeminiLauncherEnv)
	if root != gemini.legacyGemini.Root || !strings.HasPrefix(paneEnv.Get("PATH"), root+string(os.PathListSeparator)) {
		t.Fatalf("private bootstrap env %q PATH %q", root, paneEnv.Get("PATH"))
	}
	if _, err := os.Lstat(filepath.Join(root, "gemini")); err != nil {
		t.Fatalf("no private alias: %v", err)
	}
	if _, err := os.Lstat(filepath.Join(root, "legacy-launch-v1.json")); err != nil {
		t.Fatalf("no bound native program: %v", err)
	}

	other := &spawnOptions{kind: "grok", registryDir: state}
	otherEnv := env.Clone()
	prepareLegacyGeminiLauncher(other, env, otherEnv, svc)
	if other.legacyGemini != nil || otherEnv.Get(workerexit.LegacyGeminiLauncherEnv) != "" {
		t.Fatal("launcher leaked into another kind")
	}

	given := &spawnOptions{kind: "gemini", registryDir: state, pane: "w1:p9"}
	givenEnv := env.Clone()
	prepareLegacyGeminiLauncher(given, env, givenEnv, svc)
	if given.legacyGemini != nil || givenEnv.Get(workerexit.LegacyGeminiLauncherEnv) != "" {
		t.Fatal("launcher leaked into a user-supplied pane")
	}

	hc := platform.Env{"PATH": bin, "SOHO_TRANSPORT": "hc"}
	hcOpts := &spawnOptions{kind: "gemini", registryDir: state}
	hcEnv := hc.Clone()
	prepareLegacyGeminiLauncher(hcOpts, hc, hcEnv, backend.New(hc))
	if hcOpts.legacyGemini != nil {
		t.Fatal("legacy launcher prepared under transport=hc")
	}
}

func TestBindLegacyGeminiRefusesMissingReceipt(t *testing.T) {
	bin := t.TempDir()
	if err := os.WriteFile(filepath.Join(bin, "gemini"), []byte("#!/bin/sh\nexit 0\n"), 0o700); err != nil {
		t.Fatal(err)
	}
	env := platform.Env{"PATH": bin, "HERDR_WORKSPACE_ID": "ws"}
	launch, err := workerexit.PrepareLegacyLaunch(t.TempDir(), "ws", os.Args[0], filepath.Join(bin, "gemini"))
	if err != nil {
		t.Fatal(err)
	}
	defer os.RemoveAll(launch.Root)
	o := &spawnOptions{kind: "gemini", pane: "w1:p2", legacyGemini: launch}
	message := ""
	func() {
		defer func() {
			if value := recover(); value != nil {
				if e, ok := value.(*platform.ExitError); ok {
					message = e.Msg
				} else {
					panic(value)
				}
			}
		}()
		bindLegacyGeminiLaunch(o, backend.New(env), env, false)
	}()
	if !strings.Contains(message, "exact managed receipt") {
		t.Fatalf("missing receipt was not refused first: %q", message)
	}
}

func TestBindLegacyGeminiMissingReceiptKeepsLiveRoot(t *testing.T) {
	bin := t.TempDir()
	if err := os.WriteFile(filepath.Join(bin, "gemini"), []byte("#!/bin/sh\nexit 0\n"), 0o700); err != nil {
		t.Fatal(err)
	}
	env := platform.Env{"PATH": bin, "HERDR_WORKSPACE_ID": "ws"}
	launch, err := workerexit.PrepareLegacyLaunch(t.TempDir(), "ws", os.Args[0], filepath.Join(bin, "gemini"))
	if err != nil {
		t.Fatal(err)
	}
	defer os.RemoveAll(launch.Root)
	o := &spawnOptions{kind: "gemini", pane: "w1:p2", legacyGemini: launch}
	func() {
		defer func() {
			if value := recover(); value == nil {
				t.Fatal("missing receipt was not refused")
			} else if _, ok := value.(*platform.ExitError); !ok {
				panic(value)
			}
		}()
		bindLegacyGeminiLaunch(o, backend.New(env), env, false)
	}()
	if _, err := os.Lstat(launch.Root); err != nil {
		t.Fatalf("a refused bind removed the live launch root: %v", err)
	}
}

func TestBindLegacyGeminiBlockedIncompleteKeepsRoot(t *testing.T) {
	bin := t.TempDir()
	if err := os.WriteFile(filepath.Join(bin, "gemini"), []byte("#!/bin/sh\nexit 0\n"), 0o700); err != nil {
		t.Fatal(err)
	}
	env := platform.Env{"PATH": bin, "HERDR_WORKSPACE_ID": "ws"}
	launch, err := workerexit.PrepareLegacyLaunch(t.TempDir(), "ws", os.Args[0], filepath.Join(bin, "gemini"))
	if err != nil {
		t.Fatal(err)
	}
	defer os.RemoveAll(launch.Root)
	o := &spawnOptions{kind: "gemini", pane: "w1:p2", legacyGemini: launch}
	bindLegacyGeminiLaunch(o, backend.New(env), env, true)
	if _, err := os.Lstat(launch.Root); err != nil {
		t.Fatalf("an incomplete blocked start removed the live root: %v", err)
	}
	if _, err := workerexit.LookupLegacyLaunch(o.registryDir, o.pane); err == nil {
		t.Fatal("an incomplete blocked start was indexed")
	}
}

func TestDiscardPlannedLegacyRootOnlyPinnedLeaves(t *testing.T) {
	bin := t.TempDir()
	if err := os.WriteFile(filepath.Join(bin, "gemini"), []byte("#!/bin/sh\nexit 0\n"), 0o700); err != nil {
		t.Fatal(err)
	}
	launch, err := workerexit.PrepareLegacyLaunch(t.TempDir(), "ws", os.Args[0], filepath.Join(bin, "gemini"))
	if err != nil {
		t.Fatal(err)
	}
	foreign := filepath.Join(launch.Root, "foreign")
	if err := os.WriteFile(foreign, []byte("keep\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	preserved := workerexit.DiscardLegacyPlannedRoot(launch)
	found := false
	for _, leaf := range preserved {
		if leaf == "foreign" {
			found = true
		}
	}
	if !found {
		t.Fatalf("a foreign leaf was not preserved: %v", preserved)
	}
	if _, err := os.Lstat(launch.Root); err != nil {
		t.Fatalf("the root with a foreign leaf was removed: %v", err)
	}
	if err := os.Remove(foreign); err != nil {
		t.Fatal(err)
	}
	if preserved := workerexit.DiscardLegacyPlannedRoot(launch); len(preserved) != 0 {
		t.Fatalf("pinned planned leaves were not discarded: %v", preserved)
	}
	if _, err := os.Lstat(launch.Root); !os.IsNotExist(err) {
		t.Fatalf("the fully owned planned root was not removed: %v", err)
	}
}

func TestBindLegacyGeminiUnprovedRefusalDoesNotClosePane(t *testing.T) {
	bin := t.TempDir()
	if err := os.WriteFile(filepath.Join(bin, "gemini"), []byte("#!/bin/sh\nexit 0\n"), 0o700); err != nil {
		t.Fatal(err)
	}
	if _, err := fakecli.Install(t, bin, "herdr", nil); err != nil {
		t.Fatal(err)
	}
	env := platform.Env{"PATH": bin, "HERDR_WORKSPACE_ID": "ws", "SOHO_FAKECLI_CONFIG": bin}
	launch, err := workerexit.PrepareLegacyLaunch(t.TempDir(), "ws", os.Args[0], filepath.Join(bin, "gemini"))
	if err != nil {
		t.Fatal(err)
	}
	defer os.RemoveAll(launch.Root)
	o := &spawnOptions{kind: "gemini", pane: "w1:p2", legacyGemini: launch}
	func() {
		defer func() {
			if value := recover(); value != nil {
				if _, ok := value.(*platform.ExitError); !ok {
					panic(value)
				}
			}
		}()
		bindLegacyGeminiLaunch(o, backend.New(env), env, false)
	}()
	calls, err := fakecli.ReadCallsForConfig(filepath.Join(bin, "herdr.json"))
	if err != nil && !os.IsNotExist(err) {
		t.Fatal(err)
	}
	for _, call := range calls {
		if len(call.Argv) > 1 && call.Argv[0] == "pane" && call.Argv[1] == "close" {
			t.Fatalf("an unproved refusal closed the pane: %v", call.Argv)
		}
	}
	if _, err := os.Lstat(launch.Root); err != nil {
		t.Fatalf("an unproved refusal removed the live root: %v", err)
	}
}

type legacyFixtureIdentity struct {
	Terminal      string `json:"terminal"`
	Nonce         string `json:"nonce"`
	SupervisorPID int    `json:"supervisor_pid"`
	ChildPID      int    `json:"child_pid"`
}

type legacyFixtureReceipt struct {
	Version int `json:"version"`
	legacyFixtureIdentity
}

type legacyFixtureChildProof struct {
	Version   int    `json:"version"`
	ChildPID  int    `json:"child_pid"`
	Start     string `json:"start"`
	ProgramID string `json:"program_id,omitempty"`
}

// legacyFixtureGroup sets Setpgid on Unix through reflection so this shared
// test file still compiles on Windows, where the field does not exist.
func legacyFixtureGroup(cmd *exec.Cmd) {
	attr := &syscall.SysProcAttr{}
	field := reflect.ValueOf(attr).Elem().FieldByName("Setpgid")
	if field.IsValid() && field.CanSet() {
		field.SetBool(true)
	}
	cmd.SysProcAttr = attr
}

// legacyFixtureProcess starts a live group leader with one direct child and
// returns the exact identity proof bindLegacyGeminiLaunch accepts.
func legacyFixtureProcess(t *testing.T, env platform.Env) (supervisorPID, childPID int, childStart string) {
	t.Helper()
	pidFile := filepath.Join(t.TempDir(), "child.pid")
	script := `sleep 30 & child=$!; echo $child > "$1"; trap 'kill $child 2>/dev/null' EXIT; wait`
	cmd := exec.Command("/bin/sh", "-c", script, "sh", pidFile)
	legacyFixtureGroup(cmd)
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		_ = cmd.Process.Kill()
		_, _ = cmd.Process.Wait()
	})
	deadline := time.Now().Add(3 * time.Second)
	var raw []byte
	for time.Now().Before(deadline) {
		if data, err := os.ReadFile(pidFile); err == nil && len(strings.TrimSpace(string(data))) > 0 {
			raw = data
			break
		}
		time.Sleep(10 * time.Millisecond)
	}
	if len(raw) == 0 {
		t.Fatal("the fixture supervisor did not publish its child pid")
	}
	pid, err := strconv.Atoi(strings.TrimSpace(string(raw)))
	if err != nil || pid <= 0 {
		t.Fatalf("bad fixture child pid %q", strings.TrimSpace(string(raw)))
	}
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	if !workerexit.LegacyGroupLeaderLive(ctx, cmd.Process.Pid) {
		t.Fatalf("fixture supervisor %d is not a live group leader", cmd.Process.Pid)
	}
	childStart, _, live := platform.ProcStartIdentity(pid, env)
	if childStart == "" || live != platform.ProcRunning {
		t.Fatalf("fixture child %d has no stable start identity", pid)
	}
	return cmd.Process.Pid, pid, childStart
}

// legacyProveFixtureLeaf links a leaf the fixture wrote into the private
// proof directory, mirroring the producer's creation-time proof.
func legacyProveFixtureLeaf(t *testing.T, root, leaf, proofName string) {
	t.Helper()
	leafPath := filepath.Join(root, leaf)
	if _, err := os.Lstat(leafPath); err != nil {
		t.Fatalf("leaf %s: %v", leaf, err)
	}
	if err := os.Link(leafPath, filepath.Join(root, ".proof", proofName)); err != nil {
		t.Fatalf("proof link %s: %v", proofName, err)
	}
}

// legacyProveFixtureClaim creates the exclusive marker under the claim
// directory and anchors it in the proof directory, mirroring the supervisor.
func legacyProveFixtureClaim(t *testing.T, root string) {
	t.Helper()
	if err := os.Mkdir(filepath.Join(root, "claim"), 0o700); err != nil {
		t.Fatalf("claim directory: %v", err)
	}
	markerPath := filepath.Join(root, "claim", "marker")
	marker, err := os.OpenFile(markerPath, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600)
	if err != nil {
		t.Fatalf("claim marker: %v", err)
	}
	if _, err := marker.Write([]byte("claim-marker\n")); err != nil {
		t.Fatal(err)
	}
	if err := marker.Close(); err != nil {
		t.Fatal(err)
	}
	if err := os.Link(markerPath, filepath.Join(root, ".proof", "claim-marker")); err != nil {
		t.Fatalf("claim-marker proof link: %v", err)
	}
}

// legacyProveFixtureSocket creates the exact socket shape the supervisor
// publishes and anchors it in the proof directory, mirroring the producer.
func legacyProveFixtureSocket(t *testing.T, root string) {
	t.Helper()
	socket, err := net.ListenUnix("unix", &net.UnixAddr{Name: filepath.Join(root, workerexit.SocketFile), Net: "unix"})
	if err != nil {
		t.Fatalf("socket: %v", err)
	}
	socket.SetUnlinkOnClose(false)
	if err := os.Chmod(filepath.Join(root, workerexit.SocketFile), 0o600); err != nil {
		t.Fatal(err)
	}
	_ = socket.Close()
	if err := os.Link(filepath.Join(root, workerexit.SocketFile), filepath.Join(root, ".proof", "socket")); err != nil {
		t.Fatalf("socket proof link: %v", err)
	}
}

func TestBindLegacyGeminiProvenBlockedRetainsAndIndexes(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("the group proof needs a live Unix process group")
	}
	bin := t.TempDir()
	program := filepath.Join(bin, "gemini")
	if err := os.WriteFile(program, []byte("#!/bin/sh\nexit 0\n"), 0o700); err != nil {
		t.Fatal(err)
	}
	base := platform.Env{
		"PATH":                bin + string(os.PathListSeparator) + testenv.HostPath(),
		"HERDR_WORKSPACE_ID":  "ws",
		"SOHO_FAKECLI_CONFIG": bin,
		"LC_ALL":              "C",
	}
	supervisorPID, childPID, childStart := legacyFixtureProcess(t, base)
	state := t.TempDir()
	executable, err := platform.WorkerExecutable()
	if err != nil {
		t.Fatal(err)
	}
	launch, err := workerexit.PrepareLegacyLaunch(state, "ws", executable, program)
	if err != nil {
		t.Fatal(err)
	}
	receipt, err := json.Marshal(legacyFixtureReceipt{Version: 1, legacyFixtureIdentity: legacyFixtureIdentity{
		Terminal: "w1:p2", Nonce: strings.Repeat("a", 32), SupervisorPID: supervisorPID, ChildPID: childPID,
	}})
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(launch.Root, workerexit.ReceiptFile), receipt, 0o600); err != nil {
		t.Fatal(err)
	}
	legacyProveFixtureLeaf(t, launch.Root, workerexit.ReceiptFile, "receipt")
	if verified, err := workerexit.ReadLegacyReceipt(context.Background(), launch.Root); err != nil || verified.Identity.Terminal != "w1:p2" {
		t.Fatalf("fixture receipt not readable: %v %+v (%s)", err, verified, receipt)
	}
	proof, err := json.Marshal(legacyFixtureChildProof{Version: 1, ChildPID: childPID, Start: childStart, ProgramID: launch.ProgramID})
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(launch.Root, workerexit.LegacyChildIdentityFile), proof, 0o600); err != nil {
		t.Fatal(err)
	}
	legacyProveFixtureLeaf(t, launch.Root, workerexit.LegacyChildIdentityFile, "child-identity")
	legacyProveFixtureClaim(t, launch.Root)
	legacyProveFixtureSocket(t, launch.Root)
	info := fmt.Sprintf(`{"result":{"process_info":{"pane_id":"w1:p2","shell_pid":%d,"foreground_process_group_id":%d,"foreground_processes":[{"pid":%d}]}}}`, os.Getpid(), supervisorPID, childPID)
	if _, err := fakecli.Install(t, bin, "herdr", []fakecli.Rule{
		{Argv: []string{"pane", "process-info", "--pane", "w1:p2"}, Stdout: info},
	}); err != nil {
		t.Fatal(err)
	}
	restore := platform.OverrideProcExecutableRunner(func(int) (string, error) { return executable, nil })
	defer restore()
	o := &spawnOptions{kind: "gemini", name: "g", pane: "w1:p2", registryDir: state, legacyGemini: launch}
	bindLegacyGeminiLaunch(o, backend.New(base), base, true)
	if _, err := os.Lstat(launch.Root); err != nil {
		t.Fatalf("a proven blocked start removed its live root: %v", err)
	}
	recorded, err := workerexit.LookupLegacyLaunch(state, o.pane)
	if err != nil {
		t.Fatalf("a proven blocked start was not indexed: %v", err)
	}
	if recorded.Identity.Terminal != o.pane || recorded.Identity.SupervisorPID != supervisorPID || recorded.Identity.ChildPID != childPID {
		t.Fatalf("indexed identity is not the proved channel: %+v", recorded.Identity)
	}
	calls, err := fakecli.ReadCallsForConfig(filepath.Join(bin, "herdr.json"))
	if err != nil && !os.IsNotExist(err) {
		t.Fatal(err)
	}
	for _, call := range calls {
		if len(call.Argv) > 1 && call.Argv[0] == "pane" && call.Argv[1] == "close" {
			t.Fatalf("a proven blocked start closed its live pane: %v", call.Argv)
		}
	}
}

func TestBindLegacyGeminiForeignReceiptRefusesAndKeepsRoot(t *testing.T) {
	bin := t.TempDir()
	if err := os.WriteFile(filepath.Join(bin, "gemini"), []byte("#!/bin/sh\nexit 0\n"), 0o700); err != nil {
		t.Fatal(err)
	}
	env := platform.Env{"PATH": bin, "HERDR_WORKSPACE_ID": "ws"}
	launch, err := workerexit.PrepareLegacyLaunch(t.TempDir(), "ws", os.Args[0], filepath.Join(bin, "gemini"))
	if err != nil {
		t.Fatal(err)
	}
	defer os.RemoveAll(launch.Root)
	receipt, err := json.Marshal(legacyFixtureReceipt{Version: 1, legacyFixtureIdentity: legacyFixtureIdentity{
		Terminal: "w9:p9", Nonce: strings.Repeat("a", 32), SupervisorPID: 100, ChildPID: 101,
	}})
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(launch.Root, workerexit.ReceiptFile), receipt, 0o600); err != nil {
		t.Fatal(err)
	}
	o := &spawnOptions{kind: "gemini", pane: "w1:p2", legacyGemini: launch}
	message := ""
	func() {
		defer func() {
			if value := recover(); value != nil {
				if e, ok := value.(*platform.ExitError); ok {
					message = e.Msg
				} else {
					panic(value)
				}
			}
		}()
		bindLegacyGeminiLaunch(o, backend.New(env), env, false)
	}()
	if !strings.Contains(message, "exact managed receipt") {
		t.Fatalf("a foreign pane receipt was not refused: %q", message)
	}
	if _, err := os.Lstat(launch.Root); err != nil {
		t.Fatalf("a foreign pane refusal removed the live root: %v", err)
	}
}

func TestDiscardPlannedLegacyGeminiKeepsStartedRoot(t *testing.T) {
	bin := t.TempDir()
	if err := os.WriteFile(filepath.Join(bin, "gemini"), []byte("#!/bin/sh\nexit 0\n"), 0o700); err != nil {
		t.Fatal(err)
	}
	launch, err := workerexit.PrepareLegacyLaunch(t.TempDir(), "ws", os.Args[0], filepath.Join(bin, "gemini"))
	if err != nil {
		t.Fatal(err)
	}
	defer os.RemoveAll(launch.Root)
	marker := filepath.Join(launch.Root, "recovery")
	if err := os.WriteFile(marker, []byte("keep\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	launch.Started = true
	launch.PlannedOnly = false
	o := &spawnOptions{legacyGemini: launch}
	discardPlannedLegacyGemini(o)
	if _, err := os.Lstat(marker); err != nil {
		t.Fatalf("the deferred discard removed a started launch root: %v", err)
	}
	if o.legacyGemini != nil {
		t.Fatal("the deferred discard did not release its launch reference")
	}
}

func TestBindLegacyGeminiProvenRefusalPreservesRoot(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("the group proof needs a live Unix process group")
	}
	bin := t.TempDir()
	program := filepath.Join(bin, "gemini")
	if err := os.WriteFile(program, []byte("#!/bin/sh\nexit 0\n"), 0o700); err != nil {
		t.Fatal(err)
	}
	base := platform.Env{
		"PATH":                bin + string(os.PathListSeparator) + testenv.HostPath(),
		"HERDR_WORKSPACE_ID":  "ws",
		"SOHO_FAKECLI_CONFIG": bin,
		"LC_ALL":              "C",
	}
	supervisorPID, childPID, childStart := legacyFixtureProcess(t, base)
	state := filepath.Join(t.TempDir(), "not-a-dir")
	if err := os.WriteFile(state, []byte("occupied\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	executable, err := platform.WorkerExecutable()
	if err != nil {
		t.Fatal(err)
	}
	launch, err := workerexit.PrepareLegacyLaunch(t.TempDir(), "ws", executable, program)
	if err != nil {
		t.Fatal(err)
	}
	receipt, err := json.Marshal(legacyFixtureReceipt{Version: 1, legacyFixtureIdentity: legacyFixtureIdentity{
		Terminal: "w1:p2", Nonce: strings.Repeat("a", 32), SupervisorPID: supervisorPID, ChildPID: childPID,
	}})
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(launch.Root, workerexit.ReceiptFile), receipt, 0o600); err != nil {
		t.Fatal(err)
	}
	legacyProveFixtureLeaf(t, launch.Root, workerexit.ReceiptFile, "receipt")
	proof, err := json.Marshal(legacyFixtureChildProof{Version: 1, ChildPID: childPID, Start: childStart, ProgramID: launch.ProgramID})
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(launch.Root, workerexit.LegacyChildIdentityFile), proof, 0o600); err != nil {
		t.Fatal(err)
	}
	legacyProveFixtureLeaf(t, launch.Root, workerexit.LegacyChildIdentityFile, "child-identity")
	marker := filepath.Join(launch.Root, "recovery")
	if err := os.WriteFile(marker, []byte("keep\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	legacyProveFixtureClaim(t, launch.Root)
	legacyProveFixtureSocket(t, launch.Root)
	// The exact pane disambiguates the fake startup reply from any other pane.
	info := fmt.Sprintf(`{"result":{"process_info":{"pane_id":"w1:p2","shell_pid":%d,"foreground_process_group_id":%d,"foreground_processes":[{"pid":%d}]}}}`, os.Getpid(), supervisorPID, childPID)
	if _, err := fakecli.Install(t, bin, "herdr", []fakecli.Rule{
		{Argv: []string{"pane", "process-info", "--pane", "w1:p2"}, Stdout: info},
	}); err != nil {
		t.Fatal(err)
	}
	restore := platform.OverrideProcExecutableRunner(func(int) (string, error) { return executable, nil })
	defer restore()
	oldErr := platform.Stderr
	var stderr strings.Builder
	platform.Stderr = &stderr
	t.Cleanup(func() { platform.Stderr = oldErr })
	o := &spawnOptions{kind: "gemini", name: "g", pane: "w1:p2", registryDir: state, legacyGemini: launch}
	message := ""
	func() {
		defer func() {
			if value := recover(); value != nil {
				if e, ok := value.(*platform.ExitError); ok {
					message = e.Msg
				} else {
					panic(value)
				}
			}
		}()
		bindLegacyGeminiLaunch(o, backend.New(base), base, false)
	}()
	if !strings.Contains(message, "could not index") {
		t.Fatalf("the index-write refusal was not published: %q", message)
	}
	calls, err := fakecli.ReadCallsForConfig(filepath.Join(bin, "herdr.json"))
	if err != nil && !os.IsNotExist(err) {
		t.Fatal(err)
	}
	for _, call := range calls {
		if len(call.Argv) > 1 && call.Argv[0] == "pane" && (call.Argv[1] == "close" || call.Argv[1] == "get") {
			t.Fatalf("a proved refusal signalled the pane: %v", call.Argv)
		}
	}
	for _, leaf := range []string{"recovery", workerexit.ReceiptFile, workerexit.LegacyChildIdentityFile} {
		if _, err := os.Lstat(filepath.Join(launch.Root, leaf)); err != nil {
			t.Fatalf("a proved refusal removed %s: %v", leaf, err)
		}
	}
	for _, want := range []string{o.pane, "could not index", launch.Root} {
		if !strings.Contains(stderr.String(), want) {
			t.Fatalf("the recovery warning omits %q: %q", want, stderr.String())
		}
	}
}

func TestMarkLegacyGeminiStartBeforeSubmissionKeepsRoot(t *testing.T) {
	bin := t.TempDir()
	if err := os.WriteFile(filepath.Join(bin, "gemini"), []byte("#!/bin/sh\nexit 0\n"), 0o700); err != nil {
		t.Fatal(err)
	}
	executable, err := platform.WorkerExecutable()
	if err != nil {
		t.Fatal(err)
	}
	launch, err := workerexit.PrepareLegacyLaunch(t.TempDir(), "ws", executable, filepath.Join(bin, "gemini"))
	if err != nil {
		t.Fatal(err)
	}
	marker := filepath.Join(launch.Root, "recovery")
	if err := os.WriteFile(marker, []byte("keep\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	f := newSpawnFixture(t, []fakecli.Rule{
		{Argv: []string{"agent", "start"}, ArgvPrefix: true, Stderr: `{"error":{"code":"agent_start_failed","message":"boom"}}`, Code: 1},
		{Argv: []string{"agent", "read", "g"}, ArgvPrefix: true, Stdout: "screen line\n"},
		{Argv: []string{"pane", "close", "w1:p2"}, Stdout: `{"result":{}}`},
	})
	o := spawnOptions{name: "g", pane: "w1:p2", timeout: "1000", legacyGemini: launch}
	markLegacyGeminiStart(&o)
	if !launch.Started || launch.PlannedOnly {
		t.Fatalf("start path did not mark the launch before submission: %+v", launch)
	}
	code, msg := startAgentExit(t, o, "gemini", f.env)
	if code != 4 || !strings.Contains(msg, "agent start failed") {
		t.Fatalf("start failure changed: exit=%d msg=%q", code, msg)
	}
	discardPlannedLegacyGemini(&o)
	if _, err := os.Lstat(marker); err != nil {
		t.Fatalf("a marked start was retired on the failure unwind: %v", err)
	}
}

func TestDiscardPlannedLegacyRootRefusesUnprovenRecord(t *testing.T) {
	bin := t.TempDir()
	if err := os.WriteFile(filepath.Join(bin, "gemini"), []byte("#!/bin/sh\nexit 0\n"), 0o700); err != nil {
		t.Fatal(err)
	}
	launch, err := workerexit.PrepareLegacyLaunch(t.TempDir(), "ws", os.Args[0], filepath.Join(bin, "gemini"))
	if err != nil {
		t.Fatal(err)
	}
	defer os.RemoveAll(launch.Root)
	// Simulate a root written before the proof design: no proof directory,
	// no proof metadata on the launch.
	if err := os.RemoveAll(filepath.Join(launch.Root, ".proof")); err != nil {
		t.Fatal(err)
	}
	launch.ProofVersion = 0
	launch.ProofRootID = ""
	preserved := workerexit.DiscardLegacyPlannedRoot(launch)
	if len(preserved) == 0 {
		t.Fatal("an unproven planned root was discarded")
	}
	if _, err := os.Lstat(launch.Root); err != nil {
		t.Fatalf("an unproven planned root was removed: %v", err)
	}
}

func TestBindLegacyGeminiRefusesReplacedPreparedState(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("the group proof needs a live Unix process group")
	}
	bin := t.TempDir()
	program := filepath.Join(bin, "gemini")
	if err := os.WriteFile(program, []byte("#!/bin/sh\nexit 0\n"), 0o700); err != nil {
		t.Fatal(err)
	}
	base := platform.Env{
		"PATH":                bin + string(os.PathListSeparator) + testenv.HostPath(),
		"HERDR_WORKSPACE_ID":  "ws",
		"SOHO_FAKECLI_CONFIG": bin,
		"LC_ALL":              "C",
	}
	supervisorPID, childPID, childStart := legacyFixtureProcess(t, base)
	state := t.TempDir()
	executable, err := platform.WorkerExecutable()
	if err != nil {
		t.Fatal(err)
	}
	launch, err := workerexit.PrepareLegacyLaunch(state, "ws", executable, program)
	if err != nil {
		t.Fatal(err)
	}
	defer os.RemoveAll(launch.Root)
	receipt, err := json.Marshal(legacyFixtureReceipt{Version: 1, legacyFixtureIdentity: legacyFixtureIdentity{
		Terminal: "w1:p2", Nonce: strings.Repeat("a", 32), SupervisorPID: supervisorPID, ChildPID: childPID,
	}})
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(launch.Root, workerexit.ReceiptFile), receipt, 0o600); err != nil {
		t.Fatal(err)
	}
	legacyProveFixtureLeaf(t, launch.Root, workerexit.ReceiptFile, "receipt")
	proof, err := json.Marshal(legacyFixtureChildProof{Version: 1, ChildPID: childPID, Start: childStart, ProgramID: launch.ProgramID})
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(launch.Root, workerexit.LegacyChildIdentityFile), proof, 0o600); err != nil {
		t.Fatal(err)
	}
	legacyProveFixtureLeaf(t, launch.Root, workerexit.LegacyChildIdentityFile, "child-identity")
	legacyProveFixtureClaim(t, launch.Root)
	legacyProveFixtureSocket(t, launch.Root)
	// Replace the prepared launcher plan with a same-type contender: coherent
	// bytes, different inode, stale proof link pinning the original.
	launcherPath := filepath.Join(launch.Root, "legacy-launch-v1.json")
	original, err := os.ReadFile(launcherPath)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.Remove(launcherPath); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(launcherPath, original, 0o600); err != nil {
		t.Fatal(err)
	}
	info := fmt.Sprintf(`{"result":{"process_info":{"pane_id":"w1:p2","shell_pid":%d,"foreground_process_group_id":%d,"foreground_processes":[{"pid":%d}]}}}`, os.Getpid(), supervisorPID, childPID)
	if _, err := fakecli.Install(t, bin, "herdr", []fakecli.Rule{
		{Argv: []string{"pane", "process-info", "--pane", "w1:p2"}, Stdout: info},
	}); err != nil {
		t.Fatal(err)
	}
	restore := platform.OverrideProcExecutableRunner(func(int) (string, error) { return executable, nil })
	defer restore()
	o := &spawnOptions{kind: "gemini", name: "g", pane: "w1:p2", registryDir: state, legacyGemini: launch}
	message := ""
	func() {
		defer func() {
			if value := recover(); value != nil {
				if e, ok := value.(*platform.ExitError); ok {
					message = e.Msg
				} else {
					panic(value)
				}
			}
		}()
		bindLegacyGeminiLaunch(o, backend.New(base), base, false)
	}()
	if !strings.Contains(message, "no longer carries real proof") {
		t.Fatalf("a replaced prepared state was not refused at the proof gate: %q", message)
	}
	if _, err := workerexit.LookupLegacyLaunch(state, o.pane); err == nil {
		t.Fatal("a replaced prepared state was indexed")
	}
	if _, err := os.Lstat(launch.Root); err != nil {
		t.Fatalf("a refused bind removed the live root: %v", err)
	}
}
