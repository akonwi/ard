package interp

import (
	"fmt"
	"maps"
	"math"
	"runtime"
	"slices"
	"strconv"
	"strings"

	"github.com/akonwi/ard/compiler/air"
	"github.com/akonwi/ard/compiler/checker"
	"github.com/akonwi/ard/compiler/diagnostics"
	"github.com/akonwi/ard/compiler/parse"
	"github.com/akonwi/ard/compiler/platform"
)

// CompileSource parses, type-checks (using resolver for `use go:` imports),
// lowers to AIR, and compiles to a BytecodeProgram.
func CompileSource(filename, src string, resolver *HostPackageResolver) (*BytecodeProgram, error) {
	res := parse.Parse([]byte(src), filename)
	if len(res.Errors) > 0 {
		return nil, newCompileError("parse", diagnostics.ParseErrors(filename, res.Errors))
	}
	if resolver == nil {
		resolver = NewHostPackageResolver()
	}
	c := checker.New(filename, res.Program, nil, checker.CheckOptions{
		GoResolver:   resolver,
		DisableAsync: resolver.disableAsync,
		Platform:     platform.Platform{OS: runtime.GOOS, Arch: runtime.GOARCH},
	})
	c.Check()
	if c.HasErrors() {
		return nil, newCompileError("check", c.Diagnostics())
	}
	airProg, err := air.Lower(c.Module())
	if err != nil {
		return nil, fmt.Errorf("air lower: %w", err)
	}
	return CompileAIR(airProg, resolver)
}

// CompileAIR compiles an AIR Program into an immutable BytecodeProgram.
func CompileAIR(prog *air.Program, resolver *HostPackageResolver) (*BytecodeProgram, error) {
	// MapKey stores only the tag and scalar payload. Check the full type
	// table so signatures, nested maps, and generic definitions are covered.
	for _, typ := range prog.Types {
		if typ.Kind != air.TypeMap {
			continue
		}
		if typ.Key <= air.NoType || int(typ.Key) > len(prog.Types) {
			return nil, fmt.Errorf("interpreter: invalid map key type ID %d in %s", typ.Key, typ.Name)
		}
		key := prog.Types[typ.Key-1]
		switch key.Kind {
		case air.TypeInt, air.TypeBool, air.TypeByte, air.TypeRune, air.TypeStr, air.TypeEnum:
		default:
			return nil, fmt.Errorf("interpreter: unsupported map key type %s in %s (supported: Int, Bool, Byte, Rune, Str, and enums)", key.Name, typ.Name)
		}
	}
	bp := &BytecodeProgram{
		AIR:        prog,
		Funcs:      make([]BytecodeFunc, len(prog.Functions)),
		FuncByName: make(map[string]air.FunctionID, len(prog.Functions)),
		Entry:      prog.Entry,
		Impls:      prog.Impls,
		NumGlobals: len(prog.Globals),
	}

	if resolver != nil {
		bp.recordTypes = maps.Clone(resolver.recordTypes)
	}
	pc := &progCompiler{
		air:      prog,
		bp:       bp,
		resolver: resolver,
		foreign:  make(map[string]int32),
	}

	// Compile global initializers.
	if len(prog.Globals) > 0 {
		bp.GlobalInits = make([]*BytecodeFunc, len(prog.Globals))
		for i := range prog.Globals {
			g := &prog.Globals[i]
			synFn := air.Function{
				ID:     air.NoFunction,
				Name:   "__init_" + g.Name,
				Locals: g.Initializer.Locals,
				Body:   air.Block{Result: &g.Initializer.Value},
			}
			bf, err := pc.compileFunction(&synFn)
			if err != nil {
				return nil, fmt.Errorf("global %s: %w", g.Name, err)
			}
			bp.GlobalInits[i] = &bf
		}
	}

	for i := range prog.Functions {
		fn := &prog.Functions[i]
		if fn.RequiredGoMethodName != "" {
			return nil, fmt.Errorf("fn %s: Ard structs implementing compiled Go interfaces are not supported in interpreted mode", fn.Name)
		}
		bf, err := pc.compileFunction(fn)
		if err != nil {
			return nil, fmt.Errorf("fn %s: %w", fn.Name, err)
		}
		bp.Funcs[i] = bf
		// The host calls the script's functions by name. Those of the
		// standard library are not among them, so that one of theirs, such
		// as a private helper, never answers for the script's own.
		if fn.Kind == air.FunctionDeclared && fn.Name != "" && !isStandardModule(prog, fn.Module) {
			bp.FuncByName[fn.Name] = fn.ID
		}
	}

	return bp, nil
}

func isStandardModule(prog *air.Program, id air.ModuleID) bool {
	for _, module := range prog.Modules {
		if module.ID == id {
			return strings.HasPrefix(module.Path, "ard/")
		}
	}
	return false
}

type progCompiler struct {
	air      *air.Program
	bp       *BytecodeProgram
	resolver *HostPackageResolver
	foreign  map[string]int32
}

func (pc *progCompiler) addConst(v Value) int32 {
	idx := int32(len(pc.bp.Consts))
	pc.bp.Consts = append(pc.bp.Consts, v)
	return idx
}

func (pc *progCompiler) addForeignCall(e *air.Expr) (int32, error) {
	p := e.Payload.(*air.ForeignExprPayload)
	if p.Spread != nil {
		return 0, fmt.Errorf("go:%s::%s: variadic spread is not supported in interpreted mode", p.Namespace, p.Symbol)
	}
	if p.Target != "go" {
		return 0, fmt.Errorf("unsupported foreign target %q", p.Target)
	}
	key := p.Namespace + "::" + p.Symbol + "#" + strconv.Itoa(int(p.ResultShape))
	if p.Spread != nil {
		key += "#spread"
	}
	var jsonType air.TypeID
	isJSON := pc.resolver != nil && pc.resolver.jsonEnabled && p.Namespace == "json"
	if isJSON {
		switch p.Symbol {
		case "decode":
			if len(p.TypeArgs) != 1 || len(e.Args) != 1 {
				return 0, fmt.Errorf("invalid json::decode AIR signature")
			}
			jsonType = p.TypeArgs[0]
		case "encode":
			if len(e.Args) != 1 {
				return 0, fmt.Errorf("invalid json::encode AIR signature")
			}
			arg := &e.Args[0]
			if arg.Kind == air.ExprToAny || arg.Kind == air.ExprInterfaceConversion {
				arg = arg.Target
			}
			jsonType = arg.Type
		default:
			return 0, fmt.Errorf("unknown virtual json function %q", p.Symbol)
		}
		key += "#" + strconv.Itoa(int(jsonType))
	}
	if idx, ok := pc.foreign[key]; ok {
		return idx, nil
	}
	if pc.resolver == nil {
		return 0, fmt.Errorf("no host package resolver configured for go:%s::%s", p.Namespace, p.Symbol)
	}
	idx := int32(len(pc.bp.ForeignCalls))
	spec := ForeignCallSpec{Namespace: p.Namespace, Symbol: p.Symbol, ResultShape: p.ResultShape, HasSpread: p.Spread != nil}
	if isJSON {
		schema, err := buildJSONSchema(pc.air, jsonType)
		if err != nil {
			return 0, fmt.Errorf("json::%s: %w", p.Symbol, err)
		}
		if pc.bp.jsonCalls == nil {
			pc.bp.jsonCalls = make(map[int32]jsonCall)
		}
		pc.bp.jsonCalls[idx] = jsonCall{schema: schema, decode: p.Symbol == "decode"}
	} else if binding, ok := pc.resolver.registered[p.Namespace][p.Symbol]; ok {
		fn, err := binding.bind(pc.bp, e)
		if err != nil {
			return 0, fmt.Errorf("go:%s::%s: %w", p.Namespace, p.Symbol, err)
		}
		if pc.bp.contextCalls == nil {
			pc.bp.contextCalls = make(map[int32]contextHostFunc)
		}
		pc.bp.contextCalls[idx] = fn
	} else {
		fn, ok := pc.resolver.LookupFunc(p.Namespace, p.Symbol)
		if !ok {
			return 0, fmt.Errorf("unregistered host function go:%s::%s", p.Namespace, p.Symbol)
		}
		spec.Fn = fn
	}
	pc.bp.ForeignCalls = append(pc.bp.ForeignCalls, spec)
	pc.foreign[key] = idx
	return idx, nil
}

