package dispatch

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

// SOH-610: a cited path that the worker tree's diff from the declared
// Baseline deletes is intentionally absent, so no missing-path warning.
// Controls keep warning when the path was not deleted or no Baseline exists.
func TestDeletedPathBaselineSuppression(t *testing.T) {
	worker := t.TempDir()
	other := t.TempDir()
	runGit := func(args ...string) {
		t.Helper()
		cmd := exec.Command("git", args...)
		cmd.Dir = worker
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("git %v: %v %s", args, err, out)
		}
	}
	write := func(root, name, content string) {
		t.Helper()
		p := filepath.Join(root, name)
		if err := os.MkdirAll(filepath.Dir(p), 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, []byte(content), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	runGit("init", "-q")
	runGit("config", "user.email", "test@example.invalid")
	runGit("config", "user.name", "Test")
	write(worker, "internal/old.go", "package old\n")
	write(worker, "internal/keep.go", "package keep\n")
	runGit("add", "-A")
	runGit("commit", "-qm", "baseline")
	runGit("branch", "baseline")
	// The slice deletes internal/old.go; HEAD now lacks it.
	if err := os.Remove(filepath.Join(worker, "internal", "old.go")); err != nil {
		t.Fatal(err)
	}
	runGit("add", "-A")
	runGit("commit", "-qm", "delete old")
	// The other checkout still holds both candidate paths, so without the
	// Baseline suppression the ordinary missing-path warning would fire.
	write(other, "internal/old.go", "package old\n")
	write(other, "internal/missing.go", "package missing\n")

	cites := func(body, candidate string) []string {
		var hits []string
		for _, w := range unseenPathWarnings("brief.md", body, worker, []string{other}) {
			if strings.Contains(w, "cites '"+candidate+"'") {
				hits = append(hits, w)
			}
		}
		return hits
	}
	t.Run("E4 path deleted from baseline is not warned", func(t *testing.T) {
		body := "Baseline: baseline\nRead `internal/old.go`.\n"
		if hits := cites(body, "internal/old.go"); len(hits) != 0 {
			t.Fatalf("hits = %q, want none (path deleted by the slice)", hits)
		}
	})
	t.Run("E5 missing path not deleted by the diff still warns", func(t *testing.T) {
		body := "Baseline: baseline\nRead `internal/missing.go`.\n"
		hits := cites(body, "internal/missing.go")
		if len(hits) != 1 {
			t.Fatalf("hits = %q, want exactly one warning", hits)
		}
	})
	t.Run("E6 no Baseline line still warns for deleted path", func(t *testing.T) {
		body := "Read `internal/old.go`.\n"
		hits := cites(body, "internal/old.go")
		if len(hits) != 1 {
			t.Fatalf("hits = %q, want exactly one warning", hits)
		}
	})
	t.Run("hostile baseline ref starting with dash is refused and still warns", func(t *testing.T) {
		body := "Baseline: --output=/tmp/evil\nRead `internal/old.go`.\n"
		hits := cites(body, "internal/old.go")
		if len(hits) != 1 {
			t.Fatalf("hits = %q, want exactly one warning (dash ref refused)", hits)
		}
	})
}
