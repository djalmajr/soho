package wait

// SOH-541: the wait forwards the diff audit's uncited_changed field, keeps the
// status and exit code, and never runs a command written in the report: only
// the brief's authorized Verify: check runs, once.

import (
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"runtime"
	"strings"
	"testing"
	"time"

	"github.com/djalmajr/soho/internal/testutil"
)

func TestWaitFilesChangedClaims(t *testing.T) {
	if _, err := exec.LookPath("go"); err != nil {
		t.Skip("the go command is not on PATH")
	}
	gitPath, err := exec.LookPath("git")
	if err != nil {
		t.Skip("git is not installed")
	}
	resetVerifyConfigWarned(t)
	f := newVerifyFixture(t, metricsImplementerRoster, "# Report\n\nplaceholder\n", "")
	sentinel := filepath.Join(t.TempDir(), "report-command-ran")
	home := filepath.Join(f.base, "home")
	repo := filepath.Join(f.base, "repo")
	for _, dir := range []string{home, repo} {
		if err := os.MkdirAll(dir, 0o700); err != nil {
			t.Fatal(err)
		}
	}
	observeGit(t, home, repo, "init", "-q", "-b", "main")
	observeGit(t, home, repo, "commit", "-q", "--allow-empty", "-m", "base")
	head := observeGit(t, home, repo, "rev-parse", "HEAD")
	// The audit's own Git commands run with the fixture env.
	f.env["PATH"] = f.env["PATH"] + string(os.PathListSeparator) + filepath.Dir(gitPath)
	f.env["HOME"], f.env["USERPROFILE"], f.env["XDG_CONFIG_HOME"] = home, home, home
	f.env["GIT_CONFIG_NOSYSTEM"] = "1"
	if runtime.GOOS == "windows" {
		f.env["SystemRoot"] = testutil.HostSystemRoot()
	}
	sidecar := filepath.Join(f.sd, "briefs", "worker.dispatch.json")
	if err := os.MkdirAll(filepath.Dir(sidecar), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(sidecar, []byte(fmt.Sprintf(`{"git_tree":%q,"git_head":%q,"git_branch":"main","role":"implementer"}`+"\n", repo, head)), 0o600); err != nil {
		t.Fatal(err)
	}
	brief := filepath.Join(f.sd, "briefs", "worker.md")
	body := "# Brief\n\nType: backend\n\nWorktree: " + repo + "\n\nVerify: go version → go version\n\n# Owned files\n- `owned.txt`\n\n# Report contract\nDone.\n"
	if err := os.WriteFile(brief, []byte(body), 0o600); err != nil {
		t.Fatal(err)
	}
	past := time.Now().Add(-time.Hour)
	if err := os.Chtimes(brief, past, past); err != nil {
		t.Fatal(err)
	}
	// The changes precede the report, as in a real dispatch.
	for _, name := range []string{"owned.txt", "outside.txt"} {
		if err := os.WriteFile(filepath.Join(repo, name), []byte(name+"\n"), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	report := "# Report\n\n## Files changed\n- `owned.txt`\n- `owned.txt; touch " + sentinel + "`\n- `$(touch " + sentinel + ")`\n"
	if err := os.WriteFile(f.report, []byte(report), 0o600); err != nil {
		t.Fatal(err)
	}

	out, stderr, _, code := f.run(t)
	if code != 0 {
		t.Fatalf("wait exit=%d out=%s stderr=%s", code, out, stderr)
	}
	value := verifyDoneLine(t, out)
	if value["status"] != "done" {
		t.Fatalf("status changed: %v", value)
	}
	if !reflect.DeepEqual(value["uncited_changed"], []any{"outside.txt"}) {
		t.Fatalf("uncited_changed=%v, want [outside.txt]", value["uncited_changed"])
	}
	if !reflect.DeepEqual(value["outside_owned"], []any{"outside.txt"}) {
		t.Fatalf("outside_owned=%v, want [outside.txt]", value["outside_owned"])
	}
	if !strings.Contains(stderr, "omits worktree changes it did not cite: outside.txt") {
		t.Fatalf("missing uncited warning: %q", stderr)
	}
	items := verifyItems(t, value)
	if len(items) != 1 {
		t.Fatalf("verify items=%v, want the one authorized check", items)
	}
	assertVerified(t, items[0], 7, "go version")
	if _, err := os.Lstat(sentinel); !os.IsNotExist(err) {
		t.Fatalf("report content ran a command: sentinel err=%v", err)
	}

	// The claim and the audit's once marker keep the second settle from
	// running either again.
	out2, _, _, code2 := f.run(t)
	if code2 != 0 {
		t.Fatalf("second wait exit=%d", code2)
	}
	value2 := verifyDoneLine(t, out2)
	if _, ok := value2["verify"]; ok {
		t.Fatalf("the authorized check ran twice: %v", value2)
	}
	if value2["uncited_changed"] != nil {
		t.Fatalf("the file claims ran twice: %v", value2)
	}
}
