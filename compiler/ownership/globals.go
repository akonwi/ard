package ownership

import (
	"sort"

	"github.com/akonwi/ard/compiler/air"
)

// A `mut` module binding owns what it holds, and assigning it frees the
// value it replaces. A name that reads part of one in place, a loop over
// one, or a borrow of one, would read freed memory once it is assigned or
// changed, and any call may do that: the function called, or one it calls,
// may assign it. The borrow check gives each such binding a loan root of
// its own, past the function's locals, and takes a call as a change to
// every module binding the function called may change.

// globalRoot returns the loan root that stands for the module binding g.
func (b *borrowCheck) globalRoot(g air.GlobalID) air.LocalID {
	return air.LocalID(len(b.m.fn.Locals) + int(g))
}

// rootOf resolves e to the loan root it names: a binding of the
// function, or a `mut` module binding. A module binding that is never
// assigned is never freed, and is no root.
func (b *borrowCheck) rootOf(e *air.Expr) (air.LocalID, bool) {
	if local, ok := localOf(e); ok {
		return local, true
	}
	if e == nil || e.Kind != air.ExprLoadGlobal {
		return 0, false
	}
	payload, _ := e.Payload.(*air.GlobalExprPayload)
	if payload == nil || int(payload.Global) >= len(b.m.a.program.Globals) || !b.m.a.program.Globals[payload.Global].Mutable {
		return 0, false
	}
	return b.globalRoot(payload.Global), true
}

// place is place for a root that is a binding or a `mut` module binding,
// so that a module binding is lent, read in place and changed by the same
// rules as a binding.
func (b *borrowCheck) place(e *air.Expr) (air.LocalID, string, bool) {
	return placeFrom(e, b.rootOf)
}

// via is via for a root that is a binding or a `mut` module binding.
func (b *borrowCheck) via(e *air.Expr) (air.LocalID, string, bool) {
	return viaFrom(e, b.rootOf)
}

// rootGlobal returns the module binding a loan root stands for.
func (b *borrowCheck) rootGlobal(root air.LocalID) (air.GlobalID, bool) {
	i := int(root) - len(b.m.fn.Locals)
	if i < 0 || i >= len(b.m.a.program.Globals) {
		return 0, false
	}
	return air.GlobalID(i), true
}

// changedByCall checks a call as a change to each module binding it may
// change.
func (b *borrowCheck) changedByCall(e *air.Expr) {
	for _, g := range b.callChanges(e) {
		b.used(b.globalRoot(g), "", false, "changed by the call")
	}
}

// callChanges is analysis.callChanges for a call in this function, where
// a function value a name holds may be known: a call of a name bound only
// to closures and functions written here changes what they change.
func (b *borrowCheck) callChanges(e *air.Expr) []air.GlobalID {
	if e.Kind != air.ExprCallClosure {
		return b.m.a.callChanges(e)
	}
	local, ok := localOf(e.Target)
	if !ok || b.m.borrowed[local] != "" {
		return b.m.a.callChanges(e)
	}
	defs := b.m.defs[local]
	if len(defs) == 0 {
		return b.m.a.callChanges(e)
	}
	var functions []air.FunctionID
	for _, def := range defs {
		if def == nil || def.Kind != air.ExprMakeClosure && def.Kind != air.ExprFunctionRef {
			return b.m.a.callChanges(e)
		}
		payload, _ := def.Payload.(*air.CallExprPayload)
		if payload == nil {
			return b.m.a.callChanges(e)
		}
		functions = append(functions, payload.Function)
	}
	b.m.a.summarizeGlobals()
	set := map[air.GlobalID]bool{}
	for _, f := range functions {
		for g := range b.m.a.globalChanges[f] {
			set[g] = true
		}
	}
	out := make([]air.GlobalID, 0, len(set))
	for g := range set {
		out = append(out, g)
	}
	sort.Slice(out, func(i, j int) bool { return out[i] < out[j] })
	return out
}

// callChanges lists the `mut` module bindings a call may change: those the
// function called may change, or, for a call of a function value or a
// trait method, which may run any function, those any function changes.
// A call into C may call back any function the program exports.
func (a *analysis) callChanges(e *air.Expr) []air.GlobalID {
	a.summarizeGlobals()
	if len(a.anyChanges) == 0 {
		return nil
	}
	var set map[air.GlobalID]bool
	switch e.Kind {
	case air.ExprCall:
		payload, _ := e.Payload.(*air.CallExprPayload)
		if payload == nil {
			set = a.anyChanges
			break
		}
		set = a.globalChanges[payload.Function]
	case air.ExprCallClosure, air.ExprCallTrait:
		set = a.anyChanges
	case air.ExprForeignCall, air.ExprForeignMethodCall:
		set = a.exportChanges
	}
	var out []air.GlobalID
	for g := range set {
		out = append(out, g)
	}
	return out
}

