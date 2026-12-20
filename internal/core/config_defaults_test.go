package core

import (
	"fmt"
	"go/ast"
	"go/parser"
	"go/token"
	"io/fs"
	"path/filepath"
	"strconv"
	"strings"
	"testing"

	"github.com/djalmajr/soho/internal/platform"
)

// TestConsumerDefaultsMatchTheConsumerReads keeps the production-read and
// wrapper pins. Direct Cfg/core.Cfg literal fallbacks are covered by
// TestConsumerDefaultsRejectLiteralCfgFallbacks; CfgDefault calls and wrapper
// calls still prove that every table key has a consumer.
func TestConsumerDefaultsMatchTheConsumerReads(t *testing.T) {
	seen := map[string]int{}
	walkConsumerConfigCallsForTest(t, func(fset *token.FileSet, call *ast.CallExpr) {
		if isConsumerCfgDefaultCallForTest(call) {
			if len(call.Args) > 1 {
				if keyLit, ok := call.Args[1].(*ast.BasicLit); ok && keyLit.Kind == token.STRING {
					key, _ := strconv.Unquote(keyLit.Value)
					if _, inTable := ConfigDefaultFor(key); inTable {
						seen[key]++
					}
				}
			}
			return
		}
		if isConsumerCfgCallForTest(call) {
			return
		}
		for i := 0; i+1 < len(call.Args); i++ {
			keyLit, keyOK := call.Args[i].(*ast.BasicLit)
			fallbackLit, fallbackOK := call.Args[i+1].(*ast.BasicLit)
			if !keyOK || !fallbackOK || keyLit.Kind != token.STRING || fallbackLit.Kind != token.STRING {
				continue
			}
			key, _ := strconv.Unquote(keyLit.Value)
			fallback, _ := strconv.Unquote(fallbackLit.Value)
			def, inTable := ConfigDefaultFor(key)
			if !inTable {
				continue
			}
			seen[key]++
			if fallback != def {
				t.Errorf("%s: a wrapper passes %s with fallback %q, the table says %q", fset.Position(call.Pos()), key, fallback, def)
			}
		}
	})
	for _, key := range []string{"update_check", "reuse_workers", "multi_role", "auto_approve", "test_strength", "regrid", "trust_cwd", "lanes", "layout", "brief_lint", "panes", "hooks_review"} {
		if seen[key] == 0 {
			t.Errorf("%s: no production consumer found under internal/; the scan no longer sees its reads", key)
		}
	}
}

// TestConsumerDefaultsRejectLiteralCfgFallbacks is the production-source
// guard for the stage-2 migration: a table key read by Cfg or core.Cfg must
// use CfgDefault rather than retaining a string-literal fallback.
func TestConsumerDefaultsRejectLiteralCfgFallbacks(t *testing.T) {
	walkConsumerConfigCallsForTest(t, func(fset *token.FileSet, call *ast.CallExpr) {
		if !isConsumerCfgCallForTest(call) {
			return
		}
		for i := 0; i+1 < len(call.Args); i++ {
			keyLit, keyOK := call.Args[i].(*ast.BasicLit)
			fallbackLit, fallbackOK := call.Args[i+1].(*ast.BasicLit)
			if !keyOK || !fallbackOK || keyLit.Kind != token.STRING || fallbackLit.Kind != token.STRING {
				continue
			}
			key, _ := strconv.Unquote(keyLit.Value)
			fallback, _ := strconv.Unquote(fallbackLit.Value)
			if _, inTable := ConfigDefaultFor(key); !inTable {
				continue
			}
			t.Errorf("%s: Cfg passes table key %q with literal fallback %q; use CfgDefault", fset.Position(call.Pos()), key, fallback)
		}
	})
}

func walkConsumerConfigCallsForTest(t *testing.T, visit func(*token.FileSet, *ast.CallExpr)) {
	t.Helper()
	root := filepath.Join("..")
	fset := token.NewFileSet()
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
			if call, ok := n.(*ast.CallExpr); ok {
				visit(fset, call)
			}
			return true
		})
		return nil
	})
	if err != nil {
		t.Fatalf("walk: %v", err)
	}
}

func isConsumerCfgCallForTest(call *ast.CallExpr) bool {
	switch fun := call.Fun.(type) {
	case *ast.Ident:
		return fun.Name == "Cfg"
	case *ast.SelectorExpr:
		pkg, ok := fun.X.(*ast.Ident)
		return ok && pkg.Name == "core" && fun.Sel.Name == "Cfg"
	default:
		return false
	}
}

func isConsumerCfgDefaultCallForTest(call *ast.CallExpr) bool {
	switch fun := call.Fun.(type) {
	case *ast.Ident:
		return fun.Name == "CfgDefault"
	case *ast.SelectorExpr:
		pkg, ok := fun.X.(*ast.Ident)
		return ok && pkg.Name == "core" && fun.Sel.Name == "CfgDefault"
	default:
		return false
	}
}

func TestCfgDefaultUsesTableFallbacks(t *testing.T) {
	for _, tc := range []struct {
		key  string
		want string
	}{
		{"update_check", "on"},
		{"reuse_workers", "on"},
		{"multi_role", "on"},
		{"review_reach", "on"},
		{"auto_approve", "off"},
		{"test_strength", "on"},
		{"regrid", "on"},
		{"trust_cwd", "on"},
		{"lanes", "on"},
		{"layout", "split"},
		{"brief_lint", "warn"},
		{"panes", "4"},
		{"hooks_review", "trust"},
	} {
		t.Run(tc.key, func(t *testing.T) {
			if got := CfgDefault(&Config{}, tc.key, platform.Env{}); got != tc.want {
				t.Fatalf("CfgDefault(%q) = %q, want table fallback %q", tc.key, got, tc.want)
			}
		})
	}
}

func TestCfgDefaultPrefersLayerValues(t *testing.T) {
	env := platform.Env{"SOHO_LAYOUT": "tab"}
	if got := CfgDefault(&Config{}, "layout", env); got != "tab" {
		t.Fatalf("environment layer = %q, want tab", got)
	}
	ctx := &Config{Entries: map[string]ConfigEntry{"layout": {Value: "columns"}}}
	if got := CfgDefault(ctx, "layout", platform.Env{}); got != "columns" {
		t.Fatalf("file layer = %q, want columns", got)
	}
}

func TestCfgDefaultPanicsForUnknownKey(t *testing.T) {
	const key = "not_in_consumer_config_defaults"
	defer func() {
		got := recover()
		if got == nil {
			t.Fatalf("CfgDefault(%q) did not panic", key)
		}
		if !strings.Contains(fmt.Sprint(got), key) {
			t.Fatalf("panic = %q, want key %q in the message", fmt.Sprint(got), key)
		}
	}()
	CfgDefault(&Config{}, key, platform.Env{})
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
