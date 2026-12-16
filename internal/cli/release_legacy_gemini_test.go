//go:build (darwin && !ios) || (linux && !android)

// Every test in this file drives the trusted legacy Gemini close path, whose
// primitives are built only for macOS and Linux: the claim, group-drain and
// launcher files of internal/workerexit (for example legacy_gemini_unix.go,
// legacy_group_unix.go and workerexit_unix.go, all
// //go:build (darwin && !ios) || (linux && !android); workerexit_other.go
// answers "workerexit: unsupported on this platform" elsewhere). The
// platform-independent routing guard lives in
// release_legacy_gemini_kind_test.go, and the worker-exit fail-closed proof
// on other platforms is cmd/soho TestWorkerExitEntryRouting.
package cli

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/djalmajr/soho/internal/backend"
	"github.com/djalmajr/soho/internal/platform"
	"github.com/djalmajr/soho/internal/testutil/fakecli"
	"github.com/djalmajr/soho/internal/transport"
	"github.com/djalmajr/soho/internal/workerexit"
)

const legacyTestPane = "w1:p2"

func legacyTestIdentity() workerexit.Identity {
	return workerexit.Identity{
		Terminal: legacyTestPane, Nonce: strings.Repeat("a", 32),
		SupervisorPID: 100, ChildPID: 101,
	}
}

func writeLegacyArtifacts(t *testing.T, root string, id workerexit.Identity, completion bool) {
	t.Helper()
	body, err := json.Marshal(workerexit.Receipt{Version: workerexit.Version, Identity: id})
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(root, workerexit.ReceiptFile), append(body, '\n'), 0o600); err != nil {
		t.Fatal(err)
	}
	if !completion {
		return
	}
	body, err = json.Marshal(workerexit.LegacyCompletion{Version: workerexit.Version, Identity: id, PGID: id.SupervisorPID, ExitCode: 143})
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(root, workerexit.LegacyCompletionFile), append(body, '\n'), 0o600); err != nil {
		t.Fatal(err)
	}
}

// legacyProveLeaf creates the real proof link a producer would create for a
// leaf the fixture wrote: a hard link from the owned leaf into the private
// proof directory. The claim directory has no hard-linkable identity, so
// the fixture anchors the exclusive marker created under it.
func legacyProveLeaf(t *testing.T, root, leaf, proofName string) {
	t.Helper()
	leafPath := filepath.Join(root, leaf)
	if _, err := os.Lstat(leafPath); err != nil {
		t.Fatalf("leaf %s: %v", leaf, err)
	}
	if _, err := os.Lstat(filepath.Join(root, ".proof")); err != nil {
		t.Fatalf("proof directory: %v", err)
	}
	if err := os.Link(leafPath, filepath.Join(root, ".proof", proofName)); err != nil {
		t.Fatalf("proof link %s: %v", proofName, err)
	}
}

