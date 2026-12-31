package ownership

import (
	"fmt"

	"github.com/akonwi/ard/compiler/air"
)

// flow says where the value of an expression of a kind comes from, for the
// questions the ownership rules ask of a value: is it new, which bindings
// may hold it, can a name for it be moved. Every ExprKind is classed by
// flowOf, which panics on a kind it does not know, and a test classes them
// all, so that a kind added to AIR cannot be passed over.
type flow uint8

const (
	// flowOwn: the value is the expression's own. It makes it, computes it
	// from its operands, or reads it from a place: a binding, a field, an
	// element, what a pointer points at.
	flowOwn flow = iota + 1
	// flowWraps: the value is its one operand's, repackaged:
	// `Maybe::new(t)`, `Result::ok(t)`, an upcast.
	flowWraps
	// flowUnwraps: the value is taken out of its operand: `expect`, `try`.
	flowUnwraps
	// flowFallsBack: `or`. The value is taken out of the operand, or it is
	// the default, which is a second source.
	flowFallsBack
	// flowResults: the value is the result of one of its blocks: a block,
	// a conditional, a match, a select.
	flowResults
)

func flowOf(kind air.ExprKind) flow {
	switch kind {
	case air.ExprMakeMaybeSome, air.ExprMakeMaybeNew, air.ExprMakeResultOk, air.ExprMakeResultErr,
		air.ExprUnionWrap, air.ExprTraitUpcast, air.ExprTraitRefProject, air.ExprToAny,
		air.ExprInterfaceConversion, air.ExprDiscardingFunctionCoercion, air.ExprChannelNarrow:
		return flowWraps
	case air.ExprMaybeExpect, air.ExprResultExpect, air.ExprResultExpectErr, air.ExprTryResult, air.ExprTryMaybe:
		// A try's catch block is returned from the function, not handed out
		// as the try's value.
		return flowUnwraps
	case air.ExprMaybeOr, air.ExprResultOr:
		return flowFallsBack
	case air.ExprBlock, air.ExprUnsafeBlock, air.ExprIf, air.ExprMatch, air.ExprMatchMaybe, air.ExprSelect:
		return flowResults
	case air.ExprConstVoid, air.ExprConstInt, air.ExprConstFloat, air.ExprConstBool, air.ExprConstStr,
		air.ExprEmbeddedText, air.ExprEmbeddedBytes, air.ExprMakeEmbeddedFS, air.ExprEmbeddedFSReadFile,
		air.ExprEmbeddedFSReadText, air.ExprEmbeddedFSReadDir, air.ExprEmbeddedFSStat, air.ExprEmbeddedFSSub,
		air.ExprPanic, air.ExprLoadLocal, air.ExprLoadGlobal, air.ExprFunctionRef,
		air.ExprCall, air.ExprForeignCall, air.ExprForeignMethodCall, air.ExprForeignMethodValue,
		air.ExprForeignFieldAccess, air.ExprForeignStructInstance, air.ExprForeignValue,
		air.ExprUnsafeCast, air.ExprUnsafeIsNil, air.ExprMutRef, air.ExprDeref,
		air.ExprScalarConvert, air.ExprScalarTryConvert, air.ExprScalarFitConvert,
		air.ExprMakeClosure, air.ExprCallClosure, air.ExprCallTrait,
		air.ExprMakeList, air.ExprMakeListSized, air.ExprMakeFixedArray,
		air.ExprListAt, air.ExprListAtChecked, air.ExprListSlice, air.ExprListIsEmpty, air.ExprListToList,
		air.ExprListPrepend, air.ExprListPush, air.ExprListSet, air.ExprListStore, air.ExprListSize,
		air.ExprListSort, air.ExprListSwap, air.ExprListTruncate, air.ExprListPop, air.ExprListAppend,
		air.ExprListReserve, air.ExprListWrite, air.ExprStrOp, air.ExprMath,
		air.ExprMakeMap, air.ExprAsyncStart, air.ExprMakeChannel, air.ExprChannelSend, air.ExprChannelRecv,
		air.ExprChannelClose, air.ExprMapKeys, air.ExprMapSize, air.ExprMapGet, air.ExprMapSet,
		air.ExprMapDelete, air.ExprMapHas, air.ExprMapKeyAt, air.ExprMapValueAt,
		air.ExprMakeStruct, air.ExprGetField, air.ExprMakeTuple, air.ExprTupleElem,
		air.ExprIntAdd, air.ExprIntSub, air.ExprIntMul, air.ExprIntDiv, air.ExprIntMod,
		air.ExprFloatAdd, air.ExprFloatSub, air.ExprFloatMul, air.ExprFloatDiv,
		air.ExprStrConcat, air.ExprToStr, air.ExprToInt, air.ExprToF64, air.ExprStrAt, air.ExprStrSlice,
		air.ExprStrBytes, air.ExprStrRunes, air.ExprStrSize, air.ExprStrIsEmpty, air.ExprStrContains,
		air.ExprStrReplace, air.ExprStrReplaceAll, air.ExprStrStartsWith, air.ExprStrEndsWith, air.ExprStrTrim,
		air.ExprEq, air.ExprNotEq, air.ExprLt, air.ExprLte, air.ExprGt, air.ExprGte, air.ExprAnd, air.ExprOr,
		air.ExprNot, air.ExprNeg, air.ExprEnumVariant, air.ExprMakeMaybeNone, air.ExprMakeError,
		air.ExprMaybeIsNone, air.ExprMaybeIsSome, air.ExprMaybeMap, air.ExprMaybeAndThen,
		air.ExprMaybeSet, air.ExprMaybeClear, air.ExprResultIsOk, air.ExprResultIsErr,
		air.ExprResultMap, air.ExprResultMapErr, air.ExprResultAndThen,
		air.ExprIntBitAnd, air.ExprIntBitOr, air.ExprIntBitXor, air.ExprIntShl, air.ExprIntShr, air.ExprIntBitNot,
		air.ExprCFunctionAddress, air.ExprCopy:
		// What `map` and `and_then` hand out may carry part of what they
		// are called on over; see carries.
		return flowOwn
	}
	panic(fmt.Sprintf("ownership: no flow for expression kind %d", kind))
}

