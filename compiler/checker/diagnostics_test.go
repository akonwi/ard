package checker_test

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/akonwi/ard/compiler/checker"
	"github.com/akonwi/ard/compiler/parse"
)

func TestExplicitNullableVoidHasStructuredWarning(t *testing.T) {
	tests := []struct {
		name   string
		source string
	}{
		{name: "nullable sugar", source: "let value: Void? = Maybe::new()\n"},
		{name: "generic spelling", source: "let value: Maybe<Void> = Maybe::new()\n"},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			result := parse.Parse([]byte(tt.source), "main.ard")
			if len(result.Errors) > 0 {
				t.Fatalf("parse errors: %v", result.Errors)
			}
			declaration := result.Program.Statements[0].(*parse.VariableDeclaration)
			c := checker.New("main.ard", checker.WrapStatementRuns(result.Program), nil)
			c.Check()

			if c.HasErrors() {
				t.Fatalf("warning made checker fail: %#v", c.Diagnostics())
			}
			if len(c.Diagnostics()) != 1 {
				t.Fatalf("diagnostics = %#v, want one warning", c.Diagnostics())
			}
			diagnostic := c.Diagnostics()[0]
			if diagnostic.Kind != checker.Warn || diagnostic.Code != checker.DiagnosticCodeRedundantNullableVoid {
				t.Fatalf("diagnostic = %#v", diagnostic)
			}
			if diagnostic.Title != "Redundant nullable Void" || diagnostic.Primary.Span.Location != declaration.Type.GetLocation() {
				t.Fatalf("diagnostic = %#v", diagnostic)
			}
		})
	}
}

func TestPrefixDerefSyntaxNoLongerChecksAsDereference(t *testing.T) {
	result := parse.Parse([]byte("mut value = 1\nlet reference = &mut value\nlet snapshot = deref reference\n"), "main.ard")
	// `deref` is an ordinary identifier, so `reference` is rejected as a
	// stray token after the declaration.
	if len(result.Errors) != 1 || result.Errors[0].Message != "Expected new line after statement" {
		t.Fatalf("parse errors = %v, want the stray `reference` token reported", result.Errors)
	}
	c := checker.New("main.ard", checker.WrapStatementRuns(result.Program), nil)
	c.Check()

	diagnostic := requireDiagnosticCode(t, c.Diagnostics(), checker.DiagnosticCodeUndefinedName)
	if diagnostic.Primary.Span.Location.Start.Row != 3 {
		t.Fatalf("diagnostic = %#v", diagnostic)
	}
}

func TestPostfixDerefSyntaxDoesNotWarn(t *testing.T) {
	result := parse.Parse([]byte("mut value = 1\nlet reference = &mut value\nlet snapshot = reference.*\n"), "main.ard")
	if len(result.Errors) > 0 {
		t.Fatalf("parse errors: %v", result.Errors)
	}
	c := checker.New("main.ard", checker.WrapStatementRuns(result.Program), nil)
	c.Check()
	if len(c.Diagnostics()) != 0 {
		t.Fatalf("diagnostics = %#v, want none", c.Diagnostics())
	}
}

func TestInferredMaybeVoidAndVoidResultDoNotWarn(t *testing.T) {
	result := parse.Parse([]byte(`
		let inferred = Maybe::new(())
		let result: Void!Str = Result::ok(())
	`), "main.ard")
	if len(result.Errors) > 0 {
		t.Fatalf("parse errors: %v", result.Errors)
	}
	c := checker.New("main.ard", checker.WrapStatementRuns(result.Program), nil)
	c.Check()
	if len(c.Diagnostics()) != 0 {
		t.Fatalf("diagnostics = %#v, want none", c.Diagnostics())
	}
}

func TestRemainingUnresolvedReferencesHaveStructuredDiagnostics(t *testing.T) {
	tests := []struct {
		name    string
		source  string
		code    checker.DiagnosticCode
		message string
		span    func(*parse.Program) parse.Location
	}{
		{name: "type", source: "let value: Missing = 1", code: checker.DiagnosticCodeUndefinedType, message: "Unrecognized type: Missing"},
		{name: "struct field", source: "struct User { name: Str }\nUser{name: \"A\", missing: 1}", code: checker.DiagnosticCodeUnknownField, message: "Unknown field: missing"},
		{name: "assignment target", source: "missing = 1", code: checker.DiagnosticCodeUndefinedName, message: "Undefined: missing", span: func(program *parse.Program) parse.Location {
			return program.Statements[0].(*parse.VariableAssignment).Target.GetLocation()
		}},
		{name: "static root", source: "Missing::value", code: checker.DiagnosticCodeUndefinedName, message: "Undefined: Missing", span: func(program *parse.Program) parse.Location {
			return program.Statements[0].(*parse.StaticProperty).Target.GetLocation()
		}},
		{name: "enum variant", source: "enum Color { red }\nColor::missing", code: checker.DiagnosticCodeUndefinedEnumVariant, message: "Undefined: Color::missing", span: func(program *parse.Program) parse.Location {
			return program.Statements[1].(*parse.StaticProperty).Target.GetLocation()
		}},
		{name: "undefined struct", source: "Missing{}", code: checker.DiagnosticCodeUndefinedType, message: "Undefined: Missing", span: func(program *parse.Program) parse.Location {
			return program.Statements[0].(*parse.StructInstance).GetLocation()
		}},
		{name: "not a struct", source: "let value = 1\nvalue{}", code: checker.DiagnosticCodeNotAStruct, message: "Undefined: value", span: func(program *parse.Program) parse.Location {
			return program.Statements[1].(*parse.StructInstance).GetLocation()
		}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			result := parse.Parse([]byte(tt.source), "main.ard")
			if len(result.Errors) > 0 {
				t.Fatalf("parse errors: %v", result.Errors)
			}
			c := checker.New("main.ard", checker.WrapStatementRuns(result.Program), nil)
			c.Check()
			for _, diagnostic := range c.Diagnostics() {
				if diagnostic.Message == tt.message {
					if diagnostic.Code != tt.code || diagnostic.Primary.Message == "" {
						t.Fatalf("diagnostic = %#v", diagnostic)
					}
					if tt.span != nil && diagnostic.Primary.Span.Location != tt.span(result.Program) {
						t.Fatalf("primary span = %v, want %v", diagnostic.Primary.Span.Location, tt.span(result.Program))
					}
					return
				}
			}
			t.Fatalf("diagnostics = %#v, missing %q", c.Diagnostics(), tt.message)
		})
	}
}

func TestTypeAndValueSymbolsStayInTheirNamespaces(t *testing.T) {
	tests := []struct {
		name    string
		source  string
		code    checker.DiagnosticCode
		message string
	}{
		{
			name:    "value used as type",
			source:  "fn main() {\n  let value = 1\n  let copy: value = 1\n}\n",
			code:    checker.DiagnosticCodeExpectedType,
			message: "Expected a type, but value is a value",
		},
		{
			name:    "type called as value",
			source:  "type Handler = fn() Str\nfn main() { Handler() }\n",
			code:    checker.DiagnosticCodeNotCallable,
			message: "Not a function: Handler",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			result := parse.Parse([]byte(tt.source), "main.ard")
			if len(result.Errors) > 0 {
				t.Fatalf("parse errors: %v", result.Errors)
			}
			c := checker.New("main.ard", checker.WrapStatementRuns(result.Program), nil)
			c.Check()
			diagnostic := requireDiagnosticCode(t, c.Diagnostics(), tt.code)
			if diagnostic.Message != tt.message || diagnostic.Primary.Message == "" {
				t.Fatalf("diagnostic = %#v", diagnostic)
			}
		})
	}
}

func TestUndefinedMembersInMaybeAccessorChainsHaveStructuredDiagnostics(t *testing.T) {
	prefix := "struct Profile { name: Str }\nfn test() {\n  let profile: Profile? = Maybe::new(Profile{name: \"A\"})\n  try "
	tests := []struct {
		name     string
		expr     string
		location func(parse.Statement) parse.Location
		title    string
		legacy   string
	}{
		{
			name: "field after maybe", expr: "profile.missing",
			location: func(stmt parse.Statement) parse.Location {
				return stmt.(*parse.InstanceProperty).Property.GetLocation()
			},
			title: "Undefined field", legacy: "Undefined: Profile.missing",
		},
		{
			name: "method after maybe", expr: "profile.missing()",
			location: func(stmt parse.Statement) parse.Location { return stmt.(*parse.InstanceMethod).Method.GetLocation() },
			title:    "Undefined method", legacy: "Undefined: Profile.missing",
		},
		{
			name: "later member in chain", expr: "profile.name.missing",
			location: func(stmt parse.Statement) parse.Location {
				return stmt.(*parse.InstanceProperty).Property.GetLocation()
			},
			title: "Undefined field", legacy: "Undefined: Str.missing",
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			result := parse.Parse([]byte(prefix+tt.expr+" -> _ {\n  }\n}\n"), "main.ard")
			if len(result.Errors) > 0 {
				t.Fatalf("parse errors: %v", result.Errors)
			}
			function := result.Program.Statements[len(result.Program.Statements)-1].(*parse.FunctionDeclaration)
			tryExpr := function.Body[len(function.Body)-1].(*parse.Try)
			location := tt.location(tryExpr.Expression)
			c := checker.New("main.ard", checker.WrapStatementRuns(result.Program), nil)
			c.Check()
			if len(c.Diagnostics()) != 1 {
				t.Fatalf("diagnostics = %#v, want one", c.Diagnostics())
			}
			diagnostic := c.Diagnostics()[0]
			if diagnostic.Code != checker.DiagnosticCodeUndefinedMember || diagnostic.Title != tt.title || diagnostic.Message != tt.legacy {
				t.Fatalf("diagnostic = %#v", diagnostic)
			}
			if diagnostic.Primary.Span.Location != location {
				t.Fatalf("primary = %#v, want location %v", diagnostic.Primary, location)
			}
		})
	}
}

func TestUndefinedNamesHaveStructuredDiagnostics(t *testing.T) {
	tests := []struct {
		name    string
		source  string
		title   string
		legacy  string
		message string
	}{
		{name: "variable", source: "missing", title: "Undefined variable", legacy: "Undefined variable: missing", message: "`missing` is not defined in this scope"},
		{name: "function", source: "missing()", title: "Undefined function", legacy: "Undefined function: missing", message: "`missing` is not defined in this scope"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			result := parse.Parse([]byte(tt.source), "main.ard")
			if len(result.Errors) > 0 {
				t.Fatalf("parse errors: %v", result.Errors)
			}
			location := result.Program.Statements[0].GetLocation()
			c := checker.New("main.ard", checker.WrapStatementRuns(result.Program), nil)
			c.Check()
			if len(c.Diagnostics()) != 1 {
				t.Fatalf("diagnostics = %#v, want one", c.Diagnostics())
			}
			diagnostic := c.Diagnostics()[0]
			if diagnostic.Code != checker.DiagnosticCodeUndefinedName || diagnostic.Title != tt.title || diagnostic.Message != tt.legacy {
				t.Fatalf("diagnostic = %#v", diagnostic)
			}
			if diagnostic.Primary.Span.Location != location || diagnostic.Primary.Message != tt.message {
				t.Fatalf("primary = %#v, want location %v", diagnostic.Primary, location)
			}
		})
	}
}

func TestUndefinedInstanceMembersHaveStructuredDiagnostics(t *testing.T) {
	const filePath = "main.ard"
	result := parse.Parse([]byte("\"foo\".length\n\"foo\".save()\n"), filePath)
	if len(result.Errors) > 0 {
		t.Fatalf("parse errors: %v", result.Errors)
	}
	property := result.Program.Statements[0].(*parse.InstanceProperty)
	method := result.Program.Statements[1].(*parse.InstanceMethod)

	c := checker.New(filePath, checker.WrapStatementRuns(result.Program), nil)
	c.Check()
	if len(c.Diagnostics()) != 2 {
		t.Fatalf("diagnostics = %#v, want two", c.Diagnostics())
	}
	tests := []struct {
		diagnostic checker.Diagnostic
		location   parse.Location
		title      string
		legacy     string
	}{
		{diagnostic: c.Diagnostics()[0], location: property.Property.GetLocation(), title: "Undefined field", legacy: "Undefined: Str.length"},
		{diagnostic: c.Diagnostics()[1], location: method.Method.GetLocation(), title: "Undefined method", legacy: "Undefined: Str.save"},
	}
	for _, tt := range tests {
		if tt.diagnostic.Code != checker.DiagnosticCodeUndefinedMember || tt.diagnostic.Title != tt.title || tt.diagnostic.Message != tt.legacy {
			t.Fatalf("diagnostic = %#v", tt.diagnostic)
		}
		if tt.diagnostic.Primary.Span.Location != tt.location {
			t.Fatalf("primary location = %v, want %v", tt.diagnostic.Primary.Span.Location, tt.location)
		}
	}
}

func TestEmptyCollectionDiagnosticsLabelVariableBindings(t *testing.T) {
	tests := []struct {
		name       string
		source     string
		code       checker.DiagnosticCode
		literalLoc func(*parse.VariableDeclaration) parse.Location
	}{
		{"list", "let values = []\n", checker.DiagnosticCodeUntypedEmptyList, func(v *parse.VariableDeclaration) parse.Location { return v.Value.GetLocation() }},
		{"map", "let values = [:]\n", checker.DiagnosticCodeUntypedEmptyMap, func(v *parse.VariableDeclaration) parse.Location { return v.Value.GetLocation() }},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			result := parse.Parse([]byte(tt.source), "main.ard")
			declaration := result.Program.Statements[0].(*parse.VariableDeclaration)
			c := checker.New("main.ard", checker.WrapStatementRuns(result.Program), nil)
			c.Check()
			diagnostic := requireDiagnosticCode(t, c.Diagnostics(), tt.code)
			if diagnostic.Primary.Span.Location != declaration.NameLocation || len(diagnostic.Secondary) != 1 || diagnostic.Secondary[0].Span.Location != tt.literalLoc(declaration) {
				t.Fatalf("diagnostic = %#v", diagnostic)
			}
		})
	}
}

func TestNestedEmptyCollectionDoesNotInheritOuterBinding(t *testing.T) {
	source := "fn id(value: $T) $T { value }\nlet values = [id([])]\n"
	result := parse.Parse([]byte(source), "main.ard")
	declaration := result.Program.Statements[1].(*parse.VariableDeclaration)
	c := checker.New("main.ard", checker.WrapStatementRuns(result.Program), nil)
	c.Check()
	diagnostic := requireDiagnosticCode(t, c.Diagnostics(), checker.DiagnosticCodeUntypedEmptyList)
	if diagnostic.Primary.Span.Location == declaration.NameLocation || len(diagnostic.Secondary) != 0 {
		t.Fatalf("diagnostic inherited outer binding: %#v", diagnostic)
	}
}

func TestEmptyCollectionWithoutBindingLabelsLiteral(t *testing.T) {
	result := parse.Parse([]byte("[]\n"), "main.ard")
	literal := result.Program.Statements[0]
	c := checker.New("main.ard", checker.WrapStatementRuns(result.Program), nil)
	c.Check()
	diagnostic := requireDiagnosticCode(t, c.Diagnostics(), checker.DiagnosticCodeUntypedEmptyList)
	if diagnostic.Primary.Span.Location != literal.GetLocation() || len(diagnostic.Secondary) != 0 {
		t.Fatalf("diagnostic = %#v", diagnostic)
	}
}

func TestStructLiteralDiagnosticsAreStructured(t *testing.T) {
	tests := []struct {
		name          string
		source        string
		code          checker.DiagnosticCode
		legacyMessage string
		secondaries   int
	}{
		{
			name: "duplicate Go field", source: "use go:image\nlet p = image::Point{X: 1, X: 2}\n",
			code: checker.DiagnosticCodeDuplicateStructLiteralField, legacyMessage: "Duplicate field: X", secondaries: 1,
		},
		{
			name: "duplicate Ard field", source: "struct Pair {\n  a: Int,\n  b: Int\n}\nlet p = Pair{a: 1, b: 2, a: 3}\n",
			code: checker.DiagnosticCodeDuplicateStructLiteralField, legacyMessage: "Duplicate field: a", secondaries: 1,
		},
		{
			name: "duplicate Ard module struct field", source: "use ard/list\nlet p = list::IntPartition{selected: [], others: [], selected: []}\n",
			code: checker.DiagnosticCodeDuplicateStructLiteralField, legacyMessage: "Duplicate field: selected", secondaries: 1,
		},
		{
			name: "missing Ard field", source: "struct Person {\n  name: Str,\n  age: Int\n}\nlet p = Person{name: \"Ada\"}\n",
			code: checker.DiagnosticCodeMissingStructFields, legacyMessage: "Missing field: age",
		},
		{
			name: "non-generic Ard struct", source: "struct Point {\n  x: Int\n}\nlet p = Point<Str>{x: 1}\n",
			code: checker.DiagnosticCodeInvalidStructTypeArgs, legacyMessage: "Struct Point does not take type arguments",
		},
		{
			name: "wrong Ard type argument count", source: "struct Box<$T> {\n  value: $T\n}\nlet b = Box<Str, Int>{value: \"x\"}\n",
			code: checker.DiagnosticCodeInvalidStructTypeArgs, legacyMessage: "Expected 1 type argument(s), got 2",
		},
		{
			name: "invalid Go literal target", source: "use go:time\nlet d = time::Duration{}\n",
			code: checker.DiagnosticCodeInvalidGoStructLiteral, legacyMessage: "Go struct literals require a non-pointer Go struct type",
		},
		{
			name: "non-generic Go struct", source: "use go:image\nlet p = image::Point<Int>{X: 1}\n",
			code: checker.DiagnosticCodeInvalidGoStructTypeArgs, legacyMessage: "Go type image::Point is not generic",
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			result := parse.Parse([]byte(tt.source), "main.ard")
			if len(result.Errors) > 0 {
				t.Fatalf("parse errors: %v", result.Errors)
			}
			c := checker.New("main.ard", checker.WrapStatementRuns(result.Program), nil, checker.CheckOptions{GoResolver: standardLibraryGoResolver(t)})
			c.Check()
			diagnostic := requireDiagnosticCode(t, c.Diagnostics(), tt.code)
			if diagnostic.Message != tt.legacyMessage || len(diagnostic.Secondary) != tt.secondaries {
				t.Fatalf("diagnostic = %#v", diagnostic)
			}
		})
	}
}

