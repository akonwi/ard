package checker_test

import (
	"fmt"
	"os"
	"os/exec"
	"runtime/debug"
	"strings"
	"testing"

	checker "github.com/akonwi/ard/compiler/checker"
	"github.com/akonwi/ard/compiler/parse"
)

func TestMatchReturningRecursiveStructDoesNotOverflowTypeBinding(t *testing.T) {
	const helperEnv = "ARD_TEST_CHECKER_RECURSIVE_TYPE_BINDING"
	const input = `
struct Node {
  children: [Node],
}

fn choose(flag: Bool, node: Node) Node {
  match flag {
    true => node,
    false => node,
  }
}
`

	if os.Getenv(helperEnv) == "1" {
		debug.SetMaxStack(1 << 20)
		run(t, []test{{name: "recursive struct match result", input: input}})
		return
	}

	executable, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	cmd := exec.Command(executable, "-test.run=^TestMatchReturningRecursiveStructDoesNotOverflowTypeBinding$")
	cmd.Env = append(os.Environ(), helperEnv+"=1")
	output, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("checking a recursive struct match result failed: %v\n%s", err, output)
	}
}

func TestRecursiveImplicitGenericStructLiteralDoesNotOverflow(t *testing.T) {
	const helperEnv = "ARD_TEST_CHECKER_RECURSIVE_GENERIC_EXTRACTION"
	const input = `
struct Ref {
  current: (&mut Item)?,
}

struct Generic {
  value: $T,
}

struct Item {
  ref: (&mut Ref)?,
  generic: Generic,
}

fn main() {
  let value = &mut Ref{current: Maybe::new<&mut Item>()}
}
`

	if os.Getenv(helperEnv) == "1" {
		debug.SetMaxStack(1 << 20)
		result := parse.Parse([]byte(input), "test.ard")
		if len(result.Errors) > 0 {
			t.Fatalf("parse errors: %v", result.Errors)
		}
		c := checker.New("test.ard", result.Program, nil)
		c.Check()
		diagnosticCounts := map[checker.DiagnosticCode]int{}
		for _, diagnostic := range c.Diagnostics() {
			diagnosticCounts[diagnostic.Code]++
		}
		if len(c.Diagnostics()) != 3 || diagnosticCounts[checker.DiagnosticCodeMissingTypeArguments] != 2 || diagnosticCounts[checker.DiagnosticCodeTypeMismatch] != 1 {
			t.Fatalf("diagnostics = %#v, want two missing type arguments and one type mismatch", c.Diagnostics())
		}
		return
	}

	executable, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	cmd := exec.Command(executable, "-test.run=^TestRecursiveImplicitGenericStructLiteralDoesNotOverflow$")
	cmd.Env = append(os.Environ(), helperEnv+"=1")
	output, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("checking a recursive implicit-generic struct literal failed: %v\n%s", err, output)
	}
}

