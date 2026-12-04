package app

import (
	"go/ast"
	"go/parser"
	"go/token"
	"path/filepath"
	"strings"
	"testing"
)

// The records' API reaches records one way: runtime.Handle.For(viewer), the
// layer that applies the access rules to every read and write. It cannot go
// round it, because it is given nothing to go round it with: api_records.go
// names no application, no registry and no bare handle, and asks none of the
// rules by hand. A route added there is under the rules by being there; one
// that needs more than the guarded records offer gets it added to them
// (runtime/guarded.go), not a way past them.
func TestTheRecordsAPIHasNoWayRoundTheGuardedRecords(t *testing.T) {
	fset := token.NewFileSet()
	tree, err := parser.ParseFile(fset, "api_records.go", nil, 0)
	if err != nil {
		t.Fatal(err)
	}
	// what would be a way round: the application and all it holds, the
	// request (which holds the application), a handle, the registry
	names := map[string]string{
		"App": "the application", "request": "the request, which holds the application", "Reg": "the registry",
		"Registry": "the registry", "Handle": "a bare handle", "bySlug": "the application's handles",
		"MustClass": "a bare handle", "engine": "the page engine", "DataView": "the data view",
	}
	// the rules asked by hand, in place of the guarded records' own answer
	byHand := map[string]bool{"Readable": true, "Writable": true, "Deletable": true, "CanCreate": true, "CanRead": true,
		"CanWrite": true, "CreateAllowedBy": true, "AssignFor": true}
	ast.Inspect(tree, func(n ast.Node) bool {
		switch x := n.(type) {
		case *ast.Ident:
			if what, bad := names[x.Name]; bad {
				t.Errorf("%s: api_records.go names %s (%s): the records' API holds the guarded records alone", fset.Position(x.Pos()), x.Name, what)
			}
		case *ast.CallExpr:
			if sel, ok := x.Fun.(*ast.SelectorExpr); ok {
				if byHand[sel.Sel.Name] || (sel.Sel.Name == "Scope" && len(x.Args) == 2) {
					t.Errorf("%s: api_records.go asks %s by hand: the guarded records answer it (MayRead, MayWrite, MayDelete, MayCreate, Assign)", fset.Position(x.Pos()), sel.Sel.Name)
				}
			}
		}
		return true
	})
}

// Nowhere in the handler is a record read for someone by narrowing a query
// or checking a loaded record by hand: that is Handle.For(principal)'s.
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
