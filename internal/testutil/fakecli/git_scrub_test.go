package fakecli

import (
	"go/ast"
	"go/parser"
	"go/token"
	"os"
	"testing"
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
