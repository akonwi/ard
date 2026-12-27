package native

import (
	"fmt"

	"github.com/akonwi/ard/compiler/air"
)

// cMathFuncs names the function of C's math library behind each operation
// of `ard/math` on Float64.
var cMathFuncs = map[string]string{
	"sqrt": "sqrt", "cbrt": "cbrt", "pow": "pow", "exp": "exp", "log": "log", "log2": "log2", "log10": "log10",
	"hypot": "hypot", "mod": "fmod", "sin": "sin", "cos": "cos", "tan": "tan", "asin": "asin", "acos": "acos",
	"atan": "atan", "atan2": "atan2", "floor": "floor", "ceil": "ceil", "round": "round", "trunc": "trunc",
}

// math lowers an operation of `ard/math`. The operations on Float64 are the
// C library's. `min`, `max` and `abs` are a comparison and a choice, made on
// whatever number type the operands are.
func (c *fnCtx) math(e *air.Expr) (Temp, error) {
	payload, _ := e.Payload.(*air.MathExprPayload)
	if payload == nil {
		return NoTemp, fmt.Errorf("native: a math operation with no name")
	}
	args, err := c.exprs(e.Args, nil)
	if err != nil {
		return NoTemp, err
	}
	if name, ok := cMathFuncs[payload.Op]; ok {
		for _, arg := range args {
			if c.typeOf(arg) != c.l.f64 {
				return NoTemp, fmt.Errorf("native: math::%s of a %s", payload.Op, c.typeOf(arg))
			}
		}
		return c.call(name, c.l.f64, args...), nil
	}
	t := c.typeOf(args[0])
	if !t.IsInt() && !t.IsFloat() {
		return NoTemp, fmt.Errorf("native: math::%s of a %s", payload.Op, t)
	}
	result := c.copyOf(args[0])
	replace := func(with Temp) func() error {
		return func() error {
			c.emit(Instr{Op: OpCopy, Dst: result, A: with})
			return nil
		}
	}
	switch payload.Op {
	case "min", "max":
		if len(args) != 2 || c.typeOf(args[1]) != t {
			return NoTemp, fmt.Errorf("native: math::%s takes two numbers of one type", payload.Op)
		}
		better := CmpLt
		if payload.Op == "max" {
			better = CmpGt
		}
		if err := c.ifThen(c.cmp(better, args[1], args[0]), replace(args[1])); err != nil {
			return NoTemp, err
		}
		if t.IsFloat() {
			// What is not a number is the answer wherever it appears, as
			// it is in Go.
			if err := c.ifThen(c.cmp(CmpNe, args[1], args[1]), replace(args[1])); err != nil {
				return NoTemp, err
			}
		}
		return result, nil
	case "abs":
		switch {
		case t == c.l.f64:
			return c.call("fabs", t, args[0]), nil
		case t == c.l.f32:
			return c.call("fabsf", t, args[0]), nil
		case !t.IsSigned():
			return result, nil
		}
		// The smallest value of a signed type has no positive of its own
		// and stays as it is, as in Go and C.
		negated := c.bin(BinSub, c.constInt(t, 0), args[0])
		return result, c.ifThen(c.cmp(CmpLt, args[0], c.constInt(t, 0)), replace(negated))
	}
	return NoTemp, fmt.Errorf("native: unknown math operation %s", payload.Op)
}