// legacyProveClaim creates the exclusive marker under the claim directory and
// anchors it in the proof directory, mirroring the producer.
func legacyProveClaim(t *testing.T, root string) {
	t.Helper()
	markerPath := filepath.Join(root, "claim", "marker")
	marker, err := os.OpenFile(markerPath, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := marker.Write([]byte("claim-marker\n")); err != nil {
		t.Fatal(err)
	}
	if err := marker.Close(); err != nil {
		t.Fatal(err)
	}
	if err := os.Link(markerPath, filepath.Join(root, ".proof", "claim-marker")); err != nil {
		t.Fatal(err)
	}
}

func legacyCloseFixture(t *testing.T, id workerexit.Identity, completion bool, foreground ...string) (string, string, platform.Env, transport.Services) {
	t.Helper()
	t.Setenv("SOHO_WORKEREXIT_TEST_PREFIX", "wx-test-")
	env, _ := commandFixture(t)
	state := filepath.Join(env.Get("SOHO_DIR"), "ws")
	if err := os.MkdirAll(state, 0o700); err != nil {
		t.Fatal(err)
	}
	launch, err := workerexit.PrepareLegacyLaunch(state, "ws", "/bin/echo", "/bin/date")
	if err != nil {
		t.Fatal(err)
	}
	removeFixtureWxRoot(t, launch.Root)
	launch.Identity = id
	launch.PGID = id.SupervisorPID
	launch.ShellPID = 9
	launch.ShellStart = "test-shell-start"
	if err := os.Mkdir(filepath.Join(launch.Root, "claim"), 0o700); err != nil {
		t.Fatal(err)
	}
	legacyProveClaim(t, launch.Root)
	socket, listenErr := net.ListenUnix("unix", &net.UnixAddr{Name: filepath.Join(launch.Root, workerexit.SocketFile), Net: "unix"})
	if listenErr != nil {
		t.Fatal(listenErr)
	}
	socket.SetUnlinkOnClose(false)
	if err := os.Chmod(filepath.Join(launch.Root, workerexit.SocketFile), 0o600); err != nil {
		t.Fatal(err)
	}
	_ = socket.Close()
	legacyProveLeaf(t, launch.Root, workerexit.SocketFile, "socket")
	childBody := fmt.Sprintf(`{"version":%d,"child_pid":%d,"start":"test-child-start"}`, workerexit.Version, id.ChildPID)
	if err := os.WriteFile(filepath.Join(launch.Root, workerexit.LegacyChildIdentityFile), append([]byte(childBody), '\n'), 0o600); err != nil {
		t.Fatal(err)
	}
	legacyProveLeaf(t, launch.Root, workerexit.LegacyChildIdentityFile, "child-identity")
	writeLegacyArtifacts(t, launch.Root, id, completion)
	legacyProveLeaf(t, launch.Root, workerexit.ReceiptFile, "receipt")
	if completion {
		legacyProveLeaf(t, launch.Root, workerexit.LegacyCompletionFile, "completion")
	}
	if err := workerexit.RecordLegacyLaunch(state, legacyTestPane, launch); err != nil {
		t.Fatal(err)
	}
	infoJSON := `{"result":{"process_info":{"pane_id":"w1:p2","shell_pid":9,"foreground_process_group_id":9,"foreground_processes":[{"pid":9}]}}}`
	if len(foreground) > 0 {
		infoJSON = foreground[0]
	}
	rules := []fakecli.Rule{
		{Argv: []string{"pane", "process-info", "--pane", legacyTestPane}, Stdout: infoJSON},
	}
	if len(foreground) > 1 {
		rules[0].Call = 1
		rules = append(rules, fakecli.Rule{
			Argv: []string{"pane", "process-info", "--pane", legacyTestPane}, Call: 2, Stdout: foreground[1],
		})
	}
	rules = append(rules, fakecli.Rule{Argv: []string{"pane", "close", legacyTestPane}})
	fakeDir := t.TempDir()
	if _, err := fakecli.Install(t, fakeDir, "herdr", rules); err != nil {
		t.Fatal(err)
	}
	previousReader := legacyShellStartReader
	legacyShellStartReader = func(int, platform.Env) (string, string, platform.ProcLiveness) {
		return "test-shell-start", "sh", platform.ProcRunning
	}
	t.Cleanup(func() { legacyShellStartReader = previousReader })
	previousDrain := legacyGroupDrain
	legacyGroupDrain = func(context.Context, int, time.Duration) error { return nil }
	t.Cleanup(func() { legacyGroupDrain = previousDrain })
	env = withFakeCLI(env, fakeDir)
	return state, launch.Root, env, backend.New(env)
}

func TestLegacyGeminiCloseUsesProvenCompletion(t *testing.T) {
	id := legacyTestIdentity()
	state, root, env, svc := legacyCloseFixture(t, id, true)
	if _, e := workerexit.LookupLegacyLaunch(state, legacyTestPane); e != nil {
		entries, _ := os.ReadDir(filepath.Join(state, "workerexit"))
		var names []string
		for _, en := range entries {
			names = append(names, en.Name())
		}
		t.Fatalf("lookup fixture: %v entries=%v", e, names)
	}
	handled, closed, err := tryManagedLegacyGeminiClose(state, legacyTestPane, "gemini", env, svc)
	if err != nil || !handled || !closed {
		t.Fatalf("handled=%t closed=%t err=%v", handled, closed, err)
	}
	if _, err := workerexit.LookupLegacyLaunch(state, legacyTestPane); err == nil {
		t.Fatal("completion close left the legacy index behind")
	}
	if _, err := os.Lstat(filepath.Join(root, workerexit.LegacyCompletionFile)); err == nil {
		t.Fatal("completion close left the exact completion leaf behind")
	}
	if _, err := os.Lstat(root); !os.IsNotExist(err) {
		t.Fatalf("completion close left the owned root behind: %v", err)
	}
}

func TestLegacyGeminiCloseRefusesForeignCompletion(t *testing.T) {
	id := legacyTestIdentity()
	state, _, env, svc := legacyCloseFixture(t, id, true)
	foreign := id
	foreign.Nonce = strings.Repeat("b", 32)
	// Replace the completion leaf with a different identity, then require
	// refusal before any pane close.
	launch, err := workerexit.LookupLegacyLaunch(state, legacyTestPane)
	if err != nil {
		t.Fatal(err)
	}
	writeLegacyArtifacts(t, launch.Root, foreign, true)
	handled, closed, err := tryManagedLegacyGeminiClose(state, legacyTestPane, "gemini", env, svc)
	if err == nil || !handled || closed {
		t.Fatalf("foreign completion handled=%t closed=%t err=%v", handled, closed, err)
	}
	if _, err := workerexit.LookupLegacyLaunch(state, legacyTestPane); err != nil {
		t.Fatalf("refusal destroyed the index: %v", err)
	}
}

func TestLegacyGeminiNaturalDepartureClosesWithoutCompletion(t *testing.T) {
	id := legacyTestIdentity()
	state, root, env, svc := legacyCloseFixture(t, id, false)
	handled, closed, err := tryManagedLegacyGeminiClose(state, legacyTestPane, "gemini", env, svc)
	if err != nil || !handled || !closed {
		t.Fatalf("handled=%t closed=%t err=%v", handled, closed, err)
	}
	if _, statErr := os.Lstat(filepath.Join(root, workerexit.LegacyCompletionFile)); !os.IsNotExist(statErr) {
		t.Fatalf("a natural departure claimed completion: %v", statErr)
	}
	if _, statErr := os.Lstat(root); !os.IsNotExist(statErr) {
		t.Fatalf("natural departure left the owned root: %v", statErr)
	}
}

func TestLegacyGeminiRefusesForeignForeground(t *testing.T) {
	id := legacyTestIdentity()
	foreign := `{"result":{"process_info":{"pane_id":"w1:p2","shell_pid":9,"foreground_process_group_id":9,"foreground_processes":[{"pid":9},{"pid":77}]}}}`
	state, _, env, svc := legacyCloseFixture(t, id, false, foreign)
	handled, closed, err := tryManagedLegacyGeminiClose(state, legacyTestPane, "gemini", env, svc)
	if err == nil || !handled || closed {
		t.Fatalf("foreign foreground handled=%t closed=%t err=%v", handled, closed, err)
	}
	if _, e := workerexit.LookupLegacyLaunch(state, legacyTestPane); e != nil {
		t.Fatalf("refusal destroyed the launch index: %v", e)
	}
}

func TestLegacyGeminiRefusesMalformedProcessInfo(t *testing.T) {
	id := legacyTestIdentity()
	malformed := `{"result":{"process_info":{"shell_pid":9}}}`
	state, _, env, svc := legacyCloseFixture(t, id, false, malformed)
	handled, closed, err := tryManagedLegacyGeminiClose(state, legacyTestPane, "gemini", env, svc)
	if err == nil || !handled || closed {
		t.Fatalf("malformed process-info handled=%t closed=%t err=%v", handled, closed, err)
	}
}

func TestLegacyGeminiPreservesReplacedAsset(t *testing.T) {
	id := legacyTestIdentity()
	state, root, _, _ := legacyCloseFixture(t, id, true)
	path := filepath.Join(root, workerexit.ReceiptFile)
	original, err := os.Lstat(path)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.Remove(path); err != nil {
		t.Fatal(err)
	}
	// The replacement carries coherent, valid receipt bytes; only the
	// proof link distinguishes the original from the replacement.
	body, err := json.Marshal(workerexit.Receipt{Version: workerexit.Version, Identity: id})
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, append(body, '\n'), 0o600); err != nil {
		t.Fatal(err)
	}
	replacement, err := os.Lstat(path)
	if err != nil || os.SameFile(original, replacement) {
		t.Fatalf("replacement info=%v err=%v", replacement, err)
	}
	launch, err := workerexit.LookupLegacyLaunch(state, legacyTestPane)
	if err != nil {
		t.Fatal(err)
	}
	preserved, err := workerexit.DiscardLegacyLaunch(state, legacyTestPane, launch.ID)
	if err != nil {
		t.Fatal(err)
	}
	found := false
	for _, leaf := range preserved {
		if leaf == workerexit.ReceiptFile {
			found = true
		}
	}
	if !found {
		t.Fatalf("same-type replacement was not preserved: %v", preserved)
	}
	if _, err := os.Lstat(path); err != nil {
		t.Fatalf("replacement leaf was removed: %v", err)
	}
	after, err := os.Lstat(path)
	if err != nil || !os.SameFile(replacement, after) {
		t.Fatalf("the preserved replacement is the file we wrote: %v", err)
	}
	// The pre-existing proof still pins the original inode, not the
	// replacement, so it cannot leak into cleanup of the new leaf.
	proofInfo, err := os.Lstat(filepath.Join(root, ".proof", "receipt"))
	if err != nil || !os.SameFile(original, proofInfo) {
		t.Fatalf("proof no longer pins the original inode: %v", err)
	}
	// A refused cleanup keeps the record intact.
	if _, err := workerexit.LookupLegacyLaunch(state, legacyTestPane); err != nil {
		t.Fatalf("refusal destroyed the index: %v", err)
	}
}

