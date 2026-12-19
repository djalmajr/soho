package dispatch

// SOH-597 (stage 1): the scope lint. Every lint case runs against a
// throwaway git repository the test creates and commits (git init and commits
// in the test, as the brief asks), in a hermetic environment: HOME,
// USERPROFILE, XDG_CONFIG_HOME, TMPDIR and PATH point at the fixture and the
// GIT_* routing variables stay pinned, so the run never reads the real
// home or the real repository.

import (
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	"github.com/djalmajr/soho/internal/core"
	"github.com/djalmajr/soho/internal/platform"
	"github.com/djalmajr/soho/internal/testutil/fakecli"
)

// scopeFixtureRepo creates a git repository holding the files (slash paths to
// contents) in one commit and returns the repo path and the hermetic
// environment the lint runs with.
func scopeFixtureRepo(t *testing.T, files map[string]string) (string, platform.Env) {
	t.Helper()
	git, err := exec.LookPath("git")
	if err != nil {
		t.Fatal(err)
	}
	root := t.TempDir()
	repo := filepath.Join(root, "repo")
	if err := os.MkdirAll(repo, 0700); err != nil {
		t.Fatal(err)
	}
	env := platform.Env{"PATH": filepath.Dir(git), "HOME": root, "USERPROFILE": root, "XDG_CONFIG_HOME": root, "TMPDIR": root, "GIT_CONFIG_NOSYSTEM": "1", "GIT_CONFIG_GLOBAL": os.DevNull, "GIT_AUTHOR_NAME": "Fixture", "GIT_AUTHOR_EMAIL": "fixture@example.invalid", "GIT_COMMITTER_NAME": "Fixture", "GIT_COMMITTER_EMAIL": "fixture@example.invalid"}
	run := func(args ...string) {
		c := exec.Command(git, append([]string{"-C", repo}, args...)...)
		c.Env = env.List()
		out, err := c.CombinedOutput()
		if err != nil {
			t.Fatalf("git %v: %v %s", args, err, out)
		}
	}
	run("init", "-q")
	for _, name := range sortedFileNames(files) {
		p := filepath.Join(repo, filepath.FromSlash(name))
		if err := os.MkdirAll(filepath.Dir(p), 0700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, []byte(files[name]), 0600); err != nil {
			t.Fatal(err)
		}
	}
	run("add", "-A")
	run("commit", "-qm", "fixture")
	return repo, env
}

func sortedFileNames(files map[string]string) []string {
	names := make([]string, 0, len(files))
	for name := range files {
		names = append(names, name)
	}
	for i := 1; i < len(names); i++ {
		for j := i; j > 0 && names[j] < names[j-1]; j-- {
			names[j], names[j-1] = names[j-1], names[j]
		}
	}
	return names
}

// scopeFixtureBrief writes a complete brief file — every section the edit
// lint requires, so a clean case really is clean — whose Worktree: line names
// the repo and whose scope lines sit at column 0, and returns the file path
// and the 1-based line number of the first scope line.
func scopeFixtureBrief(t *testing.T, repo string, owned, scope []string) (string, int) {
	t.Helper()
	var b strings.Builder
	fmt.Fprintf(&b, "Worktree: %s\n\n# Brief — scope fixture\n\n## Goal\n\nFixture goal.\n", repo)
	scopeLine := 8
	for _, line := range scope {
		fmt.Fprintf(&b, "%s\n", line)
	}
	fmt.Fprintf(&b, "\n## Expected result\n\nFixture result.\n\n## Owned files\n")
	for _, item := range owned {
		fmt.Fprintf(&b, "- %s\n", item)
	}
	fmt.Fprintf(&b, "\n## Forbidden\n\nNo commit/push.\n\n## Report\n\nFixture report.\n")
	file := filepath.Join(t.TempDir(), "brief.md")
	if err := os.WriteFile(file, []byte(b.String()), 0600); err != nil {
		t.Fatal(err)
	}
	return file, scopeLine
}

func scopeLintCtx() *core.Config {
	return &core.Config{Entries: map[string]core.ConfigEntry{}}
}

// TestScopeLintSKE823 is the brief's SKE-823 case: the query finds six
// files, Owned lists two, and the lint names the four outside — warn warns
// and strict refuses through the same fault list, off runs nothing.
func TestScopeLintSKE823(t *testing.T) {
	repo, env := scopeFixtureRepo(t, map[string]string{
		"cmd/install/install.go":      "package install // installer\n",
		"cmd/install/install_test.go": "package install // installer test\n",
		"internal/install/doc.go":     "package install // installer\n",
		"internal/install/runner.go":  "package install // installer\n",
		"docs/install.md":             "installer docs\n",
		"scripts/install.sh":          "# installer script\n",
	})
	owned := []string{"cmd/install/install.go", "cmd/install/install_test.go"}
	file, line := scopeFixtureBrief(t, repo, owned, []string{"Scope query: git grep -l installer"})
	want := fmt.Sprintf("Scope query line %d finds 4 path(s) outside Owned files: docs/install.md, internal/install/doc.go, internal/install/runner.go, scripts/install.sh", line)
	for _, mode := range []string{"warn", "strict"} {
		env["SOHO_BRIEF_LINT"] = mode
		got := BriefLintFindings(file, scopeLintCtx(), env, BriefLintOptions{})
		if got.Mode != mode || !strings.Contains(got.MissingMessage, want) {
			t.Errorf("%s: MissingMessage = %q, Warnings = %#v, want the fault to contain %q", mode, got.MissingMessage, got.Warnings, want)
		}
	}
	env["SOHO_BRIEF_LINT"] = "off"
	got := BriefLintFindings(file, scopeLintCtx(), env, BriefLintOptions{})
	if got.MissingMessage != "" || len(got.Warnings) != 0 {
		t.Errorf("off: %#v, want no findings and no warnings", got)
	}
}

// TestScopeLintSKE818 is the brief's SKE-818 case: Removes names an
// identifier a test file outside Owned still uses, and the lint names it.
func TestScopeLintSKE818(t *testing.T) {
	repo, env := scopeFixtureRepo(t, map[string]string{
		"internal/user/user.go":      "package user\n\nfunc provisionUser() {}\n",
		"internal/user/user_test.go": "package user\n\nimport \"testing\"\n\nfunc TestProvision(t *testing.T) {\n\tprovisionUser()\n}\n",
	})
	env["SOHO_BRIEF_LINT"] = "warn"
	file, _ := scopeFixtureBrief(t, repo, []string{"internal/user/user.go"}, []string{"Removes: provisionUser"})
	got := BriefLintFindings(file, scopeLintCtx(), env, BriefLintOptions{})
	wantFinding := fmt.Sprintf("Removes 'provisionUser' is still used in 1 path(s) outside Owned files: internal/user/user_test.go")
	if !strings.Contains(got.MissingMessage, wantFinding) {
		t.Errorf("MissingMessage = %q, want it to contain %q", got.MissingMessage, wantFinding)
	}
	env["SOHO_BRIEF_LINT"] = "strict"
	got = BriefLintFindings(file, scopeLintCtx(), env, BriefLintOptions{})
	if !strings.Contains(got.MissingMessage, wantFinding) {
		t.Errorf("strict: MissingMessage = %q, want it to contain %q", got.MissingMessage, wantFinding)
	}
}

