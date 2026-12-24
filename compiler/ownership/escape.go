package ownership

import "github.com/akonwi/ard/compiler/air"

// escape says how far a value travels from the call that received or
// created it.
type escape uint8

const (
	// stays means the value is only used during the call.
	stays escape = iota
	// assumed means the value is handed to a callee the analysis cannot see
	// into: a function value, a trait method, or Go code.
	assumed
	// stored means the value is put somewhere that outlives the call.
	stored
)

// escapes records, for every function, how far each parameter's value
// travels. It is the least fixed point of the per-function flow below.
type escapes struct {
	program *air.Program
	params  [][]escape
}

// flowDest is where the value of an expression goes.
type flowDest struct {
	local   air.LocalID
	toLocal bool
	sink    escape
}

type closureSite struct {
	direct escape
	into   []air.LocalID
}

type flowEdge struct{ from, to air.LocalID }

// fnFlow is a flow-insensitive analysis of one function body. Values are
// tracked through local bindings, wrappers, and block results; a value read
// out of a field or returned by a call is treated as a new value.
type fnFlow struct {
	escapes *escapes
	fn      *air.Function
	locals  []escape
	edges   []flowEdge
	sites   map[*air.Expr]*closureSite
	order   []*air.Expr
}

func computeEscapes(program *air.Program) *escapes {
	result := &escapes{program: program, params: make([][]escape, len(program.Functions))}
	for i := range program.Functions {
		result.params[i] = make([]escape, len(program.Functions[i].Signature.Params))
	}
	for changed := true; changed; {
		changed = false
		for i := range program.Functions {
			flow := result.analyze(&program.Functions[i])
			for j := range result.params[i] {
				if j < len(flow.locals) && flow.locals[j] > result.params[i][j] {
					result.params[i][j] = flow.locals[j]
					changed = true
				}
			}
		}
	}
	return result
}

// analyze solves one function against the current parameter summaries.
func (s *escapes) analyze(fn *air.Function) *fnFlow {
	flow := &fnFlow{escapes: s, fn: fn, locals: make([]escape, len(fn.Locals)), sites: map[*air.Expr]*closureSite{}}
	// A function's result leaves the call.
	flow.block(&fn.Body, flowDest{sink: stored})
	for changed := true; changed; {
		changed = false
		for _, edge := range flow.edges {
			if flow.raise(edge.from, flow.state(edge.to)) {
				changed = true
			}
		}
		for _, expr := range flow.order {
			state := flow.siteState(expr)
			payload, _ := expr.Payload.(*air.CallExprPayload)
			if payload == nil {
				continue
			}
			// Whatever a closure captures travels as far as the closure.
			for _, captured := range payload.CaptureLocals {
				if flow.raise(captured, state) {
					changed = true
				}
			}
		}
	}
	return flow
}

func (f *fnFlow) state(local air.LocalID) escape {
	if local < 0 || int(local) >= len(f.locals) {
		return stays
	}
	return f.locals[local]
}

func (f *fnFlow) raise(local air.LocalID, to escape) bool {
	if local < 0 || int(local) >= len(f.locals) || f.locals[local] >= to {
		return false
	}
	f.locals[local] = to
	return true
}

// siteState reports how far the closure created by expr travels.
func (f *fnFlow) siteState(expr *air.Expr) escape {
	site := f.sites[expr]
	if site == nil {
		return stays
	}
	state := site.direct
	for _, local := range site.into {
		if s := f.state(local); s > state {
			state = s
		}
	}
	return state
}

func (f *fnFlow) deliver(local air.LocalID, dst flowDest) {
	if dst.toLocal {
		f.edges = append(f.edges, flowEdge{from: local, to: dst.local})
		return
	}
	f.raise(local, dst.sink)
}

