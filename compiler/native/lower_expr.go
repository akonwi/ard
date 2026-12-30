package native

import (
	"fmt"
	"github.com/akonwi/ard/compiler/cimport"
	"strconv"

	"github.com/akonwi/ard/compiler/air"
)

// expr lowers an expression and returns the temp holding its value. A Void
// expression yields a unit byte.
// expr lowers an expression. In a program that frees its values, a value
// that copies implicitly is copied here when the ownership check found that
// something takes it from the place that keeps it.
func (c *fnCtx) expr(e *air.Expr) (Temp, error) {
	v, err := c.ownedExpr(e)
	if err != nil || c.drops == nil {
		return v, err
	}
	// The expression has taken the operands held for it.
	c.letGo(e)
	if parent := c.drops.Held[e]; parent != nil {
		if err := c.holdInFlight(e, parent, v); err != nil {
			return NoTemp, err
		}
	}
	return v, nil
}

// ownedExpr lowers an expression, and copies or takes its value as the
// plan says.
func (c *fnCtx) ownedExpr(e *air.Expr) (Temp, error) {
	v, err := c.exprValue(e)
	if err != nil || c.drops == nil {
		return v, err
	}
	if c.drops.Temporaries[e] {
		if c.drops.Copies[e] {
			// A copy of a value read in place, made for one statement:
			// see ownership's lentUnder.
			id, err := c.cty(e.Type)
			if err != nil {
				return NoTemp, err
			}
			if v, err = c.deepCopy(id, v); err != nil {
				return NoTemp, err
			}
		}
		return v, c.holdTemporary(e, v)
	}
	if e.Kind == air.ExprDeref && len(c.drops.Moves[e]) > 0 {
		// The value is read out of its cell before the cell is freed.
		taken := c.copyOf(v)
		return taken, c.emptyBoxes(e)
	}
	if c.drops.Emptied[e] {
		// The part is read out of the value that keeps it before its
		// place there is cleared, so that value frees only the rest.
		taken := c.copyOf(v)
		at, ok, err := c.place(e)
		if err == nil && !ok {
			// The value is no binding's: it is a temporary, kept in a
			// slot until the statement is done.
			at, ok, err = c.heldPlace(e)
		}
		if err != nil || !ok {
			return taken, err
		}
		c.store(at, c.zero(c.typeOf(taken)))
		return taken, nil
	}
	if !c.drops.Copies[e] {
		return v, nil
	}
	id, err := c.cty(e.Type)
	if err != nil {
		return NoTemp, err
	}
	return c.deepCopy(id, v)
}

