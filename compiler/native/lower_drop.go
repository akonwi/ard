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
// it. That is what lets a string be freed with its owner.
//
// A value that is made and never bound, such as a list built in an argument,
// is freed when the statement that made it is done.
//
// An element that is overwritten or deleted is freed where that happens.
//
// Not freed yet: closures and what they capture, trait and `Any` values, a
// value handed out by `try` or a conditional when nothing takes it, and
// anything in a function with deferred work.

// DropPlan says which bindings own their values in a program that frees
// values instead of collecting them.
type DropPlan struct {
	Functions map[*air.Function]*FunctionDrops
}

// FunctionDrops is the DropPlan of one function.
type FunctionDrops struct {
	// Owners holds the bindings that own the value they are bound to.
	Owners map[air.LocalID]bool
	// Copies holds the expressions whose value is copied as it is taken,
	// because its type copies implicitly.
	Copies map[*air.Expr]bool
	// Temporaries holds the expressions that make a value nothing takes. It
	// is freed when the statement that made it is done.
	Temporaries map[*air.Expr]bool
	// CaptureCopies maps the creation of a closure that outlives the call to
	// the captures, by position, that it takes a copy of.
	CaptureCopies map[*air.Expr]map[int]bool
	// Moves maps an expression to the bindings it gives up: the read of a
	// binding whose value is taken, or the creation of a closure that takes
	// what it captures.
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

// clearOwners gives every owning binding its starting value of zeroes.
func (c *fnCtx) clearOwners() {
	for i := range c.locals {
		if c.owns(air.LocalID(i)) {
			c.emit(Instr{Op: OpCopy, Dst: c.locals[i].temp, A: c.zero(c.typeOf(c.locals[i].temp))})
		}
	}
}

// dropLocal frees what an owning binding holds and leaves it holding zeroes.
// A boxed binding's cell is freed with it: by the time the binding is
// rebound or the function returns, nothing that borrowed the cell is left.
func (c *fnCtx) dropLocal(id air.LocalID) error {
	if !c.owns(id) {
		return nil
	}
	v := &c.locals[id]
	if !v.boxed {
		return c.dropAt(v.air, c.addrOf(v.temp))
	}
	if err := c.ifThen(c.cmp(CmpNe, v.temp, c.null()), func() error {
		if err := c.dropAt(v.air, v.temp); err != nil {
			return err
		}
		c.rt("ard_free", v.temp)
		return nil
	}); err != nil {
		return err
	}
	c.emit(Instr{Op: OpCopy, Dst: v.temp, A: c.null()})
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
		if err := c.dropAt(slot.air, c.addrOf(slot.temp)); err != nil {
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
}

// holdTemporary keeps v, the value of an expression nothing takes, to be
// freed when the current statement is done.
func (c *fnCtx) holdTemporary(e *air.Expr, v Temp) error {
	id, err := c.cty(e.Type)
	if err != nil {
		return err
	}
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

// releaseTemporaries frees the temporaries made since mark, the length of
// the pending list when the statement began.
func (c *fnCtx) releaseTemporaries(mark int) error {
	for _, slot := range c.pending[mark:] {
		if err := c.dropAt(slot.air, c.addrOf(slot.temp)); err != nil {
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
		if !c.owns(id) {
			continue
		}
		v := &c.locals[id]
		switch {
		case !v.boxed:
			c.emit(Instr{Op: OpCopy, Dst: v.temp, A: c.zero(v.typ)})
		case cells:
			c.emit(Instr{Op: OpCopy, Dst: v.temp, A: c.null()})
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
		c.rt("ard_str_free", c.load(value, t))
	case air.TypeList:
		elemT, err := l.nt(info.Elem)
		if err != nil {
			return "", err
		}
		list := c.load(value, t)
		err = c.countTo(c.getField(list, listLen), func(i Temp) error {
			return c.dropAt(info.Elem, c.elemAddr(c.getField(list, listPtr), elemT, i))
		})
		if err != nil {
			return "", err
		}
		c.rt("ard_free", c.getField(list, listPtr))
	case air.TypeMap:
		m := c.load(value, t)
		err := c.eachEntry(m, func(key, entry Temp) error {
			if err := c.dropAt(info.Key, key); err != nil {
				return err
			}
			return c.dropAt(info.Value, entry)
		})
		if err != nil {
			return "", err
		}
		c.rt("ard_map_free", m)
	case air.TypeFixedArray:
		err := c.countTo(c.constInt(l.i64, int64(info.Length)), func(i Temp) error {
			return c.dropAt(info.Elem, c.elemAddr(value, t.Elem, i))
		})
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