// Specializing a generic call whose signature reaches a recursive
// non-generic struct must terminate (#509).
func TestGenericCallReachingRecursiveStructDoesNotOverflow(t *testing.T) {
	const helperEnv = "ARD_TEST_CHECKER_GENERIC_CALL_RECURSIVE_STRUCT"
	cases := []test{
		{
			name: "free generic function returning a recursive struct",
			input: `
struct Node {
  next: (&mut Node)?,
}

fn make(x: $T) Node {
  Node{next: Maybe::new()}
}

fn main() {
  let n = make(1)
}`,
		},
		{
			name: "recursion through a list",
			input: `
struct Node {
  kids: [Node],
}

fn make(x: $T) Node {
  Node{kids: []}
}

fn main() {
  let n = make(1)
}`,
		},
		{
			name: "recursive struct as a parameter",
			input: `
struct Node {
  next: (&mut Node)?,
}

fn take(x: $T, n: Node) {}

fn main() {
  take(1, Node{next: Maybe::new()})
}`,
		},
		{
			name: "method on a generic receiver",
			input: `
struct Node {
  next: (&mut Node)?,
}

struct Box {
  value: $T,
}

impl Box {
  fn node() Node {
    Node{next: Maybe::new()}
  }
}

fn main() {
  let box = Box<Int>{value: 1}
  let n = box.node()
}`,
		},
		{
			name: "receiver made generic by an unresolved field type",
			input: `
struct Node {
  next: (&mut Node)?,
}

struct Owner {
  missing: DoesNotExist,
}

impl Owner {
  fn node() Node {
    Node{next: Maybe::new()}
  }
}

fn main() {
  let owner = Owner{missing: 1}
  let n = owner.node()
}`,
			diagnostics: []checker.Diagnostic{{Kind: checker.Error, Message: "Unrecognized type: DoesNotExist"}},
		},
	}

	if os.Getenv(helperEnv) == "1" {
		debug.SetMaxStack(1 << 20)
		run(t, cases)
		return
	}

	executable, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	cmd := exec.Command(executable, "-test.run=^TestGenericCallReachingRecursiveStructDoesNotOverflow$", "-test.v")
	cmd.Env = append(os.Environ(), helperEnv+"=1")
	output, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("checking generic calls that reach a recursive struct failed: %v\n%s", err, firstLines(string(output), 40))
	}
}

// firstLines returns the first n lines of s, keeping the overflowing frames of
// a stack trace and dropping the idle goroutines after them.
func firstLines(s string, n int) string {
	lines := strings.Split(s, "\n")
	if len(lines) <= n {
		return s
	}
	return strings.Join(lines[:n], "\n")
}

func TestRecursiveGenericStructThroughFunctionField(t *testing.T) {
	run(t, []test{{
		name: "recursive generic callback field",
		input: `
struct Context<$T> {
  state: $T,
  handlers: [fn(&mut Context<$T>)],
}

fn use_context(context: &mut Context<Int>) {
  let handler = context.handlers.at(0).expect("handler")
  handler(context)
}

fn main() {}
`,
	}})
}

