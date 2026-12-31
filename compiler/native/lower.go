package native

import (
	"fmt"
	"go/types"
	"sort"
	"strings"

	"github.com/akonwi/ard/compiler/air"
)

// Lower translates a checked AIR program into NIR.
func Lower(program *air.Program) (*Program, error) {
	return LowerWithDrops(program, nil)
}

// LowerWithDrops lowers a program that frees its values as drops says,
// instead of leaving them to the collector. A nil plan frees nothing.
func LowerWithDrops(program *air.Program, drops *DropPlan) (*Program, error) {
	return lowerProgram(program, drops, nil)
}

// lowerProgram lowers a program whose C imports are cimports.
func lowerProgram(program *air.Program, drops *DropPlan, cimports *CImports) (*Program, error) {
	if program == nil {
		return nil, fmt.Errorf("native: nil program")
	}
	if program.Entry == air.NoFunction {
		return nil, fmt.Errorf("native: program has no main function")
	}
	if err := refused(program); err != nil {
		return nil, err
	}
	l := newLowerer(program)
	l.drops = drops
	l.cimports = cimports
	l.out.UsesC = len(cimports.All()) > 0
	if err := l.lowerGlobals(); err != nil {
		return nil, err
	}
	entry, err := l.instanceFor(program.Entry, nil)
	if err != nil {
		return nil, err
	}
	l.out.Entry = entry.sym
	if err := l.lowerExports(); err != nil {
		return nil, err
	}
	if err := l.drain(); err != nil {
		return nil, err
	}
	if err := l.orderTypes(); err != nil {
		return nil, err
	}
	l.out.C = l.cUnitsOut()
	return l.out, nil
}

// refused names what a program asks for that this target does not do yet:
// the C types of ADR 0092 it does not hold yet (ADR 0136). Leaving one out
// without a word would build a program that is wrong.
func refused(program *air.Program) error {
	for i := range program.Types {
		if why := cTypeRefusal(&program.Types[i]); why != "" {
			return fmt.Errorf("native: %s", why)
		}
	}
	return nil
}

// LowerTests lowers a program that runs the given test functions in place
// of a main function. Each is a function of no parameters that returns
// `Void!Str`, which the checker holds every test function to.
func LowerTests(program *air.Program, tests []air.FunctionID, drops *DropPlan) (*Program, error) {
	return lowerTests(program, tests, drops, nil)
}

func lowerTests(program *air.Program, tests []air.FunctionID, drops *DropPlan, cimports *CImports) (*Program, error) {
	if program == nil {
		return nil, fmt.Errorf("native: nil program")
	}
	if err := refused(program); err != nil {
		return nil, err
	}
	l := newLowerer(program)
	l.drops = drops
	l.cimports = cimports
	l.out.UsesC = len(cimports.All()) > 0
	if err := l.lowerGlobals(); err != nil {
		return nil, err
	}
	l.out.Tests = []string{}
	for _, id := range tests {
		test, err := l.instanceFor(id, nil)
		if err != nil {
			return nil, err
		}
		result, err := l.nt(test.fn.Signature.Return)
		if err != nil {
			return nil, err
		}
		if l.out.TestResult != nil && l.out.TestResult != result {
			return nil, fmt.Errorf("native: test %s does not return what the other tests return", test.fn.Name)
		}
		l.out.TestResult = result
		l.out.Tests = append(l.out.Tests, test.sym)
	}
	if err := l.lowerExports(); err != nil {
		return nil, err
	}
	if err := l.drain(); err != nil {
		return nil, err
	}
	if err := l.orderTypes(); err != nil {
		return nil, err
	}
	l.out.C = l.cUnitsOut()
	return l.out, nil
}

