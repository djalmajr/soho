package core

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/djalmajr/soho/internal/platform"
)

// SOH-734 part A (E7) and SOH-614 (E8): test_layers.ci validation and the
// nudge_idle_seconds int64 bound, at the config set gate.
func TestConfigTestLayersCI(t *testing.T) {
	if !ConfigKeyOk("test_layers.ci") {
		t.Fatal("test_layers.ci must be known to ConfigKeyOk")
	}
	for _, key := range ConfigScalarKeys {
		if key == "test_layers.ci" || key == "test_layers_ci" {
			t.Fatalf("test_layers.ci joined ConfigScalarKeys (%q); the frozen listing must not change", key)
		}
	}
	for _, value := range []string{"e2e, coverage", "e2e", "e2e,coverage,mutation", "", "  "} {
		if !ConfigValueOk("test_layers.ci", value, platform.Env{}, "") {
			t.Errorf("test_layers.ci=%q must be accepted", value)
		}
	}
	for _, value := range []string{"E2E!", "E2E", "e2e,,coverage", "e2e,", ",e2e", "e2e coverage", "e2e/coverage"} {
		if ConfigValueOk("test_layers.ci", value, platform.Env{}, "") {
			t.Errorf("test_layers.ci=%q must be refused", value)
		}
	}
	names, ok := ParseTestLayersCI("e2e, coverage")
	if !ok || strings.Join(names, ",") != "e2e,coverage" {
		t.Fatalf("ParseTestLayersCI=%q,%v, want [e2e coverage], true", names, ok)
	}

	// The project layer wins over the user layer; other layers never supply it.
	env := platform.Env{"HOME": t.TempDir(), "USERPROFILE": t.TempDir()}
	root := t.TempDir()
	write := func(file, text string) {
		t.Helper()
		if err := os.MkdirAll(filepath.Dir(file), 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(file, []byte(text), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	write(platform.UserConfigPath(platform.Current(), env), "test_layers.ci=coverage\n")
	write(filepath.Join(root, ".agents", "soho.conf"), "test_layers.ci=e2e\n")
	ctx := LoadConfig(env, root)
	if got := TestLayersCI(&ctx); strings.Join(got, ",") != "e2e" {
		t.Fatalf("TestLayersCI=%q, want [e2e] from the project layer", got)
	}
	write(filepath.Join(root, ".agents", "soho.conf"), "test_layers.ci=\n")
	ctx = LoadConfig(env, root)
	if got := TestLayersCI(&ctx); len(got) != 0 {
		t.Fatalf("TestLayersCI with an empty project value=%q, want none (project wins)", got)
	}
	write(filepath.Join(root, ".agents", "soho.conf"), "test_layers.ci=E2E!\n")
	ctx = LoadConfig(env, root)
	if got := TestLayersCI(&ctx); len(got) != 0 {
		t.Fatalf("TestLayersCI with an invalid project value=%q, want none", got)
	}
}

func TestConfigNudgeIdleSecondsBound(t *testing.T) {
	if ConfigValueOk("nudge_idle_seconds", "9223372036854775808", platform.Env{}, "") {
		t.Fatal("nudge_idle_seconds=9223372036854775808 must be refused (past int64)")
	}
	for _, value := range []string{"300", "9223372036854775807"} {
		if !ConfigValueOk("nudge_idle_seconds", value, platform.Env{}, "") {
			t.Errorf("nudge_idle_seconds=%q must be accepted", value)
		}
	}
	for _, value := range []string{"0", "-1", "abc"} {
		if ConfigValueOk("nudge_idle_seconds", value, platform.Env{}, "") {
			t.Errorf("nudge_idle_seconds=%q must be refused", value)
		}
	}
	// The refusal reaches the config set gate, not only the value check.
	env := platform.Env{"HOME": t.TempDir()}
	root := t.TempDir()
	if err := os.MkdirAll(filepath.Join(root, ".agents"), 0o700); err != nil {
		t.Fatal(err)
	}
	ctx := LoadConfig(env, root)
	func() {
		defer func() {
			if r := recover(); r == nil {
				t.Error("config set nudge_idle_seconds 9223372036854775808 must be refused")
			}
		}()
		CmdConfigSet([]string{"nudge_idle_seconds", "9223372036854775808"}, &ctx, env, root)
	}()
}
