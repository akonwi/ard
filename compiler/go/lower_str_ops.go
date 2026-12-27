package gotarget

import (
	"fmt"
	"go/ast"
	"go/token"

	"github.com/akonwi/ard/compiler/air"
)

// goStrFuncs names the function of Go's strings package behind each
// operation on strings that is a call of it and nothing more.
var goStrFuncs = map[string]string{
	"to_lower": "ToLower", "to_upper": "ToUpper", "split": "Split", "repeat": "Repeat",
	"trim_prefix": "TrimPrefix", "trim_suffix": "TrimSuffix", "join": "Join",
}

// lowerStrOp lowers one of the newer operations on strings: a method of the
// target string, or `Str::join` of a list and a separator.
func (l *lowerer) lowerStrOp(fn air.Function, expr air.Expr) (loweredExpr, error) {
	payload, _ := expr.Payload.(*air.StrOpExprPayload)
	if payload == nil {
		return loweredExpr{}, fmt.Errorf("string operation has no name")
	}
	switch payload.Op {
	case "parse", "format", "pad_start", "pad_end":
		return l.lowerTextOp(fn, expr, payload.Op)
	}
	// The string comes first, then the arguments as written.
	var sources []air.Expr
	if expr.Target != nil {
		sources = append(sources, *expr.Target)
	}
	sources = append(sources, expr.Args...)
	operands := make([]loweredExpr, len(sources))
	for i := range sources {
		lowered, err := l.lowerExpr(fn, sources[i])
		if err != nil {
			return loweredExpr{}, err
		}
		operands[i] = lowered
	}
	var stmts []ast.Stmt
	switch len(operands) {
	case 1:
		stmts = operands[0].stmts
	case 2:
		sequenced, err := l.sequenceOperandPair(&operands[0], &sources[0], &operands[1], sources[1].Type)
		if err != nil {
			return loweredExpr{}, err
		}
		stmts = sequenced
	default:
		return loweredExpr{}, fmt.Errorf("string operation %s takes one or two operands", payload.Op)
	}
	values := make([]ast.Expr, len(operands))
	for i := range operands {
		values[i] = operands[i].expr
	}
	call := func(pkg, name string, args ...ast.Expr) ast.Expr {
		return &ast.CallExpr{Fun: l.qualified(pkg, pkg, name), Args: args}
	}
	if name, ok := goStrFuncs[payload.Op]; ok {
		return loweredExpr{stmts: stmts, expr: call("strings", name, values...)}, nil
	}
	switch payload.Op {
	case "trim_start":
		return loweredExpr{stmts: stmts, expr: call("strings", "TrimLeftFunc", values[0], l.qualified("unicode", "unicode", "IsSpace"))}, nil
	case "trim_end":
		return loweredExpr{stmts: stmts, expr: call("strings", "TrimRightFunc", values[0], l.qualified("unicode", "unicode", "IsSpace"))}, nil
	case "index_of", "last_index_of":
		// The place it was found, or nothing when the search gives -1.
		find := "Index"
		if payload.Op == "last_index_of" {
			find = "LastIndex"
		}
		at, result := l.nextTemp(), l.nextTemp()
		decls, err := l.declareTemp(expr.Type, result)
		if err != nil {
			return loweredExpr{}, err
		}
		stmts = append(stmts, assignTo(l.ident(at), token.DEFINE, call("strings", find, values...)))
		stmts = append(stmts, decls...)
		some, err := l.maybeSomeExpr(expr.Type, l.ident(at))
		if err != nil {
			return loweredExpr{}, err
		}
		// The result is declared as nothing, and is set only when found.
		stmts = append(stmts, &ast.IfStmt{
			Cond: &ast.BinaryExpr{X: l.ident(at), Op: token.GEQ, Y: intLit(0)},
			Body: &ast.BlockStmt{List: []ast.Stmt{assignTo(l.ident(result), token.ASSIGN, some)}},
		})
		return loweredExpr{stmts: stmts, expr: l.ident(result)}, nil
	}
	return loweredExpr{}, fmt.Errorf("unknown string operation %s", payload.Op)
}

// lowerListWrite adds the bytes of a string to a list of bytes:
//
//	list = append(list, text...)
func (l *lowerer) lowerListWrite(fn air.Function, expr air.Expr) (loweredExpr, error) {
	if len(expr.Args) != 1 {
		return loweredExpr{}, fmt.Errorf("list write expects the text to write")
	}
	stmts, list, _, err := l.listTarget(fn, expr, "list write")
	if err != nil {
		return loweredExpr{}, err
	}
	text, err := l.lowerExpr(fn, expr.Args[0])
	if err != nil {
		return loweredExpr{}, err
	}
	stmts = append(stmts, text.stmts...)
	stmts = append(stmts, assignTo(list, token.ASSIGN, &ast.CallExpr{Fun: l.ident("append"), Args: []ast.Expr{list, text.expr}, Ellipsis: token.Pos(1)}))
	return loweredExpr{stmts: stmts, expr: l.ident("nil")}, nil
}

