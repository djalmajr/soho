package cli

import (
	"bytes"
	"encoding/json"
	"github.com/djalmajr/soho/internal/core"
	"github.com/djalmajr/soho/internal/kinds"
	"github.com/djalmajr/soho/internal/platform"
	"github.com/djalmajr/soho/internal/testutil/fakecli"
	"os"
	"path/filepath"
	"reflect"
	"sort"
	"strings"
	"testing"
)

func commandFakeEnv(t *testing.T, rules map[string][]fakecli.Rule) platform.Env {
	t.Helper()
	bin := t.TempDir()
	for name, items := range rules {
		if _, err := fakecli.Install(t, bin, name, items); err != nil {
			t.Fatal(err)
		}
	}
	env := platform.Env{"PATH": bin, "HOME": t.TempDir(), "USERPROFILE": t.TempDir(), "TMPDIR": t.TempDir(), "SOHO_FAKECLI_CONFIG": bin, "SOHO_SKILL_DIR": t.TempDir()}
	env["GORACE"] = fakecli.RaceOptions(env.List())
	return env
}
func TestKindsCommands(t *testing.T) {
	t.Run("kinds table uses installed fake executables", func(t *testing.T) { // JS: "kinds CLI: table with fake CLIs on PATH (installed yes/no)"
		env := commandFakeEnv(t, map[string][]fakecli.Rule{"cursor-agent": nil, "grok": nil})
		old := platform.Stdout
		var out bytes.Buffer
		platform.Stdout = &out
		t.Cleanup(func() { platform.Stdout = old })
		kinds.CmdKinds(env, platform.Current())
		table := out.String()
		if !strings.Contains(table, "KIND     EXECUTABLE    FAMILY     EFFORT   INSTALLED") || !strings.Contains(table, "grok     grok          xai        xhigh") {
			t.Fatal(table)
		}
		// The retired kinds left the table with the catalog, even with
		// their executables installed: the offering only ever shows what
		// can be selected.
		for _, retired := range []string{"cursor", "gemini"} {
			if strings.Contains(table, retired) {
				t.Fatalf("the kinds table still lists the retired kind %s:\n%s", retired, table)
			}
		}
	})
	t.Run("models listing sorts CLI ids newest first", func(t *testing.T) { // JS: "cmd_models lists ids newest first"
		env := commandFakeEnv(t, map[string][]fakecli.Rule{"grok": {{Argv: []string{"models"}, Stdout: "grok-4.6 - old\ngrok-4.7 - new\n"}}})
		oldOut, oldErr := platform.Stdout, platform.Stderr
		var out, stderr bytes.Buffer
		platform.Stdout = &out
		platform.Stderr = &stderr
		t.Cleanup(func() { platform.Stdout = oldOut; platform.Stderr = oldErr })
		if code := cmdModels([]string{"grok"}, env); code != 0 || out.String() != "grok-4.7\ngrok-4.6\n" || stderr.Len() != 0 {
			t.Fatalf("code=%d out=%q err=%q", code, out.String(), stderr.String())
		}
	})
	t.Run("model command emits model family ceiling and translated args", func(t *testing.T) { // JS: "cmd_model JSON shape and args"
		env := commandFakeEnv(t, nil)
		oldOut, oldErr := platform.Stdout, platform.Stderr
		var out, stderr bytes.Buffer
		platform.Stdout = &out
		platform.Stderr = &stderr
		t.Cleanup(func() { platform.Stdout = oldOut; platform.Stderr = oldErr })
		if code := cmdModel([]string{"pi", "openai/gpt-5", "high"}, env); code != 0 {
			t.Fatalf("code %d", code)
		}
		for _, expected := range []string{`"model": "openai/gpt-5"`, `"family": "openai"`, `"effort_ceiling": "max"`, `"agent_args": "--model openai/gpt-5 --thinking high"`} {
			if !strings.Contains(out.String(), expected) {
				t.Fatalf("missing %s in %s", expected, out.String())
			}
		}
	})
	t.Run("model usage errors return the original status and stderr", func(t *testing.T) { // JS: "model usage errors (missing kind/spec) are rc 1"
		oldErr := platform.Stderr
		var stderr bytes.Buffer
		platform.Stderr = &stderr
		t.Cleanup(func() { platform.Stderr = oldErr })
		if code := cmdModel(nil, nil); code != 1 || stderr.String() != "soho: 1: kind\n" {
			t.Fatalf("code=%d stderr=%q", code, stderr.String())
		}
	})
	t.Run("model with a kind but no spec exits 1 with an empty stdout and the spec diagnostic", func(t *testing.T) {
		env, cwd := commandFixture(t)
		code, out, stderr := runIn(t, []string{"model", "grok"}, env, cwd)
		if code != 1 || out != "" || stderr != "soho: 2: spec\n" {
			t.Fatalf("code=%d stdout=%q stderr=%q; want 1, empty stdout and the spec diagnostic", code, out, stderr)
		}
	})
	t.Run("other kinds keep their current listing options", func(t *testing.T) {
		env := commandFakeEnv(t, map[string][]fakecli.Rule{"grok": {{Argv: []string{"models"}, Stdout: "grok-4.6 - old\ngrok-4.7 - new\n"}}})
		code, out, stderr := runModelsForTest(t, env, "grok")
		if code != 0 || out != "grok-4.7\ngrok-4.6\n" || stderr != "" {
			t.Fatalf("code=%d out=%q err=%q", code, out, stderr)
		}
		// An option that is not the omp --json flag stays ignored for other kinds.
		oldOut, oldErr := platform.Stdout, platform.Stderr
		var extraOut, extraErr bytes.Buffer
		platform.Stdout, platform.Stderr = &extraOut, &extraErr
		t.Cleanup(func() { platform.Stdout, platform.Stderr = oldOut, oldErr })
		if code := cmdModels([]string{"grok", "--json"}, env); code != 0 || extraOut.String() != out || extraErr.Len() != 0 {
			t.Fatalf("extra args: code=%d out=%q err=%q", code, extraOut.String(), extraErr.String())
		}
	})
	t.Run("env reports versions installed kinds runtime and effective config", func(t *testing.T) { // JS: "env: lines in the bash order (version, herdr, os, runtime, kinds, config)"
		env := commandFakeEnv(t, map[string][]fakecli.Rule{"git": {{Argv: []string{"-C", filepath.Join(os.TempDir(), "skill"), "log", "-1", "--format=%h %cs"}, Stdout: "abc1234 2026-09-24\n"}}, "herdr": {{Argv: []string{"--version"}, Stdout: "herdr 1.0\n"}}, "grok": {{Argv: []string{"--version"}, Stdout: "Grok 4\nbuild\n"}}})
		// Control SkillDir separately for the git argv contract.
		skill := filepath.Join(os.TempDir(), "skill")
		env["SOHO_SKILL_DIR"] = skill
		oldOut := platform.Stdout
		var out bytes.Buffer
		platform.Stdout = &out
		t.Cleanup(func() { platform.Stdout = oldOut })
		cmdEnv(&core.Config{Entries: map[string]core.ConfigEntry{}}, env, t.TempDir())
		for _, line := range []string{"soho: abc1234 2026-09-24", "herdr: herdr 1.0", "kind grok: Grok 4", "runtime: go ", "config: layout=split reuse_workers=on approvals=auto"} {
			if !strings.Contains(out.String(), line) {
				t.Fatalf("missing %q in %s", line, out.String())
			}
		}
	})
}

