package native

import (
	"fmt"

	"github.com/akonwi/ard/compiler/air"
)

// A program built without the collector frees each value when the binding
// that owns it is done with it. Which bindings own their values, and where
// each gives its value up, is decided by the ownership check and handed to
// the lowerer as a DropPlan.
//
// The scheme keeps one invariant: an owning binding holds either a live
// value or zeroes. A binding starts as zeroes, and is zeroed again when its
// value is given up. Freeing zeroes does nothing, so a binding can be freed
// wherever it might still hold a value without knowing whether it does:
//
//   - before it is bound or assigned a new value, which frees the value of
//     the previous pass through a loop;
//   - when the function returns.
//
// A value therefore lives until its binding is rebound or the function
// returns, which can be later than the end of the block that declared it.
//
// A string is owned like any other value here: a value that holds one has
// bytes of its own, copied when the value is read out of the place that keeps
// it. That is what lets a string be freed with its owner. Where the read is
// the last use of a binding, the ownership check plans it as a move instead,
// and the binding gives its value up as one that owns storage does.
//
// A value that is made and never bound, such as a list built in an argument,
// is freed when the statement that made it is done.
//
// An element that is overwritten or deleted is freed where that happens.
//
// A closure's environment is freed with the function value that holds it. A
// closure that outlives the call it was made in owns what it captured, and
// its environment says how to free that; any other only borrowed it.
//
// `let xs = &mut []` makes a cell for the new value. The binding owns that
// cell: it is freed with the value in it, or alone once `xs.*` has taken the
// value out.
//
// Not freed yet: trait and `Any` values, a value handed out by `try` or a
// conditional when nothing takes it, a value sent on a channel and never
// received, and, in a function with deferred work, the value a binding held
// on an earlier pass through a loop.

// DropPlan says which bindings own their values in a program that frees
// values instead of collecting them.
type DropPlan struct {
	Functions map[*air.Function]*FunctionDrops
	// Globals maps each module-level binding to the function the
	// ownership check made of its initializer (ownership.Plan.Globals),
	// whose drops are in Functions. A binding without one is set by
	// lowering its initializer as an expression, freeing nothing.
	Globals map[air.GlobalID]*air.Function
}

// FunctionDrops is the DropPlan of one function.
type FunctionDrops struct {
	// Owners holds the bindings that own the value they are bound to.
	Owners map[air.LocalID]bool
	// Scoped maps a block to the bindings declared in it that are freed
	// when the block ends.
	Scoped map[*air.Block][]air.LocalID
	// Copies holds the expressions whose value is copied as it is taken,
	// because its type copies implicitly.
	Copies map[*air.Expr]bool
	// Temporaries holds the expressions that make a value nothing takes. It
	// is freed when the statement that made it is done.
	Temporaries map[*air.Expr]bool
	// Matched holds the subjects of a match that the match owns. The arm
	// that runs frees what its pattern did not give to a binding that owns.
	Matched map[*air.Expr]bool
	// Boxes holds the bindings bound once to `&mut` of a new value. Each
	// owns the cell that value lives in.
	Boxes map[air.LocalID]bool
	// Owning holds the expressions that make a value around another and own
	// what they hold: a closure that outlives the call it is made in, an
	// adapted function, and a trait value, dynamically typed value or Maybe
	// made from a value that is new or taken.
	Owning map[*air.Expr]bool
	// Unwrapped holds the `expect`, `or` and `try` that take a Maybe along
	// with the value they take out of it. Storage the Maybe kept the value
	// in is freed there. It also holds the `map`, `and_then` and `map_err`
	// that take what they are called on.
	Unwrapped map[*air.Expr]bool
	// Emptied holds the reads of a field or an element that take it out of
	// a value the function keeps. Each leaves zeroes where the part was.
	Emptied map[*air.Expr]bool
	// Lent holds the pointers made to a new value only to be read where
	// they are made. Each points at the value where the statement keeps
	// it, not at a cell of its own.
	Lent map[*air.Expr]bool
	// CaptureCopies maps the creation of a closure that outlives the call to
	// the captures, by position, that it takes a copy of.
	CaptureCopies map[*air.Expr]map[int]bool
	// Copied holds the names that read their value where another binding
	// keeps it, and that take a copy where they are bound instead, because
	// that binding is changed, moved or done with while they are in use.
	// Each owns its copy.
	Copied map[air.LocalID]bool
	// Replaces holds the captures a closure assigns, of a binding that owns
	// what it holds in the function that made the closure: an assignment
	// through one frees the value it replaces.
	Replaces map[air.LocalID]bool
	// Held maps an operand that the expression around it takes to that
	// expression, when an operand made after it may leave part way
	// through. It is kept where the function frees it on the way out
	// until the expression has it.
	Held map[*air.Expr]*air.Expr
	// Moves maps an expression to the bindings it gives up: the read of a
	// binding whose value is taken, a value that copies implicitly included
	// where the read is the binding's last use, or the creation of a
	// closure that takes what it captures.
	Moves map[*air.Expr][]air.LocalID
}

