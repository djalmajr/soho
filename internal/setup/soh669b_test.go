package setup

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/djalmajr/soho/internal/jsonjs"
	"github.com/djalmajr/soho/internal/setuptext"
)

// feedbackRowCount counts every feedback hook entry of either recognized
// form in the decoded command text.
func feedbackRowCount(t *testing.T, raw []byte) int {
	t.Helper()
	return strings.Count(decodeHookText(t, raw), "soho hook feedback")
}

// TestSoh669SetupWritesOnlyReminderAndDoctorOnce proves fresh setup and its
// rerun write no project feedback hook in either settings location.
func TestSoh669SetupWritesOnlyReminderAndDoctorOnce(t *testing.T) {
	for _, mode := range []struct {
		name string
		args []string
		rel  string
	}{
		{"canonical", nil, ".claude/settings.json"},
		{"local", []string{"--local"}, ".claude/settings.local.json"},
	} {
		t.Run(mode.name, func(t *testing.T) {
			root, env, ctx := codexSetupFixture(t)
			code, out, msg := runSetupWrite(mode.args, ctx, env, root)
			if code != 0 {
				t.Fatalf("setup: %d %s %s", code, out, msg)
			}
			file := filepath.Join(root, filepath.FromSlash(mode.rel))
			hooksWant := "hooks written: " + file + " (UserPromptSubmit reminder, SessionStart doctor, Stop)\n"
			if !strings.Contains(out, hooksWant) {
				t.Fatalf("fresh setup lost the pinned hooks-written line %q:\n%s", hooksWant, out)
			}
			codexWant := "hooks written: " + filepath.Join(root, filepath.FromSlash(".codex/hooks.json")) + " (UserPromptSubmit reminder + SessionStart doctor, codex)\n"
			if !strings.Contains(out, codexWant) {
				t.Fatalf("fresh setup lost the pinned codex hooks-written line %q:\n%s", codexWant, out)
			}
			raw := mustReadFile(t, file)
			if n := feedbackRowCount(t, []byte(raw)); n != 0 {
				t.Fatalf("fresh setup: feedback rows = %d, want 0:\n%s", n, raw)
			}
			decoded := decodeHookText(t, []byte(raw))
			if !strings.Contains(decoded, "soho hook reminder\n") || !strings.Contains(decoded, "soho hook doctor\n") {
				t.Fatalf("fresh setup lost the other hooks:\n%s", raw)
			}
			if strings.Contains(raw, `"PostToolUse"`) {
				t.Fatalf("fresh setup carries a PostToolUse event:\n%s", raw)
			}
			code, out, msg = runSetupWrite(mode.args, ctx, env, root)
			if code != 0 {
				t.Fatalf("rerun: %d %s %s", code, out, msg)
			}
			again := mustReadFile(t, file)
			if again != raw {
				t.Fatalf("rerun changed the file:\n%s\n---\n%s", raw, again)
			}
			if n := feedbackRowCount(t, []byte(again)); n != 0 {
				t.Fatalf("rerun: feedback rows = %d, want 0:\n%s", n, again)
			}
			if !strings.Contains(out, "unchanged: "+file+"\n") {
				t.Fatalf("rerun did not report the file unchanged: %s", out)
			}
		})
	}
}

// TestSoh669PlanOmitsFeedbackAndWritesNothing proves --plan does not name
// the user-only feedback hook and leaves every file as it is.
func TestSoh669PlanOmitsFeedbackAndWritesNothing(t *testing.T) {
	root, env, ctx := tm5LocalFixture(t)
	seed := "{\"custom\":true,\"hooks\":{\"PostToolUse\":[{\"matcher\":\"user-row\",\"hooks\":[{\"type\":\"command\",\"command\":\"echo user hook\",\"timeout\":42}]}],\"UserPromptSubmit\":[{\"hooks\":[{\"type\":\"command\",\"command\":\"echo user prompt hook\"}]}]}}\n"
	writeLocalSetupFixtureFile(t, root, ".claude/settings.json", seed)
	before := mustReadFile(t, filepath.Join(root, ".claude", "settings.json"))
	code, out, msg := runSetupWrite([]string{"--plan"}, ctx, env, root)
	if code != 0 {
		t.Fatalf("plan: %d %s %s", code, out, msg)
	}
	if strings.Contains(out, "soho hook feedback") {
		t.Fatalf("plan names the user-only feedback hook:\n%s", out)
	}
	if after := mustReadFile(t, filepath.Join(root, ".claude", "settings.json")); after != before {
		t.Fatalf("plan wrote the settings file:\n%s\n---\n%s", before, after)
	}
}