type lowerer struct {
	air *air.Program
	tt  *typeTable
	out *Program

	// cimports are the program's C imports, and cUnits and cFuncs the C
	// files and functions its calls into them need (lower_c.go).
	cimports *CImports
	cUnits   map[string]*CUnit
	cFuncs   map[string]string
	// cStructs are the C structs the program holds, by their Go structs
	// (lower_cstruct.go); nil while one is being laid out.
	cStructs map[*types.Named]*cStruct

	i8, i16, i32, i64 *Type
	u8, u16, u32, u64 *Type
	f32, f64, ptr     *Type
	strT, listT       *Type
	closureT, traitT  *Type
	anyT              *Type
	selectArmT        *Type
	embedFST          *Type
	embedDirentT      *Type
	// blobs and embedSets name the embedded files and sets the program
	// uses, which are the ones made part of it.
	blobs     map[air.EmbeddedBlobID]string
	embedSets map[air.EmbeddedSetID]string

	named map[air.TypeID]*Type
	// shells are the named types being laid out, each with its name and no
	// fields yet. What a boxed Maybe keeps refers to one before it is
	// complete.
	shells       map[air.TypeID]*Type
	maybeTs      map[*Type]*Type
	boxedMaybeTs map[air.TypeID]*Type
	// boxed remembers, by its element, whether a Maybe is boxed.
	boxed    map[air.TypeID]bool
	resultTs map[[2]*Type]*Type
	tupleTs  map[string]*Type
	arrayTs  map[arrayKey]*Type

	instances map[string]*instance
	queue     []*instance

	globalsT   *Type
	eqByType   map[air.TypeID]string
	hashByType map[air.TypeID]string
	copyByType map[air.TypeID]string
	dropByType map[air.TypeID]string
	// envDropByFn names the function that frees a closure's environment.
	envDropByFn map[*instance]string
	// adapterByType names the code that adapts one function type to another;
	// see lower_adapt.go.
	adapterByType map[adapter]string
	adapterEnvT   *Type
	adapterDrop   string
	// drops is set for a program that frees its values; see lower_drop.go.
	drops      *DropPlan
	showByType map[air.TypeID]string
	vtables    map[table]string
	refThunks  map[string]string
	sortThunks map[air.TypeID]string
	symbols    map[string]int
	strErrorVT string
	// described names the table describing a type to dynamically typed
	// values; see describe.
	described   map[description]string
	dropNothing string
	boxDrops    map[air.TypeID]string
}

type arrayKey struct {
	elem *Type
	len  int
}

// instance is one function to emit: an AIR function under a binding of its
// type parameters.
type instance struct {
	fn  *air.Function
	env *typeEnv
	sym string
	// envT is the closure environment layout, built on first use.
	envT *Type
}

func newLowerer(program *air.Program) *lowerer {
	l := &lowerer{
		air:           program,
		tt:            newTypeTable(program),
		out:           &Program{},
		i8:            &Type{Kind: KindI8},
		i16:           &Type{Kind: KindI16},
		i32:           &Type{Kind: KindI32},
		i64:           &Type{Kind: KindI64},
		u8:            &Type{Kind: KindU8},
		u16:           &Type{Kind: KindU16},
		u32:           &Type{Kind: KindU32},
		u64:           &Type{Kind: KindU64},
		f32:           &Type{Kind: KindF32},
		f64:           &Type{Kind: KindF64},
		ptr:           &Type{Kind: KindPtr},
		named:         map[air.TypeID]*Type{},
		shells:        map[air.TypeID]*Type{},
		maybeTs:       map[*Type]*Type{},
		boxedMaybeTs:  map[air.TypeID]*Type{},
		boxed:         map[air.TypeID]bool{},
		resultTs:      map[[2]*Type]*Type{},
		tupleTs:       map[string]*Type{},
		arrayTs:       map[arrayKey]*Type{},
		instances:     map[string]*instance{},
		eqByType:      map[air.TypeID]string{},
		hashByType:    map[air.TypeID]string{},
		copyByType:    map[air.TypeID]string{},
		dropByType:    map[air.TypeID]string{},
		envDropByFn:   map[*instance]string{},
		adapterByType: map[adapter]string{},
		showByType:    map[air.TypeID]string{},
		vtables:       map[table]string{},
		described:     map[description]string{},
		boxDrops:      map[air.TypeID]string{},
		refThunks:     map[string]string{},
		sortThunks:    map[air.TypeID]string{},
		symbols:       map[string]int{},
		blobs:         map[air.EmbeddedBlobID]string{},
		embedSets:     map[air.EmbeddedSetID]string{},
		cUnits:        map[string]*CUnit{},
		cFuncs:        map[string]string{},
		cStructs:      map[*types.Named]*cStruct{},
	}
	l.strT = &Type{Kind: KindStruct, Name: "ard_str", Runtime: true, Fields: []Field{{"ptr", l.ptr}, {"len", l.i64}}}
	l.listT = &Type{Kind: KindStruct, Name: "ard_list", Runtime: true, Fields: []Field{{"ptr", l.ptr}, {"len", l.i64}, {"cap", l.i64}}}
	l.closureT = l.declare(&Type{Kind: KindStruct, Name: "ard_closure", Fields: []Field{{"fn", l.ptr}, {"env", l.ptr}}})
	l.traitT = l.declare(&Type{Kind: KindStruct, Name: "ard_trait", Fields: []Field{{"data", l.ptr}, {"vtable", l.ptr}}})
	l.anyT = l.declare(&Type{Kind: KindStruct, Name: "ard_any", Fields: []Field{{"type", l.ptr}, {"data", l.ptr}}})
	l.embedDirentT = &Type{Kind: KindStruct, Name: "ard_embed_dirent", Runtime: true, Fields: []Field{{"name", l.strT}, {"is_dir", l.u8}}}
	l.embedFST = &Type{Kind: KindStruct, Name: "ard_embed_fs", Runtime: true, Fields: []Field{{"entries", l.ptr}, {"count", l.i64}, {"dir", l.strT}}}
	l.selectArmT = &Type{Kind: KindStruct, Name: "ard_select_arm", Runtime: true, Fields: []Field{{"chan", l.ptr}, {"value", l.ptr}, {"kind", l.u8}, {"ok", l.u8}}}
	l.out.Externs = l.runtimeExterns()
	return l
}