func TestLegacyShellProofDistinguishesRestoredAndLaunchGroups(t *testing.T) {
	id := legacyTestIdentity()
	for _, tc := range []struct {
		name      string
		group     int
		accepting bool
	}{
		{"restored shell group", 9, true},
		{"launch supervisor group", 100, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			infoJSON := fmt.Sprintf(`{"result":{"process_info":{"pane_id":"w1:p2","shell_pid":9,"foreground_process_group_id":%d,"foreground_processes":[{"pid":9}]}}}`, tc.group)
			state, _, _, svc := legacyCloseFixture(t, id, false, infoJSON)
			launch, err := workerexit.LookupLegacyLaunch(state, legacyTestPane)
			if err != nil {
				t.Fatal(err)
			}
			if got := legacyShellStillOpening(context.Background(), svc, launch); got != tc.accepting {
				t.Fatalf("shell proof=%t want %t", got, tc.accepting)
			}
		})
	}
}

func TestLegacyGeminiRefusesReplacedRootThroughRelease(t *testing.T) {
	id := legacyTestIdentity()
	state, root, env, svc := legacyCloseFixture(t, id, false)
	if err := os.RemoveAll(root); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(root, 0o700); err != nil {
		t.Fatal(err)
	}
	handled, closed, err := tryManagedLegacyGeminiClose(state, legacyTestPane, "gemini", env, svc)
	if err == nil || !handled || closed {
		t.Fatalf("replaced root handled=%t closed=%t err=%v", handled, closed, err)
	}
}