func TestGenericGoFunctionDiagnosticsAreStructured(t *testing.T) {
	root := t.TempDir()
	writeGoGenericFuncPackage(t, root)
	resolver := checker.NewGoPackagesResolver(root, nil)
	tests := []struct {
		name          string
		source        string
		code          checker.DiagnosticCode
		legacyMessage string
		secondaries   int
	}{
		{
			name: "inference conflict", source: "use go:example.com/app/ffi\nlet value = ffi::Pair(\"first\", 2)\n",
			code: checker.DiagnosticCodeConflictingGoTypeInference, legacyMessage: "Conflicting inferred type arguments for T: Str and Int", secondaries: 1,
		},
		{
			name: "wrong type argument count", source: "use go:example.com/app/ffi\nfn f(c: &mut ffi::StateCtx) { ffi::StateValue<Str, Int>(c) }\n",
			code: checker.DiagnosticCodeInvalidGoFunctionTypeArgs, legacyMessage: "Go function ffi::StateValue expects 1 type argument(s), got 2",
		},
		{
			name: "uninferable type argument", source: "use go:example.com/app/ffi\nfn f(c: &mut ffi::StateCtx) { ffi::StateValue(c) }\n",
			code: checker.DiagnosticCodeGoTypeInferenceFailure, legacyMessage: "Could not infer type argument T for Go function ffi::StateValue",
		},
		{
			name: "constraint", source: "use go:example.com/app/ffi\nlet first = ffi::First<[Int]>([[1], [2]])\n",
			code: checker.DiagnosticCodeGoConstraintViolation, legacyMessage: "Type argument [Int] does not satisfy Go constraint comparable",
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			result := parse.Parse([]byte(tt.source), "main.ard")
			c := checker.New("main.ard", checker.WrapStatementRuns(result.Program), nil, checker.CheckOptions{GoResolver: resolver})
			c.Check()
			diagnostic := requireDiagnosticCode(t, c.Diagnostics(), tt.code)
			if diagnostic.Message != tt.legacyMessage || diagnostic.Primary.Span.FilePath != "main.ard" || len(diagnostic.Secondary) != tt.secondaries {
				t.Fatalf("diagnostic = %#v", diagnostic)
			}
		})
	}
}

func TestNestedGenericGoFunctionConflictLabelsBoundType(t *testing.T) {
	root := t.TempDir()
	writeGoGenericFuncPackage(t, root)
	resolver := checker.NewGoPackagesResolver(root, nil)
	result := parse.Parse([]byte("use go:example.com/app/ffi\nlet value = ffi::SlicePair([\"first\"], [2])\n"), "main.ard")
	c := checker.New("main.ard", checker.WrapStatementRuns(result.Program), nil, checker.CheckOptions{GoResolver: resolver})
	c.Check()
	diagnostic := requireDiagnosticCode(t, c.Diagnostics(), checker.DiagnosticCodeConflictingGoTypeInference)
	if diagnostic.Message != "Conflicting inferred type arguments for T: Str and [Int]" || diagnostic.Primary.Message != "this infers `T` as `Int`" {
		t.Fatalf("diagnostic = %#v", diagnostic)
	}
}

func TestGenericGoStructInferenceDiagnosticsAreStructured(t *testing.T) {
	root := t.TempDir()
	writeGoGenericStructPackage(t, root)
	resolver := checker.NewGoPackagesResolver(root, nil)
	tests := []struct {
		name          string
		source        string
		code          checker.DiagnosticCode
		legacyMessage string
		secondaries   int
	}{
		{
			name: "conflict", source: "use go:example.com/app/ffi\nlet radio = ffi::Radio{Value: \"compact\", GroupValue: 1}\n",
			code: checker.DiagnosticCodeConflictingGoTypeInference, legacyMessage: "Conflicting inferred type arguments for T: Str and Int", secondaries: 1,
		},
		{
			name: "uninferable", source: "use go:example.com/app/ffi\nlet box = ffi::Box{Label: \"empty\"}\n",
			code: checker.DiagnosticCodeGoTypeInferenceFailure, legacyMessage: "Could not infer type argument T for Go type ffi::Box",
		},
		{
			name: "constraint", source: "use go:example.com/app/ffi\nlet radio = ffi::Radio<[Int]>{Value: [1], GroupValue: [2]}\n",
			code: checker.DiagnosticCodeGoConstraintViolation, legacyMessage: "Type argument [Int] does not satisfy Go constraint comparable",
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			result := parse.Parse([]byte(tt.source), "main.ard")
			c := checker.New("main.ard", checker.WrapStatementRuns(result.Program), nil, checker.CheckOptions{GoResolver: resolver})
			c.Check()
			diagnostic := requireDiagnosticCode(t, c.Diagnostics(), tt.code)
			if diagnostic.Message != tt.legacyMessage || len(diagnostic.Secondary) != tt.secondaries {
				t.Fatalf("diagnostic = %#v", diagnostic)
			}
		})
	}
}

func TestGenericGoFunctionValueDiagnosticIsStructured(t *testing.T) {
	result := parse.Parse([]byte("use go:slices\nlet sort = slices::Sort\n"), "main.ard")
	c := checker.New("main.ard", checker.WrapStatementRuns(result.Program), nil, checker.CheckOptions{GoResolver: standardLibraryGoResolver(t)})
	c.Check()
	diagnostic := requireDiagnosticCode(t, c.Diagnostics(), checker.DiagnosticCodeInvalidGoFunctionValue)
	if diagnostic.Message != "Generic Go function slices::Sort cannot be referenced as a value; wrap it in a closure so its type parameters are fixed" {
		t.Fatalf("diagnostic = %#v", diagnostic)
	}
}

func TestControlFlowDiagnosticsAreStructured(t *testing.T) {
	tests := []struct {
		name          string
		source        string
		code          checker.DiagnosticCode
		legacyMessage string
		secondaries   int
	}{
		{"defer placement", "fn cleanup() {}\nlet global = {\n  defer cleanup()\n  1\n}\n", checker.DiagnosticCodeInvalidDefer, "defer can only be used inside a function, method, or closure body", 0},
		{"defer call form", "fn main() { defer 42 }\n", checker.DiagnosticCodeInvalidDefer, "defer call form requires a call expression", 0},
		{"empty defer block", "fn main() { defer {} }\n", checker.DiagnosticCodeInvalidDefer, "deferred block has no statements", 0},
		{"break", "break\n", checker.DiagnosticCodeInvalidBreak, "break can only be used inside a loop", 0},
		{"unsafe break", "fn main() { unsafe { break } }\n", checker.DiagnosticCodeInvalidBreak, "break is not allowed inside unsafe blocks", 0},
		{"while condition", "while 42 {}\n", checker.DiagnosticCodeNonBooleanLoopCondition, "While loop condition must be a boolean expression", 0},
		{"for condition", "for mut i = 0; i; i = i + 1 {}\n", checker.DiagnosticCodeNonBooleanLoopCondition, "For loop condition must be a boolean expression", 0},
		{"for update", "for mut i = 0; i < 10; i + 1 {}\n", checker.DiagnosticCodeInvalidForUpdate, "Invalid for loop update expression", 0},
		{"range mismatch", "for value in 1..true {}\n", checker.DiagnosticCodeInvalidRange, "Invalid range: Int..Bool", 1},
		{"unsupported range", "for value in 1.0..2.0 {}\n", checker.DiagnosticCodeInvalidRange, "Cannot create range of Float64", 1},
		{"unsupported iteration", "for value in false {}\n", checker.DiagnosticCodeUnsupportedIteration, "Cannot iterate over a Bool", 0},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			result := parse.Parse([]byte(tt.source), "main.ard")
			if len(result.Errors) > 0 {
				t.Fatalf("parse errors: %v", result.Errors)
			}
			c := checker.New("main.ard", checker.WrapStatementRuns(result.Program), nil)
			c.Check()
			diagnostic := requireDiagnosticCode(t, c.Diagnostics(), tt.code)
			if diagnostic.Message != tt.legacyMessage || diagnostic.Primary.Message == "" || len(diagnostic.Secondary) != tt.secondaries {
				t.Fatalf("diagnostic = %#v", diagnostic)
			}
		})
	}
}

func TestOperatorDiagnosticsAreStructured(t *testing.T) {
	tests := []struct {
		name          string
		source        string
		code          checker.DiagnosticCode
		legacyMessage string
		secondaries   int
	}{
		{"unary minus", "-true\n", checker.DiagnosticCodeInvalidUnaryOperator, "Only signed numbers can be negated with '-'", 0},
		{"unary not", "not \"value\"\n", checker.DiagnosticCodeInvalidUnaryOperator, "Only booleans can be negated with 'not'", 0},
		{"incompatible arithmetic", "1 + \"two\"\n", checker.DiagnosticCodeInvalidArithmeticOperation, "Cannot add different types", 1},
		{"unsupported plus", "true + false\n", checker.DiagnosticCodeInvalidArithmeticOperation, "The '+' operator can only be used for Int or Float64", 1},
		{"unsupported minus", "\"left\" - \"right\"\n", checker.DiagnosticCodeInvalidArithmeticOperation, "The '-' operator can only be used for Int or Float64", 1},
		{"unsupported arithmetic", "true * false\n", checker.DiagnosticCodeInvalidArithmeticOperation, "The '*' operator can only be used for Int or Float64", 1},
		{"unsupported modulo", "10.0 % 3.0\n", checker.DiagnosticCodeInvalidArithmeticOperation, "The '%' operator can only be used for integer scalars", 1},
		{"incompatible bitwise", "1 & 1.5\n", checker.DiagnosticCodeInvalidBitwiseOperation, "Cannot apply '&' to different types", 1},
		{"unsupported bitwise", "true | false\n", checker.DiagnosticCodeInvalidBitwiseOperation, "The '|' operator can only be used for integers; use 'or' for Bool", 1},
		{"bitwise not", "~true\n", checker.DiagnosticCodeInvalidUnaryOperator, "Only integers can be complemented with '~'; use 'not' for Bool", 0},
		{"shift count", "1 << 1.5\n", checker.DiagnosticCodeInvalidBitwiseOperation, "Shift count must be an integer", 0},
		{"constant overflow", "1 << 63\n", checker.DiagnosticCodeNumericLiteralOverflow, "Constant value 9223372036854775808 overflows Int", 0},
		{"division by zero", "fn f(a: Int) Int { a / 0 }\n", checker.DiagnosticCodeDivisionByZero, "Division by zero", 0},
		{"relational", "true < false\n", checker.DiagnosticCodeInvalidRelationalOperation, "Type Bool does not support < ordering", 1},
		{"incompatible equality", "1 == \"one\"\n", checker.DiagnosticCodeInvalidEqualityOperation, "Invalid: Int == Str", 1},
		{"unsupported equality", "[1] == [1]\n", checker.DiagnosticCodeInvalidEqualityOperation, "Invalid: [Int] == [Int]", 1},
		{"and", "true and 1\n", checker.DiagnosticCodeInvalidBooleanOperation, "The 'and' operator can only be used between Bools", 0},
		{"or", "true or 1\n", checker.DiagnosticCodeInvalidBooleanOperation, "The 'or' operator can only be used with Boolean values", 0},
		{"chained equality", "1 < 2 == 1\n", checker.DiagnosticCodeInvalidChainedComparison, "equality operators cannot be chained", 0},
		{"chained relational", "true < false < true\n", checker.DiagnosticCodeInvalidRelationalOperation, "Type Bool does not support < ordering", 1},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			result := parse.Parse([]byte(tt.source), "main.ard")
			if len(result.Errors) > 0 {
				t.Fatalf("parse errors: %v", result.Errors)
			}
			c := checker.New("main.ard", checker.WrapStatementRuns(result.Program), nil)
			c.Check()
			diagnostic := requireDiagnosticCode(t, c.Diagnostics(), tt.code)
			if diagnostic.Message != tt.legacyMessage || diagnostic.Primary.Message == "" || len(diagnostic.Secondary) != tt.secondaries {
				t.Fatalf("diagnostic = %#v", diagnostic)
			}
		})
	}
}

func TestOperatorDiagnosticLabelSpans(t *testing.T) {
	result := parse.Parse([]byte("-true\n1 + \"two\"\n1 < 2 == 1\n"), "main.ard")
	unary := result.Program.Statements[0].(*parse.UnaryExpression)
	binary := result.Program.Statements[1].(*parse.BinaryExpression)
	chain := result.Program.Statements[2].(*parse.ChainedComparison)
	c := checker.New("main.ard", checker.WrapStatementRuns(result.Program), nil)
	c.Check()

	unaryDiagnostic := requireDiagnosticCode(t, c.Diagnostics(), checker.DiagnosticCodeInvalidUnaryOperator)
	if unaryDiagnostic.Primary.Span.Location != unary.Operand.GetLocation() {
		t.Fatalf("unary primary = %#v", unaryDiagnostic.Primary)
	}
	arithmetic := requireDiagnosticCode(t, c.Diagnostics(), checker.DiagnosticCodeInvalidArithmeticOperation)
	if arithmetic.Primary.Span.Location != binary.Right.GetLocation() || len(arithmetic.Secondary) != 1 || arithmetic.Secondary[0].Span.Location != binary.Left.GetLocation() {
		t.Fatalf("arithmetic labels = %#v / %#v", arithmetic.Primary, arithmetic.Secondary)
	}
	chained := requireDiagnosticCode(t, c.Diagnostics(), checker.DiagnosticCodeInvalidChainedComparison)
	if chained.Primary.Span.Location != chain.GetLocation() {
		t.Fatalf("chained primary = %#v, want whole chain", chained.Primary)
	}
}

func TestNonBooleanIfConditionDiagnosticIsStructured(t *testing.T) {
	result := parse.Parse([]byte("if true {\n} else if 42 {\n}\n"), "main.ard")
	chain := result.Program.Statements[0].(*parse.IfStatement)
	invalidBranch := chain.Else.(*parse.IfStatement)
	c := checker.New("main.ard", checker.WrapStatementRuns(result.Program), nil)
	c.Check()
	diagnostic := requireDiagnosticCode(t, c.Diagnostics(), checker.DiagnosticCodeNonBooleanIfCondition)
	if diagnostic.Message != "If conditions must be boolean expressions" || diagnostic.Title != "Invalid if condition" || diagnostic.Primary.Span.Location != invalidBranch.Condition.GetLocation() || diagnostic.Primary.Message != "expected `Bool`, but found `Int`" {
		t.Fatalf("diagnostic = %#v", diagnostic)
	}
}

func TestMatchAndPatternDiagnosticsAreStructured(t *testing.T) {
	tests := []struct {
		name          string
		source        string
		code          checker.DiagnosticCode
		legacyMessage string
		kind          checker.DiagnosticKind
		secondaries   int
	}{
		{"invalid pattern", "match true {\n  \"yes\" => 1,\n  false => 0,\n}\n", checker.DiagnosticCodeInvalidMatchPattern, "Pattern in boolean match must be a boolean literal (true or false)", checker.Error, 0},
		{"duplicate arm", "match true {\n  true => 1,\n  true => 2,\n  false => 0,\n}\n", checker.DiagnosticCodeUnreachableMatchArm, "Unreachable match arm: true", checker.Warn, 1},
		{"non-exhaustive", "match true {\n  true => 1,\n}\n", checker.DiagnosticCodeNonExhaustiveMatch, "Incomplete match: missing case for 'false'", checker.Error, 0},
		{"invalid subject", "match [1] {\n  _ => 0,\n}\n", checker.DiagnosticCodeInvalidMatchSubject, "Cannot match on [Int]", checker.Error, 0},
		{"foreign pattern", "let value: Any = 1\nmatch value {\n  Str(text) => text,\n  _ => \"other\",\n}\n", checker.DiagnosticCodeInvalidForeignTypePattern, "Match on a dynamic value requires foreign type patterns like pkg::Type(binding) or a catch-all '_'", checker.Error, 0},
		{"select arm", "select {\n  true => 1\n}\n", checker.DiagnosticCodeInvalidSelectArm, "A select arm must be a channel recv() or send() operation", checker.Error, 0},
		{"arm after a binding", "fn operation() Int!Str { Result::ok(1) }\nmatch operation() {\n  success => 0,\n  err(error) => 1,\n}\n", checker.DiagnosticCodeUnreachableMatchArm, "Unreachable match arm: err(error)", checker.Warn, 1},
		{"conditional condition", "match {\n  1 => \"one\",\n  _ => \"other\",\n}\n", checker.DiagnosticCodeNonBooleanMatchCondition, "Condition must be of type Bool, got Int", checker.Error, 0},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			result := parse.Parse([]byte(tt.source), "main.ard")
			if len(result.Errors) > 0 {
				t.Fatalf("parse errors: %v", result.Errors)
			}
			c := checker.New("main.ard", checker.WrapStatementRuns(result.Program), nil)
			c.Check()
			diagnostic := requireDiagnosticCode(t, c.Diagnostics(), tt.code)
			if diagnostic.Kind != tt.kind || diagnostic.Message != tt.legacyMessage || diagnostic.Primary.Message == "" || len(diagnostic.Secondary) != tt.secondaries {
				t.Fatalf("diagnostic = %#v", diagnostic)
			}
		})
	}
}

