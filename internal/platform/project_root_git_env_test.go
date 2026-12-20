package platform

// SOH-879: ProjectRoot and StateProjectRoot are the resolvers every state
// path flows through — core.StateRoot appends a .gitignore rule into the
// resolved repository — and runGit scrubs the environment for both, so the
// cwd's own repository is resolved under a hostile environment. The tests
// build two real repositories under t.TempDir() and follow the strict
// tests' fixture rules: a restricted fixture environment (PATH, HOME and
// the system-config opt-out the scrub keeps), no environment reads outside
// the archtest test-environment boundary, and the root cache reset around
// every resolution — the cache key does not carry every redirect variable,
// so a variant must never read another variant's cached answer.

import (
	"os"
	"os/exec"
	"path/filepath"
	"testing"
)

// gitEnvHostileVariant is one hostile environment the resolvers must
// survive: env entries added to the clean fixture environment, resolved at
// cwd unless cwd overrides the repository root.
type gitEnvHostileVariant struct {
	name string
	env  map[string]string
	cwd  string
}

func gitEnvFixtureGit(t *testing.T) string {
	t.Helper()
	git, err := exec.LookPath("git")
	if err != nil {
		t.Skipf("git unavailable: %v", err)
	}
	return git
}

// gitEnvHostileBase is the restricted fixture environment for the fixture's
// git and for the resolvers: the directory of the git on PATH, a temporary
// HOME (and USERPROFILE), and GIT_CONFIG_NOSYSTEM — which the scrub keeps,
// so the resolvers still see it.
func gitEnvHostileBase(t *testing.T) Env {
	t.Helper()
	home := t.TempDir()
	return Env{
		"PATH":                filepath.Dir(gitEnvFixtureGit(t)),
		"HOME":                home,
		"USERPROFILE":         home,
		"GIT_CONFIG_NOSYSTEM": "1",
	}
}

// gitEnvHostileRepo initializes a real repository under dir with the
// restricted fixture environment only, so no inherited Git state leaks into
// the fixture.
func gitEnvHostileRepo(t *testing.T, dir string) {
	t.Helper()
	cmd := exec.Command(gitEnvFixtureGit(t), "init", "-q", dir)
	cmd.Env = gitEnvHostileBase(t).List()
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("git init %s: %v: %s", dir, err, out)
	}
}

// gitEnvHostileVariants are the hostile redirect class against the pair of
// repositories: the two redirect variables, the config-injection family
// (parameters and the count-enabled pair), the discovery guard, and the
// lowercase spelling of the redirect variable. The ceiling variant runs
// from a subdirectory so the ceiling above it actually stops the walk.
func gitEnvHostileVariants(t *testing.T, repo, other string) []gitEnvHostileVariant {
	t.Helper()
	sub := filepath.Join(repo, "sub")
	if err := os.Mkdir(sub, 0o700); err != nil {
		t.Fatal(err)
	}
	return []gitEnvHostileVariant{
		{name: "GIT_DIR", env: map[string]string{"GIT_DIR": filepath.Join(other, ".git")}},
		{name: "GIT_WORK_TREE", env: map[string]string{"GIT_WORK_TREE": other}},
		{name: "GIT_CONFIG_PARAMETERS", env: map[string]string{"GIT_CONFIG_PARAMETERS": "'core.worktree=" + other + "'"}},
		{name: "GIT_CONFIG_PAIRS", env: map[string]string{
			"GIT_CONFIG_COUNT":   "1",
			"GIT_CONFIG_KEY_0":   "core.worktree",
			"GIT_CONFIG_VALUE_0": other,
		}},
		{name: "GIT_CEILING_DIRECTORIES", env: map[string]string{"GIT_CEILING_DIRECTORIES": repo}, cwd: sub},
		{name: "git_dir_lowercase", env: map[string]string{"git_dir": filepath.Join(other, ".git")}},
	}
}

// resolveUnderHostileEnv runs one resolver with the root cache cleared
// around it, so every variant resolves through the real git probe.
func resolveUnderHostileEnv(t *testing.T, resolve func(Env, string) string, env Env, cwd string) string {
	t.Helper()
	resetRootCacheForTests()
	t.Cleanup(resetRootCacheForTests)
	return resolve(env, cwd)
}

// gitEnvSameDir compares two answers as the same directory. On macOS the
// temp root is reached through the /var → /private/var symlink, and the
// state resolver keeps the unresolved spelling when Git answers
// --git-common-dir relative to a subdirectory cwd (pre-existing
// stateRootResolve behavior, orthogonal to the environment: the same
// divergence shows on a clean run). A redirected answer is another
// repository's directory and still differs.
func gitEnvSameDir(a, b string) bool {
	ra, err := filepath.EvalSymlinks(a)
	if err != nil {
		ra = a
	}
	rb, err := filepath.EvalSymlinks(b)
	if err != nil {
		rb = b
	}
	return ra == rb
}

