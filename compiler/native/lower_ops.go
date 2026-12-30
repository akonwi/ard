package native

import (
	"fmt"
	"math"
	"strconv"

	"github.com/akonwi/ard/compiler/air"
)

// some wraps a value in a present Maybe of type t.
func (c *fnCtx) some(t *Type, value Temp) Temp {
	result := c.zero(t)
	c.setField(result, maybeSome, c.constInt(c.l.u8, 1))
	c.setField(result, maybeValue, value)
	return result
}

// lent wraps a value that something else keeps in a present Maybe of type
// t: an element read where the collection holds it, or the operand of a
// `Maybe::new` that only reads it. A Maybe that keeps its value in storage
// of its own, in a function that frees its values, refers to a copy made in
// this call instead. Nothing owns such a Maybe, so nothing would free
// storage made for it, and it is not used after the call it is made in.
func (c *fnCtx) lent(t *Type, value Temp) Temp {
	if t.Box == nil || c.drops == nil {
		return c.some(t, value)
	}
	result := c.zero(t)
	c.setField(result, maybeSome, c.constInt(c.l.u8, 1))
	c.emit(Instr{Op: OpSetField, Dst: result, A: c.addrOf(c.copyOf(value)), Index: maybeValue})
	return result
}

// unbox frees the storage a Maybe kept its value in, once the value has been
// read out of it and nothing holds the Maybe. A Maybe that holds its value
// in place has none.
func (c *fnCtx) unbox(maybe Temp) {
	if c.typeOf(maybe).Box != nil {
		c.rt("ard_free", c.rawGetField(maybe, maybeValue))
	}
}

// statusValue shapes the outcome of a mutating builtin as the type the
// checker gave the call: a count for Int, a success flag for Bool, or unit.
func (c *fnCtx) statusValue(id air.TypeID, count, flag Temp) (Temp, error) {
	t, err := c.ty(id)
	if err != nil {
		return NoTemp, err
	}
	if t == c.l.i64 && count != NoTemp {
		return count, nil
	}
	if t == c.l.u8 && flag != NoTemp {
		return flag, nil
	}
	return c.zero(t), nil
}

// elements returns the storage of a list, slice, or fixed array: the address
// of its first element, its length, and its element type.
func (c *fnCtx) elements(e *air.Expr) (ptr, length Temp, elemT *Type, err error) {
	elem, _, err := c.referent(e.Type)
	if err != nil {
		return NoTemp, NoTemp, nil, err
	}
	info, err := c.l.tt.info(elem)
	if err != nil {
		return NoTemp, NoTemp, nil, err
	}
	if elemT, err = c.l.nt(info.Elem); err != nil {
		return NoTemp, NoTemp, nil, err
	}
	switch info.Kind {
	case air.TypeList, air.TypeSlice:
		list, _, err := c.through(e)
		if err != nil {
			return NoTemp, NoTemp, nil, err
		}
		return c.getField(list, listPtr), c.getField(list, listLen), elemT, nil
	case air.TypeFixedArray:
		addr, _, err := c.pointerTo(e)
		if err != nil {
			return NoTemp, NoTemp, nil, err
		}
		return addr, c.constInt(c.l.i64, int64(info.Length)), elemT, nil
	}
	return NoTemp, NoTemp, nil, fmt.Errorf("native: %s is not a list", info.Name)
}

// heldType returns a type held by the collection e denotes or points at,
// chosen by pick from the collection's own type.
func (c *fnCtx) heldType(e *air.Expr, pick func(*air.TypeInfo) air.TypeID) (air.TypeID, error) {
	collection, _, err := c.referent(e.Type)
	if err != nil {
		return air.NoType, err
	}
	info, err := c.l.tt.info(collection)
	if err != nil {
		return air.NoType, err
	}
	return pick(info), nil
}

// dropReplaced frees the value at addr, which is about to be overwritten, in
// a program that frees its values.
func (c *fnCtx) dropReplaced(id air.TypeID, addr Temp) error {
	if c.l.drops == nil {
		return nil
	}
	return c.dropAt(id, addr)
}

func (c *fnCtx) inBounds(index, length Temp) Temp {
	// One unsigned comparison covers both a negative index and one past
	// the end.
	return c.cmp(CmpLt, c.conv(index, c.l.u64), c.conv(length, c.l.u64))
}

// optionalBound reads a Maybe<Int> slice bound, using fallback when absent.
func (c *fnCtx) optionalBound(e *air.Expr, fallback Temp) (Temp, error) {
	bound, err := c.expr(e)
	if err != nil {
		return NoTemp, err
	}
	return c.boundOr(bound, fallback)
}

// boundOr is an evaluated optional bound, or fallback when it is absent.
func (c *fnCtx) boundOr(bound Temp, fallback Temp) (Temp, error) {
	if c.typeOf(bound) == c.l.i64 {
		return bound, nil
	}
	result := c.copyOf(fallback)
	err := c.ifThen(c.getField(bound, maybeSome), func() error {
		return c.assign(result, c.getField(bound, maybeValue))
	})
	return result, err
}

// sliceBounds evaluates the bounds of a slice call and whether they are
// valid: 0 <= start <= end <= length.
func (c *fnCtx) sliceBounds(args []air.Expr, length Temp) (start, end, valid Temp, err error) {
	if len(args) != 2 {
		return NoTemp, NoTemp, NoTemp, fmt.Errorf("native: slice expects two bounds")
	}
	if start, err = c.optionalBound(&args[0], c.constInt(c.l.i64, 0)); err != nil {
		return
	}
	if end, err = c.optionalBound(&args[1], length); err != nil {
		return
	}
	valid = c.cmp(CmpGe, start, c.constInt(c.l.i64, 0))
	valid = c.bin(BinAnd, valid, c.cmp(CmpLe, start, end))
	valid = c.bin(BinAnd, valid, c.cmp(CmpLe, end, length))
	return
}

func (c *fnCtx) collectionExpr(e *air.Expr) (Temp, bool, error) {
	v, err := c.collection(e)
	if err == errNotHandled {
		return NoTemp, false, nil
	}
	return v, true, err
}

var errNotHandled = fmt.Errorf("not handled")

