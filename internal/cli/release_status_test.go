package cli

import (
	"bytes"
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"testing"

	"github.com/djalmajr/soho/internal/platform"
	"github.com/djalmajr/soho/internal/testutil"
	"github.com/djalmajr/soho/internal/testutil/fakecli"
)

// releaseStatusFixture is a hermetic repository: a git repo on the branch
// the test names, a fake gh on a PATH that holds only the fake gh, the
// real git and the system directories, plus a fake HOME and TMPDIR.
type releaseStatusFixture struct {
	t       *testing.T
	root    string
	repo    string
	home    string
	tmp     string
	fakeDir string
	env     platform.Env
}

func newReleaseStatusFixture(t *testing.T, ghRules []fakecli.Rule, remote string) *releaseStatusFixture {
	t.Helper()
	gitPath, err := exec.LookPath("git")
	if err != nil {
		t.Skip("git is not available on PATH")
	}
	root := t.TempDir()
	repo := filepath.Join(root, "repo")
	home := filepath.Join(root, "home")
	tmp := filepath.Join(root, "tmp")
	for _, dir := range []string{repo, home, tmp} {
		if err := os.MkdirAll(dir, 0o700); err != nil {
			t.Fatal(err)
		}
	}
	f := &releaseStatusFixture{t: t, root: root, repo: repo, home: home, tmp: tmp}
	f.git(repo, "init", "-q", "-b", "main")
	f.git(repo, "commit", "-q", "--allow-empty", "-m", "fixture")
	f.git(repo, "remote", "add", "origin", remote)
	if ghRules != nil {
		fakeDir := t.TempDir()
		if _, err := fakecli.Install(t, fakeDir, "gh", ghRules); err != nil {
			t.Fatalf("install the fake gh: %v", err)
		}
		f.fakeDir = fakeDir
	}
	gitBin := filepath.Dir(gitPath)
	if runtime.GOOS != "windows" {
		gitBin = t.TempDir()
		if err := os.Symlink(gitPath, filepath.Join(gitBin, "git")); err != nil {
			t.Fatal(err)
		}
	}
	pathDirs := []string{}
	if f.fakeDir != "" {
		pathDirs = append(pathDirs, f.fakeDir)
	}
	pathDirs = append(pathDirs, gitBin, "/usr/bin", "/bin")
	env := platform.Env{
		"HOME":              home,
		"USERPROFILE":       home,
		"TMPDIR":            tmp,
		"SOHO_DIR":          filepath.Join(root, "state"),
		"GIT_CONFIG_GLOBAL": os.DevNull,
		"GIT_CONFIG_SYSTEM": os.DevNull,
		"PATH":              strings.Join(pathDirs, string(os.PathListSeparator)),
	}
	if f.fakeDir != "" {
		env["SOHO_FAKECLI_CONFIG"] = f.fakeDir
	}
	env["GORACE"] = fakecli.RaceOptions(env.List())
	f.env = env
	return f
}

// git runs git in the fixture repository with an isolated config.
func (f *releaseStatusFixture) git(dir string, args ...string) {
	f.t.Helper()
	gitPath, err := exec.LookPath("git")
	if err != nil {
		f.t.Skip("git is not available on PATH")
	}
	cmd := exec.Command(gitPath, args...)
	cmd.Dir = dir
	cmd.Env = append(testutil.CleanEnv(f.t),
		"GIT_CONFIG_GLOBAL="+os.DevNull, "GIT_CONFIG_SYSTEM="+os.DevNull,
		"GIT_AUTHOR_NAME=fixture", "GIT_AUTHOR_EMAIL=fixture@example.invalid",
		"GIT_COMMITTER_NAME=fixture", "GIT_COMMITTER_EMAIL=fixture@example.invalid")
	if out, err := cmd.CombinedOutput(); err != nil {
		f.t.Fatalf("git %v: %v\n%s", args, err, out)
	}
}

// runSourceLine builds one gh answer as a JSON string.
func runSourceLine(t *testing.T, raw string) string {
	t.Helper()
	var parsed any
	if err := json.Unmarshal([]byte(raw), &parsed); err != nil {
		t.Fatalf("fixture JSON is invalid: %v\n%s", err, raw)
	}
	return raw
}

