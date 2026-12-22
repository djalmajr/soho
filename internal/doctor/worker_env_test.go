package doctor

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/djalmajr/soho/internal/core"
	"github.com/djalmajr/soho/internal/platform"
)

// workerEnvFixture holds the resolved fixture paths of one doctor run over
// fixture configuration files.
type workerEnvFixture struct {
	env         platform.Env
	projectFile string
	userFile    string
	skillDir    string
}

// workerEnvDoctor runs the real configuration loader over the fixture files
// on disk (defaults, user and project layers) and returns the doctor output.
// An empty body leaves the file absent. Every fixture stays under
// t.TempDir(): no real state dir, Herdr, repository or home is read or
// written, and the run's environment points HOME, XDG_CONFIG_HOME, PATH and
// the state dir at that directory.
func workerEnvDoctor(t *testing.T, user, project, defaults string, extra ...platform.Env) (string, workerEnvFixture) {
	t.Helper()
	root := t.TempDir()
	home := filepath.Join(root, "home")
	projectDir := filepath.Join(root, "project")
	skill := filepath.Join(root, "skill")
	env := platform.Env{
		"HOME": home, "USERPROFILE": home, "XDG_CONFIG_HOME": filepath.Join(home, ".config"),
		"PATH": filepath.Join(root, "bin"), "SOHO_DIR": filepath.Join(root, "state"), "SOHO_SKILL_DIR": skill,
	}
	for _, over := range extra {
		for name, value := range over {
			env[name] = value
		}
	}
	write := func(file, body string) {
		t.Helper()
		if body == "" {
			return
		}
		if err := os.MkdirAll(filepath.Dir(file), 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(file, []byte(body), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	write(filepath.Join(skill, "config.defaults"), defaults)
	f := workerEnvFixture{
		env:         env,
		userFile:    core.EffectiveUserConfigFile(platform.Current(), env, core.UserSelection{}),
		projectFile: filepath.Join(projectDir, ".agents", "soho.conf"),
		skillDir:    skill,
	}
	write(f.userFile, user)
	write(f.projectFile, project)
	ctx := core.LoadConfig(env, projectDir)
	var out strings.Builder
	DoctorCheck(&ctx, env, projectDir, &out)
	return out.String(), f
}

// workerEnvWarnings returns the doctor's worker-environment lines, each with
// its "warn   " prefix, in output order.
func workerEnvWarnings(out string) []string {
	var lines []string
	for _, line := range strings.Split(out, "\n") {
		if strings.Contains(line, "worker.env") || strings.Contains(line, "worker environment") {
			lines = append(lines, line)
		}
	}
	return lines
}

// TestDoctorWorkerEnvReservedNameWarns proves the reserved-name case: a
// credential or identity name the spawn refuses is warned once, naming the
// project file and the key, and never the value behind it.
func TestDoctorWorkerEnvReservedNameWarns(t *testing.T) {
	out, f := workerEnvDoctor(t, "", "worker.env.PATH=hidden-value-1\n", "")
	lines := workerEnvWarnings(out)
	if len(lines) != 1 {
		t.Fatalf("want one worker.env warning, got %d:\n%s", len(lines), out)
	}
	if !strings.HasPrefix(lines[0], "warn   config: "+f.projectFile+": ") {
		t.Errorf("warning does not name the project file:\ngot  %s\nwant prefix %q", lines[0], "warn   config: "+f.projectFile+": ")
	}
	if !strings.Contains(lines[0], "worker.env.PATH is a reserved name") {
		t.Errorf("warning lost the reserved-name reason: %s", lines[0])
	}
	if strings.Contains(out, "hidden-value-1") {
		t.Errorf("the warning printed the value: %s", out)
	}
}

// TestDoctorWorkerEnvMalformedNameWarns proves the malformed-name case: a
// NAME outside the grammar is refused by the family's own rule and warned
// with that rule's reason, in the file's own spelling.
func TestDoctorWorkerEnvMalformedNameWarns(t *testing.T) {
	out, _ := workerEnvDoctor(t, "", "worker.env.foo=1\nworker.env.BUILD-DIR=/x\n", "")
	lines := workerEnvWarnings(out)
	if len(lines) != 2 {
		t.Fatalf("want two worker.env warnings, got %d:\n%s", len(lines), out)
	}
	for _, line := range lines {
		if !strings.Contains(line, "is not a valid key: NAME must match ^[A-Z_][A-Z0-9_]*$") {
			t.Errorf("warning lost the grammar reason: %s", line)
		}
	}
	if !strings.Contains(out, "worker.env.foo is not a valid key") || !strings.Contains(out, "worker.env.BUILD-DIR is not a valid key") {
		t.Errorf("warning does not name both keys as written:\n%s", out)
	}
}

// TestDoctorWorkerEnvEmptyNameWarns proves the empty-name case: the family
// prefix with no NAME is a key the spawn refuses, not a key to ignore.
func TestDoctorWorkerEnvEmptyNameWarns(t *testing.T) {
	out, _ := workerEnvDoctor(t, "", "worker.env.=1\n", "")
	lines := workerEnvWarnings(out)
	if len(lines) != 1 {
		t.Fatalf("want one worker.env warning, got %d:\n%s", len(lines), out)
	}
	if !strings.Contains(lines[0], "worker.env. is not a valid key") {
		t.Errorf("warning does not name the empty key: %s", lines[0])
	}
}

// TestDoctorWorkerEnvWrongPrefixWarns proves the SOH-867 case: a key whose
// prefix is wrong but whose normalized key lands in the family prefix the
// loader reads is warned with the outcome the spawn gives it — the refusal
// on every transport — not with a claim that the worker receives it.
func TestDoctorWorkerEnvWrongPrefixWarns(t *testing.T) {
	out, _ := workerEnvDoctor(t, "", "worker-env.TOOL_OUTPUT_DIR=hidden-value-2\n", "")
	lines := workerEnvWarnings(out)
	if len(lines) != 1 {
		t.Fatalf("want one worker.env warning, got %d:\n%s", len(lines), out)
	}
	want := "worker-env.TOOL_OUTPUT_DIR is not a worker.env key; the family is spelled worker.env.<NAME>; the spawn refuses the key with exit 2"
	if !strings.Contains(lines[0], want) {
		t.Errorf("warning does not state the spawn's outcome:\ngot  %s\nwant %s", lines[0], want)
	}
	if strings.Contains(out, "hidden-value-2") {
		t.Errorf("the warning printed the value: %s", out)
	}
}

// TestDoctorWorkerEnvStoredSpellingWarns is the second SOH-867 spelling:
// the loader's own stored key written into a file resolves into the family
// and is refused, so the doctor says so instead of calling it valid.
func TestDoctorWorkerEnvStoredSpellingWarns(t *testing.T) {
	out, _ := workerEnvDoctor(t, "", "worker_env_BUILD_DIR=hidden-value-9\n", "")
	lines := workerEnvWarnings(out)
	if len(lines) != 1 {
		t.Fatalf("want one worker.env warning, got %d:\n%s", len(lines), out)
	}
	if !strings.Contains(lines[0], "worker_env_BUILD_DIR is not a worker.env key") {
		t.Errorf("warning does not name the stored spelling: %s", lines[0])
	}
	if strings.Contains(out, "hidden-value-9") {
		t.Errorf("the warning printed the value: %s", out)
	}
}

// TestDoctorWorkerEnvUserFileWarnsHomeRelative proves the user file is read
// too and its warning names the file home-relative, like the override
// warning, so no machine home reaches the output.
func TestDoctorWorkerEnvUserFileWarnsHomeRelative(t *testing.T) {
	out, f := workerEnvDoctor(t, "worker.env.HOME=hidden-value-3\n", "", "")
	lines := workerEnvWarnings(out)
	if len(lines) != 1 {
		t.Fatalf("want one worker.env warning, got %d:\n%s", len(lines), out)
	}
	if !strings.Contains(lines[0], "config: ~/.config/soho/config: worker.env.HOME is a reserved name") {
		t.Errorf("warning does not name the user file and the key: %s", lines[0])
	}
	if strings.Contains(out, f.env["HOME"]) {
		t.Errorf("the warning printed the machine home: %s", out)
	}
	if strings.Contains(out, "hidden-value-3") {
		t.Errorf("the warning printed the value: %s", out)
	}
}

// TestDoctorWorkerEnvValidKeysStayQuiet is the control: the family's own
// spelling of a valid NAME, a key outside the family and a {repo_root}
// value draw no warning.
func TestDoctorWorkerEnvValidKeysStayQuiet(t *testing.T) {
	out, _ := workerEnvDoctor(t, "", "worker.env.TOOL_OUTPUT_DIR={repo_root}/.tmp/tool-output\nworker.env.BUILD_DIR=/quiet-value-1\nlane.build.kind=pi\n", "")
	if lines := workerEnvWarnings(out); len(lines) != 0 {
		t.Fatalf("valid configuration warned:\n%s", strings.Join(lines, "\n"))
	}
	if strings.Contains(out, "quiet-value-1") {
		t.Fatalf("a valid key printed its value: %s", out)
	}
}

// TestDoctorWorkerEnvWarnsOncePerKey proves the once-per-key bound: a key
// written twice in one file warns once, naming the key.
func TestDoctorWorkerEnvWarnsOncePerKey(t *testing.T) {
	out, _ := workerEnvDoctor(t, "", "worker.env.PATH=hidden-value-5\nworker.env.PATH=hidden-value-6\n", "")
	lines := workerEnvWarnings(out)
	if len(lines) != 1 {
		t.Fatalf("want one warning for the repeated key, got %d:\n%s", len(lines), out)
	}
	if strings.Contains(out, "hidden-value-5") || strings.Contains(out, "hidden-value-6") {
		t.Errorf("a warning printed a value: %s", out)
	}
}

// TestDoctorWorkerEnvAlternateSpellingsWarnOncePerNormalizedKey is F1's
// duplicate side: the two spellings of one bad key collapse into the one
// normalized key the spawn resolves, so the doctor says it once.
func TestDoctorWorkerEnvAlternateSpellingsWarnOncePerNormalizedKey(t *testing.T) {
	out, _ := workerEnvDoctor(t, "", "worker.env.PATH=hidden-value-10\nworker_env_PATH=hidden-value-11\n", "")
	lines := workerEnvWarnings(out)
	if len(lines) != 1 {
		t.Fatalf("want one warning for the two spellings of one key, got %d:\n%s", len(lines), out)
	}
	if !strings.Contains(lines[0], "worker_env_PATH") {
		t.Errorf("warning does not name the winning raw key: %s", lines[0])
	}
	if strings.Contains(out, "hidden-value-10") || strings.Contains(out, "hidden-value-11") {
		t.Errorf("a warning printed a value: %s", out)
	}
}

// TestDoctorWorkerEnvShadowedBadKeyStaysQuiet is F1's precedence side: the
// spawn reads the merged configuration, so a bad key a higher layer shadows
// is not a refusal and the doctor stays quiet about it, while the same key
// with the winning layer's own bad spelling warns.
func TestDoctorWorkerEnvShadowedBadKeyStaysQuiet(t *testing.T) {
	out, _ := workerEnvDoctor(t, "worker.env.BUILD-DIR=hidden-value-12\n", "worker.env.BUILD_DIR=/x\n", "")
	if lines := workerEnvWarnings(out); len(lines) != 0 {
		t.Fatalf("a shadowed bad key warned:\n%s", strings.Join(lines, "\n"))
	}
	if strings.Contains(out, "hidden-value-12") {
		t.Fatalf("the shadowed key's value reached the output: %s", out)
	}
}

// TestDoctorWorkerEnvWarnsForTheWinningLayer proves the doctor follows the
// resolver's layers, not one file: a bad key the skill defaults carry and no
// higher layer shadows is a spawn refusal too, and the line names that file.
func TestDoctorWorkerEnvWarnsForTheWinningLayer(t *testing.T) {
	out, f := workerEnvDoctor(t, "", "", "worker.env.PATH=hidden-value-13\n")
	lines := workerEnvWarnings(out)
	if len(lines) != 1 {
		t.Fatalf("want one worker.env warning, got %d:\n%s", len(lines), out)
	}
	if !strings.Contains(lines[0], f.skillDir) || !strings.Contains(lines[0], "worker.env.PATH is a reserved name") {
		t.Errorf("warning does not name the winning layer's file and key: %s", lines[0])
	}
}

// TestDoctorWorkerEnvReadsNoEnvironmentLayer proves the boundary the doctor
// keeps: the SOHO_WORKER_ENV_ environment layer has no file to name, so the
// check reports file keys only.
func TestDoctorWorkerEnvReadsNoEnvironmentLayer(t *testing.T) {
	fromEnv, _ := workerEnvDoctor(t, "", "", "", platform.Env{"SOHO_WORKER_ENV_PATH": "hidden-value-14"})
	if lines := workerEnvWarnings(fromEnv); len(lines) != 0 {
		t.Fatalf("the environment layer warned:\n%s", strings.Join(lines, "\n"))
	}
	if strings.Contains(fromEnv, "hidden-value-14") {
		t.Fatalf("the environment value reached the output: %s", fromEnv)
	}
}
