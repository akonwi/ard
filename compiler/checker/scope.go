package checker

import (
	"fmt"
	gotypes "go/types"
	"slices"
	"sync"

	"github.com/akonwi/ard/compiler/parse"
)

type SymbolTable struct {
	parent  *SymbolTable
	symbols map[string]*Symbol

	// for scopes that expect a return value
	returnType Type

	// inLoop marks a loop body scope; break statements bind to the nearest
	// enclosing loop within the current function
	inLoop bool

	// inUnsafe marks an unsafe block's scope. Break statements inside it are
	// reported by the unsafe pre-scan, so the generic loop-context check
	// stays quiet to avoid a duplicate diagnostic.
	inUnsafe bool

	// Generic context for this scope
	genericContext *GenericContext
	// genericOrigins records the earliest source that established a call-local
	// binding so conflicts can label both constraints.
	genericOrigins       map[string]genericBindingOrigin
	genericPendingOrigin *genericBindingOrigin
	genericOwner         uint64
}

// GenericContext maps generic parameter names to their TypeVar instances
// The TypeVar instances are mutable - binding happens by setting TypeVar.actual and TypeVar.bound
type GenericContext = map[string]*TypeVar

type genericBindingOrigin struct {
	Span SourceSpan
	Kind string
}

type Symbol struct {
	Name                string
	Type                Type
	declaredAt          SourceSpan
	mutable             bool
	reference           bool
	foreignDescriptor   bool
	typeDeclaration     bool
	callableDeclaration *FunctionDef
	// borrowedParameter marks a parameter declared without `own` or `mut`,
	// whose value the caller keeps, and loopWalks names what a `for` loop
	// that does not take it walks ("list" or "map") for the names it binds
	// to its parts. Neither can be given up.
	borrowedParameter bool
	loopWalks         string
	// fixedParameter marks a parameter of a closure whose type is given
	// by where it is written, which an `own` would not match, and
	// walksOwned a name a `for` loop binds that walks a binding the
	// function owns, which `for own` could take instead.
	fixedParameter bool
	walksOwned     bool
	// isParameter marks a parameter.
	isParameter bool
	// ofFunction names the named function a parameter is declared by, and
	// walked, for a name a `for` loop binds, the binding the loop walks and
	// where the loop's head names it: advice to declare the parameter
	// `own`, or to walk with `for own`, holds only while neither is used
	// again (adviseUnlessUsed).
	ofFunction string
	walked     *Symbol
	walkedEnd  parse.Point
	// partOf is set on a name a pattern binds to part of a binding the
	// function cannot give up, and says which binding and who keeps it.
	partOf *keptBinding
}

// keptBinding is a binding a function cannot give up, and who keeps it.
type keptBinding struct {
	name  string
	kept  keptBy
	walks string
	// other says the other way out is open: declaring the parameter
	// `own`, or walking with `for own`, builds.
	other bool
}

func (s Symbol) IsZero() bool {
	return s == Symbol{}
}

// IsTypeDeclaration reports whether the symbol names a type, such as a struct
// or a type alias, rather than a value.
func (s Symbol) IsTypeDeclaration() bool {
	return s.typeDeclaration
}

func makeScope(parent *SymbolTable) SymbolTable {
	scope := SymbolTable{
		parent:  parent,
		symbols: map[string]*Symbol{},
	}
	return scope
}

func (st *SymbolTable) add(name string, type_ Type, mutable bool) *Symbol {
	sym := Symbol{
		Name:    name,
		Type:    type_,
		mutable: mutable,
	}
	st.symbols[name] = &sym
	return &sym
}

func (st *SymbolTable) addFunctionDeclaration(name string, definition *FunctionDef) *Symbol {
	sym := st.add(name, definition, false)
	sym.callableDeclaration = definition
	return sym
}

func (st *SymbolTable) addType(name string, type_ Type) *Symbol {
	sym := st.add(name, type_, false)
	sym.typeDeclaration = true
	return sym
}

// bindingOrigin is where a binding a function reads is declared, as far as
// giving it up is concerned.
type bindingOrigin uint8

const (
	// originLocal: the function's own binding.
	originLocal bindingOrigin = iota
	// originCaptured: a binding of an enclosing function, which a closure
	// reads.
	originCaptured
	// originModule: a module binding.
	originModule
)

// origin returns the symbol name resolves to and where it is declared: in
// the function the scope is in, in an enclosing function, which a closure
// reads, or at module level. A scope that expects a return value is a
// function's.
func (st *SymbolTable) origin(name string) (*Symbol, bindingOrigin, bool) {
	crossed := false
	for scope := st; scope != nil; scope = scope.parent {
		if sym, ok := scope.symbols[name]; ok {
			switch {
			case scope.parent == nil:
				return sym, originModule, true
			case crossed:
				return sym, originCaptured, true
			}
			return sym, originLocal, true
		}
		if scope.returnType != nil {
			crossed = true
		}
	}
	return nil, originLocal, false
}

func (st SymbolTable) get(name string) (*Symbol, bool) {
	if sym, ok := st.symbols[name]; ok {
		return sym, true
	}

	if st.parent != nil {
		return st.parent.get(name)
	}
	return nil, false
}

// findDeclarationGeneric looks for a declaration generic with the given name.
// Call-owned and provisional variables belong to inference and must not be
// reused when resolving a generic written in source.
func (st *SymbolTable) findDeclarationGeneric(genericName string) *TypeVar {
	for _, symbol := range st.symbols {
		typeVar, ok := symbol.Type.(*TypeVar)
		if !ok || typeVar.name != genericName || typeVar.owner != 0 || typeVar.provisional {
			continue
		}
		return typeVar
	}

	if st.parent != nil {
		return st.parent.findDeclarationGeneric(genericName)
	}

	return nil
}

func (st *SymbolTable) expectReturn(returnType Type) {
	st.returnType = returnType
}

// breakAllowed reports whether a break statement is valid in this scope: a
// loop body scope must be reachable without crossing a function boundary
// (marked by a scope that expects a return value).
func (st *SymbolTable) breakAllowed() bool {
	if st.inLoop {
		return true
	}
	if st.returnType != nil {
		// Function (or unsafe-block) boundary: an enclosing loop belongs to
		// the outer function and cannot be broken from here.
		return false
	}
	if st.parent != nil {
		return st.parent.breakAllowed()
	}
	return false
}

// insideUnsafeBlock reports whether this scope sits inside an unsafe block
// within the current function.
func (st *SymbolTable) insideUnsafeBlock() bool {
	if st.inUnsafe {
		return true
	}
	if st.returnType != nil {
		return false
	}
	if st.parent != nil {
		return st.parent.insideUnsafeBlock()
	}
	return false
}

// getReturnType traverses up the scope hierarchy to find the first non-nil returnType
func (st *SymbolTable) getReturnType() Type {
	if st.returnType != nil {
		return st.returnType
	}
	if st.parent != nil {
		return st.parent.getReturnType()
	}
	return nil
}

// Generic context methods
func (st *SymbolTable) createGenericScope(genericParams []string) *SymbolTable {
	gc := make(GenericContext)

	// Create unbound TypeVar instances for each generic parameter
	for _, param := range genericParams {
		gc[param] = &TypeVar{
			name:   param,
			actual: nil,
			bound:  false,
		}
	}

	return &SymbolTable{
		parent:         st,
		symbols:        make(map[string]*Symbol),
		genericContext: &gc,
		genericOrigins: make(map[string]genericBindingOrigin),
	}
}

type genericBindingConflictError struct {
	Name               string
	Existing, Incoming Type
}

func (e *genericBindingConflictError) Error() string {
	return fmt.Sprintf("generic %s already bound to %s, cannot bind to %s", e.Name, e.Existing, e.Incoming)
}

type genericOccursCheckError struct {
	Name     string
	Incoming Type
}

func (e *genericOccursCheckError) Error() string {
	return fmt.Sprintf("generic %s cannot contain itself in %s", e.Name, e.Incoming)
}

