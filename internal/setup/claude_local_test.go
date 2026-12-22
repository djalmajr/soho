package setup

import (
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/djalmajr/soho/internal/jsonjs"
	"github.com/djalmajr/soho/internal/setuptext"
)

func TestSetupCanonicalClaudeHookLocations(t *testing.T) {
	const localNote = "Stop stays in .claude/settings.local.json; setup --local manages Stop and the other local hooks"
	const duplicateWarning = "hooks run twice"
	for _, scenario := range []string{"local only", "shared only", "both", "local with foreign shared"} {
		t.Run(scenario, func(t *testing.T) {
			root, env, ctx := tm5LocalFixture(t)
			local := filepath.Join(root, ".claude", "settings.local.json")
			shared := filepath.Join(root, ".claude", "settings.json")
			if scenario != "shared only" {
				code, out, msg := runSetupWrite([]string{"--local"}, ctx, env, root)
				if code != 0 {
					t.Fatalf("local setup: code=%d out=%s msg=%s", code, out, msg)
				}
				if err := os.Remove(filepath.Join(root, "CLAUDE.local.md")); err != nil {
					t.Fatal(err)
				}
			}
			if scenario == "both" {
				localBytes, err := os.ReadFile(local)
				if err != nil {
					t.Fatal(err)
				}
				// Distinct formatting exposes even a byte-preserving logical merge.
				writeLocalSetupFixtureFile(t, root, ".claude/settings.json", " \n"+string(localBytes))
			} else if scenario == "shared only" {
				code, out, msg := runSetupWrite(nil, ctx, env, root)
				if code != 0 {
					t.Fatalf("shared setup: code=%d out=%s msg=%s", code, out, msg)
				}
				b, err := os.ReadFile(shared)
				if err != nil {
					t.Fatal(err)
				}
				old := strings.Replace(string(b), setuptext.SetupHookReminder(), setuptext.LegacyHookReminder(), 1)
				if old == string(b) {
					t.Fatal("fixture did not contain current reminder")
				}
				writeLocalSetupFixtureFile(t, root, ".claude/settings.json", old)
			} else if scenario == "local with foreign shared" {
				writeLocalSetupFixtureFile(t, root, ".claude/settings.json", "{\"custom\": true}\n")
			}
			beforeLocal, localErr := os.ReadFile(local)
			beforeShared, sharedErr := os.ReadFile(shared)
			for _, args := range [][]string{{"--plan"}, {"--dry-run"}, nil} {
				code, out, msg := runSetupWrite(args, ctx, env, root)
				if code != 0 {
					t.Fatalf("args=%v code=%d out=%s msg=%s", args, code, out, msg)
				}
				isPreview := len(args) > 0
				if scenario == "both" {
					if strings.Count(out+msg, duplicateWarning) != 1 || !strings.Contains(out+msg, ".claude/settings.json") {
						t.Fatalf("args=%v missing warning: out=%s msg=%s", args, out, msg)
					}
				} else if scenario != "shared only" {
					if strings.Count(out+msg, localNote) != 1 {
						t.Fatalf("args=%v missing note: out=%s msg=%s", args, out, msg)
					}
				} else if strings.Contains(out+msg, localNote) || strings.Contains(out+msg, duplicateWarning) {
					t.Fatalf("unexpected note: %s %s", out, msg)
				}
				if isPreview && scenario != "shared only" && scenario != "both" && strings.Contains(out, "settings.json\n--- a/") {
					t.Fatalf("unexpected shared diff: %s", out)
				}
				if isPreview && scenario == "both" && !strings.Contains(out, "settings.json\n--- a/") && !strings.Contains(out, "settings.json: UserPromptSubmit + SessionStart hooks") {
					t.Fatalf("shared Stop cleanup was not previewed: %s", out)
				}
				if scenario == "shared only" && len(args) > 0 && args[0] == "--plan" && (!strings.Contains(out, "settings.json\n--- a/") || !strings.Contains(out, setuptext.SetupHookReminder()) || !strings.Contains(out, setuptext.LegacyHookReminder())) {
					t.Fatalf("plan did not show the shared refresh: %s", out)
				}
				afterLocal, err := os.ReadFile(local)
				if localErr == nil && (err != nil || string(afterLocal) != string(beforeLocal)) {
					t.Fatalf("local changed: %q %v", afterLocal, err)
				}
				afterShared, err := os.ReadFile(shared)
				if scenario == "shared only" && !isPreview {
					if err != nil || !strings.Contains(string(afterShared), setuptext.SetupHookReminder()) || strings.Contains(string(afterShared), setuptext.LegacyHookReminder()) {
						t.Fatalf("shared not refreshed: %q %v", afterShared, err)
					}
				} else if scenario == "both" && !isPreview {
					if err != nil || strings.Contains(string(afterShared), "soho hook stop") {
						t.Fatalf("shared Stop was not removed: %q %v", afterShared, err)
					}
				} else if (scenario != "both" || isPreview) && sharedErr == nil && (err != nil || string(afterShared) != string(beforeShared)) {
					t.Fatalf("args=%v shared changed: %q %v", args, afterShared, err)
				} else if os.IsNotExist(sharedErr) && !os.IsNotExist(err) {
					t.Fatalf("args=%v unexpected shared file: %q %v", args, afterShared, err)
				}
			}
			if b, err := os.ReadFile(filepath.Join(root, "AGENTS.md")); err != nil || !strings.Contains(string(b), setuptext.SetupStart) {
				t.Fatalf("instruction block: %q %v", b, err)
			}
			for _, rel := range []string{".codex/hooks.json", ".pi/extensions/soho-inbound.ts"} {
				if _, err := os.Stat(filepath.Join(root, rel)); err != nil {
					t.Fatalf("other hooks %s: %v", rel, err)
				}
			}
		})
	}
}

