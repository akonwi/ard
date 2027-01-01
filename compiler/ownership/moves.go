package ownership

import (
	"fmt"
	"sort"
	"strconv"
	"strings"

	"github.com/akonwi/ard/compiler/air"
	"github.com/akonwi/ard/compiler/cimport"
)

// Diagnostic is one violation of the ownership rules (ADR 0095).
type Diagnostic struct {
	File     string
	Pos      air.SourcePos
	Function string
	Message  string
	// Help says how the program can be changed to satisfy the rule.
	Help string
	// Related is an earlier position the message depends on, such as where a
	// value was moved. Its Line is zero when there is none.
	Related     air.SourcePos
	RelatedNote string
	// Warning marks a diagnostic that does not stop the program from
	// being built.
	Warning bool
	// Internal marks a plan that disagrees with itself (VerifyPlans): an
	// error of the compiler's, not of the program's.
	Internal bool
}

// Errors returns the diagnostics in found that are errors, not warnings.
func Errors(found []Diagnostic) []Diagnostic {
	var errors []Diagnostic
	for _, d := range found {
		if !d.Warning {
			errors = append(errors, d)
		}
	}
	return errors
}

// Check reports where program moves a value and then uses it again, and where
// it moves a value out of storage it does not own.
//
// A value that owns storage moves when it is bound, stored, returned, passed
// to an `own` parameter, or captured by a closure that outlives the call. An
// argument for any other parameter stays with the caller.
// Positions are those of the enclosing statement.
//
// Check also reports where a borrow is kept past the call it was made in,
// and where a value is changed, moved, or borrowed again while a borrow of
// it is still in use; see checkBorrows.
//
// Check does not yet cover the rest of ADR 0095: it treats a function value
// as freely copyable, and it treats the result of an element read such as
// `list.at(i)` as a new value.
func Check(program *air.Program, options Options) []Diagnostic {
	diagnostics, _ := CheckWithPlan(program, options)
	return diagnostics
}

// Plan records, for a program that passes Check, which bindings own their
// values and where each is given up. A target that frees values instead of
// collecting them builds on it.
type Plan struct {
	Functions map[*air.Function]*FunctionPlan
	// Globals maps each module-level binding to a function the check
	// makes of its initializer, which returns the binding's value: its
	// temporaries, and the bindings of its blocks, are freed as a
	// function's are. The target sets the binding by lowering it, with
	// its plan in Functions.
	Globals map[air.GlobalID]*air.Function
}

// FunctionPlan is the Plan of one function.
type FunctionPlan struct {
	// Owners holds the bindings that own the value they are bound to: a
	// binding the program declares or an `own` parameter, whose value is not
	// part of another binding's. Whatever an owner still holds when the
	// function returns is the function's to free.
	Owners map[air.LocalID]bool
	// Scoped maps a block to the bindings declared in it that are done with
	// when the block ends, in the order they were declared. A binding stays
	// until the function returns instead when the block's value may refer
	// to it, or when deferred work mentions it.
	Scoped map[*air.Block][]air.LocalID
	// Copies holds the expressions whose value is copied where it is taken,
	// because its type copies implicitly: it holds strings and nothing else
	// that owns storage. The expression reads the value out of a binding or
	// a collection that keeps it, so the taker needs strings of its own. A
	// read of a binding at its last use is in Moves instead.
	Copies map[*air.Expr]bool
	// Temporaries holds the expressions that make a new value which nothing
	// takes: it is read where it is made, as an argument to a parameter that
	// is not `own`, an operand, or a statement whose result is discarded.
	// Nothing owns such a value, so it is freed once the statement that made
	// it is done.
	Temporaries map[*air.Expr]bool
	// Matched holds the subjects of a match that the match owns, because
	// nothing else holds them. A name a pattern binds owns the part it
	// names, if it is in Owners, and the arm that runs frees the rest of
	// the subject.
	Matched map[*air.Expr]bool
	// Boxes holds the bindings bound once to `&mut` of a new value, as in
	// `let xs = &mut []`. The value lives in a cell made for it, which the
	// binding owns although its type is a pointer. Reading the value back
	// out with `xs.*` where it is taken appears in Moves under that
	// expression, and leaves the cell empty.
	Boxes map[air.LocalID]bool
	// Owning holds the expressions that make a value around another and own
	// what they hold: a closure that outlives the call it is made in, which
	// frees what it captured; an adapted function; and a trait value or a
	// dynamically typed value made from a value that is new or taken. Any
	// other such value only borrows what it holds. `Maybe::new(x)` is here
	// too when `x` is new or taken: a Maybe that keeps its value in storage
	// of its own owns that storage then, and otherwise refers to `x`. So
	// are `map`, `and_then` and `map_err` when nothing that owns storage
	// carries over from what they are called on: their result is new.
	Owning map[*air.Expr]bool
	// Unwrapped holds the `expect`, `or` and `try` that take a value out of
	// a Maybe and leave nothing holding the Maybe: the value is taken, or
	// the Maybe was new. A Maybe that kept the value in storage of its own
	// has that storage freed there. It also holds the `map`, `and_then` and
	// `map_err` of a Result whose other side owns storage, when their
	// result is kept: they take the Result they are called on, so that side
	// moves into the result, and the value the function read is freed.
	Unwrapped map[*air.Expr]bool
	// Emptied holds the reads of a field or an element that take it out of
	// a value the compiler keeps, as the elements `let xs, _ = pair()`
	// names are taken out of the pair. Each leaves the part empty, so that
	// what keeps the value frees only what is left of it.
	Emptied map[*air.Expr]bool
	// Lent holds the `&value` and `&mut value` made of a new value where it
	// is read: an argument to a parameter that is not `own`, a receiver, or
	// an operand. No binding owns a cell for the value, so it is kept like
	// any temporary until the statement is done, and the pointer is to
	// where it is kept.
	Lent map[*air.Expr]bool
	// CaptureCopies maps the creation of a closure that outlives the call to
	// the captures, by position, whose value copies implicitly. The closure
	// keeps a copy, because the binding it read is freed without it.
	CaptureCopies map[*air.Expr]map[int]bool
	// Copied holds the names that read their value where another binding
	// keeps it, an element, a pattern's part or a loop's item, of a type
	// that copies implicitly, and that are still in use when that binding
	// is changed, moved or done with. Each takes a copy of its value where
	// it is bound, and owns it.
	Copied map[air.LocalID]bool
	// Replaces holds the captures a closure assigns, of a binding in the
	// function that made it. That binding owns what it holds, so an
	// assignment through the capture frees the value it replaces; the
	// closure frees nothing else of it.
	Replaces map[air.LocalID]bool
	// Held maps an operand whose value the expression around it takes to
	// that expression, when an operand made after it may leave the
	// function or a loop part way through: a `try`, or a `break` in a
	// block. The value is kept where the function frees it on the way out
	// until the expression has it.
	Held map[*air.Expr]*air.Expr
	// Moves maps an expression that gives bindings up to those bindings. The
	// expression is the read of a binding whose value is taken, or the
	// creation of a closure that outlives the call and takes what it
	// captures. A binding has no value to free after it is given up. The
	// read of a binding whose value copies implicitly is here when it is the
	// binding's last use (see lastUses): the binding gives its value up
	// instead of keeping it to free.
	Moves map[*air.Expr][]air.LocalID
}

// CheckWithPlan is Check, also returning the program's Plan. The plan is only
// meaningful when there are no diagnostics.
func CheckWithPlan(program *air.Program, options Options) ([]Diagnostic, *Plan) {
	a := newAnalysis(program, options, nil)
	c := &moveCheck{a: a, uncheckedPartReads: options.UncheckedPartReads, seen: map[Diagnostic]bool{}, plan: &Plan{Functions: map[*air.Function]*FunctionPlan{}, Globals: map[air.GlobalID]*air.Function{}}}
	c.plainOnly = c.genericVerdicts(program)
	for i := range program.Functions {
		fn := &program.Functions[i]
		module := a.moduleByID(fn.Module)
		// A function without a position is synthesized by the compiler.
		if module == nil || !a.include(*module) || fn.Pos.Line == 0 {
			continue
		}
		_, plain := c.plainOnly[air.FunctionID(i)]
		a.types.plainParams = plain
		c.function(fn, module)
		a.types.plainParams = false
	}
	for i := range program.Globals {
		global := &program.Globals[i]
		module := a.moduleByID(global.Module)
		if module == nil || !a.include(*module) {
			continue
		}
		fn := initializerFunction(global)
		if a.types.holdsPointer(global.Type) {
			// As a borrow assigned to a module binding is (borrowCheck's
			// stored): nothing the program does keeps what it is of for
			// as long as the binding.
			what := "a borrow"
			if !a.types.isPointer(global.Type) {
				what = "a value that holds borrows"
			}
			c.add(Diagnostic{
				File: a.sourceFile(module), Pos: fn.Pos, Function: global.Name,
				Message: what + " cannot be stored in a module binding",
				Help:    "store a copy of the value, or an id that finds it in a table",
			})
			continue
		}
		c.function(fn, module)
		c.plan.Globals[air.GlobalID(i)] = fn
	}
	sort.SliceStable(c.diagnostics, func(i, j int) bool {
		x, y := c.diagnostics[i], c.diagnostics[j]
		if x.File != y.File {
			return x.File < y.File
		}
		if x.Pos.Line != y.Pos.Line {
			return x.Pos.Line < y.Pos.Line
		}
		return x.Pos.Col < y.Pos.Col
	})
	return c.diagnostics, c.plan
}

// initializerFunction makes a function of a module-level binding's
// initializer, which returns the value the binding is set to. Its body is
// the initializer itself, so a plan made of it names the initializer's own
// expressions and blocks.
func initializerFunction(global *air.Global) *air.Function {
	pos := global.Pos
	if pos.Line == 0 {
		pos.Line = 1
	}
	return &air.Function{
		ID:        air.NoFunction,
		Module:    global.Module,
		Name:      global.Name,
		Signature: air.Signature{Return: global.Type},
		Locals:    global.Initializer.Locals,
		Body:      air.Block{Result: &global.Initializer.Value, ResultPos: pos},
		Pos:       pos,
	}
}

type moveCheck struct {
	a           *analysis
	diagnostics []Diagnostic
	seen        map[Diagnostic]bool
	plan        *Plan
	// plainOnly holds the generic functions whose body is sound only when
	// no type parameter is a pointer or a view, or holds one, with the
	// first error their body has when one may be. Each is checked as if
	// none were, and a use of one that gives a type parameter such a type
	// is an error (plainArgs).
	plainOnly map[air.FunctionID]Diagnostic
	// uncheckedPartReads is Options.UncheckedPartReads.
	uncheckedPartReads bool
}

// genericVerdicts finds the generic functions that are sound only when their
// type parameters stand for types that are no pointers and hold none. A
// generic body is checked once for every type it is used with, as if each
// type parameter were a borrow; one that fails so is plain only. Which one
// does depends on which functions it uses are, so it is found again until
// nothing changes.
func (c *moveCheck) genericVerdicts(program *air.Program) map[air.FunctionID]Diagnostic {
	a := c.a
	plainOnly := map[air.FunctionID]Diagnostic{}
	for changed := true; changed; {
		changed = false
		for i := range program.Functions {
			fn := &program.Functions[i]
			module := a.moduleByID(fn.Module)
			if len(fn.TypeParams) == 0 || module == nil || !a.include(*module) || fn.Pos.Line == 0 {
				continue
			}
			if _, found := plainOnly[air.FunctionID(i)]; found {
				continue
			}
			trial := &moveCheck{a: a, seen: map[Diagnostic]bool{}, plan: &Plan{Functions: map[*air.Function]*FunctionPlan{}}, plainOnly: plainOnly}
			trial.function(fn, module)
			if errors := Errors(trial.diagnostics); len(errors) > 0 {
				// A rule the body breaks is the reason over a disagreement
				// of the plan with itself, which is the compiler's.
				why := errors[0]
				for _, d := range errors {
					if !d.Internal {
						why = d
						break
					}
				}
				plainOnly[air.FunctionID(i)] = why
				changed = true
			}
		}
	}
	return plainOnly
}

// plainOnlyLimit is what a disagreement of a generic body's plan with
// itself says, without the words that name it as the compiler's error.
func plainOnlyLimit(d Diagnostic) string {
	_, what, found := strings.Cut(d.Message, " disagrees with itself: ")
	if !found {
		return d.Message
	}
	return what
}

// PlainOnly is a generic function that may be used only with types that
// hold no pointer or view (moveCheck.plainOnly), and why.
type PlainOnly struct {
	Function string
	File     string
	Line     int
	// Reason is the rule its body breaks when a type parameter is a
	// borrow, or what its plan disagrees with itself on.
	Reason string
	// Disagreement is set when the reason is the compiler's: no rule is
	// broken, but the plan the check makes for the body disagrees with
	// itself, which a compiler that followed the body further would not.
	Disagreement bool
}

// PlainOnlyGenerics returns the generic functions of program that may be
// used only with plain types, and why.
func PlainOnlyGenerics(program *air.Program, options Options) []PlainOnly {
	a := newAnalysis(program, options, nil)
	c := &moveCheck{a: a, seen: map[Diagnostic]bool{}, plan: &Plan{Functions: map[*air.Function]*FunctionPlan{}}}
	var result []PlainOnly
	for id, why := range c.genericVerdicts(program) {
		fn := &program.Functions[id]
		reason := why.Message
		if why.Internal {
			reason = plainOnlyLimit(why)
		}
		result = append(result, PlainOnly{Function: fn.Name, File: why.File, Line: int(fn.Pos.Line), Reason: reason, Disagreement: why.Internal})
	}
	sort.Slice(result, func(i, j int) bool {
		if result[i].File != result[j].File {
			return result[i].File < result[j].File
		}
		return result[i].Line < result[j].Line
	})
	return result
}

// plainUses applies plainArgs to every expression in b, at the position of
// the statement it is in.
func (m *mover) plainUses(b *air.Block) {
	var inExpr func(e *air.Expr)
	inExpr = func(e *air.Expr) {
		switch e.Kind {
		case air.ExprCall, air.ExprMakeClosure, air.ExprFunctionRef:
			m.plainArgs(e)
		}
		eachChild(e, inExpr, m.plainUses)
	}
	for i := range b.Stmts {
		st := &b.Stmts[i]
		m.setPos(st.Pos)
		for _, e := range []*air.Expr{st.Value, st.Expr, st.Target, st.Condition} {
			if e != nil {
				inExpr(e)
			}
		}
		m.plainUses(&st.Body)
	}
	if b.Result != nil {
		m.setPos(b.ResultPos)
		inExpr(b.Result)
	}
}

