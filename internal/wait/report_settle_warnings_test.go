package wait

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/djalmajr/soho/internal/core"
	"github.com/djalmajr/soho/internal/platform"
)

// soh544Env is the identity-read environment of these tests: the real
// process table through the system PATH, so a row for this test process
// reads running with its real start time.
func soh544Env() platform.Env {
	return platform.Env{"PATH": "/usr/bin:/bin"}
}

// soh544GonePid finds a pid the identity read proves gone, without ever
// signalling anything: a probe of high pids until one reads gone.
func soh544GonePid(t *testing.T, env platform.Env) int {
	t.Helper()
	for pid := 4194304 - 1; pid > 4194304-64; pid-- {
		row := core.ProcRow{Pid: pid, Started: "Sat Oct  3 00:00:00 2026", Name: "gone", Owner: "worker"}
		if core.ProcRowState(row, env) == "gone" {
			return pid
		}
	}
	t.Fatal("no proven-gone pid found in the probe range")
	return 0
}

// TestSoh544LiveRegisteredProcWarnsOnce: a fake registry with one live
// registered process (this test process, under its real start identity),
// one dead one and one reused-pid one earns exactly one warning, naming
// the pid and the command name only — never an argument — with the stop
// hint. Nothing is signalled.
func TestSoh544LiveRegisteredProcWarnsOnce(t *testing.T) {
	env := soh544Env()
	self := os.Getpid()
	started, live := platform.ReadProc(self, env)
	if live != platform.ProcRunning {
		t.Fatalf("the test process itself must read running (live=%v, started=%q); cannot prove the live row", live, started)
	}
	rows := []core.ProcRow{
		{Pid: soh544GonePid(t, env), Started: "Sat Oct  3 00:00:00 2026", Name: "sleep", Owner: "worker"},
		{Pid: self, Started: "Sun Sep 07 09:08:07 2025", Name: "reused", Owner: "worker"},
		{Pid: self, Started: started, Name: "sleep --evil secret-token", Owner: "worker"},
		{Pid: self, Started: started, Name: "sleep", Owner: "other-worker"},
	}
	dir := t.TempDir()
	if err := core.WriteProcs(dir, rows); err != nil {
		t.Fatal(err)
	}
	stored, err := core.ReadProcs(dir)
	if err != nil {
		t.Fatal(err)
	}
	got := LiveRegisteredProcWarnings("worker", stored, env)
	if len(got) != 1 {
		t.Fatalf("warnings = %v, want exactly one for the live registered row", got)
	}
	msg := got[0].Message
	if got[0].Kind != WarningLiveProcess {
		t.Fatalf("kind = %q, want %q", got[0].Kind, WarningLiveProcess)
	}
	for _, want := range []string{fmt.Sprintf("process %d (sleep)", self), fmt.Sprintf("soho procs stop %d", self)} {
		if !strings.Contains(msg, want) {
			t.Fatalf("warning %q lacks %q", msg, want)
		}
	}
	for _, forbidden := range []string{"secret-token", "--evil", "reused"} {
		if strings.Contains(msg, forbidden) {
			t.Fatalf("warning %q leaks %q (arguments or a non-live row)", msg, forbidden)
		}
	}
}

// TestSoh44CitationWarnings: a report citing an existing file:line, a
// missing file and a line past the end earns exactly two warnings, none
// for the valid citation; a citation inside a fenced block and hostile
// absolute or parent-relative paths earn none and read nothing outside
// the fixture worktree.
func TestSoh44CitationWarnings(t *testing.T) {
	root := t.TempDir()
	if err := os.WriteFile(filepath.Join(root, "a.go"), []byte("one\ntwo\nthree\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	text := "# Report\n\n" +
		"- valid `a.go:2` and range `a.go:1-3`.\n" +
		"- missing `nope.go:1`.\n" +
		"- past end `a.go:99` and range past end `a.go:2-99`.\n" +
		"```\n- fenced `fenced.go:1` ignored.\n```\n" +
		"- hostile `/etc/hosts.go:1` and `../outside.go:1` ignored.\n"
	got := CitationWarnings("worker", text, root)
	if len(got) != 3 {
		t.Fatalf("warnings = %v, want 3 (missing file, past end, range past end)", got)
	}
	joined := ""
	for _, w := range got {
		if w.Kind != WarningCitation {
			t.Fatalf("kind = %q, want %q", w.Kind, WarningCitation)
		}
		joined += w.Message + "\n"
	}
	for _, want := range []string{"`nope.go:1`", "`a.go:99`", "`a.go:2-99`"} {
		if !strings.Contains(joined, want) {
			t.Fatalf("warnings %q lack the citation %s", joined, want)
		}
	}
	for _, silent := range []string{"`a.go:2`", "`a.go:1-3`", "fenced.go", "outside.go", "hosts.go"} {
		if strings.Contains(joined, silent) {
			t.Fatalf("warnings %q name %s, which must stay silent", joined, silent)
		}
	}
}

// TestSoh539BlockedOwnedWarns: a blocked-by-scope marker naming a file in
// the brief's Owned files warns once; one naming a file outside them
// warns nothing.
func TestSoh539BlockedOwnedWarns(t *testing.T) {
	text := "- [partial] one\nblocked-by-scope: internal/wait/report_warnings.go:10 — smallest change\n" +
		"- [partial] two\nblocked-by-scope: internal/core/procs.go:5 — smallest change\n"
	owned := OwnedFilesFromBrief("## Owned files\n\n- internal/wait/\n- `internal/reportscan/`\n")
	got := BlockedOwnedWarnings("worker", text, owned)
	if len(got) != 1 {
		t.Fatalf("warnings = %v, want exactly one (the owned file)", got)
	}
	if got[0].Kind != WarningBlockedOwned || !strings.Contains(got[0].Message, "internal/wait/report_warnings.go") {
		t.Fatalf("warning = %+v, want the owned-file warning naming the path", got[0])
	}
	if strings.Contains(got[0].Message, "internal/core/procs.go") {
		t.Fatalf("warning %q names the non-owned file", got[0].Message)
	}
}

// TestSoh544CleanReportControl: a clean report — a valid citation, a
// blocked-by-scope marker outside Owned files, no registry rows — earns
// none of the three new warnings (E4 control).
func TestSoh544CleanReportControl(t *testing.T) {
	root := t.TempDir()
	if err := os.WriteFile(filepath.Join(root, "a.go"), []byte("one\ntwo\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	text := "- [done] thing at `a.go:2`\nblocked-by-scope: internal/core/procs.go:5 — smallest change\n"
	if got := CitationWarnings("worker", text, root); len(got) != 0 {
		t.Fatalf("citation warnings = %v, want none", got)
	}
	if got := BlockedOwnedWarnings("worker", text, []string{"internal/wait/"}); len(got) != 0 {
		t.Fatalf("blocked-owned warnings = %v, want none", got)
	}
	if got := LiveRegisteredProcWarnings("worker", nil, soh544Env()); len(got) != 0 {
		t.Fatalf("live-process warnings = %v, want none", got)
	}
}