func (c *fnCtx) collection(e *air.Expr) (Temp, error) {
	switch e.Kind {
	// ---- strings ----
	case air.ExprStrConcat:
		p := e.Payload.(*air.BinaryExprPayload)
		left, err := c.expr(p.Left)
		if err != nil {
			return NoTemp, err
		}
		right, err := c.expr(p.Right)
		if err != nil {
			return NoTemp, err
		}
		return c.rt("ard_str_concat", left, right), nil
	case air.ExprToStr:
		v, err := c.expr(e.Target)
		if err != nil {
			return NoTemp, err
		}
		info, err := c.info(e.Target.Type)
		if err != nil {
			return NoTemp, err
		}
		return c.toStr(info, v)
	case air.ExprStrSize, air.ExprStrIsEmpty:
		s, _, err := c.through(e.Target)
		if err != nil {
			return NoTemp, err
		}
		if e.Kind == air.ExprStrSize {
			return c.getField(s, strLen), nil
		}
		return c.cmp(CmpEq, c.getField(s, strLen), c.constInt(c.l.i64, 0)), nil
	case air.ExprStrContains, air.ExprStrStartsWith, air.ExprStrEndsWith:
		s, _, err := c.through(e.Target)
		if err != nil {
			return NoTemp, err
		}
		arg, err := c.expr(&e.Args[0])
		if err != nil {
			return NoTemp, err
		}
		name := map[air.ExprKind]string{
			air.ExprStrContains:   "ard_str_contains",
			air.ExprStrStartsWith: "ard_str_starts_with",
			air.ExprStrEndsWith:   "ard_str_ends_with",
		}[e.Kind]
		return c.rt(name, s, arg), nil
	case air.ExprStrReplace, air.ExprStrReplaceAll:
		s, _, err := c.through(e.Target)
		if err != nil {
			return NoTemp, err
		}
		args, err := c.exprs(e.Args, nil)
		if err != nil {
			return NoTemp, err
		}
		limit := int64(1)
		if e.Kind == air.ExprStrReplaceAll {
			limit = -1
		}
		return c.rt("ard_str_replace", s, args[0], args[1], c.constInt(c.l.i64, limit)), nil
	case air.ExprStrTrim:
		s, _, err := c.through(e.Target)
		if err != nil {
			return NoTemp, err
		}
		return c.rt("ard_str_trim", s), nil
	case air.ExprStrBytes:
		s, _, err := c.through(e.Target)
		if err != nil {
			return NoTemp, err
		}
		return c.rt("ard_str_bytes", s), nil
	case air.ExprStrRunes:
		s, _, err := c.through(e.Target)
		if err != nil {
			return NoTemp, err
		}
		return c.rt("ard_str_runes", s), nil
	case air.ExprStrAt:
		s, _, err := c.through(e.Target)
		if err != nil {
			return NoTemp, err
		}
		index, err := c.expr(&e.Args[0])
		if err != nil {
			return NoTemp, err
		}
		t, err := c.ty(e.Type)
		if err != nil {
			return NoTemp, err
		}
		out := c.zero(t.Fields[maybeValue].Type)
		found := c.rt("ard_str_at", s, index, c.addrOf(out))
		result := c.zero(t)
		c.setField(result, maybeSome, found)
		c.setField(result, maybeValue, out)
		return result, nil
	case air.ExprStrSlice:
		s, _, err := c.through(e.Target)
		if err != nil {
			return NoTemp, err
		}
		start, end, valid, err := c.sliceBounds(e.Args, c.getField(s, strLen))
		if err != nil {
			return NoTemp, err
		}
		t, err := c.ty(e.Type)
		if err != nil {
			return NoTemp, err
		}
		result := c.zero(t)
		err = c.ifThen(valid, func() error {
			return c.assign(result, c.some(t, c.rt("ard_str_slice", s, start, end)))
		})
		return result, err

	// ---- lists ----
	case air.ExprMakeList:
		info, err := c.info(e.Type)
		if err != nil {
			return NoTemp, err
		}
		elemT, err := c.l.nt(info.Elem)
		if err != nil {
			return NoTemp, err
		}
		if items, ok := c.constants(elemT, len(e.Args), func(i int) *air.Expr { return &e.Args[i] }); ok {
			return c.rt("ard_list_from", items, c.constInt(c.l.i64, int64(len(e.Args))), c.sizeOf(elemT), c.leafOf(elemT)), nil
		}
		values, err := c.exprs(e.Args, nil)
		if err != nil {
			return NoTemp, err
		}
		n := c.constInt(c.l.i64, int64(len(values)))
		list := c.rt("ard_list_make", n, n, c.sizeOf(elemT), c.leafOf(elemT))
		if len(values) > 0 {
			base := c.getField(list, listPtr)
			for i, v := range values {
				if c.typeOf(v) != elemT {
					return NoTemp, fmt.Errorf("native: list element is %s, want %s", c.typeOf(v), elemT)
				}
				c.store(c.elemAddr(base, elemT, c.constInt(c.l.i64, int64(i))), v)
			}
		}
		return list, nil
	case air.ExprMakeListSized:
		info, err := c.info(e.Type)
		if err != nil {
			return NoTemp, err
		}
		elemT, err := c.l.nt(info.Elem)
		if err != nil {
			return NoTemp, err
		}
		if len(e.Args) < 1 || len(e.Args) > 2 {
			return NoTemp, fmt.Errorf("native: List::new expects a size and a capacity")
		}
		// Both are optional and are evaluated in the order they are written.
		// An absent size makes an empty list, and an absent capacity is the
		// size. A capacity below the size is refused, as Go refuses it.
		args, err := c.exprs(e.Args, e.ArgOrder())
		if err != nil {
			return NoTemp, err
		}
		n, err := c.boundOr(args[0], c.constInt(c.l.i64, 0))
		if err != nil {
			return NoTemp, err
		}
		if len(args) == 1 {
			return c.rt("ard_list_make", n, n, c.sizeOf(elemT), c.leafOf(elemT)), nil
		}
		capacity, err := c.boundOr(args[1], n)
		if err != nil {
			return NoTemp, err
		}
		return c.rt("ard_list_make_cap", n, capacity, c.sizeOf(elemT), c.leafOf(elemT)), nil
	case air.ExprMakeFixedArray:
		t, err := c.ty(e.Type)
		if err != nil {
			return NoTemp, err
		}
		values, err := c.exprs(e.Args, nil)
		if err != nil {
			return NoTemp, err
		}
		result := c.zero(t)
		base := c.addrOf(result)
		for i, v := range values {
			c.store(c.elemAddr(base, t.Elem, c.constInt(c.l.i64, int64(i))), v)
		}
		return result, nil
	case air.ExprListSize, air.ExprListIsEmpty:
		_, length, _, err := c.elements(e.Target)
		if err != nil {
			return NoTemp, err
		}
		if e.Kind == air.ExprListSize {
			return length, nil
		}
		return c.cmp(CmpEq, length, c.constInt(c.l.i64, 0)), nil
	case air.ExprListAt:
		ptr, length, elemT, err := c.elements(e.Target)
		if err != nil {
			return NoTemp, err
		}
		index, err := c.expr(&e.Args[0])
		if err != nil {
			return NoTemp, err
		}
		if err := c.ifThen(c.not(c.inBounds(index, length)), func() error {
			c.rt("ard_index_panic", index, length)
			return nil
		}); err != nil {
			return NoTemp, err
		}
		return c.load(c.elemAddr(ptr, elemT, index), elemT), nil
	case air.ExprListAtChecked:
		ptr, length, elemT, err := c.elements(e.Target)
		if err != nil {
			return NoTemp, err
		}
		index, err := c.expr(&e.Args[0])
		if err != nil {
			return NoTemp, err
		}
		t, err := c.ty(e.Type)
		if err != nil {
			return NoTemp, err
		}
		result := c.zero(t)
		err = c.ifThen(c.inBounds(index, length), func() error {
			return c.assign(result, c.lent(t, c.load(c.elemAddr(ptr, elemT, index), elemT)))
		})
		return result, err
	case air.ExprListSet:
		ptr, length, elemT, err := c.elements(e.Target)
		if err != nil {
			return NoTemp, err
		}
		args, err := c.exprs(e.Args, nil)
		if err != nil {
			return NoTemp, err
		}
		ok := c.inBounds(args[0], length)
		elem, err := c.heldType(e.Target, func(info *air.TypeInfo) air.TypeID { return info.Elem })
		if err != nil {
			return NoTemp, err
		}
		if err := c.ifElse(ok, func() error {
			slot := c.elemAddr(ptr, elemT, args[0])
			if err := c.dropReplaced(elem, slot); err != nil {
				return err
			}
			c.store(slot, args[1])
			return nil
		}, func() error {
			// The new element was given to the list, which has no place for
			// it.
			return c.dropReplaced(elem, c.addrOf(c.copyOf(args[1])))
		}); err != nil {
			return NoTemp, err
		}
		return c.statusValue(e.Type, NoTemp, ok)
	case air.ExprListStore:
		// An array is written where it is held: elements gives the address
		// of the place for one.
		ptr, length, elemT, err := c.elements(e.Target)
		if err != nil {
			return NoTemp, err
		}
		args, err := c.exprs(e.Args, nil)
		if err != nil {
			return NoTemp, err
		}
		if err := c.ifThen(c.not(c.inBounds(args[0], length)), func() error {
			c.rt("ard_index_panic", args[0], length)
			return nil
		}); err != nil {
			return NoTemp, err
		}
		elem, err := c.heldType(e.Target, func(info *air.TypeInfo) air.TypeID { return info.Elem })
		if err != nil {
			return NoTemp, err
		}
		slot := c.elemAddr(ptr, elemT, args[0])
		if err := c.dropReplaced(elem, slot); err != nil {
			return NoTemp, err
		}
		c.store(slot, args[1])
		return c.zeroOf(e.Type)
	case air.ExprListPush, air.ExprListPrepend:
		addr, info, err := c.pointerTo(e.Target)
		if err != nil {
			return NoTemp, err
		}
		if info.Kind != air.TypeList {
			return NoTemp, fmt.Errorf("native: cannot grow %s", info.Name)
		}
		elemT, err := c.l.nt(info.Elem)
		if err != nil {
			return NoTemp, err
		}
		value, err := c.expr(&e.Args[0])
		if err != nil {
			return NoTemp, err
		}
		if c.typeOf(value) != elemT {
			return NoTemp, fmt.Errorf("native: list element is %s, want %s", c.typeOf(value), elemT)
		}
		lenAddr := c.fieldAddr(addr, c.l.listT, listLen)
		if e.Kind == air.ExprListPrepend {
			c.rt("ard_list_prepend", addr, c.addrOf(c.copyOf(value)), c.sizeOf(elemT), c.leafOf(elemT))
			return c.statusValue(e.Type, c.load(lenAddr, c.l.i64), NoTemp)
		}
		// A push is written out where it happens: the element is stored
		// straight into the room the list has, as its own type, and the
		// runtime is called only when the list is full. The list is looked
		// at after the element is worked out, which may itself change it.
		kept := c.copyOf(value)
		n := c.load(lenAddr, c.l.i64)
		full := c.cmp(CmpEq, n, c.load(c.fieldAddr(addr, c.l.listT, listCap), c.l.i64))
		if err := c.ifThen(full, func() error {
			c.rt("ard_list_grow", addr, c.sizeOf(elemT), c.leafOf(elemT))
			return nil
		}); err != nil {
			return NoTemp, err
		}
		storage := c.load(c.fieldAddr(addr, c.l.listT, listPtr), c.l.ptr)
		c.store(c.elemAddr(storage, elemT, n), kept)
		size := c.bin(BinAdd, n, c.constInt(c.l.i64, 1))
		c.store(lenAddr, size)
		return c.statusValue(e.Type, size, NoTemp)
	case air.ExprListPop:
		addr, info, err := c.pointerTo(e.Target)
		if err != nil {
			return NoTemp, err
		}
		if info.Kind != air.TypeList {
			return NoTemp, fmt.Errorf("native: cannot take from %s", info.Name)
		}
		elemT, err := c.l.nt(info.Elem)
		if err != nil {
			return NoTemp, err
		}
		// Nothing, unless the list holds something: then its last item, which
		// is the caller's from here on. The place it had is left empty so
		// that the list no longer refers to it.
		maybeT, err := c.ty(e.Type)
		if err != nil {
			return NoTemp, err
		}
		result := c.zero(maybeT)
		lenAddr := c.fieldAddr(addr, c.l.listT, listLen)
		n := c.load(lenAddr, c.l.i64)
		err = c.ifThen(c.cmp(CmpGt, n, c.constInt(c.l.i64, 0)), func() error {
			last := c.bin(BinSub, n, c.constInt(c.l.i64, 1))
			slot := c.elemAddr(c.load(c.fieldAddr(addr, c.l.listT, listPtr), c.l.ptr), elemT, last)
			c.setField(result, maybeSome, c.constInt(c.l.u8, 1))
			c.setField(result, maybeValue, c.load(slot, elemT))
			c.store(slot, c.zero(elemT))
			c.store(lenAddr, last)
			return nil
		})
		return result, err
	case air.ExprListWrite:
		addr, info, err := c.pointerTo(e.Target)
		if err != nil {
			return NoTemp, err
		}
		if info.Kind != air.TypeList {
			return NoTemp, fmt.Errorf("native: cannot write text into %s", info.Name)
		}
		text, err := c.expr(&e.Args[0])
		if err != nil {
			return NoTemp, err
		}
		c.rt("ard_list_write", addr, text)
		return c.zeroOf(e.Type)
	case air.ExprListReserve:
		addr, info, err := c.pointerTo(e.Target)
		if err != nil {
			return NoTemp, err
		}
		if info.Kind != air.TypeList {
			return NoTemp, fmt.Errorf("native: cannot make room in %s", info.Name)
		}
		elemT, err := c.l.nt(info.Elem)
		if err != nil {
			return NoTemp, err
		}
		count, err := c.expr(&e.Args[0])
		if err != nil {
			return NoTemp, err
		}
		c.rt("ard_list_reserve", addr, count, c.sizeOf(elemT), c.leafOf(elemT))
		return c.zeroOf(e.Type)
	case air.ExprListAppend:
		addr, info, err := c.pointerTo(e.Target)
		if err != nil {
			return NoTemp, err
		}
		if info.Kind != air.TypeList {
			return NoTemp, fmt.Errorf("native: cannot append to %s", info.Name)
		}
		elemT, err := c.l.nt(info.Elem)
		if err != nil {
			return NoTemp, err
		}
		args, err := c.exprs(e.Args, e.ArgOrder())
		if err != nil {
			return NoTemp, err
		}
		items := args[0]
		// A bound that is not given is the start or the end of the other
		// list. The runtime brings any bound in to that list.
		bound := func(given Temp, otherwise int64) Temp {
			out := c.copyOf(c.constInt(c.l.i64, otherwise))
			_ = c.ifThen(c.getField(given, maybeSome), func() error {
				return c.assign(out, c.getField(given, maybeValue))
			})
			return out
		}
		start := bound(args[1], 0)
		end := bound(args[2], math.MaxInt64)
		lenAddr := c.fieldAddr(addr, c.l.listT, listLen)
		before := c.load(lenAddr, c.l.i64)
		c.rt("ard_list_append", addr, items, start, end, c.sizeOf(elemT), c.leafOf(elemT))
		size := c.load(lenAddr, c.l.i64)
		if c.drops != nil {
			// The other list keeps its items, so the ones added are copies.
			err := c.countOwned(c.bin(BinSub, size, before), func(i Temp) error {
				storage := c.load(c.fieldAddr(addr, c.l.listT, listPtr), c.l.ptr)
				return c.copyAt(info.Elem, c.elemAddr(storage, elemT, c.bin(BinAdd, before, i)))
			}, info.Elem)
			if err != nil {
				return NoTemp, err
			}
		}
		return c.statusValue(e.Type, size, NoTemp)
	case air.ExprListSwap:
		list, info, err := c.through(e.Target)
		if err != nil {
			return NoTemp, err
		}
		if info.Kind != air.TypeList && info.Kind != air.TypeSlice {
			return NoTemp, fmt.Errorf("native: swap on %s is not supported yet", info.Name)
		}
		elemT, err := c.l.nt(info.Elem)
		if err != nil {
			return NoTemp, err
		}
		args, err := c.exprs(e.Args, nil)
		if err != nil {
			return NoTemp, err
		}
		c.rt("ard_list_swap", list, args[0], args[1], c.sizeOf(elemT))
		return c.zeroOf(e.Type)
	case air.ExprListTruncate:
		addr, info, err := c.pointerTo(e.Target)
		if err != nil {
			return NoTemp, err
		}
		if info.Kind != air.TypeList {
			return NoTemp, fmt.Errorf("native: cannot truncate %s", info.Name)
		}
		elemT, err := c.l.nt(info.Elem)
		if err != nil {
			return NoTemp, err
		}
		to, err := c.expr(&e.Args[0])
		if err != nil {
			return NoTemp, err
		}
		if c.drops != nil {
			// A program that frees its values frees each item past the new
			// size before the list forgets it. The size is brought in to the
			// list as the runtime brings it in.
			lenAddr := c.fieldAddr(addr, c.l.listT, listLen)
			n := c.load(lenAddr, c.l.i64)
			from := c.copyOf(to)
			if err := c.ifThen(c.cmp(CmpLt, from, c.constInt(c.l.i64, 0)), func() error {
				return c.assign(from, c.constInt(c.l.i64, 0))
			}); err != nil {
				return NoTemp, err
			}
			err := c.ifThen(c.cmp(CmpLt, from, n), func() error {
				return c.countOwned(c.bin(BinSub, n, from), func(i Temp) error {
					storage := c.load(c.fieldAddr(addr, c.l.listT, listPtr), c.l.ptr)
					return c.dropAt(info.Elem, c.elemAddr(storage, elemT, c.bin(BinAdd, from, i)))
				}, info.Elem)
			})
			if err != nil {
				return NoTemp, err
			}
		}
		c.rt("ard_list_truncate", addr, to, c.sizeOf(elemT), c.leafOf(elemT))
		return c.zeroOf(e.Type)
	case air.ExprListSort:
		list, info, err := c.through(e.Target)
		if err != nil {
			return NoTemp, err
		}
		if info.Kind != air.TypeList && info.Kind != air.TypeSlice {
			return NoTemp, fmt.Errorf("native: sort on %s is not supported yet", info.Name)
		}
		elemT, err := c.l.nt(info.Elem)
		if err != nil {
			return NoTemp, err
		}
		less, err := c.expr(&e.Args[0])
		if err != nil {
			return NoTemp, err
		}
		adapter, err := c.l.sortAdapter(info.Elem, elemT)
		if err != nil {
			return NoTemp, err
		}
		c.rt("ard_list_sort", list, c.sizeOf(elemT), c.leafOf(elemT), c.funcAddr(adapter), c.addrOf(c.copyOf(less)))
		return c.zeroOf(e.Type)
	case air.ExprListSlice:
		ptr, length, elemT, err := c.elements(e.Target)
		if err != nil {
			return NoTemp, err
		}
		start, end, valid, err := c.sliceBounds(e.Args, length)
		if err != nil {
			return NoTemp, err
		}
		t, err := c.ty(e.Type)
		if err != nil {
			return NoTemp, err
		}
		result := c.zero(t)
		err = c.ifThen(valid, func() error {
			view := c.zero(c.l.listT)
			size := c.bin(BinSub, end, start)
			c.setField(view, listPtr, c.elemAddr(ptr, elemT, start))
			c.setField(view, listLen, size)
			// A slice is a fixed-length view (ADR 0058): no spare capacity.
			c.setField(view, listCap, size)
			return c.assign(result, c.some(t, view))
		})
		return result, err
	case air.ExprCopy:
		v, err := c.expr(e.Target)
		if err != nil {
			return NoTemp, err
		}
		id, err := c.cty(e.Type)
		if err != nil {
			return NoTemp, err
		}
		return c.deepCopy(id, v)
	case air.ExprListToList:
		ptr, length, elemT, err := c.elements(e.Target)
		if err != nil {
			return NoTemp, err
		}
		view := c.zero(c.l.listT)
		c.setField(view, listPtr, ptr)
		c.setField(view, listLen, length)
		c.setField(view, listCap, length)
		list := c.rt("ard_list_copy", view, c.sizeOf(elemT), c.leafOf(elemT))
		return list, c.ownElements(e.Type, list)

	// ---- maps ----
	case air.ExprMakeMap:
		info, err := c.info(e.Type)
		if err != nil {
			return NoTemp, err
		}
		p, _ := e.Payload.(*air.AggregateExprPayload)
		if p == nil {
			return c.newMap(info)
		}
		ranges, err := c.constantRanges(info, p)
		if err != nil {
			return NoTemp, err
		}
		tabled := map[int]bool{}
		for _, r := range ranges {
			for i := r[0]; i < r[1]; i++ {
				tabled[i] = true
			}
		}
		// The entries are made before the map, so that one that leaves
		// the function part way through, as a `try` does, leaves no map
		// behind with the entries made before it.
		keys := make([]Temp, len(p.Entries))
		values := make([]Temp, len(p.Entries))
		for i := range p.Entries {
			if tabled[i] {
				continue
			}
			if keys[i], err = c.expr(&p.Entries[i].Key); err != nil {
				return NoTemp, err
			}
			if values[i], err = c.expr(&p.Entries[i].Value); err != nil {
				return NoTemp, err
			}
		}
		m, err := c.newMap(info)
		if err != nil {
			return NoTemp, err
		}
		if err := c.setConstantRanges(m, info, p, ranges); err != nil {
			return NoTemp, err
		}
		// Entries are set in the order they are written, so that a key
		// written twice ends with the later value.
		for i := range p.Entries {
			if tabled[i] {
				continue
			}
			c.rt("ard_map_set", m, c.addrOf(c.copyOf(keys[i])), c.addrOf(c.copyOf(values[i])))
		}
		return m, nil
	case air.ExprMapSize:
		m, _, err := c.through(e.Target)
		if err != nil {
			return NoTemp, err
		}
		return c.rt("ard_map_len", m), nil
	case air.ExprMapGet, air.ExprMapHas:
		m, info, err := c.through(e.Target)
		if err != nil {
			return NoTemp, err
		}
		key, err := c.expr(&e.Args[0])
		if err != nil {
			return NoTemp, err
		}
		slot := c.rt("ard_map_get", m, c.addrOf(c.copyOf(key)))
		found := c.cmp(CmpNe, slot, c.null())
		if e.Kind == air.ExprMapHas {
			return found, nil
		}
		valueT, err := c.l.nt(info.Value)
		if err != nil {
			return NoTemp, err
		}
		t, err := c.ty(e.Type)
		if err != nil {
			return NoTemp, err
		}
		result := c.zero(t)
		err = c.ifThen(found, func() error {
			return c.assign(result, c.lent(t, c.load(slot, valueT)))
		})
		return result, err
	case air.ExprMapSet:
		m, info, err := c.through(e.Target)
		if err != nil {
			return NoTemp, err
		}
		args, err := c.exprs(e.Args, nil)
		if err != nil {
			return NoTemp, err
		}
		key, value := c.addrOf(c.copyOf(args[0])), c.addrOf(c.copyOf(args[1]))
		if c.l.drops == nil {
			c.rt("ard_map_set", m, key, value)
			return c.statusValue(e.Type, NoTemp, c.constInt(c.l.u8, 1))
		}
		// An entry that is already there keeps its key and takes the new
		// value, so the value it held and the key it was offered are freed.
		held := c.rt("ard_map_get", m, key)
		replaces := c.cmp(CmpNe, held, c.null())
		if err := c.ifThen(replaces, func() error { return c.dropAt(info.Value, held) }); err != nil {
			return NoTemp, err
		}
		c.rt("ard_map_set", m, key, value)
		if err := c.ifThen(replaces, func() error { return c.dropAt(info.Key, key) }); err != nil {
			return NoTemp, err
		}
		return c.statusValue(e.Type, NoTemp, c.constInt(c.l.u8, 1))
	case air.ExprMapDelete:
		m, info, err := c.through(e.Target)
		if err != nil {
			return NoTemp, err
		}
		key, err := c.expr(&e.Args[0])
		if err != nil {
			return NoTemp, err
		}
		keyAddr := c.addrOf(c.copyOf(key))
		if c.l.drops == nil {
			return c.statusValue(e.Type, NoTemp, c.rt("ard_map_delete", m, keyAddr))
		}
		// The entry's key and value are taken out before the entry is
		// cleared, and freed once it is gone.
		keyT, err := c.l.nt(info.Key)
		if err != nil {
			return NoTemp, err
		}
		valueT, err := c.l.nt(info.Value)
		if err != nil {
			return NoTemp, err
		}
		heldKey, heldValue := c.zero(keyT), c.zero(valueT)
		slot := c.rt("ard_map_key", m, keyAddr)
		if err := c.ifThen(c.cmp(CmpNe, slot, c.null()), func() error {
			if err := c.assign(heldKey, c.load(slot, keyT)); err != nil {
				return err
			}
			return c.assign(heldValue, c.load(c.rt("ard_map_get", m, keyAddr), valueT))
		}); err != nil {
			return NoTemp, err
		}
		deleted := c.rt("ard_map_delete", m, keyAddr)
		if err := c.dropAt(info.Key, c.addrOf(heldKey)); err != nil {
			return NoTemp, err
		}
		if err := c.dropAt(info.Value, c.addrOf(heldValue)); err != nil {
			return NoTemp, err
		}
		return c.statusValue(e.Type, NoTemp, deleted)
	case air.ExprMapKeys:
		m, info, err := c.through(e.Target)
		if err != nil {
			return NoTemp, err
		}
		keyT, err := c.l.nt(info.Key)
		if err != nil {
			return NoTemp, err
		}
		keys := c.rt("ard_list_make", c.constInt(c.l.i64, 0), c.rt("ard_map_len", m), c.sizeOf(keyT), c.leafOf(keyT))
		err = c.eachEntry(m, func(key, _ Temp) error {
			c.rt("ard_list_push", c.addrOf(keys), key, c.sizeOf(keyT), c.leafOf(keyT))
			return nil
		})
		if err != nil {
			return NoTemp, err
		}
		return keys, c.ownElements(e.Type, keys)
	}
	return NoTemp, errNotHandled
}

