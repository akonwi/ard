package ownership

import (
	"fmt"
	"slices"
	"strconv"
	"strings"

	"github.com/akonwi/ard/compiler/air"
)

// The borrow check runs over one function after its moves are known.
//
// A loan is a borrow of one of the function's bindings: `&a`, `&mut a`, the
// pointer a mutating method takes to its receiver, or a closure that reads
// or writes `a` while it stays within the call. A binding holds a loan while
// its value carries that borrow: the binding a borrow is bound to, a borrow
// derived from it, and the result of a call it was passed to.
//
// A loan matters from where it is made until the last use of every binding
// that holds it. In that span the borrowed binding may not be moved or
// changed, and if the loan is for writing it may not be read either.
//
// AIR gives `&T` and `&mut T` one type. Whether a pointer can be written
// through is worked out from where it comes from (see readOnly), and one of
// unknown origin counts as writable.
//
// The check is deliberately coarse in three places, each of which can only
// add errors, never hide one:
//   - a binding keeps every loan it was ever assigned, so reassigning a
//     borrow does not end the loan it held before;
//   - a call's result is taken to borrow from every borrow passed to it;
//   - a binding is in use up to the last place that mentions it, even on a
//     path that assigns it first.
//
// A pointer can itself be borrowed from. A borrow made through the pointer
// `p`, such as `&p.items`, a loop over `p.items`, a copy of `p`, or the result
// of a call `p` was passed to, is a loan of `p` as well as of what `p`
// borrowed. While it is in use, nothing may be changed through `p`, and if
// it is for writing nothing may be read through `p` either.

// loan is a borrow of the binding root, or of the part of it that path
// selects. Borrows of two different fields of one binding do not overlap.
type loan struct {
	root air.LocalID
	// path is the fields selected from root, each written ".index"; it is
	// empty for the whole binding.
	path    string
	mutable bool
	// copies marks the loan of a name that reads a value copied implicitly
	// where its binding keeps it, and name is that name. Such a name holds
	// a value of its own in the program's terms, and only reads it in place
	// as an optimisation: what would break the loan has the name copy its
	// value where it is bound instead (see copied). The loan may be held
	// by another binding too, a pointer to the name or a closure that
	// reads it, and it is still the name that copies.
	copies bool
	name   air.LocalID
	// alias marks the loan a copy of a pointer takes of the pointer it was
	// copied from: the copy reaches what that pointer does. A change made
	// through another copy does not end it, as it does not end the pointer.
	alias bool
	// called marks the loan a closure that calls a function value it
	// captured holds of that value: a borrow the call returns may be of
	// what the function value keeps. The closure itself reads the binding
	// afresh at each call, so only what a call of it returns holds the
	// loan, and the closure does not.
	called bool
	// view marks the loan a slice takes of the storage of the list it is
	// a view of, not of the binding that holds the list: for a list given
	// by value, that storage is the caller's.
	view bool
	// element marks a view of a list that is an element of the binding,
	// or of a part of one, rather than the list the binding holds there.
	element bool
	// cell marks a borrow, `&x` or `&mut x`, of the binding or a part of
	// it: what holds it is lent the place itself, as opposed to reading
	// what lies there, as a name for a part does.
	cell bool
	// kept marks the loan a call's result takes of where a function value
	// it was given is kept (keptAt): what the function value returns may
	// be of what it keeps. A function value read out of a parameter the
	// function was given by value is the caller's, and so is what it
	// keeps.
	kept bool
}

// overlap reports whether two paths into one binding name storage in common:
// one is the other, or contains it.
func overlap(a, b string) bool {
	if len(a) < len(b) {
		a, b = b, a
	}
	return strings.HasPrefix(a, b) && (len(a) == len(b) || a[len(b)] == '.')
}

// place resolves a chain of field selections to the binding it starts from
// and the path it selects. ok is false when e is not such a chain, or when it
// goes through a pointer.
func place(e *air.Expr) (root air.LocalID, path string, ok bool) {
	return placeFrom(e, localOf)
}

// placeFrom is place with rootOf saying which expressions are bindings.
func placeFrom(e *air.Expr, rootOf func(*air.Expr) (air.LocalID, bool)) (root air.LocalID, path string, ok bool) {
	var fields []int
	for e != nil && (e.Kind == air.ExprGetField || e.Kind == air.ExprTupleElem) && e.Target != nil {
		payload, _ := e.Payload.(*air.FieldExprPayload)
		if payload == nil {
			return 0, "", false
		}
		fields = append(fields, payload.Field)
		e = e.Target
	}
	root, ok = rootOf(e)
	if !ok {
		return 0, "", false
	}
	return root, fieldPath(fields), true
}

// fieldPath spells the path of fields, collected innermost last.
func fieldPath(fields []int) string {
	var sb strings.Builder
	for i := len(fields) - 1; i >= 0; i-- {
		sb.WriteByte('.')
		sb.WriteString(strconv.Itoa(fields[i]))
	}
	return sb.String()
}

// holderOf returns what a borrowed place lies in for the borrow rules: the
// place itself, or, for a place in an element (`xs[i]`, `xs[i].x`), the
// collection holding it, since which element is not known until the
// program runs.
func holderOf(e *air.Expr) *air.Expr {
	holder := e
	for e != nil && e.Target != nil {
		switch e.Kind {
		case air.ExprListAt:
			holder = e.Target
		case air.ExprGetField, air.ExprTupleElem, air.ExprDeref:
		default:
			return holder
		}
		e = e.Target
	}
	return holder
}

// indexesOf returns the indexes of the elements along a borrowed place.
func indexesOf(e *air.Expr) []*air.Expr {
	var indexes []*air.Expr
	for e != nil && e.Target != nil {
		switch e.Kind {
		case air.ExprListAt:
			if len(e.Args) > 0 {
				indexes = append(indexes, &e.Args[0])
			}
		case air.ExprGetField, air.ExprTupleElem, air.ExprDeref:
		default:
			return indexes
		}
		e = e.Target
	}
	return indexes
}

// via is place for a chain that may also step through a pointer with `.*`:
// it resolves what a pointer binding is used to reach.
func via(e *air.Expr) (root air.LocalID, path string, ok bool) {
	return viaFrom(e, localOf)
}

// viaFrom is via with rootOf saying which expressions are bindings.
func viaFrom(e *air.Expr, rootOf func(*air.Expr) (air.LocalID, bool)) (root air.LocalID, path string, ok bool) {
	var fields []int
	for e != nil && e.Target != nil {
		if e.Kind == air.ExprDeref {
			e = e.Target
			continue
		}
		if e.Kind != air.ExprGetField && e.Kind != air.ExprTupleElem {
			break
		}
		payload, _ := e.Payload.(*air.FieldExprPayload)
		if payload == nil {
			return 0, "", false
		}
		fields = append(fields, payload.Field)
		e = e.Target
	}
	root, ok = rootOf(e)
	if !ok {
		return 0, "", false
	}
	return root, fieldPath(fields), true
}

// reach resolves the place e names to the binding it lies in and the path
// of fields from that binding to it, through every kind of expression that
// names a part of its target in place: fields, tuple parts, dereferences,
// elements, map entries, slices, and the wrappers, unwrappings and
// fallbacks writeUseOf passes a value through. Below an element, or a
// value passed through, which part is not known, so the path stops at the
// field above it: `p.rows[0][0]` is `.rows` of p, `p[0][0]` the whole of
// p. exact is set when the path names e itself. ok is false only when e
// lies in no binding at all, as a part of a value a call returns does.
func reach(e *air.Expr, rootOf func(*air.Expr) (air.LocalID, bool)) (root air.LocalID, path string, exact, ok bool) {
	var fields []int
	exact = true
	for e != nil {
		if root, ok := rootOf(e); ok {
			return root, fieldPath(fields), exact, true
		}
		if e.Target == nil {
			return 0, "", false, false
		}
		switch use := writeUseOf(e.Kind); {
		case e.Kind == air.ExprGetField || e.Kind == air.ExprTupleElem:
			payload, _ := e.Payload.(*air.FieldExprPayload)
			if payload == nil {
				fields, exact = nil, false
			} else {
				fields = append(fields, payload.Field)
			}
		case e.Kind == air.ExprDeref:
		case use == usePlace || use == usePass:
			// Which element, or which value, is not known: what lies
			// below the place is all that is.
			fields, exact = nil, false
		default:
			return 0, "", false, false
		}
		e = e.Target
	}
	return 0, "", false, false
}

// reach is reach for a root that is a binding or a `mut` module binding.
func (b *borrowCheck) reach(e *air.Expr) (air.LocalID, string, bool, bool) {
	return reach(e, b.rootOf)
}

// loans maps each loan a value carries to where it was made.
type loans map[loan]air.SourcePos

func (l loans) add(other loans) loans {
	if len(other) == 0 {
		return l
	}
	if l == nil {
		l = loans{}
	}
	for key, pos := range other {
		if _, ok := l[key]; !ok {
			l[key] = pos
		}
	}
	return l
}

// localSet is a set of local IDs.
type localSet []uint64

func newLocalSet(n int) localSet { return make(localSet, (n+63)/64) }

func (s localSet) has(local air.LocalID) bool {
	i := int(local)
	return i >= 0 && i/64 < len(s) && s[i/64]&(1<<(uint(i)%64)) != 0
}

func (s localSet) add(local air.LocalID) {
	if i := int(local); i >= 0 && i/64 < len(s) {
		s[i/64] |= 1 << (uint(i) % 64)
	}
}

func (s localSet) remove(local air.LocalID) {
	if i := int(local); i >= 0 && i/64 < len(s) {
		s[i/64] &^= 1 << (uint(i) % 64)
	}
}

func (s localSet) clone() localSet { return append(localSet(nil), s...) }

// union adds other to s and reports whether s grew.
func (s localSet) union(other localSet) bool {
	grew := false
	for i := range s {
		if merged := s[i] | other[i]; merged != s[i] {
			s[i] = merged
			grew = true
		}
	}
	return grew
}

type borrowCheck struct {
	m *mover
	// placed holds, for a name bound to a part of another binding's value
	// (a pattern's, or a `let` of a field or an element), the places that
	// name reads in place (inPlace, nameLoans), so that a value taken out
	// of it carries what the value borrows and not those places.
	placed map[air.LocalID]map[placeKey]bool
	// elements is set while a change through a view is checked: it
	// replaces elements of the list, and other views of it see the change.
	elements bool
	// throughCopy is set while a copy of a pointer is handed on for
	// writing: the other copies of the pointer are not in its way.
	throughCopy bool
	// subjectDone holds the matches whose subject has been walked.
	subjectDone map[*air.Expr]bool
	// liveAfter holds, for each statement, the bindings mentioned at any
	// point the program can reach after it.
	liveAfter map[*air.Stmt]localSet
	// ending holds the bindings that are done with when their block ends.
	ending map[air.LocalID]bool
	// liveEnd holds, for each block, the bindings mentioned at any point
	// the program can reach once the block is done.
	liveEnd map[*air.Block]localSet
	// held is the loans each binding's value may carry.
	held map[air.LocalID]loans
	// slotNeeds is what the verifier expects of assignedBy (noteSlotNeeds).
	slotNeeds []slotNeed
	// assignedBy holds, for a binding a closure made here assigns (a
	// capture by slot), the loans of every such closure: the closure may
	// run at any point after it is made and give the binding a value that
	// borrows anything it does. The binding holds them for the rest of
	// the function, whatever it is given here (hold).
	assignedBy map[air.LocalID]loans
	// live is liveAfter for the statement being checked.
	live localSet
	pos  air.SourcePos
	// readOnlyLocals remembers, for each pointer binding, whether it can
	// only be read through.
	readOnlyLocals map[air.LocalID]bool
	// pointerRoots remembers pointerRoot.
	pointerRoots map[air.LocalID]air.LocalID
	// replaced is the binding the statement being checked assigns, when its
	// new value does not depend on its old one. The loans its old value
	// carried are done with once the new value is worked out, so they do not
	// stand in the way of working it out. It is -1 otherwise.
	replaced air.LocalID
	// catches holds the catch blocks of the function's tries, whose value
	// the function returns in place of its own.
	catches map[*air.Block]bool
	// exits holds, while liveness walks a loop, what is in use after each
	// loop around it: where a `break` goes on.
	exits []localSet
	// unaccounted holds what verifyLoans found a borrow does not carry the
	// loans of, reported once the function is known to have no errors.
	unaccounted []unaccounted
	// goneRoots names each operand of a call that is gone after the
	// statement (mover.gone) as a root of its own, past the function's
	// bindings and the module's: a borrow the call returns of it holds a
	// loan of that root. goneOf says which operand a root is, and
	// pendingGone lists the roots made by the statements being checked,
	// innermost last, which are judged when their statement is done.
	goneRoots   map[goneKey]air.LocalID
	goneOf      map[air.LocalID]goneKey
	pendingGone []air.LocalID
	// keepGone is set for the statement that binds what a `for` loop
	// walks, whose temporaries block frees after the loop.
	keepGone     bool
	goneReported map[air.LocalID]bool
	// within is what is kept of the order within a statement.
	within *within
}

type goneKey struct {
	call *air.Expr
	part int
}

// goneRoot returns the root that stands for operand part of call e, which
// is gone after the statement, and lists it with its statement's.
func (b *borrowCheck) goneRoot(e *air.Expr, part int) air.LocalID {
	key := goneKey{call: e, part: part}
	if root, ok := b.goneRoots[key]; ok {
		// Made again, as on a second pass through a loop.
		if !slices.Contains(b.pendingGone, root) {
			b.pendingGone = append(b.pendingGone, root)
		}
		return root
	}
	if b.goneRoots == nil {
		b.goneRoots = map[goneKey]air.LocalID{}
		b.goneOf = map[air.LocalID]goneKey{}
		b.goneReported = map[air.LocalID]bool{}
	}
	root := air.LocalID(len(b.m.fn.Locals) + len(b.m.a.program.Globals) + len(b.goneRoots))
	b.goneRoots[key] = root
	b.goneOf[root] = key
	b.pendingGone = append(b.pendingGone, root)
	return root
}

// goneLoans returns the loans a borrow call e returns holds of its operands
// that are gone after the statement.
func (b *borrowCheck) goneLoans(e *air.Expr) loans {
	result := loans{}
	for part := range b.m.gone[e] {
		result = result.add(loans{loan{root: b.goneRoot(e, part)}: b.pos})
	}
	return result
}

// goneAfter refuses a borrow of an operand gone after its statement that
// is still in use once the statement is done: a temporary is freed then.
// A borrow used only within the statement, as by a match whose arms copy
// out of it, an interpolation or a call that returns nothing borrowed, is
// fine. roots are the operands made by the statement.
func (b *borrowCheck) goneAfter(roots []air.LocalID) {
	for _, root := range roots {
		if b.goneReported[root] {
			continue
		}
		holder, made, _, found := b.conflict(root, "", false, -1)
		if !found {
			continue
		}
		b.reportGone(root, fmt.Sprintf("%s still borrows it here", b.borrower(holder)), made)
	}
}

