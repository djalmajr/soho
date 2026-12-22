package cli

// SOH-879 stage 6: `soho release-status` reads the release-round facts with
// five Git probes (rev-parse, branch --show-current, for-each-ref, tag
// --list, remote get-url origin), and every probe runs through gitRun under
// the shared scrub (gitenv.Scrub). This test inherits the hostile
// environment the scout map describes — GIT_DIR+GIT_WORK_TREE at another
// repository, GIT_CONFIG_PARAMETERS, a GIT_CONFIG_COUNT pair and
// GIT_CEILING_DIRECTORIES (plus GIT_OBJECT_DIRECTORY, the stage-3a set) —
// and asserts the command still answers from the project repository: its
// own branch, its own tag and its own origin URL, never the other
// repository's. The assertion goes through the production path: the command
// Run in the fixture repository, never a copy of the scrub itself.

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// TestSoh879ReleaseStatusHostileGitEnv proves release-status answers from
// the project repository under a hostile Git environment. The project
// repository sits on release/0.8.9 with tag v0.8.8 and a non-GitHub origin;
// the other repository the environment points Git at sits on release/9.9.9
// with tag v9.9.9 and a github.com origin. A probe that answered the other
// repository would report the 9.9.9 facts and the github.com host instead.
func TestSoh879ReleaseStatusHostileGitEnv(t *testing.T) {
	f := newReleaseStatusFixture(t, nil, "https://gitlab.example.com/example/proj.git")
	makeReleaseBranch(t, f, "release/0.8.9")
	releaseStatusTags(t, f, "v0.8.8")
	f.git(f.repo, "checkout", "-q", "release/0.8.9")

	other := filepath.Join(f.root, "other")
	if err := os.MkdirAll(other, 0o700); err != nil {
		t.Fatal(err)
	}
	f.git(other, "init", "-q", "-b", "release/9.9.9")
	f.git(other, "commit", "-q", "--allow-empty", "-m", "other fixture")
	f.git(other, "tag", "v9.9.9")
	f.git(other, "remote", "add", "origin", "https://github.com/other/other.git")

	hostile := f.env.Clone()
	for key, value := range soh879HostileGitKeys(other) {
		hostile[key] = value
	}
	code, out, stderr := f.run(t, hostile, "release-status")
	if code != 0 {
		t.Fatalf("code=%d out=%q err=%q; want the project's facts under the hostile environment", code, out, stderr)
	}
	for _, want := range []string{
		"release: 0.8.9",
		"branch: release/0.8.9",
		"last tag: v0.8.8",
		"non-GitHub remote: gitlab.example.com",
	} {
		if !strings.Contains(out, want) {
			t.Errorf("output missing %q\n%s", want, out)
		}
	}
	// The other repository never answers: its version, its tag and its
	// github.com origin (which would send the command to a missing gh) stay
	// out of the facts.
	for _, unwanted := range []string{"9.9.9", "github.com", "gh not found"} {
		if strings.Contains(out, unwanted) {
			t.Errorf("output leaked the other repository's %q\n%s", unwanted, out)
		}
	}
}
