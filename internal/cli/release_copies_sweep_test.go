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

// attributionWorkspaceMarker is the marker current mutation-copy writes: the
// 5-line attribution plus the workspace line (SOH-553 fix).
func attributionWorkspaceMarker(project, source, worker, terminal, workspace string) string {
	return attributionMarker(project, source, worker, terminal) + "workspace=" + workspace + "\n"
}

func legacyMarker(project, source string) string {
	return "project=" + project + "\nsource=" + source + "\ncreated=" + core.FrictionISO(platform.Now()) + "\n"
}

// releaseCopiesSweepFixture is a release run over the copies fixture: one
// roster worker 'worker' (pane p-worker) plus one live 'other' (pane
// p-other) when withOther is set.
func releaseCopiesSweepFixture(t *testing.T, withOther bool) (*copiesFixture, string) {
	t.Helper()
	return releaseCopiesSweepFixtureWithListing(t, withOther, "")
}

// releaseCopiesSweepFixtureWithListing is the sweep fixture whose machine-
// wide `pane list` (the data `roster --scope server` annotates) answers
// machineListing; without a listing rule the herdr fake answers nothing and
// the herdr backend reads that as a machine with no panes.
func releaseCopiesSweepFixtureWithListing(t *testing.T, withOther bool, machineListing string) (*copiesFixture, string) {
	t.Helper()
	rules := []fakecli.Rule{{Argv: []string{"pane", "list", "--workspace", "ws"}, Stdout: `{"result":{"panes":[]}}`}}
	if machineListing != "" {
		rules = append(rules, fakecli.Rule{Argv: []string{"pane", "list"}, Stdout: machineListing})
	}
	f := newCopiesFixture(t, rules)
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
	// ("-"/"unverified"/a closed pane) does not hide the copy. The markers
	// carry the workspace line, so the sweep's workspace gate passes (SOH-553
	// fix); the legacy shapes are tested separately.
	for _, terminal := range []string{"p-worker", "unverified", "-"} {
		t.Run("terminal="+terminal, func(t *testing.T) {
			f, project := releaseCopiesSweepFixture(t, false)
			dir := mkMarkedCopy(t, f.tmp, "soho-mutation-mine", attributionWorkspaceMarker(project, f.cwd, "worker", terminal, "ws"))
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
	mine := mkMarkedCopy(t, f.tmp, "soho-mutation-mine", attributionWorkspaceMarker(project, f.cwd, "worker", "p-worker", "ws"))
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

// TestReleaseSweepKeepsForeignWorkspaceCopies is the F1 gate: two concurrent
// soho sessions of one repository share the deterministic worker name and
// the marker's project (the git common dir names every worktree), so only
// the marker's workspace line tells the sessions apart. A copy marked for
// another workspace — or for no resolvable workspace ("-") — stays for its
// own session or for gc, even though worker, terminal and project all match
// this release.
func TestReleaseSweepKeepsForeignWorkspaceCopies(t *testing.T) {
	for _, workspace := range []string{"otherws", "-"} {
		t.Run("workspace="+workspace, func(t *testing.T) {
			f, project := releaseCopiesSweepFixture(t, false)
			dir := mkMarkedCopy(t, f.tmp, "soho-mutation-foreign-ws", attributionWorkspaceMarker(project, f.cwd, "worker", "p-worker", workspace))
			code, out, stderr := f.run(t, f.env, "release", "worker", "--keep-procs")
			if code != 0 {
				t.Fatalf("code=%d out=%q stderr=%q", code, out, stderr)
			}
			if strings.Contains(out, "removed copy") {
				t.Fatalf("the foreign-workspace copy was removed: %q", out)
			}
			if _, err := os.Stat(dir); err != nil {
				t.Fatalf("the foreign-workspace copy vanished: %v", err)
			}
			if _, err := os.Stat(dir + ".soho-origin"); err != nil {
				t.Fatalf("the foreign-workspace marker vanished: %v", err)
			}
		})
	}
}

// TestReleaseSweepLegacyMarkerTerminals is the F1 fallback for markers
// written before the workspace line existed: without a workspace to compare,
// the sweep removes a copy only when its terminal is this worker's own
// roster pane or one of the unidentified-terminal sentinels, and no
// machine-wide listing names it.
func TestReleaseSweepLegacyMarkerTerminals(t *testing.T) {
	t.Run("a terminal the machine listing names is kept", func(t *testing.T) {
		f, project := releaseCopiesSweepFixtureWithListing(t, false, `{"result":{"panes":[{"pane_id":"t9otherws","workspace_id":"otherws"}]}}`)
		dir := mkMarkedCopy(t, f.tmp, "soho-mutation-otherws", attributionMarker(project, f.cwd, "worker", "t9otherws"))
		code, out, stderr := f.run(t, f.env, "release", "worker", "--keep-procs")
		if code != 0 {
			t.Fatalf("code=%d out=%q stderr=%q", code, out, stderr)
		}
		if _, err := os.Stat(dir); err != nil {
			t.Fatalf("the sweep removed a copy whose terminal is live on another workspace: %s", out)
		}
	})
	t.Run("a terminal this roster does not know is kept even when nothing lists it", func(t *testing.T) {
		// An hc terminal id of a just-closed foreign pane: absent from every
		// listing now, but the sweep has no workspace to trust, so a name it
		// cannot positively map to this worker stays.
		f, project := releaseCopiesSweepFixtureWithListing(t, false, `{"result":{"panes":[]}}`)
		dir := mkMarkedCopy(t, f.tmp, "soho-mutation-otherws", attributionMarker(project, f.cwd, "worker", "t9otherws"))
		code, out, stderr := f.run(t, f.env, "release", "worker", "--keep-procs")
		if code != 0 {
			t.Fatalf("code=%d out=%q stderr=%q", code, out, stderr)
		}
		if _, err := os.Stat(dir); err != nil {
			t.Fatalf("the sweep removed a legacy copy whose terminal is not this worker's pane: %s", out)
		}
	})
	t.Run("the own pane absent from the listing leaves the copy removable", func(t *testing.T) {
		f, project := releaseCopiesSweepFixtureWithListing(t, false, `{"result":{"panes":[]}}`)
		dir := mkMarkedCopy(t, f.tmp, "soho-mutation-mine", attributionMarker(project, f.cwd, "worker", "p-worker"))
		code, out, stderr := f.run(t, f.env, "release", "worker", "--keep-procs")
		if code != 0 {
			t.Fatalf("code=%d out=%q stderr=%q", code, out, stderr)
		}
		if !strings.Contains(out, "removed copy "+dir+"\n") {
			t.Fatalf("out=%q; want the own-pane legacy copy removed", out)
		}
	})
	t.Run("the own pane still listed on the machine is kept", func(t *testing.T) {
		f, project := releaseCopiesSweepFixtureWithListing(t, false, `{"result":{"panes":[{"pane_id":"p-worker","workspace_id":"ws"}]}}`)
		dir := mkMarkedCopy(t, f.tmp, "soho-mutation-mine", attributionMarker(project, f.cwd, "worker", "p-worker"))
		code, out, stderr := f.run(t, f.env, "release", "worker", "--keep-procs")
		if code != 0 {
			t.Fatalf("code=%d out=%q stderr=%q", code, out, stderr)
		}
		if _, err := os.Stat(dir); err != nil {
			t.Fatalf("the sweep removed a legacy copy whose terminal is still listed live: %s", out)
		}
	})
	for _, sentinel := range []string{"-", "unverified"} {
		t.Run("the sentinel "+sentinel+" is removable when nothing lists it", func(t *testing.T) {
			f, project := releaseCopiesSweepFixtureWithListing(t, false, `{"result":{"panes":[]}}`)
			dir := mkMarkedCopy(t, f.tmp, "soho-mutation-mine", attributionMarker(project, f.cwd, "worker", sentinel))
			code, out, stderr := f.run(t, f.env, "release", "worker", "--keep-procs")
			if code != 0 {
				t.Fatalf("code=%d out=%q stderr=%q", code, out, stderr)
			}
			if !strings.Contains(out, "removed copy "+dir+"\n") {
				t.Fatalf("out=%q; want the sentinel legacy copy removed", out)
			}
		})
	}
}

// TestReleaseSweepKeepsForeignRegisteredCopies is F5: a registry row of a
// foreign owner is never a sweep candidate, whatever its marker says — the
// registered skip runs before any marker reading, so the row and its copy
// stay for that owner's own release.
func TestReleaseSweepKeepsForeignRegisteredCopies(t *testing.T) {
	f, project := releaseCopiesSweepFixture(t, true)
	dir := mkMarkedCopy(t, f.tmp, "soho-mutation-registered", attributionWorkspaceMarker(project, f.cwd, "worker", "p-worker", "ws"))
	f.writeCopies(t, []core.CopyRow{{Path: dir, Owner: "other", Pane: "p-other", Created: core.FrictionISO(platform.Now()), Source: f.cwd, Origin: "mutation-copy"}})
	code, out, stderr := f.run(t, f.env, "release", "worker", "--keep-procs")
	if code != 0 {
		t.Fatalf("code=%d out=%q stderr=%q", code, out, stderr)
	}
	if strings.Contains(out, "removed copy") || strings.Contains(out, "dropped missing copy") {
		t.Fatalf("the release touched the foreign owner's registered copy: %q", out)
	}
	if _, err := os.Stat(dir); err != nil {
		t.Fatalf("the foreign owner's registered copy was removed: %v", err)
	}
	rows := f.copiesRows(t)
	if len(rows) != 1 || rows[0].Owner != "other" || rows[0].Path != dir {
		t.Fatalf("registry rows=%+v; want the foreign row kept", rows)
	}
}

// TestReleaseSweepRunsTheCopyChecks names the kill of the sweep's wiring of
// the same checks the registered removals run: a sweep candidate is still a
// path before it is a removal, so checkedCopy's refusal line and
// copyDeletionGuard's held line must appear with their own causes.
func TestReleaseSweepRunsTheCopyChecks(t *testing.T) {
	t.Run("a symlinked scan entry gets checkedCopy's refusal", func(t *testing.T) {
		f, project := releaseCopiesSweepFixture(t, false)
		elsewhere := filepath.Join(f.root, "elsewhere-copy")
		if err := os.MkdirAll(elsewhere, 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(elsewhere, "f.txt"), []byte("payload\n"), 0o600); err != nil {
			t.Fatal(err)
		}
		link := filepath.Join(f.tmp, "soho-mutation-link")
		if err := os.Symlink(elsewhere, link); err != nil {
			t.Skipf("symlinks unavailable: %v", err)
		}
		if err := os.WriteFile(link+".soho-origin", []byte(attributionWorkspaceMarker(project, f.cwd, "worker", "p-worker", "ws")), 0o600); err != nil {
			t.Fatal(err)
		}
		code, out, stderr := f.run(t, f.env, "release", "worker", "--keep-procs")
		if code != 0 {
			t.Fatalf("code=%d out=%q stderr=%q", code, out, stderr)
		}
		if !strings.Contains(stderr, "release: kept copy "+link+" (is a symlink)") {
			t.Fatalf("stderr=%q; want checkedCopy's own refusal for the symlink", stderr)
		}
		if strings.Contains(out, "removed copy") {
			t.Fatalf("the sweep removed a path checkedCopy refuses: %q", out)
		}
		if _, err := os.Stat(elsewhere); err != nil {
			t.Fatalf("the symlink target changed: %v", err)
		}
	})
	t.Run("a sweep candidate holding a foreign registered copy is held", func(t *testing.T) {
		f, project := releaseCopiesSweepFixture(t, false)
		dir := mkMarkedCopy(t, f.tmp, "soho-mutation-parent", attributionWorkspaceMarker(project, f.cwd, "worker", "p-worker", "ws"))
		inner := filepath.Join(dir, "inner")
		if err := os.MkdirAll(inner, 0o700); err != nil {
			t.Fatal(err)
		}
		f.writeCopies(t, []core.CopyRow{{Path: inner, Owner: "other", Pane: "p-other", Created: core.FrictionISO(platform.Now()), Source: f.cwd, Origin: "mutation-copy"}})
		code, out, stderr := f.run(t, f.env, "release", "worker", "--keep-procs")
		if code != 0 {
			t.Fatalf("code=%d out=%q stderr=%q", code, out, stderr)
		}
		if !strings.Contains(stderr, "holds "+inner+" registered by other") {
			t.Fatalf("stderr=%q; want copyDeletionGuard's held line naming the inner registered copy", stderr)
		}
		if strings.Contains(out, "removed copy") {
			t.Fatalf("the sweep removed a copy holding a registered copy: %q", out)
		}
		if _, err := os.Stat(inner); err != nil {
			t.Fatalf("the registered inner copy went with its holder: %v", err)
		}
	})
}
