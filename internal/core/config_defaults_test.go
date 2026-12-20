package core

import (
	"go/ast"
	"go/parser"
	"go/token"
	"io/fs"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
)

// TestConsumerDefaultsMatchTheConsumerReads pins the SOH-844 defaults table
// to the fallback every consumer passes when it reads the key (review F1): it
// parses the production sources under internal/ and finds each
// Cfg(<ctx>, "<key>", "<fallback>", <env>) call for a table key, so a
// consumer whose literal changes (or a new consumer with another literal)
// fails here without anyone updating a copied list. Every table key but
// review_reach (read through ctx.Entries, absent = on; pinned by its own
// tests in internal/wait) must have at least one such call.
func TestConsumerDefaultsMatchTheConsumerReads(t *testing.T) {
	root := filepath.Join("..")
	fset := token.NewFileSet()
	seen := map[string]int{}
	err := filepath.WalkDir(root, func(path string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if d.IsDir() || !strings.HasSuffix(path, ".go") || strings.HasSuffix(path, "_test.go") {
			return nil
		}
		file, err := parser.ParseFile(fset, path, nil, 0)
		if err != nil {
			return err
		}
		ast.Inspect(file, func(n ast.Node) bool {
			call, ok := n.(*ast.CallExpr)
			if !ok || len(call.Args) != 4 {
				return true
			}
			switch fn := call.Fun.(type) {
			case *ast.Ident:
				if fn.Name != "Cfg" {
					return true
				}
			case *ast.SelectorExpr:
				if fn.Sel.Name != "Cfg" {
					return true
				}
			default:
				return true
			}
			keyLit, ok1 := call.Args[1].(*ast.BasicLit)
			defLit, ok2 := call.Args[2].(*ast.BasicLit)
			if !ok1 || !ok2 || keyLit.Kind != token.STRING || defLit.Kind != token.STRING {
				return true
			}
			key, _ := strconv.Unquote(keyLit.Value)
			fallback, _ := strconv.Unquote(defLit.Value)
			def, inTable := ConfigDefaultFor(key)
			if !inTable {
				return true
			}
			seen[key]++
			if fallback != def {
				t.Errorf("%s: consumer reads %s with fallback %q, the table says %q", fset.Position(call.Pos()), key, fallback, def)
			}
			return true
		})
		return nil
	})
	if err != nil {
		t.Fatalf("walk: %v", err)
	}
	for _, key := range []string{"update_check", "reuse_workers", "multi_role", "auto_approve", "test_strength"} {
		if seen[key] == 0 {
			t.Errorf("%s: no Cfg consumer found under internal/; the scan no longer sees its reads", key)
		}
	}
}

// TestConfigDefaultForUnknownKeys pins the table's boundary: a key outside
// it is not in the table, so `config get` leaves it to the listing's VALUE
// column and the table never shadows a layer that sets the key.
func TestConfigDefaultForUnknownKeys(t *testing.T) {
	for _, key := range []string{"layout", "max_workers", "state_dir", "approvals", "nope"} {
		if def, ok := ConfigDefaultFor(key); ok {
			t.Errorf("ConfigDefaultFor(%q) = (%q, true), want the key outside the table", key, def)
		}
	}
}
