package native

import (
	"fmt"

	"github.com/akonwi/ard/compiler/air"
)

// localVar is the storage of one AIR local. A boxed local lives in a
// collector-managed cell so a closure or pointer can outlive the frame; temp
// then holds the cell's address instead of the value.
type localVar struct {
	typ     *Type
	air     air.TypeID
	temp    Temp
	boxed   bool
	mutable bool
}

// fnCtx lowers one function body.
type fnCtx struct {
	l      *lowerer
	inst   *instance
	fn     *air.Function
	f      *Func
	cur    *[]Instr
	locals []localVar
	line   int32

	// defers lists the function's defer statements; a statement's index is
	// its site ID. deferList is the run-time stack of registered defers.
	defers    []*air.Stmt
	deferList Temp
	inDefer   bool
	// deferNests is set when deferred work of the function defers work of
	// its own, which may read what the first made after that is done.
	deferNests bool
	// pinned marks the bindings deferred work mentions, and retired holds
	// the list of cells each has left behind; see pinLocals.
	pinned  []bool
	retired map[air.LocalID]Temp

	// drops is set when the function frees its values; see lower_drop.go.
	drops *FunctionDrops
	// slots holds the function's temporaries, slotFor the one each
	// expression uses, and pending those the current statements have filled.
	slots   []tempSlot
	slotFor map[*air.Expr]tempSlot
	pending []tempSlot
	// inFlight holds, for each expression being made, the slots its
	// operands are kept in until it takes them; see holdInFlight.
	inFlight     map[*air.Expr][]tempSlot
	inFlightSlot map[*air.Expr]tempSlot
}

func newFnCtx(l *lowerer, inst *instance, f *Func) *fnCtx {
	return &fnCtx{l: l, inst: inst, fn: inst.fn, f: f, cur: &f.Body, slotFor: map[*air.Expr]tempSlot{}, inFlight: map[*air.Expr][]tempSlot{}, inFlightSlot: map[*air.Expr]tempSlot{}}
}

// ---- builder ----

func (c *fnCtx) temp(t *Type) Temp {
	c.f.Temps = append(c.f.Temps, t)
	return Temp(len(c.f.Temps) - 1)
}

func (c *fnCtx) typeOf(t Temp) *Type { return c.f.Temps[t] }

func (c *fnCtx) emit(in Instr) {
	in.Line = c.line
	*c.cur = append(*c.cur, in)
}

// nested runs body with a fresh instruction list and returns what it emitted.
func (c *fnCtx) nested(body func() error) ([]Instr, error) {
	saved := c.cur
	var list []Instr
	c.cur = &list
	err := body()
	c.cur = saved
	return list, err
}

func (c *fnCtx) constInt(t *Type, v int64) Temp {
	dst := c.temp(t)
	c.emit(Instr{Op: OpConstInt, Dst: dst, Int: v})
	return dst
}

func (c *fnCtx) constStr(s string) Temp {
	dst := c.temp(c.l.strT)
	c.emit(Instr{Op: OpConstStr, Dst: dst, Str: s})
	return dst
}

func (c *fnCtx) null() Temp { return c.constInt(c.l.ptr, 0) }

func (c *fnCtx) zero(t *Type) Temp {
	dst := c.temp(t)
	c.emit(Instr{Op: OpZero, Dst: dst})
	return dst
}

func (c *fnCtx) copyOf(v Temp) Temp {
	dst := c.temp(c.typeOf(v))
	c.emit(Instr{Op: OpCopy, Dst: dst, A: v})
	return dst
}

func (c *fnCtx) assign(dst, v Temp) error {
	if c.typeOf(dst) != c.typeOf(v) {
		return fmt.Errorf("native: internal type mismatch: cannot assign %s to %s", c.typeOf(v), c.typeOf(dst))
	}
	c.emit(Instr{Op: OpCopy, Dst: dst, A: v})
	return nil
}

func (c *fnCtx) bin(op BinOp, a, b Temp) Temp {
	dst := c.temp(c.typeOf(a))
	c.emit(Instr{Op: OpBin, Dst: dst, A: a, B: b, Bin: op})
	return dst
}

func (c *fnCtx) cmp(op CmpOp, a, b Temp) Temp {
	dst := c.temp(c.l.u8)
	c.emit(Instr{Op: OpCmp, Dst: dst, A: a, B: b, Cmp: op})
	return dst
}

func (c *fnCtx) not(a Temp) Temp {
	dst := c.temp(c.l.u8)
	c.emit(Instr{Op: OpNot, Dst: dst, A: a})
	return dst
}

func (c *fnCtx) conv(v Temp, to *Type) Temp {
	if c.typeOf(v) == to {
		return v
	}
	dst := c.temp(to)
	c.emit(Instr{Op: OpConv, Dst: dst, A: v})
	return dst
}

