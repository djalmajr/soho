package cli

import (
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"

	"github.com/djalmajr/soho/internal/platform"
	"github.com/djalmajr/soho/internal/testutil"
)

func mutationRunFixture(t *testing.T) (root, source, copyDir string, env platform.Env) {
	t.Helper()
	root = t.TempDir()
	source = filepath.Join(root, "source")
	copyDir = filepath.Join(root, "copy")
	if err := os.MkdirAll(source, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(copyDir, 0o755); err != nil {
		t.Fatal(err)
	}
	marker := "project=" + filepath.Join(source, ".git") + "\nsource=" + source + "\ncreated=2026-12-28T00:00:00Z\n"
	if err := os.WriteFile(copyDir+".soho-origin", []byte(marker), 0o600); err != nil {
		t.Fatal(err)
	}
	env = make(platform.Env)
	testutil.MergeEnv(env, testutil.CleanEnv(t))
	env["HOME"] = filepath.Join(root, "home")
	env["TMPDIR"] = root
	env["GOCACHE"] = filepath.Join(root, "shared")
	delete(env, "GOCACHEPROG")
	if err := os.MkdirAll(env["HOME"], 0o755); err != nil {
		t.Fatal(err)
	}
	return root, source, copyDir, env
}

func runMutationRunIn(t *testing.T, env platform.Env, cwd string, args ...string) (int, string, string) {
	t.Helper()
	return runIn(t, append([]string{"mutation-run"}, args...), env, cwd)
}

func TestMutationRunRefusesNonCopy(t *testing.T) {
	root, _, _, env := mutationRunFixture(t)
	plain := filepath.Join(root, "plain")
	if err := os.MkdirAll(plain, 0o755); err != nil {
		t.Fatal(err)
	}
	code, _, errOut := runMutationRunIn(t, env, root, plain, "--", "echo", "hi")
	if code != 2 || !strings.Contains(errOut, "not a mutation copy") {
		t.Fatalf("code=%d stderr=%q want refusal 2", code, errOut)
	}
}

func TestMutationRunUsage(t *testing.T) {
	_, _, copyDir, env := mutationRunFixture(t)
	for _, args := range [][]string{
		{copyDir, "echo", "hi"},
		{copyDir, "--"},
		{copyDir},
	} {
		if code, _, errOut := runMutationRunIn(t, env, copyDir, args...); code != 2 || !strings.Contains(errOut, "usage: mutation-run") {
			t.Fatalf("args=%v code=%d stderr=%q want usage 2", args, code, errOut)
		}
	}
}

func TestMutationRunExitCodeAndCwd(t *testing.T) {
	root, _, copyDir, env := mutationRunFixture(t)
	code, out, errOut := runMutationRunIn(t, env, root, copyDir, "--", "sh", "-c", "echo x > root.mark; exit 3")
	if code != 3 || out != "" || errOut != "" {
		t.Fatalf("code=%d out=%q stderr=%q want exit 3 and no output", code, out, errOut)
	}
	// A file says where the command ran: the pwd of a shell on Windows
	// prints another form of the path.
	if _, err := os.Stat(filepath.Join(copyDir, "root.mark")); err != nil {
		t.Fatalf("the command did not run at the copy root: %v", err)
	}
	sub := filepath.Join(copyDir, "a", "b")
	if err := os.MkdirAll(sub, 0o755); err != nil {
		t.Fatal(err)
	}
	code, out, errOut = runMutationRunIn(t, env, sub, copyDir, "--", "sh", "-c", "echo x > sub.mark")
	if code != 0 || out != "" || errOut != "" {
		t.Fatalf("subfolder: code=%d out=%q stderr=%q want 0 and no output", code, out, errOut)
	}
	if _, err := os.Stat(filepath.Join(sub, "sub.mark")); err != nil {
		t.Fatalf("the command did not run in the subfolder: %v", err)
	}
}

func TestMutationRunCannotStartAndSignal(t *testing.T) {
	root, _, copyDir, env := mutationRunFixture(t)
	if code, _, _ := runMutationRunIn(t, env, root, copyDir, "--", "soho-definitely-missing-xyz"); code != 125 {
		t.Fatalf("missing command code=%d want 125", code)
	}
	if runtime.GOOS == "windows" {
		t.Skip("signals are POSIX")
	}
	if code, _, _ := runMutationRunIn(t, env, root, copyDir, "--", "sh", "-c", "kill -TERM $$"); code != 143 {
		t.Fatalf("self-terminated code=%d want 143 (128+15)", code)
	}
}

func TestMutationRunGuardRefusal(t *testing.T) {
	_, source, copyDir, env := mutationRunFixture(t)
	if err := os.Symlink(source, filepath.Join(copyDir, "escape")); err != nil {
		t.Fatal(err)
	}
	code, out, _ := runMutationRunIn(t, env, copyDir, copyDir, "--", "echo", "hi")
	if code != 1 || !strings.Contains(out, "fail no-symlink-into-source") {
		t.Fatalf("code=%d stdout=%q want guard refusal 1", code, out)
	}
}

func TestMutationRunRustTargetDir(t *testing.T) {
	root, _, copyDir, env := mutationRunFixture(t)
	// A PATH with only sh keeps the guard from invoking a host cargo.
	binDir := filepath.Join(root, "bin")
	if err := os.MkdirAll(binDir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink("/bin/sh", filepath.Join(binDir, "sh")); err != nil {
		t.Fatal(err)
	}
	env["PATH"] = binDir
	if err := os.WriteFile(filepath.Join(copyDir, "Cargo.toml"), []byte("[package]\nname = \"x\"\nversion = \"0.1.0\"\nedition = \"2021\"\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	code, out, errOut := runMutationRunIn(t, env, root, copyDir, "--", "sh", "-c", "echo $CARGO_TARGET_DIR")
	if code != 0 || !strings.Contains(out, filepath.Join(copyDir, "target")) || errOut != "" {
		t.Fatalf("code=%d out=%q stderr=%q", code, out, errOut)
	}
	preset := filepath.Join(copyDir, "custom")
	env2 := env.Clone()
	env2["CARGO_TARGET_DIR"] = preset
	code, out, _ = runMutationRunIn(t, env2, root, copyDir, "--", "sh", "-c", "echo $CARGO_TARGET_DIR")
	if code != 0 || !strings.Contains(out, preset) {
		t.Fatalf("preset CARGO_TARGET_DIR: code=%d out=%q", code, out)
	}
}

// A copy with no Go: nothing is printed and no folder is made. A failing
// `go env` says nothing there either.
func TestMutationRunOtherLanguageIsSilent(t *testing.T) {
	root, _, copyDir, env := mutationRunFixture(t)
	off := env.Clone()
	off["GOCACHE"] = "off"
	for _, e := range []platform.Env{env, off} {
		code, out, errOut := runMutationRunIn(t, e, root, copyDir, "--", "sh", "-c", "echo ran")
		if code != 0 || out != "ran\n" || errOut != "" {
			t.Fatalf("code=%d out=%q stderr=%q", code, out, errOut)
		}
		if _, err := os.Lstat(filepath.Join(copyDir, ".soho-gocache")); !os.IsNotExist(err) {
			t.Fatalf("a private cache folder without Go: %v", err)
		}
	}
}

func TestMutationRunGoFallbacks(t *testing.T) {
	if _, err := exec.LookPath("go"); err != nil {
		t.Skip("go is not in PATH")
	}
	root, _, copyDir, env := mutationRunFixture(t)
	if err := os.WriteFile(filepath.Join(copyDir, "go.mod"), []byte("module example.com/x\n\ngo 1.25\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	// GOCACHE=off: run with the environment unchanged and one warning.
	envOff := env.Clone()
	envOff["GOCACHE"] = "off"
	code, out, errOut := runMutationRunIn(t, envOff, root, copyDir, "--", "sh", "-c", "echo $GOCACHE:$GOCACHEPROG")
	if code != 0 || !strings.Contains(out, "off:") || !strings.Contains(errOut, "will grow") || !strings.Contains(errOut, "GOCACHE=off") {
		t.Fatalf("GOCACHE=off: code=%d out=%q stderr=%q", code, out, errOut)
	}
	if strings.Count(strings.TrimSpace(errOut), "\n") != 0 {
		t.Fatalf("fallback warning must be one line: %q", errOut)
	}
	// A user GOCACHEPROG is never replaced.
	envProg := env.Clone()
	envProg["GOCACHEPROG"] = "/usr/local/bin/my-cache-prog"
	code, out, errOut = runMutationRunIn(t, envProg, root, copyDir, "--", "sh", "-c", "echo $GOCACHEPROG")
	if code != 0 || !strings.Contains(out, "/usr/local/bin/my-cache-prog") || !strings.Contains(errOut, "keeping your GOCACHEPROG; the build output goes where it writes") {
		t.Fatalf("user GOCACHEPROG: code=%d out=%q stderr=%q", code, out, errOut)
	}
}

func TestMutationRunGoVersionAtLeast(t *testing.T) {
	for _, tc := range []struct {
		version string
		want    bool
	}{
		{"go1.23.0", false}, {"go1.24.0", true}, {"go1.27.4", true},
		{"go1.10.0", false}, {"devel go1.26-abc", true}, {"garbage", false},
	} {
		if got := goVersionAtLeast(tc.version, 1, 24); got != tc.want {
			t.Fatalf("goVersionAtLeast(%q)=%v want %v", tc.version, got, tc.want)
		}
	}
}

func TestMutationGuardGoWarning(t *testing.T) {
	f := newGuardFixture(t)
	if err := os.WriteFile(filepath.Join(f.copy, "go.mod"), []byte("module example.com/x\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	code, _, stderr := runMutationGuardFixture(t, f, []string{f.copy, "--source", f.source}, nil)
	if code != 0 || !strings.Contains(stderr, "mutation-run") || strings.Count(strings.TrimSpace(stderr), "\n") != 0 {
		t.Fatalf("go.mod warning: code=%d stderr=%q", code, stderr)
	}
	// GOCACHE already inside the copy: quiet.
	inside := platform.Env{"GOCACHE": filepath.Join(f.copy, ".soho-gocache")}
	code, _, stderr = runMutationGuardFixture(t, f, []string{f.copy, "--source", f.source}, inside)
	if code != 0 || stderr != "" {
		t.Fatalf("inside GOCACHE: code=%d stderr=%q", code, stderr)
	}
}

func TestMutationRunGoTwoLayersEndToEnd(t *testing.T) {
	goBin, err := exec.LookPath("go")
	if err != nil {
		t.Skip("go is not in PATH")
	}
	if runtime.GOOS == "windows" {
		t.Skip("Go build integration runs on unix in this slice")
	}
	root, _, copyDir, env := mutationRunFixture(t)
	// A copy path with a space exercises GOCACHEPROG quoting.
	copyDir = filepath.Join(root, "copy with space")
	if err := os.MkdirAll(copyDir, 0o755); err != nil {
		t.Fatal(err)
	}
	marker := "project=" + filepath.Join(root, "source") + "/.git\nsource=" + filepath.Join(root, "source") + "\ncreated=2026-12-28T00:00:00Z\n"
	if err := os.WriteFile(copyDir+".soho-origin", []byte(marker), 0o600); err != nil {
		t.Fatal(err)
	}
	_ = os.WriteFile(filepath.Join(copyDir, "go.mod"), []byte("module example.com/tiny\n\ngo 1.25\n"), 0o644)
	_ = os.WriteFile(filepath.Join(copyDir, "main.go"), []byte("package main\n\nfunc main() { println(\"tiny\") }\n"), 0o644)
	_ = os.WriteFile(filepath.Join(copyDir, "main_test.go"), []byte("package main\n\nimport \"testing\"\n\nfunc TestTiny(t *testing.T) {}\n"), 0o644)
	// Build a real soho binary to run as the mutation-run entry point
	// (the test binary cannot serve as GOCACHEPROG).
	bin := buildSohoBinaryForTest(t)
	shared := env["GOCACHE"]
	// Warm the shared cache directly.
	warm := exec.Command(goBin, "build", "-o", filepath.Join(root, "tiny1"), ".")
	warm.Dir = copyDir
	warm.Env = []string{"PATH=" + env["PATH"], "HOME=" + filepath.Join(root, "home"), "GOPROXY=off", "GOSUMDB=off", "GOTOOLCHAIN=local", "GOCACHE=" + shared}
	if out, err := warm.CombinedOutput(); err != nil {
		t.Fatalf("warm build: %v\n%s", err, out)
	}
	snapshot := func() map[string]int64 {
		m := map[string]int64{}
		_ = filepath.WalkDir(shared, func(p string, d os.DirEntry, err error) error {
			if err == nil && !d.IsDir() {
				if info, err := d.Info(); err == nil {
					m[p] = info.Size()
				}
			}
			return nil
		})
		return m
	}
	before := snapshot()
	run := exec.Command(bin, "mutation-run", copyDir, "--", goBin, "build", "-o", filepath.Join(root, "tiny2"), ".")
	run.Dir = root
	run.Env = []string{"PATH=" + env["PATH"], "HOME=" + filepath.Join(root, "home"), "GOPROXY=off", "GOSUMDB=off", "GOTOOLCHAIN=local", "GOCACHE=" + shared}
	if out, err := run.CombinedOutput(); err != nil {
		t.Fatalf("mutation-run go build: %v\n%s", err, out)
	}
	after := snapshot()
	if len(before) != len(after) {
		t.Fatalf("shared cache grew: %d -> %d files", len(before), len(after))
	}
	for k, v := range before {
		if after[k] != v {
			t.Fatalf("shared file %s changed %d -> %d", k, v, after[k])
		}
	}
	if _, err := os.Stat(filepath.Join(copyDir, ".soho-gocache")); err != nil {
		t.Fatalf("private cache missing: %v", err)
	}
	// The child really sees GOCACHEPROG pointing at this binary's
	// gocacheprog with the private and shared folders.
	probe := exec.Command(bin, "mutation-run", copyDir, "--", "sh", "-c", "echo $GOCACHEPROG")
	probe.Dir = root
	probe.Env = []string{"PATH=" + env["PATH"], "HOME=" + filepath.Join(root, "home"), "GOPROXY=off", "GOSUMDB=off", "GOTOOLCHAIN=local", "GOCACHE=" + shared}
	progOut, err := probe.CombinedOutput()
	if err != nil {
		t.Fatalf("GOCACHEPROG probe: %v\n%s", err, progOut)
	}
	if !strings.Contains(string(progOut), "gocacheprog") ||
		!strings.Contains(string(progOut), "--private") || !strings.Contains(string(progOut), filepath.Join(copyDir, ".soho-gocache")) ||
		!strings.Contains(string(progOut), "--shared") || !strings.Contains(string(progOut), shared) {
		t.Fatalf("GOCACHEPROG does not name the private and shared folders: %q", progOut)
	}
	// Shared reuse beats a cold build: the private folder (shared
	// hits) holds less than a cold GOCACHE built from scratch.
	dirBytes := func(dir string) int64 {
		var total int64
		_ = filepath.WalkDir(dir, func(p string, d os.DirEntry, err error) error {
			if err == nil && !d.IsDir() {
				if info, err := d.Info(); err == nil {
					total += info.Size()
				}
			}
			return nil
		})
		return total
	}
	cold := exec.Command(goBin, "build", "-o", filepath.Join(root, "tiny-cold"), ".")
	cold.Dir = copyDir
	cold.Env = []string{"PATH=" + env["PATH"], "HOME=" + filepath.Join(root, "home"), "GOPROXY=off", "GOSUMDB=off", "GOTOOLCHAIN=local", "GOCACHE=" + filepath.Join(root, "cold-cache")}
	if out, err := cold.CombinedOutput(); err != nil {
		t.Fatalf("cold build: %v\n%s", err, out)
	}
	if priv, coldBytes := dirBytes(filepath.Join(copyDir, ".soho-gocache")), dirBytes(filepath.Join(root, "cold-cache")); priv >= coldBytes {
		t.Fatalf("shared reuse not proven: private %d bytes >= cold %d bytes", priv, coldBytes)
	}
	// go test through mutation-run works too.
	run2 := exec.Command(bin, "mutation-run", copyDir, "--", goBin, "test", "-count=1", ".")
	run2.Dir = root
	run2.Env = []string{"PATH=" + env["PATH"], "HOME=" + filepath.Join(root, "home"), "GOPROXY=off", "GOSUMDB=off", "GOTOOLCHAIN=local", "GOCACHE=" + shared}
	if out, err := run2.CombinedOutput(); err != nil {
		t.Fatalf("mutation-run go test: %v\n%s", err, out)
	}
}

func TestFindGoModule(t *testing.T) {
	writeFile := func(t *testing.T, root, rel string) {
		t.Helper()
		p := filepath.Join(root, filepath.FromSlash(rel))
		if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, []byte("module example.com/x\n"), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	t.Run("root go.mod", func(t *testing.T) {
		root := t.TempDir()
		writeFile(t, root, "go.mod")
		if !findGoModule(root) {
			t.Fatal("root go.mod not found")
		}
	})
	t.Run("go.work in a subfolder", func(t *testing.T) {
		root := t.TempDir()
		writeFile(t, root, "sub/go.work")
		if !findGoModule(root) {
			t.Fatal("sub/go.work not found")
		}
	})
	t.Run("module at the root and another in a subfolder", func(t *testing.T) {
		root := t.TempDir()
		writeFile(t, root, "go.mod")
		writeFile(t, root, "sub/go.mod")
		if !findGoModule(root) {
			t.Fatal("modules not found")
		}
	})
	t.Run("go.mod only under node_modules", func(t *testing.T) {
		root := t.TempDir()
		writeFile(t, root, "node_modules/pkg/go.mod")
		if findGoModule(root) {
			t.Fatal("node_modules must be skipped")
		}
	})
	t.Run("go.mod only under testdata", func(t *testing.T) {
		root := t.TempDir()
		writeFile(t, root, "testdata/fixture/go.mod")
		if !findGoModule(root) {
			// testdata is not an exclusion: it is a real folder.
			t.Fatal("testdata module should be found")
		}
	})
	t.Run("go.mod only under a dot folder", func(t *testing.T) {
		root := t.TempDir()
		writeFile(t, root, ".hidden/go.mod")
		if findGoModule(root) {
			t.Fatal("dot folders must be skipped")
		}
	})
	t.Run("depth four found, depth five not", func(t *testing.T) {
		root := t.TempDir()
		writeFile(t, root, "a/b/c/d/go.mod")
		if !findGoModule(root) {
			t.Fatal("depth 4 module not found")
		}
		root2 := t.TempDir()
		writeFile(t, root2, "a/b/c/d/e/go.mod")
		if findGoModule(root2) {
			t.Fatal("depth 5 module must not be found")
		}
	})
}

// sohoBinaryForTest is the one soho binary that the tests of this package
// share: a build takes about a minute of CPU with an empty cache.
var sohoBinaryForTest struct {
	once sync.Once
	path string
	err  error
}

func buildSohoBinaryForTest(t *testing.T) string {
	t.Helper()
	goBin, err := exec.LookPath("go")
	if err != nil {
		t.Skip("go is not in PATH")
	}
	modules := testutil.HostGoModCache(t)
	sohoBinaryForTest.once.Do(func() {
		_, thisFile, _, _ := runtime.Caller(0)
		// TestMain removes the temporary folder of the package.
		dir, err := os.MkdirTemp("", "soho-binary-")
		if err != nil {
			sohoBinaryForTest.err = err
			return
		}
		bin := filepath.Join(dir, "soho")
		cmd := exec.Command(goBin, "build", "-o", bin, "github.com/djalmajr/soho/cmd/soho")
		cmd.Dir = filepath.Dir(filepath.Dir(filepath.Dir(thisFile)))
		cmd.Env = []string{"PATH=" + testutil.HostPath(), "HOME=" + filepath.Join(dir, "home"), "GOPROXY=off", "GOTOOLCHAIN=local", "GOCACHE=" + testutil.HostGoCache(), "GOMODCACHE=" + modules}
		if out, err := cmd.CombinedOutput(); err != nil {
			sohoBinaryForTest.err = fmt.Errorf("%w\n%s", err, out)
			return
		}
		sohoBinaryForTest.path = bin
	})
	if sohoBinaryForTest.err != nil {
		t.Fatalf("building soho: %v", sohoBinaryForTest.err)
	}
	return sohoBinaryForTest.path
}

// The layers do not depend on where the module is: here none is in reach of
// the detector, and the environment has both folders and prints nothing.
func TestMutationRunLayersWithoutADetectedModule(t *testing.T) {
	if _, err := exec.LookPath("go"); err != nil {
		t.Skip("go is not in PATH")
	}
	_, _, copyDir, env := mutationRunFixture(t)
	copyDir, err := filepath.EvalSymlinks(copyDir)
	if err != nil {
		t.Fatal(err)
	}
	deep := filepath.Join(copyDir, "a", "b", "c", "d", "e", "f")
	if err := os.MkdirAll(deep, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(deep, "go.mod"), []byte("module example.com/deep\n\ngo 1.25\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if findGoModule(copyDir) {
		t.Fatal("the detector reaches the module: the test proves nothing")
	}
	child := make(platform.Env)
	if line, refused := mutationRunGoEnv(copyDir, copyDir, child, env); refused || line != "" {
		t.Fatalf("line=%q refused=%v", line, refused)
	}
	if !strings.Contains(child["GOCACHEPROG"], "gocacheprog") || child["GOCACHE"] != filepath.Join(copyDir, ".soho-gocache") {
		t.Fatalf("child env = %v, want both layers", child)
	}
}

func TestMutationRunSubfolderModule(t *testing.T) {
	goBin, err := exec.LookPath("go")
	if err != nil {
		t.Skip("go is not in PATH")
	}
	if runtime.GOOS == "windows" {
		t.Skip("subfolder module test runs on unix in this slice")
	}
	root, _, copyDir, env := mutationRunFixture(t)
	sub := filepath.Join(copyDir, "sub")
	if err := os.MkdirAll(sub, 0o755); err != nil {
		t.Fatal(err)
	}
	_ = os.WriteFile(filepath.Join(sub, "go.mod"), []byte("module example.com/sub\n\ngo 1.25\n"), 0o644)
	_ = os.WriteFile(filepath.Join(sub, "main.go"), []byte("package main\n\nfunc main() { println(\"sub\") }\n"), 0o644)
	shared := env["GOCACHE"]
	// Warm the shared cache from inside sub directly.
	warm := exec.Command(goBin, "test", "-run", "XXX_NONE", "./...")
	warm.Dir = sub
	warm.Env = []string{"PATH=" + env["PATH"], "HOME=" + filepath.Join(root, "home"), "GOPROXY=off", "GOSUMDB=off", "GOTOOLCHAIN=local", "GOCACHE=" + shared}
	if out, err := warm.CombinedOutput(); err != nil {
		t.Fatalf("warm: %v\n%s", err, out)
	}
	snapshot := func() int {
		n := 0
		_ = filepath.WalkDir(shared, func(p string, d os.DirEntry, err error) error {
			if err == nil && !d.IsDir() {
				n++
			}
			return nil
		})
		return n
	}
	before := snapshot()
	bin := buildSohoBinaryForTest(t)
	runEnv := []string{"PATH=" + env["PATH"], "HOME=" + filepath.Join(root, "home"), "GOPROXY=off", "GOSUMDB=off", "GOTOOLCHAIN=local", "GOCACHE=" + shared}
	// From inside sub, through mutation-run.
	run := exec.Command(bin, "mutation-run", copyDir, "--", goBin, "test", "-run", "XXX_NONE", "./...")
	run.Dir = sub
	run.Env = runEnv
	if out, err := run.CombinedOutput(); err != nil {
		t.Fatalf("from sub: %v\n%s", err, out)
	}
	if _, err := os.Stat(filepath.Join(copyDir, ".soho-gocache")); err != nil {
		t.Fatalf("private cache not created at copy root: %v", err)
	}
	if after := snapshot(); after != before {
		t.Fatalf("shared cache changed: %d -> %d files", before, after)
	}
	// From the copy root with go -C.
	run = exec.Command(bin, "mutation-run", copyDir, "--", goBin, "-C", "sub", "test", "-run", "XXX_NONE", "./...")
	run.Dir = root
	run.Env = runEnv
	if out, err := run.CombinedOutput(); err != nil {
		t.Fatalf("go -C: %v\n%s", err, out)
	}
	if after := snapshot(); after != before {
		t.Fatalf("shared cache changed after go -C: %d -> %d files", before, after)
	}
}

func TestMutationRunGoWorkInSubfolder(t *testing.T) {
	goBin, err := exec.LookPath("go")
	if err != nil {
		t.Skip("go is not in PATH")
	}
	if runtime.GOOS == "windows" {
		t.Skip("subfolder workspace test runs on unix in this slice")
	}
	root, _, copyDir, env := mutationRunFixture(t)
	sub := filepath.Join(copyDir, "sub")
	if err := os.MkdirAll(sub, 0o755); err != nil {
		t.Fatal(err)
	}
	_ = os.WriteFile(filepath.Join(sub, "go.work"), []byte("go 1.25\n\nuse ./mod\n"), 0o644)
	mod := filepath.Join(sub, "mod")
	if err := os.MkdirAll(mod, 0o755); err != nil {
		t.Fatal(err)
	}
	_ = os.WriteFile(filepath.Join(mod, "go.mod"), []byte("module example.com/workmod\n\ngo 1.25\n"), 0o644)
	_ = os.WriteFile(filepath.Join(mod, "main.go"), []byte("package main\n\nfunc main() {}\n"), 0o644)
	bin := buildSohoBinaryForTest(t)
	run := exec.Command(bin, "mutation-run", copyDir, "--", goBin, "test", "-run", "XXX_NONE", "./mod")
	run.Dir = sub
	run.Env = []string{"PATH=" + env["PATH"], "HOME=" + filepath.Join(root, "home"), "GOPROXY=off", "GOSUMDB=off", "GOTOOLCHAIN=local", "GOCACHE=" + env["GOCACHE"]}
	if out, err := run.CombinedOutput(); err != nil {
		t.Fatalf("go.work subfolder: %v\n%s", err, out)
	}
	if _, err := os.Stat(filepath.Join(copyDir, ".soho-gocache")); err != nil {
		t.Fatalf("private cache not created: %v", err)
	}
}

func TestMutationRunNoGoOnPath(t *testing.T) {
	root, _, copyDir, env := mutationRunFixture(t)
	binDir := filepath.Join(root, "bin")
	if err := os.MkdirAll(binDir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink("/bin/sh", filepath.Join(binDir, "sh")); err != nil {
		t.Fatal(err)
	}
	env["PATH"] = binDir
	if err := os.WriteFile(filepath.Join(copyDir, "go.mod"), []byte("module example.com/x\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	code, out, errOut := runMutationRunIn(t, env, root, copyDir, "--", "sh", "-c", "echo ran")
	if code != 0 || !strings.Contains(out, "ran") || errOut != "" {
		t.Fatalf("no go on PATH: code=%d out=%q stderr=%q", code, out, errOut)
	}
}

func TestMutationRunPrivateSymlinkRefused(t *testing.T) {
	goBin, err := exec.LookPath("go")
	if err != nil {
		t.Skip("go is not in PATH")
	}
	root, _, copyDir, env := mutationRunFixture(t)
	if err := os.WriteFile(filepath.Join(copyDir, "go.mod"), []byte("module example.com/x\n\ngo 1.25\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	outside := filepath.Join(root, "outside")
	if err := os.MkdirAll(outside, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(outside, filepath.Join(copyDir, ".soho-gocache")); err != nil {
		t.Fatal(err)
	}
	code, _, errOut := runMutationRunIn(t, env, root, copyDir, "--", goBin, "build", ".")
	if code != 2 || !strings.Contains(errOut, "private Go cache folder is a link") {
		t.Fatalf("code=%d stderr=%q want refusal 2 for a symlinked private folder", code, errOut)
	}
	entries, _ := os.ReadDir(outside)
	if len(entries) != 0 {
		t.Fatalf("wrote through the link: %v", entries)
	}
}

func TestMutationRunGoCacheInsideCopyIsSilent(t *testing.T) {
	if _, err := exec.LookPath("go"); err != nil {
		t.Skip("go is not in PATH")
	}
	_, _, copyDir, env := mutationRunFixture(t)
	if err := os.WriteFile(filepath.Join(copyDir, "go.mod"), []byte("module example.com/x\n\ngo 1.25\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	env["GOCACHE"] = filepath.Join(copyDir, ".soho-gocache")
	env["GOCACHEPROG"] = "/some/cache/prog"
	code, out, errOut := runMutationRunIn(t, env, copyDir, copyDir, "--", "sh", "-c", "echo $GOCACHE:$GOCACHEPROG")
	if code != 0 || errOut != "" {
		t.Fatalf("inside GOCACHE must be silent: code=%d stderr=%q", code, errOut)
	}
	if !strings.Contains(out, filepath.Join(copyDir, ".soho-gocache")) || !strings.Contains(out, "/some/cache/prog") {
		t.Fatalf("environment changed: out=%q", out)
	}
}

// TestMutationRunSignalHelper re-runs this test binary as mutation-run
// for the signal tests; without the helper env it is a no-op pass.
func TestMutationRunSignalHelper(t *testing.T) {
	copyDir := os.Getenv("SOHO_MUTATION_RUN_SIGNAL_COPY")
	if copyDir == "" {
		return
	}
	env := make(platform.Env)
	testutil.MergeEnv(env, testutil.CleanEnv(t))
	env["HOME"] = os.Getenv("SOHO_MUTATION_RUN_SIGNAL_HOME")
	script := os.Getenv("SOHO_MUTATION_RUN_SIGNAL_SCRIPT")
	os.Exit(Run([]string{"mutation-run", copyDir, "--", "sh", "-c", script}, env))
}

// startMutationRunHelper starts mutation-run on script and returns when the
// script passed its READY word, so that no test guesses how long a start takes.
func startMutationRunHelper(t *testing.T, copyDir, home, script string) (*exec.Cmd, string) {
	t.Helper()
	ready := filepath.Join(home, "ready")
	script = strings.Replace(script, "READY", ": > '"+ready+"'", 1)
	cmd := exec.Command(os.Args[0], "-test.run=^TestMutationRunSignalHelper$", "-test.count=1")
	cmd.Env = append([]string{}, os.Environ()...)
	cmd.Env = append(cmd.Env, "SOHO_MUTATION_RUN_SIGNAL_COPY="+copyDir, "SOHO_MUTATION_RUN_SIGNAL_HOME="+home, "SOHO_MUTATION_RUN_SIGNAL_SCRIPT="+script)
	out, _ := os.CreateTemp(t.TempDir(), "helper-*.log")
	t.Cleanup(func() { _ = out.Close() })
	cmd.Stdout = out
	cmd.Stderr = out
	setHelperProcessGroup(cmd)
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if cmd.ProcessState == nil {
			_ = cmd.Process.Kill()
			_, _ = cmd.Process.Wait()
		}
		_ = out.Close()
	})
	for deadline := time.Now().Add(30 * time.Second); ; time.Sleep(10 * time.Millisecond) {
		if _, err := os.Stat(ready); err == nil {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("the script did not start")
		}
	}
	return cmd, out.Name()
}

func TestMutationRunSignalOnlyToWrapper(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("signals are POSIX")
	}
	_, _, copyDir, _ := mutationRunFixture(t)
	home := t.TempDir()
	cmd, _ := startMutationRunHelper(t, copyDir, home, "READY; sleep 30; echo child-exit")
	if err := cmd.Process.Signal(syscall.SIGTERM); err != nil {
		t.Fatal(err)
	}
	done := make(chan error, 1)
	go func() { done <- cmd.Wait() }()
	select {
	case err := <-done:
		var exitErr *exec.ExitError
		if err == nil || !errorsAs(&exitErr, err) {
			t.Fatalf("helper should end with exit 143, got %v", err)
		}
		if code := exitErr.ExitCode(); code != 143 {
			t.Fatalf("helper exit=%d want 143", code)
		}
	case <-time.After(10 * time.Second):
		t.Fatal("mutation-run did not end after TERM to the wrapper alone")
	}
}

func errorsAs(target **exec.ExitError, err error) bool {
	for err != nil {
		if e, ok := err.(*exec.ExitError); ok {
			*target = e
			return true
		}
		type unwrapper interface{ Unwrap() error }
		u, ok := err.(unwrapper)
		if !ok {
			return false
		}
		err = u.Unwrap()
	}
	return false
}

func TestMutationRunSignalChildIgnoresTerm(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("signals are POSIX")
	}
	_, _, copyDir, _ := mutationRunFixture(t)
	home := t.TempDir()
	// The child ignores TERM itself; mutation-run forwards the signal
	// and waits for the child to end on its own, twice.
	cmd, logPath := startMutationRunHelper(t, copyDir, home, "trap '' TERM; READY; sleep 2; echo survived")
	if err := cmd.Process.Signal(syscall.SIGTERM); err != nil {
		t.Fatal(err)
	}
	time.Sleep(100 * time.Millisecond)
	if err := cmd.Process.Signal(syscall.SIGTERM); err != nil {
		t.Fatal(err)
	}
	done := make(chan error, 1)
	go func() { done <- cmd.Wait() }()
	select {
	case err := <-done:
		if err != nil {
			t.Fatalf("helper should exit 0 after the forwarded signals, got %v", err)
		}
	case <-time.After(10 * time.Second):
		t.Fatal("mutation-run did not wait for the ignoring child to end")
	}
	log, _ := os.ReadFile(logPath)
	if !strings.Contains(string(log), "survived") {
		t.Fatalf("child output missing: %q", log)
	}
}

func TestMutationRunSignalGroupKillsDescendants(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("signals are POSIX")
	}
	_, _, copyDir, _ := mutationRunFixture(t)
	home := t.TempDir()
	pidFile := filepath.Join(home, "sleep.pid")
	cmd, _ := startMutationRunHelper(t, copyDir, home, "sleep 30 & echo $! > '"+pidFile+"'; READY; wait")
	if err := cmd.Process.Signal(syscall.SIGTERM); err != nil {
		t.Fatal(err)
	}
	done := make(chan error, 1)
	go func() { done <- cmd.Wait() }()
	select {
	case err := <-done:
		var exitErr *exec.ExitError
		if err == nil || !errorsAs(&exitErr, err) || exitErr.ExitCode() != 143 {
			t.Fatalf("helper should end with exit 143, got %v", err)
		}
	case <-time.After(10 * time.Second):
		t.Fatal("mutation-run did not end after TERM to the wrapper alone")
	}
	raw, err := os.ReadFile(pidFile)
	if err != nil {
		t.Fatalf("descendant pid file: %v", err)
	}
	var descendant int
	if _, err := fmt.Sscanf(strings.TrimSpace(string(raw)), "%d", &descendant); err != nil || descendant <= 1 {
		t.Fatalf("bad descendant pid %q", raw)
	}
	if processAlive(descendant) {
		t.Fatalf("descendant %d survived: the signal went only to the child, not its group", descendant)
	}
}
