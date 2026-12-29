package air

import "fmt"

type ModuleID int
type TypeID int
type FunctionID int
type GlobalID int
type LocalID int
type TraitID int
type ImplID int
type EmbeddedBlobID int
type EmbeddedSetID int

const (
	NoType     TypeID     = 0
	NoFunction FunctionID = -1
	NoGlobal   GlobalID   = -1
)

type EmbeddedBlob struct {
	ID     EmbeddedBlobID
	Data   []byte
	Digest string
	Direct bool
}

type EmbeddedEntry struct {
	Path string
	Blob EmbeddedBlobID
}

type EmbeddedSet struct {
	ID                   EmbeddedSetID
	OwnerPackageIdentity string
	Entries              []EmbeddedEntry
	Digest               string
}

type Program struct {
	Modules       []Module
	EmbeddedBlobs []EmbeddedBlob
	EmbeddedSets  []EmbeddedSet
	Types         []TypeInfo
	Traits        []Trait
	Impls         []Impl
	Globals       []Global
	Tests         []Test
	Functions     []Function
	Entry         FunctionID
}

// SourcePos identifies a 1-based line (and optional column) in its owning
// module's SourceFile. A zero Line means no source position is recorded.
type SourcePos struct {
	Line int32
	Col  int32
}

type Module struct {
	ID         ModuleID
	Path       string
	SourceFile string
	Imports    []ModuleID
	Types      []TypeID
	Globals    []GlobalID
	Functions  []FunctionID
}

type GlobalInitializer struct {
	Locals []Local
	Value  Expr
}

type Global struct {
	ID          GlobalID
	Module      ModuleID
	Name        string
	Type        TypeID
	Mutable     bool
	Private     bool
	Pos         SourcePos
	Initializer GlobalInitializer
}

// FunctionKind records where a function came from in the source. Lowering
// lifts anonymous and nested functions out of the bodies that contain them,
// so Program.Functions and Module.Functions hold them alongside the module's
// declared functions and methods; Kind tells them apart.
type FunctionKind uint8

const (
	// FunctionDeclared is a module-level `fn` declaration, including static
	// functions (`fn Type::name`), test functions, generic definitions, and
	// their specializations.
	FunctionDeclared FunctionKind = iota
	// FunctionMethod is a method with a receiver: an impl or trait method,
	// or one the compiler synthesizes for a builtin trait impl.
	FunctionMethod
	// FunctionClosure is an anonymous function expression (`fn(x: Int) {}`).
	FunctionClosure
	// FunctionNested is a named function declared inside a block.
	FunctionNested
)

func (k FunctionKind) String() string {
	switch k {
	case FunctionDeclared:
		return "declared"
	case FunctionMethod:
		return "method"
	case FunctionClosure:
		return "closure"
	case FunctionNested:
		return "nested"
	default:
		return fmt.Sprintf("FunctionKind(%d)", uint8(k))
	}
}

type Function struct {
	ID        FunctionID
	Module    ModuleID
	Name      string
	Kind      FunctionKind
	Signature Signature
	Locals    []Local
	Captures  []Capture
	Body      Block
	Pos       SourcePos
	IsTest    bool
	Private   bool
	// Export is set for a function C calls (ADR 0092).
	Export *Export
	// Init marks a function that runs once before main (ADR 0093).
	Init bool

	// TypeParams names the generic parameters for a generic function definition
	// (ADR 0031). When set, the function is emitted as `func Name[T any](...)`
	// and its body/signature reference TypeParam-kind types. Call sites carry
	// concrete type arguments (Expr.TypeArgs).
	TypeParams     []string
	TypeParamOwner string

	// Receiver and MethodName are set for Ard impl methods. They let targets
	// optionally expose a host-language method shape while preserving the
	// standalone function lowering used by AIR calls.
	Receiver   TypeID
	MethodName string
	// RequiredGoMethodName is set for explicit imported Go interface impls.
	// Targets must emit this exact receiver method or reject lowering; a
	// standalone helper cannot satisfy the foreign interface.
	RequiredGoMethodName string
}

// Export is a function exported to C under Name, with the C types of its
// parameters and result, such as "int32_t" or "void *".
type Export struct {
	Name   string
	Params []string
	Result string
}

type Signature struct {
	Params []Param
	Return TypeID
}

// ABIParamMode describes the host ABI projection applied to one canonical AIR
// parameter. Reference identity remains in the parameter TypeID; the mode only
// records boundary behavior that cannot be derived from that identity.
type ABIParamMode uint8

const (
	// ABIParamExact passes the canonical AIR value representation unchanged.
	ABIParamExact ABIParamMode = iota
	// ABIParamDescriptorValue requires a TypeReference to a slice/map
	// descriptor, but passes the current descriptor value to the host ABI.
	ABIParamDescriptorValue
)

