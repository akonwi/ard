package ownership

import (
	"fmt"

	"github.com/akonwi/ard/compiler/air"
)

// A statement does its work in an order: the operands of an expression are
// evaluated in turn, a call's arguments in the order they are written
// (eachOperand), and each expression does what it does once its operands
// are done. A binding moved, changed or lent for writing part way through
// a statement is in the way of every binding holding a loan of it that is
// used later in that statement, as it is of those used after it:
// `consume(move s) + total(r)` gives `s` up before `r`, a pointer to it, is
// read. So the borrow check judges an access made by an expression against
// what is in use once that expression is done (liveAt), worked out by the
// same walk as what is in use after each statement (liveExpr), and not
// against what is in use after the statement alone.
//
// A binding lent for writing to a call, `f(&mut xs, ..)`, is changed when
// the call runs, after its other operands: what they read is read before
// the change, so the lend is judged against what is in use once the call
// is done (pinLends).

// within is what the borrow check keeps of the order within a statement.
type within struct {
	// liveAt holds, for each expression, the bindings in use once it is
	// done: later in its statement, or after it.
	liveAt map[*air.Expr]localSet
	// pinned holds the operands whose access is made by the expression
	// around them, a `&mut` lend to a call, with what is in use once that
	// expression is done.
	pinned map[*air.Expr]bool
	// at is the expression being checked, nil between statements, and
	// live what is in use once it is done (liveAt).
	at   *air.Expr
	live localSet
	// returning is set in a catch block, whose statement is not done
	// after it: the function returns its value.
	returning bool
	// exit is what is in use as the function returns: what deferred work
	// mentions, and the bindings of the enclosing function a closure
	// assigns.
	exit localSet
	// accesses lists what each expression changes, moves or lends for
	// writing, for verifyWithin.
	accesses map[*air.Expr][]withinAccess
	// log lists every access other than a read, in the order the borrow
	// check comes to them, and spans the part of it made while each
	// expression, with its operands, was checked (operandsInUse).
	log   []loggedAccess
	spans map[*air.Expr][2]int
	// stmt is the statement being checked, and byStmt lists what each
	// statement does itself, apart from its expressions: an assignment,
	// a field set, a move of what a loop takes (verifyOperands).
	stmt   *air.Stmt
	byStmt map[*air.Stmt][]withinAccess
}

// withinAccess is an access an expression makes to the binding root, or to
// the part of it at path, other than a read.
type withinAccess struct {
	root air.LocalID
	path string
	how  access
	what string
}

// skipWithinRule has the borrow check judge every access against what is in
// use after its statement, for a test to show that verifyWithin finds what
// the order within a statement refuses.
var skipWithinRule bool

func newWithin() *within {
	return &within{liveAt: map[*air.Expr]localSet{}, pinned: map[*air.Expr]bool{}, accesses: map[*air.Expr][]withinAccess{}, spans: map[*air.Expr][2]int{}, byStmt: map[*air.Stmt][]withinAccess{}}
}

// noteLiveAt records out, what is in use once e is done.
func (b *borrowCheck) noteLiveAt(e *air.Expr, out localSet) {
	if b.within.pinned[e] {
		return
	}
	if known, ok := b.within.liveAt[e]; ok {
		// A loop body is walked until nothing changes.
		known.union(out)
		return
	}
	b.within.liveAt[e] = out.clone()
}

// pinLends records, for each operand of the call e that lends a binding
// for writing in place, what is in use once the call is done: the call
// changes the binding when it runs.
func (b *borrowCheck) pinLends(e *air.Expr, out localSet) {
	switch e.Kind {
	case air.ExprCall, air.ExprCallClosure, air.ExprCallTrait, air.ExprForeignCall, air.ExprForeignMethodCall:
	default:
		return
	}
	pin := func(operand *air.Expr) {
		if !lendsForWriting(operand) {
			return
		}
		if known, ok := b.within.liveAt[operand]; ok && b.within.pinned[operand] {
			known.union(out)
			return
		}
		b.within.liveAt[operand] = out.clone()
		b.within.pinned[operand] = true
	}
	if e.Target != nil {
		pin(e.Target)
	}
	for i := range e.Args {
		pin(&e.Args[i])
	}
}