func (c *fnCtx) newMap(info *air.TypeInfo) (Temp, error) {
	if info.Kind != air.TypeMap {
		return NoTemp, fmt.Errorf("native: %s is not a map", info.Name)
	}
	keyT, err := c.l.nt(info.Key)
	if err != nil {
		return NoTemp, err
	}
	valueT, err := c.l.nt(info.Value)
	if err != nil {
		return NoTemp, err
	}
	hash, err := c.l.hashFn(info.Key)
	if err != nil {
		return NoTemp, err
	}
	eq, err := c.l.eqFn(info.Key)
	if err != nil {
		return NoTemp, err
	}
	return c.rt("ard_map_new", c.sizeOf(keyT), c.sizeOf(valueT), c.leafOf(keyT, valueT), c.funcAddr(hash), c.funcAddr(eq)), nil
}

// tableThreshold is the number of items from which a list or map of
// constants is kept as data. Below it the code that stores each item is as
// small as the call that would copy them.
const tableThreshold = 8

// constants returns the address of a table holding count items, each a
// number or a string written in the program, or false if there are too few
// to be worth one or any of them has to be worked out.
func (c *fnCtx) constants(elemT *Type, count int, item func(int) *air.Expr) (Temp, bool) {
	if count < tableThreshold {
		return NoTemp, false
	}
	t := c.tableOf(elemT, count, item)
	if t == nil {
		return NoTemp, false
	}
	return c.tableAddr(t), true
}

