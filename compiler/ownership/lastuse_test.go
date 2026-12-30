package ownership

import (
	"go/ast"
	"go/parser"
	"go/token"
	"path/filepath"
	"sort"
	"strings"
	"testing"
)

// TestEveryWayAIRNamesALocalIsKnownToLastUses lists the fields of AIR that
// name a local. Each is a way a binding is read, bound, or held, and the
// last-use analysis (lastuse.go) has to know of it: a name bound to a value
// where another binding keeps it is tied to that binding, and a binding
// something holds on to is never moved. A field this test does not know
// fails it, so that whoever adds one decides how a move at a last use
// treats it.
func TestEveryWayAIRNamesALocalIsKnownToLastUses(t *testing.T) {
	known := map[string]string{
		// Reads: the walk sees each one.
		"LocalExprPayload.Local": "a read of the binding",
		// Held: a closure that captures a binding may read it whenever it
		// is called, so no read of it is the last.
		"CallExprPayload.CaptureLocals": "held by heldElsewhere",
		"Capture.Local":                 "the closure's own view of a capture; borrowed, never an owner",
		// Bound: each binding site ties the name to every binding its value
		// is read from, unless it is given a value of its own.
		"Stmt.Local":                      "let/assign: tied unless the value is taken or new; a map loop's key: tied to the map",
		"Stmt.ValueLocal":                 "a map loop's value: tied to the map",
		"MatchBinding.Local":              "a pattern's name: tied to the subject (bindPattern)",
		"MaybeMatchExprPayload.SomeLocal": "a pattern's name: tied to the subject (bindPattern)",
		"TryExprPayload.CatchLocal":       "the error a try's catch is given: tied to what was tried",
		"SelectMatchCase.BindLocal":       "a value received from a channel: new",
		// The table of a function's locals.
		"Local.ID": "the local's own id",
	}
	files, err := filepath.Glob(filepath.Join("..", "air", "*.go"))
	if err != nil {
		t.Fatal(err)
	}
	fset := token.NewFileSet()
	found := map[string]bool{}
	for _, path := range files {
		if strings.HasSuffix(path, "_test.go") {
			continue
		}
		file, err := parser.ParseFile(fset, path, nil, 0)
		if err != nil {
			t.Fatal(err)
		}
		ast.Inspect(file, func(n ast.Node) bool {
			spec, ok := n.(*ast.TypeSpec)
			if !ok {
				return true
			}
			st, ok := spec.Type.(*ast.StructType)
			// AIR is the exported types; the rest is how the lowerer works.
			if !ok || !spec.Name.IsExported() {
				return true
			}
			for _, field := range st.Fields.List {
				if !namesLocal(field.Type) {
					continue
				}
				for _, name := range field.Names {
					found[spec.Name.Name+"."+name.Name] = true
				}
			}
			return true
		})
	}
	var unknown, gone []string
	for name := range found {
		if _, ok := known[name]; !ok {
			unknown = append(unknown, name)
		}
	}
	for name := range known {
		if !found[name] {
			gone = append(gone, name)
		}
	}
	sort.Strings(unknown)
	sort.Strings(gone)
	if len(unknown) > 0 {
		t.Errorf("AIR names a local in fields the last-use analysis does not know: %v", unknown)
	}
	if len(gone) > 0 {
		t.Errorf("fields this test knows are gone from AIR: %v", gone)
	}
}

// namesLocal reports whether a field's type is a LocalID or holds them.
func namesLocal(expr ast.Expr) bool {
	switch e := expr.(type) {
	case *ast.Ident:
		return e.Name == "LocalID"
	case *ast.ArrayType:
		return namesLocal(e.Elt)
	case *ast.MapType:
		return namesLocal(e.Key) || namesLocal(e.Value)
	case *ast.StarExpr:
		return namesLocal(e.X)
	}
	return false
}
