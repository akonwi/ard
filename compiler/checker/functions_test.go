package checker_test

import (
	"strings"
	"testing"

	"github.com/google/go-cmp/cmp"

	checker "github.com/akonwi/ard/compiler/checker"
	"github.com/akonwi/ard/compiler/parse"
)

func TestContextualReturnTypeInfersGenericCall(t *testing.T) {
	result := parse.Parse([]byte(`
		struct Key<$T> { marker: Bool }
		fn Key::new() Key<$T> { Key<$T>{marker: true} }
		fn main() {
			let key: Key<Str> = Key::new()
			let count: Key<Int> = Key::new()
		}
	`), "test.ard")
	if len(result.Errors) > 0 {
		t.Fatalf("parse errors: %v", result.Errors)
	}
	c := checker.New("test.ard", result.Program, nil)
	c.Check()
	if c.HasErrors() {
		t.Fatalf("checker diagnostics: %v", c.Diagnostics())
	}

	var original, mainFn *checker.FunctionDef
	for _, stmt := range c.Module().Program().Statements {
		fn, ok := stmt.Expr.(*checker.FunctionDef)
		if !ok {
			continue
		}
		switch fn.Name {
		case "Key::new":
			original = fn
		case "main":
			mainFn = fn
		}
	}
	if original == nil || mainFn == nil {
		t.Fatalf("functions = original:%v main:%v", original, mainFn)
	}
	if len(original.GenericBindings) != 0 {
		t.Fatalf("original bindings = %v, want none", original.GenericBindings)
	}
	definition := mainFn.Body.Stmts[0].Stmt.(*checker.VariableDef).Value.(*checker.FunctionCall).Signature()
	if got := definition.GenericBindings["T"]; got == nil || got.String() != "Str" {
		t.Fatalf("contextual binding T = %v, want Str", got)
	}
	if got := definition.ReturnType.String(); got != "Key<Str>" {
		t.Fatalf("call return type = %s, want Key<Str>", got)
	}
	second := mainFn.Body.Stmts[1].Stmt.(*checker.VariableDef).Value.(*checker.FunctionCall).Signature()
	if got := second.GenericBindings["T"]; got == nil || got.String() != "Int" {
		t.Fatalf("second contextual binding T = %v, want Int", got)
	}
	if definition == second {
		t.Fatal("distinct contextual specializations share a function definition")
	}
}

func TestParameterContextInfersNestedGenericCall(t *testing.T) {
	result := parse.Parse([]byte(`
		struct Key<$T> { marker: Bool }
		fn Key::new() Key<$T> { Key<$T>{marker: true} }
		fn consume(key: Key<Str>) {}
		fn main() {
			consume(Key::new())
		}
	`), "test.ard")
	if len(result.Errors) > 0 {
		t.Fatalf("parse errors: %v", result.Errors)
	}
	c := checker.New("test.ard", result.Program, nil)
	c.Check()
	if c.HasErrors() {
		t.Fatalf("checker diagnostics: %v", c.Diagnostics())
	}

	var mainFn *checker.FunctionDef
	for _, stmt := range c.Module().Program().Statements {
		if fn, ok := stmt.Expr.(*checker.FunctionDef); ok && fn.Name == "main" {
			mainFn = fn
			break
		}
	}
	if mainFn == nil {
		t.Fatal("main function not found")
	}
	outer := mainFn.Body.Stmts[0].Expr.(*checker.FunctionCall)
	inner := outer.Args[0].(*checker.FunctionCall)
	if got := inner.Signature().GenericBindings["T"]; got == nil || got.String() != "Str" {
		t.Fatalf("nested contextual binding T = %v, want Str", got)
	}
	if got := inner.Type().String(); got != "Key<Str>" {
		t.Fatalf("nested call type = %s, want Key<Str>", got)
	}
}

func TestContextualReturnFlowsThroughNestedGenericCalls(t *testing.T) {
	result := parse.Parse([]byte(`
		fn make() $T { panic("no value") }
		fn pass(value: $U) $U { value }
		fn main() {
			let value: Str = pass(make())
		}
	`), "test.ard")
	if len(result.Errors) > 0 {
		t.Fatalf("parse errors: %v", result.Errors)
	}
	c := checker.New("test.ard", result.Program, nil)
	c.Check()
	if c.HasErrors() {
		t.Fatalf("checker diagnostics: %v", c.Diagnostics())
	}
}

func TestUninferredNestedGenericCallIsRejectedByChecker(t *testing.T) {
	result := parse.Parse([]byte(`
		fn make() $T { panic("no value") }
		fn pass(value: $U) $U { value }
		fn main() {
			let value = pass(make())
		}
	`), "test.ard")
	if len(result.Errors) > 0 {
		t.Fatalf("parse errors: %v", result.Errors)
	}
	c := checker.New("test.ard", result.Program, nil)
	c.Check()
	if !c.HasErrors() {
		t.Fatal("checker succeeded; expected unresolved generic diagnostic")
	}
	if got := diagnosticsString(c.Diagnostics()); !strings.Contains(got, "Unresolved generic") {
		t.Fatalf("diagnostics = %v, want unresolved generic", c.Diagnostics())
	}
}

func TestUnspecializedGenericFunctionValueIsRejectedByChecker(t *testing.T) {
	result := parse.Parse([]byte(`
		fn identity(value: $T) $T { value }
		fn main() {
			let function = identity
		}
	`), "test.ard")
	if len(result.Errors) > 0 {
		t.Fatalf("parse errors: %v", result.Errors)
	}
	c := checker.New("test.ard", result.Program, nil)
	c.Check()
	if !c.HasErrors() {
		t.Fatal("checker succeeded; expected unresolved generic function value diagnostic")
	}
	if got := diagnosticsString(c.Diagnostics()); !strings.Contains(got, "Unresolved generic") {
		t.Fatalf("diagnostics = %v, want unresolved generic", c.Diagnostics())
	}
}

// Issue #593: a generic function reference is instantiated only from an
// expected function type that fixes every one of its type parameters.
func TestGenericFunctionValueWithoutFixingContextIsRejected(t *testing.T) {
	for _, tc := range []struct {
		name   string
		source string
	}{
		{"no expected type", `fn main() { let f = same }`},
		{"non-function expected type", `fn main() { let f: Any = same }`},
		{"function argument before the argument that fixes $A", `
			fn apply(f: fn($A) $A, x: $A) $A { f(x) }
			fn main() { let value = apply(same, 4) }`},
		{"return-only generic against an open callback return", `
			fn make() $T { panic("no value") }
			fn call(f: fn() $R) $R { f() }
			fn main() { let value = call(make) }`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			result := parse.Parse([]byte("fn same(x: $T) $T { x }\n"+tc.source), "test.ard")
			if len(result.Errors) > 0 {
				t.Fatalf("parse errors: %v", result.Errors)
			}
			c := checker.New("test.ard", result.Program, nil)
			c.Check()
			if got := diagnosticsString(c.Diagnostics()); !strings.Contains(got, "Unresolved generic") {
				t.Fatalf("diagnostics = %v, want unresolved generic", c.Diagnostics())
			}
		})
	}
}

