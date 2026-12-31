package ownership

import (
	"fmt"
	"sort"

	"github.com/akonwi/ard/compiler/air"
)

// Fibers share no memory (ADR 0095) but for one thing: a `mut` module
// binding, which every fiber reaches. Native fibers run in parallel and
// are preempted, so two that use one race, and without the collector an
// assignment frees what the other may be reading. No copy rule repairs
// that, so a use of one in code a started fiber may run is warned about,
// with how to share the value instead. The race is there with the
// collector too, so a program built with it gets the same warning, and
// only it: see FiberWarnings.

// fiberStart is where a fiber that may run a function starts: a call of
// `async::start`, or an export C may call from a thread of its own.
type fiberStart struct {
	module air.ModuleID
	pos    air.SourcePos
	// export names the function C may call, for an export.
	export string
}

// fiberReach returns where a fiber that may run fn starts, and whether one
// may. The fibers are those `async::start` makes, in the program or in a
// library it uses, and those an export runs on when C calls it from a
// thread C made. What a fiber may run is what its function calls: directly,
// any function value of the type it calls, and any implementation of the
// trait method it calls. The first fiber found that reaches fn is given.
func (a *analysis) fiberReach(fn air.FunctionID) (fiberStart, bool) {
	a.summarizeFibers()
	start, ok := a.fibers[fn]
	return start, ok
}

func (a *analysis) summarizeFibers() {
	if a.fibers != nil {
		return
	}
	a.fibers = map[air.FunctionID]fiberStart{}
	program := a.program
	// The functions a value of each function type may be, and the types a
	// function value may be called as that are not known: a value adapted
	// to another type is called as that type.
	values := map[air.TypeID][]air.FunctionID{}
	var every []air.FunctionID
	unknown := map[air.TypeID]bool{}
	record := func(typ air.TypeID, e *air.Expr) {
		payload, _ := e.Payload.(*air.CallExprPayload)
		if (e.Kind != air.ExprMakeClosure && e.Kind != air.ExprFunctionRef) || payload == nil {
			unknown[typ] = true
			return
		}
		values[typ] = append(values[typ], payload.Function)
		every = append(every, payload.Function)
	}
	for i := range program.Functions {
		eachExpr(&program.Functions[i].Body, func(e *air.Expr) {
			switch e.Kind {
			case air.ExprMakeClosure, air.ExprFunctionRef:
				record(e.Type, e)
			case air.ExprDiscardingFunctionCoercion:
				if e.Target != nil {
					record(e.Type, e.Target)
				}
			}
		})
	}
	calledAs := func(typ air.TypeID) []air.FunctionID {
		if unknown[typ] {
			return every
		}
		return values[typ]
	}
	follow := newFunctionValues(program)
	// valuesOf is the functions the function value e in function fn may
	// be: followed through names, parameters and captures (see
	// functionValues), or every function of its type when it cannot be.
	valuesOf := func(fn air.FunctionID, e *air.Expr) []air.FunctionID {
		if fns, ok := follow.resolve(fn, e); ok {
			return fns
		}
		return calledAs(e.Type)
	}
	type root struct {
		fn    air.FunctionID
		start fiberStart
	}
	var roots []root
	callees := make([][]air.FunctionID, len(program.Functions))
	for i := range program.Functions {
		fn := &program.Functions[i]
		id := air.FunctionID(i)
		if fn.Export != nil {
			roots = append(roots, root{fn: id, start: fiberStart{module: fn.Module, pos: fn.Pos, export: fn.Name}})
		}
		pos := fn.Pos
		visit := func(e *air.Expr) {
			switch e.Kind {
			case air.ExprCall:
				if payload, _ := e.Payload.(*air.CallExprPayload); payload != nil {
					callees[i] = append(callees[i], payload.Function)
				}
			case air.ExprCallClosure:
				if e.Target != nil {
					callees[i] = append(callees[i], valuesOf(id, e.Target)...)
				}
			case air.ExprCallTrait:
				if payload, _ := e.Payload.(*air.TraitExprPayload); payload != nil {
					for _, impl := range program.Impls {
						if impl.Trait == payload.Trait && payload.Method < len(impl.Methods) {
							callees[i] = append(callees[i], impl.Methods[payload.Method])
						}
					}
				}
			case air.ExprAsyncStart:
				if len(e.Args) == 0 {
					return
				}
				task := &e.Args[0]
				start := fiberStart{module: fn.Module, pos: pos}
				for _, f := range valuesOf(id, task) {
					roots = append(roots, root{fn: f, start: start})
				}
			}
		}
		eachStmt(&fn.Body, func(st *air.Stmt) {
			if st.Pos.Line > 0 {
				pos = st.Pos
			}
			for _, e := range []*air.Expr{st.Value, st.Expr, st.Target, st.Condition, st.Body.Result} {
				eachExprShallow(e, visit)
			}
		})
		pos = fn.Pos
		if fn.Body.ResultPos.Line > 0 {
			pos = fn.Body.ResultPos
		}
		eachExprShallow(fn.Body.Result, visit)
	}
	for _, r := range roots {
		queue := []air.FunctionID{r.fn}
		for len(queue) > 0 {
			id := queue[0]
			queue = queue[1:]
			if _, seen := a.fibers[id]; seen || int(id) < 0 || int(id) >= len(program.Functions) {
				continue
			}
			a.fibers[id] = r.start
			queue = append(queue, callees[id]...)
		}
	}
}