// tableAddr puts a table in the program and returns its address.
func (c *fnCtx) tableAddr(t *Table) Temp {
	t.Name = fmt.Sprintf("ard_table_%d", len(c.l.out.Tables))
	t.Func = c.f.Name
	c.l.out.Tables = append(c.l.out.Tables, t)
	dst := c.temp(c.l.ptr)
	c.emit(Instr{Op: OpGlobalAddr, Dst: dst, Sym: t.Name})
	return dst
}

// tableOf gathers count constant items, or returns nil if one of them is
// not a constant.
func (c *fnCtx) tableOf(elemT *Type, count int, item func(int) *air.Expr) *Table {
	t := &Table{Elem: elemT}
	for i := range count {
		e := item(i)
		switch {
		case e.Kind == air.ExprConstStr && elemT == c.l.strT:
			t.Strs = append(t.Strs, e.Payload.(*air.TextExprPayload).Value)
		case e.Kind == air.ExprConstInt && elemT.IsInt():
			text := e.Payload.(*air.TextExprPayload).Value
			if v, err := strconv.ParseInt(text, 0, 64); err == nil {
				t.Ints = append(t.Ints, v)
			} else if v, err := strconv.ParseUint(text, 0, 64); err == nil {
				t.Ints = append(t.Ints, int64(v))
			} else {
				return nil
			}
		case e.Kind == air.ExprConstBool && elemT == c.l.u8:
			v := int64(0)
			if e.Payload.(*air.BoolExprPayload).Value {
				v = 1
			}
			t.Ints = append(t.Ints, v)
		case e.Kind == air.ExprEnumVariant && elemT == c.l.i64:
			t.Ints = append(t.Ints, int64(e.Payload.(*air.EnumExprPayload).Discriminant))
		case e.Kind == air.ExprConstFloat && elemT.IsFloat():
			v, err := strconv.ParseFloat(e.Payload.(*air.TextExprPayload).Value, 64)
			if err != nil || math.IsNaN(v) || math.IsInf(v, 0) {
				return nil
			}
			t.Floats = append(t.Floats, v)
		default:
			return nil
		}
	}
	return t
}

