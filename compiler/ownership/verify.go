package ownership

import (
	"fmt"
	"os"

	"github.com/akonwi/ard/compiler/air"
)

// VerifyPlans has Check report an internal error where a plan disagrees
// with itself: a binding it makes an owner, which the lowering frees, is
// given a value that is not its own to free; a borrow carries no loan of a
// binding it may be of, or a loan of a kind its holder's type cannot have.
// An inconsistent plan is never lowered: the checks run in every build, and
// ARD_VERIFY_OWNERSHIP=off turns them off only to measure what they cost.
var VerifyPlans = os.Getenv("ARD_VERIFY_OWNERSHIP") != "off"

// verifyOwners checks that every value a binding that owns what it holds is
// given is one it may free: new, taken from where it was, or copied, at the
// place it is given, or the binding copies every value it is given
// (Copied).
func (m *mover) verifyOwners(plan *FunctionPlan) {
	if len(Errors(m.c.diagnostics)) > 0 {
		// A program with errors is not built.
		return
	}
	eachStmt(&m.fn.Body, func(st *air.Stmt) {
		if st.Kind != air.StmtLet && st.Kind != air.StmtAssign || st.Take || st.Value == nil {
			return
		}
		if !plan.Owners[st.Local] || plan.Copied[st.Local] || m.ownable(st.Value) {
			return
		}
		m.disowned(st.Local, st.Value, st.Pos)
	})
	// A name that reads its value in place, as a part of what another value
	// holds, needs that value to outlive it: a binding's or a module
	// binding's, or what a pointer points at. A part of a value nothing
	// keeps, which is freed when its statement is done, must be taken or
	// copied (ofTemporary). Found by walking the place apart, through views,
	// unwrappings, `or`s and blocks, not by asking ofTemporary.
	for i := range m.fn.Locals {
		local := air.LocalID(i)
		if plan.Owners[local] || plan.Copied[local] || !m.shared[local] || !isSourceBinding(m.fn, local) {
			continue
		}
		if !m.movable(m.fn.Locals[i].Type) && !m.implicit(m.fn.Locals[i].Type) {
			continue
		}
		for _, def := range m.defs[local] {
			if def != nil && !storageNamed(def) {
				m.internal(fmt.Sprintf("`%s` reads in place a part of a value nothing keeps (expression kind %d)", m.localName(local), def.Kind), m.fn.Pos)
			}
		}
	}
	// A temporary is freed when its statement is done.
	for e := range m.temporaries {
		if !m.ownable(e) {
			m.internal(fmt.Sprintf("a temporary is a value something else owns (expression kind %d)", e.Kind), m.fn.Pos)
		}
	}
	// The cell a binding bound to `&` or `&mut` of a value is made for
	// (Boxes) is freed with that value in it, so the value is the cell's
	// own: one a binding may own, and not a temporary or made of one,
	// which its statement frees.
	for local := range plan.Boxes {
		for _, def := range m.defs[local] {
			if def == nil || def.Kind != air.ExprMutRef || def.Target == nil {
				continue
			}
			if !m.ownable(def.Target) {
				m.internal(fmt.Sprintf("the cell `%s` points at is freed with a value it does not own (expression kind %d)", m.localName(local), def.Target.Kind), m.fn.Pos)
			}
			eachSource(def.Target, func(source *air.Expr) {
				if m.temporaries[source] {
					m.internal(fmt.Sprintf("the cell `%s` points at is freed with a temporary in it (expression kind %d)", m.localName(local), source.Kind), m.fn.Pos)
				}
			})
		}
	}
	// A pointer lent for writing to a value nothing keeps points at where
	// the statement keeps the value, so that what is written through it
	// is what the statement frees.
	for e := range m.lent {
		payload, _ := e.Payload.(*air.ReferenceExprPayload)
		if payload == nil || payload.ReadOnly || m.toC[e] || e.Target == nil || !m.movable(e.Target.Type) && !m.implicit(e.Target.Type) {
			continue
		}
		if !m.temporaries[e.Target] {
			m.internal(fmt.Sprintf("a pointer lent for writing is to a value the statement does not free (expression kind %d)", e.Target.Kind), m.fn.Pos)
		}
	}
	// A name a pattern binds owns the part it names when the match owns
	// what it looks at.
	eachExpr(&m.fn.Body, func(e *air.Expr) {
		switch payload := e.Payload.(type) {
		case *air.MatchExprPayload:
			if payload == nil {
				return
			}
			for i := range payload.Arms {
				for _, binding := range payload.Arms[i].Bindings {
					subject := matchSubject(e, payload, binding.Var)
					if plan.Owners[binding.Local] && !plan.Copied[binding.Local] && subject != nil && !m.matched[subject] && !m.ownable(subject) {
						m.disowned(binding.Local, subject, m.fn.Pos)
					}
				}
			}
		case *air.MaybeMatchExprPayload:
			if payload != nil && payload.SomeLocal >= 0 && plan.Owners[payload.SomeLocal] && !plan.Copied[payload.SomeLocal] && !m.matched[e.Target] && !m.ownable(e.Target) {
				m.disowned(payload.SomeLocal, e.Target, m.fn.Pos)
			}
		}
	})
}

