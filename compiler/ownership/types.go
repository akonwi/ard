package ownership

import (
	"fmt"
	"strings"

	"github.com/akonwi/ard/compiler/air"
)

// typeFacts answers ownership questions about AIR types, memoized per type.
type typeFacts struct {
	program *air.Program
	owning  map[air.TypeID]bool
	visited map[air.TypeID]bool
	// plainParams has mayHoldPointer take every type parameter for a type
	// that is no pointer and holds none: see moveCheck.plainOnly.
	plainParams bool
}

func newTypeFacts(program *air.Program) *typeFacts {
	return &typeFacts{program: program, owning: map[air.TypeID]bool{}, visited: map[air.TypeID]bool{}}
}

func (t *typeFacts) info(id air.TypeID) *air.TypeInfo {
	if id <= 0 || int(id) > len(t.program.Types) {
		return nil
	}
	return &t.program.Types[id-1]
}

// isPointer reports whether id is a pointer or a slice view, the two types
// that refer to storage owned elsewhere.
func (t *typeFacts) isPointer(id air.TypeID) bool {
	info := t.info(id)
	return info != nil && (info.Kind == air.TypeReference || info.Kind == air.TypeSlice || isForeignPointer(info))
}

// isForeignPointer reports whether info is a pointer to a Go type, which AIR
// represents as a foreign type rather than a reference.
func isForeignPointer(info *air.TypeInfo) bool {
	return info.Kind == air.TypeForeignType && info.ForeignPointer
}

// holdsPointer reports whether a value of the type carries a pointer without
// going through a struct field. Struct fields are reported where the struct
// is declared, so descending into them would count one field many times.
func (t *typeFacts) holdsPointer(id air.TypeID) bool {
	info := t.info(id)
	if info == nil {
		return false
	}
	switch info.Kind {
	case air.TypeReference, air.TypeSlice:
		return true
	case air.TypeForeignType:
		return info.ForeignPointer
	case air.TypeMaybe, air.TypeList, air.TypeFixedArray:
		return t.holdsPointer(info.Elem)
	case air.TypeMap:
		return t.holdsPointer(info.Key) || t.holdsPointer(info.Value)
	case air.TypeResult:
		return t.holdsPointer(info.Value) || t.holdsPointer(info.Error)
	case air.TypeTuple:
		for _, elem := range info.Elems {
			if t.holdsPointer(elem) {
				return true
			}
		}
	case air.TypeUnion:
		for _, member := range info.Members {
			if t.holdsPointer(member.Type) {
				return true
			}
		}
	}
	return false
}

// isCollectionOfPointers reports whether id is a list, map, or fixed array
// whose elements carry pointers, possibly wrapped in a Maybe.
func (t *typeFacts) isCollectionOfPointers(id air.TypeID) bool {
	info := t.info(id)
	if info == nil {
		return false
	}
	switch info.Kind {
	case air.TypeMaybe:
		return t.isCollectionOfPointers(info.Elem)
	case air.TypeList, air.TypeFixedArray:
		return t.holdsPointer(info.Elem)
	case air.TypeMap:
		return t.holdsPointer(info.Key) || t.holdsPointer(info.Value)
	}
	return false
}

// pointsAtForeign reports whether a pointer carried by the type refers to a
// Go type, which a native target would not have.
func (t *typeFacts) pointsAtForeign(id air.TypeID) bool {
	info := t.info(id)
	if info == nil {
		return false
	}
	switch info.Kind {
	case air.TypeForeignType:
		return info.ForeignPointer
	case air.TypeReference, air.TypeSlice:
		elem := t.info(info.Elem)
		return elem != nil && elem.Kind == air.TypeForeignType
	case air.TypeMaybe, air.TypeList, air.TypeFixedArray:
		return t.pointsAtForeign(info.Elem)
	case air.TypeMap:
		return t.pointsAtForeign(info.Key) || t.pointsAtForeign(info.Value)
	case air.TypeResult:
		return t.pointsAtForeign(info.Value) || t.pointsAtForeign(info.Error)
	case air.TypeTuple:
		for _, elem := range info.Elems {
			if t.pointsAtForeign(elem) {
				return true
			}
		}
	case air.TypeUnion:
		for _, member := range info.Members {
			if t.pointsAtForeign(member.Type) {
				return true
			}
		}
	}
	return false
}