func (c *fnCtx) exprValue(e *air.Expr) (Temp, error) {
	switch e.Kind {
	case air.ExprConstVoid:
		return c.constInt(c.l.u8, 0), nil
	case air.ExprConstInt:
		t, err := c.ty(e.Type)
		if err != nil {
			return NoTemp, err
		}
		text := e.Payload.(*air.TextExprPayload).Value
		if !t.IsInt() {
			return NoTemp, fmt.Errorf("native: integer literal of type %s", t)
		}
		if v, err := strconv.ParseInt(text, 0, 64); err == nil {
			return c.constInt(t, v), nil
		}
		v, err := strconv.ParseUint(text, 0, 64)
		if err != nil {
			return NoTemp, fmt.Errorf("native: invalid integer literal %q", text)
		}
		return c.constInt(t, int64(v)), nil
	case air.ExprConstFloat:
		t, err := c.ty(e.Type)
		if err != nil {
			return NoTemp, err
		}
		v, err := strconv.ParseFloat(e.Payload.(*air.TextExprPayload).Value, 64)
		if err != nil {
			return NoTemp, err
		}
		dst := c.temp(t)
		c.emit(Instr{Op: OpConstFloat, Dst: dst, Float: v})
		return dst, nil
	case air.ExprConstBool:
		var v int64
		if e.Payload.(*air.BoolExprPayload).Value {
			v = 1
		}
		return c.constInt(c.l.u8, v), nil
	case air.ExprConstStr:
		return c.constStr(e.Payload.(*air.TextExprPayload).Value), nil
	case air.ExprEnumVariant:
		return c.constInt(c.l.i64, int64(e.Payload.(*air.EnumExprPayload).Discriminant)), nil
	case air.ExprLoadLocal:
		v, err := c.loadLocal(e.Payload.(*air.LocalExprPayload).Local)
		if err != nil || c.drops == nil || len(c.drops.Moves[e]) == 0 {
			return v, err
		}
		// The value is taken, so it is copied out before its binding is
		// cleared.
		taken := c.copyOf(v)
		c.giveUp(e, false)
		return taken, nil
	case air.ExprLoadGlobal:
		t, err := c.ty(e.Type)
		if err != nil {
			return NoTemp, err
		}
		return c.load(c.globalAddr(e.Payload.(*air.GlobalExprPayload).Global), t), nil
	case air.ExprPanic:
		message, err := c.expr(e.Target)
		if err != nil {
			return NoTemp, err
		}
		c.rt("ard_panic", message)
		return c.zeroOf(e.Type)

	case air.ExprIntAdd, air.ExprFloatAdd:
		return c.binary(e, BinAdd)
	case air.ExprIntSub, air.ExprFloatSub:
		return c.binary(e, BinSub)
	case air.ExprIntMul, air.ExprFloatMul:
		return c.binary(e, BinMul)
	case air.ExprFloatDiv:
		return c.binary(e, BinDiv)
	case air.ExprIntBitAnd:
		return c.binary(e, BinAnd)
	case air.ExprIntBitOr:
		return c.binary(e, BinOr)
	case air.ExprIntBitXor:
		return c.binary(e, BinXor)
	case air.ExprIntDiv, air.ExprIntMod:
		return c.intDivide(e)
	case air.ExprIntShl, air.ExprIntShr:
		return c.shift(e)
	case air.ExprIntBitNot:
		v, err := c.expr(e.Target)
		if err != nil {
			return NoTemp, err
		}
		dst := c.temp(c.typeOf(v))
		c.emit(Instr{Op: OpBitNot, Dst: dst, A: v})
		return dst, nil
	case air.ExprNeg:
		v, err := c.expr(e.Target)
		if err != nil {
			return NoTemp, err
		}
		dst := c.temp(c.typeOf(v))
		c.emit(Instr{Op: OpNeg, Dst: dst, A: v})
		return dst, nil
	case air.ExprNot:
		v, err := c.expr(e.Target)
		if err != nil {
			return NoTemp, err
		}
		return c.not(v), nil
	case air.ExprEq, air.ExprNotEq, air.ExprLt, air.ExprLte, air.ExprGt, air.ExprGte:
		return c.compare(e)
	case air.ExprAnd, air.ExprOr:
		p := e.Payload.(*air.BinaryExprPayload)
		left, err := c.expr(p.Left)
		if err != nil {
			return NoTemp, err
		}
		result := c.copyOf(left)
		cond := result
		if e.Kind == air.ExprOr {
			cond = c.not(result)
		}
		err = c.ifThen(cond, func() error {
			right, err := c.expr(p.Right)
			if err != nil {
				return err
			}
			return c.assign(result, right)
		})
		return result, err

	case air.ExprBlock, air.ExprUnsafeBlock:
		p := e.Payload.(*air.BlockExprPayload)
		result, err := c.zeroOf(e.Type)
		if err != nil {
			return NoTemp, err
		}
		return result, c.blockInto(&p.Body, result)
	case air.ExprIf:
		p := e.Payload.(*air.IfExprPayload)
		result, err := c.zeroOf(e.Type)
		if err != nil {
			return NoTemp, err
		}
		cond, err := c.expr(p.Condition)
		if err != nil {
			return NoTemp, err
		}
		err = c.ifElse(cond,
			func() error { return c.blockInto(&p.Then, result) },
			func() error { return c.blockInto(&p.Else, result) })
		return result, err
	case air.ExprMatch:
		return c.match(e)
	case air.ExprMatchMaybe:
		return c.matchMaybe(e)

	case air.ExprCall:
		return c.callExpr(e)
	case air.ExprFunctionRef:
		return c.functionRef(e)
	case air.ExprMakeClosure:
		closure, err := c.makeClosure(e)
		if err != nil {
			return NoTemp, err
		}
		c.giveUp(e, true)
		return closure, nil
	case air.ExprCallClosure:
		return c.callClosure(e)
	case air.ExprDiscardingFunctionCoercion:
		return c.discardResult(e)
	case air.ExprTraitUpcast, air.ExprTraitRefProject:
		return c.traitUpcast(e)
	case air.ExprCallTrait:
		return c.callTrait(e)
	case air.ExprUnsafeCast:
		return c.unsafeCast(e)
	case air.ExprEmbeddedText, air.ExprEmbeddedBytes, air.ExprMakeEmbeddedFS, air.ExprEmbeddedFSReadFile,
		air.ExprEmbeddedFSReadText, air.ExprEmbeddedFSReadDir, air.ExprEmbeddedFSStat, air.ExprEmbeddedFSSub:
		return c.embedded(e)
	case air.ExprForeignCall:
		return c.hostCall(e)
	case air.ExprForeignMethodCall:
		return c.cHandleMethod(e)
	case air.ExprForeignStructInstance:
		return c.makeCStruct(e)
	case air.ExprForeignFieldAccess:
		return c.cField(e)
	case air.ExprForeignValue:
		if p, ok := e.Payload.(*air.ForeignExprPayload); ok && cimport.IsGoPath(p.Namespace) && p.Namespace != cimport.RuntimeModulePath && !p.Variable {
			return c.cConstant(e, p)
		}
		return NoTemp, fmt.Errorf("native: foreign values are not available on the native target")
	case air.ExprCFunctionAddress:
		return c.cFunctionAddress(e)
	case air.ExprMath:
		return c.math(e)
	case air.ExprStrOp:
		return c.strOp(e)
	case air.ExprInterfaceConversion, air.ExprToAny:
		return c.toAny(e)

	case air.ExprMakeStruct:
		return c.makeStruct(e)
	case air.ExprGetField, air.ExprTupleElem:
		return c.fieldValue(e)
	case air.ExprMakeTuple:
		t, err := c.ty(e.Type)
		if err != nil {
			return NoTemp, err
		}
		values, err := c.exprs(e.Args, nil)
		if err != nil {
			return NoTemp, err
		}
		result := c.zero(t)
		for i, v := range values {
			c.setField(result, i, v)
		}
		return result, nil
	case air.ExprUnionWrap:
		return c.unionWrap(e)

	case air.ExprMutRef:
		return c.reference(e)
	case air.ExprDeref:
		p, err := c.expr(e.Target)
		if err != nil {
			return NoTemp, err
		}
		if c.typeOf(p) != c.l.ptr {
			return p, nil
		}
		t, err := c.ty(e.Type)
		if err != nil {
			return NoTemp, err
		}
		return c.load(p, t), nil

	case air.ExprScalarConvert, air.ExprToInt, air.ExprToF64:
		v, err := c.expr(e.Target)
		if err != nil {
			return NoTemp, err
		}
		t, err := c.ty(e.Type)
		if err != nil {
			return NoTemp, err
		}
		if c.typeOf(v) == c.l.listT && t == c.l.strT {
			return c.strFromList(e.Target, v)
		}
		if c.typeOf(v).IsAggregate() || t.IsAggregate() {
			return NoTemp, fmt.Errorf("native: unsupported conversion from %s to %s", c.typeOf(v), t)
		}
		return c.conv(v, t), nil

	case air.ExprScalarTryConvert:
		return c.tryConvert(e)
	case air.ExprScalarFitConvert:
		return c.fitConvert(e)

	case air.ExprTryResult, air.ExprTryMaybe:
		return c.try(e)
	case air.ExprAsyncStart, air.ExprMakeChannel, air.ExprChannelSend, air.ExprChannelRecv, air.ExprChannelClose, air.ExprChannelNarrow:
		return c.concurrency(e)
	case air.ExprSelect:
		return c.selectExpr(e)
	}
	if v, handled, err := c.collectionExpr(e); handled {
		return v, err
	}
	if v, handled, err := c.optionalExpr(e); handled {
		return v, err
	}
	return NoTemp, fmt.Errorf("native: unsupported expression kind %d", e.Kind)
}

