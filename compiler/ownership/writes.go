package ownership

import (
	"fmt"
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
				params := a.program.Functions[edge.callee].Signature.Params
				if edge.arg < len(params) && !a.types.isPointer(params[edge.arg].Type) {
					// The pointer is given as a value of another type, such
					// as a type parameter: what is done with it is not known.
					changed = a.paramWrites[id][edge.param].add(&fieldWrites{all: true}) || changed
					continue
				}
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
//
// Every read of p is a write of everything p reaches unless it is
// recognised as one of: a read of a value that holds no pointer and no
// function, made through fields, elements, map entries, slices, tuple
// parts, dereferences and the wrappers, unwrappings and results a value
// passes through; a change, an assignment or a borrow for writing of such
// a place, which writes the first-level field the place lies in, or the
// whole when it lies in no field; or p itself given to a known function,
// which writes what that function does. writeUseOf decides, for every
// kind of expression, what it does with the operand p is read through,
// and scanStmtUse for every kind of statement.
func (a *analysis) scanWrites(fn *air.Function, p air.LocalID) (*fieldWrites, []writeEdge) {
	writes := &fieldWrites{fields: map[int]bool{}}
	var calls []writeEdge
	parent := map[*air.Expr]*air.Expr{}
	resultOf := map[*air.Expr]*air.Expr{}
	slot := map[*air.Expr]*air.Stmt{}
	var occurrences []*air.Expr
	var visit func(e *air.Expr)
	var visitBlock func(b *air.Block)
	visit = func(e *air.Expr) {
		if isLocal(e, p) {
			occurrences = append(occurrences, e)
		}
		if e.Kind == air.ExprMakeClosure {
			if payload, _ := e.Payload.(*air.CallExprPayload); payload != nil {
				for _, captured := range payload.CaptureLocals {
					if captured == p {
						// A closure that captures p may write through it
						// wherever it is called.
						writes.all = true
					}
				}
			}
		}
		if writeUseOf(e.Kind) == usePass {
			eachResultBlock(e, func(blk *air.Block) {
				if blk.Result != nil {
					resultOf[blk.Result] = e
				}
			})
		}
		eachChild(e, func(child *air.Expr) {
			parent[child] = e
			visit(child)
		}, visitBlock)
	}
	visitBlock = func(b *air.Block) {
		for i := range b.Stmts {
			st := &b.Stmts[i]
			if st.Kind == air.StmtAssign && st.Local == p {
				// p points elsewhere afterwards; what is written then is
				// not the caller's, but is counted as if it were.
				writes.all = true
			}
			for _, e := range []*air.Expr{st.Value, st.Expr, st.Target, st.Condition} {
				if e != nil {
					slot[e] = st
					visit(e)
				}
			}
			visitBlock(&st.Body)
		}
		if b.Result != nil {
			visit(b.Result)
		}
	}
	visitBlock(&fn.Body)
	if writes.all {
		return writes, nil
	}
	for _, o := range occurrences {
		// Climb from p to the largest place, or value passed on, that is
		// read from it: top.
		top := o
		for {
			up := parent[top]
			if up == nil {
				if owner := resultOf[top]; owner != nil {
					top = owner
					continue
				}
				break
			}
			use := writeUseOf(up.Kind)
			if use == usePlace && up.Target == top {
				top = up
				continue
			}
			if use == usePass && (up.Target == top || len(up.Args) > 0 && &up.Args[0] == top) {
				top = up
				continue
			}
			break
		}
		// The place written, as a set of fields: the first-level field the
		// place lies in (reach), the field a statement sets in p itself,
		// or everything.
		written := func(setField int) *fieldWrites {
			root, path, exact, ok := reach(top, localOf)
			if !ok || root != p {
				return &fieldWrites{all: true}
			}
			if path == "" && exact && setField >= 0 {
				path = "." + strconv.Itoa(setField)
			}
			return field(path)
		}
		// read is a use of the value of top: harmless when it holds no
		// pointer and no function, through which p may be reached again.
		read := func() *fieldWrites {
			if a.types.plainData(top.Type) {
				return nil
			}
			return &fieldWrites{all: true}
		}
		var w *fieldWrites
		up := parent[top]
		switch {
		case up == nil && slot[top] != nil:
			w = scanStmtUse(slot[top], top, written, read)
		case up == nil:
			// The result of the function, or of a block whose value is
			// not handed on, such as a catch.
			w = read()
		default:
			switch writeUseOf(up.Kind) {
			case useChange:
				if up.Target == top {
					w = written(-1)
				} else {
					w = read()
				}
			case useLend:
				payload, _ := up.Payload.(*air.ReferenceExprPayload)
				if payload == nil || !payload.ReadOnly {
					w = written(-1)
				} else {
					w = read()
				}
			case useCall:
				payload, _ := up.Payload.(*air.CallExprPayload)
				arg := -1
				for j := range up.Args {
					if &up.Args[j] == top {
						arg = j
					}
				}
				callee := (*air.Function)(nil)
				if payload != nil {
					callee = a.functionByID(payload.Function)
				}
				switch {
				case arg < 0 || callee == nil:
					w = &fieldWrites{all: true}
				case top == o:
					calls = append(calls, writeEdge{callee: payload.Function, arg: arg})
				case arg < len(callee.Signature.Params) && callee.Signature.Params[arg].Own:
					// The function takes the value out of where it lies.
					w = written(-1)
				default:
					w = read()
				}
			default:
				w = read()
			}
		}
		writes.add(w)
		if writes.all {
			return writes, nil
		}
	}
	return writes, calls
}

// writeUse is what an expression does with an operand, for scanWrites.
type writeUse uint8

const (
	// usePlace: its value is a part of its target, read where it lies: a
	// field, an element, a map entry, a slice, a tuple part, what a
	// pointer points at.
	usePlace writeUse = iota + 1
	// usePass: its value is its operand's, wrapped, unwrapped, or handed
	// on as the result of a block.
	usePass
	// useChange: it changes its target where it lies.
	useChange
	// useLend: it borrows its target, for writing unless read-only.
	useLend
	// useCall: it calls a known function with its arguments.
	useCall
	// useValue: it reads its operands into a value of its own, or hands
	// them to code that is not known here.
	useValue
)

// writeUseOf classes every expression kind; it panics on a kind it does not
// know, and a test classes them all.
func writeUseOf(kind air.ExprKind) writeUse {
	switch kind {
	case air.ExprGetField, air.ExprTupleElem, air.ExprDeref, air.ExprListAt, air.ExprListAtChecked,
		air.ExprListSlice, air.ExprMapGet, air.ExprMapKeyAt, air.ExprMapValueAt:
		return usePlace
	case air.ExprMakeMaybeSome, air.ExprMakeMaybeNew, air.ExprMakeResultOk, air.ExprMakeResultErr,
		air.ExprUnionWrap, air.ExprTraitUpcast, air.ExprTraitRefProject, air.ExprToAny,
		air.ExprInterfaceConversion, air.ExprDiscardingFunctionCoercion, air.ExprChannelNarrow,
		air.ExprMaybeExpect, air.ExprResultExpect, air.ExprResultExpectErr, air.ExprTryResult, air.ExprTryMaybe,
		air.ExprMaybeOr, air.ExprResultOr,
		air.ExprBlock, air.ExprUnsafeBlock, air.ExprIf, air.ExprMatch, air.ExprMatchMaybe, air.ExprSelect,
		air.ExprUnsafeCast, air.ExprCopy:
		return usePass
	case air.ExprListPrepend, air.ExprListPush, air.ExprListSet, air.ExprListStore, air.ExprListSort,
		air.ExprListSwap, air.ExprListTruncate, air.ExprListPop, air.ExprListAppend, air.ExprListReserve,
		air.ExprListWrite, air.ExprMapSet, air.ExprMapDelete, air.ExprMaybeSet, air.ExprMaybeClear:
		return useChange
	case air.ExprMutRef:
		return useLend
	case air.ExprCall:
		return useCall
	case air.ExprConstVoid, air.ExprConstInt, air.ExprConstFloat, air.ExprConstBool, air.ExprConstStr,
		air.ExprEmbeddedText, air.ExprEmbeddedBytes, air.ExprMakeEmbeddedFS, air.ExprEmbeddedFSReadFile,
		air.ExprEmbeddedFSReadText, air.ExprEmbeddedFSReadDir, air.ExprEmbeddedFSStat, air.ExprEmbeddedFSSub,
		air.ExprPanic, air.ExprLoadLocal, air.ExprLoadGlobal, air.ExprFunctionRef,
		air.ExprForeignCall, air.ExprForeignMethodCall, air.ExprForeignMethodValue,
		air.ExprForeignFieldAccess, air.ExprForeignStructInstance, air.ExprForeignValue,
		air.ExprUnsafeIsNil, air.ExprScalarConvert, air.ExprScalarTryConvert, air.ExprScalarFitConvert,
		air.ExprMakeClosure, air.ExprCallClosure, air.ExprCallTrait,
		air.ExprMakeList, air.ExprMakeListSized, air.ExprMakeFixedArray,
		air.ExprListIsEmpty, air.ExprListToList, air.ExprListSize, air.ExprStrOp, air.ExprMath,
		air.ExprMakeMap, air.ExprAsyncStart, air.ExprMakeChannel, air.ExprChannelSend, air.ExprChannelRecv,
		air.ExprChannelClose, air.ExprMapKeys, air.ExprMapSize, air.ExprMapHas,
		air.ExprMakeStruct, air.ExprMakeTuple,
		air.ExprIntAdd, air.ExprIntSub, air.ExprIntMul, air.ExprIntDiv, air.ExprIntMod,
		air.ExprFloatAdd, air.ExprFloatSub, air.ExprFloatMul, air.ExprFloatDiv,
		air.ExprStrConcat, air.ExprToStr, air.ExprToInt, air.ExprToF64, air.ExprStrAt, air.ExprStrSlice,
		air.ExprStrBytes, air.ExprStrRunes, air.ExprStrSize, air.ExprStrIsEmpty, air.ExprStrContains,
		air.ExprStrReplace, air.ExprStrReplaceAll, air.ExprStrStartsWith, air.ExprStrEndsWith, air.ExprStrTrim,
		air.ExprEq, air.ExprNotEq, air.ExprLt, air.ExprLte, air.ExprGt, air.ExprGte, air.ExprAnd, air.ExprOr,
		air.ExprNot, air.ExprNeg, air.ExprEnumVariant, air.ExprMakeMaybeNone, air.ExprMakeError,
		air.ExprMaybeIsNone, air.ExprMaybeIsSome, air.ExprMaybeMap, air.ExprMaybeAndThen,
		air.ExprResultIsOk, air.ExprResultIsErr, air.ExprResultMap, air.ExprResultMapErr, air.ExprResultAndThen,
		air.ExprIntBitAnd, air.ExprIntBitOr, air.ExprIntBitXor, air.ExprIntShl, air.ExprIntShr, air.ExprIntBitNot,
		air.ExprCFunctionAddress:
		// What the operands are read into holds a pointer only when the
		// operand read does; see plainData.
		return useValue
	}
	panic(fmt.Sprintf("ownership: no write use for expression kind %d", kind))
}

// scanStmtUse is what statement st does with top, read from a pointer
// parameter, in one of its operands: written writes the place top is,
// given the field a statement sets, and read reads its value. It panics on
// a statement kind it does not know, and a test classes them all.
func scanStmtUse(st *air.Stmt, top *air.Expr, written func(int) *fieldWrites, read func() *fieldWrites) *fieldWrites {
	switch st.Kind {
	case air.StmtSetField:
		if st.Target == top {
			return written(st.Field)
		}
		return read()
	case air.StmtSetPointee, air.StmtSetForeignField, air.StmtSetForeignValue:
		if st.Target == top {
			return written(-1)
		}
		return read()
	case air.StmtLet, air.StmtForMap:
		if st.Take {
			// The value is taken out of where it lies.
			return written(-1)
		}
		return read()
	case air.StmtAssign, air.StmtAssignGlobal, air.StmtExpr, air.StmtWhile, air.StmtBreak, air.StmtDefer:
		return read()
	}
	panic(fmt.Sprintf("ownership: no write use for statement kind %d", st.Kind))
}

// isLocal reports whether e reads the binding local.
func isLocal(e *air.Expr, local air.LocalID) bool {
	read, ok := localOf(e)
	return ok && read == local
}
