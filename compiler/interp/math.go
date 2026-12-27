package interp

import "math"

// mathOps lists the operations of `ard/math`, each known to the compiled
// program by its place here.
var mathOps = []string{
	"min", "max", "abs",
	"sqrt", "cbrt", "pow", "exp", "log", "log2", "log10", "hypot", "mod",
	"sin", "cos", "tan", "asin", "acos", "atan", "atan2", "floor", "ceil", "round", "trunc",
}

var mathOpIndex = func() map[string]int {
	index := make(map[string]int, len(mathOps))
	for i, name := range mathOps {
		index[name] = i
	}
	return index
}()

// mathOp performs an operation of `ard/math`. b is the second operand, or
// whatever follows the first on the stack when there is none.
func mathOp(name string, floats bool, a, b Value) Value {
	if !floats {
		x, y := a.Num, b.Num
		switch name {
		case "min":
			return IntVal(min(x, y))
		case "max":
			return IntVal(max(x, y))
		}
		// abs. The smallest value has no positive of its own and stays.
		return IntVal(max(x, -x))
	}
	x, y := a.Float(), b.Float()
	switch name {
	case "min":
		return FloatVal(min(x, y))
	case "max":
		return FloatVal(max(x, y))
	case "abs":
		return FloatVal(math.Abs(x))
	case "sqrt":
		return FloatVal(math.Sqrt(x))
	case "cbrt":
		return FloatVal(math.Cbrt(x))
	case "pow":
		return FloatVal(math.Pow(x, y))
	case "exp":
		return FloatVal(math.Exp(x))
	case "log":
		return FloatVal(math.Log(x))
	case "log2":
		return FloatVal(math.Log2(x))
	case "log10":
		return FloatVal(math.Log10(x))
	case "hypot":
		return FloatVal(math.Hypot(x, y))
	case "mod":
		return FloatVal(math.Mod(x, y))
	case "sin":
		return FloatVal(math.Sin(x))
	case "cos":
		return FloatVal(math.Cos(x))
	case "tan":
		return FloatVal(math.Tan(x))
	case "asin":
		return FloatVal(math.Asin(x))
	case "acos":
		return FloatVal(math.Acos(x))
	case "atan":
		return FloatVal(math.Atan(x))
	case "atan2":
		return FloatVal(math.Atan2(x, y))
	case "floor":
		return FloatVal(math.Floor(x))
	case "ceil":
		return FloatVal(math.Ceil(x))
	case "round":
		return FloatVal(math.Round(x))
	}
	return FloatVal(math.Trunc(x))
}
