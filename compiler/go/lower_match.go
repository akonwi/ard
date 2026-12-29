package gotarget

import (
	"fmt"
	"go/ast"
	"go/token"
	"strconv"

	"github.com/akonwi/ard/compiler/air"
)

// matchLowering lowers one ExprMatch (ADR 0083). Each subject is evaluated
// once into a temporary, then the decision tree becomes nested if
// statements. Match variables are pure reads of the subjects (field reads,
// Maybe values, type assertions after a passing test), so they are rebuilt
// wherever they are needed instead of being stored.
//
// An arm that ends exactly one branch of the tree is emitted inline at that
// branch. An arm that ends several branches (typically a trailing catch-all)
// is emitted once after the tree: each of its branches records the arm in a
// selector, and the selector picks the arm's body.
type matchLowering struct {
	l             *lowerer
	fn            air.Function
	payload       *air.MatchExprPayload
	subjects      []string
	maybeSubject  *loweredMaybe
	resultSubject *loweredResult
	resultType    air.TypeID
	assignTarget  ast.Expr
	abiReturn     air.TypeID
	runs          []int
	joinedArms    []int
	selector      string
}

func (l *lowerer) lowerMatch(fn air.Function, expr air.Expr) (loweredExpr, error) {
	return l.lowerMatchWithDest(fn, expr, air.NoType)
}

func (l *lowerer) lowerMatchIntoABIReturn(fn air.Function, expr air.Expr, returnType air.TypeID) ([]ast.Stmt, error) {
	lowered, err := l.lowerMatchWithDest(fn, expr, returnType)
	if err != nil {
		return nil, err
	}
	return lowered.stmts, nil
}