// isFunction reports whether id is a function value, possibly optional.
func (t *typeFacts) isFunction(id air.TypeID) bool {
	info := t.info(id)
	if info == nil {
		return false
	}
	if info.Kind == air.TypeMaybe {
		return t.isFunction(info.Elem)
	}
	return info.Kind == air.TypeFunction
}

// ownsStorage reports whether copying a value of the type would have to
// duplicate heap storage: lists, maps, Any, trait values, a Maybe of a type
// that contains it, and anything that contains one of these by value. Str is immutable, so its copies can share storage
// and are not counted. Pointers and channels refer to storage they do not
// own.
func (t *typeFacts) ownsStorage(id air.TypeID) bool {
	if result, ok := t.owning[id]; ok {
		return result
	}
	if t.visited[id] {
		return false
	}
	t.visited[id] = true
	result := t.computeOwnsStorage(id)
	delete(t.visited, id)
	t.owning[id] = result
	return result
}

func (t *typeFacts) computeOwnsStorage(id air.TypeID) bool {
	info := t.info(id)
	if info == nil {
		return false
	}
	switch info.Kind {
	case air.TypeList, air.TypeMap, air.TypeAny, air.TypeTraitObject:
		return true
	case air.TypeMaybe:
		// A Maybe of a type that contains it, as the `next: Node?` of a
		// `Node` does, keeps its value in storage of its own.
		return air.MaybeHoldsItself(t.info, info.Elem) || t.ownsStorage(info.Elem)
	case air.TypeFixedArray:
		return t.ownsStorage(info.Elem)
	case air.TypeResult:
		return t.ownsStorage(info.Value) || t.ownsStorage(info.Error)
	case air.TypeTuple:
		for _, elem := range info.Elems {
			if t.ownsStorage(elem) {
				return true
			}
		}
	case air.TypeUnion:
		for _, member := range info.Members {
			if t.ownsStorage(member.Type) {
				return true
			}
		}
	case air.TypeStruct:
		for _, field := range info.Fields {
			if t.ownsStorage(field.Type) {
				return true
			}
		}
	}
	return false
}

// holds reports whether a value of the type contains a value of kind without
// going through a pointer, a list, or a map: directly, or inside an optional,
// a result, a tuple, a union, a fixed array, or a struct.
func (t *typeFacts) holds(id air.TypeID, kind air.TypeKind) bool {
	return t.holdsIn(id, kind, map[air.TypeID]bool{})
}

func (t *typeFacts) holdsIn(id air.TypeID, kind air.TypeKind, visiting map[air.TypeID]bool) bool {
	info := t.info(id)
	if info == nil || visiting[id] {
		return false
	}
	if info.Kind == kind {
		return true
	}
	visiting[id] = true
	defer delete(visiting, id)
	any := func(ids ...air.TypeID) bool {
		for _, part := range ids {
			if t.holdsIn(part, kind, visiting) {
				return true
			}
		}
		return false
	}
	switch info.Kind {
	case air.TypeMaybe, air.TypeFixedArray:
		return any(info.Elem)
	case air.TypeResult:
		return any(info.Value, info.Error)
	case air.TypeTuple:
		return any(info.Elems...)
	case air.TypeUnion:
		for _, member := range info.Members {
			if any(member.Type) {
				return true
			}
		}
	case air.TypeStruct:
		for _, field := range info.Fields {
			if any(field.Type) {
				return true
			}
		}
	}
	return false
}

// mayHoldPointer reports whether a value of the type may be or hold a
// pointer or a view: it does (holdsPointer), or it is or holds a type
// parameter, which a call may instantiate to one. A generic body is
// checked once for every instantiation, so it is asked first as if every
// type parameter were a borrow; a body that is sound only when none is
// is checked again with plainParams set, and may not be instantiated
// with one (moveCheck.plainOnly).
func (t *typeFacts) mayHoldPointer(id air.TypeID) bool {
	return t.holdsPointer(id) || (!t.plainParams && t.holdsParam(id, map[air.TypeID]bool{}))
}