func (st *SymbolTable) bindGeneric(genericName string, concreteType Type) error {
	if st.genericContext == nil {
		return nil // No generic context, ignore
	}

	// Get the TypeVar instance for this generic parameter
	typeVar, exists := (*st.genericContext)[genericName]
	if !exists {
		// Generic not found in this scope - not an error, might be from parent
		return nil
	}

	if typeVar.bound {
		// Already bound - verify consistency. A binding to an enclosing
		// declaration generic is rigid here; it must not act as a wildcard for
		// later evidence in this inference scope.
		actual := deref(typeVar.actual)
		concrete := deref(concreteType)
		if !validationEqualTypes(actual, concrete) {
			return &genericBindingConflictError{Name: genericName, Existing: actual, Incoming: concrete}
		}
		return nil
	}

	resolved := deref(concreteType)
	if resolved == typeVar {
		return nil
	}
	if typeContainsTypeVar(resolved, typeVar) {
		return &genericOccursCheckError{Name: genericName, Incoming: resolved}
	}

	if _, exists := st.genericOrigins[genericName]; !exists && st.genericPendingOrigin != nil {
		st.genericOrigins[genericName] = *st.genericPendingOrigin
	}

	// Bind it now - mutate the TypeVar in-place
	typeVar.actual = resolved
	typeVar.bound = true

	return nil
}

func (st *SymbolTable) updateSymbolsWithGeneric(genericName string, concreteType Type) {
	for _, symbol := range st.symbols {
		if hasGeneric(symbol.Type, genericName) {
			symbol.Type = replaceGeneric(symbol.Type, genericName, concreteType)
		}
	}
}

func (st *SymbolTable) getGenericBindings() map[string]Type {
	if st.genericContext == nil {
		return nil
	}

	// Collect bindings from the bound TypeVar instances
	bindings := make(map[string]Type)
	for name, typeVar := range *st.genericContext {
		if typeVar.bound && typeVar.actual != nil {
			bindings[name] = typeVar.actual
		}
	}
	return bindings
}

// extractGenericNames recursively collects all generic parameter names from a type.
// Walks the type tree and adds any $T, $U, etc. to the names map.
func extractGenericNames(t Type, names map[string]bool) {
	seen := acquireTypeTraversalSeen()
	defer releaseTypeTraversalSeen(seen)
	extractGenericNamesSeen(t, names, seen)
}

func extractGenericNamesSeen(t Type, names map[string]bool, seen map[Type]struct{}) {
	// Only pointer-backed types supported by this traversal reach the map lookup.
	// Other Type implementations may be non-comparable values and cannot be keys.
	switch t.(type) {
	case *TypeVar, *List, *Slice, *Map, *Maybe, *Result, *Tuple, *MutableRef, *Union, *StructDef, *FunctionDef:
	default:
		return
	}
	if _, ok := seen[t]; ok {
		return
	}
	seen[t] = struct{}{}

	switch t := t.(type) {
	case *TypeVar:
		names[t.name] = true
	case *List:
		extractGenericNamesSeen(t.of, names, seen)
	case *Slice:
		extractGenericNamesSeen(t.of, names, seen)
	case *Map:
		extractGenericNamesSeen(t.key, names, seen)
		extractGenericNamesSeen(t.value, names, seen)
	case *Maybe:
		extractGenericNamesSeen(t.of, names, seen)
	case *Result:
		extractGenericNamesSeen(t.val, names, seen)
		extractGenericNamesSeen(t.err, names, seen)
	case *Tuple:
		for _, element := range t.elements {
			extractGenericNamesSeen(element, names, seen)
		}
	case *MutableRef:
		extractGenericNamesSeen(t.of, names, seen)
	case *Union:
		for _, member := range t.Types {
			extractGenericNamesSeen(member, names, seen)
		}
	case *StructDef:
		for _, fieldType := range t.Fields {
			extractGenericNamesSeen(fieldType, names, seen)
		}
	case *FunctionDef:
		for _, param := range t.Parameters {
			extractGenericNamesSeen(param.Type, names, seen)
		}
		extractGenericNamesSeen(t.ReturnType, names, seen)
	}
}

type genericMutableVisit struct {
	typeValue Type
	mutable   bool
}

func genericAppearsUnderMutableRepresentation(t Type, name string) bool {
	return genericAppearsUnderMutableRepresentationSeen(t, name, false, map[genericMutableVisit]struct{}{})
}

func genericAppearsUnderMutableRepresentationSeen(t Type, name string, mutable bool, seen map[genericMutableVisit]struct{}) bool {
	if t == nil {
		return false
	}
	visit := genericMutableVisit{typeValue: t, mutable: mutable}
	if _, ok := seen[visit]; ok {
		return false
	}
	seen[visit] = struct{}{}
	switch typ := t.(type) {
	case *TypeVar:
		if typ.actual != nil {
			return genericAppearsUnderMutableRepresentationSeen(typ.actual, name, mutable, seen)
		}
		return mutable && typ.name == name
	case *MutableRef:
		return genericAppearsUnderMutableRepresentationSeen(typ.Of(), name, true, seen)
	case *List:
		return genericAppearsUnderMutableRepresentationSeen(typ.Of(), name, false, seen)
	case *Slice:
		return genericAppearsUnderMutableRepresentationSeen(typ.Of(), name, false, seen)
	case *FixedArray:
		return genericAppearsUnderMutableRepresentationSeen(typ.Of(), name, false, seen)
	case *Chan:
		return genericAppearsUnderMutableRepresentationSeen(typ.Of(), name, false, seen)
	case *Receiver:
		return genericAppearsUnderMutableRepresentationSeen(typ.Of(), name, false, seen)
	case *Sender:
		return genericAppearsUnderMutableRepresentationSeen(typ.Of(), name, false, seen)
	case *Map:
		return genericAppearsUnderMutableRepresentationSeen(typ.Key(), name, false, seen) ||
			genericAppearsUnderMutableRepresentationSeen(typ.Value(), name, false, seen)
	case *Maybe:
		return genericAppearsUnderMutableRepresentationSeen(typ.Of(), name, false, seen)
	case *Result:
		return genericAppearsUnderMutableRepresentationSeen(typ.Val(), name, false, seen) ||
			genericAppearsUnderMutableRepresentationSeen(typ.Err(), name, false, seen)
	case *Tuple:
		return typ.anyElement(func(element Type) bool {
			return genericAppearsUnderMutableRepresentationSeen(element, name, false, seen)
		})
	case *FunctionDef:
		for _, parameter := range typ.Parameters {
			if genericAppearsUnderMutableRepresentationSeen(parameter.Type, name, parameter.Mutable, seen) {
				return true
			}
		}
		return genericAppearsUnderMutableRepresentationSeen(typ.ReturnType, name, false, seen)
	case *StructDef:
		for _, fieldType := range structFields(typ) {
			if genericAppearsUnderMutableRepresentationSeen(fieldType, name, false, seen) {
				return true
			}
		}
	case *ForeignType:
		for _, argument := range typ.TypeArgs {
			if genericAppearsUnderMutableRepresentationSeen(argument, name, false, seen) {
				return true
			}
		}
	case *Union:
		for _, member := range typ.Types {
			if genericAppearsUnderMutableRepresentationSeen(member, name, false, seen) {
				return true
			}
		}
	}
	return false
}

func hasPointerErasingTraitRepresentation(t Type) bool {
	t = derefType(t)
	if reference, ok := t.(*MutableRef); ok {
		return hasPointerErasingTraitRepresentation(reference.Of())
	}
	_, ok := t.(*Trait)
	return ok
}

func mutableGenericTraitArgument(patterns []Type, params []string, args []Type) (string, Type, bool) {
	for i, param := range params {
		if i >= len(args) || !hasPointerErasingTraitRepresentation(args[i]) {
			continue
		}
		for _, pattern := range patterns {
			if genericAppearsUnderMutableRepresentation(pattern, param) {
				return param, args[i], true
			}
		}
	}
	return "", nil, false
}

var typeTraversalSeenPool = sync.Pool{
	New: func() any { return make(map[Type]struct{}) },
}

func acquireTypeTraversalSeen() map[Type]struct{} {
	return typeTraversalSeenPool.Get().(map[Type]struct{})
}