func (pc *progCompiler) compileFunction(fn *air.Function) (BytecodeFunc, error) {
	fc := &funcCompiler{
		pc:        pc,
		fn:        fn,
		numLocals: len(fn.Locals),
		boxed:     make([]bool, len(fn.Locals)),
	}

	// Mark locals that need boxing (CaptureSlot in this function, captured as
	// CaptureSlot by a child closure, or taken by AddressablePlace ExprMutRef).
	for _, cap := range fn.Captures {
		if cap.Mode == air.CaptureSlot && int(cap.Local) < len(fc.boxed) {
			fc.boxed[cap.Local] = true
		}
	}
	fc.scanBoxedBlock(&fn.Body)
	if fc.hasDefer {
		for i := range fc.boxed {
			fc.boxed[i] = true
		}
	}

	if err := fc.compileBlock(&fn.Body, true); err != nil {
		return BytecodeFunc{}, err
	}
	if fn.Body.Result == nil {
		fc.emit(OpConstVoid, 0, 0, 0)
	}
	fc.emit(OpReturn, 0, 0, 0)

	capSlots := make([]air.LocalID, len(fn.Captures))
	modes := make([]air.CaptureMode, len(fn.Captures))
	for i, cap := range fn.Captures {
		capSlots[i] = cap.Local
		modes[i] = cap.Mode
	}

	var boxedLocals []bool
	for _, b := range fc.boxed {
		if b {
			boxedLocals = fc.boxed
			break
		}
	}

	callsArd := slices.ContainsFunc(fc.code, func(inst Inst) bool {
		return inst.Op == OpCall || inst.Op == OpCallClosure || inst.Op == OpCallTrait
	})
	return BytecodeFunc{
		callsArd:     callsArd,
		ID:           fn.ID,
		Name:         fn.Name,
		NumParams:    len(fn.Signature.Params),
		NumLocals:    fc.numLocals,
		CaptureSlots: capSlots,
		captureModes: modes,
		BoxedLocals:  boxedLocals,
		Code:         fc.code,
	}, nil
}

type funcCompiler struct {
	hasDefer  bool
	pc        *progCompiler
	fn        *air.Function
	numLocals int
	boxed     []bool
	code      []Inst
	loops     []loopScope
}

// A loop may run inside an expression that already has operands on the stack.
// Keep that prefix intact when break abandons a partially evaluated expression.
type loopScope struct {
	stackSlot int32
	breaks    []int
}

func (c *funcCompiler) beginLoop() {
	slot := c.allocTemp()
	c.emit(OpSaveStack, slot, 0, 0)
	c.loops = append(c.loops, loopScope{stackSlot: slot})
}

func (c *funcCompiler) endLoop(end int32) {
	last := len(c.loops) - 1
	for _, jump := range c.loops[last].breaks {
		c.code[jump].A = end
	}
	c.loops = c.loops[:last]
}

func (c *funcCompiler) typeArgs(ids []air.TypeID) int32 {
	if len(ids) == 0 {
		return 0
	}
	c.pc.bp.typeArguments = append(c.pc.bp.typeArguments, append([]air.TypeID(nil), ids...))
	return int32(len(c.pc.bp.typeArguments))
}

func (c *funcCompiler) allocTemp() int32 {
	slot := int32(c.numLocals)
	c.numLocals++
	c.boxed = append(c.boxed, false)
	return slot
}

func (c *funcCompiler) isBoxed(id air.LocalID) bool {
	return int(id) >= 0 && int(id) < len(c.boxed) && c.boxed[id]
}

func (c *funcCompiler) typeInfo(tid air.TypeID) (air.TypeInfo, bool) {
	if tid <= 0 || int(tid) > len(c.pc.air.Types) {
		return air.TypeInfo{}, false
	}
	return c.pc.air.Types[tid-1], true
}

func (c *funcCompiler) isIntType(tid air.TypeID) bool {
	ti, ok := c.typeInfo(tid)
	return ok && ti.Kind == air.TypeInt
}

func (c *funcCompiler) isFloatType(tid air.TypeID) bool {
	ti, ok := c.typeInfo(tid)
	return ok && ti.Kind == air.TypeFloat64
}

func (c *funcCompiler) isStrType(tid air.TypeID) bool {
	ti, ok := c.typeInfo(tid)
	return ok && ti.Kind == air.TypeStr
}

func (c *funcCompiler) emit(op Op, a, b, cc int32) int {
	idx := len(c.code)
	c.code = append(c.code, Inst{Op: op, A: a, B: b, C: cc})
	return idx
}

func (c *funcCompiler) emitLoadLocal(id air.LocalID) {
	if c.isBoxed(id) {
		c.emit(OpLoadBox, int32(id), 0, 0)
	} else {
		c.emit(OpLoadLocal, int32(id), 0, 0)
	}
}

func (c *funcCompiler) emitStoreLocal(id air.LocalID) {
	if c.isBoxed(id) {
		c.emit(OpStoreBox, int32(id), 0, 0)
	} else {
		c.emit(OpStoreLocal, int32(id), 0, 0)
	}
}

// emitBindLocal initializes a new lexical binding, rather than assigning
// through a box that a closure from an earlier execution might still hold.
func (c *funcCompiler) emitBindLocal(id air.LocalID) {
	if c.isBoxed(id) {
		c.emit(OpAllocBox, int32(id), 0, 0)
	}
	c.emitStoreLocal(id)
}

func (c *funcCompiler) scanBoxedBlock(b *air.Block) {
	for i := range b.Stmts {
		st := &b.Stmts[i]
		if st.Kind == air.StmtDefer {
			c.hasDefer = true
			c.pc.bp.hasDefers = true
		}
		if st.Value != nil {
			c.scanBoxedExpr(st.Value)
		}
		if st.Expr != nil {
			c.scanBoxedExpr(st.Expr)
		}
		if st.Target != nil {
			c.scanBoxedExpr(st.Target)
		}
		if st.Condition != nil {
			c.scanBoxedExpr(st.Condition)
		}
		c.scanBoxedBlock(&st.Body)
	}
	if b.Result != nil {
		c.scanBoxedExpr(b.Result)
	}
}

func (c *funcCompiler) scanBoxedExpr(e *air.Expr) {
	if e == nil {
		return
	}
	if e.Kind == air.ExprMutRef {
		if p, ok := e.Payload.(*air.ReferenceExprPayload); ok && p != nil && p.Mode == air.AddressablePlace {
			if e.Target != nil && e.Target.Kind == air.ExprLoadLocal {
				loc := e.Target.Payload.(*air.LocalExprPayload).Local
				if int(loc) >= 0 && int(loc) < len(c.boxed) {
					c.boxed[loc] = true
				}
			}
		}
	}
	if e.Kind == air.ExprMakeClosure {
		p := e.Payload.(*air.CallExprPayload)
		childFn := &c.pc.air.Functions[p.Function]
		for i, cap := range childFn.Captures {
			if cap.Mode == air.CaptureSlot && i < len(p.CaptureLocals) {
				loc := p.CaptureLocals[i]
				if int(loc) >= 0 && int(loc) < len(c.boxed) {
					c.boxed[loc] = true
				}
			}
		}
	}
	c.scanBoxedExpr(e.Target)
	for i := range e.Args {
		c.scanBoxedExpr(&e.Args[i])
	}
	switch p := e.Payload.(type) {
	case *air.BinaryExprPayload:
		if p != nil {
			c.scanBoxedExpr(p.Left)
			c.scanBoxedExpr(p.Right)
		}
	case *air.BlockExprPayload:
		if p != nil {
			c.scanBoxedBlock(&p.Body)
		}
	case *air.IfExprPayload:
		if p != nil {
			c.scanBoxedExpr(p.Condition)
			c.scanBoxedBlock(&p.Then)
			c.scanBoxedBlock(&p.Else)
		}
	case *air.MatchExprPayload:
		if p != nil {
			for i := range p.Arms {
				c.scanBoxedBlock(&p.Arms[i].Body)
			}
		}
	case *air.MaybeMatchExprPayload:
		if p != nil {
			c.scanBoxedBlock(&p.Some)
			c.scanBoxedBlock(&p.None)
		}
	case *air.TryExprPayload:
		if p != nil {
			c.scanBoxedBlock(&p.Catch)
		}
	case *air.AggregateExprPayload:
		if p != nil {
			for i := range p.Entries {
				c.scanBoxedExpr(&p.Entries[i].Key)
				c.scanBoxedExpr(&p.Entries[i].Value)
			}
			for i := range p.Fields {
				c.scanBoxedExpr(&p.Fields[i].Value)
			}
		}
	case *air.SelectExprPayload:
		if p != nil {
			for i := range p.Cases {
				c.scanBoxedExpr(p.Cases[i].Channel)
				c.scanBoxedExpr(p.Cases[i].Value)
				c.scanBoxedBlock(&p.Cases[i].Body)
			}
		}
	}
}

func parseSmallInt(e *air.Expr) (int32, bool) {
	if e == nil || e.Kind != air.ExprConstInt {
		return 0, false
	}
	v, err := strconv.ParseInt(e.Payload.(*air.TextExprPayload).Value, 0, 64)
	if err != nil || v < math.MinInt32 || v > math.MaxInt32 {
		return 0, false
	}
	return int32(v), true
}

func (c *funcCompiler) compileBlock(b *air.Block, keepResult bool) error {
	for i := range b.Stmts {
		if err := c.compileStmt(&b.Stmts[i]); err != nil {
			return err
		}
	}
	if b.Result != nil {
		if err := c.compileExpr(b.Result); err != nil {
			return err
		}
		if !keepResult {
			c.emit(OpPop, 0, 0, 0)
		}
	}
	return nil
}

