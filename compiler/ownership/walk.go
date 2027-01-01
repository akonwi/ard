package ownership

import (
	"fmt"

	"github.com/akonwi/ard/compiler/air"
)

// eachOperand is eachChild in the order the program evaluates the
// operands: a call's arguments in the order they are written (ArgOrder),
// which is not the order of its parameters when some are named, as the
// moves walk (mover.call) and the native lowering take them.
func eachOperand(e *air.Expr, expr func(*air.Expr), block func(*air.Block)) {
	order := e.ArgOrder()
	if len(order) == 0 || len(order) != len(e.Args) {
		eachChild(e, expr, block)
		return
	}
	if e.Target != nil {
		expr(e.Target)
	}
	for _, i := range order {
		if i >= 0 && i < len(e.Args) {
			expr(&e.Args[i])
		}
	}
	// Nothing but the arguments of a call has an order of its own.
	shallow := *e
	shallow.Target, shallow.Args = nil, nil
	eachChild(&shallow, expr, block)
}

// eachChild calls expr for every direct sub-expression of e and block for
// every block nested directly in it.
func eachChild(e *air.Expr, expr func(*air.Expr), block func(*air.Block)) {
	if e == nil {
		return
	}
	if e.Target != nil {
		expr(e.Target)
	}
	for i := range e.Args {
		expr(&e.Args[i])
	}
	switch p := e.Payload.(type) {
	case *air.BinaryExprPayload:
		if p != nil {
			if p.Left != nil {
				expr(p.Left)
			}
			if p.Right != nil {
				expr(p.Right)
			}
		}
	case *air.BlockExprPayload:
		if p != nil {
			block(&p.Body)
		}
	case *air.IfExprPayload:
		if p != nil {
			if p.Condition != nil {
				expr(p.Condition)
			}
			block(&p.Then)
			block(&p.Else)
		}
	case *air.MatchExprPayload:
		if p != nil {
			for i := range p.Arms {
				block(&p.Arms[i].Body)
			}
		}
	case *air.MaybeMatchExprPayload:
		if p != nil {
			block(&p.Some)
			block(&p.None)
		}
	case *air.TryExprPayload:
		if p != nil {
			block(&p.Catch)
		}
	case *air.AggregateExprPayload:
		if p != nil {
			for i := range p.Entries {
				expr(&p.Entries[i].Key)
				expr(&p.Entries[i].Value)
			}
			for i := range p.Fields {
				expr(&p.Fields[i].Value)
			}
		}
	case *air.ForeignExprPayload:
		if p != nil {
			for i := range p.Fields {
				expr(&p.Fields[i].Value)
			}
		}
	case *air.SelectExprPayload:
		if p != nil {
			for i := range p.Cases {
				if p.Cases[i].Channel != nil {
					expr(p.Cases[i].Channel)
				}
				if p.Cases[i].Value != nil {
					expr(p.Cases[i].Value)
				}
				block(&p.Cases[i].Body)
			}
		}
	}
}

// selectArms splits a `select` into what it evaluates before an arm is
// chosen, every arm's channel and then its value in the order they are
// written, and the arms' bodies, one of which runs after. ok is false when
// e is not a `select`.
func selectArms(e *air.Expr) (before []*air.Expr, bodies []*air.Block, bound []air.LocalID, ok bool) {
	payload, _ := e.Payload.(*air.SelectExprPayload)
	if e.Kind != air.ExprSelect || payload == nil {
		return nil, nil, nil, false
	}
	for i := range payload.Cases {
		arm := &payload.Cases[i]
		if arm.Channel != nil {
			before = append(before, arm.Channel)
		}
		if arm.Value != nil {
			before = append(before, arm.Value)
		}
		bodies = append(bodies, &arm.Body)
		if arm.HasBind {
			bound = append(bound, arm.BindLocal)
		}
	}
	return before, bodies, bound, true
}