// TestSoh669PreservesUserRows proves setup removes only its feedback entry;
// foreign rows, row metadata and other events survive in both modes.
func TestSoh669PreservesUserRows(t *testing.T) {
	for _, mode := range []struct {
		name string
		args []string
		rel  string
	}{
		{"canonical", nil, ".claude/settings.json"},
		{"local", []string{"--local"}, ".claude/settings.local.json"},
	} {
		t.Run(mode.name, func(t *testing.T) {
			root, env, ctx := codexSetupFixture(t)
			seed := "{\"custom\":true,\"hooks\":{\"PostToolUse\":[" +
				"{\"matcher\":\"mixed\",\"hooks\":[" +
				"{\"type\":\"command\",\"command\":\"soho hook feedback\",\"timeout\":73}," +
				"{\"type\":\"command\",\"command\":\"echo user hook\",\"timeout\":42}" +
				"]}," +
				"{\"hooks\":[{\"type\":\"command\",\"command\":\"echo standalone user hook\"}]}" +
				"],\"UserPromptSubmit\":[{\"hooks\":[{\"type\":\"command\",\"command\":\"echo user prompt hook\"}]}]}}\n"
			writeLocalSetupFixtureFile(t, root, mode.rel, seed)
			if code, out, msg := runSetupWrite(mode.args, ctx, env, root); code != 0 {
				t.Fatalf("setup: %d %s %s", code, out, msg)
			}
			raw := mustReadFile(t, filepath.Join(root, filepath.FromSlash(mode.rel)))
			decoded := decodeHookText(t, []byte(raw))
			for _, user := range []string{"echo user hook\n", "echo standalone user hook\n", "echo user prompt hook\n"} {
				if !strings.Contains(decoded, user) {
					t.Fatalf("a user row did not survive:\n%s", raw)
				}
			}
			if n := feedbackRowCount(t, []byte(raw)); n != 0 {
				t.Fatalf("feedback rows = %d, want 0:\n%s", n, raw)
			}
			for _, member := range []string{`"matcher": "mixed"`, `"timeout": 42`} {
				if !strings.Contains(raw, member) {
					t.Fatalf("the mixed row lost %s:\n%s", member, raw)
				}
			}
			if !strings.Contains(raw, `"custom": true`) {
				t.Fatalf("the file lost its foreign settings:\n%s", raw)
			}
			if code, _, msg := runSetupWrite(mode.args, ctx, env, root); code != 0 {
				t.Fatalf("rerun: %d %s", code, msg)
			}
			if again := mustReadFile(t, filepath.Join(root, filepath.FromSlash(mode.rel))); again != raw {
				t.Fatalf("rerun changed the file:\n%s\n---\n%s", raw, again)
			}
		})
	}
}

