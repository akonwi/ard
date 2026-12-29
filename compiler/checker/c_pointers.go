package checker

import (
	"fmt"
	"go/types"

	"github.com/akonwi/ard/compiler/cimport"
)

// CPointee is the struct a typed C pointer points to (ADR 0135): one C does
// not complete, such as sqlite3's `struct sqlite3`. A typed pointer is a
// c::Pointer that the checker keeps apart from pointers to other structs;
// past the checker it is a c::Pointer.
type CPointee struct {
	// Namespace is the Go package of the C import that declares it.
	Namespace string
	// Qualifier is that package's name, which messages qualify it with.
	Qualifier string
	// Tag is the struct's identity, its tag as Ard names it, such as
	// struct_sqlite3, whichever typedef a declaration names it by.
	Tag string
	// Name is how messages name it: its typedef, such as sqlite3, or its
	// tag when it has none.
	Name string
}

func (p *CPointee) String() string {
	return p.Qualifier + "::" + p.Name
}

// cOpaqueAlias is ard/c's alias of C_Pointer that each generated package's
// typed pointers alias.
const cOpaqueAlias = "Opaque"

// cTypedPointerFromGo is the typed pointer a Go alias in a package for C
// stands for, or nil. The package declares one alias of ard/c's Opaque per
// struct tag, and an alias of that per typedef:
//
//	type C_struct_sqlite3 = ardc.Opaque
//	type C_sqlite3 = C_struct_sqlite3
func cTypedPointerFromGo(alias *types.Alias) *ForeignType {
	if alias.Obj().Pkg() == nil || !cimport.IsGoPath(alias.Obj().Pkg().Path()) {
		return nil
	}
	tag := alias
	for {
		next, ok := tag.Rhs().(*types.Alias)
		if !ok {
			return nil
		}
		if isCOpaqueAlias(next) {
			break
		}
		tag = next
	}
	pkg := tag.Obj().Pkg()
	if pkg == nil || !cimport.IsGoPath(pkg.Path()) {
		return nil
	}
	base, reason := typeFromGo(types.Unalias(alias))
	pointer, ok := base.(*ForeignType)
	if reason != "" || !ok {
		return nil
	}
	tagName, _ := cimport.ArdName(tag.Obj().Name())
	name := tagName
	if alias != tag {
		name, _ = cimport.ArdName(alias.Obj().Name())
	} else if typedef := cTypedefOf(tag); typedef != "" {
		name = typedef
	}
	typed := *pointer
	typed.CPointee = &CPointee{Namespace: pkg.Path(), Qualifier: pkg.Name(), Tag: tagName, Name: name}
	return &typed
}

func isCOpaqueAlias(alias *types.Alias) bool {
	obj := alias.Obj()
	return obj.Pkg() != nil && obj.Pkg().Path() == cimport.RuntimeModulePath && obj.Name() == cOpaqueAlias
}

// cTypedefOf is the Ard name of a typedef the package declares for the tag
// alias tag, or "". Names are visited in order, so the choice is stable.
func cTypedefOf(tag *types.Alias) string {
	scope := tag.Obj().Pkg().Scope()
	for _, goName := range scope.Names() {
		typeName, ok := scope.Lookup(goName).(*types.TypeName)
		if !ok || typeName == tag.Obj() {
			continue
		}
		if alias, ok := typeName.Type().(*types.Alias); ok {
			if rhs, ok := alias.Rhs().(*types.Alias); ok && rhs.Obj() == tag.Obj() {
				if name, ok := cimport.ArdName(goName); ok {
					return name
				}
			}
		}
	}
	return ""
}

// isCImportPath reports whether a Go package is one generated for a C
// import, or ard/c.
func isCImportPath(path string) bool { return cimport.IsGoPath(path) }

// cTypedPointerOf is t's pointee when t is a typed C pointer, or nil. A
// reference to one, `&mut p`, is not one.
func cTypedPointerOf(t Type) *CPointee {
	if foreign, ok := t.(*ForeignType); ok && !foreign.Pointer {
		return foreign.CPointee
	}
	return nil
}

// cPointeesDiffer reports whether two typed C pointers point to different
// structs. A c::Pointer points to no struct in particular, so it is the same
// type as every typed pointer, in either direction, as on main every
// pointer to a struct was a c::Pointer (ADR 0135).
func cPointeesDiffer(left *ForeignType, right *ForeignType) bool {
	if left.CPointee == nil || right.CPointee == nil {
		return false
	}
	return left.CPointee.Namespace != right.CPointee.Namespace || left.CPointee.Tag != right.CPointee.Tag
}

// WithoutCPointee is the c::Pointer a typed C pointer is past the checker,
// or f itself.
func (f *ForeignType) WithoutCPointee() *ForeignType {
	if f == nil || f.CPointee == nil {
		return f
	}
	plain := *f
	plain.CPointee = nil
	return &plain
}

// withoutCTypedPointerParams is a C function's type with its typed pointer
// parameters as c::Pointer, for the function used as a value. A list or
// branch of C functions then has one function type, as before typed
// pointers, while a call checks its arguments against the typed parameters.
func withoutCTypedPointerParams(def *FunctionDef) *FunctionDef {
	changed := false
	params := make([]Parameter, len(def.Parameters))
	for i, param := range def.Parameters {
		params[i] = param
		if foreign, ok := param.Type.(*ForeignType); ok && foreign.CPointee != nil {
			params[i].Type = foreign.WithoutCPointee()
			changed = true
		}
	}
	if !changed {
		return def
	}
	plain := *def
	plain.Parameters = params
	return &plain
}

// cTypedPointerArgumentProblem says why t cannot be bound to a C parameter
// constrained by one of ard/c's constraints, for what typed pointers add to
// Go's own check, or "". Go sees every typed pointer as C_Pointer, so it
// would take a pointer to one struct for an array of another, or a typed
// pointer where C takes a char * or a pointer to it.
func cTypedPointerArgumentProblem(constraint types.Type, t Type) string {
	named, ok := types.Unalias(constraint).(*types.Named)
	if !ok || named.Obj().Pkg() == nil || named.Obj().Pkg().Path() != cimport.RuntimeModulePath {
		return ""
	}
	if pointee := cTypedPointerOf(t); pointee != nil {
		switch named.Obj().Name() {
		case "Chars":
			return fmt.Sprintf("%s points to a C struct, not to chars", pointee)
		case "Array":
			return fmt.Sprintf("%s is a pointer to a struct, where C takes a pointer to an array; pass it with &mut, or as c::Pointer", pointee)
		}
		return ""
	}
	elem := cArrayConstraintElement(constraint)
	if elem == nil {
		return ""
	}
	var actual Type
	switch t := t.(type) {
	case *ForeignType:
		// `&mut p` of a c::Pointer p is its pointer form.
		if t.Pointer && t.CPointee != nil {
			value := *t
			value.Pointer, value.ReadOnly = false, false
			actual = &value
		}
	case *MutableRef:
		actual = t.Of()
		if list, ok := actual.(*List); ok {
			actual = list.Of()
		}
	case *List:
		actual = t.Of()
	}
	if actual == nil || elem.equal(actual) {
		return ""
	}
	if cTypedPointerOf(elem) != nil || cTypedPointerOf(actual) != nil {
		return fmt.Sprintf("C takes an array of %s, not of %s", elem, actual)
	}
	return ""
}