func TestStructs(t *testing.T) {
	personStructInput := strings.Join([]string{
		"struct Person {",
		"  name: Str,",
		"  age: Int,",
		"  employed: Bool",
		"}",
	}, "\n")
	run(t, []test{
		{
			name:  "Valid struct definition",
			input: personStructInput,
			output: &checker.Program{
				Statements: []checker.Statement{},
			},
		},
		{
			name: "A struct cannot have duplicate field names",
			input: strings.Join([]string{
				"struct Rect {",
				"  height: Str,",
				"  height: Int",
				"}",
			}, "\n"),
			diagnostics: []checker.Diagnostic{
				{Kind: checker.Error, Message: "Duplicate field: height"},
			},
		},
		{
			name: "Using a struct",
			input: personStructInput + "\n" +
				`let alice = Person{ name: "Alice", age: 30, employed: true }` + "\n" +
				`alice.name`,
			output: &checker.Program{
				Statements: []checker.Statement{
					{
						Stmt: &checker.StructDef{
							Name:       "Person",
							FieldOrder: []string{"name", "age", "employed"},
							Fields: map[string]checker.Type{
								"name":     checker.Str,
								"age":      checker.Int,
								"employed": checker.Bool,
							},
						},
					},
					{
						Stmt: &checker.VariableDef{
							Name: "alice",
							Value: &checker.StructInstance{
								Name: "Person",
								Fields: []checker.StructFieldValue{
									{Name: "name", Value: &checker.StrLiteral{"Alice"}},
									{Name: "age", Value: &checker.IntLiteral{30}},
									{Name: "employed", Value: &checker.BoolLiteral{true}},
								},
								FieldTypes: map[string]checker.Type{
									"name":     checker.Str,
									"age":      checker.Int,
									"employed": checker.Bool,
								},
							},
						},
					},
					{
						Expr: &checker.InstanceProperty{
							Subject:  &checker.Variable{},
							Property: "name",
							Kind:     checker.StructSubject,
						},
					},
				},
			},
		},
		{
			name: "Struct literal field shorthand resolves local values",
			input: personStructInput + "\n" + strings.Join([]string{
				`let name = "Alice"`,
				`let age = 30`,
				`let employed = true`,
				`Person{name, age, employed}`,
			}, "\n"),
		},
		{
			name:  "Struct literal field shorthand reports an undefined value",
			input: personStructInput + "\n" + `Person{name, age: 30, employed: true}`,
			diagnostics: []checker.Diagnostic{
				{Kind: checker.Error, Message: "Undefined variable: name"},
			},
		},
		{
			name: "Cannot instantiate with incorrect fields",
			input: personStructInput + "\n" + strings.Join([]string{
				`Person{ name: "Alice", age: 30 }`,
				`Person{ color: "blue", name: "Alice", age: 30, employed: true }`,
			}, "\n"),
			diagnostics: []checker.Diagnostic{
				{Kind: checker.Error, Message: "Missing field: employed"},
				{Kind: checker.Error, Message: "Unknown field: color"},
			},
		},
		{
			name: "Cannot use undefined fields",
			input: personStructInput + "\n" + strings.Join([]string{
				`let p = Person{ name: "Alice", age: 30, employed: true }`,
				`p.height`,
			}, "\n"),
			diagnostics: []checker.Diagnostic{
				{Kind: checker.Error, Message: "Undefined: Person.height"},
			},
		},
		{
			// Interior mutation flows through an actual reference (ADR 0057).
			name: "Can reassign to properties through a struct reference",
			input: fmt.Sprintf(`%s
				let p = &mut Person{name: "Alice", age: 30, employed: true}
				p.age = 31`, personStructInput),
			diagnostics: []checker.Diagnostic{},
		},
		{
			name: "Can reassign properties of mutable struct bindings",
			input: fmt.Sprintf(`%s
						mut p = Person{name: "Alice", age: 30, employed: true}
						p.age = 31`, personStructInput),
			diagnostics: []checker.Diagnostic{},
		},
		{
			name: "Can't reassign to properties of immutable structs",
			input: fmt.Sprintf(`%s
						let p = Person{name: "Alice", age: 30, employed: true}
						p.age = 31`, personStructInput),
			diagnostics: []checker.Diagnostic{
				{Kind: checker.Error, Message: "Cannot write to 'p.age': it is not a writable place"},
			},
		},
		{
			name: "When an undefined variable is used as a value",
			input: fmt.Sprintf(`%s
						let p = Person{name: "Alice", age: 30, employed: is_employed}
						p.age = 31`, personStructInput),
			diagnostics: []checker.Diagnostic{
				{Kind: checker.Error, Message: "Undefined variable: is_employed"},
				// Checking continues after an undefined variable (#523).
				{Kind: checker.Error, Message: "Cannot write to 'p.age': it is not a writable place"},
			},
		},
	})
}
func TestMutableAggregateInitialization(t *testing.T) {
	personStructInput := strings.Join([]string{
		"struct Person {",
		"  name: Str,",
		"  age: Int",
		"}",
	}, "\n")

	run(t, []test{
		{
			name: "mutable binding can be initialized from immutable struct value",
			input: fmt.Sprintf(`%s
				let alice = Person{name: "Alice", age: 30}
				mut bob = alice`, personStructInput),
			diagnostics: []checker.Diagnostic{},
		},
	})
}
func TestMethods(t *testing.T) {
	shapeCode := strings.Join([]string{
		"struct Shape {",
		"  width: Int,",
		"  height: Int",
		"}",
	}, "\n")
	run(t, []test{
		{
			name: "Valid impl block",
			input: fmt.Sprintf(
				`%s
				impl Shape {
				  fn get_area() Int {
						self.width * self.height
					}
				}`, shapeCode),
			output: &checker.Program{
				Statements: []checker.Statement{},
			},
		},
		{
			name: "Impl method can return its receiver type",
			input: fmt.Sprintf(
				`%s
				impl Shape {
				  fn clone() Shape {
						Shape{width: self.width, height: self.height}
					}
				}`, shapeCode),
			diagnostics: []checker.Diagnostic{},
		},
		{
			name: "Impl method can call a sibling declared later",
			input: fmt.Sprintf(
				`%s
				impl Shape {
				  fn area_label() Str {
						self.format_area(self.get_area())
					}

				  private fn format_area(area: Int) Str {
						"Area: {area}"
					}

				  fn get_area() Int {
						self.width * self.height
					}
				}`, shapeCode),
			diagnostics: []checker.Diagnostic{},
		},
		{
			name: "Impl method can call a method in a later impl block",
			input: fmt.Sprintf(
				`%s
				impl Shape {
				  fn area_label() Str {
						self.format_area(self.get_area())
					}
				}

				impl Shape {
				  private fn format_area(area: Int) Str {
						"Area: {area}"
					}

				  fn get_area() Int {
						self.width * self.height
					}
				}`, shapeCode),
			diagnostics: []checker.Diagnostic{},
		},
		{
			name: "Trait method can call an inherent method in a later impl block",
			input: `struct DecodeError {
				message: Str,
			}

			impl Error for DecodeError {
				fn error() Str {
					self.to_str()
				}
			}

			impl DecodeError {
				fn to_str() Str {
					self.message
				}
			}`,
			diagnostics: []checker.Diagnostic{},
		},
		{
			name: "Generic receiver method can call a method in a later impl block",
			input: `struct Box<$T> {
				value: $T,
			}

			impl Box {
				fn value() $T {
					self.read_value()
				}
			}

			impl Box {
				private fn read_value() $T {
					self.value
				}
			}`,
			diagnostics: []checker.Diagnostic{},
		},
		{
			name: "Enum method can call a method in a later impl block",
			input: `enum Direction { up, down }

			impl Direction {
				fn label() Str {
					self.word()
				}
			}

			impl Direction {
				private fn word() Str {
					match self {
						Direction::up => "up",
						Direction::down => "down",
					}
				}
			}`,
			diagnostics: []checker.Diagnostic{},
		},
		{
			name: "Duplicate inherent method across impl blocks is rejected",
			input: fmt.Sprintf(
				`%s
				impl Shape {
				  fn get_area() Int {
						self.width * self.height
					}
				}

				impl Shape {
				  fn get_area() Int {
						0
					}
				}`, shapeCode),
			diagnostics: []checker.Diagnostic{
				{Kind: checker.Error, Message: "Duplicate method: get_area"},
			},
		},
		{
			name: "The instance can't be mutated in a non-mutable impl block",
			input: fmt.Sprintf(
				`%s
				impl Shape {
				  fn resize(h: Int, w: Int) {
						self.width = w
						self.height = h
					}
				}`, shapeCode),
			diagnostics: []checker.Diagnostic{
				{Kind: checker.Error, Message: "Cannot write to 'self.width': it is not a writable place"},
				{Kind: checker.Error, Message: "Cannot write to 'self.height': it is not a writable place"},
			},
		},
		{
			name: "A mutable method can only mutate a mutable instance",
			input: fmt.Sprintf(
				`%s
				impl Shape {
				  fn mut resize(width: Int, height: Int) {
						self.width = width
						self.height = height
					}
				}

				let square = Shape{width: 5, height: 5}
				square.resize(8,8)`, shapeCode),
			diagnostics: []checker.Diagnostic{
				{Kind: checker.Error, Message: "Cannot call mutating method 'Shape.resize': receiver is not a writable pointer"},
			},
		},
	})
}
func TestStructsWithMaybeFields(t *testing.T) {
	run(t, []test{
		{
			name: "Maybe fields can be omitted",
			input: `struct Message {
				kind: Str,
				stuff: Int?
			}
			Message{kind: "info"}
			`,
		},
	})
}
func TestStructsWithStaticFunctions(t *testing.T) {
	run(t, []test{
		{
			name: "Structs can have static functions",
			input: `struct Message {
				kind: Str,
				stuff: Int?
			}
			fn Message::new(kind: Str, stuff: Int?) Message {
				Message{kind: kind, stuff: stuff}
			}
			Message::new("info", Maybe::new(42))
			`,
			diagnostics: []checker.Diagnostic{},
		},
	})
}

