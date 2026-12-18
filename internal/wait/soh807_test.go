package wait

// SOH-807: a monorepo module that lives in a subdirectory of the worktree is
// verified with `go -C sub test ./...` — the go command changes to the
// subdirectory itself, so the line runs through the same gate path as any
// Verify line, without a shell and without new syntax. The fixture has a
// module only in the subdirectory: the -C line verifies and the plain
// `go test ./...` at the root fails there (there is no go.mod to find).

import (
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/djalmajr/soho/internal/briefverify"
)

func TestSoh807VerifyGoCDir(t *testing.T) { // mutation: running the line at the root regardless fails the verified case
	root := t.TempDir()
	sub := filepath.Join(root, "sub")
	if err := os.MkdirAll(sub, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(sub, "go.mod"), []byte("module example.com/soh807sub\n\ngo 1.25\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(sub, "x_test.go"), []byte("package sub\n\nimport \"testing\"\n\nfunc TestOK(t *testing.T) {}\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	logDir := t.TempDir()

	item := runVerifyItem(root, logDir, "worker", 1, briefverify.Verify{Line: 7, Command: "go -C sub test ./...", Expect: "exit", ExitCode: 0}, 120*time.Second, nil)
	if status, reason := verifyItemFields(t, item); status != "verified" {
		t.Fatalf("go -C sub test ./...: status=%q reason=%q, want verified", status, reason)
	}

	item = runVerifyItem(root, logDir, "worker", 2, briefverify.Verify{Line: 8, Command: "go test ./...", Expect: "exit", ExitCode: 0}, 120*time.Second, nil)
	if status, reason := verifyItemFields(t, item); status != "failed" {
		t.Fatalf("go test ./... at the module-less root: status=%q reason=%q, want failed", status, reason)
	}
}