// eachExprShallow calls visit for e and the expressions nested in it, but
// not those in the blocks it holds, whose statements are visited apart.
func eachExprShallow(e *air.Expr, visit func(*air.Expr)) {
	if e == nil {
		return
	}
	visit(e)
	eachChild(e, func(child *air.Expr) { eachExprShallow(child, visit) }, func(b *air.Block) {
		eachExprShallow(b.Result, visit)
	})
}

// FiberWarnings returns the warnings Check gives about `mut` module
// bindings used in code a started fiber may run, and nothing else Check
// finds. It is for a native program built with the collector: the rest of
// the ownership rules do not apply to one, but two fibers that use a `mut`
// module binding race whichever memory model the program has. A fiber of
// such a program may also hold a borrow of one, and a use of it is warned
// about too (see fiberBorrows); without the collector capturing the borrow
// is refused. Only the reach of fibers and what holds such a borrow are
// computed, not the move and borrow checks.
func FiberWarnings(program *air.Program, options Options) []Diagnostic {
	include := options.Include
	if include == nil {
		include = includeOutsideStdLib
	}
	a := &analysis{program: program, include: include, root: options.Root}
	seen := map[Diagnostic]bool{}
	var found []Diagnostic
	add := func(d Diagnostic) {
		// A generic function is lowered once per specialization.
		if !seen[d] {
			seen[d] = true
			found = append(found, d)
		}
	}
	for i := range program.Functions {
		fn := &program.Functions[i]
		module := a.moduleByID(fn.Module)
		// The functions Check checks: a function without a position is
		// synthesized by the compiler.
		if module == nil || !a.include(*module) || fn.Pos.Line == 0 {
			continue
		}
		id := air.FunctionID(i)
		var borrows map[air.LocalID]map[air.GlobalID]bool
		if _, ok := a.fiberReach(id); ok {
			// Borrows are followed only in a program a fiber is started in.
			borrows = a.fiberBorrows(id)
		}
		a.warnFiberGlobals(id, fn, module, add, borrows)
	}
	sortDiagnostics(found)
	return found
}

// warnFiberGlobals warns about each use of a `mut` module binding in m's
// function when a started fiber may run it.
func (m *mover) warnFiberGlobals() {
	// Without the collector a fiber cannot hold a borrow at all, which is
	// an error of its own, so borrows of module bindings are not followed.
	m.a.warnFiberGlobals(m.a.functionID(m.fn), m.fn, m.module, m.c.add, nil)
}