func (b *borrowCheck) reportGone(root air.LocalID, note string, related air.SourcePos) {
	key := b.goneOf[root]
	what := b.m.gone[key.call][key.part]
	b.goneReported[root] = true
	pos := b.pos
	if what.pos.Line > 0 {
		b.pos = what.pos
	}
	b.report(what.message, what.help, related, note)
	b.pos = pos
}

// isGone reports whether root stands for an operand gone after its
// statement (goneRoot).
func (b *borrowCheck) isGone(root air.LocalID) bool {
	_, ok := b.goneOf[root]
	return ok
}

// inconsistent records what a verifier found, to be reported as the
// compiler's error once the function is known to have no errors.
func (b *borrowCheck) inconsistent(what string) {
	b.unaccounted = append(b.unaccounted, unaccounted{what: what, pos: b.pos})
}

type unaccounted struct {
	what string
	pos  air.SourcePos
}

// The names a program binds to part of another binding's value, an element
// (`let x = xs[i]`), a pattern's part, a loop's item, read it where it is.
// A name of a type that copies implicitly holds a value of its own in the
// program's terms: reading it in place is an optimisation and must not be
// seen. So it takes a loan of what it reads that conflicts with nothing,
// and a change, move or end of that binding while the name is still in
// use has the name copy its value where it is bound (FunctionPlan.Copied)
// instead of being an error.

// readsFrom returns the loans of the bindings the value of e is read from,
// where e reads it in place: a binding or a part of one, an element of a
// collection a binding holds, through wrappers, unwrappings, and the
// values of blocks and conditionals. Any other expression is taken to read
// every binding it mentions.
func (b *borrowCheck) readsFrom(e *air.Expr) loans {
	if e == nil {
		return nil
	}
	if root, path, ok := b.place(e); ok && !b.holder(b.localType(root)) {
		// What a name reads in place reads in turn.
		result := loans{}.add(b.held[root])
		result[loan{root: root, path: path}] = b.pos
		return result
	}
	if root, path, ok := b.via(e); ok && b.pointer(root) {
		// What a pointer reaches, read from the pointer and from whatever
		// the pointer borrowed: a change made through the pointer is a
		// change to it.
		result := loans{}.add(b.held[root])
		result[loan{root: root, path: path}] = b.pos
		return result
	}
	if _, _, ok := b.place(e); ok {
		// A function value owns nothing to read in place.
		return nil
	}
	switch e.Kind {
	case air.ExprListAt, air.ExprListAtChecked, air.ExprMapGet, air.ExprMapKeyAt, air.ExprMapValueAt:
		// An element lies in its collection; which one is not known until
		// the program runs.
		return b.readsFrom(e.Target)
	case air.ExprGetField, air.ExprTupleElem, air.ExprDeref:
		// A part of an element, or of what a pointer an element holds
		// points at, lies where the element does.
		if e.Target != nil {
			return b.readsFrom(e.Target)
		}
	}
	// fresh, all: what bindings e reads; a source a binding holds is read below.
	if b.m.fresh(e) {
		return nil
	}
	var result loans
	if flowOf(e.Kind) != flowOwn {
		// The value is one of the values e hands on: see eachSource.
		eachSource(e, func(source *air.Expr) {
			if source != e {
				result = result.add(b.readsFrom(source))
			}
		})
		return result
	}
	eachExprIn(e, func(x *air.Expr) {
		if root, ok := b.rootOf(x); ok && !b.holder(b.localType(root)) {
			result = result.add(b.held[root])
			result = result.add(loans{loan{root: root}: b.pos})
		}
	})
	return result
}

// compilerLoans returns the loans a binding the compiler makes takes of what
// it reads in place: every binding it is read from, through elements,
// wrappers and blocks as readsFrom finds them. A value that owns nothing,
// such as the end of a range, is a copy and borrows nothing.
func (b *borrowCheck) compilerLoans(local air.LocalID, e *air.Expr) loans {
	t := b.localType(local)
	if b.holder(t) || !b.m.movable(t) && !b.m.implicit(t) || b.m.holdsNewValues(local) {
		return nil
	}
	result := loans{}
	for key, pos := range b.readsFrom(e) {
		key.mutable = false
		key.copies, key.name = false, 0
		result[key] = pos
	}
	return result
}

// placeKey names a place a loan is of.
type placeKey struct {
	root air.LocalID
	path string
}

// notePlaces records that the name local reads the places of found in place,
// and returns found.
func (b *borrowCheck) notePlaces(local air.LocalID, found loans) loans {
	if len(found) == 0 {
		return found
	}
	if b.placed == nil {
		b.placed = map[air.LocalID]map[placeKey]bool{}
	}
	if b.placed[local] == nil {
		b.placed[local] = map[placeKey]bool{}
	}
	for key := range found {
		b.placed[local][placeKey{key.root, key.path}] = true
	}
	return found
}

// nameLoans returns the loans the name local takes when it is bound to the
// value of e where e keeps it, as a part of another binding's value. A
// part that owns storage never copies implicitly, so a name for one
// borrows what it reads, as the guide has it: the element still belongs
// to the collection.
func (b *borrowCheck) nameLoans(local air.LocalID, e *air.Expr) loans {
	if !b.m.shared[local] {
		return nil
	}
	copies := b.m.implicit(b.localType(local))
	if !copies && !b.m.movable(b.localType(local)) {
		return nil
	}
	result := loans{}
	for key, pos := range b.readsFrom(e) {
		if key.copies {
			// A loan the name it reads in place holds: that name copies.
			result[key] = pos
			continue
		}
		key.mutable = false
		key.copies = copies
		if copies {
			key.name = local
		}
		result[key] = pos
	}
	return result
}

// checkBorrows reports the borrow errors in the function m has walked.
func checkBorrows(m *mover) {
	b := &borrowCheck{m: m, liveAfter: map[*air.Stmt]localSet{}, liveEnd: map[*air.Block]localSet{}, held: map[air.LocalID]loans{}, assignedBy: map[air.LocalID]loans{}, pos: m.fn.Pos, readOnlyLocals: map[air.LocalID]bool{}, pointerRoots: map[air.LocalID]air.LocalID{}, replaced: -1, subjectDone: map[*air.Expr]bool{}, within: newWithin()}
	b.ending = map[air.LocalID]bool{}
	b.catches = map[*air.Block]bool{}
	eachExpr(&m.fn.Body, func(e *air.Expr) {
		if payload, _ := e.Payload.(*air.TryExprPayload); payload != nil {
			b.catches[&payload.Catch] = true
		}
	})
	for blk := range m.scopes {
		for _, local := range m.scoped(blk) {
			b.ending[local] = true
		}
	}
	n := len(m.fn.Locals)
	// Deferred work runs when the function exits, so what it mentions stays
	// in use until then.
	atExit := newLocalSet(n)
	eachStmt(&m.fn.Body, func(st *air.Stmt) {
		if st.Kind == air.StmtDefer {
			deferred := b.liveBlock(&st.Body, newLocalSet(n))
			for _, e := range []*air.Expr{st.Value, st.Expr, st.Target, st.Condition} {
				deferred = b.liveExpr(e, deferred)
			}
			atExit.union(deferred)
		}
	})
	// A binding of the enclosing function a closure assigns (a capture
	// by slot) outlives the closure's call, so what it holds as the call
	// ends is still in use.
	for _, captured := range m.fn.Captures {
		if captured.Mode == air.CaptureSlot {
			atExit.add(captured.Local)
		}
	}
	b.within.exit = atExit
	b.liveBlock(&m.fn.Body, atExit)
	b.live = atExit
	b.block(&m.fn.Body)
	if pos := m.fn.Body.ResultPos; pos.Line > 0 {
		b.pos = pos
	}
	// What the function's result or a catch block moves is moved as the
	// function returns: only deferred work runs after it.
	for _, local := range m.takes[m.exitPos()] {
		b.used(local, "", false, "moved")
	}
	for _, part := range m.partTakes[m.exitPos()] {
		b.used(part.local, part.path, false, "moved")
	}
	b.returned(m.fn.Body.Result)
	b.slotsKept()
	if VerifyPlans {
		b.verifySlotsKept()
	}
	if len(Errors(m.c.diagnostics)) == 0 {
		// A program with errors is not built: a borrow it refuses carries
		// what it likes.
		for _, u := range b.unaccounted {
			m.internal(u.what, u.pos)
		}
	}
}

// ---- liveness ----

// liveBlock records what is in use after each statement of blk, given what
// is in use after the block, and returns what is in use before it.
func (b *borrowCheck) liveBlock(blk *air.Block, out localSet) localSet {
	if known, ok := b.liveEnd[blk]; ok {
		known.union(out)
	} else {
		b.liveEnd[blk] = out.clone()
	}
	cur := b.liveExpr(blk.Result, out.clone())
	for i := len(blk.Stmts) - 1; i >= 0; i-- {
		st := &blk.Stmts[i]
		if known, ok := b.liveAfter[st]; ok {
			// A loop body is walked until nothing changes.
			known.union(cur)
		} else {
			b.liveAfter[st] = cur.clone()
		}
		cur = b.liveStmt(st, cur)
	}
	return cur
}

func (b *borrowCheck) liveStmt(st *air.Stmt, out localSet) localSet {
	switch st.Kind {
	case air.StmtWhile, air.StmtForMap:
		// What the loop mentions is in use for the whole loop, because any
		// pass may be followed by another, except after a `break`, which
		// goes on with what follows the loop.
		in := out.clone()
		b.exits = append(b.exits, out)
		defer func() { b.exits = b.exits[:len(b.exits)-1] }()
		for {
			body := b.liveBlock(&st.Body, in.clone())
			for _, e := range []*air.Expr{st.Condition, st.Value, st.Expr, st.Target} {
				body = b.liveExpr(e, body)
			}
			if !in.union(body) {
				return in
			}
		}
	case air.StmtBreak:
		if len(b.exits) > 0 {
			return b.exits[len(b.exits)-1].clone()
		}
		return out
	case air.StmtDefer:
		return out
	}
	cur := out
	if st.Kind == air.StmtLet || st.Kind == air.StmtAssign && !mentions(st.Value, st.Local) {
		// A binding is not in use before the statement that declares it,
		// nor its old value before an assignment that does not read it.
		cur.remove(st.Local)
	}
	for _, e := range []*air.Expr{st.Condition, st.Target, st.Expr, st.Value} {
		cur = b.liveExpr(e, cur)
	}
	return b.liveBlock(&st.Body, cur)
}

func (b *borrowCheck) liveExpr(e *air.Expr, out localSet) localSet {
	if e == nil {
		return out
	}
	b.noteLiveAt(e, out)
	b.pinLends(e, out)
	if local, ok := localOf(e); ok {
		out.add(local)
		return out
	}
	if e.Kind == air.ExprMakeClosure {
		if payload, _ := e.Payload.(*air.CallExprPayload); payload != nil {
			for _, local := range payload.CaptureLocals {
				out.add(local)
			}
		}
		return out
	}
	if before, bodies, bound, ok := selectArms(e); ok {
		// Every arm's channel and value are evaluated before one arm's
		// body runs.
		in := newLocalSet(len(b.m.fn.Locals))
		for _, body := range bodies {
			in.union(b.liveBlock(body, out.clone()))
		}
		for _, local := range bound {
			in.remove(local)
		}
		for i := len(before) - 1; i >= 0; i-- {
			in = b.liveExpr(before[i], in)
		}
		return in
	}
	// A conditional's branches are alternatives: what one mentions is not in
	// use inside another.
	var branches []*air.Block
	var before []*air.Expr
	if eachResult(e, func(blk *air.Block) { branches = append(branches, blk) }, func(child *air.Expr) { before = append(before, child) }) {
		in := newLocalSet(len(b.m.fn.Locals))
		after := out
		if _, isTry := e.Payload.(*air.TryExprPayload); isTry {
			// A try that succeeds skips its catch block, and the function
			// returns the catch block's value: what is in use after it is
			// what is in use as the function returns.
			in.union(out)
			after = b.within.exit
		}
		for _, branch := range branches {
			in.union(b.liveBlock(branch, after.clone()))
		}
		// A name a pattern binds is bound anew each time the expression
		// runs, before any branch reads it.
		for _, local := range patternNames(e) {
			in.remove(local)
		}
		for i := len(before) - 1; i >= 0; i-- {
			in = b.liveExpr(before[i], in)
		}
		return in
	}
	type part struct {
		expr  *air.Expr
		block *air.Block
	}
	var parts []part
	eachOperand(e, func(child *air.Expr) { parts = append(parts, part{expr: child}) }, func(blk *air.Block) { parts = append(parts, part{block: blk}) })
	if changesInPlace(e.Kind) && e.Target != nil {
		// The change is made where the target is once the operands are
		// done: what the target reads the place through is in use until
		// then.
		eachExprIn(e.Target, func(x *air.Expr) {
			if local, ok := localOf(x); ok {
				out.add(local)
			}
		})
	}
	for i := len(parts) - 1; i >= 0; i-- {
		if parts[i].block != nil {
			out = b.liveBlock(parts[i].block, out)
		} else {
			out = b.liveExpr(parts[i].expr, out)
		}
	}
	return out
}

// ---- loans ----

// holder reports whether a binding of the type carries borrows rather than
// being something that can be borrowed: a pointer or a function value.
func (b *borrowCheck) holder(id air.TypeID) bool {
	types := b.m.a.types
	if types.isPointer(id) {
		return true
	}
	info := types.info(id)
	return info != nil && info.Kind == air.TypeFunction
}

func (b *borrowCheck) localType(local air.LocalID) air.TypeID {
	if local >= 0 && int(local) < len(b.m.fn.Locals) {
		return b.m.fn.Locals[local].Type
	}
	if g, ok := b.rootGlobal(local); ok {
		return b.m.a.program.Globals[g].Type
	}
	return air.NoType
}

// outlives reports whether the closure made by e is kept past this call. Such
// a closure owns what it captures instead of borrowing it.
func (b *borrowCheck) outlives(e *air.Expr) bool {
	return b.m.fibers[e] || b.m.flow.siteState(e) == stored
}