// constantRanges returns the runs of a map literal's entries, each at least
// tableThreshold long, whose keys and values are all constants. Each is
// set from a table in the program's data; see setConstantRanges.
func (c *fnCtx) constantRanges(info *air.TypeInfo, p *air.AggregateExprPayload) ([][2]int, error) {
	if len(p.Entries) < tableThreshold {
		return nil, nil
	}
	keyT, err := c.l.nt(info.Key)
	if err != nil {
		return nil, err
	}
	valueT, err := c.l.nt(info.Value)
	if err != nil {
		return nil, err
	}
	constant := func(t *Type, e *air.Expr) bool {
		// A table of one is the test of whether the item can be in one.
		return c.tableOf(t, 1, func(int) *air.Expr { return e }) != nil
	}
	var ranges [][2]int
	for start := 0; start < len(p.Entries); {
		end := start
		for end < len(p.Entries) && constant(keyT, &p.Entries[end].Key) && constant(valueT, &p.Entries[end].Value) {
			end++
		}
		if end-start >= tableThreshold {
			ranges = append(ranges, [2]int{start, end})
		}
		start = max(end, start+1)
	}
	return ranges, nil
}

// setConstantRanges sets the entries of each range constantRanges found in
// the map m, from tables in the program's data.
func (c *fnCtx) setConstantRanges(m Temp, info *air.TypeInfo, p *air.AggregateExprPayload, ranges [][2]int) error {
	keyT, err := c.l.nt(info.Key)
	if err != nil {
		return err
	}
	valueT, err := c.l.nt(info.Value)
	if err != nil {
		return err
	}
	for _, r := range ranges {
		start, count := r[0], r[1]-r[0]
		keys := c.tableOf(keyT, count, func(i int) *air.Expr { return &p.Entries[start+i].Key })
		values := c.tableOf(valueT, count, func(i int) *air.Expr { return &p.Entries[start+i].Value })
		c.rt("ard_map_set_all", m, c.tableAddr(keys), c.tableAddr(values), c.constInt(c.l.i64, int64(count)))
	}
	return nil
}

