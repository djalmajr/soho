package cli

import (
	"bytes"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/djalmajr/soho/internal/doctor"
	"github.com/djalmajr/soho/internal/platform"
	"github.com/djalmajr/soho/internal/testutil/fakecli"
	skill "github.com/djalmajr/soho/skills"
)

func TestDoctorHomeSkillVersion(t *testing.T) {
	// Deliberate updates for the SOH-269 correction: on a release build the
	// receipt line replaces the legacy home-skill lines (ok skill: and the
	// differs tail), so the release, release-candidate and identical cases
	// pin the receipt (and the absence of the legacy lines); the dev and
	// other-version cases keep the legacy differs line unchanged.
	for _, tc := range []struct {
		name, build, suffix string
		stale               bool
		release             bool
	}{
		{"release", "v1.2.3", "", true, true},
		{"release candidate", "v1.2.3-rc.13", "", true, true},
		{"development", "dev", "differs from the skill of this build", true, false},
		{"other version", "v1.2.3-evil", "differs from the skill of this build", true, false},
		{"identical", "v1.2.3", "", false, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			env, _ := commandFixture(t)
			delete(env, "SOHO_SKILL_DIR")
			env["SOHO_NOWRITE"] = "1"
			bundle, err := skill.Materialize(t.TempDir())
			if err != nil {
				t.Fatal(err)
			}
			dir := filepath.Join(env["HOME"], ".agents", "skills", "soho")
			if err := os.CopyFS(dir, os.DirFS(bundle)); err != nil {
				t.Fatal(err)
			}
			if tc.stale {
				if err := os.WriteFile(filepath.Join(dir, "roles", "implementer.md"), []byte("stale"), 0o600); err != nil {
					t.Fatal(err)
				}
			}
			oldVersion, oldDoctorVersion := version, doctor.BuildVersion
			oldOut, oldErr := platform.Stdout, platform.Stderr
			var out, stderr bytes.Buffer
			version, doctor.BuildVersion = tc.build, "dev"
			platform.Stdout, platform.Stderr = &out, &stderr
			t.Cleanup(func() {
				version, doctor.BuildVersion = oldVersion, oldDoctorVersion
				platform.Stdout, platform.Stderr = oldOut, oldErr
			})
			if code := Run([]string{"doctor"}, env); code != 0 {
				t.Fatalf("doctor exit=%d stdout=%q stderr=%q", code, out.String(), stderr.String())
			}
			prefix := "warn   skill: " + dir + " differs"
			if tc.release && tc.stale {
				want := "warn   soho skill: stale (" + dir + "); update the home skill to this release: npx -y skills add \"djalmajr/soho#" + tc.build + "\" --global --skill soho -y"
				if !strings.Contains(out.String(), want+"\n") || strings.Contains(out.String(), prefix) || strings.Contains(out.String(), "skill: "+dir+" (home)") {
					t.Fatalf("missing expected receipt warning %q (legacy lines must be gone): %s", want, out.String())
				}
			} else if tc.stale {
				want := "warn   skill: " + dir + " " + tc.suffix
				if !strings.Contains(out.String(), want+"\n") || (tc.build == "dev" || tc.build == "v1.2.3-evil") && strings.Contains(out.String(), "npx -y skills add") {
					t.Fatalf("missing expected warning %q: %s", want, out.String())
				}
			} else if tc.release {
				want := "ok     soho skill: current (" + dir + ")"
				if !strings.Contains(out.String(), want+"\n") || strings.Contains(out.String(), prefix) || strings.Contains(out.String(), "skill: "+dir+" (home)") {
					t.Fatalf("missing expected receipt %q (legacy lines must be gone): %s", want, out.String())
				}
			} else if strings.Contains(out.String(), prefix) {
				t.Fatalf("identical skill reported stale: %s", out.String())
			}
		})
	}
}

func TestDoctorRoutesThroughGoAndReportsFirstRun(t *testing.T) { // JS: "doctor first-run detection (test-friendly.sh)"
	env, repo := commandFixture(t)
	old, err := os.Getwd()
	if err != nil {
		t.Fatal(err)
	}
	if err = os.Chdir(repo); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.Chdir(old) })
	oldOut, oldErr := platform.Stdout, platform.Stderr
	var out, stderr bytes.Buffer
	platform.Stdout, platform.Stderr = &out, &stderr
	t.Cleanup(func() { platform.Stdout, platform.Stderr = oldOut, oldErr })
	if code := Run([]string{"doctor"}, env); code != 0 || stderr.Len() != 0 || !strings.Contains(out.String(), "first_run: true\n") {
		t.Fatalf("code=%d stdout=%q stderr=%q", code, out.String(), stderr.String())
	}
	settings := filepath.Join(repo, ".claude", "settings.json")
	if !strings.Contains(out.String(), "no soho hooks in .claude/settings.json") {
		t.Fatalf("missing hook diagnosis: %s", out.String())
	}
	_ = settings
}