// getField reads a field of an aggregate. The value of a boxed Maybe is
// read from where it is kept, and is the zero value when nothing is kept.
func (c *fnCtx) getField(v Temp, index int) Temp {
	t := c.typeOf(v)
	if t.Box == nil || index != maybeValue {
		return c.rawGetField(v, index)
	}
	out := c.zero(t.Box)
	box := c.rawGetField(v, index)
	_ = c.ifThen(c.cmp(CmpNe, box, c.null()), func() error {
		return c.assign(out, c.load(box, t.Box))
	})
	return out
}

func (c *fnCtx) rawGetField(v Temp, index int) Temp {
	dst := c.temp(c.typeOf(v).Fields[index].Type)
	c.emit(Instr{Op: OpGetField, Dst: dst, A: v, Index: index})
	return dst
}

// setField writes a field of an aggregate. The value of a boxed Maybe goes
// to storage made for it, which is not written again. A collected program
// shares that storage between copies of the Maybe; a program that frees its
// values gives each copy its own, and the Maybe owns it. A Maybe that only
// refers to a value kept elsewhere is made with lent instead.
func (c *fnCtx) setField(dst Temp, index int, v Temp) {
	if t := c.typeOf(dst); t.Box != nil && index == maybeValue {
		v = c.box(v)
	}
	c.emit(Instr{Op: OpSetField, Dst: dst, A: v, Index: index})
}

func (c *fnCtx) load(p Temp, t *Type) Temp {
	dst := c.temp(t)
	c.emit(Instr{Op: OpLoad, Dst: dst, A: p})
	return dst
}

func (c *fnCtx) store(p, v Temp) {
	c.emit(Instr{Op: OpStore, A: p, B: v})
}

// fieldAddr is the address of a field of the aggregate at p. For the value
// of a boxed Maybe that is where the value is kept, which is nowhere when
// the Maybe has never held one.
func (c *fnCtx) fieldAddr(p Temp, t *Type, index int) Temp {
	if t.Box == nil || index != maybeValue {
		return c.rawFieldAddr(p, t, index)
	}
	return c.load(c.rawFieldAddr(p, t, index), c.l.ptr)
}

func (c *fnCtx) rawFieldAddr(p Temp, t *Type, index int) Temp {
	dst := c.temp(c.l.ptr)
	c.emit(Instr{Op: OpFieldAddr, Dst: dst, A: p, Type: t, Index: index})
	return dst
}

func (c *fnCtx) elemAddr(p Temp, t *Type, index Temp) Temp {
	dst := c.temp(c.l.ptr)
	c.emit(Instr{Op: OpElemAddr, Dst: dst, A: p, B: index, Type: t})
	return dst
}

func (c *fnCtx) addrOf(v Temp) Temp {
	dst := c.temp(c.l.ptr)
	c.emit(Instr{Op: OpAddrOf, Dst: dst, A: v})
	return dst
}

func (c *fnCtx) funcAddr(sym string) Temp {
	dst := c.temp(c.l.ptr)
	c.emit(Instr{Op: OpFuncAddr, Dst: dst, Sym: sym})
	return dst
}

func (c *fnCtx) sizeOf(t *Type) Temp {
	dst := c.temp(c.l.u64)
	c.emit(Instr{Op: OpSizeOf, Dst: dst, Type: t})
	return dst
}

func (c *fnCtx) call(sym string, ret *Type, args ...Temp) Temp {
	dst := NoTemp
	if ret != nil {
		dst = c.temp(ret)
	}
	c.emit(Instr{Op: OpCall, Dst: dst, Sym: sym, Args: args})
	return dst
}

func (c *fnCtx) callPtr(fn Temp, sig *Sig, args ...Temp) Temp {
	dst := NoTemp
	if sig.Ret != nil {
		dst = c.temp(sig.Ret)
	}
	c.emit(Instr{Op: OpCallPtr, Dst: dst, A: fn, Sig: sig, Args: args})
	return dst
}

// rt calls a runtime function, checking the call against its signature.
func (c *fnCtx) rt(name string, args ...Temp) Temp {
	sig, ok := runtimeFuncs[name]
	if !ok {
		panic("native: unknown runtime function " + name)
	}
	if len(args) != len(sig.params) {
		panic(fmt.Sprintf("native: %s takes %d arguments, got %d", name, len(sig.params), len(args)))
	}
	for i, arg := range args {
		if want := c.l.rtType(sig.params[i]); c.typeOf(arg) != want {
			panic(fmt.Sprintf("native: %s argument %d is %s, want %s", name, i, c.typeOf(arg), want))
		}
	}
	return c.call(name, c.l.rtType(sig.ret), args...)
}

func (c *fnCtx) ifThen(cond Temp, then func() error) error {
	return c.ifElse(cond, then, nil)
}

func (c *fnCtx) ifElse(cond Temp, then, otherwise func() error) error {
	thenInstrs, err := c.nested(then)
	if err != nil {
		return err
	}
	var elseInstrs []Instr
	if otherwise != nil {
		if elseInstrs, err = c.nested(otherwise); err != nil {
			return err
		}
	}
	c.emit(Instr{Op: OpIf, A: cond, Then: thenInstrs, Else: elseInstrs})
	return nil
}

