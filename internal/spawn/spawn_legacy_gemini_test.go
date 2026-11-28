package spawn

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/djalmajr/soho/internal/backend"
	"github.com/djalmajr/soho/internal/platform"
	"github.com/djalmajr/soho/internal/workerexit"
)

func TestPrepareLegacyGeminiLauncherOnlyForNewOwnedPane(t *testing.T) {
	bin := t.TempDir()
	if err := os.WriteFile(filepath.Join(bin, "gemini"), []byte("#!/bin/sh\nexit 0\n"), 0o700); err != nil {
		t.Fatal(err)
	}
	env := platform.Env{"PATH": bin, "HERDR_WORKSPACE_ID": "ws"}
	svc := backend.New(env)
	state := t.TempDir()

	gemini := &spawnOptions{kind: "gemini", registryDir: state}
	paneEnv := env.Clone()
	prepareLegacyGeminiLauncher(gemini, env, paneEnv, svc)
	if gemini.legacyGemini == nil {
		t.Fatal("no launcher prepared for a fresh legacy gemini pane")
	}
	root := paneEnv.Get(workerexit.LegacyGeminiLauncherEnv)
	if root != gemini.legacyGemini.Root || !strings.HasPrefix(paneEnv.Get("PATH"), root+string(os.PathListSeparator)) {
		t.Fatalf("private bootstrap env %q PATH %q", root, paneEnv.Get("PATH"))
	}
	if _, err := os.Lstat(filepath.Join(root, "gemini")); err != nil {
		t.Fatalf("no private alias: %v", err)
	}
	if _, err := os.Lstat(filepath.Join(root, "legacy-launch-v1.json")); err != nil {
		t.Fatalf("no bound native program: %v", err)
	}

	other := &spawnOptions{kind: "grok", registryDir: state}
	otherEnv := env.Clone()
	prepareLegacyGeminiLauncher(other, env, otherEnv, svc)
	if other.legacyGemini != nil || otherEnv.Get(workerexit.LegacyGeminiLauncherEnv) != "" {
		t.Fatal("launcher leaked into another kind")
	}

	given := &spawnOptions{kind: "gemini", registryDir: state, pane: "w1:p9"}
	givenEnv := env.Clone()
	prepareLegacyGeminiLauncher(given, env, givenEnv, svc)
	if given.legacyGemini != nil || givenEnv.Get(workerexit.LegacyGeminiLauncherEnv) != "" {
		t.Fatal("launcher leaked into a user-supplied pane")
	}

	hc := platform.Env{"PATH": bin, "SOHO_TRANSPORT": "hc"}
	hcOpts := &spawnOptions{kind: "gemini", registryDir: state}
	hcEnv := hc.Clone()
	prepareLegacyGeminiLauncher(hcOpts, hc, hcEnv, backend.New(hc))
	if hcOpts.legacyGemini != nil {
		t.Fatal("legacy launcher prepared under transport=hc")
	}
}

func TestBindLegacyGeminiRefusesMissingReceipt(t *testing.T) {
	bin := t.TempDir()
	if err := os.WriteFile(filepath.Join(bin, "gemini"), []byte("#!/bin/sh\nexit 0\n"), 0o700); err != nil {
		t.Fatal(err)
	}
	env := platform.Env{"PATH": bin, "HERDR_WORKSPACE_ID": "ws"}
	launch, err := workerexit.PrepareLegacyLaunch(t.TempDir(), "ws", os.Args[0], filepath.Join(bin, "gemini"))
	if err != nil {
		t.Fatal(err)
	}
	defer os.RemoveAll(launch.Root)
	o := &spawnOptions{kind: "gemini", pane: "w1:p2", legacyGemini: launch}
	message := ""
	func() {
		defer func() {
			if value := recover(); value != nil {
				if e, ok := value.(*platform.ExitError); ok {
					message = e.Msg
				} else {
					panic(value)
				}
			}
		}()
		bindLegacyGeminiLaunch(o, backend.New(env), env, false)
	}()
	if !strings.Contains(message, "exact managed receipt") {
		t.Fatalf("missing receipt was not refused first: %q", message)
	}
}
