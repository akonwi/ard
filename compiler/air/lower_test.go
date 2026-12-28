package air

import (
	"os"
	"os/exec"
	"path/filepath"
	"runtime/debug"
	"strings"
	"testing"

	"github.com/akonwi/ard/compiler/checker"
	"github.com/akonwi/ard/compiler/parse"
)

type orderingTestModule struct {
	path string
}

func (m orderingTestModule) Path() string                       { return m.path }
func (m orderingTestModule) Get(string) checker.Symbol          { return checker.Symbol{} }
func (m orderingTestModule) Program() *checker.Program          { return nil }
func (m orderingTestModule) Symbols() map[string]checker.Symbol { return nil }

func TestSortedModulesUsesCanonicalPathOrder(t *testing.T) {
	modules := map[string]checker.Module{
		"middle": orderingTestModule{path: "demo/middle"},
		"last":   orderingTestModule{path: "demo/z_last"},
		"first":  orderingTestModule{path: "demo/a_first"},
	}

	ordered := sortedModules(modules)
	got := make([]string, len(ordered))
	for i, module := range ordered {
		got[i] = module.Path()
	}
	want := []string{"demo/a_first", "demo/middle", "demo/z_last"}
	if strings.Join(got, ",") != strings.Join(want, ",") {
		t.Fatalf("sorted modules = %v, want %v", got, want)
	}
}

func TestFunctionLowererRejectsUnresolvedExecutableType(t *testing.T) {
	tests := []struct {
		name      string
		typeValue checker.Type
	}{
		{name: "direct", typeValue: &checker.TypeVar{}},
		{name: "nested Maybe", typeValue: checker.MakeMaybe(&checker.TypeVar{})},
		{name: "function parameter", typeValue: &checker.FunctionDef{Parameters: []checker.Parameter{{Type: &checker.TypeVar{}}}, ReturnType: checker.Void}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			lowerer := newLowerer(LowerOptions{}, 1)
			function := &functionLowerer{l: lowerer, typeVars: map[string]TypeID{}}
			if _, err := function.internType(tt.typeValue); err == nil || !strings.Contains(err.Error(), "unresolved generic type variable") {
				t.Fatalf("internType error = %v, want unresolved executable type rejection", err)
			}
		})
	}
}

func TestLowerNonReturningExpressionsUseConcreteContextTypes(t *testing.T) {
	lowerSource(t, `
		let global_value = panic("stop")
		fn choose(a: $T, b: $T) $T { a }
		fn generic_evidence() Int { choose(panic("stop"), 1) }
		fn equality() Bool { panic("stop") == 1 }
		fn not_value() Bool { not panic("stop") }
		fn both_bool_operands() Bool { panic("left") and panic("right") }
		fn conditional() Int { if panic("stop") { 1 } else { 2 } }
		fn local() { let value = panic("stop") }
		fn list() { let values = [panic("stop")] }
		fn map() { let values = ["key": panic("value")] }
		fn maybe() Bool { Maybe::new(panic("stop")).is_none() }
		fn result_ok() Bool { Result::ok(panic("stop")).is_ok() }
		fn result_err() Bool { Result::err(panic("stop")).is_err() }
		fn wrapped_result() Bool { { Result::ok(panic("stop")) }.is_ok() }
		fn wrapped_err_expect() Int { { Result::err("stop") }.expect("failed") }
		fn result_or() Int { Result::err("failed").or(1) }
		fn maybe_or() Int { Maybe::new().or(1) }
		fn maybe_expect() Int { Maybe::new().expect("failed") }
		fn result_match() Int {
			match Result::ok(panic("stop")) {
				ok => 1,
				err => 0,
			}
		}
		fn result_branches(flag: Bool) {
			match flag {
				true => Result::ok(panic("left")),
				false => Result::ok(panic("right")),
			}
		}
		fn wrapped_result_branches(flag: Bool) Bool {
			{ match flag {
				true => Result::ok(panic("left")),
				false => Result::ok(panic("right")),
			} }.is_ok()
		}
		fn complementary_result_branches(flag: Bool) {
			if flag { Result::ok(1) } else { Result::err("failed") }
		}
		fn wrapped_complementary_result_branches(flag: Bool) Bool {
			{ if flag { Result::ok(1) } else { Result::err("failed") } }.is_ok()
		}
		fn non_result_branches(flag: Bool) {
			if flag { Result::ok(1).is_ok() } else { false }
			if flag { Result::err("failed").or(1) } else { 2 }
		}
		fn inferred_never_results(flag: Bool) {
			let value = Result::ok(panic("stop"))
			let values = [Result::ok(panic("stop"))]
			let branched = match flag {
				true => Result::ok(panic("left")),
				false => Result::ok(panic("right")),
			}
		}
		fn mixed_discarded_branches(flag: Bool) {
			if flag { Result::ok(1) } else { 42 }
		}
		fn nested_result_arguments() Bool {
			let present = Maybe::new(Result::ok(panic("inner"))).is_some()
			present and Result::err("outer").or(Result::ok(panic("inner"))).is_ok()
		}
		struct NeverBox { value: $T }
		fn nested_result_boundaries() {
			let box = NeverBox{value: Result::ok(panic("stop"))}
			let make = fn() { Result::ok(panic("stop")) }
		}
	`)
}

func TestLowererCachesUnresolvedTypeVarQueries(t *testing.T) {
	lowerer := newLowerer(LowerOptions{}, 1)
	unresolved := checker.MakeMaybe(&checker.TypeVar{})
	concrete := checker.MakeMaybe(checker.Int)

	for range 2 {
		if !lowerer.typeHasUnresolvedTypeVar(unresolved) {
			t.Fatal("unresolved Maybe type reported as concrete")
		}
		if lowerer.typeHasUnresolvedTypeVar(concrete) {
			t.Fatal("concrete Maybe type reported as unresolved")
		}
	}

	if got, want := len(lowerer.unresolvedTypeVarByType), 2; got != want {
		t.Fatalf("cached unresolved-type queries = %d, want %d", got, want)
	}
}

func TestSortedMethodDefinitionsUsesCanonicalKeyOrder(t *testing.T) {
	first := &checker.FunctionDef{Name: "first"}
	middle := &checker.FunctionDef{Name: "middle"}
	last := &checker.FunctionDef{Name: "last"}
	methods := map[string]*checker.FunctionDef{
		"z_last":  last,
		"middle":  middle,
		"a_first": first,
	}

	ordered := sortedMethodDefinitions(methods)
	got := make([]string, len(ordered))
	for i, method := range ordered {
		got[i] = method.Name
	}
	want := []string{"first", "middle", "last"}
	if strings.Join(got, ",") != strings.Join(want, ",") {
		t.Fatalf("sorted methods = %v, want %v", got, want)
	}
}

func TestLowerFunctionParameterWithIndirectMutuallyRecursiveStructs(t *testing.T) {
	const helperEnv = "ARD_TEST_AIR_RECURSIVE_TYPE_BINDING"
	const input = `
		struct Child {
			node: Node,
		}

		struct Node {
			children: [Child],
		}

		fn visit(node: Node) Int {
			node.children.size()
		}

		fn main() {
			visit(Node{children: []})
		}
	`

	if os.Getenv(helperEnv) == "1" {
		debug.SetMaxStack(1 << 20)
		lowerSource(t, input)
		assertRecursiveGenericTypeVarBinding(t)
		return
	}

	executable, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	cmd := exec.Command(executable, "-test.run=^TestLowerFunctionParameterWithIndirectMutuallyRecursiveStructs$")
	cmd.Env = append(os.Environ(), helperEnv+"=1")
	output, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("AIR lowering failed for finite recursive structs: %v\n%s", err, output)
	}
}

func assertRecursiveGenericTypeVarBinding(t *testing.T) {
	t.Helper()
	module := checkedModuleWithPath(t, "test", `
		struct Node<$T> {
			value: $T,
			children: [Node<$T>],
		}
	`)
	node, ok := module.Get("Node").Type.(*checker.StructDef)
	if !ok {
		t.Fatalf("Node definition = %#v", module.Get("Node").Type)
	}
	children, ok := node.Fields["children"].(*checker.List)
	if !ok {
		t.Fatalf("Node.children = %#v", node.Fields["children"])
	}
	recursiveNode, ok := children.Of().(*checker.StructDef)
	if !ok {
		t.Fatalf("Node.children element = %#v", children.Of())
	}
	// Generic applications normally borrow their canonical definition's fields.
	// Materialize them here to exercise binding through a recursive generic graph.
	recursiveNode.Fields = node.Fields

	lowerer := &lowerer{program: Program{Types: []TypeInfo{
		{ID: 1, Kind: TypeInt, Name: "Int"},
		{ID: 2, Kind: TypeStruct, Name: "Node<Int>", Fields: []FieldInfo{
			{Name: "value", Type: 1},
			{Name: "children", Type: 3},
		}},
		{ID: 3, Kind: TypeList, Name: "[Node<Int>]", Elem: 2},
	}}}
	function := &functionLowerer{l: lowerer, typeVars: map[string]TypeID{}}
	function.bindTypeVars(node, 2)
	if got := function.typeVars["T"]; got != 1 {
		t.Fatalf("$T bound to %d, want Int type 1", got)
	}
}

func TestVariadicCallableTypeSurvivesAIRInterning(t *testing.T) {
	program := lowerSource(t, `
		struct Callables {
			fixed: fn(Str) Str,
			variadic: fn(...Str) Str,
		}
	`)

	var fixed, variadic TypeID
	for _, typ := range program.Types {
		if typ.Kind != TypeFunction || len(typ.Params) != 1 || typeKind(t, program, typ.Params[0]) != TypeStr {
			continue
		}
		if typ.Variadic {
			variadic = typ.ID
		} else {
			fixed = typ.ID
		}
	}
	if fixed == NoType || variadic == NoType {
		t.Fatalf("fixed=%d variadic=%d, want distinct function types in %#v", fixed, variadic, program.Types)
	}
	if fixed == variadic {
		t.Fatalf("fixed and variadic callable types share AIR id %d", fixed)
	}
}