// TestSoh669GuardHooksRemoveFeedback proves the guarded variant writes only
// guarded reminder and doctor hooks and never a project feedback hook.
func TestSoh669GuardHooksRemoveFeedback(t *testing.T) {
	root, env, ctx := codexSetupFixture(t)
	if code, out, msg := runSetupWrite([]string{"--guard-hooks"}, ctx, env, root); code != 0 {
		t.Fatalf("guarded setup: %d %s %s", code, out, msg)
	}
	file := filepath.Join(root, ".claude", "settings.json")
	raw := mustReadFile(t, file)
	if n := feedbackRowCount(t, []byte(raw)); n != 0 {
		t.Fatalf("guarded setup wrote feedback rows = %d:\n%s", n, raw)
	}
	for _, command := range []string{setuptext.GuardedHookReminder(), setuptext.GuardedHookDoctor()} {
		if !strings.Contains(decodeHookText(t, []byte(raw)), command) {
			t.Fatalf("guarded setup lost %s:\n%s", command, raw)
		}
	}
	guardCode, guardOut, guardMsg := runSetupWrite([]string{"--guard-hooks"}, ctx, env, root)
	if guardCode != 0 {
		t.Fatalf("guarded rerun: %d %s %s", guardCode, guardOut, guardMsg)
	}
	if again := mustReadFile(t, file); again != raw {
		t.Fatalf("guarded rerun changed the file:\n%s\n---\n%s", raw, again)
	}
	if !strings.Contains(guardOut, "unchanged: "+file+"\n") {
		t.Fatalf("guarded rerun did not report the file unchanged: %s", guardOut)
	}
	if code, _, msg := runSetupWrite(nil, ctx, env, root); code != 0 {
		t.Fatalf("plain rerun: %d %s", code, msg)
	}
	if again := mustReadFile(t, file); again != raw {
		t.Fatalf("plain rerun changed the guarded file:\n%s\n---\n%s", raw, again)
	}
}

// TestSoh669GuardToggleRemovesFeedbackInPlace proves a hand-seeded feedback
// entry is removed while the foreign entry in the same row survives.
func TestSoh669GuardToggleRemovesFeedbackInPlace(t *testing.T) {
	root, env, ctx := codexSetupFixture(t)
	seed := "{\"hooks\":{\"PostToolUse\":[{\"matcher\":\"keep\",\"hooks\":[{\"type\":\"command\",\"command\":\"soho hook feedback\",\"timeout\":73},{\"type\":\"command\",\"command\":\"echo user hook\"}]}]}}\n"
	writeLocalSetupFixtureFile(t, root, ".claude/settings.json", seed)
	if code, out, msg := runSetupWrite([]string{"--guard-hooks"}, ctx, env, root); code != 0 {
		t.Fatalf("guarded setup: %d %s %s", code, out, msg)
	}
	raw := mustReadFile(t, filepath.Join(root, ".claude", "settings.json"))
	if n := feedbackRowCount(t, []byte(raw)); n != 0 {
		t.Fatalf("guarded setup left feedback rows = %d:\n%s", n, raw)
	}
	for _, want := range []string{"echo user hook", `"matcher": "keep"`} {
		if !strings.Contains(raw, want) {
			t.Fatalf("the foreign row lost %s:\n%s", want, raw)
		}
	}
}

// TestSoh669RerunRemovesAllFeedbackRows proves duplicated plain and guarded
// feedback entries are all removed and the empty event disappears.
func TestSoh669RerunRemovesAllFeedbackRows(t *testing.T) {
	root, env, ctx := codexSetupFixture(t)
	seed := "{\"hooks\":{\"PostToolUse\":[" +
		"{\"hooks\":[{\"type\":\"command\",\"command\":\"soho hook feedback\"}]}," +
		"{\"hooks\":[{\"type\":\"command\",\"command\":\"" + setuptext.GuardedHookFeedback() + "\"}]}]}}\n"
	writeLocalSetupFixtureFile(t, root, ".claude/settings.json", seed)
	if code, out, msg := runSetupWrite(nil, ctx, env, root); code != 0 {
		t.Fatalf("setup: %d %s %s", code, out, msg)
	}
	raw := mustReadFile(t, filepath.Join(root, ".claude", "settings.json"))
	if n := feedbackRowCount(t, []byte(raw)); n != 0 || strings.Contains(raw, `"PostToolUse"`) {
		t.Fatalf("feedback rows = %d or event remains:\n%s", n, raw)
	}
}