// dropsFor returns the plan a function instance is lowered with, or nil when
// its values are not freed. A generic function has one plan for all of its
// instances: the ownership check treats a value of a parameter's type as
// owning storage, and each instance frees it only if its type really does.
func (l *lowerer) dropsFor(inst *instance) *FunctionDrops {
	if l.drops == nil {
		return nil
	}
	return l.drops.Functions[inst.fn]
}

// owns reports whether the function frees what the local holds.
func (c *fnCtx) owns(id air.LocalID) bool {
	if c.drops == nil || !c.drops.Owners[id] || id < 0 || int(id) >= len(c.locals) {
		return false
	}
	owns, err := c.l.ownsStorage(c.locals[id].air)
	return err == nil && owns
}

// ownsBox reports whether a local owns a cell made for the value it points
// at, as `let xs = &mut []` does, and returns that value's type.
func (c *fnCtx) ownsBox(id air.LocalID) (air.TypeID, bool) {
	if c.drops == nil || !c.drops.Boxes[id] || id < 0 || int(id) >= len(c.locals) || c.locals[id].typ != c.l.ptr {
		return air.NoType, false
	}
	pointee, isRef, err := c.referent(c.locals[id].air)
	if err != nil || !isRef {
		return air.NoType, false
	}
	return pointee, true
}

// dropBox frees the cell a local made for the value it points at, and that
// value with it unless moved says the value was taken out. The local is left
// holding a null pointer. at is the address of the local's own storage.
func (c *fnCtx) dropBox(pointee air.TypeID, at Temp, moved bool) error {
	box := c.load(at, c.l.ptr)
	if err := c.ifThen(c.cmp(CmpNe, box, c.null()), func() error {
		if !moved {
			if err := c.dropAt(pointee, box); err != nil {
				return err
			}
		}
		c.rt("ard_free", box)
		return nil
	}); err != nil {
		return err
	}
	c.store(at, c.null())
	return nil
}

// ownsCell reports whether the function frees the cell a boxed local lives
// in. It does for every boxed local except one that is a closure's view of a
// binding it captured, whose cell belongs to the closure or to its creator.
func (c *fnCtx) ownsCell(id air.LocalID) bool {
	if c.drops == nil || id < 0 || int(id) >= len(c.locals) || !c.locals[id].boxed {
		return false
	}
	for _, capture := range c.fn.Captures {
		if capture.Local == id && capture.Mode == air.CaptureSlot {
			return false
		}
	}
	return true
}

// clearOwners gives every owning binding its starting value of zeroes, and
// every cell the function owns a null pointer until the binding is bound.
func (c *fnCtx) clearOwners() {
	for i := range c.locals {
		id := air.LocalID(i)
		_, box := c.ownsBox(id)
		switch {
		case c.ownsCell(id):
			c.emit(Instr{Op: OpCopy, Dst: c.locals[i].temp, A: c.null()})
		case (c.owns(id) || box) && !c.locals[i].boxed:
			c.emit(Instr{Op: OpCopy, Dst: c.locals[i].temp, A: c.zero(c.locals[i].typ)})
		}
	}
}

