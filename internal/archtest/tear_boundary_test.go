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
// go list runs with -e so a bad edge arrives as data instead of an abort:
// a tear package is package main, so an import of one is not
// importable, and go list -e still lists the program package in the
// importer's closure and in its Imports — both checks below see the
// violation even when the product no longer compiles.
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
	"io"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

// goListPackage is the subset of go list -json fields the boundary gate
// needs: the import path, the package directory and the non-test imports.
type goListPackage struct {
	ImportPath string   `json:"ImportPath"`
	Dir        string   `json:"Dir"`
	Imports    []string `json:"Imports"`
}

// goList runs the go command in root and returns its stdout, failing the
// test with the command's stderr when go exits non-zero.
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
func underDir(dir, parent string) bool {
	rel, err := filepath.Rel(parent, dir)
	if err != nil {
		return false
	}
	return rel == "." || (rel != ".." && !strings.HasPrefix(rel, ".."+string(filepath.Separator)))
}

func TestTearBoundary(t *testing.T) {
	root := moduleRoot(t)
	modulePath := strings.TrimSpace(string(goList(t, root, "list", "-m", "-f", "{{.Path}}")))
	if modulePath == "" {
		t.Fatal("go list -m printed no module path")
	}
	tearPrefix := modulePath + "/tear/"
	tearDir := filepath.Join(root, "tear")

	t.Run("cmd_soho_closure_excludes_tear", func(t *testing.T) {
		packages := decodeGoList(t, goList(t, root, "list", "-e", "-deps", "-json", "./cmd/soho"))
		if len(packages) == 0 {
			t.Fatal("go list -deps ./cmd/soho listed no packages: the closure check would be vacuous")
		}
		var violations []string
		for _, p := range packages {
			if p.ImportPath == "" {
				continue
			}
			if strings.HasPrefix(p.ImportPath, tearPrefix) || (p.Dir != "" && underDir(p.Dir, tearDir)) {
				violations = append(violations, p.ImportPath)
			}
		}
		if len(violations) > 0 {
			t.Errorf("tear packages in the ./cmd/soho dependency closure (%d packages scanned): %s; tear/ is test-only infrastructure and must stay out of the product binary", len(packages), strings.Join(violations, ", "))
		}
	})

	t.Run("product_packages_do_not_import_tear", func(t *testing.T) {
		packages := decodeGoList(t, goList(t, root, "list", "-e", "-json", "./..."))
		scanned := 0
		var violations []string
		for _, p := range packages {
			if p.ImportPath == "" {
				continue
			}
			if strings.HasPrefix(p.ImportPath, tearPrefix) || (p.Dir != "" && underDir(p.Dir, tearDir)) {
				continue // tear's own packages may import each other
			}
			scanned++
			for _, imp := range p.Imports {
				if strings.HasPrefix(imp, tearPrefix) {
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