func releaseTypeTraversalSeen(seen map[Type]struct{}) {
	clear(seen)
	typeTraversalSeenPool.Put(seen)
}

// typeWalkRecurses reports whether t is one of the compound (or type
// variable) kinds that the recursive type walks descend into. Every other
// type is a leaf whose walk result does not depend on the cycle guard.
func typeWalkRecurses(t Type) bool {
	switch t.(type) {
	case *TypeVar, *List, *Slice, *FixedArray, *Chan, *Receiver, *Sender, *Map, *Maybe, *Result, *Tuple, *MutableRef, *Union, *ForeignType, *StructDef, *FunctionDef:
		return true
	default:
		return false
	}
}

// hasGenericsInType checks if a type contains any generic parameters.
// Used for quick detection before generic handling.
func hasGenericsInType(t Type) bool {
	seen := acquireTypeTraversalSeen()
	defer releaseTypeTraversalSeen(seen)
	return hasGenericsInTypeSeen(t, seen)
}

func hasGenericsInTypeSeen(t Type, seen map[Type]struct{}) bool {
	if t == nil {
		return false
	}
	if !typeWalkRecurses(t) {
		// Leaf types never contain generics; skipping the cycle guard for
		// them avoids a map write per primitive operand.
		return false
	}
	if _, ok := seen[t]; ok {
		return false
	}
	seen[t] = struct{}{}
	switch t := t.(type) {
	case *TypeVar:
		if t.bound && t.actual != nil {
			return hasGenericsInTypeSeen(t.actual, seen)
		}
		return true
	case *List:
		return hasGenericsInTypeSeen(t.of, seen)
	case *Slice:
		return hasGenericsInTypeSeen(t.of, seen)
	case *FixedArray:
		return hasGenericsInTypeSeen(t.of, seen)
	case *Chan:
		return hasGenericsInTypeSeen(t.of, seen)
	case *Receiver:
		return hasGenericsInTypeSeen(t.of, seen)
	case *Sender:
		return hasGenericsInTypeSeen(t.of, seen)
	case *Map:
		return hasGenericsInTypeSeen(t.key, seen) || hasGenericsInTypeSeen(t.value, seen)
	case *Maybe:
		return hasGenericsInTypeSeen(t.of, seen)
	case *Result:
		return hasGenericsInTypeSeen(t.val, seen) || hasGenericsInTypeSeen(t.err, seen)
	case *Tuple:
		return t.anyElement(func(element Type) bool { return hasGenericsInTypeSeen(element, seen) })
	case *MutableRef:
		return hasGenericsInTypeSeen(t.of, seen)
	case *Union:
		return slices.ContainsFunc(t.Types, func(member Type) bool { return hasGenericsInTypeSeen(member, seen) })
	case *ForeignType:
		for _, typeArg := range t.TypeArgs {
			if hasGenericsInTypeSeen(typeArg, seen) {
				return true
			}
		}
		return false
	case *StructDef:
		for _, typeArg := range t.TypeArgs {
			if hasGenericsInTypeSeen(typeArg, seen) {
				return true
			}
		}
		for _, fieldType := range t.Fields {
			if hasGenericsInTypeSeen(fieldType, seen) {
				return true
			}
		}
		return false
	case *FunctionDef:
		for _, param := range t.Parameters {
			if hasGenericsInTypeSeen(param.Type, seen) {
				return true
			}
		}
		return hasGenericsInTypeSeen(t.ReturnType, seen)
	default:
		return false
	}
}

// hasUnresolvedGenericsFrom reports whether t contains an unresolved type
// variable owned by the provided call-local generic context. Generic variables
// from an enclosing declaration are valid contextual evidence and do not make
// the current call's parameter context unsafe to pass into a nested call.
func hasUnresolvedGenericsFrom(t Type, context *GenericContext) bool {
	if context == nil {
		return false
	}
	owned := make(map[*TypeVar]bool, len(*context))
	for _, typeVar := range *context {
		owned[typeVar] = true
	}
	var visit func(Type, map[Type]bool) bool
	visit = func(current Type, seen map[Type]bool) bool {
		if current == nil || seen[current] {
			return false
		}
		seen[current] = true
		switch current := current.(type) {
		case *TypeVar:
			if current.bound && current.actual != nil {
				return visit(current.actual, seen)
			}
			return owned[current]
		case *List:
			return visit(current.of, seen)
		case *Slice:
			return visit(current.of, seen)
		case *FixedArray:
			return visit(current.of, seen)
		case *Map:
			return visit(current.key, seen) || visit(current.value, seen)
		case *Maybe:
			return visit(current.of, seen)
		case *Result:
			return visit(current.val, seen) || visit(current.err, seen)
		case *Tuple:
			return current.anyElement(func(element Type) bool { return visit(element, seen) })
		case *MutableRef:
			return visit(current.of, seen)
		case *Chan:
			return visit(current.of, seen)
		case *Receiver:
			return visit(current.of, seen)
		case *Sender:
			return visit(current.of, seen)
		case *Union:
			for _, member := range current.Types {
				if visit(member, seen) {
					return true
				}
			}
		case *ForeignType:
			for _, typeArg := range current.TypeArgs {
				if visit(typeArg, seen) {
					return true
				}
			}
		case *StructDef:
			for _, typeArg := range current.TypeArgs {
				if visit(typeArg, seen) {
					return true
				}
			}
		case *FunctionDef:
			for _, param := range current.Parameters {
				if visit(param.Type, seen) {
					return true
				}
			}
			return visit(current.ReturnType, seen)
		}
		return false
	}
	return visit(t, map[Type]bool{})
}

// maskUnresolvedGenericsFrom preserves concrete portions of a parent
// parameter while replacing its unresolved call-owned variables with
// provisional placeholders. A child may use the concrete portions, but a
// placeholder that remains in its result fails recursive completeness.
func maskUnresolvedGenericsFrom(t Type, context *GenericContext) Type {
	if context == nil {
		return t
	}
	owned := make(map[*TypeVar]bool, len(*context))
	for _, typeVar := range *context {
		owned[typeVar] = true
	}
	var visit func(Type, map[Type]Type) Type
	visit = func(current Type, seen map[Type]Type) Type {
		if current == nil {
			return nil
		}
		if replacement, ok := seen[current]; ok {
			return replacement
		}
		switch current := current.(type) {
		case *TypeVar:
			if current.bound && current.actual != nil {
				return visit(current.actual, seen)
			}
			if owned[current] {
				masked := &TypeVar{name: current.name, provisional: true}
				seen[current] = masked
				return masked
			}
			return current
		case *List:
			return MakeList(visit(current.of, seen))
		case *Slice:
			return MakeSlice(visit(current.of, seen))
		case *FixedArray:
			return MakeFixedArray(visit(current.of, seen), current.length)
		case *Map:
			return MakeMap(visit(current.key, seen), visit(current.value, seen))
		case *Maybe:
			return MakeMaybe(visit(current.of, seen))
		case *Result:
			return MakeResult(visit(current.val, seen), visit(current.err, seen))
		case *Tuple:
			return current.mapElements(func(element Type) Type { return visit(element, seen) })
		case *MutableRef:
			return current.withOf(visit(current.of, seen))
		case *Chan:
			return &Chan{of: visit(current.of, seen)}
		case *Receiver:
			return &Receiver{of: visit(current.of, seen)}
		case *Sender:
			return &Sender{of: visit(current.of, seen)}
		case *Union:
			members := make([]Type, len(current.Types))
			masked := &Union{Name: current.Name, ModulePath: current.ModulePath, Types: members, MemberNames: copyUnionMemberNames(current), Private: current.Private}
			seen[current] = masked
			for i, member := range current.Types {
				members[i] = visit(member, seen)
			}
			return masked
		case *ForeignType:
			args := make([]Type, len(current.TypeArgs))
			for i, arg := range current.TypeArgs {
				args[i] = visit(arg, seen)
			}
			return foreignTypeWithArgs(current, args)
		case *StructDef:
			masked := *current
			seen[current] = &masked
			masked.TypeArgs = make([]Type, len(current.TypeArgs))
			for i, arg := range current.TypeArgs {
				masked.TypeArgs[i] = visit(arg, seen)
			}
			return &masked
		case *FunctionDef:
			masked := *current
			seen[current] = &masked
			masked.Parameters = append([]Parameter(nil), current.Parameters...)
			for i := range masked.Parameters {
				masked.Parameters[i].Type = visit(current.Parameters[i].Type, seen)
			}
			masked.ReturnType = visit(current.ReturnType, seen)
			return &masked
		default:
			return current
		}
	}
	return visit(t, map[Type]Type{})
}