func TestInitRenamesTakenOrchestratorNameThroughFakeHerdr(t *testing.T) { // JS: "init: when orchestrator is live the rename takes the unique suffix"
	env, repo := commandFixture(t)
	old, err := os.Getwd()
	if err != nil {
		t.Fatal(err)
	}
	if err = os.Chdir(repo); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.Chdir(old) })
	fakeDir := t.TempDir()
	rules := []fakecli.Rule{
		{Argv: []string{"--version"}, Stdout: "herdr 1.2.3\n"},
		{Argv: []string{"status", "server"}, Stdout: "server 1.2.3\n"},
		{Argv: []string{"agent", "get", "p1"}, Stdout: `{"result":{"agent":{"name":"reviewer"}}}`},
		{Argv: []string{"agent", "get", "p1"}, Stdout: `{"result":{"agent":{"name":"reviewer"}}}`},
		{Argv: []string{"agent", "list"}, Stdout: `{"result":{"agents":[{"name":"orchestrator"}]}}`},
		{Argv: []string{"agent", "rename", "p1", "orchestrator-2"}},
		{Argv: []string{"pane", "get", "p1"}, Stdout: `{"result":{"pane":{"title":"current task","workspace_id":"ws"}}}`},
	}
	if _, err = fakecli.Install(t, fakeDir, "herdr", rules); err != nil {
		t.Fatal(err)
	}
	env = withFakeCLI(env, fakeDir)
	env["HERDR_ENV"] = "1"
	env["HERDR_PANE_ID"] = "p1"
	oldOut, oldErr := platform.Stdout, platform.Stderr
	var out, stderr bytes.Buffer
	platform.Stdout, platform.Stderr = &out, &stderr
	t.Cleanup(func() { platform.Stdout, platform.Stderr = oldOut, oldErr })
	if code := Run([]string{"init"}, env); code != 0 || !strings.Contains(out.String(), `"orchestrator": "orchestrator-2"`) || !strings.Contains(out.String(), `"title": "current task"`) {
		t.Fatalf("code=%d stdout=%q stderr=%q", code, out.String(), stderr.String())
	}
}

