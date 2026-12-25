package cli

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/djalmajr/soho/internal/core"
	"github.com/djalmajr/soho/internal/platform"
	"github.com/djalmajr/soho/internal/testutil/fakecli"
)

// SOH-921: copies add refuses what a removal left behind.
func TestCopiesAddRefusesADiscard(t *testing.T) {
	sep := string(filepath.Separator)
	cases := []struct {
		name, dir, suffix string
		refused           bool
	}{
		{"mutation copy", "soho-mutation-x.soho-gc-12-1", "", true},
		{"hand-made copy", "copy.soho-gc-12-1", "", true},
		{"discarded twice", "soho-mutation-x.soho-gc-12-1.soho-gc-13-2", "", true},
		{"trailing separator", "copy.soho-gc-12-1", sep, true},
		{"trailing dot", "copy.soho-gc-12-1", sep + ".", true},
		{"other case", "copy.SOHO-GC-12-1", "", true},
		{"suffix without numbers", "copy.soho-gc-notes", "", false},
		{"suffix in the middle", "copy.soho-gc-12-1.bak", "", false},
		{"a folder inside a discard", "copy.soho-gc-12-1" + sep + "inner", "", false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			f := newCopiesFixture(t, nil)
			f.writeRoster(t, copiesRosterRow("worker", "p-worker"))
			dir := filepath.Join(f.tmp, tc.dir)
			if err := os.MkdirAll(dir, 0o700); err != nil {
				t.Fatal(err)
			}
			code, out, errOut := f.run(t, f.env, "copies", "add", dir+tc.suffix)
			rows := f.copiesRows(t)
			if !tc.refused {
				if code != 0 || len(rows) != 1 {
					t.Fatalf("code=%d out=%q err=%q rows=%v; want it registered", code, out, errOut, rows)
				}
				return
			}
			if code != 2 || out != "" || len(rows) != 0 || !strings.Contains(errOut, "nothing else to do now") || !strings.Contains(errOut, "orchestrator") {
				t.Fatalf("code=%d out=%q err=%q rows=%v; want exit 2, the explanation and no line", code, out, errOut, rows)
			}
		})
	}
	t.Run("a registered discard is still released", func(t *testing.T) {
		f := newCopiesFixture(t, nil)
		f.env["SOHO_AGENT"] = "worker"
		dir := filepath.Join(f.tmp, "copy.soho-gc-12-1")
		if err := os.MkdirAll(dir, 0o700); err != nil {
			t.Fatal(err)
		}
		f.writeCopies(t, []core.CopyRow{{Path: dir, Owner: "worker", Pane: "p-worker", Created: "2020-01-01T00:00:00Z", Source: "-", Origin: "add"}})
		code, out, errOut := f.run(t, f.env, "copies", "release", dir)
		if _, err := os.Lstat(dir); code != 0 || !os.IsNotExist(err) || len(f.copiesRows(t)) != 0 {
			t.Fatalf("code=%d out=%q err=%q lstat=%v", code, out, errOut, err)
		}
	})
}

