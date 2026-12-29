package gotarget

import (
	"fmt"
	"go/ast"
	"go/token"

	"github.com/akonwi/ard/compiler/air"
)

// resultCallSink captures the raw Go call expression produced by lowerCall,
// lowerCallClosure, lowerTraitCall, lowerForeignCall, or lowerForeignMethodCall
// when the callee already returns the (T, error) or error ABI shape. This lets
// callers consume the call directly without first packing it into
// runtime.Result[T, E] and without duplicating argument/receiver lowering.
type resultCallSink struct {
	allowUnexported bool
	ok              bool
	stmts           []ast.Stmt
	call            *ast.CallExpr
	isVoidValue     bool // true when callee returns just `error`
	isBuiltinErr    bool // true when expr's error type is Go `error` (else Str)
}

func (l *lowerer) takeResultCallSink() *resultCallSink {
	sink := l.resultCallSink
	l.resultCallSink = nil
	return sink
}

func (s *resultCallSink) tryCapture(l *lowerer, exprType, returnType air.TypeID, stmts []ast.Stmt, call *ast.CallExpr) (loweredExpr, bool) {
	if s == nil {
		return loweredExpr{}, false
	}
	if !validTypeID(l.program, exprType) || !validTypeID(l.program, returnType) {
		return loweredExpr{}, false
	}
	info := l.program.Types[exprType-1]
	retInfo := l.program.Types[returnType-1]
	if info.Kind != air.TypeResult || retInfo.Kind != air.TypeResult {
		return loweredExpr{}, false
	}
	if !l.resultUsesGoErrorABI(exprType) || !l.resultUsesGoErrorABI(returnType) {
		return loweredExpr{}, false
	}
	if l.isVoidType(info.Value) != l.isVoidType(retInfo.Value) || l.layoutDiffers(exprType, returnType) {
		return loweredExpr{}, false
	}
	if _, spread := l.abiSpreadTuple(retInfo.Value); spread {
		return loweredExpr{}, false
	}
	if !s.allowUnexported && l.typeUsesUnexportedGoName(exprType) {
		return loweredExpr{}, false
	}
	s.ok = true
	s.stmts = stmts
	s.call = call
	s.isVoidValue = l.isVoidType(info.Value)
	s.isBuiltinErr = l.isBuiltinErrorType(info.Error)
	return loweredExpr{}, true
}

// loweredResult represents a Result[T, E] expression lowered without
// allocating a runtime.Result[T, E] wrapper.
// value may ONLY be evaluated when okCond is true.
// errExpr and rawErr may ONLY be evaluated when okCond is false.
type loweredResult struct {
	stmts   []ast.Stmt
	okCond  ast.Expr
	value   ast.Expr // nil when !needValue or Void value
	errExpr ast.Expr // nil when !needErr; converted via .Error() when E is Str
	rawErr  ast.Expr // non-nil when backed by a Go `error` local (for zero-cost try propagation)
}

// tryLowerResultCall attempts to lower a call expression directly to its raw
// (T, error) / error Go call expression. If the call cannot be captured, boxed
// holds its already-lowered Result value so the caller does not lower twice.
func (l *lowerer) tryLowerResultCall(fn air.Function, expr air.Expr, allowUnexported bool) (sink resultCallSink, boxed loweredExpr, err error) {
	sink.allowUnexported = allowUnexported
	prev := l.resultCallSink
	l.resultCallSink = &sink
	defer func() { l.resultCallSink = prev }()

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
		l.resultCallSink = prev
		return resultCallSink{}, loweredExpr{}, nil
	}
	if err != nil {
		return resultCallSink{}, loweredExpr{}, err
	}
	return sink, boxed, nil
}

