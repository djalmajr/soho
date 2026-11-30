package cli

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/djalmajr/soho/internal/core"
	"github.com/djalmajr/soho/internal/platform"
	"github.com/djalmajr/soho/internal/testutil/fakecli"
)

// mkMarkedCopy creates a soho-mutation-* copy under dir holding one file and
// writes the given origin-marker content beside it. marker may be empty for
// a copy without a marker at all.
func mkMarkedCopy(t *testing.T, dir, name, marker string) string {
	t.Helper()
	path := filepath.Join(dir, name)
	if err := os.Mkdir(path, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(path, "f.txt"), []byte("payload\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if marker != "" {
		if err := os.WriteFile(path+".soho-origin", []byte(marker), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	return path
}

func attributionMarker(project, source, worker, terminal string) string {
	return "project=" + project + "\nsource=" + source + "\ncreated=" + core.FrictionISO(platform.Now()) + "\nworker=" + worker + "\nterminal=" + terminal + "\n"
}

func legacyMarker(project, source string) string {
	return "project=" + project + "\nsource=" + source + "\ncreated=" + core.FrictionISO(platform.Now()) + "\n"
}

// releaseCopiesSweepFixture is a release run over the copies fixture: one
// roster worker 'worker' (pane p-worker) plus one live 'other' (pane
// p-other) when withOther is set.
func releaseCopiesSweepFixture(t *testing.T, withOther bool) (*copiesFixture, string) {
	t.Helper()
	f := newCopiesFixture(t, []fakecli.Rule{{Argv: []string{"pane", "list", "--workspace", "ws"}, Stdout: `{"result":{"panes":[]}}`}})
	rows := []string{copiesRosterRow("worker", "p-worker")}
	if withOther {
		rows = append(rows, copiesRosterRow("other", "p-other"))
	}
	f.writeRoster(t, rows...)
	addReleaseReport(t, filepath.Join(f.state, "ws"), "worker", false)
	f.writeCopies(t, nil)
	project, err := gitCommonDirResolved(f.cwd, f.env)
	if err != nil {
		t.Fatal(err)
	}
	return f, project
}

func TestReleaseRemovesUnregisteredAttributedCopies(t *testing.T) {
	// SOH-553: copies whose registry row never reached the releasing state
	// dir still leave with the worker when their origin marker attributes
	// them to it. A terminal the sweep cannot map to a live roster agent
	// ("-"/"unverified"/a closed pane) does not hide the copy.
	for _, terminal := range []string{"p-worker", "unverified", "-"} {
		t.Run("terminal="+terminal, func(t *testing.T) {
			f, project := releaseCopiesSweepFixture(t, false)
			dir := mkMarkedCopy(t, f.tmp, "soho-mutation-mine", attributionMarker(project, f.cwd, "worker", terminal))
			code, out, stderr := f.run(t, f.env, "release", "worker", "--keep-procs")
			if code != 0 {
				t.Fatalf("code=%d out=%q stderr=%q", code, out, stderr)
			}
			if !strings.Contains(out, "removed copy "+dir+"\n") {
				t.Fatalf("stdout=%q; want the attributed copy removed", out)
			}
			if _, err := os.Lstat(dir); !os.IsNotExist(err) {
				t.Fatalf("the attributed copy survived: %v", err)
			}
			if _, err := os.Lstat(dir + ".soho-origin"); !os.IsNotExist(err) {
				t.Fatalf("the marker survived: %v", err)
			}
			if rows := f.copiesRows(t); len(rows) != 0 {
				t.Fatalf("registry rows=%+v; want none", rows)
			}
		})
	}
}

func TestReleaseKeepsForeignUnregisteredCopies(t *testing.T) {
	f, project := releaseCopiesSweepFixture(t, true)
	foreignPane := mkMarkedCopy(t, f.tmp, "soho-mutation-foreign-pane", attributionMarker(project, f.cwd, "worker", "p-other"))
	otherWorker := mkMarkedCopy(t, f.tmp, "soho-mutation-other-worker", attributionMarker(project, f.cwd, "other", "p-worker"))
	otherProject := mkMarkedCopy(t, f.tmp, "soho-mutation-other-project", attributionMarker("/nonexistent/other/.git", "/nonexistent/other", "worker", "p-worker"))
	legacy := mkMarkedCopy(t, f.tmp, "soho-mutation-legacy", legacyMarker(project, f.cwd))
	bare := mkMarkedCopy(t, f.tmp, "soho-mutation-bare", "")
	misnamed := mkMarkedCopy(t, f.tmp, "not-a-copy-name", attributionMarker(project, f.cwd, "worker", "p-worker"))
	registered := mkMarkedCopy(t, f.tmp, "soho-mutation-registered", "")
	f.writeCopies(t, []core.CopyRow{{Path: registered, Owner: "worker", Pane: "p-worker", Created: core.FrictionISO(platform.Now()), Source: "-", Origin: "mutation-copy"}})
	keepers := []string{foreignPane, otherWorker, otherProject, legacy, bare, misnamed}
	before := map[string]string{}
	for _, path := range keepers {
		if data, err := os.ReadFile(path + ".soho-origin"); err == nil {
			before[path] = string(data)
		}
	}
	code, out, stderr := f.run(t, f.env, "release", "worker", "--keep-procs")
	if code != 0 {
		t.Fatalf("code=%d out=%q stderr=%q", code, out, stderr)
	}
	if !strings.Contains(out, "removed copy "+registered+"\n") {
		t.Fatalf("stdout=%q; want the registered copy removed", out)
	}
	if _, err := os.Lstat(registered); !os.IsNotExist(err) {
		t.Fatalf("the registered copy survived: %v", err)
	}
	for _, path := range keepers {
		if _, err := os.Stat(path); err != nil {
			t.Fatalf("kept copy %s was removed: %v", path, err)
		}
		data, err := os.ReadFile(path + ".soho-origin")
		if (err == nil) != (before[path] != "") {
			t.Fatalf("marker of %s appeared or vanished: err=%v", path, err)
		}
		if before[path] != "" && string(data) != before[path] {
			t.Fatalf("marker of %s changed: %q", path, data)
		}
	}
	if rows := f.copiesRows(t); len(rows) != 0 {
		t.Fatalf("registry rows=%+v; want the removed row dropped", rows)
	}
}

func TestReleaseKeepCopiesKeepsUnregisteredOnes(t *testing.T) {
	f, project := releaseCopiesSweepFixture(t, false)
	mine := mkMarkedCopy(t, f.tmp, "soho-mutation-mine", attributionMarker(project, f.cwd, "worker", "p-worker"))
	code, out, stderr := f.run(t, f.env, "release", "worker", "--keep-procs", "--keep-copies")
	if code != 0 || !strings.Contains(out, "released worker\n") {
		t.Fatalf("code=%d out=%q stderr=%q", code, out, stderr)
	}
	if strings.Contains(out, "removed copy "+mine) {
		t.Fatalf("--keep-copies removed %s: %q", mine, out)
	}
	if _, err := os.Stat(mine); err != nil {
		t.Fatalf("--keep-copies must keep the unregistered copy: %v", err)
	}
}
