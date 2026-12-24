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
			if countLines(out, missingHook) != 1 || countLines(out, missingHook+"settings.json of the account in lane.review.config_dir:") != 1 || strings.Contains(out, dir) || strings.Contains(out, "SENTINEL") {
				t.Fatalf("%s: want one line naming the key:\n%s", name, out)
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
		if out := f.run(t); countLines(out, missingHook) != 1 || countLines(out, missingHook+"settings.json of the account in role.reviewer.config_dir:") != 1 || strings.Contains(out, lane) || strings.Contains(out, role) {
			t.Fatalf("want only the role's folder:\n%s", out)
		}
	})
	t.Run("lanes off reads the role keys", func(t *testing.T) {
		f := newAccountsFixture(t, map[string]string{"role_reviewer_kind": "claude"})
		f.env["SOHO_LANES"] = "off"
		dir := f.folder(t, "role-account")
		f.set("role_reviewer_config_dir", dir)
		if out := f.run(t); countLines(out, missingHook+"settings.json of the account in role.reviewer.config_dir:") != 1 {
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
			{"absent", "ROOT/absent", "account folder does not exist"},
			{"control character", "ROOT/a\x1b[31mb", "account folder does not exist"},
			{"tilde", "~/.claude-ja", "account folder is not a clean absolute path"},
			{"relative", "accounts/ja", "account folder is not a clean absolute path"},
			{"a file", "ROOT/file", "account folder is not a folder"},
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
				if countLines(out, "the "+kind+" account folder") != 1 || countLines(out, "warn   config: lane.build.config_dir, lane.review.config_dir: the "+kind+" account folder", tc.want) != 1 {
					t.Fatalf("want one line with %q:\n%s", tc.want, out)
				}
				if strings.Contains(out, missingHook) || strings.Contains(out, "\x1b") || strings.Contains(out, value) {
					t.Fatalf("a second line about the folder, or its name:\n%q", out)
				}
			})
		}
	}
}