// summarizeGlobals works out, once for the program, the module bindings
// each function may change: those it assigns, changes in place or lends for
// writing, and those the functions it calls may change. A function that
// calls a function value or a trait method may change any of them, and one
// that calls into C what the functions C may call back may change.
func (a *analysis) summarizeGlobals() {
	if a.globalChanges != nil {
		return
	}
	a.globalChanges = map[air.FunctionID]map[air.GlobalID]bool{}
	a.anyChanges = map[air.GlobalID]bool{}
	calls := map[air.FunctionID][]air.FunctionID{}
	indirect := map[air.FunctionID]bool{}
	var exports []air.FunctionID
	for i := range a.program.Functions {
		if a.program.Functions[i].Export != nil {
			exports = append(exports, air.FunctionID(i))
		}
	}
	for i := range a.program.Functions {
		fn := &a.program.Functions[i]
		id := air.FunctionID(i)
		direct := map[air.GlobalID]bool{}
		mark := func(target *air.Expr) {
			if g, ok := mutableGlobalUnder(a.program, target); ok {
				direct[g] = true
			}
		}
		eachStmt(&fn.Body, func(st *air.Stmt) {
			switch st.Kind {
			case air.StmtAssignGlobal:
				direct[st.Global] = true
			case air.StmtSetField, air.StmtSetPointee:
				mark(st.Target)
			}
		})
		eachExpr(&fn.Body, func(e *air.Expr) {
			switch {
			case changesInPlace(e.Kind):
				mark(e.Target)
			case e.Kind == air.ExprMutRef:
				if payload, _ := e.Payload.(*air.ReferenceExprPayload); payload != nil && !payload.ReadOnly {
					mark(e.Target)
				}
			case e.Kind == air.ExprCall:
				if payload, _ := e.Payload.(*air.CallExprPayload); payload != nil {
					calls[id] = append(calls[id], payload.Function)
				}
			case e.Kind == air.ExprCallClosure, e.Kind == air.ExprCallTrait:
				indirect[id] = true
			case e.Kind == air.ExprForeignCall, e.Kind == air.ExprForeignMethodCall:
				calls[id] = append(calls[id], exports...)
			}
		})
		a.globalChanges[id] = direct
		for g := range direct {
			a.anyChanges[g] = true
		}
	}
	for changed := true; changed; {
		changed = false
		for id, set := range a.globalChanges {
			grow := func(g air.GlobalID) {
				if !set[g] {
					set[g] = true
					changed = true
				}
			}
			if indirect[id] {
				for g := range a.anyChanges {
					grow(g)
				}
			}
			for _, callee := range calls[id] {
				for g := range a.globalChanges[callee] {
					grow(g)
				}
			}
		}
	}
	a.exportChanges = map[air.GlobalID]bool{}
	for _, id := range exports {
		for g := range a.globalChanges[id] {
			a.exportChanges[g] = true
		}
	}
}

// mutableGlobalUnder returns the `mut` module binding a place starts at,
// through fields, elements and what a pointer points at.
func mutableGlobalUnder(program *air.Program, e *air.Expr) (air.GlobalID, bool) {
	for e != nil && e.Target != nil && e.Kind != air.ExprLoadGlobal {
		switch e.Kind {
		case air.ExprGetField, air.ExprTupleElem, air.ExprListAt, air.ExprListAtChecked, air.ExprMapGet, air.ExprDeref:
			e = e.Target
		default:
			return 0, false
		}
	}
	if e == nil || e.Kind != air.ExprLoadGlobal {
		return 0, false
	}
	payload, _ := e.Payload.(*air.GlobalExprPayload)
	if payload == nil || int(payload.Global) >= len(program.Globals) || !program.Globals[payload.Global].Mutable {
		return 0, false
	}
	return payload.Global, true
}

// callReturns lists the `mut` module bindings the borrow a call returns may
// be of, each with whether it may be for writing. A module binding outlives
// every call, so a function may return a borrow of one; the borrow is
// then the caller's loan of it, and an assignment of the binding while it
// is in use is checked as one made while any loan of it is.
func (a *analysis) callReturns(e *air.Expr) map[air.GlobalID]bool {
	a.summarizeReturns()
	if len(a.anyReturns) == 0 {
		return nil
	}
	switch e.Kind {
	case air.ExprCall:
		if payload, _ := e.Payload.(*air.CallExprPayload); payload != nil {
			return a.globalReturns[payload.Function]
		}
	case air.ExprCallClosure, air.ExprCallTrait:
		return a.anyReturns
	}
	return nil
}