// run executes the command in the repository, swapping cwd and streams.
func (f *releaseStatusFixture) run(t *testing.T, env platform.Env, argv ...string) (int, string, string) {
	t.Helper()
	oldCwd, err := os.Getwd()
	if err != nil {
		t.Fatal(err)
	}
	if err := os.Chdir(f.repo); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.Chdir(oldCwd) })
	oldOut, oldErr := platform.Stdout, platform.Stderr
	var out, errOut bytes.Buffer
	platform.Stdout, platform.Stderr = &out, &errOut
	t.Cleanup(func() { platform.Stdout, platform.Stderr = oldOut, oldErr })
	code := Run(argv, env)
	return code, out.String(), errOut.String()
}

// ghHeadAnswer is the release PR the fake gh answers with: one draft open
// PR to main whose body carries a checklist.
const ghHeadAnswer = `[{"number": 42, "url": "https://github.com/example/example/pull/42", "isDraft": true, "state": "OPEN", "body": "# Release scope\n- [ ] SOH-524 the release notes\n- [x] SOH-525 the widget\n- [ ] #123 a bare number\n"}]`

// ghBaseAnswer is the merged/open list the fake gh answers with for the
// base call.
const ghBaseAnswer = `[
  {"number": 43, "title": "SOH-524: the release notes", "headRefName": "feat/SOH-524-release-notes", "state": "MERGED", "isDraft": false, "url": "https://github.com/example/example/pull/43", "mergedAt": "2026-11-01T00:00:00Z"},
  {"number": 44, "title": "SOH-526: something else", "headRefName": "fix/SOH-526-widget", "state": "OPEN", "isDraft": false, "url": "https://github.com/example/example/pull/44", "mergedAt": null},
  {"number": 45, "title": "plain title no key", "headRefName": "feature/no-key", "state": "MERGED", "isDraft": false, "url": "https://github.com/example/example/pull/45", "mergedAt": "2026-11-02T00:00:00Z"}
]`

func releaseStatusTags(t *testing.T, f *releaseStatusFixture, tags ...string) {
	t.Helper()
	for _, tag := range tags {
		f.git(f.repo, "tag", tag)
	}
}

func makeReleaseBranch(t *testing.T, f *releaseStatusFixture, name string) {
	t.Helper()
	f.git(f.repo, "branch", name)
}

func ghRules(t *testing.T, head string, base string) []fakecli.Rule {
	t.Helper()
	return []fakecli.Rule{
		{Argv: []string{"pr", "list", "--head"}, ArgvPrefix: true, Stdout: runSourceLine(t, head)},
		{Argv: []string{"pr", "list", "--base"}, ArgvPrefix: true, Stdout: runSourceLine(t, base)},
	}
}

func TestReleaseStatusTextReportsTheWholeRound(t *testing.T) {
	f := newReleaseStatusFixture(t, ghRules(t, ghHeadAnswer, ghBaseAnswer), "https://github.com/example/example.git")
	makeReleaseBranch(t, f, "release/0.4.0")
	releaseStatusTags(t, f, "v0.3.1-rc.24", "v0.3.1")
	f.git(f.repo, "checkout", "-q", "release/0.4.0")
	code, out, stderr := f.run(t, f.env, "release-status")
	if code != 0 {
		t.Fatalf("code=%d stderr=%q", code, stderr)
	}
	for _, want := range []string{
		"release: 0.4.0",
		"branch: release/0.4.0",
		"release PR: #42 (open, draft)",
		"last tag: v0.3.1", // the final release wins over the rc of the same core
		"- [ ] SOH-524 the release notes — merged (#43)",
		"- [x] SOH-525 the widget — pending",
		"- [ ] #123 a bare number — pending",
		"extra merged:",
		"- #45 plain title no key — merged (#45)",
	} {
		if !strings.Contains(out, want) {
			t.Errorf("output missing %q\n%s", want, out)
		}
	}
}