// eachSource calls visit for each expression the value of e may come from:
// e itself when its value is its own, and otherwise, through wrappers,
// unwrappings, both sides of an `or`, and every result of a block, a
// conditional or a match, the expressions those hand on. A wrapper with no
// operand, `Maybe::new()`, is a value of its own.
func eachSource(e *air.Expr, visit func(*air.Expr)) {
	if e == nil {
		return
	}
	switch flowOf(e.Kind) {
	case flowOwn:
		visit(e)
	case flowWraps, flowUnwraps:
		switch {
		case e.Target != nil:
			eachSource(e.Target, visit)
		case flowOf(e.Kind) == flowWraps && len(e.Args) == 1:
			eachSource(&e.Args[0], visit)
		default:
			visit(e)
		}
	case flowFallsBack:
		eachSource(e.Target, visit)
		if len(e.Args) > 0 {
			eachSource(&e.Args[0], visit)
		}
	case flowResults:
		eachResultBlock(e, func(blk *air.Block) { eachSource(blk.Result, visit) })
	}
}

// eachResultBlock calls result for each block whose value may be the value
// of e, an expression of flowResults.
func eachResultBlock(e *air.Expr, result func(*air.Block)) {
	switch p := e.Payload.(type) {
	case *air.BlockExprPayload:
		if p != nil {
			result(&p.Body)
		}
	case *air.IfExprPayload:
		if p != nil {
			result(&p.Then)
			result(&p.Else)
		}
	case *air.MatchExprPayload:
		if p != nil {
			for i := range p.Arms {
				result(&p.Arms[i].Body)
			}
		}
	case *air.MaybeMatchExprPayload:
		if p != nil {
			result(&p.Some)
			result(&p.None)
		}
	case *air.SelectExprPayload:
		if p != nil {
			for i := range p.Cases {
				result(&p.Cases[i].Body)
			}
		}
	}
}

// empty reports whether e is a value that holds nothing: a Maybe with no
// value.
func empty(e *air.Expr) bool {
	switch e.Kind {
	case air.ExprMakeMaybeNone:
		return true
	case air.ExprMakeMaybeNew:
		return e.Target == nil && len(e.Args) == 0
	}
	return false
}

// constant reports whether e is a value written in the program, which no
// binding holds.
func constant(e *air.Expr) bool {
	switch e.Kind {
	case air.ExprConstVoid, air.ExprConstInt, air.ExprConstFloat, air.ExprConstBool, air.ExprConstStr:
		return true
	}
	return false
}

