package doctor

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/djalmajr/soho/internal/core"
	"github.com/djalmajr/soho/internal/platform"
	"github.com/djalmajr/soho/internal/testutil/fakecli"
)

// fxAuthFixture builds the env for doctorFxAuth: a fake fx in bin with the
// given rules answers 'fx status --json'. transport is the config value
// ("" leaves the key absent, the legacy default).
func fxAuthFixture(t *testing.T, transport string, rules []fakecli.Rule) (platform.Env, *core.Config, string) {
	t.Helper()
	root := t.TempDir()
	bin := filepath.Join(root, "bin")
	if err := os.MkdirAll(bin, 0o700); err != nil {
		t.Fatal(err)
	}
	if _, err := fakecli.Install(t, bin, "fx", rules); err != nil {
		t.Fatal(err)
	}
	env := platform.Env{
		"HOME":                root,
		"USERPROFILE":         root,
		"PATH":                bin,
		"SOHO_DIR":            filepath.Join(root, "state"),
		"SOHO_FAKECLI_CONFIG": bin,
		"XDG_CONFIG_HOME":     filepath.Join(root, "xdg"),
		"XDG_DATA_HOME":       filepath.Join(root, "data"),
		"XDG_STATE_HOME":      filepath.Join(root, "state"),
		"XDG_RUNTIME_DIR":     filepath.Join(root, "runtime"),
	}
	entries := map[string]core.ConfigEntry{}
	if transport != "" {
		entries["transport"] = core.ConfigEntry{Value: transport}
	}
	return env, &core.Config{Entries: entries}, root
}

func fxAuthRun(env platform.Env, ctx *core.Config, used []string) string {
	var out strings.Builder
	s := &Say{Out: &out}
	doctorFxAuth(ctx, env, env.Get("HOME"), used, s)
	return out.String()
}

func fxAuthCalls(t *testing.T, root string) int {
	t.Helper()
	calls, err := fakecli.ReadCalls(filepath.Join(root, "bin", "fx.calls.jsonl"))
	if err != nil {
		if os.IsNotExist(err) {
			return 0
		}
		t.Fatalf("read fx calls: %v", err)
	}
	return len(calls)
}

func fxStatusRule(stdout string) []fakecli.Rule {
	return []fakecli.Rule{{Argv: []string{"status", "--json"}, Stdout: stdout}}
}

// TestDoctorFxAuthMissingWarns: E1 — "auth":"missing" prints the
// missing-credential warning, exactly once.
func TestDoctorFxAuthMissingWarns(t *testing.T) {
	env, ctx, root := fxAuthFixture(t, "hc", fxStatusRule(`{"auth":"missing"}`+"\n"))
	out := fxAuthRun(env, ctx, []string{"fx"})
	want := "warn   fx has no gateway credential: run fx login (fx login vercel --api-key for an API key) so fx workers can authenticate\n"
	if out != want {
		t.Fatalf("output = %q,\nwant        %q", out, want)
	}
	if n := fxAuthCalls(t, root); n != 1 {
		t.Fatalf("fx calls = %d, want 1", n)
	}
}

// TestDoctorFxAuthEnvVarWarnsOnlyOnHc: E2 — an env-named auth source warns
// on the hc transport (naming the variable fx reports) and stays silent on
// the legacy transport.
func TestDoctorFxAuthEnvVarWarnsOnlyOnHc(t *testing.T) {
	t.Run("hc warns naming the variable", func(t *testing.T) {
		env, ctx, root := fxAuthFixture(t, "hc", fxStatusRule(`{"auth":"AI_GATEWAY_API_KEY"}`+"\n"))
		out := fxAuthRun(env, ctx, []string{"fx"})
		want := "warn   fx authenticates through AI_GATEWAY_API_KEY from this shell; native Core workers start with the Herdr Core environment and may not see it: run fx login so the credential is stored for fx\n"
		if out != want {
			t.Fatalf("output = %q,\nwant        %q", out, want)
		}
		if n := fxAuthCalls(t, root); n != 1 {
			t.Fatalf("fx calls = %d, want 1", n)
		}
	})
	t.Run("legacy transport silent", func(t *testing.T) {
		for _, transport := range []string{"", "herdr"} {
			env, ctx, root := fxAuthFixture(t, transport, fxStatusRule(`{"auth":"AI_GATEWAY_API_KEY"}`+"\n"))
			out := fxAuthRun(env, ctx, []string{"fx"})
			if out != "" {
				t.Fatalf("transport %q: output = %q, want silent", transport, out)
			}
			if n := fxAuthCalls(t, root); n != 1 {
				t.Fatalf("transport %q: fx calls = %d, want 1 (status still runs; only the warning is transport-gated)", transport, n)
			}
		}
	})
}

// TestDoctorFxAuthStoredSourceSilent: E3 (first half) — a stored credential
// source is not an env var and not missing, so no warning on either
// transport.
func TestDoctorFxAuthStoredSourceSilent(t *testing.T) {
	for _, transport := range []string{"hc", ""} {
		env, ctx, _ := fxAuthFixture(t, transport, fxStatusRule(`{"auth":"vercel"}`+"\n"))
		if out := fxAuthRun(env, ctx, []string{"fx"}); out != "" {
			t.Fatalf("transport %q: output = %q, want silent", transport, out)
		}
	}
}