// Issue #593: an expected function type that conflicts with the generic
// function's shape or bindings is a type mismatch, not an unresolved generic.
func TestGenericFunctionValueConflictingExpectedTypeIsMismatch(t *testing.T) {
	for _, tc := range []struct {
		name   string
		source string
		want   string
	}{
		{"return conflicts with parameter binding", `fn main() { let f: fn(Int) Str = same }`, "Expected fn(Int) Str, got fn(Int) Int"},
		{"parameter count", `fn main() { let f: fn(Int, Int) Int = same }`, "Expected fn(Int, Int) Int, got fn($T) $T"},
		{"conflicting parameters", `
			fn both(a: $T, b: $T) $T { a }
			fn main() { let f: fn(Int, Str) Int = both }`, "Type mismatch"},
		{"argument", `
			fn apply(f: fn(Int) Str, x: Int) Str { f(x) }
			fn main() { let value = apply(same, 4) }`, "Type mismatch"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			result := parse.Parse([]byte("fn same(x: $T) $T { x }\n"+tc.source), "test.ard")
			if len(result.Errors) > 0 {
				t.Fatalf("parse errors: %v", result.Errors)
			}
			c := checker.New("test.ard", result.Program, nil)
			c.Check()
			got := diagnosticsString(c.Diagnostics())
			if !strings.Contains(got, tc.want) || strings.Contains(got, "Unresolved generic") {
				t.Fatalf("diagnostics = %v, want %q and no unresolved generic", c.Diagnostics(), tc.want)
			}
		})
	}
}

func TestExpectedContextPreviewPreservesEarlierArgumentBindings(t *testing.T) {
	result := parse.Parse([]byte(`
		fn make_callback() fn($X) $Y { panic("no callback") }
		fn apply(seed: $T, callback: fn($T) $U) $U { callback(seed) }
		fn main() {
			let result: Str = apply(1, make_callback())
		}
	`), "test.ard")
	if len(result.Errors) > 0 {
		t.Fatalf("parse errors: %v", result.Errors)
	}
	c := checker.New("test.ard", result.Program, nil)
	c.Check()
	if c.HasErrors() {
		t.Fatalf("checker diagnostics: %v", c.Diagnostics())
	}
}

func TestForwardGenericCallRequiresCompleteInference(t *testing.T) {
	result := parse.Parse([]byte(`
		let value = make()
		fn make() $T { panic("no value") }
	`), "test.ard")
	if len(result.Errors) > 0 {
		t.Fatalf("parse errors: %v", result.Errors)
	}
	c := checker.New("test.ard", result.Program, nil)
	c.Check()
	if !c.HasErrors() || !strings.Contains(diagnosticsString(c.Diagnostics()), "Unresolved generic") {
		t.Fatalf("diagnostics = %v, want unresolved generic", c.Diagnostics())
	}
}

func TestForwardFunctionNamedAndThenDoesNotUseBuiltinFallback(t *testing.T) {
	result := parse.Parse([]byte(`
		let value = and_then()
		fn and_then() $T { panic("no value") }
	`), "test.ard")
	if len(result.Errors) > 0 {
		t.Fatalf("parse errors: %v", result.Errors)
	}
	c := checker.New("test.ard", result.Program, nil)
	c.Check()
	if !c.HasErrors() || !strings.Contains(diagnosticsString(c.Diagnostics()), "Unresolved generic") {
		t.Fatalf("diagnostics = %v, want unresolved generic", c.Diagnostics())
	}
}

func TestForwardGenericFunctionValueIsRejected(t *testing.T) {
	result := parse.Parse([]byte(`
		let function = identity
		fn identity(value: $T) $T { value }
	`), "test.ard")
	if len(result.Errors) > 0 {
		t.Fatalf("parse errors: %v", result.Errors)
	}
	c := checker.New("test.ard", result.Program, nil)
	c.Check()
	if !c.HasErrors() || !strings.Contains(diagnosticsString(c.Diagnostics()), "Unresolved generic") {
		t.Fatalf("diagnostics = %v, want unresolved generic", c.Diagnostics())
	}
}

func TestGenericMaybeCoercionBindsInnerTypeBeforeWrapping(t *testing.T) {
	result := parse.Parse([]byte(`
		fn take(value: $T?) $T? { value }
		fn main() { let value = take(1) }
	`), "test.ard")
	if len(result.Errors) > 0 {
		t.Fatalf("parse errors: %v", result.Errors)
	}
	c := checker.New("test.ard", result.Program, nil)
	c.Check()
	if c.HasErrors() {
		t.Fatalf("checker diagnostics: %v", c.Diagnostics())
	}
}

func TestDirectlyAnnotatedResultConstructorCarriesResolvedTypeIntoCheckedProgram(t *testing.T) {
	result := parse.Parse([]byte(`
		fn main() {
			let ok_value: Void!Error = Result::ok(())
			let err_value: Int!Void = Result::err(())
		}
	`), "test.ard")
	if len(result.Errors) > 0 {
		t.Fatalf("parse errors: %v", result.Errors)
	}
	c := checker.New("test.ard", result.Program, nil)
	c.Check()
	if c.HasErrors() {
		t.Fatalf("checker diagnostics: %v", c.Diagnostics())
	}

	main, ok := c.Module().Program().Statements[0].Expr.(*checker.FunctionDef)
	if !ok {
		t.Fatalf("main declaration = %T", c.Module().Program().Statements[0].Expr)
	}
	want := []string{"Void!Error", "Int!Void"}
	for index, wantType := range want {
		definition, ok := main.Body.Stmts[index].Stmt.(*checker.VariableDef)
		if !ok {
			t.Fatalf("statement %d = %T, want variable definition", index, main.Body.Stmts[index].Stmt)
		}
		call, ok := definition.Value.(*checker.ModuleFunctionCall)
		if !ok {
			t.Fatalf("initializer %d = %T, want Result constructor call", index, definition.Value)
		}
		if got := definition.Type().String(); got != wantType {
			t.Fatalf("binding %d type = %q, want %q", index, got, wantType)
		}
		if got := call.Type().String(); got != wantType {
			t.Fatalf("constructor %d type = %q, want resolved %q", index, got, wantType)
		}
		resultType, ok := call.Type().(*checker.Result)
		if !ok {
			t.Fatalf("constructor %d type = %T, want Result", index, call.Type())
		}
		if _, unresolved := resultType.Val().(*checker.TypeVar); unresolved {
			t.Fatalf("constructor %d success type remains an inference variable", index)
		}
		if _, unresolved := resultType.Err().(*checker.TypeVar); unresolved {
			t.Fatalf("constructor %d error type remains an inference variable", index)
		}
	}
}

