package cli

import (
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/djalmajr/soho/internal/core"
	"github.com/djalmajr/soho/internal/platform"
	"github.com/djalmajr/soho/internal/testutil/fakecli"
)

func init() {
	// No cli test reads this host's orphan processes: the seam lists none
	// (on every platform, so the Windows line stays out of the other
	// tests' output too). The orphan tests below set their own list.
	orphanProcesses = func() ([]platform.OrphanProc, error) { return nil, nil }
}

// orphanScopeFixture is a procs fixture with one directory of each scope
// kind, plus two outside the project: an unrelated one and a sibling of
// the copy whose name only extends the copy's (copy-2).
type orphanScopeFixture struct {
	*procsFixture
	copy, state, scratch, worktree, root, outside, sibling string
}

func orphanResolvedDir(t *testing.T, path string) string {
	t.Helper()
	if err := os.MkdirAll(path, 0o700); err != nil {
		t.Fatal(err)
	}
	resolved, err := filepath.EvalSymlinks(path)
	if err != nil {
		t.Fatal(err)
	}
	return resolved
}

func newOrphanScopeFixture(t *testing.T) *orphanScopeFixture {
	t.Helper()
	f := newProcsFixture(t)
	base := t.TempDir()
	o := &orphanScopeFixture{
		procsFixture: f,
		copy:         orphanResolvedDir(t, filepath.Join(base, "copy")),
		sibling:      orphanResolvedDir(t, filepath.Join(base, "copy-2")),
		state:        orphanResolvedDir(t, f.state),
		scratch:      orphanResolvedDir(t, filepath.Join(f.env.Get("TMPDIR"), "soho", "ws")),
		worktree:     orphanResolvedDir(t, filepath.Join(base, "wt")),
		root:         orphanResolvedDir(t, f.cwd),
		outside:      orphanResolvedDir(t, filepath.Join(base, "elsewhere")),
	}
	// A copy of a live owner: gc never removes it, whatever the age.
	if err := core.WriteCopies(f.state, []core.CopyRow{{Path: o.copy, Owner: "worker", Pane: "p-worker", Created: core.FrictionISO(platform.Now()), Source: "-", Origin: "add"}}); err != nil {
		t.Fatal(err)
	}
	oldTrees := orphanWorktrees
	orphanWorktrees = func(string, platform.Env) []string { return []string{o.root, o.worktree} }
	t.Cleanup(func() { orphanWorktrees = oldTrees })
	return o
}

// stubOrphans makes the platform list return list, and the cwd re-read
// return each listed cwd (cwds overrides it per pid).
func stubOrphans(t *testing.T, list []platform.OrphanProc, cwds map[int]string) {
	t.Helper()
	oldList, oldCwd := orphanProcesses, orphanProcCwd
	orphanProcesses = func() ([]platform.OrphanProc, error) { return list, nil }
	orphanProcCwd = func(pid int) (string, error) {
		if cwd, ok := cwds[pid]; ok {
			return cwd, nil
		}
		for _, proc := range list {
			if proc.Pid == pid {
				return proc.Cwd, nil
			}
		}
		return "", os.ErrNotExist
	}
	t.Cleanup(func() { orphanProcesses, orphanProcCwd = oldList, oldCwd })
}

// realOrphan is a live process this test owns (killed in the cleanup),
// presented as an orphan with cwd and the given age; its identity is the
// real one, so the re-check before the signal passes unless the test
// changes it.
func (o *orphanScopeFixture) realOrphan(t *testing.T, cwd string, age time.Duration) platform.OrphanProc {
	t.Helper()
	pid := o.sleeper(t)
	identity, name, live := platform.ProcStartIdentity(pid, o.env)
	if live != platform.ProcRunning {
		t.Fatalf("the sleeper %d is not running", pid)
	}
	return platform.OrphanProc{Pid: pid, Identity: identity, Name: name, Cwd: cwd, Started: platform.Now().Add(-age)}
}

func fakeOrphan(pid int, name, cwd string, age time.Duration) platform.OrphanProc {
	return platform.OrphanProc{Pid: pid, Identity: "fake:" + strconv.Itoa(pid), Name: name, Cwd: cwd, Started: platform.Now().Add(-age)}
}