// TestScopeLintQueryGetsPathsOnly proves the lint adds -l to a git grep: the
// query below carries neither -l nor -z and still answers with paths only —
// without the added -l the entries would be matched lines, not paths, and
// the fault would name them instead of b.txt.
func TestScopeLintQueryGetsPathsOnly(t *testing.T) {
	repo, env := scopeFixtureRepo(t, map[string]string{
		"a.txt": "installer a\n",
		"b.txt": "installer b\n",
	})
	env["SOHO_BRIEF_LINT"] = "strict"
	file, line := scopeFixtureBrief(t, repo, []string{"a.txt"}, []string{"Scope query: git grep installer"})
	got := BriefLintFindings(file, scopeLintCtx(), env, BriefLintOptions{})
	want := fmt.Sprintf("Scope query line %d finds 1 path(s) outside Owned files: b.txt", line)
	if !strings.Contains(got.MissingMessage, want) {
		t.Errorf("MissingMessage = %q, want it to contain %q", got.MissingMessage, want)
	}
}

// TestScopeLintOwnedCoverage proves the brief's "tudo dentro do Owned (por
// caminho, diretório ou glob) não gera falta": in strict mode a clean case
// really is clean — the fault list stays empty. The items follow the
// SOH-585 grammar the comparison reads: a bare word is prose, a directory
// item carries the slash ("internal/sub" or "internal/").
func TestScopeLintOwnedCoverage(t *testing.T) {
	repo, env := scopeFixtureRepo(t, map[string]string{
		"internal/sub/b.go":      "package sub // installer b\n",
		"internal/sub/deep/c.go": "package deep // installer c\n",
		"root.txt":               "installer root\n",
	})
	env["SOHO_BRIEF_LINT"] = "strict"
	for _, tc := range []struct {
		name  string
		owned []string
	}{
		{name: "exact paths", owned: []string{"internal/sub/b.go", "internal/sub/deep/c.go", "root.txt"}},
		{name: "directories containing the paths", owned: []string{"internal/sub", "root.txt"}},
		{name: "folder entries with the trailing slash", owned: []string{"internal/", "root.txt"}},
		{name: "globs", owned: []string{"internal/**/*.go", "root.txt"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			file, _ := scopeFixtureBrief(t, repo, tc.owned, []string{"Scope query: git grep -l installer"})
			got := BriefLintFindings(file, scopeLintCtx(), env, BriefLintOptions{})
			if got.MissingMessage != "" {
				t.Errorf("MissingMessage = %q, want empty: every found path is inside Owned", got.MissingMessage)
			}
			for _, warning := range got.Warnings {
				if strings.Contains(warning, "Scope query") {
					t.Errorf("Warnings = %q, want no scope warning", warning)
				}
			}
		})
	}
}

// scopeExitOne runs an absent grep in repo and returns the error git grep
// reports there: a real *exec.ExitError with code 1, the code Windows gives a
// killed process (SOH-636).
func scopeExitOne(t *testing.T, repo string, env platform.Env) error {
	t.Helper()
	git, err := exec.LookPath("git")
	if err != nil {
		t.Fatal(err)
	}
	cmd := exec.Command(git, "-C", repo, "grep", "-l", "-F", "-e", "soho-fixture-absent-identifier")
	cmd.Env = env.List()
	err = cmd.Run()
	var exitErr *exec.ExitError
	if err == nil || !errors.As(err, &exitErr) || exitErr.ExitCode() != 1 {
		t.Fatalf("git grep of an absent identifier = %v, want an *exec.ExitError with code 1", err)
	}
	return err
}

// scopeGitFailure runs a git command that fails with a code other than 1 and
// returns its error, the control of the exit-1 distinction.
func scopeGitFailure(t *testing.T, repo string, env platform.Env) error {
	t.Helper()
	git, err := exec.LookPath("git")
	if err != nil {
		t.Fatal(err)
	}
	cmd := exec.Command(git, "-C", repo, "rev-parse", "--verify", "refs/heads/soho-fixture-absent")
	cmd.Env = env.List()
	err = cmd.Run()
	var exitErr *exec.ExitError
	if err == nil || !errors.As(err, &exitErr) || exitErr.ExitCode() <= 1 {
		t.Fatalf("git rev-parse of an absent ref = %v, want an *exec.ExitError with code above 1", err)
	}
	return err
}

// TestScopeQueryStopClassifiesExitOne is SOH-636's platform-independent
// regression: a killed process and a genuine no-match grep both report exit
// code 1, and only the expired deadline tells them apart. The exit-1 error is
// a real *exec.ExitError from git grep — the code Windows reports for a
// killed process — so the old ordering fails here on macOS too.
func TestScopeQueryStopClassifiesExitOne(t *testing.T) {
	repo, env := scopeFixtureRepo(t, map[string]string{"a.txt": "installer a\n"})
	exitOne := scopeExitOne(t, repo, env)
	failure := scopeGitFailure(t, repo, env)
	const timeout = 5 * time.Second
	for _, tc := range []struct {
		name      string
		waitErr   error
		timedOut  bool
		stderr    string
		stopped   string
		gitErr    string
		errorText bool
	}{
		{name: "exit 1 after the deadline expired is the timeout", waitErr: exitOne, timedOut: true, stopped: "5s timeout"},
		{name: "exit 1 without a timeout is no match", waitErr: exitOne},
		{name: "a clean exit is no stop", waitErr: nil},
		{name: "another code is a git failure", waitErr: failure, stderr: "fatal: fixture failure\nmore\n", gitErr: "fatal: fixture failure"},
		{name: "a failure without stderr falls back to its text", waitErr: failure, errorText: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			stopped, gitErr := scopeQueryStop(tc.waitErr, timeout, tc.timedOut, tc.stderr)
			if stopped != tc.stopped {
				t.Errorf("stopped = %q, want %q", stopped, tc.stopped)
			}
			wantGitErr := tc.gitErr
			if tc.errorText {
				wantGitErr = tc.waitErr.Error()
			}
			if gitErr != wantGitErr {
				t.Errorf("gitErr = %q, want %q", gitErr, wantGitErr)
			}
		})
	}
}

// scopeBlockingGit installs a fake git that records its call and then blocks
// until the query's context kills it, so the real exec.CommandContext
// cancellation and Wait of runScopeQuery run unchanged. It returns the
// environment the lint runs with — PATH and SOHO_FAKECLI_CONFIG point at the
// fake — and the fake's call log, the startup marker the tests wait for.
func scopeBlockingGit(t *testing.T) (env platform.Env, callLog, release string) {
	t.Helper()
	bin := t.TempDir()
	release = filepath.Join(bin, "release-git")
	if _, err := fakecli.Install(t, bin, "git", []fakecli.Rule{{AnyArgs: true, WaitFile: release}}); err != nil {
		t.Fatal(err)
	}
	root := t.TempDir()
	env = platform.Env{"PATH": bin, "SOHO_FAKECLI_CONFIG": bin, "HOME": root, "USERPROFILE": root, "XDG_CONFIG_HOME": root, "TMPDIR": root, "GIT_CONFIG_NOSYSTEM": "1", "GIT_CONFIG_GLOBAL": os.DevNull}
	return env, filepath.Join(bin, "git.calls.jsonl"), release
}

// scopeBlockingFixture writes the one-file tree and the brief of the
// real-wait cases and returns the brief path and its scope line.
func scopeBlockingFixture(t *testing.T) (file string, line int) {
	t.Helper()
	tree := t.TempDir()
	if err := os.WriteFile(filepath.Join(tree, "a.txt"), []byte("installer a\n"), 0600); err != nil {
		t.Fatal(err)
	}
	return scopeFixtureBrief(t, tree, []string{"a.txt"}, []string{"Scope query: git grep -l installer"})
}

