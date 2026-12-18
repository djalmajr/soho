package kinds

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/djalmajr/soho/internal/platform"
)

// soh779Models writes a models.json under a fresh fixture home and returns
// the environment that reads it.
func soh779Models(t *testing.T, body string) platform.Env {
	t.Helper()
	home := t.TempDir()
	file := filepath.Join(home, ".pi", "agent", "models.json")
	if body != "" {
		if err := os.MkdirAll(filepath.Dir(file), 0700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(file, []byte(body), 0600); err != nil {
			t.Fatal(err)
		}
	}
	return platform.Env{"HOME": home, "USERPROFILE": home}
}

// TestSoh779PiOwnModelDeclaration reads the models.json declaration of a
// resolved model: the provider decides whether the model is checked at all
// (an own provider is a provider whose models is a present JSON array, exactly
// as PiOwnModelsWithConfig defines it), the models list whether the id is
// listed, and the listed entries decide reasoning and the thinking ceiling.
// Malformed and unknown shapes keep today's behavior (Known=false), never a
// warning.
func TestSoh779PiOwnModelDeclaration(t *testing.T) {
	const listed = `{"providers":{"vendor":{"apiKey":"$KEY","models":[{"id":"m","thinkingLevelMap":{"low":"low","max":"max"}}]}}}`
	const noReasoning = `{"providers":{"vendor":{"apiKey":"$KEY","models":[{"id":"m"}]}}}`
	for _, tc := range []struct {
		name, body, model string
		wantKnown         bool
		wantListed        bool
		wantReasoning     bool
		wantMaxEffort     string
	}{
		{name: "provider not declared is built in", body: listed, model: "other/m", wantKnown: false},
		{name: "no models.json", body: "", model: "vendor/m", wantKnown: false},
		{name: "malformed models.json", body: `{not json`, model: "vendor/m", wantKnown: false},
		{name: "no providers section", body: `{}`, model: "vendor/m", wantKnown: false},
		{name: "provider without models key is not own", body: `{"providers":{"vendor":{"apiKey":"$KEY"}}}`, model: "vendor/m", wantKnown: false},
		{name: "provider with only baseUrl is not own", body: `{"providers":{"anthropic":{"baseUrl":"http://proxy"}}}`, model: "anthropic/claude-x", wantKnown: false},
		{name: "provider with only modelOverrides is not own", body: `{"providers":{"vendor":{"modelOverrides":{}}}}`, model: "vendor/m", wantKnown: false},
		{name: "models null is not an array", body: `{"providers":{"vendor":{"models":null}}}`, model: "vendor/m", wantKnown: false},
		{name: "models list is not an array", body: `{"providers":{"vendor":{"models":{}}}}`, model: "vendor/m", wantKnown: false},
		{name: "provider null", body: `{"providers":{"vendor":null}}`, model: "vendor/m", wantKnown: false},
		{name: "provider not an object", body: `{"providers":{"vendor":"x"}}`, model: "vendor/m", wantKnown: false},
		{name: "provider name with a slash resolves the first segment", body: `{"providers":{"own/vendor":{"models":[{"id":"m"}]}}}`, model: "own/vendor/m", wantKnown: false},
		{name: "id listed with reasoning", body: listed, model: "vendor/m", wantKnown: true, wantListed: true, wantReasoning: true, wantMaxEffort: "max"},
		{name: "id listed without reasoning", body: noReasoning, model: "vendor/m", wantKnown: true, wantListed: true},
		{name: "id not listed", body: noReasoning, model: "vendor/other", wantKnown: true, wantListed: false},
		{name: "reasoning true without a map", body: `{"providers":{"vendor":{"models":[{"id":"m","reasoning":true}]}}}`, model: "vendor/m", wantKnown: true, wantListed: true, wantReasoning: true},
		{name: "reasoning false without a map", body: `{"providers":{"vendor":{"models":[{"id":"m","reasoning":false}]}}}`, model: "vendor/m", wantKnown: true, wantListed: true},
		{name: "minimal-only map with reasoning is silent", body: `{"providers":{"vendor":{"models":[{"id":"m","reasoning":true,"thinkingLevelMap":{"minimal":1}}]}}}`, model: "vendor/m", wantKnown: true, wantListed: true, wantReasoning: true},
		{name: "minimal-only map without reasoning still declares a map", body: `{"providers":{"vendor":{"models":[{"id":"m","thinkingLevelMap":{"minimal":1}}]}}}`, model: "vendor/m", wantKnown: true, wantListed: true, wantReasoning: true},
		{name: "empty map is no reasoning", body: `{"providers":{"vendor":{"models":[{"id":"m","thinkingLevelMap":{}}]}}}`, model: "vendor/m", wantKnown: true, wantListed: true},
		{name: "model without a provider is never checked", body: listed, model: "m", wantKnown: false},
		{name: "empty provider", body: listed, model: "/m", wantKnown: false},
		{name: "empty id", body: listed, model: "vendor/", wantKnown: false},
		{name: "empty model", body: listed, model: "", wantKnown: false},
		{name: "null thinking map is no reasoning", body: `{"providers":{"vendor":{"models":[{"id":"m","thinkingLevelMap":null}]}}}`, model: "vendor/m", wantKnown: true, wantListed: true},
		{name: "non-object thinking map is no reasoning", body: `{"providers":{"vendor":{"models":[{"id":"m","thinkingLevelMap":"high"}]}}}`, model: "vendor/m", wantKnown: true, wantListed: true},
		{name: "null level values still declare a map", body: `{"providers":{"vendor":{"models":[{"id":"m","thinkingLevelMap":{"low":null}}]}}}`, model: "vendor/m", wantKnown: true, wantListed: true, wantReasoning: true},
		{name: "unknown level names still declare a map", body: `{"providers":{"vendor":{"models":[{"id":"m","thinkingLevelMap":{"turbo":true}}]}}}`, model: "vendor/m", wantKnown: true, wantListed: true, wantReasoning: true},
		{name: "the highest level wins", body: `{"providers":{"vendor":{"models":[{"id":"m","thinkingLevelMap":{"low":"low","high":"high"}}]}}}`, model: "vendor/m", wantKnown: true, wantListed: true, wantReasoning: true, wantMaxEffort: "high"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got := PiOwnModelDeclaration(soh779Models(t, tc.body), tc.model)
			if got.Known != tc.wantKnown || got.Listed != tc.wantListed || got.Reasoning != tc.wantReasoning || got.MaxEffort != tc.wantMaxEffort {
				t.Fatalf("PiOwnModelDeclaration(%q)=%+v, want Known=%v Listed=%v Reasoning=%v MaxEffort=%q", tc.model, got, tc.wantKnown, tc.wantListed, tc.wantReasoning, tc.wantMaxEffort)
			}
		})
	}
}

