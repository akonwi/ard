package air

type Block struct {
	Stmts     []Stmt
	Result    *Expr
	ResultPos SourcePos
}

type StmtKind uint8

const (
	StmtLet StmtKind = iota
	StmtAssign
	StmtAssignGlobal
	StmtSetField
	StmtSetForeignField
	StmtSetForeignValue
	StmtExpr
	StmtWhile
	StmtForMap
	StmtBreak
	StmtDefer
	// StmtSetPointee replaces the whole pointee of the pointer-valued Target
	// with Value (`pointer.* = value`, ADR 0073). Type is the pointee type.
	StmtSetPointee
)

// LastStmtKind is the highest valid StmtKind, for a pass that must say what
// it does with every kind and tests that it does. Keep it at the end.
const LastStmtKind = StmtSetPointee

type Stmt struct {
	Kind       StmtKind
	Local      LocalID
	Global     GlobalID
	ValueLocal LocalID
	Name       string
	Type       TypeID
	Mutable    bool
	// Predeclare makes a StmtLet binding available while its initializer is
	// evaluated. Recursive local functions use it so their closure can capture
	// the stable self slot before the closure value is assigned.
	Predeclare bool
	// LocalFunction identifies a lexical named-function binding. Targets may
	// need a unique storage name when expression scopes are flattened.
	LocalFunction bool
	Value         *Expr
	Expr          *Expr
	Target        *Expr
	Field         int
	FieldName     string

	ForeignTarget    string
	ForeignNamespace string
	ForeignQualifier string
	ForeignSymbol    string

	Condition *Expr
	Body      Block
	Pos       SourcePos

	// Take marks a statement of a loop that takes what it walks, `for own
	// item in list`. On a StmtLet the binding takes its value out of where
	// it is read: a binding, a field, what a reference points at, or an
	// element of a list. On the StmtSetField or StmtSetPointee that follows
	// such a StmtLet, the place written holds nothing, its value having
	// been taken out. On a StmtForMap each key and value is taken out of
	// the map. Only a target that frees values needs to look at it: one
	// that collects them runs the statements as they stand.
	Take bool
	// Walked marks the StmtLet ahead of a `for` loop over a list or a map
	// that binds the value the loop walks. That statement lasts until the
	// loop that follows it in the block is done, however it is left: a
	// value lent until the statement ends, as a c::Handle's value(), and a
	// value made for it that the binding reads in place, are good for the
	// whole loop (WalkedUntil).
	Walked bool
}

// WalkedUntil returns the index of the statement in stmts that ends the
// statement at i: the loop that walks what a Walked StmtLet binds, or i
// itself for any other statement.
func WalkedUntil(stmts []Stmt, i int) int {
	if !stmts[i].Walked {
		return i
	}
	for j := i + 1; j < len(stmts); j++ {
		if stmts[j].Kind == StmtWhile || stmts[j].Kind == StmtForMap {
			return j
		}
	}
	return i
}

// ExprKind values are iota-assigned and NOT stable across compiler
// versions: kinds are added and removed freely. They must never be
// persisted; AIR gob serialization is only valid within a single binary.
type ExprKind uint8