func (l *lowerer) lowerMatchWithDest(fn air.Function, expr air.Expr, abiReturn air.TypeID) (loweredExpr, error) {
	payload := expr.MatchPayload()
	if payload == nil {
		return loweredExpr{}, fmt.Errorf("match is missing its payload")
	}
	m := &matchLowering{l: l, fn: fn, payload: payload, resultType: expr.Type, abiReturn: abiReturn, runs: make([]int, len(payload.Arms))}
	air.WalkDecision(&payload.Tree, func(d *air.Decision) {
		if d.Kind == air.DecisionRun {
			m.runs[d.Arm]++
		}
	})

	used := m.usedSubjects()
	stmts := []ast.Stmt{}
	m.subjects = make([]string, len(expr.Args))
	for i, arg := range expr.Args {
		if used[i] && len(expr.Args) == 1 && i == 0 {
			if needValue, ok := m.unboxableMaybeSubject(); ok {
				if pair, handled, err := l.tryLowerMaybePair(fn, arg, needValue); err != nil {
					return loweredExpr{}, err
				} else if handled {
					if needValue && arg.Kind == air.ExprMakeMaybeSome && pair.value != nil && !isPureIdent(pair.value) {
						temp := l.nextTemp()
						pair.stmts = append(pair.stmts, &ast.AssignStmt{
							Lhs: []ast.Expr{l.ident(temp)},
							Tok: token.DEFINE,
							Rhs: []ast.Expr{pair.value},
						})
						pair.value = l.ident(temp)
					}
					stmts = append(stmts, pair.stmts...)
					m.maybeSubject = &pair
					continue
				}
			}
			if needValue, needErr, ok := m.unboxableResultSubject(); ok {
				if pair, handled, err := l.tryLowerResultPair(fn, arg, needValue, needErr); err != nil {
					return loweredExpr{}, err
				} else if handled {
					if needValue && arg.Kind == air.ExprMakeResultOk && pair.value != nil && !isPureIdent(pair.value) {
						temp := l.nextTemp()
						pair.stmts = append(pair.stmts, &ast.AssignStmt{
							Lhs: []ast.Expr{l.ident(temp)},
							Tok: token.DEFINE,
							Rhs: []ast.Expr{pair.value},
						})
						pair.value = l.ident(temp)
					}
					if needErr && arg.Kind == air.ExprMakeResultErr && pair.errExpr != nil && !isPureIdent(pair.errExpr) {
						temp := l.nextTemp()
						pair.stmts = append(pair.stmts, &ast.AssignStmt{
							Lhs: []ast.Expr{l.ident(temp)},
							Tok: token.DEFINE,
							Rhs: []ast.Expr{pair.errExpr},
						})
						pair.errExpr = l.ident(temp)
					}
					stmts = append(stmts, pair.stmts...)
					m.resultSubject = &pair
					continue
				}
			}
		}
		subject, err := l.lowerExpr(fn, arg)
		if err != nil {
			return loweredExpr{}, err
		}
		stmts = append(stmts, subject.stmts...)
		if !used[i] {
			if !isPureIdent(subject.expr) {
				stmts = append(stmts, &ast.AssignStmt{Lhs: []ast.Expr{l.ident("_")}, Tok: token.ASSIGN, Rhs: []ast.Expr{subject.expr}})
			}
			continue
		}
		if ident, ok := subject.expr.(*ast.Ident); ok && arg.Kind == air.ExprLoadLocal && len(expr.Args) == 1 {
			// A lone local subject needs no copy: nothing runs between the
			// tests and the bindings that could change it. With several
			// subjects, a later one may assign the local, so each is copied
			// when it is evaluated.
			m.subjects[i] = ident.Name
			continue
		}
		temp := l.nextTemp()
		stmts, err = l.initializeTemp(stmts, arg.Type, temp, subject.expr)
		if err != nil {
			return loweredExpr{}, err
		}
		m.subjects[i] = temp
	}

	resultExpr := l.ident("nil")
	if m.abiReturn == air.NoType && !l.isVoidType(expr.Type) {
		temp := l.nextTemp()
		if l.typeUsesUnexportedGoName(expr.Type) {
			witness := matchGoTypeWitness(payload, expr.Type)
			if witness == nil {
				return loweredExpr{}, fmt.Errorf("match with unnameable Go result lacks a type witness")
			}
			p := witness.ForeignPayload()
			variable := l.qualified(p.Qualifier, p.Namespace, p.Symbol)
			zero := &ast.CallExpr{Fun: l.runtimeQualified("ZeroFromPtr"), Args: []ast.Expr{&ast.UnaryExpr{Op: token.AND, X: variable}}}
			stmts = append(stmts, &ast.AssignStmt{Lhs: []ast.Expr{l.ident(temp)}, Tok: token.DEFINE, Rhs: []ast.Expr{zero}})
		} else {
			decls, err := l.declareTemp(expr.Type, temp)
			if err != nil {
				return loweredExpr{}, err
			}
			stmts = append(stmts, decls...)
		}
		m.assignTarget = l.ident(temp)
		resultExpr = l.ident(temp)
	}

	for arm, count := range m.runs {
		if count > 1 {
			m.joinedArms = append(m.joinedArms, arm)
		}
	}
	if len(m.joinedArms) > 1 || (m.abiReturn == air.NoType && len(m.joinedArms) == 1) {
		m.selector = l.nextTemp()
		stmts = append(stmts, &ast.AssignStmt{Lhs: []ast.Expr{l.ident(m.selector)}, Tok: token.DEFINE, Rhs: []ast.Expr{&ast.BasicLit{Kind: token.INT, Value: "-1"}}})
	}

	tree, err := m.decision(&payload.Tree)
	if err != nil {
		return loweredExpr{}, err
	}
	// Arm bindings are declared where the tree runs the arm. A tree that is
	// not a single if or switch statement runs an arm directly, so it gets its
	// own block to keep those declarations out of the enclosing scope.
	if len(tree) == 1 {
		switch tree[0].(type) {
		case *ast.IfStmt, *ast.SwitchStmt:
			stmts = append(stmts, tree...)
		default:
			stmts = append(stmts, &ast.BlockStmt{List: tree})
		}
	} else if len(tree) > 0 {
		stmts = append(stmts, &ast.BlockStmt{List: tree})
	}

	if m.abiReturn != air.NoType && len(m.joinedArms) == 1 {
		// Every non-joined branch already returned directly, so falling through
		// the tree means the lone joined arm runs unconditionally.
		body, err := m.arm(m.joinedArms[0])
		if err != nil {
			return loweredExpr{}, err
		}
		stmts = append(stmts, body...)
	} else if len(m.joinedArms) > 0 {
		var chain []ast.Stmt
		for i := len(m.joinedArms) - 1; i >= 0; i-- {
			arm := m.joinedArms[i]
			body, err := m.arm(arm)
			if err != nil {
				return loweredExpr{}, err
			}
			if m.abiReturn != air.NoType && i == len(m.joinedArms)-1 {
				// Keep the final joined arm unconditional so Go sees a
				// terminating statement at the end of the function.
				chain = body
				continue
			}
			chain = []ast.Stmt{&ast.IfStmt{
				Cond: &ast.BinaryExpr{X: l.ident(m.selector), Op: token.EQL, Y: &ast.BasicLit{Kind: token.INT, Value: strconv.Itoa(arm)}},
				Body: &ast.BlockStmt{List: body},
				Else: elseOf(chain),
			}}
		}
		stmts = append(stmts, chain...)
	}
	return loweredExpr{stmts: stmts, expr: resultExpr}, nil
}

