package native

import (
	"fmt"

	"github.com/akonwi/ard/compiler/air"
)

// strOpFuncs names the runtime function behind each of the newer
// operations on strings.
var strOpFuncs = map[string]string{
	"to_lower": "ard_str_to_lower", "to_upper": "ard_str_to_upper", "split": "ard_str_split", "repeat": "ard_str_repeat",
	"trim_prefix": "ard_str_trim_prefix", "trim_suffix": "ard_str_trim_suffix",
	"trim_start": "ard_str_trim_start", "trim_end": "ard_str_trim_end",
	"index_of": "ard_str_index_of", "last_index_of": "ard_str_last_index_of", "join": "ard_str_join",
}

// strOp lowers one of the newer operations on strings: a method of the
// target string, or `Str::join` of a list and a separator. Each is a call
// to the runtime; a search answers with a place or -1, which becomes a
// place that may be absent.
func (c *fnCtx) strOp(e *air.Expr) (Temp, error) {
	payload, _ := e.Payload.(*air.StrOpExprPayload)
	if payload == nil {
		return NoTemp, fmt.Errorf("native: a string operation with no name")
	}
	switch payload.Op {
	case "parse", "format", "pad_start", "pad_end":
		return c.textOp(e, payload.Op)
	}
	name, ok := strOpFuncs[payload.Op]
	if !ok {
		return NoTemp, fmt.Errorf("native: unknown string operation %s", payload.Op)
	}
	var operands []Temp
	if e.Target != nil {
		target, err := c.expr(e.Target)
		if err != nil {
			return NoTemp, err
		}
		operands = append(operands, target)
	}
	args, err := c.exprs(e.Args, nil)
	if err != nil {
		return NoTemp, err
	}
	result := c.rt(name, append(operands, args...)...)
	if payload.Op != "index_of" && payload.Op != "last_index_of" {
		return result, nil
	}
	maybeT, err := c.ty(e.Type)
	if err != nil {
		return NoTemp, err
	}
	found := c.zero(maybeT)
	err = c.ifThen(c.cmp(CmpGe, result, c.constInt(c.l.i64, 0)), func() error {
		c.setField(found, maybeSome, c.constInt(c.l.u8, 1))
		c.setField(found, maybeValue, result)
		return nil
	})
	return found, err
}

// textOp lowers reading a number from text, writing one as text, and
// padding a string. The runtime reads and writes numbers at their widest,
// and is told how wide the type is and whether it has a sign.
func (c *fnCtx) textOp(e *air.Expr, op string) (Temp, error) {
	var operands []Temp
	if e.Target != nil {
		target, err := c.expr(e.Target)
		if err != nil {
			return NoTemp, err
		}
		operands = append(operands, target)
	}
	args, err := c.exprs(e.Args, nil)
	if err != nil {
		return NoTemp, err
	}
	operands = append(operands, args...)
	flag := func(on bool) Temp {
		if on {
			return c.constInt(c.l.u8, 1)
		}
		return c.constInt(c.l.u8, 0)
	}
	switch op {
	case "pad_start", "pad_end":
		if len(operands) != 3 {
			return NoTemp, fmt.Errorf("native: %s takes a width and a fill", op)
		}
		return c.rt("ard_str_pad", operands[0], operands[1], operands[2], flag(op == "pad_end")), nil
	case "format":
		if len(operands) != 2 {
			return NoTemp, fmt.Errorf("native: a number is written in a base, or with a count of digits")
		}
		t := c.typeOf(operands[0])
		switch {
		case t.IsFloat():
			return c.rt("ard_num_format_float", c.conv(operands[0], c.l.f64), operands[1]), nil
		case t.IsInt():
			// Widened by its own sign, so that the runtime sees the value.
			wide := c.conv(c.widen(operands[0]), c.l.i64)
			return c.rt("ard_num_format_int", wide, operands[1], flag(t.IsSigned())), nil
		}
		return NoTemp, fmt.Errorf("native: a %s is not written as text", t)
	case "parse":
		maybeT, err := c.ty(e.Type)
		if err != nil {
			return NoTemp, err
		}
		if maybeT.Kind != KindStruct || len(maybeT.Fields) != 2 {
			return NoTemp, fmt.Errorf("native: a number read from text is one that may be absent")
		}
		t := maybeT.Fields[maybeValue].Type
		result := c.zero(maybeT)
		var read, value Temp
		switch {
		case t.IsFloat():
			out := c.zero(c.l.f64)
			read = c.rt("ard_num_parse_float", operands[0], flag(t == c.l.f32), c.addrOf(out))
			value = out
		case t.IsInt():
			base := c.constInt(c.l.i64, 10)
			if len(operands) == 2 {
				base = operands[1]
			}
			out := c.zero(c.l.i64)
			read = c.rt("ard_num_parse_int", operands[0], base, c.constInt(c.l.i64, int64(t.Bits())), flag(t.IsSigned()), c.addrOf(out))
			value = out
		default:
			return NoTemp, fmt.Errorf("native: a %s is not read from text", t)
		}
		err = c.ifThen(read, func() error {
			c.setField(result, maybeSome, c.constInt(c.l.u8, 1))
			c.setField(result, maybeValue, c.conv(value, t))
			return nil
		})
		return result, err
	}
	return NoTemp, fmt.Errorf("native: unknown text operation %s", op)
}