func (c *fnCtx) zeroOf(id air.TypeID) (Temp, error) {
	t, err := c.ty(id)
	if err != nil {
		return NoTemp, err
	}
	return c.zero(t), nil
}

// exprs evaluates operands in source order (ADR 0078) and returns their
// values in declaration order. order, when set, lists the indexes of
// operands in the order they are written.
func (c *fnCtx) exprs(operands []air.Expr, order []int) ([]Temp, error) {
	values := make([]Temp, len(operands))
	if len(order) != len(operands) {
		order = nil
	}
	for n := range operands {
		i := n
		if order != nil {
			i = order[n]
		}
		v, err := c.expr(&operands[i])
		if err != nil {
			return nil, err
		}
		values[i] = v
	}
	return values, nil
}

func (c *fnCtx) binary(e *air.Expr, op BinOp) (Temp, error) {
	p := e.Payload.(*air.BinaryExprPayload)
	left, err := c.expr(p.Left)
	if err != nil {
		return NoTemp, err
	}
	right, err := c.expr(p.Right)
	if err != nil {
		return NoTemp, err
	}
	if c.typeOf(left) != c.typeOf(right) {
		return NoTemp, fmt.Errorf("native: operands of different types %s and %s", c.typeOf(left), c.typeOf(right))
	}
	return c.bin(op, left, right), nil
}

func (c *fnCtx) intDivide(e *air.Expr) (Temp, error) {
	p := e.Payload.(*air.BinaryExprPayload)
	left, err := c.expr(p.Left)
	if err != nil {
		return NoTemp, err
	}
	right, err := c.expr(p.Right)
	if err != nil {
		return NoTemp, err
	}
	t := c.typeOf(left)
	if !t.IsInt() || c.typeOf(right) != t {
		return NoTemp, fmt.Errorf("native: integer division of %s by %s", t, c.typeOf(right))
	}
	if t.IsSigned() {
		// The runtime defines the cases C leaves undefined: a zero divisor
		// panics and MinInt / -1 wraps.
		name := "ard_int_div"
		if e.Kind == air.ExprIntMod {
			name = "ard_int_mod"
		}
		return c.conv(c.rt(name, c.conv(left, c.l.i64), c.conv(right, c.l.i64)), t), nil
	}
	if err := c.ifThen(c.cmp(CmpEq, right, c.constInt(t, 0)), func() error {
		c.panicStr("integer divide by zero")
		return nil
	}); err != nil {
		return NoTemp, err
	}
	op := BinDiv
	if e.Kind == air.ExprIntMod {
		op = BinRem
	}
	return c.bin(op, left, right), nil
}