func TestCheckedProgramTypeBoundaryCharacterization(t *testing.T) {
	t.Run("joined Result branches retain resolved bindings", func(t *testing.T) {
		result := parse.Parse([]byte(`
			fn pick(flag: Bool) Int!Str {
				let value = match flag {
					true => Result::ok(1),
					false => Result::err("bad"),
				}
				value
			}
		`), "test.ard")
		if len(result.Errors) > 0 {
			t.Fatalf("parse errors: %v", result.Errors)
		}
		c := checker.New("test.ard", result.Program, nil)
		c.Check()
		if c.HasErrors() {
			t.Fatalf("checker diagnostics: %v", c.Diagnostics())
		}

		pick := c.Module().Program().Statements[0].Expr.(*checker.FunctionDef)
		definition := pick.Body.Stmts[0].Stmt.(*checker.VariableDef)
		match := definition.Value.(*checker.PatternMatch)
		if got := match.Type().String(); got != "Int!Str" {
			t.Fatalf("match type = %q, want Int!Str", got)
		}
		branches := []*checker.Block{match.Arms[0].Body, match.Arms[1].Body}
		for index, branch := range branches {
			call := branch.Stmts[0].Expr.(*checker.ModuleFunctionCall)
			resultType := call.Type().(*checker.Result)
			if got := resolvedCheckerType(resultType.Val()).String(); got != "Int" {
				t.Fatalf("branch %d resolved success type = %q, want Int", index, got)
			}
			if got := resolvedCheckerType(resultType.Err()).String(); got != "Str" {
				t.Fatalf("branch %d resolved error type = %q, want Str", index, got)
			}
		}
	})

	t.Run("generic definitions retain declaration parameters", func(t *testing.T) {
		result := parse.Parse([]byte(`fn identity(value: $T) $T { value }`), "test.ard")
		if len(result.Errors) > 0 {
			t.Fatalf("parse errors: %v", result.Errors)
		}
		c := checker.New("test.ard", result.Program, nil)
		c.Check()
		if c.HasErrors() {
			t.Fatalf("checker diagnostics: %v", c.Diagnostics())
		}
		identity := c.Module().Program().Statements[0].Expr.(*checker.FunctionDef)
		parameter, ok := identity.Parameters[0].Type.(*checker.TypeVar)
		if !ok || parameter.Name() != "T" || parameter.Actual() != nil {
			t.Fatalf("generic parameter = %#v, want unresolved declaration-owned $T", identity.Parameters[0].Type)
		}
	})

	t.Run("discarded final value keeps expression type", func(t *testing.T) {
		result := parse.Parse([]byte(`fn main() { 1 }`), "test.ard")
		if len(result.Errors) > 0 {
			t.Fatalf("parse errors: %v", result.Errors)
		}
		c := checker.New("test.ard", result.Program, nil)
		c.Check()
		if c.HasErrors() {
			t.Fatalf("checker diagnostics: %v", c.Diagnostics())
		}
		main := c.Module().Program().Statements[0].Expr.(*checker.FunctionDef)
		if !main.Body.DiscardFinalValue || main.Body.Type() != checker.Void {
			t.Fatalf("main body = %#v, want discarded Void block", main.Body)
		}
		if got := main.Body.Stmts[0].Expr.Type().String(); got != "Int" {
			t.Fatalf("discarded expression type = %q, want Int", got)
		}
	})

	t.Run("panic has an explicit non-returning type", func(t *testing.T) {
		result := parse.Parse([]byte(`fn fail() Int { panic("stop") }`), "test.ard")
		if len(result.Errors) > 0 {
			t.Fatalf("parse errors: %v", result.Errors)
		}
		c := checker.New("test.ard", result.Program, nil)
		c.Check()
		if c.HasErrors() {
			t.Fatalf("checker diagnostics: %v", c.Diagnostics())
		}
		fail := c.Module().Program().Statements[0].Expr.(*checker.FunctionDef)
		coercion, ok := fail.Body.Stmts[0].Expr.(*checker.NeverCoercion)
		if !ok || coercion.Type() != checker.Int || !checker.IsNever(coercion.Value.Type()) {
			t.Fatalf("panic result = %#v, want Never coerced to expected Int", fail.Body.Stmts[0].Expr)
		}
	})
}

func resolvedCheckerType(t checker.Type) checker.Type {
	for {
		typeVar, ok := t.(*checker.TypeVar)
		if !ok || typeVar.Actual() == nil {
			return t
		}
		t = typeVar.Actual()
	}
}

func TestErasedResultConstructorPreservesDeclarationGenerics(t *testing.T) {
	result := parse.Parse([]byte(`
		fn inspect(value: $T) Bool { Result::ok(value).is_ok() }
		fn identity(value: $T) $T { Result::ok(value).expect("value") }
		fn consume(value: $T) { Result::ok(value) }
		fn main() {
			let inspected = inspect(1)
			let identified: Int = identity(1)
			consume(1)
		}
	`), "test.ard")
	if len(result.Errors) > 0 {
		t.Fatalf("parse errors: %v", result.Errors)
	}
	c := checker.New("test.ard", result.Program, nil)
	c.Check()
	if c.HasErrors() {
		t.Fatalf("checker diagnostics: %v", c.Diagnostics())
	}
	for index, name := range []string{"inspect", "identity", "consume"} {
		function := c.Module().Program().Statements[index].Expr.(*checker.FunctionDef)
		if _, ok := function.Parameters[0].Type.(*checker.TypeVar); !ok || function.Parameters[0].Type.String() != "$T" {
			t.Fatalf("%s parameter type = %#v, want preserved declaration generic $T", name, function.Parameters[0].Type)
		}
	}
}

func TestNeverLoopConditionIsRejectedBeforeLowering(t *testing.T) {
	result := parse.Parse([]byte(`fn main() { while panic("stop") { () } }`), "test.ard")
	if len(result.Errors) > 0 {
		t.Fatalf("parse errors: %v", result.Errors)
	}
	c := checker.New("test.ard", result.Program, nil)
	c.Check()
	if !c.HasErrors() || !strings.Contains(diagnosticsString(c.Diagnostics()), "While loop condition must be a boolean expression") {
		t.Fatalf("checker diagnostics = %v, want non-boolean loop condition", c.Diagnostics())
	}
}

func TestErasedConstructorComponentsResolveBeforeAIR(t *testing.T) {
	result := parse.Parse([]byte(`
		fn maybe_none() Bool { Maybe::new().is_none() }
		fn result_ok() Bool { Result::ok(1).is_ok() }
		fn result_err() Bool { Result::err("bad").is_err() }
		fn result_match() Int {
			match Result::ok(1) {
				ok => ok,
				err => 0,
			}
		}
	`), "test.ard")
	if len(result.Errors) > 0 {
		t.Fatalf("parse errors: %v", result.Errors)
	}
	c := checker.New("test.ard", result.Program, nil)
	c.Check()
	if c.HasErrors() {
		t.Fatalf("checker diagnostics: %v", c.Diagnostics())
	}

	statements := c.Module().Program().Statements
	maybeMethod := statements[0].Expr.(*checker.FunctionDef).Body.Stmts[0].Expr.(*checker.MaybeMethod)
	maybeType := maybeMethod.Subject.Type().(*checker.Maybe)
	if got := resolvedCheckerType(maybeType.Of()); got != checker.Void {
		t.Fatalf("Maybe::new erased element = %s, want concrete Void", got)
	}

	resultDefaults := []struct {
		statement int
		value     checker.Type
		err       checker.Type
	}{
		{statement: 1, value: checker.Int, err: checker.Void},
		{statement: 2, value: checker.Void, err: checker.Str},
	}
	for _, expected := range resultDefaults {
		method := statements[expected.statement].Expr.(*checker.FunctionDef).Body.Stmts[0].Expr.(*checker.ResultMethod)
		resultType := method.Subject.Type().(*checker.Result)
		if got := resolvedCheckerType(resultType.Val()); got != expected.value {
			t.Fatalf("Result method %d success type = %s, want %s", expected.statement, got, expected.value)
		}
		if got := resolvedCheckerType(resultType.Err()); got != expected.err {
			t.Fatalf("Result method %d error type = %s, want %s", expected.statement, got, expected.err)
		}
	}

	match := statements[3].Expr.(*checker.FunctionDef).Body.Stmts[0].Expr.(*checker.PatternMatch)
	matchType := match.Subject.Type().(*checker.Result)
	if got := resolvedCheckerType(matchType.Err()); got != checker.Void {
		t.Fatalf("Result match erased error = %s, want concrete Void", got)
	}
}

