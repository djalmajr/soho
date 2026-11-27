package kinds

import (
	"errors"
	"os"
	"path/filepath"
	"reflect"
	"testing"

	"github.com/djalmajr/soho/internal/platform"
	"github.com/djalmajr/soho/internal/testutil/fakecli"
)

// ompFixture reads the verbatim captures of `omp models --json
// --no-extensions` from OMP 19.1.1 (verified/alpha.out, beta.out and
// missing.out in the read-only evidence directory).
func ompFixture(t *testing.T, name string) string {
	t.Helper()
	data, err := os.ReadFile(filepath.Join("testdata", name))
	if err != nil {
		t.Fatal(err)
	}
	return string(data)
}

func TestParseOMPModelsCapturedContract(t *testing.T) {
	alpha, err := ParseOMPModels(ompFixture(t, "omp-models-alpha.json"))
	if err != nil {
		t.Fatal(err)
	}
	wantAlpha := []OMPModel{
		{Provider: "fixture-alpha", ID: "inferred", Selector: "fixture-alpha/inferred", Reasoning: true, ReasoningKnown: true,
			ThinkingState: OMPThinkingReported, ThinkingLevels: []string{"minimal", "low", "medium", "high", "xhigh"}},
		{Provider: "fixture-alpha", ID: "ordinary", Selector: "fixture-alpha/ordinary", Reasoning: false, ReasoningKnown: true,
			ThinkingState: OMPThinkingUnsupported},
		{Provider: "fixture-alpha", ID: "shared", Selector: "fixture-alpha/shared", Reasoning: true, ReasoningKnown: true,
			ThinkingState: OMPThinkingReported, ThinkingLevels: []string{"low", "high"}},
	}
	if !reflect.DeepEqual(alpha, wantAlpha) {
		t.Fatalf("alpha = %#v, want %#v", alpha, wantAlpha)
	}
	beta, err := ParseOMPModels(ompFixture(t, "omp-models-beta.json"))
	if err != nil {
		t.Fatal(err)
	}
	wantBeta := []OMPModel{
		{Provider: "fixture-beta", ID: "shared", Selector: "fixture-beta/shared", Reasoning: true, ReasoningKnown: true,
			ThinkingState: OMPThinkingReported, ThinkingLevels: []string{"medium", "max"}},
	}
	if !reflect.DeepEqual(beta, wantBeta) {
		t.Fatalf("beta = %#v, want %#v", beta, wantBeta)
	}
	if _, err := ParseOMPModels(ompFixture(t, "omp-models-missing.json")); !errors.Is(err, errOMPNoModels) {
		t.Fatalf("missing fixture err = %v, want listed no models", err)
	}
	// The reported ladders stay discrete: [low, high] never becomes a
	// continuous ladder, and the same id under two providers stays distinct.
	if got := alpha[2].ThinkingLevels; !reflect.DeepEqual(got, []string{"low", "high"}) {
		t.Fatalf("alpha shared levels = %q, want the exact reported pair", got)
	}
	if alpha[2].Selector == beta[0].Selector || alpha[2].ID != beta[0].ID {
		t.Fatalf("provider-shared id collapsed: %q vs %q", alpha[2].Selector, beta[0].Selector)
	}
}

func TestParseOMPModelsTriStateAndIdentity(t *testing.T) {
	const doc = `{"models":[
{"provider":"fixture-alpha","kind":"chat","id":"shared","selector":"fixture-alpha/shared","reasoning":true,"thinking":["low","high"],"name":"secret-name","cost":{"input":9},"privateToken":"do-not-print"},
{"provider":"fixture-beta","kind":"chat","id":"shared","selector":"fixture-beta/shared","reasoning":true,"thinking":["medium","max"]},
{"provider":"team","kind":"chat","id":"custom/nested/model","selector":"team/custom/nested/model","reasoning":false,"thinking":null},
{"provider":"team","kind":"chat","id":"unreported","selector":"team/unreported"},
{"provider":"team","kind":"embedding","id":"embed","selector":"team/embed","reasoning":false,"thinking":["x"]}
]}`
	got, err := ParseOMPModels(doc)
	if err != nil {
		t.Fatal(err)
	}
	want := []OMPModel{
		{Provider: "fixture-alpha", ID: "shared", Selector: "fixture-alpha/shared", Reasoning: true, ReasoningKnown: true,
			ThinkingState: OMPThinkingReported, ThinkingLevels: []string{"low", "high"}},
		{Provider: "fixture-beta", ID: "shared", Selector: "fixture-beta/shared", Reasoning: true, ReasoningKnown: true,
			ThinkingState: OMPThinkingReported, ThinkingLevels: []string{"medium", "max"}},
		{Provider: "team", ID: "custom/nested/model", Selector: "team/custom/nested/model", Reasoning: false, ReasoningKnown: true,
			ThinkingState: OMPThinkingUnsupported},
		{Provider: "team", ID: "unreported", Selector: "team/unreported", ThinkingState: OMPThinkingUnknown},
	}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("models = %#v, want %#v", got, want)
	}
	if got[2].Selector != "team/custom/nested/model" {
		t.Fatalf("custom selector was coerced: %q", got[2].Selector)
	}
}

