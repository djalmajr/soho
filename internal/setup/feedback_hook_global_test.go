package setup

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/djalmajr/soho/internal/setuptext"
)

func writeGlobalFeedbackFixture(t *testing.T, file, body string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(file), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(file, []byte(body), 0o600); err != nil {
		t.Fatal(err)
	}
}

func globalFeedbackCount(t *testing.T, raw []byte) int {
	t.Helper()
	return strings.Count(decodeHookText(t, raw), "soho hook feedback")
}

func TestFeedbackHookGlobalSetupWritesOnlyProjectReminderAndDoctor(t *testing.T) {
	root, env, ctx := codexSetupFixture(t)
	home := t.TempDir()
	config := t.TempDir()
	env["HOME"], env["USERPROFILE"] = home, home
	env["CLAUDE_CONFIG_DIR"] = config
	userFile := filepath.Join(config, "settings.json")
	userBody := "{\"hooks\":{\"PostToolUse\":[{\"hooks\":[{\"type\":\"command\",\"command\":\"soho hook feedback\"}]}]}}\n"
	writeGlobalFeedbackFixture(t, userFile, userBody)
	code, out, msg := runSetupWrite(nil, ctx, env, root)
	if code != 0 {
		t.Fatalf("setup: code=%d out=%s msg=%s", code, out, msg)
	}
	projectFile := filepath.Join(root, ".claude", "settings.json")
	raw := mustReadFile(t, projectFile)
	if globalFeedbackCount(t, []byte(raw)) != 0 {
		t.Fatalf("fresh setup wrote a project feedback hook:\n%s", raw)
	}
	for _, command := range []string{setuptext.SetupHookReminder(), setuptext.SetupHookDoctor()} {
		if !strings.Contains(raw, command) {
			t.Fatalf("fresh setup lost %s:\n%s", command, raw)
		}
	}
	want := "hooks written: " + projectFile + " (UserPromptSubmit reminder, SessionStart doctor, Stop)\n"
	if !strings.Contains(out, want) {
		t.Fatalf("setup output lost %q:\n%s", want, out)
	}
	if got := mustReadFile(t, userFile); got != userBody {
		t.Fatalf("setup changed the fixture user settings:\n--- before ---\n%s\n--- after ---\n%s", userBody, got)
	}
}

func TestFeedbackHookGlobalSetupRemovesOnlyOwnProjectEntries(t *testing.T) {
	for _, mode := range []struct {
		name string
		args []string
		rel  string
	}{
		{"canonical", nil, ".claude/settings.json"},
		{"local", []string{"--local"}, ".claude/settings.local.json"},
		{"canonical-guarded", []string{"--guard-hooks"}, ".claude/settings.json"},
		{"local-guarded", []string{"--local", "--guard-hooks"}, ".claude/settings.local.json"},
	} {
		t.Run(mode.name, func(t *testing.T) {
			root, env, ctx := codexSetupFixture(t)
			seed := "{\"custom\":true,\"hooks\":{\"PostToolUse\":[" +
				"{\"matcher\":\"keep\",\"hooks\":[{\"type\":\"command\",\"command\":\"soho hook feedback\",\"timeout\":73},{\"type\":\"command\",\"command\":\"echo user hook\",\"timeout\":42}]}," +
				"{\"hooks\":[{\"type\":\"command\",\"command\":\"" + setuptext.GuardedHookFeedback() + "\"}]}," +
				"{\"hooks\":[{\"type\":\"command\",\"command\":\"echo standalone user hook\"}]}" +
				"]}}\n"
			writeLocalSetupFixtureFile(t, root, mode.rel, seed)
			if code, out, msg := runSetupWrite(mode.args, ctx, env, root); code != 0 {
				t.Fatalf("setup: code=%d out=%s msg=%s", code, out, msg)
			}
			file := filepath.Join(root, filepath.FromSlash(mode.rel))
			raw := mustReadFile(t, file)
			if globalFeedbackCount(t, []byte(raw)) != 0 {
				t.Fatalf("setup left a feedback entry:\n%s", raw)
			}
			for _, want := range []string{"echo user hook", "echo standalone user hook", `"matcher": "keep"`, `"timeout": 42`} {
				if !strings.Contains(raw, want) {
					t.Fatalf("setup lost foreign project data %q:\n%s", want, raw)
				}
			}
			if code, _, msg := runSetupWrite(mode.args, ctx, env, root); code != 0 {
				t.Fatalf("rerun: code=%d msg=%s", code, msg)
			}
			if again := mustReadFile(t, file); again != raw {
				t.Fatalf("rerun changed the project file:\n--- first ---\n%s\n--- second ---\n%s", raw, again)
			}
		})
	}
}