// plainArgs reports a use of a generic function that is sound only when its
// type parameters stand for plain types (plainOnly) which gives one a type
// that is or holds a pointer or a view. Inside a generic body checked as if
// every type parameter were a borrow, that includes passing one along.
func (m *mover) plainArgs(e *air.Expr) {
	payload, _ := e.Payload.(*air.CallExprPayload)
	if payload == nil || m.c.plainOnly == nil {
		return
	}
	why, plain := m.c.plainOnly[payload.Function]
	if !plain {
		return
	}
	callee := m.a.functionByID(payload.Function)
	for i, arg := range payload.TypeArgs {
		if !m.a.types.mayHoldPointer(arg) {
			continue
		}
		name := "a type parameter"
		if callee != nil && i < len(callee.TypeParams) {
			name = "`$" + callee.TypeParams[i] + "`"
		}
		// The checker's spelling tells `&T` from `&mut T`; the type
		// itself does not.
		argName := m.a.types.name(arg)
		if i < len(payload.TypeArgNames) && payload.TypeArgNames[i] != "" {
			argName = payload.TypeArgNames[i]
		}
		message := fmt.Sprintf("`%s` cannot be used with %s as `%s`: with a borrow or a view there, %s", why.Function, name, argName, why.Message)
		if why.Internal {
			message = fmt.Sprintf("`%s` cannot be used with %s as `%s`: the compiler cannot yet check its body with a borrow or a view there (%s)", why.Function, name, argName, plainOnlyLimit(why))
		}
		// What to do comes from why the body is plain only: change the
		// body as its own error says, or give it types without borrows.
		help := fmt.Sprintf("give `%s` types that are no borrow or view and hold none", why.Function)
		if !why.Internal && why.Help != "" {
			help = fmt.Sprintf("in `%s`, %s; or give it types that are no borrow or view and hold none", why.Function, why.Help)
		}
		if why.File == m.a.sourceFile(m.module) {
			m.report(message, help, why.Pos, "here")
			return
		}
		if why.Pos.Line > 0 {
			message += fmt.Sprintf(" (%s:%d)", why.File, why.Pos.Line)
		}
		m.report(message, help, air.SourcePos{}, "")
		return
	}
}

func (c *moveCheck) add(d Diagnostic) {
	// A generic function is lowered once per specialization.
	if c.seen[d] {
		return
	}
	c.seen[d] = true
	c.diagnostics = append(c.diagnostics, d)
}

// moveSite records where a binding's value was moved and how.
type moveSite struct {
	pos air.SourcePos
	how string
	// carried marks a move that reaches the use around a loop's back edge.
	carried bool
	// cell marks a binding a closure that outlives the call took along
	// with the cell it lives in: the binding names that cell still, so it
	// cannot be given a value again.
	cell bool
	// place is the part moved, as the program wrote it, for a part moved
	// out of a binding's value (moveState.parts).
	place string
}

// moveState is what is known at one point of a function body.
type moveState struct {
	moved map[air.LocalID]moveSite
	// parts holds, for each binding, the parts moved out of its value, by
	// their path (fieldPath): the binding is partly moved. Reading a moved
	// part, a part that holds one, or the whole value is a use after the
	// move, until the binding is bound again or the part is assigned
	// again. See takePart.
	parts map[air.LocalID]map[string]moveSite
	// deferred holds the bindings that deferred work will read when the
	// function returns.
	deferred map[air.LocalID]air.SourcePos
	// copied holds, for each binding, the reads that took a copy of its
	// value and may be its last use when control is here: no read of the
	// binding has followed them on the way. A read of the binding ends
	// that for each of them; see lastUses.
	copied map[air.LocalID]map[*air.Expr]bool
	// dead marks a point control cannot reach.
	dead bool
}

func newMoveState() *moveState {
	return &moveState{moved: map[air.LocalID]moveSite{}, parts: map[air.LocalID]map[string]moveSite{}, deferred: map[air.LocalID]air.SourcePos{}, copied: map[air.LocalID]map[*air.Expr]bool{}}
}

func (s *moveState) clone() *moveState {
	c := &moveState{
		moved:    make(map[air.LocalID]moveSite, len(s.moved)),
		parts:    make(map[air.LocalID]map[string]moveSite, len(s.parts)),
		deferred: make(map[air.LocalID]air.SourcePos, len(s.deferred)),
		copied:   make(map[air.LocalID]map[*air.Expr]bool, len(s.copied)),
		dead:     s.dead,
	}
	for local, site := range s.moved {
		c.moved[local] = site
	}
	for local, pos := range s.deferred {
		c.deferred[local] = pos
	}
	for local, reads := range s.copied {
		c.copied[local] = cloneReads(reads)
	}
	for local, parts := range s.parts {
		c.parts[local] = clonePartSites(parts)
	}
	return c
}

func clonePartSites(parts map[string]moveSite) map[string]moveSite {
	c := make(map[string]moveSite, len(parts))
	for path, site := range parts {
		c[path] = site
	}
	return c
}

func cloneReads(reads map[*air.Expr]bool) map[*air.Expr]bool {
	c := make(map[*air.Expr]bool, len(reads))
	for read := range reads {
		c[read] = true
	}
	return c
}

// rebind records that local has been given a new value: it holds no moved
// value, and no read before this point took its last copy of this value.
func (s *moveState) rebind(local air.LocalID) {
	delete(s.moved, local)
	delete(s.copied, local)
	delete(s.parts, local)
}

// join merges the state of another path that reaches the same point. A
// binding moved on either path is moved afterwards.
func (s *moveState) join(other *moveState) {
	if other.dead {
		return
	}
	if s.dead {
		*s = *other.clone()
		return
	}
	for local, site := range other.moved {
		if mine, ok := s.moved[local]; !ok || site.cell && !mine.cell {
			s.moved[local] = site
		}
	}
	for local, pos := range other.deferred {
		if _, ok := s.deferred[local]; !ok {
			s.deferred[local] = pos
		}
	}
	for local, parts := range other.parts {
		mine := s.parts[local]
		if mine == nil {
			s.parts[local] = clonePartSites(parts)
			continue
		}
		for path, site := range parts {
			if _, ok := mine[path]; !ok {
				mine[path] = site
			}
		}
	}
	for local, reads := range other.copied {
		mine := s.copied[local]
		if mine == nil {
			s.copied[local] = cloneReads(reads)
			continue
		}
		for read := range reads {
			mine[read] = true
		}
	}
}

// covers reports whether s already records everything other does.
func (s *moveState) covers(other *moveState) bool {
	if other.dead {
		return true
	}
	if s.dead {
		return false
	}
	for local, site := range other.moved {
		if mine, ok := s.moved[local]; !ok || site.cell && !mine.cell {
			return false
		}
	}
	for local := range other.deferred {
		if _, ok := s.deferred[local]; !ok {
			return false
		}
	}
	for local, parts := range other.parts {
		for path := range parts {
			if _, ok := s.parts[local][path]; !ok {
				return false
			}
		}
	}
	for local, reads := range other.copied {
		for read := range reads {
			if !s.copied[local][read] {
				return false
			}
		}
	}
	return true
}

// alias describes a binding that names storage held by something else: a
// compiler temporary bound to another binding, or a name a pattern or a loop
// binds to part of a value.
type alias struct {
	// root is the binding that owns the storage, when hasRoot is set. Moving
	// the alias moves root.
	root    air.LocalID
	hasRoot bool
	// from says where the storage lives when no binding can give it up.
	from string
}

type loopFrame struct {
	breaks []*moveState
}

// mover checks one function body.
type mover struct {
	c      *moveCheck
	a      *analysis
	fn     *air.Function
	module *air.Module
	flow   *fnFlow
	pos    air.SourcePos
	state  *moveState

	aliases map[air.LocalID]alias
	// borrowed names the owner of each binding whose storage belongs to a
	// caller for the whole body: a method's receiver, a parameter that is
	// not `own`, and what a closure captures.
	borrowed map[air.LocalID]string
	defs     map[air.LocalID][]*air.Expr
	fibers   map[*air.Expr]bool
	// handled is the closure being given to `c::handle`, which owns what
	// it captures for as long as the handle lasts.
	handled *air.Expr
	// bound is the statement that binds or assigns a name, while its
	// value is walked.
	bound *air.Stmt
	loops []*loopFrame
	// reported holds the moves already named in a diagnostic, so one move is
	// reported at its first later use only.
	reported map[reportedMove]bool
	// takes lists the bindings moved at each statement, for the borrow
	// check, by the statement's position: the statement the borrow check
	// visits that the move is part of, at any depth (see takenAt). partTakes
	// lists the parts moved out of a binding's value, the same way.
	takes     map[air.SourcePos][]air.LocalID
	partTakes map[air.SourcePos][]partTake
	// statement is the position of the innermost statement being walked
	// that has one, or nothing in the function's result or a catch block's,
	// which end the function.
	statement air.SourcePos
	// partsTaken maps each read that moves a part out of a binding's value
	// to that binding; see takePart.
	partsTaken map[*air.Expr]partTake
	// heldEver holds, for each binding, every loan the borrow check found
	// its value to carry anywhere in the function, for verifyPartMoves.
	heldEver map[air.LocalID]loans
	// captured holds the bindings a closure the function makes captures. It
	// is filled when first asked for.
	captured map[air.LocalID]bool
	// selectValues counts the arms of a select whose channel or value is
	// being walked: every arm's are made before one arm is chosen.
	selectValues int
	// partCopies holds the copies of a part of a binding's value that
	// copies implicitly, which lastUses turns into moves of the part.
	partCopies map[*air.Expr]bool
	// scopes lists the blocks whose bindings end with them; see scoped.
	scopes map[*air.Block]bool
	// pinned holds the bindings that deferred work mentions.
	pinned map[air.LocalID]bool
	// at is the expression being walked when it can give a binding up, and
	// moves records what each such expression gives up.
	at    *air.Expr
	moves map[*air.Expr][]air.LocalID
	// slotCaptured holds the bindings a closure the function makes assigns.
	slotCaptured map[air.LocalID]bool
	// addressed holds the bindings a writable pointer is taken to, `&mut
	// x`, through which they may be given a value no `let` or assignment of
	// the function's shows.
	addressed map[air.LocalID]bool
	// selfCalling holds the local functions that call themselves: each
	// keeps the cell of its own binding in its environment.
	selfCalling map[air.LocalID]bool
	// shared holds every binding that was at some point bound to part of
	// another binding's value, so it never owned what it held.
	shared map[air.LocalID]bool
	// copies holds the expressions whose value is copied as it is taken, and
	// captureCopies the captures an outliving closure copies.
	copies        map[*air.Expr]bool
	captureCopies map[*air.Expr]map[int]bool
	// temporaries holds the new values that are read in place and never
	// taken.
	temporaries map[*air.Expr]bool
	// gone holds, for each call, the operands that are or refer to a value
	// gone after the statement and that a borrow the call returns may be
	// of (tieGone): -1 for the function value called or the value a
	// combinator is called on, i for argument i. Such a borrow is refused
	// only if it outlives the statement (borrowCheck.goneAfter).
	gone map[*air.Expr]map[int]goneOperand
	// matched holds the subjects a match owns; see FunctionPlan.Matched.
	matched map[*air.Expr]bool
	// owning holds the closures that outlive the call they are made in.
	owning map[*air.Expr]bool
	// unwrapped holds the unwrappings that take the Maybe with the value;
	// see FunctionPlan.Unwrapped.
	unwrapped map[*air.Expr]bool
	// lent holds the pointers made to a value nothing keeps; see
	// FunctionPlan.Lent.
	lent map[*air.Expr]bool
	// toC holds the `&mut` arguments of a call to C, which writes the
	// elements or fields they point at but cannot grow or free Ard's
	// storage (writableCellOf).
	toC map[*air.Expr]bool
	// emptied holds the reads that take part of a temporary; see
	// FunctionPlan.Emptied.
	emptied map[*air.Expr]bool
	// apart holds the locals a movable element is read out of with
	// `local.<element>`. It is filled when first asked for.
	apart map[air.LocalID]bool
	// kept holds the bindings the compiler made for the collection a `for
	// own` loop took. Each owns what is left of it.
	kept map[air.LocalID]bool
	// held holds the operands an early exit may leave in flight; see
	// FunctionPlan.Held.
	held map[*air.Expr]*air.Expr
	// copied holds the names the borrow check found have to copy their
	// value where they are bound; see FunctionPlan.Copied.
	copied map[air.LocalID]bool

	// lastUse holds the reads that take a copy of a binding's value, each
	// with the binding and the statement it is in; notLast holds those of
	// them the binding is read again after. walked holds every read of a
	// binding the walk went through, aliasedBy the names ever bound to part
	// of each binding's value, and stmt is the statement being walked: the
	// innermost one, or the result of a block. unsettled is set when a
	// loop was given up on before another pass found nothing new. See
	// lastUses.
	lastUse   map[*air.Expr]copiedRead
	notLast   map[*air.Expr]bool
	walked    map[*air.Expr]bool
	aliasedBy map[air.LocalID][]air.LocalID
	stmt      any
	unsettled bool
	reads     int
	// within maps a name that reads its value where another binding keeps
	// it, such as `x` in `let x = arr[0]` or a name a pattern binds to
	// `b.inner`, to every binding its value was read from.
	within map[air.LocalID][]air.LocalID
}

// partTake is a part moved out of the value of the binding local: the
// fields path selects, spelled as fieldPath does, at the source position
// pos.
type partTake struct {
	local air.LocalID
	path  string
	pos   air.SourcePos
}

// copiedRead is a read that takes a copy of the value of local, in the
// statement stmt.
type copiedRead struct {
	local air.LocalID
	stmt  any
}

// The owners a borrowed binding can belong to, as diagnostics name them.
const (
	borrowedReceiver = "the method's receiver"
	borrowedParam    = "the caller"
	borrowedCapture  = "the enclosing function"
)

type reportedMove struct {
	local air.LocalID
	pos   air.SourcePos
}

func (c *moveCheck) function(fn *air.Function, module *air.Module) {
	m := &mover{
		c: c, a: c.a, fn: fn, module: module, flow: c.a.declared.analyze(fn), pos: fn.Pos,
		state: newMoveState(), aliases: map[air.LocalID]alias{}, borrowed: map[air.LocalID]string{},
		defs: map[air.LocalID][]*air.Expr{}, fibers: map[*air.Expr]bool{}, reported: map[reportedMove]bool{},
		takes: map[air.SourcePos][]air.LocalID{}, partTakes: map[air.SourcePos][]partTake{}, partsTaken: map[*air.Expr]partTake{}, partCopies: map[*air.Expr]bool{}, moves: map[*air.Expr][]air.LocalID{}, shared: map[air.LocalID]bool{}, copies: map[*air.Expr]bool{}, captureCopies: map[*air.Expr]map[int]bool{}, temporaries: map[*air.Expr]bool{}, gone: map[*air.Expr]map[int]goneOperand{}, matched: map[*air.Expr]bool{}, owning: map[*air.Expr]bool{}, unwrapped: map[*air.Expr]bool{}, lent: map[*air.Expr]bool{}, toC: map[*air.Expr]bool{}, emptied: map[*air.Expr]bool{},
		scopes: map[*air.Block]bool{}, pinned: map[air.LocalID]bool{}, kept: map[air.LocalID]bool{}, held: map[*air.Expr]*air.Expr{}, copied: map[air.LocalID]bool{},
		lastUse: map[*air.Expr]copiedRead{}, notLast: map[*air.Expr]bool{}, walked: map[*air.Expr]bool{}, aliasedBy: map[air.LocalID][]air.LocalID{}, within: map[air.LocalID][]air.LocalID{},
	}
	for i, param := range fn.Signature.Params {
		switch {
		case i == 0 && fn.Kind == air.FunctionMethod:
			m.borrowed[0] = borrowedReceiver
		case !param.Own:
			m.borrowed[air.LocalID(i)] = borrowedParam
		}
	}
	for _, capture := range fn.Captures {
		m.borrowed[capture.Local] = borrowedCapture
	}
	eachStmt(&fn.Body, func(st *air.Stmt) {
		if st.Kind == air.StmtLet || st.Kind == air.StmtAssign {
			m.defs[st.Local] = append(m.defs[st.Local], st.Value)
		}
	})
	m.selfCalling = map[air.LocalID]bool{}
	eachStmt(&fn.Body, func(st *air.Stmt) {
		if st.Kind != air.StmtLet || !st.Predeclare || st.Value == nil || st.Value.Kind != air.ExprMakeClosure {
			return
		}
		payload, _ := st.Value.Payload.(*air.CallExprPayload)
		if payload == nil {
			return
		}
		for _, captured := range payload.CaptureLocals {
			if captured == st.Local {
				m.selfCalling[st.Local] = true
			}
		}
	})
	// A binding a closure assigns is given values the closure makes, which
	// the binding owns: see Replaces.
	m.slotCaptured = map[air.LocalID]bool{}
	eachExpr(&fn.Body, func(e *air.Expr) {
		payload, _ := e.Payload.(*air.CallExprPayload)
		if e.Kind != air.ExprMakeClosure || payload == nil {
			return
		}
		child := m.a.functionByID(payload.Function)
		for i, local := range payload.CaptureLocals {
			if child != nil && i < len(child.Captures) && child.Captures[i].Mode == air.CaptureSlot {
				m.slotCaptured[local] = true
			}
		}
	})
	m.addressed = map[air.LocalID]bool{}
	eachExpr(&fn.Body, func(e *air.Expr) {
		if local, ok := m.writablePointerTo(e); ok {
			m.addressed[local] = true
		}
	})
	m.block(&fn.Body, "returned")
	// The function's own bindings are freed as it returns.
	delete(m.scopes, &fn.Body)
	checkBorrows(m)
	m.pos = fn.Pos
	m.plainUses(&fn.Body)
	m.warnFiberGlobals()
	c.plan.Functions[fn] = m.plan()
}