// SOH-921: two sessions of one project share the project= of the marker and
// not the registry; gc keeps the copy whose marker names a live terminal.
func TestGcUnregisteredKeepsTheCopyOfALiveTerminal(t *testing.T) {
	listing := fakecli.Rule{Argv: []string{"ls", "--json"}, Stdout: `{"terminals":[{"address":"t1"},{"address":"t9"}]}`}
	broken := fakecli.Rule{Argv: []string{"ls", "--json"}, Code: 1, Stderr: "no answer"}
	cases := []struct {
		name, terminal string
		ls             fakecli.Rule
		legacy         bool
		kept           string
	}{
		{name: "live", terminal: "t9", ls: listing, kept: "its terminal t9 is live"},
		{name: "unreadable", terminal: "t9", ls: broken, kept: "its terminal t9 could not be checked"},
		{name: "gone", terminal: "t8", ls: listing},
		{name: "no terminal line", ls: listing},
		{name: "no terminal", terminal: "-", ls: listing},
		{name: "unidentified terminal", terminal: "unverified", ls: listing},
		{name: "no terminal line, unreadable", ls: broken},
		{name: "live on the legacy transport", terminal: "p-live", ls: listing, legacy: true},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			f := newCopiesFixture(t, []fakecli.Rule{{Argv: []string{"pane", "list"}, Stdout: `{"result":{"panes":[{"pane_id":"p-live"}]}}`}})
			f.stateDir(t)
			dir := mkOldUnregCopy(t, f.tmp, "soho-mutation-other", 10)
			body := fmt.Sprintf("project=%s\nsource=%s\ncreated=2026-01-01T00:00:00Z\n", gitCommonDirOf(t, f.repo, f.env), f.repo)
			if tc.terminal != "" {
				body += "worker=other\nterminal=" + tc.terminal + "\nworkspace=another-session\n"
			}
			if err := os.WriteFile(dir+".soho-origin", []byte(body), 0o600); err != nil {
				t.Fatal(err)
			}
			if !tc.legacy {
				if _, err := fakecli.Install(t, f.env["SOHO_FAKECLI_CONFIG"], "hc", []fakecli.Rule{
					{Argv: []string{"get", "t1", "--json"}, ArgvPrefix: true, Stdout: `{"address":"t1","labels":{"soho.session":"ws"}}`}, tc.ls,
				}); err != nil {
					t.Fatal(err)
				}
				for _, key := range []string{"HERDR_ENV", "HERDR_WORKSPACE_ID", "HERDR_PANE_ID"} {
					delete(f.env, key)
				}
				f.env["SOHO_TRANSPORT"], f.env["HC_TERMINAL_ID"] = "hc", "t1"
			}
			code, out, errOut := f.run(t, f.env, "gc")
			offered := strings.Contains(out, "run 'soho gc --yes --include-unregistered' to remove the unregistered ones")
			if code != 0 || offered != (tc.kept == "") || !strings.Contains(out, dir) || !strings.Contains(out, tc.kept) || strings.Contains(out, "belong to another project") {
				t.Fatalf("list: code=%d out=%q err=%q; want offered=%v and %q", code, out, errOut, tc.kept == "", tc.kept)
			}
			code, out, errOut = f.run(t, f.env, "gc", "--yes", "--include-unregistered")
			_, err := os.Lstat(dir)
			if tc.kept == "" {
				if code != 0 || !os.IsNotExist(err) || !strings.Contains(out, "removed "+dir) {
					t.Fatalf("code=%d out=%q err=%q lstat=%v; want the copy removed", code, out, errOut, err)
				}
				return
			}
			if code != 0 || err != nil || !strings.Contains(out, "kept "+dir+" (this project; "+tc.kept+")") {
				t.Fatalf("code=%d out=%q err=%q lstat=%v; want the copy kept with %q", code, out, errOut, err, tc.kept)
			}
		})
	}
}