// shift lowers << and >> with Go's rules: a count at least the operand's
// width shifts every bit out, and a negative count panics.
func (c *fnCtx) shift(e *air.Expr) (Temp, error) {
	p := e.Payload.(*air.BinaryExprPayload)
	left, err := c.expr(p.Left)
	if err != nil {
		return NoTemp, err
	}
	count, err := c.expr(p.Right)
	if err != nil {
		return NoTemp, err
	}
	t := c.typeOf(left)
	if !t.IsInt() || !c.typeOf(count).IsInt() {
		return NoTemp, fmt.Errorf("native: shift of %s by %s", t, c.typeOf(count))
	}
	if c.typeOf(count).IsSigned() {
		if err := c.ifThen(c.cmp(CmpLt, count, c.constInt(c.typeOf(count), 0)), func() error {
			c.panicStr("negative shift amount")
			return nil
		}); err != nil {
			return NoTemp, err
		}
	}
	amount := c.conv(count, c.l.u64)
	result := c.temp(t)
	op := BinShl
	if e.Kind == air.ExprIntShr {
		op = BinShr
	}
	inRange := c.cmp(CmpLt, amount, c.constInt(c.l.u64, int64(t.Bits())))
	err = c.ifElse(inRange, func() error {
		c.emit(Instr{Op: OpBin, Dst: result, A: left, B: c.conv(amount, t), Bin: op})
		return nil
	}, func() error {
		if op == BinShr && t.IsSigned() {
			// An arithmetic shift past the width leaves only sign bits.
			c.emit(Instr{Op: OpBin, Dst: result, A: left, B: c.constInt(t, int64(t.Bits()-1)), Bin: BinShr})
			return nil
		}
		c.emit(Instr{Op: OpConstInt, Dst: result, Int: 0})
		return nil
	})
	return result, err
}

func (c *fnCtx) compare(e *air.Expr) (Temp, error) {
	p := e.Payload.(*air.BinaryExprPayload)
	left, err := c.expr(p.Left)
	if err != nil {
		return NoTemp, err
	}
	right, err := c.expr(p.Right)
	if err != nil {
		return NoTemp, err
	}
	if c.typeOf(left) != c.typeOf(right) {
		return NoTemp, fmt.Errorf("native: comparison of %s with %s", c.typeOf(left), c.typeOf(right))
	}
	op := map[air.ExprKind]CmpOp{
		air.ExprEq: CmpEq, air.ExprNotEq: CmpNe, air.ExprLt: CmpLt,
		air.ExprLte: CmpLe, air.ExprGt: CmpGt, air.ExprGte: CmpGe,
	}[e.Kind]
	t := c.typeOf(left)
	if !t.IsAggregate() {
		return c.cmp(op, left, right), nil
	}
	if t == c.l.strT && op != CmpEq && op != CmpNe {
		return c.cmp(op, c.rt("ard_str_cmp", left, right), c.constInt(c.l.i64, 0)), nil
	}
	if op != CmpEq && op != CmpNe {
		return NoTemp, fmt.Errorf("native: ordering comparison of %s", t)
	}
	id, err := c.cty(p.Left.Type)
	if err != nil {
		return NoTemp, err
	}
	equal, err := c.equal(id, left, right)
	if err != nil {
		return NoTemp, err
	}
	if op == CmpNe {
		return c.not(equal), nil
	}
	return equal, nil
}

// ---- calls ----

func (c *fnCtx) typeArgs(ids []air.TypeID) ([]air.TypeID, error) {
	if len(ids) == 0 {
		return nil, nil
	}
	out := make([]air.TypeID, len(ids))
	for i, id := range ids {
		concrete, err := c.cty(id)
		if err != nil {
			return nil, err
		}
		out[i] = concrete
	}
	return out, nil
}

func (c *fnCtx) calleeInstance(p *air.CallExprPayload) (*instance, error) {
	typeArgs, err := c.typeArgs(p.TypeArgs)
	if err != nil {
		return nil, err
	}
	return c.l.instanceFor(p.Function, typeArgs)
}

func (c *fnCtx) checkArgs(what string, sig *Sig, args []Temp) error {
	if len(args) != len(sig.Params) {
		return fmt.Errorf("native: %s takes %d arguments, got %d", what, len(sig.Params), len(args))
	}
	for i, arg := range args {
		if c.typeOf(arg) != sig.Params[i] {
			return fmt.Errorf("native: %s argument %d is %s, want %s", what, i, c.typeOf(arg), sig.Params[i])
		}
	}
	return nil
}

func (c *fnCtx) callExpr(e *air.Expr) (Temp, error) {
	p := e.Payload.(*air.CallExprPayload)
	if p.Spread != nil {
		return NoTemp, fmt.Errorf("native: spread arguments are not supported yet")
	}
	callee, err := c.calleeInstance(p)
	if err != nil {
		return NoTemp, err
	}
	if takesEnv(callee.fn) {
		return NoTemp, fmt.Errorf("native: direct call to closure %s", callee.fn.Name)
	}
	sig, err := c.l.signature(callee)
	if err != nil {
		return NoTemp, err
	}
	args, err := c.exprs(e.Args, p.ArgOrder)
	if err != nil {
		return NoTemp, err
	}
	if err := c.checkArgs(callee.fn.Name, &sig, args); err != nil {
		return NoTemp, err
	}
	return c.call(callee.sym, sig.Ret, args...), nil
}

func (c *fnCtx) closureValue(fn, env Temp) Temp {
	result := c.zero(c.l.closureT)
	c.setField(result, closureFn, fn)
	c.setField(result, closureEnv, env)
	return result
}