func TestLegacyGeminiRefusesReplacedLeafThroughRelease(t *testing.T) {
	id := legacyTestIdentity()
	state, root, env, svc := legacyCloseFixture(t, id, false)
	path := filepath.Join(root, workerexit.ReceiptFile)
	if err := os.Remove(path); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte("replacement\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	handled, closed, err := tryManagedLegacyGeminiClose(state, legacyTestPane, "gemini", env, svc)
	if err == nil || !handled || closed {
		t.Fatalf("replaced leaf handled=%t closed=%t err=%v", handled, closed, err)
	}
}

func TestLegacyGeminiRefusesReplacedCompletionLeafThroughRelease(t *testing.T) {
	id := legacyTestIdentity()
	state, root, env, svc := legacyCloseFixture(t, id, true)
	path := filepath.Join(root, workerexit.LegacyCompletionFile)
	// Capture the original leaf before the replacement.
	original, err := os.Lstat(path)
	if err != nil {
		t.Fatal(err)
	}
	body, err := json.Marshal(workerexit.LegacyCompletion{Version: workerexit.Version, Identity: id, PGID: id.SupervisorPID, ExitCode: 143})
	if err != nil {
		t.Fatal(err)
	}
	if err := os.Remove(path); err != nil {
		t.Fatal(err)
	}
	// The replacement carries coherent bytes and stays otherwise valid; only
	// the missing proof for this inode distinguishes it.
	if err := os.WriteFile(path, append(body, '\n'), 0o600); err != nil {
		t.Fatal(err)
	}
	handled, closed, err := tryManagedLegacyGeminiClose(state, legacyTestPane, "gemini", env, svc)
	if err == nil || !handled || closed {
		t.Fatalf("replaced completion leaf handled=%t closed=%t err=%v", handled, closed, err)
	}
	if _, err := os.Lstat(path); err != nil {
		t.Fatalf("replaced completion leaf was removed: %v", err)
	}
	// The pre-existing proof still pins the original inode.
	proofInfo, err := os.Lstat(filepath.Join(root, ".proof", "completion"))
	if err != nil || !os.SameFile(original, proofInfo) {
		t.Fatalf("proof no longer pins the original inode: %v", err)
	}
	// The index stays intact for the operator.
	if _, err := workerexit.LookupLegacyLaunch(state, legacyTestPane); err != nil {
		t.Fatalf("refusal destroyed the index: %v", err)
	}
}

func assertLegacyNaturalRefusalKeepsState(t *testing.T, state, root string) {
	t.Helper()
	if _, err := workerexit.LookupLegacyLaunch(state, legacyTestPane); err != nil {
		t.Fatalf("a refused natural close destroyed the launch index: %v", err)
	}
	if _, err := os.Lstat(root); err != nil {
		t.Fatalf("a refused natural close removed the owned root: %v", err)
	}
}

func TestLegacyGeminiNaturalDepartureWaitsForGroupDrain(t *testing.T) {
	id := legacyTestIdentity()
	state, root, env, svc := legacyCloseFixture(t, id, false)
	observed := 0
	legacyGroupDrain = func(_ context.Context, pgid int, _ time.Duration) error {
		observed++
		if pgid != id.SupervisorPID {
			t.Fatalf("drain observed pgid=%d, want the recorded %d", pgid, id.SupervisorPID)
		}
		return context.DeadlineExceeded
	}
	handled, closed, err := tryManagedLegacyGeminiClose(state, legacyTestPane, "gemini", env, svc)
	if err == nil || !strings.Contains(err.Error(), "close deadline elapsed while waiting for the recorded process group") || !handled || closed {
		t.Fatalf("undrained group handled=%t closed=%t err=%v", handled, closed, err)
	}
	if observed != 1 {
		t.Fatalf("drain calls=%d, want one passive observation", observed)
	}
	assertLegacyNaturalRefusalKeepsState(t, state, root)
	calls, err := fakecli.ReadCallsForConfig(filepath.Join(env.Get("SOHO_FAKECLI_CONFIG"), "herdr.json"))
	if err != nil {
		t.Fatal(err)
	}
	for _, call := range calls {
		if len(call.Argv) > 1 && call.Argv[0] == "pane" && call.Argv[1] == "close" {
			t.Fatalf("an undrained group still closed the pane: %v", call.Argv)
		}
	}
}

func TestLegacyGeminiNaturalDepartureRefusesUnavailableObservation(t *testing.T) {
	id := legacyTestIdentity()
	state, root, env, svc := legacyCloseFixture(t, id, false)
	legacyGroupDrain = func(context.Context, int, time.Duration) error { return fmt.Errorf("snapshot unavailable") }
	handled, closed, err := tryManagedLegacyGeminiClose(state, legacyTestPane, "gemini", env, svc)
	if err == nil || !handled || closed {
		t.Fatalf("unavailable observation handled=%t closed=%t err=%v", handled, closed, err)
	}
	assertLegacyNaturalRefusalKeepsState(t, state, root)
}

func TestLegacyGeminiNaturalDepartureRechecksShellAfterDrain(t *testing.T) {
	id := legacyTestIdentity()
	shellOnly := `{"result":{"process_info":{"pane_id":"w1:p2","shell_pid":9,"foreground_process_group_id":9,"foreground_processes":[{"pid":9}]}}}`
	foreign := `{"result":{"process_info":{"pane_id":"w1:p2","shell_pid":9,"foreground_process_group_id":9,"foreground_processes":[{"pid":9},{"pid":77}]}}}`
	state, root, env, svc := legacyCloseFixture(t, id, false, shellOnly, foreign)
	observed := 0
	legacyGroupDrain = func(context.Context, int, time.Duration) error { observed++; return nil }
	handled, closed, err := tryManagedLegacyGeminiClose(state, legacyTestPane, "gemini", env, svc)
	if err == nil || !handled || closed {
		t.Fatalf("replacement after drain handled=%t closed=%t err=%v", handled, closed, err)
	}
	if observed != 1 {
		t.Fatalf("drain calls=%d, want one observation before the replacement check", observed)
	}
	assertLegacyNaturalRefusalKeepsState(t, state, root)
}

func TestLegacyGeminiNaturalDepartureKeepsStateOnLateShellProof(t *testing.T) {
	state, root, env, svc := legacyCloseFixture(t, legacyTestIdentity(), false)
	env["SOHO_LEGACY_GEMINI_CLOSE_MS"] = "1500"
	var drainContext context.Context
	legacyGroupDrain = func(ctx context.Context, _ int, _ time.Duration) error {
		drainContext = ctx
		return nil
	}
	originalReader := legacyShellStartReader
	lateProof := false
	legacyShellStartReader = func(pid int, env platform.Env) (string, string, platform.ProcLiveness) {
		if drainContext != nil {
			<-drainContext.Done()
			lateProof = true
		}
		return originalReader(pid, env)
	}
	handled, closed, err := tryManagedLegacyGeminiClose(state, legacyTestPane, "gemini", env, svc)
	if !lateProof || !errors.Is(err, context.DeadlineExceeded) || !handled || closed {
		t.Fatalf("late shell proof observed=%t handled=%t closed=%t err=%v", lateProof, handled, closed, err)
	}
	assertLegacyNaturalRefusalKeepsState(t, state, root)
}

func TestLegacyGeminiCooperativeCloseDoesNotUsePassiveDrain(t *testing.T) {
	id := legacyTestIdentity()
	state, _, env, svc := legacyCloseFixture(t, id, true)
	legacyGroupDrain = func(context.Context, int, time.Duration) error {
		t.Fatal("the owned cooperative path must not use the passive natural-departure drain")
		return nil
	}
	handled, closed, err := tryManagedLegacyGeminiClose(state, legacyTestPane, "gemini", env, svc)
	if err != nil || !handled || !closed {
		t.Fatalf("cooperative close handled=%t closed=%t err=%v", handled, closed, err)
	}
}

func TestLegacyGeminiNaturalDepartureRefusesClaimReplacedDuringDrain(t *testing.T) {
	for _, tc := range []struct {
		name   string
		mutate func(*workerexit.LegacyLaunch)
	}{
		{"receipt identity", func(launch *workerexit.LegacyLaunch) { launch.Identity.Nonce = strings.Repeat("b", 32) }},
		{"workspace", func(launch *workerexit.LegacyLaunch) { launch.Workspace = "different-workspace" }},
		{"opening shell", func(launch *workerexit.LegacyLaunch) { launch.ShellStart = "different-shell-start" }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			state, root, env, svc := legacyCloseFixture(t, legacyTestIdentity(), false)
			legacyGroupDrain = func(context.Context, int, time.Duration) error {
				current, err := workerexit.LookupLegacyLaunch(state, legacyTestPane)
				if err != nil {
					t.Fatal(err)
				}
				tc.mutate(current)
				if err := workerexit.RecordLegacyLaunch(state, legacyTestPane, current); err != nil {
					t.Fatal(err)
				}
				return nil
			}
			handled, closed, err := tryManagedLegacyGeminiClose(state, legacyTestPane, "gemini", env, svc)
			if err == nil || !handled || closed {
				t.Fatalf("replaced claim during drain handled=%t closed=%t err=%v", handled, closed, err)
			}
			assertLegacyNaturalRefusalKeepsState(t, state, root)
		})
	}
}

func TestLegacyGeminiNaturalDepartureRefusesAssetReplacedDuringDrain(t *testing.T) {
	id := legacyTestIdentity()
	state, root, env, svc := legacyCloseFixture(t, id, false)
	legacyGroupDrain = func(context.Context, int, time.Duration) error {
		current, err := workerexit.LookupLegacyLaunch(state, legacyTestPane)
		if err != nil {
			t.Fatal(err)
		}
		path := filepath.Join(root, workerexit.ReceiptFile)
		if err := os.Rename(path, filepath.Join(root, "retired-receipt")); err != nil {
			t.Fatal(err)
		}
		writeLegacyArtifacts(t, root, current.Identity, false)
		return nil
	}
	handled, closed, err := tryManagedLegacyGeminiClose(state, legacyTestPane, "gemini", env, svc)
	if err == nil || !handled || closed {
		t.Fatalf("replaced asset during drain handled=%t closed=%t err=%v", handled, closed, err)
	}
	assertLegacyNaturalRefusalKeepsState(t, state, root)
}