// loansOf returns the loans the value of e carries. fresh is set when e is a
// pointer to a value the expression itself creates.
func (b *borrowCheck) loansOf(e *air.Expr) (result loans, fresh bool) {
	if e == nil {
		return nil, false
	}
	switch e.Kind {
	case air.ExprLoadLocal:
		local, _ := localOf(e)
		if b.carrier(e.Type) {
			// A pointer, a function value, or a value that holds one, as
			// a Maybe of a borrow or of a closure does.
			carried := b.carried(local)
			if len(b.m.moves[e]) > 0 && len(b.placed[local]) > 0 {
				// The value is taken out of the name, and out of the place
				// the name read it in: it is no longer there, and carries
				// what it borrows, not the place.
				kept := loans{}
				for key, pos := range carried {
					if !b.placed[local][placeKey{key.root, key.path}] {
						kept[key] = pos
					}
				}
				carried = kept
			}
			return carried, false
		}
		return nil, false
	case air.ExprMutRef:
		payload, _ := e.Payload.(*air.ReferenceExprPayload)
		if payload == nil {
			return nil, false
		}
		switch payload.Mode {
		case air.FreshValue:
			// A cell made for the value: the value carries what it borrows,
			// as a slice does the list it is a view of.
			inner, _ := b.loansOf(e.Target)
			return inner, true
		case air.ExistingReference:
			return b.loansOf(e.Target)
		}
		borrowed := holderOf(e.Target)
		if root, path, _, ok := b.reach(borrowed); ok && (!b.holder(b.localType(root)) || b.pointer(root)) {
			// A name that reads its value in place lends what it reads too;
			// a borrow of what a pointer points at is a borrow of whatever
			// the pointer borrowed, and of the pointer.
			result = loans{}.add(b.held[root])
			result[loan{root: root, path: path, mutable: !payload.ReadOnly, cell: true}] = b.pos
			// What the place is read from through an `or`, a block's
			// value or a call, beyond the binding reach followed.
			more, fresh := b.partLoans(e.Target, !payload.ReadOnly)
			return result.add(more), fresh
		}
		if root, ok := localOf(placeRoot(borrowed)); ok && b.holder(b.localType(root)) {
			more, fresh := b.partLoans(e.Target, !payload.ReadOnly)
			return b.carried(root).add(more), fresh
		}
		return b.partLoans(e.Target, !payload.ReadOnly)
	case air.ExprListSlice:
		// A slice is a view of the list it is of: it borrows what the list
		// is read from, as a pointer to it would.
		return b.viewed(e.Target), false
	case air.ExprMakeList, air.ExprMakeListSized, air.ExprMakeFixedArray, air.ExprMakeMap,
		air.ExprMakeStruct, air.ExprMakeTuple:
		// A value carries the loans of everything it holds.
		if !b.carrier(e.Type) {
			return nil, false
		}
		eachChild(e, func(part *air.Expr) {
			if b.carrier(part.Type) {
				inner, innerFresh := b.loansOf(part)
				result = result.add(inner)
				fresh = fresh || innerFresh
			}
		}, func(*air.Block) {})
		return result, fresh
	case air.ExprListAt, air.ExprListAtChecked, air.ExprMapGet, air.ExprMapKeyAt, air.ExprMapValueAt,
		air.ExprGetField, air.ExprTupleElem:
		// A part taken out of a value carries every loan the value does:
		// which loans are the part's is not known. What a pointer points
		// at carries none of the pointer's: a borrow cannot be stored in
		// a field, an element or an entry, and a closure kept in one owns
		// what it captured.
		if !b.carrier(e.Type) || e.Target == nil || b.m.a.types.isPointer(e.Target.Type) {
			return nil, false
		}
		return b.loansOf(e.Target)
	case air.ExprMakeClosure:
		payload, _ := e.Payload.(*air.CallExprPayload)
		if payload == nil || b.outlives(e) {
			return nil, false
		}
		child := b.m.a.functionByID(payload.Function)
		returns := child != nil && b.m.a.types.mayHoldPointer(child.Signature.Return)
		for i, local := range payload.CaptureLocals {
			slot := child != nil && i < len(child.Captures) && child.Captures[i].Mode == air.CaptureSlot
			if b.holder(b.localType(local)) {
				result = result.add(b.carried(local))
				switch {
				case !b.function(local):
				case !slot:
					// A copy of the function value, which shares what the
					// binding's value keeps.
					result = result.add(loans{loan{root: local}: b.pos})
				case returns:
					result = result.add(loans{loan{root: local, called: true}: b.pos})
				}
				continue
			}
			writes := slot
			result = result.add(b.held[local]).add(loans{loan{root: local, mutable: writes}: b.pos})
		}
		return result, false
	case air.ExprMaybeMap, air.ExprMaybeAndThen, air.ExprResultMap, air.ExprResultAndThen, air.ExprResultMapErr:
		// What the callback returns: what it borrows, what a closure it is
		// keeps, and what it is given of the value called on, which it
		// may return as it is or a view of.
		if !b.carrier(e.Type) {
			return nil, false
		}
		result = result.add(b.goneLoans(e))
		if e.Target != nil {
			inner, _ := b.loansOf(e.Target)
			result = result.add(inner)
			if b.m.a.types.mayHoldList(e.Target.Type) && !b.m.a.types.isPointer(e.Target.Type) {
				result = result.add(b.viewed(e.Target))
			}
		}
		for i := range e.Args {
			arg := &e.Args[i]
			inner, _ := b.loansOf(arg)
			for key, pos := range inner {
				key.called = false
				result = result.add(loans{key: pos})
			}
			if b.m.a.types.holdsFunction(arg.Type) {
				result = result.add(b.keptAt(arg))
			}
		}
		return result, false
	case air.ExprCall, air.ExprCallClosure, air.ExprCallTrait:
		if !b.carrier(e.Type) {
			return nil, false
		}
		result = result.add(b.goneLoans(e))
		for g, writes := range b.m.a.callReturns(e) {
			// A borrow of a module binding the function took.
			result = result.add(loans{loan{root: b.globalRoot(g), mutable: writes}: b.pos})
		}
		for _, i := range b.viewArgs(e) {
			// A view of a list the function was given by value.
			result = result.add(b.viewed(&e.Args[i]))
		}
		// With no lifetime annotations, a returned borrow may come from any
		// borrow the call was given.
		for _, arg := range b.callOperands(e) {
			if !b.carrier(arg.Type) {
				continue
			}
			if info := b.m.a.types.info(arg.Type); info != nil && info.Kind == air.TypeFunction && !b.m.a.types.mayHoldPointer(info.Return) {
				// A function that returns no borrow has none to pass back.
				continue
			}
			inner, _ := b.loansOf(arg)
			if b.m.a.types.holdsFunction(arg.Type) {
				// Where a function value is read from is lent through
				// keptAt, as a place a closure is kept in, and not as
				// the place a name reads in place.
				inner = b.withoutPlaces(inner, arg)
			}
			for key, pos := range inner {
				// What a closure the call is given returns may borrow a
				// function value the closure calls.
				key.called = false
				result = result.add(loans{key: pos})
			}
			if b.m.a.types.holdsFunction(arg.Type) {
				// The callee, or a function value the call is given, may
				// return a borrow of what the closure keeps.
				result = result.add(b.keptAt(arg))
			}
		}
		return result, false
	}
	if flowOf(e.Kind) != flowOwn {
		// The value is one of the values e hands on, through wrappers,
		// unwrappings, both sides of an `or`, and the results of blocks:
		// see eachSource.
		eachSource(e, func(source *air.Expr) {
			if source == e {
				return
			}
			inner, innerFresh := b.loansOf(source)
			result = result.add(inner)
			fresh = fresh || innerFresh
		})
	}
	return result, fresh
}

// placeBase returns the value a place is a part of: what is left of e once
// the elements, entries, fields and dereferences along it are taken away.
func placeBase(e *air.Expr) *air.Expr {
	for e != nil && e.Target != nil {
		switch e.Kind {
		case air.ExprListAt, air.ExprListAtChecked, air.ExprMapGet, air.ExprGetField, air.ExprTupleElem, air.ExprDeref:
			e = e.Target
		default:
			return e
		}
	}
	return e
}

// partLoans returns the loans a borrow of the place e takes when the place
// is not in a binding: it is a part of a value an expression yields, such
// as a call's result, an `or`, an unwrapping or a block's value, as in
// `&get(&xs)[0]`. The borrow is of whatever that value may be read from:
// each binding it lies in is lent, as for `&xs[0]`, and the loans of a
// value that is or holds a pointer carry over, as for `&p[0]`. A value
// nothing keeps is refused where the borrow is made (refersToTemporary).
func (b *borrowCheck) partLoans(e *air.Expr, mutable bool) (result loans, fresh bool) {
	base := placeBase(e)
	if base == nil || localOrGlobal(base) {
		return nil, false
	}
	eachSource(base, func(source *air.Expr) {
		if root, path, _, ok := b.reach(source); ok {
			result = result.add(b.held[root])
			result = result.add(loans{loan{root: root, path: path, mutable: mutable, cell: true}: b.pos})
			return
		}
		inner, innerFresh := b.loansOf(source)
		result = result.add(inner)
		fresh = fresh || innerFresh
	})
	return result, fresh
}

func localOrGlobal(e *air.Expr) bool {
	if _, ok := localOf(e); ok {
		return true
	}
	return e.Kind == air.ExprLoadGlobal
}

// viewArgs returns the arguments given by value whose storage a view the
// call returns may be of: those callViews finds for a function whose body
// is known, and every argument that holds a list for a function value or a
// trait method, whose body is not (as tiedToResult has it).
func (b *borrowCheck) viewArgs(e *air.Expr) []int {
	if e.Kind == air.ExprCall {
		var result []int
		for _, i := range b.m.a.callViews(e) {
			if i < len(e.Args) {
				result = append(result, i)
			}
		}
		return result
	}
	if !b.m.a.types.mayHoldPointer(e.Type) {
		return nil
	}
	var result []int
	for i := range e.Args {
		if t := e.Args[i].Type; !b.m.a.types.isPointer(t) && b.m.a.types.mayHoldList(t) {
			result = append(result, i)
		}
	}
	return result
}

// keptAt returns the loans of where the function value e is kept. A
// closure that outlives the call it was made in owns what it captured, and
// a borrow it returns may be of that: such a borrow borrows the closure
// where it is kept, which is every binding the function value may be read
// from, through wrappers, unwrappings, `or`s, blocks, elements, entries and
// fields. A function value that may be gone after the statement is refused
// where it is called (mover.call) or passed (mover.callArgs).
func (b *borrowCheck) keptAt(e *air.Expr) loans {
	result := loans{}
	eachSource(e, func(source *air.Expr) {
		if local, ok := localOf(source); ok {
			if b.movedHere(source, local) {
				// The function value is moved into the call: the binding
				// no longer holds it, and what the call returns is of
				// what the value carries (what its closure borrows), not
				// of the binding.
				result = result.add(b.held[local])
				return
			}
			if places := b.placed[local]; len(places) > 0 {
				// A name for a part of another binding's value, as a
				// pattern or a loop binds: the function value is kept
				// where that part is.
				result = result.add(b.keptPlaces(local, map[air.LocalID]bool{}))
				return
			}
			if b.pointer(local) && !b.m.boxes(local) {
				// Read through a pointer: it is kept in what the pointer
				// points at, which the pointer's loans are of.
				for key, pos := range b.held[local] {
					key.called = false
					result = result.add(loans{key: pos})
				}
			}
			result = result.add(loans{loan{root: local, kept: true}: b.pos})
			return
		}
		if base := placeBase(source); base != nil && base != source {
			// A function value read out of a part of a value: it is kept
			// where that value is.
			result = result.add(b.keptAt(base))
			return
		}
		if source.Kind == air.ExprListSlice && source.Target != nil {
			result = result.add(b.keptAt(source.Target))
			return
		}
		for key, pos := range b.readsFrom(source) {
			key.mutable, key.copies, key.name, key.kept = false, false, 0, true
			result = result.add(loans{key: pos})
		}
	})
	return result
}

// keptPlaces returns kept loans of the places the name local reads in place,
// following a place that is itself such a name, as the list a loop walks
// is a name for the list it was given.
func (b *borrowCheck) keptPlaces(local air.LocalID, seen map[air.LocalID]bool) loans {
	result := loans{}
	seen[local] = true
	for place := range b.placed[local] {
		if len(b.placed[place.root]) > 0 && !seen[place.root] {
			result = result.add(b.keptPlaces(place.root, seen))
			continue
		}
		result = result.add(loans{loan{root: place.root, path: place.path, kept: true}: b.pos})
	}
	return result
}

// placesAmong reports whether local is a name that reads parts of other
// bindings in place (placed), each of which is among roots: a loan of the
// name is a loan of those places.
func (b *borrowCheck) placesAmong(local air.LocalID, roots map[air.LocalID]bool) bool {
	return b.placesAmongIn(local, roots, map[air.LocalID]bool{})
}

func (b *borrowCheck) placesAmongIn(local air.LocalID, roots map[air.LocalID]bool, seen map[air.LocalID]bool) bool {
	places := b.placed[local]
	if len(places) == 0 || seen[local] {
		return false
	}
	seen[local] = true
	for place := range places {
		if !roots[place.root] && !b.placesAmongIn(place.root, roots, seen) {
			return false
		}
	}
	return true
}

// withoutPlaces drops from found the loans of the places the name e is read
// out of reads in place (placed), which keptAt lends instead.
func (b *borrowCheck) withoutPlaces(found loans, e *air.Expr) loans {
	local, ok := bindingUnder(e)
	if !ok || len(b.placed[local]) == 0 {
		return found
	}
	kept := loans{}
	for key, pos := range found {
		if !b.placed[local][placeKey{key.root, key.path}] || key.kept {
			kept[key] = pos
		}
	}
	return kept
}

// movedHere reports whether reading local at e takes its value: a `move`,
// or a last use that moves it (the plan's Moves).
func (b *borrowCheck) movedHere(e *air.Expr, local air.LocalID) bool {
	for _, taken := range b.m.moves[e] {
		if taken == local {
			return true
		}
	}
	return false
}

// viewed returns the loans a view of the value of e takes: of the binding,
// or the part of one, it is read from in place, of what a pointer or a
// view it is read through borrows, and of every binding an expression that
// makes it reads.
func (b *borrowCheck) viewed(e *air.Expr) loans {
	result := loans{}.add(b.readsFrom(e))
	if b.holder(e.Type) {
		// A view of a view, or of what a pointer points at.
		inner, _ := b.loansOf(e)
		result = result.add(inner)
	}
	element := false
	eachExprIn(e, func(x *air.Expr) {
		switch x.Kind {
		case air.ExprListAt, air.ExprListAtChecked, air.ExprMapGet, air.ExprMapKeyAt, air.ExprMapValueAt:
			element = true
		}
	})
	views := loans{}
	for key, pos := range result {
		key.mutable, key.copies, key.name = false, false, 0
		key.element = key.element || element
		key.view = true
		views[key] = pos
	}
	return views
}

// inPlace returns the loan a binding takes when it is bound to the value of
// e without owning it: a borrow for reading of the binding e names, or of
// the part of it e selects.
func (b *borrowCheck) inPlace(e *air.Expr) loans {
	if !b.m.movable(e.Type) {
		return nil
	}
	if root, path, ok := b.place(e); ok && !b.holder(b.localType(root)) {
		return loans{loan{root: root, path: path}: b.pos}
	}
	if root, path, ok := b.via(e); ok && b.pointer(root) {
		// The value is reached through a pointer: it is read from the
		// pointer, and from whatever the pointer borrowed.
		result := loans{}.add(b.held[root])
		result[loan{root: root, path: path}] = b.pos
		return result
	}
	return nil
}