func (c *funcCompiler) compileStmt(st *air.Stmt) error {
	switch st.Kind {
	case air.StmtDefer:
		register := c.emit(OpDefer, 0, 0, 0)
		skip := c.emit(OpJump, 0, 0, 0)
		c.code[register].A = int32(len(c.code))
		surroundingLoops := c.loops
		c.loops = nil
		if st.Expr != nil {
			if err := c.compileExpr(st.Expr); err != nil {
				return err
			}
			c.emit(OpPop, 0, 0, 0)
		} else if err := c.compileBlock(&st.Body, false); err != nil {
			return err
		}
		c.loops = surroundingLoops
		c.emit(OpConstVoid, 0, 0, 0)
		c.emit(OpReturn, 0, 0, 0)
		c.code[skip].A = int32(len(c.code))
	case air.StmtLet:
		if c.isBoxed(st.Local) && (st.Predeclare || st.Value == nil) {
			c.emit(OpAllocBox, int32(st.Local), 0, 0)
		}
		if st.Value != nil {
			if err := c.compileExpr(st.Value); err != nil {
				return err
			}
			if c.isBoxed(st.Local) && !st.Predeclare {
				c.emit(OpAllocBox, int32(st.Local), 0, 0)
			}
			c.emitStoreLocal(st.Local)
		}
	case air.StmtAssign:
		// Fused patterns for unboxed integer locals:
		//   x = x + k   -> OpIncLocal(x, k)
		//   x = x + rhs -> <rhs>; OpAddToLocal(x)
		if !c.isBoxed(st.Local) && st.Value.Kind == air.ExprIntAdd {
			bp := st.Value.Payload.(*air.BinaryExprPayload)
			if bp.Left.Kind == air.ExprLoadLocal && bp.Left.Payload.(*air.LocalExprPayload).Local == st.Local {
				if k, ok := parseSmallInt(bp.Right); ok {
					c.emit(OpIncLocal, int32(st.Local), k, 0)
					return nil
				}
				if err := c.compileExpr(bp.Right); err != nil {
					return err
				}
				c.emit(OpAddToLocal, int32(st.Local), 0, 0)
				return nil
			}
			if bp.Right.Kind == air.ExprLoadLocal && bp.Right.Payload.(*air.LocalExprPayload).Local == st.Local {
				if k, ok := parseSmallInt(bp.Left); ok {
					c.emit(OpIncLocal, int32(st.Local), k, 0)
					return nil
				}
			}
		}
		if err := c.compileExpr(st.Value); err != nil {
			return err
		}
		c.emitStoreLocal(st.Local)
	case air.StmtAssignGlobal:
		if err := c.compileExpr(st.Value); err != nil {
			return err
		}
		c.emit(OpStoreGlobal, int32(st.Global), 0, 0)
	case air.StmtSetField:
		if err := c.compileExpr(st.Target); err != nil {
			return err
		}
		if err := c.compileExpr(st.Value); err != nil {
			return err
		}
		c.emit(OpSetField, int32(st.Field), 0, 0)
	case air.StmtSetPointee:
		if err := c.compileExpr(st.Target); err != nil {
			return err
		}
		if err := c.compileExpr(st.Value); err != nil {
			return err
		}
		c.emit(OpSetPointee, 0, 0, 0)
	case air.StmtExpr:
		if err := c.compileExpr(st.Expr); err != nil {
			return err
		}
		c.emit(OpPop, 0, 0, 0)
	case air.StmtWhile:
		c.beginLoop()
		loopStart := len(c.code)
		var exitJump int
		// Fused `while a < b` for unboxed Int locals.
		if st.Condition.Kind == air.ExprLt {
			bp := st.Condition.Payload.(*air.BinaryExprPayload)
			if bp.Left.Kind == air.ExprLoadLocal && bp.Right.Kind == air.ExprLoadLocal &&
				c.isIntType(bp.Left.Type) && c.isIntType(bp.Right.Type) {
				la := bp.Left.Payload.(*air.LocalExprPayload).Local
				lb := bp.Right.Payload.(*air.LocalExprPayload).Local
				if !c.isBoxed(la) && !c.isBoxed(lb) {
					exitJump = c.emit(OpJumpIfLocalGteLocal, int32(la), int32(lb), 0)
					goto whileBody
				}
			}
		}
		if err := c.compileExpr(st.Condition); err != nil {
			return err
		}
		exitJump = c.emit(OpJumpIfFalse, 0, 0, 0)
	whileBody:
		if err := c.compileBlock(&st.Body, false); err != nil {
			return err
		}
		c.emit(OpJump, int32(loopStart), 0, 0)
		end := int32(len(c.code))
		if c.code[exitJump].Op == OpJumpIfLocalGteLocal {
			c.code[exitJump].C = end
		} else {
			c.code[exitJump].A = end
		}
		c.endLoop(end)
	case air.StmtForMap:
		iterSlot := c.allocTemp()
		if err := c.compileExpr(st.Target); err != nil {
			return err
		}
		c.emit(OpMapIterInit, 0, 0, 0)
		c.emit(OpStoreLocalRaw, iterSlot, 0, 0)

		c.beginLoop()
		loopStart := len(c.code)
		exitJump := c.emit(OpMapIterNext, iterSlot, 0, 0)
		// OpMapIterNext pushes key then val.
		if st.ValueLocal >= 0 {
			c.emitBindLocal(st.ValueLocal)
		} else {
			c.emit(OpPop, 0, 0, 0)
		}
		if st.Local >= 0 {
			c.emitBindLocal(st.Local)
		} else {
			c.emit(OpPop, 0, 0, 0)
		}
		if err := c.compileBlock(&st.Body, false); err != nil {
			return err
		}
		c.emit(OpJump, int32(loopStart), 0, 0)
		end := int32(len(c.code))
		c.code[exitJump].B = end
		c.endLoop(end)
	case air.StmtBreak:
		if len(c.loops) == 0 {
			return fmt.Errorf("break cannot leave a deferred block")
		}
		loop := &c.loops[len(c.loops)-1]
		jump := c.emit(OpBreak, 0, loop.stackSlot, 0)
		loop.breaks = append(loop.breaks, jump)
	default:
		return fmt.Errorf("unsupported AIR stmt kind %d", st.Kind)
	}
	return nil
}