// TestProjectRootHostileGitEnvKeepsTheCwdRepository: with GIT_DIR and
// GIT_WORK_TREE aimed at another repository, core.worktree injected through
// the config-injection family, the discovery guard above the cwd and the
// lowercase redirect spelling, ProjectRoot still resolves the cwd's own
// repository.
func TestProjectRootHostileGitEnvKeepsTheCwdRepository(t *testing.T) {
	base := t.TempDir()
	repo := filepath.Join(base, "repo")
	other := filepath.Join(base, "other")
	gitEnvHostileRepo(t, repo)
	gitEnvHostileRepo(t, other)
	want, err := filepath.EvalSymlinks(repo)
	if err != nil {
		t.Fatal(err)
	}
	clean := gitEnvHostileBase(t)
	if got := resolveUnderHostileEnv(t, ProjectRoot, clean, repo); !gitEnvSameDir(got, want) {
		t.Fatalf("clean control: root=%q, want %q", got, want)
	}
	for _, variant := range gitEnvHostileVariants(t, repo, other) {
		t.Run(variant.name, func(t *testing.T) {
			cwd := repo
			if variant.cwd != "" {
				cwd = variant.cwd
			}
			env := clean.Clone()
			for key, value := range variant.env {
				env[key] = value
			}
			if got := resolveUnderHostileEnv(t, ProjectRoot, env, cwd); !gitEnvSameDir(got, want) {
				t.Fatalf("%s redirected the root: got %q, want %q", variant.name, got, want)
			}
		})
	}
}

// TestStateProjectRootHostileGitEnvKeepsTheCwdRepository: the same hostile
// class against StateProjectRoot — the resolver core.StateRoot builds its
// .gitignore write on.
func TestStateProjectRootHostileGitEnvKeepsTheCwdRepository(t *testing.T) {
	base := t.TempDir()
	repo := filepath.Join(base, "repo")
	other := filepath.Join(base, "other")
	gitEnvHostileRepo(t, repo)
	gitEnvHostileRepo(t, other)
	want, err := filepath.EvalSymlinks(repo)
	if err != nil {
		t.Fatal(err)
	}
	clean := gitEnvHostileBase(t)
	if got := resolveUnderHostileEnv(t, StateProjectRoot, clean, repo); !gitEnvSameDir(got, want) {
		t.Fatalf("clean control: root=%q, want %q", got, want)
	}
	for _, variant := range gitEnvHostileVariants(t, repo, other) {
		t.Run(variant.name, func(t *testing.T) {
			cwd := repo
			if variant.cwd != "" {
				cwd = variant.cwd
			}
			env := clean.Clone()
			for key, value := range variant.env {
				env[key] = value
			}
			if got := resolveUnderHostileEnv(t, StateProjectRoot, env, cwd); !gitEnvSameDir(got, want) {
				t.Fatalf("%s redirected the state root: got %q, want %q", variant.name, got, want)
			}
		})
	}
}

// TestProjectRootAndStateProjectRootTraceEnvWritesNoTraceFile: an
// inherited GIT_TRACE naming a file writes no trace file from either
// resolver — runGit scrubs it before Git starts — and both still resolve
// the cwd's own repository.
func TestProjectRootAndStateProjectRootTraceEnvWritesNoTraceFile(t *testing.T) {
	base := t.TempDir()
	repo := filepath.Join(base, "repo")
	gitEnvHostileRepo(t, repo)
	want, err := filepath.EvalSymlinks(repo)
	if err != nil {
		t.Fatal(err)
	}
	trace := filepath.Join(base, "probe.trace")
	env := gitEnvHostileBase(t)
	env["GIT_TRACE"] = trace
	if got := resolveUnderHostileEnv(t, ProjectRoot, env, repo); !gitEnvSameDir(got, want) {
		t.Fatalf("GIT_TRACE changed the project root: got %q, want %q", got, want)
	}
	if got := resolveUnderHostileEnv(t, StateProjectRoot, env, repo); !gitEnvSameDir(got, want) {
		t.Fatalf("GIT_TRACE changed the state root: got %q, want %q", got, want)
	}
	if _, err := os.Stat(trace); !os.IsNotExist(err) {
		t.Fatalf("GIT_TRACE=%s reached git: the trace file exists (stat err=%v)", trace, err)
	}
}