// carried returns the loans a copy of the pointer or function value in local
// carries. A binding that owns the cell it points at, as `let xs = &mut []`
// does, also lends that cell: the copy must be done with before the binding
// is bound again or gives its value up.
func (b *borrowCheck) carried(local air.LocalID) loans {
	result := loans{}.add(b.held[local])
	switch {
	case b.m.boxes(local):
		result = result.add(loans{loan{root: local, alias: true}: b.pos})
	case b.pointer(local):
		// A copy of a pointer reaches what the pointer does, so the pointer
		// is lent to it: for writing, unless it can only be read through.
		result = result.add(loans{loan{root: local, mutable: !b.readOnly(local), alias: true}: b.pos})
	}
	return result
}

// rebound ends the loans of the pointer in local, as local is bound to
// another pointer. What borrowed through the old pointer still carries the
// loans that pointer did, and no longer has anything to do with local. A
// binding that owns the cell it points at keeps its loans: binding it again
// frees the cell they refer to.
func (b *borrowCheck) rebound(local air.LocalID) {
	if !b.pointer(local) || b.m.boxes(local) {
		return
	}
	for _, carried := range b.held {
		for key := range carried {
			if key.root == local {
				delete(carried, key)
			}
		}
	}
}

// ownParam reports whether local is a parameter declared `own`, whose
// value the function frees as it returns.
func (b *borrowCheck) ownParam(local air.LocalID) bool {
	params := b.m.fn.Signature.Params
	return local >= 0 && int(local) < len(params) && params[local].Own
}

// function reports whether local holds a function value.
func (b *borrowCheck) function(local air.LocalID) bool {
	info := b.m.a.types.info(b.localType(local))
	return info != nil && info.Kind == air.TypeFunction
}

// calledOutOf checks a call of the function value e, or a hand-on of it to
// a call that may call it, as a call of each binding the value may be
// taken out of: through wrappers, unwrappings, both sides of an `or` and
// the results of blocks (eachSource).
func (b *borrowCheck) calledOutOf(e *air.Expr) {
	eachSource(e, func(source *air.Expr) {
		if local, ok := localOf(source); ok && b.callable(local) {
			b.used(local, "", false, "called")
		}
	})
}

// carrier reports whether a value of the type carries loans: it is a
// pointer, a view or a function value, or holds one anywhere but behind a
// pointer, as a Maybe of a borrow, a list of closures or a value of a type
// parameter (which may be instantiated to a borrow) does.
func (b *borrowCheck) carrier(t air.TypeID) bool {
	types := b.m.a.types
	return b.holder(t) || types.mayHoldPointer(t) || types.holdsFunction(t)
}

// callable reports whether the binding local holds a function value that
// may be called, bare or inside a Maybe, a Result or another value.
func (b *borrowCheck) callable(local air.LocalID) bool {
	return b.m.a.types.holds(b.localType(local), air.TypeFunction)
}

// pointer reports whether local is a pointer binding, which can be borrowed
// from as well as carry borrows.
func (b *borrowCheck) pointer(local air.LocalID) bool {
	return b.m.a.types.isPointer(b.localType(local))
}

// readOnly reports whether the pointer in local can only be read through:
// it is a `&T` parameter, or every value it is bound to is a `&` borrow or
// another such pointer. AIR gives `&T` and `&mut T` one type, so this is
// worked out from where the pointer comes from; a pointer of unknown origin
// counts as writable.
func (b *borrowCheck) readOnly(local air.LocalID) bool {
	if known, ok := b.readOnlyLocals[local]; ok {
		return known
	}
	// A binding defined in terms of itself is writable unless shown not.
	b.readOnlyLocals[local] = false
	result := false
	if params := b.m.fn.Signature.Params; local >= 0 && int(local) < len(params) {
		result = params[local].ReadOnly
	} else if defs, known := b.m.knownDefs(local); known && len(defs) > 0 {
		result = true
		for _, def := range defs {
			result = result && b.readOnlyValue(def)
		}
	}
	b.readOnlyLocals[local] = result
	return result
}

func (b *borrowCheck) readOnlyValue(e *air.Expr) bool {
	if e == nil {
		return false
	}
	switch e.Kind {
	case air.ExprLoadLocal:
		local, ok := localOf(e)
		return ok && b.readOnly(local)
	case air.ExprMutRef:
		payload, _ := e.Payload.(*air.ReferenceExprPayload)
		if payload == nil {
			return false
		}
		return payload.ReadOnly || (payload.Mode == air.ExistingReference && b.readOnlyValue(e.Target))
	}
	return false
}

// subject names what a loan is of, for a message: a binding, or what a
// pointer binding points at.
func (b *borrowCheck) subject(root air.LocalID) string {
	if b.pointer(root) && !b.m.boxes(root) {
		return "what `" + b.name(root) + "` points at"
	}
	return "`" + b.name(root) + "`"
}

// callOperands lists a call's receiver and arguments.
func (b *borrowCheck) callOperands(e *air.Expr) []*air.Expr {
	operands := make([]*air.Expr, 0, len(e.Args)+1)
	if e.Target != nil {
		operands = append(operands, e.Target)
	}
	for i := range e.Args {
		operands = append(operands, &e.Args[i])
	}
	return operands
}

// ---- checks ----

func (b *borrowCheck) name(local air.LocalID) string {
	if g, ok := b.rootGlobal(local); ok {
		return b.m.a.program.Globals[g].Name
	}
	return b.m.localName(local)
}

func (b *borrowCheck) report(message, help string, related air.SourcePos, note string) {
	b.m.c.add(Diagnostic{
		File: b.m.a.sourceFile(b.m.module), Pos: b.pos, Function: b.m.fn.Name,
		Message: message, Help: help, Related: related, RelatedNote: note,
	})
}

// holderKind is what a binding that holds a loan is to the storage the
// loan is of. kindOf says which; verdictOf says what each access to the
// storage does to each kind.
type holderKind uint8

const (
	// kindCopy is a copy of a pointer that can only read, or a copy of a
	// binding that owns the cell it points at, in a name or inside a
	// Maybe, a tuple or another value: it points at the same cell.
	kindCopy holderKind = iota + 1
	// kindWritingCopy is a copy of a pointer that can be written through.
	kindWritingCopy
	// kindWriter is a borrow for writing: `&mut x`, or a closure that
	// captured x for writing, a writer in waiting that writes when it is
	// called.
	kindWriter
	// kindView is a slice of the list.
	kindView
	// kindElementView is a slice of a list that is an element of it.
	kindElementView
	// kindCopyingReader is a name that reads a part in place and is copied
	// where it is bound instead when the part may change under it.
	kindCopyingReader
	// kindReader reads the storage in place: a name for a part, a loop, a
	// pattern name over a part, a read-only borrow, a closure that
	// captured it to read.
	kindReader
)

// access is what is done to the storage a loan is of.
type access uint8

const (
	// accessRead reads it.
	accessRead access = iota + 1
	// accessChange changes, assigns, moves or frees it directly.
	accessChange
	// accessHandOn hands a copy of a pointer to it on to be written
	// through.
	accessHandOn
	// accessThrough changes it through a copy or a borrow of a pointer to
	// it, or by calling a closure that captured one.
	accessThrough
	// accessElements replaces elements of a list through a slice of it.
	accessElements
)

// verdict is what an access does to a holder of a loan.
type verdict uint8

const (
	// unaffected: the holder is still right after the access.
	unaffected verdict = iota + 1
	// copiesInstead: the holder is a name that takes a copy where it is
	// bound.
	copiesInstead
	// refused: the access is refused while the holder is in use.
	refused
)

// verdictOf is the table of what each access does to each kind of holder.
//
//	                  read  change  hand on  through  elements
//	copy              -     refuse  -        -        -
//	writing copy      refuse refuse refuse   -        -
//	writer            refuse refuse refuse   refuse   refuse
//	view              -     refuse  refuse   refuse   -
//	element view      -     refuse  refuse   refuse   refuse
//	copying reader    -     copy    copy     copy     copy
//	reader            -     refuse  refuse   refuse   refuse
//
// Where a holder is more than one kind, kindOf picks by precedence: a
// copy of a pointer, then a copying reader, then a writer, then a view.
//
// A writer is refused against every access, and is itself refused where
// it is made against every reader then in use (a borrow for writing, or a
// closure capturing for writing, is a change at its creation); when a
// closure is called, what it changes through a pointer it captured is an
// access through.
func verdictOf(kind holderKind, how access) verdict {
	switch kind {
	case kindCopy:
		if how == accessChange {
			return refused
		}
		return unaffected
	case kindWritingCopy:
		if how == accessThrough || how == accessElements {
			return unaffected
		}
		return refused
	case kindWriter:
		return refused
	case kindView:
		if how == accessRead || how == accessElements {
			return unaffected
		}
		return refused
	case kindElementView, kindReader:
		if how == accessRead {
			return unaffected
		}
		return refused
	case kindCopyingReader:
		if how == accessRead {
			return unaffected
		}
		return copiesInstead
	}
	panic(fmt.Sprintf("ownership: no verdict for holder kind %d", kind))
}

// kindOf says what the binding local, holding key, is to what key is of.
func (b *borrowCheck) kindOf(local air.LocalID, key loan) holderKind {
	switch {
	case key.alias:
		// The holder holds the pointer itself, which a change through
		// another copy leaves pointing at the same cell: hold keeps the
		// mark for no other holder.
		if key.mutable {
			return kindWritingCopy
		}
		return kindCopy
	case key.copies:
		// Before a view: a name that copies is copied, whatever it reads
		// through, as `let e = s[0]` is when the list `s` views changes. A
		// replacement of elements through another slice leaves `s` as it
		// was, but may be of the element `e` reads in place.
		return kindCopyingReader
	case key.mutable:
		return kindWriter
	case key.view && key.element:
		return kindElementView
	case key.view:
		return kindView
	}
	return kindReader
}

// conflict looks for a loan that is still in use, covers storage in common
// with path in root, and cannot coexist with the access: reads when it
// only reads, through when it is made through the binding through, and
// otherwise a change, a hand-on or a replacement of elements, as the
// borrowCheck's state says. What each access does to each kind of holder
// is verdictOf's.
func (b *borrowCheck) conflict(root air.LocalID, path string, reads bool, through air.LocalID) (holder air.LocalID, made air.SourcePos, mutable, found bool) {
	how := accessChange
	switch {
	case reads:
		how = accessRead
	case through >= 0 && b.elements:
		how = accessElements
	case through >= 0:
		how = accessThrough
	case b.throughCopy:
		how = accessHandOn
	}
	for local, carried := range b.held {
		if !b.inUse(local, reads) || local == b.replaced || local == through {
			continue
		}
		if through >= 0 && b.borrowsHolder(through, local) {
			// The change is made through a copy or a borrow of the pointer
			// or view in local: what local reaches is reached the same way.
			continue
		}
		for key, pos := range carried {
			if key.root != root || key.called || !overlap(key.path, path) {
				continue
			}
			if key.alias && VerifyPlans && !b.holdsCopyOf(local, key.root) {
				b.inconsistent(fmt.Sprintf("`%s`, a `%s`, holds a loan of kind copy of `%s`, a `%s`, which it cannot hold",
					b.name(local), b.m.a.types.name(b.localType(local)), b.name(key.root), b.m.a.types.name(b.localType(key.root))))
			}
			switch verdictOf(b.kindOf(local, key), how) {
			case unaffected:
				continue
			case copiesInstead:
				b.m.copied[key.name] = true
				continue
			}
			// Report the same loan whatever order the map is walked in.
			if !found || local < holder {
				holder, made, mutable, found = local, pos, key.mutable, true
			}
		}
	}
	return holder, made, mutable, found
}

// changedThrough checks a change made through the pointer or function
// value in local where the change reaches another binding: a copy of a
// pointer reaches what that pointer does, and a closure what a pointer it
// captured does. A change through the copy, or a call of the closure, is
// a change through that pointer, for the bindings that read through it in
// place. A copy of a pointer that can be written through, or a closure
// that captured a binding for writing, holds a loan for writing, which
// lets nothing else use the pointer or the binding while it lasts; what is
// left is a binding that owns the cell it points at, as `let xs = &mut
// [..]` does, whose copies hold only a loan of the cell. It returns the
// first conflict it finds, with the binding the change reaches.
func (b *borrowCheck) changedThrough(local air.LocalID, path, what string) (root, holder air.LocalID, made air.SourcePos, mutable, found bool) {
	t := b.localType(local)
	if !b.carrier(t) {
		return 0, 0, air.SourcePos{}, false, false
	}
	// What holds a function value changes what its closure captured
	// when it is called: through a pointer it captured that can be
	// written through. A pointer, or a copy of one in a Maybe, changes
	// what it points at.
	function := !b.m.a.types.isPointer(t) && b.callable(local)
	for key := range b.held[local] {
		if !(key.alias || key.view) || key.mutable {
			// A loan for writing lets nothing else use what it borrows
			// while it lasts, so that is checked where it is made. A view
			// reaches the storage of the list it is of: a change through
			// it replaces elements of that list.
			continue
		}
		if function && !(b.pointer(key.root) && !b.readOnly(key.root)) {
			continue
		}
		// A change through a view replaces elements of the list it is of,
		// which leaves another view of that list as it was.
		b.elements = key.view && !key.element
		h, m, mu, f := b.conflict(key.root, key.path+path, false, local)
		b.elements = false
		if f && (!found || key.root < root) {
			root, holder, made, mutable, found = key.root, h, m, mu, true
		}
	}
	return root, holder, made, mutable, found
}

// borrowsHolder reports whether local holds a copy, or a borrow for
// writing, of the pointer or view in holder.
func (b *borrowCheck) borrowsHolder(local, holder air.LocalID) bool {
	if !b.m.a.types.isPointer(b.localType(holder)) {
		return false
	}
	for key := range b.held[local] {
		if key.root == holder && (key.alias || key.mutable) {
			return true
		}
	}
	return false
}

// borrower names the binding that holds a loan, for a message.
func (b *borrowCheck) borrower(holder air.LocalID) string {
	if isSourceBinding(b.m.fn, holder) {
		return "`" + b.name(holder) + "`"
	}
	return "the loop or match that is reading it"
}

func (b *borrowCheck) note(mutable bool) string {
	if mutable {
		return "borrowed for writing here"
	}
	return "borrowed here"
}