func TestReleaseStatusJSONShape(t *testing.T) {
	f := newReleaseStatusFixture(t, ghRules(t, ghHeadAnswer, ghBaseAnswer), "https://github.com/example/example.git")
	makeReleaseBranch(t, f, "release/0.4.0")
	releaseStatusTags(t, f, "v0.3.1")
	f.git(f.repo, "checkout", "-q", "release/0.4.0")
	code, out, _ := f.run(t, f.env, "release-status", "--json")
	if code != 0 {
		t.Fatalf("code=%d", code)
	}
	var doc struct {
		Schema    int    `json:"schema"`
		Release   string `json:"release"`
		Branch    string `json:"branch"`
		LastTag   string `json:"last_tag"`
		ReleasePR struct {
			Number int    `json:"number"`
			State  string `json:"state"`
			Draft  bool   `json:"draft"`
			URL    string `json:"url"`
		} `json:"release_pr"`
		Features []struct {
			Key     string `json:"key"`
			Title   string `json:"title"`
			Checked bool   `json:"checked"`
			State   string `json:"state"`
			PR      int    `json:"pr"`
		} `json:"features"`
		Extra []struct {
			Key   string `json:"key"`
			Title string `json:"title"`
			PR    int    `json:"pr"`
		} `json:"extra"`
	}
	if err := json.Unmarshal([]byte(out), &doc); err != nil {
		t.Fatalf("unmarshal: %v\n%s", err, out)
	}
	if doc.Schema != 1 || doc.Release != "0.4.0" || doc.Branch != "release/0.4.0" || doc.LastTag != "v0.3.1" {
		t.Fatalf("facts: %#v", doc)
	}
	if doc.ReleasePR.Number != 42 || doc.ReleasePR.State != "open" || !doc.ReleasePR.Draft {
		t.Fatalf("release PR: %#v", doc.ReleasePR)
	}
	if len(doc.Features) != 3 {
		t.Fatalf("features = %#v", doc.Features)
	}
	// A checkbox [x] that no PR merged must not read as merged.
	if doc.Features[0].Key != "SOH-524" || doc.Features[0].State != "merged" || doc.Features[0].PR != 43 {
		t.Errorf("feature 0 = %#v", doc.Features[0])
	}
	if doc.Features[1].Key != "SOH-525" || doc.Features[1].Checked != true || doc.Features[1].State != "pending" || doc.Features[1].PR != 0 {
		t.Errorf("feature 1 = %#v", doc.Features[1])
	}
	if len(doc.Extra) != 1 || doc.Extra[0].Key != "#45" {
		t.Errorf("extra = %#v", doc.Extra)
	}
}

func TestReleaseStatusPicksTheHighestReleaseBranch(t *testing.T) {
	f := newReleaseStatusFixture(t, ghRules(t, ghHeadAnswer, ghBaseAnswer), "https://github.com/example/example.git")
	makeReleaseBranch(t, f, "release/0.3.1")
	makeReleaseBranch(t, f, "release/0.4.0")
	releaseStatusTags(t, f, "v0.3.1")
	f.git(f.repo, "checkout", "-q", "main")
	code, out, _ := f.run(t, f.env, "release-status")
	if code != 0 {
		t.Fatalf("code=%d", code)
	}
	if !strings.Contains(out, "branch: release/0.4.0") {
		t.Fatalf("highest release branch not picked: %s", out)
	}
	if !strings.Contains(out, "release: 0.4.0") {
		t.Fatalf("version from the picked branch: %s", out)
	}
}

func TestReleaseStatusPicksOriginBranchWhenLocalIsAbsent(t *testing.T) {
	f := newReleaseStatusFixture(t, ghRules(t, ghHeadAnswer, ghBaseAnswer), "https://github.com/example/example.git")
	makeReleaseBranch(t, f, "release/0.3.1")
	// An origin-only release branch: the remote ref is what the command must
	// see as the highest release branch.
	f.git(f.repo, "update-ref", "refs/remotes/origin/release/0.4.0", "refs/heads/release/0.3.1")
	releaseStatusTags(t, f, "v0.3.1")
	f.git(f.repo, "checkout", "-q", "main")
	code, out, _ := f.run(t, f.env, "release-status")
	if code != 0 {
		t.Fatalf("code=%d", code)
	}
	if !strings.Contains(out, "branch: release/0.4.0") || !strings.Contains(out, "release: 0.4.0") {
		t.Fatalf("origin/release/0.4.0 not picked: %s", out)
	}
}

func TestReleaseStatusNonReleaseBranchReportsUnknownNeverGuesses(t *testing.T) {
	f := newReleaseStatusFixture(t, ghRules(t, ghHeadAnswer, ghBaseAnswer), "https://github.com/example/example.git")
	releaseStatusTags(t, f, "v0.3.1")
	f.git(f.repo, "checkout", "-q", "main")
	code, out, _ := f.run(t, f.env, "release-status", "--branch", "main")
	if code != 0 {
		t.Fatalf("code=%d", code)
	}
	if !strings.Contains(out, "release: unknown") {
		t.Fatalf("version guessed: %s", out)
	}
	if !strings.Contains(out, "branch: main") {
		t.Fatalf("raw branch not reported: %s", out)
	}
	if !strings.Contains(out, "release PR: unknown") || !strings.Contains(out, "features: unknown") {
		t.Fatalf("forge facts not reported unknown: %s", out)
	}
}

