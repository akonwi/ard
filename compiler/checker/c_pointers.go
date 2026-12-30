package checker

import (
	"fmt"
	"go/types"

	"github.com/akonwi/ard/compiler/cimport"
	"github.com/akonwi/ard/compiler/parse"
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
	// Tag is the struct's identity within its import: its name, which is
	// one per struct, whichever spelling a declaration names it by.
	Tag string
	// Name is how messages name it, by cimport's rule: the typedef with
	// the tag's own name (sqlite3), or else the first typedef in byte
	// order (Widget for struct _Widget), or else the tag (struct_tag).
	Name string
	// Declared marks a type written in Ard source, as opposed to one C
	// gave a result, field or parameter. Pointers to different structs
	// are an error where either side is declared; where neither is, as in
	// every program written before typed pointers, they pass as c::Pointer
	// with a warning.
	Declared bool
}

func (p *CPointee) String() string {
	return p.Qualifier + "::" + p.Name
}

// cOpaqueAlias is ard/c's alias of C_Pointer that each generated package's
// typed pointers alias.
const cOpaqueAlias = "Opaque"

// cTypedPointerFromGo is the typed pointer a Go alias in a package for C
// stands for, or nil. The package declares one alias of ard/c's Opaque per
// struct, under the struct's name, and an alias of that for each other
// spelling a program uses:
//
//	type C_Widget = ardc.Opaque
//	type C_struct__Widget = C_Widget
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
	name, _ := cimport.ArdName(tag.Obj().Name())
	typed := *pointer
	typed.CPointee = &CPointee{Namespace: pkg.Path(), Qualifier: pkg.Name(), Tag: name, Name: name}
	return &typed
}

