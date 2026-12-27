package checker

import "math/big"

// integerTypesByName are the integer types that have limits: `Int::max` and
// `Int::min` are the largest and smallest values of the type.
var integerTypesByName = map[string]Type{
	"Int": Int, "Int8": Int8, "Int16": Int16, "Int32": Int32, "Int64": Int64,
	"Uint": Uint, "Uint8": Uint8, "Uint16": Uint16, "Uint32": Uint32, "Uint64": Uint64,
	"Uintptr": Uintptr, "Byte": Byte,
}

// integerLimit checks `T::max` and `T::min` for an integer type T: the
// largest and the smallest value a T holds, as a constant of that type. It
// returns nil for anything else.
func (c *Checker) integerLimit(typeName, member string) Expression {
	t, ok := integerTypesByName[typeName]
	if !ok || (member != "max" && member != "min") {
		return nil
	}
	if _, shadowed := c.scope.get(typeName); shadowed {
		return nil
	}
	bits, signed := 64, true
	switch t {
	case Int:
		if bits = c.targetIntBits(); bits <= 0 {
			bits = 64
		}
	case Int8:
		bits = 8
	case Int16:
		bits = 16
	case Int32:
		bits = 32
	case Uint:
		if bits, signed = c.targetUintBits(), false; bits <= 0 {
			bits = 64
		}
	case Uintptr:
		if bits, signed = c.targetUintptrBits(), false; bits <= 0 {
			bits = 64
		}
	case Uint8, Byte:
		bits, signed = 8, false
	case Uint16:
		bits, signed = 16, false
	case Uint32:
		bits, signed = 32, false
	case Uint64:
		signed = false
	}
	value := new(big.Int)
	switch {
	case member == "min" && signed:
		value.Neg(value.Lsh(big.NewInt(1), uint(bits-1)))
	case member == "min":
	case signed:
		value.Sub(value.Lsh(big.NewInt(1), uint(bits-1)), big.NewInt(1))
	default:
		value.Sub(value.Lsh(big.NewInt(1), uint(bits)), big.NewInt(1))
	}
	var limit Expression
	if t == Int {
		limit = &IntLiteral{Value: int(value.Int64())}
	} else {
		limit = &TypedIntLiteral{Value: int(value.Int64()), Text: value.String(), Typed: t}
	}
	c.recordConstant(limit, value)
	return limit
}
