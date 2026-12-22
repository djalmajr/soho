package testenv

import (
	"bytes"
	"errors"
	"flag"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"runtime"
	"strings"
	"testing"
)

// tempGuardProbe is the positional argument of the re-executed probe binary.
// With it, TestMain calls the real guard the way a package TestMain does.
const tempGuardProbe = "tempguard-probe"

func TestMain(m *testing.M) {
	for _, arg := range os.Args[1:] {
		if arg == tempGuardProbe {
			RefuseTempInRepository()
			break
		}
	}
	os.Exit(m.Run())
}

// TestTempGuardProbeRuns is the test that a refused binary must never reach: it
// records that it ran.
func TestTempGuardProbeRuns(t *testing.T) {
	if flag.Arg(0) != tempGuardProbe {
		t.Skip("only the re-executed probe runs this")
	}
	if err := os.WriteFile(flag.Arg(1), []byte("ran"), 0o600); err != nil {
		t.Fatal(err)
	}
}

// guardFixture is one scratch layout: a repository, a folder outside it and the
// temporary folder that the probe binary gets.
type guardFixture struct{ base, repo, outside string }

func newGuardFixture(t *testing.T) guardFixture {
	t.Helper()
	// The expected message names resolved paths (macOS /var, Windows short names).
	base, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	f := guardFixture{base: base, repo: filepath.Join(base, "repo"), outside: filepath.Join(base, "outside")}
	mkdirAll(t, f.repo)
	mkdirAll(t, f.outside)
	writeFile(t, filepath.Join(f.repo, "keep.txt"), "owner work\n")
	return f
}

func mkdirAll(t *testing.T, path string) {
	t.Helper()
	if err := os.MkdirAll(path, 0o700); err != nil {
		t.Fatal(err)
	}
}

func writeFile(t *testing.T, path, body string) {
	t.Helper()
	if err := os.WriteFile(path, []byte(body), 0o600); err != nil {
		t.Fatal(err)
	}
}

func symlink(t *testing.T, target, link string) {
	t.Helper()
	if err := os.Symlink(target, link); err != nil {
		t.Skipf("symlinks are not available here: %v", err)
	}
}

