package gotarget

import (
	"fmt"
	"go/ast"
	"go/token"

	"github.com/akonwi/ard/compiler/air"
)

// maybeCallSink captures the raw Go call expression produced by lowerCall,
// lowerCallClosure, lowerTraitCall, lowerForeignCall, or lowerForeignMethodCall
// when the callee already returns the (T, bool) (or bool for Void?) ABI shape.
// This lets callers consume the call directly without first packing it into
// runtime.Maybe[T] and without duplicating argument/receiver lowering logic.
type maybeCallSink struct {
	allowUnexported bool
	ok              bool
	stmts           []ast.Stmt
	call            *ast.CallExpr
	isVoidElem      bool
}

func (l *lowerer) takeMaybeCallSink() *maybeCallSink {
	sink := l.maybeCallSink
	l.maybeCallSink = nil
	return sink
}

func (s *maybeCallSink) tryCapture(l *lowerer, exprType, returnType air.TypeID, stmts []ast.Stmt, call *ast.CallExpr) (loweredExpr, bool) {
	if s == nil {
		return loweredExpr{}, false
	}
	if !validTypeID(l.program, exprType) || !validTypeID(l.program, returnType) {
		return loweredExpr{}, false
	}
	info := l.program.Types[exprType-1]
	retInfo := l.program.Types[returnType-1]
	if info.Kind != air.TypeMaybe || retInfo.Kind != air.TypeMaybe {
		return loweredExpr{}, false
	}
	if l.isVoidType(info.Elem) != l.isVoidType(retInfo.Elem) || l.layoutDiffers(exprType, returnType) {
		return loweredExpr{}, false
	}
	if !s.allowUnexported && l.typeUsesUnexportedGoName(exprType) {
		return loweredExpr{}, false
	}
	s.ok = true
	s.stmts = stmts
	s.call = call
	s.isVoidElem = l.isVoidType(info.Elem)
	return loweredExpr{}, true
}

// loweredMaybe represents a Maybe[T] expression lowered without allocating a
// runtime.Maybe[T] wrapper. value may ONLY be evaluated when cond is true.
type loweredMaybe struct {
	stmts []ast.Stmt
	cond  ast.Expr
	value ast.Expr // nil when needValue is false or element type is Void
}

func negateBoolExpr(cond ast.Expr) ast.Expr {
	switch c := cond.(type) {
	case *ast.Ident, *ast.CallExpr, *ast.SelectorExpr:
		return &ast.UnaryExpr{Op: token.NOT, X: c}
	case *ast.UnaryExpr:
		if c.Op == token.NOT {
			return c.X
		}
	case *ast.BinaryExpr:
		if c.Op == token.EQL {
			return &ast.BinaryExpr{X: c.X, Op: token.NEQ, Y: c.Y}
		}
		if c.Op == token.NEQ {
			return &ast.BinaryExpr{X: c.X, Op: token.EQL, Y: c.Y}
		}
	}
	return &ast.UnaryExpr{Op: token.NOT, X: &ast.ParenExpr{X: cond}}
}

