package cimport

import (
	"fmt"
	"sort"
	"strings"
)

// TypedPointerView spells, for each function and struct in decls, how Ard
// sees each pointer to a struct or union C does not complete (ADR 0135),
// one declaration per line, in name order:
//
//	store_open(-, **struct store (store)) *struct store (store)
//	struct_holder.owner *struct store (store)
//
// A typed pointer is its struct's C tag, which is its identity, then its
// Ard name in parentheses: the typedef with the tag's own name, or else
// the tag as Ard spells it (struct_tag). Any other type is "-". It is the
// form testdata/typed-pointers/expected.txt holds, for any reader of C
// headers to compare with.
func TypedPointerView(decls *Decls) string {
	view := func(t *Type) string { return typedPointerView(decls, t) }
	var lines []string
	for _, name := range sortedKeys(decls.Functions) {
		f := decls.Functions[name]
		params := make([]string, len(f.Params))
		for i, p := range f.Params {
			params[i] = view(p)
		}
		lines = append(lines, fmt.Sprintf("%s(%s) %s", name, strings.Join(params, ", "), view(f.Result)))
	}
	for _, name := range sortedKeys(decls.Types) {
		t := decls.Types[name]
		if t.Kind != Struct {
			continue
		}
		for _, field := range t.Fields {
			if field.Name != "_" {
				lines = append(lines, fmt.Sprintf("%s.%s %s", name, field.Name, view(field.Type)))
			}
		}
	}
	sort.Strings(lines)
	return strings.Join(lines, "\n") + "\n"
}

func typedPointerView(decls *Decls, t *Type) string {
	switch {
	case t == nil:
		return "-"
	case t.Kind == Array:
		if elem := typedPointerView(decls, t.Elem); elem != "-" {
			return fmt.Sprintf("[%d]%s", t.Len, elem)
		}
	case t.Kind == Pointer && t.Elem != nil && t.Elem.Kind == Opaque && t.Elem.Tag != "":
		return fmt.Sprintf("*%s (%s)", cSpelling(t.Elem.Tag), decls.TypedPointerName(t.Elem.Tag))
	case t.Kind == Pointer && t.Elem != nil && t.Elem.Kind == Pointer && t.Elem.Elem != nil && t.Elem.Elem.Kind == Opaque && t.Elem.Elem.Tag != "":
		// A pointer to an array of typed pointers; one more level is a
		// c::Pointer.
		return "*" + typedPointerView(decls, t.Elem)
	}
	return "-"
}