func TestSetupCanonicalClaudePartialAndForeignHooks(t *testing.T) {
	for _, event := range []string{"UserPromptSubmit", "SessionStart"} {
		t.Run(event, func(t *testing.T) {
			root, env, ctx := tm5LocalFixture(t)
			command, other, otherCommand := setuptext.SetupHookReminder(), "SessionStart", setuptext.SetupHookDoctor()
			if event == "SessionStart" {
				command, other, otherCommand = setuptext.SetupHookDoctor(), "UserPromptSubmit", setuptext.SetupHookReminder()
			}
			seed := jsonjs.StringifyIndent(jsonjs.O("hooks", jsonjs.O(event, []any{jsonjs.O("hooks", []any{jsonjs.O("command", command)})})), 2) + "\n"
			writeLocalSetupFixtureFile(t, root, ".claude/settings.local.json", seed)
			for _, args := range [][]string{{"--plan"}, nil} {
				code, out, msg := runSetupWrite(args, ctx, env, root)
				if code != 0 || !strings.Contains(out, "setup --local manages Stop") {
					t.Fatalf("args=%v code=%d out=%s msg=%s", args, code, out, msg)
				}
				if len(args) != 0 {
					if !strings.Contains(out, "+    \""+other+"\"") || strings.Contains(out, "+    \""+event+"\"") {
						t.Fatalf("plan did not show only missing event: %s", out)
					}
					local, err := os.ReadFile(filepath.Join(root, ".claude/settings.local.json"))
					if err != nil || string(local) != seed {
						t.Fatalf("plan changed local=%s err=%v", local, err)
					}
				} else {
					shared, err := os.ReadFile(filepath.Join(root, ".claude/settings.json"))
					if err != nil || !strings.Contains(string(shared), otherCommand) || strings.Contains(string(shared), command) {
						t.Fatalf("shared=%s err=%v", shared, err)
					}
				}
			}
			local, err := os.ReadFile(filepath.Join(root, ".claude/settings.local.json"))
			if err != nil || !strings.Contains(string(local), command) || stopHookFixtureCount(local, "soho hook stop") != 1 {
				t.Fatalf("local=%s err=%v", local, err)
			}
		})
	}
	t.Run("single duplicate event", func(t *testing.T) {
		root, env, ctx := tm5LocalFixture(t)
		seed := jsonjs.StringifyIndent(jsonjs.O("hooks", jsonjs.O("SessionStart", []any{jsonjs.O("hooks", []any{jsonjs.O("command", setuptext.SetupHookDoctor())})})), 2) + "\n"
		writeLocalSetupFixtureFile(t, root, ".claude/settings.local.json", seed)
		writeLocalSetupFixtureFile(t, root, ".claude/settings.json", " \n"+seed)
		for _, args := range [][]string{{"--plan"}, nil} {
			code, out, msg := runSetupWrite(args, ctx, env, root)
			if code != 0 || strings.Count(out+msg, "hooks run twice") != 1 {
				t.Fatalf("args=%v code=%d out=%s msg=%s", args, code, out, msg)
			}
			shared, err := os.ReadFile(filepath.Join(root, ".claude/settings.json"))
			if err != nil || string(shared) != " \n"+seed {
				t.Fatalf("shared=%s err=%v", shared, err)
			}
		}
	})
	t.Run("no-hooks does not report or touch hooks", func(t *testing.T) {
		root, env, ctx := tm5LocalFixture(t)
		seed := jsonjs.StringifyIndent(jsonjs.O("hooks", jsonjs.O("SessionStart", []any{jsonjs.O("hooks", []any{jsonjs.O("command", setuptext.SetupHookDoctor())})})), 2)
		writeLocalSetupFixtureFile(t, root, ".claude/settings.local.json", seed)
		writeLocalSetupFixtureFile(t, root, ".claude/settings.json", seed)
		for _, args := range [][]string{{"--plan", "--no-hooks"}, {"--no-hooks"}} {
			code, out, msg := runSetupWrite(args, ctx, env, root)
			if code != 0 || strings.Contains(out+msg, "hooks run twice") || strings.Contains(out+msg, "setup --local manages Stop") {
				t.Fatalf("args=%v code=%d out=%s msg=%s", args, code, out, msg)
			}
			for _, rel := range []string{".claude/settings.local.json", ".claude/settings.json"} {
				b, err := os.ReadFile(filepath.Join(root, rel))
				if err != nil || string(b) != seed {
					t.Fatalf("%s=%q err=%v", rel, b, err)
				}
			}
		}
	})
	t.Run("lookalike is foreign", func(t *testing.T) {
		root, env, ctx := tm5LocalFixture(t)
		seed := jsonjs.StringifyIndent(jsonjs.O("hooks", jsonjs.O("UserPromptSubmit", []any{jsonjs.O("hooks", []any{jsonjs.O("command", setuptext.SetupHookReminder()+" --other")})})), 2) + "\n"
		writeLocalSetupFixtureFile(t, root, ".claude/settings.local.json", seed)
		for _, args := range [][]string{{"--plan"}, nil} {
			code, out, msg := runSetupWrite(args, ctx, env, root)
			if code != 0 || strings.Contains(out+msg, "setup --local manages Stop") {
				t.Fatalf("args=%v code=%d out=%s msg=%s", args, code, out, msg)
			}
		}
		shared, err := os.ReadFile(filepath.Join(root, ".claude/settings.json"))
		if err != nil || !strings.Contains(string(shared), setuptext.SetupHookReminder()) || !strings.Contains(string(shared), setuptext.SetupHookDoctor()) {
			t.Fatalf("shared=%s err=%v", shared, err)
		}
	})
}

