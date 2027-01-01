package air

// ExprPayload is kind-specific AIR expression state. Keeping it separate from
// Expr prevents every expression from reserving space for every possible kind.
type ExprPayload interface {
	exprPayload()
}

func exprPayloadAs[T ExprPayload](expr *Expr) T {
	var zero T
	if expr == nil {
		return zero
	}
	payload, _ := expr.Payload.(T)
	return payload
}

type TextExprPayload struct {
	Value string
}

func (*TextExprPayload) exprPayload() {}

// StrOpExprPayload names the operation an ExprStrOp performs.
type StrOpExprPayload struct {
	Op string
}

func (*StrOpExprPayload) exprPayload() {}

// MathExprPayload names the operation an ExprMath performs.
type MathExprPayload struct {
	Op string
}

func (*MathExprPayload) exprPayload() {}

type EmbeddedBlobExprPayload struct {
	Blob EmbeddedBlobID
}

func (*EmbeddedBlobExprPayload) exprPayload() {}

type EmbeddedSetExprPayload struct {
	Set EmbeddedSetID
}

func (*EmbeddedSetExprPayload) exprPayload() {}

type BoolExprPayload struct {
	Value bool
}

func (*BoolExprPayload) exprPayload() {}

type EnumExprPayload struct {
	Variant      int
	Discriminant int
}

func (*EnumExprPayload) exprPayload() {}

type LocalExprPayload struct {
	Local LocalID
}

func (*LocalExprPayload) exprPayload() {}

type GlobalExprPayload struct {
	Global GlobalID
}

func (*GlobalExprPayload) exprPayload() {}

type SpreadExprPayload struct {
	Element  TypeID
	Callable TypeID
}

func newSpreadExprPayload(enabled bool, element, callable TypeID) *SpreadExprPayload {
	if !enabled {
		return nil
	}
	return &SpreadExprPayload{Element: element, Callable: callable}
}

func spreadExprPayload(expr *Expr) *SpreadExprPayload {
	switch payload := expr.Payload.(type) {
	case *CallExprPayload:
		if payload != nil {
			return payload.Spread
		}
	case *ForeignExprPayload:
		if payload != nil {
			return payload.Spread
		}
	}
	return nil
}

type CallExprPayload struct {
	Function FunctionID
	TypeArgs []TypeID
	// TypeArgNames spells each of TypeArgs as the checker saw it, for
	// messages only. It tells `&T` from `&mut T`, which are one TypeID
	// (ADR 0095). It is parallel to TypeArgs when the call site knew the
	// checker's types, and nil otherwise.
	TypeArgNames []string
	// ArgOrder lists the indexes of the expression's Args in the order they
	// are evaluated, which is the order they are written in (ADR 0078). It is
	// nil when Args are evaluated in order. Named arguments are stored in
	// parameter order, so a call that writes them in another order has one;
	// a method's receiver, when it is Args[0], is evaluated first.
	ArgOrder []int
	// OwnArgs marks, for an ExprCallClosure, the arguments the function value
	// takes ownership of: those for `own` parameters of its type (ADR 0095).
	// It is parallel to the expression's Args, and nil when there are none.
	// A direct call reads the same fact from its callee's Signature.
	OwnArgs       []bool
	CaptureLocals []LocalID
	Spread        *SpreadExprPayload
}

func (*CallExprPayload) exprPayload() {}

type ForeignExprPayload struct {
	Target      string
	Namespace   string
	Qualifier   string
	Symbol      string
	Receiver    string
	Pointer     bool
	ResultShape ForeignResultShape
	ArgABI      []ABIParamMode
	TypeArgs    []TypeID
	Fields      []StructFieldValue
	Spread      *SpreadExprPayload
	// Variable marks an ExprForeignValue naming a Go package variable, which
	// code outside the expression can change, rather than a constant or a
	// function.
	Variable bool
}

func (*ForeignExprPayload) exprPayload() {}

type InterfaceExprPayload struct {
	Mode InterfaceConversionMode
}

func (*InterfaceExprPayload) exprPayload() {}

type ReferenceExprPayload struct {
	Mode          ReferenceMode
	Observational bool
	// ReadOnly is set on an ExprMutRef written `&value`: the pointer it
	// makes cannot be written through. `&mut value` and the pointer a
	// mutating method takes to its receiver leave it unset. Targets ignore
	// it; the ownership checker tells the two kinds of borrow apart by it.
	ReadOnly bool
}

func (*ReferenceExprPayload) exprPayload() {}

type FieldExprPayload struct {
	Field int
}

func (*FieldExprPayload) exprPayload() {}

type TagExprPayload struct {
	Tag uint32
}

func (*TagExprPayload) exprPayload() {}

type TraitExprPayload struct {
	Impl   ImplID
	Trait  TraitID
	Method int
	// ArgOrder is CallExprPayload.ArgOrder for an ExprCallTrait.
	ArgOrder []int
}

func (*TraitExprPayload) exprPayload() {}

type AggregateExprPayload struct {
	Entries []MapEntry
	Fields  []StructFieldValue
}

func (*AggregateExprPayload) exprPayload() {}

type BinaryExprPayload struct {
	Left  *Expr
	Right *Expr
}

func (*BinaryExprPayload) exprPayload() {}

type BlockExprPayload struct {
	Body Block
}

func (*BlockExprPayload) exprPayload() {}

type IfExprPayload struct {
	Condition *Expr
	Then      Block
	Else      Block
}

func (*IfExprPayload) exprPayload() {}

type MaybeMatchExprPayload struct {
	SomeLocal LocalID
	Some      Block
	None      Block
}

func (*MaybeMatchExprPayload) exprPayload() {}

type TryExprPayload struct {
	CatchLocal LocalID
	Catch      Block
}

func (*TryExprPayload) exprPayload() {}

type SelectExprPayload struct {
	Cases []SelectMatchCase
}

func (*SelectExprPayload) exprPayload() {}

type MaybeCallExprPayload struct {
	ReturnsReference bool
}

func (*MaybeCallExprPayload) exprPayload() {}

type UnsafeCastExprPayload struct {
	TargetType TypeID
	Pointer    bool
}

func (*UnsafeCastExprPayload) exprPayload() {}

func exprPayloadIsTypedNil(payload ExprPayload) bool {
	switch payload := payload.(type) {
	case *TextExprPayload:
		return payload == nil
	case *EmbeddedBlobExprPayload:
		return payload == nil
	case *EmbeddedSetExprPayload:
		return payload == nil
	case *BoolExprPayload:
		return payload == nil
	case *EnumExprPayload:
		return payload == nil
	case *LocalExprPayload:
		return payload == nil
	case *GlobalExprPayload:
		return payload == nil
	case *CallExprPayload:
		return payload == nil
	case *ForeignExprPayload:
		return payload == nil
	case *InterfaceExprPayload:
		return payload == nil
	case *ReferenceExprPayload:
		return payload == nil
	case *FieldExprPayload:
		return payload == nil
	case *TagExprPayload:
		return payload == nil
	case *TraitExprPayload:
		return payload == nil
	case *AggregateExprPayload:
		return payload == nil
	case *BinaryExprPayload:
		return payload == nil
	case *BlockExprPayload:
		return payload == nil
	case *IfExprPayload:
		return payload == nil
	case *MatchExprPayload:
		return payload == nil
	case *MaybeMatchExprPayload:
		return payload == nil
	case *TryExprPayload:
		return payload == nil
	case *SelectExprPayload:
		return payload == nil
	case *MaybeCallExprPayload:
		return payload == nil
	case *UnsafeCastExprPayload:
		return payload == nil
	default:
		return false
	}
}