const (
	ExprConstVoid ExprKind = iota
	ExprConstInt
	ExprConstFloat
	ExprConstBool
	ExprConstStr
	ExprEmbeddedText
	ExprEmbeddedBytes
	ExprMakeEmbeddedFS
	ExprEmbeddedFSReadFile
	ExprEmbeddedFSReadText
	ExprEmbeddedFSReadDir
	ExprEmbeddedFSStat
	ExprEmbeddedFSSub
	ExprPanic
	ExprLoadLocal
	ExprLoadGlobal
	ExprFunctionRef
	ExprCall
	ExprForeignCall
	ExprForeignMethodCall
	ExprForeignMethodValue
	ExprForeignFieldAccess
	ExprForeignStructInstance
	ExprForeignValue
	ExprInterfaceConversion
	// ExprDiscardingFunctionCoercion wraps Target in the Void-returning
	// function type named by Type, evaluating Target once and discarding calls' results.
	ExprDiscardingFunctionCoercion
	ExprUnsafeCast
	ExprUnsafeIsNil
	// ExprMutRef is the explicit `mut <operand>` expression. ReferenceMode
	// determines whether Target is an existing handle, an addressable place,
	// or a value requiring fresh stable storage (ADR 0057).
	ExprMutRef
	// ExprDeref performs one shallow read through a reference. It is distinct
	// from reference creation and is never an assignment place (ADR 0057).
	ExprDeref
	// ExprTraitRefProject widens a concrete mutable reference to the trait's
	// native interface while preserving its concrete pointer (ADR 0061).
	ExprTraitRefProject
	// ExprMatch runs a compiled pattern match (ADR 0083). Args are the
	// subjects and the MatchExprPayload carries the decision tree.
	ExprMatch
	// ExprScalarConvert converts Target's foreign named scalar value to the
	// primitive scalar named by Type (for example Go's string(v)). It also
	// carries the lossless `T::from` tier and implicit foreign scalar
	// coercions, all of which lower to a plain Go conversion.
	ExprScalarConvert
	// ExprScalarTryConvert is a checked numeric conversion `T::try(x)`
	// (ADR 0072). Type is the Maybe wrapping the target scalar; Target is the
	// source value. It evaluates to none when the value is not representable.
	ExprScalarTryConvert
	// ExprScalarFitConvert is a forced numeric conversion `T::fit(x)`
	// (ADR 0072). Type is the target scalar. Integer targets wrap and float
	// targets round, both as Go does; a float source saturates rather than
	// inheriting Go's implementation-defined overflow.
	ExprScalarFitConvert
	ExprMakeClosure
	ExprCallClosure
	ExprUnionWrap
	ExprTraitUpcast
	ExprCallTrait
	ExprMakeList
	ExprMakeListSized
	ExprMakeFixedArray
	// ExprListAt is the element at Args[0] of the Target list, slice or
	// array: `xs[i]`, and the reads for-loop lowering makes. The program
	// stops when there is no element there.
	ExprListAt
	// ExprListAtChecked is the user-facing list.at: a bounds-checked access
	// producing Maybe(elem).
	ExprListAtChecked
	ExprListSlice
	ExprListIsEmpty
	ExprListToList
	ExprListPrepend
	ExprListPush
	ExprListSet
	// ExprListStore writes Args[1] as the element at Args[0] of the Target
	// list, slice or array: `xs[i] = v`. The program stops when there is no
	// element there. An array Target is a place, written where it is.
	ExprListStore
	ExprListSize
	ExprListSort
	ExprListSwap
	ExprListTruncate
	// ExprListPop takes the last item off the Target list and yields it as
	// a Maybe. ExprListAppend adds to the Target list the items of the list
	// in Args[0] from the Maybe(Int) bounds in Args[1] and Args[2], and
	// yields the new size.
	ExprListPop
	ExprListAppend
	// ExprListReserve makes room in the Target list for at least Args[0]
	// more items. It changes nothing a program can see.
	ExprListReserve
	// ExprListWrite adds the bytes of the string in Args[0] to the Target
	// list of bytes.
	ExprListWrite
	// ExprStrOp is an operation on strings named by its StrOpExprPayload:
	// a method of the Target string, such as "to_lower" or "split", with
	// its arguments in Args; or with no Target, "join" of the list of
	// strings in Args[0] and the separator in Args[1], "parse" of the text
	// in Args[0] as a number of the expression's inner type, in the base in
	// Args[1] if there is one, and "format" of the number in Args[0] in the
	// base, or with the count of digits, in Args[1].
	ExprStrOp
	// ExprMath is one of the operations of `ard/math` on the numbers in
	// Args, named by its MathExprPayload: an operation on Float64 such as
	// "sqrt", or "min", "max" or "abs" on numbers of the expression's type.
	ExprMath
	ExprMakeMap
	ExprAsyncStart
	ExprMakeChannel
	ExprChannelSend
	ExprChannelRecv
	ExprChannelClose
	ExprChannelNarrow
	ExprSelect
	ExprMapKeys
	ExprMapSize
	ExprMapGet
	ExprMapSet
	ExprMapDelete
	ExprMapHas
	ExprMapKeyAt
	ExprMapValueAt
	ExprMakeStruct
	ExprGetField
	// ExprMakeTuple constructs the tuple named by Type from Args, one per
	// element in order (ADR 0077).
	ExprMakeTuple
	// ExprTupleElem reads one element of the tuple-valued Target. The
	// FieldExprPayload carries the element index.
	ExprTupleElem
	ExprIntAdd
	ExprIntSub
	ExprIntMul
	ExprIntDiv
	ExprIntMod
	ExprFloatAdd
	ExprFloatSub
	ExprFloatMul
	ExprFloatDiv
	ExprStrConcat
	ExprToStr
	ExprToInt
	ExprToF64
	ExprStrAt
	ExprStrSlice
	ExprStrBytes
	ExprStrRunes
	ExprStrSize
	ExprStrIsEmpty
	ExprStrContains
	ExprStrReplace
	ExprStrReplaceAll
	ExprStrStartsWith
	ExprStrEndsWith
	ExprToAny
	ExprStrTrim
	ExprEq
	ExprNotEq
	ExprLt
	ExprLte
	ExprGt
	ExprGte
	ExprAnd
	ExprOr
	ExprNot
	ExprNeg
	ExprBlock
	ExprUnsafeBlock
	ExprIf
	ExprMakeResultOk
	ExprMakeResultErr
	ExprEnumVariant
	ExprMakeMaybeSome
	ExprMakeMaybeNone
	ExprMakeMaybeNew
	ExprMakeError
	ExprMatchMaybe
	ExprMaybeExpect
	ExprMaybeIsNone
	ExprMaybeIsSome
	ExprMaybeOr
	ExprMaybeMap
	ExprMaybeAndThen
	ExprMaybeSet
	ExprMaybeClear
	ExprResultExpect
	ExprResultOr
	ExprResultIsOk
	ExprResultIsErr
	ExprResultMap
	ExprResultMapErr
	ExprResultAndThen
	// ExprResultExpectErr gives the error of the Result in Target, or
	// panics with the message in Args when it holds a value instead.
	ExprResultExpectErr
	ExprTryResult
	ExprTryMaybe
	// Bitwise operators on integers (ADR 0080). The binary kinds carry a
	// BinaryExprPayload; for the shifts the right operand (the count) may
	// have a different integer type than the left and the result.
	ExprIntBitAnd
	ExprIntBitOr
	ExprIntBitXor
	ExprIntShl
	ExprIntShr
	// ExprIntBitNot complements its integer Target.
	ExprIntBitNot
	// ExprCFunctionAddress is the C address of the function exported to C
	// that Target, an ExprFunctionRef, refers to (ADR 0092). Type is
	// c::Pointer.
	ExprCFunctionAddress
	// ExprCopy is `value.copy()`: a deep copy of Target that shares no
	// storage with it (ADR 0095). Target's type is the expression's type, and
	// every part of it can be copied: it holds no reference, function value,
	// trait value, slice, `Any`, or foreign type. A channel inside it is
	// copied as the same channel.
	ExprCopy
)