// firstUnresolvedCallTypeVar finds an unresolved variable owned by any call.
// Declaration-owned variables (owner zero) are allowed to remain abstract
// inside generic declarations; call-owned variables must never reach AIR.
func typeContainsTypeVar(t Type, target *TypeVar) bool {
	var visit func(Type, map[Type]bool) bool
	visit = func(current Type, seen map[Type]bool) bool {
		if current == nil || seen[current] {
			return false
		}
		if current == target {
			return true
		}
		seen[current] = true
		switch current := current.(type) {
		case *TypeVar:
			return current.bound && current.actual != nil && visit(current.actual, seen)
		case *List:
			return visit(current.of, seen)
		case *Slice:
			return visit(current.of, seen)
		case *FixedArray:
			return visit(current.of, seen)
		case *Map:
			return visit(current.key, seen) || visit(current.value, seen)
		case *Maybe:
			return visit(current.of, seen)
		case *Result:
			return visit(current.val, seen) || visit(current.err, seen)
		case *Tuple:
			return current.anyElement(func(element Type) bool { return visit(element, seen) })
		case *MutableRef:
			return visit(current.of, seen)
		case *Chan:
			return visit(current.of, seen)
		case *Receiver:
			return visit(current.of, seen)
		case *Sender:
			return visit(current.of, seen)
		case *Union:
			for _, member := range current.Types {
				if visit(member, seen) {
					return true
				}
			}
		case *ForeignType:
			for _, typeArg := range current.TypeArgs {
				if visit(typeArg, seen) {
					return true
				}
			}
		case *StructDef:
			for _, typeArg := range current.TypeArgs {
				if visit(typeArg, seen) {
					return true
				}
			}
		case *FunctionDef:
			for _, param := range current.Parameters {
				if visit(param.Type, seen) {
					return true
				}
			}
			return visit(current.ReturnType, seen)
		}
		return false
	}
	return visit(t, map[Type]bool{})
}

func bindDirectUnresolvedCallTypeVar(t Type, fallback Type) {
	typeVar, ok := t.(*TypeVar)
	if !ok || typeVar.actual != nil {
		return
	}
	if typeVar.owner != 0 || typeVar.provisional {
		typeVar.actual = fallback
		typeVar.bound = true
	}
}

func bindUnresolvedCallTypeVars(t Type, fallback Type) {
	seen := map[Type]bool{}
	var visit func(Type)
	visit = func(current Type) {
		if current == nil || seen[current] {
			return
		}
		seen[current] = true
		switch current := current.(type) {
		case *TypeVar:
			if current.bound && current.actual != nil {
				visit(current.actual)
			} else if current.owner != 0 || current.provisional {
				current.actual = fallback
				current.bound = true
			}
		case *List:
			visit(current.of)
		case *Slice:
			visit(current.of)
		case *FixedArray:
			visit(current.of)
		case *Map:
			visit(current.key)
			visit(current.value)
		case *Maybe:
			visit(current.of)
		case *Result:
			visit(current.val)
			visit(current.err)
		case *Tuple:
			for _, element := range current.elements {
				visit(element)
			}
		case *MutableRef:
			visit(current.of)
		case *Chan:
			visit(current.of)
		case *Receiver:
			visit(current.of)
		case *Sender:
			visit(current.of)
		case *Union:
			for _, member := range current.Types {
				visit(member)
			}
		case *ForeignType:
			for _, typeArg := range current.TypeArgs {
				visit(typeArg)
			}
		case *StructDef:
			for _, typeArg := range current.TypeArgs {
				visit(typeArg)
			}
		case *FunctionDef:
			for _, param := range current.Parameters {
				visit(param.Type)
			}
			visit(current.ReturnType)
		}
	}
	visit(t)
}

func firstUnresolvedCallTypeVar(t Type) *TypeVar {
	var visit func(Type, map[Type]bool) *TypeVar
	visit = func(current Type, seen map[Type]bool) *TypeVar {
		if current == nil || seen[current] {
			return nil
		}
		seen[current] = true
		switch current := current.(type) {
		case *TypeVar:
			if current.bound && current.actual != nil {
				return visit(current.actual, seen)
			}
			if current.owner != 0 || current.provisional {
				return current
			}
		case *List:
			return visit(current.of, seen)
		case *Slice:
			return visit(current.of, seen)
		case *FixedArray:
			return visit(current.of, seen)
		case *Map:
			if found := visit(current.key, seen); found != nil {
				return found
			}
			return visit(current.value, seen)
		case *Maybe:
			return visit(current.of, seen)
		case *Result:
			if found := visit(current.val, seen); found != nil {
				return found
			}
			return visit(current.err, seen)
		case *Tuple:
			for _, element := range current.elements {
				if found := visit(element, seen); found != nil {
					return found
				}
			}
		case *MutableRef:
			return visit(current.of, seen)
		case *Chan:
			return visit(current.of, seen)
		case *Receiver:
			return visit(current.of, seen)
		case *Sender:
			return visit(current.of, seen)
		case *Union:
			for _, member := range current.Types {
				if found := visit(member, seen); found != nil {
					return found
				}
			}
		case *ForeignType:
			for _, typeArg := range current.TypeArgs {
				if found := visit(typeArg, seen); found != nil {
					return found
				}
			}
		case *StructDef:
			for _, typeArg := range current.TypeArgs {
				if found := visit(typeArg, seen); found != nil {
					return found
				}
			}
		case *FunctionDef:
			for _, param := range current.Parameters {
				if found := visit(param.Type, seen); found != nil {
					return found
				}
			}
			return visit(current.ReturnType, seen)
		}
		return nil
	}
	return visit(t, map[Type]bool{})
}

// Type replacement functions
func replaceGeneric(t Type, genericName string, concreteType Type) Type {
	return replaceGenericSeen(t, genericName, concreteType, map[*StructDef]*StructDef{})
}