// tryLowerResultPair lowers supported Result-producing expressions directly
// into (stmts, okCond, value, errExpr, rawErr) without materializing
// runtime.Result[T, E].
func (l *lowerer) tryLowerResultPair(fn air.Function, expr air.Expr, needValue, needErr bool) (loweredResult, bool, error) {
	if !validTypeID(l.program, expr.Type) {
		return loweredResult{}, false, nil
	}
	info := l.program.Types[expr.Type-1]
	if info.Kind != air.TypeResult || !l.resultUsesGoErrorABI(expr.Type) || l.typeUsesUnexportedGoName(expr.Type) {
		return loweredResult{}, false, nil
	}
	if ul, ok := l.unboxedLocalForExpr(expr); ok && ul.kind == unboxedResult {
		var val, errVal ast.Expr
		if needValue {
			if ul.isVoid {
				val = l.voidValueExpr()
			} else {
				val = l.ident(ul.valName)
			}
		}
		if needErr {
			if ul.isBuiltinErr {
				errVal = l.ident(ul.tagName)
			} else {
				errVal = &ast.CallExpr{Fun: &ast.SelectorExpr{X: l.ident(ul.tagName), Sel: l.ident("Error")}}
			}
		}
		return loweredResult{
			okCond:  &ast.BinaryExpr{X: l.ident(ul.tagName), Op: token.EQL, Y: l.ident("nil")},
			value:   val,
			errExpr: errVal,
			rawErr:  l.ident(ul.tagName),
		}, true, nil
	}
	switch expr.Kind {
	case air.ExprMakeResultOk:
		if expr.Target == nil {
			return loweredResult{}, false, fmt.Errorf("result ok missing target")
		}
		if l.isVoidType(info.Value) {
			target, err := l.lowerExpr(fn, *expr.Target)
			if err != nil {
				return loweredResult{}, false, err
			}
			var val, errVal ast.Expr
			if needValue {
				val = l.voidValueExpr()
			}
			if needErr {
				errVal, err = l.selfTypedZeroValueExpr(info.Error)
				if err != nil {
					return loweredResult{}, false, err
				}
			}
			return loweredResult{stmts: l.appendVoidValueEval(target.stmts, target.expr), okCond: l.ident("true"), value: val, errExpr: errVal}, true, nil
		}
		target, err := l.lowerExprWithExpectedType(fn, *expr.Target, info.Value)
		if err != nil {
			return loweredResult{}, false, err
		}
		if l.isVoidType(expr.Target.Type) || isVoidExpr(target.expr) {
			target = l.materializeVoidValue(target)
		}
		var errVal ast.Expr
		if needErr {
			errVal, err = l.selfTypedZeroValueExpr(info.Error)
			if err != nil {
				return loweredResult{}, false, err
			}
		}
		if !needValue {
			return loweredResult{stmts: l.appendVoidValueEval(target.stmts, target.expr), okCond: l.ident("true"), errExpr: errVal}, true, nil
		}
		return loweredResult{stmts: target.stmts, okCond: l.ident("true"), value: target.expr, errExpr: errVal}, true, nil
	case air.ExprMakeResultErr:
		if expr.Target == nil {
			return loweredResult{}, false, fmt.Errorf("result err missing target")
		}
		errTarget, err := l.lowerExprWithExpectedType(fn, *expr.Target, info.Error)
		if err != nil {
			return loweredResult{}, false, err
		}
		var val ast.Expr
		if needValue {
			if l.isVoidType(info.Value) {
				val = l.voidValueExpr()
			} else {
				val, err = l.selfTypedZeroValueExpr(info.Value)
				if err != nil {
					return loweredResult{}, false, err
				}
			}
		}
		if !needErr {
			return loweredResult{stmts: l.appendVoidValueEval(errTarget.stmts, errTarget.expr), okCond: l.ident("false"), value: val}, true, nil
		}
		return loweredResult{stmts: errTarget.stmts, okCond: l.ident("false"), value: val, errExpr: errTarget.expr}, true, nil
	case air.ExprCall, air.ExprCallClosure, air.ExprCallTrait, air.ExprForeignCall, air.ExprForeignMethodCall:
		sink, boxed, err := l.tryLowerResultCall(fn, expr, false)
		if err != nil {
			return loweredResult{}, false, err
		}
		if !sink.ok {
			targetTemp := l.nextTemp()
			stmts, err := l.initializeTemp(boxed.stmts, expr.Type, targetTemp, boxed.expr)
			if err != nil {
				return loweredResult{}, false, err
			}
			targetExpr := l.ident(targetTemp)
			var val, errVal ast.Expr
			if needValue {
				if l.isVoidType(info.Value) {
					val = l.voidValueExpr()
				} else {
					val = selectorExpr(targetExpr, "Value")
				}
			}
			if needErr {
				errVal = selectorExpr(targetExpr, "Err")
			}
			return loweredResult{stmts: stmts, okCond: selectorExpr(targetExpr, "Ok"), value: val, errExpr: errVal}, true, nil
		}
		stmts := append([]ast.Stmt{}, sink.stmts...)
		errTemp := l.nextTemp()
		var valueTemp string
		if sink.isVoidValue {
			stmts = append(stmts, &ast.AssignStmt{
				Lhs: []ast.Expr{l.ident(errTemp)},
				Tok: token.DEFINE,
				Rhs: []ast.Expr{sink.call},
			})
		} else if !needValue {
			stmts = append(stmts, &ast.AssignStmt{
				Lhs: []ast.Expr{l.ident("_"), l.ident(errTemp)},
				Tok: token.DEFINE,
				Rhs: []ast.Expr{sink.call},
			})
		} else {
			valueTemp = l.nextTemp()
			stmts = append(stmts, &ast.AssignStmt{
				Lhs: []ast.Expr{l.ident(valueTemp), l.ident(errTemp)},
				Tok: token.DEFINE,
				Rhs: []ast.Expr{sink.call},
			})
		}
		var val, errVal ast.Expr
		if needValue {
			if sink.isVoidValue {
				val = l.voidValueExpr()
			} else {
				val = l.ident(valueTemp)
			}
		}
		if needErr {
			if sink.isBuiltinErr {
				errVal = l.ident(errTemp)
			} else {
				errVal = &ast.CallExpr{Fun: &ast.SelectorExpr{X: l.ident(errTemp), Sel: l.ident("Error")}}
			}
		}
		return loweredResult{
			stmts:   stmts,
			okCond:  &ast.BinaryExpr{X: l.ident(errTemp), Op: token.EQL, Y: l.ident("nil")},
			value:   val,
			errExpr: errVal,
			rawErr:  l.ident(errTemp),
		}, true, nil
	default:
		return loweredResult{}, false, nil
	}
}