// plan summarizes the walk for a target that frees values.
func (m *mover) plan() *FunctionPlan {
	plan := &FunctionPlan{Owners: map[air.LocalID]bool{}, Boxes: map[air.LocalID]bool{}, Moves: m.moves, Copies: m.copies, CaptureCopies: m.captureCopies, Temporaries: m.temporaries, Matched: m.matched, Owning: m.owning, Unwrapped: m.unwrapped, Lent: m.lent, Emptied: m.emptied, Held: m.held, Copied: m.copied, Replaces: map[air.LocalID]bool{}, Scoped: map[*air.Block][]air.LocalID{}}
	for _, capture := range m.fn.Captures {
		if capture.Mode == air.CaptureSlot && (m.movable(capture.Type) || m.implicit(capture.Type)) {
			plan.Replaces[capture.Local] = true
		}
	}
	for blk := range m.scopes {
		if ending := m.scoped(blk); len(ending) > 0 {
			plan.Scoped[blk] = ending
		}
	}
	for i := range m.fn.Locals {
		local := air.LocalID(i)
		if m.boxes(local) {
			plan.Boxes[local] = true
		}
		holds := m.movable(m.fn.Locals[i].Type) || m.implicit(m.fn.Locals[i].Type)
		if m.copied[local] {
			// The name has a copy of its own.
			plan.Owners[local] = true
			continue
		}
		if _, callers := m.borrowed[local]; callers || m.shared[local] || !holds {
			continue
		}
		if int(local) < len(m.fn.Signature.Params) || isSourceBinding(m.fn, local) || m.holdsNewValues(local) || m.kept[local] {
			plan.Owners[local] = true
		}
	}
	m.ownedParts(plan)
	m.lastUses(plan)
	if VerifyPlans {
		m.verifyOwners(plan)
		m.verifyPartMoves(plan)
		m.verifySharedChanges(plan)
	}
	return plan
}

// ownedParts refuses a part moved out of the value of a binding that did
// not turn out to own it: one that is, somewhere in the function, bound to
// part of another value. What it holds is not its to empty.
func (m *mover) ownedParts(plan *FunctionPlan) {
	var refused []partTake
	for _, take := range m.partsTaken {
		if !plan.Owners[take.local] && !plan.Boxes[take.local] {
			refused = append(refused, take)
		}
	}
	sort.Slice(refused, func(i, j int) bool {
		a, b := refused[i].pos, refused[j].pos
		return a.Line < b.Line || a.Line == b.Line && a.Col < b.Col
	})
	for _, take := range refused {
		name := m.localName(take.local)
		m.c.add(Diagnostic{
			File: m.a.sourceFile(m.module), Pos: take.pos, Function: m.fn.Name,
			Message: fmt.Sprintf("a part cannot be moved out of `%s`, which is bound to part of another value", name),
			Help:    "write `.copy()` on the part",
		})
	}
}

// holdsNewValues reports whether a binding the compiler made is only ever
// bound to values made for it, such as the list a `for` loop walks when that
// list comes from a call. Such a binding owns what it holds; one bound to
// another binding's value does not.
func (m *mover) holdsNewValues(local air.LocalID) bool {
	defs, known := m.knownDefs(local)
	if !known || len(defs) == 0 {
		return false
	}
	for _, def := range defs {
		if def == nil || !m.madeHere(def) {
			return false
		}
	}
	return true
}

// madeHere reports whether e is a value nothing else holds once it is made:
// a new value, a part of one, or a block or a conditional whose every value
// is one. A binding the compiler makes for such a value, as for the list a
// `for` loop walks, keeps it for as long as the binding lasts.
func (m *mover) madeHere(e *air.Expr) bool {
	if e == nil {
		return false
	}
	// fresh, all: nothing else holds the value.
	if m.fresh(e) {
		return true
	}
	if unwraps(e.Kind) && e.Target != nil && m.madeHere(e.Target) {
		// Taken out of a value made here. An `or` may hand out its default
		// instead, which what keeps the value takes as well.
		return true
	}
	switch e.Kind {
	case air.ExprGetField, air.ExprTupleElem:
		root := placeRoot(e)
		// fresh, all: the part is of a value nothing else holds.
		return root != nil && root.Kind != air.ExprLoadLocal && root.Kind != air.ExprLoadGlobal && m.fresh(root) && m.partUnder(e, root)
	}
	all, any := true, false
	if eachResult(e, func(b *air.Block) {
		any = true
		all = all && m.madeHere(b.Result)
	}, func(*air.Expr) {}) {
		if _, isTry := e.Payload.(*air.TryExprPayload); isTry {
			return false
		}
		return any && all
	}
	return false
}

// fresh reports whether e makes a value of its own, as opposed to reading
// one that some binding or collection holds. It answers "is every value e
// may be new", the question for "is the value mine to keep or to free":
// an `or` whose default a binding holds, or a conditional with a binding
// in one branch, is not fresh. The other question, "may the value be
// gone when the statement is done", is mayBeNew's: it is asked of what a
// borrow is made of, and an `or` with a new default may be gone.
func (m *mover) fresh(e *air.Expr) bool {
	// storage, all: the kind's class, with a call outside the program, a
	// conversion and a combinator decided.
	switch m.storage(e) {
	case storedNew:
		return true
	case storedHandedOn:
	default:
		return false
	}
	switch e.Kind {
	case air.ExprDiscardingFunctionCoercion:
		// An adapted function is a new function value around the original.
		return true
	case air.ExprTryResult, air.ExprTryMaybe:
		// What `try` hands out is as new as what it unwraps, and it takes a
		// result whose error it may have to return.
		// fresh, all: fresh's own recursion.
		return e.Target != nil && (m.fresh(e.Target) || m.tried(e, "") != "")
	case air.ExprMaybeExpect, air.ExprMaybeOr, air.ExprResultExpect, air.ExprResultOr, air.ExprResultExpectErr:
		// So is what `expect` and `or` hand out: `next().expect("there")`
		// is the value the call returned, and nothing else holds it. An
		// `or` hands out its default when there is nothing to unwrap, so
		// it is new only when that is too.
		// fresh, all: fresh's own recursion; fallsBackToNew asks it of the default.
		return e.Target != nil && m.fresh(e.Target) && m.fallsBackToNew(e)
	case air.ExprMakeMaybeSome, air.ExprMakeResultOk, air.ExprMakeResultErr, air.ExprUnionWrap,
		air.ExprTraitUpcast, air.ExprToAny, air.ExprInterfaceConversion, air.ExprChannelNarrow:
		// A wrapper is as new as what it wraps.
		if e.Target != nil {
			// fresh, all: fresh's own recursion.
			return m.fresh(e.Target)
		}
		// fresh, all: fresh's own recursion.
		return len(e.Args) == 1 && m.fresh(&e.Args[0])
	}
	return false
}

// subject walks the value a match looks at. One that some binding or
// collection holds is read where it is. One that nothing holds, because it
// was just made or was taken out of a value that was, as in `match
// next().expect("there")`, belongs to the match: each name a pattern binds
// owns the part it names, and the arm that runs frees the rest.
func (m *mover) subject(e *air.Expr) {
	if made := newBehindPointer(e); made != nil {
		// `match &next() { ... }` looks at a new value through a pointer.
		// Nothing keeps the value, so it is lent to the match as it would
		// be to a call, and freed when the statement is done.
		m.operand(made)
		return
	}
	if !m.movable(e.Type) && !m.implicit(e.Type) {
		m.expr(e, "")
		return
	}
	switch {
	case m.unwrapsNew(e), adapts(e.Kind) && m.carries(e):
		// Taken, so that what it came out of is not left to free it too.
		m.matched[e] = true
		m.expr(e, "matched")
	// fresh, all: the matched value is the match's to free.
	case m.fresh(e):
		m.matched[e] = true
		m.expr(e, "")
	default:
		m.expr(e, "")
	}
}

// newBehindPointer returns the `&value` or `&mut value` that makes a new
// value and a pointer to it, when e is that or reads through it.
func newBehindPointer(e *air.Expr) *air.Expr {
	if e != nil && e.Kind == air.ExprDeref {
		e = e.Target
	}
	if e == nil || e.Kind != air.ExprMutRef {
		return nil
	}
	if payload, _ := e.Payload.(*air.ReferenceExprPayload); payload != nil && payload.Mode == air.FreshValue {
		return e
	}
	return nil
}

// adapts reports whether the expression is `map`, `and_then` or `map_err`:
// it runs a function on one side of a Maybe or Result and makes another
// around what the function returns.
func adapts(kind air.ExprKind) bool {
	switch kind {
	case air.ExprMaybeMap, air.ExprMaybeAndThen, air.ExprResultMap, air.ExprResultAndThen, air.ExprResultMapErr:
		return true
	}
	return false
}

// carries reports whether `map`, `and_then` or `map_err` can put part of
// what it is called on into its result. A Result's does: the side the
// function is not run on carries over, and when that side owns storage the
// result and what it was made from cannot both own it. A Maybe has no other
// side, and a side that is copied where it is taken gets a copy.
func (m *mover) carries(e *air.Expr) bool {
	if e.Target == nil {
		return false
	}
	types := m.a.types
	info := types.info(e.Target.Type)
	if info != nil && info.Kind == air.TypeReference {
		info = types.info(info.Elem)
	}
	if info == nil || info.Kind != air.TypeResult {
		return false
	}
	if e.Kind == air.ExprResultMapErr {
		return m.movable(info.Value)
	}
	return m.movable(info.Error)
}

// adapted walks `map`, `and_then` and `map_err`. What the function returns
// is new. When nothing carries over from what the call is made on, the
// result is new altogether and what it was made from is only read.
//
// Otherwise a result that is kept takes what it was made from: the side
// carried over moves, and the value the function only read is freed. A
// result read where it is made leaves what it was made from alone, and only
// what the function returned is freed when the statement is done.
func (m *mover) adapted(e *air.Expr, how string) {
	at := m.pos
	types := m.a.types
	switch {
	case e.Target == nil:
	case !m.carries(e):
		m.owning[e] = true
		m.operand(e.Target)
	case how == "":
		m.operand(e.Target)
	case types.isPointer(e.Target.Type):
		m.report("the value behind a pointer cannot be taken, and this takes the value it is called on",
			"write `.*.copy()` before the call, or use the result where it is made", air.SourcePos{}, "")
		m.expr(e.Target, "")
	default:
		m.unwrapped[e] = true
		m.expr(e.Target, how)
	}
	for i := range e.Args {
		m.operand(&e.Args[i])
	}
	if m.receiverTied(e) {
		// The callback is given the payload of a value nothing keeps, and
		// may return a view of it or call what it keeps.
		const message = "the call returns a borrow, and the value it is called on is gone after this statement"
		const help = "bind the value it is called on to a name first"
		if m.unwrapped[e] {
			// Taken by the call, which frees what the callback was given
			// as soon as it returns.
			after := m.pos
			m.pos = at
			m.report(message, help, air.SourcePos{}, "")
			m.pos = after
		} else {
			// Freed when the statement is done.
			m.tieGone(e, -1, at, message, help)
		}
	}
}

// goneOperand is an operand of a call a borrow the call returns may be of,
// which is gone after the statement (mover.gone).
type goneOperand struct {
	message, help string
	// pos is where the statement that makes the call is.
	pos air.SourcePos
}

// tieGone records that a borrow call e returns may be of its operand i
// (-1 for the function value it calls, or the value a combinator is called
// on), which is gone when the statement is done; at is where the call's
// statement is, not where its last argument's last statement was. The borrow checker gives
// the result a loan of that operand, and refuses it if the borrow is still
// in use after the statement (borrowCheck.goneAfter).
func (m *mover) tieGone(e *air.Expr, i int, at air.SourcePos, message, help string) {
	if m.gone[e] == nil {
		m.gone[e] = map[int]goneOperand{}
	}
	m.gone[e][i] = goneOperand{message: message, help: help, pos: at}
}

// receiverTied reports whether a borrow `map`, `and_then` or `map_err`
// returns may be of a value gone after the statement through the value it
// is called on: a borrow or a view of a temporary in the payload, which
// the callback may return as it is; or the payload itself, when the value
// is new or lent (mayBeGone) and the callback may return a view of a list in it or a borrow a
// function value in it returns (callbackBorrowsItsArgument). What the
// payload borrows of a binding, the result carries.
func (m *mover) receiverTied(e *air.Expr) bool {
	if e.Target == nil {
		return false
	}
	types := m.a.types
	if !types.mayHoldPointer(e.Type) || types.isPointer(e.Target.Type) {
		return false
	}
	if gone, _ := m.refersToTemporary(e.Target); gone {
		// A borrow or a view of a temporary in the payload, which the
		// callback may return as it is.
		return true
	}
	if !m.mayBeGone(e.Target) || !types.mayHoldList(e.Target.Type) && !types.holdsFunction(e.Target.Type) {
		return false
	}
	return m.callbackBorrowsItsArgument(e)
}

// callbackBorrowsItsArgument reports whether a borrow the callback of
// combinator e returns may be of what the callback is given: a view of its
// parameter's storage (summarizeViews, as for a call given a list), or,
// when the parameter holds a function value, a borrow of what that keeps.
// A callback whose body is not known, a parameter or a field or a call's
// result, may. A callback that returns a borrow only of what it captured
// does not: its result is tied to the captures (borrowCheck.loansOf).
func (m *mover) callbackBorrowsItsArgument(e *air.Expr) bool {
	if len(e.Args) == 0 {
		return false
	}
	callback := &e.Args[0]
	functions, known := m.functionsOf(callback)
	if !known {
		return true
	}
	types := m.a.types
	m.a.summarizeViews()
	for _, f := range functions {
		fn := &m.a.program.Functions[f]
		if len(fn.Signature.Params) == 0 {
			continue
		}
		if types.holdsFunction(fn.Signature.Params[0].Type) {
			return true
		}
		for _, p := range m.a.viewParams[f] {
			if p == 0 {
				return true
			}
		}
	}
	return false
}

