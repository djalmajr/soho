package spawn

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/djalmajr/soho/internal/testutil/fakecli"
)

// SOH-779 stage a: the spawn warnings for a resolved pi model that pi's
// models.json does not list (pi runs it as a custom id, ignoring --thinking
// and the context window) and for a listed model without thinking levels
// when an effort was asked. The fixtures never touch the real state dir:
// models.json sits under the fixture HOME and the warn-once markers under
// the fixture state dir.

const (
	// soh779FixtureBody lists "m" without thinking levels; "unlisted" is
	// never listed, so both conditions live in one models.json.
	soh779FixtureBody  = `{"providers":{"vendor":{"apiKey":"sk-soh779-DO_NOT_PRINT","models":[{"id":"m"}]}}}`
	soh779ReasonBody   = `{"providers":{"vendor":{"apiKey":"sk-soh779-DO_NOT_PRINT","models":[{"id":"m","thinkingLevelMap":{"low":"low","high":"high"}}]}}}`
	soh779UnlistedWarn = "soho: warning: spawn: pi model 'vendor/unlisted' is not in models.json; pi will run it as a custom id and ignore --thinking and the context window"
	soh779EffortWarn   = "soho: warning: spawn: pi model 'vendor/m' declares no thinking levels in models.json; the requested effort 'medium' is ignored"
	soh779Mismatch     = "pi shows thinking 'high' for 'worker' where 'medium' was asked"
)