// TestSoh779PiOwnModelDeclarationDuplicateId merges the entries that share an
// id: the model stays listed and the reasoning comes from whichever entry
// declares it.
func TestSoh779PiOwnModelDeclarationDuplicateId(t *testing.T) {
	body := `{"providers":{"vendor":{"models":[{"id":"m"},{"id":"m","thinkingLevelMap":{"medium":"medium"}}]}}}`
	got := PiOwnModelDeclaration(soh779Models(t, body), "vendor/m")
	if !got.Known || !got.Listed || !got.Reasoning || got.MaxEffort != "medium" {
		t.Fatalf("got %+v, want Known Listed Reasoning MaxEffort=medium", got)
	}
}

// TestSoh779PiOwnModelDeclarationAgentDirEnv honors the PI_CODING_AGENT_DIR
// override the same way the models listing does.
func TestSoh779PiOwnModelDeclarationAgentDirEnv(t *testing.T) {
	env := soh779Models(t, "")
	dir := filepath.Join(env.Get("HOME"), "elsewhere")
	if err := os.MkdirAll(dir, 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "models.json"), []byte(`{"providers":{"vendor":{"models":[{"id":"m"}]}}}`), 0600); err != nil {
		t.Fatal(err)
	}
	env["PI_CODING_AGENT_DIR"] = dir
	if got := PiOwnModelDeclaration(env, "vendor/m"); !got.Known || !got.Listed {
		t.Fatalf("override not read: %+v", got)
	}
	// A relative override is ignored, as PiAgentDir documents: the read
	// falls back to the fixture home, which has no models.json.
	env["PI_CODING_AGENT_DIR"] = "relative"
	if got := PiOwnModelDeclaration(env, "vendor/m"); got.Known {
		t.Fatalf("relative override read: %+v", got)
	}
}
