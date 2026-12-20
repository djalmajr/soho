package spawn

// SOH-866: one scrubbed Git environment for every spawn-side repository
// probe. The tests here cover the helper itself (every redirect key and the
// GIT_CONFIG_KEY_<n>/GIT_CONFIG_VALUE_<n> pairs go, whatever the case, and
// the lookalikes stay), the wiring of the three probes to it (the fake git
// records the environment it actually receives), and the probes' answers
// against real temporary repositories under each hostile variant named by
// the brief: every answer stays equal to the clean run's.

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/djalmajr/soho/internal/platform"
	"github.com/djalmajr/soho/internal/testutil/fakecli"
)

// gitEnvProbeHostileKeys are the hostile variants the brief names, spelled
// as the caller's inherited environment would carry them: the two redirect
// variables, the config-injection family (parameters and the count-enabled
// pair), a ceiling directory above the cwd, the lowercase spelling and the
// implicit work-tree opt-out.
func gitEnvProbeHostileKeys(other string) []string {
	return []string{
		"GIT_DIR=" + filepath.Join(other, ".git"),
		"GIT_WORK_TREE=" + other,
		"GIT_CONFIG_PARAMETERS='core.worktree=" + other + "'",
		"GIT_CONFIG_COUNT=1",
		"GIT_CONFIG_KEY_0=core.worktree",
		"GIT_CONFIG_VALUE_0=" + other,
		"GIT_CEILING_DIRECTORIES=" + filepath.Dir(other),
		"git_dir=" + filepath.Join(other, ".git"),
		"GIT_IMPLICIT_WORK_TREE=0",
	}
}

// TestGitEnvScrubRemovesEveryRedirectKey: scrubbedGitEnv removes every key
// of the production lists in any case, plus the GIT_CONFIG_KEY_<n>/
// GIT_CONFIG_VALUE_<n> pairs, and keeps the lookalikes and the non-Git
// environment; the input map is not modified.
func TestGitEnvScrubRemovesEveryRedirectKey(t *testing.T) {
	env := platform.Env{
		"PATH": "/keep/bin", "HOME": "/keep/home", "SOME_VAR": "keep",
		"GIT_CONFIGURE": "keep", "GIT_CONFIG_GLOBAL": "/keep/global",
		"GIT_CONFIG_NOSYSTEM": "1", "GIT_DIRX": "keep",
	}
	hostile := map[string]string{
		"GIT_CONFIG_PARAMETERS": "'core.worktree=/hostile'",
		"GIT_CONFIG_COUNT":      "2",
		"GIT_CONFIG_KEY_0":      "core.worktree",
		"GIT_CONFIG_VALUE_0":    "/hostile",
		"GIT_CONFIG_KEY_12":     "core.bare",
		"GIT_CONFIG_VALUE_12":   "true",
		"git_dir":               "/hostile/other/.git",
		"Git_Work_Tree":         "/hostile",
		"giT_coMmOn_diR":        "/hostile/common",
	}
	for _, key := range gitLocalEnvVars {
		hostile[key] = "/hostile"
	}
	for _, key := range gitDiscoveryEnvVars {
		hostile[key] = "/hostile"
	}
	for key, value := range hostile {
		env[key] = value
	}
	clean := scrubbedGitEnv(env)
	for key := range hostile {
		if value, ok := clean[key]; ok {
			t.Errorf("%s survived the scrub with %q", key, value)
		}
	}
	for key, want := range map[string]string{
		"PATH": "/keep/bin", "HOME": "/keep/home", "SOME_VAR": "keep",
		"GIT_CONFIGURE": "keep", "GIT_CONFIG_GLOBAL": "/keep/global",
		"GIT_CONFIG_NOSYSTEM": "1", "GIT_DIRX": "keep",
	} {
		if got := clean.Get(key); got != want {
			t.Errorf("%s = %q, want %q", key, got, want)
		}
	}
	for key := range hostile {
		if _, ok := env[key]; !ok {
			t.Errorf("the scrub modified the caller's environment: %s is gone", key)
		}
	}
}

