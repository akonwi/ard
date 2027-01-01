package ownership

import (
	"fmt"

	"github.com/akonwi/ard/compiler/air"
)

// An expression evaluates its operands in turn (eachOperand) and does its
// work once they are all done: a call runs, an operator combines what its
// operands gave it. An operand whose value is read in place, as `xs[0]` is
// passed to a parameter that is not `own` or `s` is the left operand of
// `+`, gives the expression the value where a binding keeps it, and the
// expression reads it only when it runs. A later operand that moves,
// changes or lends for writing what that value was read from frees it
// under the expression: `two(xs[0], clear(&mut xs))` hands `two` a string
// `clear` freed. So such an operand is in use from where it is evaluated
// until the expression has run (operandsInUse). When its type copies
// implicitly it is copied where it is evaluated, and the copy freed with
// the statement's temporaries; otherwise the program is refused. A borrow
// of a binding's own slot, `&xs`, points where the binding is whatever is
// done to its value, and only a move empties that; a copy of a pointer
// points where the pointer does, whatever is done through it.
//
// An operation that changes a collection where it is held, as `xs[0] = v`
// does, reads where it is before its operands: the storage of the list it
// writes an element of, or the storage the place it changes lies in when
// that is an element. A later operand that moves, changes or lends for
// writing that storage frees it before the write (operandsInUse, and
// fieldInUse for a field of an element), and the program is refused. A place that is a binding's own slot, or a field of
// one, stays where it is: a move empties the slot in place, and what is
// written there is the binding's again.
//
// An operand lent for writing to a call is lent when the call runs, after
// every operand: lentUnder judges the operands against it.

// skipOperandRule turns operandsInUse and fieldInUse off, for a test to show
// that verifyOperands finds what they refuse.
var skipOperandRule bool

// loggedAccess is an access other than a read, in the order the borrow check
// comes to it: what is done to the part of root at path.
type loggedAccess struct {
	root air.LocalID
	path string
	what string
}

// logAccess records an access other than a read.
func (b *borrowCheck) logAccess(root air.LocalID, path, what string) {
	b.within.log = append(b.within.log, loggedAccess{root: root, path: path, what: what})
}

// consumerOperands lists the operands of e in the order they are evaluated,
// when e reads them after they are all evaluated: not a conditional, a match
// or a block, whose branches are alternatives and whose names are checked as
// names, nor a closure, which is made of what it captures.
func consumerOperands(e *air.Expr) []*air.Expr {
	if before, _, _, ok := selectArms(e); ok {
		return before
	}
	if e.Kind == air.ExprMakeClosure || eachResult(e, func(*air.Block) {}, func(*air.Expr) {}) {
		return nil
	}
	var operands []*air.Expr
	eachOperand(e, func(child *air.Expr) { operands = append(operands, child) }, func(*air.Block) {})
	return operands
}

// callKind reports whether e is a call, whose operands lent for writing are
// lent when it runs (pinLends, lentUnder).
func callKind(e *air.Expr) bool {
	switch e.Kind {
	case air.ExprCall, air.ExprCallClosure, air.ExprCallTrait, air.ExprForeignCall, air.ExprForeignMethodCall:
		return true
	}
	return false
}

// readInPlace returns what the operand's value is read from, where the value
// is read in place: a value that owns storage or copies implicitly and is
// neither new, copied nor taken, or a borrow.
func (b *borrowCheck) readInPlace(operand *air.Expr) inPlaceRead {
	types := b.m.a.types
	if operand == nil || b.m.fresh(operand) || b.m.copies[operand] || len(b.m.moves[operand]) > 0 || types.holdsFunction(operand.Type) || lentByHandle(operand) {
		return inPlaceRead{}
	}
	read := inPlaceRead{}
	var from loans
	switch {
	case b.carrier(operand.Type):
		carried, fresh := b.loansOf(operand)
		if fresh {
			return inPlaceRead{}
		}
		from = carried
		// A borrow of a binding's own slot, or of a field of it, points
		// where the binding is whatever is done to its value: only a move
		// empties it.
		read.movesOnly = lendsSlot(operand, b)
	case b.m.movable(operand.Type) || b.m.implicit(operand.Type):
		from, read.copies = b.readsFrom(operand), b.m.implicit(operand.Type)
	default:
		return inPlaceRead{}
	}
	for key, pos := range from {
		if key.called || key.copies && b.m.copied[key.name] {
			// A name that copies its value where it is bound reads its
			// own copy.
			continue
		}
		if key.alias && !b.m.boxes(key.root) {
			// A copy of a pointer points where the pointer does, whatever
			// is done through it or to the pointer.
			read.via = append(read.via, key.root)
			continue
		}
		if read.found == nil {
			read.found = loans{}
		}
		read.found[key] = pos
	}
	return read
}