// lowerListAtBounds lowers a bounds-checked list access to setup statements,
// an in-bounds condition, and the indexed element expression (safe only when
// inBounds is true).
func (l *lowerer) lowerListAtBounds(fn air.Function, expr air.Expr) (stmts []ast.Stmt, inBounds ast.Expr, elem ast.Expr, err error) {
	if expr.Target == nil {
		return nil, nil, nil, fmt.Errorf("list at missing target")
	}
	if len(expr.Args) != 1 {
		return nil, nil, nil, fmt.Errorf("list at expects one arg")
	}
	target, err := l.lowerExpr(fn, *expr.Target)
	if err != nil {
		return nil, nil, nil, err
	}
	index, err := l.lowerExpr(fn, expr.Args[0])
	if err != nil {
		return nil, nil, nil, err
	}
	stmts, err = l.sequenceOperandPair(&target, expr.Target, &index, expr.Args[0].Type)
	if err != nil {
		return nil, nil, nil, err
	}
	sliceTemp := l.nextTemp()
	indexTemp := l.nextTemp()
	stmts = append(stmts,
		&ast.AssignStmt{Lhs: []ast.Expr{l.ident(sliceTemp)}, Tok: token.DEFINE, Rhs: []ast.Expr{l.valueThroughReference(expr.Target.Type, target.expr)}},
		&ast.AssignStmt{Lhs: []ast.Expr{l.ident(indexTemp)}, Tok: token.DEFINE, Rhs: []ast.Expr{index.expr}},
	)
	inBounds = &ast.BinaryExpr{
		X:  &ast.BinaryExpr{X: l.ident(indexTemp), Op: token.GEQ, Y: &ast.BasicLit{Kind: token.INT, Value: "0"}},
		Op: token.LAND,
		Y:  &ast.BinaryExpr{X: l.ident(indexTemp), Op: token.LSS, Y: &ast.CallExpr{Fun: l.ident("len"), Args: []ast.Expr{l.ident(sliceTemp)}}},
	}
	elem = &ast.IndexExpr{X: l.ident(sliceTemp), Index: l.ident(indexTemp)}
	return stmts, inBounds, elem, nil
}

// lowerMapGetLookup lowers a map lookup's receiver and key in ADR 0079 order
// and returns the Go index expression `m[k]`.
func (l *lowerer) lowerMapGetLookup(fn air.Function, expr air.Expr) (stmts []ast.Stmt, lookup ast.Expr, err error) {
	if expr.Target == nil || len(expr.Args) != 1 {
		return nil, nil, fmt.Errorf("map get expects target and one arg")
	}
	target, err := l.lowerExpr(fn, *expr.Target)
	if err != nil {
		return nil, nil, err
	}
	key, err := l.lowerMapKeyArg(fn, expr.Target.Type, expr.Args[0])
	if err != nil {
		return nil, nil, err
	}
	stmts, err = l.sequenceOperandPair(&target, expr.Target, &key, l.mapKeyArgType(expr.Target.Type, expr.Args[0]))
	if err != nil {
		return nil, nil, err
	}
	lookup = &ast.IndexExpr{X: l.valueThroughReference(expr.Target.Type, target.expr), Index: key.expr}
	return stmts, lookup, nil
}