func (c *funcCompiler) compileExpr(e *air.Expr) error {
	switch e.Kind {
	case air.ExprConstVoid:
		c.emit(OpConstVoid, 0, 0, 0)
	case air.ExprConstInt:
		v, err := strconv.ParseInt(e.Payload.(*air.TextExprPayload).Value, 0, 64)
		if err != nil {
			return err
		}
		if v >= math.MinInt32 && v <= math.MaxInt32 {
			c.emit(OpConstInt, int32(v), 0, 0)
		} else {
			idx := c.pc.addConst(IntVal(v))
			c.emit(OpConst, idx, 0, 0)
		}
	case air.ExprConstFloat:
		v, err := strconv.ParseFloat(e.Payload.(*air.TextExprPayload).Value, 64)
		if err != nil {
			return err
		}
		idx := c.pc.addConst(FloatVal(v))
		c.emit(OpConst, idx, 0, 0)
	case air.ExprConstBool:
		if e.Payload.(*air.BoolExprPayload).Value {
			c.emit(OpConstBool, 1, 0, 0)
		} else {
			c.emit(OpConstBool, 0, 0, 0)
		}
	case air.ExprConstStr:
		idx := c.pc.addConst(StrVal(e.Payload.(*air.TextExprPayload).Value))
		c.emit(OpConst, idx, 0, 0)
	case air.ExprEnumVariant:
		p := e.Payload.(*air.EnumExprPayload)
		idx := c.pc.addConst(EnumVal(int64(p.Discriminant)))
		c.emit(OpConst, idx, 0, 0)
	case air.ExprLoadLocal:
		c.emitLoadLocal(e.Payload.(*air.LocalExprPayload).Local)
	case air.ExprLoadGlobal:
		c.emit(OpLoadGlobal, int32(e.Payload.(*air.GlobalExprPayload).Global), 0, 0)
	case air.ExprFunctionRef:
		p := e.Payload.(*air.CallExprPayload)
		c.emit(OpFunctionRef, int32(p.Function), 0, c.typeArgs(p.TypeArgs))
	case air.ExprPanic:
		if err := c.compileExpr(e.Target); err != nil {
			return err
		}
		c.emit(OpPanic, 0, 0, 0)

	// References
	case air.ExprMutRef:
		p := e.Payload.(*air.ReferenceExprPayload)
		switch p.Mode {
		case air.ExistingReference:
			return c.compileExpr(e.Target)
		case air.AddressablePlace:
			switch e.Target.Kind {
			case air.ExprLoadLocal:
				loc := e.Target.Payload.(*air.LocalExprPayload).Local
				c.emit(OpAddrLocal, int32(loc), 0, 0)
			case air.ExprGetField:
				if err := c.compileExpr(e.Target.Target); err != nil {
					return err
				}
				field := e.Target.Payload.(*air.FieldExprPayload).Field
				c.emit(OpFieldAddr, int32(field), 0, 0)
			case air.ExprListAt:
				if err := c.compileExpr(e.Target.Target); err != nil {
					return err
				}
				if err := c.compileExpr(&e.Target.Args[0]); err != nil {
					return err
				}
				c.emit(OpElemAddr, 0, 0, 0)
			default:
				if err := c.compileExpr(e.Target); err != nil {
					return err
				}
				c.emit(OpBoxFresh, 0, 0, 0)
			}
		case air.FreshValue:
			if err := c.compileExpr(e.Target); err != nil {
				return err
			}
			c.emit(OpBoxFresh, 0, 0, 0)
		default:
			return fmt.Errorf("invalid ExprMutRef mode %d", p.Mode)
		}
	case air.ExprDeref:
		if err := c.compileExpr(e.Target); err != nil {
			return err
		}
		c.emit(OpDeref, 0, 0, 0)

	// Arithmetic
	case air.ExprIntAdd:
		bp := e.Payload.(*air.BinaryExprPayload)
		if k, ok := parseSmallInt(bp.Right); ok {
			if err := c.compileExpr(bp.Left); err != nil {
				return err
			}
			c.emit(OpAddIntConst, k, 0, 0)
			return nil
		}
		return c.compileBin(bp, OpIntAdd)
	case air.ExprIntSub:
		bp := e.Payload.(*air.BinaryExprPayload)
		if k, ok := parseSmallInt(bp.Right); ok {
			if bp.Left.Kind == air.ExprLoadLocal {
				loc := bp.Left.Payload.(*air.LocalExprPayload).Local
				if !c.isBoxed(loc) {
					c.emit(OpLoadLocalSubConst, int32(loc), k, 0)
					return nil
				}
			}
			if err := c.compileExpr(bp.Left); err != nil {
				return err
			}
			c.emit(OpSubIntConst, k, 0, 0)
			return nil
		}
		return c.compileBin(bp, OpIntSub)
	case air.ExprIntMul:
		bp := e.Payload.(*air.BinaryExprPayload)
		if k, ok := parseSmallInt(bp.Right); ok {
			if err := c.compileExpr(bp.Left); err != nil {
				return err
			}
			c.emit(OpMulIntConst, k, 0, 0)
			return nil
		}
		return c.compileBin(bp, OpIntMul)
	case air.ExprIntDiv:
		return c.compileBin(e.Payload.(*air.BinaryExprPayload), OpIntDiv)
	case air.ExprIntMod:
		bp := e.Payload.(*air.BinaryExprPayload)
		if k, ok := parseSmallInt(bp.Right); ok {
			if err := c.compileExpr(bp.Left); err != nil {
				return err
			}
			c.emit(OpModIntConst, k, 0, 0)
			return nil
		}
		return c.compileBin(bp, OpIntMod)
	case air.ExprIntBitAnd:
		return c.compileBin(e.Payload.(*air.BinaryExprPayload), OpIntBitAnd)
	case air.ExprIntBitOr:
		return c.compileBin(e.Payload.(*air.BinaryExprPayload), OpIntBitOr)
	case air.ExprIntBitXor:
		return c.compileBin(e.Payload.(*air.BinaryExprPayload), OpIntBitXor)
	case air.ExprIntShl:
		return c.compileBin(e.Payload.(*air.BinaryExprPayload), OpIntShl)
	case air.ExprIntShr:
		return c.compileBin(e.Payload.(*air.BinaryExprPayload), OpIntShr)
	case air.ExprIntBitNot:
		if err := c.compileExpr(e.Target); err != nil {
			return err
		}
		c.emit(OpIntBitNot, 0, 0, 0)
	case air.ExprFloatAdd:
		return c.compileBin(e.Payload.(*air.BinaryExprPayload), OpFloatAdd)
	case air.ExprFloatSub:
		return c.compileBin(e.Payload.(*air.BinaryExprPayload), OpFloatSub)
	case air.ExprFloatMul:
		return c.compileBin(e.Payload.(*air.BinaryExprPayload), OpFloatMul)
	case air.ExprFloatDiv:
		return c.compileBin(e.Payload.(*air.BinaryExprPayload), OpFloatDiv)
	case air.ExprNeg:
		if err := c.compileExpr(e.Target); err != nil {
			return err
		}
		if c.isFloatType(e.Type) {
			c.emit(OpFloatNeg, 0, 0, 0)
		} else {
			c.emit(OpIntNeg, 0, 0, 0)
		}

	// Comparisons & logical ops
	case air.ExprEq:
		return c.compileBin(e.Payload.(*air.BinaryExprPayload), OpEq)
	case air.ExprNotEq:
		return c.compileBin(e.Payload.(*air.BinaryExprPayload), OpNotEq)
	case air.ExprLt:
		bp := e.Payload.(*air.BinaryExprPayload)
		if c.isFloatType(bp.Left.Type) {
			return c.compileBin(bp, OpFloatLt)
		}
		if c.isStrType(bp.Left.Type) {
			return c.compileBin(bp, OpStrLt)
		}
		return c.compileBin(bp, OpLt)
	case air.ExprLte:
		bp := e.Payload.(*air.BinaryExprPayload)
		if c.isFloatType(bp.Left.Type) {
			return c.compileBin(bp, OpFloatLte)
		}
		if c.isStrType(bp.Left.Type) {
			return c.compileBin(bp, OpStrLte)
		}
		return c.compileBin(bp, OpLte)
	case air.ExprGt:
		bp := e.Payload.(*air.BinaryExprPayload)
		if c.isFloatType(bp.Left.Type) {
			return c.compileBin(bp, OpFloatGt)
		}
		if c.isStrType(bp.Left.Type) {
			return c.compileBin(bp, OpStrGt)
		}
		return c.compileBin(bp, OpGt)
	case air.ExprGte:
		bp := e.Payload.(*air.BinaryExprPayload)
		if c.isFloatType(bp.Left.Type) {
			return c.compileBin(bp, OpFloatGte)
		}
		if c.isStrType(bp.Left.Type) {
			return c.compileBin(bp, OpStrGte)
		}
		return c.compileBin(bp, OpGte)
	case air.ExprNot:
		if err := c.compileExpr(e.Target); err != nil {
			return err
		}
		c.emit(OpNot, 0, 0, 0)
	case air.ExprAnd:
		// Short-circuit AND
		bp := e.Payload.(*air.BinaryExprPayload)
		if err := c.compileExpr(bp.Left); err != nil {
			return err
		}
		c.emit(OpDup, 0, 0, 0)
		jEnd := c.emit(OpJumpIfFalse, 0, 0, 0)
		c.emit(OpPop, 0, 0, 0)
		if err := c.compileExpr(bp.Right); err != nil {
			return err
		}
		c.code[jEnd].A = int32(len(c.code))
	case air.ExprOr:
		// Short-circuit OR
		bp := e.Payload.(*air.BinaryExprPayload)
		if err := c.compileExpr(bp.Left); err != nil {
			return err
		}
		c.emit(OpDup, 0, 0, 0)
		jEnd := c.emit(OpJumpIfTrue, 0, 0, 0)
		c.emit(OpPop, 0, 0, 0)
		if err := c.compileExpr(bp.Right); err != nil {
			return err
		}
		c.code[jEnd].A = int32(len(c.code))

	// Control flow
	case air.ExprStrOp:
		payload, _ := e.Payload.(*air.StrOpExprPayload)
		if payload == nil {
			return fmt.Errorf("a string operation with no name")
		}
		op, ok := strOpIndex[payload.Op]
		if !ok {
			return fmt.Errorf("unknown string operation %s", payload.Op)
		}
		operands := len(e.Args)
		if e.Target != nil {
			if err := c.compileExpr(e.Target); err != nil {
				return err
			}
			operands++
		}
		for i := range e.Args {
			if err := c.compileExpr(&e.Args[i]); err != nil {
				return err
			}
		}
		shape := int32(0)
		switch payload.Op {
		case "parse":
			if maybe, ok := c.typeInfo(e.Type); ok {
				shape = c.numberShape(maybe.Elem)
			}
		case "format":
			shape = c.numberShape(e.Args[0].Type)
		}
		c.emit(OpStrOp, int32(op), shape, int32(operands))
	case air.ExprListWrite:
		if err := c.compileExpr(e.Target); err != nil {
			return err
		}
		if err := c.compileExpr(&e.Args[0]); err != nil {
			return err
		}
		c.emit(OpListWrite, 0, 0, 0)
	case air.ExprMath:
		payload, _ := e.Payload.(*air.MathExprPayload)
		if payload == nil {
			return fmt.Errorf("a math operation with no name")
		}
		op, ok := mathOpIndex[payload.Op]
		if !ok {
			return fmt.Errorf("unknown math operation %s", payload.Op)
		}
		for i := range e.Args {
			if err := c.compileExpr(&e.Args[i]); err != nil {
				return err
			}
		}
		floats := int32(0)
		if ti, ok := c.typeInfo(e.Type); ok && (ti.Kind == air.TypeFloat64 || (ti.Kind == air.TypeScalar && ti.Name == "Float32")) {
			floats = 1
		}
		c.emit(OpMath, int32(op), floats, int32(len(e.Args)))
	case air.ExprUnsafeBlock, air.ExprUnsafeCast, air.ExprUnsafeIsNil:
		return fmt.Errorf("unsafe is not supported in interpreted mode")
	case air.ExprBlock:
		p := e.Payload.(*air.BlockExprPayload)
		if err := c.compileBlock(&p.Body, true); err != nil {
			return err
		}
		if p.Body.Result == nil {
			c.emit(OpConstVoid, 0, 0, 0)
		}
	case air.ExprIf:
		p := e.Payload.(*air.IfExprPayload)
		if err := c.compileExpr(p.Condition); err != nil {
			return err
		}
		jFalse := c.emit(OpJumpIfFalse, 0, 0, 0)
		if err := c.compileBlock(&p.Then, true); err != nil {
			return err
		}
		if p.Then.Result == nil {
			c.emit(OpConstVoid, 0, 0, 0)
		}
		jEnd := c.emit(OpJump, 0, 0, 0)
		c.code[jFalse].A = int32(len(c.code))
		if err := c.compileBlock(&p.Else, true); err != nil {
			return err
		}
		if p.Else.Result == nil {
			c.emit(OpConstVoid, 0, 0, 0)
		}
		c.code[jEnd].A = int32(len(c.code))
	case air.ExprMatch:
		return c.compileMatch(e)
	case air.ExprMatchMaybe:
		p := e.Payload.(*air.MaybeMatchExprPayload)
		if err := c.compileExpr(e.Target); err != nil {
			return err
		}
		c.emit(OpDup, 0, 0, 0)
		c.emit(OpMaybeIsSome, 0, 0, 0)
		jNone := c.emit(OpJumpIfFalse, 0, 0, 0)
		c.emit(OpMaybeUnwrap, 0, 0, 0)
		if p.SomeLocal >= 0 {
			c.emitBindLocal(p.SomeLocal)
		} else {
			c.emit(OpPop, 0, 0, 0)
		}
		if err := c.compileBlock(&p.Some, true); err != nil {
			return err
		}
		if p.Some.Result == nil {
			c.emit(OpConstVoid, 0, 0, 0)
		}
		jEnd := c.emit(OpJump, 0, 0, 0)
		c.code[jNone].A = int32(len(c.code))
		c.emit(OpPop, 0, 0, 0)
		if err := c.compileBlock(&p.None, true); err != nil {
			return err
		}
		if p.None.Result == nil {
			c.emit(OpConstVoid, 0, 0, 0)
		}
		c.code[jEnd].A = int32(len(c.code))

	// Calls
	case air.ExprCall:
		p := e.Payload.(*air.CallExprPayload)
		if err := c.compileOrderedArgs(e.Args, p.ArgOrder); err != nil {
			return err
		}
		c.emit(OpCall, int32(p.Function), int32(len(e.Args)), c.typeArgs(p.TypeArgs))
	case air.ExprMakeClosure:
		p := e.Payload.(*air.CallExprPayload)
		childFn := &c.pc.air.Functions[p.Function]
		modes := make([]air.CaptureMode, len(childFn.Captures))
		for i, cap := range childFn.Captures {
			modes[i] = cap.Mode
		}
		specIdx := int32(len(c.pc.bp.ClosureSpecs))
		c.pc.bp.ClosureSpecs = append(c.pc.bp.ClosureSpecs, ClosureSpec{
			FnID:          p.Function,
			CaptureLocals: append([]air.LocalID(nil), p.CaptureLocals...),
			CaptureModes:  modes,
			TypeArgs:      append([]air.TypeID(nil), p.TypeArgs...),
		})
		c.emit(OpMakeClosure, specIdx, 0, 0)
	case air.ExprCallClosure:
		p, _ := e.Payload.(*air.CallExprPayload)
		if err := c.compileExpr(e.Target); err != nil {
			return err
		}
		var order []int
		if p != nil {
			order = p.ArgOrder
		}
		if err := c.compileOrderedArgs(e.Args, order); err != nil {
			return err
		}
		c.emit(OpCallClosure, int32(len(e.Args)), 0, 0)
	case air.ExprTraitUpcast:
		p := e.Payload.(*air.TraitExprPayload)
		if err := c.compileExpr(e.Target); err != nil {
			return err
		}
		c.emit(OpTraitUpcast, int32(p.Trait), int32(p.Impl), 0)
	case air.ExprTraitRefProject:
		p := e.Payload.(*air.TraitExprPayload)
		if err := c.compileExpr(e.Target); err != nil {
			return err
		}
		c.emit(OpTraitRefProject, int32(p.Trait), int32(p.Impl), 0)
	case air.ExprCallTrait:
		p := e.Payload.(*air.TraitExprPayload)
		if err := c.compileExpr(e.Target); err != nil {
			return err
		}
		if err := c.compileOrderedArgs(e.Args, p.ArgOrder); err != nil {
			return err
		}
		c.emit(OpCallTrait, int32(len(e.Args)), int32(p.Method), 0)
	case air.ExprAsyncStart, air.ExprMakeChannel, air.ExprChannelSend, air.ExprChannelRecv, air.ExprChannelClose, air.ExprChannelNarrow, air.ExprSelect:
		return c.compileConcurrency(e)
	case air.ExprForeignCall:
		idx, err := c.pc.addForeignCall(e)
		if err != nil {
			return err
		}
		if err := c.compileOperandSnapshots(e.Args); err != nil {
			return err
		}
		c.emit(OpCallForeign, idx, int32(len(e.Args)), 0)
	case air.ExprInterfaceConversion, air.ExprToAny, air.ExprScalarConvert:
		// In a dynamically-tagged Value VM, Any/interface conversion is a no-op!
		return c.compileExpr(e.Target)

	// Strings & conversions
	case air.ExprStrConcat:
		return c.compileBin(e.Payload.(*air.BinaryExprPayload), OpStrConcat)
	case air.ExprToStr:
		if err := c.compileExpr(e.Target); err != nil {
			return err
		}
		c.emit(OpToStr, 0, 0, 0)
	case air.ExprToInt:
		if err := c.compileExpr(e.Target); err != nil {
			return err
		}
		c.emit(OpToInt, 0, 0, 0)
	case air.ExprToF64:
		if err := c.compileExpr(e.Target); err != nil {
			return err
		}
		c.emit(OpToF64, 0, 0, 0)
	case air.ExprStrSize:
		if err := c.compileExpr(e.Target); err != nil {
			return err
		}
		c.emit(OpStrSize, 0, 0, 0)
	case air.ExprStrIsEmpty:
		if err := c.compileExpr(e.Target); err != nil {
			return err
		}
		c.emit(OpStrIsEmpty, 0, 0, 0)
	case air.ExprStrContains:
		if err := c.compileExpr(e.Target); err != nil {
			return err
		}
		if err := c.compileExpr(&e.Args[0]); err != nil {
			return err
		}
		c.emit(OpStrContains, 0, 0, 0)
	case air.ExprStrReplace:
		if err := c.compileExpr(e.Target); err != nil {
			return err
		}
		for i := range e.Args {
			if err := c.compileExpr(&e.Args[i]); err != nil {
				return err
			}
		}
		c.emit(OpStrReplace, 0, 0, 0)
	case air.ExprStrReplaceAll:
		if err := c.compileExpr(e.Target); err != nil {
			return err
		}
		for i := range e.Args {
			if err := c.compileExpr(&e.Args[i]); err != nil {
				return err
			}
		}
		c.emit(OpStrReplaceAll, 0, 0, 0)
	case air.ExprStrStartsWith:
		if err := c.compileExpr(e.Target); err != nil {
			return err
		}
		if err := c.compileExpr(&e.Args[0]); err != nil {
			return err
		}
		c.emit(OpStrStartsWith, 0, 0, 0)
	case air.ExprStrEndsWith:
		if err := c.compileExpr(e.Target); err != nil {
			return err
		}
		if err := c.compileExpr(&e.Args[0]); err != nil {
			return err
		}
		c.emit(OpStrEndsWith, 0, 0, 0)
	case air.ExprStrTrim:
		if err := c.compileExpr(e.Target); err != nil {
			return err
		}
		c.emit(OpStrTrim, 0, 0, 0)
	case air.ExprStrAt:
		if err := c.compileExpr(e.Target); err != nil {
			return err
		}
		if err := c.compileExpr(&e.Args[0]); err != nil {
			return err
		}
		c.emit(OpStrAt, 0, 0, 0)
	case air.ExprStrSlice:
		if err := c.compileExpr(e.Target); err != nil {
			return err
		}
		for i := range e.Args {
			if err := c.compileExpr(&e.Args[i]); err != nil {
				return err
			}
		}
		c.emit(OpStrSlice, 0, 0, 0)
	case air.ExprStrBytes:
		if err := c.compileExpr(e.Target); err != nil {
			return err
		}
		c.emit(OpStrBytes, 0, 0, 0)
	case air.ExprStrRunes:
		if err := c.compileExpr(e.Target); err != nil {
			return err
		}
		c.emit(OpStrRunes, 0, 0, 0)

	// Structs & tuples
	case air.ExprMakeStruct:
		p := e.Payload.(*air.AggregateExprPayload)
		structTypeID := e.Type
		ti, _ := c.typeInfo(structTypeID)
		if ti.Kind == air.TypeReference {
			structTypeID = ti.Elem
			ti, _ = c.typeInfo(structTypeID)
		}
		numFields := len(ti.Fields)
		provided := make([]int32, numFields)
		for i := range provided {
			provided[i] = -1
		}
		for _, f := range p.Fields {
			if err := c.compileExpr(&f.Value); err != nil {
				return err
			}
			t := c.allocTemp()
			provided[f.Index] = t
			c.emit(OpStoreLocal, t, 0, 0)
		}
		for i, t := range provided {
			if t >= 0 {
				c.emit(OpLoadLocal, t, 0, 0)
			} else {
				c.emitZeroValue(ti.Fields[i].Type)
			}
		}
		c.emit(OpMakeStruct, int32(structTypeID), int32(numFields), 0)
	case air.ExprGetField:
		if err := c.compileExpr(e.Target); err != nil {
			return err
		}
		c.emit(OpGetField, int32(e.Payload.(*air.FieldExprPayload).Field), 0, 0)
	case air.ExprMakeTuple:
		if err := c.compileOperandSnapshots(e.Args); err != nil {
			return err
		}
		c.emit(OpMakeTuple, int32(len(e.Args)), 0, 0)
	case air.ExprTupleElem:
		if err := c.compileExpr(e.Target); err != nil {
			return err
		}
		c.emit(OpTupleElem, int32(e.Payload.(*air.FieldExprPayload).Field), 0, 0)

	// Unions
	case air.ExprUnionWrap:
		if err := c.compileExpr(e.Target); err != nil {
			return err
		}
		c.emit(OpUnionWrap, int32(e.Payload.(*air.TagExprPayload).Tag), 0, 0)

	// Lists
	case air.ExprMakeList, air.ExprMakeFixedArray:
		if err := c.compileOperandSnapshots(e.Args); err != nil {
			return err
		}
		array := int32(0)
		if e.Kind == air.ExprMakeFixedArray {
			array = 1
		}
		c.emit(OpMakeList, int32(len(e.Args)), array, 0)
	case air.ExprMakeListSized:
		if err := c.compileOrderedArgs(e.Args, e.ArgOrder()); err != nil {
			return err
		}
		ti, _ := c.typeInfo(e.Type)
		c.emit(OpMakeListSized, int32(ti.Elem), int32(len(e.Args)), 0)
	case air.ExprListAt:
		if err := c.compileExpr(e.Target); err != nil {
			return err
		}
		if err := c.compileExpr(&e.Args[0]); err != nil {
			return err
		}
		c.emit(OpListAt, 0, 0, 0)
	case air.ExprListAtChecked:
		if err := c.compileExpr(e.Target); err != nil {
			return err
		}
		if err := c.compileExpr(&e.Args[0]); err != nil {
			return err
		}
		c.emit(OpListAtChecked, 0, 0, 0)
	case air.ExprListSlice:
		if err := c.compileExpr(e.Target); err != nil {
			return err
		}
		for i := range e.Args {
			if err := c.compileExpr(&e.Args[i]); err != nil {
				return err
			}
		}
		c.emit(OpListSlice, 0, 0, 0)
	case air.ExprListSize:
		if err := c.compileExpr(e.Target); err != nil {
			return err
		}
		c.emit(OpListSize, 0, 0, 0)
	case air.ExprListIsEmpty:
		if err := c.compileExpr(e.Target); err != nil {
			return err
		}
		c.emit(OpListIsEmpty, 0, 0, 0)
	case air.ExprListPush:
		if err := c.compileExpr(e.Target); err != nil {
			return err
		}
		if err := c.compileExpr(&e.Args[0]); err != nil {
			return err
		}
		c.emit(OpListPush, 0, 0, 0)
	case air.ExprListPrepend:
		if err := c.compileExpr(e.Target); err != nil {
			return err
		}
		if err := c.compileExpr(&e.Args[0]); err != nil {
			return err
		}
		c.emit(OpListPrepend, 0, 0, 0)
	case air.ExprListSet:
		if err := c.compileExpr(e.Target); err != nil {
			return err
		}
		for i := range e.Args {
			if err := c.compileExpr(&e.Args[i]); err != nil {
				return err
			}
		}
		c.emit(OpListSet, 0, 0, 0)
	case air.ExprListStore:
		if err := c.compileExpr(e.Target); err != nil {
			return err
		}
		for i := range e.Args {
			if err := c.compileExpr(&e.Args[i]); err != nil {
				return err
			}
		}
		c.emit(OpListStore, 0, 0, 0)
	case air.ExprListSwap:
		if err := c.compileExpr(e.Target); err != nil {
			return err
		}
		for i := range e.Args {
			if err := c.compileExpr(&e.Args[i]); err != nil {
				return err
			}
		}
		c.emit(OpListSwap, 0, 0, 0)
	case air.ExprListTruncate:
		if err := c.compileExpr(e.Target); err != nil {
			return err
		}
		if err := c.compileExpr(&e.Args[0]); err != nil {
			return err
		}
		c.emit(OpListTruncate, 0, 0, 0)
	case air.ExprListPop, air.ExprListAppend, air.ExprListReserve:
		if err := c.compileExpr(e.Target); err != nil {
			return err
		}
		if err := c.compileOrderedArgs(e.Args, e.ArgOrder()); err != nil {
			return err
		}
		switch e.Kind {
		case air.ExprListPop:
			c.emit(OpListPop, 0, 0, 0)
		case air.ExprListReserve:
			c.emit(OpListReserve, 0, 0, 0)
		default:
			c.emit(OpListAppend, 0, 0, 0)
		}
	case air.ExprListSort:
		if err := c.compileExpr(e.Target); err != nil {
			return err
		}
		if err := c.compileExpr(&e.Args[0]); err != nil {
			return err
		}
		c.emit(OpListSort, 0, 0, 0)
	case air.ExprListToList:
		if err := c.compileExpr(e.Target); err != nil {
			return err
		}
		c.emit(OpListToList, 0, 0, 0)
	case air.ExprCopy:
		if err := c.compileExpr(e.Target); err != nil {
			return err
		}
		c.emit(OpDeepCopy, 0, 0, 0)

	// Maps
	case air.ExprMakeMap:
		p, _ := e.Payload.(*air.AggregateExprPayload)
		var n int32
		if p != nil {
			n = int32(len(p.Entries))
			for i := range p.Entries {
				if err := c.compileExpr(&p.Entries[i].Key); err != nil {
					return err
				}
				if err := c.compileExpr(&p.Entries[i].Value); err != nil {
					return err
				}
				if i+1 < len(p.Entries) {
					c.emit(OpCopyValue, 0, 0, 0)
				}
			}
		}
		c.emit(OpMakeMap, n, 0, 0)
	case air.ExprMapGet:
		if err := c.compileExpr(e.Target); err != nil {
			return err
		}
		if err := c.compileExpr(&e.Args[0]); err != nil {
			return err
		}
		c.emit(OpMapGet, 0, 0, 0)
	case air.ExprMapSet:
		if err := c.compileExpr(e.Target); err != nil {
			return err
		}
		for i := range e.Args {
			if err := c.compileExpr(&e.Args[i]); err != nil {
				return err
			}
		}
		c.emit(OpMapSet, 0, 0, 0)
	case air.ExprMapHas:
		if err := c.compileExpr(e.Target); err != nil {
			return err
		}
		if err := c.compileExpr(&e.Args[0]); err != nil {
			return err
		}
		c.emit(OpMapHas, 0, 0, 0)
	case air.ExprMapDelete:
		if err := c.compileExpr(e.Target); err != nil {
			return err
		}
		if err := c.compileExpr(&e.Args[0]); err != nil {
			return err
		}
		c.emit(OpMapDelete, 0, 0, 0)
	case air.ExprMapKeys:
		if err := c.compileExpr(e.Target); err != nil {
			return err
		}
		c.emit(OpMapKeys, 0, 0, 0)
	case air.ExprMapSize:
		if err := c.compileExpr(e.Target); err != nil {
			return err
		}
		c.emit(OpMapSize, 0, 0, 0)

	// Maybe
	case air.ExprMakeMaybeSome:
		if err := c.compileExpr(e.Target); err != nil {
			return err
		}
		c.emit(OpMakeMaybeSome, 0, 0, 0)
	case air.ExprMakeMaybeNone, air.ExprMakeMaybeNew:
		c.emit(OpMakeMaybeNone, 0, 0, 0)
	case air.ExprMaybeIsSome:
		if err := c.compileExpr(e.Target); err != nil {
			return err
		}
		c.emit(OpMaybeIsSome, 0, 0, 0)
	case air.ExprMaybeIsNone:
		if err := c.compileExpr(e.Target); err != nil {
			return err
		}
		c.emit(OpMaybeIsNone, 0, 0, 0)
	case air.ExprMaybeExpect, air.ExprMaybeOr:
		return c.compileLazyFallback(e, OpMaybeIsSome, OpMaybeUnwrap, e.Kind == air.ExprMaybeExpect)
	case air.ExprMaybeMap, air.ExprMaybeAndThen:
		return c.compileAdapter(e, OpMaybeIsSome, OpMaybeUnwrap, OpMakeMaybeSome, e.Kind == air.ExprMaybeMap)
	case air.ExprMaybeSet:
		if err := c.compileExpr(e.Target); err != nil {
			return err
		}
		if err := c.compileExpr(&e.Args[0]); err != nil {
			return err
		}
		c.emit(OpMaybeSet, 0, 0, 0)
	case air.ExprMaybeClear:
		if err := c.compileExpr(e.Target); err != nil {
			return err
		}
		c.emit(OpMaybeClear, 0, 0, 0)

	// Result & Error
	case air.ExprMakeResultOk:
		if err := c.compileExpr(e.Target); err != nil {
			return err
		}
		c.emit(OpMakeResultOk, 0, 0, 0)
	case air.ExprMakeResultErr:
		if err := c.compileExpr(e.Target); err != nil {
			return err
		}
		c.emit(OpMakeResultErr, 0, 0, 0)
	case air.ExprMakeError:
		if err := c.compileExpr(e.Target); err != nil {
			return err
		}
		c.emit(OpMakeError, 0, 0, 0)
	case air.ExprResultIsOk:
		if err := c.compileExpr(e.Target); err != nil {
			return err
		}
		c.emit(OpResultIsOk, 0, 0, 0)
	case air.ExprResultIsErr:
		if err := c.compileExpr(e.Target); err != nil {
			return err
		}
		c.emit(OpResultIsErr, 0, 0, 0)
	case air.ExprResultExpect, air.ExprResultOr:
		return c.compileLazyFallback(e, OpResultIsOk, OpResultUnwrap, e.Kind == air.ExprResultExpect)
	case air.ExprResultExpectErr:
		return c.compileLazyFallback(e, OpResultIsErr, OpResultUnwrap, true)
	case air.ExprResultMap, air.ExprResultAndThen:
		return c.compileAdapter(e, OpResultIsOk, OpResultUnwrap, OpMakeResultOk, e.Kind == air.ExprResultMap)
	case air.ExprResultMapErr:
		return c.compileAdapter(e, OpResultIsErr, OpResultUnwrap, OpMakeResultErr, true)
	case air.ExprTryResult:
		p, _ := e.Payload.(*air.TryExprPayload)
		if err := c.compileExpr(e.Target); err != nil {
			return err
		}
		c.emit(OpDup, 0, 0, 0)
		c.emit(OpResultIsOk, 0, 0, 0)
		jOk := c.emit(OpJumpIfTrue, 0, 0, 0)
		if p == nil {
			c.emit(OpReturn, 0, 0, 0)
		} else {
			c.emit(OpResultUnwrap, 0, 0, 0)
			if p.CatchLocal >= 0 {
				c.emitStoreLocal(p.CatchLocal)
			} else {
				c.emit(OpPop, 0, 0, 0)
			}
			if err := c.compileBlock(&p.Catch, true); err != nil {
				return err
			}
			if p.Catch.Result == nil {
				c.emit(OpConstVoid, 0, 0, 0)
			}
			c.emit(OpReturn, 0, 0, 0)
		}
		c.code[jOk].A = int32(len(c.code))
		c.emit(OpResultUnwrap, 0, 0, 0)
	case air.ExprTryMaybe:
		p, _ := e.Payload.(*air.TryExprPayload)
		if err := c.compileExpr(e.Target); err != nil {
			return err
		}
		c.emit(OpDup, 0, 0, 0)
		c.emit(OpMaybeIsSome, 0, 0, 0)
		jSome := c.emit(OpJumpIfTrue, 0, 0, 0)
		if p == nil {
			c.emit(OpReturn, 0, 0, 0)
		} else {
			c.emit(OpPop, 0, 0, 0)
			if err := c.compileBlock(&p.Catch, true); err != nil {
				return err
			}
			if p.Catch.Result == nil {
				c.emit(OpConstVoid, 0, 0, 0)
			}
			c.emit(OpReturn, 0, 0, 0)
		}
		c.code[jSome].A = int32(len(c.code))
		c.emit(OpMaybeUnwrap, 0, 0, 0)

	default:
		return fmt.Errorf("unsupported AIR expr kind %d", e.Kind)
	}
	return nil
}

