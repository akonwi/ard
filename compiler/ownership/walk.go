package ownership

import "github.com/akonwi/ard/compiler/air"

// eachChild calls expr for every direct sub-expression of e and block for
// every block nested directly in it.
func eachChild(e *air.Expr, expr func(*air.Expr), block func(*air.Block)) {
	if e == nil {
		return
	}
	if e.Target != nil {
		expr(e.Target)
	}
	for i := range e.Args {
		expr(&e.Args[i])
	}
	switch p := e.Payload.(type) {
	case *air.BinaryExprPayload:
		if p != nil {
			if p.Left != nil {
				expr(p.Left)
			}
			if p.Right != nil {
				expr(p.Right)
			}
		}
	case *air.BlockExprPayload:
		if p != nil {
			block(&p.Body)
		}
	case *air.IfExprPayload:
		if p != nil {
			if p.Condition != nil {
				expr(p.Condition)
			}
			block(&p.Then)
			block(&p.Else)
		}
	case *air.MatchExprPayload:
		if p != nil {
			for i := range p.Arms {
				block(&p.Arms[i].Body)
			}
		}
	case *air.MaybeMatchExprPayload:
		if p != nil {
			block(&p.Some)
			block(&p.None)
		}
	case *air.TryExprPayload:
		if p != nil {
			block(&p.Catch)
		}
	case *air.AggregateExprPayload:
		if p != nil {
			for i := range p.Entries {
				expr(&p.Entries[i].Key)
				expr(&p.Entries[i].Value)
			}
			for i := range p.Fields {
				expr(&p.Fields[i].Value)
			}
		}
	case *air.ForeignExprPayload:
		if p != nil {
			for i := range p.Fields {
				expr(&p.Fields[i].Value)
			}
		}
	case *air.SelectExprPayload:
		if p != nil {
			for i := range p.Cases {
				if p.Cases[i].Channel != nil {
					expr(p.Cases[i].Channel)
				}
				if p.Cases[i].Value != nil {
					expr(p.Cases[i].Value)
				}
				block(&p.Cases[i].Body)
			}
		}
	}
}

// eachResult calls expr for every expression whose value becomes the value of
// e when e is a block, a conditional, or a match, and reports whether e was
// one of those. Other sub-expressions are passed to rest.
func eachResult(e *air.Expr, result func(*air.Block), rest func(*air.Expr)) bool {
	switch p := e.Payload.(type) {
	case *air.BlockExprPayload:
		if p == nil {
			return false
		}
		result(&p.Body)
		return true
	case *air.IfExprPayload:
		if p == nil {
			return false
		}
		if p.Condition != nil {
			rest(p.Condition)
		}
		result(&p.Then)
		result(&p.Else)
		return true
	case *air.MatchExprPayload:
		if p == nil {
			return false
		}
		for i := range e.Args {
			rest(&e.Args[i])
		}
		for i := range p.Arms {
			result(&p.Arms[i].Body)
		}
		return true
	case *air.MaybeMatchExprPayload:
		if p == nil {
			return false
		}
		if e.Target != nil {
			rest(e.Target)
		}
		for i := range e.Args {
			rest(&e.Args[i])
		}
		result(&p.Some)
		result(&p.None)
		return true
	case *air.TryExprPayload:
		if p == nil {
			return false
		}
		if e.Target != nil {
			rest(e.Target)
		}
		for i := range e.Args {
			rest(&e.Args[i])
		}
		result(&p.Catch)
		return true
	}
	return false
}

// wraps reports whether the expression only repackages its operand, so the
// operand's value ends up wherever the expression's value does.
func wraps(kind air.ExprKind) bool {
	switch kind {
	case air.ExprMakeMaybeSome, air.ExprMakeMaybeNew, air.ExprMakeResultOk, air.ExprMakeResultErr,
		air.ExprUnionWrap, air.ExprTraitUpcast, air.ExprTraitRefProject, air.ExprToAny,
		air.ExprInterfaceConversion, air.ExprDiscardingFunctionCoercion:
		return true
	}
	return false
}

// stores reports whether the expression puts its arguments into storage that
// outlives the expression: an aggregate, a collection, or a channel.
func stores(kind air.ExprKind) bool {
	switch kind {
	case air.ExprMakeStruct, air.ExprForeignStructInstance, air.ExprMakeList, air.ExprMakeFixedArray,
		air.ExprMakeMap, air.ExprMakeTuple, air.ExprListPush, air.ExprListPrepend, air.ExprListSet,
		air.ExprMapSet, air.ExprMaybeSet, air.ExprChannelSend:
		return true
	}
	return false
}

// localOf returns the local an ExprLoadLocal reads.
func localOf(e *air.Expr) (air.LocalID, bool) {
	if e == nil || e.Kind != air.ExprLoadLocal {
		return 0, false
	}
	p, ok := e.Payload.(*air.LocalExprPayload)
	if !ok || p == nil {
		return 0, false
	}
	return p.Local, true
}

// placeRoot follows field and element selections down to the expression they
// start from.
func placeRoot(e *air.Expr) *air.Expr {
	for e != nil && (e.Kind == air.ExprGetField || e.Kind == air.ExprTupleElem || e.Kind == air.ExprDeref) && e.Target != nil {
		e = e.Target
	}
	return e
}
