package app

import (
	"go/ast"
	"go/parser"
	"go/token"
	"path/filepath"
	"strings"
	"testing"
)

// Nowhere in the handler is a record read for someone by narrowing a query
// or checking a loaded record by hand: that is Handle.For(principal)'s. (The
// records' API cannot at all: it is a package of its own, the framework's host/recordsapi.)
func TestTheHandlerReadsForSomeoneThroughTheGuardedRecords(t *testing.T) {
	files, err := filepath.Glob("*.go")
	if err != nil {
		t.Fatal(err)
	}
	fset := token.NewFileSet()
	for _, f := range files {
		if strings.HasSuffix(f, "_test.go") {
			continue
		}
		tree, err := parser.ParseFile(fset, f, nil, 0)
		if err != nil {
			t.Fatal(err)
		}
		ast.Inspect(tree, func(n ast.Node) bool {
			call, ok := n.(*ast.CallExpr)
			if !ok {
				return true
			}
			sel, ok := call.Fun.(*ast.SelectorExpr)
			if !ok {
				return true
			}
			switch {
			case sel.Sel.Name == "Scope" && len(call.Args) == 2:
				t.Errorf("%s: Handle.Scope(query, principal): read through Handle.For(principal)", fset.Position(call.Pos()))
			case (sel.Sel.Name == "Readable" || sel.Sel.Name == "Writable" || sel.Sel.Name == "Deletable") && len(call.Args) == 3:
				t.Errorf("%s: Registry.%s by hand: Handle.For(principal) loads, saves and deletes by it, and answers MayRead, MayWrite, MayDelete", fset.Position(call.Pos()), sel.Sel.Name)
			}
			return true
		})
	}
}