// lowerCheckedSliceBounds lowers a bounds-checked string or list slice into
// setup statements (evaluating the target and bounds in ADR 0079 order without
// boxing Maybe bounds when avoidable), an in-bounds condition, and the slice
// expression (safe only when inBounds is true).
func (l *lowerer) lowerCheckedSliceBounds(fn air.Function, expr air.Expr, capToLength bool) (stmts []ast.Stmt, inBounds ast.Expr, slice ast.Expr, err error) {
	if expr.Target == nil || len(expr.Args) != 2 {
		return nil, nil, nil, fmt.Errorf("checked slice expects a target and two nullable bounds")
	}
	target, err := l.lowerExpr(fn, *expr.Target)
	if err != nil {
		return nil, nil, nil, err
	}
	stmts = append([]ast.Stmt{}, target.stmts...)
	sourceTemp := l.nextTemp()
	stmts = append(stmts, &ast.AssignStmt{
		Lhs: []ast.Expr{l.ident(sourceTemp)}, Tok: token.DEFINE,
		Rhs: []ast.Expr{l.valueThroughReference(expr.Target.Type, target.expr)},
	})

	startTemp := l.nextTemp()
	endTemp := l.nextTemp()
	stmts = append(stmts,
		&ast.AssignStmt{Lhs: []ast.Expr{l.ident(startTemp)}, Tok: token.DEFINE, Rhs: []ast.Expr{&ast.BasicLit{Kind: token.INT, Value: "0"}}},
		&ast.AssignStmt{Lhs: []ast.Expr{l.ident(endTemp)}, Tok: token.DEFINE, Rhs: []ast.Expr{&ast.CallExpr{Fun: l.ident("len"), Args: []ast.Expr{l.ident(sourceTemp)}}}},
	)
	boundTargets := []string{startTemp, endTemp}

	argOrder := []int(nil)
	if payload := expr.CallPayload(); payload != nil {
		argOrder = payload.ArgOrder
	}
	if len(argOrder) == 0 {
		argOrder = []int{0, 1}
	}
	seen := [2]bool{}
	for _, i := range argOrder {
		if i < 0 || i >= len(expr.Args) || seen[i] {
			return nil, nil, nil, fmt.Errorf("checked slice has invalid argument order %v", argOrder)
		}
		seen[i] = true
		dest := l.ident(boundTargets[i])
		arg := expr.Args[i]
		if m, ok, err := l.tryLowerMaybePair(fn, arg, true); err != nil {
			return nil, nil, nil, err
		} else if ok {
			stmts = append(stmts, m.stmts...)
			switch arg.Kind {
			case air.ExprMakeMaybeNone:
				// Leave startTemp=0 / endTemp=len(sourceTemp).
			case air.ExprMakeMaybeSome:
				stmts = append(stmts, &ast.AssignStmt{Lhs: []ast.Expr{dest}, Tok: token.ASSIGN, Rhs: []ast.Expr{m.value}})
			default:
				stmts = append(stmts, &ast.IfStmt{
					Cond: m.cond,
					Body: &ast.BlockStmt{List: []ast.Stmt{&ast.AssignStmt{Lhs: []ast.Expr{dest}, Tok: token.ASSIGN, Rhs: []ast.Expr{m.value}}}},
				})
			}
			continue
		}
		lowered, err := l.lowerExpr(fn, arg)
		if err != nil {
			return nil, nil, nil, err
		}
		stmts = append(stmts, lowered.stmts...)
		boundTemp := l.nextTemp()
		stmts = append(stmts,
			&ast.AssignStmt{Lhs: []ast.Expr{l.ident(boundTemp)}, Tok: token.DEFINE, Rhs: []ast.Expr{lowered.expr}},
			&ast.IfStmt{
				Cond: l.maybeIsSomeExpr(l.ident(boundTemp)),
				Body: &ast.BlockStmt{List: []ast.Stmt{&ast.AssignStmt{
					Lhs: []ast.Expr{dest}, Tok: token.ASSIGN,
					Rhs: []ast.Expr{l.maybeValueExpr(l.ident(boundTemp))},
				}}},
			},
		)
	}
	if !seen[0] || !seen[1] {
		return nil, nil, nil, fmt.Errorf("checked slice argument order omits a bound")
	}

	sliceExpr := &ast.SliceExpr{
		X:    l.ident(sourceTemp),
		Low:  l.ident(startTemp),
		High: l.ident(endTemp),
	}
	if capToLength {
		sliceExpr.Max = l.ident(endTemp)
		sliceExpr.Slice3 = true
	}
	inBounds = &ast.BinaryExpr{
		X: &ast.BinaryExpr{
			X:  &ast.BinaryExpr{X: l.ident(startTemp), Op: token.GEQ, Y: &ast.BasicLit{Kind: token.INT, Value: "0"}},
			Op: token.LAND,
			Y:  &ast.BinaryExpr{X: l.ident(startTemp), Op: token.LEQ, Y: l.ident(endTemp)},
		},
		Op: token.LAND,
		Y:  &ast.BinaryExpr{X: l.ident(endTemp), Op: token.LEQ, Y: &ast.CallExpr{Fun: l.ident("len"), Args: []ast.Expr{l.ident(sourceTemp)}}},
	}
	return stmts, inBounds, sliceExpr, nil
}