// used reports a use of root, or of the part of it at path, that an
// outstanding loan forbids. what completes the sentence "`root` is ... while
// ...".
func (b *borrowCheck) used(root air.LocalID, path string, reads bool, what string) {
	if !reads {
		b.logAccess(root, path, what)
		how := accessChange
		if b.throughCopy {
			how = accessHandOn
		}
		b.noteAccess(root, path, how, what)
	}
	holder, made, mutable, found := b.conflict(root, path, reads, -1)
	if !found && !reads {
		root, holder, made, mutable, found = b.changedThrough(root, path, what)
	}
	if !found {
		return
	}
	borrows := "borrows it"
	if mutable {
		borrows = "borrows it for writing"
	}
	help := fmt.Sprintf("finish using the borrow first, or work on `%s.copy()`", b.name(root))
	if b.pointer(root) {
		// A copy of what a pointer points at would take the change, and
		// what the pointer points at would not see it.
		help = fmt.Sprintf("finish using %s first, or make the change through it", b.borrower(holder))
	}
	if b.m.shared[holder] && isSourceBinding(b.m.fn, holder) {
		// A name for a part that owns storage: the direct fix is a name
		// for a copy of the part.
		help = fmt.Sprintf("finish using `%s` first, or bind it to a copy of the part it names, with `.copy()`", b.name(holder))
	}
	b.report(fmt.Sprintf("%s is %s while %s still %s", b.subject(root), what, b.borrower(holder), borrows),
		help, made, b.note(mutable))
}

func (b *borrowCheck) block(blk *air.Block) {
	// The statement a `for` loop's walked value is bound by lasts until
	// the loop is done (air.WalkedUntil): the temporaries it makes are
	// freed after the loop, as the native lowering frees them.
	walked := map[int][]int{}
	for i := range blk.Stmts {
		if until := air.WalkedUntil(blk.Stmts, i); until != i {
			walked[until] = append(walked[until], len(b.pendingGone))
			b.keepGone = true
		}
		b.stmt(&blk.Stmts[i])
		for _, mark := range walked[i] {
			b.releaseGone(&blk.Stmts[i], mark)
		}
	}
	outer := b.pos
	if blk.ResultPos.Line > 0 {
		b.pos = blk.ResultPos
	}
	if b.catches[blk] {
		outer := b.within.returning
		b.within.returning = true
		defer func() { b.within.returning = outer }()
	}
	b.expr(blk.Result)
	if VerifyPlans {
		b.verifyOrder([]*air.Expr{blk.Result}, map[air.LocalID]bool{})
		b.verifyOperands([]*air.Expr{blk.Result}, nil)
	}
	if b.catches[blk] {
		// What a catch block makes is returned, with the loans it carries
		// as they are while its bindings are still there.
		b.returned(blk.Result)
		b.slotsKept()
	}
	b.leave(blk)
	b.pos = outer
}

// leave ends the bindings that a block declared. Whatever they borrowed is
// free again, and nothing that outlasts the block may still borrow them.
func (b *borrowCheck) leave(blk *air.Block) {
	ending := b.m.scoped(blk)
	if len(ending) == 0 {
		return
	}
	for _, local := range boundWithin(blk) {
		delete(b.held, local)
	}
	outer := b.live
	if live, ok := b.liveEnd[blk]; ok {
		b.live = live
	}
	for _, local := range ending {
		if b.pointer(local) && !b.m.boxes(local) {
			// What a pointer points at outlasts the pointer. A copy of it
			// carries on with the loans the pointer had.
			b.rebound(local)
			continue
		}
		holder, made, mutable, found := b.conflict(local, "", false, -1)
		if !found {
			continue
		}
		b.report(fmt.Sprintf("`%s` is gone at the end of its block while %s still borrows it", b.name(local), b.borrower(holder)),
			fmt.Sprintf("declare `%s` before the block, or finish using the borrow inside it", b.name(local)), made, b.note(mutable))
	}
	b.live = outer
}

// patternNames lists the names e binds for its branches to read: a match's
// patterns, and a try's catch.
func patternNames(e *air.Expr) []air.LocalID {
	var names []air.LocalID
	switch payload := e.Payload.(type) {
	case *air.MatchExprPayload:
		if payload != nil {
			for i := range payload.Arms {
				for _, binding := range payload.Arms[i].Bindings {
					names = append(names, binding.Local)
				}
			}
		}
	case *air.MaybeMatchExprPayload:
		if payload != nil && payload.SomeLocal >= 0 {
			names = append(names, payload.SomeLocal)
		}
	case *air.TryExprPayload:
		if payload != nil && payload.CatchLocal >= 0 {
			names = append(names, payload.CatchLocal)
		}
	}
	return names
}

// boundWithin lists every binding that is bound somewhere inside blk: by a
// declaration, a loop, a pattern, or a `try` or `select` arm.
func boundWithin(blk *air.Block) []air.LocalID {
	var bound []air.LocalID
	eachStmt(blk, func(st *air.Stmt) {
		switch st.Kind {
		case air.StmtLet:
			bound = append(bound, st.Local)
		case air.StmtForMap:
			bound = append(bound, st.Local, st.ValueLocal)
		}
	})
	eachExpr(blk, func(e *air.Expr) {
		switch payload := e.Payload.(type) {
		case *air.MatchExprPayload:
			if payload != nil {
				for i := range payload.Arms {
					for _, binding := range payload.Arms[i].Bindings {
						bound = append(bound, binding.Local)
					}
				}
			}
		case *air.MaybeMatchExprPayload:
			if payload != nil {
				bound = append(bound, payload.SomeLocal)
			}
		case *air.TryExprPayload:
			if payload != nil && payload.CatchLocal >= 0 {
				bound = append(bound, payload.CatchLocal)
			}
		case *air.SelectExprPayload:
			if payload != nil {
				for i := range payload.Cases {
					if payload.Cases[i].HasBind {
						bound = append(bound, payload.Cases[i].BindLocal)
					}
				}
			}
		}
	})
	return bound
}

func (b *borrowCheck) stmt(st *air.Stmt) {
	errors := len(Errors(b.m.c.diagnostics))
	outerLive, outerPos, outerWithin := b.live, b.pos, withinMark{at: b.within.at, live: b.within.live}
	b.within.at, b.within.live = nil, nil
	defer b.restore(outerWithin)
	outerStmt := b.within.stmt
	b.within.stmt = st
	defer func() { b.within.stmt = outerStmt }()
	mark := len(b.pendingGone)
	// A loop's walked value is bound by a statement whose temporaries the
	// block frees after the loop.
	keep := b.keepGone
	b.keepGone = false
	if live, ok := b.liveAfter[st]; ok {
		b.live = live
	}
	if st.Pos.Line > 0 {
		b.pos = st.Pos
	}
	passes := 1
	if st.Kind == air.StmtWhile || st.Kind == air.StmtForMap {
		// A second pass sees the loans the first pass made late in the body.
		passes = 2
	}
	for pass := 0; pass < passes; pass++ {
		if st.Kind == air.StmtLet {
			// Each pass through a loop declares the binding anew.
			delete(b.held, st.Local)
			b.rebound(st.Local)
		}
		if st.Kind == air.StmtAssign && !mentions(st.Value, st.Local) {
			b.replaced = st.Local
		}
		for _, e := range []*air.Expr{st.Value, st.Expr, st.Target, st.Condition} {
			if e == nil {
				continue
			}
			switch {
			case e == st.Value && (st.Kind == air.StmtLet || st.Kind == air.StmtAssign):
				if local, ok := localOf(e); ok && b.pointer(local) {
					// The binding gets a copy of the pointer, which
					// received hands on.
					continue
				}
			case e == st.Target && (st.Kind == air.StmtSetField || st.Kind == air.StmtSetPointee):
				if root, _, _, ok := b.reach(e); ok && b.pointer(root) {
					// Checked below as a change to the part it names.
					continue
				}
			}
			b.expr(e)
		}
		b.replaced = -1
		if st.Kind != air.StmtDefer {
			b.block(&st.Body)
		}
	}
	if st.Pos.Line > 0 {
		b.pos = st.Pos
	}
	if live, ok := b.liveAfter[st]; ok {
		b.live = live
	}
	switch st.Kind {
	case air.StmtLet:
		if b.m.boxes(st.Local) && !b.ending[st.Local] {
			// The binding outlasts its block, so binding it again is what
			// frees the cell the previous pass made.
			b.used(st.Local, "", false, "bound again")
		}
		carried := b.received(st.Local, st.Value)
		if !isSourceBinding(b.m.fn, st.Local) {
			if !st.Take && !b.m.kept[st.Local] {
				// A binding the compiler makes for a value it reads in
				// place, such as the list a `for` loop walks, borrows that
				// value for as long as it is used, whatever its type: the
				// guide has a loop lend each item to its body. A loop that
				// takes the list borrows nothing, and neither does a tuple
				// taken to be taken apart.
				carried = carried.add(b.notePlaces(st.Local, b.inPlace(st.Value).add(b.compilerLoans(st.Local, st.Value))))
			}
		} else {
			carried = carried.add(b.notePlaces(st.Local, b.nameLoans(st.Local, st.Value)))
		}
		b.hold(st.Local, carried)
	case air.StmtForMap:
		for _, local := range []air.LocalID{st.Local, st.ValueLocal} {
			b.rebound(local)
			if st.Take {
				continue
			}
			b.hold(local, b.held[local].add(b.inPlace(st.Target)).add(b.nameLoans(local, st.Target)))
		}
	case air.StmtAssign:
		if !b.holder(b.localType(st.Local)) || b.function(st.Local) {
			// A function value that is replaced frees what it kept, which a
			// borrow it returned may be of.
			b.used(st.Local, "", false, "assigned")
		}
		if !mentions(st.Value, st.Local) {
			// What the binding held is replaced, and borrows nothing the
			// copies it is given are checked against.
			b.replaced = st.Local
		}
		carried := b.received(st.Local, st.Value)
		b.replaced = -1
		b.rebound(st.Local)
		// A name assigned a part of another binding's value reads it in
		// place, as one bound to it does.
		b.hold(st.Local, b.held[st.Local].add(carried).add(b.nameLoans(st.Local, st.Value)))
	case air.StmtSetField, air.StmtSetPointee:
		if root, path, exact, ok := b.reach(st.Target); ok && (b.pointer(root) || !b.holder(b.localType(root))) {
			if st.Kind == air.StmtSetField && exact {
				path += "." + strconv.Itoa(st.Field)
			}
			b.used(root, path, false, "changed")
		} else if g, ok := mutableGlobalUnder(b.m.a.program, st.Target); ok {
			b.used(b.globalRoot(g), "", false, "changed")
		}
		b.stored(st.Value, "a field")
		b.fieldInUse(st, errors)
	case air.StmtAssignGlobal:
		b.stored(st.Value, "a module binding")
		b.used(b.globalRoot(st.Global), "", false, "assigned")
	}
	for _, local := range b.m.takes[st.Pos] {
		if st.Pos.Line > 0 {
			b.used(local, "", false, "moved")
		}
	}
	for _, part := range b.m.partTakes[st.Pos] {
		if st.Pos.Line > 0 {
			// Only what borrows the part, or the value it is in, is in
			// the way: a name for another field still has it.
			b.used(part.local, part.path, false, "moved")
		}
	}
	if VerifyPlans && len(b.slotNeeds) > 0 {
		if live, ok := b.liveAfter[st]; ok {
			b.verifySlotNeeds(live)
		}
	}
	if VerifyPlans {
		b.verifyWithin(st)
	}
	if !keep {
		b.releaseGone(st, mark)
	}
	b.live, b.pos = outerLive, outerPos
}

// releaseGone frees the temporaries made since mark, after st: the
// statement that made them, or the loop that walks what it bound.
func (b *borrowCheck) releaseGone(st *air.Stmt, mark int) {
	if len(b.pendingGone) <= mark {
		return
	}
	outer := b.live
	if live, ok := b.liveAfter[st]; ok {
		b.live = live
	}
	b.goneAfter(b.pendingGone[mark:])
	b.pendingGone = b.pendingGone[:mark]
	b.live = outer
}