func TestFeedbackHookGlobalSetupDropsEmptyPostToolUse(t *testing.T) {
	root, env, ctx := codexSetupFixture(t)
	seed := "{\"hooks\":{\"PostToolUse\":[" +
		"{\"hooks\":[{\"type\":\"command\",\"command\":\"soho hook feedback\"}]}," +
		"{\"hooks\":[{\"type\":\"command\",\"command\":\"" + setuptext.GuardedHookFeedback() + "\"}]}" +
		"]}}\n"
	writeLocalSetupFixtureFile(t, root, ".claude/settings.json", seed)
	if code, out, msg := runSetupWrite(nil, ctx, env, root); code != 0 {
		t.Fatalf("setup: code=%d out=%s msg=%s", code, out, msg)
	}
	raw := mustReadFile(t, filepath.Join(root, ".claude", "settings.json"))
	if globalFeedbackCount(t, []byte(raw)) != 0 || strings.Contains(raw, `"PostToolUse"`) {
		t.Fatalf("setup did not drop the emptied PostToolUse event:\n%s", raw)
	}
}

func TestFeedbackHookGlobalSetupPlanIsQuietAboutFeedback(t *testing.T) {
	for _, args := range [][]string{{"--plan"}, {"--dry-run"}} {
		root, env, ctx := codexSetupFixture(t)
		code, out, msg := runSetupWrite(args, ctx, env, root)
		if code != 0 {
			t.Fatalf("args=%v code=%d out=%s msg=%s", args, code, out, msg)
		}
		if strings.Contains(out, "soho hook feedback") || strings.Contains(out, "PostToolUse") {
			t.Fatalf("args=%v plan names a feedback hook:\n%s", args, out)
		}
		if _, err := os.Stat(filepath.Join(root, ".claude", "settings.json")); !os.IsNotExist(err) {
			t.Fatalf("args=%v plan wrote settings: %v", args, err)
		}
	}
}

func TestFeedbackHookGlobalCanonicalSplitWritesMissingSharedHook(t *testing.T) {
	root, env, ctx := tm5LocalFixture(t)
	resolvedRoot, err := filepath.EvalSymlinks(root)
	if err != nil {
		t.Fatal(err)
	}
	root = resolvedRoot
	localBody := settingsFixtureWithEvent("UserPromptSubmit", setuptext.SetupHookReminder())
	writeLocalSetupFixtureFile(t, root, ".claude/settings.local.json", localBody)
	sharedBody := "{\"custom\":true,\"hooks\":{\"PostToolUse\":[{\"hooks\":[{\"type\":\"command\",\"command\":\"soho hook feedback\"}]}]}}\n"
	writeLocalSetupFixtureFile(t, root, ".claude/settings.json", sharedBody)
	sharedFile := filepath.Join(root, ".claude", "settings.json")
	code, out, msg := runSetupWrite(nil, ctx, env, root)
	if code != 0 {
		t.Fatalf("setup: code=%d out=%s msg=%s", code, out, msg)
	}
	raw := mustReadFile(t, sharedFile)
	if globalFeedbackCount(t, []byte(raw)) != 0 || !strings.Contains(raw, setuptext.SetupHookDoctor()) || strings.Contains(raw, setuptext.SetupHookReminder()) {
		t.Fatalf("partial local split did not write only the missing shared hook:\n%s", raw)
	}
	want := "hooks written: " + sharedFile + " (UserPromptSubmit reminder, SessionStart doctor, Stop)\n"
	if !strings.Contains(out, want) || strings.Contains(out, "removed soho feedback hook from "+sharedFile) {
		t.Fatalf("partial local split reported the wrong write:\n%s", out)
	}
}