// TestSoh669RecognizedFeedbackCommands proves recognition still covers both
// forms so setup can remove old project entries without touching foreign ones.
func TestSoh669RecognizedFeedbackCommands(t *testing.T) {
	known := recognizedSohoCommands("PostToolUse")
	has := func(want string) bool {
		for _, k := range known {
			if k == want {
				return true
			}
		}
		return false
	}
	if !has(setuptext.SetupHookFeedback()) || !has(setuptext.GuardedHookFeedback()) {
		t.Fatalf("recognizedSohoCommands(PostToolUse) = %q, want both feedback forms", known)
	}
	plain := []any{jsonjsRowWithCommand(setuptext.SetupHookFeedback(), "echo user")}
	if !rowsContainSoho(plain, known) {
		t.Fatal("rowsContainSoho does not recognize the plain feedback command")
	}
	guarded := []any{jsonjsRowWithCommand(setuptext.GuardedHookFeedback())}
	if !rowsContainSoho(guarded, known) {
		t.Fatal("rowsContainSoho does not recognize the guarded feedback command")
	}
	kept := rowsWithoutSoho(plain, known)
	if len(kept) != 1 {
		t.Fatalf("rowsWithoutSoho kept %d rows, want the user row only: %v", len(kept), kept)
	}
	rendered := jsonjs.StringifyIndent(kept, 2) + "\n"
	if decoded := decodeHookText(t, []byte(rendered)); strings.Contains(decoded, "soho hook feedback") || !strings.Contains(decoded, "echo user\n") {
		t.Fatalf("rowsWithoutSoho did not strip only the soho entry: %s", decoded)
	}
	foreign := []any{jsonjsRowWithCommand("echo user")}
	if rowsContainSoho(foreign, known) {
		t.Fatal("rowsContainSoho recognized a foreign command")
	}
}

// TestSoh669SharedMigrationDropsFeedbackRow proves local migration removes
// the old shared feedback entry and keeps the user's entries.
func TestSoh669SharedMigrationDropsFeedbackRow(t *testing.T) {
	root := t.TempDir()
	seed := "{\"hooks\":{\"PostToolUse\":[" +
		"{\"matcher\":\"m\",\"hooks\":[{\"type\":\"command\",\"command\":\"soho hook feedback\"},{\"type\":\"command\",\"command\":\"echo user hook\"}]}," +
		"{\"hooks\":[{\"type\":\"command\",\"command\":\"" + setuptext.GuardedHookFeedback() + "\"}]}" +
		"]}}\n"
	writeLocalSetupFixtureFile(t, root, ".claude/settings.json", seed)
	file, after := sharedHooksMigration(root)
	if after == nil {
		t.Fatal("sharedHooksMigration reported no change for a shared file carrying the feedback row")
	}
	if file != filepath.Join(root, ".claude", "settings.json") {
		t.Fatalf("migration targeted %s", file)
	}
	if strings.Contains(*after, "soho hook feedback") {
		t.Fatalf("the feedback row survived the migration:\n%s", *after)
	}
	if !strings.Contains(*after, "echo user hook") {
		t.Fatalf("the migration dropped the user's entry:\n%s", *after)
	}
}

// TestSoh669FeedbackDoesNotTriggerDuplicateWarning proves feedback alone is
// not a managed duplicate across the canonical and local files.
func TestSoh669FeedbackDoesNotTriggerDuplicateWarning(t *testing.T) {
	root, env, ctx := tm5LocalFixture(t)
	seed := "{\"hooks\":{\"PostToolUse\":[{\"hooks\":[{\"type\":\"command\",\"command\":\"soho hook feedback\"}]}]}}\n"
	writeLocalSetupFixtureFile(t, root, ".claude/settings.local.json", seed)
	writeLocalSetupFixtureFile(t, root, ".claude/settings.json", seed)
	code, out, msg := runSetupWrite(nil, ctx, env, root)
	if code != 0 {
		t.Fatalf("setup: %d %s %s", code, out, msg)
	}
	if strings.Count(out+msg, "hooks run twice") != 0 {
		t.Fatalf("feedback alone triggered the duplicate warning: out=%s msg=%s", out, msg)
	}
	shared := mustReadFile(t, filepath.Join(root, ".claude", "settings.json"))
	if feedbackRowCount(t, []byte(shared)) != 0 {
		t.Fatalf("shared feedback entry survived:\n%s", shared)
	}
}

