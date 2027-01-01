package ownership

import (
	"fmt"
	"sort"
	"strconv"
	"strings"

	"github.com/akonwi/ard/compiler/air"
)

// verifyPartMoves checks the parts the plan moves out of a binding's value
// (Emptied, on a binding the program declared) on its own, without the
// walk's state or its helpers: that the binding owns its value, that the
// part lies in it and has an empty value to leave there, that nothing
// reads the binding where the function cannot see it, and, by a forward
// walk of its own over the function, that no path reads the part, a part
// holding it, or the whole value after the move before the binding is
// bound again. Two more ways reach the part: an operand read in place
// earlier in the expression that moves it, which the expression uses once
// the move is made (`f(q.xs[0], take(q.xs))`), and a binding whose value
// borrows the part, what holds it or what is in it (what the borrow check
// found it to carry), read after the move (`r = first(&q.xs)`, a view of
// it, a pattern name for an element). A plan that fails any of these is an
// internal error: the move would leave a read seeing the part's empty
// value, or storage already freed, instead of what the collector would
// show.
func (m *mover) verifyPartMoves(plan *FunctionPlan) {
	if len(Errors(m.c.diagnostics)) > 0 && !m.c.uncheckedPartReads {
		return
	}
	v := &partVerifier{m: m, plan: plan, takes: map[*air.Expr]partPath{}, names: map[partPath]string{}, reported: map[*air.Expr]bool{}}
	roots := map[air.LocalID]bool{}
	for e := range plan.Emptied {
		path, ok := v.pathOf(e)
		if !ok || !isSourceBinding(m.fn, path.local) {
			// A part of a value the compiler keeps for the statement.
			continue
		}
		v.takes[e] = path
		v.names[partPath{local: path.local, path: path.path}] = m.describe(e)
		roots[path.local] = true
		if !plan.Owners[path.local] && !plan.Boxes[path.local] {
			m.internal(fmt.Sprintf("a part is moved out of `%s`, which owns no value", m.localName(path.local)), m.fn.Pos)
		}
		if path.boxed && !plan.Boxes[path.local] {
			m.internal(fmt.Sprintf("a part is moved out of what `%s` points at, which it does not own", m.localName(path.local)), m.fn.Pos)
		}
		if what := v.noEmptyValue(e.Type, map[air.TypeID]bool{}); what != "" {
			m.internal(fmt.Sprintf("a part of `%s` holding %s is moved, which leaves no value in its place", m.localName(path.local), what), m.fn.Pos)
		}
	}
	if len(v.takes) == 0 {
		return
	}
	// A closure or deferred work reads the binding when it runs.
	eachExpr(&m.fn.Body, func(e *air.Expr) {
		if payload, _ := e.Payload.(*air.CallExprPayload); e.Kind == air.ExprMakeClosure && payload != nil {
			for _, captured := range payload.CaptureLocals {
				if roots[captured] {
					m.internal(fmt.Sprintf("a part is moved out of `%s`, which a closure reads", m.localName(captured)), m.fn.Pos)
				}
			}
		}
	})
	eachStmt(&m.fn.Body, func(st *air.Stmt) {
		if st.Kind != air.StmtDefer {
			return
		}
		mentioned := false
		visit := func(e *air.Expr) {
			if local, ok := localOf(e); ok && roots[local] {
				mentioned = true
			}
		}
		for _, part := range []*air.Expr{st.Value, st.Expr, st.Target, st.Condition} {
			eachExprIn(part, visit)
		}
		eachExpr(&st.Body, visit)
		if mentioned {
			m.internal("a part is moved out of a binding deferred work reads", st.Pos)
		}
	})
	v.pos = m.fn.Pos
	v.block(&m.fn.Body, newPartState())
}

// partPath is a part of the value of local: the fields path selects, each
// written ".index". boxed marks a part reached through the pointer local
// holds.
type partPath struct {
	local air.LocalID
	path  string
	boxed bool
}

// partState is what parts are moved at one point of the function, by
// binding and path. dead marks a point control cannot reach.
type partState struct {
	moved map[air.LocalID]map[string]bool
	// stale holds the bindings whose value may borrow a part moved since
	// they were bound, with that part.
	stale map[air.LocalID]partPath
	dead  bool
}

