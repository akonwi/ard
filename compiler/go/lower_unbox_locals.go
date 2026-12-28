package gotarget

import (
	"fmt"
	"go/ast"
	"go/token"

	"github.com/akonwi/ard/compiler/air"
)

type unboxedLocalKind uint8

const (
	unboxedNone unboxedLocalKind = iota
	unboxedMaybe
	unboxedResult
)

type unboxedLocal struct {
	kind         unboxedLocalKind
	valName      string
	tagName      string // okName (bool) for Maybe, errName (error) for Result
	isVoid       bool   // Elem is Void (Maybe) or Value is Void (Result)
	isRef        bool   // true for `&mut Maybe<T>` locals initialized from a FreshValue
	elemID       air.TypeID
	errID        air.TypeID
	isBuiltinErr bool
}

// unboxedLocalForExpr returns the unboxed local referenced directly by expr
// (`x` for value locals, `*x` for `&mut Maybe<T>` ref locals).
func (l *lowerer) unboxedLocalForExpr(expr air.Expr) (unboxedLocal, bool) {
	if len(l.unboxedLocals) == 0 {
		return unboxedLocal{}, false
	}
	if expr.Kind == air.ExprLoadLocal {
		if payload := expr.LocalPayload(); payload != nil {
			if ul, ok := l.unboxedLocals[payload.Local]; ok && !ul.isRef {
				return ul, true
			}
		}
		return unboxedLocal{}, false
	}
	if expr.Kind == air.ExprDeref && expr.Target != nil && expr.Target.Kind == air.ExprLoadLocal {
		if payload := expr.Target.LocalPayload(); payload != nil {
			if ul, ok := l.unboxedLocals[payload.Local]; ok && ul.isRef {
				return ul, true
			}
		}
	}
	return unboxedLocal{}, false
}