func TestParseOMPModelsMalformedRejectsWholeResponse(t *testing.T) {
	cases := []struct {
		name, in string
		want     error
	}{
		{"invalid JSON", `{`, errOMPMalformed},
		{"missing models", `{}`, errOMPMalformed},
		{"models null", `{"models":null}`, errOMPMalformed},
		{"models object", `{"models":{}}`, errOMPMalformed},
		{"trailing junk", `{"models":[]} trailing`, errOMPMalformed},
		{"empty", `{"models":[]}`, errOMPNoModels},
		{"missing selector", `{"models":[{"provider":"p","kind":"chat","id":"i"}]}`, errOMPMalformed},
		{"empty provider", `{"models":[{"provider":"","kind":"chat","id":"i","selector":"p/i"}]}`, errOMPMalformed},
		{"inconsistent selector", `{"models":[{"provider":"p","kind":"chat","id":"nested/i","selector":"other/nested/i"}]}`, errOMPMalformed},
		{"wrong thinking type", `{"models":[{"provider":"p","kind":"chat","id":"i","selector":"p/i","thinking":"high"}]}`, errOMPMalformed},
		{"wrong reasoning type", `{"models":[{"provider":"p","kind":"chat","id":"i","selector":"p/i","reasoning":"yes"}]}`, errOMPMalformed},
		{"only non-chat", `{"models":[{"provider":"p","kind":"embedding","id":"i","selector":"p/i"}]}`, errOMPNoModels},
		{"one bad entry rejects all", `{"models":[{"provider":"p","kind":"chat","id":"i","selector":"p/i"},{"provider":"p","kind":"chat","id":"j"}]}`, errOMPMalformed},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got, err := ParseOMPModels(tc.in)
			if !errors.Is(err, tc.want) || len(got) != 0 {
				t.Fatalf("models=%#v err=%v, want no models and %v", got, err, tc.want)
			}
		})
	}
}

func TestListOMPModelsExactArgsAndNoCache(t *testing.T) {
	env, bin := fakeEnv(t, map[string][]fakecli.Rule{"omp": {{Argv: []string{"models", "--json", "--no-extensions"}, Stdout: ompFixture(t, "omp-models-alpha.json")}}})
	before := modelTmpInventory(t, env.Get("TMPDIR"))
	models, err := ListOMPModels(env)
	if err != nil || len(models) != 3 || models[0].Selector != "fixture-alpha/inferred" {
		t.Fatalf("models=%#v err=%v", models, err)
	}
	calls, readErr := fakecli.ReadCallsForConfig(filepath.Join(bin, "omp.json"))
	if readErr != nil || len(calls) != 1 || !reflect.DeepEqual(calls[0].Argv, []string{"models", "--json", "--no-extensions"}) {
		t.Fatalf("calls=%+v err=%v, want one exact catalog call", calls, readErr)
	}
	if after := modelTmpInventory(t, env.Get("TMPDIR")); !reflect.DeepEqual(before, after) {
		t.Fatalf("listing changed the cache tree: before=%v after=%v", before, after)
	}
}