// canFuseMapFallback restricts the shortcut to raw, non-reference scalar
// payloads of native maps. Nested Maybe, aggregates, and open types keep the
// general lowering.
func (c *funcCompiler) canFuseMapFallback(e *air.Expr) bool {
	get := e.Target
	if e.Kind != air.ExprMaybeOr || len(e.Args) != 1 || get == nil ||
		get.Kind != air.ExprMapGet || get.Target == nil || len(get.Args) != 1 {
		return false
	}
	if p := e.MaybeCallPayload(); p != nil && p.ReturnsReference {
		return false
	}
	receiver, ok := c.typeInfo(get.Target.Type)
	if ok && receiver.Kind == air.TypeReference {
		receiver, ok = c.typeInfo(receiver.Elem)
	}
	if !ok || receiver.Kind != air.TypeMap || receiver.Value != e.Type {
		return false
	}
	maybe, ok := c.typeInfo(get.Type)
	if !ok || maybe.Kind != air.TypeMaybe || maybe.Elem != e.Type {
		return false
	}
	value, ok := c.typeInfo(e.Type)
	if !ok {
		return false
	}
	switch value.Kind {
	case air.TypeInt, air.TypeFloat64, air.TypeBool, air.TypeByte, air.TypeRune, air.TypeStr, air.TypeEnum:
		return true
	}
	return false
}

