package native

import (
	"fmt"

	"github.com/akonwi/ard/compiler/air"
)

// tryConvert lowers `T::try(x)`: a Maybe that holds x as a T when x is a
// value T has, and nothing otherwise (ADR 0072).
func (c *fnCtx) tryConvert(e *air.Expr) (Temp, error) {
	v, err := c.expr(e.Target)
	if err != nil {
		return NoTemp, err
	}
	t, err := c.ty(e.Type)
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
	if info.Kind != air.TypeMaybe {
		return NoTemp, fmt.Errorf("native: a checked conversion produces %s, not a Maybe", info.Name)
	}
	elem, err := c.l.tt.info(info.Elem)
	if err != nil {
		return NoTemp, err
	}
	source, target := c.typeOf(v), t.Fields[maybeValue].Type
	if !isNumber(source) || !isNumber(target) {
		return NoTemp, fmt.Errorf("native: unsupported checked conversion from %s to %s", source, target)
	}
	result := c.zero(t)
	// The value is converted only once it is known to fit.
	err = c.ifThen(c.fits(v, target, elem.Kind == air.TypeRune), func() error {
		c.setField(result, maybeSome, c.constInt(c.l.u8, 1))
		c.setField(result, maybeValue, c.conv(v, target))
		return nil
	})
	return result, err
}

// fits reports whether v is a value the target type has.
func (c *fnCtx) fits(v Temp, target *Type, rune bool) Temp {
	source := c.typeOf(v)
	wide := c.widen(v)
	if rune {
		switch {
		case source.IsFloat():
			return c.rt("ard_float_is_rune", wide)
		case source.IsSigned():
			return c.rt("ard_int_is_rune", wide)
		}
		return c.rt("ard_uint_is_rune", wide)
	}
	if target.IsFloat() {
		// Only a Float64 narrowed to a Float32 is checked: every other
		// conversion to a float is either exact or forced.
		return c.rt("ard_float_fits_f32", c.conv(v, c.l.f64))
	}
	bits := c.constInt(c.l.i64, int64(target.Bits()))
	signed := c.constInt(c.l.u8, 0)
	if target.IsSigned() {
		signed = c.constInt(c.l.u8, 1)
	}
	switch {
	case source.IsFloat():
		return c.rt("ard_float_fits", wide, bits, signed)
	case source.IsSigned():
		return c.rt("ard_int_fits", wide, bits, signed)
	}
	return c.rt("ard_uint_fits", wide, bits, signed)
}

// widen converts a number to the widest type of its kind.
func (c *fnCtx) widen(v Temp) Temp {
	source := c.typeOf(v)
	switch {
	case source.IsFloat():
		return c.conv(v, c.l.f64)
	case source.IsSigned():
		return c.conv(v, c.l.i64)
	}
	return c.conv(v, c.l.u64)
}

// fitConvert lowers `T::fit(x)`, which always gives a T: an integer wraps
// to the target's width, a float rounds, and a float made an integer stops
// at the ends of the integer's range (ADR 0072).
func (c *fnCtx) fitConvert(e *air.Expr) (Temp, error) {
	v, err := c.expr(e.Target)
	if err != nil {
		return NoTemp, err
	}
	target, err := c.ty(e.Type)
	if err != nil {
		return NoTemp, err
	}
	source := c.typeOf(v)
	if !isNumber(source) || !isNumber(target) {
		return NoTemp, fmt.Errorf("native: unsupported forced conversion from %s to %s", source, target)
	}
	if !source.IsFloat() || target.IsFloat() {
		return c.conv(v, target), nil
	}
	bits := c.constInt(c.l.i64, int64(target.Bits()))
	if target.IsSigned() {
		return c.conv(c.rt("ard_float_to_int", c.widen(v), bits), target), nil
	}
	return c.conv(c.rt("ard_float_to_uint", c.widen(v), bits), target), nil
}

func isNumber(t *Type) bool { return t.IsInt() || t.IsFloat() }

// floatShow names the runtime function that formats a float of type t with
// the fewest digits that read back as the same value of that type.
func floatShow(t *Type) string {
	if t.Kind == KindF32 {
		return "ard_str_from_float32_short"
	}
	return "ard_str_from_float_short"
}
