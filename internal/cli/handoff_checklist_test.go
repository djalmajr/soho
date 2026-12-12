package cli

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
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

// E1: three Claude Code tasks (pending, in_progress, completed) yield only
// the two open items, numeric-id order, subject plus 300-rune-cut description.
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
	env := platform.Env{"CLAUDE_CONFIG_DIR": config, "CLAUDE_CODE_SESSION_ID": handoffChecklistSessionID}
	got := handoffOrchestratorChecklist("orch", env)
	if got.Agent != "orch" || got.Source != "claude-code" || got.Unavailable != "" {
		t.Fatalf("head = %+v", got)
	}
	if got.Items == nil || len(got.Items) != 3 {
		t.Fatalf("items = %+v, want 3 open", got.Items)
	}
	wantFirst := "First — " + strings.Repeat("d", 300)
	if got.Items[0] != (handoffChecklistItem{Status: "in_progress", Text: wantFirst}) {
		t.Fatalf("items[0] = %+v, want text %q", got.Items[0], wantFirst)
	}
	if got.Items[1] != (handoffChecklistItem{Status: "pending", Text: "Second"}) {
		t.Fatalf("items[1] = %+v", got.Items[1])
	}
	// Non-numeric ids sort last (by string); control characters are stripped.
	if got.Items[2] != (handoffChecklistItem{Status: "pending", Text: "Lastword"}) {
		t.Fatalf("items[2] = %+v", got.Items[2])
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
	handoffChecklistWrite(t, report+".notes.txt", "- [ ] a\n- [~] b\n- [x] c\nrandom\n  - [ ] indented\n")
	pointer, _ := json.Marshal(map[string]any{"version": 1, "task_report": report})
	handoffChecklistWrite(t, filepath.Join(stateDir, "task-report-worker1.json"), string(pointer)+"\n")
	// worker3 has a pointer but no notes file.
	report3 := filepath.Join(stateDir, "reports", "worker3.md")
	pointer3, _ := json.Marshal(map[string]any{"version": 1, "task_report": report3})
	handoffChecklistWrite(t, filepath.Join(stateDir, "task-report-worker3.json"), string(pointer3)+"\n")

	roster := handoffChecklistRoster("worker1", "worker2", "worker3")
	env := platform.Env{"HOME": t.TempDir()}
	got := handoffChecklists(stateDir, roster, "orch", env)
	if len(got) != 2 {
		t.Fatalf("checklists = %+v, want orchestrator + worker1 only (E6)", got)
	}
	worker := got[1]
	if worker.Agent != "worker1" || worker.Source != "notes" || worker.Unavailable != "" {
		t.Fatalf("worker = %+v", worker)
	}
	want := []handoffChecklistItem{
		{Status: "pending", Text: "a"},
		{Status: "in_progress", Text: "b"},
		{Status: "pending", Text: "indented"},
	}
	if len(worker.Items) != len(want) {
		t.Fatalf("items = %+v, want %+v (E5)", worker.Items, want)
	}
	for i := range want {
		if worker.Items[i] != want[i] {
			t.Fatalf("items[%d] = %+v, want %+v", i, worker.Items[i], want[i])
		}
	}
}

// E7: an invalid task file names itself in unavailable, and the other task
// files, before and after it, are still read.
func TestHandoffChecklistInvalidTaskJSON(t *testing.T) {
	config := t.TempDir()
	dir := filepath.Join(config, "tasks", handoffChecklistSessionID)
	handoffChecklistWrite(t, filepath.Join(dir, "1.json"),
		`{"id":"1","subject":"Kept","description":"","status":"pending"}`)
	handoffChecklistWrite(t, filepath.Join(dir, "2.json"), "{not json")
	handoffChecklistWrite(t, filepath.Join(dir, "3.json"),
		`{"id":"3","subject":"After","description":"","status":"pending"}`)
	env := platform.Env{"CLAUDE_CONFIG_DIR": config, "CLAUDE_CODE_SESSION_ID": handoffChecklistSessionID}
	got := handoffOrchestratorChecklist("orch", env)
	if got.Unavailable != "task file 2.json is not valid JSON" {
		t.Fatalf("unavailable = %q", got.Unavailable)
	}
	if len(got.Items) != 2 || got.Items[0].Text != "Kept" || got.Items[1].Text != "After" {
		t.Fatalf("items = %+v, want the items of both valid files", got.Items)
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
// the one-line JSON is unchanged.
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
}