// scopeAssertTimeoutWarning asserts the exact timeout warning of one scope
// line and that the stop never refused.
func scopeAssertTimeoutWarning(t *testing.T, got BriefLintResult, line int, timeout string) {
	t.Helper()
	want := fmt.Sprintf("Scope query line %d stopped at %s timeout", line, timeout)
	found := false
	for _, warning := range got.Warnings {
		if warning == want {
			found = true
		}
	}
	if !found {
		t.Errorf("Warnings = %#v, want %q", got.Warnings, want)
	}
	if got.MissingMessage != "" {
		t.Errorf("the stop must not refuse: MissingMessage = %q", got.MissingMessage)
	}
}

// scopeDeadlineContext models the production deadline of one query: one
// cancellation source that reports DeadlineExceeded once the test expires it.
// The real exec.CommandContext kill and Wait stay the code under test.
type scopeDeadlineContext struct {
	context.Context
}

func (c scopeDeadlineContext) Err() error {
	if c.Context.Err() != nil {
		return context.DeadlineExceeded
	}
	return nil
}

// scopeRunUntilStarted runs the one-query brief with the context seam replaced
// by a test deadline: it waits for the fake git's startup marker, then expires
// the context and returns the duration production handed to context creation
// with the lint result. The 30 s watchdog only fails and joins a broken
// fixture; no assertion reads how long anything took.
func scopeRunUntilStarted(t *testing.T, env platform.Env, callLog, release, file string) (time.Duration, BriefLintResult) {
	t.Helper()
	ctx, cancel := context.WithCancel(context.Background())
	created := make(chan time.Duration, 1)
	oldContext := scopeQueryContext
	scopeQueryContext = func(timeout time.Duration) (context.Context, context.CancelFunc) {
		created <- timeout
		return scopeDeadlineContext{Context: ctx}, cancel
	}
	result := make(chan BriefLintResult, 1)
	finished := make(chan struct{})
	go func() {
		defer close(finished)
		result <- BriefLintFindings(file, scopeLintCtx(), env, BriefLintOptions{})
	}()
	defer func() {
		cancel()
		// Also release the fake if the failing query did not use our context.
		if err := os.WriteFile(release, nil, 0o600); err != nil {
			t.Errorf("releasing fake git: %v", err)
		}
		<-finished
		scopeQueryContext = oldContext
	}()
	watchdog := time.NewTimer(30 * time.Second)
	defer watchdog.Stop()
	var timeout time.Duration
	select {
	case timeout = <-created:
	case <-watchdog.C:
		t.Fatal("the query created no context within 30s")
	case <-result:
		t.Fatal("the query returned before it created its context")
	}
	ticker := time.NewTicker(2 * time.Millisecond)
	defer ticker.Stop()
	for {
		select {
		case <-watchdog.C:
			t.Fatal("the fake git did not record its start within 30s")
		case got := <-result:
			t.Fatalf("the query finished before the test expired its context: %#v", got)
		case <-ticker.C:
			calls, err := fakecli.ReadCalls(callLog)
			if err != nil || len(calls) == 0 {
				continue
			}
			cancel()
			select {
			case got := <-result:
				return timeout, got
			case <-watchdog.C:
				t.Fatal("the query did not return after its context expired")
			}
		}
	}
}

// TestScopeQueryWaitObservesDeadline is F1: with the production defaults the
// context seam reports the 5 s per-query bound, the fake git records its start,
// and the test then expires the context. The real exec.CommandContext kill and
// Wait must report the timeout warning without a refusal. Ignoring the context
// after Wait turns it into a git failure (or, at Windows exit 1, into nothing),
// so that mutation fails here on macOS as well.
func TestScopeQueryWaitObservesDeadline(t *testing.T) {
	env, callLog, release := scopeBlockingGit(t)
	file, line := scopeBlockingFixture(t)
	env["SOHO_BRIEF_LINT"] = "strict"
	timeout, got := scopeRunUntilStarted(t, env, callLog, release, file)
	if timeout != 5*time.Second {
		t.Fatalf("context created with %s, want the 5s per-query bound", timeout)
	}
	scopeAssertTimeoutWarning(t, got, line, "5s")
}

// TestScopeQueryWaitUsesBudgetTimeout is F1's second half: the duration the
// budget selected — here the 2 s total budget below the 5 s per-query bound —
// is the one production hands to context creation. The fake git starts and the
// test expires that context, so the recorded duration and the warning prove
// the selection reached the child instead of only the message. Wiring the seam
// to scopeQueryTimeout would record 5 s and fail.
func TestScopeQueryWaitUsesBudgetTimeout(t *testing.T) {
	env, callLog, release := scopeBlockingGit(t)
	file, line := scopeBlockingFixture(t)
	env["SOHO_BRIEF_LINT"] = "strict"
	old := scopeTotalBudget
	scopeTotalBudget = 2 * time.Second
	t.Cleanup(func() { scopeTotalBudget = old })
	timeout, got := scopeRunUntilStarted(t, env, callLog, release, file)
	if timeout != 2*time.Second {
		t.Fatalf("context created with %s, want the 2s budget bound", timeout)
	}
	scopeAssertTimeoutWarning(t, got, line, "2s")
}

func TestScopeQueryWaitBuildsSelectedDeadline(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		const remaining = 2 * time.Second
		want := time.Now().Add(remaining)
		ctx, cancel := scopeQueryContext(remaining)
		defer cancel()
		if got, ok := ctx.Deadline(); !ok || !got.Equal(want) {
			t.Fatalf("context deadline = %v (set=%t), want %v", got, ok, want)
		}
	})
}

// scopeFixtureClock is the injectable clock of SOH-621: it returns the times
// in order and repeats the last one once they run out, so a test controls
// exactly what the total budget sees.
func scopeFixtureClock(times ...time.Time) func() time.Time {
	i := 0
	return func() time.Time {
		if i >= len(times) {
			return times[len(times)-1]
		}
		t := times[i]
		i++
		return t
	}
}

// TestScopeLintTotalBudgetStopsRemainingQueries is SOH-621 decision 3: with
// the injectable clock and the budget spent after the first query, the
// remaining queries do not run — Scope query lines and Removes probes alike —
// and the lint warns once, naming the elapsed seconds and the queries left.
// The stop never refuses, strict included: the only finding is the one the
// query that ran produced, and the stop stays in Warnings.
func TestScopeLintTotalBudgetStopsRemainingQueries(t *testing.T) {
	repo, env := scopeFixtureRepo(t, map[string]string{
		"a.txt": "installer a\n",
		"b.txt": "installer b\n",
		"c.txt": "installer c\n",
	})
	env["SOHO_BRIEF_LINT"] = "strict"
	oldBudget, oldNow := scopeTotalBudget, now
	scopeTotalBudget = time.Second
	// The first query starts the clock at epoch 0; before the second query
	// the clock steps past the one-second budget, so the second query and
	// the Removes probe do not run.
	now = scopeFixtureClock(time.Unix(0, 0), time.Unix(2, 0))
	t.Cleanup(func() { scopeTotalBudget, now = oldBudget, oldNow })
	file, line := scopeFixtureBrief(t, repo, []string{"a.txt"}, []string{
		"Scope query: git grep -l installer",
		"Scope query: git grep -l installer",
		"Removes: installer",
	})
	got := BriefLintFindings(file, scopeLintCtx(), env, BriefLintOptions{})
	wantStop := "Scope checks stopped after 2s; 2 query(ies) not run"
	found := false
	for _, warning := range got.Warnings {
		if warning == wantStop {
			found = true
		}
	}
	if !found {
		t.Errorf("Warnings = %#v, want %q", got.Warnings, wantStop)
	}
	// The query that ran reports its finding; the two that did not run can
	// produce none.
	wantRan := fmt.Sprintf("Scope query line %d finds 2 path(s) outside Owned files: b.txt, c.txt", line)
	if !strings.Contains(got.MissingMessage, wantRan) {
		t.Errorf("MissingMessage = %q, want it to contain %q", got.MissingMessage, wantRan)
	}
	if strings.Contains(got.MissingMessage, fmt.Sprintf("line %d", line+1)) || strings.Contains(got.MissingMessage, "Removes 'installer' is still used") {
		t.Errorf("MissingMessage = %q, want no finding from the queries the spent budget kept from running", got.MissingMessage)
	}
	if strings.Contains(got.MissingMessage, "Scope checks stopped") {
		t.Errorf("MissingMessage = %q, the budget stop must never refuse: it stays a warning", got.MissingMessage)
	}
}