func TestDuplicateBooleanMatchLabelsBothCases(t *testing.T) {
	result := parse.Parse([]byte("match true {\n  true => 1,\n  true => 2,\n  false => 0,\n}\n"), "main.ard")
	match := result.Program.Statements[0].(*parse.MatchExpression)
	c := checker.New("main.ard", checker.WrapStatementRuns(result.Program), nil)
	c.Check()
	diagnostic := requireDiagnosticCode(t, c.Diagnostics(), checker.DiagnosticCodeUnreachableMatchArm)
	if diagnostic.Primary.Span.Location != match.Cases[1].Pattern.GetLocation() || len(diagnostic.Secondary) != 1 || diagnostic.Secondary[0].Span.Location != match.Cases[0].Pattern.GetLocation() {
		t.Fatalf("diagnostic = %#v", diagnostic)
	}
}

func TestInvalidTryDiagnosticsAreStructured(t *testing.T) {
	tests := []struct {
		name          string
		source        string
		legacyMessage string
	}{
		{"outside function", "let res: Int!Str = Result::ok(1)\nlet value = try res\n", "The `try` keyword can only be used in a function body"},
		{"requires Result return", "fn run() Int {\n  let res: Int!Str = Result::ok(1)\n  try res\n}\n", "try without catch clause requires function to return a Result type"},
		{"requires Maybe return", "fn run() Int {\n  let value: Int? = Maybe::new(1)\n  try value\n}\n", "try without catch clause on Maybe requires function to return a Maybe type"},
		{"invalid operand", "fn run() Str {\n  try \"value\"\n}\n", "try can only be used on Result or Maybe types, got: Str"},
		{"deferred", "fn close() Void!Str { Result::ok(()) }\nfn run() Void!Str {\n  defer { try close() }\n  Result::ok(())\n}\n", "try is not allowed inside deferred work; handle the Result or Maybe explicitly"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			result := parse.Parse([]byte(tt.source), "main.ard")
			if len(result.Errors) > 0 {
				t.Fatalf("parse errors: %v", result.Errors)
			}
			c := checker.New("main.ard", checker.WrapStatementRuns(result.Program), nil)
			c.Check()
			diagnostic := requireDiagnosticCode(t, c.Diagnostics(), checker.DiagnosticCodeInvalidTry)
			if diagnostic.Message != tt.legacyMessage || diagnostic.Primary.Message == "" {
				t.Fatalf("diagnostic = %#v", diagnostic)
			}
		})
	}
}

func TestTryCatchMismatchLabelsCatchResult(t *testing.T) {
	result := parse.Parse([]byte("fn run() Str {\n  try Result::err(\"bad\") -> error {\n    42\n  }\n}\n"), "main.ard")
	function := result.Program.Statements[0].(*parse.FunctionDeclaration)
	tryExpr := function.Body[0].(*parse.Try)
	c := checker.New("main.ard", checker.WrapStatementRuns(result.Program), nil)
	c.Check()
	diagnostic := requireDiagnosticCode(t, c.Diagnostics(), checker.DiagnosticCodeTypeMismatch)
	if diagnostic.Message != "Type mismatch: Expected Str, got Int" || diagnostic.Primary.Span.Location != tryExpr.CatchBlock[0].GetLocation() {
		t.Fatalf("diagnostic = %#v", diagnostic)
	}
}

func TestMaybeNewInvalidFormsUseStructuredDiagnostics(t *testing.T) {
	tests := []struct {
		name    string
		source  string
		code    checker.DiagnosticCode
		message string
	}{
		{"type arguments", "Maybe::new<Int, Str>()\n", checker.DiagnosticCodeInvalidFunctionTypeArgs, "Maybe::new accepts at most one explicit type argument"},
		{"value arguments", "Maybe::new(1, 2)\n", checker.DiagnosticCodeIncorrectArgumentCount, "Incorrect number of arguments: Expected 0 or 1, got 2"},
		{"named argument", "Maybe::new(other: 1)\n", checker.DiagnosticCodeUnknownNamedArgument, "unknown argument: other"},
		{"value type", "Maybe::new<Int>(\"value\")\n", checker.DiagnosticCodeTypeMismatch, "Type mismatch: Expected Int, got Str"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			result := parse.Parse([]byte(tt.source), "main.ard")
			if len(result.Errors) > 0 {
				t.Fatalf("parse errors: %v", result.Errors)
			}
			c := checker.New("main.ard", checker.WrapStatementRuns(result.Program), nil)
			c.Check()
			diagnostic := requireDiagnosticCode(t, c.Diagnostics(), tt.code)
			if diagnostic.Message != tt.message || diagnostic.Primary.Message == "" {
				t.Fatalf("diagnostic = %#v", diagnostic)
			}
		})
	}
}

func TestLiteralAndConversionDiagnosticsAreStructured(t *testing.T) {
	tests := []struct {
		name    string
		source  string
		code    checker.DiagnosticCode
		message string
	}{
		{"rune", "'ab'\n", checker.DiagnosticCodeInvalidLiteral, "Rune literal must contain exactly one Unicode scalar value"},
		{"invalid integer", "9223372036854775808\n", checker.DiagnosticCodeInvalidLiteral, "Invalid int: 9223372036854775808"},
		{"integer overflow", "let value: Int8 = 128\n", checker.DiagnosticCodeNumericLiteralOverflow, "Integer literal 128 overflows Int8"},
		{"float overflow", "let value: Float32 = 340282400000000000000000000000000000000.0\n", checker.DiagnosticCodeNumericLiteralOverflow, "Float literal 340282400000000000000000000000000000000.0 overflows Float32"},
		{"negative unsigned overflow", "let value: Uint8 = -1\n", checker.DiagnosticCodeNumericLiteralOverflow, "Integer literal -1 overflows Uint8"},
		{"string conversion", "Str::from([1])\n", checker.DiagnosticCodeInvalidConversion, "Str::from expects [Byte] or [Rune], or a slice of either, got [Int]"},
		{"numeric conversion", "Int8::from(\"1\")\n", checker.DiagnosticCodeInvalidConversion, "Int8::from expects a numeric value, got Str"},
		{"missing cast target", "use ard/unsafe\nunsafe::cast(1)\n", checker.DiagnosticCodeInvalidFunctionTypeArgs, "unsafe::cast requires exactly one explicit type argument"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			result := parse.Parse([]byte(tt.source), "main.ard")
			if len(result.Errors) > 0 {
				t.Fatalf("parse errors: %v", result.Errors)
			}
			c := checker.New("main.ard", checker.WrapStatementRuns(result.Program), nil)
			c.Check()
			diagnostic := requireDiagnosticCode(t, c.Diagnostics(), tt.code)
			if diagnostic.Message != tt.message || diagnostic.Primary.Message == "" {
				t.Fatalf("diagnostic = %#v", diagnostic)
			}
		})
	}
}

func TestInvalidRuneDiagnosticLabelsFullSourceLiteral(t *testing.T) {
	result := parse.Parse([]byte("'ab'\n"), "main.ard")
	c := checker.New("main.ard", checker.WrapStatementRuns(result.Program), nil)
	c.Check()
	diagnostic := requireDiagnosticCode(t, c.Diagnostics(), checker.DiagnosticCodeInvalidLiteral)
	if diagnostic.Primary.Span.Location.Start.Col != 1 || diagnostic.Primary.Span.Location.End.Col != 4 {
		t.Fatalf("span = %#v", diagnostic.Primary.Span.Location)
	}
}

func TestNegativeNumericOverflowLabelsUnaryExpression(t *testing.T) {
	result := parse.Parse([]byte("let value: Uint8 = -1\n"), "main.ard")
	c := checker.New("main.ard", checker.WrapStatementRuns(result.Program), nil)
	c.Check()
	diagnostic := requireDiagnosticCode(t, c.Diagnostics(), checker.DiagnosticCodeNumericLiteralOverflow)
	if diagnostic.Primary.Span.Location.Start.Col != 20 || diagnostic.Primary.Span.Location.End.Col != 21 {
		t.Fatalf("span = %#v", diagnostic.Primary.Span.Location)
	}
}

func TestUnsafeAPIErrorsReuseStandardDiagnostics(t *testing.T) {
	tests := []struct {
		name    string
		source  string
		code    checker.DiagnosticCode
		message string
	}{
		{"cast module", "unsafe::cast<Int>(1)\n", checker.DiagnosticCodeUndefinedModule, "Undefined module: unsafe"},
		{"is nil module", "unsafe::is_nil(1)\n", checker.DiagnosticCodeUndefinedModule, "Undefined module: unsafe"},
		{"cast type arguments", "use ard/unsafe\nunsafe::cast(1)\n", checker.DiagnosticCodeInvalidFunctionTypeArgs, "unsafe::cast requires exactly one explicit type argument"},
		{"cast value arguments", "use ard/unsafe\nunsafe::cast<Int>()\n", checker.DiagnosticCodeIncorrectArgumentCount, "Incorrect number of arguments: Expected 1, got 0"},
		{"cast named argument", "use ard/unsafe\nunsafe::cast<Int>(source: 1)\n", checker.DiagnosticCodeUnknownNamedArgument, "unknown argument: source"},
		{"is nil type arguments", "use ard/unsafe\nunsafe::is_nil<Int>(1)\n", checker.DiagnosticCodeInvalidFunctionTypeArgs, "unsafe::is_nil does not accept type arguments"},
		{"is nil value arguments", "use ard/unsafe\nunsafe::is_nil()\n", checker.DiagnosticCodeIncorrectArgumentCount, "Incorrect number of arguments: Expected 1, got 0"},
		{"is nil named argument", "use ard/unsafe\nunsafe::is_nil(source: 1)\n", checker.DiagnosticCodeUnknownNamedArgument, "unknown argument: source"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			result := parse.Parse([]byte(tt.source), "main.ard")
			if len(result.Errors) > 0 {
				t.Fatalf("parse errors: %v", result.Errors)
			}
			c := checker.New("main.ard", checker.WrapStatementRuns(result.Program), nil)
			c.Check()
			diagnostic := requireDiagnosticCode(t, c.Diagnostics(), tt.code)
			if diagnostic.Message != tt.message || diagnostic.Primary.Message == "" {
				t.Fatalf("diagnostic = %#v", diagnostic)
			}
		})
	}
}

func TestGenericHelperErrorsUseTypedDiagnostics(t *testing.T) {
	t.Run("struct field unification", func(t *testing.T) {
		source := "struct Box<$T> {\n  value: $T\n}\nBox<Str>{ value: 1 }\n"
		result := parse.Parse([]byte(source), "main.ard")
		c := checker.New("main.ard", checker.WrapStatementRuns(result.Program), nil)
		c.Check()
		diagnostic := requireDiagnosticCode(t, c.Diagnostics(), checker.DiagnosticCodeTypeMismatch)
		if diagnostic.Message != "type mismatch: expected Str, got Int" || diagnostic.Primary.Span.Location.Start.Row != 4 || diagnostic.Primary.Span.Location.Start.Col != 18 {
			t.Fatalf("diagnostic = %#v", diagnostic)
		}
	})

	t.Run("explicit generic function argument", func(t *testing.T) {
		source := "fn identity(of: $T) $T { of }\nidentity<Str>(1)\n"
		result := parse.Parse([]byte(source), "main.ard")
		c := checker.New("main.ard", checker.WrapStatementRuns(result.Program), nil)
		c.Check()
		diagnostic := requireDiagnosticCode(t, c.Diagnostics(), checker.DiagnosticCodeIncorrectArgumentType)
		if diagnostic.Message != "type mismatch: expected Str, got Int" || diagnostic.Primary.Span.Location.Start.Row != 2 || diagnostic.Primary.Span.Location.Start.Col != 15 || len(diagnostic.Secondary) != 2 {
			t.Fatalf("diagnostic = %#v", diagnostic)
		}
		if diagnostic.Secondary[0].Span.Location.Start.Row != 2 || diagnostic.Secondary[0].Span.Location.Start.Col != 10 || !strings.Contains(diagnostic.Secondary[0].Message, "explicit type argument") {
			t.Fatalf("explicit type argument label = %#v", diagnostic.Secondary[0])
		}
	})
}

func TestExplicitGenericMismatchWithOmittedArgumentDoesNotPanic(t *testing.T) {
	source := "fn f(a: $T?, b: $T) $T { b }\nf<Str>(b: 1)\n"
	result := parse.Parse([]byte(source), "main.ard")
	c := checker.New("main.ard", checker.WrapStatementRuns(result.Program), nil)
	c.Check()
	diagnostic := requireDiagnosticCode(t, c.Diagnostics(), checker.DiagnosticCodeIncorrectArgumentType)
	if diagnostic.Primary.Span.Location.Start.Row != 2 || diagnostic.Primary.Span.Location.Start.Col != 11 || len(diagnostic.Secondary) != 2 {
		t.Fatalf("diagnostic = %#v", diagnostic)
	}
	if diagnostic.Secondary[0].Span.Location.Start.Row != 2 || diagnostic.Secondary[0].Span.Location.Start.Col != 3 || !strings.Contains(diagnostic.Secondary[0].Message, "explicit type argument") {
		t.Fatalf("explicit type argument label = %#v", diagnostic.Secondary[0])
	}
}

func TestExpectedReturnConflictLabelsAnnotationAndArgumentEvidence(t *testing.T) {
	source := "fn identity(value: $T) $T { value }\nlet value: Str = identity(1)\n"
	result := parse.Parse([]byte(source), "main.ard")
	c := checker.New("main.ard", checker.WrapStatementRuns(result.Program), nil)
	c.Check()
	diagnostic := requireDiagnosticCode(t, c.Diagnostics(), checker.DiagnosticCodeTypeMismatch)
	if diagnostic.Primary.Span.Location.Start.Row != 2 || diagnostic.Primary.Span.Location.Start.Col != 12 || !strings.Contains(diagnostic.Primary.Message, "annotation") {
		t.Fatalf("primary = %#v, want rejected Str annotation", diagnostic.Primary)
	}
	if len(diagnostic.Secondary) < 2 || diagnostic.Secondary[0].Span.Location.Start.Col != 27 || !strings.Contains(diagnostic.Secondary[0].Message, "earlier argument") {
		t.Fatalf("secondary = %#v, want establishing argument and call", diagnostic.Secondary)
	}
}

func TestGenericConflictLabelsEstablishingArgument(t *testing.T) {
	source := "fn same(first: $T, second: $T) {}\nsame(1, \"x\")\n"
	result := parse.Parse([]byte(source), "main.ard")
	c := checker.New("main.ard", checker.WrapStatementRuns(result.Program), nil)
	c.Check()
	diagnostic := requireDiagnosticCode(t, c.Diagnostics(), checker.DiagnosticCodeIncorrectArgumentType)
	if len(diagnostic.Secondary) != 2 {
		t.Fatalf("diagnostic = %#v", diagnostic)
	}
	origin := diagnostic.Secondary[0]
	if origin.Span.Location.Start.Row != 2 || origin.Span.Location.Start.Col != 6 || !strings.Contains(origin.Message, "earlier argument") {
		t.Fatalf("establishing argument label = %#v", origin)
	}
}

func TestExplicitGenericConflictUsesMatchingGenericOrigin(t *testing.T) {
	source := "fn pair(a: $A, b: $B) {}\npair<Str, Str>(\"ok\", 1)\n"
	result := parse.Parse([]byte(source), "main.ard")
	c := checker.New("main.ard", checker.WrapStatementRuns(result.Program), nil)
	c.Check()
	diagnostic := requireDiagnosticCode(t, c.Diagnostics(), checker.DiagnosticCodeIncorrectArgumentType)
	if len(diagnostic.Secondary) != 2 {
		t.Fatalf("diagnostic = %#v", diagnostic)
	}
	origin := diagnostic.Secondary[0]
	if origin.Span.Location.Start.Row != 2 || origin.Span.Location.Start.Col != 11 || !strings.Contains(origin.Message, "$B") {
		t.Fatalf("explicit type argument label = %#v, want second Str for $B", origin)
	}
}

func TestRangeInRawInterpolationReportsDiagnostic(t *testing.T) {
	for _, source := range []string{
		"fn main() Str { `{1..2}` }\n",
		"fn main() Str { `{[1..2]}` }\n",
	} {
		result := parse.Parse([]byte(source), "main.ard")
		if len(result.Errors) > 0 {
			t.Fatalf("source %q parse errors: %#v", source, result.Errors)
		}
		c := checker.New("main.ard", checker.WrapStatementRuns(result.Program), nil)
		c.Check()
		diagnostic := requireDiagnosticCode(t, c.Diagnostics(), checker.DiagnosticCodeInvalidRange)
		if diagnostic.Primary.Span.Location.Start.Row != 1 || diagnostic.Primary.Span.Location.Start.Col == 0 {
			t.Fatalf("source %q diagnostic = %#v", source, diagnostic)
		}
	}
}

func TestStringTypeMismatchSpansSourceLiteral(t *testing.T) {
	tests := []struct {
		name    string
		literal string
		end     parse.Point
	}{
		{"ordinary", `"abc"`, parse.Point{Row: 1, Col: 22}},
		{"escaped", `"a\n"`, parse.Point{Row: 1, Col: 22}},
		{"unicode", `"é"`, parse.Point{Row: 1, Col: 21}},
		{"interpolated", `"age = {1}"`, parse.Point{Row: 1, Col: 28}},
		{"multiline", "\"a\nb\"", parse.Point{Row: 2, Col: 2}},
		{"raw", "`abc`", parse.Point{Row: 1, Col: 22}},
		{"raw interpolated", "`age = {1}`", parse.Point{Row: 1, Col: 28}},
		{"raw multiline", "`\n  a\n  `", parse.Point{Row: 3, Col: 3}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			result := parse.Parse([]byte("let value: Int = "+tt.literal+"\n"), "main.ard")
			if len(result.Errors) > 0 {
				t.Fatalf("parse errors: %#v", result.Errors)
			}
			c := checker.New("main.ard", checker.WrapStatementRuns(result.Program), nil)
			c.Check()
			diagnostic := requireDiagnosticCode(t, c.Diagnostics(), checker.DiagnosticCodeTypeMismatch)
			if diagnostic.Primary.Span.Location.Start != (parse.Point{Row: 1, Col: 18}) || diagnostic.Primary.Span.Location.End != tt.end {
				t.Fatalf("span = %#v, want 1:18..%v", diagnostic.Primary.Span.Location, tt.end)
			}
		})
	}
}