func TestSetupClaudeLocal(t *testing.T) {
	// Mutation captured: selecting shared settings for local setup exposes them to Git.
	root, env, ctx := tm5LocalFixture(t)
	env["TMPDIR"] = t.TempDir()
	code, out, msg := runSetupWrite([]string{"--local"}, ctx, env, root)
	if code != 0 {
		t.Fatalf("code=%d out=%s msg=%s", code, out, msg)
	}
	b, err := os.ReadFile(filepath.Join(root, ".claude/settings.local.json"))
	if err != nil || !strings.Contains(string(b), "soho hook doctor") {
		t.Fatalf("local=%s err=%v", b, err)
	}
	if _, err := os.Stat(filepath.Join(root, ".claude/settings.json")); !os.IsNotExist(err) {
		t.Fatalf("shared settings created: %v", err)
	}
	cmd := exec.Command("git", "-C", root, "status", "--porcelain", "--untracked-files=all", "--", ".claude")
	cmd.Env = env.List()
	status, err := cmd.CombinedOutput()
	if err != nil || len(status) != 0 {
		t.Fatalf("status=%q err=%v", status, err)
	}
	t.Logf("setup_code=%d git_status=%q local hooks present; shared absent", code, status)
}

func TestSetupClaudeLocalMigration(t *testing.T) {
	for _, tracked := range []bool{false, true} {
		t.Run(map[bool]string{false: "untracked", true: "tracked"}[tracked], func(t *testing.T) {
			root, env, ctx := tm5LocalFixture(t)
			seed := `{"hooks":{"UserPromptSubmit":[{"hooks":[{"type":"command","command":"echo foreign"}]}]},"custom":true}`
			merged := setuptext.SettingsHooksResult(&seed)
			writeLocalSetupFixtureFile(t, root, ".claude/settings.json", *merged)
			if tracked {
				cmd := exec.Command("git", "-C", root, "add", ".claude/settings.json")
				cmd.Env = env.List()
				if b, e := cmd.CombinedOutput(); e != nil {
					t.Fatalf("add: %s %v", b, e)
				}
			}
			var firstLocal, firstShared string
			for i := 0; i < 2; i++ {
				code, out, msg := runSetupWrite([]string{"--local"}, ctx, env, root)
				if code != 0 {
					t.Fatalf("code=%d out=%s msg=%s", code, out, msg)
				}
				shared, e := os.ReadFile(filepath.Join(root, ".claude/settings.json"))
				if e != nil {
					t.Fatal(e)
				}
				local, e := os.ReadFile(filepath.Join(root, ".claude/settings.local.json"))
				if e != nil {
					t.Fatal(e)
				}
				if tracked {
					if string(shared) != *merged || !strings.Contains(msg, "once .claude/settings.local.json holds the soho hooks (setup --local writes them there), remove them from .claude/settings.json") {
						t.Fatalf("shared=%s warning=%q", shared, msg)
					}
				} else if strings.Contains(string(shared), "soho hook") || !strings.Contains(string(shared), "echo foreign") || !strings.Contains(string(shared), `"custom": true`) {
					t.Fatalf("shared=%s", shared)
				}
				if !strings.Contains(string(local), "soho hook reminder") || !strings.Contains(string(local), "soho hook doctor") {
					t.Fatalf("local=%s", local)
				}
				if i == 1 && (string(local) != firstLocal || string(shared) != firstShared) {
					t.Fatal("second run changed hooks")
				}
				firstLocal, firstShared = string(local), string(shared)
			}
		})
	}
}