// inPlaceRead is what an operand reads in place (readInPlace): the loans of
// what it is read from, whether it copies implicitly and may be copied
// instead, and whether only a move of what it borrows is in its way.
type inPlaceRead struct {
	found     loans
	copies    bool
	movesOnly bool
	// via lists the pointers the operand is a copy of.
	via []air.LocalID
}

// lendsSlot reports whether e is a borrow of a binding's own slot, or of a
// field of one: not of an element, and not through a pointer.
func lendsSlot(e *air.Expr, b *borrowCheck) bool {
	payload, _ := e.Payload.(*air.ReferenceExprPayload)
	if e.Kind != air.ExprMutRef || payload == nil || payload.Mode != air.AddressablePlace {
		return false
	}
	x := e.Target
	for x != nil && (x.Kind == air.ExprGetField || x.Kind == air.ExprTupleElem) {
		x = x.Target
	}
	local, ok := localOf(x)
	return ok && !b.holder(b.localType(local))
}

// in reports whether the access, what is done to the part of root at path,
// is in the way of the read.
func (r inPlaceRead) in(b *borrowCheck, root air.LocalID, path, what string) bool {
	if r.movesOnly && what != "moved" {
		return false
	}
	for _, pointer := range r.via {
		if root == pointer {
			return false
		}
	}
	return b.accessReaches(root, path, what, r.found)
}

// lentByHandle reports whether e is, or is a part of, the value a c::Handle
// lends until the statement ends (isHandleValue): nothing done to the
// handle before then frees it.
func lentByHandle(e *air.Expr) bool {
	for x := e; x != nil; x = x.Target {
		if isHandleValue(x) {
			return true
		}
		switch x.Kind {
		case air.ExprGetField, air.ExprTupleElem, air.ExprListAt, air.ExprMapKeyAt, air.ExprMapValueAt:
			continue
		}
		return false
	}
	return false
}

// accessReaches reports whether an access, what is done to the part of
// root at path, reaches a part of what the loans in found are of: directly,
// or, for a change, through a pointer that can be written through or a
// function value that captured something for writing, as changedThrough
// follows them. A function value that only reads what it captured changes
// none of it when it is called, and a pointer or a function value moved
// elsewhere changes nothing.
func (b *borrowCheck) accessReaches(root air.LocalID, path, what string, found loans) bool {
	for key := range found {
		if key.root == root && overlap(key.path, path) {
			return true
		}
	}
	if what == "moved" || what == "assigned" || !b.carrier(b.localType(root)) {
		return false
	}
	function := !b.m.a.types.isPointer(b.localType(root)) && b.callable(root)
	for held := range b.held[root] {
		switch {
		case function && !held.mutable && !(b.pointer(held.root) && !b.readOnly(held.root)):
			continue
		case !function && !held.mutable && !held.alias && !held.view:
			continue
		}
		for key := range found {
			if key.root == held.root && overlap(key.path, held.path+path) {
				return true
			}
		}
	}
	return false
}

// accessIn returns the first access the borrow check came to while checking
// operand that is in the way of read.
func (b *borrowCheck) accessIn(operand *air.Expr, read inPlaceRead) (loggedAccess, bool) {
	span, ok := b.within.spans[operand]
	if !ok {
		return loggedAccess{}, false
	}
	for _, a := range b.within.log[span[0]:span[1]] {
		if read.in(b, a.root, a.path, a.what) {
			return a, true
		}
	}
	return loggedAccess{}, false
}

