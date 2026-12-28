package interp

import (
	"context"
	"errors"
	"fmt"
	"sort"
	"strconv"
	"strings"
	"sync/atomic"
	"unicode/utf8"

	"github.com/akonwi/ard/compiler/air"
)

type callFrame struct {
	types []air.TypeID
	fn    *BytecodeFunc
	pc    int
	base  int
}

type mapIter struct {
	keys []Value
	vals []Value
	idx  int
}

type vmPanicError struct {
	msg string
}

func (e *vmPanicError) Error() string { return "panic: " + e.msg }

type instructionBudget struct{ remaining atomic.Uint64 }

func newExecutionControl(ctx context.Context, limit uint64) *executionControl {
	control := &executionControl{ctx: ctx}
	if limit != 0 {
		control.budget = new(instructionBudget)
		control.budget.remaining.Store(limit)
	}
	return control
}

type executionControl struct {
	ctx    context.Context
	budget *instructionBudget // shared by root and workers, nil means unlimited
	tasks  *taskScope
	memory *memoryBudget
}

// Use only the standard non-cancellable contexts for the shortcut. Probing
// Done could allocate a channel or call host code even on the slow path.
func (c *executionControl) allowsMapFallbackShortcut() bool {
	return c == nil || (c.budget == nil && c.memory == nil &&
		(c.ctx == context.Background() || c.ctx == context.TODO()))
}

func interrupted(r any) bool {
	switch r {
	case ErrStepLimit, ErrMemoryLimit, context.Canceled, context.DeadlineExceeded:
		return true
	}
	err, ok := r.(error)
	return ok && errors.Is(err, ErrMemoryLimit)
}

func (c *executionControl) step(tick uint8) {
	if tick == 0 {
		if err := c.ctx.Err(); err != nil {
			panic(err)
		}
	}
	if c.budget != nil {
		remaining := &c.budget.remaining
		for {
			n := remaining.Load()
			if n == 0 {
				panic(ErrStepLimit)
			}
			if remaining.CompareAndSwap(n, n-1) {
				break
			}
		}
	}
}

// VM executes a compiled BytecodeProgram.
type VM struct {
	initialTypes []air.TypeID
	prog         *BytecodeProgram
	stack        []Value
	frames       []callFrame
	globals      []Value
	inited       bool
	control      *executionControl
}

// NewVM creates a VM instance for prog.
func NewVM(prog *BytecodeProgram) *VM {
	return newVM(prog, nil, nil)
}

const initialCompactStack = 512
const entryStackHeadroom = 256

func (p *BytecodeProgram) canStartCompact(id air.FunctionID) bool {
	// A leaf entry may still grow its operand stack, but it cannot grow
	// the call stack. Globals and async use keep their original sizing.
	entry := &p.Funcs[id]
	return p.NumGlobals == 0 && !p.usesConcurrency && !entry.callsArd &&
		entry.NumLocals <= initialCompactStack-entryStackHeadroom
}

func newVM(prog *BytecodeProgram, control *executionControl, parent *VM) *VM {
	return newVMWithStack(prog, control, parent, false)
}

func newVMWithStack(prog *BytecodeProgram, control *executionControl, parent *VM, compact bool) *VM {
	stackSize, frameCapacity := initialStackSize, initialFrameCapacity
	if compact || (control != nil && control.memory != nil) {
		// Preserve the existing capacities and charges for memory limits.
		stackSize, frameCapacity = initialCompactStack, 32
	}
	control.allocate(memoryObject)
	control.allocateItems(uint64(frameCapacity), memoryFrame)
	stack := control.allocValues(stackSize)
	var globals []Value
	if parent == nil {
		globals = control.allocValues(prog.NumGlobals)
	} else {
		globals = parent.globals
	}
	return &VM{prog: prog, stack: stack, frames: make([]callFrame, 0, frameCapacity), globals: globals, control: control}
}

func (vm *VM) initGlobals() error {
	if vm.inited {
		return nil
	}
	vm.inited = true
	for i, initFn := range vm.prog.GlobalInits {
		v, err := vm.run(initFn, nil, nil)
		if err != nil {
			return err
		}
		vm.globals[i] = vm.control.cloneValue(v)
	}
	return nil
}

// RunEntry executes the program's entry function (`main`).
func (vm *VM) RunEntry() (Value, error) {
	if vm.prog.Entry == air.NoFunction {
		return VoidVal(), fmt.Errorf("program has no entry function")
	}
	return vm.runTop(&vm.prog.Funcs[vm.prog.Entry], nil)
}

// CallByName calls a top-level declared function by name.
func (vm *VM) CallByName(name string, args ...Value) (Value, error) {
	fnID, ok := vm.prog.FuncByName[name]
	if !ok {
		return VoidVal(), fmt.Errorf("function %q not found", name)
	}
	return vm.runTop(&vm.prog.Funcs[fnID], args)
}

func (vm *VM) run(entry *BytecodeFunc, args []Value, captures []Value) (retVal Value, retErr error) {
	defer func() {
		if r := recover(); r != nil {
			switch e := r.(type) {
			case error:
				retErr = fmt.Errorf("Ard execution: %w", e)
			default:
				retErr = fmt.Errorf("Ard execution panic: %v", r)
			}
		}
	}()

	return vm.exec(entry, args, captures), nil
}

func (vm *VM) ensureStack(needed int) {
	if needed <= len(vm.stack) {
		return
	}
	newCap := len(vm.stack)
	for newCap < needed {
		if newCap > int(^uint(0)>>1)/2 {
			newCap = needed
			break
		}
		newCap = max(1, newCap*2)
	}
	grown := vm.control.allocValues(newCap)
	copy(grown, vm.stack)
	vm.stack = grown
}

func (vm *VM) setupFrameLocals(stack []Value, base int, fn *BytecodeFunc, args []Value, captures []Value) {
	for i, a := range args {
		stack[base+i] = vm.control.cloneValue(a)
	}
	vm.initializeSlots(stack, base, fn, len(args), captures)
}