func TestIncompleteBuiltinConstructorsAreRejected(t *testing.T) {
	for _, source := range []string{
		`let value = Maybe::new()`,
		`let result = Result::ok(1)`,
		`let result = Result::err("no")`,
		`let channel = Chan::new()`,
		`fn identity(value: $T) $T { value }
		 let value = identity(panic("no value"))`,
		`struct Marker<$T> { value: Int }
		 let value = Result::ok(Marker{value: 1}).expect("value")`,
	} {
		result := parse.Parse([]byte(source), "test.ard")
		if len(result.Errors) > 0 {
			t.Fatalf("parse errors for %q: %v", source, result.Errors)
		}
		c := checker.New("test.ard", result.Program, nil)
		c.Check()
		if !c.HasErrors() || !strings.Contains(diagnosticsString(c.Diagnostics()), "Unresolved generic") {
			t.Fatalf("diagnostics for %q = %v, want unresolved generic", source, c.Diagnostics())
		}
	}
}

func TestTrySuppliesFunctionErrorContextToResultConstructor(t *testing.T) {
	result := parse.Parse([]byte(`
		fn work() Int!Str {
			let value = try Result::ok(1)
			Result::ok(value)
		}
	`), "test.ard")
	if len(result.Errors) > 0 {
		t.Fatalf("parse errors: %v", result.Errors)
	}
	c := checker.New("test.ard", result.Program, nil)
	c.Check()
	if c.HasErrors() {
		t.Fatalf("checker diagnostics: %v", c.Diagnostics())
	}
}

func TestFunctionReturnContextInfersGenericCall(t *testing.T) {
	result := parse.Parse([]byte(`
		fn make() $T { panic("no value") }
		fn helper() Str { make() }
	`), "test.ard")
	if len(result.Errors) > 0 {
		t.Fatalf("parse errors: %v", result.Errors)
	}
	c := checker.New("test.ard", result.Program, nil)
	c.Check()
	if c.HasErrors() {
		t.Fatalf("checker diagnostics: %v", c.Diagnostics())
	}
}

func TestLaterArgumentDoesNotContextualizeEarlierGenericCall(t *testing.T) {
	result := parse.Parse([]byte(`
		fn make() $T { panic("no value") }
		fn choose(first: $T, second: $T) $T { first }
		fn main() { let value = choose(make(), 1) }
	`), "test.ard")
	if len(result.Errors) > 0 {
		t.Fatalf("parse errors: %v", result.Errors)
	}
	c := checker.New("test.ard", result.Program, nil)
	c.Check()
	if !c.HasErrors() || !strings.Contains(diagnosticsString(c.Diagnostics()), "Unresolved generic") {
		t.Fatalf("diagnostics = %v, want unresolved generic", c.Diagnostics())
	}
}

func TestNestedCallUsesConcretePartsOfPartiallyGenericContext(t *testing.T) {
	result := parse.Parse([]byte(`
		struct Pair<$A, $B> { first: $A, second: $B }
		fn make(second: $B) Pair<$A, $B> { panic("no pair") }
		fn consume(pair: Pair<Int, $U>) {}
		fn main() { consume(make("value")) }
	`), "test.ard")
	if len(result.Errors) > 0 {
		t.Fatalf("parse errors: %v", result.Errors)
	}
	c := checker.New("test.ard", result.Program, nil)
	c.Check()
	if c.HasErrors() {
		t.Fatalf("checker diagnostics: %v", c.Diagnostics())
	}
}

func TestGenericShapeInferenceAndCallbackMetadata(t *testing.T) {
	tests := []struct {
		name      string
		source    string
		wantError bool
	}{
		{
			name: "fixed array",
			source: `fn accept(values: [$T; 2]) {}
				fn main() { accept([1, 2]) }`,
		},
		{
			name: "map",
			source: `fn accept(values: [$K: $V]) {}
				fn main() { accept(["one": 1]) }`,
		},
		{
			name: "callback mutability mismatch",
			source: `fn apply(callback: fn($T) Int) {}
				fn main() {
					let callback: fn(&mut Int) Int = fn(value: &mut Int) Int { value }
					apply(callback)
				}`,
			wantError: true,
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			result := parse.Parse([]byte(tt.source), "test.ard")
			if len(result.Errors) > 0 {
				t.Fatalf("parse errors: %v", result.Errors)
			}
			c := checker.New("test.ard", result.Program, nil)
			c.Check()
			if tt.wantError && !c.HasErrors() {
				t.Fatal("checker succeeded; expected callback metadata mismatch")
			}
			if !tt.wantError && c.HasErrors() {
				t.Fatalf("checker diagnostics: %v", c.Diagnostics())
			}
		})
	}
}

func TestMaybeNewContextualizesItsArgument(t *testing.T) {
	for _, source := range []string{
		`let first: [Str]? = Maybe::new([])`,
		`let second = Maybe::new<[Str]>([])`,
	} {
		result := parse.Parse([]byte(source), "test.ard")
		if len(result.Errors) > 0 {
			t.Fatalf("parse errors for %q: %v", source, result.Errors)
		}
		c := checker.New("test.ard", result.Program, nil)
		c.Check()
		if c.HasErrors() {
			t.Fatalf("checker diagnostics for %q: %v", source, c.Diagnostics())
		}
	}
}

func TestNamedArgumentsRefineGenericsInSourceOrder(t *testing.T) {
	result := parse.Parse([]byte(`
		fn apply(callback: fn($T) Int, value: $T) Int { callback(value) }
		fn main() Int { apply(value: 1, callback: fn(x) { x + 1 }) }
	`), "test.ard")
	if len(result.Errors) > 0 {
		t.Fatalf("parse errors: %v", result.Errors)
	}
	c := checker.New("test.ard", result.Program, nil)
	c.Check()
	if c.HasErrors() {
		t.Fatalf("checker diagnostics: %v", c.Diagnostics())
	}
}

// A call records the order its arguments are written in when named arguments
// change it from parameter order (#576): positional arguments first, then the
// named ones as written, then the omitted parameters.
func TestNamedArgumentsRecordWrittenOrder(t *testing.T) {
	result := parse.Parse([]byte(`
		fn take(a: Int, b: Int, c: Int?) Int { a + b }
		fn main() {
			take(1, 2, 3)
			take(a: 1, b: 2)
			take(1, c: 3, b: 2)
			take(b: 2, a: 1)
			take(c: 3, b: 2, a: 1)
		}
	`), "test.ard")
	if len(result.Errors) > 0 {
		t.Fatalf("parse errors: %v", result.Errors)
	}
	c := checker.New("test.ard", result.Program, nil)
	c.Check()
	if c.HasErrors() {
		t.Fatalf("checker diagnostics: %v", c.Diagnostics())
	}
	want := [][]int{nil, nil, {0, 2, 1}, {1, 0, 2}, {2, 1, 0}}
	var got [][]int
	for _, statement := range checker.UnwrapStatementRuns(c.Module().Program().Statements) {
		main, ok := statement.Expr.(*checker.FunctionDef)
		if !ok || main.Name != "main" {
			continue
		}
		for _, inner := range main.Body.Stmts {
			if call, ok := inner.Expr.(*checker.FunctionCall); ok {
				got = append(got, call.ArgOrder)
			}
		}
	}
	if diff := cmp.Diff(want, got); diff != "" {
		t.Fatalf("argument orders (-want +got):\n%s", diff)
	}
}

func TestNamedArgumentsDoNotUseLaterEvidence(t *testing.T) {
	result := parse.Parse([]byte(`
		fn apply(value: $T, callback: fn($T) Int) Int { callback(value) }
		fn main() Int { apply(callback: fn(x) { x + 1 }, value: 1) }
	`), "test.ard")
	if len(result.Errors) > 0 {
		t.Fatalf("parse errors: %v", result.Errors)
	}
	c := checker.New("test.ard", result.Program, nil)
	c.Check()
	if !c.HasErrors() {
		t.Fatal("checker succeeded; later named argument must not contextualize earlier callback")
	}
}

