package parse

import (
	"testing"

	"github.com/google/go-cmp/cmp"
)

// this needs to be done better
func testLexAngleBrackets(t *testing.T) {
	runLexing(t, []lexTest{
		{
			name:  "Result type in return declaration",
			input: `fn foo() Result<Int, Str> {}`,
			want: []token{
				{kind: fn, line: 1, column: 1},
				{kind: identifier, line: 1, column: 4, text: "foo"},
				{kind: left_paren, line: 1, column: 7},
				{kind: right_paren, line: 1, column: 8},
				{kind: identifier, line: 1, column: 10, text: "Result"},
				{kind: less_than, line: 1, column: 16},
				{kind: identifier, line: 1, column: 17, text: "Int"},
				{kind: comma, line: 1, column: 20},
				{kind: identifier, line: 1, column: 22, text: "Str"},
				{kind: greater_than, line: 1, column: 25},
				{kind: left_brace, line: 1, column: 27},
				{kind: right_brace, line: 1, column: 28},
				{kind: eof},
			},
		},
	})
}
func TestResultTypeInSignature(t *testing.T) {
	runTests(t, []test{
		{
			name:  "Result sugar syntax in return declaration",
			input: `fn foo() Int!Str {}`,
			output: Program{
				Imports: []Import{},
				Statements: []Statement{
					&FunctionDeclaration{
						Name:       "foo",
						Parameters: []Parameter{},
						ReturnType: &ResultType{
							Val: &IntType{},
							Err: &StringType{},
						},
						Body: []Statement{},
					},
				},
			},
		},
		{
			name:  "Result sugar syntax with custom types",
			input: `fn foo() User!Error {}`,
			output: Program{
				Imports: []Import{},
				Statements: []Statement{
					&FunctionDeclaration{
						Name:       "foo",
						Parameters: []Parameter{},
						ReturnType: &ResultType{
							Val: &CustomType{Name: "User"},
							Err: &CustomType{Name: "Error"},
						},
						Body: []Statement{},
					},
				},
			},
		},
		{
			name:  "Result sugar syntax with generic type",
			input: `fn foo() $T!Str {}`,
			output: Program{
				Imports: []Import{},
				Statements: []Statement{
					&FunctionDeclaration{
						Name:       "foo",
						Parameters: []Parameter{},
						ReturnType: &ResultType{
							Val: &GenericType{Name: "T"},
							Err: &StringType{},
						},
						Body: []Statement{},
					},
				},
			},
		},
		{
			name: "Result sugar syntax with generic maybe type",
			input: `
			fn nullable(decoder: fn(Any) $T![Error]) $T?![Error] {}
			`,
			output: Program{
				Imports: []Import{},
				Statements: []Statement{
					&FunctionDeclaration{
						Name: "nullable",
						Parameters: []Parameter{
							{
								Name: "decoder",
								Type: &FunctionType{
									Params: []DeclaredType{&CustomType{Name: "Any"}},
									Return: &ResultType{
										Val:      &GenericType{Name: "T", nullable: false},
										Err:      &List{Element: &CustomType{Name: "Error"}},
										nullable: false,
									},
								},
							},
						},
						ReturnType: &ResultType{
							Val:      &GenericType{Name: "T", nullable: true},
							Err:      &List{Element: &CustomType{Name: "Error"}},
							nullable: false,
						},
						Body: []Statement{},
					},
				},
			},
		},
		{
			name: "Result sugar with qualified types",
			input: `
			fn foo() db::Conn!Str {}
			fn foo() Bool!bar::Qux {}`,
			output: Program{
				Imports: []Import{},
				Statements: []Statement{
					&FunctionDeclaration{
						Name:       "foo",
						Parameters: []Parameter{},
						ReturnType: &ResultType{
							Val: &CustomType{
								Name: "db::Conn",
								Type: StaticProperty{
									Target:   &Identifier{Name: "db"},
									Property: &Identifier{Name: "Conn"},
								}},
							Err: &StringType{},
						},
						Body: []Statement{},
					},
					&FunctionDeclaration{
						Name:       "foo",
						Parameters: []Parameter{},
						ReturnType: &ResultType{
							Val: &BooleanType{},
							Err: &CustomType{
								Name: "bar::Qux",
								Type: StaticProperty{
									Target:   &Identifier{Name: "bar"},
									Property: &Identifier{Name: "Qux"},
								}},
						},
						Body: []Statement{},
					},
				},
			},
		},
		{
			name:  "Result sugar with qualified maybe value",
			input: `fn load() db::Item?!Str {}`,
			output: Program{
				Imports: []Import{},
				Statements: []Statement{
					&FunctionDeclaration{
						Name:       "load",
						Parameters: []Parameter{},
						ReturnType: &ResultType{
							Val: &CustomType{
								Name: "db::Item",
								Type: StaticProperty{
									Target:   &Identifier{Name: "db"},
									Property: &Identifier{Name: "Item"},
								},
								nullable: true,
							},
							Err: &StringType{},
						},
						Body: []Statement{},
					},
				},
			},
		},
		{
			name:  "Result sugar with list types",
			input: `fn foo() [Int]!Str {}`,
			output: Program{
				Imports: []Import{},
				Statements: []Statement{
					&FunctionDeclaration{
						Name:       "foo",
						Parameters: []Parameter{},
						ReturnType: &ResultType{
							Val: &List{Element: &IntType{}},
							Err: &StringType{},
						},
						Body: []Statement{},
					},
				},
			},
		},
		{
			name:  "Result sugar with map types",
			input: `fn foo() [Int:Str]!Bool {}`,
			output: Program{
				Imports: []Import{},
				Statements: []Statement{
					&FunctionDeclaration{
						Name:       "foo",
						Parameters: []Parameter{},
						ReturnType: &ResultType{
							Val: &Map{Key: &IntType{}, Value: &StringType{}},
							Err: &BooleanType{},
						},
						Body: []Statement{},
					},
				},
			},
		},
		{
			name: "Result sugar with complex nested types",
			input: `fn foo() [User]!Str {}
			fn bar() [Int:[User]]!Bool {}`,
			output: Program{
				Imports: []Import{},
				Statements: []Statement{
					&FunctionDeclaration{
						Name:       "foo",
						Parameters: []Parameter{},
						ReturnType: &ResultType{
							Val: &List{Element: &CustomType{Name: "User"}},
							Err: &StringType{},
						},
						Body: []Statement{},
					},
					&FunctionDeclaration{
						Name:       "bar",
						Parameters: []Parameter{},
						ReturnType: &ResultType{
							Val: &Map{Key: &IntType{}, Value: &List{Element: &CustomType{Name: "User"}}},
							Err: &BooleanType{},
						},
						Body: []Statement{},
					},
				},
			},
		},
	})
}
func TestUnsafeBlock(t *testing.T) {
	runTests(t, []test{
		{
			name: "unsafe block expression",
			input: `unsafe {
  panic("boom")
  42
}`,
			output: Program{
				Imports: []Import{},
				Statements: []Statement{
					&UnsafeBlock{
						Statements: []Statement{
							&FunctionCall{
								Name:     "panic",
								Args:     []Argument{{Value: &StrLiteral{Value: "boom"}}},
								Comments: []Comment{},
							},
							&NumLiteral{Value: "42"},
						},
					},
				},
			},
		},
	})
}
func TestTryMatchSubjectSyntax(t *testing.T) {
	for _, subject := range []string{"Type{}", "pkg::Type{}"} {
		parseOK(t, "match ("+subject+") {\n  _ => 0,\n}")
	}

	const want = "Try catch handlers are not allowed in match subjects; handle the error before matching"
	for _, input := range []string{
		"match try get_result() -> format_error {\n  5 => 1,\n  _ => 0,\n}",
		"match try get_result() -> result::format_error {\n  5 => 1,\n  _ => 0,\n}",
		"match try get_result() -> err {\n  recover(err)\n} {\n  5 => 1,\n  _ => 0,\n}",
	} {
		result := Parse([]byte(input), "test.ard")
		if len(result.Errors) == 0 || result.Errors[0].Message != want {
			t.Fatalf("errors = %v, want first error %q", result.Errors, want)
		}
	}
}