// mayHoldList reports whether a value of the type may hold a list or a
// view a borrow may be a view of: it does, or it is or holds a type
// parameter, outside plainParams.
func (t *typeFacts) mayHoldList(id air.TypeID) bool {
	return t.holds(id, air.TypeList) || t.holds(id, air.TypeSlice) || (!t.plainParams && t.holdsParam(id, map[air.TypeID]bool{}))
}

// holdsParam reports whether a value of the type is or carries a value of a
// type parameter where holdsPointer would find a pointer: directly, or in a
// Maybe, a Result, a tuple, a union, a fixed array, a list or a map.
func (t *typeFacts) holdsParam(id air.TypeID, visiting map[air.TypeID]bool) bool {
	info := t.info(id)
	if info == nil || visiting[id] {
		return false
	}
	visiting[id] = true
	defer delete(visiting, id)
	parts := []air.TypeID{}
	switch info.Kind {
	case air.TypeParam:
		return true
	case air.TypeMaybe, air.TypeList, air.TypeFixedArray:
		parts = append(parts, info.Elem)
	case air.TypeMap:
		parts = append(parts, info.Key, info.Value)
	case air.TypeResult:
		parts = append(parts, info.Value, info.Error)
	case air.TypeTuple:
		parts = append(parts, info.Elems...)
	case air.TypeUnion:
		for _, member := range info.Members {
			parts = append(parts, member.Type)
		}
	}
	for _, part := range parts {
		if t.holdsParam(part, visiting) {
			return true
		}
	}
	return false
}

// holdsFunction reports whether a value of the type is or holds a function
// value anywhere but behind a pointer: directly, or in a Maybe, a Result, a
// tuple, a union, a struct, a list or a map.
func (t *typeFacts) holdsFunction(id air.TypeID) bool {
	return t.holdsFunctionIn(id, map[air.TypeID]bool{})
}

func (t *typeFacts) holdsFunctionIn(id air.TypeID, visiting map[air.TypeID]bool) bool {
	if t.holds(id, air.TypeFunction) {
		return true
	}
	if !t.plainParams && t.holds(id, air.TypeParam) {
		// A type parameter may stand for a function value.
		return true
	}
	if t.holds(id, air.TypeTraitObject) {
		// So may the value behind a trait value, whose methods may
		// return what it keeps.
		return true
	}
	info := t.info(id)
	if info == nil || visiting[id] {
		return false
	}
	visiting[id] = true
	defer delete(visiting, id)
	switch info.Kind {
	case air.TypeList, air.TypeFixedArray, air.TypeMaybe:
		return t.holdsFunctionIn(info.Elem, visiting)
	case air.TypeMap:
		return t.holdsFunctionIn(info.Key, visiting) || t.holdsFunctionIn(info.Value, visiting)
	case air.TypeResult:
		return t.holdsFunctionIn(info.Value, visiting) || t.holdsFunctionIn(info.Error, visiting)
	case air.TypeTuple:
		for _, elem := range info.Elems {
			if t.holdsFunctionIn(elem, visiting) {
				return true
			}
		}
	case air.TypeUnion:
		for _, member := range info.Members {
			if t.holdsFunctionIn(member.Type, visiting) {
				return true
			}
		}
	case air.TypeStruct:
		for _, field := range info.Fields {
			if t.holdsFunctionIn(field.Type, visiting) {
				return true
			}
		}
	}
	return false
}

// holdsType reports whether a value of type id is, or holds, a value of type
// target: directly, or inside a Maybe, a Result, a tuple, a union, a fixed
// array, a list, a map, or behind a pointer.
func (t *typeFacts) holdsType(id, target air.TypeID) bool {
	return t.holdsTypeIn(id, target, map[air.TypeID]bool{})
}

func (t *typeFacts) holdsTypeIn(id, target air.TypeID, visiting map[air.TypeID]bool) bool {
	if id == target {
		return true
	}
	info := t.info(id)
	if info == nil || visiting[id] {
		return false
	}
	visiting[id] = true
	defer delete(visiting, id)
	parts := []air.TypeID{}
	switch info.Kind {
	case air.TypeMaybe, air.TypeFixedArray, air.TypeList, air.TypeReference:
		parts = append(parts, info.Elem)
	case air.TypeResult:
		parts = append(parts, info.Value, info.Error)
	case air.TypeMap:
		parts = append(parts, info.Key, info.Value)
	case air.TypeTuple:
		parts = append(parts, info.Elems...)
	case air.TypeUnion:
		for _, member := range info.Members {
			parts = append(parts, member.Type)
		}
	}
	for _, part := range parts {
		if t.holdsTypeIn(part, target, visiting) {
			return true
		}
	}
	return false
}

