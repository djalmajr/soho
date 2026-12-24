package cli

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/djalmajr/soho/internal/core"
	"github.com/djalmajr/soho/internal/platform"
	"github.com/djalmajr/soho/internal/testutil/fakecli"
)

const soh994ListHeader = "largest mutation copies on the low disk (all projects):\n"

// soh994LowDisk leaves 1% free on the disk of the fixture.
func soh994LowDisk(t *testing.T, f *copiesFixture) {
	t.Helper()
	old := platform.DiskFree
	platform.DiskFree = func(string) (int64, int64, bool) { return 1 << 30, 100 << 30, true }
	t.Cleanup(func() { platform.DiskFree = old })
	f.env["GOCACHE"] = "off"
}

func soh994Marker(t *testing.T, copyPath, project, source, worker, terminal string) {
	t.Helper()
	body := fmt.Sprintf("project=%s\nsource=%s\ncreated=2026-01-01T00:00:00Z\nworker=%s\nterminal=%s\n", project, source, worker, terminal)
	if err := os.WriteFile(copyPath+".soho-origin", []byte(body), 0o600); err != nil {
		t.Fatal(err)
	}
}

func TestSoh994GcLowDiskListsLargestCopiesWithOwners(t *testing.T) {
	for _, argv := range [][]string{{"gc"}, {"gc", "--yes"}} {
		t.Run(strings.Join(argv, " "), func(t *testing.T) {
			f := gcEmptyFixture(t)
			soh994LowDisk(t, f)
			other := mkOldUnregCopy(t, f.tmp, "soho-mutation-other", 60)
			soh994Marker(t, other, "/other/.git", "/other/wt", "bob", "t7")
			registered := filepath.Join(f.tmp, "registered")
			writeFileAt(t, filepath.Join(registered, "data"), strings.Repeat("x", 90), platform.Now())
			f.writeCopies(t, []core.CopyRow{{Path: registered, Owner: "-", Pane: "t9", Created: core.FrictionISO(platform.Now().Add(-5 * time.Hour)), Source: "/mine", Origin: "add"}})
			hcHkInstall(t, f.env, f.env["SOHO_FAKECLI_CONFIG"], []fakecli.Rule{{Argv: []string{"ls"}, ArgvPrefix: true, Stdout: `{"terminals":[{"address":"p-worker"},{"address":"t9","parent":"t2"},{"address":"t7","parent":"t3"}]}`}})
			code, out, errOut := f.run(t, f.env, argv...)
			want := soh994ListHeader +
				"  90 B  " + registered + "  this project  age=5h  source=/mine  worker=unknown  terminal=t9  parent=t2\n" +
				"  60 B  " + other + "  other project  age=3h  source=/other/wt  worker=bob  terminal=t7  parent=t3  project=/other/.git\n" +
				"soho does not remove a copy of another project: ask its owner, or check it and remove it by hand\n"
			if code != 0 || errOut != "" || !strings.Contains(out, want) || strings.Contains(out, "Go build cache") {
				t.Fatalf("code=%d stderr=%q\nstdout:\n%s\nwant:\n%s", code, errOut, out, want)
			}
			for _, path := range []string{registered, other} {
				if _, err := os.Stat(path); err != nil {
					t.Fatalf("gc changed %s: %v", path, err)
				}
			}
			listings := 0
			for _, call := range hcHkCalls(t, f.env["SOHO_FAKECLI_CONFIG"]) {
				if len(call.Argv) > 1 && call.Argv[0] == "ls" && call.Argv[1] == "--json" {
					listings++
				}
			}
			// One is the scan of orphan workers that gc always does; the other
			// answers the liveness of the terminals and their parents.
			if listings != 2 {
				t.Fatalf("gc listed the machine %d times; want 2", listings)
			}
		})
	}
}