func TestReleaseStatusDefaultOnMainReportsUnknown(t *testing.T) {
	// The default branch resolution never guesses: on main with no release
	// branch at all, the version is unknown with the raw branch.
	f := newReleaseStatusFixture(t, nil, "https://github.com/example/example.git")
	releaseStatusTags(t, f, "v0.3.1")
	f.git(f.repo, "checkout", "-q", "main")
	code, out, _ := f.run(t, f.env, "release-status")
	if code != 0 {
		t.Fatalf("code=%d", code)
	}
	if !strings.Contains(out, "release: unknown") {
		t.Fatalf("version guessed: %s", out)
	}
	if !strings.Contains(out, "branch: main") {
		t.Fatalf("raw branch not reported: %s", out)
	}
}

func TestReleaseStatusNoPRSkipsTheForge(t *testing.T) {
	f := newReleaseStatusFixture(t, ghRules(t, ghHeadAnswer, ghBaseAnswer), "https://github.com/example/example.git")
	makeReleaseBranch(t, f, "release/0.4.0")
	releaseStatusTags(t, f, "v0.3.1")
	f.git(f.repo, "checkout", "-q", "release/0.4.0")
	code, out, _ := f.run(t, f.env, "release-status", "--no-pr")
	if code != 0 {
		t.Fatalf("code=%d", code)
	}
	if !strings.Contains(out, "release: 0.4.0") || !strings.Contains(out, "last tag: v0.3.1") {
		t.Fatalf("local facts lost: %s", out)
	}
	if !strings.Contains(out, "release PR: unknown (--no-pr)") || !strings.Contains(out, "features: unknown (--no-pr)") {
		t.Fatalf("forge not skipped: %s", out)
	}
}

func TestReleaseStatusMissingGHKeepsTheLocalFacts(t *testing.T) {
	// No fake gh at all: the PATH has git only.
	f := newReleaseStatusFixture(t, nil, "https://github.com/example/example.git")
	// A host may ship gh in a system directory (/usr/bin on GitHub runners):
	// drop every PATH entry holding one. A decoy gh that exits 4 stands for
	// it here, so the filter is exercised on every host.
	ghName := "gh"
	if runtime.GOOS == "windows" {
		ghName = "gh.exe"
	}
	decoy := t.TempDir()
	if err := os.WriteFile(filepath.Join(decoy, ghName), []byte("#!/bin/sh\nexit 4\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	keep := []string{}
	for _, dir := range filepath.SplitList(decoy + string(os.PathListSeparator) + f.env["PATH"]) {
		if _, err := os.Stat(filepath.Join(dir, ghName)); err == nil {
			continue
		}
		keep = append(keep, dir)
	}
	f.env["PATH"] = strings.Join(keep, string(os.PathListSeparator))
	makeReleaseBranch(t, f, "release/0.4.0")
	releaseStatusTags(t, f, "v0.3.1")
	f.git(f.repo, "checkout", "-q", "release/0.4.0")
	code, out, _ := f.run(t, f.env, "release-status")
	if code != 0 {
		t.Fatalf("code=%d", code)
	}
	if !strings.Contains(out, "release: 0.4.0") || !strings.Contains(out, "last tag: v0.3.1") {
		t.Fatalf("local facts lost: %s", out)
	}
	if !strings.Contains(out, "release PR: unknown (gh not found)") {
		t.Fatalf("missing gh not reported: %s", out)
	}
}

func TestReleaseStatusNonGitHubRemoteKeepsTheLocalFacts(t *testing.T) {
	f := newReleaseStatusFixture(t, ghRules(t, ghHeadAnswer, ghBaseAnswer), "git@gitlab.com:example/example.git")
	makeReleaseBranch(t, f, "release/0.4.0")
	releaseStatusTags(t, f, "v0.3.1")
	f.git(f.repo, "checkout", "-q", "release/0.4.0")
	code, out, _ := f.run(t, f.env, "release-status")
	if code != 0 {
		t.Fatalf("code=%d", code)
	}
	if !strings.Contains(out, "release: 0.4.0") || !strings.Contains(out, "last tag: v0.3.1") {
		t.Fatalf("local facts lost: %s", out)
	}
	if !strings.Contains(out, "non-GitHub remote") {
		t.Fatalf("non-GitHub remote not reported: %s", out)
	}
}

func TestReleaseStatusExitsOneWhenTheRepoCannotBeRead(t *testing.T) {
	f := newReleaseStatusFixture(t, ghRules(t, ghHeadAnswer, ghBaseAnswer), "https://github.com/example/example.git")
	// Run in the home directory, not the repository.
	oldCwd, err := os.Getwd()
	if err != nil {
		t.Fatal(err)
	}
	if err := os.Chdir(f.home); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.Chdir(oldCwd) })
	oldOut, oldErr := platform.Stdout, platform.Stderr
	var out, errOut bytes.Buffer
	platform.Stdout, platform.Stderr = &out, &errOut
	t.Cleanup(func() { platform.Stdout, platform.Stderr = oldOut, oldErr })
	code := Run([]string{"release-status"}, f.env)
	if code != 1 {
		t.Fatalf("code=%d want 1; out=%q stderr=%q", code, out.String(), errOut.String())
	}
}