// operandsInUse checks the operands of e, once e has been checked, against
// what the operands after each do to what it reads in place. errors is how
// many errors had been found when e was come to: a hazard already refused
// within e is not reported twice.
func (b *borrowCheck) operandsInUse(e *air.Expr, errors int) {
	if skipOperandRule {
		return
	}
	reported := len(Errors(b.m.c.diagnostics)) > errors
	operands := consumerOperands(e)
	if changesInPlace(e.Kind) && e.Target != nil {
		if found := b.storageRead(e); len(found) > 0 && !reported {
			for i := range e.Args {
				if a, ok := b.accessIn(&e.Args[i], inPlaceRead{found: found}); ok {
					b.report(fmt.Sprintf("%s is %s before %s writes where it reads", b.subject(a.root), a.what, b.writer(e)),
						"work out the value in a statement of its own before this one", air.SourcePos{}, "")
					return
				}
			}
		}
	}
	for i, operand := range operands {
		if operand == e.Target && changesInPlace(e.Kind) {
			// The place changed: storageRead.
			continue
		}
		read := b.readInPlace(operand)
		if len(read.found) == 0 {
			continue
		}
		for _, later := range operands[i+1:] {
			if callKind(e) && lendsForWriting(later) {
				// Lent when the call runs: lentUnder.
				continue
			}
			a, ok := b.accessIn(later, read)
			if !ok {
				continue
			}
			if read.copies {
				b.m.copies[operand] = true
				b.m.temporaries[operand] = true
				break
			}
			if reported {
				return
			}
			help := "pass a copy of the earlier operand, with `.copy()`, or split the statement"
			if b.carrier(operand.Type) {
				help = "split the statement, so that the borrow the earlier operand passes is done with first"
			}
			b.report(fmt.Sprintf("%s is %s while an earlier operand still reads it in place", b.subject(a.root), a.what), help, air.SourcePos{}, "")
			return
		}
	}
}

// writer names the operation e that changes its target in place, for a
// message.
func (b *borrowCheck) writer(e *air.Expr) string {
	switch e.Kind {
	case air.ExprListStore:
		return "the assignment"
	}
	return "the change"
}

// storageRead returns the loans of the storage the operation e, which changes
// its target where it is held, reads before its operands are evaluated: what
// the value of its target is read from, through a pointer too, for an
// operation that writes into the elements of a list or a map, and otherwise
// the storage its target lies in (storageAround).
func (b *borrowCheck) storageRead(e *air.Expr) loans {
	switch e.Kind {
	case air.ExprListSet, air.ExprListStore, air.ExprListSwap, air.ExprListSort, air.ExprMapSet, air.ExprMapDelete:
		return b.readsFrom(e.Target)
	}
	return b.storageAround(e.Target)
}

// storageAround returns the loans of the storage the place e lies in, where
// that is not a binding's own slot or a field of one: the storage of a
// collection it is an element of. A place a pointer reaches is its
// holder's to keep: the borrow check judges a pointer used after the
// operands (liveExpr).
func (b *borrowCheck) storageAround(e *air.Expr) loans {
	for x := e; x != nil; x = x.Target {
		switch x.Kind {
		case air.ExprGetField, air.ExprTupleElem:
			continue
		case air.ExprListAt, air.ExprMapKeyAt, air.ExprMapValueAt:
			return b.readsFrom(x.Target)
		}
		return nil
	}
	return nil
}

// fieldInUse checks a statement that assigns a field, st, once it has been
// checked: the address of the field is worked out before the value, and
// lies in the storage of a collection when the struct is an element of
// one (storageAround). errors is as for operandsInUse.
func (b *borrowCheck) fieldInUse(st *air.Stmt, errors int) {
	if skipOperandRule || st.Kind != air.StmtSetField || st.Target == nil || b.m.a.types.isPointer(st.Target.Type) || len(Errors(b.m.c.diagnostics)) > errors {
		return
	}
	found := b.storageAround(st.Target)
	if len(found) == 0 {
		return
	}
	if a, ok := b.accessIn(st.Value, inPlaceRead{found: found}); ok {
		b.report(fmt.Sprintf("%s is %s before the assignment writes where it reads", b.subject(a.root), a.what),
			"work out the value in a statement of its own before this one", air.SourcePos{}, "")
	}
}