// dropLocal frees what a binding holds, if the function owns it, and leaves
// the binding holding zeroes. A boxed binding's cell is freed too, whether or
// not the value in it is the function's to free: by the time the binding is
// rebound or the function returns, nothing that borrowed the cell is left.
func (c *fnCtx) dropLocal(id air.LocalID) error {
	if id < 0 || int(id) >= len(c.locals) {
		return nil
	}
	v := &c.locals[id]
	pointee, box := c.ownsBox(id)
	if !v.boxed {
		if box {
			return c.dropBox(pointee, c.addrOf(v.temp), false)
		}
		if !c.owns(id) {
			return nil
		}
		return c.dropAt(v.air, c.addrOf(v.temp))
	}
	if !c.ownsCell(id) {
		return nil
	}
	if err := c.ifThen(c.cmp(CmpNe, v.temp, c.null()), func() error {
		return c.dropCell(id, v.temp)
	}); err != nil {
		return err
	}
	c.emit(Instr{Op: OpCopy, Dst: v.temp, A: c.null()})
	return nil
}

// dropCell frees a cell that a boxed binding lived in, with what it holds.
func (c *fnCtx) dropCell(id air.LocalID, cell Temp) error {
	if pointee, box := c.ownsBox(id); box {
		if err := c.dropBox(pointee, cell, false); err != nil {
			return err
		}
	}
	if c.owns(id) {
		if err := c.dropAt(c.locals[id].air, cell); err != nil {
			return err
		}
	}
	c.rt("ard_free", cell)
	return nil
}

// Deferred work reads the bindings it mentions when the function returns,
// and sees each as it was bound when the defer statement ran. So a binding
// that deferred work mentions keeps the cell of every pass through a loop
// until the function returns: binding it again retires the old cell to a
// list, and the function frees the list's cells once deferred work is done.
// A binding no deferred work mentions is freed when it is bound again, as in
// any other function.

// pinLocals finds the bindings that deferred work mentions and gives each
// one that owns its cell a list for the cells it retires.
func (c *fnCtx) pinLocals() {
	c.pinned = make([]bool, len(c.locals))
	pin := func(id air.LocalID) {
		if id >= 0 && int(id) < len(c.pinned) {
			c.pinned[id] = true
		}
	}
	for _, st := range c.defers {
		walkStmt(st, func(inner *air.Stmt) {
			pin(inner.Local)
			pin(inner.ValueLocal)
		}, func(e *air.Expr) {
			switch p := e.Payload.(type) {
			case *air.LocalExprPayload:
				if p != nil {
					pin(p.Local)
				}
			case *air.CallExprPayload:
				if p != nil && e.Kind == air.ExprMakeClosure {
					for _, local := range p.CaptureLocals {
						pin(local)
					}
				}
			}
		})
	}
	for _, st := range c.defers {
		walkBlock(&st.Body, func(inner *air.Stmt) {
			if inner.Kind == air.StmtDefer {
				c.deferNests = true
			}
		}, func(*air.Expr) {})
	}
	c.retired = map[air.LocalID]Temp{}
	for i := range c.locals {
		if id := air.LocalID(i); c.pinned[i] && c.ownsCell(id) {
			c.retired[id] = c.zero(c.l.listT)
		}
	}
}

// retire keeps the cell a pinned binding holds, as the binding is bound
// again, to be freed when the function returns.
func (c *fnCtx) retire(id air.LocalID) error {
	list, ok := c.retired[id]
	if !ok {
		return nil
	}
	cell := c.locals[id].temp
	return c.ifThen(c.cmp(CmpNe, cell, c.null()), func() error {
		c.rt("ard_list_push", c.addrOf(list), c.addrOf(cell), c.sizeOf(c.l.ptr), c.leafOf(c.l.ptr))
		return nil
	})
}