func (c *fnCtx) functionRef(e *air.Expr) (Temp, error) {
	callee, err := c.calleeInstance(e.Payload.(*air.CallExprPayload))
	if err != nil {
		return NoTemp, err
	}
	if takesEnv(callee.fn) {
		if len(callee.fn.Captures) > 0 {
			return NoTemp, fmt.Errorf("native: reference to capturing function %s", callee.fn.Name)
		}
		return c.closureValue(c.funcAddr(callee.sym), c.null()), nil
	}
	thunk, err := c.l.refThunk(callee)
	if err != nil {
		return NoTemp, err
	}
	return c.closureValue(c.funcAddr(thunk), c.null()), nil
}

// refThunk adapts a plain function to the closure ABI by accepting and
// ignoring an environment pointer.
func (l *lowerer) refThunk(callee *instance) (string, error) {
	if name, ok := l.refThunks[callee.sym]; ok {
		return name, nil
	}
	sig, err := l.signature(callee)
	if err != nil {
		return "", err
	}
	name := callee.sym + "_ref"
	l.refThunks[callee.sym] = name
	f := &Func{Name: name, Comment: "closure adapter for " + callee.fn.Name}
	f.Sig = Sig{Params: append([]*Type{l.ptr}, sig.Params...), Ret: sig.Ret}
	c := newFnCtx(l, &instance{fn: &air.Function{}}, f)
	for _, t := range f.Sig.Params {
		f.Params = append(f.Params, c.temp(t))
	}
	c.emit(Instr{Op: OpReturn, A: c.call(callee.sym, sig.Ret, f.Params[1:]...)})
	l.out.Funcs = append(l.out.Funcs, f)
	return name, nil
}

func (c *fnCtx) makeClosure(e *air.Expr) (Temp, error) {
	p := e.Payload.(*air.CallExprPayload)
	child, err := c.calleeInstance(p)
	if err != nil {
		return NoTemp, err
	}
	if !takesEnv(child.fn) {
		return NoTemp, fmt.Errorf("native: closure over plain function %s", child.fn.Name)
	}
	env := c.null()
	if len(child.fn.Captures) > 0 {
		if len(p.CaptureLocals) != len(child.fn.Captures) {
			return NoTemp, fmt.Errorf("native: closure %s captures %d locals, got %d", child.fn.Name, len(child.fn.Captures), len(p.CaptureLocals))
		}
		envT, err := c.l.envType(child)
		if err != nil {
			return NoTemp, err
		}
		env = c.alloc(envT)
		for i, capture := range child.fn.Captures {
			var value Temp
			if capture.Mode == air.CaptureSlot {
				v, err := c.local(p.CaptureLocals[i])
				if err != nil {
					return NoTemp, err
				}
				if !v.boxed {
					return NoTemp, fmt.Errorf("native: captured slot %s is not heap-allocated", capture.Name)
				}
				value = v.temp
			} else if value, err = c.loadLocal(p.CaptureLocals[i]); err != nil {
				return NoTemp, err
			} else if c.drops != nil && c.drops.CaptureCopies[e][i] {
				// The closure outlives the binding it read, so it gets its
				// own copy of a value that copies implicitly.
				if value, err = c.deepCopy(c.locals[p.CaptureLocals[i]].air, value); err != nil {
					return NoTemp, err
				}
			}
			if c.typeOf(value) != envT.Fields[envCaptures+i].Type {
				return NoTemp, fmt.Errorf("native: capture %s is %s, want %s", capture.Name, c.typeOf(value), envT.Fields[envCaptures+i].Type)
			}
			c.store(c.fieldAddr(env, envT, envCaptures+i), value)
		}
		if c.drops != nil && c.drops.Owning[e] {
			drop, err := c.l.envDropFn(child)
			if err != nil {
				return NoTemp, err
			}
			c.store(c.fieldAddr(env, envT, envDrop), c.funcAddr(drop))
		}
	}
	return c.closureValue(c.funcAddr(child.sym), env), nil
}

// closureSig is the signature of a function value's code under the closure
// ABI: the environment pointer, then the declared parameters.
func (c *fnCtx) closureSig(info *air.TypeInfo) (*Sig, error) {
	if info.Kind != air.TypeFunction {
		return nil, fmt.Errorf("native: call of non-function type %s", info.Name)
	}
	if info.Variadic {
		return nil, fmt.Errorf("native: variadic function values are not supported")
	}
	sig := &Sig{Params: []*Type{c.l.ptr}}
	for _, param := range info.Params {
		t, err := c.l.nt(param)
		if err != nil {
			return nil, err
		}
		sig.Params = append(sig.Params, t)
	}
	var err error
	if sig.Ret, err = c.l.nt(info.Return); err != nil {
		return nil, err
	}
	return sig, nil
}

func (c *fnCtx) callClosure(e *air.Expr) (Temp, error) {
	closure, info, err := c.through(e.Target)
	if err != nil {
		return NoTemp, err
	}
	sig, err := c.closureSig(info)
	if err != nil {
		return NoTemp, err
	}
	var order []int
	if p, _ := e.Payload.(*air.CallExprPayload); p != nil {
		if p.Spread != nil {
			return NoTemp, fmt.Errorf("native: spread arguments are not supported yet")
		}
		order = p.ArgOrder
	}
	args, err := c.exprs(e.Args, order)
	if err != nil {
		return NoTemp, err
	}
	return c.invoke(closure, sig, args)
}