// tryLowerMaybeCall attempts to lower a call expression directly to its raw
// (T, bool) / bool Go call expression. If the call cannot be captured (e.g.
// layout adaptation or writeback), boxed holds its already-lowered Maybe value
// so the caller does not lower the call twice.
func (l *lowerer) tryLowerMaybeCall(fn air.Function, expr air.Expr, allowUnexported bool) (sink maybeCallSink, boxed loweredExpr, err error) {
	sink.allowUnexported = allowUnexported
	prev := l.maybeCallSink
	l.maybeCallSink = &sink
	defer func() { l.maybeCallSink = prev }()

	switch expr.Kind {
	case air.ExprCall:
		var declared air.TypeID
		boxed, declared, err = l.lowerCall(fn, expr)
		if err == nil && !sink.ok && declared != air.NoType {
			boxed.stmts, boxed.expr, err = l.adaptLayout(boxed.stmts, boxed.expr, expr.Type, declared, false)
		}
	case air.ExprCallClosure:
		boxed, err = l.lowerCallClosure(fn, expr)
	case air.ExprCallTrait:
		boxed, err = l.lowerTraitCall(fn, expr)
	case air.ExprForeignCall:
		boxed, err = l.lowerForeignCall(fn, expr)
	case air.ExprForeignMethodCall:
		boxed, err = l.lowerForeignMethodCall(fn, expr)
	default:
		l.maybeCallSink = prev
		return maybeCallSink{}, loweredExpr{}, nil
	}
	if err != nil {
		return maybeCallSink{}, loweredExpr{}, err
	}
	return sink, boxed, nil
}

