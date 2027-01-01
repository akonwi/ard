package checker

import (
	"errors"
	"fmt"
	gotypes "go/types"
	"maps"
	"math"
	"math/big"
	"path/filepath"
	"reflect"
	"slices"
	"strconv"
	"strings"
	"unicode"
	"unicode/utf8"

	"github.com/akonwi/ard/compiler/goname"
	"github.com/akonwi/ard/compiler/parse"
)

type Program struct {
	FilePath              string
	Imports               map[string]Module
	GoImports             map[string]*GoPackage
	Statements            []Statement
	StructMethods         map[MethodOwner]map[string]*FunctionDef
	InherentMethods       map[MethodOwner]map[string]*FunctionDef
	TraitMethods          map[TraitMethodOwner]map[string]*FunctionDef
	AmbiguousTraitMethods map[MethodOwner]map[string]bool
	RequiredGoMethods     map[MethodOwner]map[string]*FunctionDef
	ForeignInterfaceImpls map[MethodOwner][]*ForeignType
	// exports are the functions the module exports to C (ADR 0092).
	exports []exportDecl
	// hasInits reports that the module has #init functions (ADR 0093).
	hasInits bool
}

type Module interface {
	Path() string
	Get(name string) Symbol
	Program() *Program
	// Symbols returns the module's public symbols by name. The map is owned
	// by the module and must be treated as read-only.
	Symbols() map[string]Symbol
}

// deref follows TypeVar bindings to find the concrete type.
// Used during type unification to ensure we see resolved types.
// Only dereferences a single type node; for compound types use derefType.
//
// Example: If $T is bound to Int, deref($T) returns Int.
// If $T is bound to [$U], deref($T) returns [$U] (not the resolved contents).
func deref(t Type) Type {
	if typeVar, ok := t.(*TypeVar); ok && typeVar.bound {
		if typeVar.actual == t {
			return t // break self-referential cycle
		}
		return deref(typeVar.actual) // Recursively follow chains
	}
	return t
}

// derefType recursively dereferences a type, including through compound types.
// Walks the entire type tree, dereferencing TypeVar at each level.
// Used when parameter types must reflect bound generics before checking arguments.
// Only creates new instances when inner types actually change.
//
// Example: If $T is bound to Int, derefType([$T]) returns [Int].
// Ensures anonymous function parameters see fully resolved types.
func derefType(t Type) Type {
	seen := acquireTypeTraversalSeen()
	defer releaseTypeTraversalSeen(seen)
	return derefTypeSeen(t, seen)
}

// derefTypeSeen guards against cycles in named type graphs, such as a struct
// with an impl method returning the same struct type. Longer term, methods
// should probably live outside StructDef's type identity so value shape and
// method namespace cannot recursively contain each other.
func derefTypeSeen(t Type, seen map[Type]struct{}) Type {
	t = deref(t) // First dereference at the top level
	if t == nil {
		return nil
	}
	if !typeWalkRecurses(t) {
		// Leaf types have nothing inside to dereference.
		return t
	}
	if _, ok := seen[t]; ok {
		return t
	}
	seen[t] = struct{}{}
	switch typ := t.(type) {
	case *List:
		derefInner := derefTypeSeen(typ.of, seen)
		if derefInner == typ.of {
			return typ // No change, return original
		}
		return &List{of: derefInner}
	case *Slice:
		derefInner := derefTypeSeen(typ.of, seen)
		if derefInner == typ.of {
			return typ
		}
		return &Slice{of: derefInner}
	case *FixedArray:
		derefInner := derefTypeSeen(typ.of, seen)
		if derefInner == typ.of {
			return typ
		}
		return MakeFixedArray(derefInner, typ.length)
	case *Chan:
		derefInner := derefTypeSeen(typ.of, seen)
		if derefInner == typ.of {
			return typ
		}
		return &Chan{of: derefInner}
	case *Receiver:
		derefInner := derefTypeSeen(typ.of, seen)
		if derefInner == typ.of {
			return typ
		}
		return &Receiver{of: derefInner}
	case *Sender:
		derefInner := derefTypeSeen(typ.of, seen)
		if derefInner == typ.of {
			return typ
		}
		return &Sender{of: derefInner}
	case *Map:
		derefKey := derefTypeSeen(typ.key, seen)
		derefVal := derefTypeSeen(typ.value, seen)
		if derefKey == typ.key && derefVal == typ.value {
			return typ // No change, return original
		}
		return &Map{
			key:   derefKey,
			value: derefVal,
		}
	case *Maybe:
		derefInner := derefTypeSeen(typ.of, seen)
		if derefInner == typ.of {
			return typ // No change, return original
		}
		return &Maybe{of: derefInner}
	case *Result:
		derefVal := derefTypeSeen(typ.val, seen)
		derefErr := derefTypeSeen(typ.err, seen)
		if derefVal == typ.val && derefErr == typ.err {
			return typ // No change, return original
		}
		return &Result{
			val: derefVal,
			err: derefErr,
		}
	case *Tuple:
		return typ.mapElements(func(element Type) Type { return derefTypeSeen(element, seen) })
	case *MutableRef:
		derefInner := derefTypeSeen(typ.of, seen)
		if derefInner == typ.of {
			return typ
		}
		return typ.withOf(derefInner)
	case *Union:
		newTypes := derefTypesSeen(typ.Types, seen)
		if newTypes == nil {
			return typ // No change, return original
		}
		return &Union{
			Name:        typ.Name,
			ModulePath:  typ.ModulePath,
			Types:       newTypes,
			MemberNames: copyUnionMemberNames(typ),
			Private:     typ.Private,
		}
	case *ForeignType:
		newTypeArgs := derefTypesSeen(typ.TypeArgs, seen)
		if newTypeArgs == nil {
			return typ
		}
		return foreignTypeWithArgs(typ, newTypeArgs)
	case *StructDef:
		if typ.Definition != nil {
			newTypeArgs := derefTypesSeen(typ.TypeArgs, seen)
			if newTypeArgs == nil {
				return typ
			}
			return newStructApplication(typ, newTypeArgs)
		}
		// Allocate the rebuilt field map and type arguments only once a
		// member actually changes; the unchanged case is by far the most
		// common and used to allocate a full copy every call.
		var newFields map[string]Type
		for name, fieldType := range typ.Fields {
			derefFieldType := derefTypeSeen(fieldType, seen)
			if newFields == nil {
				if derefFieldType == fieldType {
					continue
				}
				newFields = make(map[string]Type, len(typ.Fields))
				for otherName, otherType := range typ.Fields {
					newFields[otherName] = otherType
				}
			}
			newFields[name] = derefFieldType
		}
		newTypeArgs := derefTypesSeen(typ.TypeArgs, seen)
		if newFields == nil && newTypeArgs == nil {
			return typ
		}
		if newFields == nil {
			newFields = make(map[string]Type, len(typ.Fields))
			for name, fieldType := range typ.Fields {
				newFields[name] = fieldType
			}
		}
		if newTypeArgs == nil {
			newTypeArgs = make([]Type, len(typ.TypeArgs))
			copy(newTypeArgs, typ.TypeArgs)
		}
		return &StructDef{
			Name:             typ.Name,
			ModulePath:       typ.ModulePath,
			Fields:           newFields,
			FieldOrder:       typ.FieldOrder,
			JSONFields:       typ.JSONFields,
			GoFieldTags:      typ.GoFieldTags,
			Self:             typ.Self,
			Traits:           typ.Traits,
			GenericParams:    append([]string(nil), typ.GenericParams...),
			DeclaredGenerics: typ.DeclaredGenerics,
			TypeArgs:         newTypeArgs,
			Definition:       typ.Definition,
			Private:          typ.Private,
		}
	case *FunctionDef:
		var newParams []Parameter
		for i, param := range typ.Parameters {
			derefParamType := derefTypeSeen(param.Type, seen)
			if newParams == nil {
				if derefParamType == param.Type {
					continue
				}
				newParams = make([]Parameter, len(typ.Parameters))
				copy(newParams, typ.Parameters)
			}
			newParams[i].Type = derefParamType
		}
		derefReturnType := derefTypeSeen(typ.ReturnType, seen)
		returnChanged := derefReturnType != typ.ReturnType
		if newParams == nil && !returnChanged {
			return typ // No change, return original
		}
		if newParams == nil {
			newParams = make([]Parameter, len(typ.Parameters))
			copy(newParams, typ.Parameters)
		}
		return &FunctionDef{
			Name:                    typ.Name,
			GenericParams:           append([]string(nil), typ.GenericParams...),
			CallGenericParams:       append([]string(nil), typ.CallGenericParams...),
			LocalNamed:              typ.LocalNamed,
			DefaultVoidGeneric:      typ.DefaultVoidGeneric,
			DeferCallCompleteness:   typ.DeferCallCompleteness,
			Parameters:              newParams,
			ReturnType:              derefReturnType,
			ForeignResultShape:      typ.ForeignResultShape,
			InferReturnTypeFromBody: typ.InferReturnTypeFromBody,
			Body:                    typ.Body,
			Mutates:                 typ.Mutates,
			IsTest:                  typ.IsTest,
			Private:                 typ.Private,
			GenericBindings:         cloneTypeMap(typ.GenericBindings),
			Location:                typ.Location,
		}
	default:
		return t
	}
}

// derefTypesSeen dereferences every element of types with derefTypeSeen and
// returns the rebuilt slice, or nil when no element changed. The copy is
// allocated only on the first change.
func derefTypesSeen(types []Type, seen map[Type]struct{}) []Type {
	var result []Type
	for i, t := range types {
		derefInner := derefTypeSeen(t, seen)
		if result == nil {
			if derefInner == t {
				continue
			}
			result = make([]Type, len(types))
			copy(result, types)
		}
		result[i] = derefInner
	}
	return result
}

// referenceArgType returns the type used when matching an argument against a
// parameter, preserving a mutable-reference field's reference type. Reading a
// `mut T` field deref's to its value type `T` (write-through semantics); this
// recovers the underlying `mut T` so a stored handle (a mutable lvalue) can be
// borrowed back into `mut T` at a call site (ADR 0031).
func referenceArgType(expr Expression) Type {
	if ip, ok := expr.(*InstanceProperty); ok {
		return ip._type
	}
	return expr.Type()
}

// ReferenceMode classifies the operand of an `&mut <operand>` expression
// (ADRs 0057 and 0073). Invalid places are diagnosed before this mode is
// assigned.
type ReferenceMode uint8

const (
	// ExistingReference copies an existing pointer-like reference handle.
	ExistingReference ReferenceMode = iota
	// AddressablePlace creates a reference to existing stable storage.
	AddressablePlace
	// FreshValue materializes stable storage for a value expression and
	// references it.
	FreshValue
)

// checkMutRef checks `&operand` and `&mut operand` (ADR 0073). The removed
// `mut <operand>` spelling is parsed into the same node and rejected with a
// diagnostic that names its replacement.
func (c *Checker) checkMutRef(s *parse.MutRef) Expression {
	return c.checkMutRefFromOperand(s, c.checkExpr(s.Operand))
}

// checkMutRefAs checks `&mut <operand>` at a pointer destination whose
// pointee type is known. Container literals infer their element shape from
// the pointee (so `let rows: &mut [Int] = &mut []` types the fresh storage);
// every other operand classifies from its own type as usual (ADR 0073).
func (c *Checker) checkMutRefAs(s *parse.MutRef, referent Type) Expression {
	switch s.Operand.(type) {
	case *parse.ListLiteral, *parse.MapLiteral:
		return c.checkMutRefFromOperand(s, c.checkExprAs(s.Operand, referent))
	}
	return c.checkMutRef(s)
}

func (c *Checker) checkMutRefFromOperand(s *parse.MutRef, operand Expression) Expression {
	if operand == nil {
		return nil
	}
	if !s.Ampersand {
		c.reportLegacyAddressOf(s, operand)
		return nil
	}
	return c.checkAddressOf(s, operand)
}

// checkAddressOf checks `&operand` and `&mut operand` (ADR 0073). Pointer
// syntax always creates a real pointer: the operand may not be a pointer or a
// trait value, and `&mut` requires a writable place or a fresh value.
func (c *Checker) checkAddressOf(s *parse.MutRef, operand Expression) Expression {
	operandSpan := c.sourceSpan(s.Operand.GetLocation())
	if isReferenceValued(operand) {
		if ref, ok := operand.Type().(*MutableRef); ok {
			if _, isTrait := ref.Of().(*Trait); isTrait {
				c.addDiagnostic(pointerToTraitDiagnostic{Trait: ref.Of(), Span: operandSpan}.build())
				return nil
			}
		}
		c.addDiagnostic(pointerToPointerDiagnostic{Pointer: operand.Type(), Span: operandSpan}.build())
		return nil
	}
	if _, isTrait := operand.Type().(*Trait); isTrait {
		c.addDiagnostic(pointerToTraitDiagnostic{Trait: operand.Type(), Span: operandSpan}.build())
		return nil
	}
	mode := FreshValue
	switch e := operand.(type) {
	case *ForeignValue:
		if e.Assignable {
			mode = AddressablePlace
		}
	case *ModuleSymbol:
		if _, function := e.Symbol.Type.(*FunctionDef); function {
			c.addDiagnostic(nonAddressableBorrowDiagnostic{Span: operandSpan}.build())
			return nil
		}
		mode = AddressablePlace
	case *Variable, *InstanceProperty, *ForeignFieldAccess:
		if !c.isAddressablePlace(operand) {
			c.addDiagnostic(nonAddressableBorrowDiagnostic{Span: operandSpan}.build())
			return nil
		}
		mode = AddressablePlace
	case *ListMethod:
		// `&mut xs[i]` points at the element where the list holds it.
		if e.Kind == ListIndex {
			if !c.isAddressablePlace(operand) {
				c.addDiagnostic(nonAddressableBorrowDiagnostic{Span: operandSpan}.build())
				return nil
			}
			mode = AddressablePlace
		}
	case *DerefExpr:
		// `&pointer.*` names the pointee itself: it copies the pointer.
		if e.Place {
			if !s.ReadOnly && !c.isWritablePlace(e) {
				c.addDiagnostic(nonWritableAddressDiagnostic{Span: operandSpan}.build())
				return nil
			}
			refType := e.Operand.Type()
			if s.ReadOnly {
				refType = readOnlyPointer(refType)
			}
			return &MutableRefExpr{Operand: e.Operand, Mode: ExistingReference, _type: refType}
		}
	}
	if mode == AddressablePlace && !s.ReadOnly && !c.isWritablePlace(operand) {
		c.addDiagnostic(nonWritableAddressDiagnostic{
			Span:            operandSpan,
			DeclarationSpan: expressionBindingSpan(operand),
			Element:         c.inUnwritableElement(operand),
			SingleOwner:     c.singleOwnerValues(),
		}.build())
		return nil
	}
	refType := referenceTypeForOperand(operand.Type())
	if refType == nil {
		c.addDiagnostic(unsupportedMutableReferenceDiagnostic{
			Type: operand.Type(),
			Span: c.sourceSpan(s.GetLocation()),
		}.build())
		return nil
	}
	if s.ReadOnly {
		refType = readOnlyPointer(refType)
	}
	return &MutableRefExpr{Operand: operand, Mode: mode, ReadOnly: s.ReadOnly, _type: refType}
}

func referenceTypeForOperand(typ Type) Type {
	if foreign, ok := typ.(*ForeignType); ok {
		// Named Go slice and map types stay descriptors under a reference,
		// exactly like their unnamed shapes: the canonical reference form is
		// the Ard wrapper, not a Go pointer (ADR 0057). This matches
		// mutableParamNeedsGoPointer's boundary classification.
		if !foreign.Pointer && (foreign.Elem != nil || foreign.MapKey != nil && foreign.MapValue != nil) {
			return MakeMutableRef(foreign)
		}
		if pointer := foreign.PointerForm(); pointer != nil {
			return pointer
		}
		if foreign.Interface {
			// A reference to foreign-interface storage is a pointer to a Go
			// interface descriptor. Go `*Interface` has no first-class foreign
			// form, so the Ard reference wrapper carries it (ADR 0057).
			return MakeMutableRef(foreign)
		}
		return nil
	}
	return MakeMutableRef(typ)
}

// checkDeref checks the one-layer postfix `<operand>.*` dereference (ADR
// 0073). Only a pointer qualifies; the result names the pointee itself.
func (c *Checker) checkDeref(s *parse.Deref) Expression {
	operand := c.checkExpr(s.Operand)
	if operand == nil {
		return nil
	}
	switch t := operand.Type().(type) {
	case *MutableRef:
		// A `mut Trait` value is not a pointer, so `.*` does not apply to it
		// (ADR 0073).
		if _, isTrait := t.Of().(*Trait); !isTrait {
			return &DerefExpr{Operand: operand, Place: true, _type: t.Of()}
		}
	case *ForeignType:
		if t.Pointer {
			if value := t.ValueForm(); value != nil {
				return &DerefExpr{Operand: operand, Place: true, _type: value}
			}
		}
	}
	c.addDiagnostic(invalidDerefOperandDiagnostic{
		Type: operand.Type(),
		Span: c.sourceSpan(s.Operand.GetLocation()),
	}.build())
	return nil
}

// isReferenceValued reports whether an expression's value is an actual
// reference: an Ard `mut T` or a pointer-shaped foreign value (ADR 0057).
func isReferenceValued(expr Expression) bool {
	if expr == nil {
		return false
	}
	return isReferenceType(expr.Type())
}

func isReferenceType(t Type) bool {
	if _, ok := t.(*MutableRef); ok {
		return true
	}
	return isPointerForeign(t)
}

// inUnwritableElement reports whether a place is an element of a list or a
// slice that cannot be changed where it is held, or lies in one: `xs[i]` or
// `xs[i].field` where `xs` is not behind a `&mut` pointer. Such a place is
// not writable however its binding was declared.
func (c *Checker) inUnwritableElement(expr Expression) bool {
	for {
		switch e := expr.(type) {
		case *InstanceProperty:
			if isReferenceValued(e.Subject) {
				return false
			}
			expr = e.Subject
		case *ForeignFieldAccess:
			if isReferenceValued(e.Subject) {
				return false
			}
			expr = e.Subject
		case *ListMethod:
			if e.Kind != ListIndex {
				return false
			}
			if _, array := indexedElement(e.Subject.Type()); !array {
				return !c.permitsInteriorMutation(e.Subject)
			}
			if isReferenceValued(e.Subject) {
				return false
			}
			expr = e.Subject
		default:
			return false
		}
	}
}

// isAddressablePlace reports whether an explicit borrow may target the
// expression's storage. Local and module-level bindings, another module's
// bindings, assignable imported globals, and fields reached through an
// addressable or reference-valued base qualify; selectors on non-addressable
// temporaries do not (ADR 0057).
// Function declarations and function-valued storage stay non-addressable in
// the initial implementation: there is no lowerable stable address for them.
func (c *Checker) isAddressablePlace(expr Expression) bool {
	switch e := expr.(type) {
	case *ModuleSymbol:
		// As where a pointer is taken to the binding itself: see
		// checkAddressOf.
		_, isFunction := e.Symbol.Type.(*FunctionDef)
		return !isFunction
	case *Variable:
		if _, isFunction := e.sym.Type.(*FunctionDef); isFunction {
			return false
		}
		return true
	case *ForeignValue:
		return e.Assignable
	case *InstanceProperty:
		if isReferenceValued(e.Subject) {
			return true
		}
		return c.isAddressablePlace(e.Subject)
	case *ForeignFieldAccess:
		if isReferenceValued(e.Subject) {
			return true
		}
		return c.isAddressablePlace(e.Subject)
	case *ListMethod:
		// An element, as a field: of a place, or of something behind a
		// pointer.
		if e.Kind != ListIndex {
			return false
		}
		if isReferenceValued(e.Subject) {
			return true
		}
		return c.isAddressablePlace(e.Subject)
	}
	return false
}

// checkPointeeAssignment checks `pointer.* = value`, which replaces the whole
// pointee through a writable pointer (ADR 0073).
func (c *Checker) checkPointeeAssignment(s *parse.VariableAssignment, target *parse.Deref) *Statement {
	if s.Operator != parse.Assign {
		c.addError(fmt.Sprintf("Unsupported reassignment target: %s", target), target.GetLocation())
		return nil
	}
	checked, ok := c.checkDeref(target).(*DerefExpr)
	if !ok || checked == nil {
		return nil
	}
	if !c.isWritablePlace(checked) {
		c.addDiagnostic(readOnlyPointerWriteDiagnostic{
			Pointer: checked.Operand.Type(),
			Span:    c.sourceSpan(target.GetLocation()),
		}.build())
		return nil
	}
	pointee := checked.Type()
	var value Expression
	c.withValueExprContext(func() {
		value = c.checkExprAs(s.Value, pointee)
	})
	if value == nil {
		return nil
	}
	if converted, ok := c.destinationConversion(pointee, value); ok {
		value = converted
	}
	if !c.areCompatible(pointee, value.Type()) {
		c.addTypeMismatch(pointee, value.Type(), s.Value.GetLocation())
		return nil
	}
	return &Statement{Stmt: &Reassignment{Target: checked, Value: value}}
}

// rejectsReadOnlyForeignPointerMethod reports and rejects a Go
// pointer-receiver method selected through a read-only `&pkg::T` pointer.
// Go methods carry no mutability annotation, so a pointer-receiver method may
// write through the pointer; only the value method set is available through a
// read-only pointer (ADR 0073).
func (c *Checker) rejectsReadOnlyForeignPointerMethod(subj Expression, method string, location parse.Location) bool {
	foreign, ok := subj.Type().(*ForeignType)
	if !ok || !foreign.Pointer || !foreign.ReadOnly {
		return false
	}
	if value := foreign.ValueForm(); value != nil {
		if _, isMethod := value.get(method).(*FunctionDef); isMethod {
			return false
		}
	}
	c.addDiagnostic(readOnlyPointerWriteDiagnostic{Pointer: foreign, Span: c.sourceSpan(location)}.build())
	return true
}

// descriptorArgumentExpectation returns the expected type used to check an
// argument for a Go slice or map parameter (ADR 0073). Such parameters accept
// ordinary list and map values, so a non-address-of argument checks against
// the descriptor type itself, which types container literals contextually.
func descriptorArgumentExpectation(parameter Parameter, expected Type, arg parse.Expression) Type {
	if parameter.ForeignABI != ForeignParameterDescriptorValue {
		return expected
	}
	if addressOf, ok := arg.(*parse.MutRef); ok {
		if addressOf.Ampersand && addressOf.ReadOnly {
			return readOnlyPointer(expected)
		}
		return expected
	}
	if ref, ok := expected.(*MutableRef); ok {
		return ref.Of()
	}
	return expected
}

// checkDescriptorArgument checks an argument for a Go slice or map parameter
// (ADR 0073). Literals and address-of expressions are checked against the
// parameter's descriptor or pointer expectation; any other expression is
// checked on its own so descriptor projections such as `Slice<T>` to `[]T`
// are validated by the caller's compatibility check.
func (c *Checker) checkDescriptorArgument(expr parse.Expression, parameter Parameter) Expression {
	expected := descriptorArgumentExpectation(parameter, parameter.Type, expr)
	switch expr.(type) {
	case *parse.ListLiteral, *parse.MapLiteral, *parse.MutRef:
		return descriptorArgument(parameter, c.checkExprAsArgument(expr, expected, parameter))
	default:
		return descriptorArgument(parameter, c.checkExpr(expr))
	}
}

// descriptorArgument adapts an argument for a Go slice or map parameter
// (ADR 0073). Go has no read-only slices or maps, and Ard lists and maps
// already share storage between copies, so an ordinary value or read-only
// pointer is accepted: it is passed as a fresh reference whose projected
// descriptor shares the caller's storage, exactly as Go would receive it.
func descriptorArgument(parameter Parameter, arg Expression) Expression {
	if parameter.ForeignABI != ForeignParameterDescriptorValue || arg == nil {
		return arg
	}
	if isReadOnlyPointer(arg.Type()) {
		arg = observeReference(arg)
	}
	if isReferenceValued(arg) {
		return arg
	}
	return &MutableRefExpr{Operand: arg, Mode: FreshValue, _type: MakeMutableRef(arg.Type())}
}

// pointerAsMutableRef views a pointer type as a MutableRef: an Ard pointer is
// returned as-is, and a pointer-shaped foreign Go type is viewed as a writable
// pointer to its value form. It returns nil for non-pointer types.
func pointerAsMutableRef(t Type) *MutableRef {
	switch typ := t.(type) {
	case *MutableRef:
		return typ
	case *ForeignType:
		if typ.Pointer {
			if value := typ.ValueForm(); value != nil {
				return &MutableRef{of: value, readOnly: typ.ReadOnly}
			}
		}
	}
	return nil
}

// isReadOnlyPointer reports whether t is a read-only `&T` pointer (ADR 0073).
func isReadOnlyPointer(t Type) bool {
	switch typ := t.(type) {
	case *MutableRef:
		return typ.ReadOnly()
	case *ForeignType:
		return typ.Pointer && typ.ReadOnly
	}
	return false
}

// containerPermitsWrite reports whether a field of subject may be written. A
// field of a pointee is writable through a writable pointer only; a field of an
// inline value is writable when the value itself is a writable place
// (ADR 0073).
func (c *Checker) containerPermitsWrite(subject Expression) bool {
	if isReferenceValued(subject) {
		return !isReadOnlyPointer(subject.Type())
	}
	return c.isWritablePlace(subject)
}

// vacate returns the assignment that leaves `empty` where a `for own` loop
// takes a collection out of another value: out of a field, or from behind a
// reference. It returns nil for a collection that is a whole value, a
// binding or one just made, which the loop takes as it is. ok is false, and
// a diagnostic is reported, when the place cannot be written.
func (c *Checker) vacate(collection Expression, empty Expression, source parse.Expression) (assignment *Reassignment, ok bool) {
	var place Expression
	switch e := collection.(type) {
	case *InstanceProperty:
		place = e
	case *DerefExpr:
		place = &DerefExpr{Operand: e.Operand, Place: true, _type: e._type}
	default:
		return nil, true
	}
	if !c.isWritablePlace(place) {
		c.addDiagnostic(takenFromReadOnlyPlaceDiagnostic{Place: source.String(), Span: c.sourceSpan(source.GetLocation())}.build())
		return nil, false
	}
	return &Reassignment{Target: place, Value: empty}, true
}

// isWritablePlace reports whether expr names storage that may be written: a
// `mut` binding, a writable module or Go global, a field of a writable place,
// or a place reached through a writable `&mut` pointer (ADR 0073).
func (c *Checker) isWritablePlace(expr Expression) bool {
	switch e := expr.(type) {
	case *Variable:
		if _, isFunction := e.sym.Type.(*FunctionDef); isFunction {
			return false
		}
		return e.sym.mutable
	case *ForeignValue:
		return e.Assignable
	case *InstanceProperty:
		return c.containerPermitsWrite(e.Subject)
	case *ForeignFieldAccess:
		return c.containerPermitsWrite(e.Subject)
	case *DerefExpr:
		return e.Place && isReferenceValued(e.Operand) && !isReadOnlyPointer(e.Operand.Type())
	case *ListMethod:
		// An element, `xs[i]`, is written where a field of xs could be: in
		// place for an array, and in a list's or slice's storage where that
		// storage may be changed.
		if e.Kind != ListIndex {
			return false
		}
		if _, array := indexedElement(e.Subject.Type()); array {
			return c.containerPermitsWrite(e.Subject)
		}
		return c.permitsInteriorMutation(e.Subject)
	}
	return false
}

// readOnlyPointerInChain returns the read-only pointer type that blocks a
// write along expr's access chain, or nil when no read-only pointer is the
// nearest pointer.
func readOnlyPointerInChain(expr Expression) Type {
	for expr != nil {
		if isReferenceValued(expr) {
			if isReadOnlyPointer(expr.Type()) {
				return expr.Type()
			}
			return nil
		}
		switch e := expr.(type) {
		case *InstanceProperty:
			expr = e.Subject
		case *ForeignFieldAccess:
			expr = e.Subject
		case *ListMethod:
			if e.Kind != ListIndex {
				return nil
			}
			expr = e.Subject
		default:
			return nil
		}
	}
	return nil
}

// addInteriorMutationDiagnostic reports a rejected write through base. A
// read-only pointer along the chain gets the specific read-only diagnostic;
// otherwise the caller's fallback diagnostic is reported.
func (c *Checker) addInteriorMutationDiagnostic(base Expression, fallback Diagnostic) {
	if pointer := readOnlyPointerInChain(base); pointer != nil {
		c.addDiagnostic(readOnlyPointerWriteDiagnostic{Pointer: pointer, Span: fallback.Primary.Span}.build())
		return
	}
	c.addDiagnostic(fallback)
}

// permitsInteriorMutation reports whether mutation through a pointer
// (mutating methods, sanctioned container operations, Maybe.set/clear) may
// flow through the expression. It requires a writable pointer as the nearest
// pointer along the access chain; a writable ordinary binding slot does not
// qualify (ADRs 0057 and 0073). A read-only `&T` pointer stops the chain:
// writes through it are forbidden even when it is stored in a writable slot.
func (c *Checker) permitsInteriorMutation(expr Expression) bool {
	if isReferenceValued(expr) {
		return !isReadOnlyPointer(expr.Type())
	}
	if c.singleOwnerValues() && c.isWritablePlace(expr) {
		return true
	}
	switch e := expr.(type) {
	case *InstanceProperty:
		return c.permitsInteriorMutation(e.Subject)
	case *ForeignFieldAccess:
		return c.permitsInteriorMutation(e.Subject)
	case *ListMethod:
		if e.Kind == ListIndex {
			return c.permitsInteriorMutation(e.Subject)
		}
	}
	return false
}

// singleOwnerValues reports whether the project turns the native collector
// off, which makes every value single-owner (ADR 0095). No copy of a list,
// map, or struct can then share its storage, so changing one in place through
// a writable binding cannot be observed anywhere else, and the ADR 0073
// requirement of a writable pointer is lifted.
func (c *Checker) singleOwnerValues() bool {
	if c.options.SingleOwnerValues {
		return true
	}
	if c.moduleResolver == nil {
		return false
	}
	project := c.moduleResolver.GetProjectInfo()
	return project != nil && project.NoCollector
}

// receiverBindingType returns the storage type for a method receiver. A
// mutating method's receiver is an actual `mut T` reference (ADR 0057);
// read-only receivers stay ordinary values. The binding slot itself is never
// writable, so `self` cannot be rebound.
func receiverBindingType(target Type, mutates bool) Type {
	target = receiverSelfType(target)
	if !mutates {
		return target
	}
	if isReferenceType(target) {
		return target
	}
	if foreign, ok := target.(*ForeignType); ok {
		if pointer := foreign.PointerForm(); pointer != nil {
			return pointer
		}
		return target
	}
	return MakeMutableRef(target)
}

// receiverSelfType returns the type `self` has inside a method declared on a
// generic struct: the struct applied to its own receiver generics
// (`Box<$T>`), not the bare canonical declaration. The bare declaration has
// no type arguments, so it never matches an explicit `Box<$T>` annotation.
func receiverSelfType(target Type) Type {
	def, ok := target.(*StructDef)
	if !ok || def.Definition != nil || len(def.TypeArgs) > 0 || len(def.GenericParams) == 0 {
		return target
	}
	typeArgs := make([]Type, len(def.GenericParams))
	for i, name := range def.GenericParams {
		typeArgs[i] = &TypeVar{name: name}
	}
	return newStructApplication(def, typeArgs)
}

// assignmentSubjectBase returns the base expression a property-assignment
// target reaches its field through, or nil when the target is not a field
// access.
func assignmentSubjectBase(expr Expression) Expression {
	switch e := expr.(type) {
	case *InstanceProperty:
		return e.Subject
	case *ForeignFieldAccess:
		return e.Subject
	}
	return nil
}

// observeReference wraps a reference-valued expression in an observational
// shallow referent load. Compiler-defined read-only operations (arithmetic,
// interpolation, matching, conditions) resolve through the referent without
// requiring explicit `.*` (ADRs 0057, 0060, and 0073).
func observeReference(expr Expression) Expression {
	if expr == nil {
		return nil
	}
	switch t := expr.Type().(type) {
	case *MutableRef:
		return &DerefExpr{Operand: expr, Observational: true, _type: t.Of()}
	case *ForeignType:
		if t.Pointer {
			if value := t.ValueForm(); value != nil {
				return &DerefExpr{Operand: expr, Observational: true, _type: value}
			}
		}
	}
	return expr
}

// observedReferenceOperand recovers the reference operand behind a
// compiler-inserted observational load, letting reference-aware contexts
// (pointer equality) undo the referent read.
func observedReferenceOperand(expr Expression) (Expression, bool) {
	if load, ok := expr.(*DerefExpr); ok && load.Observational {
		return load.Operand, true
	}
	return nil, false
}

// equalityReferenceOperand recognizes a reference operand for pointer
// identity comparison: an observationally loaded Ard reference or a foreign
// pointer value, which is never observationally wrapped. Ard-owned and
// foreign references follow the same equality rule (ADR 0057).
func equalityReferenceOperand(expr Expression) (Expression, bool) {
	if ref, ok := observedReferenceOperand(expr); ok {
		return ref, true
	}
	if isPointerForeign(expr.Type()) {
		return expr, true
	}
	return nil, false
}

func referenceReferentImplementsTrait(referent Type, trait *Trait) bool {
	referent = derefType(referent)
	switch referent.(type) {
	case *StructDef, StructDef, *Enum, Enum:
		return referent.hasTrait(trait)
	default:
		return false
	}
}

func referenceIdentityTypesComparable(left, right Type) bool {
	if strictEqualTypes(left, right) {
		return true
	}
	leftRef := pointerAsMutableRef(left)
	rightRef := pointerAsMutableRef(right)
	if leftRef == nil || rightRef == nil {
		return false
	}
	// Read-only and writable pointers to the same referent compare by
	// identity (ADR 0073).
	if strictEqualTypes(leftRef.Of(), rightRef.Of()) {
		return true
	}
	if trait, ok := leftRef.Of().(*Trait); ok && referenceReferentImplementsTrait(rightRef.Of(), trait) {
		return true
	}
	if trait, ok := rightRef.Of().(*Trait); ok && referenceReferentImplementsTrait(leftRef.Of(), trait) {
		return true
	}
	return false
}

func expressionBindingSpan(expr Expression) *SourceSpan {
	var span SourceSpan
	switch e := expr.(type) {
	case *Variable:
		span = e.sym.declaredAt
	case Variable:
		span = e.sym.declaredAt
	case *InstanceProperty:
		return expressionBindingSpan(e.Subject)
	case *ForeignFieldAccess:
		return expressionBindingSpan(e.Subject)
	case *MutableRefExpr:
		return expressionBindingSpan(e.Operand)
	case *ListMethod:
		if e.Kind == ListIndex {
			return expressionBindingSpan(e.Subject)
		}
	}
	if span.FilePath == "" {
		return nil
	}
	return &span
}

func (c Checker) isMutable(expr Expression) bool {
	switch e := expr.(type) {
	case *MutableRefExpr:
		return true
	case *Variable:
		// A value whose type is a mutable reference is itself mutable through the
		// reference, regardless of whether the binding is reassignable (ADR 0031).
		// Mirrors the InstanceProperty case so a `mut T` value is usable wherever a
		// `mut T` is expected (fields, params, mutating methods).
		if _, ok := mutableRefBase(e.sym.Type); ok {
			return true
		}
		if isPointerForeign(e.sym.Type) {
			return true
		}
		return e.sym.mutable
	case *InstanceProperty:
		if _, ok := mutableRefBase(e._type); ok {
			return true
		}
		if isPointerForeign(e._type) {
			return true
		}
		return c.isMutable(e.Subject)
	case *ForeignFieldAccess:
		return c.isMutable(e.Subject)
	}
	return false
}

type Checker struct {
	// imported marks the check of a module another module imports, rather
	// than of the program's root.
	imported    bool
	diagnostics []Diagnostic
	// pendingAdvice and functionValues serve advice that holds only while
	// a binding, or a named function as a value, is not used again
	// (adviseUnlessUsed).
	pendingAdvice                     map[any][]pendingAdvice
	functionValues                    map[string]bool
	input                             *parse.Program
	scope                             *SymbolTable
	filePath                          string
	modulePath                        string
	program                           *Program
	importedTraitAmbiguity            map[traitAmbiguityQuery]bool
	moduleResolver                    *ModuleResolver
	options                           CheckOptions
	expectedExpr                      Type
	nameConflictingTopLevelStatements map[parse.Statement]bool
	topLevelStructDeclarations        map[string]*parse.StructDefinition
	topLevelTypeAliases               map[string]*parse.TypeDeclaration
	hoistedTopLevelFunctions          map[*parse.FunctionDeclaration]*FunctionDef
	topLevelFunctions                 map[*parse.FunctionDeclaration]bool
	// json is what the compiler has written for the module's calls of
	// json::encode and json::decode, once there is one.
	json                          *jsonDerivation
	topLevelStaticFunctions       map[*parse.StaticFunctionDeclaration]bool
	preparedInherentMethods       map[*parse.FunctionDeclaration]preparedInherentMethod
	preparedTraitMethods          map[*parse.FunctionDeclaration]preparedTraitMethod
	resolvingTopLevelStructs      map[string]bool
	resolvedTopLevelStructs       map[string]bool
	resolvingTopLevelAliases      map[string]bool
	resolvingTopLevelAliasEdges   []typeAliasResolutionEdge
	resolvingTopLevelAliasNames   []string
	recursiveTopLevelAliases      map[string]bool
	resolvedTopLevelAliases       map[string]bool
	genericContextStack           []map[string]bool
	methodGenericAllowlist        []map[string]bool
	discardExprContext            bool
	matchArmDiscardContext        bool
	deferredWorkDepth             int
	reportedMapKeyErrors          map[parse.Location]bool
	removedPointerSyntax          map[removedPointerSyntaxKey]int
	emptyCollectionBinding        *collectionBindingContext
	goTypesContext                *gotypes.Context
	spans                         *SpanIndex
	nextCallInferenceID           uint64
	expectedCallExpectation       *typeExpectation
	functionValueExpectation      *genericFunctionValueExpectation
	deferReceiverTypeCompleteness bool
	foreignABIParameters          map[*parse.FunctionDeclaration][]ForeignParameterABI
	moduleFiles                   map[string]string
	constraintFunctionStack       []*FunctionDef
	genericConstraintCalls        []genericConstraintCall
	genericTraitConstraintChecks  []genericTraitConstraintCheck
	// constants holds the value of each folded constant integer
	// expression (constant_fold.go).
	constants map[Expression]*big.Int
	// silentFailures counts failures that propagate an already reported error
	// without a new diagnostic (ADR 0074).
	silentFailures int
	// failedImports are the names of this module's imports that did not
	// load: the import was reported where it is written, or the module's own
	// errors were. What the module names through them is not reported again.
	failedImports map[string]bool
	// platformIssues are #platform attribute and sibling errors found while
	// selecting the module's declarations (ADR 0082).
	platformIssues []platformIssue
	// platformIntBits caches the target architecture's int width.
	platformIntBits int
}

func New(filePath string, input *parse.Program, moduleResolver *ModuleResolver, options ...CheckOptions) *Checker {
	rootScope := makeScope(nil)
	checkOptions := normalizeCheckOptions(options)
	modulePath := filePath
	if checkOptions.ModulePath != "" {
		modulePath = checkOptions.ModulePath
	}
	c := &Checker{
		diagnostics:    []Diagnostic{},
		filePath:       filePath,
		modulePath:     modulePath,
		moduleResolver: moduleResolver,
		options:        checkOptions,
		program: &Program{
			FilePath:              filePath,
			Imports:               map[string]Module{},
			GoImports:             map[string]*GoPackage{},
			Statements:            []Statement{},
			StructMethods:         map[MethodOwner]map[string]*FunctionDef{},
			InherentMethods:       map[MethodOwner]map[string]*FunctionDef{},
			TraitMethods:          map[TraitMethodOwner]map[string]*FunctionDef{},
			AmbiguousTraitMethods: map[MethodOwner]map[string]bool{},
			RequiredGoMethods:     map[MethodOwner]map[string]*FunctionDef{},
			ForeignInterfaceImpls: map[MethodOwner][]*ForeignType{},
		},
		scope:                   &rootScope,
		goTypesContext:          gotypes.NewContext(),
		foreignABIParameters:    map[*parse.FunctionDeclaration][]ForeignParameterABI{},
		topLevelFunctions:       map[*parse.FunctionDeclaration]bool{},
		topLevelStaticFunctions: map[*parse.StaticFunctionDeclaration]bool{},
		preparedInherentMethods: map[*parse.FunctionDeclaration]preparedInherentMethod{},
		preparedTraitMethods:    map[*parse.FunctionDeclaration]preparedTraitMethod{},
		constraintFunctionStack: []*FunctionDef{},
		genericConstraintCalls:  []genericConstraintCall{},
	}
	if checkOptions.RecordSpans {
		c.spans = &SpanIndex{}
		c.moduleFiles = map[string]string{}
	}
	// Declarations and `use` lines for other platforms are removed before
	// anything else sees the module (ADR 0082).
	if analysis := AnalyzePlatforms(input); analysis != nil {
		c.platformIssues = analysis.issues
		input = analysis.Select(input, c.targetPlatform())
	}
	c.input = input
	for _, stmt := range input.Statements {
		switch def := stmt.(type) {
		case *parse.FunctionDeclaration:
			c.topLevelFunctions[def] = true
		case *parse.StaticFunctionDeclaration:
			c.topLevelStaticFunctions[def] = true
		}
	}

	return c
}

func (c *Checker) typeOwnerPath() string {
	if c.moduleResolver == nil && !strings.HasPrefix(c.modulePath, "ard/") {
		return ""
	}
	return c.modulePath
}

func (c *Checker) HasErrors() bool {
	return c.hasErrorsSince(0)
}

// hasErrorsSince reports whether an error diagnostic was added at or after the
// given diagnostics index.
func (c *Checker) hasErrorsSince(start int) bool {
	for _, diagnostic := range c.diagnostics[start:] {
		if diagnostic.Kind == Error {
			return true
		}
	}
	return false
}

func (c *Checker) Diagnostics() []Diagnostic {
	return c.diagnostics
}

// IsTopLevelDeclaration reports whether a module-level statement is a
// declaration. Only declarations may appear at the top level of a module;
// executable statements belong in `main` or another function (#533).
func IsTopLevelDeclaration(stmt parse.Statement) bool {
	if isTopLevelTypeDeclaration(stmt) {
		return true
	}
	switch stmt.(type) {
	case *parse.FunctionDeclaration, *parse.StaticFunctionDeclaration, *parse.VariableDeclaration,
		*parse.ImplBlock, *parse.TraitImplementation, *parse.Comment:
		return true
	default:
		return false
	}
}

func (c *Checker) planTraitGoInterfaces() {
	type methodKey struct {
		target Type
		method string
	}
	type methodPlan struct {
		count  int
		traits map[*Trait]bool
	}
	type sourceMethodKey struct {
		owner  MethodOwner
		method string
	}
	plans := map[methodKey]*methodPlan{}
	traitProviders := map[sourceMethodKey]map[*Trait]bool{}
	requiredGoProviders := map[sourceMethodKey]bool{}
	record := func(target Type, method string, trait *Trait) {
		if target == nil {
			return
		}
		key := methodKey{target: target, method: goname.NaturalIdentifier(method, true)}
		plan := plans[key]
		if plan == nil {
			plan = &methodPlan{traits: map[*Trait]bool{}}
			plans[key] = plan
		}
		plan.count++
		if trait != nil {
			plan.traits[trait] = true
			if owner, ok := MethodOwnerForType(target); ok {
				key := sourceMethodKey{owner: owner, method: method}
				providers := traitProviders[key]
				if providers == nil {
					providers = map[*Trait]bool{}
					traitProviders[key] = providers
				}
				providers[trait] = true
			}
		}
	}

	for _, statement := range c.input.Statements {
		switch implementation := statement.(type) {
		case *parse.ImplBlock:
			targetSymbol, _ := c.scope.get(implementation.Target.Name)
			for _, method := range implementation.Methods {
				if targetSymbol != nil {
					record(targetSymbol.Type, method.Name, nil)
				}
			}
		case *parse.TraitImplementation:
			targetSymbol, ok := c.scope.get(implementation.ForType.Name)
			trait := c.resolveTraitImplementationContract(implementation.Trait)
			if trait == nil {
				if ok && c.resolveForeignInterfaceImplementationContract(implementation.Trait) != nil {
					owner, hasOwner := MethodOwnerForType(targetSymbol.Type)
					for _, method := range implementation.Methods {
						record(targetSymbol.Type, method.Name, nil)
						if hasOwner {
							requiredGoProviders[sourceMethodKey{owner: owner, method: method.Name}] = true
						}
					}
				}
				continue
			}
			for _, method := range implementation.Methods {
				if ok {
					record(targetSymbol.Type, method.Name, trait)
				}
			}
			if !ok {
				continue
			}
			target, ok := targetSymbol.Type.(*StructDef)
			if !ok || IsBuiltinError(trait) {
				continue
			}
			for _, method := range trait.GetMethods() {
				methodName := goname.NaturalIdentifier(method.Name, true)
				if methodName == "MarshalJSONTo" || methodName == "UnmarshalJSONFrom" {
					trait.goInterfaceFallback = true
				}
				for fieldName := range target.Fields {
					if goname.NaturalIdentifier(fieldName, true) == methodName {
						trait.goInterfaceFallback = true
						break
					}
				}
			}
		}
	}
	for _, plan := range plans {
		if plan.count < 2 {
			continue
		}
		for trait := range plan.traits {
			if !IsBuiltinError(trait) {
				trait.goInterfaceFallback = true
			}
		}
	}
	for key, providers := range traitProviders {
		if len(providers) > 1 || len(providers) > 0 && requiredGoProviders[key] {
			c.program.MarkAmbiguousTraitMethod(key.owner, key.method)
		}
	}
}

func (c *Checker) resolveForeignInterfaceImplementationContract(name parse.Expression) *ForeignType {
	property, ok := name.(parse.StaticProperty)
	if !ok {
		return nil
	}
	target, ok := property.Target.(*parse.Identifier)
	if !ok {
		return nil
	}
	member, ok := property.Property.(*parse.Identifier)
	if !ok {
		return nil
	}
	pkg := c.program.GoImports[target.Name]
	if pkg == nil {
		return nil
	}
	contract, ok := pkg.Types[member.Name].(*ForeignType)
	if !ok || !contract.Interface {
		return nil
	}
	return contract
}

func (c *Checker) resolveTraitImplementationContract(name parse.Expression) *Trait {
	var symbol Symbol
	switch value := name.(type) {
	case parse.Identifier:
		if resolved, ok := c.scope.get(value.Name); ok {
			symbol = *resolved
		} else if value.Name == "Error" {
			symbol = Symbol{Name: "Error", Type: BuiltinError}
		}
	case parse.StaticProperty:
		target, ok := value.Target.(*parse.Identifier)
		if !ok {
			return nil
		}
		module := c.resolveModule(target.Name)
		property, ok := value.Property.(*parse.Identifier)
		if module == nil || !ok {
			return nil
		}
		symbol = module.Get(property.Name)
	}
	trait, _ := symbol.Type.(*Trait)
	return trait
}

func (c *Checker) Check() {
	c.importedTraitAmbiguity = nil
	c.addPlatformIssues(c.platformIssues)
	c.primeGoResolver()
	seenImportAliases := map[string]parse.Location{}
	for _, imp := range c.input.Imports {
		if imp.Name == "_" {
			// Imported for its #init functions alone (ADR 0093). Nothing
			// refers to it by name, so several may share the name.
			imp.Name = "_" + imp.Path
		}
		if original, dup := seenImportAliases[imp.Name]; dup {
			c.addDiagnostic(duplicateImportDiagnostic{
				Name:           imp.Name,
				StatementStart: imp.GetStart(),
				DuplicateSpan:  c.sourceSpan(imp.PathLocation),
				OriginalSpan:   c.sourceSpan(original),
			}.build())
			continue
		}
		seenImportAliases[imp.Name] = imp.PathLocation

		if imp.Kind == parse.ImportKindC || imp.Path == CModulePath {
			if pkg := c.resolveCImport(imp); pkg != nil {
				c.program.GoImports[imp.Name] = pkg
			}
			continue
		}

		if imp.Kind == parse.ImportKindGo {
			goImportPath := imp.Path
			if c.moduleResolver != nil {
				var err error
				goImportPath, err = c.moduleResolver.resolveGoImportPath(c.modulePath, imp.Path)
				if err != nil {
					c.addDiagnostic(goImportResolutionDiagnostic{
						Path:  imp.Path,
						Cause: err.Error(),
						Span:  c.sourceSpan(imp.PathLocation),
					}.build())
					continue
				}
			}
			pkg, err := c.options.GoResolver.ResolveGoPackage(goImportPath)
			if err != nil {
				c.addDiagnostic(goImportResolutionDiagnostic{
					Path:  imp.Path,
					Cause: err.Error(),
					Span:  c.sourceSpan(imp.PathLocation),
				}.build())
				continue
			}
			c.program.GoImports[imp.Name] = pkg
			continue
		}

		if imp.Path == BuildModulePath {
			if c.moduleResolver == nil {
				c.addUnresolvedReference(unknownModule, imp.Path, imp.GetLocation())
				continue
			}
			mod, err := c.moduleResolver.resolveBuildModule(c.modulePath, c.filePath)
			if err != nil {
				c.addDiagnostic(ardImportResolutionDiagnostic{Path: imp.Path, Cause: err.Error(), Span: c.sourceSpan(imp.PathLocation)}.build())
				continue
			}
			c.program.Imports[imp.Name] = mod
		} else if strings.HasPrefix(imp.Path, "ard/") {
			// Handle standard library imports
			if imp.Path == "ard/async" && c.options.DisableAsync {
				c.addDiagnostic(ardImportResolutionDiagnostic{Path: imp.Path, Cause: "ard/async is disabled by the host", Span: c.sourceSpan(imp.PathLocation)}.build())
				continue
			}
			if pkg, ok := c.options.TargetModules.runtimeFor(imp.Path, c.options); ok {
				c.program.GoImports[imp.Name] = pkg
			} else if mod, diagnostics, ok := c.options.TargetModules.load(imp.Path, c.targetModuleOptions(), c.singleOwnerValues()); ok {
				// The module ships with the compiler, so a fault in it is
				// the compiler's; it is still reported rather than hidden.
				c.diagnostics = append(c.diagnostics, diagnostics...)
				if mod != nil {
					c.program.Imports[imp.Name] = mod
				}
			} else if mod, ok := findInStdLib(imp.Path, c.namedPlatform()); ok {
				c.program.Imports[imp.Name] = mod
			} else {
				c.addUnresolvedReference(unknownModule, imp.Path, imp.GetLocation())
			}
		} else {
			// Handle user module imports
			if c.moduleResolver == nil {
				c.addDiagnostic(ardImportResolutionDiagnostic{
					Path:  imp.Path,
					Cause: "user modules require a module resolver",
					Span:  c.sourceSpan(imp.PathLocation),
				}.build())
				continue
			}

			resolved, err := c.moduleResolver.ResolveImport(c.modulePath, imp.Path)
			if err != nil {
				c.addDiagnostic(ardImportResolutionDiagnostic{
					Path:  imp.Path,
					Cause: err.Error(),
					Span:  c.sourceSpan(imp.PathLocation),
				}.build())
				continue
			}
			filePath := filepath.Clean(resolved.FilePath)

			// Check if module is already cached
			if cachedModule, ok := c.moduleResolver.moduleCache[filePath]; ok {
				c.program.Imports[imp.Name] = cachedModule
				continue
			}
			if c.moduleResolver.failedModules[filePath] {
				continue
			}
			if slices.Contains(c.moduleResolver.loadingChain, resolved.ModulePath) {
				chain := append(append([]string{}, c.moduleResolver.loadingChain...), resolved.ModulePath)
				c.addDiagnostic(circularImportDiagnostic{
					Chain:       chain,
					ClosingSpan: c.sourceSpan(imp.PathLocation),
				}.build())
				continue
			}
			c.moduleResolver.loadingChain = append(c.moduleResolver.loadingChain, resolved.ModulePath)

			// Load and parse the module file using the resolved package context.
			ast, err := c.moduleResolver.LoadModuleFile(filePath)
			if err != nil {
				c.moduleResolver.loadingChain = c.moduleResolver.loadingChain[:len(c.moduleResolver.loadingChain)-1]
				c.addDiagnostic(moduleLoadDiagnostic{
					ImportPath: imp.Path,
					TargetFile: filePath,
					Cause:      err.Error(),
					ImportSpan: c.sourceSpan(imp.PathLocation),
					Faults:     parseFaults(err),
				}.build())
				continue
			}

			// Type-check the imported module
			importOptions := c.options
			userModule, diagnostics := check(ast, c.moduleResolver, filePath, resolved.ModulePath, importOptions)
			c.moduleResolver.loadingChain = c.moduleResolver.loadingChain[:len(c.moduleResolver.loadingChain)-1]
			if len(diagnostics) > 0 {
				// Add all diagnostics from the imported module
				hasErrors := false
				dependency, isDependency := c.moduleResolver.DependencyPackageName(resolved.PackageID)
				for _, diag := range diagnostics {
					diag = reanchorCircularImportDiagnostic(diag, c.sourceSpan(imp.PathLocation))
					if isDependency && diag.Dependency == "" {
						diag.Dependency = dependency
					}
					c.diagnostics = append(c.diagnostics, diag)
					hasErrors = hasErrors || diag.Kind == Error
				}
				if hasErrors {
					if c.moduleResolver.failedModules == nil {
						c.moduleResolver.failedModules = map[string]bool{}
					}
					c.moduleResolver.failedModules[filePath] = true
					continue
				}
			}

			// Set the correct module path for the module
			if um, ok := userModule.(*UserModule); ok {
				um.setFilePath(resolved.ModulePath)
			}
			if c.moduleFiles != nil {
				c.moduleFiles[resolved.ModulePath] = filePath
			}

			// Cache and add to imports
			c.moduleResolver.moduleCache[filePath] = userModule
			c.program.Imports[imp.Name] = userModule
		}
	}

	for _, imp := range c.input.Imports {
		if imp.Name == "_" {
			// Nothing refers to an import named _ (ADR 0093).
			continue
		}
		if c.program.Imports[imp.Name] != nil || c.program.GoImports[imp.Name] != nil {
			continue
		}
		if c.failedImports == nil {
			c.failedImports = map[string]bool{}
		}
		c.failedImports[imp.Name] = true
	}

	// Auto-import prelude modules (only for non-std lib)
	if !strings.HasPrefix(c.filePath, "ard/") {
		if mod, ok := findInStdLib("ard/int", c.namedPlatform()); ok {
			c.program.Imports["Int"] = mod
		}
		if mod, ok := findInStdLib("ard/byte", c.namedPlatform()); ok {
			c.program.Imports["Byte"] = mod
		}
		if mod, ok := findInStdLib("ard/rune", c.namedPlatform()); ok {
			c.program.Imports["Rune"] = mod
		}
		if mod, ok := findInStdLib("ard/list", c.namedPlatform()); ok {
			c.program.Imports["List"] = mod
		}
		if mod, ok := findInStdLib("ard/map", c.namedPlatform()); ok {
			c.program.Imports["Map"] = mod
		}
		if mod, ok := findInStdLib("ard/string", c.namedPlatform()); ok {
			c.program.Imports["Str"] = mod
		}
	}

	// Imported programs have finished checking; their ambiguity tables are stable.
	c.importedTraitAmbiguity = make(map[traitAmbiguityQuery]bool)
	c.hoistTopLevelTypeDeclarations()
	c.predeclareTopLevelTypeAliases()
	c.populateTopLevelTypeDefinitions()
	c.prepareTraitImplementationConformance()
	c.planTraitGoInterfaces()
	c.prepareTraitImplSignatures()
	c.prepareInherentImplSignatures()
	c.hoistTopLevelFunctionSignatures()

	for i := range c.input.Statements {
		if stmt := c.checkedTopLevelTypeStatement(c.input.Statements[i]); stmt != nil {
			c.program.Statements = append(c.program.Statements, *stmt)
			continue
		}
		if isTopLevelTypeDeclaration(c.input.Statements[i]) {
			continue
		}
		if !IsTopLevelDeclaration(c.input.Statements[i]) {
			_, destructuring := c.input.Statements[i].(*parse.TupleDestructure)
			c.addDiagnostic(topLevelStatementDiagnostic{Span: c.sourceSpan(c.input.Statements[i].GetLocation()), Destructuring: destructuring}.build())
			continue
		}
		if stmt := c.checkStmt(&c.input.Statements[i]); stmt != nil {
			c.program.Statements = append(c.program.Statements, *stmt)
		}
	}

	c.checkGeneratedJSON()

	c.finalizeComparableConstraints()
	c.finalizeCopyConstraints()
	c.validateTopLevelTypeAliases()
	c.checkStructFieldMapKeyTypes()
	c.checkRecursiveStructLayouts()
	c.checkGenericInstantiationCycles()
	c.validatePublicAPI()
	c.checkExportAttributes()
	c.checkInitAttributes()
	if !c.imported {
		c.checkDuplicateExports()
	}

	// now that we're done with the aliases, use module paths for the import keys
	for alias, mod := range c.program.Imports {
		delete(c.program.Imports, alias)
		c.program.Imports[mod.Path()] = mod
	}
}

func (c *Checker) scanForUnresolvedGenerics() {
	for _, stmt := range c.program.Statements {
		if stmt.Expr == nil {
			continue
		}

		if typeVar, ok := stmt.Expr.Type().(*TypeVar); ok && typeVar.actual == nil {
			loc := parse.Location{}
			if locatable, ok := stmt.Expr.(interface{ GetLocation() parse.Location }); ok {
				loc = locatable.GetLocation()
			}

			c.addDiagnostic(unresolvedGenericDiagnostic{Generic: typeVar.String(), Span: c.sourceSpan(loc)}.build())
			break
		}
	}
}

// This should only be called after .Check()
// The returned module could be problematic if there are diagnostic errors.
func (c *Checker) Module() Module {
	return NewUserModule(c.modulePath, c.program, c.scope, c.typeAliasVisibility())
}

// check is an internal helper for recursive module checking.
// Use New() + Check() + Module() for the public API.
func check(input *parse.Program, moduleResolver *ModuleResolver, filePath string, modulePath string, options CheckOptions) (Module, []Diagnostic) {
	c := New(filePath, input, moduleResolver, options)
	c.modulePath = modulePath
	c.imported = true

	c.Check()

	return c.Module(), c.diagnostics
}

func (c *Checker) addError(msg string, location parse.Location) {
	c.diagnostics = append(c.diagnostics, NewDiagnostic(Error, msg, c.filePath, location))
}

func (c *Checker) addInvalidMatchPattern(message string, location parse.Location, label string) {
	c.addDiagnostic(invalidMatchPatternDiagnostic{LegacyMessage: message, Span: c.sourceSpan(location), Label: label}.build())
}

func (c *Checker) addInvalidForeignTypePattern(message string, location parse.Location, label string) {
	c.addDiagnostic(invalidForeignTypePatternDiagnostic{LegacyMessage: message, Span: c.sourceSpan(location), Label: label}.build())
}

func (c *Checker) addDuplicateMatchArm(kind DiagnosticKind, message string, location parse.Location, original *SourceSpan) {
	c.addDiagnostic(duplicateMatchArmDiagnostic{Kind: kind, LegacyMessage: message, Span: c.sourceSpan(location), OriginalSpan: original}.build())
}

func (c *Checker) addNonExhaustiveMatch(message string, location parse.Location, label string) {
	c.addDiagnostic(nonExhaustiveMatchDiagnostic{LegacyMessage: message, Span: c.sourceSpan(location), Label: label}.build())
}

// addEmptyMatch reports a match or select whose braces hold no cases.
func (c *Checker) addEmptyMatch(construct string, braces parse.Location) {
	c.addDiagnostic(emptyMatchDiagnostic{Construct: construct, Span: c.sourceSpan(braces)}.build())
}

func (c *Checker) addInvalidSelectArm(message string, location parse.Location, label string) {
	c.addDiagnostic(invalidSelectArmDiagnostic{LegacyMessage: message, Span: c.sourceSpan(location), Label: label}.build())
}

func (c *Checker) addWarning(msg string, location parse.Location) {
	c.diagnostics = append(c.diagnostics, NewDiagnostic(Warn, msg, c.filePath, location))
}

func (c *Checker) addDiagnostic(diagnostic Diagnostic) {
	c.diagnostics = append(c.diagnostics, diagnostic)
}

func (c *Checker) sourceSpan(location parse.Location) SourceSpan {
	return SourceSpan{FilePath: c.filePath, Location: location}
}

func (c *Checker) sourceSpanPtr(location parse.Location) *SourceSpan {
	span := c.sourceSpan(location)
	return &span
}

func sourceSpanIfPresent(span SourceSpan) *SourceSpan {
	if span.FilePath == "" {
		return nil
	}
	return &span
}

func declaredTypeLocation(declared parse.DeclaredType, fallback parse.Location) parse.Location {
	if declared == nil {
		return fallback
	}
	return declared.GetLocation()
}

func (c *Checker) addNonCallable(name string, location parse.Location, declaration *SourceSpan, style nonCallableLegacyStyle) {
	c.addDiagnostic(nonCallableDiagnostic{Name: name, Span: c.sourceSpan(location), DeclarationSpan: declaration, LegacyStyle: style}.build())
}

func (c *Checker) addExpectedType(name string, location parse.Location) {
	c.addDiagnostic(symbolKindDiagnostic{Name: name, Span: c.sourceSpan(location), ExpectedType: true}.build())
}

func (c *Checker) addExpectedValue(name string, location parse.Location) {
	c.addDiagnostic(symbolKindDiagnostic{Name: name, Span: c.sourceSpan(location)}.build())
}

func (c *Checker) addArgumentCount(expected string, actual int, location parse.Location, legacyMessage string) {
	c.addDiagnostic(argumentCountDiagnostic{Expected: expected, Actual: actual, Span: c.sourceSpan(location), LegacyMessage: legacyMessage}.build())
}

func (c *Checker) addMissingArgument(parameter Parameter, location parse.Location) {
	c.addDiagnostic(missingArgumentDiagnostic{Parameter: parameter, Span: c.sourceSpan(location)}.build())
}

func (c *Checker) addUnknownNamedArgument(name string, location parse.Location, legacyMessage string) {
	c.addDiagnostic(argumentBindingDiagnostic{Kind: unknownNamedArgument, Name: name, Span: c.sourceSpan(location), LegacyMessage: legacyMessage}.build())
}

func (c *Checker) addNamedArgumentsUnsupported(targetKind string, location parse.Location) {
	c.addDiagnostic(namedArgumentsUnsupportedDiagnostic{TargetKind: targetKind, Span: c.sourceSpan(location)}.build())
}

func (c *Checker) addInvalidFunctionTypeArguments(name string, expected int, actual int, takesTypeArgs bool, location parse.Location, legacyMessage string) {
	c.addDiagnostic(invalidFunctionTypeArgumentsDiagnostic{Name: name, Expected: expected, Actual: actual, TakesTypeArgs: takesTypeArgs, Span: c.sourceSpan(location), LegacyMessage: legacyMessage}.build())
}

func (c *Checker) addTypeMismatch(expected Type, actual Type, location parse.Location) {
	c.addTypeMismatchWithLegacy(expected, actual, "", location)
}

func referenceReferentType(reference Type) (Type, bool) {
	if mutable, ok := reference.(*MutableRef); ok {
		return mutable.Of(), true
	}
	if foreign, ok := reference.(*ForeignType); ok && foreign.Pointer {
		value := *foreign
		value.Pointer = false
		return &value, true
	}
	return nil, false
}

func (c *Checker) referenceDestinationMatches(expected Type, actual Type) bool {
	referent, ok := referenceReferentType(expected)
	return ok && !isReferenceType(actual) && c.areCompatible(referent, actual)
}

func (c *Checker) referenceValueMatches(expected Type, actual Type) bool {
	referent, ok := referenceReferentType(actual)
	return ok && !isReferenceType(expected) && c.areCompatible(expected, referent)
}

func appendTypeExpectation(diagnostic Diagnostic, expected Type, expectation *typeExpectation) Diagnostic {
	if expectation == nil {
		return diagnostic
	}
	message := fmt.Sprintf("this requires `%s`", expected)
	switch expectation.Kind {
	case expectationAnnotation:
		message = fmt.Sprintf("this annotation requires `%s`", expected)
	case expectationReturnAnnotation:
		message = fmt.Sprintf("this return annotation requires `%s`", expected)
	}
	diagnostic.Secondary = append(diagnostic.Secondary, DiagnosticLabel{Span: expectation.Span, Message: message})
	return diagnostic
}

func (c *Checker) buildTypeMismatch(d typeMismatchDiagnostic) Diagnostic {
	if c.referenceDestinationMatches(d.Expected, d.Actual) {
		diagnostic := referenceDestinationDiagnostic{Expected: d.Expected, Actual: d.Actual, Span: d.ActualSpan}.build()
		return appendTypeExpectation(diagnostic, d.Expected, d.Expectation)
	}
	if c.referenceValueMatches(d.Expected, d.Actual) {
		diagnostic := referenceValueMaterializationDiagnostic{Expected: d.Expected, Actual: d.Actual, Span: d.ActualSpan}.build()
		return appendTypeExpectation(diagnostic, d.Expected, d.Expectation)
	}
	return d.build()
}

func (c *Checker) addTypeMismatchWithLegacy(expected Type, actual Type, legacyMessage string, location parse.Location) {
	c.addDiagnostic(c.buildTypeMismatch(typeMismatchDiagnostic{
		Expected:      expected,
		Actual:        actual,
		ActualSpan:    c.sourceSpan(location),
		LegacyMessage: legacyMessage,
	}))
}

func (c *Checker) addMissingTypeArguments(typeName string, location parse.Location) {
	c.addDiagnostic(missingTypeArgumentsDiagnostic{TypeName: typeName, Span: c.sourceSpan(location)}.build())
}

func (c *Checker) addIncorrectTypeArgumentCount(expected int, actual int, legacyMessage string, location parse.Location) {
	c.addDiagnostic(incorrectTypeArgumentCountDiagnostic{
		Expected:      expected,
		Actual:        actual,
		LegacyMessage: legacyMessage,
		Span:          c.sourceSpan(location),
	}.build())
}

func (c *Checker) addMethodIntroducedGeneric(name string, reason methodIntroducedGenericReason, location parse.Location) {
	c.addDiagnostic(methodIntroducedGenericDiagnostic{Name: name, Reason: reason, Span: c.sourceSpan(location)}.build())
}

func (c *Checker) addIncorrectArgumentType(legacyMessage string, expected Type, actual Type, argumentLocation parse.Location, parameter Parameter, requiresMutable bool, related ...DiagnosticLabel) {
	var parameterSpan *SourceSpan
	if parameter.declaredAt.FilePath != "" {
		span := parameter.declaredAt
		parameterSpan = &span
	}
	if c.referenceValueMatches(expected, actual) {
		diagnostic := referenceValueMaterializationDiagnostic{Expected: expected, Actual: actual, Span: c.sourceSpan(argumentLocation)}.build()
		if parameterSpan != nil {
			diagnostic.Secondary = append(diagnostic.Secondary, DiagnosticLabel{Span: *parameterSpan, Message: fmt.Sprintf("parameter `%s` expects `%s`", parameter.Name, formatTypeForDisplay(expected))})
		}
		if len(related) > 0 {
			diagnostic.Secondary = append(related, diagnostic.Secondary...)
		}
		c.addDiagnostic(diagnostic)
		return
	}
	if c.referenceDestinationMatches(expected, actual) {
		requiresMutable = true
	} else if requiresMutable {
		// A reference-shaped parameter with an incompatible referent is an
		// ordinary type mismatch; suggesting only `mut` would not fix it.
		requiresMutable = false
	}
	diagnostic := incorrectArgumentTypeDiagnostic{
		LegacyMessage:   legacyMessage,
		Expected:        expected,
		Actual:          actual,
		ArgumentSpan:    c.sourceSpan(argumentLocation),
		ParameterName:   parameter.Name,
		ParameterSpan:   parameterSpan,
		RequiresMutable: requiresMutable,
	}.build()
	if len(related) > 0 {
		diagnostic.Secondary = append(related, diagnostic.Secondary...)
	}
	c.addDiagnostic(diagnostic)
}

// unresolvedType is the type of a type annotation that failed. Its error is
// reported, here or by the parser, so it is the error type, from which
// nothing is reported again (ADR 0074): a struct with such a field is not
// made generic by it, and reading the field is not an error.
func (c *Checker) unresolvedType() Type {
	c.failSilently()
	return invalidType
}

// failedImport reports whether name is an import that did not load, whose
// failure is already reported. A reference through it fails silently.
func (c *Checker) failedImport(name string) bool {
	return c.failedImports[name]
}

func (c *Checker) resolveModule(name string) Module {
	if mod, ok := c.program.Imports[name]; ok {
		return mod
	}

	if mod, ok := prelude[name]; ok {
		return mod
	}

	return nil
}

func (c *Checker) findModuleByPath(path string) Module {
	for _, mod := range c.program.Imports {
		if mod.Path() == path {
			return mod
		}
	}

	return nil
}

type staticOwner struct {
	typ             Type
	typeDeclaration bool
}

// resolveStaticOwner resolves the intermediate owner in a nested static path
// such as types::Command::help. The owner is a namespace qualifier, not a
// runtime expression, so module type declarations must not pass through
// value-position checking.
func (c *Checker) resolveStaticOwner(target *parse.StaticProperty) (staticOwner, bool) {
	moduleName, moduleOK := target.Target.(*parse.Identifier)
	member, memberOK := target.Property.(*parse.Identifier)
	if !moduleOK || !memberOK {
		checked := c.checkExpr(target)
		if checked == nil {
			return staticOwner{}, false
		}
		return staticOwner{typ: checked.Type()}, true
	}

	mod := c.resolveModule(moduleName.Name)
	if mod == nil {
		checked := c.checkExpr(target)
		if checked == nil {
			return staticOwner{}, false
		}
		return staticOwner{typ: checked.Type()}, true
	}

	sym := mod.Get(member.Name)
	if sym.IsZero() {
		c.addUnresolvedReference(undefinedQualifiedMember, fmt.Sprintf("%s::%s", moduleName.Name, member.Name), member.GetLocation())
		return staticOwner{}, false
	}

	targetKind := TargetValue
	if sym.typeDeclaration {
		targetKind = TargetType
	}
	c.recordTarget(member, nil, SpanTarget{Kind: targetKind, Module: mod.Path(), Symbol: member.Name})
	return staticOwner{typ: sym.Type, typeDeclaration: sym.typeDeclaration}, true
}

func (c *Checker) resolveEnumVariant(enum *Enum, property *parse.Identifier, missingLocation parse.Location) Expression {
	for i := range enum.Values {
		if enum.Values[i].Name == property.Name {
			return &EnumVariant{
				enum:         enum,
				Variant:      i,
				EnumType:     enum,
				Discriminant: enum.Values[i].Value,
			}
		}
	}

	c.addUnresolvedReference(undefinedEnumVariant, fmt.Sprintf("%s::%s", enum.Name, property.Name), missingLocation)
	return nil
}

func namedTypeRequiresTypeArguments(t Type) bool {
	switch typ := t.(type) {
	case *StructDef:
		return (len(typ.GenericParams) > 0 && len(typ.TypeArgs) == 0) || hasGenericsInType(typ)
	default:
		return hasGenericsInType(typ)
	}
}

func collectGenericsFromType(t Type, params *[]string, seen map[string]bool) {
	collectGenericsIn(t, params, seen, map[*Union]bool{})
}

// collectGenericsIn is collectGenericsFromType with the unions it is inside
// of. A union may hold itself, as `type Tree = Leaf | [Tree]` does, and is
// looked through once.
func collectGenericsIn(t Type, params *[]string, seen map[string]bool, inside map[*Union]bool) {
	switch t := t.(type) {
	case *TypeVar:
		if !seen[t.name] {
			*params = append(*params, t.name)
			seen[t.name] = true
		}
	case *List:
		collectGenericsIn(t.of, params, seen, inside)
	case *Slice:
		collectGenericsIn(t.of, params, seen, inside)
	case *FixedArray:
		collectGenericsIn(t.of, params, seen, inside)
	case *MutableRef:
		collectGenericsIn(t.of, params, seen, inside)
	case *Union:
		if inside[t] {
			return
		}
		inside[t] = true
		for _, member := range t.Types {
			collectGenericsIn(member, params, seen, inside)
		}
	case *Chan:
		collectGenericsIn(t.of, params, seen, inside)
	case *Receiver:
		collectGenericsIn(t.of, params, seen, inside)
	case *Sender:
		collectGenericsIn(t.of, params, seen, inside)
	case *Map:
		collectGenericsIn(t.key, params, seen, inside)
		collectGenericsIn(t.value, params, seen, inside)
	case *FunctionDef:
		for _, p := range t.Parameters {
			collectGenericsIn(p.Type, params, seen, inside)
		}
		if t.ReturnType != nil {
			collectGenericsIn(t.ReturnType, params, seen, inside)
		}
	case *Maybe:
		collectGenericsIn(t.of, params, seen, inside)
	case *Result:
		collectGenericsIn(t.val, params, seen, inside)
		collectGenericsIn(t.err, params, seen, inside)
	case *Tuple:
		for _, element := range t.elements {
			collectGenericsIn(element, params, seen, inside)
		}
	case *ForeignType:
		for _, typeArg := range t.TypeArgs {
			collectGenericsIn(typeArg, params, seen, inside)
		}
	case *StructDef:
		if len(t.TypeArgs) == 0 {
			for _, genericName := range t.GenericParams {
				if !seen[genericName] {
					*params = append(*params, genericName)
					seen[genericName] = true
				}
			}
		}
		for _, typeArg := range t.TypeArgs {
			collectGenericsIn(typeArg, params, seen, inside)
		}
	}
}

func (c *Checker) specializeAliasedType(originalType Type, typeArgs []parse.DeclaredType, loc parse.Location) Type {
	// 1. Collect generics from the original type
	genericParams := []string{}
	seenGenerics := make(map[string]bool)
	collectGenericsFromType(originalType, &genericParams, seenGenerics)

	if IsInvalid(originalType) {
		// What it aliases failed, so whether it takes type arguments is
		// unknown; the failure is already reported.
		c.failSilently()
		return invalidType
	}
	if len(genericParams) == 0 {
		c.addDiagnostic(nonGenericTypeSpecializationDiagnostic{Span: c.sourceSpan(loc)}.build())
		return originalType
	}

	if len(typeArgs) != len(genericParams) {
		c.addIncorrectTypeArgumentCount(len(genericParams), len(typeArgs), "", loc)
		return originalType
	}

	if structDef, ok := originalType.(*StructDef); ok {
		definition := canonicalStructDefinition(structDef)
		if !c.isResolvingStructDefinition(definition) {
			c.ensureStructDefinitionResolved(definition)
		}
		genericParams = append([]string(nil), definition.GenericParams...)
		if len(typeArgs) != len(genericParams) {
			c.addIncorrectTypeArgumentCount(len(genericParams), len(typeArgs), "", loc)
			return originalType
		}
		resolvedTypeArgs := make([]Type, len(typeArgs))
		for i, typeArg := range typeArgs {
			resolvedTypeArgs[i] = c.resolveType(typeArg)
		}
		fieldPatterns := make([]Type, 0, len(structFields(definition)))
		for _, fieldType := range structFields(definition) {
			fieldPatterns = append(fieldPatterns, fieldType)
		}
		if param, actual, invalid := mutableGenericTraitArgument(fieldPatterns, genericParams, resolvedTypeArgs); invalid {
			legacy := fmt.Sprintf("Type argument %s cannot be used for $%s in %s: direct mutable generic fields cannot specialize to an Ard trait", actual, param, definition.Name)
			c.addDiagnostic(invalidStructTypeArgumentsDiagnostic{
				Struct: definition.Name, Reason: "reference_representation", Span: c.sourceSpan(loc), LegacyMessage: legacy,
			}.build())
		}
		return newStructApplication(definition, resolvedTypeArgs)
	}

	// 3. Replace generics
	specializedType := originalType
	for i, typeArg := range typeArgs {
		genericName := genericParams[i]
		resolvedArgType := c.resolveType(typeArg)
		specializedType = replaceGeneric(specializedType, genericName, resolvedArgType)
	}
	return specializedType
}

// validateMapKeyType reports a diagnostic when a map key type is not a valid Go
// map key. Map keys must be Go strictly-comparable so every Ard map lowers to a
// plain Go map (ADR 0031). Unresolved generic parameters are allowed; the
// constraint applies when they are instantiated.
func (c *Checker) validateMapKeyType(key Type, loc parse.Location) {
	c.markCurrentComparableRequirement(key, loc)
	if key == nil || isValidMapKeyType(key) {
		return
	}
	// Type annotations are resolved more than once, so dedupe by location to
	// avoid emitting the same map-key diagnostic multiple times.
	if c.reportedMapKeyErrors == nil {
		c.reportedMapKeyErrors = map[parse.Location]bool{}
	}
	if c.reportedMapKeyErrors[loc] {
		return
	}
	c.reportedMapKeyErrors[loc] = true
	c.addDiagnostic(invalidMapKeyTypeDiagnostic{KeyType: key, Span: c.sourceSpan(loc)}.build())
}

// resolveMutableTypeAnnotation resolves a `&T`, `&mut T`, or `mut Trait`
// annotation (ADR 0073). A removed `mut T` spelling for a non-trait T is
// reported and then resolved as `&mut T`. Pointer syntax always denotes a
// real pointer, so it rejects trait referents (spelled `mut Trait`) and
// pointers to pointers.
func (c *Checker) resolveMutableTypeAnnotation(annotation parse.MutableType) Type {
	inner := c.resolveType(annotation.Inner)
	if !annotation.Pointer {
		c.reportLegacyPointerType(annotation.GetLocation(), inner)
		return c.makeMutableType(inner)
	}
	if !c.validPointerReferent(inner, annotation.Inner.GetLocation()) {
		return c.unresolvedType()
	}
	if annotation.ReadOnly {
		return readOnlyPointer(c.makeMutableType(inner))
	}
	return c.makeMutableType(inner)
}

// validPointerReferent reports whether pointer syntax may target inner,
// diagnosing trait and pointer referents.
func (c *Checker) validPointerReferent(inner Type, location parse.Location) bool {
	if _, ok := inner.(*Trait); ok {
		c.addDiagnostic(pointerToTraitDiagnostic{Trait: inner, Span: c.sourceSpan(location)}.build())
		return false
	}
	if isReferenceType(inner) {
		c.addDiagnostic(pointerToPointerDiagnostic{Pointer: inner, Span: c.sourceSpan(location)}.build())
		return false
	}
	return true
}

// readOnlyPointer returns the read-only form of a writable pointer type
// (ADR 0073). Ard pointers become `&T`; pointer-shaped foreign Go types keep
// their foreign pointer form with the ReadOnly restriction, so field and
// method resolution reuse the foreign pointer machinery.
func readOnlyPointer(pointer Type) Type {
	switch typ := pointer.(type) {
	case *MutableRef:
		return MakeReadOnlyRef(typ.Of())
	case *ForeignType:
		if readOnly := typ.readOnlyPointerForm(); readOnly != nil {
			return readOnly
		}
	}
	return pointer
}

// makeMutableType resolves the pointee of a `&mut T` annotation, and of a
// removed `mut T` spelling after it is reported. A foreign Go named type's
// writable pointer form is its Go pointer form (`&mut image::Point` is
// `*image.Point`), matching how Go signatures import pointer parameters.
// Everything else, including `mut Trait`, wraps in an Ard mutable reference.
func (c *Checker) makeMutableType(inner Type) Type {
	if foreign, ok := inner.(*ForeignType); ok {
		if foreign.Pointer {
			return foreign
		}
		if pointer := foreign.PointerForm(); pointer != nil {
			return pointer
		}
	}
	return MakeMutableRef(inner)
}

// isComparableValueType reports whether a type can be compared with == / != per
// ADR 0031: only primitives and enums (and, via the caller, their nullable
// forms), plus foreign named scalars, which compare with the target's native
// ==. There is no structural equality over lists, maps, structs, unions, or
// Any.
func isComparableValueType(t Type) bool {
	if t == nil {
		return false
	}
	if isPrimitiveScalar(t) {
		return true
	}
	// A foreign named scalar (for example Go's time.Month or a status enum-like
	// type) compares with the target's native == on its scalar underlying.
	if foreign, ok := t.(*ForeignType); ok && !foreign.Pointer && foreign.Underlying != nil && isComparableValueType(foreign.Underlying) {
		return true
	}
	_, isEnum := t.(*Enum)
	return isEnum
}

type mapKeyTypeContext struct {
	seen         map[string]bool
	complexities map[*StructDef][]int
}

func isValidMapKeyType(t Type) bool {
	return isValidMapKeyTypeSeen(t, &mapKeyTypeContext{
		seen:         map[string]bool{},
		complexities: map[*StructDef][]int{},
	})
}

func isValidMapKeyTypeSeen(t Type, context *mapKeyTypeContext) bool {
	switch ty := t.(type) {
	case *TypeVar:
		if ty.actual != nil {
			return isValidMapKeyTypeSeen(ty.actual, context)
		}
		return true
	case *StructDef:
		definition := canonicalStructDefinition(ty)
		key := definition.ModulePath + "::" + ty.String()
		if context.seen[key] {
			return true
		}
		complexity := 0
		for _, arg := range ty.TypeArgs {
			complexity += mapKeyTypeComplexity(arg, map[Type]bool{})
		}
		for _, previous := range context.complexities[definition] {
			if complexity > previous {
				return false
			}
		}
		context.seen[key] = true
		context.complexities[definition] = append(context.complexities[definition], complexity)
		defer func() {
			delete(context.seen, key)
			values := context.complexities[definition]
			context.complexities[definition] = values[:len(values)-1]
		}()
		for _, field := range structFields(ty) {
			if !isValidMapKeyTypeSeen(field, context) {
				return false
			}
		}
		return true
	case *FixedArray:
		return isValidMapKeyTypeSeen(ty.Of(), context)
	case *ForeignType:
		if len(ty.TypeArgs) > 0 {
			requirement := comparableBindingRequirements(ty)
			if requirement.impossible {
				return false
			}
			provided := receiverProvidedComparableGenericNames(ty)
			for name := range requirement.generics {
				if !provided[name] {
					// The Go target cannot currently infer structural constraints
					// through an unconstrained foreign generic application.
					return false
				}
			}
			return true
		}
		return ty.GoType == nil || gotypes.Comparable(ty.GoType)
	case *Maybe, *List, *Slice, *Map, *Result, *Tuple, *Union, *FunctionDef, *Trait, *anyType, *embeddedFSType:
		return false
	default:
		return true
	}
}

func mapKeyTypeComplexity(t Type, seen map[Type]bool) int {
	if t == nil || seen[t] {
		return 0
	}
	seen[t] = true
	switch typ := t.(type) {
	case *TypeVar:
		if typ.actual != nil {
			return mapKeyTypeComplexity(typ.actual, seen)
		}
		return 0
	case *StructDef:
		total := 1
		for _, arg := range typ.TypeArgs {
			total += mapKeyTypeComplexity(arg, seen)
		}
		return total
	case *List:
		return 1 + mapKeyTypeComplexity(typ.Of(), seen)
	case *Slice:
		return 1 + mapKeyTypeComplexity(typ.Of(), seen)
	case *FixedArray:
		return 1 + mapKeyTypeComplexity(typ.Of(), seen)
	case *Map:
		return 1 + mapKeyTypeComplexity(typ.Key(), seen) + mapKeyTypeComplexity(typ.Value(), seen)
	case *Maybe:
		return 1 + mapKeyTypeComplexity(typ.Of(), seen)
	case *Result:
		return 1 + mapKeyTypeComplexity(typ.Val(), seen) + mapKeyTypeComplexity(typ.Err(), seen)
	case *Tuple:
		total := 1
		for _, element := range typ.Elements() {
			total += mapKeyTypeComplexity(element, seen)
		}
		return total
	case *MutableRef:
		return 1 + mapKeyTypeComplexity(typ.Of(), seen)
	case *Union:
		total := 1
		for _, member := range typ.Types {
			total += mapKeyTypeComplexity(member, seen)
		}
		return total
	case *FunctionDef:
		total := 1 + mapKeyTypeComplexity(typ.ReturnType, seen)
		for _, param := range typ.Parameters {
			total += mapKeyTypeComplexity(param.Type, seen)
		}
		return total
	case *ForeignType:
		total := 1
		for _, arg := range typ.TypeArgs {
			total += mapKeyTypeComplexity(arg, seen)
		}
		return total
	default:
		return 0
	}
}

func scalarTypeByName(name string) Type {
	switch name {
	case "Int":
		return Int
	case "Float64":
		return Float64
	case "Rune":
		return Rune
	case "Int8":
		return Int8
	case "Int16":
		return Int16
	case "Int32":
		return Int32
	case "Int64":
		return Int64
	case "Uint":
		return Uint
	case "Uint8":
		return Uint8
	case "Byte":
		return Byte
	case "Uint16":
		return Uint16
	case "Uint32":
		return Uint32
	case "Uint64":
		return Uint64
	case "Uintptr":
		return Uintptr
	case "Float32":
		return Float32
	}
	return nil
}

func (c *Checker) resolveType(t parse.DeclaredType) Type {
	// Defense in depth for the parser's type contract (issue #258 class): a
	// nil DeclaredType reaching the checker with a clean parse is a parser
	// bug. Recovery on error-carrying trees leaves nil holes on purpose, and
	// tooling (LSP) checks such trees, so the internal-error report only
	// fires when the parse was clean; either way checking degrades to an
	// unknown type instead of dereferencing nil.
	if t == nil {
		if !c.options.HasParseErrors {
			c.addDiagnostic(malformedTypeNodeDiagnostic{Span: c.sourceSpan(parse.Location{})}.build())
		}
		return c.unresolvedType()
	}
	var baseType Type
	switch ty := t.(type) {
	case *parse.StringType:
		baseType = Str
	case *parse.IntType:
		baseType = Int
	case *parse.FloatType:
		baseType = Float64
	case *parse.BooleanType:
		baseType = Bool
	case *parse.VoidType:
		baseType = Void

	case *parse.MutableType:
		baseType = c.resolveMutableTypeAnnotation(*ty)
	case parse.MutableType:
		baseType = c.resolveMutableTypeAnnotation(ty)
	case *parse.FunctionType:
		// Convert each parameter type and return type
		params := make([]Parameter, len(ty.Params))
		for i, param := range ty.Params {
			mutable := false
			if i < len(ty.ParamMutability) {
				mutable = ty.ParamMutability[i]
			}
			if pointer, ok := param.(*parse.MutableType); ok && pointer.Pointer && !pointer.IsNullable() {
				// `fn(&mut T)` carries the same parameter metadata as a
				// named `name: &mut T` parameter (see resolveParameterType).
				mutable = true
			}
			paramType := c.resolveType(param)
			if mutable && i < len(ty.ParamMutLocations) {
				mutLocation := ty.ParamMutLocations[i]
				c.reportLegacyPointerType(parse.Location{Start: mutLocation.Start, End: param.GetLocation().End}, paramType)
			}
			if mutable {
				// A `mut pkg::T` parameter in function-type position takes the
				// foreign type's pointer form, matching named `mut` parameters,
				// so annotations unify with imported Go signatures. Everything
				// else is a first-class `mut T` reference type (ADR 0057).
				if foreign, ok := paramType.(*ForeignType); ok && !foreign.Pointer {
					if pointer := foreign.PointerForm(); pointer != nil {
						paramType = pointer
					}
				} else if !isReferenceType(paramType) {
					paramType = MakeMutableRef(paramType)
				}
			}
			params[i] = Parameter{
				Name:     fmt.Sprintf("arg%d", i),
				Type:     paramType,
				Mutable:  mutable,
				Own:      i < len(ty.ParamOwn) && ty.ParamOwn[i],
				Variadic: ty.Variadic && i == len(ty.Params)-1,
			}
		}
		// If no return type specified, default to Void
		var returnType Type = Void
		if ty.Return != nil {
			returnType = c.resolveType(ty.Return)
		}

		// Create a FunctionDef from the function type syntax
		baseType = &FunctionDef{
			Name:       "<function>",
			Parameters: params,
			ReturnType: returnType,
		}
	case *parse.List:
		of := c.resolveType(ty.Element)
		baseType = MakeList(of)
	case *parse.FixedArray:
		of := c.resolveType(ty.Element)
		baseType = MakeFixedArray(of, ty.Length)
	case *parse.TupleType:
		elements := make([]Type, len(ty.Elements))
		for i, element := range ty.Elements {
			elements[i] = c.resolveType(element)
		}
		if len(elements) < 2 {
			// The parser already reported the missing elements; keep checking
			// with the lone element rather than building a malformed tuple.
			if len(elements) == 0 {
				return c.unresolvedType()
			}
			baseType = elements[0]
		} else {
			baseType = MakeTuple(elements)
		}
	case *parse.Map:
		key := c.resolveType(ty.Key)
		value := c.resolveType(ty.Value)
		c.validateMapKeyType(key, ty.Key.GetLocation())
		baseType = MakeMap(key, value)
	case *parse.ResultType:
		val := c.resolveType(ty.Val)
		err := c.resolveType(ty.Err)
		baseType = MakeResult(val, err)
	case *parse.CustomType:
		switch t.GetName() {
		case "Any":
			baseType = Any
		case "Byte":
			baseType = Byte
		case "Error":
			if sym, ok := c.scope.get("Error"); ok {
				baseType = sym.Type
			} else {
				baseType = BuiltinError
			}
		case "Rune":
			baseType = Rune
		case "Maybe":
			if len(ty.TypeArgs) != 1 {
				c.addIncorrectTypeArgumentCount(1, len(ty.TypeArgs), "Generic type Maybe requires type arguments", ty.GetLocation())
				return c.unresolvedType()
			}
			inner := c.resolveType(ty.TypeArgs[0])
			baseType = MakeMaybe(inner)
			if inner == Void {
				c.addRedundantNullableVoid(ty.GetLocation())
			}
		case "Slice":
			if len(ty.TypeArgs) != 1 {
				c.addIncorrectTypeArgumentCount(1, len(ty.TypeArgs), "Generic type Slice requires type arguments", ty.GetLocation())
				return c.unresolvedType()
			}
			baseType = MakeSlice(c.resolveType(ty.TypeArgs[0]))
		case "Chan":
			if len(ty.TypeArgs) != 1 {
				c.addIncorrectTypeArgumentCount(1, len(ty.TypeArgs), "Generic type Chan requires type arguments", ty.GetLocation())
				return c.unresolvedType()
			}
			baseType = MakeChan(c.resolveType(ty.TypeArgs[0]))
		case "Receiver":
			if len(ty.TypeArgs) != 1 {
				c.addIncorrectTypeArgumentCount(1, len(ty.TypeArgs), "Generic type Receiver requires type arguments", ty.GetLocation())
				return c.unresolvedType()
			}
			baseType = MakeReceiver(c.resolveType(ty.TypeArgs[0]))
		case "Sender":
			if len(ty.TypeArgs) != 1 {
				c.addIncorrectTypeArgumentCount(1, len(ty.TypeArgs), "Generic type Sender requires type arguments", ty.GetLocation())
				return c.unresolvedType()
			}
			baseType = MakeSender(c.resolveType(ty.TypeArgs[0]))
		default:
			baseType = scalarTypeByName(t.GetName())
		}
		if baseType != nil {
			break
		}
		if ty.Type.Target == nil && c.topLevelTypeAliases != nil {
			if _, ok := c.topLevelTypeAliases[t.GetName()]; ok {
				resolvedAlias := c.resolveTopLevelTypeAliasReference(t.GetName(), ty.GetLocation())
				if c.recursiveTopLevelAliases[t.GetName()] {
					baseType = resolvedAlias
					break
				}
			}
		}

		if sym, ok := c.scope.get(t.GetName()); ok {
			if !sym.typeDeclaration {
				c.addExpectedType(t.GetName(), ty.GetLocation())
				return c.unresolvedType()
			}
			if isNominalType(sym.Type) && !strings.Contains(t.GetName(), "::") {
				c.recordTypeRef(ty.GetLocation(), t.GetName())
			}
			if len(ty.TypeArgs) > 0 {
				baseType = c.specializeAliasedType(sym.Type, ty.TypeArgs, ty.GetLocation())
			} else {
				if namedTypeRequiresTypeArguments(sym.Type) {
					c.addMissingTypeArguments(t.GetName(), ty.GetLocation())
				}
				baseType = sym.Type
			}
			break
		}
		if ty.Type.Target != nil {
			targetName := ty.Type.Target.(*parse.Identifier).Name
			if goPkg := c.program.GoImports[targetName]; goPkg != nil {
				if goType := goPkg.Types[ty.Type.Property.(*parse.Identifier).Name]; goType != nil {
					if record, ok := goType.(*StructDef); ok && len(ty.TypeArgs) > 0 {
						baseType = c.specializeAliasedType(record, ty.TypeArgs, ty.GetLocation())
						break
					}
					if foreign, ok := goType.(*ForeignType); ok && len(ty.TypeArgs) > 0 {
						named, _ := foreign.GoType.(*gotypes.Named)
						if named != nil && named.TypeParams() != nil && named.TypeParams().Len() != len(ty.TypeArgs) {
							expected := named.TypeParams().Len()
							legacy := fmt.Sprintf("Go type %s expects %d type argument(s), got %d", foreign, expected, len(ty.TypeArgs))
							c.addDiagnostic(invalidGoStructTypeArgumentsDiagnostic{
								Span: c.sourceSpan(ty.GetLocation()), LegacyMessage: legacy, Primary: fmt.Sprintf("expected %d type argument(s), but found %d", expected, len(ty.TypeArgs)),
							}.build())
							baseType = foreign
							break
						}
						resolvedArgs := make([]Type, len(ty.TypeArgs))
						symbolic := false
						for i, arg := range ty.TypeArgs {
							resolvedArgs[i] = c.resolveType(arg)
							symbolic = symbolic || hasGenericsInType(resolvedArgs[i])
						}
						if symbolic {
							application := foreignTypeWithArgs(foreign, resolvedArgs)
							if _, err := foreignGoTypeWithContext(application, newCheckerGoTypeContext()); err != nil {
								index := 0
								var argumentError *gotypes.ArgumentError
								if errors.As(err, &argumentError) {
									index = argumentError.Index
								}
								if index >= 0 && index < len(resolvedArgs) && named != nil && named.TypeParams() != nil && index < named.TypeParams().Len() {
									constraint := named.TypeParams().At(index).Constraint()
									legacy := fmt.Sprintf("Type argument %s does not satisfy Go constraint %s", resolvedArgs[index], constraint)
									c.addDiagnostic(goConstraintDiagnostic{
										Argument: resolvedArgs[index], Constraint: constraint.String(), Span: c.sourceSpan(ty.TypeArgs[index].GetLocation()), LegacyMessage: legacy,
									}.build())
								} else {
									c.addDiagnostic(goTypeInstantiationDiagnostic{Name: foreign.String(), Cause: err.Error(), Span: c.sourceSpan(ty.GetLocation()), LegacyMessage: err.Error()}.build())
								}
							}
							baseType = application
						} else if instance := c.instantiateForeignStructForLiteral(foreign, ty.TypeArgs, nil, ty.GetLocation()); instance != nil {
							baseType = instance
						} else {
							// Its type arguments failed, reported or not.
							return c.unresolvedType()
						}
					} else {
						// A typed C pointer written in source is declared (ADR 0135).
						baseType = declaredCPointer(goType)
					}
					break
				}
			}
			mod := c.resolveModule(targetName)
			if mod != nil {
				// at some point, this will need to unwrap the property down to root for nested paths: `mod::sym::more`
				propName := ty.Type.Property.(*parse.Identifier).Name
				sym := mod.Get(propName)
				if !sym.IsZero() {
					if !sym.typeDeclaration {
						c.addExpectedType(t.GetName(), ty.GetLocation())
						return c.unresolvedType()
					}
					if c.spans != nil {
						c.spans.add(SpanRecord{
							Loc:    ty.GetLocation(),
							Target: &SpanTarget{Kind: TargetType, Module: mod.Path(), File: c.moduleFiles[mod.Path()], Symbol: propName},
						})
					}
					if len(ty.TypeArgs) > 0 {
						baseType = c.specializeAliasedType(sym.Type, ty.TypeArgs, ty.GetLocation())
					} else {
						if namedTypeRequiresTypeArguments(sym.Type) {
							c.addMissingTypeArguments(fmt.Sprintf("%s::%s", ty.Type.Target, ty.Type.Property), ty.GetLocation())
						}
						baseType = sym.Type
					}
					break
				}
			}
		}
		c.addUnresolvedReference(unrecognizedType, t.GetName(), t.GetLocation())
		return invalidType
	case *parse.GenericType:
		if !c.genericAllowedInCurrentMethod(ty.Name) {
			c.addMethodIntroducedGeneric(ty.Name, methodGenericInvalidOccurrence, ty.GetLocation())
		}
		if existing := c.scope.findDeclarationGeneric(ty.Name); existing != nil {
			baseType = existing
		} else {
			baseType = &TypeVar{name: ty.Name}
		}
	default:
		panic(fmt.Errorf("unrecognized type: %s", t.GetName()))
	}

	// If the type is nullable, wrap it in a Maybe
	if t.IsNullable() {
		if baseType == Void {
			c.addRedundantNullableVoid(t.GetLocation())
		}
		return &Maybe{of: baseType}
	}

	return baseType
}

func (c *Checker) destructurePath(expr *parse.StaticFunction) (string, string) {
	absolute := expr.Target.String() + "::" + expr.Function.Name
	parts := strings.Split(absolute, "::")

	switch len(parts) {
	case 3:
		return parts[0], strings.Join(parts[1:], "::")
	case 2:
		return parts[0], parts[1]
	default:
		return parts[0], parts[0]
	}
}

func (c *Checker) pushFunctionGenericContext(fnDef *FunctionDef, extraParams ...string) {
	params := genericParamsForFunction(fnDef)
	params = appendUniqueStrings(params, extraParams...)
	if len(params) == 0 {
		c.genericContextStack = append(c.genericContextStack, nil)
		return
	}
	context := make(map[string]bool, len(params))
	for _, param := range params {
		context[param] = true
	}
	c.genericContextStack = append(c.genericContextStack, context)
}

func (c *Checker) pushAnonymousFunctionGenericContext() {
	if len(c.genericContextStack) == 0 {
		c.genericContextStack = append(c.genericContextStack, nil)
		return
	}

	// Anonymous functions inherit only the immediate lexical context used to
	// validate explicit generic call arguments. Named functions still push a
	// fresh frame, so copying the top frame keeps those declarations as generic
	// boundaries while allowing nested closures to inherit transitively.
	current := c.genericContextStack[len(c.genericContextStack)-1]
	if len(current) == 0 {
		c.genericContextStack = append(c.genericContextStack, nil)
		return
	}
	inherited := make(map[string]bool, len(current))
	for name := range current {
		inherited[name] = true
	}
	c.genericContextStack = append(c.genericContextStack, inherited)
}

func (c *Checker) popFunctionGenericContext() {
	if len(c.genericContextStack) == 0 {
		return
	}
	c.genericContextStack = c.genericContextStack[:len(c.genericContextStack)-1]
}

func (c *Checker) pushMethodGenericAllowlist(params []string) {
	allowed := make(map[string]bool, len(params))
	for _, param := range params {
		allowed[param] = true
	}
	c.methodGenericAllowlist = append(c.methodGenericAllowlist, allowed)
}

func (c *Checker) popMethodGenericAllowlist() {
	if len(c.methodGenericAllowlist) == 0 {
		return
	}
	c.methodGenericAllowlist = c.methodGenericAllowlist[:len(c.methodGenericAllowlist)-1]
}

func (c *Checker) genericAllowedInCurrentMethod(name string) bool {
	if len(c.methodGenericAllowlist) == 0 {
		return true
	}
	return c.methodGenericAllowlist[len(c.methodGenericAllowlist)-1][name]
}

func (c *Checker) genericInCurrentContext(name string) bool {
	if len(c.genericContextStack) == 0 {
		return false
	}
	current := c.genericContextStack[len(c.genericContextStack)-1]
	return current[name]
}

func (c *Checker) validateExplicitCallTypeArg(typeArg parse.DeclaredType) {
	params := []string{}
	seen := map[string]bool{}
	collectGenericParamsFromDeclaredType(typeArg, &params, seen)
	for _, param := range params {
		if c.genericInCurrentContext(param) {
			continue
		}
		c.addDiagnostic(unboundGenericTypeArgumentDiagnostic{
			Name: param,
			Span: c.sourceSpan(typeArg.GetLocation()),
		}.build())
	}
}

func (c *Checker) resolveCallTypeArgs(typeArgs []parse.DeclaredType) []Type {
	if len(typeArgs) == 0 {
		return nil
	}
	resolved := make([]Type, len(typeArgs))
	for i, typeArg := range typeArgs {
		resolved[i] = c.resolveType(typeArg)
		c.validateExplicitCallTypeArg(typeArg)
	}
	return resolved
}

func (c *Checker) checkUnsafeCast(s *parse.StaticFunction) Expression {
	modName, _ := c.destructurePath(s)
	if !c.hasExplicitImportAlias("ard/unsafe", modName) {
		c.addUnresolvedReference(undefinedModule, modName, s.Target.GetLocation())
		return nil
	}
	callTypeArgs := c.resolveCallTypeArgs(s.Function.TypeArgs)
	if len(callTypeArgs) != 1 {
		c.addInvalidFunctionTypeArguments("unsafe::cast", 1, len(callTypeArgs), true, s.GetLocation(), "unsafe::cast requires exactly one explicit type argument")
		return nil
	}
	if len(s.Function.Args) != 1 {
		c.addArgumentCount("1", len(s.Function.Args), s.GetLocation(), "")
		return nil
	}
	if s.Function.Args[0].Name != "" && s.Function.Args[0].Name != "value" {
		name := s.Function.Args[0].Name
		c.addUnknownNamedArgument(name, s.Function.Args[0].GetLocation(), "unknown argument: "+name)
		return nil
	}
	arg := c.checkExprAs(s.Function.Args[0].Value, Any)
	if arg == nil {
		return nil
	}
	if !c.areCompatible(Any, arg.Type()) {
		c.addTypeMismatch(Any, arg.Type(), s.Function.Args[0].Value.GetLocation())
		return nil
	}
	targetType := callTypeArgs[0]
	return &UnsafeCast{Value: arg, TargetType: targetType, ReturnType: MakeMaybe(targetType)}
}

func (c *Checker) checkUnsafeIsNil(s *parse.StaticFunction) Expression {
	modName, _ := c.destructurePath(s)
	if !c.hasExplicitImportAlias("ard/unsafe", modName) {
		c.addUnresolvedReference(undefinedModule, modName, s.Target.GetLocation())
		return nil
	}
	if len(s.Function.TypeArgs) != 0 {
		c.addInvalidFunctionTypeArguments("unsafe::is_nil", 0, len(s.Function.TypeArgs), false, s.GetLocation(), "unsafe::is_nil does not accept type arguments")
		return nil
	}
	if len(s.Function.Args) != 1 {
		c.addArgumentCount("1", len(s.Function.Args), s.GetLocation(), "")
		return nil
	}
	if s.Function.Args[0].Name != "" && s.Function.Args[0].Name != "value" {
		name := s.Function.Args[0].Name
		c.addUnknownNamedArgument(name, s.Function.Args[0].GetLocation(), "unknown argument: "+name)
		return nil
	}
	arg := c.checkExprAs(s.Function.Args[0].Value, Any)
	if arg == nil {
		return nil
	}
	if !c.areCompatible(Any, arg.Type()) {
		c.addTypeMismatch(Any, arg.Type(), s.Function.Args[0].Value.GetLocation())
		return nil
	}
	return &UnsafeIsNil{Value: arg}
}

func (c *Checker) hasExplicitImportAlias(path string, alias string) bool {
	for _, imp := range c.input.Imports {
		if imp.Path == path && imp.Name == alias {
			return true
		}
	}
	return false
}

func appendUniqueStrings(values []string, additions ...string) []string {
	seen := make(map[string]bool, len(values)+len(additions))
	for _, value := range values {
		seen[value] = true
	}
	for _, value := range additions {
		if !seen[value] {
			values = append(values, value)
			seen[value] = true
		}
	}
	return values
}

func genericParamsForType(typ Type) []string {
	params := []string{}
	seen := map[string]bool{}
	collectGenericsFromType(typ, &params, seen)
	return params
}

func genericParamsForFunction(fnDef *FunctionDef) []string {
	if fnDef == nil {
		return nil
	}
	genericParams := []string{}
	seen := map[string]bool{}
	for _, param := range fnDef.GenericParams {
		if !seen[param] {
			genericParams = append(genericParams, param)
			seen[param] = true
		}
	}
	for _, param := range fnDef.Parameters {
		collectGenericsFromType(param.Type, &genericParams, seen)
	}
	if fnDef.ReturnType != nil {
		collectGenericsFromType(fnDef.ReturnType, &genericParams, seen)
	}
	return genericParams
}

func methodUsesOnlyReceiverGenerics(fnDef *FunctionDef, receiverGenerics []string) bool {
	allowed := make(map[string]bool, len(receiverGenerics))
	for _, param := range receiverGenerics {
		allowed[param] = true
	}
	params := genericParamsForFunction(fnDef)
	collectGenericsFromBlock(fnDef.Body, &params, mapSeenStrings(params))
	for _, param := range params {
		if !allowed[param] {
			return false
		}
	}
	return true
}

func mapSeenStrings(values []string) map[string]bool {
	seen := make(map[string]bool, len(values))
	for _, value := range values {
		seen[value] = true
	}
	return seen
}

func collectGenericsFromBlock(block *Block, params *[]string, seen map[string]bool) {
	if block == nil {
		return
	}
	for _, stmt := range block.Stmts {
		switch s := stmt.Stmt.(type) {
		case *VariableDef:
			collectGenericsFromType(s.Type(), params, seen)
		case *TupleDestructure:
			collectGenericsFromType(s.TupleType(), params, seen)
		case *Reassignment:
			if s.Target != nil {
				collectGenericsFromType(s.Target.Type(), params, seen)
			}
		}
	}
}

func (c *Checker) explicitMethodGenericParams(fnDef *FunctionDef, subject Type) []string {
	if fnDef == nil {
		return nil
	}
	if len(fnDef.GenericParams) > 0 {
		return append([]string(nil), fnDef.GenericParams...)
	}
	params := genericParamsForFunction(fnDef)
	structType, ok := subject.(*StructDef)
	if !ok {
		return params
	}
	originalDef := c.structDefinition(structType)
	if originalDef == nil || len(originalDef.GenericParams) == 0 {
		return params
	}
	receiverGenerics := make(map[string]bool, len(originalDef.GenericParams))
	for _, param := range originalDef.GenericParams {
		receiverGenerics[param] = true
	}
	out := make([]string, 0, len(params))
	for _, param := range params {
		if !receiverGenerics[param] {
			out = append(out, param)
		}
	}
	return out
}

func formatTypeForDisplay(t Type) string {
	// For StructDef with generic fields, show type parameters
	if structDef, ok := t.(*StructDef); ok {
		if len(structDef.TypeArgs) > 0 {
			return structDef.String()
		}
		if resultType, hasResult := structDef.Fields["result"]; hasResult {
			// The result field's type indicates the generic parameter
			return fmt.Sprintf("%s<%s>", structDef.String(), resultType.String())
		}
	}
	return t.String()
}

func unionPatternBaseType(t Type) Type {
	if ref, ok := t.(*MutableRef); ok {
		t = ref.Of()
	}
	if foreign, ok := t.(*ForeignType); ok && foreign.Pointer {
		value := *foreign
		value.Pointer = false
		return &value
	}
	return t
}

func (c *Checker) qualifiedUnionPatternMember(unionType *Union, target, property parse.Expression) (Type, int, bool, bool) {
	targetID, targetOK := target.(*parse.Identifier)
	propertyID, propertyOK := property.(*parse.Identifier)
	if !targetOK || !propertyOK {
		return nil, 0, false, false
	}

	var patternType Type
	if goPkg := c.program.GoImports[targetID.Name]; goPkg != nil {
		patternType = goPkg.Types[propertyID.Name]
	} else if mod := c.resolveModule(targetID.Name); mod != nil {
		symbol := mod.Get(propertyID.Name)
		if !symbol.IsZero() && symbol.typeDeclaration {
			patternType = symbol.Type
		}
	}
	if patternType == nil {
		return nil, 0, false, false
	}

	patternBase := unionPatternBaseType(patternType)
	var matched Type
	matchedIndex := 0
	for memberIndex, member := range unionType.Types {
		if !equalTypes(unionPatternBaseType(member), patternBase) {
			continue
		}
		if matched != nil {
			return nil, 0, false, true
		}
		matched = member
		matchedIndex = memberIndex
	}
	return matched, matchedIndex, matched != nil, false
}

// mergeMatchResultType joins the result type of a match's arms so far,
// current, with the next arm's, at loc. first holds the location of the
// arm that gave current, for the diagnostic when they do not join.
func mergeMatchResultType(c *Checker, current Type, next Type, loc parse.Location, first *parse.Location, allowMixedVoid bool) (Type, bool) {
	if current == nil {
		*first = loc
		return next, true
	}
	if expected, got, ok := mixedVoidMatchTypes(current, next); ok && !allowMixedVoid {
		c.addBranchMismatch(branchMismatch{
			Title:    "Incompatible match branch types",
			Legacy:   matchBranchTypeMismatch,
			Expected: c.expectedExpr,
			Earlier:  current, EarlierLoc: *first,
			Later: next, LaterLoc: loc,
		}, matchBranchTypeMismatch(expected, got))
		return nil, false
	}
	if validationEqualTypes(current, next) || validationEqualTypes(next, current) {
		bindInferredTypeVars(current, next)
		bindInferredTypeVars(next, current)
		current = derefType(current)
		next = derefType(next)
	}
	merged, ok := commonResultType(current, next)
	if ok {
		if c.expectedExpr == nil {
			c.warnCPointerJoin(current, next, loc)
		}
		return merged, true
	}
	if c.expectedExpr != nil && c.areCompatible(c.expectedExpr, current) && c.areCompatible(c.expectedExpr, next) {
		return c.expectedExpr, true
	}
	if allowMixedVoid {
		return Void, true
	}
	c.addBranchMismatch(branchMismatch{
		Title:    "Incompatible match branch types",
		Legacy:   matchBranchTypeMismatch,
		Expected: c.expectedExpr,
		Earlier:  current, EarlierLoc: *first,
		Later: next, LaterLoc: loc,
	}, typeMismatch(current, next))
	return nil, false
}

// branchMismatch is two branches of a match or an if whose results do not
// join: an earlier one's and a later one's, and the type the branches are
// expected to produce, if there is one.
type branchMismatch struct {
	Title string
	// Legacy is the plain message for a branch that produces got where
	// want is expected.
	Legacy               func(want, got Type) string
	Expected             Type
	Earlier, Later       Type
	EarlierLoc, LaterLoc parse.Location
}

// addBranchMismatch reports branches whose results do not join. With an
// expected type, it points at the first branch out of line with it;
// otherwise at the later branch, beside what the earlier one produces.
// legacy is the plain message for the latter.
func (c *Checker) addBranchMismatch(m branchMismatch, legacy string) {
	if want := m.Expected; want != nil && want != Void && !IsInvalid(want) {
		for _, branch := range []struct {
			typ Type
			loc parse.Location
		}{{m.Earlier, m.EarlierLoc}, {m.Later, m.LaterLoc}} {
			if c.areCompatible(want, branch.typ) {
				continue
			}
			c.addDiagnostic(branchTypeMismatchDiagnostic{
				Expected:      want,
				Actual:        branch.typ,
				ActualSpan:    c.sourceSpan(branch.loc),
				ExpectedType:  true,
				LegacyMessage: m.Legacy(want, branch.typ),
				Title:         m.Title,
			}.build())
			return
		}
	}
	c.addDiagnostic(branchTypeMismatchDiagnostic{
		Expected:      m.Earlier,
		Actual:        m.Later,
		ExpectedSpan:  c.sourceSpanPtr(m.EarlierLoc),
		ActualSpan:    c.sourceSpan(m.LaterLoc),
		LegacyMessage: legacy,
		Title:         m.Title,
	}.build())
}

func mixedVoidMatchTypes(left Type, right Type) (Type, Type, bool) {
	if left == nil || right == nil || left == right || IsInvalid(left) || IsInvalid(right) {
		return nil, nil, false
	}
	if left == Void {
		return right, left, true
	}
	if right == Void {
		return left, right, true
	}
	return nil, nil, false
}

func matchBranchTypeMismatch(expected Type, got Type) string {
	return fmt.Sprintf("Type mismatch in match branches: expected %s, got %s", formatTypeForDisplay(expected), formatTypeForDisplay(got))
}

func typeMismatch(expected, got Type) string {
	exMsg := formatTypeForDisplay(expected)
	if _, isTrait := expected.(*Trait); isTrait {
		exMsg = "implementation of " + exMsg
	}
	return fmt.Sprintf("Type mismatch: Expected %s, got %s", exMsg, formatTypeForDisplay(got))
}

func (c *Checker) areCompatible(expected Type, actual Type) bool {
	if IsNever(actual) {
		return true
	}
	// An already reported failure is compatible with everything so it does
	// not produce follow-on mismatches (ADR 0074).
	if IsInvalid(expected) || IsInvalid(actual) {
		return true
	}
	if _, ok := expected.(*anyType); ok {
		return true
	}
	// A foreign named scalar narrows to its underlying primitive (ADR 0028
	// boundary coercions): the conversion is total, so `term::EventTitle`
	// flows anywhere a Str value is expected. The reverse direction stays
	// explicit, and contexts that need an identity (mutable places, equality)
	// must exclude the coercion with foreignScalarNarrows.
	if foreignScalarNarrows(expected, actual) {
		return true
	}
	// The reverse direction: a Str or Bool value widens into a foreign named
	// scalar type where the Go conversion is total (e.g. "demo.quit" flows
	// into a ui::IntentType parameter, field, or map key).
	if foreignScalarWidens(expected, actual) {
		return true
	}
	if expectedUnion, ok := expected.(*Union); ok {
		if validationEqualTypes(expectedUnion, actual) {
			return true
		}
		for _, member := range expectedUnion.Types {
			if strictEqualTypes(member, actual) {
				return true
			}
		}
		return false
	}
	if trait, ok := expected.(*Trait); ok {
		return actual.hasTrait(trait)
	}
	if iface, ok := expected.(*ForeignType); ok && iface.Interface {
		// A named empty Go interface accepts any value, matching Go's own
		// assignability rules.
		if iface.EmptyInterface() {
			return true
		}
		if actualRef, ok := actual.(*MutableRef); ok {
			if inner, ok := actualRef.Of().(*ForeignType); ok && inner.Interface {
				// Go `*Interface` does not implement `Interface`; passing the
				// stored interface value requires explicit `.*` (ADRs 0057 and 0073).
				return false
			}
		}
		actualBase, actualIsReference := mutableRefBase(actual)
		if _, ok := actualBase.(*embeddedFSType); ok && !actualIsReference && iface.Target == "go" && iface.Namespace == "io/fs" && iface.Name == "FS" {
			return true
		}
		if actualForeign, ok := actualBase.(*ForeignType); ok {
			return validationEqualTypes(actualForeign, iface) || foreignGoAssignableTo(actualForeign, iface)
		}
		if def, ok := actualBase.(*StructDef); ok {
			if !c.structImplementsForeignInterface(def, iface) {
				return false
			}
			// A reference argument contributes its concrete pointer, so a
			// pointer-receiver method set is satisfied directly (ADR 0057).
			return actualIsReference || !c.foreignInterfaceImplRequiresPointer(def, iface)
		}
	}
	// There is no implicit `mut T -> T` conversion: a reference flows to a
	// value destination only through explicit `.*` (ADRs 0057 and 0073). A
	// reference satisfies a reference-typed destination only for the same
	// referent identity or the sanctioned concrete-to-trait projection
	// (`mut Box` -> `mut View`). General value coercions (Any, Go
	// interfaces, named descriptors) do not apply through a pointer: the
	// referent storage shapes would differ.
	// A writable foreign pointer coerces to the read-only `&pkg::T` form of the
	// same Go type (ADR 0073).
	if expectedForeign, ok := expected.(*ForeignType); ok && expectedForeign.Pointer && expectedForeign.ReadOnly {
		if actualForeign, ok := actual.(*ForeignType); ok && actualForeign.Pointer && !actualForeign.ReadOnly {
			return validationEqualTypes(expectedForeign, actualForeign.readOnlyPointerForm())
		}
	}
	if expectedRef, ok := expected.(*MutableRef); ok {
		if actualRef := pointerAsMutableRef(actual); actualRef != nil {
			// A writable `&mut T` coerces to a read-only `&T`; a read-only
			// pointer never satisfies a writable destination (ADR 0073).
			if actualRef.ReadOnly() && !expectedRef.ReadOnly() {
				return false
			}
			// Trait projection is a compatibility obligation, not inference.
			// Check it before equality, where an unbound type variable is a wildcard.
			if trait, ok := expectedRef.Of().(*Trait); ok {
				return validationEqualTypes(trait, actualRef.Of()) || referenceReferentImplementsTrait(actualRef.Of(), trait)
			}
			return validationEqualTypes(expectedRef.Of(), actualRef.Of())
		}
	}
	// A named Go map type accepts an Ard map with the same key/value shape,
	// mirroring Go's unnamed-to-named assignability.
	if foreign, ok := expected.(*ForeignType); ok && !foreign.Pointer && foreign.MapKey != nil && foreign.MapValue != nil {
		if actualMap, ok := actual.(*Map); ok {
			return validationEqualTypes(foreign.MapKey, actualMap.Key()) && validationEqualTypes(foreign.MapValue, actualMap.Value())
		}
	}
	// A named Go slice type accepts an Ard list with the same element type,
	// mirroring Go's unnamed-to-named assignability.
	if foreign, ok := expected.(*ForeignType); ok && !foreign.Pointer && foreign.Elem != nil {
		if actualList, ok := actual.(*List); ok {
			return validationEqualTypes(foreign.Elem, actualList.of)
		}
	}
	// The reverse also mirrors Go: named Go slice and map values flow where an
	// Ard list or map with the same shape is expected (#511).
	if expectedList, ok := expected.(*List); ok {
		if elem, ok := namedGoSliceElem(actual); ok {
			return validationEqualTypes(expectedList.of, elem)
		}
	}
	if expectedMap, ok := expected.(*Map); ok {
		if key, value, ok := namedGoMapEntry(actual); ok {
			return validationEqualTypes(expectedMap.Key(), key) && validationEqualTypes(expectedMap.Value(), value)
		}
	}
	// A named Go array type accepts an Ard fixed array with the same element
	// type and length, mirroring Go's unnamed-to-named assignability.
	if foreign, ok := expected.(*ForeignType); ok && !foreign.Pointer {
		if expectedArray, ok := foreign.Underlying.(*FixedArray); ok {
			if actualArray, ok := actual.(*FixedArray); ok {
				return expectedArray.length == actualArray.length && validationEqualTypes(expectedArray.of, actualArray.of)
			}
		}
	}
	// The reverse also mirrors Go: a named Go array value flows where an Ard
	// fixed array with the same element type and length is expected.
	if expectedArray, ok := expected.(*FixedArray); ok {
		if foreign, ok := actual.(*ForeignType); ok && !foreign.Pointer {
			if actualArray, ok := foreign.Underlying.(*FixedArray); ok {
				return expectedArray.length == actualArray.length && validationEqualTypes(expectedArray.of, actualArray.of)
			}
		}
	}
	// A named Go func type accepts an Ard function value with a matching
	// signature, mirroring Go's unnamed-to-named assignability.
	if foreign, ok := expected.(*ForeignType); ok && !foreign.Pointer {
		if expectedFn, ok := foreign.Underlying.(*FunctionDef); ok {
			if _, isFn := actual.(*FunctionDef); isFn {
				return c.areCompatible(expectedFn, actual)
			}
		}
	}
	// The reverse also mirrors Go: a named Go func value flows where an Ard
	// function type is expected (named-to-unnamed assignability).
	if expectedFn, ok := expected.(*FunctionDef); ok {
		if foreign, ok := actual.(*ForeignType); ok && !foreign.Pointer {
			if actualFn, ok := foreign.Underlying.(*FunctionDef); ok {
				return c.areCompatible(expectedFn, actualFn)
			}
		}
	}
	return validationEqualTypes(expected, actual)
}

// argumentTypesCompatible allows Go descriptor-value parameters to pass the
// descriptor rather than the pointer. This does not apply to stored pointers.
func (c *Checker) argumentTypesCompatible(expected, actual Type, param Parameter) bool {
	if c.areCompatible(expected, actual) {
		return true
	}
	if param.ForeignABI != ForeignParameterDescriptorValue {
		return false
	}
	want, got := pointerAsMutableRef(expected), pointerAsMutableRef(actual)
	if want == nil || got == nil || (got.ReadOnly() && !want.ReadOnly()) {
		return false
	}
	return sliceDescriptorProjectionCompatible(expected, actual) ||
		(isDescriptorBoundaryArdType(want.Of()) && isDescriptorBoundaryArdType(got.Of()) && c.areCompatible(want.Of(), got.Of()))
}

// sliceDescriptorProjectionCompatible permits the one nominal conversion
// Slice<T> supports: an explicit mutable Slice reference may project to a
// compatible Go []T descriptor-value parameter. It deliberately does not make
// Slice<T> interchangeable with Ard List<T> elsewhere.
func sliceDescriptorProjectionCompatible(expected Type, actual Type) bool {
	expectedRef, expectedIsRef := expected.(*MutableRef)
	actualRef, actualIsRef := actual.(*MutableRef)
	if !expectedIsRef || !actualIsRef {
		return false
	}
	actualSlice, ok := actualRef.Of().(*Slice)
	if !ok {
		return false
	}
	switch target := expectedRef.Of().(type) {
	case *List:
		return validationEqualTypes(target.Of(), actualSlice.Of())
	case *ForeignType:
		return !target.Pointer && target.Elem != nil && validationEqualTypes(target.Elem, actualSlice.Of())
	default:
		return false
	}
}

func unsupportedArdGoInterfaceImplementationMethod(method *FunctionDef) string {
	if method == nil {
		return ""
	}
	if len(method.Parameters) > 0 && method.Parameters[len(method.Parameters)-1].Variadic {
		return "variadic Go interface methods cannot be implemented by fixed-arity Ard declarations"
	}
	switch result := method.ReturnType.(type) {
	case *Result:
		if method.ForeignResultShape == ForeignResultValueError && result.Val().equal(Void) {
			return "Go interface methods returning (struct{}, error) require an unsupported empty-success ABI adapter"
		}
	case *Maybe:
		if method.ForeignResultShape == ForeignResultValueBool && result.Of().equal(Void) {
			return "Go interface methods returning (struct{}, bool) require an unsupported empty-success ABI adapter"
		}
	}
	return ""
}

func (c *Checker) checkForeignInterfaceImplementation(s *parse.TraitImplementation, iface *ForeignType) *Statement {
	typeSym, ok := c.scope.get(s.ForType.Name)
	if !ok {
		c.addUnresolvedReference(undefinedType, s.ForType.Name, s.ForType.GetLocation())
		return nil
	}
	targetType, ok := typeSym.Type.(*StructDef)
	if !ok {
		c.addDiagnostic(invalidImplementationTargetDiagnostic{
			Target:        s.ForType.Name,
			ContractKind:  "Go interface",
			Span:          c.sourceSpan(s.ForType.GetLocation()),
			LegacyMessage: fmt.Sprintf("%s cannot implement a Go interface", s.ForType.Name),
		}.build())
		return nil
	}
	if !iface.MethodsLoaded && iface.LoadMethods != nil {
		iface.Methods, iface.UnsupportedMethods = iface.LoadMethods(false)
		iface.MethodsLoaded = true
	}

	validImpl := true
	for goName, reason := range iface.UnsupportedMethods {
		validImpl = false
		qualified := fmt.Sprintf("%s::%s.%s", iface.Qualifier, iface.Name, goName)
		legacy := fmt.Sprintf("Unsupported Go interface method %s: %s", qualified, reason)
		c.addDiagnostic(unsupportedGoEntityDiagnostic{Kind: "interface method", Name: qualified, Reason: reason, Span: c.sourceSpan(s.GetLocation()), LegacyMessage: legacy}.build())
	}
	implementedMethods := map[string]bool{}
	invalidImplementedMethods := map[string]bool{}
	pendingMethods := map[string]*FunctionDef{}
	pendingMethodSpans := map[string]SourceSpan{}
	receiverGenerics := genericParamsForType(targetType)
	owner := StructMethodOwner(targetType)
	for _, method := range s.Methods {
		if len(method.TypeParams) > 0 {
			validImpl = false
			c.addMethodIntroducedGeneric("", methodGenericExplicitDeclaration, method.GetLocation())
			invalidImplementedMethods[method.Name] = true
			continue
		}
		var interfaceMethod *FunctionDef
		var interfaceMethodName string
		for goName, m := range iface.Methods {
			if goMethodNameToArdName(goName) == method.Name {
				copy := *m
				interfaceMethod = &copy
				interfaceMethodName = goName
				break
			}
		}
		if interfaceMethod == nil {
			c.addDiagnostic(unexpectedImplementationMethodDiagnostic{
				Method:       method.Name,
				Contract:     iface.String(),
				ContractKind: "Go interface",
				Span:         c.sourceSpan(method.GetLocation()),
			}.build())
			continue
		}
		implementedMethods[method.Name] = true
		if fieldName, fieldSpan, collision := c.generatedGoFieldCollision(targetType, interfaceMethodName); collision {
			validImpl = false
			invalidImplementedMethods[method.Name] = true
			c.addDiagnostic(goMethodFieldCollisionDiagnostic{
				Type: targetType.Name, Field: fieldName, Method: interfaceMethodName,
				MethodSpan: c.sourceSpan(method.GetLocation()), FieldSpan: fieldSpan,
			}.build())
			continue
		}
		if reason := unsupportedArdGoInterfaceImplementationMethod(interfaceMethod); reason != "" {
			validImpl = false
			invalidImplementedMethods[method.Name] = true
			qualified := fmt.Sprintf("%s::%s.%s", iface.Qualifier, iface.Name, interfaceMethodName)
			legacy := fmt.Sprintf("Unsupported Go interface method %s: %s", qualified, reason)
			c.addDiagnostic(unsupportedGoEntityDiagnostic{Kind: "interface method", Name: qualified, Reason: reason, Span: c.sourceSpan(method.GetLocation()), LegacyMessage: legacy}.build())
			continue
		}
		if len(method.Parameters) != len(interfaceMethod.Parameters) {
			validImpl = false
			c.addDiagnostic(implementationParameterCountDiagnostic{
				Method: method.Name, Expected: len(interfaceMethod.Parameters), Actual: len(method.Parameters), Span: c.sourceSpan(method.GetLocation()),
			}.build())
			invalidImplementedMethods[method.Name] = true
			continue
		}
		params := make([]Parameter, len(method.Parameters))
		valid := true
		for i, param := range method.Parameters {
			paramType, paramMutable := c.resolveParameterType(param.Type)
			if paramType == nil {
				c.addUnresolvedReference(unrecognizedType, param.Type.GetName(), param.Type.GetLocation())
				valid = false
				continue
			}
			expectedType := interfaceMethod.Parameters[i].Type
			// The generated Go method keeps the interface's exact ABI shape.
			// The reference-boundary wrapper on imported descriptor parameters
			// governs Ard call sites, not the Go->Ard callback ABI, so
			// conformance compares the underlying descriptor shape (ADR 0057).
			compareExpected := expectedType
			if ref, ok := expectedType.(*MutableRef); ok && isDescriptorBoundaryArdType(ref.Of()) {
				compareExpected = ref.Of()
			}
			compareActual := paramType
			if ref, ok := paramType.(*MutableRef); ok && isDescriptorBoundaryArdType(ref.Of()) {
				compareActual = ref.Of()
			}
			// The impl method's signature becomes the generated Go method's
			// signature, so the foreign scalar narrowing coercion cannot apply:
			// the Go types must line up for interface satisfaction.
			if !c.areCompatible(compareExpected, compareActual) || foreignScalarNarrows(compareExpected, compareActual) || foreignScalarWidens(compareExpected, compareActual) || foreignFuncCoerces(compareExpected, compareActual) {
				c.addTypeMismatch(compareExpected, compareActual, param.GetLocation())
				valid = false
			}
			if paramMutable && mutableForeignParamChangesGoABI(paramType) {
				legacy := fmt.Sprintf("Go interface method '%s' parameter '%s' cannot be mutable because it would change the Go ABI", method.Name, param.Name)
				c.addDiagnostic(implementationParameterMutabilityDiagnostic{
					Method: method.Name, Parameter: param.Name, ExpectedMutable: false, Span: c.sourceSpan(param.GetLocation()), LegacyMessage: legacy,
				}.build())
				valid = false
			}
			foreignABI := ForeignParameterExact
			if paramMutable {
				foreignABI = interfaceMethod.Parameters[i].ForeignABI
			}
			params[i] = Parameter{
				Name:       param.Name,
				Type:       paramType,
				Mutable:    paramMutable,
				ForeignABI: foreignABI,
				Loc:        param.GetLocation(),
				declaredAt: c.sourceSpan(param.GetLocation()),
			}
		}
		returnType := Type(Void)
		if method.ReturnType != nil {
			returnType = c.resolveType(method.ReturnType)
			if returnType == nil {
				c.addUnresolvedReference(unrecognizedReturnType, method.ReturnType.GetName(), method.ReturnType.GetLocation())
				valid = false
			}
		}
		if returnType != nil && (!c.areCompatible(interfaceMethod.ReturnType, returnType) || foreignScalarNarrows(interfaceMethod.ReturnType, returnType) || foreignScalarWidens(interfaceMethod.ReturnType, returnType) || foreignFuncCoerces(interfaceMethod.ReturnType, returnType)) {
			location := method.GetLocation()
			if method.ReturnType != nil {
				location = method.ReturnType.GetLocation()
			}
			legacy := fmt.Sprintf("Go interface method '%s' has return type of %s", method.Name, interfaceMethod.ReturnType)
			c.addDiagnostic(implementationReturnTypeDiagnostic{
				Method: method.Name, Expected: interfaceMethod.ReturnType, Actual: returnType, Span: c.sourceSpan(location), LegacyMessage: legacy,
			}.build())
			valid = false
		}
		if !valid {
			validImpl = false
			invalidImplementedMethods[method.Name] = true
			continue
		}
		c.pushMethodGenericAllowlist(receiverGenerics)
		paramABI := make([]ForeignParameterABI, len(params))
		for i := range params {
			paramABI[i] = params[i].ForeignABI
		}
		c.foreignABIParameters[&method] = paramABI
		fnDef := c.checkFunction(&method, func() {
			c.scope.add(s.Receiver.Name, receiverBindingType(targetType, method.Mutates), false)
		}, receiverGenerics...)
		c.popMethodGenericAllowlist()
		if fnDef == nil {
			validImpl = false
			invalidImplementedMethods[method.Name] = true
			continue
		}
		if !methodUsesOnlyReceiverGenerics(fnDef, receiverGenerics) {
			validImpl = false
			c.addMethodIntroducedGeneric("", methodGenericSemanticLeak, method.GetLocation())
			invalidImplementedMethods[method.Name] = true
			continue
		}
		fnDef.Receiver = s.Receiver.Name
		fnDef.Mutates = method.Mutates
		fnDef.Name = goMethodNameToArdName(interfaceMethodName)
		fnDef.RequiredGoMethodName = interfaceMethodName
		_, inherentExists := c.program.InherentMethod(owner, fnDef.Name)
		if inherentExists || c.program.HasRequiredGoMethodNamed(owner, fnDef.Name) {
			validImpl = false
			invalidImplementedMethods[method.Name] = true
			c.addDiagnostic(duplicateMethodDiagnostic{Method: fnDef.Name, Span: c.sourceSpan(method.GetLocation())}.build())
			continue
		}
		if _, exists := pendingMethods[fnDef.Name]; exists {
			validImpl = false
			invalidImplementedMethods[method.Name] = true
			original := pendingMethodSpans[fnDef.Name]
			c.addDiagnostic(duplicateMethodDiagnostic{Method: fnDef.Name, Span: c.sourceSpan(method.GetLocation()), OriginalSpan: &original}.build())
			continue
		}
		pendingMethods[fnDef.Name] = fnDef
		pendingMethodSpans[fnDef.Name] = c.sourceSpan(method.GetLocation())
	}

	for goName := range iface.Methods {
		ardName := goMethodNameToArdName(goName)
		if !implementedMethods[ardName] && !invalidImplementedMethods[ardName] {
			validImpl = false
			legacy := fmt.Sprintf("Missing method '%s' in Go interface '%s'", ardName, iface.String())
			c.addDiagnostic(missingImplementationMethodDiagnostic{
				Method: ardName, Contract: iface.String(), ContractKind: "Go interface", Span: c.sourceSpan(s.GetLocation()), LegacyMessage: legacy,
			}.build())
		}
	}
	if !validImpl {
		return nil
	}
	for name, method := range pendingMethods {
		if c.program.HasTraitMethodNamed(owner, method.Name) {
			c.program.MarkAmbiguousTraitMethod(owner, method.Name)
		}
		c.addStructMethod(targetType, method)
		if len(receiverGenerics) > 0 {
			c.genericTraitConstraintChecks = append(c.genericTraitConstraintChecks, genericTraitConstraintCheck{
				target: targetType, contract: iface.String(), contractKind: "Go interface", method: method, span: pendingMethodSpans[name],
			})
		}
	}
	c.program.ForeignInterfaceImpls[owner] = append(c.program.ForeignInterfaceImpls[owner], iface)
	return &Statement{Stmt: targetType}
}

func (c *Checker) generatedGoFieldCollision(def *StructDef, methodName string) (string, *SourceSpan, bool) {
	if def == nil || methodName == "" {
		return "", nil, false
	}
	c.ensureStructDefinitionResolved(def)
	if decl := c.topLevelStructDeclarations[def.Name]; decl != nil {
		for _, field := range decl.Fields {
			if goname.NaturalIdentifier(field.Name.Name, true) == methodName {
				span := c.sourceSpan(field.Name.GetLocation())
				return field.Name.Name, &span, true
			}
		}
	}
	// Keep the semantic check sound even when a synthesized or imported checker
	// context has no parse declaration available for a secondary source span.
	for fieldName := range def.Fields {
		if goname.NaturalIdentifier(fieldName, true) == methodName {
			return fieldName, nil, true
		}
	}
	return "", nil, false
}

func (c *Checker) structImplementsForeignInterface(def *StructDef, iface *ForeignType) bool {
	if def == nil || iface == nil {
		return false
	}
	owner := StructMethodOwner(def)
	return c.program.implementsForeignInterface(owner, iface) || foreignInterfaceImplementationInModules(c.program.Imports, owner, iface)
}

// freshContainerSatisfiesMutable reports whether arg may be passed to a
// mutable parameter of paramType despite not being a mutable place: a freshly
// constructed list/map literal is new storage with no other observer, and
// descriptor-shaped parameters (slices, maps) lower without pointers, so the
// callee mutating the temporary is sound. Idiomatic Go passes container
// literals to such parameters directly.
func freshContainerSatisfiesMutable(paramType Type, arg Expression) bool {
	base, _ := mutableRefBase(paramType)
	switch arg.(type) {
	case *ListLiteral:
		_, ok := base.(*List)
		if ok {
			return true
		}
		foreign, ok := base.(*ForeignType)
		return ok && foreign.Elem != nil
	case *MapLiteral:
		_, ok := base.(*Map)
		if ok {
			return true
		}
		foreign, ok := base.(*ForeignType)
		return ok && foreign.MapKey != nil && foreign.MapValue != nil
	}
	return false
}

func mutableParamNeedsGoPointer(t Type) bool {
	base, _ := mutableRefBase(t)
	switch typ := base.(type) {
	case *Map, *Chan, *Receiver, *Sender:
		return false
	case *ForeignType:
		// Named Go map and slice types are descriptors like their unnamed
		// shapes: content mutation flows through the value without a pointer.
		if typ.MapKey != nil && typ.MapValue != nil {
			return false
		}
		if typ.Elem != nil {
			return false
		}
		return !typ.Pointer && !typ.Interface
	default:
		return true
	}
}

func expressionUsesForeignDescriptor(expr Expression) bool {
	switch value := expr.(type) {
	case Variable:
		return value.sym.foreignDescriptor
	case *Variable:
		return value.sym.foreignDescriptor
	case *MutableRefExpr:
		return expressionUsesForeignDescriptor(value.Operand)
	default:
		return false
	}
}

func isDescriptorBackedMutableType(t Type) bool {
	base, _ := mutableRefBase(t)
	switch typ := base.(type) {
	case *List, *Slice, *Map, *Chan, *Receiver, *Sender:
		return true
	case *ForeignType:
		return typ.Pointer || typ.Interface || typ.MapKey != nil || typ.Elem != nil
	default:
		return false
	}
}

func mutableForeignParamChangesGoABI(t Type) bool {
	return !isDescriptorBackedMutableType(t)
}

func (c *Checker) interfaceConversion(expected Type, actual Expression) (Expression, bool) {
	if actual == nil {
		return nil, false
	}
	if conversion, ok := actual.(*InterfaceConversion); ok && validationEqualTypes(conversion.Destination, expected) {
		return conversion, true
	}

	actualBase, reference := interfaceConversionSource(actual)
	mode := InterfaceValue
	if reference {
		// A mutable reference contributes its existing identity to the
		// existential interface container (ADR 0056).
		mode = InterfaceReference
	}

	if _, ok := expected.(*anyType); ok {
		return &InterfaceConversion{Value: actual, Destination: expected, Mode: mode}, true
	}

	// Builtin Error is Go's `error`. A Go value that implements it converts
	// like any other Go interface destination: a foreign pointer is already a
	// Go pointer and passes its identity directly (#513).
	if trait, ok := expected.(*Trait); ok && IsBuiltinError(trait) {
		if actualForeign, ok := actualBase.(*ForeignType); ok && (!reference || actualForeign.Pointer) && actualForeign.implementsGoError() {
			return &InterfaceConversion{Value: actual, Destination: expected, Mode: InterfaceValue}, true
		}
		return nil, false
	}

	iface, ok := expected.(*ForeignType)
	if !ok || !iface.Interface {
		return nil, false
	}
	if iface.EmptyInterface() {
		return &InterfaceConversion{Value: actual, Destination: iface, Mode: mode}, true
	}
	if actualForeign, ok := actualBase.(*ForeignType); ok && (!reference || actualForeign.Pointer) && foreignGoAssignableTo(actualForeign, iface) {
		// A foreign pointer is already a Go pointer value. Parameter mutability
		// may mark the Ard expression as reference-shaped, but interface widening
		// still passes that pointer value directly rather than borrowing again.
		return &InterfaceConversion{Value: actual, Destination: iface, Mode: InterfaceValue}, true
	}

	def, ok := actualBase.(*StructDef)
	if !ok || !c.structImplementsForeignInterface(def, iface) {
		return nil, false
	}
	if !reference && c.foreignInterfaceImplRequiresPointer(def, iface) {
		// The Ard value remains a value. Go receives a pointer to a fresh,
		// interface-owned copy so pointer-receiver methods can persist state.
		mode = InterfaceOwnedPointer
	}
	return &InterfaceConversion{Value: actual, Destination: iface, Mode: mode}, true
}

func interfaceConversionSource(expr Expression) (Type, bool) {
	switch value := expr.(type) {
	case *Variable:
		base, reference := mutableRefBase(value.Type())
		return base, reference || value.IsReference()
	case *InstanceProperty:
		return mutableRefBase(value._type)
	default:
		return mutableRefBase(expr.Type())
	}
}

// referenceTraitProjection records a concrete-reference-to-trait-reference
// widening explicitly. The target cannot lower this as an ordinary pointer
// copy because mutable trait references require forwarding metadata (ADR 0057).
func referenceTraitProjection(expected Type, actual Expression) (Expression, bool) {
	expectedRef, ok := expected.(*MutableRef)
	if !ok {
		return nil, false
	}
	trait, ok := expectedRef.Of().(*Trait)
	if !ok {
		return nil, false
	}
	actualRef, ok := actual.Type().(*MutableRef)
	if !ok || actualRef.ReadOnly() || validationEqualTypes(actualRef.Of(), trait) || !referenceReferentImplementsTrait(actualRef.Of(), trait) {
		return nil, false
	}
	return &ReferenceTraitProjection{Value: actual, Destination: expected}, true
}

// destinationConversion centralizes representation-bearing contextual
// conversions. Callers must apply it before structural compatibility erases
// concrete reference provenance (ADR 0057).
func (c *Checker) destinationConversion(expected Type, actual Expression) (Expression, bool) {
	if converted, ok := c.interfaceConversion(expected, actual); ok {
		return converted, true
	}
	if converted, ok := handleConversion(expected, actual); ok {
		return converted, true
	}
	if converted, ok := exportAddress(expected, actual); ok {
		return converted, true
	}
	if converted, ok := unsafePointerConversion(expected, actual); ok {
		return converted, true
	}
	return referenceTraitProjection(expected, actual)
}

// snapshotExplicitReference removes an explicit `mut <value>` wrapper when a
// solved value destination requests the referent rather than its identity.
// Pointer/reference destinations and runtime interfaces handle identity before
// reaching this normalization step.
func snapshotExplicitReference(expected Type, actual Expression) Expression {
	if actual == nil {
		return nil
	}
	expected = derefType(expected)
	if _, isAny := expected.(*anyType); isAny {
		return actual
	}
	if foreign, ok := expected.(*ForeignType); ok && foreign.Interface {
		return actual
	}
	if _, expectsReference := expected.(*MutableRef); expectsReference || isPointerForeign(expected) {
		return actual
	}
	if reference, ok := actual.(*MutableRefExpr); ok {
		return reference.Operand
	}
	return actual
}

func (c *Checker) foreignInterfaceImplRequiresPointer(def *StructDef, iface *ForeignType) bool {
	if def == nil || iface == nil {
		return false
	}
	owner := StructMethodOwner(def)
	methods := c.program.RequiredGoMethodsFor(owner)
	if methods == nil {
		methods = RequiredGoMethodsInModules(c.program.Imports, owner)
	}
	for goName := range iface.Methods {
		if method := methods[goName]; method != nil && method.Mutates {
			return true
		}
	}
	return false
}

func goMethodNameToArdName(name string) string {
	if name == "" {
		return ""
	}
	var b strings.Builder
	for i, r := range name {
		if i > 0 && r >= 'A' && r <= 'Z' {
			b.WriteByte('_')
		}
		if r >= 'A' && r <= 'Z' {
			r = r + ('a' - 'A')
		}
		b.WriteRune(r)
	}
	return b.String()
}

func isDeferCallExpression(expr parse.Expression) bool {
	switch expr.(type) {
	case *parse.FunctionCall, *parse.FunctionValueCall, *parse.InstanceMethod, *parse.StaticFunction:
		return true
	default:
		return false
	}
}

func checkedBlockHasWork(block *Block) bool {
	if block == nil {
		return false
	}
	for _, stmt := range block.Stmts {
		if stmt.Expr != nil || stmt.Stmt != nil || stmt.Break {
			return true
		}
	}
	return false
}

func (c *Checker) checkDefer(s *parse.Defer) *Statement {
	if c.scope.getReturnType() == nil {
		legacy := "defer can only be used inside a function, method, or closure body"
		c.addDiagnostic(invalidDeferDiagnostic{Span: c.sourceSpan(s.GetLocation()), LegacyMessage: legacy, Label: "`defer` cannot be used in a module initializer"}.build())
		return nil
	}
	if c.scope.insideUnsafeBlock() {
		legacy := "defer is not allowed inside unsafe blocks; move it outside the unsafe block"
		c.addDiagnostic(invalidDeferDiagnostic{Span: c.sourceSpan(s.GetLocation()), LegacyMessage: legacy, Label: "move this deferred work outside the unsafe block"}.build())
		return nil
	}

	c.deferredWorkDepth++
	defer func() { c.deferredWorkDepth-- }()

	if s.Expr != nil {
		if !isDeferCallExpression(s.Expr) {
			c.addDiagnostic(invalidDeferDiagnostic{Span: c.sourceSpan(s.Expr.GetLocation()), LegacyMessage: "defer call form requires a call expression", Label: "deferred expression must be a function or method call"}.build())
			return nil
		}
		expr := c.withDiscardExprContext(func() Expression { return c.checkExpr(s.Expr) })
		if expr == nil {
			return nil
		}
		return &Statement{Stmt: &Defer{Expr: expr}}
	}

	diagnosticCount := len(c.diagnostics)
	body := c.checkBlockWithInferredFinalValue(s.Body, func() {
		// Deferred blocks lower as zero-argument closure bodies, so break cannot
		// target an outer loop and nested defers bind to the deferred closure.
		c.scope.expectReturn(Void)
	}, true)
	if len(c.diagnostics) == diagnosticCount && !checkedBlockHasWork(body) {
		c.addDiagnostic(invalidDeferDiagnostic{Span: c.sourceSpan(s.GetLocation()), LegacyMessage: "deferred block has no statements", Label: "add work to this deferred block or remove it"}.build())
		return nil
	}
	if len(c.diagnostics) != diagnosticCount {
		return nil
	}
	return &Statement{Stmt: &Defer{Body: body}}
}

func (c *Checker) rejectUnresolvedCallType(t Type, location parse.Location) bool {
	if c.deferReceiverTypeCompleteness {
		return false
	}
	if unresolved := firstUnresolvedCallTypeVar(t); unresolved != nil {
		c.addDiagnostic(unresolvedGenericDiagnostic{Generic: unresolved.String(), Span: c.sourceSpan(location)}.build())
		return true
	}
	return false
}

func typeErasesInference(t Type) bool {
	t = derefType(t)
	if _, ok := t.(*anyType); ok {
		return true
	}
	if _, ok := t.(*Trait); ok {
		return true
	}
	if maybe, ok := t.(*Maybe); ok {
		return typeErasesInference(maybe.Of())
	}
	if foreign, ok := t.(*ForeignType); ok {
		return foreign.Interface
	}
	if reference, ok := t.(*MutableRef); ok {
		_, isTrait := reference.Of().(*Trait)
		return isTrait
	}
	return false
}

// bindFailedVariable introduces a declaration's name after its initializer
// failed, so later uses resolve instead of reporting it as undefined. With the
// error type, references to it are themselves silent failures (ADR 0074).
func (c *Checker) bindFailedVariable(decl *parse.VariableDeclaration, bindingType Type) {
	bound := c.scope.add(decl.Name, bindingType, decl.Mutable)
	c.recordVariableBinding(decl, bound)
}

func (c *Checker) checkStmt(stmt *parse.Statement) *Statement {
	checked := c.checkStmtInner(stmt)
	if checked != nil && checked.Location.Start.Row == 0 && stmt != nil && *stmt != nil {
		checked.Location = (*stmt).GetLocation()
	}
	return checked
}

func (c *Checker) checkStmtInner(stmt *parse.Statement) *Statement {
	if c.isConflictingTopLevelDeclaration(*stmt) {
		return nil
	}
	switch s := (*stmt).(type) {
	case *parse.Comment:
		return nil
	case *parse.Break:
		if !c.scope.breakAllowed() {
			// The unsafe pre-scan already reports breaks inside unsafe
			// blocks; avoid stacking a second diagnostic on the same token.
			if !c.scope.insideUnsafeBlock() {
				c.addDiagnostic(invalidBreakDiagnostic{Span: c.sourceSpan(s.GetLocation()), LegacyMessage: "break can only be used inside a loop"}.build())
			}
			return nil
		}
		return &Statement{Break: true}
	case *parse.Defer:
		return c.checkDefer(s)
	case *parse.TraitDefinition:
		{
			trait, ok := c.hoistedTrait(s.Name.Name)
			if !ok {
				return nil
			}
			c.recordDef(s.Name.GetLocation(), TypeKey(c.typeOwnerPath(), s.Name.Name))
			methods := make([]FunctionDef, len(s.Methods))
			for i, method := range s.Methods {
				params := make([]Parameter, len(method.Parameters))
				for j, param := range method.Parameters {
					paramType, paramMutable := c.resolveParameterType(param.Type)
					if paramType == nil {
						c.addUnresolvedReference(unrecognizedType, param.Type.GetName(), param.Type.GetLocation())
						continue
					}
					params[j] = Parameter{Name: param.Name, Type: paramType, Mutable: paramMutable, Own: param.Own, Loc: param.GetLocation(), declaredAt: c.sourceSpan(param.GetLocation())}
				}

				var returnType Type = Void
				if method.ReturnType != nil {
					returnType = c.resolveType(method.ReturnType)
					if returnType == nil {
						c.addUnresolvedReference(unrecognizedReturnType, method.ReturnType.GetName(), method.ReturnType.GetLocation())
						continue
					}
				}

				methods[i] = FunctionDef{
					Private:    false,
					Name:       method.Name,
					Mutates:    method.Mutates,
					Parameters: params,
					ReturnType: returnType,
				}
			}

			seenGoMethods := map[string]bool{}
			for _, method := range methods {
				goName := goname.NaturalIdentifier(method.Name, true)
				if goName == "" || seenGoMethods[goName] {
					trait.goInterfaceFallback = true
				}
				seenGoMethods[goName] = true
			}
			trait.private = s.Private
			trait.Name = s.Name.Name
			trait.methods = methods
			return nil
		}
	case *parse.TraitImplementation:
		{
			var sym Symbol
			switch name := s.Trait.(type) {
			case parse.Identifier:
				if s, ok := c.scope.get(name.Name); ok {
					sym = *s
				} else if name.Name == "Error" {
					sym = Symbol{Name: "Error", Type: BuiltinError}
				}
			case parse.StaticProperty:
				target, ok := name.Target.(*parse.Identifier)
				if !ok {
					c.addUnresolvedReference(undefinedTrait, name.String(), name.GetLocation())
					return nil
				}
				modName := target.Name
				mod := c.resolveModule(modName)
				if mod != nil {
					if propId, ok := name.Property.(*parse.Identifier); ok {
						sym = mod.Get(propId.Name)
					} else {
						panic(fmt.Errorf("unexpected trait path property: %T", name.Property))
					}
				} else if goPkg := c.program.GoImports[modName]; goPkg != nil {
					if propId, ok := name.Property.(*parse.Identifier); ok {
						if typ := goPkg.Types[propId.Name]; typ != nil {
							sym = Symbol{Name: propId.Name, Type: typ}
						}
					} else {
						panic(fmt.Errorf("unexpected trait path property: %T", name.Property))
					}
				}
			default:
				panic(fmt.Errorf("Unsupported trait node: %s", name))
			}

			if sym.IsZero() {
				c.addUnresolvedReference(undefinedTrait, s.Trait.String(), s.Trait.GetLocation())
				return nil
			}

			trait, ok := sym.Type.(*Trait)
			if !ok {
				if foreign, ok := sym.Type.(*ForeignType); ok && foreign.Interface {
					return c.checkForeignInterfaceImplementation(s, foreign)
				}
				legacy := fmt.Sprintf("%T is not a trait", sym.Type)
				c.addDiagnostic(invalidImplementationTargetDiagnostic{
					Target: fmt.Sprint(s.Trait), ContractKind: "trait", Span: c.sourceSpan(s.Trait.GetLocation()), LegacyMessage: legacy, InvalidContract: true,
				}.build())
				return nil
			}

			// Check that the type exists
			typeSym, ok := c.scope.get(s.ForType.Name)
			if !ok {
				c.addUnresolvedReference(undefinedType, s.ForType.Name, s.ForType.GetLocation())
				return nil
			}

			if IsBuiltinError(trait) {
				targetType, ok := typeSym.Type.(*StructDef)
				if !ok {
					legacy := fmt.Sprintf("%s cannot implement Error", s.ForType.Name)
					c.addDiagnostic(invalidImplementationTargetDiagnostic{
						Target: s.ForType.Name, ContractKind: "trait", Span: c.sourceSpan(s.ForType.GetLocation()), LegacyMessage: legacy,
					}.build())
					return nil
				}
				for _, method := range s.Methods {
					if method.Name != "error" {
						continue
					}
					methodSpan := c.sourceSpan(method.GetLocation())
					if fieldName, fieldSpan, collision := c.generatedGoFieldCollision(targetType, "Error"); collision {
						c.addDiagnostic(goMethodFieldCollisionDiagnostic{
							Type: targetType.Name, Field: fieldName, Method: "Error", MethodSpan: methodSpan, FieldSpan: fieldSpan,
						}.build())
						return nil
					}
					if _, exists := c.program.RequiredGoMethod(StructMethodOwner(targetType), "Error"); exists {
						c.addDiagnostic(duplicateMethodDiagnostic{Method: method.Name, Span: methodSpan}.build())
						return nil
					}
				}
			}

			switch targetType := typeSym.Type.(type) {
			case *StructDef:
				// Keep this idempotent with the top-level conformance prepass so self
				// can still project to the trait while checking implementation bodies.
				registerTraitConformance(targetType, trait)
				structMethodOwner := StructMethodOwner(targetType)
				// Verify that all required methods are implemented.
				traitMethods := trait.GetMethods()
				if !IsBuiltinError(trait) {
					for _, traitMethod := range traitMethods {
						methodName := goname.NaturalIdentifier(traitMethod.Name, true)
						if methodName == "MarshalJSONTo" || methodName == "UnmarshalJSONFrom" {
							trait.goInterfaceFallback = true
						}
						for fieldName := range targetType.Fields {
							if goname.NaturalIdentifier(fieldName, true) == methodName {
								trait.goInterfaceFallback = true
								break
							}
						}
					}
				}
				implementedMethods := make(map[string]bool)
				invalidImplementedMethods := map[string]bool{}
				receiverGenerics := genericParamsForType(targetType)

				// Check each method in the implementation
				for i := range s.Methods {
					method := &s.Methods[i]
					if len(method.TypeParams) > 0 {
						c.addMethodIntroducedGeneric("", methodGenericExplicitDeclaration, method.GetLocation())
						invalidImplementedMethods[method.Name] = true
						continue
					}
					implementedMethods[method.Name] = true

					// Find the corresponding trait method
					var traitMethod *FunctionDef
					for _, m := range traitMethods {
						if m.Name == method.Name {
							traitMethod = &m
							break
						}
					}

					if traitMethod == nil {
						c.addDiagnostic(unexpectedImplementationMethodDiagnostic{
							Method: method.Name, Contract: trait.name(), ContractKind: "trait", Span: c.sourceSpan(method.GetLocation()),
						}.build())
						continue
					}

					// Check parameter count
					if len(method.Parameters) != len(traitMethod.Parameters) {
						c.addDiagnostic(implementationParameterCountDiagnostic{
							Method: method.Name, Expected: len(traitMethod.Parameters), Actual: len(method.Parameters), Span: c.sourceSpan(method.GetLocation()),
						}.build())
						continue
					}

					prepared := c.preparedTraitMethods[method]
					c.diagnostics = append(c.diagnostics, prepared.Diagnostics...)
					params := make([]Parameter, len(method.Parameters))
					for i, param := range method.Parameters {
						var paramType Type
						var paramMutable bool
						if prepared.Signature != nil {
							paramType = prepared.Signature.Parameters[i].Type
							paramMutable = prepared.Signature.Parameters[i].Mutable
						} else {
							paramType, paramMutable = c.resolveParameterType(param.Type)
						}
						expectedType := traitMethod.Parameters[i].Type
						if !validationEqualTypes(paramType, expectedType) {
							c.addTypeMismatch(expectedType, paramType, param.GetLocation())
						}

						if paramMutable != traitMethod.Parameters[i].Mutable {
							legacy := fmt.Sprintf("Trait method '%s' parameter '%s' mutability mismatch", method.Name, param.Name)
							c.addDiagnostic(implementationParameterMutabilityDiagnostic{
								Method: method.Name, Parameter: param.Name, ExpectedMutable: traitMethod.Parameters[i].Mutable,
								Span: c.sourceSpan(param.GetLocation()), ExpectedSpan: sourceSpanIfPresent(traitMethod.Parameters[i].declaredAt), LegacyMessage: legacy,
							}.build())
						}

						params[i] = Parameter{Name: param.Name, Type: paramType, Mutable: paramMutable, Own: param.Own, Loc: param.GetLocation(), declaredAt: c.sourceSpan(param.GetLocation())}
					}

					// Check return type
					var returnType Type = Void
					if prepared.Signature != nil {
						returnType = prepared.Signature.ReturnType
					} else if method.ReturnType != nil {
						returnType = c.resolveType(method.ReturnType)
					}
					if !validationEqualTypes(traitMethod.ReturnType, returnType) {
						location := method.GetLocation()
						if method.ReturnType != nil {
							location = method.ReturnType.GetLocation()
						}
						legacy := fmt.Sprintf("Trait method '%s' has return type of %s", method.Name, traitMethod.ReturnType)
						c.addDiagnostic(implementationReturnTypeDiagnostic{
							Method: method.Name, Expected: traitMethod.ReturnType, Actual: returnType, Span: c.sourceSpan(location), LegacyMessage: legacy,
						}.build())
						continue
					}

					if method.Mutates && !traitMethod.Mutates {
						c.addDiagnostic(implementationReceiverMutabilityDiagnostic{
							Method: method.Name, Contract: trait.name(), Span: c.sourceSpan(method.GetLocation()),
						}.build())
					}

					// if we made it this far, it's a valid implementation
					c.pushMethodGenericAllowlist(receiverGenerics)
					fnDef := c.checkFunctionWithSignature(method, func() {
						c.scope.add(s.Receiver.Name, receiverBindingType(targetType, method.Mutates), false)
					}, prepared.Signature, false, receiverGenerics...)
					c.popMethodGenericAllowlist()
					if fnDef != nil && !methodUsesOnlyReceiverGenerics(fnDef, receiverGenerics) {
						c.addMethodIntroducedGeneric("", methodGenericSemanticLeak, method.GetLocation())
						invalidImplementedMethods[method.Name] = true
						continue
					}
					fnDef.Receiver = s.Receiver.Name
					fnDef.Mutates = method.Mutates
					if IsBuiltinError(trait) {
						fnDef.RequiredGoMethodName = "Error"
					}
					if c.program.HasRequiredGoMethodNamed(structMethodOwner, fnDef.Name) {
						c.program.MarkAmbiguousTraitMethod(structMethodOwner, fnDef.Name)
					}
					c.program.AddTraitMethod(structMethodOwner, trait, fnDef.Name, fnDef)
					// add the method to the struct method table
					c.addStructMethod(targetType, fnDef)
					if len(receiverGenerics) > 0 {
						c.genericTraitConstraintChecks = append(c.genericTraitConstraintChecks, genericTraitConstraintCheck{
							target: targetType, contract: trait.Name, contractKind: "Trait", method: fnDef, span: c.sourceSpan(method.GetLocation()),
						})
					}
				}

				// Check if all required methods are implemented
				for _, method := range traitMethods {
					if !implementedMethods[method.Name] && !invalidImplementedMethods[method.Name] {
						legacy := fmt.Sprintf("Missing method '%s' in trait '%s'", method.Name, trait.name())
						c.addDiagnostic(missingImplementationMethodDiagnostic{
							Method: method.Name, Contract: trait.name(), ContractKind: "trait", Span: c.sourceSpan(s.GetLocation()), LegacyMessage: legacy,
						}.build())
					}
				}

				// Return the struct so downstream backends can register the new trait methods
				return &Statement{Stmt: targetType}

			case *Enum:
				// Keep enum conformance registration aligned with structs and with the
				// top-level conformance prepass.
				registerTraitConformance(targetType, trait)
				enumMethodOwner := MethodOwner{ModulePath: targetType.ModulePath, TypeName: targetType.Name}
				// Verify that all required methods are implemented (same logic as structs)
				traitMethods := trait.GetMethods()
				implementedMethods := make(map[string]bool)
				invalidImplementedMethods := map[string]bool{}
				receiverGenerics := genericParamsForType(targetType)

				// Check each method in the implementation
				for i := range s.Methods {
					method := &s.Methods[i]
					if len(method.TypeParams) > 0 {
						c.addMethodIntroducedGeneric("", methodGenericExplicitDeclaration, method.GetLocation())
						invalidImplementedMethods[method.Name] = true
						continue
					}
					implementedMethods[method.Name] = true

					// Find the corresponding trait method
					var traitMethod *FunctionDef
					for _, m := range traitMethods {
						if m.Name == method.Name {
							traitMethod = &m
							break
						}
					}

					if traitMethod == nil {
						c.addDiagnostic(unexpectedImplementationMethodDiagnostic{
							Method: method.Name, Contract: trait.name(), ContractKind: "trait", Span: c.sourceSpan(method.GetLocation()),
						}.build())
						continue
					}

					// Check parameter count
					if len(method.Parameters) != len(traitMethod.Parameters) {
						c.addDiagnostic(implementationParameterCountDiagnostic{
							Method: method.Name, Expected: len(traitMethod.Parameters), Actual: len(method.Parameters), Span: c.sourceSpan(method.GetLocation()),
						}.build())
						continue
					}

					prepared := c.preparedTraitMethods[method]
					c.diagnostics = append(c.diagnostics, prepared.Diagnostics...)
					params := make([]Parameter, len(method.Parameters))
					for i, param := range method.Parameters {
						var paramType Type
						var paramMutable bool
						if prepared.Signature != nil {
							paramType = prepared.Signature.Parameters[i].Type
							paramMutable = prepared.Signature.Parameters[i].Mutable
						} else {
							paramType, paramMutable = c.resolveParameterType(param.Type)
						}
						expectedType := traitMethod.Parameters[i].Type
						if !validationEqualTypes(paramType, expectedType) {
							c.addTypeMismatch(expectedType, paramType, param.GetLocation())
						}

						if paramMutable != traitMethod.Parameters[i].Mutable {
							legacy := fmt.Sprintf("Trait method '%s' parameter '%s' mutability mismatch", method.Name, param.Name)
							c.addDiagnostic(implementationParameterMutabilityDiagnostic{
								Method: method.Name, Parameter: param.Name, ExpectedMutable: traitMethod.Parameters[i].Mutable,
								Span: c.sourceSpan(param.GetLocation()), ExpectedSpan: sourceSpanIfPresent(traitMethod.Parameters[i].declaredAt), LegacyMessage: legacy,
							}.build())
						}

						params[i] = Parameter{Name: param.Name, Type: paramType, Mutable: paramMutable, Own: param.Own, Loc: param.GetLocation(), declaredAt: c.sourceSpan(param.GetLocation())}
					}

					// Check return type
					var returnType Type = Void
					if prepared.Signature != nil {
						returnType = prepared.Signature.ReturnType
					} else if method.ReturnType != nil {
						returnType = c.resolveType(method.ReturnType)
					}
					if !validationEqualTypes(traitMethod.ReturnType, returnType) {
						location := method.GetLocation()
						if method.ReturnType != nil {
							location = method.ReturnType.GetLocation()
						}
						legacy := fmt.Sprintf("Trait method '%s' has return type of %s", method.Name, traitMethod.ReturnType)
						c.addDiagnostic(implementationReturnTypeDiagnostic{
							Method: method.Name, Expected: traitMethod.ReturnType, Actual: returnType, Span: c.sourceSpan(location), LegacyMessage: legacy,
						}.build())
						continue
					}

					if method.Mutates && !traitMethod.Mutates {
						c.addDiagnostic(implementationReceiverMutabilityDiagnostic{
							Method: method.Name, Contract: trait.name(), Span: c.sourceSpan(method.GetLocation()),
						}.build())
					}

					// if we made it this far, it's a valid implementation
					c.pushMethodGenericAllowlist(receiverGenerics)
					fnDef := c.checkFunctionWithSignature(method, func() {
						c.scope.add(s.Receiver.Name, targetType, false) // Enums are immutable, so always false
					}, prepared.Signature, false, receiverGenerics...)
					c.popMethodGenericAllowlist()
					if fnDef != nil && !methodUsesOnlyReceiverGenerics(fnDef, receiverGenerics) {
						c.addMethodIntroducedGeneric("", methodGenericSemanticLeak, method.GetLocation())
						invalidImplementedMethods[method.Name] = true
						continue
					}
					fnDef.Receiver = s.Receiver.Name
					// Enums cannot have mutating methods
					if method.Mutates {
						c.addDiagnostic(mutatingEnumMethodDiagnostic{Span: c.sourceSpan(method.GetLocation())}.build())
					}
					fnDef.Mutates = false // Enums are always immutable
					c.program.AddTraitMethod(enumMethodOwner, trait, fnDef.Name, fnDef)

					// Ensure enum has Methods map initialized
					if targetType.Methods == nil {
						targetType.Methods = make(map[string]*FunctionDef)
					}
					// add the method to the enum
					targetType.Methods[method.Name] = fnDef
				}

				// Check if all required methods are implemented
				for _, method := range traitMethods {
					if !implementedMethods[method.Name] && !invalidImplementedMethods[method.Name] {
						legacy := fmt.Sprintf("Missing method '%s' in trait '%s'", method.Name, trait.name())
						c.addDiagnostic(missingImplementationMethodDiagnostic{
							Method: method.Name, Contract: trait.name(), ContractKind: "trait", Span: c.sourceSpan(s.GetLocation()), LegacyMessage: legacy,
						}.build())
					}
				}

				// Return the enum so downstream backends can register the new trait methods
				return &Statement{Stmt: targetType}

			default:
				legacy := fmt.Sprintf("%s cannot implement a Trait", s.ForType.Name)
				c.addDiagnostic(invalidImplementationTargetDiagnostic{
					Target: s.ForType.Name, ContractKind: "trait", Span: c.sourceSpan(s.ForType.GetLocation()), LegacyMessage: legacy,
				}.build())
				return nil
			}
		}
	case *parse.TypeDeclaration:
		{
			// Record before the hoisted-alias early return below, or plain
			// aliases (already in scope) would never get a definition span.
			c.recordDef(s.Name.GetLocation(), TypeKey(c.typeOwnerPath(), s.Name.Name))
			if c.recursiveTopLevelAliases[s.Name.Name] {
				return nil
			}
			if len(s.Type) == 1 {
				if _, exists := c.scope.get(s.Name.Name); exists {
					return nil
				}
			}
			// Handle type declaration (type unions/aliases)
			types := make([]Type, len(s.Type))
			memberNames := make([]string, len(s.Type))
			for i, declType := range s.Type {
				memberNames[i] = declType.GetName()
				resolvedType := c.resolveType(declType)
				if resolvedType == nil {
					c.addUnresolvedReference(unrecognizedType, declType.GetName(), declType.GetLocation())
					return nil
				}
				types[i] = resolvedType
			}

			if len(types) == 1 {
				// It's a type alias
				c.scope.addType(s.Name.Name, types[0])
				return nil
			}

			unionType, ok := c.hoistedUnion(s.Name.Name)
			if !ok {
				return nil
			}
			unionType.Name = s.Name.Name
			unionType.ModulePath = c.typeOwnerPath()
			unionType.Types = types
			unionType.MemberNames = memberNames
			unionType.Private = s.Private
			return &Statement{Stmt: unionType}
		}
	case *parse.VariableDeclaration:
		{
			var val Expression
			// declared is the resolved annotation, kept so a failed initializer
			// can still bind the name with a trustworthy type (ADR 0074).
			var declared Type
			c.withValueExprContext(func() {
				if s.Type == nil {
					switch literal := s.Value.(type) {
					case *parse.ListLiteral:
						check := func() {
							if expr := c.checkList(nil, literal); expr != nil {
								val = expr
							}
						}
						if len(literal.Items) == 0 {
							c.withCollectionBinding(s.Name, s.NameLocation, check)
						} else {
							check()
						}
					case *parse.MapLiteral:
						check := func() {
							if expr := c.checkMap(nil, literal); expr != nil {
								val = expr
							}
						}
						if len(literal.Entries) == 0 {
							c.withCollectionBinding(s.Name, s.NameLocation, check)
						} else {
							check()
						}
					default:
						val = c.checkExpr(s.Value)
					}
				} else {
					expected := c.resolveType(s.Type)
					if expected == Void {
						c.addError("Cannot assign a void value", s.Value.GetLocation())
						return
					}
					declared = expected

					switch literal := s.Value.(type) {
					case *parse.ListLiteral:
						if expr := c.checkList(expected, literal); expr != nil {
							val = expr
						}
					case *parse.MapLiteral:
						if expr := c.checkMap(expected, literal); expr != nil {
							val = expr
						}
					default:
						if expected != nil {
							expectedSpan := c.sourceSpan(s.Type.GetLocation())
							val = c.checkExprAsWithExpectation(
								s.Value,
								expected,
								&typeExpectation{Span: expectedSpan, Kind: expectationAnnotation},
							)
						}
					}
				}
			})

			if val == nil {
				if declared == nil {
					declared = invalidType
				}
				c.bindFailedVariable(s, declared)
				return nil
			}

			if expressionContainsNever(val) {
				finalizeErasedResultExpression(val)
			}
			__type := val.Type()
			if s.Type == nil && IsNever(__type) {
				// An inferred binding after a non-returning initializer has no
				// observable value. Give its unreachable storage the concrete unit
				// representation rather than leaking checker-only Never into AIR.
				__type = Void
			}

			if s.Type != nil {
				if expected := c.resolveType(s.Type); expected != nil {
					if !c.areCompatible(expected, val.Type()) {
						expectedSpan := c.sourceSpan(s.Type.GetLocation())
						c.addDiagnostic(c.buildTypeMismatch(typeMismatchDiagnostic{
							Expected:    expected,
							Actual:      val.Type(),
							ActualSpan:  c.sourceSpan(s.Value.GetLocation()),
							Expectation: &typeExpectation{Span: expectedSpan, Kind: expectationAnnotation},
						}))
						c.bindFailedVariable(s, expected)
						return nil
					}
					__type = expected
				}
			}

			c.markFunctionComparableRequirements(c.currentConstraintFunction(), __type, false, c.sourceSpan(s.GetLocation()))
			if c.rejectUnresolvedCallType(__type, s.Value.GetLocation()) {
				c.bindFailedVariable(s, invalidType)
				return nil
			}

			// A `mut` binding of a Go pointer result is an ordinary writable
			// reference slot: rebinding replaces only this slot's handle,
			// matching Ard-owned references (ADR 0057).

			v := &VariableDef{
				Mutable: s.Mutable,
				Private: s.Private,
				Name:    s.Name,
				Value:   val,
				__type:  __type,
			}
			bound := c.scope.add(v.Name, v.__type, v.Mutable)
			_, bindingIsReference := mutableRefBase(v.__type)
			bound.foreignDescriptor = bindingIsReference && expressionUsesForeignDescriptor(val)
			c.recordVariableBinding(s, bound)
			if c.spans != nil && c.scope.parent == nil && v.IsPublic() {
				// Only exported values need a canonical identity for cross-file references.
				c.spans.add(SpanRecord{
					Loc:   s.GetLocation(),
					Key:   ValueKey(c.typeOwnerPath(), v.Name),
					IsDef: true,
				})
			}
			return &Statement{
				Stmt: v,
			}
		}
	case *parse.TupleDestructure:
		return c.checkTupleDestructure(s)
	case *parse.VariableAssignment:
		{
			if id, ok := s.Target.(*parse.Identifier); ok {
				target, ok := c.scope.get(id.Name)
				if ok {
					c.recordSymbolUse(id, target, nil)
				}
				if !ok {
					c.addUnresolvedReference(undefinedAssignmentTarget, id.Name, s.Target.GetLocation())
					return nil
				}

				// Every named-binding assignment writes the binding slot
				// itself (ADR 0057): an ordinary slot replaces its value and a
				// reference-valued slot rebinds its handle. Writing through a
				// reference to replace the referent is not expressible here.
				if !target.mutable {
					c.addDiagnostic(immutableAssignmentDiagnostic{
						Name:            target.Name,
						AssignmentSpan:  c.sourceSpan(s.Target.GetLocation()),
						DeclarationSpan: target.declaredAt,
					}.build())
					return nil
				}

				if IsInvalid(target.Type) {
					// The binding's initializer already failed; still check the
					// assigned value for its own errors (ADR 0074).
					c.withValueExprContext(func() {
						c.checkExpr(s.Value)
					})
					c.failSilently()
					return nil
				}

				expectedType := target.Type
				var value Expression
				c.withValueExprContext(func() {
					if ref, ok := expectedType.(*MutableRef); ok {
						// A reference-valued assignment target is a slot-rebind
						// boundary. Check ordinary RHS expressions without reference
						// context so they reach the whole-referent diagnostic below;
						// only container literals need referent context to infer shape.
						switch s.Value.(type) {
						case *parse.ListLiteral, *parse.MapLiteral:
							value = c.checkExprAs(s.Value, ref.Of())
						default:
							value = c.checkExpr(s.Value)
						}
						return
					}
					value = c.checkExprAs(s.Value, expectedType)
				})
				if value == nil {
					return nil
				}
				if converted, ok := c.destinationConversion(expectedType, value); ok {
					value = converted
				}

				if isReferenceType(expectedType) && !isReferenceValued(value) {
					// A reference slot rebinds only with another actual
					// reference; an ordinary value would be a whole-referent
					// write, which Ard does not support (ADR 0057).
					c.addDiagnostic(wholeReferentAssignmentDiagnostic{
						Place:           target.Name,
						Span:            c.sourceSpan(s.Target.GetLocation()),
						DeclarationSpan: sourceSpanIfPresent(target.declaredAt),
					}.build())
					return nil
				}

				if !c.areCompatible(expectedType, value.Type()) {
					c.addTypeMismatch(expectedType, value.Type(), s.Value.GetLocation())
					return nil
				}
				c.warnCPointerMismatch(expectedType, value.Type(), s.Value.GetLocation())

				return &Statement{
					Stmt: &Reassignment{Target: &Variable{*target}, Value: value},
				}
			}

			if deref, ok := s.Target.(*parse.Deref); ok {
				return c.checkPointeeAssignment(s, deref)
			}

			if access, ok := s.Target.(*parse.IndexAccess); ok {
				return c.checkIndexWrite(s, access)
			}

			if ip, ok := s.Target.(*parse.InstanceProperty); ok {
				subject := c.checkExpr(ip)
				if subject == nil {
					return nil
				}
				// Check the value with the field type as expected context so
				// literals type contextually, then enforce compatibility for
				// every field target - native and foreign alike. Nullable
				// fields check against the inner type (mirroring call
				// arguments) and wrap below.
				fieldType := subject.Type()
				var value Expression
				c.withValueExprContext(func() {
					if ref, isReferenceField := fieldType.(*MutableRef); isReferenceField {
						switch s.Value.(type) {
						case *parse.ListLiteral, *parse.MapLiteral:
							value = c.checkExprAs(s.Value, ref.Of())
						default:
							value = c.checkExpr(s.Value)
						}
						return
					}
					if maybeField, isMaybe := fieldType.(*Maybe); isMaybe {
						// Mirror call-argument checking for nullable targets:
						// literals, anonymous functions, and generic function
						// references check against the inner type; other
						// expressions check freely and wrap below when they
						// produce the inner type.
						if c.isGenericFunctionReference(s.Value) {
							value = c.checkExprAs(s.Value, maybeField.Of())
							return
						}
						switch s.Value.(type) {
						case *parse.StrLiteral, *parse.NumLiteral, *parse.BoolLiteral,
							*parse.RuneLiteral, *parse.InterpolatedStr,
							*parse.ListLiteral, *parse.MapLiteral, *parse.AnonymousFunction:
							value = c.checkExprAs(s.Value, maybeField.Of())
						case *parse.StaticFunction:
							if call, ok := s.Value.(*parse.StaticFunction); ok && call.Target.String() == "Maybe" && call.Function.Name == "new" {
								value = c.checkExprWithExpectedCall(s.Value, fieldType)
							} else {
								value = c.checkExpr(s.Value)
							}
						default:
							value = c.checkExpr(s.Value)
						}
						return
					}
					value = c.checkExprAs(s.Value, fieldType)
				})
				if value == nil {
					return nil
				}
				if converted, ok := c.destinationConversion(fieldType, value); ok {
					value = converted
				}

				// A field write needs a writable container: a writable binding
				// slot covers its own inline fields, and a field of a pointee
				// requires a writable pointer (ADR 0073).
				if base := assignmentSubjectBase(subject); base == nil || !c.containerPermitsWrite(base) {
					c.addInteriorMutationDiagnostic(base, valueInteriorMutationDiagnostic{
						Place:           ip.String(),
						Span:            c.sourceSpan(s.Target.GetLocation()),
						DeclarationSpan: expressionBindingSpan(subject),
					}.build())
					return nil
				}
				if isReferenceType(fieldType) && !isReferenceValued(value) {
					// Rebinding a reference-valued field slot requires another
					// actual reference; an ordinary value would be a
					// whole-referent write (ADR 0057).
					c.addDiagnostic(wholeReferentAssignmentDiagnostic{
						Place:           ip.String(),
						Span:            c.sourceSpan(s.Target.GetLocation()),
						DeclarationSpan: expressionBindingSpan(subject),
					}.build())
					return nil
				}
				if maybeField, isMaybe := fieldType.(*Maybe); isMaybe && !validationEqualTypes(value.Type(), fieldType) {
					if typeErasesInference(maybeField.Of()) && c.rejectUnresolvedCallType(value.Type(), s.Value.GetLocation()) {
						return nil
					}
					// A bare T assigns into a T? field by wrapping, matching
					// struct literal and call-argument behavior. Materialize any
					// interface/reference projection before the Maybe hides it.
					if converted, ok := c.destinationConversion(maybeField.Of(), value); ok {
						value = converted
					}
					if c.areCompatible(maybeField.Of(), value.Type()) {
						value = c.synthesizeMaybeSome(value, fieldType)
					}
				}
				if !c.areCompatible(fieldType, value.Type()) {
					c.addTypeMismatch(fieldType, value.Type(), s.Value.GetLocation())
					return nil
				}
				c.warnCPointerMismatch(fieldType, value.Type(), s.Value.GetLocation())

				return &Statement{
					Stmt: &Reassignment{Target: subject, Value: value},
				}
			}

			if sp, ok := s.Target.(*parse.StaticProperty); ok {
				if id, ok := sp.Target.(*parse.Identifier); ok {
					if prop, ok := sp.Property.(*parse.Identifier); ok {
						if goPkg := c.program.GoImports[id.Name]; goPkg != nil {
							if typ := goPkg.Variables[prop.Name]; typ != nil {
								var value Expression
								c.withValueExprContext(func() {
									value = c.checkExpr(s.Value)
								})
								if value == nil {
									return nil
								}
								if !c.areCompatible(typ, value.Type()) {
									c.addTypeMismatch(typ, value.Type(), s.Value.GetLocation())
									return nil
								}
								return &Statement{Stmt: &Reassignment{Target: &ForeignValue{Target: "go", Namespace: goPkg.Path, Qualifier: goPkg.TypesName, Symbol: goSymbolName(goPkg.Path, prop.Name), ValueType: typ, Assignable: true}, Value: value}}
							}
							if goPkg.Constants[prop.Name] != nil {
								c.addDiagnostic(nonAssignableStaticPropertyDiagnostic{
									Kind:   goConstantAssignment,
									Target: id.Name + "::" + prop.Name,
									Span:   c.sourceSpan(s.Target.GetLocation()),
								}.build())
								return nil
							}
							if reason := goPkg.UnsupportedConstants[prop.Name]; reason != "" {
								c.addUnsupportedImport(goPkg, "constant", id.Name+"::"+prop.Name, reason, prop.GetLocation())
								return nil
							}
							if reason := goPkg.UnsupportedVariables[prop.Name]; reason != "" {
								c.addUnsupportedImport(goPkg, "variable", id.Name+"::"+prop.Name, reason, prop.GetLocation())
								return nil
							}
							c.addUnresolvedReference(undefinedQualifiedMember, fmt.Sprintf("%s::%s", id.Name, prop.Name), prop.GetLocation())
							return nil
						}
					}
				}
				c.addDiagnostic(nonAssignableStaticPropertyDiagnostic{
					Kind:   staticPropertyAssignment,
					Target: sp.String(),
					Span:   c.sourceSpan(s.Target.GetLocation()),
				}.build())
				return nil
			}

			c.addError(fmt.Sprintf("Unsupported reassignment target: %T", s.Target), s.Target.GetLocation())
			return nil
		}
	case *parse.WhileLoop:
		{
			// Check the condition expression
			var condition Expression
			if s.Condition == nil {
				condition = &BoolLiteral{true}
			} else {
				// Conditions are observational reads (ADR 0057).
				condition = observeReference(c.checkExpr(s.Condition))
			}

			if condition == nil {
				return nil
			}

			// Condition must be a boolean expression. Non-returning conditions
			// remain rejected until loop-condition setup is representable by all
			// backends.
			if condition.Type() != Bool {
				c.addDiagnostic(nonBooleanLoopConditionDiagnostic{Loop: "while", Actual: condition.Type(), Span: c.sourceSpan(s.Condition.GetLocation()), LegacyMessage: "While loop condition must be a boolean expression"}.build())
				return nil
			}

			// Check the body of the loop
			body := c.checkBlock(s.Body, c.markLoopScope(nil))

			// Create and return the while loop
			loop := &WhileLoop{
				Condition: condition,
				Body:      body,
			}

			return &Statement{Stmt: loop}
		}
	case *parse.ForLoop:
		{
			// Create a new scope for the loop body and initialization
			parent := c.scope
			scope := makeScope(parent)
			c.scope = &scope
			defer func() {
				c.scope = parent
			}()

			// Check the initialization statement - handle it as a variable declaration
			initDeclStmt := parse.Statement(s.Init)
			initStmt := c.checkStmt(&initDeclStmt)
			if initStmt == nil || initStmt.Stmt == nil {
				c.addDiagnostic(invalidForClauseDiagnostic{Clause: "initializer", Span: c.sourceSpan(s.Init.GetLocation()), LegacyMessage: "Invalid for loop initialization", Label: "this initializer could not be checked"}.build())
				return nil
			}
			initVarDef, ok := initStmt.Stmt.(*VariableDef)
			if !ok {
				c.addDiagnostic(invalidForClauseDiagnostic{Clause: "initializer", Span: c.sourceSpan(s.Init.GetLocation()), LegacyMessage: "For loop initialization must be a variable declaration", Label: "for-loop initialization must declare a variable"}.build())
				return nil
			}

			// Check the condition expression. Conditions are observational
			// reads (ADR 0057).
			condition := observeReference(c.checkExpr(s.Condition))
			if condition == nil {
				return nil
			}

			// Condition must be a boolean expression. See the while-loop case
			// for the non-returning-condition backend limitation.
			if condition.Type() != Bool {
				c.addDiagnostic(nonBooleanLoopConditionDiagnostic{Loop: "for", Actual: condition.Type(), Span: c.sourceSpan(s.Condition.GetLocation()), LegacyMessage: "For loop condition must be a boolean expression"}.build())
				return nil
			}

			// Check the update statement - handle it as a variable assignment
			incrStmt := parse.Statement(s.Incrementer)
			updateStmt := c.checkStmt(&incrStmt)
			if updateStmt == nil || updateStmt.Stmt == nil {
				c.addDiagnostic(invalidForClauseDiagnostic{Clause: "update", Span: c.sourceSpan(s.Incrementer.GetLocation()), LegacyMessage: "Invalid for loop update expression", Label: "this update expression could not be checked"}.build())
				return nil
			}
			update, ok := updateStmt.Stmt.(*Reassignment)
			if !ok {
				c.addDiagnostic(invalidForClauseDiagnostic{Clause: "update", Span: c.sourceSpan(s.Incrementer.GetLocation()), LegacyMessage: "For loop update must be a reassignment", Label: "for-loop update must reassign a value"}.build())
				return nil
			}

			// Check the body of the loop
			body := c.checkBlock(s.Body, c.markLoopScope(nil))

			// Create and return the for loop
			loop := &ForLoop{
				Init:      initVarDef,
				Condition: condition,
				Update:    update,
				Body:      body,
			}

			return &Statement{Stmt: loop}
		}
	case *parse.RangeLoop:
		{
			// Range bounds are observational reads (ADR 0057).
			start, end := observeReference(c.checkExpr(s.Start)), observeReference(c.checkExpr(s.End))
			if start == nil || end == nil {
				return nil
			}
			if start.Type() != end.Type() {
				legacy := fmt.Sprintf("Invalid range: %s..%s", start.Type(), end.Type())
				c.addDiagnostic(invalidRangeDiagnostic{StartType: start.Type(), EndType: end.Type(), StartSpan: c.sourceSpan(s.Start.GetLocation()), EndSpan: c.sourceSpan(s.End.GetLocation()), LegacyMessage: legacy}.build())
				return nil
			}

			if start.Type() == Int {
				loop := &ForIntRange{
					Cursor: s.Cursor.Name,
					Index:  s.Cursor2.Name,
					Start:  start,
					End:    end,
				}
				body := c.checkBlock(s.Body, c.markLoopScope(func() {
					c.recordBinding(s.Cursor.GetLocation(), c.scope.add(s.Cursor.Name, start.Type(), false))
					if loop.Index != "" {
						c.recordBinding(s.Cursor2.GetLocation(), c.scope.add(loop.Index, Int, false))
					}
				}))
				loop.Body = body
				return &Statement{Stmt: loop}
			}

			legacy := fmt.Sprintf("Cannot create range of %s", start.Type())
			c.addDiagnostic(invalidRangeDiagnostic{StartType: start.Type(), EndType: end.Type(), StartSpan: c.sourceSpan(s.Start.GetLocation()), EndSpan: c.sourceSpan(s.End.GetLocation()), LegacyMessage: legacy, Unsupported: true}.build())
			return nil
		}
	case *parse.ForInLoop:
		{
			// Iteration is an observational read: a reference iterable
			// resolves through its referent and shares the referent's element
			// storage (ADR 0057).
			iterValue := observeReference(c.checkExpr(s.Iterable))
			// A loop over a binding the function owns could take it with
			// `for own` instead.
			walksOwned := c.ownsOutright(s.Iterable)
			var walked *Symbol
			walkedEnd := s.Iterable.GetLocation().End
			if walksOwned {
				// `for own` takes it at the loop's head: not in a loop
				// it is declared outside of, which would take it again.
				name := s.Iterable.(*parse.Identifier).Name
				walked, _ = c.scope.get(name)
				walksOwned = !c.loopSince(name)
			}
			if iterValue == nil {
				return nil
			}

			if s.Own {
				switch iterValue.Type().(type) {
				case *List, *Map:
				default:
					c.addDiagnostic(nothingToTakeDiagnostic{Actual: iterValue.Type(), Span: c.sourceSpan(s.Iterable.GetLocation())}.build())
					return nil
				}
			}

			// Handle strings specifically
			if iterValue.Type() == Str {
				loop := &ForInStr{
					Cursor: s.Cursor.Name,
					Index:  s.Cursor2.Name,
					Value:  iterValue,
				}

				// Create a new scope for the loop body where the cursor is defined
				body := c.checkBlock(s.Body, c.markLoopScope(func() {
					// Direct string iteration yields Unicode scalar values.
					c.recordBinding(s.Cursor.GetLocation(), c.scope.add(s.Cursor.Name, Rune, false))
					if loop.Index != "" {
						c.recordBinding(s.Cursor2.GetLocation(), c.scope.add(loop.Index, Int, false))
					}
				}))

				loop.Body = body
				return &Statement{Stmt: loop}
			}

			// Handle integer iteration (for i in n - sugar for 0..n)
			if iterValue.Type() == Int {
				// This is syntax sugar for a range from 0 to n
				loop := &ForIntRange{
					Cursor: s.Cursor.Name,
					Index:  s.Cursor2.Name,
					Start:  &IntLiteral{0}, // Start from 0
					End:    iterValue,      // End at the specified number
				}

				// Create a new scope for the loop body where the cursor is defined
				body := c.checkBlock(s.Body, c.markLoopScope(func() {
					// Add the cursor variable to the scope
					c.recordBinding(s.Cursor.GetLocation(), c.scope.add(s.Cursor.Name, Int, false))
					if loop.Index != "" {
						c.recordBinding(s.Cursor2.GetLocation(), c.scope.add(loop.Index, Int, false))
					}
				}))

				loop.Body = body
				return &Statement{Stmt: loop}
			}

			if listType, ok := iterValue.Type().(*List); ok {
				// This is syntax sugar for a range from 0 to n
				loop := &ForInList{
					Cursor: s.Cursor.Name,
					Index:  s.Cursor2.Name,
					List:   iterValue,
					Own:    s.Own,
				}
				if s.Own {
					vacate, ok := c.vacate(iterValue, &ListLiteral{_type: listType, ListType: listType}, s.Iterable)
					if !ok {
						return nil
					}
					loop.Vacate = vacate
				}
				cursorMutable := false // ADR 0073: only `mut` declarations create writable slots

				body := c.checkBlock(s.Body, c.markLoopScope(func() {
					// Add the cursor variable to the scope
					cursor := c.scope.add(s.Cursor.Name, listType.of, cursorMutable)
					if !s.Own {
						cursor.loopWalks, cursor.walksOwned = "list", walksOwned
						cursor.walked, cursor.walkedEnd = walked, walkedEnd
					}
					c.recordBinding(s.Cursor.GetLocation(), cursor)
					if loop.Index != "" {
						c.recordBinding(s.Cursor2.GetLocation(), c.scope.add(loop.Index, Int, false))
					}
				}))

				loop.Body = body
				return &Statement{Stmt: loop}
			}

			if sliceType, ok := iterValue.Type().(*Slice); ok {
				loop := &ForInList{
					Cursor: s.Cursor.Name,
					Index:  s.Cursor2.Name,
					List:   iterValue,
				}
				cursorMutable := false // ADR 0073: only `mut` declarations create writable slots
				body := c.checkBlock(s.Body, c.markLoopScope(func() {
					cursor := c.scope.add(s.Cursor.Name, sliceType.of, cursorMutable)
					cursor.loopWalks = "slice"
					c.recordBinding(s.Cursor.GetLocation(), cursor)
					if loop.Index != "" {
						c.recordBinding(s.Cursor2.GetLocation(), c.scope.add(loop.Index, Int, false))
					}
				}))
				loop.Body = body
				return &Statement{Stmt: loop}
			}

			// A named Go slice iterates like an Ard list of its element type,
			// as Go's `range` does (#511).
			if elem, ok := namedGoSliceElem(iterValue.Type()); ok {
				loop := &ForInList{
					Cursor: s.Cursor.Name,
					Index:  s.Cursor2.Name,
					List:   iterValue,
				}
				body := c.checkBlock(s.Body, c.markLoopScope(func() {
					c.recordBinding(s.Cursor.GetLocation(), c.scope.add(s.Cursor.Name, elem, false))
					if loop.Index != "" {
						c.recordBinding(s.Cursor2.GetLocation(), c.scope.add(loop.Index, Int, false))
					}
				}))
				loop.Body = body
				return &Statement{Stmt: loop}
			}

			if arrayType, ok := iterValue.Type().(*FixedArray); ok {
				loop := &ForInList{
					Cursor: s.Cursor.Name,
					Index:  s.Cursor2.Name,
					List:   iterValue,
				}
				body := c.checkBlock(s.Body, c.markLoopScope(func() {
					c.recordBinding(s.Cursor.GetLocation(), c.scope.add(s.Cursor.Name, arrayType.of, false))
					if loop.Index != "" {
						c.recordBinding(s.Cursor2.GetLocation(), c.scope.add(loop.Index, Int, false))
					}
				}))

				loop.Body = body
				return &Statement{Stmt: loop}
			}

			if mapType, ok := iterValue.Type().(*Map); ok {
				iterable := observeReference(c.checkExpr(s.Iterable))
				if iterable == nil {
					return nil
				}

				loop := &ForInMap{
					Key: s.Cursor.Name,
					Val: s.Cursor2.Name,
					Map: iterable,
					Own: s.Own,
				}
				if s.Own {
					vacate, ok := c.vacate(iterable, &MapLiteral{_type: mapType, KeyType: mapType.Key(), ValueType: mapType.Value()}, s.Iterable)
					if !ok {
						return nil
					}
					loop.Vacate = vacate
				}

				valueMutable := false // ADR 0073: only `mut` declarations create writable slots
				body := c.checkBlock(s.Body, c.markLoopScope(func() {
					// Add the cursors to the scope
					key := c.scope.add(loop.Key, mapType.Key(), false)
					value := c.scope.add(loop.Val, mapType.Value(), valueMutable)
					if !s.Own {
						key.loopWalks, value.loopWalks = "map", "map"
						key.walksOwned, value.walksOwned = walksOwned, walksOwned
						key.walked, value.walked = walked, walked
						key.walkedEnd, value.walkedEnd = walkedEnd, walkedEnd
					}
					c.recordBinding(s.Cursor.GetLocation(), key)
					c.recordBinding(s.Cursor2.GetLocation(), value)
				}))

				loop.Body = body
				return &Statement{Stmt: loop}
			}

			// A named Go map iterates like an Ard map of its key and value
			// types, as Go's `range` does (#511).
			if key, value, ok := namedGoMapEntry(iterValue.Type()); ok {
				loop := &ForInMap{
					Key: s.Cursor.Name,
					Val: s.Cursor2.Name,
					Map: iterValue,
				}
				body := c.checkBlock(s.Body, c.markLoopScope(func() {
					c.recordBinding(s.Cursor.GetLocation(), c.scope.add(loop.Key, key, false))
					c.recordBinding(s.Cursor2.GetLocation(), c.scope.add(loop.Val, value, false))
				}))
				loop.Body = body
				return &Statement{Stmt: loop}
			}

			// Currently we only support string, integer, and List iteration
			legacy := fmt.Sprintf("Cannot iterate over a %s", iterValue.Type())
			c.addDiagnostic(unsupportedIterationDiagnostic{Actual: iterValue.Type(), Span: c.sourceSpan(s.Iterable.GetLocation()), LegacyMessage: legacy}.build())
			return nil
		}
	case *parse.EnumDefinition:
		{
			enum, ok := c.hoistedEnum(s.Name)
			if !ok {
				return nil
			}
			c.recordDef(s.NameLocation, TypeKey(c.typeOwnerPath(), s.Name))
			if len(s.Variants) == 0 {
				c.addDiagnostic(emptyEnumDiagnostic{Name: s.Name, Span: c.sourceSpan(s.GetLocation())}.build())
				return nil
			}

			// Check for duplicate variant names
			seenNames := make(map[string]bool)
			for _, variant := range s.Variants {
				if seenNames[variant.Name] {
					c.addDiagnostic(duplicateEnumVariantDiagnostic{Name: variant.Name, Span: c.sourceSpan(s.GetLocation())}.build())
					return nil
				}
				seenNames[variant.Name] = true
			}

			// Compute discriminant values
			var computedValues []EnumValue
			var nextValue int = 0
			seenValues := make(map[int]string) // Detect duplicate discriminants
			seenValueSpans := make(map[int]*SourceSpan)

			for _, variant := range s.Variants {
				var value int
				var valueSpan *SourceSpan

				if variant.Value != nil {
					// Parse explicit value
					expr := c.checkExpr(variant.Value)
					if expr == nil {
						continue
					}

					// Value must be an integer literal
					intLit, ok := expr.(*IntLiteral)
					if !ok {
						c.addDiagnostic(invalidEnumDiscriminantDiagnostic{Span: c.sourceSpan(variant.Value.GetLocation())}.build())
						continue
					}
					value = intLit.Value
					span := c.sourceSpan(variant.Value.GetLocation())
					valueSpan = &span
					nextValue = value + 1
				} else {
					// Auto-assign
					value = nextValue
					nextValue++
				}

				// Check for duplicate discriminant values
				if existing, found := seenValues[value]; found {
					span := c.sourceSpan(s.GetLocation())
					if valueSpan != nil {
						span = *valueSpan
					}
					c.addDiagnostic(duplicateEnumDiscriminantDiagnostic{
						Value: value, PreviousName: existing, Span: span, PreviousSpan: seenValueSpans[value],
					}.build())
					return nil
				}
				seenValues[value] = variant.Name
				seenValueSpans[value] = valueSpan

				computedValues = append(computedValues, EnumValue{
					Name:  variant.Name,
					Value: value,
				})
			}

			enum.Private = s.Private
			enum.Name = s.Name
			enum.ModulePath = c.typeOwnerPath()
			enum.Values = computedValues
			if enum.Methods == nil {
				enum.Methods = make(map[string]*FunctionDef)
			}
			return nil
		}
	case *parse.StructDefinition:
		{
			def, ok := c.hoistedStruct(s.Name.Name)
			if !ok {
				return nil
			}
			c.recordDef(s.Name.GetLocation(), TypeKey(c.typeOwnerPath(), s.Name.Name))
			c.populateStructDefinition(def, s)
			return &Statement{Stmt: def}
		}
	case *parse.ImplBlock:
		{
			sym, ok := c.scope.get(s.Target.Name)
			if !ok {
				c.addUnresolvedReference(undefinedType, s.Target.String(), s.Target.GetLocation())
				return nil
			}
			if isNominalType(sym.Type) {
				c.recordTypeRef(s.Target.GetLocation(), s.Target.Name)
			}

			switch def := sym.Type.(type) {
			case *StructDef:
				receiverGenerics := genericParamsForType(def)
				for i := range s.Methods {
					method := &s.Methods[i]
					if len(method.TypeParams) > 0 {
						c.addMethodIntroducedGeneric("", methodGenericExplicitDeclaration, method.GetLocation())
						continue
					}
					prepared, ok := c.preparedInherentMethods[method]
					if !ok || prepared.Signature == nil {
						continue
					}
					if c.spans != nil {
						c.spans.add(SpanRecord{
							Loc:   method.GetLocation(),
							Key:   MemberKey(TargetMethod, def.ModulePath, def.Name, method.Name),
							IsDef: true,
						})
					}
					c.pushMethodGenericAllowlist(receiverGenerics)
					fnDef := c.checkFunctionWithSignature(method, func() {
						c.scope.add(s.Receiver.Name, receiverBindingType(def, method.Mutates), false)
					}, prepared.Signature, false, receiverGenerics...)
					c.popMethodGenericAllowlist()
					if !methodUsesOnlyReceiverGenerics(fnDef, receiverGenerics) {
						c.addMethodIntroducedGeneric("", methodGenericSemanticLeak, method.GetLocation())
					}
				}
				return &Statement{Stmt: def}
			case *Enum:
				receiverGenerics := genericParamsForType(def)
				for i := range s.Methods {
					method := &s.Methods[i]
					if len(method.TypeParams) > 0 {
						c.addMethodIntroducedGeneric("", methodGenericExplicitDeclaration, method.GetLocation())
						continue
					}
					if method.Mutates {
						c.addDiagnostic(mutatingEnumMethodDiagnostic{Span: c.sourceSpan(method.GetLocation())}.build())
					}
					prepared, ok := c.preparedInherentMethods[method]
					if !ok || prepared.Signature == nil {
						continue
					}
					c.pushMethodGenericAllowlist(receiverGenerics)
					fnDef := c.checkFunctionWithSignature(method, func() {
						c.scope.add(s.Receiver.Name, def, false)
					}, prepared.Signature, false, receiverGenerics...)
					c.popMethodGenericAllowlist()
					if !methodUsesOnlyReceiverGenerics(fnDef, receiverGenerics) {
						c.addMethodIntroducedGeneric("", methodGenericSemanticLeak, method.GetLocation())
					}
				}
				return &Statement{Stmt: def}
			default:
				legacy := fmt.Sprintf("Can only implement methods on structs and enums, not %s", sym.Type)
				c.addDiagnostic(invalidImplementationTargetDiagnostic{
					Target: s.Target.Name, ContractKind: "method implementation", Span: c.sourceSpan(s.Target.GetLocation()), LegacyMessage: legacy,
				}.build())
				return nil
			}
		}
	case nil:
		return nil
	default:
		expr := c.withDiscardExprContext(func() Expression {
			return c.checkExpr((parse.Expression)(*stmt))
		})
		if expr == nil {
			return nil
		}
		if c.rejectUnresolvedCallType(expr.Type(), (*stmt).GetLocation()) {
			return nil
		}
		return &Statement{Expr: expr}
	}
}

type collectionBindingContext struct {
	Name string
	Span SourceSpan
}

func (c *Checker) withCollectionBinding(name string, location parse.Location, check func()) {
	previous := c.emptyCollectionBinding
	c.emptyCollectionBinding = &collectionBindingContext{Name: name, Span: c.sourceSpan(location)}
	defer func() { c.emptyCollectionBinding = previous }()
	check()
}

// checkTuple checks a tuple literal. With an expected tuple of the same arity,
// each element is checked against its expected element type, so literals and
// conversions inside the tuple are typed by their destination.
func (c *Checker) checkTuple(expected *Tuple, expr *parse.TupleLiteral) *TupleLiteral {
	elements := make([]Expression, len(expr.Items))
	types := make([]Type, len(expr.Items))
	hasError := false
	for i, item := range expr.Items {
		var element Expression
		if expected != nil {
			element = c.checkExprAs(item, expected.elements[i])
		} else {
			element = c.checkExpr(item)
		}
		if element == nil {
			hasError = true
			continue
		}
		elementType := element.Type()
		if expected != nil && !hasGenericsInType(expected.elements[i]) {
			// A resolved expectation is the element's representation: the
			// value converts to it (for example a struct to a trait object).
			elementType = derefType(expected.elements[i])
			if !c.requireNameableNeverElement(element, elementType, "tuple", item.GetLocation()) {
				hasError = true
				continue
			}
			if !strictEqualTypes(elementType, element.Type()) &&
				!c.requireNameableGoType(elementType, "in this tuple literal", item.GetLocation()) {
				hasError = true
			}
		}
		if IsNever(elementType) {
			// A non-returning element never produces a value; give its
			// unreachable slot the unit representation, as lists do.
			elementType = Void
		}
		elements[i] = element
		types[i] = elementType
	}
	// A malformed literal was already reported by the parser.
	if hasError || len(elements) < 2 {
		return nil
	}
	return &TupleLiteral{Elements: elements, _type: MakeTuple(types)}
}

// checkTupleDestructure checks `let a, b = value`: the value must be a
// tuple with one element per name, and each name other than `_` is bound to
// its element.
func (c *Checker) checkTupleDestructure(s *parse.TupleDestructure) *Statement {
	if s.Parenthesized {
		c.addDiagnostic(redundantDestructuringSyntaxDiagnostic{Span: c.sourceSpan(s.ParensLocation)}.build())
	}
	if s.TrailingComma {
		c.addDiagnostic(redundantDestructuringSyntaxDiagnostic{Span: c.sourceSpan(s.TrailingCommaLocation), TrailingComma: true}.build())
	}
	bindAll := func(types []Type) {
		for i, name := range s.Names {
			if name.Name == "_" {
				continue
			}
			var bindingType Type = invalidType
			if types != nil {
				bindingType = types[i]
			}
			c.recordBinding(name.Location, c.scope.add(name.Name, bindingType, s.Mutable))
		}
	}

	firstUse := map[string]parse.Location{}
	duplicate := false
	for _, name := range s.Names {
		if name.Name == "_" {
			continue
		}
		if first, exists := firstUse[name.Name]; exists {
			c.addDiagnostic(tupleDestructureDuplicateNameDiagnostic{
				Name:      name.Name,
				Span:      c.sourceSpan(name.Location),
				FirstSpan: c.sourceSpan(first),
			}.build())
			duplicate = true
			continue
		}
		firstUse[name.Name] = name.Location
	}

	var val Expression
	c.withValueExprContext(func() {
		val = c.checkExpr(s.Value)
	})
	if val == nil || duplicate {
		bindAll(nil)
		return nil
	}
	if expressionContainsNever(val) {
		finalizeErasedResultExpression(val)
	}
	tuple, ok := deref(val.Type()).(*Tuple)
	if !ok {
		if !IsNever(val.Type()) {
			c.addDiagnostic(tupleDestructureNonTupleDiagnostic{
				Actual: val.Type(),
				Span:   c.sourceSpan(s.Value.GetLocation()),
			}.build())
		}
		bindAll(nil)
		return nil
	}
	if len(tuple.elements) != len(s.Names) {
		namesSpan := parse.Location{Start: s.Names[0].Location.Start, End: s.Names[len(s.Names)-1].Location.End}
		c.addDiagnostic(tupleDestructureArityDiagnostic{
			Tuple:     tuple,
			Names:     len(s.Names),
			NamesSpan: c.sourceSpan(namesSpan),
			ValueSpan: c.sourceSpan(s.Value.GetLocation()),
		}.build())
		bindAll(nil)
		return nil
	}
	c.markFunctionComparableRequirements(c.currentConstraintFunction(), tuple, false, c.sourceSpan(s.GetLocation()))
	if c.rejectUnresolvedCallType(tuple, s.Value.GetLocation()) {
		bindAll(nil)
		return nil
	}

	names := make([]string, len(s.Names))
	for i, name := range s.Names {
		if name.Name != "_" {
			names[i] = name.Name
		}
	}
	bindAll(tuple.elements)
	return &Statement{Stmt: &TupleDestructure{
		Mutable: s.Mutable,
		Names:   names,
		Value:   val,
		__type:  tuple,
	}}
}

func (c *Checker) checkList(declaredType Type, expr *parse.ListLiteral) *ListLiteral {
	// A named Go slice or array type accepts an Ard list-like literal: Go assignability
	// allows an unnamed composite value where the named type is expected.
	literalType := declaredType
	if foreign, ok := declaredType.(*ForeignType); ok && !foreign.Pointer && foreign.Elem != nil {
		declaredType = MakeList(foreign.Elem)
	} else if foreign, ok := declaredType.(*ForeignType); ok && !foreign.Pointer {
		if arrayType, ok := foreign.Underlying.(*FixedArray); ok {
			declaredType = arrayType
		}
	}
	if declaredType != nil {
		var expectedElementType Type
		if declaredList, ok := declaredType.(*List); ok {
			expectedElementType = declaredList.of
		} else if declaredArray, ok := declaredType.(*FixedArray); ok {
			expectedElementType = declaredArray.of
			if len(expr.Items) != declaredArray.length {
				c.addDiagnostic(fixedArrayLengthMismatchDiagnostic{
					Expected: declaredArray.length,
					Actual:   len(expr.Items),
					Span:     c.sourceSpan(expr.GetLocation()),
				}.build())
				return nil
			}
		} else {
			c.addDiagnostic(unexpectedListDiagnostic{Expected: declaredType, Span: c.sourceSpan(expr.GetLocation())}.build())
			return nil
		}
		elements := make([]Expression, len(expr.Items))
		hasError := false
		for i := range expr.Items {
			item := expr.Items[i]
			element := c.checkExprAs(item, expectedElementType)
			if element == nil {
				hasError = true
				continue
			}
			if !c.requireNameableNeverElement(element, expectedElementType, "list", item.GetLocation()) {
				hasError = true
				continue
			}
			if !c.areCompatible(expectedElementType, element.Type()) {
				c.addTypeMismatch(expectedElementType, element.Type(), item.GetLocation())
				hasError = true
				continue
			}
			c.warnCPointerMismatch(expectedElementType, element.Type(), item.GetLocation())
			elements[i] = element
		}
		if hasError {
			return nil
		}

		if !c.checkGoListLiteralInference(literalType, expectedElementType, elements, expr.GetLocation()) {
			return nil
		}

		return &ListLiteral{
			Elements: elements,
			_type:    literalType,
			ListType: literalType,
		}
	}

	if len(expr.Items) == 0 {
		var bindingSpan *SourceSpan
		bindingName := ""
		if c.emptyCollectionBinding != nil {
			span := c.emptyCollectionBinding.Span
			bindingSpan = &span
			bindingName = c.emptyCollectionBinding.Name
		}
		c.addDiagnostic(emptyCollectionNeedsTypeDiagnostic{
			Kind: emptyListCollection, LiteralSpan: c.sourceSpan(expr.GetLocation()), BindingName: bindingName, BindingSpan: bindingSpan,
		}.build())
		return nil
	}

	hasError := false
	var elementType Type
	var elementSpan parse.Location
	elements := make([]Expression, len(expr.Items))
	for i := range expr.Items {
		item := expr.Items[i]
		element := c.checkExpr(item)
		if element == nil {
			hasError = true
			continue
		}

		if elementType == nil {
			elementType = element.Type()
			elementSpan = item.GetLocation()
		} else if merged, ok := commonResultType(elementType, element.Type()); ok {
			c.warnCPointerJoin(elementType, element.Type(), item.GetLocation())
			elementType = merged
		} else {
			c.addDiagnostic(homogeneousListMismatchDiagnostic{
				Expected:     elementType,
				Actual:       element.Type(),
				ExpectedSpan: c.sourceSpan(elementSpan),
				ActualSpan:   c.sourceSpan(item.GetLocation()),
			}.build())
			hasError = true
			continue
		}

		elements[i] = element
	}

	if hasError || elementType == nil {
		return nil
	}
	if IsNever(elementType) {
		elementType = Void
	}

	listType := MakeList(elementType)
	if !c.checkGoListLiteralInference(listType, elementType, elements, expr.GetLocation()) {
		return nil
	}
	return &ListLiteral{
		Elements: elements,
		_type:    listType,
		ListType: listType,
	}
}

// A contextual Never element carries an expected type but no value to infer
// from. Go lowering needs to spell its type for the unreachable placeholder.
func (c *Checker) requireNameableNeverElement(element Expression, expected Type, collection string, location parse.Location) bool {
	if _, coerced := element.(*NeverCoercion); coerced || IsNever(element.Type()) {
		return c.requireNameableGoType(expected, "for a non-returning "+collection+" element", location)
	}
	return true
}

// An unnamed, nonempty slice can be built with Go type inference when each
// element already has the destination type. If not, the composite literal
// needs a type expression; mere assignability does not fix inference to T.
func (c *Checker) checkGoListLiteralInference(literalType, elemType Type, elems []Expression, location parse.Location) bool {
	if _, list := literalType.(*List); list && len(elems) > 0 {
		if unexportedGoTypeName(elemType) == nil {
			return true
		}
		for _, elem := range elems {
			if !strictEqualTypes(elemType, elem.Type()) {
				return c.requireNameableGoType(elemType, "in this list literal", location)
			}
		}
		return true
	}
	return c.requireNameableGoType(literalType, "in this list literal", location)
}

func (c *Checker) checkBlock(stmts []parse.Statement, setup func()) *Block {
	return c.checkBlockWithExpected(stmts, setup, nil, false)
}

// markLoopScope wraps a block setup callback so the block's scope is marked
// as a loop body, making break statements valid within it (up to the next
// function boundary).
func (c *Checker) markLoopScope(setup func()) func() {
	return func() {
		c.scope.inLoop = true
		if setup != nil {
			setup()
		}
	}
}

func (c *Checker) checkBlockWithExpected(stmts []parse.Statement, setup func(), expectedFinal Type, onlyMatchFinal bool) *Block {
	if len(stmts) == 0 {
		return &Block{Stmts: []Statement{}}
	}

	parent := c.scope
	newScope := makeScope(parent)
	c.scope = &newScope
	defer func() {
		c.scope = parent
	}()

	if setup != nil {
		setup()
	}

	lastExprIndex := -1
	if expectedFinal != nil {
		for i := len(stmts) - 1; i >= 0; i-- {
			if stmts[i] == nil {
				continue
			}
			if _, ok := stmts[i].(*parse.Comment); ok {
				continue
			}
			if c.canCheckStatementAsExpectedExpression(stmts[i], expectedFinal, onlyMatchFinal) {
				lastExprIndex = i
			}
			break
		}
	}

	block := &Block{Stmts: make([]Statement, len(stmts)), DiscardFinalValue: expectedFinal == Void}
	finalIndex := finalValueStatementIndex(stmts)
	for i := range stmts {
		before := c.markFailures()
		if i == lastExprIndex {
			expr := c.checkExprAs(stmts[i].(parse.Expression), expectedFinal)
			if expr != nil {
				if expectedFinal == Void {
					finalizeErasedResultExpression(expr)
					bindUnresolvedCallTypeVars(expr.Type(), Void)
				}
				block.Stmts[i] = Statement{Expr: expr, Location: stmts[i].GetLocation()}
			}
		} else if stmt := c.checkStmt(&stmts[i]); stmt != nil {
			block.Stmts[i] = *stmt
		}
		c.markFailedFinal(block, i, finalIndex, before)
	}
	// Some final expressions are naturally checked before destination
	// conversion to preserve generic inference behavior. Once checked, still
	// materialize a representation-bearing runtime interface conversion.
	if expectedFinal != nil && expectedFinal != Void && !block.failedFinal {
		for i := len(block.Stmts) - 1; i >= 0; i-- {
			if block.Stmts[i].Expr == nil {
				continue
			}
			if converted, ok := c.destinationConversion(expectedFinal, block.Stmts[i].Expr); ok {
				block.Stmts[i].Expr = converted
			}
			break
		}
	}
	return block
}

func (c *Checker) canCheckStatementAsExpectedExpression(stmt parse.Statement, expectedFinal Type, onlyMatchFinal bool) bool {
	// A literal that ends a block takes the type the block is to have.
	if expr, ok := stmt.(parse.Expression); ok && expectedFinal != Void && literalTargetType(expr, expectedFinal) != nil {
		return true
	}
	// A generic function reference is instantiated from an expected function
	// type (issue #593).
	if id, ok := stmt.(*parse.Identifier); ok && expectedFinal != Void && c.isGenericFunctionReference(id) {
		return true
	}
	if onlyMatchFinal && expectedFinal != Void {
		switch s := stmt.(type) {
		case *parse.MatchExpression, *parse.ConditionalMatchExpression, *parse.SelectExpression, *parse.IfStatement,
			*parse.FunctionCall, *parse.FunctionValueCall, *parse.InstanceMethod, *parse.StaticFunction,
			*parse.StaticProperty, *parse.StructInstance, *parse.TupleLiteral, *parse.Try, *parse.UnsafeBlock,
			*parse.ListLiteral, *parse.MapLiteral:
			// A collection literal's elements convert to the declared
			// element type, as under a `let` annotation.
			return true
		case *parse.MutRef:
			// `mut <container literal>` needs the reference destination's
			// referent to type the fresh storage. Declaration-scope generics
			// participate; only unresolved call-inference variables opt out
			// (ADR 0057).
			if _, ok := expectedFinal.(*MutableRef); !ok || firstUnresolvedCallTypeVar(expectedFinal) != nil {
				return false
			}
			switch s.Operand.(type) {
			case *parse.ListLiteral, *parse.MapLiteral:
				return true
			}
			return false
		default:
			return false
		}
	}

	if expectedFinal == Void {
		switch stmt.(type) {
		case *parse.StrLiteral, *parse.RuneLiteral, *parse.BoolLiteral, *parse.VoidLiteral, *parse.NumLiteral, *parse.InterpolatedStr,
			*parse.Identifier, *parse.FunctionCall, *parse.FunctionValueCall, *parse.InstanceProperty, *parse.InstanceMethod, *parse.IndexAccess,
			*parse.UnaryExpression, *parse.BinaryExpression, *parse.ChainedComparison, *parse.StaticFunction,
			*parse.IfStatement, *parse.AnonymousFunction, *parse.ListLiteral, *parse.MapLiteral, *parse.TupleLiteral,
			*parse.MatchExpression, *parse.ConditionalMatchExpression, *parse.SelectExpression, *parse.StaticProperty,
			*parse.StructInstance, *parse.Try, *parse.BlockExpression, *parse.UnsafeBlock:
			return true
		default:
			return false
		}
	}

	switch stmt.(type) {
	case *parse.MatchExpression, *parse.ConditionalMatchExpression, *parse.SelectExpression, *parse.IfStatement,
		*parse.FunctionCall, *parse.FunctionValueCall, *parse.InstanceMethod, *parse.StaticFunction,
		*parse.ListLiteral, *parse.MapLiteral, *parse.TupleLiteral, *parse.AnonymousFunction, *parse.StaticProperty, *parse.StructInstance, *parse.UnsafeBlock, *parse.MutRef:
		return true
	default:
		return false
	}
}

func parseStatementsContainBreak(stmts []parse.Statement) bool {
	for _, stmt := range stmts {
		if parseStatementContainsBreak(stmt) {
			return true
		}
	}
	return false
}

func parseStatementContainsBreak(stmt parse.Statement) bool {
	switch s := stmt.(type) {
	case nil:
		return false
	case *parse.Break:
		return true
	case *parse.WhileLoop:
		return parseExpressionContainsBreak(s.Condition) || parseStatementsContainBreak(s.Body)
	case *parse.RangeLoop:
		return parseExpressionContainsBreak(s.Start) || parseExpressionContainsBreak(s.End) || parseStatementsContainBreak(s.Body)
	case *parse.ForInLoop:
		return parseExpressionContainsBreak(s.Iterable) || parseStatementsContainBreak(s.Body)
	case *parse.ForLoop:
		return parseStatementContainsBreak(s.Init) || parseExpressionContainsBreak(s.Condition) || parseStatementContainsBreak(s.Incrementer) || parseStatementsContainBreak(s.Body)
	case *parse.IfStatement:
		return parseExpressionContainsBreak(s.Condition) || parseStatementsContainBreak(s.Body) || parseStatementContainsBreak(s.Else)
	case *parse.MatchExpression, *parse.ConditionalMatchExpression, *parse.Try, *parse.BlockExpression, *parse.UnsafeBlock, *parse.AnonymousFunction:
		return parseExpressionContainsBreak(s.(parse.Expression))
	default:
		if expr, ok := stmt.(parse.Expression); ok {
			return parseExpressionContainsBreak(expr)
		}
		return false
	}
}

func parseExpressionContainsBreak(expr parse.Expression) bool {
	switch e := expr.(type) {
	case nil:
		return false
	case *parse.UnaryExpression:
		return parseExpressionContainsBreak(e.Operand)
	case *parse.BinaryExpression:
		return parseExpressionContainsBreak(e.Left) || parseExpressionContainsBreak(e.Right)
	case *parse.ChainedComparison:
		for _, operand := range e.Operands {
			if parseExpressionContainsBreak(operand) {
				return true
			}
		}
	case *parse.RangeExpression:
		return parseExpressionContainsBreak(e.Start) || parseExpressionContainsBreak(e.End)
	case *parse.InterpolatedStr:
		for _, chunk := range e.Chunks {
			if parseExpressionContainsBreak(chunk) {
				return true
			}
		}
	case *parse.FunctionCall:
		for _, arg := range e.Args {
			if parseExpressionContainsBreak(arg.Value) {
				return true
			}
		}
	case *parse.FunctionValueCall:
		if parseExpressionContainsBreak(e.Callee) {
			return true
		}
		for _, arg := range e.Args {
			if parseExpressionContainsBreak(arg.Value) {
				return true
			}
		}
	case *parse.InstanceProperty:
		return parseExpressionContainsBreak(e.Target) || parseExpressionContainsBreak(e.Property)
	case *parse.IndexAccess:
		return parseExpressionContainsBreak(e.Target) || parseExpressionContainsBreak(e.Index)
	case *parse.InstanceMethod:
		if parseExpressionContainsBreak(e.Target) {
			return true
		}
		for _, arg := range e.Method.Args {
			if parseExpressionContainsBreak(arg.Value) {
				return true
			}
		}
	case *parse.StaticProperty:
		return parseExpressionContainsBreak(e.Target) || parseExpressionContainsBreak(e.Property)
	case *parse.StaticFunction:
		if parseExpressionContainsBreak(e.Target) {
			return true
		}
		for _, arg := range e.Function.Args {
			if parseExpressionContainsBreak(arg.Value) {
				return true
			}
		}
	case *parse.ListLiteral:
		for _, item := range e.Items {
			if parseExpressionContainsBreak(item) {
				return true
			}
		}
	case *parse.TupleLiteral:
		for _, item := range e.Items {
			if parseExpressionContainsBreak(item) {
				return true
			}
		}
	case *parse.MapLiteral:
		for _, entry := range e.Entries {
			if parseExpressionContainsBreak(entry.Key) || parseExpressionContainsBreak(entry.Value) {
				return true
			}
		}
	case *parse.StructInstance:
		for _, prop := range e.Properties {
			if parseExpressionContainsBreak(prop.Value) {
				return true
			}
		}
	case *parse.SelectExpression:
		for _, arm := range e.Cases {
			if arm.Op != nil && parseExpressionContainsBreak(arm.Op) {
				return true
			}
			if parseStatementsContainBreak(arm.Body) {
				return true
			}
		}
	case *parse.MatchExpression:
		if parseExpressionContainsBreak(e.Subject) {
			return true
		}
		for _, matchCase := range e.Cases {
			if parseExpressionContainsBreak(matchCase.Pattern) || parseStatementsContainBreak(matchCase.Body) {
				return true
			}
		}
	case *parse.ConditionalMatchExpression:
		for _, matchCase := range e.Cases {
			if parseExpressionContainsBreak(matchCase.Condition) || parseStatementsContainBreak(matchCase.Body) {
				return true
			}
		}
	case *parse.Try:
		return parseExpressionContainsBreak(e.Expression) || parseStatementsContainBreak(e.CatchBlock)
	case *parse.BlockExpression:
		return parseStatementsContainBreak(e.Statements)
	case *parse.UnsafeBlock:
		return parseStatementsContainBreak(e.Statements)
	case *parse.AnonymousFunction:
		return false
	case *parse.VariableAssignment:
		return parseExpressionContainsBreak(e.Target) || parseExpressionContainsBreak(e.Value)
	case *parse.VariableDeclaration:
		return parseExpressionContainsBreak(e.Value)
	case *parse.TupleDestructure:
		return parseExpressionContainsBreak(e.Value)
	}
	return false
}

type unsafeCatchResultValueTypes struct {
	ok  []Type
	err []Type
}

func (t *unsafeCatchResultValueTypes) append(other unsafeCatchResultValueTypes) {
	t.ok = append(t.ok, other.ok...)
	t.err = append(t.err, other.err...)
}

func unsafeCatchValueTypes(block *Block) unsafeCatchResultValueTypes {
	return unsafeCatchValueTypesInBlock(block, nil)
}

func unsafeCatchValueTypesInBlock(block *Block, aliases map[string]unsafeCatchResultValueTypes) unsafeCatchResultValueTypes {
	if block == nil {
		return unsafeCatchResultValueTypes{}
	}
	finalExprIndex := -1
	for i := len(block.Stmts) - 1; i >= 0; i-- {
		if block.Stmts[i].Expr != nil {
			finalExprIndex = i
			break
		}
	}
	if finalExprIndex == -1 {
		return unsafeCatchResultValueTypes{}
	}
	aliases = cloneUnsafeCatchTypeAliases(aliases)
	for _, stmt := range block.Stmts[:finalExprIndex] {
		if stmt.Expr != nil {
			continue
		}
		if stmt.Break {
			aliases = map[string]unsafeCatchResultValueTypes{}
			continue
		}
		switch s := stmt.Stmt.(type) {
		case nil:
			continue
		case *VariableDef:
			aliases[s.Name] = unsafeCatchValueTypesFromExpression(s.Value, aliases)
		case *Reassignment:
			if target, ok := s.Target.(*Variable); ok {
				aliases[target.Name()] = unsafeCatchValueTypesFromExpression(s.Value, aliases)
			} else {
				aliases = map[string]unsafeCatchResultValueTypes{}
			}
		default:
			aliases = map[string]unsafeCatchResultValueTypes{}
		}
	}
	return unsafeCatchValueTypesFromExpression(block.Stmts[finalExprIndex].Expr, aliases)
}

func unsafeCatchValueTypesFromExpression(expr Expression, aliases map[string]unsafeCatchResultValueTypes) unsafeCatchResultValueTypes {
	if expr == nil {
		return unsafeCatchResultValueTypes{}
	}
	switch e := expr.(type) {
	case *Variable:
		if types, ok := aliases[e.Name()]; ok {
			return types
		}
	case *ModuleFunctionCall:
		if (e.Module == "Result" || e.Module == "ard/result") && e.Call != nil {
			switch e.Call.Name {
			case "ok":
				if len(e.Call.Args) == 1 {
					return unsafeCatchResultValueTypes{ok: []Type{e.Call.Args[0].Type()}}
				}
				return unsafeCatchResultValueTypes{}
			case "err":
				if len(e.Call.Args) == 1 {
					return unsafeCatchResultValueTypes{err: []Type{e.Call.Args[0].Type()}}
				}
				return unsafeCatchResultValueTypes{}
			}
		}
	case *Block:
		return unsafeCatchValueTypesInBlock(e, aliases)
	case *If:
		var out unsafeCatchResultValueTypes
		for _, branch := range e.Branches {
			out.append(unsafeCatchValueTypesInBlock(branch.Body, aliases))
		}
		out.append(unsafeCatchValueTypesInBlock(e.Else, aliases))
		return out
	case *PatternMatch:
		var out unsafeCatchResultValueTypes
		for _, arm := range e.Arms {
			out.append(unsafeCatchValueTypesInBlock(arm.Body, aliases))
		}
		return out
	case *ConditionalMatch:
		var out unsafeCatchResultValueTypes
		for _, matchCase := range e.Cases {
			out.append(unsafeCatchValueTypesInBlock(matchCase.Body, aliases))
		}
		out.append(unsafeCatchValueTypesInBlock(e.CatchAll, aliases))
		return out
	case *OptionMatch:
		var out unsafeCatchResultValueTypes
		if e.Some != nil {
			out.append(unsafeCatchValueTypesInBlock(e.Some.Body, aliases))
		}
		out.append(unsafeCatchValueTypesInBlock(e.None, aliases))
		return out
	}
	if result, ok := expr.Type().(*Result); ok {
		return unsafeCatchResultValueTypes{ok: []Type{result.val}, err: []Type{result.err}}
	}
	return unsafeCatchResultValueTypes{}
}

func cloneUnsafeCatchTypeAliases(aliases map[string]unsafeCatchResultValueTypes) map[string]unsafeCatchResultValueTypes {
	if len(aliases) == 0 {
		return map[string]unsafeCatchResultValueTypes{}
	}
	cloned := make(map[string]unsafeCatchResultValueTypes, len(aliases))
	for name, types := range aliases {
		cloned[name] = types
	}
	return cloned
}

func unsafeResultOkValueCompatible(expected Type, actual Type) bool {
	expected = deref(expected)
	actual = deref(actual)
	if expectedVar, ok := expected.(*TypeVar); ok {
		if expectedVar.bound && expectedVar.actual != nil {
			return unsafeResultOkValueCompatible(expectedVar.actual, actual)
		}
		actualVar, ok := actual.(*TypeVar)
		if !ok {
			return false
		}
		if actualVar.bound && actualVar.actual != nil {
			return unsafeResultOkValueCompatible(expected, actualVar.actual)
		}
		return expectedVar.name == actualVar.name
	}
	if actualVar, ok := actual.(*TypeVar); ok {
		if actualVar.bound && actualVar.actual != nil {
			return unsafeResultOkValueCompatible(expected, actualVar.actual)
		}
		return false
	}
	if !hasGenericsInType(expected) && !hasGenericsInType(actual) {
		return expected.equal(actual)
	}

	switch expectedType := expected.(type) {
	case *List:
		actualType, ok := actual.(*List)
		return ok && unsafeResultOkValueCompatible(expectedType.of, actualType.of)
	case *Slice:
		actualType, ok := actual.(*Slice)
		return ok && unsafeResultOkValueCompatible(expectedType.of, actualType.of)
	case *Chan:
		actualType, ok := actual.(*Chan)
		return ok && unsafeResultOkValueCompatible(expectedType.of, actualType.of)
	case *Receiver:
		actualType, ok := actual.(*Receiver)
		return ok && unsafeResultOkValueCompatible(expectedType.of, actualType.of)
	case *Sender:
		actualType, ok := actual.(*Sender)
		return ok && unsafeResultOkValueCompatible(expectedType.of, actualType.of)
	case *Map:
		actualType, ok := actual.(*Map)
		return ok && unsafeResultOkValueCompatible(expectedType.key, actualType.key) && unsafeResultOkValueCompatible(expectedType.value, actualType.value)
	case *Maybe:
		actualType, ok := actual.(*Maybe)
		return ok && unsafeResultOkValueCompatible(expectedType.of, actualType.of)
	case *Result:
		actualType, ok := actual.(*Result)
		return ok && unsafeResultOkValueCompatible(expectedType.val, actualType.val) && unsafeResultOkValueCompatible(expectedType.err, actualType.err)
	case *Tuple:
		actualType, ok := actual.(*Tuple)
		if !ok || len(expectedType.elements) != len(actualType.elements) {
			return false
		}
		for i := range expectedType.elements {
			if !unsafeResultOkValueCompatible(expectedType.elements[i], actualType.elements[i]) {
				return false
			}
		}
		return true
	case *MutableRef:
		actualType, ok := actual.(*MutableRef)
		return ok && unsafeResultOkValueCompatible(expectedType.of, actualType.of)
	case *StructDef:
		actualType, ok := actual.(*StructDef)
		if !ok || expectedType.Name != actualType.Name || expectedType.ModulePath != actualType.ModulePath || len(expectedType.TypeArgs) != len(actualType.TypeArgs) {
			return false
		}
		for i := range expectedType.TypeArgs {
			if !unsafeResultOkValueCompatible(expectedType.TypeArgs[i], actualType.TypeArgs[i]) {
				return false
			}
		}
		return true
	case *FunctionDef:
		actualType, ok := actual.(*FunctionDef)
		if !ok || len(expectedType.Parameters) != len(actualType.Parameters) {
			return false
		}
		for i := range expectedType.Parameters {
			eMut, eType := normalizedParamMutability(expectedType.Parameters[i])
			aMut, aType := normalizedParamMutability(actualType.Parameters[i])
			if eMut != aMut || !unsafeResultOkValueCompatible(eType, aType) {
				return false
			}
		}
		return unsafeResultOkValueCompatible(expectedType.ReturnType, actualType.ReturnType)
	}

	if hasGenericsInType(expected) || hasGenericsInType(actual) {
		return false
	}
	return expected.equal(actual)
}

func (c *Checker) validateUnsafeCatchResults(block *Block, resultType *Result, loc parse.Location) {
	if block == nil || resultType == nil {
		return
	}
	for _, stmt := range block.Stmts {
		c.validateUnsafeCatchResultsInStatement(stmt, resultType, loc)
	}
}

func (c *Checker) validateUnsafeCatchResultsInStatement(stmt Statement, resultType *Result, loc parse.Location) {
	if stmt.Expr != nil {
		c.validateUnsafeCatchResultsInExpression(stmt.Expr, resultType, loc)
	}
	if stmt.Stmt == nil {
		return
	}
	switch s := stmt.Stmt.(type) {
	case *VariableDef:
		c.validateUnsafeCatchResultsInExpression(s.Value, resultType, loc)
	case *TupleDestructure:
		c.validateUnsafeCatchResultsInExpression(s.Value, resultType, loc)
	case *Reassignment:
		c.validateUnsafeCatchResultsInExpression(s.Target, resultType, loc)
		c.validateUnsafeCatchResultsInExpression(s.Value, resultType, loc)
	case *WhileLoop:
		c.validateUnsafeCatchResultsInExpression(s.Condition, resultType, loc)
		c.validateUnsafeCatchResults(s.Body, resultType, loc)
	case *ForIntRange:
		c.validateUnsafeCatchResultsInExpression(s.Start, resultType, loc)
		c.validateUnsafeCatchResultsInExpression(s.End, resultType, loc)
		c.validateUnsafeCatchResults(s.Body, resultType, loc)
	case *ForInStr:
		c.validateUnsafeCatchResultsInExpression(s.Value, resultType, loc)
		c.validateUnsafeCatchResults(s.Body, resultType, loc)
	case *ForInList:
		c.validateUnsafeCatchResultsInExpression(s.List, resultType, loc)
		c.validateUnsafeCatchResults(s.Body, resultType, loc)
	case *ForInMap:
		c.validateUnsafeCatchResultsInExpression(s.Map, resultType, loc)
		c.validateUnsafeCatchResults(s.Body, resultType, loc)
	case *ForLoop:
		if s.Init != nil {
			c.validateUnsafeCatchResultsInExpression(s.Init.Value, resultType, loc)
		}
		c.validateUnsafeCatchResultsInExpression(s.Condition, resultType, loc)
		if s.Update != nil {
			c.validateUnsafeCatchResultsInExpression(s.Update.Target, resultType, loc)
			c.validateUnsafeCatchResultsInExpression(s.Update.Value, resultType, loc)
		}
		c.validateUnsafeCatchResults(s.Body, resultType, loc)
	}
}

func (c *Checker) validateUnsafeCatchResultsInExpression(expr Expression, resultType *Result, loc parse.Location) {
	if expr == nil {
		return
	}
	switch e := expr.(type) {
	case *TryOp:
		c.validateUnsafeCatchResultsInExpression(e.Expr(), resultType, loc)
		if e.CatchBlock != nil {
			if catchResult, ok := e.CatchBlock.Type().(*Result); ok && validationEqualTypes(catchResult.err, resultType.err) {
				catchTypes := unsafeCatchValueTypes(e.CatchBlock)
				for _, okType := range catchTypes.ok {
					if !unsafeResultOkValueCompatible(resultType.val, okType) {
						c.addTypeMismatch(resultType, MakeResult(okType, catchResult.err), loc)
					}
				}
				for _, errType := range catchTypes.err {
					if !unsafeResultOkValueCompatible(resultType.err, errType) {
						c.addTypeMismatch(resultType, MakeResult(catchResult.val, errType), loc)
					}
				}
			}
			c.validateUnsafeCatchResults(e.CatchBlock, resultType, loc)
		}
	case *Block:
		c.validateUnsafeCatchResults(e, resultType, loc)
	case *UnsafeBlock:
		if nestedResult, ok := e.Type().(*Result); ok {
			c.validateUnsafeCatchResults(e.Body, nestedResult, loc)
		}
	case *If:
		for _, branch := range e.Branches {
			c.validateUnsafeCatchResultsInExpression(branch.Condition, resultType, loc)
			c.validateUnsafeCatchResults(branch.Body, resultType, loc)
		}
		c.validateUnsafeCatchResults(e.Else, resultType, loc)
	case *PatternMatch:
		c.validateUnsafeCatchResultsInExpression(e.Subject, resultType, loc)
		for _, arm := range e.Arms {
			c.validateUnsafeCatchResults(arm.Body, resultType, loc)
		}
	case *ConditionalMatch:
		for _, matchCase := range e.Cases {
			c.validateUnsafeCatchResultsInExpression(matchCase.Condition, resultType, loc)
			c.validateUnsafeCatchResults(matchCase.Body, resultType, loc)
		}
		c.validateUnsafeCatchResults(e.CatchAll, resultType, loc)
	case *OptionMatch:
		c.validateUnsafeCatchResultsInExpression(e.Subject, resultType, loc)
		if e.Some != nil {
			c.validateUnsafeCatchResults(e.Some.Body, resultType, loc)
		}
		c.validateUnsafeCatchResults(e.None, resultType, loc)
	case *Negation:
		c.validateUnsafeCatchResultsInExpression(e.Value, resultType, loc)
	case *Not:
		c.validateUnsafeCatchResultsInExpression(e.Value, resultType, loc)
	case *MutableRefExpr:
		c.validateUnsafeCatchResultsInExpression(e.Operand, resultType, loc)
	case *IntAddition:
		c.validateUnsafeCatchResultsInExpression(e.Left, resultType, loc)
		c.validateUnsafeCatchResultsInExpression(e.Right, resultType, loc)
	case *IntSubtraction:
		c.validateUnsafeCatchResultsInExpression(e.Left, resultType, loc)
		c.validateUnsafeCatchResultsInExpression(e.Right, resultType, loc)
	case *IntMultiplication:
		c.validateUnsafeCatchResultsInExpression(e.Left, resultType, loc)
		c.validateUnsafeCatchResultsInExpression(e.Right, resultType, loc)
	case *IntDivision:
		c.validateUnsafeCatchResultsInExpression(e.Left, resultType, loc)
		c.validateUnsafeCatchResultsInExpression(e.Right, resultType, loc)
	case *IntModulo:
		c.validateUnsafeCatchResultsInExpression(e.Left, resultType, loc)
		c.validateUnsafeCatchResultsInExpression(e.Right, resultType, loc)
	case *IntBitwise:
		c.validateUnsafeCatchResultsInExpression(e.Left, resultType, loc)
		c.validateUnsafeCatchResultsInExpression(e.Right, resultType, loc)
	case *IntBitNot:
		c.validateUnsafeCatchResultsInExpression(e.Value, resultType, loc)
	case *IntGreater:
		c.validateUnsafeCatchResultsInExpression(e.Left, resultType, loc)
		c.validateUnsafeCatchResultsInExpression(e.Right, resultType, loc)
	case *IntGreaterEqual:
		c.validateUnsafeCatchResultsInExpression(e.Left, resultType, loc)
		c.validateUnsafeCatchResultsInExpression(e.Right, resultType, loc)
	case *IntLess:
		c.validateUnsafeCatchResultsInExpression(e.Left, resultType, loc)
		c.validateUnsafeCatchResultsInExpression(e.Right, resultType, loc)
	case *IntLessEqual:
		c.validateUnsafeCatchResultsInExpression(e.Left, resultType, loc)
		c.validateUnsafeCatchResultsInExpression(e.Right, resultType, loc)
	case *FloatAddition:
		c.validateUnsafeCatchResultsInExpression(e.Left, resultType, loc)
		c.validateUnsafeCatchResultsInExpression(e.Right, resultType, loc)
	case *FloatSubtraction:
		c.validateUnsafeCatchResultsInExpression(e.Left, resultType, loc)
		c.validateUnsafeCatchResultsInExpression(e.Right, resultType, loc)
	case *FloatMultiplication:
		c.validateUnsafeCatchResultsInExpression(e.Left, resultType, loc)
		c.validateUnsafeCatchResultsInExpression(e.Right, resultType, loc)
	case *FloatDivision:
		c.validateUnsafeCatchResultsInExpression(e.Left, resultType, loc)
		c.validateUnsafeCatchResultsInExpression(e.Right, resultType, loc)
	case *FloatGreater:
		c.validateUnsafeCatchResultsInExpression(e.Left, resultType, loc)
		c.validateUnsafeCatchResultsInExpression(e.Right, resultType, loc)
	case *FloatGreaterEqual:
		c.validateUnsafeCatchResultsInExpression(e.Left, resultType, loc)
		c.validateUnsafeCatchResultsInExpression(e.Right, resultType, loc)
	case *FloatLess:
		c.validateUnsafeCatchResultsInExpression(e.Left, resultType, loc)
		c.validateUnsafeCatchResultsInExpression(e.Right, resultType, loc)
	case *FloatLessEqual:
		c.validateUnsafeCatchResultsInExpression(e.Left, resultType, loc)
		c.validateUnsafeCatchResultsInExpression(e.Right, resultType, loc)
	case *StrAddition:
		c.validateUnsafeCatchResultsInExpression(e.Left, resultType, loc)
		c.validateUnsafeCatchResultsInExpression(e.Right, resultType, loc)
	case *StrLess:
		c.validateUnsafeCatchResultsInExpression(e.Left, resultType, loc)
		c.validateUnsafeCatchResultsInExpression(e.Right, resultType, loc)
	case *StrLessEqual:
		c.validateUnsafeCatchResultsInExpression(e.Left, resultType, loc)
		c.validateUnsafeCatchResultsInExpression(e.Right, resultType, loc)
	case *StrGreater:
		c.validateUnsafeCatchResultsInExpression(e.Left, resultType, loc)
		c.validateUnsafeCatchResultsInExpression(e.Right, resultType, loc)
	case *StrGreaterEqual:
		c.validateUnsafeCatchResultsInExpression(e.Left, resultType, loc)
		c.validateUnsafeCatchResultsInExpression(e.Right, resultType, loc)
	case *Equality:
		c.validateUnsafeCatchResultsInExpression(e.Left, resultType, loc)
		c.validateUnsafeCatchResultsInExpression(e.Right, resultType, loc)
	case *Inequality:
		c.validateUnsafeCatchResultsInExpression(e.Left, resultType, loc)
		c.validateUnsafeCatchResultsInExpression(e.Right, resultType, loc)
	case *And:
		c.validateUnsafeCatchResultsInExpression(e.Left, resultType, loc)
		c.validateUnsafeCatchResultsInExpression(e.Right, resultType, loc)
	case *Or:
		c.validateUnsafeCatchResultsInExpression(e.Left, resultType, loc)
		c.validateUnsafeCatchResultsInExpression(e.Right, resultType, loc)
	case *StrMethod:
		c.validateUnsafeCatchResultsInExpression(e.Subject, resultType, loc)
		for _, arg := range e.Args {
			c.validateUnsafeCatchResultsInExpression(arg, resultType, loc)
		}
	case *ByteMethod:
		c.validateUnsafeCatchResultsInExpression(e.Subject, resultType, loc)
	case *RuneMethod:
		c.validateUnsafeCatchResultsInExpression(e.Subject, resultType, loc)
	case *IntMethod:
		c.validateUnsafeCatchResultsInExpression(e.Subject, resultType, loc)
	case *FloatMethod:
		c.validateUnsafeCatchResultsInExpression(e.Subject, resultType, loc)
	case *BoolMethod:
		c.validateUnsafeCatchResultsInExpression(e.Subject, resultType, loc)
	case *ListMethod:
		c.validateUnsafeCatchResultsInExpression(e.Subject, resultType, loc)
		for _, arg := range e.Args {
			c.validateUnsafeCatchResultsInExpression(arg, resultType, loc)
		}
	case *MapMethod:
		c.validateUnsafeCatchResultsInExpression(e.Subject, resultType, loc)
		for _, arg := range e.Args {
			c.validateUnsafeCatchResultsInExpression(arg, resultType, loc)
		}
	case *MaybeMethod:
		c.validateUnsafeCatchResultsInExpression(e.Subject, resultType, loc)
		for _, arg := range e.Args {
			c.validateUnsafeCatchResultsInExpression(arg, resultType, loc)
		}
	case *ResultMethod:
		c.validateUnsafeCatchResultsInExpression(e.Subject, resultType, loc)
		for _, arg := range e.Args {
			c.validateUnsafeCatchResultsInExpression(arg, resultType, loc)
		}
	case *ListLiteral:
		for _, item := range e.Elements {
			c.validateUnsafeCatchResultsInExpression(item, resultType, loc)
		}
	case *TupleLiteral:
		for _, item := range e.Elements {
			c.validateUnsafeCatchResultsInExpression(item, resultType, loc)
		}
	case *MapLiteral:
		for _, key := range e.Keys {
			c.validateUnsafeCatchResultsInExpression(key, resultType, loc)
		}
		for _, value := range e.Values {
			c.validateUnsafeCatchResultsInExpression(value, resultType, loc)
		}
	case *StructInstance:
		for _, field := range e.Fields {
			c.validateUnsafeCatchResultsInExpression(field.Value, resultType, loc)
		}
	case *FunctionCall:
		for _, arg := range e.Args {
			c.validateUnsafeCatchResultsInExpression(arg, resultType, loc)
		}
	case *FunctionValueCall:
		c.validateUnsafeCatchResultsInExpression(e.Callee, resultType, loc)
		for _, arg := range e.Args {
			c.validateUnsafeCatchResultsInExpression(arg, resultType, loc)
		}
	case *InstanceProperty:
		c.validateUnsafeCatchResultsInExpression(e.Subject, resultType, loc)
	case *InstanceMethod:
		c.validateUnsafeCatchResultsInExpression(e.Subject, resultType, loc)
		if e.Method != nil {
			for _, arg := range e.Method.Args {
				c.validateUnsafeCatchResultsInExpression(arg, resultType, loc)
			}
		}
	case *ModuleFunctionCall:
		if e.Call != nil {
			for _, arg := range e.Call.Args {
				c.validateUnsafeCatchResultsInExpression(arg, resultType, loc)
			}
		}
	case *UnsafeCast:
		c.validateUnsafeCatchResultsInExpression(e.Value, resultType, loc)
	case *UnsafeIsNil:
		c.validateUnsafeCatchResultsInExpression(e.Value, resultType, loc)
	case *ModuleStructInstance:
		if e.Property != nil {
			for _, field := range e.Property.Fields {
				c.validateUnsafeCatchResultsInExpression(field.Value, resultType, loc)
			}
		}
	case *TemplateStr:
		for _, chunk := range e.Chunks {
			c.validateUnsafeCatchResultsInExpression(chunk, resultType, loc)
		}
	case *Panic:
		c.validateUnsafeCatchResultsInExpression(e.Message, resultType, loc)
	}
}

// primeGoResolver loads the check's whole Go import closure into one
// go/packages session before any import binds (ADR 0044). When a caller did
// not provide a resolver, the checker builds the same project-aware resolver
// used by production drivers. Priming is idempotent — drivers that already
// primed resolve everything from cache — and directly constructed checkers
// (tests, tools) share one go/types universe too. A prime error means the
// pre-scan missed a path, which is a compiler bug; when the miss lives only in
// a transitive module, the sub-module's own check surfaces it at its `use`
// statement instead.
//
// The type assertion is part of the contract: the LSP wraps its resolver
// (lockedGoResolver), intentionally opting out of per-check auto-prime
// because the engine owns session priming with the workspace-wide union.
func (c *Checker) primeGoResolver() {
	resolver, ok := c.options.GoResolver.(*GoPackagesResolver)
	if ok && resolver == nil {
		// A typed nil carries a non-nil interface value; treat it like an
		// omitted resolver rather than panicking during import resolution.
		c.options.GoResolver = nil
	} else if c.options.GoResolver != nil && !ok {
		if primer, ok := c.options.GoResolver.(ForeignImportPrimer); ok {
			imports := CollectForeignImports(c.moduleResolver, GoImportScanEntry{Program: c.input, ModulePath: c.modulePath, Selected: true, Platform: c.targetPlatform()})
			_ = primer.PrimeForeignImports(c.moduleResolver, imports)
		}
		return
	}
	if resolver != nil && resolver.primed {
		// Imported modules are checked with the root's resolver, which the
		// root already primed with the whole program's Go import closure.
		// Priming is one-shot, so a second Prime call could only report a
		// coverage gap that the import-resolution pass reports anyway;
		// skipping the pre-scan avoids rescanning the import graph once per
		// module.
		return
	}
	imports := CollectForeignImports(c.moduleResolver, GoImportScanEntry{Program: c.input, ModulePath: c.modulePath, Selected: true, Platform: c.targetPlatform()})
	if len(imports.Go) == 0 && len(imports.C) == 0 && !imports.CRuntime {
		return
	}
	if resolver == nil {
		projectRoot := filepath.Dir(c.filePath)
		var buildTags []string
		var projectInfo *ProjectInfo
		if c.moduleResolver != nil {
			projectInfo = c.moduleResolver.GetProjectInfo()
			if projectInfo != nil {
				if projectInfo.RootPath != "" {
					projectRoot = projectInfo.RootPath
				}
				buildTags = projectInfo.Go.BuildTags
			}
		}
		resolver = NewGoPackagesResolver(projectRoot, buildTags)
		resolver.DependencyModuleRoots = DependencyGoModuleRoots(projectInfo)
		resolver.Platform = c.options.Platform
		if resolver.Platform.IsZero() && projectInfo != nil {
			resolver.Platform = projectInfo.Platform
		}
		resolver.UseProjectCToolchain(projectInfo)
		c.options.GoResolver = resolver
		if c.moduleResolver != nil {
			// Checked modules may retain foreign types from an earlier default
			// resolver. A fresh Go session has a different go/types universe,
			// so those modules must be checked again in this session. Explicit
			// resolver owners retain their cache and session lifecycle.
			c.moduleResolver.moduleCache = map[string]Module{}
			c.moduleResolver.failedModules = nil
		}
	}
	// A coverage miss is reported by the normal import-resolution pass below,
	// which has the exact importing path and avoids duplicate diagnostics. A
	// transitive-only miss is reported when that module is checked.
	_ = resolver.PrimeImports(c.moduleResolver, imports)
}

// mutRefPlaceName renders a place expression for diagnostics without
// falling back to Go struct formatting for complex subjects.
func mutRefPlaceName(operand Expression) string {
	switch e := operand.(type) {
	case *Variable:
		return e.Name()
	case *InstanceProperty:
		return mutRefPlaceName(e.Subject) + "." + e.Property
	case *ForeignFieldAccess:
		return mutRefPlaceName(e.Subject) + "." + e.Symbol
	}
	return "value"
}

// expectedFunctionTypeForClosure returns the function signature a closure
// literal should check against, or nil when the expected type provides none.
// A bare `*FunctionDef` counts only when it is a function *type* (marked with
// the "<function>" name) rather than a specific named function's type. A
// named Go func type (for example http.HandlerFunc) carries its signature as
// the foreign type's underlying function; closures check against that
// signature so parameters infer and a value-producing body is discarded for
// void callbacks, mirroring Go's unnamed-to-named assignability.
func expectedFunctionTypeForClosure(expected Type) *FunctionDef {
	switch expected := expected.(type) {
	case *FunctionDef:
		if expected.Name == "<function>" {
			return expected
		}
	case *ForeignType:
		if expected.Pointer {
			return nil
		}
		if fn, ok := expected.Underlying.(*FunctionDef); ok {
			return fn
		}
	}
	return nil
}

func (c *Checker) checkMatchArmBlock(stmts []parse.Statement, setup func()) *Block {
	expectedType := c.expectedExpr
	discardFinal := c.matchArmDiscardContext || expectedType == Void
	c.expectedExpr = nil
	var block *Block
	if expectedType == nil || expectedType == Void {
		block = c.checkBlockWithInferredFinalValue(stmts, setup, discardFinal)
	} else {
		block = c.checkBlockWithExpected(stmts, setup, expectedType, false)
	}
	c.expectedExpr = expectedType
	return block
}

func (c *Checker) checkBlockWithInferredFinalValue(stmts []parse.Statement, setup func(), finalDiscardContext bool) *Block {
	if len(stmts) == 0 {
		return &Block{Stmts: []Statement{}}
	}

	parent := c.scope
	newScope := makeScope(parent)
	c.scope = &newScope
	defer func() {
		c.scope = parent
	}()

	if setup != nil {
		setup()
	}

	lastExprIndex := -1
	for i := len(stmts) - 1; i >= 0; i-- {
		if stmts[i] == nil {
			continue
		}
		if _, ok := stmts[i].(*parse.Comment); ok {
			continue
		}
		if c.canCheckStatementAsExpectedExpression(stmts[i], Void, false) {
			lastExprIndex = i
		}
		break
	}

	block := &Block{Stmts: make([]Statement, len(stmts))}
	finalIndex := finalValueStatementIndex(stmts)
	for i := range stmts {
		before := c.markFailures()
		if i == lastExprIndex {
			var expr Expression
			if finalDiscardContext {
				expr = c.withDiscardExprContext(func() Expression {
					return c.checkExpr(stmts[i].(parse.Expression))
				})
			} else {
				expr = c.checkValueExpr(stmts[i].(parse.Expression))
			}
			if expr != nil {
				block.Stmts[i] = Statement{Expr: expr, Location: stmts[i].GetLocation()}
			}
		} else if stmt := c.checkStmt(&stmts[i]); stmt != nil {
			block.Stmts[i] = *stmt
		}
		c.markFailedFinal(block, i, finalIndex, before)
	}
	return block
}

// finalValueStatementIndex returns the index of the statement that provides a
// block's value, or -1 when the block ends in a statement that never produces
// one (a declaration, assignment, or loop).
func finalValueStatementIndex(stmts []parse.Statement) int {
	for i := len(stmts) - 1; i >= 0; i-- {
		switch stmts[i].(type) {
		case nil, *parse.Comment:
			continue
		case *parse.VariableDeclaration, *parse.TupleDestructure, *parse.VariableAssignment, *parse.Break, *parse.Defer,
			*parse.WhileLoop, *parse.ForLoop, *parse.RangeLoop, *parse.ForInLoop,
			*parse.TraitDefinition, *parse.TraitImplementation, *parse.TypeDeclaration,
			*parse.EnumDefinition, *parse.StructDefinition, *parse.ImplBlock:
			return -1
		}
		return i
	}
	return -1
}

// markFailedFinal records that the block's final value statement failed: it
// produced no checked result and reported an error. The block then has the
// error type, so its consumers do not report a follow-on mismatch (ADR 0074).
func (c *Checker) markFailedFinal(block *Block, index int, finalIndex int, before failureMark) {
	if index != finalIndex {
		return
	}
	stmt := block.Stmts[index]
	if stmt.Expr == nil && stmt.Stmt == nil && c.failedSince(before) {
		block.failedFinal = true
	}
}

// failureMark snapshots the checker's failure state so a caller can tell
// whether checking a construct failed, either by reporting an error or by
// silently propagating an already reported one (ADR 0074).
type failureMark struct {
	diagnostics    int
	silentFailures int
}

func (c *Checker) markFailures() failureMark {
	return failureMark{diagnostics: len(c.diagnostics), silentFailures: c.silentFailures}
}

func (c *Checker) failedSince(mark failureMark) bool {
	return c.silentFailures > mark.silentFailures || c.hasErrorsSince(mark.diagnostics)
}

// failSilently records a failure caused by an already reported error, such as
// a reference to a binding whose initializer failed (ADR 0074).
func (c *Checker) failSilently() {
	c.silentFailures++
}

// mayContainInvalidType reports whether the error type can exist yet. It is
// only produced alongside a diagnostic, so error-free checking skips the
// containment walk.
func (c *Checker) mayContainInvalidType() bool {
	return len(c.diagnostics) > 0 || c.silentFailures > 0
}

func (c *Checker) withExpectedExpr(expected Type, check func() Expression) Expression {
	previousExpected := c.expectedExpr
	previousDiscard := c.discardExprContext
	c.expectedExpr = expected
	c.discardExprContext = expected == Void
	defer func() {
		c.expectedExpr = previousExpected
		c.discardExprContext = previousDiscard
	}()
	return check()
}

func (c *Checker) withDiscardExprContext(check func() Expression) Expression {
	previous := c.discardExprContext
	c.discardExprContext = true
	defer func() {
		c.discardExprContext = previous
	}()
	return check()
}

func (c *Checker) withValueExprContext(check func()) {
	previous := c.discardExprContext
	c.discardExprContext = false
	defer func() {
		c.discardExprContext = previous
	}()
	check()
}

func (c *Checker) checkValueExpr(expr parse.Expression) Expression {
	var checked Expression
	c.withValueExprContext(func() {
		checked = c.checkExpr(expr)
	})
	return checked
}

func (c *Checker) checkMap(declaredType Type, expr *parse.MapLiteral) *MapLiteral {
	// A named Go map type accepts an Ard map literal: Go assignability allows
	// an unnamed map value where the named type is expected.
	if foreign, ok := declaredType.(*ForeignType); ok && !foreign.Pointer && foreign.MapKey != nil && foreign.MapValue != nil {
		declaredType = MakeMap(foreign.MapKey, foreign.MapValue)
	}
	// Handle empty map with declared type
	if len(expr.Entries) == 0 {
		if declaredType != nil {
			mapType, ok := declaredType.(*Map)
			if !ok {
				c.addDiagnostic(expectedMapTypeDiagnostic{Actual: declaredType, Span: c.sourceSpan(expr.GetLocation())}.build())
				return nil
			}

			// Return empty map with the declared type
			return &MapLiteral{
				Keys:      []Expression{},
				Values:    []Expression{},
				_type:     mapType,
				KeyType:   mapType.Key(),
				ValueType: mapType.Value(),
			}
		} else {
			// Empty map without a declared type is an error
			var bindingSpan *SourceSpan
			bindingName := ""
			if c.emptyCollectionBinding != nil {
				span := c.emptyCollectionBinding.Span
				bindingSpan = &span
				bindingName = c.emptyCollectionBinding.Name
			}
			c.addDiagnostic(emptyCollectionNeedsTypeDiagnostic{
				Kind: emptyMapCollection, LiteralSpan: c.sourceSpan(expr.GetLocation()), BindingName: bindingName, BindingSpan: bindingSpan,
			}.build())
			return nil
		}
	}

	// Handle non-empty map
	if declaredType != nil {
		mapType, ok := declaredType.(*Map)
		if !ok {
			c.addDiagnostic(expectedMapTypeDiagnostic{Actual: declaredType, Span: c.sourceSpan(expr.GetLocation())}.build())
			return nil
		}

		expectedKeyType := mapType.key
		expectedValueType := mapType.value

		keys := make([]Expression, len(expr.Entries))
		values := make([]Expression, len(expr.Entries))

		hasError := false
		for i, entry := range expr.Entries {
			// Check both sides against their destination types so nested
			// literals and representation-bearing conversions retain context.
			key := c.checkExprAs(entry.Key, expectedKeyType)
			if key == nil {
				hasError = true
				continue
			}
			keys[i] = key

			value := c.checkExprAs(entry.Value, expectedValueType)
			if value == nil {
				hasError = true
				continue
			}
			values[i] = value
		}

		if hasError {
			return nil
		}

		return &MapLiteral{
			Keys:      keys,
			Values:    values,
			_type:     mapType,
			KeyType:   mapType.Key(),
			ValueType: mapType.Value(),
		}
	}

	// Type inference for non-empty maps without declared type
	keys := make([]Expression, len(expr.Entries))
	values := make([]Expression, len(expr.Entries))

	// Check the first entry to determine key and value types
	firstKey := c.checkExpr(expr.Entries[0].Key)
	firstValue := c.checkExpr(expr.Entries[0].Value)

	if firstKey == nil || firstValue == nil {
		return nil
	}

	keyType := firstKey.Type()
	valueType := firstValue.Type()
	keys[0] = firstKey
	values[0] = firstValue

	// Check that all entries have consistent types
	for i := 1; i < len(expr.Entries); i++ {
		key := c.checkExpr(expr.Entries[i].Key)
		if key == nil {
			keyType = Void
			continue
		}
		if merged, ok := commonResultType(keyType, key.Type()); ok {
			keyType = merged
		} else {
			legacyMessage := fmt.Sprintf("Map key type mismatch: Expected %s, got %s", keyType, key.Type())
			c.addTypeMismatchWithLegacy(keyType, key.Type(), legacyMessage, expr.Entries[i].Key.GetLocation())
			continue
		}
		keys[i] = key

		value := c.checkExpr(expr.Entries[i].Value)
		if value == nil {
			valueType = Void
			continue
		}
		if merged, ok := commonResultType(valueType, value.Type()); ok {
			valueType = merged
		} else {
			legacyMessage := fmt.Sprintf("Map value type mismatch: Expected %s, got %s", valueType, value.Type())
			c.addTypeMismatchWithLegacy(valueType, value.Type(), legacyMessage, expr.Entries[i].Value.GetLocation())
			continue
		}
		values[i] = value
	}

	// A map whose key or value expressions never return is itself never
	// constructed. Use unit for those otherwise unconstrained representation
	// slots so checker-only Never cannot enter AIR.
	if IsNever(keyType) {
		keyType = Void
	}
	if IsNever(valueType) {
		valueType = Void
	}

	// Create and return the map
	c.validateMapKeyType(keyType, expr.Entries[0].Key.GetLocation())
	mapType := MakeMap(keyType, valueType)
	return &MapLiteral{
		Keys:      keys,
		Values:    values,
		_type:     mapType,
		KeyType:   keyType,
		ValueType: valueType,
	}
}

func (c *Checker) validateForeignStructInstance(foreign *ForeignType, typeArgs []parse.DeclaredType, properties []parse.StructValue, loc parse.Location) *ForeignStructInstance {
	spansMark := c.spansMark()
	defer c.markStructFieldShorthands(properties, spansMark)
	if foreign == nil || foreign.Target != "go" || foreign.Pointer || !foreign.Struct {
		c.addDiagnostic(invalidGoStructLiteralDiagnostic{Span: c.sourceSpan(loc), Message: "Go struct literals require a non-pointer Go struct type"}.build())
		return nil
	}
	foreign = c.instantiateForeignStructForLiteral(foreign, typeArgs, properties, loc)
	if foreign == nil {
		return nil
	}
	if !foreign.FieldsLoaded && foreign.LoadFields != nil {
		foreign.Fields, foreign.UnsupportedFields = foreign.LoadFields()
		foreign.FieldsLoaded = true
	}
	fields := make([]StructFieldValue, 0, len(properties))
	seen := map[string]SourceSpan{}
	for _, property := range properties {
		name := property.Name.Name
		fieldType := foreign.Fields[name]
		if fieldType == nil {
			if reason := foreign.UnsupportedFields[name]; reason != "" {
				c.addUnsupportedGoEntity("field", fmt.Sprintf("%s.%s", foreign, name), reason, "Unsupported foreign field", property.GetLocation())
			} else {
				c.addUnresolvedReference(unknownStructField, name, property.GetLocation())
			}
			continue
		}
		if original, duplicate := seen[name]; duplicate {
			c.addDiagnostic(duplicateStructLiteralFieldDiagnostic{
				Name: name, Span: c.sourceSpan(property.Name.GetLocation()), PreviousSpan: original,
			}.build())
			continue
		}
		seen[name] = c.sourceSpan(property.Name.GetLocation())
		value := c.checkExprAs(property.Value, fieldType)
		if value == nil {
			continue
		}
		if converted, ok := unsafePointerConversion(fieldType, value); ok {
			value = converted
		} else if !c.areCompatible(fieldType, value.Type()) {
			c.addTypeMismatch(fieldType, value.Type(), property.Value.GetLocation())
			continue
		}
		c.warnCPointerMismatch(fieldType, value.Type(), property.Value.GetLocation())
		fields = append(fields, StructFieldValue{Name: goSymbolName(foreign.Namespace, name), Value: value})
	}
	return &ForeignStructInstance{Target: foreign.Target, Namespace: foreign.Namespace, Qualifier: foreign.Qualifier, Name: foreign.Name, Fields: fields, _type: foreign}
}

func (c *Checker) instantiateForeignStructForLiteral(foreign *ForeignType, typeArgs []parse.DeclaredType, properties []parse.StructValue, loc parse.Location) *ForeignType {
	named, ok := foreign.GoType.(*gotypes.Named)
	if !ok {
		if len(typeArgs) > 0 {
			c.addDiagnostic(invalidGoStructTypeArgumentsDiagnostic{
				Span: c.sourceSpan(declaredTypeLocation(typeArgs[0], loc)), LegacyMessage: "Go struct literal type arguments require a named Go type", Primary: "type arguments require a named Go type",
			}.build())
			return nil
		}
		return foreign
	}
	params := named.TypeParams()
	if params == nil || params.Len() == 0 {
		if len(typeArgs) > 0 {
			legacy := fmt.Sprintf("Go type %s is not generic", foreign)
			c.addDiagnostic(invalidGoStructTypeArgumentsDiagnostic{
				Span: c.sourceSpan(declaredTypeLocation(typeArgs[0], loc)), LegacyMessage: legacy, Primary: fmt.Sprintf("`%s` is not generic", foreign),
			}.build())
			return nil
		}
		return foreign
	}

	args := make([]Type, params.Len())
	goArgs := make([]gotypes.Type, params.Len())
	goTypeContext := newCheckerGoTypeContext()
	inferenceSpans := make([]SourceSpan, params.Len())
	if len(typeArgs) > 0 {
		if len(typeArgs) != params.Len() {
			legacy := fmt.Sprintf("Go type %s expects %d type argument(s), got %d", foreign, params.Len(), len(typeArgs))
			span := c.sourceSpan(loc)
			if len(typeArgs) > params.Len() {
				span = c.sourceSpan(declaredTypeLocation(typeArgs[params.Len()], loc))
			}
			c.addDiagnostic(invalidGoStructTypeArgumentsDiagnostic{
				Span: span, LegacyMessage: legacy, Primary: fmt.Sprintf("expected %d type argument(s), but found %d", params.Len(), len(typeArgs)),
			}.build())
			return nil
		}
		for i, typeArg := range typeArgs {
			arg := c.resolveType(typeArg)
			if arg == nil {
				return nil
			}
			if containsInvalidType(arg) {
				c.failSilently()
				return nil
			}
			goArg, ok := checkerTypeToGoTypeWithContext(arg, goTypeContext)
			if !ok {
				legacy := fmt.Sprintf("Type argument %s cannot be used as a Go type argument", arg)
				c.addDiagnostic(invalidGoStructTypeArgumentsDiagnostic{
					Span: c.sourceSpan(declaredTypeLocation(typeArg, loc)), LegacyMessage: legacy, Primary: fmt.Sprintf("`%s` cannot be represented as a Go type argument", arg),
				}.build())
				return nil
			}
			args[i] = arg
			goArgs[i] = goArg
		}
	} else {
		inferredTypes := make([]Type, params.Len())
		inferredGoTypes := make([]gotypes.Type, params.Len())
		structType, ok := named.Underlying().(*gotypes.Struct)
		if !ok {
			return foreign
		}
		for _, property := range properties {
			field := exportedGoStructField(structType, property.Name.Name)
			if field == nil || !goTypeMentionsTypeParam(field.Type(), params) {
				continue
			}
			value := c.checkExprForInference(property.Value)
			if value == nil {
				continue
			}
			goValue, ok := checkerTypeToGoTypeWithContext(value.Type(), goTypeContext)
			if !ok {
				continue
			}
			if !c.inferGoStructTypeArgs(field.Type(), value.Type(), goValue, params, inferredTypes, inferredGoTypes, inferenceSpans, property.GetLocation()) {
				return nil
			}
		}
		for i := 0; i < params.Len(); i++ {
			if inferredTypes[i] == nil || inferredGoTypes[i] == nil {
				legacy := fmt.Sprintf("Could not infer type argument %s for Go type %s", params.At(i).Obj().Name(), foreign)
				c.addDiagnostic(goTypeInferenceFailureDiagnostic{
					Parameter: params.At(i).Obj().Name(), EntityKind: "type", EntityName: foreign.String(), Span: c.sourceSpan(loc), LegacyMessage: legacy,
				}.build())
				return nil
			}
			args[i] = inferredTypes[i]
			goArgs[i] = inferredGoTypes[i]
		}
	}

	instantiated, err := gotypes.Instantiate(c.goTypesContext, named, goArgs, true)
	if err != nil {
		index := 0
		var argErr *gotypes.ArgumentError
		if errors.As(err, &argErr) {
			index = argErr.Index
		}
		if index >= 0 && index < len(args) {
			constraint := params.At(index).Constraint()
			legacy := fmt.Sprintf("Type argument %s does not satisfy Go constraint %s", args[index], constraint)
			span := c.sourceSpan(loc)
			if len(typeArgs) > index {
				span = c.sourceSpan(declaredTypeLocation(typeArgs[index], loc))
			} else if inferenceSpans[index].FilePath != "" {
				span = inferenceSpans[index]
			}
			c.addDiagnostic(goConstraintDiagnostic{Argument: args[index], Constraint: constraint.String(), Span: span, LegacyMessage: legacy}.build())
			return nil
		}
		legacy := fmt.Sprintf("Could not instantiate Go type %s: %s", foreign, err)
		c.addDiagnostic(goTypeInstantiationDiagnostic{Name: foreign.String(), Cause: err.Error(), Span: c.sourceSpan(loc), LegacyMessage: legacy}.build())
		return nil
	}
	instNamed, ok := instantiated.(*gotypes.Named)
	if !ok {
		legacy := fmt.Sprintf("Could not instantiate Go type %s", foreign)
		c.addDiagnostic(goTypeInstantiationDiagnostic{Name: foreign.String(), Span: c.sourceSpan(loc), LegacyMessage: legacy}.build())
		return nil
	}
	inst := foreignNamedTypeFromGo(instNamed, false, true).(*ForeignType)
	inst.TypeArgs = args
	inst.Fields, inst.UnsupportedFields = goFieldsForInstantiatedGenericNamedType(instNamed, named, args)
	inst.FieldsLoaded = true
	return inst
}

func (c *Checker) checkExprForInference(expr parse.Expression) Expression {
	diagnosticsLen := len(c.diagnostics)
	spansMark := c.spansMark()
	checked := c.checkExpr(expr)
	// A removed pointer spelling is wrong in every context, and an operand
	// that fails here may never be checked again, so its diagnostic is kept.
	kept := c.diagnostics[:diagnosticsLen]
	for _, diagnostic := range c.diagnostics[diagnosticsLen:] {
		if diagnostic.Code == DiagnosticCodeRemovedPointerSyntax {
			kept = append(kept, diagnostic)
		}
	}
	c.diagnostics = kept
	c.spansTruncate(spansMark)
	return checked
}

func goTypeMentionsTypeParam(t gotypes.Type, params *gotypes.TypeParamList) bool {
	switch typ := t.(type) {
	case *gotypes.TypeParam:
		for i := 0; i < params.Len(); i++ {
			if params.At(i) == typ {
				return true
			}
		}
	case *gotypes.Slice:
		return goTypeMentionsTypeParam(typ.Elem(), params)
	case *gotypes.Map:
		return goTypeMentionsTypeParam(typ.Key(), params) || goTypeMentionsTypeParam(typ.Elem(), params)
	case *gotypes.Pointer:
		return goTypeMentionsTypeParam(typ.Elem(), params)
	case *gotypes.Array:
		return goTypeMentionsTypeParam(typ.Elem(), params)
	case *gotypes.Signature:
		for i := 0; i < typ.Params().Len(); i++ {
			if goTypeMentionsTypeParam(typ.Params().At(i).Type(), params) {
				return true
			}
		}
		for i := 0; i < typ.Results().Len(); i++ {
			if goTypeMentionsTypeParam(typ.Results().At(i).Type(), params) {
				return true
			}
		}
	case *gotypes.Chan:
		return goTypeMentionsTypeParam(typ.Elem(), params)
	case *gotypes.Named:
		if args := typ.TypeArgs(); args != nil {
			for i := 0; i < args.Len(); i++ {
				if goTypeMentionsTypeParam(args.At(i), params) {
					return true
				}
			}
		}
	}
	return false
}

func exportedGoStructField(strct *gotypes.Struct, name string) *gotypes.Var {
	for i := 0; i < strct.NumFields(); i++ {
		field := strct.Field(i)
		if field.Name() == name && field.Exported() && !field.Embedded() {
			return field
		}
	}
	return nil
}

func (c *Checker) inferGoStructTypeArgs(pattern gotypes.Type, actual Type, goActual gotypes.Type, params *gotypes.TypeParamList, inferred []Type, inferredGo []gotypes.Type, inferredSpans []SourceSpan, loc parse.Location) bool {
	switch pattern := pattern.(type) {
	case *gotypes.TypeParam:
		for i := 0; i < params.Len(); i++ {
			if params.At(i) != pattern {
				continue
			}
			if inferred[i] != nil && !validationEqualTypes(inferred[i], actual) {
				c.addDiagnostic(conflictingGoTypeInferenceDiagnostic{
					Parameter: pattern.Obj().Name(), PreviousType: inferred[i], CurrentType: actual, CurrentSpan: c.sourceSpan(loc), PreviousSpan: sourceSpanIfPresent(inferredSpans[i]),
				}.build())
				return false
			}
			if inferred[i] == nil {
				inferredSpans[i] = c.sourceSpan(loc)
			}
			inferred[i] = actual
			inferredGo[i] = goActual
			return true
		}
	case *gotypes.Slice:
		if list, ok := actual.(*List); ok {
			if goSlice, ok := goActual.Underlying().(*gotypes.Slice); ok {
				return c.inferGoStructTypeArgs(pattern.Elem(), list.Of(), goSlice.Elem(), params, inferred, inferredGo, inferredSpans, loc)
			}
		}
	case *gotypes.Map:
		if m, ok := actual.(*Map); ok {
			goMap, ok := goActual.Underlying().(*gotypes.Map)
			if !ok {
				return true
			}
			if !c.inferGoStructTypeArgs(pattern.Key(), m.Key(), goMap.Key(), params, inferred, inferredGo, inferredSpans, loc) {
				return false
			}
			return c.inferGoStructTypeArgs(pattern.Elem(), m.Value(), goMap.Elem(), params, inferred, inferredGo, inferredSpans, loc)
		}
	}
	return true
}

type checkerGoTypeContext struct {
	traits             map[*Trait]gotypes.Type
	typeVars           map[string]gotypes.Type
	comparableTypeVars map[string]bool
}

func newCheckerGoTypeContext() *checkerGoTypeContext {
	return &checkerGoTypeContext{
		traits:             map[*Trait]gotypes.Type{},
		typeVars:           map[string]gotypes.Type{},
		comparableTypeVars: map[string]bool{},
	}
}

func checkerTypeVarKey(typeVar *TypeVar) string {
	name := typeVar.name
	if name == "" {
		name = "ArdType"
	}
	return fmt.Sprintf("%d:%s", typeVar.owner, name)
}

func checkerTypeToGoType(t Type) (gotypes.Type, bool) {
	return checkerTypeToGoTypeWithContext(t, newCheckerGoTypeContext())
}

func checkerTypeToGoTypeWithContext(t Type, context *checkerGoTypeContext) (gotypes.Type, bool) {
	switch t {
	case Bool:
		return gotypes.Typ[gotypes.Bool], true
	case Str:
		return gotypes.Typ[gotypes.String], true
	case Int:
		return gotypes.Typ[gotypes.Int], true
	case Int8:
		return gotypes.Typ[gotypes.Int8], true
	case Int16:
		return gotypes.Typ[gotypes.Int16], true
	case Int32:
		return gotypes.Typ[gotypes.Int32], true
	case Int64:
		return gotypes.Typ[gotypes.Int64], true
	case Uint:
		return gotypes.Typ[gotypes.Uint], true
	case Byte:
		return gotypes.Typ[gotypes.Uint8], true
	case Uint16:
		return gotypes.Typ[gotypes.Uint16], true
	case Uint32:
		return gotypes.Typ[gotypes.Uint32], true
	case Uint64:
		return gotypes.Typ[gotypes.Uint64], true
	case Uintptr:
		return gotypes.Typ[gotypes.Uintptr], true
	case Float32:
		return gotypes.Typ[gotypes.Float32], true
	case Float64:
		return gotypes.Typ[gotypes.Float64], true
	case Any:
		return gotypes.NewInterfaceType(nil, nil), true
	case Void:
		return gotypes.NewStruct(nil, nil), true
	}
	if IsBuiltinError(t) {
		return gotypes.Universe.Lookup("error").Type(), true
	}
	switch typ := t.(type) {
	case *TypeVar:
		if typ.actual != nil {
			return checkerTypeToGoTypeWithContext(typ.actual, context)
		}
		// Declaration generics remain abstract Go type parameters. Call-local
		// inference variables must be solved before crossing this boundary.
		if typ.owner != 0 || typ.provisional {
			return nil, false
		}
		name := typ.name
		if name == "" {
			name = "ArdType"
		}
		key := checkerTypeVarKey(typ)
		if cached := context.typeVars[key]; cached != nil {
			return cached, true
		}
		var constraint gotypes.Type
		if context.comparableTypeVars[key] {
			constraint = gotypes.Universe.Lookup("comparable").Type()
		} else {
			anyConstraint := gotypes.NewInterfaceType(nil, nil)
			anyConstraint.Complete()
			constraint = anyConstraint
		}
		parameter := gotypes.NewTypeParam(gotypes.NewTypeName(0, nil, name, nil), constraint)
		context.typeVars[key] = parameter
		return parameter, true
	case *MutableRef:
		// Trait and mut Trait lower to the same native Go interface, whose natural
		// methods can satisfy compatible Go generic constraints (ADR 0061).
		if trait, ok := typ.Of().(*Trait); ok {
			if IsBuiltinError(trait) {
				return gotypes.Universe.Lookup("error").Type(), true
			}
			if wrapper, ok := checkerTraitInterfaceGoType(trait, context); ok {
				return wrapper, true
			}
		}
		// Other references validate their pointer-shaped boundary
		// representation against Go constraints (ADR 0057). When the referent
		// itself has no Go representation (an Ard-owned struct), an opaque named
		// referent stands in.
		if referent, ok := checkerTypeToGoTypeWithContext(typ.Of(), context); ok {
			return gotypes.NewPointer(referent), true
		}
		opaque := gotypes.NewNamed(gotypes.NewTypeName(0, nil, "ArdReferent", nil), gotypes.NewStruct(nil, nil), nil)
		return gotypes.NewPointer(opaque), true
	case *Trait:
		return checkerTraitInterfaceGoType(typ, context)
	case *FunctionDef:
		// A function type argument, as in c::Handle<fn(Int32)>. Parts with no
		// Go representation of their own stand in as an opaque named type,
		// enough for Go to check constraints; Ard maps the bound parameter
		// back to the function type itself.
		goPart := func(t Type) gotypes.Type {
			if converted, ok := checkerTypeToGoTypeWithContext(t, context); ok {
				return converted
			}
			return gotypes.NewNamed(gotypes.NewTypeName(0, nil, "ArdValue", nil), gotypes.NewStruct(nil, nil), nil)
		}
		params := make([]*gotypes.Var, 0, len(typ.Parameters))
		for _, param := range typ.Parameters {
			params = append(params, gotypes.NewVar(0, nil, "", goPart(param.Type)))
		}
		var results []*gotypes.Var
		if typ.ReturnType != nil && typ.ReturnType != Void {
			results = append(results, gotypes.NewVar(0, nil, "", goPart(typ.ReturnType)))
		}
		return gotypes.NewSignatureType(nil, nil, nil, gotypes.NewTuple(params...), gotypes.NewTuple(results...), false), true
	case *ForeignType:
		if typ.GoType != nil {
			if len(typ.TypeArgs) > 0 {
				converted, err := foreignGoTypeWithContext(typ, context)
				return converted, err == nil
			}
			return typ.GoType, true
		}
	case *List:
		elem, ok := checkerTypeToGoTypeWithContext(typ.Of(), context)
		if ok {
			return gotypes.NewSlice(elem), true
		}
	case *Slice:
		elem, ok := checkerTypeToGoTypeWithContext(typ.Of(), context)
		if ok {
			return gotypes.NewSlice(elem), true
		}
	case *Map:
		key, ok := checkerTypeToGoTypeWithContext(typ.Key(), context)
		if !ok {
			return nil, false
		}
		value, ok := checkerTypeToGoTypeWithContext(typ.Value(), context)
		if !ok {
			return nil, false
		}
		return gotypes.NewMap(key, value), true
	}
	return nil, false
}

func checkerTraitInterfaceGoResults(result Type, context *checkerGoTypeContext) ([]*gotypes.Var, bool) {
	if result == Void {
		return nil, true
	}
	if maybe, ok := result.(*Maybe); ok {
		if maybe.Of() == Void {
			return []*gotypes.Var{gotypes.NewVar(0, nil, "", gotypes.Typ[gotypes.Bool])}, true
		}
		value, ok := checkerTypeToGoTypeWithContext(maybe.Of(), context)
		if !ok {
			return nil, false
		}
		return []*gotypes.Var{
			gotypes.NewVar(0, nil, "", value),
			gotypes.NewVar(0, nil, "", gotypes.Typ[gotypes.Bool]),
		}, true
	}
	// A tuple return spreads into one Go result per element, and a fallible
	// tuple return adds the trailing error (ADR 0077).
	tupleResults := func(tuple *Tuple) ([]*gotypes.Var, bool) {
		results := make([]*gotypes.Var, 0, len(tuple.elements)+1)
		for _, element := range tuple.elements {
			elementType, ok := checkerTypeToGoTypeWithContext(element, context)
			if !ok {
				return nil, false
			}
			results = append(results, gotypes.NewVar(0, nil, "", elementType))
		}
		return results, true
	}
	if tuple, ok := result.(*Tuple); ok {
		return tupleResults(tuple)
	}
	if resultValue, ok := result.(*Result); ok && (resultValue.Err() == Str || IsBuiltinError(resultValue.Err())) {
		errorType := gotypes.Universe.Lookup("error").Type()
		if resultValue.Val() == Void {
			return []*gotypes.Var{gotypes.NewVar(0, nil, "", errorType)}, true
		}
		if tuple, ok := resultValue.Val().(*Tuple); ok {
			results, ok := tupleResults(tuple)
			if !ok {
				return nil, false
			}
			return append(results, gotypes.NewVar(0, nil, "", errorType)), true
		}
		value, ok := checkerTypeToGoTypeWithContext(resultValue.Val(), context)
		if !ok {
			return nil, false
		}
		return []*gotypes.Var{
			gotypes.NewVar(0, nil, "", value),
			gotypes.NewVar(0, nil, "", errorType),
		}, true
	}
	resultType, ok := checkerTypeToGoTypeWithContext(result, context)
	if !ok {
		return nil, false
	}
	return []*gotypes.Var{gotypes.NewVar(0, nil, "", resultType)}, true
}

func checkerTraitInterfaceGoType(trait *Trait, context *checkerGoTypeContext) (gotypes.Type, bool) {
	if trait == nil {
		return nil, false
	}
	if cached := context.traits[trait]; cached != nil {
		return cached, true
	}
	name := "ArdTrait" + goname.NaturalIdentifier(trait.Name, true)
	placeholder := gotypes.NewNamed(gotypes.NewTypeName(0, nil, name, nil), nil, nil)
	context.traits[trait] = placeholder
	fail := func() (gotypes.Type, bool) {
		delete(context.traits, trait)
		return nil, false
	}
	methods := make([]*gotypes.Func, 0, len(trait.GetMethods()))
	seen := map[string]bool{}
methodsLoop:
	for _, method := range trait.GetMethods() {
		if trait.goInterfaceFallback {
			continue
		}
		name := goname.NaturalIdentifier(method.Name, true)
		if name == "" || seen[name] {
			return fail()
		}
		seen[name] = true
		params := make([]*gotypes.Var, 0, len(method.Parameters))
		variadic := false
		for index, param := range method.Parameters {
			paramType, ok := checkerTypeToGoTypeWithContext(param.Type, context)
			if !ok {
				continue methodsLoop
			}
			if param.Variadic {
				paramType = gotypes.NewSlice(paramType)
				variadic = index == len(method.Parameters)-1
			}
			params = append(params, gotypes.NewVar(0, nil, param.Name, paramType))
		}
		results, ok := checkerTraitInterfaceGoResults(method.ReturnType, context)
		if !ok {
			continue methodsLoop
		}
		signature := gotypes.NewSignatureType(nil, nil, nil, gotypes.NewTuple(params...), gotypes.NewTuple(results...), variadic)
		methods = append(methods, gotypes.NewFunc(0, nil, name, signature))
	}
	iface := gotypes.NewInterfaceType(methods, nil)
	iface.Complete()
	placeholder.SetUnderlying(iface)
	return placeholder, true
}

// resolveStructTypeArgs resolves explicit struct literal type arguments
// (`Box<Str>{...}`). Returns ok=false when any argument fails to resolve;
// a diagnostic has been reported in that case.
func (c *Checker) resolveStructTypeArgs(instance *parse.StructInstance) ([]Type, bool) {
	if len(instance.TypeArgs) == 0 {
		return nil, true
	}
	typeArgs := make([]Type, len(instance.TypeArgs))
	for i, arg := range instance.TypeArgs {
		diagnosticCount := len(c.diagnostics)
		resolved := c.resolveType(arg)
		if resolved == nil {
			c.addUnresolvedReference(unrecognizedType, arg.GetName(), arg.GetLocation())
			return nil, false
		}
		if len(c.diagnostics) > diagnosticCount {
			return nil, false
		}
		typeArgs[i] = resolved
	}
	return typeArgs, true
}

func (c *Checker) markStructFieldShorthands(properties []parse.StructValue, spansMark int) {
	if c.spans == nil {
		return
	}
	for _, property := range properties {
		if property.Shorthand {
			c.spans.markStructFieldShorthand(property.Name.GetLocation(), spansMark)
		}
	}
}

// validateStructInstance validates struct instantiation and returns the instance or nil if errors
func (c *Checker) validateStructInstance(structType *StructDef, properties []parse.StructValue, structName string, loc parse.Location, typeArgs []Type, contextualTypeArgs bool) *StructInstance {
	spansMark := c.spansMark()
	defer c.markStructFieldShorthands(properties, spansMark)
	instance := &StructInstance{Name: structName, _type: structType}
	if c.spans != nil {
		for _, prop := range properties {
			if _, exists := structType.Fields[prop.Name.Name]; exists {
				c.recordMember(prop.Name.GetLocation(), TargetField, structType, prop.Name.Name, nil)
			}
		}
	}
	fields := make(map[string]Expression)
	fieldTypes := make(map[string]Type)
	providedFields := make(map[string]bool)
	// fieldOrder lists the checked fields in the order they are written, which
	// is the order their values are evaluated in (ADR 0078).
	fieldOrder := make([]string, 0, len(properties))
	setField := func(name string, value Expression, fieldType Type) {
		fields[name] = value
		fieldTypes[name] = fieldType
		fieldOrder = append(fieldOrder, name)
	}
	seen := make(map[string]SourceSpan, len(properties))

	// For generic structs, infer generics from provided field values
	var structDefCopy *StructDef
	var genericScope *SymbolTable
	if structType.hasGenerics() {
		genericParams := append([]string(nil), structType.GenericParams...)
		if len(genericParams) == 0 {
			genericNames := make(map[string]bool)
			for _, fieldType := range structType.Fields {
				extractGenericNames(fieldType, genericNames)
			}
			for name := range genericNames {
				genericParams = append(genericParams, name)
			}
		}

		// Struct literal type arguments are inferred at this expression, like
		// call-local generics, rather than declaration generics that may flow
		// unresolved through a generic body.
		genericScope = c.createCallGenericScope(genericParams)
		structDefCopy = copyStructWithTypeVarMap(structType, *genericScope.genericContext)

		// Bind explicit type arguments (`Box<Str>{...}`) before checking
		// fields, so unused-in-fields generics resolve and field values are
		// checked against the instantiated types. On any type-argument error,
		// report and fall back to inference so checking can continue.
		if len(typeArgs) > 0 {
			switch {
			case !contextualTypeArgs && !structType.DeclaredGenerics && len(genericParams) > 1:
				legacy := fmt.Sprintf("Struct %s must declare its generic parameters to take explicit type arguments", structName)
				c.addDiagnostic(invalidStructTypeArgumentsDiagnostic{
					Struct: structName, Actual: len(typeArgs), Reason: "undeclared_order", Span: c.sourceSpan(loc), LegacyMessage: legacy,
				}.build())
			case len(typeArgs) != len(genericParams):
				legacy := fmt.Sprintf("Expected %d type argument(s), got %d", len(genericParams), len(typeArgs))
				c.addDiagnostic(invalidStructTypeArgumentsDiagnostic{
					Struct: structName, Expected: len(genericParams), Actual: len(typeArgs), Reason: "count", Span: c.sourceSpan(loc), LegacyMessage: legacy,
				}.build())
			default:
				fieldPatterns := make([]Type, 0, len(structFields(structType)))
				for _, fieldType := range structFields(structType) {
					fieldPatterns = append(fieldPatterns, fieldType)
				}
				if param, actual, invalid := mutableGenericTraitArgument(fieldPatterns, genericParams, typeArgs); invalid {
					legacy := fmt.Sprintf("Type argument %s cannot be used for $%s in %s: direct mutable generic fields cannot specialize to an Ard trait", actual, param, structName)
					c.addDiagnostic(invalidStructTypeArgumentsDiagnostic{
						Struct: structName, Reason: "reference_representation", Span: c.sourceSpan(loc), LegacyMessage: legacy,
					}.build())
					return nil
				}
				for i, actual := range typeArgs {
					if err := genericScope.bindGeneric(genericParams[i], actual); err != nil {
						c.addUnificationTypeMismatch(err, actual, actual, loc)
						break
					}
				}
			}
		}
	} else {
		if len(typeArgs) > 0 {
			legacy := fmt.Sprintf("Struct %s does not take type arguments", structName)
			c.addDiagnostic(invalidStructTypeArgumentsDiagnostic{
				Struct: structName, Actual: len(typeArgs), Reason: "non_generic", Span: c.sourceSpan(loc), LegacyMessage: legacy,
			}.build())
		}
		structDefCopy = structType
	}

	// Check all provided properties
	for _, property := range properties {
		fieldName := property.Name.Name
		var field Type
		var ok bool

		// Get field from the copy (which has fresh TypeVar instances for generics)
		if genericScope != nil {
			field, ok = structDefCopy.Fields[fieldName]
		} else {
			field, ok = structType.Fields[fieldName]
		}

		if !ok {
			c.addUnresolvedReference(unknownStructField, fieldName, property.GetLocation())
		} else if original, duplicate := seen[fieldName]; duplicate {
			c.addDiagnostic(duplicateStructLiteralFieldDiagnostic{
				Name: fieldName, Span: c.sourceSpan(property.Name.GetLocation()), PreviousSpan: original,
			}.build())
		} else {
			seen[fieldName] = c.sourceSpan(property.Name.GetLocation())
			providedFields[fieldName] = true

			fieldHasUnresolvedGeneric := genericScope != nil && hasUnresolvedGenericsFrom(field, genericScope.genericContext)
			if _, isReference := deref(field).(*MutableRef); isReference {
				// A pointer field stores a handle, not a pointee value. Keep the
				// full destination type for contextual checking and diagnostics.
				var value Expression
				if fieldHasUnresolvedGeneric {
					value = c.checkExpr(property.Value)
					if value == nil {
						continue
					}
					if err := c.unifyTypes(field, value.Type(), genericScope); err != nil {
						c.addUnificationTypeMismatch(err, field, value.Type(), property.Value.GetLocation())
						continue
					}
					field = derefType(field)
				} else {
					field = derefType(field)
					value = c.checkExprAs(property.Value, field)
					if value == nil {
						continue
					}
				}
				// Permit only the top-level permission drop. The stored pointer
				// needs the same referent type; Go descriptor value compatibility
				// does not make pointers to distinct descriptors assignable.
				expected := field.(*MutableRef)
				actual, isPointer := deref(value.Type()).(*MutableRef)
				if !IsInvalid(value.Type()) && (!isPointer || (actual.ReadOnly() && !expected.ReadOnly()) || !validationEqualTypes(expected.Of(), actual.Of())) {
					c.addTypeMismatch(field, value.Type(), property.Value.GetLocation())
					continue
				}
				setField(fieldName, value, field)
				continue
			}

			// Once a generic field is fully resolved, validate it as an ordinary
			// destination so trait and Go-interface conversions are materialized.
			// Maybe fields retain their specialized wrapping path.
			if genericScope != nil && !fieldHasUnresolvedGeneric {
				field = derefType(field)
				if _, isMaybe := field.(*Maybe); !isMaybe {
					diagCount := len(c.diagnostics)
					spansMark := c.spansMark()
					if checked := c.checkExprAs(property.Value, field); checked != nil {
						setField(fieldName, checked, field)
						continue
					}
					c.diagnostics = c.diagnostics[:diagCount]
					c.spansTruncate(spansMark)
				}
			}

			fieldExpected := field

			// For generic structs, unify types to resolve generics
			if genericScope != nil {
				// Check expression without type context first (let it infer if possible)
				checkVal := c.checkExpr(property.Value)
				if checkVal == nil {
					continue
				}

				// Implicit Maybe wrapping: if field is Maybe<T> and value is T, wrap in Maybe::new()
				if maybeField, isMaybe := fieldExpected.(*Maybe); isMaybe {
					if valType := checkVal.Type(); !validationEqualTypes(valType, fieldExpected) {
						if typeErasesInference(maybeField.Of()) && c.rejectUnresolvedCallType(checkVal.Type(), property.Value.GetLocation()) {
							continue
						}
						if converted, ok := c.destinationConversion(maybeField.Of(), checkVal); ok {
							checkVal = converted
							valType = checkVal.Type()
						}
						if c.areCompatible(maybeField.Of(), valType) {
							checkVal = c.synthesizeMaybeSome(checkVal, fieldExpected)
						}
					}
				}

				if err := c.unifyTypes(fieldExpected, checkVal.Type(), genericScope); err != nil {
					c.addUnificationTypeMismatch(err, fieldExpected, checkVal.Type(), property.Value.GetLocation())
					continue
				}
				// After unification, dereference to get the actual type
				fieldExpected = derefType(fieldExpected)
				field = fieldExpected

				setField(fieldName, checkVal, field)
			} else {
				// For non-generic structs, handle nullable fields with implicit wrapping
				var val Expression
				if maybeField, isMaybe := fieldExpected.(*Maybe); isMaybe {
					// Preserve full Maybe<T> type context for expressions like Maybe::new(...)
					// and Maybe::new(), but use the inner type for literals, anonymous
					// functions, and generic function references so they can still
					// infer their element/parameter types.
					innerContext := c.isGenericFunctionReference(property.Value)
					switch property.Value.(type) {
					case *parse.ListLiteral, *parse.MapLiteral, *parse.AnonymousFunction:
						innerContext = true
					}
					switch {
					case innerContext:
						val = c.checkExprAs(property.Value, maybeField.Of())
						if val != nil {
							val = c.synthesizeMaybeSome(val, field)
						}
					default:
						diagnosticCount := len(c.diagnostics)
						spansMark := c.spansMark()
						val = c.checkExprAs(property.Value, fieldExpected)
						if val == nil {
							c.diagnostics = c.diagnostics[:diagnosticCount]
							c.spansTruncate(spansMark)
							val = c.checkExpr(property.Value)
							if val != nil && !validationEqualTypes(val.Type(), fieldExpected) {
								if typeErasesInference(maybeField.Of()) && c.rejectUnresolvedCallType(val.Type(), property.Value.GetLocation()) {
									val = nil
									continue
								}
								if converted, ok := c.destinationConversion(maybeField.Of(), val); ok {
									val = converted
								}
								if c.areCompatible(maybeField.Of(), val.Type()) {
									val = c.synthesizeMaybeSome(val, fieldExpected)
								} else {
									c.addTypeMismatch(fieldExpected, val.Type(), property.GetLocation())
									val = nil
								}
							}
						}
					}
				} else {
					// Non-nullable fields use checkExprAs which provides type context
					diagCount := len(c.diagnostics)
					spansMark := c.spansMark()
					val = c.checkExprAs(property.Value, fieldExpected)
					if val == nil {
						// A mutable-reference lvalue (e.g. a `mut T` field read that
						// deref's to its value type) auto-borrows back into `mut T` so a
						// stored Go pointer handle can satisfy an interface/pointer field
						// (ADR 0031). The retry is speculative: if it does not produce an
						// accepted borrow, discard its diagnostics so failures already
						// reported by the first attempt are not duplicated.
						retryDiagCount := len(c.diagnostics)
						retrySpansMark := c.spansMark()
						borrowed := c.checkExpr(property.Value)
						if borrowed != nil {
							if refType := referenceArgType(borrowed); !validationEqualTypes(refType, borrowed.Type()) && c.areCompatible(fieldExpected, refType) {
								c.diagnostics = c.diagnostics[:diagCount]
								c.spansTruncate(spansMark)
								val = borrowed
							}
						}
						if val == nil {
							c.diagnostics = c.diagnostics[:retryDiagCount]
							c.spansTruncate(retrySpansMark)
						}
					}
				}
				if val != nil {
					setField(fieldName, val, field)
				}
			}
		}
	}

	// Check for missing required fields
	missing := []string{}
	checkFieldsMap := structDefCopy.Fields
	if structDefCopy == structType {
		checkFieldsMap = structType.Fields
	}

	for name, t := range checkFieldsMap {
		if _, exists := fields[name]; !exists {
			if _, isMaybe := t.(*Maybe); !isMaybe {
				if !providedFields[name] {
					missing = append(missing, name)
				}
			} else {
				// For optional fields, include their type
				fieldTypes[name] = t
			}
		} else if _, exists := fieldTypes[name]; !exists {
			// Pre-compute all field types, not just provided ones
			fieldTypes[name] = t
		}
	}
	if len(missing) > 0 {
		c.addDiagnostic(missingStructFieldsDiagnostic{Fields: missing, Span: c.sourceSpan(loc)}.build())
	}

	instance.Fields = make([]StructFieldValue, len(fieldOrder))
	for i, name := range fieldOrder {
		instance.Fields[i] = StructFieldValue{Name: name, Value: fields[name]}
	}
	instance.FieldTypes = fieldTypes
	// Store the refined struct definition (with resolved generics) as the instance's type
	resolvedTypeArgs := make([]Type, len(structDefCopy.TypeArgs))
	for i, typeArg := range structDefCopy.TypeArgs {
		resolvedTypeArgs[i] = derefType(typeArg)
	}
	genericParams := append([]string(nil), structDefCopy.GenericParams...)
	fieldPatterns := make([]Type, 0, len(structFields(structType)))
	for _, fieldType := range structFields(structType) {
		fieldPatterns = append(fieldPatterns, fieldType)
	}
	if param, actual, invalid := mutableGenericTraitArgument(fieldPatterns, genericParams, resolvedTypeArgs); invalid {
		legacy := fmt.Sprintf("Type argument %s cannot be used for $%s in %s: direct mutable generic fields cannot specialize to an Ard trait", actual, param, structName)
		c.addDiagnostic(invalidStructTypeArgumentsDiagnostic{
			Struct: structName, Reason: "reference_representation", Span: c.sourceSpan(loc), LegacyMessage: legacy,
		}.build())
		return nil
	}
	if len(genericParams) == 0 {
		genericParams = nil
	}
	definition := canonicalStructDefinition(structType)
	if len(genericParams) > 0 {
		instance._type = newStructApplication(definition, resolvedTypeArgs)
	} else {
		instance._type = definition
	}
	instance.StructType = instance._type
	if firstUnresolvedCallTypeVar(instance._type) != nil {
		// A provided field whose value failed to check gave no evidence for
		// its generics. The literal's type is then unknowable, which is a
		// consequence of the reported failure rather than a new error
		// (ADR 0074).
		for name := range providedFields {
			if _, checked := fields[name]; !checked {
				return nil
			}
		}
	}
	return instance
}

// withArgumentOrder records on a method call node the order its arguments
// are written in (see argumentOrder), nil when that is parameter order.
func withArgumentOrder(node Expression, order []int) Expression {
	if order == nil {
		return node
	}
	switch method := node.(type) {
	case *InstanceMethod:
		if method.Method != nil {
			method.Method.ArgOrder = order
		}
	case *StrMethod:
		method.ArgOrder = order
	case *ListMethod:
		method.ArgOrder = order
	case *MapMethod:
		method.ArgOrder = order
	}
	return node
}

func (c *Checker) specializeZeroArgumentMethod(subject Expression, declaration *FunctionDef, loc parse.Location) *FunctionDef {
	genericParams := append([]string(nil), callGenericParamsForFunction(declaration)...)
	var receiverBindings map[string]Type
	if structType, ok := derefMutableRef(subject.Type()).(*StructDef); ok {
		if originalDef := c.structDefinition(structType); originalDef != nil && originalDef.hasGenerics() {
			genericParams = appendUniqueStrings(genericParams, originalDef.GenericParams...)
			receiverBindings = c.extractGenericBindingsFromSpecializedStruct(originalDef, structType)
		}
	}
	signature, genericScope, err := c.setupFunctionCallWithBindings(
		declaration,
		genericParams,
		receiverBindings,
		nil,
		nil,
		nil,
	)
	if err != nil {
		c.addGenericFunctionResolutionError(err, loc)
		return nil
	}
	args, specialized := c.checkAndProcessArguments(declaration, nil, signature, genericScope, 0, nil, loc, false)
	if args == nil {
		return nil
	}
	return specialized
}

func (c *Checker) createInterpolationMethodNode(original, observed Expression, declaration *FunctionDef, loc parse.Location) Expression {
	subject := observed
	if declaration.Mutates {
		if !c.permitsInteriorMutation(original) {
			c.addInteriorMutationDiagnostic(original, referenceReceiverDiagnostic{
				Kind:            referenceArdReceiver,
				SingleOwner:     c.singleOwnerValues(),
				Receiver:        original.Type(),
				Method:          declaration.Name,
				Span:            c.sourceSpan(loc),
				DeclarationSpan: expressionBindingSpan(original),
			}.build())
			return nil
		}
		subject = original
	}
	signature := c.specializeZeroArgumentMethod(subject, declaration, loc)
	if signature == nil {
		return nil
	}
	node := c.createPrimitiveMethodNode(subject, declaration.Name, []Expression{}, signature, nil, parse.Location{})
	if instance, ok := node.(*InstanceMethod); ok {
		instance.Method.declaration = declaration
		trait := c.traitForMethod(derefMutableRef(subject.Type()), declaration)
		if trait != nil {
			instance.DispatchTrait = trait
		} else {
			trait = instance.TraitType
		}
		if slot, ok := traitMethodSlot(trait, declaration.Name); ok {
			instance.TraitMethodSlot = slot
			instance.HasTraitMethodSlot = true
		}
	}
	return node
}

func (c *Checker) createPrimitiveMethodNode(subject Expression, methodName string, args []Expression, fnDef *FunctionDef, typeArgs []Type, loc parse.Location) Expression {
	// Determine subject type - emit specialized nodes for all built-in types.
	// A reference-valued subject dispatches through its referent: method
	// calls are observational reads of the receiver expression (ADR 0057).
	subjectType := derefMutableRef(subject.Type())
	switch subjectType {
	case Str:
		return c.createStrMethod(subject, methodName, args)
	case Int:
		return c.createIntMethod(subject, methodName)
	case Byte:
		return c.createByteMethod(subject, methodName)
	case Rune:
		return c.createRuneMethod(subject, methodName)
	case Float64:
		return c.createFloatMethod(subject, methodName)
	case Bool:
		return c.createBoolMethod(subject, methodName)
	}
	if _, ok := subjectType.(*scalarType); ok {
		return c.createScalarMethod(subject, methodName)
	}

	// Check for collection types
	if _, isList := subjectType.(*List); isList {
		return c.createListMethod(subject, methodName, args, fnDef, loc)
	}
	if _, isSlice := subjectType.(*Slice); isSlice {
		return c.createListMethod(subject, methodName, args, fnDef, loc)
	}
	if _, isFixedArray := subjectType.(*FixedArray); isFixedArray {
		return c.createListMethod(subject, methodName, args, fnDef, loc)
	}
	if _, isMap := subjectType.(*Map); isMap {
		return c.createMapMethod(subject, methodName, args, fnDef)
	}
	if foreign, isForeign := subjectType.(*ForeignType); isForeign && foreign.MapKey != nil && foreign.MapValue != nil {
		return c.createMapMethod(subject, methodName, args, fnDef)
	}
	if foreign, isForeign := subjectType.(*ForeignType); isForeign && foreign.Elem != nil {
		return c.createListMethod(subject, methodName, args, fnDef, loc)
	}
	if foreign, isForeign := subjectType.(*ForeignType); isForeign {
		if _, ok := foreign.Underlying.(*FixedArray); ok {
			return c.createListMethod(subject, methodName, args, fnDef, loc)
		}
	}
	if _, isMaybe := subjectType.(*Maybe); isMaybe {
		return c.createMaybeMethod(subject, methodName, args, fnDef, loc)
	}
	if _, isResult := subjectType.(*Result); isResult {
		return c.createResultMethod(subject, methodName, args, fnDef)
	}
	if _, isEmbeddedFS := subjectType.(*embeddedFSType); isEmbeddedFS {
		return c.createEmbeddedFSMethod(subject, methodName, args, fnDef)
	}

	// For user-defined types (structs, enums), use generic InstanceMethod
	receiverKind := ReceiverUnknown
	var structType *StructDef
	var enumType *Enum
	var traitType *Trait
	switch receiver := subjectType.(type) {
	case *StructDef:
		receiverKind = ReceiverStruct
		structType = receiver
	case *Enum:
		receiverKind = ReceiverEnum
		enumType = receiver
	case *Trait:
		receiverKind = ReceiverTrait
		traitType = receiver
	}
	var receiverMode *ReferenceMode
	var receiverType Type
	if fnDef != nil && fnDef.Mutates && !isReferenceValued(subject) {
		// The checker already proved this interior receiver is reachable
		// through reference-capable storage. Preserve that addressability as
		// dedicated call metadata while leaving Subject unchanged for tooling.
		mode := AddressablePlace
		receiverMode = &mode
		receiverType = referenceTypeForOperand(subject.Type())
	}
	return &InstanceMethod{
		Subject:      subject,
		ReceiverMode: receiverMode,
		ReceiverType: receiverType,
		Method: &FunctionCall{
			Name:        methodName,
			Args:        args,
			TypeArgs:    typeArgs,
			declaration: fnDef,
			signature:   fnDef,
			ReturnType:  fnDef.ReturnType,
		},
		ReceiverKind: receiverKind,
		StructType:   structType,
		EnumType:     enumType,
		TraitType:    traitType,
	}
}

// checkStrStatic resolves built-in static functions on the Str type, such as
// Str::from (build a Str from a [Byte] or [Rune] view). It returns
// handled=false when the name is not a known Str static so the caller can
// continue normal resolution. (#283)
func (c *Checker) checkStrStatic(s *parse.StaticFunction) (Expression, bool) {
	switch s.Function.Name {
	case "split":
		if len(s.Function.TypeArgs) > 0 {
			c.addInvalidFunctionTypeArguments("Str::split", 0, len(s.Function.TypeArgs), false, s.GetLocation(), "Str::split does not take type arguments")
			return nil, true
		}
		if len(s.Function.Args) != 2 {
			c.addArgumentCount("2", len(s.Function.Args), s.GetLocation(), "")
			return nil, true
		}
		checked := make([]Expression, 2)
		for i, arg := range s.Function.Args {
			if arg.Name != "" {
				c.addUnknownNamedArgument(arg.Name, arg.GetLocation(), "Str::split takes the string and then what to split it at")
				return nil, true
			}
			checked[i] = c.checkExprAs(arg.Value, Str)
			if checked[i] == nil {
				return nil, true
			}
			if !c.areCompatible(Str, checked[i].Type()) {
				c.addTypeMismatch(Str, checked[i].Type(), arg.Value.GetLocation())
				return nil, true
			}
		}
		return &StrSplit{Input: checked[0], Separator: checked[1]}, true
	case "join":
		if len(s.Function.TypeArgs) > 0 {
			c.addInvalidFunctionTypeArguments("Str::join", 0, len(s.Function.TypeArgs), false, s.GetLocation(), "Str::join does not take type arguments")
			return nil, true
		}
		if len(s.Function.Args) != 2 {
			c.addArgumentCount("2", len(s.Function.Args), s.GetLocation(), "")
			return nil, true
		}
		wanted := []Type{MakeList(Str), Str}
		checked := make([]Expression, 2)
		for i, arg := range s.Function.Args {
			if arg.Name != "" {
				c.addUnknownNamedArgument(arg.Name, arg.GetLocation(), "Str::join takes the strings and then what goes between them")
				return nil, true
			}
			checked[i] = c.checkExprAs(arg.Value, wanted[i])
			if checked[i] == nil {
				return nil, true
			}
			if !c.areCompatible(wanted[i], checked[i].Type()) {
				c.addTypeMismatch(wanted[i], checked[i].Type(), arg.Value.GetLocation())
				return nil, true
			}
		}
		return &StrJoin{Parts: checked[0], Separator: checked[1]}, true
	case "from":
		if len(s.Function.TypeArgs) > 0 {
			c.addInvalidFunctionTypeArguments("Str::from", 0, len(s.Function.TypeArgs), false, s.GetLocation(), "Str::from does not take type arguments")
			return nil, true
		}
		if len(s.Function.Args) != 1 {
			c.addArgumentCount("1", len(s.Function.Args), s.GetLocation(), "")
			return nil, true
		}
		// Str::from(bytes) and Str::from(runes) both build a Str, mirroring Go's
		// string([]byte) / string([]rune). The byte form is unchecked (invalid
		// UTF-8 is carried through, like Go); validate with unicode/utf8 in
		// userland when the boundary can produce invalid bytes.
		argNode := s.Function.Args[0].Value
		var arg Expression
		if lit, ok := argNode.(*parse.ListLiteral); ok && len(lit.Items) == 0 {
			// An empty list literal has no element type to infer; default to bytes.
			arg = c.checkExprAs(argNode, MakeList(Byte))
		} else {
			arg = c.checkExpr(argNode)
		}
		if arg == nil {
			return nil, true
		}
		if list, ok := arg.Type().(*List); ok && (list.Of().equal(Byte) || list.Of().equal(Rune)) {
			return &ScalarFrom{Value: arg, Target: Str}, true
		}
		// A slice is a view of part of a list, so text is made from that
		// part alone: one copy, with no list made in between.
		if slice, ok := arg.Type().(*Slice); ok && (slice.Of().equal(Byte) || slice.Of().equal(Rune)) {
			return &ScalarFrom{Value: arg, Target: Str}, true
		}
		legacy := fmt.Sprintf("Str::from expects [Byte] or [Rune], or a slice of either, got %s", arg.Type().String())
		c.addDiagnostic(invalidConversionDiagnostic{LegacyMessage: legacy, Span: c.sourceSpan(s.Function.Args[0].Value.GetLocation()), Label: fmt.Sprintf("expected `[Byte]`, `[Rune]` or a slice of either, but found `%s`", arg.Type())}.build())
		return nil, true
	}
	return nil, false
}

// checkScalarConversion checks `T::from`, `T::try`, or `T::fit` according to
// the lossiness rules in ADR 0072.
func (c *Checker) checkScalarConversion(s *parse.StaticFunction, target Type, tier ConversionTier) Expression {
	name := target.String() + "::" + tier.String()
	if len(s.Function.TypeArgs) > 0 {
		c.addInvalidFunctionTypeArguments(name, 0, len(s.Function.TypeArgs), false, s.GetLocation(), name+" does not take type arguments")
		return nil
	}
	if len(s.Function.Args) != 1 {
		c.addArgumentCount("1", len(s.Function.Args), s.GetLocation(), "")
		return nil
	}
	// The value type is the target itself for a bare scalar, or the foreign
	// type's underlying sized primitive. Typing a literal against it makes the
	// literal adopt and range-check against the target.
	valueType := target
	if prim := foreignScalarPrimitive(target); prim != nil {
		valueType = prim
	}
	// Defensive: only numeric targets convert. Foreign named types over Str or
	// Bool underlyings are not numeric and must not reach here.
	if !isNumericScalar(valueType) {
		legacy := fmt.Sprintf("%s requires a numeric type", name)
		c.addDiagnostic(invalidConversionDiagnostic{LegacyMessage: legacy, Span: c.sourceSpan(s.GetLocation()), Label: fmt.Sprintf("`%s` is not a numeric conversion target", target)}.build())
		return nil
	}

	argNode := s.Function.Args[0].Value
	if isNumericLiteralNode(argNode) {
		// A literal adopts the target and is range-checked at compile time, so
		// it is lossless by construction and `from` is the only spelling.
		// `isNumericLiteralNode` matches a literal or a negated literal; a
		// constant expression like `1 + 2` is an ordinary value for tier
		// checking, and `fit` wraps it below (ADR 0081).
		if tier != ConversionFrom {
			legacy := fmt.Sprintf("%s does not take a literal", name)
			c.addDiagnostic(invalidConversionDiagnostic{
				LegacyMessage: legacy,
				Span:          c.sourceSpan(s.GetLocation()),
				Label:         fmt.Sprintf("a literal is range-checked at compile time; use `%s::from`", target),
			}.build())
			return nil
		}
		arg := c.checkExprAs(argNode, valueType)
		if arg == nil {
			return nil
		}
		return &ScalarFrom{Value: arg, Target: target, Tier: ConversionFrom}
	}

	arg := c.checkExpr(argNode)
	if arg == nil {
		return nil
	}
	argType := arg.Type()
	if !isRelationalIntegerLike(argType) && !isRelationalFloatLike(argType) {
		legacy := fmt.Sprintf("%s expects a numeric value, got %s", name, argType.String())
		c.addDiagnostic(invalidConversionDiagnostic{LegacyMessage: legacy, Span: c.sourceSpan(argNode.GetLocation()), Label: fmt.Sprintf("`%s` cannot be converted to `%s`", argType, target)}.build())
		return nil
	}

	source := numericClassOf(derefMutableRef(argType))
	dest := numericClassOf(target)
	allowed, valid := conversionTierAllowed(source, dest, tier)
	if len(valid) == 0 {
		legacy := fmt.Sprintf("%s expects a numeric value, got %s", name, argType.String())
		c.addDiagnostic(invalidConversionDiagnostic{LegacyMessage: legacy, Span: c.sourceSpan(argNode.GetLocation()), Label: fmt.Sprintf("`%s` cannot be converted to `%s`", argType, target)}.build())
		return nil
	}
	if !allowed {
		c.addDiagnostic(invalidConversionDiagnostic{
			LegacyMessage: wrongConversionTierMessage(argType, target, tier, valid),
			Span:          c.sourceSpan(s.GetLocation()),
			Label:         wrongConversionTierLabel(argType, target, tier, valid),
		}.build())
		return nil
	}
	if tier == ConversionFit && isBitwiseIntegerLike(target) {
		// Go rejects a constant conversion that loses the value, so a
		// constant argument that does not fit is wrapped here, as `fit`
		// promises. One that fits stays a conversion, which keeps the Go
		// constant's name in the generated code.
		if value, ok := c.constantValue(arg); ok && !c.constantFits(value, target) {
			return constantLiteral(c.wrapConstant(value, target), target)
		}
	}
	return &ScalarFrom{Value: arg, Target: target, Tier: tier}
}

// wrongConversionTierMessage renders the legacy non-span diagnostic text.
func wrongConversionTierMessage(source Type, target Type, tier ConversionTier, valid []ConversionTier) string {
	if tier == ConversionFrom {
		return fmt.Sprintf("%s cannot hold every %s value", target.String(), source.String())
	}
	if len(valid) == 1 && valid[0] == ConversionFrom {
		return fmt.Sprintf("every %s value is exactly representable as %s", source.String(), target.String())
	}
	if tier == ConversionTry {
		// The pair is lossy but total, so a checked conversion would never
		// report none.
		return fmt.Sprintf("converting %s to %s cannot fail", source.String(), target.String())
	}
	// The pair has no total conversion, which today means a Rune target.
	return fmt.Sprintf("%s cannot hold every %s value", target.String(), source.String())
}

// wrongConversionTierLabel explains which spelling to use instead.
func wrongConversionTierLabel(source Type, target Type, tier ConversionTier, valid []ConversionTier) string {
	if len(valid) == 1 && valid[0] == ConversionFrom {
		return fmt.Sprintf("use `%s::from`", target)
	}
	if tier == ConversionTry && len(valid) == 1 && valid[0] == ConversionFit {
		return fmt.Sprintf("the conversion always succeeds; use `%s::fit`", target)
	}
	if tier == ConversionFit && len(valid) == 1 && valid[0] == ConversionTry {
		return fmt.Sprintf("`%s` has no unchecked conversion; use `%s::try`", target, target)
	}
	reason := fmt.Sprintf("`%s` may not hold every `%s` value", target, source)
	if note := platformSizedNote(source, target); note != "" {
		reason += note
	}
	switch {
	case len(valid) == 1 && valid[0] == ConversionTry:
		return fmt.Sprintf("%s; use `%s::try` for a checked conversion", reason, target)
	case len(valid) == 1 && valid[0] == ConversionFit:
		return fmt.Sprintf("%s; use `%s::fit`", reason, target)
	default:
		return fmt.Sprintf("%s; use `%s::try` for a checked conversion or `%s::fit` to convert anyway", reason, target, target)
	}
}

// platformSizedNote explains a rejection that only holds because Int, Uint, or
// Uintptr may be 32 or 64 bits depending on the platform.
func platformSizedNote(source Type, target Type) string {
	for _, t := range []Type{source, target} {
		switch numericClassOf(t) {
		case classInt, classUint, classUintptr:
			return fmt.Sprintf(" because `%s` may be 32 or 64 bits depending on the platform", t)
		}
	}
	return ""
}

func isFloatScalar(t Type) bool {
	return t == Float64 || t == Float32
}

// isNumericScalar reports whether t is an integer or float scalar (excluding
// Str/Bool-underlying types), i.e. a valid `T::from` conversion target.
func isNumericScalar(t Type) bool {
	return isIntegerScalar(t) || isFloatScalar(t)
}

func isNumericLiteralNode(e parse.Expression) bool {
	switch n := e.(type) {
	case *parse.NumLiteral:
		return true
	case *parse.UnaryExpression:
		return n.Operator == parse.Minus && isNumericLiteralNode(n.Operand)
	}
	return false
}

func (c *Checker) createStrMethod(subject Expression, methodName string, args []Expression) Expression {
	var kind StrMethodKind
	switch methodName {
	case "at":
		kind = StrAt
	case "slice":
		kind = StrSlice
	case "size":
		kind = StrSize
	case "bytes":
		kind = StrBytes
	case "runes":
		kind = StrRunes
	case "is_empty":
		kind = StrIsEmpty
	case "contains":
		kind = StrContains
	case "replace":
		kind = StrReplace
	case "replace_all":
		kind = StrReplaceAll
	case "starts_with":
		kind = StrStartsWith
	case "ends_with":
		kind = StrEndsWith
	case "to_str":
		kind = StrToStr
	case "trim":
		kind = StrTrim
	case "to_lower":
		kind = StrToLower
	case "to_upper":
		kind = StrToUpper
	case "repeat":
		kind = StrRepeat
	case "trim_prefix":
		kind = StrTrimPrefix
	case "trim_suffix":
		kind = StrTrimSuffix
	case "trim_start":
		kind = StrTrimStart
	case "trim_end":
		kind = StrTrimEnd
	case "pad_start":
		kind = StrPadStart
	case "pad_end":
		kind = StrPadEnd
	case "index_of":
		kind = StrIndexOf
	case "last_index_of":
		kind = StrLastIndexOf
	default:
		// Fallback for unknown methods
		panic(fmt.Sprintf("Unknown Str method: %s", methodName))
	}
	return &StrMethod{
		Subject: subject,
		Kind:    kind,
		Args:    args,
	}
}

func (c *Checker) createByteMethod(subject Expression, methodName string) Expression {
	var kind ByteMethodKind
	switch methodName {
	case "to_str":
		kind = ByteToStr
	default:
		panic(fmt.Sprintf("Unknown Byte method: %s", methodName))
	}
	return &ByteMethod{Subject: subject, Kind: kind}
}

func (c *Checker) createRuneMethod(subject Expression, methodName string) Expression {
	var kind RuneMethodKind
	switch methodName {
	case "to_str":
		kind = RuneToStr
	default:
		panic(fmt.Sprintf("Unknown Rune method: %s", methodName))
	}
	return &RuneMethod{Subject: subject, Kind: kind}
}

func (c *Checker) createIntMethod(subject Expression, methodName string) Expression {
	var kind IntMethodKind
	switch methodName {
	case "to_str":
		kind = IntToStr
	default:
		panic(fmt.Sprintf("Unknown Int method: %s", methodName))
	}
	return &IntMethod{
		Subject: subject,
		Kind:    kind,
	}
}

func (c *Checker) createScalarMethod(subject Expression, methodName string) Expression {
	var kind ScalarMethodKind
	switch methodName {
	case "to_str":
		kind = ScalarToStr
	default:
		panic(fmt.Sprintf("Unknown scalar method: %s", methodName))
	}
	return &ScalarMethod{Subject: observeReference(subject), Kind: kind}
}

func (c *Checker) createFloatMethod(subject Expression, methodName string) Expression {
	var kind FloatMethodKind
	switch methodName {
	case "to_str":
		kind = FloatToStr
	default:
		panic(fmt.Sprintf("Unknown Float64 method: %s", methodName))
	}
	return &FloatMethod{
		Subject: subject,
		Kind:    kind,
	}
}

func (c *Checker) createBoolMethod(subject Expression, methodName string) Expression {
	var kind BoolMethodKind
	switch methodName {
	case "to_str":
		kind = BoolToStr
	default:
		panic(fmt.Sprintf("Unknown Bool method: %s", methodName))
	}
	return &BoolMethod{
		Subject: subject,
		Kind:    kind,
	}
}

func (c *Checker) createListMethod(subject Expression, methodName string, args []Expression, fnDef *FunctionDef, loc parse.Location) Expression {
	var kind ListMethodKind
	switch methodName {
	case "at":
		kind = ListAt
	case "slice":
		kind = ListSlice
	case "is_empty":
		kind = ListIsEmpty
	case "to_list":
		kind = ListToList
	case "prepend":
		kind = ListPrepend
	case "push":
		kind = ListPush
	case "set":
		kind = ListSet
	case "size":
		kind = ListSize
	case "sort":
		kind = ListSort
	case "swap":
		kind = ListSwap
	case "truncate":
		kind = ListTruncate
	case "pop":
		kind = ListPop
	case "append":
		kind = ListAppend
	case "reserve":
		kind = ListReserve
	case "write":
		kind = ListWrite
	default:
		panic(fmt.Sprintf("Unknown List method: %s", methodName))
	}
	if kind == ListAppend && c.singleOwnerValues() {
		// Without the collector the items added are copies, since the list
		// they come from keeps its own.
		if list, ok := derefType(observeReference(subject).Type()).(*List); ok {
			span := c.sourceSpan(loc)
			generics := map[string]bool{}
			if blocker := copyBlocker(list.Of(), generics); blocker != nil {
				c.addDiagnostic(copyDiagnostic{Type: list.Of(), Blocker: blocker, Span: span}.build())
			}
			c.requireCopyable(generics, span)
		}
	}
	if kind == ListPush || kind == ListPrepend || kind == ListTruncate || kind == ListAppend || kind == ListPop || kind == ListReserve || kind == ListWrite {
		var sym Symbol
		switch variable := subject.(type) {
		case Variable:
			sym = variable.sym
		case *Variable:
			sym = variable.sym
		}
		if sym.foreignDescriptor {
			c.addDiagnostic(foreignDescriptorRebindingDiagnostic{
				Name:            sym.Name,
				Operation:       methodName,
				Span:            c.sourceSpan(loc),
				DeclarationSpan: sourceSpanIfPresent(sym.declaredAt),
			}.build())
		}
	}
	return &ListMethod{
		Subject:    subject,
		Kind:       kind,
		Args:       args,
		ReturnType: fnDef.ReturnType,
	}
}

func isListMethodName(name string) bool {
	switch name {
	case "at", "slice", "is_empty", "to_list", "prepend", "push", "set", "size", "sort", "swap", "truncate", "pop", "append", "reserve", "write":
		return true
	default:
		return false
	}
}

func isMapMethodName(name string) bool {
	switch name {
	case "keys", "size", "get", "set", "delete", "has":
		return true
	default:
		return false
	}
}

func (c *Checker) createMapMethod(subject Expression, methodName string, args []Expression, fnDef *FunctionDef) Expression {
	var kind MapMethodKind
	switch methodName {
	case "keys":
		kind = MapKeys
	case "size":
		kind = MapSize
	case "get":
		kind = MapGet
	case "set":
		kind = MapSet
	case "delete":
		kind = MapDelete
	case "has":
		kind = MapHas
	default:
		panic(fmt.Sprintf("Unknown Map method: %s", methodName))
	}
	return &MapMethod{
		Subject:    subject,
		Kind:       kind,
		Args:       args,
		ReturnType: fnDef.ReturnType,
	}
}

func builtinMaybeConstructor(expr Expression) *ModuleFunctionCall {
	switch current := expr.(type) {
	case *ModuleFunctionCall:
		if current.Module == "builtin/Maybe" && current.Call != nil && (current.Call.Name == "none" || current.Call.Name == "some" || current.Call.Name == "new") {
			return current
		}
	case *Block:
		for index := len(current.Stmts) - 1; index >= 0; index-- {
			if current.Stmts[index].Expr != nil {
				return builtinMaybeConstructor(current.Stmts[index].Expr)
			}
		}
	case *NeverCoercion:
		return builtinMaybeConstructor(current.Value)
	}
	return nil
}

func setMaybeConstructorElementType(expr Expression, elem Type) {
	call := builtinMaybeConstructor(expr)
	if call == nil {
		return
	}
	maybeType, ok := call.Type().(*Maybe)
	if !ok {
		maybeType = MakeMaybe(elem)
	} else {
		maybeType.of = elem
	}
	call.Call.ReturnType = maybeType
	if signature := call.Call.Signature(); signature != nil {
		signature.ReturnType = maybeType
		if len(signature.Parameters) == 1 {
			signature.Parameters[0].Type = elem
		}
	}
}

// builtinOrResultType is the result of Maybe.or or Result.or. A fallback
// provides the evidence for a receiver whose value type is still open, as in
// Maybe::new().or(1). A resolved receiver value type is the result even when
// the fallback is a narrower compatible value: an Event? with a Shutdown{}
// fallback yields an Event.
func (c *Checker) builtinOrResultType(valueType Type, fallbackType Type) Type {
	valueType = derefType(valueType)
	fallbackType = derefType(fallbackType)
	if firstUnresolvedCallTypeVar(valueType) != nil || firstUnresolvedCallTypeVar(fallbackType) != nil || validationEqualTypes(valueType, fallbackType) {
		return fallbackType
	}
	if c.areCompatible(valueType, fallbackType) {
		return valueType
	}
	return fallbackType
}

func (c *Checker) createMaybeMethod(subject Expression, methodName string, args []Expression, fnDef *FunctionDef, loc parse.Location) Expression {
	var kind MaybeMethodKind
	switch methodName {
	case "expect":
		kind = MaybeExpect
	case "is_none":
		kind = MaybeIsNone
	case "is_some":
		kind = MaybeIsSome
	case "or":
		kind = MaybeOr
	case "map":
		kind = MaybeMap
	case "and_then":
		kind = MaybeAndThen
	case "set":
		kind = MaybeSet
	case "clear":
		kind = MaybeClear
	default:
		panic(fmt.Sprintf("Unknown Maybe method: %s", methodName))
	}
	// Maybe.set / Maybe.clear are interior mutation: they require an actual
	// reference, not merely a writable binding slot (ADR 0057).
	if (kind == MaybeSet || kind == MaybeClear) && !c.permitsInteriorMutation(subject) {
		c.addInteriorMutationDiagnostic(subject, referenceReceiverDiagnostic{
			Kind:            referenceMaybeReceiver,
			SingleOwner:     c.singleOwnerValues(),
			Method:          methodName,
			Span:            c.sourceSpan(loc),
			DeclarationSpan: expressionBindingSpan(subject),
		}.build())
		return nil
	}
	// Any call-owned component still unresolved after method checking is
	// unobservable in the method result and has the concrete unit fallback.
	// `or` instead gets concrete evidence from its fallback value.
	constructor := builtinMaybeConstructor(subject)
	var orType Type
	if maybeType, ok := subject.Type().(*Maybe); ok {
		fallback := Type(Void)
		if kind == MaybeOr && len(args) == 1 {
			orType = c.builtinOrResultType(maybeType.Of(), args[0].Type())
			fallback = orType
		}
		bindDirectUnresolvedCallTypeVar(maybeType.Of(), fallback)
		if constructor != nil && kind == MaybeOr {
			setMaybeConstructorElementType(subject, fallback)
		}
	}
	returnType := fnDef.ReturnType
	if kind == MaybeOr && orType != nil {
		returnType = orType
	}
	if constructor != nil && kind == MaybeExpect && (constructor.Call.Name == "none" || (len(constructor.Call.Args) == 1 && IsNever(constructor.Call.Args[0].Type()))) {
		returnType = neverType
	}
	return &MaybeMethod{
		Subject:    subject,
		Kind:       kind,
		Args:       args,
		ReturnType: returnType,
	}
}

func builtinResultConstructor(expr Expression) *ModuleFunctionCall {
	switch current := expr.(type) {
	case *ModuleFunctionCall:
		if current.Module == "ard/result" && current.Call != nil && (current.Call.Name == "ok" || current.Call.Name == "err") {
			return current
		}
	case *Block:
		for index := len(current.Stmts) - 1; index >= 0; index-- {
			if current.Stmts[index].Expr != nil {
				return builtinResultConstructor(current.Stmts[index].Expr)
			}
		}
	case *NeverCoercion:
		return builtinResultConstructor(current.Value)
	}
	return nil
}

func setResultConstructorValueType(expr Expression, value Type) {
	call := builtinResultConstructor(expr)
	if call == nil {
		return
	}
	current, ok := call.Type().(*Result)
	if !ok {
		return
	}
	current.val = value
	call.Call.ReturnType = current
	if signature := call.Call.Signature(); signature != nil {
		signature.ReturnType = current
		if call.Call.Name == "ok" && len(signature.Parameters) == 1 {
			signature.Parameters[0].Type = value
		}
	}
}

func finalizeErasedResultConstructor(expr Expression) {
	call := builtinResultConstructor(expr)
	if call == nil || len(call.Call.Args) != 1 {
		return
	}
	current, ok := call.Type().(*Result)
	if !ok {
		return
	}
	resolvedOrVoid := func(t Type) Type {
		resolved := derefType(t)
		if resolved == nil || IsNever(resolved) {
			return Void
		}
		if typeVar, unresolved := resolved.(*TypeVar); unresolved && typeVar.Actual() == nil {
			return Void
		}
		return resolved
	}
	payload := derefType(call.Call.Args[0].Type())
	if payload == nil || IsNever(payload) {
		payload = Void
	}
	value, errType := resolvedOrVoid(current.Val()), resolvedOrVoid(current.Err())
	if call.Call.Name == "ok" {
		value = payload
	} else {
		errType = payload
	}
	current.val = value
	current.err = errType
	call.Call.ReturnType = current
	if signature := call.Call.Signature(); signature != nil {
		signature.ReturnType = current
		if len(signature.Parameters) == 1 {
			signature.Parameters[0].Type = payload
		}
	}
}

func expressionContainsNever(expr Expression) bool {
	var contains func(Expression) bool
	blockContains := func(block *Block) bool {
		if block == nil {
			return false
		}
		for index := len(block.Stmts) - 1; index >= 0; index-- {
			if block.Stmts[index].Expr != nil {
				return contains(block.Stmts[index].Expr)
			}
		}
		return false
	}
	contains = func(expr Expression) bool {
		if expr == nil {
			return false
		}
		if IsNever(expr.Type()) {
			return true
		}
		switch current := expr.(type) {
		case *NeverCoercion:
			return contains(current.Value)
		case *ModuleFunctionCall:
			for _, arg := range current.Call.Args {
				if contains(arg) {
					return true
				}
			}
		case *Block:
			return blockContains(current)
		case *PatternMatch:
			for _, arm := range current.Arms {
				if blockContains(arm.Body) {
					return true
				}
			}
			return false
		case *If:
			for _, branch := range current.Branches {
				if blockContains(branch.Body) {
					return true
				}
			}
			return blockContains(current.Else)
		case *OptionMatch:
			return blockContains(current.Some.Body) || blockContains(current.None)
		case *ConditionalMatch:
			for _, matchCase := range current.Cases {
				if blockContains(matchCase.Body) {
					return true
				}
			}
			return blockContains(current.CatchAll)
		case *UnsafeBlock:
			return blockContains(current.Body)
		case *ListLiteral:
			for _, element := range current.Elements {
				if contains(element) {
					return true
				}
			}
		case *TupleLiteral:
			for _, element := range current.Elements {
				if contains(element) {
					return true
				}
			}
		case *MapLiteral:
			for _, value := range current.Values {
				if contains(value) {
					return true
				}
			}
		case *StructInstance:
			for _, field := range current.Fields {
				if contains(field.Value) {
					return true
				}
			}
		case *ModuleStructInstance:
			return contains(current.Property)
		case *FunctionDef:
			return blockContains(current.Body)
		case *MaybeMethod:
			if contains(current.Subject) {
				return true
			}
			for _, arg := range current.Args {
				if contains(arg) {
					return true
				}
			}
		case *ResultMethod:
			if contains(current.Subject) {
				return true
			}
			for _, arg := range current.Args {
				if contains(arg) {
					return true
				}
			}
		}
		return false
	}
	return contains(expr)
}

func finalizeErasedResultExpression(expr Expression) Type {
	finalizeChild := func(child Expression) {
		if expressionContainsNever(child) {
			finalizeErasedResultExpression(child)
		}
	}
	// Complete nested expression boundaries independently before collecting a
	// Result shape for this expression. Unrelated Result arguments must not be
	// merged merely because they occur in one outer call.
	switch current := expr.(type) {
	case *ModuleFunctionCall:
		for _, arg := range current.Call.Args {
			finalizeChild(arg)
		}
		if constructor := builtinMaybeConstructor(current); constructor != nil && len(constructor.Call.Args) == 1 {
			elem := constructor.Call.Args[0].Type()
			if IsNever(elem) {
				elem = Void
			}
			setMaybeConstructorElementType(current, elem)
		}
	case *MaybeMethod:
		finalizeChild(current.Subject)
		for _, arg := range current.Args {
			finalizeChild(arg)
		}
		if current.Kind == MaybeOr && len(current.Args) == 1 {
			current.ReturnType = current.Args[0].Type()
			setMaybeConstructorElementType(current.Subject, current.ReturnType)
		}
	case *ResultMethod:
		finalizeChild(current.Subject)
		for _, arg := range current.Args {
			finalizeChild(arg)
		}
		if current.Kind == ResultOr && len(current.Args) == 1 {
			current.ReturnType = current.Args[0].Type()
			setResultConstructorValueType(current.Subject, current.ReturnType)
		}
	case *StructInstance:
		for _, field := range current.Fields {
			finalizeChild(field.Value)
		}
	case *ModuleStructInstance:
		finalizeChild(current.Property)
	case *FunctionDef:
		if current.Body != nil {
			for index := len(current.Body.Stmts) - 1; index >= 0; index-- {
				if current.Body.Stmts[index].Expr != nil {
					finalizeChild(current.Body.Stmts[index].Expr)
					break
				}
			}
		}
	}

	var constructors []*ModuleFunctionCall
	resultProducing := map[Expression]bool{}
	var visit func(Expression)
	visitBlock := func(block *Block) {
		if block == nil {
			return
		}
		for index := len(block.Stmts) - 1; index >= 0; index-- {
			if block.Stmts[index].Expr != nil {
				visit(block.Stmts[index].Expr)
				return
			}
		}
	}
	visit = func(current Expression) {
		if _, ok := derefType(current.Type()).(*Result); ok {
			resultProducing[current] = true
		}
		switch current := current.(type) {
		case *ModuleFunctionCall:
			if call := builtinResultConstructor(current); call != nil {
				constructors = append(constructors, call)
			}
		case *Block:
			visitBlock(current)
		case *PatternMatch:
			for _, arm := range current.Arms {
				visitBlock(arm.Body)
			}
		case *If:
			for _, branch := range current.Branches {
				visitBlock(branch.Body)
			}
			visitBlock(current.Else)
		case *OptionMatch:
			visitBlock(current.Some.Body)
			visitBlock(current.None)
		case *ConditionalMatch:
			for _, matchCase := range current.Cases {
				visitBlock(matchCase.Body)
			}
			visitBlock(current.CatchAll)
		case *UnsafeBlock:
			visitBlock(current.Body)
		case *ListLiteral:
			for _, element := range current.Elements {
				visit(element)
			}
		case *MapLiteral:
			for _, key := range current.Keys {
				visit(key)
			}
			for _, value := range current.Values {
				visit(value)
			}
		}
	}
	visit(expr)
	if len(constructors) == 0 {
		return expr.Type()
	}

	var valueEvidence, errorEvidence Type
	mergeEvidence := func(current *Type, candidate Type) {
		candidate = derefType(candidate)
		if candidate == nil || IsNever(candidate) || candidate == Void {
			return
		}
		if typeVar, unresolved := candidate.(*TypeVar); unresolved && typeVar.Actual() == nil {
			return
		}
		if *current == nil {
			*current = candidate
			return
		}
		if merged, ok := commonResultType(*current, candidate); ok {
			*current = merged
		}
	}
	mergePayload := func(current *Type, candidate Type) {
		candidate = derefType(candidate)
		if candidate == nil || IsNever(candidate) {
			return
		}
		if *current == nil {
			*current = candidate
			return
		}
		if merged, ok := commonResultType(*current, candidate); ok {
			*current = merged
		}
	}
	for _, constructor := range constructors {
		if len(constructor.Call.Args) != 1 {
			continue
		}
		current, _ := constructor.Type().(*Result)
		payload := constructor.Call.Args[0].Type()
		if constructor.Call.Name == "ok" {
			mergePayload(&valueEvidence, payload)
			if current != nil {
				mergeEvidence(&errorEvidence, current.Err())
			}
		} else {
			mergePayload(&errorEvidence, payload)
			if current != nil {
				mergeEvidence(&valueEvidence, current.Val())
			}
		}
	}
	if valueEvidence == nil {
		valueEvidence = Void
	}
	if errorEvidence == nil {
		errorEvidence = Void
	}
	result := MakeResult(valueEvidence, errorEvidence)
	for _, constructor := range constructors {
		current, ok := constructor.Call.ReturnType.(*Result)
		if !ok {
			current = MakeResult(valueEvidence, errorEvidence)
		} else {
			current.val = valueEvidence
			current.err = errorEvidence
		}
		constructor.Call.ReturnType = current
		if signature := constructor.Call.Signature(); signature != nil {
			signature.ReturnType = current
			if len(signature.Parameters) == 1 {
				if constructor.Call.Name == "ok" {
					signature.Parameters[0].Type = valueEvidence
				} else {
					signature.Parameters[0].Type = errorEvidence
				}
			}
		}
	}

	var apply func(Expression)
	applyBlock := func(block *Block) {
		if block == nil {
			return
		}
		for index := len(block.Stmts) - 1; index >= 0; index-- {
			if block.Stmts[index].Expr != nil {
				apply(block.Stmts[index].Expr)
				return
			}
		}
	}
	apply = func(current Expression) {
		switch current := current.(type) {
		case *Block:
			applyBlock(current)
		case *PatternMatch:
			for _, arm := range current.Arms {
				applyBlock(arm.Body)
			}
			if resultProducing[current] {
				current.ResultType = result
			}
		case *If:
			for _, branch := range current.Branches {
				applyBlock(branch.Body)
			}
			applyBlock(current.Else)
			if resultProducing[current] {
				current.ResultType = result
			}
		case *OptionMatch:
			applyBlock(current.Some.Body)
			applyBlock(current.None)
			if resultProducing[current] {
				current.ResultType = result
			}
		case *ConditionalMatch:
			for _, matchCase := range current.Cases {
				applyBlock(matchCase.Body)
			}
			applyBlock(current.CatchAll)
			if resultProducing[current] {
				current.ResultType = result
			}
		case *UnsafeBlock:
			applyBlock(current.Body)
			current.ValueType = result
			current.ResultType = MakeResult(result, Str)
		case *ListLiteral:
			for _, element := range current.Elements {
				apply(element)
			}
			if len(current.Elements) > 0 {
				current._type = MakeList(current.Elements[0].Type())
				current.ListType = current._type
			}
		case *MapLiteral:
			for _, key := range current.Keys {
				apply(key)
			}
			for _, value := range current.Values {
				apply(value)
			}
			if len(current.Keys) > 0 && len(current.Values) > 0 {
				current.KeyType = current.Keys[0].Type()
				current.ValueType = current.Values[0].Type()
				current._type = MakeMap(current.KeyType, current.ValueType)
			}
		}
	}
	apply(expr)
	return expr.Type()
}

func (c *Checker) createResultMethod(subject Expression, methodName string, args []Expression, fnDef *FunctionDef) Expression {
	var kind ResultMethodKind
	switch methodName {
	case "expect":
		kind = ResultExpect
	case "or":
		kind = ResultOr
	case "is_ok":
		kind = ResultIsOk
	case "is_err":
		kind = ResultIsErr
	case "map":
		kind = ResultMap
	case "map_err":
		kind = ResultMapErr
	case "and_then":
		kind = ResultAndThen
	case "expect_err":
		kind = ResultExpectErr
	case "ok":
		kind = ResultOk
	case "err":
		kind = ResultErr
	default:
		panic(fmt.Sprintf("Unknown Result method: %s", methodName))
	}
	// Constructors determine only one Result arm. If method checking did not
	// constrain the other arm, it is unobservable and concretely defaults to
	// Void before the checked expression crosses into AIR.
	constructor := builtinResultConstructor(subject)
	constructorNever := constructor != nil && len(constructor.Call.Args) == 1 && IsNever(constructor.Call.Args[0].Type())
	finalizeErasedResultExpression(subject)
	var orType Type
	if kind == ResultOr && len(args) == 1 {
		orType = derefType(args[0].Type())
		if resultType, ok := subject.Type().(*Result); ok {
			orType = c.builtinOrResultType(resultType.Val(), args[0].Type())
		}
		setResultConstructorValueType(subject, orType)
	}
	resultType, hasResult := subject.Type().(*Result)
	if hasResult && constructor == nil {
		bindDirectUnresolvedCallTypeVar(resultType.Val(), Void)
		bindDirectUnresolvedCallTypeVar(resultType.Err(), Void)
	}
	returnType := fnDef.ReturnType
	if kind == ResultExpect && (constructorNever || (constructor != nil && constructor.Call.Name == "err")) {
		returnType = neverType
	} else if kind == ResultOr && orType != nil {
		returnType = orType
	} else if hasResult && kind == ResultExpect {
		returnType = resultType.Val()
	}
	return &ResultMethod{
		Subject:    subject,
		Kind:       kind,
		Args:       args,
		ReturnType: returnType,
	}
}

// extractGenericBindingsFromSpecializedStruct builds a mapping from generic parameter names to their resolved types
// by comparing the original struct definition with a specialized version of it.
// For example, if the original struct is `Box { item: $T }` and the specialized has `item: Int`,
// this returns `{$T: Int}`.
func (c *Checker) extractGenericBindingsFromSpecializedStruct(originalDef, specializedDef *StructDef) map[string]Type {
	bindings := make(map[string]Type)

	if originalDef == nil || specializedDef == nil {
		return bindings
	}

	for i, param := range originalDef.GenericParams {
		if i < len(specializedDef.TypeArgs) {
			bindings[param] = derefType(specializedDef.TypeArgs[i])
		}
	}

	// Now compare original field types with specialized field types
	// For each field that contains a generic in the original, extract its resolved type
	specializedFields := structFields(specializedDef)
	for fieldName, originalFieldType := range originalDef.Fields {
		specializedFieldType, ok := specializedFields[fieldName]
		if !ok {
			continue
		}

		bindGenericTypes(originalFieldType, specializedFieldType, bindings)
	}

	return bindings
}

func bindGenericTypes(original Type, specialized Type, bindings map[string]Type) {
	original = deref(original)
	specialized = deref(specialized)
	switch orig := original.(type) {
	case *TypeVar:
		if orig.name != "" {
			if _, alreadyBound := bindings[orig.name]; !alreadyBound {
				bindings[orig.name] = specialized
			}
		}
	case *List:
		if spec, ok := specialized.(*List); ok {
			bindGenericTypes(orig.of, spec.of, bindings)
		}
	case *Slice:
		if spec, ok := specialized.(*Slice); ok {
			bindGenericTypes(orig.of, spec.of, bindings)
		}
	case *Chan:
		if spec, ok := specialized.(*Chan); ok {
			bindGenericTypes(orig.of, spec.of, bindings)
		}
	case *Receiver:
		if spec, ok := specialized.(*Receiver); ok {
			bindGenericTypes(orig.of, spec.of, bindings)
		}
	case *Sender:
		if spec, ok := specialized.(*Sender); ok {
			bindGenericTypes(orig.of, spec.of, bindings)
		}
	case *Map:
		if spec, ok := specialized.(*Map); ok {
			bindGenericTypes(orig.key, spec.key, bindings)
			bindGenericTypes(orig.value, spec.value, bindings)
		}
	case *Maybe:
		if spec, ok := specialized.(*Maybe); ok {
			bindGenericTypes(orig.of, spec.of, bindings)
		}
	case *Result:
		if spec, ok := specialized.(*Result); ok {
			bindGenericTypes(orig.val, spec.val, bindings)
			bindGenericTypes(orig.err, spec.err, bindings)
		}
	case *Tuple:
		if spec, ok := specialized.(*Tuple); ok && len(orig.elements) == len(spec.elements) {
			for i := range orig.elements {
				bindGenericTypes(orig.elements[i], spec.elements[i], bindings)
			}
		}
	case *ForeignType:
		if spec, ok := specialized.(*ForeignType); ok && orig.Target == spec.Target && orig.Namespace == spec.Namespace && orig.Name == spec.Name {
			for i, originalArg := range orig.TypeArgs {
				if i < len(spec.TypeArgs) {
					bindGenericTypes(originalArg, spec.TypeArgs[i], bindings)
				}
			}
		}
	case *StructDef:
		if spec, ok := specialized.(*StructDef); ok {
			for i, originalArg := range orig.TypeArgs {
				if i < len(spec.TypeArgs) {
					bindGenericTypes(originalArg, spec.TypeArgs[i], bindings)
				}
			}
			for name, originalField := range orig.Fields {
				if specializedField, ok := spec.Fields[name]; ok {
					bindGenericTypes(originalField, specializedField, bindings)
				}
			}
		}
	case *FunctionDef:
		if spec, ok := specialized.(*FunctionDef); ok {
			for i := range orig.Parameters {
				if i >= len(spec.Parameters) {
					break
				}
				bindGenericTypes(orig.Parameters[i].Type, spec.Parameters[i].Type, bindings)
			}
			bindGenericTypes(orig.ReturnType, spec.ReturnType, bindings)
		}
	}
}

// ifChainHasElse reports whether an if chain ends in a final else branch.
// A chain ending in `else if` has no final else.
func ifChainHasElse(s *parse.IfStatement) bool {
	current := s
	for current != nil {
		if current.Condition == nil {
			return true
		}
		if current.Else == nil {
			return false
		}
		next, chained := current.Else.(*parse.IfStatement)
		if !chained {
			return true
		}
		current = next
	}
	return false
}

func isPureDiscardedValueExpr(expr Expression) bool {
	switch e := expr.(type) {
	case *StrLiteral, *IntLiteral, *FloatLiteral, *BoolLiteral, *RuneLiteral,
		*ListLiteral, *MapLiteral, *TupleLiteral, *StructInstance, *ForeignStructInstance,
		*Variable, *InstanceProperty, *ForeignFieldAccess:
		return true
	case *ModuleFunctionCall:
		if e.Call == nil {
			return false
		}
		switch e.Module {
		case "builtin/Maybe":
			return e.Call.Name == "new" || e.Call.Name == "some" || e.Call.Name == "none"
		case "builtin/Result":
			return e.Call.Name == "ok" || e.Call.Name == "err"
		case "builtin/Error":
			return e.Call.Name == "new"
		}
		return false
	default:
		return false
	}
}

func finalBlockExprStmt(block *Block) (Statement, bool) {
	if block == nil {
		return Statement{}, false
	}
	for i := len(block.Stmts) - 1; i >= 0; i-- {
		stmt := block.Stmts[i]
		// A break ends the block without a value, as Block.Type has it.
		if stmt.Expr == nil && stmt.Stmt == nil && !stmt.Break {
			continue
		}
		if stmt.Expr == nil {
			return Statement{}, false
		}
		return stmt, true
	}
	return Statement{}, false
}

// resolveStatementBranches reconciles branch result types in statement/discard
// position. When all branches already agree on a type, nothing changes. When
// branches disagree or mix Void with non-Void:
//   - If at least one branch is Void or an ignorable call (like push / WriteByte),
//     the construct discards all branch values as Void and warns only on pure
//     value expressions (literals, constructors, vars, fields) that were likely
//     dropped by mistake.
//   - If every branch is a pure value and they disagree, report a mismatch error.
func (c *Checker) resolveStatementBranches(bodies []*Block, fallbackLoc parse.Location, title string) bool {
	hasVoid := false
	hasCall := false
	var pure []Statement
	for _, body := range bodies {
		stmt, ok := finalBlockExprStmt(body)
		if !ok {
			hasVoid = true
			continue
		}
		t := stmt.Expr.Type()
		if t == nil || t == Void || IsNever(t) || IsInvalid(t) {
			hasVoid = true
			continue
		}
		if isPureDiscardedValueExpr(stmt.Expr) {
			pure = append(pure, stmt)
		} else {
			hasCall = true
		}
	}
	if !hasVoid && !hasCall {
		var expected Type
		var expectedSpan parse.Location
		for _, stmt := range pure {
			if expected == nil {
				expected = stmt.Expr.Type()
				expectedSpan = stmt.Location
				continue
			}
			if _, ok := commonResultType(expected, stmt.Expr.Type()); !ok {
				c.addDiagnostic(branchTypeMismatchDiagnostic{
					Expected:      expected,
					Actual:        stmt.Expr.Type(),
					ExpectedSpan:  c.sourceSpanPtr(expectedSpan),
					ActualSpan:    c.sourceSpan(stmt.Location),
					LegacyMessage: typeMismatch(expected, stmt.Expr.Type()),
					Title:         title,
				}.build())
				return false
			}
		}
		if len(pure) == 0 {
			c.addDiagnostic(branchTypeMismatchDiagnostic{
				ActualSpan:    c.sourceSpan(fallbackLoc),
				LegacyMessage: "All branches must have the same result type",
				Title:         title,
			}.build())
			return false
		}
		return true
	}
	for _, body := range bodies {
		if body != nil && body.Type() != Void {
			body.DiscardFinalValue = true
		}
	}
	for _, stmt := range pure {
		c.addDiscardedBranchValue(stmt.Expr.Type(), stmt.Location)
	}
	return true
}

func (c *Checker) checkIfChain(s *parse.IfStatement, allowDiscard bool) Expression {
	if s == nil || s.Condition == nil {
		return nil
	}
	branches := []IfBranch{}
	var elseBlock *Block
	var referenceType Type
	var referenceSpan parse.Location
	current := s
	for current != nil {
		if current.Condition == nil {
			expectedType := c.expectedExpr
			c.expectedExpr = nil
			var block *Block
			if allowDiscard {
				block = c.checkBlockWithInferredFinalValue(current.Body, nil, true)
			} else {
				block = c.checkBlockWithExpected(current.Body, nil, expectedType, false)
			}
			c.expectedExpr = expectedType
			if allowDiscard {
				if referenceType != nil {
					if _, _, mixed := mixedVoidMatchTypes(referenceType, block.Type()); mixed {
						referenceType = Void
					} else if merged, compatible := c.ifResultType(expectedType, referenceType, block.Type(), bodyResultLocation(current.Body, current.GetLocation())); compatible {
						referenceType = merged
					} else {
						referenceType = Void
					}
				} else {
					referenceType = block.Type()
				}
			} else if referenceType != nil {
				if _, _, mixed := mixedVoidMatchTypes(referenceType, block.Type()); mixed {
					c.addIfBranchMismatch(expectedType, referenceType, referenceSpan, block.Type(), bodyResultLocation(current.Body, current.GetLocation()))
					return nil
				}
				merged, compatible := c.ifResultType(expectedType, referenceType, block.Type(), bodyResultLocation(current.Body, current.GetLocation()))
				if !compatible {
					c.addIfBranchMismatch(expectedType, referenceType, referenceSpan, block.Type(), bodyResultLocation(current.Body, current.GetLocation()))
					return nil
				}
				if merged == Void && referenceType != Void {
					for i := range branches {
						if branches[i].Body != nil && branches[i].Body.Type() != Void {
							branches[i].Body.DiscardFinalValue = true
						}
					}
				}
				if merged == Void && block.Type() != Void {
					block.DiscardFinalValue = true
				}
				referenceType = merged
			}
			elseBlock = block
			break
		}
		// Conditions are observational reads (ADR 0057).
		condition := observeReference(c.checkExpr(current.Condition))
		if condition == nil {
			return nil
		}
		if IsNever(condition.Type()) {
			condition = &NeverCoercion{Value: condition, TargetType: Bool}
		}
		if condition.Type() != Bool {
			c.addDiagnostic(nonBooleanIfConditionDiagnostic{Actual: condition.Type(), Span: c.sourceSpan(current.Condition.GetLocation())}.build())
			return nil
		}
		expectedType := c.expectedExpr
		c.expectedExpr = nil
		var body *Block
		if allowDiscard {
			body = c.checkBlockWithInferredFinalValue(current.Body, nil, true)
		} else {
			body = c.checkBlockWithExpected(current.Body, nil, expectedType, false)
		}
		c.expectedExpr = expectedType
		if referenceType == nil {
			referenceType = body.Type()
			referenceSpan = bodyResultLocation(current.Body, current.GetLocation())
		} else if allowDiscard {
			if _, _, mixed := mixedVoidMatchTypes(referenceType, body.Type()); mixed {
				referenceType = Void
			} else if merged, compatible := c.ifResultType(expectedType, referenceType, body.Type(), bodyResultLocation(current.Body, current.GetLocation())); compatible {
				referenceType = merged
			} else {
				referenceType = Void
			}
		} else {
			if _, _, mixed := mixedVoidMatchTypes(referenceType, body.Type()); mixed {
				c.addIfBranchMismatch(expectedType, referenceType, referenceSpan, body.Type(), bodyResultLocation(current.Body, current.GetLocation()))
				return nil
			}
			merged, compatible := c.ifResultType(expectedType, referenceType, body.Type(), bodyResultLocation(current.Body, current.GetLocation()))
			if !compatible {
				c.addIfBranchMismatch(expectedType, referenceType, referenceSpan, body.Type(), bodyResultLocation(current.Body, current.GetLocation()))
				return nil
			}
			if merged == Void && referenceType != Void {
				for i := range branches {
					if branches[i].Body != nil && branches[i].Body.Type() != Void {
						branches[i].Body.DiscardFinalValue = true
					}
				}
			}
			if merged == Void && body.Type() != Void {
				body.DiscardFinalValue = true
			}
			referenceType = merged
		}
		branches = append(branches, IfBranch{Condition: condition, Body: body})
		next, ok := current.Else.(*parse.IfStatement)
		if !ok {
			break
		}
		current = next
	}
	if allowDiscard {
		bodies := make([]*Block, 0, len(branches)+1)
		for i := range branches {
			bodies = append(bodies, branches[i].Body)
		}
		if elseBlock != nil {
			bodies = append(bodies, elseBlock)
		}
		allSame := true
		var first Type
		for _, body := range bodies {
			t := body.Type()
			if IsNever(t) || IsInvalid(t) {
				continue
			}
			if first == nil {
				first = t
			} else if t == Void || first == Void || !validationEqualTypes(first, t) {
				allSame = false
				break
			}
		}
		if !allSame {
			if !c.resolveStatementBranches(bodies, s.GetLocation(), "Incompatible if branch types") {
				return nil
			}
			referenceType = Void
		} else {
			for _, body := range bodies {
				if body != nil {
					body.DiscardFinalValue = true
				}
			}
			referenceType = Void
		}
	}
	return &If{Branches: branches, Else: elseBlock, ResultType: referenceType}
}

// addIfBranchMismatch reports branches of an if whose results do not join.
func (c *Checker) addIfBranchMismatch(expected Type, earlier Type, earlierLoc parse.Location, later Type, laterLoc parse.Location) {
	legacy := func(Type, Type) string { return "All branches must have the same result type" }
	c.addBranchMismatch(branchMismatch{
		Title:    "Incompatible if branch types",
		Legacy:   legacy,
		Expected: expected,
		Earlier:  earlier, EarlierLoc: earlierLoc,
		Later: later, LaterLoc: laterLoc,
	}, legacy(nil, nil))
}

// ifResultType merges the result types of two if branches. Branches that
// produce different types, such as different members of a union or different
// implementers of a trait, unify to an expected type both convert to, as match
// arms do (see mergeMatchResultType).
func (c *Checker) ifResultType(expected Type, current Type, next Type, nextLocation parse.Location) (Type, bool) {
	if merged, ok := commonResultType(current, next); ok {
		if expected == nil {
			c.warnCPointerJoin(current, next, nextLocation)
		}
		return merged, true
	}
	if expected != nil && c.areCompatible(expected, current) && c.areCompatible(expected, next) {
		return expected, true
	}
	return nil, false
}

func functionDefForCallableType(typ Type) (*FunctionDef, bool) {
	typ = derefType(typ)
	switch fn := typ.(type) {
	case *FunctionDef:
		return fn, true
	case *ForeignType:
		// A named Go func type is callable with its underlying signature,
		// matching Go's own call rules for named func values.
		if !fn.Pointer {
			if underlying, ok := fn.Underlying.(*FunctionDef); ok {
				return underlying, true
			}
		}
		return nil, false
	default:
		return nil, false
	}
}

func (c *Checker) rejectUnspecializedGenericFunctionValue(typ Type, location parse.Location) bool {
	fn, ok := typ.(*FunctionDef)
	if !ok || fn.CallGenericParams == nil || len(fn.CallGenericParams) == 0 {
		return false
	}
	params := callGenericParamsForFunction(fn)
	generic := "$T"
	if len(params) > 0 {
		generic = "$" + params[0]
	}
	c.addDiagnostic(unresolvedGenericDiagnostic{Generic: generic, Span: c.sourceSpan(location)}.build())
	return true
}

func (c *Checker) checkFunctionValueCall(callee Expression, callArgs []parse.Argument, typeArgs []parse.DeclaredType, location parse.Location, displayName string, expectedReturn Type) Expression {
	fnDef, ok := functionDefForCallableType(callee.Type())
	if !ok {
		c.addNonCallable(displayName, location, expressionBindingSpan(callee), nonCallableSuffix)
		return nil
	}

	callTypeArgs := c.resolveCallTypeArgs(typeArgs)
	resolvedExprs, argOrder, tailSpread, ok := c.resolveCallArguments(callArgs, fnDef, location)
	if !ok {
		return nil
	}

	numOmittedArgs := 0
	if !tailSpread && len(resolvedExprs) < len(fnDef.Parameters) {
		for i := len(resolvedExprs); i < len(fnDef.Parameters); i++ {
			if !callableParameterOmittable(fnDef.Parameters, i) {
				c.addMissingArgument(fnDef.Parameters[i], location)
				return nil
			}
		}
		numOmittedArgs = len(fnDef.Parameters) - len(resolvedExprs)
	} else if !tailSpread && len(resolvedExprs) > len(fnDef.Parameters) && !(len(fnDef.Parameters) > 0 && fnDef.Parameters[len(fnDef.Parameters)-1].Variadic) {
		c.addArgumentCount(fmt.Sprint(len(fnDef.Parameters)), len(resolvedExprs), location, "")
		resolvedExprs = resolvedExprs[:len(fnDef.Parameters)]
	}

	fnDefCopy, genericScope, setupErr := c.setupFunctionCall(fnDef, callTypeArgs, typeArgs)
	if setupErr != nil {
		c.addGenericFunctionResolutionError(setupErr, location)
		return nil
	}
	if !tailSpread {
		fnDef = expandFunctionDefForRepeatedVariadic(fnDef, len(resolvedExprs))
		fnDefCopy = expandFunctionDefForRepeatedVariadic(fnDefCopy, len(resolvedExprs))
	}
	args, fnToUse := c.checkAndProcessArguments(fnDef, resolvedExprs, fnDefCopy, genericScope, numOmittedArgs, contextualGenericReturn(expectedReturn, callTypeArgs), location, tailSpread)
	if args == nil {
		return nil
	}

	return &FunctionValueCall{
		Callee:       callee,
		Args:         args,
		ArgOrder:     argOrder,
		TailSpread:   tailSpread,
		FunctionType: fnToUse,
		ReturnType:   fnToUse.ReturnType,
	}
}

func (c *Checker) checkFunctionFieldCall(subject Expression, method parse.FunctionCall, location parse.Location, expectedReturn Type) (Expression, bool) {
	if subject == nil || subject.Type() == nil {
		return nil, false
	}
	fieldType := subject.Type().get(method.Name)
	if fieldType == nil {
		return nil, false
	}
	field := &InstanceProperty{
		Subject:  subject,
		Property: method.Name,
		_type:    fieldType,
	}
	if _, ok := subject.Type().(*StructDef); ok {
		field.Kind = StructSubject
	}
	return c.checkFunctionValueCall(field, method.Args, method.TypeArgs, location, fmt.Sprintf("%s.%s", memberOwnerName(subject.Type()), method.Name), expectedReturn), true
}

func comparisonOperatorText(operator parse.Operator) string {
	switch operator {
	case parse.GreaterThan:
		return ">"
	case parse.GreaterThanOrEqual:
		return ">="
	case parse.LessThan:
		return "<"
	case parse.LessThanOrEqual:
		return "<="
	case parse.Equal:
		return "=="
	case parse.NotEqual:
		return "!="
	default:
		return fmt.Sprint(operator)
	}
}

func (c *Checker) addInvalidArithmetic(operator string, left, right Expression, leftLoc, rightLoc parse.Location, legacy string, unsupported bool) {
	c.addDiagnostic(invalidArithmeticDiagnostic{
		Operator: operator, LeftType: left.Type(), RightType: right.Type(), LeftSpan: c.sourceSpan(leftLoc), RightSpan: c.sourceSpan(rightLoc), LegacyMessage: legacy, Unsupported: unsupported,
	}.build())
}

func (c *Checker) addInvalidRelational(operator string, left, right Expression, leftLoc, rightLoc parse.Location, legacy string) {
	unsupported := left.Type().equal(right.Type())
	if unsupported {
		// Both sides are one type, and that type has no order.
		legacy = fmt.Sprintf("Type %s does not support %s ordering", left.Type(), operator)
	}
	c.addDiagnostic(invalidRelationalDiagnostic{
		Operator: operator, LeftType: left.Type(), RightType: right.Type(), LeftSpan: c.sourceSpan(leftLoc), RightSpan: c.sourceSpan(rightLoc), LegacyMessage: legacy, Unsupported: unsupported,
	}.build())
}

// rejectReferenceRelational rejects relational comparison when both operands
// are references: references support only pointer identity, never ordering
// (ADR 0057). Mixed reference/value operands observe the referent instead.
func (c *Checker) rejectReferenceRelational(operator string, left, right Expression, leftLoc, rightLoc parse.Location) bool {
	leftRef, leftOK := observedReferenceOperand(left)
	rightRef, rightOK := observedReferenceOperand(right)
	if !leftOK || !rightOK {
		return false
	}
	legacy := fmt.Sprintf("Invalid: %s %s %s", leftRef.Type(), operator, rightRef.Type())
	c.addDiagnostic(invalidRelationalDiagnostic{
		Operator: operator, LeftType: leftRef.Type(), RightType: rightRef.Type(), LeftSpan: c.sourceSpan(leftLoc), RightSpan: c.sourceSpan(rightLoc), LegacyMessage: legacy, Unsupported: true,
	}.build())
	return true
}

func (c *Checker) addInvalidEquality(operator string, left, right Expression, leftLoc, rightLoc parse.Location, legacy string, unsupported bool) {
	c.addDiagnostic(invalidEqualityDiagnostic{
		Operator: operator, LeftType: left.Type(), RightType: right.Type(), LeftSpan: c.sourceSpan(leftLoc), RightSpan: c.sourceSpan(rightLoc), LegacyMessage: legacy, Unsupported: unsupported,
		Hint: c.goInterfaceEqualityHint(operator, left.Type(), right.Type()),
	}.build())
}

func (c *Checker) checkExpr(expr parse.Expression) Expression {
	return c.checkExprWithExpectedCall(expr, nil)
}

func (c *Checker) checkExprWithExpectedCall(expr parse.Expression, expectedReturn Type) Expression {
	result := c.checkExprInner(expr, expectedReturn)
	if result != nil && c.mayContainInvalidType() && containsInvalidType(result.Type()) {
		// A construct built from an already reported failure (for example a
		// match whose arm failed, or a closure whose return type was inferred
		// from a failed body) is itself a failure. Expressions never carry the
		// error type, even nested; nil is the checker's failed-expression
		// result (ADR 0074).
		c.failSilently()
		return nil
	}
	if result != nil {
		c.recordExprSpan(expr, result)
		c.markFunctionComparableRequirements(c.currentConstraintFunction(), result.Type(), false, c.sourceSpan(expr.GetLocation()))
	}
	return result
}

func (c *Checker) checkExprInner(expr parse.Expression, expectedReturn Type) Expression {
	discardThisExpr := c.discardExprContext
	previousDiscard := c.discardExprContext
	c.discardExprContext = false
	defer func() {
		c.discardExprContext = previousDiscard
	}()

	switch s := (expr).(type) {
	case *parse.StrLiteral:
		return &StrLiteral{s.Value}
	case *parse.RuneLiteral:
		runes := []rune(s.Value)
		if len(runes) != 1 || !utf8.ValidRune(runes[0]) {
			c.addDiagnostic(invalidLiteralDiagnostic{LegacyMessage: "Rune literal must contain exactly one Unicode scalar value", Span: c.sourceSpan(s.GetLocation()), Label: "expected exactly one Unicode scalar value"}.build())
			return &RuneLiteral{Value: 0}
		}
		return &RuneLiteral{Value: runes[0]}
	case *parse.BoolLiteral:
		return &BoolLiteral{s.Value}
	case *parse.VoidLiteral:
		return &VoidLiteral{}
	case *parse.NumLiteral:
		{
			stripped := strings.ReplaceAll(s.Value, "_", "")
			if strings.Contains(stripped, ".") {
				value, err := strconv.ParseFloat(stripped, 64)
				if err != nil {
					legacy := fmt.Sprintf("Invalid float: %s", s.Value)
					c.addDiagnostic(invalidLiteralDiagnostic{LegacyMessage: legacy, Span: c.sourceSpan(s.GetLocation()), Label: "this is not a valid floating-point literal"}.build())
					return &FloatLiteral{Value: 0.0}
				}
				return &FloatLiteral{Value: value}
			}
			value64, err := strconv.ParseInt(stripped, 0, 64)
			if err != nil {
				legacy := fmt.Sprintf("Invalid int: %s", s.Value)
				c.addDiagnostic(invalidLiteralDiagnostic{LegacyMessage: legacy, Span: c.sourceSpan(s.GetLocation()), Label: "this is not a valid integer literal"}.build())
				return &IntLiteral{0}
			}
			if !c.intLiteralFitsType(value64, Int) {
				legacy := fmt.Sprintf("Integer literal %s overflows Int", s.Value)
				c.addDiagnostic(numericLiteralOverflowDiagnostic{LegacyMessage: legacy, Span: c.sourceSpan(s.GetLocation()), Target: Int}.build())
			}
			return &IntLiteral{int(value64)}
		}
	case *parse.InterpolatedStr:
		{
			chunks := make([]Expression, len(s.Chunks))
			for i := range s.Chunks {
				// Interpolation normally observes a reference's current referent.
				// Keep the original expression so a mutating explicit conversion
				// implementation still goes through normal receiver checks.
				original := c.checkExpr(s.Chunks[i])
				cx := observeReference(original)
				if cx == nil {
					// skip bad expressions
					chunks[i] = &StrLiteral{}
					continue
				}

				// A foreign named scalar stringifies as its underlying primitive
				// (e.g. term::EventTitle interpolates as its Str value).
				if prim := foreignScalarPrimitive(cx.Type()); prim != nil {
					cx = &ForeignScalarConvert{Value: cx, Target: prim}
				}

				// If chunk is a string, use it directly
				if cx.Type() == Str {
					chunks[i] = cx
					continue
				}

				// Struct methods live in the checker's side table rather than on
				// the shape type. Resolve an existing to_str before Error so the
				// established interpolation behavior keeps precedence.
				if c.hasAmbiguousTraitMethod(cx.Type(), "to_str") {
					c.addDiagnostic(ambiguousTraitMethodDiagnostic{
						Receiver: cx.Type().String(), Method: "to_str", Span: c.sourceSpan(s.Chunks[i].GetLocation()),
					}.build())
					chunks[i] = &StrLiteral{}
					continue
				}
				if structDef, ok := cx.Type().(*StructDef); ok {
					if toStr, ok := c.structMethod(structDef, "to_str"); ok && toStr.ReturnType == Str && len(toStr.Parameters) == 0 {
						methodNode := c.createInterpolationMethodNode(original, cx, toStr, s.Chunks[i].GetLocation())
						if methodNode == nil {
							chunks[i] = &StrLiteral{}
						} else {
							chunks[i] = methodNode
						}
						continue
					}
				}

				if toStr, ok := cx.Type().get("to_str").(*FunctionDef); ok && toStr.ReturnType == Str && len(toStr.Parameters) == 0 {
					methodNode := c.createInterpolationMethodNode(original, cx, toStr, s.Chunks[i].GetLocation())
					if methodNode == nil {
						chunks[i] = &StrLiteral{}
					} else {
						chunks[i] = methodNode
					}
					continue
				}

				if strMod := c.findModuleByPath("ard/string"); strMod != nil {
					toStringTrait := strMod.Get("ToString").Type.(*Trait)
					if cx.Type().hasTrait(toStringTrait) {
						// For non-string types that satisfy ToString trait, wrap with to_str() call.
						toStrMethod := &toStringTrait.methods[0]
						declaration := c.traitMethodDeclaration(cx.Type(), toStringTrait, toStrMethod.Name)
						if declaration == nil {
							declaration = toStrMethod
						}
						methodNode := c.createInterpolationMethodNode(original, cx, declaration, s.Chunks[i].GetLocation())
						if instanceMethod, ok := methodNode.(*InstanceMethod); ok {
							instanceMethod.DispatchTrait = toStringTrait
							instanceMethod.TraitMethodSlot = 0
							instanceMethod.HasTraitMethodSlot = true
						}
						chunks[i] = methodNode
						continue
					}
				}

				// Error is stringifiable in interpolation without becoming
				// implicitly assignable to Str. Existing to_str/ToString behavior
				// takes precedence when a concrete type supports both contracts.
				_, concreteError := cx.Type().(*StructDef)
				_, errorObject := cx.Type().(*Trait)
				if (concreteError || errorObject) && cx.Type().hasTrait(BuiltinError) {
					errorMethod := &BuiltinError.methods[0]
					declaration := c.traitMethodDeclaration(cx.Type(), BuiltinError, errorMethod.Name)
					if declaration == nil {
						declaration = errorMethod
					}
					methodNode := c.createInterpolationMethodNode(original, cx, declaration, s.Chunks[i].GetLocation())
					if methodNode == nil {
						chunks[i] = &StrLiteral{}
					} else {
						if instanceMethod, ok := methodNode.(*InstanceMethod); ok {
							instanceMethod.DispatchTrait = BuiltinError
							instanceMethod.TraitMethodSlot = 0
							instanceMethod.HasTraitMethodSlot = true
						}
						chunks[i] = methodNode
					}
					continue
				}

				c.addDiagnostic(stringInterpolationMismatchDiagnostic{
					Actual: cx.Type(),
					Span:   c.sourceSpan(s.Chunks[i].GetLocation()),
				}.build())
				chunks[i] = &StrLiteral{}
			}
			return &TemplateStr{chunks}
		}
	case *parse.Identifier:
		if sym, ok := c.scope.get(s.Name); ok {
			if len(c.pendingAdvice) > 0 {
				c.noteUse(sym, s.GetLocation().Start)
			}
			if sym.callableDeclaration != nil {
				c.noteFunctionValue(sym.Name, s.GetLocation().Start)
			}
			if fn, isFn := sym.Type.(*FunctionDef); isFn && fn.Init {
				c.addInitReference(s.Name, s.GetLocation())
				return nil
			}
			if IsInvalid(sym.Type) {
				// The binding's initializer already failed and was reported;
				// uses of it fail silently (ADR 0074).
				c.recordSymbolUse(s, sym, nil)
				c.failSilently()
				return nil
			}
			valueType, ok := c.functionValueType(s, sym.Type, nil, s.GetLocation())
			if !ok {
				return nil
			}
			if valueType == sym.Type {
				c.recordSymbolUse(s, sym, nil)
				return &Variable{*sym}
			}
			// A specialized generic function reference hovers as its
			// instantiated type (issue #593).
			value := *sym
			value.Type = valueType
			node := &Variable{value}
			c.recordSymbolUse(s, sym, node)
			return node
		}
		c.addDiagnostic(undefinedNameDiagnostic{
			Kind: undefinedVariable,
			Name: s.Name,
			Span: c.sourceSpan(s.GetLocation()),
		}.build())
		return nil
	case *parse.FunctionValueCall:
		{
			callee := c.checkExpr(s.Callee)
			if callee == nil {
				return nil
			}
			return c.checkFunctionValueCall(callee, s.Args, s.TypeArgs, s.GetLocation(), s.Callee.String(), expectedReturn)
		}
	case *parse.FunctionCall:
		{
			if s.Name == "panic" {
				if c.rejectSpreadForFixedCall(s.Args) {
					return nil
				}
				if len(s.TypeArgs) > 0 {
					c.addInvalidFunctionTypeArguments("panic", 0, len(s.TypeArgs), false, s.GetLocation(), "")
					return nil
				}
				if len(s.Args) != 1 {
					c.addArgumentCount("1", len(s.Args), s.GetLocation(), "Incorrect number of arguments: 'panic' requires a message")
					return nil
				}
				message := c.checkExpr(s.Args[0].Value)
				if message == nil {
					return nil
				}

				return &Panic{
					Message: message,
					node:    s,
				}
			}

			// Find the function in the scope
			fnSym, got := c.scope.get(s.Name)
			if !got {
				c.addDiagnostic(undefinedNameDiagnostic{
					Kind: undefinedFunction,
					Name: s.Name,
					Span: c.sourceSpan(s.GetLocation()),
				}.build())
				return nil
			}
			if fnSym.typeDeclaration {
				c.addNonCallable(s.Name, s.GetLocation(), sourceSpanIfPresent(fnSym.declaredAt), nonCallablePrefix)
				return nil
			}
			if fn, ok := fnSym.Type.(*FunctionDef); ok && fn.Init {
				c.addInitReference(s.Name, s.GetLocation())
				return nil
			}
			if IsInvalid(fnSym.Type) {
				// Calling a binding whose initializer already failed: check the
				// arguments for their own errors, then fail silently (ADR 0074).
				for _, arg := range s.Args {
					c.checkExpr(arg.Value)
				}
				c.failSilently()
				return nil
			}

			// Cast to FunctionDef
			var fnDef *FunctionDef
			var ok bool

			// Try different types for the function symbol, including named Go
			// func values, which call through their underlying signature.
			fnDef, ok = functionDefForCallableType(fnSym.Type)
			if !ok {
				c.addNonCallable(s.Name, s.GetLocation(), sourceSpanIfPresent(fnSym.declaredAt), nonCallablePrefix)
				return nil
			}
			declaration := fnSym.callableDeclaration
			call := &FunctionCall{
				Name:        s.Name,
				declaration: declaration,
				signature:   fnDef,
				binding:     fnSym,
				ReturnType:  fnDef.ReturnType,
			}
			c.recordCallAttempt(s, call)

			callTypeArgs := c.resolveCallTypeArgs(s.TypeArgs)

			// Resolve named arguments to positional arguments (for expressions only).
			resolvedExprs, argOrder, tailSpread, ok := c.resolveCallArguments(s.Args, fnDef, s.GetLocation())
			if !ok {
				return nil
			}

			// Check argument count after resolving.
			numOmittedArgs := 0
			if !tailSpread && len(resolvedExprs) < len(fnDef.Parameters) {
				for i := len(resolvedExprs); i < len(fnDef.Parameters); i++ {
					if !callableParameterOmittable(fnDef.Parameters, i) {
						c.addMissingArgument(fnDef.Parameters[i], s.GetLocation())
						return nil
					}
				}
				numOmittedArgs = len(fnDef.Parameters) - len(resolvedExprs)
			} else if !tailSpread && len(resolvedExprs) > len(fnDef.Parameters) && !(len(fnDef.Parameters) > 0 && fnDef.Parameters[len(fnDef.Parameters)-1].Variadic) {
				c.addArgumentCount(fmt.Sprint(len(fnDef.Parameters)), len(resolvedExprs), s.GetLocation(), "")
				resolvedExprs = resolvedExprs[:len(fnDef.Parameters)]
			}

			fnDefCopy, genericScope, setupErr := c.setupFunctionCall(fnDef, callTypeArgs, s.TypeArgs)
			if setupErr != nil {
				c.addGenericFunctionResolutionError(setupErr, s.GetLocation())
				return nil
			}

			// Check and process arguments (handles both generics and mutability).
			if !tailSpread {
				fnDef = expandFunctionDefForRepeatedVariadic(fnDef, len(resolvedExprs))
				fnDefCopy = expandFunctionDefForRepeatedVariadic(fnDefCopy, len(resolvedExprs))
			}
			args, fnToUse := c.checkAndProcessArguments(fnDef, resolvedExprs, fnDefCopy, genericScope, numOmittedArgs, contextualGenericReturn(expectedReturn, callTypeArgs), s.GetLocation(), tailSpread)
			if args == nil {
				return nil
			}

			call.Args = args
			call.ArgOrder = argOrder
			call.TypeArgs = callTypeArgs
			call.TailSpread = tailSpread
			call.signature = fnToUse
			call.ReturnType = fnToUse.ReturnType
			return call
		}
	case *parse.InstanceProperty:
		{
			subj := c.checkExpr(s.Target)
			if subj == nil {
				// panic(fmt.Errorf("Cannot access %s on nil", s.Property))
				return nil
			}

			if foreign, ok := subj.Type().(*ForeignType); ok {
				if !foreign.FieldsLoaded && foreign.LoadFields != nil {
					foreign.Fields, foreign.UnsupportedFields = foreign.LoadFields()
					foreign.FieldsLoaded = true
				}
				if reason := foreign.UnsupportedFields[s.Property.Name]; reason != "" {
					c.addUnsupportedGoEntity("field", fmt.Sprintf("%s.%s", foreign, s.Property.Name), reason, "Unsupported foreign field", s.Property.GetLocation())
					return nil
				}
				if fieldType := foreign.Fields[s.Property.Name]; fieldType != nil {
					return &ForeignFieldAccess{Subject: subj, Target: foreign.Target, Symbol: goSymbolName(foreign.Namespace, s.Property.Name), _type: fieldType}
				}
			}

			propType := subj.Type().get(s.Property.Name)
			foreignPointerReceiver := false
			if propType == nil {
				if foreign, ok := subj.Type().(*ForeignType); ok && !foreign.Pointer {
					pointerForeign := *foreign
					pointerForeign.Pointer = true
					pointerForeign.Methods = foreign.PointerMethods
					pointerForeign.UnsupportedMethods = foreign.UnsupportedPointerMethods
					pointerForeign.MethodsLoaded = pointerForeign.Methods != nil || pointerForeign.UnsupportedMethods != nil
					if pointerSig := pointerForeign.get(s.Property.Name); pointerSig != nil {
						if !c.permitsInteriorMutation(subj) {
							c.addInteriorMutationDiagnostic(subj, referenceReceiverDiagnostic{
								Kind:            referencePointerMethodAccess,
								Receiver:        foreign,
								Method:          s.Property.Name,
								Span:            c.sourceSpan(s.Property.GetLocation()),
								DeclarationSpan: expressionBindingSpan(subj),
							}.build())
							return nil
						}
						propType = pointerSig
						foreignPointerReceiver = true
					} else if reason := pointerForeign.UnsupportedMethods[s.Property.Name]; reason != "" {
						c.addUnsupportedGoEntity("method", fmt.Sprintf("%s.%s", foreign, s.Property.Name), reason, "Unsupported foreign method", s.Property.GetLocation())
						return nil
					}
				}
			}
			if propType == nil {
				if foreign, ok := subj.Type().(*ForeignType); ok {
					if reason := foreign.UnsupportedMethods[s.Property.Name]; reason != "" {
						c.addUnsupportedGoEntity("method", fmt.Sprintf("%s.%s", foreign, s.Property.Name), reason, "Unsupported foreign method", s.Property.GetLocation())
						return nil
					}
				}
				c.addDiagnostic(undefinedMemberDiagnostic{
					Kind:     undefinedField,
					Receiver: subj.Type(),
					Member:   s.Property.Name,
					Span:     c.sourceSpan(s.Property.GetLocation()),
				}.build())
				return nil
			}

			if fnDef, ok := propType.(*FunctionDef); ok {
				if foreign, ok := subj.Type().(*ForeignType); ok {
					if c.rejectsReadOnlyForeignPointerMethod(subj, s.Property.Name, s.Property.GetLocation()) {
						return nil
					}
					pointer := foreign.Pointer || foreignPointerReceiver
					return &ForeignMethodValue{Subject: subj, Target: foreign.Target, Namespace: foreign.Namespace, Qualifier: foreign.Qualifier, Receiver: foreign.Name, Pointer: pointer, Symbol: goSymbolName(foreign.Namespace, s.Property.Name), ForeignResultShape: fnDef.ForeignResultShape, _type: fnDef}
				}
			}

			prop := &InstanceProperty{
				Subject:  subj,
				Property: s.Property.Name,
				_type:    propType,
			}
			c.recordMember(s.Property.GetLocation(), TargetField, subj.Type(), s.Property.Name, prop)

			// Pre-compute which kind of property this is based on the effective
			// subject type. Generic fields retain their TypeVar identity after
			// substitution, so follow its binding before classifying the receiver.
			subjType := deref(subj.Type())
			if ref, ok := subjType.(*MutableRef); ok {
				subjType = deref(ref.Of())
			}
			if _, ok := subjType.(*StructDef); ok {
				prop.Kind = StructSubject
			} else {
				// Native methods are callable but cannot currently be captured as values.
				c.addError(fmt.Sprintf("Cannot access property on type %s", subj.Type()), s.Property.GetLocation())
			}

			return prop
		}
	case *parse.IndexAccess:
		return c.checkIndexRead(s)
	case *parse.InstanceMethod:
		{
			previousDeferredCompleteness := c.deferReceiverTypeCompleteness
			c.deferReceiverTypeCompleteness = true
			subj := c.checkExpr(s.Target)
			c.deferReceiverTypeCompleteness = previousDeferredCompleteness
			if subj == nil {
				return nil
			}

			if subj.Type() == nil {
				panic(fmt.Errorf("Cannot access %+v on nil: %s", subj.(*Variable).sym, s.Target))
			}
			// Complete complementary Result constructors across a receiver's
			// terminal control flow before method lookup needs the joined shape.
			// A direct constructor remains deferred so methods such as `expect`
			// can receive their result context first.
			if builtinResultConstructor(subj) == nil {
				finalizeErasedResultExpression(subj)
			}
			var sig Type
			// A reference-valued subject resolves members through its referent:
			// method calls are observational reads of the receiver expression
			// (ADR 0057).
			memberType := derefMutableRef(subj.Type())
			if c.hasAmbiguousTraitMethod(memberType, s.Method.Name) {
				c.addDiagnostic(ambiguousTraitMethodDiagnostic{
					Receiver: memberType.String(), Method: s.Method.Name, Span: c.sourceSpan(s.Method.GetLocation()),
				}.build())
				return nil
			}
			if structDef, ok := memberType.(*StructDef); ok {
				if method, ok := c.structMethod(structDef, s.Method.Name); ok {
					sig = method
				}
			} else if foreign, ok := subj.Type().(*ForeignType); ok {
				if !foreign.FieldsLoaded && foreign.LoadFields != nil {
					foreign.Fields, foreign.UnsupportedFields = foreign.LoadFields()
					foreign.FieldsLoaded = true
				}
				if fieldType := foreign.Fields[s.Method.Name]; fieldType != nil {
					field := &ForeignFieldAccess{
						Subject: subj,
						Target:  foreign.Target,
						Symbol:  goSymbolName(foreign.Namespace, s.Method.Name),
						_type:   fieldType,
					}
					return c.checkFunctionValueCall(field, s.Method.Args, s.Method.TypeArgs, s.GetLocation(), fmt.Sprintf("%s.%s", memberOwnerName(subj.Type()), s.Method.Name), expectedReturn)
				}
				sig = subj.Type().get(s.Method.Name)
			} else {
				sig = subj.Type().get(s.Method.Name)
			}
			foreignPointerReceiver := false
			if sig == nil {
				if foreign, ok := subj.Type().(*ForeignType); ok {
					if reason := foreign.UnsupportedMethods[s.Method.Name]; reason != "" {
						c.addUnsupportedGoEntity("method", fmt.Sprintf("%s.%s", foreign, s.Method.Name), reason, "Unsupported foreign method", s.Method.GetLocation())
						return nil
					}
					if !foreign.Pointer {
						pointerForeign := *foreign
						pointerForeign.Pointer = true
						pointerForeign.Methods = foreign.PointerMethods
						pointerForeign.UnsupportedMethods = foreign.UnsupportedPointerMethods
						pointerForeign.MethodsLoaded = pointerForeign.Methods != nil || pointerForeign.UnsupportedMethods != nil
						if pointerSig := pointerForeign.get(s.Method.Name); pointerSig != nil {
							if !c.permitsInteriorMutation(subj) {
								c.addInteriorMutationDiagnostic(subj, referenceReceiverDiagnostic{
									Kind:            referencePointerMethodCall,
									Receiver:        foreign,
									Method:          s.Method.Name,
									Span:            c.sourceSpan(s.Method.GetLocation()),
									DeclarationSpan: expressionBindingSpan(subj),
								}.build())
								return nil
							}
							sig = pointerSig
							foreignPointerReceiver = true
						} else if reason := pointerForeign.UnsupportedMethods[s.Method.Name]; reason != "" {
							c.addUnsupportedGoEntity("method", fmt.Sprintf("%s.%s", foreign, s.Method.Name), reason, "Unsupported foreign method", s.Method.GetLocation())
							return nil
						}
					}
				}
			}
			if sig == nil {
				if call, ok := c.checkFunctionFieldCall(subj, s.Method, s.GetLocation(), expectedReturn); ok {
					return call
				}
				if copied, ok := c.checkCopy(subj, s.Method); ok {
					if copied == nil {
						return nil
					}
					return copied
				}
				// A foreign named scalar with no Go method of this name falls back
				// to its underlying primitive's methods (e.g. EventTitle.to_str()).
				// Real Go methods on the named type still win above.
				observedSubj := observeReference(subj)
				if prim := foreignScalarPrimitive(observedSubj.Type()); prim != nil {
					if primSig := prim.get(s.Method.Name); primSig != nil {
						subj = &ForeignScalarConvert{Value: observedSubj, Target: prim}
						sig = primSig
					}
				}
				if sig == nil {
					c.addDiagnostic(undefinedMemberDiagnostic{
						Kind:     undefinedMethod,
						Receiver: subj.Type(),
						Member:   s.Method.Name,
						Span:     c.sourceSpan(s.Method.GetLocation()),
					}.build())
					return nil
				}
			}

			fnDef, ok := sig.(*FunctionDef)
			if !ok {
				c.addNonCallable(fmt.Sprintf("%s.%s", memberOwnerName(subj.Type()), s.Method.Name), s.Method.GetLocation(), nil, nonCallableSuffix)
				return nil
			}
			memberType = derefMutableRef(subj.Type())
			dispatchTrait := c.traitForMethod(memberType, fnDef)
			declaration := fnDef

			if fnDef.Mutates && !c.permitsInteriorMutation(subj) {
				// A mutating method is interior mutation of the receiver: it
				// requires a writable pointer, not merely a writable binding
				// slot (ADRs 0057 and 0073).
				c.addInteriorMutationDiagnostic(subj, referenceReceiverDiagnostic{
					Kind:            referenceArdReceiver,
					SingleOwner:     c.singleOwnerValues(),
					Receiver:        subj.Type(),
					Method:          s.Method.Name,
					Span:            c.sourceSpan(s.Method.GetLocation()),
					DeclarationSpan: expressionBindingSpan(subj),
				}.build())
				return nil
			}

			// Resolve named and positional arguments to match parameters.
			resolvedExprs, argOrder, tailSpread, ok := c.resolveCallArguments(s.Method.Args, fnDef, s.GetLocation())
			if !ok {
				return nil
			}

			// Check argument count and validate omitted arguments.
			numOmittedArgs := 0
			if !tailSpread && len(resolvedExprs) < len(fnDef.Parameters) {
				// Find first non-nullable parameter that's missing
				for i := len(resolvedExprs); i < len(fnDef.Parameters); i++ {
					if !callableParameterOmittable(fnDef.Parameters, i) {
						c.addMissingArgument(fnDef.Parameters[i], s.GetLocation())
						return nil
					}
				}
				numOmittedArgs = len(fnDef.Parameters) - len(resolvedExprs)
			} else if !tailSpread && len(resolvedExprs) > len(fnDef.Parameters) && !(len(fnDef.Parameters) > 0 && fnDef.Parameters[len(fnDef.Parameters)-1].Variadic) {
				c.addArgumentCount(fmt.Sprint(len(fnDef.Parameters)), len(resolvedExprs), s.GetLocation(), "")
				resolvedExprs = resolvedExprs[:len(fnDef.Parameters)]
			}

			// Receiver, explicit, and argument evidence share one call-local scope.
			// A method's signature may reference receiver-owned generics; only
			// explicitly marked method outputs are independently call-owned.
			genericParams := append([]string(nil), callGenericParamsForFunction(fnDef)...)
			var receiverBindings map[string]Type
			// Receiver generics resolve through the referent for reference
			// subjects (ADR 0057).
			if structType, isStruct := derefMutableRef(subj.Type()).(*StructDef); isStruct {
				if originalDef := c.structDefinition(structType); originalDef != nil && originalDef.hasGenerics() {
					genericParams = appendUniqueStrings(genericParams, originalDef.GenericParams...)
					receiverBindings = c.extractGenericBindingsFromSpecializedStruct(originalDef, structType)
				}
			}
			callTypeArgs := c.resolveCallTypeArgs(s.Method.TypeArgs)
			methodGenericParams := c.explicitMethodGenericParams(fnDef, derefMutableRef(subj.Type()))
			fnDefCopy, genericScope, setupErr := c.setupFunctionCallWithBindings(
				fnDef,
				genericParams,
				receiverBindings,
				methodGenericParams,
				callTypeArgs,
				s.Method.TypeArgs,
			)
			if setupErr != nil {
				c.addGenericFunctionResolutionError(setupErr, s.GetLocation())
				return nil
			}
			if genericScope != nil {
				for name := range receiverBindings {
					if _, exists := genericScope.genericOrigins[name]; !exists {
						genericScope.genericOrigins[name] = genericBindingOrigin{Span: c.sourceSpan(s.Target.GetLocation()), Kind: "receiver type"}
					}
				}
			}

			if !tailSpread {
				fnDef = expandFunctionDefForRepeatedVariadic(fnDef, len(resolvedExprs))
				fnDefCopy = expandFunctionDefForRepeatedVariadic(fnDefCopy, len(resolvedExprs))
			}

			if c.rejectsReadOnlyForeignPointerMethod(subj, s.Method.Name, s.Method.GetLocation()) {
				return nil
			}
			// Check and process arguments (handles both generics and mutability)
			args, fnToUse := c.checkAndProcessArguments(fnDef, resolvedExprs, fnDefCopy, genericScope, numOmittedArgs, contextualGenericReturn(expectedReturn, callTypeArgs), s.GetLocation(), tailSpread)
			if args == nil {
				return nil
			}
			// A reference-valued receiver dispatches foreign methods through
			// its referent's Go type (ADR 0057).
			if foreign, ok := derefMutableRef(subj.Type()).(*ForeignType); ok {
				if foreign.MapKey != nil && foreign.MapValue != nil && isMapMethodName(s.Method.Name) {
					node := c.createPrimitiveMethodNode(subj, s.Method.Name, args, fnToUse, callTypeArgs, s.Method.GetLocation())
					return withArgumentOrder(node, argOrder)
				}
				if foreign.Elem != nil && isListMethodName(s.Method.Name) {
					node := c.createPrimitiveMethodNode(subj, s.Method.Name, args, fnToUse, callTypeArgs, s.Method.GetLocation())
					return withArgumentOrder(node, argOrder)
				}
				if _, ok := foreign.Underlying.(*FixedArray); ok && isListMethodName(s.Method.Name) {
					node := c.createPrimitiveMethodNode(subj, s.Method.Name, args, fnToUse, callTypeArgs, s.Method.GetLocation())
					return withArgumentOrder(node, argOrder)
				}
				for _, arg := range s.Method.Args {
					if arg.Name != "" {
						c.addNamedArgumentsUnsupported("Foreign method", arg.GetLocation())
						return nil
					}
				}
				pointer := foreign.Pointer || foreignPointerReceiver
				return &ForeignMethodCall{Subject: subj, Target: foreign.Target, Namespace: foreign.Namespace, Qualifier: foreign.Qualifier, Receiver: foreign.Name, Pointer: pointer, Symbol: goSymbolName(foreign.Namespace, s.Method.Name), ForeignResultShape: fnToUse.ForeignResultShape, Call: &FunctionCall{Name: s.Method.Name, Args: args, TailSpread: tailSpread, signature: fnToUse, ReturnType: fnToUse.ReturnType}}
			}
			// Create function call. Named arguments are stored by parameter
			// index; the call keeps the order they are written in.
			node := c.createPrimitiveMethodNode(subj, s.Method.Name, args, fnToUse, callTypeArgs, s.Method.GetLocation())
			if instance, ok := node.(*InstanceMethod); ok {
				instance.Method.declaration = declaration
				instance.DispatchTrait = dispatchTrait
				trait := dispatchTrait
				if trait == nil {
					trait = instance.TraitType
				}
				if slot, ok := traitMethodSlot(trait, s.Method.Name); ok {
					instance.TraitMethodSlot = slot
					instance.HasTraitMethodSlot = true
				}
			}
			return withArgumentOrder(node, argOrder)
		}
	case *parse.MutRef:
		return c.checkMutRef(s)
	case *parse.Deref:
		return c.checkDeref(s)
	case *parse.UnaryExpression:
		{
			value := observeReference(c.checkExpr(s.Operand))
			if value == nil {
				return nil
			}
			if s.Operator == parse.BitNot {
				return c.checkBitNot(value, s.Operand.GetLocation())
			}
			if s.Operator == parse.Minus {
				if !isSignedArithmeticLike(value.Type()) {
					c.addDiagnostic(invalidUnaryOperatorDiagnostic{Operator: "-", Operand: value.Type(), Span: c.sourceSpan(s.Operand.GetLocation()), LegacyMessage: "Only signed numbers can be negated with '-'"}.build())
					return nil
				}
				return c.foldConstant(&Negation{value}, s.GetLocation())
			}

			if IsNever(value.Type()) {
				value = &NeverCoercion{Value: value, TargetType: Bool}
			}
			if value.Type() != Bool {
				c.addDiagnostic(invalidUnaryOperatorDiagnostic{Operator: "not", Operand: value.Type(), Span: c.sourceSpan(s.Operand.GetLocation()), LegacyMessage: "Only booleans can be negated with 'not'"}.build())
				return nil
			}
			return &Not{value}
		}
	case *parse.BinaryExpression:
		{
			switch s.Operator {
			case parse.BitAnd, parse.BitOr, parse.BitXor:
				return c.checkBitwiseBinary(s)
			case parse.ShiftLeft, parse.ShiftRight:
				return c.checkShift(s)
			case parse.Plus:
				{
					left, right := c.checkScalarOperands(s.Left, s.Right)
					if left == nil || right == nil {
						return nil
					}

					if !validationEqualTypes(left.Type(), right.Type()) {
						c.addInvalidArithmetic("+", left, right, s.Left.GetLocation(), s.Right.GetLocation(), "Cannot add different types", false)
						return nil
					}
					if isArithmeticIntegerLike(left.Type()) {
						return c.foldConstant(&IntAddition{left, right}, s.GetLocation())
					}
					if isArithmeticFloatLike(left.Type()) {
						return &FloatAddition{left, right}
					}
					if left.Type() == Str {
						return &StrAddition{left, right}
					}
					c.addInvalidArithmetic("+", left, right, s.Left.GetLocation(), s.Right.GetLocation(), "The '+' operator can only be used for Int or Float64", true)
					return nil
				}
			case parse.Minus:
				{
					left, right := c.checkScalarOperands(s.Left, s.Right)
					if left == nil || right == nil {
						return nil
					}

					if !validationEqualTypes(left.Type(), right.Type()) {
						c.addInvalidArithmetic("-", left, right, s.Left.GetLocation(), s.Right.GetLocation(), "Cannot subtract different types", false)
						return nil
					}
					if isArithmeticIntegerLike(left.Type()) {
						return c.foldConstant(&IntSubtraction{left, right}, s.GetLocation())
					}
					if isArithmeticFloatLike(left.Type()) {
						return &FloatSubtraction{left, right}
					}
					c.addInvalidArithmetic("-", left, right, s.Left.GetLocation(), s.Right.GetLocation(), "The '-' operator can only be used for Int or Float64", true)
					return nil
				}
			case parse.Multiply:
				{
					left, right := c.checkScalarOperands(s.Left, s.Right)
					if left == nil || right == nil {
						return nil
					}

					if !validationEqualTypes(left.Type(), right.Type()) {
						c.addInvalidArithmetic("*", left, right, s.Left.GetLocation(), s.Right.GetLocation(), "Cannot multiply different types", false)
						return nil
					}
					if isArithmeticIntegerLike(left.Type()) {
						return c.foldConstant(&IntMultiplication{left, right}, s.GetLocation())
					}
					if isArithmeticFloatLike(left.Type()) {
						return &FloatMultiplication{left, right}
					}
					c.addInvalidArithmetic("*", left, right, s.Left.GetLocation(), s.Right.GetLocation(), "The '*' operator can only be used for Int or Float64", true)
					return nil
				}
			case parse.Divide:
				{
					left, right := c.checkScalarOperands(s.Left, s.Right)
					if left == nil || right == nil {
						return nil
					}

					if !validationEqualTypes(left.Type(), right.Type()) {
						c.addInvalidArithmetic("/", left, right, s.Left.GetLocation(), s.Right.GetLocation(), "Cannot divide different types", false)
						return nil
					}
					if isArithmeticIntegerLike(left.Type()) {
						return c.foldConstant(&IntDivision{left, right}, s.GetLocation())
					}
					if isArithmeticFloatLike(left.Type()) {
						return &FloatDivision{left, right}
					}
					c.addInvalidArithmetic("/", left, right, s.Left.GetLocation(), s.Right.GetLocation(), "The '/' operator can only be used for Int or Float64", true)
					return nil
				}
			case parse.Modulo:
				{
					left, right := c.checkScalarOperands(s.Left, s.Right)
					if left == nil || right == nil {
						return nil
					}

					if !validationEqualTypes(left.Type(), right.Type()) {
						c.addInvalidArithmetic("%", left, right, s.Left.GetLocation(), s.Right.GetLocation(), "Cannot modulo different types", false)
						return nil
					}
					if isArithmeticIntegerLike(left.Type()) {
						return c.foldConstant(&IntModulo{left, right}, s.GetLocation())
					}
					c.addInvalidArithmetic("%", left, right, s.Left.GetLocation(), s.Right.GetLocation(), "The '%' operator can only be used for integer scalars", true)
					return nil
				}
			case parse.GreaterThan:
				{
					left, right := c.checkScalarOperands(s.Left, s.Right)
					if left == nil || right == nil {
						return nil
					}
					if c.rejectReferenceRelational(">", left, right, s.Left.GetLocation(), s.Right.GetLocation()) {
						return nil
					}

					// Allow Enum vs Int comparisons
					if c.areTypesComparable(left.Type(), right.Type()) {
						if isRelationalIntegerLike(left.Type()) || c.isEnum(left.Type()) {
							return &IntGreater{left, right}
						}
						if isRelationalFloatLike(left.Type()) {
							return &FloatGreater{left, right}
						}
						if isRelationalStrLike(left.Type()) {
							return &StrGreater{left, right}
						}
					}
					c.addInvalidRelational(">", left, right, s.Left.GetLocation(), s.Right.GetLocation(), "Cannot compare different types")
					return nil
				}
			case parse.GreaterThanOrEqual:
				{
					left, right := c.checkScalarOperands(s.Left, s.Right)
					if left == nil || right == nil {
						return nil
					}
					if c.rejectReferenceRelational(">=", left, right, s.Left.GetLocation(), s.Right.GetLocation()) {
						return nil
					}

					// Allow Enum vs Int comparisons
					if c.areTypesComparable(left.Type(), right.Type()) {
						if isRelationalIntegerLike(left.Type()) || c.isEnum(left.Type()) {
							return &IntGreaterEqual{left, right}
						}
						if isRelationalFloatLike(left.Type()) {
							return &FloatGreaterEqual{left, right}
						}
						if isRelationalStrLike(left.Type()) {
							return &StrGreaterEqual{left, right}
						}
					}
					c.addInvalidRelational(">=", left, right, s.Left.GetLocation(), s.Right.GetLocation(), "Cannot compare different types")
					return nil
				}
			case parse.LessThan:
				{
					left, right := c.checkScalarOperands(s.Left, s.Right)
					if left == nil || right == nil {
						return nil
					}
					if c.rejectReferenceRelational("<", left, right, s.Left.GetLocation(), s.Right.GetLocation()) {
						return nil
					}

					// Allow Enum vs Int comparisons
					if c.areTypesComparable(left.Type(), right.Type()) {
						if isRelationalIntegerLike(left.Type()) || c.isEnum(left.Type()) {
							return &IntLess{left, right}
						}
						if isRelationalFloatLike(left.Type()) {
							return &FloatLess{left, right}
						}
						if isRelationalStrLike(left.Type()) {
							return &StrLess{left, right}
						}
					}
					c.addInvalidRelational("<", left, right, s.Left.GetLocation(), s.Right.GetLocation(), "Cannot compare different types")
					return nil
				}
			case parse.LessThanOrEqual:
				{
					left, right := c.checkScalarOperands(s.Left, s.Right)
					if left == nil || right == nil {
						return nil
					}
					if c.rejectReferenceRelational("<=", left, right, s.Left.GetLocation(), s.Right.GetLocation()) {
						return nil
					}

					// Allow Enum vs Int comparisons
					if c.areTypesComparable(left.Type(), right.Type()) {
						if isRelationalIntegerLike(left.Type()) || c.isEnum(left.Type()) {
							return &IntLessEqual{left, right}
						}
						if isRelationalFloatLike(left.Type()) {
							return &FloatLessEqual{left, right}
						}
						if isRelationalStrLike(left.Type()) {
							return &StrLessEqual{left, right}
						}
					}
					c.addInvalidRelational("<=", left, right, s.Left.GetLocation(), s.Right.GetLocation(), "Cannot compare different types")
					return nil
				}
			case parse.Equal, parse.NotEqual:
				{
					operator := "=="
					if s.Operator == parse.NotEqual {
						operator = "!="
					}

					left, right := c.checkScalarOperands(s.Left, s.Right)
					if left == nil || right == nil {
						return nil
					}

					// Reference equality is not an observational read: when both
					// operands are references of the same referent type, `==` and
					// `!=` compare current pointer identity (ADR 0057).
					if leftRef, ok := equalityReferenceOperand(left); ok {
						if rightRef, ok := equalityReferenceOperand(right); ok {
							if referenceIdentityTypesComparable(leftRef.Type(), rightRef.Type()) {
								if s.Operator == parse.NotEqual {
									return &Inequality{leftRef, rightRef}
								}
								return &Equality{leftRef, rightRef}
							}
							legacy := fmt.Sprintf("Invalid: %s %s %s", leftRef.Type(), operator, rightRef.Type())
							c.addInvalidEquality(operator, leftRef, rightRef, s.Left.GetLocation(), s.Right.GetLocation(), legacy, false)
							return nil
						}
					}

					leftMaybe, leftIsMaybe := left.Type().(*Maybe)
					rightMaybe, rightIsMaybe := right.Type().(*Maybe)
					if leftIsMaybe && rightIsMaybe {
						leftInner := leftMaybe.Of()
						rightInner := rightMaybe.Of()
						leftUnresolved := firstUnresolvedCallTypeVar(leftInner) != nil
						rightUnresolved := firstUnresolvedCallTypeVar(rightInner) != nil
						if leftUnresolved && !rightUnresolved {
							bindInferredTypeVars(leftInner, rightInner)
						} else if rightUnresolved && !leftUnresolved {
							bindInferredTypeVars(rightInner, leftInner)
						}
						leftInner = derefType(leftMaybe.Of())
						rightInner = derefType(rightMaybe.Of())
						if c.rejectUnresolvedCallType(leftInner, s.Left.GetLocation()) || c.rejectUnresolvedCallType(rightInner, s.Right.GetLocation()) {
							return nil
						}
						maybeEqualityCompatible := func(expected Type, actual Type) bool {
							// Equality lowering has no coercion point, so the foreign
							// scalar coercions do not apply here.
							return c.areCompatible(expected, actual) && !foreignScalarNarrows(expected, actual) && !foreignScalarWidens(expected, actual)
						}
						if leftInner != Void && rightInner != Void && !maybeEqualityCompatible(leftInner, rightInner) && !maybeEqualityCompatible(rightInner, leftInner) {
							legacy := fmt.Sprintf("Invalid: %s %s %s", left.Type(), operator, right.Type())
							c.addInvalidEquality(operator, left, right, s.Left.GetLocation(), s.Right.GetLocation(), legacy, false)
							return nil
						}
						// Equality is only supported on nullable primitives. The
						// inner type (the non-Void side when one is `none`) must be a
						// comparable value type.
						inner := leftInner
						if inner == Void {
							inner = rightInner
						}
						if inner != Void && !isComparableValueType(inner) {
							legacy := fmt.Sprintf("Invalid: %s %s %s", left.Type(), operator, right.Type())
							c.addInvalidEquality(operator, left, right, s.Left.GetLocation(), s.Right.GetLocation(), legacy, true)
							return nil
						}
						if inner != Void {
							c.markCurrentComparableRequirement(inner, s.GetLocation())
						}
						if s.Operator == parse.NotEqual {
							return &Inequality{left, right}
						}
						return &Equality{left, right}
					}

					// Allow Enum vs Int and Int vs Enum comparisons
					if !c.areTypesComparable(left.Type(), right.Type()) {
						legacy := fmt.Sprintf("Invalid: %s %s %s", left.Type(), operator, right.Type())
						c.addInvalidEquality(operator, left, right, s.Left.GetLocation(), s.Right.GetLocation(), legacy, false)
						return nil
					}

					if !isComparableValueType(left.Type()) || !isComparableValueType(right.Type()) {
						legacy := fmt.Sprintf("Invalid: %s %s %s", left.Type(), operator, right.Type())
						c.addInvalidEquality(operator, left, right, s.Left.GetLocation(), s.Right.GetLocation(), legacy, true)
						return nil
					}
					c.markCurrentComparableRequirement(left.Type(), s.GetLocation())
					c.markCurrentComparableRequirement(right.Type(), s.GetLocation())
					if s.Operator == parse.NotEqual {
						return &Inequality{left, right}
					}
					return &Equality{left, right}
				}
			case parse.And:
				{
					left, right := c.checkScalarOperands(s.Left, s.Right)
					if left == nil || right == nil {
						return nil
					}

					if IsNever(left.Type()) {
						left = &NeverCoercion{Value: left, TargetType: Bool}
					}
					if IsNever(right.Type()) {
						right = &NeverCoercion{Value: right, TargetType: Bool}
					}
					if left.Type() != Bool || right.Type() != Bool {
						c.addDiagnostic(invalidBooleanOperationDiagnostic{Operator: "and", LeftType: left.Type(), RightType: right.Type(), LeftSpan: c.sourceSpan(s.Left.GetLocation()), RightSpan: c.sourceSpan(s.Right.GetLocation()), LegacyMessage: "The 'and' operator can only be used between Bools"}.build())
						return nil
					}

					return &And{left, right}
				}
			case parse.Or:
				{
					left, right := c.checkScalarOperands(s.Left, s.Right)
					if left == nil || right == nil {
						return nil
					}

					if IsNever(left.Type()) {
						left = &NeverCoercion{Value: left, TargetType: Bool}
					}
					if IsNever(right.Type()) {
						right = &NeverCoercion{Value: right, TargetType: Bool}
					}
					if left.Type() != Bool || right.Type() != Bool {
						c.addDiagnostic(invalidBooleanOperationDiagnostic{Operator: "or", LeftType: left.Type(), RightType: right.Type(), LeftSpan: c.sourceSpan(s.Left.GetLocation()), RightSpan: c.sourceSpan(s.Right.GetLocation()), LegacyMessage: "The 'or' operator can only be used with Boolean values"}.build())
						return nil
					}

					return &Or{left, right}
				}
			default:
				panic(fmt.Errorf("Unexpected operator: %v", s.Operator))
			}
		}

	case *parse.ChainedComparison:
		{
			// Validate that only relative operators are used (not == or !=)
			for _, op := range s.Operators {
				if op == parse.Equal || op == parse.NotEqual {
					c.addDiagnostic(invalidChainedComparisonDiagnostic{Span: c.sourceSpan(s.GetLocation())}.build())
					return nil
				}
			}

			// Transform chained comparison into nested And expressions
			// a op1 b op2 c => (a op1 b) && (b op2 c)
			var result Expression

			// Build the first comparison: operands[0] op operators[0] operands[1]
			firstComparison := c.buildComparison(s.Operands[0], s.Operators[0], s.Operands[1])
			if firstComparison == nil {
				return nil
			}
			result = firstComparison

			// Build remaining comparisons and AND them together
			for i := 1; i < len(s.Operators); i++ {
				nextComparison := c.buildComparison(s.Operands[i], s.Operators[i], s.Operands[i+1])
				if nextComparison == nil {
					return nil
				}

				// AND the previous result with the next comparison
				result = &And{result, nextComparison}
			}

			return result
		}

	// [refactor] a lot of the function call checking can be extracted
	// - validate args and resolve generics
	case *parse.StaticFunction:
		{
			// Built-in statics on primitive types, e.g. Str::from. These
			// take precedence over module/Go-package lookup since `Str` is not a
			// user-defined symbol. (#283)
			if targetIdent, ok := s.Target.(*parse.Identifier); ok && targetIdent.Name == "Str" {
				if c.rejectSpreadForFixedCall(s.Function.Args) {
					return nil
				}
				if expr, handled := c.checkStrStatic(s); handled {
					return expr
				}
			}

			// A number read from text or written as it.
			if targetIdent, ok := s.Target.(*parse.Identifier); ok {
				if scalar := scalarTypeByName(targetIdent.Name); scalar != nil {
					if expr, handled := c.checkNumberText(s, scalar); handled {
						return expr
					}
				}
			}

			// Tiered conversion into a built-in scalar.
			if targetIdent, ok := s.Target.(*parse.Identifier); ok {
				if tier, isConversion := conversionTierByName(s.Function.Name); isConversion {
					if scalar := scalarTypeByName(targetIdent.Name); scalar != nil {
						if c.rejectSpreadForFixedCall(s.Function.Args) {
							return nil
						}
						return c.checkScalarConversion(s, scalar, tier)
					}
				}
			}

			// Handle local functions
			absolutePath := s.Target.String() + "::" + s.Function.Name
			localSym, isLocal := c.scope.get(absolutePath)
			// A static function may be named through a type alias of its
			// owner, here or in another module (issue #607).
			var staticRef staticFunctionRef
			staticResolved := false
			if !isLocal {
				staticRef, staticResolved = c.lookupStaticFunction(s.Target, s.Function.Name)
				if staticResolved && staticRef.module == nil {
					localSym, isLocal = &staticRef.symbol, true
					absolutePath = staticRef.name
				}
			}
			if isLocal {
				sym := localSym
				if c.spans != nil {
					if targetIdent, isIdent := s.Target.(*parse.Identifier); isIdent {
						if typeSym, found := c.scope.get(targetIdent.Name); found && isNominalType(typeSym.Type) {
							c.recordTypeRef(targetIdent.GetLocation(), targetIdent.Name)
						}
					}
				}
				fnDef := sym.Type.(*FunctionDef)
				declaration := sym.callableDeclaration
				callTypeArgs := c.resolveCallTypeArgs(s.Function.TypeArgs)

				// Resolve named and positional arguments to match parameters.
				resolvedExprs, argOrder, tailSpread, ok := c.resolveCallArguments(s.Function.Args, fnDef, s.GetLocation())
				if !ok {
					return nil
				}

				numOmittedArgs := 0
				if !tailSpread && len(resolvedExprs) < len(fnDef.Parameters) {
					for i := len(resolvedExprs); i < len(fnDef.Parameters); i++ {
						if !callableParameterOmittable(fnDef.Parameters, i) {
							c.addMissingArgument(fnDef.Parameters[i], s.GetLocation())
							return nil
						}
					}
					numOmittedArgs = len(fnDef.Parameters) - len(resolvedExprs)
				} else if !tailSpread && len(resolvedExprs) > len(fnDef.Parameters) {
					c.addArgumentCount(fmt.Sprint(len(fnDef.Parameters)), len(resolvedExprs), s.GetLocation(), "")
					resolvedExprs = resolvedExprs[:len(fnDef.Parameters)]
				}

				fnDefCopy, genericScope, setupErr := c.setupStaticFunctionCall(fnDef, staticRef.ownerBindings, callTypeArgs, s.Function.TypeArgs)
				if setupErr != nil {
					c.addGenericFunctionResolutionError(setupErr, s.GetLocation())
					return nil
				}
				args, fnToUse := c.checkAndProcessArguments(fnDef, resolvedExprs, fnDefCopy, genericScope, numOmittedArgs, contextualGenericReturn(expectedReturn, callTypeArgs), s.GetLocation(), tailSpread)
				if args == nil {
					return nil
				}

				return &FunctionCall{
					Name:        absolutePath,
					Args:        args,
					ArgOrder:    argOrder,
					TypeArgs:    callTypeArgs,
					TailSpread:  tailSpread,
					declaration: declaration,
					signature:   fnToUse,
					ReturnType:  fnToUse.ReturnType,
				}
			}

			// find the function in a module or Go package namespace
			modName, name := c.destructurePath(s)
			if mod := c.resolveModule(modName); mod != nil {
				switch mod.Path() {
				case EmbedModulePath:
					if name == "text" || name == "bytes" {
						return c.checkEmbedExactCall(s, name)
					}
					if name == "fs" {
						return c.checkEmbedFSCall(s)
					}
				case MathModulePath:
					if c.rejectSpreadForFixedCall(s.Function.Args) {
						return nil
					}
					if call, ok := c.checkMathCall(s, name); ok {
						return call
					}
				case JSONModulePath:
					if c.rejectSpreadForFixedCall(s.Function.Args) {
						return nil
					}
					if call, ok := c.checkJSONCall(s, name); ok {
						return call
					}
				case "ard/unsafe":
					if c.rejectSpreadForFixedCall(s.Function.Args) {
						return nil
					}
					switch name {
					case "cast":
						return c.checkUnsafeCast(s)
					case "is_nil":
						if c.options.TargetModules != nil {
							// Nil is a state only Go's values have, so a
							// target with modules of its own has no such
							// function.
							c.addDiagnostic(undefinedNameDiagnostic{
								Kind: undefinedFunction,
								Name: modName + "::" + name,
								Span: c.sourceSpan(s.GetLocation()),
							}.build())
							return nil
						}
						return c.checkUnsafeIsNil(s)
					}
				}
			}
			if goPkg := c.program.GoImports[modName]; goPkg != nil {
				// Tiered conversion into a foreign named scalar.
				for _, spelling := range []string{"::from", "::try", "::fit"} {
					typeName, matched := strings.CutSuffix(name, spelling)
					if !matched {
						continue
					}
					named, ok := goPkg.Types[typeName]
					if !ok || !isNumericScalar(foreignScalarPrimitive(named)) {
						continue
					}
					if c.rejectSpreadForFixedCall(s.Function.Args) {
						return nil
					}
					tier, _ := conversionTierByName(strings.TrimPrefix(spelling, "::"))
					return c.checkScalarConversion(s, named, tier)
				}
				fnDef := goPkg.Functions[name]
				var callTypeArgs []Type
				pointerResult := false
				if makeVirtual := goPkg.VirtualGenericFunctions[name]; makeVirtual != nil {
					if len(s.Function.TypeArgs) != 1 {
						qualified := modName + "::" + name
						c.addDiagnostic(invalidGoFunctionTypeArgumentsDiagnostic{
							Name: qualified, Expected: 1, Actual: len(s.Function.TypeArgs), Span: c.sourceSpan(s.GetLocation()),
							LegacyMessage: qualified + " requires one explicit type argument",
						}.build())
						return nil
					}
					callTypeArgs = []Type{c.resolveType(s.Function.TypeArgs[0])}
					fnDef = makeVirtual(callTypeArgs[0])
				} else if goFn := goPkg.Generics[name]; goFn != nil {
					fnDef, callTypeArgs, pointerResult = c.instantiateGoFunctionCall(modName, name, goFn, s)
					if fnDef == nil {
						return nil
					}
				} else if fnDef != nil && len(s.Function.TypeArgs) > 0 {
					qualified := modName + "::" + name
					legacy := fmt.Sprintf("Go function %s is not generic", qualified)
					c.addDiagnostic(invalidGoFunctionTypeArgumentsDiagnostic{
						Name: qualified, Actual: len(s.Function.TypeArgs), Span: c.sourceSpan(declaredTypeLocation(s.Function.TypeArgs[0], s.GetLocation())), LegacyMessage: legacy, NonGeneric: true,
					}.build())
					return nil
				}
				if fnDef == nil {
					// `pkg::T(x)` where T is a foreign named scalar type is an
					// explicit conversion to the named type, e.g. ui::IntentType(s).
					// Once T is known to be such a type, commit to the conversion so
					// a mismatched argument reports a clear error.
					if named, ok := goPkg.Types[name]; ok && len(s.Function.TypeArgs) == 0 {
						if prim := foreignScalarPrimitive(named); prim != nil {
							if c.rejectSpreadForFixedCall(s.Function.Args) {
								return nil
							}
							if len(s.Function.Args) != 1 {
								c.addArgumentCount("1", len(s.Function.Args), s.GetLocation(), "")
								return nil
							}
							arg := c.checkExprAs(s.Function.Args[0].Value, prim)
							if arg == nil {
								return nil
							}
							// Identity conversion is a no-op, matching Go.
							if named.equal(arg.Type()) {
								return arg
							}
							if prim.equal(arg.Type()) {
								return &ForeignScalarConvert{Value: arg, Target: named}
							}
							// Another foreign scalar with the same underlying converts
							// through the primitive, lowering to T(string(x)).
							if foreignScalarNarrows(prim, arg.Type()) {
								return &ForeignScalarConvert{Value: &ForeignScalarConvert{Value: arg, Target: prim}, Target: named}
							}
							c.addTypeMismatch(prim, arg.Type(), s.Function.Args[0].GetLocation())
							return nil
						}
					}
					if reason, ok := goPkg.UnsupportedFunctions[name]; ok {
						c.addUnsupportedImport(goPkg, "function", modName+"::"+name, reason, s.GetLocation())
					} else {
						c.addUnresolvedReference(undefinedGoFunction, fmt.Sprintf("%s::%s", modName, name), s.GetLocation())
					}
					return nil
				}
				for _, arg := range s.Function.Args {
					if arg.Name != "" {
						c.addNamedArgumentsUnsupported("Go function", arg.GetLocation())
						return nil
					}
				}
				resolvedExprs, _, tailSpread, ok := c.resolveCallArguments(s.Function.Args, fnDef, s.GetLocation())
				if !ok {
					return nil
				}
				effectiveFnDef := fnDef
				if !tailSpread {
					effectiveFnDef = expandFunctionDefForRepeatedVariadic(fnDef, len(resolvedExprs))
					if len(resolvedExprs) != len(effectiveFnDef.Parameters) {
						// A trailing Go variadic argument may be omitted.
						omittedVariadic := len(resolvedExprs) == len(fnDef.Parameters)-1 && fnDef.Parameters[len(fnDef.Parameters)-1].Variadic
						if !omittedVariadic {
							c.addArgumentCount(fmt.Sprint(variadicExpectedArgumentCount(fnDef)), len(resolvedExprs), s.GetLocation(), "")
							return nil
						}
					}
				}
				var args []Expression
				if tailSpread {
					args, effectiveFnDef = c.checkAndProcessArguments(fnDef, resolvedExprs, fnDef, nil, 0, nil, s.GetLocation(), true)
					if args == nil {
						return nil
					}
				} else {
					args = make([]Expression, len(resolvedExprs))
					for i, expr := range resolvedExprs {
						parameter := effectiveFnDef.Parameters[i]
						var checkedArg Expression
						if parameter.ForeignABI == ForeignParameterDescriptorValue {
							checkedArg = c.checkDescriptorArgument(expr, parameter)
						} else {
							checkedArg = c.checkExprAsArgument(expr, parameter.Type, parameter)
						}
						if checkedArg == nil {
							return nil
						}
						if effectiveFnDef.Parameters[i].Mutable && !isReferenceValued(checkedArg) {
							// A Go descriptor or pointer boundary accepts only an
							// actual reference (ADR 0057).
							legacyMessage := fmt.Sprintf("Type mismatch: Expected %s, got %s", formatTypeForDisplay(effectiveFnDef.Parameters[i].Type), formatTypeForDisplay(checkedArg.Type()))
							c.addIncorrectArgumentType(legacyMessage, effectiveFnDef.Parameters[i].Type, checkedArg.Type(), expr.GetLocation(), effectiveFnDef.Parameters[i], true)
							return nil
						}
						if converted, ok := c.destinationConversion(effectiveFnDef.Parameters[i].Type, checkedArg); ok {
							checkedArg = converted
						} else if !c.argumentTypesCompatible(parameter.Type, checkedArg.Type(), parameter) {
							legacyMessage := typeMismatch(effectiveFnDef.Parameters[i].Type, checkedArg.Type())
							c.addIncorrectArgumentType(legacyMessage, effectiveFnDef.Parameters[i].Type, checkedArg.Type(), expr.GetLocation(), effectiveFnDef.Parameters[i], false)
							return nil
						}
						c.warnCPointerMismatch(parameter.Type, checkedArg.Type(), expr.GetLocation())
						args[i] = checkedArg
					}
				}
				return &ForeignFunctionCall{Target: "go", Namespace: goPkg.Path, Qualifier: goPkg.TypesName, Symbol: goSymbolName(goPkg.Path, name), TypeArgs: callTypeArgs, PointerResult: pointerResult, ForeignResultShape: effectiveFnDef.ForeignResultShape, Call: &FunctionCall{Name: name, Args: args, TailSpread: tailSpread, signature: effectiveFnDef, ReturnType: effectiveFnDef.ReturnType}}
			}

			var fnDef *FunctionDef
			mod := c.resolveModule(modName)
			if staticResolved {
				mod, name = staticRef.module, staticRef.name
			}
			if mod == nil {
				c.addUnresolvedReference(undefinedModule, modName, s.Target.GetLocation())
				return nil
			}
			if mod.Path() == "builtin/Maybe" && name == "new" {
				if c.rejectSpreadForFixedCall(s.Function.Args) {
					return nil
				}
				return c.checkMaybeNewStatic(s, mod, expectedReturn)
			}

			sym := mod.Get(name)
			if sym.IsZero() {
				targetName := s.Target.String()
				c.addUnresolvedReference(undefinedQualifiedMember, fmt.Sprintf("%s::%s", targetName, s.Function.Name), s.GetLocation())
				return nil
			}
			if sym.typeDeclaration {
				targetName := s.Target.String()
				c.addNonCallable(fmt.Sprintf("%s::%s", targetName, s.Function.Name), s.GetLocation(), nil, nonCallableSuffix)
				return nil
			}

			// Handle declarations, function-typed module globals, and named Go
			// function values through the same callable-type resolution.
			var ok bool
			fnDef, ok = functionDefForCallableType(sym.Type)
			if !ok {
				targetName := s.Target.String()
				c.addNonCallable(fmt.Sprintf("%s::%s", targetName, s.Function.Name), s.GetLocation(), nil, nonCallableSuffix)
				return nil
			}
			declaration := sym.callableDeclaration
			callTypeArgs := c.resolveCallTypeArgs(s.Function.TypeArgs)

			// Resolve named and positional arguments to match parameters.
			resolvedExprs, argOrder, tailSpread, ok := c.resolveCallArguments(s.Function.Args, fnDef, s.GetLocation())
			if !ok {
				return nil
			}

			// Check argument count and validate omitted arguments.
			numOmittedArgs := 0
			if !tailSpread && len(resolvedExprs) < len(fnDef.Parameters) {
				for i := len(resolvedExprs); i < len(fnDef.Parameters); i++ {
					if !callableParameterOmittable(fnDef.Parameters, i) {
						c.addMissingArgument(fnDef.Parameters[i], s.GetLocation())
						return nil
					}
				}
				numOmittedArgs = len(fnDef.Parameters) - len(resolvedExprs)
			} else if !tailSpread && len(resolvedExprs) > len(fnDef.Parameters) && !(len(fnDef.Parameters) > 0 && fnDef.Parameters[len(fnDef.Parameters)-1].Variadic) {
				c.addArgumentCount(fmt.Sprint(len(fnDef.Parameters)), len(resolvedExprs), s.GetLocation(), "")
				resolvedExprs = resolvedExprs[:len(fnDef.Parameters)]
			}

			fnDefCopy, genericScope, setupErr := c.setupStaticFunctionCall(fnDef, staticRef.ownerBindings, callTypeArgs, s.Function.TypeArgs)
			if setupErr != nil {
				c.addGenericFunctionResolutionError(setupErr, s.GetLocation())
				return nil
			}

			if !tailSpread {
				fnDef = expandFunctionDefForRepeatedVariadic(fnDef, len(resolvedExprs))
				fnDefCopy = expandFunctionDefForRepeatedVariadic(fnDefCopy, len(resolvedExprs))
			}
			args, fnToUse := c.checkAndProcessArguments(fnDef, resolvedExprs, fnDefCopy, genericScope, numOmittedArgs, contextualGenericReturn(expectedReturn, callTypeArgs), s.GetLocation(), tailSpread)
			if args == nil {
				return nil
			}

			// Create function call. Keep the source member name so lowering can
			// distinguish real module functions from function-typed module variables.
			callName := name
			call := &FunctionCall{
				Name:        callName,
				Args:        args,
				ArgOrder:    argOrder,
				TypeArgs:    callTypeArgs,
				TailSpread:  tailSpread,
				declaration: declaration,
				signature:   fnToUse,
				ReturnType:  fnToUse.ReturnType,
			}
			c.recordTarget(s, call, SpanTarget{Kind: TargetFunction, Module: mod.Path(), Symbol: name})
			return &ModuleFunctionCall{
				Module: mod.Path(),
				Call:   call,
			}
		}
	case *parse.IfStatement:
		return c.checkIfChain(s, discardThisExpr || c.expectedExpr == Void)
	case *parse.FunctionDeclaration:
		if c.topLevelFunctions[s] {
			return c.checkFunction(s, nil)
		}
		return c.checkLocalFunction(s)
	case *parse.AnonymousFunction:
		{
			parentConstraintFunction := c.currentConstraintFunction()
			// Resolve parameters and return type (no type context for inference)
			params := c.resolveParametersWithContext(s.Parameters, nil)
			returnType := c.resolveReturnTypeWithContext(s.ReturnType, nil)

			// Create function definition
			uniqueName := anonymousFunctionName(s)
			fn := &FunctionDef{
				Name:                    uniqueName,
				CallGenericParams:       []string{},
				Parameters:              params,
				ReturnType:              returnType,
				InferReturnTypeFromBody: s.ReturnType == nil,
				Body:                    nil,
				Location:                s.GetLocation(),
			}

			// Check body
			setup := func() {
				c.scope.expectReturn(returnType)
				for _, param := range params {
					sym := c.scope.add(param.Name, param.Type, false)
					sym.reference = param.Mutable
					sym.borrowedParameter = !param.Own && !param.Mutable
					sym.isParameter = true
					c.recordBinding(param.Loc, sym)
				}
			}
			c.pushAnonymousFunctionGenericContext()
			c.pushConstraintFunction(fn, s.GetLocation())
			previousDeferredWorkDepth := c.deferredWorkDepth
			c.deferredWorkDepth = 0
			var body *Block
			if fn.InferReturnTypeFromBody {
				// Without a return annotation, the closure adopts its body's
				// final expression type (issue #266). The final expression is
				// checked as a value so constructs like match keep their arm
				// consistency validation. Expected-type contexts (combinator
				// generics, Go callbacks, annotated fn types) flow through
				// checkExprAs instead of this path, so the expected type still
				// governs there — a value-producing body keeps discarding for
				// void callbacks.
				body = c.checkBlockWithInferredFinalValue(s.Body, setup, false)
				fn.ReturnType = body.Type()
			} else {
				body = c.checkBlockWithExpected(s.Body, setup, returnType, true)
			}
			c.deferredWorkDepth = previousDeferredWorkDepth
			c.popConstraintFunction()
			c.popFunctionGenericContext()
			c.recordGenericConstraintClosure(parentConstraintFunction, fn, s.GetLocation())

			// Add function to scope after body is checked (for generic resolution support)
			c.scope.add(uniqueName, fn, false)

			// Validate return type
			if !fn.InferReturnTypeFromBody && returnType != Void && !c.areCompatible(returnType, body.Type()) {
				c.addBodyReturnMismatch(s.Body, returnType, body.Type(), s.GetLocation(), s.ReturnType)
				return nil
			}

			if !c.requireNameableGoType(fn, "in an Ard function signature", s.GetLocation()) {
				return nil
			}

			fn.Body = body
			return fn
		}
	case *parse.StaticFunctionDeclaration:
		if !c.topLevelStaticFunctions[s] {
			c.addDiagnostic(staticFunctionNotTopLevelDiagnostic{
				Name: s.Path.String(),
				Span: c.sourceSpan(s.GetLocation()),
			}.build())
			return nil
		}
		if c.spans != nil {
			if target, ok := s.Path.Target.(*parse.Identifier); ok {
				if sym, found := c.scope.get(target.Name); found && isNominalType(sym.Type) {
					c.recordTypeRef(target.GetLocation(), target.Name)
				}
			}
		}
		fn := c.checkFunction(&s.FunctionDeclaration, nil)
		if fn != nil {
			fn.Name = s.Path.String()
			c.scope.addFunctionDeclaration(fn.Name, fn)
		}

		return fn
	case *parse.ListLiteral:
		// checkList returns a typed-nil *ListLiteral on failure; normalize to an
		// interface nil so callers' `== nil` checks hold and never deref it.
		if result := c.checkList(nil, s); result != nil {
			return result
		}
		return nil
	case *parse.MapLiteral:
		if result := c.checkMap(nil, s); result != nil {
			return result
		}
		return nil
	case *parse.TupleLiteral:
		if result := c.checkTuple(nil, s); result != nil {
			return result
		}
		return nil
	case *parse.SelectExpression:
		if len(s.Cases) == 0 {
			c.addEmptyMatch("select", s.BracesLocation)
			return nil
		}
		allowMixedVoid := discardThisExpr || c.expectedExpr == Void
		previousArmDiscard := c.matchArmDiscardContext
		c.matchArmDiscardContext = allowMixedVoid
		defer func() {
			c.matchArmDiscardContext = previousArmDiscard
		}()

		sel := &Select{}
		var resultType Type
		var firstArm parse.Location
		var defaultSpan *SourceSpan

		for _, arm := range s.Cases {
			// Default arm: the head is the `_` identifier.
			if id, ok := arm.Op.(*parse.Identifier); ok && id.Name == "_" {
				if arm.Binding != nil {
					c.addInvalidSelectArm("The default select arm cannot bind a value", arm.Binding.GetLocation(), "the default arm cannot bind a value")
				}
				if defaultSpan != nil {
					c.addDuplicateMatchArm(Error, "Duplicate default (_) arm in select", arm.Op.GetLocation(), defaultSpan)
				} else {
					span := c.sourceSpan(arm.Op.GetLocation())
					defaultSpan = &span
				}
				body := c.checkMatchArmBlock(arm.Body, nil)
				sel.Arms = append(sel.Arms, SelectArm{Kind: SelectArmDefault, Body: body})
				if merged, ok := mergeMatchResultType(c, resultType, body.Type(), arm.Op.GetLocation(), &firstArm, allowMixedVoid); ok {
					resultType = merged
				}
				continue
			}

			op, ok := arm.Op.(*parse.InstanceMethod)
			if !ok {
				c.addInvalidSelectArm("A select arm must be a channel recv() or send() operation", arm.Op.GetLocation(), "expected a channel `recv()` or `send()` operation")
				continue
			}

			channel := c.checkExpr(op.Target)
			if channel == nil {
				continue
			}
			elem, ok := channelElementType(channel.Type())
			if !ok {
				legacy := fmt.Sprintf("A select arm operates on a channel, but got %s", channel.Type().String())
				c.addInvalidSelectArm(legacy, op.Target.GetLocation(), fmt.Sprintf("expected a channel, but found `%s`", channel.Type()))
				continue
			}

			switch op.Method.Name {
			case "recv":
				if !channelCanRecv(channel.Type()) {
					legacy := fmt.Sprintf("recv() is not available on %s", channel.Type().String())
					c.addInvalidSelectArm(legacy, op.GetLocation(), "this channel does not support receiving")
					continue
				}
				if len(op.Method.Args) != 0 {
					c.addInvalidSelectArm("recv() in a select arm takes no arguments", op.GetLocation(), "remove the arguments from this `recv()` operation")
				}
				var binding *Identifier
				if arm.Binding != nil {
					binding = &Identifier{Name: arm.Binding.Name}
				}
				body := c.checkMatchArmBlock(arm.Body, func() {
					if arm.Binding != nil {
						c.scope.add(arm.Binding.Name, &Maybe{elem}, false)
					}
				})
				sel.Arms = append(sel.Arms, SelectArm{Kind: SelectArmRecv, Channel: channel, Binding: binding, ElemType: elem, Body: body})
				if merged, ok := mergeMatchResultType(c, resultType, body.Type(), op.GetLocation(), &firstArm, allowMixedVoid); ok {
					resultType = merged
				}
			case "send":
				if !channelCanSend(channel.Type()) {
					legacy := fmt.Sprintf("send() is not available on %s", channel.Type().String())
					c.addInvalidSelectArm(legacy, op.GetLocation(), "this channel does not support sending")
					continue
				}
				if arm.Binding != nil {
					c.addInvalidSelectArm("A select send arm cannot bind a value", arm.Binding.GetLocation(), "a send arm cannot bind a received value")
				}
				if len(op.Method.Args) != 1 {
					c.addInvalidSelectArm("send() in a select arm takes exactly one argument", op.GetLocation(), "provide exactly one value to send")
					continue
				}
				value := c.checkExprAs(op.Method.Args[0].Value, elem)
				body := c.checkMatchArmBlock(arm.Body, nil)
				sel.Arms = append(sel.Arms, SelectArm{Kind: SelectArmSend, Channel: channel, ElemType: elem, Value: value, Body: body})
				if merged, ok := mergeMatchResultType(c, resultType, body.Type(), op.GetLocation(), &firstArm, allowMixedVoid); ok {
					resultType = merged
				}
			default:
				legacy := fmt.Sprintf("A select arm must use recv() or send(), got %s()", op.Method.Name)
				c.addInvalidSelectArm(legacy, op.GetLocation(), "expected `recv()` or `send()` here")
			}
		}

		sel.ResultType = resultType
		if allowMixedVoid && resultType == Void {
			bodies := make([]*Block, 0, len(sel.Arms))
			for i := range sel.Arms {
				bodies = append(bodies, sel.Arms[i].Body)
			}
			c.resolveStatementBranches(bodies, s.GetLocation(), "Incompatible select branch types")
		}
		return sel

	case *parse.MatchExpression:
		allowMixedVoid := discardThisExpr || c.expectedExpr == Void
		previousArmDiscard := c.matchArmDiscardContext
		c.matchArmDiscardContext = allowMixedVoid
		defer func() {
			c.matchArmDiscardContext = previousArmDiscard
		}()

		// Check the subject. Pattern matching is an observational read, so a
		// reference subject resolves through its referent (ADR 0057). Like try,
		// match permits null-propagating field chains through Ard Maybe values.
		subject := observeReference(c.checkMaybeAccessorChain(s.Subject))
		if subject == nil {
			return nil
		}
		if len(s.Cases) == 0 {
			c.addEmptyMatch("match", s.BracesLocation)
			return nil
		}

		return c.checkPatternMatch(s, subject, allowMixedVoid)
	case *parse.ConditionalMatchExpression:
		if len(s.Cases) == 0 {
			c.addEmptyMatch("match", s.BracesLocation)
			return nil
		}
		allowMixedVoid := discardThisExpr || c.expectedExpr == Void
		previousArmDiscard := c.matchArmDiscardContext
		c.matchArmDiscardContext = allowMixedVoid
		defer func() {
			c.matchArmDiscardContext = previousArmDiscard
		}()
		var cases []ConditionalCase
		var catchAll *Block
		var catchAllSpan *SourceSpan
		var conditionalResultType Type
		var firstArm parse.Location

		for _, matchCase := range s.Cases {
			if matchCase.Condition == nil {
				// This is a catch-all case (_)
				if catchAll != nil {
					c.addDuplicateMatchArm(Error, "Duplicate catch-all case", matchCase.GetLocation(), catchAllSpan)
				} else {
					span := c.sourceSpan(matchCase.GetLocation())
					catchAllSpan = &span
					catchAll = c.checkMatchArmBlock(matchCase.Body, nil)
					var ok bool
					conditionalResultType, ok = mergeMatchResultType(c, conditionalResultType, catchAll.Type(), matchCase.GetLocation(), &firstArm, allowMixedVoid)
					if !ok {
						return nil
					}
				}
			} else {
				// Regular condition case
				if condition := observeReference(c.checkExpr(matchCase.Condition)); condition != nil {
					if IsNever(condition.Type()) {
						condition = &NeverCoercion{Value: condition, TargetType: Bool}
					}
					// Ensure condition is boolean
					if condition.Type() != Bool {
						c.addDiagnostic(nonBooleanMatchConditionDiagnostic{Actual: condition.Type(), Span: c.sourceSpan(matchCase.Condition.GetLocation())}.build())
					}

					body := c.checkMatchArmBlock(matchCase.Body, nil)
					var ok bool
					conditionalResultType, ok = mergeMatchResultType(c, conditionalResultType, body.Type(), matchCase.GetLocation(), &firstArm, allowMixedVoid)
					if !ok {
						return nil
					}

					cases = append(cases, ConditionalCase{
						Condition: condition,
						Body:      body,
					})
				}
			}
		}

		// Require catch-all case for conditional match to guarantee a return value
		if catchAll == nil {
			c.addNonExhaustiveMatch("Conditional match must include a catch-all (_) case", s.GetLocation(), "add a catch-all `_` case")
		}

		if !c.requireNameableGoType(conditionalResultType, "in the result of a match", s.GetLocation()) {
			return nil
		}

		if allowMixedVoid && conditionalResultType == Void {
			bodies := make([]*Block, 0, len(cases)+1)
			for i := range cases {
				bodies = append(bodies, cases[i].Body)
			}
			bodies = append(bodies, catchAll)
			if !c.resolveStatementBranches(bodies, s.GetLocation(), "Incompatible match branch types") {
				return nil
			}
		}
		return &ConditionalMatch{
			Cases:      cases,
			CatchAll:   catchAll,
			ResultType: conditionalResultType,
		}
	case *parse.StaticProperty:
		{
			if id, ok := s.Target.(*parse.Identifier); ok {
				// A static function declared here under this exact name wins over
				// a module or Go package of the same name, as it does for calls.
				if prop, ok := s.Property.(*parse.Identifier); ok {
					if ref, ok := c.localStaticFunction(id.Name, prop.Name); ok {
						return c.staticFunctionValue(s, prop, ref)
					}
				}
				if prop, ok := s.Property.(*parse.Identifier); ok {
					if limit := c.integerLimit(id.Name, prop.Name); limit != nil {
						return limit
					}
				}
				if goPkg := c.program.GoImports[id.Name]; goPkg != nil {
					switch prop := s.Property.(type) {
					case *parse.Identifier:
						if typ := goPkg.Constants[prop.Name]; typ != nil {
							value := &ForeignValue{Target: "go", Namespace: goPkg.Path, Qualifier: goPkg.TypesName, Symbol: goSymbolName(goPkg.Path, prop.Name), ValueType: typ}
							if constant, ok := goPkg.IntConstants[prop.Name]; ok {
								c.recordConstant(value, constant)
							}
							return value
						}
						if typ := goPkg.Variables[prop.Name]; typ != nil {
							return &ForeignValue{Target: "go", Namespace: goPkg.Path, Qualifier: goPkg.TypesName, Symbol: goSymbolName(goPkg.Path, prop.Name), ValueType: typ, Assignable: true}
						}
						// Imported Go functions are first-class values carrying their
						// complete Ard-facing callable type. AIR preserves foreign ABI
						// metadata so targets can synthesize a wrapper only when a
						// parameter projection genuinely requires one.
						if def := goPkg.Functions[prop.Name]; def != nil {
							if isCImportPath(goPkg.Path) {
								def = withoutCTypedPointerParams(def)
							}
							return &ForeignValue{Target: "go", Namespace: goPkg.Path, Qualifier: goPkg.TypesName, Symbol: goSymbolName(goPkg.Path, prop.Name), ValueType: def, ForeignResultShape: def.ForeignResultShape}
						}
						if _, isGeneric := goPkg.Generics[prop.Name]; isGeneric {
							qualified := id.Name + "::" + prop.Name
							legacy := fmt.Sprintf("Generic Go function %s cannot be referenced as a value; wrap it in a closure so its type parameters are fixed", qualified)
							c.addDiagnostic(invalidGoFunctionValueDiagnostic{Name: qualified, Span: c.sourceSpan(prop.GetLocation()), LegacyMessage: legacy, Generic: true}.build())
							return nil
						}
						if reason := goPkg.UnsupportedFunctions[prop.Name]; reason != "" {
							c.addUnsupportedImport(goPkg, "function", id.Name+"::"+prop.Name, reason, prop.GetLocation())
							return nil
						}
						if reason := goPkg.UnsupportedConstants[prop.Name]; reason != "" {
							c.addUnsupportedImport(goPkg, "constant", id.Name+"::"+prop.Name, reason, prop.GetLocation())
							return nil
						}
						if reason := goPkg.UnsupportedVariables[prop.Name]; reason != "" {
							c.addUnsupportedImport(goPkg, "variable", id.Name+"::"+prop.Name, reason, prop.GetLocation())
							return nil
						}
						c.addUnresolvedReference(undefinedQualifiedMember, fmt.Sprintf("%s::%s", id.Name, prop.Name), prop.GetLocation())
						return nil
					case *parse.StructInstance:
						typ := goPkg.Types[prop.Name.Name]
						if record, ok := typ.(*StructDef); ok {
							typeArgs, ok := c.resolveStructTypeArgs(prop)
							if !ok {
								return nil
							}
							instance := c.validateStructInstance(record, prop.Properties, prop.Name.Name, prop.GetLocation(), typeArgs, false)
							if instance == nil {
								return nil
							}
							return instance
						}
						foreign, ok := typ.(*ForeignType)
						if !ok {
							c.addUnresolvedReference(undefinedGoType, fmt.Sprintf("%s::%s", id.Name, prop.Name.Name), prop.Name.GetLocation())
							return nil
						}
						instance := c.validateForeignStructInstance(foreign, prop.TypeArgs, prop.Properties, prop.GetLocation())
						if instance == nil {
							return nil
						}
						return instance
					default:
						panic(fmt.Errorf("unexpected Go static property: %T", s.Property))
					}
				}

				// Check if this is accessing a module
				if mod := c.resolveModule(id.Name); mod != nil {
					if prop, ok := s.Property.(*parse.Identifier); ok && mod.Path() == EmbedModulePath && (prop.Name == "text" || prop.Name == "bytes" || prop.Name == "fs") {
						c.addEmbedDiagnostic(DiagnosticCodeEmbedStaticArgument, "Embed constructors are not function values", "call the constructor directly with a static path", prop.GetLocation())
						return nil
					}
					switch prop := s.Property.(type) {
					case *parse.StructInstance:
						typeArgs, ok := c.resolveStructTypeArgs(prop)
						if !ok {
							return nil
						}
						// Look up the struct symbol directly from the module
						sym := mod.Get(prop.Name.Name)
						if sym.IsZero() {
							c.addUnresolvedReference(undefinedQualifiedMember, fmt.Sprintf("%s::%s", id.Name, prop.Name.Name), prop.Name.GetLocation())
							return nil
						}

						structType, ok := sym.Type.(*StructDef)
						if !ok {
							c.addUnresolvedReference(notAStruct, fmt.Sprintf("%s::%s", id.Name, prop.Name.Name), prop.Name.GetLocation())
							return nil
						}
						contextualTypeArgs := false
						if len(prop.TypeArgs) == 0 {
							if expectedStruct, ok := derefType(c.expectedExpr).(*StructDef); ok {
								expectedDefinition := canonicalStructDefinition(expectedStruct)
								declaredDefinition := canonicalStructDefinition(structType)
								if expectedDefinition.Name == declaredDefinition.Name && expectedDefinition.ModulePath == declaredDefinition.ModulePath {
									typeArgs = expectedStruct.TypeArgs
									contextualTypeArgs = true
								}
							}
						}

						// Use helper function for validation
						instance := c.validateStructInstance(structType, prop.Properties, prop.Name.Name, prop.GetLocation(), typeArgs, contextualTypeArgs)
						if instance == nil {
							return nil
						}

						// Pre-compute field types for the module instance
						fieldTypes := make(map[string]Type)
						maps.Copy(fieldTypes, structType.Fields)

						return &ModuleStructInstance{
							Module:     mod.Path(),
							Property:   instance,
							FieldTypes: fieldTypes,
							StructType: instance._type,
						}
					case *parse.Identifier:
						sym := mod.Get(prop.Name)
						if sym.IsZero() {
							c.addUnresolvedReference(undefinedQualifiedMember, fmt.Sprintf("%s::%s", id.Name, prop.Name), prop.GetLocation())
							return nil
						}
						if sym.typeDeclaration {
							c.addExpectedValue(fmt.Sprintf("%s::%s", id.Name, prop.Name), prop.GetLocation())
							return nil
						}
						valueType, ok := c.functionValueType(s, sym.Type, nil, prop.GetLocation())
						if !ok {
							return nil
						}
						value := sym
						value.Type = valueType
						node := &ModuleSymbol{Module: mod.Path(), Symbol: value}
						c.recordTarget(prop, node, SpanTarget{Kind: TargetValue, Module: mod.Path(), Symbol: prop.Name})
						return node
					default:
						panic(fmt.Errorf("unexpected module static property: %T", s.Property))
					}
				}

				// Handle local enum variants or static functions (not from modules)
				sym, ok := c.scope.get(id.Name)
				if !ok {
					c.addUnresolvedReference(undefinedStaticRoot, id.Name, id.GetLocation())
					return nil
				}

				// A static function (e.g., Fixture::from_api_entry), possibly
				// named through a type alias, is a function value.
				if propIdent, ok := s.Property.(*parse.Identifier); ok {
					if ref, ok := c.lookupStaticFunction(id, propIdent.Name); ok {
						return c.staticFunctionValue(s, propIdent, ref)
					}
				}

				// Only declarations in the type namespace can own enum variants.
				// An enum-valued binding is still a runtime value, not a namespace.
				if !sym.typeDeclaration {
					c.addUnresolvedReference(invalidStaticMember, fmt.Sprintf("%s::%s", sym.Name, s.Property), id.GetLocation())
					return nil
				}

				// Check if it's an enum variant
				enum, ok := sym.Type.(*Enum)
				if !ok {
					c.addUnresolvedReference(invalidStaticMember, fmt.Sprintf("%s::%s", sym.Name, s.Property), id.GetLocation())
					return nil
				}

				return c.resolveEnumVariant(enum, s.Property.(*parse.Identifier), id.GetLocation())
			}
			// Handle nested static properties like types::Command::help. The
			// intermediate path is a static owner, not a runtime value.
			if target, ok := s.Target.(*parse.StaticProperty); ok {
				owner, resolved := c.resolveStaticOwner(target)
				if !resolved {
					return nil
				}
				// A static function declared in another module, such as
				// feature::Box::wrap, is a function value (issue #607).
				if propIdent, ok := s.Property.(*parse.Identifier); ok && owner.typeDeclaration {
					if ref, ok := c.lookupStaticFunction(target, propIdent.Name); ok {
						return c.staticFunctionValue(s, propIdent, ref)
					}
				}
				if enum, ok := owner.typ.(*Enum); ok && owner.typeDeclaration {
					return c.resolveEnumVariant(enum, s.Property.(*parse.Identifier), s.Property.GetLocation())
				}

				c.addUnresolvedReference(invalidStaticMember, fmt.Sprintf("%s::%s", s.Target, s.Property), s.Property.GetLocation())
				return nil
			}
			panic(fmt.Errorf("Unexpected static property target: %T", s.Target))
		}
	case *parse.StructInstance:
		typeArgs, argsOk := c.resolveStructTypeArgs(s)
		if !argsOk {
			return nil
		}
		name := s.Name.Name
		sym, ok := c.scope.get(name)
		if !ok {
			c.addUnresolvedReference(undefinedStructType, name, s.GetLocation())
			return nil
		}

		structType, ok := sym.Type.(*StructDef)
		if !ok {
			c.addUnresolvedReference(notAStruct, name, s.GetLocation())
			return nil
		}
		if !strings.Contains(name, "::") {
			c.recordTypeRef(s.Name.GetLocation(), name)
		}
		contextualTypeArgs := false
		if len(s.TypeArgs) == 0 {
			if expectedStruct, ok := derefType(c.expectedExpr).(*StructDef); ok {
				expectedDefinition := canonicalStructDefinition(expectedStruct)
				declaredDefinition := canonicalStructDefinition(structType)
				if expectedDefinition.Name == declaredDefinition.Name && expectedDefinition.ModulePath == declaredDefinition.ModulePath {
					typeArgs = expectedStruct.TypeArgs
					contextualTypeArgs = true
				}
			}
		}

		// Use helper function for validation
		instance := c.validateStructInstance(structType, s.Properties, name, s.GetLocation(), typeArgs, contextualTypeArgs)
		if instance == nil {
			return nil
		}
		return instance
	case *parse.Try:
		{
			if c.deferredWorkDepth > 0 {
				c.addDiagnostic(invalidTryDiagnostic{LegacyMessage: "try is not allowed inside deferred work; handle the Result or Maybe explicitly", Span: c.sourceSpan(s.GetLocation()), Label: "`try` cannot propagate out of deferred work"}.build())
				return nil
			}
			// A final try expression can pass its success type into an otherwise
			// underconstrained Result/Maybe constructor operand.
			var expr Expression
			contextualOperand := false
			tryValueContext := expectedReturn
			if tryValueContext == nil && discardThisExpr {
				tryValueContext = Void
			}
			if constructor, ok := s.Expression.(*parse.StaticFunction); ok {
				switch constructor.Target.String() {
				case "Result":
					resultReturn, returnsResult := c.scope.getReturnType().(*Result)
					if tryValueContext != nil || returnsResult {
						valueContext := tryValueContext
						if valueContext == nil {
							valueContext = &TypeVar{name: "TryValue", provisional: true}
						}
						errorContext := Type(&TypeVar{name: "TryError", provisional: true})
						if returnsResult {
							errorContext = resultReturn.Err()
						}
						contextualOperand = true
						expr = c.checkExprAs(s.Expression, MakeResult(valueContext, errorContext))
					}
				case "Maybe":
					_, returnsMaybe := c.scope.getReturnType().(*Maybe)
					if tryValueContext != nil || returnsMaybe {
						valueContext := tryValueContext
						if valueContext == nil {
							valueContext = &TypeVar{name: "TryValue", provisional: true}
						}
						contextualOperand = true
						expr = c.checkExprAs(s.Expression, MakeMaybe(valueContext))
					}
				}
			}
			if expr == nil && !contextualOperand {
				// Field chains under try propagate an absent Maybe at any level.
				expr = c.checkMaybeAccessorChain(s.Expression)
			}
			if expr == nil {
				return nil
			}

			if c.scope.getReturnType() == nil {
				c.addDiagnostic(invalidTryDiagnostic{LegacyMessage: "The `try` keyword can only be used in a function body", Span: c.sourceSpan(s.GetLocation()), Label: "`try` requires an enclosing function return context"}.build())
				return nil
			}

			switch _type := expr.Type().(type) {
			case *Result:
				// Handle catch clause if present
				if s.CatchVar != nil && s.CatchBlock != nil {
					returnType := c.scope.getReturnType()
					block := c.checkBlockWithExpected(s.CatchBlock, func() {
						c.recordBinding(s.CatchVar.GetLocation(), c.scope.add(s.CatchVar.Name, _type.err, false))
					}, returnType, false)
					blockType := block.Type()
					catchLocation := bodyResultLocation(s.CatchBlock, s.GetLocation())

					// Validate catch block type compatibility
					// If both are Results, only error types need to match (value types can differ, including generic $Val)
					var typeOk bool
					if fnReturnResult, ok := returnType.(*Result); ok {
						if blockResultType, ok := blockType.(*Result); ok {
							typeOk = validationEqualTypes(fnReturnResult.err, blockResultType.err)
							if !typeOk {
								legacyMessage := fmt.Sprintf("Error type mismatch: Expected %s, got %s", fnReturnResult.err.String(), blockResultType.err.String())
								c.addTypeMismatchWithLegacy(fnReturnResult.err, blockResultType.err, legacyMessage, catchLocation)
							}
						} else {
							// Catch block returns non-Result but function expects Result
							typeOk = false
							c.addTypeMismatch(returnType, blockType, catchLocation)
						}
					} else {
						// Function return type is not a Result
						typeOk = c.areCompatible(returnType, blockType)
						if !typeOk {
							c.addTypeMismatch(returnType, blockType, catchLocation)
						}
					}

					// With catch clause, try returns the unwrapped value type on success
					// On error, it early returns with the catch block result
					return &TryOp{
						expr:       expr,
						ok:         _type.val, // Returns unwrapped value for continued execution
						OkType:     _type.val,
						ErrType:    _type.err,
						CatchBlock: block,
						CatchVar:   s.CatchVar.Name,
						Kind:       TryResult,
					}
				} else {
					// No catch clause: function must return a compatible Result type
					fnReturnResult, ok := c.scope.getReturnType().(*Result)
					if !ok {
						c.addDiagnostic(invalidTryDiagnostic{LegacyMessage: "try without catch clause requires function to return a Result type", Span: c.sourceSpan(s.GetLocation()), Label: "uncaught Result errors require the function to return a Result"}.build())
						// Return a try op with the unwrapped type to avoid cascading errors
						return &TryOp{
							expr:    expr,
							ok:      _type.val,
							OkType:  _type.val,
							ErrType: _type.err,
							Kind:    TryResult,
						}
					}

					// Error types must match for direct propagation
					if !validationEqualTypes(_type.err, fnReturnResult.err) {
						legacyMessage := fmt.Sprintf("Error type mismatch: Expected %s, got %s", fnReturnResult.err.String(), _type.err.String())
						c.addTypeMismatchWithLegacy(fnReturnResult.err, _type.err, legacyMessage, s.Expression.GetLocation())
						// Return a try op with the unwrapped type to avoid cascading errors
						return &TryOp{
							expr:    expr,
							ok:      _type.val,
							OkType:  _type.val,
							ErrType: _type.err,
							Kind:    TryResult,
						}
					}

					// Success: returns the unwrapped value
					// Error: early returns the error wrapped in the function's Result type
					return &TryOp{
						expr:    expr,
						ok:      _type.val,
						OkType:  _type.val,
						ErrType: _type.err,
						Kind:    TryResult,
					}
				}
			case *Maybe:
				// Handle catch clause if present
				if s.CatchVar != nil && s.CatchBlock != nil {
					returnType := c.scope.getReturnType()
					block := c.checkBlockWithExpected(s.CatchBlock, nil, returnType, false)
					blockType := block.Type()
					catchLocation := bodyResultLocation(s.CatchBlock, s.GetLocation())

					// Validate catch block type compatibility
					// For Maybe catch blocks, inner types must match (or both have unresolved generics)
					var typeOk bool
					if fnReturnMaybe, ok := returnType.(*Maybe); ok {
						if blockMaybeType, ok := blockType.(*Maybe); ok {
							// Both are Maybe types - inner types should match
							typeOk = validationEqualTypes(fnReturnMaybe.of, blockMaybeType.of)
							if !typeOk {
								c.addTypeMismatch(returnType, blockType, catchLocation)
							}
						} else {
							typeOk = false
							c.addTypeMismatch(returnType, blockType, catchLocation)
						}
					} else {
						// Function return type is not a Maybe
						typeOk = c.areCompatible(returnType, blockType)
						if !typeOk {
							c.addTypeMismatch(returnType, blockType, catchLocation)
						}
					}

					// With catch clause, try returns the unwrapped value type on success
					// On none, it early returns with the catch block result
					return &TryOp{
						expr:       expr,
						ok:         _type.of, // Returns unwrapped value for continued execution
						OkType:     _type.of,
						CatchBlock: block,
						CatchVar:   "", // No variable binding for Maybe catch
						Kind:       TryMaybe,
					}
				} else {
					// No catch clause: function must return a compatible Maybe type
					fnReturnMaybe, ok := c.scope.getReturnType().(*Maybe)
					if !ok {
						c.addDiagnostic(invalidTryDiagnostic{LegacyMessage: "try without catch clause on Maybe requires function to return a Maybe type", Span: c.sourceSpan(s.GetLocation()), Label: "uncaught absence requires the function to return a Maybe"}.build())
						// Return a try op with the unwrapped type to avoid cascading errors
						return &TryOp{
							expr:   expr,
							ok:     _type.of,
							OkType: _type.of,
							Kind:   TryMaybe,
						}
					}

					// When try fails on Maybe, it early returns none wrapped in the function's Maybe type
					// The inner types don't need to match since we're not directly returning the unwrapped value
					// The unwrapped value (on success) can be any type and will be used in subsequent computations
					_ = fnReturnMaybe // We just need to verify the function returns a Maybe type

					// Success: returns the unwrapped value
					// None: early returns none wrapped in the function's Maybe type
					return &TryOp{
						expr:   expr,
						ok:     _type.of,
						OkType: _type.of,
						Kind:   TryMaybe,
					}
				}
			default:
				legacy := "try can only be used on Result or Maybe types, got: " + expr.Type().String()
				c.addDiagnostic(invalidTryDiagnostic{LegacyMessage: legacy, Span: c.sourceSpan(s.Expression.GetLocation()), Label: fmt.Sprintf("this expression has type `%s`, not Result or Maybe", expr.Type())}.build())
				// Return a try op with the expr type to avoid cascading errors
				return &TryOp{
					expr:    expr,
					ok:      expr.Type(),
					OkType:  expr.Type(),
					ErrType: Void,
					Kind:    TryResult, // Default to Result, though this is an error path
				}
			}
		}
	case *parse.RangeExpression:
		c.addDiagnostic(rangeValueDiagnostic{
			Span:          c.sourceSpan(s.GetLocation()),
			LegacyMessage: "Range expressions are not values",
		}.build())
		return &VoidLiteral{}
	case *parse.UnsafeBlock:
		{
			if parseStatementsContainBreak(s.Statements) {
				c.addDiagnostic(invalidBreakDiagnostic{Span: c.sourceSpan(s.GetLocation()), LegacyMessage: "break is not allowed inside unsafe blocks", Unsafe: true}.build())
			}
			var expectedValue Type
			if expectedResult, ok := c.expectedExpr.(*Result); ok {
				expectedValue = expectedResult.val
			}
			unsafeReturnType := MakeResult(&TypeVar{name: "Unsafe", provisional: true}, Str)
			var block *Block
			if expectedValue != nil {
				block = c.checkBlockWithExpected(s.Statements, func() {
					c.scope.expectReturn(unsafeReturnType)
					c.scope.inUnsafe = true
				}, expectedValue, false)
			} else {
				block = c.checkBlockWithInferredFinalValue(s.Statements, func() {
					c.scope.expectReturn(unsafeReturnType)
					c.scope.inUnsafe = true
				}, discardThisExpr || c.expectedExpr == Void)
			}
			valueType := block.Type()
			resultType := MakeResult(valueType, Str)
			c.validateUnsafeCatchResults(block, resultType, s.GetLocation())
			return &UnsafeBlock{Body: block, ValueType: valueType, ResultType: resultType}
		}
	case *parse.BlockExpression:
		{
			block := c.checkBlockWithInferredFinalValue(s.Statements, nil, discardThisExpr || c.expectedExpr == Void)
			return block
		}
	default:
		panic(fmt.Errorf("Unexpected expression: %s", reflect.TypeOf(s)))
	}
}

func (c *Checker) parseRuneLiteralValue(literal *parse.RuneLiteral) (rune, bool) {
	runes := []rune(literal.Value)
	if len(runes) != 1 || !utf8.ValidRune(runes[0]) {
		c.addDiagnostic(invalidLiteralDiagnostic{LegacyMessage: "Rune literal must contain exactly one Unicode scalar value", Span: c.sourceSpan(literal.GetLocation()), Label: "expected exactly one Unicode scalar value"}.build())
		return 0, false
	}
	return runes[0], true
}

// extractIntFromPattern extracts an integer value from a pattern that can be either
// a NumLiteral or a UnaryExpression with minus operator applied to a NumLiteral
func (c *Checker) extractIntFromPattern(expr parse.Expression) (int, error) {
	switch e := expr.(type) {
	case *parse.NumLiteral:
		return strconv.Atoi(e.Value)
	case *parse.UnaryExpression:
		if e.Operator == parse.Minus {
			if literal, ok := e.Operand.(*parse.NumLiteral); ok {
				value, err := strconv.Atoi(literal.Value)
				if err != nil {
					return 0, err
				}
				return -value, nil
			}
		}
		return 0, fmt.Errorf("unsupported unary expression in pattern")
	default:
		return 0, fmt.Errorf("pattern must be an integer literal or negative integer")
	}
}

// isEnum checks if a type is an Enum
func (c *Checker) isEnum(t Type) bool {
	_, ok := t.(*Enum)
	return ok
}

// areTypesComparable checks if two types can be compared together
// This allows Enum vs Int and Int vs Enum comparisons
func (c *Checker) areTypesComparable(left, right Type) bool {
	// Same type is always comparable
	if validationEqualTypes(left, right) {
		return true
	}
	// Allow Enum vs Int comparisons
	leftIsEnum := c.isEnum(left)
	rightIsEnum := c.isEnum(right)

	if (leftIsEnum && right == Int) || (left == Int && rightIsEnum) {
		return true
	}

	return false
}

type inferredTypeBindingVisit struct {
	expected *StructDef
	actual   *StructDef
}

// use this when we know what the expr's Type should be
func bindInferredTypeVars(expected Type, actual Type) {
	bindInferredTypeVarsSeen(expected, actual, map[inferredTypeBindingVisit]struct{}{})
}

func bindInferredTypeVarsSeen(expected Type, actual Type, seen map[inferredTypeBindingVisit]struct{}) {
	// An already reported failure provides no evidence for inference
	// (ADR 0074).
	if expected == nil || actual == nil || IsInvalid(expected) || IsInvalid(actual) {
		return
	}

	// Resolve only the current node. Deep dereferencing can rebuild a recursive
	// struct graph after one of its type variables is bound, defeating the
	// stable struct-pair identities used below to stop cycles.
	expected = deref(expected)
	actual = deref(actual)

	switch exp := expected.(type) {
	case *TypeVar:
		if exp.actual == nil {
			if typeContainsTypeVar(actual, exp) {
				return
			}
			exp.actual = actual
			exp.bound = true
			return
		}
		bindInferredTypeVarsSeen(exp.actual, actual, seen)
	case *Maybe:
		if act, ok := actual.(*Maybe); ok {
			bindInferredTypeVarsSeen(exp.Of(), act.Of(), seen)
		}
	case *Result:
		if act, ok := actual.(*Result); ok {
			bindInferredTypeVarsSeen(exp.Val(), act.Val(), seen)
			bindInferredTypeVarsSeen(exp.Err(), act.Err(), seen)
		}
	case *Tuple:
		if act, ok := actual.(*Tuple); ok && len(exp.elements) == len(act.elements) {
			for i := range exp.elements {
				bindInferredTypeVarsSeen(exp.elements[i], act.elements[i], seen)
			}
		}
	case *List:
		if act, ok := actual.(*List); ok {
			bindInferredTypeVarsSeen(exp.Of(), act.Of(), seen)
		}
	case *Slice:
		if act, ok := actual.(*Slice); ok {
			bindInferredTypeVarsSeen(exp.Of(), act.Of(), seen)
		}
	case *Chan:
		if act, ok := actual.(*Chan); ok {
			bindInferredTypeVarsSeen(exp.Of(), act.Of(), seen)
		}
	case *Receiver:
		if act, ok := actual.(*Receiver); ok {
			bindInferredTypeVarsSeen(exp.Of(), act.Of(), seen)
		}
	case *Sender:
		if act, ok := actual.(*Sender); ok {
			bindInferredTypeVarsSeen(exp.Of(), act.Of(), seen)
		}
	case *Map:
		if act, ok := actual.(*Map); ok {
			bindInferredTypeVarsSeen(exp.Key(), act.Key(), seen)
			bindInferredTypeVarsSeen(exp.Value(), act.Value(), seen)
		}
	case *StructDef:
		if act, ok := actual.(*StructDef); ok && exp.Name == act.Name && !namedTypeOwnersDiffer(exp.ModulePath, act.ModulePath) {
			limit := len(exp.TypeArgs)
			if len(act.TypeArgs) < limit {
				limit = len(act.TypeArgs)
			}
			for i := 0; i < limit; i++ {
				bindInferredTypeVarsSeen(exp.TypeArgs[i], act.TypeArgs[i], seen)
			}

			visit := inferredTypeBindingVisit{
				expected: canonicalStructDefinition(exp),
				actual:   canonicalStructDefinition(act),
			}
			if _, ok := seen[visit]; ok {
				return
			}
			seen[visit] = struct{}{}
			for fieldName, expectedField := range exp.Fields {
				if actualField, ok := act.Fields[fieldName]; ok {
					bindInferredTypeVarsSeen(expectedField, actualField, seen)
				}
			}
		}
	case *FunctionDef:
		if act, ok := actual.(*FunctionDef); ok {
			limit := len(exp.Parameters)
			if len(act.Parameters) < limit {
				limit = len(act.Parameters)
			}
			for i := 0; i < limit; i++ {
				bindInferredTypeVarsSeen(exp.Parameters[i].Type, act.Parameters[i].Type, seen)
			}
			bindInferredTypeVarsSeen(exp.ReturnType, act.ReturnType, seen)
		}
	}
}

func (c *Checker) checkNumericLiteralAs(expr parse.Expression, expected Type) Expression {
	if unary, ok := expr.(*parse.UnaryExpression); ok && unary.Operator == parse.Minus {
		if num, ok := unary.Operand.(*parse.NumLiteral); ok {
			return c.checkSignedNumericLiteralAs(num, expected, true, unary.GetLocation())
		}
	}
	num, ok := expr.(*parse.NumLiteral)
	if !ok || expected == nil {
		return nil
	}
	return c.checkSignedNumericLiteralAs(num, expected, false, num.GetLocation())
}

func (c *Checker) checkSignedNumericLiteralAs(num *parse.NumLiteral, expected Type, negative bool, literalLocation parse.Location) Expression {
	literalType := expected
	if foreign, ok := expected.(*ForeignType); ok {
		literalType = foreign.Underlying
	}
	if expected == nil || (!isIntegerScalar(literalType) && literalType != Float32 && literalType != Float64) {
		return nil
	}
	literalText := num.Value
	if negative {
		literalText = "-" + literalText
	}
	if strings.Contains(num.Value, ".") {
		clean := strings.ReplaceAll(literalText, "_", "")
		value, err := strconv.ParseFloat(clean, 64)
		if err != nil {
			legacy := fmt.Sprintf("Invalid float: %s", num.Value)
			c.addDiagnostic(invalidLiteralDiagnostic{LegacyMessage: legacy, Span: c.sourceSpan(literalLocation), Label: "this is not a valid floating-point literal"}.build())
			return nil
		}
		if literalType == Float64 {
			if expected != literalType {
				return &TypedFloatLiteral{Value: value, Text: clean, Typed: expected}
			}
			return &FloatLiteral{Value: value}
		}
		if literalType == Float32 {
			float32Value, err := strconv.ParseFloat(clean, 32)
			if err != nil {
				legacy := fmt.Sprintf("Float literal %s overflows Float32", num.Value)
				c.addDiagnostic(numericLiteralOverflowDiagnostic{LegacyMessage: legacy, Span: c.sourceSpan(literalLocation), Target: expected}.build())
				return &TypedFloatLiteral{Value: float32Value, Text: clean, Typed: expected}
			}
			return &TypedFloatLiteral{Value: float32Value, Text: clean, Typed: expected}
		}
		return nil
	}
	clean := strings.ReplaceAll(literalText, "_", "")
	if isUnsignedScalar(literalType) {
		value := new(big.Int)
		if _, ok := value.SetString(clean, 0); !ok || value.Sign() < 0 || !c.uintLiteralFitsType(value, literalType) {
			legacy := fmt.Sprintf("Integer literal %s overflows %s", literalText, expected)
			c.addDiagnostic(numericLiteralOverflowDiagnostic{LegacyMessage: legacy, Span: c.sourceSpan(literalLocation), Target: expected}.build())
		}
		return &TypedIntLiteral{Value: int(value.Int64()), Text: clean, Typed: expected}
	}
	if literalType == Float32 || literalType == Float64 {
		return nil
	}
	value64, err := strconv.ParseInt(clean, 0, 64)
	if err != nil {
		legacy := fmt.Sprintf("Invalid int: %s", literalText)
		c.addDiagnostic(invalidLiteralDiagnostic{LegacyMessage: legacy, Span: c.sourceSpan(literalLocation), Label: "this is not a valid integer literal"}.build())
		return nil
	}
	if !c.intLiteralFitsType(value64, literalType) {
		legacy := fmt.Sprintf("Integer literal %s overflows %s", literalText, expected)
		c.addDiagnostic(numericLiteralOverflowDiagnostic{LegacyMessage: legacy, Span: c.sourceSpan(literalLocation), Target: expected}.build())
		if isIntegerScalar(literalType) {
			return &TypedIntLiteral{Value: int(value64), Text: clean, Typed: expected}
		}
		return nil
	}
	if expected == Int {
		return &IntLiteral{Value: int(value64)}
	}
	if isIntegerScalar(literalType) {
		return &TypedIntLiteral{Value: int(value64), Text: clean, Typed: expected}
	}
	return nil
}

// foreignScalarNarrows reports whether actual is a foreign named scalar that
// satisfies expected only through the narrowing coercion to its underlying
// primitive. The coercion produces a converted value, not the original place,
// so mutable parameters and equality contexts must reject it.
func foreignScalarNarrows(expected Type, actual Type) bool {
	foreign, ok := actual.(*ForeignType)
	return ok && !foreign.Pointer && foreign.Underlying != nil && isPrimitiveScalar(expected) && foreign.Underlying.equal(expected)
}

// foreignScalarWidens reports whether actual is a primitive that satisfies
// expected only through the widening coercion into a foreign named scalar
// type (e.g. Str -> ui::IntentType). Restricted to Str and Bool underlyings,
// where the Go conversion is total; numeric widenings could truncate and stay
// explicit. Like narrowing, the coercion produces a converted value, so
// mutable places and identity contexts must reject it.
func foreignScalarWidens(expected Type, actual Type) bool {
	foreign, ok := expected.(*ForeignType)
	if !ok || foreign.Pointer || foreign.Interface || foreign.Struct || foreign.Underlying == nil {
		return false
	}
	if !foreign.Underlying.equal(Str) && !foreign.Underlying.equal(Bool) {
		return false
	}
	return foreign.Underlying.equal(actual)
}

// ValidForeignScalarConversion reports whether a ForeignScalarConvert between
// the two types is a supported foreign-scalar coercion in either direction.
// The AIR lowering asserts this so future widening of the checker-side gates
// cannot silently emit an unchecked Go conversion.
func ValidForeignScalarConversion(from, to Type) bool {
	if isUnsafePointerLike(from) && isUnsafePointerLike(to) {
		return true
	}
	if prim := foreignScalarPrimitive(from); prim != nil && prim.equal(to) {
		return true
	}
	if prim := foreignScalarPrimitive(to); prim != nil && prim.equal(from) {
		return true
	}
	return false
}

// foreignScalarPrimitive returns the underlying Ard primitive of a foreign
// named scalar type, or nil when t is not one.
func foreignScalarPrimitive(t Type) Type {
	foreign, ok := t.(*ForeignType)
	if !ok || foreign.Pointer || foreign.Interface || foreign.Struct || foreign.Underlying == nil {
		return nil
	}
	if !isPrimitiveScalar(foreign.Underlying) {
		return nil
	}
	return foreign.Underlying
}

// foreignFuncCoerces reports whether compatibility between expected and actual
// relies on the named/unnamed Go func coercion in either direction. Contexts
// that require exact Go type identity (such as Go interface conformance)
// must exclude this coercion: the generated Go method signature has to match
// the interface's signature exactly.
func foreignFuncCoerces(expected Type, actual Type) bool {
	if foreign, ok := expected.(*ForeignType); ok && !foreign.Pointer {
		if _, ok := foreign.Underlying.(*FunctionDef); ok {
			if _, isFn := actual.(*FunctionDef); isFn {
				return true
			}
		}
	}
	if foreign, ok := actual.(*ForeignType); ok && !foreign.Pointer {
		if _, ok := foreign.Underlying.(*FunctionDef); ok {
			if _, isFn := expected.(*FunctionDef); isFn {
				return true
			}
		}
	}
	return false
}

func isPrimitiveScalar(t Type) bool {
	if t == nil {
		return false
	}
	return t.equal(Int) || t.equal(Float64) || t.equal(Str) || t.equal(Bool) || t.equal(Byte) || t.equal(Rune) || isExplicitScalar(t)
}

func isExplicitScalar(t Type) bool {
	switch t {
	case Int8, Int16, Int32, Int64, Uint, Uint8, Uint16, Uint32, Uint64, Uintptr, Float32:
		return true
	default:
		return false
	}
}

func isIntegerScalar(t Type) bool {
	switch t {
	case Int, Int8, Int16, Int32, Int64, Uint, Uint8, Uint16, Uint32, Uint64, Uintptr, Byte, Rune:
		return true
	default:
		return false
	}
}

func isRelationalIntegerLike(t Type) bool {
	return isIntegerScalar(t) || isIntegerScalar(foreignScalarPrimitive(t))
}

func isRelationalFloatLike(t Type) bool {
	if t == Float64 || t == Float32 {
		return true
	}
	prim := foreignScalarPrimitive(t)
	return prim == Float64 || prim == Float32
}

// isRelationalStrLike reports whether t is text, which is ordered byte by
// byte.
func isRelationalStrLike(t Type) bool {
	return t == Str || foreignScalarPrimitive(t) == Str
}

func isArithmeticIntegerLike(t Type) bool { return isRelationalIntegerLike(t) }

func isSignedArithmeticLike(t Type) bool {
	switch t {
	case Int, Int8, Int16, Int32, Int64, Float32, Float64:
		return true
	}
	switch foreignScalarPrimitive(t) {
	case Int, Int8, Int16, Int32, Int64, Float32, Float64:
		return true
	default:
		return false
	}
}

func isArithmeticFloatLike(t Type) bool { return isRelationalFloatLike(t) }

// contextualScalarOperandType returns the scalar type an untyped numeric
// literal operand should adopt from the other operand, or nil when default
// literal typing applies. Sized Ard scalars (Int16, Float32, Byte, ...) and
// foreign named scalars (time::Duration) qualify; plain Int and Float64 stay
// on the default path.
func contextualScalarOperandType(t Type) Type {
	if isExplicitScalar(t) || t == Byte || t == Rune {
		return t
	}
	if prim := foreignScalarPrimitive(t); prim != nil && prim != Str && prim != Bool {
		return t
	}
	return nil
}

// checkCharacterLiteralAs checks a character literal where a Byte is
// expected: an ASCII character is the Byte that encodes it. It returns nil
// for anything else, a character literal being a Rune by default.
func (c *Checker) checkCharacterLiteralAs(expr parse.Expression, expected Type) Expression {
	literal, ok := expr.(*parse.RuneLiteral)
	if !ok || expected != Byte {
		return nil
	}
	value, valid := c.parseRuneLiteralValue(literal)
	if !valid {
		return &TypedIntLiteral{Value: 0, Text: "0", Typed: Byte}
	}
	if value > unicode.MaxASCII {
		legacy := fmt.Sprintf("'%c' is not an ASCII character, so it is not one Byte", value)
		c.addDiagnostic(invalidLiteralDiagnostic{LegacyMessage: legacy, Span: c.sourceSpan(literal.GetLocation()), Label: "only an ASCII character is a `Byte`"}.build())
	}
	return &TypedIntLiteral{Value: int(value), Text: strconv.Itoa(int(value)), Typed: Byte}
}

// literalTargetType returns the type a literal takes where `expected` is
// expected, or nil if the expression is not a literal that takes its type
// from where it is written, or `expected` is not a type it can take. A
// number is any of Ard's integer types, or a float type if it is written
// with a point; a character is a Byte. A nullable type stands for its inner
// type, and a type that is not yet known gives the literal nothing to go
// by.
func literalTargetType(expr parse.Expression, expected Type) Type {
	if expected == nil {
		return nil
	}
	target := expected
	if maybe, ok := target.(*Maybe); ok {
		target = maybe.Of()
	}
	if target == nil || hasGenericsInType(target) {
		return nil
	}
	// A type that Go names is not taken by a literal on its own: a number
	// becomes one by a conversion that says so.
	if _, ok := target.(*ForeignType); ok {
		return nil
	}
	underlying := target
	if _, ok := expr.(*parse.RuneLiteral); ok {
		if target == Byte {
			return target
		}
		return nil
	}
	if !isUntypedNumLiteral(expr) {
		return nil
	}
	num, _ := expr.(*parse.NumLiteral)
	if unary, ok := expr.(*parse.UnaryExpression); ok {
		num, _ = unary.Operand.(*parse.NumLiteral)
	}
	if num == nil {
		return nil
	}
	if strings.Contains(num.Value, ".") {
		if underlying == Float32 || underlying == Float64 {
			return target
		}
		return nil
	}
	if isIntegerScalar(underlying) {
		return target
	}
	return nil
}

// isUntypedNumLiteral reports whether an expression is a numeric literal
// (optionally negated) that can adopt a scalar type from context, matching
// Go's untyped-constant behavior for expressions like `5 * time::Second`.
func isUntypedNumLiteral(expr parse.Expression) bool {
	switch e := expr.(type) {
	case *parse.NumLiteral:
		return true
	case *parse.UnaryExpression:
		if e.Operator == parse.BitNot {
			// `~5` adopts a type like `5` does (ADR 0080).
			return isUntypedNumLiteral(e.Operand)
		}
		if e.Operator != parse.Minus {
			return false
		}
		_, ok := e.Operand.(*parse.NumLiteral)
		return ok
	}
	return false
}

// checkScalarOperands checks a binary operator's operands, letting an
// untyped numeric literal adopt the other operand's scalar type.
func (c *Checker) checkScalarOperands(leftExpr, rightExpr parse.Expression) (Expression, Expression) {
	left, right := c.checkScalarOperandExprs(leftExpr, rightExpr)
	if left == nil || right == nil {
		return left, right
	}
	if IsNever(left.Type()) && !IsNever(right.Type()) {
		left = &NeverCoercion{Value: left, TargetType: right.Type()}
	}
	if IsNever(right.Type()) && !IsNever(left.Type()) {
		right = &NeverCoercion{Value: right, TargetType: left.Type()}
	}
	return observeReference(left), observeReference(right)
}

func (c *Checker) checkScalarOperandExprs(leftExpr, rightExpr parse.Expression) (Expression, Expression) {
	// A character literal beside a Byte is a Byte.
	_, leftChar := leftExpr.(*parse.RuneLiteral)
	_, rightChar := rightExpr.(*parse.RuneLiteral)
	if (leftChar && !rightChar && !isUntypedNumLiteral(rightExpr)) || (rightChar && !leftChar && !isUntypedNumLiteral(leftExpr)) {
		literal, other := leftExpr, rightExpr
		if rightChar {
			literal, other = rightExpr, leftExpr
		}
		checked := c.checkExpr(other)
		if checked == nil {
			return nil, nil
		}
		var character Expression
		if deref(checked.Type()) == Byte {
			character = c.checkExprAs(literal, Byte)
		} else {
			character = c.checkExpr(literal)
		}
		if leftChar {
			return character, checked
		}
		return checked, character
	}
	leftLit := isUntypedNumLiteral(leftExpr) || c.isUntypedGoConstant(leftExpr)
	rightLit := isUntypedNumLiteral(rightExpr) || c.isUntypedGoConstant(rightExpr)
	if leftLit == rightLit {
		left := c.checkExpr(leftExpr)
		if left == nil {
			return nil, nil
		}
		switch right := rightExpr.(type) {
		case *parse.FunctionCall:
			if len(right.Args) == 0 {
				return left, c.checkExprWithExpectedCall(rightExpr, left.Type())
			}
		case *parse.FunctionValueCall:
			if len(right.Args) == 0 {
				return left, c.checkExprWithExpectedCall(rightExpr, left.Type())
			}
		case *parse.InstanceMethod:
			if len(right.Method.Args) == 0 {
				return left, c.checkExprWithExpectedCall(rightExpr, left.Type())
			}
		case *parse.StaticFunction:
			if len(right.Function.Args) == 0 {
				return left, c.checkExprWithExpectedCall(rightExpr, left.Type())
			}
		}
		return left, c.checkExpr(rightExpr)
	}
	if leftLit {
		right := c.checkExpr(rightExpr)
		if right == nil {
			return nil, nil
		}
		if target := contextualScalarOperandType(right.Type()); target != nil {
			return c.checkExprAs(leftExpr, target), right
		}
		return c.checkExpr(leftExpr), right
	}
	left := c.checkExpr(leftExpr)
	if left == nil {
		return nil, nil
	}
	if target := contextualScalarOperandType(left.Type()); target != nil {
		return left, c.checkExprAs(rightExpr, target)
	}
	return left, c.checkExpr(rightExpr)
}

func isUnsignedScalar(t Type) bool {
	switch t {
	case Uint, Uint8, Uint16, Uint32, Uint64, Uintptr:
		return true
	default:
		return false
	}
}

func (c *Checker) targetIntBits() int {
	if c.options.Target.IntBits != 0 {
		return c.options.Target.IntBits
	}
	// Int follows Go's int on the target architecture (ADR 0082).
	if c.platformIntBits == 0 {
		c.platformIntBits = c.targetPlatform().IntBits()
		if c.platformIntBits == 0 {
			c.platformIntBits = strconv.IntSize
		}
	}
	return c.platformIntBits
}

func (c *Checker) targetUintBits() int {
	if c.options.Target.UintBits != 0 {
		return c.options.Target.UintBits
	}
	return c.targetIntBits()
}

func (c *Checker) targetUintptrBits() int {
	if c.options.Target.UintptrBits != 0 {
		return c.options.Target.UintptrBits
	}
	return c.targetIntBits()
}

func unsignedMax(bits int) *big.Int {
	if bits <= 0 {
		bits = strconv.IntSize
	}
	return new(big.Int).Sub(new(big.Int).Lsh(big.NewInt(1), uint(bits)), big.NewInt(1))
}

func (c *Checker) uintLiteralFitsType(value *big.Int, t Type) bool {
	if value.Sign() < 0 {
		return false
	}
	switch t {
	case Uint:
		return value.Cmp(unsignedMax(c.targetUintBits())) <= 0
	case Uintptr:
		return value.Cmp(unsignedMax(c.targetUintptrBits())) <= 0
	case Uint64:
		return value.Cmp(unsignedMax(64)) <= 0
	case Uint8:
		return value.Cmp(big.NewInt(math.MaxUint8)) <= 0
	case Uint16:
		return value.Cmp(big.NewInt(math.MaxUint16)) <= 0
	case Uint32:
		return value.Cmp(big.NewInt(math.MaxUint32)) <= 0
	default:
		return false
	}
}

func (c *Checker) intLiteralFitsType(value int64, t Type) bool {
	switch t {
	case Int:
		bits := c.targetIntBits()
		if bits <= 0 {
			bits = strconv.IntSize
		}
		if bits >= 64 {
			return true
		}
		min := -(int64(1) << (bits - 1))
		max := (int64(1) << (bits - 1)) - 1
		return value >= min && value <= max
	case Int64:
		return true
	case Int8:
		return value >= math.MinInt8 && value <= math.MaxInt8
	case Int16:
		return value >= math.MinInt16 && value <= math.MaxInt16
	case Int32, Rune:
		return value >= math.MinInt32 && value <= math.MaxInt32
	case Uint, Uint64, Uintptr:
		return value >= 0
	case Uint8, Byte:
		return value >= 0 && value <= math.MaxUint8
	case Uint16:
		return value >= 0 && value <= math.MaxUint16
	case Uint32:
		return value >= 0 && value <= math.MaxUint32
	default:
		return false
	}
}

func (c *Checker) checkExprAs(expr parse.Expression, expectedType Type) Expression {
	return c.checkExprAsWithExpectation(expr, expectedType, nil)
}

func (c *Checker) checkExprAsArgument(expr parse.Expression, expectedType Type, parameter Parameter) Expression {
	result := c.checkExprAsInner(expr, expectedType, nil, &parameter)
	if result != nil {
		result = coerceDiscardingFunction(expectedType, result)
		c.recordExprSpan(expr, result)
	}
	return result
}

func (c *Checker) checkExprAsWithExpectation(expr parse.Expression, expectedType Type, expectation *typeExpectation) Expression {
	result := c.checkExprAsInner(expr, expectedType, expectation, nil)
	if result != nil {
		result = coerceDiscardingFunction(expectedType, result)
		c.recordExprSpan(expr, result)
	}
	return result
}

func coerceDiscardingFunction(expected Type, value Expression) Expression {
	target, actual, ok := discardingFunctionTypes(expected, value.Type())
	if !ok {
		return value
	}
	for i := range target.Parameters {
		want := target.Parameters[i]
		got := actual.Parameters[i]
		if want.Mutable != got.Mutable || want.Own != got.Own || want.Variadic != got.Variadic || !validationEqualTypes(want.Type, got.Type) {
			return value
		}
	}
	return &DiscardingFunctionCoercion{Value: value, TargetType: target}
}

func discardingFunctionTypes(expected Type, actual Type) (*FunctionDef, *FunctionDef, bool) {
	target, ok := expected.(*FunctionDef)
	if !ok || target.ReturnType != Void {
		return nil, nil, false
	}
	source, ok := actual.(*FunctionDef)
	if !ok || source.ReturnType == nil || source.ReturnType == Void || len(target.Parameters) != len(source.Parameters) {
		return nil, nil, false
	}
	for i := range target.Parameters {
		if target.Parameters[i].Mutable != source.Parameters[i].Mutable || target.Parameters[i].Own != source.Parameters[i].Own || target.Parameters[i].Variadic != source.Parameters[i].Variadic {
			return nil, nil, false
		}
	}
	return target, source, true
}

func (c *Checker) checkExprAsInner(expr parse.Expression, expectedType Type, expectation *typeExpectation, argumentParameter *Parameter) Expression {
	if literal := c.checkNumericLiteralAs(expr, expectedType); literal != nil {
		return literal
	}
	if constant := c.checkUntypedGoConstantAs(expr, expectedType); constant != nil {
		return constant
	}
	if literal := c.checkCharacterLiteralAs(expr, expectedType); literal != nil {
		return literal
	}
	if checked, ok := c.checkGenericFunctionValueAs(expr, expectedType, expectation, argumentParameter); ok {
		return checked
	}
	switch s := (expr).(type) {
	case *parse.UnaryExpression:
		// `~` of an untyped literal adopts the expected integer type, so
		// `let mask: Uint8 = ~0` is 255 (ADR 0080).
		if s.Operator == parse.BitNot && isUntypedNumLiteral(s.Operand) && isBitwiseIntegerLike(expectedType) {
			operand := c.checkExprAs(s.Operand, expectedType)
			if operand == nil {
				return nil
			}
			return c.checkBitNot(operand, s.Operand.GetLocation())
		}
	case *parse.StructInstance:
		// An expected application supplies otherwise-phantom generic arguments
		// for an unannotated literal. Explicit source arguments still take
		// precedence and use the ordinary path below.
		if len(s.TypeArgs) == 0 {
			if expectedStruct, ok := derefType(expectedType).(*StructDef); ok {
				name := s.Name.Name
				if symbol, exists := c.scope.get(name); exists {
					if declared, ok := symbol.Type.(*StructDef); ok {
						expectedDefinition := canonicalStructDefinition(expectedStruct)
						declaredDefinition := canonicalStructDefinition(declared)
						if expectedDefinition.Name == declaredDefinition.Name && expectedDefinition.ModulePath == declaredDefinition.ModulePath {
							if !strings.Contains(name, "::") {
								c.recordTypeRef(s.Name.GetLocation(), name)
							}
							instance := c.validateStructInstance(declared, s.Properties, name, s.GetLocation(), expectedStruct.TypeArgs, true)
							if instance == nil {
								return nil
							}
							return instance
						}
					}
				}
			}
		}
	case *parse.MutRef:
		// A reference destination lets `mut <container literal>` infer the
		// literal's shape from the referent type (ADR 0057).
		if expectedRef, ok := expectedType.(*MutableRef); ok && firstUnresolvedCallTypeVar(expectedType) == nil {
			switch s.Operand.(type) {
			case *parse.ListLiteral, *parse.MapLiteral:
				checked := c.checkMutRefAs(s, expectedRef.Of())
				if checked == nil {
					return nil
				}
				return c.finishCheckExprAs(expr, expectedType, expectation, argumentParameter, checked)
			}
		}
	case *parse.StaticProperty:
		if _, ok := s.Property.(*parse.StructInstance); ok {
			checked := c.withExpectedExpr(expectedType, func() Expression {
				return c.checkExpr(s)
			})
			return c.finishCheckExprAs(expr, expectedType, expectation, argumentParameter, checked)
		}
	case *parse.MatchExpression:
		return c.withExpectedExpr(expectedType, func() Expression {
			return c.checkExpr(s)
		})
	case *parse.SelectExpression:
		return c.withExpectedExpr(expectedType, func() Expression {
			return c.checkExpr(s)
		})
	case *parse.IfStatement:
		// A value is expected, so the chain must be exhaustive: without an
		// else there is a path that produces nothing (issue #267).
		if expectedType != nil && expectedType != Void && !ifChainHasElse(s) {
			c.addDiagnostic(nonExhaustiveValueIfDiagnostic{IfSpan: c.sourceSpan(s.GetLocation())}.build())
			return nil
		}
		return c.withExpectedExpr(expectedType, func() Expression {
			return c.checkExpr(s)
		})
	case *parse.ConditionalMatchExpression:
		return c.withExpectedExpr(expectedType, func() Expression {
			return c.checkExpr(s)
		})
	case *parse.BlockExpression:
		return c.withExpectedExpr(expectedType, func() Expression {
			return c.checkExpr(s)
		})
	case *parse.UnsafeBlock:
		return c.withExpectedExpr(expectedType, func() Expression {
			return c.checkExpr(s)
		})
	case *parse.ListLiteral:
		// Only use collection-specific inference when the expected type is a list or fixed array.
		switch expected := expectedType.(type) {
		case *List, *FixedArray:
			if result := c.checkList(expectedType, s); result != nil {
				return result
			}
			return nil
		case *ForeignType:
			if !expected.Pointer && expected.Underlying != nil {
				if _, ok := expected.Underlying.(*FixedArray); ok {
					if result := c.checkList(expected, s); result != nil {
						return result
					}
					return nil
				}
			}
			if result := c.checkList(expectedType, s); result != nil {
				return result
			}
			return nil
		}
	case *parse.TupleLiteral:
		// An expected tuple of the same arity contextually types each element.
		// Any other expectation checks the literal on its own and reports the
		// mismatch against its inferred type.
		if expected, ok := derefType(expectedType).(*Tuple); ok && len(expected.elements) == len(s.Items) {
			if result := c.checkTuple(expected, s); result != nil {
				return c.finishCheckExprAs(expr, expectedType, expectation, argumentParameter, result)
			}
			return nil
		}
	case *parse.MapLiteral:
		// Only use collection-specific inference when the expected type is a
		// map, including named Go map types (mirroring the list-literal case).
		mapExpected := false
		if _, ok := expectedType.(*Map); ok {
			mapExpected = true
		} else if foreign, ok := expectedType.(*ForeignType); ok && !foreign.Pointer && foreign.MapKey != nil && foreign.MapValue != nil {
			mapExpected = true
		}
		if mapExpected {
			if result := c.checkMap(expectedType, s); result != nil {
				return result
			}
			return nil
		}
	case *parse.AnonymousFunction:
		{
			// Try to infer types from the expected type
			expectedFnType := expectedFunctionTypeForClosure(expectedType)
			if expectedFnType == nil {
				// Not a function type (or not a type signature), check normally
				return c.checkExpr(s)
			}

			// Check parameter count
			if len(s.Parameters) != len(expectedFnType.Parameters) {
				c.addArgumentCount(fmt.Sprint(len(expectedFnType.Parameters)), len(s.Parameters), s.GetLocation(), "")
				return nil
			}

			// Resolve parameters with type inference from expected function
			params := c.resolveParametersWithContext(s.Parameters, expectedFnType)
			returnType := c.resolveReturnTypeWithContext(s.ReturnType, expectedFnType)

			// Create function definition
			uniqueName := anonymousFunctionName(s)
			fn := &FunctionDef{
				Name:                    uniqueName,
				CallGenericParams:       []string{},
				Parameters:              params,
				ReturnType:              returnType,
				InferReturnTypeFromBody: false,
				Body:                    nil,
				Location:                s.GetLocation(),
			}

			// Check body
			c.pushAnonymousFunctionGenericContext()
			previousDeferredWorkDepth := c.deferredWorkDepth
			c.deferredWorkDepth = 0
			body := c.checkBlockWithExpected(s.Body, func() {
				c.scope.expectReturn(returnType)
				for _, param := range params {
					sym := c.scope.add(param.Name, param.Type, false)
					sym.reference = param.Mutable
					sym.borrowedParameter = !param.Own && !param.Mutable
					sym.fixedParameter = true
					sym.isParameter = true
					c.recordBinding(param.Loc, sym)
				}
			}, returnType, true)
			c.deferredWorkDepth = previousDeferredWorkDepth
			c.popFunctionGenericContext()

			// Add function to scope after checking body
			c.scope.add(uniqueName, fn, false)

			// Nuance: in context-inferred callbacks (map/map_err/and_then, etc), the expected return
			// type can contain unbound generics (for example Result<$Mapped, E>). If these remain
			// unresolved, later method/property lookup can panic with
			// "Cannot look up symbols in unrefined $T". Bind generics from the checked body type here.
			//
			// This is a shared anonymous-function inference path, so changes here affect closure typing
			// beyond Result/Maybe combinators.
			bindInferredTypeVars(returnType, body.Type())

			// A callback whose return type had to be inferred from a body that
			// failed has no knowable type, so the closure itself is a failed
			// expression rather than evidence for the enclosing call (ADR 0074).
			if IsInvalid(body.Type()) && firstUnresolvedCallTypeVar(returnType) != nil {
				c.failSilently()
				return nil
			}

			// Validate return type
			if returnType != Void && !c.areCompatible(returnType, body.Type()) {
				c.addBodyReturnMismatch(s.Body, returnType, body.Type(), s.GetLocation(), s.ReturnType)
				return nil
			}

			if !c.requireNameableGoType(fn, "in an Ard function signature", s.GetLocation()) {
				return nil
			}

			fn.Body = body
			return fn
		}
	case *parse.InstanceMethod:
		checked := c.checkExprWithExpectedCall(s, expectedType)
		// Keep divergence visible to collection checking. The usual expect
		// rewrite below gives the method a value type and would hide Never.
		if checked != nil && IsNever(checked.Type()) && unexportedGoTypeName(expectedType) != nil {
			return &NeverCoercion{Value: checked, TargetType: expectedType}
		}
		if method, ok := checked.(*ResultMethod); ok && method.Kind == ResultExpect && IsNever(method.ReturnType) && expectedType != nil && !IsNever(expectedType) {
			setResultConstructorValueType(method.Subject, expectedType)
			method.ReturnType = expectedType
		}
		if method, ok := checked.(*MaybeMethod); ok && method.Kind == MaybeExpect && IsNever(method.ReturnType) && expectedType != nil && !IsNever(expectedType) {
			setMaybeConstructorElementType(method.Subject, expectedType)
			method.ReturnType = expectedType
		}
		return checked
	case *parse.StaticFunction:
		{
			resultType, expectResult := expectedType.(*Result)
			target, ok := s.Target.(*parse.Identifier)
			if !expectResult || resultType == nil || !ok || target.Name != "Result" || (s.Function.Name != "ok" && s.Function.Name != "err") {
				break
			}

			moduleName := target.Name
			mod := c.resolveModule(moduleName)
			if mod == nil {
				c.addUnresolvedReference(undefinedStaticRoot, moduleName, s.GetLocation())
				return nil
			}

			sym := mod.Get(s.Function.Name)
			if sym.IsZero() {
				c.addUnresolvedReference(undefinedQualifiedMember, fmt.Sprintf("%s::%s", moduleName, s.Function.Name), s.GetLocation())
				return nil
			}

			// Handle both regular functions and external functions
			var fnDef *FunctionDef
			var isFunc bool
			switch fn := sym.Type.(type) {
			case *FunctionDef:
				fnDef = fn
				isFunc = true
			default:
				isFunc = false
			}

			if !isFunc {
				c.addNonCallable(fmt.Sprintf("%s::%s", moduleName, s.Function.Name), s.GetLocation(), nil, nonCallableSuffix)
				return nil
			}
			if len(s.Function.TypeArgs) > 0 {
				break
			}
			if c.rejectSpreadForFixedCall(s.Function.Args) {
				callDef := *fnDef
				callDef.ReturnType = derefType(resultType)
				return &ModuleFunctionCall{
					Module: mod.Path(),
					Call:   &FunctionCall{Name: callDef.name(), signature: &callDef, ReturnType: callDef.ReturnType},
				}
			}

			if len(s.Function.Args) != len(fnDef.Parameters) {
				c.addArgumentCount(fmt.Sprint(len(fnDef.Parameters)), len(s.Function.Args), s.GetLocation(), "")
				return nil
			}

			var arg Expression = nil
			if fnDef.name() == "ok" {
				arg = c.checkExprAs(s.Function.Args[0].Value, resultType.Val())
				if arg == nil {
					return nil
				}
				bindInferredTypeVars(resultType.Val(), arg.Type())
			}
			if fnDef.name() == "err" {
				arg = c.checkExprAs(s.Function.Args[0].Value, resultType.Err())
				if arg == nil {
					return nil
				}
				bindInferredTypeVars(resultType.Err(), arg.Type())
			}

			callDef := *fnDef
			callDef.ReturnType = derefType(resultType)
			return &ModuleFunctionCall{
				Module: mod.Path(),
				Call: &FunctionCall{
					Name:       callDef.name(),
					Args:       []Expression{arg},
					signature:  &callDef,
					ReturnType: callDef.ReturnType,
				},
			}
		}
	}

	previousCallExpectation := c.expectedCallExpectation
	if expectation != nil {
		c.expectedCallExpectation = expectation
	}
	defer func() { c.expectedCallExpectation = previousCallExpectation }()

	var checked Expression
	switch expr.(type) {
	case *parse.FunctionCall, *parse.FunctionValueCall, *parse.StaticFunction, *parse.Try:
		checked = c.checkExprWithExpectedCall(expr, expectedType)
	default:
		checked = c.checkExpr(expr)
	}
	return c.finishCheckExprAs(expr, expectedType, expectation, argumentParameter, checked)
}

// finishCheckExprAs applies the common conversion and compatibility contract
// after an expression has been checked, including context-sensitive paths.
func (c *Checker) finishCheckExprAs(expr parse.Expression, expectedType Type, expectation *typeExpectation, argumentParameter *Parameter, checked Expression) Expression {
	if checked == nil {
		return nil
	}
	resolvedExpected := derefType(expectedType)
	if IsNever(checked.Type()) && resolvedExpected != nil && !IsNever(resolvedExpected) {
		if typeVar, unresolved := resolvedExpected.(*TypeVar); !unresolved || typeVar.Actual() != nil {
			return &NeverCoercion{Value: checked, TargetType: resolvedExpected}
		}
	}
	checked = coerceDiscardingFunction(expectedType, checked)

	if typeErasesInference(expectedType) && c.rejectUnresolvedCallType(checked.Type(), expr.GetLocation()) {
		return nil
	}
	if expectedType == Void {
		return checked
	}

	if converted, ok := c.destinationConversion(expectedType, checked); ok {
		return converted
	}

	var compatible bool
	if argumentParameter != nil {
		compatible = c.argumentTypesCompatible(expectedType, checked.Type(), *argumentParameter)
	} else {
		compatible = c.areCompatible(expectedType, checked.Type())
	}
	if !compatible {
		if argumentParameter != nil {
			legacyMessage := typeMismatch(expectedType, checked.Type())
			c.addIncorrectArgumentType(legacyMessage, expectedType, checked.Type(), expr.GetLocation(), *argumentParameter, false)
		} else if expectation != nil {
			c.addDiagnostic(c.buildTypeMismatch(typeMismatchDiagnostic{
				Expected:    expectedType,
				Actual:      checked.Type(),
				ActualSpan:  c.sourceSpan(expr.GetLocation()),
				Expectation: expectation,
			}))
		} else {
			c.addTypeMismatch(expectedType, checked.Type(), expr.GetLocation())
		}
		return nil
	}

	return checked
}

// resolveParameterType resolves a parameter's declared type. A `&mut T` or
// `mut Trait` parameter stores a first-class reference type (ADRs 0057 and
// 0073): the parameter's value is an actual reference, and call sites must
// supply one. Foreign Go named types use their pointer form so type identity
// lines up with `&mut pkg::T` values and Go signatures; everything else wraps
// in an Ard mutable reference, including list/map descriptor references.
func (c *Checker) resolveParameterType(t parse.DeclaredType) (Type, bool) {
	var annotation parse.MutableType
	switch mt := t.(type) {
	case *parse.MutableType:
		annotation = *mt
	case parse.MutableType:
		annotation = mt
	default:
		return c.resolveType(t), false
	}
	inner := annotation.Inner
	nullable := annotation.IsNullable()

	base := c.resolveType(inner)
	if base == nil {
		return nil, !nullable
	}
	if !annotation.Pointer {
		c.reportLegacyPointerType(annotation.GetLocation(), base)
	}
	if annotation.Pointer && !c.validPointerReferent(base, inner.GetLocation()) {
		return c.unresolvedType(), false
	}
	var reference Type
	if foreign, ok := base.(*ForeignType); ok && !foreign.Pointer && mutableParamNeedsGoPointer(foreign) {
		if pointer := foreign.PointerForm(); pointer != nil {
			reference = pointer
		}
	}
	if reference == nil {
		if isReferenceType(base) {
			reference = base
		} else {
			reference = MakeMutableRef(derefMutableRef(base))
		}
	}
	if annotation.Pointer && annotation.ReadOnly {
		reference = readOnlyPointer(reference)
	}
	if nullable {
		// The parser represents `(mut T)?` as a nullable MutableType node.
		// Nullable applies outside the reference and therefore does not make
		// the parameter itself a reference destination (ADR 0057).
		return MakeMaybe(reference), false
	}
	return reference, true
}

func (c *Checker) resolveParametersWithContext(params []parse.Parameter, expectedFnType *FunctionDef) []Parameter {
	result := make([]Parameter, len(params))
	for i, param := range params {
		var paramType Type = Void
		mutable := false
		own := param.Own

		if param.Type != nil {
			// Explicit type provided
			paramType, mutable = c.resolveParameterType(param.Type)
		} else if expectedFnType != nil && i < len(expectedFnType.Parameters) {
			// Infer from expected function type
			paramType = expectedFnType.Parameters[i].Type
			mutable = expectedFnType.Parameters[i].Mutable
			own = own || expectedFnType.Parameters[i].Own
		}
		// Otherwise defaults to Void

		result[i] = Parameter{
			Name:       param.Name,
			Type:       paramType,
			Mutable:    mutable,
			Own:        own,
			Loc:        param.GetLocation(),
			declaredAt: c.sourceSpan(param.GetLocation()),
		}
	}
	return result
}

// resolveReturnTypeWithContext resolves return type, optionally inferring from an expected function type
func (c *Checker) resolveReturnTypeWithContext(returnTypeNode parse.DeclaredType, expectedFnType *FunctionDef) Type {
	if returnTypeNode != nil {
		// Explicit type provided
		return c.resolveType(returnTypeNode)
	} else if expectedFnType != nil {
		// Infer from expected function type
		return expectedFnType.ReturnType
	}
	// Default to Void
	return Void
}

// checkFunctionBody validates the function body and returns the checked block
func (c *Checker) checkFunctionBody(fn *FunctionDef, bodyStmts []parse.Statement, params []Parameter, returnType Type, location parse.Location) *Block {
	// Add function to scope BEFORE checking body
	c.scope.addFunctionDeclaration(fn.Name, fn)

	previousDiscard := c.discardExprContext
	c.discardExprContext = false
	defer func() {
		c.discardExprContext = previousDiscard
	}()

	// Check function body
	c.pushFunctionGenericContext(fn)
	c.pushConstraintFunction(fn, location)
	body := c.checkBlockWithExpected(bodyStmts, func() {
		// Set the expected return type to the scope
		c.scope.expectReturn(returnType)
		// Add parameters to scope
		for _, param := range params {
			sym := c.scope.add(param.Name, param.Type, false)
			sym.reference = param.Mutable
			sym.borrowedParameter = !param.Own && !param.Mutable
			sym.isParameter = true
			c.recordBinding(param.Loc, sym)
		}
	}, returnType, true)
	c.popConstraintFunction()
	c.popFunctionGenericContext()

	// Check that the function's return type matches its body's type
	if returnType != Void && !c.areCompatible(returnType, body.Type()) {
		c.addBodyReturnMismatch(bodyStmts, returnType, body.Type(), location, nil)
	}

	return body
}

func bodyResultLocation(bodyStmts []parse.Statement, fallback parse.Location) parse.Location {
	for i := len(bodyStmts) - 1; i >= 0; i-- {
		if bodyStmts[i] == nil {
			continue
		}
		if _, ok := bodyStmts[i].(*parse.Comment); ok {
			continue
		}
		return bodyStmts[i].GetLocation()
	}
	return fallback
}

func (c *Checker) addBodyReturnMismatch(bodyStmts []parse.Statement, expected Type, got Type, fallback parse.Location, returnTypeNode parse.DeclaredType) {
	if bodyReturnMismatch(bodyStmts, expected, got) == "if used as a value must have an else branch" {
		c.addDiagnostic(nonExhaustiveValueIfDiagnostic{
			IfSpan: c.sourceSpan(bodyResultLocation(bodyStmts, fallback)),
		}.build())
		return
	}
	var expectation *typeExpectation
	if returnTypeNode != nil {
		expectation = &typeExpectation{
			Span: c.sourceSpan(returnTypeNode.GetLocation()),
			Kind: expectationReturnAnnotation,
		}
	}
	c.addDiagnostic(c.buildTypeMismatch(typeMismatchDiagnostic{
		Expected:    expected,
		Actual:      got,
		ActualSpan:  c.sourceSpan(bodyResultLocation(bodyStmts, fallback)),
		Expectation: expectation,
	}))
}

// bodyReturnMismatch picks the diagnostic for a body whose type does not
// match the declared return type. When the body ends in an if chain without
// an else, the real problem is exhaustiveness (issue #267), so the message
// teaches that rule instead of reporting the Void it implies.
func bodyReturnMismatch(bodyStmts []parse.Statement, expected Type, got Type) string {
	for i := len(bodyStmts) - 1; i >= 0; i-- {
		if _, ok := bodyStmts[i].(*parse.Comment); ok {
			continue
		}
		if chain, ok := bodyStmts[i].(*parse.IfStatement); ok && !ifChainHasElse(chain) && got == Void {
			return "if used as a value must have an else branch"
		}
		break
	}
	return typeMismatch(expected, got)
}

func (c *Checker) resolveMethodSignature(def *parse.FunctionDeclaration) *FunctionDef {
	params := c.resolveParametersWithContext(def.Parameters, nil)
	returnType := c.resolveReturnTypeWithContext(def.ReturnType, nil)
	for i, param := range def.Parameters {
		if param.Type != nil && params[i].Type == nil {
			panic(fmt.Errorf("Cannot resolve type for parameter %s", param.Name))
		}
	}
	return &FunctionDef{
		Name:          def.Name,
		GenericParams: append([]string(nil), def.TypeParams...),
		Parameters:    params,
		ReturnType:    returnType,
		Private:       def.Private,
		IsTest:        def.IsTest,
	}
}

func (c *Checker) checkFunction(def *parse.FunctionDeclaration, init func(), extraGenericParams ...string) *FunctionDef {
	return c.checkFunctionWithSignature(def, init, nil, false, extraGenericParams...)
}

func (c *Checker) checkLocalFunction(def *parse.FunctionDeclaration) *FunctionDef {
	return c.checkFunctionWithSignature(def, nil, nil, true)
}

func (c *Checker) checkFunctionWithSignature(def *parse.FunctionDeclaration, init func(), signature *FunctionDef, localNamed bool, extraGenericParams ...string) *FunctionDef {
	if init != nil {
		init()
	}
	if c.spans != nil && init == nil && !localNamed {
		// Module-level function definition. Methods and local named functions
		// have separate lexical identities.
		c.recordDef(def.GetLocation(), FunctionKey(c.typeOwnerPath(), def.Name))
	}

	// Reuse the hoisted signature when this is a top-level declaration whose
	// signature was pre-resolved for forward references. This keeps earlier
	// call sites pointing at the same definition instance and avoids duplicate
	// signature diagnostics.
	var fn *FunctionDef
	var params []Parameter
	var returnType Type
	if signature != nil {
		fn = signature
		params = fn.Parameters
		returnType = fn.ReturnType
	} else if hoisted, ok := c.hoistedTopLevelFunctions[def]; ok && init == nil {
		fn = hoisted
		params = fn.Parameters
		returnType = fn.ReturnType
	} else {
		// Resolve parameters and return type
		params = c.resolveParametersWithContext(def.Parameters, nil)
		returnType = c.resolveReturnTypeWithContext(def.ReturnType, nil)

		// Validate parameters resolved correctly (for named functions, types must be explicit)
		for i, param := range def.Parameters {
			if param.Type != nil && params[i].Type == nil {
				panic(fmt.Errorf("Cannot resolve type for parameter %s", param.Name))
			}
		}

		// Create function definition
		fn = &FunctionDef{
			Name:          def.Name,
			GenericParams: append([]string(nil), def.TypeParams...),
			Parameters:    params,
			ReturnType:    returnType,
			Body:          nil,
			Private:       def.Private,
			IsTest:        def.IsTest,
		}
	}

	fn.LocalNamed = localNamed
	fn.Location = def.GetLocation()
	if init == nil && signature == nil && !localNamed {
		c.checkExport(def, fn)
		c.checkInit(def, fn)
	}

	if paramABI, foreignABI := c.foreignABIParameters[def]; foreignABI {
		for i := range fn.Parameters {
			if i < len(paramABI) {
				fn.Parameters[i].ForeignABI = paramABI[i]
				params[i].ForeignABI = paramABI[i]
			}
		}
	}

	if def.IsTest {
		if init != nil || localNamed {
			c.addDiagnostic(invalidTestFunctionDiagnostic{
				Kind: testNotTopLevel,
				Span: c.sourceSpan(def.GetLocation()),
			}.build())
		}
		if len(def.Parameters) > 0 {
			c.addDiagnostic(invalidTestFunctionDiagnostic{
				Kind: testParametersNotAllowed,
				Span: c.sourceSpan(def.Parameters[0].GetLocation()),
			}.build())
		}
		if len(def.TypeParams) > 0 {
			c.addDiagnostic(invalidTestFunctionDiagnostic{
				Kind: genericTestNotAllowed,
				Span: c.sourceSpan(def.GetLocation()),
			}.build())
		}
		expectedReturnType := MakeResult(Void, Str)
		if !returnType.equal(expectedReturnType) {
			location := def.GetLocation()
			if def.ReturnType != nil {
				location = def.ReturnType.GetLocation()
			}
			c.addDiagnostic(invalidTestFunctionDiagnostic{
				Kind: invalidTestReturnType,
				Span: c.sourceSpan(location),
			}.build())
		}
	}

	// Add function to scope before checking body (for recursion support).
	// Hoisted top-level functions are already in scope.
	// For methods (when init != nil), only add within the body scope.
	if init == nil {
		if _, ok := c.hoistedTopLevelFunctions[def]; !ok {
			sym := c.scope.addFunctionDeclaration(def.Name, fn)
			if localNamed {
				c.recordBinding(def.GetLocation(), sym)
			}
		}
	}

	if init == nil {
		fn.CallGenericParams = append([]string{}, genericParamsForFunction(fn)...)
	}
	if localNamed && len(fn.CallGenericParams) > 0 {
		c.addDiagnostic(unsupportedLocalGenericFunctionDiagnostic{
			Name: def.Name,
			Span: c.sourceSpan(def.GetLocation()),
		}.build())
		// Generics already owned by the enclosing declaration remain fixed while
		// checking later uses. Independently introduced names keep their ordinary
		// inference behavior so the primary unsupported-declaration diagnostic
		// does not cascade into unrelated argument errors.
		callParams := make([]string, 0, len(fn.CallGenericParams))
		for _, param := range fn.CallGenericParams {
			if !c.genericInCurrentContext(param) {
				callParams = append(callParams, param)
			}
		}
		fn.CallGenericParams = callParams
	}
	diagnosticsBeforeBody := len(c.diagnostics)
	parentConstraintFunction := c.currentConstraintFunction()
	c.pushFunctionGenericContext(fn, extraGenericParams...)
	c.pushConstraintFunction(fn, def.GetLocation())
	body := c.checkBlockWithExpected(def.Body, func() {
		c.scope.expectReturn(returnType)
		for _, param := range params {
			sym := c.scope.add(param.Name, param.Type, false)
			sym.reference = param.Mutable
			sym.borrowedParameter = !param.Own && !param.Mutable
			sym.isParameter = true
			sym.foreignDescriptor = param.ForeignABI == ForeignParameterDescriptorValue
			if init == nil {
				sym.ofFunction = def.Name
			}
			c.recordBinding(param.Loc, sym)
		}
	}, returnType, true)
	c.popConstraintFunction()
	c.popFunctionGenericContext()
	c.recordGenericConstraintClosure(parentConstraintFunction, fn, def.GetLocation())

	// Validate return type. Contextual checking may already have emitted the
	// same non-exhaustive-if diagnostic, so avoid duplicating that one case.
	if returnType != Void && !c.areCompatible(returnType, body.Type()) {
		alreadyReportedNonExhaustive := slices.ContainsFunc(c.diagnostics[diagnosticsBeforeBody:], func(diagnostic Diagnostic) bool {
			return diagnostic.Code == DiagnosticCodeNonExhaustiveValueIf
		})
		if bodyReturnMismatch(def.Body, returnType, body.Type()) != "if used as a value must have an else branch" || !alreadyReportedNonExhaustive {
			c.addBodyReturnMismatch(def.Body, returnType, body.Type(), def.GetLocation(), def.ReturnType)
		}
	}

	fn.Body = body
	return fn
}

// Substitute generic parameters in a type
func substituteType(t Type, typeMap map[string]Type) Type {
	switch typ := t.(type) {
	case *TypeVar:
		if concrete, exists := typeMap[typ.name]; exists {
			return concrete
			// typ.actual = concrete
		}
		return typ
	case *Maybe:
		return &Maybe{of: substituteType(typ.of, typeMap)}
	case *Result:
		return MakeResult(
			substituteType(typ.val, typeMap),
			substituteType(typ.err, typeMap),
		)
	case *Tuple:
		return typ.mapElements(func(element Type) Type { return substituteType(element, typeMap) })
	case *List:
		return &List{of: substituteType(typ.of, typeMap)}
	case *Slice:
		return &Slice{of: substituteType(typ.of, typeMap)}
	case *Chan:
		return &Chan{of: substituteType(typ.of, typeMap)}
	case *Receiver:
		return &Receiver{of: substituteType(typ.of, typeMap)}
	case *Sender:
		return &Sender{of: substituteType(typ.of, typeMap)}
	case *Map:
		return &Map{key: substituteType(typ.key, typeMap), value: substituteType(typ.value, typeMap)}
	case *Union:
		types := make([]Type, len(typ.Types))
		for i, member := range typ.Types {
			types[i] = substituteType(member, typeMap)
		}
		return &Union{Name: typ.Name, ModulePath: typ.ModulePath, Types: types, MemberNames: copyUnionMemberNames(typ), Private: typ.Private}
	case *StructDef:
		var out Type = typ
		for genericName, concrete := range typeMap {
			out = replaceGeneric(out, genericName, concrete)
		}
		return out
	case *FunctionDef:
		// Substitute generics in function parameters and return type
		substitutedParams := make([]Parameter, len(typ.Parameters))
		for i, param := range typ.Parameters {
			substitutedParams[i] = param
			substitutedParams[i].Type = substituteType(param.Type, typeMap)
		}
		return &FunctionDef{
			Name:                    typ.Name,
			GenericParams:           append([]string(nil), typ.GenericParams...),
			CallGenericParams:       append([]string(nil), typ.CallGenericParams...),
			LocalNamed:              typ.LocalNamed,
			DefaultVoidGeneric:      typ.DefaultVoidGeneric,
			DeferCallCompleteness:   typ.DeferCallCompleteness,
			Parameters:              substitutedParams,
			ReturnType:              substituteType(typ.ReturnType, typeMap),
			ForeignResultShape:      typ.ForeignResultShape,
			InferReturnTypeFromBody: typ.InferReturnTypeFromBody,
			Body:                    typ.Body,
			Mutates:                 typ.Mutates,
			IsTest:                  typ.IsTest,
			Private:                 typ.Private,
			GenericBindings:         cloneTypeMap(typ.GenericBindings),
			Location:                typ.Location,
		}
	// Handle other compound types
	default:
		return t
	}
}

func cloneTypeMap(in map[string]Type) map[string]Type {
	if len(in) == 0 {
		return nil
	}
	out := make(map[string]Type, len(in))
	for key, value := range in {
		out[key] = value
	}
	return out
}

func concreteTypeVarBindings(in map[string]*TypeVar) map[string]Type {
	if len(in) == 0 {
		return nil
	}
	out := make(map[string]Type, len(in))
	for key, value := range in {
		if value != nil && value.Actual() != nil {
			out[key] = value.Actual()
		}
	}
	if len(out) == 0 {
		return nil
	}
	return out
}

func inferGenericBindingsFromFunction(original, specialized *FunctionDef) map[string]Type {
	if original == nil || specialized == nil {
		return nil
	}
	bindings := map[string]Type{}
	for i, param := range original.Parameters {
		if i < len(specialized.Parameters) {
			inferGenericBindingsFromTypes(param.Type, specialized.Parameters[i].Type, bindings)
		}
	}
	inferGenericBindingsFromTypes(original.ReturnType, specialized.ReturnType, bindings)
	if len(bindings) == 0 {
		return nil
	}
	return bindings
}

func inferGenericBindingsFromTypes(original, specialized Type, bindings map[string]Type) {
	specialized = derefType(specialized)
	switch orig := original.(type) {
	case *TypeVar:
		if specialized != nil && !hasGenericsInType(specialized) {
			bindings[orig.Name()] = specialized
		}
	case *Maybe:
		if spec, ok := specialized.(*Maybe); ok {
			inferGenericBindingsFromTypes(orig.Of(), spec.Of(), bindings)
		}
	case *Result:
		if spec, ok := specialized.(*Result); ok {
			inferGenericBindingsFromTypes(orig.Val(), spec.Val(), bindings)
			inferGenericBindingsFromTypes(orig.Err(), spec.Err(), bindings)
		}
	case *Tuple:
		if spec, ok := specialized.(*Tuple); ok && len(orig.elements) == len(spec.elements) {
			for i := range orig.elements {
				inferGenericBindingsFromTypes(orig.elements[i], spec.elements[i], bindings)
			}
		}
	case *Chan:
		if spec, ok := specialized.(*Chan); ok {
			inferGenericBindingsFromTypes(orig.Of(), spec.Of(), bindings)
		}
	case *Receiver:
		if spec, ok := specialized.(*Receiver); ok {
			inferGenericBindingsFromTypes(orig.Of(), spec.Of(), bindings)
		}
	case *Sender:
		if spec, ok := specialized.(*Sender); ok {
			inferGenericBindingsFromTypes(orig.Of(), spec.Of(), bindings)
		}
	case *List:
		if spec, ok := specialized.(*List); ok {
			inferGenericBindingsFromTypes(orig.Of(), spec.Of(), bindings)
		}
	case *Slice:
		if spec, ok := specialized.(*Slice); ok {
			inferGenericBindingsFromTypes(orig.Of(), spec.Of(), bindings)
		}
	case *Map:
		if spec, ok := specialized.(*Map); ok {
			inferGenericBindingsFromTypes(orig.Key(), spec.Key(), bindings)
			inferGenericBindingsFromTypes(orig.Value(), spec.Value(), bindings)
		}
	case *StructDef:
		if spec, ok := specialized.(*StructDef); ok && orig.Name == spec.Name && !namedTypeOwnersDiffer(orig.ModulePath, spec.ModulePath) {
			for i, typeArg := range orig.TypeArgs {
				if i < len(spec.TypeArgs) {
					inferGenericBindingsFromTypes(typeArg, spec.TypeArgs[i], bindings)
				}
			}
			for fieldName, fieldType := range orig.Fields {
				if specializedField, ok := spec.Fields[fieldName]; ok {
					inferGenericBindingsFromTypes(fieldType, specializedField, bindings)
				}
			}
		}
	case *FunctionDef:
		if spec, ok := specialized.(*FunctionDef); ok {
			for i, param := range orig.Parameters {
				if i < len(spec.Parameters) {
					inferGenericBindingsFromTypes(param.Type, spec.Parameters[i].Type, bindings)
				}
			}
			inferGenericBindingsFromTypes(orig.ReturnType, spec.ReturnType, bindings)
		}
	}
}

// setupFunctionGenerics sets up generic scope and function copy for generic functions.
// Returns the function copy (with fresh TypeVar instances for generics) and the generic scope.
// For non-generic functions, returns the original function and a nil scope.
func callGenericParamsForFunction(fnDef *FunctionDef) []string {
	if fnDef.CallGenericParams != nil {
		return fnDef.CallGenericParams
	}
	return fnDef.GenericParams
}

func (c *Checker) createCallGenericScope(genericParams []string) *SymbolTable {
	c.nextCallInferenceID++
	scope := c.scope.createGenericScope(genericParams)
	scope.genericOwner = c.nextCallInferenceID
	for _, typeVar := range *scope.genericContext {
		typeVar.owner = scope.genericOwner
	}
	return scope
}

// setupFunctionCall creates the single call-local generic scope used by
// argument checking and final specialization. Explicit and receiver-derived
// bindings enter this scope before context-sensitive arguments are checked.
func (c *Checker) setupFunctionCall(fnDef *FunctionDef, typeArgs []Type, declaredTypeArgs []parse.DeclaredType) (*FunctionDef, *SymbolTable, error) {
	genericParams := append([]string(nil), callGenericParamsForFunction(fnDef)...)
	return c.setupFunctionCallWithBindings(fnDef, genericParams, nil, genericParams, typeArgs, declaredTypeArgs)
}

func (c *Checker) setupFunctionCallWithBindings(fnDef *FunctionDef, genericParams []string, initialBindings map[string]Type, explicitParams []string, typeArgs []Type, declaredTypeArgs []parse.DeclaredType) (*FunctionDef, *SymbolTable, error) {
	genericParams = appendUniqueStrings(nil, genericParams...)
	if len(genericParams) == 0 {
		if len(typeArgs) > 0 {
			message := fmt.Sprintf("function %s does not take type arguments", fnDef.Name)
			return nil, nil, &functionTypeArgumentError{Name: fnDef.Name, Actual: len(typeArgs), Message: message}
		}
		return fnDef, nil, nil
	}
	if len(typeArgs) > 0 && len(explicitParams) == 0 {
		message := fmt.Sprintf("function %s does not take type arguments", fnDef.Name)
		return nil, nil, &functionTypeArgumentError{Name: fnDef.Name, Actual: len(typeArgs), Message: message}
	}
	if len(typeArgs) > 0 && len(typeArgs) != len(explicitParams) {
		message := fmt.Sprintf("Expected %d type arguments, got %d", len(explicitParams), len(typeArgs))
		return nil, nil, &functionTypeArgumentError{Name: fnDef.Name, Expected: len(explicitParams), Actual: len(typeArgs), TakesTypeArgs: true, Message: message}
	}

	genericScope := c.createCallGenericScope(genericParams)
	fnDefCopy := copyFunctionWithTypeVarMap(fnDef, *genericScope.genericContext)
	for name, actual := range initialBindings {
		if _, exists := (*genericScope.genericContext)[name]; !exists {
			continue
		}
		if err := genericScope.bindGeneric(name, actual); err != nil {
			return nil, nil, &genericFunctionBindingError{Function: fnDef.Name, Cause: err}
		}
	}
	fnDefCopy.GenericBindings = cloneTypeMap(initialBindings)
	for i, actual := range typeArgs {
		if actual == nil {
			return nil, nil, &functionTypeArgumentError{Name: fnDef.Name, Expected: len(explicitParams), Actual: len(typeArgs), TakesTypeArgs: true, Message: "could not resolve type argument"}
		}
		name := explicitParams[i]
		if i < len(declaredTypeArgs) {
			if _, exists := genericScope.genericOrigins[name]; !exists {
				genericScope.genericOrigins[name] = genericBindingOrigin{Span: c.sourceSpan(declaredTypeArgs[i].GetLocation()), Kind: "explicit type argument"}
			}
		}
		if err := genericScope.bindGeneric(name, actual); err != nil {
			return nil, nil, &genericFunctionBindingError{Function: fnDef.Name, Cause: err}
		}
	}
	return fnDefCopy, genericScope, nil
}

func (c *Checker) checkMaybeNewStatic(s *parse.StaticFunction, mod Module, expectedReturn Type) Expression {
	callTypeArgs := c.resolveCallTypeArgs(s.Function.TypeArgs)
	if len(callTypeArgs) > 1 {
		c.addInvalidFunctionTypeArguments("Maybe::new", 1, len(callTypeArgs), true, s.GetLocation(), "Maybe::new accepts at most one explicit type argument")
		return nil
	}
	if len(s.Function.Args) > 1 {
		c.addArgumentCount("0 or 1", len(s.Function.Args), s.GetLocation(), "")
		return nil
	}
	c.nextCallInferenceID++
	typeVar := Type(&TypeVar{name: "T", owner: c.nextCallInferenceID})
	contextualInner := false
	if len(callTypeArgs) == 1 {
		typeVar = callTypeArgs[0]
		contextualInner = true
	} else if expectedMaybe, ok := derefType(expectedReturn).(*Maybe); ok {
		typeVar = expectedMaybe.Of()
		contextualInner = true
	}
	var maybeType Type = MakeMaybe(typeVar)
	if len(s.Function.Args) == 0 {
		call := &FunctionCall{
			Name:     "none",
			Args:     []Expression{},
			TypeArgs: callTypeArgs,
			signature: &FunctionDef{
				Name:          "new",
				GenericParams: []string{"T"},
				Parameters:    []Parameter{},
				ReturnType:    maybeType,
			},
			ReturnType: maybeType,
		}
		c.recordTarget(s, call, SpanTarget{Kind: TargetFunction, Module: mod.Path(), Symbol: "new"})
		return &ModuleFunctionCall{Module: mod.Path(), Call: call}
	}
	arg := s.Function.Args[0]
	if arg.Name != "" && arg.Name != "value" {
		c.addUnknownNamedArgument(arg.Name, arg.GetLocation(), "unknown argument: "+arg.Name)
		return nil
	}
	checkValue := func() Expression {
		if contextualInner {
			switch arg.Value.(type) {
			case *parse.ListLiteral, *parse.MapLiteral, *parse.AnonymousFunction:
				return c.checkExprAs(arg.Value, typeVar)
			default:
				if c.isGenericFunctionReference(arg.Value) {
					return c.checkExprAs(arg.Value, typeVar)
				}
			}
		}
		return c.checkExpr(arg.Value)
	}
	diagnosticCount := len(c.diagnostics)
	spansMark := c.spansMark()
	value := checkValue()
	needsMaybeContext := value == nil
	if value != nil {
		_, valueIsMaybe := value.Type().(*Maybe)
		needsMaybeContext = valueIsMaybe && !c.areCompatible(maybeType, value.Type())
	}
	if contextualInner && needsMaybeContext {
		// A nested Maybe-producing expression observes the explicit or expected
		// inner type, either to widen it, as in
		// Maybe::new<Event>(Maybe::new(Shutdown{})), or to resolve it, as in
		// Maybe::new<Event>(empty()) for `fn empty() $T?`. The contextual
		// check replaces the first attempt's diagnostics and spans; when the
		// context does not apply, the original check is restored so its
		// diagnostics are reported.
		c.diagnostics = c.diagnostics[:diagnosticCount]
		c.spansTruncate(spansMark)
		retried := c.checkExprAs(arg.Value, maybeType)
		retriedMaybe := false
		if retried != nil {
			_, retriedMaybe = retried.Type().(*Maybe)
		}
		if retriedMaybe && c.areCompatible(maybeType, retried.Type()) {
			value = retried
		} else {
			c.diagnostics = c.diagnostics[:diagnosticCount]
			c.spansTruncate(spansMark)
			value = checkValue()
		}
	}
	if value == nil {
		return nil
	}
	if valueMaybe, ok := value.Type().(*Maybe); ok {
		if len(callTypeArgs) == 1 && !c.areCompatible(maybeType, value.Type()) {
			c.addTypeMismatch(maybeType, value.Type(), arg.GetLocation())
			return nil
		}
		maybeType = value.Type()
		call := &FunctionCall{
			Name:     "new",
			Args:     []Expression{value},
			TypeArgs: callTypeArgs,
			signature: &FunctionDef{
				Name:          "new",
				GenericParams: []string{"T"},
				Parameters:    []Parameter{{Name: "value", Type: valueMaybe}},
				ReturnType:    maybeType,
			},
			ReturnType: maybeType,
		}
		c.recordTarget(s, call, SpanTarget{Kind: TargetFunction, Module: mod.Path(), Symbol: "new"})
		return &ModuleFunctionCall{Module: mod.Path(), Call: call}
	}
	if contextualInner {
		if typeErasesInference(typeVar) && c.rejectUnresolvedCallType(value.Type(), arg.Value.GetLocation()) {
			return nil
		}
		if converted, ok := c.destinationConversion(typeVar, value); ok {
			value = converted
		}
	}
	if len(callTypeArgs) == 1 && !c.areCompatible(typeVar, value.Type()) {
		value = c.checkExprAs(arg.Value, typeVar)
		if value == nil {
			return nil
		}
		if !c.areCompatible(typeVar, value.Type()) {
			c.addTypeMismatch(typeVar, value.Type(), arg.GetLocation())
			return nil
		}
	}
	valueType := value.Type()
	if IsNever(valueType) {
		valueType = Void
	} else if contextualInner && firstUnresolvedCallTypeVar(typeVar) == nil && !validationEqualTypes(typeVar, valueType) && c.areCompatible(typeVar, valueType) {
		// The explicit or expected inner type fixes the result: a union
		// member wrapped as Maybe::new<Event>(Shutdown{}) is an Event?, not a
		// Shutdown?. Lowering converts the value to the inner type.
		valueType = typeVar
	}
	maybeType = MakeMaybe(valueType)
	call := &FunctionCall{
		Name:     "some",
		Args:     []Expression{value},
		TypeArgs: callTypeArgs,
		signature: &FunctionDef{
			Name:          "new",
			GenericParams: []string{"T"},
			Parameters:    []Parameter{{Name: "value", Type: valueType}},
			ReturnType:    maybeType,
		},
		ReturnType: maybeType,
	}
	c.recordTarget(s, call, SpanTarget{Kind: TargetFunction, Module: mod.Path(), Symbol: "new"})
	return &ModuleFunctionCall{Module: mod.Path(), Call: call}
}

// synthesizeMaybeNone creates a synthetic Maybe::new() call for an omitted nullable argument.
// This transforms the omitted argument into an explicit function call, allowing backends
// to treat all arguments uniformly without special OmittedArg handling.
func (c *Checker) synthesizeMaybeNone(paramType Type) Expression {
	// paramType should be a Maybe type for omitted arguments
	_, ok := paramType.(*Maybe)
	if !ok {
		// Defensive: if somehow we got here with non-Maybe, return a VoidLiteral
		// (this shouldn't happen due to validation earlier)
		return &VoidLiteral{}
	}

	// Create a module function call: Maybe::new()
	// The return type of Maybe::new() depends on its context, which will be the Maybe type
	return &ModuleFunctionCall{
		Module: "builtin/Maybe",
		Call: &FunctionCall{
			Name: "none",
			Args: []Expression{},
			signature: &FunctionDef{
				Name:       "none",
				Parameters: []Parameter{},
				ReturnType: paramType, // The return type is the Maybe type we're filling in
				Body:       nil,       // No body for synthesized calls
			},
			ReturnType: paramType,
		},
	}
}

// synthesizeMaybeSome wraps a value in Maybe::new() for automatic coercion of T to Maybe<T>.
// This allows calling functions with nullable parameters using unwrapped values:
// instead of add(1, Maybe::new(5)), you can write add(1, 5).
func (c *Checker) synthesizeMaybeSome(value Expression, maybeType Type) Expression {
	return &ModuleFunctionCall{
		Module: "builtin/Maybe",
		Call: &FunctionCall{
			Name: "some",
			Args: []Expression{value},
			signature: &FunctionDef{
				Name: "some",
				Parameters: []Parameter{
					{
						Name:    "value",
						Type:    value.Type(),
						Mutable: false,
					},
				},
				ReturnType: maybeType,
				Body:       nil, // No body for synthesized calls
			},
			ReturnType: maybeType,
		},
	}
}

// checkAndProcessArguments validates and type-checks function arguments with generic support.
// Returns the processed arguments and the specialized function (with generics resolved if applicable).
// Mutable parameters require addressable mutable arguments.
// Synthesizes Maybe::new() calls for omitted nullable arguments.
// If any error occurs, it's added to the checker's diagnostics.

// parameterOmittable reports whether an ordinary parameter may be omitted and
// synthesized as none. Variadic arity is a callable-shape rule, not nullable
// parameter sugar.
func parameterOmittable(param Parameter) bool {
	_, isMaybe := param.Type.(*Maybe)
	return isMaybe
}

func callableParameterOmittable(params []Parameter, index int) bool {
	return index >= 0 && index < len(params) && ((index == len(params)-1 && params[index].Variadic) || parameterOmittable(params[index]))
}

func variadicExpectedArgumentCount(fnDef *FunctionDef) int {
	if fnDef != nil && len(fnDef.Parameters) > 0 && fnDef.Parameters[len(fnDef.Parameters)-1].Variadic {
		return len(fnDef.Parameters) - 1
	}
	if fnDef == nil {
		return 0
	}
	return len(fnDef.Parameters)
}

func expandFunctionDefForRepeatedVariadic(fnDef *FunctionDef, argCount int) *FunctionDef {
	if fnDef == nil || len(fnDef.Parameters) == 0 || !fnDef.Parameters[len(fnDef.Parameters)-1].Variadic || argCount <= len(fnDef.Parameters) {
		return fnDef
	}
	expanded := *fnDef
	expanded.Body = nil
	expanded.Parameters = append([]Parameter(nil), fnDef.Parameters...)
	lastIndex := len(expanded.Parameters) - 1
	last := expanded.Parameters[lastIndex]
	expanded.Parameters[lastIndex].Variadic = false
	last.Variadic = false
	for len(expanded.Parameters) < argCount {
		expanded.Parameters = append(expanded.Parameters, last)
	}
	// The expanded shape is call-local, but still maintains the invariant that
	// only its final element parameter carries the variadic marker.
	expanded.Parameters[len(expanded.Parameters)-1].Variadic = true
	return &expanded
}

func contextualGenericReturn(expected Type, explicitTypeArgs []Type) Type {
	if expected == nil || expected == Void || len(explicitTypeArgs) > 0 {
		return nil
	}
	return expected
}

// inferBindingsFromExpectedReturn treats the function return type as a pattern
// and uses its contextual expected type to bind call-owned generics. Nominal
// types are matched by identity and ordered type arguments; their fields are
// deliberately not traversed.
func (c *Checker) inferBindingsFromExpectedReturn(pattern Type, expected Type, genericScope *SymbolTable) error {
	pattern = deref(pattern)
	expected = deref(expected)
	if expectedVar, ok := expected.(*TypeVar); ok && (!expectedVar.bound || expectedVar.actual == nil) {
		return nil
	}

	switch p := pattern.(type) {
	case *TypeVar:
		return genericScope.bindGeneric(p.name, expected)
	case *StructDef:
		e, ok := expected.(*StructDef)
		if !ok || p.Name != e.Name || namedTypeOwnersDiffer(p.ModulePath, e.ModulePath) || len(p.TypeArgs) != len(e.TypeArgs) {
			return newUnificationError(pattern, expected, fmt.Sprintf("type mismatch: expected %s, got %s", pattern, expected))
		}
		for i := range p.TypeArgs {
			if err := c.inferBindingsFromExpectedReturn(p.TypeArgs[i], e.TypeArgs[i], genericScope); err != nil {
				return err
			}
		}
		return nil
	case *Maybe:
		e, ok := expected.(*Maybe)
		if !ok {
			return newUnificationError(pattern, expected, fmt.Sprintf("expected maybe type, got %s", expected))
		}
		return c.inferBindingsFromExpectedReturn(p.of, e.of, genericScope)
	case *Result:
		e, ok := expected.(*Result)
		if !ok {
			return newUnificationError(pattern, expected, fmt.Sprintf("expected result type, got %s", expected))
		}
		if err := c.inferBindingsFromExpectedReturn(p.val, e.val, genericScope); err != nil {
			return err
		}
		return c.inferBindingsFromExpectedReturn(p.err, e.err, genericScope)
	case *Tuple:
		e, ok := expected.(*Tuple)
		if !ok || len(p.elements) != len(e.elements) {
			return newUnificationError(pattern, expected, fmt.Sprintf("expected %s, got %s", pattern, expected))
		}
		for i := range p.elements {
			if err := c.inferBindingsFromExpectedReturn(p.elements[i], e.elements[i], genericScope); err != nil {
				return err
			}
		}
		return nil
	case *List:
		e, ok := expected.(*List)
		if !ok {
			return newUnificationError(pattern, expected, fmt.Sprintf("expected list type, got %s", expected))
		}
		return c.inferBindingsFromExpectedReturn(p.of, e.of, genericScope)
	case *Slice:
		e, ok := expected.(*Slice)
		if !ok {
			return newUnificationError(pattern, expected, fmt.Sprintf("expected slice type, got %s", expected))
		}
		return c.inferBindingsFromExpectedReturn(p.of, e.of, genericScope)
	case *FixedArray:
		e, ok := expected.(*FixedArray)
		if !ok || p.length != e.length {
			return newUnificationError(pattern, expected, fmt.Sprintf("expected fixed array type, got %s", expected))
		}
		return c.inferBindingsFromExpectedReturn(p.of, e.of, genericScope)
	case *Map:
		e, ok := expected.(*Map)
		if !ok {
			return newUnificationError(pattern, expected, fmt.Sprintf("expected map type, got %s", expected))
		}
		if err := c.inferBindingsFromExpectedReturn(p.key, e.key, genericScope); err != nil {
			return err
		}
		return c.inferBindingsFromExpectedReturn(p.value, e.value, genericScope)
	case *MutableRef:
		e, ok := expected.(*MutableRef)
		if !ok {
			return newUnificationError(pattern, expected, fmt.Sprintf("expected mutable reference, got %s", expected))
		}
		return c.inferBindingsFromExpectedReturn(p.of, e.of, genericScope)
	case *Chan:
		e, ok := expected.(*Chan)
		if !ok {
			return newUnificationError(pattern, expected, fmt.Sprintf("expected channel type, got %s", expected))
		}
		return c.inferBindingsFromExpectedReturn(p.of, e.of, genericScope)
	case *Receiver:
		e, ok := expected.(*Receiver)
		if !ok {
			return newUnificationError(pattern, expected, fmt.Sprintf("expected receiver type, got %s", expected))
		}
		return c.inferBindingsFromExpectedReturn(p.of, e.of, genericScope)
	case *Sender:
		e, ok := expected.(*Sender)
		if !ok {
			return newUnificationError(pattern, expected, fmt.Sprintf("expected sender type, got %s", expected))
		}
		return c.inferBindingsFromExpectedReturn(p.of, e.of, genericScope)
	case *FunctionDef:
		e, ok := expected.(*FunctionDef)
		if !ok || len(p.Parameters) != len(e.Parameters) {
			return newUnificationError(pattern, expected, fmt.Sprintf("expected function type, got %s", expected))
		}
		for i := range p.Parameters {
			if p.Parameters[i].Mutable != e.Parameters[i].Mutable || p.Parameters[i].Own != e.Parameters[i].Own || p.Parameters[i].Variadic != e.Parameters[i].Variadic {
				return newUnificationError(pattern, expected, "function parameter metadata mismatch")
			}
			if err := c.inferBindingsFromExpectedReturn(p.Parameters[i].Type, e.Parameters[i].Type, genericScope); err != nil {
				return err
			}
		}
		return c.inferBindingsFromExpectedReturn(p.ReturnType, e.ReturnType, genericScope)
	default:
		if !c.areCompatible(expected, pattern) {
			return newUnificationError(pattern, expected, fmt.Sprintf("type mismatch: expected %s, got %s", pattern, expected))
		}
		return nil
	}
}

func variadicSpreadContainerElement(typ Type) (Type, Type, bool) {
	var containerType Type
	switch value := derefType(typ).(type) {
	case *MutableRef:
		containerType = derefType(value.Of())
	case *ForeignType:
		if value.Pointer {
			containerType = value.ValueForm()
		} else {
			containerType = value
		}
	case *List, *Slice:
		containerType = value
	default:
		return nil, nil, false
	}
	if containerType == nil {
		return nil, nil, false
	}
	switch container := containerType.(type) {
	case *List:
		return container.Of(), containerType, true
	case *Slice:
		return container.Of(), containerType, true
	case *ForeignType:
		if !container.Pointer && container.Elem != nil {
			return container.Elem, containerType, true
		}
	}
	return nil, containerType, false
}

func descriptorReferenceVariadicElement(typ Type) bool {
	typ = derefType(typ)
	var referent Type
	switch reference := typ.(type) {
	case *MutableRef:
		referent = derefType(reference.Of())
	case *ForeignType:
		if reference.Pointer {
			referent = reference.ValueForm()
		}
	}
	switch value := referent.(type) {
	case *List, *Slice, *Map:
		return true
	case *ForeignType:
		return value.Elem != nil || value.MapKey != nil || value.MapValue != nil
	default:
		return false
	}
}

func variadicSpreadWholeSliceAssignable(container Type, actualElement Type, expectedElement Type) bool {
	switch source := container.(type) {
	case *List, *Slice:
		return equalTypes(actualElement, expectedElement)
	case *ForeignType:
		if !equalTypes(actualElement, expectedElement) {
			return false
		}
		if source.GoType == nil {
			return true
		}
		sourceGoType := source.GoType
		if pointer, ok := sourceGoType.(*gotypes.Pointer); ok {
			sourceGoType = pointer.Elem()
		}
		underlying, ok := sourceGoType.Underlying().(*gotypes.Slice)
		return ok && gotypes.AssignableTo(sourceGoType, gotypes.NewSlice(underlying.Elem()))
	default:
		return false
	}
}

func (c *Checker) checkVariadicSpreadArgument(expr parse.Expression, expectedElement Type, genericScope *SymbolTable) Expression {
	var checked Expression
	c.withValueExprContext(func() {
		if firstUnresolvedCallTypeVar(expectedElement) == nil {
			switch value := expr.(type) {
			case *parse.ListLiteral:
				checked = c.checkExprAs(expr, MakeList(expectedElement))
				return
			case *parse.MutRef:
				if _, ok := value.Operand.(*parse.ListLiteral); ok {
					checked = c.checkExprAs(expr, MakeMutableRef(MakeList(expectedElement)))
					return
				}
			}
		}
		checked = c.checkExpr(expr)
	})
	if checked == nil {
		return nil
	}
	actualElement, container, ok := variadicSpreadContainerElement(checked.Type())
	if !ok {
		c.addDiagnostic(variadicSpreadDiagnostic{Kind: spreadRequiresSlice, Span: c.sourceSpan(expr.GetLocation()), Actual: checked.Type()}.build())
		return nil
	}

	if hasGenericsInType(actualElement) {
		c.addDiagnostic(variadicSpreadDiagnostic{Kind: spreadGenericElement, Span: c.sourceSpan(expr.GetLocation()), Expected: actualElement}.build())
		return nil
	}
	if genericScope != nil && hasGenericsInType(expectedElement) {
		if err := c.unifyTypes(expectedElement, actualElement, genericScope); err != nil {
			c.addDiagnostic(variadicSpreadDiagnostic{Kind: spreadTypeMismatch, Span: c.sourceSpan(expr.GetLocation()), Expected: derefType(expectedElement), Actual: actualElement}.build())
			return nil
		}
	}
	expectedElement = derefType(expectedElement)
	if hasGenericsInType(expectedElement) {
		c.addDiagnostic(variadicSpreadDiagnostic{Kind: spreadGenericElement, Span: c.sourceSpan(expr.GetLocation()), Expected: expectedElement}.build())
		return nil
	}
	if descriptorReferenceVariadicElement(expectedElement) {
		c.addDiagnostic(variadicSpreadDiagnostic{Kind: spreadUnsafeElementABI, Span: c.sourceSpan(expr.GetLocation()), Expected: expectedElement}.build())
		return nil
	}
	if !variadicSpreadWholeSliceAssignable(container, actualElement, expectedElement) {
		c.addDiagnostic(variadicSpreadDiagnostic{Kind: spreadTypeMismatch, Span: c.sourceSpan(expr.GetLocation()), Expected: expectedElement, Actual: actualElement}.build())
		return nil
	}
	return checked
}

// isTryOfConstructor reports whether the expression is `try` on a Result or
// a Maybe made where it is written, such as `try Result::err(e)`.
func isTryOfConstructor(try *parse.Try) bool {
	constructor, ok := try.Expression.(*parse.StaticFunction)
	if !ok {
		return false
	}
	target := constructor.Target.String()
	return target == "Result" || target == "Maybe"
}

func (c *Checker) checkAndProcessArguments(fnDef *FunctionDef, resolvedExprs []parse.Expression, fnDefCopy *FunctionDef, genericScope *SymbolTable, numOmittedArgs int, expectedReturn Type, callLocation parse.Location, tailSpread bool) ([]Expression, *FunctionDef) {
	// Create the full argument list including synthesized Maybe::new() calls for omitted arguments
	// Need to maintain parameter order, so use indexed assignment instead of appending
	totalArgs := len(fnDefCopy.Parameters)
	allExprs := make([]Expression, totalArgs)

	// Process provided arguments in source order even though named-argument
	// binding stores them by destination parameter index.
	providedOrder := make([]int, 0, len(resolvedExprs))
	for i, expr := range resolvedExprs {
		if expr != nil {
			providedOrder = append(providedOrder, i)
		}
	}
	slices.SortFunc(providedOrder, func(left, right int) int {
		leftPoint := resolvedExprs[left].GetLocation().Start
		rightPoint := resolvedExprs[right].GetLocation().Start
		if leftPoint.Row != rightPoint.Row {
			return leftPoint.Row - rightPoint.Row
		}
		return leftPoint.Col - rightPoint.Col
	})
	for _, i := range providedOrder {
		if genericScope != nil {
			origin := genericBindingOrigin{Span: c.sourceSpan(resolvedExprs[i].GetLocation()), Kind: "earlier argument"}
			genericScope.genericPendingOrigin = &origin
		}

		// Get the expected parameter type from the copy (which has fresh TypeVar instances for generics).
		// For generic functions, dereference to see bound generics from previous arguments.
		// derefType walks the type tree so List($T) becomes List(Int) if $T was bound to Int.
		// genericScope is nil for non-generic callees; testing it first skips
		// the type walk in hasGenerics, which is pure, for the common case.
		paramType := fnDefCopy.Parameters[i].Type
		if genericScope != nil && fnDef.hasGenerics() {
			paramType = derefType(paramType)
		}

		// Expected return context may make this parameter concrete enough for a
		// nested call without binding the real call scope before argument
		// inference. The real return constraint is applied after arguments.
		contextualParamType := paramType
		if genericScope != nil && expectedReturn != nil && hasUnresolvedGenericsFrom(paramType, genericScope.genericContext) {
			genericNames := make([]string, 0, len(*genericScope.genericContext))
			for name := range *genericScope.genericContext {
				genericNames = append(genericNames, name)
			}
			previewScope := c.createCallGenericScope(genericNames)
			previewDef := copyFunctionWithTypeVarMap(fnDefCopy, *previewScope.genericContext)
			for name, realTypeVar := range *genericScope.genericContext {
				if realTypeVar.bound && realTypeVar.actual != nil {
					_ = previewScope.bindGeneric(name, realTypeVar.actual)
				}
			}
			if c.inferBindingsFromExpectedReturn(previewDef.ReturnType, expectedReturn, previewScope) == nil {
				candidate := derefType(previewDef.Parameters[i].Type)
				if firstUnresolvedCallTypeVar(candidate) == nil {
					contextualParamType = candidate
				}
			}
		}

		if tailSpread && i == len(fnDefCopy.Parameters)-1 {
			checkedArg := c.checkVariadicSpreadArgument(resolvedExprs[i], paramType, genericScope)
			if checkedArg == nil {
				return nil, nil
			}
			allExprs[i] = checkedArg
			if genericScope != nil {
				genericScope.genericPendingOrigin = nil
			}
			continue
		}

		// For list, map, and tuple literals, use checkExprAs to infer type from context.
		// Anonymous functions also use checkExprAs so parameter types are inferred from
		// the (possibly bound) paramType.
		// For nullable parameters, use the inner type since literals can't be Maybe
		expectedType := descriptorArgumentExpectation(fnDefCopy.Parameters[i], contextualParamType, resolvedExprs[i])
		if maybeParam, isMaybe := contextualParamType.(*Maybe); isMaybe {
			_, isLiteralOrFunc := resolvedExprs[i].(*parse.ListLiteral)
			if !isLiteralOrFunc {
				_, isLiteralOrFunc = resolvedExprs[i].(*parse.MapLiteral)
			}
			if !isLiteralOrFunc {
				_, isLiteralOrFunc = resolvedExprs[i].(*parse.TupleLiteral)
			}
			if !isLiteralOrFunc {
				_, isLiteralOrFunc = resolvedExprs[i].(*parse.AnonymousFunction)
			}
			if !isLiteralOrFunc {
				isLiteralOrFunc = c.isGenericFunctionReference(resolvedExprs[i])
			}
			// For literals, anonymous functions, and generic function references
			// in Maybe parameters, use inner type
			if isLiteralOrFunc {
				expectedType = maybeParam.Of()
			}
		}

		var checkedArg Expression
		c.withValueExprContext(func() {
			switch arg := resolvedExprs[i].(type) {
			case *parse.ListLiteral, *parse.MapLiteral, *parse.TupleLiteral:
				if hasGenericsInType(expectedType) {
					checkedArg = c.checkExpr(resolvedExprs[i])
				} else {
					checkedArg = c.checkExprAsArgument(resolvedExprs[i], expectedType, fnDefCopy.Parameters[i])
				}
			case *parse.MutRef:
				// `mut <container literal>` at a reference parameter infers the
				// literal's shape from the referent type (ADR 0057).
				contextualLiteral := false
				if _, isRef := expectedType.(*MutableRef); isRef && firstUnresolvedCallTypeVar(expectedType) == nil {
					switch arg.Operand.(type) {
					case *parse.ListLiteral, *parse.MapLiteral:
						contextualLiteral = true
					}
				}
				if contextualLiteral {
					checkedArg = c.checkExprAsArgument(resolvedExprs[i], expectedType, fnDefCopy.Parameters[i])
				} else {
					checkedArg = c.checkExpr(resolvedExprs[i])
				}
			case *parse.AnonymousFunction:
				checkedArg = c.checkExprAsArgument(resolvedExprs[i], expectedType, fnDefCopy.Parameters[i])
			case *parse.NumLiteral, *parse.UnaryExpression:
				if _, isForeign := expectedType.(*ForeignType); !isForeign {
					if literal := c.checkNumericLiteralAs(resolvedExprs[i], expectedType); literal != nil {
						checkedArg = literal
						break
					}
				}
				// A literal for a nullable parameter takes the type inside it.
				if target := literalTargetType(resolvedExprs[i], expectedType); target != nil {
					checkedArg = c.checkExprAsArgument(resolvedExprs[i], target, fnDefCopy.Parameters[i])
					break
				}
				checkedArg = c.checkExpr(resolvedExprs[i])
			case *parse.Identifier, *parse.StaticProperty:
				// A generic function reference is instantiated from the
				// parameter's function type (issue #593). An untyped Go
				// constant takes the parameter's integer type when it can;
				// otherwise it is checked as before, so nullable argument
				// sugar still applies.
				if c.isGenericFunctionReference(resolvedExprs[i]) {
					checkedArg = c.checkExprAsArgument(resolvedExprs[i], expectedType, fnDefCopy.Parameters[i])
				} else if constant := c.checkUntypedGoConstantAs(resolvedExprs[i], expectedType); constant != nil {
					checkedArg = constant
				} else {
					checkedArg = c.checkExpr(resolvedExprs[i])
				}
			case *parse.FunctionCall, *parse.FunctionValueCall, *parse.StaticFunction, *parse.InstanceMethod:
				// A nested call gets parameter context only after receiver, explicit,
				// earlier-argument, or enclosing-return evidence has resolved this
				// call's variables. Enclosing declaration generics are safe context;
				// unresolved variables owned by this call are not.
				diagnosticCount := len(c.diagnostics)
				spansMark := c.spansMark()
				if genericScope != nil && hasUnresolvedGenericsFrom(expectedType, genericScope.genericContext) {
					partialContext := maskUnresolvedGenericsFrom(expectedType, genericScope.genericContext)
					checkedArg = c.checkExprAsArgument(resolvedExprs[i], partialContext, fnDefCopy.Parameters[i])
				} else {
					checkedArg = c.checkExprAsArgument(resolvedExprs[i], expectedType, fnDefCopy.Parameters[i])
				}
				// Nullable argument sugar also applies to computed call results. Try
				// the full Maybe context first so a call returning Maybe keeps it;
				// when that fails, retry against the inner type and wrap below.
				if checkedArg == nil {
					if maybeExpected, ok := expectedType.(*Maybe); ok {
						c.diagnostics = c.diagnostics[:diagnosticCount]
						c.spansTruncate(spansMark)
						checkedArg = c.checkExprAsArgument(resolvedExprs[i], maybeExpected.Of(), fnDefCopy.Parameters[i])
					}
				}
			case *parse.Try:
				// `try Result::err(e)` and `try Maybe::new()` have no value
				// of their own to say what type they are, so the parameter
				// says it, as an annotated binding would:
				// `found.or(try Result::err("none"))`.
				if isTryOfConstructor(arg) && firstUnresolvedCallTypeVar(expectedType) == nil && !hasGenericsInType(expectedType) {
					checkedArg = c.checkExprAsArgument(resolvedExprs[i], expectedType, fnDefCopy.Parameters[i])
				} else {
					checkedArg = c.checkExpr(resolvedExprs[i])
				}
			default:
				// A character literal takes the parameter's type where that
				// is a Byte, as it takes the type of an annotated binding.
				if target := literalTargetType(resolvedExprs[i], expectedType); target != nil {
					checkedArg = c.checkExprAsArgument(resolvedExprs[i], target, fnDefCopy.Parameters[i])
				} else {
					checkedArg = c.checkExpr(resolvedExprs[i])
				}
			}
		})

		checkedArg = descriptorArgument(fnDefCopy.Parameters[i], checkedArg)
		if checkedArg == nil {
			return nil, nil
		}
		if typeErasesInference(paramType) && c.rejectUnresolvedCallType(checkedArg.Type(), resolvedExprs[i].GetLocation()) {
			return nil, nil
		}
		if fnDefCopy.Parameters[i].Mutable && !isReferenceValued(checkedArg) {
			legacyMessage := fmt.Sprintf("Type mismatch: Expected %s, got %s", formatTypeForDisplay(fnDefCopy.Parameters[i].Type), formatTypeForDisplay(checkedArg.Type()))
			c.addIncorrectArgumentType(legacyMessage, fnDefCopy.Parameters[i].Type, checkedArg.Type(), resolvedExprs[i].GetLocation(), fnDefCopy.Parameters[i], true)
			return nil, nil
		}
		if expectedArray, ok := expectedType.(*FixedArray); ok {
			if literal, isLiteral := checkedArg.(*ListLiteral); isLiteral {
				if actualList, isList := literal.Type().(*List); isList {
					if len(literal.Elements) != expectedArray.length {
						c.addDiagnostic(fixedArrayLengthMismatchDiagnostic{Expected: expectedArray.length, Actual: len(literal.Elements), Span: c.sourceSpan(resolvedExprs[i].GetLocation())}.build())
						return nil, nil
					}
					arrayType := MakeFixedArray(actualList.Of(), expectedArray.length)
					literal._type = arrayType
					literal.ListType = arrayType
				}
			}
		}

		// Check if we need to wrap the argument in Maybe::new() for nullable parameters
		// If parameter is Maybe<T> and argument is T, wrap it
		if maybeParam, isMaybe := paramType.(*Maybe); isMaybe {
			argType := checkedArg.Type()
			_, argumentIsMaybe := argType.(*Maybe)
			if !argumentIsMaybe {
				// A concrete interface inner type is a conversion obligation, not
				// generic evidence. Preserve ownership before structural unification.
				if converted, ok := c.destinationConversion(maybeParam.Of(), checkedArg); ok {
					checkedArg = converted
				}
				argType = checkedArg.Type()
			}
			if !argType.equal(paramType) || !argumentIsMaybe {
				if genericScope != nil {
					if !argumentIsMaybe {
						if target, source, discardsReturn := discardingFunctionTypes(maybeParam.Of(), argType); discardsReturn {
							for paramIndex := range target.Parameters {
								if err := c.unifyTypes(target.Parameters[paramIndex].Type, source.Parameters[paramIndex].Type, genericScope); err != nil {
									c.addUnificationArgumentMismatch(err, paramType, argType, resolvedExprs[i].GetLocation(), fnDefCopy.Parameters[i], genericScope, fnDefCopy.Parameters[i].Type)
									return nil, nil
								}
							}
						} else if c.concreteArgumentCompatible(maybeParam.Of(), argType, genericScope) {
							// Already-determined inner type: a compatibility obligation.
						} else if err := c.unifyTypes(maybeParam.Of(), argType, genericScope); err != nil {
							c.addUnificationArgumentMismatch(err, paramType, argType, resolvedExprs[i].GetLocation(), fnDefCopy.Parameters[i], genericScope, fnDefCopy.Parameters[i].Type)
							return nil, nil
						}
						paramType = derefType(paramType)
						maybeParam = paramType.(*Maybe)
					}
					if target, source, ok := discardingFunctionTypes(maybeParam.Of(), checkedArg.Type()); ok {
						for paramIndex := range target.Parameters {
							if err := c.unifyTypes(target.Parameters[paramIndex].Type, source.Parameters[paramIndex].Type, genericScope); err != nil {
								c.addUnificationArgumentMismatch(err, paramType, checkedArg.Type(), resolvedExprs[i].GetLocation(), fnDefCopy.Parameters[i], genericScope, fnDefCopy.Parameters[i].Type)
								return nil, nil
							}
						}
					}
				}
				checkedArg = coerceDiscardingFunction(maybeParam.Of(), checkedArg)
				// Interface ownership and trait-reference projection must be
				// classified before wrapping the value in Maybe; after synthesis
				// the original reference provenance is hidden.
				if converted, ok := c.destinationConversion(maybeParam.Of(), checkedArg); ok {
					checkedArg = converted
				}
				// Check if argument type matches the inner Maybe type
				if c.areCompatible(maybeParam.Of(), checkedArg.Type()) {
					// Wrap non-Maybe value in Maybe::new()
					checkedArg = c.synthesizeMaybeSome(checkedArg, paramType)
				}
			}
		}

		// A parameter made concrete by explicit, receiver, earlier-argument, or
		// enclosing context can require a representation-bearing interface
		// conversion even in a generic call. Materialize it before unification so
		// the solved interface type validates without losing source ownership.
		if converted, ok := c.destinationConversion(paramType, checkedArg); ok {
			checkedArg = converted
		}

		// For generic functions, unify the argument type with the parameter type.
		// unifyTypes uses deref() to see bound generics and calls bindGeneric()
		// to mutate TypeVar instances in-place. This binds generics so that
		// subsequent arguments see bound types.
		if genericScope != nil && fnDef.hasGenerics() {
			discardCoerced := false
			if target, source, ok := discardingFunctionTypes(paramType, checkedArg.Type()); ok {
				for paramIndex := range target.Parameters {
					if err := c.unifyTypes(target.Parameters[paramIndex].Type, source.Parameters[paramIndex].Type, genericScope); err != nil {
						c.addUnificationArgumentMismatch(err, paramType, checkedArg.Type(), resolvedExprs[i].GetLocation(), fnDefCopy.Parameters[i], genericScope, fnDefCopy.Parameters[i].Type)
						return nil, nil
					}
				}
				checkedArg = coerceDiscardingFunction(paramType, checkedArg)
				discardCoerced = true
			}
			if !discardCoerced && !c.concreteArgumentCompatible(paramType, checkedArg.Type(), genericScope) {
				if err := c.unifyTypes(paramType, checkedArg.Type(), genericScope); err != nil {
					c.addUnificationArgumentMismatch(err, paramType, checkedArg.Type(), resolvedExprs[i].GetLocation(), fnDefCopy.Parameters[i], genericScope, fnDefCopy.Parameters[i].Type)
					return nil, nil
				}
			}
		} else {
			checkedArg = coerceDiscardingFunction(paramType, checkedArg)
			// Runtime interface conversion is representation-bearing even when
			// broad compatibility already accepts the nominal implementation.
			if converted, ok := c.destinationConversion(paramType, checkedArg); ok {
				checkedArg = converted
			} else if !c.argumentTypesCompatible(paramType, checkedArg.Type(), fnDefCopy.Parameters[i]) {
				legacyMessage := typeMismatch(paramType, checkedArg.Type())
				c.addIncorrectArgumentType(legacyMessage, paramType, checkedArg.Type(), resolvedExprs[i].GetLocation(), fnDefCopy.Parameters[i], false)
				return nil, nil
			}
		}

		// Generic inference can turn an unresolved parameter into an
		// interface destination that preserves reference identity. Ordinary
		// value destinations never implicitly read a referent (ADR 0057).
		solvedParamType := derefType(fnDefCopy.Parameters[i].Type)
		if converted, ok := c.destinationConversion(solvedParamType, checkedArg); ok {
			checkedArg = converted
		}
		paramType = solvedParamType
		// A generic parameter bound by an earlier argument to a pointer to
		// one C struct, given a pointer to another (ADR 0135).
		c.warnCPointerMismatch(paramType, checkedArg.Type(), resolvedExprs[i].GetLocation())

		// Check mutable-reference constraints if needed. A mutable parameter
		// requires an addressable mutable place; a call-site `mut` marker no longer
		// requests a defensive copy.
		if genericScope != nil {
			genericScope.genericPendingOrigin = nil
		}

		if fnDefCopy.Parameters[i].Mutable {
			// A reference destination accepts only an actual reference value
			// (ADR 0057).
			if !isReferenceValued(checkedArg) || foreignScalarNarrows(paramType, checkedArg.Type()) || foreignScalarWidens(paramType, checkedArg.Type()) {
				legacyMessage := fmt.Sprintf("Type mismatch: Expected %s, got %s", formatTypeForDisplay(fnDefCopy.Parameters[i].Type), formatTypeForDisplay(checkedArg.Type()))
				c.addIncorrectArgumentType(legacyMessage, fnDefCopy.Parameters[i].Type, checkedArg.Type(), resolvedExprs[i].GetLocation(), fnDefCopy.Parameters[i], true)
				return nil, nil
			}
			allExprs[i] = checkedArg
		} else {
			allExprs[i] = checkedArg
		}
	}

	// An omitted trailing Go variadic argument stays omitted: the generated
	// call simply passes nothing for the variadic tail.
	if len(allExprs) > 0 && allExprs[len(allExprs)-1] == nil && fnDefCopy.Parameters[len(allExprs)-1].Variadic {
		allExprs = allExprs[:len(allExprs)-1]
	}

	// Fill in synthesized Maybe::new() calls for omitted arguments
	for i := range allExprs {
		if allExprs[i] == nil {
			paramType := fnDefCopy.Parameters[i].Type
			if genericScope != nil && fnDef.hasGenerics() {
				paramType = derefType(paramType)
			}
			allExprs[i] = c.synthesizeMaybeNone(paramType)
		}
	}

	if genericScope != nil && expectedReturn != nil && !c.concreteReturnCompatible(expectedReturn, fnDefCopy.ReturnType, genericScope) {
		if err := c.inferBindingsFromExpectedReturn(fnDefCopy.ReturnType, expectedReturn, genericScope); err != nil {
			c.addExpectedReturnConflict(expectedReturn, derefType(fnDefCopy.ReturnType), callLocation, genericScope, fnDefCopy.ReturnType)
			return nil, nil
		}
	}

	// Result/Maybe and_then adapters may have no success value on any path
	// (Result::err / Maybe::new). Void is the concrete, unobservable success
	// type for that adapter case.
	if genericScope != nil && fnDef.DefaultVoidGeneric != "" {
		if typeVar := (*genericScope.genericContext)[fnDef.DefaultVoidGeneric]; typeVar != nil && (!typeVar.bound || typeVar.actual == nil) {
			_ = genericScope.bindGeneric(fnDef.DefaultVoidGeneric, Void)
		}
	}

	// Calls with explicit ownership metadata must be complete before AIR.
	// Recursively inspect bindings so a parent cannot hide an unresolved child
	// call variable behind an apparently bound variable.
	if genericScope != nil && !fnDef.DeferCallCompleteness {
		for _, name := range slices.Sorted(maps.Keys(*genericScope.genericContext)) {
			if unresolved := firstUnresolvedCallTypeVar((*genericScope.genericContext)[name]); unresolved != nil {
				c.addDiagnostic(unresolvedGenericDiagnostic{Generic: unresolved.String(), Span: c.sourceSpan(callLocation)}.build())
				return nil, nil
			}
		}
		for _, arg := range allExprs {
			if arg != nil {
				if unresolved := firstUnresolvedCallTypeVar(arg.Type()); unresolved != nil {
					c.addDiagnostic(unresolvedGenericDiagnostic{Generic: unresolved.String(), Span: c.sourceSpan(callLocation)}.build())
					return nil, nil
				}
			}
		}
	}

	var resolvedGenericBindings map[string]Type
	if genericScope != nil {
		resolvedGenericBindings = genericScope.getGenericBindings()
		genericParams := callGenericParamsForFunction(fnDef)
		genericArgs := make([]Type, len(genericParams))
		for i, param := range genericParams {
			genericArgs[i] = resolvedGenericBindings[param]
		}
		if param, actual, invalid := mutableGenericTraitArgument([]Type{fnDef}, genericParams, genericArgs); invalid {
			legacy := fmt.Sprintf("Type argument %s cannot be used for $%s in %s: direct mutable generic parameters cannot specialize to an Ard trait", actual, param, fnDef.Name)
			c.addInvalidFunctionTypeArguments(fnDef.Name, len(genericParams), len(genericArgs), true, callLocation, legacy)
			return nil, nil
		}
	}
	c.recordGenericConstraintCall(fnDef, resolvedGenericBindings, callLocation)

	// Finalize generic resolution by creating the specialized function
	var fnToUse *FunctionDef
	if genericScope != nil {
		bindings := resolvedGenericBindings

		if len(bindings) == 0 {
			// No generics were bound from arguments. A receiver specialization
			// may still have pre-bound generics, as with Box<T>.get().
			if len(fnDefCopy.GenericBindings) == 0 {
				fnDefCopy.GenericBindings = inferGenericBindingsFromFunction(fnDef, fnDefCopy)
			}
			if len(fnDefCopy.GenericBindings) > 0 {
				fnToUse = fnDefCopy
			} else {
				fnToUse = fnDef
			}
		} else {
			// Create specialized function with resolved generics
			fnToUse = specializeFunctionSignature(fnDefCopy, bindings)
		}
	} else {
		fnToUse = fnDef
	}

	if fnToUse != nil {
		if derefFn, ok := derefType(fnToUse).(*FunctionDef); ok {
			fnToUse = derefFn
		}
	}

	return allExprs, fnToUse
}

type functionTypeArgumentError struct {
	Name          string
	Expected      int
	Actual        int
	TakesTypeArgs bool
	Message       string
}

func (e *functionTypeArgumentError) Error() string { return e.Message }

type genericFunctionBindingError struct {
	Function string
	Cause    error
}

func (e *genericFunctionBindingError) Error() string { return e.Cause.Error() }

func (c *Checker) addGenericFunctionResolutionError(err error, location parse.Location) {
	switch typed := err.(type) {
	case *functionTypeArgumentError:
		c.addInvalidFunctionTypeArguments(typed.Name, typed.Expected, typed.Actual, typed.TakesTypeArgs, location, typed.Message)
	case *genericFunctionBindingError:
		expected, actual := unificationDiagnosticTypes(typed.Cause, Void, Void)
		c.addUnificationTypeMismatch(typed.Cause, expected, actual, location)
	}
}

type unificationError struct {
	Expected, Actual Type
	Legacy           string
}

func (e *unificationError) Error() string { return e.Legacy }

func newUnificationError(expected, actual Type, legacy string) error {
	return &unificationError{Expected: expected, Actual: actual, Legacy: legacy}
}

// unifyTypes performs type unification for generic function arguments.
// It recursively walks the type tree, binding generics to concrete types.
// When expected is a TypeVar (generic parameter), bindGeneric mutates the TypeVar in-place
// with the concrete type, making the binding immediately visible to all callers.
// This enables single-pass argument checking where later arguments see bindings from earlier ones.
func unificationDiagnosticTypes(err error, expected, actual Type) (Type, Type) {
	switch typed := err.(type) {
	case *unificationError:
		return typed.Expected, typed.Actual
	case *genericBindingConflictError:
		return typed.Existing, typed.Incoming
	case *genericOccursCheckError:
		return &TypeVar{name: typed.Name}, typed.Incoming
	default:
		return expected, actual
	}
}

func (c *Checker) addUnificationTypeMismatch(err error, expected, actual Type, location parse.Location) {
	expected, actual = unificationDiagnosticTypes(err, expected, actual)
	c.addDiagnostic(c.buildTypeMismatch(typeMismatchDiagnostic{Expected: expected, Actual: actual, ActualSpan: c.sourceSpan(location), LegacyMessage: err.Error()}))
}

func (c *Checker) addExpectedReturnConflict(expected, actual Type, location parse.Location, genericScope *SymbolTable, returnPattern Type) {
	diagnostic := c.buildTypeMismatch(typeMismatchDiagnostic{
		Expected:    expected,
		Actual:      actual,
		ActualSpan:  c.sourceSpan(location),
		Expectation: c.expectedCallExpectation,
	})

	patternNames := map[string]bool{}
	extractGenericNames(returnPattern, patternNames)
	var establishing *DiagnosticLabel
	for _, name := range slices.Sorted(maps.Keys(patternNames)) {
		origin, hasOrigin := genericScope.genericOrigins[name]
		typeVar := (*genericScope.genericContext)[name]
		if hasOrigin && typeVar != nil && typeVar.bound && deref(typeVar.actual).equal(actual) {
			label := DiagnosticLabel{Span: origin.Span, Message: fmt.Sprintf("%s establishes `$%s` as `%s`", origin.Kind, name, actual)}
			establishing = &label
			break
		}
	}

	if c.expectedCallExpectation != nil && len(diagnostic.Secondary) > 0 {
		callLabel := diagnostic.Primary
		diagnostic.Primary = diagnostic.Secondary[0]
		diagnostic.Secondary = diagnostic.Secondary[1:]
		if establishing != nil {
			diagnostic.Secondary = append(diagnostic.Secondary, *establishing)
		}
		diagnostic.Secondary = append(diagnostic.Secondary, callLabel)
	} else if establishing != nil {
		diagnostic.Secondary = append([]DiagnosticLabel{*establishing}, diagnostic.Secondary...)
	}
	c.addDiagnostic(diagnostic)
}

func (c *Checker) addUnificationArgumentMismatch(err error, expected, actual Type, location parse.Location, parameter Parameter, genericScope *SymbolTable, parameterPattern Type) {
	// A structural mismatch is located somewhere inside the parameter type,
	// but the labels describe the whole argument and the whole parameter, so
	// they keep the full types (`&mut Plain` vs `&mut Box<$T>`). The mismatched
	// component still decides which earlier binding to point at.
	mismatchedExpected, _ := unificationDiagnosticTypes(err, expected, actual)
	if _, structural := err.(*unificationError); structural {
		expected = derefType(expected)
	} else {
		expected, actual = unificationDiagnosticTypes(err, expected, actual)
	}
	var related []DiagnosticLabel
	if genericScope != nil {
		if conflict, ok := err.(*genericBindingConflictError); ok {
			if origin, exists := genericScope.genericOrigins[conflict.Name]; exists {
				related = append(related, DiagnosticLabel{Span: origin.Span, Message: fmt.Sprintf("%s establishes `$%s` as `%s`", origin.Kind, conflict.Name, conflict.Existing)})
			}
		} else {
			patternNames := map[string]bool{}
			extractGenericNames(parameterPattern, patternNames)
			for _, name := range slices.Sorted(maps.Keys(patternNames)) {
				origin, hasOrigin := genericScope.genericOrigins[name]
				typeVar := (*genericScope.genericContext)[name]
				if hasOrigin && typeVar != nil && typeVar.bound && deref(typeVar.actual).equal(mismatchedExpected) {
					related = append(related, DiagnosticLabel{Span: origin.Span, Message: fmt.Sprintf("%s establishes `$%s` as `%s`", origin.Kind, name, mismatchedExpected)})
					break
				}
			}
		}
	}
	c.addIncorrectArgumentType(err.Error(), expected, actual, location, parameter, false, related...)
}

// concreteArgumentCompatible reports whether an argument satisfies a generic
// call's parameter whose type is already fully determined by explicit type
// arguments, the receiver, earlier arguments, or its declaration. Such a
// parameter carries a compatibility obligation rather than a unification
// constraint (ADR 0055), so it accepts the same arguments as a non-generic
// parameter of that type: Maybe::new<Event>(Shutdown{}), id<Event>(Shutdown{}).
// Nothing is left to bind, so accepting here never skips inference evidence;
// an incompatible argument still goes through unification for its diagnostic.
func (c *Checker) concreteArgumentCompatible(paramType Type, argType Type, genericScope *SymbolTable) bool {
	if hasUnresolvedGenericsFrom(paramType, genericScope.genericContext) || firstUnresolvedCallTypeVar(paramType) != nil || firstUnresolvedCallTypeVar(argType) != nil {
		return false
	}
	return c.areCompatible(paramType, argType)
}

// concreteReturnCompatible reports whether a generic call's return type is
// already fully determined by the receiver, explicit type arguments, or the
// arguments, and is compatible with the contextual expected type. The
// expected return then carries a compatibility obligation rather than a
// unification constraint (ADR 0055): it has nothing left to bind, so a result
// such as `[R]` flows into an `Any` or trait destination exactly as the same
// result of a non-generic call does. An incompatible result still goes
// through expected-return inference for its conflict diagnostic.
func (c *Checker) concreteReturnCompatible(expected Type, returnType Type, genericScope *SymbolTable) bool {
	returnType = derefType(returnType)
	if hasUnresolvedGenericsFrom(returnType, genericScope.genericContext) || firstUnresolvedCallTypeVar(returnType) != nil {
		return false
	}
	return c.areCompatible(expected, returnType)
}

func (c *Checker) unifyTypes(expected Type, actual Type, genericScope *SymbolTable) error {
	expected = deref(expected)
	actual = deref(actual)
	// A non-returning expression never produces a value and therefore provides
	// no evidence for generic inference. Other arguments or return context may
	// still bind the expected generic. An already reported failure provides no
	// evidence either (ADR 0074).
	if IsNever(actual) || IsInvalid(actual) || IsInvalid(expected) {
		return nil
	}

	switch expectedType := expected.(type) {
	case *TypeVar:
		// Only variables owned by this inference scope may be bound. An
		// enclosing declaration generic is rigid evidence, not another name in
		// the call-local scope.
		if genericScope != nil && genericScope.genericContext != nil {
			if local, ok := (*genericScope.genericContext)[expectedType.name]; ok && local == expectedType {
				return genericScope.bindGeneric(expectedType.name, actual)
			}
		}
		if !validationEqualTypes(expectedType, actual) {
			return newUnificationError(expected, actual, fmt.Sprintf("type mismatch: expected %s, got %s", expected, actual))
		}
		return nil
	case *FunctionDef:
		// Function type unification
		var actualParams []Parameter
		var actualReturnType Type

		if actualFn, ok := actual.(*FunctionDef); ok {
			actualParams = actualFn.Parameters
			actualReturnType = actualFn.ReturnType
		} else {
			return newUnificationError(expected, actual, fmt.Sprintf("expected function, got %s", actual))
		}

		// Check parameter count
		if len(expectedType.Parameters) != len(actualParams) {
			return newUnificationError(expected, actual, "parameter count mismatch")
		}

		// Unify parameters and preserve callable metadata.
		for i, expectedParam := range expectedType.Parameters {
			if expectedParam.Mutable != actualParams[i].Mutable || expectedParam.Own != actualParams[i].Own || expectedParam.Variadic != actualParams[i].Variadic {
				return newUnificationError(expected, actual, "function parameter metadata mismatch")
			}
			if err := c.unifyTypes(expectedParam.Type, actualParams[i].Type, genericScope); err != nil {
				return err
			}
		}

		// Unify return types
		return c.unifyTypes(expectedType.ReturnType, actualReturnType, genericScope)
	case *Result:
		if actualResult, ok := actual.(*Result); ok {
			if err := c.unifyTypes(expectedType.val, actualResult.val, genericScope); err != nil {
				return err
			}
			return c.unifyTypes(expectedType.err, actualResult.err, genericScope)
		}
		return newUnificationError(expected, actual, fmt.Sprintf("expected result type, got %T", actual))
	case *Tuple:
		actualTuple, ok := actual.(*Tuple)
		if !ok || len(expectedType.elements) != len(actualTuple.elements) {
			return newUnificationError(expected, actual, fmt.Sprintf("expected %s, got %s", expected, actual))
		}
		for i := range expectedType.elements {
			if err := c.unifyTypes(expectedType.elements[i], actualTuple.elements[i], genericScope); err != nil {
				return err
			}
		}
		return nil
	case *Maybe:
		if actualMaybe, ok := actual.(*Maybe); ok {
			return c.unifyTypes(expectedType.of, actualMaybe.of, genericScope)
		}
		return newUnificationError(expected, actual, fmt.Sprintf("expected maybe type, got %T", actual))
	case *List:
		if actualList, ok := actual.(*List); ok {
			return c.unifyTypes(expectedType.of, actualList.of, genericScope)
		}
		return newUnificationError(expected, actual, fmt.Sprintf("expected list type, got %T", actual))
	case *Slice:
		if actualSlice, ok := actual.(*Slice); ok {
			return c.unifyTypes(expectedType.of, actualSlice.of, genericScope)
		}
		return newUnificationError(expected, actual, fmt.Sprintf("expected slice type, got %T", actual))
	case *FixedArray:
		if actualArray, ok := actual.(*FixedArray); ok && expectedType.length == actualArray.length {
			return c.unifyTypes(expectedType.of, actualArray.of, genericScope)
		}
		return newUnificationError(expected, actual, fmt.Sprintf("expected fixed array type, got %T", actual))
	case *Map:
		if actualMap, ok := actual.(*Map); ok {
			if err := c.unifyTypes(expectedType.key, actualMap.key, genericScope); err != nil {
				return err
			}
			return c.unifyTypes(expectedType.value, actualMap.value, genericScope)
		}
		return newUnificationError(expected, actual, fmt.Sprintf("expected map type, got %T", actual))
	case *MutableRef:
		if actualRef, ok := actual.(*MutableRef); ok {
			return c.unifyTypes(expectedType.of, actualRef.of, genericScope)
		}
		return newUnificationError(expected, actual, fmt.Sprintf("expected mutable reference, got %T", actual))
	case *Chan:
		if actualChannel, ok := actual.(*Chan); ok {
			return c.unifyTypes(expectedType.of, actualChannel.of, genericScope)
		}
		return newUnificationError(expected, actual, fmt.Sprintf("expected channel type, got %T", actual))
	case *Receiver:
		if act, ok := actual.(*Receiver); ok {
			return c.unifyTypes(expectedType.of, act.of, genericScope)
		}
		return newUnificationError(expected, actual, fmt.Sprintf("expected receiver type, got %T", actual))
	case *Sender:
		if act, ok := actual.(*Sender); ok {
			return c.unifyTypes(expectedType.of, act.of, genericScope)
		}
		return newUnificationError(expected, actual, fmt.Sprintf("expected sender type, got %T", actual))
	case *StructDef:
		actualStruct, ok := actual.(*StructDef)
		if !ok || expectedType.Name != actualStruct.Name || namedTypeOwnersDiffer(expectedType.ModulePath, actualStruct.ModulePath) || len(expectedType.TypeArgs) != len(actualStruct.TypeArgs) {
			return newUnificationError(expected, actual, fmt.Sprintf("type mismatch: expected %s, got %s", expected, actual))
		}
		for i := range expectedType.TypeArgs {
			if err := c.unifyTypes(expectedType.TypeArgs[i], actualStruct.TypeArgs[i], genericScope); err != nil {
				return err
			}
		}
		return nil
	case *ForeignType:
		actualForeign, ok := actual.(*ForeignType)
		if !ok || expectedType.Target != actualForeign.Target || expectedType.Namespace != actualForeign.Namespace || expectedType.Name != actualForeign.Name || expectedType.Pointer != actualForeign.Pointer || len(expectedType.TypeArgs) != len(actualForeign.TypeArgs) {
			return newUnificationError(expected, actual, fmt.Sprintf("type mismatch: expected %s, got %s", expected, actual))
		}
		for i := range expectedType.TypeArgs {
			if err := c.unifyTypes(expectedType.TypeArgs[i], actualForeign.TypeArgs[i], genericScope); err != nil {
				return err
			}
		}
		return nil
	case *Union:
		actualUnion, ok := actual.(*Union)
		if !ok || expectedType.Name != actualUnion.Name || expectedType.ModulePath != actualUnion.ModulePath || len(expectedType.Types) != len(actualUnion.Types) {
			return newUnificationError(expected, actual, fmt.Sprintf("type mismatch: expected %s, got %s", expected, actual))
		}
		for i := range expectedType.Types {
			if err := c.unifyTypes(expectedType.Types[i], actualUnion.Types[i], genericScope); err != nil {
				return err
			}
		}
		return nil
	default:
		// Concrete and declaration-owned types must match without inference
		// wildcard semantics.
		if !validationEqualTypes(expected, actual) {
			return newUnificationError(expected, actual, fmt.Sprintf("type mismatch: expected %s, got %s", expected, actual))
		}
		return nil
	}
}

type argumentBindingError struct {
	Kind      argumentBindingDiagnosticKind
	Name      string
	Location  parse.Location
	Previous  *parse.Location
	Parameter *Parameter
}

func (c *Checker) addArgumentBindingError(err *argumentBindingError, fallback parse.Location) {
	if err.Parameter != nil {
		c.addDiagnostic(missingArgumentDiagnostic{Parameter: *err.Parameter, Span: c.sourceSpan(fallback)}.build())
		return
	}
	location := err.Location
	if location == (parse.Location{}) {
		location = fallback
	}
	var previous *SourceSpan
	if err.Previous != nil {
		span := c.sourceSpan(*err.Previous)
		previous = &span
	}
	c.addDiagnostic(argumentBindingDiagnostic{
		Kind:         err.Kind,
		Name:         err.Name,
		Span:         c.sourceSpan(location),
		PreviousSpan: previous,
	}.build())
}

func (c *Checker) rejectSpreadForFixedCall(args []parse.Argument) bool {
	for _, arg := range args {
		if arg.Spread {
			c.addDiagnostic(variadicSpreadDiagnostic{Kind: spreadRequiresVariadic, Span: c.sourceSpan(arg.EllipsisLocation)}.build())
			return true
		}
	}
	return false
}

// checkOwnershipMarkers checks each argument's `move` marker against the
// parameter it binds to (ADR 0095): a binding given to an `own` parameter is
// written `move name`, and no other argument is. A value that is not a
// binding, such as a literal or a call's result, has nothing to give up and
// needs no marker. Arguments that bind to no parameter are left to argument
// binding to report.
func (c *Checker) checkOwnershipMarkers(args []parse.Argument, fnDef *FunctionDef) {
	params := fnDef.Parameters
	positional := 0
	for _, arg := range args {
		var param *Parameter
		if arg.Name == "" {
			if positional < len(params) {
				param = &params[positional]
			}
			positional++
		} else {
			for i := range params {
				if params[i].Name == arg.Name {
					param = &params[i]
					break
				}
			}
		}
		if param == nil {
			continue
		}
		if arg.Move {
			if !param.Own {
				marker := ownershipMarkerDiagnostic{Span: c.sourceSpan(arg.MoveLocation)}
				name, named := arg.Value.(*parse.Identifier)
				if !param.Keeps || !c.singleOwnerValues() || !named {
					c.addDiagnostic(marker.build())
					continue
				}
				// The method takes the binding without `move`, which builds
				// only for a binding the function owns and does not use
				// again; a copy builds for any.
				marker.Keeper, marker.Name, marker.Copy = fnDef.Name, name.Name, true
				sym, found := c.scope.get(name.Name)
				if !found || !c.ownsOutright(arg.Value) || c.loopSince(name.Name) {
					c.addDiagnostic(marker.build())
					continue
				}
				plain := marker.build()
				marker.Copy = false
				c.adviseUnlessUsed(sym, arg.Value.GetLocation().End, marker.build(), plain)
			}
			continue
		}
		if !param.Own {
			continue
		}
		name, ok := arg.Value.(*parse.Identifier)
		if !ok {
			continue
		}
		// A function or type name is not a binding that can be given up.
		sym, origin, found := c.scope.origin(name.Name)
		if found && (sym.callableDeclaration != nil || sym.typeDeclaration) {
			continue
		}
		marker := ownershipMarkerDiagnostic{Missing: true, Name: name.Name, Span: c.sourceSpan(arg.GetLocation())}
		if found && c.singleOwnerValues() {
			// Without the collector a binding the function cannot give up
			// is refused when it is moved, so `move` is not the advice.
			// With it, `move` of any binding is accepted.
			if kept := keptFrom(name.Name, sym, origin); kept != nil {
				marker.Kept, marker.Walks, marker.Other = kept.kept, kept.walks, kept.other
				if kept.name != name.Name {
					marker.Of = kept.name
				}
				if marker.Other {
					// `for own` holds while what the loop walks is not
					// used again; `own` while the function is not used as
					// a value, whose type it would change.
					given := marker.build()
					marker.Other = false
					plain := marker.build()
					switch {
					case kept.kept == keptByLoop && sym.walked != nil:
						c.adviseUnlessUsed(sym.walked, sym.walkedEnd, given, plain)
					case kept.kept == keptByCaller && sym.ofFunction != "" && c.functionValues[sym.ofFunction]:
						c.addDiagnostic(plain)
					case kept.kept == keptByCaller && sym.ofFunction != "":
						c.adviseUnlessUsed(functionValueKey(sym.ofFunction), parse.Point{}, given, plain)
					default:
						c.addDiagnostic(given)
					}
					continue
				}
			}
		}
		c.addDiagnostic(marker.build())
	}
}

// keptFrom returns who keeps the binding name, which resolves to sym declared
// where origin says, when the function cannot give it up: a module binding,
// a binding of an enclosing function a closure reads, a parameter the
// caller keeps, a name a `for` loop binds to part of what it walks, or a
// name a pattern binds to part of one of those. It returns nil for a
// binding the function owns.
func keptFrom(name string, sym *Symbol, origin bindingOrigin) *keptBinding {
	switch {
	case origin == originModule:
		return &keptBinding{name: name, kept: keptByModule}
	case origin == originCaptured:
		return &keptBinding{name: name, kept: keptByEnclosingFunction}
	case sym.partOf != nil:
		return sym.partOf
	case sym.borrowedParameter:
		return &keptBinding{name: name, kept: keptByCaller, other: !sym.fixedParameter}
	case sym.loopWalks != "":
		return &keptBinding{name: name, kept: keptByLoop, walks: sym.loopWalks, other: sym.walksOwned}
	}
	return nil
}

// ownsOutright reports whether e names a binding the function owns, which
// `for own` can take: not a parameter, a module binding, a capture, a
// pointer, or a part of something else.
func (c *Checker) ownsOutright(e parse.Expression) bool {
	name, ok := e.(*parse.Identifier)
	if !ok {
		return false
	}
	sym, origin, found := c.scope.origin(name.Name)
	if !found || origin != originLocal || sym.callableDeclaration != nil || sym.typeDeclaration || sym.reference || isReferenceType(sym.Type) {
		return false
	}
	return keptFrom(name.Name, sym, origin) == nil && !sym.isParameter
}

// keptSubject returns who keeps what a match matches, when it is a binding
// the function cannot give up (keptFrom): the names its patterns bind are
// parts of it.
func (c *Checker) keptSubject(subject parse.Expression) *keptBinding {
	name, ok := subject.(*parse.Identifier)
	if !ok || !c.singleOwnerValues() {
		return nil
	}
	sym, origin, found := c.scope.origin(name.Name)
	if !found || sym.callableDeclaration != nil || sym.typeDeclaration {
		return nil
	}
	return keptFrom(name.Name, sym, origin)
}

// resolveCallArguments preserves a final spread argument until call checking has
// validated its referenced outer slice. Ordinary calls retain named-argument
// binding through resolveArguments, which also returns the order the
// arguments are written in (see argumentOrder).
func (c *Checker) resolveCallArguments(args []parse.Argument, fnDef *FunctionDef, location parse.Location) ([]parse.Expression, []int, bool, bool) {
	c.checkOwnershipMarkers(args, fnDef)
	spreadIndex := -1
	for i, arg := range args {
		if arg.Spread {
			if spreadIndex >= 0 {
				c.addDiagnostic(variadicSpreadDiagnostic{Kind: spreadMixedTail, Span: c.sourceSpan(arg.EllipsisLocation)}.build())
				return nil, nil, false, false
			}
			spreadIndex = i
		}
	}
	if spreadIndex < 0 {
		resolved, order, err := c.resolveArguments(args, fnDef.Parameters)
		if err != nil {
			c.addArgumentBindingError(err, location)
			return nil, nil, false, false
		}
		return resolved, order, false, true
	}
	if spreadIndex != len(args)-1 {
		c.addDiagnostic(variadicSpreadDiagnostic{Kind: spreadMustBeFinal, Span: c.sourceSpan(args[spreadIndex].EllipsisLocation)}.build())
		return nil, nil, false, false
	}
	for _, arg := range args {
		if arg.Name != "" {
			c.addDiagnostic(variadicSpreadDiagnostic{Kind: spreadNamedArgument, Span: c.sourceSpan(arg.GetLocation())}.build())
			return nil, nil, false, false
		}
	}
	if fnDef == nil || len(fnDef.Parameters) == 0 || !fnDef.Parameters[len(fnDef.Parameters)-1].Variadic {
		c.addDiagnostic(variadicSpreadDiagnostic{Kind: spreadRequiresVariadic, Span: c.sourceSpan(args[spreadIndex].EllipsisLocation)}.build())
		return nil, nil, false, false
	}
	fixedCount := len(fnDef.Parameters) - 1
	providedFixed := len(args) - 1
	if providedFixed < fixedCount {
		c.addDiagnostic(variadicSpreadDiagnostic{Kind: spreadMissingFixed, Span: c.sourceSpan(args[spreadIndex].GetLocation())}.build())
		return nil, nil, false, false
	}
	if providedFixed > fixedCount {
		c.addDiagnostic(variadicSpreadDiagnostic{Kind: spreadMixedTail, Span: c.sourceSpan(args[spreadIndex].GetLocation())}.build())
		return nil, nil, false, false
	}
	resolved := make([]parse.Expression, len(args))
	for i := range args {
		resolved[i] = args[i].Value
	}
	return resolved, nil, true, true
}

// resolveArguments converts unified argument list to positional arguments.
// With named arguments it also returns their argumentOrder.
func (c *Checker) resolveArguments(args []parse.Argument, params []Parameter) ([]parse.Expression, []int, *argumentBindingError) {
	var positionalArgs []parse.Argument
	var namedArgs []parse.Argument
	for _, arg := range args {
		if arg.Name == "" {
			positionalArgs = append(positionalArgs, arg)
		} else {
			namedArgs = append(namedArgs, arg)
		}
	}

	if len(namedArgs) == 0 {
		result := make([]parse.Expression, len(positionalArgs))
		for i := range positionalArgs {
			result[i] = positionalArgs[i].Value
		}
		return result, nil, nil
	}

	paramMap := make(map[string]int)
	for i, param := range params {
		paramMap[param.Name] = i
	}
	result := make([]parse.Expression, len(params))
	used := make([]bool, len(params))
	usedAt := make([]parse.Location, len(params))

	for i, arg := range positionalArgs {
		if i >= len(params) {
			return nil, nil, &argumentBindingError{Kind: tooManyPositionalArguments, Location: arg.GetLocation()}
		}
		result[i] = arg.Value
		used[i] = true
		usedAt[i] = arg.GetLocation()
	}

	// Positional arguments precede named ones, so the written order starts
	// with the positional parameters in order.
	order := make([]int, len(positionalArgs), len(params))
	for i := range positionalArgs {
		order[i] = i
	}
	for _, namedArg := range namedArgs {
		paramIndex, exists := paramMap[namedArg.Name]
		if !exists {
			return nil, nil, &argumentBindingError{Kind: unknownNamedArgument, Name: namedArg.Name, Location: namedArg.GetLocation()}
		}
		if used[paramIndex] {
			previous := usedAt[paramIndex]
			return nil, nil, &argumentBindingError{Kind: duplicateArgument, Name: namedArg.Name, Location: namedArg.GetLocation(), Previous: &previous}
		}
		result[paramIndex] = namedArg.Value
		used[paramIndex] = true
		usedAt[paramIndex] = namedArg.GetLocation()
		order = append(order, paramIndex)
	}

	for i, param := range params {
		if !used[i] && !callableParameterOmittable(params, i) {
			parameter := param
			return nil, nil, &argumentBindingError{Name: param.Name, Parameter: &parameter}
		}
	}
	return result, argumentOrder(order, used), nil
}

// argumentOrder completes the parameter indexes of the written arguments,
// in the order they are written, with the omitted parameters, which the call
// fills in after them. It returns nil when the result is parameter order, so
// a call records an order (ArgOrder) only when named arguments change it.
func argumentOrder(written []int, used []bool) []int {
	for i := range used {
		if !used[i] {
			written = append(written, i)
		}
	}
	for i, param := range written {
		if param != i {
			return written
		}
	}
	return nil
}

// buildComparison builds a comparison expression node from two operands and an operator
// It returns the appropriate typed comparison node (IntGreater, FloatLess, etc.)
func (c *Checker) buildComparison(leftExpr parse.Expression, op parse.Operator, rightExpr parse.Expression) Expression {
	left := c.checkExpr(leftExpr)
	right := c.checkExpr(rightExpr)
	if left == nil || right == nil {
		return nil
	}

	// Allow Enum vs Int comparisons
	operator := comparisonOperatorText(op)
	if !c.areTypesComparable(left.Type(), right.Type()) {
		c.addInvalidRelational(operator, left, right, leftExpr.GetLocation(), rightExpr.GetLocation(), "Cannot compare different types")
		return nil
	}

	// Build the appropriate comparison node based on operator and type
	switch op {
	case parse.GreaterThan:
		if isRelationalIntegerLike(left.Type()) || c.isEnum(left.Type()) {
			return &IntGreater{left, right}
		}
		if isRelationalFloatLike(left.Type()) {
			return &FloatGreater{left, right}
		}
		if isRelationalStrLike(left.Type()) {
			return &StrGreater{left, right}
		}
		c.addInvalidRelational(">", left, right, leftExpr.GetLocation(), rightExpr.GetLocation(), "The '>' operator can only be used for Int or Float64")
		return nil

	case parse.GreaterThanOrEqual:
		if isRelationalIntegerLike(left.Type()) || c.isEnum(left.Type()) {
			return &IntGreaterEqual{left, right}
		}
		if isRelationalFloatLike(left.Type()) {
			return &FloatGreaterEqual{left, right}
		}
		if isRelationalStrLike(left.Type()) {
			return &StrGreaterEqual{left, right}
		}
		c.addInvalidRelational(">=", left, right, leftExpr.GetLocation(), rightExpr.GetLocation(), "The '>=' operator can only be used for Int or Float64")
		return nil

	case parse.LessThan:
		if isRelationalIntegerLike(left.Type()) || c.isEnum(left.Type()) {
			return &IntLess{left, right}
		}
		if isRelationalFloatLike(left.Type()) {
			return &FloatLess{left, right}
		}
		if isRelationalStrLike(left.Type()) {
			return &StrLess{left, right}
		}
		c.addInvalidRelational("<", left, right, leftExpr.GetLocation(), rightExpr.GetLocation(), "The '<' operator can only be used for Int or Float64")
		return nil

	case parse.LessThanOrEqual:
		if isRelationalIntegerLike(left.Type()) || c.isEnum(left.Type()) {
			return &IntLessEqual{left, right}
		}
		if isRelationalFloatLike(left.Type()) {
			return &FloatLessEqual{left, right}
		}
		if isRelationalStrLike(left.Type()) {
			return &StrLessEqual{left, right}
		}
		c.addInvalidRelational("<=", left, right, leftExpr.GetLocation(), rightExpr.GetLocation(), "The '<=' operator can only be used for Int or Float64")
		return nil

	default:
		legacy := fmt.Sprintf("Unsupported operator in comparison: %v", op)
		c.addInvalidRelational(operator, left, right, leftExpr.GetLocation(), rightExpr.GetLocation(), legacy)
		return nil
	}
}

// checkMaybeAccessorChain enables contextual null-propagating field access for
// try operands and match subjects. Ordinary Maybe field access remains invalid.
func (c *Checker) checkMaybeAccessorChain(parseExpr parse.Expression) Expression {
	switch expr := parseExpr.(type) {
	case *parse.InstanceProperty:
		return c.checkAccessorChainWithMaybes(expr)
	case *parse.InstanceMethod:
		return c.checkMethodInMaybeAccessorContext(expr)
	default:
		return c.checkExpr(parseExpr)
	}
}

// checkMethodInMaybeAccessorContext preserves native Maybe method calls while
// keeping contained-value method dispatch out of the field-projection feature.
// It also reports a missing contained method against the contained type, as the
// existing try-chain diagnostics do.
func (c *Checker) checkMethodInMaybeAccessorContext(method *parse.InstanceMethod) Expression {
	target := c.checkAccessorChainWithMaybes(method.Target)
	if target == nil {
		return nil
	}
	target = observeMaybeReference(target)
	maybeType, isMaybe := target.Type().(*Maybe)
	if !isMaybe || maybeType.get(method.Method.Name) != nil {
		return c.checkExpr(method)
	}

	innerType := maybeType.of
	var signature Type
	if structType, ok := derefMutableRef(innerType).(*StructDef); ok {
		if found, ok := c.structMethod(structType, method.Method.Name); ok {
			signature = found
		}
	} else {
		signature = innerType.get(method.Method.Name)
	}
	if signature == nil {
		c.addDiagnostic(undefinedMemberDiagnostic{
			Kind:     undefinedMethod,
			Receiver: innerType,
			Member:   method.Method.Name,
			Span:     c.sourceSpan(method.Method.GetLocation()),
		}.build())
		return nil
	}
	if _, ok := signature.(*FunctionDef); !ok {
		c.addNonCallable(fmt.Sprintf("%s.%s", memberOwnerName(innerType), method.Method.Name), method.Method.GetLocation(), nil, nonCallableSuffix)
		return nil
	}

	// Calling a method on the contained value is intentionally unsupported.
	// Canonical checking retains the normal Maybe-member diagnostic.
	return c.checkExpr(method)
}

func observeMaybeReference(expr Expression) Expression {
	if expr == nil {
		return nil
	}
	if reference, ok := expr.Type().(*MutableRef); ok {
		if _, isMaybe := derefType(reference.Of()).(*Maybe); isMaybe {
			return observeReference(expr)
		}
	}
	return expr
}

// checkAccessorChainWithMaybes checks a property chain from the inside out.
// Non-Maybe segments use ordinary member checking; a Maybe segment projects an
// Ard struct field and represents propagation explicitly as an OptionMatch.
func (c *Checker) checkAccessorChainWithMaybes(parseExpr parse.Expression) Expression {
	property, ok := parseExpr.(*parse.InstanceProperty)
	if !ok {
		return c.checkExpr(parseExpr)
	}

	target := c.checkAccessorChainWithMaybes(property.Target)
	if target == nil {
		return nil
	}
	target = observeMaybeReference(target)
	maybeType, isMaybe := target.Type().(*Maybe)
	if !isMaybe {
		// Avoid checking ordinary Ard field receivers twice while walking a
		// chain. Other receiver kinds retain the canonical property checker.
		if structType, ok := derefMutableRef(target.Type()).(*StructDef); ok {
			fieldType, found := StructField(structType, property.Property.Name)
			if !found {
				c.addDiagnostic(undefinedMemberDiagnostic{
					Kind:     undefinedField,
					Receiver: target.Type(),
					Member:   property.Property.Name,
					Span:     c.sourceSpan(property.Property.GetLocation()),
				}.build())
				return nil
			}
			field := &InstanceProperty{Subject: target, Property: property.Property.Name, _type: fieldType, Kind: StructSubject}
			c.recordMember(property.Property.GetLocation(), TargetField, target.Type(), property.Property.Name, field)
			return field
		}
		return c.checkExpr(parseExpr)
	}

	innerType := maybeType.of
	structType, isStruct := derefMutableRef(innerType).(*StructDef)
	if !isStruct {
		c.addDiagnostic(undefinedMemberDiagnostic{
			Kind:     undefinedField,
			Receiver: innerType,
			Member:   property.Property.Name,
			Span:     c.sourceSpan(property.Property.GetLocation()),
		}.build())
		return nil
	}
	fieldType, found := StructField(structType, property.Property.Name)
	if !found {
		c.recordCompletionType(property.Property.GetLocation(), structType)
		c.addDiagnostic(undefinedMemberDiagnostic{
			Kind:     undefinedField,
			Receiver: innerType,
			Member:   property.Property.Name,
			Span:     c.sourceSpan(property.Property.GetLocation()),
		}.build())
		return nil
	}
	fieldType = derefType(fieldType)
	if _, unresolved := fieldType.(*TypeVar); unresolved {
		// Resolution reached a real field even though access cannot decide its
		// optionality. Use the required-field shape only for error recovery so
		// surrounding match/try checking does not add cascading diagnostics.
		projection := c.wrapAccessorInMatch(target, innerType, property.Property.Name, fieldType)
		c.recordMember(property.Property.GetLocation(), TargetField, structType, property.Property.Name, projection)
		c.addDiagnostic(maybeFieldGenericDiagnostic{
			Field: property.Property.Name,
			Type:  fieldType,
			Span:  c.sourceSpan(property.Property.GetLocation()),
		}.build())
		return projection
	}

	projection := c.wrapAccessorInMatch(target, innerType, property.Property.Name, fieldType)
	c.recordMember(property.Property.GetLocation(), TargetField, structType, property.Property.Name, projection)
	return projection
}

// wrapAccessorInMatch projects one field through a Maybe. A required field is
// wrapped in Some; an already-optional field is returned directly, flattening
// exactly the propagation layer. Both branches have the same result type, and
// the none branch never re-evaluates the receiver.
func (c *Checker) wrapAccessorInMatch(subject Expression, innerType Type, property string, fieldType Type) Expression {
	patternVar := "_maybe_prop"
	patternIdent := &Identifier{Name: patternVar}
	patternIdent.sym = Symbol{Name: patternVar, Type: innerType, mutable: false}

	field := &InstanceProperty{
		Subject:  patternIdent,
		Property: property,
		_type:    fieldType,
		Kind:     StructSubject,
	}
	resultType := fieldType
	var some Expression = field
	if _, optional := fieldType.(*Maybe); !optional {
		resultType = MakeMaybe(fieldType)
		some = c.synthesizeMaybeSome(field, resultType)
	}

	return &OptionMatch{
		Subject: subject,
		Some: &Match{
			Pattern: patternIdent,
			Body:    &Block{Stmts: []Statement{{Expr: some}}},
		},
		None:       &Block{Stmts: []Statement{{Expr: c.synthesizeMaybeNone(resultType)}}},
		InnerType:  innerType,
		ResultType: resultType,
	}
}

// anonymousFunctionName names the FunctionDef for an anonymous function from
// its source position. The name is unique within a module because two
// anonymous functions cannot start at the same point, and it is stable across
// compiles, which keeps generated Go byte-identical for unchanged modules so
// the Go build cache can reuse them. A pointer-derived name would change on
// every run and invalidate the module and all of its importers.
func anonymousFunctionName(fn *parse.AnonymousFunction) string {
	return fmt.Sprintf("anon_func_%d_%d", fn.Start.Row, fn.Start.Col)
}
