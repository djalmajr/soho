//go:build !windows

package queue

import (
	"path/filepath"
	"syscall"
	"testing"
	"time"
)

// A command under `soho once` in a terminal, by hand and by `queue run
// --once`, reads a line (a group of its own would be stopped), and one
// Ctrl-C ends it with 130.
func TestOnceTTYReadsAndStops(t *testing.T) {
	bin := buildSohoBinaryForQueueTest(t)
	for name, start := range map[string]string{
		"by hand":  `XDG_STATE_HOME="$P/state" "$SOHO" once --`,
		"by queue": `TEST_SOHO_BIN="$SOHO" XDG_STATE_HOME="$P/state" ` + sohoCmd() + ` run --once --label tty-once --`,
	} {
		t.Run(name, func(t *testing.T) {
			qdir, _ := queueDir(t)
			p := gitRepoForQueueTest(t)
			script := "BIN=$1; QDIR=$2; P=$3; SOHO='" + bin + "'; trap : INT\n" + start + ` /bin/sh -c 'echo $$ > "$1"; IFS= read -r line; printf "got:%s\n" "$line"; exec sleep 30' sh "$P/payload.pid"
echo $? > "$P/code"
sleep 30`
			proc := startShellStarter(t, p, qdir, script)
			payload := recordPid(t, filepath.Join(p, "payload.pid"))
			if _, err := proc.master.WriteString("hello\n"); err != nil {
				t.Fatal(err)
			}
			deadline := time.Now().Add(5 * time.Second)
			for !proc.out.contains("got:hello") {
				if time.Now().After(deadline) {
					t.Fatalf("the command never read the line (state %q); out=%q stderr=%q", procState(payload), proc.out.String(), proc.stderr())
				}
				time.Sleep(10 * time.Millisecond)
			}
			if _, err := proc.master.WriteString("\x03"); err != nil {
				t.Fatal(err)
			}
			pollFile(t, filepath.Join(p, "code"), "130")
			if syscall.Kill(payload, 0) == nil {
				t.Fatalf("the command is still alive after Ctrl-C (state %q)", procState(payload))
			}
		})
	}
}
