package ownership

import (
	"fmt"
	"strconv"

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
// the statement's temporaries; otherwise the program is refused. What an
// operand reads is found from the loans the borrow check gives each value
// on the way down to it (readRoots): `first(&xs).*` and `view(&xs)[0]` are
// read from `xs`, `q[0]` from what the pointer `q` points at.
//
// Two operands are not affected by all of it. A borrow passed on itself is
// a pointer to a place, and a change made to the place's value leaves the
// place where it was: a borrow of a binding's own slot, or a field of it,
// `&xs` or `&b.items`, of a binding that is no pointer or function value,
// is in the way of a move of the binding alone, which empties the slot;
// and the pointer itself as it is written, `p`, a copy of it, `&p.*` or
// `&p.items`, is in the way of nothing done through that pointer or a copy
// of it, which changes what it points at where it is (pointerName,
// lendsThrough). A borrow or a view a call makes through a pointer,
// `first(p)` or `view(p)`, points into the storage the value has, and is
// in the way of every change and move of what it borrows. A value read
// through any of them is read from what they point at, and is affected by
// any change to it, through whichever pointer or name.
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
	if operand == nil || !b.carrier(operand.Type) && b.m.fresh(operand) || b.m.copies[operand] || len(b.m.moves[operand]) > 0 || b.m.takesPart(operand) || types.holdsFunction(operand.Type) || lentByHandle(operand) {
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
		// empties it. One of a field of what a pointer points at points
		// there whatever is done through that pointer.
		read.movesOnly = lendsSlot(operand, b)
		if pointer, ok := lendsThrough(operand, b); ok {
			read.via = append(read.via, pointer)
		}
	case b.m.movable(operand.Type) || b.m.implicit(operand.Type):
		from, read.copies = b.readRoots(operand), b.m.implicit(operand.Type)
	default:
		return inPlaceRead{}
	}
	// The pointer itself, `&p.*` or `&p.field`, points where the pointer
	// does: what it borrows through a copy of the pointer is a copy too.
	copiesPointer := pointerName(operand, b) || len(read.via) > 0
	for key, pos := range from {
		if key.called || key.copies && b.m.copied[key.name] {
			// A name that copies its value where it is bound reads its
			// own copy.
			continue
		}
		if copiesPointer && key.alias && !b.m.boxes(key.root) {
			// A copy of a pointer points where the pointer does, whatever
			// is done through it or to the pointer. What is read through
			// it is another matter: a value read through a pointer is read
			// from what the pointer points at, and so is a borrow or a
			// view a call makes of it, `first(p)` or `view(p)`, which
			// points into the storage the pointer reaches.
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

// readRoots returns the loans of what the value of e is read from, where it
// is read in place: what readsFrom finds, and the loans the borrow check
// gives the value e is a part of, at each step down to where it is read
// from: `first(&xs).*` is read from what `first(&xs)` borrows, `q[0]` from
// what `q` points at, `view(&xs).at(0).or("d")` from the list the view is
// of.
func (b *borrowCheck) readRoots(e *air.Expr) loans {
	found := loans{}.add(b.readsFrom(e))
	for x := e; x != nil; x = x.Target {
		if b.carrier(x.Type) && !b.m.a.types.holdsFunction(x.Type) {
			carried, _ := b.loansOf(x)
			found = found.add(carried)
		}
		if !partOf(x.Kind) {
			break
		}
	}
	return found
}

// partOf reports whether an expression of the kind reads its value out of
// its target's, where the target's value keeps it.
func partOf(kind air.ExprKind) bool {
	switch kind {
	case air.ExprListAt, air.ExprListAtChecked, air.ExprGetField, air.ExprTupleElem, air.ExprDeref,
		air.ExprMapGet, air.ExprMapKeyAt, air.ExprMapValueAt, air.ExprListSlice:
		return true
	}
	return unwraps(kind)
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

// pointerName reports whether the operand is a pointer a binding holds,
// passed on itself, as it is written: `p`, a copy of one, or `&p.*`. Its
// value is where the pointer points, whatever is done through it. A borrow
// or a view a call makes through the pointer, `first(p)` or `view(p)`, is
// not: it points into the storage the pointer reaches.
func pointerName(operand *air.Expr, b *borrowCheck) bool {
	local, ok := localOf(reborrowed(operand))
	return ok && b.pointer(local) && !b.m.boxes(local)
}

// reborrowed returns what `&p.*` borrows again, the pointer expression p,
// and any other operand as it is.
func reborrowed(operand *air.Expr) *air.Expr {
	if operand.Kind != air.ExprMutRef || operand.Target == nil {
		return operand
	}
	if operand.Target.Kind == air.ExprDeref && operand.Target.Target != nil {
		return operand.Target.Target
	}
	if payload, _ := operand.Payload.(*air.ReferenceExprPayload); payload != nil && payload.Mode == air.ExistingReference {
		return operand.Target
	}
	return operand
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

// copiesPointer reports whether local holds a copy of the pointer in
// pointer: it points where pointer does.
func (b *borrowCheck) copiesPointer(local, pointer air.LocalID) bool {
	if !b.pointer(local) {
		return false
	}
	for key := range b.held[local] {
		if key.root == pointer && key.alias {
			return true
		}
	}
	return false
}

// lendsThrough returns the pointer e borrows a field of what it points at
// through, or what it points at itself: `&p.items`.
func lendsThrough(e *air.Expr, b *borrowCheck) (air.LocalID, bool) {
	payload, _ := e.Payload.(*air.ReferenceExprPayload)
	if e.Kind != air.ExprMutRef || payload == nil || payload.Mode != air.AddressablePlace {
		return 0, false
	}
	x := e.Target
	for x != nil && (x.Kind == air.ExprGetField || x.Kind == air.ExprTupleElem || x.Kind == air.ExprDeref) {
		x = x.Target
	}
	local, ok := localOf(x)
	if !ok || !b.pointer(local) || b.m.boxes(local) {
		return 0, false
	}
	return local, true
}

// in reports whether the access, what is done to the part of root at path,
// is in the way of the read.
func (r inPlaceRead) in(b *borrowCheck, root air.LocalID, path, what string) bool {
	if r.movesOnly && what != "moved" {
		return false
	}
	for _, pointer := range r.via {
		if root == pointer || b.copiesPointer(root, pointer) {
			// Through the pointer, or a copy of it: what it points at
			// changes where it is.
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
		// What a statement in a block does itself: an assignment, a
		// field set.
		eachStmtIn(operand, func(st *air.Stmt) {
			found = append(found, b.within.byStmt[st]...)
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
		// Worked out apart from readInPlace: every binding the value may
		// be read from, through parts, unwrappings and branches, and
		// through the operands of a call whose result may borrow.
		types := b.m.a.types
		if len(b.m.moves[operand]) > 0 || b.m.takesPart(operand) || types.holdsFunction(operand.Type) || lentByHandle(operand) {
			return inPlaceRead{}
		}
		read := inPlaceRead{found: loans{}}
		pointer := b.carrier(operand.Type)
		switch {
		case pointer:
			read.movesOnly = lendsSlot(operand, b)
			if through, ok := lendsThrough(operand, b); ok {
				read.via = append(read.via, through)
			}
		case !b.m.movable(operand.Type) && !b.m.implicit(operand.Type):
			return inPlaceRead{}
		}
		// Exempt from changes through a pointer only as the operand is
		// written: the pointer named itself, `&p.*`, or `&p.field`
		// (above). A borrow or a view a call makes through it is not.
		local, isName := localOf(reborrowed(operand))
		isName = isName && types.isPointer(b.localType(local)) || len(read.via) > 0
		for key, pos := range b.mayReadFrom(operand) {
			switch {
			case key.called || key.copies && b.m.copied[key.name]:
			case isName && key.alias && !b.m.boxes(key.root):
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

// mayReadFrom returns the loans of every binding the value of e may be read
// from in place, for verifyOperands, worked out apart from readRoots: a
// binding it names and what that binding holds loans of, through parts,
// unwrappings, wrappers, a borrow's place and the values of branches, and
// through each operand of a call whose result may carry a borrow. A value
// anything else makes is new.
func (b *borrowCheck) mayReadFrom(e *air.Expr) loans {
	found := loans{}
	// path is the fields selected below e, as a loan's path has them.
	var walk func(e *air.Expr, path string)
	walk = func(e *air.Expr, path string) {
		if e == nil {
			return
		}
		if local, ok := localOf(e); ok {
			for key, pos := range b.held[local] {
				key.path += path
				found[key] = pos
			}
			// A pointer's value is a copy of it.
			found[loan{root: local, path: path, alias: b.pointer(local) && !b.m.boxes(local)}] = b.pos
			return
		}
		if e.Kind == air.ExprLoadGlobal {
			if g, ok := mutableGlobalUnder(b.m.a.program, e); ok {
				found[loan{root: b.globalRoot(g), path: path}] = b.pos
			}
			return
		}
		if eachResult(e, func(blk *air.Block) { walk(blk.Result, path) }, func(*air.Expr) {}) {
			return
		}
		switch {
		case callKind(e) || e.Kind == air.ExprMaybeMap || e.Kind == air.ExprMaybeAndThen || e.Kind == air.ExprResultMap || e.Kind == air.ExprResultAndThen || e.Kind == air.ExprResultMapErr:
			if !b.carrier(e.Type) || b.m.a.types.holdsFunction(e.Type) {
				// A result that holds no borrow is the callee's own.
				return
			}
			eachChild(e, func(child *air.Expr) {
				if b.carrier(child.Type) || child.Kind == air.ExprMutRef {
					walk(child, "")
				}
			}, func(*air.Block) {})
		case e.Kind == air.ExprGetField || e.Kind == air.ExprTupleElem:
			if payload, _ := e.Payload.(*air.FieldExprPayload); payload != nil {
				walk(e.Target, "."+strconv.Itoa(payload.Field)+path)
			} else {
				walk(e.Target, "")
			}
		case e.Kind == air.ExprDeref || e.Kind == air.ExprMutRef:
			walk(e.Target, path)
		case partOf(e.Kind) || wraps(e.Kind):
			// Which element, or which value, is not known: the whole of
			// what it lies in.
			walk(e.Target, "")
			if unwraps(e.Kind) || wraps(e.Kind) {
				for i := range e.Args {
					walk(&e.Args[i], "")
				}
			}
		}
	}
	walk(e, "")
	return found
}
