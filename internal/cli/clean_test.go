package cli

import (
	"encoding/json"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"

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
	addLaterGoneRow(t, state)
	hookCalled := false
	var hookErr error
	oldHook := cleanBeforeRemoveHook
	cleanBeforeRemoveHook = func(line string) {
		if line != row {
			return
		}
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
	if code != 0 || !strings.Contains(errOut, "changed or is already gone") {
		t.Fatalf("clean exit=%d stdout=%q stderr=%q; want the row-level warning", code, out, errOut)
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
	assertLaterGoneRowDropped(t, state, out)
}

// addLaterGoneRow puts a second gone worker after the first row, so that a
// test on one skipped row also proves that the sweep goes on.
func addLaterGoneRow(t *testing.T, state string) {
	t.Helper()
	path := filepath.Join(state, "agents.tsv")
	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	later := releaseRow("later", "p-later", "1", "implementer", false, "/tmp/work")
	if err := os.WriteFile(path, append(raw, []byte(later+"\n")...), 0o600); err != nil {
		t.Fatal(err)
	}
}

func assertLaterGoneRowDropped(t *testing.T, state, out string) {
	t.Helper()
	if !strings.Contains(out, "dropped gone agent later") || core.RosterLine(state, "later") != "" {
		t.Fatalf("the skipped row stopped the sweep: stdout=%q rows=%q", out, core.RosterRows(state))
	}
}

func TestCleanAlreadyGoneRowWarnsAndKeepsArtifacts(t *testing.T) {
	env, state := newCleanWaitFixture(t)
	row := core.RosterLine(state, "worker")
	waitPath := filepath.Join(state, "wait", "worker.json")
	if err := os.WriteFile(waitPath, []byte("wait-bytes\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	addLaterGoneRow(t, state)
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
	assertLaterGoneRowDropped(t, state, out)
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

func cleanOldArtifact(t *testing.T, state string) string {
	t.Helper()
	dir := filepath.Join(state, "briefs")
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	file := filepath.Join(dir, "clean-old.md")
	if err := os.WriteFile(file, []byte("old\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	stamp := time.Now().Add(-30 * 24 * time.Hour)
	if err := os.Chtimes(file, stamp, stamp); err != nil {
		t.Fatal(err)
	}
	return file
}

func assertCleanDecodedRowRemoved(t *testing.T, row string) {
	t.Helper()
	env, state := newCleanWaitFixture(t)
	if err := os.WriteFile(filepath.Join(state, "agents.tsv"), []byte("# header\r\n"+row+"\r\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	code, out, errOut := runCommandOutput(t, []string{"clean"}, env)
	if code != 0 {
		t.Fatalf("clean exit=%d stdout=%q stderr=%q; want the decoded row removed", code, out, errOut)
	}
	if rows := core.RosterRows(state); len(rows) != 0 {
		t.Fatalf("decoded roster rows survived: %q", rows)
	}
}

func TestCleanDecodedSnapshotTabEscapedField(t *testing.T) {
	row := releaseRow("worker", "p-worker", "1", "implementer", false, "/tmp/work") + "\t" + `escaped\tfield`
	assertCleanDecodedRowRemoved(t, row)
}

func TestCleanDecodedSnapshotNonASCIIName(t *testing.T) {
	row := strings.Replace(releaseRow("worker", "p-worker", "1", "implementer", false, "/tmp/work"), "worker", "wörker", 1)
	assertCleanDecodedRowRemoved(t, row)
}

func TestCleanDecodedSnapshotInvalidUTF8(t *testing.T) {
	row := strings.Replace(releaseRow("worker", "p-worker", "1", "implementer", false, "/tmp/work"), "worker", "w\xffker", 1)
	assertCleanDecodedRowRemoved(t, row)
}

func TestCleanSkipsRowRefusalsAndSweeps(t *testing.T) {
	for _, tc := range []struct {
		name      string
		different bool
	}{
		{name: "identical_duplicates"},
		{name: "different_shared_pane", different: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			env, state := newCleanWaitFixture(t)
			row := core.RosterLine(state, "worker")
			second := row
			if tc.different {
				second = strings.Replace(row, "\tnow\t", "\tother-start\t", 1)
			}
			other := releaseRow("other", "p-other", "1", "implementer", false, "/tmp/work")
			roster := "# header\n" + row + "\n" + second + "\n" + other + "\n"
			if err := os.WriteFile(filepath.Join(state, "agents.tsv"), []byte(roster), 0o600); err != nil {
				t.Fatal(err)
			}
			oldFile := cleanOldArtifact(t, state)
			code, out, errOut := runCommandOutput(t, []string{"clean"}, env)
			if code != 0 || strings.Contains(errOut, "roster is corrupt") {
				t.Fatalf("clean exit=%d stdout=%q stderr=%q; want row-level refusal to be skipped", code, out, errOut)
			}
			if rows := core.RosterRows(state); len(rows) != 0 {
				t.Fatalf("gone rows survived: %q", rows)
			}
			if _, err := os.Stat(oldFile); !os.IsNotExist(err) {
				t.Fatalf("the age sweep did not run: %v", err)
			}
		})
	}
}

func TestCleanAlreadyGoneRetiresPointerBeforeWait(t *testing.T) {
	env, state := newCleanWaitFixture(t)
	row := core.RosterLine(state, "worker")
	oldHook := cleanBeforeRemoveHook
	cleanBeforeRemoveHook = func(string) {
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
	if code != 0 {
		t.Fatalf("clean exit=%d stdout=%q stderr=%q", code, out, errOut)
	}
	code, out, errOut = runCommandOutput(t, []string{"wait", "worker", "--timeout", "100"}, env)
	if code != 3 || strings.Contains(out, `"status":"done"`) {
		t.Fatalf("wait after already-gone clean exit=%d stdout=%q stderr=%q; want the roster refusal", code, out, errOut)
	}
	pointer := taskreport.ReadTaskReportPointer(state, "worker")
	if pointer == nil {
		t.Fatal("the retired pointer disappeared instead of being retired")
	}
	current, _ := pointer.Get("current")
	if current != "" {
		t.Fatalf("already-gone clean left current=%q", current)
	}
}

func TestCleanRetirementFailureKeepsRowAndRemovesMarker(t *testing.T) {
	env, state := newCleanWaitFixture(t)
	realDir := t.TempDir()
	target := filepath.Join(realDir, "pointer.json")
	path := filepath.Join(state, "task-report-worker.json")
	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(target, raw, 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Remove(path); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(target, path); err != nil {
		t.Fatal(err)
	}
	// The pointer can be read and not replaced: its directory takes no new
	// file, or on Windows, where a directory mode denies nothing, a reader
	// holds the file open without delete sharing.
	if runtime.GOOS == "windows" {
		reader, err := os.Open(target)
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = reader.Close() })
	} else {
		if err := os.Chmod(realDir, 0o500); err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = os.Chmod(realDir, 0o700) })
	}
	other := releaseRow("other", "p-other", "1", "implementer", false, "/tmp/work")
	rosterPath := filepath.Join(state, "agents.tsv")
	roster, err := os.ReadFile(rosterPath)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(rosterPath, append(roster, []byte(other+"\n")...), 0o600); err != nil {
		t.Fatal(err)
	}
	oldFile := cleanOldArtifact(t, state)
	keptReport := core.LastReport(state, "worker")
	old := time.Now().Add(-30 * 24 * time.Hour)
	if err := os.Chtimes(keptReport, old, old); err != nil {
		t.Fatal(err)
	}
	code, out, errOut := runCommandOutput(t, []string{"clean"}, env)
	if code != 4 || !strings.Contains(errOut, "could not retire task pointer") {
		t.Fatalf("clean exit=%d stdout=%q stderr=%q; want the retirement refusal", code, out, errOut)
	}
	if got := core.RosterLine(state, "other"); got != "" {
		t.Fatalf("one worker's refusal stopped the sweep; the next gone row survived: %q", got)
	}
	if _, err := os.Stat(oldFile); !os.IsNotExist(err) {
		t.Fatalf("one worker's refusal stopped the age sweep: %v", err)
	}
	if _, err := os.Stat(keptReport); err != nil {
		t.Fatalf("the kept row's report was swept: %v", err)
	}
	if got := core.RosterLine(state, "worker"); got == "" {
		t.Fatal("the roster row was removed before the pointer retirement was proved")
	}
	if _, err := os.Stat(core.LastReportPath(state, "worker")); !os.IsNotExist(err) {
		t.Fatalf("the marker remained and could bind a stale settlement: %v", err)
	}
}

// While another row holds the gone worker's name, the pointer, the marker and
// the wait files belong to that worker: clean must leave them.
func TestCleanKeepsReportStateOfReusedName(t *testing.T) {
	for _, tc := range []struct {
		name string
		// keepGone leaves the gone row beside the new one (matched > 0).
		keepGone bool
	}{
		{name: "row_moved_to_another_pane"},
		{name: "gone_row_beside_the_new_one", keepGone: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			env, state := newCleanWaitFixture(t)
			row := core.RosterLine(state, "worker")
			moved := strings.Replace(row, "\tp-worker\t", "\tp-moved\t", 1)
			roster := "# header\n" + moved + "\n"
			if tc.keepGone {
				roster = "# header\n" + row + "\n" + moved + "\n"
			}
			waitFile := filepath.Join(state, "wait", "worker.since")
			if err := os.WriteFile(waitFile, []byte("1\n"), 0o600); err != nil {
				t.Fatal(err)
			}
			pointerPath := filepath.Join(state, "task-report-worker.json")
			before, err := os.ReadFile(pointerPath)
			if err != nil {
				t.Fatal(err)
			}
			oldHook := cleanBeforeRemoveHook
			cleanBeforeRemoveHook = func(string) {
				core.WithRosterLock(state, func() {
					if err := os.WriteFile(filepath.Join(state, "agents.tsv"), []byte(roster), 0o600); err != nil {
						t.Error(err)
					}
				})
			}
			t.Cleanup(func() { cleanBeforeRemoveHook = oldHook })
			code, out, errOut := runCommandOutput(t, []string{"clean"}, env)
			if code != 0 {
				t.Fatalf("clean exit=%d stdout=%q stderr=%q", code, out, errOut)
			}
			if rows := core.RosterRows(state); len(rows) != 1 || rows[0] != moved {
				t.Fatalf("roster=%q, want only the new row", rows)
			}
			after, err := os.ReadFile(pointerPath)
			if err != nil || string(after) != string(before) {
				t.Fatalf("the new worker's task pointer changed (err=%v):\nbefore %s\nafter  %s", err, before, after)
			}
			for _, path := range []string{core.LastReportPath(state, "worker"), waitFile} {
				if _, err := os.Stat(path); err != nil {
					t.Errorf("clean removed the new worker's %s: %v", filepath.Base(path), err)
				}
			}
		})
	}
}