// ompCLIFixture carries both provider ladders, a non-reasoning model, an
// absent thinking field, a custom name with slashes and a non-chat entry.
// The unrelated fields must never reach either output.
const ompCLIFixture = `{"models":[
{"provider":"fixture-alpha","kind":"chat","id":"inferred","selector":"fixture-alpha/inferred","reasoning":true,"thinking":["minimal","low","medium","high","xhigh"],"name":"secret-name","cost":{"input":9}},
{"provider":"fixture-alpha","kind":"chat","id":"ordinary","selector":"fixture-alpha/ordinary","reasoning":false,"thinking":null},
{"provider":"fixture-alpha","kind":"chat","id":"shared","selector":"fixture-alpha/shared","reasoning":true,"thinking":["low","high"]},
{"provider":"fixture-beta","kind":"chat","id":"shared","selector":"fixture-beta/shared","reasoning":true,"thinking":["medium","max"]},
{"provider":"team","kind":"chat","id":"custom/nested/model","selector":"team/custom/nested/model","reasoning":false},
{"provider":"team","kind":"embedding","id":"embed","selector":"team/embed"}
]}`

func runOMPModelsForTest(t *testing.T, env platform.Env, opts ...string) (int, string, string) {
	t.Helper()
	argv := append([]string{"omp"}, opts...)
	oldOut, oldErr := platform.Stdout, platform.Stderr
	var out, stderr bytes.Buffer
	platform.Stdout, platform.Stderr = &out, &stderr
	t.Cleanup(func() { platform.Stdout, platform.Stderr = oldOut, oldErr })
	return cmdModels(argv, env), out.String(), stderr.String()
}