// replaceGenericSeen substitutes concreteType for genericName. Canonical
// struct declarations can be recursive (`struct Node { next: (mut Node)? }`),
// so their copies are memoized in seen: a cycle resolves to the copy under
// construction instead of recursing forever (#509).
func replaceGenericSeen(t Type, genericName string, concreteType Type, seen map[*StructDef]*StructDef) Type {
	switch t := t.(type) {
	case *TypeVar:
		if t.name == genericName {
			return concreteType
		}
		return t
	case *List:
		newOf := replaceGenericSeen(t.of, genericName, concreteType, seen)
		if newOf == t.of {
			return t
		}
		return &List{of: newOf}
	case *Slice:
		newOf := replaceGenericSeen(t.of, genericName, concreteType, seen)
		if newOf == t.of {
			return t
		}
		return &Slice{of: newOf}
	case *Chan:
		newOf := replaceGenericSeen(t.of, genericName, concreteType, seen)
		if newOf == t.of {
			return t
		}
		return &Chan{of: newOf}
	case *Receiver:
		newOf := replaceGenericSeen(t.of, genericName, concreteType, seen)
		if newOf == t.of {
			return t
		}
		return &Receiver{of: newOf}
	case *Sender:
		newOf := replaceGenericSeen(t.of, genericName, concreteType, seen)
		if newOf == t.of {
			return t
		}
		return &Sender{of: newOf}
	case *Map:
		newKey := replaceGenericSeen(t.key, genericName, concreteType, seen)
		newValue := replaceGenericSeen(t.value, genericName, concreteType, seen)
		if newKey == t.key && newValue == t.value {
			return t
		}
		return &Map{
			key:   newKey,
			value: newValue,
		}
	case *Maybe:
		newOf := replaceGenericSeen(t.of, genericName, concreteType, seen)
		if newOf == t.of {
			return t
		}
		return &Maybe{of: newOf}
	case *Result:
		newVal := replaceGenericSeen(t.val, genericName, concreteType, seen)
		newErr := replaceGenericSeen(t.err, genericName, concreteType, seen)
		// Only create a new Result if something actually changed
		if newVal == t.val && newErr == t.err {
			return t
		}
		return &Result{
			val: newVal,
			err: newErr,
		}
	case *Tuple:
		return t.mapElements(func(element Type) Type {
			return replaceGenericSeen(element, genericName, concreteType, seen)
		})
	case *MutableRef:
		newOf := replaceGenericSeen(t.of, genericName, concreteType, seen)
		if newOf == t.of {
			return t
		}
		return t.withOf(newOf)
	case *FunctionDef:
		newParams := make([]Parameter, len(t.Parameters))
		for i, p := range t.Parameters {
			newParams[i] = p
			newParams[i].Type = replaceGenericSeen(p.Type, genericName, concreteType, seen)
		}
		newReturnType := replaceGenericSeen(t.ReturnType, genericName, concreteType, seen)
		// Create a new FunctionDef, don't modify the original
		return &FunctionDef{
			Name:                    t.Name,
			GenericParams:           append([]string(nil), t.GenericParams...),
			CallGenericParams:       append([]string(nil), t.CallGenericParams...),
			LocalNamed:              t.LocalNamed,
			DefaultVoidGeneric:      t.DefaultVoidGeneric,
			DeferCallCompleteness:   t.DeferCallCompleteness,
			Parameters:              newParams,
			ReturnType:              newReturnType,
			ForeignResultShape:      t.ForeignResultShape,
			InferReturnTypeFromBody: t.InferReturnTypeFromBody,
			Mutates:                 t.Mutates,
			Body:                    t.Body,
			Private:                 t.Private,
		}
	case *ForeignType:
		args := make([]Type, len(t.TypeArgs))
		for i, arg := range t.TypeArgs {
			args[i] = replaceGenericSeen(arg, genericName, concreteType, seen)
		}
		return foreignTypeWithArgs(t, args)
	case *StructDef:
		if t.Definition != nil {
			newTypeArgs := make([]Type, len(t.TypeArgs))
			for i, typeArg := range t.TypeArgs {
				newTypeArgs[i] = replaceGenericSeen(typeArg, genericName, concreteType, seen)
			}
			return newStructApplication(t, newTypeArgs)
		}
		// Canonical declarations are still copied for inference scratch values;
		// ordinary named specialization uses nominal applications above.
		if existing, ok := seen[t]; ok {
			return existing
		}
		// A declaration that never mentions the generic is returned as is,
		// which also keeps non-generic recursive structs nominal.
		if !hasGeneric(t, genericName) {
			return t
		}
		newFields := make(map[string]Type, len(t.Fields))
		structCopy := &StructDef{
			Name:             t.Name,
			ModulePath:       t.ModulePath,
			Fields:           newFields,
			FieldOrder:       t.FieldOrder,
			JSONFields:       t.JSONFields,
			GoFieldTags:      t.GoFieldTags,
			Self:             t.Self,
			Traits:           t.Traits,
			GenericParams:    append([]string(nil), t.GenericParams...),
			DeclaredGenerics: t.DeclaredGenerics,
			Definition:       t.Definition,
			Private:          t.Private,
		}
		seen[t] = structCopy
		for fieldName, fieldType := range t.Fields {
			newFields[fieldName] = replaceGenericSeen(fieldType, genericName, concreteType, seen)
		}
		newTypeArgs := make([]Type, len(t.TypeArgs))
		for i, typeArg := range t.TypeArgs {
			newTypeArgs[i] = replaceGenericSeen(typeArg, genericName, concreteType, seen)
		}
		structCopy.TypeArgs = newTypeArgs
		return structCopy
	default:
		return t
	}
}

func hasGeneric(t Type, genericName string) bool {
	return hasGenericSeen(t, genericName, map[*StructDef]bool{})
}

// hasGenericSeen reports whether t mentions genericName anywhere
// replaceGeneric would substitute it. A struct already on the walk contributes
// nothing new, so recursive declarations terminate (#509).
func hasGenericSeen(t Type, genericName string, seen map[*StructDef]bool) bool {
	switch t := t.(type) {
	case *TypeVar:
		return t.name == genericName
	case *List:
		return hasGenericSeen(t.of, genericName, seen)
	case *Slice:
		return hasGenericSeen(t.of, genericName, seen)
	case *Map:
		return hasGenericSeen(t.key, genericName, seen) || hasGenericSeen(t.value, genericName, seen)
	case *Maybe:
		return hasGenericSeen(t.of, genericName, seen)
	case *Result:
		return hasGenericSeen(t.val, genericName, seen) || hasGenericSeen(t.err, genericName, seen)
	case *Tuple:
		return t.anyElement(func(element Type) bool { return hasGenericSeen(element, genericName, seen) })
	case *MutableRef:
		return hasGenericSeen(t.of, genericName, seen)
	case *Chan:
		return hasGenericSeen(t.of, genericName, seen)
	case *Receiver:
		return hasGenericSeen(t.of, genericName, seen)
	case *Sender:
		return hasGenericSeen(t.of, genericName, seen)
	case *FunctionDef:
		for _, param := range t.Parameters {
			if hasGenericSeen(param.Type, genericName, seen) {
				return true
			}
		}
		return hasGenericSeen(t.ReturnType, genericName, seen)
	case *ForeignType:
		for _, typeArg := range t.TypeArgs {
			if hasGenericSeen(typeArg, genericName, seen) {
				return true
			}
		}
		return false
	case *StructDef:
		if seen[t] {
			return false
		}
		seen[t] = true
		for _, typeArg := range t.TypeArgs {
			if hasGenericSeen(typeArg, genericName, seen) {
				return true
			}
		}
		for _, fieldType := range t.Fields {
			if hasGenericSeen(fieldType, genericName, seen) {
				return true
			}
		}
		return false
	default:
		return false
	}
}

// StructDefinition returns the canonical declaration for a struct type.
func StructDefinition(def *StructDef) *StructDef {
	return canonicalStructDefinition(def)
}

// StructFields returns declaration fields specialized for the struct type's
// ordered arguments. Callers must treat the returned map as read-only.
func StructFields(def *StructDef) map[string]Type {
	return structFields(def)
}

// StructField returns one declaration field specialized for the struct type's
// ordered arguments.
func StructField(def *StructDef, name string) (Type, bool) {
	return structField(def, name)
}

// StructFieldJSON returns normalized JSON metadata from the canonical struct
// declaration. Generic applications inherit their declaration's metadata.
func StructFieldJSON(def *StructDef, name string) (JSONFieldOptions, bool) {
	definition := canonicalStructDefinition(def)
	if definition == nil || definition.JSONFields == nil {
		return JSONFieldOptions{}, false
	}
	options, ok := definition.JSONFields[name]
	return options, ok
}

// StructFieldGoTags returns opaque Go struct tags from the canonical struct
// declaration. Generic applications inherit their declaration's metadata.
func StructFieldGoTags(def *StructDef, name string) []GoFieldTag {
	definition := canonicalStructDefinition(def)
	if definition == nil || definition.GoFieldTags == nil {
		return nil
	}
	return definition.GoFieldTags[name]
}

func canonicalStructDefinition(def *StructDef) *StructDef {
	if def == nil {
		return nil
	}
	for def.Definition != nil && def.Definition != def {
		def = def.Definition
	}
	return def
}

func newStructApplication(def *StructDef, typeArgs []Type) *StructDef {
	definition := canonicalStructDefinition(def)
	if definition == nil {
		return nil
	}
	return &StructDef{
		Name:             definition.Name,
		ModulePath:       definition.ModulePath,
		Self:             definition.Self,
		Traits:           definition.Traits,
		GenericParams:    append([]string(nil), definition.GenericParams...),
		DeclaredGenerics: definition.DeclaredGenerics,
		TypeArgs:         append([]Type(nil), typeArgs...),
		Definition:       definition,
		Private:          definition.Private,
	}
}