// verifyOperands checks the expressions of a statement, or the result of a
// block, another way: for each expression, it takes what each operand reads
// in place and what the operands after it did, as the borrow check noted it
// (within.accesses) and as the plan moves it, and for an operation that
// changes its target in place, what it reads of its target before its
// operands. Each operand that reads what a later operand moved or changed
// must be copied where it is evaluated, and no change in place may have its
// target's storage moved or changed by its operands; anything else is
// reported as an error of the compiler's. A call's operand lent for writing
// is lent when the call runs, after all of them.
func (b *borrowCheck) verifyOperands(exprs []*air.Expr, st *air.Stmt) {
	done := func(operand *air.Expr) []withinAccess {
		var found []withinAccess
		eachExprIn(operand, func(x *air.Expr) {
			found = append(found, b.within.accesses[x]...)
			for _, local := range b.m.moves[x] {
				found = append(found, withinAccess{root: local, how: accessChange, what: "moved"})
			}
		})
		return found
	}
	reached := func(accesses []withinAccess, read inPlaceRead) (withinAccess, bool) {
		for _, a := range accesses {
			if read.in(b, a.root, a.path, a.what) {
				return a, true
			}
		}
		return withinAccess{}, false
	}
	inPlace := func(operand *air.Expr) inPlaceRead {
		types := b.m.a.types
		if b.m.fresh(operand) || len(b.m.moves[operand]) > 0 || types.holdsFunction(operand.Type) || lentByHandle(operand) {
			return inPlaceRead{}
		}
		read := inPlaceRead{found: loans{}}
		var from loans
		switch {
		case b.carrier(operand.Type):
			carried, fresh := b.loansOf(operand)
			if fresh {
				return inPlaceRead{}
			}
			from, read.movesOnly = carried, lendsSlot(operand, b)
		case b.m.movable(operand.Type) || b.m.implicit(operand.Type):
			from = b.readsFrom(operand)
		default:
			return inPlaceRead{}
		}
		for key, pos := range from {
			switch {
			case key.called || key.copies && b.m.copied[key.name]:
			case key.alias && !b.m.boxes(key.root):
				read.via = append(read.via, key.root)
			default:
				read.found[key] = pos
			}
		}
		return read
	}
	fault := func(what string) {
		b.unaccounted = append(b.unaccounted, unaccounted{what: what, pos: b.pos})
	}
	if st != nil && st.Kind == air.StmtSetField && st.Target != nil && !b.m.a.types.isPointer(st.Target.Type) {
		if a, ok := reached(done(st.Value), inPlaceRead{found: b.storageAround(st.Target)}); ok {
			fault(fmt.Sprintf("`%s` is %s by the value of a field assignment into its storage, which the borrow check let through", b.name(a.root), a.what))
		}
	}
	for _, e := range exprs {
		eachExprIn(e, func(x *air.Expr) {
			if changesInPlace(x.Kind) && x.Target != nil {
				storage := inPlaceRead{found: b.storageRead(x)}
				for i := range x.Args {
					if a, ok := reached(done(&x.Args[i]), storage); ok {
						fault(fmt.Sprintf("`%s` is %s by an operand of a change in place of its storage, which the borrow check let through", b.name(a.root), a.what))
						return
					}
				}
			}
			operands := consumerOperands(x)
			var lent []withinAccess
			if callKind(x) {
				for _, operand := range operands {
					if lendsForWriting(operand) {
						lent = append(lent, done(operand)...)
					}
				}
			}
			for i, operand := range operands {
				if operand == x.Target && changesInPlace(x.Kind) {
					continue
				}
				read := inPlace(operand)
				if len(read.found) == 0 {
					continue
				}
				var later []withinAccess
				if !b.holder(operand.Type) {
					// A borrow lent to the call with one lent for
					// writing is call's to judge.
					later = append(later, lent...)
				}
				for _, next := range operands[i+1:] {
					if !(callKind(x) && lendsForWriting(next)) {
						later = append(later, done(next)...)
					}
				}
				a, ok := reached(later, read)
				if !ok || b.m.copies[operand] && b.m.implicit(operand.Type) {
					continue
				}
				fault(fmt.Sprintf("an operand reads `%s` in place while a later one %s it, and is not copied, which the borrow check let through", b.name(a.root), verbOf(a.what)))
				return
			}
		})
	}
}

// verbOf turns what an access does, as a message has it, into a verb.
func verbOf(what string) string {
	switch what {
	case "moved":
		return "moves"
	case "changed":
		return "changes"
	}
	return "makes an access to"
}