// lastExprKind is the highest valid ExprKind; keep it at the end of the list.
const lastExprKind = ExprCopy

// LastExprKind is the highest valid ExprKind, for a pass that must say what
// it does with every kind and tests that it does.
const LastExprKind = lastExprKind

type ForeignResultShape uint8

const (
	ForeignResultUnknown ForeignResultShape = iota
	ForeignResultDirect
	ForeignResultValueError
	ForeignResultErrorOnly
	ForeignResultValueBool
	// ForeignResultTuple is two or more Go results packed into one tuple.
	ForeignResultTuple
	// ForeignResultTupleError is three or more Go results whose last is an
	// error: the leading results are the tuple of a Result.
	ForeignResultTupleError
)

type InterfaceConversionMode uint8

const (
	InterfaceValue InterfaceConversionMode = iota
	InterfaceOwnedPointer
	InterfaceReference
)

// ReferenceMode classifies the operand of an explicit mutable-reference
// expression. InvalidReferenceMode is reserved for validation failures.
type ReferenceMode uint8

const (
	InvalidReferenceMode ReferenceMode = iota
	ExistingReference
	AddressablePlace
	FreshValue
)

type Expr struct {
	Kind    ExprKind
	Type    TypeID
	Target  *Expr
	Args    []Expr
	Payload ExprPayload
}

// SelectArmKind distinguishes the lowered select arm forms (ADR 0032).
type SelectArmKind int

const (
	SelectArmRecv SelectArmKind = iota
	SelectArmSend
	SelectArmDefault
)

// SelectMatchCase is one arm of an ExprSelect. Recv/send arms carry the
// Channel; send arms carry the Value; recv arms with a binding set HasBind and
// bind BindLocal (of type Maybe<elem>) before running Body.
type SelectMatchCase struct {
	Kind      SelectArmKind
	Channel   *Expr
	Value     *Expr
	HasBind   bool
	BindLocal LocalID
	Body      Block
}

type StructFieldValue struct {
	Index int
	Name  string
	Value Expr
}

type MapEntry struct {
	Key   Expr
	Value Expr
}