func TestFeedbackHookGlobalCanonicalSplitRemovesSharedFeedback(t *testing.T) {
	root, env, ctx := tm5LocalFixture(t)
	resolvedRoot, err := filepath.EvalSymlinks(root)
	if err != nil {
		t.Fatal(err)
	}
	root = resolvedRoot
	localBody := *setuptext.SettingsHooksResult(nil)
	writeLocalSetupFixtureFile(t, root, ".claude/settings.local.json", localBody)
	sharedBody := "{\"custom\":true,\"hooks\":{\"PostToolUse\":[{\"hooks\":[{\"type\":\"command\",\"command\":\"soho hook feedback\"}]}]}}\n"
	writeLocalSetupFixtureFile(t, root, ".claude/settings.json", sharedBody)
	sharedFile := filepath.Join(root, ".claude", "settings.json")
	code, out, msg := runSetupWrite([]string{"--plan"}, ctx, env, root)
	if code != 0 {
		t.Fatalf("plan: code=%d out=%s msg=%s", code, out, msg)
	}
	if got := mustReadFile(t, sharedFile); got != sharedBody {
		t.Fatalf("plan changed the shared file:\n--- before ---\n%s\n--- after ---\n%s", sharedBody, got)
	}
	code, dryOut, msg := runSetupWrite([]string{"--dry-run"}, ctx, env, root)
	if code != 0 {
		t.Fatalf("dry-run: code=%d out=%s msg=%s", code, dryOut, msg)
	}
	if strings.Contains(dryOut, "# would merge into "+sharedFile) {
		t.Fatalf("dry-run names managed hooks although only feedback is removed:\n%s", dryOut)
	}
	wantDryRemoval := "# would remove soho feedback hook from " + sharedFile
	if !strings.Contains(dryOut, wantDryRemoval) {
		t.Fatalf("dry-run does not name the feedback removal:\n%s", dryOut)
	}
	if got := mustReadFile(t, sharedFile); got != sharedBody {
		t.Fatalf("dry-run changed the shared file:\n--- before ---\n%s\n--- after ---\n%s", sharedBody, got)
	}
	code, out, msg = runSetupWrite(nil, ctx, env, root)
	if code != 0 {
		t.Fatalf("setup: code=%d out=%s msg=%s", code, out, msg)
	}
	raw := mustReadFile(t, sharedFile)
	if globalFeedbackCount(t, []byte(raw)) != 0 || !strings.Contains(raw, `"custom": true`) {
		t.Fatalf("canonical split did not remove only feedback:\n%s", raw)
	}
	wantRemoval := "removed soho feedback hook from " + sharedFile + "\n"
	if !strings.Contains(out, wantRemoval) || strings.Contains(out, "hooks written: "+sharedFile) {
		t.Fatalf("canonical split did not report only the feedback removal:\n%s", out)
	}
	var document map[string]json.RawMessage
	if err := json.Unmarshal([]byte(raw), &document); err != nil {
		t.Fatal(err)
	}
	if _, ok := document["hooks"]; ok {
		t.Fatalf("canonical split left an empty hooks key:\n%s", raw)
	}
	if got := mustReadFile(t, filepath.Join(root, ".claude", "settings.local.json")); got != localBody {
		t.Fatalf("canonical split changed the local file:\n--- before ---\n%s\n--- after ---\n%s", localBody, got)
	}
}