func TestModelsOMPDefaultListsChatSelectors(t *testing.T) {
	env := commandFakeEnv(t, map[string][]fakecli.Rule{"omp": {{Argv: []string{"models", "--json", "--no-extensions"}, Stdout: ompCLIFixture}}})
	code, out, stderr := runOMPModelsForTest(t, env)
	if code != 0 || stderr != "" {
		t.Fatalf("code=%d stderr=%q", code, stderr)
	}
	want := "fixture-alpha/inferred\nfixture-alpha/ordinary\nfixture-alpha/shared\nfixture-beta/shared\nteam/custom/nested/model\n"
	if out != want {
		t.Fatalf("stdout=%q, want %q", out, want)
	}
	calls, readErr := fakecli.ReadCallsForConfig(filepath.Join(env.Get("SOHO_FAKECLI_CONFIG"), "omp.json"))
	if readErr != nil || len(calls) != 1 || !reflect.DeepEqual(calls[0].Argv, []string{"models", "--json", "--no-extensions"}) {
		t.Fatalf("calls=%+v err=%v, want one exact catalog call", calls, readErr)
	}
}

func TestModelsOMPJSONShapeAndOmissionSemantics(t *testing.T) {
	env := commandFakeEnv(t, map[string][]fakecli.Rule{"omp": {{Argv: []string{"models", "--json", "--no-extensions"}, Stdout: ompCLIFixture}}})
	code, out, stderr := runOMPModelsForTest(t, env, "--json")
	if code != 0 || stderr != "" {
		t.Fatalf("code=%d stderr=%q", code, stderr)
	}
	var doc map[string]json.RawMessage
	if err := json.Unmarshal([]byte(out), &doc); err != nil || len(doc) != 1 || string(doc["models"]) == "" {
		t.Fatalf("top-level JSON=%q err=%v, want only models", out, err)
	}
	var models []map[string]json.RawMessage
	if err := json.Unmarshal(doc["models"], &models); err != nil || len(models) != 5 {
		t.Fatalf("models JSON=%q err=%v, want five chat models", doc["models"], err)
	}
	wantKeys := [][]string{
		{"id", "provider", "reasoning", "selector", "thinking"},
		{"id", "provider", "reasoning", "selector", "thinking"},
		{"id", "provider", "reasoning", "selector", "thinking"},
		{"id", "provider", "reasoning", "selector", "thinking"},
		{"id", "provider", "reasoning", "selector"},
	}
	for i, model := range models {
		var keys []string
		for key := range model {
			keys = append(keys, key)
		}
		sort.Strings(keys)
		if !reflect.DeepEqual(keys, wantKeys[i]) {
			t.Fatalf("model %d keys=%v, want %v (raw %s)", i, keys, wantKeys[i], out)
		}
	}
	// Exact reported ladders, explicit null and absent metadata stay distinct.
	for _, expected := range []string{
		`"thinking": [
        "minimal",
        "low",
        "medium",
        "high",
        "xhigh"
      ]`,
		`"thinking": null`,
		`"thinking": [
        "low",
        "high"
      ]`,
		`"thinking": [
        "medium",
        "max"
      ]`,
	} {
		if !strings.Contains(out, expected) {
			t.Fatalf("missing %q in %s", expected, out)
		}
	}
	for _, forbidden := range []string{"secret-name", "contextWindow", "cost", "embedding", "privateToken"} {
		if strings.Contains(out, forbidden) {
			t.Fatalf("unrelated metadata %q leaked into %s", forbidden, out)
		}
	}
	// The shared id stays two distinct entries because identity is the native
	// selector, and a custom selector is printed verbatim.
	if strings.Count(out, `"id": "shared"`) != 2 || !strings.Contains(out, `"selector": "team/custom/nested/model"`) {
		t.Fatalf("identity was coerced: %s", out)
	}
}

