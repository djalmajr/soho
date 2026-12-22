package setup

import (
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/djalmajr/soho/internal/jsonjs"
	"github.com/djalmajr/soho/internal/platform"
	"github.com/djalmajr/soho/internal/setuptext"
)

// previewDecision finds the decision for one managed rel.
func previewDecision(t *testing.T, decisions []HookFileDecision, rel string) HookFileDecision {
	t.Helper()
	for _, d := range decisions {
		if d.Rel == rel {
			return d
		}
	}
	t.Fatalf("no decision for %s in %+v", rel, decisions)
	return HookFileDecision{}
}

// stageFixtureFile writes a fixture file and stages it, so Git tracks it.
func stageFixtureFile(t *testing.T, root, rel, text string, env platform.Env) {
	t.Helper()
	writeLocalSetupFixtureFile(t, root, rel, text)
	cmd := exec.Command("git", "-C", root, "add", "--", rel)
	cmd.Env = env.List()
	if b, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("git add %s: %s %v", rel, b, err)
	}
}

// settingsFixtureWithEvent renders one settings file carrying only the
// given event with the given command, the shape a hand-split install
// carries.
func settingsFixtureWithEvent(event, command string) string {
	hook := jsonjs.O("type", "command", "command", command)
	row := jsonjs.O("hooks", []any{hook})
	hooks := jsonjs.O(event, []any{row})
	return jsonjs.StringifyIndent(jsonjs.O("hooks", hooks), 2) + "\n"
}

func hookFileContents(rel string, stale bool) string {
	switch {
	case rel == piInboundRel && stale:
		return setuptext.PiInboundExtension() + "\n// stale\n"
	case rel == piInboundRel:
		return setuptext.PiInboundExtension()
	case stale:
		return "{\"hooks\":{}}\n"
	case rel == claudeLocalHookRel || rel == ".claude/settings.json":
		// The current project generation carries only reminder and doctor.
		return *setuptext.SettingsHooksResult(nil)
	case rel == codexHookRel:
		return *setuptext.CodexHooksResult(nil)
	}
	return ""
}

// TestPreviewHooksLocalTrackedFilesSkip proves the per-file decision: in
// local mode a tracked stale hook file is Skipped (the writer leaves it as
// is and prints its note), never Writes — and an untracked stale file still
// resolves to Writes, so the skip never swallows the real refresh.
func TestPreviewHooksLocalTrackedFilesSkip(t *testing.T) {
	rels := []string{claudeLocalHookRel, codexHookRel, piInboundRel}
	for _, tracked := range []bool{true, false} {
		for _, rel := range rels {
			name := "untracked/" + rel
			if tracked {
				name = "tracked/" + rel
			}
			t.Run(name, func(t *testing.T) {
				root, env, _ := setupWriteFixture(t)
				for _, other := range rels {
					if other == rel {
						continue
					}
					writeLocalSetupFixtureFile(t, root, other, hookFileContents(other, false))
				}
				if tracked {
					stageFixtureFile(t, root, rel, hookFileContents(rel, true), env)
				} else {
					writeLocalSetupFixtureFile(t, root, rel, hookFileContents(rel, true))
				}
				decisions := PreviewHooks(env, root, true, &setupTracking{})
				decision := previewDecision(t, decisions, rel)
				if tracked {
					if decision.Action != HookFileSkipped || !strings.Contains(decision.Reason, "is tracked; --local leaves it as is") {
						t.Fatalf("tracked %s: action=%d reason=%q, want Skipped with the tracked note", rel, decision.Action, decision.Reason)
					}
				} else if decision.Action != HookFileWrites {
					t.Fatalf("untracked stale %s: action=%d, want Writes (the refresh rewrites it)", rel, decision.Action)
				}
			})
		}
	}
}