// invoke calls a closure value with already-evaluated arguments.
func (c *fnCtx) invoke(closure Temp, sig *Sig, args []Temp) (Temp, error) {
	all := append([]Temp{c.getField(closure, closureEnv)}, args...)
	if err := c.checkArgs("function value", sig, all); err != nil {
		return NoTemp, err
	}
	return c.callPtr(c.getField(closure, closureFn), sig, all...), nil
}

// ---- traits ----

func (c *fnCtx) traitUpcast(e *air.Expr) (Temp, error) {
	p := e.Payload.(*air.TraitExprPayload)
	_, isRef, err := c.referent(e.Target.Type)
	if err != nil {
		return NoTemp, err
	}
	value, err := c.expr(e.Target)
	if err != nil {
		return NoTemp, err
	}
	if c.typeOf(value) == c.l.traitT {
		if p.Impl >= 0 {
			return NoTemp, fmt.Errorf("native: a trait value cannot be made from the value of another trait yet")
		}
		// `mut Counter` read as a `Counter`: the same trait, and the same
		// value, which the trait value it came from still refers to. Its
		// table frees nothing, since what made it only pointed at the value.
		return value, nil
	}
	owns := c.drops != nil && c.drops.Owning[e] && !isRef
	data := value
	switch {
	case isRef:
	case c.drops != nil && !owns:
		// The value is lent for as long as the trait value is used, so the
		// trait value refers to it where it is.
		data = c.addrOf(c.copyOf(value))
	default:
		data = c.box(value)
	}
	vtable, err := c.l.vtable(p.Impl, owns)
	if err != nil {
		return NoTemp, err
	}
	result := c.zero(c.l.traitT)
	c.setField(result, traitData, data)
	table := c.temp(c.l.ptr)
	c.emit(Instr{Op: OpGlobalAddr, Dst: table, Sym: vtable})
	c.setField(result, traitVtable, table)
	return result, nil
}

// The slots of a dispatch table: what frees the value a trait value holds,
// then the trait's methods in order.
const (
	tableDrop    = 0
	tableMethods = 1
)

// table identifies a dispatch table: an impl, and whether trait values made
// with it own the value they hold.
type table struct {
	impl air.ImplID
	owns bool
}

// vtable returns the dispatch table of an impl: what frees the value held,
// then one adapter per trait method, each taking the address of the
// receiver. A trait value that owns the value it holds uses a table that
// frees it; one that refers to a value owned elsewhere uses a table that
// frees nothing.
func (l *lowerer) vtable(id air.ImplID, owns bool) (string, error) {
	key := table{impl: id, owns: owns}
	if name, ok := l.vtables[key]; ok {
		return name, nil
	}
	if id < 0 || int(id) >= len(l.air.Impls) {
		return "", fmt.Errorf("native: invalid impl ID %d", id)
	}
	impl := &l.air.Impls[id]
	trait := &l.air.Traits[impl.Trait]
	parts := []string{trait.Name, fmt.Sprint(int(id))}
	if owns {
		parts = append(parts, "owned")
	}
	name := l.symbol("ard_vt", parts...)
	l.vtables[key] = name
	drop := l.dropNothingFn()
	if owns {
		var err error
		if drop, err = l.boxDropFn(impl.ForType); err != nil {
			return "", err
		}
	}
	global := Global{Name: name, Type: l.ptr, Funcs: []string{drop}}
	for slot, method := range impl.Methods {
		callee, err := l.instanceFor(method, nil)
		if err != nil {
			return "", fmt.Errorf("impl of %s: %w", trait.Name, err)
		}
		sig, err := l.signature(callee)
		if err != nil {
			return "", err
		}
		if len(sig.Params) == 0 {
			return "", fmt.Errorf("native: trait method %s has no receiver", callee.fn.Name)
		}
		f := &Func{Name: fmt.Sprintf("%s_m%d", name, slot), Comment: "dispatch adapter for " + callee.fn.Name}
		f.Sig = Sig{Params: append([]*Type{l.ptr}, sig.Params[1:]...), Ret: sig.Ret}
		c := newFnCtx(l, &instance{fn: &air.Function{}}, f)
		for _, t := range f.Sig.Params {
			f.Params = append(f.Params, c.temp(t))
		}
		receiver := f.Params[0]
		byReference := false
		if info, err := l.tt.info(callee.fn.Signature.Params[0].Type); err == nil {
			byReference = info.Kind == air.TypeReference
		}
		if !byReference {
			receiver = c.load(receiver, sig.Params[0])
		}
		args := append([]Temp{receiver}, f.Params[1:]...)
		c.emit(Instr{Op: OpReturn, A: c.call(callee.sym, sig.Ret, args...)})
		l.out.Funcs = append(l.out.Funcs, f)
		global.Funcs = append(global.Funcs, f.Name)
	}
	l.out.Globals = append(l.out.Globals, global)
	return name, nil
}