// Keep this in step with checker.hasMatchGoTypeWitness. A package variable
// is always in scope and taking its address does not read its value.
func matchGoTypeWitness(payload *air.MatchExprPayload, typeID air.TypeID) *air.Expr {
	for _, arm := range payload.Arms {
		value := arm.Body.Result
		if value != nil && value.Type == typeID && value.Kind == air.ExprForeignValue {
			if p := value.ForeignPayload(); p != nil && p.Target == "go" && p.Variable {
				return value
			}
		}
	}
	return nil
}

func isPureIdent(expr ast.Expr) bool {
	_, ok := expr.(*ast.Ident)
	return ok
}

// usedVars reports which match variables the tree tests or an active arm
// binds, transitively marking their parent variables.
func (m *matchLowering) usedVars() []bool {
	used := make([]bool, len(m.payload.Vars))
	air.WalkDecision(&m.payload.Tree, func(d *air.Decision) {
		if d.Kind == air.DecisionSwitch {
			used[d.Var] = true
		}
	})
	for arm, body := range m.payload.Arms {
		if m.runs[arm] == 0 {
			continue
		}
		for _, binding := range body.Bindings {
			used[binding.Var] = true
		}
	}
	for i := len(m.payload.Vars) - 1; i >= 0; i-- {
		if used[i] && m.payload.Vars[i].Source != air.MatchVarSubject {
			used[m.payload.Vars[i].Parent] = true
		}
	}
	return used
}

// unboxableMaybeSubject reports whether a lone match subject is only
// inspected for Some/None and unwrapped via MatchVarMaybeSome, so it can be
// lowered directly as an unboxed (cond, value) pair instead of runtime.Maybe.
func (m *matchLowering) unboxableMaybeSubject() (needValue bool, ok bool) {
	used := m.usedVars()
	someReads := 0
	for i, v := range m.payload.Vars {
		if v.Source != air.MatchVarSubject && m.isSubject0(v.Parent) {
			if v.Source != air.MatchVarMaybeSome {
				return false, false
			}
			if used[i] {
				someReads++
			}
		}
	}
	valid := true
	air.WalkDecision(&m.payload.Tree, func(d *air.Decision) {
		if d.Kind != air.DecisionSwitch || !m.isSubject0(d.Var) {
			return
		}
		for _, c := range d.Cases {
			if c.Test.Kind != air.MatchTestMaybeSome && c.Test.Kind != air.MatchTestMaybeNone {
				valid = false
			}
		}
	})
	if !valid {
		return false, false
	}
	for arm, body := range m.payload.Arms {
		if m.runs[arm] == 0 {
			continue
		}
		for _, binding := range body.Bindings {
			if m.isSubject0(binding.Var) {
				return false, false
			}
		}
	}
	return someReads > 0, true
}