// TestProcsListsProjectOrphansByScope pins the procs block: the five
// scope kinds, in the platform's order, with the line layout; a cwd
// outside the project, one in a sibling whose name only extends the
// copy's, and a pid procs.tsv holds are left out.
func TestProcsListsProjectOrphansByScope(t *testing.T) {
	o := newOrphanScopeFixture(t)
	o.writeProcs(t, core.ProcRow{Pid: 4000009, Started: "Sun Oct  3 00:00:00 2026", Name: "sleep", Owner: "-", Pane: "-", Created: core.FrictionISO(platform.Now())})
	stubOrphans(t, []platform.OrphanProc{
		fakeOrphan(4000001, "node", filepath.Join(o.copy, "web"), 3*time.Hour),
		fakeOrphan(4000002, "go", o.state, 3*time.Hour),
		fakeOrphan(4000003, "vite", filepath.Join(o.scratch, "x"), 30*time.Minute),
		fakeOrphan(4000004, "zsh", o.worktree, 3*time.Hour),
		fakeOrphan(4000005, "nvim", filepath.Join(o.root, "src"), 3*time.Hour),
		fakeOrphan(4000006, "other", o.outside, 3*time.Hour),
		fakeOrphan(4000007, "sib", o.sibling, 3*time.Hour),
		fakeOrphan(4000009, "sleep", o.copy, 3*time.Hour),
	}, nil)
	code, out, errOut := o.run(t, "procs")
	if code != 0 || errOut != "" {
		t.Fatalf("procs: code=%d err=%q out=%q", code, errOut, out)
	}
	want := "4000009  sleep  -  0m  gone\n" +
		"unregistered orphan processes in this project:\n" +
		"4000001  node  3h  " + filepath.Join(o.copy, "web") + "  (copy)\n" +
		"4000002  go  3h  " + o.state + "  (state)\n" +
		"processes started from this project that soho did not register (daemons, editors, shells; never stopped):\n" +
		"4000003  vite  30m  " + filepath.Join(o.scratch, "x") + "  (scratch)\n" +
		"4000004  zsh  3h  " + o.worktree + "  (worktree)\n" +
		"4000005  nvim  3h  " + filepath.Join(o.root, "src") + "  (root)\n"
	if out != want {
		t.Fatalf("procs output = %q; want %q", out, want)
	}
}

// TestProcsOrphanBlockAbsentAndWindowsLine: no orphan in the project
// prints no block; the platform's not-detected answer (Windows) prints
// the one line, after the registry lines.
func TestProcsOrphanBlockAbsentAndWindowsLine(t *testing.T) {
	o := newOrphanScopeFixture(t)
	t.Run("no orphan in the project, no block", func(t *testing.T) {
		stubOrphans(t, []platform.OrphanProc{fakeOrphan(4000006, "other", o.outside, 3*time.Hour)}, nil)
		code, out, errOut := o.run(t, "procs")
		if code != 0 || errOut != "" || out != "no registered processes\n" {
			t.Fatalf("procs: code=%d err=%q out=%q; want only the empty registry line", code, errOut, out)
		}
	})
	t.Run("only stoppable group", func(t *testing.T) {
		stubOrphans(t, []platform.OrphanProc{fakeOrphan(4000001, "node", o.copy, 3*time.Hour)}, nil)
		code, out, errOut := o.run(t, "procs")
		want := "no registered processes\nunregistered orphan processes in this project:\n" +
			"4000001  node  3h  " + o.copy + "  (copy)\n"
		if code != 0 || errOut != "" || out != want {
			t.Fatalf("procs: code=%d err=%q out=%q; want %q", code, errOut, out, want)
		}
	})
	t.Run("only non-stoppable group", func(t *testing.T) {
		stubOrphans(t, []platform.OrphanProc{fakeOrphan(4000005, "nvim", o.root, 3*time.Hour)}, nil)
		code, out, errOut := o.run(t, "procs")
		want := "no registered processes\nprocesses started from this project that soho did not register (daemons, editors, shells; never stopped):\n" +
			"4000005  nvim  3h  " + o.root + "  (root)\n"
		if code != 0 || errOut != "" || out != want {
			t.Fatalf("procs: code=%d err=%q out=%q; want %q", code, errOut, out, want)
		}
	})
	t.Run("Windows detects none and says so", func(t *testing.T) {
		old := orphanProcesses
		orphanProcesses = func() ([]platform.OrphanProc, error) { return nil, platform.ErrOrphansNotDetected }
		t.Cleanup(func() { orphanProcesses = old })
		code, out, errOut := o.run(t, "procs")
		want := "no registered processes\nunregistered processes: not detected on Windows (only registered processes are listed)\n"
		if code != 0 || errOut != "" || out != want {
			t.Fatalf("procs: code=%d err=%q out=%q; want %q", code, errOut, out, want)
		}
		code, out, errOut = o.run(t, "gc")
		if code != 0 || errOut != "" || strings.Contains(out, "unregistered orphan") || strings.Contains(out, "unregistered processes: not detected") {
			t.Fatalf("gc: code=%d err=%q out=%q; gc shows no orphan block on Windows", code, errOut, out)
		}
	})
}

