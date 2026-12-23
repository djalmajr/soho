package doctor

import (
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"

	"github.com/djalmajr/soho/internal/core"
	"github.com/djalmajr/soho/internal/platform"
)

// accountsFixture is a doctor run on native Core whose lanes choose accounts.
type accountsFixture struct {
	*globalFeedbackDoctorFixture
	ctx *core.Config
}

func newAccountsFixture(t *testing.T, entries map[string]string) *accountsFixture {
	t.Helper()
	f := &accountsFixture{newGlobalFeedbackDoctorFixture(t), &core.Config{Entries: map[string]core.ConfigEntry{}}}
	delete(f.env, "CLAUDE_CONFIG_DIR")
	f.env["SOHO_TRANSPORT"], f.env["SOHO_LANES"] = "hc", "on"
	f.env["SOHO_ROLES"] = filepath.Join(f.root, "roles")
	for _, role := range []string{"implementer", "reviewer", "inspector"} {
		f.write(t, filepath.Join(f.env["SOHO_ROLES"], role+".md"), "---\n---\nBody\n")
	}
	f.write(t, filepath.Join(f.home, ".claude", "settings.json"), globalFeedbackDoctorSettings("soho hook feedback"))
	for key, value := range entries {
		f.set(key, value)
	}
	return f
}

func (f *accountsFixture) set(key, value string) {
	f.ctx.Entries[key] = core.ConfigEntry{Value: value, Source: "project"}
	f.ctx.Order = append(f.ctx.Order, key)
}

func (f *accountsFixture) run(t *testing.T) string {
	t.Helper()
	var out strings.Builder
	DoctorCheck(f.ctx, f.env, f.repo, &out)
	return out.String()
}

func (f *accountsFixture) folder(t *testing.T, name string) string {
	t.Helper()
	dir := filepath.Join(f.root, name)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	return dir
}

func lanesOn(kind string) map[string]string {
	return map[string]string{
		"lane_build_roles": "implementer", "lane_build_kind": kind,
		"lane_review_roles": "reviewer,inspector", "lane_review_kind": kind,
	}
}

const missingHook = "user feedback hook missing in "

// countLines counts the output lines that contain every part.
func countLines(out string, parts ...string) int {
	n := 0
	for _, line := range strings.Split(out, "\n") {
		all := true
		for _, part := range parts {
			all = all && strings.Contains(line, part)
		}
		if all {
			n++
		}
	}
	return n
}

func TestDoctorClaudeHookOfEachAccount(t *testing.T) {
	present := globalFeedbackDoctorSettings("soho hook feedback")
	t.Run("a lane account without the hook is named", func(t *testing.T) {
		f := newAccountsFixture(t, lanesOn("claude"))
		dir := f.folder(t, ".claude-ja")
		f.set("lane_review_config_dir", dir)
		settings := filepath.Join(dir, "settings.json")
		for name, body := range map[string]string{"no file": "", "invalid": "{SENTINEL", "no hook": "{}"} {
			if body != "" {
				f.write(t, settings, body)
			}
			out := f.run(t)
			if countLines(out, missingHook) != 1 || countLines(out, missingHook+settings+":") != 1 || strings.Contains(out, "SENTINEL") {
				t.Fatalf("%s: want one line naming %s:\n%s", name, settings, out)
			}
			_ = os.Remove(settings)
		}
		f.write(t, settings, present)
		if out := f.run(t); strings.Contains(out, missingHook) || strings.Contains(out, dir) {
			t.Fatalf("a complete account is reported:\n%s", out)
		}
	})
	t.Run("the caller's own keeps its line", func(t *testing.T) {
		f := newAccountsFixture(t, lanesOn("claude"))
		dir := f.folder(t, ".claude-ja")
		f.set("lane_review_config_dir", dir)
		f.write(t, filepath.Join(dir, "settings.json"), present)
		if err := os.Remove(filepath.Join(f.home, ".claude", "settings.json")); err != nil {
			t.Fatal(err)
		}
		if out := f.run(t); countLines(out, missingHook) != 1 || countLines(out, missingHook+"~/.claude/settings.json:") != 1 {
			t.Fatalf("want only the caller's line:\n%s", out)
		}
	})
	t.Run("one folder is checked once", func(t *testing.T) {
		f := newAccountsFixture(t, lanesOn("claude"))
		dir := f.folder(t, "account")
		f.set("lane_review_config_dir", dir)
		f.set("lane_build_config_dir", dir)
		if out := f.run(t); countLines(out, missingHook) != 1 {
			t.Fatalf("two lanes with one folder:\n%s", out)
		}
		if runtime.GOOS == "windows" {
			return
		}
		link := filepath.Join(f.root, "link")
		if err := os.Symlink(dir, link); err != nil {
			t.Fatal(err)
		}
		f.set("lane_build_config_dir", link)
		if out := f.run(t); countLines(out, missingHook) != 1 {
			t.Fatalf("a symlink to the same folder:\n%s", out)
		}
	})
	t.Run("the caller's own folder as config_dir", func(t *testing.T) {
		f := newAccountsFixture(t, lanesOn("claude"))
		own := filepath.Join(f.home, ".claude")
		if err := os.Remove(filepath.Join(own, "settings.json")); err != nil {
			t.Fatal(err)
		}
		f.set("lane_review_config_dir", own)
		if out := f.run(t); countLines(out, missingHook) != 1 || countLines(out, missingHook+"~/.claude/settings.json:") != 1 {
			t.Fatalf("the caller's own folder was checked again:\n%s", out)
		}
	})
	t.Run("a role key overrides its lane", func(t *testing.T) {
		f := newAccountsFixture(t, lanesOn("claude"))
		f.set("lane_review_roles", "reviewer")
		lane, role := f.folder(t, "lane-account"), f.folder(t, "role-account")
		f.set("lane_review_config_dir", lane)
		f.set("role_reviewer_config_dir", role)
		if out := f.run(t); countLines(out, missingHook+filepath.Join(role, "settings.json")) != 1 || strings.Contains(out, lane) {
			t.Fatalf("want only the role's folder:\n%s", out)
		}
	})
	t.Run("lanes off reads the role keys", func(t *testing.T) {
		f := newAccountsFixture(t, map[string]string{"role_reviewer_kind": "claude"})
		f.env["SOHO_LANES"] = "off"
		dir := f.folder(t, "role-account")
		f.set("role_reviewer_config_dir", dir)
		if out := f.run(t); countLines(out, missingHook+filepath.Join(dir, "settings.json")) != 1 {
			t.Fatalf("lanes=off lost the role's folder:\n%s", out)
		}
	})
}