// numberShape says how wide a number type is, whether it has a sign, and
// whether it is a float.
func numberShape(info air.TypeInfo) (bits int, signed, float, ok bool) {
	switch info.Kind {
	case air.TypeInt:
		return 64, true, false, true
	case air.TypeByte:
		return 8, false, false, true
	case air.TypeFloat64:
		return 64, true, true, true
	case air.TypeScalar:
		switch info.Name {
		case "Int8":
			return 8, true, false, true
		case "Int16":
			return 16, true, false, true
		case "Int32":
			return 32, true, false, true
		case "Int64":
			return 64, true, false, true
		case "Uint8":
			return 8, false, false, true
		case "Uint16":
			return 16, false, false, true
		case "Uint32":
			return 32, false, false, true
		case "Uint", "Uint64", "Uintptr":
			return 64, false, false, true
		case "Float32":
			return 32, true, true, true
		}
	}
	return 0, false, false, false
}

// lowerTextOp lowers reading a number from text, writing one as text, and
// padding a string. Each is a function of the runtime package. Every
// operand is worked out into a temporary first, in the order written.
func (l *lowerer) lowerTextOp(fn air.Function, expr air.Expr, op string) (loweredExpr, error) {
	var sources []air.Expr
	if expr.Target != nil {
		sources = append(sources, *expr.Target)
	}
	sources = append(sources, expr.Args...)
	var stmts []ast.Stmt
	values := make([]ast.Expr, len(sources))
	for i := range sources {
		lowered, err := l.lowerExpr(fn, sources[i])
		if err != nil {
			return loweredExpr{}, err
		}
		held := l.nextTemp()
		stmts = append(stmts, lowered.stmts...)
		stmts = append(stmts, assignTo(l.ident(held), token.DEFINE, lowered.expr))
		values[i] = l.ident(held)
	}
	truth := func(b bool) ast.Expr {
		if b {
			return l.ident("true")
		}
		return l.ident("false")
	}
	of := func(name string, typeID air.TypeID) (ast.Expr, error) {
		typ, err := l.goType(typeID)
		if err != nil {
			return nil, err
		}
		return &ast.IndexExpr{X: l.runtimeQualified(name), Index: typ}, nil
	}
	call := func(fun ast.Expr, args ...ast.Expr) (loweredExpr, error) {
		return loweredExpr{stmts: stmts, expr: &ast.CallExpr{Fun: fun, Args: args}}, nil
	}
	switch op {
	case "pad_start", "pad_end":
		if len(values) != 3 {
			return loweredExpr{}, fmt.Errorf("%s takes a width and a fill", op)
		}
		return call(l.runtimeQualified("Pad"), values[0], values[1], values[2], truth(op == "pad_end"))
	case "parse":
		maybe, ok := l.typeInfo(expr.Type)
		if !ok || maybe.Kind != air.TypeMaybe {
			return loweredExpr{}, fmt.Errorf("a number read from text is one that may be absent")
		}
		info, _ := l.typeInfo(maybe.Elem)
		bits, signed, float, ok := numberShape(info)
		if !ok {
			return loweredExpr{}, fmt.Errorf("%s is not read from text", info.Name)
		}
		if float {
			fun, err := of("ParseFloat", maybe.Elem)
			if err != nil {
				return loweredExpr{}, err
			}
			return call(fun, values[0], intLit(bits))
		}
		fun, err := of("ParseInt", maybe.Elem)
		if err != nil {
			return loweredExpr{}, err
		}
		var base ast.Expr = intLit(10)
		if len(values) == 2 {
			base = values[1]
		}
		return call(fun, values[0], base, intLit(bits), truth(signed))
	case "format":
		if len(values) != 2 {
			return loweredExpr{}, fmt.Errorf("a number is written in a base, or with a count of digits")
		}
		info, _ := l.typeInfo(sources[0].Type)
		_, signed, float, ok := numberShape(info)
		if !ok {
			return loweredExpr{}, fmt.Errorf("%s is not written as text", info.Name)
		}
		if float {
			return call(l.runtimeQualified("FormatFloat"), values[0], values[1])
		}
		return call(l.runtimeQualified("FormatInt"), values[0], values[1], truth(signed))
	}
	return loweredExpr{}, fmt.Errorf("unknown text operation %s", op)
}