func TestExplicitTypeArgumentsContextualizeEmptyCollections(t *testing.T) {
	result := parse.Parse([]byte(`
		fn collect(values: [$T]) [$T] { values }
		fn main() {
			let values = collect<Str>([])
		}
	`), "test.ard")
	if len(result.Errors) > 0 {
		t.Fatalf("parse errors: %v", result.Errors)
	}
	c := checker.New("test.ard", result.Program, nil)
	c.Check()
	if c.HasErrors() {
		t.Fatalf("checker diagnostics: %v", c.Diagnostics())
	}
}

func TestContextualReturnTypeDoesNotOverrideArgumentInference(t *testing.T) {
	result := parse.Parse([]byte(`
		fn identity(value: $T) $T { value }
		fn main() {
			let value: Str = identity(1)
		}
	`), "test.ard")
	if len(result.Errors) > 0 {
		t.Fatalf("parse errors: %v", result.Errors)
	}
	c := checker.New("test.ard", result.Program, nil)
	c.Check()
	if !c.HasErrors() {
		t.Fatal("checker succeeded; expected Int versus Str mismatch")
	}
	if got := diagnosticsString(c.Diagnostics()); !strings.Contains(got, "Str") || !strings.Contains(got, "Int") {
		t.Fatalf("diagnostics = %v, want Str versus Int mismatch", c.Diagnostics())
	}
}

// A method call on a parameter whose type did not resolve neither panics nor
// reports more than the type: the type is the error.
func TestUnknownParameterTypeMethodLookupReportsOnlyTheType(t *testing.T) {
	result := parse.Parse([]byte(strings.Join([]string{
		`fn stringify(x: Missing) Str {`,
		`  x.to_str()`,
		`}`,
	}, "\n")), "test.ard")
	if len(result.Errors) > 0 {
		t.Fatalf("Parse errors: %v", result.Errors[0].Message)
	}

	c := checker.New("test.ard", result.Program, nil)
	defer func() {
		if r := recover(); r != nil {
			t.Fatalf("checker panicked for method lookup on unresolved type: %v", r)
		}
	}()
	c.Check()

	diagnostics := diagnosticsString(c.Diagnostics())
	if !strings.Contains(diagnostics, "Unrecognized type: Missing") {
		t.Fatalf("diagnostics = %v, want unrecognized type diagnostic", c.Diagnostics())
	}
	if len(c.Diagnostics()) != 1 {
		t.Fatalf("diagnostics = %v, want only the unrecognized type", c.Diagnostics())
	}
}
func TestFunctions(t *testing.T) {
	run(t, []test{
		{
			name: "Calling empty function",
			input: strings.Join(
				[]string{
					`fn noop() {}`,
					`noop()`,
				},
				"\n",
			),
			output: &checker.Program{
				Statements: []checker.Statement{
					{
						Expr: &checker.FunctionDef{
							Name:       "noop",
							Parameters: []checker.Parameter{},
							ReturnType: checker.Void,
							Body: &checker.Block{
								Stmts: []checker.Statement{},
							},
						},
					},
					{
						Expr: &checker.FunctionCall{
							Name: "noop",
							Args: []checker.Expression{},
						},
					},
				},
			},
		},
		{
			name: "Calling function with parameters",
			input: strings.Join(
				[]string{
					`fn add(a: Int, b: Int) {}`,
					`add(1, 2)`,
				},
				"\n",
			),
			output: &checker.Program{
				Statements: []checker.Statement{
					{
						Expr: &checker.FunctionDef{
							Name: "add",
							Parameters: []checker.Parameter{
								{Name: "a", Type: checker.Int, Mutable: false},
								{Name: "b", Type: checker.Int, Mutable: false},
							},
							ReturnType: checker.Void,
							Body: &checker.Block{
								Stmts: []checker.Statement{},
							},
						},
					},
					{
						Expr: &checker.FunctionCall{
							Name: "add",
							Args: []checker.Expression{
								&checker.IntLiteral{Value: 1},
								&checker.IntLiteral{Value: 2},
							},
						},
					},
				},
			},
		},
		{
			name: "Mutable parameters",
			input: strings.Join(
				[]string{
					`fn update(value: &mut Int) {}`,
				},
				"\n",
			),
			output: &checker.Program{
				Statements: []checker.Statement{
					{
						Expr: &checker.FunctionDef{
							Name: "update",
							Parameters: []checker.Parameter{
								// A `mut T` parameter stores a first-class
								// reference type (ADR 0057).
								{Name: "value", Type: checker.MakeMutableRef(checker.Int), Mutable: true},
							},
							ReturnType: checker.Void,
							Body: &checker.Block{
								Stmts: []checker.Statement{},
							},
						},
					},
				},
			},
		},
		{
			name: "Functions should return the declared return type",
			input: strings.Join(
				[]string{
					`fn add(a: Int, b: Int) Int { false }`,
				},
				"\n",
			),
			diagnostics: []checker.Diagnostic{
				{Kind: checker.Error, Message: "Type mismatch: Expected Int, got Bool"},
			},
		},
		{
			name: "A functiton with a declared return type should have a final expression that satisfies it",
			input: strings.Join(
				[]string{
					`fn add(a: Int, b: Int) Void!Bool {
						let foo = false
					}`,
				},
				"\n",
			),
			diagnostics: []checker.Diagnostic{
				{Kind: checker.Error, Message: "Type mismatch: Expected Void!Bool, got Void"},
			},
		},
		{
			name: "Functions can declare Void in return type",
			input: strings.Join(
				[]string{
					`fn no_return() Void { true }`,
					`fn void_ok() Void!Bool { Result::err(true) }`,
				},
				"\n",
			),
			diagnostics: []checker.Diagnostic{},
		},
		{
			name: "Type mismatch in function arguments",
			input: strings.Join(
				[]string{
					`fn greet(name: Str) {}`,
					`greet(42)`,
				},
				"\n",
			),
			diagnostics: []checker.Diagnostic{
				{Kind: checker.Error, Message: "Type mismatch: Expected Str, got Int"},
			},
		},
		{
			name: "Incorrect number of arguments",
			input: strings.Join(
				[]string{
					`fn add(a: Int, b: Int) {}`,
					`add(1)`,
				},
				"\n",
			),
			diagnostics: []checker.Diagnostic{
				{Kind: checker.Error, Message: "missing argument for parameter: b"},
			},
		},
		{
			name: "Reports all callsites with too many arguments",
			input: strings.Join(
				[]string{
					`fn read_move() Int { 1 }`,
					`fn main() {`,
					`  let player = "X"`,
					`  mut move = read_move(player)`,
					`  while move < 0 {`,
					`    move = read_move(player)`,
					`  }`,
					`  while move < 9 {`,
					`    move = read_move(player)`,
					`  }`,
					`}`,
				},
				"\n",
			),
			diagnostics: []checker.Diagnostic{
				{Kind: checker.Error, Message: "Incorrect number of arguments: Expected 0, got 1"},
				{Kind: checker.Error, Message: "Incorrect number of arguments: Expected 0, got 1"},
				{Kind: checker.Error, Message: "Incorrect number of arguments: Expected 0, got 1"},
			},
		},
	})
}
func TestTestFunctions(t *testing.T) {
	t.Run("marks valid test functions", func(t *testing.T) {
		result := parse.Parse([]byte(`test fn works() Void!Str { Result::ok(()) }`), "test.ard")
		if len(result.Errors) > 0 {
			t.Fatalf("Parse errors: %v", result.Errors[0].Message)
		}

		c := checker.New("test.ard", result.Program, nil)
		c.Check()
		if c.HasErrors() {
			t.Fatalf("Diagnostics found: %v", c.Diagnostics())
		}

		fn, ok := c.Module().Program().Statements[0].Expr.(*checker.FunctionDef)
		if !ok {
			t.Fatalf("Expected first statement to be a function definition, got %T", c.Module().Program().Statements[0].Expr)
		}
		if !fn.IsTest {
			t.Fatalf("Expected function to be marked as test")
		}
	})

	run(t, []test{
		{
			name:  "test functions must not take parameters",
			input: `test fn invalid(name: Str) Void!Str { Result::ok(()) }`,
			diagnostics: []checker.Diagnostic{
				{Kind: checker.Error, Message: "test functions must not take parameters"},
			},
		},
		{
			name:  "test functions must return Void!Str",
			input: `test fn invalid() {}`,
			diagnostics: []checker.Diagnostic{
				{Kind: checker.Error, Message: "test functions must return Void!Str"},
			},
		},
		{
			name: "co-located test can call private functions",
			input: strings.Join([]string{
				`private fn secret() Int { 42 }`,
				`test fn test_secret() Void!Str {`,
				`  secret()`,
				`  Result::ok(())`,
				`}`,
			}, "\n"),
			diagnostics: []checker.Diagnostic{},
		},
		{
			name: "co-located test can call public functions",
			input: strings.Join([]string{
				`fn public_fn() Int { 7 }`,
				`test fn test_public() Void!Str {`,
				`  public_fn()`,
				`  Result::ok(())`,
				`}`,
			}, "\n"),
			diagnostics: []checker.Diagnostic{},
		},

		{
			name: "explicit type arguments on non-generic function are rejected",
			input: strings.Join([]string{
				`fn foo() Int { 0 }`,
				`foo<Int>()`,
			}, "\n"),
			diagnostics: []checker.Diagnostic{
				{Kind: checker.Error, Message: "function foo does not take type arguments"},
			},
		},
		{
			name:  "explicit type arguments on panic are rejected",
			input: `panic<Int>("boom")`,
			diagnostics: []checker.Diagnostic{
				{Kind: checker.Error, Message: "function panic does not take type arguments"},
			},
		},
		{
			name:  "test functions returning wrong error type",
			input: `test fn wrong_err() Void!Int { Result::ok(()) }`,
			diagnostics: []checker.Diagnostic{
				{Kind: checker.Error, Message: "test functions must return Void!Str"},
			},
		},
		{
			name:  "test functions returning plain value",
			input: `test fn returns_int() Int { 42 }`,
			diagnostics: []checker.Diagnostic{
				{Kind: checker.Error, Message: "test functions must return Void!Str"},
			},
		},
	})
}
func TestCallingInstanceMethods(t *testing.T) {
	run(t, []test{
		{
			name:  "Int.to_str()",
			input: `200.to_str()`,
			output: &checker.Program{
				Statements: []checker.Statement{
					{
						Expr: &checker.IntMethod{
							Subject: &checker.IntLiteral{200},
							Kind:    checker.IntToStr,
						},
					},
				},
			},
		},
	})
}
func TestNullableParameterCallSugar(t *testing.T) {
	run(t, []test{
		{
			name: "omits trailing nullable positional arguments",
			input: strings.Join([]string{
				`fn configure(name: Str, retries: Int?, verbose: Bool?) {}`,
				`configure("worker")`,
			}, "\n"),
		},
		{
			name: "wraps provided nullable parameter values",
			input: strings.Join([]string{
				`fn configure(name: Str, retries: Int?, verbose: Bool?) {}`,
				`configure("worker", 3, true)`,
			}, "\n"),
		},
		{
			name: "passes explicit maybe arguments through",
			input: strings.Join([]string{
				`fn configure(name: Str, retries: Int?) {}`,
				`configure("worker", Maybe::new(3))`,
				`configure("worker", Maybe::new())`,
			}, "\n"),
		},
		{
			name: "named arguments can skip nullable parameters",
			input: strings.Join([]string{
				`fn configure(retries: Int?, name: Str) {}`,
				`configure(name: "worker")`,
			}, "\n"),
		},
		{
			name: "static functions use nullable argument sugar",
			input: strings.Join([]string{
				`struct Config { name: Str, retries: Int? }`,
				`fn Config::new(name: Str, retries: Int?) Config { Config{name: name, retries: retries} }`,
				`Config::new("worker")`,
				`Config::new(name: "worker")`,
				`Config::new("worker", 3)`,
			}, "\n"),
		},
		{
			name: "generic nullable parameter can be omitted",
			input: strings.Join([]string{
				`fn optional(value: $T?) $T? { value }`,
				`let missing: Int? = optional<Int>()`,
				`let present: Int? = optional<Int>(1)`,
				`let explicit: Int? = optional<Int>(Maybe::new(2))`,
			}, "\n"),
		},
		{
			name: "positional arguments cannot skip non-trailing nullable parameters",
			input: strings.Join([]string{
				`fn configure(retries: Int?, name: Str) {}`,
				`configure("worker")`,
			}, "\n"),
			diagnostics: []checker.Diagnostic{{Kind: checker.Error, Message: "missing argument for parameter: name"}},
		},
	})
}