// TestSoh669RefusesMalformedPostToolUse proves the removal path retains the
// merge's malformed-shape refusals.
func TestSoh669RefusesMalformedPostToolUse(t *testing.T) {
	bad := []string{
		"{\"hooks\":{\"PostToolUse\":{\"not\":\"an array\"}}}\n",
		"{\"hooks\":{\"PostToolUse\":[\"scalar\"]}}\n",
		"{\"hooks\":{\"PostToolUse\":[{\"hooks\":[{\"command\":42}]}]}}\n",
	}
	for _, content := range bad {
		if got := setuptext.SettingsHooksResult(&content); got != nil {
			t.Fatalf("merge accepted a malformed PostToolUse: %s -> %s", content, *got)
		}
		if got := setuptext.SettingsHooksGuardedResult(&content); got != nil {
			t.Fatalf("guarded merge accepted a malformed PostToolUse: %s -> %s", content, *got)
		}
	}
	for _, mode := range []struct {
		name string
		args []string
		rel  string
	}{
		{"canonical", nil, ".claude/settings.json"},
		{"local", []string{"--local"}, ".claude/settings.local.json"},
	} {
		t.Run(mode.name, func(t *testing.T) {
			root, env, ctx := codexSetupFixture(t)
			writeLocalSetupFixtureFile(t, root, mode.rel, bad[0])
			code, _, msg := runSetupWrite(mode.args, ctx, env, root)
			if code != 4 || !strings.Contains(msg, "could not merge hooks into") {
				t.Fatalf("code=%d msg=%q, want the writer's refusal", code, msg)
			}
			if got := mustReadFile(t, filepath.Join(root, filepath.FromSlash(mode.rel))); got != bad[0] {
				t.Fatalf("the refusal rewrote the file:\n%s", got)
			}
		})
	}
}

// TestSoh669FeedbackMergeIsIdempotentAtTheMergeLayer pins the merge itself:
// it is stable in both guard forms and never writes feedback.
func TestSoh669FeedbackMergeIsIdempotentAtTheMergeLayer(t *testing.T) {
	var content *string
	once := setuptext.SettingsHooksResult(content)
	if once == nil {
		t.Fatal("merge of an empty file refused")
	}
	if strings.Contains(*once, "soho hook feedback") {
		t.Fatalf("merge wrote feedback:\n%s", *once)
	}
	twice := setuptext.SettingsHooksResult(once)
	if twice == nil || *twice != *once {
		t.Fatalf("merge is not idempotent:\n%s\n---\n%s", *once, *twice)
	}
	guarded := setuptext.SettingsHooksGuardedResult(once)
	if guarded == nil || strings.Contains(*guarded, "soho hook feedback") {
		t.Fatalf("guarded merge wrote feedback:\n%s", *guarded)
	}
	for _, command := range []string{setuptext.GuardedHookReminder(), setuptext.GuardedHookDoctor()} {
		if !strings.Contains(*guarded, command) {
			t.Fatalf("guarded merge lost %s:\n%s", command, *guarded)
		}
	}
	again := setuptext.SettingsHooksGuardedResult(guarded)
	if again == nil || *again != *guarded {
		t.Fatalf("guarded merge is not idempotent:\n%s\n---\n%s", *guarded, *again)
	}
	kept := setuptext.SettingsHooksResult(guarded)
	if kept == nil || *kept != *guarded {
		t.Fatalf("unguarded merge changed the guarded file:\n%s\n---\n%s", *guarded, *kept)
	}
	invalid := "invalid JSON"
	if setuptext.SettingsHooksResult(&invalid) != nil {
		t.Fatal("merge accepted invalid JSON")
	}
}