func TestReleaseStatusBadInvocation(t *testing.T) {
	f := newReleaseStatusFixture(t, ghRules(t, ghHeadAnswer, ghBaseAnswer), "https://github.com/example/example.git")
	defer func() {
		_ = os.Chdir(f.repo)
	}()
	_ = f.repo
	// The fixture runs commands from the repository; chdir first.
	// (test has no cwd swap: Run uses the process cwd)
	oldCwd, err := os.Getwd()
	if err != nil {
		t.Fatal(err)
	}
	if err := os.Chdir(f.repo); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.Chdir(oldCwd) })
	for _, argv := range [][]string{
		{"release-status", "--bogus"},
		{"release-status", "positional"},
		{"release-status", "--branch"},
		{"release-status", "--branch", "--json"},
	} {
		oldOut, oldErr := platform.Stdout, platform.Stderr
		var out, errOut bytes.Buffer
		platform.Stdout, platform.Stderr = &out, &errOut
		t.Cleanup(func() { platform.Stdout, platform.Stderr = oldOut, oldErr })
		code := Run(argv, f.env)
		if code != 2 {
			t.Errorf("argv %v: code=%d want 2 (stderr=%q)", argv, code, errOut.String())
		}
	}
}

func TestReleaseStatusNowriteAdmission(t *testing.T) {
	f := newReleaseStatusFixture(t, ghRules(t, ghHeadAnswer, ghBaseAnswer), "https://github.com/example/example.git")
	makeReleaseBranch(t, f, "release/0.4.0")
	releaseStatusTags(t, f, "v0.3.1")
	f.git(f.repo, "checkout", "-q", "release/0.4.0")
	nowrite := platform.Env{}
	for key, value := range f.env {
		nowrite[key] = value
	}
	nowrite["SOHO_NOWRITE"] = "1"
	code, out, _ := f.run(t, nowrite, "release-status", "--json", "--branch", "release/0.4.0")
	if code != 0 {
		t.Fatalf("code=%d out=%q", code, out)
	}
	if !strings.Contains(out, `"schema":1`) {
		t.Fatalf("not a JSON answer: %q", out)
	}
	code, _, stderr := f.run(t, nowrite, "release-status", "positional")
	if code != 2 {
		t.Fatalf("positional accepted with SOHO_NOWRITE=1: code=%d stderr=%q", code, stderr)
	}
}