// soleBinding returns the binding the value of e is, through wrappers,
// unwrappings, blocks and every other way eachSource follows, when it can
// be no other value: every source of e but a Maybe that holds nothing is
// that one binding. A value that may come from two bindings, or from a
// binding and a value made here, is not one binding's.
func soleBinding(e *air.Expr) (air.LocalID, bool) {
	var root air.LocalID
	found, other := false, false
	eachSource(e, func(source *air.Expr) {
		if empty(source) {
			return
		}
		local, ok := localOf(source)
		switch {
		case !ok, found && local != root:
			other = true
		default:
			root, found = local, true
		}
	})
	return root, found && !other
}

// fallsBackToNew reports whether what an `or` falls back to is a value of
// its own that nothing else holds, so that the `or` is new when what it
// unwraps is. A default a binding holds, or part of one, is the value the
// `or` hands out whenever there is nothing to unwrap.
func (m *mover) fallsBackToNew(e *air.Expr) bool {
	if flowOf(e.Kind) != flowFallsBack || len(e.Args) == 0 {
		return true
	}
	d := &e.Args[0]
	// fresh, all: the default is the `or`'s own.
	return m.fresh(d) || constant(d) || empty(d)
}

// mayBeNew reports whether some value e may be is one nothing else holds,
// and so is gone when its statement is done: a value made here, or an
// `or` whose default, or a conditional one of whose branches, is one. It
// answers "may it be gone after this statement", the question for what a
// borrow kept past the statement is made of; fresh answers "is it new
// whatever it is", the question for what is the program's to free.
func (m *mover) mayBeNew(e *air.Expr) bool {
	found := false
	eachSource(e, func(source *air.Expr) {
		if !empty(source) && !constant(source) && m.madeHere(source) && (m.movable(source.Type) || m.implicit(source.Type)) {
			found = true
			return
		}
		// A part of a value that may be new, as the closure in
		// `m.or(make()).f` may be, or the value an `Any` made here holds:
		// it goes with that value. A slice is asked of as a whole
		// (refersToTemporary).
		if storageOf(source.Kind) == storedPart && source.Kind != air.ExprListSlice && source.Target != nil && m.mayBeNew(source.Target) {
			found = true
		}
	})
	return found
}

// refersToTemporary reports whether the value of e, a borrow or a view or
// a value that holds one, may refer to a value nothing keeps, which is gone
// when the statement that makes it is done, or to one lent only for the
// statement (mayBeLent). A borrow refers to what it
// points at and a view to the storage of the list it is of, so this is a
// pointer to a new value, as `&[1, 2]` is, or a slice of a list that may be
// new (mayBeNew), or of such a pointer or slice, reached through wrappers,
// unwrappings, both sides of an `or` and the results of blocks
// (eachSource). slice is set when a slice is one such value.
func (m *mover) refersToTemporary(e *air.Expr) (found, slice bool) {
	eachSource(e, func(source *air.Expr) {
		switch source.Kind {
		case air.ExprMutRef:
			if payload, _ := source.Payload.(*air.ReferenceExprPayload); payload != nil && payload.Mode == air.FreshValue {
				found = true
			}
		case air.ExprListSlice:
			if source.Target == nil {
				return
			}
			inner, _ := m.refersToTemporary(source.Target)
			if inner || m.mayBeNew(source.Target) || m.mayBeLent(source.Target) {
				found, slice = true, true
			}
		}
	})
	return found, slice
}

// tiedToResult reports whether a borrow call e returns may be of its
// argument i: a pointer, or a value that holds one, which it may return;
// a function value that returns a borrow, which may be of what it keeps;
// a list the function may return a view of (callViews); or, for a
// function value or a trait method whose body is not known, any argument
// that holds a list. A function cannot return a borrow of anything else
// it is given by value.
func (m *mover) tiedToResult(e *air.Expr, i int) bool {
	types := m.a.types
	if !types.mayHoldPointer(e.Type) {
		return false
	}
	arg := e.Args[i].Type
	if types.isPointer(arg) || types.mayHoldPointer(arg) {
		return true
	}
	if info := types.info(arg); info != nil && info.Kind == air.TypeFunction && types.mayHoldPointer(info.Return) {
		return true
	}
	if info := types.info(arg); (info == nil || info.Kind != air.TypeFunction) && types.holdsFunction(arg) {
		// A function value kept in a field, an element or a Maybe may be
		// called, and return a borrow of what it keeps.
		return true
	}
	if e.Kind == air.ExprCall {
		for _, j := range m.a.callViews(e) {
			if j == i {
				return true
			}
		}
		return false
	}
	return types.mayHoldList(arg)
}