func soh779PiFixture(t *testing.T, modelsBody string, rules ...fakecli.Rule) spawnFixture {
	t.Helper()
	f := piSpawnFixture(t, rules...)
	if modelsBody != "" {
		dir := filepath.Join(f.root, ".pi", "agent")
		if err := os.MkdirAll(dir, 0700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(dir, "models.json"), []byte(modelsBody), 0600); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := fakecli.Install(t, f.bin, "pi", nil); err != nil {
		t.Fatal(err)
	}
	return f
}

// TestSoh779SpawnWarnsUnlistedModel: the model id is not under its own
// provider's models list — the spawn warns with the settled text and
// proceeds (the card asks for a warning, never a refusal), and the fixture's
// apiKey value never reaches the output.
func TestSoh779SpawnWarnsUnlistedModel(t *testing.T) {
	f := soh779PiFixture(t, soh779FixtureBody)
	code, stdout, stderr, _ := runCmdSpawn(t, f, []string{"worker", "--kind", "pi", "--model", "vendor/unlisted", "--effort", "medium", "--fresh"})
	if code != 0 {
		t.Fatalf("exit=%d stdout=%q stderr=%q; the warning must never refuse", code, stdout, stderr)
	}
	if !spawnJSONHasField(t, stdout, `"status": "ready"`) {
		t.Fatalf("spawn did not proceed: stdout=%q", stdout)
	}
	if !strings.Contains(stderr, soh779UnlistedWarn) {
		t.Fatalf("missing the unlisted-model warning: %q", stderr)
	}
	if strings.Contains(stdout+stderr, "sk-soh779-DO_NOT_PRINT") {
		t.Fatalf("apiKey value leaked: %q", stderr)
	}
}

// TestSoh779SpawnSilentWhenListedWithReasoning: the id is listed and declares
// thinking levels — no new warning. The footer shows a different level, so
// the pre-existing mismatch warning would fire if the new check disturbed
// it; it stays silent because the effort matches nothing it asks for… here
// the asked effort is "high" and the footer "high" agree, so nothing warns.
func TestSoh779SpawnSilentWhenListedWithReasoning(t *testing.T) {
	f := soh779PiFixture(t, soh779ReasonBody, fakecli.Rule{Argv: piVisibleReadArgv("worker"), Stdout: "model • high\n"})
	code, _, stderr, _ := runCmdSpawn(t, f, []string{"worker", "--kind", "pi", "--model", "vendor/m", "--effort", "high", "--fresh"})
	if code != 0 {
		t.Fatalf("exit=%d stderr=%q", code, stderr)
	}
	for _, unwanted := range []string{"is not in models.json", "declares no thinking levels"} {
		if strings.Contains(stderr, unwanted) {
			t.Fatalf("unexpected warning %q: %q", unwanted, stderr)
		}
	}
}

// TestSoh779SpawnWarnsEffortIgnoredWithoutReasoning: the id is listed but
// declares no thinking levels and an effort was asked — the effort warning
// prints. The footer shows a level that would also mismatch: only the new
// warning prints, because the thinking-mismatch warning shares its warn-once
// key (decision 2: one message per condition).
func TestSoh779SpawnWarnsEffortIgnoredWithoutReasoning(t *testing.T) {
	f := soh779PiFixture(t, soh779FixtureBody, fakecli.Rule{Argv: piVisibleReadArgv("worker"), Stdout: "model • high\n"})
	code, _, stderr, _ := runCmdSpawn(t, f, []string{"worker", "--kind", "pi", "--model", "vendor/m", "--effort", "medium", "--fresh"})
	if code != 0 {
		t.Fatalf("exit=%d stderr=%q", code, stderr)
	}
	if !strings.Contains(stderr, soh779EffortWarn) {
		t.Fatalf("missing the effort warning: %q", stderr)
	}
	if strings.Contains(stderr, soh779Mismatch) {
		t.Fatalf("the mismatch warning must not repeat the effort warning: %q", stderr)
	}
}

// TestSoh779SpawnSilentForBuiltinProvider: a provider models.json does not
// declare is built in and is never checked.
func TestSoh779SpawnSilentForBuiltinProvider(t *testing.T) {
	f := soh779PiFixture(t, soh779FixtureBody)
	code, _, stderr, _ := runCmdSpawn(t, f, []string{"worker", "--kind", "pi", "--model", "built-in/m", "--effort", "medium", "--fresh"})
	if code != 0 {
		t.Fatalf("exit=%d stderr=%q", code, stderr)
	}
	if strings.Contains(stderr, "models.json") {
		t.Fatalf("built-in provider was checked: %q", stderr)
	}
}

// TestSoh779SpawnSilentForBaseUrlOnlyProvider: a provider that only carries a
// baseUrl is not an own provider — it has no models array — so a built-in
// model under it is never checked and the warning stays silent (SOH-779 F1).
func TestSoh779SpawnSilentForBaseUrlOnlyProvider(t *testing.T) {
	f := soh779PiFixture(t, `{"providers":{"anthropic":{"baseUrl":"http://proxy"}}}`)
	code, _, stderr, _ := runCmdSpawn(t, f, []string{"worker", "--kind", "pi", "--model", "anthropic/claude-x", "--effort", "medium", "--fresh"})
	if code != 0 {
		t.Fatalf("exit=%d stderr=%q", code, stderr)
	}
	if strings.Contains(stderr, "models.json") {
		t.Fatalf("baseUrl-only provider was checked: %q", stderr)
	}
}

// TestSoh779SpawnSilentWhenReasoningTrueWithoutMap: the listed model declares
// reasoning: true and no level map — the effort warning must stay silent
// (SOH-779 F2).
func TestSoh779SpawnSilentWhenReasoningTrueWithoutMap(t *testing.T) {
	f := soh779PiFixture(t, `{"providers":{"vendor":{"apiKey":"sk-soh779-DO_NOT_PRINT","models":[{"id":"m","reasoning":true}]}}}`)
	code, _, stderr, _ := runCmdSpawn(t, f, []string{"worker", "--kind", "pi", "--model", "vendor/m", "--effort", "medium", "--fresh"})
	if code != 0 {
		t.Fatalf("exit=%d stderr=%q", code, stderr)
	}
	for _, unwanted := range []string{"is not in models.json", "declares no thinking levels"} {
		if strings.Contains(stderr, unwanted) {
			t.Fatalf("unexpected warning %q: %q", unwanted, stderr)
		}
	}
}

// TestSoh779SpawnSilentWhenMinimalOnlyMap: the listed model's level map holds
// only minimal, outside the effort ladder, but it does declare thinking
// levels — the effort warning stays silent (SOH-779 F2).
func TestSoh779SpawnSilentWhenMinimalOnlyMap(t *testing.T) {
	f := soh779PiFixture(t, `{"providers":{"vendor":{"apiKey":"sk-soh779-DO_NOT_PRINT","models":[{"id":"m","thinkingLevelMap":{"minimal":1}}]}}}`)
	code, _, stderr, _ := runCmdSpawn(t, f, []string{"worker", "--kind", "pi", "--model", "vendor/m", "--effort", "medium", "--fresh"})
	if code != 0 {
		t.Fatalf("exit=%d stderr=%q", code, stderr)
	}
	for _, unwanted := range []string{"is not in models.json", "declares no thinking levels"} {
		if strings.Contains(stderr, unwanted) {
			t.Fatalf("unexpected warning %q: %q", unwanted, stderr)
		}
	}
}

// TestSoh779SpawnSilentWithoutModelsJSON: a missing models.json keeps
// today's behavior and prints nothing new.
func TestSoh779SpawnSilentWithoutModelsJSON(t *testing.T) {
	f := soh779PiFixture(t, "")
	code, stdout, stderr, _ := runCmdSpawn(t, f, []string{"worker", "--kind", "pi", "--model", "vendor/m", "--effort", "medium", "--fresh"})
	if code != 0 || !spawnJSONHasField(t, stdout, `"status": "ready"`) {
		t.Fatalf("exit=%d stdout=%q stderr=%q", code, stdout, stderr)
	}
	if strings.Contains(stderr, "models.json") {
		t.Fatalf("missing models.json printed a new line: %q", stderr)
	}
}

// TestSoh779SpawnWarnsOncePerModel: the unlisted-model warning prints once
// for two spawns of the same model, and the effort warning prints once for
// two spawns of the same model and effort.
func TestSoh779SpawnWarnsOncePerModel(t *testing.T) {
	f := soh779PiFixture(t, soh779FixtureBody)
	total := 0
	for _, name := range []string{"w1", "w2"} {
		code, _, stderr, _ := runCmdSpawn(t, f, []string{"worker", "--name", name, "--kind", "pi", "--model", "vendor/unlisted", "--effort", "medium", "--fresh"})
		if code != 0 {
			t.Fatalf("%s: exit=%d stderr=%q", name, code, stderr)
		}
		total += stdErrCount(stderr, soh779UnlistedWarn)
	}
	if total != 1 {
		t.Fatalf("unlisted-model warnings=%d, want 1", total)
	}
	total = 0
	for _, name := range []string{"v1", "v2"} {
		code, _, stderr, _ := runCmdSpawn(t, f, []string{"worker", "--name", name, "--kind", "pi", "--model", "vendor/m", "--effort", "medium", "--fresh"})
		if code != 0 {
			t.Fatalf("%s: exit=%d stderr=%q", name, code, stderr)
		}
		total += stdErrCount(stderr, soh779EffortWarn)
	}
	if total != 1 {
		t.Fatalf("effort warnings=%d, want 1", total)
	}
}