func (l *lowerer) declare(t *Type) *Type {
	l.out.Types = append(l.out.Types, t)
	return t
}

// symbol returns a unique C-safe identifier built from parts.
func (l *lowerer) symbol(prefix string, parts ...string) string {
	var sb strings.Builder
	sb.WriteString(prefix)
	for _, part := range parts {
		if part == "" {
			continue
		}
		sb.WriteByte('_')
		for _, r := range part {
			switch {
			case r >= 'a' && r <= 'z', r >= 'A' && r <= 'Z', r >= '0' && r <= '9':
				sb.WriteRune(r)
			default:
				sb.WriteByte('_')
			}
		}
	}
	name := sb.String()
	l.symbols[name]++
	if n := l.symbols[name]; n > 1 {
		return fmt.Sprintf("%s_%d", name, n)
	}
	return name
}

// nt maps a concrete AIR type to its NIR representation.
func (l *lowerer) nt(id air.TypeID) (*Type, error) {
	info, err := l.tt.info(id)
	if err != nil {
		return nil, err
	}
	switch info.Kind {
	case air.TypeVoid:
		// Void is a real one-byte unit value so that it can be a list
		// element, a Result payload, or a generic argument like any other
		// type.
		return l.u8, nil
	case air.TypeInt, air.TypeEnum:
		return l.i64, nil
	case air.TypeFloat64:
		return l.f64, nil
	case air.TypeBool, air.TypeByte:
		return l.u8, nil
	case air.TypeRune:
		return l.i32, nil
	case air.TypeScalar:
		return l.scalarType(info.Name)
	case air.TypeStr:
		return l.strT, nil
	case air.TypeList, air.TypeSlice:
		return l.listT, nil
	case air.TypeMap, air.TypeChannel, air.TypeReceiver, air.TypeSender:
		return l.ptr, nil
	case air.TypeReference:
		if elem, err := l.tt.info(info.Elem); err == nil && elem.Kind == air.TypeTraitObject {
			// A reference to a trait value is the trait value itself, holding
			// the concrete pointer (ADR 0061).
			return l.traitT, nil
		}
		return l.ptr, nil
	case air.TypeFunction:
		return l.closureT, nil
	case air.TypeTraitObject:
		return l.traitT, nil
	case air.TypeAny:
		return l.anyT, nil
	case air.TypeMaybe:
		if l.boxedMaybe(info.Elem) {
			return l.boxedMaybeType(info.Elem)
		}
		elem, err := l.nt(info.Elem)
		if err != nil {
			return nil, err
		}
		return l.maybeType(elem), nil
	case air.TypeResult:
		value, err := l.nt(info.Value)
		if err != nil {
			return nil, err
		}
		errT, err := l.nt(info.Error)
		if err != nil {
			return nil, err
		}
		return l.resultType(value, errT), nil
	case air.TypeTuple:
		elems := make([]*Type, len(info.Elems))
		for i, elem := range info.Elems {
			if elems[i], err = l.nt(elem); err != nil {
				return nil, err
			}
		}
		return l.tupleType(elems), nil
	case air.TypeFixedArray:
		elem, err := l.nt(info.Elem)
		if err != nil {
			return nil, err
		}
		return l.arrayType(elem, info.Length), nil
	case air.TypeStruct:
		return l.structType(id, info)
	case air.TypeUnion:
		return l.unionType(id, info)
	case air.TypeParam:
		return nil, fmt.Errorf("native: unbound type parameter %s", info.Name)
	case air.TypeForeignType:
		if isCStruct(info) {
			s, err := l.cStructOf(info)
			if err != nil {
				return nil, err
			}
			return s.t, nil
		}
		return nil, fmt.Errorf("native: Go type %s.%s is not available on the native target", info.ForeignNamespace, info.ForeignSymbol)
	case air.TypeEmbeddedFS:
		return l.embedFST, nil
	default:
		return nil, fmt.Errorf("native: unsupported type %s", info.Name)
	}
}