// Without pressure nothing is added, even with a large Go cache.
func TestSoh994GcWithoutPressurePrintsNoListAndNoGoCache(t *testing.T) {
	f := gcEmptyFixture(t)
	other := mkOldUnregCopy(t, f.tmp, "soho-mutation-other", 40)
	soh994Marker(t, other, "/other/.git", "/other", "bob", "t7")
	f.env["GOCACHE"] = f.home
	gcSizeSeam(t, func(path string) int64 {
		if path == f.home {
			t.Error("the Go cache was measured without pressure")
		}
		return 40
	})
	code, out, errOut := f.run(t, f.env, "gc")
	want := "resource pressure: not detected (disk 60% free, limit 15% / 20 GiB; swap 30% used, limit 80%)\n" + gcUnregisteredHeader + "\n" +
		"1 unregistered copy of other projects (40 B) is not listed; 'soho gc --verbose' lists them\n" +
		"the unregistered copies belong to another project or have no origin marker; gc does not remove them (check each one and remove it by hand)\n"
	if code != 0 || errOut != "" || out != want {
		t.Fatalf("code=%d stderr=%q\nstdout=%q\nwant=%q", code, errOut, out, want)
	}
}

func TestSoh994GcLowDiskNamesTheGoCache(t *testing.T) {
	f := gcEmptyFixture(t)
	soh994LowDisk(t, f)
	f.env["GOCACHE"] = f.home
	gcSizeSeam(t, func(string) int64 { return 48 << 30 })
	code, out, _ := f.run(t, f.env, "gc")
	want := "Go build cache: 48.0 GB in " + f.home + "; 'go clean -cache' empties it for every project (soho never runs it)\n"
	if code != 0 || !strings.Contains(out, want) || strings.Contains(out, soh994ListHeader) {
		t.Fatalf("code=%d stdout=%q; want %q and no empty list", code, out, want)
	}
}

// All the walks of one gc share one deadline, and what they did not read is
// said to be partial everywhere: the list, the line and the total.
func TestSoh994GcOneDeadlineAndPartialSizes(t *testing.T) {
	f, paths := gcStreamFixture(t, 6, 0)
	soh994LowDisk(t, f)
	oldMeasure, oldTimeout := copyMeasure, copySizeTimeout
	copySizeTimeout = 100 * time.Millisecond
	deadlines := make(chan time.Time, 20)
	copyMeasure = func(ctx context.Context, path string) (int64, bool) {
		at, ok := ctx.Deadline()
		if !ok {
			t.Error("a walk of gc has no deadline")
			return 0, false
		}
		deadlines <- at
		if path == paths[0] {
			return 2048, true
		}
		<-ctx.Done()
		return 1024, false
	}
	t.Cleanup(func() { copyMeasure, copySizeTimeout = oldMeasure, oldTimeout })
	code, out, _ := f.run(t, f.env, "gc")
	for _, want := range []string{
		"  2.0 KB  " + paths[0] + "  this project",
		"  at least 1.0 KB  " + paths[5] + "  this project",
		"5 of 6 sizes are partial",
		"would remove " + paths[0] + "  2.0 KB  ghost  3h\n",
		"would remove " + paths[1] + "  at least 1.0 KB  ghost  3h\n",
		"total: at least 7.0 KB\n",
	} {
		if !strings.Contains(out, want) {
			t.Errorf("code=%d: %q is missing in:\n%s", code, want, out)
		}
	}
	if len(deadlines) != 6 {
		t.Fatalf("%d walks for 6 copies: a copy was measured twice", len(deadlines))
	}
	first := <-deadlines
	for range 5 {
		if at := <-deadlines; !at.Equal(first) {
			t.Fatalf("two deadlines in one gc: %s and %s", first, at)
		}
	}
}

func TestSoh994CopiesSizerTimeIsSharedByTheCommand(t *testing.T) {
	oldMeasure, oldTimeout := copyMeasure, copySizeTimeout
	copySizeTimeout = 50 * time.Millisecond
	copyMeasure = func(ctx context.Context, _ string) (int64, bool) {
		if ctx.Err() != nil {
			return 0, false
		}
		<-ctx.Done()
		return 7, false
	}
	t.Cleanup(func() { copyMeasure, copySizeTimeout = oldMeasure, oldTimeout })
	sizer := copySizer{}
	if first, second := sizer.size("a"), sizer.size("b"); first.String() != "at least 7 B" || second.String() != "size unknown" {
		t.Fatalf("first=%q second=%q; the second walk got time of its own", first, second)
	}
}

func TestSoh994GcVerboseEscapesMarkerText(t *testing.T) {
	f := gcEmptyFixture(t)
	other := mkOldUnregCopy(t, f.tmp, "soho-mutation-other", 40)
	soh994Marker(t, other, "/other/.git", "/o\x1b[2J", "b\rob", "t\a7")
	_, out, _ := f.run(t, f.env, "gc", "--verbose")
	if strings.ContainsAny(out, "\x1b\r\a") || !strings.Contains(out, `another project: /o\x1b[2J  source=/o\x1b[2J  worker=b\rob  terminal=t\a7`) {
		t.Fatalf("stdout=%q", out)
	}
}