func TestFailedMethodTargetDoesNotAddVoidCascade(t *testing.T) {
	for _, source := range []string{"missing.foo()\n", "let value: Int = missing.foo()\n"} {
		result := parse.Parse([]byte(source), "main.ard")
		c := checker.New("main.ard", checker.WrapStatementRuns(result.Program), nil)
		c.Check()
		if len(c.Diagnostics()) != 1 || c.Diagnostics()[0].Code != checker.DiagnosticCodeUndefinedName {
			t.Fatalf("source %q diagnostics = %#v", source, c.Diagnostics())
		}
	}
}

func TestNestedTraitPathDiagnosesInsteadOfPanicking(t *testing.T) {
	source := "struct S {}\nimpl foo::bar::Baz for S {\n}\n"
	result := parse.Parse([]byte(source), "main.ard")
	if len(result.Errors) > 0 {
		t.Fatalf("parse errors: %#v", result.Errors)
	}
	c := checker.New("main.ard", checker.WrapStatementRuns(result.Program), nil)
	c.Check()
	diagnostic := requireDiagnosticCode(t, c.Diagnostics(), checker.DiagnosticCodeUndefinedTrait)
	if diagnostic.Primary.Message == "" {
		t.Fatalf("diagnostic = %#v", diagnostic)
	}
}

func TestQualifiedStaticFailuresReuseStructuredDiagnostics(t *testing.T) {
	root := t.TempDir()
	if err := os.WriteFile(filepath.Join(root, "ard.toml"), []byte("name = \"app\"\nard = \">= 0.1.0\"\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(root, "util.ard"), []byte("fn Thing() {}\nlet value = 1\ntype Handler = fn() Str\nenum Command { run }\nlet current = Command::run\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	resolver, err := checker.NewModuleResolver(root)
	if err != nil {
		t.Fatal(err)
	}
	tests := []struct {
		name, expression string
		code             checker.DiagnosticCode
	}{
		{"qualified non-struct", "util::Thing{}", checker.DiagnosticCodeNotAStruct},
		{"nested value owner", "util::value::x", checker.DiagnosticCodeInvalidStaticMember},
		{"enum value owner", "util::current::run", checker.DiagnosticCodeInvalidStaticMember},
		{"enum variant owner", "util::Command::run::run", checker.DiagnosticCodeInvalidStaticMember},
		{"local enum value owner", "enum Local { run }\nlet current = Local::run\ncurrent::run", checker.DiagnosticCodeInvalidStaticMember},
		{"nested non-enum type owner", "util::Handler::x", checker.DiagnosticCodeInvalidStaticMember},
		{"missing qualified enum variant", "util::Command::missing", checker.DiagnosticCodeUndefinedEnumVariant},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			source := "use app/util\n" + tt.expression + "\n"
			result := parse.Parse([]byte(source), filepath.Join(root, "main.ard"))
			c := checker.New(filepath.Join(root, "main.ard"), checker.WrapStatementRuns(result.Program), resolver)
			c.Check()
			diagnostic := requireDiagnosticCode(t, c.Diagnostics(), tt.code)
			if diagnostic.Primary.Message == "" {
				t.Fatalf("diagnostic = %#v", diagnostic)
			}
		})
	}
}

func TestEnumDeclarationDiagnosticsAreStructured(t *testing.T) {
	t.Run("empty", func(t *testing.T) {
		result := parse.Parse([]byte("enum Empty {}\n"), "main.ard")
		enum := result.Program.Statements[0].(*parse.EnumDefinition)
		c := checker.New("main.ard", checker.WrapStatementRuns(result.Program), nil)
		c.Check()
		diagnostic := requireDiagnosticCode(t, c.Diagnostics(), checker.DiagnosticCodeEmptyEnum)
		if diagnostic.Primary.Span.Location != enum.GetLocation() || diagnostic.Message != "Enums must have at least one variant" {
			t.Fatalf("diagnostic = %#v", diagnostic)
		}
	})

	t.Run("duplicate variant", func(t *testing.T) {
		source := "enum Color {\n  Blue,\n  Green,\n  Blue\n}\n"
		result := parse.Parse([]byte(source), "main.ard")
		enum := result.Program.Statements[0].(*parse.EnumDefinition)
		c := checker.New("main.ard", checker.WrapStatementRuns(result.Program), nil)
		c.Check()
		diagnostic := requireDiagnosticCode(t, c.Diagnostics(), checker.DiagnosticCodeDuplicateEnumVariant)
		if diagnostic.Primary.Span.Location != enum.GetLocation() || diagnostic.Message != "Duplicate variant: Blue" {
			t.Fatalf("diagnostic = %#v", diagnostic)
		}
	})

	t.Run("invalid discriminant", func(t *testing.T) {
		result := parse.Parse([]byte("enum Status { Ready = \"ready\" }\n"), "main.ard")
		enum := result.Program.Statements[0].(*parse.EnumDefinition)
		c := checker.New("main.ard", checker.WrapStatementRuns(result.Program), nil)
		c.Check()
		diagnostic := requireDiagnosticCode(t, c.Diagnostics(), checker.DiagnosticCodeInvalidEnumDiscriminant)
		if diagnostic.Primary.Span.Location != enum.Variants[0].Value.GetLocation() {
			t.Fatalf("diagnostic = %#v", diagnostic)
		}
	})

	t.Run("duplicate explicit discriminant", func(t *testing.T) {
		source := "enum Status {\n  Pending = 1,\n  Active = 1\n}\n"
		result := parse.Parse([]byte(source), "main.ard")
		enum := result.Program.Statements[0].(*parse.EnumDefinition)
		c := checker.New("main.ard", checker.WrapStatementRuns(result.Program), nil)
		c.Check()
		diagnostic := requireDiagnosticCode(t, c.Diagnostics(), checker.DiagnosticCodeDuplicateEnumDiscriminant)
		if diagnostic.Primary.Span.Location != enum.Variants[1].Value.GetLocation() || len(diagnostic.Secondary) != 1 || diagnostic.Secondary[0].Span.Location != enum.Variants[0].Value.GetLocation() {
			t.Fatalf("diagnostic = %#v", diagnostic)
		}
	})

	t.Run("auto-assigned original omits secondary", func(t *testing.T) {
		source := "enum Status {\n  First = 1,\n  Second,\n  Third = 2\n}\n"
		result := parse.Parse([]byte(source), "main.ard")
		enum := result.Program.Statements[0].(*parse.EnumDefinition)
		c := checker.New("main.ard", checker.WrapStatementRuns(result.Program), nil)
		c.Check()
		diagnostic := requireDiagnosticCode(t, c.Diagnostics(), checker.DiagnosticCodeDuplicateEnumDiscriminant)
		if diagnostic.Primary.Span.Location != enum.Variants[2].Value.GetLocation() || len(diagnostic.Secondary) != 0 {
			t.Fatalf("diagnostic = %#v", diagnostic)
		}
	})
}

func TestImplementationDiagnosticsAreStructured(t *testing.T) {
	tests := []struct {
		name            string
		source          string
		code            checker.DiagnosticCode
		legacyMessage   string
		primaryMessage  string
		secondaryLabels int
	}{
		{
			name:          "invalid target",
			source:        "trait T {\n}\ntrait U {\n}\nimpl T for U {\n}\n",
			code:          checker.DiagnosticCodeInvalidImplementationTarget,
			legacyMessage: "U cannot implement a Trait",
		},
		{
			name:           "invalid contract",
			source:         "struct NotATrait {}\nstruct S {}\nimpl NotATrait for S {\n}\n",
			code:           checker.DiagnosticCodeInvalidImplementationTarget,
			primaryMessage: "`NotATrait` does not name a trait",
		},
		{
			name:          "unexpected method",
			source:        "trait T {\n}\nstruct S {}\nimpl T for S {\n  fn extra() {}\n}\n",
			code:          checker.DiagnosticCodeUnexpectedImplMethod,
			legacyMessage: "Method extra is not part of trait T",
		},
		{
			name:          "parameter count",
			source:        "trait T {\n  fn run(value: Int)\n}\nstruct S {}\nimpl T for S {\n  fn run() {}\n}\n",
			code:          checker.DiagnosticCodeImplParameterCount,
			legacyMessage: "Method run has wrong number of parameters",
		},
		{
			name:          "missing Go interface method",
			source:        "use go:io\nstruct Sink {}\nimpl io::Writer for Sink {\n}\n",
			code:          checker.DiagnosticCodeMissingImplMethod,
			legacyMessage: "Missing method 'write' in Go interface 'io::Writer'",
		},
		{
			name:            "parameter mutability",
			source:          "struct State {}\ntrait T {\n  fn update(value: &mut State)\n}\nstruct S {}\nimpl T for S {\n  fn update(value: State) {}\n}\n",
			code:            checker.DiagnosticCodeImplParameterMutability,
			legacyMessage:   "Trait method 'update' parameter 'value' mutability mismatch",
			secondaryLabels: 1,
		},
		{
			name:           "receiver mutability",
			source:         "trait T {\n  fn update()\n}\nstruct S {}\nimpl T for S {\n  fn mut update() {}\n}\n",
			code:           checker.DiagnosticCodeImplReceiverMutability,
			legacyMessage:  "Trait method 'update' does not allow a mutating receiver",
			primaryMessage: "`update` mutates its receiver",
		},
		{
			name:           "ambiguous trait method",
			source:         "trait First {\n  fn run()\n}\ntrait Second {\n  fn run()\n}\nstruct S {}\nimpl First for S {\n  fn run() {}\n}\nimpl Second for S {\n  fn run() {}\n}\nlet value = S{}\nvalue.run()\n",
			code:           checker.DiagnosticCodeAmbiguousTraitMethod,
			legacyMessage:  "Method 'run' is ambiguous on S",
			primaryMessage: "multiple trait implementations define `run`",
		},
		{
			name:          "return type",
			source:        "trait T {\n  fn id() Int\n}\nstruct S {}\nimpl T for S {\n  fn id() Str { \"s\" }\n}\n",
			code:          checker.DiagnosticCodeImplReturnType,
			legacyMessage: "Trait method 'id' has return type of Int",
		},
		{
			name:          "missing method",
			source:        "trait T {\n  fn run()\n}\nstruct S {}\nimpl T for S {\n}\n",
			code:          checker.DiagnosticCodeMissingImplMethod,
			legacyMessage: "Missing method 'run' in trait 'T'",
		},
		{
			name:          "mutating enum method",
			source:        "enum Status { Ready }\nimpl Status {\n  fn mut reset() {}\n}\n",
			code:          checker.DiagnosticCodeMutatingEnumMethod,
			legacyMessage: "Enum methods cannot be mutating",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			result := parse.Parse([]byte(tt.source), "main.ard")
			if len(result.Errors) > 0 {
				t.Fatalf("parse errors: %v", result.Errors)
			}
			c := checker.New("main.ard", checker.WrapStatementRuns(result.Program), nil, checker.CheckOptions{GoResolver: standardLibraryGoResolver(t)})
			c.Check()
			diagnostic := requireDiagnosticCode(t, c.Diagnostics(), tt.code)
			if tt.legacyMessage != "" && diagnostic.Message != tt.legacyMessage {
				t.Fatalf("legacy message = %q, want %q", diagnostic.Message, tt.legacyMessage)
			}
			if diagnostic.Primary.Span.FilePath != "main.ard" || tt.primaryMessage != "" && diagnostic.Primary.Message != tt.primaryMessage {
				t.Fatalf("diagnostic = %#v", diagnostic)
			}
			if len(diagnostic.Secondary) != tt.secondaryLabels {
				t.Fatalf("secondary = %#v", diagnostic.Secondary)
			}
		})
	}
}

func TestInvalidTestFunctionDiagnosticsUsePreciseSpans(t *testing.T) {
	t.Run("parameters", func(t *testing.T) {
		result := parse.Parse([]byte("test fn invalid(name: Str) Void!Str { Result::ok(()) }\n"), "main.ard")
		if len(result.Errors) > 0 {
			t.Fatalf("parse errors: %v", result.Errors)
		}
		function := result.Program.Statements[0].(*parse.FunctionDeclaration)
		c := checker.New("main.ard", checker.WrapStatementRuns(result.Program), nil)
		c.Check()
		diagnostic := requireDiagnosticCode(t, c.Diagnostics(), checker.DiagnosticCodeTestParametersNotAllowed)
		if diagnostic.Primary.Span.Location != function.Parameters[0].GetLocation() || diagnostic.Primary.Message != "remove test function parameters" {
			t.Fatalf("diagnostic = %#v", diagnostic)
		}
	})

	t.Run("return annotation", func(t *testing.T) {
		result := parse.Parse([]byte("test fn invalid() Int { 42 }\n"), "main.ard")
		if len(result.Errors) > 0 {
			t.Fatalf("parse errors: %v", result.Errors)
		}
		function := result.Program.Statements[0].(*parse.FunctionDeclaration)
		c := checker.New("main.ard", checker.WrapStatementRuns(result.Program), nil)
		c.Check()
		diagnostic := requireDiagnosticCode(t, c.Diagnostics(), checker.DiagnosticCodeInvalidTestReturnType)
		if diagnostic.Primary.Span.Location != function.ReturnType.GetLocation() || diagnostic.Primary.Message != "test functions must return `Void!Str`" {
			t.Fatalf("diagnostic = %#v", diagnostic)
		}
	})

	t.Run("missing return annotation", func(t *testing.T) {
		result := parse.Parse([]byte("test fn invalid() {}\n"), "main.ard")
		if len(result.Errors) > 0 {
			t.Fatalf("parse errors: %v", result.Errors)
		}
		function := result.Program.Statements[0].(*parse.FunctionDeclaration)
		c := checker.New("main.ard", checker.WrapStatementRuns(result.Program), nil)
		c.Check()
		diagnostic := requireDiagnosticCode(t, c.Diagnostics(), checker.DiagnosticCodeInvalidTestReturnType)
		if diagnostic.Primary.Span.Location != function.GetLocation() {
			t.Fatalf("diagnostic = %#v", diagnostic)
		}
	})
}

func TestNonCallableHasStructuredLabels(t *testing.T) {
	result := parse.Parse([]byte("let value = 1\nvalue()\n"), "main.ard")
	if len(result.Errors) > 0 {
		t.Fatalf("parse errors: %v", result.Errors)
	}
	declaration := result.Program.Statements[0].(*parse.VariableDeclaration)
	call := result.Program.Statements[1]

	c := checker.New("main.ard", checker.WrapStatementRuns(result.Program), nil)
	c.Check()
	diagnostic := requireDiagnosticCode(t, c.Diagnostics(), checker.DiagnosticCodeNotCallable)
	if diagnostic.Primary.Span.Location != call.GetLocation() || diagnostic.Message != "Not a function: value" {
		t.Fatalf("diagnostic = %#v", diagnostic)
	}
	if len(diagnostic.Secondary) != 1 || diagnostic.Secondary[0].Span.Location != declaration.NameLocation {
		t.Fatalf("secondary = %#v", diagnostic.Secondary)
	}
}

func TestMissingArgumentHasParameterProvenance(t *testing.T) {
	result := parse.Parse([]byte("fn add(a: Int, b: Int) {}\nadd(1)\n"), "main.ard")
	if len(result.Errors) > 0 {
		t.Fatalf("parse errors: %v", result.Errors)
	}
	function := result.Program.Statements[0].(*parse.FunctionDeclaration)
	call := result.Program.Statements[1]

	c := checker.New("main.ard", checker.WrapStatementRuns(result.Program), nil)
	c.Check()
	diagnostic := requireDiagnosticCode(t, c.Diagnostics(), checker.DiagnosticCodeMissingArgument)
	if diagnostic.Primary.Span.Location != call.GetLocation() || diagnostic.Primary.Message != "this call is missing `b`" {
		t.Fatalf("primary = %#v", diagnostic.Primary)
	}
	if len(diagnostic.Secondary) != 1 || diagnostic.Secondary[0].Span.Location != function.Parameters[1].GetLocation() {
		t.Fatalf("secondary = %#v", diagnostic.Secondary)
	}
}

func TestNamedArgumentBindingDiagnosticsUseArgumentSpans(t *testing.T) {
	t.Run("unknown", func(t *testing.T) {
		result := parse.Parse([]byte("fn greet(name: Str) {}\ngreet(who: \"A\")\n"), "main.ard")
		call := result.Program.Statements[1].(*parse.FunctionCall)
		c := checker.New("main.ard", checker.WrapStatementRuns(result.Program), nil)
		c.Check()
		diagnostic := requireDiagnosticCode(t, c.Diagnostics(), checker.DiagnosticCodeUnknownNamedArgument)
		if diagnostic.Primary.Span.Location != call.Args[0].GetLocation() || diagnostic.Message != "unknown parameter name: who" {
			t.Fatalf("diagnostic = %#v", diagnostic)
		}
	})

	t.Run("duplicate", func(t *testing.T) {
		result := parse.Parse([]byte("fn greet(name: Str) {}\ngreet(name: \"A\", name: \"B\")\n"), "main.ard")
		call := result.Program.Statements[1].(*parse.FunctionCall)
		c := checker.New("main.ard", checker.WrapStatementRuns(result.Program), nil)
		c.Check()
		diagnostic := requireDiagnosticCode(t, c.Diagnostics(), checker.DiagnosticCodeDuplicateArgument)
		if diagnostic.Primary.Span.Location != call.Args[1].GetLocation() || len(diagnostic.Secondary) != 1 || diagnostic.Secondary[0].Span.Location != call.Args[0].GetLocation() {
			t.Fatalf("diagnostic = %#v", diagnostic)
		}
	})
}