// unboxableResultSubject reports whether a lone match subject is only
// inspected for Ok/Err and unwrapped via MatchVarResultOk/MatchVarResultErr,
// so it can be lowered directly as an unboxed (err == nil, value, err) tuple
// instead of runtime.Result.
func (m *matchLowering) unboxableResultSubject() (needValue, needErr, ok bool) {
	used := m.usedVars()
	okReads := 0
	errReads := 0
	for i, v := range m.payload.Vars {
		if v.Source != air.MatchVarSubject && m.isSubject0(v.Parent) {
			switch v.Source {
			case air.MatchVarResultOk:
				if used[i] {
					okReads++
				}
			case air.MatchVarResultErr:
				if used[i] {
					errReads++
				}
			default:
				return false, false, false
			}
		}
	}
	valid := true
	air.WalkDecision(&m.payload.Tree, func(d *air.Decision) {
		if d.Kind != air.DecisionSwitch || !m.isSubject0(d.Var) {
			return
		}
		for _, c := range d.Cases {
			if c.Test.Kind != air.MatchTestResultOk && c.Test.Kind != air.MatchTestResultErr {
				valid = false
			}
		}
	})
	if !valid {
		return false, false, false
	}
	for arm, body := range m.payload.Arms {
		if m.runs[arm] == 0 {
			continue
		}
		for _, binding := range body.Bindings {
			if m.isSubject0(binding.Var) {
				return false, false, false
			}
		}
	}
	return okReads > 0, errReads > 0, true
}

// usedSubjects reports which subjects the tree tests or an arm binds.
func (m *matchLowering) usedSubjects() []bool {
	usedVars := m.usedVars()
	used := make([]bool, len(m.payload.Vars))
	for i, v := range m.payload.Vars {
		if usedVars[i] && v.Source == air.MatchVarSubject && v.Index < len(used) {
			used[v.Index] = true
		}
	}
	return used
}

// elseOf turns lowered statements into an if statement's else branch,
// flattening a lone if into `else if`.
func elseOf(stmts []ast.Stmt) ast.Stmt {
	if len(stmts) == 0 {
		return nil
	}
	if len(stmts) == 1 {
		if ifStmt, ok := stmts[0].(*ast.IfStmt); ok {
			return ifStmt
		}
	}
	return &ast.BlockStmt{List: stmts}
}

func (m *matchLowering) decision(d *air.Decision) ([]ast.Stmt, error) {
	switch d.Kind {
	case air.DecisionFail:
		return []ast.Stmt{&ast.ExprStmt{X: &ast.CallExpr{
			Fun:  m.l.ident("panic"),
			Args: []ast.Expr{&ast.BasicLit{Kind: token.STRING, Value: strconv.Quote("unreachable: no match arm applies")}},
		}}}, nil
	case air.DecisionRun:
		if m.runs[d.Arm] > 1 {
			if m.selector == "" {
				return []ast.Stmt{}, nil
			}
			return []ast.Stmt{&ast.AssignStmt{
				Lhs: []ast.Expr{m.l.ident(m.selector)},
				Tok: token.ASSIGN,
				Rhs: []ast.Expr{&ast.BasicLit{Kind: token.INT, Value: strconv.Itoa(d.Arm)}},
			}}, nil
		}
		return m.arm(d.Arm)
	case air.DecisionSwitch:
	default:
		return nil, fmt.Errorf("unknown match decision kind %d", d.Kind)
	}

	if switched, ok, err := m.constantSwitch(d); ok || err != nil {
		return switched, err
	}
	cases := d.Cases
	var otherwise []ast.Stmt
	if d.Fallback != nil {
		fallback, err := m.decision(d.Fallback)
		if err != nil {
			return nil, err
		}
		otherwise = fallback
	} else {
		// The cases cover every value, so the last one needs no test.
		last, err := m.decision(&cases[len(cases)-1].Then)
		if err != nil {
			return nil, err
		}
		otherwise = last
		cases = cases[:len(cases)-1]
	}
	for i := len(cases) - 1; i >= 0; i-- {
		cond, init, err := m.test(d.Var, cases[i].Test)
		if err != nil {
			return nil, err
		}
		body, err := m.decision(&cases[i].Then)
		if err != nil {
			return nil, err
		}
		otherwise = []ast.Stmt{&ast.IfStmt{Init: init, Cond: cond, Body: &ast.BlockStmt{List: body}, Else: elseOf(otherwise)}}
	}
	return otherwise, nil
}