// warnFiberGlobals gives add a warning for each use of a `mut` module
// binding in fn, a function of module whose id is id, when a started
// fiber may run it. borrows holds the bindings of fn that may hold a
// borrow of a `mut` module binding (see fiberBorrows): a use of a
// parameter or capture among them is a use of the module binding.
func (a *analysis) warnFiberGlobals(id air.FunctionID, fn *air.Function, module *air.Module, add func(Diagnostic), borrows map[air.LocalID]map[air.GlobalID]bool) {
	start, ok := a.fiberReach(id)
	if !ok {
		return
	}
	program := a.program
	where, related, note := "", air.SourcePos{}, ""
	switch {
	case start.export != "":
		where = fmt.Sprintf(" (C may call `%s`, which reaches it, from a thread of its own)", start.export)
	case start.module == fn.Module:
		related, note = start.pos, "a fiber that can reach this starts here"
	default:
		name := "another module"
		if module := a.moduleByID(start.module); module != nil {
			name = "`" + module.Path + "`"
		}
		where = fmt.Sprintf(" (a fiber started in %s reaches it)", name)
	}
	warn := func(g air.GlobalID, pos air.SourcePos, what string) {
		name := program.Globals[g].Name
		add(Diagnostic{
			File: a.sourceFile(module), Pos: pos, Function: fn.Name, Warning: true,
			Message: fmt.Sprintf("`%s` is a `mut` module binding, and code a fiber runs %s%s", name, what, where),
			Help: fmt.Sprintf("fibers run at once, and two that use a `mut` module binding race. Keep the value in a `sync::Mutex` held by a module binding that is not `mut`, as `let %s = sync::Mutex::new(..)` and `%s.use(fn(value: &mut ..) { .. })`; or pass each fiber the value it needs, or send it over a channel",
				name, name),
			Related: related, RelatedNote: note,
		})
	}
	pos := fn.Pos
	visit := func(e *air.Expr) {
		if e.Kind != air.ExprLoadGlobal {
			return
		}
		if payload, _ := e.Payload.(*air.GlobalExprPayload); payload != nil && int(payload.Global) < len(program.Globals) && program.Globals[payload.Global].Mutable {
			warn(payload.Global, pos, "reads it")
		}
	}
	if len(borrows) > 0 {
		// A borrow comes into the function as a parameter or a capture,
		// and a use of one of those is warned about. A binding the
		// function gives it to, or a borrow the function makes of the
		// module binding, which is a use of it by name, is not warned about
		// again.
		entries := map[air.LocalID]bool{}
		for i := range fn.Signature.Params {
			entries[air.LocalID(i)] = true
		}
		for _, capture := range fn.Captures {
			entries[capture.Local] = true
		}
		globals := visit
		visit = func(e *air.Expr) {
			local, ok := localOf(e)
			if !ok || !entries[local] || len(borrows[local]) == 0 {
				globals(e)
				return
			}
			name := "a borrow of it"
			if int(local) < len(fn.Locals) && fn.Locals[local].Name != "" {
				name = fmt.Sprintf("the borrow `%s`", fn.Locals[local].Name)
			}
			for _, g := range sortedGlobals(borrows[local]) {
				warn(g, pos, "reaches it through "+name)
			}
		}
	}
	eachStmt(&fn.Body, func(st *air.Stmt) {
		if st.Pos.Line > 0 {
			pos = st.Pos
		}
		if st.Kind == air.StmtAssignGlobal && int(st.Global) < len(program.Globals) {
			warn(st.Global, pos, "assigns it")
		}
		for _, e := range []*air.Expr{st.Value, st.Expr, st.Target, st.Condition, st.Body.Result} {
			eachExprShallow(e, visit)
		}
	})
	pos = fn.Pos
	if fn.Body.ResultPos.Line > 0 {
		// The function's last expression is where it is, not where the
		// function is declared.
		pos = fn.Body.ResultPos
	}
	eachExprShallow(fn.Body.Result, visit)
}

