package parse

import (
	"fmt"
	"testing"
)

func TestPostfixDerefExpressionPrecedence(t *testing.T) {
	tests := []struct {
		name   string
		source string
		want   string
	}{
		{name: "identifier", source: "reference.*", want: "deref(reference)"},
		{name: "deref then field", source: "reference.*.field", want: "field(deref(reference),field)"},
		{name: "field then deref", source: "reference.field.*", want: "deref(field(reference,field))"},
		{name: "binary binds less tightly", source: "reference.* + value", want: "add(deref(reference),value)"},
		{name: "comparison binds tighter than not", source: "not reference.* == value", want: "not(equal(deref(reference),value))"},
		{name: "borrow then deref", source: "(&mut value).*", want: "deref(mut(value))"},
		{name: "deref then borrow", source: "&mut reference.*", want: "mut(deref(reference))"},
		{name: "repeated deref", source: "reference.*.*", want: "deref(deref(reference))"},
		{name: "call then deref", source: "load().*", want: "deref(call(load))"},
		{name: "deref then call", source: "reference.*()", want: "invoke(deref(reference))"},
		{name: "deref call then field", source: "reference.*().field", want: "field(invoke(deref(reference)),field)"},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			result := Parse([]byte("let result = "+tt.source+"\n"), "test.ard")
			if len(result.Errors) > 0 {
				t.Fatalf("parse errors: %v", result.Errors)
			}
			if len(result.Program.Statements) != 1 {
				t.Fatalf("statement count = %d, want 1", len(result.Program.Statements))
			}
			declaration, ok := result.Program.Statements[0].(*VariableDeclaration)
			if !ok {
				t.Fatalf("statement = %T, want VariableDeclaration", result.Program.Statements[0])
			}
			if got := derefExpressionShape(t, declaration.Value); got != tt.want {
				t.Fatalf("shape = %q, want %q", got, tt.want)
			}
		})
	}
}

func TestPostfixDerefLocationsIncludeOperator(t *testing.T) {
	result := Parse([]byte("let result = reference.*\n"), "test.ard")
	if len(result.Errors) > 0 {
		t.Fatalf("parse errors: %v", result.Errors)
	}
	dereference := result.Program.Statements[0].(*VariableDeclaration).Value.(*Deref)
	if want := (Location{Start: Point{Row: 1, Col: 14}, End: Point{Row: 1, Col: 24}}); dereference.Location != want {
		t.Fatalf("location = %#v, want %#v", dereference.Location, want)
	}
	if want := (Location{Start: Point{Row: 1, Col: 23}, End: Point{Row: 1, Col: 24}}); dereference.OperatorLocation != want {
		t.Fatalf("operator location = %#v, want %#v", dereference.OperatorLocation, want)
	}
}

func TestPostfixDerefSupportsDotLeadingChain(t *testing.T) {
	result := Parse([]byte("let result = reference\n  .*\n  .field\n"), "test.ard")
	if len(result.Errors) > 0 {
		t.Fatalf("parse errors: %v", result.Errors)
	}
	declaration := result.Program.Statements[0].(*VariableDeclaration)
	if got := derefExpressionShape(t, declaration.Value); got != "field(deref(reference),field)" {
		t.Fatalf("shape = %q", got)
	}
}

func TestPostfixCallsStayOnTheSameSourceLine(t *testing.T) {
	sameLine := Parse([]byte("reference.* ()\n"), "test.ard")
	if len(sameLine.Errors) > 0 {
		t.Fatalf("same-line parse errors: %v", sameLine.Errors)
	}
	if len(sameLine.Program.Statements) != 1 {
		t.Fatalf("same-line statement count = %d, want 1", len(sameLine.Program.Statements))
	}
	if got := derefExpressionShape(t, sameLine.Program.Statements[0]); got != "invoke(deref(reference))" {
		t.Fatalf("same-line shape = %q", got)
	}

	separateLines := Parse([]byte("reference.*\n()\n"), "test.ard")
	if len(separateLines.Errors) > 0 {
		t.Fatalf("separate-line parse errors: %v", separateLines.Errors)
	}
	if len(separateLines.Program.Statements) != 2 {
		t.Fatalf("separate-line statement count = %d, want 2", len(separateLines.Program.Statements))
	}
	if got := derefExpressionShape(t, separateLines.Program.Statements[0]); got != "deref(reference)" {
		t.Fatalf("first separate-line shape = %q", got)
	}
}

