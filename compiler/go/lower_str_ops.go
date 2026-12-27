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