// TestDoctorAccountsWithoutUsableConfigDirAreUnchanged compares whole
// outputs: a config_dir that no worker can use on this transport or kind adds
// nothing.
func TestDoctorAccountsWithoutUsableConfigDirAreUnchanged(t *testing.T) {
	for _, tc := range []struct{ name, kind, transport string }{
		{"legacy transport", "claude", "herdr"},
		{"legacy transport, codex", "codex", "herdr"},
		{"kind without a profile variable", "pi", "hc"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := newAccountsFixture(t, lanesOn(tc.kind))
			f.env["SOHO_TRANSPORT"] = tc.transport
			before := f.run(t)
			f.set("lane_review_config_dir", filepath.Join(f.root, "absent"))
			if after := f.run(t); after != before {
				t.Fatalf("output changed:\n--- before\n%s\n--- after\n%s", before, after)
			}
		})
	}
}

func TestDoctorAccountFolderThatCannotBeUsed(t *testing.T) {
	for _, kind := range []string{"claude", "codex"} {
		for _, tc := range []struct{ name, value, want string }{
			{"absent", "ROOT/absent", "absent does not exist"},
			{"control character", "ROOT/a\x1b[31mb", `a\x1b[31mb does not exist`},
			{"tilde", "~/.claude-ja", "~/.claude-ja is not a clean absolute path"},
			{"relative", "accounts/ja", "accounts/ja is not a clean absolute path"},
			{"a file", "ROOT/file", "file is not a folder"},
		} {
			t.Run(kind+" "+tc.name, func(t *testing.T) {
				f := newAccountsFixture(t, lanesOn(kind))
				f.write(t, filepath.Join(f.root, "file"), "")
				value := tc.value
				if rest, ok := strings.CutPrefix(value, "ROOT/"); ok {
					value = filepath.Join(f.root, rest)
				}
				f.set("lane_review_config_dir", value)
				f.set("lane_build_config_dir", value)
				out := f.run(t)
				if countLines(out, "the "+kind+" account folder") != 1 || countLines(out, "warn   config: lane.", ".config_dir: the "+kind+" account folder", tc.want) != 1 {
					t.Fatalf("want one line with %q:\n%s", tc.want, out)
				}
				if strings.Contains(out, missingHook) || strings.Contains(out, "\x1b") {
					t.Fatalf("a second line about the folder, or a raw control character:\n%q", out)
				}
			})
		}
	}
}

