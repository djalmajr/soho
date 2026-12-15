package core

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/djalmajr/soho/internal/platform"
)

// SOH-633: a real project file loaded through LoadConfig stores keys
// normalized ("." and "-" become "_"), and WorkerHooksOff must resolve
// the dotted spellings a user writes in .agents/soho.conf from those
// stored keys.
func TestSoh633WorkerHooksOffLoadsFromProjectFile(t *testing.T) {
	root := t.TempDir()
	home := t.TempDir()
	env := platform.Env{
		"HOME": home, "USERPROFILE": home, "XDG_CONFIG_HOME": home,
		"TMPDIR": home, "PATH": home, "SOHO_DIR": filepath.Join(home, "state"),
	}
	project := filepath.Join(root, ".agents", "soho.conf")
	if err := os.MkdirAll(filepath.Dir(project), 0o700); err != nil {
		t.Fatal(err)
	}
	conf := "worker.hooks_off=checklist\nrole.implementer.hooks_off=all\nrole.critical-implementer.hooks_off=feedback\n"
	if err := os.WriteFile(project, []byte(conf), 0o600); err != nil {
		t.Fatal(err)
	}
	ctx := LoadConfig(env, root)
	for role, want := range map[string]string{
		"implementer":          "all",
		"critical-implementer": "feedback",
		"scouter":              "checklist",
		"":                     "checklist",
	} {
		if got := WorkerHooksOff(&ctx, role, env); got != want {
			t.Errorf("WorkerHooksOff(%q) = %q, want %q", role, got, want)
		}
	}
}

// SOH-633: the real `config set` command refuses an invalid
// worker.hooks_off / role.<role>.hooks_off value and writes a valid one,
// which then loads back through LoadConfig.
func TestSoh633ConfigSetRefusesBogusHooksOff(t *testing.T) {
	root := t.TempDir()
	home := t.TempDir()
	env := platform.Env{
		"SOHO_DIR": filepath.Join(home, "state"),
		"HOME":     home, "USERPROFILE": home, "XDG_CONFIG_HOME": home,
		"TMPDIR": home, "PATH": home,
	}
	project := filepath.Join(root, ".agents", "soho.conf")
	if err := os.MkdirAll(filepath.Dir(project), 0o700); err != nil {
		t.Fatal(err)
	}
	for _, argv := range [][]string{
		{"worker.hooks_off", "bogus"},
		{"role.implementer.hooks_off", "bogus"},
	} {
		func() {
			defer func() {
				value := recover()
				exit, ok := value.(*platform.ExitError)
				if !ok || exit.Code != 2 || !strings.Contains(exit.Msg, "invalid value 'bogus'") {
					t.Fatalf("config set %v refusal=%#v", argv, value)
				}
			}()
			CmdConfigSet(argv, nil, env, root)
			t.Fatalf("config set %v was accepted", argv)
		}()
	}
	if raw, err := os.ReadFile(project); err == nil && strings.Contains(string(raw), "bogus") {
		t.Fatalf("a refused config set wrote bogus: %q", raw)
	}
	CmdConfigSet([]string{"worker.hooks_off", "checklist"}, nil, env, root)
	raw, err := os.ReadFile(project)
	if err != nil || !strings.Contains(string(raw), "worker.hooks_off=checklist") {
		t.Fatalf("config=%q err=%v", raw, err)
	}
	ctx := LoadConfig(env, root)
	if got := WorkerHooksOff(&ctx, "scouter", env); got != "checklist" {
		t.Fatalf("after config set + LoadConfig, WorkerHooksOff=%q, want checklist", got)
	}
	// The normalized spelling the loader stores must validate too, so a
	// caller holding the stored key cannot smuggle an unvalidated value.
	for _, key := range []string{"worker_hooks_off", "role_implementer_hooks_off", "role_critical_implementer_hooks_off"} {
		if ConfigValueOk(key, "bogus", env, "") {
			t.Errorf("ConfigValueOk(%s, bogus) = true, want false", key)
		}
		if !ConfigValueOk(key, "all", env, "") {
			t.Errorf("ConfigValueOk(%s, all) = false, want true", key)
		}
	}
}