func (c *fnCtx) loop(body func() error) error {
	instrs, err := c.nested(body)
	if err != nil {
		return err
	}
	c.emit(Instr{Op: OpLoop, Then: instrs})
	return nil
}

// leafOf is the runtime's leaf argument for storage that holds values of
// the given types: 1 when none of them can contain a pointer.
func (c *fnCtx) leafOf(types ...*Type) Temp {
	for _, t := range types {
		if t.HoldsPointers() {
			return c.constInt(c.l.u8, 0)
		}
	}
	return c.constInt(c.l.u8, 1)
}

func (c *fnCtx) alloc(t *Type) Temp {
	if t.HoldsPointers() {
		return c.rt("ard_alloc", c.sizeOf(t))
	}
	return c.rt("ard_alloc_leaf", c.sizeOf(t))
}

// box copies v into fresh collector-managed storage and returns its address.
func (c *fnCtx) box(v Temp) Temp {
	p := c.alloc(c.typeOf(v))
	c.store(p, v)
	return p
}

func (c *fnCtx) panicStr(message string) {
	c.rt("ard_panic", c.constStr(message))
}

// ---- types ----

// cty resolves an AIR type under this instance's type arguments.
func (c *fnCtx) cty(id air.TypeID) (air.TypeID, error) {
	return c.l.tt.subst(id, c.inst.env)
}

func (c *fnCtx) info(id air.TypeID) (*air.TypeInfo, error) {
	concrete, err := c.cty(id)
	if err != nil {
		return nil, err
	}
	return c.l.tt.info(concrete)
}

func (c *fnCtx) ty(id air.TypeID) (*Type, error) {
	concrete, err := c.cty(id)
	if err != nil {
		return nil, err
	}
	return c.l.nt(concrete)
}

// referent returns the type a reference points at, or the type itself and
// false when id is not a reference.
func (c *fnCtx) referent(id air.TypeID) (air.TypeID, bool, error) {
	concrete, err := c.cty(id)
	if err != nil {
		return air.NoType, false, err
	}
	info, err := c.l.tt.info(concrete)
	if err != nil {
		return air.NoType, false, err
	}
	if info.Kind == air.TypeReference {
		return info.Elem, true, nil
	}
	return concrete, false, nil
}

// ---- locals ----

func (c *fnCtx) declareLocals() error {
	c.locals = make([]localVar, len(c.fn.Locals))
	boxed := c.boxedLocals()
	for i, local := range c.fn.Locals {
		id, err := c.cty(local.Type)
		if err != nil {
			return fmt.Errorf("local %s: %w", local.Name, err)
		}
		t, err := c.l.nt(id)
		if err != nil {
			return fmt.Errorf("local %s: %w", local.Name, err)
		}
		v := localVar{typ: t, air: id, boxed: boxed[i], mutable: local.Mutable}
		if v.boxed {
			v.temp = c.temp(c.l.ptr)
		} else {
			v.temp = c.temp(t)
		}
		c.locals[i] = v
	}
	if len(c.defers) > 0 {
		// Registering a defer snapshots every local's cell, so each cell
		// pointer must hold a defined value from the start.
		for i := range c.locals {
			c.emit(Instr{Op: OpConstInt, Dst: c.locals[i].temp, Int: 0})
		}
		c.deferList = c.zero(c.l.listT)
		c.pinLocals()
	}
	return nil
}

// registerDefer schedules a defer statement to run when the function exits.
//
// A deferred body is a closure over the bindings in scope (ADR 0046). Every
// local of a function with defers lives in its own heap cell, so the closure
// is the set of current cells: the record pushed here holds the statement's
// site ID followed by each local's cell pointer.
//
// A defer inside deferred work is registered the same way, while the
// function is running what it deferred. That work runs last in, first out,
// so what is registered there runs as soon as the work that registered it
// is done, which is when a deferred block's own defers run.
func (c *fnCtx) registerDefer(st *air.Stmt) error {
	site := -1
	for i, candidate := range c.defers {
		if candidate == st {
			site = i
		}
	}
	if site < 0 {
		return fmt.Errorf("native: unregistered defer statement")
	}
	words := c.constInt(c.l.u64, int64(len(c.locals)+1))
	record := c.rt("ard_alloc", c.bin(BinMul, c.sizeOf(c.l.ptr), words))
	c.store(record, c.constInt(c.l.ptr, int64(site)))
	for i := range c.locals {
		c.store(c.elemAddr(record, c.l.ptr, c.constInt(c.l.i64, int64(i+1))), c.locals[i].temp)
	}
	c.rt("ard_list_push", c.addrOf(c.deferList), c.addrOf(record), c.sizeOf(c.l.ptr), c.leafOf(c.l.ptr))
	return nil
}