// analyzeUnboxedLocals finds non-parameter, non-captured Maybe and Go-ABI
// Result locals that are never passed, stored, compared, or otherwise required
// as a boxed runtime.Maybe / runtime.Result value.
func (l *lowerer) analyzeUnboxedLocals(fn air.Function) map[air.LocalID]unboxedLocal {
	if len(fn.Locals) == 0 {
		return nil
	}
	candidates := map[air.LocalID]unboxedLocal{}
	paramCount := len(fn.Signature.Params)
	captured := map[air.LocalID]bool{}
	for _, c := range fn.Captures {
		captured[c.Local] = true
	}

	for _, local := range fn.Locals {
		if int(local.ID) < paramCount || captured[local.ID] {
			continue
		}
		if !validTypeID(l.program, local.Type) {
			continue
		}
		info := l.program.Types[local.Type-1]
		switch info.Kind {
		case air.TypeMaybe:
			if l.typeUsesUnexportedGoName(local.Type) {
				continue
			}
			prefix := fmt.Sprintf("_unbox_%d_", local.ID)
			candidates[local.ID] = unboxedLocal{
				kind:    unboxedMaybe,
				valName: prefix + "val",
				tagName: prefix + "ok",
				isVoid:  l.isVoidType(info.Elem),
				elemID:  info.Elem,
			}
		case air.TypeResult:
			if !l.resultUsesGoErrorABI(local.Type) || l.typeUsesUnexportedGoName(local.Type) {
				continue
			}
			if _, spread := l.abiSpreadTuple(info.Value); spread {
				continue
			}
			prefix := fmt.Sprintf("_unbox_%d_", local.ID)
			candidates[local.ID] = unboxedLocal{
				kind:         unboxedResult,
				valName:      prefix + "val",
				tagName:      prefix + "err",
				isVoid:       l.isVoidType(info.Value),
				elemID:       info.Value,
				errID:        info.Error,
				isBuiltinErr: l.isBuiltinErrorType(info.Error),
			}
		case air.TypeReference:
			if !validTypeID(l.program, info.Elem) || l.typeUsesUnexportedGoName(info.Elem) {
				continue
			}
			elemInfo := l.program.Types[info.Elem-1]
			if elemInfo.Kind != air.TypeMaybe {
				continue
			}
			prefix := fmt.Sprintf("_unbox_%d_", local.ID)
			candidates[local.ID] = unboxedLocal{
				kind:    unboxedMaybe,
				valName: prefix + "val",
				tagName: prefix + "ok",
				isVoid:  l.isVoidType(elemInfo.Elem),
				isRef:   true,
				elemID:  elemInfo.Elem,
			}
		}
	}
	if len(candidates) == 0 {
		return nil
	}

	disqualify := func(id air.LocalID) {
		delete(candidates, id)
	}
	// Track direct reads of a candidate local inside another local's write so
	// we can propagate disqualification if the destination is not unboxed.
	type copyEdge struct {
		dst air.LocalID
		src air.LocalID
	}
	var copyEdges []copyEdge
	writes := map[air.LocalID]int{}
	isRefInitializedFromFresh := map[air.LocalID]bool{}

	var checkExpr func(expr air.Expr, pos exprPosition)
	var checkBlock func(block air.Block, tailReturnType air.TypeID)

	directLocal := func(expr air.Expr) (air.LocalID, bool, bool) {
		if expr.Kind == air.ExprLoadLocal {
			if p := expr.LocalPayload(); p != nil {
				return p.Local, false, true
			}
		}
		if expr.Kind == air.ExprDeref && expr.Target != nil && expr.Target.Kind == air.ExprLoadLocal {
			if p := expr.Target.LocalPayload(); p != nil {
				return p.Local, true, true
			}
		}
		return 0, false, false
	}

	isCandidateUse := func(id air.LocalID, isDeref bool) bool {
		ul, ok := candidates[id]
		if !ok {
			return false
		}
		return ul.isRef == isDeref
	}

	checkExpr = func(expr air.Expr, pos exprPosition) {
		switch expr.Kind {
		case air.ExprMakeClosure:
			if p := expr.CallPayload(); p != nil {
				for _, cid := range p.CaptureLocals {
					disqualify(cid)
				}
			}
		case air.ExprLoadLocal:
			if p := expr.LocalPayload(); p != nil {
				if ul, ok := candidates[p.Local]; ok {
					if ul.isRef || !pos.allowDirectRead {
						disqualify(p.Local)
					}
				}
			}
			return
		case air.ExprDeref:
			if expr.Target != nil && expr.Target.Kind == air.ExprLoadLocal {
				if p := expr.Target.LocalPayload(); p != nil {
					if ul, ok := candidates[p.Local]; ok {
						if !ul.isRef || !pos.allowDirectRead {
							disqualify(p.Local)
						}
						return
					}
				}
			}
		case air.ExprMaybeIsSome, air.ExprMaybeIsNone, air.ExprMaybeOr, air.ExprMaybeExpect, air.ExprTryMaybe, air.ExprMatchMaybe:
			if expr.Target != nil {
				if id, isDeref, ok := directLocal(*expr.Target); ok && isCandidateUse(id, isDeref) && candidates[id].kind == unboxedMaybe {
					// Safe consumer read.
				} else {
					checkExpr(*expr.Target, exprPosition{})
				}
			}
			for _, arg := range expr.Args {
				checkExpr(arg, exprPosition{})
			}
			if p := expr.MaybeMatchPayload(); p != nil {
				disqualify(p.SomeLocal)
				checkBlock(p.Some, air.NoType)
				checkBlock(p.None, air.NoType)
			}
			if p := expr.TryPayload(); p != nil {
				disqualify(p.CatchLocal)
				checkBlock(p.Catch, air.NoType)
			}
			return
		case air.ExprResultIsOk, air.ExprResultIsErr, air.ExprResultOr, air.ExprResultExpect, air.ExprResultExpectErr, air.ExprTryResult:
			if expr.Target != nil {
				if id, isDeref, ok := directLocal(*expr.Target); ok && isCandidateUse(id, isDeref) && candidates[id].kind == unboxedResult {
					// Safe consumer read.
				} else {
					checkExpr(*expr.Target, exprPosition{})
				}
			}
			for _, arg := range expr.Args {
				checkExpr(arg, exprPosition{})
			}
			if p := expr.TryPayload(); p != nil {
				disqualify(p.CatchLocal)
				checkBlock(p.Catch, air.NoType)
			}
			return
		case air.ExprStrSlice, air.ExprListSlice:
			if expr.Target != nil {
				checkExpr(*expr.Target, exprPosition{})
			}
			for _, arg := range expr.Args {
				if id, isDeref, ok := directLocal(arg); ok && isCandidateUse(id, isDeref) && candidates[id].kind == unboxedMaybe {
					continue
				}
				checkExpr(arg, exprPosition{})
			}
			return
		case air.ExprMakeListSized:
			for _, arg := range expr.Args {
				if id, isDeref, ok := directLocal(arg); ok && isCandidateUse(id, isDeref) && candidates[id].kind == unboxedMaybe {
					continue
				}
				checkExpr(arg, exprPosition{})
			}
			return
		case air.ExprMatch:
			if len(expr.Args) == 1 {
				if id, isDeref, ok := directLocal(expr.Args[0]); ok && isCandidateUse(id, isDeref) {
					if payload := expr.MatchPayload(); payload != nil && l.matchCanUnboxSubject0(payload, candidates[id].kind) {
						for _, arm := range payload.Arms {
							for _, b := range arm.Bindings {
								disqualify(b.Local)
							}
							checkBlock(arm.Body, pos.returnType)
						}
						return
					}
					disqualify(id)
				}
			}
			for _, arg := range expr.Args {
				checkExpr(arg, exprPosition{})
			}
			if payload := expr.MatchPayload(); payload != nil {
				for _, arm := range payload.Arms {
					for _, b := range arm.Bindings {
						disqualify(b.Local)
					}
					checkBlock(arm.Body, pos.returnType)
				}
			}
			return
		case air.ExprIf:
			if p := expr.IfPayload(); p != nil {
				if p.Condition != nil {
					checkExpr(*p.Condition, exprPosition{})
				}
				checkBlock(p.Then, pos.returnType)
				checkBlock(p.Else, pos.returnType)
			}
			return
		}

		// Generic child traversal (conservative: direct reads disqualified).
		if expr.Target != nil {
			checkExpr(*expr.Target, exprPosition{})
		}
		for _, arg := range expr.Args {
			checkExpr(arg, exprPosition{})
		}
		switch p := expr.Payload.(type) {
		case *air.AggregateExprPayload:
			for _, e := range p.Entries {
				checkExpr(e.Key, exprPosition{})
				checkExpr(e.Value, exprPosition{})
			}
			for _, f := range p.Fields {
				checkExpr(f.Value, exprPosition{})
			}
		case *air.ForeignExprPayload:
			for _, f := range p.Fields {
				checkExpr(f.Value, exprPosition{})
			}
		case *air.BinaryExprPayload:
			if p.Left != nil {
				checkExpr(*p.Left, exprPosition{})
			}
			if p.Right != nil {
				checkExpr(*p.Right, exprPosition{})
			}
		case *air.BlockExprPayload:
			checkBlock(p.Body, pos.returnType)
		case *air.SelectExprPayload:
			for _, c := range p.Cases {
				if c.HasBind {
					disqualify(c.BindLocal)
				}
				if c.Channel != nil {
					checkExpr(*c.Channel, exprPosition{})
				}
				if c.Value != nil {
					checkExpr(*c.Value, exprPosition{})
				}
				checkBlock(c.Body, air.NoType)
			}
		}
	}

	checkStmt := func(stmt air.Stmt) {
		switch stmt.Kind {
		case air.StmtLet:
			writes[stmt.Local]++
			ul, isCand := candidates[stmt.Local]
			if isCand && ul.isRef {
				if stmt.Value != nil && stmt.Value.Kind == air.ExprMutRef && stmt.Value.Target != nil {
					if rp := stmt.Value.ReferencePayload(); rp != nil && rp.Mode == air.FreshValue {
						if writes[stmt.Local] == 1 {
							isRefInitializedFromFresh[stmt.Local] = true
							checkExpr(*stmt.Value.Target, exprPosition{})
							return
						}
					}
				}
				disqualify(stmt.Local)
			}
			if stmt.Value != nil {
				if id, isDeref, ok := directLocal(*stmt.Value); ok && isCandidateUse(id, isDeref) && isCand && !ul.isRef && fn.Locals[stmt.Local].Type == stmt.Value.Type {
					copyEdges = append(copyEdges, copyEdge{dst: stmt.Local, src: id})
				} else {
					checkExpr(*stmt.Value, exprPosition{})
				}
			}
		case air.StmtAssign:
			if ul, isCand := candidates[stmt.Local]; isCand && ul.isRef {
				disqualify(stmt.Local)
			}
			if stmt.Value != nil {
				if id, isDeref, ok := directLocal(*stmt.Value); ok && isCandidateUse(id, isDeref) {
					if ul, isCand := candidates[stmt.Local]; isCand && !ul.isRef && fn.Locals[stmt.Local].Type == stmt.Value.Type {
						copyEdges = append(copyEdges, copyEdge{dst: stmt.Local, src: id})
					} else {
						disqualify(id)
					}
				} else {
					checkExpr(*stmt.Value, exprPosition{})
				}
			}
		case air.StmtSetPointee:
			if stmt.Target != nil && stmt.Target.Kind == air.ExprLoadLocal {
				if p := stmt.Target.LocalPayload(); p != nil {
					if ul, isCand := candidates[p.Local]; isCand && ul.isRef {
						if stmt.Value != nil {
							if id, isDeref, ok := directLocal(*stmt.Value); ok && isCandidateUse(id, isDeref) && fn.Locals[p.Local].Type == stmt.Value.Type {
								copyEdges = append(copyEdges, copyEdge{dst: p.Local, src: id})
							} else {
								checkExpr(*stmt.Value, exprPosition{})
							}
						}
						return
					}
				}
			}
			if stmt.Target != nil {
				checkExpr(*stmt.Target, exprPosition{})
			}
			if stmt.Value != nil {
				checkExpr(*stmt.Value, exprPosition{})
			}
		case air.StmtForMap:
			disqualify(stmt.Local)
			disqualify(stmt.ValueLocal)
			if stmt.Target != nil {
				checkExpr(*stmt.Target, exprPosition{})
			}
			checkBlock(stmt.Body, air.NoType)
		case air.StmtWhile:
			if stmt.Condition != nil {
				checkExpr(*stmt.Condition, exprPosition{})
			}
			checkBlock(stmt.Body, air.NoType)
		case air.StmtDefer:
			if stmt.Expr != nil {
				checkExpr(*stmt.Expr, exprPosition{})
			}
			checkBlock(stmt.Body, air.NoType)
		default:
			if stmt.Target != nil {
				checkExpr(*stmt.Target, exprPosition{})
			}
			if stmt.Value != nil {
				checkExpr(*stmt.Value, exprPosition{})
			}
			if stmt.Expr != nil {
				checkExpr(*stmt.Expr, exprPosition{})
			}
			if stmt.Condition != nil {
				checkExpr(*stmt.Condition, exprPosition{})
			}
			checkBlock(stmt.Body, air.NoType)
		}
	}

	checkBlock = func(block air.Block, tailReturnType air.TypeID) {
		for _, s := range block.Stmts {
			checkStmt(s)
		}
		if block.Result != nil {
			pos := exprPosition{}
			if tailReturnType != air.NoType && l.usesABIResultReturn(tailReturnType) && block.Result.Type == tailReturnType {
				if id, isDeref, ok := directLocal(*block.Result); ok && isCandidateUse(id, isDeref) {
					return
				}
				pos.returnType = tailReturnType
			}
			checkExpr(*block.Result, pos)
		}
	}

	checkBlock(fn.Body, fn.Signature.Return)

	for id, ul := range candidates {
		if ul.isRef && !isRefInitializedFromFresh[id] {
			delete(candidates, id)
		}
	}

	// Propagate disqualification through local-to-local copies.
	changed := true
	for changed {
		changed = false
		for _, e := range copyEdges {
			if _, srcOk := candidates[e.src]; srcOk {
				if _, dstOk := candidates[e.dst]; !dstOk {
					delete(candidates, e.src)
					changed = true
				}
			}
		}
	}
	if len(candidates) == 0 {
		return nil
	}
	return candidates
}