func TestNamedArguments(t *testing.T) {
	run(t, []test{
		{
			name: "Named arguments in correct order",
			input: strings.Join(
				[]string{
					`fn greet(name: Str, age: Int) Str { "hello" }`,
					`greet(name: "Alice", age: 25)`,
				},
				"\n",
			),
			output: &checker.Program{
				Statements: []checker.Statement{
					{
						Expr: &checker.FunctionDef{
							Name: "greet",
							Parameters: []checker.Parameter{
								{Name: "name", Type: checker.Str, Mutable: false},
								{Name: "age", Type: checker.Int, Mutable: false},
							},
							ReturnType: checker.Str,
							Body: &checker.Block{
								Stmts: []checker.Statement{
									{Expr: &checker.StrLiteral{Value: "hello"}},
								},
							},
						},
					},
					{
						Expr: &checker.FunctionCall{
							Name: "greet",
							Args: []checker.Expression{
								&checker.StrLiteral{Value: "Alice"},
								&checker.IntLiteral{Value: 25},
							},
						},
					},
				},
			},
		},
		{
			name: "Named arguments in reverse order",
			input: strings.Join(
				[]string{
					`fn greet(name: Str, age: Int) Str { "hello" }`,
					`greet(age: 42, name: "Bob")`,
				},
				"\n",
			),
			output: &checker.Program{
				Statements: []checker.Statement{
					{
						Expr: &checker.FunctionDef{
							Name: "greet",
							Parameters: []checker.Parameter{
								{Name: "name", Type: checker.Str, Mutable: false},
								{Name: "age", Type: checker.Int, Mutable: false},
							},
							ReturnType: checker.Str,
							Body: &checker.Block{
								Stmts: []checker.Statement{
									{Expr: &checker.StrLiteral{Value: "hello"}},
								},
							},
						},
					},
					{
						Expr: &checker.FunctionCall{
							Name: "greet",
							Args: []checker.Expression{
								&checker.StrLiteral{Value: "Bob"},
								&checker.IntLiteral{Value: 42},
							},
							// age is written first, so it is evaluated first.
							ArgOrder: []int{1, 0},
						},
					},
				},
			},
		},
		{
			name: "Named arguments with three parameters",
			input: strings.Join(
				[]string{
					`fn calculate(x: Int, y: Int, z: Int) Int { x }`,
					`calculate(z: 3, x: 1, y: 2)`,
				},
				"\n",
			),
			output: &checker.Program{
				Statements: []checker.Statement{
					{
						Expr: &checker.FunctionDef{
							Name: "calculate",
							Parameters: []checker.Parameter{
								{Name: "x", Type: checker.Int, Mutable: false},
								{Name: "y", Type: checker.Int, Mutable: false},
								{Name: "z", Type: checker.Int, Mutable: false},
							},
							ReturnType: checker.Int,
							Body: &checker.Block{
								Stmts: []checker.Statement{
									{Expr: &checker.Variable{}},
								},
							},
						},
					},
					{
						Expr: &checker.FunctionCall{
							Name: "calculate",
							Args: []checker.Expression{
								&checker.IntLiteral{Value: 1},
								&checker.IntLiteral{Value: 2},
								&checker.IntLiteral{Value: 3},
							},
							ArgOrder: []int{2, 0, 1},
						},
					},
				},
			},
		},
		{
			name: "Unknown parameter name",
			input: strings.Join(
				[]string{
					`fn greet(name: Str) {}`,
					`greet(unknown: "value")`,
				},
				"\n",
			),
			diagnostics: []checker.Diagnostic{
				{Kind: checker.Error, Message: "unknown parameter name: unknown"},
			},
		},
		{
			name: "Parameter specified multiple times with positional and named",
			input: strings.Join(
				[]string{
					`fn greet(name: Str, age: Int) {}`,
					`greet("Alice", name: "Bob")`,
				},
				"\n",
			),
			diagnostics: []checker.Diagnostic{
				{Kind: checker.Error, Message: "parameter name specified multiple times"},
			},
		},
		{
			name: "Parameter specified multiple times with named arguments",
			input: strings.Join(
				[]string{
					`fn greet(name: Str, age: Int) {}`,
					`greet(name: "Alice", name: "Bob")`,
				},
				"\n",
			),
			diagnostics: []checker.Diagnostic{
				{Kind: checker.Error, Message: "parameter name specified multiple times"},
			},
		},
		{
			name: "Missing parameter with named arguments",
			input: strings.Join(
				[]string{
					`fn greet(name: Str, age: Int) {}`,
					`greet(name: "Alice")`,
				},
				"\n",
			),
			diagnostics: []checker.Diagnostic{
				{Kind: checker.Error, Message: "missing argument for parameter: age"},
			},
		},
		{
			name: "Type mismatch with named arguments",
			input: strings.Join(
				[]string{
					`fn greet(name: Str, age: Int) {}`,
					`greet(name: 42, age: "hello")`,
				},
				"\n",
			),
			diagnostics: []checker.Diagnostic{
				{Kind: checker.Error, Message: "Type mismatch: Expected Str, got Int"},
			},
		},
		{
			name: "Named arguments with single parameter",
			input: strings.Join(
				[]string{
					`fn hello(name: Str) {}`,
					`hello(name: "World")`,
				},
				"\n",
			),
			output: &checker.Program{
				Statements: []checker.Statement{
					{
						Expr: &checker.FunctionDef{
							Name: "hello",
							Parameters: []checker.Parameter{
								{Name: "name", Type: checker.Str, Mutable: false},
							},
							ReturnType: checker.Void,
							Body: &checker.Block{
								Stmts: []checker.Statement{},
							},
						},
					},
					{
						Expr: &checker.FunctionCall{
							Name: "hello",
							Args: []checker.Expression{
								&checker.StrLiteral{Value: "World"},
							},
						},
					},
				},
			},
		},
	})
}
func TestInferringEmptyCollectionArguments(t *testing.T) {
	run(t, []test{
		{
			name: "Empty array argument has no error",
			input: `
				fn greet(names: [Str]) {}
				greet(names: [])
			`,
			diagnostics: []checker.Diagnostic{},
		},
		{
			name: "Empty map argument has no error",
			input: `
				fn foo(map: [Str:Int]) {}
				foo(map: [:])
			`,
			diagnostics: []checker.Diagnostic{},
		},
	})
}
func TestGroupedNullableFunctionTypes(t *testing.T) {
	run(t, []test{
		{
			name: "Grouped nullable function type supports Maybe APIs",
			input: `

				let f: (fn(Int) Void)? = Maybe::new()
				f.is_none()
			`,
			diagnostics: []checker.Diagnostic{},
		},
	})
}
func TestTypeDoubleColonFunctionDefinition(t *testing.T) {
	run(t, []test{
		{
			name: "Defining and calling Type::function should recognize the function",
			input: `
				struct Fixture {
					id: Int,
					name: Str,
				}

				fn Fixture::from_entry(data: Str) Fixture {
					Fixture{id: 1, name: data}
				}

				let f = Fixture::from_entry("Test")
				f.name
			`,
			diagnostics: []checker.Diagnostic{},
		},
	})
}
func TestCallingFunctionValuedStructFields(t *testing.T) {
	run(t, []test{
		{
			name: "direct struct function field call",
			input: `
				struct EventContext {}
				struct Option {}

				struct Props {
					on_confirm: fn(EventContext, Option),
				}

				fn confirm(ctx: EventContext, opt: Option) {}

				fn main() {
					let p = Props{on_confirm: confirm}
					p.on_confirm(EventContext{}, Option{})
				}
			`,
			diagnostics: []checker.Diagnostic{},
		},
		{
			name: "parenthesized struct function field call",
			input: `
				struct EventContext {}
				struct Option {}

				struct Props {
					on_confirm: fn(EventContext, Option),
				}

				fn confirm(ctx: EventContext, opt: Option) {}

				fn main() {
					let p = Props{on_confirm: confirm}
					(p.on_confirm)(EventContext{}, Option{})
				}
			`,
			diagnostics: []checker.Diagnostic{},
		},
		{
			name: "try direct result-returning function field call",
			input: `
				struct Props {
					cb: fn() Int!Str,
				}

				fn ok() Int!Str {
					Result::ok(1)
				}

				fn main() Int!Str {
					let p = Props{cb: ok}
					let x = try p.cb()
					Result::ok(x)
				}
			`,
			diagnostics: []checker.Diagnostic{},
		},
		{
			name: "generic function field call",
			input: `
				struct Props {
					cb: $F,
				}

				fn ok() Int!Str {
					Result::ok(1)
				}

				fn main() Int!Str {
					let p: Props<fn() Int!Str> = Props{cb: ok}
					let x = try p.cb()
					Result::ok(x)
				}
			`,
			diagnostics: []checker.Diagnostic{},
		},
	})
}
func TestInferringAnonymousFunctionTypes(t *testing.T) {
	run(t, []test{
		{
			name: "Anonymous function argument count mismatch",
			input: strings.Join(
				[]string{
					`fn process(callback: fn(Int, Str) Bool) {}`,
					`process(fn(x) { true })`,
				},
				"\n",
			),
			diagnostics: []checker.Diagnostic{
				{Kind: checker.Error, Message: "Incorrect number of arguments: Expected 2, got 1"},
			},
		},
		{
			name: "Anonymous function return type mismatch",
			input: strings.Join(
				[]string{
					`fn process(callback: fn(Int) Str) {}`,
					`process(fn(x) { 42 })`,
				},
				"\n",
			),
			diagnostics: []checker.Diagnostic{
				{Kind: checker.Error, Message: "Type mismatch: Expected Str, got Int"},
			},
		},
		{
			name: "Anonymous function inferred parameter types work correctly",
			input: strings.Join(
				[]string{
					`fn process(callback: fn(Str) Bool) {}`,
					`process(fn(x) { x.size() > 0 })`,
				},
				"\n",
			),
			diagnostics: []checker.Diagnostic{},
		},
	})
}

