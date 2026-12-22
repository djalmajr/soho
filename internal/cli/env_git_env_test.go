package cli

import (
	"path/filepath"
	"strings"
	"testing"

	"github.com/djalmajr/soho/internal/platform"
	"github.com/djalmajr/soho/internal/testutil"
)

// TestSoh879EnvVersionReadsTheSkillDirLog holds that, without a build-info
// revision, `soho env` names the skill dir's own last commit even when the
// caller inherits a Git environment pointing at another repository.
func TestSoh879EnvVersionReadsTheSkillDirLog(t *testing.T) {
	old := readEnvBuildInfo
	readEnvBuildInfo = func() envBuildInfo { return envBuildInfo{} }
	t.Cleanup(func() { readEnvBuildInfo = old })

	root := t.TempDir()
	skill := filepath.Join(root, "skill")
	soh879InitRepo(t, skill)
	other := filepath.Join(root, "other")
	soh879InitRepo(t, other)
	soh879Git(t, other, "commit", "-q", "--allow-empty", "-m", "other repository")
	want := strings.TrimSpace(soh879GitOutput(t, skill, "log", "-1", "--format=%h"))
	foreign := strings.TrimSpace(soh879GitOutput(t, other, "log", "-1", "--format=%h"))
	if want == foreign {
		t.Fatalf("fixture repositories share the head %s", want)
	}

	env := platform.Env{}
	for _, kv := range testutil.CleanEnv(t) {
		if k, v, ok := strings.Cut(kv, "="); ok {
			env[k] = v
		}
	}
	env["SOHO_SKILL_DIR"] = skill
	for k, v := range soh879HostileGitKeys(other) {
		env[k] = v
	}
	got := sohoEnvVersion(env)
	if !strings.HasPrefix(got, want+" ") {
		t.Fatalf("sohoEnvVersion = %q, want the skill dir's head %s (the other repository's is %s)", got, want, foreign)
	}
}
