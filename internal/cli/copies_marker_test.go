package cli

import (
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"

	"github.com/djalmajr/soho/internal/platform"
)

func TestMutationCopyDestDiscoveryWarning(t *testing.T) {
	for _, tc := range []struct {
		name           string
		parent         string
		base           string
		pathMode       bool
		warn           bool
		tempRootBreaks bool
	}{
		{name: "prefixed outside roots", parent: "nested", base: "soho-mutation-x", warn: true},
		{name: "nonprefixed under root", base: "review copy", pathMode: true, warn: true},
		{name: "prefixed under temp root", base: "soho-mutation-x", pathMode: true},
		{name: "prefixed under configured root", parent: "configured", base: "soho-mutation-x"},
		{name: "line breaks in temp root", parent: "configured", base: "review copy", tempRootBreaks: true, warn: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if tc.tempRootBreaks && runtime.GOOS == "windows" {
				t.Skip("Windows file names cannot contain CR or LF")
			}
			f := newCopiesFixture(t, nil)
			f.writeRoster(t, copiesRosterRow("worker", "p-worker"))
			f.cwd = f.worktree
			f.env["SOHO_COPIES_DIR"] = "~/configured copies"
			configured := filepath.Join(f.home, "configured copies")
			shownTmp := f.tmp
			if tc.tempRootBreaks {
				f.env["TMPDIR"] = filepath.Join(f.root, "temp\r\nroot")
				if err := os.Mkdir(f.env["TMPDIR"], 0o700); err != nil {
					t.Fatal(err)
				}
				shownTmp = filepath.Join(f.root, "temp\\r\\nroot")
			}
			parent := f.tmp
			switch tc.parent {
			case "nested":
				parent = filepath.Join(f.tmp, "outside roots")
			case "configured":
				parent = configured
			}
			if err := os.MkdirAll(parent, 0o700); err != nil {
				t.Fatal(err)
			}
			dest := filepath.Join(parent, tc.base)
			marker := dest + ".soho-origin"
			if tc.parent == "nested" {
				if err := os.WriteFile(marker, []byte("unrelated sibling contents\n"), 0o600); err != nil {
					t.Fatal(err)
				}
			}

			args := []string{"mutation-copy", "--dest", dest}
			wantOut := fmt.Sprintf("{\"copy\":%q,\"source\":%q,\"files\":0,\"excluded\":0,\"links\":[]}\n", dest, f.worktree)
			if tc.pathMode {
				args = append(args, "--print-path")
				wantOut = dest + "\n"
			}
			wantWarning := ""
			if tc.warn {
				wantWarning = "mutation-copy: gc does not find --dest copies if their registry row is lost (it looks for soho-mutation-* directly under " +
					shownTmp + ", " + configured + "); release or remove " + dest + " yourself, or drop --dest to let soho place it\n"
			}
			code, out, stderr := f.run(t, f.env, args...)
			if code != 0 || out != wantOut {
				t.Fatalf("argv=%q exit=%d stdout=%q stderr=%q; want exit 0 stdout=%q", args, code, out, stderr, wantOut)
			}
			markerLines := 0
			if tc.parent == "nested" {
				// SOH-553: --dest copies carry a marker too, but an existing
				// sibling file is never overwritten: the refused write warns.
				if !strings.HasPrefix(stderr, "mutation-copy: origin marker not written (") || !strings.Contains(stderr, "); gc will not remove this copy\n") {
					t.Fatalf("stderr=%q; want the marker refusal line", stderr)
				}
				markerLines = 1
				if data, err := os.ReadFile(marker); err != nil || string(data) != "unrelated sibling contents\n" {
					t.Fatalf("existing sibling marker changed: bytes=%q err=%v", data, err)
				}
			} else {
				data, err := os.ReadFile(marker)
				if err != nil {
					t.Fatalf("a --dest copy must carry its marker: %v", err)
				}
				lines := strings.Split(strings.TrimRight(string(data), "\n"), "\n")
				if len(lines) != 6 || lines[3] != "worker=worker" || lines[4] != "terminal=p-worker" || lines[5] != "workspace=ws" {
					t.Fatalf("marker=%q; want the worker's attribution", data)
				}
			}
			if wantWarning != "" && !strings.Contains(stderr, wantWarning) {
				t.Fatalf("stderr=%q; want the discovery warning %q", stderr, wantWarning)
			}
			// SOH-441: the size line is always the last stderr line, after
			// any marker/discovery warnings, so the count grows by one.
			if wantLines := markerLines + boolInt(wantWarning != "") + 1; stderrLines(stderr) != wantLines {
				t.Fatalf("stderr=%q; want %d warning line(s)", stderr, wantLines)
			}
			if rows := f.copiesRows(t); len(rows) != 1 || rows[0].Path != dest || rows[0].Owner != "worker" {
				t.Fatalf("registry rows=%+v; want worker's copy %q", rows, dest)
			}
		})
	}
}

