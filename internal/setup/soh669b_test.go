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
// form in the decoded command text: the plain and the guarded command both
// contain the substring "soho hook feedback".
func feedbackRowCount(t *testing.T, raw []byte) int {
	t.Helper()
	return strings.Count(decodeHookText(t, raw), "soho hook feedback")
}

// TestSoh669SetupWritesFeedbackHookOnce proves the fresh setup writes the
// PostToolUse row and a rerun leaves exactly one (SOH-669 E1). It pins the
// 'hooks written' line byte for byte in both modes (review F1: the line
// must fail when the PostToolUse part is dropped) and pins the codex
// 'hooks written' line beside it (decision 7 sweep; SOH-669 adds no codex
// feedback row).
func TestSoh669SetupWritesFeedbackHookOnce(t *testing.T) {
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
			hooksWant := "hooks written: " + file + " (UserPromptSubmit reminder, SessionStart doctor, PostToolUse feedback)\n"
			if !strings.Contains(out, hooksWant) {
				t.Fatalf("fresh setup lost the pinned hooks-written line %q:\n%s", hooksWant, out)
			}
			codexWant := "hooks written: " + filepath.Join(root, filepath.FromSlash(".codex/hooks.json")) + " (UserPromptSubmit reminder + SessionStart doctor, codex)\n"
			if !strings.Contains(out, codexWant) {
				t.Fatalf("fresh setup lost the pinned codex hooks-written line %q:\n%s", codexWant, out)
			}
			raw := mustReadFile(t, file)
			if n := feedbackRowCount(t, []byte(raw)); n != 1 {
				t.Fatalf("fresh setup: feedback rows = %d, want 1:\n%s", n, raw)
			}
			decoded := decodeHookText(t, []byte(raw))
			if !strings.Contains(decoded, "soho hook reminder\n") || !strings.Contains(decoded, "soho hook doctor\n") {
				t.Fatalf("fresh setup lost the other hooks:\n%s", raw)
			}
			if !strings.Contains(raw, `"PostToolUse"`) {
				t.Fatalf("fresh setup carries no PostToolUse event:\n%s", raw)
			}
			code, out, msg = runSetupWrite(mode.args, ctx, env, root)
			if code != 0 {
				t.Fatalf("rerun: %d %s %s", code, out, msg)
			}
			again := mustReadFile(t, file)
			if again != raw {
				t.Fatalf("rerun changed the file:\n%s\n---\n%s", raw, again)
			}
			if n := feedbackRowCount(t, []byte(again)); n != 1 {
				t.Fatalf("rerun: feedback rows = %d, want 1:\n%s", n, again)
			}
			if !strings.Contains(out, "unchanged: "+file+"\n") {
				t.Fatalf("rerun did not report the file unchanged: %s", out)
			}
		})
	}
}

// TestSoh669PlanNamesHookAndWritesNothing proves --plan names the
// PostToolUse feedback hook and leaves every file as it is (SOH-669 E2).
func TestSoh669PlanNamesHookAndWritesNothing(t *testing.T) {
	root, env, ctx := tm5LocalFixture(t)
	seed := "{\"custom\":true,\"hooks\":{\"PostToolUse\":[{\"matcher\":\"user-row\",\"hooks\":[{\"type\":\"command\",\"command\":\"echo user hook\",\"timeout\":42}]}],\"UserPromptSubmit\":[{\"hooks\":[{\"type\":\"command\",\"command\":\"echo user prompt hook\"}]}]}}\n"
	writeLocalSetupFixtureFile(t, root, ".claude/settings.json", seed)
	before := mustReadFile(t, filepath.Join(root, ".claude", "settings.json"))
	code, out, msg := runSetupWrite([]string{"--plan"}, ctx, env, root)
	if code != 0 {
		t.Fatalf("plan: %d %s %s", code, out, msg)
	}
	if !strings.Contains(out, "soho hook feedback") {
		t.Fatalf("plan does not name the feedback hook:\n%s", out)
	}
	if after := mustReadFile(t, filepath.Join(root, ".claude", "settings.json")); after != before {
		t.Fatalf("plan wrote the settings file:\n%s\n---\n%s", before, after)
	}
}

