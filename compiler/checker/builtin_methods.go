package checker

import "sort"

// Builtin method kind→name tables. These are the single source of truth for
// tooling-facing names; keep them in sync with the checker's method
// resolution when adding builtin methods.
var (
	strMethodNames = map[StrMethodKind]string{
		StrSize: "size", StrAt: "at", StrSlice: "slice", StrBytes: "bytes", StrRunes: "runes",
		StrIsEmpty: "is_empty", StrContains: "contains", StrReplace: "replace",
		StrReplaceAll: "replace_all",
		StrStartsWith: "starts_with", StrEndsWith: "ends_with",
		StrToStr: "to_str", StrTrim: "trim",
		StrToLower: "to_lower", StrToUpper: "to_upper", StrRepeat: "repeat",
		StrTrimPrefix: "trim_prefix", StrTrimSuffix: "trim_suffix", StrTrimStart: "trim_start", StrTrimEnd: "trim_end",
		StrIndexOf: "index_of", StrLastIndexOf: "last_index_of", StrPadStart: "pad_start", StrPadEnd: "pad_end",
	}
	byteMethodNames   = map[ByteMethodKind]string{ByteToStr: "to_str"}
	runeMethodNames   = map[RuneMethodKind]string{RuneToStr: "to_str"}
	intMethodNames    = map[IntMethodKind]string{IntToStr: "to_str"}
	scalarMethodNames = map[ScalarMethodKind]string{ScalarToStr: "to_str"}
	floatMethodNames  = map[FloatMethodKind]string{FloatToStr: "to_str"}
	boolMethodNames   = map[BoolMethodKind]string{BoolToStr: "to_str"}
	listMethodNames   = map[ListMethodKind]string{
		ListAt: "at", ListSlice: "slice", ListIsEmpty: "is_empty", ListToList: "to_list",
		ListPrepend: "prepend", ListPush: "push", ListSet: "set",
		ListSize: "size", ListSort: "sort", ListSwap: "swap", ListTruncate: "truncate",
		ListPop: "pop", ListAppend: "append", ListReserve: "reserve", ListWrite: "write",
	}
	listMemberNames  = []string{"append", "at", "pop", "prepend", "push", "reserve", "set", "size", "slice", "sort", "swap", "truncate", "write"}
	sliceMemberNames = []string{"at", "is_empty", "set", "size", "slice", "swap", "to_list"}
	mapMethodNames   = map[MapMethodKind]string{
		MapKeys: "keys", MapSize: "size", MapGet: "get", MapSet: "set",
		MapDelete: "delete", MapHas: "has",
	}
	maybeMethodNames = map[MaybeMethodKind]string{
		MaybeExpect: "expect", MaybeIsNone: "is_none", MaybeIsSome: "is_some",
		MaybeOr: "or", MaybeMap: "map", MaybeAndThen: "and_then",
		MaybeSet: "set", MaybeClear: "clear",
	}
	resultMethodNames = map[ResultMethodKind]string{
		ResultExpect: "expect", ResultOr: "or", ResultIsOk: "is_ok",
		ResultIsErr: "is_err", ResultMap: "map", ResultMapErr: "map_err",
		ResultAndThen: "and_then", ResultExpectErr: "expect_err",
		ResultOk: "ok", ResultErr: "err",
	}
)

// BuiltinMethodInfo introspects a checked builtin-method node, returning the
// receiver type and the method name. Tooling (LSP hover, signature help) uses
// this to render builtin method signatures. ok is false when the node is not
// a builtin method or its kind has no name entry.
func BuiltinMethodInfo(node Expression) (receiver Type, name string, ok bool) {
	switch m := node.(type) {
	case *StrMethod:
		receiver, name = Str, strMethodNames[m.Kind]
	case *ByteMethod:
		receiver, name = Byte, byteMethodNames[m.Kind]
	case *RuneMethod:
		receiver, name = Rune, runeMethodNames[m.Kind]
	case *IntMethod:
		receiver, name = Int, intMethodNames[m.Kind]
	case *ScalarMethod:
		receiver, name = m.Subject.Type(), scalarMethodNames[m.Kind]
	case *FloatMethod:
		receiver, name = Float64, floatMethodNames[m.Kind]
	case *BoolMethod:
		receiver, name = Bool, boolMethodNames[m.Kind]
	case *ListMethod:
		receiver, name = m.Subject.Type(), listMethodNames[m.Kind]
	case *MapMethod:
		receiver, name = m.Subject.Type(), mapMethodNames[m.Kind]
	case *MaybeMethod:
		receiver, name = m.Subject.Type(), maybeMethodNames[m.Kind]
	case *ResultMethod:
		receiver, name = m.Subject.Type(), resultMethodNames[m.Kind]
	case *Copy:
		receiver, name = m.Subject.Type(), copyMethodName
	default:
		return nil, "", false
	}
	if name == "" {
		return nil, "", false
	}
	return receiver, name, true
}

