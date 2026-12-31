package ownership

import (
	"fmt"
	"path/filepath"
	"strings"

	"github.com/akonwi/ard/compiler/air"
)

// Options selects what Analyze reports on.
type Options struct {
	// Include chooses the modules whose declarations are reported. A nil
	// Include reports every module outside the standard library.
	Include func(module air.Module) bool
	// Root is the directory an entry file's recorded path is relative to: its
	// project's root. An empty Root means the working directory.
	Root string
	// UncheckedPartReads, for tests only, lets a program read a part moved
	// out of a binding's value, or the whole value, without an error, and
	// move a part out of a binding a closure or deferred work reads, or in
	// the value of a select's arm, which is made whichever arm runs. The
	// plan's verification still reports each as an internal error. The
	// program then reads what the move left in the part's place. It shows
	// what a read the check missed would do, and that the verification
	// finds it.
	UncheckedPartReads bool
}

// Project identifies the project a program's entry file belongs to.
type Project struct {
	// Name is the project's name. It may be empty.
	Name string
	// Root is the project's root directory. It may be empty.
	Root string
}

// Analyze reports the constructs of program that a single-owner memory model
// would reject or require rewriting.
func Analyze(program *air.Program, options Options) *Report {
	collector := NewCollector(options)
	collector.Add(program, Project{Root: options.Root})
	return collector.Report()
}

// Collector merges the analysis of several programs that share modules, such
// as the entry points of one project, counting each declaration once.
type Collector struct {
	options   Options
	report    *Report
	seen      map[Finding]bool
	functions map[functionKey]bool
	// modules names each source file by the path other modules import it
	// under. A file analyzed as an entry point is otherwise named after
	// itself, which would split one module across two names.
	modules map[string]string
}

type functionKey struct {
	file string
	name string
	line int32
}

// NewCollector returns an empty Collector.
func NewCollector(options Options) *Collector {
	if options.Include == nil {
		options.Include = includeOutsideStdLib
	}
	return &Collector{
		options: options, report: &Report{}, seen: map[Finding]bool{},
		functions: map[functionKey]bool{}, modules: map[string]string{},
	}
}

// Add analyzes one program whose entry file belongs to project.
func (c *Collector) Add(program *air.Program, project Project) {
	options := c.options
	options.Root = project.Root
	for i := range program.Modules {
		module := &program.Modules[i]
		name := module.Path
		entry := strings.HasSuffix(name, ".ard")
		if entry && project.Name != "" {
			name = project.Name + "/" + strings.TrimSuffix(name, ".ard")
		}
		file := sourceFile(module, project.Root)
		if current, ok := c.modules[file]; !ok || (strings.HasSuffix(current, ".ard") && !entry) {
			c.modules[file] = name
		}
	}
	a := newAnalysis(program, options, c.report)
	a.seen = c.seen
	a.declarations()
	for i := range program.Functions {
		fn := &program.Functions[i]
		module := a.moduleByID(fn.Module)
		if module == nil || !a.include(*module) {
			continue
		}
		key := functionKey{file: a.sourceFile(module), name: fn.Name, line: fn.Pos.Line}
		if c.functions[key] {
			continue
		}
		c.functions[key] = true
		a.function(fn, module)
	}
}

// Report returns the findings collected so far, in source order.
func (c *Collector) Report() *Report {
	for i := range c.report.Findings {
		if name, ok := c.modules[c.report.Findings[i].File]; ok {
			c.report.Findings[i].Module = name
		}
	}
	c.report.sort()
	return c.report
}

// sourceFile returns a module's source path in absolute form. An entry file
// is recorded relative to its project's root and an imported one by its
// absolute path, so one file would otherwise appear under two paths.
func sourceFile(module *air.Module, root string) string {
	file := module.SourceFile
	if file == "" {
		return ""
	}
	if !filepath.IsAbs(file) && root != "" {
		file = filepath.Join(root, file)
	}
	if abs, err := filepath.Abs(file); err == nil {
		return abs
	}
	return file
}

func (a *analysis) sourceFile(module *air.Module) string {
	return sourceFile(module, a.root)
}