// eachResult calls expr for every expression whose value becomes the value of
// e when e is a block, a conditional, or a match, and reports whether e was
// one of those. Other sub-expressions are passed to rest.
func eachResult(e *air.Expr, result func(*air.Block), rest func(*air.Expr)) bool {
	switch p := e.Payload.(type) {
	case *air.BlockExprPayload:
		if p == nil {
			return false
		}
		result(&p.Body)
		return true
	case *air.IfExprPayload:
		if p == nil {
			return false
		}
		if p.Condition != nil {
			rest(p.Condition)
		}
		result(&p.Then)
		result(&p.Else)
		return true
	case *air.MatchExprPayload:
		if p == nil {
			return false
		}
		for i := range e.Args {
			rest(&e.Args[i])
		}
		for i := range p.Arms {
			result(&p.Arms[i].Body)
		}
		return true
	case *air.MaybeMatchExprPayload:
		if p == nil {
			return false
		}
		if e.Target != nil {
			rest(e.Target)
		}
		for i := range e.Args {
			rest(&e.Args[i])
		}
		result(&p.Some)
		result(&p.None)
		return true
	case *air.TryExprPayload:
		if p == nil {
			return false
		}
		if e.Target != nil {
			rest(e.Target)
		}
		for i := range e.Args {
			rest(&e.Args[i])
		}
		result(&p.Catch)
		return true
	}
	return false
}

// wraps reports whether the expression only repackages its operand, so the
// operand's value ends up wherever the expression's value does.
func wraps(kind air.ExprKind) bool {
	switch kind {
	case air.ExprMakeMaybeSome, air.ExprMakeMaybeNew, air.ExprMakeResultOk, air.ExprMakeResultErr,
		air.ExprUnionWrap, air.ExprTraitUpcast, air.ExprTraitRefProject, air.ExprToAny,
		air.ExprInterfaceConversion, air.ExprDiscardingFunctionCoercion, air.ExprChannelNarrow:
		// A narrowed channel is the same channel.
		return true
	}
	return false
}

// stores reports whether the expression puts its arguments into storage that
// outlives the expression: an aggregate, a collection, or a channel.
func stores(kind air.ExprKind) bool {
	switch kind {
	case air.ExprMakeStruct, air.ExprForeignStructInstance, air.ExprMakeList, air.ExprMakeFixedArray,
		air.ExprMakeMap, air.ExprMakeTuple, air.ExprListPush, air.ExprListPrepend, air.ExprListSet, air.ExprListStore,
		air.ExprMapSet, air.ExprMaybeSet, air.ExprChannelSend:
		return true
	}
	return false
}

// changesInPlace reports whether the expression changes the value its target
// names, where that value is held.
func changesInPlace(kind air.ExprKind) bool {
	return changeOf(kind) != changeNone
}

// change is what an expression that changes its Target's value in place
// does to the storage that value's descriptor points at: a list's
// elements, a map's table, the storage a Maybe keeps its value in. A name
// that reads an element in place, as `mut row = rows[0]` does, holds a
// copy of the element's descriptor, and shares that storage with the
// element; a change through it that frees or moves the storage leaves the
// element pointing at what was freed (sharedChange).
type change uint8

const (
	// changeNone: the expression changes nothing in place.
	changeNone change = iota + 1
	// changeWithin: it writes inside the storage the descriptor points
	// at, and leaves the descriptor, and where the storage is, as they
	// were: `set`, an element assigned, `swap` and `sort` of a list or a
	// slice, and `set` and `delete` of a map, whose descriptor is a
	// pointer to a table that keeps its entries (ard_map_set rebuilds them
	// inside it). What is written is seen through every copy of the
	// descriptor. On a fixed array, whose elements are in the descriptor
	// itself, `set` and an element assigned overwrite a value there.
	changeWithin
	// changeReplaces: it may free, reallocate or replace the storage the
	// descriptor points at, and changes the descriptor to say so: `push`,
	// `prepend`, `pop`, `truncate`, `append`, `reserve` and `write` of a
	// list, and `set` and `clear` of a Maybe, which frees the value it
	// held.
	changeReplaces
)

