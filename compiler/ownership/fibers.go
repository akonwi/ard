package ownership

import (
	"fmt"

	"github.com/akonwi/ard/compiler/air"
)

// Fibers share no memory (ADR 0095) but for one thing: a `mut` module
// binding, which every fiber reaches. Native fibers run in parallel and
// are preempted, so two that use one race, and without the collector an
// assignment frees what the other may be reading. No copy rule repairs
// that, so a use of one in code a started fiber may run is warned about,
// with how to share the value instead.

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
					callees[i] = append(callees[i], calledAs(e.Target.Type)...)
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
				if payload, _ := task.Payload.(*air.CallExprPayload); payload != nil && (task.Kind == air.ExprMakeClosure || task.Kind == air.ExprFunctionRef) {
					roots = append(roots, root{fn: payload.Function, start: start})
					return
				}
				for _, f := range calledAs(task.Type) {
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

// warnFiberGlobals warns about each use of a `mut` module binding in m's
// function when a started fiber may run it.
func (m *mover) warnFiberGlobals() {
	start, ok := m.a.fiberReach(m.a.functionID(m.fn))
	if !ok {
		return
	}
	program := m.a.program
	where, related, note := "", air.SourcePos{}, ""
	switch {
	case start.export != "":
		where = fmt.Sprintf(" (C may call `%s`, which reaches it, from a thread of its own)", start.export)
	case start.module == m.fn.Module:
		related, note = start.pos, "a fiber that can reach this starts here"
	default:
		name := "another module"
		if module := m.a.moduleByID(start.module); module != nil {
			name = "`" + module.Path + "`"
		}
		where = fmt.Sprintf(" (a fiber started in %s reaches it)", name)
	}
	warn := func(g air.GlobalID, pos air.SourcePos, what string) {
		name := program.Globals[g].Name
		m.c.add(Diagnostic{
			File: m.a.sourceFile(m.module), Pos: pos, Function: m.fn.Name, Warning: true,
			Message: fmt.Sprintf("`%s` is a `mut` module binding, and code a fiber runs %s it%s", name, what, where),
			Help: fmt.Sprintf("fibers run at once, and two that use a `mut` module binding race. Keep the value in a `sync::Mutex` held by a module binding that is not `mut`, as `let %s = sync::Mutex::new(..)` and `%s.use(fn(value: &mut ..) { .. })`; or pass each fiber the value it needs, or send it over a channel",
				name, name),
			Related: related, RelatedNote: note,
		})
	}
	pos := m.fn.Pos
	visit := func(e *air.Expr) {
		if e.Kind != air.ExprLoadGlobal {
			return
		}
		if payload, _ := e.Payload.(*air.GlobalExprPayload); payload != nil && int(payload.Global) < len(program.Globals) && program.Globals[payload.Global].Mutable {
			warn(payload.Global, pos, "reads")
		}
	}
	eachStmt(&m.fn.Body, func(st *air.Stmt) {
		if st.Pos.Line > 0 {
			pos = st.Pos
		}
		if st.Kind == air.StmtAssignGlobal && int(st.Global) < len(program.Globals) {
			warn(st.Global, pos, "assigns")
		}
		for _, e := range []*air.Expr{st.Value, st.Expr, st.Target, st.Condition, st.Body.Result} {
			eachExprShallow(e, visit)
		}
	})
	pos = m.fn.Pos
	eachExprShallow(m.fn.Body.Result, visit)
}