// TestScopeLintBudgetSelectsRemainingLimit pins SOH-621 decision 3's
// selection: min(scopeQueryTimeout, the remaining budget), so the first query
// gets the per-query bound, a later one the remainder, and a spent budget
// refuses the rest. TestScopeQueryWaitUsesBudgetTimeout proves the selected
// value reaches context creation (SOH-636).
func TestScopeLintBudgetSelectsRemainingLimit(t *testing.T) {
	oldBudget, oldTimeout, oldNow := scopeTotalBudget, scopeQueryTimeout, now
	scopeTotalBudget, scopeQueryTimeout = 10*time.Second, 5*time.Second
	now = scopeFixtureClock(time.Unix(0, 0), time.Unix(7, 0), time.Unix(12, 0))
	t.Cleanup(func() { scopeTotalBudget, scopeQueryTimeout, now = oldBudget, oldTimeout, oldNow })
	b := &scopeBudget{}
	if got, ok := b.allow(); !ok || got != 5*time.Second {
		t.Fatalf("first allow = %s, %v, want the 5s per-query bound", got, ok)
	}
	if got, ok := b.allow(); !ok || got != 3*time.Second {
		t.Fatalf("second allow = %s, %v, want the 3s remaining budget", got, ok)
	}
	if got, ok := b.allow(); ok {
		t.Fatalf("third allow = %s, true, want the spent budget to refuse", got)
	}
	if !b.stopped || b.notRun != 1 || b.spentAfter != 12*time.Second {
		t.Fatalf("budget stop = %+v, want stopped after 12s with one query not run", *b)
	}
}

// TestScopeLintQueryOutputLimits proves the path and byte bounds stop the
// query with the named limit, keep the paths found so far (real findings) and
// never refuse on the limit itself. The bounds are injected small; the
// defaults stay the decision's 2000 paths and 1 MiB.
func TestScopeLintQueryOutputLimits(t *testing.T) {
	files := map[string]string{}
	for _, name := range []string{"f1.txt", "f2.txt", "f3.txt", "f4.txt", "f5.txt"} {
		files[name] = "installer " + name + "\n"
	}
	repo, env := scopeFixtureRepo(t, files)
	env["SOHO_BRIEF_LINT"] = "strict"
	t.Run("path bound", func(t *testing.T) {
		oldPaths, oldBytes := scopeQueryMaxPaths, scopeQueryMaxBytes
		scopeQueryMaxPaths, scopeQueryMaxBytes = 2, 1<<20
		t.Cleanup(func() { scopeQueryMaxPaths, scopeQueryMaxBytes = oldPaths, oldBytes })
		file, line := scopeFixtureBrief(t, repo, []string{"f1.txt", "f2.txt"}, []string{"Scope query: git grep -l installer"})
		got := BriefLintFindings(file, scopeLintCtx(), env, BriefLintOptions{})
		want := fmt.Sprintf("Scope query line %d stopped at 2 paths", line)
		found := false
		for _, warning := range got.Warnings {
			if warning == want {
				found = true
			}
		}
		if !found {
			t.Errorf("Warnings = %#v, want %q", got.Warnings, want)
		}
		if got.MissingMessage != "" {
			t.Errorf("the limit must not refuse: MissingMessage = %q", got.MissingMessage)
		}
	})
	t.Run("byte bound", func(t *testing.T) {
		oldPaths, oldBytes := scopeQueryMaxPaths, scopeQueryMaxBytes
		scopeQueryMaxPaths, scopeQueryMaxBytes = 2000, 8
		t.Cleanup(func() { scopeQueryMaxPaths, scopeQueryMaxBytes = oldPaths, oldBytes })
		file, line := scopeFixtureBrief(t, repo, []string{"f1.txt"}, []string{"Scope query: git grep -l installer"})
		got := BriefLintFindings(file, scopeLintCtx(), env, BriefLintOptions{})
		want := fmt.Sprintf("Scope query line %d stopped at 8 bytes", line)
		found := false
		for _, warning := range got.Warnings {
			if warning == want {
				found = true
			}
		}
		if !found {
			t.Errorf("Warnings = %#v, want %q", got.Warnings, want)
		}
		if got.MissingMessage != "" {
			t.Errorf("the limit must not refuse: MissingMessage = %q", got.MissingMessage)
		}
	})
}

// TestScopeLintTruncatedPathsStillCompare proves the truncated query keeps
// its real findings: the paths found before the stop are compared with Owned
// like any other.
func TestScopeLintTruncatedPathsStillCompare(t *testing.T) {
	files := map[string]string{}
	for _, name := range []string{"f1.txt", "f2.txt", "f3.txt"} {
		files[name] = "installer " + name + "\n"
	}
	repo, env := scopeFixtureRepo(t, files)
	env["SOHO_BRIEF_LINT"] = "strict"
	oldPaths := scopeQueryMaxPaths
	scopeQueryMaxPaths = 2
	t.Cleanup(func() { scopeQueryMaxPaths = oldPaths })
	// Owned covers neither collected path: the truncation must not hide them.
	file, line := scopeFixtureBrief(t, repo, []string{"other.txt"}, []string{"Scope query: git grep -l installer"})
	got := BriefLintFindings(file, scopeLintCtx(), env, BriefLintOptions{})
	want := fmt.Sprintf("Scope query line %d finds 2 path(s) outside Owned files: f1.txt, f2.txt", line)
	if !strings.Contains(got.MissingMessage, want) {
		t.Errorf("MissingMessage = %q, want it to contain %q", got.MissingMessage, want)
	}
}

// TestScopeLintShellSyntaxNotRun is the brief's "consulta com | é falta e não
// roda": the malformed line is a fault and the query never runs — no
// outside-Owned finding can come from it.
func TestScopeLintShellSyntaxNotRun(t *testing.T) {
	repo, env := scopeFixtureRepo(t, map[string]string{"a.txt": "installer\n"})
	env["SOHO_BRIEF_LINT"] = "strict"
	file, line := scopeFixtureBrief(t, repo, []string{"a.txt"}, []string{"Scope query: git grep -l installer | wc -l"})
	got := BriefLintFindings(file, scopeLintCtx(), env, BriefLintOptions{})
	want := fmt.Sprintf("malformed Scope query line %d: shell syntax is not allowed (|)", line)
	if !strings.Contains(got.MissingMessage, want) {
		t.Errorf("MissingMessage = %q, want it to contain %q", got.MissingMessage, want)
	}
	if strings.Contains(got.MissingMessage, "finds") {
		t.Errorf("MissingMessage = %q, want no outside-Owned finding: the query never ran", got.MissingMessage)
	}
}

