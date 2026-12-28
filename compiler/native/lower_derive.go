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

// countOwned runs body for each index below n, when a value of any of the
// given types owns storage. A loop over values that own none would only
// count: the C compiler cannot drop it, since each pass ends at a
// safepoint, so a list of bytes would be walked a byte at a time to free
// or copy nothing.
func (c *fnCtx) countOwned(n Temp, body func(i Temp) error, types ...air.TypeID) error {
	owned, err := c.anyOwns(types...)
	if err != nil || !owned {
		return err
	}
	return c.countTo(n, body)
}

// anyOwns reports whether a value of any of the types owns storage.
func (c *fnCtx) anyOwns(types ...air.TypeID) (bool, error) {
	for _, id := range types {
		owns, err := c.l.ownsStorage(id)
		if err != nil || owns {
			return owns, err
		}
	}
	return false, nil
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
		if c.l.drops != nil {
			// Every other case makes a new string, and the caller treats
			// the result as one.
			return c.rt("ard_str_dup", c.load(addr, t)), nil
		}
		return c.load(addr, t), nil
	case air.TypeFloat64:
		return c.rt("ard_str_from_float_short", c.load(addr, t)), nil
	case air.TypeBool:
		return c.rt("ard_str_from_bool", c.load(addr, t)), nil
	case air.TypeInt, air.TypeByte, air.TypeRune, air.TypeEnum, air.TypeScalar:
		v := c.load(addr, t)
		switch {
		case t.IsFloat():
			return c.rt(floatShow(t), c.conv(v, c.l.f64)), nil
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

// join concatenates two strings that the code being generated made for
// itself and has no further use for. A program that frees its values frees
// both.
func (c *fnCtx) join(a, b Temp) Temp {
	out := c.concat(a, b)
	if c.l.drops != nil {
		c.rt("ard_str_free", a)
		c.rt("ard_str_free", b)
	}
	return out
}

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
				out = c.join(out, c.constStr(" "))
			}
			part, err := c.showAt(elem, c.fieldAddr(value, t, i))
			if err != nil {
				return "", err
			}
			out = c.join(out, part)
		}
		c.ret(c.join(out, c.constStr("}")))
	case air.TypeList, air.TypeSlice:
		elemT, err := l.nt(info.Elem)
		if err != nil {
			return "", err
		}
		list := c.load(value, t)
		out := c.constStr("[")
		if err := c.countTo(c.getField(list, listLen), func(i Temp) error {
			if err := c.ifThen(c.cmp(CmpGt, i, c.constInt(l.i64, 0)), func() error {
				return c.assign(out, c.join(out, c.constStr(" ")))
			}); err != nil {
				return err
			}
			part, err := c.showAt(info.Elem, c.elemAddr(c.getField(list, listPtr), elemT, i))
			if err != nil {
				return err
			}
			return c.assign(out, c.join(out, part))
		}); err != nil {
			return "", err
		}
		c.ret(c.join(out, c.constStr("]")))
	case air.TypeFixedArray:
		out := c.constStr("[")
		if err := c.countTo(c.constInt(l.i64, int64(info.Length)), func(i Temp) error {
			if err := c.ifThen(c.cmp(CmpGt, i, c.constInt(l.i64, 0)), func() error {
				return c.assign(out, c.join(out, c.constStr(" ")))
			}); err != nil {
				return err
			}
			part, err := c.showAt(info.Elem, c.elemAddr(value, t.Elem, i))
			if err != nil {
				return err
			}
			return c.assign(out, c.join(out, part))
		}); err != nil {
			return "", err
		}
		c.ret(c.join(out, c.constStr("]")))
	case air.TypeTraitObject:
		if info.Trait >= 0 && int(info.Trait) < len(l.air.Traits) && l.air.Traits[info.Trait].BuiltinError {
			// An error prints as its message.
			object := c.load(value, t)
			sig := &Sig{Params: []*Type{l.ptr}, Ret: l.strT}
			c.ret(c.callPtr(c.tableSlot(c.getField(object, traitVtable), tableMethods), sig, c.getField(object, traitData)))
			break
		}
		c.ret(c.constStr("<" + info.Name + ">"))
	case air.TypeAny:
		c.ret(c.showAny(c.load(value, t)))
	case air.TypeMap:
		// Entries print in the order they were added, which is the order a
		// loop over the map sees.
		out := c.constStr("map[")
		first := c.constInt(l.u8, 1)
		if err := c.eachEntry(c.load(value, t), func(key, entry Temp) error {
			if err := c.ifElse(first, func() error {
				return c.assign(first, c.constInt(l.u8, 0))
			}, func() error {
				return c.assign(out, c.join(out, c.constStr(" ")))
			}); err != nil {
				return err
			}
			k, err := c.showAt(info.Key, key)
			if err != nil {
				return err
			}
			v, err := c.showAt(info.Value, entry)
			if err != nil {
				return err
			}
			return c.assign(out, c.join(c.join(out, k), c.join(c.constStr(":"), v)))
		}); err != nil {
			return "", err
		}
		c.ret(c.join(out, c.constStr("]")))
	case air.TypeMaybe:
		// A value that is there prints as itself, and one that is not
		// prints as nothing.
		out := c.constStr("")
		if err := c.ifThen(c.load(c.fieldAddr(value, t, maybeSome), l.u8), func() error {
			part, err := c.showAt(info.Elem, c.fieldAddr(value, t, maybeValue))
			if err != nil {
				return err
			}
			return c.assign(out, part)
		}); err != nil {
			return "", err
		}
		c.ret(out)
	case air.TypeResult:
		// A result prints as the value or the error it holds, with
		// nothing to say which.
		out := c.constStr("")
		if err := c.ifElse(c.load(c.fieldAddr(value, t, resultOk), l.u8), func() error {
			part, err := c.showAt(info.Value, c.fieldAddr(value, t, resultValue))
			if err != nil {
				return err
			}
			return c.assign(out, part)
		}, func() error {
			part, err := c.showAt(info.Error, c.fieldAddr(value, t, resultError))
			if err != nil {
				return err
			}
			return c.assign(out, part)
		}); err != nil {
			return "", err
		}
		c.ret(out)
	case air.TypeReference:
		// A pointer prints as what it points to, marked as a pointer.
		target, err := l.tt.info(info.Elem)
		if err != nil {
			return "", err
		}
		if target.Kind == air.TypeTraitObject {
			c.ret(c.constStr("<" + info.Name + ">"))
			break
		}
		part, err := c.showAt(info.Elem, c.load(value, t))
		if err != nil {
			return "", err
		}
		c.ret(c.join(c.constStr("&"), part))
	case air.TypeStr, air.TypeFloat64, air.TypeBool, air.TypeInt, air.TypeByte, air.TypeRune, air.TypeEnum, air.TypeScalar:
		// The kinds showAt formats without a function of their own.
		out, err := c.showAt(id, value)
		if err != nil {
			return "", err
		}
		c.ret(out)
	default:
		c.ret(c.constStr("<" + info.Name + ">"))
	}
	return name, nil
}