// tryLowerMaybePair lowers supported Maybe-producing expressions directly into
// (stmts, cond, value) without materializing runtime.Maybe[T]. When needValue
// is false (e.g. is_some / is_none), value is left nil and discarded values
// are not bound to temporaries.
func (l *lowerer) tryLowerMaybePair(fn air.Function, expr air.Expr, needValue bool) (loweredMaybe, bool, error) {
	if !validTypeID(l.program, expr.Type) {
		return loweredMaybe{}, false, nil
	}
	info := l.program.Types[expr.Type-1]
	if info.Kind != air.TypeMaybe || l.typeUsesUnexportedGoName(expr.Type) {
		return loweredMaybe{}, false, nil
	}
	if ul, ok := l.unboxedLocalForExpr(expr); ok && ul.kind == unboxedMaybe {
		var val ast.Expr
		if needValue {
			if ul.isVoid {
				val = l.voidValueExpr()
			} else {
				val = l.ident(ul.valName)
			}
		}
		return loweredMaybe{cond: l.ident(ul.tagName), value: val}, true, nil
	}
	switch expr.Kind {
	case air.ExprMakeMaybeNone:
		var val ast.Expr
		if needValue && !l.isVoidType(info.Elem) {
			var err error
			val, err = l.selfTypedZeroValueExpr(info.Elem)
			if err != nil {
				return loweredMaybe{}, false, err
			}
		}
		return loweredMaybe{cond: l.ident("false"), value: val}, true, nil
	case air.ExprMakeMaybeSome:
		if expr.Target == nil {
			return loweredMaybe{}, false, fmt.Errorf("maybe some missing target")
		}
		if l.isVoidType(info.Elem) {
			target, err := l.lowerExpr(fn, *expr.Target)
			if err != nil {
				return loweredMaybe{}, false, err
			}
			return loweredMaybe{stmts: l.appendVoidValueEval(target.stmts, target.expr), cond: l.ident("true")}, true, nil
		}
		target, err := l.lowerExprWithExpectedType(fn, *expr.Target, info.Elem)
		if err != nil {
			return loweredMaybe{}, false, err
		}
		if l.isVoidType(expr.Target.Type) || isVoidExpr(target.expr) {
			target = l.materializeVoidValue(target)
		}
		if !needValue {
			return loweredMaybe{stmts: l.appendVoidValueEval(target.stmts, target.expr), cond: l.ident("true")}, true, nil
		}
		return loweredMaybe{stmts: target.stmts, cond: l.ident("true"), value: target.expr}, true, nil
	case air.ExprStrAt:
		stmts, call, elemTypeID, err := l.lowerStrAtCall(fn, expr)
		if err != nil {
			return loweredMaybe{}, false, err
		}
		if elemTypeID == air.NoType {
			return loweredMaybe{}, false, nil
		}
		okTemp := l.nextTemp()
		if !needValue || l.isVoidType(elemTypeID) {
			stmts = append(stmts, &ast.AssignStmt{
				Lhs: []ast.Expr{l.ident("_"), l.ident(okTemp)},
				Tok: token.DEFINE,
				Rhs: []ast.Expr{call},
			})
			return loweredMaybe{stmts: stmts, cond: l.ident(okTemp)}, true, nil
		}
		valueTemp := l.nextTemp()
		stmts = append(stmts, &ast.AssignStmt{
			Lhs: []ast.Expr{l.ident(valueTemp), l.ident(okTemp)},
			Tok: token.DEFINE,
			Rhs: []ast.Expr{call},
		})
		value := ast.Expr(l.ident(valueTemp))
		if validTypeID(l.program, elemTypeID) && l.program.Types[elemTypeID-1].Kind == air.TypeStr {
			value = &ast.CallExpr{Fun: l.ident("string"), Args: []ast.Expr{value}}
		}
		return loweredMaybe{stmts: stmts, cond: l.ident(okTemp), value: value}, true, nil
	case air.ExprListAtChecked:
		stmts, inBounds, elem, err := l.lowerListAtBounds(fn, expr)
		if err != nil {
			return loweredMaybe{}, false, err
		}
		if !needValue {
			elem = nil
		}
		return loweredMaybe{stmts: stmts, cond: inBounds, value: elem}, true, nil
	case air.ExprListPop:
		pair, err := l.lowerListPopPair(fn, expr, needValue)
		return pair, err == nil, err
	case air.ExprMapGet:
		stmts, lookup, err := l.lowerMapGetLookup(fn, expr)
		if err != nil {
			return loweredMaybe{}, false, err
		}
		okTemp := l.nextTemp()
		if !needValue || l.isVoidType(info.Elem) {
			stmts = append(stmts, &ast.AssignStmt{
				Lhs: []ast.Expr{l.ident("_"), l.ident(okTemp)},
				Tok: token.DEFINE,
				Rhs: []ast.Expr{lookup},
			})
			return loweredMaybe{stmts: stmts, cond: l.ident(okTemp)}, true, nil
		}
		valueTemp := l.nextTemp()
		stmts = append(stmts, &ast.AssignStmt{
			Lhs: []ast.Expr{l.ident(valueTemp), l.ident(okTemp)},
			Tok: token.DEFINE,
			Rhs: []ast.Expr{lookup},
		})
		return loweredMaybe{stmts: stmts, cond: l.ident(okTemp), value: l.ident(valueTemp)}, true, nil
	case air.ExprStrSlice, air.ExprListSlice:
		stmts, inBounds, sliceExpr, err := l.lowerCheckedSliceBounds(fn, expr, expr.Kind == air.ExprListSlice)
		if err != nil {
			return loweredMaybe{}, false, err
		}
		if !needValue {
			sliceExpr = nil
		}
		return loweredMaybe{stmts: stmts, cond: inBounds, value: sliceExpr}, true, nil
	case air.ExprCall, air.ExprCallClosure, air.ExprCallTrait, air.ExprForeignCall, air.ExprForeignMethodCall:
		sink, boxed, err := l.tryLowerMaybeCall(fn, expr, false)
		if err != nil {
			return loweredMaybe{}, false, err
		}
		if !sink.ok {
			targetTemp := l.nextTemp()
			stmts, err := l.initializeTemp(boxed.stmts, expr.Type, targetTemp, boxed.expr)
			if err != nil {
				return loweredMaybe{}, false, err
			}
			targetExpr := l.ident(targetTemp)
			var val ast.Expr
			if needValue && !l.isVoidType(info.Elem) {
				val = l.maybeValueExpr(targetExpr)
			}
			return loweredMaybe{stmts: stmts, cond: l.maybeIsSomeExpr(targetExpr), value: val}, true, nil
		}
		stmts := append([]ast.Stmt{}, sink.stmts...)
		okTemp := l.nextTemp()
		if sink.isVoidElem {
			stmts = append(stmts, &ast.AssignStmt{
				Lhs: []ast.Expr{l.ident(okTemp)},
				Tok: token.DEFINE,
				Rhs: []ast.Expr{sink.call},
			})
			return loweredMaybe{stmts: stmts, cond: l.ident(okTemp)}, true, nil
		}
		if !needValue {
			stmts = append(stmts, &ast.AssignStmt{
				Lhs: []ast.Expr{l.ident("_"), l.ident(okTemp)},
				Tok: token.DEFINE,
				Rhs: []ast.Expr{sink.call},
			})
			return loweredMaybe{stmts: stmts, cond: l.ident(okTemp)}, true, nil
		}
		valueTemp := l.nextTemp()
		stmts = append(stmts, &ast.AssignStmt{
			Lhs: []ast.Expr{l.ident(valueTemp), l.ident(okTemp)},
			Tok: token.DEFINE,
			Rhs: []ast.Expr{sink.call},
		})
		return loweredMaybe{stmts: stmts, cond: l.ident(okTemp), value: l.ident(valueTemp)}, true, nil
	default:
		return loweredMaybe{}, false, nil
	}
}