// newAnalysis prepares the facts every pass over program shares. report may
// be nil for a pass that does not collect findings.
func newAnalysis(program *air.Program, options Options, report *Report) *analysis {
	include := options.Include
	if include == nil {
		include = includeOutsideStdLib
	}
	a := &analysis{
		program:    program,
		types:      newTypeFacts(program),
		escapes:    computeEscapes(program),
		declared:   declaredEscapes(program),
		report:     report,
		seen:       map[Finding]bool{},
		modules:    map[string]*air.Module{},
		typeModule: map[air.TypeID]*air.Module{},
		include:    include,
		root:       options.Root,
	}
	for i := range program.Modules {
		module := &program.Modules[i]
		a.modules[module.Path] = module
		for _, id := range module.Types {
			a.typeModule[id] = module
		}
	}
	return a
}

func includeOutsideStdLib(module air.Module) bool {
	return !strings.HasPrefix(module.Path, "ard/")
}

type analysis struct {
	program *air.Program
	types   *typeFacts
	escapes *escapes
	// declared is the checker's view of the same question; see escapes.
	declared *escapes
	report   *Report
	seen     map[Finding]bool
	modules  map[string]*air.Module
	// typeModule maps a declared type to the module that declares it.
	typeModule map[air.TypeID]*air.Module
	include    func(air.Module) bool
	// root is the directory relative source paths are resolved against.
	root string
	// globalChanges holds the `mut` module bindings each function may
	// change, and anyChanges those any function does: see
	// summarizeGlobals.
	globalChanges map[air.FunctionID]map[air.GlobalID]bool
	anyChanges    map[air.GlobalID]bool
	// exportChanges holds those the functions C may call back may change.
	exportChanges map[air.GlobalID]bool
	// globalReturns holds, for each function that returns a borrow, the
	// `mut` module bindings the borrow may be of, and whether for
	// writing; anyReturns those of every function: see returnsGlobals.
	globalReturns map[air.FunctionID]map[air.GlobalID]bool
	anyReturns    map[air.GlobalID]bool
	// viewParams holds, for each function that returns a borrow, the
	// parameters given by value whose storage it may return a view of.
	viewParams map[air.FunctionID][]int
	// paramWrites holds, for each function, what it may write through
	// each of its parameters: see summarizeWrites.
	paramWrites map[air.FunctionID][]*fieldWrites
	// fibers holds, for each function a started fiber may run, where the
	// first such fiber starts: see fiberReach.
	fibers map[air.FunctionID]fiberStart
	// borrowsOf holds, for each function, the bindings that may hold a
	// borrow of a `mut` module binding: see fiberBorrows.
	borrowsOf map[air.FunctionID]map[air.LocalID]map[air.GlobalID]bool
}

func (a *analysis) moduleByID(id air.ModuleID) *air.Module {
	for i := range a.program.Modules {
		if a.program.Modules[i].ID == id {
			return &a.program.Modules[i]
		}
	}
	return nil
}

func (a *analysis) add(f Finding) {
	// The same file can be reached under different module paths.
	key := f
	key.Module = ""
	if a.seen[key] {
		return
	}
	a.seen[key] = true
	a.report.Findings = append(a.report.Findings, f)
}

// declarations reports types and module bindings that hold pointers.
func (a *analysis) declarations() {
	for i := range a.program.Types {
		info := &a.program.Types[i]
		// A generic instantiation repeats its definition's fields.
		if info.Generic != air.NoType {
			continue
		}
		module := a.typeModule[info.ID]
		if module == nil {
			module = a.modules[info.ModulePath]
		}
		if module == nil || !a.include(*module) {
			continue
		}
		switch info.Kind {
		case air.TypeStruct:
			for _, field := range info.Fields {
				if !a.types.holdsPointer(field.Type) {
					continue
				}
				a.add(Finding{
					Rule:    RuleStoredBorrow,
					Module:  module.Path,
					File:    a.sourceFile(module),
					Detail:  fmt.Sprintf("field %s.%s: %s", info.Name, field.Name, a.types.name(field.Type)),
					Foreign: a.types.pointsAtForeign(field.Type),
				})
			}
		case air.TypeUnion:
			if info.Name == "" {
				continue
			}
			for _, member := range info.Members {
				if !a.types.holdsPointer(member.Type) {
					continue
				}
				a.add(Finding{
					Rule:    RuleStoredBorrow,
					Module:  module.Path,
					File:    a.sourceFile(module),
					Detail:  fmt.Sprintf("union %s member %s", info.Name, a.types.name(member.Type)),
					Foreign: a.types.pointsAtForeign(member.Type),
				})
			}
		}
	}
	for i := range a.program.Globals {
		global := &a.program.Globals[i]
		module := a.moduleByID(global.Module)
		if module == nil || !a.include(*module) || !a.types.holdsPointer(global.Type) {
			continue
		}
		a.add(Finding{
			Rule:    RuleStoredBorrow,
			Module:  module.Path,
			File:    a.sourceFile(module),
			Line:    int(global.Pos.Line),
			Detail:  fmt.Sprintf("module binding %s: %s", global.Name, a.types.name(global.Type)),
			Foreign: a.types.pointsAtForeign(global.Type),
		})
	}
}