// dropRetired frees every retired cell and the lists that held them.
func (c *fnCtx) dropRetired() error {
	for i := range c.locals {
		id := air.LocalID(i)
		list, ok := c.retired[id]
		if !ok {
			continue
		}
		cells := c.getField(list, listPtr)
		if err := c.countTo(c.getField(list, listLen), func(n Temp) error {
			return c.dropCell(id, c.load(c.elemAddr(cells, c.l.ptr, n), c.l.ptr))
		}); err != nil {
			return err
		}
		c.rt("ard_free", cells)
	}
	return nil
}

// dropOwners frees every owning binding, as the function returns, along with
// any temporary whose statement the return cut short.
func (c *fnCtx) dropOwners() error {
	for i := range c.locals {
		if err := c.dropLocal(air.LocalID(i)); err != nil {
			return err
		}
	}
	for _, slot := range c.slots {
		if err := c.dropSlot(slot); err != nil {
			return err
		}
	}
	return nil
}

// A temporary is kept in a slot from where it is made until its statement is
// done. The slot follows the same rule as an owning binding: it holds a live
// value or zeroes. It starts as zeroes when the function is entered, because
// the expression that fills it may sit on a path the statement does not take.
type tempSlot struct {
	air  air.TypeID
	temp Temp
	// lend marks a slot that holds a c::Handle whose value a statement is
	// lent (ADR 0137), or 0, and gives the lend back instead of freeing.
	lend bool
}

// dropSlot frees what a slot holds, or gives back the lend it holds, and
// leaves it zeroed.
func (c *fnCtx) dropSlot(slot tempSlot) error {
	if !slot.lend {
		return c.dropAt(slot.air, c.addrOf(slot.temp))
	}
	return c.ifThen(c.cmp(CmpNe, slot.temp, c.constInt(c.l.u64, 0)), func() error {
		c.rt("ard_c_handle_return", slot.temp)
		c.emit(Instr{Op: OpCopy, Dst: slot.temp, A: c.constInt(c.l.u64, 0)})
		return nil
	})
}

// holdLend keeps handle, whose value e is lent, to give the lend back when
// the current statement is done.
func (c *fnCtx) holdLend(e *air.Expr, handle Temp) {
	slot, ok := c.slotFor[e]
	if !ok {
		slot = tempSlot{temp: c.temp(c.l.u64), lend: true}
		c.slotFor[e] = slot
		c.slots = append(c.slots, slot)
		c.f.Body = append([]Instr{{Op: OpZero, Dst: slot.temp, Line: c.fn.Pos.Line}}, c.f.Body...)
	}
	// A statement left through `break` skips its cleanup; the lend it left
	// is given back before the slot is filled again.
	if err := c.dropSlot(slot); err != nil {
		// dropSlot fails only when its body does, which it cannot.
		panic(err)
	}
	c.emit(Instr{Op: OpCopy, Dst: slot.temp, A: handle})
	c.pending = append(c.pending, slot)
}

// holdTemporary keeps v, the value of an expression nothing takes, to be
// freed when the current statement is done.
func (c *fnCtx) holdTemporary(e *air.Expr, v Temp) error {
	id, err := c.cty(e.Type)
	if err != nil {
		return err
	}
	return c.holdAs(e, id, v)
}