func TestMutationCopyDestWarningUsesCallerConfig(t *testing.T) {
	for _, mode := range []string{"caller root", "source-only root", "shared environment root", "automatic placement"} {
		t.Run(mode, func(t *testing.T) {
			f := gcEmptyFixture(t)
			f.writeRoster(t, copiesRosterRow("worker", "p-worker"))
			source := filepath.Join(f.root, "other source")
			if err := os.Mkdir(source, 0o700); err != nil {
				t.Fatal(err)
			}
			f.git(t, source, "init", "-q")
			f.git(t, source, "commit", "-q", "--allow-empty", "-m", "fixture")
			callerRoot := filepath.Join(f.root, "caller copies")
			sourceRoot := filepath.Join(f.root, "source copies")
			for repo, root := range map[string]string{f.repo: callerRoot, source: sourceRoot} {
				writeConfigFile(t, filepath.Join(repo, ".agents", "soho.conf"), "copies_dir="+root+"\n")
			}

			switch mode {
			case "automatic placement":
				code, out, stderr := f.run(t, f.env, "mutation-copy", "--source", source, "--print-path")
				dest := strings.TrimSuffix(out, "\n")
				if code != 0 || stderr != mutationCopySizeLine(dest) || filepath.Dir(dest) != sourceRoot ||
					!strings.HasPrefix(filepath.Base(dest), "soho-mutation-") {
					t.Fatalf("automatic placement: exit=%d stdout=%q stderr=%q; want a copy under %q", code, out, stderr, sourceRoot)
				}
				if got, want := markerProject(t, dest), gitCommonDirOf(t, source, f.env); got != want {
					t.Fatalf("automatic marker project=%q; want %q", got, want)
				}
			case "caller root":
				dest := filepath.Join(callerRoot, "soho-mutation-x")
				checkExplicitCopyDiscovery(t, f, source, dest, dest, "another project: "+source, f.tmp, callerRoot)
			case "source-only root":
				dest := filepath.Join(sourceRoot, "soho-mutation-x")
				checkExplicitCopyDiscovery(t, f, source, dest, "", "", f.tmp, callerRoot)
			case "shared environment root":
				root := filepath.Join(f.root, "environment copies")
				f.env["SOHO_COPIES_DIR"] = root
				dest := filepath.Join(root, "soho-mutation-x")
				checkExplicitCopyDiscovery(t, f, source, dest, dest, "another project: "+source, f.tmp, root)
			}
		})
	}
}

func TestMutationCopyDestWarningUsesEntryName(t *testing.T) {
	for _, tc := range []struct {
		diskName, alias, listed string
	}{
		{diskName: "SOHO-MUTATION-x", alias: "soho-mutation-x"},
		{diskName: "soho-mutation-y", alias: "SOHO-MUTATION-y", listed: "soho-mutation-y"},
	} {
		t.Run(tc.diskName, func(t *testing.T) {
			f := gcEmptyFixture(t)
			f.writeRoster(t, copiesRosterRow("worker", "p-worker"))
			onDisk := filepath.Join(f.tmp, tc.diskName)
			if err := os.Mkdir(onDisk, 0o700); err != nil {
				t.Fatal(err)
			}
			request := filepath.Join(f.tmp, tc.alias)
			diskInfo, err := os.Lstat(onDisk)
			if err != nil {
				t.Fatal(err)
			}
			aliasInfo, err := os.Lstat(request)
			if os.IsNotExist(err) {
				t.Skipf("filesystem does not resolve %q as %q", request, onDisk)
			}
			if err != nil || !os.SameFile(diskInfo, aliasInfo) {
				t.Fatalf("case alias %q does not identify %q: %v", request, onDisk, err)
			}
			var scanPath, wantOrigin string
			if tc.listed != "" {
				scanPath = filepath.Join(f.tmp, tc.listed)
				// SOH-553: every copy carries a marker beside the resolved
				// destination. The listed entry classifies as this project
				// only when it is that destination itself, not an alias.
				wantOrigin = originThisProject
				if tc.diskName != tc.listed {
					wantOrigin = originNoMarker
				}
			}
			checkExplicitCopyDiscovery(t, f, f.repo, request, scanPath, wantOrigin, f.tmp)
		})
	}
}

