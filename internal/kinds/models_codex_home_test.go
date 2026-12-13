package kinds

import (
	"os"
	"path/filepath"
	"reflect"
	"testing"

	"github.com/djalmajr/soho/internal/platform"
)

func writeCodexModelsCache(t *testing.T, dir, cache string) {
	t.Helper()
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "models_cache.json"), []byte(cache), 0o600); err != nil {
		t.Fatal(err)
	}
}

// SOH-728: both codex cache reads (the model list and the effort ceiling)
// honor an absolute CODEX_HOME; without one, or with a relative one, the
// home cache is read as before.
func TestCodexHomeModelsCache(t *testing.T) {
	homeCache := `{"models":[{"slug":"gpt-home","supported_reasoning_levels":[{"effort":"max"}]}]}`
	codexHomeCache := `{"models":[{"slug":"gpt-xhome","supported_reasoning_levels":[{"effort":"low"},{"effort":"medium"}]}]}`

	setup := func(t *testing.T) (home, codexHome string, env platform.Env) {
		t.Helper()
		home = t.TempDir()
		codexHome = t.TempDir()
		writeCodexModelsCache(t, filepath.Join(home, ".codex"), homeCache)
		writeCodexModelsCache(t, codexHome, codexHomeCache)
		env = platform.Env{"HOME": home, "USERPROFILE": home, "TMPDIR": t.TempDir()}
		return home, codexHome, env
	}

	t.Run("absolute CODEX_HOME: resolution finds its model and ceiling clamps to medium", func(t *testing.T) {
		_, codexHome, env := setup(t)
		env["CODEX_HOME"] = codexHome
		if got := ModelIDs("codex", env); !reflect.DeepEqual(got, []string{"gpt-xhome"}) {
			t.Fatalf("ModelIDs=%v, want [gpt-xhome] from CODEX_HOME", got)
		}
		resolved, err := ResolveModel("codex", "gpt-xhome", "high", env, func(string) {})
		if err != nil || resolved != "gpt-xhome" {
			t.Fatalf("ResolveModel=%q err=%v, want gpt-xhome from CODEX_HOME", resolved, err)
		}
		if got := CodexModelCeiling("gpt-xhome", env); got != "medium" {
			t.Fatalf("CodexModelCeiling=%q, want medium from CODEX_HOME", got)
		}
		if got := ClampTo("high", CodexEffortCeiling("gpt-xhome", env)); got != "medium" {
			t.Fatalf("clamped effort=%q, want medium", got)
		}
		if _, present := env["HOME"]; !present {
			t.Fatal("env lost HOME")
		}
	})

	t.Run("no CODEX_HOME: home cache is read (control)", func(t *testing.T) {
		_, _, env := setup(t)
		if got := ModelIDs("codex", env); !reflect.DeepEqual(got, []string{"gpt-home"}) {
			t.Fatalf("ModelIDs=%v, want [gpt-home]", got)
		}
		if got := CodexModelCeiling("gpt-home", env); got != "max" {
			t.Fatalf("CodexModelCeiling=%q, want max from the home cache", got)
		}
		if got := CodexModelCeiling("gpt-xhome", env); got != "" {
			t.Fatalf("CodexModelCeiling(gpt-xhome)=%q, want empty: it is not in the home cache", got)
		}
	})

	t.Run("relative CODEX_HOME: home cache is read", func(t *testing.T) {
		_, _, env := setup(t)
		env["CODEX_HOME"] = "relative-codex-home"
		if got := ModelIDs("codex", env); !reflect.DeepEqual(got, []string{"gpt-home"}) {
			t.Fatalf("ModelIDs=%v, want [gpt-home] (relative CODEX_HOME ignored)", got)
		}
		if got := CodexModelCeiling("gpt-home", env); got != "max" {
			t.Fatalf("CodexModelCeiling=%q, want max from the home cache", got)
		}
		if got := CodexModelCeiling("gpt-xhome", env); got != "" {
			t.Fatalf("CodexModelCeiling(gpt-xhome)=%q, want empty: relative CODEX_HOME must not be read", got)
		}
	})
}