// TestScopeLintMalformedRemovesNotRun is SOH-622 decision 1 at the lint: a
// Removes identifier the parser refuses never runs — the malformed identifier
// is a fault and no outside-Owned finding can come from it — while the valid
// identifiers of the same line still run. The malformed identifier below
// would match both files had it run as a fixed-string grep; only the valid
// one is named.
func TestScopeLintMalformedRemovesNotRun(t *testing.T) {
	repo, env := scopeFixtureRepo(t, map[string]string{
		"a.txt": "installer foo\n",
		"b.txt": "installer foo\n",
	})
	env["SOHO_BRIEF_LINT"] = "strict"
	file, line := scopeFixtureBrief(t, repo, []string{"a.txt"}, []string{"Removes: installer, installer foo"})
	got := BriefLintFindings(file, scopeLintCtx(), env, BriefLintOptions{})
	wantMalformed := fmt.Sprintf("malformed Removes line %d: Removes identifier installer foo is not allowed (space)", line)
	if !strings.Contains(got.MissingMessage, wantMalformed) {
		t.Errorf("MissingMessage = %q, want it to contain %q", got.MissingMessage, wantMalformed)
	}
	wantUsed := "Removes 'installer' is still used in 1 path(s) outside Owned files: b.txt"
	if !strings.Contains(got.MissingMessage, wantUsed) {
		t.Errorf("MissingMessage = %q, want it to contain %q: the valid identifier ran", got.MissingMessage, wantUsed)
	}
	if strings.Contains(got.MissingMessage, "installer foo' is still used") {
		t.Errorf("MissingMessage = %q, want no finding from the malformed identifier: it never ran", got.MissingMessage)
	}
}

// TestScopeLintOpenFilesPagerIsRefused is the brief's "git grep -O é falta",
// under the review F1/F2 whitelist: the option is named in the reason.
func TestScopeLintOpenFilesPagerIsRefused(t *testing.T) {
	repo, env := scopeFixtureRepo(t, map[string]string{"a.txt": "installer\n"})
	env["SOHO_BRIEF_LINT"] = "strict"
	file, line := scopeFixtureBrief(t, repo, []string{"a.txt"}, []string{"Scope query: git grep -Oless installer"})
	got := BriefLintFindings(file, scopeLintCtx(), env, BriefLintOptions{})
	want := fmt.Sprintf("malformed Scope query line %d: option -Oless is not allowed in a Scope query", line)
	if !strings.Contains(got.MissingMessage, want) {
		t.Errorf("MissingMessage = %q, want it to contain %q", got.MissingMessage, want)
	}
}

// TestScopeLintReadOnlyRoleRunsNothing is the brief's "um papel somente
// leitura não roda nada": the same SKE-823 fixture under the read-only role
// produces no scope finding and no scope warning — the query would have
// found the four outside paths had it run.
func TestScopeLintReadOnlyRoleRunsNothing(t *testing.T) {
	repo, env := scopeFixtureRepo(t, map[string]string{
		"a.txt": "installer\n", "b.txt": "installer\n", "c.txt": "installer\n",
		"d.txt": "installer\n", "e.txt": "installer\n", "f.txt": "installer\n",
	})
	env["SOHO_BRIEF_LINT"] = "strict"
	file, _ := scopeFixtureBrief(t, repo, []string{"a.txt", "b.txt"}, []string{"Scope query: git grep -l installer", "Removes: installer", "Sweep: report"})
	got := BriefLintFindings(file, scopeLintCtx(), env, BriefLintOptions{ReadOnly: true})
	if got.MissingMessage != "" {
		t.Errorf("MissingMessage = %q, want empty: the read-only role runs nothing", got.MissingMessage)
	}
	for _, warning := range got.Warnings {
		if strings.Contains(warning, "Scope query") || strings.Contains(warning, "Removes") || strings.Contains(warning, "stopped at") || strings.Contains(warning, "git failed") {
			t.Errorf("Warnings = %q, want no scope warning", warning)
		}
	}
}

// TestScopeLintGitErrorWarnsNeverRefuses is decision 2's git-error branch: a
// tree that is not a git repository makes the query fail, and the lint warns
// with git's first stderr line without refusing.
func TestScopeLintGitErrorWarnsNeverRefuses(t *testing.T) {
	env := scopeFixtureEnv(t)
	plain := t.TempDir()
	file, line := scopeFixtureBrief(t, plain, []string{"a.txt"}, []string{"Scope query: git grep -l installer"})
	env["SOHO_BRIEF_LINT"] = "strict"
	got := BriefLintFindings(file, scopeLintCtx(), env, BriefLintOptions{})
	want := fmt.Sprintf("Scope query line %d: git failed: ", line)
	found := false
	for _, warning := range got.Warnings {
		if strings.HasPrefix(warning, want) {
			found = true
		}
	}
	if !found {
		t.Errorf("Warnings = %#v, want one starting with %q", got.Warnings, want)
	}
	if strings.Contains(got.MissingMessage, "Scope query line") {
		t.Errorf("the git error must not refuse: MissingMessage = %q", got.MissingMessage)
	}
}

// scopeFixtureEnv is the hermetic environment without a repository: the lint
// runs in a plain directory that is not a git tree.
func scopeFixtureEnv(t *testing.T) platform.Env {
	t.Helper()
	git, err := exec.LookPath("git")
	if err != nil {
		t.Fatal(err)
	}
	root := t.TempDir()
	return platform.Env{"PATH": filepath.Dir(git), "HOME": root, "USERPROFILE": root, "XDG_CONFIG_HOME": root, "TMPDIR": root, "GIT_CONFIG_NOSYSTEM": "1", "GIT_CONFIG_GLOBAL": os.DevNull}
}

// TestScopeLintOptionWhitelist is review F1/F2 at the dispatch level: the
// options that run a program or read files outside the tree are faults and
// never run, while the allowed options still run and answer with paths.
func TestScopeLintOptionWhitelist(t *testing.T) {
	repo, env := scopeFixtureRepo(t, map[string]string{
		"a.txt": "installer a\n",
		"b.txt": "installer b\n",
	})
	env["SOHO_BRIEF_LINT"] = "strict"
	for _, tc := range []struct {
		name  string
		query string
		want  string
	}{
		{"grouped pager option", "git grep -nOcat installer", "option -nOcat is not allowed in a Scope query"},
		{"pattern file", "git grep -f /x", "option -f is not allowed in a Scope query"},
		{"exclude file", "git ls-files --exclude-from=/x", "option --exclude-from=/x is not allowed in a Scope query"},
		{"recurse submodules", "git grep --recurse-submodules installer", "option --recurse-submodules is not allowed in a Scope query"},
		{"no-index", "git grep --no-index installer", "option --no-index is not allowed in a Scope query"},
		{"git-level option after the subcommand", "git grep -C /x installer", "option -C is not allowed in a Scope query"},
		{"absolute pathspec", "git grep -l installer /x", "pathspec /x is not allowed in a Scope query"},
		{"parent pathspec", "git grep -l installer ../x", "pathspec ../x is not allowed in a Scope query"},
		{"pathspec magic", "git grep -l installer :(top)x", "pathspec :(top)x is not allowed in a Scope query"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			file, line := scopeFixtureBrief(t, repo, []string{"a.txt"}, []string{"Scope query: " + tc.query})
			got := BriefLintFindings(file, scopeLintCtx(), env, BriefLintOptions{})
			want := fmt.Sprintf("malformed Scope query line %d: %s", line, tc.want)
			if !strings.Contains(got.MissingMessage, want) {
				t.Errorf("MissingMessage = %q, want it to contain %q", got.MissingMessage, want)
			}
			if strings.Contains(got.MissingMessage, "finds") {
				t.Errorf("MissingMessage = %q, want no outside-Owned finding: the query never ran", got.MissingMessage)
			}
		})
	}
	t.Run("allowed grep options still run", func(t *testing.T) {
		file, line := scopeFixtureBrief(t, repo, []string{"a.txt"}, []string{"Scope query: git grep -il installer"})
		got := BriefLintFindings(file, scopeLintCtx(), env, BriefLintOptions{})
		want := fmt.Sprintf("Scope query line %d finds 1 path(s) outside Owned files: b.txt", line)
		if !strings.Contains(got.MissingMessage, want) {
			t.Errorf("MissingMessage = %q, want it to contain %q", got.MissingMessage, want)
		}
	})
	t.Run("allowed ls-files options still run", func(t *testing.T) {
		file, _ := scopeFixtureBrief(t, repo, []string{"a.txt", "b.txt"}, []string{"Scope query: git ls-files -c --exclude-standard *.txt"})
		got := BriefLintFindings(file, scopeLintCtx(), env, BriefLintOptions{})
		if got.MissingMessage != "" {
			t.Errorf("MissingMessage = %q, want empty: both listed files are Owned", got.MissingMessage)
		}
	})
}