// constantCaseValues returns the constant each case compares the value with,
// when every case is an equality test against a distinct constant: a single
// integer (including a rune or byte), a string, or an enum variant. Such a
// decision lowers to a Go switch, which Go compiles to a binary search or a
// jump table instead of a test per case.
func constantCaseValues(cases []air.DecisionCase) ([]ast.Expr, bool) {
	if len(cases) < 2 {
		return nil, false
	}
	values := make([]ast.Expr, len(cases))
	seen := map[string]bool{}
	for i, c := range cases {
		var lit *ast.BasicLit
		switch c.Test.Kind {
		case air.MatchTestIntRange:
			if c.Test.Start != c.Test.End {
				return nil, false
			}
			lit = &ast.BasicLit{Kind: token.INT, Value: strconv.Itoa(c.Test.Start)}
		case air.MatchTestEnum:
			lit = &ast.BasicLit{Kind: token.INT, Value: strconv.Itoa(c.Test.Discriminant)}
		case air.MatchTestStr:
			lit = &ast.BasicLit{Kind: token.STRING, Value: strconv.Quote(c.Test.Str)}
		default:
			return nil, false
		}
		// Go rejects a switch that repeats a constant.
		if seen[lit.Value] {
			return nil, false
		}
		seen[lit.Value] = true
		values[i] = lit
	}
	return values, true
}

// constantSwitch lowers d to a Go switch when it, and the decisions it falls
// back to on the same value, compare that value with distinct constants. The
// decision tree tests one constant per node, so a match on a value is a
// chain of such nodes, each falling back to the next.
func (m *matchLowering) constantSwitch(d *air.Decision) ([]ast.Stmt, bool, error) {
	cases := []air.DecisionCase{}
	last := d
	for {
		cases = append(cases, last.Cases...)
		next := last.Fallback
		if next == nil || next.Kind != air.DecisionSwitch || next.Var != d.Var {
			break
		}
		last = next
	}
	var otherwise *air.Decision
	if last.Fallback != nil {
		otherwise = last.Fallback
	} else {
		// The cases cover every value, so the last one needs no test.
		otherwise = &cases[len(cases)-1].Then
		cases = cases[:len(cases)-1]
	}
	values, ok := constantCaseValues(cases)
	if !ok {
		return nil, false, nil
	}
	tag, err := m.varExpr(d.Var)
	if err != nil {
		return nil, true, err
	}
	clauses := make([]ast.Stmt, 0, len(cases)+1)
	for i := range cases {
		body, err := m.decision(&cases[i].Then)
		if err != nil {
			return nil, true, err
		}
		clauses = append(clauses, &ast.CaseClause{List: []ast.Expr{values[i]}, Body: body})
	}
	body, err := m.decision(otherwise)
	if err != nil {
		return nil, true, err
	}
	clauses = append(clauses, &ast.CaseClause{Body: body})
	return []ast.Stmt{&ast.SwitchStmt{Tag: tag, Body: &ast.BlockStmt{List: clauses}}}, true, nil
}