func (b *borrowCheck) expr(e *air.Expr) {
	if e == nil {
		return
	}
	defer b.restore(b.enter(e))
	start, errors := len(b.within.log), len(Errors(b.m.c.diagnostics))
	for _, local := range b.m.moves[e] {
		b.logAccess(local, "", "moved")
	}
	if take, ok := b.m.partsTaken[e]; ok {
		b.logAccess(take.local, take.path, "moved")
	}
	defer func() {
		b.within.spans[e] = [2]int{start, len(b.within.log)}
		b.operandsInUse(e, errors)
	}()
	types := b.m.a.types
	switch e.Kind {
	case air.ExprLoadLocal, air.ExprLoadGlobal, air.ExprGetField, air.ExprTupleElem, air.ExprDeref:
		if root, path, ok := b.via(e); ok {
			switch {
			case !b.holder(b.localType(root)):
				b.used(root, path, true, "read")
			case b.pointer(root):
				// Something is read through the pointer. Where the pointer
				// itself is copied or passed on, the statement or call that
				// does so says what the copy may do: see handed.
				b.used(root, path, true, "read")
			}
			return
		}
	case air.ExprMutRef:
		payload, _ := e.Payload.(*air.ReferenceExprPayload)
		if payload != nil && payload.Mode == air.AddressablePlace {
			borrowed := holderOf(e.Target)
			// What picks the element out is read as the borrow is made.
			for _, index := range indexesOf(e.Target) {
				b.expr(index)
			}
			if root, path, _, ok := b.reach(borrowed); ok && (!b.holder(b.localType(root)) || b.pointer(root)) {
				// A borrow made through a pointer is an access through it.
				if payload.ReadOnly {
					b.used(root, path, true, "borrowed")
				} else {
					b.used(root, path, false, "borrowed for writing")
				}
				return
			}
			if _, ok := localOf(placeRoot(borrowed)); ok {
				return
			}
			if g, ok := mutableGlobalUnder(b.m.a.program, borrowed); ok && !payload.ReadOnly {
				b.used(b.globalRoot(g), "", false, "borrowed for writing")
			}
		}
	case air.ExprMakeClosure:
		b.closure(e)
		return
	case air.ExprMatch:
		b.checkSubject(e)
		// A name bound by a pattern is part of the matched value.
		if payload, _ := e.Payload.(*air.MatchExprPayload); payload != nil {
			for i := range payload.Arms {
				for _, binding := range payload.Arms[i].Bindings {
					b.rebound(binding.Local)
					delete(b.held, binding.Local)
					if subject := matchSubject(e, payload, binding.Var); subject != nil {
						b.hold(binding.Local, b.received(binding.Local, subject).add(b.notePlaces(binding.Local, b.inPlace(subject).add(b.nameLoans(binding.Local, subject)))))
					}
				}
			}
		}
	case air.ExprMatchMaybe:
		b.checkSubject(e)
		if payload, _ := e.Payload.(*air.MaybeMatchExprPayload); payload != nil {
			b.rebound(payload.SomeLocal)
			delete(b.held, payload.SomeLocal)
			b.hold(payload.SomeLocal, b.received(payload.SomeLocal, e.Target).add(b.notePlaces(payload.SomeLocal, b.inPlace(e.Target).add(b.nameLoans(payload.SomeLocal, e.Target)))))
		}
	case air.ExprTryResult, air.ExprTryMaybe:
		// A `try` may return from the function here.
		b.slotsKept()
		if payload, _ := e.Payload.(*air.TryExprPayload); payload != nil && payload.CatchLocal >= 0 {
			b.rebound(payload.CatchLocal)
			delete(b.held, payload.CatchLocal)
			b.hold(payload.CatchLocal, b.received(payload.CatchLocal, e.Target))
		}
	case air.ExprMaybeMap, air.ExprMaybeAndThen, air.ExprResultMap, air.ExprResultAndThen, air.ExprResultMapErr:
		if VerifyPlans {
			b.verifyResultLoans(e)
		}
	case air.ExprCall, air.ExprCallClosure, air.ExprCallTrait:
		if VerifyPlans {
			b.verifyResultLoans(e)
		}
		b.call(e)
		b.changedByCall(e)
		// A pointer passed to a parameter that only reads through it is
		// only read through.
		for i := range e.Args {
			if local, ok := localOf(&e.Args[i]); ok && b.pointer(local) {
				if b.readOnly(local) || b.readsThrough(e, i) {
					b.handed(local, true)
					continue
				}
				// The function changes only the fields it may write.
				w := b.m.a.callWrites(e, i)
				if w.none() {
					b.handed(local, true)
				}
				for _, path := range w.paths() {
					b.used(local, path, false, "used for writing")
				}
				continue
			}
			if b.lentFields(e, i) {
				continue
			}
			if local, ok := localOf(&e.Args[i]); ok && b.callable(local) {
				// What it is given may call it, bare or out of the value
				// that holds it.
				b.used(local, "", false, "called")
				if !b.function(local) {
					b.expr(&e.Args[i])
				} else {
					// What it gives up is given up here.
					b.restore(b.enter(&e.Args[i]))
				}
				continue
			}
			if types.holds(e.Args[i].Type, air.TypeFunction) {
				// A function value taken out of a binding, as
				// `h.expect("f")`, which what it is given may call.
				b.calledOutOf(&e.Args[i])
			}
			if types.holdsPointer(e.Args[i].Type) && !types.isPointer(e.Args[i].Type) {
				// A value that holds a pointer, as a Maybe of one does,
				// passes on a copy of it.
				carried, _ := b.loansOf(&e.Args[i])
				b.handedIn(carried, b.readsThrough(e, i))
			}
			b.expr(&e.Args[i])
		}
		if local, ok := localOf(e.Target); ok && e.Kind == air.ExprCallClosure && b.function(local) {
			b.used(local, "", false, "called")
			return
		}
		if e.Kind == air.ExprCallClosure {
			// A closure taken out of the binding that holds it, as
			// `mf.expect("f")()` or `mf.or(g)()` does, is called as that
			// binding's.
			b.calledOutOf(e.Target)
		}
		b.expr(e.Target)
		return
	case air.ExprForeignCall, air.ExprForeignMethodCall:
		// C may call back a function the program exports. C may also be
		// given one value twice, and say what it does with it.
		if !b.lentToAssigner(e) {
			b.lentUnder(e)
		}
		b.changedByCall(e)
		if arg := handleArgument(e); arg != nil {
			b.storedInHandle(arg)
		}
	case air.ExprToAny, air.ExprInterfaceConversion:
		if info := types.info(e.Type); info != nil && info.Kind == air.TypeAny {
			operand := e.Target
			if operand == nil && len(e.Args) > 0 {
				operand = &e.Args[0]
			}
			if operand != nil && types.holdsPointer(operand.Type) {
				b.report("a borrow cannot be converted to `Any`", "convert a copy of the value it points at", air.SourcePos{}, "")
			}
		}
	}
	changed := false
	if changesInPlace(e.Kind) {
		// The value is changed where it is held, which no borrow of it may
		// be around to see.
		if root, path, _, ok := b.reach(e.Target); ok && (b.pointer(root) || !b.holder(b.localType(root))) {
			b.used(root, path, false, "changed")
			changed = true
		} else if g, ok := mutableGlobalUnder(b.m.a.program, e.Target); ok {
			b.used(b.globalRoot(g), "", false, "changed")
		}
	}
	if stores(e.Kind) {
		into := "a collection"
		switch e.Kind {
		case air.ExprMakeStruct, air.ExprForeignStructInstance:
			into = "a struct"
		case air.ExprMakeTuple:
			into = "a tuple"
		case air.ExprChannelSend:
			into = "a channel"
		}
		for i := range e.Args {
			b.stored(&e.Args[i], into)
		}
		if payload, _ := e.Payload.(*air.AggregateExprPayload); payload != nil {
			for i := range payload.Entries {
				b.stored(&payload.Entries[i].Key, into)
				b.stored(&payload.Entries[i].Value, into)
			}
			for i := range payload.Fields {
				field := &payload.Fields[i]
				if e.Kind == air.ExprMakeStruct && b.storedInField(&field.Value, e.Type, field.Index) {
					continue
				}
				b.stored(&field.Value, into)
			}
		}
	}
	if changed {
		// The change covers the read of the value it is made to.
		for i := range e.Args {
			b.expr(&e.Args[i])
		}
		return
	}
	if b.subjectDone[e] {
		// The subject was walked with the arms' bindings live: see
		// checkSubject.
		subjects := subjectsOf(e)
		eachChild(e, func(child *air.Expr) {
			for _, subject := range subjects {
				if child == subject {
					return
				}
			}
			b.expr(child)
		}, b.block)
		return
	}
	eachChild(e, b.expr, b.block)
}

// checkSubject checks the read of what a match matches, which is made before its
// arms run: a binding an arm uses is still live then, though the statement
// the match is in is the last to use it. The subject is walked here, and
// not again with the rest of the match.
func (b *borrowCheck) checkSubject(e *air.Expr) {
	subjects := subjectsOf(e)
	if len(subjects) == 0 {
		return
	}
	outer := b.live
	live := outer.clone()
	eachChild(e, func(*air.Expr) {}, func(blk *air.Block) {
		eachExpr(blk, func(x *air.Expr) {
			if local, ok := localOf(x); ok {
				live.add(local)
			}
			if payload, _ := x.Payload.(*air.CallExprPayload); payload != nil && x.Kind == air.ExprMakeClosure {
				for _, captured := range payload.CaptureLocals {
					live.add(captured)
				}
			}
		})
	})
	b.live = live
	for _, subject := range subjects {
		b.expr(subject)
	}
	b.live = outer
	b.subjectDone[e] = true
}

// subjectsOf lists what a match matches: its target, and, for a match on
// several values or a Maybe, its arguments.
func subjectsOf(e *air.Expr) []*air.Expr {
	var subjects []*air.Expr
	if e.Target != nil {
		subjects = append(subjects, e.Target)
	}
	for i := range e.Args {
		subjects = append(subjects, &e.Args[i])
	}
	return subjects
}

// lentFields checks argument i of a call, when it lends a binding, or a
// field of one, for writing to a function that writes only some of its
// fields: as a borrow for writing of those fields alone. It reports
// whether it did.
func (b *borrowCheck) lentFields(e *air.Expr, i int) bool {
	arg := &e.Args[i]
	payload, _ := arg.Payload.(*air.ReferenceExprPayload)
	if e.Kind != air.ExprCall || arg.Kind != air.ExprMutRef || payload == nil || payload.Mode != air.AddressablePlace || payload.ReadOnly {
		return false
	}
	root, path, ok := b.place(arg.Target)
	if !ok || b.holder(b.localType(root)) {
		return false
	}
	w := b.m.a.callWrites(e, i)
	if w.all {
		return false
	}
	if w.none() {
		b.used(root, path, true, "borrowed")
	}
	for _, field := range w.paths() {
		b.used(root, path+field, false, "borrowed for writing")
	}
	return true
}

// mentions reports whether e reads local anywhere.
func mentions(e *air.Expr, local air.LocalID) bool {
	found := false
	eachExprIn(e, func(inner *air.Expr) {
		if read, ok := localOf(inner); ok && read == local {
			found = true
		}
		if payload, _ := inner.Payload.(*air.CallExprPayload); payload != nil && inner.Kind == air.ExprMakeClosure {
			for _, captured := range payload.CaptureLocals {
				found = found || captured == local
			}
		}
	})
	return found
}

// handed checks a use of the pointer in local as a value: it is copied, or
// passed to a call. reads is set when what receives it can only read
// through it.
func (b *borrowCheck) handed(local air.LocalID, reads bool) {
	if reads {
		b.used(local, "", true, "read")
		return
	}
	// A write through the copy is a change for what reads the pointer's
	// target, not for the other copies of the pointer.
	b.throughCopy = true
	b.used(local, "", false, "used for writing")
	b.throughCopy = false
}

// hold records the loans the binding local's value carries. A loan is
// derived from the loan it came from by what the binding can do with it:
// a loan a copy of a pointer holds (alias) stays a copy's only in a binding
// that can hold the pointer itself (holdsCopyOf). Anything else that came
// by it (a borrow of an element, a field or a slice through the copy, the
// result of a call given the copy or of a closure that holds one) reads
// what the pointer points at, and is a reader, a writer or a view of it.
func (b *borrowCheck) hold(local air.LocalID, carried loans) {
	if extra := b.assignedBy[local]; len(extra) > 0 {
		carried = loans{}.add(carried).add(extra)
	}
	if len(carried) == 0 {
		delete(b.held, local)
		return
	}
	derived := make(loans, len(carried))
	for key, pos := range carried {
		if key.alias && !b.holdsCopyOf(local, key.root) {
			key.alias = false
		}
		if prev, ok := derived[key]; !ok || pos.Line < prev.Line || pos.Line == prev.Line && pos.Col < prev.Col {
			derived[key] = pos
		}
	}
	b.held[local] = derived
	if b.m.heldEver == nil {
		b.m.heldEver = map[air.LocalID]loans{}
	}
	b.m.heldEver[local] = loans{}.add(b.m.heldEver[local]).add(derived)
}

// holdsCopy reports whether the binding local can hold a copy of a
// pointer: it is one, or a value that holds one.
func (b *borrowCheck) holdsCopy(local air.LocalID) bool {
	return b.carrier(b.localType(local))
}

// holdsCopyOf reports whether the binding local can hold a copy of the
// pointer in root: its type is the pointer's, or holds it in a Maybe, a
// Result, a tuple, a union or behind another pointer, or it holds a function
// value, which may have captured a copy. A `&Str` borrowed out of a
// `&mut [Str]` cannot, whatever it was derived from.
func (b *borrowCheck) holdsCopyOf(local, root air.LocalID) bool {
	t := b.localType(local)
	if b.m.a.types.holdsFunction(t) {
		return true
	}
	return b.m.a.types.holdsType(t, b.localType(root))
}

// received returns the loans the binding local takes from the value of e
// it is given, whatever gives it: a declaration, an assignment, a pattern
// at any depth, or a `try`'s catch. A binding that is or holds a pointer or
// a function value holds every loan the value carries, and each pointer the
// value holds a copy of is handed on to it. What the binding reads in place
// is added by the caller.
func (b *borrowCheck) received(local air.LocalID, e *air.Expr) loans {
	t := b.localType(local)
	if !b.carrier(t) {
		return nil
	}
	if gone, slice := b.m.refersToTemporary(e); gone && !(b.m.boxes(local) && isFreshRef(e)) {
		// A binding bound to `&` of a new value owns the cell made for it
		// (Boxes); a cell inside another value has no owner.
		what := "`" + b.name(local) + "` is"
		if !isSourceBinding(b.m.fn, local) {
			what = "the loop walks"
		} else if info := b.m.a.types.info(t); !b.m.a.types.isPointer(t) && (info == nil || info.Kind != air.TypeSlice) {
			// A Maybe, a Result or another value that holds one.
			what = "`" + b.name(local) + "` holds"
		}
		lent := false
		eachSource(e, func(source *air.Expr) {
			if (source.Kind == air.ExprListSlice || source.Kind == air.ExprMutRef) && source.Target != nil && b.m.mayBeLent(source.Target) {
				lent = true
			}
		})
		kind := "borrow"
		if slice {
			kind = "slice"
		}
		switch {
		case lent:
			b.report(fmt.Sprintf("%s a %s of the value a `c::Handle` lends only until the statement ends", what, kind),
				fmt.Sprintf("write `.copy()` on the value, bind the copy to a name, and %s that", kind), air.SourcePos{}, "")
		case slice:
			b.report(fmt.Sprintf("%s a slice of a value that is freed when the statement that makes it is done", what),
				"bind the value to a name first, and slice that", air.SourcePos{}, "")
		default:
			b.report(fmt.Sprintf("%s a borrow of a value that is freed when the statement that makes it is done", what),
				"bind the value to a name first, and borrow that", air.SourcePos{}, "")
		}
	}
	carried, _ := b.loansOf(e)
	if VerifyPlans {
		b.verifyReceived(local, e, carried)
	}
	b.handedIn(carried, false)
	return loans{}.add(carried)
}

// handedIn hands on each pointer carried holds a copy of: see handed. reads
// is set when what receives the copies can only read through them.
// A copy of a pointer that is itself a copy carries the loans of both; only
// the pointer copied is handed on, and handed checks what it is a copy of.
func (b *borrowCheck) handedIn(carried loans, reads bool) {
	copies := func(key loan) bool { return key.alias && b.pointer(key.root) }
	for key := range carried {
		if !copies(key) {
			continue
		}
		through := false
		for other := range carried {
			// What is carried through a copy, or a borrow for writing, of
			// another pointer or view was checked as a use of that one.
			via := copies(other) || (other.mutable && b.m.a.types.isPointer(b.localType(other.root)))
			if via && other.root != key.root && b.reaches(other.root, key.root) {
				through = true
				break
			}
		}
		if !through {
			b.handed(key.root, reads || b.readOnly(key.root))
		}
	}
}

// reaches reports whether the pointer in local is a copy of the pointer in
// root.
func (b *borrowCheck) reaches(local, root air.LocalID) bool {
	for key := range b.held[local] {
		if key.alias && key.root == root {
			return true
		}
	}
	return false
}

// readsThrough reports whether argument i of a call goes to a parameter
// declared `&T`. Only a call to a known function says.
func (b *borrowCheck) readsThrough(e *air.Expr, i int) bool {
	payload, _ := e.Payload.(*air.CallExprPayload)
	if e.Kind != air.ExprCall || payload == nil {
		return false
	}
	callee := b.m.a.functionByID(payload.Function)
	return callee != nil && i < len(callee.Signature.Params) && callee.Signature.Params[i].ReadOnly
}

// stored reports a borrow put where it would outlive the call it was made in.
func (b *borrowCheck) stored(value *air.Expr, into string) {
	types := b.m.a.types
	// A value of a type parameter may be a borrow, in a generic body
	// checked as if each were (typeFacts.mayHoldPointer).
	if value == nil || !types.mayHoldPointer(value.Type) {
		return
	}
	what := "a borrow"
	if !types.isPointer(value.Type) {
		what = "a value that holds borrows"
	}
	b.report(fmt.Sprintf("%s cannot be stored in %s", what, into),
		"store a copy of the value, or an id that finds it in a table", air.SourcePos{}, "")
}

