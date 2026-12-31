package ownership

import "github.com/akonwi/ard/compiler/air"

// A value that copies implicitly, one that holds strings and nothing else
// that owns storage, is copied wherever it is taken from the binding that
// keeps it: the taker gets bytes of its own, and the binding frees its
// value when it is done with it. When the read that takes it is the last use
// of the binding, the copy and the free cancel out, and the value is moved
// instead: the read is planned as a move, as a read that takes a value that
// owns storage is, and not as a copy. A read that copies a part of the
// binding's value, a field at any depth, is the same: at the binding's
// last use the part is taken out of the value (Emptied), which frees the
// rest, and nothing is copied.
//
// This is an optimisation, and invisible. Nothing a program can do sees the
// difference, so a read is moved only when the walk proves that nothing
// reads the binding afterwards and that nothing refers to the binding's
// value where it is. When it cannot, the value is copied. What follows is
// said of the binding, and holds as well of every name that reads part of
// its value where it is, an element, a field, a pattern's part or a loop's
// item at any depth (see tie). The read is not the last when:
//
//   - the binding is read again on some path after it, around a loop
//     included, before it is bound again (the walk's state carries the
//     reads that took a copy, and a later read of the binding or of a name
//     bound to part of its value ends them; see moveState.copied);
//   - the statement that takes it reads the binding anywhere else in it,
//     whatever the order it is walked in (see anchors for which statement
//     that is);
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

// tie records that local names a value where e reads it, without a copy
// of its own: an element, a field, a pattern's part, a loop's item, at any
// depth. Which kinds of expression read in place is not asked: the name is
// tied to every binding e mentions, so that a read of the name counts as a
// read of each of them, and anything that holds the name holds them.
func (m *mover) tie(local air.LocalID, e *air.Expr) {
	eachExprIn(e, func(x *air.Expr) {
		root, ok := localOf(x)
		if !ok || root == local {
			return
		}
		m.within[local] = append(m.within[local], root)
		m.aliasedBy[root] = append(m.aliasedBy[root], local)
	})
}

// endCopies records that local is read here, so that no read before this
// one took the last copy of its value, of the value of a binding it
// names, or of one it is part of.
func (m *mover) endCopies(local air.LocalID) {
	seen := map[air.LocalID]bool{}
	for next := []air.LocalID{local}; len(next) > 0; {
		owner := next[len(next)-1]
		next = next[:len(next)-1]
		if seen[owner] {
			continue
		}
		seen[owner] = true
		for read := range m.state.copied[owner] {
			m.notLast[read] = true
		}
		delete(m.state.copied, owner)
		if a, ok := m.aliases[owner]; ok && a.hasRoot {
			next = append(next, a.root)
		}
		next = append(next, m.within[owner]...)
	}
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
	anchors := m.anchors()
	for e, read := range m.lastUse {
		if m.notLast[e] || !plan.Owners[read.local] {
			continue
		}
		names := m.tiedTo(read.local)
		if heldAny(held, names) || !m.alone(read, names, anchors) {
			continue
		}
		delete(m.copies, e)
		if m.partCopies[e] {
			// The part is taken out of the value, which frees the rest.
			m.emptied[e] = true
			continue
		}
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
	// Every binding an expression mentions, not only the one a place
	// starts from: `&arr[i]` points into arr whatever kind of place it is.
	rooted := func(e *air.Expr) {
		eachExprIn(e, func(x *air.Expr) {
			if local, ok := localOf(x); ok {
				held[local] = true
			}
		})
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
		if types.isPointer(e.Type) || types.mayHoldPointer(e.Type) {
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

// tiedTo returns local and every name that reads part of its value where
// it is, at any remove.
func (m *mover) tiedTo(local air.LocalID) map[air.LocalID]bool {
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
	add(local)
	return names
}

func heldAny(held, names map[air.LocalID]bool) bool {
	for name := range names {
		if held[name] {
			return true
		}
	}
	return false
}

// anchors maps each statement of the function, and each block result, to
// the statement whose parts run in an order the walk cannot rely on: the
// statement itself where nothing outside it is part way through running,
// and otherwise the statement it is nested in.
//
// The statements of the function's body run one after another, and so do
// the statements of a loop's body and of an arm of a conditional, a match
// or a try, and of a block, that is a statement of its own or the whole
// value of one: what runs before them is done with, and they are each
// other's alternatives. Nested anywhere else, in an argument, an operand,
// an interpolation, a literal or a select, a block runs while the
// expression around it is part way through: a binding that expression has
// lent may still be read after the block, and a select makes the value of
// every arm before it chooses one. A statement there is anchored to the
// statement the expression is in.
func (m *mover) anchors() map[any]any {
	anchors := map[any]any{}
	var block func(b *air.Block, own bool, outer any)
	var expr func(e *air.Expr, whole bool, outer any)
	// whole says that e is the whole of a statement, or of a block's
	// value, whose statements are anchored to themselves.
	expr = func(e *air.Expr, whole bool, outer any) {
		if e == nil {
			return
		}
		arms := whole
		switch e.Kind {
		case air.ExprIf, air.ExprMatch, air.ExprMatchMaybe, air.ExprBlock, air.ExprUnsafeBlock, air.ExprTryResult, air.ExprTryMaybe:
		default:
			arms = false
		}
		eachChild(e, func(child *air.Expr) { expr(child, false, outer) }, func(b *air.Block) { block(b, arms, outer) })
	}
	block = func(b *air.Block, own bool, outer any) {
		for i := range b.Stmts {
			st := &b.Stmts[i]
			anchor := outer
			if own {
				anchor = st
			}
			anchors[st] = anchor
			switch st.Kind {
			case air.StmtLet, air.StmtAssign:
				expr(st.Value, own, anchor)
			default:
				expr(st.Value, false, anchor)
			}
			expr(st.Expr, own, anchor)
			expr(st.Target, false, anchor)
			expr(st.Condition, false, anchor)
			// A loop's body runs after its condition is done with.
			block(&st.Body, own && (st.Kind == air.StmtWhile || st.Kind == air.StmtForMap), anchor)
		}
		if b.Result != nil {
			anchor := outer
			if own {
				anchor = b.Result
			}
			anchors[b.Result] = anchor
			expr(b.Result, own, anchor)
		}
	}
	block(&m.fn.Body, true, nil)
	return anchors
}

// alone reports whether the read is the only mention of names, its
// binding and the names tied to it, in the statement it is anchored to. Binding the name again counts too, except where the
// statement itself does so once its value is made.
func (m *mover) alone(read copiedRead, names map[air.LocalID]bool, anchors map[any]any) bool {
	count := 0
	visit := func(x *air.Expr) {
		if local, ok := localOf(x); ok && names[local] {
			count++
		}
	}
	bound := func(st *air.Stmt) {
		switch st.Kind {
		case air.StmtLet, air.StmtAssign, air.StmtForMap:
			if names[st.Local] || names[st.ValueLocal] {
				count++
			}
		}
	}
	switch anchor := anchors[read.stmt].(type) {
	case *air.Stmt:
		if anchor == nil {
			return false
		}
		for _, part := range []*air.Expr{anchor.Value, anchor.Expr, anchor.Target, anchor.Condition} {
			eachExprIn(part, visit)
			eachStmtIn(part, bound)
		}
		eachExpr(&anchor.Body, visit)
		eachStmt(&anchor.Body, bound)
	case *air.Expr:
		if anchor == nil {
			return false
		}
		eachExprIn(anchor, visit)
		eachStmtIn(anchor, bound)
	default:
		return false
	}
	return count == 1
}