// lowerMaybeABIReturn emits return statements for an expression whose enclosing
// function returns a Maybe using the idiomatic (T, bool) (or bool for Void?) ABI.
func (l *lowerer) lowerMaybeABIReturn(fn air.Function, expr air.Expr, returnType air.TypeID) ([]ast.Stmt, error) {
	info := l.program.Types[returnType-1]
	if ul, ok := l.unboxedLocalForExpr(expr); ok && ul.kind == unboxedMaybe && expr.Type == returnType {
		if ul.isVoid {
			return []ast.Stmt{&ast.ReturnStmt{Results: []ast.Expr{l.ident(ul.tagName)}}}, nil
		}
		zero, err := l.maybeABIZeroValue(info)
		if err != nil {
			return nil, err
		}
		return []ast.Stmt{
			&ast.IfStmt{
				Cond: &ast.UnaryExpr{Op: token.NOT, X: l.ident(ul.tagName)},
				Body: &ast.BlockStmt{List: []ast.Stmt{&ast.ReturnStmt{Results: []ast.Expr{zero, l.ident("false")}}}},
			},
			&ast.ReturnStmt{Results: []ast.Expr{l.ident(ul.valName), l.ident("true")}},
		}, nil
	}
	switch expr.Kind {
	case air.ExprMakeMaybeSome:
		if expr.Target == nil {
			return nil, fmt.Errorf("maybe some missing target")
		}
		if l.isVoidType(info.Elem) {
			value, err := l.lowerExpr(fn, *expr.Target)
			if err != nil {
				return nil, err
			}
			return append(l.appendVoidValueEval(value.stmts, value.expr), &ast.ReturnStmt{Results: []ast.Expr{l.ident("true")}}), nil
		}
		value, err := l.lowerExprWithExpectedType(fn, *expr.Target, info.Elem)
		if err != nil {
			return nil, err
		}
		return append(value.stmts, &ast.ReturnStmt{Results: []ast.Expr{value.expr, l.ident("true")}}), nil
	case air.ExprMakeMaybeNone:
		if l.isVoidType(info.Elem) {
			return []ast.Stmt{&ast.ReturnStmt{Results: []ast.Expr{l.ident("false")}}}, nil
		}
		zero, err := l.maybeABIZeroValue(info)
		if err != nil {
			return nil, err
		}
		return []ast.Stmt{&ast.ReturnStmt{Results: []ast.Expr{zero, l.ident("false")}}}, nil
	case air.ExprMatch:
		if expr.Type == returnType {
			return l.lowerMatchIntoABIReturn(fn, expr, returnType)
		}
	case air.ExprIf:
		if expr.Type == returnType {
			return l.lowerIfIntoABIReturn(fn, expr, returnType)
		}
	case air.ExprListAtChecked:
		if expr.Type == returnType {
			stmts, inBounds, elem, err := l.lowerListAtBounds(fn, expr)
			if err != nil {
				return nil, err
			}
			zero, err := l.maybeABIZeroValue(info)
			if err != nil {
				return nil, err
			}
			return append(stmts, &ast.IfStmt{
				Cond: inBounds,
				Body: &ast.BlockStmt{List: []ast.Stmt{&ast.ReturnStmt{Results: []ast.Expr{elem, l.ident("true")}}}},
				Else: &ast.BlockStmt{List: []ast.Stmt{&ast.ReturnStmt{Results: []ast.Expr{zero, l.ident("false")}}}},
			}), nil
		}
	case air.ExprMapGet:
		if expr.Type == returnType && !l.isVoidType(info.Elem) {
			stmts, lookup, err := l.lowerMapGetLookup(fn, expr)
			if err != nil {
				return nil, err
			}
			valueTemp := l.nextTemp()
			okTemp := l.nextTemp()
			stmts = append(stmts,
				&ast.AssignStmt{
					Lhs: []ast.Expr{l.ident(valueTemp), l.ident(okTemp)},
					Tok: token.DEFINE,
					Rhs: []ast.Expr{lookup},
				},
				&ast.ReturnStmt{Results: []ast.Expr{l.ident(valueTemp), l.ident(okTemp)}},
			)
			return stmts, nil
		}
	case air.ExprStrAt:
		if expr.Type == returnType {
			stmts, call, elemTypeID, err := l.lowerStrAtCall(fn, expr)
			if err != nil {
				return nil, err
			}
			if elemTypeID == air.NoType {
				return nil, nil
			}
			if validTypeID(l.program, elemTypeID) && l.program.Types[elemTypeID-1].Kind == air.TypeStr {
				valueTemp := l.nextTemp()
				okTemp := l.nextTemp()
				return append(stmts,
					&ast.AssignStmt{Lhs: []ast.Expr{l.ident(valueTemp), l.ident(okTemp)}, Tok: token.DEFINE, Rhs: []ast.Expr{call}},
					&ast.IfStmt{
						Cond: l.ident(okTemp),
						Body: &ast.BlockStmt{List: []ast.Stmt{&ast.ReturnStmt{Results: []ast.Expr{&ast.CallExpr{Fun: l.ident("string"), Args: []ast.Expr{l.ident(valueTemp)}}, l.ident("true")}}}},
					},
					&ast.ReturnStmt{Results: []ast.Expr{&ast.BasicLit{Kind: token.STRING, Value: `""`}, l.ident("false")}},
				), nil
			}
			return append(stmts, &ast.ReturnStmt{Results: []ast.Expr{call}}), nil
		}
	case air.ExprStrSlice, air.ExprListSlice:
		if expr.Type == returnType {
			stmts, inBounds, sliceExpr, err := l.lowerCheckedSliceBounds(fn, expr, expr.Kind == air.ExprListSlice)
			if err != nil {
				return nil, err
			}
			zero, err := l.maybeABIZeroValue(info)
			if err != nil {
				return nil, err
			}
			return append(stmts, &ast.IfStmt{
				Cond: inBounds,
				Body: &ast.BlockStmt{List: []ast.Stmt{&ast.ReturnStmt{Results: []ast.Expr{sliceExpr, l.ident("true")}}}},
				Else: &ast.BlockStmt{List: []ast.Stmt{&ast.ReturnStmt{Results: []ast.Expr{zero, l.ident("false")}}}},
			}), nil
		}
	case air.ExprCall, air.ExprCallClosure, air.ExprCallTrait, air.ExprForeignCall, air.ExprForeignMethodCall:
		if expr.Type == returnType {
			sink, boxed, err := l.tryLowerMaybeCall(fn, expr, true)
			if err != nil {
				return nil, err
			}
			if sink.ok {
				stmts := append([]ast.Stmt{}, sink.stmts...)
				return append(stmts, &ast.ReturnStmt{Results: []ast.Expr{sink.call}}), nil
			}
			stmts := append([]ast.Stmt{}, boxed.stmts...)
			returnStmts, err := l.returnPackedABIValue(returnType, boxed.expr)
			if err != nil {
				return nil, err
			}
			return append(stmts, returnStmts...), nil
		}
	}
	value, err := l.lowerExprWithExpectedType(fn, expr, returnType)
	if err != nil {
		return nil, err
	}
	stmts := append([]ast.Stmt{}, value.stmts...)
	returnStmts, err := l.returnPackedABIValue(returnType, value.expr)
	if err != nil {
		return nil, err
	}
	return append(stmts, returnStmts...), nil
}

