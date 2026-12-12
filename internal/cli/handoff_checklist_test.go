package cli

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"

	"github.com/djalmajr/soho/internal/core"
	"github.com/djalmajr/soho/internal/platform"
)

const handoffChecklistSessionID = "11111111-2222-3333-4444-555555555555"

func handoffChecklistWrite(t *testing.T, path, body string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(body), 0o600); err != nil {
		t.Fatal(err)
	}
}

func handoffChecklistRoster(names ...string) []core.RosterRow {
	rows := make([]core.RosterRow, 0, len(names))
	for _, name := range names {
		rows = append(rows, core.RosterRow{Fields: []string{name, "t-" + name, "claude", "implementer"}, Valid: true})
	}
	return rows
}

// E1: Claude Code tasks yield only the open items, numeric-id order
// (non-numeric last, by string; a numeric JSON id and a duplicate id keep
// their places), subject plus 300-rune-cut description. Non-JSON files in
// the tasks dir are ignored.
func TestHandoffChecklistClaudeTasks(t *testing.T) {
	config := t.TempDir()
	dir := filepath.Join(config, "tasks", handoffChecklistSessionID)
	handoffChecklistWrite(t, filepath.Join(dir, "1.json"),
		fmt.Sprintf(`{"id":"2","subject":"Second","description":"","status":"pending"}`))
	handoffChecklistWrite(t, filepath.Join(dir, "2.json"),
		fmt.Sprintf(`{"id":"1","subject":"First","description":%q,"status":"in_progress"}`, strings.Repeat("d", 400)))
	handoffChecklistWrite(t, filepath.Join(dir, "3.json"),
		`{"id":"3","subject":"Done","description":"gone","status":"completed"}`)
	handoffChecklistWrite(t, filepath.Join(dir, "4.json"),
		"{\"id\":\"x1\",\"subject\":\"Last\\tword\",\"description\":\"\",\"status\":\"pending\"}")
	handoffChecklistWrite(t, filepath.Join(dir, "5.json"),
		`{"id":"a9","subject":"Alpha","description":"short","status":"pending"}`)
	handoffChecklistWrite(t, filepath.Join(dir, "6.json"),
		`{"id":7,"subject":"Seven","description":"","status":"pending"}`)
	handoffChecklistWrite(t, filepath.Join(dir, "7.json"),
		`{"id":"1","subject":"Firstdup","description":"","status":"pending"}`)
	handoffChecklistWrite(t, filepath.Join(dir, "ignore.txt"),
		`{"id":"0","subject":"Not a task file","description":"","status":"pending"}`)
	env := platform.Env{"CLAUDE_CONFIG_DIR": config, "CLAUDE_CODE_SESSION_ID": handoffChecklistSessionID}
	got := handoffOrchestratorChecklist("orch", env)
	if got.Agent != "orch" || got.Source != "claude-code" || got.Unavailable != "" {
		t.Fatalf("head = %+v", got)
	}
	wantFirst := "First — " + strings.Repeat("d", 300)
	want := []handoffChecklistItem{
		{Status: "in_progress", Text: wantFirst},
		{Status: "pending", Text: "Firstdup"},
		{Status: "pending", Text: "Second"},
		{Status: "pending", Text: "Seven"},
		{Status: "pending", Text: "Alpha — short"},
		{Status: "pending", Text: "Lastword"},
	}
	if got.Items == nil || len(got.Items) != len(want) {
		t.Fatalf("items = %+v, want %d open", got.Items, len(want))
	}
	for i := range want {
		if got.Items[i] != want[i] {
			t.Fatalf("items[%d] = %+v, want %+v", i, got.Items[i], want[i])
		}
	}
	encoded, err := json.Marshal(got)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(encoded), `"items"`) || strings.Contains(string(encoded), `"unavailable"`) {
		t.Fatalf("encoded = %s, want items present and unavailable omitted", encoded)
	}
}

