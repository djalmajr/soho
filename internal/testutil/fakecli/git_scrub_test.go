package fakecli

import (
	"context"
	"fmt"
	"go/ast"
	"go/parser"
	"go/token"
	"os"
	"os/exec"
	"strings"
	"testing"
	"time"

	"github.com/djalmajr/soho/internal/testutil/testenv"
)

// R1: every redirect and config-injection key is unset, whatever its case and
// even with an empty value, while lookalikes and the global config override
// survive.
func TestScrubGitProcessEnv(t *testing.T) {
	listed := []struct{ key, value string }{
		{"GIT_DIR", "/host/repo/.git"},
		{"GIT_WORK_TREE", "/host/repo"},
		{"GIT_INDEX_FILE", "/host/repo/index"},
		{"GIT_OBJECT_DIRECTORY", "/host/repo/objects"},
		{"GIT_ALTERNATE_OBJECT_DIRECTORIES", "/host/alt"},
		{"GIT_COMMON_DIR", "/host/repo/common"},
		{"GIT_NAMESPACE", ""},
		{"GIT_CONFIG", "/host/repo/config"},
		{"GIT_CONFIG_PARAMETERS", "'core.hooksPath'='/host/hooks'"},
		{"GIT_CONFIG_COUNT", "1"},
		{"GIT_CONFIG_KEY_0", "core.fsmonitor"},
		{"GIT_CONFIG_VALUE_0", "/host/fsmonitor"},
		{"git_dir", "/other/repo/.git"},
	}
	for _, entry := range listed {
		t.Setenv(entry.key, entry.value)
	}
	kept := map[string]string{
		"GIT_DIRX":          "keep",
		"GIT_CONFIGURE":     "keep",
		"GIT_CONFIG_GLOBAL": "/keep",
	}
	for key, value := range kept {
		t.Setenv(key, value)
	}
	scrubGitProcessEnv()
	for _, entry := range listed {
		if value, ok := os.LookupEnv(entry.key); ok {
			t.Errorf("%s survived the scrub: %q", entry.key, value)
		}
	}
	for key, want := range kept {
		if got, ok := os.LookupEnv(key); !ok || got != want {
			t.Errorf("%s = %q, %v; want %q, true", key, got, ok, want)
		}
	}
}

// R2: RunTests calls the scrub before m.Run starts the suite. This kills the
// "call removed from RunTests" mutant.
func TestRunTestsScrubsGitEnvBeforeRunning(t *testing.T) {
	fset := token.NewFileSet()
	file, err := parser.ParseFile(fset, "fakecli.go", nil, 0)
	if err != nil {
		t.Fatal(err)
	}
	var runTests *ast.FuncDecl
	for _, decl := range file.Decls {
		if fn, ok := decl.(*ast.FuncDecl); ok && fn.Name.Name == "RunTests" {
			runTests = fn
			break
		}
	}
	if runTests == nil {
		t.Fatal("RunTests not found in fakecli.go")
	}
	scrubLine, runLine := -1, -1
	ast.Inspect(runTests.Body, func(n ast.Node) bool {
		call, ok := n.(*ast.CallExpr)
		if !ok {
			return true
		}
		line := fset.Position(call.Pos()).Line
		switch fun := call.Fun.(type) {
		case *ast.Ident:
			if fun.Name == "scrubGitProcessEnv" && (scrubLine == -1 || line < scrubLine) {
				scrubLine = line
			}
		case *ast.SelectorExpr:
			if id, ok := fun.X.(*ast.Ident); ok && id.Name == "m" && fun.Sel.Name == "Run" && (runLine == -1 || line < runLine) {
				runLine = line
			}
		}
		return true
	})
	if scrubLine == -1 {
		t.Fatal("RunTests does not call scrubGitProcessEnv")
	}
	if runLine == -1 {
		t.Fatal("RunTests does not call m.Run")
	}
	if scrubLine > runLine {
		t.Fatalf("scrubGitProcessEnv (line %d) is not called before m.Run (line %d)", scrubLine, runLine)
	}
}

// scrubProbeMarker turns TestRunTestsScrubHelper on in the re-executed suite.
// It belongs to no session family, so RunTests leaves it in place.
const scrubProbeMarker = "SOHO_FAKECLI_SCRUB_PROBE"

// R3: the scrub runs in the actual suite lifecycle, not only when a test calls
// it directly. The child suite inherits hostile Git redirect and injection
// values through its real environment, and the helper asserts from inside
// RunTests's m.Run that they are gone. This kills the conditional mutant
// `if false { scrubGitProcessEnv() }`, which keeps R1 and R2 green.
func TestRunTestsScrubsInheritedGitEnv(t *testing.T) {
	exe, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	hostile := []struct{ key, value string }{
		{"GIT_DIR", t.TempDir()},
		{"git_work_tree", t.TempDir()},
		{"GIT_CONFIG_PARAMETERS", "'core.hookspath'='/x'"},
		{"GIT_CONFIG_COUNT", "1"},
		{"GIT_CONFIG_KEY_0", "core.fsmonitor"},
		{"GIT_CONFIG_VALUE_0", "/x"},
		{"GIT_DIRX", "keep"},
		{scrubProbeMarker, "1"},
	}
	isHostile := func(key string) bool {
		for _, entry := range hostile {
			if strings.EqualFold(entry.key, key) {
				return true
			}
		}
		return false
	}
	var env []string
	for _, entry := range testenv.CleanEnv(t) {
		if key, _, ok := strings.Cut(entry, "="); ok && isHostile(key) {
			continue
		}
		env = append(env, entry)
	}
	for _, entry := range hostile {
		env = append(env, entry.key+"="+entry.value)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, exe, "-test.run", "^TestRunTestsScrubHelper$", "-test.count=1")
	cmd.Env = env
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("scrub probe failed: %v: %s", err, out)
	}
	if !strings.Contains(string(out), "scrub probe PASS") {
		t.Fatalf("scrub probe did not report PASS: %s", out)
	}
}

// TestRunTestsScrubHelper runs only inside R3's re-executed suite. It asserts
// that RunTests scrubbed the Git families before m.Run, and keeps a lookalike
// to show the scrub is not a blanket GIT_* removal.
func TestRunTestsScrubHelper(t *testing.T) {
	if value, _ := os.LookupEnv(scrubProbeMarker); value != "1" {
		t.Skip("only runs in the re-executed scrub probe")
	}
	ok := true
	for _, key := range []string{"GIT_DIR", "git_work_tree", "GIT_CONFIG_PARAMETERS", "GIT_CONFIG_COUNT", "GIT_CONFIG_KEY_0", "GIT_CONFIG_VALUE_0"} {
		if value, found := os.LookupEnv(key); found {
			ok = false
			t.Errorf("inherited %s was not scrubbed by RunTests: %q", key, value)
		}
	}
	if value, found := os.LookupEnv("GIT_DIRX"); !found || value != "keep" {
		ok = false
		t.Errorf("lookalike GIT_DIRX = %q, found=%v; want %q, true", value, found, "keep")
	}
	if ok {
		fmt.Println("scrub probe PASS")
	}
}