func (l *lowerer) scalarType(name string) (*Type, error) {
	switch name {
	case "Int8":
		return l.i8, nil
	case "Int16":
		return l.i16, nil
	case "Int32":
		return l.i32, nil
	case "Int64":
		return l.i64, nil
	case "Uint8":
		return l.u8, nil
	case "Uint16":
		return l.u16, nil
	case "Uint32":
		return l.u32, nil
	case "Uint", "Uint64", "Uintptr":
		return l.u64, nil
	case "Float32":
		return l.f32, nil
	}
	return nil, fmt.Errorf("native: unsupported scalar type %s", name)
}

func (l *lowerer) maybeType(elem *Type) *Type {
	if t, ok := l.maybeTs[elem]; ok {
		return t
	}
	t := l.declare(&Type{Kind: KindStruct, Name: l.symbol("ard_maybe", elem.String()), Fields: []Field{{"some", l.u8}, {"value", elem}}})
	l.maybeTs[elem] = t
	return t
}

// boxedMaybe reports whether the Maybe of an element holds its value behind
// a pointer. It does when the element contains that Maybe by value, as
// `struct Node { next: Node? }` does: held in place, the type would have no
// size. The checker lets a type contain itself only through a Maybe or
// through what is a pointer already (a list, a map, a reference, a trait
// value or a function), so boxing these Maybes gives every type a size.
func (l *lowerer) boxedMaybe(elem air.TypeID) bool {
	if boxed, ok := l.boxed[elem]; ok {
		return boxed
	}
	boxed := air.MaybeHoldsItself(func(id air.TypeID) *air.TypeInfo {
		info, err := l.tt.info(id)
		if err != nil {
			return nil
		}
		return info
	}, elem)
	l.boxed[elem] = boxed
	return boxed
}

// boxedMaybeType is the Maybe of an element that contains it: whether there
// is a value, and the address of the value.
func (l *lowerer) boxedMaybeType(elem air.TypeID) (*Type, error) {
	if t, ok := l.boxedMaybeTs[elem]; ok {
		return t, nil
	}
	info, err := l.tt.info(elem)
	if err != nil {
		return nil, err
	}
	// The Maybe is known before its element is laid out, because laying
	// the element out comes back to it.
	t := &Type{
		Kind:   KindStruct,
		Name:   l.symbol("ard_maybe_box", info.Name),
		Fields: []Field{{"some", l.u8}, {"value", l.ptr}},
	}
	l.boxedMaybeTs[elem] = t
	if t.Box, err = l.nt(elem); err != nil {
		return nil, err
	}
	return l.declare(t), nil
}