// TestGcOrphanDryRun pins the dry-run block: only old enough copy and
// state orphans appear, with a hint; --older-than 0 includes a young copy.
func TestGcOrphanDryRun(t *testing.T) {
	o := newOrphanScopeFixture(t)
	stubOrphans(t, []platform.OrphanProc{
		fakeOrphan(4000001, "node", o.copy, 3*time.Hour),
		fakeOrphan(4000002, "go", o.state, 3*time.Hour),
		fakeOrphan(4000003, "vite", o.scratch, 30*time.Minute),
		fakeOrphan(4000004, "zsh", o.worktree, 3*time.Hour),
		fakeOrphan(4000005, "nvim", o.root, 30*time.Minute),
		fakeOrphan(4000006, "other", o.outside, 3*time.Hour),
		fakeOrphan(4000008, "tsc", filepath.Join(o.copy, "young"), 30*time.Minute),
	}, nil)
	pressure := "resource pressure: not detected (disk 60% free, limit 15% / 20 GiB; swap 30% used, limit 80%)\n"
	t.Run("default --older-than", func(t *testing.T) {
		code, out, errOut := o.run(t, "gc")
		want := pressure + "unregistered orphan processes in this project:\n" +
			"would stop 4000001  node  3h  " + o.copy + "  (copy)\n" +
			"would stop 4000002  go  3h  " + o.state + "  (state)\n" +
			"run 'soho gc --yes --include-unregistered-procs' to stop them\n"
		if code != 0 || errOut != "" || out != want {
			t.Fatalf("gc: code=%d err=%q\nout=%q\nwant=%q", code, errOut, out, want)
		}
	})
	t.Run("--older-than 0", func(t *testing.T) {
		code, out, errOut := o.run(t, "gc", "--older-than", "0")
		if code != 0 || errOut != "" || !strings.Contains(out, "would stop 4000008  tsc  30m  "+filepath.Join(o.copy, "young")+"  (copy)\n") || strings.Contains(out, "listed only") {
			t.Fatalf("gc --older-than 0: code=%d err=%q out=%q; want the young copy and no listed-only lines", code, errOut, out)
		}
	})
	for _, tc := range []struct {
		name string
		list []platform.OrphanProc
	}{
		{"none", nil},
		{"only non-stoppable", []platform.OrphanProc{fakeOrphan(4000003, "vite", o.scratch, 3*time.Hour), fakeOrphan(4000004, "zsh", o.worktree, 3*time.Hour), fakeOrphan(4000005, "nvim", o.root, 3*time.Hour)}},
		{"only young stoppable", []platform.OrphanProc{fakeOrphan(4000008, "tsc", o.copy, 30*time.Minute), fakeOrphan(4000010, "go", o.state, 30*time.Minute)}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			stubOrphans(t, tc.list, nil)
			for _, argv := range [][]string{{"gc"}, {"gc", "--yes", "--include-unregistered-procs"}} {
				code, out, errOut := o.run(t, argv...)
				want := pressure + "nothing to remove\n"
				if code != 0 || errOut != "" || out != want {
					t.Fatalf("%v: code=%d err=%q\nout=%q\nwant=%q", argv, code, errOut, out, want)
				}
			}
		})
	}
}

