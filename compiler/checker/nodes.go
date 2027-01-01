package checker

import (
	"fmt"
	"strconv"
	"strings"

	"github.com/akonwi/ard/compiler/parse"
)

/* can either produce a value or not */
type Statement struct {
	Break    bool
	Expr     Expression
	Stmt     NonProducing
	Location parse.Location
}

type NonProducing interface {
	NonProducing()
}

type Expression interface {
	Type() Type
}

type StrLiteral struct {
	Value string
}

func (s *StrLiteral) String() string {
	return fmt.Sprintf(`"%s"`, s.Value)
}
func (s *StrLiteral) Type() Type {
	return Str
}

type EmbeddedResource struct {
	OwnerPackageIdentity string
	LogicalPath          string
	Data                 []byte
}

type EmbeddedText struct {
	Resource EmbeddedResource
}

func (e *EmbeddedText) Type() Type { return Str }

type EmbeddedBytes struct {
	Resource EmbeddedResource
}

func (e *EmbeddedBytes) Type() Type { return MakeList(Byte) }

type EmbeddedSetEntry struct {
	LogicalPath string
	Data        []byte
}

type EmbeddedFileSet struct {
	OwnerPackageIdentity string
	Entries              []EmbeddedSetEntry
}

type EmbeddedFSValue struct {
	Set EmbeddedFileSet
}

func (e *EmbeddedFSValue) Type() Type { return EmbeddedFS }

type EmbeddedFSMethodKind uint8

const (
	EmbeddedFSReadFile EmbeddedFSMethodKind = iota
	EmbeddedFSReadText
	EmbeddedFSReadDir
	EmbeddedFSStat
	EmbeddedFSSub
)

type EmbeddedFSMethod struct {
	Subject    Expression
	Kind       EmbeddedFSMethodKind
	Args       []Expression
	ReturnType Type
}

func (e *EmbeddedFSMethod) Type() Type { return e.ReturnType }

type RuneLiteral struct {
	Value rune
}

func (r *RuneLiteral) String() string {
	return strconv.QuoteRune(r.Value)
}
func (r *RuneLiteral) Type() Type {
	return Rune
}

type TemplateStr struct {
	Chunks []Expression
}

func (t *TemplateStr) String() string {
	return "TemplateStr"
}
func (t *TemplateStr) Type() Type {
	return Str
}

type BoolLiteral struct {
	Value bool
}

func (b *BoolLiteral) String() string {
	return strconv.FormatBool(b.Value)
}

func (b *BoolLiteral) Type() Type {
	return Bool
}

type VoidLiteral struct{}

func (v *VoidLiteral) String() string {
	return "()"
}

func (v *VoidLiteral) Type() Type {
	return Void
}

type IntLiteral struct {
	Value int
}

func (i *IntLiteral) String() string {
	return strconv.Itoa(i.Value)
}

func (i *IntLiteral) Type() Type {
	return Int
}

type FloatLiteral struct {
	Value float64
}

func (f *FloatLiteral) String() string {
	// Every digit the value needs: this is the literal as the targets
	// compile it, and fewer would make it another number.
	return strconv.FormatFloat(f.Value, 'g', -1, 64)
}

func (f *FloatLiteral) Type() Type {
	return Float64
}

type ListLiteral struct {
	Elements []Expression
	_type    Type
	ListType Type // Pre-computed by checker
}

func (l *ListLiteral) Type() Type {
	return l._type
}

// TupleLiteral constructs a tuple value from its elements in order.
type TupleLiteral struct {
	Elements []Expression
	_type    *Tuple
}

func (t *TupleLiteral) Type() Type {
	return t._type
}

// TupleType returns the literal's tuple type; its elements are the expected
// types the element expressions are lowered against.
func (t *TupleLiteral) TupleType() *Tuple {
	return t._type
}

type MapLiteral struct {
	Keys      []Expression
	Values    []Expression
	_type     Type
	KeyType   Type // Pre-computed by checker
	ValueType Type // Pre-computed by checker
}

func (m *MapLiteral) Type() Type {
	return m._type
}

type VariableDef struct {
	Mutable bool
	Private bool
	Name    string
	__type  Type
	Value   Expression
}

// IsPublic reports whether this binding is exportable when declared at module scope.
func (v *VariableDef) IsPublic() bool {
	return !v.Mutable && !v.Private
}

func (v *VariableDef) NonProducing() {}

func (v *VariableDef) Type() Type {
	return v.__type
}

// TupleDestructure binds the elements of a tuple value to names in order
// (`let a, b = pair`). An empty name discards the element at that position.
type TupleDestructure struct {
	Mutable bool
	Names   []string
	Value   Expression
	__type  *Tuple
}

func (t *TupleDestructure) NonProducing() {}

// TupleType returns the type of the destructured value.
func (t *TupleDestructure) TupleType() *Tuple {
	return t.__type
}

type Reassignment struct {
	Target Expression
	Value  Expression
}

func (r *Reassignment) NonProducing() {}

func (r *Reassignment) Type() Type {
	return Void
}

type Defer struct {
	Expr Expression
	Body *Block
}

func (d *Defer) NonProducing() {}

func (d *Defer) Type() Type { return Void }

type Identifier struct {
	Name string
	sym  Symbol
}

func (i *Identifier) Type() Type {
	return i.sym.Type
}

type Variable struct {
	sym Symbol
}

func (v Variable) String() string {
	return v.Name()
}
func (v Variable) Name() string {
	return v.sym.Name
}

// Type returns the binding's stored type. A `mut T` binding is a first-class
// reference value and reports `mut T`; observational reads resolve through the
// referent at their use sites, and materializing `T` requires explicit `.*`
// (ADRs 0057 and 0073).
func (v Variable) Type() Type {
	return v.sym.Type
}

// StorageType returns the binding's declared type, keeping the `mut T`
// reference identity that Type() dereferences. Tooling uses it so hovers
// show reference bindings as references.
func (v Variable) StorageType() Type {
	return v.sym.Type
}