// orderTypes puts each of the program's types after the types it holds in
// place, the order C needs them declared in. A type being laid out is
// referred to before it is complete by whatever is kept behind one of its
// boxed Maybes, so the order the types were made in is not that order. A
// type that holds itself in place has no size; the checker refuses one, and
// this reports any that reaches here.
func (l *lowerer) orderTypes() error {
	const (
		visiting = 1
		done     = 2
	)
	state := make(map[*Type]int, len(l.out.Types))
	ordered := make([]*Type, 0, len(l.out.Types))
	var visit func(t *Type) error
	visit = func(t *Type) error {
		if t == nil || !t.IsAggregate() || state[t] == done {
			return nil
		}
		if state[t] == visiting {
			return fmt.Errorf("native: %s contains itself by value; a type may contain itself only through a nullable, a list, a map, a reference, a trait or a function", t.Name)
		}
		state[t] = visiting
		if err := visit(t.Elem); err != nil {
			return err
		}
		for _, field := range t.Fields {
			if err := visit(field.Type); err != nil {
				return err
			}
		}
		state[t] = done
		ordered = append(ordered, t)
		return nil
	}
	declared := make(map[*Type]bool, len(l.out.Types))
	for _, t := range l.out.Types {
		declared[t] = true
	}
	for _, t := range l.out.Types {
		if err := visit(t); err != nil {
			return err
		}
	}
	// Only what the program declared is declared: a type of the runtime's
	// that one of them holds is in the runtime's header.
	l.out.Types = l.out.Types[:0]
	for _, t := range ordered {
		if declared[t] {
			l.out.Types = append(l.out.Types, t)
		}
	}
	return nil
}

const (
	maybeSome  = 0
	maybeValue = 1

	resultOk    = 0
	resultValue = 1
	resultError = 2

	unionTag     = 0
	unionPayload = 1

	closureFn  = 0
	closureEnv = 1

	traitData   = 0
	traitVtable = 1

	strPtr = 0
	strLen = 1

	listPtr = 0
	listLen = 1
	listCap = 2
)

func (l *lowerer) resultType(value, errT *Type) *Type {
	key := [2]*Type{value, errT}
	if t, ok := l.resultTs[key]; ok {
		return t
	}
	t := l.declare(&Type{Kind: KindStruct, Name: l.symbol("ard_result", value.String(), errT.String()), Fields: []Field{{"ok", l.u8}, {"value", value}, {"error", errT}}})
	l.resultTs[key] = t
	return t
}

func (l *lowerer) tupleType(elems []*Type) *Type {
	var key strings.Builder
	fields := make([]Field, len(elems))
	for i, elem := range elems {
		fmt.Fprintf(&key, "%p,", elem)
		fields[i] = Field{Name: fmt.Sprintf("e%d", i), Type: elem}
	}
	if t, ok := l.tupleTs[key.String()]; ok {
		return t
	}
	t := l.declare(&Type{Kind: KindStruct, Name: l.symbol("ard_tuple"), Fields: fields})
	l.tupleTs[key.String()] = t
	return t
}

func (l *lowerer) structType(id air.TypeID, info *air.TypeInfo) (*Type, error) {
	if t, ok := l.named[id]; ok {
		return t, nil
	}
	if shell, ok := l.shells[id]; ok {
		return shell, nil
	}
	t := &Type{Kind: KindStruct, Name: l.symbol("ard_s", info.Name)}
	l.shells[id] = t
	defer delete(l.shells, id)
	fields := make([]Field, len(info.Fields))
	for i, field := range info.Fields {
		ft, err := l.nt(field.Type)
		if err != nil {
			return nil, fmt.Errorf("%s.%s: %w", info.Name, field.Name, err)
		}
		fields[i] = Field{Name: fmt.Sprintf("f%d_%s", i, cIdent(field.Name)), Type: ft}
	}
	if len(fields) == 0 {
		fields = []Field{{Name: "empty", Type: l.u8}}
	}
	t.Fields = fields
	l.declare(t)
	l.named[id] = t
	return t, nil
}

