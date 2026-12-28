package interp

import (
	"reflect"

	"github.com/akonwi/ard/compiler/air"
)

// Op is a bytecode opcode for the Ard AIR VM.
type Op uint8

const (
	// Constants & stack
	OpConstVoid Op = iota
	OpConstInt     // push IntVal(int64(A))
	OpConstBool    // push BoolVal(A != 0)
	OpConst        // push ConstPool[A]
	OpPop          // discard top of stack
	OpDup          // duplicate top of stack
	OpSwap         // swap top two stack values

	// Locals & globals
	OpLoadLocal     // push stack[base+A]
	OpStoreLocal    // stack[base+A] = CloneValue(pop())
	OpStoreLocalRaw // stack[base+A] = pop() (no clone; for primitives/internal temps)
	OpAllocBox      // stack[base+A] = RefVal(new(Value))
	OpLoadBox       // push *stack[base+A].RefPtr()
	OpStoreBox      // *stack[base+A].RefPtr() = CloneValue(pop())
	OpLoadGlobal    // push globals[A]
	OpStoreGlobal   // globals[A] = CloneValue(pop())

	// References
	OpAddrLocal  // push stack[base+A] (already a ValRef boxed local)
	OpBoxFresh   // top -> RefVal(&top)
	OpDeref      // top -> *top.RefPtr()
	OpSetPointee // val = pop(); ref = pop(); *ref.RefPtr() = CloneValue(val)
	OpFieldAddr  // ref_or_struct = pop(); push RefVal(&struct.Fields[A])
	OpElemAddr   // idx = pop(); list = pop(); push a reference to the element, stopping when idx is out of range

	// Arithmetic & bitwise (Int)
	OpIntAdd
	OpIntSub
	OpIntMul
	OpIntDiv
	OpIntMod
	OpIntNeg
	OpIntBitAnd
	OpIntBitOr
	OpIntBitXor
	OpIntShl
	OpIntShr
	OpIntBitNot

	// Arithmetic (Float)
	OpFloatAdd
	OpFloatSub
	OpFloatMul
	OpFloatDiv
	OpFloatNeg

	// Comparisons & boolean
	OpEq
	OpNotEq
	OpLt
	OpLte
	OpGt
	OpGte
	OpFloatLt
	OpFloatLte
	OpFloatGt
	OpFloatGte
	OpStrLt
	OpStrLte
	OpStrGt
	OpStrGte
	OpNot

	// Fused superinstructions for fast loops & recursion
	OpAddIntConst         // top.Num += int64(A)
	OpSubIntConst         // top.Num -= int64(A)
	OpMulIntConst         // top.Num *= int64(A)
	OpModIntConst         // top.Num %= int64(A)
	OpIncLocal            // stack[base+A].Num += int64(B)
	OpAddToLocal          // stack[base+A].Num += pop().Num
	OpLoadLocalSubConst   // push IntVal(stack[base+A].Num - int64(B))
	OpJumpIfLocalGteLocal // if stack[base+A].Num >= stack[base+B].Num { pc = C }
	OpJumpIfLocalGtConst  // if stack[base+A].Num > int64(B) { pc = C }

	// Control flow
	OpJump        // pc = A
	OpJumpIfFalse // if !pop().Bool() { pc = A }
	OpJumpIfTrue  // if pop().Bool() { pc = A }
	OpCall        // call Funcs[A] with B args
	OpCallClosure // call closure with A args (closure is below args on stack)
	OpCallTrait   // call trait method slot B with A args (trait obj is below args)
	OpCallForeign // call ForeignCalls[A] with B args
	OpDefer       // register an out-of-line cleanup at A
	OpReturn      // return top of stack
	OpPanic       // panic with message on top of stack

	// Strings & conversions
	OpStrConcat
	OpToStr
	OpToInt
	OpToF64
	OpStrSize
	OpStrIsEmpty
	OpStrContains
	OpStrReplace
	OpStrReplaceAll
	OpStrStartsWith
	OpStrEndsWith
	OpStrTrim
	// OpStrOp is one of the newer operations on strings: A is its place in
	// strOps, C is how many operands it takes, and B, for reading and
	// writing a number, says what kind of number: see numberShape.
	OpStrOp
	// OpListWrite: text = pop(); listRef = pop(); add the text's bytes.
	OpListWrite
	// OpMath is an operation of `ard/math`: A is its place in mathOps, B
	// is 1 when the operands are floats, C is how many operands it takes.
	OpMath
	OpStrAt
	OpStrSlice
	OpStrBytes
	OpStrRunes

	// Structs & tuples
	OpMakeStruct // pop B field values in order, push StructVal{TypeID: A}
	OpGetField   // top = top.(struct or ref-to-struct).Fields[A]
	OpSetField   // val = pop(); target = pop(); target.Fields[A] = CloneValue(val)
	OpMakeTuple  // pop A elems, push TupleVal
	OpTupleElem  // top = top.(*TupleVal).Elems[A]

	// Lists
	OpMakeList      // pop A elems, push ListVal; B != 0 makes a fixed-size array
	OpMakeListSized // count = pop().Num; push ListVal of length count with zero of type A
	OpListAt        // idx = pop(); list = pop(); push list.Elems[idx]
	OpListAtChecked // idx = pop(); list = pop(); push Some(elem) or None
	OpListSlice     // end = pop(); start = pop(); list = pop(); push sliced ListVal
	OpListSize      // top = IntVal(len(list.Elems))
	OpListIsEmpty   // top = BoolVal(len(list.Elems) == 0)
	OpListPush      // val = pop(); listRef = pop(); append
	OpListPrepend   // val = pop(); listRef = pop(); prepend
	OpListSet       // val = pop(); idx = pop(); listRef = pop(); set
	OpListStore     // val = pop(); idx = pop(); listRef = pop(); store, stopping when idx is out of range
	OpListSwap      // j = pop(); i = pop(); listRef = pop(); swap
	OpListTruncate  // to = pop(); listRef = pop(); clamp, zero tail, shrink len keeping cap
	OpListPop       // listRef = pop(); push Some(last) or None, and take it off the list
	OpListAppend    // end = pop(); start = pop(); items = pop(); listRef = pop(); push the new size
	OpListReserve   // count = pop(); listRef = pop(); make room, which is nothing here
	OpListSort      // cmp = pop(); listRef = pop(); sort using closure cmp
	OpListToList    // copy list
	OpDeepCopy      // replace the top of the stack with a deep copy (`.copy()`)

	// Maps
	OpMakeMap     // pop A key/value pairs (2*A values), push MapVal
	OpMapGet      // key = pop(); m = pop(); push Some(val) or None
	OpMapSet      // val = pop(); key = pop(); m = pop(); set
	OpMapHas      // key = pop(); m = pop(); push BoolVal
	OpMapDelete   // key = pop(); m = pop(); delete
	OpMapKeys     // top = ListVal of keys
	OpMapSize     // top = IntVal(len(m.Entries))
	OpMapIterInit // m = pop(); push MapIter{keys, vals, idx: 0}
	OpMapIterNext // iter = stack[base+A]; if done jump B; else store key->C, val->C+1... (we use dedicated locals)

	// Closures, Unions, Traits, Enums
	OpMakeClosure     // spec = ClosureSpecs[A]; capture B locals from stack
	OpFunctionRef     // push ClosureVal{FnID: A}
	OpUnionWrap       // top = UnionVal(uint32(A), pop())
	OpUnionUnwrap     // top = *top.Obj.(*Value)
	OpTraitUpcast     // top = TraitObjVal{TraitID: A, ImplID: B, Value: pop()}
	OpTraitRefProject // top = TraitObjVal{TraitID: A, ImplID: B, Ref: pop().RefPtr()}

	// Maybe & Result
	OpMakeMaybeSome
	OpMakeMaybeNone
	OpMaybeIsSome
	OpMaybeIsNone
	OpMaybeUnwrap // top = *top.Obj.(*Value)
	OpMaybeExpect // msg = pop(); m = pop(); if none panic(msg) else push val
	OpMaybeOr     // fallback = pop(); m = pop(); if some push val else push fallback
	OpMaybeSet    // val = pop(); ref = pop(); *ref = Some(val)
	OpMaybeClear  // ref = pop(); *ref = None

	OpMakeResultOk
	OpMakeResultErr
	OpMakeError
	OpResultIsOk
	OpResultIsErr
	OpResultUnwrap // top = *top.Obj.(*Value)
	OpResultExpect // msg = pop(); r = pop(); if err panic(msg) else push val
	OpResultOr     // fallback = pop(); r = pop(); if ok push val else push fallback

	// Match test helpers (peek top of stack without popping, push bool)
	OpTestIntRange // test top.Num in [ConstPool[A].Num, ConstPool[B].Num]; jump C if false
	OpTestStr      // peek top.Str == ConstPool[A].Str -> jump B if false
	OpTestNumEq    // peek top.Num == int64(A) -> jump B if false (for bool, enum, union tag, maybe isSome, result isOk)
)