// functionsOf returns the functions whose body the function value e may
// be: a closure made in place, a named function, or a binding of the
// function's own every value of which is one of those. known is false when
// e may be any other function value.
func (m *mover) functionsOf(e *air.Expr) (functions []air.FunctionID, known bool) {
	of := func(def *air.Expr) bool {
		if def == nil || def.Kind != air.ExprMakeClosure && def.Kind != air.ExprFunctionRef {
			return false
		}
		payload, _ := def.Payload.(*air.CallExprPayload)
		if payload == nil || int(payload.Function) < 0 || int(payload.Function) >= len(m.a.program.Functions) {
			return false
		}
		functions = append(functions, payload.Function)
		return true
	}
	if of(e) {
		return functions, true
	}
	local, ok := localOf(e)
	if !ok {
		return nil, false
	}
	defs, known := m.everyDef(local)
	if !known || len(defs) == 0 {
		return nil, false
	}
	for _, def := range defs {
		if !of(def) {
			return nil, false
		}
	}
	return functions, true
}

// knownDefs returns every value local is given by the function's own
// `let`s and assignments, and whether those are all it may hold at the
// point it is read in this function's frame: they are not for a parameter
// or a capture, whose values come from elsewhere, for a binding a closure
// assigns (slotCaptured), which is given the closure's value whenever the
// closure runs, or for one a writable pointer is taken to (addressed). The
// rules that ask what the binding holds where it is read, and so when a
// closure may have run (whether it owns a cell, holds only new values,
// names an element in place, or is a pointer only read through), ask this.
// A rule that asks only which functions a function value held in it may be,
// at any point, asks everyDef.
func (m *mover) knownDefs(local air.LocalID) ([]*air.Expr, bool) {
	if _, borrowed := m.borrowed[local]; borrowed || int(local) < len(m.fn.Signature.Params) {
		return nil, false
	}
	if m.slotCaptured[local] || m.addressed[local] {
		return nil, false
	}
	return m.defs[local], true
}

// everyDef returns every value local may ever hold, flow-insensitively: the
// values the function's `let`s and assignments give it, and those the
// closures it makes, to any depth, assign to it through a capture. It
// reports false when a value may arrive from outside the function's text:
// for a parameter or a capture, or when a writable pointer is taken to it
// here or in such a closure.
func (m *mover) everyDef(local air.LocalID) ([]*air.Expr, bool) {
	if _, borrowed := m.borrowed[local]; borrowed || int(local) < len(m.fn.Signature.Params) {
		return nil, false
	}
	if m.addressed[local] {
		return nil, false
	}
	defs := append([]*air.Expr{}, m.defs[local]...)
	known := true
	var inClosures func(fn *air.Function, local air.LocalID, depth int)
	inClosures = func(fn *air.Function, local air.LocalID, depth int) {
		eachExpr(&fn.Body, func(e *air.Expr) {
			payload, _ := e.Payload.(*air.CallExprPayload)
			if !known || e.Kind != air.ExprMakeClosure || payload == nil {
				return
			}
			child := m.a.functionByID(payload.Function)
			for i, captured := range payload.CaptureLocals {
				if captured != local {
					continue
				}
				if child == nil || i >= len(child.Captures) {
					known = false
					return
				}
				if child.Captures[i].Mode != air.CaptureSlot {
					continue
				}
				if depth > 16 {
					known = false
					return
				}
				inner := child.Captures[i].Local
				eachStmt(&child.Body, func(st *air.Stmt) {
					if (st.Kind == air.StmtAssign || st.Kind == air.StmtLet) && st.Local == inner {
						defs = append(defs, st.Value)
					}
				})
				eachExpr(&child.Body, func(x *air.Expr) {
					if l, ok := m.writablePointerTo(x); ok && l == inner {
						known = false
					}
				})
				inClosures(child, inner, depth+1)
			}
		})
	}
	inClosures(m.fn, local, 0)
	if !known {
		return nil, false
	}
	return defs, true
}

// writablePointerTo reports the binding e takes a writable pointer to, as
// a whole or a part of it: not a pointer to a value made for it, one that
// cannot be written through, or one to what a pointer the binding holds
// points at, which leaves the binding as it is.
func (m *mover) writablePointerTo(e *air.Expr) (air.LocalID, bool) {
	if e.Kind != air.ExprMutRef || e.Target == nil {
		return 0, false
	}
	if payload, _ := e.Payload.(*air.ReferenceExprPayload); payload != nil && (payload.Mode == air.FreshValue || payload.ReadOnly) {
		return 0, false
	}
	for x := e.Target; x != nil; x = x.Target {
		if local, ok := localOf(x); ok {
			return local, true
		}
		switch x.Kind {
		case air.ExprGetField, air.ExprTupleElem, air.ExprListAt, air.ExprListAtChecked, air.ExprMapGet:
			if x.Target != nil && !m.a.types.isPointer(x.Target.Type) {
				continue
			}
		}
		break
	}
	return 0, false
}

// goneAfterStatement reports whether e, an operand read where it is,
// may be or refer to a value that is gone when its statement is done: one
// made here that nothing keeps (mayBeNew), one lent only for the statement
// (mayBeLent), or a borrow or view of either (refersToTemporary). The
// verifier asks the same of an operand a call's result may refer into
// (verifyResultLoans).
func (m *mover) goneAfterStatement(e *air.Expr) bool {
	if e == nil {
		return false
	}
	if m.mayBeNew(e) || m.mayBeLent(e) {
		return true
	}
	gone, _ := m.refersToTemporary(e)
	return gone
}

// unwrapsNew reports whether e takes a value out of a new one, through one
// unwrapping or several: `make().expect("there")`.
func (m *mover) unwrapsNew(e *air.Expr) bool {
	if e == nil || !unwraps(e.Kind) || e.Target == nil || !m.fallsBackToNew(e) {
		return false
	}
	// fresh, all: what is unwrapped is the unwrapping's to free.
	return m.fresh(e.Target) || m.unwrapsNew(e.Target)
}

// refers reports whether the value of e, the result of a block, can refer to
// a binding declared in that block: it is or holds a pointer or a function
// value, which may have borrowed one, or it is a value read where it is held.
func (m *mover) refers(e *air.Expr, how string) bool {
	types := m.a.types
	if types.mayHoldPointer(e.Type) || types.isPointer(e.Type) || types.holds(e.Type, air.TypeFunction) {
		return true
	}
	// fresh, all: a value that may be read in place refers to its holder.
	return how == "" && !m.fresh(e) && (m.movable(e.Type) || m.implicit(e.Type))
}

// scoped lists the bindings declared by the statements of blk that end with
// it, or nothing when the block's bindings have to outlast it.
func (m *mover) scoped(blk *air.Block) []air.LocalID {
	if !m.scopes[blk] {
		return nil
	}
	var ending []air.LocalID
	for i := range blk.Stmts {
		st := &blk.Stmts[i]
		if st.Kind != air.StmtLet {
			continue
		}
		if _, deferred := m.pinned[st.Local]; deferred {
			// Deferred work reads the binding when the function returns.
			continue
		}
		ending = append(ending, st.Local)
	}
	return ending
}

// tried says what happens to the value `try` unwraps, given what happens to
// the value `try` hands out. A result read in place is still taken when its
// error owns storage, because a failure returns that error to the caller.
func (m *mover) tried(e *air.Expr, how string) string {
	// fresh, all: a result read in place is taken only for its error.
	if how != "" || e.Kind != air.ExprTryResult || e.Target == nil || m.fresh(e.Target) {
		return how
	}
	info := m.a.types.info(e.Target.Type)
	if info == nil || info.Kind != air.TypeResult {
		return how
	}
	if m.movable(info.Error) || m.implicit(info.Error) {
		return "unwrapped by `try`, which returns its error"
	}
	return how
}

// operand walks an expression whose value is read where it is made and not
// taken. A new value in that position has no owner; it is recorded as a
// temporary, and operand reports that it was.
func (m *mover) operand(e *air.Expr) bool {
	if e == nil {
		return false
	}
	if payload, _ := e.Payload.(*air.ReferenceExprPayload); e.Kind == air.ExprMutRef && payload != nil && payload.Mode == air.FreshValue {
		// `&[1, 2]` passed to a call or read on the spot: no binding owns
		// a cell for the value, so the value is a temporary and the
		// pointer is to where it is kept until the statement is done.
		m.lent[e] = true
		m.writableCellOf(e, payload)
		if !skipLentStatic && !payload.ReadOnly && e.Target != nil && !m.fresh(e.Target) && m.ownsOutright(e.Target) && (m.movable(e.Target.Type) || m.implicit(e.Target.Type)) {
			// `&mut Maybe::new<T>()` given to a call: what the call writes
			// through the pointer is kept where the statement frees it.
			m.temporaries[e.Target] = true
			m.expr(e.Target, "")
			return true
		}
		m.operand(e.Target)
		return true
	}
	if e.Kind == air.ExprTraitRefProject || e.Kind == air.ExprTraitUpcast {
		// `&mut Reading{}` passed where a `mut Reader` is wanted: the trait
		// value refers to the value the pointer is to, so the pointer is
		// lent as it is on its own.
		if payload, _ := e.Target.Payload.(*air.ReferenceExprPayload); e.Target.Kind == air.ExprMutRef && payload != nil && payload.Mode == air.FreshValue {
			return m.operand(e.Target)
		}
	}
	// fresh, all: the operand is the statement's to free (see mayBeNew for what may be gone).
	temporary := m.fresh(e) && (m.movable(e.Type) || m.implicit(e.Type))
	if temporary {
		m.temporaries[e] = true
	}
	m.expr(e, "")
	return temporary
}

// skipLentStatic has operand keep `&mut` of a value with no storage of its
// own on the stack, where nothing frees what is written through it, for a
// test to show the verifier finds it.
var skipLentStatic bool

// writableCellOf reports `&mut` of a value the statement does not own:
// one a binding, an `Any` or a c::Handle holds, reached through `or`, a
// match, `unsafe::cast` or `value()`. The pointer is to a cell made for the
// statement, which gets a copy of the value's descriptor and shares its
// storage; a change through it that grows or replaces that storage frees
// what the owner still holds, which frees it again. `&` of such a value
// only reads it. `&mut` of a value the statement owns outright, new or
// with no storage freeing touches (an empty Maybe, a literal), is the
// cell's own: nothing else frees what the cell shares. C, given
// the pointer for a call, writes the elements or fields it points at,
// which are the owner's own, and cannot grow or free the storage.
func (m *mover) writableCellOf(e *air.Expr, payload *air.ReferenceExprPayload) {
	if payload.ReadOnly || m.toC[e] || e.Target == nil || m.ownsOutright(e.Target) || !(m.movable(e.Target.Type) || m.implicit(e.Target.Type)) {
		return
	}
	what := "a value this statement does not own"
	if isHandleValue(e.Target) {
		what = "the value a `c::Handle` lends"
	}
	m.report(fmt.Sprintf("`&mut` of %s cannot be written through", what),
		"bind the value to a `mut` name and pass `&mut` of that, or pass `&` to only read it",
		air.SourcePos{}, "")
}

// skipKeptCellRule turns keptCellOf off for `&`, for a test to show the
// verifier finds what it would refuse.
var skipKeptCellRule bool

// keptCellOf reports `&` or `&mut` of a value the statement does not own
// outright where the pointer outlives the statement: bound to a name,
// assigned, returned or stored. The cell made for it is freed with the
// value in it by whatever keeps the pointer (Boxes), so the value must be
// the statement's own on every path: new, or a value with no storage that
// freeing touches (ownsOutright). A value another owner holds, which is
// freed by that owner too, would be freed twice. Within the statement
// (operand) the pointer is to a copy that nothing frees, and `&` of any
// value is accepted there.
func (m *mover) keptCellOf(e *air.Expr, payload *air.ReferenceExprPayload) {
	if !payload.ReadOnly {
		m.writableCellOf(e, payload)
		return
	}
	if skipKeptCellRule || m.toC[e] || e.Target == nil || !(m.movable(e.Target.Type) || m.implicit(e.Target.Type)) || m.ownsOutright(e.Target) {
		return
	}
	what := "a value this statement does not own"
	if isHandleValue(e.Target) {
		what = "the value a `c::Handle` lends"
	}
	m.report(fmt.Sprintf("`&` of %s cannot be kept past the statement", what),
		"bind the value to a name first and take `&` of that, or `.copy()` it",
		air.SourcePos{}, "")
}

// ownsOutright reports whether every value e may be is the statement's own
// to free: it is new (fresh), or each value it may be, through wrappers,
// unwrappings, both sides of an `or` and the results of blocks
// (eachSource), has no storage that freeing touches: an empty Maybe, a
// literal, a named function, a number (storedStatic, storedNone).
func (m *mover) ownsOutright(e *air.Expr) bool {
	// fresh, all: every value e may be is new.
	if m.fresh(e) {
		return true
	}
	all := true
	eachSource(e, func(source *air.Expr) {
		switch {
		case empty(source):
		case m.storage(source) == storedStatic, m.storage(source) == storedNone:
		default:
			all = false
		}
	})
	return all
}

// cArguments records the `&mut` arguments of a call to C (toC).
func (m *mover) cArguments(e *air.Expr) {
	for i := range e.Args {
		if e.Args[i].Kind == air.ExprMutRef {
			m.toC[&e.Args[i]] = true
		}
	}
}

// share records that local is bound to part of another binding's value.
func (m *mover) share(local air.LocalID, a alias) {
	m.aliases[local] = a
	m.shared[local] = true
	if a.hasRoot {
		m.aliasedBy[a.root] = append(m.aliasedBy[a.root], local)
	}
}

func (m *mover) report(message, help string, related air.SourcePos, note string) {
	m.c.add(Diagnostic{
		File: m.a.sourceFile(m.module), Pos: m.pos, Function: m.fn.Name,
		Message: message, Help: help, Related: related, RelatedNote: note,
	})
}

func (m *mover) localName(local air.LocalID) string {
	if local >= 0 && int(local) < len(m.fn.Locals) {
		return m.fn.Locals[local].Name
	}
	return "?"
}

// movable reports whether a value of the type is moved when it is taken. A
// value whose type is a type parameter is moved too: the type it stands for
// may own storage, and the body is checked once for all of them. So is a
// function value, which may be a closure that owns what it captured.
func (m *mover) movable(id air.TypeID) bool {
	types := m.a.types
	return (types.ownsStorage(id) || types.holds(id, air.TypeParam) || types.holds(id, air.TypeFunction)) && !types.isPointer(id)
}

// implicit reports whether a value of the type is copied when it is taken:
// it holds a string or a channel, and nothing that would make it move
// instead. A copy of a string has bytes of its own; a copy of a channel is
// another handle to the same channel.
func (m *mover) implicit(id air.TypeID) bool {
	types := m.a.types
	if m.movable(id) || types.isPointer(id) {
		return false
	}
	for _, kind := range []air.TypeKind{air.TypeStr, air.TypeChannel, air.TypeReceiver, air.TypeSender} {
		if types.holds(id, kind) {
			return true
		}
	}
	return false
}

// taken records that the value of e is taken by something that keeps it,
// when e reads the value from where it stays. A value that copies implicitly
// is copied there.
func (m *mover) taken(e *air.Expr, how string) {
	if how != "" && m.implicit(e.Type) {
		m.copies[e] = true
	}
}

// takenAt is the key in takes of a move made where the walk is: the
// position of the statement the borrow check visits that the move is part
// of, however deeply it is nested in blocks, conditionals, matches,
// arguments or literals, as the value of a block or not. A move in the
// function's result, or in a catch block's, is made as the function
// returns: its key is exitPos.
func (m *mover) takenAt() air.SourcePos {
	if m.statement.Line > 0 {
		return m.statement
	}
	return m.exitPos()
}

// exitPos is the key in takes of the moves made as the function returns.
func (m *mover) exitPos() air.SourcePos {
	if pos := m.fn.Body.ResultPos; pos.Line > 0 {
		return pos
	}
	return m.fn.Pos
}