func (v Variable) IsReference() bool {
	_, typedReference := mutableRefBase(v.sym.Type)
	return typedReference || v.sym.reference
}

func (v Variable) Declaration() *FunctionDef {
	return v.sym.callableDeclaration
}

type SubjectKind uint8

const (
	StructSubject SubjectKind = iota
)

// MutableRefExpr is an address-of expression: `&operand` or `&mut operand`
// (ADR 0073), or the legacy `mut operand`. It evaluates to a pointer and
// preserves whether lowering copies an existing handle, borrows addressable
// storage, or materializes fresh storage (ADR 0057). ReadOnly marks `&operand`,
// whose `&T` result forbids writes through itself; it has no runtime effect.
type MutableRefExpr struct {
	Operand  Expression
	Mode     ReferenceMode
	ReadOnly bool
	_type    Type
}

func (m *MutableRefExpr) Type() Type {
	return m._type
}

func (m *MutableRefExpr) String() string {
	if m.ReadOnly {
		return fmt.Sprintf("&%s", m.Operand)
	}
	return fmt.Sprintf("&mut %s", m.Operand)
}

// DerefExpr is the explicit one-layer dereference `<operand>.*` (ADR 0073).
// The operand must be an actual pointer value; reading it produces a shallow
// copy of the current pointee. Place is set for explicit `.*`, which also
// names the pointee as an assignment place. Observational is set for
// compiler-inserted pointee reads (arithmetic, interpolation, matching),
// which share the same shallow-load semantics and are not places.
type DerefExpr struct {
	Operand       Expression
	Observational bool
	Place         bool
	_type         Type
}

func (d *DerefExpr) Type() Type {
	return d._type
}

func (d *DerefExpr) String() string {
	return fmt.Sprintf("%s.*", d.Operand)
}

// ReferenceTraitProjection is the checked widening from a concrete reference
// to a trait-qualified value. The Go target preserves the concrete pointer as
// the native interface's dynamic value (ADR 0061).
type ReferenceTraitProjection struct {
	Value       Expression
	Destination Type
}

func (p *ReferenceTraitProjection) Type() Type { return p.Destination }

func (p *ReferenceTraitProjection) String() string {
	return fmt.Sprintf("%s as %s", p.Value, p.Destination)
}

type InstanceProperty struct {
	Subject  Expression
	Property string
	_type    Type
	Kind     SubjectKind // Pre-computed by checker based on subject type
}

// Type returns the field's stored type. A reference-valued field reports its
// `mut T` handle type rather than implicitly dereferencing (ADR 0057).
func (i *InstanceProperty) Type() Type {
	return i._type
}

// String returns a string representation of the instance property
func (i *InstanceProperty) String() string {
	return fmt.Sprintf("%s.%s", i.Subject, i.Property)
}

// ForeignScalarConvert converts a value between a foreign named scalar type
// and its underlying Ard primitive, in either direction. It lowers to an
// explicit Go conversion such as string(t) or ui.IntentType(s).
type ForeignScalarConvert struct {
	Value  Expression
	Target Type
}

func (f *ForeignScalarConvert) Type() Type { return f.Target }

// CFunctionAddress is the C address of a function exported to C, passed
// where a c::Pointer is expected, as C takes a function pointer (ADR 0092).
// Function is the reference to the function.
type CFunctionAddress struct {
	Function Expression
	Target   Type
}

func (a *CFunctionAddress) Type() Type { return a.Target }

// ScalarFrom is a tiered numeric conversion into a bare sized scalar (Int64,
// Uint32, ...), a default scalar (Int, Float64, Rune), or a foreign named
// scalar type (#284, #500), and Str::from building a string from a
// [Byte]/[Rune] view (#283).
//
// Tier selects the spelling and the semantics (ADR 0072):
//
//	ConversionFrom  lossless, lowers to Go's T(x)
//	ConversionTry   fallible, evaluates to Target wrapped in a Maybe
//	ConversionFit   lossy but total: wrapping, rounding, or saturation
//
// Type() reports Target for `from` and `fit`; a `try` conversion reports
// Maybe[Target], so callers must use Type() rather than Target directly.
type ScalarFrom struct {
	Value  Expression
	Target Type
	Tier   ConversionTier
}

func (s *ScalarFrom) Type() Type {
	if s.Tier == ConversionTry {
		return MakeMaybe(s.Target)
	}
	return s.Target
}

type ForeignFieldAccess struct {
	Subject Expression
	Target  string
	Symbol  string
	_type   Type
}

func (f *ForeignFieldAccess) Type() Type { return f._type }

type ForeignStructInstance struct {
	Target    string
	Namespace string
	Qualifier string
	Name      string
	// Fields are in the order they are written in the literal, which is the
	// order their values are evaluated in (ADR 0078).
	Fields []StructFieldValue
	_type  *ForeignType
}

// StructFieldValue is one field written in a struct literal.
type StructFieldValue struct {
	Name  string
	Value Expression
}

func (f *ForeignStructInstance) Type() Type { return f._type }

type InstanceMethod struct {
	Subject Expression
	Method  *FunctionCall
	// ReceiverMode/ReceiverType preserve an implicit sanctioned borrow for a
	// mutating call on an addressable interior place. The subject remains
	// unchanged for tooling and source-level signatures (ADR 0057).
	ReceiverMode *ReferenceMode
	ReceiverType Type

	ReceiverKind       InstanceReceiverKind
	StructType         *StructDef
	EnumType           *Enum
	TraitType          *Trait
	DispatchTrait      *Trait
	TraitMethodSlot    int
	HasTraitMethodSlot bool
}

func (i *InstanceMethod) Type() Type {
	return i.Method.Type()
}

func (i *InstanceMethod) String() string {
	return fmt.Sprintf("%s.%s", i.Subject, i.Method.Name)
}