// leave returns from the function, first running registered defers in
// last-in-first-out order. The return value is already computed, so deferred
// work cannot change it.
func (c *fnCtx) leave(value Temp) error {
	if len(c.defers) > 0 && !c.inDefer {
		c.inDefer = true
		// Running deferred work points each local back at the cell that
		// work captured. The cells the locals hold now are the ones the
		// function frees, so they are kept aside and put back afterwards.
		var current []Temp
		if c.drops != nil {
			for i := range c.locals {
				current = append(current, c.copyOf(c.locals[i].temp))
			}
		}
		err := c.loop(func() error {
			remaining := c.getField(c.deferList, listLen)
			if err := c.ifThen(c.cmp(CmpEq, remaining, c.constInt(c.l.i64, 0)), func() error {
				c.emit(Instr{Op: OpBreak})
				return nil
			}); err != nil {
				return err
			}
			top := c.bin(BinSub, remaining, c.constInt(c.l.i64, 1))
			record := c.load(c.elemAddr(c.getField(c.deferList, listPtr), c.l.ptr, top), c.l.ptr)
			c.setField(c.deferList, listLen, top)
			// The function is exiting, so its locals can be pointed back at
			// the cells the deferred body captured.
			for i := range c.locals {
				cell := c.load(c.elemAddr(record, c.l.ptr, c.constInt(c.l.i64, int64(i+1))), c.l.ptr)
				c.emit(Instr{Op: OpCopy, Dst: c.locals[i].temp, A: cell})
			}
			site := c.load(record, c.l.ptr)
			for i, st := range c.defers {
				if err := c.ifThen(c.cmp(CmpEq, site, c.constInt(c.l.ptr, int64(i))), func() error {
					if st.Expr != nil {
						_, err := c.expr(st.Expr)
						return err
					}
					_, _, err := c.block(&st.Body)
					return err
				}); err != nil {
					return err
				}
			}
			if c.drops != nil {
				// A binding the deferred work made for itself holds a cell
				// the record did not.
				for i := range c.locals {
					cell := c.load(c.elemAddr(record, c.l.ptr, c.constInt(c.l.i64, int64(i+1))), c.l.ptr)
					if err := c.ifThen(c.cmp(CmpNe, c.locals[i].temp, cell), func() error {
						if c.deferNests {
							// Work it deferred in turn may read the cell.
							return c.retire(air.LocalID(i))
						}
						return c.dropLocal(air.LocalID(i))
					}); err != nil {
						return err
					}
				}
				c.rt("ard_free", record)
			}
			return nil
		})
		c.inDefer = false
		if err != nil {
			return err
		}
		if c.drops != nil {
			for i := range c.locals {
				c.emit(Instr{Op: OpCopy, Dst: c.locals[i].temp, A: current[i]})
			}
			c.rt("ard_free", c.getField(c.deferList, listPtr))
			if err := c.dropRetired(); err != nil {
				return err
			}
		}
	}
	if !c.inDefer {
		if err := c.dropOwners(); err != nil {
			return err
		}
	}
	c.emit(Instr{Op: OpReturn, A: value})
	return nil
}

func (c *fnCtx) local(id air.LocalID) (*localVar, error) {
	if id < 0 || int(id) >= len(c.locals) {
		return nil, fmt.Errorf("native: invalid local %d", id)
	}
	return &c.locals[id], nil
}

func (c *fnCtx) loadLocal(id air.LocalID) (Temp, error) {
	v, err := c.local(id)
	if err != nil {
		return NoTemp, err
	}
	if v.boxed {
		return c.load(v.temp, v.typ), nil
	}
	// A later operand of the same expression may rebind a mutable local, so
	// its current value is snapshotted (ADR 0078).
	if v.mutable {
		return c.copyOf(v.temp), nil
	}
	return v.temp, nil
}

// bindLocal starts a new binding of a local, with fresh storage when boxed so
// closures from an earlier iteration keep their own cell.
func (c *fnCtx) bindLocal(id air.LocalID, value Temp) error {
	v, err := c.local(id)
	if err != nil {
		return err
	}
	if c.typeOf(value) != v.typ {
		return fmt.Errorf("native: internal type mismatch binding %s: %s to %s", c.fn.Locals[id].Name, c.typeOf(value), v.typ)
	}
	if value, err = c.received(id, value); err != nil {
		return err
	}
	// In a loop, the binding still holds the value of the previous pass. It
	// is freed here, unless deferred work may read that pass's cell when
	// the function returns: see pinLocals.
	if len(c.defers) > 0 && (!c.inDefer || c.deferNests) && c.pinned[id] {
		err = c.retire(id)
	} else {
		err = c.dropLocal(id)
	}
	if err != nil {
		return err
	}
	if v.boxed {
		p := c.alloc(v.typ)
		c.store(p, value)
		c.emit(Instr{Op: OpCopy, Dst: v.temp, A: p})
		return nil
	}
	c.emit(Instr{Op: OpCopy, Dst: v.temp, A: value})
	return nil
}