func TestCallingPackageFunctions(t *testing.T) {
	run(t, []test{
		{
			name: "Non-final side-effect match is not checked against function return type",
			input: `
			fn log(message: Str) { () }

			fn value(flag: Bool) Int {
			  match flag {
			    true => log("yes"),
			    false => log("no"),
			  }
			  1
			}
			`,
		},
		{
			name: "If branches ending in list set are Void-compatible",
			input: `
			struct Tab { id: Str }

			fn update(tabs: &mut [Tab], idx: Int, id: Str) {
			  if idx == 0 {
			    tabs.set(0, Tab{id: id})
			  } else {
			    tabs.set(1, Tab{id: id})
			  }
			}
			`,
		},
	})
}

// Top-level function signatures are hoisted, so functions can be referenced
// before their declaration within a module.
func TestForwardFunctionReferences(t *testing.T) {
	run(t, []test{
		{
			name: "call a function declared later in the module",
			input: strings.Join([]string{
				`fn caller() Str {`,
				`  helper("x")`,
				`}`,
				`fn helper(v: Str) Str { v }`,
			}, "\n"),
			diagnostics: []checker.Diagnostic{},
		},
		{
			name: "forward reference inside a closure",
			input: strings.Join([]string{
				`fn make() fn() Str {`,
				`  fn() Str { helper("x") }`,
				`}`,
				`fn helper(v: Str) Str { v }`,
			}, "\n"),
			diagnostics: []checker.Diagnostic{},
		},
		{
			name: "forward reference with a bad argument still reports a mismatch",
			input: strings.Join([]string{
				`fn caller() Str {`,
				`  helper(1)`,
				`}`,
				`fn helper(v: Str) Str { v }`,
			}, "\n"),
			diagnostics: []checker.Diagnostic{
				{Kind: checker.Error, Message: "Type mismatch: Expected Str, got Int"},
			},
		},
	})
}