// snapshot records every entry under root with its mode and content.
func snapshot(t *testing.T, root string) map[string]string {
	t.Helper()
	entries := map[string]string{}
	err := filepath.WalkDir(root, func(path string, entry fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		info, err := entry.Info()
		if err != nil {
			return err
		}
		value := info.Mode().String()
		if info.Mode()&fs.ModeSymlink != 0 {
			target, err := os.Readlink(path)
			if err != nil {
				return err
			}
			value += " -> " + target
		} else if info.Mode().IsRegular() {
			body, err := os.ReadFile(path)
			if err != nil {
				return err
			}
			value += " " + string(body)
		}
		entries[path] = value
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	return entries
}

// runProbe re-executes this test binary with temp as its temporary folder,
// goTemp as GOTMPDIR ("" for unset) and cwd as its working directory.
func runProbe(t *testing.T, cwd, temp, goTemp, marker string) (code int, stdout, stderr string) {
	t.Helper()
	binary, err := filepath.Abs(os.Args[0])
	if err != nil {
		t.Fatal(err)
	}
	cmd := exec.Command(binary, "-test.run=^TestTempGuardProbeRuns$", "-test.v", tempGuardProbe, marker)
	cmd.Dir = cwd
	// Unix reads TMPDIR; Windows reads TMP, then TEMP. The last entry wins.
	cmd.Env = append(CleanEnv(t), "TMPDIR="+temp, "TMP="+temp, "TEMP="+temp, "GOTMPDIR="+goTemp)
	var out, errOut bytes.Buffer
	cmd.Stdout, cmd.Stderr = &out, &errOut
	if err := cmd.Run(); err != nil {
		var exit *exec.ExitError
		if !errors.As(err, &exit) {
			t.Fatalf("run the probe: %v", err)
		}
		code = exit.ExitCode()
	}
	return code, out.String(), errOut.String()
}

// TestRefuseTempInRepository covers each place of the temporary folder and each
// form of .git. Every case runs the real guard in a real test binary.
func TestRefuseTempInRepository(t *testing.T) {
	gitFolder := func(t *testing.T, f guardFixture) { mkdirAll(t, filepath.Join(f.repo, ".git")) }
	// inRepo makes the folder repo/<parts> and returns it.
	inRepo := func(parts ...string) func(*testing.T, guardFixture) string {
		return func(t *testing.T, f guardFixture) string {
			dir := filepath.Join(append([]string{f.repo}, parts...)...)
			mkdirAll(t, dir)
			return dir
		}
	}
	outsideDir := func(_ *testing.T, f guardFixture) string { return f.outside }
	// The refusal line names the variables of this platform.
	unsetTemp := "Unset TMPDIR or point it outside any repository"
	if runtime.GOOS == "windows" {
		unsetTemp = "Unset TMP and TEMP or point them outside any repository"
	}
	cases := []struct {
		name string
		git  func(*testing.T, guardFixture)
		// temp builds the folder given to the binary; folder is the one the
		// message names, relative to the fixture base ("" means refused is false).
		temp   func(*testing.T, guardFixture) string
		folder []string
		// goTemp builds GOTMPDIR; nil leaves it unset. blameGoTemp says that
		// the message names GOTMPDIR and not the variable behind os.TempDir.
		goTemp      func(*testing.T, guardFixture) string
		blameGoTemp bool
	}{
		{name: "the root of a repository", git: gitFolder, temp: inRepo(), folder: []string{"repo"}},
		{name: "one folder below", git: gitFolder, temp: inRepo("a"), folder: []string{"repo", "a"}},
		{name: "five folders below", git: gitFolder, temp: inRepo("a", "b", "c", "d", "e"), folder: []string{"repo", "a", "b", "c", "d", "e"}},
		{name: "inside the .git folder", git: gitFolder, temp: inRepo(".git", "tmp"), folder: []string{"repo", ".git", "tmp"}},
		{name: "a folder that does not exist", git: gitFolder, temp: func(_ *testing.T, f guardFixture) string {
			return filepath.Join(f.repo, "missing", "deeper")
		}, folder: []string{"repo", "missing", "deeper"}},
		{name: "a .git file of a linked worktree", git: func(t *testing.T, f guardFixture) {
			writeFile(t, filepath.Join(f.repo, ".git"), "gitdir: "+filepath.Join(f.base, "main", ".git", "worktrees", "w")+"\n")
		}, temp: inRepo("a"), folder: []string{"repo", "a"}},
		{name: "a broken .git symlink", git: func(t *testing.T, f guardFixture) {
			symlink(t, filepath.Join(f.base, "gone"), filepath.Join(f.repo, ".git"))
		}, temp: inRepo("a"), folder: []string{"repo", "a"}},
		{name: "a symlink that leads into a repository", git: gitFolder, temp: func(t *testing.T, f guardFixture) string {
			mkdirAll(t, filepath.Join(f.repo, "a"))
			link := filepath.Join(f.outside, "link")
			symlink(t, filepath.Join(f.repo, "a"), link)
			return link
		}, folder: []string{"repo", "a"}},
		{name: "a missing folder behind a symlink into a repository", git: gitFolder, temp: func(t *testing.T, f guardFixture) string {
			link := filepath.Join(f.outside, "link")
			symlink(t, f.repo, link)
			return filepath.Join(link, "missing")
		}, folder: []string{"repo", "missing"}},
		{name: "a relative folder from inside a repository", git: gitFolder, temp: func(t *testing.T, f guardFixture) string {
			mkdirAll(t, filepath.Join(f.repo, "a"))
			return "a"
		}, folder: []string{"repo", "a"}},

		{name: "GOTMPDIR inside and the temporary folder outside", git: gitFolder, temp: outsideDir,
			goTemp: inRepo("a"), blameGoTemp: true, folder: []string{"repo", "a"}},
		{name: "GOTMPDIR outside and the temporary folder inside", git: gitFolder, temp: inRepo("a"),
			goTemp: outsideDir, folder: []string{"repo", "a"}},
		{name: "both inside", git: gitFolder, temp: inRepo("a"), goTemp: inRepo("b"), folder: []string{"repo", "a"}},
		{name: "a relative GOTMPDIR from inside a repository", git: gitFolder, temp: outsideDir,
			goTemp: func(t *testing.T, f guardFixture) string {
				mkdirAll(t, filepath.Join(f.repo, "a"))
				return "a"
			}, blameGoTemp: true, folder: []string{"repo", "a"}},
		{name: "a missing GOTMPDIR inside a repository", git: gitFolder, temp: outsideDir,
			goTemp: func(_ *testing.T, f guardFixture) string {
				return filepath.Join(f.repo, "missing")
			}, blameGoTemp: true, folder: []string{"repo", "missing"}},

		{name: "GOTMPDIR outside any repository", git: gitFolder, temp: outsideDir, goTemp: outsideDir},
		{name: "an empty GOTMPDIR from inside a repository", git: gitFolder, temp: outsideDir,
			goTemp: func(*testing.T, guardFixture) string { return "" }},
		{name: "outside any repository", git: gitFolder, temp: func(_ *testing.T, f guardFixture) string {
			return f.outside
		}},
		{name: "a missing folder outside any repository", git: gitFolder, temp: func(_ *testing.T, f guardFixture) string {
			return filepath.Join(f.outside, "missing")
		}},
		{name: "a symlink that leads out of a repository", git: gitFolder, temp: func(t *testing.T, f guardFixture) string {
			link := filepath.Join(f.repo, "out")
			symlink(t, f.outside, link)
			return link
		}},
		{name: "names that only look like .git", git: func(t *testing.T, f guardFixture) {
			mkdirAll(t, filepath.Join(f.repo, ".github"))
			mkdirAll(t, filepath.Join(f.repo, "git"))
		}, temp: inRepo("a")},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			f := newGuardFixture(t)
			c.git(t, f)
			temp := c.temp(t, f)
			goTemp := ""
			if c.goTemp != nil {
				goTemp = c.goTemp(t, f)
			}
			marker := filepath.Join(f.base, "marker")
			before := snapshot(t, f.repo)
			code, stdout, stderr := runProbe(t, f.repo, temp, goTemp, marker)
			after := snapshot(t, f.repo)
			if !reflect.DeepEqual(before, after) {
				t.Errorf("the repository changed:\nbefore %q\nafter  %q", before, after)
			}
			_, markerErr := os.Stat(marker)
			if c.folder == nil {
				if code != 0 || stderr != "" || markerErr != nil {
					t.Fatalf("exit %d, marker error %v, stderr %q, stdout %q; want the tests to run", code, markerErr, stderr, stdout)
				}
				return
			}
			folder := filepath.Join(append([]string{f.base}, c.folder...)...)
			unset := unsetTemp
			if c.blameGoTemp {
				unset = "Unset GOTMPDIR or point it outside any repository"
			}
			want := "refusing to run: the temporary folder " + folder + " is inside the repository " + f.repo +
				"; these tests write to the project root that they find. " + unset + "\n"
			if code != 2 || stderr != want {
				t.Errorf("exit %d, stderr %q; want exit 2 and %q", code, stderr, want)
			}
			if !errors.Is(markerErr, fs.ErrNotExist) || strings.Contains(stdout, "=== RUN") {
				t.Errorf("a test ran: marker error %v, stdout %q", markerErr, stdout)
			}
		})
	}
}

// TestTempDirVariablesPerPlatform holds the variables that the refusal names,
// also for the platform that this run is not on.
func TestTempDirVariablesPerPlatform(t *testing.T) {
	for goos, want := range map[string][2]string{
		"windows": {"TMP and TEMP", "them"},
		"linux":   {"TMPDIR", "it"},
		"darwin":  {"TMPDIR", "it"},
	} {
		if variables, object := tempDirVariables(goos); variables != want[0] || object != want[1] {
			t.Errorf("%s: %q %q, want %q %q", goos, variables, object, want[0], want[1])
		}
	}
}