func (c *fnCtx) callTrait(e *air.Expr) (Temp, error) {
	p := e.Payload.(*air.TraitExprPayload)
	if p.Trait < 0 || int(p.Trait) >= len(c.l.air.Traits) {
		return NoTemp, fmt.Errorf("native: invalid trait ID %d", p.Trait)
	}
	trait := &c.l.air.Traits[p.Trait]
	if p.Method < 0 || p.Method >= len(trait.Methods) {
		return NoTemp, fmt.Errorf("native: invalid method %d of trait %s", p.Method, trait.Name)
	}
	method := &trait.Methods[p.Method]
	object, err := c.expr(e.Target)
	if err != nil {
		return NoTemp, err
	}
	if c.typeOf(object) != c.l.traitT {
		return NoTemp, fmt.Errorf("native: %s.%s called on a non-trait value", trait.Name, method.Name)
	}
	sig := &Sig{Params: []*Type{c.l.ptr}}
	for _, param := range method.Signature.Params {
		t, err := c.ty(param.Type)
		if err != nil {
			return NoTemp, err
		}
		sig.Params = append(sig.Params, t)
	}
	if sig.Ret, err = c.ty(method.Signature.Return); err != nil {
		return NoTemp, err
	}
	args, err := c.exprs(e.Args, p.ArgOrder)
	if err != nil {
		return NoTemp, err
	}
	all := append([]Temp{c.getField(object, traitData)}, args...)
	if err := c.checkArgs(trait.Name+"."+method.Name, sig, all); err != nil {
		return NoTemp, err
	}
	return c.callPtr(c.tableSlot(c.getField(object, traitVtable), tableMethods+p.Method), sig, all...), nil
}

// tableSlot loads one function from a table of them.
func (c *fnCtx) tableSlot(table Temp, index int) Temp {
	return c.load(c.elemAddr(table, c.l.ptr, c.constInt(c.l.i64, int64(index))), c.l.ptr)
}

// errorValue builds an Error holding a message.
func (c *fnCtx) errorValue(message Temp) Temp {
	result := c.zero(c.l.traitT)
	c.setField(result, traitData, c.box(message))
	table := c.temp(c.l.ptr)
	c.emit(Instr{Op: OpGlobalAddr, Dst: table, Sym: c.l.stringErrorVtable()})
	c.setField(result, traitVtable, table)
	return result
}

// stringErrorVtable is the dispatch table of errors made from a message:
// its one method, error(), returns the message.
func (l *lowerer) stringErrorVtable() string {
	if l.strErrorVT != "" {
		return l.strErrorVT
	}
	l.strErrorVT = "ard_vt_error_message"
	f := &Func{Name: "ard_error_message", Sig: Sig{Params: []*Type{l.ptr}, Ret: l.strT}, Comment: "Error::new(...).error()"}
	c := newFnCtx(l, &instance{fn: &air.Function{}}, f)
	f.Params = []Temp{c.temp(l.ptr)}
	message := c.load(f.Params[0], l.strT)
	if l.drops != nil {
		// The caller owns the string it gets back.
		message = c.rt("ard_str_dup", message)
	}
	c.emit(Instr{Op: OpReturn, A: message})
	l.out.Funcs = append(l.out.Funcs, f)
	drop := l.dropNothingFn()
	if l.drops != nil {
		// An error made from a message always owns it.
		d, dropped := l.derived("ard_error_drop", "frees an error made from a message", 1, nil)
		d.rt("ard_str_free", d.load(dropped.Params[0], l.strT))
		d.rt("ard_free", dropped.Params[0])
		d.emit(Instr{Op: OpReturn, A: NoTemp})
		drop = dropped.Name
	}
	l.out.Globals = append(l.out.Globals, Global{Name: l.strErrorVT, Type: l.ptr, Funcs: []string{drop, f.Name}})
	return l.strErrorVT
}

// ---- aggregates ----

func (c *fnCtx) makeStruct(e *air.Expr) (Temp, error) {
	elem, isRef, err := c.referent(e.Type)
	if err != nil {
		return NoTemp, err
	}
	t, err := c.l.nt(elem)
	if err != nil {
		return NoTemp, err
	}
	p := e.Payload.(*air.AggregateExprPayload)
	values := make([]Temp, len(p.Fields))
	for i := range p.Fields {
		if values[i], err = c.expr(&p.Fields[i].Value); err != nil {
			return NoTemp, err
		}
	}
	result := c.zero(t)
	for i, field := range p.Fields {
		if field.Index < 0 || field.Index >= len(t.Fields) || t.Fields[field.Index].Type != c.typeOf(values[i]) {
			return NoTemp, fmt.Errorf("native: invalid value for field %s of %s", field.Name, t)
		}
		c.setField(result, field.Index, values[i])
	}
	if isRef {
		return c.box(result), nil
	}
	return result, nil
}

func (c *fnCtx) fieldValue(e *air.Expr) (Temp, error) {
	index := e.Payload.(*air.FieldExprPayload).Field
	elem, isRef, err := c.referent(e.Target.Type)
	if err != nil {
		return NoTemp, err
	}
	base, err := c.expr(e.Target)
	if err != nil {
		return NoTemp, err
	}
	if isRef && c.typeOf(base) == c.l.ptr {
		t, err := c.l.nt(elem)
		if err != nil {
			return NoTemp, err
		}
		if index < 0 || index >= len(t.Fields) {
			return NoTemp, fmt.Errorf("native: invalid field %d of %s", index, t)
		}
		return c.load(c.fieldAddr(base, t, index), t.Fields[index].Type), nil
	}
	if index < 0 || index >= len(c.typeOf(base).Fields) {
		return NoTemp, fmt.Errorf("native: invalid field %d of %s", index, c.typeOf(base))
	}
	return c.getField(base, index), nil
}

