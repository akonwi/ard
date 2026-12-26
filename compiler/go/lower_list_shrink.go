package gotarget

import (
	"fmt"
	"go/ast"
	"go/token"

	"github.com/akonwi/ard/compiler/air"
)

// The list methods that take an item away or add many at once: pop and
// append.

func (l *lowerer) lenOf(x ast.Expr) ast.Expr {
	return &ast.CallExpr{Fun: l.ident("len"), Args: []ast.Expr{x}}
}

func assignTo(lhs ast.Expr, tok token.Token, rhs ast.Expr) ast.Stmt {
	return &ast.AssignStmt{Lhs: []ast.Expr{lhs}, Tok: tok, Rhs: []ast.Expr{rhs}}
}

// listTarget lowers the list a method changes to an expression that can be
// read and assigned any number of times.
func (l *lowerer) listTarget(fn air.Function, expr air.Expr, method string) ([]ast.Stmt, ast.Expr, air.TypeInfo, error) {
	if expr.Target == nil {
		return nil, nil, air.TypeInfo{}, fmt.Errorf("%s missing target", method)
	}
	info, ok := l.typeInfoThroughReference(expr.Target.Type)
	if !ok || info.Kind != air.TypeList {
		return nil, nil, air.TypeInfo{}, fmt.Errorf("%s target is not a list", method)
	}
	target, err := l.lowerMutationTarget(fn, expr.Target, method)
	if err != nil {
		return nil, nil, air.TypeInfo{}, err
	}
	ops := [1]operand{target}
	stmts, err := l.sequenceOperands(ops[:])
	if err != nil {
		return nil, nil, air.TypeInfo{}, err
	}
	if stmts, err = l.evaluateOnce(stmts, &ops[0]); err != nil {
		return nil, nil, air.TypeInfo{}, err
	}
	return stmts, ops[0].expr, info, nil
}

// lowerListPopPair takes the last item off a list without a Maybe:
//
//	ok := len(list) > 0; if ok { n := len(list)-1; value = list[n]; clear(list[n:]); list = list[:n] }
//
// The slot is cleared so the collector is not kept from what was in it. The
// value is only read when ok is true.
func (l *lowerer) lowerListPopPair(fn air.Function, expr air.Expr, needValue bool) (loweredMaybe, error) {
	stmts, list, info, err := l.listTarget(fn, expr, "list pop")
	if err != nil {
		return loweredMaybe{}, err
	}
	ok, last := l.nextTemp(), l.nextTemp()
	stmts = append(stmts, assignTo(l.ident(ok), token.DEFINE, &ast.BinaryExpr{X: l.lenOf(list), Op: token.GTR, Y: intLit(0)}))
	taken := []ast.Stmt{assignTo(l.ident(last), token.DEFINE, &ast.BinaryExpr{X: l.lenOf(list), Op: token.SUB, Y: intLit(1)})}
	var value ast.Expr
	if needValue && !l.isVoidType(info.Elem) {
		temp := l.nextTemp()
		decls, err := l.declareTemp(info.Elem, temp)
		if err != nil {
			return loweredMaybe{}, err
		}
		stmts = append(stmts, decls...)
		taken = append(taken, assignTo(l.ident(temp), token.ASSIGN, &ast.IndexExpr{X: list, Index: l.ident(last)}))
		value = l.ident(temp)
	}
	taken = append(taken,
		&ast.ExprStmt{X: &ast.CallExpr{Fun: l.ident("clear"), Args: []ast.Expr{&ast.SliceExpr{X: list, Low: l.ident(last)}}}},
		assignTo(list, token.ASSIGN, &ast.SliceExpr{X: list, High: l.ident(last)}),
	)
	stmts = append(stmts, &ast.IfStmt{Cond: l.ident(ok), Body: &ast.BlockStmt{List: taken}})
	return loweredMaybe{stmts: stmts, cond: l.ident(ok), value: value}, nil
}

// lowerListPop takes the last item off a list as a Maybe: nil, or a pointer
// to the item.
func (l *lowerer) lowerListPop(fn air.Function, expr air.Expr) (loweredExpr, error) {
	pair, err := l.lowerListPopPair(fn, expr, true)
	if err != nil {
		return loweredExpr{}, err
	}
	result := l.nextTemp()
	decls, err := l.declareTemp(expr.Type, result)
	if err != nil {
		return loweredExpr{}, err
	}
	stmts := append(pair.stmts, decls...)
	value := pair.value
	if value == nil {
		value = l.voidValueExpr()
	}
	some, err := l.maybeSomeExpr(expr.Type, value)
	if err != nil {
		return loweredExpr{}, err
	}
	stmts = append(stmts, &ast.IfStmt{
		Cond: pair.cond,
		Body: &ast.BlockStmt{List: []ast.Stmt{assignTo(l.ident(result), token.ASSIGN, some)}},
	})
	return loweredExpr{stmts: stmts, expr: l.ident(result)}, nil
}