// walker applies the per-function rules to one function body.
type walker struct {
	a      *analysis
	fn     *air.Function
	module *air.Module
	flow   *fnFlow
	line   int

	// defs lists the values bound or assigned to each local.
	defs map[air.LocalID][]*air.Expr
	// lastUse is the last line the function itself reads or writes a local.
	lastUse map[air.LocalID]int
	// slotCaptures counts the closures that capture a local's slot.
	slotCaptures map[air.LocalID]int
	sites        []siteUse
	fibers       map[*air.Expr]bool
}

type siteUse struct {
	expr *air.Expr
	line int
}

func (a *analysis) function(fn *air.Function, module *air.Module) {
	w := &walker{
		a: a, fn: fn, module: module, flow: a.escapes.analyze(fn), line: int(fn.Pos.Line),
		defs: map[air.LocalID][]*air.Expr{}, lastUse: map[air.LocalID]int{},
		slotCaptures: map[air.LocalID]int{}, fibers: map[*air.Expr]bool{},
	}
	a.report.Stats.Functions++
	for _, param := range fn.Signature.Params {
		if a.types.isPointer(param.Type) {
			a.report.Stats.BorrowParams++
		}
	}
	w.collections()
	// The body's result is handed to the caller.
	w.block(&fn.Body, true)
	w.results()
	w.closures()
}

func (w *walker) finding(rule Rule, line int, detail string) Finding {
	return Finding{
		Rule: rule, Module: w.module.Path, File: w.a.sourceFile(w.module),
		Line: line, Function: w.fn.Name, Detail: detail,
	}
}

func (w *walker) isParam(local air.LocalID) bool {
	return local >= 0 && int(local) < len(w.fn.Signature.Params)
}

func (w *walker) localName(local air.LocalID) string {
	if local >= 0 && int(local) < len(w.fn.Locals) {
		return w.fn.Locals[local].Name
	}
	return "?"
}

// collections reports parameters, results, and locals that are collections
// of pointers.
func (w *walker) collections() {
	types := w.a.types
	line := int(w.fn.Pos.Line)
	if types.isCollectionOfPointers(w.fn.Signature.Return) {
		f := w.finding(RuleCollectionBorrow, line, "result: "+types.name(w.fn.Signature.Return))
		f.Foreign = types.pointsAtForeign(w.fn.Signature.Return)
		w.a.add(f)
	}
	for _, local := range w.fn.Locals {
		// Names the compiler invents for desugaring are not source bindings.
		if !w.sourceBinding(local.ID) || !types.isCollectionOfPointers(local.Type) {
			continue
		}
		f := w.finding(RuleCollectionBorrow, line, fmt.Sprintf("%s: %s", local.Name, types.name(local.Type)))
		f.Foreign = types.pointsAtForeign(local.Type)
		w.a.add(f)
	}
}

func (w *walker) block(b *air.Block, taken bool) {
	for i := range b.Stmts {
		st := &b.Stmts[i]
		if st.Pos.Line > 0 {
			w.line = int(st.Pos.Line)
		}
		switch st.Kind {
		case air.StmtLet, air.StmtAssign:
			w.defs[st.Local] = append(w.defs[st.Local], st.Value)
			if st.Kind == air.StmtAssign {
				w.lastUse[st.Local] = w.line
			}
			w.expr(st.Value, w.sourceBinding(st.Local))
		case air.StmtAssignGlobal, air.StmtSetField, air.StmtSetPointee:
			w.expr(st.Target, false)
			w.expr(st.Value, true)
		default:
			w.expr(st.Value, false)
			w.expr(st.Target, false)
		}
		w.expr(st.Expr, false)
		w.expr(st.Condition, false)
		w.block(&st.Body, false)
	}
	if b.Result != nil {
		if b.ResultPos.Line > 0 {
			w.line = int(b.ResultPos.Line)
		}
		w.expr(b.Result, taken)
	}
}