// E2: without CLAUDE_CONFIG_DIR the reader falls back to <home>/.claude,
// with home from the test environment.
func TestHandoffChecklistHomeFallback(t *testing.T) {
	home := t.TempDir()
	dir := filepath.Join(home, ".claude", "tasks", handoffChecklistSessionID)
	handoffChecklistWrite(t, filepath.Join(dir, "1.json"),
		`{"id":"1","subject":"Home task","description":"","status":"pending"}`)
	env := platform.Env{"HOME": home, "USERPROFILE": home, "CLAUDE_CODE_SESSION_ID": handoffChecklistSessionID}
	got := handoffOrchestratorChecklist("orch", env)
	if len(got.Items) != 1 || got.Items[0].Text != "Home task" || got.Source != "claude-code" {
		t.Fatalf("got = %+v", got)
	}

	t.Run("relative-config-dir-falls-back-to-home", func(t *testing.T) {
		env := platform.Env{"HOME": home, "USERPROFILE": home, "CLAUDE_CONFIG_DIR": "relative/claude", "CLAUDE_CODE_SESSION_ID": handoffChecklistSessionID}
		got := handoffOrchestratorChecklist("orch", env)
		if len(got.Items) != 1 || got.Items[0].Text != "Home task" {
			t.Fatalf("got = %+v, want the home fallback task", got)
		}
	})
	t.Run("userprofile-only-home", func(t *testing.T) {
		env := platform.Env{"USERPROFILE": home, "CLAUDE_CODE_SESSION_ID": handoffChecklistSessionID}
		got := handoffOrchestratorChecklist("orch", env)
		if len(got.Items) != 1 || got.Items[0].Text != "Home task" {
			t.Fatalf("got = %+v, want the home fallback task", got)
		}
	})
	t.Run("no-home-is-unreadable", func(t *testing.T) {
		env := platform.Env{"CLAUDE_CODE_SESSION_ID": handoffChecklistSessionID}
		got := handoffOrchestratorChecklist("orch", env)
		if got.Source != "claude-code" || got.Unavailable != "tasks directory unreadable" || len(got.Items) != 0 {
			t.Fatalf("got = %+v, want tasks directory unreadable", got)
		}
	})
	t.Run("missing-directory-is-empty-not-unavailable", func(t *testing.T) {
		// A home with no .claude/tasks/<id> tree under it.
		empty := t.TempDir()
		env := platform.Env{"HOME": empty, "USERPROFILE": empty, "CLAUDE_CODE_SESSION_ID": handoffChecklistSessionID}
		got := handoffOrchestratorChecklist("orch", env)
		if got.Source != "claude-code" || got.Unavailable != "" || got.Items == nil || len(got.Items) != 0 {
			t.Fatalf("got = %+v, want empty items and no unavailable", got)
		}
	})
}

// The tasks path itself unusable: the session component is a regular file,
// the tasks component is a regular file (the session lookup fails), and an
// unreadable tasks directory all name `tasks directory unreadable`.
func TestHandoffChecklistTasksDirUnusable(t *testing.T) {
	newEnv := func(config string) platform.Env {
		return platform.Env{"CLAUDE_CONFIG_DIR": config, "CLAUDE_CODE_SESSION_ID": handoffChecklistSessionID}
	}

	t.Run("session-component-is-a-file", func(t *testing.T) {
		config := t.TempDir()
		handoffChecklistWrite(t, filepath.Join(config, "tasks", handoffChecklistSessionID), "not a dir")
		got := handoffOrchestratorChecklist("orch", newEnv(config))
		if got.Source != "claude-code" || got.Unavailable != "tasks directory unreadable" || len(got.Items) != 0 {
			t.Fatalf("got = %+v", got)
		}
	})
	t.Run("tasks-component-is-a-file", func(t *testing.T) {
		if runtime.GOOS == "windows" {
			t.Skip("looking up a path under a file reports differently on Windows")
		}
		config := t.TempDir()
		handoffChecklistWrite(t, filepath.Join(config, "tasks"), "not a dir")
		got := handoffOrchestratorChecklist("orch", newEnv(config))
		if got.Source != "claude-code" || got.Unavailable != "tasks directory unreadable" || len(got.Items) != 0 {
			t.Fatalf("got = %+v", got)
		}
	})
	t.Run("unreadable-tasks-directory", func(t *testing.T) {
		if runtime.GOOS == "windows" {
			t.Skip("permission bits do not refuse reads this way on Windows")
		}
		config := t.TempDir()
		dir := filepath.Join(config, "tasks", handoffChecklistSessionID)
		handoffChecklistWrite(t, filepath.Join(dir, "1.json"), `{"id":"1","subject":"Hidden","description":"","status":"pending"}`)
		if err := os.Chmod(dir, 0o000); err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = os.Chmod(dir, 0o700) })
		if _, err := os.ReadDir(dir); err == nil {
			t.Skip("the directory stayed readable (running with privilege?)")
		}
		got := handoffOrchestratorChecklist("orch", newEnv(config))
		if got.Unavailable != "tasks directory unreadable" || len(got.Items) != 0 {
			t.Fatalf("got = %+v", got)
		}
	})
}

