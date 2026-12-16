//go:build (darwin && !ios) || (linux && !android)

package workerexit

import (
	"errors"
	"os"
	"path/filepath"
	"testing"
)

// seedDiscardSession prepares the exact index/root pair DiscardLaunch reads.
func seedDiscardSession(t *testing.T, kind string) (stateDir string, session *Session) {
	t.Helper()
	stateDir = t.TempDir()
	t.Setenv(testRootPrefixEnv, "wx-test-")
	session, err := Prepare(stateDir, kind, "sX")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(session.Root) })
	session.ID = "0123456789abcdef0123456789abcdef"
	if err := RecordLaunch(stateDir, "t7", session); err != nil {
		t.Fatal(err)
	}
	return stateDir, session
}

func seedOpenCodeAssets(t *testing.T, root string) string {
	t.Helper()
	plugin := filepath.Join(root, opencodePluginDir)
	if err := os.Mkdir(plugin, 0o700); err != nil {
		t.Fatal(err)
	}
	for _, name := range opencodePluginFiles {
		if err := os.WriteFile(filepath.Join(plugin, name), []byte("owned"), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	for _, name := range []string{opencodeRequestFile, opencodeCleanupFile, opencodeTUIReadyFile} {
		if err := os.WriteFile(filepath.Join(root, name), []byte("owned"), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	return plugin
}

func TestDiscardLaunchPreservesUnprovenOpenCodeAssets(t *testing.T) {
	stateDir, session := seedDiscardSession(t, "opencode")
	plugin := seedOpenCodeAssets(t, session.Root)
	err := DiscardLaunch(stateDir, "t7")
	if !errors.Is(err, ErrUnprovenAssets) {
		t.Fatalf("err=%v want ErrUnprovenAssets", err)
	}
	var unproven *UnprovenAssets
	if !errors.As(err, &unproven) || unproven.Root != session.Root {
		t.Fatalf("diagnostic %+v did not name the exact root %s", unproven, session.Root)
	}
	if _, err := os.Lstat(filepath.Join(stateDir, indexDirName, "t7.json")); !os.IsNotExist(err) {
		t.Fatalf("index survived discard: %v", err)
	}
	for _, name := range opencodePluginFiles {
		if _, err := os.Lstat(filepath.Join(plugin, name)); err != nil {
			t.Fatalf("unproven plugin asset %s was removed: %v", name, err)
		}
	}
	if _, err := os.Lstat(session.Root); err != nil {
		t.Fatalf("root with unproven assets was removed: %v", err)
	}
}

func TestDiscardPreparedLeavesAdapterAssetsUntouched(t *testing.T) {
	stateDir, session := seedDiscardSession(t, "opencode")
	plugin := seedOpenCodeAssets(t, session.Root)
	// Generic cleanup may report the retained root; it must never guess at
	// adapter leaves or remove them.
	_ = DiscardPrepared(stateDir, session)
	for _, name := range opencodePluginFiles {
		if _, err := os.Lstat(filepath.Join(plugin, name)); err != nil {
			t.Fatalf("prepared-root asset %s was removed: %v", name, err)
		}
	}
	if _, err := os.Lstat(session.Root); err != nil {
		t.Fatalf("prepared root was removed with its assets: %v", err)
	}
}

func TestDiscardLaunchPreservesCodexEndpointSymlink(t *testing.T) {
	stateDir, session := seedDiscardSession(t, "codex")
	target := filepath.Join(session.Root, "rendezvous")
	if err := os.WriteFile(target, []byte("socket"), 0o600); err != nil {
		t.Fatal(err)
	}
	endpoint := filepath.Join(session.Root, CodexEndpointFile)
	if err := os.Symlink(target, endpoint); err != nil {
		t.Fatal(err)
	}
	err := DiscardLaunch(stateDir, "t7")
	if !errors.Is(err, ErrUnprovenAssets) {
		t.Fatalf("expected a preservation diagnostic for the unproved Codex endpoint: %v", err)
	}
	if _, err := os.Lstat(endpoint); err != nil {
		t.Fatalf("unproved Codex endpoint was removed: %v", err)
	}
	if _, err := os.Lstat(filepath.Join(stateDir, indexDirName, "t7.json")); !os.IsNotExist(err) {
		t.Fatalf("index survived discard: %v", err)
	}
}

// TestDiscardLaunchPreservesSameShapeReplacement exercises the actual
// controller path with a pre-existing, ordinary same-owner 0700/0600 path of
// identical shape and content. Creation-time proof is the only safe way to
// distinguish it; current-path type/mode/user observations are not enough.
func TestDiscardLaunchPreservesSameShapeReplacement(t *testing.T) {
	stateDir, session := seedDiscardSession(t, "opencode")
	plugin := seedOpenCodeAssets(t, session.Root)
	target := filepath.Join(plugin, opencodePluginFiles[0])
	original, err := os.Lstat(target)
	if err != nil {
		t.Fatal(err)
	}
	staged := target + ".replacement"
	if err := os.WriteFile(staged, []byte("owned"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Rename(staged, target); err != nil {
		t.Fatal(err)
	}
	replacement, err := os.Lstat(target)
	if err != nil || os.SameFile(original, replacement) {
		t.Fatalf("replacement info=%v err=%v", replacement, err)
	}
	if err := DiscardLaunch(stateDir, "t7"); !errors.Is(err, ErrUnprovenAssets) {
		t.Fatalf("unproven adapter asset was not reported: %v", err)
	}
	after, err := os.Lstat(target)
	if err != nil || !os.SameFile(replacement, after) {
		t.Fatalf("same-shape replacement was removed: before=%v after=%v err=%v", replacement, after, err)
	}
	if _, err := os.Lstat(filepath.Join(stateDir, indexDirName, "t7.json")); !os.IsNotExist(err) {
		t.Fatalf("index survived a same-shape replacement: %v", err)
	}
}

func TestDiscardLaunchPreservesAmbiguousOpenCodeAssets(t *testing.T) {
	stateDir, session := seedDiscardSession(t, "opencode")
	plugin := seedOpenCodeAssets(t, session.Root)
	// An entry this launch did not create makes the whole plugin tree
	// ambiguous: no recursive or broad cleanup may touch it.
	if err := os.WriteFile(filepath.Join(plugin, "foreign.ts"), []byte("not ours"), 0o600); err != nil {
		t.Fatal(err)
	}
	_ = DiscardLaunch(stateDir, "t7")
	if _, err := os.Lstat(filepath.Join(stateDir, indexDirName, "t7.json")); !os.IsNotExist(err) {
		t.Fatalf("index survived an unproven asset: %v", err)
	}
	for _, name := range append(append([]string{}, opencodePluginFiles...), "foreign.ts") {
		if _, err := os.Lstat(filepath.Join(plugin, name)); err != nil {
			t.Fatalf("ambiguous asset %s was removed: %v", name, err)
		}
	}
	if _, err := os.Lstat(session.Root); err != nil {
		t.Fatalf("root was removed with an ambiguous asset: %v", err)
	}
}

func TestDiscardLaunchPreservesReplacedPluginInode(t *testing.T) {
	stateDir, session := seedDiscardSession(t, "opencode")
	plugin := seedOpenCodeAssets(t, session.Root)
	target := filepath.Join(plugin, opencodePluginFiles[0])
	replacement := filepath.Join(session.Root, "replacement")
	if err := os.WriteFile(replacement, []byte("foreign"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Remove(target); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(replacement, target); err != nil {
		t.Fatal(err)
	}
	before, err := os.Lstat(target)
	if err != nil || before.Mode()&os.ModeSymlink == 0 {
		t.Fatalf("replacement symlink info=%v err=%v", before, err)
	}
	_ = DiscardLaunch(stateDir, "t7")
	after, err := os.Lstat(target)
	if err != nil || !os.SameFile(before, after) {
		t.Fatalf("replaced plugin inode was touched: info=%v err=%v", after, err)
	}
	if _, err := os.Lstat(filepath.Join(stateDir, indexDirName, "t7.json")); !os.IsNotExist(err) {
		t.Fatalf("index survived a replaced plugin: %v", err)
	}
}
