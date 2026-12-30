package ownership

import "github.com/akonwi/ard/compiler/air"

// A value that copies implicitly, one that holds strings and nothing else
// that owns storage, is copied wherever it is taken from the binding that
// keeps it: the taker gets bytes of its own, and the binding frees its
// value when it is done with it. When the read that takes it is the last use
// of the binding, the copy and the free cancel out, and the value is moved
// instead: the read is planned as a move, as a read that takes a value that
// owns storage is, and not as a copy.
//
// This is an optimisation, and invisible. Nothing a program can do sees the
// difference, so a read is moved only when the walk proves that nothing
// reads the binding afterwards and that nothing refers to the binding's
// value where it is. When it cannot, the value is copied. The read is not
// the last when:
//
//   - the binding is read again on some path after it, around a loop
//     included, before it is bound again (the walk's state carries the
//     reads that took a copy, and a later read of the binding or of a name
//     bound to part of its value ends them; see moveState.copied);
//   - the statement that takes it reads the binding again anywhere in it,
//     whatever the order it is walked in;
//   - deferred work, a closure or a fiber reads the binding, which they do
//     when they run and not where they are written;
//   - a pointer is taken to the binding or a part of it, or the binding is
//     given to an expression whose value is or holds a pointer, which may
//     then point into the binding;
//   - the binding is not one the function owns outright;
//   - the walk did not go through every read of the binding, or gave up on
//     a loop before it settled.
//
// A panic ends the program, and a `try` that returns early runs the catch
// block the walk went through, so neither reads a binding the walk did not
// see.

// copiedFrom records that e takes a copy of the value of local, which may
// be the binding's last use.
func (m *mover) copiedFrom(e *air.Expr, local air.LocalID) {
	if _, ok := m.borrowed[local]; ok {
		return
	}
	m.lastUse[e] = copiedRead{local: local, stmt: m.stmt}
	m.state.copied[local] = map[*air.Expr]bool{e: true}
}

// readCount is the number of reads of a binding in the function's body.
func (m *mover) readCount() int {
	if m.reads == 0 {
		m.reads = -1
		eachExpr(&m.fn.Body, func(e *air.Expr) {
			if e.Kind == air.ExprLoadLocal {
				m.reads++
			}
		})
		m.reads++
	}
	return m.reads
}

// lastUses turns each read that takes a copy at the binding's last use
// into a move of the binding.
func (m *mover) lastUses(plan *FunctionPlan) {
	if len(m.lastUse) == 0 || m.unsettled {
		return
	}
	held := m.heldElsewhere()
	if held == nil {
		return
	}
	for e, read := range m.lastUse {
		if m.notLast[e] || !plan.Owners[read.local] || held[read.local] || !m.alone(e, read) {
			continue
		}
		delete(m.copies, e)
		m.moves[e] = append(m.moves[e], read.local)
	}
}

// heldElsewhere returns the bindings whose value something other than the
// binding may read later: deferred work, a closure, a fiber, or a pointer.
// It also holds the bindings with a read the walk did not go through. It
// returns nil when the function has deferred work, which may read any of
// them as the function returns.
func (m *mover) heldElsewhere() map[air.LocalID]bool {
	held := map[air.LocalID]bool{}
	deferred := false
	eachStmt(&m.fn.Body, func(st *air.Stmt) {
		if st.Kind == air.StmtDefer {
			deferred = true
		}
	})
	if deferred {
		return nil
	}
	rooted := func(e *air.Expr) {
		if local, ok := localOf(placeRoot(e)); ok {
			held[local] = true
		}
	}
	types := m.a.types
	eachExpr(&m.fn.Body, func(e *air.Expr) {
		switch e.Kind {
		case air.ExprLoadLocal:
			if local, ok := localOf(e); ok && !m.walked[e] {
				held[local] = true
			}
		case air.ExprMakeClosure:
			if payload, _ := e.Payload.(*air.CallExprPayload); payload != nil {
				for _, local := range payload.CaptureLocals {
					held[local] = true
				}
			}
		case air.ExprMutRef:
			if payload, _ := e.Payload.(*air.ReferenceExprPayload); payload == nil || payload.Mode != air.FreshValue {
				rooted(e.Target)
			}
		}
		if types.isPointer(e.Type) || types.holdsPointer(e.Type) {
			// A borrow may come from any binding it was made from.
			if e.Target != nil {
				rooted(e.Target)
			}
			for i := range e.Args {
				rooted(&e.Args[i])
			}
		}
	})
	return held
}

// alone reports whether e is the only read of its binding, or of a name
// bound to part of the binding's value, in the statement it is in. Within
// a statement the walk's order need not be the order the reads run in.
func (m *mover) alone(e *air.Expr, read copiedRead) bool {
	names := map[air.LocalID]bool{}
	var add func(local air.LocalID)
	add = func(local air.LocalID) {
		if names[local] {
			return
		}
		names[local] = true
		for _, alias := range m.aliasedBy[local] {
			add(alias)
		}
	}
	add(read.local)
	count := 0
	visit := func(x *air.Expr) {
		if local, ok := localOf(x); ok && names[local] {
			count++
		}
	}
	switch stmt := read.stmt.(type) {
	case *air.Stmt:
		if stmt == nil {
			return false
		}
		for _, part := range []*air.Expr{stmt.Value, stmt.Expr, stmt.Target, stmt.Condition} {
			eachExprIn(part, visit)
		}
		eachExpr(&stmt.Body, visit)
	case *air.Expr:
		if stmt == nil {
			return false
		}
		eachExprIn(stmt, visit)
	default:
		return false
	}
	return count == 1
}