// TestSoh669PreservesUserRows proves the user's own rows survive the merge
// — a foreign entry in the same row as the feedback command keeps its place
// and members — and the feedback row joins them exactly once (SOH-669 E2).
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
			if n := feedbackRowCount(t, []byte(raw)); n != 1 {
				t.Fatalf("feedback rows = %d, want 1:\n%s", n, raw)
			}
			for _, member := range []string{`"matcher": "mixed"`, `"timeout": 73`, `"timeout": 42`} {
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

// TestSoh669GuardHooksWrapFeedbackHook proves the guard-hooks variant wraps
// the feedback command like the other hooks, and the guarded row survives
// an unguarded rerun (SOH-669 E3).
func TestSoh669GuardHooksWrapFeedbackHook(t *testing.T) {
	root, env, ctx := codexSetupFixture(t)
	if code, out, msg := runSetupWrite([]string{"--guard-hooks"}, ctx, env, root); code != 0 {
		t.Fatalf("guarded setup: %d %s %s", code, out, msg)
	}
	file := filepath.Join(root, ".claude", "settings.json")
	raw := mustReadFile(t, file)
	if n := strings.Count(decodeHookText(t, []byte(raw)), setuptext.GuardedHookFeedback()+"\n"); n != 1 {
		t.Fatalf("guarded setup: guarded feedback rows = %d, want 1:\n%s", n, raw)
	}
	if n := feedbackRowCount(t, []byte(raw)); n != 1 {
		t.Fatalf("guarded setup: feedback rows = %d, want 1:\n%s", n, raw)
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
	// An unguarded rerun over the guarded row keeps the guarded form, as
	// the setuptext merge keeps the guarded reminder and doctor.
	if code, _, msg := runSetupWrite(nil, ctx, env, root); code != 0 {
		t.Fatalf("plain rerun: %d %s", code, msg)
	}
	if again := mustReadFile(t, file); again != raw {
		t.Fatalf("plain rerun changed the guarded file:\n%s\n---\n%s", raw, again)
	}
}

// TestSoh669GuardToggleReplacesInPlace proves the guard-hooks variant
// replaces a hand-seeded plain feedback row in place, keeping the row's
// members, instead of stacking a second row.
func TestSoh669GuardToggleReplacesInPlace(t *testing.T) {
	root, env, ctx := codexSetupFixture(t)
	seed := "{\"hooks\":{\"PostToolUse\":[{\"matcher\":\"keep\",\"hooks\":[{\"type\":\"command\",\"command\":\"soho hook feedback\",\"timeout\":73}]}]}}\n"
	writeLocalSetupFixtureFile(t, root, ".claude/settings.json", seed)
	if code, out, msg := runSetupWrite([]string{"--guard-hooks"}, ctx, env, root); code != 0 {
		t.Fatalf("guarded setup: %d %s %s", code, out, msg)
	}
	raw := mustReadFile(t, filepath.Join(root, ".claude", "settings.json"))
	if n := strings.Count(decodeHookText(t, []byte(raw)), setuptext.GuardedHookFeedback()+"\n"); n != 1 {
		t.Fatalf("guarded setup: guarded feedback rows = %d, want 1:\n%s", n, raw)
	}
	if n := feedbackRowCount(t, []byte(raw)); n != 1 {
		t.Fatalf("feedback rows = %d, want 1 (the plain row must be replaced, not stacked):\n%s", n, raw)
	}
	if !strings.Contains(raw, `"matcher": "keep"`) || !strings.Contains(raw, `"timeout": 73`) {
		t.Fatalf("the replaced row lost its members:\n%s", raw)
	}
}

// TestSoh669RerunReplacesNeverDuplicates proves a hand-duplicated feedback
// row collapses to one row, in either recognized form (SOH-669 decision 2).
func TestSoh669RerunReplacesNeverDuplicates(t *testing.T) {
	root, env, ctx := codexSetupFixture(t)
	seed := "{\"hooks\":{\"PostToolUse\":[" +
		"{\"hooks\":[{\"type\":\"command\",\"command\":\"soho hook feedback\"}]}," +
		"{\"hooks\":[{\"type\":\"command\",\"command\":\"" + setuptext.GuardedHookFeedback() + "\"}]}]}}\n"
	writeLocalSetupFixtureFile(t, root, ".claude/settings.json", seed)
	if code, out, msg := runSetupWrite(nil, ctx, env, root); code != 0 {
		t.Fatalf("setup: %d %s %s", code, out, msg)
	}
	raw := mustReadFile(t, filepath.Join(root, ".claude", "settings.json"))
	if n := feedbackRowCount(t, []byte(raw)); n != 1 {
		t.Fatalf("feedback rows = %d, want 1:\n%s", n, raw)
	}
}

// TestSoh669RecognizedFeedbackCommands proves recognizedSohoCommands and
// the row recognition cover the new command in both forms (SOH-669
// decision 2).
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

// TestSoh669SharedMigrationDropsFeedbackRow proves the shared-file removal
// path drops the feedback row and keeps the user's entries (SOH-669
// decision 2).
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

// TestSoh669DuplicateFeedbackAcrossFilesWarns proves the canonical
// local/shared split treats the feedback row like the other managed
// events: a row in both files is the duplicate-hooks warning, and neither
// file is rewritten.
func TestSoh669DuplicateFeedbackAcrossFilesWarns(t *testing.T) {
	root, env, ctx := tm5LocalFixture(t)
	seed := "{\"hooks\":{\"PostToolUse\":[{\"hooks\":[{\"type\":\"command\",\"command\":\"soho hook feedback\"}]}]}}\n"
	writeLocalSetupFixtureFile(t, root, ".claude/settings.local.json", seed)
	writeLocalSetupFixtureFile(t, root, ".claude/settings.json", seed)
	code, out, msg := runSetupWrite(nil, ctx, env, root)
	if code != 0 {
		t.Fatalf("setup: %d %s %s", code, out, msg)
	}
	if strings.Count(out+msg, "hooks run twice") != 1 {
		t.Fatalf("missing the duplicate warning: out=%s msg=%s", out, msg)
	}
	for _, rel := range []string{".claude/settings.local.json", ".claude/settings.json"} {
		if got := mustReadFile(t, filepath.Join(root, filepath.FromSlash(rel))); got != seed {
			t.Fatalf("%s changed: %q", rel, got)
		}
	}
}

// TestSoh669RefusesMalformedPostToolUse proves the merge refuses the
// malformed PostToolUse shapes the setuptext merge refuses in its own
// events, and the writer refuses the file with its own friction line.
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

// TestSoh669FeedbackMergeIsIdempotentAtTheMergeLayer pins the single-source
// merge itself (setuptext.SettingsHooksResult after SOH-669 stage b's
// correction): feeding the merge its own output returns it byte for byte,
// in both guard forms, and the guarded merge over an unguarded file
// upgrades in place.
func TestSoh669FeedbackMergeIsIdempotentAtTheMergeLayer(t *testing.T) {
	var content *string
	once := setuptext.SettingsHooksResult(content)
	if once == nil {
		t.Fatal("merge of an empty file refused")
	}
	twice := setuptext.SettingsHooksResult(once)
	if twice == nil || *twice != *once {
		t.Fatalf("merge is not idempotent:\n%s\n---\n%s", *once, *twice)
	}
	guarded := setuptext.SettingsHooksGuardedResult(once)
	if guarded == nil || strings.Count(decodeHookText(t, []byte(*guarded)), setuptext.GuardedHookFeedback()+"\n") != 1 {
		t.Fatalf("guarded merge did not carry one guarded feedback row:\n%s", *guarded)
	}
	if strings.Count(decodeHookText(t, []byte(*guarded)), "\n"+setuptext.SetupHookFeedback()+"\n") != 0 {
		t.Fatalf("guarded merge stacked a plain feedback row:\n%s", *guarded)
	}
	again := setuptext.SettingsHooksGuardedResult(guarded)
	if again == nil || *again != *guarded {
		t.Fatalf("guarded merge is not idempotent:\n%s\n---\n%s", *guarded, *again)
	}
	// The unguarded merge over the guarded file keeps the guarded form, as
	// the setuptext merge keeps the guarded reminder and doctor.
	kept := setuptext.SettingsHooksResult(guarded)
	if kept == nil || *kept != *guarded {
		t.Fatalf("unguarded merge downgraded the guarded row:\n%s\n---\n%s", *guarded, *kept)
	}
	// The refusal the setuptext merge names stays the writer's refusal.
	invalid := "invalid JSON"
	if setuptext.SettingsHooksResult(&invalid) != nil {
		t.Fatal("merge accepted invalid JSON")
	}
}

// TestSoh669DryRunWouldMergeNamesFeedbackHooks pins the canonical
// --dry-run would-merge line byte for byte (review F1; the local twin at
// write.go:776 is pinned by local_tm5_test.go), and the codex would-merge
// line beside it (decision 7 sweep). The dry run must write nothing.
func TestSoh669DryRunWouldMergeNamesFeedbackHooks(t *testing.T) {
	root, env, ctx := codexSetupFixture(t)
	code, out, msg := runSetupWrite([]string{"--dry-run"}, ctx, env, root)
	if code != 0 {
		t.Fatalf("dry-run: %d %s %s", code, out, msg)
	}
	settings := filepath.Join(root, ".claude", "settings.json")
	want := "\n# would merge into " + settings + ": UserPromptSubmit + SessionStart + PostToolUse hooks\n"
	if !strings.Contains(out, want) {
		t.Fatalf("canonical dry-run lost the pinned would-merge line %q:\n%s", want, out)
	}
	codexWant := "# would merge into " + root + "/.codex/hooks.json: UserPromptSubmit reminder + SessionStart doctor (codex)\n"
	if !strings.Contains(out, codexWant) {
		t.Fatalf("canonical dry-run lost the pinned codex would-merge line %q:\n%s", codexWant, out)
	}
	if _, err := os.Stat(settings); !os.IsNotExist(err) {
		t.Fatalf("dry-run wrote the settings file: %v", err)
	}
}

// TestSoh669GuardedDryRunHeaderNamesFeedbackHook pins the --dry-run
// --guard-hooks header: it names the guarded feedback command beside the
// other guarded commands (review F2), and the four existing entries stay.
func TestSoh669GuardedDryRunHeaderNamesFeedbackHook(t *testing.T) {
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
		setuptext.GuardedHookFeedback(),
		setuptext.GuardedHookCodexReminder(),
		setuptext.GuardedHookCodexDoctor(),
	} {
		if !strings.Contains(header, want) {
			t.Fatalf("guarded header lost %q: %q", want, header)
		}
	}
}

// jsonjsRowWithCommand renders one hook row carrying the given commands,
// the shape the settings merge reads.
func jsonjsRowWithCommand(commands ...string) any {
	list := make([]any, 0, len(commands))
	for _, command := range commands {
		list = append(list, jsonjs.O("type", "command", "command", command))
	}
	return jsonjs.O("hooks", list)
}

// TestSoh669PathWarningNamesFeedbackHook pins the PATH warning of a setup
// whose PATH has no soho binary (soh669b review F1): it names every generated
// hook command, the PostToolUse feedback one included.
func TestSoh669PathWarningNamesFeedbackHook(t *testing.T) {
	root, env, ctx := codexSetupFixture(t)
	env["PATH"] = t.TempDir()
	code, out, stderr := runSetupWrite(nil, ctx, env, root)
	if code != 0 {
		t.Fatalf("setup: %d %s %s", code, out, stderr)
	}
	const want = "SessionStart hook cannot resolve soho in PATH; add the native soho binary to PATH so the generated hooks ('soho hook reminder', 'soho hook doctor', 'soho hook feedback') can run"
	if !strings.Contains(stderr, want) {
		t.Fatalf("setup without soho on PATH lost the warning %q:\n%s", want, stderr)
	}
}