func TestTrackedLocalDestinationPreservesSharedHooks(t *testing.T) {
	for _, mode := range []string{"--plan", "--dry-run", ""} {
		t.Run(mode, func(t *testing.T) {
			root, env, ctx := tm5LocalFixture(t)
			shared := *setuptext.SettingsHooksResult(nil)
			writeLocalSetupFixtureFile(t, root, ".claude/settings.json", shared)
			writeLocalSetupFixtureFile(t, root, claudeLocalHookRel, "{}")
			cmd := exec.Command("git", "-C", root, "add", claudeLocalHookRel)
			cmd.Env = env.List()
			if b, err := cmd.CombinedOutput(); err != nil {
				t.Fatalf("git add: %s %v", b, err)
			}
			args := []string{"--local"}
			if mode != "" {
				args = append(args, mode)
			}
			code, out, msg := runSetupWrite(args, ctx, env, root)
			got := mustReadFile(t, filepath.Join(root, ".claude/settings.json"))
			local := mustReadFile(t, filepath.Join(root, claudeLocalHookRel))
			if code != 0 || got != shared || local != "{}" || !strings.Contains(got, setuptext.SetupHookReminder()) || !strings.Contains(got, setuptext.SetupHookDoctor()) || !strings.Contains(out, "shared .claude/settings.json keeps its soho hooks because the local destination was left untouched: it is tracked") || strings.Contains(out, "would remove "+filepath.Join(root, ".claude/settings.json")) {
				t.Fatalf("mode=%s code=%d out=%s msg=%s shared=%q local=%q", mode, code, out, msg, got, local)
			}
		})
	}
}

func TestSetupClaudeLocalPreviewAndValidation(t *testing.T) {
	for _, mode := range []string{"--plan", "--dry-run"} {
		t.Run(mode, func(t *testing.T) {
			root, env, ctx := tm5LocalFixture(t)
			writeLocalSetupFixtureFile(t, root, ".claude/settings.json", "invalid shared JSON")
			code, out, msg := runSetupWrite([]string{"--local", mode}, ctx, env, root)
			if code != 0 || !strings.Contains(out, ".claude/settings.local.json") {
				t.Fatalf("code=%d out=%s msg=%s", code, out, msg)
			}
			writeLocalSetupFixtureFile(t, root, ".claude/settings.local.json", "invalid local JSON")
			code, _, msg = runSetupWrite([]string{"--local", mode}, ctx, env, root)
			if code != 4 || !strings.Contains(msg, "settings.local.json") {
				t.Fatalf("code=%d msg=%s", code, msg)
			}
		})
	}
}