// An existing folder with a control character is checked, and its name is
// escaped in every line about it.
func TestDoctorAccountFolderNameIsEscaped(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("Windows file names cannot hold control characters")
	}
	const name, shown = "a\x1b[31mb", `a\x1b[31mb`
	for kind, wants := range map[string][]string{
		"claude": {missingHook + "ROOT/settings.json:"},
		"codex":  {"include_only in ROOT/config.toml drops SOHO_* variables", "codex: shell_environment_policy in ROOT/config.toml drops HERDR_* ("},
	} {
		t.Run(kind, func(t *testing.T) {
			f := newAccountsFixture(t, lanesOn(kind))
			dir := f.folder(t, name)
			f.set("lane_review_config_dir", dir)
			f.write(t, filepath.Join(dir, "config.toml"), "[shell_environment_policy]\ninclude_only = ['PATH']\n")
			out := f.run(t)
			for _, want := range wants {
				if want = strings.ReplaceAll(want, "ROOT", filepath.Join(f.root, shown)); countLines(out, want) != 1 {
					t.Errorf("want one line %q:\n%q", want, out)
				}
			}
			if strings.Contains(out, "\x1b") {
				t.Errorf("a raw control character:\n%q", out)
			}
		})
	}
}

func TestDoctorCodexPolicyOfEachAccount(t *testing.T) {
	const drops = "[shell_environment_policy]\ninclude_only = ['PATH']\n"
	f := newAccountsFixture(t, lanesOn("codex"))
	f.set("lane_build_kind", "claude")
	f.env["WAYLAND_DISPLAY"] = "private-display"
	dir := f.folder(t, "codex-ja")
	f.set("lane_review_config_dir", dir)
	file := filepath.Join(dir, "config.toml")
	own := filepath.Join(f.home, ".codex", "config.toml")

	if out := f.run(t); strings.Contains(out, "shell_environment_policy") {
		t.Fatalf("no file, no line:\n%s", out)
	}
	f.write(t, file, drops)
	out := f.run(t)
	for _, want := range []string{
		"include_only in " + file + " drops SOHO_* variables",
		"include_only in " + file + " drops HC_TERMINAL_ID",
		"include_only in " + file + " drops display variables needed by UI roles: WAYLAND_DISPLAY",
		"codex: shell_environment_policy in " + file + " drops HERDR_* (include_only does not match HERDR_ENV)",
	} {
		if countLines(out, want) != 1 {
			t.Errorf("want one line %q:\n%s", want, out)
		}
	}
	if strings.Contains(out, own) || strings.Contains(out, "private-display") {
		t.Errorf("the caller's own account is complete:\n%s", out)
	}

	// The caller's account drops the same names: its lines keep their text,
	// and the display line stays with the account that runs the UI roles.
	f.write(t, file, "[shell_environment_policy]\ninclude_only = ['*']\n")
	f.write(t, own, drops)
	out = f.run(t)
	if countLines(out, "include_only in "+own+" drops SOHO_* variables") != 1 || countLines(out, "codex: shell_environment_policy drops HERDR_* (") != 1 {
		t.Errorf("the caller's own lines changed:\n%s", out)
	}
	if strings.Contains(out, "display variables") || strings.Contains(out, file) {
		t.Errorf("no UI role runs on the caller's account:\n%s", out)
	}

	f.write(t, file, "[shell_environment_policy]\ninclude_only = 'SENTINEL'\n")
	if out = f.run(t); countLines(out, "codex: invalid TOML in "+file) != 1 || strings.Contains(out, "SENTINEL") {
		t.Errorf("invalid file of the account:\n%s", out)
	}
}

// TestDoctorCodexModelOfTheAccount: a model is unresolved when the catalog of
// the role's own account does not have it.
func TestDoctorCodexModelOfTheAccount(t *testing.T) {
	f := newAccountsFixture(t, lanesOn("codex"))
	f.set("lane_build_kind", "claude")
	dir := f.folder(t, "codex-ja")
	f.set("lane_review_config_dir", dir)
	f.set("lane_review_model", "gpt-ja")
	catalog := func(model string) string { return `{"models":[{"slug":"` + model + `"}]}` }
	f.write(t, filepath.Join(f.home, ".codex", "models_cache.json"), catalog("gpt-home"))
	f.write(t, filepath.Join(dir, "models_cache.json"), catalog("gpt-ja"))
	const line = "model 'gpt-ja' (project) does not resolve"
	if out := f.run(t); strings.Contains(out, line) {
		t.Fatalf("the account lists the model:\n%s", out)
	}
	f.write(t, filepath.Join(dir, "models_cache.json"), catalog("gpt-other"))
	if out := f.run(t); countLines(out, "role 'reviewer' "+line) != 1 {
		t.Fatalf("the account does not list the model:\n%s", out)
	}
}

// Folders are compared by what they resolve to.
func TestDoctorSameFolder(t *testing.T) {
	a, b := t.TempDir(), t.TempDir()
	if !sameFolder(a, a+string(filepath.Separator)) || sameFolder(a, b) || sameFolder("", "") || sameFolder(a, filepath.Join(a, "absent")) {
		t.Fatal("folder identity")
	}
	if got := ownAccountFolder("codex", platform.Env{"CODEX_HOME": a}); got != a {
		t.Fatalf("own codex folder=%q", got)
	}
}