type InstanceReceiverKind uint8

const (
	ReceiverUnknown InstanceReceiverKind = iota
	ReceiverStruct
	ReceiverEnum
	ReceiverTrait
)

// Primitive method types with enum-based dispatch

type StrMethodKind uint8

const (
	StrSize StrMethodKind = iota
	StrAt
	StrSlice
	StrBytes
	StrRunes
	StrIsEmpty
	StrContains
	StrReplace
	StrReplaceAll
	StrStartsWith
	StrEndsWith
	StrToStr
	StrTrim
	StrToLower
	StrToUpper
	StrRepeat
	StrTrimPrefix
	StrTrimSuffix
	StrTrimStart
	StrTrimEnd
	StrIndexOf
	StrLastIndexOf
	StrPadStart
	StrPadEnd
)

// StrJoin is `Str::join(parts, separator)`: the strings of a list, with the
// separator between each and the next.
type StrJoin struct {
	Parts     Expression
	Separator Expression
}

func (s *StrJoin) Type() Type { return Str }

// StrSplit is `Str::split(input, separator)`: the pieces of a string between
// each place the separator is found. It is a function on Str and not a
// method of a string, as ADR 0026 decided when it took the method away.
type StrSplit struct {
	Input     Expression
	Separator Expression
}

func (s *StrSplit) Type() Type { return MakeList(Str) }

type StrMethod struct {
	Subject Expression
	Kind    StrMethodKind
	Args    []Expression
	// ArgOrder lists the indexes of Args in the order the arguments are
	// written, which is the order they are evaluated in (ADR 0078). It is nil
	// when that is the order of Args; named arguments can make it differ.
	ArgOrder []int
}

func (s *StrMethod) Type() Type {
	switch s.Kind {
	case StrSize:
		return Int
	case StrAt:
		return MakeMaybe(Rune)
	case StrSlice:
		return MakeMaybe(Str)
	case StrBytes:
		return MakeList(Byte)
	case StrRunes:
		return MakeList(Rune)
	case StrIsEmpty:
		return Bool
	case StrContains:
		return Bool
	case StrReplace, StrReplaceAll:
		return Str
	case StrStartsWith, StrEndsWith:
		return Bool
	case StrToStr:
		return Str
	case StrTrim, StrToLower, StrToUpper, StrRepeat, StrTrimPrefix, StrTrimSuffix, StrTrimStart, StrTrimEnd, StrPadStart, StrPadEnd:
		return Str
	case StrIndexOf, StrLastIndexOf:
		return MakeMaybe(Int)
	default:
		return Void
	}
}

type ByteMethodKind uint8

const (
	ByteToStr ByteMethodKind = iota
)

type ByteMethod struct {
	Subject Expression
	Kind    ByteMethodKind
}

func (m *ByteMethod) Type() Type {
	switch m.Kind {
	case ByteToStr:
		return Str
	default:
		return Void
	}
}

type RuneMethodKind uint8

const (
	RuneToStr RuneMethodKind = iota
)

type RuneMethod struct {
	Subject Expression
	Kind    RuneMethodKind
}

func (m *RuneMethod) Type() Type {
	switch m.Kind {
	case RuneToStr:
		return Str
	default:
		return Void
	}
}

type IntMethodKind uint8

const (
	IntToStr IntMethodKind = iota
)

type IntMethod struct {
	Subject Expression
	Kind    IntMethodKind
}

func (m *IntMethod) Type() Type {
	switch m.Kind {
	case IntToStr:
		return Str
	default:
		return Void
	}
}

type ScalarMethodKind uint8

const (
	ScalarToStr ScalarMethodKind = iota
)

type ScalarMethod struct {
	Subject Expression
	Kind    ScalarMethodKind
}

func (m *ScalarMethod) Type() Type {
	switch m.Kind {
	case ScalarToStr:
		return Str
	default:
		return Void
	}
}

type FloatMethodKind uint8

const (
	FloatToStr FloatMethodKind = iota
)

type FloatMethod struct {
	Subject Expression
	Kind    FloatMethodKind
}

func (m *FloatMethod) Type() Type {
	switch m.Kind {
	case FloatToStr:
		return Str
	default:
		return Void
	}
}

type BoolMethodKind uint8

const (
	BoolToStr BoolMethodKind = iota
)

type BoolMethod struct {
	Subject Expression
	Kind    BoolMethodKind
}

func (m *BoolMethod) Type() Type {
	switch m.Kind {
	case BoolToStr:
		return Str
	default:
		return Void
	}
}

// Collection method types with enum-based dispatch

type ListMethodKind uint8

const (
	ListAt ListMethodKind = iota
	ListSlice
	ListIsEmpty
	ListToList
	ListPrepend
	ListPush
	ListSet
	ListSize
	ListSort
	ListSwap
	ListTruncate
	ListPop
	ListAppend
	ListReserve
	ListWrite
	// ListIndex reads the element at Args[0], `xs[i]`; the program stops
	// when there is none. ListStore writes Args[1] there, `xs[i] = v`.
	// Neither is a method a program can call by name.
	ListIndex
	ListStore
)

type ListMethod struct {
	Subject Expression
	Kind    ListMethodKind
	Args    []Expression
	// ArgOrder lists the indexes of Args in the order the arguments are
	// written, which is the order they are evaluated in (ADR 0078). It is nil
	// when that is the order of Args; named arguments can make it differ.
	ArgOrder   []int
	ReturnType Type // Resolved from the specialized method signature; required.
}

func (m *ListMethod) Type() Type {
	return m.ReturnType
}

type MapMethodKind uint8

const (
	MapKeys MapMethodKind = iota
	MapSize
	MapGet
	MapSet
	MapDelete
	MapHas
)