// showAny formats a dynamically typed value through its type's formatter.
func (c *fnCtx) showAny(any Temp) Temp {
	result := c.constStr("<nil>")
	described := c.getField(any, anyType)
	_ = c.ifThen(c.cmp(CmpNe, described, c.null()), func() error {
		sig := &Sig{Params: []*Type{c.l.ptr}, Ret: c.l.strT}
		return c.assign(result, c.callPtr(c.tableSlot(described, anyShow), sig, c.getField(any, anyData)))
	})
	return result
}

// The fields of a dynamically typed value: the table that describes its
// type, and the address of the value.
const (
	anyType = 0
	anyData = 1
)

// The slots of the table that describes a type: what frees a value of it
// that a dynamically typed value holds, and what formats one.
const (
	anyDrop = 0
	anyShow = 1
)

// description identifies the table describing a type, and whether dynamically
// typed values made with it own the value they hold.
type description struct {
	id   air.TypeID
	owns bool
}

func (l *lowerer) describe(id air.TypeID, owns bool) (string, error) {
	key := description{id: id, owns: owns}
	if name, ok := l.described[key]; ok {
		return name, nil
	}
	info, err := l.tt.info(id)
	if err != nil {
		return "", err
	}
	show, err := l.showFn(id)
	if err != nil {
		return "", err
	}
	drop := l.dropNothingFn()
	parts := []string{info.Name}
	if owns {
		parts = append(parts, "owned")
		if drop, err = l.boxDropFn(id); err != nil {
			return "", err
		}
	}
	name := l.symbol("ard_type", parts...)
	l.described[key] = name
	l.out.Globals = append(l.out.Globals, Global{Name: name, Type: l.ptr, Funcs: []string{drop, show}})
	return name, nil
}

// unsafeCast lowers `unsafe::cast<T>(value)`: the value an Any holds, when
// it is a T. An Any names the type of what it holds by the address of that
// type's description, so the two are the same type when the addresses are.
// The value is read where the Any keeps it, and stays the Any's.
func (c *fnCtx) unsafeCast(e *air.Expr) (Temp, error) {
	any, err := c.expr(e.Target)
	if err != nil {
		return NoTemp, err
	}
	id, err := c.cty(e.Type)
	if err != nil {
		return NoTemp, err
	}
	info, err := c.l.tt.info(id)
	if err != nil {
		return NoTemp, err
	}
	if info.Kind != air.TypeMaybe || c.typeOf(any) != c.l.anyT {
		return NoTemp, fmt.Errorf("native: unsafe::cast makes %s from %s", info.Name, c.typeOf(any))
	}
	t, err := c.l.nt(id)
	if err != nil {
		return NoTemp, err
	}
	held, err := c.l.nt(info.Elem)
	if err != nil {
		return NoTemp, err
	}
	// A program that frees its values describes a type twice: once for an
	// Any that owns what it holds, and once for one that was lent it.
	described := c.getField(any, anyType)
	same := c.constInt(c.l.u8, 0)
	for _, owns := range []bool{false, true} {
		if owns && c.l.drops == nil {
			continue
		}
		name, err := c.l.describe(info.Elem, owns)
		if err != nil {
			return NoTemp, err
		}
		table := c.temp(c.l.ptr)
		c.emit(Instr{Op: OpGlobalAddr, Dst: table, Sym: name})
		if err := c.ifThen(c.cmp(CmpEq, described, table), func() error {
			return c.assign(same, c.constInt(c.l.u8, 1))
		}); err != nil {
			return NoTemp, err
		}
	}
	result := c.zero(t)
	err = c.ifThen(same, func() error {
		return c.assign(result, c.lent(t, c.load(c.getField(any, anyData), held)))
	})
	return result, err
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
	owns := c.drops != nil && c.drops.Owning[e]
	described, err := c.l.describe(id, owns)
	if err != nil {
		return NoTemp, err
	}
	data := NoTemp
	if c.drops != nil && !owns {
		// The value is lent for as long as the result is used, so the
		// result refers to it where it is.
		data = c.addrOf(c.copyOf(value))
	} else {
		data = c.box(value)
	}
	result := c.zero(c.l.anyT)
	table := c.temp(c.l.ptr)
	c.emit(Instr{Op: OpGlobalAddr, Dst: table, Sym: described})
	c.setField(result, anyType, table)
	c.setField(result, anyData, data)
	return result, nil
}