// fiberBorrows returns the bindings of the function id that may hold a
// borrow of a `mut` module binding, with the module bindings each may
// borrow. With the collector a fiber may hold such a borrow, and reaches the
// module binding through it as surely as by name.
//
// It is worked out from the program's text alone, with no move or borrow
// check, once for the program. A binding holds such a borrow when it is
// given `&G` or `&mut G` (or a field, element or slice of `G`, where `G` is
// a `mut` module binding), another binding that holds one, or a value made
// of one: a struct, tuple, list, map, Maybe, Result, union or trait value
// built from it, a part taken out of such a value, or what a block, `if`
// or `match` gives. A parameter holds one when a direct call of its
// function gives it one, and a closure's capture when the binding it
// captures holds one where the closure is made. Not followed: a borrow a
// call returns, one sent over a channel, one a closure called as a value or
// a trait method is given, and one bound by a pattern.
func (a *analysis) fiberBorrows(id air.FunctionID) map[air.LocalID]map[air.GlobalID]bool {
	a.summarizeFiberBorrows()
	return a.borrowsOf[id]
}

func (a *analysis) summarizeFiberBorrows() {
	if a.borrowsOf != nil {
		return
	}
	a.borrowsOf = map[air.FunctionID]map[air.LocalID]map[air.GlobalID]bool{}
	program := a.program
	changed := false
	// What one expression holds, reused: give copies it.
	scratch := map[air.GlobalID]bool{}
	give := func(fn air.FunctionID, local air.LocalID, globals map[air.GlobalID]bool) {
		if len(globals) == 0 {
			return
		}
		held := a.borrowsOf[fn]
		if held == nil {
			held = map[air.LocalID]map[air.GlobalID]bool{}
			a.borrowsOf[fn] = held
		}
		if held[local] == nil {
			held[local] = map[air.GlobalID]bool{}
		}
		for g := range globals {
			if !held[local][g] {
				held[local][g] = true
				changed = true
			}
		}
	}
	for first := true; first || changed; first = false {
		changed = false
		for i := range program.Functions {
			fn := &program.Functions[i]
			id := air.FunctionID(i)
			carries := func(e *air.Expr) map[air.GlobalID]bool {
				clear(scratch)
				a.borrowsIn(id, e, scratch)
				return scratch
			}
			eachStmt(&fn.Body, func(st *air.Stmt) {
				if (st.Kind == air.StmtLet || st.Kind == air.StmtAssign) && st.Value != nil {
					give(id, st.Local, carries(st.Value))
				}
			})
			eachExpr(&fn.Body, func(e *air.Expr) {
				payload, _ := e.Payload.(*air.CallExprPayload)
				if payload == nil {
					return
				}
				callee := a.functionByID(payload.Function)
				if callee == nil {
					return
				}
				switch e.Kind {
				case air.ExprCall:
					for j := range e.Args {
						if j < len(callee.Signature.Params) {
							give(payload.Function, air.LocalID(j), carries(&e.Args[j]))
						}
					}
				case air.ExprMakeClosure:
					for k, local := range payload.CaptureLocals {
						if k < len(callee.Captures) {
							give(payload.Function, callee.Captures[k].Local, a.borrowsOf[id][local])
						}
					}
				}
			})
		}
		if first && len(a.borrowsOf) == 0 {
			// No binding borrows a module binding: nothing to follow.
			return
		}
	}
}

