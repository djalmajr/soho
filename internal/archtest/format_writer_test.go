package archtest

import (
	"fmt"
	"go/ast"
	"go/parser"
	"go/token"
	"io/fs"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
)

// SOH-769: every stdout JSON result line of spawn, dispatch and wait goes
// through the command's one writer (spawnWriter, dispatchWriter,
// waitWriter), which owns the --format concise|detailed filter. This is the
// architecture boundary that keeps it so: outside the three writer files, no
// production file of internal/spawn, the dispatch files of internal/cli
// (dispatch*.go) or internal/wait writes a JSON result line to stdout
// directly.
//
// The boundary is a source boundary, not interprocedural proof — the same
// line of reasoning as the test environment boundary below. A write site
// counts when the value it writes is produced by a JSON encoder or jsonjs at
// the site or in a name the enclosing declaration assigned from one (soh769d
// review F1): platform.Stdout.Write, fmt.Fprint* to stdout or fmt.Print*
// carrying a jsonjs or encoding/json value, json.NewEncoder built on
// platform.Stdout, or either through a name the enclosing declaration
// assigned from platform.Stdout.
// A JSON line assembled in another function and printed as a plain string
// (the status line, the spawn line cmdRun re-emits) is outside the reach of
// any source check; the writer tests and the command tests are the proof
// for those shapes. Non-result stdout — a screen dump, a help line, a
// warning — never carries a JSON producer at the write site and stays
// silent.
type formatWriterSite struct {
	file, function, form string
	line                 int
}

type formatWriterException struct {
	file, function, reason string
}

// The one existing exception, keyed by file and function like the test
// environment boundary: a direct JSON stdout write that no live line
// reaches. A stale entry fails the test, so deleting the site without
// deleting its entry cannot pass.
var formatWriterExceptions = []formatWriterException{
	{"internal/wait/wait.go", "jsonLine", "Dead legacy helper, unreachable: no caller reaches it. Every jsonLine reference in the package sits inside waitForWithGuardOrigin, after the writer-bound closure that shadows the package-level name for them, and no other file in package wait references it; every live wait JSON line goes through waitWriter. Deleting the helper must delete this entry."},
}

// formatWriterImports are the packages the boundary reads: the sanctioned
// stdout, the JSON line producer, the standard encoder and the print
// helpers. A dot import of any of them fails the test instead of guessing.
const (
	formatPlatformImport = "github.com/djalmajr/soho/internal/platform"
	formatJSONjsImport   = "github.com/djalmajr/soho/internal/jsonjs"
	formatJSONImport     = "encoding/json"
	formatFmtImport      = "fmt"
)

type formatWriterPkg struct {
	name string
}

func formatWriterImportNames(file *ast.File) (formatWriterPkg, formatWriterPkg, formatWriterPkg, formatWriterPkg, error) {
	var platform, jsonjsPkg, jsonPkg, fmtPkg formatWriterPkg
	for _, imp := range file.Imports {
		path, err := strconv.Unquote(imp.Path.Value)
		if err != nil {
			return platform, jsonjsPkg, jsonPkg, fmtPkg, err
		}
		if imp.Name != nil && imp.Name.Name == "." {
			return platform, jsonjsPkg, jsonPkg, fmtPkg, fmt.Errorf("dot import of %s: the boundary does not resolve dot-imported names", path)
		}
		name := ""
		switch path {
		case formatPlatformImport, formatJSONjsImport, formatJSONImport, formatFmtImport:
		default:
			continue
		}
		if imp.Name != nil {
			if imp.Name.Name == "_" {
				continue
			}
			name = imp.Name.Name
		} else {
			name = path[strings.LastIndex(path, "/")+1:]
		}
		pkg := formatWriterPkg{name: name}
		switch path {
		case formatPlatformImport:
			platform = pkg
		case formatJSONjsImport:
			jsonjsPkg = pkg
		case formatJSONImport:
			jsonPkg = pkg
		case formatFmtImport:
			fmtPkg = pkg
		}
	}
	return platform, jsonjsPkg, jsonPkg, fmtPkg, nil
}