type exprPosition struct {
	allowDirectRead bool
	returnType      air.TypeID
}

func (l *lowerer) matchCanUnboxSubject0(payload *air.MatchExprPayload, kind unboxedLocalKind) bool {
	isSub0 := func(id air.MatchVarID) bool {
		if id < 0 || int(id) >= len(payload.Vars) {
			return false
		}
		v := payload.Vars[id]
		return v.Source == air.MatchVarSubject && v.Index == 0
	}
	for _, v := range payload.Vars {
		if v.Source != air.MatchVarSubject && isSub0(v.Parent) {
			switch kind {
			case unboxedMaybe:
				if v.Source != air.MatchVarMaybeSome {
					return false
				}
			case unboxedResult:
				if v.Source != air.MatchVarResultOk && v.Source != air.MatchVarResultErr {
					return false
				}
			}
		}
	}
	valid := true
	air.WalkDecision(&payload.Tree, func(d *air.Decision) {
		if d.Kind != air.DecisionSwitch || !isSub0(d.Var) {
			return
		}
		for _, c := range d.Cases {
			switch kind {
			case unboxedMaybe:
				if c.Test.Kind != air.MatchTestMaybeSome && c.Test.Kind != air.MatchTestMaybeNone {
					valid = false
				}
			case unboxedResult:
				if c.Test.Kind != air.MatchTestResultOk && c.Test.Kind != air.MatchTestResultErr {
					valid = false
				}
			}
		}
	})
	if !valid {
		return false
	}
	for _, arm := range payload.Arms {
		for _, b := range arm.Bindings {
			if isSub0(b.Var) {
				return false
			}
		}
	}
	return true
}

