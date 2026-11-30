//go:build windows

package spawn

import (
	"io/fs"
	"os"
	"path/filepath"
	"reflect"
	"testing"

	"github.com/djalmajr/soho/internal/backend"
	"github.com/djalmajr/soho/internal/platform"
	"github.com/djalmajr/soho/internal/workerexit"
)

// TestPrepareLegacyGeminiLauncherRefusesOnWindows keeps the legacy Gemini
// launcher's fail-closed proof in Windows, where the supported-path tests in
// spawn_legacy_gemini_test.go are gated out. The fixture hands the product a
// resolvable fake gemini.exe (PATH plus the fixture's own PATHEXT), so the
// resolution gate at internal/spawn/spawn_legacy_gemini.go:25-27 passes and
// the refusal below is proven to be the private-executable gate at
// internal/spawn/spawn_legacy_gemini.go:29-32: platform.WorkerExecutable
// verifies the POSIX executable bit that Windows files do not carry
// (internal/platform/worker_env_exec.go, Perm()&0o111), so the private
// launcher is never prepared there. The refusal exits with the fixed status
// and the fixed diagnostic, binds no root, and leaves the pane environment
// untouched.
func TestPrepareLegacyGeminiLauncherRefusesOnWindows(t *testing.T) {
	bin := t.TempDir()
	if err := os.WriteFile(filepath.Join(bin, "gemini.exe"), nil, 0o600); err != nil {
		t.Fatal(err)
	}
	env := platform.Env{"PATH": bin, "PATHEXT": ".EXE", "HERDR_WORKSPACE_ID": "ws"}
	svc := backend.New(env)
	registry := t.TempDir()
	gemini := &spawnOptions{kind: "gemini", registryDir: registry}
	paneEnv := env.Clone()
	before := [2][]string{geminiRefusalTree(t, registry), geminiRefusalTree(t, bin)}
	var exit *platform.ExitError
	func() {
		defer func() {
			if r := recover(); r != nil {
				e, ok := r.(*platform.ExitError)
				if !ok {
					t.Fatalf("panic %v", r)
				}
				exit = e
			}
		}()
		prepareLegacyGeminiLauncher(gemini, env, paneEnv, svc)
	}()
	if exit == nil || exit.Code != 4 || exit.Msg != "spawn: cannot resolve the private soho executable" {
		t.Fatalf("exit=%v, want the fixed status-4 private-executable refusal", exit)
	}
	if gemini.legacyGemini != nil || paneEnv.Get(workerexit.LegacyGeminiLauncherEnv) != "" {
		t.Fatal("the refused launcher bound a root on an unsupported platform")
	}
	if paneEnv.Get("PATH") != env.Get("PATH") {
		t.Fatalf("the refused launcher rewrote the pane PATH: %q", paneEnv.Get("PATH"))
	}
	if after := [2][]string{geminiRefusalTree(t, registry), geminiRefusalTree(t, bin)}; !reflect.DeepEqual(before, after) {
		t.Fatalf("the refused launcher wrote files:\nbefore %q\nafter  %q", before, after)
	}
}

// geminiRefusalTree lists every path under root, relative to it.
func geminiRefusalTree(t *testing.T, root string) []string {
	t.Helper()
	var entries []string
	err := filepath.WalkDir(root, func(path string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		rel, err := filepath.Rel(root, path)
		if err != nil {
			return err
		}
		entries = append(entries, rel)
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	return entries
}
