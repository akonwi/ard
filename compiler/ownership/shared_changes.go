package ownership

import (
	"fmt"

	"github.com/akonwi/ard/compiler/air"
)

// A name that reads an element in place, as `mut row = rows[0]` does (see
// bind), holds a copy of the element's descriptor: the list's header, the
// struct's fields, a Maybe's flag and value. The storage the descriptor
// points at is the element's, and the name frees nothing. A change through
// the name lands either in that storage, where the element sees it, or in
// the name's copy of the descriptor, where the element does not. One that
// lands in the copy and frees, reallocates or replaces what the copy
// points at, or overwrites a value in it that owns storage, frees what the
// element still holds: the element is then read, and freed, after it. Such
// a change is refused (sharedChange). One that writes inside the storage,
// or overwrites a value that owns nothing, is what a program with the
// collector does with a copy of the element's descriptor too.

// skipSharedChangeRule turns sharedChange off, for a test to show that
// verifySharedChanges finds what it refuses.
var skipSharedChangeRule bool

// slotOf returns the local whose own slot the place lies in: the place is
// the local, or a field, a tuple's element or a fixed array's element of
// it, at any depth. A place reached through a pointer, or through an
// element of a list, a slice or a map, lies in storage a descriptor points
// at instead.
func slotOf(types *typeFacts, place *air.Expr) (air.LocalID, bool) {
	for x := place; x != nil; x = x.Target {
		if types.isPointer(x.Type) {
			return 0, false
		}
		switch x.Kind {
		case air.ExprLoadLocal:
			return localOf(x)
		case air.ExprGetField, air.ExprTupleElem, air.ExprForeignFieldAccess:
		case air.ExprListAt:
			if x.Target == nil {
				return 0, false
			}
			if info := types.info(x.Target.Type); info == nil || info.Kind != air.TypeFixedArray {
				return 0, false
			}
		default:
			return 0, false
		}
	}
	return 0, false
}

// freesThroughSlot reports whether the change e makes to its Target, where
// the Target lies in a name's slot, frees or moves storage the copy points
// at, or overwrites a value that owns storage, and says what it is.
func (m *mover) freesThroughSlot(e *air.Expr) (string, bool) {
	switch changeOf(e.Kind) {
	case changeReplaces:
		return "`" + changeName(e.Kind) + "`", true
	case changeWithin:
		info := m.a.types.info(e.Target.Type)
		if info == nil || info.Kind != air.TypeFixedArray || m.ownsNothing(info.Elem) {
			return "", false
		}
		if e.Kind == air.ExprListStore {
			return "assigning `" + m.describe(e.Target) + "[..]`", true
		}
		return "`" + changeName(e.Kind) + "`", true
	}
	return "", false
}

// ownsNothing reports whether overwriting a value of the type frees
// nothing: it is neither a value that moves nor one that copies
// implicitly.
func (m *mover) ownsNothing(id air.TypeID) bool {
	return !m.movable(id) && !m.implicit(id)
}

// changeName is the method a change is written as.
func changeName(kind air.ExprKind) string {
	switch kind {
	case air.ExprListPrepend:
		return "prepend"
	case air.ExprListPush:
		return "push"
	case air.ExprListTruncate:
		return "truncate"
	case air.ExprListPop:
		return "pop"
	case air.ExprListAppend:
		return "append"
	case air.ExprListReserve:
		return "reserve"
	case air.ExprListWrite:
		return "write"
	case air.ExprMaybeSet, air.ExprListSet, air.ExprMapSet:
		return "set"
	case air.ExprMaybeClear:
		return "clear"
	case air.ExprListSwap:
		return "swap"
	case air.ExprListSort:
		return "sort"
	case air.ExprMapDelete:
		return "delete"
	}
	return "this change"
}

// fieldFrees reports whether assigning a field of the struct target, or a
// foreign struct's, overwrites a value that owns storage, and says what it
// is.
func (m *mover) fieldFrees(st *air.Stmt) (string, bool) {
	fieldType := air.NoType
	if st.Value != nil {
		fieldType = st.Value.Type
	}
	if info := m.a.types.info(st.Target.Type); info != nil && st.Field >= 0 && st.Field < len(info.Fields) {
		fieldType = info.Fields[st.Field].Type
	}
	if fieldType == air.NoType || m.ownsNothing(fieldType) {
		return "", false
	}
	name := st.FieldName
	if info := m.a.types.info(st.Target.Type); name == "" && info != nil && st.Field >= 0 && st.Field < len(info.Fields) {
		name = info.Fields[st.Field].Name
	}
	return "assigning `" + m.describe(st.Target) + "." + name + "`", true
}