// TestPreviewHooksLocalStates covers the remaining local states: a current
// file is Unchanged, a missing file is one the refresh Writes, an unmarked
// pi extension is the writer's own warning-leave-alone (Unchanged), and a
// tracked unmergeable settings file follows the writer's skip note (the
// TestTrackedMalformedManagedFiles fixture's own behavior).
func TestPreviewHooksLocalStates(t *testing.T) {
	t.Run("current unchanged", func(t *testing.T) {
		root, env, _ := setupWriteFixture(t)
		for _, rel := range []string{claudeLocalHookRel, codexHookRel, piInboundRel} {
			stageFixtureFile(t, root, rel, hookFileContents(rel, false), env)
		}
		decisions := PreviewHooks(env, root, true, &setupTracking{})
		for _, rel := range []string{claudeLocalHookRel, codexHookRel, piInboundRel} {
			if d := previewDecision(t, decisions, rel); d.Action != HookFileUnchanged {
				t.Fatalf("%s: action=%d, want Unchanged even when tracked and current", rel, d.Action)
			}
		}
	})
	t.Run("missing writes", func(t *testing.T) {
		root, env, _ := setupWriteFixture(t)
		decisions := PreviewHooks(env, root, true, &setupTracking{})
		for _, rel := range []string{claudeLocalHookRel, codexHookRel, piInboundRel} {
			if d := previewDecision(t, decisions, rel); d.Action != HookFileWrites {
				t.Fatalf("missing %s: action=%d, want Writes (the refresh creates it)", rel, d.Action)
			}
		}
	})
	t.Run("unmarked pi unchanged even when tracked", func(t *testing.T) {
		root, env, _ := setupWriteFixture(t)
		stageFixtureFile(t, root, piInboundRel, "// project-owned extension\n", env)
		if d := previewDecision(t, PreviewHooks(env, root, true, &setupTracking{}), piInboundRel); d.Action != HookFileUnchanged {
			t.Fatalf("unmarked pi: action=%d, want Unchanged (the writer warns and leaves it untouched)", d.Action)
		}
	})
	t.Run("tracked unmergeable settings follows the writer skip", func(t *testing.T) {
		root, env, _ := setupWriteFixture(t)
		stageFixtureFile(t, root, claudeLocalHookRel, "{ broken\n", env)
		stageFixtureFile(t, root, codexHookRel, "{ broken\n", env)
		decisions := PreviewHooks(env, root, true, &setupTracking{})
		if d := previewDecision(t, decisions, claudeLocalHookRel); d.Action != HookFileSkipped || !strings.Contains(d.Reason, "is tracked") {
			t.Fatalf("tracked settings: action=%d reason=%q, want the writer's tracked skip", d.Action, d.Reason)
		}
		if d := previewDecision(t, decisions, codexHookRel); d.Action != HookFileRefused || !strings.Contains(d.Reason, "unreadable or unpaired") {
			t.Fatalf("codex: action=%d reason=%q, want the refusal the row has always named", d.Action, d.Reason)
		}
	})
}

// TestPreviewHooksCanonicalHasNoSkip proves canonical mode has no tracked
// skip: tracked stale files are Writes (the canonical refresh rewrites them
// with its tracked-file warning), the current ones are Unchanged, and the
// canonical split (shared reminder, local doctor) stays Unchanged with the
// writer's note.
func TestPreviewHooksCanonicalHasNoSkip(t *testing.T) {
	t.Run("tracked stale writes", func(t *testing.T) {
		root, env, _ := setupWriteFixture(t)
		for _, rel := range []string{".claude/settings.json", codexHookRel, piInboundRel} {
			stageFixtureFile(t, root, rel, hookFileContents(rel, true), env)
		}
		decisions := PreviewHooks(env, root, false, &setupTracking{})
		for _, rel := range []string{".claude/settings.json", codexHookRel, piInboundRel} {
			if d := previewDecision(t, decisions, rel); d.Action != HookFileWrites {
				t.Fatalf("%s: action=%d, want Writes: canonical mode has no tracked skip", rel, d.Action)
			}
		}
	})
	t.Run("canonical split unchanged", func(t *testing.T) {
		root, env, _ := setupWriteFixture(t)
		// The shared side of a current split carries the reminder event; the
		// local side carries the SessionStart doctor. Feedback is user-only.
		shared := jsonjs.StringifyIndent(jsonjs.O("hooks", jsonjs.O(
			"UserPromptSubmit", []any{jsonjs.O("hooks", []any{jsonjs.O("type", "command", "command", setuptext.SetupHookReminder())})},
		)), 2) + "\n"
		writeLocalSetupFixtureFile(t, root, ".claude/settings.json", shared)
		writeLocalSetupFixtureFile(t, root, claudeLocalHookRel, settingsFixtureWithEvent("SessionStart", setuptext.SetupHookDoctor()))
		if d := previewDecision(t, PreviewHooks(env, root, false, &setupTracking{}), ".claude/settings.json"); d.Action != HookFileUnchanged {
			t.Fatalf("canonical split: action=%d, want Unchanged (the writer keeps the split as it is)", d.Action)
		}
	})
	t.Run("missing shared file with full local hooks", func(t *testing.T) {
		root, env, _ := setupWriteFixture(t)
		writeLocalSetupFixtureFile(t, root, claudeLocalHookRel, *setuptext.SettingsHooksResult(nil))
		decisions := PreviewHooks(env, root, false, &setupTracking{})
		if d := previewDecision(t, decisions, ".claude/settings.json"); d.Action != HookFileUnchanged {
			t.Fatalf("missing shared file: action=%d, want Unchanged when both managed events are local", d.Action)
		}
	})
}