func TestReleaseStatusEmptyBodyAndDuplicateKeys(t *testing.T) {
	// The PR body carries no checklist and the base list carries a merged PR
	// with no key: the features list is empty and the merged PR is an extra.
	const head = `[{"number": 42, "url": "https://github.com/example/example/pull/42", "isDraft": false, "state": "OPEN", "body": "# No checklist here\nJust prose.\n"}]`
	const base = `[
  {"number": 43, "title": "SOH-524: the release notes", "headRefName": "feat/SOH-524-release-notes", "state": "MERGED", "isDraft": false, "url": "https://github.com/example/example/pull/43", "mergedAt": "2026-11-01T00:00:00Z"}
]`
	f := newReleaseStatusFixture(t, ghRules(t, head, base), "https://github.com/example/example.git")
	makeReleaseBranch(t, f, "release/0.4.0")
	releaseStatusTags(t, f, "v0.3.1")
	f.git(f.repo, "checkout", "-q", "release/0.4.0")
	code, out, _ := f.run(t, f.env, "release-status")
	if code != 0 {
		t.Fatalf("code=%d", code)
	}
	if !strings.Contains(out, "features: none") {
		t.Errorf("features not empty: %s", out)
	}
	if !strings.Contains(out, "extra merged:") || !strings.Contains(out, "SOH-524: the release notes") {
		t.Errorf("extra list missing: %s", out)
	}
	code, out, _ = f.run(t, f.env, "release-status", "--json")
	if code != 0 {
		t.Fatalf("code=%d", code)
	}
	if !strings.Contains(out, `"features":[]`) {
		t.Errorf("features not an empty array: %s", out)
	}
}

func TestReleaseStatusAllMergeAndOpenStates(t *testing.T) {
	// One PR merged, one PR open, one PR merged with the same key, one
	// PR closed (ignored), and a merged PR whose key matches an open PR's:
	// merged wins.
	const head = `[{"number": 42, "url": "https://github.com/example/example/pull/42", "isDraft": false, "state": "MERGED", "body": "- [x] SOH-524 the release notes\n- [ ] SOH-525 the widget\n- [ ] SOH-526 the third thing\n"}]`
	const base = `[
  {"number": 43, "title": "SOH-524: the release notes", "headRefName": "feat/SOH-524-release-notes", "state": "MERGED", "isDraft": false, "url": "https://github.com/example/example/pull/43", "mergedAt": "2026-11-01T00:00:00Z"},
  {"number": 44, "title": "SOH-524: the release notes again", "headRefName": "feat/SOH-524-release-notes-v2", "state": "MERGED", "isDraft": false, "url": "https://github.com/example/example/pull/44", "mergedAt": "2026-11-02T00:00:00Z"},
  {"number": 45, "title": "SOH-525: the widget", "headRefName": "feat/SOH-525-the-widget", "state": "OPEN", "isDraft": false, "url": "https://github.com/example/example/pull/45", "mergedAt": null},
  {"number": 46, "title": "SOH-526: the third thing", "headRefName": "feat/SOH-526-the-third-thing", "state": "CLOSED", "isDraft": false, "url": "https://github.com/example/example/pull/46", "mergedAt": null}
]`
	f := newReleaseStatusFixture(t, ghRules(t, head, base), "https://github.com/example/example.git")
	makeReleaseBranch(t, f, "release/0.4.0")
	releaseStatusTags(t, f, "v0.3.1")
	f.git(f.repo, "checkout", "-q", "release/0.4.0")
	code, out, _ := f.run(t, f.env, "release-status")
	if code != 0 {
		t.Fatalf("code=%d", code)
	}
	for _, want := range []string{
		"- [x] SOH-524 the release notes — merged (#44)",
		"- [ ] SOH-525 the widget — open (#45)",
		"- [ ] SOH-526 the third thing — pending",
		"release PR: #42 (merged)",
	} {
		if !strings.Contains(out, want) {
			t.Errorf("output missing %q\n%s", want, out)
		}
	}
}

func TestReleaseStatusDefaultSelectsCurrentReleaseBranchOverHighest(t *testing.T) {
	// Current branch release/0.3.1 < the local release/0.4.0: the current
	// branch wins.
	f := newReleaseStatusFixture(t, ghRules(t, ghHeadAnswer, ghBaseAnswer), "https://github.com/example/example.git")
	makeReleaseBranch(t, f, "release/0.3.1")
	makeReleaseBranch(t, f, "release/0.4.0")
	releaseStatusTags(t, f, "v0.3.1")
	f.git(f.repo, "checkout", "-q", "release/0.3.1")
	code, out, _ := f.run(t, f.env, "release-status")
	if code != 0 {
		t.Fatalf("code=%d", code)
	}
	if !strings.Contains(out, "release: 0.3.1") {
		t.Fatalf("current branch not used: %s", out)
	}
}