// sourceBinding reports whether a local is a binding the programmer wrote.
// Bindings the compiler invents, such as the list a `for` loop walks, read
// their value in place.
func (w *walker) sourceBinding(local air.LocalID) bool {
	return isSourceBinding(w.fn, local)
}

func isSourceBinding(fn *air.Function, local air.LocalID) bool {
	if local < 0 || int(local) >= len(fn.Locals) {
		return false
	}
	name := fn.Locals[local].Name
	return name != "" && !strings.ContainsAny(name, "$#.") && !strings.HasPrefix(name, "__")
}

// expr walks e. taken says the value of e is taken by value: bound, stored,
// or returned, as opposed to read in place or passed as an argument.
func (w *walker) expr(e *air.Expr, taken bool) {
	if e == nil {
		return
	}
	types := w.a.types
	inPlace := func(child *air.Expr) { w.expr(child, false) }

	switch e.Kind {
	case air.ExprLoadLocal:
		local, ok := localOf(e)
		if !ok {
			return
		}
		if w.line > w.lastUse[local] {
			w.lastUse[local] = w.line
		}
		if taken && w.isParam(local) && types.ownsStorage(e.Type) {
			w.a.add(w.finding(RuleParamConsumed, int(w.fn.Pos.Line),
				fmt.Sprintf("%s: %s", w.localName(local), types.name(e.Type))))
		}
		return
	case air.ExprLoadGlobal, air.ExprGetField, air.ExprTupleElem, air.ExprDeref:
		if taken {
			w.placeRead(e)
		}
	case air.ExprToAny, air.ExprInterfaceConversion:
		if info := types.info(e.Type); info == nil || info.Kind != air.TypeAny {
			break
		}
		operand := e.Target
		if operand == nil && len(e.Args) > 0 {
			operand = &e.Args[0]
		}
		if operand != nil && types.holdsPointer(operand.Type) {
			f := w.finding(RuleAnyBorrow, w.line, types.name(operand.Type)+" converted to Any")
			f.Foreign = types.pointsAtForeign(operand.Type)
			w.a.add(f)
		}
	case air.ExprMakeClosure:
		w.sites = append(w.sites, siteUse{expr: e, line: w.line})
		if payload, _ := e.Payload.(*air.CallExprPayload); payload != nil {
			child := w.a.functionByID(payload.Function)
			for i, local := range payload.CaptureLocals {
				if w.line > w.lastUse[local] {
					// Creating the closure is the capturing function's own use.
					w.lastUse[local] = w.line
				}
				if child != nil && i < len(child.Captures) && child.Captures[i].Mode == air.CaptureSlot {
					w.slotCaptures[local]++
				}
			}
		}
		return
	case air.ExprAsyncStart:
		w.a.report.Stats.Fibers++
		for i := range e.Args {
			if e.Args[i].Kind == air.ExprMakeClosure {
				w.fibers[&e.Args[i]] = true
			}
		}
	}

	switch {
	case wraps(e.Kind):
		pass := func(child *air.Expr) { w.expr(child, taken) }
		eachChild(e, pass, func(b *air.Block) { w.block(b, false) })
		return
	case stores(e.Kind):
		w.expr(e.Target, false)
		for i := range e.Args {
			w.expr(&e.Args[i], true)
		}
		switch p := e.Payload.(type) {
		case *air.AggregateExprPayload:
			if p != nil {
				for i := range p.Entries {
					w.expr(&p.Entries[i].Key, true)
					w.expr(&p.Entries[i].Value, true)
				}
				for i := range p.Fields {
					w.expr(&p.Fields[i].Value, true)
				}
			}
		case *air.ForeignExprPayload:
			if p != nil {
				for i := range p.Fields {
					w.expr(&p.Fields[i].Value, true)
				}
			}
		}
		return
	}
	if eachResult(e, func(b *air.Block) { w.block(b, taken) }, inPlace) {
		return
	}
	eachChild(e, inPlace, func(b *air.Block) { w.block(b, false) })
}

// placeRead reports a value read out of a binding's storage where the value
// is taken, when taking it would need a copy.
func (w *walker) placeRead(e *air.Expr) {
	types := w.a.types
	root := placeRoot(e)
	if root == nil || (root.Kind != air.ExprLoadLocal && root.Kind != air.ExprLoadGlobal) {
		// A value selected out of a temporary can be moved.
		return
	}
	switch {
	case types.isFunction(e.Type):
		if e.Kind != air.ExprDeref {
			w.a.add(w.finding(RuleClosureCopy, w.line, "function value read from "+w.describe(e)))
		}
	case types.ownsStorage(e.Type) && !types.isPointer(e.Type):
		rule := RuleCopyField
		if e.Kind == air.ExprDeref {
			rule = RuleCopyDeref
			if w.builder(e.Target) {
				// `let xs = &mut []` read back with `xs.*` becomes a plain
				// binding whose value is moved out.
				w.a.report.Stats.Builders++
				return
			}
		}
		w.a.add(w.finding(rule, w.line, fmt.Sprintf("%s: %s", w.describe(e), types.name(e.Type))))
	}
}