// formatWriterSourcePath reports whether the file-relative path is a
// production file of one of the three command packages: the package files of
// internal/spawn and internal/wait (a subdirectory is another package) and
// the dispatch files of internal/cli. Test files are never the subject: the
// boundary is about production output.
func formatWriterSourcePath(rel string) bool {
	if !strings.HasSuffix(rel, ".go") || strings.HasSuffix(rel, "_test.go") {
		return false
	}
	for _, dir := range []string{"internal/spawn/", "internal/wait/"} {
		if strings.HasPrefix(rel, dir) {
			return !strings.Contains(rel[len(dir):], "/")
		}
	}
	if strings.HasPrefix(rel, "internal/cli/") {
		base := rel[len("internal/cli/"):]
		ok, err := filepath.Match("dispatch*.go", base)
		return err == nil && ok
	}
	return false
}

// formatWriterFiles are the three writers: the single owners of the stdout
// JSON of their command, excluded from the boundary by design.
var formatWriterFiles = map[string]bool{
	"internal/spawn/output.go":        true,
	"internal/cli/dispatch_output.go": true,
	"internal/wait/output.go":         true,
}

// formatWriterSites finds the direct JSON stdout write sites of one file.
// The parser's object links distinguish an imported package name from a
// locally declared one, so a shadowed name never counts.
func formatWriterSites(rel string, src []byte) ([]formatWriterSite, error) {
	fset := token.NewFileSet()
	file, err := parser.ParseFile(fset, rel, src, 0)
	if err != nil {
		return nil, err
	}
	platform, jsonjsPkg, jsonPkg, fmtPkg, err := formatWriterImportNames(file)
	if err != nil {
		return nil, err
	}
	var sites []formatWriterSite
	for _, decl := range file.Decls {
		function := "<package-level>"
		if fn, ok := decl.(*ast.FuncDecl); ok {
			function = fn.Name.Name
		}
		members := map[*ast.Ident]bool{}
		collectFormatWriterMembers(decl, members)
		// A name this declaration assigned from platform.Stdout writes
		// through it: a capture or a hand-off, and a JSON write through the
		// alias is a JSON write to stdout.
		aliases := map[string]bool{}
		collectFormatWriterAliases(decl, platform, members, aliases)
		// A name this declaration assigned from a JSON producer carries a
		// JSON value to the write that prints it a statement later.
		jsonNames := map[string]string{}
		collectFormatWriterJSONNames(decl, jsonjsPkg, jsonPkg, members, jsonNames)
		ast.Inspect(decl, func(n ast.Node) bool {
			call, ok := n.(*ast.CallExpr)
			if !ok {
				return true
			}
			if form := formatWriterCallForm(call, platform, jsonjsPkg, jsonPkg, fmtPkg, aliases, jsonNames, members); form != "" {
				sites = append(sites, formatWriterSite{rel, function, form, fset.Position(call.Pos()).Line})
			}
			return true
		})
	}
	return sites, nil
}

// collectFormatWriterMembers marks the names a declaration introduces
// itself — a parameter or a field — which never refer to an imported
// package. Declared variables are left to the parser's object links, the
// same mechanism the test environment boundary uses, and an assignment's
// left-hand side must stay unmarked: it is the alias the boundary follows.
func collectFormatWriterMembers(decl ast.Decl, members map[*ast.Ident]bool) {
	ast.Inspect(decl, func(n ast.Node) bool {
		switch n := n.(type) {
		case *ast.Field:
			for _, name := range n.Names {
				members[name] = true
			}
		case *ast.CompositeLit:
			if _, isMap := n.Type.(*ast.MapType); isMap {
				break
			}
			for _, elt := range n.Elts {
				if kv, ok := elt.(*ast.KeyValueExpr); ok {
					if key, ok := kv.Key.(*ast.Ident); ok {
						members[key] = true
					}
				}
			}
		}
		return true
	})
}

