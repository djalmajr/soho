package archtest

import (
	"go/ast"
	"go/parser"
	"go/token"
	"path/filepath"
	"slices"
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
	"tear/host",
}

// tempGuardAllowedCalls are the only calls that a TestMain makes before the
// guard: the helper-process dispatch and setters that change memory only. A new
// call before the guard fails the check until someone adds it here, so add one
// only when it creates and writes nothing for a process that goes on to run tests.
var tempGuardAllowedCalls = []string{
	// Helper-process dispatch, and what its blocks call.
	"fakecli.Main", "fakecli.GuardSuiteRun", "managedCLIHelperMain", "managedHelperMain",
	"runRunCliFixtureRole", "kinds.GrokCatalogProbe", "platform.WorkerEnvExec",
	"os.Getenv", "os.Exit", "len", "fmt.Fprintln", "err.Error",
	// Memory only.
	"testutil.CalmPressure", "spawn.SetCodexNoDaemonForTest", "SetCodexNoDaemonForTest",
}

// TestTestMainsRefuseATemporaryFolderInsideARepository is a source check: the
// guard call is a statement of its own in the function, so it always runs, and
// every call before it is in tempGuardAllowedCalls. It also checks the two
// functions that the calls go through. It does not read init functions or
// package variables. What the guard does when it runs is proven in
// internal/testutil/testenv.
func TestTestMainsRefuseATemporaryFolderInsideARepository(t *testing.T) {
	root := moduleRoot(t)
	for _, pkg := range tempGuardPackages {
		files, err := filepath.Glob(filepath.Join(root, filepath.FromSlash(pkg), "*_test.go"))
		if err != nil {
			t.Fatal(err)
		}
		requireTempGuard(t, pkg, files, "TestMain")
	}
	// Inside fakecli the two dispatch calls have no package name.
	requireTempGuard(t, "internal/testutil/fakecli", []string{filepath.Join(root, "internal", "testutil", "fakecli", "fakecli.go")}, "RunTests", "Main", "GuardSuiteRun")
	requireTempGuard(t, "internal/testutil", []string{filepath.Join(root, "internal", "testutil", "tempguard.go")}, "RefuseTempInRepository")
}

func requireTempGuard(t *testing.T, pkg string, files []string, function string, extraAllowed ...string) {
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
	if fault := tempGuardFault(body, extraAllowed...); fault != "" {
		t.Errorf("%s: %s %s (SOH-977)", pkg, function, fault)
	}
}

// tempGuardFault says why body does not reach the guard as the rule asks, or "".
func tempGuardFault(body *ast.BlockStmt, extraAllowed ...string) string {
	allowed := map[string]bool{}
	for _, name := range append(slices.Clone(tempGuardAllowedCalls), extraAllowed...) {
		allowed[name] = true
	}
	for _, statement := range body.List {
		if expr, ok := statement.(*ast.ExprStmt); ok {
			switch calledName(expr.X) {
			case "testutil.RefuseTempInRepository", "testenv.RefuseTempInRepository":
				return ""
			// fakecli.RunTests calls the guard itself; it is checked on its own.
			// Its arguments run before it does.
			case "fakecli.RunTests":
				for _, argument := range expr.X.(*ast.CallExpr).Args {
					if _, deferred := argument.(*ast.FuncLit); deferred {
						continue
					}
					if name := firstCallOutside(argument, allowed); name != "" {
						return "calls " + name + " before the guard"
					}
				}
				return ""
			}
		}
		if name := firstCallOutside(statement, allowed); name != "" {
			return "calls " + name + " before the guard"
		}
	}
	return "does not call testutil.RefuseTempInRepository() as a statement of its own"
}

// firstCallOutside returns the first call under node that allowed does not
// name, or "". A call that calledName cannot name counts as not allowed.
func firstCallOutside(node ast.Node, allowed map[string]bool) string {
	found := ""
	ast.Inspect(node, func(node ast.Node) bool {
		call, ok := node.(*ast.CallExpr)
		if !ok || found != "" {
			return found == ""
		}
		if name := calledName(call); name == "" {
			found = "an unnamed function"
		} else if !allowed[name] {
			found = name
		}
		return found == ""
	})
	return found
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

// TestTempGuardSourceCheck runs the check of the real packages on small
// TestMain bodies: what it must refuse and what the packages need it to accept.
func TestTempGuardSourceCheck(t *testing.T) {
	const guard = "testutil.RefuseTempInRepository()\n"
	cases := []struct {
		name, body string
		refused    bool
	}{
		{"os.CreateTemp before the guard", `os.CreateTemp("", "x")` + "\n" + guard, true},
		{"a local function that writes before the guard", "seedFixtures()\n" + guard, true},
		{"a call inside a condition before the guard", `if len(os.Args) > 1 {
	os.CreateTemp("", "x")
}
` + guard, true},
		{"a call in an assignment", `root, err := os.MkdirTemp("", "x")` + "\n_, _ = root, err\n" + guard, true},
		{"a function literal that is called", "func() { os.Mkdir(\"x\", 0o700) }()\n" + guard, true},
		{"a function value", "create := os.CreateTemp\ncreate(\"\", \"x\")\n" + guard, true},
		{"moving the temporary folder", `os.Setenv("TMPDIR", "/x")` + "\n" + guard, true},
		{"tests run before the guard", "if quick {\n\tos.Exit(m.Run())\n}\n" + guard, true},
		{"the guard in a condition", "if quick {\n\t" + guard + "}\nos.Exit(m.Run())\n", true},
		{"a deferred guard", "defer " + guard + "os.Exit(m.Run())\n", true},
		{"no guard", "os.Exit(m.Run())\n", true},
		// No other call that would fail these two on their own.
		{"only allowed calls and no guard", "fakecli.Main()\ntestutil.CalmPressure()\n", true},
		{"a method on a field, which has no plain name", "fixtures.disk.seed()\n" + guard, true},
		{"a writing argument of fakecli.RunTests", "fakecli.RunTests(m, makeCleanup())\n", true},

		{"helper dispatch and memory setters", `if role := os.Getenv("ROLE"); role != "" {
	os.Exit(runRunCliFixtureRole(role))
}
testutil.CalmPressure()
peerNow = func() time.Time { return peerTestNow }
fakecli.Main()
` + guard, false},
		{"fakecli.RunTests with a later cleanup", "fakecli.RunTests(m, func() { restore() })\n", false},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			file, err := parser.ParseFile(token.NewFileSet(), "case.go", "package p\nfunc TestMain(m *testing.M) {\n"+c.body+"}\n", 0)
			if err != nil {
				t.Fatal(err)
			}
			fault := tempGuardFault(file.Decls[0].(*ast.FuncDecl).Body)
			if (fault != "") != c.refused {
				t.Fatalf("fault %q, want refused=%v", fault, c.refused)
			}
		})
	}
}