func newPartState() *partState {
	return &partState{moved: map[air.LocalID]map[string]bool{}, stale: map[air.LocalID]partPath{}}
}

func (s *partState) clone() *partState {
	c := &partState{moved: make(map[air.LocalID]map[string]bool, len(s.moved)), stale: make(map[air.LocalID]partPath, len(s.stale)), dead: s.dead}
	for local, paths := range s.moved {
		c.moved[local] = make(map[string]bool, len(paths))
		for path := range paths {
			c.moved[local][path] = true
		}
	}
	for local, part := range s.stale {
		c.stale[local] = part
	}
	return c
}

// bind records that local is given a value anew: nothing is moved out of
// it, and it borrows nothing moved.
func (s *partState) bind(local air.LocalID) {
	delete(s.moved, local)
	delete(s.stale, local)
}

// join adds what may be moved on another path to the same point.
func (s *partState) join(other *partState) {
	if other.dead {
		return
	}
	if s.dead {
		*s = *other.clone()
		return
	}
	for local, paths := range other.moved {
		if s.moved[local] == nil {
			s.moved[local] = map[string]bool{}
		}
		for path := range paths {
			s.moved[local][path] = true
		}
	}
	for local, part := range other.stale {
		if _, ok := s.stale[local]; !ok {
			s.stale[local] = part
		}
	}
}

// same reports whether s records exactly what other does.
func (s *partState) same(other *partState) bool {
	if s.dead != other.dead || len(s.moved) != len(other.moved) || len(s.stale) != len(other.stale) {
		return false
	}
	for local := range s.stale {
		if _, ok := other.stale[local]; !ok {
			return false
		}
	}
	for local, paths := range s.moved {
		if len(other.moved[local]) != len(paths) {
			return false
		}
		for path := range paths {
			if !other.moved[local][path] {
				return false
			}
		}
	}
	return true
}

type partVerifier struct {
	m    *mover
	plan *FunctionPlan
	// takes maps each read that moves a part out of a binding's value to
	// that part.
	takes map[*air.Expr]partPath
	// names holds how the program wrote each part moved.
	names    map[partPath]string
	pos      air.SourcePos
	loops    [][]*partState
	reported map[*air.Expr]bool
	// inFlight holds what the operands evaluated so far of the
	// expressions being walked read in place, innermost last: each is
	// used when its expression is done.
	inFlight []heldPlace
}

// heldPlace is a part of the value of local, at path, that the operand e
// reads in place.
type heldPlace struct {
	e     *air.Expr
	local air.LocalID
	path  string
}

// pathOf resolves e, a chain of fields and tuple elements, to the binding
// it starts from and the fields it selects. The chain may start at a
// pointer a binding holds, and goes through no other.
func (v *partVerifier) pathOf(e *air.Expr) (partPath, bool) {
	var fields []string
	for e != nil && (e.Kind == air.ExprGetField || e.Kind == air.ExprTupleElem) {
		payload, _ := e.Payload.(*air.FieldExprPayload)
		if payload == nil || e.Target == nil {
			return partPath{}, false
		}
		fields = append(fields, "."+strconv.Itoa(payload.Field))
		if e.Target.Kind == air.ExprLoadLocal && v.pointer(e.Target.Type) {
			local, _ := localOf(e.Target)
			return partPath{local: local, path: reversed(fields), boxed: true}, true
		}
		if v.pointer(e.Target.Type) {
			return partPath{}, false
		}
		e = e.Target
	}
	local, ok := localOf(e)
	if !ok || len(fields) == 0 {
		return partPath{}, false
	}
	return partPath{local: local, path: reversed(fields)}, true
}

// fieldOf resolves the field a StmtSetField assigns to a part of a
// binding's value.
func (v *partVerifier) fieldOf(st *air.Stmt) (partPath, bool) {
	field := "." + strconv.Itoa(st.Field)
	if path, ok := v.pathOf(st.Target); ok {
		path.path += field
		return path, true
	}
	if local, ok := localOf(st.Target); ok {
		return partPath{local: local, path: field, boxed: v.pointer(st.Target.Type)}, true
	}
	return partPath{}, false
}

