package cli

import (
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"testing"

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
	code, out, errOut := runMutationRunIn(t, env, root, copyDir, "--", "sh", "-c", "pwd; exit 3")
	if code != 3 || !strings.Contains(out, copyDir) || errOut != "" {
		t.Fatalf("code=%d out=%q stderr=%q want exit 3 at copy root", code, out, errOut)
	}
	sub := filepath.Join(copyDir, "a", "b")
	if err := os.MkdirAll(sub, 0o755); err != nil {
		t.Fatal(err)
	}
	code, out, errOut = runMutationRunIn(t, env, sub, copyDir, "--", "sh", "-c", "pwd")
	if code != 0 || !strings.Contains(out, sub) || errOut != "" {
		t.Fatalf("subfolder: code=%d out=%q stderr=%q want %s", code, out, errOut, sub)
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

func TestMutationRunOtherLanguageUnchanged(t *testing.T) {
	root, _, copyDir, env := mutationRunFixture(t)
	code, out, errOut := runMutationRunIn(t, env, root, copyDir, "--", "sh", "-c", "echo $GOCACHE")
	if code != 0 || !strings.Contains(out, env["GOCACHE"]) || errOut != "" {
		t.Fatalf("code=%d out=%q stderr=%q want unchanged env", code, out, errOut)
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
	if code != 0 || !strings.Contains(out, "/usr/local/bin/my-cache-prog") || !strings.Contains(errOut, "already set") {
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
	_, thisFile, _, _ := runtime.Caller(0)
	repoRoot := filepath.Dir(filepath.Dir(filepath.Dir(thisFile)))
	bin := filepath.Join(root, "soho")
	cmd := exec.Command(goBin, "build", "-o", bin, "github.com/djalmajr/soho/cmd/soho")
	cmd.Dir = repoRoot
	cmd.Env = []string{"PATH=" + env["PATH"], "HOME=" + filepath.Join(root, "home"), "GOPROXY=off", "GOTOOLCHAIN=local", "GOCACHE=" + filepath.Join(root, "builder-cache")}
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("building soho: %v\n%s", err, out)
	}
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
	// go test through mutation-run works too.
	run2 := exec.Command(bin, "mutation-run", copyDir, "--", goBin, "test", "-count=1", ".")
	run2.Dir = root
	run2.Env = []string{"PATH=" + env["PATH"], "HOME=" + filepath.Join(root, "home"), "GOPROXY=off", "GOSUMDB=off", "GOTOOLCHAIN=local", "GOCACHE=" + shared}
	if out, err := run2.CombinedOutput(); err != nil {
		t.Fatalf("mutation-run go test: %v\n%s", err, out)
	}
}