func TestClosureReturnTypeInference(t *testing.T) {
	run(t, []test{
		{
			name: "closure without return annotation infers its return from the body",
			input: `
				let f = fn(x: Int) Int { x + 1 }
				let inferred = fn(x: Int) { x + 1 }
				let y: Int = inferred(1)
			`,
			diagnostics: []checker.Diagnostic{},
		},
		{
			name: "inferred closure return participates in expressions",
			input: `
				let double = fn(x: Int) { x * 2 }
				let total = double(2) + double(3)
				let text = fn(name: Str) { "hi {name}" }
				let greeting: Str = text("Ada")
			`,
			diagnostics: []checker.Diagnostic{},
		},
		{
			name: "closure with statement body stays void",
			input: `
				let noop = fn(x: Int) {
					let y = x
				}
				let bad: Int = noop(1)
			`,
			diagnostics: []checker.Diagnostic{
				{Kind: checker.Error, Message: "Type mismatch: Expected Int, got Void"},
			},
		},
		{
			name: "declared void return is not overridden by a value body",
			input: `
				fn use_void(cb: fn(Int)) {}
				use_void(fn(x: Int) { x + 1 })
			`,
			diagnostics: []checker.Diagnostic{},
		},
		{
			name: "explicit Void annotation opts out of inference and discards the value",
			input: `
				let g = fn(x: Int) Void { x + 1 }
				let bad: Int = g(1)
			`,
			diagnostics: []checker.Diagnostic{
				{Kind: checker.Error, Message: "Type mismatch: Expected Int, got Void"},
			},
		},
		{
			name: "inferred closure value flows into fn-typed params and struct fields",
			input: `
				struct Holder {
					transform: fn(Int) Int,
				}

				fn apply(f: fn(Int) Int, x: Int) Int {
					f(x)
				}

				let inc = fn(x: Int) { x + 1 }
				let holder = Holder{transform: inc}
				let a: Int = apply(inc, 4)
				let b: Int = holder.transform(4)
			`,
			diagnostics: []checker.Diagnostic{},
		},
		{
			name: "inferred non-void closure is accepted where a void callback is expected",
			input: `
				fn run(cb: fn(Int)) {}
				let produce = fn(x: Int) { x + 1 }
				run(produce)
			`,
			diagnostics: []checker.Diagnostic{},
		},
		{
			name: "value-returning function is accepted in other void function contexts",
			input: `
				struct Handler { callback: fn(Int) }
				fn produce(x: Int) Int { x + 1 }
				let callback: fn(Int) = produce
				let handler = Handler{callback: produce}
			`,
			diagnostics: []checker.Diagnostic{},
		},
		{
			name: "generic inference uses the value-returning callback parameters",
			input: `
				fn infer(cb: fn($T)) $T { panic("unused") }
				let produce = fn(x: Int) { x + 1 }
				let value: Int = infer(produce)
			`,
			diagnostics: []checker.Diagnostic{},
		},
		{
			name: "nullable generic void callback accepts and infers from a value-returning function",
			input: `
				fn infer(cb: (fn($T))?) $T { panic("unused") }
				let produce = fn(x: Int) { x + 1 }
				let value: Int = infer(produce)
			`,
			diagnostics: []checker.Diagnostic{},
		},
		{
			name: "void function coercion still requires matching parameters",
			input: `
				fn run(cb: fn(Int)) {}
				let produce = fn(x: Str) { x.size() }
				run(produce)
			`,
			diagnostics: []checker.Diagnostic{
				{Kind: checker.Error, Message: "Type mismatch: Expected fn(Int), got fn(Str) Int"},
			},
		},
	})
}

// Issue #607: an alias that applies type arguments binds the static
// function's same-named generics, so they conflict with other evidence.
func TestStaticFunctionThroughGenericAliasBindsOwnerTypeArguments(t *testing.T) {
	for _, tc := range []struct {
		name   string
		source string
		want   string
	}{
		{"call argument", `fn main() { let c = IntCell::wrap("s") }`, "expected Int, got Str"},
		{"explicit type argument", `fn main() { let c = IntCell::wrap<Str>("s") }`, "generic T already bound to Int, cannot bind to Str"},
		{"expected function type", `fn main() { let f: fn(Str) Cell<Str> = IntCell::wrap }`, "Expected fn(Str) Cell<Str>, got fn(Int) Cell<Int>"},
		{"generic the alias does not bind", `fn main() { let f = IntCell::tag }`, "Unresolved generic"},
		{"missing static function", `fn main() { let f = IntCell::missing }`, "IntCell::missing"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			result := parse.Parse([]byte(`
struct Cell<$T> {
  value: $T,
}
fn Cell::wrap(value: $T) Cell<$T> { Cell{value: value} }
fn Cell::tag(value: $T, label: $L) Cell<$T> { Cell{value: value} }
type IntCell = Cell<Int>
`+tc.source), "test.ard")
			if len(result.Errors) > 0 {
				t.Fatalf("parse errors: %v", result.Errors)
			}
			c := checker.New("test.ard", result.Program, nil)
			c.Check()
			if got := diagnosticsString(c.Diagnostics()); !strings.Contains(got, tc.want) {
				t.Fatalf("diagnostics = %v, want %q", c.Diagnostics(), tc.want)
			}
		})
	}
}