func (m *mover) setPos(pos air.SourcePos) {
	if pos.Line > 0 {
		m.pos = pos
	}
}

// block walks b. how says what happens to the block's result: it is empty
// when the result is read in place, and otherwise names what takes it.
func (m *mover) block(b *air.Block, how string) {
	outer := m.stmt
	defer func() { m.stmt = outer }()
	for i := range b.Stmts {
		m.stmt = &b.Stmts[i]
		m.walkStmt(&b.Stmts[i])
	}
	m.stmt = b.Result
	if _, seen := m.scopes[b]; !seen {
		m.scopes[b] = true
	}
	if b.Result != nil && m.refers(b.Result, how) {
		// The value of the block may refer to a binding declared in it,
		// which therefore has to outlast the block.
		m.scopes[b] = false
	}
	if b.Result != nil {
		m.setPos(b.ResultPos)
		if how == "" {
			// A new value that ends a block nothing takes has no owner.
			m.operand(b.Result)
			return
		}
		m.expr(b.Result, how)
	}
}

func (m *mover) walkStmt(st *air.Stmt) {
	m.setPos(st.Pos)
	if st.Pos.Line > 0 {
		outer := m.statement
		m.statement = st.Pos
		defer func() { m.statement = outer }()
	}
	switch st.Kind {
	case air.StmtLet, air.StmtAssign:
		if site, ok := m.state.moved[st.Local]; ok && site.cell && st.Kind == air.StmtAssign {
			// The closure keeps the cell the binding lives in, and frees
			// it with itself: a value put there would be the closure's.
			name := m.localName(st.Local)
			taker := "a closure that outlives this call"
			if site.how == capturedByHandle {
				taker = "the closure given to `c::handle`"
			}
			m.report(fmt.Sprintf("`%s` is assigned after %s took it", name, taker),
				fmt.Sprintf("the closure keeps `%s`: bind the new value to a new name with `let`, or keep a value this function and the closure both change in a `mut` module binding", name), site.pos, "taken here")
			return
		}
		if st.Take {
			m.takeInto(st)
			return
		}
		if m.takenApart(st) {
			// `let xs, s = pair` names an element that moves, so the pair
			// is taken as `let p = pair` would take it. The binding the
			// compiler keeps it in owns what the names leave.
			m.expr(st.Value, "taken apart")
			m.kept[st.Local] = true
			m.state.rebind(st.Local)
			delete(m.aliases, st.Local)
			return
		}
		how := ""
		// `let x = xs[i]` names the element where it is, and bind records
		// that; it is refused only if the name is then moved. A binding
		// that is also bound to a value of its own owns what it holds, so
		// it takes the element whenever it is bound to one: a copy of one
		// that copies implicitly, and an error, where the element is read,
		// for one that moves.
		inPlace := st.Value != nil && st.Value.Kind == air.ExprListAt && m.namesElements(st.Local)
		if isSourceBinding(m.fn, st.Local) && !inPlace {
			how = fmt.Sprintf("bound to `%s`", m.localName(st.Local))
			if st.Kind == air.StmtAssign {
				how = fmt.Sprintf("assigned to `%s`", m.localName(st.Local))
			}
		} else if !isSourceBinding(m.fn, st.Local) && m.holdsNewValues(st.Local) {
			// A binding the compiler makes for a value nothing else holds,
			// such as the list a `for` loop walks when a call made it, keeps
			// that value: a part of it is taken out of it, and a block's
			// value is not left to be freed when the block is done.
			how = "taken by the loop"
			// It may also be a binding's value, as the default of an
			// `or` is: the binding keeps that, and the loop is given a
			// copy of it, made only when it is the value walked.
			eachSource(st.Value, func(source *air.Expr) {
				if source != st.Value && !m.madeHere(source) && !empty(source) && m.movable(source.Type) {
					if _, ok := localOf(placeRoot(source)); ok {
						m.copies[source] = true
					}
				}
			})
		}
		outer := m.bound
		m.bound = st
		m.expr(st.Value, how)
		m.bound = outer
		m.bind(st.Local, st.Value, how != "")
		// fresh, all: a name for a value some binding may hold reads it in place.
		if how == "" && st.Value != nil && !m.fresh(st.Value) {
			// The name reads its value where it is.
			m.tie(st.Local, st.Value)
		}
	case air.StmtAssignGlobal:
		m.expr(st.Value, "stored in a module binding")
	case air.StmtSetField, air.StmtSetPointee, air.StmtSetForeignField:
		if st.Kind != air.StmtSetPointee && st.Target != nil {
			if what, frees := m.fieldFrees(st); frees {
				m.sharedChange(st.Target, what)
			}
		}
		if st.Kind == air.StmtSetField && m.refill(st) {
			return
		}
		if st.Kind == air.StmtSetForeignField {
			m.expr(st.Value, "")
			m.expr(st.Target, "")
			break
		}
		m.expr(st.Target, "")
		m.expr(st.Value, "stored in "+m.describe(st.Target))
		if st.Kind == air.StmtSetField {
			// The value may have been moved out of the field it is put
			// back in: `s.items = s.items`.
			if local, field, ok := m.fieldSet(st); ok {
				m.putBack(local, field)
			}
		}
	case air.StmtWhile:
		m.loop(st.Condition, &st.Body, nil)
	case air.StmtForMap:
		m.expr(st.Target, "")
		for _, local := range []air.LocalID{st.Local, st.ValueLocal} {
			m.state.rebind(local)
			m.tie(local, st.Target)
			if st.Take {
				// `for own` gives each key and value to the body.
				delete(m.aliases, local)
				continue
			}
			m.share(local, alias{from: "the map being iterated"})
		}
		m.loop(nil, &st.Body, []air.LocalID{st.Local, st.ValueLocal})
	case air.StmtBreak:
		if len(m.loops) > 0 {
			frame := m.loops[len(m.loops)-1]
			frame.breaks = append(frame.breaks, m.state.clone())
		}
		m.state.dead = true
	case air.StmtDefer:
		m.deferredWork(st)
	default:
		m.expr(st.Value, "")
		m.expr(st.Target, "")
		// The result of an expression statement is discarded.
		m.operand(st.Expr)
		m.expr(st.Condition, "")
		m.block(&st.Body, "")
	}
}

// refill walks an assignment to a field of a partly moved value, which
// puts a value back where parts were moved out: `s.items = ..` after
// `let items = s.items`. It reports false, leaving the statement to the
// rest of walkStmt, when the field is not in such a value. The value is
// made before it is stored, and the field's old value, which the move
// left empty, is freed as any field's old value is: the assignment
// frees nothing a move took. A field inside a part that was moved out is
// gone with that part, and cannot be assigned.
func (m *mover) refill(st *air.Stmt) bool {
	local, field, ok := m.fieldSet(st)
	if !ok || len(m.state.parts[local]) == 0 {
		return false
	}
	place := m.describe(&air.Expr{Kind: air.ExprGetField, Type: air.NoType, Target: st.Target, Payload: &air.FieldExprPayload{Field: st.Field}})
	root := st.Target
	for root.Kind == air.ExprGetField || root.Kind == air.ExprTupleElem {
		root = root.Target
	}
	m.walked[root] = true
	m.endCopies(local)
	if site, moved := m.state.moved[local]; moved {
		m.usedAfterMove(local, site)
		return true
	}
	for _, moved := range sortedPaths(m.state.parts[local]) {
		if overlap(moved, field) && len(moved) < len(field) {
			m.usedAfterPartMove(local, place, m.state.parts[local][moved])
			return true
		}
	}
	m.expr(st.Value, "stored in "+place)
	m.putBack(local, field)
	return true
}

// fieldSet resolves the field a StmtSetField assigns, when it lies in the
// value of a binding (partPlace), to that binding and the field's path.
func (m *mover) fieldSet(st *air.Stmt) (air.LocalID, string, bool) {
	local, path, _, ok := m.partPlace(st.Target)
	if !ok {
		target, isLocal := localOf(st.Target)
		if !isLocal || m.a.types.isPointer(st.Target.Type) && !m.boxes(target) {
			return 0, "", false
		}
		local, path = target, ""
	}
	return local, path + "." + strconv.Itoa(st.Field), true
}

// putBack records that the field at path in the value of local holds a
// value again, and so does every part of it that was moved out.
func (m *mover) putBack(local air.LocalID, path string) {
	for _, moved := range sortedPaths(m.state.parts[local]) {
		if overlap(moved, path) && len(moved) >= len(path) {
			delete(m.state.parts[local], moved)
		}
	}
}

func sortedPaths(parts map[string]moveSite) []string {
	paths := make([]string, 0, len(parts))
	for path := range parts {
		paths = append(paths, path)
	}
	sort.Strings(paths)
	return paths
}

// namesElements reports whether every value local is bound to is an element
// read where it is, `xs[i]`: the binding then names an element and never
// owns what it holds.
func (m *mover) namesElements(local air.LocalID) bool {
	defs, known := m.knownDefs(local)
	if !known {
		// A closure, or a pointer to it, may give it a value of its own.
		return false
	}
	for _, def := range defs {
		if def == nil || def.Kind != air.ExprListAt || m.ofTemporary(def) {
			return false
		}
	}
	return len(defs) > 0
}

// ofTemporary reports whether e, an element or a field, lies in storage
// that is gone after its statement: a value made where it is read that
// nothing keeps, as the list a call returns in `names()[1]`, or the list a
// view of such a value is of, as in `names().slice().expect("s")[1]`,
// through fields, elements, unwrappings, `or`s and blocks
// (goneAfterStatement). A name for the part cannot read it in place, as its
// root does not outlive the name: it takes it, as a copy when it copies
// implicitly.
func (m *mover) ofTemporary(e *air.Expr) bool {
	// storage, all: a part lies where its Target's value does; a slice is
	// asked of as a whole (refersToTemporary).
	for e != nil && e.Target != nil && e.Kind != air.ExprListSlice && storageOf(e.Kind) == storedPart {
		e = e.Target
	}
	if e == nil {
		return false
	}
	switch storageOf(e.Kind) {
	case storedNamed, storedStatic, storedNone:
		return false
	}
	return m.madeHere(e) || m.goneAfterStatement(e)
}

// takeInto walks a binding made by a `for own` loop, which takes its value
// from where it is read.
func (m *mover) takeInto(st *air.Stmt) {
	switch st.Value.Kind {
	case air.ExprListAt:
		// An item, out of the list the loop took. The binding the program
		// named owns it.
		m.expr(st.Value, "")
	case air.ExprGetField, air.ExprDeref:
		// The collection, out of a field or from behind a reference. The
		// statement that follows leaves an empty one there, so nothing is
		// moved out of the value it was part of.
		m.expr(st.Value, "")
		m.kept[st.Local] = true
	default:
		// The collection, from a binding that is moved or from the
		// expression that made it.
		m.expr(st.Value, "taken by `for own`")
		m.kept[st.Local] = true
	}
	m.state.rebind(st.Local)
	delete(m.aliases, st.Local)
}

// takenApart reports whether the statement binds the tuple a destructuring
// takes apart to a value that already has a place, and the destructuring
// names an element that moves.
func (m *mover) takenApart(st *air.Stmt) bool {
	// fresh, all: the tuple taken apart is a binding's.
	if st.Kind != air.StmtLet || st.Value == nil || !strings.HasSuffix(m.localName(st.Local), "$tuple") || m.fresh(st.Value) {
		return false
	}
	if m.apart == nil {
		m.apart = map[air.LocalID]bool{}
		eachExpr(&m.fn.Body, func(e *air.Expr) {
			if e.Kind != air.ExprTupleElem || !m.movable(e.Type) {
				return
			}
			if local, ok := localOf(e.Target); ok {
				m.apart[local] = true
			}
		})
	}
	return m.apart[st.Local]
}

// bind records that local now holds value. taken says the binding took
// the value, so that it holds a value of its own.
func (m *mover) bind(local air.LocalID, value *air.Expr, taken bool) {
	m.state.rebind(local)
	delete(m.aliases, local)
	if value == nil || taken {
		return
	}
	switch value.Kind {
	case air.ExprListAt, air.ExprMapKeyAt, air.ExprMapValueAt:
		// A `for` loop binds its variable to an element in place, read
		// through a local of the loop's own; `let x = xs[i]` binds one of
		// the program's.
		from := "the collection being iterated"
		if target, ok := localOf(value.Target); value.Kind == air.ExprListAt && (!ok || isSourceBinding(m.fn, target)) {
			from = "the collection it was read from"
		}
		m.share(local, alias{from: from})
		return
	}
	if isSourceBinding(m.fn, local) {
		return
	}
	if a, ok := m.aliasOf(value); ok {
		m.share(local, a)
	}
}

// aliasOf reports what a name bound to the value of e without taking it
// refers to. It reports false when e produces a value of its own.
func (m *mover) aliasOf(e *air.Expr) (alias, bool) {
	if e == nil {
		return alias{}, false
	}
	if local, ok := localOf(e); ok {
		return alias{root: local, hasRoot: true}, true
	}
	switch e.Kind {
	case air.ExprListAt, air.ExprListAtChecked, air.ExprMapGet, air.ExprMapKeyAt, air.ExprMapValueAt:
		return alias{from: "the collection it was read from"}, true
	case air.ExprUnsafeCast:
		return alias{from: "the `Any` it was read from"}, true
	case air.ExprLoadGlobal, air.ExprGetField, air.ExprTupleElem, air.ExprDeref:
		root := placeRoot(e)
		if root.Kind == air.ExprLoadGlobal {
			return alias{from: "`" + m.describe(e) + "`"}, true
		}
		if local, ok := localOf(root); ok && m.named(local) {
			return alias{from: "`" + m.describe(e) + "`"}, true
		}
	}
	return alias{}, false
}

// named reports whether a local stands for storage the program can name: a
// source binding, or a temporary that refers to one.
func (m *mover) named(local air.LocalID) bool {
	if isSourceBinding(m.fn, local) {
		return true
	}
	if _, ok := m.aliases[local]; ok {
		return true
	}
	_, ok := m.borrowed[local]
	return ok
}

// loop walks a loop until another pass would find nothing new. bound lists
// the bindings the loop itself binds anew on each pass, as a loop over a map
// does its key and value.
func (m *mover) loop(condition *air.Expr, body *air.Block, bound []air.LocalID) {
	entry := m.state
	frame := &loopFrame{}
	m.loops = append(m.loops, frame)
	var exit *moveState
	// Each pass can only add moved bindings, moved parts and reads that
	// may be a binding's last, so this ends within one pass for each of
	// those. A part is moved by a read of its binding.
	settled := false
	for pass := 0; pass <= len(m.fn.Locals)+2*m.readCount()+1; pass++ {
		m.state = entry.clone()
		frame.breaks = nil
		m.expr(condition, "")
		exit = m.state.clone()
		for _, local := range bound {
			m.state.rebind(local)
		}
		m.block(body, "")
		for _, state := range frame.breaks {
			exit.join(state)
		}
		if entry.covers(m.state) {
			settled = true
			break
		}
		back := m.state.clone()
		for local, site := range back.moved {
			if _, ok := entry.moved[local]; !ok {
				site.carried = true
				back.moved[local] = site
			}
		}
		for local, parts := range back.parts {
			for path, site := range parts {
				if _, ok := entry.parts[local][path]; !ok {
					site.carried = true
					parts[path] = site
				}
			}
		}
		next := entry.clone()
		next.join(back)
		entry = next
	}
	if !settled {
		m.unsettled = true
	}
	m.loops = m.loops[:len(m.loops)-1]
	m.state = exit
}