// TestScopeLintInheritedScope is review F3: an Owned files section that
// inherits the previous brief names no files of this brief to compare
// against; the lint warns once per brief and compares nothing — strict
// included — while '- None.' keeps comparing as the empty scope.
func TestScopeLintInheritedScope(t *testing.T) {
	repo, env := scopeFixtureRepo(t, map[string]string{
		"a.txt": "installer a\n",
		"b.txt": "installer b\n",
	})
	env["SOHO_BRIEF_LINT"] = "strict"
	const inheritWarning = "Scope query not compared: Owned files inherits the previous brief"
	countWarnings := func(warnings []string) int {
		count := 0
		for _, warning := range warnings {
			if warning == inheritWarning {
				count++
			}
		}
		return count
	}
	t.Run("inherit skips the queries and warns once", func(t *testing.T) {
		file, _ := scopeFixtureBrief(t, repo, []string{"inherit: previous brief"}, []string{"Scope query: git grep -l installer", "Removes: installer"})
		got := BriefLintFindings(file, scopeLintCtx(), env, BriefLintOptions{})
		if got.MissingMessage != "" {
			t.Errorf("MissingMessage = %q, want empty: the inherited scope is not compared", got.MissingMessage)
		}
		if count := countWarnings(got.Warnings); count != 1 {
			t.Errorf("Warnings = %#v, want exactly one %q", got.Warnings, inheritWarning)
		}
	})
	t.Run("inherit with only a Removes line warns once too", func(t *testing.T) {
		file, _ := scopeFixtureBrief(t, repo, []string{"inherit: previous brief"}, []string{"Removes: installer"})
		got := BriefLintFindings(file, scopeLintCtx(), env, BriefLintOptions{})
		if got.MissingMessage != "" {
			t.Errorf("MissingMessage = %q, want empty: the inherited scope is not compared", got.MissingMessage)
		}
		if count := countWarnings(got.Warnings); count != 1 {
			t.Errorf("Warnings = %#v, want exactly one %q", got.Warnings, inheritWarning)
		}
	})
	t.Run("None keeps comparing as empty", func(t *testing.T) {
		file, line := scopeFixtureBrief(t, repo, []string{"None."}, []string{"Scope query: git grep -l installer"})
		got := BriefLintFindings(file, scopeLintCtx(), env, BriefLintOptions{})
		want := fmt.Sprintf("Scope query line %d finds 2 path(s) outside Owned files: a.txt, b.txt", line)
		if !strings.Contains(got.MissingMessage, want) {
			t.Errorf("MissingMessage = %q, want it to contain %q", got.MissingMessage, want)
		}
		if count := countWarnings(got.Warnings); count != 0 {
			t.Errorf("Warnings = %#v, want no inherit warning: '- None.' is not inheritance", got.Warnings)
		}
	})
	t.Run("inherit without scope lines stays silent", func(t *testing.T) {
		file, _ := scopeFixtureBrief(t, repo, []string{"inherit: previous brief"}, nil)
		got := BriefLintFindings(file, scopeLintCtx(), env, BriefLintOptions{})
		if got.MissingMessage != "" {
			t.Errorf("MissingMessage = %q, want empty", got.MissingMessage)
		}
		if count := countWarnings(got.Warnings); count != 0 {
			t.Errorf("Warnings = %#v, want no inherit warning: there is nothing to compare", got.Warnings)
		}
	})
}

// TestScopeLintQueryEnvDropsGIT_DIR is review F1/F2's environment bound: a
// GIT_DIR pointing at another repository must not redirect the query — the
// lint runs it in the brief's tree and must answer with its a.txt. If GIT_DIR
// leaked, the query would answer with the other repository's b.txt or fail;
// the finding names the path the query really ran against.
func TestScopeLintQueryEnvDropsGIT_DIR(t *testing.T) {
	repo, env := scopeFixtureRepo(t, map[string]string{"a.txt": "installer a\n"})
	other, _ := scopeFixtureRepo(t, map[string]string{"b.txt": "installer b\n"})
	env["SOHO_BRIEF_LINT"] = "strict"
	env["GIT_DIR"] = filepath.Join(other, ".git")
	file, line := scopeFixtureBrief(t, repo, []string{"other.txt"}, []string{"Scope query: git grep -l installer"})
	got := BriefLintFindings(file, scopeLintCtx(), env, BriefLintOptions{})
	want := fmt.Sprintf("Scope query line %d finds 1 path(s) outside Owned files: a.txt", line)
	if !strings.Contains(got.MissingMessage, want) {
		t.Errorf("MissingMessage = %q, Warnings = %#v, want it to contain %q: the query must run in the brief tree, not in GIT_DIR", got.MissingMessage, got.Warnings, want)
	}
}