func TestArdStructLiteralTypeArgs(t *testing.T) {
	run(t, []test{
		{
			name: "explicit type args instantiate a generic struct literal",
			input: strings.Join([]string{
				"struct Box<$T> {",
				"  value: $T",
				"}",
				"let b = Box<Str>{ value: \"hi\" }",
			}, "\n"),
		},
		{
			name: "explicit type args bind generics unused in provided fields",
			input: strings.Join([]string{
				"struct Empty<$T> {",
				"  tag: Str",
				"}",
				"let e = Empty<Int>{ tag: \"x\" }",
			}, "\n"),
		},
		{
			name: "mismatched field value against an explicit type arg is rejected",
			input: strings.Join([]string{
				"struct Box<$T> {",
				"  value: $T",
				"}",
				"let b = Box<Str>{ value: 1 }",
			}, "\n"),
			diagnostics: []checker.Diagnostic{
				{Kind: checker.Error, Message: "type mismatch: expected Str, got Int"},
			},
		},
		{
			name: "type args on a non-generic struct are rejected",
			input: strings.Join([]string{
				"struct Plain {",
				"  x: Int",
				"}",
				"let p = Plain<Int>{ x: 1 }",
			}, "\n"),
			diagnostics: []checker.Diagnostic{
				{Kind: checker.Error, Message: "Struct Plain does not take type arguments"},
			},
		},
		{
			name: "wrong number of type args is rejected",
			input: strings.Join([]string{
				"struct Box<$T> {",
				"  value: $T",
				"}",
				"let b = Box<Str, Int>{ value: \"hi\" }",
			}, "\n"),
			diagnostics: []checker.Diagnostic{
				{Kind: checker.Error, Message: "Expected 1 type argument(s), got 2"},
			},
		},
		{
			name: "single inferred generic accepts an explicit type arg",
			input: strings.Join([]string{
				"struct Single {",
				"  value: $T",
				"}",
				"let s = Single<Str>{ value: \"hi\" }",
			}, "\n"),
		},
		{
			name: "multiple inferred generics require a declared parameter list",
			input: strings.Join([]string{
				"struct Pair {",
				"  first: $A,",
				"  second: $B,",
				"}",
				"let p = Pair<Str, Int>{ first: \"x\", second: 1 }",
			}, "\n"),
			diagnostics: []checker.Diagnostic{
				{Kind: checker.Error, Message: "Struct Pair must declare its generic parameters to take explicit type arguments"},
			},
		},
		{
			name: "unknown type argument is rejected",
			input: strings.Join([]string{
				"struct Box<$T> {",
				"  value: $T",
				"}",
				"let b = Box<Nope>{ value: \"hi\" }",
			}, "\n"),
			diagnostics: []checker.Diagnostic{
				{Kind: checker.Error, Message: "Unrecognized type: Nope"},
			},
		},
		{
			name: "chained property access resolves an explicit generic field",
			input: strings.Join([]string{
				"struct Box<$T> {",
				"  value: $T",
				"}",
				"struct User {",
				"  name: Str",
				"}",
				"fn read(box: Box<User>) Str {",
				"  box.value.name",
				"}",
			}, "\n"),
		},
		{
			name: "chained property access resolves a mutable explicit generic field",
			input: strings.Join([]string{
				"struct Box<$T> {",
				"  value: &mut $T",
				"}",
				"struct User {",
				"  name: Str",
				"}",
				"fn read(box: Box<User>) Str {",
				"  box.value.name",
				"}",
			}, "\n"),
		},
		{
			name: "chained property access resolves an explicit mutable generic argument",
			input: strings.Join([]string{
				"struct Box<$T> {",
				"  value: $T",
				"}",
				"struct User {",
				"  name: Str",
				"}",
				"fn read(box: Box<&mut User>) Str {",
				"  box.value.name",
				"}",
			}, "\n"),
		},
	})
}