// TestDoctorFxAuthFailureAdvisory: E3 (second half) — a non-zero exit adds
// one advisory line and no auth warning, and leaks neither stderr nor
// stdout values.
func TestDoctorFxAuthFailureAdvisory(t *testing.T) {
	env, ctx, _ := fxAuthFixture(t, "hc", []fakecli.Rule{{
		Argv:   []string{"status", "--json"},
		Code:   3,
		Stdout: `{"auth":"missing"}` + "\n",
		Stderr: "secret-value-from-stderr\n",
	}})
	out := fxAuthRun(env, ctx, []string{"fx"})
	want := "warn   fx status failed: exit 3\n"
	if out != want {
		t.Fatalf("output = %q,\nwant        %q", out, want)
	}
	if strings.Contains(out, "secret-value") || strings.Contains(out, "missing") || strings.Contains(out, "gateway credential") {
		t.Fatalf("advisory leaked run output: %q", out)
	}
}

// TestDoctorFxAuthInvalidJSONAdvisory: invalid JSON is a failed run — one
// advisory line, no auth warning, no output values.
func TestDoctorFxAuthInvalidJSONAdvisory(t *testing.T) {
	env, ctx, _ := fxAuthFixture(t, "hc", fxStatusRule("not json secret-value\n"))
	out := fxAuthRun(env, ctx, []string{"fx"})
	want := "warn   fx status failed: invalid JSON\n"
	if out != want {
		t.Fatalf("output = %q,\nwant        %q", out, want)
	}
}

// TestDoctorFxAuthNotUsedNeverRuns: E4 — when fx is not a used kind,
// 'fx status' is never run.
func TestDoctorFxAuthNotUsedNeverRuns(t *testing.T) {
	env, ctx, root := fxAuthFixture(t, "hc", fxStatusRule(`{"auth":"missing"}`+"\n"))
	if out := fxAuthRun(env, ctx, []string{"pi", "claude"}); out != "" {
		t.Fatalf("output = %q, want silent", out)
	}
	if n := fxAuthCalls(t, root); n != 0 {
		t.Fatalf("fx calls = %d, want 0 when fx is not a used kind", n)
	}
}

// TestDoctorFxAuthMissingExecutableSilent: without fx on PATH the check
// stays silent (the kinds-in-use line owns the missing-executable warning).
func TestDoctorFxAuthMissingExecutableSilent(t *testing.T) {
	root := t.TempDir()
	bin := filepath.Join(root, "bin")
	if err := os.MkdirAll(bin, 0o700); err != nil {
		t.Fatal(err)
	}
	env := platform.Env{"HOME": root, "USERPROFILE": root, "PATH": bin}
	ctx := &core.Config{Entries: map[string]core.ConfigEntry{"transport": {Value: "hc"}}}
	if out := fxAuthRun(env, ctx, []string{"fx"}); out != "" {
		t.Fatalf("output = %q, want silent without the executable", out)
	}
}

// TestDoctorFxAccountOfTheWorker: 'fx status' runs in the account of the
// workers, once for each, and never in the caller's when no worker uses it.
func TestDoctorFxAccountOfTheWorker(t *testing.T) {
	const missing = "fx has no gateway credential"
	for _, tc := range []struct {
		name  string
		set   map[string]string
		homes []string // the FX_HOME of each run
		about string
	}{
		{"only the caller has the variable", nil, []string{""}, missing + " (the default account): run"},
		{"worker.env chooses", map[string]string{"worker_env_FX_HOME": "/sent"}, []string{"/sent"}, missing + " (the account in worker.env.FX_HOME): run"},
		{"two roles, one account", map[string]string{"worker_env_FX_HOME": "/sent", "lane_build_kind": "fx", "lane_build_roles": "implementer", "lane_review_kind": "fx", "lane_review_roles": "reviewer"}, []string{"/sent"}, missing + " (the account in worker.env.FX_HOME): run"},
		{"login shell: either one", map[string]string{"login_shell": "on", "lane_build_kind": "fx", "lane_build_roles": "implementer"}, []string{"/caller", ""}, missing + " (the account in FX_HOME of this shell): run"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			env, ctx, root := fxAuthFixture(t, "hc", fxStatusRule(`{"auth":"missing"}`+"\n"))
			bin := filepath.Join(root, "bin2")
			env["PATH"], env["SOHO_FAKECLI_CONFIG"] = bin, bin
			if _, err := fakecli.InstallWithOptions(t, bin, "fx", fxStatusRule(`{"auth":"missing"}`+"\n"), fakecli.InstallOptions{CaptureEnv: []string{"FX_HOME"}}); err != nil {
				t.Fatal(err)
			}
			env["FX_HOME"], env["SOHO_LANES"] = "/caller", "on"
			for key, value := range tc.set {
				ctx.Entries[key] = core.ConfigEntry{Value: value, Source: "project"}
			}
			out := fxAuthRun(env, ctx, []string{"fx"})
			calls, err := fakecli.ReadCalls(filepath.Join(bin, "fx.calls.jsonl"))
			if err != nil {
				t.Fatal(err)
			}
			var homes []string
			for _, call := range calls {
				homes = append(homes, call.Env["FX_HOME"])
			}
			if strings.Join(homes, "|") != strings.Join(tc.homes, "|") || len(homes) != len(tc.homes) {
				t.Errorf("fx status ran with FX_HOME=%q, want %q", homes, tc.homes)
			}
			if countLines(out, missing) != len(tc.homes) || countLines(out, tc.about) != 1 || strings.Contains(out, "/sent") || strings.Contains(out, "/caller") {
				t.Errorf("output: %s", out)
			}
		})
	}
}
