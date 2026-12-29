//go:build linux

package queue

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"syscall"
	"testing"

	"github.com/djalmajr/soho/internal/platform"
)

// requireMemoryLimitProbe skips when this host cannot enforce a
// limit (the same decision a run makes), naming the reason.
func requireMemoryLimitProbe(t *testing.T) {
	t.Helper()
	applied, reason, _ := decideMemoryLimit("linux", platform.EnvFromOS().List())
	if !applied {
		t.Skipf("memory limit probe does not pass here: %s", reason)
	}
}

// E4: with the limit applied, PID, group, fd 3, nice, environment,
// streams and exit code are the ones of a run with no limit.
func TestMemoryMaxLinuxRunParity(t *testing.T) {
	requireMemoryLimitProbe(t)
	qdir, _ := queueDir(t)
	p := projectDir(t)
	infoFile := filepath.Join(p, "info")
	// The script reports its own identity to a file and its stdout.
	script := "#!/bin/sh\n" +
		"printf 'pid=%s\\n' \"$$\" > " + infoFile + ".pid\n" +
		"printf 'pgid=%s\\n' \"$(ps -o pgid= -p $$ | tr -d ' ')\" > " + infoFile + ".pgid\n" +
		"printf 'nice=%s\\n' \"$(ps -o ni= -p $$ | tr -d ' ')\" > " + infoFile + ".nice\n" +
		"if [ -r /dev/fd/3 ]; then printf 'fd3=yes\\n' > " + infoFile + ".fd3; else printf 'fd3=no\\n' > " + infoFile + ".fd3; fi\n" +
		"printf 'env=%s\\n' \"$SOHO_QUEUE_POLL_MS\" > " + infoFile + ".env\n" +
		"printf 'hello\\n'\n" +
		"exit 7\n"
	scriptPath := filepath.Join(p, "report.sh")
	if err := os.WriteFile(scriptPath, []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	runOne := func(label string, extra ...string) (string, string, int) {
		for _, suffix := range []string{".pid", ".pgid", ".nice", ".fd3", ".env"} {
			_ = os.Remove(infoFile + suffix)
		}
		q := startQueueRun(t, p, qdir, 1, append([]string{"run", "--label", label}, append(extra, "--", scriptPath)...)...)
		code := q.waitCode(t)
		read := func(suffix string) string {
			data, err := os.ReadFile(infoFile + suffix)
			if err != nil {
				t.Fatalf("%s %s: %v", label, suffix, err)
			}
			return strings.TrimSpace(string(data))
		}
		return read(".pid") + read(".pgid") + read(".nice") + read(".fd3") + read(".env"), q.stderr(), code
	}
	plain, plainErr, plainCode := runOne("plain")
	limited, limitedErr, limitedCode := runOne("limited", "--memory-max", "1G")
	if plainCode != 7 || limitedCode != 7 {
		t.Fatalf("codes plain=%d limited=%d, want both 7 (stderr plain=%q limited=%q)", plainCode, limitedCode, plainErr, limitedErr)
	}
	// The two runs differ only in the PIDs, and those are equal
	// between pid and pgid in background mode.
	normalize := func(s string) string {
		fields := strings.Fields(s)
		for i, f := range fields {
			if strings.HasPrefix(f, "pid=") || strings.HasPrefix(f, "pgid=") {
				fields[i] = f[:strings.Index(f, "=")+1] + "X"
			}
		}
		return strings.Join(fields, " ")
	}
	if normalize(plain) != normalize(limited) {
		t.Fatalf("identity plain=%q limited=%q, want the same pid/pgid, nice, fd 3 and environment", plain, limited)
	}
	// pid == pgid in background mode (own group), for both runs.
	for _, s := range []string{plain, limited} {
		var pid, pgid string
		for _, f := range strings.Fields(s) {
			if strings.HasPrefix(f, "pid=") {
				pid = strings.TrimPrefix(f, "pid=")
			}
			if strings.HasPrefix(f, "pgid=") {
				pgid = strings.TrimPrefix(f, "pgid=")
			}
		}
		if pid == "" || pid != pgid {
			t.Fatalf("identity = %q, want pid == pgid", s)
		}
	}
	// fd 3 was inherited.
	if !strings.Contains(plain, "fd3=yes") {
		t.Fatalf("identity = %q, want fd3=yes", plain)
	}
	if !strings.Contains(plain, "env=50") {
		t.Fatalf("identity = %q, want the queue environment", plain)
	}
	if strings.Contains(limitedErr, "memory limit not applied") {
		t.Fatalf("limited stderr = %q, want no fallback line", limitedErr)
	}
}

// E4 signal parity: a SIGTERM to soho under a limit reaches the
// payload's group like a run with no limit, ending 143.
func TestMemoryMaxLinuxSignalParity(t *testing.T) {
	requireMemoryLimitProbe(t)
	qdir, _ := queueDir(t)
	p := projectDir(t)
	pidFile := filepath.Join(p, "holder.pid")
	q := startQueueRun(t, p, qdir, 1, "run", "--memory-max", "1G", "--label", "limited-sleep", "--", os.Args[0], helperFlag+"sleep", pidFile)
	_ = waitFile(t, pidFile)
	q.signal(t, syscall.SIGTERM)
	if code := q.waitCode(t); code != 143 {
		t.Fatalf("limited SIGTERM code = %d, want 143 (stderr=%q)", code, q.stderr())
	}
}

// E5: a command past 64 MB ends, the line appears, no unit stays,
// and the slot is free. The parent of a child that goes past dies
// with it (systemd ends the others of the scope).
func TestMemoryMaxLinuxOverLimit(t *testing.T) {
	requireMemoryLimitProbe(t)
	qdir, o := queueDir(t)
	p := projectDir(t)
	pidFile := filepath.Join(p, "over.pid")
	q := startQueueRun(t, p, qdir, 1, "run", "--memory-max", "64M", "--label", "over-limit", "--", os.Args[0], helperFlag+"mem-holder", pidFile)
	code := q.waitCode(t)
	if code != 137 && code != 143 {
		t.Fatalf("over-limit code = %d, want 137 or 143 (stderr=%q)", code, q.stderr())
	}
	if !strings.Contains(q.stderr(), "soho queue: over-limit went past its memory limit of 64M") {
		t.Fatalf("stderr = %q, want the over-limit line", q.stderr())
	}
	// No soho-queue unit stays.
	out, err := exec.Command("systemctl", "--user", "list-units", "--all", "--type=scope", "--no-legend").Output()
	if err != nil {
		t.Fatalf("systemctl list-units: %v", err)
	}
	for _, line := range strings.Split(string(out), "\n") {
		if strings.Contains(line, "soho-queue-") {
			t.Fatalf("unit left behind: %q", line)
		}
	}
	// The slot is free: a plain job starts at once.
	plain := startQueueRun(t, p, qdir, 1, "run", "--label", "after-over", "--", os.Args[0], helperFlag+"exit", "0")
	if code := plain.waitCode(t); code != 0 {
		t.Fatalf("job after over-limit = %d, want 0", code)
	}
	_ = o
}

// E5.1: a child goes past the limit and the parent does not; the
// job still ends with the over-limit line.
func TestMemoryMaxLinuxChildOverLimit(t *testing.T) {
	requireMemoryLimitProbe(t)
	qdir, _ := queueDir(t)
	p := projectDir(t)
	pidFile := filepath.Join(p, "child.pid")
	q := startQueueRun(t, p, qdir, 1, "run", "--memory-max", "64M", "--label", "child-over", "--", os.Args[0], helperFlag+"mem-parent", pidFile)
	code := q.waitCode(t)
	if code != 137 && code != 143 {
		t.Fatalf("child-over code = %d, want 137 or 143 (stderr=%q)", code, q.stderr())
	}
	if !strings.Contains(q.stderr(), "soho queue: child-over went past its memory limit of 64M") {
		t.Fatalf("stderr = %q, want the over-limit line", q.stderr())
	}
}

// E5.1: --stop and Ctrl-C still end a job under a limit.
func TestMemoryMaxLinuxStopAndInterrupt(t *testing.T) {
	requireMemoryLimitProbe(t)
	qdir, _ := queueDir(t)
	p := projectDir(t)
	pidFile := filepath.Join(p, "stop.pid")
	q := startQueueRun(t, p, qdir, 1, "run", "--memory-max", "1G", "--max-hold", "1s", "--stop", "--label", "limited-stop", "--", os.Args[0], helperFlag+"sleep", pidFile)
	_ = waitFile(t, pidFile)
	if code := q.waitCode(t); code != 124 {
		t.Fatalf("--stop under a limit = %d, want 124 (stderr=%q)", code, q.stderr())
	}
	pidFile2 := filepath.Join(p, "int.pid")
	q2 := startQueueRun(t, p, qdir, 1, "run", "--memory-max", "1G", "--label", "limited-int", "--", os.Args[0], helperFlag+"sleep", pidFile2)
	_ = waitFile(t, pidFile2)
	q2.signal(t, syscall.SIGINT)
	if code := q2.waitCode(t); code != 130 {
		t.Fatalf("SIGINT under a limit = %d, want 130 (stderr=%q)", code, q2.stderr())
	}
}
