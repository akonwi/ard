package ownership

import (
	"fmt"

	"github.com/akonwi/ard/compiler/air"
)

// storage is where the value of an expression lies, for the rules that
// ask whether a value outlives the statement that reads it: fresh and
// madeHere (is it new), goneAfterStatement (may it be gone when the
// statement is done), ofTemporary (may a name read a part of it in place)
// and the verifier's storedNamed. Each expression kind has one
// (storageOf), so that a kind added to AIR fails a test until it is
// placed, instead of falling to a default.
type storage uint8

const (
	// storedNamed: a binding's or a module binding's value, or what a
	// pointer points at. It outlives the statement.
	storedNamed storage = iota + 1
	// storedPart: a part of the value of the expression's Target, or a
	// view of its storage: an element, an entry, a field, a slice, the
	// value an `Any` holds. It lies where that value does.
	storedPart
	// storedBorrow: a pointer, to its Target or to a value made for it.
	storedBorrow
	// storedNew: a value the expression makes, which nothing else holds:
	// the program's to free, gone after the statement unless kept.
	storedNew
	// storedLent: a value something else owns, lent only until the
	// statement ends: what a c::Handle's value() returns (ADR 0137).
	storedLent
	// storedStatic: a value that lasts as long as the program: a constant,
	// embedded text, a named function.
	storedStatic
	// storedNone: a value with no storage to read in place: a number, a
	// rune, a Bool, nothing, or no value at all.
	storedNone
	// storedHandedOn: the value of an operand, wrapped, unwrapped, or a
	// result of a block (flowOf); eachSource follows it.
	storedHandedOn
	// storedDepends: decided by the expression, not its kind: a call
	// outside the program (new, or a handle's lent value), a scalar
	// conversion (a new Str, or a number), a combinator (new, or carrying
	// part of what it is called on over).
	storedDepends
)

// storageOf classes every expression kind. It panics on a kind it does not
// know, which TestEveryExpressionKindHasAStorage finds.
func storageOf(kind air.ExprKind) storage {
	switch kind {
	case air.ExprLoadLocal, air.ExprLoadGlobal, air.ExprDeref:
		return storedNamed
	case air.ExprListAt, air.ExprListAtChecked, air.ExprListSlice,
		air.ExprMapGet, air.ExprMapKeyAt, air.ExprMapValueAt,
		air.ExprGetField, air.ExprTupleElem, air.ExprForeignFieldAccess:
		return storedPart
	case air.ExprUnsafeCast:
		// The value the `Any` holds, which still belongs to it.
		return storedPart
	case air.ExprMutRef:
		return storedBorrow
	case air.ExprCall, air.ExprCallClosure, air.ExprCallTrait, air.ExprCopy,
		air.ExprMakeStruct, air.ExprMakeList, air.ExprMakeListSized, air.ExprMakeFixedArray, air.ExprMakeMap, air.ExprMakeTuple,
		air.ExprStrConcat, air.ExprToStr, air.ExprStrTrim, air.ExprStrReplace, air.ExprStrReplaceAll,
		air.ExprStrSlice, air.ExprStrBytes, air.ExprStrRunes,
		air.ExprMapKeys, air.ExprListToList, air.ExprChannelRecv, air.ExprMakeChannel, air.ExprMakeClosure,
		air.ExprListPop, air.ExprStrOp, air.ExprMakeError:
		return storedNew
	case air.ExprEmbeddedBytes, air.ExprEmbeddedFSReadFile, air.ExprEmbeddedFSReadText,
		air.ExprEmbeddedFSReadDir, air.ExprEmbeddedFSStat, air.ExprEmbeddedFSSub:
		// Bytes and lists made from an embedded file, and the error one of
		// its filesystem's methods may return.
		return storedNew
	case air.ExprConstStr, air.ExprEmbeddedText, air.ExprMakeEmbeddedFS, air.ExprFunctionRef,
		air.ExprCFunctionAddress, air.ExprForeignValue, air.ExprForeignMethodValue, air.ExprEnumVariant, air.ExprMakeMaybeNone:
		// Text and files are the program's own bytes; a C value is a
		// constant; a method value names a function.
		return storedStatic
	case air.ExprConstVoid, air.ExprConstInt, air.ExprConstFloat, air.ExprConstBool, air.ExprPanic,
		air.ExprAsyncStart, air.ExprForeignStructInstance,
		air.ExprUnsafeIsNil, air.ExprScalarTryConvert, air.ExprScalarFitConvert, air.ExprMath,
		air.ExprListIsEmpty, air.ExprListPrepend, air.ExprListPush, air.ExprListSet, air.ExprListStore,
		air.ExprListSize, air.ExprListSort, air.ExprListSwap, air.ExprListTruncate, air.ExprListAppend,
		air.ExprListReserve, air.ExprListWrite,
		air.ExprChannelSend, air.ExprChannelClose,
		air.ExprMapSize, air.ExprMapSet, air.ExprMapDelete, air.ExprMapHas,
		air.ExprIntAdd, air.ExprIntSub, air.ExprIntMul, air.ExprIntDiv, air.ExprIntMod,
		air.ExprFloatAdd, air.ExprFloatSub, air.ExprFloatMul, air.ExprFloatDiv,
		air.ExprToInt, air.ExprToF64, air.ExprStrAt, air.ExprStrSize, air.ExprStrIsEmpty, air.ExprStrContains,
		air.ExprStrStartsWith, air.ExprStrEndsWith,
		air.ExprEq, air.ExprNotEq, air.ExprLt, air.ExprLte, air.ExprGt, air.ExprGte, air.ExprAnd, air.ExprOr, air.ExprNot, air.ExprNeg,
		air.ExprMaybeIsNone, air.ExprMaybeIsSome, air.ExprMaybeSet, air.ExprMaybeClear, air.ExprResultIsOk, air.ExprResultIsErr,
		air.ExprIntBitAnd, air.ExprIntBitOr, air.ExprIntBitXor, air.ExprIntShl, air.ExprIntShr, air.ExprIntBitNot:
		// `at` on a Str is a rune; the list and map methods here change
		// their target and return nothing, a size or a Bool; starting a
		// fiber returns nothing; a C struct is plain C data, copied whole.
		return storedNone
	case air.ExprForeignCall, air.ExprForeignMethodCall, air.ExprScalarConvert,
		air.ExprMaybeMap, air.ExprMaybeAndThen, air.ExprResultMap, air.ExprResultAndThen, air.ExprResultMapErr:
		return storedDepends
	case air.ExprMakeMaybeSome, air.ExprMakeMaybeNew, air.ExprMakeResultOk, air.ExprMakeResultErr,
		air.ExprUnionWrap, air.ExprTraitUpcast, air.ExprTraitRefProject, air.ExprToAny,
		air.ExprInterfaceConversion, air.ExprDiscardingFunctionCoercion, air.ExprChannelNarrow,
		air.ExprMaybeExpect, air.ExprResultExpect, air.ExprResultExpectErr, air.ExprTryResult, air.ExprTryMaybe,
		air.ExprMaybeOr, air.ExprResultOr,
		air.ExprBlock, air.ExprUnsafeBlock, air.ExprIf, air.ExprMatch, air.ExprMatchMaybe, air.ExprSelect:
		return storedHandedOn
	}
	panic(fmt.Sprintf("ownership: no storage for expression kind %d", kind))
}