type MapMethod struct {
	Subject Expression
	Kind    MapMethodKind
	Args    []Expression
	// ArgOrder lists the indexes of Args in the order the arguments are
	// written, which is the order they are evaluated in (ADR 0078). It is nil
	// when that is the order of Args; named arguments can make it differ.
	ArgOrder   []int
	ReturnType Type // Resolved from the specialized method signature; required.
}

func (m *MapMethod) Type() Type {
	return m.ReturnType
}

type MaybeMethodKind uint8

const (
	MaybeExpect MaybeMethodKind = iota
	MaybeIsNone
	MaybeIsSome
	MaybeOr
	MaybeMap
	MaybeAndThen
	MaybeSet
	MaybeClear
)

type MaybeMethod struct {
	Subject    Expression
	Kind       MaybeMethodKind
	Args       []Expression
	ReturnType Type // Resolved from the specialized method signature; required.
}

func (m *MaybeMethod) Type() Type {
	return m.ReturnType
}

type ResultMethodKind uint8

const (
	ResultExpect ResultMethodKind = iota
	ResultOr
	ResultIsOk
	ResultIsErr
	ResultMap
	ResultMapErr
	ResultAndThen
	ResultExpectErr
	ResultOk
	ResultErr
)

type ResultMethod struct {
	Subject    Expression
	Kind       ResultMethodKind
	Args       []Expression
	ReturnType Type // Resolved from the specialized method signature; required.
}

func (m *ResultMethod) Type() Type {
	return m.ReturnType
}

type Negation struct {
	Value Expression
}

func (n *Negation) String() string {
	return fmt.Sprintf("-%s", n.Value)
}
func (n *Negation) Type() Type {
	return n.Value.Type()
}

type Not struct {
	Value Expression
}

func (n *Not) String() string {
	return fmt.Sprintf("not %s", n.Value)
}
func (n *Not) Type() Type {
	return Bool
}

type IntAddition struct {
	Left  Expression
	Right Expression
}

func (n *IntAddition) Type() Type {
	return n.Left.Type()
}

type IntSubtraction struct {
	Left  Expression
	Right Expression
}

func (n *IntSubtraction) Type() Type {
	return n.Left.Type()
}

type IntMultiplication struct {
	Left  Expression
	Right Expression
}

func (n *IntMultiplication) Type() Type {
	return n.Left.Type()
}

type IntDivision struct {
	Left  Expression
	Right Expression
}

func (n *IntDivision) Type() Type {
	return n.Left.Type()
}

type IntModulo struct {
	Left  Expression
	Right Expression
}

func (n *IntModulo) Type() Type {
	return n.Left.Type()
}

// BitwiseOp is the operator of an IntBitwise expression (ADR 0080).
type BitwiseOp int

const (
	BitAnd BitwiseOp = iota
	BitOr
	BitXor
	ShiftLeft
	ShiftRight
)

// IntBitwise is `&`, `|`, `^`, `<<` or `>>` on integers. For `&`, `|` and
// `^` both operands have the same type; a shift count may be any integer
// type. The result has the left operand's type.
type IntBitwise struct {
	Op    BitwiseOp
	Left  Expression
	Right Expression
}

func (n *IntBitwise) Type() Type {
	return n.Left.Type()
}

// IntBitNot is `~x`, the bitwise complement of an integer.
type IntBitNot struct {
	Value Expression
}

func (n *IntBitNot) Type() Type {
	return n.Value.Type()
}

type IntGreater struct {
	Left  Expression
	Right Expression
}

func (n *IntGreater) Type() Type {
	return Bool
}

type IntGreaterEqual struct {
	Left  Expression
	Right Expression
}

func (n *IntGreaterEqual) Type() Type {
	return Bool
}

type IntLess struct {
	Left  Expression
	Right Expression
}

func (n *IntLess) Type() Type {
	return Bool
}

type IntLessEqual struct {
	Left  Expression
	Right Expression
}

func (n *IntLessEqual) Type() Type {
	return Bool
}

type FloatAddition struct {
	Left  Expression
	Right Expression
}

func (n *FloatAddition) Type() Type {
	return n.Left.Type()
}

type Match struct {
	Pattern *Identifier
	Body    *Block
}

type OptionMatch struct {
	Subject    Expression
	Some       *Match
	None       *Block
	InnerType  Type // Pre-computed inner type of Maybe
	ResultType Type
}

func (o *OptionMatch) Type() Type {
	if o.ResultType != nil {
		return o.ResultType
	}
	return o.Some.Body.Type()
}

// SelectArmKind distinguishes the channel-multiplexing arm forms (ADR 0032).
type SelectArmKind int

const (
	SelectArmRecv SelectArmKind = iota
	SelectArmSend
	SelectArmDefault
)

// SelectArm is one arm of a Select. For recv/send arms Channel is the channel
// expression and ElemType is its element type. Recv arms may carry a Binding
// (`let name = ch.recv()`) that binds `ElemType?` in the arm body. Send arms
// carry the Value to send. The default arm has Kind SelectArmDefault.
type SelectArm struct {
	Kind     SelectArmKind
	Channel  Expression
	Binding  *Identifier
	ElemType Type
	Value    Expression
	Body     *Block
}

type Select struct {
	Arms       []SelectArm
	ResultType Type
}

func (s *Select) Type() Type {
	if s.ResultType != nil {
		return s.ResultType
	}
	return Void
}

type ConditionalMatch struct {
	Cases      []ConditionalCase
	CatchAll   *Block
	ResultType Type
}

func (c *ConditionalMatch) Type() Type {
	if c.ResultType != nil {
		return c.ResultType
	}
	if len(c.Cases) > 0 {
		return c.Cases[0].Body.Type()
	}
	if c.CatchAll != nil {
		return c.CatchAll.Type()
	}
	return Void
}

type ConditionalCase struct {
	Condition Expression // Must be type Bool
	Body      *Block
}

type FloatSubtraction struct {
	Left  Expression
	Right Expression
}

func (n *FloatSubtraction) Type() Type {
	return n.Left.Type()
}

