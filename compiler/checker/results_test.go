package checker_test

import (
	"testing"

	"github.com/akonwi/ard/compiler/checker"
)

func TestResults(t *testing.T) {
	run(t, []test{
		{
			name: "creating results",
			input: `
			fn divide(a: Int, b: Int) Int!Str {
			  match b == 0 {
			    true => Result::err("division by zero"),
			    false => Result::ok(a / b)
			  }
			}`,
			output: &checker.Program{
				Statements: []checker.Statement{
					{
						Expr: &checker.FunctionDef{
							Name: "divide",
							Parameters: []checker.Parameter{
								{Name: "a", Type: checker.Int},
								{Name: "b", Type: checker.Int},
							},
							ReturnType: checker.MakeResult(checker.Int, checker.Str),
							Body: &checker.Block{
								Stmts: []checker.Statement{
									{
										Expr: &checker.PatternMatch{
											Subject: &checker.Equality{
												&checker.Variable{},
												&checker.IntLiteral{Value: 0},
											},
											Arms: []checker.PatternArm{{Pattern: &checker.BoolPattern{Value: true}, Body: &checker.Block{
												Stmts: []checker.Statement{
													{
														Expr: &checker.ModuleFunctionCall{
															Module: "ard/result",
															Call: &checker.FunctionCall{
																Name: "err",
																Args: []checker.Expression{
																	&checker.StrLiteral{Value: "division by zero"},
																},
															},
														},
													},
												},
											}}, {Pattern: &checker.BoolPattern{Value: false}, Body: &checker.Block{
												Stmts: []checker.Statement{
													{
														Expr: &checker.ModuleFunctionCall{
															Module: "ard/result",
															Call: &checker.FunctionCall{
																Name: "ok",
																Args: []checker.Expression{
																	&checker.IntDivision{
																		Left:  &checker.Variable{},
																		Right: &checker.Variable{},
																	},
																},
															},
														},
													},
												},
											}}},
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
			name: "match arms can return result ok values widened to function return union",
			input: `
			struct A { x: Int }
			struct B { y: Int }

			type X = A | B

			fn make(kind: Str) X!Str {
			  match kind {
			    "a" => Result::ok(A{x: 1}),
			    "b" => Result::ok(B{y: 2}),
			    _ => Result::err("nope"),
			  }
			}`,
			diagnostics: []checker.Diagnostic{},
		},
		{
			name: "Results must match declarations",
			input: `
			let result: Int!Str = Result::ok(true)
			`,
			diagnostics: []checker.Diagnostic{
				{Kind: checker.Error, Message: `Type mismatch: Expected Int, got Bool`},
			},
		},
		{
			name: "Results must match return declaration",
			input: `
			fn foo() Int!Str {
				Result::err(true)
			}`,
			diagnostics: []checker.Diagnostic{
				{Kind: checker.Error, Message: `Type mismatch: Expected Str, got Bool`},
			},
		},
		{
			name: "Result.or() unwraps with a default",
			input: `
			fn foo() Int {
				let res: Int!Str = Result::err("foo")
				res.or(10)
			}`,
			diagnostics: []checker.Diagnostic{},
		},
		{
			name: "Result.map() can change ok type",
			input: `
			fn foo() Str!Str {
				let res: Int!Str = Result::ok(10)
				res.map(fn(value: Int) Str { "{value}" })
			}`,
			diagnostics: []checker.Diagnostic{},
		},
		{
			name: "value-producing result match rejects mixed Void and non-Void branches",
			input: `
				fn side_effect() {}
				fn get() Str!Str { Result::ok("ok") }
				fn main() {
					let category = match get() {
						ok(value) => value,
						err(_) => side_effect(),
					}
				}
			`,
			diagnostics: []checker.Diagnostic{
				{Kind: checker.Error, Message: "Type mismatch in match branches: expected Str, got Void"},
			},
		},
		{
			name: "Result.map() infers anonymous callback types",
			input: `
			fn foo() Int!Str {
				let res: Int!Str = Result::ok(10)
				res.map(fn(value) { value + 1 })
			}`,
			diagnostics: []checker.Diagnostic{},
		},
		{
			name: "Result.ok() and Result.err() give each side as a Maybe",
			input: `
			fn foo() Int {
				let res: Int!Str = Result::ok(10)
				let value: Int? = res.ok()
				let problem: Str? = res.err()
				value.or(0) + problem.or("").size()
			}`,
			diagnostics: []checker.Diagnostic{},
		},
		{
			name: "Result.expect_err() gives the error",
			input: `
			fn foo() Str {
				let res: Int!Str = Result::err("bad")
				res.expect_err("wanted an error")
			}`,
			diagnostics: []checker.Diagnostic{},
		},
		{
			name: "Result.expect_err() takes a message",
			input: `
			fn foo() Str {
				let res: Int!Str = Result::err("bad")
				res.expect_err(1)
			}`,
			diagnostics: []checker.Diagnostic{
				{Kind: checker.Error, Message: "Type mismatch: Expected Str, got Int"},
			},
		},
		{
			name: "Result.err() is not the value's type",
			input: `
			fn foo() Int {
				let res: Int!Str = Result::err("bad")
				let problem: Int? = res.err()
				problem.or(0)
			}`,
			diagnostics: []checker.Diagnostic{
				{Kind: checker.Error, Message: "Type mismatch: Expected Int?, got Str?"},
			},
		},
		{
			name: "Result.map_err() can change err type",
			input: `
			fn foo() Int!Int {
				let res: Int!Str = Result::err("bad")
				res.map_err(fn(err: Str) Int { 3 })
			}`,
			diagnostics: []checker.Diagnostic{},
		},
		{
			name: "Result.map_err() infers anonymous callback types",
			input: `
			fn foo() Int!Int {
				let res: Int!Str = Result::err("bad")
				res.map_err(fn(err) { err.size() })
			}`,
			diagnostics: []checker.Diagnostic{},
		},
		{
			name: "Result.map_err() accepts explicit type args",
			input: `
			fn foo() Int!Int {
				let res: Int!Str = Result::err("bad")
				res.map_err<Int>(fn(err) { err.size() })
			}`,
			diagnostics: []checker.Diagnostic{},
		},
		{
			name: "Result.and_then() can change ok type",
			input: `
			fn foo() Str!Str {
				let res: Int!Str = Result::ok(10)
				res.and_then(fn(value: Int) Str!Str { Result::ok("{value}") })
			}`,
			diagnostics: []checker.Diagnostic{},
		},
		{
			name: "Result.and_then() accepts explicit type args",
			input: `
			fn foo() Str!Str {
				let res: Int!Str = Result::ok(10)
				res.and_then<Str>(fn(value) { Result::ok("{value}") })
			}`,
			diagnostics: []checker.Diagnostic{},
		},
		{
			name: "Result.and_then() explicit type args support err-only callbacks",
			input: `
			fn foo() Str!Str {
				let res: Int!Str = Result::err("bad")
				res.and_then<Str>(fn(value) { Result::err("boom") })
			}`,
			diagnostics: []checker.Diagnostic{},
		},
		{
			name: "Result.and_then() infers anonymous callback types",
			input: `
			fn foo() Int!Str {
				let res: Int!Str = Result::ok(10)
				res.and_then(fn(value) { Result::ok(value + 1) })
			}`,
			diagnostics: []checker.Diagnostic{},
		},
		{
			name: "Result.and_then() enforces closure parameter type",
			input: `
			fn foo() {
				let res: Int!Str = Result::ok(10)
				res.and_then(fn(value: Str) Int!Str { Result::ok(1) })
			}`,
			diagnostics: []checker.Diagnostic{
				{Kind: checker.Error, Message: "type mismatch: expected Int, got Str"},
			},
		},
		{
			name: "Result.map() enforces closure parameter type",
			input: `
			fn foo() {
				let res: Int!Str = Result::ok(10)
				res.map(fn(value: Str) Int { 1 })
			}`,
			diagnostics: []checker.Diagnostic{
				{Kind: checker.Error, Message: "type mismatch: expected Int, got Str"},
			},
		},
		{
			name: "Maybe.map() can change inner type",
			input: `
			fn foo() Str? {
				let value: Int? = Maybe::new(10)
				value.map(fn(v: Int) Str { "{v}" })
			}`,
			diagnostics: []checker.Diagnostic{},
		},
		{
			name: "Maybe.map() accepts explicit type args",
			input: `
			fn foo() Str? {
				let value: Int? = Maybe::new(10)
				value.map<Str>(fn(v) { "{v}" })
			}`,
			diagnostics: []checker.Diagnostic{},
		},
		{
			name: "Maybe.map() infers anonymous callback types",
			input: `
			fn foo() Int? {
				let value: Int? = Maybe::new(10)
				value.map(fn(v) { v + 1 })
			}`,
			diagnostics: []checker.Diagnostic{},
		},
		{
			name: "Maybe.and_then() can change inner type",
			input: `
			fn foo() Str? {
				let value: Int? = Maybe::new(10)
				value.and_then(fn(v: Int) Str? { Maybe::new("{v}") })
			}`,
			diagnostics: []checker.Diagnostic{},
		},
		{
			name: "Maybe.and_then() accepts explicit type args",
			input: `
			fn foo() Str? {
				let value: Int? = Maybe::new(10)
				value.and_then<Str>(fn(v) { Maybe::new("{v}") })
			}`,
			diagnostics: []checker.Diagnostic{},
		},
		{
			name: "Maybe.and_then() infers anonymous callback types",
			input: `
			fn foo() Int? {
				let value: Int? = Maybe::new(10)
				value.and_then(fn(v) { Maybe::new(v + 1) })
			}`,
			diagnostics: []checker.Diagnostic{},
		},
		{
			name: "Maybe.and_then() enforces closure parameter type",
			input: `
			fn foo() {
				let value: Int? = Maybe::new(10)
				value.and_then(fn(v: Str) Int? { Maybe::new(1) })
			}`,
			diagnostics: []checker.Diagnostic{
				{Kind: checker.Error, Message: "type mismatch: expected Int, got Str"},
			},
		},
		{
			name: "Maybe.map() enforces closure parameter type",
			input: `
			fn foo() {
				let value: Int? = Maybe::new(10)
				value.map(fn(v: Str) Int { 1 })
			}`,
			diagnostics: []checker.Diagnostic{
				{Kind: checker.Error, Message: "type mismatch: expected Int, got Str"},
			},
		},
	})
}
func TestTry(t *testing.T) {
	run(t, []test{
		{
			name: "trying a method through a mutable reference",
			input: `
				struct Box {
					value: Int?,
				}

				impl Box {
					fn value_or_none() Int? {
						self.value
					}
				}

				fn unwrap() Int {
					let box = &mut Box{value: 1}
					let value = try box.value_or_none() -> _ { 0 }
					value
				}
			`,
			diagnostics: []checker.Diagnostic{},
		},
		{
			name: "trying a result with compatible error types",
			input: `
				fn do_stuff() Int!Bool {
					let res: Int!Bool = Result::ok(2)
					let num = try res
					Result::ok(num)
				}`,
			output: &checker.Program{
				Imports: map[string]checker.Module{},
				Statements: []checker.Statement{
					{
						Expr: &checker.FunctionDef{
							Name:       "do_stuff",
							Parameters: []checker.Parameter{},
							ReturnType: checker.MakeResult(checker.Int, checker.Bool),
							Body: &checker.Block{
								Stmts: []checker.Statement{
									{
										Stmt: &checker.VariableDef{
											Name: "res",
											Value: &checker.ModuleFunctionCall{
												Module: "ard/result",
												Call: &checker.FunctionCall{
													Name: "ok",
													Args: []checker.Expression{&checker.IntLiteral{2}},
												},
											},
										},
									},
									{
										Stmt: &checker.VariableDef{
											Name:  "num",
											Value: &checker.TryOp{},
										},
									},
									{
										Expr: &checker.ModuleFunctionCall{
											Module: "ard/result",
											Call: &checker.FunctionCall{
												Name: "ok",
												Args: []checker.Expression{&checker.Variable{}},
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
			name: "try works when error types match even if value types differ",
			input: `
				fn do_stuff() Str!Bool {
					let res: Int!Bool = Result::ok(2)
					let num = try res
					Result::ok(num.to_str())
				}`,
			diagnostics: []checker.Diagnostic{},
		},
		{
			name: "try on a new Result takes its value type from the parameter it is passed to",
			input: `
				fn pick(found: Int?) Int!Str {
					let n = found.or(try Result::err("none"))
					Result::ok(n)
				}
				fn double(n: Int) Int {
					n * 2
				}
				fn twice(found: Bool) Int!Str {
					Result::ok(double(try Result::err("none")))
				}
				fn first(found: Int?) Int? {
					let n = found.or(try Maybe::new())
					Maybe::new(n)
				}`,
		},
		{
			name: "try can only be used in functions",
			input: `
					let res: Int!Bool = Result::ok(2)
					let num = try res
				`,
			diagnostics: []checker.Diagnostic{
				{Kind: checker.Error, Message: "The `try` keyword can only be used in a function body"},
			},
		},
		{
			name: "try without catch requires Result return type",
			input: `
				fn test_func() Str {
					let res: Int!Str = Result::ok(42)
					let num = try res
					num.to_str()
				}`,
			diagnostics: []checker.Diagnostic{
				{Kind: checker.Error, Message: "try without catch clause requires function to return a Result type"},
			},
		},
		{
			name: "try-catch block must return compatible type",
			input: `
				fn test_func() Str {
					try Result::err("error") -> err {
						42
					}
				}`,
			diagnostics: []checker.Diagnostic{
				{Kind: checker.Error, Message: "Type mismatch: Expected Str, got Int"},
			},
		},
		{
			name: "try-catch function must have correct signature",
			input: `
				fn bad_handler(code: Int) Str {
					"Error: {code}"
				}
				fn test_func() Str {
					try Result::err("error") -> bad_handler
				}`,
			diagnostics: []checker.Diagnostic{
				{Kind: checker.Error, Message: "Type mismatch: Expected Int, got Str"},
			},
		},
		{
			name: "try-catch function must exist",
			input: `
				fn test_func() Str {
					try Result::err("error") -> nonexistent_func
				}`,
			diagnostics: []checker.Diagnostic{
				{Kind: checker.Error, Message: "Undefined function: nonexistent_func"},
			},
		},
		{
			name: "try can only be used on Result or Maybe types",
			input: `
				fn test_func() Str {
					let val = "hello"
					try val
				}`,
			diagnostics: []checker.Diagnostic{
				{Kind: checker.Error, Message: "try can only be used on Result or Maybe types, got: Str"},
			},
		},
		{
			name: "try with mismatched error types",
			input: `
				fn test_func() Int!Int {
					let res: Int!Str = Result::ok(42)
					let int = try res
					Result::ok(int)
				}`,
			diagnostics: []checker.Diagnostic{
				{Kind: checker.Error, Message: "Error type mismatch: Expected Int, got Str"},
			},
		},
		{
			name: "try-catch in for loop",
			input: `
				fn process(val: Int) Int!Str {
					Result::ok(val)
				}

				fn do_stuff(stuff: [Int]) Int!Str {
					for i in 0..stuff.size() {
						let processed = try process(stuff.at(i).expect("bounds")) -> err {
							Result::err("Failed: {err}")
						}
					}
					Result::ok(0)
				}
			`,
			diagnostics: []checker.Diagnostic{},
		},
		{
			name: "try-catch in for-in loop with Result::err",
			input: `
				fn process(val: Int) Int!Str {
					Result::ok(val)
				}

				fn do_stuff(stuff: [Int]) Int!Str {
					for f in stuff {
						let processed = try process(f) -> err {
							Result::err("Failed: {err}")
						}
					}
					Result::ok(0)
				}
			`,
			diagnostics: []checker.Diagnostic{},
		},
		{
			name: "try-catch with Maybe in for-in loop",
			input: `

				fn process(val: Int) Int? {
					Maybe::new(val)
				}

				fn do_stuff(stuff: [Int]) Int? {
					for f in stuff {
						let processed = try process(f) -> _ {
							Maybe::new()
						}
					}
					Maybe::new(0)
				}
			`,
			diagnostics: []checker.Diagnostic{},
		},
		{
			name: "try works in typed list literals",
			input: `
				fn divide(a: Int, b: Int) Int!Str {
					match b == 0 {
						true => Result::err("division by zero"),
						false => Result::ok(a / b),
					}
				}

				fn values(a: Int, b: Int) [Int]!Str {
					let nums: [Int] = [(try divide(a, b)), 2]
					Result::ok(nums)
				}
			`,
			diagnostics: []checker.Diagnostic{},
		},
		{
			name: "Result::err with inferred value type matches expected Result",
			input: `
				fn process(x: Int) Str!Str {
					Result::ok(x.to_str())
				}

				fn wrapper(items: [Int]) Str!Str {
					for item in items {
						let result = try process(item) -> err {
							Result::err("Processing failed: {err}")
						}
					}
					Result::ok("")
				}
			`,
			diagnostics: []checker.Diagnostic{},
		},
		{
			name: "Result with enum value type in bool match branches",
			input: `
				enum Command { init, create, help }

				fn command_from_index(index: Int) Command {
					match index {
						0 => Command::init,
						1 => Command::create,
						_ => Command::help,
					}
				}

				fn parse_command(name: Str) Command!Str {
					let index = 0
					match index >= 0 {
						true => Result::ok(command_from_index(index)),
						false => Result::err("Unknown command"),
					}
				}
			`,
			diagnostics: []checker.Diagnostic{},
		},
		{
			name: "Result with enum value type in bool match with map lookup",
			input: `
				enum Command { init, create, help }

				fn command_map() [Str: Int] {
					let cmds: [Str: Int] = [
						"init": 0,
						"create": 1,
						"help": 2,
					]
					cmds
				}

				fn command_from_index(index: Int) Command {
					match index {
						0 => Command::init,
						1 => Command::create,
						_ => Command::help,
					}
				}

				fn parse_command(name: Str) Command!Str {
					let cmds = command_map()
					let index = cmds.get(name).or(-1)
					match index >= 0 {
						true => Result::ok(command_from_index(index)),
						false => Result::err("Unknown command: {name}"),
					}
				}
			`,
			diagnostics: []checker.Diagnostic{},
		},
		{
			name: "Result with enum in bool match with trailing blank line",
			input: `
				enum Command { init, create, help }

				fn command_from_index(index: Int) Command {
					match index {
						0 => Command::init,
						1 => Command::create,
						_ => Command::help,
					}
				}

				fn parse_command(name: Str) Command!Str {
					let index = 0
					match index >= 0 {
						true => Result::ok(command_from_index(index)),
						false => Result::err("Unknown command"),
					}

				}
			`,
			diagnostics: []checker.Diagnostic{},
		},
	})
}
func TestTryInMatchBlocks(t *testing.T) {
	run(t, []test{
		{
			name: "try works in enum match arms",
			input: `
				enum Status { active, inactive }

				fn get_result() Int!Str {
					Result::ok(42)
				}

				fn process_status(status: Status) Int!Str {
					match status {
						Status::active => {
							let value = try get_result()
							Result::ok(value + 1)
						}
						Status::inactive => Result::err("inactive")
					}
				}
			`,
			diagnostics: []checker.Diagnostic{},
		},
		{
			name: "try works in maybe match arms",
			input: `
				fn get_result() Int!Str {
					Result::ok(42)
				}

				fn process_maybe(maybe_val: Int?) Int!Str {
					match maybe_val {
						val => {
							let result = try get_result()
							Result::ok(result + val)
						}
						_ => Result::err("no value")
					}
				}
			`,
			diagnostics: []checker.Diagnostic{},
		},
		{
			name: "try with catch works in match arms",
			input: `
				fn risky_operation() Str!Str {
					Result::err("failed")
				}

				fn process_with_catch(flag: Bool) Str {
					match flag {
						true => {
							try risky_operation() -> err {
								"caught error: {err}"
							}
						}
						false => "no operation"
					}
				}
			`,
			diagnostics: []checker.Diagnostic{},
		},
		{
			name: "try in nested match blocks",
			input: `
				enum Status { active, inactive }

				fn get_result() Int!Str {
					Result::ok(42)
				}

				fn process_nested(status: Status, maybe_val: Int?) Int!Str {
					match status {
						Status::active => {
							match maybe_val {
								val => {
									let result = try get_result()
									Result::ok(result + val)
								}
								_ => Result::err("no value")
							}
						}
						Status::inactive => Result::err("inactive")
					}
				}
			`,
			diagnostics: []checker.Diagnostic{},
		},
		{
			name: "try still requires compatible return type in match arms",
			input: `
				fn get_result() Int!Bool {
					Result::ok(42)
				}

				fn wrong_error_type(flag: Bool) Int!Str {
					match flag {
						true => {
							let value = try get_result()  // Error: Bool vs Str mismatch
							Result::ok(value)
						}
						false => Result::ok(0)
					}
				}
			`,
			diagnostics: []checker.Diagnostic{
				{Kind: checker.Error, Message: "Error type mismatch: Expected Str, got Bool"},
			},
		},
	})
}