// name renders a type for a finding's detail.
func (t *typeFacts) name(id air.TypeID) string {
	return t.nameAt(id, 0, false)
}

// ownedName is the name of id with every `&` and `&mut` left out: the type
// that owns what id points at.
func (t *typeFacts) ownedName(id air.TypeID) string {
	return t.nameAt(id, 0, true)
}

func (t *typeFacts) nameAt(id air.TypeID, depth int, owned bool) string {
	info := t.info(id)
	if info == nil {
		return "?"
	}
	if depth > 4 {
		return "..."
	}
	switch info.Kind {
	case air.TypeReference:
		if owned {
			return t.nameAt(info.Elem, depth+1, owned)
		}
		prefix := "&"
		if strings.HasPrefix(info.Name, "&mut ") || strings.HasPrefix(info.Name, "mut ") {
			prefix = "&mut "
		}
		return prefix + t.nameAt(info.Elem, depth+1, owned)
	case air.TypeMaybe:
		inner := t.nameAt(info.Elem, depth+1, owned)
		if strings.HasPrefix(inner, "&") || strings.HasPrefix(inner, "fn") {
			return "(" + inner + ")?"
		}
		return inner + "?"
	case air.TypeList:
		return "[" + t.nameAt(info.Elem, depth+1, owned) + "]"
	case air.TypeFixedArray:
		return fmt.Sprintf("[%s; %d]", t.nameAt(info.Elem, depth+1, owned), info.Length)
	case air.TypeMap:
		return "[" + t.nameAt(info.Key, depth+1, owned) + ": " + t.nameAt(info.Value, depth+1, owned) + "]"
	case air.TypeSlice:
		if owned {
			// What owns the storage a slice views is the list.
			return "[" + t.nameAt(info.Elem, depth+1, owned) + "]"
		}
		return "Slice<" + t.nameAt(info.Elem, depth+1, owned) + ">"
	case air.TypeResult:
		return t.nameAt(info.Value, depth+1, owned) + "!" + t.nameAt(info.Error, depth+1, owned)
	case air.TypeFunction:
		return "fn"
	case air.TypeParam:
		if info.Name != "" && !strings.HasPrefix(info.Name, "$") {
			return "$" + info.Name
		}
	}
	if info.Name != "" {
		return info.Name
	}
	return fmt.Sprintf("type#%d", id)
}

// plainData reports whether a value of the type is data alone: no pointer,
// slice, function, trait value, `Any`, channel or Go value anywhere in it,
// through which what a pointer reaches could be reached again. A type it
// does not know is not plain.
func (t *typeFacts) plainData(id air.TypeID) bool {
	return t.plainDataIn(id, map[air.TypeID]bool{})
}

func (t *typeFacts) plainDataIn(id air.TypeID, visiting map[air.TypeID]bool) bool {
	info := t.info(id)
	if info == nil {
		return false
	}
	if visiting[id] {
		return true
	}
	visiting[id] = true
	defer delete(visiting, id)
	all := func(ids ...air.TypeID) bool {
		for _, part := range ids {
			if !t.plainDataIn(part, visiting) {
				return false
			}
		}
		return true
	}
	switch info.Kind {
	case air.TypeVoid, air.TypeInt, air.TypeScalar, air.TypeFloat64, air.TypeBool, air.TypeByte, air.TypeRune,
		air.TypeStr, air.TypeEnum:
		return true
	case air.TypeList, air.TypeFixedArray, air.TypeMaybe:
		return all(info.Elem)
	case air.TypeMap:
		return all(info.Key, info.Value)
	case air.TypeResult:
		return all(info.Value, info.Error)
	case air.TypeTuple:
		return all(info.Elems...)
	case air.TypeUnion:
		for _, member := range info.Members {
			if !all(member.Type) {
				return false
			}
		}
		return true
	case air.TypeStruct:
		for _, field := range info.Fields {
			if !all(field.Type) {
				return false
			}
		}
		return true
	}
	return false
}