func collectFormatWriterAliases(decl ast.Decl, platform formatWriterPkg, members map[*ast.Ident]bool, aliases map[string]bool) {
	ast.Inspect(decl, func(n ast.Node) bool {
		assign, ok := n.(*ast.AssignStmt)
		if !ok || len(assign.Lhs) != 1 || len(assign.Rhs) != 1 {
			return true
		}
		id, ok := assign.Lhs[0].(*ast.Ident)
		if !ok || members[id] {
			return true
		}
		if isPlatformStdout(assign.Rhs[0], platform, members) {
			aliases[id.Name] = true
		}
		return true
	})
}

// collectFormatWriterJSONNames records the names a declaration assigned
// from a JSON producer (the first left-hand name, so data, err :=
// json.Marshal(o) records data), with the producer's form.
func collectFormatWriterJSONNames(decl ast.Decl, jsonjsPkg, jsonPkg formatWriterPkg, members map[*ast.Ident]bool, names map[string]string) {
	record := func(lhs ast.Expr, rhs []ast.Expr) {
		id, ok := lhs.(*ast.Ident)
		if !ok || members[id] || id.Name == "_" || len(rhs) != 1 {
			return
		}
		if form := formatWriterJSON(rhs[0], jsonjsPkg, jsonPkg, nil, members); form != "" {
			names[id.Name] = form
		}
	}
	ast.Inspect(decl, func(n ast.Node) bool {
		switch n := n.(type) {
		case *ast.AssignStmt:
			if len(n.Lhs) > 0 {
				record(n.Lhs[0], n.Rhs)
			}
		case *ast.ValueSpec:
			if len(n.Names) > 0 {
				record(n.Names[0], n.Values)
			}
		}
		return true
	})
}

// isPkgIdent reports whether the node is a reference to the imported
// package name: an identifier the parser did not resolve locally, carrying
// the package's local name and not shadowed by the declaration.
func isPkgIdent(n ast.Node, pkg formatWriterPkg, members map[*ast.Ident]bool) bool {
	id, ok := n.(*ast.Ident)
	if !ok || pkg.name == "" {
		return false
	}
	return id.Obj == nil && !members[id] && id.Name == pkg.name
}

// isPlatformStdout reports whether the node is a reference to
// platform.Stdout itself.
func isPlatformStdout(n ast.Node, platform formatWriterPkg, members map[*ast.Ident]bool) bool {
	sel, ok := n.(*ast.SelectorExpr)
	if !ok || sel.Sel.Name != "Stdout" {
		return false
	}
	return isPkgIdent(sel.X, platform, members)
}

// isStdoutArg reports whether the node is platform.Stdout or a name the
// declaration assigned from it.
func isStdoutArg(n ast.Node, platform formatWriterPkg, aliases map[string]bool, members map[*ast.Ident]bool) bool {
	if isPlatformStdout(n, platform, members) {
		return true
	}
	if id, ok := n.(*ast.Ident); ok {
		return aliases[id.Name] && !members[id]
	}
	return false
}

// formatWriterJSON reports the JSON producer inside the expression: any
// jsonjs call (the line producer of this repository) or an encoding/json
// encoder or marshal. An empty string means no JSON producer sits in the
// expression.
func formatWriterJSON(n ast.Node, jsonjsPkg, jsonPkg formatWriterPkg, jsonNames map[string]string, members map[*ast.Ident]bool) string {
	form := ""
	ast.Inspect(n, func(node ast.Node) bool {
		if form != "" {
			return false
		}
		if id, ok := node.(*ast.Ident); ok && !members[id] && jsonNames[id.Name] != "" {
			form = jsonNames[id.Name]
			return false
		}
		call, ok := node.(*ast.CallExpr)
		if !ok {
			return true
		}
		sel, ok := call.Fun.(*ast.SelectorExpr)
		if !ok {
			return true
		}
		if isPkgIdent(sel.X, jsonjsPkg, members) {
			form = "jsonjs"
			return false
		}
		if isPkgIdent(sel.X, jsonPkg, members) {
			switch sel.Sel.Name {
			case "Marshal", "MarshalIndent", "NewEncoder":
				form = "encoding/json"
				return false
			}
		}
		return true
	})
	return form
}