func (f *fnFlow) block(b *air.Block, dst flowDest) {
	none := flowDest{}
	for i := range b.Stmts {
		st := &b.Stmts[i]
		switch st.Kind {
		case air.StmtLet, air.StmtAssign:
			f.value(st.Value, flowDest{local: st.Local, toLocal: true})
		case air.StmtAssignGlobal, air.StmtSetField, air.StmtSetPointee, air.StmtSetForeignField, air.StmtSetForeignValue:
			f.value(st.Target, none)
			f.value(st.Value, flowDest{sink: stored})
		default:
			f.value(st.Value, none)
		}
		f.value(st.Expr, none)
		f.value(st.Condition, none)
		if st.Kind != air.StmtAssignGlobal && st.Kind != air.StmtSetField && st.Kind != air.StmtSetPointee &&
			st.Kind != air.StmtSetForeignField && st.Kind != air.StmtSetForeignValue {
			f.value(st.Target, none)
		}
		f.block(&st.Body, none)
	}
	f.value(b.Result, dst)
}

func (f *fnFlow) value(e *air.Expr, dst flowDest) {
	if e == nil {
		return
	}
	none := flowDest{}
	discard := func(child *air.Expr) { f.value(child, none) }
	switch {
	case e.Kind == air.ExprLoadLocal:
		if local, ok := localOf(e); ok {
			f.deliver(local, dst)
		}
		return
	case e.Kind == air.ExprMakeClosure:
		site := f.sites[e]
		if site == nil {
			site = &closureSite{}
			f.sites[e] = site
			f.order = append(f.order, e)
		}
		if dst.toLocal {
			site.into = append(site.into, dst.local)
		} else if dst.sink > site.direct {
			site.direct = dst.sink
		}
		return
	case wraps(e.Kind):
		eachChild(e, func(child *air.Expr) { f.value(child, dst) }, func(b *air.Block) { f.block(b, none) })
		return
	case stores(e.Kind):
		f.value(e.Target, none)
		kept := flowDest{sink: stored}
		for i := range e.Args {
			f.value(&e.Args[i], kept)
		}
		switch p := e.Payload.(type) {
		case *air.AggregateExprPayload:
			if p != nil {
				for i := range p.Entries {
					f.value(&p.Entries[i].Key, kept)
					f.value(&p.Entries[i].Value, kept)
				}
				for i := range p.Fields {
					f.value(&p.Fields[i].Value, kept)
				}
			}
		case *air.ForeignExprPayload:
			if p != nil {
				for i := range p.Fields {
					f.value(&p.Fields[i].Value, kept)
				}
			}
		}
		return
	case e.Kind == air.ExprAsyncStart:
		f.value(e.Target, flowDest{sink: stored})
		for i := range e.Args {
			f.value(&e.Args[i], flowDest{sink: stored})
		}
		return
	case e.Kind == air.ExprCall:
		f.call(e)
		return
	case e.Kind == air.ExprCallClosure, e.Kind == air.ExprCallTrait,
		e.Kind == air.ExprForeignCall, e.Kind == air.ExprForeignMethodCall:
		f.value(e.Target, none)
		for i := range e.Args {
			f.value(&e.Args[i], flowDest{sink: assumed})
		}
		return
	}
	if eachResult(e, func(b *air.Block) { f.block(b, dst) }, discard) {
		return
	}
	eachChild(e, discard, func(b *air.Block) { f.block(b, none) })
}

// call sends each argument as far as the callee's matching parameter goes.
func (f *fnFlow) call(e *air.Expr) {
	f.value(e.Target, flowDest{})
	payload, _ := e.Payload.(*air.CallExprPayload)
	var summary []escape
	known := false
	if payload != nil && payload.Function >= 0 && int(payload.Function) < len(f.escapes.params) {
		summary = f.escapes.params[payload.Function]
		known = true
	}
	offset := len(e.Args) - len(summary)
	for i := range e.Args {
		dst := flowDest{sink: assumed}
		if known && offset >= 0 {
			dst = flowDest{}
			if i >= offset {
				dst.sink = summary[i-offset]
			}
		}
		f.value(&e.Args[i], dst)
	}
}