// sharedChange refuses a change, what, made through the place target when
// target lies in the slot of a name that reads an element in place.
func (m *mover) sharedChange(target *air.Expr, what string) {
	if skipSharedChangeRule || target == nil {
		return
	}
	local, ok := slotOf(m.a.types, target)
	if !ok || !isSourceBinding(m.fn, local) {
		return
	}
	if !m.shared[local] {
		// The binding owns what it holds.
		return
	}
	name := m.localName(local)
	var element *air.Expr
	if defs, known := m.knownDefs(local); known {
		for _, def := range defs {
			if def != nil && def.Kind == air.ExprListAt {
				element = def
				break
			}
		}
	}
	if element == nil {
		m.report(fmt.Sprintf("`%s` reads a value in place, not a copy of it: %s through it would free storage the value still holds", name, what),
			fmt.Sprintf("bind a copy, `.copy()`, to `%s` to change a separate value", name), air.SourcePos{}, "")
		return
	}
	collection := m.describe(element.Target)
	m.report(fmt.Sprintf("`%s` reads an element of `%s` in place, not a copy of it: %s through it would free storage the element still holds", name, collection, what),
		m.sharedChangeHelp(element, collection), air.SourcePos{}, "")
}

// sharedChangeHelp says how to change the element itself, with a pointer to
// it, where the program can take one, and how to change a copy.
func (m *mover) sharedChangeHelp(element *air.Expr, collection string) string {
	index := ".."
	if len(element.Args) > 0 {
		switch arg := &element.Args[0]; arg.Kind {
		case air.ExprConstInt:
			if p, _ := arg.Payload.(*air.TextExprPayload); p != nil {
				index = p.Value
			}
		case air.ExprLoadLocal:
			index = m.describe(arg)
		}
	}
	place := fmt.Sprintf("%s[%s]", collection, index)
	copyOnly := fmt.Sprintf("bind `%s.copy()` to change a separate value", place)
	root, ok := localOf(placeRoot(element.Target))
	if !ok || !isSourceBinding(m.fn, root) && !m.isParam(root) {
		return copyOnly
	}
	switch {
	case m.a.types.isPointer(m.fn.Locals[root].Type):
		if !m.isParam(root) || m.fn.Signature.Params[root].ReadOnly {
			return copyOnly
		}
	case m.isParam(root):
		return copyOnly
	case !m.fn.Locals[root].Mutable:
		return fmt.Sprintf("declare `%s` with `mut` and bind `&mut %s` to change the element itself, or bind `%s.copy()` to change a separate value", m.localName(root), place, place)
	}
	return fmt.Sprintf("bind `&mut %s` to change the element itself, or `%s.copy()` to change a separate value", place, place)
}

// isParam reports whether local is one of the function's parameters.
func (m *mover) isParam(local air.LocalID) bool {
	return local >= 0 && int(local) < len(m.fn.Signature.Params)
}

// verifySharedChanges checks, apart from sharedChange, that no change
// frees storage through the slot of a binding the plan does not make an
// owner of its value: such a binding holds a copy of a descriptor whose
// storage another value owns.
func (m *mover) verifySharedChanges(plan *FunctionPlan) {
	if len(Errors(m.c.diagnostics)) > 0 {
		// A program with errors is not built.
		return
	}
	// A closure's capture is the enclosing function's binding, or a copy
	// of its value, and is checked there.
	captured := map[air.LocalID]bool{}
	for _, capture := range m.fn.Captures {
		captured[capture.Local] = true
	}
	disowned := func(local air.LocalID) bool {
		if local < 0 || int(local) >= len(m.fn.Locals) || m.isParam(local) || captured[local] || !isSourceBinding(m.fn, local) {
			return false
		}
		t := m.fn.Locals[local].Type
		if plan.Owners[local] || plan.Copied[local] || plan.Boxes[local] || m.a.types.isPointer(t) {
			return false
		}
		return m.movable(t) || m.implicit(t)
	}
	flag := func(target *air.Expr, what string) {
		if local, ok := slotOf(m.a.types, target); ok && disowned(local) {
			m.internal(fmt.Sprintf("%s changes storage through a name that reads an element in place, `%s`, which does not own it", what, m.localName(local)), m.fn.Pos)
		}
	}
	eachExpr(&m.fn.Body, func(e *air.Expr) {
		if what, frees := m.freesThroughSlot(e); frees {
			flag(e.Target, what)
		}
	})
	eachStmt(&m.fn.Body, func(st *air.Stmt) {
		if st.Kind != air.StmtSetField && st.Kind != air.StmtSetForeignField || st.Target == nil {
			return
		}
		if what, frees := m.fieldFrees(st); frees {
			flag(st.Target, what)
		}
	})
}