func TestIncorrectArgumentCountHasStructuredDiagnostic(t *testing.T) {
	result := parse.Parse([]byte("fn ping() {}\nping(1)\n"), "main.ard")
	call := result.Program.Statements[1]
	c := checker.New("main.ard", checker.WrapStatementRuns(result.Program), nil)
	c.Check()
	diagnostic := requireDiagnosticCode(t, c.Diagnostics(), checker.DiagnosticCodeIncorrectArgumentCount)
	if diagnostic.Primary.Span.Location != call.GetLocation() || diagnostic.Message != "Incorrect number of arguments: Expected 0, got 1" {
		t.Fatalf("diagnostic = %#v", diagnostic)
	}
}

func TestInvalidFunctionTypeArgumentsHasStructuredDiagnostic(t *testing.T) {
	result := parse.Parse([]byte("fn ping() {}\nping<Int>()\n"), "main.ard")
	call := result.Program.Statements[1]
	c := checker.New("main.ard", checker.WrapStatementRuns(result.Program), nil)
	c.Check()
	diagnostic := requireDiagnosticCode(t, c.Diagnostics(), checker.DiagnosticCodeInvalidFunctionTypeArgs)
	if diagnostic.Primary.Span.Location != call.GetLocation() || diagnostic.Message != "function ping does not take type arguments" {
		t.Fatalf("diagnostic = %#v", diagnostic)
	}
}

func TestWrongFunctionTypeArgumentCountHasTruthfulLabel(t *testing.T) {
	source := "fn choose(a: $A, b: $B) {}\nchoose<Int>(1, 2)\n"
	result := parse.Parse([]byte(source), "main.ard")
	if len(result.Errors) > 0 {
		t.Fatalf("parse errors: %v", result.Errors)
	}
	c := checker.New("main.ard", checker.WrapStatementRuns(result.Program), nil)
	c.Check()
	diagnostic := requireDiagnosticCode(t, c.Diagnostics(), checker.DiagnosticCodeInvalidFunctionTypeArgs)
	if diagnostic.Message != "Expected 2 type arguments, got 1" || diagnostic.Primary.Message != "expected 2 type argument(s), but found 1" {
		t.Fatalf("diagnostic = %#v", diagnostic)
	}
}

func TestGoNamedArgumentHasStructuredDiagnostic(t *testing.T) {
	result := parse.Parse([]byte("use go:fmt\nfmt::Println(value: \"hello\")\n"), "main.ard")
	call := result.Program.Statements[0].(*parse.StaticFunction)
	c := checker.New("main.ard", checker.WrapStatementRuns(result.Program), nil, checker.CheckOptions{GoResolver: standardLibraryGoResolver(t)})
	c.Check()
	diagnostic := requireDiagnosticCode(t, c.Diagnostics(), checker.DiagnosticCodeNamedArgumentsUnsupported)
	if diagnostic.Primary.Span.Location != call.Function.Args[0].GetLocation() || diagnostic.Message != "Go function calls do not support named arguments" {
		t.Fatalf("diagnostic = %#v", diagnostic)
	}
}

func TestExplicitReferenceToLetStorageHasNoDiagnostic(t *testing.T) {
	result := parse.Parse([]byte("mut counter = 0\nlet reference = &mut counter\n"), "main.ard")
	if len(result.Errors) > 0 {
		t.Fatalf("parse errors: %v", result.Errors)
	}
	c := checker.New("main.ard", checker.WrapStatementRuns(result.Program), nil)
	c.Check()
	if c.HasErrors() {
		t.Fatalf("diagnostics = %#v, want addressable let storage to be borrowable", c.Diagnostics())
	}
}

func TestImmutableReferenceSlotRebindingPointsToDeclaration(t *testing.T) {
	source := "mut first = 1\nlet second = 2\nlet ref = &mut first\nref = mut second\n"
	result := parse.Parse([]byte(source), "main.ard")
	if len(result.Errors) > 0 {
		t.Fatalf("parse errors: %v", result.Errors)
	}
	declaration := result.Program.Statements[2].(*parse.VariableDeclaration)

	c := checker.New("main.ard", checker.WrapStatementRuns(result.Program), nil)
	c.Check()
	if len(c.Diagnostics()) != 1 {
		t.Fatalf("diagnostics = %#v, want one immutable-slot error", c.Diagnostics())
	}
	diagnostic := c.Diagnostics()[0]
	if diagnostic.Kind != checker.Error || len(diagnostic.Secondary) != 1 || diagnostic.Secondary[0].Span.Location != declaration.NameLocation {
		t.Fatalf("diagnostic = %#v", diagnostic)
	}
}

func TestWholeReferentAssignmentPointsToReferenceDeclaration(t *testing.T) {
	source := "mut items = [1: 2]\nmut ref = &mut items\nref = [9: 9]\n"
	result := parse.Parse([]byte(source), "main.ard")
	if len(result.Errors) > 0 {
		t.Fatalf("parse errors: %v", result.Errors)
	}
	declaration := result.Program.Statements[1].(*parse.VariableDeclaration)
	assignment := result.Program.Statements[2].(*parse.VariableAssignment)

	c := checker.New("main.ard", checker.WrapStatementRuns(result.Program), nil)
	c.Check()
	if len(c.Diagnostics()) != 1 {
		t.Fatalf("diagnostics = %#v, want one whole-referent error", c.Diagnostics())
	}
	diagnostic := requireDiagnosticCode(t, c.Diagnostics(), checker.DiagnosticCodeWholeReferentAssignment)
	if diagnostic.Kind != checker.Error || diagnostic.Primary.Span.Location != assignment.Target.GetLocation() || len(diagnostic.Secondary) != 1 || diagnostic.Secondary[0].Span.Location != declaration.NameLocation {
		t.Fatalf("diagnostic = %#v", diagnostic)
	}
}

func TestImmutablePropertyAssignmentHasStructuredLabels(t *testing.T) {
	source := "struct Box { value: Int }\nlet box = Box{value: 1}\nbox.value = 2\n"
	result := parse.Parse([]byte(source), "main.ard")
	if len(result.Errors) > 0 {
		t.Fatalf("parse errors: %v", result.Errors)
	}
	declaration := result.Program.Statements[1].(*parse.VariableDeclaration)
	assignment := result.Program.Statements[2].(*parse.VariableAssignment)

	c := checker.New("main.ard", checker.WrapStatementRuns(result.Program), nil)
	c.Check()
	// A field write through a non-writable place reports the interior
	// mutation diagnostic with the same structured labels.
	diagnostic := requireDiagnosticCode(t, c.Diagnostics(), checker.DiagnosticCodeValueInteriorMutation)
	if diagnostic.Primary.Span.Location != assignment.Target.GetLocation() || diagnostic.Primary.Message != "`box.value` is not writable" {
		t.Fatalf("primary = %#v", diagnostic.Primary)
	}
	if len(diagnostic.Secondary) != 1 || diagnostic.Secondary[0].Span.Location != declaration.NameLocation {
		t.Fatalf("secondary = %#v", diagnostic.Secondary)
	}
}

func TestOrdinaryMutableBindingReceiverRequiresReference(t *testing.T) {
	result := parse.Parse([]byte("mut values = [1]\nvalues.push(2)\n"), "main.ard")
	if len(result.Errors) > 0 {
		t.Fatalf("parse errors: %v", result.Errors)
	}
	declaration := result.Program.Statements[0].(*parse.VariableDeclaration)

	c := checker.New("main.ard", checker.WrapStatementRuns(result.Program), nil)
	c.Check()
	diagnostic := requireDiagnosticCode(t, c.Diagnostics(), checker.DiagnosticCodeValueInteriorMutation)
	if diagnostic.Title != "Mutating method requires a writable pointer" || diagnostic.Primary.Message != "`.push()` requires a `&mut` receiver" || strings.Contains(strings.ToLower(diagnostic.Text), "immutable") {
		t.Fatalf("diagnostic = %#v", diagnostic)
	}
	if len(diagnostic.Secondary) != 1 || diagnostic.Secondary[0].Span.Location != declaration.NameLocation {
		t.Fatalf("secondary = %#v", diagnostic.Secondary)
	}
}

func TestReferenceDestinationRequiresActualReference(t *testing.T) {
	source := "struct Box { value: Int }\nlet value = Box{value: 1}\nlet reference: &mut Box = value\n"
	result := parse.Parse([]byte(source), "main.ard")
	if len(result.Errors) > 0 {
		t.Fatalf("parse errors: %v", result.Errors)
	}
	c := checker.New("main.ard", checker.WrapStatementRuns(result.Program), nil)
	c.Check()
	diagnostic := requireDiagnosticCode(t, c.Diagnostics(), checker.DiagnosticCodeReferenceDestination)
	if diagnostic.Title != "Pointer destination requires a pointer" || !strings.Contains(diagnostic.Text, "`&mut`") {
		t.Fatalf("diagnostic = %#v", diagnostic)
	}
}

func TestReferenceParameterRequiresActualReference(t *testing.T) {
	source := "struct Box { value: Int }\nfn take(value: &mut Box) {}\nlet box = Box{value: 1}\ntake(box)\n"
	result := parse.Parse([]byte(source), "main.ard")
	if len(result.Errors) > 0 {
		t.Fatalf("parse errors: %v", result.Errors)
	}
	c := checker.New("main.ard", checker.WrapStatementRuns(result.Program), nil)
	c.Check()
	diagnostic := requireDiagnosticCode(t, c.Diagnostics(), checker.DiagnosticCodeReferenceDestination)
	if diagnostic.Title != "Pointer parameter requires a pointer" || len(diagnostic.Secondary) != 1 {
		t.Fatalf("diagnostic = %#v", diagnostic)
	}
}

func TestReferenceValueDestinationSuggestsPostfixDereference(t *testing.T) {
	source := "struct Box { value: Int }\nmut value = Box{value: 1}\nlet reference = &mut value\nlet snapshot: Box = reference\n"
	result := parse.Parse([]byte(source), "main.ard")
	if len(result.Errors) > 0 {
		t.Fatalf("parse errors: %v", result.Errors)
	}
	c := checker.New("main.ard", checker.WrapStatementRuns(result.Program), nil)
	c.Check()
	diagnostic := requireDiagnosticCode(t, c.Diagnostics(), checker.DiagnosticCodeReferenceValueMaterialization)
	if diagnostic.Title != "Value destination requires dereference" || !strings.Contains(diagnostic.Text, "pointer.*") || !strings.Contains(diagnostic.Text, "shallow copy") {
		t.Fatalf("diagnostic = %#v", diagnostic)
	}
}

func TestReferenceHintsRequireCompatibleReferentTypes(t *testing.T) {
	tests := []struct {
		name     string
		source   string
		rejected checker.DiagnosticCode
	}{
		{
			name:     "deref does not fix incompatible value destination",
			source:   "mut count = 1\nlet reference = &mut count\nlet text: Str = reference\n",
			rejected: checker.DiagnosticCodeReferenceValueMaterialization,
		},
		{
			name:     "mut does not fix incompatible reference parameter",
			source:   "struct Box { value: Int }\nfn take(value: &mut Box) {}\ntake(\"wrong\")\n",
			rejected: checker.DiagnosticCodeReferenceDestination,
		},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			result := parse.Parse([]byte(test.source), "main.ard")
			if len(result.Errors) > 0 {
				t.Fatalf("parse errors: %v", result.Errors)
			}
			c := checker.New("main.ard", checker.WrapStatementRuns(result.Program), nil)
			c.Check()
			if len(c.Diagnostics()) == 0 {
				t.Fatal("expected diagnostic")
			}
			for _, diagnostic := range c.Diagnostics() {
				if diagnostic.Code == test.rejected {
					t.Fatalf("incompatible referent received misleading diagnostic: %#v", diagnostic)
				}
			}
		})
	}
}

func TestWholeReferentDiagnosticsCoverScalarStructAndFieldWrites(t *testing.T) {
	tests := []struct {
		name   string
		source string
	}{
		{name: "scalar", source: "mut value = 1\nmut reference = &mut value\nreference = 2\n"},
		{name: "struct", source: "struct Box { value: Int }\nmut value = Box{value: 1}\nmut reference = &mut value\nreference = Box{value: 2}\n"},
		{name: "reference field", source: "struct Box { value: Int }\nstruct Holder { current: &mut Box }\nmut value = Box{value: 1}\nlet holder = &mut Holder{current: &mut value}\nholder.current = Box{value: 2}\n"},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			result := parse.Parse([]byte(test.source), "main.ard")
			if len(result.Errors) > 0 {
				t.Fatalf("parse errors: %v", result.Errors)
			}
			c := checker.New("main.ard", checker.WrapStatementRuns(result.Program), nil)
			c.Check()
			requireDiagnosticCode(t, c.Diagnostics(), checker.DiagnosticCodeWholeReferentAssignment)
		})
	}
}

func TestBorrowAndDerefFailuresUseDistinctDiagnostics(t *testing.T) {
	tests := []struct {
		name   string
		source string
		code   checker.DiagnosticCode
	}{
		{name: "non-addressable borrow", source: "struct Box { value: Int }\nfn make() Box { Box{value: 1} }\nlet reference = &mut make().value\n", code: checker.DiagnosticCodeNonAddressableBorrow},
		{name: "ordinary deref operand", source: "let value = 1\nlet snapshot = value.*\n", code: checker.DiagnosticCodeInvalidDerefOperand},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			result := parse.Parse([]byte(test.source), "main.ard")
			if len(result.Errors) > 0 {
				t.Fatalf("parse errors: %v", result.Errors)
			}
			c := checker.New("main.ard", checker.WrapStatementRuns(result.Program), nil)
			c.Check()
			requireDiagnosticCode(t, c.Diagnostics(), test.code)
		})
	}
}

func TestGoConstantAssignmentHasStructuredDiagnostic(t *testing.T) {
	source := "use go:time\nfn main() {\n  time::Nanosecond = 1\n}\n"
	result := parse.Parse([]byte(source), "main.ard")
	if len(result.Errors) > 0 {
		t.Fatalf("parse errors: %v", result.Errors)
	}
	c := checker.New("main.ard", checker.WrapStatementRuns(result.Program), nil, checker.CheckOptions{GoResolver: standardLibraryGoResolver(t)})
	c.Check()
	diagnostic := requireDiagnosticCode(t, c.Diagnostics(), checker.DiagnosticCodeGoConstantAssignment)
	if diagnostic.Message != "Cannot assign to Go constant: time::Nanosecond" || diagnostic.Primary.Message != "Go constants are not assignable" || len(diagnostic.Secondary) != 0 {
		t.Fatalf("diagnostic = %#v", diagnostic)
	}
}

func TestImmutableVariableAssignmentHasStructuredLabels(t *testing.T) {
	const filePath = "main.ard"
	result := parse.Parse([]byte("let count = 0\ncount = 1\n"), filePath)
	if len(result.Errors) > 0 {
		t.Fatalf("parse errors: %v", result.Errors)
	}

	declaration := result.Program.Statements[0].(*parse.VariableDeclaration).NameLocation
	assignment := result.Program.Statements[1].(*parse.VariableAssignment).Target.GetLocation()
	c := checker.New(filePath, checker.WrapStatementRuns(result.Program), nil)
	c.Check()
	if len(c.Diagnostics()) != 1 {
		t.Fatalf("diagnostics = %#v, want one", c.Diagnostics())
	}

	diagnostic := c.Diagnostics()[0]
	if diagnostic.Kind != checker.Error || diagnostic.Code != checker.DiagnosticCodeImmutableAssignment {
		t.Fatalf("kind/code = %q/%q", diagnostic.Kind, diagnostic.Code)
	}
	if diagnostic.Message != "Immutable variable: count" || diagnostic.Title != "Cannot assign to immutable variable" {
		t.Fatalf("message/title = %q/%q", diagnostic.Message, diagnostic.Title)
	}
	if diagnostic.Primary.Span != (checker.SourceSpan{FilePath: filePath, Location: assignment}) || diagnostic.Primary.Message != "cannot assign to `count`" {
		t.Fatalf("primary = %#v", diagnostic.Primary)
	}
	if len(diagnostic.Secondary) != 1 || diagnostic.Secondary[0].Span != (checker.SourceSpan{FilePath: filePath, Location: declaration}) || diagnostic.Secondary[0].Message != "`count` was declared immutable here" {
		t.Fatalf("secondary = %#v", diagnostic.Secondary)
	}
}

func TestImmutableAssignmentUsesInnermostBindingProvenance(t *testing.T) {
	result := parse.Parse([]byte("let value = 1\nfn main() {\n  let value = 2\n  value = 3\n}\n"), "main.ard")
	if len(result.Errors) > 0 {
		t.Fatalf("parse errors: %v", result.Errors)
	}

	c := checker.New("main.ard", checker.WrapStatementRuns(result.Program), nil)
	c.Check()
	if len(c.Diagnostics()) != 1 {
		t.Fatalf("diagnostics = %#v, want one", c.Diagnostics())
	}
	secondary := c.Diagnostics()[0].Secondary
	if len(secondary) != 1 || secondary[0].Span.Location.Start.Row != 3 {
		t.Fatalf("secondary = %#v, want inner declaration", secondary)
	}
}