func TestSetupClaudeLocalMigrationEmptyAndLegacy(t *testing.T) {
	for _, command := range []string{setuptext.SetupHookDoctor(), setuptext.PreviousHookDoctor(), setuptext.LegacyHookDoctor()} {
		t.Run(command, func(t *testing.T) {
			root, env, ctx := tm5LocalFixture(t)
			seed := jsonjs.StringifyIndent(jsonjs.O("hooks", jsonjs.O("SessionStart", []any{jsonjs.O("hooks", []any{jsonjs.O("command", command)})})), 2)
			writeLocalSetupFixtureFile(t, root, ".claude/settings.json", seed)
			code, out, msg := runSetupWrite([]string{"--local"}, ctx, env, root)
			// SOH-290: a shared file that held only soho hooks is removed,
			// not left as an empty {}.
			b, err := os.ReadFile(filepath.Join(root, ".claude/settings.json"))
			if code != 0 || !os.IsNotExist(err) {
				t.Fatalf("code=%d out=%s msg=%s shared=%s err=%v", code, out, msg, b, err)
			}
		})
	}
}

func TestSetupClaudeLocalTrackedDestination(t *testing.T) {
	root, env, ctx := tm5LocalFixture(t)
	writeLocalSetupFixtureFile(t, root, ".claude/settings.local.json", "{\"custom\":true}\n")
	cmd := exec.Command("git", "-C", root, "add", ".claude/settings.local.json")
	cmd.Env = env.List()
	if b, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("add: %s %v", b, err)
	}
	code, out, msg := runSetupWrite([]string{"--local"}, ctx, env, root)
	b, err := os.ReadFile(excludePath(root, env))
	if code != 0 || err != nil || strings.Contains(string(b), "/.claude/settings.local.json") {
		t.Fatalf("code=%d out=%s msg=%s exclude=%s err=%v", code, out, msg, b, err)
	}
	if _, tracked := gitOutput(env, root, "ls-files", "--error-unmatch", "--", ".claude/settings.local.json"); !tracked {
		t.Fatal("local file untracked")
	}
}

// SOH-290: --plan and --dry-run announce the removal of a shared file that
// holds only soho hooks, and leave it in place.
func TestSetupClaudeLocalPreviewAnnouncesTheRemoval(t *testing.T) {
	for _, mode := range []string{"--plan", "--dry-run"} {
		t.Run(mode, func(t *testing.T) {
			root, env, ctx := tm5LocalFixture(t)
			seed := jsonjs.StringifyIndent(jsonjs.O("hooks", jsonjs.O("SessionStart", []any{jsonjs.O("hooks", []any{jsonjs.O("command", setuptext.SetupHookDoctor())})})), 2)
			writeLocalSetupFixtureFile(t, root, ".claude/settings.json", seed)
			code, out, msg := runSetupWrite([]string{"--local", mode}, ctx, env, root)
			if code != 0 || !strings.Contains(out, string(filepath.Separator)+filepath.Join(".claude", "settings.json")+" (it holds only soho-managed hooks)") || !strings.Contains(out, "# would remove ") {
				t.Fatalf("code=%d out=%s msg=%s", code, out, msg)
			}
			if b, err := os.ReadFile(filepath.Join(root, ".claude/settings.json")); err != nil || string(b) != seed {
				t.Fatalf("preview changed the shared file: %s %v", b, err)
			}
		})
	}
}

type stopHookFixtureDocument struct {
	Hooks map[string][]struct {
		Hooks []struct {
			Command string `json:"command"`
		} `json:"hooks"`
	} `json:"hooks"`
}

func stopHookFixtureCommands(raw []byte) []string {
	var document stopHookFixtureDocument
	if json.Unmarshal(raw, &document) != nil {
		return nil
	}
	var commands []string
	for _, rows := range document.Hooks {
		for _, row := range rows {
			for _, hook := range row.Hooks {
				commands = append(commands, hook.Command)
			}
		}
	}
	return commands
}

func stopHookFixtureCount(raw []byte, command string) int {
	count := 0
	for _, got := range stopHookFixtureCommands(raw) {
		if got == command {
			count++
		}
	}
	return count
}

func stopHookFixtureRead(t *testing.T, root, rel string) []byte {
	t.Helper()
	raw, err := os.ReadFile(filepath.Join(root, filepath.FromSlash(rel)))
	if os.IsNotExist(err) {
		return nil
	}
	if err != nil {
		t.Fatal(err)
	}
	return raw
}