// borrowsIn adds to out the `mut` module bindings the value of e, in the
// function fn, may hold a borrow of.
func (a *analysis) borrowsIn(fn air.FunctionID, e *air.Expr, out map[air.GlobalID]bool) {
	if e == nil {
		return
	}
	switch e.Kind {
	case air.ExprLoadLocal:
		local, _ := localOf(e)
		for g := range a.borrowsOf[fn][local] {
			out[g] = true
		}
		return
	case air.ExprMutRef, air.ExprListSlice:
		if payload, _ := e.Payload.(*air.ReferenceExprPayload); e.Kind == air.ExprMutRef && (payload == nil || payload.Mode != air.AddressablePlace) {
			// An existing borrow handed on, or a fresh value's storage.
			a.borrowsIn(fn, e.Target, out)
			return
		}
		// A borrow of a place: of the module binding it starts at, or of
		// what a borrow it starts at borrows.
		root := e.Target
		for root != nil && root.Target != nil && root.Kind != air.ExprLoadGlobal {
			switch root.Kind {
			case air.ExprGetField, air.ExprTupleElem, air.ExprListAt, air.ExprListAtChecked, air.ExprMapGet, air.ExprDeref:
				root = root.Target
				continue
			}
			break
		}
		if g, ok := mutableGlobalUnder(a.program, e.Target); ok {
			out[g] = true
		}
		if root != nil && root.Kind == air.ExprLoadLocal {
			a.borrowsIn(fn, root, out)
		}
		return
	}
	if !carriesBorrows(e.Kind) {
		return
	}
	eachChild(e, func(child *air.Expr) { a.borrowsIn(fn, child, out) }, func(b *air.Block) {
		a.borrowsIn(fn, b.Result, out)
	})
}

// carriesBorrows reports whether an expression of kind gives a value that
// holds what its operands hold: a value built of them, a part of one, or
// the value of a block.
func carriesBorrows(kind air.ExprKind) bool {
	switch kind {
	case air.ExprMakeStruct, air.ExprMakeTuple, air.ExprMakeList, air.ExprMakeFixedArray, air.ExprMakeMap,
		air.ExprMakeMaybeSome, air.ExprMakeMaybeNew, air.ExprMakeResultOk, air.ExprMakeResultErr,
		air.ExprUnionWrap, air.ExprTraitUpcast, air.ExprTraitRefProject, air.ExprToAny, air.ExprInterfaceConversion,
		air.ExprBlock, air.ExprUnsafeBlock, air.ExprIf, air.ExprMatch, air.ExprMatchMaybe,
		air.ExprGetField, air.ExprTupleElem, air.ExprListAt, air.ExprListAtChecked, air.ExprMapGet,
		air.ExprMaybeExpect, air.ExprMaybeOr, air.ExprResultExpect, air.ExprResultOr, air.ExprTryResult, air.ExprTryMaybe:
		return true
	}
	return false
}

func sortedGlobals(set map[air.GlobalID]bool) []air.GlobalID {
	out := make([]air.GlobalID, 0, len(set))
	for g := range set {
		out = append(out, g)
	}
	sort.Slice(out, func(i, j int) bool { return out[i] < out[j] })
	return out
}

// functionValues follows a function value back to the functions it may
// be: a closure or a named function written where it is used; a name bound
// only to such values; a parameter, through the arguments every call of
// its function gives it, when the function is only ever called directly;
// and a capture, through the name the closure captured where it is made.
// A value it cannot follow, from a field, a list, a call's result, a
// pattern, or a parameter of a function that is itself a value, a method
// or an export, is not known.
type functionValues struct {
	program *air.Program
	// sites holds, for each function, the direct calls of it, with the
	// function they are in.
	sites map[air.FunctionID][]callSite
	// made holds, for each closure, where it is made.
	made map[air.FunctionID][]callSite
	// indirect marks a function that may be called as a value, a trait
	// method, or from C: what its parameters are given is not known.
	indirect map[air.FunctionID]bool
	// bound holds, for each function, what each of its names is bound to.
	bound map[air.FunctionID]map[air.LocalID][]*air.Expr
}

type callSite struct {
	in   air.FunctionID
	expr *air.Expr
}

