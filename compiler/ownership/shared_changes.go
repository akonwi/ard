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
// the name's copy of the descriptor, where the element does not; one that
// frees or replaces what the copy points at frees what the element still
// holds. With the collector the name is a copy of the element, and a
// change through it is the copy's alone. So no change is made through
// such a name (sharedChange): the program changes the element through a
// pointer to it, or binds a copy. A name for a value that copies
// implicitly, a string or a struct of strings and numbers, takes its own
// copy where it is bound instead, and is changed as its own; one for a
// value that owns nothing, a number or a fixed array of them, holds its
// own value already.

// skipSharedChangeRule turns sharedChange off, for a test to show that
// verifySharedChanges finds what it refuses.
var skipSharedChangeRule bool

// nameOf returns the local the place is reached from without a pointer:
// the place is the local, or a field, a tuple's element or an element of
// a list, a fixed array or a map of it, at any depth. A place reached
// through a pointer lies in what the pointer points at instead.
func nameOf(types *typeFacts, place *air.Expr) (air.LocalID, bool) {
	for x := place; x != nil; x = x.Target {
		if types.isPointer(x.Type) {
			return 0, false
		}
		switch x.Kind {
		case air.ExprLoadLocal:
			return localOf(x)
		case air.ExprGetField, air.ExprTupleElem, air.ExprForeignFieldAccess, air.ExprListAt, air.ExprListAtChecked, air.ExprMapGet:
		default:
			return 0, false
		}
	}
	return 0, false
}

// changeWhat says how the change e is made, for a message: "with
// `push`", "by assigning `row[..]`".
func (m *mover) changeWhat(e *air.Expr) string {
	if e.Kind == air.ExprListStore {
		return "by assigning `" + m.describe(e.Target) + "[..]`"
	}
	return "with `" + changeName(e.Kind) + "`"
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

// fieldChange says how assigning a field of the struct target, or a
// foreign struct's, is made, for a message: "by assigning `b.n`".
func (m *mover) fieldChange(st *air.Stmt) string {
	name := st.FieldName
	if info := m.a.types.info(st.Target.Type); name == "" && info != nil && st.Field >= 0 && st.Field < len(info.Fields) {
		name = info.Fields[st.Field].Name
	}
	return "by assigning `" + m.describe(st.Target) + "." + name + "`"
}

// sharedChange refuses a change, what, made through the place target when
// target is reached from a name that reads an element in place and does
// not hold a value of its own.
func (m *mover) sharedChange(target *air.Expr, what string) {
	if skipSharedChangeRule || target == nil {
		return
	}
	local, ok := nameOf(m.a.types, target)
	if !ok || !isSourceBinding(m.fn, local) {
		return
	}
	if !m.shared[local] {
		// The binding owns what it holds.
		return
	}
	if t := m.fn.Locals[local].Type; !m.movable(t) {
		// A value that copies implicitly is copied where the name is
		// given it, and one that owns nothing is the name's own.
		if m.implicit(t) {
			m.copied[local] = true
		}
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
		m.report(fmt.Sprintf("`%s` reads a value in place, not a copy of it, so it cannot be changed %s", name, what),
			fmt.Sprintf("bind a copy, `.copy()`, to `%s` to change a separate value", name), air.SourcePos{}, "")
		return
	}
	collection := m.describe(element.Target)
	m.report(fmt.Sprintf("`%s` reads an element of `%s` in place, not a copy of it, so it cannot be changed %s", name, collection, what),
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

// verifySharedChanges checks, apart from sharedChange, that no change is
// made through a binding the plan does not make an owner of its value:
// such a binding reads a value another one owns.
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
		for x := target; x != nil && !m.a.types.isPointer(x.Type); x = x.Target {
			if local, ok := localOf(x); ok {
				if disowned(local) {
					m.internal(fmt.Sprintf("a change %s is made through a name that reads a value in place, `%s`, which does not own it", what, m.localName(local)), m.fn.Pos)
				}
				return
			}
			switch x.Kind {
			case air.ExprGetField, air.ExprTupleElem, air.ExprForeignFieldAccess, air.ExprListAt, air.ExprListAtChecked, air.ExprMapGet:
			default:
				// Not a place in the value the name holds.
				return
			}
		}
	}
	eachExpr(&m.fn.Body, func(e *air.Expr) {
		if changesInPlace(e.Kind) {
			flag(e.Target, m.changeWhat(e))
		}
	})
	eachStmt(&m.fn.Body, func(st *air.Stmt) {
		if st.Kind != air.StmtSetField && st.Kind != air.StmtSetForeignField || st.Target == nil {
			return
		}
		flag(st.Target, m.fieldChange(st))
	})
}