type FloatMultiplication struct {
	Left  Expression
	Right Expression
}

func (n *FloatMultiplication) Type() Type {
	return n.Left.Type()
}

type FloatDivision struct {
	Left  Expression
	Right Expression
}

func (n *FloatDivision) Type() Type {
	return n.Left.Type()
}

type FloatGreater struct {
	Left  Expression
	Right Expression
}

func (n *FloatGreater) Type() Type {
	return Bool
}

type FloatGreaterEqual struct {
	Left  Expression
	Right Expression
}

func (n *FloatGreaterEqual) Type() Type {
	return Bool
}

type FloatLess struct {
	Left  Expression
	Right Expression
}

func (n *FloatLess) Type() Type {
	return Bool
}

type FloatLessEqual struct {
	Left  Expression
	Right Expression
}

func (n *FloatLessEqual) Type() Type {
	return Bool
}

type StrAddition struct {
	Left  Expression
	Right Expression
}

func (n *StrAddition) Type() Type {
	return Str
}

// StrLess, StrLessEqual, StrGreater and StrGreaterEqual order two strings
// byte by byte, which for UTF-8 is the order of their code points.
type StrLess struct {
	Left  Expression
	Right Expression
}

func (n *StrLess) Type() Type {
	return Bool
}

type StrLessEqual struct {
	Left  Expression
	Right Expression
}

func (n *StrLessEqual) Type() Type {
	return Bool
}

type StrGreater struct {
	Left  Expression
	Right Expression
}

func (n *StrGreater) Type() Type {
	return Bool
}

type StrGreaterEqual struct {
	Left  Expression
	Right Expression
}

func (n *StrGreaterEqual) Type() Type {
	return Bool
}

type Equality struct {
	Left, Right Expression
}

func (n *Equality) Type() Type {
	return Bool
}

type Inequality struct {
	Left, Right Expression
}

func (n *Inequality) Type() Type {
	return Bool
}

type And struct {
	Left, Right Expression
}

func (a *And) Type() Type {
	return Bool
}

type Or struct {
	Left, Right Expression
}

func (o *Or) Type() Type {
	return Bool
}

type Block struct {
	Stmts             []Statement
	DiscardFinalValue bool
	// failedFinal records that the block's final value expression failed to
	// check and already reported a diagnostic (ADR 0074).
	failedFinal bool
}

func (b *Block) Type() Type {
	if b.DiscardFinalValue {
		return Void
	}
	if b.failedFinal {
		return invalidType
	}
	if len(b.Stmts) == 0 {
		return Void
	}
	// The last statement gives the value. An empty one, a comment or a
	// statement that failed to check, is skipped; one that produces
	// nothing, such as an assignment, a declaration or a break, ends the
	// block without a value, whatever comes before it.
	for i := len(b.Stmts) - 1; i >= 0; i-- {
		switch {
		case b.Stmts[i].Expr != nil:
			return b.Stmts[i].Expr.Type()
		case b.Stmts[i].Stmt != nil || b.Stmts[i].Break:
			return Void
		}
	}
	return Void
}

type UnsafeBlock struct {
	Body       *Block
	ValueType  Type
	ResultType *Result
}

func (u *UnsafeBlock) Type() Type {
	if u.ResultType != nil {
		return u.ResultType
	}
	valueType := u.ValueType
	if valueType == nil && u.Body != nil {
		valueType = u.Body.Type()
	}
	if valueType == nil {
		valueType = Void
	}
	return MakeResult(valueType, Str)
}

func (u *UnsafeBlock) OkType() Type {
	if u.ValueType != nil {
		return u.ValueType
	}
	if u.Body != nil {
		return u.Body.Type()
	}
	return Void
}

type IfBranch struct {
	Condition Expression
	Body      *Block
}

type If struct {
	Branches   []IfBranch
	Else       *Block
	ResultType Type
}

func (i *If) Type() Type {
	// An if chain without an else has a path that produces no value, so it
	// can never be a value itself (issue #267). Before this rule, the Go
	// backend materialized the missing path as a zero value.
	if i.Else == nil {
		return Void
	}
	if i.ResultType != nil {
		return i.ResultType
	}
	if len(i.Branches) == 0 || i.Branches[0].Body == nil {
		return Void
	}
	return i.Branches[0].Body.Type()
}

type ForIntRange struct {
	Cursor string
	Index  string
	Start  Expression
	End    Expression
	Body   *Block
}

func (f ForIntRange) NonProducing() {}

type ForInStr struct {
	Cursor string
	Index  string
	Value  Expression
	Body   *Block
}

func (f ForInStr) NonProducing() {}

type ForInList struct {
	Cursor string
	Index  string
	List   Expression
	Body   *Block
	// Own marks `for own item in list`: each item is the body's to keep,
	// and the loop takes the list.
	Own bool
	// Vacate is set when the list a taking loop walks is part of another
	// value, a field or what a reference points at. It assigns an empty
	// list to that place, which the loop does as it takes the list out.
	Vacate *Reassignment
}

func (f ForInList) NonProducing() {}

type ForInMap struct {
	Key  string
	Val  string
	Map  Expression
	Body *Block
	// Own and Vacate are as on ForInList.
	Own    bool
	Vacate *Reassignment
}

func (f ForInMap) NonProducing() {}

type ForLoop struct {
	Init      *VariableDef
	Condition Expression
	Update    *Reassignment
	Body      *Block
}

func (f ForLoop) NonProducing() {}

type WhileLoop struct {
	Condition Expression
	Body      *Block
}

func (w WhileLoop) NonProducing() {}

type ForeignParameterABI uint8

const (
	ForeignParameterExact ForeignParameterABI = iota
	// ForeignParameterDescriptorValue requires a source reference but passes
	// the current slice/map descriptor value to Go (ADR 0057).
	ForeignParameterDescriptorValue
)