func reversed(fields []string) string {
	var sb strings.Builder
	for i := len(fields) - 1; i >= 0; i-- {
		sb.WriteString(fields[i])
	}
	return sb.String()
}

func (v *partVerifier) pointer(id air.TypeID) bool {
	info := v.m.a.types.info(id)
	return info != nil && info.Kind == air.TypeReference
}

// noEmptyValue names what in a value of the type has no empty value its
// zeroes would be: a function value, a trait value, a dynamically typed
// value, or one of a type parameter. It is empty when there is none.
// Storage reached through a pointer, a list's, a map's or a Maybe's, is
// not looked into: zeroes leave none of it.
func (v *partVerifier) noEmptyValue(id air.TypeID, seen map[air.TypeID]bool) string {
	info := v.m.a.types.info(id)
	if info == nil {
		return "a value of no known type"
	}
	if seen[id] {
		return ""
	}
	seen[id] = true
	var parts []air.TypeID
	switch info.Kind {
	case air.TypeFunction:
		return "a function value"
	case air.TypeTraitObject:
		return "a trait value"
	case air.TypeAny:
		return "a dynamically typed value"
	case air.TypeParam:
		return "a value of a type parameter"
	case air.TypeStruct:
		for _, field := range info.Fields {
			parts = append(parts, field.Type)
		}
	case air.TypeUnion:
		for _, member := range info.Members {
			parts = append(parts, member.Type)
		}
	case air.TypeTuple:
		parts = info.Elems
	case air.TypeFixedArray:
		parts = []air.TypeID{info.Elem}
	case air.TypeResult:
		parts = []air.TypeID{info.Value, info.Error}
	}
	for _, part := range parts {
		if what := v.noEmptyValue(part, seen); what != "" {
			return what
		}
	}
	return ""
}

// moved reports a part of local moved at this point that path overlaps:
// one is the other, or holds it. An empty path is the whole value.
func moved(s *partState, local air.LocalID, path string) (string, bool) {
	var found []string
	for p := range s.moved[local] {
		if strings.HasPrefix(p, path) && (len(p) == len(path) || p[len(path)] == '.') ||
			strings.HasPrefix(path, p) && (len(path) == len(p) || path[len(p)] == '.') {
			found = append(found, p)
		}
	}
	if len(found) == 0 {
		return "", false
	}
	sort.Strings(found)
	return found[0], true
}

func (v *partVerifier) readAfterMove(e *air.Expr, local air.LocalID, path, part string) {
	if v.reported[e] {
		return
	}
	v.reported[e] = true
	what := v.m.localName(local)
	if path != "" {
		what = v.m.describe(e)
	}
	v.m.internal(fmt.Sprintf("`%s` is read where `%s` may have been moved out of it", what, v.names[partPath{local: local, path: part}]), v.pos)
}

func (v *partVerifier) block(b *air.Block, s *partState) *partState {
	for i := range b.Stmts {
		s = v.stmt(&b.Stmts[i], s)
	}
	if b.ResultPos.Line > 0 {
		v.pos = b.ResultPos
	}
	return v.expr(b.Result, s)
}

func (v *partVerifier) stmt(st *air.Stmt, s *partState) *partState {
	if st.Pos.Line > 0 {
		v.pos = st.Pos
	}
	switch st.Kind {
	case air.StmtLet, air.StmtAssign:
		s = v.expr(st.Value, s)
		s.bind(st.Local)
		return s
	case air.StmtWhile:
		return v.loop(st.Condition, &st.Body, nil, s)
	case air.StmtForMap:
		s = v.expr(st.Target, s)
		return v.loop(nil, &st.Body, []air.LocalID{st.Local, st.ValueLocal}, s)
	case air.StmtBreak:
		if len(v.loops) > 0 {
			v.loops[len(v.loops)-1] = append(v.loops[len(v.loops)-1], s.clone())
		}
		s.dead = true
		return s
	case air.StmtDefer:
		// It runs as the function returns; what it reads is checked above.
		return s
	case air.StmtSetField:
		if field, ok := v.fieldOf(st); ok {
			// A value put in a field of a binding's value: what holds the
			// field must still be there, and the field, and whatever was
			// moved out of it, is there again afterwards, even when the
			// value was moved out of it: `s.items = s.items`.
			for p := range s.moved[field.local] {
				if strings.HasPrefix(field.path, p+".") {
					v.readAfterMove(st.Target, field.local, field.path, p)
				}
			}
			s = v.expr(st.Value, s)
			for p := range s.moved[field.local] {
				if p == field.path || strings.HasPrefix(p, field.path+".") {
					delete(s.moved[field.local], p)
				}
			}
			return s
		}
	}
	s = v.expr(st.Target, s)
	s = v.expr(st.Value, s)
	s = v.expr(st.Expr, s)
	s = v.expr(st.Condition, s)
	return v.block(&st.Body, s)
}