func TestMutationCopyDestWarningRootAndCopyAliases(t *testing.T) {
	for _, tc := range []struct {
		name, diskName, aliasName, listedName  string
		targetOutside, aliasOutside, useTarget bool
	}{
		{name: "root alias", diskName: "soho-mutation-x", listedName: "soho-mutation-x"},
		{name: "nonprefixed symlink to prefixed entry", diskName: "soho-mutation-x", aliasName: "review copy", listedName: "soho-mutation-x"},
		{name: "prefixed symlink outside root", diskName: "review copy", aliasName: "soho-mutation-x", aliasOutside: true},
		{name: "prefixed symlink in root", diskName: "review copy", aliasName: "soho-mutation-x", listedName: "soho-mutation-x"},
		{name: "prefixed symlink to outside target", diskName: "review copy", aliasName: "soho-mutation-x", listedName: "soho-mutation-x", targetOutside: true},
		{name: "prefixed symlink not supplied as dest", diskName: "review copy", aliasName: "soho-mutation-x", listedName: "soho-mutation-x", useTarget: true},
		{name: "nonprefixed symlink in root", diskName: "review copy", aliasName: "review alias"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := gcEmptyFixture(t)
			f.writeRoster(t, copiesRosterRow("worker", "p-worker"))
			targetParent := f.tmp
			if tc.targetOutside {
				targetParent = f.root
			}
			real := filepath.Join(targetParent, tc.diskName)
			if err := os.Mkdir(real, 0o700); err != nil {
				t.Fatal(err)
			}
			root := f.tmp
			request := real
			if tc.aliasName == "" {
				root = filepath.Join(f.root, "root alias")
				if err := os.Symlink(f.tmp, root); err != nil {
					t.Skipf("root symlink unavailable: %v", err)
				}
				f.env["TMPDIR"] = root
			} else {
				aliasParent := f.tmp
				if tc.aliasOutside {
					aliasParent = f.root
				}
				alias := filepath.Join(aliasParent, tc.aliasName)
				if err := os.Symlink(real, alias); err != nil {
					t.Skipf("destination symlink unavailable: %v", err)
				}
				if !tc.useTarget {
					request = alias
				}
			}
			if tc.name == "nonprefixed symlink in root" {
				dangling := filepath.Join(root, "soho-mutation-dangling")
				if err := os.Symlink(filepath.Join(f.root, "absent"), dangling); err != nil {
					t.Fatal(err)
				}
			}
			var scanPath, wantOrigin string
			if tc.listedName != "" {
				scanPath = filepath.Join(root, tc.listedName)
				// SOH-553: the marker sits beside the resolved destination;
				// a listed alias of it still reads as no origin marker.
				wantOrigin = originThisProject
				if tc.diskName != tc.listedName || tc.targetOutside {
					wantOrigin = originNoMarker
				}
			}
			checkExplicitCopyDiscovery(t, f, f.repo, request, scanPath, wantOrigin, root)
		})
	}
}

func TestMutationCopyDestWarningUnreadableScanRoot(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("requires POSIX mode bits")
	}
	f := gcEmptyFixture(t)
	f.writeRoster(t, copiesRosterRow("worker", "p-worker"))
	dest := filepath.Join(f.tmp, "soho-mutation-x")
	if err := os.Mkdir(dest, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(f.tmp, 0o300); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := os.Chmod(f.tmp, 0o700); err != nil {
			t.Errorf("restore permissions on %q: %v", f.tmp, err)
		}
	})
	if _, err := os.ReadDir(f.tmp); !os.IsPermission(err) {
		t.Skipf("mode 0300 did not block listing: %v", err)
	}
	checkExplicitCopyDiscovery(t, f, f.repo, dest, "", "", f.tmp)
}