// TestGcStopsOrphansOnlyWithTheFlag runs real processes: --yes alone and
// the flag alone stop nothing; --include-unregistered-procs --yes stops
// the copy and state orphans past --older-than, and never the scratch,
// root or worktree ones nor a young one.
func TestGcStopsOrphansOnlyWithTheFlag(t *testing.T) {
	o := newOrphanScopeFixture(t)
	inCopy := o.realOrphan(t, o.copy, 3*time.Hour)
	inState := o.realOrphan(t, o.state, 3*time.Hour)
	inScratch := o.realOrphan(t, filepath.Join(o.scratch, "x"), 3*time.Hour)
	young := o.realOrphan(t, o.copy, 10*time.Minute)
	inRoot := o.realOrphan(t, o.root, 3*time.Hour)
	inTree := o.realOrphan(t, o.worktree, 3*time.Hour)
	stubOrphans(t, []platform.OrphanProc{inCopy, inState, inScratch, young, inRoot, inTree}, nil)
	all := []platform.OrphanProc{inCopy, inState, inScratch, young, inRoot, inTree}
	allAlive := func(t *testing.T, when string) {
		t.Helper()
		for _, proc := range all {
			if !procAlive(t, o.env, proc.Pid) {
				t.Fatalf("%s stopped process %d (%s)", when, proc.Pid, proc.Cwd)
			}
		}
	}
	for _, argv := range [][]string{{"gc", "--yes"}, {"gc", "--include-unregistered-procs"}} {
		code, out, errOut := o.run(t, argv...)
		if code != 0 || errOut != "" || !strings.Contains(out, "would stop "+strconv.Itoa(inCopy.Pid)+"  ") || strings.Contains(out, "stopped process") {
			t.Fatalf("%v: code=%d err=%q out=%q; want the block listed and nothing stopped", argv, code, errOut, out)
		}
		allAlive(t, strings.Join(argv, " "))
	}
	code, out, errOut := o.run(t, "gc", "--yes", "--include-unregistered-procs")
	if code != 0 || errOut != "" {
		t.Fatalf("gc --yes --include-unregistered-procs: code=%d err=%q out=%q", code, errOut, out)
	}
	for _, proc := range []platform.OrphanProc{inCopy, inState} {
		if !strings.Contains(out, "stopped process "+strconv.Itoa(proc.Pid)+" ("+proc.Name+")\n") {
			t.Fatalf("output = %q; want process %d stopped", out, proc.Pid)
		}
		if procAlive(t, o.env, proc.Pid) {
			t.Fatalf("process %d (%s) survived", proc.Pid, proc.Cwd)
		}
	}
	for _, proc := range []platform.OrphanProc{inScratch, young, inRoot, inTree} {
		if !procAlive(t, o.env, proc.Pid) {
			t.Fatalf("process %d (%s) was stopped; a young orphan, the scratch, the root and a worktree are never stopped", proc.Pid, proc.Cwd)
		}
	}
	// A PID is matched as a whole number: 728 must not match inside 8728.
	for _, proc := range []platform.OrphanProc{inScratch, inRoot, inTree} {
		if printsPid(out, proc.Pid) {
			t.Fatalf("output = %q; non-stoppable process %d must not be printed", out, proc.Pid)
		}
	}
	if strings.Contains(out, "listed only") || strings.Contains(out, "nothing to remove") || printsPid(out, young.Pid) {
		t.Fatalf("output = %q; the young orphan is not listed and the stops are not nothing", out)
	}
}