// TestPreviewHooksUnresolvableTrackingSkips proves trackingUnknown shares
// the skip branch of the decision: with git out of PATH inside a repository
// the files are neither Writes nor Refused — they are Skipped, with the
// writer's own unresolvable-lookup note.
func TestPreviewHooksUnresolvableTrackingSkips(t *testing.T) {
	root, env, _ := setupWriteFixture(t)
	for _, rel := range []string{claudeLocalHookRel, codexHookRel, piInboundRel} {
		stageFixtureFile(t, root, rel, hookFileContents(rel, true), env)
	}
	env["PATH"] = t.TempDir()
	decisions := PreviewHooks(env, root, true, &setupTracking{})
	for _, rel := range []string{claudeLocalHookRel, codexHookRel, piInboundRel} {
		d := previewDecision(t, decisions, rel)
		if d.Action != HookFileSkipped || !strings.Contains(d.Reason, "could not tell whether") || !strings.Contains(d.Reason, "--local leaves it as is") {
			t.Fatalf("%s: action=%d reason=%q, want Skipped with the unresolvable-lookup note", rel, d.Action, d.Reason)
		}
	}
}

// TestLocalTrackedSkipNoteBytes pins the full byte content of the writer's
// skip notes — the tracked note and the unresolvable-lookup note — for all
// three hook files, and proves the shared decision reports the same bytes
// as its Reason: the writer prints from the shared decision, so the row and
// the writers cannot drift apart from one note text. The writer builds its
// paths from platform.ProjectRoot(env, cwd), so the preview is called with
// that same resolved root, exactly as the plan and the apply table call it.
func TestLocalTrackedSkipNoteBytes(t *testing.T) {
	t.Run("tracked", func(t *testing.T) {
		root, env, ctx := setupWriteFixture(t)
		previewRoot := platform.ProjectRoot(env, root)
		rels := []string{claudeLocalHookRel, codexHookRel, piInboundRel}
		for _, rel := range rels {
			stageFixtureFile(t, root, rel, hookFileContents(rel, true), env)
		}
		code, out, msg := runSetupWrite([]string{"--local"}, ctx, env, root)
		if code != 0 {
			t.Fatalf("code=%d out=%s msg=%s", code, out, msg)
		}
		decisions := PreviewHooks(env, previewRoot, true, &setupTracking{})
		for _, rel := range rels {
			file := filepath.Join(previewRoot, filepath.FromSlash(rel))
			want := file + " is tracked; --local leaves it as is (run 'soho setup' on a work branch to refresh it)\n"
			if !strings.Contains(out, want) {
				t.Fatalf("missing note bytes %q in:\n%s", want, out)
			}
			d := previewDecision(t, decisions, rel)
			if d.Action != HookFileSkipped || d.Reason != strings.TrimSuffix(want, "\n") {
				t.Fatalf("%s: action=%d reason=%q, want the skipped decision with the identical note text", rel, d.Action, d.Reason)
			}
		}
	})
	t.Run("unresolvable", func(t *testing.T) {
		root, env, ctx := setupWriteFixture(t)
		rels := []string{claudeLocalHookRel, codexHookRel, piInboundRel}
		for _, rel := range rels {
			stageFixtureFile(t, root, rel, hookFileContents(rel, true), env)
		}
		env["PATH"] = t.TempDir()
		code, out, msg := runSetupWrite([]string{"--local"}, ctx, env, root)
		if code != 0 {
			t.Fatalf("code=%d out=%s msg=%s", code, out, msg)
		}
		previewRoot := platform.ProjectRoot(env, root)
		decisions := PreviewHooks(env, previewRoot, true, &setupTracking{})
		for _, rel := range rels {
			file := filepath.Join(previewRoot, filepath.FromSlash(rel))
			want := "could not tell whether " + file + " is tracked (git not found); --local leaves it as is\n"
			if !strings.Contains(out, want) {
				t.Fatalf("missing note bytes %q in:\n%s", want, out)
			}
			d := previewDecision(t, decisions, rel)
			if d.Action != HookFileSkipped || d.Reason != strings.TrimSuffix(want, "\n") {
				t.Fatalf("%s: action=%d reason=%q, want the skipped decision with the identical note text", rel, d.Action, d.Reason)
			}
		}
	})
}