func TestPostfixDerefRequiresAdjacentDotAndAt(t *testing.T) {
	for _, source := range []string{
		"let result = reference. @\n",
		"let result = reference@\n",
		"let result = @reference\n",
	} {
		result := Parse([]byte(source), "test.ard")
		if len(result.Errors) == 0 {
			t.Fatalf("expected %q to be rejected", source)
		}
	}
}

func TestPrefixDerefSyntaxIsNotDereference(t *testing.T) {
	// `deref` is an ordinary identifier, so `reference` is a stray token
	// after the declaration rather than a dereference operand.
	result := Parse([]byte("let result = deref reference\n"), "test.ard")
	want := ParseError{
		Location: Location{Start: Point{Row: 1, Col: 20}, End: Point{Row: 1, Col: 28}},
		Message:  "Expected new line after statement",
	}
	if len(result.Errors) != 1 || result.Errors[0] != want {
		t.Fatalf("parse errors = %v, want [%v]", result.Errors, want)
	}
	declaration := result.Program.Statements[0].(*VariableDeclaration)
	identifier, ok := declaration.Value.(*Identifier)
	if !ok || identifier.Name != "deref" {
		t.Fatalf("prefix expression = %#v, want ordinary deref identifier", declaration.Value)
	}
}

func TestDerefIsAnOrdinaryIdentifier(t *testing.T) {
	result := Parse([]byte(`
let deref = 1
fn deref(deref: Int) Int { deref }
struct Value { deref: Int }
impl Value {
  fn deref(deref: Int) Int { self.deref + deref }
}
let value = Value{deref: deref}
value.deref(deref)
`), "test.ard")
	if len(result.Errors) > 0 {
		t.Fatalf("parse errors: %v", result.Errors)
	}
}

func derefExpressionShape(t *testing.T, expression Expression) string {
	t.Helper()
	switch value := expression.(type) {
	case *Identifier:
		return value.Name
	case *MutRef:
		return "mut(" + derefExpressionShape(t, value.Operand) + ")"
	case *Deref:
		return "deref(" + derefExpressionShape(t, value.Operand) + ")"
	case *InstanceProperty:
		return "field(" + derefExpressionShape(t, value.Target) + "," + value.Property.Name + ")"
	case *FunctionCall:
		return "call(" + value.Name + ")"
	case *FunctionValueCall:
		return "invoke(" + derefExpressionShape(t, value.Callee) + ")"
	case *BinaryExpression:
		operator := fmt.Sprint(value.Operator)
		switch value.Operator {
		case Plus:
			operator = "add"
		case Equal:
			operator = "equal"
		}
		return operator + "(" + derefExpressionShape(t, value.Left) + "," + derefExpressionShape(t, value.Right) + ")"
	case *UnaryExpression:
		operator := fmt.Sprint(value.Operator)
		if value.Operator == Not {
			operator = "not"
		}
		return operator + "(" + derefExpressionShape(t, value.Operand) + ")"
	default:
		t.Fatalf("unexpected expression %T", expression)
		return ""
	}
}

// ADR 0073 removed the `.@` dereference; `.*` is the only spelling.
func TestRemovedAtDereferenceIsAParseError(t *testing.T) {
	result := Parse([]byte("let result = reference.@\n"), "test.ard")
	if len(result.Errors) == 0 {
		t.Fatal("expected a parse error")
	}
	got := result.Errors[0]
	wantMessage := "Expected a field or method name after '.'"
	if want := (Point{Row: 1, Col: 24}); got.Location.Start != want || got.Message != wantMessage {
		t.Fatalf("first error = %#v, want %q at %#v", got, wantMessage, want)
	}
}