func TestGenericMutableTraitProjectionDiagnosticPointsToGenericBody(t *testing.T) {
	result := parse.Parse([]byte(`trait Widget {
  fn mut event()
}

fn drive(root: mut Widget) {
  root.event()
}

fn forward(root: &mut $W) {
  drive(root)
}
`), "main.ard")
	if len(result.Errors) > 0 {
		t.Fatalf("parse errors: %v", result.Errors)
	}
	drive := result.Program.Statements[1].(*parse.FunctionDeclaration)
	forward := result.Program.Statements[2].(*parse.FunctionDeclaration)
	call := forward.Body[0].(*parse.FunctionCall)

	c := checker.New("main.ard", checker.WrapStatementRuns(result.Program), nil)
	c.Check()
	if len(c.Diagnostics()) != 1 {
		t.Fatalf("diagnostics = %#v, want one", c.Diagnostics())
	}
	diagnostic := c.Diagnostics()[0]
	if diagnostic.Code != checker.DiagnosticCodeIncorrectArgumentType || diagnostic.Message != "Type mismatch: Expected mut Widget, got &mut $W" {
		t.Fatalf("diagnostic = %#v", diagnostic)
	}
	if diagnostic.Primary.Span.Location != call.Args[0].Value.GetLocation() || diagnostic.Primary.Message != "this argument has type `&mut $W`" {
		t.Fatalf("primary = %#v", diagnostic.Primary)
	}
	if len(diagnostic.Secondary) != 1 || diagnostic.Secondary[0].Span.Location != drive.Parameters[0].GetLocation() {
		t.Fatalf("secondary = %#v, want drive parameter", diagnostic.Secondary)
	}
	if diagnostic.Secondary[0].Message != "parameter `root` requires `mut Widget`" {
		t.Fatalf("secondary label = %q", diagnostic.Secondary[0].Message)
	}
}

func TestReferenceArgumentMismatchPointsToParameter(t *testing.T) {
	result := parse.Parse([]byte("fn bump(value: &mut Int) {}\nmut value = 1\nbump(value)\n"), "main.ard")
	if len(result.Errors) > 0 {
		t.Fatalf("parse errors: %v", result.Errors)
	}
	declaration := result.Program.Statements[0].(*parse.FunctionDeclaration)

	c := checker.New("main.ard", checker.WrapStatementRuns(result.Program), nil)
	c.Check()
	if len(c.Diagnostics()) != 1 {
		t.Fatalf("diagnostics = %#v, want one reference-required error", c.Diagnostics())
	}
	diagnostic := c.Diagnostics()[0]
	if diagnostic.Kind != checker.Error {
		t.Fatalf("diagnostic = %#v", diagnostic)
	}
	if len(diagnostic.Secondary) != 1 || diagnostic.Secondary[0].Span.Location != declaration.Parameters[0].GetLocation() {
		t.Fatalf("secondary = %#v, want reference parameter", diagnostic.Secondary)
	}
}

func TestGenericArgumentMismatchRetainsParameterProvenance(t *testing.T) {
	result := parse.Parse([]byte("fn same(first: $T, second: $T) {}\nsame(1, \"x\")\n"), "main.ard")
	if len(result.Errors) > 0 {
		t.Fatalf("parse errors: %v", result.Errors)
	}
	declaration := result.Program.Statements[0].(*parse.FunctionDeclaration)

	c := checker.New("main.ard", checker.WrapStatementRuns(result.Program), nil)
	c.Check()
	if len(c.Diagnostics()) != 1 {
		t.Fatalf("diagnostics = %#v, want one", c.Diagnostics())
	}
	diagnostic := c.Diagnostics()[0]
	if diagnostic.Code != checker.DiagnosticCodeIncorrectArgumentType || len(diagnostic.Secondary) != 2 {
		t.Fatalf("diagnostic = %#v", diagnostic)
	}
	if diagnostic.Secondary[1].Span.Location != declaration.Parameters[1].GetLocation() {
		t.Fatalf("parameter secondary = %#v, want second parameter", diagnostic.Secondary[1])
	}
}

func TestGoFunctionArgumentOmitsSyntheticParameterLabel(t *testing.T) {
	result := parse.Parse([]byte("use go:fmt\nfmt::Fprint(\"hello\")\n"), "main.ard")
	if len(result.Errors) > 0 {
		t.Fatalf("parse errors: %v", result.Errors)
	}
	c := checker.New("main.ard", checker.WrapStatementRuns(result.Program), nil, checker.CheckOptions{GoResolver: standardLibraryGoResolver(t)})
	c.Check()
	if len(c.Diagnostics()) != 1 {
		t.Fatalf("diagnostics = %#v, want one", c.Diagnostics())
	}
	diagnostic := c.Diagnostics()[0]
	if diagnostic.Code != checker.DiagnosticCodeIncorrectArgumentType {
		t.Fatalf("code = %q, want incorrect argument type", diagnostic.Code)
	}
	if len(diagnostic.Secondary) != 0 {
		t.Fatalf("secondary = %#v, want no source label for Go parameter", diagnostic.Secondary)
	}
	if diagnostic.Primary.Message != "expected `io::Writer`, but this argument has type `Str`" {
		t.Fatalf("primary label = %q", diagnostic.Primary.Message)
	}
}

func TestImportedFunctionArgumentPointsToParameterModule(t *testing.T) {
	root := t.TempDir()
	if err := os.WriteFile(filepath.Join(root, "ard.toml"), []byte("name = \"app\"\nard = \">= 0.27.0\"\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	apiPath := filepath.Join(root, "api.ard")
	apiSource := []byte("fn greet(name: Str) {}\n")
	if err := os.WriteFile(apiPath, apiSource, 0o644); err != nil {
		t.Fatal(err)
	}
	mainPath := filepath.Join(root, "main.ard")
	mainResult := parse.Parse([]byte("use app/api\napi::greet(42)\n"), mainPath)
	if len(mainResult.Errors) > 0 {
		t.Fatalf("main parse errors: %v", mainResult.Errors)
	}
	apiResult := parse.Parse(apiSource, apiPath)
	if len(apiResult.Errors) > 0 {
		t.Fatalf("api parse errors: %v", apiResult.Errors)
	}
	parameterLocation := apiResult.Program.Statements[0].(*parse.FunctionDeclaration).Parameters[0].GetLocation()

	resolver, err := checker.NewModuleResolver(root)
	if err != nil {
		t.Fatal(err)
	}
	c := checker.New(mainPath, checker.WrapStatementRuns(mainResult.Program), resolver)
	c.Check()
	if len(c.Diagnostics()) != 1 {
		t.Fatalf("diagnostics = %#v, want one", c.Diagnostics())
	}

	diagnostic := c.Diagnostics()[0]
	if diagnostic.Code != checker.DiagnosticCodeIncorrectArgumentType || len(diagnostic.Secondary) != 1 {
		t.Fatalf("diagnostic = %#v", diagnostic)
	}
	secondary := diagnostic.Secondary[0].Span
	if filepath.Base(secondary.FilePath) != "api.ard" || secondary.Location != parameterLocation {
		t.Fatalf("parameter span = %#v, want api.ard at %v", secondary, parameterLocation)
	}
}

func TestIncorrectFunctionArgumentHasStructuredLabels(t *testing.T) {
	const filePath = "main.ard"
	result := parse.Parse([]byte("fn greet(name: Str) {}\ngreet(42)\n"), filePath)
	if len(result.Errors) > 0 {
		t.Fatalf("parse errors: %v", result.Errors)
	}
	declaration := result.Program.Statements[0].(*parse.FunctionDeclaration)
	call := result.Program.Statements[1].(*parse.FunctionCall)

	c := checker.New(filePath, checker.WrapStatementRuns(result.Program), nil)
	c.Check()
	if len(c.Diagnostics()) != 1 {
		t.Fatalf("diagnostics = %#v, want one", c.Diagnostics())
	}

	diagnostic := c.Diagnostics()[0]
	if diagnostic.Code != checker.DiagnosticCodeIncorrectArgumentType {
		t.Fatalf("code = %q, want incorrect argument type", diagnostic.Code)
	}
	if diagnostic.Message != "Type mismatch: Expected Str, got Int" || diagnostic.Title != "Incorrect argument type" {
		t.Fatalf("message/title = %q/%q", diagnostic.Message, diagnostic.Title)
	}
	if diagnostic.Primary.Span.Location != call.Args[0].Value.GetLocation() || diagnostic.Primary.Message != "this argument has type `Int`" {
		t.Fatalf("primary = %#v", diagnostic.Primary)
	}
	if len(diagnostic.Secondary) != 1 || diagnostic.Secondary[0].Span.Location != declaration.Parameters[0].GetLocation() {
		t.Fatalf("secondary = %#v", diagnostic.Secondary)
	}
	if diagnostic.Secondary[0].Message != "parameter `name` requires `Str`" {
		t.Fatalf("secondary label = %q", diagnostic.Secondary[0].Message)
	}
}

func requireDiagnosticCode(t *testing.T, diagnostics []checker.Diagnostic, code checker.DiagnosticCode) checker.Diagnostic {
	t.Helper()
	for _, diagnostic := range diagnostics {
		if diagnostic.Code == code {
			return diagnostic
		}
	}
	t.Fatalf("diagnostics = %#v, want code %q", diagnostics, code)
	return checker.Diagnostic{}
}

func TestFunctionReturnMismatchHasStructuredLabels(t *testing.T) {
	result := parse.Parse([]byte("fn answer() Int {\n  false\n}\n"), "main.ard")
	if len(result.Errors) > 0 {
		t.Fatalf("parse errors: %v", result.Errors)
	}
	function := result.Program.Statements[0].(*parse.FunctionDeclaration)

	c := checker.New("main.ard", checker.WrapStatementRuns(result.Program), nil)
	c.Check()
	diagnostic := requireDiagnosticCode(t, c.Diagnostics(), checker.DiagnosticCodeTypeMismatch)
	if diagnostic.Primary.Span.Location != function.Body[0].GetLocation() || diagnostic.Primary.Message != "this expression has type `Bool`" {
		t.Fatalf("primary = %#v", diagnostic.Primary)
	}
	if len(diagnostic.Secondary) != 1 || diagnostic.Secondary[0].Span.Location != function.ReturnType.GetLocation() || diagnostic.Secondary[0].Message != "this return annotation requires `Int`" {
		t.Fatalf("secondary = %#v", diagnostic.Secondary)
	}
}

func TestIfBranchMismatchHasStructuredLabels(t *testing.T) {
	result := parse.Parse([]byte("fn pick() Int {\n  if true {\n    1\n  } else {\n    \"no\"\n  }\n}\n"), "main.ard")
	if len(result.Errors) > 0 {
		t.Fatalf("parse errors: %v", result.Errors)
	}
	chain := result.Program.Statements[0].(*parse.FunctionDeclaration).Body[0].(*parse.IfStatement)
	elseBranch := chain.Else.(*parse.IfStatement)

	c := checker.New("main.ard", result.Program, nil)
	c.Check()
	diagnostic := requireDiagnosticCode(t, c.Diagnostics(), checker.DiagnosticCodeBranchTypeMismatch)
	// The function's result type is what the branches must produce, so
	// the one out of line with it is blamed.
	if diagnostic.Message != "All branches must have the same result type" || diagnostic.Primary.Span.Location != elseBranch.Body[0].GetLocation() ||
		diagnostic.Primary.Message != "this branch produces `Str`, but `Int` is expected" {
		t.Fatalf("diagnostic = %#v", diagnostic)
	}
	if len(diagnostic.Secondary) != 0 {
		t.Fatalf("secondary = %#v", diagnostic.Secondary)
	}
}

func TestMatchBranchMismatchHasStructuredDiagnostic(t *testing.T) {
	source := `
fn side_effect() {}
fn get() Str!Str { Result::ok("ok") }
fn main() {
  let category = match get() {
    ok(value) => value,
    err(_) => side_effect(),
  }
}
`
	result := parse.Parse([]byte(source), "main.ard")
	if len(result.Errors) > 0 {
		t.Fatalf("parse errors: %v", result.Errors)
	}
	c := checker.New("main.ard", result.Program, nil)
	c.Check()
	diagnostic := requireDiagnosticCode(t, c.Diagnostics(), checker.DiagnosticCodeBranchTypeMismatch)
	if diagnostic.Message != "Type mismatch in match branches: expected Str, got Void" || diagnostic.Title != "Incompatible match branch types" {
		t.Fatalf("diagnostic = %#v", diagnostic)
	}
	if diagnostic.Primary.Message != "this branch produces `Void`" || len(diagnostic.Secondary) != 1 ||
		diagnostic.Secondary[0].Message != "an earlier branch produces `Str`" || diagnostic.Secondary[0].Span.Location.Start.Row != 6 {
		t.Fatalf("labels = %#v / %#v", diagnostic.Primary, diagnostic.Secondary)
	}
}

func TestValueIfWithoutElseHasStructuredDiagnostic(t *testing.T) {
	result := parse.Parse([]byte("fn answer() Int {\n  if true {\n    1\n  }\n}\n"), "main.ard")
	if len(result.Errors) > 0 {
		t.Fatalf("parse errors: %v", result.Errors)
	}
	function := result.Program.Statements[0].(*parse.FunctionDeclaration)
	chain := function.Body[0].(*parse.IfStatement)

	c := checker.New("main.ard", checker.WrapStatementRuns(result.Program), nil)
	c.Check()
	diagnostic := requireDiagnosticCode(t, c.Diagnostics(), checker.DiagnosticCodeNonExhaustiveValueIf)
	if diagnostic.Message != "if used as a value must have an else branch" || diagnostic.Primary.Span.Location != chain.GetLocation() {
		t.Fatalf("diagnostic = %#v", diagnostic)
	}
}

func TestInvalidMapKeyTypeHasStructuredDiagnostic(t *testing.T) {
	tests := []struct {
		name   string
		source string
		span   func(*parse.Program) parse.Location
	}{
		{
			name:   "declared map key",
			source: "let values: [[Int]: Str] = [:]\n",
			span: func(program *parse.Program) parse.Location {
				declaration := program.Statements[0].(*parse.VariableDeclaration)
				return declaration.Type.(*parse.Map).Key.GetLocation()
			},
		},
		{
			name:   "inferred map key",
			source: "let values = [[1]: \"one\"]\n",
			span: func(program *parse.Program) parse.Location {
				declaration := program.Statements[0].(*parse.VariableDeclaration)
				return declaration.Value.(*parse.MapLiteral).Entries[0].Key.GetLocation()
			},
		},
		{
			// A call key is checked like any other key expression (#581).
			name:   "inferred call map key",
			source: "fn key() [Int] {\n  [1]\n}\nlet values = [key(): \"one\"]\n",
			span: func(program *parse.Program) parse.Location {
				declaration := program.Statements[1].(*parse.VariableDeclaration)
				return declaration.Value.(*parse.MapLiteral).Entries[0].Key.GetLocation()
			},
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			result := parse.Parse([]byte(tt.source), "main.ard")
			if len(result.Errors) > 0 {
				t.Fatalf("parse errors: %v", result.Errors)
			}
			c := checker.New("main.ard", checker.WrapStatementRuns(result.Program), nil)
			c.Check()
			diagnostic := requireDiagnosticCode(t, c.Diagnostics(), checker.DiagnosticCodeInvalidMapKeyType)
			if diagnostic.Primary.Span.Location != tt.span(result.Program) || diagnostic.Primary.Message != "`[Int]` cannot be used as a map key" {
				t.Fatalf("diagnostic = %#v", diagnostic)
			}
			if len(diagnostic.Secondary) != 0 {
				t.Fatalf("secondary = %#v", diagnostic.Secondary)
			}
		})
	}
}

func TestGenericTypeUsageHasStructuredDiagnostics(t *testing.T) {
	tests := []struct {
		name          string
		source        string
		code          checker.DiagnosticCode
		legacyMessage string
	}{
		{
			name:          "non-generic specialization",
			source:        "struct Plain {\n  value: Int,\n}\nfn consume(value: Plain<Int>) {}\n",
			code:          checker.DiagnosticCodeNonGenericSpecialization,
			legacyMessage: "Type is not generic and cannot be specialized.",
		},
		{
			name:          "incorrect type argument count",
			source:        "struct Pair {\n  first: $A,\n  second: $B,\n}\nfn consume(value: Pair<Int>) {}\n",
			code:          checker.DiagnosticCodeIncorrectTypeArgCount,
			legacyMessage: "Incorrect number of type arguments: expected 2, got 1",
		},
		{
			name:          "missing named type arguments",
			source:        "struct Box {\n  value: $T,\n}\nfn consume(value: Box) {}\n",
			code:          checker.DiagnosticCodeMissingTypeArguments,
			legacyMessage: "Generic type Box requires type arguments",
		},
		{
			name:          "missing builtin type arguments",
			source:        "fn consume(value: Maybe) {}\n",
			code:          checker.DiagnosticCodeIncorrectTypeArgCount,
			legacyMessage: "Generic type Maybe requires type arguments",
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			result := parse.Parse([]byte(tt.source), "main.ard")
			if len(result.Errors) > 0 {
				t.Fatalf("parse errors: %v", result.Errors)
			}
			c := checker.New("main.ard", checker.WrapStatementRuns(result.Program), nil)
			c.Check()
			diagnostic := requireDiagnosticCode(t, c.Diagnostics(), tt.code)
			if diagnostic.Message != tt.legacyMessage || diagnostic.Primary.Span.FilePath != "main.ard" || diagnostic.Primary.Message == "" {
				t.Fatalf("diagnostic = %#v", diagnostic)
			}
		})
	}
}