// BuiltinMethodDef resolves the builtin method's definition on the receiver.
func BuiltinMethodDef(receiver Type, name string) *FunctionDef {
	if receiver == nil || name == "" {
		return nil
	}
	// Real methods on a named Go scalar take precedence over primitive
	// fallback methods, matching instance-method resolution in the checker.
	if def, ok := receiver.get(name).(*FunctionDef); ok {
		return def
	}
	if name == copyMethodName {
		if value := derefMutableRef(receiver); canCopy(value) {
			return &FunctionDef{Name: name, ReturnType: value}
		}
		return nil
	}
	fallback := derefMutableRef(receiver)
	if foreign, ok := fallback.(*ForeignType); ok && foreign.Pointer {
		if value := foreign.ValueForm(); value != nil {
			fallback = value
		}
	}
	if primitive := foreignScalarPrimitive(fallback); primitive != nil {
		if def, ok := primitive.get(name).(*FunctionDef); ok {
			return def
		}
	}
	return nil
}

// BuiltinMemberNames returns the builtin method names available on a checked
// receiver type, driven by the same kind→name tables tooling renders from.
// Nil when the type has no builtin method surface.
func BuiltinMemberNames(receiver Type) []string {
	var table map[string]bool
	collect := func(names ...string) {
		if table == nil {
			table = map[string]bool{}
		}
		for _, name := range names {
			table[name] = true
		}
	}
	// `copy` is offered on the builtin types that hold storage. Every other
	// copyable type accepts it too, but there it only returns the value.
	collectCopy := func(t Type) {
		if canCopy(t) {
			collect(copyMethodName)
		}
	}
	switch receiver {
	case Str:
		for _, name := range strMethodNames {
			collect(name)
		}
	case Int:
		for _, name := range intMethodNames {
			collect(name)
		}
	case Float64:
		for _, name := range floatMethodNames {
			collect(name)
		}
	case Bool:
		for _, name := range boolMethodNames {
			collect(name)
		}
	case Byte:
		for _, name := range byteMethodNames {
			collect(name)
		}
	case Rune:
		for _, name := range runeMethodNames {
			collect(name)
		}
	default:
		switch receiver := receiver.(type) {
		case *scalarType:
			for _, name := range scalarMethodNames {
				collect(name)
			}
		case *ForeignType:
			fallback := receiver
			if receiver.Pointer {
				if value := receiver.ValueForm(); value != nil {
					fallback = value
				}
			}
			if primitive := foreignScalarPrimitive(fallback); primitive != nil {
				collect(BuiltinMemberNames(primitive)...)
			}
		case *List:
			collect(listMemberNames...)
			collectCopy(receiver)
		case *Slice:
			collect(sliceMemberNames...)
		case *Map:
			for _, name := range mapMethodNames {
				collect(name)
			}
			collectCopy(receiver)
		case *Maybe:
			for _, name := range maybeMethodNames {
				collect(name)
			}
			collectCopy(receiver)
		case *Result:
			for _, name := range resultMethodNames {
				collect(name)
			}
			collectCopy(receiver)
		}
	}
	if table == nil {
		return nil
	}
	out := make([]string, 0, len(table))
	for name := range table {
		out = append(out, name)
	}
	sort.Strings(out)
	return out
}

// StrMethodName is the name a Str method is called by.
func StrMethodName(kind StrMethodKind) string {
	return strMethodNames[kind]
}