// TestGitProbesReceiveTheScrubbedEnv is the wiring: each probe runs the fake
// git, which records the environment it was exec'd with, and the redirect
// keys the caller inherited are absent from every recorded call while the
// controls survive. A probe that passed the caller's environment, or a
// scrub that dropped one list entry or the config-pair handling, fails here.
func TestGitProbesReceiveTheScrubbedEnv(t *testing.T) {
	dir := t.TempDir()
	rules := []fakecli.Rule{
		{Argv: []string{"-C"}, ArgvPrefix: true},
		{Argv: []string{"rev-parse"}, ArgvPrefix: true},
	}
	captured := append(append([]string{}, gitLocalEnvVars...), gitDiscoveryEnvVars...)
	captured = append(captured, "GIT_CONFIG_KEY_0", "GIT_CONFIG_VALUE_0", "git_dir", "PATH", "HOME")
	if _, err := fakecli.InstallWithOptions(t, dir, "git", rules, fakecli.InstallOptions{CaptureEnv: captured}); err != nil {
		t.Fatal(err)
	}
	env := platform.Env{"PATH": dir, "HOME": t.TempDir(), "SOHO_FAKECLI_CONFIG": dir}
	for _, pair := range gitEnvProbeHostileKeys(filepath.Join(dir, "other")) {
		key, value, _ := strings.Cut(pair, "=")
		env[key] = value
	}
	cwd := filepath.Join(dir, "worker")
	if err := os.MkdirAll(cwd, 0700); err != nil {
		t.Fatal(err)
	}
	trustRootEnv(cwd, env, trustOwned)
	workerRepoRoot(env, cwd)
	crushProjectBoundary(env, cwd)
	calls, err := fakecli.ReadCalls(filepath.Join(dir, "git.calls.jsonl"))
	if err != nil {
		t.Fatal(err)
	}
	if len(calls) != 3 {
		t.Fatalf("recorded %d git calls, want one per probe (trust, repo_root, crush)", len(calls))
	}
	for i, call := range calls {
		for _, key := range captured {
			if key == "PATH" || key == "HOME" {
				if call.Env[key] == "" {
					t.Errorf("call %d: control %s did not reach git", i, key)
				}
				continue
			}
			if value, ok := call.Env[key]; ok {
				t.Errorf("call %d: %s=%q reached git", i, key, value)
			}
		}
	}
}

// TestTrustRootEnvHostileGitEnvKeepsTheCleanAnswer: against a real
// temporary repository, every hostile variant named by the brief leaves the
// trust-root probe's answer equal to the clean run's — including the
// lowercase git_dir and the config-injection family the old eight-key list
// did not cover.
func TestTrustRootEnvHostileGitEnvKeepsTheCleanAnswer(t *testing.T) {
	base, env := trustTestEnv(t)
	repo := trustRepo(t, base, "repo")
	other := trustRepo(t, base, "other")
	want, reason := trustRootEnv(repo, env, trustOwned)
	if reason != "" || want == "" {
		t.Fatalf("clean control: root=%q reason=%q", want, reason)
	}
	for _, pair := range gitEnvProbeHostileKeys(other) {
		name := strings.SplitN(pair, "=", 2)[0]
		t.Run(name, func(t *testing.T) {
			redirected := env.Clone()
			key, value, _ := strings.Cut(pair, "=")
			redirected[key] = value
			got, reason := trustRootEnv(repo, redirected, trustOwned)
			if got != want || reason != "" {
				t.Fatalf("%s changed the answer: root=%q reason=%q, want %q", name, got, reason, want)
			}
		})
	}
}

// TestWorkerRepoRootHostileGitEnvKeepsTheCleanAnswer: the same variants
// against the {repo_root} probe on a real repository.
func TestWorkerRepoRootHostileGitEnvKeepsTheCleanAnswer(t *testing.T) {
	root := t.TempDir()
	worker := filepath.Join(root, "worker")
	other := filepath.Join(root, "other")
	workerEnvProbeInitRepo(t, worker)
	workerEnvProbeInitRepo(t, other)
	clean := workerEnvProbeGitEnv(t)
	want := workerRepoRoot(clean, worker)
	if want == "" {
		t.Fatal("clean control answered nothing")
	}
	for _, pair := range gitEnvProbeHostileKeys(other) {
		name := strings.SplitN(pair, "=", 2)[0]
		t.Run(name, func(t *testing.T) {
			redirected := clean.Clone()
			key, value, _ := strings.Cut(pair, "=")
			redirected[key] = value
			got := workerRepoRoot(redirected, worker)
			if !workerEnvProbeSamePath(got, want) {
				t.Fatalf("%s changed the answer: root=%q, want %q", name, got, want)
			}
		})
	}
}

// TestCrushProjectBoundaryHostileGitEnvKeepsTheCleanAnswer: the crush
// boundary probe runs without -C, so an inherited GIT_DIR would answer for
// the caller's repository and move the boundary; every hostile variant
// leaves it at the worker repository's root.
func TestCrushProjectBoundaryHostileGitEnvKeepsTheCleanAnswer(t *testing.T) {
	root := t.TempDir()
	worker := filepath.Join(root, "worker")
	other := filepath.Join(root, "other")
	workerEnvProbeInitRepo(t, worker)
	workerEnvProbeInitRepo(t, other)
	clean := workerEnvProbeGitEnv(t)
	want := crushProjectBoundary(clean, worker)
	if !workerEnvProbeSamePath(want, worker) {
		t.Fatalf("clean control boundary = %q, want %q", want, worker)
	}
	for _, pair := range gitEnvProbeHostileKeys(other) {
		name := strings.SplitN(pair, "=", 2)[0]
		t.Run(name, func(t *testing.T) {
			redirected := clean.Clone()
			key, value, _ := strings.Cut(pair, "=")
			redirected[key] = value
			got := crushProjectBoundary(redirected, worker)
			if !workerEnvProbeSamePath(got, worker) {
				t.Fatalf("%s moved the boundary: got %q, want %q", name, got, worker)
			}
		})
	}
}