// Concurrency instructions are appended to preserve the original opcode values.
const (
	OpAsyncStart Op = OpTestNumEq + 1 + iota
	OpMakeChannel
	OpChannelRead // snapshot channel handle through a reference, if any
	OpCopyValue   // snapshot a value operand without breaking explicit references
	OpChannelSend
	OpChannelRecv
	OpChannelClose
	OpSelect    // pop all spec operands, dispatch to selected arm, push Maybe if bound
	OpSaveStack // save current stack height relative to the frame in local A
	OpBreak     // restore stack height saved in local B, then jump to A
)

// OpMapGetOr performs a map lookup; unrestricted runs jump to A on a raw
// scalar hit, or drop the operands and jump to the fallback at B on a miss.
// Restricted runs behave exactly like OpMapGet and fall through.
const OpMapGetOr Op = OpBreak + 1

// Inst is a compact 16-byte bytecode instruction.
type Inst struct {
	Op Op
	A  int32
	B  int32
	C  int32
}

// ClosureSpec describes how to construct a closure at runtime.
type ClosureSpec struct {
	FnID          air.FunctionID
	CaptureLocals []air.LocalID
	CaptureModes  []air.CaptureMode
	TypeArgs      []air.TypeID
}

// ForeignCallSpec describes a resolved call to a host Go function.
type ForeignCallSpec struct {
	Namespace   string
	Symbol      string
	ResultShape air.ForeignResultShape
	HasSpread   bool
	Fn          HostFunc
}

// BytecodeFunc is a compiled Ard function.
type BytecodeFunc struct {
	ID           air.FunctionID
	Name         string
	NumParams    int
	NumLocals    int
	CaptureStart int // local index where captures are stored, or explicit CaptureSlots
	CaptureSlots []air.LocalID
	captureModes []air.CaptureMode
	BoxedLocals  []bool
	Code         []Inst
	callsArd     bool // may push a frame on the current VM
}

type jsonCall struct {
	schema *jsonSchema
	decode bool
}

// BytecodeProgram is an immutable compiled bytecode program ready for execution.
type BytecodeProgram struct {
	usesConcurrency bool
	recordTypes     map[recordKey]reflect.Type
	contextCalls    map[int32]contextHostFunc
	jsonCalls       map[int32]jsonCall
	selectSpecs     []selectSpec
	typeArguments   [][]air.TypeID
	hasDefers       bool
	AIR             *air.Program
	Funcs           []BytecodeFunc
	FuncByName      map[string]air.FunctionID
	Entry           air.FunctionID
	Consts          []Value
	ClosureSpecs    []ClosureSpec
	ForeignCalls    []ForeignCallSpec
	Impls           []air.Impl
	NumGlobals      int
	GlobalInits     []*BytecodeFunc
}