func structTypeBindings(def *StructDef) map[string]Type {
	definition := canonicalStructDefinition(def)
	if definition == nil || len(def.TypeArgs) == 0 {
		return nil
	}
	bindings := make(map[string]Type, len(definition.GenericParams))
	for i, name := range definition.GenericParams {
		if i < len(def.TypeArgs) {
			bindings[name] = def.TypeArgs[i]
		}
	}
	return bindings
}

func structFields(def *StructDef) map[string]Type {
	definition := canonicalStructDefinition(def)
	if definition == nil {
		return nil
	}
	if def == definition || len(def.TypeArgs) == 0 {
		return definition.Fields
	}
	bindings := structTypeBindings(def)
	fields := make(map[string]Type, len(definition.Fields))
	for name, fieldType := range definition.Fields {
		fields[name] = substituteTypeBindings(fieldType, bindings)
	}
	return fields
}

func structField(def *StructDef, name string) (Type, bool) {
	definition := canonicalStructDefinition(def)
	if definition == nil {
		return nil, false
	}
	field, ok := definition.Fields[name]
	if !ok {
		return nil, false
	}
	if def == definition || len(def.TypeArgs) == 0 {
		return field, true
	}
	return substituteTypeBindings(field, structTypeBindings(def)), true
}

// foreignTypeWithArgs applies Ard type arguments to a foreign generic type and
// refreshes its Go-derived field and method metadata. Updating TypeArgs alone
// would leave signatures such as Box<T>.Get() T referring to the unbound Go
// type parameter. We therefore instantiate the Go named type, using temporary
// placeholders for Ard-owned arguments that have no go/types representation,
// and then replace those placeholders throughout the loaded and lazy metadata.
// The recursive substitution below preserves nested generic types and uses a
// seen map so self-referential foreign types remain finite.
func foreignTypeWithArgs(typ *ForeignType, args []Type) *ForeignType {
	copy := *typ
	copy.TypeArgs = append([]Type(nil), args...)
	if len(args) == 0 {
		return &copy
	}
	goType := typ.GoType
	pointer := typ.Pointer
	if ptr, ok := goType.(*gotypes.Pointer); ok {
		goType = ptr.Elem()
		pointer = true
	}
	named, ok := goType.(*gotypes.Named)
	if !ok || named.TypeParams() == nil || named.TypeParams().Len() != len(args) {
		return &copy
	}
	goArgs := make([]gotypes.Type, len(args))
	goTypeContext := newCheckerGoTypeContext()
	for i, arg := range args {
		converted, ok := checkerTypeToGoTypeWithContext(arg, goTypeContext)
		// Generic Ard arguments need concrete local placeholders while loading
		// instantiated Go methods. The placeholders are substituted back to the
		// original Ard arguments below, avoiding unsupported go/types TypeParam
		// metadata from escaping through the foreign loader.
		if hasGenericsInType(arg) {
			ok = false
		}
		if !ok {
			// A local placeholder lets go/types instantiate method selections;
			// method/field types are mapped back to the original Ard argument
			// below before the foreign type escapes the checker.
			converted = gotypes.NewNamed(
				gotypes.NewTypeName(0, nil, fmt.Sprintf("ArdTypeArgument%d", i), nil),
				gotypes.NewStruct(nil, nil),
				nil,
			)
		}
		goArgs[i] = converted
	}
	instantiated, err := gotypes.Instantiate(gotypes.NewContext(), named.Origin(), goArgs, true)
	if err != nil {
		return &copy
	}
	instNamed, ok := instantiated.(*gotypes.Named)
	if !ok {
		return &copy
	}
	refreshed, ok := foreignNamedTypeFromGo(instNamed, pointer, true).(*ForeignType)
	if !ok {
		return &copy
	}
	refreshed.TypeArgs = append([]Type(nil), args...)
	if !pointer {
		if instSignature, ok := instNamed.Underlying().(*gotypes.Signature); ok {
			if originSignature, ok := named.Origin().Underlying().(*gotypes.Signature); ok {
				originParams := named.Origin().TypeParams()
				originBindings := make(goTypeParamBindings, len(args))
				for i := 0; originParams != nil && i < originParams.Len() && i < len(args); i++ {
					originBindings[originParams.At(i)] = args[i]
				}
				if fn, reason := boundFunctionDefFromGoCallbackSignature(instNamed.Obj().Name(), originSignature, instSignature, originParams, originBindings); reason == "" {
					refreshed.Underlying = fn
				}
			}
		}
	}
	refreshed.Fields, refreshed.UnsupportedFields = goFieldsForInstantiatedGenericNamedType(instNamed, named.Origin(), args)
	refreshed.FieldsLoaded = true
	refreshed.Methods = substituteInstantiatedGoMethodArgs(refreshed.Methods, goArgs, args)
	refreshed.PointerMethods = substituteInstantiatedGoMethodArgs(refreshed.PointerMethods, goArgs, args)
	return refreshed
}

func substituteInstantiatedGoMethodArgs(methods map[string]*FunctionDef, goArgs []gotypes.Type, ardArgs []Type) map[string]*FunctionDef {
	return substituteInstantiatedGoMethodArgsSeen(methods, goArgs, ardArgs, map[*ForeignType]*ForeignType{})
}

func substituteInstantiatedGoMethodArgsSeen(methods map[string]*FunctionDef, goArgs []gotypes.Type, ardArgs []Type, seen map[*ForeignType]*ForeignType) map[string]*FunctionDef {
	if methods == nil {
		return nil
	}
	mapped := make(map[string]*FunctionDef, len(methods))
	for name, method := range methods {
		if method == nil {
			continue
		}
		mapped[name] = substituteInstantiatedGoTypeArgsSeen(method, goArgs, ardArgs, seen).(*FunctionDef)
	}
	return mapped
}

func substituteInstantiatedGoTypeArgs(t Type, goArgs []gotypes.Type, ardArgs []Type) Type {
	return substituteInstantiatedGoTypeArgsSeen(t, goArgs, ardArgs, map[*ForeignType]*ForeignType{})
}

func substituteInstantiatedGoTypeArgsSeen(t Type, goArgs []gotypes.Type, ardArgs []Type, seen map[*ForeignType]*ForeignType) Type {
	if foreign, ok := t.(*ForeignType); ok && foreign.GoType != nil {
		for i, goArg := range goArgs {
			if i >= len(ardArgs) {
				continue
			}
			if gotypes.Identical(foreign.GoType, goArg) {
				return ardArgs[i]
			}
			if foreign.Pointer {
				if ptr, ok := foreign.GoType.(*gotypes.Pointer); ok && gotypes.Identical(ptr.Elem(), goArg) {
					if mutable, reason := mutableBoundType(ardArgs[i]); reason == "" {
						return mutable
					}
				}
			}
		}
	}
	substitute := func(value Type) Type {
		return substituteInstantiatedGoTypeArgsSeen(value, goArgs, ardArgs, seen)
	}
	switch typ := t.(type) {
	case *MutableRef:
		return typ.withOf(substitute(typ.Of()))
	case *List:
		return MakeList(substitute(typ.Of()))
	case *Slice:
		return MakeSlice(substitute(typ.Of()))
	case *FixedArray:
		return MakeFixedArray(substitute(typ.Of()), typ.Len())
	case *Map:
		return MakeMap(substitute(typ.Key()), substitute(typ.Value()))
	case *Maybe:
		return MakeMaybe(substitute(typ.Of()))
	case *Result:
		return MakeResult(substitute(typ.Val()), substitute(typ.Err()))
	case *Tuple:
		return typ.mapElements(substitute)
	case *Chan:
		return MakeChan(substitute(typ.Of()))
	case *Receiver:
		return MakeReceiver(substitute(typ.Of()))
	case *Sender:
		return MakeSender(substitute(typ.Of()))
	case *FunctionDef:
		copy := *typ
		copy.Parameters = append([]Parameter(nil), typ.Parameters...)
		for i := range copy.Parameters {
			copy.Parameters[i].Type = substitute(copy.Parameters[i].Type)
		}
		copy.ReturnType = substitute(copy.ReturnType)
		return &copy
	case *ForeignType:
		if existing, ok := seen[typ]; ok {
			return existing
		}
		copy := *typ
		seen[typ] = &copy
		copy.TypeArgs = append([]Type(nil), typ.TypeArgs...)
		for i := range copy.TypeArgs {
			copy.TypeArgs[i] = substitute(copy.TypeArgs[i])
		}
		if copy.Underlying != nil {
			copy.Underlying = substitute(copy.Underlying)
		}
		if copy.Elem != nil {
			copy.Elem = substitute(copy.Elem)
		}
		if copy.MapKey != nil {
			copy.MapKey = substitute(copy.MapKey)
		}
		if copy.MapValue != nil {
			copy.MapValue = substitute(copy.MapValue)
		}
		if typ.Fields != nil {
			copy.Fields = make(map[string]Type, len(typ.Fields))
			for name, field := range typ.Fields {
				copy.Fields[name] = substitute(field)
			}
		}
		copy.Methods = substituteInstantiatedGoMethodArgsSeen(typ.Methods, goArgs, ardArgs, seen)
		copy.PointerMethods = substituteInstantiatedGoMethodArgsSeen(typ.PointerMethods, goArgs, ardArgs, seen)
		if typ.LoadFields != nil {
			loadFields := typ.LoadFields
			copy.LoadFields = func() (map[string]Type, map[string]string) {
				fields, unsupported := loadFields()
				mapped := make(map[string]Type, len(fields))
				for name, field := range fields {
					mapped[name] = substituteInstantiatedGoTypeArgs(field, goArgs, ardArgs)
				}
				return mapped, unsupported
			}
		}
		if typ.LoadMethods != nil {
			loadMethods := typ.LoadMethods
			copy.LoadMethods = func(pointer bool) (map[string]*FunctionDef, map[string]string) {
				methods, unsupported := loadMethods(pointer)
				return substituteInstantiatedGoMethodArgs(methods, goArgs, ardArgs), unsupported
			}
		}
		return &copy
	default:
		return t
	}
}

