package kinds

import (
	"os"
	"path/filepath"
	"reflect"
	"testing"

	"github.com/djalmajr/soho/internal/testutil/fakecli"
)

func TestListModelsFxFromFixture(t *testing.T) {
	env, bin := fakeEnv(t, map[string][]fakecli.Rule{
		"fx": {{Argv: []string{"models", "--json"}, Stdout: modelFixture(t, "fx-models.json")}},
	})
	before := modelTmpInventory(t, env.Get("TMPDIR"))
	ids, err := ListModels("fx", env)
	if err != nil {
		t.Fatal(err)
	}
	want := []string{"meta/muse-ember-1.1", "anthropic/claude-sonnet-5.5", "openai/gpt-example"}
	if !reflect.DeepEqual(ids, want) {
		t.Fatalf("ids = %q, want fx order %q", ids, want)
	}
	calls, readErr := fakecli.ReadCallsForConfig(filepath.Join(bin, "fx.json"))
	if readErr != nil || len(calls) != 1 || !reflect.DeepEqual(calls[0].Argv, []string{"models", "--json"}) {
		t.Fatalf("calls = %+v err = %v, want one call with %q", calls, readErr, []string{"models", "--json"})
	}
	if _, statErr := os.Stat(ModelsCacheFile("fx", env)); !os.IsNotExist(statErr) {
		t.Fatalf("explicit listing created a cache: %v", statErr)
	}
	if after := modelTmpInventory(t, env.Get("TMPDIR")); !reflect.DeepEqual(before, after) {
		t.Fatalf("listing changed the cache tree: before=%v after=%v", before, after)
	}
}

func TestListModelsFxFailures(t *testing.T) {
	cases := []struct {
		name, reason, wantError, stdout string
		code                            int
	}{
		{
			name: "non-zero exit", reason: "failed (exit 7)", wantError: "fx models --json failed (exit 7)",
			stdout: modelFixture(t, "fx-models.json"), code: 7,
		},
		{
			name: "missing ids", reason: "malformed output", wantError: "fx models --json malformed output",
			stdout: `{"kind":"models","count":0,"shown_count":0,"more_count":0,"private_models_hidden":false}`,
		},
		{
			name: "invalid JSON", reason: "malformed output", wantError: "fx models --json malformed output",
			stdout: `{"ids":[`,
		},
		{
			name: "ids null", reason: "malformed output", wantError: "fx models --json malformed output",
			stdout: `{"kind":"models","ids":null}`,
		},
		{
			name: "ids wrong type", reason: "malformed output", wantError: "fx models --json malformed output",
			stdout: `{"kind":"models","ids":"meta/muse-ember-1.1"}`,
		},
		{
			name: "empty ids", reason: "listed no models", wantError: "fx models --json listed no models",
			stdout: `{"kind":"models","count":0,"ids":[]}`,
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			env, _ := fakeEnv(t, map[string][]fakecli.Rule{
				"fx": {{Argv: []string{"models", "--json"}, Stdout: tc.stdout, Code: tc.code}},
			})
			ids, err := ListModels("fx", env)
			if len(ids) != 0 || err == nil {
				t.Fatalf("ids=%q err=%v, want no ids and an error", ids, err)
			}
			failure, ok := err.(*ModelListError)
			if !ok || failure.Kind != "fx" || failure.Command != "fx models --json" || failure.Reason != tc.reason || failure.Error() != tc.wantError {
				t.Fatalf("err = %#v, want kind fx command %q reason %q message %q", err, "fx models --json", tc.reason, tc.wantError)
			}
			if _, statErr := os.Stat(ModelsCacheFile("fx", env)); !os.IsNotExist(statErr) {
				t.Fatalf("failed listing wrote a cache: %v", statErr)
			}
		})
	}
}

func TestResolveModelFxPassThroughRunsNoCLI(t *testing.T) {
	env, bin := fakeEnv(t, map[string][]fakecli.Rule{
		"fx": {{Argv: []string{"models", "--json"}, Stdout: modelFixture(t, "fx-models.json")}},
	})
	cache := ModelsCacheFile("fx", env)
	if err := os.WriteFile(cache, []byte("meta/cached-model\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	before := modelTmpInventory(t, env.Get("TMPDIR"))
	var warns []string
	got, err := ResolveModel("fx", "meta/muse-ember-1.1", "", env, func(m string) { warns = append(warns, m) })
	if err != nil || got != "meta/muse-ember-1.1" || len(warns) != 0 {
		t.Fatalf("ResolveModel(fx) = %q err=%v warns=%v, want the spec unchanged", got, err, warns)
	}
	if ids := ModelIDs("fx", env); len(ids) != 0 {
		t.Fatalf("ModelIDs(fx) = %q, want no ids in resolution", ids)
	}
	calls, readErr := fakecli.ReadCallsForConfig(filepath.Join(bin, "fx.json"))
	if readErr != nil && !os.IsNotExist(readErr) {
		t.Fatalf("cannot read fx call log: %v", readErr)
	}
	if len(calls) != 0 {
		t.Fatalf("resolution called fx: calls=%+v", calls)
	}
	if after := modelTmpInventory(t, env.Get("TMPDIR")); !reflect.DeepEqual(before, after) {
		t.Fatalf("resolution changed the file tree: before=%v after=%v", before, after)
	}
}