// deferredWork walks a `defer`. Its body runs when the function returns, so
// what it reads has to stay in place until then.
func (m *mover) deferredWork(st *air.Stmt) {
	pos := m.pos
	saved := m.state.clone()
	m.expr(st.Value, "")
	m.expr(st.Expr, "")
	m.block(&st.Body, "")
	m.state = saved
	pin := func(local air.LocalID) {
		m.pinned[local] = true
		if _, ok := m.state.deferred[local]; !ok {
			m.state.deferred[local] = pos
		}
	}
	visit := func(e *air.Expr) {
		if local, ok := localOf(e); ok {
			pin(local)
		}
		if e.Kind == air.ExprMakeClosure {
			if payload, _ := e.Payload.(*air.CallExprPayload); payload != nil {
				for _, local := range payload.CaptureLocals {
					pin(local)
				}
			}
		}
	}
	eachExprIn(st.Value, visit)
	eachExprIn(st.Expr, visit)
	eachExpr(&st.Body, visit)
}

// branch runs walk on a copy of the current state and returns the state it
// ends in.
func (m *mover) branch(walk func()) *moveState {
	saved := m.state
	m.state = saved.clone()
	walk()
	result := m.state
	m.state = saved
	return result
}

// merge replaces the current state with the join of the branches.
func (m *mover) merge(branches []*moveState) {
	if len(branches) == 0 {
		return
	}
	result := branches[0]
	for _, state := range branches[1:] {
		result.join(state)
	}
	m.state = result
}

// expr walks e. how is empty when the value of e is read in place, and
// otherwise names what takes the value.
func (m *mover) expr(e *air.Expr, how string) {
	if e == nil {
		return
	}
	if what, frees := m.freesThroughSlot(e); frees {
		m.sharedChange(e.Target, what)
	}
	read := func(child *air.Expr) { m.operand(child) }
	readBlock := func(b *air.Block) { m.block(b, "") }

	switch e.Kind {
	case air.ExprMutRef:
		// `&mut T{...}` puts a new value in a cell of its own, which keeps
		// it; the value is not a temporary.
		if payload, _ := e.Payload.(*air.ReferenceExprPayload); payload != nil && payload.Mode == air.FreshValue {
			m.keptCellOf(e, payload)
			m.expr(e.Target, "")
			return
		}
	case air.ExprLoadLocal:
		local, ok := localOf(e)
		if !ok {
			return
		}
		m.walked[e] = true
		if how != "" && m.movable(e.Type) && !m.copies[e] {
			m.at = e
			m.take(local, how)
			m.at = nil
		} else {
			m.taken(e, how)
			m.read(local)
			if m.copies[e] {
				m.copiedFrom(e, local)
			}
		}
		return
	case air.ExprLoadGlobal, air.ExprGetField, air.ExprTupleElem, air.ExprDeref:
		m.taken(e, how)
		if how != "" && m.movable(e.Type) && !m.copies[e] {
			m.at = e
			taken := m.takePlace(e, how)
			m.at = nil
			if taken {
				return
			}
		}
		if local, path, root, ok := m.partPlace(e); ok && m.copies[e] && m.takesAtLastUse(e.Type) && !m.boxes(local) && isSourceBinding(m.fn, local) {
			// A copy of a part that copies implicitly: at the binding's
			// last use it is the part itself, taken out (see lastUses).
			m.walked[root] = true
			m.readPart(local, path, m.describe(e))
			m.copiedFrom(e, local)
			m.partCopies[e] = true
			return
		}
		if local, path, root, ok := m.partPlace(e); ok && len(m.state.parts[local]) > 0 {
			// A part of a partly moved value: only the parts moved out
			// of it are gone.
			m.walked[root] = true
			m.readPart(local, path, m.describe(e))
			return
		}
	case air.ExprListAt, air.ExprListAtChecked, air.ExprMapGet, air.ExprMapKeys, air.ExprListToList, air.ExprUnsafeCast:
		// Each of these hands out elements that still belong to the
		// collection they were read from: `xs[i]`, `at`, `get`, and
		// `unsafe::cast`, which reads the value an `Any` holds. A `for`
		// loop's own element reads, and `let x = xs[i]`, are bound in
		// place; see bind.
		handed := e.Type
		if e.Kind == air.ExprMapKeys || e.Kind == air.ExprListToList {
			// The list is new; what it holds are the collection's elements.
			handed = air.NoType
			if info := m.a.types.info(e.Type); info != nil {
				handed = info.Elem
			}
		} else {
			m.taken(e, how)
		}
		if how != "" && m.movable(handed) {
			if e.Kind == air.ExprUnsafeCast {
				m.report("a value cannot be moved out of the `Any` that holds it",
					"write `.copy()` on the value", air.SourcePos{}, "")
			} else if st := m.bound; st != nil && st.Value == e && (e.Kind == air.ExprListAtChecked || e.Kind == air.ExprMapGet) {
				m.namedLookup(st.Local, e)
			} else {
				m.report("an element cannot be moved out of the collection it is read from",
					"write `.copy()` on the element", air.SourcePos{}, "")
			}
			eachChild(e, read, readBlock)
			return
		}
	case air.ExprMakeClosure:
		m.at = e
		m.closure(e)
		m.at = nil
		return
	case air.ExprDiscardingFunctionCoercion:
		// The adapter is the compiler's own value. It takes the function it
		// adapts when that function is new or is taken along with it, and
		// borrows it otherwise.
		// fresh, all: the adapter owns what it adapts.
		if e.Target != nil && (how != "" || m.fresh(e.Target)) {
			m.owning[e] = true
		}
		m.expr(e.Target, how)
		return
	case air.ExprTraitUpcast, air.ExprToAny, air.ExprInterfaceConversion:
		if e.Kind == air.ExprTraitUpcast && e.Target != nil && how != "" && m.a.types.isPointer(e.Target.Type) && !m.a.types.isPointer(e.Type) {
			// The trait value refers to what the pointer points at, and
			// its type does not say so: kept, it would outlast that value.
			m.report("a trait value made from a pointer only borrows the value, so it cannot be kept",
				"pass it where it is used, or make it from a copy of the value", air.SourcePos{}, "")
			m.expr(e.Target, "")
			return
		}
		// The value made here owns what it was made from when that is new
		// or is taken along with it, and borrows it otherwise.
		// fresh, all: the value made owns what it is made from.
		if e.Target != nil && (how != "" || m.fresh(e.Target)) {
			m.owning[e] = true
		}
	case air.ExprMakeError:
		m.expr(e.Target, "stored in an error")
		return
	case air.ExprAsyncStart:
		// The fiber takes the function it is started with.
		m.expr(e.Target, "")
		for i := range e.Args {
			if e.Args[i].Kind == air.ExprMakeClosure {
				m.fibers[&e.Args[i]] = true
			}
			m.expr(&e.Args[i], "started as a fiber")
		}
		return
	case air.ExprPanic:
		eachChild(e, read, readBlock)
		m.state.dead = true
		return
	case air.ExprCall, air.ExprCallClosure, air.ExprCallTrait:
		m.call(e)
		return
	case air.ExprForeignCall:
		if arg := handleArgument(e); arg != nil {
			// c::handle takes the value it holds.
			outer := m.handled
			m.handled = arg
			m.expr(arg, "passed to `c::handle`")
			m.handled = outer
			return
		}
		m.cArguments(e)
	case air.ExprForeignMethodCall:
		if isHandleValue(e) {
			m.expr(e.Target, "")
			if how != "" && m.movable(e.Type) {
				m.report("the value a `c::Handle` lends is lent only until the statement ends, so it cannot be "+how,
					"use it where it is, or write `.copy()` on it", air.SourcePos{}, "")
			}
			m.taken(e, how)
			return
		}
		m.cArguments(e)
	case air.ExprTryResult, air.ExprTryMaybe:
		// fresh, all: what `try` unwraps is the try's to free.
		if e.Kind == air.ExprTryMaybe && e.Target != nil && (how != "" || m.fresh(e.Target)) {
			m.unwrapped[e] = true
		}
		m.expr(e.Target, m.tried(e, how))
		for i := range e.Args {
			read(&e.Args[i])
		}
		if payload, _ := e.Payload.(*air.TryExprPayload); payload != nil {
			// The catch block's value is returned in place of the function's.
			m.branch(func() {
				outer := m.statement
				// The function returns once the block is done.
				m.statement = air.SourcePos{}
				m.state.rebind(payload.CatchLocal)
				m.tie(payload.CatchLocal, e.Target)
				m.block(&payload.Catch, "returned")
				m.statement = outer
			})
		}
		return
	case air.ExprMaybeMap, air.ExprMaybeAndThen, air.ExprResultMap, air.ExprResultAndThen, air.ExprResultMapErr:
		m.adapted(e, how)
		return
	case air.ExprAnd, air.ExprOr:
		if payload, _ := e.Payload.(*air.BinaryExprPayload); payload != nil {
			m.expr(payload.Left, "")
			right := m.branch(func() { m.expr(payload.Right, "") })
			m.state.join(right)
			return
		}
	case air.ExprIf:
		if payload, _ := e.Payload.(*air.IfExprPayload); payload != nil {
			m.expr(payload.Condition, "")
			m.merge([]*moveState{
				m.branch(func() { m.block(&payload.Then, how) }),
				m.branch(func() { m.block(&payload.Else, how) }),
			})
			return
		}
	case air.ExprMatch:
		if payload, _ := e.Payload.(*air.MatchExprPayload); payload != nil {
			m.match(e, payload, how)
			return
		}
	case air.ExprMatchMaybe:
		if payload, _ := e.Payload.(*air.MaybeMatchExprPayload); payload != nil {
			m.subject(e.Target)
			for i := range e.Args {
				read(&e.Args[i])
			}
			m.bindPattern(payload.SomeLocal, e.Target)
			m.merge([]*moveState{
				m.branch(func() { m.block(&payload.Some, how) }),
				m.branch(func() { m.block(&payload.None, how) }),
			})
			return
		}
	case air.ExprSelect:
		if payload, _ := e.Payload.(*air.SelectExprPayload); payload != nil {
			// Every arm's channel and value are evaluated, in the order
			// they are written, before an arm is chosen, and a value to
			// send is taken whichever arm is: one no arm sends is freed.
			// What is made in this order; see holdInFlight.
			var made []inFlight
			for i := range payload.Cases {
				arm := &payload.Cases[i]
				// An arm may wait on a channel made for the purpose, such
				// as a timer's, which nothing else holds.
				if arm.Channel != nil {
					m.operand(arm.Channel)
					made = append(made, inFlight{operand: arm.Channel})
				}
				if arm.Value != nil {
					m.selectValues++
					m.expr(arm.Value, selectSend)
					m.selectValues--
					made = append(made, inFlight{operand: arm.Value, taken: true})
				}
			}
			m.holdInFlight(e, made)
			branches := make([]*moveState, 0, len(payload.Cases))
			for i := range payload.Cases {
				arm := &payload.Cases[i]
				branches = append(branches, m.branch(func() {
					if arm.HasBind {
						m.state.rebind(arm.BindLocal)
					}
					m.block(&arm.Body, how)
				}))
			}
			m.merge(branches)
			return
		}
	case air.ExprBlock, air.ExprUnsafeBlock:
		if payload, _ := e.Payload.(*air.BlockExprPayload); payload != nil {
			m.block(&payload.Body, how)
			return
		}
	}

	switch {
	// fresh, all: an unwrapping of a value some binding may hold reads in place.
	case unwraps(e.Kind) && how == "" && !m.fresh(e):
		// The unwrapped value is read in place where what it was unwrapped
		// from is held. Something made here and unwrapped in place is the
		// caller's to keep, as the value of a call is: see fresh.
		eachChild(e, read, readBlock)
	case wraps(e.Kind) || unwraps(e.Kind):
		switch {
		case e.Kind == air.ExprMakeMaybeSome:
			// fresh, all: the Maybe made owns its value.
			if how != "" || m.fresh(e) {
				m.owning[e] = true
			}
		case unwraps(e.Kind):
			m.unwrapped[e] = true
		}
		eachChild(e, func(child *air.Expr) { m.expr(child, how) }, readBlock)
	case stores(e.Kind):
		m.expr(e.Target, "")
		into := "stored in a new value"
		if e.Target != nil {
			into = "stored in " + m.describe(e.Target)
		}
		if e.Kind == air.ExprChannelSend {
			into = "sent on a channel"
		}
		// What is stored is made in this order; see holdInFlight.
		var stored []inFlight
		store := func(child *air.Expr) {
			m.expr(child, into)
			stored = append(stored, inFlight{operand: child, taken: true})
		}
		for i := range e.Args {
			if e.Kind == air.ExprChannelSend && i == 0 {
				// The channel is only used; the value after it is sent.
				m.expr(&e.Args[i], "")
				continue
			}
			store(&e.Args[i])
		}
		switch payload := e.Payload.(type) {
		case *air.AggregateExprPayload:
			if payload != nil {
				for i := range payload.Entries {
					store(&payload.Entries[i].Key)
					store(&payload.Entries[i].Value)
				}
				for i := range payload.Fields {
					field := &payload.Fields[i]
					if e.Kind == air.ExprMakeStruct && e.Target == nil && field.Name != "" {
						// Ownership reports point at the statement, so the
						// field says where in a literal the value went.
						m.expr(&field.Value, fmt.Sprintf("stored in field `%s` of a new `%s`", field.Name, m.a.types.name(e.Type)))
						stored = append(stored, inFlight{operand: &field.Value, taken: true})
						continue
					}
					store(&field.Value)
				}
			}
		case *air.ForeignExprPayload:
			if payload != nil {
				for i := range payload.Fields {
					store(&payload.Fields[i].Value)
				}
			}
		}
		m.holdInFlight(e, stored)
	default:
		eachChild(e, read, readBlock)
	}
}

// newDefault reports whether e is read out of an `or` whose default may be
// new.
func (m *mover) newDefault(e *air.Expr) bool {
	found := false
	var walk func(x *air.Expr)
	walk = func(x *air.Expr) {
		for x != nil {
			switch x.Kind {
			case air.ExprMaybeOr, air.ExprResultOr:
				if len(x.Args) > 0 && m.mayBeNew(&x.Args[0]) {
					found = true
					return
				}
			}
			if base := placeBase(x); base != nil && base != x {
				x = base
				continue
			}
			if flowOf(x.Kind) != flowOwn && x.Target != nil {
				x = x.Target
				continue
			}
			return
		}
	}
	walk(e)
	return found
}