// holdAs keeps v, a value of the type id that the expression e made along
// the way and that nothing takes, to be freed when the current statement is
// done.
func (c *fnCtx) holdAs(e *air.Expr, id air.TypeID, v Temp) error {
	if owns, err := c.l.ownsStorage(id); err != nil || !owns {
		return err
	}
	slot, ok := c.slotFor[e]
	if !ok {
		slot = tempSlot{air: id, temp: c.temp(c.typeOf(v))}
		c.slotFor[e] = slot
		c.slots = append(c.slots, slot)
		// Zeroed at the top of the function, ahead of any path to here.
		c.f.Body = append([]Instr{{Op: OpZero, Dst: slot.temp, Line: c.fn.Pos.Line}}, c.f.Body...)
	}
	// A statement left through `break` skips its cleanup; whatever it left
	// in the slot is freed before the slot is filled again.
	if err := c.dropAt(slot.air, c.addrOf(slot.temp)); err != nil {
		return err
	}
	c.emit(Instr{Op: OpCopy, Dst: slot.temp, A: v})
	c.pending = append(c.pending, slot)
	return nil
}

// An operand whose value the expression around it takes is in flight from
// when it is made until that expression is: an argument for an `own`
// parameter, a field of a struct literal, an element of a list literal.
// When an operand made after it may leave the function or a loop, as a
// `try` or a `break` in a block may, the ownership check says to hold it.
// It is then kept in a slot, which the function frees on the way out as it
// frees a temporary, and which is cleared without freeing once the
// expression has the value.

// holdInFlight keeps v, the value of the operand e, until parent takes it.
func (c *fnCtx) holdInFlight(e, parent *air.Expr, v Temp) error {
	id, err := c.cty(e.Type)
	if err != nil {
		return err
	}
	if owns, err := c.l.ownsStorage(id); err != nil || !owns {
		return err
	}
	slot, ok := c.inFlightSlot[e]
	if !ok {
		slot = tempSlot{air: id, temp: c.temp(c.typeOf(v))}
		c.inFlightSlot[e] = slot
		c.slots = append(c.slots, slot)
		// Zeroed at the top of the function, ahead of any path to here.
		c.f.Body = append([]Instr{{Op: OpZero, Dst: slot.temp, Line: c.fn.Pos.Line}}, c.f.Body...)
	}
	// A `break` that left the expression last time left its value here.
	if err := c.dropAt(slot.air, c.addrOf(slot.temp)); err != nil {
		return err
	}
	c.emit(Instr{Op: OpCopy, Dst: slot.temp, A: v})
	c.inFlight[parent] = append(c.inFlight[parent], slot)
	return nil
}

// letGo clears the slots of the operands e has taken, which are e's now.
func (c *fnCtx) letGo(e *air.Expr) {
	for _, slot := range c.inFlight[e] {
		c.emit(Instr{Op: OpCopy, Dst: slot.temp, A: c.zero(c.typeOf(slot.temp))})
	}
	delete(c.inFlight, e)
}

// heldPlace returns the address of a part of a temporary, a field of a
// field of what a call returned, in the slot that keeps the temporary. It
// is called after the part has been read, which is when the temporary was
// put in its slot.
func (c *fnCtx) heldPlace(e *air.Expr) (addr Temp, ok bool, err error) {
	if slot, held := c.slotFor[e]; held {
		return c.addrOf(slot.temp), true, nil
	}
	if (e.Kind != air.ExprGetField && e.Kind != air.ExprTupleElem) || e.Target == nil {
		return NoTemp, false, nil
	}
	elem, isRef, err := c.referent(e.Target.Type)
	if err != nil || isRef {
		return NoTemp, false, err
	}
	base, ok, err := c.heldPlace(e.Target)
	if err != nil || !ok {
		return NoTemp, false, err
	}
	t, err := c.l.nt(elem)
	if err != nil {
		return NoTemp, false, err
	}
	return c.fieldAddr(base, t, e.Payload.(*air.FieldExprPayload).Field), true, nil
}

// releaseTemporaries frees the temporaries made since mark, the length of
// the pending list when the statement began.
func (c *fnCtx) releaseTemporaries(mark int) error {
	for _, slot := range c.pending[mark:] {
		if err := c.dropSlot(slot); err != nil {
			return err
		}
	}
	c.pending = c.pending[:mark]
	return nil
}