// F2/E2: 250 open tasks named 1.json..250.json keep ids 1-200 in order: the
// cap is applied after collecting every open item and sorting by id, not
// while the directory walks in file-name order.
func TestHandoffChecklistTruncationAfterSort(t *testing.T) {
	config := t.TempDir()
	dir := filepath.Join(config, "tasks", handoffChecklistSessionID)
	for i := 1; i <= 250; i++ {
		handoffChecklistWrite(t, filepath.Join(dir, fmt.Sprintf("%d.json", i)),
			fmt.Sprintf(`{"id":"%d","subject":"t%d","description":"","status":"pending"}`, i, i))
	}
	env := platform.Env{"CLAUDE_CONFIG_DIR": config, "CLAUDE_CODE_SESSION_ID": handoffChecklistSessionID}
	got := handoffOrchestratorChecklist("orch", env)
	if got.Unavailable != "truncated at 200 items" || len(got.Items) != 200 {
		t.Fatalf("items = %d unavailable = %q, want 200 and truncated at 200 items", len(got.Items), got.Unavailable)
	}
	for i, item := range got.Items {
		if want := fmt.Sprintf("t%d", i+1); item.Text != want || item.Status != "pending" {
			t.Fatalf("items[%d] = %+v, want pending %q (ids 1-200 in order)", i, item, want)
		}
	}
}

// F2 bound: past 2000 task files the scan stops and names the bound, unless
// truncation at 200 items already applies; an earlier bad file keeps its
// name over the bound note.
func TestHandoffChecklistTaskFileBound(t *testing.T) {
	writeTasks := func(t *testing.T, count int, status string) platform.Env {
		t.Helper()
		config := t.TempDir()
		dir := filepath.Join(config, "tasks", handoffChecklistSessionID)
		for i := 1; i <= count; i++ {
			handoffChecklistWrite(t, filepath.Join(dir, fmt.Sprintf("%d.json", i)),
				fmt.Sprintf(`{"id":"%d","subject":"t%d","description":"","status":%q}`, i, i, status))
		}
		return platform.Env{"CLAUDE_CONFIG_DIR": config, "CLAUDE_CODE_SESSION_ID": handoffChecklistSessionID}
	}

	t.Run("more-than-2000-completed", func(t *testing.T) {
		got := handoffOrchestratorChecklist("orch", writeTasks(t, 2001, "completed"))
		if got.Unavailable != "more than 2000 task files" || len(got.Items) != 0 {
			t.Fatalf("got unavailable=%q items=%d, want the bound note", got.Unavailable, len(got.Items))
		}
	})
	t.Run("truncation-wins-over-the-bound", func(t *testing.T) {
		got := handoffOrchestratorChecklist("orch", writeTasks(t, 2001, "pending"))
		if got.Unavailable != "truncated at 200 items" || len(got.Items) != 200 || got.Items[0].Text != "t1" || got.Items[199].Text != "t200" {
			t.Fatalf("got unavailable=%q items=%d %v, want truncated ids 1-200", got.Unavailable, len(got.Items), got.Items)
		}
	})
	t.Run("earlier-bad-file-keeps-its-name", func(t *testing.T) {
		config := t.TempDir()
		dir := filepath.Join(config, "tasks", handoffChecklistSessionID)
		handoffChecklistWrite(t, filepath.Join(dir, "0.json"), "{not json")
		for i := 1; i <= 2001; i++ {
			handoffChecklistWrite(t, filepath.Join(dir, fmt.Sprintf("%d.json", i)),
				fmt.Sprintf(`{"id":"%d","subject":"t%d","description":"","status":"completed"}`, i, i))
		}
		env := platform.Env{"CLAUDE_CONFIG_DIR": config, "CLAUDE_CODE_SESSION_ID": handoffChecklistSessionID}
		got := handoffOrchestratorChecklist("orch", env)
		if got.Unavailable != "task file 0.json is not valid JSON" {
			t.Fatalf("got unavailable=%q, want the first bad file named over the bound note", got.Unavailable)
		}
	})
}