func TestLegacyGeminiNaturalDepartureRefusesReceiptRewrittenDuringDrain(t *testing.T) {
	id := legacyTestIdentity()
	state, root, env, svc := legacyCloseFixture(t, id, false)
	legacyGroupDrain = func(context.Context, int, time.Duration) error {
		path := filepath.Join(root, workerexit.ReceiptFile)
		before, err := os.Stat(path)
		if err != nil {
			t.Fatal(err)
		}
		id.Nonce = strings.Repeat("b", 32)
		writeLegacyArtifacts(t, root, id, false)
		after, err := os.Stat(path)
		if err != nil || !os.SameFile(before, after) {
			t.Fatalf("the receipt should be rewritten in place: %v", err)
		}
		return nil
	}
	handled, closed, err := tryManagedLegacyGeminiClose(state, legacyTestPane, "gemini", env, svc)
	if err == nil || !strings.Contains(err.Error(), "receipt changed") || !handled || closed {
		t.Fatalf("rewritten receipt during drain handled=%t closed=%t err=%v", handled, closed, err)
	}
	assertLegacyNaturalRefusalKeepsState(t, state, root)
}

func TestLegacyGeminiLateCompletionAfterAdmissionClosesAndCleans(t *testing.T) {
	id := legacyTestIdentity()
	state, root, env, svc := legacyCloseFixture(t, id, false)
	// The launch is admitted at this point (the index records it); the
	// completion marker is published later, with its proof created at the same
	// time.
	body, err := json.Marshal(workerexit.LegacyCompletion{Version: workerexit.Version, Identity: id, PGID: id.SupervisorPID, ExitCode: 143})
	if err != nil {
		t.Fatal(err)
	}
	completionPath := filepath.Join(root, workerexit.LegacyCompletionFile)
	if err := os.WriteFile(completionPath, append(body, '\n'), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Link(completionPath, filepath.Join(root, ".proof", "completion")); err != nil {
		t.Fatal(err)
	}
	handled, closed, err := tryManagedLegacyGeminiClose(state, legacyTestPane, "gemini", env, svc)
	if err != nil || !handled || !closed {
		t.Fatalf("handled=%t closed=%t err=%v", handled, closed, err)
	}
	if _, err := os.Lstat(completionPath); err == nil {
		t.Fatal("late completion leaf was not cleaned")
	}
	if _, err := os.Lstat(root); !os.IsNotExist(err) {
		t.Fatalf("late completion close left the root: %v", err)
	}
	if _, err := workerexit.LookupLegacyLaunch(state, legacyTestPane); err == nil {
		t.Fatal("late completion close kept the index")
	}
}

func TestLegacyGeminiOldRecordLackingProofIsUnproven(t *testing.T) {
	id := legacyTestIdentity()
	state, root, env, svc := legacyCloseFixture(t, id, true)
	// Strip the proof metadata and the anchor files to simulate a record and
	// root written before the proof design existed.
	launch, err := workerexit.LookupLegacyLaunch(state, legacyTestPane)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.RemoveAll(filepath.Join(root, ".proof")); err != nil {
		t.Fatal(err)
	}
	if err := os.Remove(filepath.Join(root, "claim", "marker")); err != nil {
		t.Fatal(err)
	}
	launch.ProofVersion = 0
	launch.ProofRootID = ""
	launch.ProofToken = ""
	if err := workerexit.RecordLegacyLaunch(state, legacyTestPane, launch); err != nil {
		t.Fatal(err)
	}
	// The old record still decodes.
	stored, err := workerexit.LookupLegacyLaunch(state, legacyTestPane)
	if err != nil {
		t.Fatalf("the old record no longer decodes: %v", err)
	}
	if stored.ProofVersion != 0 || stored.ProofRootID != "" || stored.ProofToken != "" {
		t.Fatalf("an old record was adopted: proof_version=%d proof_root_id=%q proof_root_token=%q", stored.ProofVersion, stored.ProofRootID, stored.ProofToken)
	}
	// The close path refuses rather than closing a replacement pane.
	handled, closed, err := tryManagedLegacyGeminiClose(state, legacyTestPane, "gemini", env, svc)
	if err == nil || !handled || closed {
		t.Fatalf("old record handled=%t closed=%t err=%v", handled, closed, err)
	}
	// The index remains intact after refusal.
	if _, err := workerexit.LookupLegacyLaunch(state, legacyTestPane); err != nil {
		t.Fatalf("refusal destroyed the old index: %v", err)
	}
	// Cleanup preserves everything and keeps the record.
	stored, err = workerexit.LookupLegacyLaunch(state, legacyTestPane)
	if err != nil {
		t.Fatal(err)
	}
	preserved, err := workerexit.DiscardLegacyLaunch(state, legacyTestPane, stored.ID)
	if err != nil {
		t.Fatal(err)
	}
	if len(preserved) == 0 {
		t.Fatal("a legacy record was cleaned despite having no proof")
	}
	if _, err := workerexit.LookupLegacyLaunch(state, legacyTestPane); err != nil {
		t.Fatalf("cleanup destroyed the old index: %v", err)
	}
	if _, err := os.Lstat(root); err != nil {
		t.Fatalf("cleanup removed an unproven root: %v", err)
	}
}

func TestLegacyGeminiDiscardRefusesReplacedProofDirectory(t *testing.T) {
	id := legacyTestIdentity()
	state, root, _, _ := legacyCloseFixture(t, id, false)
	if err := os.RemoveAll(filepath.Join(root, ".proof")); err != nil {
		t.Fatal(err)
	}
	// A same-name replacement proof directory holding a foreign entry.
	replacement := filepath.Join(root, ".proof")
	if err := os.Mkdir(replacement, 0o700); err != nil {
		t.Fatal(err)
	}
	foreign := filepath.Join(replacement, "foreign")
	if err := os.WriteFile(foreign, []byte("keep\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	// Simulate inode reuse deterministically: rewrite the record's proof
	// directory identity to the replacement directory's current dev:inode,
	// exactly what a freed-and-recycled ext4 inode hands back. The identity
	// check alone then passes, and only the token the original proof
	// directory held can refuse the replacement.
	replacementID := workerexit.LegacyNodeID(replacement)
	if replacementID == "" {
		t.Skip("no inode identity on this platform: cannot simulate proof-directory inode reuse")
	}
	launch, err := workerexit.LookupLegacyLaunch(state, legacyTestPane)
	if err != nil {
		t.Fatal(err)
	}
	if launch.ProofVersion == 0 || launch.ProofToken == "" {
		t.Fatalf("the prepared record does not pin a proof token: version=%d token=%q", launch.ProofVersion, launch.ProofToken)
	}
	launch.ProofRootID = replacementID
	if err := workerexit.RecordLegacyLaunch(state, legacyTestPane, launch); err != nil {
		t.Fatal(err)
	}
	stored, err := workerexit.LookupLegacyLaunch(state, legacyTestPane)
	if err != nil {
		t.Fatal(err)
	}
	if stored.ProofRootID != replacementID {
		t.Fatalf("the record does not carry the replacement dev:inode: %q want %q", stored.ProofRootID, replacementID)
	}
	preserved, err := workerexit.DiscardLegacyLaunch(state, legacyTestPane, stored.ID)
	if err != nil {
		t.Fatal(err)
	}
	if len(preserved) == 0 {
		t.Fatal("a mismatched proof directory was discarded")
	}
	for _, leaf := range []string{workerexit.ReceiptFile, "claim", workerexit.SocketFile, ".proof"} {
		found := false
		for _, name := range preserved {
			if name == leaf {
				found = true
			}
		}
		if !found {
			t.Fatalf("preserved list does not name the %s proof dir leaf: %v", leaf, preserved)
		}
	}
	if _, err := os.Lstat(foreign); err != nil {
		t.Fatalf("the foreign proof entry was removed: %v", err)
	}
	if _, err := os.Lstat(root); err != nil {
		t.Fatalf("a refused cleanup removed the root: %v", err)
	}
	if _, err := workerexit.LookupLegacyLaunch(state, legacyTestPane); err != nil {
		t.Fatalf("refusal destroyed the index: %v", err)
	}
}

// TestLegacyGeminiOldProofVersionRecordsAreUnproven keeps the conservative
// path for records that do not carry the current proof design: they decode,
// but they never become a positive match, no matter how well their recorded
// identities fit the disk. A record whose token field is empty is refused
// even when the proof directory on disk still carries a valid token leaf.
func TestLegacyGeminiOldProofVersionRecordsAreUnproven(t *testing.T) {
	for _, tc := range []struct {
		name       string
		version    int // -1 keeps the version the capture pinned
		dropTok    bool
		wantRefuse string // the preserved name the refusal must name
	}{
		// The version 1 design pinned the proof directory by dev:inode
		// only; on disk everything still matches, and it must still be
		// refused: dev:inode alone cannot survive inode reuse. An
		// unproven record refuses at the root.
		{"version1WithoutToken", 1, true, "root"},
		// A record restamped to an older version while carrying a token:
		// the version gate alone refuses it, even though every on-disk
		// identity including the token leaf matches.
		{"version1RestampedWithToken", 1, false, "root"},
		// A current-version record whose token field is empty: a record
		// without a token is never a positive match; the refusal names
		// the proof directory it cannot authenticate.
		{"currentVersionMissingToken", -1, true, ".proof"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			id := legacyTestIdentity()
			state, root, _, _ := legacyCloseFixture(t, id, false)
			if workerexit.LegacyNodeID(filepath.Join(root, ".proof")) == "" {
				t.Skip("no inode identity on this platform: the proof design never pins here")
			}
			launch, err := workerexit.LookupLegacyLaunch(state, legacyTestPane)
			if err != nil {
				t.Fatal(err)
			}
			if launch.ProofVersion == 0 || launch.ProofToken == "" {
				t.Fatalf("the prepared record does not pin a proof token: version=%d token=%q", launch.ProofVersion, launch.ProofToken)
			}
			if tc.version >= 0 {
				launch.ProofVersion = tc.version
			}
			if tc.dropTok {
				launch.ProofToken = ""
			}
			if err := workerexit.RecordLegacyLaunch(state, legacyTestPane, launch); err != nil {
				t.Fatal(err)
			}
			stored, err := workerexit.LookupLegacyLaunch(state, legacyTestPane)
			if err != nil {
				t.Fatal(err)
			}
			preserved, err := workerexit.DiscardLegacyLaunch(state, legacyTestPane, stored.ID)
			if err != nil {
				t.Fatal(err)
			}
			if len(preserved) == 0 {
				t.Fatalf("an unproven record was cleaned: %+v", stored)
			}
			found := false
			for _, name := range preserved {
				if name == tc.wantRefuse {
					found = true
				}
			}
			if !found {
				t.Fatalf("preserved list does not name %s: %v", tc.wantRefuse, preserved)
			}
			for _, leaf := range []string{workerexit.ReceiptFile, "claim", workerexit.SocketFile} {
				if _, err := os.Lstat(filepath.Join(root, leaf)); err != nil {
					t.Fatalf("an unproven cleanup removed %s: %v", leaf, err)
				}
			}
			if _, err := os.Lstat(filepath.Join(root, ".proof", "root-token")); err != nil {
				t.Fatalf("an unproven cleanup removed the token leaf: %v", err)
			}
			if _, err := os.Lstat(root); err != nil {
				t.Fatalf("an unproven cleanup removed the root: %v", err)
			}
			if _, err := workerexit.LookupLegacyLaunch(state, legacyTestPane); err != nil {
				t.Fatalf("the refusal destroyed the index: %v", err)
			}
		})
	}
}

// TestLegacyGeminiDiscardRefusesHostileProofTokenFile treats the token leaf
// as untrusted input: every deviation — absent, wrong content, a symlink
// even with the right bytes, oversized content, a widened mode — refuses the
// cleanup, on every platform where the proof design pins (deterministic: the
// proof directory itself is never recreated, so no inode reuse is assumed in
// either direction).
func TestLegacyGeminiDiscardRefusesHostileProofTokenFile(t *testing.T) {
	for _, tc := range []string{"missing", "wrong-content", "symlink", "oversized", "widened-mode"} {
		t.Run(tc, func(t *testing.T) {
			id := legacyTestIdentity()
			state, root, _, _ := legacyCloseFixture(t, id, false)
			tokenPath := filepath.Join(root, ".proof", "root-token")
			if workerexit.LegacyNodeID(filepath.Join(root, ".proof")) == "" {
				t.Skip("no inode identity on this platform: the proof design never pins here")
			}
			launch, err := workerexit.LookupLegacyLaunch(state, legacyTestPane)
			if err != nil {
				t.Fatal(err)
			}
			if launch.ProofToken == "" {
				t.Fatal("the prepared record does not pin a proof token")
			}
			switch tc {
			case "missing":
				if err := os.Remove(tokenPath); err != nil {
					t.Fatal(err)
				}
			case "wrong-content":
				if err := os.WriteFile(tokenPath, []byte(strings.Repeat("f", len(launch.ProofToken))), 0o600); err != nil {
					t.Fatal(err)
				}
			case "symlink":
				target := filepath.Join(root, "token-target")
				if err := os.WriteFile(target, []byte(launch.ProofToken), 0o600); err != nil {
					t.Fatal(err)
				}
				if err := os.Remove(tokenPath); err != nil {
					t.Fatal(err)
				}
				if err := os.Symlink("token-target", tokenPath); err != nil {
					t.Fatal(err)
				}
			case "oversized":
				if err := os.WriteFile(tokenPath, []byte(launch.ProofToken+strings.Repeat("0", 512)), 0o600); err != nil {
					t.Fatal(err)
				}
			case "widened-mode":
				if err := os.Chmod(tokenPath, 0o644); err != nil {
					t.Fatal(err)
				}
			}
			preserved, err := workerexit.DiscardLegacyLaunch(state, legacyTestPane, launch.ID)
			if err != nil {
				t.Fatal(err)
			}
			if len(preserved) == 0 {
				t.Fatal("a hostile proof token file was accepted")
			}
			for _, want := range []string{".proof", workerexit.ReceiptFile, "claim", workerexit.SocketFile} {
				found := false
				for _, name := range preserved {
					if name == want {
						found = true
					}
				}
				if !found {
					t.Fatalf("preserved list does not name %s: %v", want, preserved)
				}
			}
			if tc == "symlink" {
				if _, err := os.Lstat(filepath.Join(root, "token-target")); err != nil {
					t.Fatalf("the symlink target was removed: %v", err)
				}
			}
			if _, err := os.Lstat(root); err != nil {
				t.Fatalf("a refused cleanup removed the root: %v", err)
			}
			if _, err := workerexit.LookupLegacyLaunch(state, legacyTestPane); err != nil {
				t.Fatalf("the refusal destroyed the index: %v", err)
			}
		})
	}
}

// TestLegacyGeminiClaimRetryAfterForeignEntryPreservesMarker puts an
// unknown entry alongside the real claim marker, requires the cleanup to
// refuse while keeping both the marker and its retained proof, then removes
// the test-owned entry and asserts the retry retires the claim exactly.
func TestLegacyGeminiClaimRetryAfterForeignEntryPreservesMarker(t *testing.T) {
	id := legacyTestIdentity()
	state, root, _, _ := legacyCloseFixture(t, id, false)
	foreign := filepath.Join(root, "claim", "foreign")
	if err := os.WriteFile(foreign, []byte("foreign\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	markerPath := filepath.Join(root, "claim", "marker")
	before, err := os.ReadFile(markerPath)
	if err != nil {
		t.Fatal(err)
	}
	launch, err := workerexit.LookupLegacyLaunch(state, legacyTestPane)
	if err != nil {
		t.Fatal(err)
	}
	preserved, err := workerexit.DiscardLegacyLaunch(state, legacyTestPane, launch.ID)
	if err != nil {
		t.Fatal(err)
	}
	found := false
	for _, name := range preserved {
		if name == "claim" {
			found = true
		}
	}
	if !found {
		t.Fatalf("the unknown entry did not refuse the claim cleanup: %v", preserved)
	}
	// Both original claim marker names stay, byte-for-byte.
	after, err := os.ReadFile(markerPath)
	if err != nil || string(after) != string(before) {
		t.Fatalf("the marker was consumed despite the unknown entry: after=%q err=%v", after, err)
	}
	if _, err := os.Lstat(filepath.Join(root, ".proof", "claim-marker")); err != nil {
		t.Fatalf("the retained proof was dropped before the directory was retired: %v", err)
	}
	if _, err := os.Lstat(foreign); err != nil {
		t.Fatalf("the test-owned unknown entry was removed: %v", err)
	}
	// Remove the unknown entry and retry: the claim retires exactly.
	if err := os.Remove(foreign); err != nil {
		t.Fatal(err)
	}
	launch, err = workerexit.LookupLegacyLaunch(state, legacyTestPane)
	if err != nil {
		t.Fatal(err)
	}
	preserved, err = workerexit.DiscardLegacyLaunch(state, legacyTestPane, launch.ID)
	if err != nil {
		t.Fatal(err)
	}
	if len(preserved) != 0 {
		t.Fatalf("a retry after the foreign entry was removed still preserved: %v", preserved)
	}
	if _, err := os.Lstat(root); !os.IsNotExist(err) {
		t.Fatalf("the retried cleanup left the owned root behind: %v", err)
	}
	if _, err := workerexit.LookupLegacyLaunch(state, legacyTestPane); err == nil {
		t.Fatal("the retried cleanup kept the index behind")
	}
}

// assertLegacyClaimPreserved checks that a discard kept the marker-less claim,
// the retained marker proof, the owned root and the index.
func assertLegacyClaimPreserved(t *testing.T, state, root string, preserved []string) {
	t.Helper()
	found := false
	for _, name := range preserved {
		if name == "claim" {
			found = true
		}
	}
	if !found {
		t.Fatalf("a marker-less claim was not preserved: %v", preserved)
	}
	if _, err := os.Lstat(filepath.Join(root, "claim")); err != nil {
		t.Fatalf("the marker-less claim directory was removed: %v", err)
	}
	if _, err := os.Lstat(filepath.Join(root, ".proof", "claim-marker")); err != nil {
		t.Fatalf("the retained proof was dropped for a preserved claim: %v", err)
	}
	if _, err := os.Lstat(root); err != nil {
		t.Fatalf("the owned root was removed with an unproven claim: %v", err)
	}
	if _, err := workerexit.LookupLegacyLaunch(state, legacyTestPane); err != nil {
		t.Fatalf("the cleanup dropped the index with an unproven claim: %v", err)
	}
}

// TestLegacyGeminiClaimRetiredStatePreservesNonEmptyDirectory simulates a
// cleanup interrupted after the marker was consumed but before the directory
// was retired, with an unproven entry left behind. The retry keeps the
// marker-less claim, and it still keeps it once the entry is gone: nothing
// recorded proves which directory the producer created.
func TestLegacyGeminiClaimRetiredStatePreservesNonEmptyDirectory(t *testing.T) {
	id := legacyTestIdentity()
	state, root, _, _ := legacyCloseFixture(t, id, false)
	claimPath := filepath.Join(root, "claim")
	if err := os.Remove(filepath.Join(claimPath, "marker")); err != nil {
		t.Fatal(err)
	}
	foreign := filepath.Join(claimPath, "foreign")
	if err := os.WriteFile(foreign, []byte("foreign\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	launch, err := workerexit.LookupLegacyLaunch(state, legacyTestPane)
	if err != nil {
		t.Fatal(err)
	}
	preserved, err := workerexit.DiscardLegacyLaunch(state, legacyTestPane, launch.ID)
	if err != nil {
		t.Fatal(err)
	}
	assertLegacyClaimPreserved(t, state, root, preserved)
	if _, err := os.Lstat(foreign); err != nil {
		t.Fatalf("the test-owned foreign entry was removed: %v", err)
	}
	if err := os.Remove(foreign); err != nil {
		t.Fatal(err)
	}
	launch, err = workerexit.LookupLegacyLaunch(state, legacyTestPane)
	if err != nil {
		t.Fatal(err)
	}
	preserved, err = workerexit.DiscardLegacyLaunch(state, legacyTestPane, launch.ID)
	if err != nil {
		t.Fatal(err)
	}
	assertLegacyClaimPreserved(t, state, root, preserved)
}

// TestLegacyGeminiClaimRetiredStateRefusesUnprovenEmptyDirectory covers an
// empty claim directory without the producer's marker: whether it is the
// original directory after an interruption between the marker unlink and the
// rmdir, or a fresh directory put in its place, the cleanup preserves it.
func TestLegacyGeminiClaimRetiredStateRefusesUnprovenEmptyDirectory(t *testing.T) {
	for _, replace := range []bool{false, true} {
		name := "original"
		if replace {
			name = "replaced"
		}
		t.Run(name, func(t *testing.T) {
			id := legacyTestIdentity()
			state, root, _, _ := legacyCloseFixture(t, id, false)
			claimPath := filepath.Join(root, "claim")
			if replace {
				if err := os.RemoveAll(claimPath); err != nil {
					t.Fatal(err)
				}
				if err := os.Mkdir(claimPath, 0o700); err != nil {
					t.Fatal(err)
				}
			} else if err := os.Remove(filepath.Join(claimPath, "marker")); err != nil {
				t.Fatal(err)
			}
			launch, err := workerexit.LookupLegacyLaunch(state, legacyTestPane)
			if err != nil {
				t.Fatal(err)
			}
			preserved, err := workerexit.DiscardLegacyLaunch(state, legacyTestPane, launch.ID)
			if err != nil {
				t.Fatal(err)
			}
			assertLegacyClaimPreserved(t, state, root, preserved)
		})
	}
}

// TestLegacyGeminiMissingProofDirectoryReportsLeavesOnly covers the confirmed
// absence of the proof directory: the preserved list names the leaves that
// are actually present and never reports an absent .proof file.
func TestLegacyGeminiMissingProofDirectoryReportsLeavesOnly(t *testing.T) {
	id := legacyTestIdentity()
	state, root, _, _ := legacyCloseFixture(t, id, false)
	if err := os.RemoveAll(filepath.Join(root, ".proof")); err != nil {
		t.Fatal(err)
	}
	launch, err := workerexit.LookupLegacyLaunch(state, legacyTestPane)
	if err != nil {
		t.Fatal(err)
	}
	preserved, err := workerexit.DiscardLegacyLaunch(state, legacyTestPane, launch.ID)
	if err != nil {
		t.Fatal(err)
	}
	for _, name := range preserved {
		if name == ".proof" {
			t.Fatalf("absent .proof was reported as preserved: %v", preserved)
		}
	}
	// Every existing leaf is reported truthfully.
	for _, leaf := range []string{workerexit.ReceiptFile, workerexit.SocketFile, workerexit.LegacyChildIdentityFile, "claim", "gemini"} {
		found := false
		for _, name := range preserved {
			if name == leaf {
				found = true
			}
		}
		if !found {
			t.Fatalf("present leaf %s is missing from preserved list: %v", leaf, preserved)
		}
	}
	// The index and the root are kept: unproven assets are never cleaned.
	if _, err := workerexit.LookupLegacyLaunch(state, legacyTestPane); err != nil {
		t.Fatalf("refusal destroyed the index: %v", err)
	}
	if _, err := os.Lstat(root); err != nil {
		t.Fatalf("refusal removed the root: %v", err)
	}
}

// TestLegacyGeminiEmptyRootWithMissingProofIsKept covers the case where the
// proof directory is absent and no leaf remains: the empty root is kept and
// reported truthfully, never retired on the recorded RootID alone.
func TestLegacyGeminiEmptyRootWithMissingProofIsKept(t *testing.T) {
	id := legacyTestIdentity()
	state, root, _, _ := legacyCloseFixture(t, id, false)
	launch, err := workerexit.LookupLegacyLaunch(state, legacyTestPane)
	if err != nil {
		t.Fatal(err)
	}
	// Remove .proof and every owned leaf by hand.
	if err := os.RemoveAll(filepath.Join(root, ".proof")); err != nil {
		t.Fatal(err)
	}
	claimPath := filepath.Join(root, "claim")
	if err := os.Remove(filepath.Join(claimPath, "marker")); err != nil {
		t.Fatal(err)
	}
	for _, leaf := range []string{claimPath, filepath.Join(root, workerexit.SocketFile), filepath.Join(root, workerexit.ReceiptFile), filepath.Join(root, workerexit.LegacyChildIdentityFile), filepath.Join(root, "gemini"), filepath.Join(root, "legacy-launch-v1.json")} {
		if err := os.Remove(leaf); err != nil {
			t.Fatal(err)
		}
	}
	preserved, err := workerexit.DiscardLegacyLaunch(state, legacyTestPane, launch.ID)
	if err != nil {
		t.Fatal(err)
	}
	if len(preserved) != 1 || preserved[0] != "root" {
		t.Fatalf("an empty unproven root was reported as %v, want exactly [root]", preserved)
	}
	if _, err := os.Lstat(root); err != nil {
		t.Fatalf("an empty unproven root was removed: %v", err)
	}
	if _, err := workerexit.LookupLegacyLaunch(state, legacyTestPane); err != nil {
		t.Fatalf("refusal destroyed the index: %v", err)
	}
}