// giveUp records that the expression e has taken the value of each binding
// it moves, so those bindings no longer hold anything to free. cells is set
// when e is a closure that keeps the bindings' cells, which then must not be
// freed either.
func (c *fnCtx) giveUp(e *air.Expr, cells bool) {
	if c.drops == nil {
		return
	}
	for _, id := range c.drops.Moves[e] {
		if id < 0 || int(id) >= len(c.locals) {
			continue
		}
		v := &c.locals[id]
		switch {
		case v.boxed && cells && c.capturesCell(e, id):
			// The closure has the cell now, whatever is in it.
			if c.ownsCell(id) {
				c.emit(Instr{Op: OpCopy, Dst: v.temp, A: c.null()})
			}
		case !c.owns(id):
		case !v.boxed:
			c.emit(Instr{Op: OpCopy, Dst: v.temp, A: c.zero(v.typ)})
		default:
			if err := c.ifThen(c.cmp(CmpNe, v.temp, c.null()), func() error {
				c.store(v.temp, c.zero(v.typ))
				return nil
			}); err != nil {
				// ifThen fails only when its body does.
				panic(err)
			}
		}
	}
}

// capturesCell reports whether the closure made by e keeps the cell the
// binding lives in. One that captures the binding's value instead leaves the
// cell, now empty, with the function that made it: a binding lives in a cell
// as soon as anything takes its address, whether or not a closure writes it.
func (c *fnCtx) capturesCell(e *air.Expr, id air.LocalID) bool {
	p, _ := e.Payload.(*air.CallExprPayload)
	if p == nil || p.Function < 0 || int(p.Function) >= len(c.l.air.Functions) {
		return false
	}
	child := &c.l.air.Functions[p.Function]
	for i, capture := range child.Captures {
		if i < len(p.CaptureLocals) && p.CaptureLocals[i] == id && capture.Mode == air.CaptureSlot {
			return true
		}
	}
	return false
}

// emptyBoxes frees the cell of each binding whose value the expression e
// took out with `binding.*`. The value itself now belongs to whatever took
// it.
func (c *fnCtx) emptyBoxes(e *air.Expr) error {
	for _, id := range c.drops.Moves[e] {
		pointee, box := c.ownsBox(id)
		if !box {
			continue
		}
		v := &c.locals[id]
		at := v.temp
		if !v.boxed {
			at = c.addrOf(v.temp)
		}
		if err := c.dropBox(pointee, at, true); err != nil {
			return err
		}
	}
	return nil
}

// dropAt frees the storage that the value at addr refers to and leaves
// zeroes in its place.
func (c *fnCtx) dropAt(id air.TypeID, addr Temp) error {
	owns, err := c.l.ownsStorage(id)
	if err != nil || !owns {
		return err
	}
	fn, err := c.l.dropFn(id)
	if err != nil {
		return err
	}
	c.call(fn, nil, addr)
	return nil
}