func substituteTypeBindings(t Type, bindings map[string]Type) Type {
	switch typ := t.(type) {
	case *TypeVar:
		if replacement, ok := bindings[typ.name]; ok {
			return replacement
		}
		if typ.bound && typ.actual != nil {
			return substituteTypeBindings(typ.actual, bindings)
		}
		return typ
	case *List:
		return MakeList(substituteTypeBindings(typ.of, bindings))
	case *Slice:
		return MakeSlice(substituteTypeBindings(typ.of, bindings))
	case *FixedArray:
		return MakeFixedArray(substituteTypeBindings(typ.of, bindings), typ.length)
	case *Chan:
		return MakeChan(substituteTypeBindings(typ.of, bindings))
	case *Receiver:
		return MakeReceiver(substituteTypeBindings(typ.of, bindings))
	case *Sender:
		return MakeSender(substituteTypeBindings(typ.of, bindings))
	case *Map:
		return MakeMap(substituteTypeBindings(typ.key, bindings), substituteTypeBindings(typ.value, bindings))
	case *Maybe:
		return MakeMaybe(substituteTypeBindings(typ.of, bindings))
	case *Result:
		return MakeResult(substituteTypeBindings(typ.val, bindings), substituteTypeBindings(typ.err, bindings))
	case *Tuple:
		return typ.mapElements(func(element Type) Type { return substituteTypeBindings(element, bindings) })
	case *MutableRef:
		return typ.withOf(substituteTypeBindings(typ.of, bindings))
	case *Union:
		members := make([]Type, len(typ.Types))
		for i, member := range typ.Types {
			members[i] = substituteTypeBindings(member, bindings)
		}
		return &Union{Name: typ.Name, ModulePath: typ.ModulePath, Types: members, MemberNames: copyUnionMemberNames(typ), Private: typ.Private}
	case *FunctionDef:
		params := make([]Parameter, len(typ.Parameters))
		for i, param := range typ.Parameters {
			param.Type = substituteTypeBindings(param.Type, bindings)
			params[i] = param
		}
		copy := *typ
		copy.Parameters = params
		copy.ReturnType = substituteTypeBindings(typ.ReturnType, bindings)
		copy.GenericBindings = cloneTypeMap(typ.GenericBindings)
		return &copy
	case *ForeignType:
		args := make([]Type, len(typ.TypeArgs))
		for i, arg := range typ.TypeArgs {
			args[i] = substituteTypeBindings(arg, bindings)
		}
		return foreignTypeWithArgs(typ, args)
	case *StructDef:
		if len(typ.TypeArgs) == 0 {
			return typ
		}
		args := make([]Type, len(typ.TypeArgs))
		for i, arg := range typ.TypeArgs {
			args[i] = substituteTypeBindings(arg, bindings)
		}
		return newStructApplication(typ, args)
	default:
		return t
	}
}

// copyFunctionWithTypeVarMap creates a call-local function signature with fresh
// TypeVar instances. Declaration identity and bodies stay on the canonical
// FunctionDef selected by name/type checking.
func copyFunctionWithTypeVarMap(fnDef *FunctionDef, typeVarMap map[string]*TypeVar) *FunctionDef {
	return copyFunctionWithTypeVarMapSeen(fnDef, typeVarMap, map[*StructDef]*StructDef{})
}

// copyFunctionWithTypeVarMapSeen copies a function type found inside another
// type. It shares that copy's seen structs, so a struct whose function field
// refers back to the struct reuses the struct's copy instead of recursing.
func copyFunctionWithTypeVarMapSeen(fnDef *FunctionDef, typeVarMap map[string]*TypeVar, seen map[*StructDef]*StructDef) *FunctionDef {
	newParams := make([]Parameter, len(fnDef.Parameters))
	for i, param := range fnDef.Parameters {
		newParams[i] = Parameter{
			Name:       param.Name,
			Type:       copyTypeWithTypeVarMapSeen(param.Type, typeVarMap, seen),
			Mutable:    param.Mutable,
			Own:        param.Own,
			ForeignABI: param.ForeignABI,
			Loc:        param.Loc,
			declaredAt: param.declaredAt,
			Variadic:   param.Variadic,
		}
	}

	copy := &FunctionDef{
		Name:                    fnDef.Name,
		GenericParams:           append([]string(nil), fnDef.GenericParams...),
		CallGenericParams:       append([]string(nil), fnDef.CallGenericParams...),
		LocalNamed:              fnDef.LocalNamed,
		DefaultVoidGeneric:      fnDef.DefaultVoidGeneric,
		DeferCallCompleteness:   fnDef.DeferCallCompleteness,
		Parameters:              newParams,
		ReturnType:              copyTypeWithTypeVarMapSeen(fnDef.ReturnType, typeVarMap, seen),
		ForeignResultShape:      fnDef.ForeignResultShape,
		InferReturnTypeFromBody: fnDef.InferReturnTypeFromBody,
		Mutates:                 fnDef.Mutates,
		Private:                 fnDef.Private,
		GenericBindings:         cloneTypeMap(fnDef.GenericBindings),
	}
	if bindings := concreteTypeVarBindings(typeVarMap); bindings != nil {
		copy.GenericBindings = bindings
	}
	return copy
}

// copyStructWithTypeVarMap creates a shallow copy of a StructDef with fresh TypeVar instances
// for generic type parameters. This is used to create call-site-specific copies of generic structs.
func copyStructWithTypeVarMap(structDef *StructDef, typeVarMap map[string]*TypeVar) *StructDef {
	return copyStructWithTypeVarMapSeen(structDef, typeVarMap, map[*StructDef]*StructDef{})
}

