package ownership

import (
	"fmt"

	"github.com/akonwi/ard/compiler/air"
)

// The verifier's side of the rules for a binding a closure assigns (a
// capture by slot): slotsKept in the closure, and assignedBy in the function
// that makes it. Both are checked here against what the closure's
// assignments are read from, found by walking the values assigned in the
// AIR, not from the loans the borrow check carries (held).

// skipSlotRules turns slotsKept and assignedBy off, for a test to show the
// verifier finds what they would refuse.
var skipSlotRules bool

// slotRoots is what a value a closure assigns to a capture by slot may be
// read from or borrow, in the terms of the function that assigns it.
type slotRoots struct {
	locals  map[air.LocalID]bool
	globals map[air.GlobalID]bool
}

// assignedRoots returns what the values fn and the closures it makes, to
// any depth, assign to its binding local may be read from or borrow: the
// bindings each value is read from in place or borrowed out of, through
// wrappers, results, calls whose result may be of an argument (tiedToResult)
// and the bindings of fn the value's own definitions are read from; what a
// closure it makes captures; and module bindings. A binding of a closure
// fn makes is given in fn's terms when the closure captured it from fn,
// and left out otherwise: the closure's own check judges it.
func (m *mover) assignedRoots(fn *air.Function, local air.LocalID, depth int) slotRoots {
	out := slotRoots{locals: map[air.LocalID]bool{}, globals: map[air.GlobalID]bool{}}
	if fn == nil || depth > 16 {
		return out
	}
	defs := map[air.LocalID][]*air.Expr{}
	eachStmt(&fn.Body, func(st *air.Stmt) {
		if st.Kind == air.StmtLet || st.Kind == air.StmtAssign {
			defs[st.Local] = append(defs[st.Local], st.Value)
		}
	})
	captured := map[air.LocalID]bool{}
	for _, c := range fn.Captures {
		captured[c.Local] = true
	}
	types := m.a.types
	seen := map[air.LocalID]bool{}
	var walk func(e *air.Expr)
	walk = func(e *air.Expr) {
		eachSource(e, func(src *air.Expr) {
			switch src.Kind {
			case air.ExprCall, air.ExprCallClosure, air.ExprCallTrait, air.ExprForeignCall, air.ExprForeignMethodCall:
				for i := range src.Args {
					if m.tiedToResult(src, i) {
						walk(&src.Args[i])
					}
				}
				if src.Kind != air.ExprCall && src.Target != nil {
					walk(src.Target)
				}
				return
			case air.ExprMaybeMap, air.ExprMaybeAndThen, air.ExprResultMap, air.ExprResultAndThen, air.ExprResultMapErr:
				walk(src.Target)
				for i := range src.Args {
					walk(&src.Args[i])
				}
				return
			case air.ExprMakeClosure:
				if payload, _ := src.Payload.(*air.CallExprPayload); payload != nil {
					for _, c := range payload.CaptureLocals {
						out.locals[c] = true
					}
				}
				return
			}
			if g, ok := globalIDUnder(src); ok {
				out.globals[g] = true
				return
			}
			x, ok := bindingUnder(src)
			if !ok || seen[x] {
				return
			}
			seen[x] = true
			out.locals[x] = true
			if int(x) < len(fn.Signature.Params) || captured[x] || int(x) >= len(fn.Locals) {
				return
			}
			if t := fn.Locals[x].Type; types.isPointer(t) || types.mayHoldPointer(t) || types.holdsFunction(t) {
				// A binding of fn's own that holds a borrow: what it is
				// given.
				for _, def := range defs[x] {
					walk(def)
				}
			}
		})
	}
	for _, def := range defs[local] {
		walk(def)
	}
	eachExpr(&fn.Body, func(e *air.Expr) {
		payload, _ := e.Payload.(*air.CallExprPayload)
		if e.Kind != air.ExprMakeClosure || payload == nil {
			return
		}
		child := m.a.functionByID(payload.Function)
		if child == nil {
			return
		}
		for i, c := range payload.CaptureLocals {
			if c != local || i >= len(child.Captures) || child.Captures[i].Mode != air.CaptureSlot {
				continue
			}
			inner := m.assignedRoots(child, child.Captures[i].Local, depth+1)
			for g := range inner.globals {
				out.globals[g] = true
			}
			for x := range inner.locals {
				for j, cc := range child.Captures {
					if cc.Local == x && j < len(payload.CaptureLocals) {
						out.locals[payload.CaptureLocals[j]] = true
					}
				}
			}
		}
	})
	return out
}