// dropFn returns the function `void drop(ptr value)` for a concrete type
// that owns storage. It frees what the value refers to and zeroes the value.
func (l *lowerer) dropFn(id air.TypeID) (string, error) {
	if name, ok := l.dropByType[id]; ok {
		return name, nil
	}
	info, err := l.tt.info(id)
	if err != nil {
		return "", err
	}
	t, err := l.nt(id)
	if err != nil {
		return "", err
	}
	name := l.symbol("ard_drop", info.Name)
	// Registered before the body is built, so a type that contains itself
	// calls the function being generated.
	l.dropByType[id] = name
	c, f := l.derived(name, "drop for "+info.Name, 1, nil)
	value := f.Params[0]

	switch info.Kind {
	case air.TypeStr:
		// Most strings a program drops are empty: the zeroes a binding is
		// left with when its value is moved, or a field never given text.
		// An empty string owns no bytes, so it is not handed to the
		// runtime at all.
		text := c.load(value, t)
		if err := c.ifThen(c.cmp(CmpNe, c.getField(text, strLen), c.constInt(l.i64, 0)), func() error {
			c.rt("ard_str_free", text)
			return nil
		}); err != nil {
			return "", err
		}
	case air.TypeFunction:
		c.rt("ard_env_free", c.getField(c.load(value, t), closureEnv))
	case air.TypeChannel, air.TypeReceiver, air.TypeSender:
		// The last value that refers to a channel frees it, along with
		// whatever was sent and never received.
		elements := c.null()
		if owns, err := l.ownsStorage(info.Elem); err != nil {
			return "", err
		} else if owns {
			fn, err := l.dropFn(info.Elem)
			if err != nil {
				return "", err
			}
			elements = c.funcAddr(fn)
		}
		c.rt("ard_chan_release", c.load(value, t), elements)
	case air.TypeTraitObject:
		object := c.load(value, t)
		if err := c.dropBoxed(c.getField(object, traitVtable), tableDrop, c.getField(object, traitData)); err != nil {
			return "", err
		}
	case air.TypeAny:
		any := c.load(value, t)
		if err := c.dropBoxed(c.getField(any, anyType), anyDrop, c.getField(any, anyData)); err != nil {
			return "", err
		}
	case air.TypeList:
		elemT, err := l.nt(info.Elem)
		if err != nil {
			return "", err
		}
		list := c.load(value, t)
		err = c.countOwned(c.getField(list, listLen), func(i Temp) error {
			return c.dropAt(info.Elem, c.elemAddr(c.getField(list, listPtr), elemT, i))
		}, info.Elem)
		if err != nil {
			return "", err
		}
		c.rt("ard_free", c.getField(list, listPtr))
	case air.TypeMap:
		m := c.load(value, t)
		owned, err := c.anyOwns(info.Key, info.Value)
		if err != nil {
			return "", err
		}
		if owned {
			err := c.eachEntry(m, func(key, entry Temp) error {
				if err := c.dropAt(info.Key, key); err != nil {
					return err
				}
				return c.dropAt(info.Value, entry)
			})
			if err != nil {
				return "", err
			}
		}
		c.rt("ard_map_free", m)
	case air.TypeFixedArray:
		err := c.countOwned(c.constInt(l.i64, int64(info.Length)), func(i Temp) error {
			return c.dropAt(info.Elem, c.elemAddr(value, t.Elem, i))
		}, info.Elem)
		if err != nil {
			return "", err
		}
	case air.TypeStruct:
		for i, field := range info.Fields {
			if err := c.dropAt(field.Type, c.fieldAddr(value, t, i)); err != nil {
				return "", err
			}
		}
	case air.TypeTuple:
		for i, elem := range info.Elems {
			if err := c.dropAt(elem, c.fieldAddr(value, t, i)); err != nil {
				return "", err
			}
		}
	case air.TypeMaybe:
		if t.Box != nil {
			// The value is freed, and then the storage it was kept in.
			kept := c.load(c.rawFieldAddr(value, t, maybeValue), l.ptr)
			err := c.ifThen(c.load(c.fieldAddr(value, t, maybeSome), l.u8), func() error {
				return c.dropAt(info.Elem, kept)
			})
			if err != nil {
				return "", err
			}
			c.rt("ard_free", kept)
			break
		}
		err := c.ifThen(c.load(c.fieldAddr(value, t, maybeSome), l.u8), func() error {
			return c.dropAt(info.Elem, c.fieldAddr(value, t, maybeValue))
		})
		if err != nil {
			return "", err
		}
	case air.TypeResult:
		err := c.ifElse(c.load(c.fieldAddr(value, t, resultOk), l.u8),
			func() error { return c.dropAt(info.Value, c.fieldAddr(value, t, resultValue)) },
			func() error { return c.dropAt(info.Error, c.fieldAddr(value, t, resultError)) })
		if err != nil {
			return "", err
		}
	case air.TypeUnion:
		tag := c.load(c.fieldAddr(value, t, unionTag), l.u32)
		payloadT := t.Fields[unionPayload].Type
		payload := c.fieldAddr(value, t, unionPayload)
		for i, member := range info.Members {
			err := c.ifThen(c.cmp(CmpEq, tag, c.constInt(l.u32, int64(member.Tag))), func() error {
				return c.dropAt(member.Type, c.fieldAddr(payload, payloadT, i))
			})
			if err != nil {
				return "", err
			}
		}
	default:
		return "", fmt.Errorf("native: values of type %s cannot be freed", info.Name)
	}
	c.store(value, c.zero(t))
	c.emit(Instr{Op: OpReturn, A: NoTemp})
	return name, nil
}