func TestReleaseStatusTextOutputForNoTags(t *testing.T) {
	f := newReleaseStatusFixture(t, nil, "https://github.com/example/example.git")
	makeReleaseBranch(t, f, "release/0.4.0")
	f.git(f.repo, "checkout", "-q", "release/0.4.0")
	code, out, _ := f.run(t, f.env, "release-status", "--no-pr")
	if code != 0 {
		t.Fatalf("code=%d", code)
	}
	if !strings.Contains(out, "last tag: none") {
		t.Fatalf("no tags not reported: %s", out)
	}
}

func TestReleaseStatusNoTagsAllOnlyInvalid(t *testing.T) {
	f := newReleaseStatusFixture(t, nil, "https://github.com/example/example.git")
	makeReleaseBranch(t, f, "release/0.4.0")
	releaseStatusTags(t, f, "not-a-tag")
	f.git(f.repo, "checkout", "-q", "release/0.4.0")
	code, out, _ := f.run(t, f.env, "release-status", "--no-pr")
	if code != 0 {
		t.Fatalf("code=%d", code)
	}
	if !strings.Contains(out, "last tag: none") {
		t.Fatalf("invalid-only tags not reported none: %s", out)
	}
}

func TestReleaseStatusPRStateLine(t *testing.T) {
	const headNoPR = `[]`
	f := newReleaseStatusFixture(t, ghRules(t, headNoPR, ghBaseAnswer), "https://github.com/example/example.git")
	makeReleaseBranch(t, f, "release/0.4.0")
	releaseStatusTags(t, f, "v0.3.1")
	f.git(f.repo, "checkout", "-q", "release/0.4.0")
	code, out, _ := f.run(t, f.env, "release-status")
	if code != 0 {
		t.Fatalf("code=%d", code)
	}
	if !strings.Contains(out, "release PR: none") {
		t.Fatalf("no release PR not reported: %s", out)
	}
	if !strings.Contains(out, "extra merged:") {
		t.Fatalf("extras not reported: %s", out)
	}
}

var _ = fmt.Sprintf
var _ = os.DevNull

// gh pr list returns 30 rows unless --limit is given: a card merged in an
// older PR must still read merged (review F1 of 9dfe18cd).
func TestReleaseStatusReportsMergedCardsBeyondTheDefaultPage(t *testing.T) {
	head := `[{"number":42,"url":"https://github.com/example/example/pull/42","isDraft":false,"state":"OPEN","body":"- [ ] SOH-999 the old card\n"}]`
	truncated := []string{}
	full := []string{}
	for i := 100; i >= 70; i-- {
		row := fmt.Sprintf(`{"number":%d,"title":"unrelated %d","headRefName":"chore/unrelated-%d","state":"MERGED","isDraft":false,"url":"https://github.com/example/example/pull/%d","mergedAt":"2026-11-01T00:00:00Z"}`, i, i, i, i)
		if i >= 71 {
			truncated = append(truncated, row)
		}
		full = append(full, row)
	}
	full[30] = `{"number":70,"title":"SOH-999 the old card","headRefName":"feat/SOH-999-old-card","state":"MERGED","isDraft":false,"url":"https://github.com/example/example/pull/70","mergedAt":"2026-11-01T00:00:00Z"}`
	rules := []fakecli.Rule{
		{Argv: []string{"pr", "list", "--head"}, ArgvPrefix: true, Stdout: head},
		{Argv: []string{"pr", "list", "--base", "release/0.4.0", "--state", "all", "--json", "number,title,headRefName,state,isDraft,url,mergedAt", "--limit", "1000"}, Stdout: "[" + strings.Join(full, ",") + "]"},
		{Argv: []string{"pr", "list", "--base"}, ArgvPrefix: true, Stdout: "[" + strings.Join(truncated, ",") + "]"},
	}
	f := newReleaseStatusFixture(t, rules, "https://github.com/example/example.git")
	makeReleaseBranch(t, f, "release/0.4.0")
	releaseStatusTags(t, f, "v0.3.1")
	f.git(f.repo, "checkout", "-q", "release/0.4.0")
	code, out, stderr := f.run(t, f.env, "release-status")
	if code != 0 {
		t.Fatalf("code=%d stderr=%q", code, stderr)
	}
	t.Logf("release-status output:\n%s", out)
	if !strings.Contains(out, "SOH-999 the old card — merged (#70)") {
		t.Fatalf("a merged card outside the default 30 rows was not reported merged")
	}
	if strings.Contains(out, "SOH-999 the old card — pending") {
		t.Fatalf("a merged card was reported pending")
	}
}