func TestGenericInstantiationCycleDiagnostics(t *testing.T) {
	t.Run("growing self application", func(t *testing.T) {
		result := parse.Parse([]byte("struct Chain<$T> {\n  next: fn(Chain<[$T]>),\n}\n"), "main.ard")
		if len(result.Errors) > 0 {
			t.Fatalf("parse errors: %v", result.Errors)
		}
		c := checker.New("main.ard", checker.WrapStatementRuns(result.Program), nil)
		c.Check()
		diagnostic := requireDiagnosticCode(t, c.Diagnostics(), checker.DiagnosticCodeGenericInstantiationCycle)
		if diagnostic.Message != "Generic instantiation cycle grows type arguments: Chain.next" {
			t.Fatalf("diagnostic = %#v", diagnostic)
		}
	})

	t.Run("growing mutual application", func(t *testing.T) {
		result := parse.Parse([]byte("struct A<$T> {\n  next: fn(B<[$T]>),\n}\nstruct B<$U> {\n  next: fn(A<$U>),\n}\n"), "main.ard")
		if len(result.Errors) > 0 {
			t.Fatalf("parse errors: %v", result.Errors)
		}
		c := checker.New("main.ard", checker.WrapStatementRuns(result.Program), nil)
		c.Check()
		count := 0
		for _, diagnostic := range c.Diagnostics() {
			if diagnostic.Code == checker.DiagnosticCodeGenericInstantiationCycle {
				count++
			}
		}
		if count != 1 {
			t.Fatalf("diagnostics = %#v, want one instantiation cycle", c.Diagnostics())
		}
	})

	t.Run("growth composed from alternative fields", func(t *testing.T) {
		result := parse.Parse([]byte("struct Cycle<$T, $U> {\n  swap: fn(Cycle<$U, $T>),\n  wrap: fn(Cycle<[$U], Int>),\n}\n"), "main.ard")
		if len(result.Errors) > 0 {
			t.Fatalf("parse errors: %v", result.Errors)
		}
		c := checker.New("main.ard", checker.WrapStatementRuns(result.Program), nil)
		c.Check()
		requireDiagnosticCode(t, c.Diagnostics(), checker.DiagnosticCodeGenericInstantiationCycle)
	})

	for _, source := range []string{
		"struct Cached<$T> {\n  next: fn(Cached<Int>),\n}\n",
		"struct A<$T, $U> {\n  next: fn(B<$U, $T>),\n}\nstruct B<$X, $Y> {\n  next: fn(A<$Y, $X>),\n}\n",
	} {
		result := parse.Parse([]byte(source), "main.ard")
		if len(result.Errors) > 0 {
			t.Fatalf("parse errors: %v", result.Errors)
		}
		c := checker.New("main.ard", checker.WrapStatementRuns(result.Program), nil)
		c.Check()
		if c.HasErrors() {
			t.Fatalf("diagnostics = %v, want none", c.Diagnostics())
		}
	}
}

func TestGenericDeclarationRulesHaveStructuredDiagnostics(t *testing.T) {
	t.Run("recursive generic value layout", func(t *testing.T) {
		result := parse.Parse([]byte("struct Node {\n  next: Node<$T>,\n}\n"), "main.ard")
		if len(result.Errors) > 0 {
			t.Fatalf("parse errors: %v", result.Errors)
		}
		c := checker.New("main.ard", checker.WrapStatementRuns(result.Program), nil)
		c.Check()
		diagnostic := requireDiagnosticCode(t, c.Diagnostics(), checker.DiagnosticCodeRecursiveStructLayout)
		if diagnostic.Message != "Recursive field Node.next has infinite size. "+"Put the recursive reference behind mut, list, map, nullable, trait, or function indirection." {
			t.Fatalf("diagnostic = %#v", diagnostic)
		}
	})

	t.Run("method introduced generic", func(t *testing.T) {
		source := "struct Box {\n  item: Int,\n}\nimpl Box {\n  fn get(value: $U) Int { self.item }\n}\n"
		result := parse.Parse([]byte(source), "main.ard")
		if len(result.Errors) > 0 {
			t.Fatalf("parse errors: %v", result.Errors)
		}
		c := checker.New("main.ard", checker.WrapStatementRuns(result.Program), nil)
		c.Check()
		diagnostic := requireDiagnosticCode(t, c.Diagnostics(), checker.DiagnosticCodeMethodIntroducedGeneric)
		if diagnostic.Primary.Message != "`$U` is not a generic parameter of the receiver type" {
			t.Fatalf("diagnostic = %#v", diagnostic)
		}
	})
}

func TestUnboundGenericTypeArgumentHasStructuredDiagnostic(t *testing.T) {
	result := parse.Parse([]byte("fn raw(value: $T) $T { value }\nraw<$U>(1)\n"), "main.ard")
	if len(result.Errors) > 0 {
		t.Fatalf("parse errors: %v", result.Errors)
	}
	c := checker.New("main.ard", checker.WrapStatementRuns(result.Program), nil)
	c.Check()
	diagnostic := requireDiagnosticCode(t, c.Diagnostics(), checker.DiagnosticCodeUnboundGenericTypeArg)
	if diagnostic.Message != "unbound generic type argument $U" || diagnostic.Primary.Message != "`$U` cannot be used as a type argument here" {
		t.Fatalf("diagnostic = %#v", diagnostic)
	}
}

func TestStaticFunctionNotTopLevelHasStructuredDiagnostic(t *testing.T) {
	result := parse.Parse([]byte("struct Box {}\nfn outer() {\n  fn Box::read() Int { 1 }\n  ()\n}\n"), "main.ard")
	if len(result.Errors) > 0 {
		t.Fatalf("parse errors: %v", result.Errors)
	}
	c := checker.New("main.ard", checker.WrapStatementRuns(result.Program), nil)
	c.Check()
	diagnostic := requireDiagnosticCode(t, c.Diagnostics(), checker.DiagnosticCodeStaticFunctionNotTopLevel)
	if diagnostic.Message != "static function Box::read must be a top-level declaration" || diagnostic.Primary.Message != "move this static function to the module level" {
		t.Fatalf("diagnostic = %#v", diagnostic)
	}
}

func TestUnsupportedLocalGenericFunctionHasStructuredDiagnostic(t *testing.T) {
	result := parse.Parse([]byte("fn outer() {\n  fn identity(value: $T) $T { value }\n}\n"), "main.ard")
	if len(result.Errors) > 0 {
		t.Fatalf("parse errors: %v", result.Errors)
	}
	c := checker.New("main.ard", checker.WrapStatementRuns(result.Program), nil)
	c.Check()
	diagnostic := requireDiagnosticCode(t, c.Diagnostics(), checker.DiagnosticCodeUnsupportedLocalGeneric)
	if diagnostic.Message != "generic local function identity is not supported" || diagnostic.Primary.Message != "local function signatures cannot contain generic parameters" {
		t.Fatalf("diagnostic = %#v", diagnostic)
	}
}

func TestBuiltInTypeRedeclarationHasStructuredDiagnostic(t *testing.T) {
	result := parse.Parse([]byte("struct Sender {}\n"), "main.ard")
	if len(result.Errors) > 0 {
		t.Fatalf("parse errors: %v", result.Errors)
	}
	declaration := result.Program.Statements[0].(*parse.StructDefinition)

	c := checker.New("main.ard", checker.WrapStatementRuns(result.Program), nil)
	c.Check()
	if len(c.Diagnostics()) != 1 {
		t.Fatalf("diagnostics = %#v, want one", c.Diagnostics())
	}
	diagnostic := c.Diagnostics()[0]
	if diagnostic.Code != checker.DiagnosticCodeBuiltInTypeRedeclaration || diagnostic.Message != "Sender is a built-in type and cannot be redeclared" {
		t.Fatalf("code/message = %q/%q", diagnostic.Code, diagnostic.Message)
	}
	if diagnostic.Primary.Span.Location != declaration.Name.GetLocation() || len(diagnostic.Secondary) != 0 {
		t.Fatalf("labels = %#v / %#v", diagnostic.Primary, diagnostic.Secondary)
	}
}

func TestRecursiveTypeAliasHasStructuredCycleLabels(t *testing.T) {
	result := parse.Parse([]byte("type A = B\ntype B = A\n"), "main.ard")
	if len(result.Errors) > 0 {
		t.Fatalf("parse errors: %v", result.Errors)
	}
	first := result.Program.Statements[0].(*parse.TypeDeclaration)
	second := result.Program.Statements[1].(*parse.TypeDeclaration)

	c := checker.New("main.ard", checker.WrapStatementRuns(result.Program), nil)
	c.Check()
	if len(c.Diagnostics()) != 1 {
		t.Fatalf("diagnostics = %#v, want one", c.Diagnostics())
	}
	diagnostic := c.Diagnostics()[0]
	if diagnostic.Code != checker.DiagnosticCodeRecursiveTypeAlias || diagnostic.Message != "Recursive type alias: A" {
		t.Fatalf("code/message = %q/%q", diagnostic.Code, diagnostic.Message)
	}
	if diagnostic.Primary.Span.Location != second.Type[0].GetLocation() {
		t.Fatalf("primary = %#v, want closing B -> A reference", diagnostic.Primary)
	}
	if len(diagnostic.Secondary) != 1 || diagnostic.Secondary[0].Span.Location != first.Type[0].GetLocation() {
		t.Fatalf("secondary = %#v, want opening A -> B reference", diagnostic.Secondary)
	}
}

func TestRecursiveTypeAliasDirectCycleHasNoSecondaryLabel(t *testing.T) {
	result := parse.Parse([]byte("type Node = Node\n"), "main.ard")
	if len(result.Errors) > 0 {
		t.Fatalf("parse errors: %v", result.Errors)
	}
	declaration := result.Program.Statements[0].(*parse.TypeDeclaration)
	c := checker.New("main.ard", checker.WrapStatementRuns(result.Program), nil)
	c.Check()
	if len(c.Diagnostics()) != 1 || c.Diagnostics()[0].Code != checker.DiagnosticCodeRecursiveTypeAlias {
		t.Fatalf("diagnostics = %#v", c.Diagnostics())
	}
	if c.Diagnostics()[0].Primary.Span.Location != declaration.Type[0].GetLocation() || len(c.Diagnostics()[0].Secondary) != 0 {
		t.Fatalf("labels = %#v / %#v", c.Diagnostics()[0].Primary, c.Diagnostics()[0].Secondary)
	}
}

func TestNestedRecursiveTypeAliasesHaveCompleteCycleLabels(t *testing.T) {
	result := parse.Parse([]byte("type A = [B]\ntype B = A\n"), "main.ard")
	if len(result.Errors) > 0 {
		t.Fatalf("parse errors: %v", result.Errors)
	}
	first := result.Program.Statements[0].(*parse.TypeDeclaration)
	second := result.Program.Statements[1].(*parse.TypeDeclaration)
	c := checker.New("main.ard", checker.WrapStatementRuns(result.Program), nil)
	c.Check()
	if len(c.Diagnostics()) != 1 || c.Diagnostics()[0].Code != checker.DiagnosticCodeRecursiveTypeAlias {
		t.Fatalf("diagnostics = %#v", c.Diagnostics())
	}
	diagnostic := c.Diagnostics()[0]
	if diagnostic.Primary.Span.Location != second.Type[0].GetLocation() {
		t.Fatalf("primary = %#v", diagnostic.Primary)
	}
	if len(diagnostic.Secondary) != 1 || diagnostic.Secondary[0].Span.Location != first.Type[0].(*parse.List).Element.GetLocation() {
		t.Fatalf("secondary = %#v", diagnostic.Secondary)
	}
}

func TestNestedDirectRecursiveTypeAliasDoesNotPanic(t *testing.T) {
	result := parse.Parse([]byte("type Node = [Node]\n"), "main.ard")
	if len(result.Errors) > 0 {
		t.Fatalf("parse errors: %v", result.Errors)
	}
	c := checker.New("main.ard", checker.WrapStatementRuns(result.Program), nil)
	c.Check()
	if len(c.Diagnostics()) != 1 || c.Diagnostics()[0].Code != checker.DiagnosticCodeRecursiveTypeAlias {
		t.Fatalf("diagnostics = %#v", c.Diagnostics())
	}
}

func TestNonRecursiveTypeAliasChainIsAllowed(t *testing.T) {
	result := parse.Parse([]byte("type A = [Int]\ntype B = A\n"), "main.ard")
	if len(result.Errors) > 0 {
		t.Fatalf("parse errors: %v", result.Errors)
	}
	c := checker.New("main.ard", checker.WrapStatementRuns(result.Program), nil)
	c.Check()
	if len(c.Diagnostics()) != 0 {
		t.Fatalf("diagnostics = %#v, want none", c.Diagnostics())
	}
}

func TestRecursiveStructLayoutHasStructuredCycleLabels(t *testing.T) {
	result := parse.Parse([]byte("struct A {\n  b: B,\n}\nstruct B {\n  a: A,\n}\n"), "main.ard")
	if len(result.Errors) > 0 {
		t.Fatalf("parse errors: %v", result.Errors)
	}
	first := result.Program.Statements[0].(*parse.StructDefinition)
	second := result.Program.Statements[1].(*parse.StructDefinition)

	c := checker.New("main.ard", checker.WrapStatementRuns(result.Program), nil)
	c.Check()
	if len(c.Diagnostics()) != 1 {
		t.Fatalf("diagnostics = %#v, want one", c.Diagnostics())
	}
	diagnostic := c.Diagnostics()[0]
	if diagnostic.Code != checker.DiagnosticCodeRecursiveStructLayout || diagnostic.Message != "Recursive field A.b has infinite size. "+"Put the recursive reference behind mut, list, map, nullable, trait, or function indirection." {
		t.Fatalf("code/message = %q/%q", diagnostic.Code, diagnostic.Message)
	}
	if diagnostic.Primary.Span.Location != first.Fields[0].Name.GetLocation() {
		t.Fatalf("primary = %#v", diagnostic.Primary)
	}
	if len(diagnostic.Secondary) != 1 || diagnostic.Secondary[0].Span.Location != second.Fields[0].Name.GetLocation() {
		t.Fatalf("secondary = %#v", diagnostic.Secondary)
	}
}

func TestRecursiveStructLayoutExpandsGenericApplications(t *testing.T) {
	for _, source := range []string{
		"struct Box<$T> { value: $T }\nstruct Node { next: Box<Node> }\n",
		"struct Node { children: [Node; 1] }\n",
		"struct Chain<$T> { next: Chain<[$T]> }\n",
	} {
		result := parse.Parse([]byte(source), "main.ard")
		if len(result.Errors) > 0 {
			t.Fatalf("parse errors: %v", result.Errors)
		}
		c := checker.New("main.ard", checker.WrapStatementRuns(result.Program), nil)
		c.Check()
		requireDiagnosticCode(t, c.Diagnostics(), checker.DiagnosticCodeRecursiveStructLayout)
	}
}

func TestRecursiveStructLayoutAllowsIndirectRecursion(t *testing.T) {
	for _, source := range []string{
		"struct Node {\n  children: [Node],\n}\n",
		"struct Node {\n  child: Node?,\n}\n",
		"struct Node {\n  children: [Node?; 1],\n}\n",
	} {
		result := parse.Parse([]byte(source), "main.ard")
		if len(result.Errors) > 0 {
			t.Fatalf("parse errors: %v", result.Errors)
		}
		c := checker.New("main.ard", checker.WrapStatementRuns(result.Program), nil)
		c.Check()
		if len(c.Diagnostics()) != 0 {
			t.Fatalf("diagnostics = %#v, want none", c.Diagnostics())
		}
	}
}

func TestRecursiveStructLayoutDistinguishesSiblingGenericApplications(t *testing.T) {
	source := "struct Pair<$A, $B> { first: $A, second: $B }\nstruct Box<$T> { value: $T }\nstruct Node { pair: Pair<Box<Int>, Box<Node>> }\n"
	for range 30 {
		result := parse.Parse([]byte(source), "main.ard")
		if len(result.Errors) > 0 {
			t.Fatalf("parse errors: %v", result.Errors)
		}
		c := checker.New("main.ard", checker.WrapStatementRuns(result.Program), nil)
		c.Check()
		requireDiagnosticCode(t, c.Diagnostics(), checker.DiagnosticCodeRecursiveStructLayout)
	}
}

func TestStructMapKeysAreStructurallyComparable(t *testing.T) {
	for _, source := range []string{
		"struct Node { children: [Node:Int] }\n",
		"struct Key { values: [Int] }\nfn consume(values: [Key:Int]) {}\nfn main() {}\n",
		"struct Wrap<$T> { value: $T }\nfn consume(values: [Wrap<Wrap<[Int]>>:Int]) {}\nfn main() {}\n",
	} {
		result := parse.Parse([]byte(source), "main.ard")
		if len(result.Errors) > 0 {
			t.Fatalf("parse errors: %v", result.Errors)
		}
		c := checker.New("main.ard", checker.WrapStatementRuns(result.Program), nil)
		c.Check()
		requireDiagnosticCode(t, c.Diagnostics(), checker.DiagnosticCodeInvalidMapKeyType)
		for _, diagnostic := range c.Diagnostics() {
			if diagnostic.Code == checker.DiagnosticCodeRecursiveStructLayout {
				t.Fatalf("map key reported as recursive layout: %#v", diagnostic)
			}
		}
	}
}

type failingGoResolver struct{}

func (failingGoResolver) ResolveGoPackage(string) (*checker.GoPackage, error) {
	return nil, errors.New("package unavailable")
}

func TestFailedGoImportHasStructuredDiagnostic(t *testing.T) {
	const filePath = "main.ard"
	result := parse.Parse([]byte("use go:example.invalid/pkg\n"), filePath)
	if len(result.Errors) > 0 {
		t.Fatalf("parse errors: %v", result.Errors)
	}

	c := checker.New(filePath, checker.WrapStatementRuns(result.Program), nil, checker.CheckOptions{GoResolver: failingGoResolver{}})
	c.Check()
	if len(c.Diagnostics()) != 1 {
		t.Fatalf("diagnostics = %#v, want one", c.Diagnostics())
	}

	diagnostic := c.Diagnostics()[0]
	if diagnostic.Code != checker.DiagnosticCodeGoImportResolution || diagnostic.Text != "package unavailable" {
		t.Fatalf("code/text = %q/%q", diagnostic.Code, diagnostic.Text)
	}
	if diagnostic.Primary.Span.Location != result.Program.Imports[0].PathLocation {
		t.Fatalf("primary span = %v, want path span %v", diagnostic.Primary.Span.Location, result.Program.Imports[0].PathLocation)
	}
	if diagnostic.Primary.Message != "could not resolve Go package `example.invalid/pkg`" {
		t.Fatalf("primary message = %q", diagnostic.Primary.Message)
	}
}

