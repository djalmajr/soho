package main

// The host's tests reach the state-root rule of internal/core, which adds a
// line to the .gitignore of the project root that it finds. With a temporary
// folder inside a repository that root is the owner's checkout (SOH-977), so
// the binary refuses before any test runs.

import (
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/djalmajr/soho/internal/testutil"
)

func TestMain(m *testing.M) {
	// The only helper mode of this binary, the pgid stand-in, is a test picked
	// with -test.run, so it goes through the guard like the suite does.
	testutil.RefuseTempInRepository()
	os.Exit(m.Run())
}

// TestHostTestsRefuseATemporaryFolderInARepository runs this test binary as
// go test does, with its temporary folder inside a scratch repository.
func TestHostTestsRefuseATemporaryFolderInARepository(t *testing.T) {
	repo := t.TempDir()
	temp := filepath.Join(repo, "tmp")
	for _, dir := range []string{filepath.Join(repo, ".git"), temp} {
		if err := os.Mkdir(dir, 0o700); err != nil {
			t.Fatal(err)
		}
	}
	binary, err := filepath.Abs(os.Args[0])
	if err != nil {
		t.Fatal(err)
	}
	cmd := exec.Command(binary, "-test.run=^$")
	cmd.Env = append(testutil.CleanEnv(t), "TMPDIR="+temp, "TMP="+temp, "TEMP="+temp, "GOTMPDIR=")
	output, err := cmd.CombinedOutput()
	var exit *exec.ExitError
	if !errors.As(err, &exit) || exit.ExitCode() != 2 || !strings.HasPrefix(string(output), "refusing to run: the temporary folder ") {
		t.Fatalf("error %v, output %q; want exit 2 and the refusal", err, output)
	}
}