// E3/E4: no session id, and an unsafe id, both yield source "none" and read
// nothing.
func TestHandoffChecklistNoOrUnsafeSession(t *testing.T) {
	config := t.TempDir()
	// What an empty or traversal id would wrongly reach.
	handoffChecklistWrite(t, filepath.Join(config, "tasks", "1.json"),
		`{"id":"1","subject":"Empty id","description":"","status":"pending"}`)
	handoffChecklistWrite(t, filepath.Join(config, "x", "1.json"),
		`{"id":"1","subject":"Traversal","description":"","status":"pending"}`)

	t.Run("E3-no-session-id", func(t *testing.T) {
		env := platform.Env{"CLAUDE_CONFIG_DIR": config}
		got := handoffOrchestratorChecklist("", env)
		if got.Agent != "orchestrator" || got.Source != "none" ||
			got.Unavailable != "the orchestrator's harness keeps no readable checklist" ||
			got.Items == nil || len(got.Items) != 0 {
			t.Fatalf("got = %+v", got)
		}
	})
	t.Run("E4-unsafe-session-id", func(t *testing.T) {
		env := platform.Env{"CLAUDE_CONFIG_DIR": config, "CLAUDE_CODE_SESSION_ID": "../x"}
		got := handoffOrchestratorChecklist("orch", env)
		if got.Source != "none" || got.Unavailable != "the orchestrator's harness keeps no readable checklist" || len(got.Items) != 0 {
			t.Fatalf("got = %+v, want source none and no items read", got)
		}
	})
}

// E5/E6: worker notes keep pending and in_progress only; a worker without a
// pointer or without a notes file is absent from checklists.
func TestHandoffChecklistWorkerNotes(t *testing.T) {
	stateDir := t.TempDir()
	report := filepath.Join(stateDir, "reports", "worker1.md")
	// F4: `- [ ]x` (no separator after `]`) and `- [?] q` (unknown marker)
	// are not items; neither are `- [ab] q`, a blank line or a bare `-`.
	// A bare `- [ ]`, a tab separator, a tab indent and a CRLF ending are.
	handoffChecklistWrite(t, report+".notes.txt", "- [ ] a\n- [~] b\n- [x] c\nrandom\n  - [ ] indented\n- [ ]x\n- [?] q\n- [ab] q\n\n-\n- [ ]\n- [ ]\ttabbed\n\t- [ ] tab-indent\n- [ ] crlf\r\n")
	pointer, _ := json.Marshal(map[string]any{"version": 1, "task_report": report})
	handoffChecklistWrite(t, filepath.Join(stateDir, "task-report-worker1.json"), string(pointer)+"\n")
	// worker3 has a pointer but no notes file.
	report3 := filepath.Join(stateDir, "reports", "worker3.md")
	pointer3, _ := json.Marshal(map[string]any{"version": 1, "task_report": report3})
	handoffChecklistWrite(t, filepath.Join(stateDir, "task-report-worker3.json"), string(pointer3)+"\n")
	// worker5's pointer is not valid JSON: omitted like a missing pointer.
	handoffChecklistWrite(t, filepath.Join(stateDir, "task-report-worker5.json"), "{bad json\n")
	// worker6's pointer names its report relative to the state dir.
	handoffChecklistWrite(t, filepath.Join(stateDir, "reports", "worker6.md.notes.txt"), "- [ ] rel\n")
	pointer6, _ := json.Marshal(map[string]any{"version": 1, "task_report": "reports/worker6.md"})
	handoffChecklistWrite(t, filepath.Join(stateDir, "task-report-worker6.json"), string(pointer6)+"\n")
	roster := append(handoffChecklistRoster("worker1", "worker2", "../evil", "worker5", "worker3", "worker6"),
		core.RosterRow{Fields: []string{}, Valid: true},
		core.RosterRow{Fields: []string{"", "tblank", "claude", "implementer"}, Valid: true})
	env := platform.Env{"HOME": t.TempDir()}
	got := handoffChecklists(stateDir, roster, "orch", env)
	// worker2 (no pointer), ../evil (unsafe agent name), worker5 (bad
	// pointer) and worker3 (no notes file) are all absent (E6).
	if len(got) != 3 {
		t.Fatalf("checklists = %+v, want orchestrator + worker1 + worker6 only (E6)", got)
	}
	worker := got[1]
	if worker.Agent != "worker1" || worker.Source != "notes" || worker.Unavailable != "" {
		t.Fatalf("worker = %+v", worker)
	}
	want := []handoffChecklistItem{
		{Status: "pending", Text: "a"},
		{Status: "in_progress", Text: "b"},
		{Status: "pending", Text: "indented"},
		{Status: "pending", Text: ""},
		{Status: "pending", Text: "tabbed"},
		{Status: "pending", Text: "tab-indent"},
		{Status: "pending", Text: "crlf"},
	}
	if len(worker.Items) != len(want) {
		t.Fatalf("items = %+v, want %+v (E5)", worker.Items, want)
	}
	for i := range want {
		if worker.Items[i] != want[i] {
			t.Fatalf("items[%d] = %+v, want %+v", i, worker.Items[i], want[i])
		}
	}
	// worker6 resolves its relative report against the state dir.
	if rel := got[2]; rel.Agent != "worker6" || rel.Source != "notes" || len(rel.Items) != 1 || rel.Items[0].Text != "rel" {
		t.Fatalf("worker6 = %+v", rel)
	}
}