// changeOf classes every expression kind. It panics on a kind it does not
// know, which TestEveryExpressionKindHasAChange finds.
func changeOf(kind air.ExprKind) change {
	switch kind {
	case air.ExprListSet, air.ExprListStore, air.ExprListSwap, air.ExprListSort, air.ExprMapSet,
		air.ExprMapDelete:
		return changeWithin
	case air.ExprListPrepend, air.ExprListPush, air.ExprListTruncate, air.ExprListPop, air.ExprListAppend,
		air.ExprListReserve, air.ExprListWrite, air.ExprMaybeSet, air.ExprMaybeClear:
		return changeReplaces
	case air.ExprConstVoid, air.ExprConstInt, air.ExprConstFloat, air.ExprConstBool, air.ExprConstStr,
		air.ExprEmbeddedText, air.ExprEmbeddedBytes, air.ExprMakeEmbeddedFS, air.ExprEmbeddedFSReadFile,
		air.ExprEmbeddedFSReadText, air.ExprEmbeddedFSReadDir, air.ExprEmbeddedFSStat,
		air.ExprEmbeddedFSSub, air.ExprPanic, air.ExprLoadLocal, air.ExprLoadGlobal, air.ExprFunctionRef,
		air.ExprCall, air.ExprForeignCall, air.ExprForeignMethodCall, air.ExprForeignMethodValue,
		air.ExprForeignFieldAccess, air.ExprForeignStructInstance, air.ExprForeignValue,
		air.ExprInterfaceConversion, air.ExprDiscardingFunctionCoercion, air.ExprUnsafeCast,
		air.ExprUnsafeIsNil, air.ExprMutRef, air.ExprDeref, air.ExprTraitRefProject, air.ExprMatch,
		air.ExprScalarConvert, air.ExprScalarTryConvert, air.ExprScalarFitConvert, air.ExprMakeClosure,
		air.ExprCallClosure, air.ExprUnionWrap, air.ExprTraitUpcast, air.ExprCallTrait, air.ExprMakeList,
		air.ExprMakeListSized, air.ExprMakeFixedArray, air.ExprListAt, air.ExprListAtChecked,
		air.ExprListSlice, air.ExprListIsEmpty, air.ExprListToList, air.ExprListSize, air.ExprStrOp,
		air.ExprMath, air.ExprMakeMap, air.ExprAsyncStart, air.ExprMakeChannel, air.ExprChannelSend,
		air.ExprChannelRecv, air.ExprChannelClose, air.ExprChannelNarrow, air.ExprSelect,
		air.ExprMapKeys, air.ExprMapSize, air.ExprMapGet, air.ExprMapHas, air.ExprMapKeyAt,
		air.ExprMapValueAt, air.ExprMakeStruct, air.ExprGetField, air.ExprMakeTuple, air.ExprTupleElem,
		air.ExprIntAdd, air.ExprIntSub, air.ExprIntMul, air.ExprIntDiv, air.ExprIntMod, air.ExprFloatAdd,
		air.ExprFloatSub, air.ExprFloatMul, air.ExprFloatDiv, air.ExprStrConcat, air.ExprToStr,
		air.ExprToInt, air.ExprToF64, air.ExprStrAt, air.ExprStrSlice, air.ExprStrBytes,
		air.ExprStrRunes, air.ExprStrSize, air.ExprStrIsEmpty, air.ExprStrContains, air.ExprStrReplace,
		air.ExprStrReplaceAll, air.ExprStrStartsWith, air.ExprStrEndsWith, air.ExprToAny,
		air.ExprStrTrim, air.ExprEq, air.ExprNotEq, air.ExprLt, air.ExprLte, air.ExprGt, air.ExprGte,
		air.ExprAnd, air.ExprOr, air.ExprNot, air.ExprNeg, air.ExprBlock, air.ExprUnsafeBlock,
		air.ExprIf, air.ExprMakeResultOk, air.ExprMakeResultErr, air.ExprEnumVariant,
		air.ExprMakeMaybeSome, air.ExprMakeMaybeNone, air.ExprMakeMaybeNew, air.ExprMakeError,
		air.ExprMatchMaybe, air.ExprMaybeExpect, air.ExprMaybeIsNone, air.ExprMaybeIsSome,
		air.ExprMaybeOr, air.ExprMaybeMap, air.ExprMaybeAndThen, air.ExprResultExpect, air.ExprResultOr,
		air.ExprResultIsOk, air.ExprResultIsErr, air.ExprResultMap, air.ExprResultMapErr,
		air.ExprResultAndThen, air.ExprResultExpectErr, air.ExprTryResult, air.ExprTryMaybe,
		air.ExprIntBitAnd, air.ExprIntBitOr, air.ExprIntBitXor, air.ExprIntShl, air.ExprIntShr,
		air.ExprIntBitNot, air.ExprCFunctionAddress, air.ExprCopy:
		return changeNone
	}
	panic(fmt.Sprintf("ownership: expression kind %d has no change", kind))
}

