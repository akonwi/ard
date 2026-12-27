package gotarget

import (
	"fmt"
	"go/ast"
	"go/token"

	"github.com/akonwi/ard/compiler/air"
)

// goMathFuncs names the function of Go's math package behind each
// operation of `ard/math` on Float64.
var goMathFuncs = map[string]string{
	"sqrt": "Sqrt", "cbrt": "Cbrt", "pow": "Pow", "exp": "Exp", "log": "Log", "log2": "Log2", "log10": "Log10",
	"hypot": "Hypot", "mod": "Mod", "sin": "Sin", "cos": "Cos", "tan": "Tan", "asin": "Asin", "acos": "Acos",
	"atan": "Atan", "atan2": "Atan2", "floor": "Floor", "ceil": "Ceil", "round": "Round", "trunc": "Trunc",
}

// lowerMath lowers an operation of `ard/math`. The operations on Float64
// are Go's own. `min` and `max` are Go's builtins, which take any ordered
// type. `abs` of a float is math.Abs; of an integer it is the larger of the
// number and its negation, which for the smallest value of a signed type
// is that value again, as it is in Go and C.
func (l *lowerer) lowerMath(fn air.Function, expr air.Expr) (loweredExpr, error) {
	payload, _ := expr.Payload.(*air.MathExprPayload)
	if payload == nil {
		return loweredExpr{}, fmt.Errorf("math operation has no name")
	}
	args := make([]loweredExpr, len(expr.Args))
	for i := range expr.Args {
		arg, err := l.lowerExpr(fn, expr.Args[i])
		if err != nil {
			return loweredExpr{}, err
		}
		args[i] = arg
	}
	var stmts []ast.Stmt
	switch len(args) {
	case 1:
		stmts = args[0].stmts
	case 2:
		sequenced, err := l.sequenceOperandPair(&args[0], &expr.Args[0], &args[1], expr.Args[1].Type)
		if err != nil {
			return loweredExpr{}, err
		}
		stmts = sequenced
	default:
		return loweredExpr{}, fmt.Errorf("math::%s takes one or two numbers", payload.Op)
	}
	call := func(fun ast.Expr, operands ...ast.Expr) loweredExpr {
		return loweredExpr{stmts: stmts, expr: &ast.CallExpr{Fun: fun, Args: operands}}
	}
	if name, ok := goMathFuncs[payload.Op]; ok {
		operands := make([]ast.Expr, len(args))
		for i := range args {
			operands[i] = args[i].expr
		}
		return call(l.qualified("math", "math", name), operands...), nil
	}
	info, ok := l.typeInfo(expr.Type)
	if !ok {
		return loweredExpr{}, fmt.Errorf("math::%s has no type", payload.Op)
	}
	switch payload.Op {
	case "min", "max":
		return call(l.ident(payload.Op), args[0].expr, args[1].expr), nil
	case "abs":
		typ, err := l.goType(expr.Type)
		if err != nil {
			return loweredExpr{}, err
		}
		switch {
		case info.Kind == air.TypeFloat64:
			return call(l.qualified("math", "math", "Abs"), args[0].expr), nil
		case info.Kind == air.TypeScalar && info.Name == "Float32":
			wide := &ast.CallExpr{Fun: l.ident("float64"), Args: []ast.Expr{args[0].expr}}
			return call(typ, &ast.CallExpr{Fun: l.qualified("math", "math", "Abs"), Args: []ast.Expr{wide}}), nil
		}
		// The operand is read twice, so it is held first.
		held := l.nextTemp()
		stmts = append(stmts, assignTo(l.ident(held), token.DEFINE, args[0].expr))
		return call(l.ident("max"), l.ident(held), &ast.UnaryExpr{Op: token.SUB, X: l.ident(held)}), nil
	}
	return loweredExpr{}, fmt.Errorf("unknown math operation %s", payload.Op)
}