// storage is storageOf for e, with what depends on e decided: a call
// outside the program returns a value of the caller's own, except what a
// c::Handle's value() lends; `Str::from` of a list of bytes or runes, or of
// a slice of one, makes a string, and every other conversion is between
// numbers; `map`, `and_then` and `map_err` make a new value, unless part of
// what they are called on carries over into it (carries).
func (m *mover) storage(e *air.Expr) storage {
	s := storageOf(e.Kind)
	if s != storedDepends {
		return s
	}
	switch e.Kind {
	case air.ExprForeignCall:
		return storedNew
	case air.ExprForeignMethodCall:
		if isHandleValue(e) {
			return storedLent
		}
		return storedNew
	case air.ExprScalarConvert:
		to, from := m.a.types.info(e.Type), (*air.TypeInfo)(nil)
		if e.Target != nil {
			from = m.a.types.info(e.Target.Type)
		}
		if to != nil && from != nil && to.Kind == air.TypeStr && (from.Kind == air.TypeList || from.Kind == air.TypeSlice) {
			return storedNew
		}
		return storedNone
	default:
		if m.carries(e) {
			return storedPart
		}
		return storedNew
	}
}

// mayBeLent reports whether some value e may be is lent only until its
// statement ends, or a part of one: what a c::Handle's value() returns.
func (m *mover) mayBeLent(e *air.Expr) bool {
	found := false
	eachSource(e, func(source *air.Expr) {
		if found {
			return
		}
		if m.storage(source) == storedLent {
			found = true
			return
		}
		if storageOf(source.Kind) == storedPart && source.Target != nil && m.mayBeLent(source.Target) {
			found = true
		}
	})
	return found
}

// mayBeGone reports whether some value e may be is gone when its statement
// is done: new and kept by nothing (mayBeNew), or lent (mayBeLent).
func (m *mover) mayBeGone(e *air.Expr) bool {
	return m.mayBeNew(e) || m.mayBeLent(e)
}