// TestScopeLintSweepWarning is decision 4's lint warning: a brief that asks
// for a sweep without a Sweep: line warns in every mode — strict included —
// and the warning never joins the refusal message.
func TestScopeLintSweepWarning(t *testing.T) {
	repo, env := scopeFixtureRepo(t, map[string]string{"a.txt": "installer\n"})
	for _, tc := range []struct {
		name  string
		scope []string
		want  bool
		modes []string
	}{
		{name: "varra without a Sweep: line warns", scope: []string{"Varra a classe e reporte o que encontrar."}, want: true, modes: []string{"warn", "strict"}},
		{name: "sweep as a whole word warns", scope: []string{"Please sweep the module for leftovers."}, want: true, modes: []string{"warn", "strict"}},
		{name: "varredura warns", scope: []string{"A varredura cobre o pacote."}, want: true, modes: []string{"warn"}},
		{name: "varrer warns", scope: []string{"Varrer os chamados."}, want: true, modes: []string{"warn"}},
		{name: "Sweep: report silences the warning", scope: []string{"Varra a classe.", "Sweep: report"}, want: false, modes: []string{"warn", "strict"}},
		{name: "Sweep: fix-owned silences the warning", scope: []string{"Varra a classe.", "Sweep: fix-owned"}, want: false, modes: []string{"warn", "strict"}},
		{name: "sweeping is not the word sweep", scope: []string{"Sweeping covers the class."}, want: false, modes: []string{"warn", "strict"}},
		{name: "a path, a citation and a name are not requests (review F4)", scope: []string{"Veja dir/sweep-file.go, o `sweep` e sweep_helper."}, want: false, modes: []string{"warn", "strict"}},
		{name: "a sentence-ending period still asks (second review F1)", scope: []string{"Please sweep."}, want: true, modes: []string{"warn", "strict"}},
		{name: "a Portuguese request ending the line with a period still asks", scope: []string{"Depois, varra."}, want: true, modes: []string{"warn", "strict"}},
		{name: "a file named after the word is not a request", scope: []string{"Veja sweep.go antes."}, want: false, modes: []string{"warn", "strict"}},
		{name: "a quoted or parenthesised request still asks (third review F1)", scope: []string{"Please \"sweep.\" and (varra.)"}, want: true, modes: []string{"warn", "strict"}},
		{name: "a period before a non-breaking space still asks (third review F1)", scope: []string{"Please sweep.\u00a0Then report."}, want: true, modes: []string{"warn", "strict"}},
		{name: "a trailing directory slash is a path (third review F2)", scope: []string{"- sweep/"}, want: false, modes: []string{"warn", "strict"}},
		{name: "Sweep the class warns", scope: []string{"Sweep the class."}, want: true, modes: []string{"warn", "strict"}},
		{name: "a plain brief stays silent", scope: []string{"Edite o arquivo."}, want: false, modes: []string{"warn", "strict"}},
	} {
		for _, mode := range tc.modes {
			t.Run(tc.name+" ("+mode+")", func(t *testing.T) {
				env["SOHO_BRIEF_LINT"] = mode
				file, _ := scopeFixtureBrief(t, repo, []string{"a.txt"}, tc.scope)
				got := BriefLintFindings(file, scopeLintCtx(), env, BriefLintOptions{})
				found := false
				for _, warning := range got.Warnings {
					if strings.Contains(warning, "asks for a sweep without a Sweep: line") {
						found = true
					}
				}
				if found != tc.want {
					t.Errorf("Warnings = %#v, sweep warning found = %v, want %v", got.Warnings, found, tc.want)
				}
				if found && strings.Contains(got.MissingMessage, "asks for a sweep") {
					t.Errorf("the sweep warning must never refuse: MissingMessage = %q", got.MissingMessage)
				}
			})
		}
	}
}

// TestScopeLintSweepWarningFenced proves the sweep words count only outside
// fenced code: the word inside a block is prose, never a request.
func TestScopeLintSweepWarningFenced(t *testing.T) {
	repo, env := scopeFixtureRepo(t, map[string]string{"a.txt": "installer\n"})
	env["SOHO_BRIEF_LINT"] = "strict"
	var b strings.Builder
	fmt.Fprintf(&b, "Worktree: %s\n\n# Brief — scope fixture\n\n## Goal\n\nFixture goal.\n\n```\nVarra a classe dentro do bloco.\n```\n\n## Expected result\n\nFixture result.\n\n## Owned files\n- a.txt\n\n## Forbidden\n\nNo commit/push.\n\n## Report\n\nFixture report.\n", repo)
	file := filepath.Join(t.TempDir(), "brief.md")
	if err := os.WriteFile(file, []byte(b.String()), 0600); err != nil {
		t.Fatal(err)
	}
	got := BriefLintFindings(file, scopeLintCtx(), env, BriefLintOptions{})
	for _, warning := range got.Warnings {
		if strings.Contains(warning, "asks for a sweep without a Sweep: line") {
			t.Errorf("Warnings = %q, want no sweep warning: the word sits inside a fence", warning)
		}
	}
}

// TestScopePromptSweepRule is decision 4's prompt line: the composed prompt
// of an edit role carries the report rule with no Sweep: line or Sweep:
// report, the fix-owned rule with Sweep: fix-owned, and a read-only role
// carries neither.
func TestScopePromptSweepRule(t *testing.T) {
	reportRule := "- A sweep outside the Owned files only reports: list what it finds in the report and edit nothing outside them.\n"
	fixOwnedRule := "- A sweep may fix what it finds inside the Owned files; anything outside them is only reported.\n"
	env := scopeFixtureEnv(t)
	env["SOHO_SKILL_DIR"] = t.TempDir()
	roleFile := filepath.Join(t.TempDir(), "role.md")
	if err := os.WriteFile(roleFile, []byte("---\nname: Role\n---\nBody\n"), 0600); err != nil {
		t.Fatal(err)
	}
	compose := func(role, brief string) string {
		return ComposePrompt(roleFile, role, "worker", brief, "/r.md", scopeLintCtx(), env, "codex", "", "", false)
	}
	for _, tc := range []struct {
		name     string
		role     string
		brief    string
		want     string
		unwanted string
	}{
		{name: "edit role with no Sweep: line gets the report rule", role: "implementer", brief: "# Goal\nVarra a classe.\n", want: reportRule, unwanted: fixOwnedRule},
		{name: "edit role with Sweep: report gets the report rule", role: "implementer", brief: "# Goal\nVarra a classe.\nSweep: report\n", want: reportRule, unwanted: fixOwnedRule},
		{name: "edit role with Sweep: fix-owned gets the fix-owned rule", role: "implementer", brief: "# Goal\nVarra a classe.\nSweep: fix-owned\n", want: fixOwnedRule, unwanted: reportRule},
		{name: "a read-only role carries neither rule", role: "reviewer", brief: "# Goal\nVarra a classe.\nSweep: fix-owned\n", want: "", unwanted: reportRule},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got := compose(tc.role, tc.brief)
			if tc.want != "" && !strings.Contains(got, tc.want) {
				t.Errorf("prompt lacks %q", tc.want)
			}
			if strings.Contains(got, tc.unwanted) {
				t.Errorf("prompt carries the wrong sweep rule %q", tc.unwanted)
			}
		})
	}
	// The read-only case must lack both rules, the fix-owned one included.
	got := compose("reviewer", "# Goal\nVarra a classe.\nSweep: fix-owned\n")
	if strings.Contains(got, fixOwnedRule) {
		t.Errorf("read-only prompt carries %q", fixOwnedRule)
	}
}