func (vm *VM) initializeSlots(stack []Value, base int, fn *BytecodeFunc, argc int, captures []Value) {
	if len(fn.BoxedLocals) != 0 {
		for i, boxed := range fn.BoxedLocals {
			if boxed {
				cell := vm.control.allocValue()
				if i < argc {
					*cell = stack[base+i]
				}
				stack[base+i] = RefVal(cell)
			}
		}
	}
	for i, slot := range fn.CaptureSlots {
		value := captures[i]
		if len(fn.BoxedLocals) != 0 && fn.BoxedLocals[slot] && fn.captureModes[i] != air.CaptureSlot {
			*stack[base+int(slot)].RefPtr() = vm.control.cloneValue(value)
		} else {
			stack[base+int(slot)] = value
		}
	}
}

func (vm *VM) exec(entry *BytecodeFunc, args []Value, captures []Value) Value {
	return vm.execute(entry, args, captures, 0, nil, vm.initialTypes)
}

type cleanup struct {
	types     []air.TypeID
	fn        *BytecodeFunc
	pc, depth int
	locals    []Value
}

func (vm *VM) execute(entry *BytecodeFunc, args, captures []Value, start int, saved []Value, types []air.TypeID) Value {
	vm.ensureStack(entry.NumLocals + entryStackHeadroom)
	stack := vm.stack
	frames := vm.frames[:0]
	consts := vm.prog.Consts
	funcs := vm.prog.Funcs
	globals := vm.globals
	impls := vm.prog.Impls
	closureSpecs := vm.prog.ClosureSpecs
	foreignCalls := vm.prog.ForeignCalls

	base := 0
	if saved != nil {
		copy(stack, saved)
	} else if len(args) > 0 || len(captures) > 0 || entry.BoxedLocals != nil {
		vm.setupFrameLocals(stack, base, entry, args, captures)
	}
	sp := base + entry.NumLocals
	fn := entry
	code := fn.Code
	pc := start

	var cleanups []cleanup
	var cleanupVM *VM
	runCleanup := func(c cleanup) {
		if cleanupVM == nil {
			cleanupVM = newVM(vm.prog, vm.control, vm)
		}
		cleanupVM.execute(c.fn, nil, nil, c.pc, c.locals, c.types)
	}
	if vm.prog.hasDefers {
		defer func() {
			failure := recover()
			// A resource interruption is terminal; cleanup cannot extend its budget.
			for len(cleanups) > 0 && !interrupted(failure) {
				last := cleanups[len(cleanups)-1]
				cleanups = cleanups[:len(cleanups)-1]
				func() {
					defer func() {
						if next := recover(); next != nil {
							failure = next
						}
					}()
					runCleanup(last)
				}()
			}
			if failure != nil {
				panic(failure)
			}
		}()
	}

	control := vm.control
	var tick uint8
	for {
		if control != nil {
			control.step(tick)
			tick++
		}
		if sp+2 > len(stack) {
			vm.ensureStack(sp + 2)
			stack = vm.stack
		}
		inst := code[pc]
		pc++
		switch inst.Op {
		case OpConstVoid:
			stack[sp] = Value{Kind: ValVoid}
			sp++
		case OpConstInt:
			stack[sp] = Value{Kind: ValInt, Num: int64(inst.A)}
			sp++
		case OpConstBool:
			stack[sp] = Value{Kind: ValBool, Num: int64(inst.A)}
			sp++
		case OpConst:
			stack[sp] = consts[inst.A]
			sp++
		case OpPop:
			sp--
		case OpDup:
			stack[sp] = stack[sp-1]
			sp++
		case OpSwap:
			stack[sp-1], stack[sp-2] = stack[sp-2], stack[sp-1]

		case OpLoadLocal:
			stack[sp] = stack[base+int(inst.A)]
			sp++
		case OpStoreLocal:
			sp--
			stack[base+int(inst.A)] = vm.control.cloneValue(stack[sp])
		case OpStoreLocalRaw:
			sp--
			stack[base+int(inst.A)] = stack[sp]
		case OpAllocBox:
			stack[base+int(inst.A)] = RefVal(vm.control.allocValue())
		case OpLoadBox:
			stack[sp] = *stack[base+int(inst.A)].Obj.(*Value)
			sp++
		case OpStoreBox:
			sp--
			vm.control.assignValue(stack[base+int(inst.A)].RefPtr(), stack[sp])
		case OpLoadGlobal:
			stack[sp] = globals[inst.A]
			sp++
		case OpStoreGlobal:
			sp--
			vm.control.assignValue(&globals[inst.A], stack[sp])

		case OpAddrLocal:
			stack[sp] = stack[base+int(inst.A)]
			sp++
		case OpBoxFresh:
			v := vm.control.cloneValue(stack[sp-1])
			cell := vm.control.allocValue()
			*cell = v
			stack[sp-1] = RefVal(cell)
		case OpDeref:
			stack[sp-1] = *stack[sp-1].Obj.(*Value)
		case OpSetPointee:
			sp -= 2
			vm.control.assignValue(stack[sp].RefPtr(), stack[sp+1])
		case OpFieldAddr:
			target := stack[sp-1]
			if target.Kind == ValRef {
				target = *target.Obj.(*Value)
			}
			sv := target.Obj.(*StructVal)
			stack[sp-1] = RefVal(&sv.Fields[inst.A])
		case OpElemAddr:
			sp--
			l := stack[sp-1].Deref().Obj.(*ListVal)
			idx := int(stack[sp].Num)
			if idx < 0 || idx >= len(l.Elems) {
				control.panicArd(indexOutOfRange(idx, len(l.Elems)))
			}
			stack[sp-1] = RefVal(&l.Elems[idx])

		// Int arithmetic
		case OpIntAdd:
			sp--
			stack[sp-1].Num += stack[sp].Num
		case OpIntSub:
			sp--
			stack[sp-1].Num -= stack[sp].Num
		case OpIntMul:
			sp--
			stack[sp-1].Num *= stack[sp].Num
		case OpIntDiv:
			sp--
			if stack[sp].Num == 0 {
				control.panicArd("integer divide by zero")
			}
			stack[sp-1].Num /= stack[sp].Num
		case OpIntMod:
			sp--
			if stack[sp].Num == 0 {
				control.panicArd("integer divide by zero")
			}
			stack[sp-1].Num %= stack[sp].Num
		case OpIntNeg:
			stack[sp-1].Num = -stack[sp-1].Num
		case OpIntBitAnd:
			sp--
			stack[sp-1].Num &= stack[sp].Num
		case OpIntBitOr:
			sp--
			stack[sp-1].Num |= stack[sp].Num
		case OpIntBitXor:
			sp--
			stack[sp-1].Num ^= stack[sp].Num
		case OpIntShl:
			sp--
			stack[sp-1].Num <<= uint(stack[sp].Num)
		case OpIntShr:
			sp--
			stack[sp-1].Num >>= uint(stack[sp].Num)
		case OpIntBitNot:
			stack[sp-1].Num = ^stack[sp-1].Num

		// Float arithmetic
		case OpFloatAdd:
			sp--
			stack[sp-1] = FloatVal(stack[sp-1].Float() + stack[sp].Float())
		case OpFloatSub:
			sp--
			stack[sp-1] = FloatVal(stack[sp-1].Float() - stack[sp].Float())
		case OpFloatMul:
			sp--
			stack[sp-1] = FloatVal(stack[sp-1].Float() * stack[sp].Float())
		case OpFloatDiv:
			sp--
			stack[sp-1] = FloatVal(stack[sp-1].Float() / stack[sp].Float())
		case OpFloatNeg:
			stack[sp-1] = FloatVal(-stack[sp-1].Float())

		// Comparisons
		case OpEq:
			sp--
			stack[sp-1] = BoolVal(ValuesEqual(stack[sp-1], stack[sp]))
		case OpNotEq:
			sp--
			stack[sp-1] = BoolVal(!ValuesEqual(stack[sp-1], stack[sp]))
		case OpLt:
			sp--
			stack[sp-1] = BoolVal(stack[sp-1].Num < stack[sp].Num)
		case OpLte:
			sp--
			stack[sp-1] = BoolVal(stack[sp-1].Num <= stack[sp].Num)
		case OpGt:
			sp--
			stack[sp-1] = BoolVal(stack[sp-1].Num > stack[sp].Num)
		case OpGte:
			sp--
			stack[sp-1] = BoolVal(stack[sp-1].Num >= stack[sp].Num)
		case OpFloatLt:
			sp--
			stack[sp-1] = BoolVal(stack[sp-1].Float() < stack[sp].Float())
		case OpFloatLte:
			sp--
			stack[sp-1] = BoolVal(stack[sp-1].Float() <= stack[sp].Float())
		case OpFloatGt:
			sp--
			stack[sp-1] = BoolVal(stack[sp-1].Float() > stack[sp].Float())
		case OpFloatGte:
			sp--
			stack[sp-1] = BoolVal(stack[sp-1].Float() >= stack[sp].Float())
		case OpStrLt:
			sp--
			stack[sp-1] = BoolVal(stack[sp-1].Str < stack[sp].Str)
		case OpStrLte:
			sp--
			stack[sp-1] = BoolVal(stack[sp-1].Str <= stack[sp].Str)
		case OpStrGt:
			sp--
			stack[sp-1] = BoolVal(stack[sp-1].Str > stack[sp].Str)
		case OpStrGte:
			sp--
			stack[sp-1] = BoolVal(stack[sp-1].Str >= stack[sp].Str)
		case OpNot:
			if stack[sp-1].Num == 0 {
				stack[sp-1].Num = 1
			} else {
				stack[sp-1].Num = 0
			}

		// Fused superinstructions
		case OpAddIntConst:
			stack[sp-1].Num += int64(inst.A)
		case OpSubIntConst:
			stack[sp-1].Num -= int64(inst.A)
		case OpMulIntConst:
			stack[sp-1].Num *= int64(inst.A)
		case OpModIntConst:
			stack[sp-1].Num %= int64(inst.A)
		case OpIncLocal:
			stack[base+int(inst.A)].Num += int64(inst.B)
		case OpAddToLocal:
			sp--
			stack[base+int(inst.A)].Num += stack[sp].Num
		case OpLoadLocalSubConst:
			stack[sp] = Value{Kind: ValInt, Num: stack[base+int(inst.A)].Num - int64(inst.B)}
			sp++
		case OpJumpIfLocalGteLocal:
			if stack[base+int(inst.A)].Num >= stack[base+int(inst.B)].Num {
				pc = int(inst.C)
			}
		case OpJumpIfLocalGtConst:
			if stack[base+int(inst.A)].Num > int64(inst.B) {
				pc = int(inst.C)
			}

		// Control flow
		case OpJump:
			pc = int(inst.A)
		case OpSaveStack:
			stack[base+int(inst.A)] = IntVal(int64(sp - base))
		case OpBreak:
			restored := base + int(stack[base+int(inst.B)].Num)
			clear(stack[restored:sp])
			sp = restored
			pc = int(inst.A)
		case OpJumpIfFalse:
			sp--
			if stack[sp].Num == 0 {
				pc = int(inst.A)
			}
		case OpJumpIfTrue:
			sp--
			if stack[sp].Num != 0 {
				pc = int(inst.A)
			}
		case OpPanic:
			sp--
			control.panicArd(control.stringify(stack[sp]))

		case OpCall:
			argc := int(inst.B)
			callee := &funcs[inst.A]
			frames = control.pushFrame(frames, callFrame{fn: fn, pc: pc, base: base, types: types})
			if inst.C != 0 {
				types = vm.resolveTypes(vm.prog.typeArguments[inst.C-1], types)
			} else {
				types = nil
			}
			newBase := sp - argc
			newSP := newBase + callee.NumLocals
			if newSP+64 > len(stack) {
				vm.ensureStack(newSP + 256)
				stack = vm.stack
			}
			// Clone struct/tuple/list args for value semantics when needed.
			for i := 0; i < argc; i++ {
				k := stack[newBase+i].Kind
				if k == ValStruct || k == ValTuple || k == ValList {
					stack[newBase+i] = vm.control.cloneValue(stack[newBase+i])
				}
			}
			if callee.BoxedLocals != nil {
				for i, isBoxed := range callee.BoxedLocals {
					if !isBoxed {
						continue
					}
					cell := vm.control.allocValue()
					if i < argc {
						*cell = stack[newBase+i]
					}
					stack[newBase+i] = RefVal(cell)
				}
			}
			base = newBase
			sp = newSP
			fn = callee
			code = callee.Code
			pc = 0

		case OpCallClosure:
			argc := int(inst.A)
			closIdx := sp - argc - 1
			clos := stack[closIdx].Obj.(*ClosureVal)
			callee := &funcs[clos.FnID]
			frames = control.pushFrame(frames, callFrame{fn: fn, pc: pc, base: base, types: types})
			types = clos.TypeArgs
			// Shift args down over the closure slot so base starts at closIdx.
			for i := 0; i < argc; i++ {
				stack[closIdx+i] = vm.control.cloneValue(stack[closIdx+1+i])
			}
			newBase := closIdx
			newSP := newBase + callee.NumLocals
			if newSP+64 > len(stack) {
				vm.ensureStack(newSP + 256)
				stack = vm.stack
			}
			// Clear any stale slots above argc before setting captures/boxes.
			for i := argc; i < callee.NumLocals; i++ {
				stack[newBase+i] = Value{}
			}
			vm.initializeSlots(stack, newBase, callee, argc, clos.Captures)
			base = newBase
			sp = newSP
			fn = callee
			code = callee.Code
			pc = 0

		case OpCallTrait:
			argc := int(inst.A)
			methodSlot := int(inst.B)
			recvIdx := sp - argc - 1
			recv := stack[recvIdx]
			// A host Error carries an optional Go error, not a trait wrapper.
			// The builtin Error trait has one method, error() Str.
			if recv.Kind == ValError {
				sp = recvIdx + 1
				stack[recvIdx] = StrVal(recv.Str)
				continue
			}
			tobj := recv.Obj.(*TraitObjVal)
			if tobj.ImplID < 0 {
				sp = recvIdx
				stack[sp] = StrVal(control.stringify(tobj.Value))
				sp++
				continue
			}
			calleeID := impls[tobj.ImplID].Methods[methodSlot]
			callee := &funcs[calleeID]
			frames = control.pushFrame(frames, callFrame{fn: fn, pc: pc, base: base, types: types})
			if tobj.Ref != nil {
				stack[recvIdx] = RefVal(tobj.Ref)
			} else {
				stack[recvIdx] = vm.control.cloneValue(tobj.Value)
			}
			for i := 1; i <= argc; i++ {
				stack[recvIdx+i] = vm.control.cloneValue(stack[recvIdx+i])
			}
			newBase := recvIdx
			newSP := newBase + callee.NumLocals
			if newSP+64 > len(stack) {
				vm.ensureStack(newSP + 256)
				stack = vm.stack
			}
			if callee.BoxedLocals != nil {
				for i, isBoxed := range callee.BoxedLocals {
					if !isBoxed {
						continue
					}
					cell := vm.control.allocValue()
					if i < argc+1 {
						*cell = stack[newBase+i]
					}
					stack[newBase+i] = RefVal(cell)
				}
			}
			base = newBase
			sp = newSP
			fn = callee
			code = callee.Code
			pc = 0

		case OpAsyncStart:
			vm.startTask(stack[sp-1])
			stack[sp-1] = VoidVal()
		case OpMakeChannel:
			stack[sp-1] = makeChannel(control, stack[sp-1])
		case OpChannelRead:
			stack[sp-1] = stack[sp-1].Deref()
		case OpCopyValue:
			stack[sp-1] = vm.control.cloneValue(stack[sp-1])
		case OpChannelSend:
			sp--
			vm.sendChannel(stack[sp-1], stack[sp])
			stack[sp-1] = VoidVal()
		case OpChannelRecv:
			stack[sp-1] = vm.recvChannel(stack[sp-1])
		case OpChannelClose:
			close(channel(stack[sp-1]))
			stack[sp-1] = VoidVal()
		case OpSelect:
			spec := &vm.prog.selectSpecs[inst.A]
			start := sp - spec.operands
			arm, received := vm.selectChannel(spec, stack[start:sp])
			sp = start
			if arm.hasBind {
				stack[sp] = received
				sp++
			}
			pc = arm.pc

		case OpCallForeign:
			spec := &foreignCalls[inst.A]
			argc := int(inst.B)
			argStart := sp - argc
			var res Value
			if call, ok := vm.prog.jsonCalls[inst.A]; ok {
				if call.decode {
					control.allocate(memoryValue) // Result wrapper
					v, err := call.schema.decode(vm.control, stack[argStart].Str)
					if err != nil {
						res = ErrVal(StrVal(err.Error()))
					} else {
						res = OkVal(v)
					}
				} else {
					text, err := call.schema.encode(vm.control, stack[argStart])
					if err != nil {
						control.allocate(uint64(len("json::encode: ")) + uint64(len(err.Error())))
						control.panicArd("json::encode: " + err.Error())
					}
					res = StrVal(text)
				}
			} else if call := vm.prog.contextCalls[inst.A]; call != nil {
				if control != nil {
					vm.channelContext() // Check cancellation before entering Go.
				}
				res = call(control, stack[argStart:sp])
			} else {
				res = spec.Fn(stack[argStart:sp])
			}
			sp = argStart
			stack[sp] = res
			sp++

		case OpDefer:
			control.allocate(memoryFrame) // deferred cleanup entry
			locals := control.allocValues(fn.NumLocals)
			copy(locals, stack[base:base+fn.NumLocals])
			cleanups = append(cleanups, cleanup{fn: fn, pc: int(inst.A), depth: len(frames), locals: locals, types: types})
		case OpReturn:
			ret := vm.control.cloneValue(stack[sp-1])
			for len(cleanups) > 0 && cleanups[len(cleanups)-1].depth == len(frames) {
				last := cleanups[len(cleanups)-1]
				cleanups = cleanups[:len(cleanups)-1]
				runCleanup(last)
			}
			if len(frames) == 0 {
				vm.frames = frames
				return ret
			}
			f := frames[len(frames)-1]
			frames = frames[:len(frames)-1]
			sp = base
			stack[sp] = ret
			sp++
			fn = f.fn
			code = fn.Code
			pc = f.pc
			base = f.base
			types = f.types

		// Strings & conversions
		case OpStrConcat:
			sp--
			control.allocate(uint64(len(stack[sp-1].Str)) + uint64(len(stack[sp].Str)))
			stack[sp-1] = StrVal(stack[sp-1].Str + stack[sp].Str)
		case OpToStr:
			stack[sp-1] = StrVal(control.stringify(stack[sp-1]))
		case OpToInt:
			v := stack[sp-1]
			switch v.Kind {
			case ValFloat:
				stack[sp-1] = IntVal(int64(v.Float()))
			case ValInt, ValByte, ValRune:
				stack[sp-1] = IntVal(v.Num)
			case ValStr:
				n, err := strconv.ParseInt(v.Str, 10, 64)
				if err != nil {
					stack[sp-1] = NoneVal()
				} else {
					stack[sp-1] = control.some(IntVal(n))
				}
			}
		case OpToF64:
			v := stack[sp-1]
			switch v.Kind {
			case ValInt, ValByte, ValRune:
				stack[sp-1] = FloatVal(float64(v.Num))
			case ValFloat:
				// already float
			}
		case OpStrSize:
			stack[sp-1] = IntVal(int64(len(stack[sp-1].Str)))
		case OpStrIsEmpty:
			stack[sp-1] = BoolVal(len(stack[sp-1].Str) == 0)
		case OpStrContains:
			sp--
			stack[sp-1] = BoolVal(strings.Contains(stack[sp-1].Str, stack[sp].Str))
		case OpStrReplace:
			sp -= 2
			stack[sp-1] = StrVal(control.replaceString(stack[sp-1].Str, stack[sp].Str, stack[sp+1].Str, 1))
		case OpStrReplaceAll:
			sp -= 2
			stack[sp-1] = StrVal(control.replaceString(stack[sp-1].Str, stack[sp].Str, stack[sp+1].Str, -1))
		case OpStrStartsWith:
			sp--
			stack[sp-1] = BoolVal(strings.HasPrefix(stack[sp-1].Str, stack[sp].Str))
		case OpStrEndsWith:
			sp--
			stack[sp-1] = BoolVal(strings.HasSuffix(stack[sp-1].Str, stack[sp].Str))
		case OpStrTrim:
			stack[sp-1] = StrVal(strings.TrimSpace(stack[sp-1].Str))
		case OpStrOp:
			var second, third Value
			if inst.C == 3 {
				sp--
				third = stack[sp]
			}
			if inst.C >= 2 {
				sp--
				second = stack[sp]
			}
			first := stack[sp-1]
			switch name := strOps[inst.A]; name {
			case "pad_start", "pad_end":
				stack[sp-1] = StrVal(padText(first.Str, int(second.Num), third.Str, name == "pad_end"))
			case "parse":
				base := 10
				if inst.C == 2 {
					base = int(second.Num)
				}
				if value, ok := parseNumber(first.Str, base, inst.B); ok {
					stack[sp-1] = control.some(value)
				} else {
					stack[sp-1] = NoneVal()
				}
			case "format":
				stack[sp-1] = StrVal(formatNumber(first, int(second.Num), inst.B))
			case "split":
				pieces := strings.Split(first.Str, second.Str)
				control.allocate(memoryObject)
				elems := control.allocValues(len(pieces))
				for i, piece := range pieces {
					elems[i] = StrVal(piece)
				}
				stack[sp-1] = NewListVal(elems)
			case "join":
				items := first.Deref().Obj.(*ListVal).Elems
				parts := make([]string, len(items))
				for i, item := range items {
					parts[i] = item.Str
				}
				stack[sp-1] = StrVal(strings.Join(parts, second.Str))
			case "index_of", "last_index_of":
				at := strings.Index(first.Str, second.Str)
				if name == "last_index_of" {
					at = strings.LastIndex(first.Str, second.Str)
				}
				if at < 0 {
					stack[sp-1] = NoneVal()
				} else {
					stack[sp-1] = control.some(IntVal(int64(at)))
				}
			default:
				stack[sp-1] = StrVal(strOp(name, first.Str, second))
			}
		case OpListWrite:
			sp--
			l := stack[sp-1].Deref().Obj.(*ListVal)
			text := stack[sp].Str
			for i := 0; i < len(text); i++ {
				l.Elems = control.pushList(l.Elems, ByteVal(text[i]))
			}
			stack[sp-1] = VoidVal()
		case OpMath:
			var second Value
			if inst.C == 2 {
				sp--
				second = stack[sp]
			}
			stack[sp-1] = mathOp(mathOps[inst.A], inst.B == 1, stack[sp-1], second)
		case OpStrAt:
			sp--
			s := stack[sp-1].Str
			idx := int(stack[sp].Num)
			if idx < 0 || idx >= len(s) {
				stack[sp-1] = NoneVal()
			} else {
				stack[sp-1] = control.some(ByteVal(s[idx]))
			}
		case OpStrSlice:
			sp -= 2
			s := stack[sp-1].Str
			start := int(stack[sp].Num)
			end := int(stack[sp+1].Num)
			if start < 0 {
				start = 0
			}
			if end > len(s) {
				end = len(s)
			}
			if start > end {
				start = end
			}
			stack[sp-1] = StrVal(s[start:end])
		case OpStrBytes:
			s := stack[sp-1].Str
			control.allocate(memoryObject)
			elems := control.allocValues(len(s))
			for i := 0; i < len(s); i++ {
				elems[i] = ByteVal(s[i])
			}
			stack[sp-1] = NewListVal(elems)
		case OpStrRunes:
			s := stack[sp-1].Str
			control.allocate(memoryObject)
			elems := control.allocValues(utf8.RuneCountInString(s))[:0]
			for _, r := range s {
				elems = append(elems, RuneVal(r))
			}
			stack[sp-1] = NewListVal(elems)

		// Structs & tuples
		case OpMakeStruct:
			n := int(inst.B)
			control.allocate(memoryObject)
			fields := control.allocValues(n)
			start := sp - n
			for i := 0; i < n; i++ {
				fields[i] = vm.control.cloneValue(stack[start+i])
			}
			sp = start
			stack[sp] = Value{Kind: ValStruct, Num: int64(inst.A), Obj: &StructVal{TypeID: air.TypeID(inst.A), Fields: fields}}
			sp++
		case OpGetField:
			target := stack[sp-1]
			if target.Kind == ValRef {
				target = *target.Obj.(*Value)
			}
			stack[sp-1] = target.Obj.(*StructVal).Fields[inst.A]
		case OpSetField:
			sp -= 2
			target := stack[sp]
			if target.Kind == ValRef {
				target = *target.Obj.(*Value)
			}
			vm.control.assignValue(&target.Obj.(*StructVal).Fields[inst.A], stack[sp+1])
		case OpMakeTuple:
			n := int(inst.A)
			control.allocate(memoryObject)
			elems := control.allocValues(n)
			start := sp - n
			for i := 0; i < n; i++ {
				elems[i] = vm.control.cloneValue(stack[start+i])
			}
			sp = start
			stack[sp] = Value{Kind: ValTuple, Obj: &TupleVal{Elems: elems}}
			sp++
		case OpTupleElem:
			target := stack[sp-1]
			if target.Kind == ValRef {
				target = *target.Obj.(*Value)
			}
			stack[sp-1] = target.Obj.(*TupleVal).Elems[inst.A]

		// Lists
		case OpMakeList:
			n := int(inst.A)
			control.allocate(memoryObject)
			elems := control.allocValues(n)
			start := sp - n
			for i := 0; i < n; i++ {
				elems[i] = vm.control.cloneValue(stack[start+i])
			}
			sp = start
			stack[sp] = Value{Kind: ValList, Obj: &ListVal{Elems: elems, Array: inst.B != 0}}
			sp++
		case OpMakeListSized:
			var size, capVal Value
			hasCap := false
			if inst.B == 2 {
				sp--
				capVal = stack[sp]
				hasCap = true
			}
			size = stack[sp-1]
			length := size.Num
			if size.Kind == ValMaybe && size.Num != 0 {
				length = size.Obj.(*Value).Num
			}
			if length < 0 || int64(int(length)) != length {
				panic("invalid Ard list length")
			}
			n := int(length)
			c := n
			if hasCap {
				if capVal.Kind == ValMaybe {
					if capVal.Num != 0 {
						capacity := capVal.Obj.(*Value).Num
						if capacity < 0 || int64(int(capacity)) != capacity || int(capacity) < n {
							panic("invalid Ard list capacity")
						}
						c = int(capacity)
					}
				} else {
					capacity := capVal.Num
					if capacity < 0 || int64(int(capacity)) != capacity || int(capacity) < n {
						panic("invalid Ard list capacity")
					}
					c = int(capacity)
				}
			}
			control.allocate(memoryObject)
			var elems []Value
			if c > n {
				control.allocateItems(uint64(c), memoryValue)
				elems = make([]Value, n, c)
			} else {
				elems = control.allocValues(n)
			}
			for i := range elems {
				elems[i] = vm.zeroValue(air.TypeID(inst.A), types)
			}
			stack[sp-1] = NewListVal(elems)
		case OpListAt:
			sp--
			l := stack[sp-1].Deref().Obj.(*ListVal)
			idx := int(stack[sp].Num)
			if idx < 0 || idx >= len(l.Elems) {
				control.panicArd(indexOutOfRange(idx, len(l.Elems)))
			}
			stack[sp-1] = l.Elems[idx]
		case OpListAtChecked:
			sp--
			l := stack[sp-1].Deref().Obj.(*ListVal)
			idx := int(stack[sp].Num)
			if idx < 0 || idx >= len(l.Elems) {
				stack[sp-1] = NoneVal()
			} else {
				stack[sp-1] = control.some(l.Elems[idx])
			}
		case OpListSlice:
			sp -= 2
			l := stack[sp-1].Deref().Obj.(*ListVal)
			start := 0
			if stack[sp].Num != 0 {
				start = int((*stack[sp].Obj.(*Value)).Num)
			}
			end := len(l.Elems)
			if stack[sp+1].Num != 0 {
				end = int((*stack[sp+1].Obj.(*Value)).Num)
			}
			if start < 0 {
				start = 0
			}
			if end > len(l.Elems) {
				end = len(l.Elems)
			}
			if start > end {
				start = end
			}
			control.allocate(memoryObject)
			cp := control.allocValues(end - start)
			copy(cp, l.Elems[start:end])
			stack[sp-1] = NewListVal(cp)
		case OpListSize:
			l := stack[sp-1].Deref().Obj.(*ListVal)
			stack[sp-1] = IntVal(int64(len(l.Elems)))
		case OpListIsEmpty:
			l := stack[sp-1].Deref().Obj.(*ListVal)
			stack[sp-1] = BoolVal(len(l.Elems) == 0)
		case OpListPush:
			sp--
			l := stack[sp-1].Deref().Obj.(*ListVal)
			l.Elems = control.pushList(l.Elems, control.cloneValue(stack[sp]))
			stack[sp-1] = VoidVal()
		case OpListPrepend:
			sp--
			l := stack[sp-1].Deref().Obj.(*ListVal)
			control.allocateItems(uint64(len(l.Elems))+1, 2*memoryValue)
			l.Elems = append([]Value{control.cloneValue(stack[sp])}, l.Elems...)
			stack[sp-1] = VoidVal()
		case OpListSet:
			sp -= 2
			l := stack[sp-1].Deref().Obj.(*ListVal)
			idx := int(stack[sp].Num)
			l.Elems[idx] = vm.control.cloneValue(stack[sp+1])
			stack[sp-1] = VoidVal()
		case OpListStore:
			sp -= 2
			l := stack[sp-1].Deref().Obj.(*ListVal)
			idx := int(stack[sp].Num)
			if idx < 0 || idx >= len(l.Elems) {
				control.panicArd(indexOutOfRange(idx, len(l.Elems)))
			}
			l.Elems[idx] = vm.control.cloneValue(stack[sp+1])
			stack[sp-1] = VoidVal()
		case OpListSwap:
			sp -= 2
			l := stack[sp-1].Deref().Obj.(*ListVal)
			i, j := int(stack[sp].Num), int(stack[sp+1].Num)
			l.Elems[i], l.Elems[j] = l.Elems[j], l.Elems[i]
			stack[sp-1] = VoidVal()
		case OpListTruncate:
			sp--
			l := stack[sp-1].Deref().Obj.(*ListVal)
			n := stack[sp].Num
			if n < 0 {
				n = 0
			}
			if n < int64(len(l.Elems)) {
				clear(l.Elems[int(n):])
				l.Elems = l.Elems[:int(n)]
			}
			stack[sp-1] = VoidVal()
		case OpListPop:
			l := stack[sp-1].Deref().Obj.(*ListVal)
			if last := len(l.Elems) - 1; last < 0 {
				stack[sp-1] = NoneVal()
			} else {
				stack[sp-1] = control.some(l.Elems[last])
				l.Elems[last] = Value{}
				l.Elems = l.Elems[:last]
			}
		case OpListReserve:
			sp--
			stack[sp-1] = VoidVal()
		case OpListAppend:
			sp -= 3
			l := stack[sp-1].Deref().Obj.(*ListVal)
			items := stack[sp].Deref().Obj.(*ListVal).Elems
			start := 0
			if stack[sp+1].Num != 0 {
				start = int((*stack[sp+1].Obj.(*Value)).Num)
			}
			end := len(items)
			if stack[sp+2].Num != 0 {
				end = int((*stack[sp+2].Obj.(*Value)).Num)
			}
			if start < 0 {
				start = 0
			}
			if end > len(items) {
				end = len(items)
			}
			for i := start; i < end; i++ {
				l.Elems = control.pushList(l.Elems, control.cloneValue(items[i]))
			}
			stack[sp-1] = IntVal(int64(len(l.Elems)))
		case OpListSort:
			sp--
			l := stack[sp-1].Deref().Obj.(*ListVal)
			cmp := stack[sp].Obj.(*ClosureVal)
			subVM := newVM(vm.prog, vm.control, vm)
			subVM.inited = true
			sort.SliceStable(l.Elems, func(i, j int) bool {
				subVM.initialTypes = cmp.TypeArgs
				res, err := subVM.run(&funcs[cmp.FnID], []Value{l.Elems[i], l.Elems[j]}, cmp.Captures)
				if err != nil {
					panic(err)
				}
				return res.Bool()
			})
			stack[sp-1] = VoidVal()
		case OpListToList:
			l := stack[sp-1].Deref().Obj.(*ListVal)
			control.allocate(memoryObject)
			cp := control.allocValues(len(l.Elems))
			for i, e := range l.Elems {
				cp[i] = vm.control.cloneValue(e)
			}
			stack[sp-1] = NewListVal(cp)
		case OpDeepCopy:
			stack[sp-1] = control.deepCopy(stack[sp-1].Deref())

		// Maps
		case OpMakeMap:
			n := int(inst.A)
			control.allocate(memoryObject)
			control.allocateItems(uint64(n), memoryMapEntry)
			m := &MapVal{Entries: make(map[MapKey]Value, n)}
			start := sp - 2*n
			for i := 0; i < n; i++ {
				k := stack[start+2*i]
				v := vm.control.cloneValue(stack[start+2*i+1])
				m.Entries[makeMapKey(k)] = v
			}
			sp = start
			stack[sp] = Value{Kind: ValMap, Obj: m}
			sp++
		case OpMapGet, OpMapGetOr:
			sp--
			m := stack[sp-1].Deref().Obj.(*MapVal)
			v, ok := m.Entries[makeMapKey(stack[sp])]
			if inst.Op == OpMapGetOr && control.allowsMapFallbackShortcut() {
				stack[sp] = Value{}
				if ok {
					stack[sp-1] = v
					pc = int(inst.A)
				} else {
					sp--
					stack[sp] = Value{}
					pc = int(inst.B)
				}
			} else if ok {
				stack[sp-1] = control.some(v)
			} else {
				stack[sp-1] = NoneVal()
			}
		case OpMapSet:
			sp -= 2
			m := stack[sp-1].Deref().Obj.(*MapVal)
			key := makeMapKey(stack[sp])
			if control != nil && control.memory != nil {
				if _, exists := m.Entries[key]; !exists {
					control.allocate(memoryMapEntry)
				}
			}
			m.Entries[key] = control.cloneValue(stack[sp+1])
			stack[sp-1] = VoidVal()
		case OpMapHas:
			sp--
			m := stack[sp-1].Deref().Obj.(*MapVal)
			_, ok := m.Entries[makeMapKey(stack[sp])]
			stack[sp-1] = BoolVal(ok)
		case OpMapDelete:
			sp--
			m := stack[sp-1].Deref().Obj.(*MapVal)
			delete(m.Entries, makeMapKey(stack[sp]))
			stack[sp-1] = VoidVal()
		case OpMapKeys:
			m := stack[sp-1].Deref().Obj.(*MapVal)
			control.allocate(memoryObject)
			keys := control.allocValues(len(m.Entries))[:0]
			for k := range m.Entries {
				keys = append(keys, k.toValue())
			}
			stack[sp-1] = NewListVal(keys)
		case OpMapSize:
			m := stack[sp-1].Deref().Obj.(*MapVal)
			stack[sp-1] = IntVal(int64(len(m.Entries)))
		case OpMapIterInit:
			m := stack[sp-1].Deref().Obj.(*MapVal)
			control.allocate(memoryObject)
			it := &mapIter{
				keys: control.allocValues(len(m.Entries))[:0],
				vals: control.allocValues(len(m.Entries))[:0],
			}
			for k, v := range m.Entries {
				it.keys = append(it.keys, k.toValue())
				it.vals = append(it.vals, v)
			}
			stack[sp-1] = Value{Kind: ValForeign, Obj: it}
		case OpMapIterNext:
			it := stack[base+int(inst.A)].Obj.(*mapIter)
			if it.idx >= len(it.keys) {
				pc = int(inst.B)
			} else {
				stack[sp] = it.keys[it.idx]
				stack[sp+1] = it.vals[it.idx]
				sp += 2
				it.idx++
			}

		// Closures, Unions, Traits
		case OpMakeClosure:
			control.allocate(memoryObject)
			spec := &closureSpecs[inst.A]
			var caps []Value
			if len(spec.CaptureLocals) > 0 {
				caps = control.allocValues(len(spec.CaptureLocals))
				for i, loc := range spec.CaptureLocals {
					v := stack[base+int(loc)]
					mode := spec.CaptureModes[i]
					if mode != air.CaptureSlot && len(fn.BoxedLocals) != 0 && fn.BoxedLocals[loc] {
						v = *v.RefPtr()
					}
					if mode == air.CaptureValue {
						v = vm.control.cloneValue(v)
					}
					caps[i] = v
				}
			}
			stack[sp] = Value{Kind: ValClosure, Num: int64(spec.FnID), Obj: &ClosureVal{
				FnID:     spec.FnID,
				Captures: caps,
				TypeArgs: vm.resolveTypes(spec.TypeArgs, types),
			}}
			sp++
		case OpFunctionRef:
			control.allocate(memoryObject)
			stack[sp] = Value{Kind: ValClosure, Num: int64(inst.A), Obj: &ClosureVal{
				FnID:     air.FunctionID(inst.A),
				TypeArgs: vm.instTypes(inst.C, types),
			}}
			sp++
		case OpUnionWrap:
			control.allocate(memoryValue)
			stack[sp-1] = UnionVal(uint32(inst.A), vm.control.cloneValue(stack[sp-1]))
		case OpUnionUnwrap:
			stack[sp-1] = *stack[sp-1].Obj.(*Value)
		case OpTraitUpcast:
			control.allocate(memoryObject)
			stack[sp-1] = Value{Kind: ValTraitObj, Num: int64(inst.B), Obj: &TraitObjVal{
				TraitID: air.TraitID(inst.A),
				ImplID:  air.ImplID(inst.B),
				Value:   vm.control.cloneValue(stack[sp-1]),
			}}
		case OpTraitRefProject:
			control.allocate(memoryObject)
			stack[sp-1] = Value{Kind: ValTraitObj, Num: int64(inst.B), Obj: &TraitObjVal{
				TraitID: air.TraitID(inst.A),
				ImplID:  air.ImplID(inst.B),
				Ref:     stack[sp-1].Obj.(*Value),
			}}

		// Maybe
		case OpMakeMaybeSome:
			stack[sp-1] = control.some(vm.control.cloneValue(stack[sp-1]))
		case OpMakeMaybeNone:
			stack[sp] = NoneVal()
			sp++
		case OpMaybeIsSome:
			stack[sp-1] = BoolVal(stack[sp-1].Deref().Num != 0)
		case OpMaybeIsNone:
			stack[sp-1] = BoolVal(stack[sp-1].Deref().Num == 0)
		case OpMaybeUnwrap:
			stack[sp-1] = *stack[sp-1].Deref().Obj.(*Value)
		case OpMaybeExpect:
			sp--
			m := stack[sp-1].Deref()
			if m.Num == 0 {
				control.panicArd(stack[sp].Str)
			}
			stack[sp-1] = *m.Obj.(*Value)
		case OpMaybeOr:
			sp--
			m := stack[sp-1].Deref()
			if m.Num != 0 {
				stack[sp-1] = *m.Obj.(*Value)
			} else {
				stack[sp-1] = stack[sp]
			}
		case OpMaybeSet:
			sp--
			*stack[sp-1].Obj.(*Value) = control.some(vm.control.cloneValue(stack[sp]))
			stack[sp-1] = VoidVal()
		case OpMaybeClear:
			*stack[sp-1].Obj.(*Value) = NoneVal()
			stack[sp-1] = VoidVal()

		// Result & Error
		case OpMakeResultOk:
			control.allocate(memoryValue)
			stack[sp-1] = OkVal(vm.control.cloneValue(stack[sp-1]))
		case OpMakeResultErr:
			control.allocate(memoryValue)
			stack[sp-1] = ErrVal(vm.control.cloneValue(stack[sp-1]))
		case OpMakeError:
			stack[sp-1] = ErrorVal(stack[sp-1].Str)
		case OpResultIsOk:
			stack[sp-1] = BoolVal(stack[sp-1].Deref().Num != 0)
		case OpResultIsErr:
			stack[sp-1] = BoolVal(stack[sp-1].Deref().Num == 0)
		case OpResultUnwrap:
			stack[sp-1] = *stack[sp-1].Deref().Obj.(*Value)
		case OpResultExpect:
			sp--
			r := stack[sp-1].Deref()
			if r.Num == 0 {
				control.panicArd(stack[sp].Str)
			}
			stack[sp-1] = *r.Obj.(*Value)
		case OpResultOr:
			sp--
			r := stack[sp-1].Deref()
			if r.Num != 0 {
				stack[sp-1] = *r.Obj.(*Value)
			} else {
				stack[sp-1] = stack[sp]
			}

		// Match tests (peek top of stack without popping)
		case OpTestIntRange:
			v := stack[sp-1].Num
			if v < consts[inst.A].Num || v > consts[inst.B].Num {
				pc = int(inst.C)
			}
		case OpTestStr:
			if stack[sp-1].Str != consts[inst.A].Str {
				pc = int(inst.B)
			}
		case OpTestNumEq:
			if stack[sp-1].Num != int64(inst.A) {
				pc = int(inst.B)
			}
		}
	}
}

// indexOutOfRange is the message a program stops with when it reads or
// writes an element that is not there, as the other targets word it.
func indexOutOfRange(index, length int) string {
	return fmt.Sprintf("index out of range [%d] with length %d", index, length)
}