func (m *mover) disowned(local air.LocalID, value *air.Expr, pos air.SourcePos) {
	m.internal(fmt.Sprintf("`%s` owns what it holds and is given a value it does not own (expression kind %d)", m.localName(local), value.Kind), pos)
}

// internal reports a plan that disagrees with itself as an error of the
// compiler's, in the function it is in.
func (m *mover) internal(what string, pos air.SourcePos) {
	if pos.Line == 0 {
		pos = m.fn.Pos
	}
	m.c.add(Diagnostic{
		File: m.a.sourceFile(m.module), Pos: pos, Function: m.fn.Name,
		Message:  fmt.Sprintf("internal error: the ownership plan of `%s` disagrees with itself: %s", m.fn.Name, what),
		Help:     "this is a bug in the compiler; please report it with this program",
		Internal: true,
	})
}

// ownable reports whether the value of e is one a binding may own: it owns
// nothing, it is new, or it is taken or copied from where it was.
func (m *mover) ownable(e *air.Expr) bool {
	if e == nil || !m.movable(e.Type) && !m.implicit(e.Type) {
		return true
	}
	if m.copies[e] || len(m.moves[e]) > 0 || m.emptied[e] {
		return true
	}
	if adapts(e.Kind) {
		// What `map` hands out is new, or carries part of what it takes.
		// fresh, all: the verifier's "is it the program's to free".
		return m.fresh(e) || m.ownable(e.Target)
	}
	if empty(e) || e.Kind == air.ExprDiscardingFunctionCoercion || storageOf(e.Kind) == storedStatic {
		// A Maybe with nothing in it, a new function value around
		// another, and a value that lasts as long as the program: a named
		// function, which keeps nothing to free, or embedded text, whose
		// bytes are the program's, as a literal's are, and which freeing
		// leaves alone.
		return true
	}
	if flowOf(e.Kind) == flowOwn {
		// fresh, all: the verifier's "is it the program's to free".
		return m.fresh(e) || m.madeHere(e) || constant(e)
	}
	// A value handed on is ownable when every value it may be is: asked of
	// each source, not of fresh, which is what is being checked.
	switch flowOf(e.Kind) {
	case flowWraps, flowUnwraps:
		switch {
		case e.Target != nil:
			return m.ownable(e.Target)
		case len(e.Args) == 1:
			return m.ownable(&e.Args[0])
		}
		return true
	case flowFallsBack:
		return m.ownable(e.Target) && (len(e.Args) == 0 || m.ownable(&e.Args[0]))
	case flowResults:
		all := true
		eachResultBlock(e, func(blk *air.Block) { all = all && m.ownable(blk.Result) })
		return all
	}
	return false
}

// storageNamed reports whether every value the place e may be read from
// lies in a binding, a module binding or behind a pointer: e taken apart
// through elements, entries, fields and tuple parts, the list a view is of,
// unwrappings, `or`s and the results of blocks.
func storageNamed(e *air.Expr) bool {
	named := true
	var walk func(x *air.Expr)
	walk = func(x *air.Expr) {
		eachSource(x, func(source *air.Expr) {
			if !named || empty(source) || constant(source) {
				return
			}
			switch storageOf(source.Kind) {
			case storedNamed, storedStatic, storedNone:
				return
			case storedPart:
				if source.Target != nil {
					walk(source.Target)
					return
				}
			case storedBorrow, storedNew, storedDepends, storedHandedOn:
				// New, lent, a call's, or a pointer: not storage a name
				// may read in place.
			}
			named = false
		})
	}
	walk(e)
	return named
}