// TestScopePromptScopeProbeRule is SOH-597 stage 2 decision 1's probe line,
// under review F2 and SOH-622 decision 2: an edit role whose brief carries
// well-formed Scope query: or Removes: lines runs exactly those checks before
// editing — each query exactly as written, each valid Removes identifier as
// a single-quoted fixed-string grep; malformed lines never enter and, with no
// valid line, the prompt is unchanged. The queries list before the Removes
// identifiers.
func TestScopePromptScopeProbeRule(t *testing.T) {
	probePrefix := "- Before editing, run these scope checks: "
	probeSuffix := "; if a result falls outside your Owned files, stop within 5 minutes and report blocked-by-scope: <path>:<line> — <why> for each, without running long suites first.\n"
	probeLine := func(checks ...string) string {
		return probePrefix + strings.Join(checks, "; ") + probeSuffix
	}
	env := scopeFixtureEnv(t)
	env["SOHO_SKILL_DIR"] = t.TempDir()
	roleFile := filepath.Join(t.TempDir(), "role.md")
	if err := os.WriteFile(roleFile, []byte("---\nname: Role\n---\nBody\n"), 0600); err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		name  string
		role  string
		brief string
		want  string // the exact probe line; "" when the probe must not enter
	}{
		{name: "present with a Scope query: line", role: "implementer", brief: "# Goal\nRun.\nScope query: git grep -l installer\n", want: probeLine("git grep -l installer")},
		{name: "present with a Removes: line, the identifier single-quoted", role: "implementer", brief: "# Goal\nRun.\nRemoves: provisionUser\n", want: probeLine("git grep -n -F -e 'provisionUser'")},
		{name: "a malformed query never enters the probe", role: "implementer", brief: "# Goal\nRun.\nScope query: git grep -l installer\nScope query: git grep installer | cat\n", want: probeLine("git grep -l installer")},
		{name: "Removes generates one check per identifier", role: "implementer", brief: "# Goal\nRun.\nRemoves: alpha, beta\n", want: probeLine("git grep -n -F -e 'alpha'", "git grep -n -F -e 'beta'")},
		{name: "a malformed Removes identifier never enters the probe", role: "implementer", brief: "# Goal\nRun.\nRemoves: provisionUser, foo bar\n", want: probeLine("git grep -n -F -e 'provisionUser'")},
		{name: "an all-malformed Removes line keeps the probe out", role: "implementer", brief: "# Goal\nRun.\nRemoves: foo bar\n", want: ""},
		{name: "the queries list before the Removes identifiers", role: "implementer", brief: "# Goal\nRun.\nRemoves: alpha\nScope query: git ls-files -c\n", want: probeLine("git ls-files -c", "git grep -n -F -e 'alpha'")},
		{name: "only malformed lines keep the probe out", role: "implementer", brief: "# Goal\nRun.\nScope query: rg installer\n", want: ""},
		{name: "absent without the two lines", role: "implementer", brief: "# Goal\nRun.\n", want: ""},
		{name: "absent for a read-only role", role: "reviewer", brief: "# Goal\nRun.\nScope query: git grep -l installer\nRemoves: provisionUser\n", want: ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got := ComposePrompt(roleFile, tc.role, "worker", tc.brief, "/r.md", scopeLintCtx(), env, "codex", "", "", false)
			if tc.want != "" {
				if !strings.Contains(got, tc.want) {
					t.Errorf("prompt lacks the probe line %q", tc.want)
				}
			} else if strings.Contains(got, probePrefix) {
				t.Errorf("prompt carries the probe %q, want none", probePrefix)
			}
			// The generic pre-F2 wording is gone: the probe never tells the
			// worker to run every Scope query line, malformed included.
			if strings.Contains(got, "run each Scope query line") {
				t.Errorf("prompt carries the generic pre-F2 probe wording")
			}
		})
	}
}

// TestTemplateDoesNotAskForSweep keeps the bundled brief template inert for
// the sweep-word mark too: a brief copied from it must not warn about a
// missing Sweep: line (second stage-2 review F1).
func TestTemplateDoesNotAskForSweep(t *testing.T) {
	data, err := os.ReadFile(filepath.Join("..", "..", "skills", "soho", "templates", "brief.md"))
	if err != nil {
		t.Fatal(err)
	}
	if briefAsksForSweep(string(data)) {
		t.Fatal("the bundled brief template asks for a sweep; quote the word in its comments")
	}
}

// scopeAssertQuotedPatternIsOneArg is the SOH-821 case in both directions
// for one quoted Scope query (the brief's E1): the pattern reaches git grep
// as the one argument, so the lint finds the file holding the exact phrase
// and not the file holding only one of its words. Strict mode carries both
// halves: clean when the phrase file is Owned, and a fault naming the phrase
// file alone when only the word file is.
func scopeAssertQuotedPatternIsOneArg(t *testing.T, query string) {
	t.Helper()
	repo, env := scopeFixtureRepo(t, map[string]string{
		"internal/phrase.txt": "the pattern with space stands here\n",
		"internal/word.txt":   "pattern alone stands here\n",
	})
	env["SOHO_BRIEF_LINT"] = "strict"
	file, _ := scopeFixtureBrief(t, repo, []string{"internal/phrase.txt"}, []string{query})
	got := BriefLintFindings(file, scopeLintCtx(), env, BriefLintOptions{})
	if got.MissingMessage != "" {
		t.Errorf("MissingMessage = %q, want empty: the quoted pattern is one argument and finds only internal/phrase.txt", got.MissingMessage)
	}
	file, line := scopeFixtureBrief(t, repo, []string{"internal/word.txt"}, []string{query})
	got = BriefLintFindings(file, scopeLintCtx(), env, BriefLintOptions{})
	want := fmt.Sprintf("Scope query line %d finds 1 path(s) outside Owned files: internal/phrase.txt", line)
	if !strings.Contains(got.MissingMessage, want) {
		t.Errorf("MissingMessage = %q, want it to contain %q", got.MissingMessage, want)
	}
	if strings.Contains(got.MissingMessage, "word.txt") {
		t.Errorf("MissingMessage = %q, want no fault for internal/word.txt: the pattern is one argument, not two", got.MissingMessage)
	}
}

// TestScopeLintQuotedPatternIsOneArg is E1 and F1.1: a double-quoted pattern
// with a space stands as one git argument.
func TestScopeLintQuotedPatternIsOneArg(t *testing.T) {
	scopeAssertQuotedPatternIsOneArg(t, `Scope query: git grep -n -e "pattern with space" -- internal/`)
}

// TestScopeLintSingleQuotedPatternIsOneArg is F1.2: a single-quoted pattern
// with a space stands as one git argument, its content literal.
func TestScopeLintSingleQuotedPatternIsOneArg(t *testing.T) {
	scopeAssertQuotedPatternIsOneArg(t, `Scope query: git grep -n -e 'pattern with space' -- internal/`)
}

// TestScopeLintUnterminatedQuoteMalformed is E2 and F1.4: an unterminated
// quote is a malformed Scope query — the fault names the line and the
// reason, warn warns and strict refuses through the same fault list.
func TestScopeLintUnterminatedQuoteMalformed(t *testing.T) {
	repo, env := scopeFixtureRepo(t, map[string]string{"a.txt": "pattern stands\n"})
	file, line := scopeFixtureBrief(t, repo, []string{"a.txt"}, []string{`Scope query: git grep -e "pattern with space`})
	want := fmt.Sprintf("malformed Scope query line %d: unterminated quote", line)
	for _, mode := range []string{"warn", "strict"} {
		env["SOHO_BRIEF_LINT"] = mode
		got := BriefLintFindings(file, scopeLintCtx(), env, BriefLintOptions{})
		if !strings.Contains(got.MissingMessage, want) {
			t.Errorf("%s: MissingMessage = %q, want it to contain %q", mode, got.MissingMessage, want)
		}
	}
}

// TestScopeQueryFieldsUnquotedByteIdentical is F1.5 and E3: the argv of an
// unquoted query is byte-identical to the baseline — the strings.Fields
// split with -l and -z prepended to a git grep — so the splitter changes
// nothing for the queries that carry no quote.
func TestScopeQueryFieldsUnquotedByteIdentical(t *testing.T) {
	for _, tc := range []struct {
		command string
		want    []string
	}{
		{command: "git grep -n installer -- internal/", want: []string{"grep", "-l", "-z", "-n", "installer", "--", "internal/"}},
		{command: "git grep   installer   internal/", want: []string{"grep", "-l", "-z", "installer", "internal/"}},
		{command: "git ls-files -c", want: []string{"ls-files", "-z", "-c"}},
	} {
		got := scopeQueryFields(tc.command)
		if !reflect.DeepEqual(got, tc.want) {
			t.Errorf("scopeQueryFields(%q) = %q, want %q", tc.command, got, tc.want)
		}
	}
}