func (l *lowerer) unionType(id air.TypeID, info *air.TypeInfo) (*Type, error) {
	if t, ok := l.named[id]; ok {
		return t, nil
	}
	if shell, ok := l.shells[id]; ok {
		return shell, nil
	}
	t := &Type{Kind: KindStruct, Name: l.symbol("ard_u", info.Name)}
	l.shells[id] = t
	defer delete(l.shells, id)
	members := make([]Field, len(info.Members))
	for i, member := range info.Members {
		mt, err := l.nt(member.Type)
		if err != nil {
			return nil, fmt.Errorf("%s: %w", info.Name, err)
		}
		members[i] = Field{Name: fmt.Sprintf("m%d", i), Type: mt}
	}
	payload := l.declare(&Type{Kind: KindUnion, Name: l.symbol("ard_up", info.Name), Fields: members})
	t.Fields = []Field{{"tag", l.u32}, {"payload", payload}}
	l.declare(t)
	l.named[id] = t
	return t, nil
}

func cIdent(name string) string {
	var sb strings.Builder
	for _, r := range name {
		switch {
		case r >= 'a' && r <= 'z', r >= 'A' && r <= 'Z', r >= '0' && r <= '9', r == '_':
			sb.WriteRune(r)
		default:
			sb.WriteByte('_')
		}
	}
	return sb.String()
}

// takesEnv reports whether a function is called through the closure ABI,
// with its environment pointer as the first argument.
func takesEnv(fn *air.Function) bool {
	return fn.Kind == air.FunctionClosure || fn.Kind == air.FunctionNested || len(fn.Captures) > 0
}

// instanceFor returns the instance of a function under concrete type
// arguments, queueing it for lowering the first time it is requested.
func (l *lowerer) instanceFor(id air.FunctionID, typeArgs []air.TypeID) (*instance, error) {
	if id < 0 || int(id) >= len(l.air.Functions) {
		return nil, fmt.Errorf("native: invalid function ID %d", id)
	}
	fn := &l.air.Functions[id]
	var env *typeEnv
	if len(fn.TypeParams) > 0 {
		if len(typeArgs) != len(fn.TypeParams) {
			return nil, fmt.Errorf("native: generic function %s needs %d type arguments, got %d", fn.Name, len(fn.TypeParams), len(typeArgs))
		}
		env = &typeEnv{owner: fn.TypeParamOwner, args: append([]air.TypeID(nil), typeArgs...)}
	}
	key := fmt.Sprintf("%d|%s", id, env.key())
	if inst, ok := l.instances[key]; ok {
		return inst, nil
	}
	module := ""
	if int(fn.Module) >= 0 && int(fn.Module) < len(l.air.Modules) {
		module = l.air.Modules[fn.Module].Path
	}
	inst := &instance{fn: fn, env: env, sym: l.symbol("ard_f", module, fn.Name)}
	l.instances[key] = inst
	l.queue = append(l.queue, inst)
	return inst, nil
}

func (l *lowerer) drain() error {
	for len(l.queue) > 0 {
		inst := l.queue[0]
		l.queue = l.queue[1:]
		if err := l.lowerInstance(inst); err != nil {
			return fmt.Errorf("fn %s: %w", inst.fn.Name, err)
		}
	}
	return nil
}

// signature builds the NIR signature of an instance.
func (l *lowerer) signature(inst *instance) (Sig, error) {
	var sig Sig
	if takesEnv(inst.fn) {
		sig.Params = append(sig.Params, l.ptr)
	}
	for _, param := range inst.fn.Signature.Params {
		id, err := l.tt.subst(param.Type, inst.env)
		if err != nil {
			return sig, err
		}
		t, err := l.nt(id)
		if err != nil {
			return sig, fmt.Errorf("parameter %s: %w", param.Name, err)
		}
		sig.Params = append(sig.Params, t)
	}
	id, err := l.tt.subst(inst.fn.Signature.Return, inst.env)
	if err != nil {
		return sig, err
	}
	if sig.Ret, err = l.nt(id); err != nil {
		return sig, fmt.Errorf("return type: %w", err)
	}
	return sig, nil
}