// loop walks a loop until a pass adds nothing to what may be moved where
// it starts, and returns what may be moved where it ends.
func (v *partVerifier) loop(condition *air.Expr, body *air.Block, bound []air.LocalID, s *partState) *partState {
	entry := s.clone()
	var exit *partState
	for {
		pass := entry.clone()
		pass = v.expr(condition, pass)
		exit = pass.clone()
		for _, local := range bound {
			pass.bind(local)
		}
		v.loops = append(v.loops, nil)
		end := v.block(body, pass)
		breaks := v.loops[len(v.loops)-1]
		v.loops = v.loops[:len(v.loops)-1]
		for _, b := range breaks {
			exit.join(b)
		}
		next := entry.clone()
		next.join(end)
		if next.same(entry) {
			return exit
		}
		entry = next
	}
}

// branches walks each block from s and returns what may be moved after
// any of them.
func (v *partVerifier) branches(s *partState, blocks ...*air.Block) *partState {
	out := &partState{moved: map[air.LocalID]map[string]bool{}, dead: true}
	for _, b := range blocks {
		out.join(v.block(b, s.clone()))
	}
	return out
}

func (v *partVerifier) exprs(s *partState, es ...*air.Expr) *partState {
	for _, e := range es {
		s = v.expr(e, s)
	}
	return s
}

// args walks e's arguments in the order they are evaluated.
func (v *partVerifier) args(e *air.Expr, s *partState) *partState {
	order := e.ArgOrder()
	if len(order) != len(e.Args) {
		order = nil
	}
	for i := range e.Args {
		j := i
		if order != nil {
			j = order[i]
		}
		s = v.operand(&e.Args[j], s)
	}
	return s
}

// operand walks e, an operand of the expression being walked, and keeps
// what it reads in place until that expression is done (held).
func (v *partVerifier) operand(e *air.Expr, s *partState) *partState {
	s = v.expr(e, s)
	v.inFlight = append(v.inFlight, v.inPlace(e)...)
	return s
}

// held walks the operands of an expression in the order walk takes them,
// and lets go of what they read in place once they are all done: the
// expression then uses them.
func (v *partVerifier) held(s *partState, walk func(s *partState) *partState) *partState {
	mark := len(v.inFlight)
	s = walk(s)
	v.inFlight = v.inFlight[:mark]
	return s
}

// inPlace returns what the operand e reads in place: the part of a
// binding's value it is, or is in, and what that binding borrows. A value
// copied or moved where it is read, or one with no storage of its own, is
// read out whole.
func (v *partVerifier) inPlace(e *air.Expr) []heldPlace {
	if e == nil || v.plan.Copies[e] || len(v.plan.Moves[e]) > 0 {
		return nil
	}
	if _, taken := v.takes[e]; taken {
		return nil
	}
	types := v.m.a.types
	if !v.m.movable(e.Type) && !v.m.implicit(e.Type) && !types.mayHoldPointer(e.Type) && !types.holdsFunction(e.Type) {
		return nil
	}
	return v.placesOf(e, e, map[*air.Expr]bool{})
}