func writeStopHookFixture(t *testing.T, root string, events map[string]string) {
	t.Helper()
	hooks := make(map[string]any, len(events))
	for event, command := range events {
		hooks[event] = []any{map[string]any{"hooks": []any{map[string]any{"type": "command", "command": command}}}}
	}
	body, err := json.Marshal(map[string]any{"hooks": hooks})
	if err != nil {
		t.Fatal(err)
	}
	writeLocalSetupFixtureFile(t, root, ".claude/settings.local.json", string(body))
}

func TestSetupStopHookPlacement(t *testing.T) {
	const reminder = "soho hook reminder"
	const doctor = "soho hook doctor"
	const stop = "soho hook stop"
	for _, tc := range []struct {
		name             string
		local            map[string]string
		shared           string
		wantSharedStop   int
		wantLocalStop    int
		wantSharedDoctor int
	}{
		{name: "no split", wantSharedStop: 1, wantSharedDoctor: 1},
		{name: "full old split", local: map[string]string{"UserPromptSubmit": reminder, "SessionStart": doctor}, shared: `{}`, wantLocalStop: 1},
		{name: "partial reminder", local: map[string]string{"UserPromptSubmit": reminder}, shared: `{}`, wantLocalStop: 1, wantSharedDoctor: 1},
		{name: "local only Stop", local: map[string]string{"Stop": stop}, shared: `{}`, wantLocalStop: 1, wantSharedDoctor: 1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			root, env, ctx := tm5LocalFixture(t)
			if tc.local != nil {
				writeStopHookFixture(t, root, tc.local)
			}
			if tc.shared != "" {
				writeLocalSetupFixtureFile(t, root, ".claude/settings.json", tc.shared)
			}
			if code, out, msg := runSetupWrite(nil, ctx, env, root); code != 0 {
				t.Fatalf("setup=%d out=%s msg=%s", code, out, msg)
			}
			shared := stopHookFixtureRead(t, root, ".claude/settings.json")
			local := stopHookFixtureRead(t, root, ".claude/settings.local.json")
			if got := stopHookFixtureCount(shared, stop); got != tc.wantSharedStop {
				t.Fatalf("shared Stop count=%d want=%d shared=%s", got, tc.wantSharedStop, shared)
			}
			if got := stopHookFixtureCount(local, stop); got != tc.wantLocalStop {
				t.Fatalf("local Stop count=%d want=%d local=%s", got, tc.wantLocalStop, local)
			}
			if got := stopHookFixtureCount(shared, doctor); got != tc.wantSharedDoctor {
				t.Fatalf("shared doctor count=%d want=%d shared=%s", got, tc.wantSharedDoctor, shared)
			}
			firstShared, firstLocal := string(shared), string(local)
			if code, out, msg := runSetupWrite(nil, ctx, env, root); code != 0 {
				t.Fatalf("second setup=%d out=%s msg=%s", code, out, msg)
			}
			if got := stopHookFixtureRead(t, root, ".claude/settings.json"); string(got) != firstShared {
				t.Fatalf("second setup changed shared: before=%s after=%s", firstShared, got)
			}
			if got := stopHookFixtureRead(t, root, ".claude/settings.local.json"); string(got) != firstLocal {
				t.Fatalf("second setup changed local: before=%s after=%s", firstLocal, got)
			}
		})
	}
}

func TestSetupStopHookFullLocalRemovesSharedStop(t *testing.T) {
	const reminder = "soho hook reminder"
	const stop = "soho hook stop"
	for _, tc := range []struct {
		name  string
		local map[string]string
	}{
		{name: "full local", local: map[string]string{"UserPromptSubmit": reminder, "SessionStart": "soho hook doctor", "Stop": stop}},
		{name: "partial local", local: map[string]string{"UserPromptSubmit": reminder}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			root, env, ctx := tm5LocalFixture(t)
			writeStopHookFixture(t, root, tc.local)
			shared := `{"hooks":{"Stop":[{"hooks":[{"type":"command","command":"echo user stop"},{"type":"command","command":"soho hook stop"}]}]},"custom":true}`
			writeLocalSetupFixtureFile(t, root, ".claude/settings.json", shared)
			if code, out, msg := runSetupWrite(nil, ctx, env, root); code != 0 {
				t.Fatalf("setup=%d out=%s msg=%s", code, out, msg)
			}
			sharedRaw := stopHookFixtureRead(t, root, ".claude/settings.json")
			localRaw := stopHookFixtureRead(t, root, ".claude/settings.local.json")
			if got := stopHookFixtureCount(sharedRaw, stop); got != 0 {
				t.Fatalf("shared soho Stop survived: %s", sharedRaw)
			}
			if got := stopHookFixtureCount(sharedRaw, "echo user stop"); got != 1 {
				t.Fatalf("foreign Stop row was not preserved: %s", sharedRaw)
			}
			if got := stopHookFixtureCount(localRaw, stop); got != 1 {
				t.Fatalf("local Stop count=%d: %s", got, localRaw)
			}
			if !strings.Contains(string(sharedRaw), `"custom": true`) {
				t.Fatalf("foreign setting was lost: %s", sharedRaw)
			}
		})
	}
}

