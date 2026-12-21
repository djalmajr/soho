package cli

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/djalmajr/soho/internal/core"
	"github.com/djalmajr/soho/internal/platform"
	"github.com/djalmajr/soho/internal/taskreport"
	"github.com/djalmajr/soho/internal/testutil"
	"github.com/djalmajr/soho/internal/testutil/fakecli"
)

func newCleanWaitFixture(t *testing.T) (platform.Env, string) {
	t.Helper()
	env, _ := commandFixture(t)
	state := filepath.Join(env.Get("SOHO_DIR"), "ws")
	if err := os.MkdirAll(filepath.Join(state, "wait"), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Join(state, "reports"), 0o700); err != nil {
		t.Fatal(err)
	}
	row := releaseRow("worker", "p-worker", "1", "implementer", false, "/tmp/work")
	if err := os.WriteFile(filepath.Join(state, "agents.tsv"), []byte("# header\n"+row+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	report := filepath.Join(state, "reports", "worker.md")
	body := "# Report\n\n## Files changed\n- internal/core/state.go: fixed\n"
	if err := os.WriteFile(report, []byte(body), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(core.LastReportPath(state, "worker"), []byte(report+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	pointer, err := json.Marshal(map[string]any{
		"version": 1, "task_report": report, "current": report, "history": []string{}, "role": "implementer",
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(state, "task-report-worker.json"), pointer, 0o600); err != nil {
		t.Fatal(err)
	}
	fakeDir := t.TempDir()
	if _, err := fakecli.Install(t, fakeDir, "herdr", []fakecli.Rule{
		{Argv: []string{"agent", "list"}, Stdout: `{"result":{"agents":[]}}`},
	}); err != nil {
		t.Fatal(err)
	}
	env = withFakeCLI(env, fakeDir)
	env["HERDR_ENV"] = "1"
	return env, state
}

func TestCleanKeepsChangedRowAndArtifacts(t *testing.T) {
	env, state := newCleanWaitFixture(t)
	row := core.RosterLine(state, "worker")
	changed := strings.Replace(row, "\tnow\t", "\tchanged-start\t", 1)
	if changed == row {
		t.Fatalf("fixture row did not contain the started field: %q", row)
	}
	waitPath := filepath.Join(state, "wait", "worker.json")
	if err := os.WriteFile(waitPath, []byte("wait-bytes\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	lastPath := core.LastReportPath(state, "worker")
	lastBefore, err := os.ReadFile(lastPath)
	if err != nil {
		t.Fatal(err)
	}
	hookCalled := false
	var hookErr error
	oldHook := cleanBeforeRemoveHook
	cleanBeforeRemoveHook = func(line string) {
		hookCalled = true
		core.WithRosterLock(state, func() {
			path := filepath.Join(state, "agents.tsv")
			raw, err := os.ReadFile(path)
			if err != nil {
				hookErr = err
				return
			}
			updated := strings.Replace(string(raw), row, changed, 1)
			if updated == string(raw) {
				hookErr = os.ErrInvalid
				return
			}
			hookErr = os.WriteFile(path, []byte(updated), 0o600)
		})
	}
	t.Cleanup(func() { cleanBeforeRemoveHook = oldHook })
	code, out, errOut := runCommandOutput(t, []string{"clean"}, env)
	if !hookCalled || hookErr != nil {
		t.Fatalf("changed-row hook called=%v err=%v", hookCalled, hookErr)
	}
	if code != 4 || !strings.Contains(errOut, "could not remove the verified roster row") {
		t.Fatalf("clean exit=%d stdout=%q stderr=%q; want the changed-row refusal", code, out, errOut)
	}
	if got := core.RosterLine(state, "worker"); got != changed {
		t.Fatalf("changed row was not preserved: got %q want %q", got, changed)
	}
	lastAfter, err := os.ReadFile(lastPath)
	if err != nil || string(lastAfter) != string(lastBefore) {
		t.Fatalf("last-report changed: bytes=%q err=%v", lastAfter, err)
	}
	waitAfter, err := os.ReadFile(waitPath)
	if err != nil || string(waitAfter) != "wait-bytes\n" {
		t.Fatalf("wait marker changed: bytes=%q err=%v", waitAfter, err)
	}
	if strings.Contains(out, "dropped gone agent worker") {
		t.Fatalf("clean reported dropping the changed row: %q", out)
	}
}

func TestCleanAlreadyGoneRowWarnsAndKeepsArtifacts(t *testing.T) {
	env, state := newCleanWaitFixture(t)
	row := core.RosterLine(state, "worker")
	waitPath := filepath.Join(state, "wait", "worker.json")
	if err := os.WriteFile(waitPath, []byte("wait-bytes\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	oldHook := cleanBeforeRemoveHook
	cleanBeforeRemoveHook = func(line string) {
		core.WithRosterLock(state, func() {
			path := filepath.Join(state, "agents.tsv")
			raw, err := os.ReadFile(path)
			if err != nil {
				return
			}
			updated := strings.Replace(string(raw), row+"\n", "", 1)
			_ = os.WriteFile(path, []byte(updated), 0o600)
		})
	}
	t.Cleanup(func() { cleanBeforeRemoveHook = oldHook })
	code, out, errOut := runCommandOutput(t, []string{"clean"}, env)
	if code != 0 || !strings.Contains(errOut, "changed or is already gone") {
		t.Fatalf("clean exit=%d stdout=%q stderr=%q; want the already-gone warning", code, out, errOut)
	}
	if got := core.RosterLine(state, "worker"); got != "" {
		t.Fatalf("the already-gone row was recreated: %q", got)
	}
	if _, err := os.Stat(core.LastReportPath(state, "worker")); err != nil {
		t.Fatalf("last-report was removed with the already-gone row: %v", err)
	}
	if _, err := os.Stat(waitPath); err != nil {
		t.Fatalf("wait marker was removed with the already-gone row: %v", err)
	}
}

func TestCleanUnreadableRosterRefuses(t *testing.T) {
	env, state := newCleanWaitFixture(t)
	deny := testutil.DenyFileReads(t, filepath.Join(state, "agents.tsv"))
	code, out, errOut := runCommandOutput(t, []string{"clean"}, env)
	deny()
	if code != 4 || !strings.Contains(errOut, "roster is unreadable") {
		t.Fatalf("clean exit=%d stdout=%q stderr=%q; want the unreadable-roster refusal", code, out, errOut)
	}
}

func TestCleanThenWaitDoesNotSettleRetiredTaskReport(t *testing.T) {
	env, state := newCleanWaitFixture(t)
	code, out, errOut := runCommandOutput(t, []string{"clean"}, env)
	if code != 0 {
		t.Fatalf("clean exit=%d stdout=%q stderr=%q", code, out, errOut)
	}
	pointer := taskreport.ReadTaskReportPointer(state, "worker")
	if pointer == nil {
		t.Fatal("clean removed the task pointer instead of retiring it")
	}
	current, _ := pointer.Get("current")
	if current != "" {
		t.Fatalf("clean left the old task current=%q", current)
	}
	code, out, errOut = runCommandOutput(t, []string{"wait", "worker", "--timeout", "100"}, env)
	if code != 3 || strings.Contains(out, `"status":"done"`) || !strings.Contains(errOut, "is not in the roster") {
		t.Fatalf("wait after clean exit=%d stdout=%q stderr=%q; want the roster refusal", code, out, errOut)
	}
}
