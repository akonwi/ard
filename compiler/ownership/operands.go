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
	// does, and so where every copy of it by assignment does: a change
	// through any of them leaves the place where it is. Every other loan,
	// including one of a pointer a call's result was made through, is of
	// what the value reads.
	var self air.LocalID
	exempt := false
	if local, ok := localOf(reborrowed(operand)); ok && pointerName(operand, b) {
		self, exempt = b.pointerRoot(local), true
	} else if len(read.via) > 0 {
		self, exempt = b.pointerRoot(read.via[0]), true
	}
	read.via = nil
	if exempt {
		read.via = b.copiesOf(self)
	}
	for key, pos := range from {
		if key.called || key.copies && b.m.copied[key.name] {
			// A name that copies its value where it is bound reads its
			// own copy.
			continue
		}
		if exempt && key.alias && !b.m.boxes(key.root) && b.pointerRoot(key.root) == self {
			// A copy of the same pointer: what is read through it is read
			// from what the pointer points at, and is in found.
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

// reborrowedPointer is reborrowed for a value a binding is given.
func reborrowedPointer(e *air.Expr) *air.Expr {
	if e == nil {
		return nil
	}
	return reborrowed(e)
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

// pointerRoot returns the pointer binding local is a copy of by
// assignment: when every value it is ever given (pointerDefs) is a pointer
// binding, or `&x.*` of one, that is a copy of the same pointer, that
// pointer; local itself otherwise. A pointer a call returns, even of the
// pointer's own type, as `kid0(p)` returns `&mut p.kids[0]`, is not a copy
// of the pointer it was given: it may point into what that pointer reaches.
// Nor is a binding given such a value on any path, or one given values
// from outside the function's text.
func (b *borrowCheck) pointerRoot(local air.LocalID) air.LocalID {
	if root, ok := b.pointerRoots[local]; ok {
		return root
	}
	// A binding defined in terms of itself is its own until shown a copy.
	b.pointerRoots[local] = local
	root := local
	if defs, known := b.pointerDefs(local); known && len(defs) > 0 {
		first := true
		for _, def := range defs {
			from, ok := localOf(reborrowedPointer(def))
			if !ok || !b.pointer(from) || b.m.boxes(from) || from == local {
				root = local
				break
			}
			r := b.pointerRoot(from)
			if !first && r != root {
				root = local
				break
			}
			root, first = r, false
		}
	}
	b.pointerRoots[local] = root
	return root
}

// pointerDefs is knownDefs for a pointer binding: a borrow of what it
// points at, `&mut k.*` or `&mut k.items`, does not reach its slot, and
// gives it no value the function's text does not show. One a closure may
// assign is not known.
func (b *borrowCheck) pointerDefs(local air.LocalID) ([]*air.Expr, bool) {
	if b.m.addressed[local] && slotAddressed(&b.m.fn.Body, local, b.m.a.types) {
		return nil, false
	}
	if _, borrowed := b.m.borrowed[local]; borrowed || int(local) < len(b.m.fn.Signature.Params) || b.m.slotCaptured[local] {
		return nil, false
	}
	return b.m.defs[local], true
}

// slotAddressed reports whether body takes a writable pointer to local's
// own slot, or a part of it, not through the pointer it holds.
func slotAddressed(body *air.Block, local air.LocalID, types *typeFacts) bool {
	slot := false
	eachExpr(body, func(e *air.Expr) {
		if slot || e.Kind != air.ExprMutRef || e.Target == nil {
			return
		}
		if payload, _ := e.Payload.(*air.ReferenceExprPayload); payload != nil && (payload.Mode != air.AddressablePlace || payload.ReadOnly) {
			return
		}
		for x := e.Target; x != nil; x = x.Target {
			if l, ok := localOf(x); ok {
				slot = l == local
				return
			}
			if x.Kind == air.ExprDeref || x.Target != nil && types.isPointer(x.Target.Type) {
				return
			}
		}
	})
	return slot
}

// copiesOf returns the pointer bindings whose pointerRoot is root.
func (b *borrowCheck) copiesOf(root air.LocalID) []air.LocalID {
	var out []air.LocalID
	for i := range b.m.fn.Locals {
		local := air.LocalID(i)
		if b.pointer(local) && !b.m.boxes(local) && b.pointerRoot(local) == root {
			out = append(out, local)
		}
	}
	return out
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
		if root == pointer {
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
				if into := b.pointsInto(operand, a.root); into != "" {
					help = into + ": " + help
				}
			}
			b.report(fmt.Sprintf("%s is %s while an earlier operand still reads it in place", b.subject(a.root), a.what), help, air.SourcePos{}, "")
			return
		}
	}
}

// pointsInto explains, for a message, why the pointer the operand is read
// through and the one written through, writer, are not taken for one
// pointer when one holds a loan of the other: the name was given something
// other than the other pointer and its copies, and may point into what it
// points at. It is empty otherwise.
func (b *borrowCheck) pointsInto(operand *air.Expr, writer air.LocalID) string {
	local, ok := localOf(reborrowed(operand))
	if !ok || !b.pointer(local) {
		if local, ok = lendsThrough(operand, b); !ok {
			return ""
		}
	}
	if !b.pointer(writer) || b.pointerRoot(local) == b.pointerRoot(writer) {
		return ""
	}
	carries := func(holder, of air.LocalID) bool {
		for key := range b.held[holder] {
			if key.alias && b.pointerRoot(key.root) == b.pointerRoot(of) {
				return true
			}
		}
		return false
	}
	say := func(name, of air.LocalID) string {
		return fmt.Sprintf("`%s` is given a value other than `%s` or a copy of it, and may point into what `%s` points at", b.name(name), b.name(of), b.name(of))
	}
	switch {
	case carries(local, writer):
		return say(local, writer)
	case carries(writer, local):
		return say(writer, local)
	}
	return ""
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
		// written, `p`, `&p.*` or `&p.field` (above), and only from
		// changes through that pointer and the bindings given nothing but
		// copies of it, as the function's text shows (sameCopies). A
		// borrow or a view a call makes through it is not exempt, nor is
		// a binding given one.
		var copies map[air.LocalID]bool
		if local, isName := localOf(reborrowed(operand)); isName && types.isPointer(b.localType(local)) {
			copies = sameCopies(b.m, local)
		} else if len(read.via) > 0 {
			copies = sameCopies(b.m, read.via[0])
		}
		read.via = nil
		for local := range copies {
			read.via = append(read.via, local)
		}
		for key, pos := range b.mayReadFrom(operand) {
			switch {
			case key.called || key.copies && b.m.copied[key.name]:
			case copies[key.root] && key.alias:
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

// sameCopies returns, for verifyOperands, the pointer bindings that hold
// the same pointer as local, worked out apart from pointerRoot: from the
// values the function's text gives each binding (mover.defs), a binding
// is the same pointer as another when every value it is given is that
// binding, or `&x.*` of it, or a binding the same as it. A parameter, a
// capture, a binding a closure may assign, or one whose own slot a
// writable pointer is taken to may be given anything, and is the same as
// itself alone.
func sameCopies(m *mover, local air.LocalID) map[air.LocalID]bool {
	opaque := func(l air.LocalID) bool {
		_, borrowed := m.borrowed[l]
		return borrowed || int(l) < len(m.fn.Signature.Params) || m.slotCaptured[l] || slotAddressed(&m.fn.Body, l, m.a.types)
	}
	isPointer := func(l air.LocalID) bool {
		return l >= 0 && int(l) < len(m.fn.Locals) && m.a.types.isPointer(m.fn.Locals[l].Type)
	}
	// sources[l] are the bindings the values l is given are read from, when
	// each is one.
	sources := map[air.LocalID][]air.LocalID{}
	for i := range m.fn.Locals {
		l := air.LocalID(i)
		if !isPointer(l) || m.boxes(l) || opaque(l) || len(m.defs[l]) == 0 {
			continue
		}
		var from []air.LocalID
		for _, def := range m.defs[l] {
			x := def
			if x != nil && x.Kind == air.ExprMutRef && x.Target != nil {
				if x.Target.Kind == air.ExprDeref {
					x = x.Target.Target
				} else if p, _ := x.Payload.(*air.ReferenceExprPayload); p != nil && p.Mode == air.ExistingReference {
					x = x.Target
				}
			}
			source, ok := localOf(x)
			if !ok || !isPointer(source) || m.boxes(source) || source == l {
				from = nil
				break
			}
			from = append(from, source)
		}
		if len(from) > 0 {
			sources[l] = from
		}
	}
	// base[l] is the binding l is the same pointer as: its sources' when
	// they all have one, l's own otherwise, worked out until nothing
	// changes.
	base := map[air.LocalID]air.LocalID{}
	baseOf := func(l air.LocalID) air.LocalID {
		if r, ok := base[l]; ok {
			return r
		}
		return l
	}
	for changed, rounds := true, 0; changed && rounds <= len(m.fn.Locals); rounds++ {
		changed = false
		for l, from := range sources {
			r := baseOf(from[0])
			for _, source := range from[1:] {
				if baseOf(source) != r {
					r = l
					break
				}
			}
			if r != baseOf(l) {
				base[l], changed = r, true
			}
		}
	}
	same := map[air.LocalID]bool{}
	if m.boxes(local) {
		return same
	}
	root := baseOf(local)
	for i := range m.fn.Locals {
		l := air.LocalID(i)
		if isPointer(l) && !m.boxes(l) && baseOf(l) == root {
			same[l] = true
		}
	}
	return same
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