func (l *lowerer) lowerABIReturnBlock(fn air.Function, block air.Block, returnType air.TypeID) ([]ast.Stmt, error) {
	sourceFile := l.moduleSourceFile(fn.Module)
	stmts := []ast.Stmt{}
	for _, stmt := range block.Stmts {
		lowered, err := l.lowerStmt(fn, stmt)
		if err != nil {
			return nil, err
		}
		l.recordStmtLines(lowered, sourceFile, stmt.Pos)
		stmts = append(stmts, lowered...)
	}
	if block.Result != nil {
		resultStart := len(stmts)
		ret, err := l.lowerABIReturn(fn, *block.Result, returnType)
		if err != nil {
			return nil, err
		}
		stmts = append(stmts, ret...)
		l.recordStmtLines(stmts[resultStart:], sourceFile, block.ResultPos)
	}
	return stmts, nil
}

func (l *lowerer) lowerIfIntoABIReturn(fn air.Function, expr air.Expr, returnType air.TypeID) ([]ast.Stmt, error) {
	payload := expr.IfPayload()
	if payload == nil || payload.Condition == nil {
		return nil, fmt.Errorf("if expression missing condition payload")
	}
	condition, err := l.lowerExpr(fn, *payload.Condition)
	if err != nil {
		return nil, err
	}
	thenBody, err := l.lowerABIReturnBlock(fn, payload.Then, returnType)
	if err != nil {
		return nil, err
	}
	elseBody, err := l.lowerABIReturnBlock(fn, payload.Else, returnType)
	if err != nil {
		return nil, err
	}
	return append(condition.stmts, &ast.IfStmt{
		Cond: condition.expr,
		Body: &ast.BlockStmt{List: thenBody},
		Else: elseOf(elseBody),
	}), nil
}