// takeItem binds a `for own` loop's variable to the item at its place in
// the list the loop took. The place is left empty, so that the list does
// not free the item with what is left of it: the binding owns it now. The
// loop's condition has already checked the place is in the list.
func (c *fnCtx) takeItem(st *air.Stmt) error {
	ptr, _, elemT, err := c.elements(st.Value.Target)
	if err != nil {
		return err
	}
	index, err := c.expr(&st.Value.Args[0])
	if err != nil {
		return err
	}
	slot := c.elemAddr(ptr, elemT, index)
	item := c.load(slot, elemT)
	c.store(slot, c.zero(elemT))
	return c.bindLocal(st.Local, item)
}

// eachEntry runs body for every map entry in insertion order, passing the
// addresses of the entry's key and value.
func (c *fnCtx) eachEntry(m Temp, body func(key, value Temp) error) error {
	cursor := c.constInt(c.l.i64, 0)
	key := c.null()
	value := c.null()
	return c.loop(func() error {
		more := c.rt("ard_map_next", m, c.addrOf(cursor), c.addrOf(key), c.addrOf(value))
		if err := c.ifThen(c.not(more), func() error {
			c.emit(Instr{Op: OpBreak})
			return nil
		}); err != nil {
			return err
		}
		return body(key, value)
	})
}

