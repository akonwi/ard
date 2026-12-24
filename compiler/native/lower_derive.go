package native

import (
	"fmt"

	"github.com/akonwi/ard/compiler/air"
)

// Equality, hashing, and formatting are generated per type. Each generated
// function takes the address of a value, so one calling convention serves
// map keys, `==`, and dynamically typed values alike.

// derived starts a generated function taking pointer parameters.
func (l *lowerer) derived(name, comment string, params int, ret *Type) (*fnCtx, *Func) {
	f := &Func{Name: name, Comment: comment, Sig: Sig{Ret: ret}}
	c := newFnCtx(l, &instance{fn: &air.Function{}}, f)
	for i := 0; i < params; i++ {
		f.Sig.Params = append(f.Sig.Params, l.ptr)
		f.Params = append(f.Params, c.temp(l.ptr))
	}
	l.out.Funcs = append(l.out.Funcs, f)
	return c, f
}

func (c *fnCtx) ret(v Temp) { c.emit(Instr{Op: OpReturn, A: v}) }

func (c *fnCtx) retBool(v bool) {
	if v {
		c.ret(c.constInt(c.l.u8, 1))
		return
	}
	c.ret(c.constInt(c.l.u8, 0))
}

// isScalarKind reports whether values of a type compare with one machine
// comparison.
func isScalarKind(kind air.TypeKind) bool {
	switch kind {
	case air.TypeVoid, air.TypeInt, air.TypeScalar, air.TypeFloat64, air.TypeBool, air.TypeByte, air.TypeRune,
		air.TypeEnum, air.TypeMap, air.TypeChannel, air.TypeReceiver, air.TypeSender:
		return true
	}
	return false
}

// equal compares two values of a concrete AIR type.
func (c *fnCtx) equal(id air.TypeID, a, b Temp) (Temp, error) {
	t := c.typeOf(a)
	if !t.IsAggregate() {
		return c.cmp(CmpEq, a, b), nil
	}
	if t == c.l.strT {
		return c.rt("ard_str_eq", a, b), nil
	}
	eq, err := c.l.eqFn(id)
	if err != nil {
		return NoTemp, err
	}
	return c.call(eq, c.l.u8, c.addrOf(c.copyOf(a)), c.addrOf(c.copyOf(b))), nil
}

// equalAt compares the values of a concrete AIR type stored at two addresses.
func (c *fnCtx) equalAt(id air.TypeID, a, b Temp) (Temp, error) {
	t, err := c.l.nt(id)
	if err != nil {
		return NoTemp, err
	}
	if !t.IsAggregate() {
		return c.cmp(CmpEq, c.load(a, t), c.load(b, t)), nil
	}
	if t == c.l.strT {
		return c.rt("ard_str_eq", c.load(a, t), c.load(b, t)), nil
	}
	eq, err := c.l.eqFn(id)
	if err != nil {
		return NoTemp, err
	}
	return c.call(eq, c.l.u8, a, b), nil
}

// requireEqualAt returns false from the generated function unless the values
// at two addresses are equal.
func (c *fnCtx) requireEqualAt(id air.TypeID, a, b Temp) error {
	equal, err := c.equalAt(id, a, b)
	if err != nil {
		return err
	}
	return c.ifThen(c.not(equal), func() error {
		c.retBool(false)
		return nil
	})
}