func TestFeedbackHookGlobalLocalRemovalOnlyMessage(t *testing.T) {
	root, env, ctx := tm5LocalFixture(t)
	resolvedRoot, err := filepath.EvalSymlinks(root)
	if err != nil {
		t.Fatal(err)
	}
	root = resolvedRoot
	localBody := "{\"hooks\":{\"UserPromptSubmit\":[{\"hooks\":[{\"type\":\"command\",\"command\":\"" + setuptext.SetupHookReminder() + "\"}]}],\"SessionStart\":[{\"hooks\":[{\"type\":\"command\",\"command\":\"" + setuptext.SetupHookDoctor() + "\"}]}],\"Stop\":[{\"hooks\":[{\"type\":\"command\",\"command\":\"soho hook stop\"}]}],\"PostToolUse\":[{\"hooks\":[{\"type\":\"command\",\"command\":\"soho hook feedback\"}]}]}}\n"
	writeLocalSetupFixtureFile(t, root, ".claude/settings.local.json", localBody)
	localFile := filepath.Join(root, ".claude", "settings.local.json")

	code, dryOut, msg := runSetupWrite([]string{"--local", "--dry-run"}, ctx, env, root)
	if code != 0 {
		t.Fatalf("local dry-run: code=%d out=%s msg=%s", code, dryOut, msg)
	}
	wantDryRemoval := "# would remove soho feedback hook from " + localFile
	if !strings.Contains(dryOut, wantDryRemoval) || strings.Contains(dryOut, "# would merge into "+localFile) {
		t.Fatalf("local dry-run does not describe only the feedback removal:\n%s", dryOut)
	}
	if got := mustReadFile(t, localFile); got != localBody {
		t.Fatalf("local dry-run changed the settings file:\n--- before ---\n%s\n--- after ---\n%s", localBody, got)
	}

	code, out, msg := runSetupWrite([]string{"--local"}, ctx, env, root)
	if code != 0 {
		t.Fatalf("local setup: code=%d out=%s msg=%s", code, out, msg)
	}
	wantRemoval := "removed soho feedback hook from " + localFile + "\n"
	if !strings.Contains(out, wantRemoval) || strings.Contains(out, "hooks written: "+localFile) {
		t.Fatalf("local setup does not report only the feedback removal:\n%s", out)
	}
	raw := mustReadFile(t, localFile)
	if globalFeedbackCount(t, []byte(raw)) != 0 || !strings.Contains(raw, setuptext.SetupHookReminder()) || !strings.Contains(raw, setuptext.SetupHookDoctor()) {
		t.Fatalf("local setup did not preserve the managed hooks while removing feedback:\n%s", raw)
	}
}

func TestFeedbackHookGlobalCanonicalGuardedDryRunWritesMissingSharedHook(t *testing.T) {
	root, env, ctx := tm5LocalFixture(t)
	resolvedRoot, err := filepath.EvalSymlinks(root)
	if err != nil {
		t.Fatal(err)
	}
	root = resolvedRoot
	localBody := settingsFixtureWithEvent("UserPromptSubmit", setuptext.SetupHookReminder())
	writeLocalSetupFixtureFile(t, root, ".claude/settings.local.json", localBody)
	sharedBody := "{\"custom\":true,\"hooks\":{\"SessionStart\":[{\"hooks\":[{\"type\":\"command\",\"command\":\"" + setuptext.SetupHookDoctor() + "\"}]}],\"PostToolUse\":[{\"hooks\":[{\"type\":\"command\",\"command\":\"soho hook feedback\"}]}]}}\n"
	writeLocalSetupFixtureFile(t, root, ".claude/settings.json", sharedBody)
	sharedFile := filepath.Join(root, ".claude", "settings.json")

	code, dryOut, msg := runSetupWrite([]string{"--guard-hooks", "--dry-run"}, ctx, env, root)
	if code != 0 {
		t.Fatalf("guarded dry-run: code=%d out=%s msg=%s", code, dryOut, msg)
	}
	if !strings.Contains(dryOut, "# would merge into "+sharedFile) || strings.Contains(dryOut, "# would remove soho feedback hook from "+sharedFile) {
		t.Fatalf("guarded dry-run does not show the guarded shared write:\n%s", dryOut)
	}
	if got := mustReadFile(t, sharedFile); got != sharedBody {
		t.Fatalf("guarded dry-run changed the shared file:\n--- before ---\n%s\n--- after ---\n%s", sharedBody, got)
	}

	code, out, msg := runSetupWrite([]string{"--guard-hooks"}, ctx, env, root)
	if code != 0 {
		t.Fatalf("guarded setup: code=%d out=%s msg=%s", code, out, msg)
	}
	raw := mustReadFile(t, sharedFile)
	if globalFeedbackCount(t, []byte(raw)) != 0 || !strings.Contains(raw, setuptext.GuardedHookDoctor()) || strings.Contains(raw, "\"command\": \""+setuptext.SetupHookDoctor()+"\"") {
		t.Fatalf("guarded setup did not write only the guarded doctor hook:\n%s", raw)
	}
	if !strings.Contains(out, "hooks written: "+sharedFile) {
		t.Fatalf("guarded setup did not report the guarded hooks write:\n%s", out)
	}
}