// call walks a call. The callee takes an argument only when the parameter is
// declared `own`; every other argument, a method's receiver included, stays
// with the caller.
func (m *mover) call(e *air.Expr) {
	at := m.pos
	// What is called is read where it is: a function value made only to be
	// called, as in `maker()(x)`, is a temporary like any argument. A
	// borrow it returns may be of what it keeps, which goes with it.
	calleeIsTemporary := m.operand(e.Target)
	if (calleeIsTemporary || m.mayBeGone(e.Target)) && m.a.types.mayHoldPointer(e.Type) {
		help := "bind the function value to a name first"
		if m.newDefault(e.Target) {
			help = "bind the default of the `or` to a name first, as `let d = ..` before `x.or(d)`"
		}
		m.tieGone(e, -1, at, "the call returns a borrow, and the function value it calls is gone after this statement", help)
	}
	var order []int
	// takes reports how the callee takes argument i, or "" when it does not.
	takes := func(int) string { return "" }
	switch payload := e.Payload.(type) {
	case *air.CallExprPayload:
		if payload == nil {
			break
		}
		switch e.Kind {
		case air.ExprCall:
			order = payload.ArgOrder
			if callee := m.a.functionByID(payload.Function); callee != nil {
				takes = func(i int) string {
					if i < len(callee.Signature.Params) && callee.Signature.Params[i].Own {
						return fmt.Sprintf("passed to `%s`", callee.Name)
					}
					return ""
				}
			}
		case air.ExprCallClosure:
			order = payload.ArgOrder
			takes = func(i int) string {
				if i < len(payload.OwnArgs) && payload.OwnArgs[i] {
					return "passed to a function value"
				}
				return ""
			}
		}
	case *air.TraitExprPayload:
		if payload == nil {
			break
		}
		order = payload.ArgOrder
		// The receiver is the call's Target, so Args line up with the
		// method's declared parameters.
		if method := m.a.traitMethod(payload.Trait, payload.Method); method != nil {
			takes = func(i int) string {
				if i < len(method.Signature.Params) && method.Signature.Params[i].Own {
					return fmt.Sprintf("passed to `%s`", method.Name)
				}
				return ""
			}
		}
	}
	// An argument that is, or may be, a temporary, or a borrow or a view
	// of one, is one a borrow the call returns may be of (tiedToResult).
	// The temporary is freed when the statement is done, so such a borrow
	// may not outlive it (tieGone). A temporary the borrow cannot be of, as
	// a key given by value to a lookup, is not in the way.
	tied := func(i int) {
		m.tieGone(e, i, at, "the call returns a borrow, and one of its arguments is a value that is gone after this statement",
			"bind that argument to a name first")
	}
	var made []inFlight
	arg := func(i int) {
		if how := takes(i); how != "" {
			m.expr(&e.Args[i], how)
			made = append(made, inFlight{operand: &e.Args[i], taken: true})
			if gone, _ := m.refersToTemporary(&e.Args[i]); gone && m.tiedToResult(e, i) {
				// Taking a borrow or a view takes the pointer, not what it
				// points at: a temporary it refers to is still freed when
				// the statement is done, and the result may be of it.
				tied(i)
			}
		} else {
			if m.operand(&e.Args[i]) {
				if m.tiedToResult(e, i) {
					tied(i)
				}
			} else if m.mayBeGone(&e.Args[i]) && m.tiedToResult(e, i) {
				// Some value the argument may be, as an `or`'s default or
				// one branch of a conditional, is a temporary, or is lent
				// only for the statement.
				tied(i)
			} else if gone, _ := m.refersToTemporary(&e.Args[i]); gone && m.tiedToResult(e, i) {
				// A borrow or a view of a temporary, given as it is or
				// inside a Maybe, a Result or a block's value: what the
				// call returns may be of the temporary.
				tied(i)
			}
			// Read in place: kept by its owner, or as a temporary.
			made = append(made, inFlight{operand: &e.Args[i]})
		}
	}
	defer func() {
		m.holdInFlight(e, made)
	}()
	if len(order) == len(e.Args) {
		for _, i := range order {
			if i >= 0 && i < len(e.Args) {
				arg(i)
			}
		}
		return
	}
	for i := range e.Args {
		arg(i)
	}
}

func (m *mover) match(e *air.Expr, payload *air.MatchExprPayload, how string) {
	for i := range e.Args {
		m.subject(&e.Args[i])
	}
	for i := range payload.Arms {
		for _, binding := range payload.Arms[i].Bindings {
			m.bindPattern(binding.Local, matchSubject(e, payload, binding.Var))
		}
	}
	branches := make([]*moveState, 0, len(payload.Arms))
	for i := range payload.Arms {
		arm := &payload.Arms[i]
		branches = append(branches, m.branch(func() { m.block(&arm.Body, how) }))
	}
	m.merge(branches)
}

// inFlight is an operand, and whether the expression it is part of takes
// its value. One that is not taken is read in place.
type inFlight struct {
	operand *air.Expr
	taken   bool
}

// holdInFlight records, among the operands of e in the order they are made,
// each one e takes whose value would be left in flight if an operand made
// after it left the function or a loop part way through.
func (m *mover) holdInFlight(e *air.Expr, operands []inFlight) {
	leaves := false
	for i := len(operands) - 1; i >= 0; i-- {
		operand := operands[i].operand
		if leaves && operands[i].taken && (m.movable(operand.Type) || m.implicit(operand.Type)) {
			m.held[operand] = e
		}
		leaves = leaves || mayLeave(operand)
	}
}

// mayLeave reports whether evaluating e may leave the expression it is part
// of without finishing it: a `try` returns from the function, and a `break`
// in a block leaves the loop around the expression.
func mayLeave(e *air.Expr) bool {
	found := false
	var expr func(e *air.Expr)
	var block func(b *air.Block)
	expr = func(e *air.Expr) {
		if e == nil || found {
			return
		}
		if e.Kind == air.ExprTryResult || e.Kind == air.ExprTryMaybe {
			found = true
			return
		}
		eachChild(e, expr, block)
	}
	block = func(b *air.Block) {
		for i := range b.Stmts {
			st := &b.Stmts[i]
			if st.Kind == air.StmtBreak {
				found = true
				return
			}
			for _, part := range []*air.Expr{st.Value, st.Expr, st.Target, st.Condition} {
				expr(part)
			}
			if st.Kind == air.StmtWhile || st.Kind == air.StmtForMap {
				// A `break` in a loop of the expression's own leaves only
				// that loop, but a `try` in it still returns.
				if mayReturn(&st.Body) {
					found = true
				}
				continue
			}
			block(&st.Body)
		}
		expr(b.Result)
	}
	expr(e)
	return found
}

// mayReturn reports whether a `try` in b may return from the function.
func mayReturn(b *air.Block) bool {
	found := false
	eachExpr(b, func(e *air.Expr) {
		if e.Kind == air.ExprTryResult || e.Kind == air.ExprTryMaybe {
			found = true
		}
	})
	return found
}

// matchSubject returns the subject expression a match variable is read from.
func matchSubject(e *air.Expr, payload *air.MatchExprPayload, id air.MatchVarID) *air.Expr {
	for depth := 0; depth <= len(payload.Vars); depth++ {
		if id < 0 || int(id) >= len(payload.Vars) {
			return nil
		}
		v := payload.Vars[id]
		if v.Source == air.MatchVarSubject {
			if v.Index >= 0 && v.Index < len(e.Args) {
				return &e.Args[v.Index]
			}
			return nil
		}
		id = v.Parent
	}
	return nil
}

// bindPattern records a name a pattern binds to the subject or part of it.
func (m *mover) bindPattern(local air.LocalID, subject *air.Expr) {
	m.state.rebind(local)
	delete(m.aliases, local)
	m.tie(local, subject)
	if a, ok := m.aliasOf(subject); ok {
		m.share(local, a)
		return
	}
	if subject == nil || m.matched[subject] {
		// The match owns its subject, and the name the part it names.
		return
	}
	if made := newBehindPointer(subject); made != nil && m.lent[made] {
		// The match only looks at the value, which is freed after it.
		m.share(local, alias{from: "the value the match looks at"})
		return
	}
	// The subject is read where something else keeps it: a binding inside
	// a wrapper, as `Maybe::new(t)` keeps `t`, or a block's or an
	// unwrapping's value. The name is part of that, and owns nothing. A
	// subject that may be one of two values, as an `or` with its default
	// or a conditional may, is no one binding's, and the name cannot be
	// moved.
	if root, ok := soleBinding(subject); ok {
		m.share(local, alias{root: root, hasRoot: true})
		return
	}
	m.share(local, alias{from: "the value the match looks at"})
}

// closure walks the creation of a closure. One that outlives the call owns
// what it captures.
func (m *mover) closure(e *air.Expr) {
	payload, _ := e.Payload.(*air.CallExprPayload)
	if payload == nil {
		return
	}
	child := m.a.functionByID(payload.Function)
	owning := m.fibers[e] || m.flow.siteState(e) == stored
	if owning {
		m.owning[e] = true
	}
	how := capturedByClosure
	switch {
	case m.fibers[e]:
		how = "captured by a fiber"
	case m.handled == e:
		how = capturedByHandle
	}
	for i, local := range payload.CaptureLocals {
		if owning && child != nil && i < len(child.Captures) {
			capture := child.Captures[i]
			if capture.Mode == air.CaptureSlot || m.movable(capture.Type) {
				m.take(local, how)
				if site, ok := m.state.moved[local]; ok && capture.Mode == air.CaptureSlot {
					site.cell = true
					m.state.moved[local] = site
				}
				continue
			}
			if m.implicit(capture.Type) {
				if m.captureCopies[e] == nil {
					m.captureCopies[e] = map[int]bool{}
				}
				m.captureCopies[e][i] = true
			}
		}
		m.read(local)
	}
}

// read checks that local still holds its value and reports whether it does.
func (m *mover) read(local air.LocalID) bool {
	return m.readPart(local, "", "")
}

// readPart checks that the part of the value of local that path selects,
// the whole value when path is empty, is still there, and reports whether
// it is. what is how the program wrote the part. A name that refers to
// part of another binding's value reads some part of that value: a moved
// part of it counts whatever it is.
func (m *mover) readPart(local air.LocalID, path, what string) bool {
	m.endCopies(local)
	owner := local
	for depth := 0; depth <= len(m.fn.Locals); depth++ {
		if site, ok := m.state.moved[owner]; ok {
			m.usedAfterMove(owner, site)
			return false
		}
		if site, ok := m.movedPart(owner, path); ok && !m.c.uncheckedPartReads {
			m.usedAfterPartMove(owner, what, site)
			return false
		}
		a, ok := m.aliases[owner]
		if !ok || !a.hasRoot {
			break
		}
		owner, path, what = a.root, "", ""
	}
	return true
}

// namedLookup reports `let first = rows.at(i)` or `m.get(k)`: the name
// would keep a Maybe of an element that still belongs to the collection.
// Nothing is moved; a name for an element reads it in place, but a name
// for a Maybe of one cannot.
func (m *mover) namedLookup(local air.LocalID, e *air.Expr) {
	from := "the collection"
	of := "the collection"
	if root, ok := localOf(e.Target); ok {
		from = "`" + m.localName(root) + "`"
		of = m.localName(root)
	}
	method := "at"
	help := fmt.Sprintf("match on `%s.at(..)` where it is read, write `%s[..]` when the index is known to be in range, or bind `%s.at(..).copy()`", of, of, of)
	if e.Kind == air.ExprMapGet {
		method = "get"
		help = fmt.Sprintf("match on `%s.get(..)` where it is read, or bind `%s.get(..).copy()`", of, of)
	}
	m.report(fmt.Sprintf("`%s` would keep an element of %s: a name for what `%s` returns cannot read the element in place", m.localName(local), from, method),
		help, air.SourcePos{}, "")
}

// How a closure that outlives the call it is made in takes what it
// captures: one given to `c::handle`, and any other.
const (
	capturedByHandle  = "captured by a closure given to `c::handle`"
	capturedByClosure = "captured by a closure that outlives this call"
)

// selectSend is how a value an arm of a `select` sends is taken.
const selectSend = "sent by an arm of a `select`, whichever arm is chosen"

// movedPart returns a part moved out of the value of local that overlaps
// the part path selects, the first by path when there are several.
func (m *mover) movedPart(local air.LocalID, path string) (moveSite, bool) {
	parts := m.state.parts[local]
	if len(parts) == 0 {
		return moveSite{}, false
	}
	moved := make([]string, 0, len(parts))
	for p := range parts {
		if overlap(p, path) {
			moved = append(moved, p)
		}
	}
	if len(moved) == 0 {
		return moveSite{}, false
	}
	sort.Strings(moved)
	return parts[moved[0]], true
}

// usedAfterPartMove reports a read of what, a part of the value of local
// or the whole of it when what is empty, after the part site names was
// moved out of it.
func (m *mover) usedAfterPartMove(local air.LocalID, what string, site moveSite) {
	key := reportedMove{local: local, pos: site.pos}
	if m.reported[key] {
		return
	}
	m.reported[key] = true
	if what == "" {
		what = m.localName(local)
	}
	message := fmt.Sprintf("`%s` is used after `%s` was moved", what, site.place)
	if what == site.place {
		message = fmt.Sprintf("`%s` is used after it was moved", what)
	}
	if site.carried {
		message = fmt.Sprintf("`%s` was moved in an earlier pass through this loop", site.place)
		if what != site.place {
			message = fmt.Sprintf("`%s` is used after `%s` was moved in an earlier pass through this loop", what, site.place)
		}
	}
	m.report(message,
		fmt.Sprintf("write `%s.copy()` where it is moved", site.place),
		site.pos, "moved here: "+site.how)
}

func (m *mover) usedAfterMove(local air.LocalID, site moveSite) {
	key := reportedMove{local: local, pos: site.pos}
	if m.reported[key] {
		return
	}
	m.reported[key] = true
	name := m.localName(local)
	message := fmt.Sprintf("`%s` is used after it was moved", name)
	if site.carried {
		message = fmt.Sprintf("`%s` was moved in an earlier pass through this loop", name)
	}
	help := fmt.Sprintf("write `%s.copy()` where it is moved", name)
	switch {
	case site.cell:
		// The closure assigns the binding: a copy would not see what it
		// assigns.
		help = fmt.Sprintf("the closure owns `%s` and keeps what it assigns to it: keep a value this function and the closure both change in a `mut` module binding", name)
	case site.how == selectSend:
		// Every arm's value is evaluated before an arm is chosen.
		help = fmt.Sprintf("give each arm that sends `%s` a copy, `%s.copy()`, or choose the channel in the `select` and send `%s` once after it", name, name, name)
	}
	m.report(message, help, site.pos, "moved here: "+site.how)
}

// take moves the value out of local.
func (m *mover) take(local air.LocalID, how string) {
	if !m.read(local) {
		return
	}
	name := m.localName(local)
	if m.selfCalling[local] {
		if st, ok := m.stmt.(*air.Stmt); ok && st.Kind == air.StmtLet && st.Local == local {
			// Its own capture, when it outlives the call: reported where
			// it is moved out.
			return
		}
		// Its environment keeps the cell of the binding, which is freed
		// with the function's frame: the two would have to free each
		// other.
		m.report(fmt.Sprintf("`%s` calls itself, and cannot be moved out of the binding it is declared in", name),
			fmt.Sprintf("declare `%s` at module scope and pass it what it uses, or only call it where it is declared", name), air.SourcePos{}, "")
		return
	}
	if pos, ok := m.state.deferred[local]; ok {
		m.report(fmt.Sprintf("`%s` is moved while deferred work still uses it", name),
			fmt.Sprintf("write `%s.copy()`", name), pos, "deferred here")
		return
	}
	if from, ok := m.borrowed[local]; ok {
		help := fmt.Sprintf("write `%s.copy()`", name)
		if from == borrowedParam {
			help += fmt.Sprintf(", or declare the parameter `own` so the caller gives `%s` up", name)
		}
		m.report(fmt.Sprintf("`%s` cannot be moved: it belongs to %s", name, from), help, air.SourcePos{}, "")
		return
	}
	if a, ok := m.aliases[local]; ok {
		if !a.hasRoot {
			m.report(fmt.Sprintf("`%s` cannot be moved out of %s", name, a.from),
				fmt.Sprintf("write `%s.copy()`", name), air.SourcePos{}, "")
			return
		}
		m.take(a.root, how)
	}
	m.state.moved[local] = moveSite{pos: m.pos, how: how}
	at := m.takenAt()
	m.takes[at] = append(m.takes[at], local)
	if m.at != nil {
		m.moves[m.at] = append(m.moves[m.at], local)
	}
}