// lendsForWriting reports whether e is `&mut` of a place.
func lendsForWriting(e *air.Expr) bool {
	payload, _ := e.Payload.(*air.ReferenceExprPayload)
	return e.Kind == air.ExprMutRef && payload != nil && payload.Mode == air.AddressablePlace && !payload.ReadOnly
}

// enter starts checking e: what it changes, moves or lends for writing is
// judged against what is in use once it is done as well as after its
// statement (conflict), and what it moves is moved there. A read is judged
// against what is in use after the statement alone: what reads a binding
// a loan for writing is held of is done with the value before the holder
// is used again, unless it is a name, which its statement binds. It
// returns what leave restores when e is done.
func (b *borrowCheck) enter(e *air.Expr) withinMark {
	mark := withinMark{at: b.within.at, live: b.within.live}
	b.within.at = e
	if skipWithinRule {
		return mark
	}
	if known, ok := b.within.liveAt[e]; ok {
		b.within.live = known
	}
	for _, local := range b.m.moves[e] {
		b.used(local, "", false, "moved")
	}
	if take, ok := b.m.partsTaken[e]; ok {
		// Only what borrows the part, what holds it or what is in it is
		// in the way: a name for another field still has it.
		b.used(take.local, take.path, false, "moved")
	}
	return mark
}

// withinMark is what enter saves.
type withinMark struct {
	at   *air.Expr
	live localSet
}

// restore ends what enter started.
func (b *borrowCheck) restore(mark withinMark) {
	b.within.at, b.within.live = mark.at, mark.live
}

// inUse reports whether local is in use where an access is judged: after
// the statement, or, for an access other than a read, once the expression
// that makes it is done.
func (b *borrowCheck) inUse(local air.LocalID, reads bool) bool {
	if reads || b.within.live == nil {
		return b.live.has(local)
	}
	return b.within.live.has(local) || !b.within.returning && b.live.has(local)
}

// noteAccess records an access other than a read that the expression being
// checked makes, for verifyWithin.
func (b *borrowCheck) noteAccess(root air.LocalID, path string, how access, what string) {
	if b.within.at == nil {
		if st := b.within.stmt; st != nil {
			b.within.byStmt[st] = append(b.within.byStmt[st], withinAccess{root: root, path: path, how: how, what: what})
		}
		return
	}
	b.within.accesses[b.within.at] = append(b.within.accesses[b.within.at], withinAccess{root: root, path: path, how: how, what: what})
}

// verifyWithin checks the statement st another way: it goes through the
// statement in the order it runs, from its first operand on, and keeps
// what each expression moved or changed; each use of a binding that holds
// a loan of one of those, made after it, must be one the loan allows, or
// the binding must copy its value where it is bound instead (Copied). A
// use that is neither is reported as an error of the compiler's.
func (b *borrowCheck) verifyWithin(st *air.Stmt) {
	bound := map[air.LocalID]bool{}
	if st.Kind == air.StmtLet || st.Kind == air.StmtAssign {
		bound[st.Local] = true
	}
	b.verifyOrder([]*air.Expr{st.Value, st.Expr, st.Target, st.Condition}, bound)
	b.verifyOperands([]*air.Expr{st.Value, st.Expr, st.Target, st.Condition}, st)
}

