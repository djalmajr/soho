package archtest

// The Tear boundary (SOH-823): tear/ is test-only infrastructure, and
// nothing under the module's tear/ tree may be linked into the product.
// This gate reads the real dependency data through go list — never a
// hard-coded package count — and fails when either holds:
//
//  1. any package of ./cmd/soho's dependency closure (go list -e -deps
//     ./cmd/soho) sits under the module's tear/ tree, or
//  2. any non-test package outside tear/ imports a tear/ package (the
//     Imports field — non-test imports only — of go list -e -json ./...).
//
// The scan is only trustworthy when its data is (review F1, vacuous
// gate), so the gate also refuses the data itself: a non-zero strict
// go list exit, a package Error or DepsErrors, a module path that is
// not the module's own (read from go list -m -json, cross-checked
// against go.mod, with every in-tree package under it), an empty
// listing, and product source go/parser cannot parse (go list extracts
// imports leniently and stays silent on syntax errors, so the listed
// GoFiles are parsed here — a package that does not parse has no real
// closure data to scan).
//
// A _test.go file outside tear/ importing a tear/ package is allowed:
// test-only imports never enter the product binary (go list -deps
// excludes them), and the fields that carry them (TestImports,
// XTestImports) are not checked.
import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"go/parser"
	"go/token"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

// goListPackage is the subset of go list -json fields the boundary gate
// needs: the import path, the package directory, the non-test imports,
// the non-test Go files, and the load errors.
type goListPackage struct {
	ImportPath string   `json:"ImportPath"`
	Dir        string   `json:"Dir"`
	GoFiles    []string `json:"GoFiles"`
	Imports    []string `json:"Imports"`
	Error      *struct {
		Err string `json:"Err"`
	} `json:"Error"`
	DepsErrors []struct {
		Err string `json:"Err"`
	} `json:"DepsErrors"`
}

// loadErrors returns the package's Error and DepsErrors as readable
// lines, one per error.
func (p goListPackage) loadErrors() []string {
	var out []string
	if p.Error != nil && p.Error.Err != "" {
		out = append(out, p.ImportPath+": "+p.Error.Err)
	}
	for _, de := range p.DepsErrors {
		out = append(out, p.ImportPath+" (deps): "+de.Err)
	}
	return out
}

// goList runs the go command in root and returns its stdout, failing
// the test with the command's stderr when go exits non-zero.
func goList(t *testing.T, root string, args ...string) []byte {
	t.Helper()
	cmd := exec.Command("go", args...)
	cmd.Dir = root
	var stdout, stderr bytes.Buffer
	cmd.Stdout = &stdout
	cmd.Stderr = &stderr
	if err := cmd.Run(); err != nil {
		t.Fatalf("go %s: %v: %s", strings.Join(args, " "), err, strings.TrimSpace(stderr.String()))
	}
	return stdout.Bytes()
}

// goListStrict runs go without -e: a package load error exits non-zero.
func goListStrict(t *testing.T, root string, args ...string) {
	t.Helper()
	cmd := exec.Command("go", args...)
	cmd.Dir = root
	var stderr bytes.Buffer
	cmd.Stderr = &stderr
	if err := cmd.Run(); err != nil {
		t.Fatalf("strict go %s (a load error must exit non-zero): %v: %s", strings.Join(args, " "), err, strings.TrimSpace(stderr.String()))
	}
}

// decodeGoList decodes a go list -json stream (one JSON object per
// package, no surrounding array) and fails the test on a decode error.
func decodeGoList(t *testing.T, data []byte) []goListPackage {
	t.Helper()
	var packages []goListPackage
	dec := json.NewDecoder(bytes.NewReader(data))
	for {
		var p goListPackage
		if err := dec.Decode(&p); err != nil {
			if errors.Is(err, io.EOF) {
				return packages
			}
			t.Fatalf("decode go list output: %v", err)
		}
		packages = append(packages, p)
	}
}

// underDir reports whether dir is parent itself or a descendant of it.
// isTearImport reports whether the import path is the module's tear
// package itself or one under it: both the root `<module>/tear` and its
// descendants are test-only, while a sibling such as `<module>/tearx` is not.
func isTearImport(modulePath, imp string) bool {
	root := modulePath + "/tear"
	return imp == root || strings.HasPrefix(imp, root+"/")
}