// builder reports whether e reads a local that the function bound once to a
// pointer to a value it created, the pattern used to build a list in place.
func (w *walker) builder(e *air.Expr) bool {
	local, ok := localOf(e)
	if !ok || w.isParam(local) || w.isCapture(local) || len(w.defs[local]) != 1 {
		return false
	}
	def := w.defs[local][0]
	if def == nil || def.Kind != air.ExprMutRef {
		return false
	}
	payload, _ := def.Payload.(*air.ReferenceExprPayload)
	return payload != nil && payload.Mode == air.FreshValue
}

// describe renders a place for a finding's detail.
func (w *walker) describe(e *air.Expr) string {
	return describePlace(w.a, w.fn, e)
}

// describePlace renders a place expression of fn as the program wrote it.
func describePlace(a *analysis, fn *air.Function, e *air.Expr) string {
	if e == nil {
		return "?"
	}
	switch e.Kind {
	case air.ExprLoadLocal:
		if local, ok := localOf(e); ok && local >= 0 && int(local) < len(fn.Locals) {
			return fn.Locals[local].Name
		}
	case air.ExprLoadGlobal:
		if p, _ := e.Payload.(*air.GlobalExprPayload); p != nil && p.Global >= 0 && int(p.Global) < len(a.program.Globals) {
			return a.program.Globals[p.Global].Name
		}
	case air.ExprDeref:
		return describePlace(a, fn, e.Target) + ".*"
	case air.ExprGetField:
		if e.Target != nil {
			info := a.types.info(e.Target.Type)
			if info != nil && info.Kind == air.TypeReference {
				info = a.types.info(info.Elem)
			}
			if p, _ := e.Payload.(*air.FieldExprPayload); p != nil && info != nil && p.Field >= 0 && p.Field < len(info.Fields) {
				return describePlace(a, fn, e.Target) + "." + info.Fields[p.Field].Name
			}
		}
		return describePlace(a, fn, e.Target) + ".<field>"
	case air.ExprTupleElem:
		return describePlace(a, fn, e.Target) + ".<element>"
	}
	return "<value>"
}

// traitMethod returns a trait's method by its position in the trait, or nil
// when either index is out of range.
func (a *analysis) traitMethod(trait air.TraitID, method int) *air.TraitMethod {
	if trait < 0 || int(trait) >= len(a.program.Traits) {
		return nil
	}
	methods := a.program.Traits[trait].Methods
	if method < 0 || method >= len(methods) {
		return nil
	}
	return &methods[method]
}

// functionID returns the ID of fn, one of the program's functions.
func (a *analysis) functionID(fn *air.Function) air.FunctionID {
	for i := range a.program.Functions {
		if &a.program.Functions[i] == fn {
			return air.FunctionID(i)
		}
	}
	return -1
}

func (a *analysis) functionByID(id air.FunctionID) *air.Function {
	if id < 0 || int(id) >= len(a.program.Functions) {
		return nil
	}
	return &a.program.Functions[id]
}

// returnSource classifies where a returned pointer comes from.
type returnSource uint8

const (
	returnsDerived returnSource = 1 << iota
	returnsFresh
	returnsLocal
	returnsOther
)

// results classifies the pointers a function returns.
func (w *walker) results() {
	types := w.a.types
	result := w.fn.Signature.Return
	if !types.holdsPointer(result) || types.isCollectionOfPointers(result) || w.fn.Body.Result == nil {
		return
	}
	sources := w.returned(w.fn.Body.Result, 0)
	line := int(w.fn.Pos.Line)
	if sources&returnsFresh != 0 {
		f := w.finding(RuleReturnFresh, line, "returns "+types.name(result)+" to a value it creates")
		f.Foreign = types.pointsAtForeign(result)
		w.a.add(f)
	}
	if sources&returnsLocal != 0 {
		w.a.add(w.finding(RuleReturnLocal, line, "returns the address of a local binding"))
	}
	if sources == returnsDerived {
		w.a.report.Stats.ReturnDerived++
	}
}