// placesOf returns the parts of bindings' values that the value of e, read
// by the operand read, may lie in.
func (v *partVerifier) placesOf(read, e *air.Expr, seen map[*air.Expr]bool) []heldPlace {
	if e == nil || seen[e] {
		return nil
	}
	seen[e] = true
	var fields []string
	for e != nil && e.Target != nil {
		switch e.Kind {
		case air.ExprGetField, air.ExprTupleElem:
			payload, _ := e.Payload.(*air.FieldExprPayload)
			if payload == nil {
				return nil
			}
			fields = append(fields, "."+strconv.Itoa(payload.Field))
		case air.ExprListAt, air.ExprListAtChecked, air.ExprMapGet, air.ExprMapKeyAt, air.ExprMapValueAt, air.ExprListSlice, air.ExprDeref:
			// Which element, or what a pointer points at, is a part of
			// what is below it.
			fields = nil
		case air.ExprMutRef:
			payload, _ := e.Payload.(*air.ReferenceExprPayload)
			if payload == nil {
				return nil
			}
		default:
			goto base
		}
		e = e.Target
	}
base:
	if local, ok := localOf(e); ok {
		found := []heldPlace{{e: read, local: local, path: reversed(fields)}}
		for key := range v.m.heldEver[local] {
			if v.ignored(key) {
				continue
			}
			found = append(found, heldPlace{e: read, local: key.root, path: key.path})
		}
		return found
	}
	var found []heldPlace
	if flowOf(e.Kind) != flowOwn {
		eachSource(e, func(source *air.Expr) {
			if source != e {
				found = append(found, v.placesOf(read, source, seen)...)
			}
		})
		return found
	}
	types := v.m.a.types
	if types.mayHoldPointer(e.Type) || types.holdsFunction(e.Type) {
		// A borrow, or a value holding one, that e makes of what it is
		// given.
		eachChild(e, func(child *air.Expr) {
			if types.mayHoldPointer(child.Type) || types.holdsFunction(child.Type) || child.Kind == air.ExprMutRef {
				found = append(found, v.placesOf(read, child, seen)...)
			}
		}, func(*air.Block) {})
	}
	return found
}

// ignored reports a loan that a move out of what it is of does not break:
// one only a call of a closure holds, or that of a name that copies its
// value where it is bound instead.
func (v *partVerifier) ignored(key loan) bool {
	return key.called || key.copies && v.plan.Copied[key.name]
}

// readBorrowing checks a read of local: it must not borrow a part moved
// since it was bound.
func (v *partVerifier) readBorrowing(e *air.Expr, local air.LocalID, s *partState) {
	part, ok := s.stale[local]
	if !ok || v.reported[e] {
		return
	}
	v.reported[e] = true
	v.m.internal(fmt.Sprintf("`%s` is read where what it borrows, `%s`, may have been moved", v.m.localName(local), v.names[part]), v.pos)
}

