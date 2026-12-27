package checker

import (
	"fmt"

	"github.com/akonwi/ard/compiler/parse"
)

// MathModulePath is the module whose operations the compiler supplies.
const MathModulePath = "ard/math"

// MathOps are the operations of `ard/math` on Float64, by how many
// arguments each takes. Every target has each of them.
var MathOps = map[string]int{
	"sqrt": 1, "cbrt": 1, "pow": 2, "exp": 1, "log": 1, "log2": 1, "log10": 1, "hypot": 2, "mod": 2,
	"sin": 1, "cos": 1, "tan": 1, "asin": 1, "acos": 1, "atan": 1, "atan2": 2,
	"floor": 1, "ceil": 1, "round": 1, "trunc": 1,
}

// MathCall is a call to one of the compiler's operations in `ard/math`:
// one of MathOps on Float64, or `min`, `max` or `abs` on any number type.
type MathCall struct {
	Op   string
	Args []Expression
	// Of is the type of the arguments and the result.
	Of Type
}

func (m *MathCall) Type() Type { return m.Of }
func (m *MathCall) String() string {
	return fmt.Sprintf("math::%s(%v)", m.Op, m.Args)
}

// checkMathCall checks a call to `math::name`, or returns false when the
// function is one the module defines in Ard.
func (c *Checker) checkMathCall(s *parse.StaticFunction, name string) (Expression, bool) {
	arity, float := MathOps[name]
	switch name {
	case "min", "max":
		arity = 2
	case "abs":
		arity = 1
	default:
		if !float {
			return nil, false
		}
	}
	args := s.Function.Args
	if len(s.Function.TypeArgs) != 0 {
		c.addInvalidFunctionTypeArguments("math::"+name, 0, len(s.Function.TypeArgs), false, s.GetLocation(), "math::"+name+" does not accept type arguments")
		return nil, true
	}
	if len(args) != arity {
		c.addArgumentCount(fmt.Sprint(arity), len(args), s.GetLocation(), "")
		return nil, true
	}
	for _, arg := range args {
		if arg.Name != "" {
			c.addUnknownNamedArgument(arg.Name, arg.GetLocation(), "math::"+name+" takes its arguments in order")
			return nil, true
		}
	}
	if float {
		checked := make([]Expression, arity)
		for i, arg := range args {
			checked[i] = c.checkExprAs(arg.Value, Float64)
			if checked[i] == nil {
				return nil, true
			}
			if !c.areCompatible(Float64, checked[i].Type()) {
				c.addTypeMismatch(Float64, checked[i].Type(), arg.Value.GetLocation())
				return nil, true
			}
		}
		return &MathCall{Op: name, Args: checked, Of: Float64}, true
	}

	// min, max and abs take any number type. A number written out takes
	// its type from the argument beside it, so that `math::max(0, n)` is
	// of the type of `n`.
	lead := 0
	if arity == 2 && isNumericLiteralNode(args[0].Value) && !isNumericLiteralNode(args[1].Value) {
		lead = 1
	}
	first := c.checkExpr(args[lead].Value)
	if first == nil {
		return nil, true
	}
	of := first.Type()
	if !isNumericScalar(of) || of == Rune {
		c.addDiagnostic(mathOperandDiagnostic{Op: name, Actual: of, Span: c.sourceSpan(args[lead].Value.GetLocation())}.build())
		return nil, true
	}
	checked := make([]Expression, arity)
	checked[lead] = first
	if arity == 2 {
		other := 1 - lead
		checked[other] = c.checkExprAs(args[other].Value, of)
		if checked[other] == nil {
			return nil, true
		}
		if !of.equal(checked[other].Type()) {
			c.addTypeMismatch(of, checked[other].Type(), args[other].Value.GetLocation())
			return nil, true
		}
	}
	return &MathCall{Op: name, Args: checked, Of: of}, true
}
