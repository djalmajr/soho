package doctor

// The retired role's model position: doctor --fix drops the persisted
// model.<kind>.orchestrator keys from the destination file — the way the
// preset repair drops role.planner.* — and leaves every other line byte for
// byte. A custom-group file leaves the keys in place, unchanged, like the
// role.planner.* precedent.

import (
	"bytes"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/djalmajr/soho/internal/core"
	"github.com/djalmajr/soho/internal/platform"
)

func retiredModelFixEnv(t *testing.T) (platform.Env, string) {
	t.Helper()
	root := t.TempDir()
	env := platform.Env{
		"HOME": root, "USERPROFILE": root, "PATH": filepath.Join(root, "bin"),
		"SOHO_DIR": filepath.Join(root, "state"), "SOHO_SKILL_DIR": filepath.Join(root, "skill"),
		"SOHO_ROLES": filepath.Join(root, "roles"), "SOHO_LANES": "off",
	}
	for _, dir := range []string{env["PATH"], env["SOHO_SKILL_DIR"], env["SOHO_ROLES"]} {
		if err := os.MkdirAll(dir, 0o700); err != nil {
			t.Fatal(err)
		}
	}
	return env, root
}

func writeConf(t *testing.T, root, input string) string {
	t.Helper()
	conf := filepath.Join(root, ".agents", "soho.conf")
	if err := os.MkdirAll(filepath.Dir(conf), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(conf, []byte(input), 0o600); err != nil {
		t.Fatal(err)
	}
	return conf
}

func TestDoctorDropRetiredModelKeysRemovesOnlyThoseLines(t *testing.T) {
	_, root := retiredModelFixEnv(t)
	// Every spelling of the retired position, a hostile value, and the keys
	// that must survive: the worker position, the base position, the
	// two-token shape that is not the position, role and lane keys, comments,
	// blank lines and the no-trailing-newline ending.
	input := "# header comment\n" +
		"model.claude.orchestrator=fable\n" +
		"model_codex_orchestrator = astra # trailing comment\n" +
		"model-claude-x-orchestrator=weird|value # another\n" +
		"model.claude.worker=opus\n" +
		"model.claude=base-value\n" +
		"model.orchestrator=two-tokens-only\n" +
		"role.implementer.kind=claude\n" +
		"lane.build.roles=implementer,reviewer\n" +
		"\n" +
		"# tail comment"
	conf := writeConf(t, root, input)
	notices := doctorDropRetiredModelKeys(conf)
	got := strings.Join(notices, "\n")
	for _, want := range []string{
		"removed model.claude.orchestrator=fable",
		"removed model.codex.orchestrator=astra",
		"removed model.claude.x.orchestrator=weird|value",
	} {
		if !strings.Contains(got, want) {
			t.Errorf("missing notice %q in %q", want, got)
		}
	}
	after, err := os.ReadFile(conf)
	if err != nil {
		t.Fatal(err)
	}
	wantBody := "# header comment\n" +
		"model.claude.worker=opus\n" +
		"model.claude=base-value\n" +
		"model.orchestrator=two-tokens-only\n" +
		"role.implementer.kind=claude\n" +
		"lane.build.roles=implementer,reviewer\n" +
		"\n" +
		"# tail comment"
	if string(after) != wantBody {
		t.Errorf("file after the drop:\n%q\nwant:\n%q", string(after), wantBody)
	}
}

func TestDoctorDropRetiredModelKeysLeavesACleanFileUntouched(t *testing.T) {
	_, root := retiredModelFixEnv(t)
	conf := writeConf(t, root, "panes=4\nmodel.claude.worker=opus\n")
	before, err := os.Stat(conf)
	if err != nil {
		t.Fatal(err)
	}
	if notices := doctorDropRetiredModelKeys(conf); len(notices) != 0 {
		t.Errorf("notices=%q, want none", notices)
	}
	after, err := os.ReadFile(conf)
	if err != nil || string(after) != "panes=4\nmodel.claude.worker=opus\n" {
		t.Errorf("file=%q err=%v, want the input byte for byte", string(after), err)
	}
	still, err := os.Stat(conf)
	if err != nil || !still.ModTime().Equal(before.ModTime()) {
		t.Errorf("the file was rewritten: before=%v after=%v err=%v", before.ModTime(), still.ModTime(), err)
	}
}

func TestDoctorFixDropsRetiredOrchestratorModelKeys(t *testing.T) {
	env, root := retiredModelFixEnv(t)
	// layout=split is a scalar the preset repair never touches: it proves the
	// fix keeps the rest of the file while dropping the retired keys.
	input := "panes=4\nmodel.claude.orchestrator=fable\nmodel.codex.orchestrator=astra\nlayout=split\n"
	conf := writeConf(t, root, input)
	oldOut, oldErr := platform.Stdout, platform.Stderr
	var out, errOut bytes.Buffer
	platform.Stdout, platform.Stderr = &out, &errOut
	defer func() { platform.Stdout, platform.Stderr = oldOut, oldErr }()
	doctorFix("project", "", &core.Config{Entries: map[string]core.ConfigEntry{}}, env, root)
	got, err := os.ReadFile(conf)
	if err != nil {
		t.Fatal(err)
	}
	for _, key := range []string{"model.claude.orchestrator", "model.codex.orchestrator", "model_claude_orchestrator", "model_codex_orchestrator"} {
		if strings.Contains(string(got), key) {
			t.Errorf("the retired key %q survived the fix:\n%s", key, got)
		}
	}
	if core.FileKeyValue(conf, "model.claude.orchestrator") != "" {
		t.Errorf("FileKeyValue still reads the retired key:\n%s", got)
	}
	if !strings.Contains(string(got), "layout=split") {
		t.Errorf("an unrelated key was lost:\n%s", got)
	}
	if !strings.Contains(out.String(), "removed model.claude.orchestrator=fable") || !strings.Contains(out.String(), "removed model.codex.orchestrator=astra") {
		t.Errorf("the fix printed no removal notice:\n%s", out.String())
	}
	if errOut.String() != "" {
		t.Errorf("stderr=%q, want empty", errOut.String())
	}
}

func TestDoctorFixLeavesRetiredModelKeysInACustomGroupFile(t *testing.T) {
	// The role.planner.* precedent: a custom-group file is left unchanged,
	// the retired keys included.
	env, root := retiredModelFixEnv(t)
	input := "panes=4\nmodel.claude.orchestrator=fable\nlane.build.roles=implementer,reviewer\n"
	conf := writeConf(t, root, input)
	oldOut, oldErr := platform.Stdout, platform.Stderr
	var out, errOut bytes.Buffer
	platform.Stdout, platform.Stderr = &out, &errOut
	defer func() { platform.Stdout, platform.Stderr = oldOut, oldErr }()
	doctorFix("project", "", &core.Config{Entries: map[string]core.ConfigEntry{}}, env, root)
	after, err := os.ReadFile(conf)
	if err != nil {
		t.Fatal(err)
	}
	if string(after) != input {
		t.Errorf("the custom-group file changed:\n%q\nwant:\n%q", string(after), input)
	}
	if !strings.Contains(errOut.String(), "left the file unchanged") {
		t.Errorf("stderr=%q, want the unchanged notice", errOut.String())
	}
	if core.FileKeyValue(conf, "model.claude.orchestrator") != "fable" {
		t.Errorf("the retired key was dropped from a custom-group file:\n%s", after)
	}
}