func (v *partVerifier) expr(e *air.Expr, s *partState) *partState {
	if e == nil || s.dead {
		return s
	}
	if take, ok := v.takes[e]; ok {
		// The part is moved here: it must still be there.
		if part, ok := moved(s, take.local, take.path); ok {
			v.readAfterMove(e, take.local, take.path, part)
		}
		for _, h := range v.inFlight {
			if h.local == take.local && overlap(h.path, take.path) && !v.reported[h.e] {
				v.reported[h.e] = true
				part := v.names[partPath{local: take.local, path: take.path}]
				what := "`" + v.m.describe(h.e) + "`"
				if strings.Contains(what, "<value>") {
					what = "an operand"
				}
				v.m.internal(fmt.Sprintf("%s reads `%s` in place before it is moved, and is used after it", what, part), v.pos)
			}
		}
		if s.moved[take.local] == nil {
			s.moved[take.local] = map[string]bool{}
		}
		s.moved[take.local][take.path] = true
		for holder, carried := range v.m.heldEver {
			for key := range carried {
				if key.root == take.local && overlap(key.path, take.path) && !v.ignored(key) {
					s.stale[holder] = partPath{local: take.local, path: take.path}
				}
			}
		}
		return s
	}
	switch e.Kind {
	case air.ExprLoadLocal:
		local, _ := localOf(e)
		if part, ok := moved(s, local, ""); ok {
			v.readAfterMove(e, local, "", part)
		}
		v.readBorrowing(e, local, s)
		return s
	case air.ExprGetField, air.ExprTupleElem:
		if path, ok := v.pathOf(e); ok {
			if part, ok := moved(s, path.local, path.path); ok {
				v.readAfterMove(e, path.local, path.path, part)
			}
			v.readBorrowing(e, path.local, s)
			return s
		}
	case air.ExprMakeClosure:
		if payload, _ := e.Payload.(*air.CallExprPayload); payload != nil {
			for _, local := range payload.CaptureLocals {
				if part, ok := moved(s, local, ""); ok {
					v.readAfterMove(e, local, "", part)
				}
				v.readBorrowing(e, local, s)
			}
		}
		return s
	case air.ExprPanic:
		return v.held(s, func(s *partState) *partState {
			s = v.operand(e.Target, s)
			s = v.args(e, s)
			s.dead = true
			return s
		})
	}
	switch p := e.Payload.(type) {
	case *air.IfExprPayload:
		s = v.expr(p.Condition, s)
		return v.branches(s, &p.Then, &p.Else)
	case *air.MatchExprPayload:
		s = v.expr(e.Target, s)
		s = v.held(s, func(s *partState) *partState { return v.args(e, s) })
		blocks := make([]*air.Block, len(p.Arms))
		for i := range p.Arms {
			blocks[i] = &p.Arms[i].Body
		}
		out := &partState{moved: map[air.LocalID]map[string]bool{}, dead: true}
		for i, b := range blocks {
			arm := s.clone()
			for _, binding := range p.Arms[i].Bindings {
				arm.bind(binding.Local)
			}
			out.join(v.block(b, arm))
		}
		return out
	case *air.MaybeMatchExprPayload:
		s = v.expr(e.Target, s)
		s = v.held(s, func(s *partState) *partState { return v.args(e, s) })
		some := s.clone()
		some.bind(p.SomeLocal)
		out := v.block(&p.Some, some)
		out.join(v.block(&p.None, s.clone()))
		return out
	case *air.TryExprPayload:
		s = v.expr(e.Target, s)
		s = v.held(s, func(s *partState) *partState { return v.args(e, s) })
		// The catch block returns from the function.
		catch := s.clone()
		catch.bind(p.CatchLocal)
		v.block(&p.Catch, catch)
		return s
	case *air.BlockExprPayload:
		return v.block(&p.Body, s)
	case *air.BinaryExprPayload:
		if e.Kind == air.ExprAnd || e.Kind == air.ExprOr {
			s = v.expr(p.Left, s)
			right := v.expr(p.Right, s.clone())
			s.join(right)
			return s
		}
		return v.held(s, func(s *partState) *partState {
			s = v.operand(p.Left, s)
			return v.operand(p.Right, s)
		})
	case *air.SelectExprPayload:
		// Every arm's channel and value are made before one arm runs.
		for i := range p.Cases {
			s = v.exprs(s, p.Cases[i].Channel, p.Cases[i].Value)
		}
		out := &partState{moved: map[air.LocalID]map[string]bool{}, dead: true}
		for i := range p.Cases {
			arm := s.clone()
			if p.Cases[i].HasBind {
				arm.bind(p.Cases[i].BindLocal)
			}
			out.join(v.block(&p.Cases[i].Body, arm))
		}
		return out
	case *air.AggregateExprPayload:
		return v.held(s, func(s *partState) *partState {
			s = v.operand(e.Target, s)
			s = v.args(e, s)
			for i := range p.Entries {
				s = v.operand(&p.Entries[i].Key, s)
				s = v.operand(&p.Entries[i].Value, s)
			}
			for i := range p.Fields {
				s = v.operand(&p.Fields[i].Value, s)
			}
			return s
		})
	case *air.ForeignExprPayload:
		return v.held(s, func(s *partState) *partState {
			s = v.operand(e.Target, s)
			s = v.args(e, s)
			for i := range p.Fields {
				s = v.operand(&p.Fields[i].Value, s)
			}
			return s
		})
	}
	return v.held(s, func(s *partState) *partState {
		s = v.operand(e.Target, s)
		return v.args(e, s)
	})
}
