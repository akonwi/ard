package parse

import "testing"

func parseOne[T any](t *testing.T, source string) T {
	t.Helper()
	result := Parse([]byte(source), "main.ard")
	if len(result.Errors) != 0 {
		t.Fatalf("unexpected parse errors: %v", result.Errors)
	}
	node, ok := result.Program.Statements[0].(T)
	if !ok {
		t.Fatalf("unexpected statement: %#v", result.Program.Statements[0])
	}
	return node
}

func TestOwnParameters(t *testing.T) {
	tests := []struct {
		name   string
		source string
		params []Parameter
	}{
		{
			name:   "marks the parameter it precedes",
			source: "fn keep(own xs: [Int], n: Int) {}\n",
			params: []Parameter{{Name: "xs", Own: true}, {Name: "n"}},
		},
		{
			name:   "a parameter may be named own",
			source: "fn keep(own: Int, move: Int) {}\n",
			params: []Parameter{{Name: "own"}, {Name: "move"}},
		},
		{
			name:   "an own parameter may be named own",
			source: "fn keep(own own: [Int]) {}\n",
			params: []Parameter{{Name: "own", Own: true}},
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			fn := parseOne[*FunctionDeclaration](t, tt.source)
			if len(fn.Parameters) != len(tt.params) {
				t.Fatalf("got %d parameters, want %d", len(fn.Parameters), len(tt.params))
			}
			for i, want := range tt.params {
				got := fn.Parameters[i]
				if got.Name != want.Name || got.Own != want.Own {
					t.Errorf("parameter %d = {%s own:%v}, want {%s own:%v}", i, got.Name, got.Own, want.Name, want.Own)
				}
			}
		})
	}

	t.Run("anonymous function", func(t *testing.T) {
		decl := parseOne[*VariableDeclaration](t, "let keep = fn(own xs: [Int]) {}\n")
		fn, ok := decl.Value.(*AnonymousFunction)
		if !ok || len(fn.Parameters) != 1 || !fn.Parameters[0].Own || fn.Parameters[0].Name != "xs" {
			t.Fatalf("unexpected value: %#v", decl.Value)
		}
	})

	t.Run("trait method", func(t *testing.T) {
		trait := parseOne[*TraitDefinition](t, "trait Sink {\n  fn put(own xs: [Int])\n}\n")
		if params := trait.Methods[0].Parameters; len(params) != 1 || !params[0].Own || params[0].Name != "xs" {
			t.Fatalf("unexpected parameters: %#v", params)
		}
	})
}

func TestMoveArguments(t *testing.T) {
	type arg struct {
		name  string
		value string
		move  bool
	}
	tests := []struct {
		name string
		call string
		args []arg
	}{
		{name: "marks the argument it precedes", call: "keep(move xs, n)", args: []arg{{value: "xs", move: true}, {value: "n"}}},
		{name: "marks a named argument", call: "keep(items: move xs)", args: []arg{{name: "items", value: "xs", move: true}}},
		{name: "a binding may be named move", call: "keep(move, own)", args: []arg{{value: "move"}, {value: "own"}}},
		{name: "a binding named move may be moved", call: "keep(move move)", args: []arg{{value: "move", move: true}}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			call := parseOne[*FunctionCall](t, tt.call+"\n")
			if len(call.Args) != len(tt.args) {
				t.Fatalf("got %d arguments, want %d", len(call.Args), len(tt.args))
			}
			for i, want := range tt.args {
				got := call.Args[i]
				id, ok := got.Value.(*Identifier)
				if !ok || id.Name != want.value || got.Name != want.name || got.Move != want.move {
					t.Errorf("argument %d = %#v, want %+v", i, got, want)
				}
			}
		})
	}

	t.Run("covers the marker in the argument's location", func(t *testing.T) {
		call := parseOne[*FunctionCall](t, "keep(move xs)\n")
		got := call.Args[0]
		if got.Location.Start != (Point{Row: 1, Col: 6}) || got.MoveLocation.Start != (Point{Row: 1, Col: 6}) {
			t.Fatalf("argument starts at %v, marker at %v", got.Location.Start, got.MoveLocation.Start)
		}
	})
}

func TestMoveNeedsABinding(t *testing.T) {
	runTests(t, []test{
		{name: "field", input: "keep(move bag.items)", wantErrs: []string{"'move' gives up a binding, so it must be followed by a name alone"}},
		{name: "call", input: "keep(move make())", wantErrs: []string{"'move' gives up a binding, so it must be followed by a name alone"}},
	})
}

func TestOwnFunctionTypeParameters(t *testing.T) {
	tests := []struct {
		name   string
		source string
		own    []bool
		params int
	}{
		{name: "marks the parameter it precedes", source: "type F = fn(own [Int], Int) Int\n", own: []bool{true, false}, params: 2},
		{name: "marks a later parameter", source: "type F = fn(Int, own Str)\n", own: []bool{false, true}, params: 2},
		{name: "no marker", source: "type F = fn([Int]) Int\n", params: 1},
		{name: "own alone is a type name", source: "type F = fn(own, Int) Int\n", params: 2},
		{name: "an own parameter of a type named own", source: "type F = fn(own own) Int\n", own: []bool{true}, params: 1},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			decl := parseOne[*TypeDeclaration](t, tt.source)
			fn, ok := decl.Type[0].(*FunctionType)
			if !ok {
				t.Fatalf("unexpected type: %#v", decl.Type[0])
			}
			if len(fn.Params) != tt.params || len(fn.ParamOwn) != len(tt.own) {
				t.Fatalf("params = %d, own = %v; want %d, %v", len(fn.Params), fn.ParamOwn, tt.params, tt.own)
			}
			for i := range tt.own {
				if fn.ParamOwn[i] != tt.own[i] {
					t.Fatalf("own = %v, want %v", fn.ParamOwn, tt.own)
				}
			}
		})
	}
}