func TestTryForInSyntax(t *testing.T) {
	// Issue #642 reproduction: `for name in try names() {` must parse identically
	// to `for name in (try names()) {`.
	plain := parseOK(t, `fn names() [Str]!Str {
  Result::ok(["a", "b"])
}

fn count() Int!Str {
  mut n = 0
  for name in try names() {
    n = n + 1
  }
  Result::ok(n)
}`)
	parenthesized := parseOK(t, `fn names() [Str]!Str {
  Result::ok(["a", "b"])
}

fn count() Int!Str {
  mut n = 0
  for name in (try names()) {
    n = n + 1
  }
  Result::ok(n)
}`)
	if diff := cmp.Diff(parenthesized, plain, compareOptions...); diff != "" {
		t.Fatalf("AST mismatch between `for name in try names()` and `for name in (try names())`:\n%s", diff)
	}

	// Other prefix and block-containing expressions in `for ... in` position.
	for _, input := range []string{
		"for i, name in try names() {\n  n = n + 1\n}",
		"for i in 0..try count() {\n  n = n + 1\n}",
		"for i in try start()..try end() {\n  n = n + 1\n}",
		"for name in try get_names(fn() {\n  1\n}) {\n  n = n + 1\n}",
		"for name in try unsafe {\n  names()\n} {\n  n = n + 1\n}",
		"for x in not flag {\n  n = n + 1\n}",
		"for x in &xs {\n  n = n + 1\n}",
	} {
		parseOK(t, input)
	}

	const want = "Try catch handlers are not allowed in for-in iterables; handle the error before the loop"
	for _, input := range []string{
		"for name in try names() -> fallback {\n  n = n + 1\n}",
		"for name in try names() -> pkg::fallback {\n  n = n + 1\n}",
		"for name in try names() -> err {\n  []\n} {\n  n = n + 1\n}",
	} {
		result := Parse([]byte(input), "test.ard")
		if len(result.Errors) == 0 || result.Errors[0].Message != want {
			t.Fatalf("input %q: errors = %v, want first error %q", input, result.Errors, want)
		}
	}
}

