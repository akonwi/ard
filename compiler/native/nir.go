// Package native is the Ard native target: it lowers AIR to machine code
// without the Go toolchain or runtime.
//
// The pipeline is AIR → NIR → emitter. NIR (this file) is a small, low-level
// IR in which everything Ard leaves to its host is explicit: data layouts,
// heap allocation, closure environments, dispatch tables, and runtime calls.
// It has typed temporaries, flat three-address instructions, and structured
// control flow. An emitter only has to spell NIR in its output language, so
// the choice of code generator stays independent of Ard's semantics.
package native

// Kind classifies a NIR type.
type Kind uint8

const (
	KindI8 Kind = iota
	KindI16
	KindI32
	KindI64
	KindU8
	KindU16
	KindU32
	KindU64
	KindF32
	KindF64
	// KindPtr is an untyped address. Loads and stores name the pointee type.
	KindPtr
	// KindStruct is a product type with named fields laid out in order.
	KindStruct
	// KindUnion overlays its fields at offset zero.
	KindUnion
	// KindArray is Len inline elements of Elem. Array types are named.
	KindArray
)

// Type is a NIR type. Types are interned by the lowerer: two types are the
// same type exactly when their pointers are equal.
type Type struct {
	Kind   Kind
	Name   string // aggregate types only; unique within a program
	Fields []Field
	Elem   *Type
	Len    int
	// Runtime marks a struct declared by the runtime header rather than the
	// generated program.
	Runtime bool
	// Box is set on a Maybe that holds its value behind a pointer: its
	// value field is an address, and Box is the type of what is there. A
	// type that contains itself does so through such a Maybe, which gives
	// it a size.
	Box *Type
}

type Field struct {
	Name string
	Type *Type
}

func (t *Type) IsInt() bool { return t.Kind <= KindU64 }

func (t *Type) IsSigned() bool { return t.Kind <= KindI64 }

func (t *Type) IsFloat() bool { return t.Kind == KindF32 || t.Kind == KindF64 }

func (t *Type) IsAggregate() bool {
	return t.Kind == KindStruct || t.Kind == KindUnion || t.Kind == KindArray
}

// HoldsPointers reports whether a value of the type can contain an address.
// Storage for a type that cannot is allocated as a leaf, which the collector
// never scans.
func (t *Type) HoldsPointers() bool {
	switch t.Kind {
	case KindPtr:
		return true
	case KindStruct, KindUnion:
		for _, field := range t.Fields {
			if field.Type.HoldsPointers() {
				return true
			}
		}
		return false
	case KindArray:
		return t.Elem.HoldsPointers()
	default:
		return false
	}
}

// Bits is the width of an integer or float type.
func (t *Type) Bits() int {
	switch t.Kind {
	case KindI8, KindU8:
		return 8
	case KindI16, KindU16:
		return 16
	case KindI32, KindU32, KindF32:
		return 32
	default:
		return 64
	}
}

func (t *Type) String() string {
	switch t.Kind {
	case KindI8:
		return "i8"
	case KindI16:
		return "i16"
	case KindI32:
		return "i32"
	case KindI64:
		return "i64"
	case KindU8:
		return "u8"
	case KindU16:
		return "u16"
	case KindU32:
		return "u32"
	case KindU64:
		return "u64"
	case KindF32:
		return "f32"
	case KindF64:
		return "f64"
	case KindPtr:
		return "ptr"
	default:
		return t.Name
	}
}

// Temp names a function-local variable. Temps are mutable, not SSA: an
// instruction may write a temp that already holds a value.
type Temp int

const NoTemp Temp = -1

// Op is a NIR instruction opcode.
type Op uint8

const (
	// OpConstInt: Dst = Int (of Dst's integer or pointer type).
	OpConstInt Op = iota
	// OpConstFloat: Dst = Float.
	OpConstFloat
	// OpConstStr: Dst (an ard_str) = the static bytes Str.
	OpConstStr
	// OpZero: Dst = the all-zero value of its type.
	OpZero
	// OpCopy: Dst = A.
	OpCopy
	// OpBin: Dst = A <Bin> B. Operands share a type.
	OpBin
	// OpCmp: Dst (u8) = A <Cmp> B.
	OpCmp
	// OpNeg: Dst = -A. OpNot: Dst = !A (u8). OpBitNot: Dst = ^A.
	OpNeg
	OpNot
	OpBitNot
	// OpConv: Dst = A converted to Dst's scalar type, as C converts.
	OpConv
	// OpGetField: Dst = A.Fields[Index] where A is a struct or union temp.
	OpGetField
	// OpSetField: Dst.Fields[Index] = A where Dst is a struct or union temp.
	OpSetField
	// OpLoad: Dst = *(Dst's type *)A.
	OpLoad
	// OpStore: *(B's type *)A = B.
	OpStore
	// OpFieldAddr: Dst = &((Type *)A)->Fields[Index].
	OpFieldAddr
	// OpElemAddr: Dst = (Type *)A + B.
	OpElemAddr
	// OpAddrOf: Dst = the address of temp A. The address must not outlive
	// the function; escaping storage is heap-allocated by the lowerer.
	OpAddrOf
	// OpFuncAddr: Dst = the address of function Sym.
	OpFuncAddr
	// OpGlobalAddr: Dst = the address of global Sym.
	OpGlobalAddr
	// OpCall: Dst = Sym(Args...). Dst is NoTemp for a void call.
	OpCall
	// OpCallPtr: Dst = ((Sig)A)(Args...).
	OpCallPtr
	// OpSizeOf: Dst = sizeof(Type).
	OpSizeOf
	// OpIf runs Then when A is non-zero, otherwise Else.
	OpIf
	// OpLoop runs Then forever; OpBreak leaves the nearest enclosing loop.
	OpLoop
	OpBreak
	// OpReturn returns A, or nothing when A is NoTemp.
	OpReturn
	// OpUnreachable marks a point control never reaches.
	OpUnreachable
)