// lowerResultABIReturn emits return statements for an expression whose
// enclosing function returns a Result using the idiomatic (T, error) or error ABI.
func (l *lowerer) lowerResultABIReturn(fn air.Function, expr air.Expr, returnType air.TypeID) ([]ast.Stmt, error) {
	info := l.program.Types[returnType-1]
	_, spread := l.abiSpreadTuple(info.Value)
	canUnbox := l.resultUsesGoErrorABI(returnType) && !spread
	if canUnbox {
		if ul, ok := l.unboxedLocalForExpr(expr); ok && ul.kind == unboxedResult && expr.Type == returnType {
			if ul.isVoid {
				return []ast.Stmt{&ast.ReturnStmt{Results: []ast.Expr{l.ident(ul.tagName)}}}, nil
			}
			zeros, err := l.abiZeroValues(info.Value)
			if err != nil {
				return nil, err
			}
			return []ast.Stmt{
				&ast.IfStmt{
					Cond: &ast.BinaryExpr{X: l.ident(ul.tagName), Op: token.NEQ, Y: l.ident("nil")},
					Body: &ast.BlockStmt{List: []ast.Stmt{&ast.ReturnStmt{Results: append(zeros, l.ident(ul.tagName))}}},
				},
				&ast.ReturnStmt{Results: []ast.Expr{l.ident(ul.valName), l.ident("nil")}},
			}, nil
		}
	}
	switch expr.Kind {
	case air.ExprMakeResultOk:
		if expr.Target == nil {
			return nil, fmt.Errorf("result ok missing target")
		}
		if l.isVoidType(info.Value) {
			value, err := l.lowerExpr(fn, *expr.Target)
			if err != nil {
				return nil, err
			}
			return append(l.appendVoidValueEval(value.stmts, value.expr), &ast.ReturnStmt{Results: []ast.Expr{l.ident("nil")}}), nil
		}
		stmts, results, err := l.lowerABISuccessValue(fn, *expr.Target, info.Value)
		if err != nil {
			return nil, err
		}
		return append(stmts, &ast.ReturnStmt{Results: append(results, l.ident("nil"))}), nil
	case air.ExprMakeResultErr:
		if expr.Target == nil {
			return nil, fmt.Errorf("result err missing target")
		}
		errValue, err := l.lowerExprWithExpectedType(fn, *expr.Target, info.Error)
		if err != nil {
			return nil, err
		}
		errExpr := l.goErrorValueExpr(info.Error, errValue.expr)
		zeros, err := l.abiZeroValues(info.Value)
		if err != nil {
			return nil, err
		}
		return append(errValue.stmts, &ast.ReturnStmt{Results: append(zeros, errExpr)}), nil
	case air.ExprMatch:
		if canUnbox && expr.Type == returnType {
			return l.lowerMatchIntoABIReturn(fn, expr, returnType)
		}
	case air.ExprIf:
		if canUnbox && expr.Type == returnType {
			return l.lowerIfIntoABIReturn(fn, expr, returnType)
		}
	case air.ExprCall, air.ExprCallClosure, air.ExprCallTrait, air.ExprForeignCall, air.ExprForeignMethodCall:
		if canUnbox && expr.Type == returnType {
			sink, boxed, err := l.tryLowerResultCall(fn, expr, true)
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
