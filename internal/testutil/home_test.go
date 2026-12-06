package testutil

import (
	"os"
	"path/filepath"
	"strconv"
	"testing"
	"time"

	"github.com/djalmajr/soho/internal/testutil/testenv"
)

func TestTestHomeProcGoneReadsThisProcessAsRunning(t *testing.T) {
	if testHomeProcGone(os.Getpid()) {
		t.Fatal("this running process reads as gone")
	}
}

func TestNewTestHomeKeepsLivePidHome(t *testing.T) {
	root := t.TempDir()
	// os.TempDir reads TMPDIR on unix and TMP then TEMP on Windows, so a
	// fixture that only moves TMPDIR leaves the real temp root in place
	// there. GOTMPDIR belongs to the go command, not to this process.
	t.Setenv("TMPDIR", root)
	t.Setenv("TMP", root)
	t.Setenv("TEMP", root)
	parent := filepath.Join(root, testenv.TestHomeParent())
	if err := os.MkdirAll(parent, 0o700); err != nil {
		t.Fatal(err)
	}
	live := filepath.Join(parent, strconv.Itoa(os.Getpid())+"-12345")
	if err := os.Mkdir(live, 0o700); err != nil {
		t.Fatal(err)
	}
	stamp := time.Now().Add(-2 * time.Hour)
	if err := os.Chtimes(live, stamp, stamp); err != nil {
		t.Fatal(err)
	}
	home, cleanup, err := NewTestHome()
	if err != nil {
		t.Fatal(err)
	}
	cleanup()
	if _, err := os.Lstat(live); err != nil {
		t.Fatalf("NewTestHome removed the home of a running pid: %v", err)
	}
	if filepath.Dir(home) != parent {
		t.Fatalf("home %q not under the shared parent %q", home, parent)
	}
}