func TestModelsOMPJSONUsesCapturedFixtures(t *testing.T) {
	for _, name := range []string{"omp-models-alpha.json", "omp-models-beta.json"} {
		t.Run(name, func(t *testing.T) {
			env := commandFakeEnv(t, map[string][]fakecli.Rule{"omp": {{Argv: []string{"models", "--json", "--no-extensions"}, Stdout: modelsFixture(t, name)}}})
			code, out, stderr := runOMPModelsForTest(t, env, "--json")
			if code != 0 || stderr != "" {
				t.Fatalf("code=%d stderr=%q", code, stderr)
			}
			if !strings.Contains(out, `"selector": "fixture-alpha/shared"`) && !strings.Contains(out, `"selector": "fixture-beta/shared"`) {
				t.Fatalf("captured selector missing: %s", out)
			}
		})
	}
}

func TestModelsOMPFailuresAreValueFree(t *testing.T) {
	const hostile = "secret=SUPERSECRET\n/Users/private/trace\n"
	cases := []struct {
		name, wantLine string
		rule           *fakecli.Rule
		missing, to    bool
	}{
		{name: "non-zero exit", wantLine: "soho: models: omp: omp models --json --no-extensions failed (exit 7)",
			rule: &fakecli.Rule{Argv: []string{"models", "--json", "--no-extensions"}, Stdout: ompCLIFixture, Stderr: hostile, Code: 7}},
		{name: "timeout", wantLine: "soho: models: omp: omp models --json --no-extensions timed out", to: true,
			rule: &fakecli.Rule{Argv: []string{"models", "--json", "--no-extensions"}, Stdout: ompCLIFixture, Stderr: hostile, Delay: 1200}},
		{name: "missing executable", wantLine: "soho: models: omp: omp models --json --no-extensions not found", missing: true},
		{name: "empty catalog", wantLine: "soho: models: omp: omp models --json --no-extensions listed no models",
			rule: &fakecli.Rule{Argv: []string{"models", "--json", "--no-extensions"}, Stdout: `{"models":[]}`, Stderr: hostile}},
		{name: "malformed catalog", wantLine: "soho: models: omp: omp models --json --no-extensions malformed output",
			rule: &fakecli.Rule{Argv: []string{"models", "--json", "--no-extensions"}, Stdout: `{"models":[`, Stderr: hostile}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			var env platform.Env
			if tc.missing {
				env = commandFakeEnv(t, nil)
			} else {
				env = commandFakeEnv(t, map[string][]fakecli.Rule{"omp": {*tc.rule}})
			}
			if tc.to {
				env["SOHO_MODELS_TIMEOUT"] = "0.02"
			}
			code, out, stderr := runOMPModelsForTest(t, env)
			if code != 1 || out != "" || stderr != tc.wantLine+"\n" {
				t.Fatalf("code=%d stdout=%q stderr=%q, want 1, empty stdout and %q", code, out, stderr, tc.wantLine+"\n")
			}
			if strings.Contains(stderr, "SUPERSECRET") || strings.Contains(stderr, "/Users/private") {
				t.Fatalf("raw native stderr leaked: %q", stderr)
			}
		})
	}
}