func (c *funcCompiler) compileLazyFallback(e *air.Expr, test, unwrap Op, expect bool) error {
	if err := c.compileExpr(e.Target); err != nil {
		return err
	}
	lookup := len(c.code) - 1
	c.emit(OpDup, 0, 0, 0)
	c.emit(test, 0, 0, 0)
	missing := c.emit(OpJumpIfFalse, 0, 0, 0)
	c.emit(unwrap, 0, 0, 0)
	done := c.emit(OpJump, 0, 0, 0)
	c.code[missing].A = int32(len(c.code))
	c.emit(OpPop, 0, 0, 0)
	fallback := len(c.code)
	if err := c.compileExpr(&e.Args[0]); err != nil {
		return err
	}
	if expect {
		c.emit(OpPanic, 0, 0, 0)
	}
	join := len(c.code)
	c.code[done].A = int32(join)
	if c.canFuseMapFallback(e) && c.code[lookup].Op == OpMapGet {
		// Replace only the lookup. An execution with limits or cancellation
		// falls through to the original sequence at the original PCs.
		c.code[lookup] = Inst{Op: OpMapGetOr, A: int32(join), B: int32(fallback)}
	}
	return nil
}

func (c *funcCompiler) compileAdapter(e *air.Expr, test, unwrap, wrap Op, rewrap bool) error {
	if err := c.compileExpr(e.Target); err != nil {
		return err
	}
	if err := c.compileExpr(&e.Args[0]); err != nil {
		return err
	}
	callback := c.allocTemp()
	c.emit(OpStoreLocalRaw, callback, 0, 0)
	c.emit(OpDup, 0, 0, 0)
	c.emit(test, 0, 0, 0)
	skip := c.emit(OpJumpIfFalse, 0, 0, 0)
	c.emit(unwrap, 0, 0, 0)
	c.emit(OpLoadLocal, callback, 0, 0)
	c.emit(OpSwap, 0, 0, 0)
	c.emit(OpCallClosure, 1, 0, 0)
	if rewrap {
		c.emit(wrap, 0, 0, 0)
	}
	c.code[skip].A = int32(len(c.code))
	return nil
}