func TestFailedArdImportHasStructuredDiagnostic(t *testing.T) {
	root := t.TempDir()
	if err := os.WriteFile(filepath.Join(root, "ard.toml"), []byte("name = \"app\"\nard = \">= 0.1.0\"\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	resolver, err := checker.NewModuleResolver(root)
	if err != nil {
		t.Fatal(err)
	}
	filePath := filepath.Join(root, "main.ard")
	result := parse.Parse([]byte("use app/missing\n"), filePath)
	if len(result.Errors) > 0 {
		t.Fatalf("parse errors: %v", result.Errors)
	}

	c := checker.New(filePath, checker.WrapStatementRuns(result.Program), resolver, checker.CheckOptions{ModulePath: "app/main"})
	c.Check()
	if len(c.Diagnostics()) != 1 {
		t.Fatalf("diagnostics = %#v, want one", c.Diagnostics())
	}

	diagnostic := c.Diagnostics()[0]
	if diagnostic.Code != checker.DiagnosticCodeImportResolution {
		t.Fatalf("code = %q", diagnostic.Code)
	}
	if diagnostic.Primary.Span.Location != result.Program.Imports[0].PathLocation || diagnostic.Primary.Message != "could not resolve module `app/missing`" {
		t.Fatalf("primary = %#v", diagnostic.Primary)
	}
	if diagnostic.Text == "" {
		t.Fatal("resolution cause was omitted")
	}
}

func TestCircularImportHasStructuredDiagnostic(t *testing.T) {
	root := t.TempDir()
	write := func(name, contents string) {
		t.Helper()
		if err := os.WriteFile(filepath.Join(root, name), []byte(contents), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	write("ard.toml", "name = \"app\"\nard = \">= 0.1.0\"\n")
	write("a.ard", "use app/b\n")
	write("b.ard", "use app/a\n")

	resolver, err := checker.NewModuleResolver(root)
	if err != nil {
		t.Fatal(err)
	}
	filePath := filepath.Join(root, "main.ard")
	result := parse.Parse([]byte("use app/a\n"), filePath)
	if len(result.Errors) > 0 {
		t.Fatalf("parse errors: %v", result.Errors)
	}
	aResult := parse.Parse([]byte("use app/b\n"), filepath.Join(root, "a.ard"))
	bResult := parse.Parse([]byte("use app/a\n"), filepath.Join(root, "b.ard"))

	c := checker.New(filePath, checker.WrapStatementRuns(result.Program), resolver, checker.CheckOptions{ModulePath: "app/main"})
	c.Check()
	if len(c.Diagnostics()) != 1 {
		t.Fatalf("diagnostics = %#v, want one", c.Diagnostics())
	}

	diagnostic := c.Diagnostics()[0]
	if diagnostic.Code != checker.DiagnosticCodeCircularImport || diagnostic.Text != "app/a -> app/b -> app/a" {
		t.Fatalf("code/text = %q/%q", diagnostic.Code, diagnostic.Text)
	}
	if diagnostic.Primary.Span.FilePath != filePath || diagnostic.Primary.Span.Location != result.Program.Imports[0].PathLocation {
		t.Fatalf("primary = %#v", diagnostic.Primary)
	}
	if len(diagnostic.Secondary) != 2 {
		t.Fatalf("secondary = %#v, want both cycle edges", diagnostic.Secondary)
	}
	if diagnostic.Secondary[0].Span.FilePath != filepath.Join(root, "a.ard") || diagnostic.Secondary[0].Span.Location != aResult.Program.Imports[0].PathLocation {
		t.Fatalf("first secondary = %#v", diagnostic.Secondary[0])
	}
	if diagnostic.Secondary[1].Span.FilePath != filepath.Join(root, "b.ard") || diagnostic.Secondary[1].Span.Location != bResult.Program.Imports[0].PathLocation {
		t.Fatalf("second secondary = %#v", diagnostic.Secondary[1])
	}
}

func TestModuleLoadFailureHasStructuredDiagnostic(t *testing.T) {
	root := t.TempDir()
	if err := os.WriteFile(filepath.Join(root, "ard.toml"), []byte("name = \"app\"\nard = \">= 0.1.0\"\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(root, "broken.ard"), []byte("fn broken("), 0o644); err != nil {
		t.Fatal(err)
	}
	resolver, err := checker.NewModuleResolver(root)
	if err != nil {
		t.Fatal(err)
	}
	filePath := filepath.Join(root, "main.ard")
	result := parse.Parse([]byte("use app/broken\n"), filePath)
	if len(result.Errors) > 0 {
		t.Fatalf("parse errors: %v", result.Errors)
	}

	c := checker.New(filePath, checker.WrapStatementRuns(result.Program), resolver, checker.CheckOptions{ModulePath: "app/main"})
	c.Check()
	if len(c.Diagnostics()) != 1 {
		t.Fatalf("diagnostics = %#v, want one", c.Diagnostics())
	}

	diagnostic := c.Diagnostics()[0]
	if diagnostic.Code != checker.DiagnosticCodeModuleLoadFailure {
		t.Fatalf("code = %q", diagnostic.Code)
	}
	if diagnostic.Primary.Span.Location != result.Program.Imports[0].PathLocation || diagnostic.Primary.Message != "module `app/broken` could not be loaded" {
		t.Fatalf("primary = %#v", diagnostic.Primary)
	}
	if diagnostic.Text == "" {
		t.Fatal("load cause was omitted")
	}
}

// A module that does not parse is reported where it is imported, with the
// place in its own file that is at fault.
func TestModuleLoadFailurePointsIntoTheModuleThatDoesNotParse(t *testing.T) {
	root := t.TempDir()
	if err := os.WriteFile(filepath.Join(root, "ard.toml"), []byte("name = \"app\"\nard = \">= 0.1.0\"\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	broken := filepath.Join(root, "broken.ard")
	if err := os.WriteFile(broken, []byte("fn double(n: Int) Int {\n  return n * 2\n}\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	resolver, err := checker.NewModuleResolver(root)
	if err != nil {
		t.Fatal(err)
	}
	filePath := filepath.Join(root, "main.ard")
	result := parse.Parse([]byte("use app/broken\n"), filePath)
	if len(result.Errors) > 0 {
		t.Fatalf("parse errors: %v", result.Errors)
	}

	c := checker.New(filePath, checker.WrapStatementRuns(result.Program), resolver, checker.CheckOptions{ModulePath: "app/main"})
	c.Check()
	if len(c.Diagnostics()) != 1 {
		t.Fatalf("diagnostics = %#v, want one", c.Diagnostics())
	}
	diagnostic := c.Diagnostics()[0]
	if diagnostic.Primary.Span.FilePath != filePath {
		t.Fatalf("primary = %#v, want the import", diagnostic.Primary)
	}
	if len(diagnostic.Secondary) != 1 {
		t.Fatalf("secondary = %#v, want the place that does not parse", diagnostic.Secondary)
	}
	fault := diagnostic.Secondary[0]
	if fault.Span.FilePath != broken || fault.Span.Location.Start.Row != 2 || fault.Message != "Expected new line after statement" {
		t.Fatalf("fault = %#v", fault)
	}
	if !strings.Contains(diagnostic.Text, "line 2") {
		t.Fatalf("text = %q, want the line", diagnostic.Text)
	}
}

func TestImportFailuresLeaveResolverReadyForLaterChecks(t *testing.T) {
	root := t.TempDir()
	write := func(name, contents string) {
		t.Helper()
		if err := os.WriteFile(filepath.Join(root, name), []byte(contents), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	write("ard.toml", "name = \"app\"\nard = \">= 0.1.0\"\n")
	write("broken.ard", "fn broken(")
	write("a.ard", "use app/b\n")
	write("b.ard", "use app/a\n")
	write("valid.ard", "fn value() Int { 1 }\n")

	resolver, err := checker.NewModuleResolver(root)
	if err != nil {
		t.Fatal(err)
	}
	checkImport := func(fileName, modulePath, source string) []checker.Diagnostic {
		t.Helper()
		filePath := filepath.Join(root, fileName)
		result := parse.Parse([]byte(source), filePath)
		if len(result.Errors) > 0 {
			t.Fatalf("parse errors: %v", result.Errors)
		}
		c := checker.New(filePath, checker.WrapStatementRuns(result.Program), resolver, checker.CheckOptions{ModulePath: modulePath})
		c.Check()
		return c.Diagnostics()
	}

	if got := checkImport("first.ard", "app/first", "use app/broken\n"); len(got) != 1 || got[0].Code != checker.DiagnosticCodeModuleLoadFailure {
		t.Fatalf("load diagnostics = %#v", got)
	}
	if got := checkImport("second.ard", "app/second", "use app/a\n"); len(got) != 1 || got[0].Code != checker.DiagnosticCodeCircularImport {
		t.Fatalf("cycle diagnostics = %#v", got)
	}
	if got := checkImport("third.ard", "app/third", "use app/valid\n"); len(got) != 0 {
		t.Fatalf("valid import after failures produced diagnostics: %#v", got)
	}
}

func TestDuplicateImportHasStructuredLabels(t *testing.T) {
	const filePath = "main.ard"
	result := parse.Parse([]byte("use ard/list as shared\nuse ard/map as shared\n"), filePath)
	if len(result.Errors) > 0 {
		t.Fatalf("parse errors: %v", result.Errors)
	}

	c := checker.New(filePath, checker.WrapStatementRuns(result.Program), nil)
	c.Check()
	if len(c.Diagnostics()) != 1 {
		t.Fatalf("diagnostics = %#v, want one", c.Diagnostics())
	}

	original := result.Program.Imports[0].PathLocation
	duplicate := result.Program.Imports[1].PathLocation
	diagnostic := c.Diagnostics()[0]
	if diagnostic.Kind != checker.Warn || diagnostic.Code != checker.DiagnosticCodeDuplicateImport {
		t.Fatalf("kind/code = %q/%q", diagnostic.Kind, diagnostic.Code)
	}
	if diagnostic.Message != "[2:1] Duplicate import: shared" {
		t.Fatalf("legacy message = %q", diagnostic.Message)
	}
	if diagnostic.Primary.Span.Location != duplicate || diagnostic.Primary.Message != "`shared` is imported again here" {
		t.Fatalf("primary = %#v", diagnostic.Primary)
	}
	if len(diagnostic.Secondary) != 1 || diagnostic.Secondary[0].Span.Location != original || diagnostic.Secondary[0].Message != "first imported here" {
		t.Fatalf("secondary = %#v", diagnostic.Secondary)
	}
}

func TestDuplicateStructFieldHasStructuredLabels(t *testing.T) {
	const filePath = "main.ard"
	result := parse.Parse([]byte("struct User {\n  name: Str,\n  name: Int,\n}\n"), filePath)
	if len(result.Errors) > 0 {
		t.Fatalf("parse errors: %v", result.Errors)
	}

	c := checker.New(filePath, checker.WrapStatementRuns(result.Program), nil)
	c.Check()
	if len(c.Diagnostics()) != 1 {
		t.Fatalf("diagnostics = %#v, want one", c.Diagnostics())
	}

	definition := result.Program.Statements[0].(*parse.StructDefinition)
	original := definition.Fields[0].Name.GetLocation()
	duplicate := definition.Fields[1].Name.GetLocation()
	diagnostic := c.Diagnostics()[0]
	if diagnostic.Code != checker.DiagnosticCodeDuplicateFieldDeclaration {
		t.Fatalf("code = %q, want duplicate field declaration", diagnostic.Code)
	}
	if diagnostic.Message != "Duplicate field: name" || diagnostic.Title != "Duplicate field declaration" {
		t.Fatalf("message/title = %q/%q", diagnostic.Message, diagnostic.Title)
	}
	if diagnostic.Primary.Span.Location != duplicate || diagnostic.Primary.Message != "field `name` is declared again here" {
		t.Fatalf("primary = %#v", diagnostic.Primary)
	}
	if len(diagnostic.Secondary) != 1 || diagnostic.Secondary[0].Span.Location != original || diagnostic.Secondary[0].Message != "first declared here" {
		t.Fatalf("secondary = %#v", diagnostic.Secondary)
	}
}

func TestDuplicateTopLevelTypeDeclarationHasStructuredLabels(t *testing.T) {
	const filePath = "main.ard"
	result := parse.Parse([]byte("struct User {}\nenum User { guest }\n"), filePath)
	if len(result.Errors) > 0 {
		t.Fatalf("parse errors: %v", result.Errors)
	}

	c := checker.New(filePath, checker.WrapStatementRuns(result.Program), nil)
	c.Check()
	if len(c.Diagnostics()) != 1 {
		t.Fatalf("diagnostics = %#v, want one", c.Diagnostics())
	}

	original := result.Program.Statements[0].(*parse.StructDefinition).Name.GetLocation()
	duplicate := result.Program.Statements[1].(*parse.EnumDefinition).NameLocation
	diagnostic := c.Diagnostics()[0]
	if diagnostic.Code != checker.DiagnosticCodeDuplicateDeclaration {
		t.Fatalf("code = %q, want duplicate declaration", diagnostic.Code)
	}
	if diagnostic.Message != "Duplicate declaration: User" {
		t.Fatalf("legacy message = %q", diagnostic.Message)
	}
	if diagnostic.Primary.Span.FilePath != filePath || diagnostic.Primary.Span.Location != duplicate {
		t.Fatalf("primary span = %#v, want second declaration at %v", diagnostic.Primary.Span, duplicate)
	}
	if diagnostic.Primary.Message != "`User` is declared again here" {
		t.Fatalf("primary label = %q", diagnostic.Primary.Message)
	}
	if len(diagnostic.Secondary) != 1 || diagnostic.Secondary[0].Span.Location != original {
		t.Fatalf("secondary labels = %#v, want first declaration at %v", diagnostic.Secondary, original)
	}
	if diagnostic.Secondary[0].Message != "first declared here" {
		t.Fatalf("secondary label = %q", diagnostic.Secondary[0].Message)
	}
}

func TestDuplicateTopLevelTypesPointBackToFirstDeclaration(t *testing.T) {
	result := parse.Parse([]byte("struct User {}\nenum User { guest }\ntrait User {\n}\n"), "main.ard")
	if len(result.Errors) > 0 {
		t.Fatalf("parse errors: %v", result.Errors)
	}
	first := result.Program.Statements[0].(*parse.StructDefinition).Name.GetLocation()

	c := checker.New("main.ard", checker.WrapStatementRuns(result.Program), nil)
	c.Check()
	if len(c.Diagnostics()) != 2 {
		t.Fatalf("diagnostics = %#v, want two", c.Diagnostics())
	}
	for i, diagnostic := range c.Diagnostics() {
		if diagnostic.Primary.Span.Location.Start.Row != i+2 {
			t.Fatalf("diagnostic %d primary = %#v", i, diagnostic.Primary.Span)
		}
		if len(diagnostic.Secondary) != 1 || diagnostic.Secondary[0].Span.Location != first {
			t.Fatalf("diagnostic %d secondary = %#v, want first declaration", i, diagnostic.Secondary)
		}
	}
}

func TestAnnotatedBindingTypeMismatchHasStructuredLabels(t *testing.T) {
	const filePath = "main.ard"
	result := parse.Parse([]byte(`let name: Str = 42`), filePath)
	if len(result.Errors) > 0 {
		t.Fatalf("parse errors: %v", result.Errors)
	}

	binding, ok := result.Program.Statements[0].(*parse.VariableDeclaration)
	if !ok {
		t.Fatalf("statement = %T, want *parse.VariableDeclaration", result.Program.Statements[0])
	}

	c := checker.New(filePath, checker.WrapStatementRuns(result.Program), nil)
	c.Check()
	if len(c.Diagnostics()) != 1 {
		t.Fatalf("diagnostics = %#v, want one", c.Diagnostics())
	}

	diagnostic := c.Diagnostics()[0]
	if diagnostic.Kind != checker.Error {
		t.Fatalf("kind = %q, want error", diagnostic.Kind)
	}
	if diagnostic.Code != checker.DiagnosticCodeTypeMismatch {
		t.Fatalf("code = %q, want %q", diagnostic.Code, checker.DiagnosticCodeTypeMismatch)
	}
	if diagnostic.Title != "Type mismatch" {
		t.Fatalf("title = %q, want Type mismatch", diagnostic.Title)
	}
	if diagnostic.Primary.Span.FilePath != filePath {
		t.Fatalf("primary file = %q, want %q", diagnostic.Primary.Span.FilePath, filePath)
	}
	if diagnostic.Primary.Span.Location != binding.Value.GetLocation() {
		t.Fatalf("primary location = %v, want initializer %v", diagnostic.Primary.Span.Location, binding.Value.GetLocation())
	}
	if diagnostic.Primary.Message != "this expression has type `Int`" {
		t.Fatalf("primary label = %q", diagnostic.Primary.Message)
	}
	if len(diagnostic.Secondary) != 1 {
		t.Fatalf("secondary labels = %#v, want one", diagnostic.Secondary)
	}
	related := diagnostic.Secondary[0]
	if related.Span.FilePath != filePath || related.Span.Location != binding.Type.GetLocation() {
		t.Fatalf("related span = %#v, want annotation in %s at %v", related.Span, filePath, binding.Type.GetLocation())
	}
	if related.Message != "this annotation requires `Str`" {
		t.Fatalf("related label = %q", related.Message)
	}
}