// localOf returns the local an ExprLoadLocal reads.
func localOf(e *air.Expr) (air.LocalID, bool) {
	if e == nil || e.Kind != air.ExprLoadLocal {
		return 0, false
	}
	p, ok := e.Payload.(*air.LocalExprPayload)
	if !ok || p == nil {
		return 0, false
	}
	return p.Local, true
}

// placeRoot follows field and element selections down to the expression they
// start from.
func placeRoot(e *air.Expr) *air.Expr {
	for e != nil && (e.Kind == air.ExprGetField || e.Kind == air.ExprTupleElem || e.Kind == air.ExprDeref) && e.Target != nil {
		e = e.Target
	}
	return e
}

// unwraps reports whether the expression takes its operand apart, so that
// taking the expression's value takes the operand's.
func unwraps(kind air.ExprKind) bool {
	switch kind {
	case air.ExprMaybeExpect, air.ExprMaybeOr, air.ExprResultExpect, air.ExprResultOr, air.ExprResultExpectErr:
		return true
	}
	return false
}

// eachStmt calls visit for every statement in b, including those nested in
// expressions and in other statements.
func eachStmt(b *air.Block, visit func(*air.Stmt)) {
	if b == nil {
		return
	}
	var inExpr func(e *air.Expr)
	inExpr = func(e *air.Expr) {
		eachChild(e, inExpr, func(nested *air.Block) { eachStmt(nested, visit) })
	}
	for i := range b.Stmts {
		st := &b.Stmts[i]
		visit(st)
		for _, e := range []*air.Expr{st.Value, st.Expr, st.Target, st.Condition} {
			if e != nil {
				inExpr(e)
			}
		}
		eachStmt(&st.Body, visit)
	}
	if b.Result != nil {
		inExpr(b.Result)
	}
}

// eachExpr calls visit for every expression in b, at any depth.
func eachExpr(b *air.Block, visit func(*air.Expr)) {
	if b == nil {
		return
	}
	for i := range b.Stmts {
		st := &b.Stmts[i]
		for _, e := range []*air.Expr{st.Value, st.Expr, st.Target, st.Condition} {
			eachExprIn(e, visit)
		}
		eachExpr(&st.Body, visit)
	}
	eachExprIn(b.Result, visit)
}

// eachExprIn calls visit for e and every expression nested in it.
func eachExprIn(e *air.Expr, visit func(*air.Expr)) {
	if e == nil {
		return
	}
	visit(e)
	eachChild(e, func(child *air.Expr) { eachExprIn(child, visit) }, func(b *air.Block) { eachExpr(b, visit) })
}

// eachStmtIn calls visit for every statement nested in e.
func eachStmtIn(e *air.Expr, visit func(*air.Stmt)) {
	if e == nil {
		return
	}
	eachChild(e, func(child *air.Expr) { eachStmtIn(child, visit) }, func(b *air.Block) { eachStmt(b, visit) })
}