func (c *funcCompiler) compileBin(bp *air.BinaryExprPayload, op Op) error {
	if err := c.compileExpr(bp.Left); err != nil {
		return err
	}
	if err := c.compileExpr(bp.Right); err != nil {
		return err
	}
	c.emit(op, 0, 0, 0)
	return nil
}

func (c *funcCompiler) compileOperandSnapshots(operands []air.Expr) error {
	for i := range operands {
		if err := c.compileExpr(&operands[i]); err != nil {
			return err
		}
		if i+1 < len(operands) {
			// A later operand can mutate this value through an alias.
			// CloneValue snapshots aggregates but preserves explicit references.
			c.emit(OpCopyValue, 0, 0, 0)
		}
	}
	return nil
}

func (c *funcCompiler) compileOrderedArgs(args []air.Expr, order []int) error {
	if len(order) == 0 {
		return c.compileOperandSnapshots(args)
	}
	// Evaluate in source order into temp slots, then push in parameter order.
	temps := make([]int32, len(args))
	for _, idx := range order {
		if err := c.compileExpr(&args[idx]); err != nil {
			return err
		}
		t := c.allocTemp()
		temps[idx] = t
		c.emit(OpStoreLocal, t, 0, 0)
	}
	for i := range args {
		c.emit(OpLoadLocal, temps[i], 0, 0)
	}
	return nil
}