func (l *lowerer) lowerGlobals() error {
	fields := make([]Field, len(l.air.Globals))
	for i, global := range l.air.Globals {
		t, err := l.nt(global.Type)
		if err != nil {
			return fmt.Errorf("global %s: %w", global.Name, err)
		}
		fields[i] = Field{Name: fmt.Sprintf("g%d_%s", i, cIdent(global.Name)), Type: t}
	}
	if len(fields) == 0 {
		fields = []Field{{Name: "empty", Type: l.u8}}
	}
	l.globalsT = l.declare(&Type{Kind: KindStruct, Name: "ard_globals", Fields: fields})
	l.out.Globals = append(l.out.Globals, Global{Name: "ard_g", Type: l.globalsT})
	l.out.RootsGlobal = "ard_g"

	// Each binding is set by a function of its own, called in order. One
	// function for all of them grows with the program, and a C compiler
	// takes far longer over one large function than over many small ones.
	// The #init functions are called in among them (ADR 0093).
	init := &Func{Name: "ard_init_globals", Comment: "module-level bindings and #init functions"}
	l.out.Funcs = append(l.out.Funcs, init)
	l.out.Init = init.Name
	all := newFnCtx(l, &instance{fn: &air.Function{}}, init)
	for _, step := range l.initOrder() {
		if step.init != air.NoFunction {
			inst, err := l.instanceFor(step.init, nil)
			if err != nil {
				return err
			}
			all.call(inst.sym, nil)
			continue
		}
		i := int(step.global)
		global := &l.air.Globals[i]
		one := &Func{Name: fmt.Sprintf("ard_init_g%d_%s", i, cIdent(global.Name)), Comment: "module-level binding " + global.Name}
		if int(global.Module) >= 0 && int(global.Module) < len(l.air.Modules) {
			one.SourceFile = l.air.Modules[global.Module].SourceFile
		}
		l.out.Funcs = append(l.out.Funcs, one)
		if err := l.lowerInitializer(one, air.GlobalID(i)); err != nil {
			return fmt.Errorf("global %s: %w", global.Name, err)
		}
		all.call(one.Name, nil)
	}
	return nil
}

// lowerInitializer makes one, which sets a module-level binding to the
// value of its initializer. In a program that frees its values the
// initializer is the function the ownership check made of it, which
// returns the value: what it makes along the way and does not return is
// freed as a function's is, as it returns.
func (l *lowerer) lowerInitializer(one *Func, id air.GlobalID) error {
	global := &l.air.Globals[id]
	fn := &air.Function{
		ID:     air.NoFunction,
		Module: global.Module,
		Name:   "init " + global.Name,
		Locals: global.Initializer.Locals,
		Body:   air.Block{Result: &global.Initializer.Value},
	}
	planned := false
	if l.drops != nil {
		if made := l.drops.Globals[id]; made != nil {
			fn, planned = made, true
		}
	}
	c := newFnCtx(l, &instance{fn: fn}, one)
	if planned {
		c.drops = l.drops.Functions[fn]
	}
	if err := c.declareLocals(); err != nil {
		return err
	}
	c.clearOwners()
	value, _, err := c.block(&fn.Body)
	if err != nil {
		return err
	}
	for e := range c.inFlight {
		return fmt.Errorf("native: the operands of an expression of kind %d were held and never taken", e.Kind)
	}
	c.store(c.globalAddr(id), value)
	return c.leave(NoTemp)
}

// initStep is one thing done before main: a module-level binding set, or,
// when init is a function, an #init function called.
type initStep struct {
	global air.GlobalID
	init   air.FunctionID
}