func TestVariadicSpreadSurvivesAIRLowering(t *testing.T) {
	root := t.TempDir()
	if err := os.WriteFile(filepath.Join(root, "ard.toml"), []byte("name = \"spread\"\nard = \">= 0.1.0\"\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(root, "go.mod"), []byte("module spread\n\ngo 1.27\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	program := lowerProjectSource(t, root, `use go:os/exec
fn main() {
  let args = ["a", "b"]
  let command = exec::Command("echo", args...)
}`)
	mainFn := findFunction(t, program, "main")
	for _, stmt := range mainFn.Body.Stmts {
		if stmt.Value == nil || stmt.Value.Kind != ExprForeignCall {
			continue
		}
		call := stmt.Value
		spread := call.ForeignPayload().Spread
		if spread == nil {
			t.Fatal("foreign call lost tail spread metadata")
		}
		if typeKind(t, program, spread.Element) != TypeStr {
			t.Fatalf("spread element kind = %v, want Str", typeKind(t, program, spread.Element))
		}
		callable := program.Types[spread.Callable-1]
		if callable.Kind != TypeFunction || !callable.Variadic || len(callable.Params) != 2 {
			t.Fatalf("spread callable = %#v, want two-parameter variadic function", callable)
		}
		if len(call.Args) != 2 || typeKind(t, program, call.Args[1].Type) != TypeList {
			t.Fatalf("spread args = %#v, want fixed arg and list", call.Args)
		}
		return
	}
	t.Fatal("main body missing spread foreign call")
}

func TestLowerTinyProgram(t *testing.T) {
	program := lowerSource(t, `
		fn add(a: Int, b: Int) Int {
			a + b
		}

		fn main() Int {
			add(1, 2)
		}
	`)

	add := findFunction(t, program, "add")
	if got := len(add.Signature.Params); got != 2 {
		t.Fatalf("add param count = %d, want 2", got)
	}
	if kind := typeKind(t, program, add.Signature.Return); kind != TypeInt {
		t.Fatalf("add return kind = %v, want TypeInt", kind)
	}
	if add.Body.Result == nil || add.Body.Result.Kind != ExprIntAdd {
		t.Fatalf("add result = %#v, want ExprIntAdd", add.Body.Result)
	}
	addPayload := add.Body.Result.BinaryPayload()
	if addPayload.Left.Kind != ExprLoadLocal || addPayload.Left.LocalPayload().Local != 0 {
		t.Fatalf("add left = %#v, want local 0", addPayload.Left)
	}
	if addPayload.Right.Kind != ExprLoadLocal || addPayload.Right.LocalPayload().Local != 1 {
		t.Fatalf("add right = %#v, want local 1", addPayload.Right)
	}

	entry := entryFunction(t, program)
	if entry.Body.Result == nil || entry.Body.Result.Kind != ExprCall {
		t.Fatalf("main result = %#v, want ExprCall", entry.Body.Result)
	}
	if entry.Body.Result.CallPayload().Function != add.ID {
		t.Fatalf("main calls function %d, want add %d", entry.Body.Result.CallPayload().Function, add.ID)
	}
	if got := len(entry.Body.Result.Args); got != 2 {
		t.Fatalf("main call arg count = %d, want 2", got)
	}
}

// entryFunction returns the program's `main`, its only entry point.
func entryFunction(t *testing.T, program *Program) Function {
	t.Helper()
	if program.Entry == NoFunction {
		t.Fatal("entry = NoFunction, want main function")
	}
	return program.Functions[program.Entry]
}
func TestLowerNestedBlockShadowDoesNotLeakInnerLocal(t *testing.T) {
	program := lowerSource(t, `
		fn f(n: Int) Int {
			let x = n
			let r = match n > 0 {
				true => {
					let x = n * 2
					x
				},
				false => 0,
			}
			x + r
		}

		fn main() {
			f(5)
		}
	`)
	f := findFunction(t, program, "f")
	// The outer x is the first local named "x"; an inner x is declared inside the
	// match arm. The body result `x + r` must reference the OUTER x, proving the
	// inner binding did not leak out of its block scope.
	var outerX LocalID = -1
	for _, loc := range f.Locals {
		if loc.Name == "x" {
			outerX = loc.ID
			break
		}
	}
	if outerX < 0 {
		t.Fatalf("no local named x in %#v", f.Locals)
	}
	res := f.Body.Result
	if res == nil || res.Kind != ExprIntAdd {
		t.Fatalf("f result = %#v, want ExprIntAdd", res)
	}
	left := res.BinaryPayload().Left
	if left == nil || left.Kind != ExprLoadLocal {
		t.Fatalf("f result left = %#v, want ExprLoadLocal", left)
	}
	if left.LocalPayload().Local != outerX {
		t.Fatalf("f result references local %d, want outer x local %d (inner binding leaked)", left.LocalPayload().Local, outerX)
	}
}
func TestLowerTransitiveStructMethodCanReadOwnerModuleGlobal(t *testing.T) {
	tempDir := t.TempDir()
	if err := os.WriteFile(filepath.Join(tempDir, "ard.toml"), []byte("name = \"test_project\"\nard = \">= 0.1.0\""), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(tempDir, "c.ard"), []byte(`
		let SECRET = "ok"

		struct C {}

		impl C {
			fn greet() Str {
				SECRET
			}
		}
	`), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(tempDir, "b.ard"), []byte(`
		use test_project/c

		type C = c::C
	`), 0o644); err != nil {
		t.Fatal(err)
	}

	program := lowerProjectSource(t, tempDir, `
		use test_project/b

		fn use_c(value: b::C) Str {
			value.greet()
		}
	`)
	greet := findFunction(t, program, "C.greet")
	if greet.Body.Result == nil || greet.Body.Result.Kind != ExprLoadGlobal {
		t.Fatalf("greet result = %#v, want ExprLoadGlobal", greet.Body.Result)
	}
}
func TestLowerDiscardingFunctionCoercion(t *testing.T) {
	program := lowerSource(t, `
		fn produce(value: Int) Int { value + 1 }
		fn main() {
			let callback: fn(Int) = produce
			callback(1)
		}
	`)

	mainFn := findFunction(t, program, "main")
	if len(mainFn.Body.Stmts) == 0 || mainFn.Body.Stmts[0].Value == nil {
		t.Fatalf("main body = %#v, want coerced callback binding", mainFn.Body)
	}
	coercion := mainFn.Body.Stmts[0].Value
	if coercion.Kind != ExprDiscardingFunctionCoercion {
		t.Fatalf("binding kind = %v, want ExprDiscardingFunctionCoercion", coercion.Kind)
	}
	if coercion.Target == nil || coercion.Target.Kind != ExprFunctionRef {
		t.Fatalf("coercion target = %#v, want function reference", coercion.Target)
	}
	got := testTypeInfo(t, program, coercion.Type)
	if got.Kind != TypeFunction || testTypeInfo(t, program, got.Return).Kind != TypeVoid {
		t.Fatalf("coercion type = %#v, want Void-returning function", got)
	}
}

func TestLowerFunctionCanReadModuleLevelLet(t *testing.T) {
	program := lowerSource(t, `
		let refresh_event = "inbox.refresh"

		fn event_name() Str {
			refresh_event
		}
	`)

	if len(program.Globals) != 1 {
		t.Fatalf("global count = %d, want 1", len(program.Globals))
	}
	if program.Globals[0].Name != "refresh_event" {
		t.Fatalf("global name = %q, want refresh_event", program.Globals[0].Name)
	}
	eventName := findFunction(t, program, "event_name")
	if eventName.Body.Result == nil || eventName.Body.Result.Kind != ExprLoadGlobal {
		t.Fatalf("event_name result = %#v, want ExprLoadGlobal", eventName.Body.Result)
	}
	if eventName.Body.Result.GlobalPayload().Global != program.Globals[0].ID {
		t.Fatalf("event_name loads global %d, want %d", eventName.Body.Result.GlobalPayload().Global, program.Globals[0].ID)
	}
}
func TestLowerModuleLevelNumberIsItsValue(t *testing.T) {
	program := lowerSource(t, `
		let mask = 4294967295
		let half = 0.5
		let on = true
		let small: Byte = 7
		mut count = 3

		fn masked(x: Int) Int {
			x & mask
		}
		fn scaled(x: Float64) Float64 {
			x * half
		}
		fn flag() Bool {
			on
		}
		fn byte() Byte {
			small
		}
		fn counted() Int {
			count
		}
	`)
	for _, tt := range []struct {
		fn   string
		kind ExprKind
	}{
		{"masked", ExprConstInt},
		{"scaled", ExprConstFloat},
		{"flag", ExprConstBool},
		{"byte", ExprConstInt},
	} {
		result := findFunction(t, program, tt.fn).Body.Result
		if result == nil {
			t.Fatalf("%s has no result", tt.fn)
		}
		if result.Kind == ExprLoadGlobal {
			t.Fatalf("%s loads its global, want its value", tt.fn)
		}
		var found *Expr
		walk := []*Expr{result}
		for len(walk) > 0 {
			e := walk[0]
			walk = walk[1:]
			if e.Kind == ExprLoadGlobal {
				t.Fatalf("%s loads a global, want its value", tt.fn)
			}
			if e.Kind == tt.kind {
				found = e
			}
			if p, ok := e.Payload.(*BinaryExprPayload); ok {
				walk = append(walk, p.Left, p.Right)
			}
		}
		if found == nil {
			t.Fatalf("%s result = %#v, want a constant of kind %v", tt.fn, result, tt.kind)
		}
	}
	if got := testTypeInfo(t, program, findFunction(t, program, "byte").Body.Result.Type).Kind; got != TypeByte {
		t.Fatalf("byte's constant is %v, want Byte", got)
	}
	// A mut binding can change, so it is read where it is held.
	if result := findFunction(t, program, "counted").Body.Result; result == nil || result.Kind != ExprLoadGlobal {
		t.Fatalf("counted result = %#v, want ExprLoadGlobal", result)
	}
}

func TestLowerMutableModuleGlobalAssignment(t *testing.T) {
	program := lowerSource(t, `
		mut counter = 0

		fn bump() {
			counter = counter + 1
		}
	`)

	if len(program.Globals) != 1 {
		t.Fatalf("global count = %d, want 1", len(program.Globals))
	}
	global := program.Globals[0]
	if global.Name != "counter" || !global.Mutable || !global.Private {
		t.Fatalf("global = %#v, want mutable private counter", global)
	}
	bump := findFunction(t, program, "bump")
	if len(bump.Body.Stmts) != 1 {
		t.Fatalf("bump stmt count = %d, want 1", len(bump.Body.Stmts))
	}
	assign := bump.Body.Stmts[0]
	if assign.Kind != StmtAssignGlobal {
		t.Fatalf("bump stmt kind = %d, want StmtAssignGlobal", assign.Kind)
	}
	if assign.Global != global.ID {
		t.Fatalf("assignment targets global %d, want %d", assign.Global, global.ID)
	}
	if assign.Value == nil || assign.Value.Kind != ExprIntAdd {
		t.Fatalf("assignment value = %#v, want ExprIntAdd", assign.Value)
	}
}

func TestLowerOmitsTestsByDefault(t *testing.T) {
	result := parse.Parse([]byte(`
		fn main() Int { 1 }
		test fn check() Void!Str { Result::ok(()) }
	`), "test.ard")
	if len(result.Errors) > 0 {
		t.Fatalf("parse error: %s", result.Errors[0].Message)
	}
	c := checker.New("test.ard", result.Program, nil)
	c.Check()
	if c.HasErrors() {
		t.Fatalf("checker diagnostics: %v", c.Diagnostics())
	}

	production, err := Lower(c.Module())
	if err != nil {
		t.Fatalf("lower production: %v", err)
	}
	if len(production.Tests) != 0 {
		t.Fatalf("production tests = %#v, want none", production.Tests)
	}
	for _, fn := range production.Functions {
		if fn.IsTest || fn.Name == "check" {
			t.Fatalf("production function includes test: %#v", fn)
		}
	}

	withTests, err := LowerWithTests(c.Module())
	if err != nil {
		t.Fatalf("lower with tests: %v", err)
	}
	if len(withTests.Tests) != 1 || withTests.Tests[0].Name != "check" {
		t.Fatalf("withTests tests = %#v, want check", withTests.Tests)
	}
}
func TestLowerModulesWithTestsIncludesEachRootModuleTest(t *testing.T) {
	left := checkedModuleWithPath(t, "demo/left", `
		test fn same() Void!Str { Result::ok(()) }
	`)
	right := checkedModuleWithPath(t, "demo/right", `
		test fn same() Void!Str { Result::ok(()) }
	`)

	program, err := LowerModulesWithTests([]checker.Module{left, right})
	if err != nil {
		t.Fatalf("lower modules with tests: %v", err)
	}

	seen := map[string]bool{}
	for _, test := range program.Tests {
		fn := program.Functions[test.Function]
		module := program.Modules[fn.Module]
		seen[module.Path+"::"+test.Name] = true
	}
	for _, want := range []string{"demo/left::same", "demo/right::same"} {
		if !seen[want] {
			t.Fatalf("lowered tests missing %s: %#v", want, seen)
		}
	}
}
func TestLowerMainEntrypoint(t *testing.T) {
	program := lowerSource(t, `
		fn main() Int {
			42
		}
	`)

	if program.Entry == NoFunction {
		t.Fatal("entry = NoFunction, want main function")
	}
	entry := program.Functions[program.Entry]
	if entry.Name != "main" {
		t.Fatalf("entry name = %q, want main", entry.Name)
	}
}
func TestLowerStructLayoutAndFieldAccess(t *testing.T) {
	program := lowerSource(t, `
		struct User {
			name: Str,
			age: Int,
		}

		fn next_age(user: User) Int {
			user.age + 1
		}
	`)

	userType := findType(t, program, "User")
	if userType.Kind != TypeStruct {
		t.Fatalf("User kind = %v, want TypeStruct", userType.Kind)
	}
	if len(userType.Fields) != 2 {
		t.Fatalf("User field count = %d, want 2", len(userType.Fields))
	}
	if userType.Fields[0].Name != "age" || userType.Fields[0].Index != 0 {
		t.Fatalf("first field = %#v, want age at index 0", userType.Fields[0])
	}

	nextAge := findFunction(t, program, "next_age")
	if nextAge.Body.Result == nil || nextAge.Body.Result.Kind != ExprIntAdd {
		t.Fatalf("next_age result = %#v, want ExprIntAdd", nextAge.Body.Result)
	}
	field := nextAge.Body.Result.BinaryPayload().Left
	if field.Kind != ExprGetField {
		t.Fatalf("next_age left = %#v, want ExprGetField", field)
	}
	if field.FieldPayload().Field != 0 {
		t.Fatalf("field index = %d, want age index 0", field.FieldPayload().Field)
	}
}
func TestLowerIfExpression(t *testing.T) {
	program := lowerSource(t, `
		fn choose(flag: Bool) Int {
			if flag {
				1
			} else {
				2
			}
		}
	`)

	choose := findFunction(t, program, "choose")
	if choose.Body.Result == nil || choose.Body.Result.Kind != ExprIf {
		t.Fatalf("choose result = %#v, want ExprIf", choose.Body.Result)
	}
	ifPayload := choose.Body.Result.IfPayload()
	if ifPayload.Condition == nil || ifPayload.Condition.Kind != ExprLoadLocal {
		t.Fatalf("condition = %#v, want local load", ifPayload.Condition)
	}
	if ifPayload.Then.Result == nil || ifPayload.Then.Result.TextPayload().Value != "1" {
		t.Fatalf("then block = %#v, want 1", ifPayload.Then.Result)
	}
	if ifPayload.Else.Result == nil || ifPayload.Else.Result.TextPayload().Value != "2" {
		t.Fatalf("else block = %#v, want 2", ifPayload.Else.Result)
	}
}
func TestLowerBoolMatch(t *testing.T) {
	program := lowerSource(t, `
		fn choose(flag: Bool) Int {
			match flag {
				true => 1,
				false => 2,
			}
		}
	`)

	choose := findFunction(t, program, "choose")
	if choose.Body.Result == nil || choose.Body.Result.Kind != ExprMatch {
		t.Fatalf("choose result = %#v, want ExprMatch", choose.Body.Result)
	}
	if len(choose.Body.Result.Args) != 1 || choose.Body.Result.Args[0].Kind != ExprLoadLocal {
		t.Fatalf("subject = %#v, want local load", choose.Body.Result.Args)
	}
	payload := choose.Body.Result.MatchPayload()
	tree := payload.Tree
	if tree.Kind != DecisionSwitch || len(tree.Cases) != 2 || tree.Fallback != nil {
		t.Fatalf("tree = %#v, want a switch on true and false", tree)
	}
	for i, want := range []bool{true, false} {
		c := tree.Cases[i]
		if c.Test.Kind != MatchTestBool || c.Test.Bool != want || c.Then.Kind != DecisionRun || c.Then.Arm != i {
			t.Fatalf("case %d = %#v, want %t running arm %d", i, c, want, i)
		}
	}
	if payload.Arms[0].Body.Result == nil || payload.Arms[0].Body.Result.TextPayload().Value != "1" {
		t.Fatalf("true arm = %#v, want 1", payload.Arms[0].Body.Result)
	}
	if payload.Arms[1].Body.Result == nil || payload.Arms[1].Body.Result.TextPayload().Value != "2" {
		t.Fatalf("false arm = %#v, want 2", payload.Arms[1].Body.Result)
	}
}
func TestLowerEmptyTemplateStringCarriesPayload(t *testing.T) {
	expr, err := (&functionLowerer{}).lowerTemplateStr(1, &checker.TemplateStr{})
	if err != nil {
		t.Fatal(err)
	}
	payload := expr.TextPayload()
	if expr.Kind != ExprConstStr || payload == nil || payload.Value != "" {
		t.Fatalf("empty template = %#v, want empty string payload", expr)
	}
}

func TestLowerRawStrings(t *testing.T) {
	literalProgram := lowerSource(t, "fn main() Str {\n`\n  first\n  second\n  `\n}")
	literal := entryFunction(t, literalProgram).Body.Result
	if literal == nil || literal.Kind != ExprConstStr || literal.TextPayload().Value != "first\nsecond" {
		t.Fatalf("raw literal = %#v, want exact ExprConstStr", literal)
	}

	templateProgram := lowerSource(t, "let name = \"Ada\"\nfn main() Str {\n`Hello, {name}`\n}")
	template := entryFunction(t, templateProgram).Body.Result
	if template == nil || template.Kind != ExprStrConcat {
		t.Fatalf("raw interpolation = %#v, want ExprStrConcat", template)
	}
}

func TestLowerTemplateString(t *testing.T) {
	program := lowerSource(t, `
		let name = "Ada"
		let age = 42

		fn main() Str {
			"{name} is {age}"
		}
	`)

	entry := entryFunction(t, program)
	if entry.Body.Result == nil || entry.Body.Result.Kind != ExprStrConcat {
		t.Fatalf("main result = %#v, want ExprStrConcat", entry.Body.Result)
	}
	if !containsExprKind(entry.Body.Result, ExprToStr) {
		t.Fatalf("main result = %#v, want ExprToStr inside concat tree", entry.Body.Result)
	}
}

func TestLowerSizedScalarToStr(t *testing.T) {
	scalars := []string{
		"Int8", "Int16", "Int32", "Int64",
		"Uint", "Uint8", "Uint16", "Uint32", "Uint64", "Uintptr",
		"Float32",
	}
	var source strings.Builder
	for _, scalar := range scalars {
		name := "render_" + strings.ToLower(scalar)
		source.WriteString("fn " + name + "(value: " + scalar + ") Str {\n  value.to_str()\n}\n")
	}

	program := lowerSource(t, source.String())
	for _, scalar := range scalars {
		name := "render_" + strings.ToLower(scalar)
		render := findFunction(t, program, name)
		if render.Body.Result == nil || render.Body.Result.Kind != ExprToStr {
			t.Fatalf("%s result = %#v, want ExprToStr", name, render.Body.Result)
		}
	}
}

func TestLowerSizedScalarToStrObservesMutableReference(t *testing.T) {
	program := lowerSource(t, `
		fn render(value: &mut Int64) Str {
			value.to_str()
		}
	`)

	render := findFunction(t, program, "render")
	result := render.Body.Result
	if result == nil || result.Kind != ExprToStr || result.Target == nil {
		t.Fatalf("render result = %#v, want ExprToStr with target", result)
	}
	if result.Target.Kind != ExprDeref || !result.Target.ReferencePayload().Observational {
		t.Fatalf("to_str target = %#v, want observational ExprDeref", result.Target)
	}
}

func TestLowerWhileLoop(t *testing.T) {
	program := lowerSource(t, `
		mut count = 0

		fn main() Int {
			while count < 3 {
				count = count + 1
			}
			count
		}
	`)

	// Module-level `mut count` is an AIR global, so main holds only the loop.
	entry := entryFunction(t, program)
	if len(entry.Body.Stmts) != 1 {
		t.Fatalf("main stmt count = %d, want while only", len(entry.Body.Stmts))
	}
	if len(program.Globals) != 1 || program.Globals[0].Name != "count" {
		t.Fatalf("globals = %#v, want mut count", program.Globals)
	}
	loop := entry.Body.Stmts[0]
	if loop.Kind != StmtWhile {
		t.Fatalf("first stmt = %#v, want StmtWhile", loop)
	}
	if loop.Condition == nil || loop.Condition.Kind != ExprLt {
		t.Fatalf("while condition = %#v, want ExprLt", loop.Condition)
	}
	if len(loop.Body.Stmts) != 1 || loop.Body.Stmts[0].Kind != StmtAssignGlobal {
		t.Fatalf("while body = %#v, want global assignment", loop.Body)
	}
}
func TestLowerEnums(t *testing.T) {
	program := lowerSource(t, `
		enum Direction {
			Up, Down, Left, Right
		}

		fn right() Direction {
			Direction::Right
		}

		fn name(direction: Direction) Str {
			match direction {
				Direction::Up => "North",
				Direction::Down => "South",
				Direction::Left => "West",
				Direction::Right => "East",
			}
		}
	`)

	directionType := findType(t, program, "Direction")
	if directionType.Kind != TypeEnum {
		t.Fatalf("Direction kind = %v, want TypeEnum", directionType.Kind)
	}
	if len(directionType.Variants) != 4 {
		t.Fatalf("Direction variant count = %d, want 4", len(directionType.Variants))
	}

	right := findFunction(t, program, "right")
	if right.Body.Result == nil || right.Body.Result.Kind != ExprEnumVariant {
		t.Fatalf("right result = %#v, want ExprEnumVariant", right.Body.Result)
	}
	if right.Body.Result.EnumPayload().Variant != 3 || right.Body.Result.EnumPayload().Discriminant != 3 {
		t.Fatalf("right variant = %#v, want index/discriminant 3", right.Body.Result)
	}

	name := findFunction(t, program, "name")
	if name.Body.Result == nil || name.Body.Result.Kind != ExprMatch {
		t.Fatalf("name result = %#v, want ExprMatch", name.Body.Result)
	}
	matchPayload := name.Body.Result.MatchPayload()
	if len(matchPayload.Arms) != 4 {
		t.Fatalf("enum arm count = %d, want 4", len(matchPayload.Arms))
	}
	tree := matchPayload.Tree
	if tree.Kind != DecisionSwitch || len(tree.Cases) != 4 || tree.Fallback != nil {
		t.Fatalf("enum tree = %#v, want a switch with one case per variant", tree)
	}
	if tree.Cases[3].Test.Kind != MatchTestEnum || tree.Cases[3].Test.Discriminant != 3 {
		t.Fatalf("right case = %#v, want discriminant 3", tree.Cases[3].Test)
	}
}

func TestLowerMaybeOfVoidResultUsesCanonicalTypeIdentity(t *testing.T) {
	tests := []struct {
		name   string
		source string
	}{
		{
			name: "Void success",
			source: `
				fn main() {
					let value: Void!Error = Result::ok(())
					let wrapped: (Void!Error)? = Maybe::new<Void!Error>(value)
				}
			`,
		},
		{
			name: "Void error",
			source: `
				fn main() {
					let value: Int!Void = Result::err(())
					let wrapped: (Int!Void)? = Maybe::new<Int!Void>(value)
				}
			`,
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			program := lowerSource(t, tt.source)
			main := findFunction(t, program, "main")
			constructor := main.Body.Stmts[1].Value
			maybeType := testTypeInfo(t, program, constructor.Type)
			if got, want := constructor.Target.Type, maybeType.Elem; got != want {
				t.Fatalf("Maybe payload type = %d, want canonical element type %d", got, want)
			}
			resultInfo := testTypeInfo(t, program, maybeType.Elem)
			matching := 0
			for _, info := range program.Types {
				if info.Kind == TypeResult && info.Value == resultInfo.Value && info.Error == resultInfo.Error {
					matching++
				}
			}
			if matching != 1 {
				t.Fatalf("canonical Result shape occurs %d times, want exactly once", matching)
			}
		})
	}
}

func TestStructuralTypeInterningIsOriginIndependent(t *testing.T) {
	types := []struct {
		name      string
		checker   checker.Type
		synthetic func(*lowerer) TypeInfo
	}{
		{name: "list", checker: checker.MakeList(checker.Int), synthetic: func(l *lowerer) TypeInfo {
			return TypeInfo{Kind: TypeList, Elem: l.mustIntern(checker.Int)}
		}},
		{name: "slice", checker: checker.MakeSlice(checker.Int), synthetic: func(l *lowerer) TypeInfo {
			return TypeInfo{Kind: TypeSlice, Elem: l.mustIntern(checker.Int)}
		}},
		{name: "fixed array", checker: checker.MakeFixedArray(checker.Int, 3), synthetic: func(l *lowerer) TypeInfo {
			return TypeInfo{Kind: TypeFixedArray, Elem: l.mustIntern(checker.Int), Length: 3}
		}},
		{name: "map", checker: checker.MakeMap(checker.Str, checker.Int), synthetic: func(l *lowerer) TypeInfo {
			return TypeInfo{Kind: TypeMap, Key: l.mustIntern(checker.Str), Value: l.mustIntern(checker.Int)}
		}},
		{name: "maybe", checker: checker.MakeMaybe(checker.Int), synthetic: func(l *lowerer) TypeInfo {
			return TypeInfo{Kind: TypeMaybe, Elem: l.mustIntern(checker.Int)}
		}},
		{name: "result", checker: checker.MakeResult(checker.Void, checker.BuiltinError), synthetic: func(l *lowerer) TypeInfo {
			return TypeInfo{Kind: TypeResult, Value: l.mustIntern(checker.Void), Error: l.mustIntern(checker.BuiltinError)}
		}},
		{name: "channel", checker: checker.MakeChan(checker.Int), synthetic: func(l *lowerer) TypeInfo {
			return TypeInfo{Kind: TypeChannel, Elem: l.mustIntern(checker.Int)}
		}},
		{name: "receiver", checker: checker.MakeReceiver(checker.Int), synthetic: func(l *lowerer) TypeInfo {
			return TypeInfo{Kind: TypeReceiver, Elem: l.mustIntern(checker.Int)}
		}},
		{name: "sender", checker: checker.MakeSender(checker.Int), synthetic: func(l *lowerer) TypeInfo {
			return TypeInfo{Kind: TypeSender, Elem: l.mustIntern(checker.Int)}
		}},
		{name: "reference", checker: checker.MakeMutableRef(checker.Int), synthetic: func(l *lowerer) TypeInfo {
			return TypeInfo{Kind: TypeReference, Elem: l.mustIntern(checker.Int)}
		}},
		{name: "function", checker: &checker.FunctionDef{Parameters: []checker.Parameter{{Type: checker.Int}}, ReturnType: checker.Str}, synthetic: func(l *lowerer) TypeInfo {
			return TypeInfo{Kind: TypeFunction, Params: []TypeID{l.mustIntern(checker.Int)}, Return: l.mustIntern(checker.Str)}
		}},
		{name: "tuple", checker: checker.MakeTuple([]checker.Type{checker.Int, checker.Str}), synthetic: func(l *lowerer) TypeInfo {
			return TypeInfo{Kind: TypeTuple, Elems: []TypeID{l.mustIntern(checker.Int), l.mustIntern(checker.Str)}}
		}},
	}
	for _, typ := range types {
		for _, checkerFirst := range []bool{true, false} {
			order := "synthetic first"
			if checkerFirst {
				order = "checker first"
			}
			t.Run(typ.name+"/"+order, func(t *testing.T) {
				lowerer := newLowerer(LowerOptions{}, 1)
				info := typ.synthetic(lowerer)
				checkerIntern := func() (TypeID, error) { return lowerer.internType(typ.checker) }
				syntheticIntern := func() (TypeID, error) {
					return lowerer.internSyntheticType("different display name", info)
				}
				first, second := syntheticIntern, checkerIntern
				if checkerFirst {
					first, second = checkerIntern, syntheticIntern
				}
				firstID, err := first()
				if err != nil {
					t.Fatal(err)
				}
				secondID, err := second()
				if err != nil {
					t.Fatal(err)
				}
				if firstID != secondID {
					t.Fatalf("equivalent %s IDs = %d and %d, want one canonical identity", typ.name, firstID, secondID)
				}
			})
		}
	}
}

func TestStructuralTypeIdentityIncludesEverySemanticComponent(t *testing.T) {
	lowerer := newLowerer(LowerOptions{}, 1)
	intID := lowerer.mustIntern(checker.Int)
	strID := lowerer.mustIntern(checker.Str)
	assertDifferent := func(t *testing.T, left, right TypeInfo) {
		t.Helper()
		leftID, err := lowerer.internSyntheticType("ignored left name", left)
		if err != nil {
			t.Fatal(err)
		}
		rightID, err := lowerer.internSyntheticType("ignored right name", right)
		if err != nil {
			t.Fatal(err)
		}
		if leftID == rightID {
			t.Fatalf("distinct structural types share ID %d: %#v and %#v", leftID, left, right)
		}
	}

	t.Run("element", func(t *testing.T) {
		assertDifferent(t, TypeInfo{Kind: TypeMaybe, Elem: intID}, TypeInfo{Kind: TypeMaybe, Elem: strID})
	})
	t.Run("fixed array length", func(t *testing.T) {
		assertDifferent(t,
			TypeInfo{Kind: TypeFixedArray, Elem: intID, Length: 2},
			TypeInfo{Kind: TypeFixedArray, Elem: intID, Length: 3},
		)
	})
	t.Run("map key and value order", func(t *testing.T) {
		assertDifferent(t,
			TypeInfo{Kind: TypeMap, Key: intID, Value: strID},
			TypeInfo{Kind: TypeMap, Key: strID, Value: intID},
		)
	})
	t.Run("Result success and error order", func(t *testing.T) {
		assertDifferent(t,
			TypeInfo{Kind: TypeResult, Value: intID, Error: strID},
			TypeInfo{Kind: TypeResult, Value: strID, Error: intID},
		)
	})
	t.Run("tuple element order", func(t *testing.T) {
		assertDifferent(t,
			TypeInfo{Kind: TypeTuple, Elems: []TypeID{intID, strID}},
			TypeInfo{Kind: TypeTuple, Elems: []TypeID{strID, intID}},
		)
	})
	t.Run("tuple arity", func(t *testing.T) {
		assertDifferent(t,
			TypeInfo{Kind: TypeTuple, Elems: []TypeID{intID, intID}},
			TypeInfo{Kind: TypeTuple, Elems: []TypeID{intID, intID, intID}},
		)
	})
	t.Run("tuple and function with the same child types", func(t *testing.T) {
		assertDifferent(t,
			TypeInfo{Kind: TypeTuple, Elems: []TypeID{intID, strID}},
			TypeInfo{Kind: TypeFunction, Params: []TypeID{intID, strID}, Return: intID},
		)
	})
	t.Run("function parameter order", func(t *testing.T) {
		assertDifferent(t,
			TypeInfo{Kind: TypeFunction, Params: []TypeID{intID, strID}, Return: intID},
			TypeInfo{Kind: TypeFunction, Params: []TypeID{strID, intID}, Return: intID},
		)
	})
	t.Run("function return", func(t *testing.T) {
		assertDifferent(t,
			TypeInfo{Kind: TypeFunction, Params: []TypeID{intID}, Return: intID},
			TypeInfo{Kind: TypeFunction, Params: []TypeID{intID}, Return: strID},
		)
	})
	t.Run("function variadicity", func(t *testing.T) {
		assertDifferent(t,
			TypeInfo{Kind: TypeFunction, Params: []TypeID{intID}, Return: strID},
			TypeInfo{Kind: TypeFunction, Params: []TypeID{intID}, Return: strID, Variadic: true},
		)
	})
}

func TestLowerMaybes(t *testing.T) {
	program := lowerSource(t, `

		fn some() Int? {
			Maybe::new(42)
		}

		fn none() Int? {
			Maybe::new()
		}

		fn fallback(value: Int?) Int {
			value.or(42)
		}

		fn pick(value: Int?) Int {
			match value {
				v => v,
				_ => 0,
			}
		}
	`)

	some := findFunction(t, program, "some")
	if some.Body.Result == nil || some.Body.Result.Kind != ExprMakeMaybeSome {
		t.Fatalf("some result = %#v, want ExprMakeMaybeSome", some.Body.Result)
	}
	if some.Body.Result.Target == nil || some.Body.Result.Target.TextPayload().Value != "42" {
		t.Fatalf("some target = %#v, want 42", some.Body.Result.Target)
	}

	none := findFunction(t, program, "none")
	if none.Body.Result == nil || none.Body.Result.Kind != ExprMakeMaybeNone {
		t.Fatalf("none result = %#v, want ExprMakeMaybeNone", none.Body.Result)
	}

	fallback := findFunction(t, program, "fallback")
	if fallback.Body.Result == nil || fallback.Body.Result.Kind != ExprMaybeOr {
		t.Fatalf("fallback result = %#v, want ExprMaybeOr", fallback.Body.Result)
	}

	pick := findFunction(t, program, "pick")
	if pick.Body.Result == nil || pick.Body.Result.Kind != ExprMatch {
		t.Fatalf("pick result = %#v, want ExprMatch", pick.Body.Result)
	}
	someArm := pick.Body.Result.MatchPayload().Arms[0]
	if len(someArm.Bindings) != 1 || someArm.Bindings[0].Local < LocalID(len(pick.Signature.Params)) {
		t.Fatalf("some bindings = %#v, want one local after params", someArm.Bindings)
	}
}
func TestLowerResults(t *testing.T) {
	program := lowerSource(t, `
		fn value(result: Int!Str) Int {
			result.or(42)
		}

		fn pick(result: Int!Str) Int {
			match result {
				ok(value) => value,
				err(msg) => 0,
			}
		}
	`)

	value := findFunction(t, program, "value")
	if value.Body.Result == nil || value.Body.Result.Kind != ExprResultOr {
		t.Fatalf("value result = %#v, want ExprResultOr", value.Body.Result)
	}

	pick := findFunction(t, program, "pick")
	if pick.Body.Result == nil || pick.Body.Result.Kind != ExprMatch {
		t.Fatalf("pick result = %#v, want ExprMatch", pick.Body.Result)
	}
	resultPayload := pick.Body.Result.MatchPayload()
	if len(resultPayload.Arms) != 2 {
		t.Fatalf("result arm count = %d, want 2", len(resultPayload.Arms))
	}
	for i, arm := range resultPayload.Arms {
		if len(arm.Bindings) != 1 || arm.Bindings[0].Local < LocalID(len(pick.Signature.Params)) {
			t.Fatalf("arm %d bindings = %#v, want one local after params", i, arm.Bindings)
		}
	}
}
func TestLowerTraitAndImplTables(t *testing.T) {
	program := lowerSource(t, `
		trait Speaks {
			fn speak() Str
		}

		struct Dog {
			name: Str,
		}

		impl Speaks for Dog {
			fn speak() Str {
				self.name + " says hi"
			}
		}

		fn describe(speaker: Speaks) Str {
			"speaker"
		}
	`)

	if len(program.Traits) != 1 {
		t.Fatalf("trait count = %d, want 1", len(program.Traits))
	}
	trait := program.Traits[0]
	if trait.Name != "Speaks" {
		t.Fatalf("trait name = %q, want Speaks", trait.Name)
	}
	if len(trait.Methods) != 1 || trait.Methods[0].Name != "speak" {
		t.Fatalf("trait methods = %#v, want speak", trait.Methods)
	}
	if kind := typeKind(t, program, trait.Methods[0].Signature.Return); kind != TypeStr {
		t.Fatalf("trait method return kind = %v, want TypeStr", kind)
	}

	traitObject := findType(t, program, "Speaks")
	if traitObject.Kind != TypeTraitObject {
		t.Fatalf("Speaks type kind = %v, want TypeTraitObject", traitObject.Kind)
	}
	if traitObject.Trait != trait.ID {
		t.Fatalf("Speaks trait id = %d, want %d", traitObject.Trait, trait.ID)
	}

	dogType := findType(t, program, "Dog")
	if len(program.Impls) != 1 {
		t.Fatalf("impl count = %d, want 1", len(program.Impls))
	}
	impl := program.Impls[0]
	if impl.Trait != trait.ID || impl.ForType != dogType.ID {
		t.Fatalf("impl = %#v, want trait %d for Dog type %d", impl, trait.ID, dogType.ID)
	}
	if len(impl.Methods) != 1 {
		t.Fatalf("impl method count = %d, want 1", len(impl.Methods))
	}
	method := program.Functions[impl.Methods[0]]
	if method.Name != "Dog.Speaks.speak" {
		t.Fatalf("method name = %q, want Dog.Speaks.speak", method.Name)
	}
	if len(method.Signature.Params) != 1 {
		t.Fatalf("method param count = %d, want receiver only", len(method.Signature.Params))
	}
	if method.Signature.Params[0].Name != "self" || method.Signature.Params[0].Type != dogType.ID {
		t.Fatalf("method receiver = %#v, want self Dog", method.Signature.Params[0])
	}
	if method.Body.Result == nil || method.Body.Result.Kind != ExprStrConcat {
		t.Fatalf("method result = %#v, want ExprStrConcat", method.Body.Result)
	}
	if method.Body.Result.BinaryPayload().Left == nil || method.Body.Result.BinaryPayload().Left.Kind != ExprGetField {
		t.Fatalf("method left = %#v, want field access", method.Body.Result.BinaryPayload().Left)
	}
}
func TestLowerTraitObjectDispatch(t *testing.T) {
	program := lowerSource(t, `
		trait Speaks {
			fn speak() Str
		}

		struct Dog {
			name: Str,
		}

		impl Speaks for Dog {
			fn speak() Str {
				self.name + " says hi"
			}
		}

		fn describe(speaker: Speaks) Str {
			speaker.speak()
		}

		fn main() Str {
			describe(Dog{name: "Ada"})
		}
	`)

	describe := findFunction(t, program, "describe")
	if describe.Body.Result == nil || describe.Body.Result.Kind != ExprCallTrait {
		t.Fatalf("describe result = %#v, want ExprCallTrait", describe.Body.Result)
	}
	if describe.Body.Result.TraitPayload().Method != 0 {
		t.Fatalf("trait method index = %d, want 0", describe.Body.Result.TraitPayload().Method)
	}

	entry := entryFunction(t, program)
	if entry.Body.Result == nil || entry.Body.Result.Kind != ExprCall {
		t.Fatalf("main result = %#v, want ExprCall", entry.Body.Result)
	}
	if len(entry.Body.Result.Args) != 1 || entry.Body.Result.Args[0].Kind != ExprTraitUpcast {
		t.Fatalf("main arg = %#v, want ExprTraitUpcast", entry.Body.Result.Args)
	}
	if entry.Body.Result.Args[0].TraitPayload().Impl != program.Impls[0].ID {
		t.Fatalf("upcast impl = %d, want %d", entry.Body.Result.Args[0].TraitPayload().Impl, program.Impls[0].ID)
	}
}
func TestLowerTraitObjectDispatchUsesResolvedMethodSlot(t *testing.T) {
	program := lowerSource(t, `
		trait Pair {
			fn first() Int
			fn second() Int
		}

		fn select_second(pair: Pair) Int {
			pair.second()
		}
	`)

	function := findFunction(t, program, "select_second")
	if function.Body.Result == nil || function.Body.Result.Kind != ExprCallTrait {
		t.Fatalf("select_second result = %#v, want ExprCallTrait", function.Body.Result)
	}
	if got := function.Body.Result.TraitPayload().Method; got != 1 {
		t.Fatalf("trait method slot = %d, want 1", got)
	}
}

func TestLowerMutatingTraitMethodContract(t *testing.T) {
	program := lowerSource(t, `
trait Counter {
  fn mut set(value: Int)
}
struct Box { value: Int }
impl Counter for Box {
  fn mut set(value: Int) { self.value = value }
}
fn mutate(counter: mut Counter) {
  counter.set(2)
}
`)

	if got := len(program.Traits); got != 1 {
		t.Fatalf("trait count = %d, want 1", got)
	}
	method := program.Traits[0].Methods[0]
	if !method.Mutates {
		t.Fatal("trait method Mutates = false, want true")
	}

	mutate := findFunction(t, program, "mutate")
	call := mutate.Body.Result
	if call == nil || call.Kind != ExprCallTrait || call.Target == nil {
		t.Fatalf("mutate call = %#v, want ExprCallTrait with target", call)
	}
	if kind := typeKind(t, program, call.Target.Type); kind != TypeReference {
		t.Fatalf("mutating trait call target kind = %v, want TypeReference", kind)
	}
}

func TestLowerContextualMaybeTypesInNestedExpressions(t *testing.T) {
	program := lowerSource(t, `

		fn pick(choices: [Any]) Any? {
			let first_choice = match choices.size() {
				0 => Maybe::new(),
				_ => Maybe::new(choices.at(0).expect("bounds")),
			}
			let choice = try first_choice -> _ { Maybe::new() }
			Maybe::new(choice)
		}
	`)

	pick := findFunction(t, program, "pick")
	if got := testTypeInfo(t, program, pick.Locals[1].Type).Name; got != "Any?" {
		t.Fatalf("first_choice type = %q, want Any?", got)
	}
	if got := testTypeInfo(t, program, pick.Locals[2].Type).Name; got != "Any" {
		t.Fatalf("choice type = %q, want Any", got)
	}
	if got := testTypeInfo(t, program, pick.Body.Stmts[0].Value.Type).Name; got != "Any?" {
		t.Fatalf("first_choice expr type = %q, want Any?", got)
	}
	if got := testTypeInfo(t, program, pick.Body.Stmts[1].Value.Type).Name; got != "Any" {
		t.Fatalf("choice expr type = %q, want Any", got)
	}
	if pick.Body.Result == nil || pick.Body.Result.Target == nil {
		t.Fatalf("result tree missing Maybe::new target: %#v", pick.Body.Result)
	}
	if got := testTypeInfo(t, program, pick.Body.Result.Target.Type).Name; got != "Any" {
		t.Fatalf("result some target type = %q, want Any", got)
	}
}
func TestLowerContextualResultTypesInNestedExpressions(t *testing.T) {
	program := lowerSource(t, `
		fn pick(flag: Bool) Int!Str {
			let value = match flag {
				true => Result::ok(1),
				false => Result::err("bad"),
			}
			value
		}
	`)

	pick := findFunction(t, program, "pick")
	if got := testTypeInfo(t, program, pick.Locals[1].Type).Name; got != "Int!Str" {
		t.Fatalf("value local type = %q, want Int!Str", got)
	}
	if got := testTypeInfo(t, program, pick.Body.Stmts[0].Value.Type).Name; got != "Int!Str" {
		t.Fatalf("value expr type = %q, want Int!Str", got)
	}
	if pick.Body.Result == nil {
		t.Fatalf("result = nil")
	}
	if got := testTypeInfo(t, program, pick.Body.Result.Type).Name; got != "Int!Str" {
		t.Fatalf("result type = %q, want Int!Str", got)
	}
}

func TestValidateRejectsIncoherentExecutableTypes(t *testing.T) {
	t.Run("let initializer", func(t *testing.T) {
		program := lowerSource(t, `
			fn main() Int {
				let value = 1
				let flag = true
				value
			}
		`)
		main := findFunction(t, program, "main")
		main.Body.Stmts[0].Value.Type = main.Body.Stmts[1].Type
		program.Functions[main.ID] = main

		if err := Validate(program); err == nil || !strings.Contains(err.Error(), "initializer type") {
			t.Fatalf("Validate error = %v, want initializer type mismatch", err)
		}
	})

	t.Run("local load", func(t *testing.T) {
		program := lowerSource(t, `
			fn main() Int {
				let value = 1
				let flag = true
				value
			}
		`)
		main := findFunction(t, program, "main")
		main.Body.Result.Type = main.Body.Stmts[1].Type
		program.Functions[main.ID] = main

		if err := Validate(program); err == nil || !strings.Contains(err.Error(), "local load type") {
			t.Fatalf("Validate error = %v, want local load type mismatch", err)
		}
	})

	t.Run("Maybe payload", func(t *testing.T) {
		program := lowerSource(t, `
			fn main() Int? {
				let signal: Void? = Maybe::new()
				Maybe::new(1)
			}
		`)
		main := findFunction(t, program, "main")
		main.Body.Result.Type = main.Body.Stmts[0].Type
		program.Functions[main.ID] = main

		if err := Validate(program); err == nil || !strings.Contains(err.Error(), "Maybe constructor") {
			t.Fatalf("Validate error = %v, want Maybe constructor type mismatch", err)
		}
	})

	t.Run("function return", func(t *testing.T) {
		program := lowerSource(t, `
			fn main() Int {
				let flag = true
				1
			}
		`)
		main := findFunction(t, program, "main")
		main.Body.Result = main.Body.Stmts[0].Value
		program.Functions[main.ID] = main

		if err := Validate(program); err == nil || !strings.Contains(err.Error(), "return type") {
			t.Fatalf("Validate error = %v, want function return type mismatch", err)
		}
	})

	t.Run("try result", func(t *testing.T) {
		program := lowerSource(t, `
			fn value(input: Int?) Int {
				let flag = true
				try input -> _ { 0 }
			}
		`)
		value := findFunction(t, program, "value")
		value.Body.Result.Type = findType(t, program, "Bool").ID
		program.Functions[value.ID] = value

		if err := Validate(program); err == nil || !strings.Contains(err.Error(), "try result type") {
			t.Fatalf("Validate error = %v, want try result type mismatch", err)
		}
	})

	t.Run("foreign named scalar is not its primitive", func(t *testing.T) {
		program := lowerSource(t, `
			fn main() Int {
				let value = 1
				value
			}
		`)
		main := findFunction(t, program, "main")
		intType := main.Locals[0].Type
		namedScalar := TypeID(len(program.Types) + 1)
		program.Types = append(program.Types, TypeInfo{
			ID: namedScalar, Kind: TypeForeignType, Name: "ffi::NamedInt",
			ForeignTarget: "go", ForeignNamespace: "ffi", ForeignSymbol: "NamedInt",
			Value: intType,
		})
		main.Body.Stmts[0].Value.Type = namedScalar
		program.Functions[main.ID] = main

		if err := Validate(program); err == nil || !strings.Contains(err.Error(), "initializer type") {
			t.Fatalf("Validate error = %v, want named scalar initializer mismatch", err)
		}
	})

	t.Run("Maybe match binding", func(t *testing.T) {
		program := lowerSource(t, `
			fn value(input: Int?) Int {
				match input {
					value => 1,
					_ => 0,
				}
			}
		`)
		value := findFunction(t, program, "value")
		match := value.Body.Result
		value.Locals[match.MatchPayload().Arms[0].Bindings[0].Local].Type = findType(t, program, "Bool").ID
		program.Functions[value.ID] = value

		if err := Validate(program); err == nil || !strings.Contains(err.Error(), "binding local type") {
			t.Fatalf("Validate error = %v, want Maybe match binding mismatch", err)
		}
	})

	t.Run("Result match bindings", func(t *testing.T) {
		program := lowerSource(t, `
			fn value(input: Int!Str) Int {
				match input {
					ok(value) => 1,
					err(message) => 0,
				}
			}
		`)
		value := findFunction(t, program, "value")
		match := value.Body.Result
		value.Locals[match.MatchPayload().Arms[1].Bindings[0].Local].Type = findType(t, program, "Bool").ID
		program.Functions[value.ID] = value

		if err := Validate(program); err == nil || !strings.Contains(err.Error(), "binding local type") {
			t.Fatalf("Validate error = %v, want Result match binding mismatch", err)
		}
	})

	t.Run("Result try catch binding", func(t *testing.T) {
		program := lowerSource(t, `
			fn value(input: Int!Str) Int {
				try input -> message { 0 }
			}
		`)
		value := findFunction(t, program, "value")
		tryExpr := value.Body.Result
		value.Locals[tryExpr.TryPayload().CatchLocal].Type = findType(t, program, "Bool").ID
		program.Functions[value.ID] = value

		if err := Validate(program); err == nil || !strings.Contains(err.Error(), "Result try catch local type") {
			t.Fatalf("Validate error = %v, want Result try catch binding mismatch", err)
		}
	})
}

func TestLowerTryOps(t *testing.T) {
	program := lowerSource(t, `

		fn result_value(result: Int!Str) Int!Str {
			let value = try result
			Result::ok(value + 1)
		}

		fn catch_result(result: Int!Str) Int {
			let value = try result -> err {
				0
			}
			value + 1
		}

		fn maybe_value(value: Int?) Int? {
			let inner = try value
			Maybe::new(inner + 1)
		}
	`)

	resultValue := findFunction(t, program, "result_value")
	firstLet := resultValue.Body.Stmts[0]
	if firstLet.Value == nil || firstLet.Value.Kind != ExprTryResult {
		t.Fatalf("result try = %#v, want ExprTryResult", firstLet.Value)
	}
	if firstLet.Value.TryPayload() != nil {
		t.Fatalf("result try HasCatch = true, want false")
	}

	catchResult := findFunction(t, program, "catch_result")
	catchLet := catchResult.Body.Stmts[0]
	if catchLet.Value == nil || catchLet.Value.Kind != ExprTryResult {
		t.Fatalf("catch try = %#v, want ExprTryResult", catchLet.Value)
	}
	if catchLet.Value.TryPayload() == nil {
		t.Fatalf("catch try HasCatch = false, want true")
	}
	if catchLet.Value.TryPayload().CatchLocal < LocalID(len(catchResult.Signature.Params)) {
		t.Fatalf("catch local = %d, want local after params", catchLet.Value.TryPayload().CatchLocal)
	}

	maybeValue := findFunction(t, program, "maybe_value")
	maybeLet := maybeValue.Body.Stmts[0]
	if maybeLet.Value == nil || maybeLet.Value.Kind != ExprTryMaybe {
		t.Fatalf("maybe try = %#v, want ExprTryMaybe", maybeLet.Value)
	}
}
func TestLowerImportedModuleFunctionCall(t *testing.T) {
	program := lowerSource(t, `
		use ard/testing

		fn check() Void!Str {
			let result = testing::assert(true, "should pass")
			result
		}
	`)

	assert := findFunction(t, program, "assert")
	check := findFunction(t, program, "check")
	if len(check.Body.Stmts) != 1 || check.Body.Stmts[0].Value == nil || check.Body.Stmts[0].Value.Kind != ExprCall {
		t.Fatalf("check function = %#v, want let ExprCall", check)
	}
	if check.Body.Stmts[0].Value.CallPayload().Function != assert.ID {
		t.Fatalf("check calls function %d, want assert %d", check.Body.Stmts[0].Value.CallPayload().Function, assert.ID)
	}
	for _, test := range program.Tests {
		if test.Function == assert.ID || test.Name == "test_assert_true_passes" {
			t.Fatalf("imported module tests should not be added to root manifest: %#v", program.Tests)
		}
	}
}
func TestLowerKeepsSameNamedStructsFromDifferentModulesDistinct(t *testing.T) {
	tempDir := t.TempDir()
	if err := os.WriteFile(filepath.Join(tempDir, "ard.toml"), []byte("name = \"app\"\nard = \">= 0.1.0\"\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	modelsDir := filepath.Join(tempDir, "models")
	if err := os.MkdirAll(modelsDir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(modelsDir, "inbox.ard"), []byte(`
struct Store {
  item: Str,
}

fn new() Store {
  Store{item: "inbox"}
}
`), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(modelsDir, "issues.ard"), []byte(`
struct Store {
  column: Str,
}

fn new() Store {
  Store{column: "issues"}
}
`), 0o644); err != nil {
		t.Fatal(err)
	}
	mainPath := filepath.Join(tempDir, "main.ard")
	result := parse.Parse([]byte(`
use app/models/inbox
use app/models/issues

fn main() Str {
  let inbox_store = inbox::new()
  let issues_store = issues::new()
  inbox_store.item + issues_store.column
}
`), mainPath)
	if len(result.Errors) > 0 {
		t.Fatalf("parse error: %s", result.Errors[0].Message)
	}
	resolver, err := checker.NewModuleResolver(tempDir)
	if err != nil {
		t.Fatal(err)
	}
	c := checker.New(mainPath, result.Program, resolver)
	c.Check()
	if c.HasErrors() {
		t.Fatalf("checker diagnostics: %v", c.Diagnostics())
	}

	program, err := Lower(c.Module())
	if err != nil {
		t.Fatalf("lower error: %v", err)
	}

	var stores []TypeInfo
	for _, typ := range program.Types {
		if typ.Name == "Store" {
			stores = append(stores, typ)
		}
	}
	if len(stores) != 2 {
		t.Fatalf("Store type count = %d, want 2: %#v", len(stores), program.Types)
	}
	paths := map[string]bool{}
	for _, typ := range stores {
		paths[typ.ModulePath] = true
	}
	if !paths["app/models/inbox"] || !paths["app/models/issues"] {
		t.Fatalf("Store module paths = %#v, want inbox and issues", paths)
	}
}
func TestLowerImportedModuleFunctionCanReadModuleLevelLet(t *testing.T) {
	tempDir := t.TempDir()
	if err := os.WriteFile(filepath.Join(tempDir, "ard.toml"), []byte("name = \"app\"\nard = \">= 0.1.0\"\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(tempDir, "feature.ard"), []byte(`
let refresh_event = "inbox.refresh"

fn event_name() Str {
  refresh_event
}
`), 0o644); err != nil {
		t.Fatal(err)
	}
	mainPath := filepath.Join(tempDir, "main.ard")
	result := parse.Parse([]byte(`
use app/feature

fn main() Str {
  feature::event_name()
}
`), mainPath)
	if len(result.Errors) > 0 {
		t.Fatalf("parse error: %s", result.Errors[0].Message)
	}
	resolver, err := checker.NewModuleResolver(tempDir)
	if err != nil {
		t.Fatal(err)
	}
	c := checker.New(mainPath, result.Program, resolver)
	c.Check()
	if c.HasErrors() {
		t.Fatalf("checker diagnostics: %v", c.Diagnostics())
	}

	program, err := Lower(c.Module())
	if err != nil {
		t.Fatalf("lower error: %v", err)
	}

	featureFn := findFunction(t, program, "event_name")
	if featureFn.Body.Result == nil || featureFn.Body.Result.Kind != ExprLoadGlobal {
		t.Fatalf("event_name result = %#v, want ExprLoadGlobal", featureFn.Body.Result)
	}
}

// Module-level `mut` in an imported module is private module state, lowered
// as a mutable global owned by that module like the root module's. (#517)
func TestLowerImportedModuleFunctionCanAssignModuleLevelMut(t *testing.T) {
	tempDir := t.TempDir()
	if err := os.WriteFile(filepath.Join(tempDir, "ard.toml"), []byte("name = \"app\"\nard = \">= 0.1.0\"\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(tempDir, "feature.ard"), []byte(`
mut counter = 0

fn bump() Int {
  counter = counter + 1
  counter
}
`), 0o644); err != nil {
		t.Fatal(err)
	}
	mainPath := filepath.Join(tempDir, "main.ard")
	result := parse.Parse([]byte(`
use app/feature

fn main() Int {
  feature::bump()
}
`), mainPath)
	if len(result.Errors) > 0 {
		t.Fatalf("parse error: %s", result.Errors[0].Message)
	}
	resolver, err := checker.NewModuleResolver(tempDir)
	if err != nil {
		t.Fatal(err)
	}
	c := checker.New(mainPath, result.Program, resolver)
	c.Check()
	if c.HasErrors() {
		t.Fatalf("checker diagnostics: %v", c.Diagnostics())
	}

	program, err := Lower(c.Module())
	if err != nil {
		t.Fatalf("lower error: %v", err)
	}

	if len(program.Globals) != 1 {
		t.Fatalf("global count = %d, want 1", len(program.Globals))
	}
	global := program.Globals[0]
	if global.Name != "counter" || !global.Mutable || !global.Private {
		t.Fatalf("global = %#v, want mutable private counter", global)
	}
	if owner := program.Modules[global.Module].Path; owner != "app/feature" {
		t.Fatalf("global owner = %q, want app/feature", owner)
	}
	bump := findFunction(t, program, "bump")
	if len(bump.Body.Stmts) != 1 || bump.Body.Stmts[0].Kind != StmtAssignGlobal || bump.Body.Stmts[0].Global != global.ID {
		t.Fatalf("bump stmts = %#v, want assignment to global %d", bump.Body.Stmts, global.ID)
	}
	if bump.Body.Result == nil || bump.Body.Result.Kind != ExprLoadGlobal {
		t.Fatalf("bump result = %#v, want ExprLoadGlobal", bump.Body.Result)
	}
}

func TestLowerContextualReturnOnlyGenericStaticCall(t *testing.T) {
	program := lowerSource(t, `
		struct Key<$T> {
			marker: Bool,
		}

		fn Key::new() Key<$T> {
			Key<$T>{marker: true}
		}

		fn main() {
			let key: Key<Str> = Key::new()
		}
	`)

	findFunction(t, program, "main")
}

func TestLowerNestedContextPreviewPreservesEarlierBindings(t *testing.T) {
	program := lowerSource(t, `
		fn make_callback() fn($X) $Y { panic("no callback") }
		fn apply(seed: $T, callback: fn($T) $U) $U { callback(seed) }
		fn main() {
			let result: Str = apply(1, make_callback())
		}
	`)

	findFunction(t, program, "main")
}

func TestLowerImportedGenericModuleFunctionSpecialization(t *testing.T) {
	program := lowerSource(t, `
		use ard/list

		let kept = list::keep([1, 2, 3], fn(x: Int) Bool { x > 1 })
	`)

	keep := findFunction(t, program, "keep")
	if len(keep.Signature.Params) != 2 {
		t.Fatalf("keep param count = %d, want 2", len(keep.Signature.Params))
	}
	// keep is lowered once as a generic definition, so its parameter is a list
	// of the type parameter rather than a monomorphized element type.
	paramType := testTypeInfo(t, program, keep.Signature.Params[0].Type)
	if paramType.Kind != TypeList {
		t.Fatalf("keep param kind = %v, want TypeList", paramType.Kind)
	}
	if typeKind(t, program, paramType.Elem) != TypeParam {
		t.Fatalf("keep param elem = %v, want TypeParam", typeKind(t, program, paramType.Elem))
	}
}
func TestLowerImportedGenericStdlibFunctionLowersAsGoGeneric(t *testing.T) {
	// A generic stdlib function is lowered once as a generic definition (ADR
	// 0031, Phase 2): its signature and body reference type parameters rather
	// than concrete monomorphized types.
	program := lowerSource(t, `
		use ard/list

		fn main() [Int] {
			list::keep([1, 2, 3], fn(value) { value > 1 })
		}
	`)

	keep := findFunction(t, program, "keep")
	if len(keep.Signature.Params) != 2 {
		t.Fatalf("keep param count = %d, want 2", len(keep.Signature.Params))
	}
	if len(keep.TypeParams) == 0 {
		t.Fatalf("keep should be a generic definition with type parameters")
	}
	returnType := testTypeInfo(t, program, keep.Signature.Return)
	if returnType.Kind != TypeList || typeKind(t, program, returnType.Elem) != TypeParam {
		t.Fatalf("keep return = %#v, want [TypeParam]", returnType)
	}
	// The body must reference type parameters, never lower unresolved type
	// variables to Void.
	for _, local := range keep.Locals {
		info := testTypeInfo(t, program, local.Type)
		if info.Kind == TypeList && typeKind(t, program, info.Elem) == TypeVoid {
			t.Fatalf("keep local %s has [Void], want type parameter", local.Name)
		}
	}
}
func TestLowerGenericStructTraitImplementation(t *testing.T) {
	program := lowerSource(t, `
		trait View {
			fn label() Str
		}

		struct Box<$T> {
			value: $T,
		}

		impl View for Box {
			fn label() Str { "box" }
		}

		fn int_view() View { Box<Int>{value: 1} }
		fn str_view() View { Box<Str>{value: "value"} }
		fn direct_label() Str {
			let box = Box<Int>{value: 1}
			box.label()
		}
	`)

	if len(program.Impls) != 1 {
		t.Fatalf("impl count = %d, want 1", len(program.Impls))
	}
	impl := program.Impls[0]
	implType := testTypeInfo(t, program, impl.ForType)
	if implType.Generic == NoType || len(implType.GenericArgs) != 1 || typeKind(t, program, implType.GenericArgs[0]) != TypeParam {
		t.Fatalf("impl type = %#v, want Box<T> generic self instance", implType)
	}
	if len(impl.Methods) != 1 {
		t.Fatalf("impl methods = %v, want one method", impl.Methods)
	}
	method := program.Functions[impl.Methods[0]]
	if method.Name != "Box.View.label" || len(method.TypeParams) != 1 {
		t.Fatalf("method = %#v, want generic Box.View.label", method)
	}
	if method.Receiver != impl.ForType {
		t.Fatalf("method receiver = %d, want impl type %d", method.Receiver, impl.ForType)
	}
	for _, name := range []string{"int_view", "str_view"} {
		fn := findFunction(t, program, name)
		if fn.Body.Result == nil || fn.Body.Result.Kind != ExprTraitUpcast || fn.Body.Result.TraitPayload().Impl != impl.ID {
			t.Fatalf("%s result = %#v, want upcast through impl %d", name, fn.Body.Result, impl.ID)
		}
	}
	direct := findFunction(t, program, "direct_label")
	if direct.Body.Result == nil || direct.Body.Result.Kind != ExprCall || direct.Body.Result.CallPayload().Function != impl.Methods[0] {
		t.Fatalf("direct result = %#v, want exact trait method %d", direct.Body.Result, impl.Methods[0])
	}
}

func TestLowerPhantomGenericStructTraitImplementation(t *testing.T) {
	program := lowerSource(t, `
		trait View {
			fn label() Str
		}
		struct Marker<$T> {}
		impl View for Marker {
			fn label() Str { "marker" }
		}
		fn make() View { Marker<Int>{} }
	`)
	if len(program.Impls) != 1 {
		t.Fatalf("impl count = %d, want one phantom generic implementation", len(program.Impls))
	}
	implType := testTypeInfo(t, program, program.Impls[0].ForType)
	if implType.Generic == NoType || len(implType.GenericArgs) != 1 || typeKind(t, program, implType.GenericArgs[0]) != TypeParam {
		t.Fatalf("impl type = %#v, want Marker<T>", implType)
	}
}

func TestLowerGenericErrorRegistersBeforeSelfProjection(t *testing.T) {
	program := lowerSource(t, `
		struct Failure<$T> {
			value: $T,
		}
		impl Error for Failure {
			fn error() Str {
				let current: Error = self
				"failure"
			}
		}
	`)
	if len(program.Impls) != 1 || len(program.Impls[0].Methods) != 1 {
		t.Fatalf("impls = %#v, want one generic Error implementation", program.Impls)
	}
	method := program.Functions[program.Impls[0].Methods[0]]
	if len(method.Body.Stmts) == 0 || method.Body.Stmts[0].Value == nil || method.Body.Stmts[0].Value.Kind != ExprTraitUpcast {
		t.Fatalf("Error method body = %#v, want self upcast after impl registration", method.Body)
	}
}

func TestLowerGenericRequiredMethodSeesAllTraitImplementations(t *testing.T) {
	program := lowerSource(t, `
		trait View {
			fn value() Int
		}
		struct Failure<$T> {
			value: $T,
		}
		impl View for Failure {
			fn value() Int { 1 }
		}
		impl Error for Failure {
			fn error() Str {
				let current: View = self
				"failure"
			}
		}
	`)
	method := findFunction(t, program, "Failure.error")
	if len(method.Body.Stmts) == 0 || method.Body.Stmts[0].Value == nil || method.Body.Stmts[0].Value.Kind != ExprTraitUpcast {
		t.Fatalf("Error method body = %#v, want projection to ordinary trait", method.Body)
	}
}

func TestLowerGenericTraitImplRegistersBeforeSelfProjection(t *testing.T) {
	program := lowerSource(t, `
		trait View {
			fn mut self_ref() mut View
		}

		struct Box<$T> {
			value: $T,
		}

		impl View for Box {
			fn mut self_ref() mut View { self }
		}
	`)

	if len(program.Impls) != 1 || len(program.Impls[0].Methods) != 1 {
		t.Fatalf("impls = %#v, want one generic implementation method", program.Impls)
	}
	impl := program.Impls[0]
	method := program.Functions[impl.Methods[0]]
	if method.Body.Result == nil || method.Body.Result.Kind != ExprTraitRefProject || method.Body.Result.TraitPayload().Impl != impl.ID {
		t.Fatalf("method result = %#v, want self projection through impl %d", method.Body.Result, impl.ID)
	}
	if len(method.Signature.Params) != 1 || typeKind(t, program, method.Signature.Params[0].Type) != TypeReference {
		t.Fatalf("method receiver = %#v, want mutable generic receiver", method.Signature.Params)
	}
}

func TestLowerGenericSameNamedTraitMethodsKeepDistinctImplementations(t *testing.T) {
	program := lowerSource(t, `
		trait Reader {
			fn act() Str
		}
		trait Writer {
			fn act() Str
		}

		struct Device<$T> {
			value: $T,
		}

		impl Reader for Device {
			fn act() Str { "read" }
		}
		impl Writer for Device {
			fn act() Str { "write" }
		}
	`)

	if len(program.Impls) != 2 {
		t.Fatalf("impl count = %d, want 2", len(program.Impls))
	}
	methods := map[FunctionID]bool{}
	for _, impl := range program.Impls {
		if len(impl.Methods) != 1 {
			t.Fatalf("impl %d methods = %v, want one", impl.ID, impl.Methods)
		}
		methods[impl.Methods[0]] = true
		implType := testTypeInfo(t, program, impl.ForType)
		if implType.Generic == NoType || len(implType.GenericArgs) != 1 || typeKind(t, program, implType.GenericArgs[0]) != TypeParam {
			t.Fatalf("impl %d type = %#v, want Device<T>", impl.ID, implType)
		}
	}
	if len(methods) != 2 {
		t.Fatalf("generic trait methods were merged: %#v", program.Impls)
	}
}

func TestLowerDuplicateGenericTraitImplementationIsIdempotent(t *testing.T) {
	program := lowerSource(t, `
		trait View {
			fn label() Str
		}
		struct Box<$T> {
			value: $T,
		}
		impl View for Box {
			fn label() Str { "first" }
		}
		impl View for Box {
			fn label() Str { "second" }
		}
	`)
	if len(program.Impls) != 1 {
		t.Fatalf("impl count = %d, want one implementation for duplicate declarations", len(program.Impls))
	}
}

func TestLowerGenericStructMethodBodyUsesReceiverBindings(t *testing.T) {
	program := lowerSource(t, `
		struct Box {
			item: $T
		}

		impl Box {
			fn get() $T {
				self.item
			}
		}

		fn main() Int {
			let box: Box<Int> = Box{item: 42}
			box.get()
		}
	`)

	// The method is lowered once as a generic definition whose return type is
	// the struct's type parameter (ADR 0031, Phase 3).
	get := findFunction(t, program, "Box.get")
	if len(get.TypeParams) == 0 {
		t.Fatalf("Box.get should be a generic method definition")
	}
	if typeKind(t, program, get.Signature.Return) != TypeParam {
		t.Fatalf("get return kind = %v, want TypeParam", typeKind(t, program, get.Signature.Return))
	}
}

func TestLowererCachesCrossModuleMethodLookupsByOwner(t *testing.T) {
	owner := checker.MethodOwner{ModulePath: "dependency", TypeName: "Widget"}
	trait := &checker.Trait{Name: "Printable", ModulePath: "dependency"}
	traitOwner := checker.TraitMethodOwner{
		MethodOwner:     owner,
		TraitModulePath: trait.ModulePath,
		TraitName:       trait.Name,
	}
	structMethod := &checker.FunctionDef{Name: "render"}
	traitMethod := &checker.FunctionDef{Name: "print"}
	required := &checker.FunctionDef{Name: "string", RequiredGoMethodName: "String"}
	inherent := &checker.FunctionDef{Name: "label"}
	dependency := &countingMethodModule{
		path: "dependency",
		program: &checker.Program{
			StructMethods: map[checker.MethodOwner]map[string]*checker.FunctionDef{
				owner: {"render": structMethod},
			},
			TraitMethods: map[checker.TraitMethodOwner]map[string]*checker.FunctionDef{
				traitOwner: {"print": traitMethod},
			},
			RequiredGoMethods: map[checker.MethodOwner]map[string]*checker.FunctionDef{
				owner: {"String": required},
			},
			InherentMethods: map[checker.MethodOwner]map[string]*checker.FunctionDef{
				owner: {"label": inherent},
			},
		},
	}
	root := &countingMethodModule{
		path:    "root",
		program: &checker.Program{Imports: map[string]checker.Module{"dependency": dependency}},
	}
	lowerer := newLowerer(LowerOptions{}, 1)
	lowerer.moduleByName[root.path] = root
	def := &checker.StructDef{Name: owner.TypeName, ModulePath: owner.ModulePath}

	for i := 0; i < 2; i++ {
		if got := lowerer.requiredGoMethods(def); got["String"] != required {
			t.Fatalf("required lookup %d = %#v, want String method", i, got)
		}
	}
	if root.programCalls != 1 || dependency.programCalls != 1 {
		t.Fatalf("required lookup traversed modules more than once: root=%d dependency=%d", root.programCalls, dependency.programCalls)
	}

	for i := 0; i < 2; i++ {
		if got := lowerer.inherentMethods(def); got["label"] != inherent {
			t.Fatalf("inherent lookup %d = %#v, want label method", i, got)
		}
	}
	if root.programCalls != 2 || dependency.programCalls != 2 {
		t.Fatalf("inherent lookup traversed modules more than once: root=%d dependency=%d", root.programCalls, dependency.programCalls)
	}

	for i := 0; i < 2; i++ {
		if got := lowerer.structMethods(def); got["render"] != structMethod {
			t.Fatalf("struct lookup %d = %#v, want render method", i, got)
		}
	}
	if root.programCalls != 3 || dependency.programCalls != 3 {
		t.Fatalf("struct lookup traversed modules more than once: root=%d dependency=%d", root.programCalls, dependency.programCalls)
	}

	for i := 0; i < 2; i++ {
		if got := lowerer.traitMethods(def, trait); got["print"] != traitMethod {
			t.Fatalf("trait lookup %d = %#v, want print method", i, got)
		}
	}
	if root.programCalls != 4 || dependency.programCalls != 4 {
		t.Fatalf("trait lookup traversed modules more than once: root=%d dependency=%d", root.programCalls, dependency.programCalls)
	}
}

func TestLowererCachesMissingCrossModuleMethods(t *testing.T) {
	dependency := &countingMethodModule{path: "dependency", program: &checker.Program{}}
	root := &countingMethodModule{
		path:    "root",
		program: &checker.Program{Imports: map[string]checker.Module{"dependency": dependency}},
	}
	lowerer := newLowerer(LowerOptions{}, 1)
	lowerer.moduleByName[root.path] = root
	def := &checker.StructDef{Name: "Missing", ModulePath: "dependency"}

	for i := 0; i < 2; i++ {
		if got := lowerer.requiredGoMethods(def); got != nil {
			t.Fatalf("required lookup %d = %#v, want nil", i, got)
		}
	}
	if root.programCalls != 1 || dependency.programCalls != 1 {
		t.Fatalf("missing lookup traversed modules more than once: root=%d dependency=%d", root.programCalls, dependency.programCalls)
	}
}

func TestLowererDisablesMethodLookupCachingForMultipleRoots(t *testing.T) {
	owner := checker.MethodOwner{ModulePath: "dependency", TypeName: "Widget"}
	required := &checker.FunctionDef{Name: "string", RequiredGoMethodName: "String"}
	dependency := &countingMethodModule{
		path: "dependency",
		program: &checker.Program{RequiredGoMethods: map[checker.MethodOwner]map[string]*checker.FunctionDef{
			owner: {"String": required},
		}},
	}
	root := &countingMethodModule{
		path:    "root",
		program: &checker.Program{Imports: map[string]checker.Module{"dependency": dependency}},
	}
	lowerer := newLowerer(LowerOptions{}, 2)
	lowerer.moduleByName[root.path] = root
	def := &checker.StructDef{Name: owner.TypeName, ModulePath: owner.ModulePath}

	for i := 0; i < 2; i++ {
		if got := lowerer.requiredGoMethods(def); got["String"] != required {
			t.Fatalf("required lookup %d = %#v, want String method", i, got)
		}
	}
	if root.programCalls != 2 || dependency.programCalls != 2 {
		t.Fatalf("uncached lookup did not retraverse modules: root=%d dependency=%d", root.programCalls, dependency.programCalls)
	}
}

type countingMethodModule struct {
	path         string
	program      *checker.Program
	programCalls int
}

func (m *countingMethodModule) Path() string { return m.path }

func (m *countingMethodModule) Get(string) checker.Symbol { return checker.Symbol{} }

func (m *countingMethodModule) Program() *checker.Program {
	m.programCalls++
	return m.program
}

func (m *countingMethodModule) Symbols() map[string]checker.Symbol { return nil }

func TestReferenceSyntheticIdentityUsesReferentTypeID(t *testing.T) {
	lowerer := newLowerer(LowerOptions{}, 0)
	left := TypeID(len(lowerer.program.Types) + 1)
	lowerer.program.Types = append(lowerer.program.Types, TypeInfo{ID: left, Kind: TypeStruct, Name: "Item", ModulePath: "left"})
	right := TypeID(len(lowerer.program.Types) + 1)
	lowerer.program.Types = append(lowerer.program.Types, TypeInfo{ID: right, Kind: TypeStruct, Name: "Item", ModulePath: "right"})
	leftRef, err := lowerer.internSyntheticType("mut Item", TypeInfo{Kind: TypeReference, Elem: left})
	if err != nil {
		t.Fatal(err)
	}
	rightRef, err := lowerer.internSyntheticType("mut Item", TypeInfo{Kind: TypeReference, Elem: right})
	if err != nil {
		t.Fatal(err)
	}
	if leftRef == rightRef {
		t.Fatalf("references to distinct Item types share AIR type %d", leftRef)
	}
}

func TestLowerMutableGenericArgumentHasDistinctNominalIdentity(t *testing.T) {
	program := lowerSource(t, `
		struct Box<$T> { value: $T }
		fn plain(value: Box<Int>) {}
		fn borrowed(value: Box<&mut Int>) {}
	`)

	plain := findFunction(t, program, "plain")
	borrowed := findFunction(t, program, "borrowed")
	plainType := plain.Signature.Params[0].Type
	borrowedType := borrowed.Signature.Params[0].Type
	if plainType == borrowedType {
		t.Fatalf("Box<Int> and Box<mut Int> share AIR type %d", plainType)
	}
	borrowedInfo := testTypeInfo(t, program, borrowedType)
	if len(borrowedInfo.GenericArgs) != 1 || typeKind(t, program, borrowedInfo.GenericArgs[0]) != TypeReference {
		t.Fatalf("borrowed generic args = %v, want TypeReference", borrowedInfo.GenericArgs)
	}
}

func TestLowerRecursiveGenericMethodUsesReceiverTypeParameterIdentity(t *testing.T) {
	program := lowerSource(t, `
		struct Context<$T> {
			handlers: [fn(&mut Context<$T>)],
		}

		impl Context {
			fn first() fn(&mut Context<$T>) {
				self.handlers.at(0).expect("handler")
			}
		}

		fn consume(context: Context<Int>) fn(&mut Context<Int>) {
			context.first()
		}
	`)

	method := findFunction(t, program, "Context.first")
	if len(method.Signature.Params) == 0 {
		t.Fatal("generic method missing receiver parameter")
	}
	receiver := testTypeInfo(t, program, method.Signature.Params[0].Type)
	callback := testTypeInfo(t, program, method.Signature.Return)
	if len(receiver.GenericArgs) != 1 || len(callback.Params) != 1 {
		t.Fatalf("receiver/callback types = %#v / %#v", receiver, callback)
	}
	callbackReference := testTypeInfo(t, program, callback.Params[0])
	if callbackReference.Kind != TypeReference || callbackReference.Elem != method.Signature.Params[0].Type {
		t.Fatalf("receiver type = %d, callback reference = %#v, want mut receiver type", method.Signature.Params[0].Type, callbackReference)
	}
	callbackContext := testTypeInfo(t, program, callbackReference.Elem)
	if len(callbackContext.GenericArgs) != 1 || receiver.GenericArgs[0] != callbackContext.GenericArgs[0] {
		t.Fatalf("receiver arg = %v, callback arg = %v, want same TypeParam", receiver.GenericArgs, callbackContext.GenericArgs)
	}
	if typeKind(t, program, receiver.GenericArgs[0]) != TypeParam {
		t.Fatalf("receiver generic arg kind = %v, want TypeParam", typeKind(t, program, receiver.GenericArgs[0]))
	}
}

func TestLowerGenericStructMethodLowersOnceAsGeneric(t *testing.T) {
	program := lowerSource(t, `
		struct Box {
			item: $T
		}

		impl Box {
			fn get() $T {
				self.item
			}
		}

		fn get_int(box: Box<Int>) Int {
			box.get()
		}

		fn get_str(box: Box<Str>) Str {
			box.get()
		}
	`)

	intGet := findFunction(t, program, "get_int")
	strGet := findFunction(t, program, "get_str")
	if intGet.Body.Result == nil || intGet.Body.Result.Kind != ExprCall {
		t.Fatalf("get_int result = %#v, want method call", intGet.Body.Result)
	}
	if strGet.Body.Result == nil || strGet.Body.Result.Kind != ExprCall {
		t.Fatalf("get_str result = %#v, want method call", strGet.Body.Result)
	}
	// Both calls resolve to the single generic method definition (no
	// monomorphized specializations), each supplying its own type argument.
	intCall := intGet.Body.Result.CallPayload()
	strCall := strGet.Body.Result.CallPayload()
	if intCall.Function != strCall.Function {
		t.Fatalf("generic method should lower once, got functions %d and %d", intCall.Function, strCall.Function)
	}
	method := program.Functions[intCall.Function]
	if len(method.TypeParams) == 0 || typeKind(t, program, method.Signature.Return) != TypeParam {
		t.Fatalf("method should be generic with a TypeParam return, got %#v", method.Signature)
	}
	if len(intCall.TypeArgs) != 1 || typeKind(t, program, intCall.TypeArgs[0]) != TypeInt {
		t.Fatalf("get_int call type args = %v, want [Int]", intCall.TypeArgs)
	}
	if len(strCall.TypeArgs) != 1 || typeKind(t, program, strCall.TypeArgs[0]) != TypeStr {
		t.Fatalf("get_str call type args = %v, want [Str]", strCall.TypeArgs)
	}
}
func TestLowerInstanceMethodKeepsDeclaredTraitParameterType(t *testing.T) {
	program := lowerSource(t, `
		trait View {
			fn render()
		}

		struct Node {
			view: View
		}

		struct Context {}

		impl Context {
			fn add_child(child: View) {
				let node = Node{view: child}
			}
		}

		struct Child {}

		impl View for Child {
			fn render() {}
		}

		fn main() {
			let ctx = Context{}
			ctx.add_child(Child{})
		}
	`)

	addChild := findFunction(t, program, "Context.add_child")
	if len(addChild.Signature.Params) != 2 {
		t.Fatalf("add_child param count = %d, want 2", len(addChild.Signature.Params))
	}
	if kind := typeKind(t, program, addChild.Signature.Params[1].Type); kind != TypeTraitObject {
		t.Fatalf("add_child child param kind = %v, want trait object", kind)
	}
}
func TestLowerSameShapeStructsWithDifferentMethodsStayDistinct(t *testing.T) {
	root := t.TempDir()
	if err := os.WriteFile(filepath.Join(root, "ard.toml"), []byte("name = \"app\"\nard = \">= 0.1.0\"\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	firstPath := filepath.Join(root, "first.ard")
	if err := os.WriteFile(firstPath, []byte(`
		struct Item {
			value: Int
		}

		impl Item {
			fn value_plus_one() Int {
				self.value + 1
			}
		}
	`), 0o644); err != nil {
		t.Fatalf("write first module: %v", err)
	}
	secondPath := filepath.Join(root, "second.ard")
	if err := os.WriteFile(secondPath, []byte(`
		struct Item {
			value: Int
		}

		impl Item {
			fn value_text() Str {
				self.value.to_str()
			}
		}
	`), 0o644); err != nil {
		t.Fatalf("write second module: %v", err)
	}

	mainPath := filepath.Join(root, "main.ard")
	result := parse.Parse([]byte(`
		use app/first
		use app/second

		fn read_first(item: first::Item) Int {
			item.value_plus_one()
		}

		fn read_second(item: second::Item) Str {
			item.value_text()
		}
	`), mainPath)
	if len(result.Errors) > 0 {
		t.Fatalf("parse error: %s", result.Errors[0].Message)
	}
	resolver, err := checker.NewModuleResolver(root)
	if err != nil {
		t.Fatal(err)
	}
	c := checker.New(mainPath, result.Program, resolver)
	c.Check()
	if c.HasErrors() {
		t.Fatalf("checker diagnostics: %v", c.Diagnostics())
	}
	program, err := Lower(c.Module())
	if err != nil {
		t.Fatalf("lower error: %v", err)
	}

	firstItem := findType(t, program, "Item")
	var secondItem TypeInfo
	for _, typ := range program.Types {
		if typ.Name == "Item" && typ.ID != firstItem.ID {
			secondItem = typ
			break
		}
	}
	if secondItem.ID == NoType {
		t.Fatal("second Item type not found")
	}
	if firstItem.ID == secondItem.ID {
		t.Fatalf("same-shape imported structs collapsed to type %d", firstItem.ID)
	}
	readFirst := findFunction(t, program, "read_first")
	readSecond := findFunction(t, program, "read_second")
	if typeKind(t, program, readFirst.Signature.Params[0].Type) != TypeStruct {
		t.Fatalf("read_first param kind = %v, want struct", typeKind(t, program, readFirst.Signature.Params[0].Type))
	}
	if typeKind(t, program, readSecond.Signature.Params[0].Type) != TypeStruct {
		t.Fatalf("read_second param kind = %v, want struct", typeKind(t, program, readSecond.Signature.Params[0].Type))
	}
	if readFirst.Signature.Params[0].Type == readSecond.Signature.Params[0].Type {
		t.Fatalf("same-shape imported struct params collapsed to type %d", readFirst.Signature.Params[0].Type)
	}
}
func TestLowerTestsManifest(t *testing.T) {
	program := lowerSourceWithTests(t, `
		use ard/testing

		test fn adds() Void!Str {
			testing::pass()
		}
	`)

	if len(program.Tests) != 1 {
		t.Fatalf("test count = %d, want 1", len(program.Tests))
	}
	if program.Tests[0].Name != "adds" {
		t.Fatalf("test name = %q, want adds", program.Tests[0].Name)
	}
}
func TestValidateRejectsBadTypeReference(t *testing.T) {
	program := &Program{
		Types: []TypeInfo{{ID: 1, Kind: TypeReference, Name: "mut Missing", Elem: 99}},
		Entry: NoFunction,
	}
	if err := Validate(program); err == nil {
		t.Fatalf("Validate succeeded, want invalid reference elem error")
	}
}

func TestValidateRejectsDescriptorABIWithoutReferenceType(t *testing.T) {
	program := &Program{Types: []TypeInfo{{ID: 1, Kind: TypeInt, Name: "Int"}}}
	if err := validateABIParamMode(program, 1, ABIParamDescriptorValue); err == nil {
		t.Fatal("descriptor-value ABI accepted a non-reference type")
	}
}

func TestValidateAcceptsDescriptorABIForListReference(t *testing.T) {
	program := &Program{Types: []TypeInfo{
		{ID: 1, Kind: TypeInt, Name: "Int"},
		{ID: 2, Kind: TypeList, Name: "[Int]", Elem: 1},
		{ID: 3, Kind: TypeReference, Name: "mut [Int]", Elem: 2},
	}}
	if err := validateABIParamMode(program, 3, ABIParamDescriptorValue); err != nil {
		t.Fatalf("descriptor-value ABI rejected list reference: %v", err)
	}
}

func TestValidateRejectsSpreadOnDirectArdCall(t *testing.T) {
	program := &Program{Types: []TypeInfo{
		{ID: 1, Kind: TypeStr, Name: "Str"},
		{ID: 2, Kind: TypeList, Name: "[Str]", Elem: 1},
		{ID: 3, Kind: TypeReference, Name: "mut [Str]", Elem: 2},
		{ID: 4, Kind: TypeFunction, Name: "fn(...Str)", Params: []TypeID{1}, Return: 1, Variadic: true},
	}}
	expr := Expr{Kind: ExprCall, Type: 1, Args: []Expr{{Kind: ExprLoadLocal, Type: 3, Payload: &LocalExprPayload{Local: 0}}}, Payload: &CallExprPayload{Spread: &SpreadExprPayload{Element: 1, Callable: 4}}}
	if err := validateTailSpread(program, expr); err == nil {
		t.Fatal("direct Ard call accepted variadic spread")
	}
}

func TestValidateBindsSpreadCallableToClosureTarget(t *testing.T) {
	program := &Program{Types: []TypeInfo{
		{ID: 1, Kind: TypeInt, Name: "Int"},
		{ID: 2, Kind: TypeStr, Name: "Str"},
		{ID: 3, Kind: TypeList, Name: "[Str]", Elem: 2},
		{ID: 4, Kind: TypeReference, Name: "mut [Str]", Elem: 3},
		{ID: 5, Kind: TypeFunction, Name: "fn(...Int)", Params: []TypeID{1}, Return: 1, Variadic: true},
		{ID: 6, Kind: TypeFunction, Name: "fn(...Str)", Params: []TypeID{2}, Return: 2, Variadic: true},
	}}
	expr := Expr{
		Kind:    ExprCallClosure,
		Type:    2,
		Target:  &Expr{Kind: ExprLoadLocal, Type: 5, Payload: &LocalExprPayload{Local: 0}},
		Args:    []Expr{{Kind: ExprLoadLocal, Type: 4, Payload: &LocalExprPayload{Local: 1}}},
		Payload: &CallExprPayload{Spread: &SpreadExprPayload{Element: 2, Callable: 6}},
	}
	if err := validateTailSpread(program, expr); err == nil {
		t.Fatal("spread callable metadata was not bound to closure target")
	}
}

func TestValidateRejectsGenericDependentSpreadElement(t *testing.T) {
	program := &Program{Types: []TypeInfo{
		{ID: 1, Kind: TypeParam, Name: "T"},
		{ID: 2, Kind: TypeList, Name: "[T]", Elem: 1},
		{ID: 3, Kind: TypeReference, Name: "mut [T]", Elem: 2},
		{ID: 4, Kind: TypeFunction, Name: "fn(...T)", Params: []TypeID{1}, Return: 1, Variadic: true},
	}}
	expr := Expr{Kind: ExprCallClosure, Type: 1, Args: []Expr{{Kind: ExprLoadLocal, Type: 3, Payload: &LocalExprPayload{Local: 0}}}, Payload: &CallExprPayload{Spread: &SpreadExprPayload{Element: 1, Callable: 4}}}
	if err := validateTailSpread(program, expr); err == nil {
		t.Fatal("generic-dependent spread element passed AIR validation")
	}
}

func TestValidateRejectsInvalidExprInMatchArm(t *testing.T) {
	program := &Program{
		Modules: []Module{{ID: 0, Path: "main"}},
		Types:   []TypeInfo{{ID: 1, Kind: TypeVoid, Name: "Void"}},
		Functions: []Function{{
			ID:        0,
			Module:    0,
			Name:      "main",
			Signature: Signature{Return: 1},
			Body: Block{Stmts: []Stmt{{Kind: StmtExpr, Expr: &Expr{
				Kind: ExprMatch,
				Type: 1,
				Args: []Expr{{Kind: ExprConstVoid, Type: 1}},
				Payload: &MatchExprPayload{
					Vars: []MatchVar{{Type: 1, Source: MatchVarSubject}},
					Tree: Decision{Kind: DecisionRun, Arm: 0},
					Arms: []MatchArm{{
						Body: Block{Stmts: []Stmt{{Kind: StmtExpr, Expr: &Expr{
							Kind:    ExprLoadLocal,
							Type:    1,
							Payload: &LocalExprPayload{Local: 99},
						}}}},
					}},
				},
			}}}},
		}},
		Entry: 0,
	}

	if err := Validate(program); err == nil || !strings.Contains(err.Error(), "invalid local") {
		t.Fatalf("Validate error = %v, want invalid local in match arm", err)
	}
}

func TestValidateRejectsInvalidSelectArmOperand(t *testing.T) {
	program := &Program{
		Modules: []Module{{ID: 0, Path: "main"}},
		Types: []TypeInfo{
			{ID: 1, Kind: TypeVoid, Name: "Void"},
			{ID: 2, Kind: TypeChannel, Name: "Chan<Void>", Elem: 1},
		},
		Functions: []Function{{
			ID:        0,
			Module:    0,
			Name:      "main",
			Signature: Signature{Return: 1},
			Body: Block{Result: &Expr{
				Kind: ExprSelect,
				Type: 1,
				Payload: &SelectExprPayload{Cases: []SelectMatchCase{{
					Kind:    SelectArmRecv,
					Channel: &Expr{Kind: ExprLoadLocal, Type: 2, Payload: &LocalExprPayload{Local: 99}},
				}}},
			}},
		}},
		Entry: 0,
	}

	if err := Validate(program); err == nil || !strings.Contains(err.Error(), "invalid local") {
		t.Fatalf("Validate error = %v, want invalid local in select arm", err)
	}
}

func TestValidateRejectsMutableReferenceWithoutMode(t *testing.T) {
	program := &Program{
		Types: []TypeInfo{
			{ID: 1, Kind: TypeInt, Name: "Int"},
			{ID: 2, Kind: TypeReference, Name: "mut Int", Elem: 1},
		},
		Functions: []Function{{
			ID:        0,
			Name:      "main",
			Signature: Signature{Return: 1},
			Body: Block{Result: &Expr{
				Kind:    ExprMutRef,
				Type:    2,
				Target:  &Expr{Kind: ExprConstInt, Type: 1, Payload: &TextExprPayload{Value: "1"}},
				Payload: &ReferenceExprPayload{},
			}},
		}},
		Entry: 0,
	}
	if err := Validate(program); err == nil {
		t.Fatalf("Validate succeeded, want invalid reference mode error")
	}
}

func checkedModuleWithPath(t *testing.T, modulePath string, input string) checker.Module {
	t.Helper()
	result := parse.Parse([]byte(input), modulePath+".ard")
	if len(result.Errors) > 0 {
		t.Fatalf("parse error: %s", result.Errors[0].Message)
	}
	c := checker.New(modulePath+".ard", result.Program, nil, checker.CheckOptions{ModulePath: modulePath})
	c.Check()
	if c.HasErrors() {
		t.Fatalf("checker diagnostics: %v", c.Diagnostics())
	}
	return c.Module()
}

func TestLowerPreservesRequiredGoInterfaceMethodName(t *testing.T) {
	program := lowerSource(t, `
		use go:fmt

		struct Label {
			value: $T,
		}

		impl fmt::Stringer for Label {
			fn string() Str { "label" }
		}
	`)
	for _, fn := range program.Functions {
		if fn.MethodName == "string" {
			if fn.RequiredGoMethodName != "String" {
				t.Fatalf("required Go method = %q, want String", fn.RequiredGoMethodName)
			}
			return
		}
	}
	t.Fatal("lowered program missing Stringer method")
}

func lowerSource(t *testing.T, input string) *Program {
	t.Helper()
	result := parse.Parse([]byte(input), "test.ard")
	if len(result.Errors) > 0 {
		t.Fatalf("parse error: %s", result.Errors[0].Message)
	}
	c := checker.New("test.ard", result.Program, nil)
	c.Check()
	if c.HasErrors() {
		t.Fatalf("checker diagnostics: %v", c.Diagnostics())
	}
	program, err := Lower(c.Module())
	if err != nil {
		t.Fatalf("lower error: %v", err)
	}
	return program
}

func lowerProjectSource(t *testing.T, root string, input string) *Program {
	t.Helper()
	result := parse.Parse([]byte(input), filepath.Join(root, "main.ard"))
	if len(result.Errors) > 0 {
		t.Fatalf("parse error: %s", result.Errors[0].Message)
	}
	resolver, err := checker.NewModuleResolver(root)
	if err != nil {
		t.Fatal(err)
	}
	c := checker.New("main.ard", result.Program, resolver)
	c.Check()
	if c.HasErrors() {
		t.Fatalf("checker diagnostics: %v", c.Diagnostics())
	}
	program, err := Lower(c.Module())
	if err != nil {
		t.Fatalf("lower error: %v", err)
	}
	return program
}

func lowerSourceWithTests(t *testing.T, input string) *Program {
	t.Helper()
	result := parse.Parse([]byte(input), "test.ard")
	if len(result.Errors) > 0 {
		t.Fatalf("parse error: %s", result.Errors[0].Message)
	}
	c := checker.New("test.ard", result.Program, nil)
	c.Check()
	if c.HasErrors() {
		t.Fatalf("checker diagnostics: %v", c.Diagnostics())
	}
	program, err := LowerWithTests(c.Module())
	if err != nil {
		t.Fatalf("lower error: %v", err)
	}
	return program
}

func findFunction(t *testing.T, program *Program, name string) Function {
	t.Helper()
	for _, fn := range program.Functions {
		if fn.Name == name {
			return fn
		}
	}
	t.Fatalf("function %s not found", name)
	return Function{}
}

func containsExprKind(expr *Expr, kind ExprKind) bool {
	if expr == nil {
		return false
	}
	if expr.Kind == kind {
		return true
	}
	if containsExprKind(expr.Target, kind) {
		return true
	}
	for i := range expr.Args {
		if containsExprKind(&expr.Args[i], kind) {
			return true
		}
	}
	if payload := expr.BinaryPayload(); payload != nil {
		return containsExprKind(payload.Left, kind) || containsExprKind(payload.Right, kind)
	}
	if payload := expr.IfPayload(); payload != nil {
		return containsExprKind(payload.Condition, kind) || containsExprKind(payload.Then.Result, kind) || containsExprKind(payload.Else.Result, kind)
	}
	return false
}

func findType(t *testing.T, program *Program, name string) TypeInfo {
	t.Helper()
	for _, typ := range program.Types {
		if typ.Name == name {
			return typ
		}
	}
	t.Fatalf("type %s not found", name)
	return TypeInfo{}
}

func typeKind(t *testing.T, program *Program, id TypeID) TypeKind {
	t.Helper()
	return testTypeInfo(t, program, id).Kind
}

func testTypeInfo(t *testing.T, program *Program, id TypeID) TypeInfo {
	t.Helper()
	for _, typ := range program.Types {
		if typ.ID == id {
			return typ
		}
	}
	t.Fatalf("type id %d not found", id)
	return TypeInfo{}
}
func TestLowerImportedGenericStructReturnTypeWithTypeArg(t *testing.T) {
	lowerSource(t, `
use ard/list
fn run() {
  let p = list::partition([1, 2, 3], fn(x: Int) Bool { x > 1 })
}
fn main() { run() }
`)
}

func TestLowerReceiverGenericUsedOnlyInMethodBody(t *testing.T) {
	// A generic function called inside a generic method body forwards the
	// struct's type parameter abstractly; this must lower without trying to
	// monomorphize at an unbound type parameter.
	_ = lowerSource(t, `
		fn raw(key: Str) $T? { Maybe::new() }

		struct Box {
			item: $T
		}

		impl Box {
			fn has_raw() Bool {
				raw<$T>("x").is_some()
			}
		}

		fn main() Bool {
			let box = Box{item: 1}
			box.has_raw()
		}
	`)
}

func TestLowerGenericFunctionAdapterClosureCapturesSpecializedCallback(t *testing.T) {
	_ = lowerSource(t, `
		struct StateHandle { id: Int }
		struct BuildContextHandle { id: Int }
		struct BuildContext {}
		struct Widget {}

		struct State<$T> {
			handle: StateHandle,
		}

		fn stateful_raw_init_key(key: Str, init: fn(BuildContextHandle, StateHandle) $T, build: fn(BuildContextHandle, StateHandle) Widget) Widget {
			let handle = StateHandle{id: 0}
			let ctx = BuildContextHandle{id: 0}
			let _value = init(ctx, handle)
			build(ctx, handle)
		}

		fn stateful(key: Str, init: fn(BuildContext) $T, build: fn(BuildContext, State<$T>) Widget) Widget {
			stateful_raw_init_key(
				key: key,
				init: fn(_build_ctx: BuildContextHandle, _state_handle: StateHandle) $T {
					init(BuildContext{})
				},
				build: fn(_build_ctx: BuildContextHandle, state_handle: StateHandle) Widget {
					build(BuildContext{}, State{handle: state_handle})
				},
			)
		}

		struct One { n: Int }
		struct Two { s: Str }

		fn main() {
			let _ = stateful(
				key: "one",
				init: fn(_ctx: BuildContext) One { One{n: 1} },
				build: fn(_ctx: BuildContext, _state: State<One>) Widget { Widget{} },
			)
			let _ = stateful(
				key: "two",
				init: fn(_ctx: BuildContext) Two { Two{s: "two"} },
				build: fn(_ctx: BuildContext, _state: State<Two>) Widget { Widget{} },
			)
		}
	`)
}

// A dynamic type test applies only to Any or Go interface values and names a
// concrete foreign type (ADR 0042, ADR 0083).
func TestValidateRejectsForeignTypeTestOnStaticValue(t *testing.T) {
	program := &Program{
		Modules: []Module{{ID: 0, Path: "main"}},
		Types: []TypeInfo{
			{ID: 1, Kind: TypeVoid, Name: "Void"},
			{ID: 2, Kind: TypeInt, Name: "Int"},
		},
		Functions: []Function{{
			ID:        0,
			Module:    0,
			Name:      "main",
			Signature: Signature{Return: 1},
			Body: Block{Stmts: []Stmt{{Kind: StmtExpr, Expr: &Expr{
				Kind: ExprMatch,
				Type: 1,
				Args: []Expr{{Kind: ExprConstInt, Type: 2, Payload: &TextExprPayload{Value: "1"}}},
				Payload: &MatchExprPayload{
					Vars: []MatchVar{{Type: 2, Source: MatchVarSubject}},
					Tree: Decision{
						Kind:     DecisionSwitch,
						Var:      0,
						Cases:    []DecisionCase{{Test: MatchTest{Kind: MatchTestForeignType, Type: 2}, Then: Decision{Kind: DecisionRun, Arm: 0}}},
						Fallback: &Decision{Kind: DecisionRun, Arm: 0},
					},
					Arms: []MatchArm{{}},
				},
			}}}},
		}},
		Entry: 0,
	}

	if err := Validate(program); err == nil || !strings.Contains(err.Error(), "does not apply") {
		t.Fatalf("Validate error = %v, want a rejected dynamic type test", err)
	}
}

func TestLowerMaybeEqualityWithUntypedConstructor(t *testing.T) {
	program := lowerSource(t, `
		fn left_none(x: Str?) Bool { Maybe::new() != x }
		fn right_none(x: Str?) Bool { x != Maybe::new() }
		fn left_none_with_val() Bool { Maybe::new() == Maybe::new(1) }
	`)

	typeName := func(id TypeID) string {
		for _, info := range program.Types {
			if info.ID == id {
				return info.Name
			}
		}
		return ""
	}
	assertOperands := func(fnName string, wantKind ExprKind, wantType string) {
		t.Helper()
		for _, fn := range program.Functions {
			if fn.Name != fnName {
				continue
			}
			expr := fn.Body.Result
			if expr == nil || expr.Kind != wantKind {
				t.Fatalf("%s result = %#v, want %v", fnName, expr, wantKind)
			}
			payload, ok := expr.Payload.(*BinaryExprPayload)
			if !ok || payload == nil {
				t.Fatalf("%s result payload = %#v, want *BinaryExprPayload", fnName, expr.Payload)
			}
			leftType := typeName(payload.Left.Type)
			rightType := typeName(payload.Right.Type)
			if leftType != wantType || rightType != wantType {
				t.Fatalf("%s operand types = (%q, %q), want (%q, %q)", fnName, leftType, rightType, wantType, wantType)
			}
			return
		}
		t.Fatalf("missing lowered function %q", fnName)
	}

	assertOperands("left_none", ExprNotEq, "Str?")
	assertOperands("right_none", ExprNotEq, "Str?")
	assertOperands("left_none_with_val", ExprEq, "Int?")
}