func checkExplicitCopyDiscovery(t *testing.T, f *copiesFixture, source, request, scanPath, wantOrigin string, roots ...string) {
	t.Helper()
	code, out, stderr := f.run(t, f.env, "mutation-copy", "--source", source, "--dest", request, "--print-path")
	resolved, err := filepath.EvalSymlinks(request)
	if err != nil || code != 0 || out != resolved+"\n" {
		t.Fatalf("request=%q exit=%d stdout=%q stderr=%q; resolved=%q err=%v", request, code, out, stderr, resolved, err)
	}
	if rows := f.copiesRows(t); len(rows) != 1 || rows[0].Owner != "worker" || rows[0].Path != resolved || rows[0].Source != source {
		t.Fatalf("registry rows=%+v; want worker's copy %q of %q", rows, resolved, source)
	}
	// SOH-553: a --dest copy carries its origin marker beside the resolved
	// destination, attributed to the worker that made it.
	data, err := os.ReadFile(resolved + ".soho-origin")
	if err != nil {
		t.Fatalf("no marker beside --dest copy %s: %v", resolved, err)
	}
	lines := strings.Split(strings.TrimRight(string(data), "\n"), "\n")
	wantProject, err := gitCommonDirResolved(source, f.env)
	if err != nil {
		t.Fatal(err)
	}
	if len(lines) != 6 || lines[0] != "project="+wantProject || lines[1] != "source="+source ||
		!strings.HasPrefix(lines[2], "created=") || lines[3] != "worker=worker" || lines[4] != "terminal=p-worker" || lines[5] != "workspace=ws" {
		t.Fatalf("marker beside %s: %q; want project/source/created/worker=worker/terminal=p-worker/workspace=ws", resolved, data)
	}
	// Remove only the fixture row to exercise the real GC listing.
	f.writeCopies(t, nil)
	old := platform.Now().Add(-3 * time.Hour)
	if err := os.Chtimes(resolved, old, old); err != nil {
		t.Fatal(err)
	}
	gcCode, gcOut, gcErr := f.run(t, f.env, "gc", "--verbose")
	if gcCode != 0 || gcErr != "" {
		t.Fatalf("gc exit=%d stdout=%q stderr=%q", gcCode, gcOut, gcErr)
	}
	// SOH-994: a copy of another project names its owner.
	wantOwner := ""
	if strings.HasPrefix(wantOrigin, originOtherProject) {
		wantOwner = "  source=" + source + "  worker=worker  terminal=p-worker"
	}
	wantWarning := ""
	if scanPath == "" {
		if strings.Contains(gcOut, gcUnregisteredHeader) {
			t.Fatalf("gc discovered %q after registry loss: %s", resolved, gcOut)
		}
		wantWarning = "mutation-copy: gc does not find --dest copies if their registry row is lost (it looks for soho-mutation-* directly under " +
			strings.Join(roots, ", ") + "); release or remove " + resolved + " yourself, or drop --dest to let soho place it\n"
	} else if !strings.Contains(gcOut, "\n"+scanPath+"  ") || !strings.Contains(gcOut, wantOrigin+wantOwner+"\n") {
		t.Fatalf("gc missed %q (%s) after registry loss: %s", scanPath, wantOrigin, gcOut)
	}
	// SOH-441: exact stderr is the discovery warning (if any) followed by
	// the size line; the size line is always last.
	wantStderr := mutationCopySizeLine(resolved)
	if wantWarning != "" {
		wantStderr = wantWarning + wantStderr
	}
	if stderr != wantStderr {
		t.Fatalf("mutation-copy stderr=%q; want exactly %q", stderr, wantStderr)
	}
}

// stderrLines counts the lines of captured stderr (empty output is no
// lines, not one empty one).
func stderrLines(stderr string) int {
	if stderr == "" {
		return 0
	}
	return len(strings.Split(strings.TrimSuffix(stderr, "\n"), "\n"))
}