func newFunctionValues(program *air.Program) *functionValues {
	v := &functionValues{
		program:  program,
		sites:    map[air.FunctionID][]callSite{},
		made:     map[air.FunctionID][]callSite{},
		indirect: map[air.FunctionID]bool{},
		bound:    map[air.FunctionID]map[air.LocalID][]*air.Expr{},
	}
	for _, impl := range program.Impls {
		for _, m := range impl.Methods {
			v.indirect[m] = true
		}
	}
	for i := range program.Functions {
		fn := &program.Functions[i]
		id := air.FunctionID(i)
		if fn.Export != nil {
			v.indirect[id] = true
		}
		names := map[air.LocalID][]*air.Expr{}
		v.bound[id] = names
		eachStmt(&fn.Body, func(st *air.Stmt) {
			if (st.Kind == air.StmtLet || st.Kind == air.StmtAssign) && st.Value != nil {
				names[st.Local] = append(names[st.Local], st.Value)
			}
		})
		eachExpr(&fn.Body, func(e *air.Expr) {
			payload, _ := e.Payload.(*air.CallExprPayload)
			if payload == nil {
				return
			}
			switch e.Kind {
			case air.ExprCall:
				v.sites[payload.Function] = append(v.sites[payload.Function], callSite{in: id, expr: e})
			case air.ExprMakeClosure:
				v.made[payload.Function] = append(v.made[payload.Function], callSite{in: id, expr: e})
				v.indirect[payload.Function] = true
			case air.ExprFunctionRef:
				v.indirect[payload.Function] = true
			}
		})
	}
	return v
}

type namedLocal struct {
	fn    air.FunctionID
	local air.LocalID
}

// resolve returns the functions the value e in fn may be, and whether
// they are known.
func (v *functionValues) resolve(fn air.FunctionID, e *air.Expr) ([]air.FunctionID, bool) {
	seen := map[air.FunctionID]bool{}
	var out []air.FunctionID
	ok := v.walk(fn, e, map[namedLocal]bool{}, func(f air.FunctionID) {
		if !seen[f] {
			seen[f] = true
			out = append(out, f)
		}
	})
	return out, ok
}

func (v *functionValues) walk(fn air.FunctionID, e *air.Expr, visiting map[namedLocal]bool, found func(air.FunctionID)) bool {
	if e == nil {
		return false
	}
	switch e.Kind {
	case air.ExprMakeClosure, air.ExprFunctionRef:
		payload, _ := e.Payload.(*air.CallExprPayload)
		if payload == nil {
			return false
		}
		found(payload.Function)
		return true
	case air.ExprDiscardingFunctionCoercion:
		return v.walk(fn, e.Target, visiting, found)
	case air.ExprLoadLocal:
		local, _ := localOf(e)
		return v.walkLocal(fn, local, visiting, found)
	}
	return false
}

func (v *functionValues) walkLocal(fn air.FunctionID, local air.LocalID, visiting map[namedLocal]bool, found func(air.FunctionID)) bool {
	key := namedLocal{fn: fn, local: local}
	if visiting[key] {
		// Already being followed: what it may be is found there.
		return true
	}
	visiting[key] = true
	f := &v.program.Functions[fn]
	for k, capture := range f.Captures {
		if capture.Local != local {
			continue
		}
		if len(v.made[fn]) == 0 {
			return false
		}
		for _, site := range v.made[fn] {
			payload, _ := site.expr.Payload.(*air.CallExprPayload)
			if payload == nil || k >= len(payload.CaptureLocals) || !v.walkLocal(site.in, payload.CaptureLocals[k], visiting, found) {
				return false
			}
		}
		return true
	}
	if int(local) < len(f.Signature.Params) {
		if v.indirect[fn] {
			return false
		}
		for _, site := range v.sites[fn] {
			if int(local) >= len(site.expr.Args) || !v.walk(site.in, &site.expr.Args[local], visiting, found) {
				return false
			}
		}
		return true
	}
	values := v.bound[fn][local]
	if len(values) == 0 {
		return false
	}
	for _, value := range values {
		if !v.walk(fn, value, visiting, found) {
			return false
		}
	}
	return true
}
