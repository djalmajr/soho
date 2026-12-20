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

// TestConsumerDefaultsMatchTheConsumerReads pins the defaults table
// to the fallback every consumer passes when it reads the key (review F1): it
// parses the production sources under internal/ and finds every call that
// passes a table key followed by a string literal (core.Cfg and any wrapper
// that forwards a fallback, such as setup's cfgEntry), so a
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
			if !ok {
				return true
			}
			// Any call that passes a table key followed by a string
			// literal is a read with a fallback (core.Cfg) or a wrapper
			// that forwards one (setup's cfgEntry): review round 2 F1.
			for i := 0; i+1 < len(call.Args); i++ {
				keyLit, ok1 := call.Args[i].(*ast.BasicLit)
				defLit, ok2 := call.Args[i+1].(*ast.BasicLit)
				if !ok1 || !ok2 || keyLit.Kind != token.STRING || defLit.Kind != token.STRING {
					continue
				}
				key, _ := strconv.Unquote(keyLit.Value)
				fallback, _ := strconv.Unquote(defLit.Value)
				def, inTable := ConfigDefaultFor(key)
				if !inTable {
					continue
				}
				seen[key]++
				if fallback != def {
					t.Errorf("%s: a call passes %s with fallback %q, the table says %q", fset.Position(call.Pos()), key, fallback, def)
				}
			}
			return true
		})
		return nil
	})
	if err != nil {
		t.Fatalf("walk: %v", err)
	}
	for _, key := range []string{"update_check", "reuse_workers", "multi_role", "auto_approve", "test_strength", "regrid", "trust_cwd", "lanes", "layout", "brief_lint", "panes", "hooks_review"} {
		if seen[key] == 0 {
			t.Errorf("%s: no Cfg consumer found under internal/; the scan no longer sees its reads", key)
		}
	}
}

// TestConfigDefaultForUnknownKeys pins the table's boundary: a key outside
// it is not in the table, so `config get` leaves it to the listing's VALUE
// column and the table never shadows a layer that sets the key.
func TestConfigDefaultForUnknownKeys(t *testing.T) {
	for _, key := range []string{"effort_pi", "config_override_warnings", "max_workers", "state_dir", "approvals", "transport", "nope"} {
		if def, ok := ConfigDefaultFor(key); ok {
			t.Errorf("ConfigDefaultFor(%q) = (%q, true), want the key outside the table", key, def)
		}
	}
}
