package archtest

import (
	"go/ast"
	"go/parser"
	"go/token"
	"path/filepath"
	"testing"
)

// tempGuardPackages lists every package whose TestMain must refuse a temporary
// folder inside a repository (SOH-977): its tests can write to a project root
// that they find, or its TestMain creates a folder before fakecli.RunTests.
// Every other package that ends its TestMain in fakecli.RunTests gets the same
// guard from it.
var tempGuardPackages = []string{
	"internal/cli",
	"internal/collaboration",
	"internal/communication",
	"internal/core",
	"internal/dispatch",
	"internal/doctor",
	"internal/gittree",
	"internal/inventory",
	"internal/job",
	"internal/kinds",
	"internal/layout",
	"internal/metrics",
	"internal/peer",
	"internal/platform",
	"internal/setup",
	"internal/spawn",
	"internal/stats",
	"internal/update",
	"internal/wait",
}

// TestTestMainsRefuseATemporaryFolderInsideARepository is a source check: the
// guard call is a statement of its own in the function, so it always runs, and
// no statement before it runs tests or creates a file. It also checks the two
// functions that the calls go through. What the guard does when it runs is
// proven in internal/testutil/testenv.
func TestTestMainsRefuseATemporaryFolderInsideARepository(t *testing.T) {
	root := moduleRoot(t)
	for _, pkg := range tempGuardPackages {
		files, err := filepath.Glob(filepath.Join(root, filepath.FromSlash(pkg), "*_test.go"))
		if err != nil {
			t.Fatal(err)
		}
		requireTempGuard(t, pkg, files, "TestMain")
	}
	requireTempGuard(t, "internal/testutil/fakecli", []string{filepath.Join(root, "internal", "testutil", "fakecli", "fakecli.go")}, "RunTests")
	requireTempGuard(t, "internal/testutil", []string{filepath.Join(root, "internal", "testutil", "tempguard.go")}, "RefuseTempInRepository")
}

func requireTempGuard(t *testing.T, pkg string, files []string, function string) {
	t.Helper()
	var body *ast.BlockStmt
	for _, file := range files {
		parsed, err := parser.ParseFile(token.NewFileSet(), file, nil, 0)
		if err != nil {
			t.Fatal(err)
		}
		for _, decl := range parsed.Decls {
			if fn, ok := decl.(*ast.FuncDecl); ok && fn.Recv == nil && fn.Name.Name == function {
				body = fn.Body
			}
		}
	}
	if body == nil {
		t.Errorf("%s: no func %s; call testutil.RefuseTempInRepository() in a TestMain (SOH-977)", pkg, function)
		return
	}
	for _, statement := range body.List {
		if expr, ok := statement.(*ast.ExprStmt); ok {
			switch calledName(expr.X) {
			// fakecli.RunTests calls the guard itself; it is checked above.
			case "testutil.RefuseTempInRepository", "testenv.RefuseTempInRepository", "fakecli.RunTests":
				return
			}
		}
		early := ""
		ast.Inspect(statement, func(node ast.Node) bool {
			expr, ok := node.(ast.Expr)
			if !ok {
				return true
			}
			switch name := calledName(expr); name {
			case "m.Run", "Run", "RunTests", "fakecli.RunTests", "testutil.NewTestHome",
				"os.MkdirTemp", "os.Mkdir", "os.MkdirAll", "os.WriteFile":
				early = name
			}
			return true
		})
		if early != "" {
			t.Errorf("%s: %s calls %s before testutil.RefuseTempInRepository() (SOH-977)", pkg, function, early)
			return
		}
	}
	t.Errorf("%s: %s does not call testutil.RefuseTempInRepository() (SOH-977)", pkg, function)
}

// calledName returns "x.Sel" or "Name" for a call expression, else "".
func calledName(expr ast.Expr) string {
	call, ok := expr.(*ast.CallExpr)
	if !ok {
		return ""
	}
	switch fun := call.Fun.(type) {
	case *ast.Ident:
		return fun.Name
	case *ast.SelectorExpr:
		if receiver, ok := fun.X.(*ast.Ident); ok {
			return receiver.Name + "." + fun.Sel.Name
		}
	}
	return ""
}