func TestSetupStopHookLocalInstallsOne(t *testing.T) {
	root, env, ctx := tm5LocalFixture(t)
	writeStopHookFixture(t, root, map[string]string{"UserPromptSubmit": "soho hook reminder"})
	for i := 0; i < 2; i++ {
		if code, out, msg := runSetupWrite([]string{"--local"}, ctx, env, root); code != 0 {
			t.Fatalf("local setup=%d out=%s msg=%s", code, out, msg)
		}
		local := stopHookFixtureRead(t, root, ".claude/settings.local.json")
		if got := stopHookFixtureCount(local, "soho hook stop"); got != 1 {
			t.Fatalf("local Stop count=%d: %s", got, local)
		}
		shared := stopHookFixtureRead(t, root, ".claude/settings.json")
		if got := stopHookFixtureCount(shared, "soho hook stop"); got != 0 {
			t.Fatalf("shared Stop count=%d: %s", got, shared)
		}
	}
}

func TestSetupStopHookAlternatingSequence(t *testing.T) {
	root, env, ctx := tm5LocalFixture(t)
	writeStopHookFixture(t, root, map[string]string{"UserPromptSubmit": "soho hook reminder"})
	for step, args := range [][]string{nil, {"--local"}, nil, {"--local"}} {
		if code, out, msg := runSetupWrite(args, ctx, env, root); code != 0 {
			t.Fatalf("step=%d args=%v code=%d out=%s msg=%s", step, args, code, out, msg)
		}
		shared := stopHookFixtureRead(t, root, ".claude/settings.json")
		local := stopHookFixtureRead(t, root, ".claude/settings.local.json")
		sharedStop := stopHookFixtureCount(shared, "soho hook stop")
		localStop := stopHookFixtureCount(local, "soho hook stop")
		if sharedStop+localStop != 1 {
			t.Fatalf("step=%d args=%v shared Stop=%d local Stop=%d shared=%s local=%s", step, args, sharedStop, localStop, shared, local)
		}
		if step > 0 && localStop != 1 {
			t.Fatalf("step=%d args=%v lost local Stop: %s", step, args, local)
		}
	}
}

func TestSetupNonListStopRefusal(t *testing.T) {
	for _, value := range []string{"false", "null", `"x"`, "{}"} {
		for _, mode := range []string{"write", "plan", "dry-run"} {
			t.Run(value+"/"+mode, func(t *testing.T) {
				root, env, ctx := tm5LocalFixture(t)
				writeStopHookFixture(t, root, map[string]string{"UserPromptSubmit": "soho hook reminder", "SessionStart": "soho hook doctor", "Stop": "soho hook stop"})
				writeLocalSetupFixtureFile(t, root, ".claude/settings.json", `{"hooks":{"Stop":`+value+`,"custom":true}}`)
				args := []string(nil)
				if mode == "plan" {
					args = []string{"--plan"}
				} else if mode == "dry-run" {
					args = []string{"--dry-run"}
				}
				code, out, msg := runSetupWrite(args, ctx, env, root)
				if code == 0 || !strings.Contains(msg, "could not merge hooks into") {
					t.Fatalf("mode=%s value=%s code=%d out=%s msg=%q; want a clear merge refusal", mode, value, code, out, msg)
				}
				if strings.Contains(msg, "panic") || strings.Contains(out, "panic") {
					t.Fatalf("mode=%s value=%s panicked: out=%s msg=%s", mode, value, out, msg)
				}
			})
		}
	}
}