// TestGcOrphanRecheckKeepsAChangedProcess: right before the signal, a
// start identity or a cwd that no longer matches the listing keeps the
// process, with no signal.
func TestGcOrphanRecheckKeepsAChangedProcess(t *testing.T) {
	o := newOrphanScopeFixture(t)
	t.Run("identity changed", func(t *testing.T) {
		proc := o.realOrphan(t, o.copy, 3*time.Hour)
		proc.Identity = "another start"
		stubOrphans(t, []platform.OrphanProc{proc}, nil)
		code, out, errOut := o.run(t, "gc", "--yes", "--include-unregistered-procs")
		if code != 0 || errOut != "" || !strings.Contains(out, "kept process "+strconv.Itoa(proc.Pid)+" (it changed since the listing)\n") {
			t.Fatalf("gc: code=%d err=%q out=%q; want the kept line", code, errOut, out)
		}
		if !procAlive(t, o.env, proc.Pid) {
			t.Fatalf("process %d was stopped although its identity changed", proc.Pid)
		}
	})
	t.Run("cwd changed", func(t *testing.T) {
		proc := o.realOrphan(t, o.copy, 3*time.Hour)
		stubOrphans(t, []platform.OrphanProc{proc}, map[int]string{proc.Pid: o.outside})
		code, out, errOut := o.run(t, "gc", "--yes", "--include-unregistered-procs")
		if code != 0 || errOut != "" || !strings.Contains(out, "kept process "+strconv.Itoa(proc.Pid)+" (it changed since the listing)\n") {
			t.Fatalf("gc: code=%d err=%q out=%q; want the kept line", code, errOut, out)
		}
		if !procAlive(t, o.env, proc.Pid) {
			t.Fatalf("process %d was stopped although its cwd changed", proc.Pid)
		}
	})
}

// TestOrphanWithinComparesByComponent pins the prefix rule on its own: a
// sibling whose name extends the directory's is outside it.
func TestOrphanWithinComparesByComponent(t *testing.T) {
	dir := filepath.Join(string(filepath.Separator)+"a", "copy")
	cases := map[string]bool{
		dir:                                true,
		filepath.Join(dir, "x", "y"):       true,
		dir + "-2":                         false,
		filepath.Join(dir+"-2", "x"):       false,
		filepath.Dir(dir):                  false,
		filepath.Join(dir, "..", "copy-3"): false,
	}
	for path, want := range cases {
		if got := orphanWithin(path, dir); got != want {
			t.Fatalf("orphanWithin(%q, %q) = %v; want %v", path, dir, got, want)
		}
	}
}

// TestOrphanCopyLinesMustPassTheCopyCheck: a copies.tsv line becomes a
// copy prefix only when its path passes the copy removal check and is not
// the root, the state dir, a worktree or above one of them. A copy
// replaced by a symlink to an outside directory, "/", HOME, the root and
// an ancestor of it, a worktree and an ancestor of the state dir make no
// copy prefix: an orphan there is listed by the root or worktree prefix
// that holds it, or not at all; the valid copy stays a stoppable copy.
func TestOrphanCopyLinesMustPassTheCopyCheck(t *testing.T) {
	o := newOrphanScopeFixture(t)
	// The copy check reads the home from USERPROFILE on Windows
	// (mutationCopyHome): point it at the fixture's HOME there too.
	o.env["USERPROFILE"] = o.env.Get("HOME")
	// A valid copy, registered, then replaced by a symlink to an outside
	// directory: the line stays in copies.tsv.
	link := orphanResolvedDir(t, filepath.Join(filepath.Dir(o.copy), "copy-link"))
	if refusal := copyRefusal(link, o.env, o.cwd); refusal != "" {
		t.Fatalf("the copy before the swap is refused (%s)", refusal)
	}
	if err := os.Remove(link); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(o.outside, link); err != nil {
		t.Fatal(err)
	}
	home := orphanResolvedDir(t, o.env.Get("HOME"))
	stateParent := filepath.Dir(o.state)
	now := core.FrictionISO(platform.Now())
	rows := []core.CopyRow{}
	for _, path := range []string{o.copy, link, string(filepath.Separator), home, o.root, filepath.Dir(o.root), o.worktree, stateParent} {
		rows = append(rows, core.CopyRow{Path: path, Owner: "worker", Pane: "p-worker", Created: now, Source: "-", Origin: "add"})
	}
	if err := core.WriteCopies(o.state, rows); err != nil {
		t.Fatal(err)
	}
	stubOrphans(t, []platform.OrphanProc{
		fakeOrphan(4000001, "node", filepath.Join(o.copy, "x"), 3*time.Hour),
		fakeOrphan(4000002, "editor", o.outside, 3*time.Hour),
		fakeOrphan(4000003, "fish", filepath.Join(home, "x"), 3*time.Hour),
		fakeOrphan(4000004, "nvim", filepath.Join(o.root, "src"), 3*time.Hour),
		fakeOrphan(4000005, "top", filepath.Join(filepath.Dir(o.root), "other"), 3*time.Hour),
		fakeOrphan(4000006, "zsh", filepath.Join(o.worktree, "a"), 3*time.Hour),
		fakeOrphan(4000007, "make", filepath.Join(stateParent, "other"), 3*time.Hour),
	}, nil)
	code, out, errOut := o.run(t, "procs")
	want := "no registered processes\n" +
		"unregistered orphan processes in this project:\n" +
		"4000001  node  3h  " + filepath.Join(o.copy, "x") + "  (copy)\n" +
		"processes started from this project that soho did not register (daemons, editors, shells; never stopped):\n" +
		"4000004  nvim  3h  " + filepath.Join(o.root, "src") + "  (root)\n" +
		"4000006  zsh  3h  " + filepath.Join(o.worktree, "a") + "  (worktree)\n"
	if code != 0 || errOut != "" || out != want {
		t.Fatalf("procs: code=%d err=%q\nout=%q\nwant=%q", code, errOut, out, want)
	}
	code, out, errOut = o.run(t, "gc")
	if code != 0 || errOut != "" || !strings.Contains(out, "would stop 4000001  ") || strings.Count(out, "would stop ") != 1 ||
		strings.Contains(out, "4000004") || strings.Contains(out, "4000006") || strings.Contains(out, "listed only") {
		t.Fatalf("gc: code=%d err=%q out=%q; only the valid copy's orphan is a would stop", code, errOut, out)
	}
}