// arm binds an arm's pattern names and runs its body. All names bind in one
// short declaration so every right-hand side reads the subjects before any
// new name can shadow them.
func (m *matchLowering) arm(index int) ([]ast.Stmt, error) {
	arm := m.payload.Arms[index]
	stmts := []ast.Stmt{}
	if len(arm.Bindings) > 0 {
		names := make([]ast.Expr, len(arm.Bindings))
		values := make([]ast.Expr, len(arm.Bindings))
		discards := make([]ast.Expr, len(arm.Bindings))
		for i, binding := range arm.Bindings {
			value, err := m.varExpr(binding.Var)
			if err != nil {
				return nil, err
			}
			name := m.l.localName(m.fn, binding.Local)
			m.l.declaredLocals[binding.Local] = true
			names[i] = m.l.ident(name)
			values[i] = value
			discards[i] = m.l.ident("_")
		}
		stmts = append(stmts, &ast.AssignStmt{Lhs: names, Tok: token.DEFINE, Rhs: values})
		uses := make([]ast.Expr, len(arm.Bindings))
		for i, binding := range arm.Bindings {
			uses[i] = m.l.ident(m.l.localName(m.fn, binding.Local))
		}
		stmts = append(stmts, &ast.AssignStmt{Lhs: discards, Tok: token.ASSIGN, Rhs: uses})
	}
	var body []ast.Stmt
	var err error
	if m.abiReturn != air.NoType {
		body, err = m.l.lowerABIReturnBlock(m.fn, arm.Body, m.abiReturn)
	} else {
		body, err = m.l.lowerValueBlock(m.fn, arm.Body, m.resultType, m.assignTarget)
	}
	if err != nil {
		return nil, err
	}
	return append(stmts, body...), nil
}

// varExpr builds the Go expression that reads a match variable.
func (m *matchLowering) varExpr(id air.MatchVarID) (ast.Expr, error) {
	if id < 0 || int(id) >= len(m.payload.Vars) {
		return nil, fmt.Errorf("invalid match variable %d", id)
	}
	v := m.payload.Vars[id]
	if v.Source == air.MatchVarSubject {
		if v.Index < 0 || v.Index >= len(m.subjects) || m.subjects[v.Index] == "" {
			return nil, fmt.Errorf("match variable %d reads an unevaluated subject", id)
		}
		return m.l.ident(m.subjects[v.Index]), nil
	}
	if v.Source == air.MatchVarMaybeSome && m.maybeSubject != nil && m.isSubject0(v.Parent) {
		return m.maybeSubject.value, nil
	}
	if m.resultSubject != nil && m.isSubject0(v.Parent) {
		switch v.Source {
		case air.MatchVarResultOk:
			return m.resultSubject.value, nil
		case air.MatchVarResultErr:
			return m.resultSubject.errExpr, nil
		}
	}
	parent, err := m.varExpr(v.Parent)
	if err != nil {
		return nil, err
	}
	switch v.Source {
	case air.MatchVarTupleElem:
		return selectorExpr(parent, air.TupleGoFieldName(v.Index)), nil
	case air.MatchVarMaybeSome:
		return m.l.maybeValueExpr(parent), nil
	case air.MatchVarResultOk:
		return selectorExpr(parent, "Value"), nil
	case air.MatchVarResultErr:
		return selectorExpr(parent, "Err"), nil
	case air.MatchVarUnionMember:
		union, err := m.unionInfo(v.Parent)
		if err != nil {
			return nil, err
		}
		for _, member := range union.Members {
			if member.Tag == v.Tag {
				return selectorExpr(parent, unionMemberFieldName(union, member)), nil
			}
		}
		return nil, fmt.Errorf("invalid union member tag %d", v.Tag)
	case air.MatchVarForeignType:
		typ, err := m.l.goType(v.Type)
		if err != nil {
			return nil, err
		}
		return &ast.TypeAssertExpr{X: parent, Type: typ}, nil
	}
	return nil, fmt.Errorf("match variable %d has unknown source %d", id, v.Source)
}

func (m *matchLowering) unionInfo(id air.MatchVarID) (air.TypeInfo, error) {
	typeID := m.payload.Vars[id].Type
	if !validTypeID(m.l.program, typeID) {
		return air.TypeInfo{}, fmt.Errorf("invalid union type %d", typeID)
	}
	return m.l.program.Types[typeID-1], nil
}