func TestSetupStopSplitWithoutSharedSohoHookSkipsEmptySharedWrite(t *testing.T) {
	for _, tc := range []struct {
		name   string
		shared string
	}{
		{name: "missing shared file"},
		{name: "permissions only", shared: `{"permissions":{"allow":["Bash(ls)"]}}`},
	} {
		for _, mode := range []string{"write", "dry-run"} {
			t.Run(tc.name+"/"+mode, func(t *testing.T) {
				root, env, ctx := tm5LocalFixture(t)
				writeStopHookFixture(t, root, map[string]string{"UserPromptSubmit": "soho hook reminder", "SessionStart": "soho hook doctor"})
				if tc.shared != "" {
					writeLocalSetupFixtureFile(t, root, ".claude/settings.json", tc.shared)
				}
				args := []string(nil)
				if mode == "dry-run" {
					args = []string{"--dry-run"}
				}
				code, out, msg := runSetupWrite(args, ctx, env, root)
				if code != 0 {
					t.Fatalf("code=%d out=%s msg=%s", code, out, msg)
				}
				if strings.Contains(out, "removed soho hooks from") || strings.Contains(out, "# would remove soho hooks from") {
					t.Fatalf("false removal claim: %s", out)
				}
				sharedFile := filepath.Join(root, ".claude", "settings.json")
				if tc.shared == "" {
					if _, err := os.Stat(sharedFile); !os.IsNotExist(err) {
						t.Fatalf("empty shared file was created: %v", err)
					}
				} else if got := string(stopHookFixtureRead(t, root, ".claude/settings.json")); got != tc.shared {
					t.Fatalf("shared file changed: before=%q after=%q", tc.shared, got)
				}
				if mode == "write" {
					if got := stopHookFixtureCount(stopHookFixtureRead(t, root, claudeLocalHookRel), "soho hook stop"); got != 1 {
						t.Fatalf("local Stop count=%d want=1", got)
					}
				} else if got := stopHookFixtureCount(stopHookFixtureRead(t, root, claudeLocalHookRel), "soho hook stop"); got != 0 {
					t.Fatalf("dry-run wrote local Stop count=%d want=0", got)
				}
			})
		}
	}
}

func TestSetupStopDuplicateOnlyMergesOtherHooks(t *testing.T) {
	for _, tc := range []struct {
		name   string
		shared string
	}{
		{name: "stop only", shared: `{"hooks":{"Stop":[{"hooks":[{"type":"command","command":"soho hook stop"}]}]}}`},
		{name: "foreign row", shared: `{"hooks":{"Stop":[{"hooks":[{"type":"command","command":"echo user stop"},{"type":"command","command":"soho hook stop"}]}]},"custom":true}`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			root, env, ctx := tm5LocalFixture(t)
			writeStopHookFixture(t, root, map[string]string{"Stop": "soho hook stop"})
			writeLocalSetupFixtureFile(t, root, ".claude/settings.json", tc.shared)
			code, out, msg := runSetupWrite(nil, ctx, env, root)
			if code != 0 {
				t.Fatalf("setup=%d out=%s msg=%s", code, out, msg)
			}
			shared := stopHookFixtureRead(t, root, ".claude/settings.json")
			local := stopHookFixtureRead(t, root, ".claude/settings.local.json")
			for _, command := range []string{"soho hook reminder", "soho hook doctor", "soho hook stop"} {
				if got := stopHookFixtureCount(shared, command) + stopHookFixtureCount(local, command); got != 1 {
					t.Fatalf("%s count=%d want=1; shared=%s local=%s", command, got, shared, local)
				}
			}
			if strings.Contains(out, "hooks run twice") {
				t.Fatalf("Stop-only duplicate warning remains: %s", out)
			}
			if !strings.Contains(out, "(UserPromptSubmit reminder, SessionStart doctor)") || strings.Contains(out, "SessionStart doctor, Stop)") {
				t.Fatalf("write message does not match shared content: %s", out)
			}
			if tc.name == "foreign row" && stopHookFixtureCount(shared, "echo user stop") != 1 {
				t.Fatalf("foreign Stop row was lost: %s", shared)
			}
			firstShared, firstLocal := string(shared), string(local)
			if code, out, msg := runSetupWrite(nil, ctx, env, root); code != 0 {
				t.Fatalf("rerun=%d out=%s msg=%s", code, out, msg)
			}
			if got := stopHookFixtureRead(t, root, ".claude/settings.json"); string(got) != firstShared {
				t.Fatalf("rerun changed shared: %s", got)
			}
			if got := stopHookFixtureRead(t, root, ".claude/settings.local.json"); string(got) != firstLocal {
				t.Fatalf("rerun changed local: %s", got)
			}
		})
	}
}