// dashRowPaneRules installs the fixture's herdr base rules plus one rule
// for the machine-wide `pane list` read (the pane check of a "-" process
// row) into a fresh directory at the front of PATH: a fake already
// installed in the fixture's directory cannot be reinstalled.
func dashRowPaneRules(t *testing.T, f *procsFixture, paneRule fakecli.Rule) {
	t.Helper()
	dir := t.TempDir()
	base := []fakecli.Rule{
		{Argv: []string{"agent", "get", "worker"}, Stdout: `{"result":{"agent":{"name":"worker","agent_status":"idle"}}}`},
		{Argv: []string{"agent", "get", "other"}, Stdout: `{"result":{"agent":{"name":"other","agent_status":"idle"}}}`},
		{Argv: []string{"pane", "report-metadata", "p-worker", "--source", "soho", "--clear-title"}},
		{Argv: []string{"pane", "report-metadata", "p-other", "--source", "soho", "--clear-title"}},
		{Argv: []string{"pane", "list", "--workspace", "ws"}, Stdout: `{"result":{"panes":[]}}`},
		{Argv: []string{"tab", "get", "t1"}, Stdout: `{"result":{"tab":{"label":"old"}}}`},
		{Argv: []string{"tab", "rename", "t1", "herd"}},
		paneRule,
	}
	if _, err := fakecli.Install(t, dir, "herdr", base); err != nil {
		t.Fatal(err)
	}
	f.env["PATH"] = dir + string(os.PathListSeparator) + f.env.Get("PATH")
	f.env["SOHO_FAKECLI_CONFIG"] = filepath.Join(dir, "herdr.json")
}

