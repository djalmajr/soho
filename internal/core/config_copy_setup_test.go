package core

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/djalmajr/soho/internal/platform"
)

// copySetupFixtureEnv is a contained config environment: every layer lives
// under a temp dir, and SOHO_SKILL_DIR points at an empty skill dir so the
// defaults layer contributes nothing.
func copySetupFixtureEnv(t *testing.T) (platform.Env, string, string, string) {
	t.Helper()
	root, home, skill, configHome, state := t.TempDir(), t.TempDir(), t.TempDir(), t.TempDir(), t.TempDir()
	env := platform.Env{
		"HOME": home, "USERPROFILE": home, "XDG_CONFIG_HOME": configHome,
		"TMPDIR": t.TempDir(), "PATH": t.TempDir(), "SOHO_SKILL_DIR": skill,
		"SOHO_DIR": state, "HERDR_WORKSPACE_ID": "ws",
	}
	return env, root, state, skill
}

func writeCopySetupFile(t *testing.T, path, body string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(body), 0o600); err != nil {
		t.Fatal(err)
	}
}

func TestCopySetupKeyKnownWithoutListingRow(t *testing.T) {
	env, _, _, _ := copySetupFixtureEnv(t)
	if !ConfigKeyOk("copy.setup") {
		t.Fatal("copy.setup must be known to ConfigKeyOk")
	}
	for _, key := range ConfigScalarKeys {
		if key == "copy_setup" || key == "copy.setup" {
			t.Fatalf("copy.setup joined ConfigScalarKeys (%q); the frozen listing must not change", key)
		}
	}
	if !ConfigValueOk("copy.setup", "npm ci --offline", env, "") {
		t.Fatal("a one-line shell command must be a valid copy.setup value")
	}
	for _, bad := range []string{"line1\nline2", "tab\there", "hash # comment"} {
		if ConfigValueOk("copy.setup", bad, env, "") {
			t.Errorf("copy.setup=%q must be refused", bad)
		}
	}
	// The listing prints no copy.setup row even when the project file sets
	// it: the key stays out of ConfigScalarKeys and is not a dotted
	// listing key.
	_, root, _, _ := copySetupFixtureEnv(t)
	writeCopySetupFile(t, filepath.Join(root, ".agents", "soho.conf"), "copy.setup=echo prepared\n")
	ctx := LoadConfig(env, root)
	old := platform.Stdout
	var output strings.Builder
	platform.Stdout = &output
	t.Cleanup(func() { platform.Stdout = old })
	CmdConfig(&ctx, env, root)
	if strings.Contains(output.String(), "copy.setup") || strings.Contains(output.String(), "copy_setup") {
		t.Fatalf("config listing gained a copy.setup row:\n%s", output.String())
	}
}

func TestCopySetupReadsProjectFileOnly(t *testing.T) {
	env, root, state, _ := copySetupFixtureEnv(t)
	projectCmd := "echo from-project"
	writeCopySetupFile(t, filepath.Join(root, ".agents", "soho.conf"), "copy.setup="+projectCmd+"\n")

	ctx := LoadConfig(env, root)
	if got := CopySetup(&ctx); got != projectCmd {
		t.Fatalf("CopySetup()=%q, want the project file's %q", got, projectCmd)
	}
	// The generic reader honours the environment; CopySetup must not.
	env["SOHO_COPY_SETUP"] = "echo from-env"
	ctx = LoadConfig(env, root)
	if got := Cfg(&ctx, "copy_setup", "", env); got != "echo from-env" {
		t.Fatalf("control Cfg()=%q, want the env layer to win the generic read", got)
	}
	if got := CopySetup(&ctx); got != projectCmd {
		t.Fatalf("CopySetup() with SOHO_COPY_SETUP set =%q, want %q (env never supplies the command)", got, projectCmd)
	}
	delete(env, "SOHO_COPY_SETUP")
	_ = state

	// A user-layer value alone does not supply the command.
	env2, root2, state2, _ := copySetupFixtureEnv(t)
	writeCopySetupFile(t, platform.UserConfigPath(platform.Current(), env2), "copy.setup=echo from-user\n")
	ctx2 := LoadConfig(env2, root2)
	if got := CopySetup(&ctx2); got != "" {
		t.Fatalf("CopySetup() from the user layer alone =%q, want empty", got)
	}
	// The session layer does not either: only the project file counts.
	writeCopySetupFile(t, filepath.Join(state2, "ws", "session.conf"), "copy.setup=echo from-session\n")
	ctx2 = LoadConfig(env2, root2)
	if got := CopySetup(&ctx2); got != "" {
		t.Fatalf("CopySetup() with only a session value =%q, want empty", got)
	}
	// And with no project file at all the command is empty.
	if got := CopySetup(nil); got != "" {
		t.Fatalf("CopySetup(nil)=%q, want empty", got)
	}
}