func copyStructWithTypeVarMapSeen(structDef *StructDef, typeVarMap map[string]*TypeVar, seen map[*StructDef]*StructDef) *StructDef {
	if structDef == nil {
		return nil
	}
	if structDef.Definition != nil {
		args := make([]Type, len(structDef.TypeArgs))
		for i, arg := range structDef.TypeArgs {
			args[i] = copyTypeWithTypeVarMapSeen(arg, typeVarMap, seen)
		}
		return newStructApplication(structDef, args)
	}
	if existing, ok := seen[structDef]; ok {
		return existing
	}
	newFields := make(map[string]Type)
	structCopy := &StructDef{
		Name:             structDef.Name,
		ModulePath:       structDef.ModulePath,
		Fields:           newFields,
		FieldOrder:       structDef.FieldOrder,
		JSONFields:       structDef.JSONFields,
		GoFieldTags:      structDef.GoFieldTags,
		Self:             structDef.Self,
		Traits:           structDef.Traits,
		GenericParams:    append([]string(nil), structDef.GenericParams...),
		DeclaredGenerics: structDef.DeclaredGenerics,
		Definition:       structDef.Definition,
		Private:          structDef.Private,
	}
	seen[structDef] = structCopy
	for name, fieldType := range structDef.Fields {
		newFields[name] = copyTypeWithTypeVarMapSeen(fieldType, typeVarMap, seen)
	}
	structCopy.TypeArgs = copyStructTypeArgsWithTypeVarMap(structDef, typeVarMap, seen)
	return structCopy
}

func copyStructTypeArgsWithTypeVarMap(structDef *StructDef, typeVarMap map[string]*TypeVar, seenStructs map[*StructDef]*StructDef) []Type {
	if len(structDef.GenericParams) == 0 {
		return nil
	}
	out := make([]Type, len(structDef.GenericParams))
	for i, param := range structDef.GenericParams {
		if i < len(structDef.TypeArgs) {
			out[i] = copyTypeWithTypeVarMapSeen(structDef.TypeArgs[i], typeVarMap, seenStructs)
			continue
		}
		if typeVar, ok := typeVarMap[param]; ok {
			out[i] = derefType(typeVar)
		} else {
			out[i] = &TypeVar{name: param}
		}
	}
	return out
}

func collectUnboundGenericsFromType(t Type, params *[]string, seenGenerics map[string]bool, seenTypes map[Type]bool) {
	if t == nil {
		return
	}
	if typeVar, ok := t.(*TypeVar); ok && typeVar.bound && typeVar.actual != nil {
		t = typeVar.actual
	}
	if _, ok := seenTypes[t]; ok {
		return
	}
	seenTypes[t] = true
	switch typ := t.(type) {
	case *TypeVar:
		if !seenGenerics[typ.name] {
			*params = append(*params, typ.name)
			seenGenerics[typ.name] = true
		}
	case *List:
		collectUnboundGenericsFromType(typ.of, params, seenGenerics, seenTypes)
	case *Slice:
		collectUnboundGenericsFromType(typ.of, params, seenGenerics, seenTypes)
	case *FixedArray:
		collectUnboundGenericsFromType(typ.of, params, seenGenerics, seenTypes)
	case *Chan:
		collectUnboundGenericsFromType(typ.of, params, seenGenerics, seenTypes)
	case *Receiver:
		collectUnboundGenericsFromType(typ.of, params, seenGenerics, seenTypes)
	case *Sender:
		collectUnboundGenericsFromType(typ.of, params, seenGenerics, seenTypes)
	case *Map:
		collectUnboundGenericsFromType(typ.key, params, seenGenerics, seenTypes)
		collectUnboundGenericsFromType(typ.value, params, seenGenerics, seenTypes)
	case *Maybe:
		collectUnboundGenericsFromType(typ.of, params, seenGenerics, seenTypes)
	case *Result:
		collectUnboundGenericsFromType(typ.val, params, seenGenerics, seenTypes)
		collectUnboundGenericsFromType(typ.err, params, seenGenerics, seenTypes)
	case *Tuple:
		for _, element := range typ.elements {
			collectUnboundGenericsFromType(element, params, seenGenerics, seenTypes)
		}
	case *MutableRef:
		collectUnboundGenericsFromType(typ.of, params, seenGenerics, seenTypes)
	case *Union:
		for _, member := range typ.Types {
			collectUnboundGenericsFromType(member, params, seenGenerics, seenTypes)
		}
	case *StructDef:
		for _, typeArg := range typ.TypeArgs {
			collectUnboundGenericsFromType(typeArg, params, seenGenerics, seenTypes)
		}
		for _, fieldType := range typ.Fields {
			collectUnboundGenericsFromType(fieldType, params, seenGenerics, seenTypes)
		}
	case *ForeignType:
		for _, typeArg := range typ.TypeArgs {
			collectUnboundGenericsFromType(typeArg, params, seenGenerics, seenTypes)
		}
	case *FunctionDef:
		for _, param := range typ.Parameters {
			collectUnboundGenericsFromType(param.Type, params, seenGenerics, seenTypes)
		}
		collectUnboundGenericsFromType(typ.ReturnType, params, seenGenerics, seenTypes)
	}
}

// copyTypeWithTypeVarMap deep copies a type, replacing TypeVar instances with fresh ones
func copyTypeWithTypeVarMap(t Type, typeVarMap map[string]*TypeVar) Type {
	return copyTypeWithTypeVarMapSeen(t, typeVarMap, map[*StructDef]*StructDef{})
}

func copyTypeWithTypeVarMapSeen(t Type, typeVarMap map[string]*TypeVar, seenStructs map[*StructDef]*StructDef) Type {
	switch typ := t.(type) {
	case *TypeVar:
		if fresh, exists := typeVarMap[typ.name]; exists {
			return fresh // Use the fresh TypeVar instance from genericScope
		}
		return typ // Keep as-is if not a generic parameter
	case *List:
		return &List{of: copyTypeWithTypeVarMapSeen(typ.of, typeVarMap, seenStructs)}
	case *Slice:
		return &Slice{of: copyTypeWithTypeVarMapSeen(typ.of, typeVarMap, seenStructs)}
	case *FixedArray:
		return MakeFixedArray(copyTypeWithTypeVarMapSeen(typ.of, typeVarMap, seenStructs), typ.length)
	case *Chan:
		return &Chan{of: copyTypeWithTypeVarMapSeen(typ.of, typeVarMap, seenStructs)}
	case *Receiver:
		return &Receiver{of: copyTypeWithTypeVarMapSeen(typ.of, typeVarMap, seenStructs)}
	case *Sender:
		return &Sender{of: copyTypeWithTypeVarMapSeen(typ.of, typeVarMap, seenStructs)}
	case *Map:
		return &Map{
			key:   copyTypeWithTypeVarMapSeen(typ.key, typeVarMap, seenStructs),
			value: copyTypeWithTypeVarMapSeen(typ.value, typeVarMap, seenStructs),
		}
	case *Maybe:
		return &Maybe{of: copyTypeWithTypeVarMapSeen(typ.of, typeVarMap, seenStructs)}
	case *Result:
		return &Result{
			val: copyTypeWithTypeVarMapSeen(typ.val, typeVarMap, seenStructs),
			err: copyTypeWithTypeVarMapSeen(typ.err, typeVarMap, seenStructs),
		}
	case *Tuple:
		elements := make([]Type, len(typ.elements))
		for i, element := range typ.elements {
			elements[i] = copyTypeWithTypeVarMapSeen(element, typeVarMap, seenStructs)
		}
		return &Tuple{elements: elements}
	case *MutableRef:
		return typ.withOf(copyTypeWithTypeVarMapSeen(typ.of, typeVarMap, seenStructs))
	case *Union:
		newTypes := make([]Type, len(typ.Types))
		for i, t := range typ.Types {
			newTypes[i] = copyTypeWithTypeVarMapSeen(t, typeVarMap, seenStructs)
		}
		return &Union{
			Name:        typ.Name,
			ModulePath:  typ.ModulePath,
			Types:       newTypes,
			MemberNames: copyUnionMemberNames(typ),
			Private:     typ.Private,
		}
	case *ForeignType:
		args := make([]Type, len(typ.TypeArgs))
		for i, arg := range typ.TypeArgs {
			args[i] = copyTypeWithTypeVarMapSeen(arg, typeVarMap, seenStructs)
		}
		return foreignTypeWithArgs(typ, args)
	case *StructDef:
		return copyStructWithTypeVarMapSeen(typ, typeVarMap, seenStructs)
	case *FunctionDef:
		return copyFunctionWithTypeVarMapSeen(typ, typeVarMap, seenStructs)
	default:
		return t
	}
}