// lowerListAppend adds a part of another list:
//
//	start, end := 0, len(items); bounds given replace them and are brought
//	in to the other list; if start < end { list = append(list, items[start:end]...) }
func (l *lowerer) lowerListAppend(fn air.Function, expr air.Expr) (loweredExpr, error) {
	if len(expr.Args) != 3 {
		return loweredExpr{}, fmt.Errorf("list append expects a list and two nullable bounds")
	}
	stmts, list, _, err := l.listTarget(fn, expr, "list append")
	if err != nil {
		return loweredExpr{}, err
	}
	// The arguments are evaluated in the order they are written.
	order := expr.ArgOrder()
	if len(order) == 0 {
		order = []int{0, 1, 2}
	}
	temps := make([]string, 3)
	for _, i := range order {
		if i < 0 || i >= len(expr.Args) || temps[i] != "" {
			return loweredExpr{}, fmt.Errorf("list append has invalid argument order %v", order)
		}
		lowered, err := l.lowerExpr(fn, expr.Args[i])
		if err != nil {
			return loweredExpr{}, err
		}
		stmts = append(stmts, lowered.stmts...)
		temps[i] = l.nextTemp()
		value := lowered.expr
		if i == 0 {
			value = l.valueThroughReference(expr.Args[0].Type, value)
		}
		stmts = append(stmts, assignTo(l.ident(temps[i]), token.DEFINE, value))
	}
	for _, temp := range temps {
		if temp == "" {
			return loweredExpr{}, fmt.Errorf("list append argument order omits an argument")
		}
	}
	items := l.ident(temps[0])
	start, end := l.nextTemp(), l.nextTemp()
	given := func(bound string, into string) ast.Stmt {
		return &ast.IfStmt{
			Cond: l.maybeIsSomeExpr(l.ident(bound)),
			Body: &ast.BlockStmt{List: []ast.Stmt{assignTo(l.ident(into), token.ASSIGN, l.maybeValueExpr(l.ident(bound)))}},
		}
	}
	stmts = append(stmts,
		assignTo(l.ident(start), token.DEFINE, intLit(0)),
		given(temps[1], start),
		assignTo(l.ident(end), token.DEFINE, l.lenOf(items)),
		given(temps[2], end),
		&ast.IfStmt{
			Cond: &ast.BinaryExpr{X: l.ident(start), Op: token.LSS, Y: intLit(0)},
			Body: &ast.BlockStmt{List: []ast.Stmt{assignTo(l.ident(start), token.ASSIGN, intLit(0))}},
		},
		&ast.IfStmt{
			Cond: &ast.BinaryExpr{X: l.ident(end), Op: token.GTR, Y: l.lenOf(items)},
			Body: &ast.BlockStmt{List: []ast.Stmt{assignTo(l.ident(end), token.ASSIGN, l.lenOf(items))}},
		},
		&ast.IfStmt{
			Cond: &ast.BinaryExpr{X: l.ident(start), Op: token.LSS, Y: l.ident(end)},
			Body: &ast.BlockStmt{List: []ast.Stmt{assignTo(list, token.ASSIGN, &ast.CallExpr{
				Fun:      l.ident("append"),
				Args:     []ast.Expr{list, &ast.SliceExpr{X: items, Low: l.ident(start), High: l.ident(end)}},
				Ellipsis: 2,
			})}},
		},
	)
	return loweredExpr{stmts: stmts, expr: l.lenOf(list)}, nil
}

// lowerListReserve makes room for more items:
//
//	if count > cap(list)-len(list) { grown := make([]T, len(list), len(list)+count); copy(grown, list); list = grown }
func (l *lowerer) lowerListReserve(fn air.Function, expr air.Expr) (loweredExpr, error) {
	if len(expr.Args) != 1 {
		return loweredExpr{}, fmt.Errorf("list reserve expects a count")
	}
	stmts, list, info, err := l.listTarget(fn, expr, "list reserve")
	if err != nil {
		return loweredExpr{}, err
	}
	elemType, err := l.goType(info.Elem)
	if err != nil {
		return loweredExpr{}, err
	}
	lowered, err := l.lowerExpr(fn, expr.Args[0])
	if err != nil {
		return loweredExpr{}, err
	}
	stmts = append(stmts, lowered.stmts...)
	count, grown := l.nextTemp(), l.nextTemp()
	room := &ast.BinaryExpr{X: &ast.CallExpr{Fun: l.ident("cap"), Args: []ast.Expr{list}}, Op: token.SUB, Y: l.lenOf(list)}
	stmts = append(stmts,
		assignTo(l.ident(count), token.DEFINE, lowered.expr),
		&ast.IfStmt{
			Cond: &ast.BinaryExpr{X: l.ident(count), Op: token.GTR, Y: room},
			Body: &ast.BlockStmt{List: []ast.Stmt{
				assignTo(l.ident(grown), token.DEFINE, &ast.CallExpr{Fun: l.ident("make"), Args: []ast.Expr{
					&ast.ArrayType{Elt: elemType},
					l.lenOf(list),
					&ast.BinaryExpr{X: l.lenOf(list), Op: token.ADD, Y: l.ident(count)},
				}}),
				&ast.ExprStmt{X: &ast.CallExpr{Fun: l.ident("copy"), Args: []ast.Expr{l.ident(grown), list}}},
				assignTo(list, token.ASSIGN, l.ident(grown)),
			}},
		},
	)
	return loweredExpr{stmts: stmts, expr: l.ident("nil")}, nil
}