// formatWriterCallForm classifies one call: empty when the call is not a
// direct JSON stdout write.
func formatWriterCallForm(call *ast.CallExpr, platform, jsonjsPkg, jsonPkg, fmtPkg formatWriterPkg, aliases map[string]bool, jsonNames map[string]string, members map[*ast.Ident]bool) string {
	sel, isSel := call.Fun.(*ast.SelectorExpr)
	// json.NewEncoder(platform.Stdout): the encoder built on stdout is the
	// write, wherever Encode is called.
	if isSel && sel.Sel.Name == "NewEncoder" && isPkgIdent(sel.X, jsonPkg, members) {
		if len(call.Args) == 1 && isStdoutArg(call.Args[0], platform, aliases, members) {
			return "json encoder on stdout"
		}
		return ""
	}
	if !isSel {
		return ""
	}
	// A method call on stdout: platform.Stdout.Write(...) or an alias of it.
	if isPlatformStdout(sel.X, platform, members) || (isStdoutArg(sel.X, platform, aliases, members)) {
		for _, arg := range call.Args {
			if form := formatWriterJSON(arg, jsonjsPkg, jsonPkg, jsonNames, members); form != "" {
				return "stdout." + sel.Sel.Name + " with " + form
			}
		}
		return ""
	}
	// fmt.Print*(...) writes to the process stdout (soh769d review F1).
	if strings.HasPrefix(sel.Sel.Name, "Print") && isPkgIdent(sel.X, fmtPkg, members) {
		for _, arg := range call.Args {
			if form := formatWriterJSON(arg, jsonjsPkg, jsonPkg, jsonNames, members); form != "" {
				return sel.Sel.Name + " with " + form
			}
		}
		return ""
	}
	// fmt.Fprint*(platform.Stdout, ...): the first argument is the writer.
	if strings.HasPrefix(sel.Sel.Name, "Fprint") && isPkgIdent(sel.X, fmtPkg, members) {
		if len(call.Args) == 0 || !isStdoutArg(call.Args[0], platform, aliases, members) {
			return ""
		}
		for _, arg := range call.Args[1:] {
			if form := formatWriterJSON(arg, jsonjsPkg, jsonPkg, jsonNames, members); form != "" {
				return sel.Sel.Name + " to stdout with " + form
			}
		}
	}
	return ""
}

func formatWriterViolations(sites []formatWriterSite, exceptions []formatWriterException) []string {
	matched := make([]bool, len(exceptions))
	var violations []string
	keys := map[string]bool{}
	for _, site := range exceptions {
		key := site.file + "/" + site.function
		if strings.TrimSpace(site.reason) == "" {
			violations = append(violations, "empty exception reason: "+key)
		}
		if keys[key] {
			violations = append(violations, "duplicate exception: "+key)
		}
		keys[key] = true
	}
	for _, site := range sites {
		allowed := false
		for i, exc := range exceptions {
			if exc.file == site.file && exc.function == site.function && strings.TrimSpace(exc.reason) != "" {
				matched[i], allowed = true, true
			}
		}
		if !allowed {
			violations = append(violations, fmt.Sprintf("%s:%d in %s: %s direct to stdout outside the format writers", site.file, site.line, site.function, site.form))
		}
	}
	for i, exc := range exceptions {
		if !matched[i] {
			violations = append(violations, fmt.Sprintf("stale format-writer allowlist entry: %s / %s", exc.file, exc.function))
		}
	}
	return violations
}

