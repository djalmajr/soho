//go:build !windows

package queue

import (
	"bytes"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"testing"

	"github.com/djalmajr/soho/internal/platform"
	"github.com/djalmajr/soho/internal/testutil/testenv"
)

// currentNice is the nice value of this test process as `ps` shows it, so the
// test does not repeat the arithmetic of the code.
func currentNice(t *testing.T) int {
	t.Helper()
	out, err := exec.Command("ps", "-o", "ni=", "-p", strconv.Itoa(os.Getpid())).Output()
	if err != nil {
		t.Fatalf("ps: %v", err)
	}
	n, err := strconv.Atoi(strings.TrimSpace(string(out)))
	if err != nil {
		t.Fatalf("ps nice = %q: %v", out, err)
	}
	return n
}

// The Linux system call answers 20 minus the nice value.
func TestNiceFromSyscall(t *testing.T) {
	for _, tc := range []struct {
		goos        string
		value, want int
	}{{"linux", 20, 0}, {"linux", 10, 10}, {"linux", 1, 19}, {"linux", 40, -20}, {"darwin", 0, 0}, {"darwin", 10, 10}} {
		if got := niceFromSyscall(tc.goos, tc.value); got != tc.want {
			t.Errorf("niceFromSyscall(%q, %d) = %d, want %d", tc.goos, tc.value, got, tc.want)
		}
	}
}

// TestQueueRunNiceAboveOwn runs one queue run (default queue_nice: nil selects 10)
// whose payload reports its own nice value and its child's, through
// `ps`, and exits 0.
func TestQueueRunNiceAboveOwn(t *testing.T) {
	if _, err := exec.LookPath("sh"); err != nil {
		t.Skip("no sh")
	}
	if _, err := exec.LookPath("ps"); err != nil {
		t.Skip("no ps")
	}
	qdir := t.TempDir()
	if err := EnsureDir(qdir); err != nil {
		t.Fatal(err)
	}
	work := t.TempDir()
	own := currentNice(t)
	want := own + 10
	if want > 19 {
		want = 19
	}
	childFile := filepath.Join(work, "child-nice")
	gcFile := filepath.Join(work, "grandchild-nice")
	script := filepath.Join(work, "nice.sh")
	body := "#!/bin/sh\n" +
		"ps -o ni= -p $$ > \"" + childFile + "\"\n" +
		"sh -c 'ps -o ni= -p $$ > \"" + gcFile + "\"'\n"
	if err := os.WriteFile(script, []byte(body), 0o700); err != nil {
		t.Fatal(err)
	}
	cmd := exec.Command(os.Args[0], helperFlag+"queue-run", "run", "--label", "nice-probe", "--", script)
	cmd.Dir = work
	cmd.Env = append(testenv.CleanEnv(t), "TEST_QUEUE_DIR="+qdir, "TEST_QUEUE_SLOTS=1", "SOHO_QUEUE_POLL_MS=10")
	cmd.SysProcAttr = &syscall.SysProcAttr{Setsid: true}
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("queue run err=%v out=%q", err, out)
	}
	for _, file := range []string{childFile, gcFile} {
		data, err := os.ReadFile(file)
		if err != nil {
			t.Fatal(err)
		}
		got, err := strconv.Atoi(strings.TrimSpace(string(data)))
		if err != nil {
			t.Fatalf("%s = %q: %v", file, data, err)
		}
		if got != want {
			t.Fatalf("%s nice=%d, want %d (own %d + 10)", file, got, want, own)
		}
	}
	if got := currentNice(t); got != own {
		t.Fatalf("queue run changed its caller's own nice to %d, want %d", got, own)
	}
}

// queue_nice=0 changes nothing: the payload keeps the caller's value.
func TestQueueRunNiceZeroChangesNothing(t *testing.T) {
	if _, err := exec.LookPath("sh"); err != nil {
		t.Skip("no sh")
	}
	if _, err := exec.LookPath("ps"); err != nil {
		t.Skip("no ps")
	}
	qdir := t.TempDir()
	if err := EnsureDir(qdir); err != nil {
		t.Fatal(err)
	}
	work := t.TempDir()
	own := currentNice(t)
	childFile := filepath.Join(work, "child-nice")
	script := filepath.Join(work, "nice0.sh")
	if err := os.WriteFile(script, []byte("#!/bin/sh\nps -o ni= -p $$ > \""+childFile+"\"\n"), 0o700); err != nil {
		t.Fatal(err)
	}
	zero := 0
	env := map[string]string{}
	for _, kv := range testenv.CleanEnv(t) {
		if k, v, ok := strings.Cut(kv, "="); ok {
			env[k] = v
		}
	}
	env["TEST_QUEUE_DIR"] = qdir
	env["TEST_QUEUE_SLOTS"] = "1"
	env["SOHO_QUEUE_POLL_MS"] = "10"
	// Run in this process with an explicit Nice of 0.
	var out, errOut bytes.Buffer
	code := Run([]string{"run", "--label", "nice-zero", "--", script},
		RunConfig{Dir: qdir, Slots: 1, Nice: &zero, Env: platform.Env(env), Cwd: work}, &out, &errOut)
	if code != 0 {
		t.Fatalf("code=%d stderr=%q", code, errOut.String())
	}
	data, err := os.ReadFile(childFile)
	if err != nil {
		t.Fatal(err)
	}
	got, err := strconv.Atoi(strings.TrimSpace(string(data)))
	if err != nil {
		t.Fatalf("child nice = %q: %v", data, err)
	}
	if got != own {
		t.Fatalf("child nice=%d, want %d (unchanged)", got, own)
	}
}