// received returns the value a binding is given, by bindLocal or by
// storeLocal: every way a binding receives a value goes through one of the
// two. A name the plan has copy its value (Copied) owns it, and every value
// it is given is one it reads where another binding keeps it, so each is
// copied.
func (c *fnCtx) received(id air.LocalID, value Temp) (Temp, error) {
	if c.drops == nil || !c.drops.Copied[id] {
		return value, nil
	}
	v, err := c.local(id)
	if err != nil {
		return NoTemp, err
	}
	return c.deepCopy(v.air, value)
}

func (c *fnCtx) storeLocal(id air.LocalID, value Temp) error {
	v, err := c.local(id)
	if err != nil {
		return err
	}
	if c.typeOf(value) != v.typ {
		return fmt.Errorf("native: internal type mismatch assigning %s: %s to %s", c.fn.Locals[id].Name, c.typeOf(value), v.typ)
	}
	if value, err = c.received(id, value); err != nil {
		return err
	}
	if c.owns(id) || c.drops != nil && c.drops.Replaces[id] {
		// The value being replaced is freed; the binding and its cell stay.
		addr := v.temp
		if !v.boxed {
			addr = c.addrOf(v.temp)
		}
		if err := c.dropAt(v.air, addr); err != nil {
			return err
		}
	}
	if v.boxed {
		c.store(v.temp, value)
		return nil
	}
	c.emit(Instr{Op: OpCopy, Dst: v.temp, A: value})
	return nil
}

func (c *fnCtx) bindParams() error {
	offset := 0
	if takesEnv(c.fn) {
		offset = 1
	}
	for i := range c.fn.Signature.Params {
		if err := c.bindLocal(air.LocalID(i), c.f.Params[offset+i]); err != nil {
			return err
		}
	}
	if len(c.fn.Captures) == 0 {
		return nil
	}
	envT, err := c.l.envType(c.inst)
	if err != nil {
		return err
	}
	env := c.f.Params[0]
	for i, capture := range c.fn.Captures {
		value := c.load(c.fieldAddr(env, envT, envCaptures+i), envT.Fields[envCaptures+i].Type)
		v, err := c.local(capture.Local)
		if err != nil {
			return err
		}
		if capture.Mode == air.CaptureSlot {
			// The closure shares the creator's cell.
			c.emit(Instr{Op: OpCopy, Dst: v.temp, A: value})
			continue
		}
		if err := c.bindLocal(capture.Local, value); err != nil {
			return err
		}
	}
	return nil
}

func (c *fnCtx) globalAddr(id air.GlobalID) Temp {
	base := c.temp(c.l.ptr)
	c.emit(Instr{Op: OpGlobalAddr, Dst: base, Sym: "ard_g"})
	return c.fieldAddr(base, c.l.globalsT, int(id))
}

// envType is the layout of a closure's environment: one field per capture.
func (l *lowerer) envType(inst *instance) (*Type, error) {
	if inst.envT != nil {
		return inst.envT, nil
	}
	// The first field is the same in every environment, so a closure can be
	// freed without knowing what it captured: see dropClosure.
	fields := make([]Field, envCaptures+len(inst.fn.Captures))
	fields[envDrop] = Field{Name: "drop", Type: l.ptr}
	for i, capture := range inst.fn.Captures {
		ft := l.ptr
		if capture.Mode != air.CaptureSlot {
			id, err := l.tt.subst(capture.Type, inst.env)
			if err != nil {
				return nil, err
			}
			if ft, err = l.nt(id); err != nil {
				return nil, err
			}
		}
		fields[envCaptures+i] = Field{Name: fmt.Sprintf("c%d_%s", i, cIdent(capture.Name)), Type: ft}
	}
	inst.envT = l.declare(&Type{Kind: KindStruct, Name: l.symbol("ard_env", inst.fn.Name), Fields: fields})
	return inst.envT, nil
}

// ---- blocks and statements ----

// block lowers a block and returns its result value, if it has one.
func (c *fnCtx) block(b *air.Block) (Temp, bool, error) {
	// The statement a `for` loop's walked value is bound by lasts until
	// the loop is done (air.WalkedUntil): what it lends or makes is given
	// back or freed after the loop, or as the function returns.
	walked := map[int][]int{}
	for i := range b.Stmts {
		if until := air.WalkedUntil(b.Stmts, i); until != i {
			walked[until] = append(walked[until], len(c.pending))
			if err := c.stmtBody(&b.Stmts[i]); err != nil {
				return NoTemp, false, err
			}
			continue
		}
		if err := c.stmt(&b.Stmts[i]); err != nil {
			return NoTemp, false, err
		}
		for _, mark := range walked[i] {
			if err := c.releaseTemporaries(mark); err != nil {
				return NoTemp, false, err
			}
		}
	}
	if b.Result == nil {
		return NoTemp, false, c.dropScoped(b)
	}
	if b.ResultPos.Line != 0 {
		c.line = b.ResultPos.Line
	}
	v, err := c.expr(b.Result)
	if err != nil {
		return NoTemp, false, err
	}
	return v, true, c.dropScoped(b)
}