type BinOp uint8

const (
	BinAdd BinOp = iota
	BinSub
	BinMul
	// BinDiv and BinRem have C semantics. The lowerer routes signed integer
	// division through the runtime and guards unsigned division by zero.
	BinDiv
	BinRem
	BinAnd
	BinOr
	BinXor
	BinShl
	BinShr
)

type CmpOp uint8

const (
	CmpEq CmpOp = iota
	CmpNe
	CmpLt
	CmpLe
	CmpGt
	CmpGe
)

// Sig is a function signature. Ret is nil for a function returning nothing.
type Sig struct {
	Params []*Type
	Ret    *Type
}

type Instr struct {
	Op    Op
	Dst   Temp
	A, B  Temp
	Args  []Temp
	Int   int64
	Float float64
	Str   string
	Sym   string
	Index int
	Bin   BinOp
	Cmp   CmpOp
	Type  *Type
	Sig   *Sig
	Then  []Instr
	Else  []Instr
	// Line is the 1-based Ard source line, or 0 when unknown.
	Line int32
}

type Func struct {
	Name   string
	Sig    Sig
	Params []Temp
	Temps  []*Type
	Body   []Instr
	// SourceFile is the Ard file the function was lowered from, if any.
	SourceFile string
	// Comment names the Ard declaration for readers of emitted code.
	Comment string
	// GivesWay is set for a function written in Ard: at the end of each
	// pass of one of its loops, its fiber gives way to one that has waited
	// long for the thread. A function the compiler writes itself is called
	// by the runtime where a fiber has to stay on its thread, and its loops
	// stop for the collector only.
	GivesWay bool
}

type Global struct {
	Name string
	Type *Type
	// Data initializes a read-only global made of pointers to functions, as
	// dispatch tables are. Zero-initialized when empty.
	Funcs []string
}

// Extern declares a runtime function generated code may call.
type Extern struct {
	Name string
	Sig  Sig
	// NoReturn marks functions that never return.
	NoReturn bool
}

// Table is read-only data in the program: the items of a list or a map
// that is written out in the source with nothing but constants in it. The
// program copies them from here when it makes the list or map, where it
// would otherwise run a line of code for each.
type Table struct {
	Name string
	// Func names the one function that reads the table.
	Func string
	// Elem is the type of one item: a number or a string.
	Elem *Type
	// One of these holds the items, by what Elem is.
	Ints   []int64
	Floats []float64
	Strs   []string
}

// Blob is the content of a file the program embeds, held as read-only
// bytes under a name.
type Blob struct {
	Name string
	Data []byte
}

// EmbedSet is a set of embedded files: a read-only table of
// `ard_embed_entry`, one for each file, in order of path.
type EmbedSet struct {
	Name    string
	Entries []EmbedEntry
}

// EmbedEntry is one file of a set: its path from the root of the set and
// the blob that holds its content.
type EmbedEntry struct {
	Path string
	Blob string
	Size int
}

type Program struct {
	// Types lists every struct and union type in dependency order: a type
	// appears after each type it holds by value.
	Types   []*Type
	Globals []Global
	Tables  []*Table
	// Blobs and EmbedSets are the files the program embeds.
	Blobs     []Blob
	EmbedSets []EmbedSet
	Funcs     []*Func
	Externs   []Extern
	// CExterns are the functions of the C files made for the program's C
	// imports, and C those files (ADR 0136).
	CExterns []Extern
	C        []*CUnit
	// Init runs once before Entry, or the tests, to set the module-level
	// bindings and call the #init functions.
	Init string
	// Entry is the function called for the program's main.
	Entry string
	// Tests is nil for a program with a main. For one that runs tests in
	// its place it names the test functions, in the order they are run and
	// known by, and TestResult is what each returns: a result with an `ok`
	// flag and a string `error`.
	Tests      []string
	TestResult *Type
	// RootsGlobal names the global holding every Ard module-level binding;
	// the collector scans it.
	RootsGlobal string
	// UsesC is set for a program that imports C, which holds its main fiber
	// on the process's first thread, and CExports when C may call it back
	// (ADR 0137).
	UsesC, CExports bool
	// Exports are the functions C calls.
	Exports []CExport
	// MbedTLS is how much of Mbed TLS the program is built with: as much
	// as the runtime's functions over it that it calls need (mbedtls.go).
	MbedTLS MbedTLSPart
}