func isCOpaqueAlias(alias *types.Alias) bool {
	obj := alias.Obj()
	return obj.Pkg() != nil && obj.Pkg().Path() == cimport.RuntimeModulePath && obj.Name() == cOpaqueAlias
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
// type as every typed pointer, in either direction, as before typed
// pointers every pointer to a struct was a c::Pointer (ADR 0135).
func cPointeesDiffer(left *ForeignType, right *ForeignType) bool {
	if left.CPointee == nil || right.CPointee == nil {
		return false
	}
	return !left.CPointee.same(right.CPointee)
}

func (p *CPointee) same(other *CPointee) bool {
	return p.Namespace == other.Namespace && p.Tag == other.Tag
}

// cPointeesConflict reports whether two typed C pointers are different
// types: they point to different structs, and Ard source declared at least
// one of them. Pointers to different structs that both came from C are the
// same type, a c::Pointer, as they were before typed pointers; the checker
// warns where they meet (cPointerMismatch).
func cPointeesConflict(left *ForeignType, right *ForeignType) bool {
	return cPointeesDiffer(left, right) && (left.CPointee.Declared || right.CPointee.Declared)
}

// declaredCPointer is t as Ard source writes it: a typed pointer marked
// declared, or t itself.
func declaredCPointer(t Type) Type {
	foreign, ok := t.(*ForeignType)
	if !ok || foreign.CPointee == nil || foreign.CPointee.Declared {
		return t
	}
	declared := *foreign
	pointee := *foreign.CPointee
	pointee.Declared = true
	declared.CPointee = &pointee
	return &declared
}

// cPointerMismatch finds, in expected and actual, typed C pointers to
// different structs, neither of them declared in Ard source: the
// mismatches that pass as c::Pointer with a warning. It looks through
// references, lists, Maybe and Result.
func cPointerMismatch(expected Type, actual Type) (*CPointee, *CPointee, bool) {
	if expected == nil || actual == nil {
		return nil, nil, false
	}
	switch e := expected.(type) {
	case *ForeignType:
		a, ok := actual.(*ForeignType)
		if ok && e.Pointer == a.Pointer && cPointeesDiffer(e, a) && !e.CPointee.Declared && !a.CPointee.Declared {
			return e.CPointee, a.CPointee, true
		}
	case *MutableRef:
		if a, ok := actual.(*MutableRef); ok {
			return cPointerMismatch(e.Of(), a.Of())
		}
	case *List:
		if a, ok := actual.(*List); ok {
			return cPointerMismatch(e.Of(), a.Of())
		}
	case *Maybe:
		if a, ok := actual.(*Maybe); ok {
			return cPointerMismatch(e.Of(), a.Of())
		}
	case *Result:
		if a, ok := actual.(*Result); ok {
			if x, y, ok := cPointerMismatch(e.Val(), a.Val()); ok {
				return x, y, true
			}
			return cPointerMismatch(e.Err(), a.Err())
		}
	}
	return nil, nil, false
}

// withoutCPointees is t with the typed C pointers in it, directly or in a
// list or Maybe, as c::Pointer: the type two values that point to
// different structs share.
func withoutCPointees(t Type) Type {
	switch t := t.(type) {
	case *ForeignType:
		if !t.Pointer {
			return t.WithoutCPointee()
		}
	case *List:
		return MakeList(withoutCPointees(t.Of()))
	case *Maybe:
		return MakeMaybe(withoutCPointees(t.Of()))
	}
	return t
}

// warnCPointerMismatch warns where a value that C typed as a pointer to one
// struct goes where C expects a pointer to another (ADR 0135). It passes as
// c::Pointer, as it did before typed pointers.
func (c *Checker) warnCPointerMismatch(expected Type, actual Type, location parse.Location) {
	if want, got, ok := cPointerMismatch(expected, actual); ok {
		c.addDiagnostic(cPointerMismatchDiagnostic{Expected: want, Actual: got, Span: c.sourceSpan(location)}.build())
	}
}

// warnCPointerJoin warns where values that C typed as pointers to different
// structs meet in one list, branch or binding, which then holds c::Pointer.
func (c *Checker) warnCPointerJoin(first Type, next Type, location parse.Location) {
	if want, got, ok := cPointerMismatch(first, next); ok {
		c.addDiagnostic(cPointerMismatchDiagnostic{Expected: want, Actual: got, Span: c.sourceSpan(location), Join: true}.build())
	}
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

// cTypedPointerArgument checks t, bound to a C parameter constrained by one
// of ard/c's constraints, for what typed pointers add to Go's own check. Go
// sees every typed pointer as C_Pointer, so it would take a pointer to one
// struct for an array of another, or a typed pointer where C takes a
// char * or a pointer to an array. It returns why t does not pass, and
// whether that is only a warning: when no type involved was declared in Ard
// source, the argument passes as c::Pointer did before typed pointers.
func cTypedPointerArgument(constraint types.Type, t Type) (problem string, warning bool) {
	named, ok := types.Unalias(constraint).(*types.Named)
	if !ok || named.Obj().Pkg() == nil || named.Obj().Pkg().Path() != cimport.RuntimeModulePath {
		return "", false
	}
	if pointee := cTypedPointerOf(t); pointee != nil {
		switch named.Obj().Name() {
		case "Chars":
			return fmt.Sprintf("%s points to a C struct, not to chars", pointee), !pointee.Declared
		case "Array":
			return fmt.Sprintf("%s is a pointer to a struct, where C takes a pointer to an array; pass it with &mut, or as c::Pointer", pointee), !pointee.Declared
		}
		return "", false
	}
	elem := cArrayConstraintElement(constraint)
	if elem == nil {
		return "", false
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
	if actual == nil {
		return "", false
	}
	if _, _, soft := cPointerMismatch(elem, actual); soft {
		return fmt.Sprintf("C takes an array of %s, not of %s", elem, actual), true
	}
	if elem.equal(actual) {
		return "", false
	}
	if cTypedPointerOf(elem) != nil || cTypedPointerOf(actual) != nil {
		return fmt.Sprintf("C takes an array of %s, not of %s", elem, actual), false
	}
	return "", false
}

// DiagnosticCodeCPointerMismatch marks the warning for pointers to
// different C structs that both came from C (ADR 0135).
const DiagnosticCodeCPointerMismatch DiagnosticCode = "c_pointer_mismatch"

// cPointerMismatchDiagnostic warns that a value C typed as a pointer to one
// struct is used where C expects, or another value has, a pointer to
// another. Which types came from C is not visible in their names, so the
// message says why this is only a warning and how to mean it.
type cPointerMismatchDiagnostic struct {
	Expected *CPointee
	Actual   *CPointee
	// Join is set where the two meet in one list, branch or binding.
	Join bool
	// Problem, when set, says what is wrong instead.
	Problem string
	Span    SourceSpan
}

func (d cPointerMismatchDiagnostic) build() Diagnostic {
	var message, label string
	switch {
	case d.Problem != "":
		message = d.Problem + "; it passes as a c::Pointer."
		label = d.Problem
	case d.Join:
		message = fmt.Sprintf("`%s` and `%s` point to different C structs, so together they are a c::Pointer.", d.Expected, d.Actual)
		label = fmt.Sprintf("this points to `%s`, not `%s`", d.Actual, d.Expected)
	default:
		message = fmt.Sprintf("`%s` is passed where C expects `%s`; they point to different C structs, so it passes as a c::Pointer.", d.Actual, d.Expected)
		label = fmt.Sprintf("this points to `%s`, not `%s`", d.Actual, d.Expected)
	}
	note := "Both types come from C declarations, so this is a warning; a later release will make it an error. " +
		"To convert between them on purpose, annotate the value as `c::Pointer`, such as `let p: c::Pointer = ...`."
	diagnostic := newLabeledDiagnostic(Warn, message+" "+note, "Pointers to different C structs", message+" "+note, DiagnosticLabel{Span: d.Span, Message: label})
	diagnostic.Code = DiagnosticCodeCPointerMismatch
	return diagnostic
}

// cImportNamingDiagnostic warns that a C import's structs are named by
// their tags, since the typedefs that name them could not be read
// (ADR 0135). Programs still check and build; messages say struct__Widget
// where C programs say Widget.
type cImportNamingDiagnostic struct {
	Path    string
	Problem string
	Span    SourceSpan
}

func (d cImportNamingDiagnostic) build() Diagnostic {
	text := fmt.Sprintf("Ard compiles the headers of C import `%s` to find the typedefs that name its structs, and that failed, so its structs are named by their tags, such as struct__Widget for `typedef struct _Widget Widget`. The C compiler said: %s", d.Path, d.Problem)
	return newLabeledDiagnostic(Warn, text, "C structs named by their tags", text, DiagnosticLabel{Span: d.Span, Message: "its structs are named by their tags"})
}