// A worker whose report sits under a regular file: its notes path cannot
// be statted (ENOTDIR is not “missing”), so the worker stays with
// `notes file unreadable` instead of being omitted.
func TestHandoffChecklistNotesUnderFile(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("looking up a path under a file reports differently on Windows")
	}
	stateDir := t.TempDir()
	handoffChecklistWrite(t, filepath.Join(stateDir, "afile"), "not a dir")
	pointer, _ := json.Marshal(map[string]any{"version": 1, "task_report": filepath.Join(stateDir, "afile", "rep.md")})
	handoffChecklistWrite(t, filepath.Join(stateDir, "task-report-worker7.json"), string(pointer)+"\n")
	got := handoffChecklists(stateDir, handoffChecklistRoster("worker7"), "orch", platform.Env{})
	if len(got) != 2 || got[1].Agent != "worker7" || got[1].Unavailable != "notes file unreadable" || got[1].Items == nil || len(got[1].Items) != 0 {
		t.Fatalf("got = %+v", got)
	}
}

// An oversized notes file is refused like an unreadable one, never read
// past the 1 MiB cap.
func TestHandoffChecklistNotesTooLarge(t *testing.T) {
	stateDir := t.TempDir()
	report := filepath.Join(stateDir, "reports", "worker1.md")
	handoffChecklistWrite(t, report+".notes.txt", strings.Repeat("- [ ] x\n", 200000))
	pointer, _ := json.Marshal(map[string]any{"version": 1, "task_report": report})
	handoffChecklistWrite(t, filepath.Join(stateDir, "task-report-worker1.json"), string(pointer)+"\n")
	got := handoffChecklists(stateDir, handoffChecklistRoster("worker1"), "orch", platform.Env{})
	if len(got) != 2 || got[1].Unavailable != "notes file unreadable" || len(got[1].Items) != 0 {
		t.Fatalf("got = %+v, want the oversized notes refused", got)
	}
}