// storedInHandle reports a borrow, or a value that holds one, given to
// `c::handle`. A handle owns its value for as long as C keeps it (ADR 0137),
// which no loan of the program's can be held for; so it is refused, as a
// borrow stored in a collection, a channel or a field is.
func (b *borrowCheck) storedInHandle(value *air.Expr) {
	types := b.m.a.types
	if value == nil || !types.mayHoldPointer(value.Type) {
		return
	}
	what := "a borrow"
	if !types.isPointer(value.Type) {
		what = "a value that holds borrows"
	}
	b.report(fmt.Sprintf("%s cannot be stored in a `c::Handle`", what),
		"a handle owns its value for as long as C keeps it: give the handle the value itself, as `c::handle(xs)`, which moves it in, and reach it through `value()`; or keep an index or a copy",
		air.SourcePos{}, "")
}

// storedInField reports a borrow put in a field of a struct that is
// declared to hold one. No value can be kept there, a copy included, so the
// diagnostic names the field and the declaration that would own the value.
// It reports whether it made a report.
func (b *borrowCheck) storedInField(value *air.Expr, structType air.TypeID, index int) bool {
	types := b.m.a.types
	info := types.info(structType)
	if value == nil || info == nil || !types.holdsPointer(value.Type) {
		return false
	}
	var field *air.FieldInfo
	for i := range info.Fields {
		if info.Fields[i].Index == index {
			field = &info.Fields[i]
		}
	}
	if field == nil || !types.holdsPointer(field.Type) {
		return false
	}
	what := "a borrow"
	if !types.isPointer(value.Type) {
		what = "a value that holds borrows"
	}
	owner := types.name(structType)
	help := fmt.Sprintf("`%s.%s` holds a borrow: declare it `%s` so the struct owns the value",
		owner, field.Name, types.ownedName(field.Type))
	if types.holds(field.Type, air.TypeSlice) {
		// A slice owns nothing: the list it views does.
		help = fmt.Sprintf("`%s.%s` holds a slice, which owns nothing: declare it `%s`, keep the list there, and slice it where it is used",
			owner, field.Name, types.ownedName(field.Type))
	}
	b.report(fmt.Sprintf("%s cannot be stored in field `%s` of `%s`", what, field.Name, owner),
		help, air.SourcePos{}, "")
	return true
}

// closure checks the creation of a closure. One that stays within the call
// borrows what it captures; one that outlives the call takes it, so it may
// not capture a borrow.
func (b *borrowCheck) closure(e *air.Expr) {
	payload, _ := e.Payload.(*air.CallExprPayload)
	if payload == nil {
		return
	}
	child := b.m.a.functionByID(payload.Function)
	outlives := b.outlives(e)
	for i, local := range payload.CaptureLocals {
		if b.holder(b.localType(local)) {
			if outlives && b.m.a.types.isPointer(b.localType(local)) {
				keeper := "a closure that outlives this call"
				if b.m.fibers[e] {
					keeper = "a fiber"
				}
				b.report(fmt.Sprintf("`%s` is a borrow, and %s cannot capture it", b.name(local), keeper),
					"capture a copy of the value it points at", air.SourcePos{}, "")
			}
			if b.pointer(local) {
				// The closure gets a copy of the pointer.
				b.handed(local, b.readOnly(local))
			}
			continue
		}
		if outlives {
			// The move check has recorded the capture as a move.
			continue
		}
		if child != nil && i < len(child.Captures) && child.Captures[i].Mode == air.CaptureSlot {
			b.used(local, "", false, "captured for writing")
		} else {
			b.used(local, "", true, "captured")
		}
	}
	if outlives || child == nil {
		return
	}
	if VerifyPlans {
		b.noteSlotNeeds(e)
	}
	if skipSlotRules {
		return
	}
	// A binding the closure may assign may be given, whenever the closure
	// runs, a value that borrows anything the closure borrows, or a copy
	// of a function value it captures; only what it captures can it borrow
	// (slotsKept, in the closure).
	var closureLoans loans
	for i, local := range payload.CaptureLocals {
		if i >= len(child.Captures) || child.Captures[i].Mode != air.CaptureSlot || !b.carrier(b.localType(local)) {
			continue
		}
		if closureLoans == nil {
			closureLoans, _ = b.loansOf(e)
			if closureLoans == nil {
				closureLoans = loans{}
			}
		}
		extra := loans{}
		for _, other := range payload.CaptureLocals {
			if other != local {
				extra[loan{root: other}] = b.pos
			}
		}
		for key, pos := range closureLoans {
			if key.root == local {
				continue
			}
			if !key.alias {
				// What the binding is given reads what it borrows; the
				// closure's writing is the closure's.
				key.mutable = false
			}
			extra[key] = pos
		}
		b.assignedBy[local] = loans{}.add(b.assignedBy[local]).add(extra)
		b.hold(local, b.held[local])
	}
}

// call reports two operands of one call that borrow the same binding when
// either borrow is for writing. A value operand that only reads the binding
// is evaluated before the call runs, so it does not count.
func (b *borrowCheck) call(e *air.Expr) {
	type operandLoan struct {
		loan
		operand int
	}
	var seen []operandLoan
	for i, operand := range b.callOperands(e) {
		if !b.holder(operand.Type) {
			continue
		}
		carried, _ := b.loansOf(operand)
		for key := range carried {
			for _, earlier := range seen {
				if earlier.operand != i && earlier.root == key.root && overlap(earlier.path, key.path) && (earlier.mutable || key.mutable) {
					b.report(fmt.Sprintf("`%s` is borrowed twice in one call, and one borrow is for writing", b.name(key.root)),
						fmt.Sprintf("pass `%s.copy()` for the borrow that only reads", b.name(key.root)), air.SourcePos{}, "")
					return
				}
			}
			seen = append(seen, operandLoan{loan: key, operand: i})
		}
	}
	if b.lentToAssigner(e) {
		return
	}
	b.lentUnder(e)
}

// lentToAssigner reports a module binding lent to a call that may assign
// it, by an operand or by a pointer or closure an operand holds: what the
// function reads through the borrow in place would be freed under it. It
// returns whether it reported one.
func (b *borrowCheck) lentToAssigner(e *air.Expr) bool {
	changes := b.callChanges(e)
	if len(changes) == 0 {
		return false
	}
	for _, operand := range b.callOperands(e) {
		if !b.carrier(operand.Type) {
			continue
		}
		carried, _ := b.loansOf(operand)
		for _, g := range changes {
			root := b.globalRoot(g)
			for key := range carried {
				// Lent is a borrow of the binding's place, or a view of
				// its storage. A name that reads it in place, captured or
				// passed by value, is a reader of it: the call is a change
				// to the binding for it (changedByCall), which copies it
				// or refuses it.
				if key.root == root && (key.cell || key.view) {
					help := fmt.Sprintf("lend the call a copy, with `&%s.copy()`, or have the function read `%s` itself", b.name(root), b.name(root))
					if key.mutable {
						// A copy would take the writes, and `G` not see them.
						help = fmt.Sprintf("a `mut` module binding cannot be lent for writing to a call that may assign it: have the function use `%s` itself, or pass it a copy and assign the result back to `%s`", b.name(root), b.name(root))
					}
					b.report(fmt.Sprintf("`%s` is lent to a call that may assign it", b.name(root)), help, air.SourcePos{}, "")
					return true
				}
			}
		}
	}
	return false
}

// lentUnder checks the value operands of a call that read what they lend
// in place, as `xs[0]` does in `f(xs[0], &mut xs)`, against the operands
// that lend something for writing. The call can change what it was lent
// for writing while the first is still lent to it: an operand that copies
// implicitly is copied for the call, and one that owns storage is refused.
// An operand the call takes, a new value, or a copy, is not lent.
func (b *borrowCheck) lentUnder(e *air.Expr) {
	operands := b.callOperands(e)
	var writes []loan
	for i, operand := range operands {
		if !b.holder(operand.Type) {
			continue
		}
		arg := i
		if e.Target != nil {
			arg--
		}
		if !b.writesThrough(e, operand, arg) {
			continue
		}
		paths := []string{""}
		if arg >= 0 && e.Kind == air.ExprCall {
			// Only the fields the function may write.
			paths = b.m.a.callWrites(e, arg).paths()
		}
		carried, _ := b.loansOf(operand)
		for _, path := range paths {
			for key := range carried {
				key.path += path
				writes = append(writes, key)
			}
			if local, ok := localOf(operand); ok && b.pointer(local) {
				writes = append(writes, loan{root: local, path: path})
			}
		}
	}
	lent := len(writes)
	for _, g := range b.callChanges(e) {
		// What the function called may assign.
		writes = append(writes, loan{root: b.globalRoot(g)})
	}
	if len(writes) == 0 {
		return
	}
	for _, operand := range operands {
		if b.holder(operand.Type) || !b.m.movable(operand.Type) && !b.m.implicit(operand.Type) {
			continue
		}
		// fresh, all: whether the operand reads a binding in place; readsFrom finds the binding sources of a mixed one.
		if b.m.fresh(operand) || b.m.copies[operand] || len(b.m.moves[operand]) > 0 {
			continue
		}
		for key := range b.readsFrom(operand) {
			for i, w := range writes {
				if w.root != key.root || !overlap(w.path, key.path) {
					continue
				}
				if b.m.implicit(operand.Type) {
					b.m.copies[operand] = true
					b.m.temporaries[operand] = true
					continue
				}
				if i >= lent {
					b.report(fmt.Sprintf("`%s` may be assigned by the call while an argument of it reads it in place", b.name(w.root)),
						"pass a copy of the argument, with `.copy()`", air.SourcePos{}, "")
					return
				}
				b.report(fmt.Sprintf("%s is lent for writing while another argument of the call still borrows it", b.subject(w.root)),
					"pass a copy of the other argument, with `.copy()`", air.SourcePos{}, "")
				return
			}
		}
	}
}

// writesThrough reports whether the call may write through operand, a
// pointer or a function value it is given: a `&mut` borrow, a pointer
// that can be written through given to a parameter that is not `&`, or a
// value that carries a loan for writing. arg is the operand's index among
// the call's arguments, or -1 for its receiver.
func (b *borrowCheck) writesThrough(e *air.Expr, operand *air.Expr, arg int) bool {
	if local, ok := localOf(operand); ok && b.pointer(local) {
		return !b.readOnly(local) && !(arg >= 0 && b.readsThrough(e, arg))
	}
	if payload, _ := operand.Payload.(*air.ReferenceExprPayload); operand.Kind == air.ExprMutRef && payload != nil {
		return !payload.ReadOnly && !b.readOnlyValue(operand)
	}
	carried, _ := b.loansOf(operand)
	for key := range carried {
		if key.mutable {
			return true
		}
	}
	return false
}

// viewParam reports whether the summary of the function's views
// (summarizeViews) has its parameter p, which a call to it then holds a
// loan of.
func (b *borrowCheck) viewParam(p int) bool {
	id := b.m.a.functionID(b.m.fn)
	b.m.a.summarizeViews()
	for _, q := range b.m.a.viewParams[id] {
		if q == p {
			return true
		}
	}
	return false
}

// returned reports a result that borrows something the function owns, which
// is gone once the function returns. What it owns includes the parameters
// it was given by value, `own` or not, and a method's receiver unless the
// method changes it: each is the function's own copy, kept in its frame,
// and a borrow of one would outlive it. A collected program keeps such a
// copy alive while the borrow is, but these rules are for a program that
// does not.
// slotsKept checks, where a closure may return, what each binding of the
// enclosing function it assigns (a capture by slot) holds: the binding
// outlives the call, so it may keep a borrow only of what the enclosing
// function keeps, a capture, or of a module binding nothing changes; not
// of a parameter, of a binding of the closure's own, or of a value made in
// it. Nor of a `mut` module binding: the enclosing function sees the
// loans of what the closure captures (borrowCheck.assignedBy), not of the
// module bindings it reads. A pointer of the closure's own is judged by
// the loans it carries, which are the binding's too.
func (b *borrowCheck) slotsKept() {
	if skipSlotRules {
		return
	}
	for _, captured := range b.m.fn.Captures {
		if captured.Mode != air.CaptureSlot {
			continue
		}
		var root air.LocalID
		var made air.SourcePos
		found := false
		for key, pos := range b.held[captured.Local] {
			if key.root == captured.Local || b.m.borrowed[key.root] == borrowedCapture {
				continue
			}
			if b.isGone(key.root) {
				// A borrow of a temporary, freed with its statement.
				if !b.goneReported[key.root] {
					b.reportGone(key.root, fmt.Sprintf("`%s` keeps it after the closure returns", b.name(captured.Local)), pos)
				}
				continue
			}
			if g, global := b.rootGlobal(key.root); global && !b.m.a.program.Globals[g].Mutable {
				continue
			}
			if int(key.root) >= len(b.m.fn.Signature.Params) && b.pointer(key.root) && !b.m.boxes(key.root) {
				continue
			}
			if !found || key.root < root {
				root, made, found = key.root, pos, true
			}
		}
		if !found {
			continue
		}
		help := fmt.Sprintf("give `%s` a value it owns, or a borrow of something the enclosing function keeps", b.name(captured.Local))
		if int(root) < len(b.m.fn.Signature.Params) {
			// What the closure is given lasts only for its call, whatever
			// it is a borrow of.
			help = fmt.Sprintf("`%s` lasts only for the closure's call: keep a copy of what it points at, or an index into what the enclosing function keeps", b.name(root))
		}
		b.report(fmt.Sprintf("`%s` keeps a borrow of `%s` after the closure returns", b.name(captured.Local), b.name(root)), help, made, "borrowed here")
	}
}