// dropScoped frees the bindings that end with the block b, last declared
// first. The block's value, if it has one, never refers to them.
func (c *fnCtx) dropScoped(b *air.Block) error {
	if c.drops == nil {
		return nil
	}
	ending := c.drops.Scoped[b]
	for i := len(ending) - 1; i >= 0; i-- {
		if err := c.dropLocal(ending[i]); err != nil {
			return err
		}
	}
	return nil
}

// blockInto lowers a block as one arm of a value-producing construct,
// storing its result in dst. An arm whose result has another type diverges
// (it panics or returns) and leaves dst alone.
func (c *fnCtx) blockInto(b *air.Block, dst Temp) error {
	v, has, err := c.block(b)
	if err != nil {
		return err
	}
	if has && c.typeOf(v) == c.typeOf(dst) {
		c.emit(Instr{Op: OpCopy, Dst: dst, A: v})
	}
	return nil
}

// stmt lowers a statement, then frees the temporaries it made.
func (c *fnCtx) stmt(st *air.Stmt) error {
	mark := len(c.pending)
	if err := c.stmtBody(st); err != nil {
		return err
	}
	return c.releaseTemporaries(mark)
}

func (c *fnCtx) stmtBody(st *air.Stmt) error {
	if st.Pos.Line != 0 {
		c.line = st.Pos.Line
	}
	switch st.Kind {
	case air.StmtLet:
		v, err := c.local(st.Local)
		if err != nil {
			return err
		}
		if st.Value == nil {
			return c.bindLocal(st.Local, c.zero(v.typ))
		}
		if st.Predeclare && v.boxed {
			// The initializer captures this binding's cell, so the cell must
			// exist before the initializer runs.
			c.emit(Instr{Op: OpCopy, Dst: v.temp, A: c.alloc(v.typ)})
			value, err := c.expr(st.Value)
			if err != nil {
				return err
			}
			return c.storeLocal(st.Local, value)
		}
		if st.Take && c.l.drops != nil && st.Value.Kind == air.ExprListAt {
			return c.takeItem(st)
		}
		value, err := c.expr(st.Value)
		if err != nil {
			return err
		}
		return c.bindLocal(st.Local, value)
	case air.StmtAssign:
		value, err := c.expr(st.Value)
		if err != nil {
			return err
		}
		return c.storeLocal(st.Local, value)
	case air.StmtAssignGlobal:
		value, err := c.expr(st.Value)
		if err != nil {
			return err
		}
		addr := c.globalAddr(st.Global)
		if c.drops != nil {
			// The module binding owns what it holds: the value it replaces
			// is freed.
			if err := c.dropAt(c.l.air.Globals[st.Global].Type, addr); err != nil {
				return err
			}
		}
		c.store(addr, value)
		return nil
	case air.StmtSetField:
		elem, isRef, err := c.referent(st.Target.Type)
		if err != nil {
			return err
		}
		var base Temp
		if isRef {
			if base, err = c.expr(st.Target); err != nil {
				return err
			}
		} else if base, err = c.addressOf(st.Target); err != nil {
			return err
		}
		structT, err := c.l.nt(elem)
		if err != nil {
			return err
		}
		value, err := c.expr(st.Value)
		if err != nil {
			return err
		}
		if st.Field < 0 || st.Field >= len(structT.Fields) || structT.Fields[st.Field].Type != c.typeOf(value) {
			return fmt.Errorf("native: invalid field assignment %s", st.FieldName)
		}
		field := c.fieldAddr(base, structT, st.Field)
		if c.l.drops != nil && !st.Take {
			// The field owned its old value, which nothing else can reach.
			// A loop that took that value out owns it now.
			info, err := c.l.tt.info(elem)
			if err != nil {
				return err
			}
			if st.Field < len(info.Fields) {
				if err := c.dropAt(info.Fields[st.Field].Type, field); err != nil {
					return err
				}
			}
		}
		c.store(field, value)
		return nil
	case air.StmtSetPointee:
		target, err := c.expr(st.Target)
		if err != nil {
			return err
		}
		value, err := c.expr(st.Value)
		if err != nil {
			return err
		}
		if c.typeOf(target) != c.l.ptr {
			return fmt.Errorf("native: assignment through a trait reference is not supported yet")
		}
		if c.l.drops != nil && !st.Take {
			if pointee, isRef, err := c.referent(st.Target.Type); err != nil {
				return err
			} else if isRef {
				if err := c.dropAt(pointee, target); err != nil {
					return err
				}
			}
		}
		c.store(target, value)
		return nil
	case air.StmtExpr:
		_, err := c.expr(st.Expr)
		return err
	case air.StmtWhile:
		return c.loop(func() error {
			// The condition's temporaries are freed on every pass, before
			// the loop can exit.
			mark := len(c.pending)
			cond, err := c.expr(st.Condition)
			if err != nil {
				return err
			}
			if err := c.releaseTemporaries(mark); err != nil {
				return err
			}
			if err := c.ifThen(c.not(cond), func() error {
				c.emit(Instr{Op: OpBreak})
				return nil
			}); err != nil {
				return err
			}
			_, _, err = c.block(&st.Body)
			return err
		})
	case air.StmtForMap:
		return c.forMap(st)
	case air.StmtBreak:
		c.emit(Instr{Op: OpBreak})
		return nil
	case air.StmtDefer:
		return c.registerDefer(st)
	case air.StmtSetForeignField:
		return c.setCField(st)
	case air.StmtSetForeignValue:
		return fmt.Errorf("native: Go values are not available on the native target")
	}
	return fmt.Errorf("native: unsupported statement kind %d", st.Kind)
}