// E7/F3: bad task files name the first bad file in file order. The invalid
// JSON (2.json) is first, so it keeps the name over a second invalid file
// (4.json) and a symlinked file (9.json, never followed); the valid files
// before and after the bad ones are still read.
func TestHandoffChecklistInvalidTaskJSON(t *testing.T) {
	config := t.TempDir()
	dir := filepath.Join(config, "tasks", handoffChecklistSessionID)
	handoffChecklistWrite(t, filepath.Join(dir, "1.json"),
		`{"id":"1","subject":"Kept","description":"","status":"pending"}`)
	handoffChecklistWrite(t, filepath.Join(dir, "2.json"), "{not json")
	handoffChecklistWrite(t, filepath.Join(dir, "3.json"),
		`{"id":"3","subject":"After","description":"","status":"pending"}`)
	handoffChecklistWrite(t, filepath.Join(dir, "4.json"), "{also not json")
	linkTarget := filepath.Join(config, "linked-task.json")
	handoffChecklistWrite(t, linkTarget, `{"id":"9","subject":"Symlinked","description":"","status":"pending"}`)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(linkTarget, filepath.Join(dir, "9.json")); err != nil {
		t.Fatal(err)
	}
	env := platform.Env{"CLAUDE_CONFIG_DIR": config, "CLAUDE_CODE_SESSION_ID": handoffChecklistSessionID}
	got := handoffOrchestratorChecklist("orch", env)
	if got.Unavailable != "task file 2.json is not valid JSON" {
		t.Fatalf("unavailable = %q", got.Unavailable)
	}
	if len(got.Items) != 2 || got.Items[0].Text != "Kept" || got.Items[1].Text != "After" {
		t.Fatalf("items = %+v, want the items of both valid files", got.Items)
	}
}

// E3: a symlinked task file is named in unavailable (as the first bad
// file here) and never followed; the valid files around it are still read.
func TestHandoffChecklistTaskSymlink(t *testing.T) {
	config := t.TempDir()
	dir := filepath.Join(config, "tasks", handoffChecklistSessionID)
	handoffChecklistWrite(t, filepath.Join(dir, "1.json"),
		`{"id":"1","subject":"Kept","description":"","status":"pending"}`)
	linkTarget := filepath.Join(config, "linked-task.json")
	handoffChecklistWrite(t, linkTarget, `{"id":"2","subject":"Symlinked","description":"","status":"pending"}`)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(linkTarget, filepath.Join(dir, "2.json")); err != nil {
		t.Fatal(err)
	}
	handoffChecklistWrite(t, filepath.Join(dir, "3.json"),
		`{"id":"3","subject":"After","description":"","status":"pending"}`)
	env := platform.Env{"CLAUDE_CONFIG_DIR": config, "CLAUDE_CODE_SESSION_ID": handoffChecklistSessionID}
	got := handoffOrchestratorChecklist("orch", env)
	if got.Unavailable != "task file 2.json unreadable" {
		t.Fatalf("unavailable = %q, want the symlinked file named", got.Unavailable)
	}
	if len(got.Items) != 2 || got.Items[0].Text != "Kept" || got.Items[1].Text != "After" {
		t.Fatalf("items = %+v, want the two valid files only (symlink not followed)", got.Items)
	}
}