func (c *funcCompiler) emitZeroValue(tid air.TypeID) {
	ti, ok := c.typeInfo(tid)
	if !ok {
		c.emit(OpConstVoid, 0, 0, 0)
		return
	}
	switch ti.Kind {
	case air.TypeInt:
		c.emit(OpConstInt, 0, 0, 0)
	case air.TypeFloat64:
		c.emit(OpConst, c.pc.addConst(FloatVal(0)), 0, 0)
	case air.TypeBool:
		c.emit(OpConstBool, 0, 0, 0)
	case air.TypeStr:
		c.emit(OpConst, c.pc.addConst(StrVal("")), 0, 0)
	case air.TypeByte:
		c.emit(OpConst, c.pc.addConst(ByteVal(0)), 0, 0)
	case air.TypeRune:
		c.emit(OpConst, c.pc.addConst(RuneVal(0)), 0, 0)
	case air.TypeChannel, air.TypeReceiver, air.TypeSender:
		c.emit(OpConst, c.pc.addConst(ForeignVal((chan Value)(nil))), 0, 0)
	case air.TypeMaybe:
		c.emit(OpMakeMaybeNone, 0, 0, 0)
	case air.TypeList, air.TypeSlice:
		c.emit(OpMakeList, 0, 0, 0)
	case air.TypeMap:
		c.emit(OpMakeMap, 0, 0, 0)
	case air.TypeStruct:
		for _, f := range ti.Fields {
			c.emitZeroValue(f.Type)
		}
		c.emit(OpMakeStruct, int32(tid), int32(len(ti.Fields)), 0)
	default:
		c.emit(OpConstVoid, 0, 0, 0)
	}
}

func (c *funcCompiler) compileMatch(e *air.Expr) error {
	p := e.Payload.(*air.MatchExprPayload)

	// Fast path: 1-subject bool match on `local <= const` (e.g. `match n <= 1`).
	if len(e.Args) == 1 && p.Tree.Kind == air.DecisionSwitch && len(p.Tree.Cases) == 2 &&
		p.Tree.Fallback == nil && p.Tree.Cases[0].Test.Kind == air.MatchTestBool &&
		p.Tree.Cases[0].Then.Kind == air.DecisionRun && p.Tree.Cases[1].Then.Kind == air.DecisionRun &&
		len(p.Arms[p.Tree.Cases[0].Then.Arm].Bindings) == 0 && len(p.Arms[p.Tree.Cases[1].Then.Arm].Bindings) == 0 {
		trueArm := p.Tree.Cases[0].Then.Arm
		falseArm := p.Tree.Cases[1].Then.Arm
		if !p.Tree.Cases[0].Test.Bool {
			trueArm, falseArm = falseArm, trueArm
		}
		if e.Args[0].Kind == air.ExprLte {
			bp := e.Args[0].Payload.(*air.BinaryExprPayload)
			if bp.Left.Kind == air.ExprLoadLocal && c.isIntType(bp.Left.Type) {
				loc := bp.Left.Payload.(*air.LocalExprPayload).Local
				if k, ok := parseSmallInt(bp.Right); ok && !c.isBoxed(loc) {
					jFalse := c.emit(OpJumpIfLocalGtConst, int32(loc), k, 0)
					if err := c.compileBlock(&p.Arms[trueArm].Body, true); err != nil {
						return err
					}
					if p.Arms[trueArm].Body.Result == nil {
						c.emit(OpConstVoid, 0, 0, 0)
					}
					jEnd := c.emit(OpJump, 0, 0, 0)
					c.code[jFalse].C = int32(len(c.code))
					if err := c.compileBlock(&p.Arms[falseArm].Body, true); err != nil {
						return err
					}
					if p.Arms[falseArm].Body.Result == nil {
						c.emit(OpConstVoid, 0, 0, 0)
					}
					c.code[jEnd].A = int32(len(c.code))
					return nil
				}
			}
		}
	}

	// General decision tree compilation.
	// Evaluate all subjects once into temp slots.
	subjSlots := make([]int32, len(e.Args))
	for i := range e.Args {
		if err := c.compileExpr(&e.Args[i]); err != nil {
			return err
		}
		slot := c.allocTemp()
		subjSlots[i] = slot
		c.emit(OpStoreLocalRaw, slot, 0, 0)
	}

	var endJumps []int
	var emitVar func(vid air.MatchVarID) error
	emitVar = func(vid air.MatchVarID) error {
		mv := p.Vars[vid]
		switch mv.Source {
		case air.MatchVarSubject:
			c.emit(OpLoadLocal, subjSlots[mv.Index], 0, 0)
		case air.MatchVarTupleElem:
			if err := emitVar(mv.Parent); err != nil {
				return err
			}
			c.emit(OpTupleElem, int32(mv.Index), 0, 0)
		case air.MatchVarMaybeSome:
			if err := emitVar(mv.Parent); err != nil {
				return err
			}
			c.emit(OpMaybeUnwrap, 0, 0, 0)
		case air.MatchVarResultOk, air.MatchVarResultErr:
			if err := emitVar(mv.Parent); err != nil {
				return err
			}
			c.emit(OpResultUnwrap, 0, 0, 0)
		case air.MatchVarUnionMember:
			if err := emitVar(mv.Parent); err != nil {
				return err
			}
			c.emit(OpUnionUnwrap, 0, 0, 0)
		default:
			return fmt.Errorf("unsupported match var source %d", mv.Source)
		}
		return nil
	}

	var emitDecision func(d *air.Decision) error
	emitDecision = func(d *air.Decision) error {
		switch d.Kind {
		case air.DecisionFail:
			c.emit(OpConst, c.pc.addConst(StrVal("unreachable match failure")), 0, 0)
			c.emit(OpPanic, 0, 0, 0)
			return nil
		case air.DecisionRun:
			arm := &p.Arms[d.Arm]
			for _, b := range arm.Bindings {
				if err := emitVar(b.Var); err != nil {
					return err
				}
				c.emitBindLocal(b.Local)
			}
			if err := c.compileBlock(&arm.Body, true); err != nil {
				return err
			}
			if arm.Body.Result == nil {
				c.emit(OpConstVoid, 0, 0, 0)
			}
			endJumps = append(endJumps, c.emit(OpJump, 0, 0, 0))
			return nil
		case air.DecisionSwitch:
			if err := emitVar(d.Var); err != nil {
				return err
			}
			for i := range d.Cases {
				cs := &d.Cases[i]
				if d.Fallback == nil && i == len(d.Cases)-1 {
					c.emit(OpPop, 0, 0, 0)
					return emitDecision(&cs.Then)
				}
				var missJump int
				switch cs.Test.Kind {
				case air.MatchTestBool:
					var want int32
					if cs.Test.Bool {
						want = 1
					}
					missJump = c.emit(OpTestNumEq, want, 0, 0)
				case air.MatchTestIntRange:
					start := c.pc.addConst(IntVal(int64(cs.Test.Start)))
					end := c.pc.addConst(IntVal(int64(cs.Test.End)))
					missJump = c.emit(OpTestIntRange, start, end, 0)
				case air.MatchTestStr:
					idx := c.pc.addConst(StrVal(cs.Test.Str))
					missJump = c.emit(OpTestStr, idx, 0, 0)
				case air.MatchTestEnum:
					missJump = c.emit(OpTestNumEq, int32(cs.Test.Discriminant), 0, 0)
				case air.MatchTestMaybeSome:
					missJump = c.emit(OpTestNumEq, 1, 0, 0)
				case air.MatchTestMaybeNone:
					missJump = c.emit(OpTestNumEq, 0, 0, 0)
				case air.MatchTestResultOk:
					missJump = c.emit(OpTestNumEq, 1, 0, 0)
				case air.MatchTestResultErr:
					missJump = c.emit(OpTestNumEq, 0, 0, 0)
				case air.MatchTestUnionTag:
					missJump = c.emit(OpTestNumEq, int32(cs.Test.Tag), 0, 0)
				default:
					return fmt.Errorf("unsupported match test kind %d", cs.Test.Kind)
				}
				// Matched: pop subject value and run Then.
				c.emit(OpPop, 0, 0, 0)
				if err := emitDecision(&cs.Then); err != nil {
					return err
				}
				nextPC := int32(len(c.code))
				if c.code[missJump].Op == OpTestIntRange {
					c.code[missJump].C = nextPC
				} else {
					c.code[missJump].B = nextPC
				}
			}
			if d.Fallback != nil {
				c.emit(OpPop, 0, 0, 0)
				return emitDecision(d.Fallback)
			}
			return nil
		default:
			return fmt.Errorf("unknown decision kind %d", d.Kind)
		}
	}

	if err := emitDecision(&p.Tree); err != nil {
		return err
	}
	endPC := int32(len(c.code))
	for _, j := range endJumps {
		c.code[j].A = endPC
	}
	return nil
}
