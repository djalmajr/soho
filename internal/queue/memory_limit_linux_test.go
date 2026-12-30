//go:build linux

package queue

import (
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
	"time"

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
		if out := readFileString(q.outPath); out != "hello\n" {
			t.Fatalf("%s stdout = %q, want the line of the command", label, out)
		}
		rec := readWeightRecord(qdir, resolveRepoPath(p), label)
		if rec == nil || len(rec.Runs) != 1 || rec.Runs[0].Exit != 7 || rec.Runs[0].WallMs <= 0 {
			t.Fatalf("%s record = %+v, want its one run measured", label, rec)
		}
		// One word per value, so strings.Fields sees all five.
		return strings.Join([]string{read(".pid"), read(".pgid"), read(".nice"), read(".fd3"), read(".env")}, " "), q.stderr(), code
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
	// The comparison discriminates: a different nice value or a
	// missing fd 3 must make it fail.
	niceField := ""
	for _, f := range strings.Fields(plain) {
		if strings.HasPrefix(f, "nice=") {
			niceField = f
		}
	}
	if niceField == "" {
		t.Fatalf("identity %q carries no nice value to vary", plain)
	}
	niceChanged := strings.Replace(plain, niceField, "nice=99", 1)
	if normalize(niceChanged) == normalize(limited) {
		t.Fatalf("comparison accepts a different nice value: %q vs %q", niceChanged, limited)
	}
	fidChanged := strings.Replace(plain, "fd3=yes", "fd3=no", 1)
	if normalize(fidChanged) == normalize(limited) {
		t.Fatalf("comparison accepts a missing fd 3: %q vs %q", fidChanged, limited)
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

// In a terminal, a command under a limit reads a line, keeps the terminal
// in the group of the shell, and dies by Ctrl-C with 130.
func TestMemoryMaxLinuxTerminal(t *testing.T) {
	requireMemoryLimitProbe(t)
	qdir, _ := queueDir(t)
	p := projectDir(t)
	script := "BIN=$1; QDIR=$2; P=$3; trap : INT\n" + sohoCmd() + ` run --memory-max 1G --label tty-limit -- /bin/sh -c 'echo $$ > "$1"; IFS= read -r line; printf "got:%s\n" "$line"; exec sleep 30' sh "$P/payload.pid"
echo $? > "$P/code"
sleep 30`
	proc := startShellStarter(t, p, qdir, script)
	_ = recordPid(t, filepath.Join(p, "payload.pid"))
	waitRunningLine(t, proc, "tty-limit")
	before := ttyForeground(t, proc.master)
	if _, err := proc.master.WriteString("hello\n"); err != nil {
		t.Fatal(err)
	}
	deadline := time.Now().Add(5 * time.Second)
	for !proc.out.contains("got:hello") {
		if time.Now().After(deadline) {
			t.Fatalf("the command never read the line; master=%q stderr=%q", proc.out.String(), proc.stderr())
		}
		time.Sleep(10 * time.Millisecond)
	}
	if now := ttyForeground(t, proc.master); now != before || now != proc.cmd.Process.Pid {
		t.Fatalf("foreground group = %d, before %d, want the one of the shell %d", now, before, proc.cmd.Process.Pid)
	}
	if strings.Contains(proc.stderr(), "memory limit not applied") {
		t.Fatalf("stderr = %q, want the limit applied", proc.stderr())
	}
	if _, err := proc.master.WriteString("\x03"); err != nil {
		t.Fatal(err)
	}
	pollFile(t, filepath.Join(p, "code"), "130")
}

// F5.1: a command made while the job waits runs, with and without
// the limit: a relative command and one found by PATH.
func TestMemoryMaxLinuxLateCommand(t *testing.T) {
	requireMemoryLimitProbe(t)
	qdir, _ := queueDir(t)
	p := projectDir(t)
	late := func(t *testing.T, args []string, env platform.Env, create func()) (int, string) {
		t.Helper()
		pidFile := filepath.Join(t.TempDir(), "late-holder.pid")
		_ = startQueueRun(t, p, qdir, 1, "run", "--label", "late-holder", "--", os.Args[0], helperFlag+"sleep", pidFile)
		_ = waitFile(t, pidFile)
		type result struct {
			code int
			err  string
		}
		done := make(chan result, 1)
		var errBuf strings.Builder
		go func() {
			code := Run(args, RunConfig{Dir: qdir, Slots: 1, Cwd: p, Env: env}, io.Discard, &errBuf)
			done <- result{code, errBuf.String()}
		}()
		// The job waits behind the holder; the command appears
		// only now, then the holder is killed and the job starts.
		time.Sleep(300 * time.Millisecond)
		create()
		killPayloadPid(t, pidFile)
		select {
		case r := <-done:
			return r.code, r.err
		case <-time.After(10 * time.Second):
			t.Fatalf("late command run %v did not finish", args)
			return 0, ""
		}
	}
	baseEnv := platform.EnvFromOS()
	baseEnv["SOHO_QUEUE_POLL_MS"] = "50"
	script := "#!/bin/sh\nexit 0\n"
	// Relative, with and without the limit.
	for _, extra := range [][]string{{"--memory-max", "1G"}, nil} {
		args := append([]string{"run", "--label", "late-relative"}, append(extra, "--", "./late.sh")...)
		code, errText := late(t, args, baseEnv, func() {
			if err := os.WriteFile(filepath.Join(p, "late.sh"), []byte(script), 0o755); err != nil {
				t.Fatal(err)
			}
		})
		if code != 0 {
			t.Fatalf("late relative %v code = %d, want 0 (stderr=%q)", extra, code, errText)
		}
	}
	// Found by PATH, with the limit.
	lateDir := filepath.Join(p, "bindir")
	if err := os.MkdirAll(lateDir, 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", lateDir+string(os.PathListSeparator)+baseEnv.Get("PATH"))
	pathEnv := platform.EnvFromOS()
	pathEnv["SOHO_QUEUE_POLL_MS"] = "50"
	code, errText := late(t, []string{"run", "--memory-max", "1G", "--label", "late-path", "--", "lateprog"}, pathEnv, func() {
		if err := os.WriteFile(filepath.Join(lateDir, "lateprog"), []byte(script), 0o755); err != nil {
			t.Fatal(err)
		}
	})
	if code != 0 {
		t.Fatalf("late PATH code = %d, want 0 (stderr=%q)", code, errText)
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
	// No unit of this run's own soho stays: only the PID of the
	// soho this test started is looked for, so a real job on the
	// machine with another PID does not make the test fail.
	prefix := fmt.Sprintf("soho-queue-%d-", q.cmd.Process.Pid)
	out, err := exec.Command("systemctl", "--user", "list-units", "--all", "--type=scope", "--no-legend").Output()
	if err != nil {
		t.Fatalf("systemctl list-units: %v", err)
	}
	for _, line := range strings.Split(string(out), "\n") {
		if strings.Contains(line, prefix) {
			t.Fatalf("unit of this run left behind: %q", line)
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