// ---- places ----

// place returns the address of the storage an expression denotes. ok is
// false when the expression is a value rather than a place.
func (c *fnCtx) place(e *air.Expr) (addr Temp, ok bool, err error) {
	switch e.Kind {
	case air.ExprLoadLocal:
		v, err := c.local(e.Payload.(*air.LocalExprPayload).Local)
		if err != nil {
			return NoTemp, false, err
		}
		if v.boxed {
			return v.temp, true, nil
		}
		return c.addrOf(v.temp), true, nil
	case air.ExprLoadGlobal:
		return c.globalAddr(e.Payload.(*air.GlobalExprPayload).Global), true, nil
	case air.ExprDeref:
		p, err := c.expr(e.Target)
		if err != nil {
			return NoTemp, false, err
		}
		return p, c.typeOf(p) == c.l.ptr, nil
	case air.ExprGetField, air.ExprTupleElem:
		elem, isRef, err := c.referent(e.Target.Type)
		if err != nil {
			return NoTemp, false, err
		}
		var base Temp
		if isRef {
			if base, err = c.expr(e.Target); err != nil {
				return NoTemp, false, err
			}
		} else {
			base, ok, err = c.place(e.Target)
			if err != nil || !ok {
				return NoTemp, false, err
			}
		}
		t, err := c.l.nt(elem)
		if err != nil {
			return NoTemp, false, err
		}
		return c.fieldAddr(base, t, e.Payload.(*air.FieldExprPayload).Field), true, nil
	case air.ExprForeignFieldAccess:
		return c.cFieldPlace(e)
	case air.ExprListAt:
		// An element, `xs[i]`, lies in the list's storage, or in place in
		// an array, which elements finds the place of.
		ptr, length, elemT, err := c.elements(e.Target)
		if err != nil {
			return NoTemp, false, err
		}
		index, err := c.expr(&e.Args[0])
		if err != nil {
			return NoTemp, false, err
		}
		if err := c.ifThen(c.not(c.inBounds(index, length)), func() error {
			c.rt("ard_index_panic", index, length)
			return nil
		}); err != nil {
			return NoTemp, false, err
		}
		return c.elemAddr(ptr, elemT, index), true, nil
	}
	return NoTemp, false, nil
}

// addressOf returns an address for an expression's value: the place itself,
// or a temporary holding the value when the expression is not a place.
func (c *fnCtx) addressOf(e *air.Expr) (Temp, error) {
	addr, ok, err := c.place(e)
	if err != nil {
		return NoTemp, err
	}
	if ok {
		return addr, nil
	}
	v, err := c.expr(e)
	if err != nil {
		return NoTemp, err
	}
	return c.addrOf(c.copyOf(v)), nil
}

// through evaluates an expression whose type may be a reference and returns
// the referent value and its concrete AIR type.
func (c *fnCtx) through(e *air.Expr) (Temp, *air.TypeInfo, error) {
	elem, isRef, err := c.referent(e.Type)
	if err != nil {
		return NoTemp, nil, err
	}
	info, err := c.l.tt.info(elem)
	if err != nil {
		return NoTemp, nil, err
	}
	v, err := c.expr(e)
	if err != nil {
		return NoTemp, nil, err
	}
	if !isRef || c.typeOf(v) != c.l.ptr {
		return v, info, nil
	}
	t, err := c.l.nt(elem)
	if err != nil {
		return NoTemp, nil, err
	}
	return c.load(v, t), info, nil
}

// pointerTo returns the address of the storage holding an expression's
// value, reading through a reference when the expression is one. Mutating
// operations use it to update the storage in place.
func (c *fnCtx) pointerTo(e *air.Expr) (Temp, *air.TypeInfo, error) {
	elem, isRef, err := c.referent(e.Type)
	if err != nil {
		return NoTemp, nil, err
	}
	info, err := c.l.tt.info(elem)
	if err != nil {
		return NoTemp, nil, err
	}
	if isRef {
		p, err := c.expr(e)
		return p, info, err
	}
	p, err := c.addressOf(e)
	return p, info, err
}

// ---- boxing analysis ----