// eqFn returns the function `u8 eq(ptr a, ptr b)` for a concrete type.
func (l *lowerer) eqFn(id air.TypeID) (string, error) {
	if name, ok := l.eqByType[id]; ok {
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
	name := l.symbol("ard_eq", info.Name)
	l.eqByType[id] = name
	c, f := l.derived(name, "== for "+info.Name, 2, l.u8)
	a, b := f.Params[0], f.Params[1]

	switch {
	case !t.IsAggregate():
		c.ret(c.cmp(CmpEq, c.load(a, t), c.load(b, t)))
		return name, nil
	case t == l.strT:
		c.ret(c.rt("ard_str_eq", c.load(a, t), c.load(b, t)))
		return name, nil
	}

	switch info.Kind {
	case air.TypeStruct:
		for i, field := range info.Fields {
			if err := c.requireEqualAt(field.Type, c.fieldAddr(a, t, i), c.fieldAddr(b, t, i)); err != nil {
				return "", err
			}
		}
		c.retBool(true)
	case air.TypeTuple:
		for i, elem := range info.Elems {
			if err := c.requireEqualAt(elem, c.fieldAddr(a, t, i), c.fieldAddr(b, t, i)); err != nil {
				return "", err
			}
		}
		c.retBool(true)
	case air.TypeMaybe, air.TypeResult:
		present := c.load(c.fieldAddr(a, t, 0), l.u8)
		if err := c.ifThen(c.cmp(CmpNe, present, c.load(c.fieldAddr(b, t, 0), l.u8)), func() error {
			c.retBool(false)
			return nil
		}); err != nil {
			return "", err
		}
		payload := func(field int, elem air.TypeID) func() error {
			return func() error {
				equal, err := c.equalAt(elem, c.fieldAddr(a, t, field), c.fieldAddr(b, t, field))
				if err != nil {
					return err
				}
				c.ret(equal)
				return nil
			}
		}
		if info.Kind == air.TypeMaybe {
			if err := c.ifThen(present, payload(maybeValue, info.Elem)); err != nil {
				return "", err
			}
			c.retBool(true)
		} else if err := c.ifElse(present, payload(resultValue, info.Value), payload(resultError, info.Error)); err != nil {
			return "", err
		}
		if info.Kind == air.TypeResult {
			c.retBool(true)
		}
	case air.TypeUnion:
		tag := c.load(c.fieldAddr(a, t, unionTag), l.u32)
		if err := c.ifThen(c.cmp(CmpNe, tag, c.load(c.fieldAddr(b, t, unionTag), l.u32)), func() error {
			c.retBool(false)
			return nil
		}); err != nil {
			return "", err
		}
		payloadT := t.Fields[unionPayload].Type
		pa, pb := c.fieldAddr(a, t, unionPayload), c.fieldAddr(b, t, unionPayload)
		for i, member := range info.Members {
			if err := c.ifThen(c.cmp(CmpEq, tag, c.constInt(l.u32, int64(member.Tag))), func() error {
				equal, err := c.equalAt(member.Type, c.fieldAddr(pa, payloadT, i), c.fieldAddr(pb, payloadT, i))
				if err != nil {
					return err
				}
				c.ret(equal)
				return nil
			}); err != nil {
				return "", err
			}
		}
		c.retBool(true)
	case air.TypeList, air.TypeSlice:
		la, lb := c.load(a, t), c.load(b, t)
		length := c.getField(la, listLen)
		if err := c.ifThen(c.cmp(CmpNe, length, c.getField(lb, listLen)), func() error {
			c.retBool(false)
			return nil
		}); err != nil {
			return "", err
		}
		elemT, err := l.nt(info.Elem)
		if err != nil {
			return "", err
		}
		if err := c.countTo(length, func(i Temp) error {
			return c.requireEqualAt(info.Elem, c.elemAddr(c.getField(la, listPtr), elemT, i), c.elemAddr(c.getField(lb, listPtr), elemT, i))
		}); err != nil {
			return "", err
		}
		c.retBool(true)
	case air.TypeFixedArray:
		if err := c.countTo(c.constInt(l.i64, int64(info.Length)), func(i Temp) error {
			return c.requireEqualAt(info.Elem, c.elemAddr(a, t.Elem, i), c.elemAddr(b, t.Elem, i))
		}); err != nil {
			return "", err
		}
		c.retBool(true)
	case air.TypeTraitObject, air.TypeFunction, air.TypeAny, air.TypeReference:
		// Values with identity are equal when they are the same value.
		va, vb := c.load(a, t), c.load(b, t)
		same := c.cmp(CmpEq, c.getField(va, 0), c.getField(vb, 0))
		c.ret(c.bin(BinAnd, same, c.cmp(CmpEq, c.getField(va, 1), c.getField(vb, 1))))
	default:
		return "", fmt.Errorf("native: values of type %s cannot be compared", info.Name)
	}
	return name, nil
}

// countTo runs body for i = 0 .. n-1.
func (c *fnCtx) countTo(n Temp, body func(i Temp) error) error {
	i := c.constInt(c.l.i64, 0)
	return c.loop(func() error {
		if err := c.ifThen(c.cmp(CmpGe, i, n), func() error {
			c.emit(Instr{Op: OpBreak})
			return nil
		}); err != nil {
			return err
		}
		if err := body(i); err != nil {
			return err
		}
		c.emit(Instr{Op: OpBin, Dst: i, A: i, B: c.constInt(c.l.i64, 1), Bin: BinAdd})
		return nil
	})
}

const hashMultiplier = -7046029254386353131 // 0x9E3779B97F4A7C15 as int64

func (c *fnCtx) mix(h Temp) Temp {
	h = c.bin(BinMul, h, c.constInt(c.l.u64, hashMultiplier))
	return c.bin(BinXor, h, c.bin(BinShr, h, c.constInt(c.l.u64, 32)))
}

func (c *fnCtx) hashAt(id air.TypeID, addr Temp) (Temp, error) {
	t, err := c.l.nt(id)
	if err != nil {
		return NoTemp, err
	}
	switch {
	case t == c.l.strT:
		return c.rt("ard_str_hash", c.load(addr, t)), nil
	case t.IsInt() || t.Kind == KindPtr:
		return c.mix(c.conv(c.load(addr, t), c.l.u64)), nil
	case t == c.l.f64:
		// Hash the bit pattern. Adding zero first folds -0.0 into +0.0, which
		// compare equal.
		v := c.bin(BinAdd, c.load(addr, t), c.zero(t))
		return c.mix(c.load(c.addrOf(v), c.l.u64)), nil
	}
	hash, err := c.l.hashFn(id)
	if err != nil {
		return NoTemp, err
	}
	return c.call(hash, c.l.u64, addr), nil
}

// hashFn returns the function `u64 hash(ptr key)` for a concrete type.
func (l *lowerer) hashFn(id air.TypeID) (string, error) {
	if name, ok := l.hashByType[id]; ok {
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
	name := l.symbol("ard_hash", info.Name)
	l.hashByType[id] = name
	c, f := l.derived(name, "hash for "+info.Name, 1, l.u64)
	key := f.Params[0]

	if !t.IsAggregate() || t == l.strT {
		h, err := c.hashAt(id, key)
		if err != nil {
			return "", err
		}
		c.ret(h)
		return name, nil
	}
	h := c.constInt(l.u64, 1469598103934665603)
	combine := func(elem air.TypeID, addr Temp) error {
		part, err := c.hashAt(elem, addr)
		if err != nil {
			return err
		}
		c.emit(Instr{Op: OpCopy, Dst: h, A: c.mix(c.bin(BinXor, h, part))})
		return nil
	}
	switch info.Kind {
	case air.TypeStruct:
		for i, field := range info.Fields {
			if err := combine(field.Type, c.fieldAddr(key, t, i)); err != nil {
				return "", err
			}
		}
	case air.TypeTuple:
		for i, elem := range info.Elems {
			if err := combine(elem, c.fieldAddr(key, t, i)); err != nil {
				return "", err
			}
		}
	case air.TypeMaybe:
		if err := c.ifThen(c.load(c.fieldAddr(key, t, maybeSome), l.u8), func() error {
			return combine(info.Elem, c.fieldAddr(key, t, maybeValue))
		}); err != nil {
			return "", err
		}
	case air.TypeFixedArray:
		if err := c.countTo(c.constInt(l.i64, int64(info.Length)), func(i Temp) error {
			return combine(info.Elem, c.elemAddr(key, t.Elem, i))
		}); err != nil {
			return "", err
		}
	default:
		return "", fmt.Errorf("native: type %s cannot be a map key", info.Name)
	}
	c.ret(h)
	return name, nil
}

// ---- formatting ----

// showAt formats the value of a concrete type stored at an address, in the
// style of Go's default print formatting.
func (c *fnCtx) showAt(id air.TypeID, addr Temp) (Temp, error) {
	info, err := c.l.tt.info(id)
	if err != nil {
		return NoTemp, err
	}
	t, err := c.l.nt(id)
	if err != nil {
		return NoTemp, err
	}
	switch info.Kind {
	case air.TypeStr:
		return c.load(addr, t), nil
	case air.TypeFloat64:
		return c.rt("ard_str_from_float_short", c.load(addr, t)), nil
	case air.TypeBool:
		return c.rt("ard_str_from_bool", c.load(addr, t)), nil
	case air.TypeInt, air.TypeByte, air.TypeRune, air.TypeEnum, air.TypeScalar:
		v := c.load(addr, t)
		switch {
		case t.IsFloat():
			return c.rt("ard_str_from_float_short", c.conv(v, c.l.f64)), nil
		case t.IsSigned():
			return c.rt("ard_str_from_int", c.conv(v, c.l.i64)), nil
		default:
			return c.rt("ard_str_from_uint", c.conv(v, c.l.u64)), nil
		}
	}
	show, err := c.l.showFn(id)
	if err != nil {
		return NoTemp, err
	}
	return c.call(show, c.l.strT, addr), nil
}

func (c *fnCtx) concat(a, b Temp) Temp { return c.rt("ard_str_concat", a, b) }

// showFn returns the function `ard_str show(ptr value)` for a concrete type.
// Its address also identifies the type of a dynamically typed value.
func (l *lowerer) showFn(id air.TypeID) (string, error) {
	if name, ok := l.showByType[id]; ok {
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
	name := l.symbol("ard_show", info.Name)
	l.showByType[id] = name
	c, f := l.derived(name, "format "+info.Name, 1, l.strT)
	value := f.Params[0]

	switch info.Kind {
	case air.TypeStruct, air.TypeTuple:
		elems := info.Elems
		if info.Kind == air.TypeStruct {
			elems = make([]air.TypeID, len(info.Fields))
			for i, field := range info.Fields {
				elems[i] = field.Type
			}
		}
		out := c.constStr("{")
		for i, elem := range elems {
			if i > 0 {
				out = c.concat(out, c.constStr(" "))
			}
			part, err := c.showAt(elem, c.fieldAddr(value, t, i))
			if err != nil {
				return "", err
			}
			out = c.concat(out, part)
		}
		c.ret(c.concat(out, c.constStr("}")))
	case air.TypeList, air.TypeSlice:
		elemT, err := l.nt(info.Elem)
		if err != nil {
			return "", err
		}
		list := c.load(value, t)
		out := c.constStr("[")
		if err := c.countTo(c.getField(list, listLen), func(i Temp) error {
			if err := c.ifThen(c.cmp(CmpGt, i, c.constInt(l.i64, 0)), func() error {
				return c.assign(out, c.concat(out, c.constStr(" ")))
			}); err != nil {
				return err
			}
			part, err := c.showAt(info.Elem, c.elemAddr(c.getField(list, listPtr), elemT, i))
			if err != nil {
				return err
			}
			return c.assign(out, c.concat(out, part))
		}); err != nil {
			return "", err
		}
		c.ret(c.concat(out, c.constStr("]")))
	case air.TypeTraitObject:
		if info.Trait >= 0 && int(info.Trait) < len(l.air.Traits) && l.air.Traits[info.Trait].BuiltinError {
			// An error prints as its message.
			object := c.load(value, t)
			slot := c.elemAddr(c.getField(object, traitVtable), l.ptr, c.constInt(l.i64, 0))
			sig := &Sig{Params: []*Type{l.ptr}, Ret: l.strT}
			c.ret(c.callPtr(c.load(slot, l.ptr), sig, c.getField(object, traitData)))
			break
		}
		c.ret(c.constStr("<" + info.Name + ">"))
	case air.TypeAny:
		c.ret(c.showAny(c.load(value, t)))
	default:
		if !t.IsAggregate() || t == l.strT {
			out, err := c.showAt(id, value)
			if err != nil {
				return "", err
			}
			c.ret(out)
			break
		}
		c.ret(c.constStr("<" + info.Name + ">"))
	}
	return name, nil
}

// showAny formats a dynamically typed value through its type's formatter.
func (c *fnCtx) showAny(any Temp) Temp {
	result := c.constStr("<nil>")
	show := c.getField(any, 0)
	_ = c.ifThen(c.cmp(CmpNe, show, c.null()), func() error {
		sig := &Sig{Params: []*Type{c.l.ptr}, Ret: c.l.strT}
		return c.assign(result, c.callPtr(show, sig, c.getField(any, 1)))
	})
	return result
}

// toAny boxes a value as a dynamically typed one.
func (c *fnCtx) toAny(e *air.Expr) (Temp, error) {
	value, err := c.expr(e.Target)
	if err != nil {
		return NoTemp, err
	}
	if c.typeOf(value) == c.l.anyT {
		return value, nil
	}
	id, err := c.cty(e.Target.Type)
	if err != nil {
		return NoTemp, err
	}
	show, err := c.l.showFn(id)
	if err != nil {
		return NoTemp, err
	}
	result := c.zero(c.l.anyT)
	c.setField(result, 0, c.funcAddr(show))
	c.setField(result, 1, c.box(value))
	return result, nil
}