// An existing folder with a control character is checked, and its name is in no
// line about it.
func TestDoctorAccountFolderNameIsNotPrinted(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("Windows file names cannot hold control characters")
	}
	const name = "a\x1b[31mb"
	for kind, wants := range map[string][]string{
		"claude": {missingHook + "settings.json of the account in lane.review.config_dir:"},
		"codex":  {"include_only in config.toml of the account in lane.review.config_dir drops SOHO_* variables", "codex: shell_environment_policy in config.toml of the account in lane.review.config_dir drops HERDR_* ("},
	} {
		t.Run(kind, func(t *testing.T) {
			f := newAccountsFixture(t, lanesOn(kind))
			dir := f.folder(t, name)
			f.set("lane_review_config_dir", dir)
			f.write(t, filepath.Join(dir, "config.toml"), "[shell_environment_policy]\ninclude_only = ['PATH']\n")
			out := f.run(t)
			for _, want := range wants {
				if countLines(out, want) != 1 {
					t.Errorf("want one line %q:\n%q", want, out)
				}
			}
			if strings.Contains(out, "\x1b") || strings.Contains(out, "31mb") {
				t.Errorf("the folder name:\n%q", out)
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
	file, shown := filepath.Join(dir, "config.toml"), "config.toml of the account in lane.review.config_dir"
	own := filepath.Join(f.home, ".codex", "config.toml")

	if out := f.run(t); strings.Contains(out, "shell_environment_policy") {
		t.Fatalf("no file, no line:\n%s", out)
	}
	f.write(t, file, drops)
	out := f.run(t)
	for _, want := range []string{
		"include_only in " + shown + " drops SOHO_* variables",
		"include_only in " + shown + " drops HC_TERMINAL_ID",
		"include_only in " + shown + " drops display variables needed by UI roles: WAYLAND_DISPLAY",
		"codex: shell_environment_policy in " + shown + " drops HERDR_* (include_only does not match HERDR_ENV)",
	} {
		if countLines(out, want) != 1 {
			t.Errorf("want one line %q:\n%s", want, out)
		}
	}
	if strings.Contains(out, "~/.codex") || strings.Contains(out, dir) || strings.Contains(out, "private-display") {
		t.Errorf("the caller's own account is complete:\n%s", out)
	}

	// The caller's account drops the same names: its lines keep their text,
	// and the display line stays with the account that runs the UI roles.
	f.write(t, file, "[shell_environment_policy]\ninclude_only = ['*']\n")
	f.write(t, own, drops)
	out = f.run(t)
	if countLines(out, "include_only in ~/.codex/config.toml drops SOHO_* variables") != 1 || countLines(out, "codex: shell_environment_policy drops HERDR_* (") != 1 {
		t.Errorf("the caller's own lines changed:\n%s", out)
	}
	if strings.Contains(out, "display variables") || strings.Contains(out, shown) {
		t.Errorf("no UI role runs on the caller's account:\n%s", out)
	}

	f.write(t, file, "[shell_environment_policy]\ninclude_only = 'SENTINEL'\n")
	if out = f.run(t); countLines(out, "codex: invalid TOML in "+shown) != 1 || strings.Contains(out, "SENTINEL") {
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
	if got := accountFolder("codex", platform.Env{"CODEX_HOME": a}); got != a {
		t.Fatalf("own codex folder=%q", got)
	}
}

// accountHook writes a settings.json with the feedback hook in folder.
func (f *accountsFixture) accountHook(t *testing.T, folder string) {
	t.Helper()
	f.write(t, filepath.Join(folder, "settings.json"), globalFeedbackDoctorSettings("soho hook feedback"))
}

// TestDoctorAccountsWithACallerVariable: the caller has its own account, one
// lane chooses another, and a role without a choice uses the default one,
// because native Core does not pass the caller's variable on. Each account has
// its own line, which names no folder.
func TestDoctorAccountsWithACallerVariable(t *testing.T) {
	const (
		ofCaller = missingHook + "settings.json of the account in CLAUDE_CONFIG_DIR of this shell:"
		ofLane   = missingHook + "settings.json of the account in lane.review.config_dir:"
		standard = missingHook + "~/.claude/settings.json:"
	)
	for _, tc := range []struct {
		name  string
		setup func(t *testing.T, f *accountsFixture, caller, lane string)
		want  []string
	}{
		{"three accounts", func(t *testing.T, f *accountsFixture, caller, lane string) {}, []string{ofCaller, ofLane, standard}},
		{"only the default one lacks the hook", func(t *testing.T, f *accountsFixture, caller, lane string) {
			f.accountHook(t, caller)
			f.accountHook(t, lane)
		}, []string{standard}},
		{"every role chooses an account", func(t *testing.T, f *accountsFixture, caller, lane string) {
			f.set("lane_build_config_dir", lane)
		}, []string{ofCaller, missingHook + "settings.json of the account in lane.build.config_dir, lane.review.config_dir:"}},
		{"the role without a choice runs another assistant", func(t *testing.T, f *accountsFixture, caller, lane string) {
			f.set("lane_build_kind", "codex")
		}, []string{ofCaller, ofLane}},
		{"the lane chooses the caller's folder", func(t *testing.T, f *accountsFixture, caller, lane string) {
			f.set("lane_review_config_dir", caller)
		}, []string{missingHook + "settings.json of the account in CLAUDE_CONFIG_DIR of this shell, lane.review.config_dir:", standard}},
		{"the caller's variable names the default folder", func(t *testing.T, f *accountsFixture, caller, lane string) {
			f.env["CLAUDE_CONFIG_DIR"] = filepath.Join(f.home, ".claude") + string(filepath.Separator)
		}, []string{ofLane, standard}},
		{"worker.env chooses for the role without a choice", func(t *testing.T, f *accountsFixture, caller, lane string) {
			f.set("worker_env_CLAUDE_CONFIG_DIR", f.folder(t, "sent"))
		}, []string{ofCaller, ofLane, missingHook + "settings.json of the account in worker.env.CLAUDE_CONFIG_DIR:"}},
		{"worker.env names a folder that does not exist", func(t *testing.T, f *accountsFixture, caller, lane string) {
			f.set("worker_env_CLAUDE_CONFIG_DIR", filepath.Join(f.root, "absent"))
		}, []string{ofCaller, ofLane, missingHook + "settings.json of the account in worker.env.CLAUDE_CONFIG_DIR:"}},
		{"login shell", func(t *testing.T, f *accountsFixture, caller, lane string) {
			f.env["SOHO_LOGIN_SHELL"] = "on"
		}, []string{ofCaller, ofLane, standard}},
		{"legacy transport", func(t *testing.T, f *accountsFixture, caller, lane string) {
			f.env["SOHO_TRANSPORT"] = "herdr"
		}, []string{ofCaller}},
		{"assistant not installed", func(t *testing.T, f *accountsFixture, caller, lane string) {
			f.env["PATH"] = f.folder(t, "empty")
		}, []string{ofCaller, ofLane, standard}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := newAccountsFixture(t, lanesOn("claude"))
			if err := os.Remove(filepath.Join(f.home, ".claude", "settings.json")); err != nil {
				t.Fatal(err)
			}
			caller, lane := f.folder(t, "caller-account"), f.folder(t, "lane-account")
			f.env["CLAUDE_CONFIG_DIR"] = caller
			f.set("lane_review_config_dir", lane)
			tc.setup(t, f, caller, lane)
			out := f.run(t)
			if got := countLines(out, missingHook); got != len(tc.want) {
				t.Errorf("lines=%d want %d", got, len(tc.want))
			}
			for _, want := range tc.want {
				if countLines(out, want) != 1 {
					t.Errorf("want one line %q", want)
				}
			}
			if strings.Contains(out, caller) || strings.Contains(out, lane) {
				t.Error("a folder is in the output")
			}
			if t.Failed() {
				t.Log(out)
			}
		})
	}
}

// The codex policy and the model of a role without a choice come from the
// default account, not from the caller's.
func TestDoctorAccountCodexDefaultWithACallerVariable(t *testing.T) {
	f := newAccountsFixture(t, lanesOn("codex"))
	caller, own := f.folder(t, "caller-account"), filepath.Join(f.home, ".codex")
	f.env["CODEX_HOME"], f.env["WAYLAND_DISPLAY"] = caller, "private-display"
	f.write(t, filepath.Join(own, "config.toml"), "[shell_environment_policy]\ninclude_only = ['PATH']\n")
	f.write(t, filepath.Join(own, "models_cache.json"), `{"models":[{"slug":"gpt-home"}]}`)
	f.write(t, filepath.Join(caller, "models_cache.json"), `{"models":[{"slug":"gpt-caller"}]}`)
	f.set("lane_build_model", "gpt-home")
	f.set("lane_review_model", "gpt-caller")
	out := f.run(t)
	for _, want := range []string{
		"include_only in ~/.codex/config.toml drops SOHO_* variables",
		"include_only in ~/.codex/config.toml drops display variables needed by UI roles",
		"shell_environment_policy in ~/.codex/config.toml drops HERDR_*",
		"role 'reviewer' model 'gpt-caller' (project) does not resolve",
	} {
		if countLines(out, want) != 1 {
			t.Errorf("want one line %q:\n%s", want, out)
		}
	}
	if strings.Contains(out, "'gpt-home' (project) does not resolve") || strings.Contains(out, "of this shell") || strings.Contains(out, caller) {
		t.Errorf("the caller's account is blamed:\n%s", out)
	}
}

// Pi has no config_dir: its workers use worker.env or the default account, and
// the model lines are about that account only.
func TestDoctorPiModelsOfTheWorkerAccount(t *testing.T) {
	const line = "pi model 'vendor/m' referenced by lane.build.model is not in "
	body := func(id string) string {
		return `{"providers":{"vendor":{"apiKey":"literal-secret","models":[{"id":"` + id + `","reasoning":true}]}}}`
	}
	for _, tc := range []struct {
		name                          string
		inCaller, inDefault, inSent   string
		sent, legacy                  bool
		wantModel, wantKey, wantNoKey string
	}{
		{name: "the default account lacks it", inCaller: "m", inDefault: "other", wantModel: "~/.pi/agent/models.json;", wantKey: "~/.pi/agent/models.json"},
		{name: "only the caller's lacks it", inCaller: "other", inDefault: "m", wantKey: "models.json of the account in PI_CODING_AGENT_DIR of this shell"},
		{name: "worker.env", inCaller: "m", inDefault: "m", inSent: "other", sent: true, wantModel: "models.json of the account in worker.env.PI_CODING_AGENT_DIR;", wantKey: "models.json of the account in worker.env.PI_CODING_AGENT_DIR", wantNoKey: "~/.pi/agent"},
		{name: "legacy transport", legacy: true, inCaller: "other", inDefault: "m", wantModel: "models.json of the account in PI_CODING_AGENT_DIR of this shell;", wantKey: "models.json of the account in PI_CODING_AGENT_DIR of this shell", wantNoKey: "~/.pi/agent"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := newAccountsFixture(t, lanesOn("pi"))
			f.set("lane_build_model", "vendor/m")
			caller, sent := f.folder(t, "caller-account"), f.folder(t, "sent-account")
			f.env["PI_CODING_AGENT_DIR"] = caller
			f.write(t, filepath.Join(caller, "models.json"), body(tc.inCaller))
			f.write(t, filepath.Join(f.home, ".pi", "agent", "models.json"), body(tc.inDefault))
			if tc.sent {
				f.write(t, filepath.Join(sent, "models.json"), body(tc.inSent))
				f.set("worker_env_PI_CODING_AGENT_DIR", sent)
			}
			if tc.legacy {
				f.env["SOHO_TRANSPORT"] = "herdr"
			}
			out := f.run(t)
			if want := map[bool]int{true: 1}[tc.wantModel != ""]; countLines(out, line) != want || countLines(out, line+tc.wantModel) != want {
				t.Errorf("want %d line %q", want, line+tc.wantModel)
			}
			if countLines(out, "literal apiKey in "+tc.wantKey+";") != 1 || tc.wantNoKey != "" && strings.Contains(out, tc.wantNoKey) {
				t.Errorf("want one key line for %q and none for %q", tc.wantKey, tc.wantNoKey)
			}
			if strings.Contains(out, caller) || strings.Contains(out, sent) || strings.Contains(out, "literal-secret") {
				t.Error("a folder or a key is in the output")
			}
			if t.Failed() {
				t.Log(out)
			}
		})
	}
}