func TestModelsOMPUsageRejectsUnknownOptions(t *testing.T) {
	for _, opts := range [][]string{{"--nope"}, {"--json", "--json"}} {
		env := commandFakeEnv(t, map[string][]fakecli.Rule{"omp": {{Argv: []string{"models", "--json", "--no-extensions"}, Stdout: ompCLIFixture}}})
		code, out, stderr := runOMPModelsForTest(t, env, opts...)
		if code != 2 || out != "" || stderr != "soho: models: omp: usage: soho models omp [--json]\n" {
			t.Fatalf("opts=%v code=%d stdout=%q stderr=%q", opts, code, out, stderr)
		}
		calls, readErr := fakecli.ReadCallsForConfig(filepath.Join(env.Get("SOHO_FAKECLI_CONFIG"), "omp.json"))
		if readErr != nil && !os.IsNotExist(readErr) {
			t.Fatalf("cannot read omp call log: %v", readErr)
		}
		if len(calls) != 0 {
			t.Fatalf("usage error called omp: %+v", calls)
		}
	}
}

func TestModelOMPResolutionNeverLists(t *testing.T) {
	env := commandFakeEnv(t, map[string][]fakecli.Rule{"omp": {{Argv: []string{"models", "--json", "--no-extensions"}, Stdout: ompCLIFixture}}})
	before := modelsTmpInventory(t, env.Get("TMPDIR"))
	oldOut, oldErr := platform.Stdout, platform.Stderr
	var out, stderr bytes.Buffer
	platform.Stdout, platform.Stderr = &out, &stderr
	t.Cleanup(func() { platform.Stdout, platform.Stderr = oldOut, oldErr })
	if code := cmdModel([]string{"omp", "team/custom/nested/model", "high"}, env); code != 0 || stderr.String() != "" {
		t.Fatalf("code=%d stdout=%q stderr=%q", code, out.String(), stderr.String())
	}
	if !strings.Contains(out.String(), `"model": "team/custom/nested/model"`) {
		t.Fatalf("spec was coerced: %s", out.String())
	}
	calls, readErr := fakecli.ReadCallsForConfig(filepath.Join(env.Get("SOHO_FAKECLI_CONFIG"), "omp.json"))
	if readErr != nil && !os.IsNotExist(readErr) {
		t.Fatalf("cannot read omp call log: %v", readErr)
	}
	if len(calls) != 0 {
		t.Fatalf("cmdModel called omp: %+v", calls)
	}
	if after := modelsTmpInventory(t, env.Get("TMPDIR")); !reflect.DeepEqual(before, after) {
		t.Fatalf("cmdModel changed the file tree: before=%v after=%v", before, after)
	}
}

// The model inspection refuses a retired kind before its CLI is invoked:
// the retired kind's own executable is never run for a model list, and the
// resolver never runs for a retired selector.
func TestModelsAndModelRefuseRetiredKinds(t *testing.T) {
	env := commandFakeEnv(t, map[string][]fakecli.Rule{"cursor-agent": nil, "gemini": nil, "grok": nil})
	oldOut, oldErr := platform.Stdout, platform.Stderr
	var out, errOut strings.Builder
	platform.Stdout, platform.Stderr = &out, &errOut
	t.Cleanup(func() { platform.Stdout, platform.Stderr = oldOut, oldErr })
	for _, retired := range []string{"cursor", "gemini"} {
		out.Reset()
		errOut.Reset()
		if code := cmdModels([]string{retired}, env); code != 2 || !strings.Contains(errOut.String(), "soho: models: worker kind '"+retired+"' is retired") {
			t.Fatalf("models %s: exit=%d stderr=%q", retired, code, errOut.String())
		}
		out.Reset()
		errOut.Reset()
		if code := cmdModel([]string{retired, "x"}, env); code != 2 || !strings.Contains(errOut.String(), "soho: model: worker kind '"+retired+"' is retired") {
			t.Fatalf("model %s: exit=%d stderr=%q", retired, code, errOut.String())
		}
	}
	// Control: an active kind's listing runs normally (the fake grok lists
	// no models, which is the empty success).
	out.Reset()
	errOut.Reset()
	if code := cmdModels([]string{"grok"}, env); code != 0 {
		t.Fatalf("models grok: exit=%d stderr=%q", code, errOut.String())
	}
}