type Parameter struct {
	Name       string
	Type       Type
	Mutable    bool
	ForeignABI ForeignParameterABI
	// Loc is the parameter's source location when the parameter came from
	// parsed source. Zero for synthesized parameters. Used only for tooling
	// span recording.
	Loc parse.Location
	// declaredAt retains complete source provenance for diagnostics. It is zero
	// for synthesized Go, builtin, and prelude parameters.
	declaredAt SourceSpan
	// Own marks a parameter declared `own`: the function takes ownership of
	// its argument, and a caller gives a binding up with `move` (ADR 0095).
	Own bool
	// Keeps marks a parameter of a built-in method that keeps what it is
	// given, as `push` does. Without the collector a binding given to it is
	// moved without `move`, which is written only for an `own` parameter.
	Keeps bool
	// Variadic marks the final element parameter of a foreign variadic
	// callable. Calls may omit it or provide any number of repeated values of
	// Type. Ard declarations and closures remain fixed-arity.
	Variadic bool
}

type ForeignResultShape uint8

const (
	ForeignResultUnknown ForeignResultShape = iota
	ForeignResultDirect
	ForeignResultValueError
	ForeignResultErrorOnly
	ForeignResultValueBool
	// ForeignResultTuple is two or more Go results returned as one Ard tuple
	// with an element per result (ADR 0077).
	ForeignResultTuple
	// ForeignResultTupleError is three or more Go results whose last is an
	// error: the leading results form the tuple of a Result (ADR 0077).
	ForeignResultTupleError
)

type FunctionDef struct {
	Name          string
	Receiver      string
	GenericParams []string
	// LocalNamed marks a named function declared in a lexical block. Unlike a
	// top-level declaration, it is a closure value bound at its declaration.
	LocalNamed bool
	// CallGenericParams are generics introduced by this source function and
	// instantiated independently at each call. They exclude receiver and
	// enclosing-declaration generics referenced by methods and closures.
	CallGenericParams []string
	// DefaultVoidGeneric identifies a builtin adapter output that is
	// unobservable when every path returns none/error and may therefore resolve
	// to Void. User functions never set this field.
	DefaultVoidGeneric string
	// DeferCallCompleteness lets constructor adapters collect context from an
	// enclosing match, catch, or binding before the expression-boundary check.
	DeferCallCompleteness   bool
	Parameters              []Parameter
	ReturnType              Type
	ForeignResultShape      ForeignResultShape
	InferReturnTypeFromBody bool
	Mutates                 bool
	IsTest                  bool
	// Export is set for a top-level function exported to C (ADR 0092).
	Export *CExport
	// Init marks a top-level #init function, which runs before main and
	// cannot be called (ADR 0093).
	Init            bool
	Body            *Block
	Private         bool
	GenericBindings map[string]Type
	// requiredComparable records receiver or function generic parameters whose
	// use in this body requires Go's comparable constraint.
	requiredComparable map[string]SourceSpan
	invalidComparable  *comparableConstraintFailure
	// requiredCopyable records receiver or function generic parameters that
	// this body copies a value of, with where the copy is made. A type bound
	// to one of them must have a copy (ADR 0095).
	requiredCopyable map[string]SourceSpan
	// RequiredGoMethodName records an exact imported Go interface method name.
	// Unlike ordinary Ard methods, this method may not fall back to a standalone
	// helper because it must participate in a Go method set.
	RequiredGoMethodName string
	Location             parse.Location
}

// String renders the function's *type* in Ard syntax (`fn(Str) Int`), never
// its declaration name: FunctionDef doubles as a type, and synthetic names
// (`<function>`, `anon_func_0x...`) must not leak into diagnostics.
func (f FunctionDef) String() string {
	return functionTypeString(f)
}

func (f FunctionDef) get(name string) Type { return nil }

func (f FunctionDef) name() string {
	return f.Name
}

func (f *FunctionDef) Type() Type {
	return f
}

func (f FunctionDef) equal(other Type) bool {
	return equalTypes(f, other)
}

func (f FunctionDef) hasTrait(trait *Trait) bool {
	return false
}
func (f *FunctionDef) requiresComparable(name string) bool {
	if f == nil {
		return false
	}
	_, ok := f.requiredComparable[name]
	return ok
}

func (f *FunctionDef) hasGenerics() bool {
	if len(f.GenericParams) > 0 {
		return true
	}
	for _, param := range f.Parameters {
		if hasGenericsInType(param.Type) {
			return true
		}
	}
	return hasGenericsInType(f.ReturnType)
}

// FunctionCall separates the declaration selected by name/type checking from
// the call-local signature produced by generic inference. declaration is nil
// for builtin, foreign, and function-value calls that have no Ard body. A
// non-generic signature may alias its declaration; specialized signatures are
// bodyless and cannot lose declaration identity when copied.
type FunctionCall struct {
	Name string
	Args []Expression
	// ArgOrder lists the indexes of Args in the order the arguments are
	// written, which is the order they are evaluated in (ADR 0078). It is nil
	// when that is the order of Args; named arguments can make it differ.
	ArgOrder    []int
	TypeArgs    []Type
	TailSpread  bool
	declaration *FunctionDef
	signature   *FunctionDef
	// binding retains lexical symbol identity for local named function calls.
	// Module-level calls use nominal FunctionKey identity instead.
	binding    *Symbol
	ReturnType Type // Pre-computed by checker
}

// CreateCall constructs a call whose supplied definition is its static target.
// Compiler call checking uses canonical declaration pointers directly; this
// value-based constructor remains for synthetic and external checker consumers.
func CreateCall(name string, args []Expression, fn FunctionDef) *FunctionCall {
	return &FunctionCall{
		Name:        name,
		Args:        args,
		declaration: &fn,
		signature:   &fn,
		ReturnType:  fn.ReturnType,
	}
}

func (f *FunctionCall) Type() Type {
	return f.ReturnType
}