func TestTryKeyword(t *testing.T) {
	runTests(t, []test{
		{
			name:  "try a result",
			input: `try get_result()`,
			output: Program{
				Imports: []Import{},
				Statements: []Statement{
					&Try{
						Expression: &FunctionCall{
							Name:     "get_result",
							Args:     []Argument{},
							Comments: []Comment{},
						},
					},
				},
			},
		},
		{
			name: "try as for-in iterable",
			input: `for name in try names() {
  n = n + 1
}`,
			output: Program{
				Imports: []Import{},
				Statements: []Statement{
					&ForInLoop{
						Cursor: Identifier{Name: "name"},
						Iterable: &Try{
							Expression: &FunctionCall{
								Name:     "names",
								Args:     []Argument{},
								Comments: []Comment{},
							},
						},
						Body: []Statement{
							&VariableAssignment{
								Target:   &Identifier{Name: "n"},
								Operator: Assign,
								Value: &BinaryExpression{
									Left:     &Identifier{Name: "n"},
									Operator: Plus,
									Right:    &NumLiteral{Value: "1"},
								},
							},
						},
					},
				},
			},
		},
		{
			name: "try in for-in range bounds",
			input: `for i in try start()..try end() {
  n = n + 1
}`,
			output: Program{
				Imports: []Import{},
				Statements: []Statement{
					&RangeLoop{
						Cursor: Identifier{Name: "i"},
						Start: &Try{
							Expression: &FunctionCall{
								Name:     "start",
								Args:     []Argument{},
								Comments: []Comment{},
							},
						},
						End: &Try{
							Expression: &FunctionCall{
								Name:     "end",
								Args:     []Argument{},
								Comments: []Comment{},
							},
						},
						Body: []Statement{
							&VariableAssignment{
								Target:   &Identifier{Name: "n"},
								Operator: Assign,
								Value: &BinaryExpression{
									Left:     &Identifier{Name: "n"},
									Operator: Plus,
									Right:    &NumLiteral{Value: "1"},
								},
							},
						},
					},
				},
			},
		},
		{
			name: "try as match subject",
			input: `match try get_result() {
  5 => 1,
  _ => 0,
}`,
			output: Program{
				Imports: []Import{},
				Statements: []Statement{
					&MatchExpression{
						Subject: &Try{
							Expression: &FunctionCall{
								Name:     "get_result",
								Args:     []Argument{},
								Comments: []Comment{},
							},
						},
						Cases: []MatchCase{
							{Pattern: &NumLiteral{Value: "5"}, Body: []Statement{&NumLiteral{Value: "1"}}},
							{Pattern: &Identifier{Name: "_"}, Body: []Statement{&NumLiteral{Value: "0"}}},
						},
					},
				},
			},
		},
		{
			name:  "try with catch shorthand - simple function",
			input: `try get_result() -> format_error`,
			output: Program{
				Imports: []Import{},
				Statements: []Statement{
					&Try{
						Expression: &FunctionCall{
							Name:     "get_result",
							Args:     []Argument{},
							Comments: []Comment{},
						},
						CatchVar: &Identifier{
							Name: "err",
						},
						CatchBlock: []Statement{
							&FunctionCall{
								Name: "format_error",
								Args: []Argument{
									{
										Name: "",
										Value: &Identifier{
											Name: "err",
										},
									},
								},
							},
						},
					},
				},
			},
		},
		{
			name:  "try with catch shorthand - qualified function",
			input: `try get_result() -> result::format_error`,
			output: Program{
				Imports: []Import{},
				Statements: []Statement{
					&Try{
						Expression: &FunctionCall{
							Name:     "get_result",
							Args:     []Argument{},
							Comments: []Comment{},
						},
						CatchVar: &Identifier{
							Name: "err",
						},
						CatchBlock: []Statement{
							&StaticFunction{
								Target: &Identifier{
									Name: "result",
								},
								Function: FunctionCall{
									Name: "format_error",
									Args: []Argument{
										{
											Name: "",
											Value: &Identifier{
												Name: "err",
											},
										},
									},
								},
							},
						},
					},
				},
			},
		},
		{
			name:  "try with catch shorthand - multi-level qualified function",
			input: `try get_result() -> module::sub::format_error`,
			output: Program{
				Imports: []Import{},
				Statements: []Statement{
					&Try{
						Expression: &FunctionCall{
							Name:     "get_result",
							Args:     []Argument{},
							Comments: []Comment{},
						},
						CatchVar: &Identifier{
							Name: "err",
						},
						CatchBlock: []Statement{
							&StaticFunction{
								Target: &StaticProperty{
									Target: &Identifier{
										Name: "module",
									},
									Property: &Identifier{
										Name: "sub",
									},
								},
								Function: FunctionCall{
									Name: "format_error",
									Args: []Argument{
										{
											Name: "",
											Value: &Identifier{
												Name: "err",
											},
										},
									},
								},
							},
						},
					},
				},
			},
		},
	})
}