// verifySlotsKept checks slotsKept another way, in a closure: a binding
// of the enclosing function it assigns must not be given a borrow of a
// parameter, of a binding of the closure's own that holds no borrow, or of
// a `mut` module binding, unless the program is refused.
func (b *borrowCheck) verifySlotsKept() {
	fn := b.m.fn
	captured := map[air.LocalID]bool{}
	for _, c := range fn.Captures {
		captured[c.Local] = true
	}
	types := b.m.a.types
	for _, c := range fn.Captures {
		if c.Mode != air.CaptureSlot || !b.carrier(b.localType(c.Local)) {
			continue
		}
		roots := b.m.assignedRoots(fn, c.Local, 0)
		for x := range roots.locals {
			if x == c.Local || captured[x] || int(x) >= len(fn.Locals) {
				continue
			}
			if int(x) >= len(fn.Signature.Params) {
				if t := fn.Locals[x].Type; types.isPointer(t) || types.mayHoldPointer(t) || types.holdsFunction(t) {
					// What it holds is walked instead.
					continue
				}
			}
			b.unaccounted = append(b.unaccounted, unaccounted{
				what: fmt.Sprintf("`%s`, a binding of the enclosing function, may be given a borrow of `%s`, which does not outlive the closure, and the closure is not refused", b.name(c.Local), b.name(x)),
				pos:  fn.Pos,
			})
		}
		for g := range roots.globals {
			if b.m.a.program.Globals[g].Mutable {
				b.unaccounted = append(b.unaccounted, unaccounted{
					what: fmt.Sprintf("`%s`, a binding of the enclosing function, may be given a borrow of the module binding `%s`, and the closure is not refused", b.name(c.Local), b.m.a.program.Globals[g].Name),
					pos:  fn.Pos,
				})
			}
		}
	}
}

// slotNeed is a binding a closure made here may assign, and the bindings
// of this function, found by assignedRoots, it may then hold a borrow of.
type slotNeed struct {
	local air.LocalID
	roots []air.LocalID
}

// noteSlotNeeds records, for the closure e made here, what each binding
// it may assign may then borrow (assignedRoots, mapped to this function's
// bindings through what the closure captures).
func (b *borrowCheck) noteSlotNeeds(e *air.Expr) {
	payload, _ := e.Payload.(*air.CallExprPayload)
	if payload == nil {
		return
	}
	child := b.m.a.functionByID(payload.Function)
	if child == nil {
		return
	}
	for i, local := range payload.CaptureLocals {
		if i >= len(child.Captures) || child.Captures[i].Mode != air.CaptureSlot || !b.carrier(b.localType(local)) {
			continue
		}
		roots := b.m.assignedRoots(child, child.Captures[i].Local, 0)
		need := slotNeed{local: local}
		for x := range roots.locals {
			for j, c := range child.Captures {
				if c.Local == x && j < len(payload.CaptureLocals) && payload.CaptureLocals[j] != local {
					need.roots = append(need.roots, payload.CaptureLocals[j])
				}
			}
		}
		if len(need.roots) > 0 {
			b.slotNeeds = append(b.slotNeeds, need)
		}
	}
}

// verifySlotNeeds checks assignedBy another way, after a statement: a
// binding a closure made earlier may assign, still in use, carries a loan
// of each binding the closure may give it a borrow of.
func (b *borrowCheck) verifySlotNeeds(live localSet) {
	for _, need := range b.slotNeeds {
		if !live.has(need.local) {
			continue
		}
		for _, root := range need.roots {
			found := false
			for key := range b.held[need.local] {
				if key.root == root {
					found = true
					break
				}
			}
			if !found {
				b.unaccounted = append(b.unaccounted, unaccounted{
					what: fmt.Sprintf("`%s` may be given a borrow of `%s` by a closure made earlier, and carries no loan of it", b.name(need.local), b.name(root)),
					pos:  b.pos,
				})
				return
			}
		}
	}
}
