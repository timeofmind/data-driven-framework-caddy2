package recordsapi

import (
	"go/ast"
	"go/parser"
	"go/token"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
)

// The compiler keeps this package from the application: it does not import
// it, and cannot. What is left to hold is the rest of the way round — a
// handle or a registry of the framework's named here, a package imported
// that could open one, or a rule asked by hand in place of the guarded
// records' own answer.
func TestNoWayRoundTheGuardedRecords(t *testing.T) {
	// all this package is built from: the standard library, and of the
	// framework the model, the records' types, the page engine's errors and
	// values
	imports := map[string]bool{
		"github.com/timeofmind/data-driven-framework-go/model":   true,
		"github.com/timeofmind/data-driven-framework-go/runtime": true,
		"github.com/timeofmind/data-driven-framework-go/ux":      true,
		"github.com/timeofmind/data-driven-framework-go/value":   true,
	}
	names := map[string]string{
		"Registry": "the registry", "Handle": "a bare handle", "NewRegistry": "a registry of its own",
		"MustClass": "a bare handle", "Engine": "the page engine", "DataView": "the data view", "Reg": "the registry",
	}
	// the rules asked by hand
	byHand := map[string]bool{"Readable": true, "Writable": true, "Deletable": true, "CanCreate": true, "CanRead": true,
		"CanWrite": true, "CreateAllowedBy": true, "AssignFor": true}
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
		for _, im := range tree.Imports {
			path, _ := strconv.Unquote(im.Path.Value)
			if strings.Contains(path, ".") && !imports[path] {
				t.Errorf("%s: imports %s: the records' API is built from the guarded records and no more", fset.Position(im.Pos()), path)
			}
		}
		ast.Inspect(tree, func(n ast.Node) bool {
			switch x := n.(type) {
			case *ast.Ident:
				if what, bad := names[x.Name]; bad {
					t.Errorf("%s: names %s (%s): the records' API holds the guarded records alone", fset.Position(x.Pos()), x.Name, what)
				}
			case *ast.CallExpr:
				if sel, ok := x.Fun.(*ast.SelectorExpr); ok {
					if byHand[sel.Sel.Name] || (sel.Sel.Name == "Scope" && len(x.Args) == 2) {
						t.Errorf("%s: asks %s by hand: the guarded records answer it (MayRead, MayWrite, MayDelete, MayCreate, Assign)", fset.Position(x.Pos()), sel.Sel.Name)
					}
				}
			}
			return true
		})
	}
}
