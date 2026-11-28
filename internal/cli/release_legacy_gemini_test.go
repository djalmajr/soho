package cli

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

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

func legacyCloseFixture(t *testing.T, id workerexit.Identity, completion bool) (string, string, platform.Env, transport.Services) {
	t.Helper()
	env, _ := commandFixture(t)
	state := filepath.Join(env.Get("SOHO_DIR"), "ws")
	if err := os.MkdirAll(state, 0o700); err != nil {
		t.Fatal(err)
	}
	launch, err := workerexit.PrepareLegacyLaunch(state, "ws", "/bin/echo", "/bin/date")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(launch.Root) })
	launch.Identity = id
	launch.PGID = id.SupervisorPID
	if err := workerexit.RecordLegacyLaunch(state, legacyTestPane, launch); err != nil {
		t.Fatal(err)
	}
	writeLegacyArtifacts(t, launch.Root, id, completion)
	fakeDir := t.TempDir()
	if _, err := fakecli.Install(t, fakeDir, "herdr", []fakecli.Rule{
		{Argv: []string{"pane", "process-info", "--pane", legacyTestPane}, Stdout: `{"result":{"process_info":{"foreground_processes":[{"pid":9}]}}}`},
		{Argv: []string{"pane", "close", legacyTestPane}},
	}); err != nil {
		t.Fatal(err)
	}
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

func TestLegacyGeminiCloseIgnoresOtherKinds(t *testing.T) {
	handled, closed, err := tryManagedLegacyGeminiClose("", legacyTestPane, "grok", platform.Env{}, transport.Services{})
	if err != nil || handled || closed {
		t.Fatalf("handled=%t closed=%t err=%v", handled, closed, err)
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
