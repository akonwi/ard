package checker

import (
	"fmt"
	"go/types"
	"strings"

	"github.com/akonwi/ard/compiler/cimport"
	"github.com/akonwi/ard/compiler/parse"
)

// cArrayElement reports whether C can hold t in an array: a value with no Go
// pointer in it, so a list of it passes to C and c::list can read one
// (ADR 0094).
func cArrayElement(t Type) bool {
	switch t {
	case Int, Float64, Bool, Byte:
		return true
	}
	if scalar, ok := t.(*scalarType); ok {
		_, ok := cScalarTypes[scalar.name]
		return ok
	}
	if foreign, ok := t.(*ForeignType); ok && !foreign.Pointer {
		if foreign.Namespace == cimport.RuntimeModulePath {
			return foreign.Name == cimport.GoPrefix+"Pointer"
		}
		// Every type a C import declares is one C holds.
		return strings.HasPrefix(foreign.Namespace, cimport.ModuleHost+"/")
	}
	return false
}

// cArrayElementExpectation describes the types cArrayElement accepts.
const cArrayElementExpectation = "a number, `Bool`, `c::Pointer` or a type from a C import"

// isCListFunction reports whether goFn is ard/c's c::list.
func isCListFunction(goFn *types.Func) bool {
	return goFn.Pkg() != nil && goFn.Pkg().Path() == cimport.RuntimeModulePath && goFn.Name() == cimport.GoPrefix+"list"
}

// cArrayConstraintElement is E when constraint is ard/c's Array[E], the
// constraint of a C T * parameter, or nil.
func cArrayConstraintElement(constraint types.Type) Type {
	named, ok := types.Unalias(constraint).(*types.Named)
	if !ok || named.Obj().Pkg() == nil || named.Obj().Pkg().Path() != cimport.RuntimeModulePath || named.Obj().Name() != "Array" || named.TypeArgs().Len() != 1 {
		return nil
	}
	elem, reason := typeFromGo(named.TypeArgs().At(0))
	if reason != "" {
		return nil
	}
	return elem
}

// cArrayLiteralType is the type a list literal, or `&mut` of one, passed for
// a C T * parameter has: a list of the C element type, as a lone number takes
// the parameter's type. Inference binds it without checking the literal,
// which the call's argument check then checks against it. It is nil for any
// other parameter or argument.
func cArrayLiteralType(goParam types.Type, arg parse.Expression) Type {
	tparam, ok := goParam.(*types.TypeParam)
	if !ok {
		return nil
	}
	elem := cArrayConstraintElement(tparam.Constraint())
	if elem == nil {
		return nil
	}
	switch arg := arg.(type) {
	case *parse.ListLiteral:
		return MakeList(elem)
	case *parse.MutRef:
		if _, ok := arg.Operand.(*parse.ListLiteral); ok && !arg.ReadOnly {
			return MakeMutableRef(MakeList(elem))
		}
	}
	return nil
}

// readOnlyCArrayArgument reports whether t, bound to a C T * parameter's
// type parameter, is a read-only reference. Go sees `&T` as *T, as it does
// `&mut T`, but C may write through the pointer, so only `&mut` passes.
func readOnlyCArrayArgument(constraint types.Type, t Type) bool {
	if cArrayConstraintElement(constraint) == nil {
		return false
	}
	ref, ok := t.(*MutableRef)
	return ok && ref.readOnly
}

// cConstraintExpectation describes, in Ard's terms, the arguments a C import
// parameter constrained by one of ard/c's constraints takes, or is empty for
// any other constraint.
func cConstraintExpectation(constraint types.Type) string {
	named, ok := types.Unalias(constraint).(*types.Named)
	if !ok || named.Obj().Pkg() == nil || named.Obj().Pkg().Path() != cimport.RuntimeModulePath {
		return ""
	}
	switch named.Obj().Name() {
	case "Chars":
		return "`Str` or `c::Pointer`"
	case "Array":
		if named.TypeArgs().Len() != 1 {
			return ""
		}
		elem, reason := typeFromGo(named.TypeArgs().At(0))
		if reason != "" {
			return ""
		}
		e := formatTypeForDisplay(elem)
		return fmt.Sprintf("`&mut %[1]s`, `[%[1]s]`, `&mut [%[1]s]` or `c::Pointer`", e)
	}
	return ""
}