func (l *lowerer) lowerUnboxedLocalWrite(fn air.Function, local air.LocalID, ul unboxedLocal, value air.Expr, isLet bool) ([]ast.Stmt, error) {
	out := []ast.Stmt{}
	if isLet && !l.declaredLocals[local] {
		if !ul.isVoid {
			elemType, err := l.goType(ul.elemID)
			if err != nil {
				return nil, err
			}
			out = append(out, &ast.DeclStmt{Decl: &ast.GenDecl{
				Tok:   token.VAR,
				Specs: []ast.Spec{&ast.ValueSpec{Names: []*ast.Ident{l.ident(ul.valName)}, Type: elemType}},
			}})
		}
		tagType := l.ident("bool")
		if ul.kind == unboxedResult {
			tagType = l.ident("error")
		}
		out = append(out, &ast.DeclStmt{Decl: &ast.GenDecl{
			Tok:   token.VAR,
			Specs: []ast.Spec{&ast.ValueSpec{Names: []*ast.Ident{l.ident(ul.tagName)}, Type: tagType}},
		}})
		l.declaredLocals[local] = true
	}

	if isLet && ul.isRef {
		value = *value.Target
	}

	var assignStmts []ast.Stmt
	switch ul.kind {
	case unboxedMaybe:
		if m, ok, err := l.tryLowerMaybePair(fn, value, !ul.isVoid); err != nil {
			return nil, err
		} else if ok {
			assignStmts = append(assignStmts, m.stmts...)
			if isLet && value.Kind == air.ExprMakeMaybeNone {
				// Zero-initialized by var declarations above.
			} else if ul.isVoid {
				assignStmts = append(assignStmts, &ast.AssignStmt{
					Lhs: []ast.Expr{l.ident(ul.tagName)},
					Tok: token.ASSIGN,
					Rhs: []ast.Expr{m.cond},
				})
			} else if value.Kind == air.ExprMakeMaybeNone {
				zero, err := l.selfTypedZeroValueExpr(ul.elemID)
				if err != nil {
					return nil, err
				}
				assignStmts = append(assignStmts, &ast.AssignStmt{
					Lhs: []ast.Expr{l.ident(ul.valName), l.ident(ul.tagName)},
					Tok: token.ASSIGN,
					Rhs: []ast.Expr{zero, l.ident("false")},
				})
			} else if _, srcUnboxed := l.unboxedLocalForExpr(value); value.Kind == air.ExprMakeMaybeSome || srcUnboxed {
				assignStmts = append(assignStmts, &ast.AssignStmt{
					Lhs: []ast.Expr{l.ident(ul.valName), l.ident(ul.tagName)},
					Tok: token.ASSIGN,
					Rhs: []ast.Expr{m.value, m.cond},
				})
			} else {
				zero, err := l.selfTypedZeroValueExpr(ul.elemID)
				if err != nil {
					return nil, err
				}
				assignStmts = append(assignStmts, &ast.IfStmt{
					Cond: m.cond,
					Body: &ast.BlockStmt{List: []ast.Stmt{&ast.AssignStmt{
						Lhs: []ast.Expr{l.ident(ul.valName), l.ident(ul.tagName)},
						Tok: token.ASSIGN,
						Rhs: []ast.Expr{m.value, l.ident("true")},
					}}},
					Else: &ast.BlockStmt{List: []ast.Stmt{&ast.AssignStmt{
						Lhs: []ast.Expr{l.ident(ul.valName), l.ident(ul.tagName)},
						Tok: token.ASSIGN,
						Rhs: []ast.Expr{zero, l.ident("false")},
					}}},
				})
			}
		} else {
			lowered, err := l.lowerExprWithExpectedType(fn, value, value.Type)
			if err != nil {
				return nil, err
			}
			tmp := l.nextTemp()
			assignStmts, err = l.initializeTemp(lowered.stmts, value.Type, tmp, lowered.expr)
			if err != nil {
				return nil, err
			}
			assignStmts = append(assignStmts, &ast.AssignStmt{
				Lhs: []ast.Expr{l.ident(ul.tagName)},
				Tok: token.ASSIGN,
				Rhs: []ast.Expr{l.maybeIsSomeExpr(l.ident(tmp))},
			})
			if !ul.isVoid {
				zero, err := l.selfTypedZeroValueExpr(ul.elemID)
				if err != nil {
					return nil, err
				}
				assignStmts = append(assignStmts, &ast.IfStmt{
					Cond: l.ident(ul.tagName),
					Body: &ast.BlockStmt{List: []ast.Stmt{&ast.AssignStmt{
						Lhs: []ast.Expr{l.ident(ul.valName)}, Tok: token.ASSIGN,
						Rhs: []ast.Expr{l.maybeValueExpr(l.ident(tmp))},
					}}},
					Else: &ast.BlockStmt{List: []ast.Stmt{&ast.AssignStmt{
						Lhs: []ast.Expr{l.ident(ul.valName)}, Tok: token.ASSIGN,
						Rhs: []ast.Expr{zero},
					}}},
				})
			}
		}
	case unboxedResult:
		if r, ok, err := l.tryLowerResultPair(fn, value, !ul.isVoid, true); err != nil {
			return nil, err
		} else if ok {
			assignStmts = append(assignStmts, r.stmts...)
			if r.rawErr != nil {
				if ul.isVoid {
					assignStmts = append(assignStmts, &ast.AssignStmt{
						Lhs: []ast.Expr{l.ident(ul.tagName)},
						Tok: token.ASSIGN,
						Rhs: []ast.Expr{r.rawErr},
					})
				} else {
					assignStmts = append(assignStmts, &ast.AssignStmt{
						Lhs: []ast.Expr{l.ident(ul.valName), l.ident(ul.tagName)},
						Tok: token.ASSIGN,
						Rhs: []ast.Expr{r.value, r.rawErr},
					})
				}
			} else if value.Kind == air.ExprMakeResultOk {
				if ul.isVoid {
					assignStmts = append(assignStmts, &ast.AssignStmt{
						Lhs: []ast.Expr{l.ident(ul.tagName)},
						Tok: token.ASSIGN,
						Rhs: []ast.Expr{l.ident("nil")},
					})
				} else {
					assignStmts = append(assignStmts, &ast.AssignStmt{
						Lhs: []ast.Expr{l.ident(ul.valName), l.ident(ul.tagName)},
						Tok: token.ASSIGN,
						Rhs: []ast.Expr{r.value, l.ident("nil")},
					})
				}
			} else if value.Kind == air.ExprMakeResultErr {
				errExpr := l.goErrorValueExpr(ul.errID, r.errExpr)
				if ul.isVoid {
					assignStmts = append(assignStmts, &ast.AssignStmt{
						Lhs: []ast.Expr{l.ident(ul.tagName)},
						Tok: token.ASSIGN,
						Rhs: []ast.Expr{errExpr},
					})
				} else {
					zero, err := l.selfTypedZeroValueExpr(ul.elemID)
					if err != nil {
						return nil, err
					}
					assignStmts = append(assignStmts, &ast.AssignStmt{
						Lhs: []ast.Expr{l.ident(ul.valName), l.ident(ul.tagName)},
						Tok: token.ASSIGN,
						Rhs: []ast.Expr{zero, errExpr},
					})
				}
			} else {
				errExpr := l.goErrorValueExpr(ul.errID, r.errExpr)
				if ul.isVoid {
					assignStmts = append(assignStmts, &ast.IfStmt{
						Cond: r.okCond,
						Body: &ast.BlockStmt{List: []ast.Stmt{&ast.AssignStmt{
							Lhs: []ast.Expr{l.ident(ul.tagName)},
							Tok: token.ASSIGN,
							Rhs: []ast.Expr{l.ident("nil")},
						}}},
						Else: &ast.BlockStmt{List: []ast.Stmt{&ast.AssignStmt{
							Lhs: []ast.Expr{l.ident(ul.tagName)},
							Tok: token.ASSIGN,
							Rhs: []ast.Expr{errExpr},
						}}},
					})
				} else {
					zero, err := l.selfTypedZeroValueExpr(ul.elemID)
					if err != nil {
						return nil, err
					}
					assignStmts = append(assignStmts, &ast.IfStmt{
						Cond: r.okCond,
						Body: &ast.BlockStmt{List: []ast.Stmt{&ast.AssignStmt{
							Lhs: []ast.Expr{l.ident(ul.valName), l.ident(ul.tagName)},
							Tok: token.ASSIGN,
							Rhs: []ast.Expr{r.value, l.ident("nil")},
						}}},
						Else: &ast.BlockStmt{List: []ast.Stmt{&ast.AssignStmt{
							Lhs: []ast.Expr{l.ident(ul.valName), l.ident(ul.tagName)},
							Tok: token.ASSIGN,
							Rhs: []ast.Expr{zero, errExpr},
						}}},
					})
				}
			}
		} else {
			lowered, err := l.lowerExprWithExpectedType(fn, value, value.Type)
			if err != nil {
				return nil, err
			}
			tmp := l.nextTemp()
			assignStmts, err = l.initializeTemp(lowered.stmts, value.Type, tmp, lowered.expr)
			if err != nil {
				return nil, err
			}
			errExpr := l.goErrorValueExpr(ul.errID, selectorExpr(l.ident(tmp), "Err"))
			if ul.isVoid {
				assignStmts = append(assignStmts, &ast.IfStmt{
					Cond: selectorExpr(l.ident(tmp), "Ok"),
					Body: &ast.BlockStmt{List: []ast.Stmt{&ast.AssignStmt{
						Lhs: []ast.Expr{l.ident(ul.tagName)}, Tok: token.ASSIGN,
						Rhs: []ast.Expr{l.ident("nil")},
					}}},
					Else: &ast.BlockStmt{List: []ast.Stmt{&ast.AssignStmt{
						Lhs: []ast.Expr{l.ident(ul.tagName)}, Tok: token.ASSIGN,
						Rhs: []ast.Expr{errExpr},
					}}},
				})
			} else {
				zero, err := l.selfTypedZeroValueExpr(ul.elemID)
				if err != nil {
					return nil, err
				}
				assignStmts = append(assignStmts, &ast.IfStmt{
					Cond: selectorExpr(l.ident(tmp), "Ok"),
					Body: &ast.BlockStmt{List: []ast.Stmt{&ast.AssignStmt{
						Lhs: []ast.Expr{l.ident(ul.valName), l.ident(ul.tagName)}, Tok: token.ASSIGN,
						Rhs: []ast.Expr{selectorExpr(l.ident(tmp), "Value"), l.ident("nil")},
					}}},
					Else: &ast.BlockStmt{List: []ast.Stmt{&ast.AssignStmt{
						Lhs: []ast.Expr{l.ident(ul.valName), l.ident(ul.tagName)}, Tok: token.ASSIGN,
						Rhs: []ast.Expr{zero, errExpr},
					}}},
				})
			}
		}
	}

	out = append(out, assignStmts...)
	if isLet {
		if !ul.isVoid {
			out = append(out, &ast.AssignStmt{Lhs: []ast.Expr{l.ident("_")}, Tok: token.ASSIGN, Rhs: []ast.Expr{l.ident(ul.valName)}})
		}
		out = append(out, &ast.AssignStmt{Lhs: []ast.Expr{l.ident("_")}, Tok: token.ASSIGN, Rhs: []ast.Expr{l.ident(ul.tagName)}})
	}
	return out, nil
}