// initOrder lists what is done before main, a module at a time as Go
// initializes a package at a time (ADR 0093): a module's bindings, then
// its #init functions in the order they are declared, and only then the
// next module's. A module comes after the modules it imports; of those
// whose imports are all done, the one whose path sorts first comes next,
// as Go takes the package whose import path sorts first.
//
// Each binding is set after every binding its value is worked out from,
// whether that is read where the value is written or by a function called
// from there, in any module, and otherwise after those written above it.
// What a function may read is taken from what it names, so a function
// reached only through a trait or a value is not followed. The order of
// the modules covers what that leaves.
func (l *lowerer) initOrder() []initStep {
	order := make([]initStep, 0, len(l.air.Globals))
	placed := make([]bool, len(l.air.Globals))
	followed := make([]bool, len(l.air.Functions))
	var place func(id air.GlobalID)
	var read func(e *air.Expr)
	read = func(e *air.Expr) {
		switch p := e.Payload.(type) {
		case *air.GlobalExprPayload:
			if p != nil {
				place(p.Global)
			}
		case *air.CallExprPayload:
			if p == nil || p.Function < 0 || int(p.Function) >= len(followed) || followed[p.Function] {
				return
			}
			followed[p.Function] = true
			walkBlock(&l.air.Functions[p.Function].Body, func(*air.Stmt) {}, read)
		}
	}
	place = func(id air.GlobalID) {
		// Marked before its value is read, so that a binding read by a
		// function its own value calls is not gone round for good.
		if id < 0 || int(id) >= len(placed) || placed[id] {
			return
		}
		placed[id] = true
		walkExpr(&l.air.Globals[id].Initializer.Value, func(*air.Stmt) {}, read)
		order = append(order, initStep{global: id, init: air.NoFunction})
	}
	inits := make([][]air.FunctionID, len(l.air.Modules))
	for i := range l.air.Functions {
		fn := &l.air.Functions[i]
		if fn.Init && int(fn.Module) >= 0 && int(fn.Module) < len(inits) {
			// Functions are numbered in the order they are declared.
			inits[fn.Module] = append(inits[fn.Module], fn.ID)
		}
	}
	for _, id := range l.modulesInInitOrder() {
		for _, global := range l.air.Modules[id].Globals {
			place(global)
		}
		for _, fn := range inits[id] {
			order = append(order, initStep{global: -1, init: fn})
		}
	}
	// One that no module lists is still set.
	for i := range l.air.Globals {
		place(air.GlobalID(i))
	}
	return order
}

// modulesInInitOrder lists the modules each after those it imports, and
// otherwise by path, as Go orders the initialization of its packages: of
// the modules not yet listed whose imports all are, the one whose path
// sorts first comes next.
func (l *lowerer) modulesInInitOrder() []air.ModuleID {
	modules := l.air.Modules
	byPath := make([]air.ModuleID, len(modules))
	for i := range modules {
		byPath[i] = air.ModuleID(i)
	}
	sort.SliceStable(byPath, func(i, j int) bool {
		return modules[byPath[i]].Path < modules[byPath[j]].Path
	})
	listed := make([]bool, len(modules))
	ready := func(id air.ModuleID) bool {
		for _, imported := range modules[id].Imports {
			if int(imported) >= 0 && int(imported) < len(listed) && imported != id && !listed[imported] {
				return false
			}
		}
		return true
	}
	order := make([]air.ModuleID, 0, len(modules))
	for len(order) < len(modules) {
		next := air.ModuleID(-1)
		for _, id := range byPath {
			if !listed[id] && ready(id) {
				next = id
				break
			}
		}
		if next < 0 {
			// Modules that import one another, which the checker does not
			// let through, are taken by path.
			for _, id := range byPath {
				if !listed[id] {
					next = id
					break
				}
			}
		}
		listed[next] = true
		order = append(order, next)
	}
	return order
}

func (l *lowerer) lowerInstance(inst *instance) error {
	sig, err := l.signature(inst)
	if err != nil {
		return err
	}
	f := &Func{Name: inst.sym, Sig: sig, Comment: inst.fn.Name, GivesWay: true}
	if int(inst.fn.Module) >= 0 && int(inst.fn.Module) < len(l.air.Modules) {
		f.SourceFile = l.air.Modules[inst.fn.Module].SourceFile
	}
	l.out.Funcs = append(l.out.Funcs, f)
	c := newFnCtx(l, inst, f)
	for _, t := range sig.Params {
		f.Params = append(f.Params, c.temp(t))
	}
	c.drops = l.dropsFor(inst)
	if err := c.declareLocals(); err != nil {
		return err
	}
	c.clearOwners()
	if err := c.bindParams(); err != nil {
		return err
	}
	c.line = inst.fn.Pos.Line
	result, has, err := c.block(&inst.fn.Body)
	if err != nil {
		return err
	}
	for e := range c.inFlight {
		// Every expression that operands are held for is made through
		// expr, which lets them go; one that is not would free them twice.
		return fmt.Errorf("native: %s: the operands of an expression of kind %d were held and never taken", inst.fn.Name, e.Kind)
	}
	if has && c.typeOf(result) == sig.Ret {
		return c.leave(result)
	}
	return c.leave(c.zero(sig.Ret))
}