// soh994Terminal is the caller terminal p-worker of the fake hc with this
// test process as its process, so that the real caller check decides.
func soh994Terminal(t *testing.T, f *copiesFixture, pid int, createdMS int64) {
	t.Helper()
	record := fmt.Sprintf(`{"address":"p-worker","state":"live","pid":%d,"created_ms":%d,"labels":{"soho.session":"ws"}}`, pid, createdMS)
	delete(f.env, "SOHO_AGENT")
	for _, key := range []string{"HERDR_ENV", "HERDR_WORKSPACE_ID", "HERDR_PANE_ID"} {
		delete(f.env, key)
	}
	f.env["SOHO_TRANSPORT"], f.env["HC_TERMINAL_ID"] = "hc", "p-worker"
	if _, err := fakecli.Install(t, f.env["SOHO_FAKECLI_CONFIG"], "hc", []fakecli.Rule{
		{Argv: []string{"get", "p-worker", "--json"}, ArgvPrefix: true, Stdout: record},
		{Argv: []string{"ls"}, ArgvPrefix: true, Stdout: `{"terminals":[` + record + `,{"address":"p-other","state":"live"}]}`},
	}); err != nil {
		t.Fatal(err)
	}
}

// soh994Boot is close to the start of this test process.
var soh994Boot = time.Now().UnixMilli()

func TestSoh994CopiesReleaseByTheTerminalOfTheOrchestrator(t *testing.T) {
	created := soh994Boot - 2000
	const today = "copies release: caller must be a copy owner; orchestrators use soho release <agent> or soho gc"
	for _, tc := range []struct {
		name   string
		row    core.CopyRow
		pid    int   // of the caller terminal; 0 is this process
		age    int64 // ms that the caller terminal is older than this process
		change func(t *testing.T, f *copiesFixture, copyPath string)
		want   string // "" is released
	}{
		{name: "own copy", row: core.CopyRow{Owner: "-", Pane: "p-worker"}},
		{name: "own copy in the second of the creation", row: core.CopyRow{Owner: "-", Pane: "p-worker", Created: core.FrictionISO(time.UnixMilli(created))}},
		{name: "copy of another terminal", row: core.CopyRow{Owner: "-", Pane: "p-other"}, want: today},
		{name: "copy without a terminal", row: core.CopyRow{Owner: "-", Pane: "-"}, want: today},
		{name: "copy of an unidentified terminal", row: core.CopyRow{Owner: "-", Pane: "unverified"}, want: today},
		{name: "copy of a worker", row: core.CopyRow{Owner: "worker", Pane: "p-worker"}, want: today},
		{name: "address reused by this terminal", row: core.CopyRow{Owner: "-", Pane: "p-worker", Created: core.FrictionISO(time.UnixMilli(created - 1000))}, want: today},
		{name: "row without a date", row: core.CopyRow{Owner: "-", Pane: "p-worker", Created: "-"}, want: today},
		{name: "holds a copy of another terminal", row: core.CopyRow{Owner: "-", Pane: "p-worker"}, want: "contains a copy of another owner", change: func(t *testing.T, f *copiesFixture, copyPath string) {
			nested := filepath.Join(copyPath, "nested")
			if err := os.Mkdir(nested, 0o700); err != nil {
				t.Fatal(err)
			}
			f.writeCopies(t, append(f.copiesRows(t), core.CopyRow{Path: nested, Owner: "-", Pane: "p-other", Created: core.FrictionISO(time.Now()), Source: "-", Origin: "add"}))
		}},
		{name: "caller in another process tree", row: core.CopyRow{Owner: "-", Pane: "p-worker"}, want: "not proved to run in the terminal", pid: 1 << 30},
		{name: "terminal of a reused pid", row: core.CopyRow{Owner: "-", Pane: "p-worker"}, want: "not proved to run in the terminal", age: 3_600_000},
		{name: "terminal that cannot be read", row: core.CopyRow{Owner: "-", Pane: "p-worker"}, want: "not proved to run in the terminal", change: func(t *testing.T, f *copiesFixture, _ string) {
			f.env["HC_TERMINAL_ID"] = "p-gone"
		}},
		{name: "caller without a terminal", row: core.CopyRow{Owner: "-", Pane: "p-worker"}, want: today, change: func(t *testing.T, f *copiesFixture, _ string) {
			delete(f.env, "HC_TERMINAL_ID")
		}},
		{name: "background job without a binding", row: core.CopyRow{Owner: "-", Pane: "p-worker"}, want: "not bound to a terminal", change: func(t *testing.T, f *copiesFixture, _ string) {
			f.env["CLAUDE_JOB_DIR"], f.env["SOHO_CALLER_CHECK"] = f.tmp, "off"
		}},
		{name: "caller is a worker", row: core.CopyRow{Owner: "-", Pane: "p-worker"}, want: "ownerless copy; use soho gc", change: func(t *testing.T, f *copiesFixture, _ string) {
			f.env["SOHO_AGENT"] = "worker"
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := newCopiesFixture(t, nil)
			pid := tc.pid
			if pid == 0 {
				pid = os.Getpid()
			}
			soh994Terminal(t, f, pid, created-tc.age)
			f.env["SOHO_REGISTRY_DIR"] = f.stateDir(t)
			copyPath := filepath.Join(f.tmp, "copy")
			writeFileAt(t, filepath.Join(copyPath, "data"), "payload", platform.Now())
			tc.row.Path, tc.row.Source, tc.row.Origin = copyPath, "-", "add"
			if tc.row.Created == "" {
				tc.row.Created = core.FrictionISO(time.Now())
			}
			f.writeCopies(t, []core.CopyRow{tc.row})
			if tc.change != nil {
				tc.change(t, f, copyPath)
			}
			before := len(f.copiesRows(t))
			code, out, errOut := f.run(t, f.env, "copies", "release", copyPath)
			_, err := os.Stat(filepath.Join(copyPath, "data"))
			if tc.want == "" {
				if code != 0 || errOut != "" || out != "removed "+copyPath+"  7 B\n" || !os.IsNotExist(err) || len(f.copiesRows(t)) != 0 {
					t.Fatalf("code=%d out=%q err=%q stat=%v rows=%v; want the copy released", code, out, errOut, err, f.copiesRows(t))
				}
				return
			}
			if code != 2 || out != "" || !strings.Contains(errOut, tc.want) || err != nil || len(f.copiesRows(t)) != before {
				t.Fatalf("code=%d out=%q err=%q stat=%v rows=%v; want a refusal with %q", code, out, errOut, err, f.copiesRows(t), tc.want)
			}
		})
	}
}