// The fields of a closure's environment: what frees it, then its captures.
const (
	envDrop     = 0
	envCaptures = 1
)

// envDropFn returns the function `void drop(ptr env)` that frees the
// environment of a closure which owns what it captured, captures first. An
// environment that does not own its captures has no such function and is
// freed alone; the runtime's ard_env_free tells the two apart by envDrop.
func (l *lowerer) envDropFn(child *instance) (string, error) {
	if name, ok := l.envDropByFn[child]; ok {
		return name, nil
	}
	envT, err := l.envType(child)
	if err != nil {
		return "", err
	}
	name := l.symbol("ard_env_drop", child.sym)
	l.envDropByFn[child] = name
	c, f := l.derived(name, "frees the captures of "+child.fn.Name, 1, nil)
	env := f.Params[0]
	for i, capture := range child.fn.Captures {
		id, err := l.tt.subst(capture.Type, child.env)
		if err != nil {
			return "", err
		}
		field := c.fieldAddr(env, envT, envCaptures+i)
		switch capture.Mode {
		case air.CaptureSlot:
			// The closure took the binding's cell along with its value.
			cell := c.load(field, l.ptr)
			err = c.ifThen(c.cmp(CmpNe, cell, c.null()), func() error {
				if err := c.dropAt(id, cell); err != nil {
					return err
				}
				c.rt("ard_free", cell)
				return nil
			})
		case air.CaptureValue:
			err = c.dropAt(id, field)
		}
		if err != nil {
			return "", err
		}
	}
	c.rt("ard_free", env)
	c.emit(Instr{Op: OpReturn, A: NoTemp})
	return name, nil
}

// A trait value and a dynamically typed value each hold the address of a
// value whose type is not known where they are freed. Each carries a table
// whose first slot frees what it holds.

// dropBoxed calls the function in a table's slot on the value a trait value
// or dynamically typed value holds. A zeroed value has no table and holds
// nothing.
func (c *fnCtx) dropBoxed(table Temp, slot int, data Temp) error {
	return c.ifThen(c.cmp(CmpNe, table, c.null()), func() error {
		c.callPtr(c.tableSlot(table, slot), &Sig{Params: []*Type{c.l.ptr}}, data)
		return nil
	})
}

// boxDropFn returns the function `void drop(ptr data)` that frees a value
// of the type along with the storage it was put in.
func (l *lowerer) boxDropFn(id air.TypeID) (string, error) {
	if name, ok := l.boxDrops[id]; ok {
		return name, nil
	}
	info, err := l.tt.info(id)
	if err != nil {
		return "", err
	}
	name := l.symbol("ard_drop_boxed", info.Name)
	l.boxDrops[id] = name
	c, f := l.derived(name, "frees a "+info.Name+" and the storage holding it", 1, nil)
	if err := c.dropAt(id, f.Params[0]); err != nil {
		return "", err
	}
	c.rt("ard_free", f.Params[0])
	c.emit(Instr{Op: OpReturn, A: NoTemp})
	return name, nil
}

// dropNothingFn returns the function used where the value held belongs to
// something else, or where nothing is freed at all.
func (l *lowerer) dropNothingFn() string {
	if l.dropNothing == "" {
		l.dropNothing = "ard_drop_nothing"
		c, _ := l.derived(l.dropNothing, "frees nothing", 1, nil)
		c.emit(Instr{Op: OpReturn, A: NoTemp})
	}
	return l.dropNothing
}