type Param struct {
	Name string
	Type TypeID
	ABI  ABIParamMode
	// Own marks a parameter declared `own`: the callee takes ownership of
	// its argument (ADR 0095). Targets ignore it; the ownership checker
	// reads it.
	Own bool
	// ReadOnly marks a parameter declared `&T`: the callee cannot change
	// what it points at. A `&mut T` parameter has the same Type. Targets
	// ignore it; the ownership checker reads it.
	ReadOnly bool
}

type Local struct {
	ID      LocalID
	Name    string
	Type    TypeID
	Mutable bool
	// Reference marks a local bound to live mutable storage owned elsewhere.
	// The Go backend preserves the referent's sharing representation so
	// mutations flow through to the owner.
	Reference bool
}

type CaptureMode uint8

const (
	// CaptureValue snapshots an ordinary value when the closure is created.
	CaptureValue CaptureMode = iota
	// CaptureReference snapshots a first-class reference handle.
	CaptureReference
	// CaptureSlot captures the binding slot itself for rebinding or address use.
	CaptureSlot
)

type Capture struct {
	Name  string
	Type  TypeID
	Local LocalID
	Mode  CaptureMode
}

type Test struct {
	Name     string
	Function FunctionID
}

type TypeKind uint8

const (
	TypeVoid TypeKind = iota
	TypeInt
	TypeScalar
	TypeForeignType
	TypeFloat64
	TypeBool
	TypeByte
	TypeRune
	TypeStr
	TypeEmbeddedFS
	TypeList
	TypeSlice
	TypeFixedArray
	TypeMap
	TypeStruct
	TypeEnum
	TypeMaybe
	TypeResult
	// TypeTuple is an anonymous product of at least two element types, listed
	// in Elems (ADR 0077).
	TypeTuple
	TypeUnion
	TypeAny
	TypeFunction
	TypeChannel
	TypeReceiver
	TypeSender
	TypeTraitObject
	// TypeReference is the canonical pointer-shaped mutable-reference type.
	// Elem names the referent at every nesting position (ADR 0057).
	TypeReference
	// TypeParam is a reference to a generic type parameter inside a generic
	// definition (e.g. the `T` in `struct Partition { selected: [$T] }`). It only appears in
	// the fields/signature of a generic definition, never in a concrete value.
	TypeParam
)

type TypeInfo struct {
	ID         TypeID
	Kind       TypeKind
	Name       string
	ModulePath string
	Private    bool

	Elem   TypeID
	Length int
	Key    TypeID
	Value  TypeID
	Error  TypeID
	// Elems lists a TypeTuple's element types in order.
	Elems []TypeID

	ForeignTarget    string
	ForeignNamespace string
	ForeignQualifier string
	ForeignSymbol    string
	ForeignPointer   bool
	ForeignInterface bool
	// ForeignStruct marks a Go named type whose underlying type is a struct,
	// so a backend can spell its zero value as a composite literal.
	ForeignStruct bool

	Fields   []FieldInfo
	Variants []VariantInfo
	EnumOpen bool
	Members  []UnionMember

	Params []TypeID
	Return TypeID
	// Variadic marks the final TypeFunction parameter as a repeated element.
	// Ard declarations remain fixed-arity; this is carried by foreign callable
	// values and named Go function types.
	Variadic bool
	Trait    TraitID

	// Generic representation (ADR 0031). A generic definition sets TypeParams
	// (the parameter names) and references them via TypeParam-kind fields. A
	// concrete instantiation keeps its concrete Fields for AIR typing but also
	// records Generic (the definition's TypeID) and GenericArgs (the type
	// arguments), so the backend can emit it as `Def[args...]`.
	TypeParams        []string
	ParamOwner        string
	ParamIndex        int
	Generic           TypeID
	GenericArgs       []TypeID
	GenericComparable []bool
}

type FieldInfo struct {
	Name   string
	Type   TypeID
	Index  int
	JSON   JSONFieldInfo
	GoTags []GoFieldTag
}

// GoFieldTag carries opaque, explicitly Go-targeted struct field metadata.
type GoFieldTag struct {
	Key   string
	Value string
}

// JSONFieldInfo carries normalized, target-neutral JSON field semantics across
// the frontend/backend boundary.
type JSONFieldInfo struct {
	Name     string
	HasName  bool
	OmitNone bool
	Skip     bool
}

type VariantInfo struct {
	Name         string
	Discriminant int
}

type UnionMember struct {
	Type TypeID
	Tag  uint32
	Name string
}

type Trait struct {
	ID                  TraitID
	Name                string
	ModulePath          string
	Private             bool
	BuiltinError        bool
	GoInterfaceFallback bool
	Methods             []TraitMethod
}

type TraitMethod struct {
	Name      string
	Mutates   bool
	Signature Signature
}

type Impl struct {
	ID      ImplID
	Trait   TraitID
	ForType TypeID
	Methods []FunctionID
}