func TestListOMPModelsFailures(t *testing.T) {
	cases := []struct {
		name, reason, wantError string
		rule                    *fakecli.Rule
		missing, timeout        bool
	}{
		{name: "non-zero exit", reason: "failed (exit 7)", wantError: ompModelCommand + " failed (exit 7)",
			rule: &fakecli.Rule{Argv: []string{"models", "--json", "--no-extensions"}, Stdout: ompFixture(t, "omp-models-alpha.json"), Code: 7}},
		{name: "timeout", reason: "timed out", wantError: ompModelCommand + " timed out", timeout: true,
			rule: &fakecli.Rule{Argv: []string{"models", "--json", "--no-extensions"}, Stdout: ompFixture(t, "omp-models-alpha.json"), Delay: 1200}},
		{name: "missing executable", reason: "not found", wantError: ompModelCommand + " not found", missing: true},
		{name: "empty catalog", reason: "listed no models", wantError: ompModelCommand + " listed no models",
			rule: &fakecli.Rule{Argv: []string{"models", "--json", "--no-extensions"}, Stdout: ompFixture(t, "omp-models-missing.json")}},
		{name: "malformed catalog", reason: "malformed output", wantError: ompModelCommand + " malformed output",
			rule: &fakecli.Rule{Argv: []string{"models", "--json", "--no-extensions"}, Stdout: `{"models":[`}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			var env platform.Env
			if tc.missing {
				env, _ = fakeEnv(t, nil)
			} else {
				env, _ = fakeEnv(t, map[string][]fakecli.Rule{"omp": {*tc.rule}})
			}
			if tc.timeout {
				env["SOHO_MODELS_TIMEOUT"] = "0.02"
			}
			models, err := ListOMPModels(env)
			if len(models) != 0 || err == nil {
				t.Fatalf("models=%#v err=%v, want no models and an error", models, err)
			}
			failure, ok := err.(*ModelListError)
			if !ok || failure.Kind != "omp" || failure.Command != ompModelCommand || failure.Reason != tc.reason || failure.Error() != tc.wantError {
				t.Fatalf("err=%#v, want kind omp command %q reason %q message %q", err, ompModelCommand, tc.reason, tc.wantError)
			}
		})
	}
}

func TestListOMPModelsUnusableTimeoutKeepsTheFallback(t *testing.T) {
	saved := modelListFallbackMs
	modelListFallbackMs = 50
	t.Cleanup(func() { modelListFallbackMs = saved })
	for _, raw := range []string{"abc", "-1", "0", "0.0005"} {
		t.Run(raw, func(t *testing.T) {
			env, _ := fakeEnv(t, map[string][]fakecli.Rule{"omp": {{Argv: []string{"models", "--json", "--no-extensions"}, Stdout: ompFixture(t, "omp-models-alpha.json"), Delay: 1200}}})
			env["SOHO_MODELS_TIMEOUT"] = raw
			_, err := ListOMPModels(env)
			failure, ok := err.(*ModelListError)
			if !ok || failure.Reason != "timed out" {
				t.Fatalf("SOHO_MODELS_TIMEOUT=%s: err=%#v, want the fallback timeout to fire", raw, err)
			}
		})
	}
}

func TestResolveModelOMPNeverLists(t *testing.T) {
	env, bin := fakeEnv(t, map[string][]fakecli.Rule{"omp": {{Argv: []string{"models", "--json", "--no-extensions"}, Stdout: ompFixture(t, "omp-models-alpha.json")}}})
	cache := ModelsCacheFile("omp", env)
	if err := os.WriteFile(cache, []byte("fixture-alpha/cached\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	before := modelTmpInventory(t, env.Get("TMPDIR"))
	var warns []string
	got, err := ResolveModel("omp", "fixture-alpha/inferred", "high", env, func(m string) { warns = append(warns, m) })
	if err != nil || got != "fixture-alpha/inferred" || len(warns) != 0 {
		t.Fatalf("ResolveModel = %q err=%v warns=%v, want the spec unchanged", got, err, warns)
	}
	if ids := ModelIDs("omp", env); len(ids) != 0 {
		t.Fatalf("ModelIDs(omp) = %q, want no ids in resolution", ids)
	}
	calls, readErr := fakecli.ReadCallsForConfig(filepath.Join(bin, "omp.json"))
	if readErr != nil && !os.IsNotExist(readErr) {
		t.Fatalf("cannot read omp call log: %v", readErr)
	}
	if len(calls) != 0 {
		t.Fatalf("resolution called omp: calls=%+v", calls)
	}
	if after := modelTmpInventory(t, env.Get("TMPDIR")); !reflect.DeepEqual(before, after) {
		t.Fatalf("resolution changed the file tree: before=%v after=%v", before, after)
	}
}