// DJA-697 scenarios 7 and 8: a running "-" row is not a gc orphan while its
// registered pane is confirmed alive by the machine-wide pane list; a pane
// that left the list keeps the orphan behavior, and a pane the transport
// cannot confirm (a failed read) is unverified and kept, as on hc (SOH-556).
// The same rule governs the dry run and --yes (one classification function).
func TestGcDashRowOrphanByPane(t *testing.T) {
	for _, mode := range []string{"pane-alive", "pane-gone", "pane-unverifiable"} {
		t.Run(mode, func(t *testing.T) {
			f := newProcsFixture(t)
			paneRule := fakecli.Rule{Argv: []string{"pane", "list"}}
			switch mode {
			case "pane-alive":
				paneRule.Stdout = `{"result":{"panes":[{"pane_id":"p-orch"}]}}`
			case "pane-gone":
				paneRule.Stdout = `{"result":{"panes":[{"pane_id":"p-someone-else"}]}}`
			case "pane-unverifiable":
				paneRule.Code = 9 // the read fails; the pane cannot be confirmed
			}
			dashRowPaneRules(t, f, paneRule)
			row := procsStopRow(t, f, f.sleeper(t), "-")
			row.Pane = "p-orch"
			f.writeProcs(t, row)
			pressure := "resource pressure: not detected (disk 60% free, limit 15% / 20 GiB; swap 30% used, limit 80%)\n"
			alive := mode == "pane-alive"
			unverifiable := mode == "pane-unverifiable"
			code, out, errOut := f.run(t, "gc")
			if code != 0 || errOut != "" {
				t.Fatalf("gc: code=%d err=%q out=%q", code, errOut, out)
			}
			if alive {
				if out != pressure+"nothing to remove\n" {
					t.Fatalf("gc dry run = %q; the pane-alive dash row is not an orphan", out)
				}
			} else if unverifiable {
				if !strings.Contains(out, gcUnverifiedHeader) || !printsPid(out, row.Pid) || strings.Contains(out, "orphan processes:") {
					t.Fatalf("gc dry run = %q; the unverifiable dash row is unverified, not an orphan", out)
				}
			} else if !strings.Contains(out, fmt.Sprintf("orphan processes:\n%d  %s  -  ", row.Pid, row.Name)) ||
				!strings.Contains(out, "run 'soho gc --yes' to stop them\n") {
				t.Fatalf("gc dry run = %q; the dash row keeps today's orphan behavior", out)
			}
			assertProcsStopAlive(t, f, row)
			code, out, errOut = f.run(t, "gc", "--yes")
			if code != 0 || errOut != "" {
				t.Fatalf("gc --yes: code=%d err=%q out=%q", code, errOut, out)
			}
			if unverifiable {
				if strings.Contains(out, "stopped process") || !procAlive(t, f.env, row.Pid) {
					t.Fatalf("gc --yes = %q; the unverifiable dash row is kept, nothing signalled", out)
				}
				if rows := f.procsRows(t); len(rows) != 1 || rows[0] != row {
					t.Fatalf("rows changed: %+v", rows)
				}
			} else if alive {
				if out != pressure+"nothing to remove\n" || !procAlive(t, f.env, row.Pid) {
					t.Fatalf("gc --yes = %q; the pane-alive dash row is kept, nothing signalled", out)
				}
				if rows := f.procsRows(t); len(rows) != 1 || rows[0] != row {
					t.Fatalf("rows changed: %+v", rows)
				}
			} else {
				if !strings.Contains(out, fmt.Sprintf("stopped process %d (%s)\n", row.Pid, row.Name)) || !strings.Contains(out, "process lines handled: 1\n") || procAlive(t, f.env, row.Pid) {
					t.Fatalf("gc --yes = %q; the orphan dash row is stopped", out)
				}
				if rows := f.procsRows(t); len(rows) != 0 {
					t.Fatalf("rows remain: %+v", rows)
				}
			}
		})
	}
}

// printsPid reports whether out names pid as a whole number, not as part of
// a longer one.
func printsPid(out string, pid int) bool {
	return regexp.MustCompile(`(^|[^0-9])` + strconv.Itoa(pid) + `([^0-9]|$)`).MatchString(out)
}

// TestPrintsPidWholeNumber pins the Windows CI flake of 17/11: PID 728 was
// "found" inside "stopped process 8728".
func TestPrintsPidWholeNumber(t *testing.T) {
	for _, c := range []struct {
		out  string
		pid  int
		want bool
	}{
		{"stopped process 8728 (sleep.exe)\n", 728, false},
		{"stopped process 7280 (sleep.exe)\n", 728, false},
		{"stopped process 728 (sleep.exe)\n", 728, true},
		{"728", 728, true},
	} {
		if got := printsPid(c.out, c.pid); got != c.want {
			t.Fatalf("printsPid(%q, %d) = %v, want %v", c.out, c.pid, got, c.want)
		}
	}
}