// boxedLocals finds the locals whose storage can outlive or be shared beyond
// this frame: those whose slot a closure captures, and those whose address an
// explicit pointer expression takes. Ard has no borrow checker (ADR 0073), so
// every address-taken local is conservatively heap-allocated.
func (c *fnCtx) boxedLocals() []bool {
	boxed := make([]bool, len(c.fn.Locals))
	mark := func(id air.LocalID) {
		if id >= 0 && int(id) < len(boxed) {
			boxed[id] = true
		}
	}
	for _, capture := range c.fn.Captures {
		if capture.Mode == air.CaptureSlot {
			mark(capture.Local)
		}
	}
	walkBlock(&c.fn.Body, func(st *air.Stmt) {
		if st.Kind == air.StmtDefer {
			c.defers = append(c.defers, st)
		}
	}, func(e *air.Expr) {
		switch e.Kind {
		case air.ExprMutRef:
			if p, ok := e.Payload.(*air.ReferenceExprPayload); ok && p != nil && p.Mode == air.AddressablePlace {
				if root, ok := c.placeRoot(e.Target); ok {
					mark(root)
				}
			}
		case air.ExprMakeClosure:
			p := e.Payload.(*air.CallExprPayload)
			if p.Function >= 0 && int(p.Function) < len(c.l.air.Functions) {
				child := &c.l.air.Functions[p.Function]
				for i, capture := range child.Captures {
					if capture.Mode == air.CaptureSlot && i < len(p.CaptureLocals) {
						mark(p.CaptureLocals[i])
					}
				}
			}
		}
	})
	if len(c.defers) > 0 {
		// A deferred body may read any binding in scope when it finally runs.
		for i := range boxed {
			boxed[i] = true
		}
	}
	return boxed
}

// walkBlock calls stmt for every statement in b and expr for every
// expression, including those nested in other statements and expressions.
func walkBlock(b *air.Block, stmt func(*air.Stmt), expr func(*air.Expr)) {
	for i := range b.Stmts {
		walkStmt(&b.Stmts[i], stmt, expr)
	}
	walkExpr(b.Result, stmt, expr)
}

func walkStmt(st *air.Stmt, stmt func(*air.Stmt), expr func(*air.Expr)) {
	stmt(st)
	walkExpr(st.Value, stmt, expr)
	walkExpr(st.Expr, stmt, expr)
	walkExpr(st.Target, stmt, expr)
	walkExpr(st.Condition, stmt, expr)
	walkBlock(&st.Body, stmt, expr)
}

func walkExpr(e *air.Expr, stmt func(*air.Stmt), expr func(*air.Expr)) {
	if e == nil {
		return
	}
	expr(e)
	walkExpr(e.Target, stmt, expr)
	for i := range e.Args {
		walkExpr(&e.Args[i], stmt, expr)
	}
	block := func(b *air.Block) { walkBlock(b, stmt, expr) }
	switch p := e.Payload.(type) {
	case *air.BinaryExprPayload:
		if p != nil {
			walkExpr(p.Left, stmt, expr)
			walkExpr(p.Right, stmt, expr)
		}
	case *air.BlockExprPayload:
		if p != nil {
			block(&p.Body)
		}
	case *air.IfExprPayload:
		if p != nil {
			walkExpr(p.Condition, stmt, expr)
			block(&p.Then)
			block(&p.Else)
		}
	case *air.MatchExprPayload:
		if p != nil {
			for i := range p.Arms {
				block(&p.Arms[i].Body)
			}
		}
	case *air.MaybeMatchExprPayload:
		if p != nil {
			block(&p.Some)
			block(&p.None)
		}
	case *air.TryExprPayload:
		if p != nil {
			block(&p.Catch)
		}
	case *air.AggregateExprPayload:
		if p != nil {
			for i := range p.Entries {
				walkExpr(&p.Entries[i].Key, stmt, expr)
				walkExpr(&p.Entries[i].Value, stmt, expr)
			}
			for i := range p.Fields {
				walkExpr(&p.Fields[i].Value, stmt, expr)
			}
		}
	case *air.SelectExprPayload:
		if p != nil {
			for i := range p.Cases {
				walkExpr(p.Cases[i].Channel, stmt, expr)
				walkExpr(p.Cases[i].Value, stmt, expr)
				block(&p.Cases[i].Body)
			}
		}
	}
}

// placeRoot finds the local that holds a place expression's storage inline.
// A place reached through a reference has no such local.
func (c *fnCtx) placeRoot(e *air.Expr) (air.LocalID, bool) {
	for e != nil {
		switch e.Kind {
		case air.ExprLoadLocal:
			return e.Payload.(*air.LocalExprPayload).Local, true
		case air.ExprGetField, air.ExprTupleElem, air.ExprForeignFieldAccess:
			if e.Target == nil {
				return 0, false
			}
			if _, isRef, err := c.referent(e.Target.Type); err != nil || isRef {
				return 0, false
			}
			e = e.Target
		case air.ExprListAt:
			// An array holds its elements inline; a list or a slice holds
			// them in storage of their own.
			if e.Target == nil {
				return 0, false
			}
			elem, isRef, err := c.referent(e.Target.Type)
			if err != nil || isRef {
				return 0, false
			}
			if info, err := c.l.tt.info(elem); err != nil || info.Kind != air.TypeFixedArray {
				return 0, false
			}
			e = e.Target
		default:
			return 0, false
		}
	}
	return 0, false
}