// The text for a discard does not depend on how the path was typed.
func TestCopiesAddDiscardTextIgnoresTheSpelling(t *testing.T) {
	f := newCopiesFixture(t, nil)
	f.writeRoster(t, copiesRosterRow("worker", "p-worker"))
	dir := filepath.Join(f.tmp, "soho-mutation-x.soho-gc-12-1")
	if err := os.Mkdir(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	writeTestOriginMarker(t, dir, gitCommonDirOf(t, f.repo, f.env), f.repo)
	for _, suffix := range []string{"", "/", "/."} {
		code, out, errOut := f.run(t, f.env, "copies", "add", dir+filepath.FromSlash(suffix))
		if code != 2 || !strings.Contains(errOut, "'soho gc --yes --include-unregistered' removes it") {
			t.Errorf("suffix %q: code=%d out=%q err=%q; want the text of a discard gc lists", suffix, code, out, errOut)
		}
	}
}

// gc asks for the terminals once, however many copies need them.
func TestGcUnregisteredListsTheTerminalsOnce(t *testing.T) {
	listings := func(t *testing.T, copies int, argv ...string) int {
		f := newCopiesFixture(t, nil)
		f.stateDir(t)
		rows := []core.CopyRow{}
		for i := 0; i < copies; i++ {
			dir := mkOldUnregCopy(t, f.tmp, fmt.Sprintf("soho-mutation-%d", i), 10)
			body := attributionWorkspaceMarker(gitCommonDirOf(t, f.repo, f.env), f.repo, "other", "t9", "another-session")
			if err := os.WriteFile(dir+".soho-origin", []byte(body), 0o600); err != nil {
				t.Fatal(err)
			}
			registered := filepath.Join(f.tmp, fmt.Sprintf("registered-%d", i))
			if err := os.Mkdir(registered, 0o700); err != nil {
				t.Fatal(err)
			}
			rows = append(rows, core.CopyRow{Path: registered, Owner: "-", Pane: "t9", Created: "2020-01-01T00:00:00Z", Source: "-", Origin: "add"})
		}
		f.writeCopies(t, rows)
		hcHkInstall(t, f.env, f.env["SOHO_FAKECLI_CONFIG"], []fakecli.Rule{{Argv: []string{"ls"}, ArgvPrefix: true, Stdout: `{"terminals":[{"address":"p-worker"},{"address":"t9"}]}`}})
		code, out, errOut := f.run(t, f.env, argv...)
		if code != 0 || strings.Count(out, "its terminal t9 is live") != 2*copies || len(f.copiesRows(t)) != copies {
			t.Fatalf("code=%d out=%q err=%q; want every copy kept", code, out, errOut)
		}
		n := 0
		for _, call := range hcHkCalls(t, f.env["SOHO_FAKECLI_CONFIG"]) {
			if len(call.Argv) > 0 && call.Argv[0] == "ls" {
				n++
			}
		}
		return n
	}
	for _, argv := range [][]string{{"gc"}, {"gc", "--yes", "--include-unregistered"}} {
		t.Run(strings.Join(argv, " "), func(t *testing.T) {
			none, one, four := listings(t, 0, argv...), listings(t, 1, argv...), listings(t, 4, argv...)
			if one != none+1 || four != one {
				t.Fatalf("listings: none=%d one=%d four=%d; want one more for any number of copies", none, one, four)
			}
		})
	}
}

// A process registered while gc runs, from a terminal that opened after gc
// listed the terminals for the copies, belongs to a live terminal: gc lists
// again before it stops processes. One whose terminal is gone is stopped.
func TestGcUnregisteredListingIsNotReusedForProcesses(t *testing.T) {
	f := newProcsFixture(t)
	hcHkInstall(t, f.env, f.fakeDir, nil)
	rules := func(terminals string) []fakecli.Rule {
		return []fakecli.Rule{
			{Argv: []string{"get", "p-worker", "--json"}, ArgvPrefix: true, Stdout: hcHkCaller},
			{Argv: []string{"ls"}, ArgvPrefix: true, Stdout: `{"terminals":[` + terminals + `]}`},
		}
	}
	setHcRules(t, f.fakeDir, rules(`{"address":"p-worker"}`))
	copy := filepath.Join(f.env["TMPDIR"], "orphan")
	if err := os.Mkdir(copy, 0o700); err != nil {
		t.Fatal(err)
	}
	// Owner "-" makes gc look its terminal up: the first listing runs here.
	if err := core.WriteCopies(f.state, []core.CopyRow{{Path: copy, Owner: "-", Pane: "t8", Created: "2020-01-01T00:00:00Z", Source: "-", Origin: "add"}}); err != nil {
		t.Fatal(err)
	}
	fresh, orphan := f.sleeper(t), f.sleeper(t)
	row := func(pid int, terminal string) core.ProcRow {
		started, name, running := platform.ProcInfo(pid, f.env)
		if !running {
			t.Fatalf("process %d is not running", pid)
		}
		return core.ProcRow{Pid: pid, Started: started, Name: name, Owner: "-", Pane: terminal, Created: core.FrictionISO(platform.Now())}
	}
	f.writeProcs(t, row(orphan, "t8"))
	old := removeCopyHook
	t.Cleanup(func() { removeCopyHook = old })
	removeCopyHook = func(string) {
		f.writeProcs(t, row(orphan, "t8"), row(fresh, "t9"))
		setHcRules(t, f.fakeDir, rules(`{"address":"p-worker"},{"address":"t9"}`))
	}
	code, out, errOut := f.run(t, "gc", "--yes")
	if _, err := os.Lstat(copy); code != 0 || !os.IsNotExist(err) {
		t.Fatalf("code=%d out=%q err=%q lstat=%v; want the orphan copy removed", code, out, errOut, err)
	}
	if _, _, live := platform.ProcStartIdentity(fresh, f.env); live != platform.ProcRunning {
		t.Fatalf("out=%q err=%q; gc stopped the process of a live terminal", out, errOut)
	}
	if rows := f.procsRows(t); len(rows) != 1 || rows[0].Pid != fresh || !strings.Contains(out, fmt.Sprintf("stopped process %d ", orphan)) {
		t.Fatalf("rows=%v out=%q err=%q; want only the orphan stopped", rows, out, errOut)
	}
}
