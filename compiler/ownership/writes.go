package ownership

import (
	"strconv"
	"strings"

	"github.com/akonwi/ard/compiler/air"
)

// A call given a pointer that can be written through may change what it
// points at, and a name that reads part of that in place must then copy it
// or be refused. Most functions change only some fields of what they are
// given: a method that counts a hit changes the count, not the rows a name
// reads. writes says, for each pointer parameter of each function, which
// first-level fields the function may write through it, directly or
// through the functions it gives it to, so that a call changes only those.

// fieldWrites is what a function may write through one of its pointer
// parameters: every field (all), or the fields listed.
type fieldWrites struct {
	all    bool
	fields map[int]bool
}

// none reports whether nothing is written.
func (w *fieldWrites) none() bool {
	return w == nil || !w.all && len(w.fields) == 0
}

// add makes w cover other too, and reports whether that changed w.
func (w *fieldWrites) add(other *fieldWrites) bool {
	if other.none() || w.all {
		return false
	}
	if other.all {
		w.all = true
		return true
	}
	changed := false
	for f := range other.fields {
		if !w.fields[f] {
			w.fields[f] = true
			changed = true
		}
	}
	return changed
}

// paths lists the paths the writes cover, each a first-level field; the
// empty path when every field is written.
func (w *fieldWrites) paths() []string {
	if w.none() {
		return nil
	}
	if w.all {
		return []string{""}
	}
	out := make([]string, 0, len(w.fields))
	for f := range w.fields {
		out = append(out, "."+strconv.Itoa(f))
	}
	return out
}

// field returns the writes of the part of a pointer's target at path: the
// first-level field path names, or every field for the whole.
func field(path string) *fieldWrites {
	if path == "" {
		return &fieldWrites{all: true}
	}
	first := strings.TrimPrefix(path, ".")
	if i := strings.IndexByte(first, '.'); i >= 0 {
		first = first[:i]
	}
	n, err := strconv.Atoi(first)
	if err != nil {
		return &fieldWrites{all: true}
	}
	return &fieldWrites{fields: map[int]bool{n: true}}
}

// callWrites returns what a call may write through its argument i, which
// is a pointer: nil when it only reads through it. A call of a function
// value or a trait method, or into C, may write anything.
func (a *analysis) callWrites(e *air.Expr, i int) *fieldWrites {
	payload, _ := e.Payload.(*air.CallExprPayload)
	if e.Kind != air.ExprCall || payload == nil {
		return &fieldWrites{all: true}
	}
	a.summarizeWrites()
	if params := a.paramWrites[payload.Function]; i < len(params) {
		return params[i]
	}
	return &fieldWrites{all: true}
}

// writeEdge is a pointer parameter a function gives to another function.
type writeEdge struct {
	param  int
	callee air.FunctionID
	arg    int
}

// summarizeWrites works out, once for the program, what each function may
// write through each of its pointer parameters: the fields it assigns,
// changes in place or lends for writing through it, and what the
// functions it gives the pointer to may write through it. A pointer that
// is copied anywhere else, kept, captured, returned, wrapped, or given to
// a function value, a trait method or C, may be written through anywhere,
// so the function may write every field.
func (a *analysis) summarizeWrites() {
	if a.paramWrites != nil {
		return
	}
	a.paramWrites = map[air.FunctionID][]*fieldWrites{}
	edges := map[air.FunctionID][]writeEdge{}
	for i := range a.program.Functions {
		fn := &a.program.Functions[i]
		id := air.FunctionID(i)
		params := make([]*fieldWrites, len(fn.Signature.Params))
		for p, param := range fn.Signature.Params {
			params[p] = &fieldWrites{fields: map[int]bool{}}
			if !a.types.isPointer(param.Type) || param.ReadOnly {
				continue
			}
			direct, calls := a.scanWrites(fn, air.LocalID(p))
			params[p].add(direct)
			for _, call := range calls {
				edges[id] = append(edges[id], writeEdge{param: p, callee: call.callee, arg: call.arg})
			}
		}
		a.paramWrites[id] = params
	}
	for changed := true; changed; {
		changed = false
		for id, list := range edges {
			for _, edge := range list {
				callee := a.paramWrites[edge.callee]
				if edge.arg >= len(callee) {
					changed = a.paramWrites[id][edge.param].add(&fieldWrites{all: true}) || changed
					continue
				}
				changed = a.paramWrites[id][edge.param].add(callee[edge.arg]) || changed
			}
		}
	}
}

// scanWrites returns what fn writes through the pointer parameter p
// itself, and the calls to known functions it gives p to.
func (a *analysis) scanWrites(fn *air.Function, p air.LocalID) (*fieldWrites, []writeEdge) {
	writes := &fieldWrites{fields: map[int]bool{}}
	var calls []writeEdge
	through := func(e *air.Expr, extra int) {
		root, path, ok := via(e)
		if !ok || root != p {
			return
		}
		if path == "" && extra >= 0 {
			path = "." + strconv.Itoa(extra)
		}
		writes.add(field(path))
	}
	// Every place p is read is one of these: the base of a field, an
	// element or a dereference, which reads or changes through it; an
	// argument of a call of a known function; or the target of a
	// statement that sets a field or the whole of what it points at.
	accounted := map[*air.Expr]bool{}
	eachStmt(&fn.Body, func(st *air.Stmt) {
		switch st.Kind {
		case air.StmtSetField:
			through(st.Target, st.Field)
		case air.StmtSetPointee:
			through(st.Target, -1)
		case air.StmtAssign:
			if st.Local == p {
				// p points elsewhere afterwards; what is written then is
				// not the caller's, but is counted as if it were.
				writes.all = true
			}
		}
		if (st.Kind == air.StmtSetField || st.Kind == air.StmtSetPointee) && isLocal(st.Target, p) {
			accounted[st.Target] = true
		}
	})
	escapes := false
	eachExpr(&fn.Body, func(e *air.Expr) {
		switch {
		case changesInPlace(e.Kind):
			through(e.Target, -1)
		case e.Kind == air.ExprMutRef:
			payload, _ := e.Payload.(*air.ReferenceExprPayload)
			if payload != nil && payload.Mode == air.AddressablePlace && !payload.ReadOnly {
				through(holderOf(e.Target), -1)
			}
		case e.Kind == air.ExprMakeClosure:
			if payload, _ := e.Payload.(*air.CallExprPayload); payload != nil {
				for _, captured := range payload.CaptureLocals {
					escapes = escapes || captured == p
				}
			}
		}
		if isLocal(e.Target, p) && flowOf(e.Kind) == flowOwn && e.Kind != air.ExprCallClosure {
			accounted[e.Target] = true
		}
		if payload, _ := e.Payload.(*air.CallExprPayload); e.Kind == air.ExprCall && payload != nil {
			for j := range e.Args {
				if isLocal(&e.Args[j], p) {
					accounted[&e.Args[j]] = true
					calls = append(calls, writeEdge{callee: payload.Function, arg: j})
				}
			}
		}
	})
	eachExpr(&fn.Body, func(e *air.Expr) {
		if isLocal(e, p) && !accounted[e] {
			escapes = true
		}
	})
	if escapes {
		writes.all = true
	}
	return writes, calls
}

// isLocal reports whether e reads the binding local.
func isLocal(e *air.Expr, local air.LocalID) bool {
	read, ok := localOf(e)
	return ok && read == local
}