func (c *fnCtx) forMap(st *air.Stmt) error {
	m, info, err := c.through(st.Target)
	if err != nil {
		return err
	}
	if info.Kind != air.TypeMap {
		return fmt.Errorf("native: for-in over %s is not supported", info.Name)
	}
	keyT, err := c.l.nt(info.Key)
	if err != nil {
		return err
	}
	valueT, err := c.l.nt(info.Value)
	if err != nil {
		return err
	}
	// A loop that takes its entries leaves each place in the map empty, so
	// that the map does not free the key and value with what is left of it.
	takes := st.Take && c.l.drops != nil
	return c.eachEntry(m, func(key, value Temp) error {
		if st.Local >= 0 {
			if err := c.bindLocal(st.Local, c.load(key, keyT)); err != nil {
				return err
			}
		}
		if st.ValueLocal >= 0 {
			if err := c.bindLocal(st.ValueLocal, c.load(value, valueT)); err != nil {
				return err
			}
		}
		if takes {
			c.store(key, c.zero(keyT))
			c.store(value, c.zero(valueT))
		}
		_, _, err := c.block(&st.Body)
		return err
	})
}

// sortAdapter bridges the runtime's comparison callback, which passes element
// addresses, to an Ard `fn(a, b) Bool` closure.
func (l *lowerer) sortAdapter(elem air.TypeID, elemT *Type) (string, error) {
	if name, ok := l.sortThunks[elem]; ok {
		return name, nil
	}
	name := l.symbol("ard_sort_less", elemT.String())
	l.sortThunks[elem] = name
	f := &Func{Name: name, Sig: Sig{Params: []*Type{l.ptr, l.ptr, l.ptr}, Ret: l.u8}, Comment: "sort comparison adapter"}
	c := newFnCtx(l, &instance{fn: &air.Function{}}, f)
	for _, t := range f.Sig.Params {
		f.Params = append(f.Params, c.temp(t))
	}
	closure := c.load(f.Params[0], l.closureT)
	sig := &Sig{Params: []*Type{l.ptr, elemT, elemT}, Ret: l.u8}
	result, err := c.invoke(closure, sig, []Temp{c.load(f.Params[1], elemT), c.load(f.Params[2], elemT)})
	if err != nil {
		return "", err
	}
	c.emit(Instr{Op: OpReturn, A: result})
	l.out.Funcs = append(l.out.Funcs, f)
	return name, nil
}

// toStr converts a primitive to its Ard string form.
func (c *fnCtx) toStr(info *air.TypeInfo, v Temp) (Temp, error) {
	t := c.typeOf(v)
	switch info.Kind {
	case air.TypeStr:
		if c.l.drops != nil {
			// Every other case makes a new string, and the caller treats
			// the result as one.
			return c.rt("ard_str_dup", v), nil
		}
		return v, nil
	case air.TypeFloat64:
		// The fewest digits that read back as the same number.
		return c.rt("ard_str_from_float_short", v), nil
	case air.TypeBool:
		return c.rt("ard_str_from_bool", v), nil
	case air.TypeRune:
		return c.rt("ard_str_from_rune", v), nil
	case air.TypeInt, air.TypeByte, air.TypeScalar, air.TypeEnum:
		switch {
		case t == c.l.f32:
			return c.rt(floatShow(t), c.conv(v, c.l.f64)), nil
		case t.IsInt() && t.IsSigned():
			return c.rt("ard_str_from_int", c.conv(v, c.l.i64)), nil
		case t.IsInt():
			return c.rt("ard_str_from_uint", c.conv(v, c.l.u64)), nil
		}
	}
	return NoTemp, fmt.Errorf("native: to_str of %s is not supported", info.Name)
}

// ---- Maybe and Result ----

func (c *fnCtx) optionalExpr(e *air.Expr) (Temp, bool, error) {
	v, err := c.optional(e)
	if err == errNotHandled {
		return NoTemp, false, nil
	}
	return v, true, err
}

func (c *fnCtx) optional(e *air.Expr) (Temp, error) {
	switch e.Kind {
	case air.ExprMakeMaybeSome:
		t, err := c.ty(e.Type)
		if err != nil {
			return NoTemp, err
		}
		value, err := c.expr(e.Target)
		if err != nil {
			return NoTemp, err
		}
		if c.drops != nil && !c.drops.Owning[e] {
			return c.lent(t, value), nil
		}
		return c.some(t, value), nil
	case air.ExprMakeMaybeNone, air.ExprMakeMaybeNew:
		return c.zeroOf(e.Type)
	case air.ExprMaybeIsSome, air.ExprMaybeIsNone, air.ExprResultIsOk, air.ExprResultIsErr:
		subject, _, err := c.through(e.Target)
		if err != nil {
			return NoTemp, err
		}
		present := c.getField(subject, 0)
		if e.Kind == air.ExprMaybeIsNone || e.Kind == air.ExprResultIsErr {
			return c.not(present), nil
		}
		return present, nil
	case air.ExprMaybeExpect, air.ExprMaybeOr, air.ExprResultExpect, air.ExprResultOr, air.ExprResultExpectErr:
		subject, info, err := c.through(e.Target)
		if err != nil {
			return NoTemp, err
		}
		// A Maybe and a Result both say first whether the value is there.
		// `expect_err` wants the other side of a Result: its error.
		wanted, there := 1, c.getField(subject, 0)
		if e.Kind == air.ExprResultExpectErr {
			wanted, there = resultError, c.not(there)
		}
		result := c.copyOf(c.getField(subject, wanted))
		expect := e.Kind != air.ExprMaybeOr && e.Kind != air.ExprResultOr
		// The fallback or message is evaluated only when the value is
		// absent (ADR 0079).
		// What the value was kept in goes once the value is out of it. With
		// no value that is before the fallback is worked out, which may
		// leave the function: `next().or(try other)`.
		unwrapped := c.drops != nil && c.drops.Unwrapped[e]
		err = c.ifElse(c.not(there), func() error {
			if unwrapped {
				c.unbox(subject)
				if e.Kind == air.ExprResultOr {
					// The Result was taken for its value and has an error
					// instead, which nothing else is left to free.
					left := c.copyOf(subject)
					if err := c.dropAt(info.Error, c.fieldAddr(c.addrOf(left), c.typeOf(left), resultError)); err != nil {
						return err
					}
				}
			}
			fallback, err := c.expr(&e.Args[0])
			if err != nil {
				return err
			}
			if expect {
				c.rt("ard_panic", fallback)
				return nil
			}
			return c.assign(result, fallback)
		}, func() error {
			if unwrapped {
				c.unbox(subject)
			}
			return nil
		})
		return result, err
	case air.ExprMaybeMap, air.ExprMaybeAndThen, air.ExprResultMap, air.ExprResultAndThen, air.ExprResultMapErr:
		return c.adapt(e)
	case air.ExprMaybeSet, air.ExprMaybeClear:
		addr, _, err := c.pointerTo(e.Target)
		if err != nil {
			return NoTemp, err
		}
		elem, _, err := c.referent(e.Target.Type)
		if err != nil {
			return NoTemp, err
		}
		t, err := c.l.nt(elem)
		if err != nil {
			return NoTemp, err
		}
		if e.Kind == air.ExprMaybeClear {
			if err := c.dropReplaced(elem, addr); err != nil {
				return NoTemp, err
			}
			c.store(addr, c.zero(t))
			return c.zeroOf(e.Type)
		}
		value, err := c.expr(&e.Args[0])
		if err != nil {
			return NoTemp, err
		}
		if err := c.dropReplaced(elem, addr); err != nil {
			return NoTemp, err
		}
		c.store(addr, c.some(t, value))
		return c.zeroOf(e.Type)
	case air.ExprMakeResultOk, air.ExprMakeResultErr:
		t, err := c.ty(e.Type)
		if err != nil {
			return NoTemp, err
		}
		value, err := c.expr(e.Target)
		if err != nil {
			return NoTemp, err
		}
		result := c.zero(t)
		field := resultError
		if e.Kind == air.ExprMakeResultOk {
			c.setField(result, resultOk, c.constInt(c.l.u8, 1))
			field = resultValue
		}
		if t.Fields[field].Type != c.typeOf(value) {
			return NoTemp, fmt.Errorf("native: result payload is %s, want %s", c.typeOf(value), t.Fields[field].Type)
		}
		c.setField(result, field, value)
		return result, nil
	case air.ExprMakeError:
		message, err := c.expr(e.Target)
		if err != nil {
			return NoTemp, err
		}
		return c.errorValue(message), nil
	}
	return NoTemp, errNotHandled
}

