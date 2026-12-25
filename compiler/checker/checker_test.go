package checker_test

import (
	"strings"
	"sync"
	"testing"

	checker "github.com/akonwi/ard/compiler/checker"
	"github.com/akonwi/ard/compiler/parse"
	"github.com/google/go-cmp/cmp"
	"github.com/google/go-cmp/cmp/cmpopts"
)

type test struct {
	name        string
	input       string
	output      *checker.Program
	diagnostics []checker.Diagnostic
}

type sharedTestGoResolver struct {
	resolver *checker.GoPackagesResolver
}

// ResolveGoPackage intentionally hides the concrete resolver type from the
// checker so each test consumes the already-primed, read-only package set
// without attempting to extend its single go/types session.
func (r sharedTestGoResolver) ResolveGoPackage(path string) (*checker.GoPackage, error) {
	return r.resolver.ResolveGoPackage(path)
}

var (
	standardGoResolverOnce sync.Once
	standardGoResolver     checker.GoPackageResolver
	standardGoResolverErr  error
)

func standardLibraryGoResolver(t *testing.T) checker.GoPackageResolver {
	t.Helper()
	standardGoResolverOnce.Do(func() {
		resolver := checker.NewGoPackagesResolver(".", nil)
		standardGoResolverErr = resolver.Prime([]string{
			"bufio",
			"bytes",
			"context",
			"crypto/sha256",
			"database/sql",
			"database/sql/driver",
			"encoding/json",
			"encoding/xml",
			"fmt",
			"html/template",
			"image",
			"io",
			"log",
			"math",
			"net/http",
			"net/url",
			"os",
			"os/exec",
			"regexp",
			"slices",
			"sort",
			"strings",
			"sync/atomic",
			"time",
		})
		standardGoResolver = sharedTestGoResolver{resolver: resolver}
	})
	if standardGoResolverErr != nil {
		t.Fatalf("prime standard-library Go resolver: %v", standardGoResolverErr)
	}
	return standardGoResolver
}

var compareOptions = cmp.Options{
	cmpopts.SortMaps(func(a, b string) bool { return a < b }),
	cmpopts.IgnoreFields(checker.PatternMatch{}, "Vars", "Tree", "ResultType"),
	cmpopts.IgnoreFields(checker.EnumPattern{}, "Location", "Enum"),
	cmpopts.IgnoreFields(checker.IntPattern{}, "Location"),
	cmpopts.IgnoreFields(checker.WildcardPattern{}, "Location"),
	cmpopts.IgnoreFields(checker.BoolPattern{}, "Location"),
	cmpopts.IgnoreFields(checker.If{}, "ResultType"),
	cmpopts.IgnoreFields(checker.Block{}, "failedFinal"),
	cmpopts.IgnoreFields(checker.Parameter{}, "Loc", "declaredAt"),
	// Legacy table tests assert the compatibility message. Each migrated
	// diagnostic family must assert its structured fields in diagnostics_test.go.
	cmpopts.IgnoreFields(checker.Diagnostic{}, "Code", "Title", "Text", "Primary", "Secondary"),
	cmpopts.IgnoreFields(checker.OptionMatch{}, "ResultType"),
	cmpopts.IgnoreFields(checker.EnumVariant{}, "EnumType", "Discriminant"),
	cmpopts.IgnoreFields(checker.Enum{}, "Location", "Methods"),
	cmpopts.IgnoreFields(checker.ListLiteral{}, "ListType"),
	cmpopts.IgnoreFields(checker.InstanceMethod{}, "ReceiverKind", "StructType", "EnumType", "TraitType", "DispatchTrait"),
	cmpopts.IgnoreFields(checker.ModuleStructInstance{}, "StructType"),
	cmpopts.IgnoreFields(checker.FunctionCall{}, "ReturnType"),
	cmpopts.IgnoreFields(checker.Statement{}, "Location"),
	cmpopts.IgnoreFields(checker.FunctionDef{}, "CallGenericParams", "LocalNamed", "DefaultVoidGeneric", "DeferCallCompleteness", "requiredComparable", "invalidComparable", "requiredCopyable", "Location"),
	cmpopts.IgnoreFields(checker.FunctionCall{}, "TypeArgs"),
	cmpopts.IgnoreFields(checker.TryOp{}, "OkType", "ErrType"),
	cmpopts.IgnoreFields(checker.StructInstance{}, "StructType"),
	cmpopts.IgnoreFields(checker.TryOp{}, "OkType"),
	cmpopts.IgnoreFields(checker.ConditionalMatch{}, "ResultType"),
	cmpopts.IgnoreUnexported(
		checker.TypeVar{},
		checker.BoolMethod{},
		checker.ByteMethod{},
		checker.Diagnostic{},
		checker.EnumVariant{},
		checker.FloatMethod{},
		checker.Identifier{},
		checker.InstanceProperty{},
		checker.IntMethod{},
		checker.OptionMatch{},
		checker.RuneMethod{},
		checker.Statement{},
		checker.StrMethod{},
		checker.Variable{},
		checker.VariableDef{},
		checker.FunctionCall{},
		checker.ForeignFunctionCall{},
		checker.ListLiteral{},
		checker.List{},
		checker.MapLiteral{},
		checker.StructInstance{},
		checker.Result{},
		checker.MutableRef{},
		checker.TryOp{},
		checker.UserModule{},
	),
	cmp.Comparer(func(a, b *checker.MutableRef) bool {
		if a == nil || b == nil {
			return a == b
		}
		return a.String() == b.String()
	}),
}

func run(t *testing.T, tests []test) {
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			result := parse.Parse([]byte(tt.input), "test.ard")
			if len(result.Errors) > 0 {
				t.Fatalf("Parse errors: %v", result.Errors[0].Message)
			}
			ast := checker.WrapStatementRuns(result.Program)
			var options []checker.CheckOptions
			if strings.Contains(tt.input, "use go:") {
				options = append(options, checker.CheckOptions{GoResolver: standardLibraryGoResolver(t)})
			}
			c := checker.New("test.ard", ast, nil, options...)
			c.Check()
			if len(tt.diagnostics) > 0 || c.HasErrors() {
				if diff := cmp.Diff(tt.diagnostics, c.Diagnostics(), compareOptions); diff != "" {
					t.Fatalf("Diagnostics mismatch (-want +got):\n%s", diff)
				}
			}

			if tt.output != nil {
				if len(tt.output.Imports) > 0 {
					if diff := cmp.Diff(tt.output.Imports, c.Module().Program().Imports, compareOptions); diff != "" {
						t.Fatalf("Program imports mismatch (-want +got):\n%s", diff)
					}
				}
				if len(tt.output.Statements) > 0 {
					if diff := cmp.Diff(tt.output.Statements, checker.UnwrapStatementRuns(c.Module().Program().Statements), compareOptions); diff != "" {
						t.Fatalf("Program statements mismatch (-want +got):\n%s", diff)
					}
				}
			}
		})
	}
}