// gc gives the release command only when the live terminal can be the one
// that registered the copy, by the rule of the release itself.
func TestSoh994GcOwnedLineFollowsTheReleaseRule(t *testing.T) {
	created := soh994Boot - 2000
	const newer, undated, command = "now belongs to a newer terminal)", "has no valid date", "from that terminal: soho copies release "
	for _, tc := range []struct{ name, created, want string }{
		{"in the second of the creation", core.FrictionISO(time.UnixMilli(created)), command},
		{"one second older", core.FrictionISO(time.UnixMilli(created - 1000)), newer},
		{"without a date", "-", undated},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := gcEmptyFixture(t)
			soh994Terminal(t, f, os.Getpid(), created)
			f.env["SOHO_REGISTRY_DIR"] = f.stateDir(t)
			rows := []core.CopyRow{}
			for _, name := range []string{"one", "two"} {
				path := filepath.Join(f.tmp, name)
				writeFileAt(t, filepath.Join(path, "data"), "payload", platform.Now())
				rows = append(rows, core.CopyRow{Path: path, Owner: "-", Pane: "p-worker", Created: tc.created, Source: "-", Origin: "add"})
			}
			f.writeCopies(t, rows)
			code, out, errOut := f.run(t, f.env, "gc")
			if code != 0 || errOut != "" || strings.Count(out, tc.want) != 2 || strings.Contains(out, command) != (tc.want == command) {
				t.Fatalf("code=%d err=%q out=%q; want %q for both copies", code, errOut, out, tc.want)
			}
			// The release agrees with the line.
			wantCode := 2
			if tc.want == command {
				wantCode = 0
			}
			if code, _, errOut := f.run(t, f.env, "copies", "release", rows[0].Path); code != wantCode {
				t.Fatalf("release: code=%d err=%q; want %d", code, errOut, wantCode)
			}
		})
	}
}