// adapt lowers map, and_then, and map_err: run a callback on one side of a
// Maybe or Result and rebuild the container in the expression's type.
func (c *fnCtx) adapt(e *air.Expr) (Temp, error) {
	subject, _, err := c.through(e.Target)
	if err != nil {
		return NoTemp, err
	}
	callback, info, err := c.through(&e.Args[0])
	if err != nil {
		return NoTemp, err
	}
	sig, err := c.closureSig(info)
	if err != nil {
		return NoTemp, err
	}
	t, err := c.ty(e.Type)
	if err != nil {
		return NoTemp, err
	}
	result := c.zero(t)
	present := c.getField(subject, 0)
	isResult := len(c.typeOf(subject).Fields) == 3
	onError := e.Kind == air.ExprResultMapErr
	cond := present
	if onError {
		cond = c.not(present)
	}
	input := resultValue
	if onError {
		input = resultError
	}
	// In a program that frees its values, the result is new altogether,
	// or takes what it was called on, or is only read where it is made.
	owns := c.drops != nil && c.drops.Owning[e]
	takes := c.drops != nil && c.drops.Unwrapped[e]
	reads := c.drops != nil && !owns && !takes
	var given, made air.TypeID
	if c.drops != nil {
		if given, made, err = c.adaptedTypes(e, input); err != nil {
			return NoTemp, err
		}
	}
	err = c.ifElse(cond, func() error {
		read := c.getField(subject, input)
		out, err := c.invoke(callback, sig, []Temp{read})
		if err != nil {
			return err
		}
		if takes {
			// The function only read the value, and nothing else holds it.
			if err := c.dropAt(given, c.addrOf(c.copyOf(read))); err != nil {
				return err
			}
		}
		if reads {
			// Nothing takes what the function returned. The result refers
			// to it where the statement keeps it.
			if err := c.holdAs(e, made, out); err != nil {
				return err
			}
		}
		switch e.Kind {
		case air.ExprMaybeAndThen, air.ExprResultAndThen:
			return c.assign(result, out)
		case air.ExprResultMapErr:
			c.setField(result, resultError, out)
		case air.ExprMaybeMap:
			if reads {
				return c.assign(result, c.lent(t, out))
			}
			return c.assign(result, c.some(t, out))
		default:
			c.setField(result, resultOk, c.constInt(c.l.u8, 1))
			c.setField(result, resultValue, out)
		}
		return nil
	}, func() error {
		// The untouched side carries over unchanged.
		if !isResult {
			return nil
		}
		side := resultError
		if onError {
			side = resultValue
			c.setField(result, resultOk, c.constInt(c.l.u8, 1))
		}
		carried := c.getField(subject, side)
		if owns {
			// What it was called on keeps its own, so a message or a
			// channel that carries over is a copy.
			kept, _, err := c.adaptedTypes(e, side)
			if err != nil {
				return err
			}
			if carried, err = c.deepCopy(kept, carried); err != nil {
				return err
			}
		}
		c.setField(result, side, carried)
		return nil
	})
	if takes && !isResult {
		c.unbox(subject)
	}
	return result, err
}

// adaptedTypes returns the type of the value `map`, `and_then` or `map_err`
// hands its function, which is the side input of what it is called on, and
// the type of what that function returns.
func (c *fnCtx) adaptedTypes(e *air.Expr, input int) (given, made air.TypeID, err error) {
	side := func(id air.TypeID, field int) (air.TypeID, error) {
		info, err := c.l.tt.info(id)
		if err != nil {
			return air.NoType, err
		}
		switch {
		case info.Kind == air.TypeMaybe:
			return info.Elem, nil
		case info.Kind == air.TypeResult && field == resultError:
			return info.Error, nil
		case info.Kind == air.TypeResult:
			return info.Value, nil
		}
		return air.NoType, fmt.Errorf("native: %s is neither a Maybe nor a Result", info.Name)
	}
	subject, _, err := c.referent(e.Target.Type)
	if err != nil {
		return air.NoType, air.NoType, err
	}
	if given, err = side(subject, input); err != nil {
		return air.NoType, air.NoType, err
	}
	if made, err = c.cty(e.Type); err != nil {
		return air.NoType, air.NoType, err
	}
	if e.Kind == air.ExprMaybeAndThen || e.Kind == air.ExprResultAndThen {
		// The function returns the whole result.
		return given, made, nil
	}
	made, err = side(made, input)
	return given, made, err
}

// strFromList lowers `Str::from` of a list of bytes or of runes. The string
// gets bytes of its own: the list can change afterwards and a string cannot.
func (c *fnCtx) strFromList(source *air.Expr, list Temp) (Temp, error) {
	id, err := c.cty(source.Type)
	if err != nil {
		return NoTemp, err
	}
	info, err := c.l.tt.info(id)
	if err != nil {
		return NoTemp, err
	}
	elem, err := c.l.tt.info(info.Elem)
	if err != nil {
		return NoTemp, err
	}
	switch elem.Kind {
	case air.TypeByte:
		return c.rt("ard_str_from_bytes", list), nil
	case air.TypeRune:
		return c.rt("ard_str_from_runes", list), nil
	}
	return NoTemp, fmt.Errorf("native: unsupported conversion from a list of %s to Str", elem.Name)
}