func TestSoh769FormatWriterBoundary(t *testing.T) {
	root := moduleRoot(t)
	var sites []formatWriterSite
	count := 0
	err := filepath.WalkDir(root, func(path string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if d.IsDir() {
			if path != root && (d.Name() == "vendor" || d.Name() == "testdata" || strings.HasPrefix(d.Name(), ".")) {
				return filepath.SkipDir
			}
			return nil
		}
		rel, err := filepath.Rel(root, path)
		if err != nil {
			return err
		}
		rel = filepath.ToSlash(rel)
		if !formatWriterSourcePath(rel) || formatWriterFiles[rel] {
			return nil
		}
		src, err := os.ReadFile(path)
		if err != nil {
			return err
		}
		found, err := formatWriterSites(rel, src)
		if err != nil {
			return err
		}
		sites = append(sites, found...)
		count++
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	for _, violation := range formatWriterViolations(sites, formatWriterExceptions) {
		t.Error(violation)
	}
	t.Logf("checked %d production files, %d direct JSON stdout write sites", count, len(sites))
}

func TestSoh769FormatWriterChecker(t *testing.T) {
	const imports = "package p\nimport (\n\t\"encoding/json\"\n\t\"fmt\"\n\t\"os\"\n\t\"github.com/djalmajr/soho/internal/jsonjs\"\n\t\"github.com/djalmajr/soho/internal/platform\"\n)\n"
	for _, tc := range []struct {
		name, src      string
		count          int
		function, form string
	}{
		{"write method with jsonjs", imports + "func f(o *jsonjs.Object) {\n\tplatform.Stdout.Write([]byte(jsonjs.Stringify(o)))\n}", 1, "f", "stdout.Write with jsonjs"},
		{"Fprintln with jsonjs", imports + "func f(o *jsonjs.Object) {\n\tfmt.Fprintln(platform.Stdout, jsonjs.Stringify(o))\n}", 1, "f", "Fprintln to stdout with jsonjs"},
		{"encoder on stdout", imports + "func f(o any) {\n\tjson.NewEncoder(platform.Stdout).Encode(o)\n}", 1, "f", "json encoder on stdout"},
		{"aliased stdout", imports + "func f(o *jsonjs.Object) {\n\tout := platform.Stdout\n\tfmt.Fprintln(out, jsonjs.Stringify(o))\n}", 1, "f", "Fprintln to stdout with jsonjs"},
		{"aliased write method", imports + "func f(o *jsonjs.Object) {\n\tout := platform.Stdout\n\tout.Write([]byte(jsonjs.Stringify(o)))\n}", 1, "f", "stdout.Write with jsonjs"},
		{"json marshal in write", imports + "func f(o any) {\n\tdata, err := json.Marshal(o)\n\tif err == nil {\n\t\tfmt.Fprintln(platform.Stdout, string(data))\n\t}\n}", 1, "f", "Fprintln to stdout with encoding/json"},
		{"jsonjs line in a name", imports + "func f(o *jsonjs.Object) {\n\tline := jsonjs.Stringify(o)\n\tfmt.Fprintln(platform.Stdout, line)\n}", 1, "f", "Fprintln to stdout with jsonjs"},
		{"var line from jsonjs", imports + "func f(o *jsonjs.Object) {\n\tvar line = jsonjs.Stringify(o)\n\tplatform.Stdout.Write([]byte(line))\n}", 1, "f", "stdout.Write with jsonjs"},
		{"Println with jsonjs", imports + "func f(o *jsonjs.Object) {\n\tfmt.Println(jsonjs.Stringify(o))\n}", 1, "f", "Println with jsonjs"},
		{"Println of a plain name", imports + "func f(line string) {\n\tfmt.Println(line)\n}", 0, "", ""},
		{"jsonjs name to stderr", imports + "func f(o *jsonjs.Object) {\n\tline := jsonjs.Stringify(o)\n\tfmt.Fprintln(platform.Stderr, line)\n}", 0, "", ""},
		{"plain screen text", imports + "func f(screen string) {\n\tfmt.Fprint(platform.Stdout, screen)\n}", 0, "", ""},
		{"JSON to stderr", imports + "func f(o *jsonjs.Object) {\n\tfmt.Fprintln(platform.Stderr, jsonjs.Stringify(o))\n}", 0, "", ""},
		{"marshal to a file", imports + "func f(o any, p string) {\n\tdata, err := json.Marshal(o)\n\tif err == nil {\n\t\tos.WriteFile(p, data, 0o600)\n\t}\n}", 0, "", ""},
		{"stringify returned", imports + "func f(o *jsonjs.Object) string {\n\treturn jsonjs.Stringify(o)\n}", 0, "", ""},
		{"capture and restore", imports + "func f() {\n\told := platform.Stdout\n\tvar buf strings.Builder\n\tplatform.Stdout = &buf\n\tfmt.Fprintln(buf, \"text\")\n\tplatform.Stdout = old\n}", 0, "", ""},
		{"writer call", imports + "func f(w struct{ line func(*jsonjs.Object) }, o *jsonjs.Object) {\n\tw.line(o)\n}", 0, "", ""},
		{"package level", imports + "var line = jsonjs.Stringify", 0, "", ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			sites, err := formatWriterSites("fixture.go", []byte(tc.src))
			if err != nil {
				t.Fatal(err)
			}
			if len(sites) != tc.count {
				t.Fatalf("sites=%+v, want %d", sites, tc.count)
			}
			if tc.count == 0 {
				return
			}
			if sites[0].function != tc.function || sites[0].form != tc.form {
				t.Fatalf("site=%+v, want function %q form %q", sites[0], tc.function, tc.form)
			}
			if failures := formatWriterViolations(sites, nil); len(failures) != tc.count {
				t.Fatalf("unclassified sites accepted: %v", failures)
			}
			site := formatWriterException{sites[0].file, tc.function, "controlled source fixture"}
			if failures := formatWriterViolations(sites, []formatWriterException{site}); len(failures) != 0 {
				t.Fatal(failures)
			}
			site.function = "removedFunction"
			failures := strings.Join(formatWriterViolations(sites, []formatWriterException{site}), "\n")
			if !strings.Contains(failures, sites[0].file+":") || !strings.Contains(failures, "stale format-writer allowlist entry") {
				t.Fatal(failures)
			}
		})
	}
	for _, path := range []string{"internal/spawn/spawn.go", "internal/wait/wait.go", "internal/cli/dispatch.go", "internal/cli/dispatch_history.go"} {
		if !formatWriterSourcePath(path) {
			t.Errorf("source omitted: %s", path)
		}
	}
	for _, path := range []string{"internal/spawn/spawn_test.go", "internal/spawn/codexhooks/hooks.go", "internal/wait/wake.go.bak", "internal/cli/wait.go", "internal/cli/usage.go", "cmd/soho/main.go"} {
		if formatWriterSourcePath(path) {
			t.Errorf("source included: %s", path)
		}
	}
	for _, path := range []string{"internal/spawn/output.go", "internal/cli/dispatch_output.go", "internal/wait/output.go"} {
		if !formatWriterFiles[path] {
			t.Errorf("writer file not excluded: %s", path)
		}
	}
	for _, reason := range []string{"", " "} {
		violations := formatWriterViolations(nil, []formatWriterException{{"removed.go", "missing", reason}})
		if len(violations) != 2 {
			t.Fatalf("empty/stale exception accepted: %v", violations)
		}
	}
	dupSites := []formatWriterSite{{"a.go", "f", "stdout.Write with jsonjs", 3}}
	dup := formatWriterViolations(dupSites, []formatWriterException{{"a.go", "f", "one"}, {"a.go", "f", "two"}})
	if len(dup) != 1 || !strings.Contains(strings.Join(dup, "\n"), "duplicate exception") {
		t.Fatalf("duplicate exception accepted: %v", dup)
	}
	if _, err := formatWriterSites("fixture.go", []byte("package p\nimport . \"github.com/djalmajr/soho/internal/jsonjs\"\nfunc f() {}\n")); err == nil {
		t.Fatal("dot import accepted")
	}
}