func (f *FunctionCall) Declaration() *FunctionDef {
	return f.declaration
}

func (f *FunctionCall) Signature() *FunctionDef {
	return f.signature
}

// Definition returns the call-local signature for compatibility with existing
// checker consumers. Deprecated: use Signature or Declaration explicitly.
func (f *FunctionCall) Definition() *FunctionDef {
	return f.Signature()
}

type FunctionValueCall struct {
	Callee Expression
	Args   []Expression
	// ArgOrder lists the indexes of Args in the order the arguments are
	// written, which is the order they are evaluated in (ADR 0078). It is nil
	// when that is the order of Args; named arguments can make it differ.
	ArgOrder     []int
	TailSpread   bool
	FunctionType *FunctionDef
	ReturnType   Type
}

func (f *FunctionValueCall) Type() Type {
	return f.ReturnType
}

type ModuleStructInstance struct {
	Module     string
	Property   *StructInstance
	FieldTypes map[string]Type // Pre-computed by checker
	StructType Type            // Pre-computed by checker
}

func (p *ModuleStructInstance) Type() Type {
	return p.Property._type
}

type ModuleFunctionCall struct {
	Module string
	Call   *FunctionCall
}

func (p *ModuleFunctionCall) Type() Type {
	return p.Call.Type()
}

type ForeignFunctionCall struct {
	Target             string
	Namespace          string
	Qualifier          string
	Symbol             string
	ForeignResultShape ForeignResultShape
	// TypeArgs instantiate a generic Go function. Empty for ordinary calls.
	TypeArgs []Type
	// PointerResult marks calls whose instantiated Go result is a raw pointer
	// represented as Ard `mut T` (live shared storage, not a value copy).
	PointerResult bool
	Call          *FunctionCall
}

func (p *ForeignFunctionCall) Type() Type {
	return p.Call.Type()
}

type ForeignMethodValue struct {
	Subject            Expression
	Target             string
	Namespace          string
	Qualifier          string
	Receiver           string
	Pointer            bool
	Symbol             string
	ForeignResultShape ForeignResultShape
	_type              Type
}

func (p *ForeignMethodValue) Type() Type { return p._type }

type ForeignMethodCall struct {
	Subject            Expression
	Target             string
	Namespace          string
	Qualifier          string
	Receiver           string
	Pointer            bool
	Symbol             string
	ForeignResultShape ForeignResultShape
	Call               *FunctionCall
}

func (p *ForeignMethodCall) Type() Type {
	return p.Call.Type()
}

type InterfaceConversionMode uint8

const (
	InterfaceValue InterfaceConversionMode = iota
	InterfaceOwnedPointer
	InterfaceReference
)

// InterfaceConversion preserves source ownership while converting a value to
// an existential runtime interface destination (Any or a named Go interface).
type InterfaceConversion struct {
	Value       Expression
	Destination Type
	Mode        InterfaceConversionMode
}

func (p *InterfaceConversion) Type() Type { return p.Destination }

// DiscardingFunctionCoercion adapts a value-returning function to an otherwise
// identical Void-returning function. Targets must evaluate Value once and
// synthesize a wrapper that discards each call's result.
type DiscardingFunctionCoercion struct {
	Value      Expression
	TargetType *FunctionDef
}

func (p *DiscardingFunctionCoercion) Type() Type { return p.TargetType }

type ForeignValue struct {
	Target             string
	Namespace          string
	Qualifier          string
	Symbol             string
	ValueType          Type
	Assignable         bool
	ForeignResultShape ForeignResultShape
}

func (p *ForeignValue) Type() Type {
	return p.ValueType
}

// UnsafeCast is the compiler-backed ard/unsafe::cast<T>(value) operation.
// TargetType is the requested T, including mut T when mutable access is requested.
type UnsafeCast struct {
	Value      Expression
	TargetType Type
	ReturnType Type
}

func (p *UnsafeCast) Type() Type { return p.ReturnType }

// UnsafeIsNil is the compiler-backed ard/unsafe::is_nil(value) operation.
type UnsafeIsNil struct {
	Value Expression
}

func (p *UnsafeIsNil) Type() Type { return Bool }

type ModuleSymbol struct {
	Module string
	Symbol Symbol
}

func (p *ModuleSymbol) Type() Type {
	return p.Symbol.Type
}

func (p *ModuleSymbol) Declaration() *FunctionDef {
	return p.Symbol.callableDeclaration
}

type EnumValue struct {
	Name  string
	Value int // The computed integer discriminant
}

type Enum struct {
	Name       string
	ModulePath string
	Private    bool
	Values     []EnumValue // The discriminant values for each variant
	Methods    map[string]*FunctionDef
	Traits     []*Trait
	Location   parse.Location
	Open       bool
}

func (e Enum) NonProducing() {}

func (e Enum) name() string {
	return e.Name
}

func (e Enum) Type() Type {
	return e
}
func (e Enum) String() string {
	return e.Name
}
func (e Enum) equal(other Type) bool {
	o, ok := other.(*Enum)
	if !ok {
		if tv, ok := other.(*TypeVar); ok {
			if tv.actual == nil {
				return true
			}
			return e.equal(tv.actual)
		}
		return false
	}
	if e.Name != o.Name || namedTypeOwnersDiffer(e.ModulePath, o.ModulePath) {
		return false
	}
	if len(e.Values) != len(o.Values) {
		return false
	}
	for i := range e.Values {
		if e.Values[i].Name != o.Values[i].Name || e.Values[i].Value != o.Values[i].Value {
			return false
		}
	}
	return true
}
func (e Enum) get(name string) Type {
	if method, ok := e.Methods[name]; ok {
		return method
	}
	// Check if the enum has the ToString trait
	if name == "to_str" {
		for _, trait := range e.Traits {
			if trait.Name == "ToString" {
				return &trait.methods[0]
			}
		}
	}
	return nil
}