// TestIsTearImport pins the boundary predicate both gates use: the root
// tear package and its descendants are tear, a sibling with the same
// prefix and other module paths are not.
func TestIsTearImport(t *testing.T) {
	const mod = "example.com/m"
	cases := []struct {
		imp  string
		want bool
	}{
		{"example.com/m/tear", true},
		{"example.com/m/tear/host", true},
		{"example.com/m/tear/host/fakehc", true},
		{"example.com/m/tearx", false},
		{"example.com/m/internal/tear", false},
		{"example.com/m", false},
		{"other.com/m/tear", false},
	}
	for _, c := range cases {
		if got := isTearImport(mod, c.imp); got != c.want {
			t.Errorf("isTearImport(%q, %q) = %v, want %v", mod, c.imp, got, c.want)
		}
	}
}

func underDir(dir, parent string) bool {
	rel, err := filepath.Rel(parent, dir)
	if err != nil {
		return false
	}
	return rel == "." || (rel != ".." && !strings.HasPrefix(rel, ".."+string(filepath.Separator)))
}

func TestTearBoundary(t *testing.T) {
	root := moduleRoot(t)

	// The module's own path, read from the module, not a constant
	// (risk marker [identity]): go list -m -json, cross-checked against
	// the module directive in go.mod.
	modulePath := strings.TrimSpace(string(goList(t, root, "list", "-m", "-f", "{{.Path}}")))
	if modulePath == "" {
		t.Fatal("go list -m printed no module path")
	}
	goMod, err := os.ReadFile(filepath.Join(root, "go.mod"))
	if err != nil {
		t.Fatalf("read go.mod: %v", err)
	}
	goModPath := ""
	for _, line := range strings.Split(string(goMod), "\n") {
		if rest, ok := strings.CutPrefix(strings.TrimSpace(line), "module "); ok {
			goModPath = strings.TrimSpace(rest)
			break
		}
	}
	if goModPath == "" || goModPath != modulePath {
		t.Fatalf("go.mod module %q and go list -m %q disagree or are empty", goModPath, modulePath)
	}
	tearDir := filepath.Join(root, "tear")

	// The two scans, once each: the product closure and the whole module.
	closure := decodeGoList(t, goList(t, root, "list", "-e", "-deps", "-json", "./cmd/soho"))
	modulePkgs := decodeGoList(t, goList(t, root, "list", "-e", "-json", "./..."))

	// moduleLocal reports whether the package lives in the module tree
	// (stdlib and phantom entries do not); isTear whether it is under the
	// module's tear/ tree.
	moduleLocal := func(p goListPackage) bool {
		return p.Dir != "" && underDir(p.Dir, root)
	}
	isTear := func(p goListPackage) bool {
		return isTearImport(modulePath, p.ImportPath) || (p.Dir != "" && underDir(p.Dir, tearDir))
	}

	t.Run("strict_go_list_exits_zero", func(t *testing.T) {
		// Without -e, any load error (a broken product package, a wrong
		// module line whose internal imports no longer resolve) exits
		// non-zero; the gate must not swallow that.
		goListStrict(t, root, "list", "./...")
	})

	t.Run("scans_are_not_vacuous", func(t *testing.T) {
		if len(closure) == 0 {
			t.Fatal("go list -deps ./cmd/soho listed no packages: the closure scan would be vacuous")
		}
		// go list -e keeps listing stdlib and the pattern's own (empty)
		// package even when the product loads as nothing: an emptied
		// ./cmd/soho still lists 29 packages, its root among them with
		// GoFiles null and no error (go1.27.4), so a closure without a
		// single module-tree package carrying source is vacuous too.
		withSource := 0
		for _, p := range closure {
			if p.Dir != "" && underDir(p.Dir, root) && len(p.GoFiles) > 0 {
				withSource++
			}
		}
		if withSource == 0 {
			t.Fatalf("go list -deps ./cmd/soho listed %d packages, none a module-tree package with Go files: the product closure would be vacuous", len(closure))
		}
		if len(modulePkgs) == 0 {
			t.Fatal("go list ./... listed no packages: the module scan would be vacuous")
		}
	})

	t.Run("module_path_is_the_modules_own", func(t *testing.T) {
		// Every in-tree package must carry a path under the module's own
		// path: a package whose Dir is in the tree but whose ImportPath
		// is not (a renamed module line, a replace, a stale workspace)
		// means the scan and the module disagree. Stdlib entries carry
		// paths outside the module by design and are excluded by
		// moduleLocal; entries with no Dir are load errors, which the
		// scan subtests below reject.
		var violations []string
		for _, p := range append(append([]goListPackage{}, closure...), modulePkgs...) {
			if p.ImportPath == "" || !moduleLocal(p) {
				continue
			}
			if p.ImportPath != modulePath && !strings.HasPrefix(p.ImportPath, modulePath+"/") {
				violations = append(violations, fmt.Sprintf("%s (dir %s)", p.ImportPath, p.Dir))
			}
		}
		if len(violations) > 0 {
			t.Errorf("in-tree packages outside the module path %s: %s", modulePath, strings.Join(violations, "; "))
		}
	})

	t.Run("closure_scan_reports_no_load_errors", func(t *testing.T) {
		var violations []string
		for _, p := range closure {
			violations = append(violations, p.loadErrors()...)
		}
		if len(violations) > 0 {
			t.Errorf("go list -deps ./cmd/soho reports load errors (%d packages scanned): %s", len(closure), strings.Join(violations, "; "))
		}
	})

	t.Run("module_scan_reports_no_load_errors", func(t *testing.T) {
		var violations []string
		for _, p := range modulePkgs {
			violations = append(violations, p.loadErrors()...)
		}
		if len(violations) > 0 {
			t.Errorf("go list ./... reports load errors (%d packages scanned): %s", len(modulePkgs), strings.Join(violations, "; "))
		}
	})

	t.Run("product_files_parse", func(t *testing.T) {
		// go list extracts imports leniently and stays silent on syntax
		// errors, so the listed non-test Go files of every in-tree
		// package are parsed here: source that does not parse has no
		// real closure data behind it.
		scanned := 0
		var violations []string
		for _, p := range modulePkgs {
			if !moduleLocal(p) {
				continue
			}
			for _, name := range p.GoFiles {
				path := filepath.Join(p.Dir, name)
				if _, err := parser.ParseFile(token.NewFileSet(), path, nil, parser.AllErrors); err != nil {
					violations = append(violations, fmt.Sprintf("%s: %v", path, err))
				}
				scanned++
			}
		}
		if scanned == 0 {
			t.Fatal("go list ./... listed no in-tree Go files: the parse check would be vacuous")
		}
		if len(violations) > 0 {
			t.Errorf("product source that does not parse (%d files scanned): %s", scanned, strings.Join(violations, "; "))
		}
	})

	t.Run("cmd_soho_closure_excludes_tear", func(t *testing.T) {
		var violations []string
		for _, p := range closure {
			if p.ImportPath == "" {
				continue
			}
			if isTear(p) {
				violations = append(violations, p.ImportPath)
			}
		}
		if len(violations) > 0 {
			t.Errorf("tear packages in the ./cmd/soho dependency closure (%d packages scanned): %s; tear/ is test-only infrastructure and must stay out of the product binary", len(closure), strings.Join(violations, ", "))
		}
	})

	t.Run("product_packages_do_not_import_tear", func(t *testing.T) {
		scanned := 0
		var violations []string
		for _, p := range modulePkgs {
			if p.ImportPath == "" || isTear(p) {
				continue // tear's own packages may import each other
			}
			scanned++
			for _, imp := range p.Imports {
				if isTearImport(modulePath, imp) {
					violations = append(violations, fmt.Sprintf("%s imports %s", p.ImportPath, imp))
				}
			}
		}
		if scanned == 0 {
			t.Fatal("go list ./... listed no non-tear packages: the import check would be vacuous")
		}
		if len(violations) > 0 {
			t.Errorf("non-test packages outside tear/ import tear/ (%d packages scanned): %s; a _test.go import of tear/ is allowed and does not ship, a product import is not", scanned, strings.Join(violations, "; "))
		}
	})
}