func (m *matchLowering) isSubject0(id air.MatchVarID) bool {
	if id < 0 || int(id) >= len(m.payload.Vars) {
		return false
	}
	v := m.payload.Vars[id]
	return v.Source == air.MatchVarSubject && v.Index == 0
}

// test builds the condition for one decision case. A dynamic type test needs
// an init statement: `if _, ok := v.(T); ok`.
func (m *matchLowering) test(id air.MatchVarID, test air.MatchTest) (ast.Expr, ast.Stmt, error) {
	if m.maybeSubject != nil && m.isSubject0(id) {
		switch test.Kind {
		case air.MatchTestMaybeSome:
			return m.maybeSubject.cond, nil, nil
		case air.MatchTestMaybeNone:
			return negateBoolExpr(m.maybeSubject.cond), nil, nil
		}
	}
	if m.resultSubject != nil && m.isSubject0(id) {
		switch test.Kind {
		case air.MatchTestResultOk:
			return m.resultSubject.okCond, nil, nil
		case air.MatchTestResultErr:
			return negateBoolExpr(m.resultSubject.okCond), nil, nil
		}
	}
	value, err := m.varExpr(id)
	if err != nil {
		return nil, nil, err
	}
	intLit := func(n int) ast.Expr {
		return &ast.BasicLit{Kind: token.INT, Value: strconv.Itoa(n)}
	}
	switch test.Kind {
	case air.MatchTestBool:
		if test.Bool {
			return value, nil, nil
		}
		return &ast.UnaryExpr{Op: token.NOT, X: value}, nil, nil
	case air.MatchTestIntRange:
		if test.Start == test.End {
			return &ast.BinaryExpr{X: value, Op: token.EQL, Y: intLit(test.Start)}, nil, nil
		}
		upper, err := m.varExpr(id)
		if err != nil {
			return nil, nil, err
		}
		return &ast.BinaryExpr{
			X:  &ast.BinaryExpr{X: value, Op: token.GEQ, Y: intLit(test.Start)},
			Op: token.LAND,
			Y:  &ast.BinaryExpr{X: upper, Op: token.LEQ, Y: intLit(test.End)},
		}, nil, nil
	case air.MatchTestStr:
		return &ast.BinaryExpr{X: value, Op: token.EQL, Y: &ast.BasicLit{Kind: token.STRING, Value: strconv.Quote(test.Str)}}, nil, nil
	case air.MatchTestEnum:
		return &ast.BinaryExpr{X: value, Op: token.EQL, Y: intLit(test.Discriminant)}, nil, nil
	case air.MatchTestMaybeSome:
		return m.l.maybeIsSomeExpr(value), nil, nil
	case air.MatchTestMaybeNone:
		return m.l.maybeIsNoneExpr(value), nil, nil
	case air.MatchTestResultOk:
		return selectorExpr(value, "Ok"), nil, nil
	case air.MatchTestResultErr:
		return &ast.UnaryExpr{Op: token.NOT, X: selectorExpr(value, "Ok")}, nil, nil
	case air.MatchTestUnionTag:
		union, err := m.unionInfo(id)
		if err != nil {
			return nil, nil, err
		}
		return &ast.BinaryExpr{X: selectorExpr(value, unionTagFieldName(union)), Op: token.EQL, Y: &ast.BasicLit{Kind: token.INT, Value: strconv.FormatUint(uint64(test.Tag), 10)}}, nil, nil
	case air.MatchTestForeignType:
		typ, err := m.l.goType(test.Type)
		if err != nil {
			return nil, nil, err
		}
		ok := m.l.nextTemp()
		init := &ast.AssignStmt{
			Lhs: []ast.Expr{m.l.ident("_"), m.l.ident(ok)},
			Tok: token.DEFINE,
			Rhs: []ast.Expr{&ast.TypeAssertExpr{X: value, Type: typ}},
		}
		return m.l.ident(ok), init, nil
	}
	return nil, nil, fmt.Errorf("unknown match test kind %d", test.Kind)
}