// summarizeReturns works out, once for the program, the module bindings a
// borrow each function returns may be of: those the function borrows, and
// those the borrows the functions it calls return may be of. Which of them
// reaches the result is not followed: a function that returns a borrow and
// borrows a module binding anywhere may return a borrow of it. A function
// that calls a function value or a trait method may return any.
func (a *analysis) summarizeReturns() {
	if a.globalReturns != nil {
		return
	}
	a.globalReturns = map[air.FunctionID]map[air.GlobalID]bool{}
	a.anyReturns = map[air.GlobalID]bool{}
	calls := map[air.FunctionID][]air.FunctionID{}
	indirect := map[air.FunctionID]bool{}
	for i := range a.program.Functions {
		fn := &a.program.Functions[i]
		if !a.types.holdsPointer(fn.Signature.Return) {
			continue
		}
		id := air.FunctionID(i)
		direct := map[air.GlobalID]bool{}
		eachExpr(&fn.Body, func(e *air.Expr) {
			switch e.Kind {
			case air.ExprMutRef:
				payload, _ := e.Payload.(*air.ReferenceExprPayload)
				if payload == nil || payload.Mode != air.AddressablePlace {
					return
				}
				if g, ok := mutableGlobalUnder(a.program, e.Target); ok {
					direct[g] = direct[g] || !payload.ReadOnly
				}
			case air.ExprCall:
				if payload, _ := e.Payload.(*air.CallExprPayload); payload != nil && a.types.holdsPointer(e.Type) {
					calls[id] = append(calls[id], payload.Function)
				}
			case air.ExprCallClosure, air.ExprCallTrait:
				if a.types.holdsPointer(e.Type) {
					indirect[id] = true
				}
			}
		})
		a.globalReturns[id] = direct
		for g, writes := range direct {
			a.anyReturns[g] = a.anyReturns[g] || writes
		}
	}
	for changed := true; changed; {
		changed = false
		for id, set := range a.globalReturns {
			grow := func(g air.GlobalID, writes bool) {
				if old, ok := set[g]; !ok || writes && !old {
					set[g] = old || writes
					changed = true
				}
			}
			if indirect[id] {
				for g, writes := range a.anyReturns {
					grow(g, writes)
				}
			}
			for _, callee := range calls[id] {
				for g, writes := range a.globalReturns[callee] {
					grow(g, writes)
				}
			}
			for g, writes := range set {
				if old, ok := a.anyReturns[g]; !ok || writes && !old {
					a.anyReturns[g] = old || writes
					changed = true
				}
			}
		}
	}
}

// callViews lists the arguments of a call the borrow it returns may be a
// view of: those given by value to a parameter whose storage the function
// may return a slice of.
func (a *analysis) callViews(e *air.Expr) []int {
	if e.Kind != air.ExprCall {
		return nil
	}
	payload, _ := e.Payload.(*air.CallExprPayload)
	if payload == nil {
		return nil
	}
	a.summarizeViews()
	return a.viewParams[payload.Function]
}

// summarizeViews works out, once for the program, the parameters given by
// value whose storage each function that returns a borrow may return a
// view of: a slice of the parameter, or of one passed on to a function
// that may return a view of it. Which slice reaches the result is not
// followed.
func (a *analysis) summarizeViews() {
	if a.viewParams != nil {
		return
	}
	a.viewParams = map[air.FunctionID][]int{}
	paramOf := func(fn *air.Function, e *air.Expr) (int, bool) {
		local, ok := localOf(placeRoot(e))
		if !ok || int(local) >= len(fn.Signature.Params) || a.types.isPointer(fn.Signature.Params[local].Type) {
			return 0, false
		}
		return int(local), true
	}
	for changed := true; changed; {
		changed = false
		for i := range a.program.Functions {
			fn := &a.program.Functions[i]
			// A type parameter of a generic one may be a view (see
			// typeFacts.mayHoldPointer).
			if !a.types.holdsPointer(fn.Signature.Return) && !a.types.holdsParam(fn.Signature.Return, map[air.TypeID]bool{}) {
				continue
			}
			id := air.FunctionID(i)
			has := map[int]bool{}
			for _, p := range a.viewParams[id] {
				has[p] = true
			}
			add := func(p int) {
				if !has[p] {
					has[p] = true
					a.viewParams[id] = append(a.viewParams[id], p)
					changed = true
				}
			}
			eachExpr(&fn.Body, func(e *air.Expr) {
				switch e.Kind {
				case air.ExprListSlice:
					if p, ok := paramOf(fn, e.Target); ok {
						add(p)
					}
				case air.ExprCall:
					payload, _ := e.Payload.(*air.CallExprPayload)
					if payload == nil {
						return
					}
					for _, j := range a.viewParams[payload.Function] {
						if j < len(e.Args) {
							if p, ok := paramOf(fn, &e.Args[j]); ok {
								add(p)
							}
						}
					}
				case air.ExprCallClosure, air.ExprCallTrait:
					// A function value or a trait method, whose body is not
					// known, may return a view of any list it is given.
					if !a.types.holdsPointer(e.Type) && !a.types.holdsParam(e.Type, map[air.TypeID]bool{}) {
						return
					}
					for j := range e.Args {
						t := e.Args[j].Type
						if !a.types.holds(t, air.TypeList) && !a.types.holds(t, air.TypeSlice) && !a.types.holdsParam(t, map[air.TypeID]bool{}) {
							continue
						}
						if p, ok := paramOf(fn, &e.Args[j]); ok {
							add(p)
						}
					}
				}
			})
		}
	}
}
