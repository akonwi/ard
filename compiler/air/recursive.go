package air

// MaybeHoldsItself reports whether a value of the type elem contains a
// `Maybe` of elem without going through a pointer, a list, a map, a trait
// value or a function: directly as a field, or inside an optional, a result,
// a tuple, a union, a fixed array or a struct. `struct Node { next: Node? }`
// is the plainest case, and two types that hold each other through optional
// fields are another.
//
// Such a Maybe cannot hold its value in place, since the type would then
// have no size, so a target that lays values out keeps the value in storage
// of its own. That makes the Maybe, and whatever contains it, a value that
// owns storage.
//
// info resolves a type, and returns nil for one it does not know.
func MaybeHoldsItself(info func(TypeID) *TypeInfo, elem TypeID) bool {
	seen := map[TypeID]bool{}
	var reaches func(id TypeID) bool
	reaches = func(id TypeID) bool {
		if seen[id] {
			return false
		}
		seen[id] = true
		t := info(id)
		if t == nil {
			return false
		}
		switch t.Kind {
		case TypeMaybe:
			return t.Elem == elem || reaches(t.Elem)
		case TypeFixedArray:
			return reaches(t.Elem)
		case TypeResult:
			return reaches(t.Value) || reaches(t.Error)
		case TypeTuple:
			for _, part := range t.Elems {
				if reaches(part) {
					return true
				}
			}
		case TypeStruct:
			for _, field := range t.Fields {
				if reaches(field.Type) {
					return true
				}
			}
		case TypeUnion:
			for _, member := range t.Members {
				if reaches(member.Type) {
					return true
				}
			}
		}
		return false
	}
	return reaches(elem)
}
