package setup

import (
	"bytes"
	"encoding/json"
	"os"
	"path/filepath"
	"testing"

	"github.com/djalmajr/soho/internal/core"
	"github.com/djalmajr/soho/internal/platform"
	"github.com/djalmajr/soho/internal/testutil/fakecli"
)

// TestSetupProbeCodexAccountOfTheRole: the model is resolved in the account of
// the role that asks for it, and codex runs in that account too. Every account
// lists one model that matches "ja".
func TestSetupProbeCodexAccountOfTheRole(t *testing.T) {
	for _, tc := range []struct {
		name      string
		config    map[string]string // ROOT/ starts a folder of the fixture
		args      []string
		legacy    bool
		core      string // the folder of the fixture that Core has, or ""
		wantModel string
		wantHome  string
	}{
		{name: "the lane of the role chooses", config: map[string]string{"lane_build_kind": "codex", "lane_build_config_dir": "ROOT/one"}, wantModel: "gpt-1-ja", wantHome: "one"},
		{name: "the whole sweep", config: map[string]string{"lane_build_kind": "codex", "lane_build_config_dir": "ROOT/one"}, args: []string{}, wantModel: "gpt-1-ja", wantHome: "one"},
		{name: "the role that asks for the model, not the first one", config: map[string]string{"lane_build_kind": "codex", "lane_build_config_dir": "ROOT/one", "lane_build_model": "gpt-other", "lane_review_kind": "codex", "lane_review_config_dir": "ROOT/two", "lane_review_model": "ja"}, wantModel: "gpt-2-ja", wantHome: "two"},
		{name: "a model of the command line", config: map[string]string{"lane_build_kind": "codex", "lane_build_config_dir": "ROOT/one", "lane_review_kind": "codex", "lane_review_config_dir": "ROOT/two", "lane_review_model": "gpt-2-ja"}, args: []string{"--kind", "codex", "--model", "gpt-2-ja"}, wantModel: "gpt-2-ja", wantHome: "two"},
		{name: "worker.env", config: map[string]string{"lane_build_kind": "codex", "worker_env_CODEX_HOME": "ROOT/two"}, wantModel: "gpt-2-ja", wantHome: "two"},
		{name: "a role without a choice", config: map[string]string{"lane_build_kind": "codex"}, wantModel: "gpt-3-ja"},
		{name: "no codex role", config: map[string]string{"lane_build_kind": "claude", "lane_build_config_dir": "ROOT/one"}, wantModel: "gpt-3-ja"},
		{name: "a role without a choice, and Core has a folder", core: "two", config: map[string]string{"lane_build_kind": "codex"}, wantModel: "gpt-2-ja", wantHome: "two"},
		{name: "the whole sweep, and Core has a folder", core: "two", args: []string{}, config: map[string]string{"lane_build_kind": "codex"}, wantModel: "gpt-2-ja", wantHome: "two"},
		{name: "a role with a choice, and Core has a folder", core: "two", config: map[string]string{"lane_build_kind": "codex", "lane_build_config_dir": "ROOT/one"}, wantModel: "gpt-1-ja", wantHome: "one"},
		{name: "legacy transport", core: "two", legacy: true, config: map[string]string{"lane_build_kind": "codex", "lane_build_config_dir": "ROOT/one"}, wantModel: "gpt-4-ja", wantHome: "caller"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			root, bin := t.TempDir(), t.TempDir()
			home := filepath.Join(root, "home")
			env := fakeEnv(t, bin)
			for _, name := range []string{"HOME", "USERPROFILE"} {
				env[name] = home
			}
			env["XDG_CONFIG_HOME"], env["SOHO_LANES"], env["SOHO_TRANSPORT"] = filepath.Join(root, "xdg"), "on", "hc"
			env["CODEX_HOME"] = filepath.Join(root, "caller")
			if tc.legacy {
				env["SOHO_TRANSPORT"] = "herdr"
			}
			for folder, model := range map[string]string{"one": "gpt-1-ja", "two": "gpt-2-ja", filepath.Join("home", ".codex"): "gpt-3-ja", "caller": "gpt-4-ja"} {
				if err := os.MkdirAll(filepath.Join(root, folder), 0o700); err != nil {
					t.Fatal(err)
				}
				if err := os.WriteFile(filepath.Join(root, folder, "models_cache.json"), []byte(`{"models":[{"slug":"`+model+`"}]}`), 0o600); err != nil {
					t.Fatal(err)
				}
			}
			if _, err := fakecli.InstallWithOptions(t, bin, "codex", []fakecli.Rule{{Argv: []string{"exec"}, ArgvPrefix: true, Stdout: "ok\n"}}, fakecli.InstallOptions{CaptureEnv: []string{"CODEX_HOME"}}); err != nil {
				t.Fatal(err)
			}
			if tc.core != "" {
				answer := "soho-account-1\x00CODEX_HOME=" + filepath.Join(root, tc.core) + "\x00end\x00"
				if _, err := fakecli.Install(t, bin, "hc", []fakecli.Rule{{AnyArgs: true, Stdout: answer}}); err != nil {
					t.Fatal(err)
				}
			}
			ctx := &core.Config{Entries: map[string]core.ConfigEntry{
				"model_codex_worker": {Value: "ja", Source: "project"},
				"lane_build_roles":   {Value: "implementer", Source: "project"},
				"lane_review_roles":  {Value: "reviewer", Source: "project"},
				"lane_review_kind":   {Value: "claude", Source: "project"},
			}}
			for key, value := range tc.config {
				if len(value) > 5 && value[:5] == "ROOT/" {
					value = filepath.Join(root, value[5:])
				}
				ctx.Entries[key] = core.ConfigEntry{Value: value, Source: "project"}
			}
			args := tc.args
			if args == nil {
				args = []string{"--kind", "codex"}
			}
			old, out := platform.Stdout, &bytes.Buffer{}
			platform.Stdout = out
			defer func() { platform.Stdout = old }()
			CmdProbe(args, ctx, env, root)
			var result struct{ Probes []Probe }
			if err := json.Unmarshal(out.Bytes(), &result); err != nil {
				t.Fatal(err)
			}
			found := 0
			for _, probe := range result.Probes {
				if probe.Kind == "codex" {
					found++
					if probe.Model != tc.wantModel || probe.Status != "ready" {
						t.Errorf("probe=%+v, want the model %s", probe, tc.wantModel)
					}
				}
			}
			calls, err := fakecli.ReadCalls(filepath.Join(bin, "codex.calls.jsonl"))
			if err != nil {
				t.Fatal(err)
			}
			want := ""
			if tc.wantHome != "" {
				want = filepath.Join(root, tc.wantHome)
			}
			if found != 1 || len(calls) != 1 || calls[0].Env["CODEX_HOME"] != want {
				t.Fatalf("codex rows=%d calls=%+v, want one with CODEX_HOME=%q", found, calls, want)
			}
			asked, err := fakecli.ReadCalls(filepath.Join(bin, "hc.calls.jsonl"))
			if err != nil && !os.IsNotExist(err) {
				t.Fatal(err)
			}
			if want := map[bool]int{true: 1}[tc.core != "" && !tc.legacy && tc.wantHome == tc.core]; len(asked) != want {
				t.Errorf("Core was asked %d times, want %d", len(asked), want)
			}
			if bytes.Contains(out.Bytes(), []byte(root)) {
				t.Errorf("a folder is in the output: %s", out)
			}
		})
	}
}