func TestPrimitiveLiterals(t *testing.T) {
	run(t, []test{
		{
			name: "primitive literals",
			input: strings.Join([]string{
				`"hello"`,
				"42",
				"24.8",
				"true",
			}, "\n"),
			output: &checker.Program{
				Statements: []checker.Statement{
					{
						Expr: &checker.StrLiteral{"hello"},
					},
					{Expr: &checker.IntLiteral{
						Value: 42,
					}},
					{Expr: &checker.FloatLiteral{Value: 24.8}},
					{Expr: &checker.BoolLiteral{
						Value: true,
					}},
				},
			},
		},
		{
			name: "interpolated strings",
			input: strings.Join([]string{
				`let name = "world"`,
				`"Hello, {name}"`,
				`"Hello, {3}"`,
			}, "\n"),
			output: &checker.Program{
				Statements: []checker.Statement{
					{
						Stmt: &checker.VariableDef{Name: "name", Value: &checker.StrLiteral{"world"}},
					},
					{
						Expr: &checker.TemplateStr{
							Chunks: []checker.Expression{
								&checker.StrLiteral{"Hello, "},
								&checker.Variable{},
							},
						},
					},
					{
						Expr: &checker.TemplateStr{
							Chunks: []checker.Expression{
								&checker.StrLiteral{"Hello, "},
								&checker.IntMethod{
									Subject: &checker.IntLiteral{3},
									Kind:    checker.IntToStr,
								},
							},
						},
					},
				},
			},
		},
	})
}
func TestVariables(t *testing.T) {
	run(t, []test{
		{
			name: "Declared types",
			input: strings.Join([]string{
				`let name: Str = "Alice"`,
				"let age: Int = 32",
				"let temp: Float64 = 98.6",
				"mut is_student: Bool = true",
			}, "\n"),
			output: &checker.Program{
				Statements: []checker.Statement{
					{
						Stmt: &checker.VariableDef{
							Mutable: false,
							Name:    "name",
							Value:   &checker.StrLiteral{Value: "Alice"},
						},
					},
					{
						Stmt: &checker.VariableDef{
							Mutable: false,
							Name:    "age",
							Value:   &checker.IntLiteral{Value: 32},
						},
					},
					{
						Stmt: &checker.VariableDef{
							Mutable: false,
							Name:    "temp",
							Value:   &checker.FloatLiteral{Value: 98.6},
						},
					},
					{
						Stmt: &checker.VariableDef{
							Mutable: true,
							Name:    "is_student",
							Value:   &checker.BoolLiteral{Value: true},
						},
					},
				},
			},
		},
		{
			name: "Inferred types",
			input: strings.Join([]string{
				`let name = "Alice"`,
				"let age = 32",
				"let temp = 98.6",
				"mut is_student = true",
			}, "\n"),
			output: &checker.Program{
				Statements: []checker.Statement{
					{
						Stmt: &checker.VariableDef{
							Mutable: false,
							Name:    "name",
							Value:   &checker.StrLiteral{Value: "Alice"},
						},
					},
					{
						Stmt: &checker.VariableDef{
							Mutable: false,
							Name:    "age",
							Value:   &checker.IntLiteral{Value: 32},
						},
					},
					{
						Stmt: &checker.VariableDef{
							Mutable: false,
							Name:    "temp",
							Value:   &checker.FloatLiteral{Value: 98.6},
						},
					},
					{
						Stmt: &checker.VariableDef{
							Mutable: true,
							Name:    "is_student",
							Value:   &checker.BoolLiteral{Value: true},
						},
					},
				},
			},
		},
		{
			name: "Actual types should match declarations",
			input: strings.Join([]string{
				`let name: Str = "Alice"`,
				`let age: Int = "32"`,
				`let is_student: Bool = true`,
			}, "\n"),
			diagnostics: []checker.Diagnostic{
				{Kind: checker.Error, Message: "Type mismatch: Expected Int, got Str"},
			},
		},
		{
			name:  "Int literals are not inferred as Float64",
			input: `let temp: Float64 = 98`,
			diagnostics: []checker.Diagnostic{
				{Kind: checker.Error, Message: "Type mismatch: Expected Float64, got Int"},
			},
		},
		{
			name: "Only mutable variables can be reassigned",
			input: strings.Join([]string{
				`let name: Str = "Alice"`,
				`name = "Bob"`,
				`mut other_name = "Bob"`,
				`other_name = "joe"`,
			}, "\n"),
			output: &checker.Program{
				Statements: []checker.Statement{
					{
						Stmt: &checker.VariableDef{
							Mutable: false,
							Name:    "name",
							Value:   &checker.StrLiteral{"Alice"},
						},
					},
					{
						Stmt: &checker.VariableDef{
							Mutable: true,
							Name:    "other_name",
							Value:   &checker.StrLiteral{"Bob"},
						},
					},
					{
						Stmt: &checker.Reassignment{
							Target: &checker.Variable{},
							Value:  &checker.StrLiteral{"joe"},
						},
					},
				},
			},
			diagnostics: []checker.Diagnostic{
				{Kind: checker.Error, Message: "Immutable variable: name"},
			},
		},
		{
			// A match binding is an ordinary value copy: interior mutation
			// requires an actual reference, regardless of the subject
			// binding's mutability (ADR 0057).
			name: "Match binding is an ordinary value",
			input: strings.Join([]string{
				`struct State { cursor: Int }`,
				`fn main() {`,
				`  mut s: State? = Maybe::new(State{cursor: 0})`,
				`  match s {`,
				`    cur => { cur.cursor = cur.cursor + 1 },`,
				`    _ => (),`,
				`  }`,
				`}`,
			}, "\n"),
			diagnostics: []checker.Diagnostic{
				{Kind: checker.Error, Message: "Cannot write to 'cur.cursor': it is not a writable place"},
			},
		},
		{
			name: "Match binding from immutable Maybe stays immutable",
			input: strings.Join([]string{
				`struct State { cursor: Int }`,
				`fn main() {`,
				`  let s: State? = Maybe::new(State{cursor: 0})`,
				`  match s {`,
				`    cur => { cur.cursor = cur.cursor + 1 },`,
				`    _ => (),`,
				`  }`,
				`}`,
			}, "\n"),
			diagnostics: []checker.Diagnostic{
				{Kind: checker.Error, Message: "Cannot write to 'cur.cursor': it is not a writable place"},
			},
		},
		{
			// A for-in binding is an ordinary value copy: interior mutation
			// requires an actual reference (ADR 0057).
			name: "For-in list binding is an ordinary value",
			input: strings.Join([]string{
				`struct Item { v: Int }`,
				`fn main() {`,
				`  mut items: [Item] = [Item{v: 0}]`,
				`  for it in items {`,
				`    it.v = 7`,
				`  }`,
				`}`,
			}, "\n"),
			diagnostics: []checker.Diagnostic{
				{Kind: checker.Error, Message: "Cannot write to 'it.v': it is not a writable place"},
			},
		},
		{
			name: "For-in list binding from immutable list stays immutable",
			input: strings.Join([]string{
				`struct Item { v: Int }`,
				`fn main() {`,
				`  let items: [Item] = [Item{v: 0}]`,
				`  for it in items {`,
				`    it.v = 7`,
				`  }`,
				`}`,
			}, "\n"),
			diagnostics: []checker.Diagnostic{
				{Kind: checker.Error, Message: "Cannot write to 'it.v': it is not a writable place"},
			},
		},
		{
			name:  "Reassigning types must match",
			input: strings.Join([]string{`mut name = "Bob"`, `name = 0`}, "\n"),
			diagnostics: []checker.Diagnostic{
				{Kind: checker.Error, Message: "Type mismatch: Expected Str, got Int"},
			},
		},
		{
			name:  "Cannot reassign undeclared variables",
			input: `name = "Bob"`,
			diagnostics: []checker.Diagnostic{
				{Kind: checker.Error, Message: "Undefined: name"},
			},
		},
		{
			name:  "Using variables",
			input: strings.Join([]string{`let string_1 = "Hello"`, `let string_2 = string_1`}, "\n"),
			output: &checker.Program{
				Statements: []checker.Statement{
					{
						Stmt: &checker.VariableDef{
							Mutable: false,
							Name:    "string_1",
							Value:   &checker.StrLiteral{"Hello"},
						},
					},
					{
						Stmt: &checker.VariableDef{
							Mutable: false,
							Name:    "string_2",
							Value:   &checker.Variable{},
						},
					},
				},
			},
		},
	})
}
func TestInstanceProperties(t *testing.T) {
	run(t, []test{
		{
			name: "Undefined instance members are errors",
			input: strings.Join([]string{
				`"foo".length`,
				`let name = "joe"`,
				`name.len`,
			}, "\n"),
			diagnostics: []checker.Diagnostic{
				{Kind: checker.Error, Message: "Undefined: Str.length"},
				{Kind: checker.Error, Message: "Undefined: Str.len"},
			},
		},
	})
}
func TestUnaryExpressions(t *testing.T) {
	run(t, []test{
		{
			name: "Negative numbers",
			input: `(-10)
							(-10.0)`,
			output: &checker.Program{
				Statements: []checker.Statement{
					{Expr: &checker.Negation{Value: &checker.IntLiteral{Value: 10}}},
					{Expr: &checker.Negation{Value: &checker.FloatLiteral{Value: 10.0}}},
				},
			},
		},
		{
			name:  "Minus operator must be on numbers",
			input: `-true`,
			diagnostics: []checker.Diagnostic{
				{
					Kind:    checker.Error,
					Message: "Only signed numbers can be negated with '-'",
				},
			},
		},
		{
			name:  "Boolean negation",
			input: `not true`,
			output: &checker.Program{
				Statements: []checker.Statement{
					{
						Expr: &checker.Not{Value: &checker.BoolLiteral{Value: true}},
					},
				},
			},
		},
		{
			name:  "Bang operator must be on booleans",
			input: `not "string"`,
			diagnostics: []checker.Diagnostic{
				{Kind: checker.Error, Message: "Only booleans can be negated with 'not'"},
			},
		},
	})
}
func TestIntMath(t *testing.T) {
	tests := []test{
		{
			name: "Adding Ints",
			input: strings.Join([]string{
				"1 + 2",
				"3 + -4",
			}, "\n"),
			output: &checker.Program{
				Statements: []checker.Statement{
					{
						Expr: &checker.IntAddition{
							Left:  &checker.IntLiteral{1},
							Right: &checker.IntLiteral{2},
						},
					},
					{
						Expr: &checker.IntAddition{
							Left:  &checker.IntLiteral{3},
							Right: &checker.Negation{&checker.IntLiteral{4}},
						},
					},
				},
			},
		},
		{
			name: "Adding Floats",
			input: strings.Join([]string{
				"1.0 + 2.0",
				"3.0 + -4.5",
			}, "\n"),
			output: &checker.Program{
				Statements: []checker.Statement{
					{
						Expr: &checker.FloatAddition{
							Left:  &checker.FloatLiteral{1},
							Right: &checker.FloatLiteral{2},
						},
					},
					{
						Expr: &checker.FloatAddition{
							Left:  &checker.FloatLiteral{3},
							Right: &checker.Negation{&checker.FloatLiteral{4.5}},
						},
					},
				},
			},
		},
		{
			name: "Adding Strs",
			input: strings.Join([]string{
				`"hello" + "world"`,
			}, "\n"),
			output: &checker.Program{
				Statements: []checker.Statement{
					{
						Expr: &checker.StrAddition{
							Left:  &checker.StrLiteral{"hello"},
							Right: &checker.StrLiteral{"world"},
						},
					},
				},
			},
		},
		{
			name: "Subtracting Ints",
			input: strings.Join([]string{
				"1 - 2",
				"3 - -4",
			}, "\n"),
			output: &checker.Program{
				Statements: []checker.Statement{
					{
						Expr: &checker.IntSubtraction{
							Left:  &checker.IntLiteral{1},
							Right: &checker.IntLiteral{2},
						},
					},
					{
						Expr: &checker.IntSubtraction{
							Left:  &checker.IntLiteral{3},
							Right: &checker.Negation{&checker.IntLiteral{4}},
						},
					},
				},
			},
		},
		{
			name: "Subtracting Floats",
			input: strings.Join([]string{
				"1.0 - 2.0",
				"3.0 - -4.5",
			}, "\n"),
			output: &checker.Program{
				Statements: []checker.Statement{
					{
						Expr: &checker.FloatSubtraction{
							Left:  &checker.FloatLiteral{1},
							Right: &checker.FloatLiteral{2},
						},
					},
					{
						Expr: &checker.FloatSubtraction{
							Left:  &checker.FloatLiteral{3},
							Right: &checker.Negation{&checker.FloatLiteral{4.5}},
						},
					},
				},
			},
		},
		{
			name: "Multiplying Ints",
			input: strings.Join([]string{
				"1 * 2",
				"3 * -4",
			}, "\n"),
			output: &checker.Program{
				Statements: []checker.Statement{
					{
						Expr: &checker.IntMultiplication{
							Left:  &checker.IntLiteral{1},
							Right: &checker.IntLiteral{2},
						},
					},
					{
						Expr: &checker.IntMultiplication{
							Left:  &checker.IntLiteral{3},
							Right: &checker.Negation{&checker.IntLiteral{4}},
						},
					},
				},
			},
		},
		{
			name: "Multiplying Floats",
			input: strings.Join([]string{
				"1.0 * 2.0",
				"3.0 * -4.5",
			}, "\n"),
			output: &checker.Program{
				Statements: []checker.Statement{
					{
						Expr: &checker.FloatMultiplication{
							Left:  &checker.FloatLiteral{1},
							Right: &checker.FloatLiteral{2},
						},
					},
					{
						Expr: &checker.FloatMultiplication{
							Left:  &checker.FloatLiteral{3},
							Right: &checker.Negation{&checker.FloatLiteral{4.5}},
						},
					},
				},
			},
		},
		{
			name: "Dividing Ints",
			input: strings.Join([]string{
				"10 / 2",
				"15 / -3",
			}, "\n"),
			output: &checker.Program{
				Statements: []checker.Statement{
					{
						Expr: &checker.IntDivision{
							Left:  &checker.IntLiteral{10},
							Right: &checker.IntLiteral{2},
						},
					},
					{
						Expr: &checker.IntDivision{
							Left:  &checker.IntLiteral{15},
							Right: &checker.Negation{&checker.IntLiteral{3}},
						},
					},
				},
			},
		},
		{
			name: "Dividing Floats",
			input: strings.Join([]string{
				"10.0 / 2.0",
				"15.0 / -3.0",
			}, "\n"),
			output: &checker.Program{
				Statements: []checker.Statement{
					{
						Expr: &checker.FloatDivision{
							Left:  &checker.FloatLiteral{10},
							Right: &checker.FloatLiteral{2},
						},
					},
					{
						Expr: &checker.FloatDivision{
							Left:  &checker.FloatLiteral{15},
							Right: &checker.Negation{&checker.FloatLiteral{3}},
						},
					},
				},
			},
		},
		{
			name: "Modulo Ints",
			input: strings.Join([]string{
				"10 % 3",
				"15 % -4",
			}, "\n"),
			output: &checker.Program{
				Statements: []checker.Statement{
					{
						Expr: &checker.IntModulo{
							Left:  &checker.IntLiteral{10},
							Right: &checker.IntLiteral{3},
						},
					},
					{
						Expr: &checker.IntModulo{
							Left:  &checker.IntLiteral{15},
							Right: &checker.Negation{&checker.IntLiteral{4}},
						},
					},
				},
			},
		},
		{
			name:  "Modulo Floats",
			input: "10.0 % 3.0",
			diagnostics: []checker.Diagnostic{
				{Kind: checker.Error, Message: "The '%' operator can only be used for integer scalars"},
			},
		},
		{
			name: "Greater than for Ints",
			input: strings.Join([]string{
				"1 > 2",
				"3 > -4",
			}, "\n"),
			output: &checker.Program{
				Statements: []checker.Statement{
					{
						Expr: &checker.IntGreater{
							Left:  &checker.IntLiteral{1},
							Right: &checker.IntLiteral{2},
						},
					},
					{
						Expr: &checker.IntGreater{
							Left:  &checker.IntLiteral{3},
							Right: &checker.Negation{&checker.IntLiteral{4}},
						},
					},
				},
			},
		},
		{
			name: "Greater than or equal for Ints",
			input: strings.Join([]string{
				"1 >= 2",
				"3 >= -4",
			}, "\n"),
			output: &checker.Program{
				Statements: []checker.Statement{
					{
						Expr: &checker.IntGreaterEqual{
							Left:  &checker.IntLiteral{1},
							Right: &checker.IntLiteral{2},
						},
					},
					{
						Expr: &checker.IntGreaterEqual{
							Left:  &checker.IntLiteral{3},
							Right: &checker.Negation{&checker.IntLiteral{4}},
						},
					},
				},
			},
		},
		{
			name: "Greater than for Floats",
			input: strings.Join([]string{
				"1.0 > 2.0",
				"3.0 > -4.5",
			}, "\n"),
			output: &checker.Program{
				Statements: []checker.Statement{
					{
						Expr: &checker.FloatGreater{
							Left:  &checker.FloatLiteral{1.0},
							Right: &checker.FloatLiteral{2.0},
						},
					},
					{
						Expr: &checker.FloatGreater{
							Left:  &checker.FloatLiteral{3.0},
							Right: &checker.Negation{&checker.FloatLiteral{4.5}},
						},
					},
				},
			},
		},
		{
			name: "Greater than or equal for Floats",
			input: strings.Join([]string{
				"1.0 >= 2.0",
				"3.0 >= -4.5",
			}, "\n"),
			output: &checker.Program{
				Statements: []checker.Statement{
					{
						Expr: &checker.FloatGreaterEqual{
							Left:  &checker.FloatLiteral{1.0},
							Right: &checker.FloatLiteral{2.0},
						},
					},
					{
						Expr: &checker.FloatGreaterEqual{
							Left:  &checker.FloatLiteral{3.0},
							Right: &checker.Negation{&checker.FloatLiteral{4.5}},
						},
					},
				},
			},
		},
		{
			name: "Less than for Ints",
			input: strings.Join([]string{
				"1 < 2",
				"3 < -4",
			}, "\n"),
			output: &checker.Program{
				Statements: []checker.Statement{
					{
						Expr: &checker.IntLess{
							Left:  &checker.IntLiteral{1},
							Right: &checker.IntLiteral{2},
						},
					},
					{
						Expr: &checker.IntLess{
							Left:  &checker.IntLiteral{3},
							Right: &checker.Negation{&checker.IntLiteral{4}},
						},
					},
				},
			},
		},
		{
			name: "Less than or equal for Ints",
			input: strings.Join([]string{
				"1 <= 2",
				"3 <= -4",
			}, "\n"),
			output: &checker.Program{
				Statements: []checker.Statement{
					{
						Expr: &checker.IntLessEqual{
							Left:  &checker.IntLiteral{1},
							Right: &checker.IntLiteral{2},
						},
					},
					{
						Expr: &checker.IntLessEqual{
							Left:  &checker.IntLiteral{3},
							Right: &checker.Negation{&checker.IntLiteral{4}},
						},
					},
				},
			},
		},
		{
			name: "Less than for Floats",
			input: strings.Join([]string{
				"1.0 < 2.0",
				"3.0 < -4.5",
			}, "\n"),
			output: &checker.Program{
				Statements: []checker.Statement{
					{
						Expr: &checker.FloatLess{
							Left:  &checker.FloatLiteral{1.0},
							Right: &checker.FloatLiteral{2.0},
						},
					},
					{
						Expr: &checker.FloatLess{
							Left:  &checker.FloatLiteral{3.0},
							Right: &checker.Negation{&checker.FloatLiteral{4.5}},
						},
					},
				},
			},
		},
		{
			name: "Less than or equal for Floats",
			input: strings.Join([]string{
				"1.0 <= 2.0",
				"3.0 <= -4.5",
			}, "\n"),
			output: &checker.Program{
				Statements: []checker.Statement{
					{
						Expr: &checker.FloatLessEqual{
							Left:  &checker.FloatLiteral{1.0},
							Right: &checker.FloatLiteral{2.0},
						},
					},
					{
						Expr: &checker.FloatLessEqual{
							Left:  &checker.FloatLiteral{3.0},
							Right: &checker.Negation{&checker.FloatLiteral{4.5}},
						},
					},
				},
			},
		},
	}

	run(t, tests)
}
func TestEqualityComparisons(t *testing.T) {
	run(t, []test{
		{
			name: "nullable primitive equality is allowed",
			input: strings.Join([]string{
				`Maybe::new(1) == Maybe::new()`,
			}, "\n"),
		},
		{
			name: "untyped Maybe::new on left infers concrete nullable type from right",
			input: strings.Join([]string{
				`fn f(x: Str?) Bool { Maybe::new() != x }`,
			}, "\n"),
		},
		{
			name: "untyped Maybe::new on right infers concrete nullable type from left",
			input: strings.Join([]string{
				`fn f(x: Str?) Bool { x != Maybe::new() }`,
			}, "\n"),
		},
		{
			name: "untyped Maybe::new on left infers from typed Maybe::new on right",
			input: strings.Join([]string{
				`Maybe::new() == Maybe::new(1)`,
			}, "\n"),
		},
		{
			name: "untyped Maybe::new on left rejects non-comparable right nullable type",
			input: strings.Join([]string{
				`Maybe::new() == Maybe::new([1])`,
			}, "\n"),
			diagnostics: []checker.Diagnostic{
				{Kind: checker.Error, Message: "Invalid: [Int]? == [Int]?"},
			},
		},
		{
			name: "two unconstrained Maybe::new constructors in equality are rejected",
			input: strings.Join([]string{
				`Maybe::new() == Maybe::new()`,
			}, "\n"),
			diagnostics: []checker.Diagnostic{
				{Kind: checker.Error, Message: "Unresolved generic: $T"},
			},
		},
		{
			name: "untyped Maybe::new equality with generic nullable parameter succeeds",
			input: strings.Join([]string{
				`fn left_generic(x: $T?) Bool { Maybe::new() == x }`,
				`fn right_generic(x: $T?) Bool { x == Maybe::new() }`,
			}, "\n"),
		},
		{
			name: "nullable list equality is rejected",
			input: strings.Join([]string{
				`let a: [Int] = [1]`,
				`Maybe::new(a) == Maybe::new(a)`,
			}, "\n"),
			diagnostics: []checker.Diagnostic{
				{Kind: checker.Error, Message: "Invalid: [Int]? == [Int]?"},
			},
		},
		{
			name: "Mismatched Maybe equality reports an error",
			input: strings.Join([]string{
				`Maybe::new(1) == Maybe::new("x")`,
			}, "\n"),
			diagnostics: []checker.Diagnostic{
				{Kind: checker.Error, Message: "Invalid: Int? == Str?"},
			},
		},
		{
			name: "Equality between primitives",
			input: strings.Join([]string{
				"1 == 2",
				"10.2 == 21.4",
				"true == false",
				`"hello" == "world"`,
				`1 == false`,
			}, "\n"),
			output: &checker.Program{
				Statements: []checker.Statement{
					{
						Expr: &checker.Equality{
							&checker.IntLiteral{1},
							&checker.IntLiteral{2},
						},
					},
					{
						Expr: &checker.Equality{
							&checker.FloatLiteral{10.2},
							&checker.FloatLiteral{21.4},
						},
					},
					{
						Expr: &checker.Equality{
							&checker.BoolLiteral{true},
							&checker.BoolLiteral{false},
						},
					},
					{
						Expr: &checker.Equality{
							&checker.StrLiteral{"hello"},
							&checker.StrLiteral{"world"},
						},
					},
				},
			},
			diagnostics: []checker.Diagnostic{
				{Kind: checker.Error, Message: "Invalid: Int == Bool"},
			},
		},
		{
			name: "Inequality between primitives",
			input: strings.Join([]string{
				"1 != 2",
				"10.2 != 21.4",
				"true != false",
				`"hello" != "world"`,
				`1 != false`,
			}, "\n"),
			output: &checker.Program{
				Statements: []checker.Statement{
					{
						Expr: &checker.Inequality{
							&checker.IntLiteral{1},
							&checker.IntLiteral{2},
						},
					},
					{
						Expr: &checker.Inequality{
							&checker.FloatLiteral{10.2},
							&checker.FloatLiteral{21.4},
						},
					},
					{
						Expr: &checker.Inequality{
							&checker.BoolLiteral{true},
							&checker.BoolLiteral{false},
						},
					},
					{
						Expr: &checker.Inequality{
							&checker.StrLiteral{"hello"},
							&checker.StrLiteral{"world"},
						},
					},
				},
			},
			diagnostics: []checker.Diagnostic{
				{Kind: checker.Error, Message: "Invalid: Int != Bool"},
			},
		},
	})
}
func TestEnumToIntComparisons(t *testing.T) {
	run(t, []test{
		{
			name: "Enum can be compared to Int with equality",
			input: strings.Join([]string{
				`enum Status { active, inactive, pending }`,
				`let status = Status::active`,
				`status == 0`,
			}, "\n"),
		},
		{
			name: "Int can be compared to Enum with equality",
			input: strings.Join([]string{
				`enum HttpStatus { Ok = 200, NotFound = 404 }`,
				`let code: Int = 404`,
				`code == HttpStatus::NotFound`,
			}, "\n"),
		},
		{
			name: "Enum can be compared to Int with relational operators",
			input: strings.Join([]string{
				`enum Priority { low = 0, medium = 50, high = 100 }`,
				`let priority = Priority::medium`,
				`priority < 75`,
			}, "\n"),
		},
		{
			name: "Int can be compared to Enum with relational operators",
			input: strings.Join([]string{
				`enum Priority { low = 0, medium = 50, high = 100 }`,
				`let threshold: Int = 75`,
				`threshold >= Priority::high`,
			}, "\n"),
		},
	})
}
func TestChainedComparisons(t *testing.T) {
	run(t, []test{
		{
			name:  "Chained comparison with equality operators should error",
			input: "1 < 2 == 1",
			output: &checker.Program{
				Statements: []checker.Statement{},
			},
			diagnostics: []checker.Diagnostic{
				{Kind: checker.Error, Message: "equality operators cannot be chained"},
			},
		},
		{
			name:  "Chained comparison with inequality operators should error",
			input: "1 < 2 != 1",
			output: &checker.Program{
				Statements: []checker.Statement{},
			},
			diagnostics: []checker.Diagnostic{
				{Kind: checker.Error, Message: "equality operators cannot be chained"},
			},
		},
	})
}
func TestBooleanOperations(t *testing.T) {
	run(t, []test{
		{
			name: "Boolean operations",
			input: strings.Join([]string{
				"let never = true and false",
				"let always = true or false",
				"let invalid = 5 and true",
			}, "\n"),
			output: &checker.Program{
				Statements: []checker.Statement{
					{Stmt: &checker.VariableDef{
						Name: "never",
						Value: &checker.And{
							Left:  &checker.BoolLiteral{Value: true},
							Right: &checker.BoolLiteral{Value: false},
						},
					}},
					{Stmt: &checker.VariableDef{
						Name: "always",
						Value: &checker.Or{
							Left:  &checker.BoolLiteral{Value: true},
							Right: &checker.BoolLiteral{Value: false},
						},
					}},
				},
			},
			diagnostics: []checker.Diagnostic{
				{Kind: checker.Error, Message: "The 'and' operator can only be used between Bools"},
			},
		},
	})
}
func TestParenthesizedExpressions(t *testing.T) {
	run(t, []test{
		{
			name:  "arithmatic",
			input: "(30 + 20) * 4",
			output: &checker.Program{
				Statements: []checker.Statement{
					{
						Expr: &checker.IntMultiplication{
							Left:  &checker.IntAddition{&checker.IntLiteral{30}, &checker.IntLiteral{20}},
							Right: &checker.IntLiteral{4},
						},
					},
				},
			},
		},
		{
			name:  "logical",
			input: "(true and true) or (true and false)",
			output: &checker.Program{
				Statements: []checker.Statement{
					{
						Expr: &checker.Or{
							&checker.And{&checker.BoolLiteral{true}, &checker.BoolLiteral{true}},
							&checker.And{&checker.BoolLiteral{true}, &checker.BoolLiteral{false}},
						},
					},
				},
			},
		},
	})
}
func TestIfStatements(t *testing.T) {
	run(t, []test{
		{
			name: "Simple if statement",
			input: strings.Join([]string{
				`let is_on = true`,
				`if is_on {
				  "on"
				}`,
			}, "\n"),
			output: &checker.Program{
				Statements: []checker.Statement{
					{
						Stmt: &checker.VariableDef{
							Mutable: false,
							Name:    "is_on",
							Value:   &checker.BoolLiteral{true},
						},
					},
					{
						Expr: &checker.If{
							Branches: []checker.IfBranch{{
								Condition: &checker.Variable{},
								Body: &checker.Block{
									// The `if` is the final statement of a Void body, so its value is discarded.
									DiscardFinalValue: true,
									Stmts: []checker.Statement{
										{Expr: &checker.StrLiteral{"on"}},
									},
								},
							}},
						},
					},
				},
			},
		},
		{
			name: "The condition expression must be a boolean",
			input: strings.Join([]string{
				`if 20 {
				  let foo = "bar"
				}`,
			}, "\n"),
			diagnostics: []checker.Diagnostic{
				{Kind: checker.Error, Message: "If conditions must be boolean expressions"},
			},
		},
		{
			name: "Else clause",
			input: strings.Join([]string{
				`if true {
				  "bar"
				} else {
				  "baz"
				}`,
			}, "\n"),
			output: &checker.Program{
				Statements: []checker.Statement{
					{
						Expr: &checker.If{
							Branches: []checker.IfBranch{{
								Condition: &checker.BoolLiteral{true},
								Body: &checker.Block{
									// The `if` is the final statement of a Void body, so its value is discarded.
									DiscardFinalValue: true,
									Stmts: []checker.Statement{
										{Expr: &checker.StrLiteral{"bar"}},
									},
								},
							}},
							Else: &checker.Block{
								// The `if` is the final statement of a Void body, so its value is discarded.
								DiscardFinalValue: true,
								Stmts: []checker.Statement{
									{Expr: &checker.StrLiteral{"baz"}},
								},
							},
						},
					},
				},
			},
		},
		{
			name: "Else If clause",
			input: strings.Join([]string{
				`if true {
				  "bar"
				} else if false {
				  "baz"
				} else {
				  "qux"
				}`,
			}, "\n"),
			output: &checker.Program{
				Statements: []checker.Statement{
					{
						Expr: &checker.If{
							Branches: []checker.IfBranch{
								{
									Condition: &checker.BoolLiteral{true},
									Body: &checker.Block{
										// The `if` is the final statement of a Void body, so its value is discarded.
										DiscardFinalValue: true,
										Stmts: []checker.Statement{
											{Expr: &checker.StrLiteral{"bar"}},
										},
									},
								},
								{
									Condition: &checker.BoolLiteral{false},
									Body: &checker.Block{
										// The `if` is the final statement of a Void body, so its value is discarded.
										DiscardFinalValue: true,
										Stmts: []checker.Statement{
											{Expr: &checker.StrLiteral{"baz"}},
										},
									},
								},
							},
							Else: &checker.Block{
								// The `if` is the final statement of a Void body, so its value is discarded.
								DiscardFinalValue: true,
								Stmts: []checker.Statement{
									{Expr: &checker.StrLiteral{"qux"}},
								},
							},
						},
					},
				},
			},
		},
		{
			name: "Branches must have consistent return type",
			input: strings.Join([]string{
				"fn pick() Int {",
				"  if true {",
				"    1",
				"  } else {",
				"    false",
				"  }",
				"}",
			}, "\n"),
			diagnostics: []checker.Diagnostic{
				{Kind: checker.Error, Message: "All branches must have the same result type"},
			},
		},
	})
}
func TestForLoops(t *testing.T) {
	run(t, []test{
		{
			name: "Iterating over a numeric range",
			input: strings.Join([]string{
				`mut count = 0`,
				`for i in 1..10 {`,
				`  count = count + i`,
				`}`,
			}, "\n"),
			output: &checker.Program{
				Statements: []checker.Statement{
					{
						Stmt: &checker.VariableDef{
							Mutable: true,
							Name:    "count",
							Value:   &checker.IntLiteral{0},
						},
					},
					{
						Stmt: &checker.ForIntRange{
							Cursor: "i",
							Start:  &checker.IntLiteral{1},
							End:    &checker.IntLiteral{10},
							Body: &checker.Block{
								Stmts: []checker.Statement{
									{
										Stmt: &checker.Reassignment{
											Target: &checker.Variable{},
											Value: &checker.IntAddition{
												Left:  &checker.Variable{},
												Right: &checker.Variable{},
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
			name: "The range must be between numbers",
			input: strings.Join([]string{
				`for i in 1..true {}`,
			}, "\n"),
			diagnostics: []checker.Diagnostic{
				{Kind: checker.Error, Message: "Invalid range: Int..Bool"},
			},
		},
		{
			name: "Iterating over a string",
			input: strings.Join([]string{
				`let string = "hello"`,
				`for c in string {`,
				`  c`,
				`}`,
			}, "\n"),
			output: &checker.Program{
				Statements: []checker.Statement{
					{
						Stmt: &checker.VariableDef{
							Name: "string",
							Value: &checker.StrLiteral{
								Value: "hello",
							},
						},
					},
					{Stmt: &checker.ForInStr{
						Cursor: "c",
						Value:  &checker.Variable{},
						Body: &checker.Block{
							Stmts: []checker.Statement{
								{Expr: &checker.Variable{}},
							},
						},
					}},
				},
			},
		},
		{
			name: "Iterating up to a number, is sugar for 0..n",
			input: strings.Join([]string{
				`for i in 20 {`,
				`  i`,
				`}`,
			}, "\n"),
			output: &checker.Program{
				Statements: []checker.Statement{
					{
						Stmt: &checker.ForIntRange{
							Cursor: "i",
							Start:  &checker.IntLiteral{0},
							End:    &checker.IntLiteral{20},
							Body: &checker.Block{
								Stmts: []checker.Statement{
									{Expr: &checker.Variable{}},
								},
							},
						},
					},
				},
			},
		},
		{
			name:  "Cannot iterate over a boolean",
			input: `for b in false {}`,
			diagnostics: []checker.Diagnostic{
				{Kind: checker.Error, Message: "Cannot iterate over a Bool"},
			},
		},
	})
}
func TestLoopingOverMaps(t *testing.T) {
	run(t, []test{
		{
			name: "valid",
			input: `
			for key, val in ["hello":5, "world": 5] {
				"{key} = {val}"
			}`,
			output: &checker.Program{
				Statements: []checker.Statement{
					{
						Stmt: &checker.ForInMap{
							Key: "key",
							Val: "val",
							Map: &checker.MapLiteral{
								Keys:      []checker.Expression{&checker.StrLiteral{"hello"}, &checker.StrLiteral{"world"}},
								Values:    []checker.Expression{&checker.IntLiteral{5}, &checker.IntLiteral{5}},
								KeyType:   checker.Str,
								ValueType: checker.Int,
							},
							Body: &checker.Block{
								Stmts: []checker.Statement{
									{
										Expr: &checker.TemplateStr{
											Chunks: []checker.Expression{
												&checker.StrLiteral{},
												&checker.Variable{},
												&checker.TemplateStr{Chunks: []checker.Expression{
													&checker.StrLiteral{" = "},
													&checker.IntMethod{
														Subject: &checker.Variable{},
														Kind:    checker.IntToStr,
													},
												}},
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
func TestTraditionalForLoop(t *testing.T) {
	run(t, []test{
		{
			name: "Basic C-style for loop",
			input: strings.Join([]string{
				`for mut i = 0; i < 10; i = i + 1 {`,
				`  i`,
				`}`,
			}, "\n"),
			output: &checker.Program{
				Statements: []checker.Statement{
					{
						Stmt: &checker.ForLoop{
							Init: &checker.VariableDef{
								Mutable: true,
								Name:    "i",
								Value:   &checker.IntLiteral{0},
							},
							Condition: &checker.IntLess{
								Left:  &checker.Variable{},
								Right: &checker.IntLiteral{10},
							},
							Update: &checker.Reassignment{
								Target: &checker.Variable{},
								Value: &checker.IntAddition{
									Left:  &checker.Variable{},
									Right: &checker.IntLiteral{1},
								},
							},
							Body: &checker.Block{
								Stmts: []checker.Statement{
									{Expr: &checker.Variable{}},
								},
							},
						},
					},
				},
			},
		},
		{
			name: "For loop condition must be boolean",
			input: strings.Join([]string{
				`for mut i = 0; i; i = i + 1 {}`,
			}, "\n"),
			diagnostics: []checker.Diagnostic{
				{Kind: checker.Error, Message: "For loop condition must be a boolean expression"},
			},
		},
	})
}
func TestUnsupportedSameTypeRangeReportsDiagnostic(t *testing.T) {
	tests := []struct {
		name    string
		source  string
		message string
	}{
		{"float", "for value in 1.0..2.0 {}\n", "Cannot create range of Float64"},
		{"boolean", "for value in false..true {}\n", "Cannot create range of Bool"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			result := parse.Parse([]byte(tt.source), "test.ard")
			if len(result.Errors) > 0 {
				t.Fatalf("parse errors: %v", result.Errors)
			}
			c := checker.New("test.ard", checker.WrapStatementRuns(result.Program), nil)
			defer func() {
				if recovered := recover(); recovered != nil {
					t.Fatalf("checker panicked: %v", recovered)
				}
			}()
			c.Check()
			want := []checker.Diagnostic{{Kind: checker.Error, Message: tt.message}}
			if diff := cmp.Diff(want, c.Diagnostics(), compareOptions); diff != "" {
				t.Fatalf("diagnostics mismatch (-want +got):\n%s", diff)
			}
		})
	}
}

func TestWhileLoops(t *testing.T) {
	run(t, []test{
		{
			name: "Simple condition",
			input: strings.Join([]string{
				`mut count = 10`,
				`while count > 0 {`,
				`  count = count - 1`,
				`}`,
			}, "\n"),
			output: &checker.Program{
				Statements: []checker.Statement{
					{
						Stmt: &checker.VariableDef{
							Mutable: true,
							Name:    "count",
							Value:   &checker.IntLiteral{10},
						},
					},
					{
						Stmt: &checker.WhileLoop{
							Condition: &checker.IntGreater{
								Left:  &checker.Variable{},
								Right: &checker.IntLiteral{0},
							},
							Body: &checker.Block{
								Stmts: []checker.Statement{
									{
										Stmt: &checker.Reassignment{
											Target: &checker.Variable{},
											Value: &checker.IntSubtraction{
												Left:  &checker.Variable{},
												Right: &checker.IntLiteral{1},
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
			name: "While loop condition must be boolean",
			input: strings.Join([]string{
				`while 42 {`,
				`  42`,
				`}`,
			}, "\n"),
			diagnostics: []checker.Diagnostic{
				{Kind: checker.Error, Message: "While loop condition must be a boolean expression"},
			},
		},
		{
			name: "Complex condition",
			input: strings.Join([]string{
				`mut i = 0`,
				`mut j = 10`,
				`while i < 5 and j > 0 {`,
				`  i = i + 1`,
				`}`,
			}, "\n"),
			output: &checker.Program{
				Statements: []checker.Statement{
					{
						Stmt: &checker.VariableDef{
							Mutable: true,
							Name:    "i",
							Value:   &checker.IntLiteral{0},
						},
					},
					{
						Stmt: &checker.VariableDef{
							Mutable: true,
							Name:    "j",
							Value:   &checker.IntLiteral{10},
						},
					},
					{
						Stmt: &checker.WhileLoop{
							Condition: &checker.And{
								Left: &checker.IntLess{
									Left:  &checker.Variable{},
									Right: &checker.IntLiteral{5},
								},
								Right: &checker.IntGreater{
									Left:  &checker.Variable{},
									Right: &checker.IntLiteral{0},
								},
							},
							Body: &checker.Block{
								Stmts: []checker.Statement{
									{
										Stmt: &checker.Reassignment{
											Target: &checker.Variable{},
											Value: &checker.IntAddition{
												Left:  &checker.Variable{},
												Right: &checker.IntLiteral{1},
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
func TestMaybes(t *testing.T) {
	run(t, []test{
		{
			name: "Declaring nullables",
			input: `
				mut name: Str? = Maybe::new()
				mut name2 = Maybe::new("Bob")`,
			output: &checker.Program{
				Statements: []checker.Statement{
					{
						Stmt: &checker.VariableDef{
							Mutable: true,
							Name:    "name",
							Value: &checker.ModuleFunctionCall{
								Module: "builtin/Maybe",
								Call: &checker.FunctionCall{
									Name: "none",
									Args: []checker.Expression{},
								},
							},
						},
					},
					{
						Stmt: &checker.VariableDef{
							Mutable: true,
							Name:    "name2",
							Value: &checker.ModuleFunctionCall{
								Module: "builtin/Maybe",
								Call: &checker.FunctionCall{
									Name: "some",
									Args: []checker.Expression{&checker.StrLiteral{"Bob"}},
								},
							},
						},
					},
				},
			},
		},
		{
			name: "Reassigning with nullables",
			input: `
				mut name: Str? = Maybe::new("Joe")
				name = Maybe::new("Bob")
			  name = "Alice"
				name = Maybe::new()`,
			output: &checker.Program{
				Statements: []checker.Statement{
					{
						Stmt: &checker.VariableDef{
							Mutable: true,
							Name:    "name",
							Value: &checker.ModuleFunctionCall{
								Module: "builtin/Maybe",
								Call: &checker.FunctionCall{
									Name: "some",
									Args: []checker.Expression{&checker.StrLiteral{"Joe"}},
								},
							},
						},
					},
					{
						Stmt: &checker.Reassignment{
							Target: &checker.Variable{},
							Value: &checker.ModuleFunctionCall{
								Module: "builtin/Maybe",
								Call: &checker.FunctionCall{
									Name: "some",
									Args: []checker.Expression{&checker.StrLiteral{"Bob"}},
								},
							},
						},
					},
					{
						Stmt: &checker.Reassignment{
							Target: &checker.Variable{},
							Value: &checker.ModuleFunctionCall{
								Module: "builtin/Maybe",
								Call: &checker.FunctionCall{
									Name: "none",
									Args: []checker.Expression{},
								},
							},
						},
					},
				},
			},
			diagnostics: []checker.Diagnostic{
				{Kind: checker.Error, Message: "Type mismatch: Expected Str?, got Str"},
			},
		},
	})
}
func TestLists(t *testing.T) {
	run(t, []test{
		{
			name:  "Empty list",
			input: `let empty: [Int] = []`,
			output: &checker.Program{
				Statements: []checker.Statement{
					{Stmt: &checker.VariableDef{
						Mutable: false,
						Name:    "empty",
						Value: &checker.ListLiteral{
							Elements: []checker.Expression{},
						},
					}},
				},
			},
		},
		{
			name:  "Lists cannot have mixed types",
			input: `let numbers = [1, "two", false]`,
			diagnostics: []checker.Diagnostic{
				{Kind: checker.Error, Message: "Type mismatch: A list can only contain values of single type"},
				{Kind: checker.Error, Message: "Type mismatch: A list can only contain values of single type"},
			},
		},
		{
			name:  "A valid list",
			input: `[1,2,3]`,
			output: &checker.Program{
				Statements: []checker.Statement{
					{
						Expr: &checker.ListLiteral{
							Elements: []checker.Expression{
								&checker.IntLiteral{Value: 1},
								&checker.IntLiteral{Value: 2},
								&checker.IntLiteral{Value: 3},
							},
						},
					},
				},
			},
		},
		{
			name:  "Looping over a list",
			input: `for num,index in [1,2,3] { num }`,
			output: &checker.Program{
				Statements: []checker.Statement{
					{
						Stmt: &checker.ForInList{
							Cursor: "num",
							Index:  "index",
							List: &checker.ListLiteral{
								Elements: []checker.Expression{
									&checker.IntLiteral{Value: 1},
									&checker.IntLiteral{Value: 2},
									&checker.IntLiteral{Value: 3},
								},
							},
							Body: &checker.Block{
								Stmts: []checker.Statement{
									{
										Expr: &checker.Variable{},
									},
								},
							},
						},
					},
				},
			},
		},
		{
			name: "List API",
			input: strings.Join([]string{
				`[1].size()`,
			}, "\n"),
			output: &checker.Program{
				Statements: []checker.Statement{
					{
						Expr: &checker.ListMethod{
							Subject:    &checker.ListLiteral{Elements: []checker.Expression{&checker.IntLiteral{1}}},
							Kind:       checker.ListSize,
							Args:       []checker.Expression{},
							ReturnType: checker.Int,
						},
					},
				},
			},
		},
		{
			name: "An immutable list cannot be changed",
			input: `
			  let list = [1,2,3]
				list.push(4)`,
			diagnostics: []checker.Diagnostic{
				{Kind: checker.Error, Message: "Cannot call mutating method '[Int].push': receiver is not a writable pointer"},
			},
		},
	})
}
func TestMapKeyTypeConstraint(t *testing.T) {
	run(t, []test{
		{
			name:  "nullable key is rejected",
			input: `let m: [Str?: Int] = [:]`,
			diagnostics: []checker.Diagnostic{
				{Kind: checker.Error, Message: "Invalid map key type Str?: map keys must be comparable (primitives, enums, or structs)"},
			},
		},
		{
			name:  "list key is rejected",
			input: `let m: [[Int]: Int] = [:]`,
			diagnostics: []checker.Diagnostic{
				{Kind: checker.Error, Message: "Invalid map key type [Int]: map keys must be comparable (primitives, enums, or structs)"},
			},
		},
		{
			name:  "primitive and enum keys are allowed",
			input: `let ages: [Str: Int] = ["ard": 0]`,
		},
		{
			// Keys are full expressions, checked like any other (#581).
			name: "call, member access, and operator keys are checked",
			input: `
				struct User { id: Int }
				fn key() Int { 1 }
				let user = User{id: 2}
				let inferred = [key(): "one", user.id: "two", user.id + 1: "three"]
				let declared: [Int: Str] = [key(): "one", user.id: "two", user.id + 1: "three"]`,
		},
		{
			name: "a mismatched call key is reported",
			input: `
				fn key() Str { "k" }
				let m: [Int: Str] = [1: "one", key(): "two"]`,
			diagnostics: []checker.Diagnostic{
				{Kind: checker.Error, Message: "Type mismatch: Expected Int, got Str"},
			},
		},
	})
}
func TestMaps(t *testing.T) {
	run(t, []test{
		{
			name:  "Valid map instantiation",
			input: `let ages: [Str:Int] = ["ard":0, "go":15] `,
			output: &checker.Program{
				Statements: []checker.Statement{
					{
						Stmt: &checker.VariableDef{
							Name: "ages",
							Value: &checker.MapLiteral{
								Keys: []checker.Expression{
									&checker.StrLiteral{"ard"},
									&checker.StrLiteral{"go"},
								},
								Values: []checker.Expression{
									&checker.IntLiteral{0},
									&checker.IntLiteral{15},
								},
								KeyType:   checker.Str,
								ValueType: checker.Int,
							},
						},
					},
				},
			},
		},
		{
			name:  "Inferring types with initial values",
			input: `let ages = ["ard":0, "go":15]`,
			output: &checker.Program{
				Statements: []checker.Statement{
					{
						Stmt: &checker.VariableDef{
							Name: "ages",
							Value: &checker.MapLiteral{
								Keys: []checker.Expression{
									&checker.StrLiteral{"ard"},
									&checker.StrLiteral{"go"},
								},
								Values: []checker.Expression{
									&checker.IntLiteral{0},
									&checker.IntLiteral{15},
								},
								KeyType:   checker.Str,
								ValueType: checker.Int,
							},
						},
					},
				},
			},
		},
		{
			name:  "Empty maps need an explicit type",
			input: `let empty = [:]`,
			diagnostics: []checker.Diagnostic{
				{Kind: checker.Error, Message: "Empty maps need an explicit type"},
			},
		},
		{
			name:  "Initial entries must match the declared type",
			input: `let ages: [Str:Int] = [1:1, "two":true]`,
			diagnostics: []checker.Diagnostic{
				{Kind: checker.Error, Message: "Type mismatch: Expected Str, got Int"},
				{Kind: checker.Error, Message: "Type mismatch: Expected Int, got Bool"},
			},
		},
		{
			name:  "In order to infer, all entries must have the same type",
			input: `let peeps = ["joe":true, "jack":100]`,
			diagnostics: []checker.Diagnostic{
				{Kind: checker.Error, Message: "Map value type mismatch: Expected Bool, got Int"},
			},
		},
	})
}
func TestEnums(t *testing.T) {
	run(t, []test{
		{
			name: "Valid enum definition",
			input: `
				enum Color {
					Red,
					Yellow,
					Green
				}
			`,
			output: &checker.Program{
				Statements: []checker.Statement{},
			},
		},
		{
			name:  "Enums must have at least one variant",
			input: `enum Color {}`,
			diagnostics: []checker.Diagnostic{
				{
					Kind:    checker.Error,
					Message: "Enums must have at least one variant",
				},
			},
		},
		{
			name: "Variants must be unique",
			input: strings.Join([]string{
				`enum Color {`,
				`  Blue,`,
				`  Green,`,
				`  Blue`,
				`}`,
			}, "\n"),
			diagnostics: []checker.Diagnostic{
				{
					Kind:    checker.Error,
					Message: "Duplicate variant: Blue",
				},
			},
		},
		{
			name: "Referencing a variant",
			input: strings.Join([]string{
				`enum Color {`,
				`  blue,`,
				`  green,`,
				`  purple`,
				`}`,
				`Color::onyx`,
				`Color.yellow`,
				`let choice: Color = Color::green`,
			}, "\n"),
			output: &checker.Program{
				Statements: []checker.Statement{
					{Stmt: &checker.Enum{Name: "Color", Values: []checker.EnumValue{{Name: "blue", Value: 0}, {Name: "green", Value: 1}, {Name: "purple", Value: 2}}}},
					{
						Stmt: &checker.VariableDef{
							Name:  "choice",
							Value: &checker.EnumVariant{Variant: 1},
						},
					},
				},
			},
			diagnostics: []checker.Diagnostic{
				{Kind: checker.Error, Message: "Undefined: Color::onyx"},
				{Kind: checker.Error, Message: "Undefined: Color.yellow"},
			},
		},
	})
}
func TestEnumValues(t *testing.T) {
	run(t, []test{
		{
			name: "Enum with explicit values",
			input: strings.Join([]string{
				`enum HttpStatus {`,
				`  Ok = 200,`,
				`  Created = 201,`,
				`  Not_Found = 404`,
				`}`,
			}, "\n"),
			output: &checker.Program{
				Statements: []checker.Statement{},
			},
		},
		{
			name: "Enum with auto-incrementing values",
			input: strings.Join([]string{
				`enum Status {`,
				`  Pending,`,
				`  Active = 100,`,
				`  Inactive`,
				`}`,
			}, "\n"),
			output: &checker.Program{
				Statements: []checker.Statement{},
			},
		},
		{
			name: "Duplicate enum values are not allowed",
			input: strings.Join([]string{
				`enum Status {`,
				`  Pending = 1,`,
				`  Active = 1`,
				`}`,
			}, "\n"),
			diagnostics: []checker.Diagnostic{
				{
					Kind:    checker.Error,
					Message: "Duplicate enum value 1 (also used by variant Pending)",
				},
			},
		},
		{
			name: "Auto-incremented values must not duplicate",
			input: strings.Join([]string{
				`enum Status {`,
				`  First = 1,`,
				`  Second,`,
				`  Third = 2`,
				`}`,
			}, "\n"),
			diagnostics: []checker.Diagnostic{
				{
					Kind:    checker.Error,
					Message: "Duplicate enum value 2 (also used by variant Second)",
				},
			},
		},
		{
			name:  "Enum variant values must be integer literals",
			input: `enum Test { X = "not an int" }`,
			diagnostics: []checker.Diagnostic{
				{
					Kind:    checker.Error,
					Message: "Enum variant value must be an integer literal",
				},
			},
		},
	})
}
func TestMatchingOnEnums(t *testing.T) {
	run(t, []test{
		{
			name: "Matching on enums",
			input: strings.Join([]string{
				`enum Direction { up, down }`,
				`let dir = Direction::down`,
				"match dir {",
				`  Direction::up => "north",`,
				`  Direction::down => "south"`,
				`}`,
			}, "\n"),
			output: &checker.Program{
				Statements: []checker.Statement{
					{Stmt: &checker.Enum{Name: "Direction", Values: []checker.EnumValue{{Name: "up", Value: 0}, {Name: "down", Value: 1}}}},
					{
						Stmt: &checker.VariableDef{
							Name:  "dir",
							Value: &checker.EnumVariant{Variant: 1},
						},
					},
					{
						Expr: &checker.PatternMatch{
							Subject: &checker.Variable{},
							Arms: []checker.PatternArm{
								{
									Pattern: &checker.EnumPattern{Variant: 0, Discriminant: 0},
									Body: &checker.Block{Stmts: []checker.Statement{
										{Expr: &checker.StrLiteral{Value: "north"}},
									}},
								},
								{
									Pattern: &checker.EnumPattern{Variant: 1, Discriminant: 1},
									Body: &checker.Block{Stmts: []checker.Statement{
										{Expr: &checker.StrLiteral{Value: "south"}},
									}},
								},
							},
						},
					},
				},
			},
		},
		{
			name: "Enum variant patterns can omit the enum name",
			input: strings.Join([]string{
				`enum Direction { up, down }`,
				`let dir = Direction::down`,
				"match dir {",
				`  up => "north",`,
				`  down => "south"`,
				`}`,
			}, "\n"),
			output: &checker.Program{
				Statements: []checker.Statement{
					{Stmt: &checker.Enum{Name: "Direction", Values: []checker.EnumValue{{Name: "up", Value: 0}, {Name: "down", Value: 1}}}},
					{
						Stmt: &checker.VariableDef{
							Name:  "dir",
							Value: &checker.EnumVariant{Variant: 1},
						},
					},
					{
						Expr: &checker.PatternMatch{
							Subject: &checker.Variable{},
							Arms: []checker.PatternArm{
								{
									Pattern: &checker.EnumPattern{Variant: 0, Discriminant: 0},
									Body: &checker.Block{Stmts: []checker.Statement{
										{Expr: &checker.StrLiteral{Value: "north"}},
									}},
								},
								{
									Pattern: &checker.EnumPattern{Variant: 1, Discriminant: 1},
									Body: &checker.Block{Stmts: []checker.Statement{
										{Expr: &checker.StrLiteral{Value: "south"}},
									}},
								},
							},
						},
					},
				},
			},
		},
		{
			name: "Matching on enums should be exhaustive",
			input: strings.Join([]string{
				`enum Direction { up, down, left, right }`,
				"let dir = Direction::down",
				`match dir {`,
				`  Direction::up => "north",`,
				`  Direction::down => "south"`,
				`}`,
			}, "\n"),
			diagnostics: []checker.Diagnostic{
				{
					Kind:    checker.Error,
					Message: "Incomplete match: missing cases for 'Direction::left', 'Direction::right'",
				},
			},
		},
		{
			name: "Duplicate cases are caught",
			input: strings.Join([]string{
				`enum Direction { up, down, left, right }`,
				"let dir = Direction::down",
				`match dir {`,
				`  Direction::up => "north",`,
				`  Direction::down => "south",`,
				`  Direction::left => "west",`,
				`  Direction::down => "south",`,
				`  Direction::right => "east"`,
				`}`,
			}, "\n"),
			diagnostics: []checker.Diagnostic{
				{
					Kind:    checker.Warn,
					Message: "Unreachable match arm: Direction::down",
				},
			},
		},
		{
			name: "Each case must return the same type",
			input: strings.Join([]string{
				`enum Direction { up, down, left, right }`,
				"let dir = Direction::down",
				`match dir {`,
				`  Direction::up => "north",`,
				`  Direction::down => "south",`,
				`  Direction::left => false,`,
				`  Direction::right => "east"`,
				`}`,
			}, "\n"),
			diagnostics: []checker.Diagnostic{
				{
					Kind:    checker.Error,
					Message: "Type mismatch: Expected Str, got Bool",
				},
			},
		},
		{
			name: "A catch-all case can be provided",
			input: strings.Join([]string{
				`enum Direction { up, down, left, right }`,
				"let dir = Direction::down",
				`match dir {`,
				`  Direction::up => "north",`,
				`  Direction::down => "south",`,
				`  _ => "lateral"`,
				`}`,
			}, "\n"),
			output: &checker.Program{
				Statements: []checker.Statement{
					{Stmt: &checker.Enum{Name: "Direction", Values: []checker.EnumValue{{Name: "up", Value: 0}, {Name: "down", Value: 1}, {Name: "left", Value: 2}, {Name: "right", Value: 3}}}},
					{
						Stmt: &checker.VariableDef{
							Name:  "dir",
							Value: &checker.EnumVariant{Variant: 1},
						},
					},
					{
						Expr: &checker.PatternMatch{
							Subject: &checker.Variable{},
							Arms: []checker.PatternArm{
								{
									Pattern: &checker.EnumPattern{Variant: 0, Discriminant: 0},
									Body: &checker.Block{Stmts: []checker.Statement{
										{Expr: &checker.StrLiteral{Value: "north"}},
									}},
								},
								{
									Pattern: &checker.EnumPattern{Variant: 1, Discriminant: 1},
									Body: &checker.Block{Stmts: []checker.Statement{
										{Expr: &checker.StrLiteral{Value: "south"}},
									}},
								},
								{
									Pattern: &checker.WildcardPattern{},
									Body: &checker.Block{Stmts: []checker.Statement{
										{Expr: &checker.StrLiteral{Value: "lateral"}},
									}},
								},
							},
						},
					},
				},
			},
		},
	})
}
func TestMatchingOnBooleans(t *testing.T) {
	run(t, []test{
		{
			name: "Matching on booleans",
			input: strings.Join([]string{
				`let is_big = "foo".size() > 20`,
				`match is_big {`,
				`  true => "big",`,
				`  false => "smol"`,
				`}`,
			}, "\n"),
			output: &checker.Program{
				Statements: []checker.Statement{},
			},
		},
		{
			name: "Matching on booleans should be exhaustive",
			input: strings.Join([]string{
				`let is_big = "foo".size() > 20`,
				`match is_big {`,
				`  true => "big",`,
				`}`,
			}, "\n"),
			diagnostics: []checker.Diagnostic{
				{
					Kind:    checker.Error,
					Message: "Incomplete match: missing case for 'false'",
				},
			},
		},
		{
			name: "Duplicate cases are caught",
			input: strings.Join([]string{
				`let is_big = "foo".size() > 20`,
				`match is_big {`,
				`  true => "big",`,
				`  true => "big",`,
				`  false => "smol",`,
				`}`,
			}, "\n"),
			diagnostics: []checker.Diagnostic{
				{
					Kind:    checker.Warn,
					Message: "Unreachable match arm: true",
				},
			},
		},
		{
			name: "Each case must return the same type",
			input: strings.Join([]string{
				`let is_big = "foo".size() > 20`,
				`match is_big {`,
				`  true => "big",`,
				`  false => 21,`,
				`}`,
			}, "\n"),
			diagnostics: []checker.Diagnostic{
				{
					Kind:    checker.Error,
					Message: "Type mismatch: Expected Str, got Int",
				},
			},
		},
		{
			name: "Value-producing match rejects mixed Void and non-Void branches",
			input: strings.Join([]string{
				`fn side_effect() {}`,
				`let category = match true {`,
				`  true => "explicit",`,
				`  false => side_effect(),`,
				`}`,
			}, "\n"),
			diagnostics: []checker.Diagnostic{
				{Kind: checker.Error, Message: "Type mismatch in match branches: expected Str, got Void"},
			},
		},
		{
			name: "Nested value-producing match rejects mixed Void and non-Void branches",
			input: strings.Join([]string{
				`fn side_effect() {}`,
				`let category = match true {`,
				`  true => match true {`,
				`    true => "explicit",`,
				`    false => side_effect(),`,
				`  },`,
				`  false => side_effect(),`,
				`}`,
			}, "\n"),
			diagnostics: []checker.Diagnostic{
				{Kind: checker.Error, Message: "Type mismatch in match branches: expected Str, got Void"},
			},
		},
		{
			name: "Final discarded block expression can mix Void and non-Void match branches",
			input: strings.Join([]string{
				`fn side_effect() {}`,
				`fn main() {`,
				`  {`,
				`    match true {`,
				`      true => "ignored",`,
				`      false => side_effect(),`,
				`    }`,
				`  }`,
				`}`,
			}, "\n"),
			diagnostics: []checker.Diagnostic{},
		},
		{
			name: "Block expression value rejects mixed Void and non-Void match",
			input: strings.Join([]string{
				`fn side_effect() {}`,
				`let category = {`,
				`  match true {`,
				`    true => "explicit",`,
				`    false => side_effect(),`,
				`  }`,
				`}`,
			}, "\n"),
			diagnostics: []checker.Diagnostic{
				{Kind: checker.Error, Message: "Type mismatch in match branches: expected Str, got Void"},
			},
		},
		{
			name: "Discarded parent expression does not discard child value matches",
			input: strings.Join([]string{
				`struct Box { item: $T }`,
				`fn side_effect() {}`,
				`fn main() {`,
				`  1 + (match true {`,
				`    true => 1,`,
				`    false => side_effect(),`,
				`  })`,
				`  Box{item: match true {`,
				`    true => "x",`,
				`    false => side_effect(),`,
				`  }}`,
				`}`,
			}, "\n"),
			diagnostics: []checker.Diagnostic{
				{Kind: checker.Error, Message: "Type mismatch in match branches: expected Int, got Void"},
				{Kind: checker.Error, Message: "Type mismatch in match branches: expected Str, got Void"},
			},
		},
		{
			name: "Discarded match can mix Void and non-Void branches",
			input: strings.Join([]string{
				`fn side_effect() {}`,
				`match true {`,
				`  true => "ignored",`,
				`  false => side_effect(),`,
				`}`,
			}, "\n"),
			diagnostics: []checker.Diagnostic{},
		},
		{
			name: "A catch-all case covers the remaining boolean",
			input: strings.Join([]string{
				`let is_big = "foo".size() > 20`,
				`match is_big {`,
				`  true => "big",`,
				`  _ => "smol"`,
				`}`,
			}, "\n"),
			diagnostics: []checker.Diagnostic{},
		},
	})
}
func TestMatchArmScope(t *testing.T) {
	run(t, []test{
		{
			name: "Match arm locals do not leak after inferred match expression",
			input: strings.Join([]string{
				`fn main() Int {`,
				`  let x = match true {`,
				`    true => {`,
				`      let y = 1`,
				`      y`,
				`    },`,
				`    false => 2,`,
				`  }`,
				`  y`,
				`}`,
			}, "\n"),
			diagnostics: []checker.Diagnostic{
				{Kind: checker.Error, Message: "Undefined variable: y"},
			},
		},
		{
			name: "Maybe match pattern binding does not leak after inferred match expression",
			input: strings.Join([]string{
				`fn main() Int {`,
				`  let maybe_value: Int? = Maybe::new(1)`,
				`  let x = match maybe_value {`,
				`    value => value,`,
				`    _ => 0,`,
				`  }`,
				`  value`,
				`}`,
			}, "\n"),
			diagnostics: []checker.Diagnostic{
				{Kind: checker.Error, Message: "Undefined variable: value"},
			},
		},
	})
}
func TestMatchingOnStrings(t *testing.T) {
	run(t, []test{
		{
			name: "Matching on strings requires catch-all",
			input: strings.Join([]string{
				`let ext = "md"`,
				`match ext {`,
				`  "md" => "markdown",`,
				`}`,
			}, "\n"),
			diagnostics: []checker.Diagnostic{{Kind: checker.Error, Message: "Incomplete match: missing case for '_'"}},
		},
		{
			name: "Matching on strings rejects duplicate cases",
			input: strings.Join([]string{
				`let ext = "md"`,
				`match ext {`,
				`  "md" => "markdown",`,
				`  "md" => "markdown again",`,
				`  _ => "unknown",`,
				`}`,
			}, "\n"),
			diagnostics: []checker.Diagnostic{{Kind: checker.Warn, Message: `Unreachable match arm: "md"`}},
		},
		{
			name: "Matching on strings rejects non-string patterns",
			input: strings.Join([]string{
				`let ext = "md"`,
				`match ext {`,
				`  1 => "one",`,
				`  _ => "unknown",`,
				`}`,
			}, "\n"),
			diagnostics: []checker.Diagnostic{{Kind: checker.Error, Message: "Pattern in Str match must be a string literal or '_'"}},
		},
	})
}
func TestMatchingOnInts(t *testing.T) {
	run(t, []test{
		{
			name: "Matching on booleans should be exhaustive",
			input: `
			  let int = 100
				match int {
				  -1 => "less",
				  0 => "equal",
					1 => "greater",
				}
			`,
			diagnostics: []checker.Diagnostic{
				{
					Kind:    checker.Error,
					Message: "Incomplete match: missing case for '_'",
				},
			},
		},
		{
			name: "Matching on Int with enum variant patterns",
			input: strings.Join([]string{
				`enum Status { active, inactive, pending }`,
				`let code: Int = 0`,
				`match code {`,
				`  Status::active => "Active",`,
				`  Status::inactive => "Inactive",`,
				`  Status::pending => "Pending",`,
				`  _ => "Unknown"`,
				`}`,
			}, "\n"),
			output: &checker.Program{
				Statements: []checker.Statement{
					{Stmt: &checker.Enum{Name: "Status", Values: []checker.EnumValue{{Name: "active", Value: 0}, {Name: "inactive", Value: 1}, {Name: "pending", Value: 2}}}},
					{
						Stmt: &checker.VariableDef{
							Name:  "code",
							Value: &checker.IntLiteral{Value: 0},
						},
					},
					{
						Expr: &checker.PatternMatch{
							Subject: &checker.Variable{},
							Arms: []checker.PatternArm{
								{Pattern: &checker.IntPattern{Start: 0, End: 0}, Body: &checker.Block{Stmts: []checker.Statement{{Expr: &checker.StrLiteral{Value: "Active"}}}}},
								{Pattern: &checker.IntPattern{Start: 1, End: 1}, Body: &checker.Block{Stmts: []checker.Statement{{Expr: &checker.StrLiteral{Value: "Inactive"}}}}},
								{Pattern: &checker.IntPattern{Start: 2, End: 2}, Body: &checker.Block{Stmts: []checker.Statement{{Expr: &checker.StrLiteral{Value: "Pending"}}}}},
								{Pattern: &checker.WildcardPattern{}, Body: &checker.Block{Stmts: []checker.Statement{{Expr: &checker.StrLiteral{Value: "Unknown"}}}}},
							},
						},
					},
				},
			},
		},
	})
}
func TestGenerics(t *testing.T) {
	run(t, []test{
		{
			name:  "An identity function",
			input: `fn identity(of: $T) $T { of }`,
			output: &checker.Program{
				Statements: []checker.Statement{
					{
						Expr: &checker.FunctionDef{
							Name:       "identity",
							Parameters: []checker.Parameter{{Name: "of", Type: &checker.TypeVar{}}},
							ReturnType: &checker.TypeVar{},
							Body: &checker.Block{
								Stmts: []checker.Statement{
									{Expr: &checker.Variable{}},
								},
							},
						},
					},
				},
			},
		},
		{
			name: "Providing type arguments to normal functions",
			input: `
			  fn identity(of: $T) $T { of }
				2 + identity<Int>(1)
			`,
			output: &checker.Program{
				Statements: []checker.Statement{
					{
						Expr: &checker.FunctionDef{
							Name:       "identity",
							Parameters: []checker.Parameter{{Name: "of", Type: &checker.TypeVar{}}},
							ReturnType: &checker.TypeVar{},
							Body: &checker.Block{
								Stmts: []checker.Statement{
									{Expr: &checker.Variable{}},
								},
							},
						},
					},
					{
						Expr: &checker.IntAddition{
							&checker.IntLiteral{2},
							&checker.FunctionCall{
								Name: "identity",
								Args: []checker.Expression{&checker.IntLiteral{1}},
							},
						},
					},
				},
			},
		},
		{
			name: "Explicit type arguments reject mismatched arguments",
			input: `
			  fn identity(of: $T) $T { of }
				identity<Str>(1)
			`,
			diagnostics: []checker.Diagnostic{
				{Kind: checker.Error, Message: "type mismatch: expected Str, got Int"},
			},
		},
		{
			name: "Generic structs",
			input: `
				struct Box { item: $T }
				impl Box {
					fn mut put(new: $T) {
						self.item = new
					}
				}
				let int_box = &mut Box{ item: 42 }
				let forty_four = int_box.item + 2

				int_box.put(false) // not allowed
			`,
			diagnostics: []checker.Diagnostic{
				{
					Kind:    checker.Error,
					Message: "type mismatch: expected Int, got Bool",
				},
			},
		},
		{
			name: "Multiple generic parameters",
			input: `
				struct Pair { first: $T, second: $U }
				impl Pair {
					fn get_first() $T {
						self.first
					}
					fn get_second() $U {
						self.second
					}
				}
				let pair = Pair{ first: 42, second: "hello" }
				let num = pair.get_first()
				let greeting = pair.get_second()
			`,
			diagnostics: []checker.Diagnostic{},
		},
		{
			name: "Multiple generics with method parameter validation",
			input: `
				struct Pair { first: $T, second: $U }
				impl Pair {
					fn mut swap_first(new: $T) {
						self.first = new
					}
					fn mut swap_second(new: $U) {
						self.second = new
					}
				}
				let pair = &mut Pair{ first: 42, second: "hello" }
				pair.swap_first(100)
				pair.swap_second("world")
				pair.swap_first("wrong") // type error
			`,
			diagnostics: []checker.Diagnostic{
				{
					Kind:    checker.Error,
					Message: "type mismatch: expected Int, got Str",
				},
			},
		},
		{
			name: "Different types for each generic parameter",
			input: `
				struct Pair { first: $T, second: $U }
				impl Pair {
					fn validate_first(val: $T) Bool {
						true
					}
					fn validate_second(val: $U) Bool {
						true
					}
				}
				let pair = Pair{ first: 42, second: "hello" }
				pair.validate_first(100)
				pair.validate_second("world")
				pair.validate_first("wrong") // type error
			`,
			diagnostics: []checker.Diagnostic{
				{
					Kind:    checker.Error,
					Message: "type mismatch: expected Int, got Str",
				},
			},
		},
	})
}
func TestVoidLiteral(t *testing.T) {
	run(t, []test{
		{
			name:  "void literal",
			input: `let unit = ()`,
			output: &checker.Program{
				Statements: []checker.Statement{
					{
						Stmt: &checker.VariableDef{Name: "unit", Value: &checker.VoidLiteral{}},
					},
				},
			},
		},
	})
}
func TestGenericTypeParams(t *testing.T) {
	run(t, []test{
		{
			name: "Explicit type parameters for generic structs",
			input: strings.Join([]string{
				`struct Box { item: $T }`,
				`let box: Box<Int> = Box{ item: 42 }`,
			}, "\n"),
		},
		{
			name: "Multiple type parameters",
			input: strings.Join([]string{
				`struct Pair { first: $T, second: $U }`,
				`let pair: Pair<Int, Str> = Pair{ first: 42, second: "hello" }`,
			}, "\n"),
		},
		{
			name: "Type parameter with nested generic type",
			input: strings.Join([]string{
				`struct Box { item: $T }`,
				`let box: Box<[Int]> = Box{ item: [1, 2, 3] }`,
			}, "\n"),
		},
		{
			name: "Multiple type parameters preserve declaration order rather than field-name order",
			input: strings.Join([]string{
				`struct Weird { zeta: $T, alpha: $U }`,
				`let weird: Weird<Int, Str> = Weird{ zeta: 42, alpha: "hello" }`,
			}, "\n"),
		},
	})
}

func TestReservedBuiltinStructDiagnosticLocation(t *testing.T) {
	result := parse.Parse([]byte("struct Sender {\n  name: Str\n}\n"), "test.ard")
	if len(result.Errors) > 0 {
		t.Fatalf("parse error: %s", result.Errors[0].Message)
	}
	c := checker.New("test.ard", checker.WrapStatementRuns(result.Program), nil)
	c.Check()
	diagnostics := c.Diagnostics()
	if len(diagnostics) != 1 {
		t.Fatalf("diagnostics = %v, want one diagnostic", diagnostics)
	}
	got := diagnostics[0].String()
	if !strings.Contains(got, "test.ard [1:8] Sender is a built-in type and cannot be redeclared") {
		t.Fatalf("diagnostic = %q, want struct name location", got)
	}
}

func TestAsyncStart(t *testing.T) {
	run(t, []test{
		{
			name: "async start accepts void closure",
			input: `use ard/async
fn main() {
  async::start(fn() {})
}`,
		},
		{
			name: "async start rejects missing task",
			input: `use ard/async
fn main() {
  async::start()
}`,
			diagnostics: []checker.Diagnostic{
				{Kind: checker.Error, Message: "missing argument for parameter: task"},
			},
		},
		{
			name: "async start discards a function result",
			input: `use ard/async
fn value() Int { 1 }
fn main() {
  async::start(value)
}`,
		},
	})
}

func TestChan(t *testing.T) {
	run(t, []test{
		{
			name: "channel new/send/recv/close type-check",
			input: `fn main() {
  let unbuffered = Chan::new<Int>()
  let ch = Chan::new<Int>(1)
  ch.send(42)
  let v = ch.recv()
  ch.close()
}`,
		},
		{
			name: "send rejects a mismatched value type",
			input: `fn main() {
  let ch = Chan::new<Int>(1)
  ch.send("wrong")
}`,
			diagnostics: []checker.Diagnostic{
				{Kind: checker.Error, Message: "Type mismatch: Expected Int, got Str"},
			},
		},
		{
			name: "recv yields an optional of the element type",
			input: `fn main() Int {
  let ch = Chan::new<Int>(1)
  ch.send(7)
  ch.recv().expect("v")
}`,
		},
		{
			name: "Chan annotation resolves the element type",
			input: `fn take(ch: Chan<Str>) {
  ch.send("x")
}`,
		},
		{
			name: "Receiver cannot construct channels",
			input: `fn main() {
  let ch = Receiver::new<Int>(1)
}`,
			diagnostics: []checker.Diagnostic{
				{Kind: checker.Error, Message: "Undefined: Receiver::new"},
			},
		},
		{
			name: "Sender cannot construct channels",
			input: `fn main() {
  let ch = Sender::new<Int>(1)
}`,
			diagnostics: []checker.Diagnostic{
				{Kind: checker.Error, Message: "Undefined: Sender::new"},
			},
		},
		{
			name: "reserved channel type name cannot be redeclared",
			input: `struct Sender {
  name: Str
}`,
			diagnostics: []checker.Diagnostic{
				{Kind: checker.Error, Message: "Sender is a built-in type and cannot be redeclared"},
			},
		},
		{
			name: "reserved scalar type name cannot be redeclared",
			input: `struct Int8 {
  value: Int
}`,
			diagnostics: []checker.Diagnostic{
				{Kind: checker.Error, Message: "Int8 is a built-in type and cannot be redeclared"},
			},
		},
	})
}
func TestSelectChecker(t *testing.T) {
	run(t, []test{
		{
			name: "valid select with recv binding, send, discard, and default",
			input: `fn main() {
  let jobs = Chan::new<Int>(1)
  let sink = Chan::new<Int>(0)
  jobs.send(1)
  select {
    let job = jobs.recv() => sink.send(job.expect("j")),
    sink.send(0) => sink.close(),
    jobs.recv() => sink.close(),
    _ => sink.close()
  }
}`,
		},
		{
			name: "send arm rejects a mismatched value type",
			input: `fn main() {
  let ch = Chan::new<Int>(1)
  select {
    ch.send("x") => ch.close(),
    _ => ch.close()
  }
}`,
			diagnostics: []checker.Diagnostic{
				{Kind: checker.Error, Message: "Type mismatch: Expected Int, got Str"},
			},
		},
		{
			name: "arm on a non-channel is rejected",
			input: `fn main() {
  let n = 5
  select {
    n.recv() => {},
    _ => {}
  }
}`,
			diagnostics: []checker.Diagnostic{
				{Kind: checker.Error, Message: "A select arm operates on a channel, but got Int"},
			},
		},
		{
			name: "default arm cannot bind",
			input: `fn main() {
  let ch = Chan::new<Int>(1)
  select {
    let x = _ => {},
    ch.recv() => {}
  }
}`,
			diagnostics: []checker.Diagnostic{
				{Kind: checker.Error, Message: "The default select arm cannot bind a value"},
			},
		},
	})
}
func TestDirectionalChannels(t *testing.T) {
	run(t, []test{
		{
			name: "receiver factory yields a recv-only channel",
			input: `fn main() {
  let ch = Chan::new<Int>(1)
  let rx = ch.receiver()
  let v = rx.recv()
}`,
		},
		{
			name: "receiver rejects send",
			input: `fn main() {
  let ch = Chan::new<Int>(1)
  let rx = ch.receiver()
  rx.send(1)
}`,
			diagnostics: []checker.Diagnostic{
				{Kind: checker.Error, Message: "Undefined: Receiver<Int>.send"},
			},
		},
		{
			name: "sender factory yields a send-only channel with send and close",
			input: `fn main() {
  let ch = Chan::new<Int>(1)
  let tx = ch.sender()
  tx.send(1)
  tx.close()
}`,
		},
		{
			name: "sender rejects recv",
			input: `fn main() {
  let ch = Chan::new<Int>(1)
  let tx = ch.sender()
  let v = tx.recv()
}`,
			diagnostics: []checker.Diagnostic{
				{Kind: checker.Error, Message: "Undefined: Sender<Int>.recv"},
			},
		},
		{
			name: "a bidirectional channel does not implicitly narrow to a receiver",
			input: `fn take(rx: Receiver<Int>) {}
fn main() {
  take(Chan::new<Int>(1))
}`,
			diagnostics: []checker.Diagnostic{
				{Kind: checker.Error, Message: "Type mismatch: Expected Receiver<Int>, got Chan<Int>"},
			},
		},
		{
			name: "select recv arm accepts a receiver",
			input: `fn main() {
  let ch = Chan::new<Int>(1)
  let rx = ch.receiver()
  select {
    let v = rx.recv() => {},
    _ => {}
  }
}`,
		},
		{
			name: "select send arm rejects a receiver",
			input: `fn main() {
  let ch = Chan::new<Int>(1)
  let rx = ch.receiver()
  select {
    rx.send(1) => {},
    _ => {}
  }
}`,
			diagnostics: []checker.Diagnostic{
				{Kind: checker.Error, Message: "send() is not available on Receiver<Int>"},
			},
		},
	})
}

func TestValuePositionIfRequiresElse(t *testing.T) {
	run(t, []test{
		{
			name: "if without else cannot produce a function's return value",
			input: `
				fn grade(x: Int) Int {
					if x > 0 {
						1
					}
				}
			`,
			diagnostics: []checker.Diagnostic{
				{Kind: checker.Error, Message: "if used as a value must have an else branch"},
			},
		},
		{
			name: "else-if chain without a final else cannot produce a value",
			input: `
				fn grade(x: Int) Int {
					if x > 90 {
						1
					} else if x > 80 {
						2
					}
				}
			`,
			diagnostics: []checker.Diagnostic{
				{Kind: checker.Error, Message: "if used as a value must have an else branch"},
			},
		},
		{
			name: "if with else produces a value",
			input: `
				fn grade(x: Int) Int {
					if x > 0 {
						1
					} else {
						0
					}
				}
			`,
			diagnostics: []checker.Diagnostic{},
		},
		{
			name: "statement-position if needs no else",
			input: `
				fn note(x: Int) {
					mut count = 0
					if x > 0 {
						count =+ 1
					}
				}
			`,
			diagnostics: []checker.Diagnostic{},
		},
		{
			name: "closure return inference treats else-less if as void",
			input: `
				let g = fn(x: Int) {
					if x > 0 {
						1
					}
				}
				let y: Int = g(1)
			`,
			diagnostics: []checker.Diagnostic{
				{Kind: checker.Error, Message: "Type mismatch: Expected Int, got Void"},
			},
		},
		{
			name: "closure return inference accepts void if without else",
			input: `
				use go:fmt

				let g = fn(x: Int) {
					if x > 0 {
						fmt::Println(x)
					}
				}
				g(1)
			`,
			diagnostics: []checker.Diagnostic{},
		},
	})
}