// lowerStrAtCall lowers a Maybe-returning Str.at(index) call to ard.StrAt(s, index)
// so callers avoid allocating []rune(s). It returns elemTypeID == air.NoType
// without lowering operands when expr.Type is not a Maybe.
func (l *lowerer) lowerStrAtCall(fn air.Function, expr air.Expr) ([]ast.Stmt, ast.Expr, air.TypeID, error) {
	if !validTypeID(l.program, expr.Type) || l.program.Types[expr.Type-1].Kind != air.TypeMaybe {
		return nil, nil, air.NoType, nil
	}
	if expr.Target == nil {
		return nil, nil, air.NoType, fmt.Errorf("str at missing target")
	}
	if len(expr.Args) != 1 {
		return nil, nil, air.NoType, fmt.Errorf("str at expects one arg")
	}
	target, err := l.lowerExpr(fn, *expr.Target)
	if err != nil {
		return nil, nil, air.NoType, err
	}
	index, err := l.lowerExpr(fn, expr.Args[0])
	if err != nil {
		return nil, nil, air.NoType, err
	}
	stmts, err := l.sequenceOperandPair(&target, expr.Target, &index, expr.Args[0].Type)
	if err != nil {
		return nil, nil, air.NoType, err
	}
	call := &ast.CallExpr{Fun: l.runtimeQualified("StrAt"), Args: []ast.Expr{target.expr, index.expr}}
	return stmts, call, l.program.Types[expr.Type-1].Elem, nil
}