func TestDoctorCodexHooksWindowsCommands(t *testing.T) {
	env, repo := tm6CLIEnv(t)
	bin := t.TempDir()
	_, err := fakecli.Install(t, bin, "herdr", []fakecli.Rule{
		{Argv: []string{"agent", "list"}, Stdout: `{"result":{"agents":[{"name":"review","pane_id":"p2"}]}}`},
		{AnyArgs: true},
	})
	if err != nil {
		t.Fatal(err)
	}
	env = withFakeCLI(env, bin)
	env["HERDR_ENV"] = "1"
	env["HERDR_WORKSPACE_ID"] = "ws"
	// This fixture checks Codex hook diagnostics. Grok's Claude hook advisory has its own coverage.
	env["GROK_CLAUDE_HOOKS_ENABLED"] = "0"
	tm6Write(t, filepath.Join(env.Get("SOHO_DIR"), "ws", "agents.tsv"), "# name\tpane\tkind\trole\nreview\tp2\tcodex\treviewer\n")
	tm6Write(t, filepath.Join(repo, ".claude", "settings.json"), `{"hooks":{"UserPromptSubmit":[{"hooks":[{"type":"command","command":"soho hook reminder"}]}],"SessionStart":[{"hooks":[{"type":"command","command":"soho hook doctor"}]}]}}`)
	// A missing Codex hook must trigger the warning, proving that the live roster was inspected.
	code, out, stderr := runIn(t, []string{"doctor"}, env, repo)
	if code != 0 || !strings.Contains(out, "review (codex) is not protected") {
		t.Fatalf("control code=%d out=%s stderr=%s", code, out, stderr)
	}
	path := filepath.Join(repo, ".codex", "hooks.json")
	for _, tc := range []struct{ name, reminder, doctor string }{
		{"guarded", `sh -c 'command -v soho >/dev/null 2>&1 || exit 0; exec soho hook reminder --codex'`, `sh -c 'command -v soho >/dev/null 2>&1 || exit 0; exec soho hook doctor --codex'`},
		{"plain", `soho hook reminder --codex`, `soho hook doctor --codex`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			doc := map[string]any{"hooks": map[string]any{}}
			hooks := doc["hooks"].(map[string]any)
			for _, event := range []struct{ name, cmd, windows string }{{"UserPromptSubmit", tc.reminder, "soho hook reminder --codex"}, {"SessionStart", tc.doctor, "soho hook doctor --codex"}} {
				hooks[event.name] = []any{map[string]any{"hooks": []any{map[string]any{"type": "command", "command": event.cmd, "commandWindows": event.windows}}}}
			}
			raw, err := json.Marshal(doc)
			if err != nil {
				t.Fatal(err)
			}
			tm6Write(t, path, string(raw))
			code, out, stderr := runIn(t, []string{"doctor"}, env, repo)
			assertNoCodexHookWarning(t, out, stderr)
			if code != 0 || strings.Contains(out, "review (codex) is not protected") || strings.Contains(out, "review (codex) is missing") || strings.Contains(stderr, "review (codex)") {
				t.Fatalf("%s code=%d out=%s stderr=%s", tc.name, code, out, stderr)
			}
		})
	}
	t.Run("unrelated hook path", func(t *testing.T) {
		// A doctor warning unrelated to Codex hooks can carry "hook" in a
		// filesystem path: the .tmp/ size warning names this fixture, whose
		// directory holds the test name, and the test name holds "Hooks".
		// The check must key on the diagnostic text, never on the word.
		tm6Write(t, filepath.Join(repo, ".agents", "soho.conf"), "tmp_max_size_mb=1\n")
		tm6Write(t, filepath.Join(repo, ".tmp", "stale.log"), strings.Repeat("x", 2*1024*1024))
		code, out, stderr := runIn(t, []string{"doctor"}, env, repo)
		unrelated := ""
		for _, line := range strings.Split(out, "\n") {
			if strings.Contains(line, "above tmp_max_size_mb=1") {
				unrelated = line
			}
		}
		if code != 0 || unrelated == "" || !strings.Contains(strings.ToLower(unrelated), "hook") {
			t.Fatalf("fixture did not produce the unrelated hook-path warning: code=%d out=%s stderr=%s", code, out, stderr)
		}
		assertNoCodexHookWarning(t, out, stderr)
	})
}

// assertNoCodexHookWarning fails on a Codex inbound-hook diagnostic from
// doctor.
func assertNoCodexHookWarning(t *testing.T, out, stderr string) {
	t.Helper()
	for _, line := range strings.Split(out+"\n"+stderr, "\n") {
		if codexHookWarning(line) {
			t.Fatalf("unexpected Codex hook warning: %s\n%s", line, out)
		}
	}
}

// codexHookWarning matches the Codex inbound-hook diagnostics doctor prints
// for a roster agent. It never matches the word "hook" alone: an unrelated
// warning can carry it in a filesystem path (the fixture directory, a
// hooks.json file).
func codexHookWarning(line string) bool {
	return strings.Contains(line, "(codex) is not protected") || strings.Contains(line, "(codex) is missing")
}

func TestCodexHookWarning(t *testing.T) {
	for _, tc := range []struct {
		name string
		line string
		want bool
	}{
		{"not protected", "warn   review (codex) is not protected: no 'soho hook reminder --codex' in UserPromptSubmit (run 'soho setup')", true},
		{"missing commands", "warn   review (codex) is missing 'soho hook reminder --codex' in UserPromptSubmit and 'soho hook doctor --codex' in SessionStart (run 'soho setup')", true},
		// The v0.6.0 failure: a leftover warning whose path carries the
		// fixture's "Hooks" test name is not a Codex hook problem.
		{"unrelated leftover names the fixture", "warn   leftover /tmp entries of project 'repo': 1 entry, 728 B (mtime 24h+); task temporaries belong under /private/var/folders/f2/r857c16x45z6p82wsq_0d_v00000gp/T/soho-cli-suite-2483223888/tmp/TestDoctorCodexHooksWindowsCommands287990310/001/repo/.tmp/<task>", false},
		{"stack parts name hooks.json", "warn   hooks differ from the current setup text: /tmp/TestDoctorCodexHooksWindowsCommands/001/repo/.codex/hooks.json", false},
		{"ok line", "ok     Claude hooks present in .claude/settings.json", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if got := codexHookWarning(tc.line); got != tc.want {
				t.Fatalf("codexHookWarning(%q) = %t, want %t", tc.line, got, tc.want)
			}
		})
	}
}