// E8: a symlinked notes file is refused, not followed.
func TestHandoffChecklistNotesSymlink(t *testing.T) {
	stateDir := t.TempDir()
	report := filepath.Join(stateDir, "reports", "worker1.md")
	real := filepath.Join(stateDir, "real-notes.txt")
	handoffChecklistWrite(t, real, "- [ ] secret\n")
	if err := os.MkdirAll(filepath.Dir(report), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(real, report+".notes.txt"); err != nil {
		t.Fatal(err)
	}
	pointer, _ := json.Marshal(map[string]any{"version": 1, "task_report": report})
	handoffChecklistWrite(t, filepath.Join(stateDir, "task-report-worker1.json"), string(pointer)+"\n")
	got := handoffChecklists(stateDir, handoffChecklistRoster("worker1"), "orch", platform.Env{})
	if len(got) != 2 {
		t.Fatalf("checklists = %+v, want orchestrator + worker1", got)
	}
	worker := got[1]
	if worker.Unavailable != "notes file unreadable" || worker.Items == nil || len(worker.Items) != 0 {
		t.Fatalf("worker = %+v, want items [] and notes file unreadable", worker)
	}
}

// E9: 250 open lines cap at 200 items with the fixed truncation reason.
func TestHandoffChecklistTruncation(t *testing.T) {
	stateDir := t.TempDir()
	report := filepath.Join(stateDir, "reports", "worker1.md")
	var body strings.Builder
	for i := 0; i < 250; i++ {
		fmt.Fprintf(&body, "- [ ] item%03d\n", i)
	}
	handoffChecklistWrite(t, report+".notes.txt", body.String())
	pointer, _ := json.Marshal(map[string]any{"version": 1, "task_report": report})
	handoffChecklistWrite(t, filepath.Join(stateDir, "task-report-worker1.json"), string(pointer)+"\n")
	got := handoffChecklists(stateDir, handoffChecklistRoster("worker1"), "orch", platform.Env{})
	worker := got[1]
	if len(worker.Items) != 200 || worker.Unavailable != "truncated at 200 items" {
		t.Fatalf("items = %d unavailable = %q, want 200 and truncated at 200 items", len(worker.Items), worker.Unavailable)
	}
	if worker.Items[199].Text != "item199" {
		t.Fatalf("last item = %+v", worker.Items[199])
	}
}

// E10: the guidance line carries the open count only when items exist, and
// the one-line JSON is unchanged. F1/F1.1: both forms (plain, and the rearm
// form with armed wakes) stay byte-identical at zero items, and the rearm
// form ends with the rearm commands followed by the count suffix.
func TestHandoffChecklistGuidance(t *testing.T) {
	t.Run("no-items-unchanged", func(t *testing.T) {
		env, _, _, _ := newHandoffFixture(t, handoffFixtureOpts{})
		code, out, stderr := runHandoff(t, env, handoffTarget)
		if code != 0 {
			t.Fatalf("code=%d stderr=%q", code, stderr)
		}
		lines := strings.Split(strings.TrimRight(out, "\n"), "\n")
		if len(lines) != 2 {
			t.Fatalf("stdout lines = %q", out)
		}
		summaryPath := filepath.Join(env["SOHO_DIR"], handoffSession, "handoff.json")
		want := fmt.Sprintf("soho: next in %s: read %s", handoffTarget, summaryPath)
		if lines[1] != want {
			t.Fatalf("guidance = %q, want %q", lines[1], want)
		}
		var parsed map[string]any
		if err := json.Unmarshal([]byte(lines[0]), &parsed); err != nil {
			t.Fatalf("stdout JSON: %v", err)
		}
		if _, present := parsed["checklists"]; present {
			t.Fatalf("the one-line JSON gained a checklists field: %s", lines[0])
		}
	})

	t.Run("with-items-count-suffix", func(t *testing.T) {
		env, _, _, _ := newHandoffFixture(t, handoffFixtureOpts{})
		stateDir := filepath.Join(env["SOHO_DIR"], handoffSession)
		report := filepath.Join(stateDir, "reports", "worker1.md")
		handoffChecklistWrite(t, report+".notes.txt", "- [ ] a\n- [~] b\n- [x] c\n")
		pointer, _ := json.Marshal(map[string]any{"version": 1, "task_report": report})
		handoffChecklistWrite(t, filepath.Join(stateDir, "task-report-worker1.json"), string(pointer)+"\n")
		code, out, stderr := runHandoff(t, env, handoffTarget)
		if code != 0 {
			t.Fatalf("code=%d stderr=%q", code, stderr)
		}
		lines := strings.Split(strings.TrimRight(out, "\n"), "\n")
		if len(lines) != 2 || !strings.Contains(lines[1], " (2 open checklist items in the summary)") {
			t.Fatalf("guidance = %q, want the 2-item suffix", out)
		}
		data, err := os.ReadFile(filepath.Join(stateDir, "handoff.json"))
		if err != nil {
			t.Fatal(err)
		}
		var summary struct {
			Checklists []struct {
				Agent  string `json:"agent"`
				Source string `json:"source"`
				Items  []struct {
					Status string `json:"status"`
					Text   string `json:"text"`
				} `json:"items"`
				Unavailable string `json:"unavailable"`
			} `json:"checklists"`
		}
		if err := json.Unmarshal(data, &summary); err != nil {
			t.Fatalf("summary: %v: %s", err, data)
		}
		if len(summary.Checklists) != 2 || summary.Checklists[0].Source != "none" ||
			summary.Checklists[1].Agent != "worker1" || summary.Checklists[1].Source != "notes" ||
			len(summary.Checklists[1].Items) != 2 {
			t.Fatalf("checklists = %+v", summary.Checklists)
		}
	})

	t.Run("with-items-and-rearm", func(t *testing.T) {
		env, _, _, _ := newHandoffFixture(t, handoffFixtureOpts{plantWakes: true})
		stateDir := filepath.Join(env["SOHO_DIR"], handoffSession)
		report := filepath.Join(stateDir, "reports", "worker1.md")
		handoffChecklistWrite(t, report+".notes.txt", "- [ ] a\n- [~] b\n- [x] c\n")
		pointer, _ := json.Marshal(map[string]any{"version": 1, "task_report": report})
		handoffChecklistWrite(t, filepath.Join(stateDir, "task-report-worker1.json"), string(pointer)+"\n")
		code, out, stderr := runHandoff(t, env, handoffTarget)
		if code != 0 {
			t.Fatalf("code=%d stderr=%q", code, stderr)
		}
		lines := strings.Split(strings.TrimRight(out, "\n"), "\n")
		if len(lines) != 2 {
			t.Fatalf("stdout lines = %q", out)
		}
		summaryPath := filepath.Join(env["SOHO_DIR"], handoffSession, "handoff.json")
		wantLine := fmt.Sprintf("soho: next in %s: read %s and rearm each wake: soho wait worker1 --wake --add (2 open checklist items in the summary)", handoffTarget, summaryPath)
		if lines[1] != wantLine {
			t.Fatalf("guidance = %q, want %q", lines[1], wantLine)
		}
	})

	t.Run("no-items-with-rearm", func(t *testing.T) {
		env, _, _, _ := newHandoffFixture(t, handoffFixtureOpts{plantWakes: true})
		code, out, stderr := runHandoff(t, env, handoffTarget)
		if code != 0 {
			t.Fatalf("code=%d stderr=%q", code, stderr)
		}
		lines := strings.Split(strings.TrimRight(out, "\n"), "\n")
		if len(lines) != 2 {
			t.Fatalf("stdout lines = %q", out)
		}
		summaryPath := filepath.Join(env["SOHO_DIR"], handoffSession, "handoff.json")
		wantLine := fmt.Sprintf("soho: next in %s: read %s and rearm each wake: soho wait worker1 --wake --add", handoffTarget, summaryPath)
		if lines[1] != wantLine {
			t.Fatalf("guidance = %q, want %q (byte-identical at zero items)", lines[1], wantLine)
		}
	})
}

// Exactly 200 open items, in either source, are kept whole: nothing is
// dropped, so there is no truncation note (review F1 of round 201647).
func TestHandoffChecklistExactlyTwoHundredIsNotTruncated(t *testing.T) {
	t.Run("claude-code", func(t *testing.T) {
		config := t.TempDir()
		dir := filepath.Join(config, "tasks", handoffChecklistSessionID)
		for i := 1; i <= 200; i++ {
			handoffChecklistWrite(t, filepath.Join(dir, fmt.Sprintf("%d.json", i)),
				fmt.Sprintf(`{"id":"%d","subject":"t%d","description":"","status":"pending"}`, i, i))
		}
		env := platform.Env{"CLAUDE_CONFIG_DIR": config, "CLAUDE_CODE_SESSION_ID": handoffChecklistSessionID}
		got := handoffOrchestratorChecklist("orch", env)
		if len(got.Items) != 200 || got.Unavailable != "" {
			t.Fatalf("items = %d unavailable = %q, want 200 and no note", len(got.Items), got.Unavailable)
		}
	})
	t.Run("notes", func(t *testing.T) {
		stateDir := t.TempDir()
		report := filepath.Join(stateDir, "reports", "worker1.md")
		var body strings.Builder
		for i := 0; i < 200; i++ {
			fmt.Fprintf(&body, "- [ ] item%03d\n", i)
		}
		handoffChecklistWrite(t, report+".notes.txt", body.String())
		pointer, _ := json.Marshal(map[string]any{"version": 1, "task_report": report})
		handoffChecklistWrite(t, filepath.Join(stateDir, "task-report-worker1.json"), string(pointer)+"\n")
		worker := handoffChecklists(stateDir, handoffChecklistRoster("worker1"), "orch", platform.Env{})[1]
		if len(worker.Items) != 200 || worker.Unavailable != "" {
			t.Fatalf("items = %d unavailable = %q, want 200 and no note", len(worker.Items), worker.Unavailable)
		}
	})
}