func (c *fnCtx) unionWrap(e *air.Expr) (Temp, error) {
	info, err := c.info(e.Type)
	if err != nil {
		return NoTemp, err
	}
	t, err := c.ty(e.Type)
	if err != nil {
		return NoTemp, err
	}
	tag := e.Payload.(*air.TagExprPayload).Tag
	value, err := c.expr(e.Target)
	if err != nil {
		return NoTemp, err
	}
	for i, member := range info.Members {
		if member.Tag != tag {
			continue
		}
		payload := c.zero(t.Fields[unionPayload].Type)
		if c.typeOf(payload).Fields[i].Type != c.typeOf(value) {
			return NoTemp, fmt.Errorf("native: union member %s is %s, got %s", member.Name, c.typeOf(payload).Fields[i].Type, c.typeOf(value))
		}
		c.setField(payload, i, value)
		result := c.zero(t)
		c.setField(result, unionTag, c.constInt(c.l.u32, int64(tag)))
		c.setField(result, unionPayload, payload)
		return result, nil
	}
	return NoTemp, fmt.Errorf("native: union %s has no member with tag %d", info.Name, tag)
}

func (c *fnCtx) reference(e *air.Expr) (Temp, error) {
	p := e.Payload.(*air.ReferenceExprPayload)
	if t, err := c.ty(e.Type); err == nil && t == c.l.traitT {
		// A reference to a trait value is the trait value (ADR 0061): it
		// already names where its value is kept, so what a method changes
		// through the reference is changed for the place that holds it.
		if held, err := c.ty(e.Target.Type); err == nil && held == c.l.traitT {
			return c.expr(e.Target)
		}
	}
	switch p.Mode {
	case air.ExistingReference:
		return c.expr(e.Target)
	case air.AddressablePlace:
		addr, ok, err := c.place(e.Target)
		if err != nil {
			return NoTemp, err
		}
		if ok {
			return addr, nil
		}
		// What is said to be a place and is not would be written to, or go
		// on being changed, where a pointer to a copy of it does not lead.
		return NoTemp, fmt.Errorf("native: a pointer is taken to a place that has none (expression kind %d)", e.Target.Kind)
	case air.FreshValue:
	default:
		return NoTemp, fmt.Errorf("native: invalid reference mode %d", p.Mode)
	}
	value, err := c.expr(e.Target)
	if err != nil {
		return NoTemp, err
	}
	if c.drops != nil && c.drops.Lent[e] {
		// Nothing owns a cell made here. The pointer is to the value where
		// the statement keeps it, so that what is written through the
		// pointer is what the statement frees, or to a copy on the stack
		// when the value has nothing to free.
		if slot, ok := c.slotFor[e.Target]; ok && c.drops.Temporaries[e.Target] {
			return c.addrOf(slot.temp), nil
		}
		return c.addrOf(c.copyOf(value)), nil
	}
	return c.box(value), nil
}

// ---- try ----

// try lowers `try`: on failure the enclosing function returns, either the
// failure itself or the value of the catch block.
func (c *fnCtx) try(e *air.Expr) (Temp, error) {
	subject, err := c.expr(e.Target)
	if err != nil {
		return NoTemp, err
	}
	p, _ := e.Payload.(*air.TryExprPayload)
	ret := c.f.Sig.Ret
	isResult := e.Kind == air.ExprTryResult
	okField, valueField := maybeSome, maybeValue
	if isResult {
		okField, valueField = resultOk, resultValue
	}
	taken := c.drops != nil && c.drops.Unwrapped[e]
	err = c.ifThen(c.not(c.getField(subject, okField)), func() error {
		if c.inDefer {
			return fmt.Errorf("native: try inside deferred work is not supported yet")
		}
		if taken {
			c.unbox(subject)
		}
		if p != nil {
			if isResult && p.CatchLocal >= 0 {
				if err := c.bindLocal(p.CatchLocal, c.getField(subject, resultError)); err != nil {
					return err
				}
			}
			v, has, err := c.block(&p.Catch)
			if err != nil {
				return err
			}
			if has && c.typeOf(v) == ret {
				return c.leave(v)
			}
			return c.leave(c.zero(ret))
		}
		// Propagate the failure in the function's own return type. A zeroed
		// Maybe is none; a zeroed Result is an error once its error is set.
		failure := c.zero(ret)
		if isResult {
			if ret.Kind != KindStruct || len(ret.Fields) != 3 || ret.Fields[resultError].Type != c.typeOf(subject).Fields[resultError].Type {
				return fmt.Errorf("native: try cannot propagate %s from a function returning %s", c.typeOf(subject), ret)
			}
			c.setField(failure, resultError, c.getField(subject, resultError))
		}
		return c.leave(failure)
	})
	if err != nil {
		return NoTemp, err
	}
	value := c.getField(subject, valueField)
	if taken {
		c.unbox(subject)
	}
	return value, nil
}