func (e Enum) hasTrait(trait *Trait) bool {
	for _, t := range e.Traits {
		if t.equal(trait) {
			return true
		}
	}
	return false
}

type EnumVariant struct {
	enum         *Enum
	Variant      int
	EnumType     Type // Pre-computed by checker
	Discriminant int  // Pre-computed by checker
}

func (ev EnumVariant) Type() Type {
	return ev.enum
}

func (ev EnumVariant) hasTrait(trait *Trait) bool {
	return ev.enum.hasTrait(trait)
}

func (ev EnumVariant) String() string {
	return fmt.Sprintf("%s::%s", ev.enum.Name, ev.enum.Values[ev.Variant].Name)
}

type Union struct {
	Name        string
	ModulePath  string
	Types       []Type
	MemberNames []string // Declared source spelling, parallel to Types.
	Private     bool
}

func copyUnionMemberNames(union *Union) []string {
	if union == nil {
		return nil
	}
	return append([]string(nil), union.MemberNames...)
}

func (u Union) NonProducing() {}
func (u Union) String() string {
	return u.Name
}
func (u Union) get(name string) Type { return nil }

// Implement the symbol interface
func (u Union) name() string {
	return u.Name
}
func (u Union) _type() Type {
	return u
}
func (u Union) Type() Type {
	return u
}
func (u Union) equal(other Type) bool {
	return equalTypes(u, other)
}

func (u Union) hasTrait(trait *Trait) bool {
	// A union has a trait only if all of its types have that trait
	for _, t := range u.Types {
		if !t.hasTrait(trait) {
			return false
		}
	}
	return len(u.Types) > 0
}

// JSONFieldOptions is normalized JSON metadata for an Ard-owned struct field.
// The canonical StructDef owns these options; generic applications inherit
// them through their Definition.
type JSONFieldOptions struct {
	Name     string
	HasName  bool
	OmitNone bool
	Skip     bool
}

// GoFieldTag is opaque Go-backend metadata attached to an Ard-owned struct
// field. Key and Value are kept separate so the backend can quote values safely.
type GoFieldTag struct {
	Key   string
	Value string
}

type StructDef struct {
	Name       string
	ModulePath string
	Fields     map[string]Type
	// FieldOrder lists the fields in the order they are declared. The
	// canonical declaration owns it, as it does the JSON options.
	FieldOrder    []string
	JSONFields    map[string]JSONFieldOptions
	GoFieldTags   map[string][]GoFieldTag
	Self          string
	Traits        []*Trait
	GenericParams []string
	// DeclaredGenerics is true when the struct declared its generic
	// parameters explicitly (`struct Box<$T>`), giving them a defined order
	// for explicit literal type arguments.
	DeclaredGenerics bool
	TypeArgs         []Type
	// Definition points from a generic struct application to its canonical
	// declaration. Canonical declarations leave Definition nil and own the
	// field templates; applications own only their ordered TypeArgs.
	Definition *StructDef
	Private    bool
}

func (def StructDef) NonProducing() {}

func (def *StructDef) name() string {
	return def.Name
}

func (def StructDef) String() string {
	if len(def.TypeArgs) == 0 || strings.Contains(def.Name, "<") {
		return def.name()
	}
	parts := make([]string, len(def.TypeArgs))
	for i, arg := range def.TypeArgs {
		parts[i] = arg.String()
	}
	return fmt.Sprintf("%s<%s>", def.name(), strings.Join(parts, ", "))
}
func (def StructDef) get(name string) Type {
	// Struct type identity describes value shape. Method namespaces live on the
	// checked Program side table and are resolved by the checker with module context.
	field, _ := structField(&def, name)
	return field
}
func (def StructDef) equal(other Type) bool {
	return equalTypes(def, other)
}

func (def StructDef) hasGenerics() bool {
	if len(def.GenericParams) > 0 {
		return true
	}
	for _, typeArg := range def.TypeArgs {
		if hasGenericsInType(typeArg) {
			return true
		}
	}
	for _, fieldType := range structFields(&def) {
		if hasGenericsInType(fieldType) {
			return true
		}
	}
	return false
}

func (def StructDef) hasTrait(trait *Trait) bool {
	definition := canonicalStructDefinition(&def)
	for i := range definition.Traits {
		t := definition.Traits[i]
		if t.equal(trait) {
			return true
		}
	}
	return false
}

type StructInstance struct {
	Name string
	// Fields are the fields written in the literal, in the order they are
	// written, which is the order their values are evaluated in (ADR 0078).
	// A Maybe field the literal omits is absent.
	Fields     []StructFieldValue
	_type      *StructDef
	FieldTypes map[string]Type // Pre-computed by checker
	StructType Type            // Pre-computed by checker
}

func (s StructInstance) Type() Type {
	return s._type
}

// NeverCoercion records the expected value type at a use of a non-returning
// expression. The wrapped expression produces no value, but backends still
// need the destination representation to type unreachable code.
type NeverCoercion struct {
	Value      Expression
	TargetType Type
}

func (n *NeverCoercion) Type() Type { return n.TargetType }

type Panic struct {
	Message Expression
	node    *parse.FunctionCall
}

func (p Panic) GetLocation() parse.Location {
	return p.node.GetLocation()
}

func (p Panic) Type() Type {
	return neverType
}

type TryKind uint8

const (
	TryResult TryKind = iota
	TryMaybe
)

type TryOp struct {
	expr       Expression
	ok         Type
	OkType     Type
	ErrType    Type
	CatchBlock *Block
	CatchVar   string
	Kind       TryKind // Pre-computed by checker: TryResult or TryMaybe
}

func (t TryOp) Expr() Expression {
	return t.expr
}

func (t TryOp) Type() Type {
	return t.ok
}

// Symbol exposes the variable's resolved scope symbol for tooling.
func (v *Variable) Symbol() *Symbol {
	sym := v.sym
	return &sym
}
