package gotarget

import (
	"fmt"
	"go/ast"
	"go/parser"
	"go/token"
	"slices"
	"strings"

	"github.com/akonwi/ard/compiler/air"
)

// These constructors live in the generated runtime package so their names
// cannot collide with Ard bindings. Emit only the tuple arities used by the
// program, with the same anonymous struct shape as an ordinary tuple literal.
type inferredLiteralHelpers struct {
	list   bool
	tuples map[int]bool
}

func (h *inferredLiteralHelpers) useTuple(arity int) string {
	if h.tuples == nil {
		h.tuples = make(map[int]bool)
	}
	h.tuples[arity] = true
	return tupleLiteralHelperName(arity)
}

func tupleLiteralHelperName(arity int) string {
	return fmt.Sprintf("TupleLiteral%d", arity)
}

func (h *inferredLiteralHelpers) file() *ast.File {
	if !h.list && len(h.tuples) == 0 {
		return nil
	}
	var src strings.Builder
	src.WriteString("package ard\n")
	if h.list {
		src.WriteString("func ListLiteral[T any](values ...T) []T { return values }\n")
	}
	arities := make([]int, 0, len(h.tuples))
	for arity := range h.tuples {
		arities = append(arities, arity)
	}
	slices.Sort(arities)
	for _, arity := range arities {
		types, params, fields, values := make([]string, arity), make([]string, arity), make([]string, arity), make([]string, arity)
		for i := range arity {
			values[i] = fmt.Sprintf("v%d", i)
			types[i] = fmt.Sprintf("T%d", i)
			params[i] = values[i] + " " + types[i]
			fields[i] = air.TupleGoFieldName(i) + " " + types[i]
		}
		shape := "struct { " + strings.Join(fields, "; ") + " }"
		fmt.Fprintf(&src, "func %s[%s any](%s) %s { return %s{%s} }\n",
			tupleLiteralHelperName(arity), strings.Join(types, ", "), strings.Join(params, ", "), shape, shape, strings.Join(values, ", "))
	}
	file, err := parser.ParseFile(token.NewFileSet(), "inferred_literals.go", src.String(), 0)
	if err != nil {
		panic(err)
	}
	return file
}
