package wait

import (
	"fmt"
	"github.com/djalmajr/soho/internal/testutil"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/djalmajr/soho/internal/core"
	"github.com/djalmajr/soho/internal/jsonjs"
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

// TestFix2SettledWorkspaceIDFromStateDir: the settle-time workspace
// id is the recorded state dir's last element (a state dir is the
// state root joined with the workspace id), resolved with no
// transport call; a dir with no clean last element yields "".
func TestFix2SettledWorkspaceIDFromStateDir(t *testing.T) {
	for _, tc := range []struct{ sd, want string }{
		{filepath.Join("state", "sW"), "sW"},
		{"/", ""},
		{".", ""},
		{"", ""},
	} {
		if got := settledWorkspaceID(tc.sd); got != tc.want {
			t.Fatalf("settledWorkspaceID(%q) = %q, want %q", tc.sd, got, tc.want)
		}
	}
}

// TestSoh544LiveChildHelper runs only as the live child of
// TestSoh544OwnerlessAndQueuedProcWarns: it sleeps briefly so the
// parent can read its pid and start time as a running process. In the
// parent run (no marker) it returns at once. Re-executing the test
// binary keeps the fixture portable (no external sleep binary), in
// the manner of internal/core's liveness helper.
func TestSoh544LiveChildHelper(t *testing.T) {
	if os.Getenv("SOH544_LIVE_CHILD") != "1" {
		return
	}
	time.Sleep(30 * time.Second)
}

// soh544LiveChild starts one short-lived live child process (the test
// binary re-executed as TestSoh544LiveChildHelper, sleeping), reads
// its start time with platform.ReadProc, and stops it in t.Cleanup by
// the pid it started. Each call yields a distinct pid, so rows for
// different processes never share the canonical pid+start-time key.
func soh544LiveChild(t *testing.T, env platform.Env) (int, string) {
	t.Helper()
	exe, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	cmd := exec.Command(exe, "-test.run=^TestSoh544LiveChildHelper$", "-test.timeout=60s")
	cmd.Env = append(testutil.CleanEnv(t), "SOH544_LIVE_CHILD=1")
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	pid := cmd.Process.Pid
	t.Cleanup(func() {
		_ = cmd.Process.Kill()
		_ = cmd.Wait()
	})
	deadline := time.Now().Add(10 * time.Second)
	for {
		started, live := platform.ReadProc(pid, env)
		if live == platform.ProcRunning && started != "" {
			return pid, started
		}
		if time.Now().After(deadline) {
			t.Fatalf("live child %d never read running (live=%v, started=%q)", pid, live, started)
		}
		time.Sleep(20 * time.Millisecond)
	}
}

// TestSoh544OwnerlessAndQueuedProcWarns: an ownerless row of the
// worker's pane and a still-queued registration warn once each; a
// queue row and a registry row sharing pid and start time (the same
// process, differing only in the sparser Created field) warn once,
// not twice; an ownerless row of another pane and a dead row stay
// silent. Every row that stands for a different process carries its
// own live child pid and start time, so the canonical-key merge
// (pid + start time) cannot collapse distinct processes into one.
func TestSoh544OwnerlessAndQueuedProcWarns(t *testing.T) {
	env := soh544Env()
	ownerlessPid, ownerlessStarted := soh544LiveChild(t, env)
	otherPanePid, otherPaneStarted := soh544LiveChild(t, env)
	dupPid, dupStarted := soh544LiveChild(t, env)
	queuedPid, queuedStarted := soh544LiveChild(t, env)
	sd := t.TempDir()
	dup := core.ProcRow{Pid: dupPid, Started: dupStarted, Name: "dupcmd --evil secret-token", Owner: "worker", Pane: "p1", Created: "c1"}
	rows := []core.ProcRow{
		{Pid: ownerlessPid, Started: ownerlessStarted, Name: "sleep --evil secret-token", Owner: "-", Pane: "p1", Created: "c2"},
		{Pid: otherPanePid, Started: otherPaneStarted, Name: "otherpane secret-token", Owner: "-", Pane: "p9", Created: "c3"},
		{Pid: soh544GonePid(t, env), Started: "Sat Oct  3 00:00:00 2026", Name: "gone", Owner: "-", Pane: "p1", Created: "c4"},
		dup,
	}
	if err := core.WriteProcs(sd, rows); err != nil {
		t.Fatal(err)
	}
	queueEnv := platform.Env{"PATH": env.Get("PATH"), "TMPDIR": t.TempDir()}
	dupQueued := dup
	dupQueued.Created = ""
	if _, err := core.QueueProc(queueEnv, "ws", sd, dupQueued); err != nil {
		t.Fatal(err)
	}
	if _, err := core.QueueProc(queueEnv, "ws", sd, core.ProcRow{Pid: queuedPid, Started: queuedStarted, Name: "queuedcmd", Owner: "worker", Pane: "p1", Created: "c5"}); err != nil {
		t.Fatal(err)
	}
	got := SettledLiveProcWarnings("worker", "p1", sd, "ws", queueEnv)
	if len(got) != 3 {
		t.Fatalf("warnings = %v, want 3 (ownerless mine, owned dup once, queued)", got)
	}
	joined := ""
	for _, w := range got {
		if w.Kind != WarningLiveProcess {
			t.Fatalf("kind = %q, want %q", w.Kind, WarningLiveProcess)
		}
		joined += w.Message + "\n"
	}
	for _, want := range []string{"(sleep)", "(dupcmd)", "(queuedcmd)"} {
		if !strings.Contains(joined, want) {
			t.Fatalf("warnings %q lack %s", joined, want)
		}
	}
	for _, silent := range []string{"otherpane", "secret-token", "gone"} {
		if strings.Contains(joined, silent) {
			t.Fatalf("warnings %q name %s, which must stay silent", joined, silent)
		}
	}
}

// TestSoh44CitationRootWorkerWorktree: with the caller in the main
// checkout and the worker's recorded worktree holding a longer file,
// citations resolve in the worktree (valid there, past end in main);
// without a sidecar the roster cwd is the root.
func TestSoh44CitationRootWorkerWorktree(t *testing.T) {
	worktree := t.TempDir()
	main := t.TempDir()
	write := func(dir, name, body string) {
		t.Helper()
		if err := os.WriteFile(filepath.Join(dir, name), []byte(body), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	write(worktree, "only.go", "1\n2\n3\n4\n5\n6\n7\n8\n9\n10\n")
	write(main, "only.go", "1\n2\n")
	sd := t.TempDir()
	report := filepath.Join(sd, "reports", "r.md")
	if err := os.MkdirAll(filepath.Join(sd, "briefs"), 0o700); err != nil {
		t.Fatal(err)
	}
	sidecar := fmt.Sprintf(`{"task_report":"stable/task.md","role":"implementer","submission":"accepted","arrival":"received","git_tree":%q,"git_head":"0123456789abcdef0123456789abcdef01234567"}`, worktree)
	if err := os.WriteFile(filepath.Join(sd, "briefs", "r.dispatch.json"), []byte(sidecar), 0o600); err != nil {
		t.Fatal(err)
	}
	pointer := jsonjs.O("current", report, "task_report", "stable/task.md", "role", "implementer")
	root := settledCitationRoot(sd, "worker", report, pointer, soh544Env())
	if root != worktree {
		t.Fatalf("citation root = %q, want the recorded worktree %q (never the caller cwd %q)", root, worktree, main)
	}
	text := "- valid in worktree `only.go:9`, missing `nope.go:1`.\n"
	got := CitationWarnings("worker", text, root)
	if len(got) != 1 || !strings.Contains(got[0].Message, "`nope.go:1`") {
		t.Fatalf("warnings = %v, want exactly the missing file (only.go:9 is past the main checkout's end but valid in the worktree)", got)
	}
	// No sidecar: the worker's roster cwd is the fallback root.
	rosterDir := t.TempDir()
	write(rosterDir, "f.go", "1\n2\n3\n4\n5\n")
	sd2 := t.TempDir()
	roster := "# name\tpane\tkind\trole\tfamily\tcreated_pane\tcwd\tstarted\tmodel\tapprovals\troles\tlane\n" +
		"worker\tp1\tpi\timplementer\tf\tp0\t" + rosterDir + "\t2026\n"
	if err := os.WriteFile(filepath.Join(sd2, "agents.tsv"), []byte(roster), 0o600); err != nil {
		t.Fatal(err)
	}
	if got := settledCitationRoot(sd2, "worker", report, nil, soh544Env()); got != rosterDir {
		t.Fatalf("fallback citation root = %q, want roster cwd %q", got, rosterDir)
	}
}

// TestSoh44ExtensionlessAndDoubleBacktickCitations: Makefile:99 on a
// 3-line Makefile warns; a missing extensionless token with a dot
// warns; localhost:8080, host:22 and a missing extensionless token
// without dot or slash stay silent; a double-backtick missing file
// warns.
func TestSoh44ExtensionlessAndDoubleBacktickCitations(t *testing.T) {
	root := t.TempDir()
	if err := os.WriteFile(filepath.Join(root, "Makefile"), []byte("one\ntwo\nthree\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(root, "LICENSE"), []byte("one\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	text := "- make `Makefile:99` past end, license `LICENSE:1` valid.\n" +
		"- double ``ghost.go:1`` missing, version `v1.2:3` missing with dot.\n" +
		"- hosts `localhost:8080` and `host:22` and bare `NopeFile:9` stay silent.\n"
	got := CitationWarnings("worker", text, root)
	if len(got) != 3 {
		t.Fatalf("warnings = %v, want 3 (Makefile past end, ghost, v1.2)", got)
	}
	joined := ""
	for _, w := range got {
		joined += w.Message + "\n"
	}
	for _, want := range []string{"`Makefile:99`", "`ghost.go:1`", "`v1.2:3`"} {
		if !strings.Contains(joined, want) {
			t.Fatalf("warnings %q lack %s", joined, want)
		}
	}
	for _, silent := range []string{"LICENSE", "localhost", "host:22", "NopeFile"} {
		if strings.Contains(joined, silent) {
			t.Fatalf("warnings %q name %s, which must stay silent", joined, silent)
		}
	}
}

// TestSoh44CitationInSameLineComment: a citation inside a same-line
// HTML comment is silent; one after the comment closes on the same
// line (or after a multi-line comment closes) is checked.
func TestSoh44CitationInSameLineComment(t *testing.T) {
	root := t.TempDir()
	if err := os.WriteFile(filepath.Join(root, "a.go"), []byte("one\ntwo\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	text := "- <!-- `ghost.go:1` hidden --> `a.go:99` past end warns.\n" +
		"<!--\n- `ghost2.go:1` inside multi-line.\n--> `a.go:88` after close warns.\n"
	got := CitationWarnings("worker", text, root)
	if len(got) != 2 {
		t.Fatalf("warnings = %v, want 2 (a.go:99 and a.go:88)", got)
	}
	joined := ""
	for _, w := range got {
		joined += w.Message + "\n"
	}
	for _, want := range []string{"`a.go:99`", "`a.go:88`"} {
		if !strings.Contains(joined, want) {
			t.Fatalf("warnings %q lack %s", joined, want)
		}
	}
	if strings.Contains(joined, "ghost") {
		t.Fatalf("warnings %q name a commented citation", joined)
	}
}

// TestSoh539BlockedWithoutLineNumber: a marker without a line number
// on an owned file warns once with the clean file name; a marker
// naming two paths warns for the first file only, cleanly. The Owned
// files heading spellings the brief lint accepts all parse.
func TestSoh539BlockedWithoutLineNumber(t *testing.T) {
	text := "blocked-by-scope: internal/wait/report_warnings.go — smallest change\n" +
		"blocked-by-scope: internal/wait/x.go:10 — see internal/core/y.go:5 — smallest change\n"
	got := BlockedOwnedWarnings("worker", text, []string{"internal/wait/"})
	if len(got) != 2 {
		t.Fatalf("warnings = %v, want 2 (no-line marker and first-of-two-paths)", got)
	}
	if !strings.Contains(got[0].Message, "'internal/wait/report_warnings.go'") {
		t.Fatalf("first warning = %q, want the clean no-line file name", got[0].Message)
	}
	if !strings.Contains(got[1].Message, "'internal/wait/x.go'") || strings.Contains(got[1].Message, "see internal") {
		t.Fatalf("second warning = %q, want only the first path, clean", got[1].Message)
	}
	for _, heading := range []string{"## Owned files", "## Owned Files", "# Owned files", "## Owned", "## Arquivos"} {
		owned := OwnedFilesFromBrief(heading + "\n\n- internal/wait/\n")
		if len(owned) != 1 || owned[0] != "internal/wait/" {
			t.Fatalf("heading %q: owned = %v, want [internal/wait/]", heading, owned)
		}
	}
	// A bullet naming two files owns both.
	owned := OwnedFilesFromBrief("## Owned files\n\n- internal/wait/, internal/core/\n")
	if len(owned) != 2 {
		t.Fatalf("two-file bullet owned = %v, want 2 patterns", owned)
	}
	coreText := "blocked-by-scope: internal/core/procs.go — smallest change\n"
	if got := BlockedOwnedWarnings("worker", coreText, owned); len(got) != 1 {
		t.Fatalf("warnings = %v, want the second bullet file to warn", got)
	}
}

// TestSoh539BlockedOwnedTwoPatternsOneWarning: a file matched by two
// Owned patterns earns exactly one warning.
func TestSoh539BlockedOwnedTwoPatternsOneWarning(t *testing.T) {
	text := "blocked-by-scope: internal/wait/x.go:10 — smallest change\n"
	got := BlockedOwnedWarnings("worker", text, []string{"internal/wait/", "internal/wait/*.go"})
	if len(got) != 1 {
		t.Fatalf("warnings = %v, want exactly one for a file matched by two patterns", got)
	}
}

// TestSoh961OwnedFilesReader: the wait reads an Owned item as the settled
// audit does. Each want is what the audit counts, written by hand.
func TestSoh961OwnedFilesReader(t *testing.T) {
	tree := filepath.ToSlash(t.TempDir())
	for _, tc := range []struct {
		name, section string
		want          []string
	}{
		{"inherit is no pattern", "- inherit: previous brief", []string{}},
		{"new tests is no pattern", "- new tests", []string{}},
		{"no files", "- n/a", []string{}},
		{"comma list", "- x/a.go, b.go", []string{"x/a.go", "b.go"}},
		{"backticked comma", "- `a, b.go`", []string{"a, b.go"}},
		{"backticked space", "- `my docs/a.md`", []string{"my docs/a.md"}},
		{"two backticks and prose", "- `x/a.go` and `y/b.go`", []string{"x/a.go", "y/b.go"}},
		{"a parenthesized reference", "- `x/a.go` (like `y/b.go`)", []string{"x/a.go"}},
		{"a negative label", "- x/a.go\n- Forbidden:\n- y/b.go", []string{"x/a.go"}},
		{"a deeper heading", "- x/a.go\n### More\n- y/b.go", []string{"x/a.go", "y/b.go"}},
		{"an absolute path in the worktree", "- " + tree + "/x/a.go", []string{"x/a.go"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got := OwnedFilesFromBrief("Worktree: " + tree + "\n\n## Owned files\n\n" + tc.section + "\n\n## Forbidden\n\n- z/c.go\n")
			if strings.Join(got, "|") != strings.Join(tc.want, "|") {
				t.Fatalf("owned = %q, want %q", got, tc.want)
			}
		})
	}
}

// TestSoh961BlockedOwnedGlobAndInherited is E5: a `**` glob and a list that
// dispatch expanded into the prompt both count, and a neighbor does not.
func TestSoh961BlockedOwnedGlobAndInherited(t *testing.T) {
	text := "blocked-by-scope: internal/a/b/c_test.go:3 — edit\nblocked-by-scope: internal/a/b/c.go:3 — edit\n"
	glob := "## Owned files\n\n- internal/**/*_test.go\n"
	inherited := "# Brief\n\n## Owned files\n\n- inherit: previous brief\n\n# Report contract\n\nOwned files as soho reads them:\n\n```text\ninternal/a/b/c_test.go\n```\n\n- Write it.\n"
	for name, body := range map[string]string{"glob": glob, "inherited": inherited} {
		t.Run(name, func(t *testing.T) {
			got := BlockedOwnedWarnings("worker", text, OwnedFilesFromBrief(body))
			if len(got) != 1 || !strings.Contains(got[0].Message, "'internal/a/b/c_test.go'") {
				t.Fatalf("warnings = %v, want one for the owned test file", got)
			}
		})
	}
	if paths := escapeOwnedLiteralPaths(inherited); len(paths) != 1 || paths[0] != "internal/a/b/c_test.go" {
		t.Fatalf("escape snapshot paths = %q, want the inherited file", paths)
	}
}