// TestSoh669DryRunWouldMergeOnlyProjectHooks pins the dry-run line.
func TestSoh669DryRunWouldMergeOnlyProjectHooks(t *testing.T) {
	root, env, ctx := codexSetupFixture(t)
	code, out, msg := runSetupWrite([]string{"--dry-run"}, ctx, env, root)
	if code != 0 {
		t.Fatalf("dry-run: %d %s %s", code, out, msg)
	}
	settings := filepath.Join(root, ".claude", "settings.json")
	want := "\n# would merge into " + settings + ": UserPromptSubmit + SessionStart + Stop hooks\n"
	if !strings.Contains(out, want) {
		t.Fatalf("dry-run lost the pinned would-merge line %q:\n%s", want, out)
	}
	codexWant := "# would merge into " + root + "/.codex/hooks.json: UserPromptSubmit reminder + SessionStart doctor (codex)\n"
	if !strings.Contains(out, codexWant) {
		t.Fatalf("dry-run lost the pinned codex would-merge line %q:\n%s", codexWant, out)
	}
	if _, err := os.Stat(settings); !os.IsNotExist(err) {
		t.Fatalf("dry-run wrote the settings file: %v", err)
	}
}

// TestSoh669GuardedDryRunHeaderOmitsFeedback pins the guarded header: it
// names only the project and Codex hooks that setup actually writes.
func TestSoh669GuardedDryRunHeaderOmitsFeedback(t *testing.T) {
	root, env, ctx := codexSetupFixture(t)
	code, out, msg := runSetupWrite([]string{"--dry-run", "--guard-hooks"}, ctx, env, root)
	if code != 0 {
		t.Fatalf("guarded dry-run: %d %s %s", code, out, msg)
	}
	header := ""
	for _, line := range strings.Split(out, "\n") {
		if strings.HasPrefix(line, "# guarded hooks: ") {
			header = line
			break
		}
	}
	if header == "" {
		t.Fatalf("no guarded hooks header:\n%s", out)
	}
	for _, want := range []string{
		setuptext.GuardedHookReminder(),
		setuptext.GuardedHookDoctor(),
		setuptext.GuardedHookCodexReminder(),
		setuptext.GuardedHookCodexDoctor(),
	} {
		if !strings.Contains(header, want) {
			t.Fatalf("guarded header lost %q: %q", want, header)
		}
	}
	if strings.Contains(header, setuptext.GuardedHookFeedback()) {
		t.Fatalf("guarded header names feedback: %q", header)
	}
}

// jsonjsRowWithCommand renders one hook row carrying the given commands.
func jsonjsRowWithCommand(commands ...string) any {
	list := make([]any, 0, len(commands))
	for _, command := range commands {
		list = append(list, jsonjs.O("type", "command", "command", command))
	}
	return jsonjs.O("hooks", list)
}

// TestSoh669PathWarningNamesOnlyProjectHooks pins the PATH warning after the
// feedback hook became user-only.
func TestSoh669PathWarningNamesOnlyProjectHooks(t *testing.T) {
	root, env, ctx := codexSetupFixture(t)
	env["PATH"] = t.TempDir()
	code, out, stderr := runSetupWrite(nil, ctx, env, root)
	if code != 0 {
		t.Fatalf("setup: %d %s %s", code, out, stderr)
	}
	const want = "SessionStart hook cannot resolve soho in PATH; add the native soho binary to PATH so the generated hooks ('soho hook reminder', 'soho hook doctor' and 'soho hook stop') can run"
	if !strings.Contains(stderr, want) {
		t.Fatalf("setup without soho on PATH lost the warning %q:\n%s", want, stderr)
	}
	if strings.Contains(stderr, "soho hook feedback") {
		t.Fatalf("PATH warning names the user-only feedback hook:\n%s", stderr)
	}
}