func TestFeedbackHookGlobalDryRunDoesNotClaimUnchangedWrite(t *testing.T) {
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
			if code, out, msg := runSetupWrite(mode.args, ctx, env, root); code != 0 {
				t.Fatalf("initial setup: code=%d out=%s msg=%s", code, out, msg)
			}
			file := filepath.Join(root, filepath.FromSlash(mode.rel))
			args := append(append([]string{}, mode.args...), "--dry-run")
			code, out, msg := runSetupWrite(args, ctx, env, root)
			if code != 0 {
				t.Fatalf("dry-run: code=%d out=%s msg=%s", code, out, msg)
			}
			if strings.Contains(out, "# would merge into "+file) {
				t.Fatalf("dry-run claims an unchanged file would be written:\n%s", out)
			}
		})
	}
}

func TestFeedbackHookGlobalCanonicalTrackedRemovalMessage(t *testing.T) {
	root, env, ctx := tm5LocalFixture(t)
	resolvedRoot, err := filepath.EvalSymlinks(root)
	if err != nil {
		t.Fatal(err)
	}
	root = resolvedRoot
	localBody := *setuptext.SettingsHooksResult(nil)
	writeLocalSetupFixtureFile(t, root, ".claude/settings.local.json", localBody)
	sharedBody := "{\"custom\":true,\"hooks\":{\"PostToolUse\":[{\"hooks\":[{\"type\":\"command\",\"command\":\"soho hook feedback\"}]}]}}\n"
	stageFixtureFile(t, root, ".claude/settings.json", sharedBody, env)
	sharedFile := filepath.Join(root, ".claude", "settings.json")

	code, dryOut, msg := runSetupWrite([]string{"--dry-run"}, ctx, env, root)
	if code != 0 || !strings.Contains(dryOut, "# would remove soho feedback hook from "+sharedFile) {
		t.Fatalf("tracked canonical dry-run: code=%d out=%s msg=%s", code, dryOut, msg)
	}
	code, out, msg := runSetupWrite(nil, ctx, env, root)
	if code != 0 {
		t.Fatalf("tracked canonical setup: code=%d out=%s msg=%s", code, out, msg)
	}
	if !strings.Contains(out, "removed soho feedback hook from "+sharedFile) {
		t.Fatalf("tracked canonical setup did not report the removal:\n%s", out)
	}
	raw := mustReadFile(t, sharedFile)
	if globalFeedbackCount(t, []byte(raw)) != 0 || !strings.Contains(raw, `"custom": true`) {
		t.Fatalf("tracked canonical setup did not remove only feedback:\n%s", raw)
	}
}