func (b *borrowCheck) returned(result *air.Expr) {
	types := b.m.a.types
	if result == nil || !types.mayHoldPointer(b.m.fn.Signature.Return) {
		return
	}
	carried, fresh := b.loansOf(result)
	if gone, _ := b.m.refersToTemporary(result); fresh || gone {
		b.report("the function returns a borrow of a value it creates", "return the value itself", air.SourcePos{}, "")
	}
	var local air.LocalID
	var made air.SourcePos
	found := false
	for key, pos := range carried {
		if b.isGone(key.root) {
			// A borrow of a temporary, freed before the function returns.
			if !b.goneReported[key.root] {
				b.reportGone(key.root, "returned here", air.SourcePos{})
			}
			continue
		}
		// A capture belongs to the enclosing function, and outlives the
		// call.
		if b.m.borrowed[key.root] == borrowedCapture {
			continue
		}
		if params := b.m.fn.Signature.Params; key.view && int(key.root) < len(params) && !params[key.root].Own && b.viewParam(int(key.root)) {
			// A view of the storage of a list the function was given by
			// value, which is the caller's: the caller's call holds the
			// loan of it (callViews). One the summary of the function's
			// views does not show is refused, as no caller would hold it.
			continue
		}
		if _, global := b.rootGlobal(key.root); global {
			// So does a module binding: the caller holds the loan of it
			// (callReturns).
			continue
		}
		if b.pointer(key.root) && !b.m.boxes(key.root) {
			// A loan of a pointer is a loan of what it borrowed, which is
			// judged by its own entry. A pointer parameter is the caller's.
			continue
		}
		if key.kept && (b.m.borrowed[key.root] == borrowedParam || b.m.borrowed[key.root] == borrowedReceiver) && types.holdsFunction(b.localType(key.root)) {
			// A function value read out of a parameter given by value, or
			// out of the receiver, and what it keeps, are the caller's:
			// the caller's call is tied to where it is kept (keptAt).
			continue
		}
		if b.function(key.root) && !b.m.holdsNewValues(key.root) && !b.ownParam(key.root) {
			// A function value the function was given, and what it keeps,
			// are the caller's, unless it was given to keep.
			continue
		}
		if !found || key.root < local {
			local, made, found = key.root, pos, true
		}
	}
	if !found {
		return
	}
	name := b.name(local)
	params := b.m.fn.Signature.Params
	switch {
	case local == 0 && b.m.fn.Kind == air.FunctionMethod && len(params) > 0:
		b.report(fmt.Sprintf("the method returns a borrow of `%s`, which does not outlive it", name),
			"return a copy of the value instead of a borrow", made, "borrowed here")
	case int(local) < len(params) && b.function(local):
		b.report(fmt.Sprintf("the function returns a borrow of its parameter `%s`, which does not outlive it", name),
			fmt.Sprintf("take `%s` without `own`, so that what it keeps is the caller's and outlives the call", name), made, "borrowed here")
	case int(local) < len(params):
		b.report(fmt.Sprintf("the function returns a borrow of its parameter `%s`, which does not outlive it", name),
			fmt.Sprintf("declare the parameter `%s: &%s` to return a borrow of the caller's value, or return a copy instead of a borrow",
				name, types.name(params[local].Type)), made, "borrowed here")
	case b.m.shared[local]:
		// A name for part of another value is a copy of that part kept in
		// the function's frame, even where the value is the caller's.
		b.report(fmt.Sprintf("the function returns a borrow of `%s`, which does not outlive it", name),
			fmt.Sprintf("`%s` is the function's own copy of the part it names: return a copy of the value instead of a borrow", name), made, "borrowed here")
	default:
		b.report(fmt.Sprintf("the function returns a borrow of `%s`, which does not outlive it", name),
			fmt.Sprintf("return `%s` itself", name), made, "borrowed here")
	}
}

// isFreshRef reports whether e is `&` of a value made for it, which has no
// binding of its own.
func isFreshRef(e *air.Expr) bool {
	payload, _ := e.Payload.(*air.ReferenceExprPayload)
	return e.Kind == air.ExprMutRef && payload != nil && payload.Mode == air.FreshValue
}

// bindingUnder returns the binding the value of e is read from in place,
// following elements, entries, fields, what a pointer points at, slices and
// borrows of a place down to the name they start from.
func bindingUnder(e *air.Expr) (air.LocalID, bool) {
	for e != nil {
		if local, ok := localOf(e); ok {
			return local, true
		}
		switch e.Kind {
		case air.ExprListAt, air.ExprListAtChecked, air.ExprMapGet, air.ExprMapKeyAt, air.ExprMapValueAt,
			air.ExprGetField, air.ExprTupleElem, air.ExprDeref, air.ExprListSlice:
			e = e.Target
		case air.ExprMutRef:
			if isFreshRef(e) {
				return 0, false
			}
			e = e.Target
		default:
			return 0, false
		}
	}
	return 0, false
}

// globalUnder reports whether the value of e is read in place from a
// module binding, through the places and borrows bindingUnder follows.
func globalUnder(e *air.Expr) bool {
	_, ok := globalIDUnder(e)
	return ok
}

// globalIDUnder is globalUnder, with the module binding.
func globalIDUnder(e *air.Expr) (air.GlobalID, bool) {
	for e != nil {
		if e.Kind == air.ExprLoadGlobal {
			if payload, _ := e.Payload.(*air.GlobalExprPayload); payload != nil {
				return payload.Global, true
			}
			return 0, false
		}
		switch e.Kind {
		case air.ExprListAt, air.ExprListAtChecked, air.ExprMapGet, air.ExprMapKeyAt, air.ExprMapValueAt,
			air.ExprGetField, air.ExprTupleElem, air.ExprDeref, air.ExprListSlice:
			e = e.Target
		case air.ExprMutRef:
			if isFreshRef(e) {
				return 0, false
			}
			e = e.Target
		default:
			return 0, false
		}
	}
	return 0, false
}

// verifyResultLoans checks a call that returns a borrow or a view, or a
// value that holds one, against loansOf, worked out another way: each
// value the result may be of (the function value called, and every
// argument tiedToResult says it may be of) is read from a binding the
// result carries a loan of, or is a value nothing keeps, which the call is
// refused for. Its result is not looked at here: a call carries what its
// own result does. A failure is reported as an error of the compiler's,
// so that the next shape of call loansOf does not follow fails a test
// instead of building.
func (b *borrowCheck) verifyResultLoans(e *air.Expr) {
	if !b.m.a.types.mayHoldPointer(e.Type) {
		return
	}
	carried, fresh := b.loansOf(e)
	if fresh {
		return
	}
	roots := map[air.LocalID]bool{}
	for key := range carried {
		roots[key.root] = true
	}
	// inPlace: the result may refer into the operand itself, not only to
	// what it borrows: a view of a list in it, or a borrow a function
	// value in it returns of what that keeps.
	// covered: the result holds a loan of the operand as a value gone
	// after the statement (goneRoot), which is refused if it is still in
	// use then: a value nothing keeps in it is accounted for.
	var check func(operand *air.Expr, what string, view, inPlace, covered bool)
	check = func(operand *air.Expr, what string, view, inPlace, covered bool) {
		eachSource(operand, func(source *air.Expr) {
			if empty(source) || constant(source) {
				return
			}
			if _, ok := bindingUnder(source); !ok && covered && placeBase(source) == source && source.Kind != air.ExprListSlice && source.Kind != air.ExprMakeClosure {
				return
			}
			switch source.Kind {
			case air.ExprCall, air.ExprCallClosure, air.ExprCallTrait:
				// What a call's result borrows is checked where the call
				// is made; the result itself, when it is new, is gone
				// with the statement.
				if inPlace && b.m.goneAfterStatement(source) {
					b.unaccounted = append(b.unaccounted, unaccounted{
						what: fmt.Sprintf("a borrow the call returns may be of the new value a call makes, through %s, and the call is not refused", what),
						pos:  b.pos,
					})
				}
				return
			case air.ExprLoadGlobal, air.ExprFunctionRef:
				// A module binding or a named function is no binding of
				// the function's.
				return
			}
			if source.Kind == air.ExprMakeClosure && !b.outlives(source) {
				// A closure made for the call borrows what it captures,
				// and what it returns may be of that.
				inner, _ := b.loansOf(source)
				for key := range inner {
					if !roots[key.root] && !key.called {
						b.unaccounted = append(b.unaccounted, unaccounted{
							what: fmt.Sprintf("a borrow the call returns may be of `%s`, which a closure it is given borrows, through %s, and carries no loan of it", b.name(key.root), what),
							pos:  b.pos,
						})
						return
					}
				}
				return
			}
			if _, ok := bindingUnder(source); !ok {
				// A part of a value an expression yields, as
				// `m.expect("m").f`: what that value is read from.
				if base := placeBase(source); base != nil && base != source {
					check(base, what, view, inPlace, covered)
					return
				}
				if source.Kind == air.ExprListSlice && source.Target != nil {
					check(source.Target, what, view, inPlace, covered)
					return
				}
			}
			if local, ok := bindingUnder(source); ok {
				if source.Kind == air.ExprLoadLocal && !view && !b.pointer(local) && !b.m.boxes(local) && (!b.m.a.types.holdsFunction(b.localType(local)) || b.movedHere(source, local)) {
					// The whole value of a binding that is no pointer and
					// no cell, of which the call returns no view, and that
					// holds no function value or is moved into the call: a
					// function cannot return a borrow of what it is given
					// by value, and what a moved function value keeps goes
					// with it, so the result is of what the value borrows,
					// and carries the binding's loans.
					for key := range b.held[local] {
						if !roots[key.root] && !key.called {
							b.unaccounted = append(b.unaccounted, unaccounted{
								what: fmt.Sprintf("a borrow the call returns may be of what `%s` borrows, through %s, and carries no loan of `%s`", b.name(local), what, b.name(key.root)),
								pos:  b.pos,
							})
							return
						}
					}
					return
				}
				if !roots[local] && !b.placesAmong(local, roots) {
					b.unaccounted = append(b.unaccounted, unaccounted{
						what: fmt.Sprintf("a borrow the call returns may be of `%s`, through %s, and carries no loan of it", b.name(local), what),
						pos:  b.pos,
					})
				}
				return
			}
			if globalUnder(source) {
				// A module binding, or a part of one, as `&G` is: no
				// binding of the function's.
				return
			}
			b.unaccounted = append(b.unaccounted, unaccounted{
				what: fmt.Sprintf("a borrow the call returns may be of a value nothing keeps (expression kind %d), through %s, and the call is not refused", source.Kind, what),
				pos:  b.pos,
			})
		})
	}
	// What to check is decided by the operands' types at the call, not by
	// tiedToResult: every operand that is or holds a pointer, a view or a
	// function value returning one, or that holds a list a view could be
	// of. Only what a type, or the summary of a known function's views,
	// shows cannot reach the result is left out.
	types := b.m.a.types
	views := map[int]bool{}
	for _, i := range b.viewArgs(e) {
		views[i] = true
	}
	combinator := e.Kind != air.ExprCall && e.Kind != air.ExprCallClosure && e.Kind != air.ExprCallTrait
	operand := func(x *air.Expr, i int, what string) {
		t := x.Type
		switch {
		case types.mayHoldPointer(t):
		case types.holdsFunction(t):
			if info := types.info(t); info != nil && info.Kind == air.TypeFunction && !types.mayHoldPointer(info.Return) {
				// A function value that returns no borrow.
				return
			}
		case types.mayHoldList(t):
			if e.Kind == air.ExprCall && i >= 0 && !views[i] {
				// A list given by value to a function that returns no view
				// of it.
				return
			}
		default:
			return
		}
		view := i >= 0 && views[i]
		inPlace := view
		if !types.isPointer(t) {
			inPlace = inPlace || types.holdsFunction(t) || (combinator && types.mayHoldList(t))
		}
		if combinator && i < 0 && !b.m.callbackBorrowsItsArgument(e) {
			// The callback returns no borrow of what it is given: the
			// result may be of what the value borrows, not of the value.
			inPlace = false
			if !types.mayHoldPointer(t) {
				return
			}
		}
		root, made := b.goneRoots[goneKey{call: e, part: i}]
		check(x, what, view, inPlace, made && roots[root])
	}
	switch e.Kind {
	case air.ExprCallClosure, air.ExprCallTrait:
		operand(e.Target, -1, "the value called")
	case air.ExprMaybeMap, air.ExprMaybeAndThen, air.ExprResultMap, air.ExprResultAndThen, air.ExprResultMapErr:
		operand(e.Target, -1, "the value it is called on")
	}
	for i := range e.Args {
		operand(&e.Args[i], i, fmt.Sprintf("argument %d", i+1))
	}
}

// verifyPart checks a borrow or a slice of a place, which the binding local
// takes, against what the place may lie in, found by walking it apart
// instead of by reach: each binding the value the place is part of may be
// read from must be among the roots of the borrow's loans, and so must
// each root a call's result it may be part of carries. A part of a value
// nothing keeps must be refused (refersToTemporary).
func (b *borrowCheck) verifyPart(local air.LocalID, source *air.Expr, roots map[air.LocalID]bool) {
	switch source.Kind {
	case air.ExprMutRef:
		payload, _ := source.Payload.(*air.ReferenceExprPayload)
		if payload == nil || payload.Mode == air.FreshValue || payload.Mode == air.ExistingReference {
			return
		}
	case air.ExprListSlice:
	default:
		return
	}
	if gone, _ := b.m.refersToTemporary(source); gone {
		return
	}
	missing := func(root air.LocalID) {
		b.inconsistent(fmt.Sprintf("`%s` takes a borrow of a place that may lie in `%s`, and carries no loan of it", b.name(local), b.name(root)))
	}
	base := placeBase(source.Target)
	if base == nil {
		return
	}
	var walk func(x *air.Expr)
	walk = func(x *air.Expr) {
		eachSource(x, func(part *air.Expr) {
			if empty(part) || constant(part) || part.Kind == air.ExprLoadGlobal || part.Kind == air.ExprFunctionRef {
				return
			}
			if root, _, _, ok := b.reach(part); ok {
				if _, global := b.rootGlobal(root); !global && !roots[root] && root != local {
					missing(root)
				}
				return
			}
			switch part.Kind {
			case air.ExprCall, air.ExprCallClosure, air.ExprCallTrait:
				inner, _ := b.loansOf(part)
				for key := range inner {
					if !roots[key.root] && !key.called && key.root != local {
						missing(key.root)
						return
					}
				}
				return
			}
			if inner := placeBase(part); inner != part && inner != nil {
				walk(inner)
				return
			}
			if g := placeRoot(part); g != nil && g.Kind == air.ExprLoadGlobal {
				return
			}
			b.inconsistent(fmt.Sprintf("`%s` takes a borrow of a part of a value nothing keeps (expression kind %d), and it is not refused", b.name(local), part.Kind))
		})
	}
	walk(base)
}

// verifyReceived checks what the binding local takes from the value of e
// against the bindings that value is read from: a value carries every loan
// of whatever it is taken out of (through wrappers, unwrappings, `or`s,
// blocks, elements, entries and fields), so each binding under one of its
// sources that carries loans must have their roots among carried.
func (b *borrowCheck) verifyReceived(local air.LocalID, e *air.Expr, carried loans) {
	roots := map[air.LocalID]bool{}
	for key := range carried {
		roots[key.root] = true
	}
	eachSource(e, func(source *air.Expr) {
		b.verifyPart(local, source, roots)
		under, ok := bindingUnder(source)
		if !ok || under == local {
			return
		}
		if b.m.a.types.isPointer(b.localType(under)) && source.Kind != air.ExprLoadLocal {
			// What a pointer points at carries none of the pointer's
			// loans; the borrow of it is checked where it is made.
			return
		}
		for key := range b.held[under] {
			if !roots[key.root] && !key.called {
				b.inconsistent(fmt.Sprintf("`%s` is taken from `%s`, which carries a loan of `%s`, and carries none", b.name(local), b.name(under), b.name(key.root)))
				return
			}
		}
	})
}