// takePlace handles a value taken out of a field, an element, a pointer, or a
// module binding. It reports whether it walked e.
func (m *mover) takePlace(e *air.Expr, how string) bool {
	root := placeRoot(e)
	if root == nil {
		return false
	}
	switch root.Kind {
	case air.ExprLoadGlobal:
	case air.ExprLoadLocal:
		local, _ := localOf(root)
		if e.Kind == air.ExprDeref && m.builder(e.Target) {
			// `let xs = &mut []` read back with `xs.*` gives the value up.
			m.take(local, how)
			return true
		}
		if !m.named(local) {
			// Part of a temporary can be moved out of it, as `let xs, _ =
			// pair()` moves the first element out of the pair it keeps.
			// The part is left empty, so the temporary still frees the
			// rest. A part behind a pointer cannot be emptied where it
			// is, and then the temporary frees nothing.
			if m.at == e && m.partOf(e) {
				m.emptied[e] = true
			} else {
				m.shared[local] = true
			}
			return false
		}
		if part, path, _, ok := m.partPlace(e); ok && part == local && m.at == e {
			m.takePart(e, local, path, how)
			return true
		}
	case air.ExprListAt, air.ExprListAtChecked, air.ExprMapGet:
		// A part of an element still belongs to the collection the
		// element was read from, as the element does.
		if root == e {
			return false
		}
		m.expr(e.Target, "")
		m.report("an element cannot be moved out of the collection it is read from",
			"write `.copy()` on the part of it", air.SourcePos{}, "")
		return true
	default:
		if root == e {
			return false
		}
		// A part of a value that is not bound. When the value is new, as
		// what a call returned is, it is kept until the statement is done
		// and the part is taken out of it there, as out of a temporary
		// above. Any other, such as what was unwrapped from a binding's
		// `Maybe`, still belongs where it was read from.
		// fresh, all: the part is taken out of a temporary; a part of what may be a binding's is refused.
		if m.at == e && m.fresh(root) && m.partUnder(e, root) {
			m.emptied[e] = true
			return false
		}
		m.expr(e.Target, "")
		if !m.fresh(root) {
			// What was unwrapped from a binding's value is still in it:
			// a name bound to it first owns it, and the part can be moved
			// out of the name.
			holder := "what it was read from"
			for x := root; x != nil; x = x.Target {
				if local, ok := localOf(x); ok {
					holder = "`" + m.localName(local) + "`"
					break
				}
			}
			part := strings.TrimPrefix(m.describe(e), m.describe(root))
			m.report(fmt.Sprintf("a part cannot be moved out of a value still in %s", holder),
				fmt.Sprintf("bind the value to a name first, as in `let v = ...`, and move `v%s`; or write `.copy()` on the part", part), air.SourcePos{}, "")
			return true
		}
		m.report("a part cannot be moved out of a value that nothing holds",
			"write `.copy()` on the part, or bind the value to a name and borrow the part with `&`", air.SourcePos{}, "")
		return true
	}
	m.expr(e.Target, "")
	place := m.describe(e)
	message := fmt.Sprintf("`%s` cannot be moved out of `%s`", place, m.describe(root))
	help := fmt.Sprintf("write `%s.copy()`, or borrow it with `&%s`", place, place)
	if local, ok := localOf(root); ok {
		message, help = m.notOwnedPart(e, local)
	}
	m.report(message, help, air.SourcePos{}, "")
	return true
}

// notOwnedPart says why the part e cannot be moved out of the value of
// local, which the function does not own outright, and what to write
// instead.
func (m *mover) notOwnedPart(e *air.Expr, local air.LocalID) (message, help string) {
	place, name := m.describe(e), m.localName(local)
	help = fmt.Sprintf("write `%s.copy()`", place)
	if info := m.a.types.info(e.Type); info != nil && (info.Kind == air.TypeList || info.Kind == air.TypeMap) && m.mayChange(local) {
		help += fmt.Sprintf(", or take its items with `for own` over `%s`, which leaves it empty", place)
	}
	switch from := m.borrowed[local]; {
	case from == borrowedReceiver:
		return fmt.Sprintf("`%s` cannot be moved out of `%s`: it belongs to the method's caller", place, name), help
	case from == borrowedParam && !m.a.types.isPointer(m.fn.Locals[local].Type):
		return fmt.Sprintf("`%s` cannot be moved out of `%s`: it belongs to the caller", place, name),
			fmt.Sprintf("declare the parameter `own` so the caller gives `%s` up, or %s", name, help)
	case from != "":
		return fmt.Sprintf("`%s` cannot be moved out of `%s`: it belongs to %s", place, name, from), help
	case m.a.types.isPointer(m.fn.Locals[local].Type):
		return fmt.Sprintf("`%s` cannot be moved out of what `%s` points at", place, name), help
	}
	return fmt.Sprintf("`%s` cannot be moved out of `%s`", place, name), help + fmt.Sprintf(", or borrow it with `&%s`", place)
}

// mayChange reports whether the function may change what local points
// at, so that `for own` may empty a list in it: the receiver of a `fn mut`
// method, or another pointer.
func (m *mover) mayChange(local air.LocalID) bool {
	return m.a.types.isPointer(m.fn.Locals[local].Type)
}

// partPlace resolves e, a field or a tuple element at any depth, to the
// binding whose storage it lies in, the path of fields it selects there
// (fieldPath) and the read of the binding it starts from. It reports false
// when the part lies behind a pointer, except the pointer of a binding
// that owns the cell it points at (boxes), whose value is that binding's
// own.
func (m *mover) partPlace(e *air.Expr) (local air.LocalID, path string, root *air.Expr, ok bool) {
	var fields []int
	for e != nil && (e.Kind == air.ExprGetField || e.Kind == air.ExprTupleElem) {
		payload, _ := e.Payload.(*air.FieldExprPayload)
		if payload == nil || e.Target == nil {
			return 0, "", nil, false
		}
		fields = append(fields, payload.Field)
		if m.a.types.isPointer(e.Target.Type) {
			local, ok := localOf(e.Target)
			if !ok || !m.boxes(local) {
				return 0, "", nil, false
			}
			return local, fieldPath(fields), e.Target, true
		}
		e = e.Target
	}
	if len(fields) == 0 {
		return 0, "", nil, false
	}
	local, ok = localOf(e)
	if !ok {
		return 0, "", nil, false
	}
	return local, fieldPath(fields), e, true
}

// takePart moves the part e, at path in the value of local, out of it.
//
// A part may be moved out of a value whose storage one binding of the
// function owns outright: a binding it declares, an `own` parameter, a
// name a pattern binds to the part of a subject the match owns, or a
// binding bound to `&mut` of a new value, which owns the cell it points
// at. The part is left empty where it was (Emptied), and the binding is
// partly moved: what it frees is what is left. Reading the moved part, a
// part that holds it, or the whole value is a use after the move, until
// the binding is bound again or the part assigned again.
//
// The binding must be read where the walk sees it: not by a closure or by
// deferred work, which read it when they run. Nothing may borrow the part
// as it is moved: the borrow check sees the move (partTakes). And the part
// must have an empty value to leave (emptiable). The binding must end up
// an owner of what it holds, or a box (checked in plan).
func (m *mover) takePart(e *air.Expr, local air.LocalID, path, how string) {
	place, name := m.describe(e), m.localName(local)
	refuse := func(message, help string) {
		m.expr(e.Target, "")
		m.report(message, help, air.SourcePos{}, "")
	}
	if _, borrowed := m.borrowed[local]; borrowed {
		refuse(m.notOwnedPart(e, local))
		return
	}
	if _, aliased := m.aliases[local]; aliased || !isSourceBinding(m.fn, local) {
		refuse(fmt.Sprintf("`%s` cannot be moved out of `%s`, which names part of another value", place, name),
			fmt.Sprintf("write `%s.copy()`", place))
		return
	}
	if pos, ok := m.state.deferred[local]; ok && !m.c.uncheckedPartReads {
		m.expr(e.Target, "")
		m.report(fmt.Sprintf("`%s` cannot be moved out of `%s` while deferred work still uses it", place, name),
			fmt.Sprintf("write `%s.copy()`", place), pos, "deferred here")
		return
	}
	if m.capturedByClosure(local) && !m.c.uncheckedPartReads {
		refuse(fmt.Sprintf("`%s` cannot be moved out of `%s`: a closure reads `%s`", place, name, name),
			fmt.Sprintf("write `%s.copy()`", place))
		return
	}
	if m.selectValues > 0 && !m.c.uncheckedPartReads {
		// The walk takes each arm as an alternative, but every arm's value
		// is made, and the part emptied, whichever arm runs.
		refuse(fmt.Sprintf("`%s` cannot be moved out of `%s` in an arm of a select: every arm's value is made before one is chosen", place, name),
			fmt.Sprintf("bind `%s` to a name before the select, and send that", place))
		return
	}
	if what, ok := m.emptiable(e.Type); !ok {
		refuse(fmt.Sprintf("`%s` cannot be moved out of `%s`: %s has no empty value to leave in its place", place, name, what),
			fmt.Sprintf("move `%s` whole, or keep the part in a Maybe", name))
		return
	}
	root := e
	for root.Kind == air.ExprGetField || root.Kind == air.ExprTupleElem {
		root = root.Target
	}
	m.walked[root] = true
	if !m.readPart(local, path, place) {
		return
	}
	if m.state.parts[local] == nil {
		m.state.parts[local] = map[string]moveSite{}
	}
	m.state.parts[local][path] = moveSite{pos: m.pos, how: how, place: place}
	take := partTake{local: local, path: path, pos: m.pos}
	at := m.takenAt()
	m.partTakes[at] = append(m.partTakes[at], take)
	m.partsTaken[e] = take
	m.emptied[e] = true
}

// takesPart reports whether e moves a part out of a binding's value: its
// value is taken, not read in place.
func (m *mover) takesPart(e *air.Expr) bool {
	_, ok := m.partsTaken[e]
	return ok
}

// takesAtLastUse reports whether a part of the type, copied where it is
// taken, is taken out instead at its binding's last use: it holds strings,
// and nothing else that owns storage. A channel is shared by its copies,
// which count it.
func (m *mover) takesAtLastUse(id air.TypeID) bool {
	types := m.a.types
	if !m.implicit(id) {
		return false
	}
	for _, kind := range []air.TypeKind{air.TypeChannel, air.TypeReceiver, air.TypeSender} {
		if types.holds(id, kind) {
			return false
		}
	}
	_, ok := m.emptiable(id)
	return ok
}

// capturedByClosure reports whether a closure the function makes captures
// local.
func (m *mover) capturedByClosure(local air.LocalID) bool {
	if m.captured == nil {
		m.captured = map[air.LocalID]bool{}
		eachExpr(&m.fn.Body, func(e *air.Expr) {
			if payload, _ := e.Payload.(*air.CallExprPayload); e.Kind == air.ExprMakeClosure && payload != nil {
				for _, captured := range payload.CaptureLocals {
					m.captured[captured] = true
				}
			}
		})
	}
	return m.captured[local]
}

// emptiable reports whether a value of the type has an empty value, the
// zeroes a moved part is left as, that is a value of the type the program
// may read and free: a string, a list or a map with nothing in it, a
// Maybe with nothing in it, and a struct, a tuple, a fixed array, a Result
// or a union of such values and numbers. When it does not, it names the
// kind of value that has none: a function value, a trait value or a value
// of unknown type.
func (m *mover) emptiable(id air.TypeID) (string, bool) {
	return m.emptiableIn(id, map[air.TypeID]bool{})
}

func (m *mover) emptiableIn(id air.TypeID, visiting map[air.TypeID]bool) (string, bool) {
	info := m.a.types.info(id)
	if info == nil {
		return "a value of unknown type", false
	}
	if visiting[id] {
		return "", true
	}
	visiting[id] = true
	defer delete(visiting, id)
	all := func(ids ...air.TypeID) (string, bool) {
		for _, part := range ids {
			if what, ok := m.emptiableIn(part, visiting); !ok {
				return what, false
			}
		}
		return "", true
	}
	switch info.Kind {
	case air.TypeFunction:
		return "a function value", false
	case air.TypeTraitObject:
		return "a trait value", false
	case air.TypeAny:
		return "a dynamically typed value", false
	case air.TypeParam:
		return "a value of a type parameter", false
	case air.TypeStruct:
		ids := make([]air.TypeID, len(info.Fields))
		for i, field := range info.Fields {
			ids[i] = field.Type
		}
		return all(ids...)
	case air.TypeTuple:
		return all(info.Elems...)
	case air.TypeFixedArray:
		return all(info.Elem)
	case air.TypeResult:
		return all(info.Value, info.Error)
	case air.TypeUnion:
		ids := make([]air.TypeID, len(info.Members))
		for i, member := range info.Members {
			ids[i] = member.Type
		}
		return all(ids...)
	}
	return "", true
}

// partOf reports whether e names a part that lies in the value of a local
// itself: a field or an element, of a field or an element, with no pointer
// on the way.
func (m *mover) partOf(e *air.Expr) bool {
	for e.Kind == air.ExprGetField || e.Kind == air.ExprTupleElem {
		if e.Target == nil || m.a.types.isPointer(e.Target.Type) {
			return false
		}
		e = e.Target
	}
	return e.Kind == air.ExprLoadLocal
}

// partUnder reports whether e names a part that lies in the value of root
// itself: a field or an element, of a field or an element, with no pointer
// on the way.
func (m *mover) partUnder(e, root *air.Expr) bool {
	for e != root {
		if e.Kind != air.ExprGetField && e.Kind != air.ExprTupleElem {
			return false
		}
		if e.Target == nil || m.a.types.isPointer(e.Target.Type) {
			return false
		}
		e = e.Target
	}
	return true
}

// builder reports whether e reads a local the function bound once to a
// pointer to a value it created.
func (m *mover) builder(e *air.Expr) bool {
	local, ok := localOf(e)
	return ok && m.boxes(local)
}

// boxes reports whether the function bound local once, to a pointer to a
// value it created.
func (m *mover) boxes(local air.LocalID) bool {
	defs, known := m.knownDefs(local)
	if !known || len(defs) != 1 {
		return false
	}
	def := defs[0]
	if def == nil || def.Kind != air.ExprMutRef {
		return false
	}
	payload, _ := def.Payload.(*air.ReferenceExprPayload)
	return payload != nil && payload.Mode == air.FreshValue
}

func (m *mover) describe(e *air.Expr) string {
	return describePlace(m.a, m.fn, e)
}

// handleArgument is the value `c::handle(v)` takes, when e is that call. A
// list or a map is passed to it by reference to its descriptor, which is
// the binding or the new value the reference is to.
func handleArgument(e *air.Expr) *air.Expr {
	p, _ := e.Payload.(*air.ForeignExprPayload)
	if e.Kind != air.ExprForeignCall || p == nil || p.Namespace != cimport.RuntimeModulePath || p.Symbol != cimport.GoPrefix+"handle" || len(e.Args) != 1 {
		return nil
	}
	arg := &e.Args[0]
	if p != nil && len(p.ArgABI) > 0 && p.ArgABI[0] == air.ABIParamDescriptorValue && arg.Kind == air.ExprMutRef && arg.Target != nil {
		return arg.Target
	}
	return arg
}

// isHandleValue reports whether e is `h.value()` on a c::Handle, which lends
// the handle's value until the statement ends (ADR 0137).
func isHandleValue(e *air.Expr) bool {
	p, _ := e.Payload.(*air.ForeignExprPayload)
	return e.Kind == air.ExprForeignMethodCall && p != nil && p.Namespace == cimport.RuntimeModulePath &&
		p.Receiver == cimport.GoPrefix+"Handle" && p.Symbol == cimport.GoPrefix+"value"
}