// verifyOrder is verifyWithin for the expressions of a statement, or the
// result of a block, evaluated in turn, with the bindings the statement
// binds.
func (b *borrowCheck) verifyOrder(exprs []*air.Expr, bound map[air.LocalID]bool) {
	for _, e := range exprs {
		eachExprIn(e, func(x *air.Expr) {
			for _, local := range patternNames(x) {
				bound[local] = true
			}
			if _, _, names, ok := selectArms(x); ok {
				for _, local := range names {
					bound[local] = true
				}
			}
			if payload, _ := x.Payload.(*air.TryExprPayload); payload != nil && payload.CatchLocal >= 0 {
				bound[payload.CatchLocal] = true
			}
		})
		eachStmtIn(e, func(inner *air.Stmt) {
			bound[inner.Local] = true
			bound[inner.ValueLocal] = true
		})
	}
	check := func(done []withinAccess, holder air.LocalID) {
		if bound[holder] {
			return
		}
		for _, a := range done {
			for key := range b.held[holder] {
				if key.root != a.root || key.called || !overlap(key.path, a.path) {
					continue
				}
				switch verdictOf(b.kindOf(holder, key), a.how) {
				case refused:
					b.unaccounted = append(b.unaccounted, unaccounted{
						what: fmt.Sprintf("`%s` is used after `%s` is %s earlier in the statement, which the borrow check let through", b.name(holder), b.name(a.root), a.what),
						pos:  b.pos,
					})
					return
				case copiesInstead:
					if !b.m.copied[key.name] {
						b.unaccounted = append(b.unaccounted, unaccounted{
							what: fmt.Sprintf("`%s` reads in place what is %s earlier in the statement, and does not copy it", b.name(key.name), a.what),
							pos:  b.pos,
						})
						return
					}
				}
			}
		}
	}
	// what each expression does once its operands are done, and when: a
	// lend for writing to a call is made when the call runs.
	var walk func(e *air.Expr, done []withinAccess) []withinAccess
	var walkBlock func(blk *air.Block, done []withinAccess) []withinAccess
	walkBlock = func(blk *air.Block, done []withinAccess) []withinAccess {
		for i := range blk.Stmts {
			inner := &blk.Stmts[i]
			for _, e := range []*air.Expr{inner.Value, inner.Expr, inner.Target, inner.Condition} {
				done = walk(e, done)
			}
			done = walkBlock(&inner.Body, done)
		}
		return walk(blk.Result, done)
	}
	walk = func(e *air.Expr, done []withinAccess) []withinAccess {
		if e == nil {
			return done
		}
		if before, bodies, _, ok := selectArms(e); ok {
			for _, child := range before {
				done = walk(child, done)
			}
			all := done
			for _, blk := range bodies {
				all = append(all, walkBlock(blk, done[:len(done):len(done)])[len(done):]...)
			}
			return all
		}
		var branches []*air.Block
		var before []*air.Expr
		if eachResult(e, func(blk *air.Block) { branches = append(branches, blk) }, func(child *air.Expr) { before = append(before, child) }) {
			for _, child := range before {
				done = walk(child, done)
			}
			// The branches are alternatives: what one does is not done
			// before another.
			all := done
			_, returns := e.Payload.(*air.TryExprPayload)
			for _, blk := range branches {
				branch := walkBlock(blk, done[:len(done):len(done)])
				if !returns {
					// A catch block's value is returned: nothing in the
					// statement runs after it.
					all = append(all, branch[len(done):]...)
				}
			}
			return all
		}
		var lends []withinAccess
		eachOperand(e, func(child *air.Expr) {
			done = walk(child, done)
			if lendsForWriting(child) {
				// Made when the call runs.
				n := len(b.within.accesses[child])
				lends = append(lends, b.within.accesses[child]...)
				done = done[:len(done)-n]
			}
		}, func(blk *air.Block) { done = walkBlock(blk, done) })
		if local, ok := localOf(e); ok {
			check(done, local)
		}
		if payload, _ := e.Payload.(*air.CallExprPayload); payload != nil && e.Kind == air.ExprMakeClosure {
			for _, captured := range payload.CaptureLocals {
				check(done, captured)
			}
		}
		done = append(done, lends...)
		for _, local := range b.m.moves[e] {
			done = append(done, withinAccess{root: local, how: accessChange, what: "moved"})
		}
		return append(done, b.within.accesses[e]...)
	}
	var done []withinAccess
	for _, e := range exprs {
		done = walk(e, done)
	}
}