func TestFeedbackHookGlobalLocalTrackedRemovalIsSkipped(t *testing.T) {
	root, env, ctx := tm5LocalFixture(t)
	resolvedRoot, err := filepath.EvalSymlinks(root)
	if err != nil {
		t.Fatal(err)
	}
	root = resolvedRoot
	localBody := "{\"hooks\":{\"UserPromptSubmit\":[{\"hooks\":[{\"type\":\"command\",\"command\":\"" + setuptext.SetupHookReminder() + "\"}]}],\"SessionStart\":[{\"hooks\":[{\"type\":\"command\",\"command\":\"" + setuptext.SetupHookDoctor() + "\"}]}],\"PostToolUse\":[{\"hooks\":[{\"type\":\"command\",\"command\":\"soho hook feedback\"}]}]}}\n"
	stageFixtureFile(t, root, ".claude/settings.local.json", localBody, env)
	localFile := filepath.Join(root, ".claude", "settings.local.json")

	code, dryOut, msg := runSetupWrite([]string{"--local", "--dry-run"}, ctx, env, root)
	if code != 0 || !strings.Contains(dryOut, "is tracked; --local leaves it as is") || strings.Contains(dryOut, "# would remove soho feedback hook from "+localFile) || strings.Contains(dryOut, "# would merge into "+localFile) {
		t.Fatalf("tracked local dry-run: code=%d out=%s msg=%s", code, dryOut, msg)
	}
	if got := mustReadFile(t, localFile); got != localBody {
		t.Fatalf("tracked local dry-run changed the file:\n%s", got)
	}
	code, out, msg := runSetupWrite([]string{"--local"}, ctx, env, root)
	if code != 0 || strings.Contains(out, "removed soho feedback hook from "+localFile) || strings.Contains(out, "hooks written: "+localFile) {
		t.Fatalf("tracked local setup: code=%d out=%s msg=%s", code, out, msg)
	}
	if got := mustReadFile(t, localFile); got != localBody {
		t.Fatalf("tracked local setup changed the file:\n%s", got)
	}
}

func TestFeedbackHookGlobalSetupPreservesForeignHooks(t *testing.T) {
	root, env, ctx := tm5LocalFixture(t)
	resolvedRoot, err := filepath.EvalSymlinks(root)
	if err != nil {
		t.Fatal(err)
	}
	root = resolvedRoot
	localBody := *setuptext.SettingsHooksResult(nil)
	writeLocalSetupFixtureFile(t, root, ".claude/settings.local.json", localBody)
	sharedBody := "{\"custom\":true,\"hooks\":{\"PostToolUse\":[{\"hooks\":[{\"type\":\"command\",\"command\":\"soho hook feedback\"}]}],\"UserPromptSubmit\":[{\"hooks\":[{\"type\":\"command\",\"command\":\"echo foreign\"}]}]}}\n"
	writeLocalSetupFixtureFile(t, root, ".claude/settings.json", sharedBody)
	sharedFile := filepath.Join(root, ".claude", "settings.json")

	code, out, msg := runSetupWrite(nil, ctx, env, root)
	if code != 0 {
		t.Fatalf("setup: code=%d out=%s msg=%s", code, out, msg)
	}
	raw := mustReadFile(t, sharedFile)
	if globalFeedbackCount(t, []byte(raw)) != 0 || !strings.Contains(raw, "echo foreign") || !strings.Contains(raw, `"custom": true`) {
		t.Fatalf("setup did not preserve foreign settings while removing feedback:\n%s", raw)
	}
	var document map[string]json.RawMessage
	if err := json.Unmarshal([]byte(raw), &document); err != nil {
		t.Fatal(err)
	}
	hooksRaw, ok := document["hooks"]
	if !ok {
		t.Fatalf("setup dropped the non-empty hooks object:\n%s", raw)
	}
	var hooks map[string]json.RawMessage
	if err := json.Unmarshal(hooksRaw, &hooks); err != nil {
		t.Fatal(err)
	}
	if _, ok := hooks["PostToolUse"]; ok {
		t.Fatalf("setup left the emptied PostToolUse event:\n%s", raw)
	}
	if _, ok := hooks["UserPromptSubmit"]; !ok {
		t.Fatalf("setup dropped the foreign UserPromptSubmit event:\n%s", raw)
	}
}