func (w *walker) returned(e *air.Expr, depth int) returnSource {
	if e == nil || depth > 8 {
		return returnsOther
	}
	var sources returnSource
	if eachResult(e, func(b *air.Block) {
		if b.Result != nil {
			sources |= w.returned(b.Result, depth+1)
		}
	}, func(*air.Expr) {}) {
		return sources
	}
	switch {
	case e.Kind == air.ExprMakeMaybeNone || e.Kind == air.ExprMakeResultErr || e.Kind == air.ExprPanic:
		return 0
	case wraps(e.Kind):
		eachChild(e, func(child *air.Expr) { sources |= w.returned(child, depth+1) }, func(*air.Block) {})
		return sources
	}
	switch e.Kind {
	case air.ExprMutRef:
		payload, _ := e.Payload.(*air.ReferenceExprPayload)
		if payload == nil {
			return returnsOther
		}
		switch payload.Mode {
		case air.FreshValue:
			return returnsFresh
		case air.ExistingReference:
			return w.returned(e.Target, depth+1)
		}
		return w.returnedPlace(e.Target, depth, true)
	case air.ExprLoadLocal:
		local, _ := localOf(e)
		if w.isParam(local) || w.isCapture(local) {
			return returnsDerived
		}
		defs := w.defs[local]
		if len(defs) != 1 {
			return returnsOther
		}
		return w.returned(defs[0], depth+1)
	case air.ExprGetField, air.ExprTupleElem:
		return w.returnedPlace(e, depth, false)
	}
	return returnsOther
}

// returnedPlace classifies a pointer to a place when addressOf is set, and a
// pointer read out of a place otherwise.
func (w *walker) returnedPlace(e *air.Expr, depth int, addressOf bool) returnSource {
	root := placeRoot(e)
	local, ok := localOf(root)
	if !ok {
		return returnsOther
	}
	if w.isParam(local) || w.isCapture(local) {
		return returnsDerived
	}
	if root.Type != air.NoType && w.a.types.isPointer(root.Type) {
		defs := w.defs[local]
		if len(defs) == 1 {
			return w.returned(defs[0], depth+1)
		}
		return returnsOther
	}
	if !addressOf {
		// A pointer stored in a local value came from wherever that value did.
		return returnsOther
	}
	return returnsLocal
}

func (w *walker) isCapture(local air.LocalID) bool {
	for _, capture := range w.fn.Captures {
		if capture.Local == local {
			return true
		}
	}
	return false
}

// closures reports what the function's closures capture, for those that
// outlive the call that creates them.
func (w *walker) closures() {
	types := w.a.types
	stats := &w.a.report.Stats
	for _, site := range w.sites {
		payload, _ := site.expr.Payload.(*air.CallExprPayload)
		if payload == nil {
			continue
		}
		child := w.a.functionByID(payload.Function)
		if child == nil {
			continue
		}
		fiber := w.fibers[site.expr]
		state := w.flow.siteState(site.expr)
		switch {
		case fiber:
		case state == stays:
			stats.ClosuresLocal++
			continue
		case state == assumed:
			stats.ClosuresAssumed++
		default:
			stats.ClosuresStored++
		}
		for i, capture := range child.Captures {
			if i >= len(payload.CaptureLocals) {
				break
			}
			local := payload.CaptureLocals[i]
			var f Finding
			switch {
			case capture.Mode == air.CaptureSlot:
				switch {
				case fiber:
					f = w.finding(RuleFiberSlot, site.line, "fiber captures `mut` binding "+capture.Name)
				case w.slotCaptures[local] > 1 || w.lastUse[local] > site.line:
					f = w.finding(RuleClosureSharedSlot, site.line, "closure shares `mut` binding "+capture.Name)
				default:
					stats.SlotsMoved++
					continue
				}
			case capture.Mode == air.CaptureReference || types.holdsPointer(capture.Type):
				rule := RuleClosureBorrow
				what := "closure"
				if fiber {
					rule, what = RuleFiberBorrow, "fiber"
				}
				f = w.finding(rule, site.line, fmt.Sprintf("%s captures %s: %s", what, capture.Name, types.name(capture.Type)))
				f.Foreign = types.pointsAtForeign(capture.Type)
			default:
				continue
			}
			f.Assumed = !fiber && state == assumed
			w.a.add(f)
		}
	}
}
